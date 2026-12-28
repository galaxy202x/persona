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
      if (spec === './ClientModel') return { url: 'virtual:es-client-model', shortCircuit: true };
      if (spec === './HubRepository') return { url: 'virtual:es-hub-repo', shortCircuit: true };
      if (spec.startsWith('.')) return resolveArkTSImport(spec, ctx.parentURL);
    }
    return next(spec, ctx);
  },
  load(url, ctx, next) {
    if (url === 'virtual:es-client-model') {
      return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    }
    if (url === 'virtual:es-hub-repo') {
      return { format: 'module', source: 'export const segment = encodeURIComponent;', shortCircuit: true };
    }
    if ((url.endsWith('.ets') || url.endsWith('.ts')) && url.includes('/entry/src/main/ets/')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\b|@Trace\b/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, ctx);
  }
});

const { EngineStretchesLoader } = await import('../entry/src/main/ets/models/EngineStretches.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

function makeSessionRow(id, history, machine = 'm1') {
  const row = ResourceRow.from({ id, session_id: id, machine_id: machine, engine_history: history }, 'session');
  row.id = id;
  row.session = id;
  row.machine = machine;
  return row;
}

function createClient(callImpl) {
  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const client = {
    connected: true,
    demo: false,
    scope: () => scope,
    connectionGeneration: () => gen,
    owns: (g, s) => g === gen && s === scope,
    repo: () => ({ call: callImpl }),
    reconnect() { gen++; },
    switchHub(nextHub) {
      gen++;
      scope = `${nextHub}:mgr-1`;
    }
  };
  return client;
}

test('sync() to a single-leg history clears loading=true from a superseded prior chat fetch', async () => {
  const gate = deferred();
  const client = createClient(() => gate.promise);
  const loader = new EngineStretchesLoader();

  // Chat A has a prior codex leg -> starts fetchInitialLegs (loading = true).
  const chatA = makeSessionRow('s-live-a', [
    { session_id: 's-prior-a', agent: 'codex', until: '2026-12-01T10:00:00Z' },
    { session_id: 's-live-a', agent: 'claude' }
  ]);
  loader.sync(client, chatA);
  assert.equal(loader.loading, true);

  // Switch to Chat B whose history has ONLY the live leg (targets.length === 0).
  const chatB = makeSessionRow('s-live-b', [
    { session_id: 's-live-b', agent: 'claude' }
  ]);
  loader.sync(client, chatB);
  assert.equal(loader.loading, false, 'sync() to single-leg history must clear stale loading=true');

  // Old Chat A fetch resolves late -> must stay loading=false and not publish stale items.
  gate.resolve({ items: [{ id: 'p1', seq: 1, role: 'user', text: 'stale' }], has_more: true });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(loader.loading, false);
  assert.equal(loader.hasMore, false);
});

test('stale fetchInitialLegs finally does not delete newer generation loadingSessions entry', async () => {
  const gates = [];
  const client = createClient((path, method, body, op, admit) => {
    const d = deferred();
    gates.push({ path, admit, deferred: d });
    return d.promise;
  });

  const loader = new EngineStretchesLoader();
  const row = makeSessionRow('s-live', [
    { session_id: 's-shared-prior', agent: 'codex', until: '2026-12-01T10:00:00Z' },
    { session_id: 's-live', agent: 'claude' }
  ]);

  // Generation 1 starts loading s-shared-prior (codex)
  loader.sync(client, row);
  assert.equal(gates.length, 1);
  assert.equal(typeof gates[0].admit, 'function', 'fetchInitialLegs GET must pass an admit predicate');
  assert.equal(gates[0].admit(), true);

  // Reconnect bumps generation -> sync() starts Generation 2 loading the same s-shared-prior (codex) alongside a second leg (gemini)
  client.reconnect();
  assert.equal(gates[0].admit(), false, 'gen-1 admit must become false after reconnect');
  const row2 = makeSessionRow('s-live', [
    { session_id: 's-older-gemini', agent: 'gemini', until: '2026-12-01T09:00:00Z' },
    { session_id: 's-shared-prior', agent: 'codex', until: '2026-12-01T10:00:00Z' },
    { session_id: 's-live', agent: 'claude' }
  ]);
  loader.sync(client, row2);
  assert.equal(gates.length, 2);
  assert.equal(loader.nextLegAgentLabel, 'Codex');

  // Generation 1 settles while Generation 2 is still loading s-shared-prior -> must NOT remove s-shared-prior from loadingSessions!
  gates[0].deferred.reject(new Error('closed'));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  // Verify loadingSessions still tracks s-shared-prior by completing gen-2 cleanly without errors.
  assert.equal(loader.loading, true);
  // Inspect private loadingSessions via projection/summary or direct check:
  // If gen-1 deleted s-shared-prior from loadingSessions, nextLegAgentLabel loses loadingLabel.
  // Check by setting errorAgent or verifying directly on loader's internal Set via symbol-free check:
  const loadingSize = loader['loadingSessions'].size;
  assert.equal(loadingSize, 1, 'stale gen-1 finally must not delete gen-2 active loadingSessions entry');

  gates[1].deferred.resolve({ items: [], has_more: false });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(gates.length, 3);
  gates[2].deferred.resolve({ items: [], has_more: false });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(loader.loading, false);
  loader.dispose();
});

test('loadOlder rejects mismatched target row or stale generation/scope and passes admit predicate', async () => {
  const calls = [];
  const client = createClient((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, admit, deferred: d });
    return d.promise;
  });

  const loader = new EngineStretchesLoader();
  const chatA = makeSessionRow('s-live-a', [
    { session_id: 's-prior-a', agent: 'codex', until: '2026-12-01T10:00:00Z' },
    { session_id: 's-live-a', agent: 'claude' }
  ]);
  loader.sync(client, chatA);
  calls[0].deferred.resolve({ items: [{ id: 'p2', seq: 2, role: 'user', text: 'later' }], has_more: true });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(loader.hasMore, true);

  // Calling loadOlder with a DIFFERENT session row must be rejected without issuing a GET!
  const wrongRow = makeSessionRow('s-other', []);
  const wrongPromise = loader.loadOlder(client, wrongRow);
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 1, 'loadOlder with mismatched row must not dispatch GET');
  assert.equal(await wrongPromise, false);

  // Calling loadOlder on matching row issues GET with admit; reconnecting mid-flight fences response and releases loading.
  const olderPromise = loader.loadOlder(client, chatA);
  assert.equal(calls.length, 2);
  assert.equal(typeof calls[1].admit, 'function', 'loadOlder GET must supply an admit predicate');
  assert.equal(calls[1].admit(), true);

  client.reconnect();
  assert.equal(calls[1].admit(), false, 'loadOlder admit must return false after reconnect');
  calls[1].deferred.resolve({ items: [{ id: 'p1', seq: 1, role: 'user', text: 'stale older' }], has_more: false });
  assert.equal(await olderPromise, false);
  assert.equal(loader.loading, false, 'loadOlder must clear loading=false in finally even after reconnect');
  assert.equal(loader.hasMore, true, 'stale loadOlder after reconnect must not overwrite hasMore');
  loader.dispose();
});

