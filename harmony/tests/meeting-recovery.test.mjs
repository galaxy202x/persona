import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { setImmediate as nextTurn } from 'node:timers/promises';
import { resolveArkTSImport } from './support/arkts-import.mjs';

import { localStoreDatabase } from './support/local-store-sqlite.mjs';
import { stopClientTimers, testFixture, waitForRequest } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../platform/HubTransport') return { url: 'meetings-host:http', shortCircuit: true };
    if (specifier.startsWith('.') && /\.e?ts$/.test(context.parentURL)) return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'meetings-host:http') {
      return { format: 'module', shortCircuit: true, source:
        'export class HttpFailure extends Error { constructor(status, code) { super(code); this.status = status; this.code = code; } }' };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
  }
});

const { MeetingsBookingModel } = await import('../entry/src/main/ets/models/MeetingsBookingModel.ets');
const { MeetingsAutoJoinRulesModel } = await import('../entry/src/main/ets/models/MeetingsAutoJoinRulesModel.ets');
const { MeetingsSessionCoordinator } = await import('../entry/src/main/ets/models/MeetingsSessionCoordinator.ets');
const { Wire, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HttpFailure } = await import('meetings-host:http');

const joinId = 'waiting-A';
const detail = '/api/v1/meetings/joins/' + joinId;
const join = '/api/v1/meetings/join';
const waiting = { provider: 'feishu', join_id: joinId, state: 'waiting',
  give_up_at: '2099-01-01T00:00:00Z', message: 'volatile meeting detail' };
const joined = { provider: 'feishu', join_id: joinId, state: 'joined', recording_id: 'remote-recording' };
const cancelled = { provider: 'feishu', join_id: joinId, state: 'cancelled' };

// A typed join is neither a calendar occurrence nor a booking. Only /joins/{id}
// can resolve or cancel it. The storage and transport are shared by successive pages.
function host() {
  const state = { generation: 1, pairing: 0, saved: new Map(), calls: [], current: waiting };
  const repo = {
    async call(path, method = 'GET', body, operation, admit) {
      if (admit && !admit()) throw new HttpFailure(0, 'request_updated');
      state.calls.push([method, path]);
      if (method === 'GET' && path.startsWith('/api/v1/meetings/upcoming?')) {
        return { providers: [{ provider: 'feishu', calendar: 'ready' }], events: state.events || [], until: '2099-02-01T00:00:00Z' };
      }
      if (method === 'GET' && path === '/api/v1/meetings/bookings') return { bookings: state.bookings || [] };
      if (method === 'GET' && path === '/api/v1/meetings/rules') return { sets: [] };
      if (method === 'POST' && path === join) return state.onJoin ? state.onJoin() : state.current;
      if (method === 'GET' && path === detail) return state.onStatus ? state.onStatus() : state.current;
      if (method === 'DELETE' && path === detail) {
        state.current = state.current.state === 'joined' ? state.current : cancelled;
        return state.current;
      }
      throw new Error('unexpected operation: ' + method + ' ' + path);
    }
  };
  const model = {
    profile: { id: 'primary', hubId: 'one', manager: 'assistant' },
    demo: false, connected: true, features: ['meetings_join'],
    repo: () => repo,
    connectionGeneration: () => state.generation,
    pairingRevision: () => state.pairing,
    scope: () => JSON.stringify([model.profile.id, model.profile.manager]),
    owns: (generation, scope) => generation === state.generation && scope === model.scope(),
    captureView(key) {
      const storageKey = model.scope() + ':' + key, epoch = state.pairing;
      const valid = () => epoch === state.pairing;
      const read = async () => {
        if (!valid()) throw new Error('request_updated');
        return state.saved.get(storageKey) || '';
      };
      const write = async value => {
        if (!valid()) throw new Error('request_updated');
        state.saved.set(storageKey, value);
      };
      return { storageOwner: state.saved, storageKey, epoch, valid, read, write,
        async compareAndWrite(expected, value) {
          if ((await read()) !== expected) throw new Error('request_updated');
          await write(value);
        },
        async clearIfUnchanged(expected) {
          if (valid() && state.saved.get(storageKey) === expected) state.saved.delete(storageKey);
        } };
    }
  };
  const calls = (method, path) => state.calls.filter(([m, p]) => m === method && p === path).length;
  function mount() {
    const timers = new Set();
    const bookings = new MeetingsBookingModel();
    const session = new MeetingsSessionCoordinator(bookings, new MeetingsAutoJoinRulesModel(), {
      setTimeout(fn) { timers.add(fn); return fn; }, clearTimeout(fn) { timers.delete(fn); }
    });
    const context = () => ({ pageAvailable: true, visible: true, isRecordingsRoot: true,
      scopeKey: model.connected ? state.generation + '|' + model.scope() : '' });
    const sync = () => session.syncLifecycle(model, context(), () => {}, () => {}, context);
    const teardown = () => session.teardown(() => {});
    sync();
    return { bookings, session, timers, sync, teardown };
  }
  async function enter() {
    const page = mount();
    await nextTurn();
    const answer = await page.bookings.joinByInput(model, '999000111', 'sample-only');
    assert.equal(answer?.state, 'waiting');
    assert.equal(page.bookings.canStartJoin(), false);
    await nextTurn();
    return page;
  }
  return { state, model, mount, enter, calls };
}

