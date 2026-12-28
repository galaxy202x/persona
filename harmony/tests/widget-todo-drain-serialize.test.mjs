import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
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

let storeGetImpl = async () => '';
let storeUpdateImpl = null;

const state = {
  storeData: new Map(),
  formUpdates: []
};

globalThis.__wtDrainHooks = {
  reset() {
    state.storeData.clear();
    state.formUpdates.length = 0;
    storeGetImpl = async (_ctx, key) => state.storeData.get(key) || '';
    storeUpdateImpl = async (_ctx, keys, mutator) => {
      const current = {};
      for (const k of keys) current[k] = state.storeData.get(k) || '';
      const out = mutator(current);
      if (out && out.writes) {
        for (const [k, v] of Object.entries(out.writes)) state.storeData.set(k, v);
      }
      return out.result;
    };
  },
  setStoreGet(fn) { storeGetImpl = fn; },
  state,
  storeGet: (...args) => storeGetImpl(...args),
  storeGetMany: async (_ctx, keys) => {
    const out = {};
    for (const k of keys) out[k] = state.storeData.get(k) || '';
    return out;
  },
  storeUpdate: (...args) => storeUpdateImpl(...args),
  updateForm: async (formId, binding) => { state.formUpdates.push({ formId, binding }); }
};

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.FormKit', `export const formBindingData = { createFormBindingData: (payload) => payload };
  export const formProvider = { updateForm: (id, binding) => globalThis.__wtDrainHooks.updateForm(id, binding) };`],
  ['../formability/PersonaFormAbility', `export const WIDGET_PREFS_NAME = 'persona_widget_prefs';
  export const WIDGET_SNAPSHOT_KEY = 'widget_snapshot';
  export const WIDGET_FORM_IDS_KEY = 'widget_form_ids';
  export const WIDGET_FORM_DIMS_KEY = 'widget_form_dims';`],
  ['./WidgetSharedStore', `export const widgetSharedStore = {
    get: (...args) => globalThis.__wtDrainHooks.storeGet(...args),
    getMany: (...args) => globalThis.__wtDrainHooks.storeGetMany(...args),
    update: (...args) => globalThis.__wtDrainHooks.storeUpdate(...args)
  };`]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'wt-drain-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('wt-drain-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('wt-drain-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { drainPendingWidgetTodoToggles } = await import('../entry/src/main/ets/platform/NativeFormSync.ets');
const {
  WIDGET_STORE_PENDING_TOGGLES_KEY,
  parsePendingTodoToggles,
  serializePendingTodoToggles
} = await import('../entry/src/main/ets/core/WidgetCards.ts');

function createModel(profileId, managerId, applyImpl) {
  let generation = 1;
  let scope = `${profileId}:${managerId}`;
  const model = {
    ready: true,
    connected: true,
    demo: false,
    profile: { id: profileId, manager: managerId },
    profiles: [{ id: 'hub-a' }, { id: 'hub-b' }],
    selected: { title: 'Chat' },
    sessions: [],
    directoryReady: false,
    directorySessions: [],
    machines: [],
    messages: [],
    todayTokens: 0,
    unresolvedWrites: [],
    widgetMeetingsScope: '',
    widgetMeetings: [],
    todos: [],
    connectionGeneration: () => generation,
    scope: () => scope,
    owns: (g, s) => g === generation && s === scope,
    applyWidgetTodoToggle: applyImpl,
    switchHub(nextProfile, nextManager = managerId, nextDemo = false) {
      generation++;
      scope = `${nextProfile}:${nextManager}`;
      model.profile = { id: nextProfile, manager: nextManager };
      model.demo = nextDemo;
    }
  };
  return model;
}

test('concurrent drainPendingWidgetTodoToggles calls serialize and apply each toggle exactly once', async () => {
  globalThis.__wtDrainHooks.reset();
  const now = Date.now();
  globalThis.__wtDrainHooks.state.storeData.set(
    WIDGET_STORE_PENDING_TOGGLES_KEY,
    serializePendingTodoToggles([
      { todoId: 't1', done: true, queuedAt: now - 100, profileId: 'hub-a', managerId: 'mgr-1', demoMode: false }
    ])
  );

  const calls = [];
  const gate = deferred();
  const model = createModel('hub-a', 'mgr-1', async (todoId, done, managerId) => {
    calls.push({ todoId, done, managerId });
    await gate.promise;
    return 'applied';
  });

  // Two overlapping triggers (e.g., onForeground + reconnect 'hello').
  const p1 = drainPendingWidgetTodoToggles({}, model);
  const p2 = drainPendingWidgetTodoToggles({}, model);
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.equal(calls.length, 1, 'concurrent drains must not dispatch duplicate applyWidgetTodoToggle calls');

  gate.resolve();
  const [n1, n2] = await Promise.all([p1, p2]);
  assert.equal(n1 + n2, 1, 'total applied count across concurrent drains must be 1');
  assert.equal(calls.length, 1, 'second serialized drain must see empty WAL and not re-apply');
  const remaining = parsePendingTodoToggles(
    globalThis.__wtDrainHooks.state.storeData.get(WIDGET_STORE_PENDING_TOGGLES_KEY) || ''
  );
  assert.equal(remaining.length, 0);
});

test('Hub switch mid-drain stops dispatching remaining Hub A toggles to Hub B and preserves them in WAL', async () => {
  globalThis.__wtDrainHooks.reset();
  const now = Date.now();
  globalThis.__wtDrainHooks.state.storeData.set(
    WIDGET_STORE_PENDING_TOGGLES_KEY,
    serializePendingTodoToggles([
      { todoId: 'a-1', done: true, queuedAt: now - 200, profileId: 'hub-a', managerId: 'mgr-1', demoMode: false },
      { todoId: 'a-2', done: true, queuedAt: now - 100, profileId: 'hub-a', managerId: 'mgr-1', demoMode: false }
    ])
  );

  const dispatches = [];
  const model = createModel('hub-a', 'mgr-1', async (todoId, done, managerId) => {
    dispatches.push({ activeHub: model.profile.id, todoId, done, managerId });
    if (todoId === 'a-1') {
      // User switches to Hub B while toggle a-1 is in flight!
      model.switchHub('hub-b', 'mgr-2', false);
      return 'drop';
    }
    return 'drop';
  });

  const applied = await drainPendingWidgetTodoToggles({}, model);
  assert.equal(applied, 0);
  assert.equal(
    dispatches.filter((d) => d.activeHub === 'hub-b').length,
    0,
    'must never dispatch Hub A toggle a-2 while Hub B is active'
  );
  assert.equal(dispatches.length, 1, 'loop must break once scope changes');

  const remaining = parsePendingTodoToggles(
    globalThis.__wtDrainHooks.state.storeData.get(WIDGET_STORE_PENDING_TOGGLES_KEY) || ''
  );
  assert.deepEqual(
    remaining.map((e) => e.todoId),
    ['a-1', 'a-2'],
    'neither a-1 (foreign-scope drop) nor a-2 (undispatched) may be dropped when Hub switched mid-drain'
  );
});

test('entering demo mode mid-drain still reconciles the applied real-Hub toggle using captured activeDemo', async () => {
  globalThis.__wtDrainHooks.reset();
  const now = Date.now();
  globalThis.__wtDrainHooks.state.storeData.set(
    WIDGET_STORE_PENDING_TOGGLES_KEY,
    serializePendingTodoToggles([
      { todoId: 'real-1', done: true, queuedAt: now - 100, profileId: 'hub-a', managerId: 'mgr-1', demoMode: false }
    ])
  );

  const model = createModel('hub-a', 'mgr-1', async () => {
    // Hub A confirmed the write just as user entered demo mode on the same profile object or demo switch.
    model.demo = true;
    return 'applied';
  });

  const applied = await drainPendingWidgetTodoToggles({}, model);
  assert.equal(applied, 1);

  const remaining = parsePendingTodoToggles(
    globalThis.__wtDrainHooks.state.storeData.get(WIDGET_STORE_PENDING_TOGGLES_KEY) || ''
  );
  assert.equal(
    remaining.length,
    0,
    'WAL reconciliation must partition with captured activeDemo so applied toggle is not leaked'
  );
});

test('Hub switch during initial widgetSharedStore.get() aborts before dispatching any toggle', async () => {
  globalThis.__wtDrainHooks.reset();
  const now = Date.now();
  globalThis.__wtDrainHooks.state.storeData.set(
    WIDGET_STORE_PENDING_TOGGLES_KEY,
    serializePendingTodoToggles([
      { todoId: 'a-1', done: true, queuedAt: now - 100, profileId: 'hub-a', managerId: 'mgr-1', demoMode: false }
    ])
  );

  const getGate = deferred();
  const getStarted = deferred();
  globalThis.__wtDrainHooks.setStoreGet(async (_ctx, key) => {
    getStarted.resolve();
    await getGate.promise;
    return globalThis.__wtDrainHooks.state.storeData.get(key) || '';
  });

  const dispatches = [];
  const model = createModel('hub-a', 'mgr-1', async (todoId) => {
    dispatches.push({ activeHub: model.profile.id, todoId });
    return 'applied';
  });

  const p = drainPendingWidgetTodoToggles({}, model);
  await getStarted.promise;
  model.switchHub('hub-b', 'mgr-2', false);
  getGate.resolve();

  const applied = await p;
  assert.equal(applied, 0);
  assert.equal(dispatches.length, 0, 'must not dispatch Hub A toggles after Hub switched during WAL read');
});

test('seeded interleaving: 50 seeds of concurrent drains, Hub switches, and WAL appends never duplicate or cross-dispatch', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    globalThis.__wtDrainHooks.reset();
    const rng = makeRng(seed);
    const now = Date.now();
    const initial = [
      { todoId: 'a1', done: true, queuedAt: now - 300, profileId: 'hub-a', managerId: 'mgr-1', demoMode: false },
      { todoId: 'a2', done: true, queuedAt: now - 200, profileId: 'hub-a', managerId: 'mgr-1', demoMode: false },
      { todoId: 'b1', done: true, queuedAt: now - 100, profileId: 'hub-b', managerId: 'mgr-2', demoMode: false }
    ];
    globalThis.__wtDrainHooks.state.storeData.set(
      WIDGET_STORE_PENDING_TOGGLES_KEY,
      serializePendingTodoToggles(initial)
    );

    const appliedSet = new Set();
    const inFlightSet = new Set();
    const violations = [];
    const pendingRpc = [];
    const model = createModel('hub-a', 'mgr-1', (todoId, done) => {
      const expectedHub = todoId.startsWith('a') ? 'hub-a' : 'hub-b';
      if (model.profile.id !== expectedHub) {
        violations.push(`seed=${seed}: cross-Hub dispatch of ${todoId} while active hub is ${model.profile.id}`);
      }
      const key = `${expectedHub}:${todoId}:${done}`;
      if (appliedSet.has(key) || inFlightSet.has(key)) {
        violations.push(`seed=${seed}: duplicate dispatch of toggle ${key}`);
      }
      inFlightSet.add(key);
      const d = deferred();
      pendingRpc.push({ key, deferred: d });
      return d.promise;
    });

    const drains = [];
    for (let step = 0; step < 20; step++) {
      const r = rng();
      if (r < 0.35) {
        drains.push(drainPendingWidgetTodoToggles({}, model));
      } else if (r < 0.55) {
        if (rng() < 0.5) model.switchHub('hub-a', 'mgr-1', false);
        else model.switchHub('hub-b', 'mgr-2', false);
      } else if (r < 0.65) {
        model.connected = !model.connected;
      } else if (pendingRpc.length > 0) {
        const rpc = pendingRpc.shift();
        inFlightSet.delete(rpc.key);
        if (rng() < 0.7) {
          appliedSet.add(rpc.key);
          rpc.deferred.resolve('applied');
        } else {
          rpc.deferred.resolve('retry');
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    // Drain remaining RPCs in order.
    model.connected = true;
    for (let guard = 0; guard < 50 && pendingRpc.length > 0; guard++) {
      const rpc = pendingRpc.shift();
      inFlightSet.delete(rpc.key);
      appliedSet.add(rpc.key);
      rpc.deferred.resolve('applied');
      await new Promise((r) => setImmediate(r));
      await new Promise((r) => setImmediate(r));
    }
    await Promise.all(drains);
    assert.deepEqual(violations, [], `seed=${seed}: invariant violations detected`);
  }
});
