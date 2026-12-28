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

const cardPath = new URL('../entry/src/main/ets/components/TaskStartupQuestionCard.ets', import.meta.url);

function createHarness() {
  const source = readFileSync(cardPath, 'utf8');
  const start = source.indexOf('export struct TaskStartupQuestionCard');
  const end = source.indexOf('  @Builder answer(');
  assert.ok(start >= 0 && end > start, 'Failed to extract TaskStartupQuestionCard logic');
  const body = source
    .slice(start, end)
    .replace('export struct TaskStartupQuestionCard', 'class Card')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const timers = new Map();
  let nextTimerId = 1;
  let fakeNow = 100000;

  const setTimer = (fn, delay) => {
    const id = nextTimerId++;
    timers.set(id, { id, fn, due: fakeNow + delay, cleared: false });
    return id;
  };
  const clearTimer = (id) => {
    if (timers.has(id)) {
      timers.get(id).cleared = true;
      timers.delete(id);
    }
  };
  const FakeDate = class extends Date {
    static now() { return fakeNow; }
  };

  const tr = (k) => k;
  const Colors = { secondary: '#666' };
  const Tokens = { gap: 8 };
  const ReadinessStyle = { body: 14, choiceInset: 8, font: (x) => x };
  const i18n = { System: { getSystemLanguage: () => 'en-US' } };

  const Card = new Function(
    'setTimeout',
    'clearTimeout',
    'Date',
    'tr',
    'Colors',
    'Tokens',
    'ReadinessStyle',
    'i18n',
    stripTypeScriptTypes(body + '\n}', { mode: 'transform' }) + '\nreturn Card;'
  )(setTimer, clearTimer, FakeDate, tr, Colors, Tokens, ReadinessStyle, i18n);

  const actCalls = [];
  const makeQuestion = (attempt, ttlMs = 5000) => ({
    attempt,
    until: fakeNow + ttlMs,
    choices: ['y', 'n', 'q'],
    secret: false,
    kind: 'generic',
    open() { return fakeNow < this.until; },
    label(c) { return c; }
  });

  const makeRecovery = () => ({
    language: 'en-US',
    canAnswer(choice, attempt) {
      return !!choice && !!attempt;
    },
    act(kind, choice, attempt) {
      const d = deferred();
      actCalls.push({ kind, choice, attempt, deferred: d });
      return d.promise;
    }
  });

  const card = new Card();
  card.recovery = makeRecovery();
  card.question = makeQuestion('att-1', 5000);

  return {
    card,
    timers,
    actCalls,
    makeQuestion,
    makeRecovery,
    now: () => fakeNow,
    advance: (ms) => { fakeNow += ms; },
    fireTimer: (id) => {
      const entry = timers.get(id);
      if (entry) {
        timers.delete(id);
        entry.fn();
      }
    },
    fireAllDue: () => {
      for (const entry of [...timers.values()]) {
        if (entry.due <= fakeNow) {
          timers.delete(entry.id);
          entry.fn();
        }
      }
    }
  };
}

test('TaskStartupQuestionCard fences pre-mount and post-unmount timer scheduling and stale tick() expiry', () => {
  const h = createHarness();

  // Pre-mount @Monitor('question') must NOT schedule a leaked setTimeout!
  h.card.watchQuestion();
  assert.equal(h.timers.size, 0, 'pre-mount watchQuestion() must not arm setTimeout');

  // Mount arms exactly one expiry timer
  h.card.aboutToAppear();
  assert.equal(h.timers.size, 1);

  // Unmount cancels timer and clears timer handle; subsequent monitor must not re-arm
  h.card.aboutToDisappear();
  assert.equal(h.timers.size, 0, 'aboutToDisappear() must cancel active timer');
  h.card.question = h.makeQuestion('att-2', 5000);
  h.card.watchQuestion();
  assert.equal(h.timers.size, 0, 'post-unmount watchQuestion() must not arm setTimeout');
});

