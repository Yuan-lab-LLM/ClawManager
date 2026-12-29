import contextlib
import http.client
import json
import os
from pathlib import Path
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
import unittest


SCRIPT = Path(__file__).with_name("system-backup-trial-openclaw-sidecar.py")
SOURCE_ROOT = "/source/项目"
TARGET_ROOT = "/restored/项目"
HOME = Path("openclaw/user-7/instance-42/home")
DATABASE = ".openclaw/agents/{agent}/agent/openclaw-agent.sqlite"
FIXTURE_CLI = """
import fs from 'node:fs';
import path from 'node:path';
import { DatabaseSync } from 'node:sqlite';
if (process.argv.slice(2).join(' ') !== 'doctor --session-sqlite import --session-sqlite-all-agents --json') process.exit(1);
const state = process.env.OPENCLAW_STATE_DIR;
for (const agent of fs.readdirSync(path.join(state, 'agents'))) {
  const base = path.join(state, 'agents', agent);
  const sessions = path.join(base, 'sessions');
  const database = path.join(base, 'agent');
  fs.mkdirSync(database);
  const db = new DatabaseSync(path.join(database, 'openclaw-agent.sqlite'));
  db.exec(`CREATE TABLE session_windows(session_id TEXT PRIMARY KEY, session_key TEXT);
    CREATE TABLE transcript_events(session_id TEXT, seq INTEGER, event_json TEXT, event_zstd BLOB, event_utf8_bytes INTEGER,
      PRIMARY KEY(session_id, seq));
    CREATE TABLE session_transcript_cold_archives(session_id TEXT PRIMARY KEY, generation TEXT, archive_name TEXT,
      archive_sha256 TEXT, event_count INTEGER, raw_bytes INTEGER, archive_bytes INTEGER, last_seq INTEGER,
      storage TEXT, archive_blob BLOB);`);
  const index = JSON.parse(fs.readFileSync(path.join(sessions, 'sessions.json')));
  for (const [key, entry] of Object.entries(index)) {
    db.prepare('INSERT INTO session_windows VALUES (?,?)').run(entry.sessionId, key);
    const events = fs.readFileSync(entry.sessionFile, 'utf8').trimEnd().split('\\n');
    for (const [seq, line] of events.entries()) {
      db.prepare('INSERT INTO transcript_events VALUES (?,?,?,?,?)').run(entry.sessionId, seq, line, null, null);
    }
  }
  db.close();
}
"""


class UnixHTTP(http.client.HTTPConnection):
    def __init__(self, address):
        super().__init__("localhost", timeout=190)
        self.address = address

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(str(self.address))


def request(address, root, path, raw=None):
    headers = {"X-Trial-Workspace-Root": root.encode("utf-8")}
    if raw is not None:
        headers["Content-Type"] = "application/json"
    with contextlib.closing(UnixHTTP(address)) as connection:
        connection.request("GET" if raw is None else "POST", path, body=raw, headers=headers)
        response = connection.getresponse()
        return response.status, response.read()


