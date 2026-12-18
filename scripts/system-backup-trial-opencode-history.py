#!/usr/bin/env python3
"""Transfer selected sessions through OpenCode's native API or legacy SQLite store.

The caller supplies an instance-bound loopback endpoint. For restore it must
point at a disposable OpenCode store prepared for this instance. Only a
successful independent readback qualifies that store for publication.
"""

import argparse
import base64
import contextlib
import errno
import hashlib
import http.client
from http.server import BaseHTTPRequestHandler
import json
import os
from pathlib import Path, PurePosixPath
import re
import secrets
import socket
import socketserver
import sqlite3
import stat
import subprocess
import sys
import tempfile
import time
from urllib.parse import parse_qs, urlencode

from system_backup_trial_opencode_store import (
    DATABASE_NAME, OPENCODE_LEGACY_TABLES, WorkspaceError, WorkspaceStore, canonical_directory,
)


FORMAT = "clawmanager-trial-opencode-history.v1"
MAX_BYTES = 24 * 1024 * 1024
MAX_SELECTED = 64
MAX_SESSIONS = 256
PAGE_SIZE = 100
MAX_INVENTORY = 10000
SESSION_ID = re.compile(r"ses_[A-Za-z0-9_-]{1,252}")
MESSAGE_ID = re.compile(r"msg_[A-Za-z0-9_-]{1,252}")
PART_ID = re.compile(r"prt_[A-Za-z0-9_-]{1,252}")
GIT_PROJECT_ID = re.compile(r"(?:[0-9a-f]{40}|[0-9a-f]{64})")
TRANSFER_PATH = "/api/experimental/session"
OPENCODE_VERSION = "2.0.27"
LEGACY_VERSION = "1.18.13"
LEGACY_STORAGE = "legacy-sqlite-v1"
LEGACY_SESSION_STATE = (
    "slug", "version", "share_url", "summary_additions", "summary_deletions", "summary_files", "summary_diffs",
    "metadata", "cost", "tokens_input", "tokens_output", "tokens_reasoning", "tokens_cache_read", "tokens_cache_write",
    "revert", "permission", "agent", "model", "time_created", "time_updated", "time_compacting", "time_archived",
)


class HistoryError(Exception):
    pass


def encode(value):
    return json.dumps(value, ensure_ascii=False, allow_nan=False, sort_keys=True,
                      separators=(",", ":")).encode("utf-8")


def decode(raw):
    def unique(pairs):
        result = dict(pairs)
        if len(result) != len(pairs):
            raise HistoryError("duplicate JSON field")
        return result

    def reject_number(_value):
        raise HistoryError("invalid JSON number")

    return json.loads(raw.decode("utf-8"), object_pairs_hook=unique, parse_constant=reject_number)


def session_id(value):
    if not isinstance(value, str) or SESSION_ID.fullmatch(value) is None:
        raise HistoryError("invalid OpenCode session ID")
    return value


def absolute_directory(value):
    if not isinstance(value, str) or not value.startswith("/") or value.startswith("//") or "\\" in value:
        raise HistoryError("invalid workspace directory")
    directory = PurePosixPath(value)
    if str(directory) != value or ".." in directory.parts or any(ord(ch) < 32 or ord(ch) == 127 for ch in value):
        raise HistoryError("invalid workspace directory")
    return directory


def relative_directory(root, value):
    directory = absolute_directory(value)
    if not directory.is_relative_to(root):
        raise HistoryError("OpenCode session belongs to a different workspace")
    return str(directory.relative_to(root))


def read_authorization(path):
    if path is None:
        return None
    with path.open("rb") as file:
        raw = file.read(4097).rstrip(b"\r\n")
    if len(raw) > 4096 or re.fullmatch(rb"(?:Basic|Bearer) [A-Za-z0-9._~+/=-]+", raw) is None:
        raise HistoryError("invalid native authorization file")
    return raw.decode("ascii")


