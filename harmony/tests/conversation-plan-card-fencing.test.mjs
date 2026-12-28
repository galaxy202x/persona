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

const cardPath = new URL('../entry/src/main/ets/components/ConversationPlanCard.ets', import.meta.url);

function makePlan(id, complete = false, steps = []) {
  return {
    sourceId: id,
    at: '2026-12-28T00:00:00Z',
    done: steps.filter((s) => s.status === 'completed').length,
    total: steps.length || 2,
    current: 'Step 1',
    complete,
    steps
  };
}

function createHarness() {
  const source = readFileSync(cardPath, 'utf8');
  const start = source.indexOf('export struct ConversationPlanCard');
  const end = source.indexOf('  @Builder header()');
  assert.ok(start >= 0 && end > start, 'Failed to extract ConversationPlanCard logic');
  const body = source
    .slice(start, end)
    .replace('export struct ConversationPlanCard', 'class PlanCard')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const readCalls = [];
  const expansions = [];
  const tr = (k) => k;
  const stepState = (s) => s;
  const reconcileBoundRows = (_prev, items, keyOf) => items.map((value) => ({ key: keyOf(value), value }));

  const PlanCard = new Function(
    'tr',
    'stepState',
    'reconcileBoundRows',
    stripTypeScriptTypes(body + '\n}', { mode: 'transform' }) + '\nreturn PlanCard;'
  )(tr, stepState, reconcileBoundRows);

  const card = new PlanCard();
  card.plan = makePlan('p1', false);
  card.scope = 'hubA:conv1';
  card.active = true;
  card.running = false;
  card.onExpansion = (open) => expansions.push(open);
  card.hold = (fn) => fn();
  card.read = (plan, valid) => {
    const d = deferred();
    readCalls.push({ plan, valid, deferred: d });
    return d.promise;
  };

  return { card, readCalls, expansions };
}

test('ConversationPlanCard does not permanently deadlock loading=true when toggled while inactive or when valid() flips mid-read', async () => {
  const h = createHarness();
  h.card.active = false;
  h.card.aboutToAppear();

  // Toggling expand while inactive must NOT start a doomed read that deadlocks loading=true
  h.card.toggle();
  await tick();
  assert.equal(h.card.expanded, true);
  assert.equal(h.readCalls.length, 0, 'toggle while inactive must not issue read()');
  assert.equal(h.card.loading, false, 'loading must not be wedged true while inactive');

  // When active later becomes true, receivePlan() must now load cleanly!
  h.card.active = true;
  h.card.receivePlan();
  await tick();
  assert.equal(h.readCalls.length, 1, 'activating an expanded incomplete plan must trigger read()');
  assert.equal(h.card.loading, true);

  // Even if scope flips without calling receivePlan() yet, finally must still release loading on matching request id
  h.card.scope = 'hubB:conv2';
  h.readCalls[0].deferred.resolve(makePlan('p1', true, [{ id: 's1', title: 'A', status: 'completed' }]));
  await tick();
  assert.equal(h.card.loading, false, 'loading must clear in finally when request === id even if valid() turned false');
  assert.equal(h.card.recovered, undefined, 'stale scope read must not populate recovered');
});

test('ConversationPlanCard fences pre-mount and post-unmount monitors and read completions', async () => {
  const h = createHarness();
  h.card.owner = h.card.scope;
  h.card.userExpanded = true;

  // Pre-mount @Monitor('plan', 'scope', 'active') must not trigger read()
  h.card.receivePlan();
  assert.equal(h.readCalls.length, 0, 'pre-mount receivePlan() must not invoke read()');

  h.card.aboutToAppear();
  assert.equal(h.readCalls.length, 1);
  assert.equal(h.readCalls[0].valid(), true);

  // Unmount invalidates valid() and blocks post-unmount monitors/toggles
  h.card.aboutToDisappear();
  assert.equal(h.readCalls[0].valid(), false, 'unmount must invalidate in-flight valid() predicate');
  assert.equal(h.card.loading, false);

  h.readCalls[0].deferred.resolve(makePlan('p1', true, [{ id: 's1', title: 'A', status: 'completed' }]));
  await tick();
  assert.equal(h.card.recovered, undefined, 'post-unmount read must not commit recovered plan');

  h.card.receivePlan();
  h.card.toggle();
  assert.equal(h.readCalls.length, 1, 'post-unmount receivePlan/toggle must not start new reads');
});

test('seeded interleaving: 50 seeds of toggle, active flips, plan updates, scope switches, and unmount never deadlock loading or commit stale plans', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const h = createHarness();
    let mounted = false;

    if (rng() < 0.3) {
      h.card.userExpanded = true;
      h.card.receivePlan();
      assert.equal(h.readCalls.length, 0, `seed=${seed}: pre-mount read leaked`);
    }
    h.card.aboutToAppear();
    mounted = true;

    let planCounter = 1;
    for (let step = 0; step < 32; step++) {
      const r = rng();
      if (r < 0.22 && mounted) {
        h.card.toggle();
      } else if (r < 0.36) {
        h.card.active = !h.card.active;
        h.card.receivePlan();
      } else if (r < 0.50) {
        planCounter++;
        h.card.plan = makePlan(`p${planCounter}`, rng() < 0.25);
        h.card.receivePlan();
      } else if (r < 0.62) {
        h.card.scope = `hub${Math.floor(rng() * 3)}:c${Math.floor(rng() * 3)}`;
        h.card.receivePlan();
      } else if (r < 0.90 && h.readCalls.length > 0) {
        const call = h.readCalls.splice(Math.floor(rng() * h.readCalls.length), 1)[0];
        if (rng() < 0.7) {
          call.deferred.resolve(makePlan(call.plan.sourceId, true, [{ id: 's1', title: call.plan.sourceId, status: 'completed' }]));
        } else {
          call.deferred.reject(new Error('net'));
        }
      } else if (r >= 0.94 && mounted) {
        mounted = false;
        h.card.aboutToDisappear();
      }
      await tick();
    }

    while (h.readCalls.length > 0) {
      h.readCalls.shift().deferred.reject(new Error('drain'));
    }
    await tick();
    await tick();

    assert.equal(h.card.loading, false, `seed=${seed}: loading deadlocked true after drain`);
    if (mounted && h.card.recovered) {
      assert.equal(
        h.card.recovered.sourceId,
        h.card.plan.sourceId,
        `seed=${seed}: stale recovered plan (${h.card.recovered.sourceId} vs ${h.card.plan.sourceId})`
      );
    }
    if (mounted) h.card.aboutToDisappear();
    assert.equal(h.card.loading, false, `seed=${seed}: loading stuck true after unmount`);
  }
});
