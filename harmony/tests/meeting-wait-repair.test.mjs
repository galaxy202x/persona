import test from 'node:test';
import assert from 'node:assert/strict';
import {registerHooks} from 'node:module';
import {setImmediate as nextTurn} from 'node:timers/promises';
import {localStoreDatabase} from './support/local-store-sqlite.mjs';
import {resolveArkTSImport} from './support/arkts-import.mjs';
import {stopClientTimers, waitForRequest} from './support/test-resources.mjs';

const root = new URL('../entry/src/main/ets/models/', import.meta.url);
const {ClientModel} = await import(new URL('ClientModel.ets', root));
const {ClientModel: ColdClient} = await import(new URL('ClientModel.ets#restart/ClientModel.ets', root));
const {HubRepository} = await import(new URL('HubRepository.ets', root));
registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/MeetingsBookingModel.ets') || context.parentURL?.endsWith('/MeetingsSessionCoordinator.ets')) {
      if (specifier === '../platform/HubTransport') return {url:'client-boundary:../platform/HubTransport',shortCircuit:true};
      if (specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});
const {MeetingsBookingModel} = await import(new URL('MeetingsBookingModel.ets', root));
const {MeetingsSessionCoordinator} = await import(new URL('MeetingsSessionCoordinator.ets', root));
const {MeetingWaitStore} = await import(new URL('MeetingWaitStore.ets', root));
const {HttpFailure} = await import('client-boundary:../platform/HubTransport');
const post = '/api/v1/meetings/join', status = '/api/v1/meetings/joins/wait-a';
const waiting = {provider:'feishu', join_id:'wait-a', state:'waiting', give_up_at:'2099-01-01T00:00:00Z', message:'private-title'};
const handle = JSON.stringify(['feishu','wait-a']);

async function fixture(t, id, failures = 1) {
  const open = localStoreDatabase(t);
  const h = {posts:0, polls:0, deletes:0, writes:0, failures, reply:() => waiting, key:''};
  const transport = { close() {}, async request(path, method) {
    if (path.startsWith('/api/v1/meetings/upcoming?')) return JSON.stringify({
      providers:[{provider:'feishu',calendar:'ready'}], events:[], until:'2099-02-01T00:00:00Z'
    });
    if (path === '/api/v1/meetings/bookings') return '{"bookings":[]}';
    if (method === 'POST' && path === post) { h.posts++; return JSON.stringify(waiting); }
    if (method === 'GET' && path === status) { h.polls++; return JSON.stringify(await h.reply()); }
    if (method === 'DELETE' && path === status) { h.deletes++; return JSON.stringify({...waiting,state:'cancelled'}); }
    throw Error('unexpected request: ' + method + ' ' + path);
  }};
  async function pane(Type, generation = 'paired', pair = false) {
    const local = await open(id + '.db');
    // Fail only the requested waiting-handle writes. All SQLite reads, CAS
    // checks, journal writes and failed/confirmed request handling stay real.
    const update = local.updateRecords.bind(local);
    local.updateRecords = async (key, ...args) => {
      if (key.includes('meetings.waiting.v2:')) {
        h.key = key;
        h.writes++;
        if (h.failures > 0) { h.failures--; throw Error('storage_unavailable'); }
      }
      return update(key, ...args);
    };
    const model = new Type(local);
    t.after(() => stopClientTimers(model));
    model.profile.id = model.profile.hubId = id;
    model.profile.manager = 'work';
    const host = model.connectionHost();
    if (pair) host.retirePairing(id);
    model.vault = {};
    host.pruneShareTargets(true,model.profile);
    model.vault.pendingSession.generation = generation;
    host.setSessionToken('fixture-only');
    model.connected = true;
    model.generation = 1;
    model.features = ['meetings_join'];
    model.repository = new HubRepository({hubId:id, managerId:'work'}, local, () => {}, 'work', transport);
    const page = new MeetingsBookingModel();
    await page.refresh(model);
    return {model,page,local};
  }
  const first = await pane(ClientModel, 'paired', true);
  const result = await first.page.joinByInput(first.model, '999000111','passcode-only');
  assert.equal(result?.state, 'waiting');
  assert.equal(first.page.waitStorageFailed, failures > 0);
  assert.equal(h.writes, 1);
  assert.equal(h.posts, 1);
  const read = () => first.local.get(h.key);
  assert.equal(await read(), failures ? '' : handle);
  return {h, pane, read, ...first};
}

for (const via of ['refresh','poll','normal']) {
  test('R35 confirmed waiting survives restart after ' + via + ' without another POST', async t => {
    const {h, page, model, pane, read} = await fixture(t, 'repair-' + via, via === 'normal' ? 0 : 1);
    if (via === 'refresh') await page.refresh(model);
    else await Promise.all([page.pollActiveJoin(model),page.pollActiveJoin(model)]);
    const before = h.polls, writes = h.writes, warned = page.waitStorageFailed, saved = await read();
    page.reset();
    const cold = await pane(ColdClient);
    const restored = cold.page.activeJoin?.state, allowed = cold.page.canStartJoin();
    await cold.page.joinByInput(cold.model, '999000111');
    assert.deepEqual({before,writes,warned,saved,restored,allowed,gets:h.polls-before,posts:h.posts},
      {before:1,writes:via === 'normal' ? 1 : 2,warned:false,saved:handle,restored:'waiting',allowed:false,gets:1,posts:1});
    await cold.page.pollActiveJoin(cold.model);
    assert.equal(h.writes, writes, 'healthy status polls do not rewrite a durable checkpoint');
  });
}

test('R35 a failed automatic repair is bounded and an explicit refresh can retry only the lookup and checkpoint', async t => {
  const {h,page,model,read} = await fixture(t,'repair-bound',5);
  let timer;
  const scheduler = {setTimeout(fn) { timer = fn; return 1; }, clearTimeout() { timer = undefined; }};
  const coordinator = new MeetingsSessionCoordinator(page, {}, scheduler);
  coordinator.scopeOwner = model.scope();
  coordinator.syncWaitingJoinPoll(model, () => ({pageAvailable:true,visible:true,isRecordingsRoot:true,scopeKey:model.scope()}));
  for (let i = 0; i < 5; ++i) {
    const fire = timer;
    timer = undefined;
    assert.equal(typeof fire, 'function');
    fire();
    await nextTurn();
  }
  assert.equal(h.polls, 5);
  assert.equal(h.writes, 2, 'only one extra automatic write per unsaved wait');
  assert.equal(page.waitStorageFailed, true);
  assert.equal(await read(), '');
  h.failures = 0;
  await page.refresh(model);
  assert.equal(await read(), handle);
  assert.equal(h.writes, 3);
  assert.equal(page.waitStorageFailed, false);
  assert.equal(h.posts, 1);
});

test('R35 a remount can verify and repair the missing handle, but another pairing cannot borrow it', async t => {
  const {h,page,pane,read} = await fixture(t, 'repair-remount');
  page.reset();
  const replacement = await pane(ClientModel, 'different');
  assert.equal(replacement.page.activeJoin, null);
  assert.equal(h.polls,0);
  const same = await pane(ClientModel);
  assert.equal(same.page.activeJoin?.joinId, waiting.join_id);
  assert.equal(same.page.canStartJoin(), false);
  assert.equal(await read(), handle);
  assert.deepEqual([h.posts,h.polls,h.writes],[1,1,2]);
});