class NativeAPI:
    storage = ""

    def __init__(self, port, authorization=None):
        if not 0 < port <= 65535:
            raise HistoryError("invalid native port")
        self.port = port
        self.authorization = authorization
        self.deadline = time.monotonic() + 120

    def request(self, method, path, body=None, *, limit=MAX_BYTES):
        remaining = self.deadline - time.monotonic()
        if remaining <= 0:
            raise HistoryError("native transfer deadline exceeded")
        headers = {"Accept": "application/json"}
        if self.authorization:
            headers["Authorization"] = self.authorization
        if body is not None:
            headers["Content-Type"] = "application/json"
            body = encode(body)
            if len(body) > MAX_BYTES:
                raise HistoryError("native request exceeds the trial size limit")
        connection = http.client.HTTPConnection("127.0.0.1", self.port, timeout=min(10, remaining))
        try:
            connection.request(method, path, body, headers)
            with connection.getresponse() as response:
                if response.status != 200:
                    raise HistoryError(f"native OpenCode request returned HTTP {response.status}")
                data = bytearray()
                while len(data) <= limit:
                    remaining = self.deadline - time.monotonic()
                    if remaining <= 0:
                        raise HistoryError("native transfer deadline exceeded")
                    if connection.sock is not None:
                        connection.sock.settimeout(min(10, remaining))
                    block = response.read1(min(65536, limit + 1 - len(data)))
                    if not block:
                        return decode(data)
                    data.extend(block)
                raise HistoryError("native response exceeds the trial size limit")
        finally:
            connection.close()

    def export(self, identifier, limit):
        response = self.request("GET", f"{TRANSFER_PATH}/{session_id(identifier)}/export", limit=limit)
        if not isinstance(response, dict) or not isinstance(response.get("data"), dict):
            raise HistoryError("native OpenCode export is missing its data envelope")
        return response["data"]

    def restore(self, record, directory):
        return self.request("POST", f"{TRANSFER_PATH}/import",
                            {**record, "location": {"directory": str(directory)}})

    def inventory_page(self, cursor=None):
        params = {"limit": PAGE_SIZE}
        if cursor is not None:
            params["cursor"] = cursor
        return self.request("GET", "/api/session?" + urlencode(params), limit=1 << 20)


def legacy_project(info, root):
    project = info.get("legacy_project")
    if not isinstance(project, dict) or project.keys() != {"id", "directory"} or not isinstance(project["id"], str):
        raise HistoryError("invalid legacy OpenCode project")
    identity, worktree = project["id"], absolute_directory(project["directory"])
    if identity == "global" and worktree == PurePosixPath("/"):
        return identity, str(worktree)
    if (GIT_PROJECT_ID.fullmatch(identity) is None or not worktree.is_relative_to(root)
            or not absolute_directory(info["location"]["directory"]).is_relative_to(worktree)):
        raise HistoryError("legacy OpenCode Git project is outside the registered workspace")
    return identity, str(worktree.relative_to(root))


def legacy_times(value):
    return isinstance(value, list) and len(value) == 2 and all(type(item) is int and 0 <= item < 2**63 for item in value)


def legacy_json(value):
    data = decode(value.encode()) if isinstance(value, str) else None
    if not isinstance(data, dict):
        raise HistoryError("invalid legacy OpenCode SQLite transcript field")
    return data


def parse_record(record, root, storage=""):
    if not isinstance(record, dict) or record.keys() != {"info", "messages"}:
        raise HistoryError("invalid native OpenCode export")
    info, messages = record["info"], record["messages"]
    if not isinstance(info, dict) or not isinstance(messages, list):
        raise HistoryError("invalid native OpenCode transcript")
    identifier = session_id(info.get("id"))
    parent = info.get("parentID")
    if parent is not None:
        session_id(parent)
    location = info.get("location")
    if not isinstance(location, dict):
        raise HistoryError("OpenCode session location is missing")
    directory = relative_directory(root, location.get("directory"))
    title = info.get("title")
    if title is not None and not isinstance(title, str):
        raise HistoryError("invalid native session title")
    if storage == LEGACY_STORAGE:
        legacy_project(info, root)
        state = info.get("legacy_state")
        if (not isinstance(state, dict) or set(state) != set(LEGACY_SESSION_STATE)
                or any(value is not None and type(value) not in (str, int, float) for value in state.values())
                or any(type(value) is int and not -2**63 <= value < 2**63 for value in state.values())
                or not legacy_times([state["time_created"], state["time_updated"]])):
            raise HistoryError("invalid legacy OpenCode session state")
    message_ids = set()
    part_ids = set()
    for message in messages:
        message_id = message.get("id") if isinstance(message, dict) else None
        if (not isinstance(message_id, str) or MESSAGE_ID.fullmatch(message_id) is None
                or message_id in message_ids or not isinstance(message.get("type"), str) or not message["type"]):
            raise HistoryError("invalid or duplicate native message")
        message_ids.add(message_id)
        if storage == LEGACY_STORAGE:
            native = message.get("info")
            times = message.get("legacy_part_times")
            if (not isinstance(native, dict) or native.get("id") != message_id or native.get("sessionID") != identifier
                    or native.get("role") != message["type"] or not isinstance(message.get("parts"), list)
                    or not legacy_times(message.get("legacy_time")) or not isinstance(times, list)
                    or len(times) != len(message["parts"]) or not all(map(legacy_times, times))):
                raise HistoryError("invalid legacy OpenCode message identity")
            for part in message["parts"]:
                part_id = part.get("id") if isinstance(part, dict) else None
                if (not isinstance(part_id, str) or PART_ID.fullmatch(part_id) is None or part_id in part_ids
                        or part.get("messageID") != message_id or part.get("sessionID") != identifier):
                    raise HistoryError("invalid or duplicate legacy OpenCode message part")
                part_ids.add(part_id)
    return identifier, parent, directory, title, messages


