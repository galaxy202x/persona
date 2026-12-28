import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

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
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ts') && url.includes('/entry/src/main/ets/')) {
      return {
        format: 'module',
        source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' }),
        shortCircuit: true
      };
    }
    return next(url, context);
  }
});

const comm = await import('../entry/src/main/ets/core/AgentCommunication.ts');
class HttpFailure extends Error {
  constructor(status, code = '', rawBody = '') {
    super(code || 'http');
    this.status = status;
    this.code = code;
    this.rawBody = rawBody;
  }
}

function compileScopesCard() {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/AgentCommunicationScopesCard.ets', import.meta.url),
    'utf8'
  );
  const body = raw
    .split('export struct AgentCommunicationScopesCard {')[1]
    .split('  @Builder grantCard')[0]
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Computed)\b/g, '');
  const env = {
    ...comm,
    HttpFailure,
    Colors: { danger: 'danger' },
    Haptics: { success() {}, tap() {}, error() {} },
    toastCenter: { success() {}, info() {}, error() {} },
    DialogAlignment: { Center: 0 },
    nativeEnvironment: {},
    tr: (k) => k,
    trError: (k) => k,
    interfaceIntlLocale: () => 'en',
    supportedInterfaceLocale: (l) => l,
    httpErrorCode: (err) => (err instanceof HttpFailure ? { status: err.status, code: err.code, rawBody: err.rawBody } : { status: 0, code: '', rawBody: '' })
  };
  const js = stripTypeScriptTypes('class Subject {' + body + '\n}', { mode: 'transform' });
  return new Function(...Object.keys(env), 'return ' + js)(...Object.values(env));
}

const ScopesCard = compileScopesCard();