test('R35 malformed, misdirected, expired or terminal status cannot repair a waiting checkpoint', async t => {
  const {h,page,model,read} = await fixture(t,'repair-untrusted');
  for (const response of [{}, {...waiting,join_id:'another'}, {...waiting,provider:'other'},
      {...waiting,give_up_at:'invalid'}, {...waiting,give_up_at:'2020-01-01T00:00:00Z'}, {...waiting,state:'cancelled'}]) {
    h.reply = () => response;
    await page.pollActiveJoin(model);
    assert.equal(h.writes,1);
    assert.equal(await read(),'');
  }
  h.reply = () => waiting;
  await page.pollActiveJoin(model);
  assert.equal(page.activeJoin?.state, 'cancelled');
  assert.equal(await read(),'');
  assert.equal(h.posts,1);
});

for (const reason of ['cancel','peer','replacement','retired','peer-saved']) {
  test('R35 late waiting cannot revive a superseded checkpoint after ' + reason, async t => {
    const {h,page,model,local,pane,read} = await fixture(t,'repair-' + reason);
    const started = Promise.withResolvers(), response = Promise.withResolvers();
    h.reply = () => { started.resolve(); return response.promise; };
    const pending = page.pollActiveJoin(model);
    await waitForRequest(started.promise,pending);
    h.reply = () => waiting;
    const newer = JSON.stringify(['feishu','wait-b']);
    try {
      if (reason === 'cancel') assert.equal(await page.cancelActiveJoin(model), true);
      if (reason === 'peer') {
        const peer = await pane(ClientModel);
        assert.equal(peer.page.activeJoin?.state, 'waiting');
        assert.equal(await peer.page.cancelActiveJoin(peer.model), true);
      }
      if (reason === 'replacement') await local.put(h.key,newer);
      if (reason === 'retired') model.connectionHost().retirePairing(model.profile.id);
      if (reason === 'peer-saved') {
        const peer = await pane(ClientModel);
        assert.equal(peer.page.activeJoin?.state, 'waiting');
        assert.equal(await read(),handle);
      }
    } finally {
      response.resolve(waiting);
      await pending;
    }
    assert.equal(await read(), reason === 'replacement' ? newer : reason === 'peer-saved' ? handle : '');
    assert.equal(h.writes, ['peer','peer-saved'].includes(reason) ? 2 : 1);
    assert.equal(h.posts,1);
    if (reason === 'peer' || reason === 'replacement') {
      assert.equal(page.activeJoin, null);
      assert.equal(page.canStartJoin(),false);
    }
  });
}

test('R35 retiring a pairing while repair reads SQLite closes the fence before compare-and-write', async t => {
  const {h,page,model,local,read} = await fixture(t,'repair-read-fence');
  const started = Promise.withResolvers(), resume = Promise.withResolvers();
  const get = local.get.bind(local);
  local.get = async key => {
    if (key === h.key) {
      started.resolve(true);
      await resume.promise;
    }
    return get(key);
  };
  const pending = page.pollActiveJoin(model);
  const reading = await Promise.race([started.promise, pending.then(() => false)]);
  model.connectionHost().retirePairing(model.profile.id);
  resume.resolve();
  await pending;
  assert.equal(reading,true,'the authoritative result must reconcile its scoped storage slot');
  assert.equal(await read(),'');
  assert.equal(h.writes,1);
  assert.equal(h.posts,1);
});

async function calendarFixture(t, id) {
  const open = localStoreDatabase(t);
  const event = {
    provider: 'feishu', title: 'Planning', event_id: 'event-A',
    start: '2099-01-03T10:00:00Z', end: '2099-01-03T11:00:00Z'
  };
  const h = {
    posts: 0, polls: 0, deletes: 0, writes: 0, key: '',
    events: [event], bookings: [],
    onPost: () => ({}),
    onPoll: () => waiting,
    onDelete: () => ({ ...waiting, state: 'cancelled' })
  };
  const transport = {
    close() {},
    async request(path, method) {
      if (path.startsWith('/api/v1/meetings/upcoming?')) {
        return JSON.stringify({
          providers: [{ provider: 'feishu', calendar: 'ready' }],
          events: h.events, until: '2099-02-01T00:00:00Z'
        });
      }
      if (path === '/api/v1/meetings/bookings') return JSON.stringify({ bookings: h.bookings });
      if (method === 'POST' && path === post) { h.posts++; return JSON.stringify(await h.onPost()); }
      if (method === 'GET' && path === status) { h.polls++; return JSON.stringify(await h.onPoll()); }
      if (method === 'DELETE' && path === status) { h.deletes++; return JSON.stringify(await h.onDelete()); }
      throw Error('unexpected request: ' + method + ' ' + path);
    }
  };
  async function pane(Type = ClientModel, { generation = 'paired', pair = false, refresh = true } = {}) {
    const local = await open(id + '.db');
    const update = local.updateRecords.bind(local);
    local.updateRecords = async (key, ...args) => {
      if (key.includes('meetings.waiting.v2:')) { h.key = key; h.writes++; }
      return update(key, ...args);
    };
    const model = new Type(local);
    t.after(() => stopClientTimers(model));
    model.profile.id = model.profile.hubId = id;
    model.profile.manager = 'work';
    const host = model.connectionHost();
    if (pair) host.retirePairing(id);
    model.vault = {};
    host.pruneShareTargets(true, model.profile);
    model.vault.pendingSession.generation = generation;
    host.setSessionToken('fixture-only');
    model.connected = true;
    model.generation = 1;
    model.features = ['meetings_join'];
    model.repository = new HubRepository({ hubId: id, managerId: 'work' }, local, () => {}, 'work', transport);
    const page = new MeetingsBookingModel();
    if (refresh) await page.refresh(model);
    const waitKey = () => h.key || ('view:' + model.scope() + ':meetings.waiting.v2:' + JSON.stringify([id, generation]));
    return { model, page, local, read: () => local.get(waitKey()) };
  }
  return { h, event, pane };
}

test('R35 P1-1 failed remember() read still stages unsaved wait so authoritative waiting GET repairs SQLite', async t => {
  const { h, event, pane } = await calendarFixture(t, 'p1-remember-read');
  const first = await pane(ClientModel, { pair: true });
  const origGet = first.local.get.bind(first.local);
  let failRead = false;
  first.local.get = async key => {
    if (failRead && key.includes('meetings.waiting.v2:')) throw new Error('storage_unavailable');
    return origGet(key);
  };
  h.onPost = () => {
    failRead = true;
    h.events = [{ ...event, join_state: 'waiting' }];
    h.bookings = [{
      id: 'booking-A', provider: 'feishu', source: 'owner', repeat: 'once', created_at: '2099-01-02T00:00:00Z',
      next: { event_id: event.event_id, start: event.start, end: event.end, join_id: 'wait-a', join_state: 'waiting' }
    }];
    return {};
  };
  h.onPoll = () => { throw new HttpFailure(503, 'unavailable'); };
  await first.page.joinOccurrence(first.model, 'feishu', event.event_id);
  await nextTurn();
  assert.equal(first.page.activeJoin?.joinId, 'wait-a');
  assert.equal(first.page.waitStorageFailed, true, 'failed remember() read must surface storage failure');
  assert.equal(await origGet('view:' + first.model.scope() + ':meetings.waiting.v2:' + JSON.stringify(['p1-remember-read', 'paired'])), '');

  // Storage recovers: an authoritative waiting GET must repair SQLite instead of returning replaced and dropping the wait.
  failRead = false;
  h.onPoll = () => waiting;
  const polled = await first.page.pollActiveJoin(first.model);
  assert.equal(polled?.state, 'waiting');
  assert.equal(first.page.activeJoin?.joinId, 'wait-a');
  assert.equal(first.page.waitStorageFailed, false);
  assert.equal(await first.read(), handle);

  first.page.reset();
  const cold = await pane(ColdClient);
  assert.equal(cold.page.activeJoin?.joinId, 'wait-a');
  assert.equal(cold.page.canStartJoin(), false);
  assert.equal(h.posts, 1);
});

