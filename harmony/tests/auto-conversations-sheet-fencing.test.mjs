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

registerHooks({
  resolve(spec, ctx, next) {
    if (ctx.parentURL?.includes('/entry/src/main/ets/')) {
      if (spec.startsWith('.')) return resolveArkTSImport(spec, ctx.parentURL);
    }
    return next(spec, ctx);
  },
  load(url, ctx, next) {
    if ((url.endsWith('.ets') || url.endsWith('.ts')) && url.includes('/entry/src/main/ets/')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\b|@Trace\b/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, ctx);
  }
});

const autoCore = await import('../entry/src/main/ets/core/AutoConversations.ts');
const { Wire } = await import('../entry/src/main/ets/models/Wire.ets');

function compileSheet(actionsFactory, toastSpy, hapticSpy) {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/AutoConversationsSheet.ets', import.meta.url),
    'utf8'
  );
  const helperStart = raw.indexOf('interface BoundAutoConversation');
  const compIdx = raw.indexOf('@ComponentV2', helperStart);
  const header = 'export struct AutoConversationsSheet {';
  const start = raw.indexOf(header, compIdx);
  const stop = raw.indexOf('  private filterChipSymbol(', start);
  assert.ok(helperStart > 0 && compIdx > helperStart && start > compIdx && stop > start);

  const helpers = raw.slice(helperStart, compIdx);
  const body = raw
    .slice(start + header.length, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  class ChatActionTarget {
    constructor(model, row) { this.model = model; this.row = row; }
  }
  const env = {
    ...autoCore,
    ArrayDataSource: class ArrayDataSource {
      constructor() { this.items = []; }
      replaceAll(next) { this.items = Array.isArray(next) ? next.slice() : []; }
    },
    Wire,
    AllChatActions: actionsFactory,
    ChatActionTarget,
    segment: encodeURIComponent,
    sidebarConversationTitle: (r) => r.title,
    assistantChatState: () => 'idle',
    phoneWhenText: () => '',
    Tokens: { isCompactWidth: () => false },
    nativeEnvironment: { isCompactSlab: false, dark: false },
    i18n: { System: { getSystemLanguage: () => 'en' } },
    toastCenter: toastSpy,
    Haptics: hapticSpy,
    tr: (k) => k,
    trError: (k) => k
  };
  const js = stripTypeScriptTypes(`${helpers}\nclass Subject {${body}\n}`, { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), `${js}\nreturn Subject;`)(...Object.values(env));
  return { Cls, raw };
}

function makeRow(id, machine = 'm1') {
  return {
    id,
    session: id,
    machine,
    group: 'hub-a',
    manager: 'mgr-1',
    title: `Chat ${id}`,
    state: 'idle',
    detail: '',
    key: () => `${machine}/${id}`,
    data: () => ({ id, origin: 'auto' })
  };
}

function createHarness(actionHandlers) {
  const toasts = [];
  const dismissedActions = [];
  const haptics = [];
  const bindCalls = [];
  let closeCalls = 0;

  const toastSpy = {
    success: (m, label, action) => toasts.push({ kind: 'success', m, label, action }),
    error: (m) => toasts.push({ kind: 'error', m }),
    dismissAction: (action) => dismissedActions.push(action)
  };
  const hapticSpy = {
    success: () => haptics.push('success'),
    error: () => haptics.push('error'),
    selection: () => haptics.push('selection'),
    tap: () => haptics.push('tap')
  };

  class FakeAllChatActions {
    constructor() {
      this.pending = [];
      this.undo = undefined;
      this.notice = '';
      this.failure = false;
      this.detail = '';
      this.closed = false;
    }
    bind(model) { this.closed = false; bindCalls.push(model.scope()); }
    close() { this.closed = true; this.undo = undefined; closeCalls++; }
    isPinnedConversation() { return false; }
    canChangeChat() { return !this.closed; }
    archive(target) { return actionHandlers.archive(this, target); }
    undoEntry(entry) { return actionHandlers.undoEntry(this, entry); }
    pinConversation(target) { return actionHandlers.pinConversation(this, target); }
  }

  const { Cls, raw } = compileSheet(FakeAllChatActions, toastSpy, hapticSpy);

  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const model = {
    connected: true,
    demo: false,
    language: 'en',
    mainId: 'main-a',
    mainMachineId: 'm1',
    profile: { id: 'hub-a', manager: 'mgr-1' },
    conversations: [makeRow('c1'), makeRow('c2')],
    sidebarConfig: '{}',
    features: [],
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    operationBlocked: () => false,
    reconnect() { gen++; },
    switchHub(nextHub) {
      gen++;
      scope = `${nextHub}:mgr-1`;
      model.profile = { id: nextHub, manager: 'mgr-1' };
    }
  };

  const historyRefreshes = [];
  const sheet = new Cls();
  sheet.model = model;
  sheet.showDirectionBadges = false;
  sheet.history = {
    revision: 0,
    known: () => ({ taskSessionIds: () => [] }),
    refresh: async (m) => { historyRefreshes.push(m.scope()); }
  };
  sheet.initialFilter = 'all';
  sheet.onOpen = () => {};
  sheet.onClose = () => {};
  return {
    model,
    sheet,
    toasts,
    dismissedActions,
    haptics,
    bindCalls,
    historyRefreshes,
    getCloseCalls: () => closeCalls,
    raw
  };
}

