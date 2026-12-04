import { createHash } from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { spawnSync } from "node:child_process";
import { DatabaseSync } from "node:sqlite";
import { pathToFileURL } from "node:url";
import { zstdDecompressSync } from "node:zlib";

export const FORMAT = "clawmanager-trial-openclaw-history.v1";
export const MAX_BYTES = 24 * 1024 * 1024;
const MAX_EVENT = 1024 * 1024;
const MAX_EVENTS = 10000;
const MAX_AGENTS = 200;
const MAX_INVENTORY = 10000;
const PAGE_SIZE = 100;
const MAX_SELECTED = 64;
const AGENT = /^[a-z0-9][a-z0-9_-]{0,63}$/;
const SESSION = /^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/;
const SHA256 = /^[0-9a-f]{64}$/;
const DATABASE = "openclaw-agent.sqlite";
const OPENCLAW_VERSION = "2026.10.2";
const JOURNALS = ["-wal", "-shm", "-journal"];
const TABLES = "'session_windows','transcript_events','session_transcript_cold_archives'";

function requireCondition(condition, message) {
  if (!condition) throw new Error(message);
}

function digest(data) {
  return createHash("sha256").update(data).digest("hex");
}

function json(bytes) {
  return JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(bytes));
}

function safeStat(name, type, { owned = true } = {}) {
  let info;
  try {
    info = fs.lstatSync(name);
  } catch (error) {
    if (error.code === "ENOENT") return;
    throw error;
  }
  requireCondition(type === "directory" ? info.isDirectory() : info.isFile() && info.nlink === 1,
    "unsafe OpenClaw history path");
  requireCondition(!owned || !process.getuid || info.uid === process.getuid(), "OpenClaw history owner differs from the adapter UID");
  return info;
}

function* children(directory, limit) {
  if (!safeStat(directory, "directory")) return;
  const entries = fs.opendirSync(directory);
  try {
    let count = 0;
    for (let entry; (entry = entries.readSync()); ) {
      requireCondition(++count <= limit, "OpenClaw directory exceeds the history inventory limit");
      yield entry;
    }
  } finally {
    entries.closeSync();
  }
}

function readFile(file, limit, { prefix = false, owned = true } = {}) {
  const info = safeStat(file, "file", { owned });
  requireCondition(info && (prefix || info.size <= limit), "OpenClaw history file is missing or too large");
  const fd = fs.openSync(file, fs.constants.O_RDONLY | (fs.constants.O_NOFOLLOW ?? 0));
  try {
    const opened = fs.fstatSync(fd);
    requireCondition(opened.dev === info.dev && opened.ino === info.ino && opened.size === info.size,
      "OpenClaw history file changed during capture");
    const data = Buffer.alloc(Math.min(info.size, limit + 1));
    let length = 0;
    while (length < data.length) {
      const count = fs.readSync(fd, data, length, data.length - length, null);
      if (count === 0) break;
      length += count;
    }
    requireCondition(length === data.length, "OpenClaw history file changed during capture");
    return data;
  } finally {
    fs.closeSync(fd);
  }
}

function sessionRef(agent, session) {
  requireCondition(AGENT.test(agent) && SESSION.test(session), "invalid OpenClaw session identity");
  return `${agent}:${session}`;
}

function validateSelector(value) {
  requireCondition(typeof value === "string", "invalid OpenClaw history selector");
  const parts = value.split(":");
  requireCondition(parts.length === 2 && sessionRef(...parts) === value, "invalid OpenClaw history selector");
}

function nativeKey(agent, key) {
  requireCondition(typeof key === "string" && key.startsWith(`agent:${agent}:`) &&
    key.length <= 256 && !/[\x00-\x20\x7f/\\]/.test(key), "invalid OpenClaw session key");
  return key;
}

function parseEvent(line) {
  requireCondition(line.length > 0 && line.length <= MAX_EVENT && !line.includes(10) && !line.includes(13),
    "OpenClaw transcript line is invalid or too large");
  const event = json(line);
  requireCondition(event && typeof event.type === "string" && event.type.length > 0,
    "invalid OpenClaw transcript event");
  return event;
}

function verifyEvents(events, session) {
  requireCondition(events.length > 0 && events.length <= MAX_EVENTS && events[0].type === "session" &&
    events[0].id === session && events.slice(1).every((event) => event && typeof event.type === "string" &&
      event.type.length > 0 && event.type !== "session"),
  "OpenClaw transcript header does not match its session");
  return events;
}

