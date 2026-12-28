import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

class FakeHttpFailure extends Error {
  constructor(status, code = 'request_failed') {
    super(code);
    this.status = status;
    this.code = code;
    this.userMessage = '';
  }
}

globalThis.__spSyncTestHttpFailure = FakeHttpFailure;

const storeStubs = new Map([
  [
    '@kit.BasicServicesKit',
    'export const pasteboard = { MIMETYPE_TEXT_PLAIN: "text/plain", createData: (m, t) => ({ m, t }), getSystemPasteboard: () => ({ setData: async () => {} }) };'
  ],
  ['../design/Strings', 'export const tr = (k) => k;\nexport const trError = (k) => k;'],
  [
    '../platform/Haptics',
    'export class Haptics { static tap() {} static selection() {} static success() {} static error() {} static attention() {} }'
  ],
  ['../platform/HubTransport', 'export const HttpFailure = globalThis.__spSyncTestHttpFailure;'],
  ['./HubRepository', 'export const segment = encodeURIComponent;'],
  ['./ToastCenter', 'export const toastCenter = { _log: [], success(m) { this._log.push(["success", m]); }, error(m) { this._log.push(["error", m]); }, show(m) { this._log.push(["info", m]); } };'],
  ['./Wire', 'export class Wire { static parse(s) { try { return JSON.parse(s || "{}"); } catch (_) { return {}; } } static text(r, k) { return typeof r?.[k] === "string" ? r[k] : ""; } }']
]);

