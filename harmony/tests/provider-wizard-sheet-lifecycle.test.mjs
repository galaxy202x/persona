import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

const sourcePath = new URL('../entry/src/main/ets/components/ProviderWizardSheet.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function flushMicrotasks() {
  return new Promise((resolve) => setImmediate(resolve));
}

function extractBalancedBlock(src, startIdx) {
  let depth = 0;
  let i = startIdx;
  for (; i < src.length; i++) {
    const ch = src[i];
    if (ch === '{') depth++;
    else if (ch === '}') {
      depth--;
      if (depth === 0) return src.slice(startIdx, i + 1);
    }
  }
  throw new Error(`unbalanced brace starting at ${startIdx}`);
}

function loadWizardHarness(overrides = {}) {
  const src = readFileSync(sourcePath, 'utf8');
  const start = src.indexOf('export struct ProviderWizardSheet {');
  assert.notEqual(start, -1, 'missing ProviderWizardSheet');
  const builderStart = src.indexOf('\n  @Builder private pickRowItem(', start);
  assert.notEqual(builderStart, -1, 'missing @Builder private pickRowItem');

  // Extract onTrailing handler directly from PersonaSheetHeader in build()
  const onTrailingMarker = 'onTrailing: () => ';
  const onTrailingIdx = src.indexOf(onTrailingMarker, builderStart);
  assert.notEqual(onTrailingIdx, -1, 'missing onTrailing handler');
  const onTrailingBlock = extractBalancedBlock(src, onTrailingIdx + onTrailingMarker.length);

  // Extract presetKeyByRef Toggle onChange directly from keyStepBody()
  const refToggleMarker = 'Toggle({ type: ToggleType.Switch, isOn: this.presetKeyByRef })';
  const refToggleIdx = src.indexOf(refToggleMarker, builderStart);
  assert.notEqual(refToggleIdx, -1, 'missing presetKeyByRef toggle');
  const refOnChangeMarker = '.onChange((checked: boolean) => ';
  const refOnChangeIdx = src.indexOf(refOnChangeMarker, refToggleIdx);
  assert.notEqual(refOnChangeIdx, -1, 'missing presetKeyByRef onChange');
  const refOnChangeBlock = extractBalancedBlock(src, refOnChangeIdx + refOnChangeMarker.length);

  const body = src.slice(start + 'export struct ProviderWizardSheet {'.length, builderStart)
    .replace(/@Monitor\([^)]*\)\s*/g, '')
    .replace(/@Require\s+/g, '')
    .replace(/@Param\s+/g, '')
    .replace(/@Event\s+/g, '')
    .replace(/@Local\s+/g, '')
    .replace(/:\s*NativeEnvironment\s*=\s*nativeEnvironment;/g, ': any = {};');

  const classSrc = `
class ProviderWizardSheet {
${body}
  triggerTrailing(): void ${onTrailingBlock}
  togglePresetKeyByRef(checked: boolean): void ${refOnChangeBlock}
}
`;
  const jsCode = stripTypeScriptTypes(classSrc, { mode: 'transform' });

  const toasts = [];
  const haptics = [];
  const deps = {
    KEY_DEBOUNCE_MS: 700,
    ANTHROPIC_OFFICIAL_URL: 'https://api.anthropic.com',
    PRESETS_FEATURE: 'presets',
    SCOPE_FEATURE: 'scope',
    SECRET_REFERENCES_FEATURE: 'secret_refs',
    tr: (k) => k,
    Haptics: {
      tap: () => haptics.push('tap'),
      selection: () => haptics.push('selection'),
      success: () => haptics.push('success'),
      error: () => haptics.push('error')
    },
    toastCenter: {
      success: (m) => toasts.push({ level: 'success', message: m }),
      error: (m) => toasts.push({ level: 'error', message: m })
    },
    Wire: {
      text: (r, k, fb = '') => (r && typeof r[k] === 'string' ? r[k] : fb),
      bool: (r, k, fb = false) => (r && typeof r[k] === 'boolean' ? r[k] : fb),
      has: (r, k) => Boolean(r && Object.prototype.hasOwnProperty.call(r, k)),
      rows: (r, k) => (r && Array.isArray(r[k]) ? r[k] : [])
    },
    defaultProviderScopeState: () => ({ share: 'all', machines: [] }),
    scopeStateFromLauncher: () => undefined,
    deriveProxyMode: () => 'follow',
    extractUrlHost: (url) => {
      try { return new URL(url).host; } catch { return ''; }
    },
    isHttpUrl: (u) => typeof u === 'string' && /^https?:\/\//.test(u),
    launcherNameProblem: (n) => (n && /^[a-z0-9_-]+$/i.test(n.trim()) ? '' : 'invalid'),
    choosableScopeMachines: (ms) => ms,
    validateProxyServer: () => ({ valid: true, problem: '' }),
    parseLauncherPreset: (row) => (row && row.id ? row : undefined),
    presetDefaultModel: (p) => (p && p.default_model) || 'claude-sonnet',
    presetIsTestable: (p) => Boolean(p && p.testable !== false),
    presetRunsClaude: (p) => Boolean(p && p.runs_claude !== false),
    presetTitle: (p) => (p && (p.title || p.id)) || '',
    buildProbePayload: (args) => args,
    resolveHeadersValue: () => undefined,
    parseLauncherProbeResult: (raw) => ({
      ok: Boolean(raw && raw.ok),
      code: (raw && raw.code) || '',
      error: (raw && raw.error) || ''
    }),
    parseProviderModel: (m) => (m && m.id ? m : undefined),
    buildPresetSavePayload: (args) => args,
    parseLauncherAdded: (raw) => raw,
    buildLauncherSavePayload: (args) => args,
    parseAssistantReadiness: (raw) => raw
  };

  const factory = new Function(
    ...Object.keys(deps),
    `${jsCode}\nreturn ProviderWizardSheet;`
  );
  return { ProviderWizardSheet: factory(...Object.values(deps)), toasts, haptics };
}