test('TaskStartupQuestionCard blocks duplicate concurrent pick(), rejects pick after expiry/unmount, and resets submitting on question/recovery swap', async () => {
  const h = createHarness();
  h.card.aboutToAppear();

  // Rapid double-tap on two choices must send only ONE act()
  const p1 = h.card.pick('y', 'att-1');
  const p2 = h.card.pick('n', 'att-1');
  await tick();
  assert.equal(h.actCalls.length, 1, 'concurrent pick() while submitting must not send duplicate answers');
  assert.equal(h.card.submitting, JSON.stringify(['att-1', 'y']));

  // Switch question while p1 is still in flight -> submitting MUST clear immediately!
  h.card.question = h.makeQuestion('att-2', 5000);
  h.card.watchQuestion();
  assert.equal(h.card.submitting, '', 'question switch must clear stale submitting state');

  // Start answering att-2, then resolve stale p1 -> must NOT clear att-2 submitting!
  const p3 = h.card.pick('q', 'att-2');
  await tick();
  assert.equal(h.actCalls.length, 2);
  assert.equal(h.card.submitting, JSON.stringify(['att-2', 'q']));
  h.actCalls[0].deferred.resolve(true);
  await Promise.all([p1, p2]);
  await tick();
  assert.equal(h.card.submitting, JSON.stringify(['att-2', 'q']), 'stale pick finally must not clear new question submitting');

  // Resolve p3 cleanly
  h.actCalls[1].deferred.resolve(true);
  await p3;
  await tick();
  assert.equal(h.card.submitting, '');

  // Expire att-2 -> pick() must refuse to submit
  h.advance(6000);
  h.fireAllDue();
  assert.equal(h.card.expired, true);
  await h.card.pick('y', 'att-2');
  assert.equal(h.actCalls.length, 2, 'expired question must not submit');

  // Unmount -> pick() on a fresh question must refuse to submit
  h.card.question = h.makeQuestion('att-3', 5000);
  h.card.watchQuestion();
  h.card.aboutToDisappear();
  await h.card.pick('y', 'att-3');
  assert.equal(h.actCalls.length, 2, 'unmounted card must not submit');
});

test('seeded interleaving: 50 seeds of question swaps, recovery swaps, expiry ticks, picks, errors, and unmount leak zero timers and zero submitting deadlocks', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const h = createHarness();
    let mounted = false;
    let attSeq = 1;

    if (rng() < 0.3) {
      h.card.watchQuestion();
      assert.equal(h.timers.size, 0, `seed=${seed}: pre-mount timer leaked`);
    }
    h.card.aboutToAppear();
    mounted = true;

    for (let step = 0; step < 32; step++) {
      const r = rng();
      if (r < 0.25 && mounted) {
        const ch = ['y', 'n', 'q'][Math.floor(rng() * 3)];
        void h.card.pick(ch, h.card.question.attempt);
      } else if (r < 0.42) {
        attSeq++;
        h.card.question = h.makeQuestion(`att-${attSeq}`, rng() < 0.2 ? -10 : 3000);
        h.card.watchQuestion();
      } else if (r < 0.52) {
        h.card.recovery = h.makeRecovery();
        h.card.watchQuestion();
      } else if (r < 0.66) {
        h.advance(2000);
        h.fireAllDue();
      } else if (r < 0.90 && h.actCalls.length > 0) {
        const call = h.actCalls.splice(Math.floor(rng() * h.actCalls.length), 1)[0];
        if (rng() < 0.25) call.deferred.reject(new Error('net'));
        else call.deferred.resolve(true);
      } else if (r >= 0.94 && mounted) {
        mounted = false;
        h.card.aboutToDisappear();
      }
      await tick();
    }

    if (mounted) {
      mounted = false;
      h.card.aboutToDisappear();
    }
    while (h.actCalls.length > 0) h.actCalls.shift().deferred.reject(new Error('drain'));
    await tick();
    await tick();

    assert.equal(h.timers.size, 0, `seed=${seed}: timer leaked after unmount (${h.timers.size})`);
    assert.equal(h.card.submitting, '', `seed=${seed}: submitting deadlocked`);
  }
});
