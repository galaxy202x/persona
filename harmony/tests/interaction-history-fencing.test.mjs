import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ets') && (
      specifier === '../core/OutboundSenders' ||
      specifier === '../core/SupervisionFleet' ||
      specifier === '../core/DriverDescriptor'
    )) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { InteractionHistoryModel, ReanswerSession } = await import('../entry/src/main/ets/models/InteractionHistory.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function flushMicrotasks() {
  return new Promise((resolve) => setImmediate(resolve));
}

function makeSession(id = 's1', manager = 'work', machine = 'm1') {
  const row = new ResourceRow(id, `Session ${id}`, 'session');
  row.manager = manager;
  row.machine = machine;
  row.session = id;
  return row;
}

function historyRow(id, sessionId = 's1', manager = 'work') {
  return {
    interaction: { id, machine_id: 'm1', session_id: sessionId, manager, kind: 'permission', summary: 'Allow?' },
    status: 'resolved',
    resolution: { allow: true },
    resolved_at: '2026-12-20T10:00:00Z'
  };
}

function makeFixture(handler) {
  const state = {
    generation: 1,
    scope: 'hub:work',
    manager: 'work',
    selected: makeSession('s1', 'work'),
    connected: true,
    demo: false,
    calls: [],
    repository: undefined
  };
  const repository = {
    async call(path, method = 'GET', body = {}, contentType = '', admit) {
      state.calls.push({ path, method, body, hasAdmit: typeof admit === 'function', admit });
      return handler(path, state, admit);
    }
  };
  state.repository = repository;
  const client = {
    profile: { id: 'hub-1', manager: state.manager },
    get selected() { return state.selected; },
    get connected() { return state.connected; },
    get demo() { return state.demo; },
    connectionGeneration() { return state.generation; },
    scope() { return state.scope; },
    target(row = state.selected) { return JSON.stringify([this.scope(), row.kind, row.machine, row.id]); },
    owns(generation, scope) { return generation === state.generation && scope === state.scope; },
    repo() { return state.repository; },
    reanswerDelegated: async () => ''
  };
  return { state, repository, client, history: new InteractionHistoryModel() };
}

test('InteractionHistoryModel.load clears loading on disconnect/generation bump, passes admit, and marks interrupted refresh dirty', async () => {
  const gate1 = deferred();
  const gate2 = deferred();
  let callNum = 0;
  const { state, client, history } = makeFixture(() => {
    callNum++;
    if (callNum === 1) return gate1.promise;
    if (callNum === 2) return Promise.resolve({ interactions: [historyRow('h-initial')] });
    if (callNum === 3) return gate2.promise;
    return Promise.resolve({ interactions: [historyRow('h-fresh')] });
  });

  // 1. Disconnect / generation bump while initial load is in flight -> loading must NOT deadlock true.
  const firstOpen = history.open(client);
  await flushMicrotasks();
  assert.equal(history.loading, true);
  assert.equal(state.calls[0].hasAdmit, true, 'load() must pass an admit predicate to repository.call()');

  state.generation++;
  assert.equal(state.calls[0].admit(), false, 'admit predicate must return false after generation change');
  gate1.resolve({ interactions: [historyRow('h-stale')] });
  await firstOpen;

  assert.equal(history.loading, false, 'loading spinner must clear after load() finishes following generation bump');
  assert.deepEqual(history.rows, []);

  // 2. Load succeeds, then refresh() is interrupted by disconnect -> subsequent open() on reconnect must NOT skip refresh.
  await history.open(client);
  assert.deepEqual(history.rows.map((r) => r.request.id), ['h-initial']);

  const interruptedRefresh = history.refresh();
  await flushMicrotasks();
  state.connected = false;
  gate2.resolve({ interactions: [historyRow('h-dropped')] });
  await interruptedRefresh;
  assert.equal(history.loading, false, 'loading must clear when refresh is interrupted by disconnect');

  state.connected = true;
  await history.open(client);
  assert.deepEqual(history.rows.map((r) => r.request.id), ['h-fresh'], 'interrupted refresh must remain dirty so reconnect reloads');
});

