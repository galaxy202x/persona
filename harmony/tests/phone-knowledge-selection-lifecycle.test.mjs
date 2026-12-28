import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
  }
});

const { PhoneKnowledgeSelectionModel, MESSAGE_RULES, DOC_RULES } =
  await import('../entry/src/main/ets/models/PhoneKnowledgeSelection.ets');

async function flushMicrotasks(rounds = 15) {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve();
  }
}

function mulberry32(seed) {
  let a = seed >>> 0;
  return () => {
    a |= 0;
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function defaults() {
  const group = (names) => ({
    order: [[names[0], names[1]], ...names.slice(2).map((k) => [k])],
    rules: Object.fromEntries(names.map((k) => [k, { on: true, days: null }]))
  });
  const value = { version: 1, messages: group(MESSAGE_RULES), docs: group(DOC_RULES), items: [], history: { chat: { back_days: 23 } } };
  value.messages.rules.mine.context = 50;
  return value;
}

function makeFixture(handle) {
  const state = { document: defaults(), manager: 'm', generation: 1, connected: true, topic: true };
  const repo = {
    async call(path, method = 'GET', body = {}, _op = '', admit) {
      const url = new URL(path, 'https://example.test');
      const custom = await handle?.({ path: url.pathname, method, body: structuredClone(body), admit, state });
      if (custom !== undefined) return custom;
      if (url.pathname === '/api/v1/assistant') {
        if (method === 'PUT') state.topic = body.kb_topics;
        return { kb_topics: state.topic };
      }
      if (url.pathname === '/api/v1/kb/selection') {
        if (method === 'PUT') state.document = structuredClone(body);
        return structuredClone(state.document);
      }
      if (url.pathname === '/api/v1/kb/topics' || url.pathname === '/api/v1/kb/projects') {
        return { items: [{ id: 't1', name: 'Topic 1' }] };
      }
      if (url.pathname.startsWith('/api/v1/kb/topics/') || url.pathname.startsWith('/api/v1/kb/projects/')) {
        return { detail: { id: 't1', title: 'Topic 1' } };
      }
      return { items: [] };
    }
  };
  const client = {
    get connected() { return state.connected; },
    profile: { manager: 'm' },
    scope: () => state.manager,
    connectionGeneration: () => state.generation,
    owns: (generation, scope) => state.connected && generation === state.generation && scope === state.manager,
    repo: () => repo,
    observeEvents: () => () => {},
    operationBlocked: () => false
  };
  return { state, client, form: new PhoneKnowledgeSelectionModel() };
}

test('change() rolls back optimistic data when ownership drops mid-PUT without close()', async () => {
  for (const outcome of ['reject', 'resolve']) {
    const putGate = Promise.withResolvers();
    const { state, client, form } = makeFixture(async ({ path, method }) => {
      if (path === '/api/v1/kb/selection' && method === 'PUT') return putGate.promise;
      return undefined;
    });
    await form.open(client);
    const before = structuredClone(form.rule('messages', 'mine'));
    assert.equal(before.context, 50);

    const saving = form.saveRule('messages', 'mine', before, { ...before, context: 99 });
    await flushMicrotasks();
    assert.equal(form.saving, true);
    assert.equal(form.rule('messages', 'mine').context, 99);

    // Same-Hub reconnect bumps connectionGeneration mid-PUT without close().
    state.generation++;
    if (outcome === 'reject') {
      putGate.reject(new Error('disconnected'));
    } else {
      const nextDoc = structuredClone(state.document);
      nextDoc.messages.rules.mine.context = 99;
      putGate.resolve(nextDoc);
    }

    assert.equal(await saving, false);
    assert.equal(form.saving, false);
    assert.equal(form.rule('messages', 'mine').context, 50, `optimistic data must roll back on ownership drop (${outcome})`);
  }
});

test('setTopics rolls back optimistic toggle on ownership drop and fences stale in-flight loadTopics', async () => {
  // Part A: ownership drop mid-PUT must roll back optimistic topicsOn.
  const putGate = Promise.withResolvers();
  const f1 = makeFixture(async ({ path, method }) => {
    if (path === '/api/v1/assistant' && method === 'PUT') return putGate.promise;
    return undefined;
  });
  await f1.form.open(f1.client);
  assert.equal(f1.form.topicsOn, true);

  const toggling = f1.form.setTopics(false);
  await flushMicrotasks();
  assert.equal(f1.form.topicsOn, false);
  f1.state.generation++;
  putGate.reject(new Error('disconnected'));
  await toggling;
  assert.equal(f1.form.topicSaving, false);
  assert.equal(f1.form.topicsOn, true, 'setTopics must roll back optimistic value when ownership drops mid-PUT');

  // Part B: slow initial loadTopics resolving after setTopics must not clobber the saved value.
  const loadTopicsGate = Promise.withResolvers();
  let getAssistantCount = 0;
  const f2 = makeFixture(async ({ path, method, body }) => {
    if (path === '/api/v1/assistant' && method === 'GET') {
      getAssistantCount++;
      return loadTopicsGate.promise;
    }
    if (path === '/api/v1/assistant' && method === 'PUT') {
      return { kb_topics: body.kb_topics };
    }
    return undefined;
  });
  const opening = f2.form.open(f2.client);
  await flushMicrotasks();
  // Simulate cached topicsOn becoming defined or another loadTopics racing setTopics:
  f2.form.topicsOn = true;
  await f2.form.setTopics(false);
  assert.equal(f2.form.topicsOn, false);

  loadTopicsGate.resolve({ kb_topics: true });
  await opening;
  assert.equal(f2.form.topicsOn, false, 'stale loadTopics must not overwrite committed setTopics');
});

test('early-returning load() does not wedge loading=true from an in-flight load()', async () => {
  const getGate = Promise.withResolvers();
  let selCalls = 0;
  const { state, client, form } = makeFixture(async ({ path, method }) => {
    if (path === '/api/v1/kb/selection' && method === 'GET') {
      selCalls++;
      if (selCalls === 2) return getGate.promise;
    }
    return undefined;
  });
  await form.open(client);

  const load1 = form.load();
  await flushMicrotasks();
  assert.equal(form.loading, true);

  // Connection drops, then another load() call hits early return (!this.live(epoch)).
  state.connected = false;
  await form.load();

  // First load settles; loading must NOT stay permanently wedged true!
  getGate.reject(new Error('offline'));
  await load1;
  assert.equal(form.loading, false, 'early-returning load() must not leave prior in-flight load() with loading wedged true');
});

test('readOutline() or early-returning map() while map() is in flight does not wedge mapBusy=true', async () => {
  const mapGate = Promise.withResolvers();
  let topicsCalls = 0;
  const { state, client, form } = makeFixture(async ({ path }) => {
    if (path === '/api/v1/kb/topics') {
      topicsCalls++;
      if (topicsCalls === 1) return mapGate.promise;
      return { items: [{ id: 't1', name: 'T1' }] };
    }
    return undefined;
  });
  await form.open(client, true);

  const mapping = form.map('topics');
  await flushMicrotasks();
  assert.equal(form.mapBusy, true);

  // readOutline() bumps mapReads without touching mapBusy.
  const outline = await form.readOutline('topics');
  assert.ok(outline);

  mapGate.resolve({ items: [{ id: 't1', name: 'T1' }] });
  await mapping;
  assert.equal(form.mapBusy, false, 'readOutline() running concurrently with map() must not wedge mapBusy true');

  // Also test early-returning map() when offline while a previous map() is in flight.
  const mapGate2 = Promise.withResolvers();
  topicsCalls = 0;
  const f2 = makeFixture(async ({ path }) => {
    if (path === '/api/v1/kb/topics') return mapGate2.promise;
    return undefined;
  });
  await f2.form.open(f2.client, true);
  const mapping2 = f2.form.map('topics');
  await flushMicrotasks();
  assert.equal(f2.form.mapBusy, true);
  f2.state.connected = false;
  await f2.form.map('topics');
  mapGate2.reject(new Error('offline'));
  await mapping2;
  assert.equal(f2.form.mapBusy, false, 'offline early-return map() must not wedge mapBusy true');
});

test('seeded interleaving property: concurrent load, saveRule, setTopics, map, readOutline, ownership drops, and close never wedge busy/loading flags', async () => {
  const SEEDS = 50;
  const STEPS = 35;

  for (let seed = 1; seed <= SEEDS; seed++) {
    const rand = mulberry32(seed * 1664525 + 1013904223);
    const pending = [];
    let draining = false;

    const { state, client, form } = makeFixture((req) => {
      if (draining) return Promise.resolve(undefined);
      const gate = Promise.withResolvers();
      pending.push({ req, gate });
      return gate.promise;
    });

    const ops = [];
    let closed = true;

    const settleOne = async (idx) => {
      const [item] = pending.splice(idx, 1);
      if (rand() < 0.3) {
        item.gate.reject(new Error('network_error'));
      } else {
        item.gate.resolve(undefined);
      }
      await flushMicrotasks(4);
    };

    for (let step = 0; step < STEPS; step++) {
      const r = rand();
      if (r < 0.14) {
        state.connected = true;
        closed = false;
        ops.push(form.open(client, rand() < 0.25));
      } else if (r < 0.22) {
        form.close();
        closed = true;
      } else if (r < 0.30) {
        state.generation++;
      } else if (r < 0.36) {
        state.connected = !state.connected;
      } else if (r < 0.46) {
        ops.push(form.load());
      } else if (r < 0.56) {
        const before = structuredClone(form.rule('messages', 'mine'));
        ops.push(form.saveRule('messages', 'mine', before, { ...before, context: (step % 50) + 1 }));
      } else if (r < 0.64) {
        ops.push(form.setTopics(!(form.topicsOn ?? true)));
      } else if (r < 0.74) {
        ops.push(form.map(rand() < 0.5 ? 'topics' : 'projects'));
      } else if (r < 0.82) {
        ops.push(form.readOutline(rand() < 0.5 ? 'topics' : 'projects'));
      } else if (pending.length > 0) {
        await settleOne(Math.floor(rand() * pending.length));
      }
      await flushMicrotasks(2);
    }

    draining = true;
    while (pending.length > 0) {
      await settleOne(Math.floor(rand() * pending.length));
    }
    await Promise.allSettled(ops);
    await flushMicrotasks(10);

    assert.equal(form.loading, false, `seed=${seed}: loading wedged true`);
    assert.equal(form.saving, false, `seed=${seed}: saving wedged true`);
    assert.equal(form.topicSaving, false, `seed=${seed}: topicSaving wedged true`);
    assert.equal(form.pickerBusy, false, `seed=${seed}: pickerBusy wedged true`);
    assert.equal(form.mapBusy, false, `seed=${seed}: mapBusy wedged true`);
    if (closed) {
      assert.deepEqual(form.data, {}, `seed=${seed}: closed form leaked data`);
      assert.deepEqual(form.mapRows, [], `seed=${seed}: closed form leaked mapRows`);
    }
    form.close();
  }
});