function* jsonLines(data) {
  for (let start = 0; start < data.length; ) {
    const newline = data.indexOf(10, start);
    const end = newline < 0 ? data.length : newline;
    const line = data.subarray(start, end);
    yield line.at(-1) === 13 ? line.subarray(0, -1) : line;
    start = end + 1;
  }
}

function readLegacy(agent, sessions, remaining) {
  const index = path.join(sessions, "sessions.json");
  const entries = new Map();
  if (safeStat(index, "file")) {
    const raw = json(readFile(index, MAX_BYTES));
    requireCondition(raw && typeof raw === "object" && !Array.isArray(raw), "invalid OpenClaw legacy session index");
    for (const [key, entry] of Object.entries(raw)) {
      if (!entry || typeof entry.sessionId !== "string" || !SESSION.test(entry.sessionId)) continue;
      const identity = entry.sessionId;
      const name = typeof entry.sessionFile === "string" ? path.posix.basename(entry.sessionFile.replaceAll("\\", "/")) : `${identity}.jsonl`;
      if (!entries.has(name)) entries.set(name, []);
      entries.get(name).push({ identity, key: nativeKey(agent, key), title: entry.displayName ?? entry.label });
    }
  }
  const rows = [];
  for (const entry of children(sessions, remaining + 8)) {
    if (!entry.name.endsWith(".jsonl")) continue;
    const file = path.join(sessions, entry.name);
    const bytes = readFile(file, MAX_EVENT, { prefix: true });
    const header = parseEvent(jsonLines(bytes).next().value ?? Buffer.alloc(0));
    requireCondition(header.type === "session" && typeof header.id === "string", "invalid OpenClaw legacy session header");
    const references = entries.get(entry.name) ?? [];
    requireCondition(references.every((ref) => ref.identity === header.id), "OpenClaw legacy index points at a different session");
    references.sort((a, b) => a.key.localeCompare(b.key, "en"));
    const fallback = `agent:${agent}:recovered:${header.id}`;
    rows.push({ id: sessionRef(agent, header.id), agent, session: header.id,
      keys: references.length ? references.map((ref) => ref.key) : [fallback],
      title: references.find((ref) => typeof ref.title === "string")?.title ?? references[0]?.key ?? header.id,
      read: (budget) => verifyEvents(Array.from(jsonLines(readFile(file, budget)), parseEvent), header.id) });
  }
  return rows;
}

function parseCold(sessions, row, session, budget) {
  requireCondition(Number.isSafeInteger(row.archive_bytes) && row.archive_bytes > 0 && row.archive_bytes <= MAX_BYTES &&
    Number.isSafeInteger(row.raw_bytes) && row.raw_bytes > 0 && row.raw_bytes <= budget &&
    SHA256.test(row.archive_sha256), "OpenClaw cold archive limits or digest are invalid");
  let archive = row.archive_blob;
  if (row.storage === "file" && archive === null) {
    requireCondition(typeof row.archive_name === "string" && /^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$/.test(row.archive_name),
      "invalid OpenClaw cold archive filename");
    const directory = path.join(sessions, "cold");
    requireCondition(safeStat(sessions, "directory") && safeStat(directory, "directory"), "OpenClaw cold archive directory is missing");
    archive = readFile(path.join(directory, row.archive_name), row.archive_bytes);
  } else {
    requireCondition(row.storage === "sqlite" && archive instanceof Uint8Array, "invalid OpenClaw cold archive storage");
  }
  requireCondition(archive.length === row.archive_bytes && digest(archive) === row.archive_sha256,
    "OpenClaw cold archive digest differs");
  const envelope = zstdDecompressSync(archive, { maxOutputLength: MAX_BYTES });
  let metadata, last = -1, size = 0;
  const events = [];
  for (const line of jsonLines(envelope)) {
    requireCondition(line.length <= 2 * MAX_EVENT, "OpenClaw cold archive record exceeds the limit");
    const record = json(line);
    if (!metadata) {
      requireCondition(record?.kind === "header" && record.version === 1 && record.sessionId === session &&
        record.generation === row.generation, "OpenClaw cold archive belongs to another session");
      metadata = record;
      continue;
    }
    if (record?.kind !== "event") {
      requireCondition(["identity", "active", "index", "fts"].includes(record?.kind), "unsupported OpenClaw cold archive record");
      continue;
    }
    requireCondition(events.length < MAX_EVENTS && Number.isSafeInteger(record.row?.seq) && record.row.seq > last &&
      typeof record.row.event_json === "string", "OpenClaw cold transcript ordering is invalid");
    const raw = Buffer.from(record.row.event_json);
    size += raw.length + (events.length ? 1 : 0);
    requireCondition(size <= budget, "OpenClaw cold transcript exceeds the history limit");
    events.push(parseEvent(raw));
    last = record.row.seq;
  }
  requireCondition(metadata && events.length === row.event_count && last === row.last_seq && size === row.raw_bytes,
    "incomplete OpenClaw cold transcript");
  return events;
}

