import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { stripTypeScriptTypes } from 'node:module';

const repoRoot = path.resolve(import.meta.dirname, '..', '..');
const etsRoot = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets');

function readEts(rel) {
  return fs.readFileSync(path.join(etsRoot, rel), 'utf8');
}

function extractStructBody(src, structName) {
  const marker = `export struct ${structName} {`;
  const start = src.indexOf(marker);
  assert.ok(start >= 0, `struct ${structName} not found`);
  let i = src.indexOf('{', start);
  let depth = 0;
  let end = -1;
  for (; i < src.length; i++) {
    const ch = src[i];
    if (ch === '{') depth++;
    else if (ch === '}') {
      depth--;
      if (depth === 0) {
        end = i;
        break;
      }
    }
  }
  assert.ok(end > start, `unterminated struct ${structName}`);
  return src.slice(src.indexOf('{', start) + 1, end);
}

function stripUiMembers(body) {
  let out = body;
  const stripBlock = (regex) => {
    while (true) {
      const m = regex.exec(out);
      if (!m) break;
      const braceStart = out.indexOf('{', m.index + m[0].length - 1);
      let depth = 0;
      let i = braceStart;
      for (; i < out.length; i++) {
        if (out[i] === '{') depth++;
        else if (out[i] === '}') {
          depth--;
          if (depth === 0) {
            out = out.slice(0, m.index) + out.slice(i + 1);
            break;
          }
        }
      }
    }
  };
  stripBlock(/@Builder\s+[A-Za-z0-9_]+\s*\([^)]*\)\s*\{/);
  stripBlock(/\n\s*build\s*\(\)\s*\{/);
  return out;
}

class FakeHttpFailure extends Error {
  constructor(status, code = '', userMessage = '') {
    super(code || `http_${status}`);
    this.status = status;
    this.code = code;
    this.userMessage = userMessage;
  }
}

class FakeNotifyPrefsMutationQueue {
  constructor(opts) {
    this.opts = opts;
    this.resetCount = 0;
    this.quietPatches = [];
  }
  setLoaded(raw) {
    return {
      input: raw?.input !== false,
      done: raw?.done || 'long',
      live_activity: raw?.live_activity !== false,
      lock_details: raw?.lock_details === true,
      mute_while_desktop: raw?.mute_while_desktop === true,
      quiet: raw?.quiet || { enabled: false, start: '23:00', end: '07:00' }
    };
  }
  reset() { this.resetCount++; }
  async enqueueQuietHours(patch) { this.quietPatches.push(patch); }
  async enqueueToggleMutedManager() {}
}

function compileNotificationPanel() {
  const src = readEts('components/NotificationSettingsSheet.ets');
  const rawBody = stripUiMembers(extractStructBody(src, 'NotificationSettingsPanel'));
  const classTs = `const DONE_OPTIONS = ['off', 'long', 'always'];\nclass NotificationSettingsPanel {\n${rawBody}\n}`
    .replace(/@Require\s+@Param\s+/g, '')
    .replace(/@Param\s+/g, '')
    .replace(/@Local\s+/g, '')
    .replace(/@Event\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');
  const js = stripTypeScriptTypes(classTs, { mode: 'transform' });

  const toasts = [];
  const haptics = [];
  const gradingBroadcasts = [];
  const sandbox = {
    HttpFailure: FakeHttpFailure,
    NotifyPrefsMutationQueue: FakeNotifyPrefsMutationQueue,
    EXTENSION_NOTIFY_CATEGORIES_FEATURE: 'extension_notify_categories',
    DEFAULT_QUIET_START: '23:00',
    DEFAULT_QUIET_END: '07:00',
    devicePrefsPath: (d) => `/api/v1/devices/${d}/prefs`,
    pushLnModePath: () => '/api/v1/push/grading',
    parseLnModeResponse: (raw) => raw?.enabled === true,
    buildLnModePayload: (enabled) => ({ enabled }),
    extensionNotificationCategoriesPath: () => '/api/v1/extensions/notifications/categories',
    extensionNotificationCategoryTogglePath: (ext, id) => `/api/v1/extensions/${ext}/notifications/categories/${id}`,
    extensionNotificationLanguageHeaders: () => ({}),
    extensionCategoryKey: (ext, id) => `${ext}:${id}`,
    buildExtensionCategoryTogglePayload: (enabled) => ({ enabled }),
    parseExtensionNotificationCategories: (raw) => Array.isArray(raw?.categories) ? raw.categories.map((c) => ({ ...c })) : [],
    applyOptimisticExtensionCategoryEnabled: (list, ext, id, enabled) =>
      list.map((c) => (c.extension === ext && c.id === id ? { ...c, enabled } : c)),
    filterMutedManagersByRoster: (m) => m,
    formatNotifyDurationSpec: (s) => ({ count: s || 60, unit: 's' }),
    clockToMinutes: (s) => {
      const [h, m] = String(s || '23:00').split(':').map(Number);
      return h * 60 + m;
    },
    minutesToClock: (mins) => `${String(Math.floor(mins / 60)).padStart(2, '0')}:${String(mins % 60).padStart(2, '0')}`,
    currentTimeZoneId: () => 'UTC',
    tr: (k) => k,
    trError: (k) => `err:${k}`,
    assistantNotificationsStore: {
      handlePushGradingChanged(owner, enabled) {
        gradingBroadcasts.push({ scope: owner.scope(), enabled });
      }
    },
    Haptics: {
      tap() { haptics.push('tap'); },
      selection() { haptics.push('selection'); },
      success() { haptics.push('success'); },
      error() { haptics.push('error'); }
    },
    toastCenter: {
      success(m) { toasts.push({ kind: 'success', m }); },
      error(m) { toasts.push({ kind: 'error', m }); }
    },
    nativeEnvironment: { isCompactSlab: false, dark: false }
  };
  vm.createContext(sandbox);
  vm.runInContext(`${js}\nglobalThis.NotificationSettingsPanel = NotificationSettingsPanel;`, sandbox);
  return { NotificationSettingsPanel: sandbox.NotificationSettingsPanel, src, toasts, haptics, gradingBroadcasts };
}

function flush() {
  return new Promise((resolve) => setImmediate(resolve));
}

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeModel(scopeId, callHandler, opts = {}) {
  let gen = 1;
  const calls = [];
  const model = {
    connected: opts.connected ?? true,
    demo: opts.demo ?? false,
    profile: { id: scopeId },
    features: opts.features ?? ['extension_notify_categories'],
    viewerRole: opts.viewerRole ?? 'owner',
    language: 'en',
    pushGradingEnabled: undefined,
    calls,
    connectionGeneration() { return gen; },
    scope() { return scopeId; },
    owns(g, s) { return (model.connected || model.demo) && g === gen && s === scopeId; },
    bumpGeneration() { gen++; },
    disconnect() { model.connected = false; gen++; },
    reconnect() { model.connected = true; gen++; },
    listedManagers() { return []; },
    async pushDeviceId() { return opts.deviceId ?? `dev-${scopeId}`; },
    async registerPushDevice() { return true; },
    repo() {
      return {
        call(url, method = 'GET', body = {}, op = '', admit) {
          const entry = { url, method, body, op, admit };
          calls.push(entry);
          return callHandler(entry, calls.length);
        }
      };
    }
  };
  return model;
}

function makePanel(NotificationSettingsPanel, model, active = true) {
  const panel = new NotificationSettingsPanel();
  panel.model = model;
  panel.active = active;
  let capturedDialog = null;
  panel.getUIContext = () => ({
    showTimePickerDialog(opts) { capturedDialog = opts; }
  });
  return { panel, getDialog: () => capturedDialog };
}

test('loadAll never deadlocks loading on generation bump or deactivation, and Hub switch resets lnMode state', async () => {
  const { NotificationSettingsPanel } = compileNotificationPanel();

  // Case 1: Generation bump mid-loadAll must clear loading
  const gatesA = [];
  const modelA = makeModel('hub-a', (call) => {
    const g = deferred();
    gatesA.push({ call, gate: g });
    return g.promise;
  });
  const { panel } = makePanel(NotificationSettingsPanel, modelA, true);
  panel.aboutToAppear();
  await flush();
  assert.equal(panel.loading, true);
  assert.equal(gatesA.length, 3);

  modelA.bumpGeneration();
  for (const item of gatesA) item.gate.resolve({});
  await flush();
  assert.equal(panel.loading, false, 'loading must clear even when generation bumped mid-loadAll');

  // Case 2: Switch from Hub A (with lnModeSupported=true, lnModeEnabled=true, saveLnMode in flight)
  // to Hub B (where GET /push/grading fails with 500) -> Hub A lnMode state & lnModeBusy MUST NOT leak to Hub B
  const lnPutGate = deferred();
  const model1 = makeModel('hub-1', (call) => {
    if (call.method === 'PUT' && call.url === '/api/v1/push/grading') return lnPutGate.promise;
    if (call.url === '/api/v1/push/grading') return Promise.resolve({ enabled: true });
    if (call.url.endsWith('/prefs')) return Promise.resolve({ done: 'long' });
    return Promise.resolve({ categories: [] });
  });
  const model2 = makeModel('hub-2', (call) => {
    if (call.url === '/api/v1/push/grading') return Promise.reject(new FakeHttpFailure(500, 'server_error'));
    if (call.url.endsWith('/prefs')) return Promise.resolve({ done: 'off' });
    return Promise.resolve({ categories: [] });
  });
  const { panel: p2 } = makePanel(NotificationSettingsPanel, model1, true);
  p2.aboutToAppear();
  await flush();
  assert.equal(p2.lnModeSupported, true);
  assert.equal(p2.lnModeEnabled, true);

  const saveP = p2.saveLnMode(false);
  assert.equal(p2.lnModeBusy, true);

  // Switch to Hub 2 while Hub 1 PUT is in flight
  p2.model = model2;
  p2.onScopeChanged();
  assert.equal(p2.lnModeBusy, false, 'Hub switch must clear lnModeBusy immediately');
  assert.equal(p2.lnModeSupported, false, 'Hub switch must reset lnModeSupported so Hub 1 state cannot leak');
  assert.equal(p2.lnModeEnabled, false, 'Hub switch must reset lnModeEnabled');
  await flush();
  assert.equal(p2.lnModeSupported, false, 'Hub 2 500 on /push/grading must not inherit Hub 1 lnModeSupported');

  lnPutGate.resolve({ enabled: false });
  await saveP;
  assert.equal(p2.lnModeBusy, false);

  // Case 3: Deactivating panel (active = false) mid-load resets loading and cancels stale response
  const gateDeact = deferred();
  const model3 = makeModel('hub-3', () => gateDeact.promise);
  const { panel: p3 } = makePanel(NotificationSettingsPanel, model3, true);
  p3.aboutToAppear();
  await flush();
  assert.equal(p3.loading, true);
  p3.active = false;
  p3.onScopeChanged();
  assert.equal(p3.loading, false, 'deactivating panel must clear loading');
  gateDeact.resolve({ enabled: true });
  await flush();
  assert.equal(p3.lnModeSupported, false, 'deactivated panel must ignore late loadAll completion');
});

test('saveLnMode and toggleExtensionCategory roll back optimistic UI on same-scope disconnect/generation loss and resist stale loadAll overwrite', async () => {
  const { NotificationSettingsPanel, toasts } = compileNotificationPanel();

  // Case 1: saveLnMode fails after same-Hub generation bump -> optimistic lnModeEnabled MUST revert
  const lnPut = deferred();
  const extPut = deferred();
  const model = makeModel('hub-a', (call) => {
    if (call.method === 'PUT' && call.url === '/api/v1/push/grading') return lnPut.promise;
    if (call.method === 'PUT' && call.url.includes('/extensions/')) return extPut.promise;
    if (call.url === '/api/v1/push/grading') return Promise.resolve({ enabled: false });
    if (call.url.endsWith('/prefs')) return Promise.resolve({ done: 'long' });
    return Promise.resolve({
      categories: [{ extension: 'ext1', id: 'cat1', title: 'Alerts', enabled: true, canDisable: true }]
    });
  });
  const { panel } = makePanel(NotificationSettingsPanel, model, true);
  panel.aboutToAppear();
  await flush();
  assert.equal(panel.lnModeEnabled, false);
  assert.equal(panel.extCategories[0].enabled, true);

  const pLn = panel.saveLnMode(true);
  const pExt = panel.toggleExtensionCategory(panel.extCategories[0], false);
  assert.equal(panel.lnModeEnabled, true);
  assert.equal(panel.extCategories[0].enabled, false);

  // Same-Hub generation bump (brief disconnect/reconnect) and both PUTs fail
  model.bumpGeneration();
  lnPut.reject(new Error('conn_reset'));
  extPut.reject(new Error('conn_reset'));
  await Promise.all([pLn, pExt]);
  assert.equal(panel.lnModeEnabled, false, 'failed saveLnMode after generation bump must revert optimistic lnModeEnabled');
  assert.equal(panel.lnModeBusy, false);
  assert.equal(panel.extCategories[0].enabled, true, 'failed toggleExtensionCategory after generation bump must revert optimistic enabled');
  assert.equal(panel.extSavingKeys.length, 0);
  assert.equal(toasts.length, 0, 'stale generation failures must not show toasts');

  // Case 2: Stale loadAll resolving after a newer saveLnMode / toggleExtensionCategory must NOT overwrite them
  const slowLoadGates = [];
  let loadCount = 0;
  const model2 = makeModel('hub-b', (call) => {
    if (call.method === 'GET') {
      if (loadCount < 3) {
        loadCount++;
        if (call.url === '/api/v1/push/grading') return Promise.resolve({ enabled: false });
        if (call.url.endsWith('/prefs')) return Promise.resolve({ done: 'long' });
        return Promise.resolve({
          categories: [{ extension: 'ext1', id: 'cat1', title: 'Alerts', enabled: true, canDisable: true }]
        });
      }
      const g = deferred();
      slowLoadGates.push({ call, gate: g });
      return g.promise;
    }
    if (call.url === '/api/v1/push/grading') return Promise.resolve({ enabled: true });
    return Promise.resolve({ ok: true });
  });
  const { panel: p2 } = makePanel(NotificationSettingsPanel, model2, true);
  p2.aboutToAppear();
  await flush();

  // Start a reload (loadAll #2) that returns stale pre-toggle values later
  const reloadP = p2.loadAll();
  await flush();
  assert.equal(slowLoadGates.length, 3);

  // User toggles both lnMode and extCategory while reload #2 is in flight
  await p2.saveLnMode(true);
  await p2.toggleExtensionCategory(p2.extCategories[0], false);
  assert.equal(p2.lnModeEnabled, true);
  assert.equal(p2.extCategories[0].enabled, false);

  // Now stale reload #2 settles with old values (lnMode=false, cat1=true)
  for (const item of slowLoadGates) {
    if (item.call.url === '/api/v1/push/grading') item.gate.resolve({ enabled: false });
    else if (item.call.url.endsWith('/prefs')) item.gate.resolve({ done: 'long' });
    else item.gate.resolve({ categories: [{ extension: 'ext1', id: 'cat1', title: 'Alerts', enabled: true, canDisable: true }] });
  }
  await reloadP;
  assert.equal(p2.lnModeEnabled, true, 'stale loadAll must not overwrite newer saveLnMode');
  assert.equal(p2.extCategories[0].enabled, false, 'stale loadAll must not overwrite newer toggleExtensionCategory');
});

test('pickQuietClock onAccept is fenced against Hub switch and unmount', async () => {
  const { NotificationSettingsPanel } = compileNotificationPanel();
  const makeSimpleHub = (id) => makeModel(id, (call) => {
    if (call.url === '/api/v1/push/grading') return Promise.resolve({ enabled: false });
    if (call.url.endsWith('/prefs')) return Promise.resolve({ done: 'long', quiet: { enabled: true, start: '23:00', end: '07:00' } });
    return Promise.resolve({ categories: [] });
  });
  const hubA = makeSimpleHub('hub-a');
  const hubB = makeSimpleHub('hub-b');
  const { panel, getDialog } = makePanel(NotificationSettingsPanel, hubA, true);
  panel.aboutToAppear();
  await flush();

  panel.pickQuietClock('start');
  const dialog = getDialog();
  assert.ok(dialog && typeof dialog.onAccept === 'function');

  // Switch to Hub B before accepting dialog from Hub A
  panel.model = hubB;
  panel.onScopeChanged();
  await flush();
  const hubBQueue = panel.queue;
  dialog.onAccept({ hour: 21, minute: 30 });
  assert.equal(hubBQueue.quietPatches.length, 0, 'time picker opened on Hub A must not mutate Hub B quiet hours');
});

test('50-seed deterministic interleaving never wedges loading/lnModeBusy/extSavingKeys or leaks cross-Hub state', async () => {
  const { NotificationSettingsPanel } = compileNotificationPanel();

  function mulberry32(seed) {
    let a = seed >>> 0;
    return () => {
      a = (a + 0x6D2B79F5) >>> 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  for (let seed = 1; seed <= 50; seed++) {
    const rand = mulberry32(seed * 733 + 19);
    const pending = [];
    const serverLn = { 'hub-a': false, 'hub-b': true };
    const serverExt = { 'hub-a': true, 'hub-b': false };

    const mkHub = (scopeId) => makeModel(scopeId, (call) => {
      const g = deferred();
      pending.push({ scope: scopeId, call, gate: g });
      return g.promise;
    });

    const hubs = [mkHub('hub-a'), mkHub('hub-b')];
    let cur = 0;
    const { panel } = makePanel(NotificationSettingsPanel, hubs[0], true);
    panel.aboutToAppear();
    await flush();

    for (let step = 0; step < 20; step++) {
      const r = rand();
      if (r < 0.14) {
        cur = 1 - cur;
        panel.model = hubs[cur];
        panel.onScopeChanged();
      } else if (r < 0.24) {
        panel.active = !panel.active;
        panel.onScopeChanged();
      } else if (r < 0.34) {
        if (hubs[cur].connected) hubs[cur].disconnect();
        else hubs[cur].reconnect();
        panel.onScopeChanged();
      } else if (r < 0.44) {
        hubs[cur].bumpGeneration();
      } else if (r < 0.56) {
        void panel.saveLnMode(!panel.lnModeEnabled);
      } else if (r < 0.68) {
        if (panel.extCategories.length > 0) {
          void panel.toggleExtensionCategory(panel.extCategories[0], !panel.extCategories[0].enabled);
        }
      } else if (r < 0.76) {
        void panel.loadAll();
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const item = pending.splice(idx, 1)[0];
        const admitted = typeof item.call.admit === 'function' ? item.call.admit() : true;
        if (item.call.method === 'GET') {
          if (rand() < 0.8) {
            if (item.call.url === '/api/v1/push/grading') {
              item.gate.resolve({ enabled: serverLn[item.scope] });
            } else if (item.call.url.endsWith('/prefs')) {
              item.gate.resolve({ done: 'long' });
            } else {
              item.gate.resolve({
                categories: [{
                  extension: `ext-${item.scope}`,
                  id: 'cat1',
                  title: `Alerts ${item.scope}`,
                  enabled: serverExt[item.scope],
                  canDisable: true
                }]
              });
            }
          } else {
            item.gate.reject(new FakeHttpFailure(500, 'err'));
          }
        } else if (admitted && rand() < 0.55) {
          if (item.call.url === '/api/v1/push/grading') {
            serverLn[item.scope] = item.call.body.enabled === true;
            item.gate.resolve({ enabled: serverLn[item.scope] });
          } else {
            serverExt[item.scope] = item.call.body.enabled === true;
            item.gate.resolve({ ok: true });
          }
        } else {
          item.gate.reject(new Error('mut_fail'));
        }
        await flush();
      }
      await flush();
    }

    // Drain remaining pending requests
    while (pending.length > 0) {
      const item = pending.shift();
      item.gate.reject(new Error('drain'));
      await flush();
    }
    await flush();

    assert.equal(panel.loading, false, `seed=${seed}: loading must not stay wedged true`);
    assert.equal(panel.lnModeBusy, false, `seed=${seed}: lnModeBusy must not stay wedged true`);
    assert.equal(panel.extSavingKeys.length, 0, `seed=${seed}: extSavingKeys must drain cleanly`);
    const activeScope = hubs[cur].scope();
    for (const cat of panel.extCategories) {
      assert.equal(cat.extension, `ext-${activeScope}`, `seed=${seed}: cross-Hub extCategory leaked`);
    }

    panel.aboutToDisappear();
    assert.equal(panel.loading, false);
    assert.equal(panel.lnModeBusy, false);
    assert.equal(panel.extSavingKeys.length, 0);
  }
});
