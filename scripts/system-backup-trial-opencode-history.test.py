import base64
import contextlib
import copy
import http.client
import importlib.util
from http.server import BaseHTTPRequestHandler, HTTPServer
import os
from pathlib import Path, PurePosixPath
import sqlite3
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest.mock import patch
from types import SimpleNamespace
from urllib.parse import parse_qs, urlencode, urlsplit


spec = importlib.util.spec_from_file_location(
    "opencode_history", Path(__file__).with_name("system-backup-trial-opencode-history.py"))
history = importlib.util.module_from_spec(spec)
spec.loader.exec_module(history)
from system_backup_trial_opencode_store import DATABASE_NAME, OPENCODE_LEGACY_TABLES, WorkspaceError, WorkspaceStore, snapshot


SOURCE = PurePosixPath("/source/workspace")
TARGET = PurePosixPath("/target/workspace")


def session(identifier, directory=SOURCE, parent=None):
    info = {"id": identifier, "title": identifier, "location": {"directory": str(directory)}}
    if parent is not None:
        info["parentID"] = parent
    return {"info": info, "messages": [
        {"id": "msg_request", "type": "user", "text": "请检查工作区", "time": {"created": 1000}},
        {"id": "msg_reply", "type": "assistant", "content": [{"type": "text", "text": "Checked."}],
         "time": {"created": 1500}},
    ]}


class NativeFixture(BaseHTTPRequestHandler):
    def do_GET(self):
        self.server.calls.append(("GET", self.path))
        if self.headers.get("Authorization") != "Bearer fixture-token":
            self.reply(401, {})
        elif self.path.startswith(history.TRANSFER_PATH + "/") and self.path.endswith("/export"):
            identifier = self.path.split("/")[-2]
            record = self.server.sessions.get(identifier)
            self.reply(200 if record else 404, {"data": record} if record else {})
        elif self.path.startswith("/api/session?"):
            query = parse_qs(urlsplit(self.path).query)
            offset = int(query.get("cursor", ["0"])[0])
            limit = int(query["limit"][0])
            ordered = sorted(self.server.sessions, reverse=True)
            data = [self.server.sessions[i]["info"] for i in ordered[offset:offset + limit]]
            next_page = str(offset + limit) if offset + limit < len(ordered) else None
            self.reply(200, {"data": data, "cursor": {"next": next_page}})
        else:
            self.reply(404, {})

    def do_POST(self):
        self.server.calls.append(("POST", self.path))
        if self.path != history.TRANSFER_PATH + "/import" or self.headers.get("Authorization") != "Bearer fixture-token":
            self.reply(401, {})
            return
        body = history.decode(self.rfile.read(int(self.headers["Content-Length"])))
        info = body["info"]
        identifier = info["id"]
        if identifier in self.server.sessions or ("parentID" in info and info["parentID"] not in self.server.sessions):
            self.reply(409, {})
            return
        info["location"] = body["location"]
        self.server.sessions[identifier] = {"info": info, "messages": body["messages"]}
        self.reply(200, {"data": info})

    def reply(self, status, body):
        raw = history.encode(body)
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def log_message(self, *_args):
        pass