def ordered_records(records):
    # Source and target use the same order and validation, including retries.
    ordered = []
    complete = set()
    for identifier in sorted(records):
        lineage = []
        visiting = set()
        while identifier is not None and identifier not in complete:
            if identifier in visiting or identifier not in records:
                raise HistoryError("invalid or incomplete OpenCode session lineage")
            visiting.add(identifier)
            lineage.append(identifier)
            identifier = records[identifier]["info"].get("parentID")
        ordered.extend(records[item] for item in reversed(lineage))
        complete.update(visiting)
    return ordered


def receipt(records, root, storage=""):
    ordered = sorted(records, key=lambda record: record["info"]["id"])
    transcript = [parse_record(record, root, storage) for record in ordered]
    digest_input = transcript
    if storage == LEGACY_STORAGE:
        digest_input = [(row, legacy_project(record["info"], root), record["info"]["legacy_state"])
                        for row, record in zip(transcript, ordered)]
    return {"sessions": len(transcript), "messages": sum(len(row[-1]) for row in transcript),
            "transcript_sha256": hashlib.sha256(encode(digest_input)).hexdigest()}


def capture(api, root, user_id, instance_id, selected):
    if not 0 < len(selected) <= MAX_SELECTED or len(set(map(session_id, selected))) != len(selected):
        raise HistoryError("invalid OpenCode session selection")
    records = {}
    storage = getattr(api, "storage", "")
    remaining = MAX_BYTES
    for identifier in selected:
        while identifier is not None and identifier not in records:
            if len(records) == MAX_SESSIONS or remaining <= 0:
                raise HistoryError("OpenCode session lineage exceeds the trial limit")
            record = api.export(identifier, remaining)
            actual, parent, _, _, _ = parse_record(record, root, storage)
            if actual != identifier:
                raise HistoryError("native export returned a different session")
            records[identifier] = record
            remaining -= len(encode(record)) + 1
            identifier = parent
    sessions = ordered_records(records)
    payload = {"format": FORMAT, "user_id": user_id, "instance_id": instance_id, "source_root": str(root),
               "sessions": sessions, "transcript_sha256": receipt(sessions, root, storage)["transcript_sha256"]}
    if storage:
        payload["storage"] = storage
    payload = encode(payload)
    if len(payload) > MAX_BYTES:
        raise HistoryError("OpenCode history exceeds the trial size limit")
    return payload


def inventory_rows(api, limit):
    rows = {}
    cursors = set()
    cursor = None
    while True:
        page = api.inventory_page(cursor)
        if not isinstance(page, dict) or not isinstance(page.get("data"), list) or len(page["data"]) > PAGE_SIZE:
            raise HistoryError("invalid native OpenCode session list")
        for row in page["data"]:
            identifier = session_id(row.get("id") if isinstance(row, dict) else None)
            if identifier in rows:
                raise HistoryError("duplicate session in native OpenCode inventory")
            rows[identifier] = row
            if len(rows) > limit:
                raise HistoryError("OpenCode inventory exceeds the expected size")
        if not isinstance(page.get("cursor"), dict):
            raise HistoryError("native OpenCode cursor is missing")
        cursor = page["cursor"].get("next")
        if cursor is None:
            return rows
        if (not page["data"] or not isinstance(cursor, str) or not 0 < len(cursor) <= 2048 or cursor in cursors):
            raise HistoryError("invalid native OpenCode pagination")
        cursors.add(cursor)


def source_inventory(api, root, after):
    if after:
        session_id(after)
    rows = inventory_rows(api, MAX_INVENTORY)
    options = []
    for identifier, row in sorted(rows.items()):
        if identifier <= after:
            continue
        location = row.get("location")
        if not isinstance(location, dict):
            raise HistoryError("OpenCode inventory location is missing")
        if not absolute_directory(location.get("directory")).is_relative_to(root):
            continue
        title = row.get("title")
        if title is not None and not isinstance(title, str):
            raise HistoryError("invalid native session title")
        options.append({"id": identifier, "title": title[:160] if title else ""})
        if len(options) > PAGE_SIZE:
            return {"sessions": options[:PAGE_SIZE], "next": options[PAGE_SIZE - 1]["id"]}
    return {"sessions": options, "next": ""}


