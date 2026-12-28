import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

const sourcePath = new URL('../entry/src/main/ets/components/MachineOpsSections.ets', import.meta.url);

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

function extractStructBeforeBuild(src, structName) {
  const marker = `export struct ${structName} {`;
  const start = src.indexOf(marker);
  assert.notEqual(start, -1, `missing ${structName}`);
  const buildIdx = src.indexOf('\n  build() {', start);
  assert.notEqual(buildIdx, -1, `missing build() in ${structName}`);
  const body = src.slice(start + marker.length, buildIdx)
    .replace(/@Monitor\([^)]*\)\s*/g, '')
    .replace(/@Require\s+/g, '')
    .replace(/@Param\s+/g, '')
    .replace(/@Event\s+/g, '')
    .replace(/@Local\s+/g, '')
    .replace(/:\s*NativeEnvironment\s*=\s*nativeEnvironment;/g, ': any = {};')
    .replace(/:\s*Visibility\b/g, ': number');
  return `class ${structName} {\n${body}\n}`;
}

function loadMachineOpsHarness(overrides = {}) {
  const src = readFileSync(sourcePath, 'utf8');
  const helperStart = src.indexOf('function machineOwner(');
  const helperEnd = src.indexOf('export function machineAlertDisplayLabel(');
  assert.notEqual(helperStart, -1, 'missing machineOwner helper');
  assert.notEqual(helperEnd, -1, 'missing machineAlertDisplayLabel');
  const helperCode = src.slice(helperStart, helperEnd);

  const combined = [
    helperCode,
    extractStructBeforeBuild(src, 'MachineDesktopSection'),
    extractStructBeforeBuild(src, 'MachineComputerControlSection'),
    extractStructBeforeBuild(src, 'MachineClipboardSection'),
    extractStructBeforeBuild(src, 'MachineNodeDoctorSection'),
    extractStructBeforeBuild(src, 'MachineEngineSection')
  ].join('\n\n');

  const jsCode = stripTypeScriptTypes(combined, { mode: 'transform' });

  class HttpFailure extends Error {
    constructor(status, message) {
      super(message);
      this.status = status;
    }
  }

  const Wire = {
    object: (record, key) => (record && typeof record[key] === 'object' && record[key] !== null ? record[key] : {}),
    text: (record, key, fallback = '') => (record && typeof record[key] === 'string' ? record[key] : fallback),
    bool: (record, key, fallback = false) => (record && typeof record[key] === 'boolean' ? record[key] : fallback),
    has: (record, key) => Boolean(record && Object.prototype.hasOwnProperty.call(record, key)),
    payload: (keys, values) => {
      const out = {};
      keys.forEach((k, i) => { out[k] = values[i]; });
      return out;
    }
  };

  const Haptics = {
    tap: overrides.hapticTap || (() => {}),
    selection: overrides.hapticSelection || (() => {})
  };

  const pasteboardState = {
    readText: overrides.pasteboardReadText || (() => Promise.resolve('phone-secret')),
    writes: []
  };
  const pasteboard = {
    MIMETYPE_TEXT_PLAIN: 'text/plain',
    createData: (_mime, text) => ({ text }),
    getSystemPasteboard: () => ({
      getData: async () => {
        const text = await pasteboardState.readText();
        return { getPrimaryText: () => text };
      },
      setData: async (data) => {
        pasteboardState.writes.push(data.text);
      }
    })
  };

  const ScreenBiometricAuth = {
    authenticate: overrides.biometricAuth || (() => Promise.resolve({ authenticated: true, reason: '' }))
  };

  class ScreenCredentialStore {
    async load() {
      return overrides.loadCredential ? await overrides.loadCredential() : undefined;
    }
  }

  const deps = {
    Wire,
    Haptics,
    HttpFailure,
    pasteboard,
    ScreenBiometricAuth,
    ScreenCredentialStore,
    Visibility: { Visible: 0, None: 2 },
    tr: (k) => k,
    trError: (m) => m,
    formatCount: (_tr, _one, many, n) => `${many}:${n}`,
    desktopEntryKind: () => 'vnc',
    machineDesktopPath: (id) => `/api/v1/machines/${id}/desktop`,
    parseMachineDesktop: (raw) => ({
      vnc: Boolean(raw && raw.vnc),
      vncPort: (raw && raw.vncPort) || 0,
      version: (raw && raw.version) || ''
    }),
    machineComputerPath: (id) => `/api/v1/machines/${id}/computer`,
    machineComputerAppsPath: (id) => `/api/v1/machines/${id}/computer/apps`,
    machineComputerActionPath: (id, action) => `/api/v1/machines/${id}/computer/${action}`,
    machineComputerAppRemovePath: (id, bundleId, mgr) => `/api/v1/machines/${id}/computer/apps/${bundleId}?m=${mgr}`,
    parseMachineComputer: (raw) => ({
      backend: (raw && raw.backend) || 'cua',
      enabled: Boolean(raw && raw.enabled),
      installed: Boolean(raw && raw.installed),
      ready: Boolean(raw && raw.ready),
      no_auto_lock: Boolean(raw && raw.no_auto_lock),
      screen_x264: Boolean(raw && raw.screen_x264),
      job: raw && raw.job ? raw.job : undefined
    }),
    parseComputerApps: (raw) => ({
      apps: Array.isArray(raw && raw.apps) ? raw.apps : [],
      manager: (raw && raw.manager) || ''
    }),
    machineClipboardSettingsPath: (id) => `/api/v1/machines/${id}/clipboard/settings`,
    machineClipboardPath: (id) => `/api/v1/machines/${id}/clipboard`,
    parseMachineClipboardState: (raw) => ({
      supported: Boolean(raw && raw.supported),
      enabled: Boolean(raw && raw.enabled),
      reason: (raw && raw.reason) || '',
      reason_code: (raw && raw.reason_code) || '',
      usable: Boolean(raw && raw.usable)
    }),
    parseMachineClipboardContent: (raw) => ({
      kind: (raw && raw.kind) || 'empty',
      text: (raw && raw.text) || ''
    }),
    machineDoctorPath: (id) => `/api/v1/machines/${id}/doctor`,
    machineDoctorFixPath: (id) => `/api/v1/machines/${id}/doctor/fix`,
    parseDoctorReport: (raw) => ({
      checks: Array.isArray(raw && raw.checks) ? raw.checks : [],
      fixed: Array.isArray(raw && raw.fixed) ? raw.fixed : [],
      tag: (raw && raw.tag) || ''
    }),
    classifyDoctorUnavailable: () => '',
    fixableDoctorChecks: (report) => (report.checks || []).filter((c) => c.fixable),
    currentMachineEngine: (data) => (data && data.engine) || 'herdr',
    buildEngineSaveBody: (engine) => ({ engine }),
    machineEnginePath: (id) => `/api/v1/machines/${id}/engine`,
    machineBotmuxPath: (id) => `/api/v1/machines/${id}/botmux`
  };

  const factory = new Function(
    ...Object.keys(deps),
    `${jsCode}\nreturn { MachineDesktopSection, MachineComputerControlSection, MachineClipboardSection, MachineNodeDoctorSection, MachineEngineSection };`
  );
  return { ...factory(...Object.values(deps)), pasteboardState };
}

