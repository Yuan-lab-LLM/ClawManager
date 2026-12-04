import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { zstdCompressSync } from "node:zlib";
import { captureOpenClawHistory, OpenClawSource, stageOpenClawRestore } from "./system-backup-trial-openclaw-history.mjs";

function workspace(t) {
  const state = fs.mkdtempSync(path.join(os.tmpdir(), "openclaw-trial-test-"));
  t.after(() => fs.rmSync(state, { recursive: true, force: true }));
  return fs.realpathSync(state);
}

function transcript(id) {
  return [
    { type: "session", id, version: 3, timestamp: "2026-10-12T00:00:00.000Z", cwd: "/workspaces/openclaw/project" },
    { type: "message", id: "question", parentId: null, timestamp: "2026-10-12T00:00:01.000Z",
      message: { role: "user", content: [{ type: "text", text: "请检查工作区" }], timestamp: 1791763201000 } },
    { type: "message", id: "answer", parentId: "question", timestamp: "2026-10-12T00:00:02.000Z",
      message: { role: "assistant", content: [{ type: "text", text: "已检查" }], api: "openai-responses", provider: "openai",
        model: "fixture", stopReason: "stop", usage: { input: 1, output: 1, totalTokens: 2,
          cacheRead: 0, cacheWrite: 0, cost: { input: 0, output: 0, total: 0, cacheRead: 0, cacheWrite: 0 } }, timestamp: 1791763202000 } },
  ];
}

function legacy(state, agent, id, metadata = {}) {
  const sessions = path.join(state, "agents", agent, "sessions");
  fs.mkdirSync(sessions, { recursive: true });
  const filename = `${id}.jsonl`;
  fs.writeFileSync(path.join(sessions, filename), transcript(id).map((event) => JSON.stringify(event)).join("\n") + "\n");
  fs.writeFileSync(path.join(sessions, "sessions.json"), JSON.stringify({
    [`agent:${agent}:main`]: { sessionId: id, sessionFile: `/old/home/${filename}`, ...metadata },
  }));
  return sessions;
}

function sqlite(state, agent) {
  const directory = path.join(state, "agents", agent, "agent");
  fs.mkdirSync(directory, { recursive: true });
  const file = path.join(directory, "openclaw-agent.sqlite");
  const db = new DatabaseSync(file);
  db.exec(`CREATE TABLE session_windows(session_id TEXT PRIMARY KEY, session_key TEXT);
    CREATE TABLE transcript_events(session_id TEXT, seq INTEGER, event_json TEXT, event_zstd BLOB, event_utf8_bytes INTEGER,
      PRIMARY KEY(session_id, seq));
    CREATE TABLE session_transcript_cold_archives(session_id TEXT PRIMARY KEY, generation TEXT, archive_name TEXT,
      archive_sha256 TEXT, event_count INTEGER, raw_bytes INTEGER, archive_bytes INTEGER, last_seq INTEGER,
      storage TEXT, archive_blob BLOB);`);
  return { db, file };
}

test("legacy selection is agent scoped and keeps the native session key and transcript", (t) => {
  const state = workspace(t);
  legacy(state, "main", "same-id", { displayName: "个人会话" });
  legacy(state, "work", "same-id");
  const source = new OpenClawSource(state);
  t.after(() => source.close());
  assert.deepEqual(source.inventory(), {
    sessions: [{ id: "main:same-id", title: "个人会话" }, { id: "work:same-id", title: "agent:work:main" }], next: "",
  });
  assert.deepEqual(source.capture(["main:same-id"]), [{
    id: "main:same-id", agent: "main", session: "same-id", keys: ["agent:main:main"], title: "个人会话",
    events: transcript("same-id"),
  }]);
  assert.throws(() => source.capture(["other:same-id"]), /selected OpenClaw session is missing/);
  assert.throws(() => source.capture(["main:same-id", "main:same-id"]), /invalid OpenClaw session selection/);
  assert.throws(() => source.capture(["main:../other"]), /invalid OpenClaw session identity/);
});

test("the worker runs through a projected script symlink", { skip: process.platform === "win32" }, (t) => {
  const state = workspace(t);
  legacy(state, "main", "mounted-session");
  const script = path.join(state, "history.mjs");
  fs.symlinkSync(fileURLToPath(new URL("./system-backup-trial-openclaw-history.mjs", import.meta.url)), script);

  const inventory = execFileSync(process.execPath, [script, "inventory", "7", "42", "/workspaces/openclaw/project",
    "/restored/project", state, state, "", ""], { encoding: "utf8", timeout: 10000 });
  assert.deepEqual(JSON.parse(inventory), {
    sessions: [{ id: "main:mounted-session", title: "agent:main:main" }], next: "",
  });
});

test("native SQLite reads committed WAL, decodes compressed events, and ignores retained JSONL", (t) => {
  const state = workspace(t);
  legacy(state, "main", "retained-legacy");
  const { db, file } = sqlite(state, "main");
  const events = transcript("hot");
  db.exec("PRAGMA journal_mode=WAL;");
  db.prepare("INSERT INTO session_windows VALUES (?,?)").run("hot", "agent:main:direct");
  const insert = db.prepare("INSERT INTO transcript_events VALUES (?,?,?,?,?)");
  for (const [seq, event] of events.entries()) {
    const bytes = Buffer.from(JSON.stringify(event));
    if (seq === 1) {
      insert.run("hot", seq, null, zstdCompressSync(bytes), bytes.length);
    } else {
      insert.run("hot", seq, bytes.toString(), null, null);
    }
  }
  const wal = fs.readFileSync(file + "-wal");
  const source = new OpenClawSource(state);
  try {
    assert.deepEqual(source.inventory().sessions.map(({ id }) => id), ["main:hot"]);
    assert.deepEqual(source.capture(["main:hot"])[0].events, events);
    assert.deepEqual(fs.readFileSync(file + "-wal"), wal);
  } finally {
    source.close();
    db.close();
  }
});