function makeModel(callImpl) {
  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const calls = [];
  const model = {
    connected: true,
    demo: false,
    language: 'en',
    rosterDefaultId: 'mgr-1',
    profile: { id: 'hub-a', manager: 'mgr-1' },
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    calls,
    repo: () => ({
      call: (path, method = 'GET', body, idempotencyKey, admit, ...rest) => {
        calls.push({ path, method, body, idempotencyKey, admit, rest });
        return callImpl({ path, method, body, idempotencyKey, admit });
      }
    }),
    bumpGen: () => { gen++; return gen; },
    setScope: (next) => { scope = next; model.profile = { id: next.split(':')[0], manager: next.split(':')[1] || '' }; }
  };
  return model;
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

test('generation bump mid-request releases loading, toggleSubmitting, and revokingId instead of wedging permanently', async () => {
  const loadDef = deferred();
  const postDef = deferred();
  const delDef = deferred();
  const model = makeModel(({ path, method }) => {
    if (method === 'POST') return postDef.promise;
    if (method === 'DELETE') return delDef.promise;
    if (path === comm.outboundMessagesPath()) return loadDef.promise;
    return Promise.resolve({ authorizations: [] });
  });

  const card = new ScopesCard();
  card.model = model;
  card.aboutToAppear();
  assert.equal(card.loading, true);

  // Same-Hub reconnect increments connectionGeneration() without changing connected/profile (so @Monitor doesn't fire).
  model.bumpGen();
  loadDef.resolve({ identity: 'bot', agent_communication: false });
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(card.loading, false, 'loading must release when connectionGeneration bumps mid-reloadAll');

  // Toggle POST starts -> generation bumps mid-POST -> toggleSubmitting must release!
  const toggleP = card.requestToggle(true);
  assert.equal(card.toggleSubmitting, true);
  model.bumpGen();
  postDef.resolve({ status: 'pending', approval_id: 'appr-stale' });
  await toggleP;
  assert.equal(card.toggleSubmitting, false, 'toggleSubmitting must release when connectionGeneration bumps mid-POST');
  assert.equal(card.pendingApprovalId, '', 'stale POST response must not set pendingApprovalId');

  // Revoke DELETE starts -> generation bumps mid-DELETE -> revokingId must release!
  const revokeP = card.performRevokeGrant('grant-1');
  assert.equal(card.revokingId, 'grant-1');
  model.bumpGen();
  delDef.resolve({ ok: true });
  await revokeP;
  assert.equal(card.revokingId, '', 'revokingId must clear when connectionGeneration bumps mid-DELETE');
});

test('pollApprovalOnce passes admit predicate and clears pendingApprovalId when ownership drops during polling', async () => {
  const ft = installFakeTimers();
  try {
    const pollDef = deferred();
    let postCount = 0;
    const model = makeModel(({ path, method }) => {
      if (method === 'POST') {
        postCount++;
        return Promise.resolve({ status: 'pending', approval_id: `appr-${postCount}` });
      }
      if (path.includes('approval=')) return pollDef.promise;
      if (path === comm.outboundMessagesPath()) return Promise.resolve({ identity: 'bot', agent_communication: false });
      return Promise.resolve({ authorizations: [] });
    });

    const card = new ScopesCard();
    card.model = model;
    card.aboutToAppear();
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();

    await card.requestToggle(true);
    assert.equal(card.pendingApprovalId, 'appr-1');
    assert.equal(ft.activeTimers().length, 1);

    // Fire the 2s poll timer -> GET outboundMessages?approval=appr-1 starts.
    assert.equal(ft.fireLatest(), true);
    await Promise.resolve();
    const pollCall = model.calls.find((c) => c.path.includes('approval=appr-1'));
    assert.ok(pollCall, 'poll GET should have been dispatched');
    assert.equal(typeof pollCall.admit, 'function', 'pollApprovalOnce must pass an admit predicate to repo.call');
    assert.equal(pollCall.admit(), true);

    // Same-Hub reconnect bumps generation mid-poll (without @Monitor firing resetScope).
    model.bumpGen();
    assert.equal(pollCall.admit(), false, 'poll admit predicate must return false after generation bump');
    pollDef.resolve({ status: 'pending' });
    await Promise.resolve();
    await Promise.resolve();

    assert.equal(card.pendingApprovalId, '', 'pendingApprovalId must clear when polling stops on ownership drop');
    assert.equal(ft.activeTimers().length, 0, 'no orphaned poll timer after ownership drop');

    // User can toggle again without being permanently locked out by stale pendingApprovalId!
    await card.requestToggle(true);
    assert.equal(postCount, 2, 'subsequent requestToggle must not be blocked by stale pendingApprovalId');
    assert.equal(card.pendingApprovalId, 'appr-2');

    // Also test disconnect BEFORE timer fires (pollApprovalOnce entry exit).
    model.connected = false;
    assert.equal(ft.fireLatest(), true);
    await Promise.resolve();
    assert.equal(card.pendingApprovalId, '', 'pendingApprovalId must clear when timer fires while disconnected');
    assert.equal(ft.activeTimers().length, 0);
  } finally {
    ft.restore();
  }
});

test('deterministic 50-seed interleaving: reconnects, toggles, polls, revokes, and scope switches never wedge locks or timers', async () => {
  const ft = installFakeTimers();
  try {
    for (let seed = 1; seed <= 50; seed++) {
      const rand = makeRng(seed);
      const pending = [];
      let draining = false;
      let apprSeq = 0;

      const model = makeModel(({ path, method }) => {
        if (draining) {
          if (method === 'POST') return Promise.resolve({ status: 'unchanged' });
          if (method === 'DELETE') return Promise.resolve({ ok: true });
          if (path.includes('approval=')) return Promise.resolve({ status: 'declined' });
          if (path === comm.outboundMessagesPath()) return Promise.resolve({ identity: 'bot', agent_communication: true });
          return Promise.resolve({ authorizations: [] });
        }
        const d = deferred();
        pending.push({ path, method, d });
        return d.promise;
      });

      const card = new ScopesCard();
      card.model = model;
      card.aboutToAppear();

      const ops = [];
      for (let step = 0; step < 30; step++) {
        const r = rand();
        if (r < 0.14) {
          ops.push(card.reloadAll());
        } else if (r < 0.28) {
          ops.push(card.requestToggle(rand() < 0.5));
        } else if (r < 0.40) {
          ops.push(card.performRevokeGrant('g-1'));
        } else if (r < 0.52) {
          model.bumpGen();
        } else if (r < 0.62) {
          model.connected = !model.connected;
          if (rand() < 0.5) card.onScopeChanged();
        } else if (r < 0.72) {
          ft.fireLatest();
          await Promise.resolve();
        } else if (pending.length > 0) {
          const idx = Math.floor(rand() * pending.length);
          const [req] = pending.splice(idx, 1);
          if (rand() < 0.25) {
            req.d.reject(new HttpFailure(503, 'unavailable'));
          } else if (req.method === 'POST') {
            req.d.resolve(rand() < 0.7 ? { status: 'pending', approval_id: `a-${seed}-${++apprSeq}` } : { status: 'unchanged' });
          } else if (req.method === 'DELETE') {
            req.d.resolve({ ok: true });
          } else if (req.path.includes('approval=')) {
            req.d.resolve({ status: rand() < 0.5 ? 'pending' : 'approved' });
          } else if (req.path === comm.outboundMessagesPath()) {
            req.d.resolve({ identity: 'bot', agent_communication: rand() < 0.5 });
          } else {
            req.d.resolve({ authorizations: [] });
          }
          await Promise.resolve();
          await Promise.resolve();
        }
      }

      draining = true;
      model.bumpGen();
      while (ft.activeTimers().length > 0) {
        ft.fireLatest();
        await Promise.resolve();
      }
      while (pending.length > 0) {
        pending.shift().d.reject(new HttpFailure(503, 'drain'));
        await Promise.resolve();
      }
      await Promise.allSettled(ops);
      await Promise.resolve();
      await Promise.resolve();

      assert.equal(card.loading, false, `seed ${seed}: loading wedged after drain`);
      assert.equal(card.toggleSubmitting, false, `seed ${seed}: toggleSubmitting wedged after drain`);
      assert.equal(card.revokingId, '', `seed ${seed}: revokingId wedged after drain`);
      assert.equal(card.pendingApprovalId, '', `seed ${seed}: pendingApprovalId wedged after drain`);
      assert.equal(ft.activeTimers().length, 0, `seed ${seed}: orphaned poll timer after drain`);

      // Final recovery on clean connected state succeeds.
      model.connected = true;
      model.bumpGen();
      await card.reloadAll();
      assert.equal(card.loading, false);
      assert.equal(card.outbound.agentCommunication, true);
      await card.requestToggle(false);
      assert.equal(card.toggleSubmitting, false);
      await card.performRevokeGrant('g-final');
      assert.equal(card.revokingId, '');
    }
  } finally {
    ft.restore();
  }
});
