import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

let storeGetImpl = async () => '';
let storeUpdateImpl = null;
let updateFormImpl = async () => {};

const state = {
  storeData: new Map(),
  formUpdates: [],
  updateCalls: 0
};

globalThis.__fsTestHooks = {
  reset() {
    state.storeData.clear();
    state.formUpdates.length = 0;
    state.updateCalls = 0;
    storeGetImpl = async (_ctx, key) => state.storeData.get(key) || '';
    storeUpdateImpl = async (_ctx, keys, mutator) => {
      state.updateCalls++;
      const current = {};
      for (const k of keys) current[k] = state.storeData.get(k) || '';
      const out = mutator(current);
      if (out && out.writes) {
        for (const [k, v] of Object.entries(out.writes)) state.storeData.set(k, v);
      }
      return out.result;
    };
    updateFormImpl = async (formId, binding) => {
      state.formUpdates.push({ formId, binding });
    };
  },
  setStoreGet(fn) { storeGetImpl = fn; },
  setStoreUpdate(fn) { storeUpdateImpl = fn; },
  setUpdateForm(fn) { updateFormImpl = fn; },
  state,
  storeGet: (...args) => storeGetImpl(...args),
  storeGetMany: async (_ctx, keys) => {
    const out = {};
    for (const k of keys) out[k] = state.storeData.get(k) || '';
    return out;
  },
  storeUpdate: (...args) => storeUpdateImpl(...args),
  updateForm: (...args) => updateFormImpl(...args)
};

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.ArkTS', 'export const util = {generateRandomUUID: () => crypto.randomUUID()};'],
  ['../platform/LocalStore', 'export class LocalStore {}'],
  ['../platform/HubTransport', 'export class EndpointConfig {} export class HubTransport {} export class HttpFailure extends Error { constructor(status) { super(String(status)); this.status = status; } }'],
  ['@kit.FormKit', `export const formBindingData = {
    createFormBindingData: (payload) => payload
  };
  export const formProvider = {
    updateForm: (id, binding) => globalThis.__fsTestHooks.updateForm(id, binding)
  };`],
  ['../formability/PersonaFormAbility', `export const WIDGET_PREFS_NAME = 'persona_widget_prefs';
  export const WIDGET_SNAPSHOT_KEY = 'widget_snapshot';
  export const WIDGET_FORM_IDS_KEY = 'widget_form_ids';
  export const WIDGET_FORM_DIMS_KEY = 'widget_form_dims';`],
  ['./WidgetSharedStore', `export const widgetSharedStore = {
    get: (...args) => globalThis.__fsTestHooks.storeGet(...args),
    getMany: (...args) => globalThis.__fsTestHooks.storeGetMany(...args),
    update: (...args) => globalThis.__fsTestHooks.storeUpdate(...args)
  };`]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'fs-fence-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('fs-fence-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('fs-fence-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const {
  clearWidgetSnapshot,
  drainPendingWidgetTodoToggles,
  refreshWidgetFromModelNow,
  scheduleWidgetSnapshotSync
} = await import('../entry/src/main/ets/platform/NativeFormSync.ets');
const {
  WIDGET_STORE_CARDS_KEY,
  WIDGET_STORE_PENDING_TOGGLES_KEY,
  parsePendingTodoToggles,
  parseWidgetCardsSnapshot,
  serializePendingTodoToggles
} = await import('../entry/src/main/ets/core/WidgetCards.ts');
const { ClientResourceController } = await import('../entry/src/main/ets/models/ClientResourceController.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { HttpFailure } = await import('../platform/HubTransport');

function makeMockModel(profileId, todoTitle) {
  const repository = {};
  return {
    ready: true,
    connected: true,
    demo: false,
    profile: { id: profileId, manager: 'personal' },
    profiles: [{ id: profileId }],
    repo: () => repository,
    scope() { return JSON.stringify([this.profile.id, this.profile.manager]); },
    connectionGeneration: () => 1,
    owns(generation, scope) { return generation === this.connectionGeneration() && scope === this.scope(); },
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
    todos: [
      {
        id: 't1',
        title: todoTitle,
        state: 'open',
        data: () => ({ title: todoTitle, state: 'open', done: false })
      }
    ],
    applyWidgetTodoToggle: async () => 'applied',
    applyPendingWidgetTodoToggle(...args) { return this.applyWidgetTodoToggle(...args); }
  };
}

test('clearWidgetSnapshot during in-flight refreshWidgetFromModelNow prevents stale sync from re-publishing forgotten Hub data', async () => {
  globalThis.__fsTestHooks.reset();
  globalThis.__fsTestHooks.state.storeData.set('widget_form_ids', JSON.stringify(['form-1']));

  let getEntered;
  let releaseGet;
  const entered = new Promise((r) => { getEntered = r; });
  const gate = new Promise((r) => { releaseGet = r; });

  globalThis.__fsTestHooks.setStoreGet(async (_ctx, key) => {
    if (key === WIDGET_STORE_PENDING_TOGGLES_KEY) {
      getEntered();
      await gate;
    }
    return globalThis.__fsTestHooks.state.storeData.get(key) || '';
  });

  const modelHubA = makeMockModel('hub-a', 'Secret Hub A Todo');
  const syncPromise = refreshWidgetFromModelNow({}, modelHubA);
  await entered;

  // User forgets hub-a while syncFromModel is awaiting widgetSharedStore.get().
  await clearWidgetSnapshot({}, 'hub-a');

  // Stale syncFromModel now resumes — must NOT overwrite cleared widget storage or push Hub A cards.
  releaseGet();
  await syncPromise;

  const storedCards = parseWidgetCardsSnapshot(
    globalThis.__fsTestHooks.state.storeData.get(WIDGET_STORE_CARDS_KEY) || ''
  );
  assert.equal(storedCards.profileId, '', 'stale sync after clear() must not re-publish forgotten Hub profile');
  assert.equal(storedCards.todos.length, 0, 'stale sync after clear() must not re-publish forgotten Hub todos');
  const lastFormPush = globalThis.__fsTestHooks.state.formUpdates.at(-1);
  assert.ok(lastFormPush);
  assert.equal(lastFormPush.binding.openTodos, 0, 'last desktop widget push must remain cleared');
});

test('transient storage failure in applyWidgetSnapshot does not poison lastSerialized and block subsequent retries', async (t) => {
  globalThis.__fsTestHooks.reset();
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const realNow = Date.now;
  Date.now = () => 1700000000000;
  try {
    let failFirstUpdate = true;
    globalThis.__fsTestHooks.setStoreUpdate(async (_ctx, keys, mutator) => {
      globalThis.__fsTestHooks.state.updateCalls++;
      if (failFirstUpdate) {
        failFirstUpdate = false;
        throw new Error('sqlite_busy');
      }
      const current = {};
      for (const k of keys) current[k] = globalThis.__fsTestHooks.state.storeData.get(k) || '';
      const out = mutator(current);
      if (out && out.writes) {
        for (const [k, v] of Object.entries(out.writes)) globalThis.__fsTestHooks.state.storeData.set(k, v);
      }
      return out.result;
    });

    const model = makeMockModel('hub-retry', 'Retry Todo');
    // Force a clean baseline first.
    failFirstUpdate = false;
    await clearWidgetSnapshot({}, '');
    // Enable failure injection for the actual sync attempt.
    failFirstUpdate = true;
    globalThis.__fsTestHooks.state.updateCalls = 0;

    // First sync fails transiently inside applyWidgetSnapshot().
    await refreshWidgetFromModelNow({}, model);
    assert.equal(globalThis.__fsTestHooks.state.updateCalls, 1);

    // Non-forced debounced sync with identical snapshot must NOT be skipped due to poisoned lastSerialized.
    scheduleWidgetSnapshotSync({}, model);
    t.mock.timers.tick(650);
    await new Promise((r) => setImmediate(r));

    assert.equal(
      globalThis.__fsTestHooks.state.updateCalls,
      2,
      'failed applyWidgetSnapshot must not poison lastSerialized and skip subsequent non-forced sync'
    );
    const storedCards = parseWidgetCardsSnapshot(
      globalThis.__fsTestHooks.state.storeData.get(WIDGET_STORE_CARDS_KEY) || ''
    );
    assert.equal(storedCards.profileId, 'hub-retry');
  } finally {
    Date.now = realNow;
  }
});

test('drainPendingWidgetTodoToggles preserves a newer toggle on the same todo clicked during in-flight network call', async () => {
  globalThis.__fsTestHooks.reset();
  const now = Date.now();
  const firstToggle = {
    todoId: 't1',
    done: true,
    queuedAt: now - 1000,
    profileId: 'hub-1',
    managerId: 'personal',
    demoMode: false
  };
  globalThis.__fsTestHooks.state.storeData.set(
    WIDGET_STORE_PENDING_TOGGLES_KEY,
    serializePendingTodoToggles([firstToggle])
  );

  const model = makeMockModel('hub-1', 'Buy milk');
  model.applyWidgetTodoToggle = async (todoId, done) => {
    assert.equal(todoId, 't1');
    assert.equal(done, true);
    // While the first check network call is in flight, the user taps the SAME widget todo to UNCHECK it!
    const newerToggle = {
      todoId: 't1',
      done: false,
      queuedAt: now,
      profileId: 'hub-1',
      managerId: 'personal',
      demoMode: false
    };
    globalThis.__fsTestHooks.state.storeData.set(
      WIDGET_STORE_PENDING_TOGGLES_KEY,
      serializePendingTodoToggles([newerToggle])
    );
    return 'applied';
  };

  const applied = await drainPendingWidgetTodoToggles({}, model);
  assert.equal(applied, 1);

  const remaining = parsePendingTodoToggles(
    globalThis.__fsTestHooks.state.storeData.get(WIDGET_STORE_PENDING_TOGGLES_KEY) || ''
  );
  assert.equal(
    remaining.length,
    1,
    'newer toggle on the same todo queued during in-flight apply must NOT be silently dropped'
  );
  assert.equal(remaining[0].todoId, 't1');
  assert.equal(remaining[0].done, false);
});

function seedToggles(entries) {
  state.storeData.set(WIDGET_STORE_PENDING_TOGGLES_KEY, serializePendingTodoToggles(entries));
}

function queued() {
  return parsePendingTodoToggles(state.storeData.get(WIDGET_STORE_PENDING_TOGGLES_KEY));
}

function drainFixture() {
  globalThis.__fsTestHooks.reset();
  const at = Date.now() - 5000;
  const toggle = (todoId, profileId = 'a', offset = 0) => ({
    todoId, done: true, queuedAt: at + offset, profileId, managerId: 'personal', demoMode: false
  });
  const one = toggle('one'), two = toggle('two', 'a', 1), other = toggle('two', 'b', 2);
  seedToggles([one, two, other]);
  const started = Promise.withResolvers(), finish = Promise.withResolvers();
  const writes = [];
  const data = new Map();
  const local = () => ({
    get: async key => data.get(key) || '',
    put: async (key, value) => { data.set(key, value); },
    remove: async key => { data.delete(key); }
  });
  const model = makeMockModel('a', 'title');
  model.profiles = [{ id: 'a' }, { id: 'b' }];
  const repository = hub => {
    const transport = {
      async request(path, method, body) {
        if (method === 'GET') return '{"items":[]}';
        writes.push([hub, method, path, JSON.parse(body).done]);
        if (writes.length === 1) {
          started.resolve();
          await finish.promise;
        }
        if (hub !== 'a') throw new HttpFailure(404);
        return '{"ok":true}';
      }
    };
    return new HubRepository({ hubId: hub, managerId: 'personal' }, local(), undefined, 'personal', transport);
  };
  let active = repository('a'), generation = 1;
  const switchTo = id => {
    generation++;
    active = repository(id);
    model.profile = { id, manager: 'personal' };
  };
  model.repo = () => active;
  model.connectionGeneration = () => generation;
  model.reportError = error => { model.error = error.message; };
  model.operationBlocked = () => false;
  const todoRead = { change: 0 }, inboxRead = { change: 0 };
  const controller = new ClientResourceController(model, {
    todoRead: () => todoRead, inboxRead: () => inboxRead,
    repository: () => active, refreshMainBackgroundProjection() {}, failure: model.reportError
  });
  model.resourceRows = [];
  model.pendingSignalsRev = 0;
  model.refreshTodosSnapshot = controller.refreshTodosSnapshot.bind(controller);
  model.applyWidgetTodoToggle = controller.applyWidgetTodoToggle.bind(controller);
  return { model, one, two, other, toggle, started: started.promise, finish, switchTo, writes,
    advance: () => { generation++; }, replaceRepo: () => { active = repository('a'); } };
}

for (const [name, changeOwner] of [
  ['Hub', f => f.switchTo('b')],
  ['A-B-A', f => { f.switchTo('b'); f.switchTo('a'); }],
  ['manager', f => { f.model.profile.manager = 'work'; }],
  ['demo', f => { f.model.demo = true; }],
  ['connection generation', f => f.advance()],
  ['repository', f => f.replaceRepo()]
]) {
  test('B17: widget drain stops on a changed ' + name + ' and acknowledges only its original entry', async () => {
    const f = drainFixture();
    const draining = drainPendingWidgetTodoToggles({}, f.model);
    await f.started;
    changeOwner(f);
    const late = f.toggle('added', 'c', 3);
    f.model.profiles.push({ id: 'c' });
    seedToggles([...queued(), late]);
    f.finish.resolve();
    const applied = await draining;
    assert.deepEqual(f.writes, [['a', 'PATCH', '/api/v1/tasks/one?manager=personal', true]]);
    assert.equal(applied, 1);
    assert.deepEqual(queued(), [f.two, f.other, late], 'keep the unsent and newly enqueued operations');
    assert.equal(state.storeData.has(WIDGET_STORE_CARDS_KEY), false, 'retired drain cannot render the new owner');
    f.model.demo = false;
    f.switchTo('a');
    assert.equal(await drainPendingWidgetTodoToggles({}, f.model), 1);
    assert.deepEqual(f.writes.slice(1), [['a', 'PATCH', '/api/v1/tasks/two?manager=personal', true]]);
    assert.deepEqual(queued(), [f.other, late]);
  });
}

test('B17: a profile switch while opening the WAL cannot consume the new profile’s pending list', async () => {
  const f = drainFixture();
  const entered = Promise.withResolvers(), gate = Promise.withResolvers();
  globalThis.__fsTestHooks.setStoreGet(async (_ctx, key) => {
    entered.resolve();
    await gate.promise;
    return state.storeData.get(key);
  });
  const draining = drainPendingWidgetTodoToggles({}, f.model);
  await entered.promise;
  f.switchTo('b');
  gate.resolve();
  f.finish.resolve();
  assert.equal(await draining, 0);
  assert.deepEqual(f.writes, []);
  assert.deepEqual(queued(), [f.one, f.two, f.other]);
});

test('B17: an indeterminate first result during a switch retains both original operations', async () => {
  const f = drainFixture();
  const draining = drainPendingWidgetTodoToggles({}, f.model);
  await f.started;
  f.switchTo('b');
  f.finish.reject(new Error('offline'));
  assert.equal(await draining, 0);
  assert.deepEqual(f.writes, [['a', 'PATCH', '/api/v1/tasks/one?manager=personal', true]]);
  assert.deepEqual(queued(), [f.one, f.two, f.other]);
});

test('B17: concurrent resume drains do not replay confirmed toggles', async () => {
  const f = drainFixture();
  const first = drainPendingWidgetTodoToggles({}, f.model);
  await f.started;
  const second = drainPendingWidgetTodoToggles({}, f.model);
  f.finish.resolve();
  const counts = await Promise.all([first, second]);
  assert.deepEqual(f.writes.map(w => w[2]), ['/api/v1/tasks/one?manager=personal', '/api/v1/tasks/two?manager=personal']);
  assert.equal(counts[0] + counts[1], 2);
  assert.deepEqual(queued(), [f.other]);
});

test('B17: the next entry must still be current when it reaches the front of the queue', async () => {
  const f = drainFixture();
  const draining = drainPendingWidgetTodoToggles({}, f.model);
  await f.started;
  const change = { ...f.two, done: false, queuedAt: f.two.queuedAt + 2 };
  seedToggles([f.one, change, f.other]);
  f.finish.resolve();
  await draining;
  assert.deepEqual(f.writes, [['a', 'PATCH', '/api/v1/tasks/one?manager=personal', true]]);
  assert.deepEqual(queued(), [f.other, change]);
});

test('B17: switching owners before committing the widget snapshot prevents stale publication', async () => {
  const f = drainFixture();
  seedToggles([f.one]);
  const update = storeUpdateImpl;
  globalThis.__fsTestHooks.setStoreUpdate((ctx, keys, mutator) => update(ctx, keys, current => {
    if (keys.includes(WIDGET_STORE_CARDS_KEY)) f.switchTo('b');
    return mutator(current);
  }));
  f.finish.resolve();
  assert.equal(await drainPendingWidgetTodoToggles({}, f.model), 1);
  assert.deepEqual(queued(), []);
  assert.equal(f.model.profile.id, 'b');
  assert.equal(state.storeData.has(WIDGET_STORE_CARDS_KEY), false);
});

for (const unknown of [true, false]) {
  test('B17: a restarted drain only retries a definitive failure, unknown=' + unknown, async () => {
    const f = drainFixture();
    seedToggles([f.one]);
    const drain = drainPendingWidgetTodoToggles({}, f.model);
    await f.started;
    f.finish.reject(Object.assign(new HttpFailure(503), { resultUnknown: unknown }));
    assert.equal(await drain, 0);
    assert.deepEqual(queued(), [f.one]);
    f.switchTo('a');
    assert.equal(await drainPendingWidgetTodoToggles({}, f.model), unknown ? 0 : 1);
    assert.equal(f.writes.length, unknown ? 1 : 2);
    assert.deepEqual(queued(), unknown ? [f.one] : []);
  });
}

test('B17: a newly clicked toggle survives cleanup even after a backwards clock adjustment', async () => {
  const f = drainFixture();
  seedToggles([f.one]);
  const draining = drainPendingWidgetTodoToggles({}, f.model);
  await f.started;
  const recent = { ...f.one, queuedAt: f.one.queuedAt - 1 };
  seedToggles([recent]);
  f.finish.resolve();
  assert.equal(await draining, 1);
  assert.deepEqual(queued(), [recent]);
});

test('B17: a confirmed operation survives an interrupted widget cleanup and is not sent twice after restart', async () => {
  const f = drainFixture();
  seedToggles([f.one]);
  const update = storeUpdateImpl;
  let interrupted = false;
  globalThis.__fsTestHooks.setStoreUpdate((ctx, keys, mutator) => update(ctx, keys, current => {
    const out = mutator(current);
    if (!interrupted && out.writes[WIDGET_STORE_PENDING_TOGGLES_KEY] === '[]') {
      interrupted = true;
      throw new Error('sqlite_busy');
    }
    return out;
  }));
  f.finish.resolve();
  await drainPendingWidgetTodoToggles({}, f.model);
  assert.equal(interrupted, true);
  assert.deepEqual(queued(), [f.one]);
  f.switchTo('a'); // Rebuild HubRepository and MutationStore from the same durable records.
  await drainPendingWidgetTodoToggles({}, f.model);
  assert.equal(f.writes.length, 1, 'the local receipt must settle the pending WAL entry without a new PATCH');
  assert.deepEqual(queued(), []);
  assert.equal(f.model.error, 'sqlite_busy');
});

const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { WIDGET_STORE_FORM_NAMES_KEY, toCardFormBindingObject, updateWidgetCardsBackgroundMeta } =
  await import('../entry/src/main/ets/core/WidgetCards.ts');
const { parseCardUri, widgetRouteParams } = await import('../entry/src/main/ets/core/CardRoutes.ts');

function registerCard(name) {
  state.storeData.set('widget_form_ids', JSON.stringify(['card-1']));
  state.storeData.set(WIDGET_STORE_FORM_NAMES_KEY, JSON.stringify({ 'card-1': name }));
}

// Execute the actual ArkUI tap handler with the binding delivered to FormKit.
function tapPulseCard(binding, method = 'openTopAgent') {
  const source = readFileSync(new URL('../entry/src/main/ets/widget/pages/AgentsPulseWidget.ets', import.meta.url), 'utf8');
  const handlers = source.slice(source.indexOf('  private isCompact('), source.indexOf('  private triggerRefresh('));
  const body = stripTypeScriptTypes('class Pulse {\n' + handlers + '\n}');
  let action;
  const Pulse = Function('widgetRouteParams', 'postCardAction', body + '\nreturn Pulse;')(
    widgetRouteParams, (_card, event) => { action = event; });
  Object.assign(new Pulse(), binding)[method]();
  assert.equal(action?.action, 'router');
  const route = parseCardUri(action.params.personaCardUri, 'widget');
  assert.ok(route, 'the device receiver must accept the published card route');
  return [route.dest, route.profile, route.manager, route.machine, route.session];
}

function pulseFixture(kind, foreignManager = 'team') {
  globalThis.__fsTestHooks.reset();
  registerCard('AgentsPulseWidget');
  const model = makeMockModel('a', 'Local reminder');
  const row = (group, manager, status, extra) => {
    const data = { id: 'same-session', machine_id: 'same-machine', session_id: 'same-session',
      title: 'Agent ' + group, manager, status, ...extra };
    const session = ResourceRow.from(data, 'session');
    session.group = group;
    return session;
  };
  const local = row('a', 'personal', 'idle', {});
  const foreign = row('b', foreignManager, 'needs_you', {
    needs_you: true,
    ...(kind === 'swarm' ? { swarm: { present: true, active: true, working_count: 1, worker_count: 2 } } : {}),
    ...(kind === 'workers' ? { swarm_workers: [{ name: 'Worker', state: 'working' }] } : {})
  });
  model.profiles = [{ id: 'a' }, { id: 'b' }];
  model.sessions = [local];
  model.directoryReady = true;
  model.directorySessions = [local, foreign];
  model.agentsNeedsYouTotal = () => 1;
  return model;
}

for (const kind of ['agent', 'swarm', 'workers']) {
  test('B45 widget: ' + kind + ' tap uses the directory row owner even when the primary Hub has the same session ID', async () => {
    const model = pulseFixture(kind);
    await refreshWidgetFromModelNow({}, model);
    const binding = state.formUpdates.at(-1).binding;
    const expected = ['session', 'b', 'team', 'same-machine', 'same-session'];
    assert.deepEqual(tapPulseCard(binding), expected);
    assert.deepEqual(tapPulseCard(binding, 'openAgents').slice(0, 3), ['agents', 'a', 'personal']);
    const snapshot = parseWidgetCardsSnapshot(state.storeData.get(WIDGET_STORE_CARDS_KEY));
    assert.equal(snapshot.profileId, 'a', 'Todo and meeting cards must retain their own profile');
    assert.equal(snapshot.managerId, 'personal');
    const refreshed = updateWidgetCardsBackgroundMeta(snapshot, 0, 0, Date.now());
    assert.deepEqual(tapPulseCard(toCardFormBindingObject('AgentsPulseWidget', refreshed)), expected);
  });
}

test('B45 widget: a foreign row without a manager cannot borrow the primary manager', async () => {
  const model = pulseFixture('swarm', '');
  await refreshWidgetFromModelNow({}, model);
  assert.equal(tapPulseCard(state.formUpdates.at(-1).binding)[0], 'agents');
});

test('B45 widget: a single default Hub still opens its own session', async () => {
  const model = pulseFixture('agent');
  model.directoryReady = false;
  model.directorySessions = [];
  await refreshWidgetFromModelNow({}, model);
  assert.deepEqual(tapPulseCard(state.formUpdates.at(-1).binding),
    ['session', 'a', 'personal', 'same-machine', 'same-session']);
});

test('B45 widget: the only active Swarm outranks a primary Hub agent waiting for input', async () => {
  const model = pulseFixture('swarm');
  model.sessions[0].state = 'needs_you';
  await refreshWidgetFromModelNow({}, model);
  assert.deepEqual(tapPulseCard(state.formUpdates.at(-1).binding),
    ['session', 'b', 'team', 'same-machine', 'same-session']);
});

test('B45 widget: a persisted pre-owner Swarm never guesses the Hub, while legacy local agents still open', () => {
  const legacy = { version: 1, profileId: 'a', managerId: 'personal', topAgentMachine: 'mac', topAgentSession: 'local' };
  const tap = data => tapPulseCard(toCardFormBindingObject('AgentsPulseWidget', parseWidgetCardsSnapshot(JSON.stringify(data))));
  assert.deepEqual(tap(legacy), ['session', 'a', 'personal', 'mac', 'local']);
  assert.deepEqual(tap({ ...legacy, swarmActiveCount: 1, swarmMachine: 'mac', swarmSession: 'mixed' }).slice(0, 3),
    ['agents', 'a', 'personal']);
});

for (const mode of ['delayed', 'unavailable']) {
  test('B45 widget: a confirmed toggle stays checked when the authoritative list is ' + mode, async () => {
    const f = drainFixture();
    registerCard('TodosInteractiveWidget');
    const todo = { id: 'one', manager: 'personal', title: 'Buy milk', phase: 'working', done: false };
    f.model.todos = [ResourceRow.from(todo, 'todo')];
    seedToggles([f.one]);
    await refreshWidgetFromModelNow({}, f.model);
    const checks = () => state.formUpdates.map(({ binding }) => JSON.parse(binding.todosJson).find(t => t.id === 'one')?.done);
    assert.deepEqual(checks(), [true], 'the original FormKit toggle is visible during dispatch');
    const readStarted = Promise.withResolvers(), finishRead = Promise.withResolvers();
    const transport = f.model.repo().transport;
    const request = transport.request.bind(transport);
    transport.request = async (path, method, ...rest) => {
      if (method !== 'GET') return request(path, method, ...rest);
      readStarted.resolve(path);
      await finishRead.promise;
      if (mode === 'unavailable') throw new HttpFailure(503);
      return JSON.stringify({ tasks: [{ ...todo, title: 'Milk delivered', done: true, phase: 'done' }] });
    };
    const draining = drainPendingWidgetTodoToggles({}, f.model);
    await f.started;
    f.finish.resolve();
    const path = await readStarted.promise;
    assert.equal(path.split('?')[0], '/api/v1/tasks');
    await new Promise(resolve => setImmediate(resolve));
    const beforeRead = checks();
    finishRead.resolve();
    assert.equal(await draining, 1);
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(f.writes.length, 1);
    assert.deepEqual(queued(), [], 'a failed read must not turn an acknowledged PATCH back into an action');
    if (mode === 'delayed') assert.equal(f.model.todos[0].data().done, true);
    const snapshot = parseWidgetCardsSnapshot(state.storeData.get(WIDGET_STORE_CARDS_KEY));
    assert.ok(state.formUpdates.length >= 2);
    if (mode === 'delayed') assert.equal(snapshot.todos[0]?.title, 'Milk delivered');
    assert.deepEqual({ beforeRead, published: checks(), persisted: snapshot.todos[0]?.done,
      pending: state.formUpdates.at(-1).binding.pendingToggleCount }, {
      beforeRead: beforeRead.map(() => true), published: checks().map(() => true), persisted: true, pending: 0
    });
  });
}


test('B45 widget: a batch takes one authoritative read and keeps both Core completion receipts if offline', async () => {
  const f = drainFixture();
  registerCard('TodosInteractiveWidget');
  const first = ResourceRow.from({ id: 'one', manager: 'personal', title: 'Milk', state_revision: 3 }, 'todo');
  const second = ResourceRow.from({ id: 'two', manager: 'personal', title: 'Bread', status: 'done', phase: 'done',
    done_at: '2026-01-01T00:00:00Z', state_revision: 4 }, 'todo');
  f.model.todos = [first, second];
  f.model.resourceRows = [first, second];
  f.model.selected = second;
  seedToggles([f.one, { ...f.two, done: false }]);
  const calls = [];
  const transport = f.model.repo().transport;
  transport.request = async (path, method) => {
    calls.push(method);
    if (method === 'GET') throw new HttpFailure(503);
    const task = path.includes('/one?') ? { id: 'one', done_at: '2026-01-01T01:00:00Z', state_revision: 4 } :
      { id: 'two', reopened_at: '2026-01-01T02:00:00Z', state_revision: 5 };
    return JSON.stringify({ task: { ...task, manager: 'personal' } });
  };
  assert.equal(await drainPendingWidgetTodoToggles({}, f.model), 2);
  const published = JSON.parse(state.formUpdates.at(-1).binding.todosJson);
  assert.deepEqual(published.map(todo => [todo.id, todo.done]), [['two', false], ['one', true]]);
  assert.deepEqual(calls, ['PATCH', 'PATCH', 'GET']);
  assert.equal(f.model.todos[0].data().done_at, '2026-01-01T01:00:00Z');
  assert.equal(f.model.selected.data().state_revision, 5);
  assert.ok(!f.model.selected.data().done_at);
  assert.equal(f.model.resourceRows[1].data().done, false);
  assert.deepEqual(queued(), []);
});

test('B45 widget: only the active owner’s reminders are writable and an older receipt cannot overwrite its newer revision', async () => {
  const f = drainFixture();
  registerCard('TodosInteractiveWidget');
  const local = ResourceRow.from({ id: 'one', manager: 'personal', title: 'Local', state_revision: 9 }, 'todo');
  const team = ResourceRow.from({ id: 'one', manager: 'team', title: 'Other manager' }, 'todo');
  const remote = ResourceRow.from({ id: 'one', manager: 'personal', title: 'Other Hub' }, 'todo');
  remote.group = 'b';
  f.model.todos = [team, remote, local];
  seedToggles([f.one]);
  f.model.repo().transport.request = async (path, method) => {
    if (method === 'GET') throw new HttpFailure(503);
    return JSON.stringify({ task: { id: 'one', manager: 'personal', state_revision: 8, done_at: '2026-01-01T01:00:00Z' } });
  };
  assert.equal(await drainPendingWidgetTodoToggles({}, f.model), 1);
  assert.deepEqual(JSON.parse(state.formUpdates.at(-1).binding.todosJson).map(todo => [todo.title, todo.done]), [['Local', false]]);
  assert.deepEqual(f.model.todos, [team, remote, local]);
  assert.deepEqual(queued(), []);
});

test('B45 widget: a slow list read cannot block a later uncheck or publish over it', async () => {
  const f = drainFixture();
  registerCard('TodosInteractiveWidget');
  const todo = { id: 'one', title: 'Milk', manager: 'personal' };
  f.model.todos = [ResourceRow.from(todo, 'todo')];
  seedToggles([f.one]);
  const started = Promise.withResolvers(), release = Promise.withResolvers();
  const writes = [];
  let reads = 0;
  f.model.repo().transport.request = async (path, method, body) => {
    if (method !== 'GET') {
      writes.push(JSON.parse(body).done);
      return JSON.stringify({ ok: true });
    }
    if (++reads === 1) {
      started.resolve();
      await release.promise;
      return JSON.stringify({ tasks: [{ ...todo, phase: 'done', done_at: '2026-01-01T01:00:00Z' }] });
    }
    return JSON.stringify({ tasks: [{ ...todo, phase: 'idle' }] });
  };
  const first = drainPendingWidgetTodoToggles({}, f.model);
  await started.promise;
  await new Promise(resolve => setImmediate(resolve));
  seedToggles([{ ...f.one, done: false, queuedAt: f.one.queuedAt + 10 }]);
  const second = drainPendingWidgetTodoToggles({}, f.model);
  await new Promise(resolve => setImmediate(resolve));
  const writesBeforeRelease = writes.slice();
  release.resolve();
  assert.deepEqual(await Promise.all([first, second]), [1, 1]);
  assert.deepEqual(writesBeforeRelease, [true, false]);
  assert.deepEqual(state.formUpdates.map(update => JSON.parse(update.binding.todosJson)[0].done), [true, false]);
  assert.deepEqual(queued(), []);
});

test('B45 widget: clearing a form during PATCH retires its publication even before the model changes owner', async () => {
  const f = drainFixture();
  registerCard('TodosInteractiveWidget');
  f.model.todos = [ResourceRow.from({ id: 'one', title: 'Former profile', manager: 'personal' }, 'todo')];
  seedToggles([f.one]);
  const drain = drainPendingWidgetTodoToggles({}, f.model);
  await f.started;
  await clearWidgetSnapshot({}, 'a');
  f.finish.resolve();
  assert.equal(await drain, 1);
  assert.deepEqual(queued(), []);
  assert.equal(parseWidgetCardsSnapshot(state.storeData.get(WIDGET_STORE_CARDS_KEY)).profileId, '');
  assert.deepEqual(state.formUpdates.map(update => update.binding.profileId), ['']);
});

for (const stage of ['after_claim', 'during_mutations_begin']) {
  test('B45 widget: clearWidgetSnapshot ' + stage + ' aborts stale todo PATCH while connection stays valid', async () => {
    const f = drainFixture();
    seedToggles([f.one]);
    let cleared = false;
    if (stage === 'after_claim') {
      const baseUpdate = storeUpdateImpl;
      globalThis.__fsTestHooks.setStoreUpdate(async (ctx, keys, mutator) => {
        const res = await baseUpdate(ctx, keys, mutator);
        if (!cleared && keys.includes('widget_toggle_operations_v1')) {
          cleared = true;
          await clearWidgetSnapshot({}, 'a');
        }
        return res;
      });
    } else {
      const mutations = f.model.repo().mutations;
      const baseBegin = mutations.begin.bind(mutations);
      mutations.begin = async (...args) => {
        const rec = await baseBegin(...args);
        if (!cleared) {
          cleared = true;
          await clearWidgetSnapshot({}, 'a');
        }
        return rec;
      };
    }
    f.finish.resolve();
    const applied = await drainPendingWidgetTodoToggles({}, f.model);
    assert.equal(cleared, true);
    assert.equal(applied, 0);
    assert.deepEqual(f.writes, [], 'clearWidgetSnapshot before wire dispatch must abort stale todo PATCH');
  });
}
