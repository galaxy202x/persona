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

registerHooks({
  resolve(spec, ctx, next) {
    if (ctx.parentURL?.includes('/entry/src/main/ets/')) {
      if (spec === './ClientModel') return { url: 'virtual:sv2-client-model', shortCircuit: true };
      if (spec.startsWith('.')) return resolveArkTSImport(spec, ctx.parentURL);
    }
    return next(spec, ctx);
  },
  load(url, ctx, next) {
    if (url === 'virtual:sv2-client-model') {
      return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    }
    if ((url.endsWith('.ets') || url.endsWith('.ts')) && url.includes('/entry/src/main/ets/')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\b|@Trace\b/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, ctx);
  }
});

const { SettingsV2StateStore } = await import('../entry/src/main/ets/models/SettingsV2State.ets');

function createModel(hubId, manager, callImpl) {
  let gen = 1;
  let scope = `${hubId}:${manager}`;
  const model = {
    connected: true,
    demo: false,
    profile: { id: hubId, manager },
    rosterDefaultId: manager,
    assistantSettingsRevision: 1,
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    repo: () => ({ call: callImpl }),
    reconnect() { gen++; },
    switchHub(nextHub, nextMgr = manager, nextDemo = false) {
      gen++;
      scope = nextHub ? `${nextHub}:${nextMgr}` : '';
      model.profile = { id: nextHub, manager: nextMgr };
      model.demo = nextDemo;
    }
  };
  return model;
}

test('sync() clears assistantRaw on Hub switch and when entering demo/unpaired state', async () => {
  const store = new SettingsV2StateStore();
  const model = createModel('hub-a', 'mgr-a', async (path) => {
    if (path === '/api/v1/hub/update') return { update_available: true, latest_version: '2.0.0' };
    return { manager: 'mgr-a', secret_hub_a_field: 'hub-a-only', default_model: 'model-a' };
  });

  store.sync(model, true);
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(store.assistantRaw['secret_hub_a_field'], 'hub-a-only');

  // Switch to Hub B while offline -> Hub A's assistantRaw must NOT leak!
  model.connected = false;
  model.switchHub('hub-b', 'mgr-b', false);
  store.sync(model);
  assert.deepEqual(store.assistantRaw, {}, 'Hub switch must clear previous Hub assistantRaw');

  // Re-populate on Hub A, then enter demo mode -> assistantRaw must clear!
  model.connected = true;
  model.switchHub('hub-a', 'mgr-a', false);
  store.sync(model, true);
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(store.assistantRaw['secret_hub_a_field'], 'hub-a-only');

  model.switchHub('demo', 'demo', true);
  store.sync(model);
  assert.deepEqual(store.assistantRaw, {}, 'entering demo mode must clear previous Hub assistantRaw');
});

test('ingestAssistantRecord() on a new Hub clears previous Hub hubUpdate and hubUpdateRaw', async () => {
  const store = new SettingsV2StateStore();
  const model = createModel('hub-a', 'mgr-a', async (path) => {
    if (path === '/api/v1/hub/update') return { available: true, latest_version: '9.9.9' };
    return { manager: 'mgr-a', default_model: 'model-a' };
  });

  store.sync(model, true);
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(store.hubUpdateRaw['latest_version'], '9.9.9');

  // Switch to Hub B and call ingestAssistantRecord() before sync() runs.
  model.switchHub('hub-b', 'mgr-b', false);
  store.ingestAssistantRecord(model, { manager: 'mgr-b', default_model: 'model-b' });
  assert.deepEqual(store.hubUpdateRaw, {}, 'ingestAssistantRecord on new Hub must clear previous Hub hubUpdateRaw');
  assert.deepEqual(store.hubUpdateFor(model), {}, 'Hub A update payload must not be attributed to Hub B');
});

