import './support/hub-http-host.mjs';
import assert from 'node:assert/strict';
import test from 'node:test';
import { randomUUID } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import * as personal from '../entry/src/main/ets/core/PersonalAgents.ts';

const { Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { HttpFailure } = await import('../entry/src/main/ets/platform/HubTransport.ets');
const { mutationItemKey } = await import('../entry/src/main/ets/models/TaskRouteCompat.ets');
// Extract the real ClientModel.operationBlocked implementation so tests exercise
// ClientModel.unresolvedWrites synchronization rather than bypassing it.
const clientModelSrc = readFileSync(new URL('../entry/src/main/ets/models/ClientModel.ets', import.meta.url), 'utf8');
const opBlockedStart = clientModelSrc.indexOf('  operationBlocked(path: string): boolean {');
const opBlockedEnd = clientModelSrc.indexOf('\n  private failure(', opBlockedStart);
const realOperationBlocked = new Function('mutationItemKey', 'return ' + stripTypeScriptTypes(
  'class ClientOps {\n' + clientModelSrc.slice(opBlockedStart, opBlockedEnd) + '\n}'
))(mutationItemKey).prototype.operationBlocked;
// Keep the native editor, input callback, repository and receipt journal. Only
// ArkUI and the network/storage adapters are replaced in the host harness.
const file = new URL('../entry/src/main/ets/components/PersonalAgentsSheet.ets', import.meta.url);
const source = readFileSync(file, 'utf8');
const fields = source.slice(source.indexOf('@Local private env:'), source.indexOf('@Builder messageContextMenu'))
  .replace(/@(Local|Computed|Monitor\([^)]*\))\s*/g, '');
const input = source.slice(source.indexOf('TextInput({ text: this.replyDraft'));
const onChange = input.slice(input.indexOf('.onChange(') + '.onChange('.length, input.indexOf('.onSubmit(')).trim().slice(0, -1);
const deps = {...personal, Wire, HttpFailure, util: {generateRandomUUID: randomUUID},
  Haptics: {tap() {}}, nativeEnvironment: {}, PhoneChatForward: class {}};
for (const [, path] of source.matchAll(/^import .* from '(\.\.\/core\/\w+\.ts)';$/gm)) {
  Object.assign(deps, await import(new URL(path, file)));
}
const Sheet = new Function(...Object.keys(deps), 'return ' + stripTypeScriptTypes(
  'class Sheet {' + fields + '\n enter(value: string) { (' + onChange + ')(value); } }'
))(...Object.values(deps));

const session = id => personal.parsePersonalAgentSession({id, can_send: true, account_id: 'account'});
const uuid = /^[a-f0-9-]{36}$/i;
function outbox(post, status = 'sent', changes = {}) {
  return JSON.stringify({outbox: {status, clientId: post.clientId, sessionId: post.session, ...changes}});
}
async function fixture(reply, options = {}) {
  const data = new Map(), posts = [], errors = [];
  const profile = {hubId: 'hub', managerId: 'work'};
  const makeRepo = (storage = data, changed = () => {}, hooks = {}) => new HubRepository(profile, {
    storageOwner: () => storage,
    get: async key => storage.get(key) ?? '',
    put: async (key, value) => {
      if (hooks.onPut) await hooks.onPut(key, value);
      storage.set(key, value);
    },
    remove: async key => storage.delete(key)
  }, changed, profile.managerId, {
    async request(path, method, raw, operation) {
      if (method === 'GET') {
        if (path === '/api/v1/agents') return '{"sources":[]}';
        if (path === '/api/v1/agents/sessions' || path === '/api/v1/agents/hidden') return '{"sessions":[]}';
        if (path.includes('prefs')) return '{"pinned":[]}';
        return '{"messages":[]}';
      }
      assert.equal(method, 'POST');
      const post = {...JSON.parse(raw), operation, session: decodeURIComponent(path.split('/').at(-2))};
      posts.push(post);
      return reply(post, posts.length);
    }
  });
  function client(repository, scope = 'hub/work') {
    const c = {
      connected: true, demo: false,
      unresolvedWrites: repository.mutations ? repository.mutations.blocked() : [],
      repo: () => repository, scope: () => scope, profile: {id: 'hub', manager: 'work'},
      connectionGeneration: () => 1, owns: (g, s) => g === 1 && s === scope,
      reportError: e => errors.push(e.message),
      operationBlocked(path) { return realOperationBlocked.call(this, path); }
    };
    return c;
  }
  let boundClient;
  const repo = makeRepo(data, () => {
    if (boundClient) boundClient.unresolvedWrites = repo.mutations.blocked();
  }, options.repoHooks);
  boundClient = client(repo);
  const sheet = new Sheet();
  sheet.model = boundClient;
  if (options.mount !== false) {
    sheet.aboutToAppear();
    await sheet.openSession(session('first'));
    sheet.enter('draft');
  }
  return {sheet, repo, makeRepo, client, posts, errors, data};
}
function lost() { throw new HttpFailure(0, 'result_unknown', true); }
function assertRetry(posts) {
  assert.equal(posts.length, 2, 'the explicit retry must reach the transport exactly once');
  assert.equal(posts[0].clientId, posts[1].clientId, 'Go outbox retries keep the original business key');
  assert.notEqual(posts[0].operation, posts[1].operation, 'each local admission has its own receipt');
  for (const post of posts) {
    assert.match(post.operation, uuid);
    assert.match(post.clientId, uuid);
    assert.notEqual(post.operation, post.clientId);
  }
}