test('ReanswerSession.submit catches unexpected rejections without wedging busy and fences matches() on generation/connectivity', async () => {
  const { state, client } = makeFixture(() => ({ interactions: [] }));
  const answer = { id: 'q1', machineId: 'm1', sessionId: 's1', manager: 'work', group: 'hub-1', reanswerable: true };

  // 1. Unexpected rejection from reanswerDelegated must clear busy and set safe error so user can retry.
  let attempts = 0;
  client.reanswerDelegated = async () => {
    attempts++;
    if (attempts === 1) throw new Error('transport_boom');
    return '';
  };
  const sheet = new ReanswerSession(client, answer);
  const firstOk = await sheet.submit({ 'Q?': 'A' }, () => true);
  assert.equal(firstOk, false);
  assert.equal(sheet.busy, false, 'thrown rejection from reanswerDelegated must not wedge busy=true');
  assert.equal(sheet.error, 'failed');

  // Retry succeeds and keeps busy=true through sheet dismissal.
  const retryOk = await sheet.submit({ 'Q?': 'A' }, () => true);
  assert.equal(retryOk, true);
  assert.equal(sheet.busy, true);
  assert.equal(await sheet.submit({ 'Q?': 'A' }, () => true), false);

  // 2. matches() must reject offline or generation-bumped models even on the same target.
  const sheet2 = new ReanswerSession(client, answer);
  assert.equal(sheet2.matches(client), true);
  state.connected = false;
  assert.equal(sheet2.matches(client), false, 'ReanswerSession.matches() must reject disconnected owner');
  assert.equal(await sheet2.submit({ 'Q?': 'B' }, () => true), false);

  state.connected = true;
  state.generation++;
  assert.equal(sheet2.matches(client), false, 'ReanswerSession.matches() must reject superseded connectionGeneration');
  assert.equal(await sheet2.submit({ 'Q?': 'B' }, () => true), false);
});

test('50-seed deterministic interleaving: InteractionHistoryModel never wedges loading or leaks cross-session rows', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    let rng = (seed * 2654435761) >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const pending = [];
    const { state, client, history } = makeFixture((path) => {
      const sid = path.includes('session_id=s2') ? 's2' : 's1';
      const g = deferred();
      pending.push({ sid, g });
      return g.promise;
    });

    for (let step = 0; step < 20; step++) {
      const op = nextInt(7);
      if (op === 0) {
        void history.open(client, true, nextInt(2) === 0);
      } else if (op === 1) {
        void history.refresh();
      } else if (op === 2) {
        state.selected = state.selected.id === 's1' ? makeSession('s2') : makeSession('s1');
        if (nextInt(2) === 0) void history.open(client);
      } else if (op === 3) {
        state.generation++;
      } else if (op === 4) {
        state.connected = !state.connected;
      } else if (op === 5) {
        history.hide(nextInt(2) === 0);
      } else if (op === 6 && pending.length > 0) {
        const idx = nextInt(pending.length);
        const item = pending.splice(idx, 1)[0];
        const rowId = `row-${item.sid}-${step}`;
        if (nextInt(3) === 0) item.g.reject(new Error('net'));
        else item.g.resolve({ interactions: [historyRow(rowId, item.sid)] });
        await flushMicrotasks();
        // A stale reply for another session must never publish its row into the current selection.
        if (item.sid !== state.selected.id) {
          assert.equal(
            history.rows.some((r) => r.request.id === rowId),
            false,
            `seed ${seed}: cross-session row ${rowId} leaked into ${state.selected.id}`
          );
        }
      }
    }

    // Drain all pending requests without calling hide/open again -> loading MUST settle to false!
    while (pending.length > 0) {
      const item = pending.shift();
      if (nextInt(2) === 0) item.g.reject(new Error('net'));
      else item.g.resolve({ interactions: [historyRow(`row-${item.sid}-drain`, item.sid)] });
      await flushMicrotasks();
    }
    await flushMicrotasks();
    assert.equal(history.loading, false, `seed ${seed}: history.loading must never remain wedged true after drain`);
  }
});
