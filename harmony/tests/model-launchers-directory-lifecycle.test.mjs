import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

const sourcePath = new URL('../entry/src/main/ets/components/ModelLaunchersDirectory.ets', import.meta.url);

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

function loadDirectoryHarness() {
  const src = readFileSync(sourcePath, 'utf8');
  const start = src.indexOf('export struct ModelLaunchersDirectory {');
  assert.notEqual(start, -1, 'missing ModelLaunchersDirectory');
  const builderStart = src.indexOf('\n  @Builder private launcherRowCard(', start);
  assert.notEqual(builderStart, -1, 'missing @Builder private launcherRowCard');

  const body = src.slice(start + 'export struct ModelLaunchersDirectory {'.length, builderStart)
    .replace(/@Monitor\([^)]*\)\s*/g, '')
    .replace(/@Require\s+/g, '')
    .replace(/@Param\s+/g, '')
    .replace(/@Event\s+/g, '')
    .replace(/@Local\s+/g, '')
    .replace(/:\s*NativeEnvironment\s*=\s*nativeEnvironment;/g, ': any = {};');

  const classSrc = `class ModelLaunchersDirectory {\n${body}\n}`;
  const jsCode = stripTypeScriptTypes(classSrc, { mode: 'transform' });

  const toasts = [];
  const haptics = [];
  const deps = {
    tr: (k) => k,
    cursorPermissionModes: ['default', 'acceptEdits', 'bypassPermissions'],
    needsCursorModelConfigTierProbe: () => true,
    resolveAuthoritativeCursorPermissionTier: (_t, _e, persisted) => persisted || 'ask',
    unifiedPermissionTierTitleKey: (m) => m,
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
    settingsV2StateStore: {
      snapshotFor: () => ({ permission_tier: 'auto', permission_tier_explicit: false }),
      ingestAssistantRecord: () => {}
    },
    Wire: {
      text: (r, k, fb = '') => (r && typeof r[k] === 'string' ? r[k] : fb),
      object: (r, k) => (r && typeof r[k] === 'object' && r[k] !== null ? r[k] : {}),
      payload: (keys, values) => {
        const out = {};
        keys.forEach((k, i) => { out[k] = values[i]; });
        return out;
      }
    },
    parseLauncherView: (row) => row,
    groupLaunchersForDirectory: () => ({ managed: [], rcFiles: [], onPath: [], builtin: [], hidden: [], totalMatched: 0 }),
    parseLauncherSyncList: () => [],
    parseLauncherQuota: (raw) => raw,
    parseLauncherCheck: (raw) => raw
  };

  const factory = new Function(
    ...Object.keys(deps),
    `${jsCode}\nreturn ModelLaunchersDirectory;`
  );
  return { ModelLaunchersDirectory: factory(...Object.values(deps)), toasts, haptics };
}

function makeModelAndWorkspace(overrides = {}) {
  let gen = 1;
  let scope = 'hub-1|mgr-1';
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1', manager: 'mgr-1' },
    scope: () => scope,
    connectionGeneration: () => gen,
    owns: (g, s) => g === gen && s === scope,
    repo: () => ({
      call: overrides.repoCall || (() => Promise.resolve({}))
    }),
    switchHub: (nextId) => {
      gen++;
      scope = `${nextId}|mgr-1`;
      model.profile = { id: nextId, manager: 'mgr-1' };
    }
  };

  const workspace = {
    machineRows: [],
    launchers: [],
    launchersSync: [],
    launcherDetail: {},
    selectedMachine: '',
    healthResult: {},
    capture: (target = '') => ({ target, gen, scope }),
    selectLauncher: () => {},
    reloadLauncherDetail: () => Promise.resolve(),
    loadLauncherQuota: overrides.loadLauncherQuota || (() => Promise.resolve({ supported: true })),
    checkLauncher: overrides.checkLauncher || (() => Promise.resolve(true)),
    restoreLauncher: overrides.restoreLauncher || (() => Promise.resolve(true)),
    deleteLauncher: overrides.deleteLauncher || (() => Promise.resolve(true))
  };

  return { model, workspace };
}