test('R35 P1-2 persistence-enabled minimal calendar wait 404 settles SQLite checkpoint and admits next join', async t => {
  const { h, event, pane } = await calendarFixture(t, 'p1-min-wait-404');
  const first = await pane(ClientModel, { pair: true });
  h.onPost = () => {
    h.events = [{ ...event, join_state: 'waiting' }];
    h.bookings = [{
      id: 'booking-A', provider: 'feishu', source: 'owner', repeat: 'once', created_at: '2099-01-02T00:00:00Z',
      next: { event_id: event.event_id, start: event.start, end: event.end, join_id: 'wait-a', join_state: 'waiting' }
    }];
    return {};
  };
  h.onPoll = () => { throw new HttpFailure(503, 'unavailable'); };
  await first.page.joinOccurrence(first.model, 'feishu', event.event_id);
  await nextTurn();
  assert.equal(first.page.activeJoin?.joinId, 'wait-a');
  assert.equal(await first.read(), handle, 'minimal calendar wait must persist its SQLite checkpoint');

  // Definitive 404 during calendar reconciliation must settle the SQLite checkpoint so no orphan blocks future joins.
  h.onPoll = () => { throw new HttpFailure(404, 'not_found'); };
  await first.page.refresh(first.model);
  await nextTurn();
  assert.equal(first.page.activeJoin, null);
  assert.equal(await first.read(), '', 'definitive 404 reconciliation must clear persisted wait checkpoint');

  // Clear calendar state and verify fresh submission is admitted without orphan blocking.
  h.events = [];
  h.bookings = [];
  await first.page.refresh(first.model);
  h.onPost = () => ({ ...waiting, join_id: 'wait-b' });
  const nextJoin = await first.page.joinByInput(first.model, '999000222');
  assert.equal(nextJoin?.joinId, 'wait-b');
  assert.equal(h.posts, 2);
});

test('R35 P1-3 delayed calendar reconciliation GET cannot resurrect a wait cancelled in another window', async t => {
  const { h, event, pane } = await calendarFixture(t, 'p1-delayed-reconcile');
  const winA = await pane(ClientModel, { pair: true });
  const getStarted = Promise.withResolvers();
  const getRelease = Promise.withResolvers();
  let paused = false;
  h.onPost = () => {
    h.events = [{ ...event, join_state: 'waiting' }];
    h.bookings = [{
      id: 'booking-A', provider: 'feishu', source: 'owner', repeat: 'once', created_at: '2099-01-02T00:00:00Z',
      next: { event_id: event.event_id, start: event.start, end: event.end, join_id: 'wait-a', join_state: 'waiting' }
    }];
    return {};
  };
  h.onPoll = () => {
    if (!paused) { paused = true; getStarted.resolve(); return getRelease.promise; }
    return waiting;
  };
  await winA.page.joinOccurrence(winA.model, 'feishu', event.event_id);
  await getStarted.promise;

  // Window B cancels the same wait and settles the shared storageOwner slot before Window A's delayed GET returns.
  const winB = await pane(ClientModel);
  const storeB = MeetingWaitStore.capture(winB.model);
  await storeB.remember({ provider: 'feishu', joinId: 'wait-a' });
  await storeB.settle({ provider: 'feishu', joinId: 'wait-a' });
  assert.equal(await winB.read(), '');

  getRelease.resolve(waiting);
  await nextTurn();
  await nextTurn();
  assert.equal(winA.page.activeJoin, null, 'delayed reconciliation GET must not resurrect cancelled wait in UI');
  assert.equal(await winA.read(), '', 'delayed reconciliation GET must not resurrect cancelled wait in SQLite');

  const remount = await pane(ClientModel);
  assert.equal(remount.page.activeJoin, null);
  assert.equal(remount.page.canStartJoin(), true);
});

test('R35 P1-4 retiring a pairing between lease.read and queued SQLite commit aborts compareAndWrite', async t => {
  const { h, page, model, local, read } = await fixture(t, 'p1-commit-fence');
  // Hold the LocalStore write queue with an unrelated write so compareAndWrite queues AFTER lease.read() returns.
  const gate = Promise.withResolvers();
  const rawInsert = local.store.insert.bind(local.store);
  let blockNextInsert = true;
  local.store.insert = async (...args) => {
    if (blockNextInsert) {
      blockNextInsert = false;
      await gate.promise;
    }
    return rawInsert(...args);
  };
  const blocker = local.put('unrelated.key', '1');
  const readDone = Promise.withResolvers();
  const origGet = local.get.bind(local);
  local.get = async key => {
    const out = await origGet(key);
    if (key === h.key) readDone.resolve();
    return out;
  };
  const poll = page.pollActiveJoin(model);
  await readDone.promise;
  await nextTurn();
  // Retire pairing AFTER lease.read() has already returned '', while compareAndWrite is queued behind blocker.
  model.connectionHost().retirePairing(model.profile.id);
  gate.resolve();
  await Promise.all([blocker, poll]);
  assert.equal(await read(), '', 'retired pairing must abort queued SQLite compareAndWrite before commit');
});

test('R35 P1-5 post-await ownership and state rechecks block repair from overwriting joined or reset state', async t => {
  const { h, page, model, local, read } = await fixture(t, 'p1-post-await');
  const repairPaused = Promise.withResolvers();
  const repairResume = Promise.withResolvers();
  const origGet = local.get.bind(local);
  let pauseOnce = true;
  local.get = async key => {
    if (pauseOnce && key === h.key) {
      pauseOnce = false;
      repairPaused.resolve();
      await repairResume.promise;
    }
    return origGet(key);
  };
  const poll = page.pollActiveJoin(model);
  await repairPaused.promise;
  // Concurrently promote activeJoin to joined while repair is awaiting storage.
  page.activeJoin = { ...page.activeJoin, state: 'joined', recordingId: 'rec-live' };
  repairResume.resolve();
  await poll;
  assert.equal(page.activeJoin?.state, 'joined', 'stale waiting poll must not overwrite concurrent joined state');
  assert.equal(page.activeJoin?.recordingId, 'rec-live');
  assert.equal(await read(), '', 'promoted joined wait must not write back a waiting checkpoint');

  // Also verify restoreWaitingJoin post-await recheck when reset() happens while repair is awaiting storage.
  const f2 = await fixture(t, 'p1-post-await-restore');
  f2.page.reset();
  const restored = new MeetingsBookingModel();
  const p2Paused = Promise.withResolvers();
  const p2Resume = Promise.withResolvers();
  const origUpdate = f2.local.updateRecords.bind(f2.local);
  f2.local.updateRecords = async (key, ...args) => {
    if (key === f2.h.key) {
      p2Paused.resolve();
      await p2Resume.promise;
    }
    return origUpdate(key, ...args);
  };
  const refreshP = restored.refresh(f2.model);
  await p2Paused.promise;
  restored.reset();
  p2Resume.resolve();
  await refreshP;
  assert.equal(restored.activeJoin, null, 'reset during restoreWaitingJoin repair must not publish stale activeJoin');
});