function readSqlite(agent, agentRoot, sessions, remaining, databases) {
  const storage = path.join(agentRoot, "agent");
  if (!safeStat(storage, "directory")) return;
  const file = path.join(storage, DATABASE);
  const present = safeStat(file, "file");
  let hasJournal = false;
  for (const suffix of JOURNALS) {
    if (safeStat(file + suffix, "file")) {
      requireCondition(present, "OpenClaw has a journal without a database");
      hasJournal = true;
    }
  }
  if (!present) return;
  let location = file;
  if (!hasJournal) {
    try {
      fs.accessSync(storage, fs.constants.W_OK);
    } catch (error) {
      if (error.code === "EROFS") {
        // A checkpointed WAL database cannot create journals on the mounted snapshot.
        location = pathToFileURL(file);
        location.search = "?mode=ro&immutable=1";
      }
    }
  }
  const db = new DatabaseSync(location, { readOnly: true });
  databases.push(db);
  db.exec("PRAGMA query_only=ON; PRAGMA trusted_schema=OFF; BEGIN DEFERRED;");
  const { count } = db.prepare(`SELECT count(*) AS count FROM sqlite_master WHERE type='table' AND name IN (${TABLES})`).get();
  if (count === 0) return;
  requireCondition(count === 3, "unsupported OpenClaw SQLite transcript schema");
  const rows = db.prepare(`SELECT w.session_id, w.session_key FROM session_windows AS w
    WHERE EXISTS(SELECT 1 FROM transcript_events e WHERE e.session_id=w.session_id)
       OR EXISTS(SELECT 1 FROM session_transcript_cold_archives c WHERE c.session_id=w.session_id) LIMIT ?`).all(remaining + 1);
  return rows.map(({ session_id: session, session_key: key }) => ({
    id: sessionRef(agent, session), agent, session, keys: [nativeKey(agent, key ?? `agent:${agent}:recovered:${session}`)],
    title: key ?? session,
    read(budget) {
      const archives = db.prepare(`SELECT generation, archive_name, archive_sha256, event_count, raw_bytes,
        archive_bytes, last_seq, storage, CASE WHEN length(archive_blob)<=? THEN archive_blob END AS archive_blob
        FROM session_transcript_cold_archives WHERE session_id=? LIMIT 2`).all(MAX_BYTES, session);
      requireCondition(archives.length <= 1, "OpenClaw has more than one cold generation for a session");
      const hot = db.prepare(`SELECT seq, event_utf8_bytes,
        CASE WHEN length(CAST(event_json AS BLOB))<=? THEN event_json END AS plain,
        CASE WHEN length(event_zstd)<=? THEN event_zstd END AS compressed,
        event_json IS NOT NULL AS has_plain, event_zstd IS NOT NULL AS has_compressed
        FROM transcript_events WHERE session_id=? ORDER BY seq LIMIT ?`);
      const events = [];
      let last = -1;
      for (const row of hot.iterate(MAX_EVENT, 4 * MAX_EVENT, session, MAX_EVENTS + 1)) {
        requireCondition(archives.length === 0 && events.length < MAX_EVENTS && Number.isSafeInteger(row.seq) && row.seq > last &&
          row.has_plain + row.has_compressed === 1, "OpenClaw transcript has mixed storage or invalid event order");
        const raw = row.has_plain && typeof row.plain === "string" ? Buffer.from(row.plain) : undefined;
        let bytes = raw;
        if (!bytes && row.has_compressed && row.compressed instanceof Uint8Array &&
            row.event_utf8_bytes > 0 && row.event_utf8_bytes <= Math.min(MAX_EVENT, budget)) {
          bytes = zstdDecompressSync(row.compressed, { maxOutputLength: row.event_utf8_bytes });
          requireCondition(bytes.length === row.event_utf8_bytes, "OpenClaw event decompressed size differs");
        }
        requireCondition(bytes && (budget -= bytes.length + 1) >= 0, "OpenClaw transcript exceeds the history limit");
        events.push(parseEvent(bytes));
        last = row.seq;
      }
      return verifyEvents(archives.length ? parseCold(sessions, archives[0], session, budget) : events, session);
    },
  }));
}