test("cold storage verifies inline and external archives and rejects missing or damaged data", (t) => {
  const state = workspace(t);
  const { db } = sqlite(state, "main");
  const coldDir = path.join(state, "agents", "main", "sessions", "cold");
  fs.mkdirSync(coldDir, { recursive: true });
  const insertWindow = db.prepare("INSERT INTO session_windows VALUES (?,?)");
  const insertCold = db.prepare("INSERT INTO session_transcript_cold_archives VALUES (?,?,?,?,?,?,?,?,?,?)");
  for (const storage of ["sqlite", "file"]) {
    const events = transcript(storage).map((event) => JSON.stringify(event));
    const envelope = [{ kind: "header", version: 1, sessionId: storage, generation: "fixture" },
      ...events.map((event, seq) => ({ kind: "event", row: { seq, event_json: event } }))];
    const archive = zstdCompressSync(Buffer.from(envelope.map((record) => JSON.stringify(record)).join("\n") + "\n"));
    const sha = createHash("sha256").update(archive).digest("hex");
    insertWindow.run(storage, `agent:main:${storage}`);
    insertCold.run(storage, "fixture", `${storage}.zst`, sha, events.length, Buffer.byteLength(events.join("\n")),
      archive.length, events.length - 1, storage, storage === "sqlite" ? archive : null);
    if (storage === "file") fs.writeFileSync(path.join(coldDir, "file.zst"), archive);
  }
  db.close();
  const source = new OpenClawSource(state);
  try {
    assert.deepEqual(source.capture(["main:sqlite", "main:file"]).map(({ events }) => events),
      [transcript("file"), transcript("sqlite")]);
    fs.writeFileSync(path.join(coldDir, "file.zst"), Buffer.alloc(fs.statSync(path.join(coldDir, "file.zst")).size));
    assert.throws(() => source.capture(["main:file"]), /digest differs/);
    fs.unlinkSync(path.join(coldDir, "file.zst"));
    assert.throws(() => source.capture(["main:file"]), /missing or too large/);
  } finally {
    source.close();
  }
});

test("restore refuses a different instance or modified transcript before running OpenClaw", (t) => {
  const state = workspace(t);
  legacy(state, "main", "original");
  const source = new OpenClawSource(state);
  t.after(() => source.close());
  const binding = { userId: 7, instanceId: 42, sourceRoot: "/workspaces/openclaw" };
  const raw = captureOpenClawHistory(source, binding, ["main:original"]);
  const options = { raw, binding, scratch: state, targetRoot: "/restored/openclaw", cli: "unused" };
  assert.throws(() => stageOpenClawRestore({ ...options, binding: { ...binding, userId: 8 } }), /instance binding/);
  const modified = JSON.parse(raw);
  modified.sessions[0].events[1].message.content = "Different transcript";
  assert.throws(() => stageOpenClawRestore({ ...options, raw: Buffer.from(JSON.stringify(modified)) }), /digest differs/);
  assert.deepEqual(fs.readdirSync(state), ["agents"]);
});

test("pinned OpenClaw imports selected transcripts into a new native SQLite store", {
  skip: !process.env.OPENCLAW_TRIAL_TEST_CLI,
}, (t) => {
  const root = workspace(t);
  const state = path.join(root, "source");
  const id = "c0a11ace-2026-4000-8000-000000000001";
  const selector = `main:${id}`;
  legacy(state, "main", id);
  legacy(state, "unselected", "other");
  const source = new OpenClawSource(state);
  t.after(() => source.close());
  const cli = fs.realpathSync(process.env.OPENCLAW_TRIAL_TEST_CLI);
  const binding = { userId: 7, instanceId: 42, sourceRoot: "/workspaces/openclaw" };
  const raw = captureOpenClawHistory(source, binding, [selector]);
  const candidate = stageOpenClawRestore({ raw, binding, scratch: root, targetRoot: "/restored/openclaw", cli });
  assert.equal(candidate.sessions, 1);
  assert.equal(candidate.messages, 2);
  const verified = new OpenClawSource(candidate.state, { requireSQLite: true });
  try {
    const sessions = verified.inventory().sessions;
    assert.deepEqual(sessions.map(({ id }) => id), [selector]);
    const restored = verified.capture([selector])[0];
    assert.equal(restored.events[0].cwd, "/restored/openclaw/project");
    assert.equal(restored.events[2].message.content[0].text, "已检查");
    const sqliteBinding = { ...binding, sourceRoot: "/restored/openclaw" };
    const sqliteBackup = captureOpenClawHistory(verified, sqliteBinding, [selector]);
    const second = stageOpenClawRestore({ raw: sqliteBackup, binding: sqliteBinding, scratch: root,
      targetRoot: "/second/openclaw", cli });
    assert.equal(second.messages, 2);
  } finally {
    verified.close();
  }
});
