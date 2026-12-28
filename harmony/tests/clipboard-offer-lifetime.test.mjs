import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers, waitForRequest } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { ChatDraftStore } = await import('../entry/src/main/ets/models/ChatDraftStore.ets');
const { createClipboardOfferState } = await import('../entry/src/main/ets/core/ClipboardOffer.ts');

// The watcher, shell handler and draft owner are production code. The only
// pasteboard is this deterministic stand-in for a suspended consent dialog.
globalThis.canIUse = () => true;
registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/NativeClipboardOffer.ets')) {
      if (specifier === '@kit.ArkData' || specifier === '@kit.BasicServicesKit') {
        return { url: 'clipboard-host:' + specifier, shortCircuit: true };
      }
      if (specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('clipboard-host:')) {
      return { format: 'module', shortCircuit: true, source:
        'export const preferences = {}; export const pasteboard = { Pattern: { URL: 0, HTTP_URL: 1, EMAIL_ADDRESS: 2, NUMBER: 3, FLIGHT_NUMBER: 4 }, getSystemPasteboard: () => globalThis.r12Board };' };
    }
    return next(url, context);
  }
});
const { NativeClipboardOfferWatcher } = await import('../entry/src/main/ets/platform/NativeClipboardOffer.ets');
const source = readFileSync(new URL('../entry/src/main/ets/components/ShellBannerOverlayHost.ets', import.meta.url), 'utf8');
const handler = source.slice(source.indexOf('export async function insertClipboardOffer'),
  source.indexOf('export function confirmStopWorkspaceRecording'));

function chat(id) {
  return Object.assign(new ResourceRow(id, id, 'session'), {
    machine: 'test-device', session: id, state: 'idle',
    raw: JSON.stringify({ capabilities: { read: true, send: true } })
  });
}

async function client(t) {
  const model = new ClientModel();
  t.after(() => stopClientTimers(model));
  model.profile = new HubProfile('test-profile');
  model.profile.manager = 'personal';
  await model.select(chat('chat-a'), false);
  return model;
}

const payload = text => ({ getPrimaryMimeType: () => 'text/plain', getPrimaryText: () => text });
const offer = count => createClipboardOfferState(count, ['url'], undefined);

async function fixture(t) {
  const model = await client(t);
  const notices = [], entered = Promise.withResolvers(), answer = Promise.withResolvers();
  const insert = new Function('tr', 'toastCenter',
    stripTypeScriptTypes(handler.replace('export ', '')) + '\nreturn insertClipboardOffer;')(
    key => key, { success: key => notices.push(['success', key]), error: key => notices.push(['error', key]) });
  const board = {
    count: 14, reads: 0,
    getChangeCount() { return this.count; },
    getData() { this.reads++; entered.resolve(); return answer.promise; }
  };
  globalThis.r12Board = board;
  t.after(() => { delete globalThis.r12Board; });
  const watcher = new NativeClipboardOfferWatcher();
  watcher.enabled = true;
  const original = watcher.activeOffer = offer(board.count);
  const state = { model, detail: model, board, notices, watcher, original, answer };
  state.tap = () => insert(watcher, () => state.detail);
  state.start = async () => {
    state.done = state.tap();
    await waitForRequest(entered.promise, state.done);
  };
  return state;
}

function assertRetained(f) {
  assert.equal(f.watcher.activeOffer, f.original, 'a refused insertion keeps the offer for explicit retry');
  assert.equal(f.watcher.busy, false);
  assert.equal(f.notices.some(([kind]) => kind === 'success'), false);
}

test('R12 switching the live detail model during consent cannot write into either editor', async t => {
  const f = await fixture(t);
  f.model.updateDraft('original');
  const other = await client(t);
  other.updateDraft('newer');
  assert.equal(other.composerPlacementTarget(), f.model.composerPlacementTarget());
  await f.start();
  f.detail = other;
  f.answer.resolve(payload('private excerpt'));
  await f.done;
  assert.deepEqual([f.model.draft, other.draft], ['original', 'newer']);
  assertRetained(f);
});

