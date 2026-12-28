import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as StorageUsageMap from '../entry/src/main/ets/core/StorageUsageMap.ts';

const sheetPath = new URL('../entry/src/main/ets/components/StorageUsageSheet.ets', import.meta.url);

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

function loadHarness({ onCall, machines } = {}) {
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

  function makeModel({ id = 'hub-1', scope = `scope:${id}`, gen = 1, rows = [] } = {}) {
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
        call(path, method = 'GET', body, idemp, admit, ...rest) {
          calls.push({ modelId: model.profile.id, path, method, body, admit });
          if (onCall) return onCall({ model, path, method, body, admit, rest });
          return Promise.resolve({});
        }
      }),
      bumpGen() { currentGen++; return currentGen; },
      setScope(nextScope, nextGen = currentGen + 1) {
        currentScope = nextScope;
        currentGen = nextGen;
        model.profile = { id: nextScope.split(':')[1] || nextScope, manager: 'mgr-1' };
      }
    };
    return model;
  }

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
    return { showAlertDialog(opts) { dialogs.push(opts); } };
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
  )(
    dialogs,
    Wire,
    FakeHttpFailure,
    { tap() {}, selection() {} },
    (k) => k,
    (k) => k,
    (_tr, _one, other, n) => `${other}:${n}`,
    (_tr, _one, other, n) => `${other}:${n}`,
    ...apiValues
  );

  const defaultMachines = machines || [
    { id: 'mac-a', group: 'hub-1', manager: 'mgr-1', title: 'Mac A' },
    { id: 'mac-b', group: 'hub-1', manager: 'mgr-1', title: 'Mac B' }
  ];
  const model = makeModel({ id: 'hub-1', rows: defaultMachines });
  const harness = new Harness(model);
  return { harness, model, calls, dialogs, defaultMachines, FakeHttpFailure };
}

test('loadUsage() must not wedge loading=true when connectionGeneration bumps mid-load', async (t) => {
  const usageGate = deferred();
  const { harness, model } = loadHarness({
    onCall: ({ path }) => (path.includes('/storage') ? usageGate.promise : Promise.resolve({}))
  });
  t.after(() => harness.aboutToDisappear());

  harness.aboutToAppear();
  assert.equal(harness.loading, true);

  // Same-Hub connection generation bump happens mid-GET without switching scopes.
  model.bumpGen();
  usageGate.resolve({ state: 'ready', home: '/Users/alice', node: { name: 'root', path: '/', bytes: 100, category: 'system', children: [] } });
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(harness.loading, false, 'loading must clear in finally when connectionGeneration bumps mid-load');
});

test('onSelectedMachineChanged resets Machine A pendingTrash, offloadInventory/providers/job, and scan timers', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { harness, defaultMachines } = loadHarness({
    onCall: ({ path }) => {
      if (path.includes('/storage')) {
        return Promise.resolve({ state: 'scanning', home: '/Users/alice', node: { name: 'root', path: '/', bytes: 100, category: 'system', children: [] } });
      }
      return Promise.resolve({});
    }
  });
  t.after(() => harness.aboutToDisappear());

  harness.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();

  // Populate Machine A state (pending trash, offload providers/inventory/job, active scan).
  harness.pendingTrashIds = ['trash-mac-a'];
  harness.pendingTrashBytes = 4096;
  harness.offloadProviders = [{ extension: 'ext', id: 'p1', name: 'Drive A', key: 'ext/p1', kinds: ['dir'], restore: true }];
  harness.activeProvider = harness.offloadProviders[0];
  harness.offloadInventory = { state: 'ready', items: [{ id: 'item-mac-a', name: 'A.tar', bytes: 100, restorable: true }] };
  harness.offloadJobId = 'job-mac-a';
  harness.offloadJobProvider = harness.activeProvider;
  harness.offloadJob = { state: 'running', phase: 'copy', done_bytes: 0, total_bytes: 100, freed_bytes: 0, error: '', items: [], fraction: 0, finished: false };

  // Switch selectedMachineKey to Machine B (e.g. via initialMachine update or syncDefaultMachine).
  harness.selectedMachineId = defaultMachines[1].id;
  harness.selectedMachineKey = StorageUsageMap.storageMachineKey(defaultMachines[1]);
  harness.onSelectedMachineChanged();

  assert.deepEqual(harness.pendingTrashIds, [], 'Machine A pendingTrashIds must not leak onto Machine B');
  assert.equal(harness.pendingTrashBytes, 0);
  assert.deepEqual(harness.offloadProviders, [], 'Machine A offloadProviders must not leak onto Machine B');
  assert.equal(harness.activeProvider, undefined, 'Machine A activeProvider must not leak onto Machine B');
  assert.equal(harness.offloadInventory, undefined, 'Machine A offloadInventory must not leak onto Machine B');
  assert.equal(harness.offloadJobId, '', 'Machine A offloadJobId must not leak onto Machine B');
  assert.equal(harness.offloadJob, undefined);
  assert.equal(harness.scanning, false, 'Machine A scanning state must reset on machine switch');
});