def read_backup(raw, user_id, instance_id):
    if len(raw) > MAX_BYTES:
        raise HistoryError("OpenCode history exceeds the trial size limit")
    payload = decode(raw)
    if (not isinstance(payload, dict) or payload.get("format") != FORMAT or type(payload.get("user_id")) is not int
            or type(payload.get("instance_id")) is not int or payload["user_id"] != user_id
            or payload["instance_id"] != instance_id or not isinstance(payload.get("sessions"), list)
            or not 0 < len(payload["sessions"]) <= MAX_SESSIONS):
        raise HistoryError("OpenCode history does not match the target instance")
    source = absolute_directory(payload.get("source_root"))
    storage = payload.get("storage", "")
    if storage not in ("", LEGACY_STORAGE):
        raise HistoryError("unsupported OpenCode backup storage")
    records = {}
    for record in payload["sessions"]:
        identifier, _, _, _, _ = parse_record(record, source, storage)
        if identifier in records:
            raise HistoryError("duplicate session in OpenCode backup")
        records[identifier] = record
    ordered = ordered_records(records)
    expected = receipt(ordered, source, storage)
    if payload.get("transcript_sha256") != expected["transcript_sha256"]:
        raise HistoryError("OpenCode transcript digest differs")
    return source, ordered, expected, storage

def restore(api, root, user_id, instance_id, raw, *, operation="restore"):
    source, ordered, expected, storage = read_backup(raw, user_id, instance_id)
    if storage != getattr(api, "storage", ""):
        raise HistoryError("OpenCode backup and target use different storage layouts")
    records = {row["info"]["id"] for row in ordered}
    existing = inventory_rows(api, len(records)).keys()
    if not existing and operation == "preflight":
        return expected
    if not existing and operation == "restore":
        for record in ordered:
            identifier, _, directory, _, _ = parse_record(record, source, storage)
            restored = api.restore(record, root / directory)
            info = restored.get("data") if isinstance(restored, dict) else None
            if not isinstance(info, dict) or info.get("id") != identifier:
                raise HistoryError("OpenCode imported a different session")
        existing = inventory_rows(api, len(records)).keys()
    if existing != records:
        raise HistoryError("OpenCode target session inventory differs")

    remaining = MAX_BYTES
    observed = []
    for identifier in sorted(records):
        if remaining <= 0:
            raise HistoryError("OpenCode target readback exceeds the trial size limit")
        record = api.export(identifier, remaining)
        readback_id, _, _, _, _ = parse_record(record, root, storage)
        if readback_id != identifier:
            raise HistoryError("native readback returned a different session")
        remaining -= len(encode(record)) + 1
        observed.append(record)
    if remaining < 0 or receipt(observed, root, storage) != expected:
        raise HistoryError("independent OpenCode transcript readback differs")
    return expected


