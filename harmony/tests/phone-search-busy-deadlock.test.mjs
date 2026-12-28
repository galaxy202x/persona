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
    if (ctx.parentURL?.includes('/entry/src/main/ets/') && spec.startsWith('.')) {
      return resolveArkTSImport(spec, ctx.parentURL);
    }
    return next(spec, ctx);
  },
  load(url, ctx, next) {
    if ((url.endsWith('.ets') || url.endsWith('.ts')) && url.includes('/entry/src/main/ets/')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\b|@Trace\b/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, ctx);
  }
});

const { PhoneSearchIndex } = await import('../entry/src/main/ets/models/PhoneChatSearch.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { ASSISTANT_SEARCH_FEATURE, RUNTIME_SEARCH_FEATURE, ARCHIVE_SEARCH_FEATURE } =
  await import('../entry/src/main/ets/core/AssistantSearch.ts');

function createModel(callImpl) {
  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const model = {
    connected: true,
    features: [ASSISTANT_SEARCH_FEATURE, RUNTIME_SEARCH_FEATURE, ARCHIVE_SEARCH_FEATURE],
    profile: { id: 'hub-a', manager: 'mgr-1' },
    conversations: [],
    directorySessions: [],
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    mergeArchivedSearchRow(item) {
      const row = ResourceRow.from({ id: item.session_id, title: item.title || item.session_id, archived: item.archived }, 'session');
      row.id = item.session_id;
      row.session = item.session_id;
      row.machine = item.machine_id;
      return row;
    },
    repo: () => ({ call: callImpl }),
    reconnect() { gen++; },
    switchHub(nextHub) {
      gen++;
      scope = `${nextHub}:mgr-1`;
      model.profile = { id: nextHub, manager: 'mgr-1' };
    }
  };
  return model;
}

test('reconnect or disconnect during 200ms debounce timer clears busy without dispatching (chat and agents)', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const calls = [];
  const model = createModel((path, method, body, op, admit) => {
    calls.push({ path, method, admit });
    return Promise.resolve({ results: [], hits: [], has_more: false });
  });

  // 1. Assistant search: reconnect during 200ms debounce
  const idx = new PhoneSearchIndex();
  idx.schedule(model, 'deploy', false);
  assert.equal(idx.busy, true);
  model.reconnect();
  t.mock.timers.tick(250);
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 0, 'stale debounced assistant search must not dispatch after reconnect');
  assert.equal(idx.busy, false, 'busy must clear when debounced assistant lookup aborts after reconnect');

  // 2. Agents search: disconnect during 200ms debounce
  idx.schedule(model, 'deploy', true);
  assert.equal(idx.busy, true);
  model.connected = false;
  t.mock.timers.tick(250);
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 0, 'stale debounced agent search must not dispatch while disconnected');
  assert.equal(idx.busy, false, 'busy must clear when debounced agent lookup aborts while disconnected');
  idx.close();
});

test('reconnect or Hub switch while lookup/lookupAgents HTTP is in flight clears busy and fails admit', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const calls = [];
  const model = createModel((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method, admit, deferred: d });
    return d.promise;
  });

  const idx = new PhoneSearchIndex();

  // Assistant lookup in flight -> reconnect -> resolves late
  idx.schedule(model, 'roadmap', false);
  t.mock.timers.tick(250);
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 1);
  assert.equal(typeof calls[0].admit, 'function', 'assistant search GET must supply an admit predicate');
  assert.equal(calls[0].admit(), true);

  model.reconnect();
  assert.equal(calls[0].admit(), false, 'admit must return false after reconnect');
  calls[0].deferred.resolve({
    results: [{ session_id: 's1', machine_id: 'm1', hits: [{ snippet: 'stale' }] }]
  });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(idx.busy, false, 'assistant lookup must clear busy in finally even after reconnect');
  assert.equal(idx.matches.length, 0, 'stale assistant lookup results must not publish after reconnect');

  // Agent lookup in flight -> Hub switch -> rejects late
  idx.schedule(model, 'roadmap', true);
  t.mock.timers.tick(250);
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 2);
  assert.equal(typeof calls[1].admit, 'function', 'agent search GET must supply an admit predicate');
  assert.equal(calls[1].admit(), true);

  model.switchHub('hub-b');
  assert.equal(calls[1].admit(), false, 'admit must return false after Hub switch');
  calls[1].deferred.reject(new Error('network_error'));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(idx.busy, false, 'agent lookup must clear busy in finally even after Hub switch');
  assert.equal(idx.failed, false, 'stale Hub error must not mark failed=true');
  idx.close();
});

test('seeded interleaving: 50 seeds of scheduled chat/agent searches, reconnects, disconnects, and closes never wedge busy', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const model = createModel((path, method, body, op, admit) => {
      const d = deferred();
      pending.push({ path, admit, agents: path.includes('/sessions'), deferred: d });
      return d.promise;
    });
    const idx = new PhoneSearchIndex();

    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.30) {
        idx.schedule(model, `q${step}`, rng() < 0.5);
      } else if (r < 0.50) {
        t.mock.timers.tick(220);
      } else if (r < 0.62) {
        model.reconnect();
      } else if (r < 0.72) {
        model.connected = !model.connected;
      } else if (r < 0.80) {
        model.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b');
      } else if (r < 0.86) {
        idx.close();
      } else if (pending.length > 0) {
        const i = Math.floor(rng() * pending.length);
        const item = pending.splice(i, 1)[0];
        if (rng() < 0.6) {
          if (item.agents) {
            item.deferred.resolve({ hits: [], has_more: false });
          } else {
            item.deferred.resolve({ results: [], partial: false });
          }
        } else {
          item.deferred.reject(new Error('timeout'));
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    // Flush any remaining debounce timer and pending promises.
    t.mock.timers.tick(300);
    await new Promise((r) => setImmediate(r));
    while (pending.length > 0) {
      const item = pending.shift();
      item.deferred.resolve(item.agents ? { hits: [], has_more: false } : { results: [], partial: false });
      await new Promise((r) => setImmediate(r));
    }
    await new Promise((r) => setImmediate(r));
    assert.equal(idx.busy, false, `seed=${seed}: PhoneSearchIndex.busy remained stuck true`);
    idx.close();
  }
});