test('B42 a reconstructed meeting page checks the original waiting ID and cancels that join once', async () => {
  const h = host();
  const page = await h.enter();
  page.teardown();
  assert.equal(h.calls('DELETE', detail), 0);
  assert.equal(page.timers.size, 0);
  const reopened = h.mount();
  await nextTurn();
  assert.equal(h.calls('GET', detail), 1, 'a typed join cannot be recovered from upcoming or bookings');
  assert.equal(reopened.bookings.activeJoin?.joinId, joinId);
  assert.equal(reopened.bookings.canStartJoin(), false);
  assert.equal(reopened.timers.size, 1);
  assert.equal(await reopened.bookings.cancelActiveJoin(h.model), true);
  assert.equal(h.calls('DELETE', detail), 1);
  reopened.teardown();
  const afterCancel = h.mount();
  await nextTurn();
  assert.equal(h.calls('GET', detail), 1, 'do not rehydrate a settled join');
  assert.equal(h.calls('POST', join), 1);
  assert.equal(afterCancel.bookings.canStartJoin(), true);
  afterCancel.teardown();
});

test('B42 reconnect keeps the form blocked during status recovery and respects a late joined result', async () => {
  const h = host();
  const page = await h.enter();
  h.model.connected = false;
  page.sync();
  h.state.generation++;
  h.model.connected = true;
  const status = Promise.withResolvers();
  h.state.onStatus = () => status.promise;
  page.sync();
  const blocked = !page.bookings.canStartJoin();
  const duplicate = page.bookings.joinByInput(h.model, '999000111');
  await nextTurn();
  status.resolve(joined);
  await duplicate;
  await nextTurn();
  assert.equal(h.calls('POST', join), 1, 'reconnect must never replay a join, even with an immediate tap');
  assert.equal(blocked, true);
  assert.equal(page.bookings.activeJoin?.recordingId, joined.recording_id);
  assert.equal(await page.bookings.cancelActiveJoin(h.model), false);
  assert.equal(h.calls('DELETE', detail), 0);
  page.teardown();
});

test('B42 a saved meeting handle is scoped and contains no invitation, passcode or message', async () => {
  const h = host();
  const page = await h.enter();
  page.teardown();
  const stored = JSON.stringify([...h.state.saved]);
  assert.match(stored, /waiting-A/, 'the status handle must survive destruction of the page model');
  assert.doesNotMatch(stored, /999000111|sample-only|volatile meeting detail/);
  h.model.profile.manager = 'other';
  h.state.generation++;
  const other = h.mount();
  await nextTurn();
  assert.equal(h.calls('GET', detail), 0);
  assert.equal(other.bookings.activeJoin, null);
  assert.equal(other.bookings.canStartJoin(), true);
  other.teardown();
  h.model.profile.manager = 'assistant';
  h.state.generation++;
  const returned = h.mount();
  await nextTurn();
  assert.equal(returned.bookings.activeJoin?.joinId, joinId);
  returned.teardown();
});

