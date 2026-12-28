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

const savedPromptsCore = await import('../entry/src/main/ets/core/SavedPrompts.ts');

function compileSheet(storeResolver, toastSpy, hapticSpy) {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/SavedPromptsSheet.ets', import.meta.url),
    'utf8'
  );
  const header = 'export struct SavedPromptsSheet {';
  const start = raw.indexOf(header);
  const stop = raw.indexOf('  @Builder promptMenu(', start);
  assert.ok(start > 0 && stop > start);
  const body = raw
    .slice(start + header.length, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  class TextInputController { stopEditing() {} }
  const env = {
    ...savedPromptsCore,
    TextInputController,
    savedPromptsFor: storeResolver,
    Colors: { danger: '#f00' },
    nativeEnvironment: { isCompactSlab: false, dark: false },
    toastCenter: toastSpy,
    Haptics: hapticSpy,
    tr: (k) => k
  };
  const js = stripTypeScriptTypes(`class Subject {${body}\n}`, { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), `${js}\nreturn Subject;`)(...Object.values(env));
  return { Cls, raw };
}

function createHarness(storeOps) {
  const toasts = [];
  const haptics = [];
  const dialogs = [];
  const stores = new Map();

  function getStore(model) {
    const id = model.profile.id;
    if (!stores.has(id)) {
      stores.set(id, {
        hub: id,
        prompts: [],
        error: '',
        state: 'ready',
        mode: 'hub',
        configureCalls: 0,
        configure(m) { this.configureCalls++; return storeOps.configure?.(this, m); },
        promptsFor() { return this.prompts; },
        refresh(m) { return storeOps.refresh(this, m); },
        save(m, eid, name, text) { return storeOps.save(this, m, eid, name, text); },
        remove(m, pid) { return storeOps.remove(this, m, pid); },
        insertIntoDraft() { return true; }
      });
    }
    return stores.get(id);
  }

  const toastSpy = { error: (m) => toasts.push({ kind: 'error', m }) };
  const hapticSpy = {
    error: () => haptics.push('error'),
    attention: () => haptics.push('attention')
  };
  const { Cls } = compileSheet(getStore, toastSpy, hapticSpy);

  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-a', manager: 'mgr-1' },
    isChat: () => true,
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    reconnect() { gen++; },
    switchHub(nextHub) {
      gen++;
      scope = `${nextHub}:mgr-1`;
      model.profile = { id: nextHub, manager: 'mgr-1' };
    }
  };

  const sheet = new Cls();
  sheet.model = model;
  sheet.leadingMark = 'navigationClose';
  sheet.canInsertToChat = false;
  sheet.onInsertPrompt = () => {};
  sheet.onClose = () => {};
  sheet.getUIContext = () => ({
    showAlertDialog(opts) { dialogs.push(opts); }
  });
  return { model, sheet, getStore, toasts, haptics, dialogs };
}

test('Hub switch closes open editor, wipes draft state, and fences in-flight submitEditor() and confirmDelete()', async () => {
  const saves = [];
  const removes = [];
  const { model, sheet, dialogs } = createHarness({
    refresh: async () => {},
    save: (st, _m, eid, name, text) => {
      const d = deferred();
      saves.push({ hub: st.hub, eid, name, text, deferred: d });
      return d.promise;
    },
    remove: async (st, _m, pid) => {
      removes.push({ hub: st.hub, pid });
    }
  });

  sheet.aboutToAppear();

  // Open delete confirmation dialog for prompt 'p1' on Hub A.
  sheet.confirmDelete({ id: 'p1', name: 'deploy', text: 'run' });
  assert.equal(dialogs.length, 1);

  // Open editor on Hub A and start saving a Hub A draft.
  sheet.openEditor({ id: 'p2', name: 'hub_a_cmd', text: 'secret hub-a prompt' });
  assert.equal(sheet.editing, true);
  void sheet.submitEditor();
  assert.equal(sheet.saving, true);
  assert.equal(saves.length, 1);

  // Switch to Hub B while Hub A save is in flight and Hub A delete dialog is still open!
  model.switchHub('hub-b');
  sheet.onModelChanged();
  assert.equal(sheet.editing, false, 'Hub switch must close Hub A editor');
  assert.equal(sheet.draftName, '', 'Hub switch must wipe Hub A draftName');
  assert.equal(sheet.draftText, '', 'Hub switch must wipe Hub A draftText');
  assert.equal(sheet.saving, false, 'Hub switch must reset saving immediately');

  // Confirming the stale Hub A delete dialog must NOT delete 'p1' on Hub B!
  dialogs[0].secondaryButton.action();
  assert.equal(removes.length, 0, 'stale Hub A delete dialog must not remove prompt on Hub B');

  // Open editor on Hub B, then let Hub A's stale save resolve ok=true: must NOT close Hub B's editor!
  sheet.openEditor();
  sheet.draftName = 'hub_b_new';
  sheet.draftText = 'hub b content';
  saves[0].deferred.resolve(true);
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.editing, true, 'stale Hub A submitEditor completion must not close Hub B editor');
  assert.equal(sheet.draftName, 'hub_b_new', 'stale Hub A submitEditor completion must not wipe Hub B draft');
  sheet.aboutToDisappear();
});