test('switching launchers while loadQuota and runCheck are in flight does not block or cross-contaminate Launcher B', async () => {
  const quotaADeferred = createDeferred();
  const quotaBDeferred = createDeferred();
  const checkADeferred = createDeferred();
  const quotaRequests = [];
  const { ModelLaunchersDirectory } = loadDirectoryHarness();
  const { model, workspace } = makeModelAndWorkspace({
    loadLauncherQuota: (_snap, name) => {
      quotaRequests.push(name);
      return name === 'launcher-a' ? quotaADeferred.promise : quotaBDeferred.promise;
    },
    checkLauncher: async (_snap, name) => {
      if (name === 'launcher-a') {
        await checkADeferred.promise;
        workspace.healthResult = { ok: false, launcher: 'launcher-a' };
        return true;
      }
      workspace.healthResult = { ok: true, launcher: 'launcher-b' };
      return true;
    }
  });

  const dir = new ModelLaunchersDirectory();
  dir.model = model;
  dir.workspace = workspace;
  if (typeof dir.aboutToAppear === 'function') dir.aboutToAppear();

  // Open Launcher A -> triggers loadQuota('launcher-a'), also start runCheck('launcher-a').
  dir.openDetail({ name: 'launcher-a', kind: 'launcher', agent: 'claude' });
  const checkAPromise = dir.runCheck('launcher-a');
  assert.deepEqual(quotaRequests, ['launcher-a']);

  // Immediately switch to Launcher B while Launcher A's quota & check are still in flight.
  dir.openDetail({ name: 'launcher-b', kind: 'launcher', agent: 'claude' });
  assert.deepEqual(
    quotaRequests,
    ['launcher-a', 'launcher-b'],
    'opening Launcher B while Launcher A quota is in flight must still request Launcher B quota'
  );

  // Launcher A's quota and check arrive late.
  quotaADeferred.resolve({ source: 'launcher-a-quota' });
  checkADeferred.resolve();
  await checkAPromise;
  await flushMicrotasks();

  assert.equal(dir.quotaAnswer, undefined, 'late Launcher A quota must not overwrite Launcher B quotaAnswer');
  assert.equal(dir.checkResult, undefined, 'late Launcher A check must not overwrite Launcher B checkResult');

  // Launcher B's quota arrives and applies cleanly.
  quotaBDeferred.resolve({ source: 'launcher-b-quota' });
  await flushMicrotasks();
  assert.deepEqual(dir.quotaAnswer, { source: 'launcher-b-quota' });

  if (typeof dir.aboutToDisappear === 'function') dir.aboutToDisappear();
});

test('saveCursorDefaultMode fences against Hub switch with same launcher name and detail dismissal', async () => {
  const putDeferred = createDeferred();
  const { ModelLaunchersDirectory, toasts } = loadDirectoryHarness();
  const { model, workspace } = makeModelAndWorkspace({
    repoCall: () => putDeferred.promise
  });

  let refreshCount = 0;
  const dir = new ModelLaunchersDirectory();
  dir.model = model;
  dir.workspace = workspace;
  dir.onRefresh = () => { refreshCount++; };
  if (typeof dir.aboutToAppear === 'function') dir.aboutToAppear();

  const cursorLauncher = { name: 'cursor', kind: 'api', agent: 'cursor', default_permission_mode: 'default' };
  dir.openDetail(cursorLauncher);
  const savePromise = dir.saveCursorDefaultMode(cursorLauncher, 'bypassPermissions');
  assert.equal(dir.savingCursorMode, true);

  // Hub switches while PUT /api/v1/launchers/cursor is in flight (both Hubs have a launcher named 'cursor').
  model.switchHub('hub-2');
  workspace.launcherDetail = { name: 'cursor', default_permission_mode: 'acceptEdits', hub: 'hub-2' };

  putDeferred.resolve({ launcher: { name: 'cursor', default_permission_mode: 'bypassPermissions', hub: 'hub-1' } });
  await savePromise;
  await flushMicrotasks();

  assert.equal(dir.cursorModeOverride, '', 'late Hub-1 saveCursorDefaultMode must not set cursorModeOverride on Hub-2');
  assert.equal(workspace.launcherDetail.hub, 'hub-2', 'late Hub-1 response must not overwrite Hub-2 workspace.launcherDetail');
  assert.equal(toasts.length, 0, 'late Hub-1 save must not show saved toast on Hub-2');
  assert.equal(refreshCount, 0, 'late Hub-1 save must not trigger onRefresh on Hub-2');

  if (typeof dir.aboutToDisappear === 'function') dir.aboutToDisappear();
});

