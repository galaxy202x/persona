import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

function deferred() {
  let resolveFn;
  let rejectFn;
  const promise = new Promise((res, rej) => {
    resolveFn = res;
    rejectFn = rej;
  });
  return { promise, resolve: resolveFn, reject: rejectFn };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

registerHooks({
  resolve(spec, ctx, next) {
    if (spec === '@kit.ArkTS' || spec === '@kit.ArkUI' || spec.startsWith('@kit.')) {
      return { url: 'inbox-lc-kit-stub:' + spec, shortCircuit: true };
    }
    if (ctx.parentURL && ctx.parentURL.includes('/harmony/entry/src/main/ets/')) {
      if (spec === '../platform/HubTransport') {
        return { url: 'inbox-lc-hub-transport-stub:', shortCircuit: true };
      }
      if (spec === './Wire') {
        return { url: new URL('./Wire.ets', ctx.parentURL).href, shortCircuit: true };
      }
      const target = new URL(spec, ctx.parentURL);
      if (!/\.[a-z]+$/i.test(target.pathname)) {
        if (target.pathname.endsWith('/InboxAutomationModel') || target.pathname.endsWith('/Wire')) {
          target.pathname += '.ets';
        } else {
          target.pathname += '.ts';
        }
        return { url: target.href, shortCircuit: true };
      }
    }
    return next(spec, ctx);
  },
  load(url, ctx, next) {
    if (url === 'inbox-lc-hub-transport-stub:') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export class HttpFailure extends Error {
          constructor(status, code = '', message = '') {
            super(message || code || 'http_error');
            this.status = status;
            this.code = code;
          }
        }`
      };
    }
    if (url.startsWith('inbox-lc-kit-stub:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export const util = { generateRandomUUID() { return "uuid"; } }; export const buffer = {}; export default {};'
      };
    }
    if ((url.endsWith('.ets') || url.endsWith('.ts')) && url.includes('/harmony/entry/src/main/ets/')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(raw), shortCircuit: true };
    }
    return next(url, ctx);
  }
});

const { InboxAutomationModel } = await import('../entry/src/main/ets/models/InboxAutomationModel.ets');
const { HttpFailure } = await import('inbox-lc-hub-transport-stub:');

function validConfig(overrides = {}) {
  return {
    enabled: true,
    sources: [{
      id: 'src-mail',
      name: 'Mail',
      enabled: true,
      command: '/usr/local/bin/mail-feed',
      args: [],
      interval_seconds: 300,
      timeout_seconds: 30,
      format: 'jsonl',
      tier: 'fyi',
      tags: []
    }],
    scripts: [{
      id: 'script-triage',
      name: 'Triage',
      enabled: true,
      path: '/usr/local/bin/triage.sh',
      args: ['--fast'],
      timeout_seconds: 30
    }],
    rules: [{
      id: 'rule-repo',
      name: 'Repo',
      source: 'command',
      tag: 'repo',
      value: 'persona',
      script_id: 'script-triage'
    }],
    ...overrides
  };
}

function makeOwner({ id = 'hub-a', manager = 'mgr-a', gen = 1, connected = true, demo = false, call }) {
  const state = {
    connected,
    demo,
    gen,
    scope: `${id}:${manager}`,
    profile: { id, manager },
    rosterDefaultId: ''
  };
  return {
    get connected() { return state.connected; },
    set connected(v) { state.connected = v; },
    get demo() { return state.demo; },
    set demo(v) { state.demo = v; },
    get profile() { return state.profile; },
    set profile(v) { state.profile = v; },
    get rosterDefaultId() { return state.rosterDefaultId; },
    set rosterDefaultId(v) { state.rosterDefaultId = v; },
    setGen(g) { state.gen = g; },
    setScope(s) { state.scope = s; },
    connectionGeneration: () => state.gen,
    scope: () => state.scope,
    owns: (g, s) => g === state.gen && s === state.scope,
    repo: () => ({ call })
  };
}

function installFakeTimers() {
  const origSetTimeout = globalThis.setTimeout;
  const origClearTimeout = globalThis.clearTimeout;
  const timers = [];
  globalThis.setTimeout = (fn, ms) => {
    const entry = { id: timers.length + 1, fn, ms, cleared: false, fired: false };
    timers.push(entry);
    return entry.id;
  };
  globalThis.clearTimeout = (id) => {
    const entry = timers[id - 1];
    if (entry) entry.cleared = true;
  };
  return {
    timers,
    activeTimers: () => timers.filter((t) => !t.cleared && !t.fired),
    fireLatest: () => {
      for (let i = timers.length - 1; i >= 0; i--) {
        if (!timers[i].cleared && !timers[i].fired) {
          timers[i].fired = true;
          timers[i].fn();
          return true;
        }
      }
      return false;
    },
    restore: () => {
      globalThis.setTimeout = origSetTimeout;
      globalThis.clearTimeout = origClearTimeout;
    }
  };
}

test('transient disconnect while submit POST resolves releases submitting so reconnect can edit and resubmit', async () => {
  const ft = installFakeTimers();
  try {
    let postCall = 0;
    const postDeferred = deferred();
    const owner = makeOwner({
      call: async (_path, method) => {
        if (method === 'POST') {
          postCall++;
          if (postCall === 1) return postDeferred.promise;
          return { status: 'unchanged' };
        }
        return { config: validConfig(), audit: [] };
      }
    });

    const m = new InboxAutomationModel();
    assert.equal(await m.load(owner), true);
    assert.equal(m.setEnabled(false), true);

    const submitP = m.submit(owner);
    assert.equal(m.submitting, true);

    // WebSocket briefly disconnects before the HTTP POST response returns.
    owner.connected = false;
    postDeferred.resolve({ status: 'pending', approval_id: 'appr-disconnect-post' });
    assert.equal(await submitP, '');

    // Must not wedge submitting or leave a phantom pending status.
    assert.equal(m.submitting, false, 'submitting must clear when POST resolves after disconnect');
    assert.equal(m.reconciling, false);
    assert.equal(m.approvalStatus, '');
    assert.equal(ft.activeTimers().length, 0);

    // After reconnecting on the same ownerKey, user can reload, mutate draft, and resubmit.
    owner.connected = true;
    assert.equal(await m.load(owner), true);
    assert.equal(m.canMutateDraft(), true);
    assert.equal(m.setEnabled(false), true);
    assert.equal(await m.submit(owner), 'applied');
    assert.equal(postCall, 2);
  } finally {
    ft.restore();
  }
});

test('transient disconnect when approval poll timer fires releases submitting and clears stale pending status', async () => {
  const ft = installFakeTimers();
  try {
    let postCall = 0;
    let pollCalls = 0;
    const owner = makeOwner({
      call: async (path, method) => {
        if (method === 'POST') {
          postCall++;
          if (postCall === 1) return { status: 'pending', approval_id: 'appr-timer-drop' };
          return { status: 'unchanged' };
        }
        if (path.includes('approval=')) {
          pollCalls++;
          return { status: 'pending' };
        }
        return { config: validConfig(), audit: [] };
      }
    });

    const m = new InboxAutomationModel();
    assert.equal(await m.load(owner), true);
    assert.equal(m.setEnabled(false), true);
    assert.equal(await m.submit(owner), 'pending');
    assert.equal(m.submitting, true);
    assert.equal(m.approvalStatus, 'pending');
    assert.equal(ft.activeTimers().length, 1);

    // Disconnect before the 2s poll timer fires.
    owner.connected = false;
    assert.equal(ft.fireLatest(), true);
    await Promise.resolve();

    assert.equal(pollCalls, 0);
    assert.equal(m.submitting, false, 'submitting must not remain wedged when poll stops on disconnect');
    assert.equal(m.reconciling, false);
    assert.equal(m.approvalStatus, '', 'approvalStatus must not stay pending after polling stopped');
    assert.equal(ft.activeTimers().length, 0);

    // Reconnect on same ownerKey: even without changes, submit does not return phantom 'pending', and edits work.
    owner.connected = true;
    assert.equal(m.canMutateDraft(), true);
    assert.equal(m.canSubmitDraft(), true);
    assert.equal(await m.submit(owner), 'applied');
    assert.equal(postCall, 2);
  } finally {
    ft.restore();
  }
});

test('transient disconnect while approval poll GET is in flight clears submitting and pending state on resolve or reject', async () => {
  const ft = installFakeTimers();
  try {
    for (const outcome of ['resolve', 'reject']) {
      let pollDef = null;
      let postCall = 0;
      const owner = makeOwner({
        call: async (path, method) => {
          if (method === 'POST') {
            postCall++;
            if (postCall === 1) return { status: 'pending', approval_id: `appr-inflight-${outcome}` };
            return { status: 'unchanged' };
          }
          if (path.includes('approval=')) {
            pollDef = deferred();
            return pollDef.promise;
          }
          return { config: validConfig(), audit: [] };
        }
      });

      const m = new InboxAutomationModel();
      assert.equal(await m.load(owner), true);
      assert.equal(m.setEnabled(false), true);
      assert.equal(await m.submit(owner), 'pending');
      assert.equal(ft.fireLatest(), true);
      await Promise.resolve();
      assert.ok(pollDef, `poll GET should have started (${outcome})`);

      // Disconnect mid-GET, then settle the in-flight GET.
      owner.connected = false;
      if (outcome === 'resolve') {
        pollDef.resolve({ status: 'pending' });
      } else {
        pollDef.reject(new HttpFailure(503, 'unavailable', 'offline'));
      }
      await Promise.resolve();
      await Promise.resolve();

      assert.equal(m.submitting, false, `submitting must release on ${outcome} after disconnect`);
      assert.equal(m.reconciling, false);
      assert.equal(m.approvalStatus, '', `stale pending approvalStatus must clear on ${outcome}`);
      assert.equal(ft.activeTimers().length, 0);

      // Reconnecting allows immediate editing and resubmission, and reverting draft does not report 'pending'.
      owner.connected = true;
      assert.equal(m.canMutateDraft(), true);
      assert.equal(m.resetDraft(), true);
      assert.equal(await m.submit(owner), 'applied');
      assert.equal(m.setEnabled(false), true);
      assert.equal(await m.submit(owner), 'applied');
      assert.equal(postCall, 2);
    }
  } finally {
    ft.restore();
  }
});

test('deterministic 50-seed interleaving: disconnect/reconnect/owner switches never wedge submitting/reconciling/timers', async () => {
  const ft = installFakeTimers();
  try {
    for (let seed = 1; seed <= 50; seed++) {
      const rand = makeRng(seed);
      const pending = [];
      let draining = false;
      let ownerGen = 1;
      let currentEnabled = true;

      const owner = makeOwner({
        id: 'hub-prop',
        manager: 'mgr-1',
        gen: ownerGen,
        connected: true,
        call: (path, method) => {
          if (draining) {
            if (method === 'POST') return Promise.resolve({ status: 'unchanged' });
            if (path.includes('approval=')) return Promise.resolve({ status: 'declined' });
            return Promise.resolve({ config: validConfig({ enabled: currentEnabled }), audit: [] });
          }
          const d = deferred();
          pending.push({ path, method: method || 'GET', d });
          return d.promise;
        }
      });

      const m = new InboxAutomationModel();
      // Start each seed loaded so submits and approval polls occur throughout the interleaving.
      const initP = m.load(owner);
      if (pending.length > 0) {
        const req = pending.shift();
        req.d.resolve({ config: validConfig({ enabled: currentEnabled }), audit: [] });
      }
      await initP;

      const ops = [];
      let seq = 0;

      const settleOne = async () => {
        if (pending.length === 0) return;
        const idx = Math.floor(rand() * pending.length);
        const [req] = pending.splice(idx, 1);
        const roll = rand();
        if (roll < 0.25) {
          req.d.reject(new HttpFailure(503, 'unavailable', 'transient'));
        } else if (req.method === 'POST') {
          if (roll < 0.65) {
            req.d.resolve({ status: 'pending', approval_id: `appr-${seed}-${++seq}` });
          } else if (roll < 0.85) {
            req.d.resolve({ status: 'unchanged' });
          } else {
            req.d.resolve({ status: 'declined' });
          }
        } else if (req.path.includes('approval=')) {
          if (roll < 0.5) req.d.resolve({ status: 'pending' });
          else if (roll < 0.75) req.d.resolve({ status: 'approved' });
          else req.d.resolve({ status: 'declined' });
        } else {
          req.d.resolve({ config: validConfig({ enabled: currentEnabled }), audit: [] });
        }
        await Promise.resolve();
        await Promise.resolve();
      };

      for (let step = 0; step < 30; step++) {
        const r = rand();
        if (r < 0.2) {
          ops.push(m.load(owner));
        } else if (r < 0.35) {
          if (m.canMutateDraft()) {
            m.setEnabled(!m.draft.enabled);
          }
          ops.push(m.submit(owner));
        } else if (r < 0.5) {
          owner.connected = !owner.connected;
        } else if (r < 0.6) {
          ownerGen++;
          owner.setGen(ownerGen);
          owner.connected = true;
        } else if (r < 0.7) {
          ft.fireLatest();
          await Promise.resolve();
        } else if (r < 0.78) {
          m.close();
        } else {
          await settleOne();
        }
      }

      // Drain all remaining timers and requests cleanly.
      draining = true;
      owner.connected = false;
      while (ft.activeTimers().length > 0) {
        ft.fireLatest();
        await Promise.resolve();
      }
      while (pending.length > 0) {
        await settleOne();
      }
      await Promise.allSettled(ops);
      await Promise.resolve();
      await Promise.resolve();

      assert.equal(m.loading, false, `seed ${seed}: loading wedged after drain`);
      assert.equal(m.submitting, false, `seed ${seed}: submitting wedged after drain`);
      assert.equal(m.reconciling, false, `seed ${seed}: reconciling wedged after drain`);
      assert.notEqual(m.approvalStatus, 'pending', `seed ${seed}: stale pending status after drain`);
      assert.equal(ft.activeTimers().length, 0, `seed ${seed}: orphaned poll timer after drain`);

      // Final recovery check: reconnect and perform a full load + edit + submit cycle.
      owner.connected = true;
      currentEnabled = true;
      assert.equal(await m.load(owner), true, `seed ${seed}: recovery load failed`);
      assert.equal(m.canMutateDraft(), true, `seed ${seed}: recovery cannot mutate draft`);
      assert.equal(m.setEnabled(false), true, `seed ${seed}: recovery setEnabled failed`);
      assert.equal(await m.submit(owner), 'applied', `seed ${seed}: recovery submit failed`);
      assert.equal(m.submitting, false);
      assert.equal(m.reconciling, false);
      assert.equal(m.loading, false);
    }
  } finally {
    ft.restore();
  }
});