function makeRow(id, data = {}, group = 'hub-1', manager = 'mgr-1') {
  return {
    id,
    title: id,
    group,
    manager,
    data: () => data,
    key: () => JSON.stringify([group, 'machine', manager, '', id])
  };
}

function makeModel(callImpl, opts = {}) {
  let gen = opts.generation ?? 1;
  let scopeStr = opts.scope ?? 'hub-1|mgr-1';
  const cacheUpdates = [];
  const owner = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1', hubId: 'hub-1', manager: 'mgr-1', baseUrl: 'https://hub.example' },
    scope: () => scopeStr,
    connectionGeneration: () => gen,
    owns: (g, s) => g === gen && s === scopeStr,
    repo: () => ({ call: callImpl }),
    updateComputerStatusCache: (row, raw) => { cacheUpdates.push({ rowId: row.id, raw }); },
    bumpGeneration: () => { gen++; },
    setScope: (next) => { scopeStr = next; }
  };
  owner.directoryOwnerFor = () => owner;
  owner.screenShareAllowedFor = () => true;
  return { model: owner, cacheUpdates };
}

test('MachineComputerControlSection fences confirmFlagOn, putFlag cache/UI writes, and biometric unlock across machine switches', async () => {
  const calls = [];
  const putDeferred = createDeferred();
  const authDeferred = createDeferred();
  const { MachineComputerControlSection } = loadMachineOpsHarness({
    biometricAuth: () => authDeferred.promise
  });

  const { model, cacheUpdates } = makeModel((path, method, body) => {
    calls.push({ path, method: method || 'GET', body });
    if (method === 'PUT' && path === '/api/v1/machines/mac-a/computer') {
      return putDeferred.promise;
    }
    if (path.endsWith('/computer/apps')) return Promise.resolve({ apps: [], manager: '' });
    return Promise.resolve({ backend: 'cua', enabled: true, installed: true, ready: true, no_auto_lock: false });
  });

  const rowA = makeRow('mac-a', { computer: { backend: 'cua', enabled: true, installed: true, ready: true, no_auto_lock: false } });
  const rowB = makeRow('mac-b', { computer: { backend: 'cua', enabled: true, installed: true, ready: true, no_auto_lock: false } });

  const dialogs = [];
  const openedScreens = [];
  const section = new MachineComputerControlSection();
  section.model = model;
  section.row = rowA;
  section.online = true;
  section.onOpenScreen = (row, autoUnlock) => openedScreens.push({ id: row.id, autoUnlock });
  section.getUIContext = () => ({
    showAlertDialog: (cfg) => dialogs.push(cfg),
    getPromptAction: () => ({ showToast: () => {} })
  });

  section.aboutToAppear();
  await flushMicrotasks();

  // 1. Open confirmFlagOn on Machine A, switch to Machine B, then tap Confirm.
  section.confirmFlagOn('no_auto_lock', 'title', 'body');
  assert.equal(dialogs.length, 1);
  section.row = rowB;
  section.onTargetChanged();
  await flushMicrotasks();

  dialogs[0].secondaryButton.action();
  await flushMicrotasks();
  assert.equal(
    calls.some((c) => c.method === 'PUT' && c.path === '/api/v1/machines/mac-b/computer'),
    false,
    'stale confirmation dialog from mac-a must not mutate mac-b'
  );

  // 2. Start putFlag on Machine A, switch to Machine B before response arrives.
  section.row = rowA;
  section.onTargetChanged();
  await flushMicrotasks();
  const putPromise = section.putFlag('no_auto_lock', true);
  assert.equal(section.saving, true);

  section.row = rowB;
  section.onTargetChanged();
  await flushMicrotasks();
  assert.equal(section.saving, false, 'switching to mac-b must not leave mac-b locked by mac-a saving state');

  putDeferred.resolve({ backend: 'cua', enabled: true, installed: true, ready: true, no_auto_lock: true });
  await putPromise;
  await flushMicrotasks();

  assert.equal(section.info.no_auto_lock, false, 'mac-a late putFlag response must not overwrite mac-b info');
  assert.equal(
    cacheUpdates.some((u) => u.rowId === 'mac-b'),
    false,
    'mac-a putFlag response must never update computer status cache under mac-b row'
  );

  // 3. Start One-Tap Unlock biometric prompt on Machine A, switch to Machine B before auth completes.
  section.row = rowA;
  section.onTargetChanged();
  await flushMicrotasks();
  const unlockPromise = section.triggerOneTapUnlock();
  section.row = rowB;
  section.onTargetChanged();
  authDeferred.resolve({ authenticated: true, reason: '' });
  await unlockPromise;
  assert.equal(openedScreens.length, 0, 'biometric unlock started on mac-a must not open mac-b screen');

  section.aboutToDisappear();
});

