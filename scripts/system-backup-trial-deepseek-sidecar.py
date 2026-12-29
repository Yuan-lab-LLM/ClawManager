#!/usr/bin/env python3
"""Transfer DeepSeek Harness history for one Lite workspace."""

import argparse
import contextlib
import hashlib
import os
from pathlib import Path
import re
import runpy
import secrets
import shutil
import stat
import subprocess
import sys
import tempfile

from system_backup_trial_opencode_store import WorkspaceError, canonical_directory, open_directory, rename_no_replace


PROTOCOL = runpy.run_path(str(Path(__file__).with_name("system-backup-trial-opencode-history.py")))
SHA256 = re.compile(r"[0-9a-f]{64}")
SESSION = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,127}")
DATA_ROOT = ".dsh"
MAX_ATTACHMENT_BYTES = 16 << 20
FILE_FLAGS = os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC


def safe_leaf(value):
    return (isinstance(value, str) and value not in ("", ".", "..") and len(value.encode("utf-8")) <= 255
            and not any(ord(char) < 32 or char in "/\\\x7f" for char in value))


@contextlib.contextmanager
def descend(root, parts, *, create=False):
    with contextlib.ExitStack() as stack:
        directory = root
        for part in parts:
            if not safe_leaf(part):
                raise WorkspaceError("invalid DeepSeek Harness path segment")
            if create:
                try:
                    os.mkdir(part, 0o700, dir_fd=directory)
                    os.fsync(directory)
                except FileExistsError:
                    pass
            try:
                child = open_directory(part, directory)
            except FileNotFoundError:
                if create:
                    raise
                yield None
                return
            stack.callback(os.close, child)
            if os.fstat(child).st_uid != os.geteuid():
                raise WorkspaceError("DeepSeek Harness directory belongs to another UID")
            directory = child
        yield directory


def open_file(directory, name):
    descriptor = os.open(name, os.O_RDONLY | FILE_FLAGS, dir_fd=directory)
    try:
        info = os.fstat(descriptor)
        if not stat.S_ISREG(info.st_mode) or info.st_uid != os.geteuid():
            raise WorkspaceError("DeepSeek Harness file has an unsafe identity")
        return os.fdopen(descriptor, "rb"), info
    except BaseException:
        os.close(descriptor)
        raise


def matching_asset(directory, name, size, digest):
    try:
        file, info = open_file(directory, name)
    except FileNotFoundError:
        return False
    with file:
        if info.st_size != size or hashlib.sha256(file.read(size + 1)).hexdigest() != digest:
            raise WorkspaceError("DeepSeek Harness target attachment differs")
    return True


def asset_path(asset):
    parts, digest, size = asset["parts"], asset["sha256"], asset["bytes"]
    if (not isinstance(parts, list) or len(parts) not in (5, 6) or not all(map(safe_leaf, parts))
            or parts[:2] != ["attachments", "v1"] or not SHA256.fullmatch(digest)
            or parts[3:5] != [digest[:2], digest] or type(size) is not int or not 0 <= size <= MAX_ATTACHMENT_BYTES
            or parts[2] not in (("objects", "file-objects") if len(parts) == 5 else ("files",))):
        raise WorkspaceError("invalid DeepSeek Harness attachment path")
    return parts, size, digest


def pending_name():
    return ".trial-history-" + secrets.token_hex(16)


def copy_candidate(candidate, directory, name, mode, max_bytes):
    with candidate.open("rb") as source:
        if os.fstat(source.fileno()).st_size > max_bytes:
            raise WorkspaceError("DeepSeek Harness candidate exceeds its limit")
        flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL | FILE_FLAGS
        with os.fdopen(os.open(name, flags, mode, dir_fd=directory), "wb") as output:
            shutil.copyfileobj(source, output)
            output.flush()
            os.fsync(output.fileno())


