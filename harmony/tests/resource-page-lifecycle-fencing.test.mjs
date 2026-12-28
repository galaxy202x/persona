import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function tick() {
  return new Promise((resolve) => setTimeout(resolve, 0));
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

const pagePath = new URL('../entry/src/main/ets/components/ResourcePage.ets', import.meta.url);

function createHarness() {
  const source = readFileSync(pagePath, 'utf8');
  const start = source.indexOf('export struct ResourcePage');
  const end = source.indexOf('  @Builder editor()');
  assert.ok(start >= 0 && end > start, 'Failed to extract ResourcePage logic');
  const body = source
    .slice(start, end)
    .replace('export struct ResourcePage', 'class Page')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const saveCalls = [];
  const knowledgeCalls = [];
  const replyCalls = [];
  const deleteCalls = [];
  const dialogs = [];
  const haptics = [];

  class ResourceRow {
    constructor(id = '', title = '', kind = 'todo', detail = '') {
      this.id = id;
      this.title = title;
      this.kind = kind;
      this.detail = detail;
      this.manager = '';
    }
    key() { return `${this.kind}:${this.id}`; }
    data() { return { sender: 'alice@example.com', account_name: 'work' }; }
  }

  const Wire = {
    text(rec, key, fallback = '') { return (rec && typeof rec[key] === 'string') ? rec[key] : fallback; },
    object(rec, key) { return (rec && typeof rec[key] === 'object' && rec[key]) ? rec[key] : {}; },
    strings(rec, key) { return (rec && Array.isArray(rec[key])) ? rec[key] : []; }
  };

  const Haptics = {
    tap: () => haptics.push('tap'),
    success: () => haptics.push('success'),
    attention: () => haptics.push('attention')
  };
  const tr = (k) => k;
  const nativeEnvironment = { dark: false, fontScale: 1, isCompactSlab: false };
  const Tokens = { isCompactWidth: () => false };
  const workspaceGridColumns = () => 1;
  const workspaceGridGutter = () => 8;
  const workspaceHorizontalPadding = () => 16;
  const reconcileBoundRows = (_prev, rows) => rows.map((value) => ({ key: value.key(), value }));

  const Page = new Function(
    'ResourceRow',
    'Wire',
    'Haptics',
    'tr',
    'nativeEnvironment',
    'Tokens',
    'workspaceGridColumns',
    'workspaceGridGutter',
    'workspaceHorizontalPadding',
    'reconcileBoundRows',
    stripTypeScriptTypes(body + '\n}', { mode: 'transform' }) + '\nreturn Page;'
  )(
    ResourceRow,
    Wire,
    Haptics,
    tr,
    nativeEnvironment,
    Tokens,
    workspaceGridColumns,
    workspaceGridGutter,
    workspaceHorizontalPadding,
    reconcileBoundRows
  );

  let gen = 1;
  let scope = 'hubA:mgrA';
  const rowA = new ResourceRow('row-A', 'Item A', 'todo', 'Detail A');
  const rowB = new ResourceRow('row-B', 'Item B', 'todo', 'Detail B');
  const inboxA = new ResourceRow('inb-A', 'Inbox A', 'inbox', 'Mail A');
  const inboxB = new ResourceRow('inb-B', 'Inbox B', 'inbox', 'Mail B');

  const model = {
    connected: true,
    profile: { id: 'hubA', manager: 'mgrA', name: 'Hub A' },
    selected: rowA,
    resourceRows: [rowA, rowB],
    scope() { return scope; },
    connectionGeneration() { return gen; },
    owns(g, s) { return this.connected && g === gen && s === scope; },
    switchScope(nextScope) {
      scope = nextScope;
      gen++;
      this.profile = { id: nextScope.split(':')[0], manager: nextScope.split(':')[1] || '', name: nextScope };
    },
    saveResource(row, title, content) {
      const d = deferred();
      saveCalls.push({ row, title, content, deferred: d });
      return d.promise;
    },
    saveKnowledge(row, tag, importance) {
      const d = deferred();
      knowledgeCalls.push({ row, tag, importance, deferred: d });
      return d.promise;
    },
    replyTo(row, text) {
      const d = deferred();
      replyCalls.push({ row, text, deferred: d });
      return d.promise;
    },
    deleteResource(row) {
      const d = deferred();
      deleteCalls.push({ row, deferred: d });
      return d.promise;
    }
  };

  const page = new Page();
  page.model = model;
  page.kind = 'todo';
  page.list = false;
  page.getUIContext = () => ({
    showAlertDialog(opts) { dialogs.push(opts); }
  });

  return {
    page,
    model,
    rowA,
    rowB,
    inboxA,
    inboxB,
    saveCalls,
    knowledgeCalls,
    replyCalls,
    deleteCalls,
    dialogs,
    haptics
  };
}

test('ResourcePage prevents duplicate save(), fences editor close across Hub/item switches, and resets reply draft on selection change', async () => {
  const h = createHarness();
  h.page.aboutToAppear();

  // Open new todo editor and double-tap save() -> must dispatch only ONCE
  h.page.edit();
  h.page.title = 'Buy milk';
  const p1 = h.page.save();
  const p2 = h.page.save();
  await tick();
  assert.equal(h.saveCalls.length, 1, 'rapid double-tap save() must not create duplicate resources');

  // Switch Hub/selection while save is in flight, then open a brand new editor
  h.model.switchScope('hubB:mgrB');
  if (typeof h.page.contextChanged === 'function') h.page.contextChanged();
  assert.equal(h.page.editing, false, 'Hub switch must dismiss stale editor');
  h.page.edit();
  h.page.title = 'Hub B Todo';
  assert.equal(h.page.editing, true);

  // Stale Hub A save resolves true -> must NOT close Hub B's editor!
  h.saveCalls[0].deferred.resolve(true);
  await Promise.all([p1, p2]);
  await tick();
  assert.equal(h.page.editing, true, 'stale Hub A save completion must not close Hub B editor');

  // Switching inbox items must clear the reply draft so item A text never leaks into item B
  h.page.kind = 'inbox';
  h.model.selected = h.inboxA;
  if (typeof h.page.contextChanged === 'function') h.page.contextChanged();
  h.page.reply = 'Confidential reply for A';
  h.model.selected = h.inboxB;
  if (typeof h.page.contextChanged === 'function') h.page.contextChanged();
  assert.equal(h.page.reply, '', 'switching inbox item must clear previous reply draft');
});

test('ResourcePage fences confirmDelete() and confirmReply() against Hub switches, selection switches, duplicate sends, and unmount', async () => {
  const h = createHarness();
  h.page.aboutToAppear();

  // Open delete dialog for rowA, then switch selected row to rowB before confirming -> MUST NOT delete rowA!
  h.model.selected = h.rowA;
  h.page.confirmDelete();
  assert.equal(h.dialogs.length, 1);
  h.model.selected = h.rowB;
  if (typeof h.page.contextChanged === 'function') h.page.contextChanged();
  h.dialogs[0].secondaryButton.action();
  await tick();
  assert.equal(h.deleteCalls.length, 0, 'stale delete dialog after switching selected row must not delete rowA');

  // Open delete dialog on rowB, then unmount -> confirming stale dialog must NOT delete rowB!
  h.page.confirmDelete();
  assert.equal(h.dialogs.length, 2);
  if (typeof h.page.aboutToDisappear === 'function') h.page.aboutToDisappear();
  h.dialogs[1].secondaryButton.action();
  await tick();
  assert.equal(h.deleteCalls.length, 0, 'stale delete dialog after unmount must not delete rowB');

  // Remount on inboxA, test confirmReply fencing against rapid double-click and rejection
  const h2 = createHarness();
  h2.page.kind = 'inbox';
  h2.model.selected = h2.inboxA;
  h2.page.aboutToAppear();
  h2.page.reply = 'Hello A';
  h2.page.confirmReply();
  h2.page.confirmReply();
  assert.equal(h2.dialogs.length, 1, 'rapid confirmReply must not stack AlertDialogs');
  h2.dialogs[0].secondaryButton.action();
  await tick();
  assert.equal(h2.replyCalls.length, 1);

  // Switch to inboxB with identical draft text while replyA is still in flight -> replyA completing must NOT clear inboxB's draft!
  h2.model.selected = h2.inboxB;
  if (typeof h2.page.contextChanged === 'function') h2.page.contextChanged();
  h2.page.reply = 'Hello A';
  h2.replyCalls[0].deferred.resolve(true);
  await tick();
  assert.equal(h2.page.reply, 'Hello A', 'stale reply completion from inboxA must not clear inboxB draft');
});

test('seeded interleaving: 50 seeds of edits, saves, deletes, replies, Hub/selection switches, and unmount keep zero busy deadlocks and zero post-unmount writes', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const h = createHarness();
    h.page.aboutToAppear();
    let mounted = true;

    for (let step = 0; step < 32; step++) {
      const r = rng();
      if (r < 0.16 && mounted) {
        h.page.edit(rng() < 0.5 ? undefined : h.model.selected);
        h.page.title = `Title-${step}`;
        void h.page.save();
      } else if (r < 0.28 && mounted) {
        h.page.confirmDelete();
      } else if (r < 0.40 && mounted) {
        h.page.kind = 'inbox';
        h.page.reply = `Reply-${step}`;
        h.page.confirmReply();
      } else if (r < 0.52 && h.dialogs.length > 0) {
        const d = h.dialogs.splice(Math.floor(rng() * h.dialogs.length), 1)[0];
        if (rng() < 0.7) d.secondaryButton.action();
        else d.primaryButton.action();
      } else if (r < 0.64) {
        h.model.selected = [h.rowA, h.rowB, h.inboxA, h.inboxB][Math.floor(rng() * 4)];
        if (typeof h.page.contextChanged === 'function') h.page.contextChanged();
      } else if (r < 0.74) {
        h.model.switchScope(`hub-${Math.floor(rng() * 3)}:mgr`);
        if (typeof h.page.contextChanged === 'function') h.page.contextChanged();
      } else if (r < 0.90) {
        const pools = [h.saveCalls, h.knowledgeCalls, h.replyCalls, h.deleteCalls].filter((a) => a.length > 0);
        if (pools.length > 0) {
          const arr = pools[Math.floor(rng() * pools.length)];
          const call = arr.splice(Math.floor(rng() * arr.length), 1)[0];
          if (rng() < 0.25) call.deferred.reject(new Error('net'));
          else call.deferred.resolve(rng() < 0.8);
        }
      } else if (r >= 0.94 && mounted) {
        mounted = false;
        if (typeof h.page.aboutToDisappear === 'function') h.page.aboutToDisappear();
      }
      await tick();
    }

    for (const arr of [h.saveCalls, h.knowledgeCalls, h.replyCalls, h.deleteCalls]) {
      while (arr.length > 0) arr.shift().deferred.reject(new Error('drain'));
    }
    await tick();
    await tick();

    assert.equal(!!h.page.saving, false, `seed=${seed}: saving deadlocked`);
    assert.equal(!!h.page.deleting, false, `seed=${seed}: deleting deadlocked`);
    assert.equal(!!h.page.replying, false, `seed=${seed}: replying deadlocked`);

    if (mounted && typeof h.page.aboutToDisappear === 'function') h.page.aboutToDisappear();
    const writesBefore = h.saveCalls.length + h.knowledgeCalls.length + h.replyCalls.length + h.deleteCalls.length;
    for (const d of h.dialogs) d.secondaryButton.action();
    await tick();
    assert.equal(
      h.saveCalls.length + h.knowledgeCalls.length + h.replyCalls.length + h.deleteCalls.length,
      writesBefore,
      `seed=${seed}: post-unmount dialog triggered a write`
    );
  }
});