test('MachineClipboardSection clears preview on machine switch and drops stale getClipboard pasteboard writes', async () => {
  const getClipDeferred = createDeferred();
  const { MachineClipboardSection, pasteboardState } = loadMachineOpsHarness();

  const { model } = makeModel((path) => {
    if (path === '/api/v1/machines/mac-a/clipboard') return getClipDeferred.promise;
    return Promise.resolve({ supported: true, enabled: true, usable: true });
  });

  const rowA = makeRow('mac-a', { clipboard: { supported: true, enabled: true, usable: true } });
  const rowB = makeRow('mac-b', { clipboard: { supported: true, enabled: true, usable: true } });

  const section = new MachineClipboardSection();
  section.model = model;
  section.row = rowA;
  section.online = true;
  section.getUIContext = () => ({ getPromptAction: () => ({ showToast: () => {} }) });

  section.aboutToAppear();
  await flushMicrotasks();

  section.fetchedPreview = 'secret-from-mac-a';
  const getPromise = section.getClipboard();

  // User switches to Machine B before Machine A's clipboard returns.
  section.row = rowB;
  section.onTargetChanged();
  assert.equal(section.fetchedPreview, '', 'switching computers must clear previous machine clipboard preview');

  getClipDeferred.resolve({ kind: 'text', text: 'late-secret-from-mac-a' });
  await getPromise;
  await flushMicrotasks();

  assert.equal(pasteboardState.writes.length, 0, 'stale getClipboard from mac-a must not overwrite phone pasteboard after switching to mac-b');
  assert.equal(section.fetchedPreview, '', 'stale getClipboard from mac-a must not populate mac-b preview');

  section.aboutToDisappear();
});

