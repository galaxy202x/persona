import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const state = {
  canIUseMap: new Map(),
  systemEnabled: true,
  isLiveViewEnabledCalls: 0,
  startedViews: [],
  layoutTypeObj: { LAYOUT_TYPE_DEFAULT: -1, LAYOUT_TYPE_PROGRESS: 3, LAYOUT_TYPE_PICKUP: 4, LAYOUT_TYPE_CUSTOM: 100 },
  widgetStore: new Map(),
  formUpdates: [],
  formErrorById: new Map(),
  formSyncThrowById: new Map(),
  createdSubWindows: [],
  destroyedSubWindows: []
};
globalThis.__wave09Test = state;

globalThis.canIUse = (cap) => {
  if (state.canIUseMap.has(cap)) return state.canIUseMap.get(cap);
  return true;
};

if (typeof globalThis.LocalStorage !== 'function') {
  globalThis.LocalStorage = class MockLocalStorage {
    constructor() { this.map = new Map(); }
    get(k) { return this.map.get(k); }
    set(k, v) { this.map.set(k, v); }
    setOrCreate(k, v) { this.map.set(k, v); }
  };
}

const stubs = new Map([
  ['@kit.LiveViewKit', `
    const s = globalThis.__wave09Test;
    export const liveViewManager = {
      get LayoutType() { return s.layoutTypeObj; },
      ExtensionType: { EXTENSION_TYPE_CAPSULE_TEXT: 2 },
      LineType: { LINE_TYPE_NORMAL_SOLID_LINE: 1 },
      IndicatorType: { INDICATOR_TYPE_UNDISPLAYED: 0 },
      CapsuleType: { CAPSULE_TYPE_TEXT: 1, CAPSULE_TYPE_TIMER: 2, CAPSULE_TYPE_PROGRESS: 3 },
      LifeCycleMode: { STOP_BY_APP: 0, AUTO_STOP_WHEN_APP_TERMINATE: 1 },
      async isLiveViewEnabled() { s.isLiveViewEnabledCalls++; return s.systemEnabled; },
      async startLiveView(view) { s.startedViews.push(view); return { resultCode: 0, message: 'ok' }; },
      async updateLiveView(view) { s.startedViews.push(view); return { resultCode: 0, message: 'ok' }; },
      async stopLiveView(view) { return { resultCode: 0, message: 'ok' }; }
    };
  `],
  ['@kit.AbilityKit', `
    export const common = {};
    export class Want {}
    export const abilityAccessCtrl = { createAtManager() { return { requestPermissionsFromUser: async () => ({ authResults: [0] }) }; } };
    export const bundleManager = {
      BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 },
      getBundleInfoForSelfSync() { return { name: 'com.example.persona.harmony' }; }
    };
    export const wantAgent = {
      OperationType: { START_ABILITY: 1 },
      WantAgentFlags: { UPDATE_PRESENT_FLAG: 1 },
      async getWantAgent(info) { return info; }
    };
  `],
  ['@kit.ArkUI', `
    export const display = { getDefaultDisplaySync: () => ({ width: 2560, height: 1600, densityPixels: 2 }) };
    export const floatView = {
      FloatViewTemplateType: { ROUNDED_RECTANGLE: 0 },
      FloatViewState: { STARTED: 1, HIDDEN: 2, STOPPED: 3, IN_SIDEBAR: 4, IN_FLOATING_BALL: 5, ERROR: 6 },
      isFloatViewEnabled: () => false
    };
    export const window = {};
  `],
  ['@kit.BasicServicesKit', `export const deviceInfo = { deviceType: 'tablet' };`],
  ['@kit.FormKit', `
    const s = globalThis.__wave09Test;
    export class FormExtensionAbility { constructor() { this.context = {}; } }
    export const formInfo = {
      FormDimension: { Dimension_2_2: 2, Dimension_2_4: 3, Dimension_4_4: 4 },
      FormParam: { IDENTITY_KEY: 'ohos.extra.param.key.form_identity', DIMENSION_KEY: 'ohos.extra.param.key.form_dimension', NAME_KEY: 'ohos.extra.param.key.form_name' }
    };
    export const formBindingData = { createFormBindingData: (payload) => payload };
    export const formProvider = {
      updateForm(formId, binding) {
        const syncCode = s.formSyncThrowById.get(formId);
        if (syncCode) {
          const err = new Error('sync form error');
          err.code = syncCode;
          throw err;
        }
        const code = s.formErrorById.get(formId);
        if (code) {
          const err = new Error('form error');
          err.code = code;
          return Promise.reject(err);
        }
        s.formUpdates.push({ formId, binding });
        return Promise.resolve();
      }
    };
  `],
  ['@ohos.wantAgent', 'export {};'],
  ['../design/Strings', 'export function tr(k) { return k; }'],
  ['../platform/WidgetSharedStore', `
    const s = globalThis.__wave09Test;
    export const widgetSharedStore = {
      async get(_ctx, key) { return s.widgetStore.get(key) || ''; },
      async getMany(_ctx, keys) {
        const out = {};
        for (const k of keys) out[k] = s.widgetStore.get(k) || '';
        return out;
      },
      async update(_ctx, readKeys, mutator) {
        const cur = {};
        for (const k of readKeys) cur[k] = s.widgetStore.get(k) || '';
        const out = mutator(cur);
        for (const [k, v] of Object.entries(out.writes || {})) s.widgetStore.set(k, v);
        return out.result;
      },
      readSyncMirror(_ctx, key) { return s.widgetStore.get(key) || ''; }
    };
  `],
  ['./WidgetSharedStore', `
    const s = globalThis.__wave09Test;
    export const widgetSharedStore = {
      async get(_ctx, key) { return s.widgetStore.get(key) || ''; },
      async getMany(_ctx, keys) {
        const out = {};
        for (const k of keys) out[k] = s.widgetStore.get(k) || '';
        return out;
      },
      async update(_ctx, readKeys, mutator) {
        const cur = {};
        for (const k of readKeys) cur[k] = s.widgetStore.get(k) || '';
        const out = mutator(cur);
        for (const [k, v] of Object.entries(out.writes || {})) s.widgetStore.set(k, v);
        return out.result;
      },
      readSyncMirror(_ctx, key) { return s.widgetStore.get(key) || ''; }
    };
  `]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: 'w09-stub:' + specifier, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('w09-stub:')) {
      return { format: 'module', shortCircuit: true, source: stubs.get(url.slice('w09-stub:'.length)) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const {
  WIDGET_STORE_CARDS_KEY,
  WIDGET_STORE_FORM_DIMS_KEY,
  WIDGET_STORE_FORM_IDS_KEY,
  WIDGET_STORE_FORM_NAMES_KEY,
  WIDGET_STORE_SNAPSHOT_KEY,
  applyOptimisticTodoToggle,
  buildWidgetCardsSnapshot,
  defaultWidgetCardsSnapshot,
  parseFormIds,
  parseWidgetCardsSnapshot,
  serializeWidgetCardsSnapshot,
  toOverviewWidgetBindingObject
} = await import('../entry/src/main/ets/core/WidgetCards.ts');
const { serializeWidgetSnapshot, buildWidgetSnapshot } = await import('../entry/src/main/ets/core/WidgetSnapshot.ts');
const { NativeLiveView } = await import('../entry/src/main/ets/platform/NativeLiveView.ets');
const {
  buildWidgetCardsSnapshotFromModel,
  buildWidgetSnapshotFromModel
} = await import('../entry/src/main/ets/platform/NativeFormSync.ets');
const { NativeFloatWindow } = await import('../entry/src/main/ets/platform/NativeFloatWindow.ets');
const { default: PersonaFormAbility } = await import('../entry/src/main/ets/formability/PersonaFormAbility.ets');

function makeRow(id, title, machine, session, rawObj, overrides = {}) {
  return {
    id,
    title,
    kind: 'session',
    group: 'hub-1',
    manager: 'mgr-1',
    machine,
    session,
    state: rawObj.status || 'working',
    detail: '',
    data: () => rawObj,
    ...overrides
  };
}

test('WidgetCards: applyOptimisticTodoToggle preserves upcomingMeetings for later rollover', () => {
  const now = 1_700_000_000_000;
  const snap = buildWidgetCardsSnapshot({
    profileId: 'hub-1',
    managerId: 'mgr-1',
    todos: [{ id: 'todo-1', title: 'Review PR', done: false, urgent: false, dueDate: '', dueAt: '', stage: '', state: 'open' }],
    meetings: [
      { id: 'mtg-1', title: 'Standup', provider: 'Feishu', startMs: now + 60_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'mtg-2', title: 'Design Sync', provider: 'Zoom', startMs: now + 3_600_000, endMs: now + 5_400_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ],
    nowMs: now,
    updatedAt: now
  });
  assert.equal(snap.upcomingMeetings.length, 2);
  const res = applyOptimisticTodoToggle(snap, [], 'todo-1', now + 5_000);
  assert.equal(res.changed, true);
  assert.equal(res.snapshot.upcomingMeetings.length, 2);
  assert.deepEqual(res.snapshot.upcomingMeetings.map((m) => m.id), ['mtg-1', 'mtg-2']);
});

test('NativeLiveView: guards missing LiveViewService capability, missing LayoutType across custom/progress/pickup, and hidden_by_directory rows', async () => {
  state.canIUseMap.clear();
  state.isLiveViewEnabledCalls = 0;
  state.startedViews = [];
  state.systemEnabled = true;

  const lv = new NativeLiveView();
  lv.enabled = true;
  state.canIUseMap.set('SystemCapability.LiveView.LiveViewService', false);
  const supported = await lv.refreshSystemState();
  assert.equal(supported, false);
  assert.equal(state.isLiveViewEnabledCalls, 0);

  state.canIUseMap.set('SystemCapability.LiveView.LiveViewService', true);
  state.layoutTypeObj = undefined;
  try {
    const visibleRow = makeRow('s-1', 'Visible task', 'm-1', 's-1', { status: 'working', working: true });
    const hiddenRow = makeRow('s-2', 'Hidden task', 'm-1', 's-2', { status: 'needs_you', needs_you: true, hidden_by_directory: true });
    const model = {
      profile: { id: 'hub-1', manager: 'mgr-1' },
      directoryReady: true,
      directorySessions: [visibleRow, hiddenRow],
      sessions: [visibleRow, hiddenRow],
      machineName: () => 'Studio',
      assistantReplyWorking: () => false
    };
    await lv.syncFromModel(model, 1_700_000_000_000);
    assert.equal(lv.currentState.needsYou, 0);
    assert.equal(lv.currentState.working, 1);
    assert.equal(lv.statusCode, '');
    assert.equal(state.startedViews.length, 1);
    assert.equal(state.startedViews[0].liveViewData.primary.layoutData, undefined);

    // Explicitly verify progress (working/background), pickup (needs_you), and custom card modes survive undefined LayoutType.
    lv.customCardEnabled = true;
    for (const phase of ['working', 'background', 'needs_you']) {
      const ok = await lv.publishSample(phase, 1_700_000_010_000);
      assert.equal(ok, true, `publishSample(${phase}) must succeed when LayoutType is undefined`);
      assert.equal(lv.statusCode, '', `publishSample(${phase}) must not set error statusCode`);
      const published = state.startedViews[state.startedViews.length - 1];
      assert.equal(published.liveViewData.primary.layoutData, undefined);
    }
  } finally {
    state.layoutTypeObj = { LAYOUT_TYPE_DEFAULT: -1, LAYOUT_TYPE_PROGRESS: 3, LAYOUT_TYPE_PICKUP: 4, LAYOUT_TYPE_CUSTOM: 100 };
  }
});

test('NativeFormSync: filters hidden_by_directory sessions from widget snapshots, cards, and selected-session fallback', () => {
  const visibleRow = makeRow('s-1', 'Active', 'm-1', 's-1', { status: 'working', working: true });
  const hiddenRow = makeRow('s-2', 'Hidden Secret', 'm-1', 's-2', { status: 'needs_you', needs_you: true, hidden_by_directory: true });
  const model = {
    profile: { id: 'hub-1', manager: 'mgr-1' },
    demo: false,
    directoryReady: true,
    directorySessions: [visibleRow, hiddenRow],
    sessions: [visibleRow, hiddenRow],
    todos: [],
    machines: [],
    messages: [],
    unresolvedWrites: [],
    selected: { title: '' },
    todayTokens: 0,
    widgetMeetingsScope: '',
    widgetMeetings: []
  };
  const snap = buildWidgetSnapshotFromModel(model);
  assert.equal(snap.needsYouCount, 0);
  assert.equal(snap.workingCount, 1);

  const cards = buildWidgetCardsSnapshotFromModel(model);
  assert.equal(cards.needsYouCount, 0);
  assert.equal(cards.workingCount, 1);
  assert.equal(cards.topAgentTitle, 'Active');

  // When only a hidden session exists and is currently selected, its title must not leak into legacy snapshot or overview binding.
  const hiddenSelectedModel = {
    ...model,
    directorySessions: [hiddenRow],
    sessions: [hiddenRow],
    selected: hiddenRow
  };
  const hiddenSnap = buildWidgetSnapshotFromModel(hiddenSelectedModel);
  assert.equal(hiddenSnap.needsYouCount, 0);
  assert.equal(hiddenSnap.workingCount, 0);
  assert.equal(hiddenSnap.topTitle, '');
  const overviewBinding = toOverviewWidgetBindingObject(hiddenSnap, defaultWidgetCardsSnapshot());
  assert.equal(overviewBinding['topTitle'], '');
});

test('NativeFloatWindow: cleans cached rows on close, failed open, and forgetProfile without evicting demo owner', async () => {
  const fw = new NativeFloatWindow();
  let failLoad = false;
  fw.setAdapterForTest({
    isSessionManagerAvailable: () => true,
    isFloatViewEnabled: () => false,
    getFloatViewLimits: () => undefined,
    requestFloatViewPermission: async () => true,
    createFloatView: async () => undefined,
    createSubWindow: async (_stage, name) => ({
      name,
      async loadContent() { if (failLoad) throw new Error('load boom'); },
      async resize() {},
      async moveWindowTo() {},
      async showWindow() {},
      async destroyWindow() { state.destroyedSubWindows.push(name); },
      onSubWindowClose() {},
      offSubWindowClose() {}
    }),
    getDisplayMetrics: () => ({ widthPx: 2560, heightPx: 1600, density: 2 }),
    getDeviceType: () => 'tablet',
    showMainWindow: async () => {}
  });
  fw.bindWindowStage({});

  const demoOwner = { profile: { id: '', manager: '' }, demo: true, connected: false, scope: () => 'demo', machines: [], directoryMachines: [], sessions: [], directorySessions: [] };
  const hubOwner = { profile: { id: 'hub-1', manager: 'mgr-1' }, demo: false, connected: true, scope: () => 'hub-1:mgr-1', machines: [], directoryMachines: [], sessions: [], directorySessions: [] };
  const row = makeRow('s-1', 'Code Task', 'm-1', 's-1', { status: 'working' });
  fw.registerOwner(demoOwner);

  assert.equal(await fw.openSubWindow({ kind: 'code', owner: hubOwner, row, windowWidthVp: 1280 }), true);
  assert.ok(fw.resolveDetachedRow('code', 'hub-1:mgr-1', 'm-1', 's-1'));
  await fw.closeSubWindow('code');
  assert.equal(fw.resolveDetachedRow('code', 'hub-1:mgr-1', 'm-1', 's-1'), undefined);

  failLoad = true;
  assert.equal(await fw.openSubWindow({ kind: 'code', owner: hubOwner, row, windowWidthVp: 1280 }), false);
  assert.equal(fw.resolveDetachedRow('code', 'hub-1:mgr-1', 'm-1', 's-1'), undefined);

  failLoad = false;
  assert.equal(await fw.openSubWindow({ kind: 'code', owner: hubOwner, row, windowWidthVp: 1280 }), true);
  await fw.forgetProfile('hub-1');
  assert.equal(fw.resolveOwner('demo', 'demo'), demoOwner);
  assert.equal(fw.resolveDetachedRow('code', 'hub-1:mgr-1', 'm-1', 's-1'), undefined);
});

test('PersonaFormAbility: prunes permanent FormKit errors on both async rejection (16501001) and synchronous throw (16501003) without aborting broadcast', async () => {
  const seedStore = (now) => {
    state.widgetStore.clear();
    state.formUpdates = [];
    state.formErrorById.clear();
    state.formSyncThrowById.clear();
    const cards = buildWidgetCardsSnapshot({
      profileId: 'hub-1',
      managerId: 'mgr-1',
      todos: [{ id: 'todo-1', title: 'Ship Wave 9', done: false, urgent: false, dueDate: '', dueAt: '', stage: '', state: 'open' }],
      updatedAt: now
    });
    state.widgetStore.set(WIDGET_STORE_CARDS_KEY, serializeWidgetCardsSnapshot(cards));
    state.widgetStore.set(WIDGET_STORE_SNAPSHOT_KEY, serializeWidgetSnapshot(buildWidgetSnapshot({ openTodos: 1, updatedAt: now })));
    state.widgetStore.set(WIDGET_STORE_FORM_IDS_KEY, JSON.stringify(['101', '102', '103']));
    state.widgetStore.set(WIDGET_STORE_FORM_DIMS_KEY, JSON.stringify({ '101': '2*4', '102': '2*4', '103': '2*4' }));
    state.widgetStore.set(WIDGET_STORE_FORM_NAMES_KEY, JSON.stringify({ '101': 'TodosInteractiveWidget', '102': 'PersonaWidgetCard', '103': 'PersonaWidgetCard' }));
  };

  // Case 1: async rejection 16501001 on 102, transient 16501002 on 103.
  seedStore(1_700_000_000_000);
  state.formErrorById.set('102', 16501001);
  state.formErrorById.set('103', 16501002);

  const ability = new PersonaFormAbility();
  ability.onFormEvent('101', JSON.stringify({ op: 'toggle_todo', todoId: 'todo-1' }));
  await new Promise((r) => setTimeout(r, 30));

  assert.deepEqual(parseFormIds(state.widgetStore.get(WIDGET_STORE_FORM_IDS_KEY) || ''), ['101', '103']);
  assert.equal(parseWidgetCardsSnapshot(state.widgetStore.get(WIDGET_STORE_CARDS_KEY)).todos[0].done, true);

  // Case 2: synchronous throw 16501003 on 102 must still prune 102 AND deliver updateForm to 103 (without double-pushing 101).
  seedStore(1_700_000_010_000);
  state.formSyncThrowById.set('102', 16501003);

  ability.onFormEvent('101', JSON.stringify({ op: 'toggle_todo', todoId: 'todo-1' }));
  await new Promise((r) => setTimeout(r, 30));

  assert.deepEqual(parseFormIds(state.widgetStore.get(WIDGET_STORE_FORM_IDS_KEY) || ''), ['101', '103']);
  assert.deepEqual(state.formUpdates.map((u) => u.formId), ['101', '103']);
});

test('Static guards: LiveFormCardPage, ShareSheetPage, AgentCardPage, PersonaAgentExtensionAbility, and Wave 21 silent catches', () => {
  const liveForm = readFileSync(new URL('../entry/src/main/ets/pages/LiveFormCardPage.ets', import.meta.url), 'utf8');
  assert.match(liveForm, /typeof host\.startAbilityByLiveForm !== 'function'/);
  assert.match(liveForm, /console\.warn\('cleanup:liveform_launch'/);
  assert.match(liveForm, /console\.warn\('cleanup:liveform_launch_async'/);

  const shareSheet = readFileSync(new URL('../entry/src/main/ets/pages/ShareSheetPage.ets', import.meta.url), 'utf8');
  assert.match(shareSheet, /catch \(_\) \{\s*if \(this\.alive && seq === this\.preFillSeq && runOcr\)/);

  const agentCard = readFileSync(new URL('../entry/src/main/ets/pages/AgentCardPage.ets', import.meta.url), 'utf8');
  const statusSlice = agentCard.slice(agentCard.indexOf('@Builder statusBody()'), agentCard.indexOf('@Builder approvalBody()'));
  const textSlice = agentCard.slice(agentCard.indexOf('@Builder textBody()'), agentCard.indexOf('build() {'));
  assert.ok(statusSlice.includes('this.feedbackMessage'));
  assert.ok(textSlice.includes('this.feedbackMessage'));

  const agentExt = readFileSync(new URL('../entry/src/main/ets/xiaoyi/agent/PersonaAgentExtensionAbility.ets', import.meta.url), 'utf8');
  assert.match(agentExt, /typeof data !== 'string' \|\| data\.length > 262144/);

  const wave21Checks = [
    ['../entry/src/main/ets/platform/ConfidentialVault.ets', ['wave21:confidential_vault_rollback_failed', 'wave21:confidential_vault_rotate_rollback_failed']],
    ['../entry/src/main/ets/platform/ShareHandoffStore.ets', ['wave21:share_handoff_lease_release_failed', 'wave21:share_handoff_purge_failed']],
    ['../entry/src/main/ets/platform/WidgetSharedStore.ets', ['wave21:widget_mirror_write_failed', 'wave21:widget_mirror_read_failed', 'wave21:widget_mirror_update_read_failed']],
    ['../entry/src/main/ets/models/DeviceFeatures.ets', ['wave21:permission_status_query_failed', 'wave21:voice_pref_persist_failed', 'wave21:device_tool_result_send_failed']],
    ['../entry/src/main/ets/platform/NativePhoneAlarms.ets', ['wave21:alarm_paused_read_failed', 'wave21:alarm_paused_persist_failed']],
    ['../entry/src/main/ets/platform/NativeHealthSync.ets', ['wave21:health_backing_remove_failed', 'wave21:health_workout_read_failed']],
    ['../entry/src/main/ets/models/ReviewCenterStore.ets', ['wave21:review_asset_download_failed']]
  ];
  for (const [relPath, tags] of wave21Checks) {
    const src = readFileSync(new URL(relPath, import.meta.url), 'utf8');
    for (const tag of tags) {
      assert.ok(src.includes(`console.warn('${tag}', typeof code === 'number' ? code : 0);`), `missing sanitized catch log ${tag} in ${relPath}`);
    }
  }
});