test('R12 changing chats in the same model while awaiting the clipboard cannot cross drafts', async t => {
  const f = await fixture(t), store = new ChatDraftStore(f.model.local);
  const a = f.model.target();
  f.model.updateDraft('keep A');
  await f.start();
  await f.model.select(chat('chat-b'), false);
  f.model.updateDraft('keep B');
  f.answer.resolve(payload('only for A'));
  await f.done;
  await f.model.persistDraft();
  assert.deepEqual([(await store.read(a)).text, (await store.read(f.model.target())).text], ['keep A', 'keep B']);
  assertRetained(f);
});

test('R12 an in-progress destination draft load leaves a retryable offer', async t => {
  const f = await fixture(t);
  await f.start();
  const entered = Promise.withResolvers(), release = Promise.withResolvers();
  const b = chat('chat-b'), key = 'draft:' + f.model.target(b);
  const get = f.model.local.get.bind(f.model.local);
  f.model.local.get = async k => {
    if (k === key) { entered.resolve(); await release.promise; }
    return get(k);
  };
  const loading = f.model.select(b, false);
  try {
    await waitForRequest(entered.promise, loading);
    assert.equal(f.model.draftLoading, true);
    f.answer.resolve(payload('excerpt'));
    await f.done;
    assertRetained(f);
  } finally {
    release.resolve();
    await loading;
  }
  assert.equal(f.model.draft, '');
  await f.tap();
  assert.equal(f.model.draft, 'excerpt');
  assert.equal(f.watcher.activeOffer, undefined);
  assert.equal(f.board.reads, 2, 'retry requires a second explicit tap');
});

test('R12 an A to B to A selection cannot reuse the original insert consent', async t => {
  const f = await fixture(t);
  const initial = f.model.composerPlacementTarget();
  const original = f.model.selected;
  await f.start();
  await f.model.select(chat('chat-b'), false);
  await f.model.select(original, false);
  assert.notEqual(f.model.composerPlacementTarget(), initial);
  f.answer.resolve(payload('late'));
  await f.done;
  assert.equal(f.model.draft, '');
  assertRetained(f);
});

test('R12 the same draft text after a newer edit still has a different owner revision', async t => {
  const f = await fixture(t);
  f.model.updateDraft('input');
  const revision = f.model.draftRevision;
  await f.start();
  f.model.updateDraft('replacement');
  f.model.updateDraft('input');
  assert.notEqual(f.model.draftRevision, revision);
  f.answer.resolve(payload('late'));
  await f.done;
  assert.equal(f.model.draft, 'input');
  assertRetained(f);
});

test('R12 a newly read-only chat rejects the pending insert and later taps without system reads', async t => {
  const f = await fixture(t);
  await f.start();
  const row = chat('chat-a');
  row.raw = JSON.stringify({ capabilities: { read: true, send: false }, read_only: true });
  f.model.selected = row;
  assert.equal(f.model.canCompose(), false);
  f.answer.resolve(payload('not editable'));
  await f.done;
  assert.equal(f.model.draft, '');
  await f.tap();
  assert.equal(f.board.reads, 1);
  assertRetained(f);
});

test('R12 an oversized paste leaves the same offer available and does not schedule a successful edit', async t => {
  const f = await fixture(t);
  f.model.updateDraft('keep');
  const revision = f.model.draftRevision;
  await f.start();
  f.answer.resolve(payload('x'.repeat(100001)));
  await f.done;
  assert.equal(f.model.draft, 'keep');
  assert.equal(f.model.draftRevision, revision);
  assert.deepEqual(f.notices, [['error', 'chat_attachment_text_too_large']]);
  assertRetained(f);
});

