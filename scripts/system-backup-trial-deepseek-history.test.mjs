import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import {
  captureDeepSeekHistory, inventoryDeepSeekHistory, openDeepSeekNative, stageDeepSeekHistory, verifyDeepSeekHistory,
} from './system-backup-trial-deepseek-history.mjs';

const runtime = process.env.DSH_TRIAL_TEST_RUNTIME;
const binding = { userId: 7, instanceId: 42, sourceRoot: '/workspace/source' };
const targetProject = '/workspace/target';
const now = 1770000000000;

function conversation(text) {
  return [{ type: 'user/message', seq: 0, time: now, surfaceOp: 'append',
    data: { id: 'question', role: 'user', source: { kind: 'user' }, content: [{ type: 'text', text }] } }];
}

function conversationWithReply(question, answer) {
  return [
    { type: 'turn/start', seq: 0, time: now, data: { turn: 1 } },
    { type: 'step/start', seq: 1, time: now, data: { turn: 1, step: 1 } },
    { ...conversation(question)[0], seq: 2 },
    { type: 'assistant/message', seq: 3, time: now + 1, surfaceOp: 'append', data: {
      turn: 1, step: 1, stream: [], message: { id: 'reply', role: 'assistant',
        source: { kind: 'model', provider: 'fixture', model: 'fixture' }, content: [{ type: 'text', text: answer }] },
    } },
    { type: 'step/end', seq: 4, time: now + 1, data: { turn: 1, step: 1 } },
    { type: 'turn/end', seq: 5, time: now + 1, data: { turn: 1, reason: { kind: 'completed' } } },
  ];
}

async function writeSession(store, id, cwd, events, metadata = {}) {
  const handle = await store.create({ id, version: 4, cwd, isSeeded: false, createdAt: now, ...metadata });
  try {
    await handle.append(events);
    await handle.flush();
  } finally {
    await handle.close();
  }
}

test('the worker runs through a projected script symlink', { skip: !runtime || process.platform === 'win32' }, async (t) => {
  const home = await fs.mkdtemp(path.join(os.tmpdir(), 'dsh-projection-'));
  t.after(() => fs.rm(home, { recursive: true, force: true }));
  const script = path.join(home, 'history.mjs');
  await fs.symlink(fileURLToPath(new URL('./system-backup-trial-deepseek-history.mjs', import.meta.url)), script);

  const inventory = execFileSync(process.execPath, ['--expose-internals', script, 'inventory', runtime, home,
    String(binding.userId), String(binding.instanceId), binding.sourceRoot, targetProject, ''], { encoding: 'utf8', timeout: 10000 });
  assert.deepEqual(JSON.parse(inventory), { sessions: [], next: '' });
});

test('DeepSeek Harness preserves selected sessions, related children and native readback', { skip: !runtime }, async (t) => {
  const root = await fs.mkdtemp(path.join(os.tmpdir(), 'dsh-trial-'));
  t.after(() => fs.rm(root, { recursive: true, force: true }));
  const source = path.join(root, 'source');
  const target = path.join(root, 'target');
  await fs.mkdir(source);
  await fs.mkdir(target);
  const native = await openDeepSeekNative(runtime);
  await native.use(source, 'zstd', async (store) => {
    await writeSession(store, 'session-parent', binding.sourceRoot, conversation('检查原始项目'));
    await writeSession(store, 'session-child', `${binding.sourceRoot}/nested`, conversationWithReply('子会话消息', '已检查'),
      { parentSession: 'session-parent', origin: 'subagent', delegationDepth: 1 });
    await writeSession(store, 'session-unselected', binding.sourceRoot, conversation('未选择'));
    await writeSession(store, 'session-outside', '/other/project', conversation('来自其他路径'));
  });
  const available = await inventoryDeepSeekHistory(native, source, binding.sourceRoot);
  assert.deepEqual(available.sessions.map(({ id }) => id), ['session-child', 'session-parent', 'session-unselected']);
  await assert.rejects(captureDeepSeekHistory(native, source, binding, ['session-outside']), /different workspace/);
  const raw = await captureDeepSeekHistory(native, source, binding, ['session-parent']);
  const payload = JSON.parse(raw);
  assert.deepEqual(payload.sessions.map(({ header }) => header.id), ['session-child', 'session-parent']);
  assert.equal(payload.sessions[0].header.parentSession, 'session-parent');
  assert.deepEqual((await verifyDeepSeekHistory(native, target, raw, binding, targetProject)).missing, ['session-child', 'session-parent']);
  await assert.rejects(stageDeepSeekHistory(native, target, raw, { ...binding, userId: 8 }, targetProject), /another instance/);
  const altered = structuredClone(payload);
  altered.sessions[0].events.find(({ type }) => type === 'user/message').data.content[0].text = 'changed';
  await assert.rejects(stageDeepSeekHistory(native, target, Buffer.from(JSON.stringify(altered)), binding, targetProject), /digest differs/);
  const staged = await stageDeepSeekHistory(native, target, raw, binding, targetProject);
  assert.equal(staged.sessions, 2);
  assert.equal(staged.messages, 3);
  assert.ok(staged.paths.every(({ log }) => log === 'session.v4.jsonl.zstd'));
  assert.deepEqual((await verifyDeepSeekHistory(native, target, raw, binding, targetProject)).missing, []);
  await native.use(target, 'zstd', async (store) => {
    const handle = await store.open('session-child', 'read');
    try {
      assert.equal(handle.header.cwd, `${targetProject}/nested`);
      assert.deepEqual((await handle.read()).events, conversationWithReply('子会话消息', '已检查'));
    } finally { await handle.close(); }
  });
  await assert.rejects(stageDeepSeekHistory(native, target, raw, binding, targetProject), /staging store is occupied/);
  await native.use(target, 'zstd', async (store) => {
    const handle = await store.open('session-parent', 'write');
    try {
      const message = conversation('目标端新增的消息')[0];
      await handle.append([{ ...message, seq: 1, data: { ...message.data, id: 'target-only' } }]);
      await handle.flush();
    } finally { await handle.close(); }
  });
  await assert.rejects(verifyDeepSeekHistory(native, target, raw, binding, targetProject), /already contains different history/);
});

