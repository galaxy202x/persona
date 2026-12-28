import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function tick() {
  return new Promise((resolve) => setTimeout(resolve, 0));
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

const pagePath = new URL('../entry/src/main/ets/components/PhoneSettingsDevicePages.ets', import.meta.url);

function createHarness() {
  const source = readFileSync(pagePath, 'utf8');
  const start = source.indexOf('export struct PhoneSettingsDevicePages');
  const buildIdx = source.indexOf('\n  build() {');
  assert.ok(start >= 0 && buildIdx > start, 'Failed to find PhoneSettingsDevicePages bounds');

  // Extract all methods/fields skipping @Builder blocks so we execute the exact production state machine
  let raw = source.slice(start, buildIdx)
    .replace('export struct PhoneSettingsDevicePages', 'class DevicePages')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  // Strip @Builder methods cleanly by brace depth
  while (true) {
    const idx = raw.indexOf('@Builder');
    if (idx < 0) break;
    const open = raw.indexOf('{', idx);
    let depth = 1;
    let i = open + 1;
    for (; i < raw.length && depth > 0; i++) {
      if (raw[i] === '{') depth++;
      else if (raw[i] === '}') depth--;
    }
    raw = raw.slice(0, idx) + raw.slice(i);
  }

  const scanCalls = [];
  const clearBucketCalls = [];
  const clearAllCalls = [];
  const workoutReqCalls = [];
  const workoutSetCalls = [];
  const workoutGetCalls = [];
  const workoutAccessCalls = [];
  const renameCalls = [];
  const dialogs = [];
  const toasts = [];
  const haptics = [];

  class WorkoutAccessResult {
    constructor(state, code = 0) {
      this.state = state;
      this.code = code;
    }
  }

  const nativeHealthSync = {
    isAutoWorkoutReportsEnabled(_ctx, scope) {
      const d = deferred();
      workoutGetCalls.push({ scope, deferred: d });
      return d.promise;
    },
    setAutoWorkoutReportsEnabled(_ctx, scope, enabled) {
      const d = deferred();
      workoutSetCalls.push({ scope, enabled, deferred: d });
      return d.promise;
    }
  };

  const workoutAccess = (_ctx) => {
    const d = deferred();
    workoutAccessCalls.push({ deferred: d });
    return d.promise;
  };

  const requestWorkoutAccess = (_ctx) => {
    const d = deferred();
    workoutReqCalls.push({ deferred: d });
    return d.promise;
  };

  const scanLocalStorage = (_ctx) => {
    const d = deferred();
    scanCalls.push({ deferred: d });
    return d.promise;
  };

  const clearLocalStorageBucket = (_ctx, kind) => {
    const d = deferred();
    clearBucketCalls.push({ kind, deferred: d });
    return d.promise;
  };

  const clearAllLocalStorageCaches = (_ctx) => {
    const d = deferred();
    clearAllCalls.push({ deferred: d });
    return d.promise;
  };

  const Haptics = { tap: () => haptics.push('tap') };
  const Colors = {
    link: '#007aff', ai: '#5856d6', teal: '#30b0c7', working: '#ff9500',
    healthRose: '#ff2d55', indigo: '#5856d6', tertiary: '#8e8e93', secondary: '#6c6c70'
  };
  const Symbols = { persona: 'p', spaces: 's', folder: 'f', gear: 'g' };
  const $r = (s) => s;
  const tr = (k) => k;
  const formatLocalStorageBytes = (n) => `${n}B`;
  const nativeEnvironment = { dark: false, isCompactSlab: false };
  const screenScrollPreference = { load() {} };
  const bundleManager = {
    BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 },
    getBundleInfoForSelfSync: () => ({ versionName: '1.0', versionCode: 1 })
  };

  const DevicePages = new Function(
    'WorkoutAccessResult',
    'nativeHealthSync',
    'workoutAccess',
    'requestWorkoutAccess',
    'scanLocalStorage',
    'clearLocalStorageBucket',
    'clearAllLocalStorageCaches',
    'Haptics',
    'Colors',
    'Symbols',
    '$r',
    'tr',
    'formatLocalStorageBytes',
    'nativeEnvironment',
    'screenScrollPreference',
    'bundleManager',
    stripTypeScriptTypes(raw + '\n}', { mode: 'transform' }) + '\nreturn DevicePages;'
  )(
    WorkoutAccessResult,
    nativeHealthSync,
    workoutAccess,
    requestWorkoutAccess,
    scanLocalStorage,
    clearLocalStorageBucket,
    clearAllLocalStorageCaches,
    Haptics,
    Colors,
    Symbols,
    $r,
    tr,
    formatLocalStorageBytes,
    nativeEnvironment,
    screenScrollPreference,
    bundleManager
  );

  let curScope = 'hubA:mgrA';
  const model = {
    profile: { id: 'hubA', manager: 'mgrA', name: 'Hub A' },
    demo: false,
    machines: [],
    mainMachineId: '',
    scope() { return curScope; },
    switchHub(id) {
      curScope = `${id}:mgr`;
      this.profile = { id, manager: 'mgr', name: id };
    },
    renameWorkspace(profile, draft) {
      const d = deferred();
      renameCalls.push({ profile, draft, deferred: d });
      return d.promise;
    }
  };

  const page = new DevicePages();
  page.model = model;
  page.page = 'phone_health_reports';
  page.getUIContext = () => ({
    getHostContext: () => ({ tag: 'ability' }),
    showAlertDialog(opts) { dialogs.push(opts); },
    getPromptAction: () => ({ showToast: (t) => toasts.push(t.message) })
  });

  return {
    page,
    model,
    WorkoutAccessResult,
    scanCalls,
    clearBucketCalls,
    clearAllCalls,
    workoutReqCalls,
    workoutSetCalls,
    workoutGetCalls,
    workoutAccessCalls,
    renameCalls,
    dialogs,
    toasts,
    haptics
  };
}