test('aboutToDisappear() suppresses late archiveRow()/runChatAction() toasts and blocks post-unmount monitor re-binds', async (t) => {
  const archiveDef = deferred();
  const pinDef = deferred();
  let undoCalledOnClosed = 0;

  const { model, sheet, toasts, haptics, bindCalls, raw } = createHarness({
    archive: (actions) => archiveDef.promise.then((entry) => {
      actions.undo = entry;
      actions.notice = 'phone_chat_archived';
      actions.failure = false;
      return entry;
    }),
    undoEntry: async (actions) => {
      if (actions.closed) undoCalledOnClosed++;
      return { current: true, succeeded: true };
    },
    pinConversation: (actions) => pinDef.promise.then((ok) => {
      actions.notice = 'phone_chat_pinned';
      actions.failure = false;
      return ok;
    })
  });
  t.after(() => sheet.aboutToDisappear());

  assert.doesNotMatch(
    raw,
    /@Monitor\([^)]*'model\.connectionGeneration'/,
    'AutoConversationsSheet must not monitor method model.connectionGeneration'
  );

  sheet.aboutToAppear();
  const row1 = model.conversations[0];
  const row2 = model.conversations[1];

  const archPromise = sheet.archiveRow(row1);
  const pinPromise = sheet.runChatAction(() => sheet.actions.pinConversation(sheet.targetOf(row2)));

  // User taps a chat and closes the sheet while archive & pin are in flight!
  sheet.aboutToDisappear();
  const bindsAtUnmount = bindCalls.length;

  // Late conversations update after unmount must NOT re-bind closed AllChatActions!
  sheet.onConversationsUpdated();
  sheet.onModelReset();
  assert.equal(bindCalls.length, bindsAtUnmount, 'monitors after unmount must not re-bind closed AllChatActions');

  // Now the in-flight archive & pin finish after unmount!
  archiveDef.resolve({ id: 'undo-1' });
  pinDef.resolve(true);
  await archPromise;
  await pinPromise;

  assert.equal(toasts.length, 0, 'unmounted sheet must not emit leaked Undo toast or pin toast');
  assert.equal(haptics.length, 0, 'unmounted sheet must not emit late haptics after unmount');
  assert.equal(undoCalledOnClosed, 0);
});

