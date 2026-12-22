import { createHash } from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';

const VERSION = '0.2.1-rc.3';
const LOG_VERSION = 4;
const FORMAT = 'clawmanager-trial-deepseek-harness-history.v1';
const MAX_BYTES = 24 * 1024 * 1024;
const MAX_LOG_BYTES = 16 * 1024 * 1024;
const MAX_LOG_FILE = 8 * 1024 * 1024;
const MAX_EVENTS = 100000;
const MAX_SESSIONS = 256;
const MAX_SELECTED = 64;
const MAX_ENTRIES = 2000;
const MAX_ATTACHMENTS = 256;
const PAGE = 100;
const ID = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/;
const SHA256 = /^[0-9a-f]{64}$/;
const GENERATION = /^session(?:\.v[1-9][0-9]*)?\.jsonl(\.zstd)?$/;

function requireCondition(condition, reason) {
  if (!condition) throw new Error(reason);
}

function logicalRoot(value) {
  requireCondition(typeof value === 'string' && value.startsWith('/') && !value.startsWith('//') &&
    value !== '/' && !value.endsWith('/') && path.posix.normalize(value) === value && Buffer.byteLength(value) <= 480 &&
    !/[\\\x00-\x1f\x7f]/.test(value), 'invalid DeepSeek Harness project root');
  return value;
}

function within(root, cwd) {
  if (cwd === undefined) return true;
  return typeof cwd === 'string' && !/[\\\x00-\x1f\x7f]/.test(cwd) && path.posix.normalize(cwd) === cwd &&
    (cwd === root || cwd.startsWith(root + '/'));
}

function selector(id) {
  requireCondition(typeof id === 'string' && ID.test(id), 'invalid DeepSeek Harness session ID');
  return id;
}

function validHeader(header, root) {
  requireCondition(header && header.version === LOG_VERSION && Number.isSafeInteger(header.createdAt) && header.createdAt >= 0 &&
    typeof header.isSeeded === 'boolean' && within(root, header.cwd), 'DeepSeek Harness session belongs to a different workspace or format');
  selector(header.id);
  if (header.parentSession !== undefined) selector(header.parentSession);
  if (header.isSeeded) requireCondition(header.parentSession !== undefined, 'seeded session is missing its parent');
}

function eventCount(events) {
  return events.reduce((count, event) => count + (event.type === 'user/message' || event.type === 'assistant/message' ? 1 : 0), 0);
}

function boundedRecord(record, root) {
  const { header, inheritedEventCount, events } = record;
  validHeader(header, root);
  requireCondition(Array.isArray(events) && events.length <= MAX_EVENTS &&
    Number.isSafeInteger(inheritedEventCount) && inheritedEventCount >= 0 && inheritedEventCount <= events.length &&
    (header.isSeeded || inheritedEventCount === 0), 'invalid DeepSeek Harness session history');
  let bytes = Buffer.byteLength(JSON.stringify(header));
  for (const [seq, event] of events.entries()) {
    requireCondition(event && event.seq === seq && typeof event.type === 'string' && event.type.length > 0,
      'DeepSeek Harness event sequence is incomplete');
    bytes += Buffer.byteLength(JSON.stringify(event)) + 1;
    requireCondition(bytes <= MAX_LOG_BYTES, 'DeepSeek Harness session exceeds the history limit');
  }
  return bytes;
}

function canonical(value) {
  if (Array.isArray(value)) return value.map(canonical);
  if (value && typeof value === 'object') {
    return Object.fromEntries(Object.keys(value).sort().map((key) => [key, canonical(value[key])]));
  }
  return value;
}

function digest(value) {
  return createHash('sha256').update(JSON.stringify(canonical(value))).digest('hex');
}

function safeEntry(name, type) {
  const entry = fs.lstatSync(name, { throwIfNoEntry: false });
  if (!entry) return undefined;
  requireCondition(type === 'directory' ? entry.isDirectory() : entry.isFile() && entry.nlink === 1,
    'DeepSeek Harness history has an unsafe path');
  requireCondition(!process.getuid || entry.uid === process.getuid(), 'DeepSeek Harness history belongs to another UID');
  return entry;
}

