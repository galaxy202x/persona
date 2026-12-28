import test from 'node:test';
import assert from 'node:assert/strict';
import { OperationSlot } from '../entry/src/main/ets/core/OperationSlot.ts';

test('the task that owns the indicator releases it even when it cannot publish results', () => {
  const transitions = [];
  const slot = new OperationSlot(busy => transitions.push(busy));
  const abandoned = slot.begin(), successor = slot.begin();
  assert.equal(slot.finish(abandoned), false);
  assert.equal(slot.busy, true);
  assert.equal(slot.finish(successor), true);
  assert.equal(slot.finish(successor), false);
  assert.deepEqual(transitions, [true, false]);
});

test('a remount, different slot, or repeated invalidation cannot release the current task', () => {
  const changes = [], slot = new OperationSlot(busy => changes.push(busy));
  const sibling = new OperationSlot();
  const before = slot.begin(), other = sibling.begin();
  slot.invalidate();
  slot.invalidate();
  const after = slot.begin();
  assert.equal(slot.finish(before), false);
  assert.equal(slot.finish(other), false);
  assert.ok(slot.owns(after) && sibling.owns(other));
  slot.finish(after);
  assert.deepEqual(changes, [true, false, true, false]);
});

test('seeded property model: OperationSlot matches reference state across 64 seeds of interleaved lifecycle transitions', () => {
  for (let seed = 1; seed <= 64; seed++) {
    let state = (seed * 0x9e3779b9) >>> 0;
    const nextInt = (bound) => {
      state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
      return state % bound;
    };
    const transitions = [];
    const expectedTransitions = [];
    const slot = new OperationSlot((busy) => transitions.push(busy));
    const foreign = new OperationSlot();
    const foreignTickets = [foreign.begin()];
    const history = [];
    let refActive = null;
    let refSeq = 0;

    for (let step = 0; step < 120; step++) {
      const op = nextInt(5);
      if (op === 0 || (op === 1 && history.length === 0)) {
        const wasBusy = refActive !== null;
        const ticket = slot.begin();
        refSeq++;
        refActive = ticket;
        history.push(ticket);
        if (!wasBusy) expectedTransitions.push(true);
        assert.equal(ticket.sequence, refSeq, `seed=${seed} step=${step} monotonic sequence`);
      } else if (op === 1) {
        const target = nextInt(3) === 0 && refActive ? refActive
          : nextInt(5) === 0 ? foreignTickets[0]
          : history[nextInt(history.length)];
        const expected = refActive !== null && target === refActive;
        const result = slot.finish(target);
        assert.equal(result, expected, `seed=${seed} step=${step} finish result`);
        if (expected) {
          refActive = null;
          expectedTransitions.push(false);
        }
      } else if (op === 2) {
        const wasBusy = refActive !== null;
        slot.invalidate();
        if (wasBusy) {
          refActive = null;
          expectedTransitions.push(false);
        }
      } else if (op === 3) {
        const sample = history.length ? history[nextInt(history.length)] : foreignTickets[0];
        assert.equal(slot.owns(sample), refActive !== null && sample === refActive, `seed=${seed} step=${step} owns`);
      } else {
        const other = foreign.begin();
        foreignTickets.push(other);
        assert.equal(slot.owns(other), false, `seed=${seed} step=${step} foreign ticket never owned`);
        assert.equal(slot.finish(other), false, `seed=${seed} step=${step} foreign ticket never finishes`);
      }

      assert.equal(slot.busy, refActive !== null, `seed=${seed} step=${step} busy parity`);
      assert.deepEqual(transitions, expectedTransitions, `seed=${seed} step=${step} edge-only transitions`);
    }
    if (refActive !== null) {
      assert.equal(slot.finish(refActive), true, `seed=${seed} final release`);
      expectedTransitions.push(false);
      assert.equal(slot.busy, false, `seed=${seed} final idle`);
      assert.deepEqual(transitions, expectedTransitions, `seed=${seed} final transitions`);
    }
  }
});