class LegacyAPI:
    storage = LEGACY_STORAGE

    def __init__(self, stage):
        self.database = stage / DATABASE_NAME
        self.deadline = time.monotonic() + 120

    @contextlib.contextmanager
    def connect(self, *, read_only=True):
        if time.monotonic() >= self.deadline:
            raise HistoryError("legacy OpenCode transfer deadline exceeded")
        uri = self.database.as_uri() + ("?mode=ro" if read_only else "?mode=rw")
        with contextlib.closing(sqlite3.connect(uri, uri=True, timeout=5)) as conn:
            conn.row_factory = sqlite3.Row
            conn.set_progress_handler(lambda: time.monotonic() >= self.deadline, 10000)
            yield conn

    def inventory_page(self, cursor=None):
        with self.connect() as conn:
            rows = conn.execute("SELECT id, substr(title,1,160), directory FROM session WHERE id>? ORDER BY id LIMIT ?",
                                (cursor or "", PAGE_SIZE + 1)).fetchall()
        return {"data": [{"id": identifier, "title": title, "location": {"directory": directory}}
                         for identifier, title, directory in rows[:PAGE_SIZE]],
                "cursor": {"next": rows[PAGE_SIZE - 1][0] if len(rows) > PAGE_SIZE else None}}

    def export(self, identifier, limit):
        identifier = session_id(identifier)
        columns = ",".join("s." + field for field in LEGACY_SESSION_STATE)
        with self.connect() as conn:
            session = conn.execute("SELECT s.id,s.title,s.directory,s.path,s.parent_id,p.id AS project,p.worktree," + columns +
                                   " FROM session s JOIN project p ON p.id=s.project_id WHERE s.id=?", (identifier,)).fetchone()
            size = conn.execute("SELECT (SELECT total(length(CAST(data AS BLOB))) FROM message WHERE session_id=?) + "
                                "(SELECT total(length(CAST(data AS BLOB))) FROM part WHERE session_id=?)",
                                (identifier, identifier)).fetchone()[0]
            if session is None or size > limit:
                raise HistoryError("legacy OpenCode session is missing or exceeds the trial size limit")
            messages = {}
            for row in conn.execute("SELECT id,data,time_created,time_updated FROM message WHERE session_id=? ORDER BY time_created,id",
                                    (identifier,)):
                info = {**legacy_json(row["data"]), "id": row["id"], "sessionID": identifier}
                messages[row["id"]] = {"id": row["id"], "type": info.get("role"), "info": info, "parts": [],
                                       "legacy_time": [row["time_created"], row["time_updated"]], "legacy_part_times": []}
            for row in conn.execute("SELECT id,message_id,data,time_created,time_updated FROM part WHERE session_id=? ORDER BY id",
                                    (identifier,)):
                entry = messages.get(row["message_id"])
                if entry is None:
                    raise HistoryError("legacy OpenCode part has no message in its session")
                entry["parts"].append({**legacy_json(row["data"]), "id": row["id"], "sessionID": identifier,
                                       "messageID": row["message_id"]})
                entry["legacy_part_times"].append([row["time_created"], row["time_updated"]])
        info = {"id": identifier, "title": session["title"], "path": session["path"], "location": {"directory": session["directory"]},
                "legacy_project": {"id": session["project"], "directory": session["worktree"]},
                "legacy_state": {field: session[field] for field in LEGACY_SESSION_STATE}}
        if session["parent_id"] is not None:
            info["parentID"] = session["parent_id"]
        record = {"info": info, "messages": list(messages.values())}
        if len(encode(record)) > limit:
            raise HistoryError("legacy OpenCode response exceeds the trial size limit")
        return record

    def restore(self, record, directory):
        info = record["info"]
        source_directory = absolute_directory(info["location"]["directory"])
        project, state = info["legacy_project"], info["legacy_state"]
        identity = project["id"]
        identifier = session_id(info["id"])
        worktree = PurePosixPath("/")
        if identity != "global":
            source_worktree = absolute_directory(project["directory"])
            subdirectory = source_directory.relative_to(source_worktree)
            worktree = directory.parents[len(subdirectory.parts) - 1] if subdirectory.parts else directory
        relative = directory.relative_to(worktree)
        path = "" if not relative.parts else relative.as_posix()
        fields = ("id", "project_id", "parent_id", "directory", "path", "title", *LEGACY_SESSION_STATE)
        values = (identifier, identity, info.get("parentID"), str(directory), path, info["title"],
                  *(state[field] for field in LEGACY_SESSION_STATE))
        placeholders = ",".join("?" for _ in fields)
        # Write only to the version-pinned staging store. Native v1 CLI imports relocate to their process CWD.
        with self.connect(read_only=False) as conn, conn:
            conn.execute("PRAGMA foreign_keys=ON")
            conn.execute("INSERT INTO project(id,worktree,vcs,time_created,time_updated,sandboxes) VALUES (?,?,?,?,?,'[]') "
                         "ON CONFLICT(id) DO NOTHING", (identity, str(worktree), None if identity == "global" else "git",
                                                       state["time_created"], state["time_updated"]))
            bound = conn.execute("SELECT worktree FROM project WHERE id=?", (identity,)).fetchone()[0]
            if bound != str(worktree):
                raise HistoryError("legacy OpenCode project binding differs from the archive")
            conn.execute(f"INSERT INTO session({','.join(fields)}) VALUES ({placeholders})", values)
            for entry in record["messages"]:
                message = dict(entry["info"])
                message.pop("id")
                message.pop("sessionID")
                conn.execute("INSERT INTO message(id,session_id,time_created,time_updated,data) VALUES (?,?,?,?,?)",
                             (entry["id"], identifier, *entry["legacy_time"], encode(message).decode()))
                parts = []
                for native, times in zip(entry["parts"], entry["legacy_part_times"]):
                    part = dict(native)
                    part_id = part.pop("id")
                    part.pop("messageID")
                    part.pop("sessionID")
                    parts.append((part_id, entry["id"], identifier, *times, encode(part).decode()))
                conn.executemany("INSERT INTO part(id,message_id,session_id,time_created,time_updated,data) VALUES (?,?,?,?,?,?)", parts)
        return {"data": {"id": identifier}}


