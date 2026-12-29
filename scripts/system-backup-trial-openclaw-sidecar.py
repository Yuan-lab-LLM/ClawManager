#!/usr/bin/env python3
"""Bind OpenClaw session transfer and publication to one trial instance."""

import argparse
import contextlib
import os
from pathlib import Path
import re
import runpy
import sqlite3
import subprocess
import sys
import tempfile

from system_backup_trial_opencode_store import (
    WorkspaceError, canonical_directory, descriptor_path, open_directory, publish_snapshot, snapshot, state_exists,
)


PROTOCOL = runpy.run_path(str(Path(__file__).with_name("system-backup-trial-opencode-history.py")))
AGENT = re.compile(r"[a-z0-9][a-z0-9_-]{0,63}")
DATABASE = "openclaw-agent.sqlite"
TABLES = {"session_windows", "transcript_events", "session_transcript_cold_archives"}


class OpenClawHistory:
    def __init__(self, root, scratch, source, target, binding, cli, worker=None):
        self.root = root
        self.mount = canonical_directory(root)
        self.scratch = canonical_directory(scratch)
        self.source, self.target_root, self.binding, self.cli = source, target, binding, cli
        self.worker = worker or Path(__file__).with_name("system-backup-trial-openclaw-history.mjs")
        self.home_parts = ("openclaw", f"user-{binding[0]}", f"instance-{binding[1]}", "home")

    @contextlib.contextmanager
    def home(self):
        with contextlib.ExitStack() as stack:
            directory = open_directory(self.mount)
            stack.callback(os.close, directory)
            for part in self.home_parts:
                directory = open_directory(part, directory)
                stack.callback(os.close, directory)
            owner = os.fstat(directory)
            if owner.st_uid != os.geteuid():
                raise WorkspaceError("OpenClaw workspace has a different owner")
            yield directory, owner

    @contextlib.contextmanager
    def agent_dir(self, home, owner, agent, *, leaf="agent", create=False):
        with contextlib.ExitStack() as stack:
            directory = home
            for part in (".openclaw", "agents", agent, leaf):
                try:
                    child = open_directory(part, directory)
                except FileNotFoundError:
                    if not create:
                        yield None
                        return
                    try:
                        os.mkdir(part, mode=0o700, dir_fd=directory)
                    except FileExistsError:
                        pass
                    os.fsync(directory)
                    child = open_directory(part, directory)
                stack.callback(os.close, child)
                if os.fstat(child).st_uid != owner.st_uid:
                    raise WorkspaceError("OpenClaw state has a different owner")
                directory = child
            yield directory

    def invoke(self, mode, state, scratch, raw=None, cursor=""):
        command = ["node", str(self.worker), mode, str(self.binding[0]), str(self.binding[1]), str(self.source),
                   str(self.target_root), str(state), str(scratch), str(self.cli), cursor]
        with tempfile.TemporaryFile(dir=scratch) as output:
            subprocess.run(command, input=raw if raw is not None else b"", stdout=output, stderr=subprocess.DEVNULL,
                           timeout=180 if mode == "stage" else 25, cwd=scratch, check=True,
                           env={"PATH": os.environ.get("PATH", os.defpath), "HOME": str(scratch),
                                "TMPDIR": str(scratch), "NODE_DISABLE_COMPILE_CACHE": "1"})
            output.seek(0)
            data = output.read(PROTOCOL["MAX_BYTES"] + 1)
        if not data or len(data) > PROTOCOL["MAX_BYTES"]:
            raise WorkspaceError("OpenClaw response exceeds its limit")
        return data

    def inventory(self, cursor):
        with self.home():
            state = self.mount.joinpath(*self.home_parts, ".openclaw")
            return self.invoke("inventory", state, self.scratch, cursor=cursor)

    def capture(self, ids):
        with self.home():
            state = self.mount.joinpath(*self.home_parts, ".openclaw")
            return self.invoke("capture", state, self.scratch, raw=PROTOCOL["encode"](ids))

    def readiness(self):
        with self.home():
            self.invoke("health", self.scratch, self.scratch)
        return {"workspace_publication": True, "project_root": str(self.target_root)}

    def snapshot_target(self, home, owner, agents, state):
        for agent in agents:
            with self.agent_dir(home, owner, agent) as directory:
                if directory is not None and state_exists(directory, expected_owner=owner.st_uid, name=DATABASE):
                    target = state / "agents" / agent / "agent" / DATABASE
                    target.parent.mkdir(parents=True, mode=0o700, exist_ok=True)
                    snapshot(descriptor_path(directory) / DATABASE, target, required_tables=TABLES)
                    continue
            # Publishing a native store would hide an unconverted transcript.
            with self.agent_dir(home, owner, agent, leaf="sessions") as legacy:
                if legacy is not None:
                    with os.scandir(legacy) as entries:
                        if any(entry.name in ("sessions.json", "cold") or ".jsonl" in entry.name for entry in entries):
                            raise WorkspaceError("OpenClaw target has existing legacy sessions")

    def target(self, operation, raw):
        payload = PROTOCOL["decode"](raw)
        records = payload.get("sessions") if isinstance(payload, dict) else None
        if not isinstance(records, list) or not 0 < len(records) <= 64:
            raise WorkspaceError("invalid OpenClaw transcript archive")
        agents = set()
        for record in records:
            agent = record.get("agent") if isinstance(record, dict) else None
            if not isinstance(agent, str) or AGENT.fullmatch(agent) is None:
                raise WorkspaceError("invalid OpenClaw transcript agent")
            agents.add(agent)
        with self.home() as (home, owner), tempfile.TemporaryDirectory(prefix="openclaw-task-", dir=self.scratch) as temporary:
            scratch = Path(temporary)
            existing = scratch / "existing"
            existing.mkdir(mode=0o700)
            self.snapshot_target(home, owner, agents, existing)
            result = PROTOCOL["decode"](self.invoke("verify", existing, scratch, raw))
            missing = result.pop("missing_agents")
            if missing and operation == "restore":
                candidate = PROTOCOL["decode"](self.invoke("stage", existing, scratch, raw))
                state = Path(candidate["state"])
                if state.name != ".openclaw" or state.parent.parent != scratch or state.resolve(strict=True) != state:
                    raise WorkspaceError("invalid OpenClaw restore candidate")
                for agent in missing:
                    with self.agent_dir(home, owner, agent, create=True) as directory:
                        publish_snapshot(directory, owner, state / "agents" / agent / "agent" / DATABASE, DATABASE, TABLES)
                published = scratch / "published"
                published.mkdir(mode=0o700)
                self.snapshot_target(home, owner, agents, published)
                result = PROTOCOL["decode"](self.invoke("verify", published, scratch, raw))
                missing = result.pop("missing_agents")
            if operation != "preflight":
                if missing:
                    raise WorkspaceError("OpenClaw target history is missing")
                result["published_workspace"] = True
            return {**result, "project_root": str(self.target_root)}


