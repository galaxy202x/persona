import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { testFixture } from './support/test-resources.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.AssetStoreKit') return { url: 'cs-fence:asset', shortCircuit: true };
    if (specifier === '@kit.ImageKit') return { url: 'cs-fence:image', shortCircuit: true };
    if (specifier === '@kit.IMEKit') return { url: 'cs-fence:ime', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'cs-fence:arkts', shortCircuit: true };
    if (specifier === '@kit.CryptoArchitectureKit') return { url: 'cs-fence:crypto', shortCircuit: true };
    if (specifier === '@kit.BasicServicesKit') return { url: 'cs-fence:zlib', shortCircuit: true };
    if (context.parentURL?.endsWith('/ComputerScreen.ets')) {
      if (specifier === './ClientModel') return { url: 'cs-fence:client', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'cs-fence:repository', shortCircuit: true };
      if (specifier === '../platform/HubTransport') return { url: 'cs-fence:transport', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      for (const ext of ['.ets', '.ts']) {
        const candidate = new URL(base.href + ext);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'cs-fence:asset') {
      return { format: 'module', shortCircuit: true, source: 'export const asset = { Tag: {}, ReturnType: {}, Accessibility: {}, SyncType: {}, ConflictResolution: {}, query: async () => [], add: async () => {}, remove: async () => {} };' };
    }
    if (url === 'cs-fence:ime') {
      return { format: 'module', shortCircuit: true, source: 'export const inputMethod = {};' };
    }
    if (url === 'cs-fence:image') {
      return { format: 'module', shortCircuit: true, source: 'export const image = { PixelMapFormat: { BGRA_8888: 1 } };' };
    }
    if (url === 'cs-fence:arkts') {
      return { format: 'module', shortCircuit: true, source: `
        class Encoder { encodeInto(v) { return new globalThis.TextEncoder().encode(v); } static create() { return new Encoder(); } }
        class Decoder { constructor(o = {}) { this.d = new globalThis.TextDecoder('utf-8', o); } decodeToString(v) { return this.d.decode(v); } }
        export const taskpool = { Task: class { constructor(fn, ...args) { this.fn = fn; this.args = args; } setTransferList() {} }, execute: async t => t.fn(...t.args) };
        export const util = { TextEncoder: Encoder, TextDecoder: { create(_e, o = {}) { return new Decoder(o); } } };
      ` };
    }
    if (url === 'cs-fence:crypto') {
      return { format: 'module', shortCircuit: true, source: `import { createHash } from 'node:crypto'; export const cryptoFramework = { createMd() { const h = createHash('sha256'); return { updateSync({ data }) { h.update(data); }, digestSync() { return { data: new Uint8Array(h.digest()) }; } }; } };` };
    }
    if (url === 'cs-fence:zlib') {
      return { format: 'module', shortCircuit: true, source: `
        export const zlib = { createZipSync() { return { getZStream: async () => ({}), inflateInit2: async () => 0, inflate: async () => 0, inflateEnd: async () => 0 }; }, ReturnStatus: { OK: 0, BUF_ERROR: -5 }, CompressFlushMode: { NO_FLUSH: 0 } };
      ` };
    }
    if (url === 'cs-fence:client') {
      return { format: 'module', shortCircuit: true, source: 'export class ClientModel {}' };
    }
    if (url === 'cs-fence:repository') {
      return { format: 'module', shortCircuit: true, source: 'export function segment(v) { return encodeURIComponent(v); } export class HubRepository {}' };
    }
    if (url === 'cs-fence:transport') {
      return { format: 'module', shortCircuit: true, source: 'export class HubTransport {} export class HttpFailure extends Error { constructor(status, code) { super(code); this.status = status; this.code = code; } }' };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      let source = readFileSync(new URL(url), 'utf8');
      if (url.endsWith('.ets')) source = source.replace(/@(?:ObservedV2|Concurrent)\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { ComputerScreen } = await import('../entry/src/main/ets/models/ComputerScreen.ets');
const createScreen = testFixture(ComputerScreen, screen => screen.close());
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

function be32(value) {
  return [(value >>> 24) & 255, (value >>> 16) & 255, (value >>> 8) & 255, value & 255];
}

function serverHandshake(width = 2, height = 1) {
  const name = [...new TextEncoder().encode('Mac')];
  return new Uint8Array([
    ...new TextEncoder().encode('RFB 003.008\n'),
    1, 1, 0, 0, 0, 0,
    (width >>> 8) & 255, width & 255, (height >>> 8) & 255, height & 255,
    ...new Array(16).fill(0), ...be32(name.length), ...name
  ]);
}

async function flushMicrotasks(rounds = 25) {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve();
  }
}

class MockStream {
  closed = false;
  onState;
  onBinary;
  sent = [];
  async connect(_onMsg, onState, onBinary) {
    this.onState = onState;
    this.onBinary = onBinary;
  }
  sendBinary(bytes) {
    if (this.closed) return false;
    this.sent.push([...new Uint8Array(bytes)]);
    return true;
  }
  close() { this.closed = true; }
  receive(bytes) {
    const copy = new Uint8Array(bytes);
    this.onBinary?.(copy.buffer);
  }
  state(s) { this.onState?.(s); }
}

function makeHost({ callImpl, requestImpl } = {}) {
  const streams = [];
  const macA = ResourceRow.from({ id: 'mac-a', manager: 'work', name: 'Mac A', online: true, trust: 'confirmed', os: 'mac' }, 'machine');
  const macB = ResourceRow.from({ id: 'mac-b', manager: 'work', name: 'Mac B', online: true, trust: 'confirmed', os: 'mac' }, 'machine');
  const repository = {
    transport: {
      stream: () => {
        const s = new MockStream();
        streams.push(s);
        return s;
      },
      request: async (path, method, body) => (requestImpl ? requestImpl(path, method, body) : '{}')
    },
    call: async (path) => (callImpl ? callImpl(path) : { screen_sharing: true })
  };
  const parent = {
    demo: false,
    connected: true,
    profile: { manager: 'work' },
    machines: [macA, macB],
    async viewFor() { return this; },
    connectionGeneration() { return 1; },
    scope() { return 'hub:work'; },
    owns(g, s) { return this.connected && g === 1 && s === 'hub:work'; },
    screenShareModuleAllowed() { return true; },
    screenShareAllowedFor() { return true; },
    repo() { return repository; }
  };
  return { parent, macA, macB, streams, repository };
}

async function openLive(screen, parent, row, streams) {
  const before = streams.length;
  const opening = screen.open(parent, row);
  await flushMicrotasks();
  assert.equal(streams.length, before + 1);
  const stream = streams[before];
  stream.receive(serverHandshake());
  await flushMicrotasks();
  assert.equal(screen.phase, 'live');
  return { opening, stream };
}

test('stale readRemoteClipboard from previous machine cannot overwrite active machine clipboard', async () => {
  const clipAGate = Promise.withResolvers();
  const { parent, macA, macB, streams } = makeHost({
    callImpl: async (path) => {
      if (path === '/api/v1/machines/mac-a/computer/clipboard') return clipAGate.promise;
      return { screen_sharing: true };
    }
  });
  const screen = createScreen();
  const openA = await openLive(screen, parent, macA, streams);
  const staleRead = screen.readRemoteClipboard();
  await flushMicrotasks();

  const openB = await openLive(screen, parent, macB, streams);
  screen.clipboard = 'mac-b-clipboard';

  clipAGate.resolve({ text: 'mac-a-secret' });
  const staleResult = await staleRead;

  assert.equal(staleResult, '', 'stale read from mac-a must resolve empty after switching to mac-b');
  assert.equal(screen.clipboard, 'mac-b-clipboard', 'mac-a clipboard must not overwrite mac-b clipboard');

  screen.close();
  await openA.opening;
  await openB.opening;
});

test('stale writeRemoteClipboard with andPaste does not fire Cmd+V on a newly opened machine', async () => {
  const postAGate = Promise.withResolvers();
  const { parent, macA, macB, streams } = makeHost({
    requestImpl: async (path) => {
      if (path === '/api/v1/machines/mac-a/computer/clipboard') return postAGate.promise;
      return '{}';
    }
  });
  const screen = createScreen();
  const openA = await openLive(screen, parent, macA, streams);
  assert.equal(screen.grantControl(), true);

  const staleWrite = screen.writeRemoteClipboard('mac-a-paste-secret', true);
  await flushMicrotasks();

  const openB = await openLive(screen, parent, macB, streams);
  assert.equal(screen.grantControl(), true);
  screen.keysReadyAt = 0;
  const sentBeforeB = openB.stream.sent.length;

  postAGate.resolve('{}');
  const writeOk = await staleWrite;

  assert.equal(writeOk, false, 'stale writeRemoteClipboard must return false after machine switch');
  assert.equal(openB.stream.sent.length, sentBeforeB, 'stale writeRemoteClipboard must not send Cmd+V to mac-b');

  screen.close();
  await openA.opening;
  await openB.opening;
});

test('close cancels pending input settle delay timer and does not block subsequent machine input queue', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout', 'Date'] });
  const { parent, macA, macB, streams } = makeHost();
  const screen = createScreen();
  const openA = await openLive(screen, parent, macA, streams);
  assert.equal(screen.grantControl(), true);

  // keysReadyAt is Date.now() + 3500; enqueueInput starts a 3500ms timer on mac-a.
  const keyA = screen.pressKey(0x61);
  await flushMicrotasks();

  // Switch to mac-b immediately while mac-a's input settle timer is pending.
  const openB = await openLive(screen, parent, macB, streams);
  assert.equal(screen.grantControl(), true);
  screen.keysReadyAt = 0;

  // The stale mac-a pressKey must already have settled to false without waiting 3500ms,
  // and mac-b's pressKey must execute immediately without waiting behind mac-a's inputTail.
  let keyASettled = false;
  let keyAResult = null;
  keyA.then((v) => { keyASettled = true; keyAResult = v; });

  let keyBSettled = false;
  let keyBResult = null;
  const keyB = screen.pressKey(0x62);
  keyB.then((v) => { keyBSettled = true; keyBResult = v; });

  await flushMicrotasks();
  assert.equal(keyASettled, true, 'closing mac-a must cancel its waiting input settle timer immediately');
  assert.equal(keyAResult, false);
  assert.equal(keyBSettled, true, 'mac-b input must not be blocked behind mac-a inputTail');
  assert.equal(keyBResult, true);

  screen.close();
  await openA.opening;
  await openB.opening;
});

test('stream failure while lockComputer is in flight resets locking state instead of wedging it true', async () => {
  const lockGate = Promise.withResolvers();
  const { parent, macA, streams } = makeHost({
    requestImpl: async (path) => {
      if (path.endsWith('/computer/lock')) return lockGate.promise;
      return '{}';
    }
  });
  const screen = createScreen();
  const openA = await openLive(screen, parent, macA, streams);

  const lockPromise = screen.lockComputer();
  await flushMicrotasks();
  assert.equal(screen.locking, true);

  // Stream dies -> fail() runs and bumps attempt before lock request resolves.
  openA.stream.state('closed');
  await flushMicrotasks();
  await openA.opening;
  assert.equal(screen.phase, 'failed');
  assert.equal(screen.locking, false, 'fail() must clear in-flight locking flag');

  lockGate.resolve('{"desktop":"locked"}');
  assert.equal(await lockPromise, false);
  assert.equal(screen.locking, false);

  screen.close();
});
