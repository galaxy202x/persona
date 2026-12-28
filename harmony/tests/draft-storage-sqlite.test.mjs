import { localStoreDatabase } from './support/local-store-sqlite.mjs';
import { randomUUID } from 'node:crypto';
import test from 'node:test';
import assert from 'node:assert/strict';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { ChatDraft, ChatDraftStore, ChatOutboxEntry, DraftForwardImage } = await import('../entry/src/main/ets/models/ChatDraftStore.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const client = testFixture(ClientModel, stopClientTimers);

function pane(local, id) {
  const model = client(local);
  model.profile = new HubProfile('local-only');
  model.profile.manager = 'work';
  model.selected = Object.assign(new ResourceRow(id, id, 'conversation'), { machine: 'desktop', session: id });
  model.draftLoading = false;
  return model;
}

test('B05 two handles staging distinct online messages cannot drop the other target from the durable index', async t => {
  const open = localStoreDatabase(t);
  const writers = [pane(await open('staging.db'), 'first'), pane(await open('staging.db'), 'second')];
  await Promise.all(writers.map(v => {
    const entry = Object.assign(new ChatOutboxEntry(), { id: v.selected.id, text: 'kept text', target: v.target() });
    return new ChatDraftStore(v.local).stage(v.scope(), entry);
  }));
  const rows = await new ChatDraftStore(await open('staging.db')).list(writers[0].scope());
  assert.deepEqual(rows.map(x => x.id).sort(), ['first', 'second']);
});

test('B09-owner a second handle cannot withdraw a duplicate while the first receipt awaits local recovery', async t => {
  const open = localStoreDatabase(t);
  const first = pane(await open('receipts.db'), 'main'), second = pane(await open('receipts.db'), 'main');
  let mutations = 0;
  const withdraw = async () => { mutations++; return { text: 'returned', images: [] }; };
  first.local.updateRecords = async () => { throw new Error('no space'); };
  await assert.rejects(new ChatDraftStore(first.local).takeBackQueued(first.scope(), first.target(), withdraw), /no space/);
  const again = await new ChatDraftStore(second.local).takeBackQueued(second.scope(), second.target(), withdraw)
    .then(() => 'accepted', error => error.message);
  assert.equal(mutations, 1);
  assert.equal(again, 'pending_action');
});

test('concurrent editStoredDraft across two handles preserves both mutations and save rebases cleanly', async t => {
  const open = localStoreDatabase(t);
  const a = pane(await open('edit-draft.db'), 'main');
  const b = pane(await open('edit-draft.db'), 'main');
  const target = a.target();
  const storeA = new ChatDraftStore(a.local);
  const storeB = new ChatDraftStore(b.local);

  const [okA, okB] = await Promise.all([
    storeA.editStoredDraft(target, d => { d.text = d.text ? d.text + '+A' : 'A'; d.revision = 'rA'; return true; }),
    storeB.editStoredDraft(target, d => { d.text = d.text ? d.text + '+B' : 'B'; d.revision = 'rB'; return true; })
  ]);
  assert.deepEqual([okA, okB], [true, true]);
  assert.equal((await storeA.read(target)).text, 'A+B');

  let committed = false;
  const next = Object.assign(new ChatDraft(), { text: 'raw', context: '', revision: 'r1' });
  await storeA.save(target, next, snap => { snap.text = snap.text + ':rebased'; }, () => { committed = true; });
  assert.equal(committed, true);
  assert.equal((await storeB.read(target)).text, 'raw:rebased');
});

test('takeBackQueued persists multi-chunk images, restores atomically, and retireDraftMedia cancels volatile receipts', async t => {
  const open = localStoreDatabase(t);
  const a = pane(await open('takeback.db'), 'main');
  const b = pane(await open('takeback.db'), 'main');
  const scope = a.scope(), target = a.target();
  const storeA = new ChatDraftStore(a.local);
  const storeB = new ChatDraftStore(b.local);

  const initial = Object.assign(new ChatDraft(), { text: 'existing', context: '', revision: 'rev-0' });
  await storeA.save(target, initial);

  const photoId = randomUUID();
  const payload = 'QUJD'.repeat(40000); // > 128 KiB to span multiple chunks
  await storeA.takeBackQueued(scope, target, async () => ({
    text: 'from queue',
    images: [Object.assign(new DraftForwardImage(), { id: photoId, mime: 'image/png', data: payload })]
  }));

  assert.deepEqual(await storeB.pendingTakeBackImageIds(scope, target), [photoId]);
  const restored = await storeB.restoreTakeBack(scope, target, () => true, async (row, save) => {
    assert.equal(row.text, 'from queue');
    assert.equal(row.images.length, 1);
    assert.equal(row.images[0].id, photoId);
    assert.equal(row.images[0].data, payload);
    const updated = Object.assign(new ChatDraft(), { text: 'existing\n' + row.text, context: '', revision: 'rev-1' });
    await save(initial, updated, () => true);
    return true;
  });
  assert.equal(restored, true);
  assert.deepEqual(await storeA.pendingTakeBackImageIds(scope, target), []);
  assert.equal((await storeA.read(target)).text, 'existing\nfrom queue');

  // Retire clears volatile receipts even during a pending withdrawal.
  const gate = Promise.withResolvers();
  const withdrawing = storeA.takeBackQueued(scope, target, async () => {
    await gate.promise;
    return { text: 'late', images: [] };
  });
  await storeB.retireDraftMedia(scope, target);
  gate.resolve();
  await assert.rejects(withdrawing, /scope_retired/);
  assert.deepEqual(await storeB.pendingTakeBackImageIds(scope, target), []);
});

test('P2 takeBackQueued rejects empty or malformed photos without wedging restoreTakeBack', async t => {
  const open = localStoreDatabase(t);
  const model = pane(await open('malformed-takeback.db'), 'main');
  const store = new ChatDraftStore(model.local);
  const scope = model.scope(), target = model.target();

  for (const bad of [
    [new DraftForwardImage(randomUUID(), 'image/png', '')],
    [new DraftForwardImage('not-a-uuid', 'image/png', 'QUJD')],
    [new DraftForwardImage(randomUUID(), 'image/gif', 'QUJD')]
  ]) {
    await assert.rejects(
      store.takeBackQueued(scope, target, async () => ({ text: 'bad', images: bad })),
      /chat_attachment_storage_unavailable/
    );
  }
  const dupId = randomUUID();
  await assert.rejects(
    store.takeBackQueued(scope, target, async () => ({
      text: 'dup',
      images: [new DraftForwardImage(dupId, 'image/png', 'QUJD'), new DraftForwardImage(dupId, 'image/png', 'QUJD')]
    })),
    /chat_attachment_storage_unavailable/
  );

  // Target must remain unwedged and accept a valid take-back afterward.
  assert.deepEqual(await store.pendingTakeBackImageIds(scope, target), []);
  const goodId = randomUUID();
  await store.takeBackQueued(scope, target, async () => ({
    text: 'good',
    images: [new DraftForwardImage(goodId, 'image/jpeg', 'QUJD')]
  }));
  assert.deepEqual(await store.pendingTakeBackImageIds(scope, target), [goodId]);
});

test('pruneSessionSnapshot serializes deletion behind snapshot writes', async t => {
  const open = localStoreDatabase(t);
  const model = pane(await open('snap.db'), 'main');
  const store = new ChatDraftStore(model.local);
  const s1 = Object.assign(new ResourceRow('s1', 'Keep', 'session'), { machine: 'm', session: 's1' });
  const s2 = Object.assign(new ResourceRow('s2', 'Delete', 'session'), { machine: 'm', session: 's2' });
  await store.saveSessionSnapshot(model.scope(), [s1, s2], [], [], () => true);
  await store.pruneSessionSnapshot(model.scope(), snap => {
    snap.sessions = snap.sessions.filter(item => item.id !== 's2');
  });
  const saved = JSON.parse(await store.readSessionSnapshot(model.scope()));
  assert.deepEqual(saved.sessions.map(item => item.id), ['s1']);
});

test('appendForwards and forwardedImages enforce maxPerTransfer, exact matching, requestRoom and imageBytes', async t => {
  const open = localStoreDatabase(t);
  const model = pane(await open('forward.db'), 'main');
  const store = new ChatDraftStore(model.local);
  const target = model.target();

  const tooMany = Array.from({ length: DraftForwardImage.maxPerTransfer + 1 }, () =>
    Object.assign(new DraftForwardImage(), { id: randomUUID(), mime: 'image/png', data: 'QUJD', item: 'm1' }));
  await assert.rejects(
    store.appendForwards(target, [{ kind: 'forward', msg: 'm1', url: '' }], tooMany, 'rev-1', () => true),
    /chat_attachment_limit_reached/
  );

  // Unmatched image item fails closed.
  const orphan = [Object.assign(new DraftForwardImage(), { id: randomUUID(), mime: 'image/png', data: 'QUJD', item: 'missing' })];
  await assert.rejects(
    store.appendForwards(target, [{ kind: 'forward', msg: 'm1', url: '' }], orphan, 'rev-2', () => true),
    /chat_attachment_selection_changed/
  );

  const img = Object.assign(new DraftForwardImage(), { id: randomUUID(), mime: 'image/png', data: Buffer.from('0123456789').toString('base64'), item: 'm1' });
  const staged = await store.appendForwards(target, [{ kind: 'forward', msg: 'm1', url: '' }], [img], 'rev-3', () => true);
  await assert.rejects(store.forwardedImages(target, staged.context, 0, () => true), /chat_attachment_limit_reached/);
  await assert.rejects(store.forwardedImages(target, staged.context, 4, () => true, 1000, 4), /chat_attachment_request_too_large/);
  await assert.rejects(store.forwardedImages(target, staged.context, 4, () => true, 4, 1000), /chat_attachment_image_too_large/);
  const ok = await store.forwardedImages(target, staged.context, 4, () => true, 100, 1000);
  assert.deepEqual(ok, [{ mime: 'image/png', data: img.data }]);
});

test('P2 appendForwards ignores images on deduplicated forward references cleanly and still catches real mismatches', async t => {
  const open = localStoreDatabase(t);
  const model = pane(await open('forward-dedup.db'), 'main');
  const store = new ChatDraftStore(model.local);
  const target = model.target();

  const ref1 = { kind: 'forward', msg: 'm1', url: 'persona://session/d/c?at=m1' };
  const ref2 = { kind: 'forward', msg: 'm2', url: 'persona://session/d/c?at=m2' };
  const img1Id = randomUUID();
  const img1Data = Buffer.from('photo-one-bytes').toString('base64');
  const img1 = new DraftForwardImage(img1Id, 'image/png', img1Data, 'm1');

  // 1. Initial forward stages ref1 + img1.
  const first = await store.appendForwards(target, [ref1], [img1], 'rev-1', () => true);
  assert.equal(first.revision, 'rev-1');

  // 2. Re-forwarding the exact same photo-bearing message with a newly loaded UUID succeeds without throwing
  //    chat_attachment_selection_changed, preserves original ref/image/revision, and writes no orphaned media chunks.
  const dupImgId = randomUUID();
  const dupImg = new DraftForwardImage(dupImgId, 'image/png', img1Data, 'm1');
  const repeated = await store.appendForwards(target, [ref1], [dupImg], 'rev-2', () => true);
  assert.equal(repeated.context, first.context);
  assert.equal(repeated.revision, 'rev-1');
  assert.equal(await model.local.get('draftmedia:' + target + ':' + dupImgId + ':0'), '', 'skipped duplicate image must not leak chunks');
  assert.deepEqual(await store.forwardedImages(target, repeated.context, 4, () => true), [{ mime: 'image/png', data: img1Data }]);

  // 3. Mixed batch containing one already-forwarded photo-bearing message + one brand-new photo-bearing message
  //    stages the new ref & image cleanly, skips the duplicate without throwing, and leaks zero chunks for the duplicate.
  const dupImgId2 = randomUUID();
  const img2Id = randomUUID();
  const img2Data = Buffer.from('photo-two-bytes').toString('base64');
  const mixed = await store.appendForwards(
    target,
    [ref1, ref2],
    [
      new DraftForwardImage(dupImgId2, 'image/png', img1Data, 'm1'),
      new DraftForwardImage(img2Id, 'image/jpeg', img2Data, 'm2')
    ],
    'rev-3',
    () => true
  );
  assert.equal(mixed.revision, 'rev-3');
  assert.deepEqual(JSON.parse(mixed.context).contexts.map(r => r.msg), ['m1', 'm2']);
  assert.equal(await model.local.get('draftmedia:' + target + ':' + dupImgId2 + ':0'), '', 'skipped duplicate in mixed batch must not leak chunks');
  assert.deepEqual(
    await store.forwardedImages(target, mixed.context, 4, () => true),
    [{ mime: 'image/png', data: img1Data }, { mime: 'image/jpeg', data: img2Data }]
  );

  // 4. Shared image ID between a skipped duplicate ref and a brand-new ref in the same batch preserves the new ref's chunks.
  const ref3 = { kind: 'forward', msg: 'm3', url: 'persona://session/d/c?at=m3' };
  const sharedId = randomUUID();
  const img3Data = Buffer.from('photo-three-bytes').toString('base64');
  const shared = await store.appendForwards(
    target,
    [ref1, ref3],
    [
      new DraftForwardImage(sharedId, 'image/png', img1Data, 'm1'),
      new DraftForwardImage(sharedId, 'image/png', img3Data, 'm3')
    ],
    'rev-4',
    () => true
  );
  assert.deepEqual(JSON.parse(shared.context).contexts.map(r => r.msg), ['m1', 'm2', 'm3']);
  assert.deepEqual(
    await store.forwardedImages(target, shared.context, 4, () => true),
    [
      { mime: 'image/png', data: img1Data },
      { mime: 'image/jpeg', data: img2Data },
      { mime: 'image/png', data: img3Data }
    ]
  );

  // 5. Real selection-changed mismatch (unaccounted non-duplicate image, or non-forward ref with matching msg) still fails closed.
  await assert.rejects(
    store.appendForwards(
      target,
      [ref1],
      [
        new DraftForwardImage(randomUUID(), 'image/png', img1Data, 'm1'),
        new DraftForwardImage(randomUUID(), 'image/png', img1Data, 'unmatched-msg')
      ],
      'rev-5',
      () => true
    ),
    /chat_attachment_selection_changed/
  );
  await assert.rejects(
    store.appendForwards(
      target,
      [{ kind: 'quote', msg: 'm1', url: 'persona://session/d/c?at=m1' }],
      [new DraftForwardImage(randomUUID(), 'image/png', img1Data, 'm1')],
      'rev-6',
      () => true
    ),
    /chat_attachment_selection_changed/
  );
});

test('P2 UUID validation rejects 36-char hyphenless hex strings across take-back and forward paths', async t => {
  const open = localStoreDatabase(t);
  const model = pane(await open('strict-uuid.db'), 'main');
  const store = new ChatDraftStore(model.local);
  const scope = model.scope(), target = model.target();
  const hyphenless = 'a'.repeat(36);

  await assert.rejects(
    store.takeBackQueued(scope, target, async () => ({
      text: 'bad id',
      images: [new DraftForwardImage(hyphenless, 'image/png', 'QUJD')]
    })),
    /chat_attachment_storage_unavailable/
  );
  await assert.rejects(
    store.appendForwards(
      target,
      [{ kind: 'forward', msg: 'm1', url: '' }],
      [new DraftForwardImage(hyphenless, 'image/png', 'QUJD', 'm1')],
      'rev-bad',
      () => true
    ),
    /chat_attachment_request_too_large/
  );

  // Even a pre-existing malformed manifest row on disk must be rejected by both readers.
  const key = 'draftmedia:' + target + ':takeback';
  await model.local.put(key, JSON.stringify({
    text: 'corrupt',
    images: [{ id: hyphenless, mime: 'image/png', chunks: 1 }]
  }));
  await assert.rejects(store.pendingTakeBackImageIds(scope, target), /chat_attachment_storage_unavailable/);
  await assert.rejects(store.restoreTakeBack(scope, target, () => true, async () => true), /chat_attachment_storage_unavailable/);
});

test('P2 restoreTakeBack succeeds on first take-back when draft row is absent and still detects concurrent edits', async t => {
  const open = localStoreDatabase(t);
  const model = pane(await open('missing-draft-takeback.db'), 'main');
  const store = new ChatDraftStore(model.local);
  const scope = model.scope(), target = model.target();
  const photoId = randomUUID();

  // Confirm no draft row exists in SQLite yet.
  assert.equal(await model.local.get('draft:' + target), '');
  const base = await store.read(target);
  assert.equal(base.text, '');

  await store.takeBackQueued(scope, target, async () => ({
    text: 'first take-back',
    images: [new DraftForwardImage(photoId, 'image/png', 'QUJD')]
  }));

  const ok = await store.restoreTakeBack(scope, target, () => true, async (row, save) => {
    const next = Object.assign(new ChatDraft(), { text: row.text, context: '', revision: 'rev-1' });
    await save(base, next, () => true);
    return true;
  });
  assert.equal(ok, true);
  assert.deepEqual(await store.pendingTakeBackImageIds(scope, target), []);
  assert.equal((await store.read(target)).text, 'first take-back');

  // Now verify CAS still rejects when a concurrent writer creates a draft on an initially-absent target.
  const target2 = pane(await open('missing-draft-race.db'), 'other');
  const store2 = new ChatDraftStore(target2.local);
  const scope2 = target2.scope(), addr2 = target2.target();
  const emptyBase = await store2.read(addr2);
  await store2.takeBackQueued(scope2, addr2, async () => ({ text: 'raced', images: [] }));
  await assert.rejects(
    store2.restoreTakeBack(scope2, addr2, () => true, async (row, save) => {
      await store2.save(addr2, Object.assign(new ChatDraft(), { text: 'concurrent edit', context: '', revision: 'r-other' }));
      const next = Object.assign(new ChatDraft(), { text: row.text, context: '', revision: 'r-tb' });
      await save(emptyBase, next, () => true);
      return true;
    }),
    /request_updated/
  );
  assert.equal((await store2.read(addr2)).text, 'concurrent edit');
});
