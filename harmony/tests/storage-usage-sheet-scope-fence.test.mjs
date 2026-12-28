import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as StorageUsageMap from '../entry/src/main/ets/core/StorageUsageMap.ts';

const sheetPath = new URL('../entry/src/main/ets/components/StorageUsageSheet.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function loadStorageUsageHarness({ onCall, machines } = {}) {
  const source = readFileSync(sheetPath, 'utf8');
  const constStart = source.indexOf('const SCAN_POLL_MS =');
  const structStart = source.indexOf('@ComponentV2\nexport struct StorageUsageSheet {');
  const bodyStart = source.indexOf('  private mounted:', structStart);
  const firstBuilder = source.indexOf('  @Builder machinePicker()', structStart);
  assert.ok(constStart > 0 && structStart > constStart && bodyStart > structStart && firstBuilder > bodyStart);

  const constSrc = source.slice(constStart, structStart);
  const methodsSrc = source
    .slice(bodyStart, firstBuilder)
    .replace(/@Monitor\([^\n]*\)\s*/g, '');

  const calls = [];
  const dialogs = [];
  const haptics = [];

  class FakeHttpFailure extends Error {
    constructor(status, code = '', rawBody = '', message = 'http_error') {
      super(message);
      this.status = status;
      this.code = code;
      this.rawBody = rawBody;
    }
  }

  const Wire = {
    payload(keys, vals) {
      const obj = {};
      for (let i = 0; i < keys.length; i++) obj[keys[i]] = vals[i];
      return obj;
    },
    bool(obj, key, fallback = false) {
      return typeof obj?.[key] === 'boolean' ? obj[key] : fallback;
    }
  };

  function makeModel({ id, scope = `scope:${id}`, gen = 1, rows = [] }) {
    let currentGen = gen;
    let currentScope = scope;
    const model = {
      profile: { id, manager: 'mgr-1' },
      connected: true,
      demo: false,
      mainMachineId: rows[0]?.id || '',
      directoryMachines: rows,
      machines: rows,
      connectionGeneration: () => currentGen,
      scope: () => currentScope,
      owns: (g, s) => g === currentGen && s === currentScope,
      machineName: (mid) => rows.find((r) => r.id === mid)?.title || mid,
      directoryOwnerFor: (row) => row?._owner || model,
      repo: () => ({
        call(path, method = 'GET', body) {
          calls.push({ modelId: model.profile.id, path, method, body });
          if (onCall) return onCall({ model, path, method, body });
          return Promise.resolve({});
        }
      }),
      _setScope(nextScope, nextGen = currentGen + 1) {
        currentScope = nextScope;
        currentGen = nextGen;
      }
    };
    return model;
  }

  const Haptics = {
    tap: () => haptics.push('tap'),
    selection: () => haptics.push('selection')
  };

  const tr = (k) => k;
  const trError = (k) => k;
  const formatCount = (_tr, _one, other, n) => `${other}:${n}`;
  const formatCountWith = (_tr, _one, other, n) => `${other}:${n}`;

  const wrapped = `${constSrc}
class Harness {
  model;
  initialMachine = undefined;
  selectedMachineId = '';
  selectedMachineKey = '';
  currentPath = '';
  report = undefined;
  loading = false;
  pullRefreshing = false;
  pressedBarId = '';
  scanning = false;
  errorInfo = undefined;
  paneWidth = 400;
  actionBusy = false;
  statusBanner = '';
  statusBannerTone = 'info';
  pendingTrashIds = [];
  pendingTrashBytes = 0;
  offloadProviders = [];
  activeProvider = undefined;
  offloadInventory = undefined;
  offloadJobId = '';
  offloadJobProvider = undefined;
  offloadJob = undefined;
  constructor(model) {
    this.model = model;
  }
  getUIContext() {
    return {
      showAlertDialog(opts) {
        dialogs.push(opts);
      }
    };
  }
${methodsSrc}
}`;

  const apiNames = Object.keys(StorageUsageMap);
  const apiValues = apiNames.map((k) => StorageUsageMap[k]);

  const Harness = new Function(
    'dialogs',
    'Wire',
    'HttpFailure',
    'Haptics',
    'tr',
    'trError',
    'formatCount',
    'formatCountWith',
    ...apiNames,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(dialogs, Wire, FakeHttpFailure, Haptics, tr, trError, formatCount, formatCountWith, ...apiValues);

  const defaultMachines = machines || [
    { id: 'mac-a', group: 'hub-1', manager: 'mgr-1', title: 'Mac A' },
    { id: 'mac-b', group: 'hub-1', manager: 'mgr-1', title: 'Mac B' }
  ];
  const model = makeModel({ id: 'hub-1', rows: defaultMachines });
  const harness = new Harness(model);
  harness.mounted = true;
  harness.lastScope = model.scope();
  harness.selectedMachineId = defaultMachines[0].id;
  harness.selectedMachineKey = StorageUsageMap.storageMachineKey({
    id: defaultMachines[0].id,
    group: defaultMachines[0].group,
    manager: defaultMachines[0].manager,
    title: defaultMachines[0].title
  });

  function switchMachine(row) {
    harness.selectedMachineId = row.id;
    harness.selectedMachineKey = StorageUsageMap.storageMachineKey({
      id: row.id,
      group: row.group,
      manager: row.manager,
      title: row.title
    });
    harness.report = undefined;
    harness.pendingTrashIds = [];
    harness.pendingTrashBytes = 0;
    harness.offloadJobId = '';
    harness.offloadJobProvider = undefined;
    harness.offloadJob = undefined;
    harness.clearOffloadPoll();
    if (typeof harness.onSelectedMachineChanged === 'function') {
      harness.onSelectedMachineChanged();
    }
  }

  return { harness, model, calls, dialogs, switchMachine, makeModel, defaultMachines };
}

test('StorageUsageSheet refuses to trash or clean Machine B when user switches machines after opening dialog or during dry-run', async () => {
  const dryRunGate = createDeferred();
  const { harness, calls, dialogs, switchMachine, defaultMachines } = loadStorageUsageHarness({
    onCall: ({ path }) => {
      if (path.includes('/trash')) return dryRunGate.promise;
      return Promise.resolve({ freed_bytes: 1024, items: [{ status: 'cleaned' }] });
    }
  });

  const nodeA = { path: '/Users/alice/Downloads/big.iso', display: 'big.iso', bytes: 4096, cache_id: 'cache-a' };

  // 1. Confirmation dialog opened for Clean Cache on Machine A, then user switches to Machine B before confirming.
  harness.confirmCleanCache(nodeA);
  assert.equal(dialogs.length, 1);
  switchMachine(defaultMachines[1]);
  dialogs[0].secondaryButton.action();
  await Promise.resolve();
  const cleanupCalls = calls.filter((c) => c.path.includes('/cleanup'));
  assert.equal(cleanupCalls.length, 0, 'confirming stale Clean Cache dialog after switching to Machine B must not clean Machine B');

  // 2. Dry-run Trash preview starts on Machine A, user switches to Machine B before dry-run returns.
  switchMachine(defaultMachines[0]);
  const previewPromise = harness.previewAndConfirmTrash(nodeA);
  switchMachine(defaultMachines[1]);
  dryRunGate.resolve({ items: [{ status: 'preview', path: nodeA.path, display: 'big.iso', bytes: 4096 }] });
  await previewPromise;
  assert.equal(dialogs.length, 1, 'stale Trash dry-run preview after switching to Machine B must not open confirmation dialog');
});

test('StorageUsageSheet discards in-flight executeTrash result after switching to another machine', async () => {
  const trashGate = createDeferred();
  const { harness, calls, switchMachine, defaultMachines } = loadStorageUsageHarness({
    onCall: ({ path, method }) => {
      if (method === 'POST' && path.includes('/trash')) return trashGate.promise;
      return Promise.resolve({});
    }
  });

  const inFlight = harness.executeTrash('/Users/alice/tmp/a.bin');
  switchMachine(defaultMachines[1]);
  trashGate.resolve({
    machine_id: 'mac-a',
    pending_bytes: 8192,
    items: [{ status: 'trashed', path: '/Users/alice/tmp/a.bin', trash_id: 'trash-from-mac-a', bytes: 8192 }]
  });
  await inFlight;

  assert.deepEqual(harness.pendingTrashIds, [], 'Machine A trash_ids must not leak into Machine B pendingTrashIds');
  assert.equal(harness.pendingTrashBytes, 0, 'Machine A pending bytes must not leak into Machine B');
  assert.equal(
    calls.filter((c) => c.path.includes('mac-b')).length,
    0,
    'Machine A trash completion must not trigger usage rescan on Machine B'
  );
});

test('StorageUsageSheet fences loadOffloadState by Hub owner and selectedMachineKey even when machineId collides across Hubs', async () => {
  const hubAProviders = createDeferred();
  const rowA = { id: 'shared-mac', group: 'hub-a', manager: 'mgr-1', title: 'Studio A' };
  const rowB = { id: 'shared-mac', group: 'hub-b', manager: 'mgr-1', title: 'Studio B' };
  const { harness, makeModel } = loadStorageUsageHarness({
    machines: [rowA, rowB],
    onCall: ({ model, path }) => {
      if (model.profile.id === 'hub-a' && path.includes('/-/offload?')) return hubAProviders.promise;
      if (model.profile.id === 'hub-b' && path.includes('/-/offload?')) {
        return Promise.resolve({ providers: [{ extension: 'ext-b', id: 'prov-b', name: 'Hub B Drive', kinds: ['dir'], restore: true }] });
      }
      if (model.profile.id === 'hub-b' && path.includes('/inventory')) {
        return Promise.resolve({ state: 'ready', items: [{ id: 'item-b', name: 'B Archive', bytes: 100, restorable: true }] });
      }
      return Promise.resolve({ state: 'ready', items: [] });
    }
  });

  const modelA = makeModel({ id: 'hub-a', rows: [rowA] });
  const modelB = makeModel({ id: 'hub-b', rows: [rowB] });
  rowA._owner = modelA;
  rowB._owner = modelB;

  harness.model = modelA;
  harness.selectedMachineId = 'shared-mac';
  harness.selectedMachineKey = StorageUsageMap.storageMachineKey(rowA);

  const staleLoad = harness.loadOffloadState(false);

  // Switch to Hub B with a machine that has the exact same machineId ('shared-mac').
  harness.model = modelB;
  harness.selectedMachineId = 'shared-mac';
  harness.selectedMachineKey = StorageUsageMap.storageMachineKey(rowB);
  await harness.loadOffloadState(false);

  // Now Hub A's earlier provider response resolves late.
  hubAProviders.resolve({ providers: [{ extension: 'ext-a', id: 'prov-a', name: 'Hub A Drive', kinds: ['dir'], restore: true }] });
  await staleLoad;

  assert.equal(harness.activeProvider?.id, 'prov-b', 'stale Hub A offload providers must not overwrite Hub B providers');
  assert.equal(harness.offloadInventory?.items?.[0]?.id, 'item-b', 'Hub B offload inventory must remain intact');
});

test('StorageUsageSheet discards in-flight executeOffloadRun job start after switching machines', async (t) => {
  const runGate = createDeferred();
  const { harness, calls, switchMachine, defaultMachines } = loadStorageUsageHarness({
    onCall: ({ path, method }) => {
      if (method === 'POST' && path.includes('/run')) return runGate.promise;
      return Promise.resolve({});
    }
  });
  t.after(() => harness.aboutToDisappear());

  const provider = { extension: 'ext', id: 'prov', name: 'Drive', key: 'ext/prov', kinds: ['dir'], restore: true };
  const inFlight = harness.executeOffloadRun(provider, 'offload', ['/Users/alice/archive'], [], false);
  switchMachine(defaultMachines[1]);
  runGate.resolve({ job: 'job-from-mac-a', items: [] });
  await inFlight;

  assert.equal(harness.offloadJobId, '', 'Machine A offload job must not attach to Machine B after machine switch');
  assert.equal(
    calls.filter((c) => c.path.includes('mac-b')).length,
    0,
    'Machine A offload job start must not poll Machine B'
  );
});