for (const terminal of ['checked', 'failed']) {
  test('R25 ' + terminal + ' releases a lost reply only for an explicit retry with the original outbox key', async () => {
    const f = await fixture((post, n) => n === 1 ? lost() : outbox(post));
    await f.sheet.sendReply();
    const first = f.repo.mutations.record(f.posts[0].operation);
    assert.equal(first.state, 'unknown');
    await f.sheet.sendReply();
    assert.equal(f.posts.length, 1, 'an unknown write stays blocked');
    const peer = f.makeRepo();
    if (terminal === 'checked') await peer.mutations.acknowledge(first.id);
    else await peer.mutations.finish(first, terminal);
    assert.equal(f.sheet.replyDraft, 'draft');
    assert.equal(f.posts.length, 1, 'settlement never sends a reply');
    assert.equal(f.sheet.model.operationBlocked(first.path), false, 'peer settlement must sync ClientModel.unresolvedWrites');
    await f.sheet.sendReply();
    assertRetry(f.posts);
    assert.equal(first.state, terminal);
    assert.equal(f.repo.mutations.record(f.posts[1].operation).state, 'done');
    assert.equal(f.sheet.replyDraft, '');
  });
}

for (const uncertain of ['unknown', 'pending']) {
  test('R25 ' + uncertain + ' to done settles only the captured revision across journal handles', async () => {
    for (const edits of [['next'], ['scratch', 'draft'], []]) {
      const f = await fixture(() => uncertain === 'unknown' ? lost() : '{"state":"pending"}');
      await f.sheet.sendReply();
      const first = f.repo.mutations.record(f.posts[0].operation);
      assert.equal(first.state, uncertain);
      for (const text of edits) f.sheet.enter(text);
      const peer = f.makeRepo();
      f.sheet.model.repo = () => peer;
      await peer.mutations.finish(first, 'done');
      assert.equal(f.sheet.replyDraft, edits.at(-1) ?? '', 'only the untouched draft belongs to the resolved operation');
      if (!edits.length) await f.sheet.sendReply();
      assert.equal(f.posts.length, 1);
      assert.equal(f.sheet.sending, false);
    }
  });
}

test('R25 an explicit negative outbox receipt is retryable without minting another business key', async () => {
  const f = await fixture((post, n) => outbox(post, n === 1 ? 'failed' : 'sent'));
  await f.sheet.sendReply();
  assert.equal(f.sheet.replyDraft, 'draft');
  assert.equal(f.repo.mutations.record(f.posts[0].operation).state, 'failed');
  await f.sheet.sendReply();
  assertRetry(f.posts);
  assert.equal(f.sheet.replyDraft, '');
});

for (const [label, response] of [
  ['a different client', p => outbox(p, 'sent', {clientId: randomUUID()})],
  ['a different session', p => outbox(p, 'sent', {sessionId: 'another'})],
  ['a missing clientId', p => JSON.stringify({outbox: {status: 'sent', sessionId: p.session}})],
  ['a missing sessionId', p => JSON.stringify({outbox: {status: 'sent', clientId: p.clientId}})],
  ['a pending delivery', p => outbox(p, 'sending')],
  ['a generic acknowledgement', () => '{"ok":true}'],
  ['a missing receipt', () => '{}']
]) {
  test('R25 ' + label + ' cannot clear the draft or journal a confirmed delivery', async () => {
    const f = await fixture(response);
    await f.sheet.sendReply();
    assert.equal(f.sheet.replyDraft, 'draft');
    assert.equal(f.repo.mutations.record(f.posts[0].operation).state, 'unknown');
    await f.sheet.sendReply();
    assert.equal(f.posts.length, 1);
  });
}