// The trial source is a read-only snapshot. Native listing can omit an
// unreadable header, so verify coverage against the committed directories.
function inspectDisk(root) {
  requireCondition(path.resolve(root) === root, 'invalid DeepSeek Harness session mount');
  if (!safeEntry(root, 'directory')) return { count: 0, compression: 'zstd' };
  requireCondition(fs.realpathSync(root) === root, 'invalid DeepSeek Harness session mount');
  let entries = 0;
  const compression = new Set();
  function* children(directory) {
    const listing = fs.opendirSync(directory);
    try {
      for (let item; (item = listing.readSync()); ) {
        requireCondition(++entries <= MAX_ENTRIES && !item.isSymbolicLink(), 'DeepSeek Harness history tree is unsafe or too large');
        yield item;
      }
    } finally {
      listing.closeSync();
    }
  }
  let count = 0;
  for (const project of children(root)) {
    if (!project.isDirectory()) continue;
    const projectPath = path.join(root, project.name);
    safeEntry(projectPath, 'directory');
    for (const session of children(projectPath)) {
      if (!session.isDirectory()) continue;
      const sessionPath = path.join(projectPath, session.name);
      safeEntry(sessionPath, 'directory');
      let found = false;
      for (const file of children(sessionPath)) {
        const generation = GENERATION.exec(file.name);
        if (!generation) continue;
        requireCondition(safeEntry(path.join(sessionPath, file.name), 'file')?.size <= MAX_LOG_FILE,
          'DeepSeek Harness history generation exceeds the file limit');
        compression.add(generation[1] ? 'zstd' : 'none');
        found = true;
      }
      if (found) count++;
    }
  }
  requireCondition(compression.size <= 1, 'DeepSeek Harness session storage mixes incompatible encodings');
  return { count, compression: compression.has('none') ? 'none' : 'zstd' };
}

export async function openDeepSeekNative(packageFile) {
  const require = createRequire(fs.realpathSync(packageFile));
  const packages = ['@deepseek-ai/dsh-session', '@deepseek-ai/dsh-session-persistence-jsonl', '@deepseek-ai/dsh-session-log-export'];
  for (const name of packages) {
    requireCondition(require(`${name}/package.json`).version === VERSION, 'DeepSeek Harness session module version differs');
  }
  const load = (name) => import(pathToFileURL(require.resolve(name)).href);
  const [{ Context }, session, persistence, logExport] = await Promise.all(['@deepseek-ai/cordis', ...packages].map(load));
  requireCondition(session.SESSION_FORMAT_VERSION === LOG_VERSION, 'DeepSeek Harness logical format differs');
  return {
    serialize: logExport.serializeSessionLog,
    zipEntries: logExport.sessionLogZipEntries,
    async attachments(home, action) {
      const name = '@deepseek-ai/dsh-attachment-local';
      requireCondition(require(`${name}/package.json`).version === VERSION, 'DeepSeek Harness attachment module version differs');
      const { LocalAttachmentStore } = await load(name);
      const ctx = new Context();
      const plugin = ctx.plugin(LocalAttachmentStore, { dshHome: home });
      try {
        await plugin.await();
        requireCondition(ctx.attachments, 'DeepSeek Harness attachment store did not start');
        return await action(ctx.attachments);
      } finally {
        await plugin.dispose();
      }
    },
    async use(root, compression, action) {
      const ctx = new Context();
      const plugin = ctx.plugin(persistence, { root, compression });
      try {
        await plugin.await();
        requireCondition(ctx.sessionPersistence, 'DeepSeek Harness persistence did not start');
        return await action(ctx.sessionPersistence);
      } finally {
        await plugin.dispose();
      }
    },
  };
}

async function list(store, count) {
  const listed = await store.list();
  requireCondition(listed.length === count, 'DeepSeek Harness omitted a corrupt or unsupported session');
  return new Map(listed.map(({ header }) => [selector(header.id), header]));
}