test('MachineNodeDoctorSection fences confirmRepair and cancels in-flight check when switching to an offline machine', async () => {
  const calls = [];
  const checkADeferred = createDeferred();
  const { MachineNodeDoctorSection } = loadMachineOpsHarness();

  const { model } = makeModel((path, method) => {
    calls.push({ path, method: method || 'GET' });
    if (path === '/api/v1/machines/mac-a/doctor') {
      if (calls.filter((c) => c.path === path).length === 1) {
        return Promise.resolve({ checks: [{ name: 'cfg', status: 'warn', fixable: true }], fixed: [], tag: 'a' });
      }
      return checkADeferred.promise;
    }
    return Promise.resolve({ checks: [], fixed: [], tag: 'b' });
  });

  const rowA = makeRow('mac-a');
  const rowB = makeRow('mac-b');
  const dialogs = [];

  const section = new MachineNodeDoctorSection();
  section.model = model;
  section.row = rowA;
  section.online = true;
  section.getUIContext = () => ({
    showAlertDialog: (cfg) => dialogs.push(cfg),
    getPromptAction: () => ({ showToast: () => {} })
  });

  section.aboutToAppear();
  await flushMicrotasks();
  assert.equal(section.report.tag, 'a');

  // 1. Open repair confirmation on Machine A, switch to Machine B, then tap Repair.
  section.confirmRepair();
  assert.equal(dialogs.length, 1);
  section.row = rowB;
  section.onTargetChanged();
  await flushMicrotasks();

  dialogs[0].secondaryButton.action();
  await flushMicrotasks();
  assert.equal(
    calls.some((c) => c.method === 'POST' && c.path === '/api/v1/machines/mac-b/doctor/fix'),
    false,
    'stale repair dialog from mac-a must not run doctor/fix on mac-b'
  );

  // 2. Start check on online Machine A, switch to offline Machine B before check A resolves.
  section.row = rowA;
  section.online = true;
  section.onTargetChanged();
  section.row = rowB;
  section.online = false;
  section.onTargetChanged();

  checkADeferred.resolve({ checks: [], fixed: [], tag: 'late-a' });
  await flushMicrotasks();
  assert.equal(section.report, undefined, 'late check from mac-a must not overwrite offline mac-b');

  section.aboutToDisappear();
});

test('MachineDesktopSection and MachineEngineSection reset stale per-machine state and fence in-flight writes across switches', async () => {
  const desktopDeferred = createDeferred();
  const engineSaveDeferred = createDeferred();
  const { MachineDesktopSection, MachineEngineSection } = loadMachineOpsHarness();

  const { model } = makeModel((path, method) => {
    if (path === '/api/v1/machines/linux-a/desktop') return desktopDeferred.promise;
    if (path === '/api/v1/machines/mac-a/botmux') return Promise.resolve({ on: true });
    if (path === '/api/v1/machines/mac-b/botmux') return Promise.reject(new Error('not_found'));
    if (method === 'PUT' && path === '/api/v1/machines/mac-a/engine') return engineSaveDeferred.promise;
    return Promise.resolve({});
  });

  // MachineDesktopSection: switching from online linux-a to offline linux-b must drop linux-a refresh.
  const desktop = new MachineDesktopSection();
  desktop.model = model;
  desktop.row = makeRow('linux-a', { desktop: { vnc: true, vncPort: 5900 } });
  desktop.online = true;
  desktop.aboutToAppear();

  desktop.row = makeRow('linux-b', {});
  desktop.online = false;
  desktop.onTargetChanged();

  desktopDeferred.resolve({ vnc: true, vncPort: 5901, version: 'tigervnc' });
  await flushMicrotasks();
  assert.equal(desktop.fresh, undefined, 'late desktop refresh from linux-a must not attach to offline linux-b');
  desktop.aboutToDisappear();

  // MachineEngineSection: switching from mac-a to mac-b resets botmuxLoaded/on and fences in-flight saveEngine.
  let updatedCount = 0;
  const engine = new MachineEngineSection();
  engine.model = model;
  engine.row = makeRow('mac-a', { engine: 'herdr' });
  engine.online = true;
  engine.onUpdated = () => { updatedCount++; };
  engine.getUIContext = () => ({ getPromptAction: () => ({ showToast: () => {} }) });
  engine.aboutToAppear();
  await flushMicrotasks();
  assert.equal(engine.botmuxLoaded, true);
  assert.equal(engine.botmuxOn, true);

  engine.selectedEngine = 'orca';
  const savePromise = engine.saveEngine();
  engine.row = makeRow('mac-b', { engine: 'herdr' });
  engine.onRowChanged();
  await flushMicrotasks();

  assert.equal(engine.botmuxLoaded, false, 'mac-b without botmux route must not inherit mac-a botmuxLoaded');
  assert.equal(engine.botmuxOn, false, 'mac-b must not inherit mac-a botmuxOn');

  engineSaveDeferred.resolve({});
  await savePromise;
  await flushMicrotasks();

  assert.equal(engine.currentEngine, 'herdr', 'late saveEngine from mac-a must not overwrite mac-b currentEngine');
  assert.equal(updatedCount, 0, 'late saveEngine from mac-a must not trigger onUpdated after switching to mac-b');
  engine.aboutToDisappear();
});
