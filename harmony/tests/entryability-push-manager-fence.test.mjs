import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const state = {
  ready: true,
  connected: true,
  profile: { id: 'hub-1', manager: '' },
  profiles: [{ id: 'hub-1', manager: '' }],
  fleetEvents: [],
  reconcileFlags: [],
  notifications: [],
  refreshes: 0,
  pushOnMessage: null
};
globalThis.__entryPushFenceTest = state;

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/EntryAbility.ets')) {
      for (const rel of [
        '../core/WireCompatibility',
        '../core/ContinuationState',
        '../core/XiaoYiRoutes',
        '../core/HomeShortcuts',
        '../core/ShareExtensionFlow',
        '../core/MeetingGuard',
        '../core/FleetLiveState',
        '../core/SessionRouteOwner',
        '../core/PushNotificationPolicy',
        '../core/NativeTemplates'
      ]) {
        if (specifier === rel) return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
      }
      if (specifier === '../models/Wire') return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
      return { url: 'epf:' + specifier, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('epf:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `const s = globalThis.__entryPushFenceTest;
          export const phoneTextSize = { attach() {}, refresh() {}, detach() {} };
          export const NavigationContext = { flushPendingSaves() {} };
          export const nativeTemplateStore = { load() {}, openPendingLink() {} };
          export const parseDebugMockHubLaunch = () => undefined;
          export const phonePasswordLogin = { receive() { return false; } };
          export const AbilityConstant = { OnContinueResult: { AGREE: 0, REJECT: 1 } };
          export const ConfigurationConstant = { ColorMode: { COLOR_MODE_LIGHT: 1, COLOR_MODE_DARK: 2, COLOR_MODE_NOT_SET: 0 } };
          export const Want = {}, common = {}, appMemoryOptimizer = {}, rpc = {}, window = {};
          export const nativeMemoryOptimizer = { handleMemoryLevel() {} };
          export const registerNativeCoreProjections = () => [];
          export const registerNativeCoreContinuity = () => true;
          export const registerNativeScreenVideoDecoder = () => {};
          export const clearNativeCoreCaches = () => {};
          export class UIAbility {
            context = { config: { fontSizeScale: 1 }, resourceManager: {}, getApplicationContext: () => ({ setColorMode() {} }) };
            callee = { on() {}, off() {} };
          }
          export const Strings = { bind() {}, refresh() {} };
          export const tr = (k) => k;
          export const XiaoYiRuntimeContext = { bind() {} };
          export const IntentSuggestionsService = { async clearAll() {}, scheduleStatusShare() {}, resetSchedule() {} };
          export const clearHomeShortcutsOnForget = async () => {};
          export const readCachedRecentChatShortcutsSync = () => [];
          export const syncHomeShortcutsFromModel = () => {};
          export const nativeHomeShortcuts = { async loadRecentChats() { return []; }, verifiedQuickRecordLaunch: () => false };
          export const cancelWorkSchedulerOnForget = async () => {};
          export const nativeWorkScheduler = {
            schedulePeriodicRefresh() { return true; },
            async scheduleAdaptiveRefresh() { return true; },
            cancelPeriodicRefresh() { return true; },
            async peekReconcileNeededOnResume() { return undefined; },
            async clearReconcileNeededOnResume() {},
            async flagReconcileNeededOnResume(_ctx, count, reason) { s.reconcileFlags.push({ count, reason }); }
          };
          export const nativeHandPreference = { async attach() {}, detach() {}, onBackground() {}, onForeground() {} };
          export const nativeReadAloud = { async shutdown() {} };
          export const nativeHarmonyShare = { suspend() {}, resume() {}, unregisterAll() {} };
          export const refreshWidgetFromModelNow = async () => {};
          export const drainPendingWidgetTodoToggles = async () => 0;
          export const prunePendingWidgetTogglesForHub = async () => {};
          export const claimPendingShareHandoff = async () => undefined;
          export const purgeShareHandoffsForHub = async () => {};
          export const clipboardOfferWatcher = { onBackground() {}, async onForeground() {} };
          export const documentScanBridge = { cancelActive() {} };
          export const ShareReceiver = { isShareWant() { return false; }, async parseWant() { return { hasContent: false }; } };
          export const nativeMeetingServices = { async initialize() {}, setRecordingEvent() {}, receive() {} };
          export const NOTIFICATION_ACTION = 'persona.notification.OPEN';
          export const nativeNotifications = { async refresh() {}, async reportMeetingStopFailure() {} };
          export const LIVE_VIEW_ACTION = 'persona.liveview.OPEN';
          export const LIVE_VIEW_BACKGROUND_GRACE_MS = 15000;
          export const nativeLiveView = {
            setBackgroundGraceMs() {},
            async startOrUpdateRecording() {},
            async stopRecording() {},
            async receiveFleetEvent(_c, fleet) { s.fleetEvents.push(fleet); },
            async stopNow() {}
          };
          export const DeviceFeatures = {};
          export const shouldSuspendBackgroundTransportAfterVoicePermission = () => false;
          export const deviceFeatures = { voiceActive: false, notifyConnectionReady() {}, isRequestingVoicePermission: () => false, async background() {}, async foreground() {}, async stopBackgroundVoiceIfCancelled() {} };
          export const UrgentCallCenter = {};
          export const urgentCallCenter = { hasActiveCall() { return false; }, async hangUp() {} };
          export const nativeVoipCall = { async cleanup() {} };
          export const NativeDictation = { cancelActive() {} };
          export const KnowledgeRecording = { hasActiveCapture() { return false; }, async backgroundAll() {}, async stopActiveCaptureById() { return false; } };
          export const toastCenter = { error() {}, info() {} };
          export const activeRecordingsStore = { configure() {}, async stopRecording() { return ''; } };
          export const NativeRecording = {};
          export const TranscriptModel = {};
          export const packTranscriptSnapshot = async () => '{}';
          export class HttpFailure extends Error {}
          export const HubTransport = { setSessionPathPreference() {} };
          export const nativeNetResilience = { subscribe() { return () => {}; }, start() {}, stop() {} };
          export const harmonyNetworkTelemetry = { onBackground() {}, onForeground() {} };
          export const nativeBackgroundContinuity = { initialize() {}, onTaskCancelled() { return () => {}; }, hasActiveMode() { return false; }, async acquireContinuousTask() { return false; }, async releaseContinuousTask() {}, async runWithSuspendDelay(_r, fn) { await fn(); }, async stopAll() {} };
          export const nativePushKit = {
            async initialize(_ability, cbs) { s.pushOnMessage = cbs?.onMessage || null; return true; },
            shutdown() { s.pushOnMessage = null; }
          };
          export const deviceLook = { async initialize() {}, async bind() {} };
          export const nativeEnvironment = { foreground: true, activePaneCount: 1, update() {}, bindWindow() {}, unbindWindow() {} };
          export const nativeDesktopStatusBar = { async initialize() { return false; }, setActionHandler() {}, async syncFromModel() {}, async refreshForLocaleOrLock() {}, async forgetProfile() {}, async shutdown() {} };
          export const nativeFloatWindow = { bindAbilityContext() {}, bindWindowStage() {}, unbindWindowStage() {}, setRestoreActionHandler() {}, updatePulseSummary() {}, syncFromModel() {}, async focusMainWindow() {}, async closeAllSubWindows() {}, async forgetProfile() {}, async shutdown() {} };
          export const AgentViewCore = {};
          export const nativeAgentViews = (x) => x;
          export const clearAgentListSortCaches = () => {};
          export const harmonyPerfMonitor = { markAbilityCreate() {}, markContentLoading() {}, onContentLoaded() {}, onModelReady() {}, markWindowStageCreate() {}, onMemoryLevel() {}, onBackground() {}, onForeground() {}, dispose() {} };
          export const ClientModel = { registerForgetHook() {}, registerStatusHook() {}, registerMemoryTrimHook() {}, registerActivePaneCountProvider() {}, registerModelSyncHook() {} };
          export const client = {
            get ready() { return s.ready; }, set ready(v) { s.ready = v; },
            get connected() { return s.connected; }, set connected(v) { s.connected = v; },
            get profile() { return s.profile; },
            get profiles() { return s.profiles; },
            demo: false, appearance: 0, language: 'default', error: '',
            sessions: [], directoryReady: false, directorySessions: [],
            async initialize() {}, activateForeground() {}, async foregrounded() {}, async background() {}, async shutdown() {},
            async openNotification(t) { s.notifications.push(t); },
            async refresh() { s.refreshes++; },
            openXiaoYiRoute() {}, reconcileWrites: async () => {}, queueContinuation() {}, setPushRouteRegistered() {}, handleNetworkResilienceEvent() {}, trimMemory() {},
            workspaceStatus() { return 'online'; }
          };`
      };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { default: EntryAbility } = await import('../entry/src/main/ets/entryability/EntryAbility.ets');
const turn = () => new Promise((resolve) => setTimeout(resolve, 10));

function reset(manager) {
  state.ready = true;
  state.connected = true;
  state.profile = { id: 'hub-1', manager };
  state.profiles = [state.profile];
  state.fleetEvents = [];
  state.reconcileFlags = [];
  state.notifications = [];
  state.refreshes = 0;
  state.pushOnMessage = null;
}

test('named-manager push is rejected when active profile is on the default empty manager', async () => {
  reset('');
  const ability = new EntryAbility();
  ability.onCreate({}, {});
  await turn();
  assert.equal(typeof state.pushOnMessage, 'function');

  // Cross-manager fleet event must not update the default manager LiveView.
  state.pushOnMessage({
    channel: 'IM',
    kind: 'fleet',
    profile: 'hub-1',
    manager: 'work-mgr',
    machine: '',
    session: '',
    fleet: { phase: 'working', working: 2 }
  });
  await turn();
  assert.equal(state.fleetEvents.length, 0, 'cross-manager fleet push must be ignored while on default manager');

  // Cross-manager foreground session push must not open or switch managers.
  state.pushOnMessage({
    channel: 'DEFAULT',
    kind: 'session_open',
    profile: 'hub-1',
    manager: 'work-mgr',
    machine: 'mac-1',
    session: 'sess-1',
    fleet: undefined
  });
  await turn();
  assert.equal(state.notifications.length, 0, 'cross-manager session push must not dispatch while on default manager');

  // Cross-manager background silent invalidation must not flag resume reconcile or refresh.
  ability.onBackground();
  state.pushOnMessage({
    channel: 'BACKGROUND',
    kind: 'meetings_updated',
    actionKind: 'silent_invalidate',
    invalidationScope: 'meetings',
    profile: 'hub-1',
    manager: 'work-mgr',
    machine: '',
    session: '',
    fleet: undefined
  });
  await turn();
  assert.equal(state.reconcileFlags.length, 0, 'cross-manager silent invalidation must not flag reconcile while on default manager');
  assert.equal(state.refreshes, 0);

  // Same-owner default-manager push (manager='') still succeeds.
  ability.onForeground();
  await turn();
  state.pushOnMessage({
    channel: 'DEFAULT',
    kind: 'session_open',
    profile: 'hub-1',
    manager: '',
    machine: 'mac-1',
    session: 'sess-default',
    fleet: undefined
  });
  await turn();
  assert.equal(state.notifications.length, 1);
  assert.equal(state.notifications[0].session, 'sess-default');

  ability.onDestroy();
});