export class OpenClawSource {
  #rows = new Map();
  #databases = [];

  constructor(state, { requireSQLite = false } = {}) {
    requireCondition(path.resolve(state) === state && fs.realpathSync(state) === state && safeStat(state, "directory"),
      "OpenClaw state is outside the bounded workspace");
    const agents = path.join(state, "agents");
    try {
      for (const agent of children(agents, MAX_AGENTS)) {
        const scope = path.join(agents, agent.name);
        requireCondition(!agent.isSymbolicLink(), "unsafe OpenClaw agent directory");
        if (!agent.isDirectory()) continue;
        requireCondition(AGENT.test(agent.name) && safeStat(scope, "directory"), "invalid OpenClaw agent identity");
        const sessions = path.join(scope, "sessions");
        const remaining = MAX_INVENTORY - this.#rows.size;
        const sqlite = readSqlite(agent.name, scope, sessions, remaining, this.#databases);
        requireCondition(!requireSQLite || sqlite, "native OpenClaw restore did not create an authoritative SQLite store");
        const rows = sqlite ?? readLegacy(agent.name, sessions, remaining);
        requireCondition(rows.length <= remaining, "OpenClaw session inventory exceeds the limit");
        for (const row of rows) {
          requireCondition(!this.#rows.has(row.id), "duplicate OpenClaw session identity");
          this.#rows.set(row.id, row);
        }
      }
    } catch (error) {
      this.close();
      throw error;
    }
  }

  close() {
    for (const db of this.#databases.splice(0)) db.close();
  }

  inventory(after = "") {
    if (after !== "") validateSelector(after);
    const keys = [...this.#rows.keys()].sort().filter((key) => key > after);
    return { sessions: keys.slice(0, PAGE_SIZE).map((id) => ({ id, title: this.#rows.get(id).title.slice(0, 160) })),
      next: keys.length > PAGE_SIZE ? keys[PAGE_SIZE - 1] : "" };
  }

  capture(ids) {
    requireCondition(Array.isArray(ids) && ids.length > 0 && ids.length <= MAX_SELECTED && new Set(ids).size === ids.length,
      "invalid OpenClaw session selection");
    let budget = MAX_BYTES;
    return [...ids].sort().map((id) => {
      validateSelector(id);
      const row = this.#rows.get(id);
      requireCondition(row, "selected OpenClaw session is missing");
      const events = row.read(budget);
      const record = { id, agent: row.agent, session: row.session, keys: row.keys, title: row.title.slice(0, 160), events };
      requireCondition((budget -= Buffer.byteLength(JSON.stringify(record)) + 1) >= 0, "OpenClaw session selection exceeds the history limit");
      return record;
    });
  }
}

function logicalRoot(value) {
  requireCondition(typeof value === "string" && value.startsWith("/") && value !== "/" &&
    !value.endsWith("/") && path.posix.normalize(value) === value && Buffer.byteLength(value) <= 480 &&
    !/[\\\x00-\x1f\x7f]/.test(value), "invalid OpenClaw logical workspace root");
  return value;
}

function canonicalJson(value) {
  if (Array.isArray(value)) return value.map(canonicalJson);
  if (value !== null && typeof value === "object") {
    return Object.fromEntries(Object.keys(value).sort().map((key) => [key, canonicalJson(value[key])]));
  }
  return value;
}

function transcriptDigest(sessions) {
  return digest(JSON.stringify(canonicalJson(sessions)));
}

export function captureOpenClawHistory(source, { userId, instanceId, sourceRoot }, ids) {
  requireCondition(Number.isSafeInteger(userId) && userId > 0 && Number.isSafeInteger(instanceId) && instanceId > 0,
    "invalid OpenClaw instance binding");
  const sessions = source.capture(ids);
  const payload = Buffer.from(JSON.stringify({ format: FORMAT, user_id: userId, instance_id: instanceId,
    source_root: logicalRoot(sourceRoot), transcript_sha256: transcriptDigest(sessions), sessions }));
  requireCondition(payload.length <= MAX_BYTES, "OpenClaw backup exceeds the history limit");
  return payload;
}

function readBackup(raw, binding) {
  requireCondition(raw.length > 0 && raw.length <= MAX_BYTES, "invalid OpenClaw history archive size");
  const payload = json(raw);
  requireCondition(payload?.format === FORMAT && payload.user_id === binding.userId && payload.instance_id === binding.instanceId &&
    payload.source_root === binding.sourceRoot &&
    Array.isArray(payload.sessions) && payload.sessions.length > 0 && payload.sessions.length <= MAX_SELECTED &&
    SHA256.test(payload.transcript_sha256), "invalid OpenClaw history archive or instance binding");
  logicalRoot(payload.source_root);
  let last = "";
  for (const { id, agent, session, keys, title, events } of payload.sessions) {
    requireCondition(id === sessionRef(agent, session) && id > last && typeof title === "string" && title.length <= 160 &&
      Array.isArray(keys) && keys.length > 0 && keys.length <= 64 && new Set(keys).size === keys.length &&
      Array.isArray(events), "invalid or duplicate OpenClaw archived session");
    for (const key of keys) nativeKey(agent, key);
    verifyEvents(events, session);
    last = id;
  }
  requireCondition(transcriptDigest(payload.sessions) === payload.transcript_sha256, "OpenClaw archive transcript digest differs");
  return payload;
}

function restoredSessions(sessions, sourceRoot, targetRoot) {
  const keyOwners = new Map();
  const newestFirst = [...sessions].sort((a, b) => (Date.parse(b.events[0].timestamp) || 0) - (Date.parse(a.events[0].timestamp) || 0));
  for (const record of newestFirst) {
    for (const key of record.keys) {
      if (!keyOwners.has(key)) keyOwners.set(key, record.id);
    }
  }
  return sessions.map((record) => {
    const keys = record.keys.filter((key) => keyOwners.get(key) === record.id);
    if (keys.length === 0) {
      const base = `agent:${record.agent}:restored:${record.session}`;
      let key = base;
      for (let index = 1; keyOwners.has(key); index++) key = `${base}:${index}`;
      keyOwners.set(key, record.id);
      keys.push(key);
    }
    const header = record.events[0];
    const cwd = header.cwd;
    const relocated = typeof cwd === "string" && (cwd === sourceRoot || cwd.startsWith(sourceRoot + "/"));
    const events = relocated ? [{ ...header, cwd: targetRoot + cwd.slice(sourceRoot.length) }, ...record.events.slice(1)] : record.events;
    return { ...record, keys, events };
  });
}

function stageLegacyHistory(state, sessions) {
  const indexByAgent = new Map();
  for (const record of sessions) {
    if (!indexByAgent.has(record.agent)) indexByAgent.set(record.agent, Object.create(null));
    const index = indexByAgent.get(record.agent);
    const directory = path.join(state, "agents", record.agent, "sessions");
    fs.mkdirSync(directory, { recursive: true, mode: 0o700 });
    const filename = path.join(directory, `${record.session}.jsonl`);
    fs.writeFileSync(filename, record.events.map((event) => JSON.stringify(event)).join("\n") + "\n", { mode: 0o600, flag: "wx" });
    for (const alias of record.keys) {
      index[alias] = { sessionId: record.session, updatedAt: Date.parse(record.events[0].timestamp) || 1,
        sessionFile: filename, displayName: record.title };
    }
  }
  for (const [agent, index] of indexByAgent) {
    fs.writeFileSync(path.join(state, "agents", agent, "sessions", "sessions.json"), JSON.stringify(index), { mode: 0o600, flag: "wx" });
  }
}

function checkNativeVersion(cli) {
  const [major, minor] = process.versions.node.split(".").map(Number);
  requireCondition((major === 24 && minor >= 16) || (major === 26 && minor >= 1) || major > 26,
    "OpenClaw history requires a supported Node version");
  const pkg = json(readFile(path.join(path.dirname(cli), "package.json"), MAX_EVENT, { owned: false }));
  requireCondition(pkg.name === "openclaw" && pkg.version === OPENCLAW_VERSION && typeof pkg.bin?.openclaw === "string" &&
    path.resolve(path.dirname(cli), pkg.bin.openclaw) === cli,
    "OpenClaw history requires the registered native version");
}

function importLegacyHistory(cli, stage, state) {
  checkNativeVersion(cli);
  const values = { HOME: stage, USERPROFILE: stage, OPENCLAW_STATE_DIR: state, NODE_DISABLE_COMPILE_CACHE: "1",
    TMPDIR: stage, TMP: stage, TEMP: stage, CI: "1", NO_COLOR: "1" };
  if (process.platform === "win32" && process.env.SystemRoot) values.SystemRoot = process.env.SystemRoot;
  const result = spawnSync(process.execPath, [cli, "doctor", "--session-sqlite", "import", "--session-sqlite-all-agents", "--json"],
    { cwd: stage, env: values, timeout: 150000, maxBuffer: 2 * MAX_EVENT, windowsHide: true });
  requireCondition(!result.error && result.status === 0, "native OpenClaw session import did not complete");
}

function verifyPublished(state, expected, allowMissing) {
  const expectedAgents = new Set(expected.map(({ agent }) => agent));
  const present = new Set([...expectedAgents].filter((agent) => safeStat(path.join(state, "agents", agent), "directory")));
  const missing = [...expectedAgents].filter((agent) => !present.has(agent));
  requireCondition(allowMissing || missing.length === 0, "OpenClaw restore is missing an agent session database");
  const needed = expected.filter(({ agent }) => present.has(agent));
  const source = new OpenClawSource(state, { requireSQLite: true });
  try {
    const inventory = source.inventory();
    requireCondition(!inventory.next && inventory.sessions.length === needed.length,
      "native OpenClaw restore has a different number of sessions");
    const observed = needed.length ? source.capture(needed.map(({ id }) => id)) : [];
    requireCondition(observed.every((record, index) => record.keys.some((key) => needed[index].keys.includes(key)) &&
      transcriptDigest(record.events) === transcriptDigest(needed[index].events)),
    "native OpenClaw restore transcript readback differs");
  } finally {
    source.close();
  }
  return missing;
}

function receipt(payload) {
  return { sessions: payload.sessions.length,
    messages: payload.sessions.reduce((count, { events }) => count + events.filter(({ type }) => type === "message").length, 0),
    transcript_sha256: payload.transcript_sha256 };
}

export function stageOpenClawRestore({ raw, binding, scratch, targetRoot, cli }) {
  const payload = readBackup(raw, binding);
  logicalRoot(targetRoot);
  requireCondition(path.resolve(scratch) === scratch && fs.realpathSync(scratch) === scratch && safeStat(scratch, "directory", { owned: false }) &&
    path.resolve(cli) === cli && fs.realpathSync(cli) === cli, "invalid OpenClaw restore staging configuration");
  const stage = fs.mkdtempSync(path.join(scratch, "openclaw-restore-"));
  try {
    const state = path.join(stage, ".openclaw");
    const expected = restoredSessions(payload.sessions, payload.source_root, targetRoot);
    stageLegacyHistory(state, expected);
    importLegacyHistory(cli, stage, state);
    verifyPublished(state, expected, false);
    return { stage, state, ...receipt(payload) };
  } catch (error) {
    fs.rmSync(stage, { recursive: true, force: true });
    throw error;
  }
}

function runWorker(args) {
  const [operation, user, instance, sourceRoot, targetRoot, state, scratch, cli, cursor] = args;
  const binding = { userId: Number(user), instanceId: Number(instance), sourceRoot };
  if (operation === "health") {
    checkNativeVersion(cli);
    return {};
  }
  if (operation === "inventory" || operation === "capture") {
    const source = new OpenClawSource(state);
    try {
      return operation === "inventory" ? source.inventory(cursor) : captureOpenClawHistory(source, binding, json(fs.readFileSync(0)));
    } finally {
      source.close();
    }
  }
  const raw = fs.readFileSync(0);
  if (operation === "stage") return stageOpenClawRestore({ raw, binding, scratch, targetRoot, cli });
  requireCondition(operation === "verify", "invalid OpenClaw adapter operation");
  const payload = readBackup(raw, binding);
  const expected = restoredSessions(payload.sessions, payload.source_root, logicalRoot(targetRoot));
  return { ...receipt(payload), missing_agents: verifyPublished(state, expected, true) };
}

// Kubernetes projects ConfigMap entries as symlinks. Node resolves the module URL.
if (process.argv[1] && fs.existsSync(process.argv[1]) && import.meta.url === pathToFileURL(fs.realpathSync(process.argv[1])).href) {
  try {
    const result = runWorker(process.argv.slice(2));
    process.stdout.write(Buffer.isBuffer(result) ? result : JSON.stringify(result));
  } catch {
    process.exitCode = 1;
  }
}
