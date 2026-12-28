import test from 'node:test';
import assert from 'node:assert/strict';
import { rcp } from './support/hub-http-host.mjs';
import { fixture, HttpFailure as IntentFailure } from './xiaoyi-runtime-fixture.mjs';

const { EndpointConfig, HttpFailure } = await import('../entry/src/main/ets/platform/HubTransport.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { ResourceRow, HeldAgentMessage } = await import('../entry/src/main/ets/models/Wire.ets');

const op = '8acd8c13-53ec-442f-8735-42c17ed1ea80';
const held = (id, state = 'waiting') => ({
  delivered: 'later', undelivered: { id, text: 'Review', at: '2026-12-01T08:00:00.000000123Z', state }
});

function http(buildReply, journal = true) {
  const data = new Map(), requests = [];
  const local = { get: async k => data.get(k), put: async (k, v) => data.set(k, v), remove: async k => data.delete(k) };
  rcp.createSession = () => ({
    close() {}, cancel() {},
    async fetch(request) {
      requests.push(request);
      const value = buildReply(request.headers['X-Persona-Op-Id']);
      request.destination(new TextEncoder().encode(JSON.stringify(value)).buffer);
      return { statusCode: 202, headers: { 'content-type': 'application/json' } };
    }
  });
  const repo = new HubRepository(new EndpointConfig('https://desk.test', 'home', '', '', 'personal'), journal ? local : undefined);
  return { repo, requests };
}

function target(kind, assistant = false) {
  const row = new ResourceRow('chat', 'Chat', kind);
  row.machine = 'm1';
  row.raw = JSON.stringify({ assistant });
  return row;
}

function headless(buildReply) {
  const f = fixture();
  const { repo, requests } = http(buildReply, false);
  const open = f.hub.openConnection.bind(f.hub);
  f.hub.openConnection = async (...args) => {
    const conn = await open(...args);
    const read = conn.transport.request;
    conn.transport.request = async (...params) => {
      if (params[1] !== 'POST') return read(...params);
      try {
        return await repo.transport.request(...params);
      } catch (error) {
        // The fixture strips ArkTS imports. Preserve the real transport's typed failure.
        if (error instanceof HttpFailure) throw Object.assign(new IntentFailure(error.status), error);
        throw error;
      }
    };
    return conn;
  };
  return { f, requests };
}

for (const state of ['waiting', 'failed']) {
  test(`R14 manager-held Assistant ${state} crosses the HTTP 202 boundary and settles the original journal entry`, async () => {
    for (const row of [target('conversation'), target('session', true)]) {
      for (const journal of [true, false]) {
        const { repo, requests } = http(id => held(id, state), journal);
        let result;
        await assert.doesNotReject(async () => { result = await repo.send(row, 'Review', op, ''); },
          'A Go Assistant receipt has no Agent computer field and must not stay pending');
        assert.equal(requests.length, 1);
        assert.equal(requests[0].headers['X-Persona-Op-Id'], op);
        assert.deepEqual(result, held(op, state));
        const message = HeldAgentMessage.from(result.undelivered);
        assert.equal(message.id, op);
        assert.equal(message.computer, '');
        assert.equal(message.state, state);
        if (journal) assert.equal(repo.mutations.record(op).state, 'done');
      }
    }
  });

  test(`R14 XiaoYi AskPersona classifies Assistant ${state} before any polling`, async () => {
    const { f, requests } = headless(id => held(id, state));
    const { result } = await f.run('AskPersona');
    assert.equal(requests.length, 1);
    assert.equal(result.status, state === 'waiting' ? 'queued' : 'needs_screen', result.summary);
    assert.ok(!f.calls.some(c => c.path.includes('after_seq')));
    assert.doesNotMatch(result.summary, /sent to/i);
  });
}

test('R14 default Assistant share accepts manager custody while an explicit Agent still needs its computer', async () => {
  const main = headless(held);
  const saved = await main.f.hub.sendShareMessage('Review');
  assert.equal(saved.delivery, 'waiting');
  assert.equal(main.requests.length, 1);
  const agent = headless(held);
  const { result } = await agent.f.run('SendAgentTask');
  assert.equal(result.status, 'pending');
  assert.equal(agent.requests.length, 1);
});

test('R14 Agent 202 keeps its stricter identity while a named computer remains accepted', async () => {
  const row = target('session');
  const { repo, requests } = http(held);
  await assert.rejects(repo.send(row, 'Review', op, ''), e => e.status === 202 && e.resultPending && e.resultUnknown);
  assert.equal(repo.mutations.record(op).state, 'pending');
  assert.equal(requests.length, 1);
  const named = http(id => {
    const response = held(id);
    response.undelivered.computer = 'Computer';
    return response;
  });
  assert.equal((await named.repo.send(row, 'Review', op, '')).undelivered.computer, 'Computer');
  assert.equal(named.requests.length, 1);
});

test('R14 generic 202, unknown, mismatched and incomplete Assistant replies never transfer ownership', async () => {
  const record = held(op);
  for (const body of [
    {}, { state: 'pending' }, { state: 'unknown' }, { delivered: 'later' }, held('other'), held(op, 'processing'),
    { ...record, state: 'pending' }, { ...record, state: 'unknown' },
    { ...record, undelivered: { id: op, state: 'waiting' } },
    { ...record, undelivered: { ...record.undelivered, at: 'invalid' } }
  ]) {
    const { repo, requests } = http(() => body);
    await assert.rejects(repo.send(target('conversation'), 'Review', op, ''),
      e => e.status === 202 && e.resultUnknown && e.resultPending === (body.state !== 'unknown'));
    assert.equal(repo.mutations.record(op).state, body.state === 'unknown' ? 'unknown' : 'pending');
    assert.equal(requests.length, 1);
  }
});

test('R14 the composer transfers custody once, clears sending feedback and exposes the original Assistant message', async t => {
  // Load the client-side platform doubles only after the production HTTP stack is bound.
  await import('./support/client-model-host.mjs');
  const { stopClientTimers } = await import('./support/test-resources.mjs');
  const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
  const { HubProfile } = await import('../entry/src/main/ets/models/Wire.ets');
  const model = new ClientModel();
  t.after(() => stopClientTimers(model));
  const { repo, requests } = http(held);
  model.profile = new HubProfile('home');
  model.profile.manager = 'personal';
  model.selected = target('conversation');
  model.selected.session = 'chat';
  model.selected.manager = 'personal';
  model.conversations = [model.selected];
  model.connected = true;
  model.repository = repo;
  model.canSend = () => true;
  model.decisionReadyTarget = model.target();
  model.loadChat = async () => {};
  model.queueRefresh = () => {};
  model.draft = 'Review';
  assert.equal(await model.send(), true, model.error);
  assert.equal(requests.length, 1);
  assert.equal(model.sendFeedbackPhase(), '');
  assert.equal(model.draft, '');
  const rows = model.heldMessages();
  assert.equal(rows.length, 1);
  assert.equal(rows[0].id, requests[0].headers['X-Persona-Op-Id']);
  assert.equal(rows[0].text, 'Review');
  assert.equal(rows[0].state, 'waiting');
});
