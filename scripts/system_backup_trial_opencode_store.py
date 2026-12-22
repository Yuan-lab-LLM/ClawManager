"""Isolated SQLite snapshots and no-overwrite publication for OpenCode."""

import contextlib
import ctypes
import errno
import os
from pathlib import Path
import secrets
import sqlite3
import stat
import tempfile
import time


DATABASE_NAME = "opencode.db"
SQLITE_SUFFIXES = ("", "-wal", "-shm", "-journal")
OPENCODE_TABLES = {"session_v2", "session_message"}
OPENCODE_LEGACY_TABLES = {"session", "message", "part", "project"}
MAX_SNAPSHOT = 1 << 30


class WorkspaceError(Exception):
    pass


def canonical_directory(value):
    directory = Path(value)
    alias, physical = Path("/var/run"), Path("/run")
    if directory.is_relative_to(alias) and alias.is_symlink() and alias.resolve(strict=True) == physical:
        directory = physical / directory.relative_to(alias)
    if not directory.is_absolute() or directory == directory.parent or directory.resolve(strict=True) != directory:
        raise WorkspaceError("workspace directory is not a canonical mount")
    if not directory.is_dir():
        raise WorkspaceError("workspace directory is missing")
    return directory


def descriptor_path(descriptor):
    return Path("/proc/self/fd") / str(descriptor)


def open_directory(name, parent=None):
    return os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC, dir_fd=parent)


def rename_no_replace(source, pending, target, destination):
    # Match the trial workspace publisher's atomic no-replace operation.
    rename = getattr(ctypes.CDLL(None, use_errno=True), "renameat2", None)
    if rename is None:
        raise WorkspaceError("workspace publication requires Linux renameat2 support")
    rename.argtypes = (ctypes.c_int, ctypes.c_char_p, ctypes.c_int, ctypes.c_char_p, ctypes.c_uint)
    rename.restype = ctypes.c_int
    rename_noreplace = 1
    if rename(source, os.fsencode(pending), target, os.fsencode(destination), rename_noreplace) == 0:
        return True
    error = ctypes.get_errno()
    if error == errno.EEXIST:
        return False
    raise OSError(error, os.strerror(error))


def state_exists(directory, *, expected_owner, name=DATABASE_NAME):
    present = set()
    for suffix in SQLITE_SUFFIXES:
        entry = name + suffix
        try:
            info = os.stat(entry, dir_fd=directory, follow_symlinks=False)
        except FileNotFoundError:
            continue
        if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1 or info.st_uid != expected_owner:
            raise WorkspaceError("database or journal has an unsafe identity")
        present.add(entry)
    if present and name not in present:
        raise WorkspaceError("journal exists without its database")
    return bool(present)


def source_sqlite_uri(source):
    uri = source.as_uri() + "?mode=ro"
    if (hasattr(os, "statvfs") and os.statvfs(source).f_flag & os.ST_RDONLY and
            not any(os.path.lexists(source.with_name(source.name + suffix)) for suffix in ("-wal", "-journal"))):
        # A checkpointed WAL-mode database can be read without creating a journal on the snapshot.
        return uri + "&immutable=1"
    return uri


def snapshot(source, destination, *, required_tables=OPENCODE_TABLES):
    deadline = time.monotonic() + 55

    def progress(_status, _remaining, pages):
        if pages * page_size > MAX_SNAPSHOT or time.monotonic() >= deadline:
            raise WorkspaceError("OpenCode database snapshot exceeded its limits")

    with contextlib.closing(sqlite3.connect(source_sqlite_uri(source), uri=True, timeout=5)) as reader:
        page_size = reader.execute("PRAGMA page_size").fetchone()[0]
        pages = reader.execute("PRAGMA page_count").fetchone()[0]
        placeholders = ",".join("?" for _ in required_tables)
        tables = {row[0] for row in reader.execute(
            f"SELECT name FROM sqlite_master WHERE type = 'table' AND name IN ({placeholders})", tuple(required_tables)
        )}
        if pages * page_size > MAX_SNAPSHOT or tables != required_tables:
            raise WorkspaceError("database is outside the registered layout or size limit")
        with contextlib.closing(sqlite3.connect(destination, timeout=5)) as copy:
            reader.backup(copy, pages=128, progress=progress)
            if copy.execute("PRAGMA journal_mode=DELETE").fetchone()[0] != "delete":
                raise WorkspaceError("OpenCode snapshot still requires a journal")
            copy.set_progress_handler(lambda: int(time.monotonic() >= deadline), 10000)
            if copy.execute("PRAGMA quick_check").fetchall() != [("ok",)]:
                raise WorkspaceError("OpenCode snapshot integrity check failed")


