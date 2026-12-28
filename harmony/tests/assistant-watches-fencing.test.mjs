import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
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

const toasts = [];
globalThis.__awFenceToasts = toasts;

registerHooks({
  resolve(specifier, context, next) {
    if (
      specifier.startsWith('@kit.') ||
      specifier.startsWith('@ohos.') ||
      specifier.endsWith('/design/Strings') ||
      specifier.endsWith('/ToastCenter')
    ) {
      return { url: 'awf-stub:' + specifier, shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('awf-stub:')) {
      const spec = url.slice('awf-stub:'.length);
      if (spec.endsWith('/design/Strings')) {
        return { format: 'module', shortCircuit: true, source: 'export const tr = (k) => k; export const trError = (k) => k;' };
      }
      if (spec.endsWith('/ToastCenter')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: 'export const toastCenter = { success(m) { globalThis.__awFenceToasts.push(["success", m]); }, error(m) { globalThis.__awFenceToasts.push(["error", m]); } };'
        };
      }
      return { format: 'module', shortCircuit: true, source: 'export const i18n = { getSystemLanguage: () => "en-US" };' };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { AssistantWatchesModel } = await import('../entry/src/main/ets/models/AssistantWatchesModel.ets');

function makeWatch(id, title, status = 'active') {
  return {
    id,
    title,
    source: 'mail',
    action: 'notify',
    lifecycle: 'standing',
    status,
    match_count: 0
  };
}

function createClient(callImpl) {
  let generation = 1;
  const listeners = new Set();
  const makeRepo = () => ({ call: callImpl });
  let currentRepo = makeRepo();
  const client = {
    connected: true,
    demo: false,
    language: 'en-US',
    profile: { id: 'hub-A', manager: 'work' },
    rosterDefaultId: 'work',
    connectionGeneration: () => generation,
    observeEvents(cb) {
      listeners.add(cb);
      return () => { listeners.delete(cb); };
    },
    emit(type, payload = {}) {
      const text = typeof payload === 'string' ? payload : JSON.stringify(payload);
      for (const cb of listeners) cb(text, type);
    },
    repo: () => currentRepo,
    sameHubReconnect() {
      generation++;
      currentRepo = makeRepo();
    },
    switchHub(nextHub, nextDemo = false) {
      generation++;
      client.profile = { id: nextHub, manager: 'work' };
      client.demo = nextDemo;
      currentRepo = makeRepo();
    }
  };
  return client;
}

test('same-Hub reconnect clears pre-reconnect busy/pending state and fences pre-reconnect mutation failures', async () => {
  toasts.length = 0;
  const pauseGate = deferred();
  const deleteGate = deferred();
  let phase = 'before';
  const calls = [];

  const client = createClient((path, method, body, op, admit) => {
    calls.push({ path, method, admit });
    if (method === 'GET') {
      if (phase === 'before') {
        return Promise.resolve({
          watches: [makeWatch('w1', 'Watch 1', 'active'), makeWatch('w2', 'Watch 2', 'active')],
          counts: { active: 2, paused: 0, completed: 0, total: 2 }
        });
      }
      // After reconnect, server says w1 is paused and w2 is already deleted.
      return Promise.resolve({
        watches: [makeWatch('w1', 'Watch 1', 'paused')],
        counts: { active: 0, paused: 1, completed: 0, total: 1 }
      });
    }
    if (path.endsWith('/pause')) return pauseGate.promise;
    if (method === 'DELETE') return deleteGate.promise;
    return Promise.resolve({});
  });

  const vm = new AssistantWatchesModel();
  await vm.load(client);
  assert.equal(typeof calls[0].admit, 'function', 'load GET must supply an admit predicate');

  const pPause = vm.setWatching(vm.watches[0], false);
  const pDel = vm.deleteWatch(vm.watches[1]);
  assert.equal(vm.isBusy('w1'), true);
  assert.equal(typeof calls[1].admit, 'function', 'setWatching POST must supply an admit predicate');
  assert.equal(typeof calls[2].admit, 'function', 'deleteWatch DELETE must supply an admit predicate');

  // Same-Hub reconnect bumps connectionGeneration and swaps repo.
  phase = 'after';
  client.sameHubReconnect();
  assert.equal(calls[1].admit(), false, 'pre-reconnect setWatching admit must return false after reconnect');
  assert.equal(calls[2].admit(), false, 'pre-reconnect deleteWatch admit must return false after reconnect');

  await vm.load(client, undefined, true);
  assert.equal(vm.isBusy('w1'), false, 'same-Hub reconnect must clear pre-reconnect busyIds');
  assert.deepEqual(vm.watches.map((w) => [w.id, w.status]), [['w1', 'paused']]);

  // Pre-reconnect pause and delete reject because old connection closed -> must NOT revert w1 or resurrect w2!
  toasts.length = 0;
  pauseGate.reject(new Error('connection_closed'));
  deleteGate.reject(new Error('connection_closed'));
  assert.equal(await pPause, false);
  assert.equal(await pDel, false);

  assert.deepEqual(
    vm.watches.map((w) => [w.id, w.status]),
    [['w1', 'paused']],
    'pre-reconnect failed mutations must not revert post-reconnect watch status or resurrect deleted watch'
  );
  assert.equal(toasts.length, 0, 'pre-reconnect closed-socket failures must not show stale error toasts');
  vm.dispose();
});

test('hello event emitted just before client.connected flips true still triggers reconnect refresh', async () => {
  let getCount = 0;
  const client = createClient(async (_path, method) => {
    if (method === 'GET') {
      getCount++;
      return {
        watches: [makeWatch('w1', `Rev ${getCount}`, 'active')],
        counts: { active: 1, paused: 0, completed: 0, total: 1 }
      };
    }
    return {};
  });

  const vm = new AssistantWatchesModel();
  await vm.load(client);
  assert.equal(getCount, 1);

  // Mirror ClientModel: emit('hello') fires while connected is still false, then connected flips true on same turn.
  client.connected = false;
  client.sameHubReconnect();
  client.emit('hello', { hub_id: 'hub-A' });
  client.connected = true;

  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(getCount, 2, 'deferred hello refresh must run once connected flips true');
  assert.equal(vm.watches[0].title, 'Rev 2');
  vm.dispose();
});

test('deleteWatch rejects while setWatching is in flight for the same watch and after Hub switch before reload', async () => {
  const pauseGate = deferred();
  const calls = [];
  const client = createClient((path, method) => {
    calls.push({ path, method });
    if (method === 'GET') {
      return Promise.resolve({
        watches: [makeWatch('w1', 'Watch 1', 'active')],
        counts: { active: 1, paused: 0, completed: 0, total: 1 }
      });
    }
    if (path.endsWith('/pause')) return pauseGate.promise;
    return Promise.resolve({});
  });

  const vm = new AssistantWatchesModel();
  await vm.load(client);

  const pPause = vm.setWatching(vm.watches[0], false);
  const delDuringPause = await vm.deleteWatch(vm.watches[0]);
  assert.equal(delDuringPause, false, 'deleteWatch must not overlap an in-flight setWatching on the same watch');
  assert.equal(calls.filter((c) => c.method === 'DELETE').length, 0);

  pauseGate.resolve({ watch: makeWatch('w1', 'Watch 1', 'paused') });
  assert.equal(await pPause, true);

  // Hub switches before the sheet triggers a reload -> clicking toggle/delete on lingering Hub A row must be refused.
  client.switchHub('hub-B');
  const staleToggle = await vm.setWatching(vm.watches[0], true);
  const staleDelete = await vm.deleteWatch(vm.watches[0]);
  assert.equal(staleToggle, false, 'setWatching must reject after Hub switched even before next load()');
  assert.equal(staleDelete, false, 'deleteWatch must reject after Hub switched even before next load()');
  vm.dispose();
});

test('seeded interleaving: 50 seeds of loads, toggles, deletes, same-Hub reconnects, and Hub switches never leak flags or corrupt state', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const client = createClient((path, method, body, op, admit) => {
      const d = deferred();
      pending.push({ path, method, admit, hub: client.profile.id, deferred: d });
      return d.promise;
    });

    const vm = new AssistantWatchesModel();
    const initLoad = vm.load(client);
    pending.shift().deferred.resolve({
      watches: [makeWatch('w1', 'W1', 'active'), makeWatch('w2', 'W2', 'paused')],
      counts: { active: 1, paused: 1, completed: 0, total: 2 }
    });
    await initLoad;

    const ops = [];
    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.22 && vm.watches && vm.watches.length > 0) {
        const w = vm.watches[Math.floor(rng() * vm.watches.length)];
        ops.push(vm.setWatching(w, w.status !== 'active'));
      } else if (r < 0.38 && vm.watches && vm.watches.length > 0) {
        const w = vm.watches[Math.floor(rng() * vm.watches.length)];
        ops.push(vm.deleteWatch(w));
      } else if (r < 0.55) {
        ops.push(vm.load(client, undefined, rng() < 0.5));
      } else if (r < 0.65) {
        client.sameHubReconnect();
        ops.push(vm.load(client, undefined, true));
      } else if (r < 0.73) {
        client.switchHub(rng() < 0.5 ? 'hub-A' : 'hub-B', rng() < 0.2);
        ops.push(vm.load(client));
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (item.method === 'GET') {
          if (rng() < 0.8) {
            item.deferred.resolve({
              watches: [makeWatch('w1', `${item.hub}-W1`, 'active'), makeWatch('w2', `${item.hub}-W2`, 'paused')],
              counts: { active: 1, paused: 1, completed: 0, total: 2 }
            });
          } else {
            item.deferred.reject(new Error('net'));
          }
        } else if (rng() < 0.5) {
          item.deferred.resolve({ watch: makeWatch('w1', `${item.hub}-W1`, 'paused') });
        } else {
          item.deferred.reject(new Error('fail'));
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    while (pending.length > 0) {
      const item = pending.shift();
      if (item.method === 'GET') {
        item.deferred.resolve({ watches: [makeWatch('w1', `${item.hub}-W1`, 'active')], counts: { active: 1, paused: 0, completed: 0, total: 1 } });
      } else {
        item.deferred.reject(new Error('drain'));
      }
      await new Promise((r) => setImmediate(r));
    }
    await Promise.all(ops);

    assert.deepEqual(vm.busyIds, [], `seed=${seed}: busyIds leaked`);
    assert.equal(vm.loading, false, `seed=${seed}: loading leaked`);
    assert.equal(vm.refreshing, false, `seed=${seed}: refreshing leaked`);
    vm.dispose();
  }
});
