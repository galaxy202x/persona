import test from 'node:test';
import assert from 'node:assert/strict';
import { setImmediate as nextTurn } from 'node:timers/promises';
import { localStoreDatabase } from './support/local-store-sqlite.mjs';
import { stopClientTimers, waitForRequest } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { ChatDraftStore } = await import('../entry/src/main/ets/models/ChatDraftStore.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HttpFailure } = await import('client-boundary:../platform/HubTransport');
const { OfflineOutboxQueue, canManualSendOfflineItem, canAutoSendOfflineItem, offlineOutboxChatKey, offlineOutboxIndexKey } =
  await import('../entry/src/main/ets/core/OfflineOutboxQueue.ts');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');

function session(id) {
  return Object.assign(new ResourceRow(id, id, 'session'), {
    session: id, machine: 'desktop', state: 'idle',
    raw: JSON.stringify({ capabilities: { read: true, send: true } })
  });
}

async function fixture(t) {
  const open = localStoreDatabase(t);
  const handle = () => open('r22.db');
  const local = await handle();
  const model = new ClientModel(local);
  t.after(() => stopClientTimers(model));
  model.profile = Object.assign(new HubProfile('hub'), { manager: 'work' });
  model.profiles = [model.profile];
  model.foreground = false;
  const row = session('original');
  model.sessions = [row, session('other')];
  await model.select(row, false);
  const scope = model.scope(), target = model.target(), store = new ChatDraftStore(local);
  const sent = [];
  let outcome = async () => { throw new HttpFailure(0, 'result_unknown', true); };
  model.repository = {
    close() {},
    async send(destination, text, id) {
      sent.push({ target: model.target(destination), text, id });
      return outcome();
    }
  };
  model.loadChat = async () => {};
  const online = () => {
    model.connected = true;
    model.decisionReadyTarget = model.target();
  };
  const stage = async (text, auto = false) => {
    model.connected = false;
    model.updateDraft(text);
    await model.persistDraft();
    assert.equal(await model.queueOfflineMessage(text, auto), true);
    return model.offlineQueueItems.at(-1).id;
  };
  const queue = model.offlineOutbox;
  const state = async () => (await queue.loadChat(scope, target)).items;
  const echo = async id => {
    model.publishTranscript([{ id: 'u', seq: 7, role: 'user', kind: 'text', text: 'queued', client_msg_id: id }], false);
    await nextTurn();
  };
  return { model, scope, target, row, local, open, handle, store, sent, queue, stage, state, echo, online,
    respond: fn => { outcome = fn; } };
}

async function pauseCommit(t) {
  const f = await fixture(t);
  const { model, queue } = f;
  model.updateDraft('queued');
  await model.persistDraft();
  const stage = queue.stage.bind(queue), committed = Promise.withResolvers(), resume = Promise.withResolvers();
  t.after(() => resume.resolve());
  queue.stage = async (...args) => {
    const item = await stage(...args);
    committed.resolve();
    await resume.promise;
    return item;
  };
  const staging = model.queueOfflineMessage(model.draft);
  await waitForRequest(committed.promise, staging);
  return { ...f, release: async () => { resume.resolve(); assert.equal(await staging, true); } };
}

test('R22 staging across a retained reconnect consumes its original UI and durable draft only', async t => {
  const { model, store, target, release, state, sent } = await pauseCommit(t);
  const generation = model.connectionGeneration();
  await model.selectProfile(model.profile, true);
  assert.ok(model.connectionGeneration() > generation);
  assert.equal(model.target(), target);
  await release();
  assert.deepEqual([model.draft, (await store.read(target)).text], ['', '']);
  assert.deepEqual(model.offlineQueueItems.map(row => row.text), ['queued']);
  assert.deepEqual((await state()).map(row => row.text), ['queued']);
  assert.equal(model.offlineQueueBusy, false);
  assert.equal(sent.length, 0);
});

test('R22 reconnect preserves an identical successor under a newer editor revision', async t => {
  const { model, store, target, release, state } = await pauseCommit(t);
  const previous = model.draftRevision;
  await model.selectProfile(model.profile, true);
  model.updateDraft('');
  model.updateDraft('queued');
  await model.persistDraft();
  assert.notEqual(model.draftRevision, previous);
  await release();
  const saved = await store.read(target);
  assert.deepEqual([model.draft, saved.text, saved.revision], ['queued', 'queued', model.draftRevision]);
  assert.equal((await state()).length, 1);
});

test('R22 staging retires only the captured target and never replaces another editor’s saved revision', async t => {
  const { model, handle, store, target, release, state } = await pauseCommit(t);
  const peer = new ChatDraftStore(await handle());
  await peer.save(target, { text: 'peer draft', context: '', revision: 'peer-revision' });
  await release();
  const saved = await store.read(target);
  assert.deepEqual([saved.text, saved.revision], ['peer draft', 'peer-revision']);
  assert.equal((await state()).length, 1);
  assert.equal(model.draft, 'peer draft');
  await model.persistDraft();
  assert.equal((await peer.read(target)).revision, 'peer-revision');
});

test('R22 a late staging completion after switching chats cannot resurrect queued text on return', async t => {
  const { model, row, store, target, release, state } = await pauseCommit(t);
  await model.select(session('other'), false);
  model.updateDraft('other text');
  await release();
  assert.equal(model.draft, 'other text');
  assert.deepEqual(model.offlineQueueItems, []);
  assert.equal((await store.read(target)).text, '');
  await model.select(row, false);
  assert.equal(model.draft, '');
  assert.equal((await state()).length, 1);
});

test('R22 a late exact echo retires both outboxes without replaying or touching the successor', async t => {
  const { model, stage, online, store, scope, target, state, sent, echo } = await fixture(t);
  const id = await stage('queued', true);
  online();
  assert.equal(await model.sendOfflineQueueItemNow(id), false);
  assert.equal((await state())[0].receiptState, 'unknown');
  model.updateDraft('successor');
  await model.persistDraft();
  await echo('other');
  await model.drainAutoSendOfflineQueue();
  assert.equal((await state())[0].receiptState, 'unknown');
  assert.equal(await model.sendOfflineQueueItemNow(id), false);
  await echo(id.toUpperCase());
  await echo(id);
  assert.deepEqual(await store.list(scope), []);
  assert.equal(model.operationState, '');
  assert.deepEqual(model.offlineQueueItems, []);
  assert.deepEqual(await state(), []);
  assert.equal(model.draft, 'successor');
  assert.equal((await store.read(target)).text, 'successor');
  assert.deepEqual(sent, [{ target, id, text: 'queued' }]);
});

test('R22 a timed-out manual retry accepts only its new wire identifier, including after reload', async t => {
  const { model, respond, online, stage, state, sent, echo, row } = await fixture(t);
  const id = await stage('queued');
  online();
  respond(async () => { throw new HttpFailure(409, 'held_full'); });
  assert.equal(await model.sendOfflineQueueItemNow(id), false);
  respond(async () => { throw new HttpFailure(0, 'result_unknown', true); });
  assert.equal(await model.sendOfflineQueueItemNow(id), false);
  assert.equal(sent.length, 2);
  assert.notEqual(sent[1].id, id);
  await model.select(row, false);
  await echo(id);
  assert.equal((await state())[0].receiptState, 'unknown');
  await echo(sent[1].id);
  assert.deepEqual(await state(), []);
  assert.deepEqual(model.offlineQueueItems, []);
  assert.equal(sent.length, 2);
});

test('R22 a confirmed done receipt settles the offline copy even without a transcript', async t => {
  const { model, online, stage, state, sent } = await fixture(t);
  const id = await stage('queued');
  online();
  assert.equal(await model.sendOfflineQueueItemNow(id), false);
  model.features = ['client_ops'];
  model.repository.call = async () => ({ state: 'done' });
  await model.acknowledgeWrite(id);
  assert.deepEqual(await state(), []);
  assert.deepEqual(model.offlineQueueItems, []);
  assert.equal(sent.length, 1);
});

test('R22 the background drain has no foreground outbox copy and still reconciles a later echo', async t => {
  const { model, online, stage, state, sent, echo, row, store, scope } = await fixture(t);
  const id = await stage('queued', true);
  await model.select(session('other'), false);
  online();
  await model.drainAutoSendOfflineQueue();
  assert.equal(sent.length, 1);
  assert.equal((await state())[0].receiptState, 'unknown');
  assert.deepEqual(await store.list(scope), []);
  await echo(id);
  assert.equal((await state()).length, 1);
  await model.select(row, false);
  await echo(id);
  assert.deepEqual(await state(), []);
  assert.deepEqual(model.offlineQueueItems, []);
  assert.equal(sent.length, 1);
});

test('R22 another live model reading the same database cannot convert an active dispatch to unknown', async t => {
  const { queue, scope, target, state, handle } = await fixture(t);
  await queue.stage(scope, target, 'op', 'queued', true);
  assert.ok(await queue.claimForDispatch(scope, target, 'op', 'manual'));
  const peer = new OfflineOutboxQueue(await handle());
  const [live] = (await peer.loadChat(scope, target)).items;
  assert.equal(await peer.claimForDispatch(scope, target, 'op', 'manual'), undefined);
  await queue.settleDispatchResult(scope, target, 'op', 'failed_pre_dispatch', 'request_updated');
  const [failed] = await state();
  assert.deepEqual([live.status, live.receiptState, failed.status, failed.receiptState],
    ['sending', 'pending', 'failed', 'failed']);
  assert.equal(canManualSendOfflineItem(failed, true), true);
  assert.equal(canAutoSendOfflineItem(failed), false);
});

test('R22 a cold database snapshot with a sending marker has no live lease or retry authority', async t => {
  const { queue, local, scope, target, handle } = await fixture(t);
  await queue.stage(scope, target, 'op', 'queued', true);
  assert.ok(await queue.claimForDispatch(scope, target, 'op', 'manual'));
  await local.close();
  const [item] = (await new OfflineOutboxQueue(await handle()).loadChat(scope, target)).items;
  assert.deepEqual([item.status, item.receiptState], ['paused', 'unknown']);
  assert.equal(canManualSendOfflineItem(item, true), false);
  assert.equal(canAutoSendOfflineItem(item), false);
});

for (const offline of [false, true]) {
  test('R22 a second editor must not orphan an active ' + (offline ? 'queued' : 'direct') + ' send', async t => {
    const { model, handle, scope, online, stage, respond, row, store } = await fixture(t);
    const id = offline ? await stage('queued') : '';
    online();
    if (!offline) model.updateDraft('direct');
    const started = Promise.withResolvers(), release = Promise.withResolvers();
    respond(() => { started.resolve(); return release.promise; });
    const sending = offline ? model.sendOfflineQueueItemNow(id) : model.send();
    await waitForRequest(started.promise, sending);
    const peer = new ClientModel(await handle());
    t.after(() => stopClientTimers(peer));
    peer.foreground = false;
    peer.profile = model.profile;
    await peer.select(row, false);
    const observed = [peer.operationState, peer.offlineQueueItems[0]?.status, (await store.list(scope))[0].state];
    release.reject(new HttpFailure(409, 'held_full'));
    assert.equal(await sending, false);
    assert.deepEqual(observed, ['pending', offline ? 'sending' : undefined, 'pending']);
    await peer.restoreLocalDelivery();
    assert.equal(peer.operationState, 'failed');
    assert.equal((await store.list(scope))[0].state, 'failed');
  });
}

test('R22 an echo for a never-dispatched pending item cannot claim text from the queue', async t => {
  const { stage, state, echo, sent } = await fixture(t);
  const id = await stage('queued');
  await echo(id);
  assert.equal((await state())[0].status, 'pending');
  assert.equal(sent.length, 0);
});

test('R22 each manual retry has a fresh wire identity and leaves only the current local send', async t => {
  const { model, online, stage, state, sent, respond, echo, scope, store } = await fixture(t);
  const id = await stage('queued');
  online();
  respond(async () => { throw new HttpFailure(409, 'held_full'); });
  assert.equal(await model.sendOfflineQueueItemNow(id), false);
  assert.equal(await model.sendOfflineQueueItemNow(id), false);
  respond(async () => { throw new HttpFailure(0, 'result_unknown', true); });
  assert.equal(await model.sendOfflineQueueItemNow(id), false);
  assert.equal(new Set(sent.map(row => row.id)).size, 3);
  assert.deepEqual((await store.list(scope)).map(row => row.id), [sent[2].id]);
  await echo(sent[1].id);
  assert.equal((await state())[0].receiptState, 'unknown');
  await echo(sent[2].id);
  assert.deepEqual(await state(), []);
});

test('R22 an unsaved edit queued before its autosave does not resurrect the prior draft', async t => {
  const { model, target, store, state } = await fixture(t);
  model.updateDraft('old');
  await model.persistDraft();
  model.updateDraft('latest');
  assert.equal(await model.queueOfflineMessage(model.draft), true);
  assert.deepEqual((await state()).map(row => row.text), ['latest']);
  assert.equal((await store.read(target)).text, '');
  assert.equal(model.draft, '');
});

async function realTimeout(t, background = false) {
  const f = await fixture(t);
  const { model, stage, online, state } = f;
  const id = await stage('queued', background);
  if (background) await model.select(session('other'), false);
  online();
  const posts = [], lookups = [];
  let verdict = 'unknown';
  const repo = new HubRepository({ managerId: 'work', hubId: model.profile.id }, model.local, () => {
    model.unresolvedWrites = repo.mutations.blocked();
  }, 'work', {
    async request(path, method, body, op) {
      if (method === 'POST') {
        posts.push({ path, id: JSON.parse(body).client_msg_id, op });
        return JSON.stringify({ state: 'unknown' });
      }
      lookups.push(path);
      return JSON.stringify({ state: verdict });
    }
  });
  model.repository = repo;
  model.features = ['client_ops'];
  if (background) await model.drainAutoSendOfflineQueue();
  else assert.equal(await model.sendOfflineQueueItemNow(id), false);
  assert.equal(posts.length, 1);
  assert.equal(posts[0].id, id);
  assert.equal(repo.mutations.record(id).state, 'unknown');
  assert.equal((await state())[0].receiptState, 'unknown');
  return { ...f, id, repo, posts, lookups, decide: state => { verdict = state; } };
}

test('R22 a background echo closes the matching Hub journal as well as the queue', async t => {
  const { model, repo, posts, row, state, echo, id } = await realTimeout(t, true);
  await model.select(row, false);
  await echo(id.toUpperCase());
  assert.equal(repo.mutations.record(id).state, 'done');
  assert.equal(model.unresolvedWrites.length, 0);
  assert.deepEqual(await state(), []);
  assert.deepEqual(model.offlineQueueItems, []);
  assert.equal(posts.length, 1);
});

test('R22 a background operation receipt closes the queue on return without an echo', async t => {
  const { model, repo, posts, row, state, id, decide } = await realTimeout(t, true);
  decide('done');
  await model.reconcileWrites();
  assert.equal(repo.mutations.record(id).state, 'done');
  await model.select(row, false);
  assert.deepEqual(await state(), []);
  assert.deepEqual(model.offlineQueueItems, []);
  assert.equal(posts.length, 1);
});

test('R22 a definitive failed operation releases only manual retry, never automatic replay', async t => {
  const { model, repo, posts, state, id, decide } = await realTimeout(t);
  decide('failed');
  await model.acknowledgeWrite(id);
  assert.equal(repo.mutations.record(id).state, 'failed');
  assert.equal(model.operationState, 'failed');
  const [item] = await state();
  assert.equal(item.status, 'failed');
  assert.equal(model.offlineQueueItems[0].status, 'failed');
  assert.equal(canManualSendOfflineItem(item, true), true);
  assert.equal(canAutoSendOfflineItem(item), false);
  await model.drainAutoSendOfflineQueue();
  assert.equal(posts.length, 1);
});

test('R22 acknowledging an unconfirmed operation is not a server failure or permission to retry', async t => {
  const { model, repo, posts, state, id } = await realTimeout(t);
  await model.acknowledgeWrite(id);
  assert.notEqual(repo.mutations.record(id).state, 'failed');
  const [item] = await state();
  assert.equal(item.receiptState, 'unknown');
  assert.equal(canManualSendOfflineItem(item, true), false);
  assert.equal(canAutoSendOfflineItem(item), false);
  assert.equal(posts.length, 1);
});

test('R22 HubRepository preserves plain-text 409 status and certainty without throwing a JSON parse error', async t => {
  const { local } = await fixture(t);
  const repo = new HubRepository({ managerId: 'work', hubId: 'hub' }, local, undefined, 'work', {
    async request() {
      throw new HttpFailure(409, 'conflict', false, false, '', '', '', '', '', 'conflict: plain text');
    }
  });
  await assert.rejects(
    repo.call('/api/v1/sessions/desktop/original/messages', 'POST', { text: 'hi' }),
    err => err instanceof HttpFailure && err.status === 409 && err.resultUnknown === false && err.code === 'conflict'
  );
});

test('R22 transferToDraft pre-persist disarm preserves dispatchId and lastError before persist settles', async t => {
  const { queue, local, scope, target } = await fixture(t);
  await queue.stage(scope, target, 'op-draft', 'failed text', true);
  const claimed = await queue.claimForDispatch(scope, target, 'op-draft', 'manual');
  assert.ok(claimed?.dispatchId);
  await queue.settleDispatchResult(scope, target, 'op-draft', 'failed_pre_dispatch', 'held_full');

  let observedMidPersist;
  await queue.transferToDraft(scope, target, 'op-draft', async () => {
    const raw = await local.get(offlineOutboxChatKey(scope, target));
    observedMidPersist = JSON.parse(raw).items[0];
    return false;
  });
  assert.equal(observedMidPersist.status, 'paused');
  assert.equal(observedMidPersist.autoSendOnReconnect, false);
  assert.equal(observedMidPersist.dispatchId, claimed.dispatchId, 'disarmed copy must retain dispatchId');
  assert.equal(observedMidPersist.lastError, 'held_full', 'disarmed copy must retain lastError');

  const [restored] = (await queue.loadChat(scope, target)).items;
  assert.equal(restored.status, 'failed');
  assert.equal(restored.dispatchId, claimed.dispatchId);
  assert.equal(restored.lastError, 'held_full');
});

test('R22 clearScope removes a stale empty targets index row when no target entries remain', async t => {
  const { queue, local, scope } = await fixture(t);
  const idxKey = offlineOutboxIndexKey(scope);
  await local.put(idxKey, JSON.stringify({ targets: [] }));
  assert.equal(await local.get(idxKey), '{"targets":[]}');
  await queue.clearScope(scope);
  assert.equal(await local.get(idxKey), '', 'clearScope must remove stale empty index row');
});

for (const prior of ['', 'old saved']) {
  test('R22 staging an unsaved debounced edit never overwrites or clears a newer draft saved by another window (prior=' + (prior || 'empty') + ')', async t => {
    const { model, target, handle, state } = await fixture(t);
    if (prior) {
      model.updateDraft(prior);
      await model.persistDraft();
    }
    model.updateDraft('window A unsaved');
    assert.notEqual(model.draftTimer, -1, 'debounce timer should still be pending before staging');
    const peer = new ChatDraftStore(await handle());
    await peer.save(target, { text: 'window B newer', context: '', revision: 'peer-rev' });

    assert.equal(await model.queueOfflineMessage(model.draft), true);
    assert.deepEqual((await state()).map(row => row.text), ['window A unsaved']);
    const persisted = await peer.read(target);
    assert.deepEqual([persisted.text, persisted.revision], ['window B newer', 'peer-rev'],
      'staging a debounced edit must neither overwrite nor clear another window’s newer draft');
    assert.deepEqual([model.draft, model.draftRevision], ['window B newer', 'peer-rev']);
  });
}