test('toggleAutoWorkoutReports fences Hub switches during permission prompt and Hub switches reload autoWorkoutReports', async () => {
  const h = createHarness();
  h.page.aboutToAppear();
  await tick();
  assert.equal(h.workoutGetCalls.length, 1);
  assert.equal(h.workoutGetCalls[0].scope, 'hubA:mgrA');
  h.workoutGetCalls[0].deferred.resolve(false);
  await tick();
  h.workoutAccessCalls[0].deferred.resolve(new h.WorkoutAccessResult('not_granted', 0));
  await tick();
  assert.equal(h.page.autoWorkoutReports, false);

  // Start toggling ON on Hub A -> permission dialog is open
  const toggleP = h.page.toggleAutoWorkoutReports(true);
  await tick();
  assert.equal(h.workoutReqCalls.length, 1);
  assert.equal(h.page.workoutReportsSaving, true);

  // User switches to Hub B while permission dialog is still pending!
  h.model.switchHub('hubB');
  h.page.resetCodexDirsSheet();
  await tick();
  assert.equal(h.page.workoutReportsSaving, false, 'Hub switch must clear stale workoutReportsSaving lock');
  assert.equal(h.workoutGetCalls.length, 2, 'Hub switch on phone_health_reports must reload Hub B autoWorkoutReports');
  assert.equal(h.workoutGetCalls[1].scope, 'hubB:mgr');

  // Hub B loads with autoWorkoutReports=false
  h.workoutGetCalls[1].deferred.resolve(false);
  await tick();
  h.workoutAccessCalls[1].deferred.resolve(new h.WorkoutAccessResult('granted', 0));
  await tick();

  // Now Hub A's stale permission prompt resolves as granted -> MUST NOT mutate Hub B's UI or write stale Hub A preference!
  h.workoutReqCalls[0].deferred.resolve(new h.WorkoutAccessResult('granted', 0));
  await toggleP;
  await tick();
  assert.equal(h.workoutSetCalls.length, 0, 'stale Hub A toggle must not write after Hub switch');
  assert.equal(h.page.autoWorkoutReports, false, 'Hub A toggle must not corrupt Hub B autoWorkoutReports');
});

test('storage page fences stale scanLocalStorage responses and stale clear AlertDialogs across page switch and unmount', async () => {
  const h = createHarness();
  h.page.page = 'storage';
  h.page.aboutToAppear();
  await tick();
  assert.equal(h.scanCalls.length, 1);

  // Start a second scan (e.g. manual refresh or post-clear scan) before first scan finishes
  const reloadP = h.page.load();
  await tick();
  assert.equal(h.scanCalls.length, 2);

  // Newer scan #2 finishes first with 100B
  h.scanCalls[1].deferred.resolve({ totalBytes: 100, clearableBytes: 50, buckets: [] });
  await reloadP;
  assert.equal(h.page.localStorage.totalBytes, 100);

  // Older scan #1 finishes late with stale 9999B -> MUST NOT overwrite newer 100B!
  h.scanCalls[0].deferred.resolve({ totalBytes: 9999, clearableBytes: 5000, buckets: [] });
  await tick();
  assert.equal(h.page.localStorage.totalBytes, 100, 'stale scanLocalStorage must not overwrite newer summary');

  // Open clear-all confirmation dialog, then switch page before confirming -> must NOT clear caches!
  h.page.confirmClearAllCaches();
  assert.equal(h.dialogs.length, 1);
  h.page.page = 'about';
  h.page.changed();
  h.page.resetCodexDirsSheet();
  h.dialogs[0].secondaryButton.action();
  await tick();
  assert.equal(h.clearAllCalls.length, 0, 'stale clear dialog after leaving storage page must not wipe caches');
});