class OpenClawRequest(PROTOCOL["AdapterRequest"]):
    error_message = "OpenClaw history could not be transferred"

    @property
    def request_root(self):
        return self.managed.root if self.server.side == "target" else self.managed.source

    def inventory(self, after):
        return self.managed.inventory(after)

    def capture(self, ids):
        return self.managed.capture(ids)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("side", choices=("source", "target"))
    parser.add_argument("--storage-root", type=Path, required=True)
    parser.add_argument("--scratch-root", type=Path, required=True)
    parser.add_argument("--socket", type=Path, required=True)
    parser.add_argument("--source-project", required=True)
    parser.add_argument("--target-project", required=True)
    parser.add_argument("--cli", type=Path, required=True)
    parser.add_argument("--user-id", type=int, required=True)
    parser.add_argument("--instance-id", type=int, required=True)
    args = parser.parse_args()
    try:
        source = PROTOCOL["absolute_directory"](args.source_project)
        target = PROTOCOL["absolute_directory"](args.target_project)
        if min(args.user_id, args.instance_id) <= 0 or source == source.parent or target == target.parent:
            raise WorkspaceError("invalid OpenClaw instance binding")
        binding = args.user_id, args.instance_id
        managed = OpenClawHistory(args.storage_root, args.scratch_root, source, target, binding, args.cli)
        PROTOCOL["serve"](args.socket, args.side, source, binding, None, managed=managed, request=OpenClawRequest)
        return 0
    except (PROTOCOL["HistoryError"], WorkspaceError, OSError, ValueError, sqlite3.Error, subprocess.SubprocessError):
        print("OpenClaw history adapter could not start", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
