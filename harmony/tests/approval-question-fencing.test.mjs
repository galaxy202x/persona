import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import {
  APPROVAL_QUESTION_MAX,
  approvalQuestionLength,
  approvalQuestionReady
} from '../entry/src/main/ets/core/ApprovalQuestion.ts';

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

const compPath = new URL('../entry/src/main/ets/components/ApprovalQuestion.ets', import.meta.url);

function createHarness() {
  const source = readFileSync(compPath, 'utf8');
  const start = source.indexOf('export struct ApprovalQuestion');
  const end = source.indexOf('\n  build() {');
  assert.ok(start >= 0 && end > start, 'Failed to extract ApprovalQuestion logic');
  const body = source
    .slice(start, end)
    .replace('export struct ApprovalQuestion', 'class Card')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const calls = [];
  const toasts = [];
  let uuidSeq = 0;
  const util = { generateRandomUUID: () => `uuid-${++uuidSeq}` };
  const tr = (k) => k;
  const trError = (k) => k;
  const nativeEnvironment = { dark: false, isCompactSlab: false };

  const Card = new Function(
    'util',
    'approvalQuestionLength',
    'approvalQuestionReady',
    'APPROVAL_QUESTION_MAX',
    'tr',
    'trError',
    'nativeEnvironment',
    stripTypeScriptTypes(body + '\n}', { mode: 'transform' }) + '\nreturn Card;'
  )(
    util,
    approvalQuestionLength,
    approvalQuestionReady,
    APPROVAL_QUESTION_MAX,
    tr,
    trError,
    nativeEnvironment
  );

  let gen = 1;
  let scope = 'hubA:mgrA';
  const model = {
    connected: true,
    profile: { id: 'hubA', manager: 'mgrA' },
    scope() { return scope; },
    connectionGeneration() { return gen; },
    owns(g, s) { return this.connected && g === gen && s === scope; },
    switchHub(id) {
      scope = `${id}:mgr`;
      gen++;
      this.profile = { id, manager: 'mgr' };
    },
    askAboutApproval(req, question, clientMsgId) {
      const d = deferred();
      calls.push({ req, question, clientMsgId, scope, gen, deferred: d });
      return d.promise;
    }
  };

  const card = new Card();
  card.model = model;
  card.request = { id: 'req-1', raw: '{"id":"req-1"}' };
  card.busy = false;
  card.getUIContext = () => ({
    getPromptAction: () => ({
      showToast(opts) { toasts.push(opts.message); }
    })
  });

  return { card, model, calls, toasts };
}

test('ApprovalQuestion clears sending lock across request switches and fences A->B->A stale completions from wiping new drafts or active sends', async () => {
  const h = createHarness();
  if (typeof h.card.aboutToAppear === 'function') h.card.aboutToAppear();

  // Start sending on req-1
  h.card.open = true;
  h.card.text = 'Why delete this?';
  const p1 = h.card.ask();
  await tick();
  assert.equal(h.calls.length, 1);
  assert.equal(h.card.sending, true);

  // Switch to req-2 while req-1 is still in flight -> sending MUST unlock immediately!
  h.card.request = { id: 'req-2', raw: '{"id":"req-2"}' };
  h.card.requestChanged();
  assert.equal(h.card.sending, false, 'switching request must release stale sending lock');

  // Switch back to req-1 and start a NEW question while original p1 is STILL in flight
  h.card.request = { id: 'req-1', raw: '{"id":"req-1"}' };
  h.card.requestChanged();
  h.card.open = true;
  h.card.text = 'Second question on req-1';
  const p2 = h.card.ask();
  await tick();
  assert.equal(h.calls.length, 2);
  assert.notEqual(h.calls[0].clientMsgId, h.calls[1].clientMsgId, 'new draft after switch must use fresh attemptId');
  assert.equal(h.card.sending, true);

  // Stale p1 resolves now -> MUST NOT wipe p2's text, close the box, toast, or clear p2's sending=true!
  h.calls[0].deferred.resolve();
  await p1;
  await tick();
  assert.equal(h.card.sending, true, 'stale p1 finally must not clear active p2 sending lock');
  assert.equal(h.card.open, true, 'stale p1 must not close active p2 composer');
  assert.equal(h.card.text, 'Second question on req-1', 'stale p1 must not wipe active p2 draft');
  assert.equal(h.toasts.length, 0, 'stale p1 must not show sent toast');

  // Active p2 resolves -> succeeds cleanly
  h.calls[1].deferred.resolve();
  await p2;
  await tick();
  assert.equal(h.card.sending, false);
  assert.equal(h.card.open, false);
  assert.equal(h.card.text, '');
  assert.deepEqual(h.toasts, ['approval_question_sent']);
});

