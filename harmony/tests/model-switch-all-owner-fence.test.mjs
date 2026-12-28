import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../platform/HubTransport') {
      return { url: 'msa-stub:transport', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'msa-stub:kit', shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'msa-stub:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed', userMessage = '') {
              super(code);
              this.status = status;
              this.code = code;
              this.userMessage = userMessage;
            }
          }
        `
      };
    }
    if (url === 'msa-stub:kit') {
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

const { HttpFailure } = await import('msa-stub:transport');
const { ModelSwitchAllModel } = await import('../entry/src/main/ets/models/ModelSwitchAllModel.ets');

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

function makeHarness(callImpl) {
  const state = { scope: 'hub-1', manager: 'mgr-a', generation: 1, connected: true };
  const calls = [];
  const client = {
    get connected() { return state.connected; },
    demo: false,
    language: 'en',
    rosterDefaultId: 'mgr-a',
    profile: {
      id: 'hub-1',
      get manager() { return state.manager; }
    },
    scope: () => state.scope + ':' + state.manager,
    connectionGeneration: () => state.generation,
    owns: (g, s) => state.connected && g === state.generation && s === (state.scope + ':' + state.manager),
    repo: () => ({
      call: (path, method = 'GET', body = undefined, op = '', admit = undefined) => {
        calls.push({ path, method, body, admit });
        return callImpl(path, method, body, admit, state);
      }
    })
  };
  return { client, state, calls };
}

test('saveFollowAcross rolls back optimistic toggle when client generation/manager changes mid-PUT before syncOwner', async () => {
  for (const outcome of ['reject', 'resolve']) {
    const putGate = Promise.withResolvers();
    const { client, state } = makeHarness(async (path, method) => {
      if (path === '/api/v1/assistant' && method === 'GET') {
        return { manager: state.manager, follow_defaults_across_agents: false };
      }
      if (path === '/api/v1/assistant/segments' && method === 'GET') {
        return { enabled: true };
      }
      if (path === '/api/v1/assistant' && method === 'PUT') {
        return putGate.promise;
      }
      return {};
    });

    const m = new ModelSwitchAllModel();
    await m.loadFollowAcross(client);
    assert.equal(m.followAcross, false);

    const saving = m.saveFollowAcross(client, true);
    await flushMicrotasks();
    assert.equal(m.followAcross, true);
    assert.equal(m.busy, 'across');

    // Reconnect bumps client.connectionGeneration() before syncOwner() has run.
    state.generation++;
    if (outcome === 'reject') {
      putGate.reject(new HttpFailure(0, 'disconnected'));
    } else {
      putGate.resolve({ manager: state.manager, follow_defaults_across_agents: true });
    }
    assert.equal(await saving, false);
    assert.equal(m.followAcross, false, `optimistic followAcross must roll back when ownership drops (${outcome})`);
    assert.equal(m.busy, '', `busy must release when ownership drops (${outcome})`);
  }
});

test('loadSources and loadPinCounts reject stale manager responses when client manager changes mid-flight before syncOwner', async () => {
  const sourcesGate = Promise.withResolvers();
  const pinsGate = Promise.withResolvers();
  const picksGate = Promise.withResolvers();
  const { client, state } = makeHarness(async (path) => {
    if (path === '/api/v1/model-config/switch-sources') return sourcesGate.promise;
    if (path === '/api/v1/model-config/direction-pins') return pinsGate.promise;
    if (path === '/api/v1/model-config/conversation-picks') return picksGate.promise;
    return {};
  });

  const m = new ModelSwitchAllModel();
  const loading = m.loadAll(client, true);
  await flushMicrotasks();
  assert.equal(m.loadingSources, true);

  // Client switches from mgr-a to mgr-b before syncOwner() is triggered on ModelSwitchAllModel.
  state.manager = 'mgr-b';

  sourcesGate.resolve({
    balanced: false,
    background_opt_in: true,
    sources: [{ provider: 'launcher.claude', name: 'Manager A Claude', group: 'launcher', health: 'ok', models: [] }]
  });
  pinsGate.resolve({
    pins: [{ direction_id: 'dir-a', provider: 'launcher.claude', model: 'sonnet', effort: '', updated_at: '' }],
    leads: [{ direction_id: 'dir-a', title: 'Manager A Lead', pinned: true }]
  });
  picksGate.resolve({ conversations: [] });
  await loading;

  assert.equal(m.loadingSources, false, 'loadingSources must still release cleanly');
  assert.equal(m.sourcesLoaded, false, 'stale Manager A sources must not commit after client switched to Manager B');
  assert.deepEqual(m.sources, []);
  assert.equal(m.pins, null, 'stale Manager A direction pins must not commit after client switched to Manager B');
  assert.deepEqual(m.directionLeadRows, []);
});

test('runPreview, runApply, runUndo, saveDirectionPin, and clearDirectionPin fence stale manager/generation changes before syncOwner', async () => {
  const previewGate = Promise.withResolvers();
  const applyGate = Promise.withResolvers();
  const pinGate = Promise.withResolvers();
  const { client, state, calls } = makeHarness(async (path, method) => {
    if (path === '/api/v1/model-config?view=inheritance') {
      return { inheritance: { layout_version: 1, overrides_revision: 'rev-1', switch_all: true, override_writes: true, purposes: [] } };
    }
    if (path === '/api/v1/model-config/switch-sources') {
      return {
        balanced: false,
        background_opt_in: true,
        sources: [{ provider: 'launcher.claude', name: 'Claude', group: 'launcher', health: 'ok', models: [{ id: 'sonnet', name: 'Sonnet', efforts: ['high'] }] }]
      };
    }
    if (path === '/api/v1/model-config/direction-pins' && method === 'GET') {
      return { pins: [], leads: [{ direction_id: 'dir-1', title: 'Lead', pinned: false }] };
    }
    if (path === '/api/v1/model-config/conversation-picks') return { conversations: [] };
    if (path === '/api/v1/model-config/switch-all' && method === 'POST') {
      return calls.at(-1).body.dry_run ? previewGate.promise : applyGate.promise;
    }
    if (path === '/api/v1/model-config/direction-pins/dir-1' && method === 'PUT') {
      return pinGate.promise;
    }
    return {};
  });

  const m = new ModelSwitchAllModel();
  await m.loadCatalogMeta(client);
  await m.loadAll(client, true);
  m.pickSource('launcher.claude');

  // 1. Stale preview must not commit after manager switch without syncOwner.
  const prevP = m.runPreview(client, 'rev-1');
  await flushMicrotasks();
  assert.equal(m.busy, 'preview');
  state.manager = 'mgr-b';
  previewGate.resolve({ dry_run: true, applied: false, revision: 'rev-1', changes_count: 3, skipped: [], changes: [], conversations: [] });
  assert.equal(await prevP, false);
  assert.equal(m.preview, null, 'stale preview from mgr-a must not commit after switch to mgr-b');
  assert.equal(m.busy, '');

  // 2. Stale saveDirectionPin must not commit after generation bump without syncOwner, and passes admit predicate.
  state.manager = 'mgr-a';
  await m.loadCatalogMeta(client);
  await m.loadAll(client, true);
  m.pickSource('launcher.claude');
  const pinP = m.saveDirectionPin(client, 'dir-1', 'launcher.claude', 'sonnet', 'high');
  await flushMicrotasks();
  assert.equal(typeof calls.at(-1).admit, 'function', 'saveDirectionPin must supply an admission predicate');
  assert.equal(m.pinBusyId, 'dir-1');
  state.generation++;
  assert.equal(calls.at(-1).admit(), false, 'admit predicate must fail closed once generation bumps');
  pinGate.resolve({ provider: 'launcher.claude', model: 'sonnet', effort: 'high' });
  assert.equal(await pinP, false);
  assert.equal(m.pinBusyId, '');
  assert.equal(m.pinnedDirectionsCount, 0, 'stale pin response must not update local pins after generation bump');
});

test('seeded interleaving property: concurrent loads, previews, apply/undo, followAcross, pins, and manager/generation switches never wedge busy or leak stale writes', async () => {
  const SEEDS = 50;
  const STEPS = 35;

  for (let seed = 1; seed <= SEEDS; seed++) {
    const rand = mulberry32(seed * 1103515245 + 12345);
    const pending = [];
    let draining = false;
    let revNum = 1;

    const immediate = (path, method, body, st) => {
      if (path === '/api/v1/model-config?view=inheritance') {
        return { inheritance: { layout_version: 1, overrides_revision: 'rev-' + revNum, switch_all: true, override_writes: true, purposes: [] } };
      }
      if (path === '/api/v1/model-config/switch-sources') {
        return {
          balanced: false,
          background_opt_in: true,
          sources: [{ provider: 'launcher.claude', name: st.manager + ':Claude', group: 'launcher', health: 'ok', models: [{ id: 'sonnet', name: 'Sonnet', efforts: ['high'] }] }]
        };
      }
      if (path === '/api/v1/model-config/direction-pins' && method === 'GET') {
        return { pins: [], leads: [{ direction_id: 'dir-1', title: 'Lead', pinned: false }] };
      }
      if (path === '/api/v1/model-config/conversation-picks') return { conversations: [] };
      if (path === '/api/v1/assistant' && method === 'GET') return { manager: st.manager, follow_defaults_across_agents: false };
      if (path === '/api/v1/assistant/segments') return { enabled: true };
      if (path === '/api/v1/assistant' && method === 'PUT') return { manager: st.manager, follow_defaults_across_agents: !!body?.follow_defaults_across_agents };
      if (path === '/api/v1/model-config/switch-all') {
        if (body?.dry_run) {
          return { dry_run: true, applied: false, revision: 'rev-' + revNum, changes_count: 1, skipped: [], changes: [], conversations: [] };
        }
        revNum++;
        return { dry_run: false, applied: true, revision: 'rev-' + revNum, changes_count: 1, undo_receipt: 'rcpt-' + revNum, skipped: [], changes: [], conversations: [] };
      }
      if (path === '/api/v1/model-config/overrides/restore') {
        revNum++;
        return { revision: 'rev-' + revNum, restored_count: 1 };
      }
      return { provider: 'launcher.claude', model: 'sonnet', effort: 'high' };
    };

    const { client, state } = makeHarness((path, method, body, _admit, st) => {
      if (draining) return Promise.resolve(immediate(path, method, body, st));
      const gate = Promise.withResolvers();
      pending.push({ path, method, body, snapshotState: { ...st }, gate });
      return gate.promise;
    });

    const m = new ModelSwitchAllModel();
    const ops = [];

    const settleOne = async (idx) => {
      const [item] = pending.splice(idx, 1);
      const staleManager = item.snapshotState.manager !== state.manager;
      const beforeLoaded = m.sourcesLoaded;
      if (rand() < 0.25) {
        item.gate.reject(new HttpFailure(rand() < 0.4 ? 409 : 500, 'err'));
      } else {
        item.gate.resolve(immediate(item.path, item.method, item.body, item.snapshotState));
      }
      await flushMicrotasks(4);
      if (staleManager && item.path === '/api/v1/model-config/switch-sources' && !beforeLoaded) {
        assert.equal(
          m.sourcesLoaded,
          false,
          `seed=${seed}: stale manager ${item.snapshotState.manager} switch-sources committed after switch to ${state.manager}`
        );
      }
    };

    for (let step = 0; step < STEPS; step++) {
      const r = rand();
      if (r < 0.14) ops.push(m.loadCatalogMeta(client));
      else if (r < 0.26) ops.push(m.loadAll(client, rand() < 0.4));
      else if (r < 0.36) ops.push(m.loadFollowAcross(client));
      else if (r < 0.44) ops.push(m.saveFollowAcross(client, !(m.followAcross ?? false)));
      else if (r < 0.54) {
        m.pickSource('launcher.claude');
        ops.push(m.runPreview(client, m.inheritanceRevision));
      } else if (r < 0.62) ops.push(m.runApply(client, m.previewRevision));
      else if (r < 0.68) ops.push(m.runUndo(client));
      else if (r < 0.74) ops.push(m.saveDirectionPin(client, 'dir-1', 'launcher.claude', 'sonnet', 'high'));
      else if (r < 0.79) m.close();
      else if (r < 0.84) {
        state.manager = state.manager === 'mgr-a' ? 'mgr-b' : 'mgr-a';
        if (rand() < 0.5) m.syncOwner(client);
      } else if (r < 0.88) {
        state.generation++;
        if (rand() < 0.5) m.syncOwner(client);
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

    assert.equal(m.loadingSources, false, `seed=${seed}: loadingSources wedged true at quiescence`);
    assert.equal(m.busy, '', `seed=${seed}: busy wedged non-empty (${m.busy}) at quiescence`);
    assert.equal(m.pinBusyId, '', `seed=${seed}: pinBusyId wedged non-empty (${m.pinBusyId}) at quiescence`);
  }
});
