import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../platform/HubTransport') return { url: 'arsd-stub:transport', shortCircuit: true };
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'arsd-stub:kit', shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'arsd-stub:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed') {
              super(code);
              this.status = status;
              this.code = code;
            }
          }
        `
      };
    }
    if (url === 'arsd-stub:kit') {
      return { format: 'module', shortCircuit: true, source: 'export const util = {};' };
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

const { ActiveRecordingsStore } = await import('../entry/src/main/ets/models/ActiveRecordingsStore.ets');
const { HttpFailure } = await import('arsd-stub:transport');

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function flush() {
  return new Promise((resolve) => setImmediate(resolve));
}

function recPayload(id, title = 'Meeting') {
  return {
    now: [{ id, title, state: 'recording', started_at: '2026-12-21T16:00:00Z' }]
  };
}

test('stopRecording resolving after disconnect or generation drop does not permanently wedge stoppingIds', async (t) => {
  const store = new ActiveRecordingsStore();
  t.after(() => store.dispose());

  let stopCalls = 0;
  const stopGate = deferred();
  let connected = true;
  let gen = 1;
  const model = {
    get connected() { return connected; },
    demo: false,
    profile: { id: 'hub-1' },
    scope: () => 'hub-1/mgr',
    connectionGeneration: () => gen,
    owns: (g, s) => connected && g === gen && s === 'hub-1/mgr',
    observeEvents: () => () => {},
    repo: () => ({
      call: async (path, method = 'GET') => {
        if (method === 'GET') return recPayload('rec-1', 'Standup');
        if (method === 'POST' && path.endsWith('/stop')) {
          stopCalls++;
          if (stopCalls === 1) return await stopGate.promise;
          return { state: 'ended' };
        }
        return {};
      }
    })
  };

  store.configure(model);
  await flush();
  assert.deepEqual(store.recordings.map((r) => r.id), ['rec-1']);

  // Tap Stop -> POST is in flight while rec-1 is in stoppingIds.
  const firstStop = store.stopRecording(model, 'rec-1');
  await flush();
  assert.equal(store.isStopping('rec-1'), true);

  // Connection drops (same generation), then stale POST resolves after owns() became false.
  connected = false;
  store.configure(model);
  stopGate.resolve({ state: 'stopping' });
  assert.equal(await firstStop, '');

  // Connection comes back on same generation while rec-1 is still active on Hub.
  connected = true;
  store.configure(model);
  await flush();
  assert.equal(store.isStopping('rec-1'), false, 'rec-1 must not remain wedged in stoppingIds after disconnected stop attempt');

  // User retries Stop -> must send a fresh POST /stop instead of returning cached 'stopping'.
  const retryResult = await store.stopRecording(model, 'rec-1');
  assert.equal(retryResult, 'ended');
  assert.equal(stopCalls, 2, 'retry stopRecording must dispatch a second POST /stop');
});

test('stopRecording catch after disconnect does not write stale lastError and generation bump clears stoppingIds', async (t) => {
  const store = new ActiveRecordingsStore();
  t.after(() => store.dispose());

  let connected = true;
  let gen = 1;
  const stopGate1 = deferred();
  const stopGate2 = deferred();
  let postCount = 0;
  const model = {
    get connected() { return connected; },
    demo: false,
    profile: { id: 'hub-1' },
    scope: () => 'hub-1/mgr',
    connectionGeneration: () => gen,
    owns: (g, s) => connected && g === gen && s === 'hub-1/mgr',
    observeEvents: () => () => {},
    repo: () => ({
      call: async (_path, method = 'GET') => {
        if (method === 'GET') return recPayload('rec-1');
        postCount++;
        return postCount === 1 ? await stopGate1.promise : await stopGate2.promise;
      }
    })
  };

  store.configure(model);
  await flush();

  // 1. Stale rejection after disconnect must clear stoppingIds without writing stale lastError.
  const stop1 = store.stopRecording(model, 'rec-1');
  await flush();
  connected = false;
  store.configure(model);
  stopGate1.reject(new HttpFailure(500, 'server_error'));
  await stop1;
  assert.equal(store.isStopping('rec-1'), false, 'stoppingIds must clear when disconnected');
  assert.equal(store.lastError, '', 'stale stop failure after disconnect must not populate lastError');

  // 2. Generation bump (before configure runs) while stopRecording resolves must still clear stoppingIds.
  connected = true;
  store.configure(model);
  await flush();
  const stop2 = store.stopRecording(model, 'rec-1');
  await flush();
  assert.equal(store.isStopping('rec-1'), true);
  gen = 2;
  stopGate2.resolve({ state: 'stopping' });
  assert.equal(await stop2, '');
  assert.equal(store.isStopping('rec-1'), false, 'stopRecording resolving after generation bump must clear stoppingIds');
});

test('stale hello event microtask does not re-enable polling on a replacement Hub scope', async (t) => {
  const store = new ActiveRecordingsStore();
  t.after(() => store.dispose());

  let hubId = 'hub-a';
  let scope = 'hub-a/mgr';
  let gen = 1;
  let emitEvent = () => {};
  let hubBCalls = 0;

  const model = {
    connected: true,
    demo: false,
    get profile() { return { id: hubId }; },
    scope: () => scope,
    connectionGeneration: () => gen,
    owns: (g, s) => g === gen && s === scope,
    observeEvents: (cb) => { emitEvent = cb; return () => {}; },
    repo: () => ({
      call: async () => {
        if (hubId === 'hub-b') {
          hubBCalls++;
          throw new HttpFailure(404, 'not_found');
        }
        return { now: [] };
      }
    })
  };

  store.configure(model);
  await flush();

  // Emit 'hello' on Hub A (schedules microtask), then synchronously switch singleton model to Hub B and latch 404.
  const emitHubA = emitEvent;
  emitHubA('{}', 'hello');
  hubId = 'hub-b';
  scope = 'hub-b/mgr';
  gen = 2;
  store.configure(model);
  await flush();
  await flush();
  // Hub B should only have been queried once (initial configure), NOT a second time from Hub A's stale hello microtask.
  assert.equal(hubBCalls, 1, 'stale Hub A hello microtask must not call resumeRecordingsSupport on Hub B');
});

test('50-seed deterministic interleaving: stoppingIds never deadlocks and timers clean up on dispose', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    let rng = seed * 2654435761 >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const store = new ActiveRecordingsStore();
    const pending = [];
    let hubId = 'hub-a';
    let scope = 'hub-a/mgr';
    let gen = 1;
    let connected = true;
    let emitEvent = () => {};

    const model = {
      get connected() { return connected; },
      demo: false,
      get profile() { return { id: hubId }; },
      scope: () => scope,
      connectionGeneration: () => gen,
      owns: (g, s) => connected && g === gen && s === scope,
      observeEvents: (cb) => { emitEvent = cb; return () => {}; },
      repo: () => ({
        call: (path, method = 'GET') => {
          const gate = deferred();
          pending.push({ path, method, hubId, gate });
          return gate.promise;
        }
      })
    };

    store.configure(model);

    for (let step = 0; step < 16; step++) {
      const op = nextInt(7);
      if (op === 0) {
        void store.refresh(model);
      } else if (op === 1) {
        void store.stopRecording(model, 'rec-1');
      } else if (op === 2) {
        connected = !connected;
        store.configure(model);
      } else if (op === 3) {
        gen++;
        hubId = hubId === 'hub-a' ? 'hub-b' : 'hub-a';
        scope = `${hubId}/mgr`;
        store.configure(model);
      } else if (op === 4) {
        emitEvent('{}', 'hello');
      } else if (op === 5 && pending.length > 0) {
        const idx = nextInt(pending.length);
        const item = pending.splice(idx, 1)[0];
        if (nextInt(4) === 0) {
          item.gate.reject(new HttpFailure(503, 'offline'));
        } else if (item.method === 'GET') {
          item.gate.resolve(recPayload('rec-1'));
        } else {
          item.gate.resolve(nextInt(2) === 0 ? { state: 'ended' } : {});
        }
        await flush();
      } else if (op === 6) {
        gen++;
      }
    }

    // Disconnect and drain everything: stoppingIds must be completely clear after drain when offline.
    connected = false;
    store.configure(model);
    while (pending.length > 0) {
      const idx = nextInt(pending.length);
      const item = pending.splice(idx, 1)[0];
      if (nextInt(3) === 0) item.gate.reject(new HttpFailure(503, 'offline'));
      else if (item.method === 'GET') item.gate.resolve(recPayload('rec-1'));
      else item.gate.resolve({ state: 'ended' });
      await flush();
    }
    await flush();

    assert.deepEqual(store.stoppingIds, [], `seed ${seed}: stoppingIds must be empty after offline drain`);
    store.dispose();
  }
});