test('R12 a failed system read is retryable without replacing the draft or issuing another implicit read', async t => {
  const f = await fixture(t);
  await f.start();
  f.answer.reject(new Error('read interrupted'));
  await f.done;
  assert.equal(f.model.draft, '');
  assert.equal(f.board.reads, 1);
  assertRetained(f);
  f.board.getData = async () => { f.board.reads++; return payload('try again'); };
  await f.tap();
  assert.equal(f.model.draft, 'try again');
  assert.equal(f.board.reads, 2);
  assert.equal(f.watcher.activeOffer, undefined);
  assert.equal(f.notices.filter(([kind]) => kind === 'success').length, 1);
});

test('R12 a newer foreground offer survives completion of the older system dialog', async t => {
  const f = await fixture(t);
  await f.start();
  const replacement = offer(++f.board.count);
  f.watcher.activeOffer = replacement;
  f.answer.resolve(payload('changed content'));
  await f.done;
  assert.equal(f.model.draft, '');
  assert.equal(f.watcher.activeOffer, replacement, 'a previous count cannot dismiss the new offer');
  assert.equal(f.watcher.busy, false);
  assert.equal(f.notices.some(([kind]) => kind === 'success'), false);
});

test('R12 consumption follows a successful insertion and never clears an offer published during the edit', async t => {
  const f = await fixture(t);
  const insert = f.model.insertDraftText.bind(f.model);
  const replacement = offer(f.original.changeCount);
  let atCommit;
  f.model.insertDraftText = text => {
    atCommit = f.watcher.activeOffer;
    insert(text);
    f.watcher.activeOffer = replacement;
  };
  await f.start();
  await f.tap();
  assert.equal(f.board.reads, 1, 'concurrent taps must share one in-flight system read');
  f.answer.resolve(payload('approved'));
  await f.done;
  assert.equal(atCommit, f.original, 'consumption must follow actual editor acceptance');
  assert.equal(f.model.draft, 'approved');
  assert.notEqual(f.model.draftRevision, '');
  assert.equal(f.watcher.activeOffer, replacement);
  assert.deepEqual(f.notices, [['success', 'clipboard_offer_inserted_toast']]);
});

test('R12 closing the foreground editor while consent is open must not mutate a hidden draft', async t => {
  const f = await fixture(t);
  f.model.foreground = true;
  f.model.chatVisible = true;
  assert.equal(f.model.isForegroundChat(), true);
  await f.start();
  const cleanup = [];
  f.model.hideConversation(false, cleanup);
  await Promise.all(cleanup);
  assert.equal(f.model.isForegroundChat(), false);
  f.answer.resolve(payload('late'));
  await f.done;
  assert.equal(f.model.draft, '');
  assertRetained(f);
});

test('R12 a clipboard change between text extraction and editor commit invalidates the old version', async t => {
  const f = await fixture(t);
  await f.start();
  f.answer.resolve({
    getPrimaryMimeType: () => 'text/plain',
    getPrimaryText() { f.board.count++; return 'stale'; }
  });
  await f.done;
  assert.equal(f.model.draft, '');
  assert.equal(f.watcher.activeOffer, undefined, 'an invalidated clipboard version is no longer actionable');
  assert.equal(f.notices.some(([kind]) => kind === 'success'), false);
});

test('R12 dismissVersion fences an in-flight onForeground detectPatterns from resurrecting the offer', async t => {
  const f = await fixture(t);
  const entered = Promise.withResolvers(), release = Promise.withResolvers();
  f.board.detectPatterns = async () => {
    entered.resolve();
    return release.promise;
  };
  f.watcher.seenChangeCount = f.board.count - 1;
  f.watcher.away = true;
  f.watcher.loaded = true;
  const fg = f.watcher.onForeground(undefined, f.model);
  await waitForRequest(entered.promise, fg);
  f.watcher.dismissVersion(f.original, f.board.count);
  assert.equal(f.watcher.activeOffer, undefined);
  release.resolve([0]);
  await fg;
  assert.equal(f.watcher.activeOffer, undefined, 'in-flight onForeground must not resurrect a dismissed offer');
});