function selectedIDs(selected, headers, project) {
  requireCondition(Array.isArray(selected) && selected.length > 0 && selected.length <= MAX_SELECTED &&
    new Set(selected).size === selected.length, 'invalid DeepSeek Harness selection');
  const subagents = new Map();
  for (const header of headers.values()) {
    if (header.parentSession && (header.origin === 'subagent' || header.delegationDepth > 0)) {
      const children = subagents.get(header.parentSession) ?? [];
      children.push(header.id);
      subagents.set(header.parentSession, children);
    }
  }
  const result = new Set();
  const stack = selected.map(selector);
  const descendants = new Set();
  for (let id; (id = stack.pop()) !== undefined;) {
    if (descendants.has(id)) continue;
    descendants.add(id);
    requireCondition(descendants.size <= MAX_SESSIONS, 'too many related DeepSeek Harness sessions');
    stack.push(...(subagents.get(id) ?? []));
    const lineage = new Set();
    for (let parent = id; parent !== undefined && !result.has(parent); parent = headers.get(parent).parentSession) {
      requireCondition(!lineage.has(parent) && result.size + lineage.size < MAX_SESSIONS && headers.has(parent),
        'DeepSeek Harness has missing or cyclic session lineage');
      validHeader(headers.get(parent), project);
      lineage.add(parent);
    }
    for (const member of lineage) result.add(member);
  }
  return [...result].sort();
}

async function observe(store, id, project) {
  const handle = await store.open(id, 'read');
  try {
    const { header, inheritedEventCount } = handle;
    const { events } = await handle.read(0, MAX_EVENTS + 1);
    const record = { header, inheritedEventCount, events };
    requireCondition(header.id === id, 'DeepSeek Harness opened a different session');
    boundedRecord(record, project);
    return record;
  } finally {
    await handle.close();
  }
}

export async function inventoryDeepSeekHistory(native, root, project, after = '') {
  logicalRoot(project);
  if (after !== '') selector(after);
  const disk = inspectDisk(root);
  if (!disk.count) return { sessions: [], next: '' };
  return native.use(root, disk.compression, async (store) => {
    const headers = await list(store, disk.count);
    const ids = [...headers.keys()].filter((id) => id > after && within(project, headers.get(id).cwd)).sort();
    return { sessions: ids.slice(0, PAGE).map((id) => ({ id, title: '' })), next: ids.length > PAGE ? ids[PAGE - 1] : '' };
  });
}

function validBinding({ userId, instanceId, sourceRoot }) {
  requireCondition(Number.isSafeInteger(userId) && userId > 0 && Number.isSafeInteger(instanceId) && instanceId > 0,
    'invalid DeepSeek Harness instance binding');
  logicalRoot(sourceRoot);
}

async function attachmentReferences(native, sessions) {
  const refs = new Map();
  function remember(kind, ref) {
    const sha256 = typeof ref?.attachmentId === 'string' && ref.attachmentId.startsWith('sha256:') && ref.attachmentId.slice(7);
    requireCondition(SHA256.test(sha256) && Number.isSafeInteger(ref.bytes) && ref.bytes >= 0 && ref.bytes <= MAX_LOG_BYTES,
      'invalid or oversized DeepSeek Harness session attachment');
    const key = `${kind}:${sha256}:${kind === 'file' ? ref.name : ''}`;
    if (refs.has(key)) {
      const previous = refs.get(key).ref;
      requireCondition(previous.bytes === ref.bytes && previous.mediaType === ref.mediaType && previous.width === ref.width &&
        previous.height === ref.height, 'DeepSeek Harness attachment metadata differs');
    } else {
      requireCondition(refs.size < MAX_ATTACHMENTS, 'too many DeepSeek Harness session attachment references');
      refs.set(key, { kind, sha256, ref });
    }
  }
  // The pinned runtime identifies references by event schema, including
  // messages within tool results. Unrelated event payloads stay opaque.
  const deps = { attachments: {
    readImage(ref) { remember('image', ref); return { data: Buffer.alloc(0) }; },
    readFileStream(ref) { remember('file', ref); return []; },
  } };
  for (const record of sessions) {
    for await (const _entry of native.zipEntries(deps, native.serialize(record.header, record.events), record.header.id, false)) {
      // Iteration invokes the above handlers.
    }
  }
  return [...refs.values()];
}

function bytesDigest(data) {
  return createHash('sha256').update(data).digest('hex');
}

function attachmentPath(store, { kind, ref }) {
  return kind === 'image' ? store.imageHostPath(ref) : store.fileHostPath(ref);
}

function requireAttachmentPath(store, file) {
  const relative = path.relative(store.root, file);
  const parts = relative.split(path.sep);
  requireCondition(relative && !path.isAbsolute(relative) && parts.every((part) => part !== '..' && part !== '.'),
    'DeepSeek Harness attachment is outside its store');
  requireCondition(fs.realpathSync(file) === file, 'DeepSeek Harness attachment path is aliased');
  const info = fs.lstatSync(file);
  requireCondition(info.isFile() && (!process.getuid || info.uid === process.getuid()), 'DeepSeek Harness attachment is unsafe');
  return info;
}