test('R25 another model with the same scope string cannot consume or resend this editor', async () => {
  const started = Promise.withResolvers(), release = Promise.withResolvers();
  const f = await fixture(async post => {
    started.resolve();
    await release.promise;
    return outbox(post);
  });
  const pending = f.sheet.sendReply();
  await started.promise;
  f.sheet.model = f.client(f.makeRepo(new Map()));
  release.resolve();
  await pending;
  assert.equal(f.sheet.replyDraft, 'draft');
  await f.sheet.sendReply();
  assert.equal(f.posts.length, 1);
});

test('R25 switching sessions does not reuse the busy flag or release a later in-flight send', async () => {
  const started = Promise.withResolvers(), first = Promise.withResolvers(), second = Promise.withResolvers();
  const f = await fixture(async (post, n) => {
    started.resolve();
    await (n === 1 ? first : second).promise;
    return outbox(post);
  });
  const original = f.sheet.sendReply();
  await started.promise;
  await f.sheet.openSession(session('second'));
  f.sheet.enter('other reply');
  const next = f.sheet.sendReply();
  first.resolve();
  await original;
  await new Promise(setImmediate);
  const state = [f.posts.map(p => p.session), f.sheet.replyDraft, f.sheet.sending];
  second.resolve();
  await next;
  assert.deepEqual(state, [['first', 'second'], 'other reply', true]);
  assert.equal(f.sheet.replyDraft, '');
});

test('R25 an offscreen terminal receipt settles on reattachment without any automatic POST', async () => {
  const f = await fixture(lost);
  await f.sheet.sendReply();
  const first = f.repo.mutations.record(f.posts[0].operation);
  f.sheet.aboutToDisappear?.();
  await f.makeRepo().mutations.finish(first, 'done');
  assert.equal(f.sheet.replyDraft, 'draft', 'the inactive sheet no longer owns a mounted listener');
  f.sheet.aboutToAppear();
  assert.equal(f.sheet.replyDraft, '');
  assert.equal(f.posts.length, 1);
});

test('R25 pre-mount guard rejects openSession and sendReply before aboutToAppear', async () => {
  const f = await fixture(outbox, { mount: false });
  await f.sheet.openSession(session('first'));
  assert.equal(f.sheet.activeSession, undefined);
  f.sheet.enter('premature');
  await f.sheet.sendReply();
  assert.equal(f.posts.length, 0);
});

test('R25 disappear and reappear during durable admission fences undispatched POST via sendSerial', async () => {
  const entered = Promise.withResolvers(), release = Promise.withResolvers();
  let heldOnce = false;
  const f = await fixture(outbox, {
    repoHooks: {
      async onPut(key) {
        if (!heldOnce && key.startsWith('mutations:') && key.split(':').length >= 3) {
          heldOnce = true;
          entered.resolve();
          await release.promise;
        }
      }
    }
  });
  const sending = f.sheet.sendReply();
  await entered.promise;
  f.sheet.aboutToDisappear();
  f.sheet.aboutToAppear();
  release.resolve();
  await sending;
  assert.equal(f.posts.length, 0, 'disappear/reappear during admission must not reauthorize the old undispatched POST');
  assert.equal(f.sheet.sending, false);
  assert.equal(f.sheet.replyDraft, 'draft');
});

test('R25 aboutToAppear detects owner/scope drift and releases evicted non-terminal receipts without wedging sending', async () => {
  // 1. Owner/scope drift while unmounted resets stale session, draft, and replyAttempt.
  const f1 = await fixture(lost);
  await f1.sheet.sendReply();
  f1.sheet.aboutToDisappear();
  const otherRepo = f1.makeRepo(new Map());
  f1.sheet.model = f1.client(otherRepo, 'other-hub/work');
  f1.sheet.aboutToAppear();
  assert.equal(f1.sheet.sending, false);
  assert.equal(f1.sheet.activeSession, undefined);
  assert.equal(f1.sheet.replyDraft, '');

  // 2. Evicted/replaced non-terminal receipt in replyJournal must release reply instead of wedging sending=true.
  const f2 = await fixture(lost);
  await f2.sheet.sendReply();
  const first = f2.repo.mutations.record(f2.posts[0].operation);
  assert.equal(first.state, 'unknown');
  f2.sheet.aboutToDisappear();
  // Simulate eviction/replacement of the non-terminal receipt from the journal's live records.
  f2.repo.mutations.journal.records = f2.repo.mutations.journal.records.filter(r => r !== first);
  f2.sheet.aboutToAppear();
  assert.equal(f2.sheet.sending, false, 'evicted non-terminal receipt must not wedge sending=true on reappear');
});
