import contextlib
import http.client
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import unittest


SCRIPT = Path(__file__).with_name("system-backup-trial-deepseek-sidecar.py")
WORKER = SCRIPT.with_name("system-backup-trial-deepseek-history.mjs")
RUNTIME = os.environ.get("DSH_TRIAL_TEST_RUNTIME")
SOURCE = "/source/项目"
TARGET = "/restored/项目"
HOME = Path("deepseek-harness/user-7/instance-42/home")
FIXTURE = """
import { pathToFileURL } from 'node:url';
import path from 'node:path';
const [worker, runtime, home, project, mode] = process.argv.slice(2);
const { openDeepSeekNative } = await import(pathToFileURL(worker));
const native = await openDeepSeekNative(runtime);
const sessions = path.join(home, 'sessions');
const now = 1770000000000;
const write = async (store, id, content, extra = {}) => {
  const handle = await store.create({ id, version: 4, cwd: project, isSeeded: false, createdAt: now, ...extra });
  try {
    await handle.append([{ type: 'user/message', seq: 0, time: now, surfaceOp: 'append',
      data: { id: 'first', role: 'user', source: { kind: 'user' }, content } }]);
    await handle.flush();
  } finally { await handle.close(); }
};
if (mode === 'source') {
  const attachments = await native.attachments(home, async (store) => {
    const data = Buffer.from('上传说明');
    const first = await store.saveFile({ data, name: '说明.txt' });
    const second = await store.saveFile({ data, name: '副本.txt' });
    const pixel = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=', 'base64');
    const image = await store.saveImage({ data: pixel, mediaType: 'image/png', name: 'pixel.png' });
    return [{ type: 'file', attachment: first }, { type: 'file', attachment: second }, { type: 'image', attachment: image }];
  });
  await native.use(sessions, 'zstd', async (store) => {
    await write(store, 'parent-1', [{ type: 'text', text: '选择的会话' }, ...attachments]);
    await write(store, 'child-1', [{ type: 'text', text: '关联的子会话' }],
      { parentSession: 'parent-1', delegationDepth: 1, origin: 'subagent' });
    await write(store, 'other-1', [{ type: 'text', text: '未选择的会话' }]);
  });
} else {
  await native.use(sessions, 'none', (store) =>
    write(store, 'existing-1', [{ type: 'text', text: '目标端原有会话' }]));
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


def request(address, root, route, body=None):
    headers = {"X-Trial-Workspace-Root": str(root).encode("utf-8")}
    if body is not None:
        headers["Content-Type"] = "application/json"
    with contextlib.closing(UnixHTTP(address)) as connection:
        connection.request("POST" if body is not None else "GET", route, body=body, headers=headers)
        response = connection.getresponse()
        return response.status, response.read()


@unittest.skipUnless(sys.platform == "linux" and RUNTIME, "requires Linux and the pinned native DeepSeek Harness modules")
class DeepSeekAdapterTest(unittest.TestCase):
    def fixture(self, root, project, mode):
        subprocess.run(["node", "--expose-internals", "--input-type=module", "-", str(WORKER),
                        RUNTIME, str(root / HOME / ".dsh"), project, mode], input=FIXTURE, encoding="utf-8",
                       check=True, timeout=25)

    def start(self, storage, scratch, address, side):
        process = subprocess.Popen([sys.executable, "-B", str(SCRIPT), side, "--storage-root", str(storage),
                                    "--scratch-root", str(scratch), "--socket", str(address), "--package-file", RUNTIME,
                                    "--source-project", SOURCE, "--target-project", TARGET,
                                    "--user-id", "7", "--instance-id", "42"])

        def stop():
            if process.poll() is None:
                process.terminate()
            process.wait(timeout=10)

        self.addCleanup(stop)
        deadline = time.monotonic() + 10
        while not address.exists() and process.poll() is None and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertTrue(address.exists(), "DeepSeek Harness adapter did not bind")

    def test_selective_restore_and_retry_through_private_sockets(self):
        temporary = tempfile.TemporaryDirectory(prefix="dsh-socket-")
        self.addCleanup(temporary.cleanup)
        base = Path(temporary.name).resolve()
        source, target, scratch = (base / name for name in ("source", "target", "scratch"))
        for root in (source, target):
            (root / HOME).mkdir(parents=True)
        scratch.mkdir()
        self.fixture(source, SOURCE, "source")
        src_socket, dst_socket = base / "src.sock", base / "dst.sock"
        self.start(source, scratch, src_socket, "source")
        self.start(target, scratch, dst_socket, "target")

        status, data = request(src_socket, SOURCE, "/inventory/7/42")
        self.assertEqual(status, 200)
        self.assertEqual([row["id"] for row in json.loads(data)["sessions"]], ["child-1", "other-1", "parent-1"])
        self.assertEqual(request(src_socket, SOURCE, "/capture/7/43", b'["parent-1"]')[0], 404)
        status, archive = request(src_socket, SOURCE, "/capture/7/42", b'["parent-1"]')
        self.assertEqual(status, 200)
        payload = json.loads(archive)
        self.assertEqual([record["header"]["id"] for record in payload["sessions"]], ["child-1", "parent-1"])
        self.assertEqual(len(payload["attachments"]), 2)

        state = target / HOME / ".dsh"
        self.assertEqual(request(dst_socket, target, "/healthz")[0], 200)
        self.assertEqual(request(dst_socket, target, "/preflight/7/42", archive)[0], 200)
        self.assertFalse(state.exists())
        self.assertEqual(request(dst_socket, target, "/verify/7/42", archive)[0], 422)

        # The target must preserve its existing plain encoding and native data.
        self.fixture(target, TARGET, "target")
        old = next(state.glob("sessions/*/existing-1/session.v4.jsonl"))
        old_identity = old.stat().st_ino, old.read_bytes()
        assets = payload["sessions"][1]["events"][0]["data"]["content"][1:]
        digest = assets[0]["attachment"]["attachmentId"].removeprefix("sha256:")
        image_digest = assets[-1]["attachment"]["attachmentId"].removeprefix("sha256:")
        image = state / "attachments/v1/objects" / image_digest[:2] / image_digest
        canonical = state / "attachments/v1/file-objects" / digest[:2] / digest
        canonical.parent.mkdir(parents=True)
        canonical.write_bytes(b"conflicting attachment")
        for operation in ("preflight", "restore"):
            self.assertEqual(request(dst_socket, target, f"/{operation}/7/42", archive)[0], 422)
        self.assertEqual(canonical.read_bytes(), b"conflicting attachment")
        self.assertEqual(list(state.glob("sessions/*/parent-1")), [])
        canonical.unlink()

        status, data = request(dst_socket, target, "/restore/7/42", archive)
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(data), {"sessions": 2, "messages": 2, "transcript_sha256": payload["transcript_sha256"],
                                            "published_workspace": True, "project_root": TARGET})
        parent = next(state.glob("sessions/*/parent-1/session.v4.jsonl"))
        child = next(state.glob("sessions/*/child-1/session.v4.jsonl"))
        self.assertEqual(list(state.glob("sessions/*/other-1")), [])
        names = state / "attachments/v1/files" / digest[:2] / digest
        canonical_inode = canonical.stat().st_ino
        self.assertEqual({item.stat().st_ino for item in names.iterdir()}, {canonical_inode})
        self.assertEqual(canonical.stat().st_nlink, 3)
        self.assertTrue(image.is_file())
        self.assertEqual(old_identity, (old.stat().st_ino, old.read_bytes()))
        parent_identity = parent.stat().st_ino, parent.read_bytes()

        shutil.rmtree(child.parent)
        (names / "副本.txt").unlink()
        self.assertEqual(request(dst_socket, target, "/restore/7/42", archive)[0], 200)
        self.assertEqual(request(dst_socket, target, "/restore/7/42", archive)[0], 200)
        self.assertEqual(request(dst_socket, target, "/verify/7/42", archive)[0], 200)
        self.assertTrue(child.exists())
        self.assertEqual((names / "副本.txt").stat().st_ino, canonical_inode)
        self.assertEqual(parent_identity, (parent.stat().st_ino, parent.read_bytes()))
        self.assertEqual(list(state.glob(".trial-history-*")), [])
        self.assertEqual(list(scratch.iterdir()), [])


if __name__ == "__main__":
    unittest.main()