test('R35 P1-6 restored and replaced join cards clear stale labels and reject old card identities even with same joinId', async t => {
  const { h, page, model, local } = await fixture(t, 'p1-card-identity', 0);
  page.activeJoinLabel = 'Board Private Sync';
  page.activeJoinPrivate = true;
  const oldCard = page.activeJoin;
  assert.equal(page.ownsJoinCard(model, oldCard), true);

  // Reset and restore the EXACT SAME joinId/provider/state: old card must be rejected and stale label/privacy cleared.
  page.reset();
  await page.refresh(model);
  assert.equal(page.activeJoin?.joinId, 'wait-a');
  assert.equal(page.activeJoinLabel, '', 'restored join must not retain stale label');
  assert.equal(page.activeJoinPrivate, false, 'restored join must not retain stale privacy flag');
  assert.equal(page.ownsJoinCard(model, oldCard), false, 'old card from prior attempt must fail ownsJoinCard even with same joinId');
  assert.equal(await page.cancelActiveJoin(model, oldCard), false);
  assert.equal(h.deletes, 0);
  assert.equal(page.ownsJoinCard(model, page.activeJoin), true);

  // Also verify replacement clears activeJoinLabel and activeJoinPrivate cleanly.
  const f2 = await fixture(t, 'p1-card-replace-label', 1);
  f2.page.activeJoinLabel = 'Wrong Title';
  f2.page.activeJoinPrivate = true;
  await f2.local.put(f2.h.key, JSON.stringify(['feishu', 'wait-b']));
  await f2.page.pollActiveJoin(f2.model);
  assert.equal(f2.page.activeJoin, null);
  assert.equal(f2.page.activeJoinLabel, '');
  assert.equal(f2.page.activeJoinPrivate, false);
});

test('R35 P2-1 explicit refresh during in-flight automatic poll repairs without starvation', async t => {
  const { h, page, model, read } = await fixture(t, 'p2-explicit-inflight', 2);
  // Exhaust the 1 automatic repair write retry.
  await page.pollActiveJoin(model, false);
  assert.equal(h.writes, 2);
  assert.equal(page.waitStorageFailed, true);

  // Storage recovers while an automatic poll is in flight; user triggers explicit refresh concurrently.
  const pollStarted = Promise.withResolvers();
  const pollRelease = Promise.withResolvers();
  h.reply = () => { pollStarted.resolve(); return pollRelease.promise; };
  const autoPoll = page.pollActiveJoin(model, false);
  await pollStarted.promise;
  h.failures = 0;
  h.reply = () => waiting;
  const explicitRefresh = page.refresh(model);
  pollRelease.resolve(waiting);
  await Promise.all([autoPoll, explicitRefresh]);
  assert.equal(await read(), handle, 'explicit refresh racing an in-flight automatic poll must repair SQLite');
  assert.equal(page.waitStorageFailed, false);
});

test('R35 P2-2 transient read error during automatic repair does not consume the single automatic write retry', async t => {
  const { h, page, model, local, read } = await fixture(t, 'p2-read-budget', 1);
  const origGet = local.get.bind(local);
  let failReadOnce = true;
  local.get = async key => {
    if (failReadOnce && key === h.key) {
      failReadOnce = false;
      throw new Error('storage_unavailable');
    }
    return origGet(key);
  };
  await page.pollActiveJoin(model, false);
  assert.equal(h.writes, 1, 'read failure must not count as a write attempt');
  assert.equal(page.waitStorageFailed, true);

  // Next automatic poll still has its 1 automatic write retry intact and repairs SQLite.
  await page.pollActiveJoin(model, false);
  assert.equal(h.writes, 2);
  assert.equal(await read(), handle);
  assert.equal(page.waitStorageFailed, false);
});

test('R35 P2-3 compareAndWrite request_updated conflict during repair treats slot as replaced', async t => {
  const { h, page, model, local, read } = await fixture(t, 'p2-cas-conflict', 1);
  const newer = JSON.stringify(['feishu', 'wait-b']);
  const origGet = local.get.bind(local);
  let injectConflict = true;
  local.get = async key => {
    const val = await origGet(key);
    if (injectConflict && key === h.key) {
      injectConflict = false;
      // Another writer takes the slot right after repair's lease.read() returns ''.
      await local.put(h.key, newer);
    }
    return val;
  };
  await page.pollActiveJoin(model);
  assert.equal(page.activeJoin, null, 'CAS request_updated conflict must treat slot as replaced, not commit activeJoin');
  assert.equal(page.waitRecovery, 'unconfirmed');
  assert.equal(page.canStartJoin(), false);
  assert.equal(await read(), newer);
});

test('R35 P2-4 installMinimalJoinedView settles persisted waiting handle immediately', async t => {
  const { h, event, pane } = await calendarFixture(t, 'p2-minimal-joined');
  const first = await pane(ClientModel, { pair: true });
  const waitKey = 'view:' + first.model.scope() + ':meetings.waiting.v2:' + JSON.stringify(['p2-minimal-joined', 'paired']);
  h.onPost = () => {
    // Ambiguous POST returns unreadable {}, while backend actually joined and a prior waiting checkpoint exists.
    h.events = [{ ...event, join_state: 'joined' }];
    h.bookings = [{
      id: 'booking-A', provider: 'feishu', source: 'owner', repeat: 'once', created_at: '2099-01-02T00:00:00Z',
      next: { event_id: event.event_id, start: event.start, end: event.end, join_id: 'wait-a', join_state: 'joined' }
    }];
    return {};
  };
  const pollStarted = Promise.withResolvers();
  h.onPoll = async () => {
    // Simulate a persisted waiting checkpoint present when hydration hits a transient 503 -> installMinimalJoinedView.
    await first.local.put(waitKey, handle);
    pollStarted.resolve();
    throw new HttpFailure(503, 'unavailable');
  };
  await first.page.joinOccurrence(first.model, 'feishu', event.event_id);
  await pollStarted.promise;
  await nextTurn();
  await nextTurn();
  assert.equal(first.page.activeJoin?.state, 'joined');
  assert.equal(first.page.activeJoin?.joinId, 'wait-a');
  assert.equal(await first.local.get(waitKey), '', 'installMinimalJoinedView must settle persisted waiting handle');
});

test('R35 P2-5 MeetingsSessionCoordinator enforces give_up_at deadline on timer fire and foreground resume', async t => {
  const { h, page, model } = await fixture(t, 'p2-deadline-fire', 0);
  const futureMs = Date.now() + 5000;
  page.activeJoin = { ...page.activeJoin, giveUpAt: new Date(futureMs).toISOString() };
  let timer;
  const scheduler = { setTimeout(fn) { timer = fn; return 1; }, clearTimeout() { timer = undefined; } };
  const coordinator = new MeetingsSessionCoordinator(page, { reset() {}, suspendForHide() { return false; }, resumeFromHide() {}, refresh() { return Promise.resolve(); }, ruleSets: [], savingProvider: '', reconcileRequired: false }, scheduler);
  const ctx = () => ({ pageAvailable: true, visible: true, isRecordingsRoot: true, scopeKey: model.scope() });
  coordinator.scopeOwner = model.scope();
  coordinator.syncWaitingJoinPoll(model, ctx);
  assert.equal(typeof timer, 'function', 'timer should arm while deadline is still in the future');

  // Advance clock past give_up_at BEFORE timer fires and BEFORE foreground resume.
  const realNow = Date.now;
  Date.now = () => futureMs + 1000;
  try {
    const fire = timer;
    timer = undefined;
    fire();
    await nextTurn();
    assert.equal(h.polls, 0, 'overdue timer fire must not issue automatic GET');

    // Hide and resume foreground past deadline: must not issue automatic foreground poll.
    coordinator.suspendForHide(() => {});
    coordinator.syncLifecycle(model, ctx(), () => {}, () => {}, ctx);
    await nextTurn();
    assert.equal(h.polls, 0, 'overdue foreground resume must not issue automatic GET');
    assert.equal(timer, undefined, 'overdue foreground resume must not re-arm poll timer');
  } finally {
    Date.now = realNow;
  }
});