async function readAttachment(store, attachment) {
  const info = requireAttachmentPath(store, attachmentPath(store, attachment));
  requireCondition(info.size === attachment.ref.bytes, 'DeepSeek Harness attachment byte count differs');
  let data;
  if (attachment.kind === 'image') {
    data = Buffer.from((await store.readImage(attachment.ref)).data);
  } else {
    let bytes = 0;
    const chunks = [];
    for await (const block of store.readFileStream(attachment.ref)) {
      bytes += block.length;
      requireCondition(bytes <= attachment.ref.bytes, 'DeepSeek Harness attachment changed during capture');
      chunks.push(Buffer.from(block));
    }
    data = Buffer.concat(chunks, bytes);
  }
  requireCondition(data.length === attachment.ref.bytes && bytesDigest(data) === attachment.sha256,
    'DeepSeek Harness attachment digest differs');
  return data;
}

async function captureAttachments(native, home, sessions, usedBytes) {
  const references = await attachmentReferences(native, sessions);
  if (!references.length) return [];
  return native.attachments(home, async (store) => {
    const blobs = new Map();
    for (const attachment of references) {
      if (!blobs.has(attachment.sha256)) {
        usedBytes += 4 * Math.ceil(attachment.ref.bytes / 3) + 120;
        requireCondition(usedBytes <= MAX_BYTES, 'DeepSeek Harness attachments exceed the archive limit');
      }
      const data = await readAttachment(store, attachment);
      if (!blobs.has(attachment.sha256)) blobs.set(attachment.sha256, data.toString('base64'));
    }
    return [...blobs].sort(([a], [b]) => a.localeCompare(b)).map(([sha256, data]) => ({ sha256, data }));
  });
}

async function requireAttachments(native, payload) {
  const references = await attachmentReferences(native, payload.sessions);
  const blobs = new Map();
  requireCondition(Array.isArray(payload.attachments) && payload.attachments.length <= MAX_ATTACHMENTS,
    'invalid DeepSeek Harness attachment archive');
  for (const { sha256, data } of payload.attachments) {
    requireCondition(typeof sha256 === 'string' && SHA256.test(sha256) && !blobs.has(sha256) && typeof data === 'string',
      'invalid or duplicate DeepSeek Harness attachment');
    const decoded = Buffer.from(data, 'base64');
    requireCondition(decoded.length <= MAX_LOG_BYTES && decoded.toString('base64') === data && bytesDigest(decoded) === sha256,
      'DeepSeek Harness archived attachment digest differs');
    blobs.set(sha256, decoded);
  }
  requireCondition(new Set(references.map(({ sha256 }) => sha256)).size === blobs.size &&
    references.every(({ sha256, ref }) => blobs.get(sha256)?.length === ref.bytes), 'DeepSeek Harness archived attachments differ from their references');
  return { references, blobs };
}

async function stageAttachments(native, home, { references, blobs }) {
  if (!references.length) return;
  await native.attachments(home, async (store) => {
    for (const attachment of references) {
      const data = blobs.get(attachment.sha256);
      const file = attachmentPath(store, attachment);
      if (!fs.existsSync(file)) {
        if (attachment.kind === 'image') {
          // Normalized images are already hashed in the transcript. Store the
          // original normalized bytes and let the native reader validate them.
          fs.mkdirSync(path.dirname(file), { recursive: true, mode: 0o700 });
          fs.writeFileSync(file, data, { flag: 'wx', mode: 0o600 });
        } else {
          const ref = await store.saveFile({ data, name: attachment.ref.name });
          requireCondition(ref.attachmentId === attachment.ref.attachmentId && ref.name === attachment.ref.name &&
            ref.bytes === attachment.ref.bytes, 'DeepSeek Harness restored file reference differs');
        }
      }
      await readAttachment(store, attachment);
    }
  });
}

