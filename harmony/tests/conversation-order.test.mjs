import test from 'node:test';
import assert from 'node:assert/strict';
import { ConversationOrderCoordinator } from '../entry/src/main/ets/core/ConversationOrder.ts';

test('ConversationOrderCoordinator cancels queued writes and ignores stale completions after resetPending', async () => {
  const coord = new ConversationOrderCoordinator();
  let resolveFirst;
  const putCalls = [];
  const kept = [];

  const p1 = coord.save(
    ['c1', 'c2'],
    'hub-1|work',
    (order) => {
      putCalls.push(order);
      return new Promise((res) => { resolveFirst = res; });
    },
    (saved) => kept.push(saved)
  );
  const p2 = coord.save(
    ['c2', 'c1'],
    'hub-1|work',
    (order) => {
      putCalls.push(order);
      return Promise.resolve({ conversation_order: order });
    },
    (saved) => kept.push(saved)
  );

  while (putCalls.length < 1) await Promise.resolve();
  assert.equal(putCalls.length, 1);

  coord.resetPending();
  resolveFirst({ conversation_order: ['c1', 'c2'] });
  const [r1, r2] = await Promise.all([p1, p2]);
  assert.deepEqual(r1, { outcome: 'superseded', order: [] });
  assert.deepEqual(r2, { outcome: 'superseded', order: [] });
  assert.equal(putCalls.length, 1, 'queued write must not send PUT after resetPending');
  assert.deepEqual(kept, [], 'stale writes must not invoke keep after resetPending');
});

test('ConversationOrderCoordinator cancels queued writes and ignores stale completions across scope switches', async () => {
  const coord = new ConversationOrderCoordinator();
  let resolveOldScope;
  const scopePuts = [];
  const scopeKept = [];

  const old1 = coord.save(
    ['a1', 'a2'],
    'hub-1|work',
    (order) => {
      scopePuts.push({ scope: 'hub-1|work', order });
      return new Promise((res) => { resolveOldScope = res; });
    },
    (saved) => scopeKept.push({ scope: 'hub-1|work', saved })
  );
  const old2 = coord.save(
    ['a2', 'a1'],
    'hub-1|work',
    (order) => {
      scopePuts.push({ scope: 'hub-1|work', order });
      return Promise.resolve({ conversation_order: order });
    },
    (saved) => scopeKept.push({ scope: 'hub-1|work', saved })
  );
  // Wait for old1 to enter put() while old2 remains queued behind it.
  while (scopePuts.length < 1) await Promise.resolve();
  assert.equal(scopePuts.length, 1);

  const nextScope = coord.save(
    ['b1', 'b2'],
    'hub-2|personal',
    (order) => {
      scopePuts.push({ scope: 'hub-2|personal', order });
      return Promise.resolve({ conversation_order: order });
    },
    (saved) => scopeKept.push({ scope: 'hub-2|personal', saved })
  );

  resolveOldScope({ conversation_order: ['a1', 'a2'] });
  const [ro1, ro2, rn] = await Promise.all([old1, old2, nextScope]);
  assert.deepEqual(ro1, { outcome: 'superseded', order: [] });
  assert.deepEqual(ro2, { outcome: 'superseded', order: [] });
  assert.deepEqual(rn, { outcome: 'saved', order: ['b1', 'b2'] });
  assert.deepEqual(scopePuts, [
    { scope: 'hub-1|work', order: ['a1', 'a2'] },
    { scope: 'hub-2|personal', order: ['b1', 'b2'] }
  ]);
  assert.deepEqual(scopeKept, [{ scope: 'hub-2|personal', saved: ['b1', 'b2'] }]);
});

test('ConversationOrderCoordinator preserves same-scope confirmed fallback when a later move fails', async () => {
  const coord = new ConversationOrderCoordinator();
  let resolveFirst;
  let rejectSecond;
  const kept = [];

  const p1 = coord.save(
    ['c1', 'c2'],
    'hub-1|work',
    () => new Promise((res) => { resolveFirst = res; }),
    (saved) => kept.push(saved)
  );
  const p2 = coord.save(
    ['c2', 'c1'],
    'hub-1|work',
    () => new Promise((_res, rej) => { rejectSecond = rej; }),
    (saved) => kept.push(saved)
  );

  while (!resolveFirst) await Promise.resolve();
  resolveFirst({ conversation_order: ['c1', 'c2'] });
  const r1 = await p1;
  assert.deepEqual(r1, { outcome: 'saved', order: ['c1', 'c2'] });
  assert.deepEqual(kept, [['c1', 'c2']]);
  assert.deepEqual(coord.shown('hub-1|work', ['c1', 'c2']), ['c2', 'c1']);

  while (!rejectSecond) await Promise.resolve();
  rejectSecond(new Error('network error'));
  await assert.rejects(p2, /network error/);
  assert.equal(coord.pending(), undefined);
  assert.deepEqual(coord.shown('hub-1|work', kept.at(-1)), ['c1', 'c2']);
});