test('R35 P2-6 second store.read failure in restoreWaitingJoin surfaces waitStorageFailed', async t => {
  const { h, page, model, local } = await fixture(t, 'p2-second-read', 0);
  page.reset();
  const origGet = local.get.bind(local);
  let waitReads = 0;
  local.get = async key => {
    if (key === h.key) {
      waitReads++;
      if (waitReads === 2) throw new Error('storage_unavailable');
    }
    return origGet(key);
  };
  await page.refresh(model);
  assert.equal(waitReads, 2);
  assert.equal(page.waitStorageFailed, true, 'second storage read failure must set waitStorageFailed for storage_unavailable banner');
  assert.equal(page.waitRecovery, 'unconfirmed');
  assert.equal(page.activeJoin, null);
});

function mulberry32(seed) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6D2B79F5) >>> 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

test('R35 P1-7 seeded interleaving property model: 40 seeds x multi-window MeetingWaitStore + real SQLite', async t => {
  const open = localStoreDatabase(t);
  for (let seed = 1; seed <= 40; seed++) {
    const rng = mulberry32(seed * 7919 + 17);
    const id = 'model-seed-' + seed;
    const localA = await open(id + '.db');
    const localB = await open(id + '.db');
    const fault = { failRead: false, failWrite: false, writes: 0, postRetirementWrites: 0 };
    let retired = false;
    for (const loc of [localA, localB]) {
      const origGet = loc.get.bind(loc);
      const origUpd = loc.updateRecords.bind(loc);
      loc.get = async key => {
        if (fault.failRead && key.includes('meetings.waiting.v2:')) throw new Error('storage_unavailable');
        return origGet(key);
      };
      loc.updateRecords = async (key, ...args) => {
        if (key.includes('meetings.waiting.v2:')) {
          fault.writes++;
          if (fault.failWrite) throw new Error('storage_unavailable');
          const res = await origUpd(key, ...args);
          if (retired) fault.postRetirementWrites++;
          return res;
        }
        return origUpd(key, ...args);
      };
    }
    const makeModel = (loc, doPair) => {
      const m = new ClientModel(loc);
      t.after(() => stopClientTimers(m));
      m.profile.id = m.profile.hubId = id;
      m.profile.manager = 'work';
      const host = m.connectionHost();
      if (doPair) host.retirePairing(id);
      m.vault = {};
      host.pruneShareTargets(true, m.profile);
      m.vault.pendingSession.generation = 'gen-' + seed;
      host.setSessionToken('fixture-only');
      return m;
    };
    const modelA = makeModel(localA, true);
    const modelB = makeModel(localB, false);
    const storeA = MeetingWaitStore.capture(modelA);
    const storeB = MeetingWaitStore.capture(modelB);
    const waitKey = 'view:' + modelA.scope() + ':meetings.waiting.v2:' + JSON.stringify([id, 'gen-' + seed]);
    const rawRead = async () => {
      const prev = fault.failRead;
      fault.failRead = false;
      try { return await localA.get(waitKey); } finally { fault.failRead = prev; }
    };

    // Independent reference model state for this seed.
    let nextJoinSeq = 0;
    let activeHandle = null; // { provider, joinId, raw } | null
    let activeIsDurable = false;
    let autoRepairAttemptsOnCurrent = 0;
    const settled = new Set();
    const staleRevs = [];

    for (let step = 0; step < 36; step++) {
      const store = rng() < 0.5 ? storeA : storeB;
      const op = Math.floor(rng() * 9);
      if (op === 0) {
        // Toggle transient storage faults.
        fault.failRead = rng() < 0.35;
        fault.failWrite = rng() < 0.45;
      } else if (op === 8 && !retired) {
        // True concurrent two-window race on the same SQLite database.
        if (activeHandle === null) {
          // Dual-window concurrent submit: at most ONE POST may ever be admitted.
          let posts = 0;
          let winnerId = '';
          const idA = 'j-raceA-' + seed + '-' + (++nextJoinSeq);
          const idB = 'j-raceB-' + seed + '-' + (++nextJoinSeq);
          const [resA, resB] = await Promise.all([
            storeA.submit(async () => {
              posts++; winnerId = idA; await nextTurn();
              return { provider: 'feishu', joinId: idA, state: 'waiting', recordingId: '', reason: '', message: '', giveUpAt: '2099-01-01T00:00:00Z', retryable: false, action: 'none' };
            }),
            storeB.submit(async () => {
              posts++; winnerId = idB; await nextTurn();
              return { provider: 'feishu', joinId: idB, state: 'waiting', recordingId: '', reason: '', message: '', giveUpAt: '2099-01-01T00:00:00Z', retryable: false, action: 'none' };
            })
          ]);
          assert.ok(posts <= 1, `seed ${seed} step ${step}: concurrent dual-window submit admitted ${posts} POSTs`);
          if (posts === 1) {
            activeHandle = { provider: 'feishu', joinId: winnerId, raw: JSON.stringify(['feishu', winnerId]) };
            activeIsDurable = !fault.failWrite;
            autoRepairAttemptsOnCurrent = 0;
            assert.equal(resA.blocked !== resB.blocked, true);
          }
        } else {
          // Concurrent repair on Window A racing cancel/settle on Window B: settle must win and never resurrect!
          const target = activeHandle;
          const repairP = storeA.repair({ provider: target.provider, joinId: target.joinId }, true, () => !retired).catch(() => 'threw');
          const settleP = storeB.settle({ provider: target.provider, joinId: target.joinId });
          await Promise.all([repairP, settleP]);
          settled.add(target.raw);
          activeHandle = null;
          activeIsDurable = false;
          autoRepairAttemptsOnCurrent = 0;
          assert.equal(await rawRead(), '', `seed ${seed} step ${step}: concurrent repair vs settle must never leave settled handle on disk`);
        }
      } else if (op === 1) {
        // Submit a new join. Must NEVER admit a second POST while an activeHandle exists!
        let posted = false;
        const candidateId = 'j-' + seed + '-' + (++nextJoinSeq);
        const res = await store.submit(async () => {
          posted = true;
          return { provider: 'feishu', joinId: candidateId, state: 'waiting', recordingId: '', reason: '', message: '', giveUpAt: '2099-01-01T00:00:00Z', retryable: false, action: 'none' };
        });
        if (retired) {
          assert.equal(posted, false, `seed ${seed} step ${step}: retired pairing must never admit submit POST`);
          assert.equal(res.blocked, true);
        } else if (activeHandle !== null) {
          assert.equal(posted, false, `seed ${seed} step ${step}: must never admit duplicate POST while wait is active`);
          assert.equal(res.blocked, true);
        } else if (!fault.failRead) {
          assert.equal(posted, true, `seed ${seed} step ${step}: clean empty slot must admit submit POST`);
          assert.equal(res.blocked, false);
          activeHandle = { provider: 'feishu', joinId: candidateId, raw: JSON.stringify(['feishu', candidateId]) };
          activeIsDurable = !fault.failWrite;
          autoRepairAttemptsOnCurrent = 0;
          assert.equal(res.storageFailed, fault.failWrite);
        } else {
          assert.equal(posted, false);
          assert.equal(res.blocked, true);
          assert.equal(res.storageFailed, true);
        }
      } else if (op === 2) {
        // Capture a revision snapshot to test delayed calendar reconciliation remember() later.
        staleRevs.push({ rev: store.receiptRevision(), handle: activeHandle ? { provider: activeHandle.provider, joinId: activeHandle.joinId } : { provider: 'feishu', joinId: 'j-cal-' + (++nextJoinSeq) } });
      } else if (op === 3 && staleRevs.length > 0) {
        // Delayed calendar reconciliation remember() with captured revision.
        const sample = staleRevs.splice(Math.floor(rng() * staleRevs.length), 1)[0];
        const sampleRaw = JSON.stringify([sample.handle.provider, sample.handle.joinId]);
        const isCurrentRev = sample.rev === store.receiptRevision();
        let failed = false;
        try {
          await store.remember(sample.handle, sample.rev);
        } catch (_) {
          failed = true;
        }
        if (settled.has(sampleRaw) || retired || !isCurrentRev) {
          assert.equal(failed, true, `seed ${seed} step ${step}: stale/settled/retired remember must fail`);
          assert.notEqual(await rawRead(), settled.has(sampleRaw) ? sampleRaw : '__never__',
            `seed ${seed} step ${step}: settled handle must never be resurrected in SQLite`);
        } else if (activeHandle === null) {
          // Empty slot + matching revision -> remember either persisted or staged unsaved on read/write fault.
          activeHandle = { provider: sample.handle.provider, joinId: sample.handle.joinId, raw: sampleRaw };
          activeIsDurable = !failed;
          autoRepairAttemptsOnCurrent = 0;
          if (failed) {
            assert.equal(store.needsRepair(sample.handle), true,
              `seed ${seed} step ${step}: failed remember() must stage unsaved wait for repair`);
          }
        }
      } else if (op === 4 && activeHandle !== null) {
        // Automatic or explicit repair attempt.
        const explicit = rng() < 0.4;
        const writesBefore = fault.writes;
        let outcome = 'threw';
        try {
          outcome = await store.repair({ provider: activeHandle.provider, joinId: activeHandle.joinId }, explicit, () => !retired);
        } catch (_) {
          outcome = 'threw';
        }
        const didWrite = fault.writes > writesBefore;
        if (retired) {
          assert.equal(didWrite, false, `seed ${seed} step ${step}: retired repair must not write`);
          assert.equal(outcome, 'replaced');
        } else if (activeIsDurable) {
          assert.equal(didWrite, false, `seed ${seed} step ${step}: durable wait must not rewrite`);
          if (!fault.failRead) assert.equal(outcome, 'saved');
        } else {
          if (!explicit && autoRepairAttemptsOnCurrent >= 1) {
            assert.equal(didWrite, false, `seed ${seed} step ${step}: automatic repair must be bounded to 1 write`);
            assert.equal(outcome, 'pending');
          } else if (!fault.failRead) {
            assert.equal(didWrite, true);
            autoRepairAttemptsOnCurrent++;
            if (!fault.failWrite) {
              assert.equal(outcome, 'saved');
              activeIsDurable = true;
            } else {
              assert.equal(outcome, 'threw');
            }
          } else {
            // Transient read error must not consume the automatic write retry budget.
            assert.equal(didWrite, false);
            assert.equal(outcome, 'threw');
          }
        }
      } else if (op === 5 && activeHandle !== null && !retired) {
        // Settle/cancel the active wait.
        const target = activeHandle;
        await store.settle({ provider: target.provider, joinId: target.joinId });
        settled.add(target.raw);
        activeHandle = null;
        activeIsDurable = false;
        autoRepairAttemptsOnCurrent = 0;
        assert.equal(await rawRead(), '', `seed ${seed} step ${step}: settle must clear SQLite slot`);
      } else if (op === 6 && !retired && step > 24 && rng() < 0.35) {
        // Retire pairing late in the run and keep firing operations to verify zero post-retirement mutations.
        retired = true;
        modelA.connectionHost().retirePairing(id);
      } else if (op === 7 && !fault.failRead && !retired) {
        // Read consistency check + redundant settle on already-settled handle must be a strict no-op.
        const observed = await store.read();
        if (activeHandle === null) {
          assert.equal(observed, null, `seed ${seed} step ${step}: empty reference slot must read null`);
        } else {
          assert.deepEqual(observed, { provider: activeHandle.provider, joinId: activeHandle.joinId });
        }
        if (settled.size > 0) {
          const oldRaw = settled.values().next().value;
          const [oldProvider, oldJoinId] = JSON.parse(oldRaw);
          const revBefore = store.receiptRevision();
          await store.settle({ provider: oldProvider, joinId: oldJoinId });
          assert.equal(store.receiptRevision(), revBefore,
            `seed ${seed} step ${step}: redundant settle of already-settled handle must not bump revision`);
        }
      }

      // Global invariants after every single step:
      const disk = await rawRead();
      assert.equal(settled.has(disk), false, `seed ${seed} step ${step}: settled handle found on disk: ${disk}`);
      assert.equal(fault.postRetirementWrites, 0, `seed ${seed} step ${step}: zero writes allowed after pairing retirement`);
      if (activeHandle && activeIsDurable && !retired) {
        assert.equal(disk, activeHandle.raw, `seed ${seed} step ${step}: durable wait must match SQLite`);
      }
    }

    // Quiescence repair & settle check on non-retired runs: clear faults, repair any unsaved wait, then settle cleanly.
    fault.failRead = false;
    fault.failWrite = false;
    if (!retired && activeHandle !== null) {
      const finalRes = await storeA.repair({ provider: activeHandle.provider, joinId: activeHandle.joinId }, true, () => true);
      assert.equal(finalRes, 'saved');
      assert.equal(await rawRead(), activeHandle.raw);
      await storeB.settle({ provider: activeHandle.provider, joinId: activeHandle.joinId });
      assert.equal(await rawRead(), '');
      assert.equal(await storeA.read(), null);
      assert.equal(storeA.needsRepair({ provider: activeHandle.provider, joinId: activeHandle.joinId }), false);
    }
  }
});

