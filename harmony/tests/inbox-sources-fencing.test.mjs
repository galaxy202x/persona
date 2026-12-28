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
      if (spec === './ClientModel') return { url: 'virtual:is-client-model', shortCircuit: true };
      if (spec === './HubRepository') return { url: 'virtual:is-hub-repo', shortCircuit: true };
      if (spec.startsWith('.')) return resolveArkTSImport(spec, ctx.parentURL);
    }
    return next(spec, ctx);
  },
  load(url, ctx, next) {
    if (url === 'virtual:is-client-model') {
      return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    }
    if (url === 'virtual:is-hub-repo') {
      return { format: 'module', source: 'export const segment = encodeURIComponent;', shortCircuit: true };
    }
    if ((url.endsWith('.ets') || url.endsWith('.ts')) && url.includes('/entry/src/main/ets/')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\b|@Trace\b/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, ctx);
  }
});

const { InboxSourcesGraph } = await import('../entry/src/main/ets/models/InboxSources.ets');

function createModel(callImpl) {
  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const model = {
    connected: true,
    features: ['inbox_sources_graph'],
    profile: { id: 'hub-a', manager: 'mgr-1' },
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    repo: () => ({ call: callImpl }),
    reconnect() { gen++; },
    switchHub(nextHub, nextMgr = 'mgr-1') {
      gen++;
      scope = `${nextHub}:${nextMgr}`;
      model.profile = { id: nextHub, manager: nextMgr };
    }
  };
  return model;
}

test('load() clears loading=false across reconnect and offline-superseded early returns, and supplies admit', async () => {
  const calls = [];
  const model = createModel((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method, admit, deferred: d });
    return d.promise;
  });

  const graph = new InboxSourcesGraph();

  // Case 1: reconnect while load() is in flight -> finally must clear loading=false!
  const p1 = graph.load(model);
  assert.equal(graph.loading, true);
  assert.equal(calls.length, 1);
  assert.equal(typeof calls[0].admit, 'function', 'load() GET must pass an admit predicate');
  assert.equal(calls[0].admit(), true);

  model.reconnect();
  assert.equal(calls[0].admit(), false, 'admit must become false after reconnect');
  calls[0].deferred.reject(new Error('closed'));
  await p1;
  assert.equal(graph.loading, false, 'loading must not deadlock true after reconnect');

  // Case 2: load() is in flight, then goes offline and load() is called again -> early return must clear loading=false!
  const p2 = graph.load(model);
  assert.equal(graph.loading, true);
  assert.equal(calls.length, 2);

  model.connected = false;
  await graph.load(model);
  assert.equal(graph.loading, false, 'offline early return must clear loading=false');
  assert.equal(graph.error, 'extension_ui_offline');

  calls[1].deferred.resolve({ sources: [{ id: 'stale' }] });
  await p2;
  assert.equal(graph.loading, false);
  assert.equal(graph.sources().length, 0);
});

test('loadSourceOptions() uses independent monotonic fencing: concurrent options do not overwrite out-of-order and parallel load() does not cancel options', async () => {
  const calls = [];
  const model = createModel((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method, admit, deferred: d });
    return d.promise;
  });

  const graph = new InboxSourcesGraph();

  // Parallel loadSourceOptions() and load(): load() starting right after must NOT cancel loadSourceOptions().
  const pOpt1 = graph.loadSourceOptions(model);
  const pGraph = graph.load(model);
  assert.equal(calls.length, 2);
  assert.equal(typeof calls[0].admit, 'function', 'loadSourceOptions() GET must pass an admit predicate');

  calls[1].deferred.resolve({ sources: [{ id: 's1' }] });
  await pGraph;
  calls[0].deferred.resolve({
    source_options: [{ source: 'mail', source_label: 'work', name: 'Work Mail' }],
    stored_sources: { lark: false, mail: true }
  });
  const res1 = await pOpt1;
  assert.equal(res1.length, 1, 'parallel load() must not cancel concurrent loadSourceOptions()');
  assert.equal(graph.sourceOptions.length, 1);

  // Two overlapping loadSourceOptions() calls resolving out of order: older must NOT overwrite newer!
  const pSlow = graph.loadSourceOptions(model);
  const pFast = graph.loadSourceOptions(model);
  assert.equal(calls.length, 4);
  assert.equal(calls[2].admit(), false, 'superseded loadSourceOptions() admit must return false');

  calls[3].deferred.resolve({
    source_options: [{ source: 'lark', source_label: 'new', name: 'New Lark' }],
    stored_sources: { lark: true, mail: false }
  });
  await pFast;
  assert.deepEqual(graph.sourceOptions.map((e) => e.name), ['New Lark']);

  calls[2].deferred.resolve({
    source_options: [{ source: 'mail', source_label: 'old', name: 'Old Mail' }],
    stored_sources: { lark: false, mail: true }
  });
  await pSlow;
  assert.deepEqual(
    graph.sourceOptions.map((e) => e.name),
    ['New Lark'],
    'older loadSourceOptions() resolving late must not overwrite newer sourceOptions'
  );
  assert.equal(graph.storedSources.lark, true);
});