def publish_asset(state, stage, asset):
    parts, size, digest = asset_path(asset)
    name = parts[-1]
    with descend(state, parts[:-1], create=True) as directory:
        if matching_asset(directory, name, size, digest):
            return
        if parts[2] == "files":
            # Preserve the native read-only hard-link layout for named uploads.
            with descend(state, (*parts[:2], "file-objects", parts[3])) as objects:
                if objects is None or not matching_asset(objects, digest, size, digest):
                    raise WorkspaceError("DeepSeek Harness file object is missing")
                try:
                    os.link(digest, name, src_dir_fd=objects, dst_dir_fd=directory, follow_symlinks=False)
                except FileExistsError:
                    pass
        else:
            pending = pending_name()
            try:
                copy_candidate(stage.joinpath(*parts), state, pending, 0o400, size)
                if not matching_asset(state, pending, size, digest):
                    raise WorkspaceError("DeepSeek Harness attachment was not staged")
                rename_no_replace(state, pending, directory, name)
            finally:
                with contextlib.suppress(FileNotFoundError):
                    os.unlink(pending, dir_fd=state)
                os.fsync(state)
        os.fsync(directory)
        if not matching_asset(directory, name, size, digest):
            raise WorkspaceError("DeepSeek Harness attachment was not published")


def publish_session(state, stage, item):
    parts, name, log = ("sessions", item["project"]), item["session"], item["log"]
    pending = pending_name()
    # Keep incomplete generations outside sessions so the runtime cannot list them.
    os.mkdir(pending, 0o700, dir_fd=state)
    published = False
    try:
        with descend(state, (pending,)) as staging:
            try:
                copy_candidate(stage.joinpath(*parts, name, log), staging, log, 0o600, 8 << 20)
                os.fsync(staging)
                with descend(state, parts, create=True) as project:
                    published = rename_no_replace(state, pending, project, name)
                    if published:
                        os.fsync(project)
            finally:
                if not published:
                    with contextlib.suppress(FileNotFoundError):
                        os.unlink(log, dir_fd=staging)
    finally:
        with contextlib.suppress(FileNotFoundError):
            os.rmdir(pending, dir_fd=state)
        os.fsync(state)