test('R35 R2-P1-1 redundant settle(waitA) while waitB is checkpointing does not bump revision or abort waitB', async t => {
  const { h, event, pane } = await calendarFixture(t, 'r2-redundant-settle');
  const winA = await pane(ClientModel, { pair: true });
  // Window A starts waitA (durable on disk).
  h.onPost = () => waiting;
  const joinedA = await winA.page.joinByInput(winA.model, '999000111');
  assert.equal(joinedA?.joinId, 'wait-a');
  assert.equal(await winA.read(), handle);

  // Window B recovers waitA and cancels it cleanly (disk = '').
  const winB = await pane(ClientModel);
  assert.equal(winB.page.activeJoin?.joinId, 'wait-a');
  assert.equal(await winB.page.cancelActiveJoin(winB.model), true);
  await nextTurn();
  assert.equal(await winB.read(), '');

  // Window B starts calendar reconciliation for waitB; pause waitB's SQLite checkpoint write in flight.
  const waitB = { ...waiting, join_id: 'wait-b' };
  const handleB = JSON.stringify(['feishu', 'wait-b']);
  const writePaused = Promise.withResolvers();
  const writeResume = Promise.withResolvers();
  const origUpdB = winB.local.updateRecords.bind(winB.local);
  let pausedOnce = false;
  winB.local.updateRecords = async (key, epoch, values, ...rest) => {
    if (!pausedOnce && key.includes('meetings.waiting.v2:') && values?.get(key) === handleB) {
      pausedOnce = true;
      writePaused.resolve();
      await writeResume.promise;
    }
    return origUpdB(key, epoch, values, ...rest);
  };
  h.onPost = () => {
    h.events = [{ ...event, join_state: 'waiting' }];
    h.bookings = [{
      id: 'booking-B', provider: 'feishu', source: 'owner', repeat: 'once', created_at: '2099-01-02T00:00:00Z',
      next: { event_id: event.event_id, start: event.start, end: event.end, join_id: 'wait-b', join_state: 'waiting' }
    }];
    return {};
  };
  const origReq = winB.model.repository.transport.request.bind(winB.model.repository.transport);
  winB.model.repository.transport.request = async (path, method) => {
    if (method === 'GET' && path === '/api/v1/meetings/joins/wait-b') return JSON.stringify(waitB);
    return origReq(path, method);
  };
  await winB.page.joinOccurrence(winB.model, 'feishu', event.event_id);
  await writePaused.promise;

  // While waitB's SQLite checkpoint is in flight, Window A polls old waitA -> cancelled -> redundant settle(waitA).
  const storeB = MeetingWaitStore.capture(winB.model);
  const revBefore = storeB.receiptRevision();
  h.onPoll = () => ({ ...waiting, state: 'cancelled' });
  const polledA = await winA.page.pollActiveJoin(winA.model);
  assert.equal(polledA?.state, 'cancelled');
  assert.equal(storeB.receiptRevision(), revBefore, 'redundant settle(waitA) must not bump shared revision');

  // Resume waitB's SQLite commit: waitB must commit cleanly and stay displayed on Window B.
  writeResume.resolve();
  await nextTurn();
  await nextTurn();
  assert.equal(storeB.receiptRevision(), revBefore, 'queued redundant settle(waitA) must remain a strict no-op on revision');
  assert.equal(await winB.read(), handleB, 'waitB SQLite checkpoint must commit and remain intact');
  assert.equal(winB.page.activeJoin?.joinId, 'wait-b');
  assert.equal(winB.page.activeJoin?.state, 'waiting');
});