class OpenCodeTransferTest(unittest.TestCase):
    def run_server(self, server):
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": .01}, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)

    def start(self, records):
        server = HTTPServer(("127.0.0.1", 0), NativeFixture)
        server.sessions = copy.deepcopy(records)
        server.calls = []
        self.run_server(server)
        return server, history.NativeAPI(server.server_port, "Bearer fixture-token")

    def test_native_round_trip_includes_parent_and_relocates_project(self):
        source, source_api = self.start({
            "ses_parent": session("ses_parent"),
            "ses_child": session("ses_child", SOURCE / "nested", "ses_parent"),
            "ses_other": session("ses_other"),
        })
        package = history.capture(source_api, SOURCE, 7, 42, ["ses_child"])
        self.assertEqual(source.calls, [("GET", history.TRANSFER_PATH + f"/{identifier}/export")
                                       for identifier in ("ses_child", "ses_parent")])
        target, target_api = self.start({})
        expected = history.restore(target_api, TARGET, 7, 42, package, operation="preflight")
        self.assertEqual(target.sessions, {})
        self.assertTrue(all(method == "GET" for method, _path in target.calls))
        receipt = history.restore(target_api, TARGET, 7, 42, package)
        self.assertEqual(receipt, expected)
        self.assertEqual(receipt["sessions"], 2)
        self.assertEqual(receipt["messages"], 4)
        self.assertEqual(set(target.sessions), {"ses_child", "ses_parent"})
        self.assertEqual(target.sessions["ses_child"]["info"]["location"]["directory"], str(TARGET / "nested"))
        self.assertEqual(target.sessions["ses_child"]["messages"], source.sessions["ses_child"]["messages"])
        target.calls.clear()
        self.assertEqual(history.restore(target_api, TARGET, 7, 42, package), receipt)
        self.assertTrue(all(method == "GET" for method, _path in target.calls))
        target.sessions["ses_child"]["messages"].reverse()
        with self.assertRaisesRegex(history.HistoryError, "readback differs"):
            history.restore(target_api, TARGET, 7, 42, package, operation="verify")

    def test_refuses_foreign_unbound_and_partial_state(self):
        source, source_api = self.start({
            "ses_parent": session("ses_parent"),
            "ses_child": session("ses_child", parent="ses_parent"),
            "ses_foreign": session("ses_foreign", PurePosixPath("/source/workspace-other")),
        })
        with self.assertRaisesRegex(history.HistoryError, "different workspace"):
            history.capture(source_api, SOURCE, 7, 42, ["ses_foreign"])
        with self.assertRaisesRegex(history.HistoryError, "invalid OpenCode session selection"):
            history.capture(source_api, SOURCE, 7, 42, ["ses_child", "ses_child"])
        package = history.capture(source_api, SOURCE, 7, 42, ["ses_child"])
        target, target_api = self.start({"ses_parent": session("ses_parent", TARGET)})
        with self.assertRaisesRegex(history.HistoryError, "target instance"):
            history.restore(target_api, TARGET, 7, 43, package)
        self.assertEqual(target.calls, [])
        with self.assertRaisesRegex(history.HistoryError, "inventory differs"):
            history.restore(target_api, TARGET, 7, 42, package)
        self.assertTrue(all(method == "GET" for method, _path in target.calls))
        source.sessions["ses_parent"]["info"]["parentID"] = "ses_child"
        with self.assertRaisesRegex(history.HistoryError, "session lineage"):
            history.capture(source_api, SOURCE, 7, 42, ["ses_child"])

    def test_rejects_invalid_credentials_and_bounded_response(self):
        server, api = self.start({"ses_parent": session("ses_parent")})
        with self.assertRaisesRegex(history.HistoryError, "exceeds the trial size limit"):
            api.export("ses_parent", 10)
        with self.assertRaisesRegex(history.HistoryError, "HTTP 401"):
            history.NativeAPI(server.server_port).export("ses_parent", history.MAX_BYTES)

    def test_inventory_paginates_and_ignores_foreign_workspaces(self):
        records = {f"ses_{n:03}": session(f"ses_{n:03}") for n in range(101)}
        records["ses_foreign"] = session("ses_foreign", PurePosixPath("/source/workspace-other"))
        server, api = self.start(records)
        page = history.source_inventory(api, SOURCE, "")
        self.assertEqual(len(page["sessions"]), 100)
        self.assertEqual([page["sessions"][0]["id"], page["next"]], ["ses_000", "ses_099"])
        self.assertEqual(history.source_inventory(api, SOURCE, page["next"]), {
            "sessions": [{"id": "ses_100", "title": "ses_100"}], "next": "",
        })
        self.assertIn(("GET", "/api/session?limit=100&cursor=100"), server.calls)

    def test_cli_rejects_unbound_backup_before_native_request(self):
        completed = subprocess.run([
            sys.executable, "-B", history.__file__, "--workspace-root", str(TARGET),
            "--user-id", "7", "--instance-id", "42", "--port", "1", "restore",
        ], input=b'{"format":"clawmanager-trial-opencode-history.v1","user_id":8,"instance_id":42}',
           capture_output=True, timeout=5)
        self.assertEqual(completed.returncode, 1)
        self.assertEqual(completed.stdout, b"")
        self.assertIn(b"does not match the target instance", completed.stderr)

    def test_sidecar_restricts_operations_to_bound_instance_and_role(self):
        source, api = self.start({"ses_parent": session("ses_parent")})
        sidecar = HTTPServer(("127.0.0.1", 0), history.AdapterRequest)
        sidecar.side, sidecar.workspace, sidecar.binding, sidecar.api = "source", SOURCE, (7, 42), lambda: api
        self.run_server(sidecar)

        def request(operation_path, root, method="GET", body=None):
            headers = {"X-Trial-Workspace-Root": str(root), "Content-Type": "application/json"}
            connection = http.client.HTTPConnection("127.0.0.1", sidecar.server_port, timeout=5)
            try:
                connection.request(method, operation_path, body, headers)
                with connection.getresponse() as response:
                    return response.status, history.decode(response.read())
            finally:
                connection.close()

        self.assertEqual(request("/inventory/7/43", SOURCE)[0], 404)
        self.assertEqual(request("/inventory/7/42", TARGET)[0], 404)
        self.assertEqual(request("/restore/7/42", SOURCE, "POST", b"{}")[0], 404)
        self.assertEqual(source.calls, [])
        self.assertEqual(request("/inventory/7/42", SOURCE), (200, {
            "sessions": [{"id": "ses_parent", "title": "ses_parent"}], "next": "",
        }))
        status, payload = request("/capture/7/42", SOURCE, "POST", b'["ses_parent"]')
        self.assertEqual(status, 200)
        self.assertEqual(payload["sessions"][0]["info"]["id"], "ses_parent")