def isolated_environment(stage):
    password = secrets.token_hex(32)
    variables = {
        "PATH": os.defpath,
        "OPENCODE_DB": str(stage / DATABASE_NAME),
        "OPENCODE_CONFIG_DIR": str(stage / "config"),
        "OPENCODE_DISABLE_PROJECT_CONFIG": "1",
        "OPENCODE_DISABLE_MODELS_FETCH": "1",
        "OPENCODE_DISABLE_FILEWATCHER": "1",
        "OPENCODE_DISABLE_AUTOUPDATE": "1",
        "OPENCODE_SERVER_USERNAME": "opencode",
        "OPENCODE_SERVER_PASSWORD": password,
        "OPENCODE_PASSWORD": password,
    }
    for variable, item in (("HOME", "home"), ("XDG_CACHE_HOME", "cache"), ("XDG_CONFIG_HOME", "config"), ("XDG_DATA_HOME", "data"),
                           ("XDG_STATE_HOME", "state"), ("XDG_RUNTIME_DIR", "runtime"), ("TMPDIR", "tmp")):
        directory = stage / item
        directory.mkdir(mode=0o700)
        variables[variable] = str(directory)
    return variables


def workspace_binary_version(binary, scratch):
    with tempfile.TemporaryDirectory(prefix="opencode-version-", dir=canonical_directory(scratch)) as workspace:
        stage = Path(workspace)
        result = subprocess.run([str(binary), "--version"], cwd=stage, env=isolated_environment(stage), check=True,
                                stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                timeout=10, text=True)
    return result.stdout.strip().removeprefix("opencode ").removeprefix("v")


@contextlib.contextmanager
def isolated_legacy_api(binary, stage):
    api = LegacyAPI(stage)
    if not api.database.exists():
        variables = isolated_environment(stage)
        variables["OPENCODE_DISABLE_DEFAULT_PLUGINS"] = "1"
        subprocess.run([str(binary), "--pure", "session", "list", "--max-count", "1"], cwd=stage, env=variables,
                       stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=True, timeout=15)
    yield api


@contextlib.contextmanager
def isolated_native_api(binary, stage):
    variables = isolated_environment(stage)
    password = variables["OPENCODE_SERVER_PASSWORD"]
    authorization = "Basic " + base64.b64encode(f"opencode:{password}".encode()).decode()
    with socket.socket() as reservation:
        reservation.bind(("127.0.0.1", 0))
        port = reservation.getsockname()[1]
    cmd = [str(binary), "serve", "--hostname", "127.0.0.1", "--port", str(port)]
    with subprocess.Popen(cmd, cwd=stage, env=variables, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                          stderr=subprocess.DEVNULL, start_new_session=True) as process:
        try:
            api = NativeAPI(port, authorization)
            deadline = time.monotonic() + 12
            while time.monotonic() < deadline and process.poll() is None:
                try:
                    info = api.request("GET", "/api/info", limit=4096)
                except (HistoryError, OSError, http.client.HTTPException):
                    time.sleep(0.1)
                    continue
                if (not isinstance(info, dict) or str(info.get("version", "")).removeprefix("v") != OPENCODE_VERSION
                        or info.get("pid") != process.pid):
                    raise HistoryError("incompatible isolated OpenCode process")
                break
            else:
                raise HistoryError("isolated OpenCode process is unavailable")
            yield api
            if process.poll() is not None:
                raise HistoryError("isolated OpenCode process exited during transfer")
        finally:
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=5)


class ManagedHistory:
    def __init__(self, store, launcher, workspace, binding):
        self.store, self.launcher, self.workspace, self.binding = store, launcher, workspace, binding

    @contextlib.contextmanager
    def source(self):
        with self.store.stage(existing=True) as stage, self.launcher(stage) as api:
            yield api

    def readiness(self):
        self.store.has_database()
        with self.store.stage(existing=False) as stage, self.launcher(stage) as api:
            inventory_rows(api, MAX_SESSIONS)
        return {"workspace_publication": True, "project_root": str(self.workspace)}

    def target(self, operation, raw):
        read_backup(raw, *self.binding)
        existing = self.store.has_database()
        if existing or operation != "restore":
            with self.store.stage(existing=existing) as stage, self.launcher(stage) as api:
                check = "restore" if not existing and operation == "preflight" else operation
                result = restore(api, self.workspace, *self.binding, raw, operation=check)
            result["project_root"] = str(self.workspace)
            if operation != "preflight":
                result["published_workspace"] = True
            return result
        with self.store.stage(existing=False) as stage:
            with self.launcher(stage) as api:
                restore(api, self.workspace, *self.binding, raw)
            self.store.publish(stage / DATABASE_NAME)
        # Reopen the destination after publication, including an equivalent
        # database published by a concurrent or interrupted restore.
        with self.store.stage(existing=True) as stage, self.launcher(stage) as api:
            result = restore(api, self.workspace, *self.binding, raw, operation="verify")
        result["published_workspace"] = True
        result["project_root"] = str(self.workspace)
        return result