test('R35 R2-P1-2 peer cancellation during Window A final restore read prevents resurrection and unblocks joins', async t => {
  const { h, page: winBPage, model: winBModel, pane, read } = await fixture(t, 'r2-restore-cancel-race', 0);
  assert.equal(await read(), handle);
  assert.equal(winBPage.activeJoin?.joinId, 'wait-a');

  // Mount Window A without initial refresh so we can pause Window A's SECOND (final) SQLite read during restoreWaitingJoin.
  const winA = await pane(ClientModel);
  winA.page.reset();
  const origGetA = winA.local.get.bind(winA.local);
  let waitReadsA = 0;
  const finalReadEntered = Promise.withResolvers();
  const finalReadResume = Promise.withResolvers();
  winA.local.get = async key => {
    const value = await origGetA(key);
    if (key === h.key) {
      waitReadsA++;
      if (waitReadsA === 2) {
        // SQLite already returned wait-a for the final read; pause right before returning to MeetingWaitStore.
        finalReadEntered.resolve();
        await finalReadResume.promise;
      }
    }
    return value;
  };

  // Start Window A restoration; wait until its final read has already fetched wait-a from SQLite.
  const restoreA = winA.page.refresh(winA.model);
  await finalReadEntered.promise;

  // Window B cancels wait-a and clears SQLite while Window A's final restore read is completing.
  assert.equal(await winBPage.cancelActiveJoin(winBModel), true);
  finalReadResume.resolve();
  await restoreA;
  await nextTurn();

  assert.equal(await read(), '', 'SQLite slot must remain cleared after Window B cancel');
  assert.equal(winA.page.activeJoin, null, 'Window A must not resurrect cancelled wait-a from stale final read');
  assert.equal(winA.page.waitRecovery, 'idle', 'empty cleared slot must leave waitRecovery idle');
  assert.equal(winA.page.canStartJoin(), true, 'Window A must allow new submissions after peer cancellation');
});

test('R35 R3-P1-1 queued settle(A) behind remember(A) bumps revision even on transient lease.read failure', async t => {
  const { pane } = await calendarFixture(t, 'r3-queued-settle-read-fail');
  const win = await pane(ClientModel, { pair: true });
  const store = MeetingWaitStore.capture(win.model);
  const oldRev = store.receiptRevision();

  // Pause remember(wait-a) mid-write so durable/unsaved is NOT populated yet when settle(wait-a) is queued.
  const writePaused = Promise.withResolvers();
  const writeResume = Promise.withResolvers();
  const origUpd = win.local.updateRecords.bind(win.local);
  let pauseOnce = true;
  win.local.updateRecords = async (key, ...args) => {
    if (pauseOnce && key.includes('meetings.waiting.v2:')) {
      pauseOnce = false;
      writePaused.resolve();
      await writeResume.promise;
    }
    return origUpd(key, ...args);
  };
  const rememberP = store.remember({ provider: 'feishu', joinId: 'wait-a' }, oldRev);
  await writePaused.promise;

  // Inject transient lease.read() failure BEFORE settle(wait-a)'s queued ordered() turn runs.
  const origGet = win.local.get.bind(win.local);
  let failRead = true;
  win.local.get = async key => {
    if (failRead && key.includes('meetings.waiting.v2:')) throw new Error('storage_unavailable');
    return origGet(key);
  };
  const settleP = store.settle({ provider: 'feishu', joinId: 'wait-a' });
  writeResume.resolve();
  await Promise.all([rememberP, settleP]);
  failRead = false;

  assert.equal(await win.read(), '', 'queued settle must clear wait-a from SQLite');
  assert.ok(store.receiptRevision() > oldRev, 'queued settle clearing cache/disk must bump receiptRevision even if lease.read throws');
  await assert.rejects(
    store.remember({ provider: 'feishu', joinId: 'wait-a' }, oldRev),
    { message: 'request_updated' },
    'stale remember(wait-a, oldRev) must be rejected and cannot resurrect wait-a'
  );
  assert.equal(await win.read(), '');
});