@unittest.skipUnless(sys.platform == "linux", "requires Linux Unix Socket and filesystem publication")
class OpenClawAdapterTest(unittest.TestCase):
    def create_source(self, root, agent, session_id):
        sessions = root / HOME / ".openclaw" / "agents" / agent / "sessions"
        sessions.mkdir(parents=True)
        transcript = sessions / f"{session_id}.jsonl"
        events = [
            {"type": "session", "id": session_id, "cwd": SOURCE_ROOT + "/folder", "version": 3,
             "timestamp": "2026-10-12T00:00:00.000Z"},
            {"type": "message", "id": "question", "parentId": None, "timestamp": "2026-10-12T00:00:01.000Z",
             "message": {"role": "user", "content": [{"type": "text", "text": "检查目录"}], "timestamp": 1791763201000}},
        ]
        transcript.write_text("".join(json.dumps(event, ensure_ascii=False) + "\n" for event in events), encoding="utf-8")
        (sessions / "sessions.json").write_text(json.dumps({f"agent:{agent}:main": {
            "sessionId": session_id, "sessionFile": str(transcript), "updatedAt": 1791763201000,
        }}), encoding="utf-8")

    def start(self, root, scratch, address, cli, side):
        process = subprocess.Popen([sys.executable, "-B", str(SCRIPT), side, "--storage-root", str(root),
                                    "--scratch-root", str(scratch), "--socket", str(address), "--cli", str(cli),
                                    "--source-project", SOURCE_ROOT, "--target-project", TARGET_ROOT,
                                    "--user-id", "7", "--instance-id", "42"])

        def stop():
            if process.poll() is None:
                process.terminate()
            process.wait(timeout=10)

        self.addCleanup(stop)
        deadline = time.monotonic() + 10
        while not address.exists() and process.poll() is None and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertTrue(address.exists(), "OpenClaw adapter did not bind its Unix socket")

    def test_private_socket_publishes_only_verified_agent_databases_and_resumes(self):
        temporary = tempfile.TemporaryDirectory(prefix="oc-sidecar-")
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name).resolve()
        source, target, scratch = (root / name for name in ("source", "target", "scratch"))
        self.create_source(source, "main", "c0a11ace-2026-4000-8000-000000000001")
        self.create_source(source, "work", "c0a11ace-2026-4000-8000-000000000002")
        selected = ["main:c0a11ace-2026-4000-8000-000000000001", "work:c0a11ace-2026-4000-8000-000000000002"]
        (target / HOME).mkdir(parents=True)
        scratch.mkdir()
        if os.environ.get("OPENCLAW_TRIAL_TEST_CLI"):
            cli = Path(os.environ["OPENCLAW_TRIAL_TEST_CLI"]).resolve(strict=True)
        else:
            cli = root / "openclaw.mjs"
            cli.write_text(FIXTURE_CLI, encoding="utf-8")
            (root / "package.json").write_text(json.dumps({"name": "openclaw", "version": "2026.10.2",
                                                          "bin": {"openclaw": cli.name}}), encoding="utf-8")
        src_socket, dst_socket = root / "src.sock", root / "dst.sock"
        self.start(source, scratch, src_socket, cli, "source")
        self.start(target, scratch, dst_socket, cli, "target")
        status, data = request(src_socket, SOURCE_ROOT, "/inventory/7/42")
        self.assertEqual(status, 200)
        self.assertEqual([row["id"] for row in json.loads(data)["sessions"]], selected)
        self.assertEqual(request(src_socket, SOURCE_ROOT, "/inventory/8/42")[0], 404)
        status, package = request(src_socket, SOURCE_ROOT, "/capture/7/42", json.dumps(selected).encode())
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(package)["instance_id"], 42)
        status, data = request(dst_socket, str(target), "/healthz")
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(data), {"workspace_publication": True, "project_root": TARGET_ROOT})

        dbs = [target / HOME / DATABASE.format(agent=agent) for agent in ("main", "work")]
        status, data = request(dst_socket, str(target), "/preflight/7/42", package)
        self.assertEqual(status, 200)
        self.assertNotIn("published_workspace", json.loads(data))
        self.assertFalse(any(db.exists() for db in dbs))
        self.assertEqual(request(dst_socket, str(target), "/verify/7/42", package)[0], 422)
        status, data = request(dst_socket, str(target), "/restore/7/42", package)
        self.assertEqual(status, 200)
        receipt = json.loads(data)
        self.assertTrue(receipt["published_workspace"])
        self.assertEqual((receipt["sessions"], receipt["messages"]), (2, 2))
        identities = [db.stat().st_ino for db in dbs]
        for db in dbs:
            self.assertEqual(db.stat().st_mode & 0o777, 0o600)
            with contextlib.closing(sqlite3.connect(db)) as reader:
                raw = reader.execute("SELECT event_json FROM transcript_events ORDER BY seq LIMIT 1").fetchone()[0]
                self.assertEqual(json.loads(raw)["cwd"], TARGET_ROOT + "/folder")
        self.assertEqual(json.loads(request(dst_socket, str(target), "/restore/7/42", package)[1]), receipt)
        self.assertEqual([db.stat().st_ino for db in dbs], identities)

        dbs[1].unlink()
        self.assertEqual(json.loads(request(dst_socket, str(target), "/restore/7/42", package)[1]), receipt)
        self.assertEqual(dbs[0].stat().st_ino, identities[0])
        preserved = dbs[0].read_bytes()
        with contextlib.closing(sqlite3.connect(dbs[1])) as writer:
            writer.execute("UPDATE transcript_events SET event_json = ? WHERE seq = (SELECT MAX(seq) FROM transcript_events)",
                           ('{"type":"message","message":{"role":"user","content":"target edit"}}',))
            writer.commit()
        changed = dbs[1].read_bytes()
        self.assertEqual(request(dst_socket, str(target), "/restore/7/42", package)[0], 422)
        self.assertEqual(dbs[0].read_bytes(), preserved)
        self.assertEqual(dbs[1].read_bytes(), changed)
        self.assertEqual(list(scratch.iterdir()), [])


if __name__ == "__main__":
    unittest.main()