test('B42 a temporary status failure retains the handle until authoritative not_found', async () => {
  const h = host();
  (await h.enter()).teardown();
  h.state.onStatus = () => { throw new HttpFailure(503, 'unavailable'); };
  const page = h.mount();
  await nextTurn();
  assert.equal(page.bookings.canStartJoin(), false, 'a failed read is not evidence of cancellation');
  page.teardown();
  h.state.onStatus = () => { throw new HttpFailure(404, 'not_found'); };
  const gone = h.mount();
  await nextTurn();
  assert.equal(h.calls('GET', detail), 2);
  assert.equal(gone.bookings.canStartJoin(), true);
  gone.teardown();
  const again = h.mount();
  await nextTurn();
  assert.equal(h.calls('GET', detail), 2, 'an authoritative absence removes the handle');
  assert.equal(h.calls('POST', join), 1);
  again.teardown();
});

test('B42 switching accounts during restoration cannot publish or forget the prior wait', async () => {
  const h = host();
  (await h.enter()).teardown();
  const pending = Promise.withResolvers();
  h.state.onStatus = () => pending.promise;
  const page = h.mount();
  await nextTurn();
  assert.equal(h.calls('GET', detail), 1);
  h.model.profile.id = 'other';
  h.state.generation++;
  page.sync();
  pending.resolve(joined);
  await nextTurn();
  assert.equal(page.bookings.activeJoin, null);
  assert.equal(page.bookings.canStartJoin(), true);
  h.model.profile.id = 'primary';
  h.state.generation++;
  h.state.onStatus = () => waiting;
  page.sync();
  await nextTurn();
  assert.equal(page.bookings.activeJoin?.joinId, joinId);
  assert.equal(h.calls('POST', join), 1);
  page.teardown();
});

function source(path) {
  return readFileSync(new URL('../entry/src/main/ets/' + path + '.ets', import.meta.url), 'utf8');
}

function member(text, name) {
  const method = text.match(new RegExp('^  (?:private )?(?:async )?' + name + '\\([^]*?^  }', 'm'));
  assert.ok(method, 'missing production member ' + name);
  return method[0];
}