async function attachmentLocations(native, home, references) {
  if (!references.length) return [];
  return native.attachments(home, async (store) => {
    const locations = new Map();
    for (const attachment of references) {
      const { sha256, ref, kind } = attachment;
      const add = (file) => {
        const parts = path.relative(home, file).split(path.sep);
        requireCondition(!path.isAbsolute(path.relative(home, file)) && parts[0] === 'attachments' &&
          parts.every((part) => part !== '' && part !== '.' && part !== '..'), 'DeepSeek Harness attachment path differs');
        locations.set(parts.join('/'), { parts, sha256, bytes: ref.bytes });
      };
      if (kind === 'file') add(path.join(store.root, 'file-objects', sha256.slice(0, 2), sha256));
      add(attachmentPath(store, attachment));
    }
    return [...locations.values()];
  });
}

export async function captureDeepSeekHistory(native, root, binding, selected, home = path.dirname(root)) {
  validBinding(binding);
  const disk = inspectDisk(root);
  requireCondition(disk.count > 0, 'DeepSeek Harness session store is empty');
  return native.use(root, disk.compression, async (store) => {
    const headers = await list(store, disk.count);
    const sessions = [];
    let bytes = 0;
    for (const id of selectedIDs(selected, headers, binding.sourceRoot)) {
      const record = await observe(store, id, binding.sourceRoot);
      bytes += Buffer.byteLength(JSON.stringify(record));
      requireCondition(bytes < MAX_BYTES, 'DeepSeek Harness selection exceeds the archive limit');
      sessions.push(record);
    }
    const attachments = await captureAttachments(native, home, sessions, bytes);
    const payload = Buffer.from(JSON.stringify({ format: FORMAT, user_id: binding.userId, instance_id: binding.instanceId,
      source_root: binding.sourceRoot, transcript_sha256: digest(sessions), sessions, attachments }));
    requireCondition(payload.length <= MAX_BYTES, 'DeepSeek Harness archive exceeds the history limit');
    return payload;
  });
}

function readBackup(raw, binding) {
  validBinding(binding);
  requireCondition(raw.length > 0 && raw.length <= MAX_BYTES, 'invalid DeepSeek Harness archive size');
  const payload = JSON.parse(new TextDecoder('utf-8', { fatal: true }).decode(raw));
  requireCondition(payload?.format === FORMAT && payload.user_id === binding.userId && payload.instance_id === binding.instanceId &&
    payload.source_root === binding.sourceRoot && Array.isArray(payload.sessions) && payload.sessions.length > 0 &&
    payload.sessions.length <= MAX_SESSIONS, 'DeepSeek Harness archive belongs to another instance or format');
  const known = new Map();
  let last = '';
  for (const record of payload.sessions) {
    boundedRecord(record, binding.sourceRoot);
    const { header } = record;
    requireCondition(header.id > last, 'duplicate or unordered DeepSeek Harness session ID');
    known.set(header.id, header);
    last = header.id;
  }
  for (const { header } of payload.sessions) {
    const seen = new Set();
    for (let current = header; current.parentSession !== undefined;) {
      requireCondition(!seen.has(current.id) && known.has(current.parentSession), 'DeepSeek Harness lineage is invalid');
      seen.add(current.id);
      current = known.get(current.parentSession);
    }
  }
  requireCondition(digest(payload.sessions) === payload.transcript_sha256, 'DeepSeek Harness transcript digest differs');
  return payload;
}

function relocated(payload, targetRoot) {
  logicalRoot(targetRoot);
  return payload.sessions.map((record) => record.header.cwd === undefined ? record : {
    ...record, header: { ...record.header, cwd: targetRoot + record.header.cwd.slice(payload.source_root.length) },
  });
}

function receipt(payload) {
  return { sessions: payload.sessions.length, messages: payload.sessions.reduce((count, { events }) => count + eventCount(events), 0),
    transcript_sha256: payload.transcript_sha256 };
}

function sessionLocation(store, root, header) {
  const location = store.locate(header);
  const parts = path.relative(root, location.path).split(path.sep);
  requireCondition(location.kind === 'jsonl' && parts.length === 3 &&
    parts.every((part) => part !== '..' && part !== '.' && part !== ''),
  'DeepSeek Harness native path is outside the session store');
  return { id: header.id, project: parts[0], session: parts[1], log: parts[2] };
}

