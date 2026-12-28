import test from 'node:test';
import assert from 'node:assert/strict';
import { EditorRevision, EditorWrites } from '../entry/src/main/ets/core/EditorRevision.ts';

test('EditorRevision tracks monotonic tickets across A->B->A edits and resets cleanly', () => {
  const rev = new EditorRevision();
  assert.equal(rev.edited(), false);
  assert.equal(rev.identity(), '');

  const t0 = rev.capture();
  assert.equal(rev.current(t0), true);

  rev.edit('draft-a');
  assert.equal(rev.edited(), true);
  assert.equal(rev.identity(), 'draft-a');
  assert.equal(rev.current(t0), false);

  const t1 = rev.capture();
  // Editing back to the same logical stamp still advances the ticket.
  rev.edit('draft-a');
  assert.equal(rev.current(t1), false);
  assert.equal(rev.consume(t1), false);
  assert.equal(rev.edited(), true);

  const t2 = rev.capture();
  assert.equal(rev.consume(t2), true);
  assert.equal(rev.edited(), false);
  assert.equal(rev.identity(), '');
  assert.equal(rev.current(t2), false);

  rev.reset('reloaded');
  assert.equal(rev.edited(), false);
  assert.equal(rev.identity(), 'reloaded');
});

test('EditorWrites serializes views sharing a scope+key and keeps unrelated keys independent', async () => {
  const store = new Map([['draft', '0']]);
  const order = [];
  const firstEntered = Promise.withResolvers();
  const releaseFirst = Promise.withResolvers();

  const read = async () => store.get('draft') || '';
  const cas = async (expected, value) => {
    if ((store.get('draft') || '') !== expected) throw new Error('request_updated');
    store.set('draft', value);
  };

  const w1 = EditorWrites.patch('hub-1', 'draft', () => true, async () => {
    order.push('w1:read');
    firstEntered.resolve();
    await releaseFirst.promise;
    return read();
  }, cas, saved => {
    order.push('w1:change');
    return saved + '+1';
  });

  await firstEntered.promise;
  const w2 = EditorWrites.patch('hub-1', 'draft', () => true, async () => {
    order.push('w2:read');
    return read();
  }, cas, saved => {
    order.push('w2:change');
    return saved + '+2';
  });

  // An unrelated key does not block behind w1.
  let otherDone = false;
  await EditorWrites.patch('hub-1', 'other', () => true, async () => '', async (_e, v) => {
    store.set('other', v);
    otherDone = true;
  }, () => 'fast');
  assert.equal(otherDone, true);

  releaseFirst.resolve();
  await Promise.all([w1, w2]);
  await EditorWrites.wait('hub-1', 'draft');
  assert.deepEqual(order, ['w1:read', 'w1:change', 'w2:read', 'w2:change']);
  assert.equal(store.get('draft'), '0+1+2');
});

test('EditorWrites retries up to 3 CAS attempts on request_updated and advances queue after failure', async () => {
  let saved = 'v0';
  let conflicts = 2;
  let attempts = 0;

  await EditorWrites.patch('hub-2', 'note', () => true, async () => saved, async (expected, next) => {
    attempts++;
    if (conflicts-- > 0) {
      saved = 'external-' + attempts;
      throw new Error('request_updated');
    }
    assert.equal(expected, saved);
    saved = next;
  }, current => current + '+patched');

  assert.equal(attempts, 3);
  assert.equal(saved, 'external-2+patched');

  // Exhausting all 3 attempts propagates request_updated while keeping the queue usable.
  await assert.rejects(
    EditorWrites.patch('hub-2', 'note', () => true, async () => saved, async () => {
      throw new Error('request_updated');
    }, current => current + '+x'),
    /request_updated/
  );

  // Missing compareAndWrite throws storage_unavailable.
  await assert.rejects(
    EditorWrites.patch('hub-2', 'note', () => true, async () => saved, undefined, () => 'next'),
    /storage_unavailable/
  );

  // Revoked validity stops before write without mutating saved state.
  let valid = true;
  await assert.rejects(
    EditorWrites.patch('hub-2', 'note', () => valid, async () => { valid = false; return saved; }, async () => {
      assert.fail('must not write when invalid');
    }, () => 'should-not-write'),
    /request_updated/
  );

  // No-op change (undefined or equal) performs zero writes.
  let writes = 0;
  await EditorWrites.patch('hub-2', 'note', () => true, async () => saved, async () => { writes++; }, () => undefined);
  await EditorWrites.patch('hub-2', 'note', () => true, async () => saved, async () => { writes++; }, s => s);
  assert.equal(writes, 0);
});