test('A -> B -> A fetch sequence isolation, same-Hub reconnect non-blocking, and admit predicates', async () => {
  const store = new SettingsV2StateStore();
  const calls = [];
  const model = createModel('hub-a', 'mgr-a', (path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method, admit, hub: model.profile.id, gen: model.connectionGeneration(), deferred: d });
    return d.promise;
  });

  // Start Hub A fetch #1 (assistant + hub/update)
  store.sync(model, true);
  assert.equal(calls.length, 2);
  const a1Assistant = calls[0];
  const a1Hub = calls[1];
  assert.equal(typeof a1Assistant.admit, 'function', 'fetchAssistant GET must pass an admit predicate');
  assert.equal(typeof a1Hub.admit, 'function', 'fetchHubUpdate GET must pass an admit predicate');
  assert.equal(a1Assistant.admit(), true);
  assert.equal(a1Hub.admit(), true);

  // Switch A -> B -> A while a1 is still hung!
  model.switchHub('hub-b', 'mgr-b', false);
  store.sync(model, true);
  assert.equal(a1Assistant.admit(), false, 'a1 assistant admit must fail after switching to Hub B');
  assert.equal(a1Hub.admit(), false, 'a1 hubUpdate admit must fail after switching to Hub B');

  model.switchHub('hub-a', 'mgr-a', false);
  store.sync(model, true);
  assert.equal(calls.length, 6, 'returning to Hub A must start fresh fetches rather than coalescing onto stale A1');
  const a2Assistant = calls[4];
  const a2Hub = calls[5];

  // Trigger a pending forced sync on A2 while A2 is in flight.
  model.assistantSettingsRevision++;
  store.sync(model, true);

  // Stale A1 settles -> must NOT clear A2's in-flight tracking or consume A2's pendingAssistantSync!
  a1Assistant.deferred.reject(new Error('old_socket_closed'));
  a1Hub.deferred.reject(new Error('old_socket_closed'));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  // Should STILL have only 6 calls (A1 must NOT have triggered A2's pending rerun prematurely).
  assert.equal(calls.length, 6, 'stale A1 finally must not touch A2 in-flight state or consume A2 pending sync');

  // Now A2 finishes -> A2's pending rerun fires cleanly as call #7!
  a2Assistant.deferred.resolve({ manager: 'mgr-a', default_model: 'model-a2' });
  a2Hub.deferred.resolve({ available: false, current_version: '1.0.0' });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 7, 'A2 completion must trigger its queued pendingAssistantSync rerun');

  // Same-Hub reconnect while call #7 is hung -> must immediately allow post-reconnect fetch #8 without waiting for #7!
  model.reconnect();
  store.sync(model, true);
  assert.ok(calls.length >= 8, 'same-Hub reconnect must not block fresh fetch behind hung pre-reconnect fetch');

  for (const c of calls) {
    c.deferred.reject(new Error('cleanup'));
  }
  await new Promise((r) => setImmediate(r));
});

test('seeded interleaving: 50 seeds of sync, ingestAssistantRecord, reconnects, and Hub/demo switches never leak cross-Hub state', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const store = new SettingsV2StateStore();
    const pending = [];
    const model = createModel('hub-a', 'mgr-a', (path, method, body, op, admit) => {
      const d = deferred();
      pending.push({ path, admit, hub: model.profile.id, mgr: model.profile.manager, deferred: d });
      return d.promise;
    });

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.25) {
        if (rng() < 0.5) model.assistantSettingsRevision++;
        store.sync(model, rng() < 0.5);
      } else if (r < 0.40) {
        if (!model.demo && model.profile.id) {
          store.ingestAssistantRecord(model, { manager: model.profile.manager, hub_tag: model.profile.id });
        }
      } else if (r < 0.52) {
        model.reconnect();
      } else if (r < 0.64) {
        const next = rng() < 0.45 ? 'hub-a' : (rng() < 0.8 ? 'hub-b' : 'demo');
        const isDemo = next === 'demo';
        model.switchHub(next, isDemo ? 'demo' : `mgr-${next.slice(-1)}`, isDemo);
        store.sync(model);
      } else if (r < 0.72) {
        model.connected = !model.connected;
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (rng() < 0.7) {
          if (item.path === '/api/v1/hub/update') {
            item.deferred.resolve({ latest_version: `${item.hub}-v2` });
          } else {
            item.deferred.resolve({ manager: item.mgr, hub_tag: item.hub });
          }
        } else {
          item.deferred.reject(new Error('net'));
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    while (pending.length > 0) {
      pending.shift().deferred.reject(new Error('drain'));
      await new Promise((r) => setImmediate(r));
    }
    await new Promise((r) => setImmediate(r));

    if (model.demo) {
      assert.deepEqual(store.assistantRaw, {}, `seed=${seed}: assistantRaw leaked into demo`);
      assert.deepEqual(store.hubUpdateRaw, {}, `seed=${seed}: hubUpdateRaw leaked into demo`);
    } else {
      if (store.assistantRaw['hub_tag']) {
        assert.equal(store.assistantRaw['hub_tag'], model.profile.id, `seed=${seed}: cross-Hub assistantRaw leaked`);
      }
      if (store.hubUpdateRaw['latest_version']) {
        assert.ok(
          String(store.hubUpdateRaw['latest_version']).startsWith(model.profile.id),
          `seed=${seed}: cross-Hub hubUpdateRaw leaked`
        );
      }
    }
  }
});
