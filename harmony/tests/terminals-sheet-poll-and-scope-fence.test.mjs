import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as FleetTerminals from '../entry/src/main/ets/core/FleetTerminals.ts';
import * as HomeTerminal from '../entry/src/main/ets/core/HomeTerminal.ts';

const sheetPath = new URL('../entry/src/main/ets/components/TerminalsSheet.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function loadTerminalsHarness({ onCall } = {}) {
  const source = readFileSync(sheetPath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct TerminalsSheet {');
  const bodyStart = source.indexOf('  private pollTimer:', structStart);
  const firstBuilder = source.indexOf('  @Builder renameTabBuilder()', structStart);
  assert.ok(structStart > 0 && bodyStart > structStart && firstBuilder > bodyStart);

  const methodsSrc = source
    .slice(bodyStart, firstBuilder)
    .replace(/@Monitor\([^\n]*\)\s*/g, '')
    .replace(/@Computed\s+/g, '');

  const calls = [];
  const dialogs = [];
  const haptics = [];
  const toasts = [];

  const Wire = {
    rows: (obj, key) => (Array.isArray(obj?.[key]) ? obj[key] : []),
    text: (obj, key) => (typeof obj?.[key] === 'string' ? obj[key] : ''),
    payload(keys, vals) {
      const o = {};
      for (let i = 0; i < keys.length; i++) o[keys[i]] = vals[i];
      return o;
    }
  };
  const ResourceRow = {
    from(data) {
      return { ...data };
    }
  };
  const Haptics = {
    tap: () => haptics.push('tap'),
    selection: () => haptics.push('selection'),
    success: () => haptics.push('success')
  };
  const toastCenter = {
    info: (m) => toasts.push({ kind: 'info', m }),
    success: (m) => toasts.push({ kind: 'success', m })
  };
  const tr = (k) => k;
  const trError = (k) => k;
  const formatCount = (_tr, _one, other, n) => `${other}:${n}`;
  const formatCountWith = (_tr, _one, other, n) => `${other}:${n}`;

  let currentGen = 1;
  let currentScope = 'scope:hub-1';
  const model = {
    profile: { id: 'hub-1', manager: 'mgr-1' },
    connected: true,
    demo: false,
    features: [FleetTerminals.PANE_NEW_SPACE_FEATURE],
    sessions: [],
    connectionGeneration: () => currentGen,
    scope: () => currentScope,
    owns: (g, s) => g === currentGen && s === currentScope,
    isAppInForeground: () => true,
    repo: () => ({
      call(path, method = 'GET', body) {
        calls.push({ path, method, body });
        if (onCall) return onCall({ path, method, body });
        return Promise.resolve({});
      }
    }),
    _bumpScope(nextScope = 'scope:hub-2') {
      currentScope = nextScope;
      currentGen++;
    }
  };

  const wrapped = `class Harness {
  model;
  machineId = 'mac-a';
  machineTitle = 'Mac A';
  onOpenSession = () => {};
  onOpenHomeSpace = () => {};
  onClose = () => {};
  env = { isCompactSlab: false };
  paneWidth = 400;
  hosts = [];
  rows = [];
  spaces = [];
  homeWorkspaceIds = [];
  hasHomeSpace = false;
  homeShellCount = 0;
  filterKind = 'all';
  loading = false;
  busy = false;
  errorText = '';
  renameTabOpen = false;
  renameTarget = undefined;
  renameTabDraft = '';
  renameErrorText = '';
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

  const fleetKeys = Object.keys(FleetTerminals);
  const fleetVals = fleetKeys.map((k) => FleetTerminals[k]);
  const homeKeys = Object.keys(HomeTerminal);
  const homeVals = homeKeys.map((k) => HomeTerminal[k]);

  const Harness = new Function(
    'dialogs',
    'Wire',
    'ResourceRow',
    'Haptics',
    'toastCenter',
    'tr',
    'trError',
    'formatCount',
    'formatCountWith',
    ...fleetKeys,
    ...homeKeys,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(dialogs, Wire, ResourceRow, Haptics, toastCenter, tr, trError, formatCount, formatCountWith, ...fleetVals, ...homeVals);

  const harness = new Harness(model);
  return { harness, model, calls, dialogs, haptics, toasts };
}

const SAMPLE_PANES_RESPONSE = {
  hosts: [
    {
      kind: 'tmux',
      workspaces: [{ id: 'ws-1', label: 'Main', cwd: '~/work', number: 1 }],
      tabs: [{ id: 'tab-1', workspace_id: 'ws-1', label: 'Shell', number: 1 }],
      panes: [{ pane: '%1', tab_id: 'tab-1', workspace_id: 'ws-1', title: 'bash', status: 'idle', cwd: '~/work' }]
    }
  ]
};

test('TerminalsSheet 5s background poll does not starve a slow in-flight loadPanes or wedge loading spinner', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const slowLoad = createDeferred();
  const { harness, calls } = loadTerminalsHarness({
    onCall: ({ path, method }) => {
      if (method === 'GET' && path.includes('/panes')) return slowLoad.promise;
      return Promise.resolve({});
    }
  });
  t.after(() => harness.aboutToDisappear());

  harness.aboutToAppear();
  assert.equal(harness.loading, true);
  assert.equal(calls.length, 1);

  // 5 seconds elapse while the initial GET /panes is still pending.
  t.mock.timers.tick(5000);
  assert.equal(calls.length, 1, '5s poll must not start an overlapping loadPanes while one is in flight');

  // Initial slow request completes after 5s.
  slowLoad.resolve(SAMPLE_PANES_RESPONSE);
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(harness.loading, false, 'loading spinner must clear once slow initial load resolves');
  assert.equal(harness.rows.length, 1, 'slow initial load must populate terminal rows instead of being discarded by poll');
});

test('TerminalsSheet fences previewCloseFinished and confirmClosePane dialogs across unmount and machine switch', async () => {
  const previewGate = createDeferred();
  const { harness, calls, dialogs } = loadTerminalsHarness({
    onCall: ({ path }) => {
      if (path.includes('/close_finished')) return previewGate.promise;
      return Promise.resolve({});
    }
  });

  harness.mounted = true;

  // 1. User taps Close Finished on mac-a, then closes the sheet before preview returns.
  const previewPromise = harness.previewCloseFinished();
  harness.aboutToDisappear();
  previewGate.resolve({ closed: [{ pane: '%1' }] });
  await previewPromise;
  assert.equal(dialogs.length, 0, 'previewCloseFinished must not open AlertDialog after unmount');

  // 2. Dialog opened on mac-a, then machineId switches to mac-b before Confirm.
  harness.mounted = true;
  harness.confirmClosePane({ pane: { pane: '%1', title: 'bash' }, tabLabel: 'Shell', host: 'tmux' });
  assert.equal(dialogs.length, 1);
  harness.machineId = 'mac-b';
  dialogs[0].secondaryButton.action();
  await Promise.resolve();
  assert.equal(
    calls.filter((c) => c.path.includes('mac-b')).length,
    0,
    'confirming stale Close Pane dialog after machineId switch must not close pane on mac-b'
  );
});

test('TerminalsSheet skips post-unmount haptics and follow-up GET /panes after executeClosePane resolves', async () => {
  const closeGate = createDeferred();
  const { harness, calls, haptics } = loadTerminalsHarness({
    onCall: ({ path }) => {
      if (path.includes('/panes/close')) return closeGate.promise;
      return Promise.resolve(SAMPLE_PANES_RESPONSE);
    }
  });

  harness.mounted = true;
  const closing = harness.executeClosePane('%1');
  harness.aboutToDisappear();
  closeGate.resolve({});
  await closing;

  assert.equal(haptics.length, 0, 'executeClosePane must not fire Haptics.success after unmount');
  assert.equal(
    calls.filter((c) => c.method === 'GET').length,
    0,
    'executeClosePane must not issue follow-up loadPanes network call after unmount'
  );
});

test('TerminalsSheet ignores stale loadPanes rejection after Hub scope switch', async () => {
  const paneGate = createDeferred();
  const { harness, model } = loadTerminalsHarness({
    onCall: () => paneGate.promise
  });

  harness.mounted = true;
  const loading = harness.loadPanes(true);
  model._bumpScope('scope:hub-2');
  paneGate.reject(new Error('old_hub_timeout'));
  await loading;

  assert.equal(harness.errorText, '', 'stale loadPanes failure from previous Hub scope must not populate errorText');
});