function makeModelAndWorkspace(overrides = {}) {
  let gen = 1;
  let scope = 'hub-1|mgr-1';
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1', manager: 'mgr-1' },
    features: ['presets', 'scope', 'secret_refs'],
    machines: overrides.machines ?? [],
    scope: () => scope,
    connectionGeneration: () => gen,
    owns: (g, s) => g === gen && s === scope,
    repo: () => ({
      call: overrides.repoCall || (() => Promise.resolve({ machines: [] }))
    }),
    bumpGeneration: () => { gen++; },
    switchHub: (nextId) => {
      gen++;
      scope = `${nextId}|mgr-1`;
      model.profile = { id: nextId, manager: 'mgr-1' };
    }
  };

  const workspace = {
    presets: overrides.presets ?? [
      { id: 'anthropic', title: 'Anthropic', base_url: 'https://api.anthropic.com', auth: 'api_key', default_model: 'claude-sonnet', testable: true, runs_claude: true }
    ],
    machineRows: overrides.machineRows ?? [],
    selectedMachine: '',
    importer: {},
    importerSelection: [],
    error: '',
    capture: (target = '') => ({ target, gen, scope }),
    selectMachine: (id) => { workspace.selectedMachine = id; },
    testLauncherProbe: overrides.testLauncherProbe || (() => Promise.resolve({ ok: true })),
    discoverLauncherModels: overrides.discoverLauncherModels || (() => Promise.resolve({ models: [] })),
    saveLauncherWizard: overrides.saveLauncherWizard || (() => Promise.resolve({ launcher: { name: 'gw' } })),
    checkAssistantReadiness: overrides.checkAssistantReadiness || (() => Promise.resolve({ probe: { ok: true } })),
    loadImporter: overrides.loadImporter || (() => Promise.resolve()),
    importLaunchers: overrides.importLaunchers || (() => Promise.resolve(true))
  };

  return { model, workspace };
}

test('onTrailing discover->models does not hijack navigation after goBack and drops stale discovery/test results', async () => {
  const discoverDeferred = createDeferred();
  const customTestDeferred = createDeferred();
  const { ProviderWizardSheet } = loadWizardHarness();
  const { model, workspace } = makeModelAndWorkspace({
    discoverLauncherModels: () => discoverDeferred.promise,
    testLauncherProbe: () => customTestDeferred.promise
  });

  const sheet = new ProviderWizardSheet();
  sheet.model = model;
  sheet.workspace = workspace;
  sheet.aboutToAppear();

  // Navigate to connect step with valid custom provider fields.
  sheet.step = 'connect';
  sheet.kind = 'custom';
  sheet.name = 'gw-a';
  sheet.baseUrl = 'https://gw-a.example';
  sheet.apiKey = 'sk-test-12345678';
  sheet.defaultModel = 'model-a';

  // Start custom test + Next (triggers discoverLauncherModels then advances to models).
  const testPromise = sheet.runCustomTest();
  sheet.triggerTrailing();
  assert.equal(sheet.discovering, true);
  assert.equal(sheet.testing, true);

  // User taps Back before discovery/test completes.
  sheet.goBack();
  assert.equal(sheet.step, 'pick');
  assert.equal(sheet.discovering, false, 'goBack should clear discovering state');
  assert.equal(sheet.testing, false, 'goBack should clear testing state');

  // Late responses arrive from Gateway A.
  discoverDeferred.resolve({ models: [{ id: 'model-from-a' }] });
  customTestDeferred.resolve({ ok: true });
  await testPromise;
  await flushMicrotasks();

  assert.equal(sheet.step, 'pick', 'late discovery must not hijack wizard back to models step after goBack');
  assert.equal(sheet.discoveredModels.length, 0, 'late discovery must not populate discoveredModels after goBack');
  assert.equal(sheet.discoveredOnce, false, 'aborted/stale discovery must not mark discoveredOnce=true');
  assert.equal(sheet.testResult, undefined, 'late custom test must not overwrite testResult after goBack');

  sheet.aboutToDisappear();
});

