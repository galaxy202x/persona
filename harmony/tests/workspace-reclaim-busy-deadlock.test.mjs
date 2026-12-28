import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { parseWorkspaceInventory, parseWorkspaceRemoval } from '../entry/src/main/ets/core/AgentWorktree.ts';

const sourcePath = new URL('../entry/src/main/ets/components/AgentRepositoryRows.ets', import.meta.url);

function deferred() {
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

function loadReclaimHarness({ onInventory, onConfirm, onRetention } = {}) {
  const source = readFileSync(sourcePath, 'utf8');
  const panel = source.slice(source.indexOf('struct MachineWorkspaceReclaim'));
  const methods = panel
    .slice(panel.indexOf('  aboutToAppear()'), panel.indexOf('  private retentionText()'))
    .replace(/^\s*@Monitor\([^\n]+\)\s*$/gm, '');

  const Wire = {
    text: (obj, key) => (typeof obj?.[key] === 'string' ? obj[key] : '')
  };
  class HttpFailure extends Error {
    constructor(message, resultUnknown = false) {
      super(message);
      this.resultUnknown = resultUnknown;
    }
  }
  const WorktreeActions = {
    async workspaceInventory(owner, machine, dryRun) {
      if (onInventory) return onInventory(owner, machine, dryRun);
      return { items: [], partial: false };
    },
    async confirmWorkspaceReclaim(owner, machine, item) {
      if (onConfirm) return onConfirm(owner, machine, item);
      return { state: 'removed', blocker: '' };
    }
  };
  const tr = (k) => k;
  const reclaimBlockerKey = (c) => `blocker:${c}`;

  const Panel = new Function(
    'Wire', 'WorktreeActions', 'HttpFailure', 'tr', 'reclaimBlockerKey',
    'return ' + stripTypeScriptTypes(`class Panel {
      owner;
      machine;
      onReclaimed = async () => {};
      expanded = false;
      busy = false;
      items = [];
      partial = false;
      preview = undefined;
      retention = '';
      error = '';
      receipt = '';
      ownsPreview = undefined;
      retentionRead = undefined;
      alive = false;
      sequence = 0;
${methods}
}`, { mode: 'transform' })
  )(Wire, WorktreeActions, HttpFailure, tr, reclaimBlockerKey);

  let gen = 1;
  let scope = 'hub-1/work';
  const notifications = [];
  const owner = {
    connected: true,
    demo: false,
    viewerRole: 'full',
    profile: { id: 'hub-1', manager: 'work' },
    scope: () => scope,
    connectionGeneration: () => gen,
    owns: (g, s) => g === gen && s === scope,
    repo: () => ({
      call: async (path) => {
        if (onRetention) return onRetention(path);
        return { manager: 'work', workspace_cleanup_retention: '24h' };
      }
    }),
    _bumpGen() { gen++; },
    _setScope(s) { scope = s; gen++; }
  };

  const p = new Panel();
  p.owner = owner;
  p.machine = { id: 'mac-1', title: 'Mac 1', key: () => 'mac-1' };
  p.onReclaimed = async (...args) => { notifications.push(args); };
  return { panel: p, owner, notifications, HttpFailure };
}

const ELIGIBLE_ITEM = {
  id: 'ws-1',
  title: 'Feature checkout',
  path: '/work/feature',
  kind: 'managed_worktree',
  eligible: true,
  blocker: '',
  previewToken: 'tok-1'
};

test('same-Hub connectionGeneration bump during load(), prepare(), or confirm() does not permanently deadlock busy=true', async () => {
  // 1. Generation bump mid-load() -> busy must clear and surface retryable error instead of false empty state.
  const loadGate = deferred();
  let loadCalls = 0;
  const h1 = loadReclaimHarness({
    onInventory: () => {
      loadCalls++;
      if (loadCalls === 1) return loadGate.promise;
      return Promise.resolve({ items: [ELIGIBLE_ITEM], partial: false });
    }
  });
  h1.panel.aboutToAppear();
  h1.panel.expanded = true;
  const firstLoad = h1.panel.load();
  await flushMicrotasks();
  assert.equal(h1.panel.busy, true);

  h1.owner._bumpGen();
  loadGate.resolve({ items: [ELIGIBLE_ITEM], partial: false });
  await firstLoad;

  assert.equal(h1.panel.busy, false, 'load() must clear busy=false even when connectionGeneration() bumped mid-flight');
  assert.equal(h1.panel.error, 'request_updated', 'interrupted load() on live panel must expose retryable error instead of empty list');

  // Retry must succeed cleanly once busy cleared!
  await h1.panel.load();
  assert.equal(h1.panel.busy, false);
  assert.equal(h1.panel.items.length, 1);
  assert.equal(h1.panel.error, '');

  // 2. Generation bump mid-prepare() -> busy must clear so user can retry or collapse.
  const prepGate = deferred();
  const h2 = loadReclaimHarness({
    onInventory: (_owner, _machine, dryRun) => {
      if (dryRun) return prepGate.promise;
      return Promise.resolve({ items: [ELIGIBLE_ITEM], partial: false });
    }
  });
  h2.panel.aboutToAppear();
  h2.panel.expanded = true;
  await h2.panel.load();
  const prepPromise = h2.panel.prepare(h2.panel.items[0]);
  await flushMicrotasks();
  assert.equal(h2.panel.busy, true);

  h2.owner._bumpGen();
  prepGate.resolve({ items: [ELIGIBLE_ITEM], partial: false });
  await prepPromise;

  assert.equal(h2.panel.busy, false, 'prepare() must clear busy=false even when connectionGeneration() bumped mid-flight');
  assert.equal(h2.panel.preview, undefined);

  // 3. Generation bump mid-confirm() -> busy must clear and must not call onReclaimed.
  const confirmGate = deferred();
  const h3 = loadReclaimHarness({
    onInventory: () => Promise.resolve({ items: [ELIGIBLE_ITEM], partial: false }),
    onConfirm: () => confirmGate.promise
  });
  h3.panel.aboutToAppear();
  h3.panel.expanded = true;
  await h3.panel.load();
  await h3.panel.prepare(h3.panel.items[0]);
  const approved = h3.panel.preview;
  const confirmPromise = h3.panel.confirm(approved);
  await flushMicrotasks();
  assert.equal(h3.panel.busy, true);

  h3.owner._bumpGen();
  confirmGate.resolve({ state: 'removed', blocker: '' });
  await confirmPromise;

  assert.equal(h3.panel.busy, false, 'confirm() must clear busy=false even when connectionGeneration() bumped mid-flight');
  assert.equal(h3.notifications.length, 0, 'superseded generation confirm must not notify catalog');
  h1.panel.aboutToDisappear();
  h2.panel.aboutToDisappear();
  h3.panel.aboutToDisappear();
});

test('load() guards against unmounted, collapsed, offline, and concurrent calls while confirm() still triggers post-reclaim reload', async () => {
  const gate = deferred();
  let useGate = false;
  let invCalls = 0;
  const { panel, owner } = loadReclaimHarness({
    onInventory: () => {
      invCalls++;
      if (useGate) {
        useGate = false;
        return gate.promise;
      }
      return Promise.resolve({ items: [ELIGIBLE_ITEM], partial: false });
    }
  });

  // Unmounted or collapsed -> no-op.
  await panel.load();
  assert.equal(invCalls, 0, 'load() while unmounted/collapsed must not fire inventory request');

  panel.aboutToAppear();
  panel.expanded = true;
  owner.connected = false;
  await panel.load();
  assert.equal(invCalls, 0, 'load() while offline must not fire inventory request');

  // Concurrent call while busy -> no-op.
  owner.connected = true;
  useGate = true;
  const first = panel.load();
  const dup = panel.load();
  await flushMicrotasks();
  assert.equal(invCalls, 1, 'concurrent load() while busy must not launch a duplicate request');
  gate.resolve({ items: [ELIGIBLE_ITEM], partial: false });
  await Promise.all([first, dup]);
  assert.equal(panel.busy, false);

  // Prepare + confirm must STILL trigger post-reclaim reload (call #3 after dry_run #2).
  await panel.prepare(panel.items[0]);
  assert.equal(invCalls, 2);
  await panel.confirm(panel.preview);
  assert.equal(invCalls, 3, 'confirm() must still reload inventory after successful reclaim');
  assert.equal(panel.busy, false);
  panel.aboutToDisappear();
});

test('50-seed deterministic interleaving: busy never deadlocks after draining in-flight operations', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    let rng = (seed * 2654435761) >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const pending = [];
    const { panel, owner } = loadReclaimHarness({
      onInventory: (_o, _m, dryRun) => {
        const g = deferred();
        pending.push({ kind: dryRun ? 'prepare' : 'load', g });
        return g.promise;
      },
      onConfirm: () => {
        const g = deferred();
        pending.push({ kind: 'confirm', g });
        return g.promise;
      },
      onRetention: () => {
        const g = deferred();
        pending.push({ kind: 'retention', g });
        return g.promise;
      }
    });

    panel.aboutToAppear();
    panel.expanded = true;

    for (let step = 0; step < 20; step++) {
      const op = nextInt(8);
      if (op === 0) {
        void panel.load();
      } else if (op === 1 && panel.items.length > 0) {
        void panel.prepare(panel.items[0]);
      } else if (op === 2 && panel.preview) {
        void panel.confirm(panel.preview);
      } else if (op === 3) {
        owner._bumpGen();
      } else if (op === 4) {
        owner.connected = !owner.connected;
        if (!owner.connected) panel.reset();
        else panel.expanded = true;
      } else if (op === 5) {
        panel.reset();
        panel.expanded = true;
      } else if (op >= 6 && pending.length > 0) {
        const idx = nextInt(pending.length);
        const item = pending.splice(idx, 1)[0];
        if (nextInt(4) === 0) {
          item.g.reject(new Error('net_fail'));
        } else if (item.kind === 'retention') {
          item.g.resolve({ manager: 'work', workspace_cleanup_retention: '24h' });
        } else if (item.kind === 'confirm') {
          item.g.resolve({ state: 'removed', blocker: '' });
        } else {
          item.g.resolve({ items: [{ ...ELIGIBLE_ITEM, previewToken: `tok-${step}` }], partial: false });
        }
        await flushMicrotasks();
      }
    }

    // Drain ALL pending operations while keeping panel mounted & expanded -> busy MUST return to false!
    owner.connected = true;
    while (pending.length > 0) {
      const item = pending.shift();
      if (nextInt(3) === 0) item.g.reject(new Error('net_fail'));
      else if (item.kind === 'retention') item.g.resolve({ manager: 'work', workspace_cleanup_retention: '24h' });
      else if (item.kind === 'confirm') item.g.resolve({ state: 'removed', blocker: '' });
      else item.g.resolve({ items: [ELIGIBLE_ITEM], partial: false });
      await flushMicrotasks();
    }
    await flushMicrotasks();

    assert.equal(panel.busy, false, `seed ${seed}: panel.busy must NEVER remain stuck true after all requests settle`);
    panel.aboutToDisappear();
  }
});