test('archiveRow() dismisses prior archiveUndoAction before replacing and fences undoAction against unmount/Hub switch', async (t) => {
  let seq = 0;
  let undoExecutions = 0;
  const { model, sheet, toasts, dismissedActions } = createHarness({
    archive: async (actions) => {
      const entry = { id: `undo-${++seq}` };
      actions.undo = entry;
      actions.notice = 'phone_chat_archived';
      actions.failure = false;
      return entry;
    },
    undoEntry: async () => {
      undoExecutions++;
      return { current: true, succeeded: true };
    },
    pinConversation: async () => true
  });
  t.after(() => sheet.aboutToDisappear());

  sheet.aboutToAppear();
  await sheet.archiveRow(model.conversations[0]);
  assert.equal(toasts.length, 1);
  const firstUndo = toasts[0].action;
  assert.equal(typeof firstUndo, 'function');

  // Second archive completes before onUndoChanged dismisses the first toast -> must dismiss firstUndo explicitly!
  await sheet.archiveRow(model.conversations[1]);
  assert.equal(toasts.length, 2);
  assert.ok(dismissedActions.includes(firstUndo), 'replacing archiveUndoAction must dismiss the prior toast action');

  // Unmount (or switch Hub) and click the second toast's Undo callback -> must fail closed!
  const secondUndo = toasts[1].action;
  sheet.aboutToDisappear();
  secondUndo();
  await new Promise((r) => setImmediate(r));
  assert.equal(undoExecutions, 0, 'clicking stale undoAction after unmount must not call undoEntry on closed actions');
});

test('seeded interleaving: 50 seeds of archiveRow, runChatAction, undo clicks, Hub switches, reconnects, and unmount maintain invariants', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pendingArchives = [];
    const pendingPins = [];
    let closedUndos = 0;
    let idSeq = 0;

    const { model, sheet, toasts } = createHarness({
      archive: (actions) => {
        const d = deferred();
        pendingArchives.push({ actions, deferred: d });
        return d.promise;
      },
      undoEntry: async (actions) => {
        if (actions.closed) closedUndos++;
        return { current: !actions.closed, succeeded: !actions.closed };
      },
      pinConversation: (actions) => {
        const d = deferred();
        pendingPins.push({ actions, deferred: d });
        return d.promise;
      }
    });

    sheet.aboutToAppear();
    try {
      for (let step = 0; step < 25; step++) {
        const r = rng();
        if (r < 0.16) {
          model.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b');
          sheet.onModelReset();
        } else if (r < 0.26) {
          model.reconnect();
        } else if (r < 0.42) {
          void sheet.archiveRow(model.conversations[rng() < 0.5 ? 0 : 1]);
        } else if (r < 0.54) {
          void sheet.runChatAction(() => sheet.actions.pinConversation(sheet.targetOf(model.conversations[0])));
        } else if (r < 0.64 && toasts.length > 0) {
          const item = toasts[Math.floor(rng() * toasts.length)];
          if (typeof item.action === 'function') item.action();
        } else if (r < 0.82 && pendingArchives.length > 0) {
          const p = pendingArchives.splice(Math.floor(rng() * pendingArchives.length), 1)[0];
          const entry = { id: `u-${++idSeq}` };
          p.actions.undo = entry;
          p.actions.notice = 'phone_chat_archived';
          p.actions.failure = false;
          p.deferred.resolve(entry);
        } else if (pendingPins.length > 0) {
          const p = pendingPins.splice(Math.floor(rng() * pendingPins.length), 1)[0];
          p.actions.notice = 'phone_chat_pinned';
          p.actions.failure = false;
          p.deferred.resolve(true);
        }
        await new Promise((r) => setImmediate(r));
      }
    } finally {
      sheet.aboutToDisappear();
    }

    const toastsAtUnmount = toasts.length;
    while (pendingArchives.length > 0) {
      const p = pendingArchives.shift();
      const entry = { id: `late-${++idSeq}` };
      p.actions.undo = entry;
      p.actions.notice = 'phone_chat_archived';
      p.actions.failure = false;
      p.deferred.resolve(entry);
    }
    while (pendingPins.length > 0) {
      pendingPins.shift().deferred.resolve(true);
    }
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));

    for (const t of toasts) {
      if (typeof t.action === 'function') t.action();
    }
    await new Promise((r) => setImmediate(r));

    assert.equal(toasts.length, toastsAtUnmount, `seed=${seed}: post-unmount settlement emitted leaked toast`);
    assert.equal(closedUndos, 0, `seed=${seed}: undo executed on closed AllChatActions`);
    assert.equal(sheet.busyKeys.length, 0, `seed=${seed}: busyKeys leaked after unmount`);
  }
});
