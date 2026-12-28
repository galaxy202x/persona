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

function flushMicrotasks() {
  return new Promise((resolve) => setImmediate(resolve));
}

function loadHarness({ onCall } = {}) {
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
  const ResourceRow = { from: (data) => ({ ...data }) };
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
  const trError = (k) => `err:${k}`;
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
      call(path, method = 'GET', body, contentType, admit) {
        calls.push({ path, method, body, hasAdmit: typeof admit === 'function', admit });
        if (onCall) return onCall({ path, method, body, admit });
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
  constructor(model) { this.model = model; }
  getUIContext() {
    return { showAlertDialog(opts) { dialogs.push(opts); } };
  }
${methodsSrc}
}`;

  const fleetKeys = Object.keys(FleetTerminals);
  const fleetVals = fleetKeys.map((k) => FleetTerminals[k]);
  const homeKeys = Object.keys(HomeTerminal);
  const homeVals = homeKeys.map((k) => HomeTerminal[k]);

  const Harness = new Function(
    'dialogs', 'Wire', 'ResourceRow', 'Haptics', 'toastCenter', 'tr', 'trError', 'formatCount', 'formatCountWith',
    ...fleetKeys, ...homeKeys,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(dialogs, Wire, ResourceRow, Haptics, toastCenter, tr, trError, formatCount, formatCountWith, ...fleetVals, ...homeVals);

  return { harness: new Harness(model), model, calls, dialogs, haptics, toasts };
}

function tabRow(tabId, tabLabel) {
  return {
    id: `tmux:${tabId}:%1`,
    host: 'tmux',
    kind: 'plain',
    tabLabel,
    canRenameTab: true,
    canClose: true,
    pane: { pane: '%1', tab_id: tabId, workspace_id: 'ws-1', title: tabLabel, status: 'idle', cwd: '~' }
  };
}

test('stale Tab A submitRenameTab resolution or failure never closes or corrupts Tab B rename sheet', async (t) => {
  const gate1 = createDeferred();
  const gate2 = createDeferred();
  let renameCount = 0;
  const { harness } = loadHarness({
    onCall: ({ path, method }) => {
      if (method === 'POST' && path.includes('/tabs/rename')) {
        renameCount++;
        return renameCount === 1 ? gate1.promise : gate2.promise;
      }
      return Promise.resolve({ hosts: [] });
    }
  });
  t.after(() => harness.aboutToDisappear());
  harness.mounted = true;

  // Case 1: Tab A rename succeeds after user switched rename sheet to Tab B.
  harness.openRenameTab(tabRow('tab-a', 'Shell A'));
  harness.renameTabDraft = 'Renamed A';
  const req1 = harness.submitRenameTab();
  await flushMicrotasks();

  // User dismisses Tab A rename sheet and opens Tab B rename sheet.
  harness.openRenameTab(tabRow('tab-b', 'Shell B'));
  assert.equal(harness.renameTabOpen, true);
  assert.equal(harness.renameTarget.tabId, 'tab-b');

  gate1.resolve({});
  await req1;
  assert.equal(harness.renameTabOpen, true, 'Tab A late resolve must not slam shut Tab B rename sheet');
  assert.equal(harness.renameTarget.tabId, 'tab-b');
  assert.equal(harness.renameTabDraft, 'Shell B');

  // Case 2: Tab A rename fails after user switched rename sheet to Tab B.
  harness.openRenameTab(tabRow('tab-a', 'Shell A'));
  harness.renameTabDraft = 'Renamed A Again';
  const req2 = harness.submitRenameTab();
  await flushMicrotasks();

  harness.openRenameTab(tabRow('tab-b', 'Shell B'));
  gate2.reject(new Error('tab_a_rename_failed'));
  await req2;
  assert.equal(harness.renameErrorText, '', 'Tab A late failure must not inject error into Tab B rename sheet');
  assert.equal(harness.renameTabOpen, true);
});

test('same-generation disconnect+reconnect fences pre-disconnect mutations and offline guards block close/rename', async (t) => {
  const previewGate = createDeferred();
  const { harness, model, calls, dialogs } = loadHarness({
    onCall: ({ path }) => {
      if (path.includes('/close_finished')) return previewGate.promise;
      return Promise.resolve({ hosts: [] });
    }
  });
  t.after(() => harness.aboutToDisappear());
  harness.mounted = true;

  // Start previewCloseFinished, then drop and restore connection on same generation.
  const stalePreview = harness.previewCloseFinished();
  await flushMicrotasks();
  model.connected = false;
  harness.onScopeChanged();
  model.connected = true;
  harness.onScopeChanged();

  previewGate.resolve({ closed: [{ pane: '%1' }] });
  await stalePreview;
  assert.equal(dialogs.length, 0, 'pre-disconnect previewCloseFinished must not open AlertDialog after reconnect');

  // Offline executeClosePane / executeCloseFinished / submitRenameTab must not dispatch network requests.
  model.connected = false;
  harness.onScopeChanged();
  const callsBeforeOffline = calls.length;
  await harness.executeClosePane('%1');
  await harness.executeCloseFinished(['%1']);
  harness.renameTarget = { machineId: 'mac-a', host: 'tmux', tabId: 'tab-a', currentName: 'Old' };
  harness.renameTabDraft = 'New';
  await harness.submitRenameTab();
  assert.equal(calls.length, callsBeforeOffline, 'offline mutations must not call owner.repo().call()');
});

test('onScopeChanged after unmount does not mutate state, loadPanes passes admit, and disconnect clears renameTabDraft', async (t) => {
  const { harness, model, calls } = loadHarness();
  t.after(() => harness.aboutToDisappear());

  harness.mounted = true;
  await harness.loadPanes(true);
  assert.equal(calls.length, 1);
  assert.equal(calls[0].hasAdmit, true, 'loadPanes must pass an admit predicate to repo().call()');

  harness.openRenameTab(tabRow('tab-a', 'Secret Draft'));
  harness.renameTabDraft = 'Sensitive Tab Name';
  harness.onScopeChanged();
  assert.equal(harness.renameTabDraft, '', 'onScopeChanged must clear renameTabDraft');

  // Unmount with loading=true and sentinel rows, then trigger post-unmount onScopeChanged.
  harness.loading = true;
  harness.aboutToDisappear();
  assert.equal(harness.loading, false, 'aboutToDisappear must clear loading spinner');
  harness.hosts = [{ kind: 'sentinel' }];
  model.connected = true;
  harness.onScopeChanged();
  assert.equal(harness.hosts.length, 1, 'post-unmount onScopeChanged must not mutate component state');
});

test('50-seed deterministic interleaving: rename sheet and busy state remain fenced across switches and disconnects', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    let rng = (seed * 2654435761) >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const pending = [];
    const { harness, model } = loadHarness({
      onCall: ({ path, method, body }) => {
        const gate = createDeferred();
        pending.push({ path, method, body, gate });
        return gate.promise;
      }
    });
    harness.mounted = true;

    for (let step = 0; step < 20; step++) {
      const op = nextInt(8);
      if (op === 0) {
        harness.openRenameTab(tabRow('tab-a', 'Shell A'));
        harness.renameTabDraft = `A-${step}`;
      } else if (op === 1) {
        harness.openRenameTab(tabRow('tab-b', 'Shell B'));
        harness.renameTabDraft = `B-${step}`;
      } else if (op === 2) {
        void harness.submitRenameTab();
      } else if (op === 3) {
        void harness.executeClosePane('%1');
      } else if (op === 4) {
        model.connected = !model.connected;
        harness.onScopeChanged();
      } else if (op === 5) {
        harness.machineId = harness.machineId === 'mac-a' ? 'mac-b' : 'mac-a';
        harness.onScopeChanged();
      } else if (op === 6 && pending.length > 0) {
        const idx = nextInt(pending.length);
        const item = pending.splice(idx, 1)[0];
        const openBefore = harness.renameTabOpen;
        const targetBefore = harness.renameTarget;
        if (nextInt(3) === 0) item.gate.reject(new Error('net_err'));
        else item.gate.resolve({ hosts: [], closed: [] });
        await flushMicrotasks();
        // If a rename POST for tab-a settled while tab-b's rename sheet was open, tab-b must stay open without error.
        if (item.path.includes('/tabs/rename') && item.body?.tab_id === 'tab-a' && openBefore && targetBefore?.tabId === 'tab-b') {
          assert.equal(harness.renameTabOpen, true, `seed ${seed}: tab-a rename must not close tab-b sheet`);
          assert.equal(harness.renameErrorText, '', `seed ${seed}: tab-a failure must not pollute tab-b error`);
        }
      } else if (op === 7) {
        void harness.loadPanes(true);
      }
    }

    // Drain everything after unmount -> must leave busy/loading false and renameTabOpen false.
    harness.aboutToDisappear();
    while (pending.length > 0) {
      const item = pending.shift();
      if (nextInt(2) === 0) item.gate.reject(new Error('cancelled'));
      else item.gate.resolve({ hosts: [], closed: [] });
      await flushMicrotasks();
    }
    assert.equal(harness.busy, false, `seed ${seed}: busy must be false after unmount drain`);
    assert.equal(harness.loading, false, `seed ${seed}: loading must be false after unmount drain`);
    assert.equal(harness.renameTabOpen, false, `seed ${seed}: renameTabOpen must be false after unmount drain`);
  }
});