test('DeepSeek Harness preserves referenced uploads outside the selected workspace directory', { skip: !runtime }, async (t) => {
  const directory = await fs.mkdtemp(path.join(os.tmpdir(), 'dsh-attachment-'));
  t.after(() => fs.rm(directory, { recursive: true, force: true }));
  const sourceHome = path.join(directory, 'source-home');
  const targetHome = path.join(directory, 'target-home');
  const source = path.join(sourceHome, 'sessions');
  const target = path.join(targetHome, 'sessions');
  await fs.mkdir(source, { recursive: true });
  await fs.mkdir(target, { recursive: true });
  const native = await openDeepSeekNative(runtime);
  const bytes = Buffer.from('上传的工作说明\n');
  const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=', 'base64');
  const { ref, image, imageBytes } = await native.attachments(sourceHome, async (store) => {
    const ref = await store.saveFile({ data: bytes, name: '说明.txt' });
    await store.saveFile({ data: Buffer.from('unrelated'), name: 'other.txt' });
    const image = await store.saveImage({ data: png, mediaType: 'image/png', name: 'pixel.png' });
    return { ref, image, imageBytes: Buffer.from((await store.readImage(image)).data) };
  });
  const events = conversation('检查附件');
  events[0].data.content.push({ type: 'file', attachment: ref }, { type: 'image', attachment: image });
  await native.use(source, 'zstd', (store) => writeSession(store, 'session-with-file', binding.sourceRoot, events));
  const raw = await captureDeepSeekHistory(native, source, binding, ['session-with-file']);
  const packageFile = JSON.parse(raw);
  assert.deepEqual(Object.fromEntries(packageFile.attachments.map(({ sha256, data }) => [sha256, data])), {
    [ref.attachmentId.slice(7)]: bytes.toString('base64'), [image.attachmentId.slice(7)]: imageBytes.toString('base64'),
  });
  const tampered = structuredClone(packageFile);
  tampered.attachments[0].data = Buffer.from('corrupt').toString('base64');
  await assert.rejects(stageDeepSeekHistory(native, target, Buffer.from(JSON.stringify(tampered)), binding, targetProject),
    /attachment digest differs/);
  await stageDeepSeekHistory(native, target, raw, binding, targetProject);
  await native.attachments(targetHome, async (store) => {
    const chunks = [];
    for await (const block of store.readFileStream(ref)) chunks.push(Buffer.from(block));
    assert.deepEqual(Buffer.concat(chunks), bytes);
    assert.deepEqual(Buffer.from((await store.readImage(image)).data), imageBytes);
    await fs.unlink(store.fileHostPath(ref));
  });
  await assert.rejects(verifyDeepSeekHistory(native, target, raw, binding, targetProject));
});

test('DeepSeek Harness upgrades a legacy plain generation on the staged copy', { skip: !runtime }, async (t) => {
  const root = await fs.mkdtemp(path.join(os.tmpdir(), 'dsh-legacy-'));
  t.after(() => fs.rm(root, { recursive: true, force: true }));
  const source = path.join(root, 'source');
  const target = path.join(root, 'target');
  const directory = path.join(source, '--workspace-source--', 'session-legacy');
  await fs.mkdir(directory, { recursive: true });
  await fs.mkdir(target);
  const native = await openDeepSeekNative(runtime);
  const events = conversation('历史格式消息');
  const serialized = native.serialize({ id: 'session-legacy', cwd: binding.sourceRoot, version: 4, isSeeded: false,
    createdAt: now, delegationDepth: 0 }, events).split('\n');
  serialized[0] = JSON.stringify({ ...JSON.parse(serialized[0]), version: 3 });
  const file = path.join(directory, 'session.v3.jsonl');
  await fs.writeFile(file, serialized.join('\n'));
  const before = await fs.readFile(file);
  const raw = await captureDeepSeekHistory(native, source, binding, ['session-legacy']);
  assert.equal(JSON.parse(raw).sessions[0].header.version, 4);
  const stage = await stageDeepSeekHistory(native, target, raw, binding, targetProject);
  assert.equal(stage.paths[0].log, 'session.v4.jsonl.zstd');
  assert.deepEqual(await fs.readFile(file), before);
  assert.deepEqual(await fs.readdir(directory), ['session.v3.jsonl']);
});