registerHooks({
  resolve(spec, ctx, next) {
    if (spec.startsWith('.') && ['/SavedPromptPlacements.ts', '/UIPlacementProjection.ts', '/UIPlacementResolve.ts'].some(
      (path) => ctx.parentURL?.endsWith(path)
    )) {
      return resolveArkTSImport(spec, ctx.parentURL);
    }
    if (ctx.parentURL?.endsWith('/SavedPromptsStore.ets')) {
      if (storeStubs.has(spec)) {
        return { url: 'sp-sync-stub:' + spec, shortCircuit: true };
      }
      if (spec.startsWith('.')) {
        const target = new URL(spec, ctx.parentURL);
        const ext = existsSync(new URL(target.href + '.ts')) ? '.ts' : '.ets';
        return { url: target.href + ext, shortCircuit: true };
      }
    }
    return next(spec, ctx);
  },
  load(url, ctx, next) {
    if (url.endsWith('/UIPlacementsWire.ets')) {
      return { format: 'module', source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8')), shortCircuit: true };
    }
    if (url.startsWith('sp-sync-stub:')) {
      return { format: 'module', source: storeStubs.get(url.slice('sp-sync-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('/SavedPromptsStore.ets')) {
      const src = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(src, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, ctx);
  }
});

const { SavedPromptsStore } = await import('../entry/src/main/ets/models/SavedPromptsStore.ets');

function createModel(callImpl) {
  let generation = 1;
  let scope = 'hub-1:default';
  let cached = '';
  const listeners = new Set();
  const model = {
    demo: false,
    connected: true,
    draft: '',
    profile: { id: 'hub-1', manager: 'default' },
    scope: () => scope,
    connectionGeneration: () => generation,
    owns: (g, s) => g === generation && s === scope,
    isChat: () => true,
    operationBlocked: () => false,
    updateDraft: () => {},
    observeEvents(cb) {
      listeners.add(cb);
      return () => { listeners.delete(cb); };
    },
    emitEvent(payload, type) {
      for (const cb of listeners) cb(payload, type);
    },
    captureView: () => ({
      valid: () => true,
      read: async () => cached,
      write: async (val) => { cached = val; },
      clearIfUnchanged: async () => {}
    }),
    repo: () => ({
      call: callImpl
    }),
    bumpGeneration() { generation++; },
    switchScope(nextScope) {
      generation++;
      scope = nextScope;
      const [id, manager] = nextScope.split(':');
      model.profile = { id, manager: manager || 'default' };
    },
    getCached: () => cached
  };
  return model;
}

test('HTTP 404 on DELETE remove() keeps hub sync mode instead of permanently downgrading to local', async () => {
  const store = new SavedPromptsStore();
  const calls = [];
  const model = createModel(async (path, method, body) => {
    calls.push({ path, method, body });
    if (method === 'GET') {
      return { prompts: [{ id: 'sp1', name: 'first', text: 'First text' }] };
    }
    if (method === 'DELETE' && path === '/api/v1/assistant/saved-prompts/sp1') {
      throw new FakeHttpFailure(404, 'not_found');
    }
    if (method === 'POST' && path === '/api/v1/assistant/saved-prompts') {
      return { prompt: { id: 'sp2', name: 'second', text: 'Second text' } };
    }
    return {};
  });

  await store.refresh(model);
  assert.equal(store.mode, 'hub');

  // Deleting an already-deleted prompt returns 404; store removes it locally but stays in hub mode.
  const removed = await store.remove(model, 'sp1');
  assert.equal(removed, true);
  assert.equal(store.prompts.length, 0);
  assert.equal(store.mode, 'hub', '404 on DELETE /{id} must NOT permanently downgrade store to local mode');
  assert.equal(store.isPending('sp1'), false);

  // Subsequent save() must still hit the Hub API (POST), not local-only storage.
  const saved = await store.save(model, undefined, 'second', 'Second text');
  assert.equal(saved, true);
  assert.equal(calls.some((c) => c.method === 'POST'), true, 'subsequent save must still sync to Hub');
  assert.equal(store.prompts[0].id, 'sp2');
});

test('move() is mutually excluded with concurrent move(), remove(), and save() so deleted prompts cannot resurrect', async () => {
  const store = new SavedPromptsStore();
  const sp1 = { id: 'sp1', name: 'a', text: 'A' };
  const sp2 = { id: 'sp2', name: 'b', text: 'B' };
  const sp3 = { id: 'sp3', name: 'c', text: 'C' };

  const orderGate = deferred();
  const removeGate = deferred();
  const calls = [];
  const model = createModel((path, method, body) => {
    calls.push({ path, method, body });
    if (method === 'GET') {
      return Promise.resolve({ prompts: [sp1, sp2, sp3] });
    }
    if (method === 'PUT' && path === '/api/v1/assistant/saved-prompts/order') {
      return orderGate.promise;
    }
    if (method === 'DELETE') {
      return removeGate.promise;
    }
    return Promise.resolve({ prompt: { id: 'sp4', name: 'd', text: 'D' } });
  });

  await store.refresh(model);
  assert.deepEqual(store.prompts.map((p) => p.id), ['sp1', 'sp2', 'sp3']);

  // Start move(sp2, -1) -> PUT /order in flight
  const movePromise = store.move(model, 'sp2', -1);
  // Concurrent move on another item, remove on sp3, and save of new prompt must all be rejected while reorder is in flight.
  const concurrentMovePromise = store.move(model, 'sp3', -1);
  const concurrentRemovePromise = store.remove(model, 'sp3');
  const concurrentSavePromise = store.save(model, undefined, 'd', 'D');
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.filter((c) => c.method === 'PUT' && c.path.endsWith('/order')).length, 1, 'overlapping move() must not issue second PUT /order');
  assert.equal(calls.filter((c) => c.method === 'DELETE').length, 0, 'overlapping remove() must not issue DELETE while PUT /order is in flight');
  assert.equal(calls.filter((c) => c.method === 'POST').length, 0, 'overlapping save() must not issue POST while PUT /order is in flight');
  assert.equal(await concurrentMovePromise, false);
  assert.equal(await concurrentRemovePromise, false);
  assert.equal(await concurrentSavePromise, false);

  orderGate.resolve({ prompts: [sp2, sp1, sp3] });
  assert.equal(await movePromise, true);
  assert.deepEqual(store.prompts.map((p) => p.id), ['sp2', 'sp1', 'sp3']);

  // Reverse direction: while remove(sp3) is in flight, move(sp2, 1) must be rejected so it cannot send a stale ID list.
  const orderCallsBefore = calls.filter((c) => c.method === 'PUT' && c.path.endsWith('/order')).length;
  const removePromise = store.remove(model, 'sp3');
  const moveDuringRemovePromise = store.move(model, 'sp2', 1);
  await new Promise((r) => setImmediate(r));
  assert.equal(
    calls.filter((c) => c.method === 'PUT' && c.path.endsWith('/order')).length,
    orderCallsBefore,
    'move() must not issue PUT /order while remove() is in flight'
  );
  assert.equal(await moveDuringRemovePromise, false);
  removeGate.resolve({});
  assert.equal(await removePromise, true);
  assert.deepEqual(store.prompts.map((p) => p.id), ['sp2', 'sp1']);
});

test('transient offline refresh followed by reconnect restores hub mode on subsequent save() without needing manual configure()', async () => {
  const store = new SavedPromptsStore();
  const calls = [];
  const model = createModel(async (path, method, body) => {
    calls.push({ path, method, body });
    if (method === 'GET') return { prompts: [] };
    if (method === 'POST') return { prompt: { id: 'sp-hub', name: body.name, text: body.text } };
    return {};
  });

  // Start offline: refresh falls back to local view.
  model.connected = false;
  await store.refresh(model);
  assert.equal(store.mode, 'local');

  // Reconnect on same generation/scope without calling configure() first.
  model.connected = true;
  const saved = await store.save(model, undefined, 'synced', 'Should hit Hub');
  assert.equal(saved, true);
  assert.equal(store.mode, 'hub', 'reconnecting after transient offline must restore hub mode');
  assert.equal(calls.some((c) => c.method === 'POST'), true, 'save after reconnect must POST to Hub');
  assert.equal(store.prompts[0].id, 'sp-hub');
});

test('seeded interleaving: 50 seeds of refresh, save, move, remove, 404/405/409, and reconnects keep invariants intact', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const store = new SavedPromptsStore();
    const pendingCalls = [];
    let nextId = 10;

    const model = createModel((path, method, body, op, admit) => {
      const d = deferred();
      pendingCalls.push({ path, method, body, admit, deferred: d });
      return d.promise;
    });

    const initRefresh = store.refresh(model);
    // Let cache read settle onto the GET call.
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    assert.equal(pendingCalls.length, 1);
    pendingCalls.shift().deferred.resolve({
      prompts: [
        { id: 'sp1', name: 'one', text: 'One' },
        { id: 'sp2', name: 'two', text: 'Two' },
        { id: 'sp3', name: 'three', text: 'Three' }
      ]
    });
    await initRefresh;

    const ops = [];
    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.2) {
        const id = `sp${1 + Math.floor(rng() * 3)}`;
        ops.push(store.move(model, id, rng() < 0.5 ? -1 : 1));
      } else if (r < 0.4) {
        const id = `sp${1 + Math.floor(rng() * 3)}`;
        ops.push(store.remove(model, id));
      } else if (r < 0.6) {
        const n = ++nextId;
        ops.push(store.save(model, undefined, `p${n}`, `Prompt ${n}`));
      } else if (r < 0.72) {
        ops.push(store.refresh(model));
      } else if (r < 0.80) {
        model.connected = !model.connected;
      } else if (r < 0.86) {
        model.switchScope(rng() < 0.5 ? 'hub-1:default' : 'hub-2:default');
      } else if (pendingCalls.length > 0) {
        const idx = Math.floor(rng() * pendingCalls.length);
        const call = pendingCalls.splice(idx, 1)[0];
        if (call.method === 'DELETE' && rng() < 0.5) {
          call.deferred.reject(new FakeHttpFailure(404, 'not_found'));
        } else if (call.method === 'PUT' && call.path.endsWith('/order') && rng() < 0.4) {
          call.deferred.reject(new FakeHttpFailure(409, 'conflict'));
        } else if (call.method === 'POST') {
          const cid = `srv-${++nextId}`;
          call.deferred.resolve({ prompt: { id: cid, name: call.body.name, text: call.body.text } });
        } else if (call.method === 'GET') {
          call.deferred.resolve({ prompts: store.prompts.slice() });
        } else if (call.method === 'PUT' && call.path.endsWith('/order')) {
          call.deferred.resolve({ prompts: [] });
        } else {
          call.deferred.resolve({});
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    // Drain all remaining calls.
    for (let guard = 0; guard < 100 && pendingCalls.length > 0; guard++) {
      while (pendingCalls.length > 0) {
        const call = pendingCalls.shift();
        if (call.method === 'POST') {
          call.deferred.resolve({ prompt: { id: `srv-${++nextId}`, name: call.body.name, text: call.body.text } });
        } else if (call.method === 'GET') {
          call.deferred.resolve({ prompts: [] });
        } else {
          call.deferred.resolve({});
        }
      }
      await new Promise((r) => setImmediate(r));
      await new Promise((r) => setImmediate(r));
    }
    await Promise.all(ops);

    assert.deepEqual(store.pendingIds, [], `seed=${seed}: pendingIds must drain cleanly`);
    // Verify no duplicate prompt IDs in store.prompts
    const ids = store.prompts.map((p) => p.id);
    assert.equal(new Set(ids).size, ids.length, `seed=${seed}: duplicate prompt IDs found`);
  }
});
