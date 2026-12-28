import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const mockState = {
  kv: new Map(),
  formUpdates: [],
  mutationRows: new Map()
};

globalThis.__wsToggleScope = mockState;

const stubs = new Map([
  ['@kit.BackgroundTasksKit', `
    export class WorkSchedulerExtensionAbility {}
    export const workScheduler = { stopWork() {} };
  `],
  ['@kit.FormKit', `
    export const formBindingData = { createFormBindingData: (o) => o };
    export const formProvider = {
      async updateForm(formId, data) {
        globalThis.__wsToggleScope.formUpdates.push({ formId, data });
      }
    };
  `],
  ['../platform/LocalStore', `
    export class LocalStore {
      async open() {}
      async keys(prefix, filter) {
        const out = [];
        for (const [k, v] of globalThis.__wsToggleScope.mutationRows.entries()) {
          if (k.startsWith(prefix) && (!filter || v.includes(filter))) out.push(k);
        }
        return out;
      }
      async get(key) { return globalThis.__wsToggleScope.mutationRows.get(key) || ''; }
      async close() {}
    }
  `],
  ['../platform/WidgetSharedStore', `
    const s = globalThis.__wsToggleScope;
    export const widgetSharedStore = {
      async get(_ctx, key) { return s.kv.get(key) || ''; },
      async update(_ctx, readKeys, mutator) {
        const current = {};
        for (const k of readKeys) current[k] = s.kv.get(k) || '';
        const mut = mutator(current);
        for (const [k, v] of Object.entries(mut.writes || {})) s.kv.set(k, v);
        return mut.result;
      }
    };
  `]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'ws-scope-stub:' + specifier, shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL && !context.parentURL.startsWith('ws-scope-stub:')) {
      for (const ext of ['.ets', '.ts']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('ws-scope-stub:')) {
      return { format: 'module', shortCircuit: true, source: stubs.get(url.slice('ws-scope-stub:'.length)) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const {
  WIDGET_PENDING_TOGGLE_TTL_MS,
  WIDGET_STORE_CARDS_KEY,
  WIDGET_STORE_FORM_DIMS_KEY,
  WIDGET_STORE_FORM_IDS_KEY,
  WIDGET_STORE_FORM_NAMES_KEY,
  WIDGET_STORE_PENDING_TOGGLES_KEY,
  WIDGET_STORE_RECONCILE_FLAG_KEY,
  WIDGET_STORE_SNAPSHOT_KEY,
  buildWidgetCardsSnapshot,
  parseWidgetCardsSnapshot,
  serializePendingTodoToggles,
  serializeWidgetCardsSnapshot
} = await import('../entry/src/main/ets/core/WidgetCards.ts');
const {
  WIDGET_STORE_BG_HEALTH_KEY,
  parseWorkSchedulerHealth,
  recordWorkSchedulerOutcome,
  serializeWorkSchedulerHealth
} = await import('../entry/src/main/ets/core/WorkSchedulerPolicy.ts');
const { default: PersonaWorkSchedulerAbility } =
  await import('../entry/src/main/ets/workscheduler/PersonaWorkSchedulerAbility.ets');

function resetMock() {
  mockState.kv.clear();
  mockState.formUpdates.length = 0;
  mockState.mutationRows.clear();
}

test('WorkScheduler does not leak another Hub/manager pending todo toggles into active widget pendingToggleCount or bypass cooldown', async (t) => {
  resetMock();
  const now = 1_800_000_000_000;
  t.mock.timers.enable({ apis: ['Date'], now });

  const hubBSnap = buildWidgetCardsSnapshot({
    profileId: 'hub-b',
    managerId: 'mgr-b',
    demoMode: false,
    nowMs: now - 60_000
  });
  const foreignAndDemoToggles = [
    { todoId: 't-a1', done: true, queuedAt: now - 30_000, profileId: 'hub-a', managerId: 'mgr-a', demoMode: false },
    { todoId: 't-b-other-mgr', done: true, queuedAt: now - 20_000, profileId: 'hub-b', managerId: 'mgr-other', demoMode: false },
    { todoId: 't-demo', done: true, queuedAt: now - 10_000, profileId: 'demo', managerId: 'demo', demoMode: true }
  ];
  const recentHealth = recordWorkSchedulerOutcome(parseWorkSchedulerHealth(''), {
    nowMs: now - 60_000,
    ok: true,
    refreshedForms: 1,
    pendingDelivery: false
  });

  mockState.kv.set(WIDGET_STORE_CARDS_KEY, serializeWidgetCardsSnapshot(hubBSnap));
  mockState.kv.set(WIDGET_STORE_SNAPSHOT_KEY, JSON.stringify({ openTodos: 0 }));
  mockState.kv.set(WIDGET_STORE_PENDING_TOGGLES_KEY, serializePendingTodoToggles(foreignAndDemoToggles));
  mockState.kv.set(WIDGET_STORE_FORM_IDS_KEY, JSON.stringify(['form-todos']));
  mockState.kv.set(WIDGET_STORE_FORM_DIMS_KEY, JSON.stringify({ 'form-todos': '2*4' }));
  mockState.kv.set(WIDGET_STORE_FORM_NAMES_KEY, JSON.stringify({ 'form-todos': 'TodosInteractiveWidget' }));
  mockState.kv.set(WIDGET_STORE_BG_HEALTH_KEY, serializeWorkSchedulerHealth(recentHealth));

  const ability = new PersonaWorkSchedulerAbility();
  ability.context = { applicationInfo: { name: 'com.example.persona' } };

  // Within 10-minute cooldown, foreign-Hub toggles must NOT bypass cooldown or flag reconcile for Hub B.
  assert.equal(await ability.runBackgroundMaintenance(), 0, 'foreign-Hub toggles must not bypass active Hub cooldown');
  assert.equal(mockState.kv.get(WIDGET_STORE_RECONCILE_FLAG_KEY) || '', '');

  // After cooldown elapses, Hub B's refreshed widget must still report pendingToggleCount === 0.
  t.mock.timers.tick(15 * 60_000);
  assert.equal(await ability.runBackgroundMaintenance(), 1);
  assert.equal(mockState.formUpdates.length, 1);
  assert.equal(
    mockState.formUpdates[0].data.pendingToggleCount,
    0,
    'active Hub B TodosInteractiveWidget must not display Hub A/other-manager/demo pendingToggleCount'
  );
  const storedCards = parseWidgetCardsSnapshot(mockState.kv.get(WIDGET_STORE_CARDS_KEY));
  assert.equal(storedCards.pendingToggleCount, 0);
  assert.equal(mockState.kv.get(WIDGET_STORE_RECONCILE_FLAG_KEY) || '', '');
});

test('WorkScheduler ignores expired pending todo toggles (>24h TTL) for pendingToggleCount, reconcile flag, and cooldown', async (t) => {
  resetMock();
  const now = 1_800_000_000_000;
  t.mock.timers.enable({ apis: ['Date'], now });

  const snap = buildWidgetCardsSnapshot({
    profileId: 'hub-1',
    managerId: 'mgr-1',
    demoMode: false,
    nowMs: now - 60_000
  });
  const expiredToggle = [
    {
      todoId: 't-expired',
      done: true,
      queuedAt: now - WIDGET_PENDING_TOGGLE_TTL_MS - 60_000,
      profileId: 'hub-1',
      managerId: 'mgr-1',
      demoMode: false
    }
  ];
  const recentHealth = recordWorkSchedulerOutcome(parseWorkSchedulerHealth(''), {
    nowMs: now - 60_000,
    ok: true,
    refreshedForms: 1,
    pendingDelivery: false
  });

  mockState.kv.set(WIDGET_STORE_CARDS_KEY, serializeWidgetCardsSnapshot(snap));
  mockState.kv.set(WIDGET_STORE_SNAPSHOT_KEY, JSON.stringify({ openTodos: 0 }));
  mockState.kv.set(WIDGET_STORE_PENDING_TOGGLES_KEY, serializePendingTodoToggles(expiredToggle));
  mockState.kv.set(WIDGET_STORE_FORM_IDS_KEY, JSON.stringify(['form-todos']));
  mockState.kv.set(WIDGET_STORE_FORM_DIMS_KEY, JSON.stringify({ 'form-todos': '2*4' }));
  mockState.kv.set(WIDGET_STORE_FORM_NAMES_KEY, JSON.stringify({ 'form-todos': 'TodosInteractiveWidget' }));
  mockState.kv.set(WIDGET_STORE_BG_HEALTH_KEY, serializeWorkSchedulerHealth(recentHealth));

  const ability = new PersonaWorkSchedulerAbility();
  ability.context = { applicationInfo: { name: 'com.example.persona' } };

  assert.equal(await ability.runBackgroundMaintenance(), 0, 'expired (>24h) toggle must not permanently bypass cooldown');

  t.mock.timers.tick(15 * 60_000);
  assert.equal(await ability.runBackgroundMaintenance(), 1);
  assert.equal(mockState.formUpdates[0].data.pendingToggleCount, 0, 'expired toggle must not show stuck pendingToggleCount');
  assert.equal(mockState.kv.get(WIDGET_STORE_RECONCILE_FLAG_KEY) || '', '', 'expired toggle must not flag reconcile');
});

test('WorkScheduler still counts fresh active-scope pending todo toggles and bypasses cooldown', async (t) => {
  resetMock();
  const now = 1_800_000_000_000;
  t.mock.timers.enable({ apis: ['Date'], now });

  const snap = buildWidgetCardsSnapshot({
    profileId: 'hub-1',
    managerId: 'mgr-1',
    demoMode: false,
    nowMs: now - 60_000
  });
  const toggles = [
    { todoId: 't-active', done: true, queuedAt: now - 30_000, profileId: 'hub-1', managerId: 'mgr-1', demoMode: false },
    { todoId: 't-other', done: true, queuedAt: now - 30_000, profileId: 'hub-2', managerId: 'mgr-2', demoMode: false }
  ];
  const recentHealth = recordWorkSchedulerOutcome(parseWorkSchedulerHealth(''), {
    nowMs: now - 60_000,
    ok: true,
    refreshedForms: 1,
    pendingDelivery: false
  });

  mockState.kv.set(WIDGET_STORE_CARDS_KEY, serializeWidgetCardsSnapshot(snap));
  mockState.kv.set(WIDGET_STORE_SNAPSHOT_KEY, JSON.stringify({ openTodos: 0 }));
  mockState.kv.set(WIDGET_STORE_PENDING_TOGGLES_KEY, serializePendingTodoToggles(toggles));
  mockState.kv.set(WIDGET_STORE_FORM_IDS_KEY, JSON.stringify(['form-todos']));
  mockState.kv.set(WIDGET_STORE_FORM_DIMS_KEY, JSON.stringify({ 'form-todos': '2*4' }));
  mockState.kv.set(WIDGET_STORE_FORM_NAMES_KEY, JSON.stringify({ 'form-todos': 'TodosInteractiveWidget' }));
  mockState.kv.set(WIDGET_STORE_BG_HEALTH_KEY, serializeWorkSchedulerHealth(recentHealth));

  const ability = new PersonaWorkSchedulerAbility();
  ability.context = { applicationInfo: { name: 'com.example.persona' } };

  assert.equal(await ability.runBackgroundMaintenance(), 1, 'fresh active-scope toggle must bypass cooldown');
  assert.equal(mockState.formUpdates[0].data.pendingToggleCount, 1, 'only active-scope non-expired toggle should be counted');
  const flag = JSON.parse(mockState.kv.get(WIDGET_STORE_RECONCILE_FLAG_KEY));
  assert.equal(flag.pendingCount, 1);
  assert.equal(flag.reason, 'pending_widget_toggles');
});