test('presetKeyByRef toggle and goBack cancel pending debounce timer and in-flight preset key test', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const probeDeferred = createDeferred();
  let probeCalls = 0;
  const { ProviderWizardSheet } = loadWizardHarness();
  const { model, workspace } = makeModelAndWorkspace({
    testLauncherProbe: () => {
      probeCalls++;
      return probeDeferred.promise;
    }
  });

  const sheet = new ProviderWizardSheet();
  sheet.model = model;
  sheet.workspace = workspace;
  sheet.aboutToAppear();

  // Pick preset, enter key, arm debounce timer, then goBack before 700ms expires.
  sheet.pickPreset('anthropic', 'pick');
  sheet.presetKey = 'sk-ant-1234567890';
  sheet.scheduleKeyAutoTest();
  sheet.goBack();
  t.mock.timers.tick(1000);
  await flushMicrotasks();
  assert.equal(probeCalls, 0, 'goBack must cancel pending key auto-test debounce timer');

  // Re-enter preset, start in-flight probe, then toggle presetKeyByRef=true.
  sheet.pickPreset('anthropic', 'pick');
  sheet.presetKey = 'sk-ant-1234567890';
  const probePromise = sheet.runPresetKeyTest();
  assert.equal(sheet.keyTesting, true);

  sheet.togglePresetKeyByRef(true);
  assert.equal(sheet.keyTesting, false, 'switching to secret reference must immediately release keyTesting');

  // Late region_blocked response arrives for the old raw-key probe.
  probeDeferred.resolve({ ok: false, code: 'region_blocked', error: 'blocked' });
  await probePromise;
  await flushMicrotasks();

  assert.equal(sheet.keyTestResult, undefined, 'stale raw-key probe must not write keyTestResult in secret-ref mode');
  assert.equal(sheet.regionBlocked(), false, 'stale raw-key probe must not poison regionBlocked / effectiveAssign');

  sheet.aboutToDisappear();
});

test('saveCustom and loadZshrcPreview do not fire callbacks or mutate state after unmount or machine switch', async () => {
  const saveDeferred = createDeferred();
  const importDeferred = createDeferred();
  const { ProviderWizardSheet, toasts } = loadWizardHarness();
  const { model, workspace } = makeModelAndWorkspace({
    saveLauncherWizard: () => saveDeferred.promise,
    loadImporter: async () => {
      await importDeferred.promise;
      workspace.error = 'old_machine_error';
    }
  });

  let savedCalls = 0;
  let closeCalls = 0;
  const sheet = new ProviderWizardSheet();
  sheet.model = model;
  sheet.workspace = workspace;
  sheet.onSaved = () => { savedCalls++; };
  sheet.onClose = () => { closeCalls++; };
  sheet.aboutToAppear();

  // Start saveCustom on models step, then unmount/close the sheet before it finishes.
  sheet.step = 'models';
  sheet.kind = 'custom';
  sheet.name = 'gw-a';
  sheet.baseUrl = 'https://gw-a.example';
  sheet.apiKey = 'sk-test-12345678';
  sheet.pickedModels = [{ id: 'model-a' }];
  sheet.defaultModel = 'model-a';

  const savePromise = sheet.saveCustom();
  sheet.aboutToDisappear();

  saveDeferred.resolve({ launcher: { name: 'gw-a' } });
  await savePromise;
  await flushMicrotasks();

  assert.equal(savedCalls, 0, 'saveCustom completing after unmount must not invoke onSaved');
  assert.equal(closeCalls, 0, 'saveCustom completing after unmount must not invoke onClose');
  assert.equal(toasts.length, 0, 'saveCustom completing after unmount must not show success toast');

  // Fresh mounted sheet: start loadZshrcPreview on mac-a, then switch to mac-b before response arrives.
  const sheet2 = new ProviderWizardSheet();
  sheet2.model = model;
  sheet2.workspace = workspace;
  sheet2.aboutToAppear();
  sheet2.step = 'import';
  sheet2.importMachineId = 'mac-a';

  const loadPromise = sheet2.loadZshrcPreview();
  assert.equal(sheet2.importLoading, true);
  sheet2.importMachineId = 'mac-b';

  importDeferred.resolve();
  await loadPromise;
  await flushMicrotasks();

  assert.equal(sheet2.importError, '', 'stale loadZshrcPreview error for mac-a must not show under mac-b');
  sheet2.aboutToDisappear();
});

test('loadFallbackMachines drops late machine lists after Hub switch or unmount', async () => {
  const machinesDeferred = createDeferred();
  const { ProviderWizardSheet } = loadWizardHarness();
  const { model, workspace } = makeModelAndWorkspace({
    repoCall: () => machinesDeferred.promise
  });

  const sheet = new ProviderWizardSheet();
  sheet.model = model;
  sheet.workspace = workspace;
  sheet.aboutToAppear();

  // Hub switches while /api/v1/machines is in flight.
  model.switchHub('hub-2');

  machinesDeferred.resolve({
    machines: [{ id: 'old-hub-mac', name: 'Old Hub Mac', trust: 'confirmed' }]
  });
  await flushMicrotasks();

  assert.equal(sheet.fallbackMachines.length, 0, 'stale fallback machines from old Hub must not populate fallbackMachines');
  sheet.aboutToDisappear();
});
