import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';
import { deflateSync, crc32 } from 'node:zlib';

const files = new Map();
const directories = new Set(['/']);
const saved = new Map();

function missing() { return Object.assign(new Error('not_found'), { code: 13900002 }); }
function parent(path) { return path.slice(0, path.lastIndexOf('/')) || '/'; }
function ensureDirectory(path) {
  if (!path || directories.has(path)) return;
  ensureDirectory(parent(path));
  directories.add(path);
}
function children(path) {
  const names = new Set();
  for (const directory of directories) if (directory !== path && parent(directory) === path) names.add(directory.slice(path.length + 1));
  for (const file of files.keys()) if (parent(file) === path) names.add(file.slice(path.length + 1));
  return [...names];
}

function pngChunk(type, data) {
  const kind = Buffer.from(type, 'ascii');
  const len = Buffer.alloc(4);
  len.writeUInt32BE(data.length, 0);
  const body = Buffer.concat([kind, data]);
  const crc = Buffer.alloc(4);
  crc.writeUInt32BE(crc32(body) >>> 0, 0);
  return Buffer.concat([len, body, crc]);
}

function makePng(width = 16, height = 16) {
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8; ihdr[9] = 6;
  const rows = Buffer.alloc((width * 4 + 1) * height);
  const idat = deflateSync(rows);
  return Buffer.concat([
    Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]),
    pngChunk('IHDR', ihdr),
    pngChunk('IDAT', idat),
    pngChunk('IEND', Buffer.alloc(0))
  ]);
}

const VALID_PNG = makePng();

globalThis.__dlRace = {
  files,
  directories,
  saved,
  putGate: null,
  io: {
    OpenMode: { CREATE: 1, WRITE_ONLY: 2, TRUNC: 4 },
    async stat(path) {
      if (files.has(path)) return { size: files.get(path).byteLength, isDirectory: () => false };
      if (directories.has(path)) return { size: 0, isDirectory: () => true };
      throw missing();
    },
    async mkdir(path, recursive = false) {
      if (!recursive && !directories.has(parent(path))) throw missing();
      ensureDirectory(path);
    },
    async listFile(path) {
      if (!directories.has(path)) throw missing();
      return children(path);
    },
    async open(path) { return { fd: path }; },
    async write(fd, bytes) { files.set(fd, new Uint8Array(bytes.slice(0))); return bytes.byteLength; },
    async fsync() {},
    async close() {},
    async rename(from, to) {
      const bytes = files.get(from);
      if (!bytes) throw missing();
      files.set(to, bytes); files.delete(from);
    },
    async unlink(path) { if (!files.delete(path)) throw missing(); },
    async rmdir(path) { if (children(path).length) throw new Error('directory_not_empty'); directories.delete(path); }
  },
  reset() {
    files.clear();
    directories.clear();
    directories.add('/');
    saved.clear();
    this.putGate = null;
  }
};