class DeepSeekHistory:
    def __init__(self, root, scratch, source, target, binding, package_file):
        self.root = root
        self.mount = canonical_directory(root)
        self.scratch = canonical_directory(scratch)
        self.source, self.target_root, self.binding = source, target, binding
        self.package_file = package_file
        self.worker = Path(__file__).with_name("system-backup-trial-deepseek-history.mjs")

    @contextlib.contextmanager
    def home(self):
        parts = ("deepseek-harness", f"user-{self.binding[0]}", f"instance-{self.binding[1]}", "home")
        with contextlib.ExitStack() as stack:
            directory = open_directory(self.mount)
            stack.callback(os.close, directory)
            for part in parts:
                directory = open_directory(part, directory)
                stack.callback(os.close, directory)
            if os.fstat(directory).st_uid != os.geteuid():
                raise WorkspaceError("DeepSeek Harness workspace belongs to another UID")
            yield directory, self.mount.joinpath(*parts, DATA_ROOT)

    def invoke(self, operation, store, scratch, raw=b"", option=""):
        command = ["node", "--expose-internals", str(self.worker), operation, str(self.package_file), str(store),
                   str(self.binding[0]), str(self.binding[1]), str(self.source), str(self.target_root), option]
        with tempfile.TemporaryFile(dir=scratch) as output:
            subprocess.run(command, input=raw, stdout=output, stderr=subprocess.DEVNULL, cwd=scratch,
                           timeout=180 if operation == "stage" else 45, check=True,
                           env={"PATH": os.environ.get("PATH", os.defpath), "HOME": str(scratch),
                                "TMPDIR": str(scratch), "NODE_DISABLE_COMPILE_CACHE": "1"})
            output.seek(0)
            data = output.read(PROTOCOL["MAX_BYTES"] + 1)
        if not data or len(data) > PROTOCOL["MAX_BYTES"]:
            raise WorkspaceError("DeepSeek Harness response exceeds its limit")
        return data

    def source_request(self, operation, *, raw=b"", cursor=""):
        with self.home() as (home, store), descend(home, (DATA_ROOT,)):
            return self.invoke(operation, store, self.scratch, raw, cursor)

    def readiness(self):
        with self.home() as (home, _), descend(home, (DATA_ROOT,)):
            self.invoke("health", self.scratch, self.scratch)
        return {"workspace_publication": True, "project_root": str(self.target_root)}

    def publish(self, home, scratch, raw, plan, expected):
        stage = scratch / DATA_ROOT
        stage.mkdir(mode=0o700)
        staged = PROTOCOL["decode"](self.invoke("stage", stage, scratch, raw, plan["compression"]))
        if staged.pop("paths") != plan["paths"] or staged != expected:
            raise WorkspaceError("DeepSeek Harness restore candidate differs from its plan")
        with descend(home, (DATA_ROOT,), create=True) as state:
            for asset in plan["assets"]:
                publish_asset(state, stage, asset)
            for item in plan["paths"]:
                if item["id"] in plan["missing"]:
                    publish_session(state, stage, item)

    def target(self, operation, raw):
        with (self.home() as (home, store),
              tempfile.TemporaryDirectory(prefix="deepseek-task-", dir=self.scratch) as temporary):
            scratch = Path(temporary)
            with descend(home, (DATA_ROOT,)) as state:
                plan = PROTOCOL["decode"](self.invoke("plan", store, scratch, raw))
                missing_assets = False
                for asset in plan["assets"]:
                    parts, size, digest = asset_path(asset)
                    with descend(state, parts[:-1]) if state is not None else contextlib.nullcontext() as directory:
                        if directory is None or not matching_asset(directory, parts[-1], size, digest):
                            missing_assets = True
                for item in plan["paths"]:
                    name, log = item["session"], item["log"]
                    expected_log = "session.v4.jsonl.zstd" if plan["compression"] == "zstd" else "session.v4.jsonl"
                    if item["id"] != name or SESSION.fullmatch(name) is None or log != expected_log or not safe_leaf(item["project"]):
                        raise WorkspaceError("invalid DeepSeek Harness staged session path")
                    if item["id"] in plan["missing"] and state is not None:
                        with descend(state, ("sessions", item["project"], name)) as directory:
                            if directory is not None:
                                raise WorkspaceError("DeepSeek Harness target session path is occupied")
            result = {name: plan[name] for name in ("sessions", "messages", "transcript_sha256")}
            if operation == "restore" and (plan["missing"] or missing_assets):
                self.publish(home, scratch, raw, plan, result)
            if operation != "preflight":
                if operation == "verify" and (plan["missing"] or missing_assets):
                    raise WorkspaceError("DeepSeek Harness target history is incomplete")
                verified = PROTOCOL["decode"](self.invoke("verify", store, scratch, raw))
                if verified.pop("missing") or verified != result:
                    raise WorkspaceError("DeepSeek Harness published history differs")
                result["published_workspace"] = True
            return {**result, "project_root": str(self.target_root)}


class DeepSeekRequest(PROTOCOL["AdapterRequest"]):
    error_message = "DeepSeek Harness history could not be transferred"

    @property
    def request_root(self):
        return self.managed.root if self.server.side == "target" else self.managed.source

    def inventory(self, after):
        return self.managed.source_request("inventory", cursor=after)

    def capture(self, ids):
        return self.managed.source_request("capture", raw=PROTOCOL["encode"](ids))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("side", choices=("source", "target"))
    parser.add_argument("--storage-root", type=Path, required=True)
    parser.add_argument("--scratch-root", type=Path, required=True)
    parser.add_argument("--socket", type=Path, required=True)
    parser.add_argument("--source-project", required=True)
    parser.add_argument("--target-project", required=True)
    parser.add_argument("--package-file", type=Path, required=True)
    parser.add_argument("--user-id", type=int, required=True)
    parser.add_argument("--instance-id", type=int, required=True)
    args = parser.parse_args()
    try:
        source = PROTOCOL["absolute_directory"](args.source_project)
        target = PROTOCOL["absolute_directory"](args.target_project)
        binding = args.user_id, args.instance_id
        if min(binding) <= 0 or source == source.parent or target == target.parent or not args.package_file.is_absolute():
            raise WorkspaceError("invalid DeepSeek Harness instance binding")
        managed = DeepSeekHistory(args.storage_root, args.scratch_root, source, target, binding, args.package_file)
        PROTOCOL["serve"](args.socket, args.side, source, binding, None, managed=managed, request=DeepSeekRequest)
        return 0
    except (PROTOCOL["HistoryError"], WorkspaceError, OSError, ValueError, subprocess.SubprocessError):
        print("DeepSeek Harness history adapter could not start", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