test('switching Hub without calling clear() clears previous Hub graph data and options', async () => {
  let failHubB = false;
  const model = createModel(async (path) => {
    if (model.profile.id === 'hub-b' && failHubB) throw new Error('offline');
    if (path.startsWith('/api/v1/inbox/sources')) {
      return { source_options: [{ source: 'mail', name: `${model.profile.id}-mail` }] };
    }
    return { sources: [{ id: `${model.profile.id}-src` }] };
  });

  const graph = new InboxSourcesGraph();
  await graph.load(model);
  await graph.loadSourceOptions(model);
  assert.equal(graph.sources()[0].id, 'hub-a-src');
  assert.equal(graph.sourceOptions[0].name, 'hub-a-mail');

  // Switch to Hub B whose load fails -> Hub A's data & sourceOptions must NOT remain visible!
  failHubB = true;
  model.switchHub('hub-b');
  await graph.load(model);
  assert.equal(graph.sources().length, 0, 'Hub A sources must be cleared on Hub switch');
  assert.equal(graph.sourceOptions.length, 0, 'Hub A sourceOptions must be cleared on Hub switch');
  assert.equal(graph.error, 'failed');
});

test('seeded interleaving: 50 seeds of load, loadSourceOptions, clear, reconnects, and Hub switches never deadlock loading or leak stale scope', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const model = createModel((path, method, body, op, admit) => {
      const d = deferred();
      pending.push({ path, admit, hub: model.profile.id, deferred: d });
      return d.promise;
    });
    const graph = new InboxSourcesGraph();
    const ops = [];

    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.28) {
        ops.push(graph.load(model));
      } else if (r < 0.52) {
        ops.push(graph.loadSourceOptions(model));
      } else if (r < 0.62) {
        model.reconnect();
      } else if (r < 0.72) {
        model.connected = !model.connected;
      } else if (r < 0.80) {
        model.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b');
      } else if (r < 0.86) {
        graph.clear();
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (rng() < 0.7) {
          if (item.path.startsWith('/api/v1/inbox/sources')) {
            item.deferred.resolve({ source_options: [{ source: 'mail', name: `${item.hub}-opt` }] });
          } else {
            item.deferred.resolve({ sources: [{ id: `${item.hub}-src` }] });
          }
        } else {
          item.deferred.reject(new Error('net'));
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    while (pending.length > 0) {
      const item = pending.shift();
      item.deferred.reject(new Error('drain'));
    }
    await Promise.all(ops);

    assert.equal(graph.loading, false, `seed=${seed}: InboxSourcesGraph.loading leaked true`);
    const curHub = model.profile.id;
    for (const s of graph.sources()) {
      assert.ok(String(s.id).startsWith(curHub), `seed=${seed}: cross-Hub source ${s.id} leaked under ${curHub}`);
    }
    for (const opt of graph.sourceOptions) {
      assert.ok(opt.name.startsWith(curHub), `seed=${seed}: cross-Hub option ${opt.name} leaked under ${curHub}`);
    }
  }
});