def connect_fixture(database):
    connection = sqlite3.connect(database)
    connection.execute("CREATE TABLE IF NOT EXISTS session_v2 (id TEXT PRIMARY KEY, payload TEXT NOT NULL)")
    connection.execute("CREATE TABLE IF NOT EXISTS session_message (session_id TEXT, content TEXT)")
    return connection


class SQLiteFixtureAPI:
    def __init__(self, connection, *, tamper=False):
        self.connection, self.tamper = connection, tamper

    def inventory_page(self, cursor=None):
        ids = self.connection.execute("SELECT id FROM session_v2 ORDER BY id").fetchall()
        return {"data": [{"id": identifier} for (identifier,) in ids], "cursor": {"next": None}}

    def export(self, identifier, _limit):
        raw, = self.connection.execute("SELECT payload FROM session_v2 WHERE id=?", (identifier,)).fetchone()
        record = history.decode(raw.encode())
        if self.tamper:
            record["messages"].reverse()
        return record

    def restore(self, record, directory):
        saved = copy.deepcopy(record)
        saved["info"]["location"] = {"directory": str(directory)}
        self.connection.execute("INSERT INTO session_v2 VALUES (?, ?)",
                                (saved["info"]["id"], history.encode(saved).decode()))
        self.connection.commit()
        return {"data": saved["info"]}


class OpenCodeSQLiteTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="oc-test-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()

    @contextlib.contextmanager
    def workspace_adapter(self, binary, role, volumes, project, scratch):
        address = self.root / (role + ".sock")
        request_root = volumes if role == "target" else project

        class SocketConnection(http.client.HTTPConnection):
            def connect(self):
                self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                self.sock.settimeout(self.timeout)
                self.sock.connect(str(address))

        def request(method, operation, raw=None):
            with contextlib.closing(SocketConnection("localhost", timeout=35)) as conn:
                conn.request(method, operation, raw, {"Content-Type": "application/json", "X-Trial-Workspace-Root": str(request_root)})
                with conn.getresponse() as response:
                    return response.status, response.read(history.MAX_BYTES + 1)

        command = [sys.executable, "-B", history.__file__, "--workspace-root", str(project), "--user-id", "7", "--instance-id", "42",
                   "serve-workspace-" + role, "--socket", str(address), "--storage-root", str(volumes),
                   "--scratch-root", str(scratch), "--binary", str(binary)]
        with subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE) as process:
            try:
                for _ in range(120):
                    if process.poll() is not None:
                        self.fail(process.stderr.read(2048).decode("utf-8", "replace"))
                    if address.exists():
                        break
                    time.sleep(.1)
                else:
                    self.fail("OpenCode workspace adapter did not open its socket")
                yield request
            finally:
                if process.poll() is None:
                    process.terminate()
                    process.wait(timeout=5)
                address.unlink(missing_ok=True)

    def test_snapshot_contains_committed_wal_rows(self):
        source = self.root / "source.db"
        with contextlib.closing(connect_fixture(source)) as connection:
            self.assertEqual(connection.execute("PRAGMA journal_mode=WAL").fetchone()[0], "wal")
            connection.execute("INSERT INTO session_v2 VALUES ('ses_test', '{}')")
            connection.commit()
            self.assertTrue(source.with_name(source.name + "-wal").exists())
            destination = self.root / "snapshot.db"
            snapshot(source, destination)
            with contextlib.closing(sqlite3.connect(destination)) as staged:
                self.assertEqual(staged.execute("SELECT id FROM session_v2").fetchall(), [("ses_test",)])
                self.assertEqual(staged.execute("PRAGMA journal_mode").fetchone()[0], "delete")
            self.assertFalse(destination.with_name(destination.name + "-wal").exists())

    def test_snapshot_rejects_non_v2_state(self):
        source = self.root / "old.db"
        with contextlib.closing(sqlite3.connect(source)) as connection:
            connection.execute("CREATE TABLE session (id TEXT)")
        with self.assertRaisesRegex(WorkspaceError, "registered layout"):
            snapshot(source, self.root / "snapshot.db")

    def test_snapshots_checkpointed_wal_from_read_only_storage(self):
        source = self.root / "source.db"
        with contextlib.closing(connect_fixture(source)) as connection:
            self.assertEqual(connection.execute("PRAGMA journal_mode=WAL").fetchone()[0], "wal")
            connection.execute("INSERT INTO session_v2 VALUES ('ses_checkpointed', '{}')")
            connection.commit()
        self.assertFalse(source.with_name(source.name + "-wal").exists())
        destination = self.root / "snapshot.db"
        with (patch.object(os, "ST_RDONLY", 1, create=True),
              patch.object(os, "statvfs", return_value=SimpleNamespace(f_flag=1), create=True)):
            snapshot(source, destination)
        with contextlib.closing(sqlite3.connect(destination)) as staged:
            self.assertEqual(staged.execute("SELECT id FROM session_v2").fetchall(), [("ses_checkpointed",)])
        self.assertFalse(source.with_name(source.name + "-shm").exists())

    @unittest.skipUnless(os.name == "posix" and Path("/proc/self/fd").is_dir(), "requires Linux workspace operations")
    def test_publish_only_verified_database_and_reopen_on_retry(self):
        data = self.root / "workspaces"
        home = data / "opencode/user-7/instance-42/home"
        home.mkdir(parents=True)
        scratch = self.root / "scratch"
        scratch.mkdir()
        store = WorkspaceStore(data, scratch, 7, 42)
        source_db = self.root / "source.db"
        with contextlib.closing(connect_fixture(source_db)) as source:
            source.execute("INSERT INTO session_v2 VALUES (?, ?)",
                           ("ses_parent", history.encode(session("ses_parent")).decode()))
            source.commit()
            package = history.capture(SQLiteFixtureAPI(source), SOURCE, 7, 42, ["ses_parent"])

        @contextlib.contextmanager
        def launcher(stage, *, tamper=False):
            with contextlib.closing(connect_fixture(stage / DATABASE_NAME)) as connection:
                yield SQLiteFixtureAPI(connection, tamper=tamper)

        corrupt = history.ManagedHistory(store, lambda stage: launcher(stage, tamper=True), TARGET, (7, 42))
        with self.assertRaisesRegex(history.HistoryError, "readback differs"):
            corrupt.target("restore", package)
        self.assertFalse((home / ".local").exists())
        target = history.ManagedHistory(store, launcher, TARGET, (7, 42))
        self.assertNotIn("published_workspace", target.target("preflight", package))
        self.assertFalse(store.has_database())
        result = target.target("restore", package)
        destination = home / ".local/share/opencode" / DATABASE_NAME
        self.assertTrue(result["published_workspace"])
        dest_info = destination.stat()
        self.assertEqual(dest_info.st_nlink, 1)
        self.assertEqual(dest_info.st_mode & 0o777, 0o600)
        self.assertEqual(target.target("restore", package), result)
        self.assertEqual(target.target("verify", package), result)
        self.assertEqual(destination.stat().st_ino, dest_info.st_ino)
        self.assertFalse(store.publish(source_db))
        self.assertEqual(list(destination.parent.iterdir()), [destination])
        self.assertEqual(list(scratch.iterdir()), [])

    @unittest.skipUnless(os.name == "posix" and os.environ.get("OPENCODE_TRIAL_TEST_LEGACY_BINARY"),
                         "requires a Linux OpenCode 1.18.13 binary")
    def test_real_legacy_opencode_restores_git_project_and_native_messages(self):
        binary = Path(os.environ["OPENCODE_TRIAL_TEST_LEGACY_BINARY"]).resolve(strict=True)
        source, target, scratch, seed = (self.root / name for name in ("source", "target", "scratch", "seed"))
        source_project, target_project = source / "checkout", target / "renamed-checkout"
        source_child, target_child = source_project / "nested/subdirectory", target_project / "nested/subdirectory"
        outside = self.root / "outside"
        home = Path("opencode/user-7/instance-42/home")
        relative_database = home / ".local/share/opencode" / DATABASE_NAME
        source_db, target_db = source / relative_database, target / relative_database
        for directory in (source_child, source_db.parent, target / home, outside, scratch, seed):
            directory.mkdir(parents=True)
        subprocess.run(["git", "init", "-q", str(source_project)], check=True)
        subprocess.run(["git", "-C", str(source_project), "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test",
                        "commit", "--allow-empty", "-qm", "backup fixture"], check=True)
        project_id = subprocess.check_output(["git", "-C", str(source_project), "rev-parse", "HEAD"], text=True).strip()
        subprocess.run(["git", "clone", "--quiet", "--no-hardlinks", str(source_project), str(target_project)], check=True)
        target_child.mkdir(parents=True)

        parent, child, foreign = "ses_legacy_parent", "ses_legacy_child", "ses_legacy_foreign"
        model = {"providerID": "fixture", "modelID": "fixture"}
        messages = []
        for name, role, text in (("ask", "user", "请检查工作区"), ("reply", "assistant", "已恢复")):
            identifier = "msg_legacy_" + name
            native = {"id": identifier, "sessionID": child, "role": role, "agent": "build",
                      "time": {"created": 1000 + 500 * len(messages)}}
            if role == "user":
                native["model"] = model
            else:
                native.update(model, parentID="msg_legacy_ask", mode="build", finish="stop", cost=0,
                              path={"cwd": str(source_child), "root": str(source_project)},
                              tokens={"input": 1, "output": 1, "reasoning": 0, "cache": {"read": 0, "write": 0}})
            messages.append({"info": native,
                             "parts": [{"id": "prt_legacy_" + name, "messageID": identifier, "sessionID": child,
                                        "type": "text", "text": text}]})
        variables = history.isolated_environment(seed)
        for identifier, cwd, parent_id, transcript in ((parent, source_project, None, []), (child, source_child, parent, messages),
                                                      (foreign, outside, None, [])):
            native = {"id": identifier, "slug": identifier, "projectID": "global", "directory": str(cwd),
                      "title": identifier, "version": history.LEGACY_VERSION, "time": {"created": 1000, "updated": 1500}}
            if parent_id:
                native["parentID"] = parent_id
            transfer = seed / "fixture.json"
            transfer.write_bytes(history.encode({"info": native, "messages": transcript}))
            completed = subprocess.run([str(binary), "--pure", "import", str(transfer)], cwd=cwd, env=variables,
                                       stdin=subprocess.DEVNULL, capture_output=True, timeout=15)
            self.assertEqual(completed.returncode, 0, completed.stderr[:2000].decode("utf-8", "replace"))
        snapshot(seed / DATABASE_NAME, source_db, required_tables=OPENCODE_LEGACY_TABLES)

        binding = (7, 42)

        def adapter(path, project):
            store = WorkspaceStore(path, scratch, *binding, tables=OPENCODE_LEGACY_TABLES)
            return history.ManagedHistory(store, lambda stage: history.isolated_legacy_api(binary, stage), project, binding)

        with self.workspace_adapter(binary, "source", source, source_project, scratch) as request:
            status, inventory = request("GET", "/inventory/7/42")
            self.assertEqual(status, 200, inventory)
            inventory = history.decode(inventory)["sessions"]
            self.assertEqual({row["id"] for row in inventory}, {parent, child})
            status, raw = request("POST", "/capture/7/42", history.encode([child]))
            self.assertEqual(status, 200, raw)
        package = history.decode(raw)
        self.assertEqual(package["storage"], history.LEGACY_STORAGE)
        self.assertEqual(package["sessions"][1]["info"]["legacy_project"], {"id": project_id, "directory": str(source_project)})
        with self.assertRaisesRegex(history.HistoryError, "different storage layouts"):
            history.restore(SQLiteFixtureAPI(None), target_project, *binding, raw)
        destination = adapter(target, target_project)
        with self.workspace_adapter(binary, "target", target, target_project, scratch) as request:
            self.assertEqual(request("GET", "/healthz")[0], 200)
            status, planned = request("POST", "/preflight/7/42", raw)
            self.assertEqual(status, 200, planned)
            planned = history.decode(planned)
            self.assertEqual((planned["sessions"], planned["messages"]), (2, 2))
            self.assertFalse(target_db.exists())
            status, restored = request("POST", "/restore/7/42", raw)
            self.assertEqual(status, 200, restored)
            inode = target_db.stat().st_ino
            self.assertEqual(history.decode(restored)["transcript_sha256"], planned["transcript_sha256"])
            self.assertEqual(request("POST", "/restore/7/42", raw), (200, restored))
            self.assertEqual(target_db.stat().st_ino, inode)
        with destination.source() as api:
            record = api.export(child, 65536)
        self.assertEqual(record["info"]["legacy_project"], {"id": project_id, "directory": str(target_project)})
        self.assertEqual(record["info"]["location"]["directory"], str(target_child))
        self.assertEqual(record["info"]["path"], "nested/subdirectory")
        self.assertEqual([msg["parts"][0]["text"] for msg in record["messages"]], ["请检查工作区", "已恢复"])
        self.assertEqual(list(scratch.iterdir()), [])

        live = self.root / "readback"
        live.mkdir()
        variables = history.isolated_environment(live)
        variables["OPENCODE_DB"] = str(target_db)
        token = base64.b64encode(f'opencode:{variables["OPENCODE_SERVER_PASSWORD"]}'.encode()).decode()
        with socket.socket() as reservation:
            reservation.bind(("127.0.0.1", 0))
            port = reservation.getsockname()[1]
        with subprocess.Popen([str(binary), "--pure", "serve", "--hostname", "127.0.0.1", "--port", str(port)],
                              cwd=target_project, env=variables, stdin=subprocess.DEVNULL,
                              stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) as process:
            try:
                api = history.NativeAPI(port, "Basic " + token)
                for _ in range(80):
                    self.assertIsNone(process.poll())
                    try:
                        api.request("GET", "/global/health")
                    except OSError:
                        time.sleep(.1)
                        continue
                    break
                else:
                    self.fail("legacy OpenCode readback API did not start")
                query = "?" + urlencode({"directory": str(target_child)})
                stored = api.request("GET", f"/session/{child}{query}")
                self.assertEqual(stored["projectID"], project_id)
                self.assertEqual(stored["directory"], str(target_child))
                seen = api.request("GET", f"/session/{child}/message{query}")
                self.assertEqual([msg["parts"][0]["text"] for msg in seen], ["请检查工作区", "已恢复"])
            finally:
                process.terminate()
                process.wait(timeout=5)

    @unittest.skipUnless(os.name == "posix" and os.environ.get("OPENCODE_TRIAL_TEST_LEGACY_BINARY"),
                         "requires a Linux OpenCode 1.18.13 binary")
    def test_legacy_open_code_full_selection_fits_management_preflight(self):
        binary = Path(os.environ["OPENCODE_TRIAL_TEST_LEGACY_BINARY"]).resolve(strict=True)
        target, scratch = self.root / "target", self.root / "scratch"
        home = target / "opencode/user-7/instance-42/home"
        home.mkdir(parents=True)
        scratch.mkdir()
        project = PurePosixPath("/config/workspace/project")
        state = dict.fromkeys(history.LEGACY_SESSION_STATE)
        state.update(version=history.LEGACY_VERSION, time_created=1000, time_updated=1500, cost=0.0,
                     tokens_input=0, tokens_output=0, tokens_reasoning=0, tokens_cache_read=0, tokens_cache_write=0)
        sessions = []
        for index in range(history.MAX_SELECTED):
            suffix = f"bulk_{index:03}"
            session_id, message_id, part_id = (prefix + suffix for prefix in ("ses_", "msg_", "prt_"))
            info = {"id": session_id, "title": suffix, "location": {"directory": str(project)},
                    "legacy_project": {"id": "global", "directory": "/"}, "legacy_state": {**state, "slug": suffix}}
            message = {"id": message_id, "type": "user", "legacy_time": [1000, 1500], "legacy_part_times": [[1000, 1500]],
                       "info": {"id": message_id, "sessionID": session_id, "role": "user", "time": {"created": 1000}},
                       "parts": [{"id": part_id, "sessionID": session_id, "messageID": message_id, "type": "text", "text": suffix}]}
            sessions.append({"info": info, "messages": [message]})
        expected = history.receipt(sessions, project, history.LEGACY_STORAGE)
        raw = history.encode({"format": history.FORMAT, "storage": history.LEGACY_STORAGE, "user_id": 7, "instance_id": 42,
                              "source_root": str(project), "sessions": sessions, "transcript_sha256": expected["transcript_sha256"]})
        with self.workspace_adapter(binary, "target", target, project, scratch) as request:
            start = time.monotonic()
            status, planned = request("POST", "/preflight/7/42", raw)
            elapsed = time.monotonic() - start
            self.assertEqual(status, 200, planned)
            self.assertLess(elapsed, 45)
            self.assertEqual(list(home.iterdir()), [])
            status, restored = request("POST", "/restore/7/42", raw)
            self.assertEqual(status, 200, restored)
            self.assertEqual(history.decode(restored), {**expected, "project_root": str(project), "published_workspace": True})
            print(f"Verified {history.MAX_SELECTED} legacy sessions, preflight {elapsed:.2f}s", flush=True)
        with self.workspace_adapter(binary, "source", target, project, scratch) as request:
            selected = [session["info"]["id"] for session in sessions]
            status, captured = request("POST", "/capture/7/42", history.encode(selected))
            self.assertEqual(status, 200, captured)
            self.assertEqual(history.decode(captured)["transcript_sha256"], expected["transcript_sha256"])

    @unittest.skipUnless(os.name == "posix" and Path("/proc/self/fd").is_dir(), "requires Linux workspace operations")
    def test_refuses_symlink_ancestors_and_orphan_journals(self):
        data = self.root / "workspaces"
        home = data / "opencode/user-7/instance-42/home"
        home.mkdir(parents=True)
        other = self.root / "other"
        other.mkdir()
        (home / ".local").symlink_to(other, target_is_directory=True)
        store = WorkspaceStore(data, self.root, 7, 42)
        with self.assertRaises(OSError):
            store.has_database()
        (home / ".local").unlink()
        database_dir = home / ".local/share/opencode"
        database_dir.mkdir(parents=True)
        (database_dir / (DATABASE_NAME + "-wal")).write_bytes(b"unexpected")
        with self.assertRaisesRegex(WorkspaceError, "without its database"):
            store.has_database()

    @unittest.skipUnless(os.name == "posix" and os.environ.get("OPENCODE_TRIAL_TEST_BINARY"),
                         "requires a Linux OpenCode v2.0.27 binary")
    def test_real_opencode_publishes_and_reopens_selected_transcript(self):
        binary = Path(os.environ["OPENCODE_TRIAL_TEST_BINARY"]).resolve(strict=True)
        source, target, scratch, seed = (self.root / name for name in ("source", "target", "scratch", "seed"))
        source_project, target_project = source / "project", target / "project"
        source_child = source_project / "child"
        home = Path("opencode/user-7/instance-42/home")
        relative_database = home / ".local/share/opencode" / DATABASE_NAME
        source_db, target_db = source / relative_database, target / relative_database
        for directory in (source_child, source_db.parent, target / home, scratch, seed):
            directory.mkdir(parents=True)

        def launch(stage):
            return history.isolated_native_api(binary, stage)

        child_id = "ses_trial_child_00001"
        messages = [
            {"id": "msg_trial_question", "type": "user", "text": "请检查工作区", "time": {"created": 1000}},
            {"id": "msg_trial_answer", "type": "assistant", "agent": "build",
             "model": {"id": "fixture", "providerID": "fixture"},
             "content": [{"type": "text", "text": "已检查"}], "finish": "stop",
             "time": {"created": 1500, "completed": 2000}},
        ]
        with launch(seed) as api:
            parent = api.request("POST", "/api/session", {"location": {"directory": str(source_project)},
                                                          "title": "Parent"})["data"]
            api.request("POST", "/api/session", {"location": {"directory": str(self.root)}, "title": "Outside"})
            child = {**parent, "id": child_id, "parentID": parent["id"], "title": "Child"}
            api.restore({"info": child, "messages": messages}, source_child)
        snapshot(seed / DATABASE_NAME, source_db)

        binding = (7, 42)
        origin = history.ManagedHistory(WorkspaceStore(source, scratch, *binding), launch, source_project, binding)
        with origin.source() as api:
            options = history.source_inventory(api, source_project, "")["sessions"]
            self.assertEqual({option["id"] for option in options}, {parent["id"], child_id})
            package = history.capture(api, source_project, *binding, [child_id])

        restored = history.ManagedHistory(WorkspaceStore(target, scratch, *binding), launch, target_project, binding)
        preflight = restored.target("preflight", package)
        self.assertEqual((preflight["sessions"], preflight["messages"]), (2, 2))
        self.assertFalse(target_db.exists())
        receipt = restored.target("restore", package)
        inode = target_db.stat().st_ino
        self.assertTrue(receipt["published_workspace"])
        self.assertEqual(receipt["transcript_sha256"], preflight["transcript_sha256"])
        self.assertEqual(restored.target("restore", package), receipt)
        self.assertEqual(target_db.stat().st_ino, inode)
        with restored.source() as api:
            readback = api.export(child_id, 65536)
        self.assertEqual(readback["info"]["location"]["directory"], str(target_project / "child"))
        self.assertEqual(readback["messages"], messages)
        self.assertEqual(list(scratch.iterdir()), [])
        with self.workspace_adapter(binary, "target", target, target_project, scratch) as request:
            self.assertEqual(request("GET", "/healthz")[0], 200)


if __name__ == "__main__":
    unittest.main()