test('saveTemplateCopy() prevents duplicate concurrent saves on rapid double-tap and fences late cross-Hub error toasts', async () => {
  const saves = [];
  const { model, sheet, getStore, toasts } = createHarness({
    refresh: async () => {},
    save: (st, _m, eid, name, text) => {
      const d = deferred();
      saves.push({ hub: st.hub, eid, name, text, deferred: d });
      return d.promise;
    },
    remove: async () => {}
  });

  sheet.aboutToAppear();
  const tpl = savedPromptsCore.BUILT_IN_QUICK_TEMPLATES[0];

  // Double-tap Save Copy on the same template while first save is in flight.
  void sheet.saveTemplateCopy(tpl);
  void sheet.saveTemplateCopy(tpl);
  assert.equal(saves.length, 1, 'rapid double-tap on saveTemplateCopy must not send duplicate saves');

  // Switch to Hub B, then reject Hub A's template save: must NOT emit error toast under Hub B!
  model.switchHub('hub-b');
  sheet.onModelChanged();
  getStore(model).error = 'hub_b_unrelated_error';
  saves[0].deferred.resolve(false);
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(toasts.length, 0, 'stale Hub A saveTemplateCopy failure must not toast under Hub B');
  sheet.aboutToDisappear();
});

test('handlePullRefresh() fences pullRefreshing across overlapping refreshes and unmount', async () => {
  const refreshes = [];
  const { sheet } = createHarness({
    refresh: (st) => {
      const d = deferred();
      refreshes.push({ hub: st.hub, deferred: d });
      return d.promise;
    },
    save: async () => true,
    remove: async () => {}
  });

  sheet.aboutToAppear();
  // refreshes[0] is initial appear refresh; trigger two overlapping pull refreshes.
  const p1 = sheet.handlePullRefresh();
  const p2 = sheet.handlePullRefresh();
  assert.equal(sheet.pullRefreshing, true);
  assert.equal(refreshes.length, 3);

  // Older pull refresh settles first: pullRefreshing must remain true until newer settles!
  refreshes[1].deferred.resolve();
  await p1;
  assert.equal(sheet.pullRefreshing, true, 'older pull refresh must not clear pullRefreshing while newer refresh is active');

  refreshes[2].deferred.resolve();
  await p2;
  assert.equal(sheet.pullRefreshing, false);
  sheet.aboutToDisappear();
});

test('seeded interleaving: 50 seeds of editor submits, template saves, delete dialogs, pull refreshes, Hub switches, and unmount maintain invariants', async () => {
  const tpl = savedPromptsCore.BUILT_IN_QUICK_TEMPLATES[0];
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pendingSaves = [];
    const pendingRefreshes = [];
    const badRemoves = [];
    const { model, sheet, dialogs, toasts } = createHarness({
      refresh: (st) => {
        const d = deferred();
        pendingRefreshes.push({ hub: st.hub, deferred: d });
        return d.promise;
      },
      save: (st, _m, eid, name, text) => {
        const d = deferred();
        pendingSaves.push({ hub: st.hub, eid, name, text, deferred: d });
        return d.promise;
      },
      remove: async (st, _m, pid) => {
        if (!pid.startsWith(st.hub + ':')) {
          badRemoves.push({ hub: st.hub, pid });
        }
      }
    });

    sheet.aboutToAppear();
    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.16) {
        model.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b');
        sheet.onModelChanged();
      } else if (r < 0.24) {
        model.reconnect();
      } else if (r < 0.34) {
        sheet.openEditor();
        sheet.draftName = `cmd_${step}`;
        sheet.draftText = `body_${model.profile.id}`;
      } else if (r < 0.44 && sheet.editing) {
        void sheet.submitEditor();
      } else if (r < 0.54) {
        void sheet.saveTemplateCopy(tpl);
      } else if (r < 0.62) {
        sheet.confirmDelete({ id: `${model.profile.id}:p1`, name: 'p1', text: 't' });
      } else if (r < 0.70 && dialogs.length > 0) {
        const dlg = dialogs.splice(Math.floor(rng() * dialogs.length), 1)[0];
        if (rng() < 0.7) dlg.secondaryButton.action();
        else dlg.primaryButton.action();
      } else if (r < 0.78) {
        void sheet.handlePullRefresh();
      } else if (r < 0.90 && pendingSaves.length > 0) {
        const item = pendingSaves.splice(Math.floor(rng() * pendingSaves.length), 1)[0];
        item.deferred.resolve(rng() < 0.7);
      } else if (pendingRefreshes.length > 0) {
        const item = pendingRefreshes.splice(Math.floor(rng() * pendingRefreshes.length), 1)[0];
        item.deferred.resolve();
      }
      await new Promise((r) => setImmediate(r));
    }

    while (pendingSaves.length > 0) pendingSaves.shift().deferred.resolve(false);
    while (pendingRefreshes.length > 0) pendingRefreshes.shift().deferred.resolve();
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));

    assert.equal(badRemoves.length, 0, `seed=${seed}: cross-Hub delete leaked: ${JSON.stringify(badRemoves)}`);
    assert.equal(sheet.saving, false, `seed=${seed}: saving deadlocked true`);
    assert.equal(sheet.pullRefreshing, false, `seed=${seed}: pullRefreshing deadlocked true`);

    const toastsBeforeUnmount = toasts.length;
    sheet.aboutToDisappear();
    for (const dlg of dialogs) dlg.secondaryButton.action();
    await new Promise((r) => setImmediate(r));
    assert.equal(badRemoves.length, 0, `seed=${seed}: post-unmount dialog triggered delete`);
    assert.equal(toasts.length, toastsBeforeUnmount, `seed=${seed}: post-unmount emitted toast`);
  }
});