test('deleteOrHide and restore deduplicate concurrent calls and do not close a newly opened launcher detail sheet', async () => {
  const deleteDeferred = createDeferred();
  let deleteCalls = 0;
  const { ModelLaunchersDirectory, haptics } = loadDirectoryHarness();
  const { model, workspace } = makeModelAndWorkspace({
    deleteLauncher: () => {
      deleteCalls++;
      return deleteDeferred.promise;
    }
  });

  let refreshCount = 0;
  const dir = new ModelLaunchersDirectory();
  dir.model = model;
  dir.workspace = workspace;
  dir.onRefresh = () => { refreshCount++; };
  if (typeof dir.aboutToAppear === 'function') dir.aboutToAppear();

  const launcherA = { name: 'launcher-a', kind: 'api', agent: 'claude' };
  const launcherB = { name: 'launcher-b', kind: 'api', agent: 'claude' };
  dir.openDetail(launcherA);

  // Double-tap deleteOrHide -> must only send one request.
  const firstDelete = dir.deleteOrHide(launcherA);
  const secondDelete = dir.deleteOrHide(launcherA);
  assert.equal(deleteCalls, 1, 'concurrent deleteOrHide taps must be deduplicated');

  // User switches to Launcher B before Launcher A's delete resolves.
  dir.openDetail(launcherB);
  assert.equal(dir.detailOpen, true);

  deleteDeferred.resolve(true);
  await Promise.all([firstDelete, secondDelete]);
  await flushMicrotasks();

  assert.equal(dir.detailOpen, true, 'stale deleteOrHide for Launcher A must not close Launcher B detail sheet');
  assert.equal(refreshCount, 0, 'stale deleteOrHide for Launcher A must not fire onRefresh after switching to Launcher B');
  assert.equal(haptics.length, 0, 'stale deleteOrHide must not trigger haptics after switching');

  if (typeof dir.aboutToDisappear === 'function') dir.aboutToDisappear();
});

test('probeCursorUnifiedTier drops late responses after unmount or detail dismissal', async () => {
  const probeDeferred = createDeferred();
  const { ModelLaunchersDirectory } = loadDirectoryHarness();
  const { model, workspace } = makeModelAndWorkspace({
    repoCall: (path) => {
      if (path === '/api/v1/model-config') return probeDeferred.promise;
      return Promise.resolve({});
    }
  });

  const dir = new ModelLaunchersDirectory();
  dir.model = model;
  dir.workspace = workspace;
  if (typeof dir.aboutToAppear === 'function') dir.aboutToAppear();

  dir.openDetail({ name: 'cursor', kind: 'api', agent: 'cursor' });
  // Dismiss detail / unmount while /api/v1/model-config is still in flight.
  if (typeof dir.aboutToDisappear === 'function') dir.aboutToDisappear();
  else dir.detailOpen = false;

  probeDeferred.resolve({ permission_tier: 'full' });
  await flushMicrotasks();

  assert.equal(dir.persistedModelTier, '', 'late cursor tier probe after unmount must not mutate persistedModelTier');
});