test('R35 R3-P1-2 peer cancellation during unsaved-wait repair transitions waitRecovery to idle and unblocks joins', async t => {
  const open = localStoreDatabase(t);
  const id = 'r3-repair-cancel-clean';
  const h2 = { posts: 0, polls: 0, deletes: 0, failures: 1, key: '' };
  const transport = {
    close() {},
    async request(path, method) {
      if (path.startsWith('/api/v1/meetings/upcoming?')) {
        return JSON.stringify({ providers: [{ provider: 'feishu', calendar: 'ready' }], events: [], until: '2099-02-01T00:00:00Z' });
      }
      if (path === '/api/v1/meetings/bookings') return '{"bookings":[]}';
      if (method === 'POST' && path === post) { h2.posts++; return JSON.stringify(waiting); }
      if (method === 'GET' && path === status) { h2.polls++; return JSON.stringify(waiting); }
      if (method === 'DELETE' && path === status) { h2.deletes++; return JSON.stringify({ ...waiting, state: 'cancelled' }); }
      throw Error('unexpected request: ' + method + ' ' + path);
    }
  };
  const makePane = async (pair = false, doRefresh = true) => {
    const local = await open(id + '.db');
    const origUpd = local.updateRecords.bind(local);
    local.updateRecords = async (key, ...args) => {
      if (key.includes('meetings.waiting.v2:')) {
        h2.key = key;
        if (h2.failures > 0) { h2.failures--; throw new Error('storage_unavailable'); }
      }
      return origUpd(key, ...args);
    };
    const model = new ClientModel(local);
    t.after(() => stopClientTimers(model));
    model.profile.id = model.profile.hubId = id;
    model.profile.manager = 'work';
    const host = model.connectionHost();
    if (pair) host.retirePairing(id);
    model.vault = {};
    host.pruneShareTargets(true, model.profile);
    model.vault.pendingSession.generation = 'paired';
    host.setSessionToken('fixture-only');
    model.connected = true;
    model.generation = 1;
    model.features = ['meetings_join'];
    model.repository = new HubRepository({ hubId: id, managerId: 'work' }, local, () => {}, 'work', transport);
    const page = new MeetingsBookingModel();
    if (doRefresh) await page.refresh(model);
    return { model, page, local };
  };

  // Window B submits wait-a whose initial SQLite write fails -> wait-a is unsaved.
  const winB = await makePane(true, true);
  assert.equal((await winB.page.joinByInput(winB.model, '999000111'))?.state, 'waiting');
  assert.equal(winB.page.waitStorageFailed, true);
  assert.equal(await winB.local.get(h2.key), '');

  // Window A starts restoreWaitingJoin; pause Window A on its 3rd SQLite read (inside store.repair!).
  const winA2 = await makePane(false, false);
  const origGet2 = winA2.local.get.bind(winA2.local);
  let reads2 = 0;
  const repairReadPaused = Promise.withResolvers();
  const repairReadResume = Promise.withResolvers();
  winA2.local.get = async key => {
    if (key === h2.key) {
      reads2++;
      if (reads2 === 3) {
        repairReadPaused.resolve();
        await repairReadResume.promise;
      }
    }
    return origGet2(key);
  };
  const restoreP = winA2.page.refresh(winA2.model);
  await repairReadPaused.promise;
  assert.equal(winA2.page.waitRecovery, 'checking');

  // Window B cancels wait-a while Window A is paused inside repairWaitingJoin's read!
  assert.equal(await winB.page.cancelActiveJoin(winB.model), true);
  repairReadResume.resolve();
  await restoreP;
  await nextTurn();

  assert.equal(winA2.page.activeJoin, null, 'cancelled unsaved wait must not be published on Window A');
  assert.equal(winA2.page.waitRecovery, 'idle', 'waitRecovery must transition to idle, never strand in checking');
  assert.equal(winA2.page.waitStorageFailed, false, 'stale storage error flag must clear once wait is settled');
  assert.equal(winA2.page.canStartJoin(), true, 'Window A must immediately allow new submissions');
  assert.equal(await winB.local.get(h2.key), '');
});

test('R35 ma-review P2 healthy wait poll in Window A refuses stale waiting after peer cancel or replacement', async t => {
  // Case 1: Two windows recover the same healthy wait; Window B cancels while Window A's poll GET is in flight.
  const { h, page: winBPage, model: winBModel, pane, read } = await fixture(t, 'ma-healthy-poll-cancel', 0);
  assert.equal(winBPage.waitStorageFailed, false);
  assert.equal(await read(), handle);
  const winA = await pane(ClientModel);
  assert.equal(winA.page.activeJoin?.joinId, 'wait-a');
  assert.equal(winA.page.waitStorageFailed, false);

  const pollStarted = Promise.withResolvers();
  const pollRelease = Promise.withResolvers();
  h.reply = () => { pollStarted.resolve(); return pollRelease.promise; };
  const pollA = winA.page.pollActiveJoin(winA.model);
  await waitForRequest(pollStarted.promise, pollA);

  // Window B cancels wait-a while Window A's healthy poll GET is in flight.
  assert.equal(await winBPage.cancelActiveJoin(winBModel), true);
  await nextTurn();
  assert.equal(await read(), '');

  // Window A receives a delayed 'waiting' response; must NOT keep the cancelled card or block new joins.
  pollRelease.resolve(waiting);
  await pollA;
  assert.equal(winA.page.activeJoin, null, 'Window A must clear cancelled wait instead of republishing stale waiting');
  assert.equal(winA.page.waitRecovery, 'idle');
  assert.equal(winA.page.waitStorageFailed, false);
  assert.equal(winA.page.canStartJoin(), true, 'Window A must allow new joins after peer cancellation');

  // Case 2: Two windows recover the same healthy wait; Window B cancels AND starts replacement wait-b during Window A's GET.
  const { h: h2, pane: pane2 } = await calendarFixture(t, 'ma-healthy-poll-replace');
  const winB2 = await pane2(ClientModel, { pair: true });
  h2.onPost = () => waiting;
  assert.equal((await winB2.page.joinByInput(winB2.model, '999000111'))?.joinId, 'wait-a');
  assert.equal(winB2.page.waitStorageFailed, false);
  const winA2 = await pane2(ClientModel);
  assert.equal(winA2.page.activeJoin?.joinId, 'wait-a');
  assert.equal(winA2.page.waitStorageFailed, false);

  const waitB = { ...waiting, join_id: 'wait-b' };
  const handleB = JSON.stringify(['feishu', 'wait-b']);
  const origReqA2 = winA2.model.repository.transport.request.bind(winA2.model.repository.transport);
  winA2.model.repository.transport.request = async (path, method) => {
    if (method === 'GET' && path === '/api/v1/meetings/joins/wait-b') return JSON.stringify(waitB);
    return origReqA2(path, method);
  };
  const pollStarted2 = Promise.withResolvers();
  const pollRelease2 = Promise.withResolvers();
  h2.onPoll = () => { pollStarted2.resolve(); return pollRelease2.promise; };
  const pollA2 = winA2.page.pollActiveJoin(winA2.model);
  await waitForRequest(pollStarted2.promise, pollA2);

  // Window B cancels wait-a and starts replacement wait-b while Window A's GET for wait-a is in flight.
  assert.equal(await winB2.page.cancelActiveJoin(winB2.model), true);
  await nextTurn();
  h2.onPost = () => waitB;
  assert.equal((await winB2.page.joinByInput(winB2.model, '999000222'))?.joinId, 'wait-b');
  assert.equal(await winB2.read(), handleB);

  // Window A receives a delayed 'waiting' response for wait-a; must refuse stale wait-a and adopt wait-b.
  pollRelease2.resolve(waiting);
  await pollA2;
  assert.equal(winA2.page.activeJoin?.joinId, 'wait-b', 'Window A must adopt peer replacement wait-b instead of stale wait-a');
  assert.equal(winA2.page.activeJoin?.state, 'waiting');
  assert.equal(winA2.page.waitRecovery, 'idle');
  assert.equal(winA2.page.canStartJoin(), false, 'active replacement wait-b keeps duplicate submissions blocked');
  assert.equal(await winB2.read(), handleB);
});
