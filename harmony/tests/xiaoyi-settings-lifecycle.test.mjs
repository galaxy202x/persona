import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const pagePath = new URL('../entry/src/main/ets/components/XiaoYiSettingsPage.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function loadXiaoYiSettingsHarness({ onIsEnabled, onSetEnabled, onShareSuggestions, onRunDiagnostics } = {}) {
  const source = readFileSync(pagePath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct XiaoYiSettingsPage {');
  const bodyStart = source.indexOf('  private mounted:', structStart);
  const widgetStart = source.indexOf('  private isFormCapabilitySupported():', structStart);
  assert.ok(structStart > 0 && bodyStart > structStart && widgetStart > bodyStart);

  const methodsSrc = source
    .slice(bodyStart, widgetStart)
    .replace(/@Monitor\([^)]*\)\s*/g, '')
    .replace(/private readonly previewStatusCard[\s\S]*?(?=aboutToAppear\(\):)/, '');

  const closedHubs = [];
  const IntentSuggestionsService = {
    isEnabled: (ctx) => (onIsEnabled ? onIsEnabled(ctx) : Promise.resolve(false)),
    setEnabled: (ctx, next) => (onSetEnabled ? onSetEnabled(ctx, next) : Promise.resolve(true)),
    shareStatusSuggestions: (ctx, w, p) => (onShareSuggestions ? onShareSuggestions(ctx, w, p) : Promise.resolve({ status: 'ok' }))
  };
  class HeadlessHubService {
    constructor(ctx) {
      this.ctx = ctx;
    }
    runDiagnostics() {
      return onRunDiagnostics ? onRunDiagnostics(this.ctx) : Promise.resolve({ paired: true, profileName: 'Hub A', credentialReadable: true, hubReachable: true, onlineMachines: 1, totalMachines: 1, sshTunnelOnly: false, recordingAllowed: true });
    }
    async close() {
      closedHubs.push(this);
    }
  }
  const skillManager = {
    SkillInfoFlag: { GET_SKILL_INFO_WITH_DESCRIPTION: 1, GET_SKILL_INFO_WITH_SRC_ENTRIES: 2 },
    getSkillInfosForSelf: async () => [{ skillName: 'ask' }]
  };
  const XiaoYiRuntimeContext = { get: () => undefined };
  const tr = (k) => k;

  const wrapped = `class Harness {
  model;
  elevated = false;
  suggestionsEnabled = false;
  savingToggle = false;
  checking = false;
  cardPreviewShown = false;
  skillCount = -1;
  skillNames = '';
  report = undefined;
  statusNotice = '';
  environment = { isCompactSlab: false, fontScale: 1, dark: false };
  pageWidthVp = 390;
  constructor(model) {
    this.model = model;
  }
  getUIContext() {
    return { getHostContext: () => ({ applicationInfo: { name: 'com.test.persona' } }) };
  }
${methodsSrc}
}`;

  const Harness = new Function(
    'IntentSuggestionsService',
    'HeadlessHubService',
    'skillManager',
    'XiaoYiRuntimeContext',
    'tr',
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(IntentSuggestionsService, HeadlessHubService, skillManager, XiaoYiRuntimeContext, tr);

  const model = { profile: { id: 'hub-a', hubId: 'hub-a', manager: 'mgr-1' } };
  const harness = new Harness(model);
  return { harness, model, closedHubs, source };
}

test('XiaoYiSettingsPage catches failures in toggleSuggestions and runSelfCheck without unhandled rejections', async () => {
  const { harness, closedHubs } = loadXiaoYiSettingsHarness({
    onSetEnabled: () => Promise.reject(new Error('prefs_io_error')),
    onRunDiagnostics: () => Promise.reject(new Error('hub_transport_failed'))
  });

  harness.mounted = true;
  await assert.doesNotReject(
    () => harness.toggleSuggestions(true),
    'toggleSuggestions must catch setEnabled/shareStatusSuggestions rejections instead of throwing unhandled rejection'
  );
  assert.equal(harness.savingToggle, false);
  assert.equal(harness.statusNotice, 'cache_unavailable');

  await assert.doesNotReject(
    () => harness.runSelfCheck(),
    'runSelfCheck must catch runDiagnostics rejections instead of throwing unhandled rejection'
  );
  assert.equal(harness.checking, false);
  assert.equal(closedHubs.length, 1, 'HeadlessHubService must still close on diagnostic rejection');
});

test('XiaoYiSettingsPage fences initial isEnabled read against user toggle and keeps it independent of runSelfCheck', async () => {
  // 1. User toggles Suggestions ON before initial isEnabled() resolves with false.
  const initialGate1 = createDeferred();
  const h1 = loadXiaoYiSettingsHarness({
    onIsEnabled: () => initialGate1.promise,
    onSetEnabled: () => Promise.resolve(true)
  });
  h1.harness.aboutToAppear();
  await h1.harness.toggleSuggestions(true);
  assert.equal(h1.harness.suggestionsEnabled, true);

  initialGate1.resolve(false);
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(
    h1.harness.suggestionsEnabled,
    true,
    'stale initial isEnabled(false) must not overwrite an explicit user toggle to true'
  );

  // 2. User taps Run Self-Check before initial isEnabled() resolves with true.
  const initialGate2 = createDeferred();
  const h2 = loadXiaoYiSettingsHarness({
    onIsEnabled: () => initialGate2.promise
  });
  h2.harness.aboutToAppear();
  await h2.harness.runSelfCheck();
  initialGate2.resolve(true);
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(
    h2.harness.suggestionsEnabled,
    true,
    'running self-check must not cancel loading the initial suggestionsEnabled state'
  );
});

test('XiaoYiSettingsPage clears stale diagnostic report and fences in-flight self-check on Hub profile switch', async () => {
  const diagGate = createDeferred();
  const { harness, model, source } = loadXiaoYiSettingsHarness({
    onRunDiagnostics: () => diagGate.promise
  });

  assert.match(
    source,
    /@Monitor\([^)]*'model\.profile'[^)]*\)/,
    'XiaoYiSettingsPage must observe model.profile to clear stale diagnostics on Hub switch'
  );

  harness.aboutToAppear();
  harness.report = { paired: true, profileName: 'Hub A' };
  const checking = harness.runSelfCheck();

  model.profile = { id: 'hub-b', hubId: 'hub-b', manager: 'mgr-1' };
  if (typeof harness.onProfileChanged === 'function') harness.onProfileChanged();

  assert.equal(harness.report, undefined, 'switching Hub profile must clear previous Hub diagnostic report');
  assert.equal(harness.checking, false, 'switching Hub profile must release checking state');

  diagGate.resolve({ paired: true, profileName: 'Hub A' });
  await checking;

  assert.equal(harness.report, undefined, 'stale Hub A self-check must not repopulate report after switching to Hub B');
});