test('pre-mount and post-unmount page monitors and saveHubName are fenced cleanly', async () => {
  const h = createHarness();
  h.page.page = 'storage';
  // Pre-mount @Monitor('page') must not trigger storage scan
  h.page.changed();
  await tick();
  assert.equal(h.scanCalls.length, 0, 'pre-mount changed() must not invoke scanLocalStorage');

  // Mount on phone_hubs, start rename, unmount mid-flight
  h.page.page = 'phone_hubs';
  h.page.aboutToAppear();
  const prof = { id: 'hubA', name: 'Hub A' };
  h.page.renamingHub = 'hubA';
  h.page.hubDraft = 'Renamed';
  const saveP = h.page.saveHubName(prof);
  await tick();
  assert.equal(h.renameCalls.length, 1);
  h.page.aboutToDisappear();
  assert.equal(h.page.hubSaving, false, 'aboutToDisappear must reset hubSaving');
  h.renameCalls[0].deferred.reject(new Error('net'));
  await saveP;
  await tick();
  assert.equal(h.toasts.length, 0, 'unmounted saveHubName failure must not show toast');
});

test('seeded interleaving: 50 seeds of page switches, Hub switches, storage scans/clears, workout toggles, hub renames, and unmount leave zero busy deadlocks or cross-Hub leaks', async () => {
  const pages = ['phone_health_reports', 'storage', 'phone_hubs', 'about'];
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const h = createHarness();
    let mounted = false;

    if (rng() < 0.3) {
      h.page.changed();
      assert.equal(h.scanCalls.length + h.workoutGetCalls.length, 0, `seed=${seed}: pre-mount load leaked`);
    }
    h.page.aboutToAppear();
    mounted = true;

    for (let step = 0; step < 32; step++) {
      const r = rng();
      if (r < 0.16) {
        h.page.page = pages[Math.floor(rng() * pages.length)];
        h.page.changed();
        h.page.resetCodexDirsSheet();
      } else if (r < 0.28) {
        h.model.switchHub(`hub-${Math.floor(rng() * 3)}`);
        h.page.resetCodexDirsSheet();
      } else if (r < 0.38 && mounted && h.page.page === 'phone_health_reports') {
        void h.page.toggleAutoWorkoutReports(!h.page.autoWorkoutReports);
      } else if (r < 0.48 && mounted && h.page.page === 'storage') {
        h.page.localStorage = { totalBytes: 200, clearableBytes: 100, buckets: [] };
        if (rng() < 0.5) h.page.confirmClearAllCaches();
        else h.page.confirmClearBucket({ meta: { kind: 'chatImages', clearable: true, titleKey: 't', clearEffectKey: 'e' }, bytes: 100 });
      } else if (r < 0.56 && h.dialogs.length > 0) {
        const d = h.dialogs.splice(Math.floor(rng() * h.dialogs.length), 1)[0];
        if (rng() < 0.7) d.secondaryButton.action();
        else d.primaryButton.action();
      } else if (r < 0.64 && mounted && h.page.page === 'phone_hubs') {
        h.page.renamingHub = h.model.profile.id;
        h.page.hubDraft = `Name-${step}`;
        void h.page.saveHubName(h.model.profile);
      } else if (r < 0.90) {
        const pools = [
          [h.scanCalls, (c) => c.deferred.resolve({ totalBytes: step * 10, clearableBytes: 10, buckets: [] })],
          [h.clearBucketCalls, (c) => c.deferred.resolve()],
          [h.clearAllCalls, (c) => c.deferred.resolve()],
          [h.workoutGetCalls, (c) => c.deferred.resolve(rng() < 0.5)],
          [h.workoutAccessCalls, (c) => c.deferred.resolve(new h.WorkoutAccessResult('granted', 0))],
          [h.workoutReqCalls, (c) => c.deferred.resolve(new h.WorkoutAccessResult(rng() < 0.7 ? 'granted' : 'not_granted', 0))],
          [h.workoutSetCalls, (c) => c.deferred.resolve(true)],
          [h.renameCalls, (c) => c.deferred.resolve()]
        ].filter(([arr]) => arr.length > 0);
        if (pools.length > 0) {
          const [arr, finish] = pools[Math.floor(rng() * pools.length)];
          const item = arr.splice(Math.floor(rng() * arr.length), 1)[0];
          if (rng() < 0.15) item.deferred.reject(new Error('io_fail'));
          else finish(item);
        }
      } else if (r >= 0.94 && mounted) {
        mounted = false;
        h.page.aboutToDisappear();
      }
      await tick();
    }

    // Drain everything
    for (const arr of [h.scanCalls, h.clearBucketCalls, h.clearAllCalls, h.workoutGetCalls, h.workoutAccessCalls, h.workoutReqCalls, h.workoutSetCalls, h.renameCalls]) {
      while (arr.length > 0) arr.shift().deferred.reject(new Error('drain'));
    }
    await tick();
    await tick();
    assert.equal(h.page.clearingBucket, '', `seed=${seed}: clearingBucket deadlocked`);
    assert.equal(h.page.workoutReportsSaving, false, `seed=${seed}: workoutReportsSaving deadlocked`);
    assert.equal(h.page.hubSaving, false, `seed=${seed}: hubSaving deadlocked`);

    if (mounted) h.page.aboutToDisappear();
    const clearsBefore = h.clearBucketCalls.length + h.clearAllCalls.length;
    for (const d of h.dialogs) d.secondaryButton.action();
    await tick();
    assert.equal(h.clearBucketCalls.length + h.clearAllCalls.length, clearsBefore, `seed=${seed}: stale clear dialog ran after unmount`);
  }
});