def publish_snapshot(directory, owner, candidate, name, required_tables):
    if state_exists(directory, expected_owner=owner.st_uid, name=name):
        return False
    pending = ".trial-history-" + secrets.token_hex(16)
    flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW | os.O_CLOEXEC
    file = os.open(pending, flags, 0o600, dir_fd=directory)
    try:
        snapshot(candidate, descriptor_path(directory) / pending, required_tables=required_tables)
        os.fchmod(file, 0o600)
        if os.fstat(file).st_gid != owner.st_gid:
            os.fchown(file, owner.st_uid, owner.st_gid)
        os.fsync(file)
        if state_exists(directory, expected_owner=owner.st_uid, name=name):
            return False
        return rename_no_replace(directory, pending, directory, name)
    finally:
        os.close(file)
        for suffix in SQLITE_SUFFIXES:
            try:
                os.unlink(pending + suffix, dir_fd=directory)
            except FileNotFoundError:
                pass
        os.fsync(directory)


class WorkspaceStore:
    def __init__(self, root, scratch, user_id, instance_id, *, tables=OPENCODE_TABLES):
        if os.name != "posix" or not Path("/proc/self/fd").is_dir() or user_id <= 0 or instance_id <= 0:
            raise WorkspaceError("OpenCode publication requires a bound Linux workspace")
        self.root = Path(root)
        self.mount = canonical_directory(root)
        self.scratch = canonical_directory(scratch)
        self.home = ("opencode", f"user-{user_id}", f"instance-{instance_id}", "home")
        self.tables = tables

    @contextlib.contextmanager
    def directory(self, *, create=False):
        with contextlib.ExitStack() as stack:
            directory = open_directory(self.mount)
            stack.callback(os.close, directory)
            for part in self.home:
                directory = open_directory(part, directory)
                stack.callback(os.close, directory)
            owner = os.fstat(directory)
            if owner.st_uid != os.geteuid():
                raise WorkspaceError("OpenCode workspace does not belong to the adapter UID")
            for part in (".local", "share", "opencode"):
                try:
                    child = open_directory(part, directory)
                except FileNotFoundError:
                    if not create:
                        yield None, owner
                        return
                    try:
                        os.mkdir(part, mode=0o700, dir_fd=directory)
                    except FileExistsError:
                        pass
                    os.fsync(directory)
                    child = open_directory(part, directory)
                stack.callback(os.close, child)
                if os.fstat(child).st_uid != owner.st_uid:
                    raise WorkspaceError("OpenCode database directory has a different owner")
                directory = child
            yield directory, owner

    def has_database(self):
        with self.directory() as (directory, owner):
            return directory is not None and state_exists(directory, expected_owner=owner.st_uid)

    @contextlib.contextmanager
    def stage(self, *, existing):
        with tempfile.TemporaryDirectory(prefix="opencode-trial-", dir=self.scratch) as temporary:
            stage = Path(temporary)
            if existing:
                with self.directory() as (directory, owner):
                    if directory is None or not state_exists(directory, expected_owner=owner.st_uid):
                        raise WorkspaceError("OpenCode workspace database is missing")
                    snapshot(descriptor_path(directory) / DATABASE_NAME, stage / DATABASE_NAME, required_tables=self.tables)
            yield stage

    def publish(self, candidate):
        with self.directory(create=True) as (directory, owner):
            return publish_snapshot(directory, owner, candidate, DATABASE_NAME, self.tables)