test('ApprovalQuestion preserves retry idempotency on same request, resets on Hub switch, and suppresses post-unmount toasts', async () => {
  const h = createHarness();
  if (typeof h.card.aboutToAppear === 'function') h.card.aboutToAppear();

  // Failure preserves draft and keeps same clientMsgId on retry
  h.card.open = true;
  h.card.text = 'Is this safe?';
  const f1 = h.card.ask();
  await tick();
  h.calls[0].deferred.reject(new Error('offline'));
  await f1;
  await tick();
  assert.equal(h.card.text, 'Is this safe?');
  assert.equal(h.card.sending, false);

  const f2 = h.card.ask();
  await tick();
  assert.equal(h.calls[1].clientMsgId, h.calls[0].clientMsgId, 'retry of same text on same request must keep attemptId');

  // Unmount while f2 is in flight -> resolving f2 must NOT toast!
  const toastsBefore = h.toasts.length;
  if (typeof h.card.aboutToDisappear === 'function') h.card.aboutToDisappear();
  assert.equal(h.card.sending, false);
  h.calls[1].deferred.resolve();
  await f2;
  await tick();
  assert.equal(h.toasts.length, toastsBefore, 'unmounted card must not show toast');

  // Hub switch with same request.id resets draft and invalidates in-flight ask
  const h2 = createHarness();
  if (typeof h2.card.aboutToAppear === 'function') h2.card.aboutToAppear();
  h2.card.open = true;
  h2.card.text = 'Hub A draft';
  const h2p = h2.card.ask();
  await tick();
  h2.model.switchHub('hubB');
  h2.card.requestChanged();
  assert.equal(h2.card.open, false);
  assert.equal(h2.card.text, '');
  assert.equal(h2.card.sending, false);
  h2.calls[0].deferred.resolve();
  await h2p;
  await tick();
  assert.equal(h2.toasts.length, 0, 'Hub A completion must not toast on Hub B');
});

test('seeded interleaving: 50 seeds of ask, request swaps (incl. A->B->A), Hub switches, retries, and unmount keep zero sending deadlocks and zero stale toasts', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const h = createHarness();
    if (typeof h.card.aboutToAppear === 'function') h.card.aboutToAppear();
    let mounted = true;
    const reqIds = ['req-1', 'req-2', 'req-3'];

    for (let step = 0; step < 32; step++) {
      const r = rng();
      if (r < 0.28 && mounted) {
        h.card.open = true;
        if (!h.card.text || rng() < 0.4) h.card.text = `Q-${Math.floor(rng() * 5)}`;
        void h.card.ask();
      } else if (r < 0.46) {
        const id = reqIds[Math.floor(rng() * reqIds.length)];
        h.card.request = { id, raw: `{"id":"${id}","v":${step}}` };
        h.card.requestChanged();
      } else if (r < 0.58) {
        h.model.switchHub(`hub-${Math.floor(rng() * 3)}`);
        h.card.requestChanged();
      } else if (r < 0.90 && h.calls.length > 0) {
        const call = h.calls.splice(Math.floor(rng() * h.calls.length), 1)[0];
        if (rng() < 0.5) call.deferred.resolve();
        else call.deferred.reject(new Error('net'));
      } else if (r >= 0.94 && mounted) {
        mounted = false;
        if (typeof h.card.aboutToDisappear === 'function') h.card.aboutToDisappear();
      }
      await tick();
    }

    if (mounted) {
      mounted = false;
      if (typeof h.card.aboutToDisappear === 'function') h.card.aboutToDisappear();
    }
    const toastsAfterUnmount = h.toasts.length;
    while (h.calls.length > 0) {
      const c = h.calls.shift();
      if (rng() < 0.5) c.deferred.resolve();
      else c.deferred.reject(new Error('drain'));
    }
    await tick();
    await tick();

    assert.equal(h.card.sending, false, `seed=${seed}: sending deadlocked true`);
    assert.equal(h.toasts.length, toastsAfterUnmount, `seed=${seed}: post-unmount completion triggered toast`);
  }
});