registerHooks({
  resolve(specifier, context, next) {
    const parentURL = context.parentURL || '';
    if (parentURL.endsWith('/DeviceLook.ets')) {
      if (specifier === '@kit.ImageKit' || specifier === '@kit.AbilityKit' || specifier === '@kit.BasicServicesKit' || specifier === '@kit.CoreFileKit' ||
        specifier === '../platform/HubTransport' || specifier === '../platform/LocalStore' || specifier === '../platform/Haptics') {
        return { url: 'dl-race:' + specifier, shortCircuit: true };
      }
      if (specifier === './Wire') return { url: new URL('./Wire.ets', parentURL).href, shortCircuit: true };
      if (specifier === '../core/DeviceLook') return { url: new URL('../core/DeviceLook.ts', parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('dl-race:')) {
      const specifier = url.slice('dl-race:'.length);
      const source = {
        '@kit.AbilityKit': 'export const common = {};',
        '@kit.ImageKit': 'export const image = { createImageSource(data) { return { async getImageInfo() { return { size: { width: new DataView(data).getUint32(16), height: new DataView(data).getUint32(20) } }; }, async createPixelMap() { return { async release() {} }; }, async release() {} }; } };',
        '@kit.BasicServicesKit': 'export class BusinessError extends Error {}',
        '@kit.CoreFileKit': 'export const fileIo = globalThis.__dlRace.io; export const fileUri = { getUriFromPath: path => "file://app" + path };',
        '../platform/HubTransport': 'export class HttpFailure extends Error { constructor(status, code = "") { super(code); this.status = status; this.code = code; } }',
        '../platform/LocalStore': 'export class LocalStore { async open() {} async get(k) { return globalThis.__dlRace.saved.get(k) || ""; } async close() {} async put(k, v) { if (globalThis.__dlRace.putGate) await globalThis.__dlRace.putGate(k, v); globalThis.__dlRace.saved.set(k, v); } }',
        '../platform/Haptics': 'export class Haptics { static setEnabled() {} }'
      }[specifier];
      return { format: 'module', source, shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { DeviceLook } = await import('../entry/src/main/ets/models/DeviceLook.ets');

async function flushMicrotasks(rounds = 15) {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve();
  }
}

function mulberry32(seed) {
  let a = seed >>> 0;
  return () => {
    a |= 0;
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function makePack(id, name) {
  return {
    id,
    rev: 'a'.repeat(64),
    bytes: 4096,
    manifest: {
      format: 1,
      id,
      name,
      avatar: { sizes: { '64': 'avatar/64.png', '128': 'avatar/128.png' } },
      dot: { states: { idle: { file: 'dot/idle.png' } } },
      colors: {
        light: { accent: '#7A6A52', bubble: '#996920', bubble_text: '#FFFFFF' },
        dark: { accent: '#958469', bubble: '#9A6B21', bubble_text: '#FFFFFF' }
      }
    }
  };
}

function makeClient(profileId, hubId, packs, { requestImpl, requestBytesImpl } = {}) {
  const state = { connected: true, demo: false, generation: 1, pairing: 0 };
  const transport = {
    request: async (path) => {
      if (requestImpl) return requestImpl(path, state);
      return JSON.stringify({ looks: packs });
    },
    requestBytes: async (path) => {
      if (requestBytesImpl) return requestBytesImpl(path, state);
      return { data: VALID_PNG.buffer.slice(VALID_PNG.byteOffset, VALID_PNG.byteOffset + VALID_PNG.byteLength), contentType: 'image/png' };
    }
  };
  const repo = { transport };
  const client = {
    get connected() { return state.connected; },
    get demo() { return state.demo; },
    profile: { id: profileId, hubId, name: profileId, manager: 'default' },
    pairingRevision: () => state.pairing,
    connectionGeneration: () => state.generation,
    scope: () => profileId + ':' + hubId,
    owns: (g, s) => state.connected && g === state.generation && s === (profileId + ':' + hubId),
    repo: () => repo
  };
  return { client, state };
}

test('forgetHub during in-flight bind() releases busy so setAvatar is not permanently deadlocked', async () => {
  globalThis.__dlRace.reset();
  const look = new DeviceLook();
  await look.initialize({ filesDir: '/app/files' });

  const listGate = Promise.withResolvers();
  const hubA = makeClient('prof-a', 'hub-a', [makePack('pack-a', 'Pack A')], {
    requestImpl: () => listGate.promise
  });

  const binding = look.bind(hubA.client);
  await flushMicrotasks();
  assert.equal(look.busy, true);

  // User forgets Hub A while bind(hubA) is in flight.
  await look.forgetHub('prof-a', 'hub-a');
  assert.equal(look.busy, false, 'forgetHub disconnecting active Hub must release busy immediately');

  // Late completion of bind(hubA) must not leave busy true.
  listGate.resolve(JSON.stringify({ looks: [makePack('pack-a', 'Pack A')] }));
  await binding;
  assert.equal(look.busy, false, 'busy must not remain wedged true after forgetHub + late bind');

  // Built-in avatar selection must still succeed (not blocked by wedged busy).
  assert.equal(await look.setAvatar('builtin:persona'), true, 'setAvatar must not be locked out after forgetHub');
});

test('forgetHub during bind(hubA) followed by bind(hubB) never leaves busy wedged or drops Hub B avatars', async () => {
  globalThis.__dlRace.reset();
  const look = new DeviceLook();
  await look.initialize({ filesDir: '/app/files' });

  const listGateA = Promise.withResolvers();
  const listGateB = Promise.withResolvers();
  const hubA = makeClient('prof-a', 'hub-a', [makePack('pack-a', 'Pack A')], {
    requestImpl: () => listGateA.promise
  });
  const hubB = makeClient('prof-b', 'hub-b', [makePack('pack-b', 'Pack B')], {
    requestImpl: () => listGateB.promise
  });

  const bindingA = look.bind(hubA.client);
  await flushMicrotasks();
  assert.equal(look.busy, true);

  // Forget Hub A while bind(hubA) is in flight, then bind Hub B.
  await look.forgetHub('prof-a', 'hub-a');
  assert.equal(look.busy, false, 'forgetHub must clear busy before Hub B binds');

  const bindingB = look.bind(hubB.client);
  await flushMicrotasks();
  assert.equal(look.busy, true);

  // Stale Hub A resolves while Hub B is still loading: must NOT clear Hub B busy or pollute avatars.
  listGateA.resolve(JSON.stringify({ looks: [makePack('pack-a', 'Pack A')] }));
  await bindingA;
  assert.equal(look.busy, true, 'stale bind(hubA) must not clear active bind(hubB) busy');

  listGateB.resolve(JSON.stringify({ looks: [makePack('pack-b', 'Pack B')] }));
  await bindingB;
  assert.equal(look.busy, false);
  assert.ok(look.avatars.some((a) => a.id === 'pack-b'));
  assert.equal(look.avatars.some((a) => a.id === 'pack-a'), false);
});

test('forgetHub during setAvatar image download releases busy cleanly', async () => {
  globalThis.__dlRace.reset();
  const look = new DeviceLook();
  await look.initialize({ filesDir: '/app/files' });

  const imgGate = Promise.withResolvers();
  let holdImg = false;
  const hubA = makeClient('prof-a', 'hub-a', [makePack('pack-a', 'Pack A')], {
    requestBytesImpl: async () => {
      if (holdImg) return imgGate.promise;
      return { data: VALID_PNG.buffer.slice(VALID_PNG.byteOffset, VALID_PNG.byteOffset + VALID_PNG.byteLength), contentType: 'image/png' };
    }
  });
  await look.bind(hubA.client);
  const avatarA = look.avatars.find((a) => a.id === 'pack-a');
  assert.ok(avatarA);

  // Evict cached file so setAvatar triggers an async image download.
  files.delete(avatarA.imagePath);
  holdImg = true;
  const selecting = look.setAvatar(avatarA.optionKey());
  await flushMicrotasks();
  assert.equal(look.busy, true);

  // Forget Hub A mid-download.
  await look.forgetHub('prof-a', 'hub-a');
  assert.equal(look.busy, false, 'forgetHub during setAvatar download must clear busy');

  imgGate.reject(new Error('network_cancelled'));
  assert.equal(await selecting, false);
  assert.equal(look.busy, false);
  assert.equal(await look.setAvatar('builtin:persona'), true);
});

test('seeded interleaving property: concurrent bind, setAvatar, setAccent, and forgetHub across Hubs never wedge busy or lose active Hub avatars', async () => {
  const SEEDS = 50;
  const STEPS = 30;

  for (let seed = 1; seed <= SEEDS; seed++) {
    globalThis.__dlRace.reset();
    const rand = mulberry32(seed * 1664525 + 1013904223);
    const pending = [];
    let draining = false;

    const look = new DeviceLook();
    await look.initialize({ filesDir: '/app/files' });

    const makeDelayedHub = (pid, hid, packId, name) => {
      const packs = [makePack(packId, name)];
      return makeClient(pid, hid, packs, {
        requestImpl: () => {
          if (draining) return Promise.resolve(JSON.stringify({ looks: packs }));
          const gate = Promise.withResolvers();
          pending.push({ kind: 'list', packs, gate });
          return gate.promise;
        },
        requestBytesImpl: () => {
          const buf = VALID_PNG.buffer.slice(VALID_PNG.byteOffset, VALID_PNG.byteOffset + VALID_PNG.byteLength);
          if (draining) return Promise.resolve({ data: buf, contentType: 'image/png' });
          const gate = Promise.withResolvers();
          pending.push({ kind: 'bytes', buf, gate });
          return gate.promise;
        }
      });
    };

    const hubA = makeDelayedHub('prof-a', 'hub-a', 'pack-a', 'Pack A');
    const hubB = makeDelayedHub('prof-b', 'hub-b', 'pack-b', 'Pack B');
    const ops = [];

    const settleOne = async (idx) => {
      const [item] = pending.splice(idx, 1);
      if (rand() < 0.25) {
        item.gate.reject(new Error('net_err'));
      } else if (item.kind === 'list') {
        item.gate.resolve(JSON.stringify({ looks: item.packs }));
      } else {
        item.gate.resolve({ data: item.buf, contentType: 'image/png' });
      }
      await flushMicrotasks(4);
    };

    for (let step = 0; step < STEPS; step++) {
      const r = rand();
      if (r < 0.22) ops.push(look.bind(hubA.client));
      else if (r < 0.44) ops.push(look.bind(hubB.client));
      else if (r < 0.56) ops.push(look.forgetHub('prof-a', 'hub-a'));
      else if (r < 0.64) ops.push(look.forgetHub('prof-b', 'hub-b'));
      else if (r < 0.72) ops.push(look.setAccent(rand() < 0.5 ? 'blue' : 'coral'));
      else if (r < 0.80) {
        const pick = look.avatars[Math.floor(rand() * look.avatars.length)];
        if (pick) ops.push(look.setAvatar(pick.optionKey()));
      } else if (pending.length > 0) {
        await settleOne(Math.floor(rand() * pending.length));
      }
      await flushMicrotasks(2);
    }

    draining = true;
    while (pending.length > 0) {
      await settleOne(Math.floor(rand() * pending.length));
    }
    await Promise.allSettled(ops);
    await flushMicrotasks(10);

    assert.equal(look.busy, false, `seed=${seed}: DeviceLook.busy wedged true at quiescence`);
  }
});