// Run the shipped tap closure and its actual page method. ArkUI and native storage
// are not needed to observe the resource route or the locally selected recording.
function recordingPage(model, bookings) {
  const page = source('components/KnowledgeWorkspacePage');
  const local = source('models/KnowledgeRecording');
  const prefix = page.slice(0, page.indexOf(".id('meetings.join.open_recording')"));
  const closure = prefix.slice(prefix.lastIndexOf('.onClick(') + '.onClick('.length).trim().slice(0, -1);
  const targets = [...closure.matchAll(/this\.(\w+)\(/g)].map(hit => hit[1]).filter(name => name !== 'onOpenResource');
  const methods = [...new Set(['openRecording', ...targets])].map(name => member(page, name)).join('\n');
  const viewSource = stripTypeScriptTypes('class Page {\n' + methods + '\n tap(join) { return (' + closure + ')(); }\n}');
  const Page = new Function('Haptics', 'ResourceRow', 'Wire', 'tr', 'return ' + viewSource)({ tap() {} }, ResourceRow, Wire, key => key);
  const localSource = stripTypeScriptTypes('class Recording {\n' + member(local, 'canSelectEntry') + '\n' + member(local, 'selectEntry') + '\n}');
  const Recording = new Function('return ' + localSource)();
  const entries = ['local-A', 'local-B'].map(id => ({ id, title: id, captureState: 'stopped', transcriptionState: 'idle', uploadState: 'idle' }));
  const recording = Object.assign(new Recording(), { entries, entry: entries[0], activeEntryTasks: new Set(), clearAudio() {}, room: { detach() {} } });
  const routes = [];
  const view = Object.assign(new Page(), {
    model, recording, meetingsBooking: bookings, recordingOpen: false, meetingKind: 'meeting', meetingTitle: 'Test meeting',
    visible: true, pageAvailable: true, initialKind: 'recordings',
    roomRole: () => 'off', options: () => ({}), loadRecordings: async () => true, activeJoinDisplayLabel: () => 'Test meeting',
    onOpenResource: row => routes.push([row.kind, row.path, row.id, row.group, row.manager])
  });
  return { view, recording, routes };
}

test('B42 the joined card opens its Hub recording, never an unrelated local capture', async () => {
  const h = host();
  h.state.current = joined;
  const { bookings, teardown } = h.mount();
  await nextTurn();
  const result = await bookings.joinByInput(h.model, '999000111');
  assert.equal(result.recordingId, 'remote-recording');
  const { view, recording, routes } = recordingPage(h.model, bookings);
  await view.openRecording('local-B');
  assert.equal(recording.entry.id, 'local-B');
  view.recordingOpen = false;
  await view.tap(result);
  await nextTurn();
  assert.deepEqual({ routes, localSheet: view.recordingOpen, selected: recording.entry.id }, {
    routes: [['knowledge', 'recordings', 'remote-recording', 'primary', 'assistant']],
    localSheet: false, selected: 'local-B'
  });
  teardown();
});

test('B42 page replacement during submit keeps the eventual receipt without replaying the POST', async () => {
  const h = host();
  const request = Promise.withResolvers();
  const sent = Promise.withResolvers();
  h.state.onJoin = () => { sent.resolve(); return request.promise; };
  const page = h.mount();
  await nextTurn();
  const send = page.bookings.joinByInput(h.model, '999000111');
  await waitForRequest(sent.promise, send);
  page.teardown();
  const replacement = h.mount();
  await nextTurn();
  const blocked = !replacement.bookings.canStartJoin();
  request.resolve(waiting);
  await send;
  await nextTurn();
  assert.equal(replacement.bookings.activeJoin?.joinId, joinId);
  assert.equal(blocked, true);
  assert.equal(page.bookings.activeJoin, null);
  assert.equal(h.calls('POST', join), 1);
  assert.equal(h.calls('GET', detail), 1);
  replacement.teardown();
});

test('B42 two windows of one owner cannot submit the same join before the first reply returns', async () => {
  const h = host();
  const first = h.mount(), second = h.mount();
  await nextTurn();
  const pending = Promise.withResolvers();
  h.state.onJoin = () => pending.promise;
  const a = first.bookings.joinByInput(h.model, '999000111');
  const b = second.bookings.joinByInput(h.model, '999000111');
  await nextTurn();
  pending.resolve(waiting);
  await Promise.all([a, b]);
  assert.equal(h.calls('POST', join), 1);
  assert.equal(second.bookings.canStartJoin(), false);
  await second.bookings.refresh(h.model);
  assert.equal(second.bookings.activeJoin?.joinId, joinId);
  first.teardown();
  second.teardown();
});

test('B42 restored status must match provider and ID before showing a cancel action', async () => {
  const h = host();
  (await h.enter()).teardown();
  h.state.onStatus = () => ({ ...waiting, provider: 'other' });
  const page = h.mount();
  await nextTurn();
  assert.equal(page.bookings.canStartJoin(), false);
  assert.equal(page.bookings.activeJoin, null);
  assert.equal(await page.bookings.cancelActiveJoin(h.model), false);
  assert.equal(h.calls('DELETE', detail), 0);
  h.state.onStatus = () => waiting;
  await page.bookings.refresh(h.model);
  assert.equal(page.bookings.activeJoin?.joinId, joinId);
  h.state.current = joined;
  assert.equal(await page.bookings.cancelActiveJoin(h.model), false);
  assert.equal(page.bookings.activeJoinCancelLate, true);
  assert.equal(page.bookings.activeJoin.recordingId, joined.recording_id);
  page.teardown();
  const reopened = h.mount();
  await nextTurn();
  assert.equal(h.calls('GET', detail), 2);
  assert.equal(h.calls('DELETE', detail), 1);
  reopened.teardown();
});

test('B42 the server deadline stops automatic checks without forging completion or repeating a join', async () => {
  const h = host();
  h.state.current = { ...waiting, give_up_at: '2020-01-01T00:00:00Z' };
  (await h.enter()).teardown();
  const page = h.mount();
  await nextTurn();
  assert.equal(h.calls('GET', detail), 1);
  assert.equal(page.bookings.activeJoin?.state, 'waiting');
  assert.equal(page.bookings.canStartJoin(), false);
  assert.equal(page.timers.size, 0);
  h.state.current = { ...waiting, state: 'failed', reason: 'timeout' };
  await page.bookings.pollActiveJoin(h.model);
  assert.equal(page.bookings.activeJoin.state, 'failed');
  assert.equal(page.bookings.canStartJoin(), true);
  assert.equal(h.calls('POST', join), 1);
  page.teardown();
});

test('B42 a retired pairing must not recover or cancel a former wait', async () => {
  const h = host();
  (await h.enter()).teardown();
  assert.ok(h.state.saved.size, 'a waiting handle must exist before retirement');
  h.state.pairing++;
  const page = h.mount();
  await nextTurn();
  assert.equal(page.bookings.activeJoin, null);
  assert.equal(await page.bookings.cancelActiveJoin(h.model), false);
  assert.equal(h.calls('GET', detail), 0);
  assert.equal(h.calls('DELETE', detail), 0);
  page.teardown();
});

test('B42 an old join card cannot open a recording after switching to a different manager', async () => {
  const h = host();
  h.state.current = joined;
  const { bookings, teardown } = h.mount();
  await nextTurn();
  const result = await bookings.joinByInput(h.model, '999000111');
  const { view, routes } = recordingPage(h.model, bookings);
  h.model.profile.manager = 'other';
  h.state.generation++;
  await view.tap(result);
  await nextTurn();
  assert.equal(view.recordingOpen, false);
  assert.deepEqual(routes, []);
  teardown();
});

test('B42 real ClientModel leases and the mutation journal recover one wait across SQLite handles', async t => {
  const open = localStoreDatabase(t);
  const client = testFixture(ClientModel, stopClientTimers);
  const h = host();
  const pane = async (manager = 'work') => {
    const local = await open('meeting-restore.db');
    const model = client(local);
    model.profile.id = 'phone';
    model.profile.hubId = 'hub-a';
    model.profile.manager = manager;
    model.connected = true;
    model.generation = 1;
    model.features = ['meetings_join'];
    model.repository = new HubRepository({ hubId: model.profile.id, managerId: manager }, local, () => {}, manager, {
      close() {},
      async request(path, method) {
        return JSON.stringify(await h.model.repo().call(path, method));
      }
    });
    const bookings = new MeetingsBookingModel();
    await bookings.refresh(model);
    return { model, bookings, local };
  };
  const first = await pane();
  assert.equal((await first.bookings.joinByInput(first.model, '999000111', 'sample-only'))?.state, 'waiting');
  first.bookings.reset();
  const other = await pane('other');
  assert.equal(other.bookings.activeJoin, null);
  const second = await pane();
  assert.equal(second.bookings.activeJoin?.joinId, joinId, 'replacement clients use the same scoped SQLite lease');
  const stored = await Promise.all((await second.local.keys()).map(key => second.local.get(key)));
  assert.doesNotMatch(JSON.stringify(stored), /999000111|sample-only|volatile meeting detail/);
  assert.equal(await second.bookings.cancelActiveJoin(second.model), true);
  const third = await pane();
  assert.equal(third.bookings.activeJoin, null);
  assert.equal(h.calls('POST', join), 1);
  assert.equal(h.calls('GET', detail), 1);
  assert.equal(h.calls('DELETE', detail), 1);
});

test('B42 a late status response cannot resurrect a wait cancelled in another window', async () => {
  const h = host();
  const first = await h.enter();
  const delayed = Promise.withResolvers();
  h.state.onStatus = () => delayed.promise;
  const other = h.mount();
  await nextTurn();
  assert.equal(h.calls('GET', detail), 1);
  assert.equal(await first.bookings.cancelActiveJoin(h.model), true);
  delayed.resolve(waiting);
  await nextTurn();
  assert.equal(other.bookings.activeJoin, null);
  assert.equal(other.bookings.canStartJoin(), true);
  assert.equal(h.calls('DELETE', detail), 1);
  first.teardown();
  other.teardown();
});

test('B42 a retired rendered card cannot cancel the current wait', async () => {
  const h = host();
  const page = await h.enter();
  const first = page.bookings.activeJoin;
  assert.equal(await page.bookings.cancelActiveJoin(h.model), true);
  await nextTurn();
  h.state.current = { ...waiting, join_id: 'waiting-B' };
  const next = await page.bookings.joinByInput(h.model, '999000222');
  assert.equal(next.joinId, 'waiting-B');
  await page.bookings.cancelActiveJoin(h.model, first);
  assert.equal(h.calls('DELETE', '/api/v1/meetings/joins/waiting-B'), 0);
  page.teardown();
});

for (const detailUnavailable of [false, true]) {
  test('B42 recovered calendar waits survive remount with ' +
    (detailUnavailable ? 'only a confirmed booking' : 'an authoritative status'), async () => {
    const h = host();
    const event = { provider: 'feishu', title: 'Planning', event_id: 'event-A',
      start: '2099-01-03T10:00:00Z', end: '2099-01-03T11:00:00Z' };
    h.state.events = [event];
    const page = h.mount();
    await nextTurn();
    h.state.onJoin = () => {
      h.state.events = [{ ...event, join_state: 'waiting' }];
      h.state.bookings = [{ id: 'booking-A', provider: event.provider, source: 'owner', repeat: 'once',
        created_at: '2099-01-02T00:00:00Z', next: { event_id: event.event_id, start: event.start,
          end: event.end, join_id: joinId, join_state: 'waiting' } }];
      return {}; // Unreadable POST acknowledgement. The following reads confirm the wait.
    };
    if (detailUnavailable) h.state.onStatus = () => { throw new HttpFailure(503, 'unavailable'); };
    await page.bookings.joinOccurrence(h.model, event.provider, event.event_id);
    await nextTurn();
    assert.equal(page.bookings.activeJoin?.joinId, joinId, 'the first window recovered the waiting join');
    page.teardown();
    h.state.events = [];
    h.state.bookings = [];
    h.state.onStatus = () => waiting;
    const restored = h.mount();
    await nextTurn();
    assert.equal(restored.bookings.activeJoin?.joinId, joinId, 'removing the calendar row cannot settle a recovered wait');
    assert.equal(h.calls('POST', join), 1);
    assert.equal(await restored.bookings.cancelActiveJoin(h.model), true);
    restored.teardown();
  });
}

test('B42 unavailable local storage blocks new submissions until Refresh can check the handle', async () => {
  const h = host();
  (await h.enter()).teardown();
  const capture = h.model.captureView;
  h.model.captureView = key => ({
    ...capture(key), async read() { throw new Error('storage_unavailable'); }
  });
  const page = h.mount();
  await nextTurn();
  assert.equal(page.bookings.canStartJoin(), false);
  h.model.captureView = capture;
  await page.bookings.refresh(h.model);
  assert.equal(page.bookings.activeJoin?.joinId, joinId);
  assert.equal(h.calls('POST', join), 1);
  page.teardown();
});