export async function verifyDeepSeekHistory(native, root, raw, binding, targetRoot, home = path.dirname(root), planning = false) {
  const payload = readBackup(raw, binding);
  const expected = relocated(payload, targetRoot);
  const disk = inspectDisk(root);
  const { missing, paths } = await native.use(root, disk.compression, async (store) => {
    const headers = await list(store, disk.count);
    const missing = [];
    const paths = [];
    for (const record of expected) {
      const id = record.header.id;
      if (planning) paths.push(sessionLocation(store, root, record.header));
      if (!headers.has(id)) {
        missing.push(id);
        continue;
      }
      const actual = await observe(store, id, targetRoot);
      requireCondition(digest(actual) === digest(record), 'DeepSeek Harness target already contains different history');
    }
    return { missing, paths };
  });
  const { references } = await requireAttachments(native, payload);
  if (planning) {
    return { ...receipt(payload), missing, paths, compression: disk.compression,
      assets: await attachmentLocations(native, home, references) };
  }
  if (!missing.length && references.length) {
    await native.attachments(home, async (store) => {
      for (const attachment of references) await readAttachment(store, attachment);
    });
  }
  return { ...receipt(payload), missing };
}

export async function stageDeepSeekHistory(native, stage, raw, binding, targetRoot, compression = 'zstd', home = path.dirname(stage)) {
  const payload = readBackup(raw, binding);
  const attachments = await requireAttachments(native, payload);
  const expected = relocated(payload, targetRoot);
  requireCondition(safeEntry(stage, 'directory') && (!attachments.references.length ||
    (safeEntry(home, 'directory') && fs.realpathSync(home) === home)), 'invalid DeepSeek Harness restore staging directory');
  requireCondition(inspectDisk(stage).count === 0, 'DeepSeek Harness staging store is occupied');
  const paths = await native.use(stage, compression, async (store) => {
    const locations = [];
    for (const record of expected) {
      const { header, events, inheritedEventCount } = record;
      const handle = await store.create(header, { inheritedEventCount });
      try {
        if (events.length > 0) await handle.append(events);
        await handle.flush();
      } finally {
        await handle.close();
      }
      locations.push(sessionLocation(store, stage, header));
    }
    return locations;
  });
  await stageAttachments(native, home, attachments);
  const verified = await verifyDeepSeekHistory(native, stage, raw, binding, targetRoot, home);
  requireCondition(verified.missing.length === 0, 'DeepSeek Harness staged readback is missing a session');
  return { ...receipt(payload), paths };
}

function readWorkerInput() {
  const input = Buffer.alloc(MAX_BYTES + 1);
  let length = 0;
  while (length < input.length) {
    const read = fs.readSync(0, input, length, input.length - length);
    if (read === 0) return input.subarray(0, length);
    length += read;
  }
  throw new Error('DeepSeek Harness request exceeds the history limit');
}

async function worker() {
  const [operation, packageFile, home, user, instance, sourceRoot, targetRoot, option] = process.argv.slice(2);
  const binding = { userId: Number(user), instanceId: Number(instance), sourceRoot };
  validBinding(binding);
  logicalRoot(targetRoot);
  const root = path.join(home, 'sessions');
  const native = await openDeepSeekNative(packageFile);
  switch (operation) {
    case 'health':
      await native.attachments(home, () => undefined);
      return { ready: true };
    case 'inventory':
      return inventoryDeepSeekHistory(native, root, sourceRoot, option);
    case 'capture':
      return captureDeepSeekHistory(native, root, binding, JSON.parse(readWorkerInput()), home);
    case 'plan':
    case 'verify':
      return verifyDeepSeekHistory(native, root, readWorkerInput(), binding, targetRoot, home, operation === 'plan');
    case 'stage':
      requireCondition(option === 'zstd' || option === 'none', 'invalid DeepSeek Harness storage compression');
      fs.mkdirSync(root, { mode: 0o700 });
      return stageDeepSeekHistory(native, root, readWorkerInput(), binding, targetRoot, option, home);
    default:
      throw new Error('unknown DeepSeek Harness history operation');
  }
}

// Kubernetes projects ConfigMap entries as symlinks. Node resolves the module URL.
if (process.argv[1] && fs.existsSync(process.argv[1]) && import.meta.url === pathToFileURL(fs.realpathSync(process.argv[1])).href) {
  try {
    const response = await worker();
    process.stdout.write(Buffer.isBuffer(response) ? response : JSON.stringify(response));
  } catch {
    process.exitCode = 1;
  }
}