test('seeded interleaving: 50 seeds of sync, loadOlder, reconnects, Hub switches, and dispose never wedge loading or loadingSessions', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const client = createClient((path, method, body, op, admit) => {
      const d = deferred();
      pending.push({ path, admit, deferred: d });
      return d.promise;
    });
    const loader = new EngineStretchesLoader();
    const rows = [
      makeSessionRow('s-1', [
        { session_id: 'p-1a', agent: 'codex', until: '2026-12-01T09:00:00Z' },
        { session_id: 'p-1b', agent: 'gemini', until: '2026-12-01T10:00:00Z' },
        { session_id: 's-1', agent: 'claude' }
      ]),
      makeSessionRow('s-2', [{ session_id: 's-2', agent: 'claude' }]),
      makeSessionRow('s-3', [])
    ];

    const ops = [];
    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.30) {
        loader.sync(client, rows[Math.floor(rng() * rows.length)]);
      } else if (r < 0.48) {
        ops.push(loader.loadOlder(client, rows[Math.floor(rng() * rows.length)]));
      } else if (r < 0.58) {
        client.reconnect();
      } else if (r < 0.66) {
        client.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b');
      } else if (r < 0.72) {
        loader.dispose();
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (rng() < 0.6) {
          item.deferred.resolve({ items: [{ id: `m-${step}`, seq: step + 1, role: 'user', text: 'ok' }], has_more: rng() < 0.5 });
        } else {
          item.deferred.reject(new Error('net'));
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    for (let guard = 0; guard < 40 && pending.length > 0; guard++) {
      while (pending.length > 0) {
        const item = pending.shift();
        item.deferred.reject(new Error('drain'));
      }
      await new Promise((r) => setImmediate(r));
      await new Promise((r) => setImmediate(r));
    }
    await Promise.all(ops);

    assert.equal(loader.loading, false, `seed=${seed}: EngineStretchesLoader.loading leaked true`);
    assert.equal(loader['loadingSessions'].size, 0, `seed=${seed}: loadingSessions leaked entries`);
    loader.dispose();
  }
});
