import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

class FakeHttpFailure extends Error {
  constructor(status, code = 'failed') {
    super(code);
    this.status = status;
    this.code = code;
  }
}

globalThis.__acaTestHttpFailure = FakeHttpFailure;

registerHooks({
  resolve(spec, ctx, next) {
    if (ctx.parentURL?.includes('/entry/src/main/ets/')) {
      if (spec === '../platform/HubTransport' || spec.endsWith('/platform/HubTransport')) {
        return { url: 'virtual:aca-hub-transport', shortCircuit: true };
      }
      if (spec.startsWith('.')) {
        return resolveArkTSImport(spec, ctx.parentURL);
      }
    }
    return next(spec, ctx);
  },
  load(url, ctx, next) {
    if (url === 'virtual:aca-hub-transport') {
      return { format: 'module', source: 'export const HttpFailure = globalThis.__acaTestHttpFailure;', shortCircuit: true };
    }
    if ((url.endsWith('.ets') || url.endsWith('.ts')) && url.includes('/entry/src/main/ets/')) {
      let src = readFileSync(new URL(url), 'utf8');
      src = src.replace(/@ObservedV2\b|@Trace\b/g, '');
      return { format: 'module', source: stripTypeScriptTypes(src, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, ctx);
  }
});

const { AllChatActions, ChatActionTarget, ConversationGroupActions, GroupOwner, makeGroupActionSnapshot } =
  await import('../entry/src/main/ets/models/AllChatActions.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

function makeRow(session, machine = 'm1', tags = []) {
  const row = ResourceRow.from({ id: session, session_id: session, machine_id: machine, tags }, 'conversation');
  row.group = 'hub-a';
  row.manager = 'mgr-1';
  row.machine = machine;
  row.session = session;
  return row;
}

function createClient(callImpl) {
  let generation = 1;
  let scope = 'hub-a:mgr-1';
  const archivedMap = new Map();
  let repo = {
    call: callImpl,
    mutations: undefined
  };
  const client = {
    connected: true,
    demo: false,
    viewerRole: 'full',
    profile: { id: 'hub-a', manager: 'mgr-1' },
    rosterDefaultId: 'mgr-1',
    mainId: 'main',
    mainMachineId: 'm1',
    features: [],
    assistantSettingsRevision: 1,
    sidebarConfig: JSON.stringify({
      conversation_pins_supported: true,
      pinned_conversations: [],
      conversation_groups: [{ tag: 'work', color: 'blue' }],
      conversation_groups_conditional: true
    }),
    conversations: [makeRow('chat-1'), makeRow('chat-2')],
    unresolvedWrites: [],
    connectionGeneration: () => generation,
    scope: () => scope,
    owns: (g, s) => g === generation && s === scope,
    operationBlocked: () => false,
    repo: () => repo,
    refresh: async () => {},
    refreshAssistantSettings: async () => {},
    setConversationArchived(machine, session, archived) {
      archivedMap.set(`${machine}:${session}`, archived);
    },
    isArchivedFlag(machine, session) {
      return archivedMap.get(`${machine}:${session}`) === true;
    },
    bumpGeneration() {
      generation++;
      repo = { call: callImpl, mutations: undefined };
    },
    switchHub(nextHub, nextMgr = 'mgr-1') {
      generation++;
      scope = `${nextHub}:${nextMgr}`;
      client.profile = { id: nextHub, manager: nextMgr };
      repo = { call: callImpl, mutations: undefined };
    }
  };
  return client;
}

test('AllChatActions.archive rolls back archived flag and clears hidden/pending across transient disconnect', async () => {
  const gate = deferred();
  const client = createClient(() => gate.promise);
  const actions = new AllChatActions();
  actions.bind(client);
  const target = new ChatActionTarget(client, client.conversations[0]);

  const promise = actions.archive(target);
  assert.equal(actions.hidden.includes(target.key), true);
  assert.equal(actions.pending.includes(target.key), true);
  assert.equal(client.isArchivedFlag('m1', 'chat-1'), true);

  // Brief network drop on the same generation/scope before request rejects.
  client.connected = false;
  gate.reject(new FakeHttpFailure(0, 'network_lost'));
  const undo = await promise;
  assert.equal(undo, undefined);

  // Network returns on same generation/scope.
  client.connected = true;
  actions.bind(client);

  assert.equal(actions.pending.includes(target.key), false, 'pending must be cleared after transient disconnect failure');
  assert.equal(actions.hidden.includes(target.key), false, 'hidden must be cleared after transient disconnect failure');
  assert.equal(client.isArchivedFlag('m1', 'chat-1'), false, 'optimistic archived flag must be rolled back');
});

test('AllChatActions.pinConversation clears pending across transient disconnect so chat stays actionable after reconnect', async () => {
  const gate = deferred();
  const client = createClient(() => gate.promise);
  const actions = new AllChatActions();
  actions.bind(client);
  const target = new ChatActionTarget(client, client.conversations[0]);

  const promise = actions.pinConversation(target);
  assert.equal(actions.pending.includes(target.key), true);

  client.connected = false;
  gate.reject(new FakeHttpFailure(0, 'network_lost'));
  assert.equal(await promise, false);

  client.connected = true;
  actions.bind(client);
  assert.equal(actions.pending.includes(target.key), false, 'pin pending lock must clear on transient disconnect');
});

test('AllChatActions close() + re-bind on same generation/scope isolates old in-flight finally from new write', async () => {
  const gate1 = deferred();
  const gate2 = deferred();
  let callNum = 0;
  const client = createClient(() => (++callNum === 1 ? gate1.promise : gate2.promise));
  const actions = new AllChatActions();
  actions.bind(client);
  const target = new ChatActionTarget(client, client.conversations[0]);

  const p1 = actions.pinConversation(target);
  assert.equal(actions.pending.includes(target.key), true);

  // Sheet closes and reopens on same client/scope/generation before first request settles.
  actions.close();
  actions.bind(client);
  const p2 = actions.pinConversation(target);
  assert.equal(actions.pending.includes(target.key), true);

  // Stale first request rejects -> must NOT clear p2's active pending key!
  gate1.reject(new FakeHttpFailure(500, 'stale'));
  assert.equal(await p1, false);
  assert.equal(actions.pending.includes(target.key), true, 'stale write from before close() must not clear new write pending lock');

  gate2.resolve({ ok: true });
  assert.equal(await p2, true);
  assert.equal(actions.pending.includes(target.key), false);
});

test('ConversationGroupActions.write clears busy/pendingTags and rolls back optimistic state across transient disconnect', async () => {
  const gates = [];
  const client = createClient((path, method) => {
    if (method === 'GET') {
      return Promise.resolve({
        manager: 'mgr-1',
        conversation_groups: [{ tag: 'work', color: 'blue' }],
        conversation_groups_conditional: true
      });
    }
    const d = deferred();
    gates.push(d);
    return d.promise;
  });

  const groupActions = new ConversationGroupActions();
  groupActions.bind(client);
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(groupActions.supported, true);
  assert.equal(groupActions.groups.length, 1);

  const snapshot = groupActions.actionSnapshot();
  assert.ok(snapshot);
  const target = new ChatActionTarget(client, client.conversations[0]);

  const writePromise = groupActions.move(snapshot, target, 'work');
  assert.equal(groupActions.busy, true);
  assert.deepEqual(groupActions.tags(client.conversations[0]), ['work']);
  assert.equal(gates.length, 1);

  // Brief disconnect while PUT is in flight -> request rejects -> then reconnect on same generation/scope.
  client.connected = false;
  gates[0].reject(new FakeHttpFailure(0, 'socket_closed'));
  const code = await writePromise;
  assert.equal(code, 'request_updated');

  client.connected = true;
  groupActions.bind(client);

  assert.equal(groupActions.busy, false, 'busy must not remain deadlocked after transient disconnect');
  assert.deepEqual(groupActions.tags(client.conversations[0]), [], 'pendingTags must be cleared after transient disconnect');
  assert.ok(groupActions.actionSnapshot(), 'actionSnapshot must be available again once reconnected');
});

test('seeded interleaving: 50 seeds of AllChatActions and ConversationGroupActions under disconnects, closes, and Hub switches never leak locks', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const client = createClient((path, method) => {
      if (method === 'GET') {
        return Promise.resolve({
          manager: client.profile.manager,
          conversation_groups: [{ tag: 'work', color: 'blue' }],
          conversation_groups_conditional: true
        });
      }
      const d = deferred();
      pending.push({ path, method, deferred: d });
      return d.promise;
    });

    const chatActions = new AllChatActions();
    const groupActions = new ConversationGroupActions();
    chatActions.bind(client);
    groupActions.bind(client);
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));

    const promises = [];
    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.22 && client.conversations.length > 0) {
        const row = client.conversations[Math.floor(rng() * client.conversations.length)];
        const target = new ChatActionTarget(client, row);
        promises.push(chatActions.archive(target));
      } else if (r < 0.42 && client.conversations.length > 0) {
        const row = client.conversations[Math.floor(rng() * client.conversations.length)];
        const target = new ChatActionTarget(client, row);
        promises.push(chatActions.pinConversation(target));
      } else if (r < 0.62) {
        const snap = groupActions.actionSnapshot();
        if (snap) {
          promises.push(groupActions.recolor(snap, 'work', rng() < 0.5 ? 'green' : 'blue'));
        }
      } else if (r < 0.72) {
        client.connected = !client.connected;
      } else if (r < 0.80) {
        chatActions.close();
        if (client.connected) {
          chatActions.bind(client);
          groupActions.bind(client);
        }
      } else if (r < 0.86) {
        client.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b', 'mgr-1');
        client.conversations = [makeRow('chat-1'), makeRow('chat-2')];
        chatActions.bind(client);
        groupActions.bind(client);
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (rng() < 0.5) {
          item.deferred.resolve({ ok: true, changed: true });
        } else {
          item.deferred.reject(new FakeHttpFailure(500, 'err'));
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    while (pending.length > 0) {
      const item = pending.shift();
      if (rng() < 0.5) item.deferred.resolve({ ok: true, changed: true });
      else item.deferred.reject(new FakeHttpFailure(0, 'disconnected'));
    }
    await Promise.all(promises);

    assert.deepEqual(chatActions.pending, [], `seed=${seed}: AllChatActions.pending leaked`);
    assert.deepEqual(chatActions.hidden, [], `seed=${seed}: AllChatActions.hidden leaked`);
    assert.equal(groupActions.busy, false, `seed=${seed}: ConversationGroupActions.busy leaked`);
  }
});