class AdapterRequest(BaseHTTPRequestHandler):
    error_message = "OpenCode history could not be transferred"

    @property
    def managed(self):
        return getattr(self.server, "managed", None)

    @property
    def request_root(self):
        if self.managed is not None and self.server.side == "target":
            return self.managed.store.root
        return self.server.workspace

    @contextlib.contextmanager
    def source_api(self):
        if self.managed is None:
            yield self.server.api()
        else:
            with self.managed.source() as api:
                yield api

    def authorized(self, operation, path):
        binding = self.server.binding
        return path == f"/{operation}/{binding[0]}/{binding[1]}" and self.workspace_matches()

    def workspace_matches(self):
        roots = self.headers.get_all("X-Trial-Workspace-Root") or []
        if len(roots) != 1:
            return False
        try:
            return roots[0].encode("latin-1").decode("utf-8") == str(self.request_root)
        except UnicodeError:
            return False

    def inventory(self, after):
        if after:
            session_id(after)
        with self.source_api() as api:
            return source_inventory(api, self.server.workspace, after)

    def capture(self, ids):
        with self.source_api() as api:
            return capture(api, self.server.workspace, *self.server.binding, ids)

    def reply(self, status, value):
        raw = value if isinstance(value, bytes) else encode(value)
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Cache-Control", "no-store")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def read_body(self, limit):
        lengths = self.headers.get_all("Content-Length") or []
        if (self.headers.get_all("Content-Type") != ["application/json"] or "Transfer-Encoding" in self.headers
                or len(lengths) != 1 or re.fullmatch(r"[1-9][0-9]{0,7}", lengths[0]) is None
                or int(lengths[0]) > limit):
            raise HistoryError("invalid adapter request size")
        length = int(lengths[0])
        body = self.rfile.read(length)
        if len(body) != length:
            raise HistoryError("incomplete adapter request")
        return body

    def run(self, action):
        try:
            result = action()
        except (HistoryError, WorkspaceError, OSError, http.client.HTTPException, ValueError, RecursionError,
                sqlite3.Error, subprocess.SubprocessError):
            self.reply(422, {"error": self.error_message})
            return
        self.reply(200, result)

    def do_GET(self):
        path, separator, query = self.path.partition("?")
        if self.server.side == "target" and self.path == "/healthz":
            if self.workspace_matches():
                def ready():
                    if self.managed is not None:
                        return self.managed.readiness()
                    inventory_rows(self.server.api(), MAX_SESSIONS)
                    return {"ready": True}

                self.run(ready)
                return
        if self.server.side == "source" and self.authorized("inventory", path):
            def inventory():
                params = (parse_qs(query, strict_parsing=True, max_num_fields=1, keep_blank_values=True, errors="strict")
                          if separator else {})
                if separator and set(params) != {"after"}:
                    raise HistoryError("invalid inventory cursor")
                return self.inventory(params["after"][0] if params else "")

            self.run(inventory)
            return
        self.reply(404, {"error": "unknown adapter route"})

    def do_POST(self):
        root, binding = self.server.workspace, self.server.binding
        if self.server.side == "source" and self.authorized("capture", self.path):
            def selected():
                ids = decode(self.read_body(65536))
                if not isinstance(ids, list):
                    raise HistoryError("invalid session selection")
                return self.capture(ids)

            self.run(selected)
            return
        if self.server.side == "target":
            for operation in ("preflight", "restore", "verify"):
                if self.authorized(operation, self.path):
                    def target():
                        raw = self.read_body(MAX_BYTES)
                        if self.managed is not None:
                            return self.managed.target(operation, raw)
                        return restore(self.server.api(), root, *binding, raw, operation=operation)

                    self.run(target)
                    return
        self.reply(404, {"error": "unknown adapter route"})

    def log_message(self, *_args):
        pass


def prepare_socket(path):
    if not path.is_absolute() or path.parent.resolve(strict=True) != path.parent:
        raise HistoryError("invalid native adapter socket mount")
    try:
        existing = path.lstat()
    except FileNotFoundError:
        return
    if not stat.S_ISSOCK(existing.st_mode):
        raise HistoryError("native adapter socket path is occupied")
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as connection:
        connection.settimeout(1)
        try:
            connection.connect(str(path))
        except OSError as error:
            if error.errno != errno.ECONNREFUSED or not os.path.samestat(existing, path.lstat()):
                raise HistoryError("native adapter socket cannot be reclaimed") from None
        else:
            raise HistoryError("native adapter is already listening")
    path.unlink()


