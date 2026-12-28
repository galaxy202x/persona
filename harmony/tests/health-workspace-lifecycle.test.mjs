import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, next) {
    if (/\/Health(Workspace|Intake)\.ets$/.test(context.parentURL || '') && ['./Wire', './HealthIntake'].includes(specifier)) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/HealthIntake.ets') && specifier === '@kit.ArkTS') {
      return {
        url: 'data:text/javascript,' + encodeURIComponent("import {randomUUID} from 'node:crypto'; export const util={generateRandomUUID:randomUUID};"),
        shortCircuit: true
      };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { HealthWorkspace, HealthMemoryFile } = await import('../entry/src/main/ets/models/HealthWorkspace.ets');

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

function makeFixture(options = {}) {
  const shared = {
    defaultManager: options.defaultManager || 'mgr-a',
    managers: options.managers || ['mgr-a', 'mgr-b'],
    managerOnline: new Map([['mgr-a', true], ['mgr-b', true]]),
    views: new Map(),
    onCall: options.onCall,
    onSaveView: options.onSaveView
  };

  function makeChild(managerId) {
    const state = {
      manager: managerId,
      scope: 'hub-1:' + managerId,
      generation: 5,
      connected: true,
      machine: 'machine-' + managerId,
      conversations: [
        { id: 'conv-' + managerId, session_id: 'conv-' + managerId, machine_id: 'machine-' + managerId, title: 'Chat', cwd: '/health', space: 'health' }
      ],
      memories: [
        { name: 'sleep.md', content: 'initial sleep', updated_at: '2026-12-20T00:00:00Z' }
      ],
      reports: [
        { name: 'lab.pdf', title: 'Lab', path: '/health/reports/lab.pdf', record_path: '/health/reports/lab.pdf.md', size: 100, modified_at: '2026-12-20T00:00:00Z' }
      ]
    };
    const repo = {
      async call(path, method = 'GET', body = {}, op = '', admit) {
        if (method !== 'GET' && admit && !admit()) throw new Error('request_updated');
        if (shared.onCall) {
          const custom = await shared.onCall({ manager: managerId, path, method, body, state });
          if (custom !== undefined) return custom;
        }
        if (path === '/api/v1/assistant?space=health' && method === 'GET') {
          return { machine_id: state.machine, conversations: structuredClone(state.conversations) };
        }
        if (path === '/api/v1/machines' && method === 'GET') {
          return { machines: [{ id: state.machine, manager: managerId, online: true, trust: 'personal' }] };
        }
        if (path === '/api/v1/assistant/memory?space=health' && method === 'GET') {
          return { files: structuredClone(state.memories) };
        }
        if (path.endsWith('/health/reports') && method === 'GET') {
          return { reports: structuredClone(state.reports) };
        }
        if (path === '/api/v1/assistant/conversations' && method === 'POST') {
          const s = { id: 'new-' + managerId, session_id: 'new-' + managerId, machine_id: state.machine, title: body.prompt, cwd: '/health', space: 'health' };
          state.conversations.unshift(s);
          return { session: s };
        }
        if (path.startsWith('/api/v1/assistant/memory/') && method === 'PUT') {
          return { ok: true };
        }
        if (path.startsWith('/api/v1/assistant/memory/') && method === 'DELETE') {
          state.memories = [];
          return { ok: true };
        }
        if (path.endsWith('/archive') && method === 'POST') {
          state.conversations = [];
          return { ok: true, archived: true };
        }
        return { ok: true };
      },
      async upload(path, bytes, admit) {
        if (admit && !admit()) throw new Error('request_updated');
        if (shared.onCall) {
          const custom = await shared.onCall({ manager: managerId, path, method: 'UPLOAD', bytes, state });
          if (custom !== undefined) return custom;
        }
        return { path: '/health/reports/uploaded.pdf', name: 'uploaded.pdf', size: bytes.byteLength };
      }
    };
    const client = {
      get connected() { return state.connected; },
      demo: false,
      features: [],
      profile: { id: 'hub-1', manager: managerId },
      scope: () => state.scope,
      connectionGeneration: () => state.generation,
      owns: (g, s) => state.connected && g === state.generation && s === state.scope,
      repo: () => repo,
      operationBlocked: () => false,
      viewRevision: () => 1,
      loadView: async (key) => shared.views.get(state.scope + ':' + key) || '',
      saveView: async (key, value) => {
        if (shared.onSaveView) {
          await shared.onSaveView(state.scope + ':' + key, value, shared.views);
        } else {
          shared.views.set(state.scope + ':' + key, value);
        }
      },
      captureView: (key) => {
        const scope = state.scope;
        const valid = () => state.scope === scope;
        return {
          epoch: 1, storageOwner: shared.views, storageKey: scope + ':' + key, valid,
          read: () => client.loadView(key),
          compareAndWrite: async (expected, next) => {
            if (!valid() || (shared.views.get(scope + ':' + key) || '') !== expected) throw new Error('request_updated');
            await client.saveView(key, next);
          }
        };
      }
    };
    return { client, state, repo };
  }

  const children = new Map(shared.managers.map((m) => [m, makeChild(m)]));
  const rootState = { connected: true, generation: 5, scope: 'hub-1:work', manager: 'work' };
  const rootRepo = {
    async call(path) {
      if (path === '/api/v1/managers') {
        return {
          default: shared.defaultManager,
          managers: shared.managers.map((id) => ({
            id,
            name: id,
            online: shared.managerOnline.get(id) !== false,
            default: id === shared.defaultManager
          }))
        };
      }
      return {};
    }
  };
  const root = {
    get connected() { return rootState.connected; },
    demo: false,
    features: [],
    profile: { id: 'hub-1', manager: rootState.manager },
    scope: () => rootState.scope,
    connectionGeneration: () => rootState.generation,
    owns: (g, s) => rootState.connected && g === rootState.generation && s === rootState.scope,
    repo: () => rootRepo,
    viewFor: async (row) => children.get(row.manager).client,
    loadView: async (key) => shared.views.get(rootState.scope + ':' + key) || '',
    saveView: async (key, value) => { shared.views.set(rootState.scope + ':' + key, value); },
    captureView: (key) => {
      const scope = rootState.scope;
      const valid = () => rootState.scope === scope;
      return {
        epoch: 1, storageOwner: shared.views, storageKey: scope + ':' + key, valid,
        read: () => root.loadView(key),
        compareAndWrite: async (expected, next) => {
          if (!valid() || (shared.views.get(scope + ':' + key) || '') !== expected) throw new Error('request_updated');
          await root.saveView(key, next);
        }
      };
    }
  };
  return { root, rootState, shared, children };
}

test('refresh switching default manager or clearing owner mid-mutation does not permanently wedge HealthWorkspace.busy', async () => {
  const postGateA = Promise.withResolvers();
  const postGateB = Promise.withResolvers();
  const env = makeFixture({
    onCall: async ({ manager, path, method }) => {
      if (path === '/api/v1/assistant/conversations' && method === 'POST') {
        return manager === 'mgr-a' ? postGateA.promise : postGateB.promise;
      }
      return undefined;
    }
  });

  const ws = new HealthWorkspace();
  await ws.open(env.root);
  assert.equal(ws.canStartConversation(), true);

  // Start a conversation mutation on mgr-a.
  const sendA = ws.startConversation('How did I sleep?');
  await flushMicrotasks();
  assert.equal(ws.busy, true);

  // Hub switches default manager from mgr-a to mgr-b and refresh() runs while sendA is in flight.
  env.shared.defaultManager = 'mgr-b';
  await ws.refresh();
  assert.equal(ws.busy, false, 'switching default manager in refresh() must clear old owner busy lock');
  assert.equal(ws.canStartConversation(), true, 'new default manager must not be locked out by old manager mutation');

  // Start a mutation on mgr-b, then resolve the stale mgr-a mutation: must NOT clear mgr-b busy!
  const sendB = ws.startConversation('Log weight');
  await flushMicrotasks();
  assert.equal(ws.busy, true);

  postGateA.resolve({ session: { id: 'stale-a', machine_id: 'machine-mgr-a' } });
  await sendA;
  assert.equal(ws.busy, true, 'stale mgr-a completion must not release active mgr-b busy flag');

  postGateB.resolve({ session: { id: 'ok-b', machine_id: 'machine-mgr-b' } });
  const rowB = await sendB;
  assert.equal(rowB?.id, 'ok-b');
  assert.equal(ws.busy, false);

  // Also verify clearOwnerState() on refresh error does not wedge busy.
  const delGate = Promise.withResolvers();
  env.shared.onCall = async ({ path, method }) => {
    if (path.startsWith('/api/v1/assistant/memory/') && method === 'DELETE') return delGate.promise;
    return undefined;
  };
  ws.openMemory(ws.memories[0]);
  const delPromise = ws.deleteMemory();
  await flushMicrotasks();
  assert.equal(ws.busy, true);

  env.shared.managerOnline.set('mgr-b', false);
  await ws.refresh();
  delGate.reject(new Error('offline'));
  await delPromise;
  assert.equal(ws.busy, false, 'clearOwnerState() + rejected mutation must not wedge busy');
  ws.hide();
});

test('hide() immediately releases busy when a mutation is in flight', async () => {
  const postGate = Promise.withResolvers();
  const env = makeFixture({
    onCall: async ({ path, method }) => {
      if (path === '/api/v1/assistant/conversations' && method === 'POST') return postGate.promise;
      return undefined;
    }
  });
  const ws = new HealthWorkspace();
  await ws.open(env.root);

  const sending = ws.startConversation('Sleep check');
  await flushMicrotasks();
  assert.equal(ws.busy, true);

  ws.hide();
  assert.equal(ws.busy, false, 'hide() must reset busy immediately');

  postGate.reject(new Error('aborted'));
  await sending;
  assert.equal(ws.busy, false);
});

test('mutation post-save load() during an in-flight refresh() does not permanently wedge HealthWorkspace.loading', async () => {
  const reportsGate = Promise.withResolvers();
  let holdNextReports = false;
  const env = makeFixture({
    onCall: async ({ path, method }) => {
      if (path.endsWith('/health/reports') && method === 'GET' && holdNextReports) {
        holdNextReports = false;
        return reportsGate.promise;
      }
      return undefined;
    }
  });

  const ws = new HealthWorkspace();
  await ws.open(env.root);

  // Begin a slow refresh() that sets loading = true and awaits /health/reports.
  holdNextReports = true;
  const refreshing = ws.refresh();
  await flushMicrotasks();
  assert.equal(ws.loading, true);

  // While refresh() is in flight, startConversation() succeeds and calls this.load(owner, revision),
  // which advances readRevision.
  const created = await ws.startConversation('Check steps');
  assert.ok(created);

  // Now the slow refresh() finishes; loading must NOT stay wedged true!
  reportsGate.resolve({ reports: [] });
  await refreshing;
  assert.equal(ws.loading, false, 'loading must not wedge true when a mutation bumps readRevision mid-refresh');
  ws.hide();
});

test('clearMemoryDraft serializes behind pending setMemoryDraft saves so deleted drafts are not resurrected', async () => {
  const saveGate = Promise.withResolvers();
  let saveCalls = 0;
  const env = makeFixture({
    onSaveView: async (key, value, views) => {
      if (key.includes('health-memory-draft')) {
        saveCalls++;
        if (saveCalls === 1) {
          await saveGate.promise;
        }
      }
      views.set(key, value);
    }
  });

  const ws = new HealthWorkspace();
  await ws.open(env.root);
  ws.openMemory(ws.memories[0]);

  // Queue a slow saveMemory -> wait for deleteMemory to enter DELETE, then type a draft while DELETE is in flight.
  const deleteGate = Promise.withResolvers();
  env.shared.onCall = async ({ path, method }) => {
    if (path.startsWith('/api/v1/assistant/memory/') && method === 'DELETE') {
      return deleteGate.promise;
    }
    return undefined;
  };
  const deleting = ws.deleteMemory();
  await flushMicrotasks();

  // User edits draft while DELETE is in flight -> slow saveView queued in this.memoryWrite.
  ws.setMemoryDraft('late ghost edit');
  await flushMicrotasks();

  // DELETE completes and calls clearMemoryDraft; then slow saveView resolves.
  deleteGate.resolve({ ok: true });
  assert.equal(await deleting, true);
  saveGate.resolve();
  await flushMicrotasks(20);

  const stored = env.shared.views.get('hub-1:mgr-a:health-memory-draft:["mgr-a","sleep.md"]');
  assert.equal(stored, '', 'clearMemoryDraft must run after pending memoryWrite so deleted draft is not resurrected');
  ws.hide();
});

test('reopening the same manager preserves per-record memory draft serialization across bindings', async () => {
  const slowWriteGate = Promise.withResolvers();
  const writeOrder = [];
  let slowFirst = true;
  const env = makeFixture({
    onSaveView: async (key, value, views) => {
      if (key.includes('health-memory-draft')) {
        if (slowFirst) {
          slowFirst = false;
          await slowWriteGate.promise;
        }
        writeOrder.push(value);
      }
      views.set(key, value);
    }
  });

  const ws = new HealthWorkspace();
  await ws.open(env.root);
  ws.openMemory(ws.memories[0]);
  // Start a slow draft save on binding #1.
  ws.setMemoryDraft('stale edit from binding 1');
  await flushMicrotasks();

  // Hide and reopen the SAME manager while binding #1's saveView is still in flight.
  ws.hide();
  await ws.open(env.root);
  ws.openMemory(ws.memories[0]);
  ws.setMemoryDraft('fresh edit from binding 2');

  // Release binding #1's slow write: binding #2's write must run strictly AFTER it!
  slowWriteGate.resolve();
  await flushMicrotasks(20);

  assert.deepEqual(
    writeOrder.map((raw) => JSON.parse(raw).content),
    ['stale edit from binding 1', 'fresh edit from binding 2'],
    'same-manager reopen must serialize new draft writes behind pending writes for the same record'
  );
  const key = 'hub-1:mgr-a:health-memory-draft:["mgr-a","sleep.md"]';
  assert.equal(JSON.parse(env.shared.views.get(key)).content, 'fresh edit from binding 2');

  // Also verify deleteMemory + clearMemoryDraft after reopen serializes behind an older slow draft write.
  const slowDeleteRaceGate = Promise.withResolvers();
  slowFirst = true;
  env.shared.onSaveView = async (k, value, views) => {
    if (k.includes('health-memory-draft') && slowFirst) {
      slowFirst = false;
      await slowDeleteRaceGate.promise;
    }
    views.set(k, value);
  };
  ws.setMemoryDraft('ghost edit before reopen');
  await flushMicrotasks();
  ws.hide();
  await ws.open(env.root);
  ws.openMemory(ws.memories[0]);
  const deleting = ws.deleteMemory();
  await flushMicrotasks();
  slowDeleteRaceGate.resolve();
  assert.equal(await deleting, true);
  await flushMicrotasks(20);
  assert.equal(env.shared.views.get(key), '', 'deleteMemory after reopen must not resurrect pre-reopen draft');
  ws.hide();
});

test('completed saveMemory PUT preserves a newer draft saved by another window', async () => {
  const putGate = Promise.withResolvers();
  const env = makeFixture({
    onCall: async ({ path, method }) => {
      if (path.startsWith('/api/v1/assistant/memory/') && method === 'PUT') {
        return putGate.promise;
      }
      return undefined;
    }
  });

  const wsA = new HealthWorkspace();
  const wsB = new HealthWorkspace();
  await wsA.open(env.root);
  await wsB.open(env.root);
  wsA.openMemory(wsA.memories[0]);
  wsB.openMemory(wsB.memories[0]);

  wsA.setMemoryDraft('window A submitted content');
  await wsA.memoryWrite;
  const saving = wsA.saveMemory();
  await flushMicrotasks();

  // While window A's PUT is in flight, window B saves a newer draft to shared storage.
  wsB.setMemoryDraft('window B newer draft');
  await wsB.memoryWrite;

  putGate.resolve({ ok: true });
  assert.equal(await saving, true);
  await wsA.memoryWrite;
  await flushMicrotasks(15);

  const key = 'hub-1:mgr-a:health-memory-draft:["mgr-a","sleep.md"]';
  assert.equal(
    JSON.parse(env.shared.views.get(key)).content,
    'window B newer draft',
    'completed saveMemory PUT must not clear a newer draft written by another window'
  );

  // Also verify A -> B -> A revision protection: rewriting the same content in window B gets a new revision stamp.
  const putGate2 = Promise.withResolvers();
  env.shared.onCall = async ({ path, method }) => {
    if (path.startsWith('/api/v1/assistant/memory/') && method === 'PUT') return putGate2.promise;
    return undefined;
  };
  wsA.setMemoryDraft('same text');
  await wsA.memoryWrite;
  const saving2 = wsA.saveMemory();
  await flushMicrotasks();
  wsB.setMemoryDraft('intermediate');
  wsB.setMemoryDraft('same text');
  await wsB.memoryWrite;
  putGate2.resolve({ ok: true });
  assert.equal(await saving2, true);
  await wsA.memoryWrite;
  await flushMicrotasks(15);
  assert.equal(
    JSON.parse(env.shared.views.get(key)).content,
    'same text',
    'A -> B -> A edit in another window must survive an earlier PUT cleanup'
  );
  wsA.hide();
  wsB.hide();
});

test('seeded interleaving property: concurrent open/refresh/hide, default-manager switches, and mutations never wedge loading or busy', async () => {
  const SEEDS = 50;
  const STEPS = 30;

  for (let seed = 1; seed <= SEEDS; seed++) {
    const rand = mulberry32(seed * 2246822519 + 3266489917);
    const pending = [];
    let draining = false;
    const immediateResponse = (req) => {
      if (req.path === '/api/v1/assistant?space=health') {
        return { machine_id: req.state.machine, conversations: structuredClone(req.state.conversations) };
      }
      if (req.path === '/api/v1/machines') {
        return { machines: [{ id: req.state.machine, manager: req.manager, online: true, trust: 'personal' }] };
      }
      if (req.path === '/api/v1/assistant/memory?space=health') {
        return { files: structuredClone(req.state.memories) };
      }
      if (req.path.endsWith('/health/reports')) {
        return { reports: structuredClone(req.state.reports) };
      }
      if (req.path === '/api/v1/assistant/conversations' && req.method === 'POST') {
        return { session: { id: 'c-' + seed, machine_id: req.state.machine, space: 'health' } };
      }
      return { ok: true, archived: true };
    };
    const env = makeFixture({
      onCall: (req) => {
        if (draining) return Promise.resolve(immediateResponse(req));
        const gate = Promise.withResolvers();
        pending.push({ req, gate });
        return gate.promise;
      }
    });

    const ws = new HealthWorkspace();
    // Bootstrap open so mutations are immediately eligible in the random interleaving.
    draining = true;
    await ws.open(env.root);
    draining = false;
    const ops = [];
    let hidden = false;

    const settleOne = async (idx) => {
      const [item] = pending.splice(idx, 1);
      const { req, gate } = item;
      if (rand() < 0.25) {
        gate.reject(new Error('health_request_failed'));
      } else {
        gate.resolve(immediateResponse(req));
      }
      await flushMicrotasks(4);
    };

    for (let step = 0; step < STEPS; step++) {
      const r = rand();
      if (r < 0.10) {
        hidden = false;
        ops.push(ws.open(env.root));
      } else if (r < 0.28) {
        ops.push(ws.refresh());
      } else if (r < 0.34) {
        ws.hide();
        hidden = true;
        assert.equal(ws.busy, false, `seed=${seed} step=${step}: hide() left busy=true`);
        assert.equal(ws.loading, false, `seed=${seed} step=${step}: hide() left loading=true`);
      } else if (r < 0.44) {
        env.shared.defaultManager = env.shared.defaultManager === 'mgr-a' ? 'mgr-b' : 'mgr-a';
      } else if (r < 0.50) {
        env.shared.managerOnline.set(env.shared.defaultManager, rand() < 0.7);
      } else if (r < 0.56) {
        env.rootState.generation++;
      } else if (r < 0.66) {
        ops.push(ws.startConversation('Question ' + step));
      } else if (r < 0.72) {
        if (ws.memories.length > 0) {
          ws.openMemory(ws.memories[0]);
          ws.setMemoryDraft('edit ' + step);
          ops.push(ws.saveMemory());
        }
      } else if (r < 0.77) {
        if (ws.memories.length > 0) {
          ws.openMemory(ws.memories[0]);
          ops.push(ws.deleteMemory());
        }
      } else if (r < 0.82) {
        if (ws.conversations.length > 0) {
          ops.push(ws.archive(ws.conversations[0]));
        }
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

    assert.equal(ws.loading, false, `seed=${seed}: HealthWorkspace.loading wedged true at quiescence`);
    assert.equal(ws.busy, false, `seed=${seed}: HealthWorkspace.busy wedged true at quiescence`);
    if (hidden) {
      assert.deepEqual(ws.conversations, [], `seed=${seed}: hidden workspace leaked conversations`);
      assert.deepEqual(ws.memories, [], `seed=${seed}: hidden workspace leaked memories`);
      assert.deepEqual(ws.reports, [], `seed=${seed}: hidden workspace leaked reports`);
    }
    ws.hide();
  }
});