test('cancelOffloadJob serializes rapid double-taps and same-Hub disconnect releases actionBusy', async (t) => {
  const cancelGate = deferred();
  let deleteCalls = 0;
  const { harness, model } = loadHarness({
    onCall: ({ method }) => {
      if (method === 'DELETE') {
        deleteCalls++;
        return cancelGate.promise;
      }
      return Promise.resolve({});
    }
  });
  t.after(() => harness.aboutToDisappear());

  harness.aboutToAppear();
  harness.offloadJobId = 'job-1';
  harness.offloadJobProvider = { extension: 'ext', id: 'p1', name: 'Drive', key: 'ext/p1', kinds: ['dir'], restore: true };

  const c1 = harness.cancelOffloadJob();
  const c2 = harness.cancelOffloadJob();
  assert.equal(deleteCalls, 1, 'rapid double-tap on cancelOffloadJob must not send duplicate DELETE requests');

  // Same-Hub disconnect drops connection -> must release actionBusy on same scope.
  model.connected = false;
  model.bumpGen();
  harness.onContextChanged();
  assert.equal(harness.actionBusy, false, 'same-Hub disconnect must release actionBusy');

  cancelGate.resolve({ canceled: true });
  await Promise.all([c1, c2]);
  assert.equal(harness.actionBusy, false);
});

test('deterministic 50-seed interleaving: usage loads, trash/undo/purge, offload runs/cancels, machine switches, disconnects, and unmounts never wedge flags or leak machine state', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  for (let seed = 1; seed <= 50; seed++) {
    const rand = makeRng(seed);
    const pending = [];
    let draining = false;
    const provider = { extension: 'ext', id: 'p1', name: 'Drive', key: 'ext/p1', kinds: ['dir'], restore: true };

    const { harness, model, defaultMachines, FakeHttpFailure } = loadHarness({
      onCall: ({ path, method, admit }) => {
        const makeResp = () => {
          if (path.includes('/storage')) {
            return { state: rand() < 0.3 ? 'scanning' : 'ready', home: '/Users/alice', node: { name: 'root', path: '/', bytes: 100, category: 'system', children: [] } };
          }
          if (path.includes('/trash/undo')) return { restored: ['t1'] };
          if (path.includes('/trash/purge')) return { freed_bytes: 100, unsupported: false };
          if (path.includes('/trash')) return { pending_bytes: 100, items: [{ status: 'trashed', trash_id: `t-${seed}`, bytes: 100 }] };
          if (path.includes('/cleanup')) return { freed_bytes: 100, items: [{ status: 'cleaned' }] };
          if (path.includes('/-/offload?')) return { providers: [{ extension: 'ext', id: 'p1', name: 'Drive', kinds: ['dir'], restore: true }] };
          if (path.includes('/inventory')) return { state: 'ready', items: [] };
          if (path.includes('/run')) return { job: `job-${seed}`, items: [{ ok: true }] };
          if (method === 'DELETE') return { canceled: true };
          return { state: 'done', phase: 'done', done_bytes: 100, total_bytes: 100, freed_bytes: 100, items: [], finished: true };
        };
        if (draining) return Promise.resolve(makeResp());
        const d = deferred();
        pending.push({ path, method, admit, makeResp, d });
        return d.promise;
      }
    });

    harness.aboutToAppear();
    const ops = [];
    let hubIdx = 0;

    for (let step = 0; step < 30; step++) {
      const r = rand();
      if (r < 0.14) {
        ops.push(harness.loadUsage('', false));
      } else if (r < 0.24) {
        ops.push(harness.executeTrash('/Users/alice/tmp/f.bin'));
      } else if (r < 0.32) {
        ops.push(harness.executeUndoTrash());
      } else if (r < 0.40) {
        ops.push(harness.executeOffloadRun(provider, 'offload', ['/Users/alice/archive'], [], false));
      } else if (r < 0.48) {
        ops.push(harness.cancelOffloadJob());
      } else if (r < 0.58) {
        const nextRow = defaultMachines[step % 2];
        harness.selectedMachineId = nextRow.id;
        harness.selectedMachineKey = StorageUsageMap.storageMachineKey(nextRow);
        harness.onSelectedMachineChanged();
        assert.deepEqual(harness.pendingTrashIds, [], `seed ${seed}: switch must clear pendingTrashIds`);
        assert.deepEqual(harness.offloadProviders, [], `seed ${seed}: switch must clear offloadProviders`);
        assert.equal(harness.offloadJobId, '', `seed ${seed}: switch must clear offloadJobId`);
      } else if (r < 0.66) {
        model.connected = !model.connected;
        model.bumpGen();
        harness.onContextChanged();
      } else if (r < 0.74) {
        hubIdx++;
        model.setScope(`scope:hub-${hubIdx % 3}`);
        harness.onContextChanged();
      } else if (r < 0.80) {
        t.mock.timers.tick(1200);
        await Promise.resolve();
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const [req] = pending.splice(idx, 1);
        if (rand() < 0.35 || (req.admit && !req.admit())) {
          req.d.reject(new FakeHttpFailure(500, 'err'));
        } else {
          req.d.resolve(req.makeResp());
        }
        await Promise.resolve();
        await Promise.resolve();
      }
    }

    draining = true;
    while (pending.length > 0) {
      pending.shift().d.reject(new FakeHttpFailure(500, 'drain'));
      await Promise.resolve();
      await Promise.resolve();
    }
    await Promise.allSettled(ops);

    assert.equal(harness.loading, false, `seed ${seed}: loading wedged after drain`);
    assert.equal(harness.actionBusy, false, `seed ${seed}: actionBusy wedged after drain`);

    harness.aboutToDisappear();
    assert.equal(harness.loading, false, `seed ${seed}: loading must be false after unmount`);
    assert.equal(harness.actionBusy, false, `seed ${seed}: actionBusy must be false after unmount`);
    assert.equal(harness.scanning, false, `seed ${seed}: scanning must be false after unmount`);
  }
});