def serve(path, side, workspace, binding, api, *, managed=None, request=AdapterRequest):
    if os.name != "posix" or not hasattr(socketserver, "UnixStreamServer"):
        raise HistoryError("native adapter requires Unix domain sockets")

    class AdapterServer(socketserver.UnixStreamServer):
        def get_request(self):
            connection, address = super().get_request()
            connection.settimeout(10)
            return connection, address

        def handle_error(self, _request, _client_address):
            # A cancelled caller must not expose transcript details in logs.
            pass

    prepare_socket(path)
    mask = os.umask(0o007)
    try:
        server = AdapterServer(str(path), request)
    finally:
        os.umask(mask)
    with server:
        identity = path.lstat()
        os.chmod(path, 0o660)
        server.side, server.workspace, server.binding, server.api = side, workspace, binding, api
        server.managed = managed
        try:
            server.serve_forever()
        finally:
            if path.exists() and os.path.samestat(identity, path.lstat()):
                path.unlink()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--workspace-root", required=True)
    parser.add_argument("--user-id", required=True, type=int)
    parser.add_argument("--instance-id", required=True, type=int)
    parser.add_argument("--port", type=int)
    parser.add_argument("--authorization-file", type=Path)
    modes = parser.add_subparsers(dest="operation", required=True)
    modes.add_parser("inventory").add_argument("--after", default="")
    modes.add_parser("capture").add_argument("--session-id", action="append", required=True)
    modes.add_parser("preflight")
    modes.add_parser("restore")
    modes.add_parser("verify")
    for side in ("source", "target"):
        modes.add_parser("serve-" + side).add_argument("--socket", type=Path, required=True)
        managed = modes.add_parser("serve-workspace-" + side)
        managed.add_argument("--socket", type=Path, required=True)
        managed.add_argument("--storage-root", type=Path, required=True)
        managed.add_argument("--scratch-root", type=Path, required=True)
        managed.add_argument("--binary", type=Path, required=True)
    args = parser.parse_args()
    try:
        root = absolute_directory(args.workspace_root)
        if root == root.parent or args.user_id <= 0 or args.instance_id <= 0:
            raise HistoryError("invalid instance binding")
        binding = (args.user_id, args.instance_id)
        if args.operation.startswith("serve-workspace-"):
            if args.port is not None or args.authorization_file is not None or not args.binary.is_absolute() or not args.binary.is_file():
                raise HistoryError("invalid isolated OpenCode launch configuration")
            version = workspace_binary_version(args.binary, args.scratch_root)
            if version == LEGACY_VERSION:
                store = WorkspaceStore(args.storage_root, args.scratch_root, *binding, tables=OPENCODE_LEGACY_TABLES)
                launcher = isolated_legacy_api
            elif version == OPENCODE_VERSION:
                store = WorkspaceStore(args.storage_root, args.scratch_root, *binding)
                launcher = isolated_native_api
            else:
                raise HistoryError("unsupported OpenCode adapter binary version")
            managed = ManagedHistory(store, lambda stage: launcher(args.binary, stage), root, binding)
            serve(args.socket, args.operation.removeprefix("serve-workspace-"), root, binding, None, managed=managed)
            return 0
        if args.port is None:
            raise HistoryError("native port is required")
        authorization = read_authorization(args.authorization_file)

        def native_api():
            return NativeAPI(args.port, authorization)

        if args.operation in ("serve-source", "serve-target"):
            serve(args.socket, args.operation.removeprefix("serve-"), root,
                  binding, native_api)
        elif args.operation == "inventory":
            sys.stdout.buffer.write(encode(source_inventory(native_api(), root, args.after)) + b"\n")
        elif args.operation == "capture":
            sys.stdout.buffer.write(capture(native_api(), root, args.user_id, args.instance_id, args.session_id))
        else:
            raw = sys.stdin.buffer.read(MAX_BYTES + 1)
            result = restore(native_api(), root, args.user_id, args.instance_id, raw, operation=args.operation)
            sys.stdout.buffer.write(encode(result) + b"\n")
        return 0
    except (HistoryError, WorkspaceError) as error:
        print(error, file=sys.stderr)
    except (OSError, http.client.HTTPException, ValueError, RecursionError, sqlite3.Error, subprocess.SubprocessError):
        print("OpenCode history could not be transferred", file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
