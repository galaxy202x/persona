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
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if ((url.endsWith('.ts') || url.endsWith('.ets')) && url.includes('/entry/src/main/ets/')) {
      const code = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return {
        format: 'module',
        source: stripTypeScriptTypes(code, { mode: 'transform' }),
        shortCircuit: true
      };
    }
    return next(url, context);
  }
});

const kbCorrections = await import('../entry/src/main/ets/core/KBCorrections.ts');
const wireMod = await import('../entry/src/main/ets/models/Wire.ets');

function compileKBCorrectionsViews() {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/KBCorrectionsViews.ets', import.meta.url),
    'utf8'
  );
  const hapticsCalls = [];
  const toastCalls = [];
  const env = {
    ...kbCorrections,
    ...wireMod,
    Haptics: {
      tap() { hapticsCalls.push('tap'); },
      success() { hapticsCalls.push('success'); },
      error() { hapticsCalls.push('error'); }
    },
    toastCenter: {
      success(msg) { toastCalls.push({ kind: 'success', msg }); },
      error(msg) { toastCalls.push({ kind: 'error', msg }); }
    },
    nativeEnvironment: { isCompactSlab: false },
    tr: (k) => k,
    trError: (k) => k
  };

  function compileStruct(structName, stopMarker) {
    const start = raw.indexOf(`export struct ${structName} {`);
    assert.ok(start >= 0, `struct ${structName} not found`);
    const bodyStart = start + `export struct ${structName} {`.length;
    const stopIdx = raw.indexOf(stopMarker, bodyStart);
    assert.ok(stopIdx > bodyStart, `stop marker ${stopMarker} not found in ${structName}`);
    const body = raw
      .slice(bodyStart, stopIdx)
      .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');
    const js = stripTypeScriptTypes('class Subject {' + body + '\n}', { mode: 'transform' });
    return new Function(...Object.keys(env), 'return ' + js)(...Object.values(env));
  }

  return {
    raw,
    hapticsCalls,
    toastCalls,
    KBConfirmedFactsCard: compileStruct('KBConfirmedFactsCard', '  @Builder editorSheetBuilder()'),
    KBCorrectionsSection: compileStruct('KBCorrectionsSection', '  @Builder unlinkSheetBuilder()'),
    KBTrashSheet: compileStruct('KBTrashSheet', '  build() {')
  };
}

const {
  raw: viewsSource,
  hapticsCalls,
  toastCalls,
  KBConfirmedFactsCard,
  KBCorrectionsSection,
  KBTrashSheet
} = compileKBCorrectionsViews();

function makeWorkspace(overrides = {}) {
  return {
    selected: { path: 'projects', id: 'proj-a', title: 'Project A', key: () => 'projects:proj-a' },
    detail: { meta: { pinned: 'Fact A', aliases: [] }, links: [], removed_links: [] },
    error: '',
    busy: false,
    trashLoading: false,
    trashItems: [],
    canEditFacts: () => true,
    saveFacts: async () => true,
    removeLink: async () => true,
    allowLinkRelationship: async () => true,
    removeAliases: async () => true,
    loadTrash: async () => {},
    restoreTrashedProject: async () => ({ restored: { id: 't1', slug: 'alpha', name: 'Alpha' }, conflict: false, error: '' }),
    relationshipForLink: () => undefined,
    ...overrides
  };
}

test('KBConfirmedFactsCard releases saving on throw and fences completions across selected entity switch and unmount', async () => {
  hapticsCalls.length = 0;

  // 1. Throw from saveFacts must NOT wedge saving=true.
  const wsThrow = makeWorkspace({
    saveFacts: async () => { throw new Error('transport_boom'); }
  });
  const card1 = new KBConfirmedFactsCard();
  card1.workspace = wsThrow;
  if (typeof card1.aboutToAppear === 'function') card1.aboutToAppear();
  card1.openEditor();
  card1.draftText = 'Updated Fact A';
  await assert.doesNotReject(() => card1.saveDraft());
  assert.equal(card1.saving, false, 'saving must not wedge true after saveFacts throws');

  await assert.doesNotReject(() => card1.deleteAllFacts());
  assert.equal(card1.saving, false, 'saving must not wedge true after deleteAllFacts throws');

  // 2. Switching workspace.selected while saveDraft is in flight must reset editor and ignore stale completion.
  const saveGate = deferred();
  const wsSwitch = makeWorkspace({
    saveFacts: () => saveGate.promise
  });
  const card2 = new KBConfirmedFactsCard();
  card2.workspace = wsSwitch;
  if (typeof card2.aboutToAppear === 'function') card2.aboutToAppear();
  card2.openEditor();
  card2.draftText = 'Fact A edit';
  const saveP = card2.saveDraft();

  // Switch selected KB item to Project B and open Project B's facts editor.
  wsSwitch.selected = { path: 'projects', id: 'proj-b', title: 'Project B', key: () => 'projects:proj-b' };
  wsSwitch.detail = { meta: { pinned: 'Fact B', aliases: [] }, links: [], removed_links: [] };
  if (typeof card2.onSelectionChanged === 'function') card2.onSelectionChanged();
  assert.equal(card2.editorOpen, false, 'switching selected KB item must close previous item editor');
  assert.equal(card2.saving, false, 'switching selected KB item must release saving flag');

  card2.openEditor();
  assert.equal(card2.draftText, 'Fact B');
  saveGate.resolve(true);
  await saveP;
  assert.equal(card2.editorOpen, true, 'stale Project A save completion must not close Project B editor');
  assert.equal(hapticsCalls.length, 0, 'stale Project A save completion must not trigger haptics');

  assert.match(
    viewsSource,
    /@Monitor\([^)]*'workspace\.selected'[^)]*\)/,
    'KBConfirmedFactsCard and KBCorrectionsSection must monitor workspace.selected'
  );
});

test('KBCorrectionsSection releases busy on throw and fences confirmUnlink/allowRemovedRow/removeAlias across selection switch and unmount', async () => {
  hapticsCalls.length = 0;

  // 1. Throws must not wedge busy=true.
  const wsThrow = makeWorkspace({
    removeLink: async () => { throw new Error('err1'); },
    allowLinkRelationship: async () => { throw new Error('err2'); },
    removeAliases: async () => { throw new Error('err3'); }
  });
  const sec1 = new KBCorrectionsSection();
  sec1.workspace = wsThrow;
  if (typeof sec1.aboutToAppear === 'function') sec1.aboutToAppear();
  const relA = { id: 'rel-a', first: { kind: 'projects', id: 'proj-a', name: 'A' }, second: { kind: 'people', id: 'p-1', name: 'Alice' } };
  sec1.beginUnlink(relA);
  await assert.doesNotReject(() => sec1.confirmUnlink());
  assert.equal(sec1.busy, false, 'busy must not wedge after removeLink throws');

  await assert.doesNotReject(() => sec1.allowRemovedRow({ id: 'r1', name: 'Alice', relationship: relA }));
  assert.equal(sec1.busy, false, 'busy must not wedge after allowLinkRelationship throws');

  await assert.doesNotReject(() => sec1.removeAlias('old-alias'));
  assert.equal(sec1.busy, false, 'busy must not wedge after removeAliases throws');

  // 2. Switching selected entity while confirmUnlink is in flight must clear pendingUnlink and ignore stale completion.
  const unlinkGate = deferred();
  const wsSwitch = makeWorkspace({
    removeLink: () => unlinkGate.promise
  });
  const sec2 = new KBCorrectionsSection();
  sec2.workspace = wsSwitch;
  if (typeof sec2.aboutToAppear === 'function') sec2.aboutToAppear();
  const relB = { id: 'rel-b', first: { kind: 'projects', id: 'proj-b', name: 'B' }, second: { kind: 'people', id: 'p-2', name: 'Bob' } };
  sec2.beginUnlink(relA);
  const unlinkP = sec2.confirmUnlink();

  wsSwitch.selected = { path: 'projects', id: 'proj-b', title: 'Project B', key: () => 'projects:proj-b' };
  if (typeof sec2.onSelectionChanged === 'function') sec2.onSelectionChanged();
  assert.equal(sec2.unlinkSheetOpen, false, 'switching selected KB item must close previous unlink sheet');
  assert.equal(sec2.pendingUnlink, undefined, 'switching selected KB item must clear stale pendingUnlink');
  assert.equal(sec2.busy, false);

  // Open unlink sheet for Project B's relationship, then resolve Project A's stale unlink.
  sec2.beginUnlink(relB);
  unlinkGate.resolve(true);
  await unlinkP;
  assert.equal(sec2.unlinkSheetOpen, true, 'stale Project A unlink completion must not close Project B unlink sheet');
  assert.equal(sec2.pendingUnlink, relB, 'stale Project A unlink completion must not clear Project B pendingUnlink');
  assert.equal(hapticsCalls.length, 0);
});

test('KBTrashSheet fences restoreItem against unmount, serializes concurrent taps, and catches throws', async () => {
  hapticsCalls.length = 0;
  toastCalls.length = 0;

  const restoreGate = deferred();
  let restoreCalls = 0;
  let restoredEvents = 0;
  const ws = makeWorkspace({
    restoreTrashedProject: () => {
      restoreCalls++;
      return restoreGate.promise;
    }
  });

  const sheet = new KBTrashSheet();
  sheet.workspace = ws;
  sheet.onRestored = () => { restoredEvents++; };
  sheet.aboutToAppear();

  const entry = { id: 't1', slug: 'alpha', name: 'Alpha', deleted_at: '2026-01-01T00:00:00Z' };
  const p1 = sheet.restoreItem(entry);
  const p2 = sheet.restoreItem(entry);
  assert.equal(restoreCalls, 1, 'rapid double-tap on Restore must not dispatch duplicate restoreTrashedProject calls');

  // Dismiss sheet while restore is still in flight.
  if (typeof sheet.aboutToDisappear === 'function') sheet.aboutToDisappear();
  restoreGate.resolve({ restored: entry, conflict: false, error: '' });
  await Promise.all([p1, p2]);

  assert.equal(restoredEvents, 0, 'unmounted KBTrashSheet must not invoke onRestored');
  assert.equal(toastCalls.length, 0, 'unmounted KBTrashSheet must not emit toast');
  assert.equal(hapticsCalls.length, 0, 'unmounted KBTrashSheet must not fire haptics');

  // Unexpected rejection in restoreTrashedProject must be caught cleanly.
  const wsErr = makeWorkspace({
    restoreTrashedProject: async () => { throw new Error('network_down'); }
  });
  const sheet2 = new KBTrashSheet();
  sheet2.workspace = wsErr;
  sheet2.aboutToAppear();
  await assert.doesNotReject(() => sheet2.restoreItem(entry));
  assert.equal(sheet2.restoring, false, 'restoring must reset to false on rejection');
});

test('deterministic 50-seed interleaving: facts saves, unlinks, restores, entity switches, and unmounts never wedge flags or fire post-unmount callbacks', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rand = makeRng(seed);
    const pending = [];
    let draining = false;
    let trashMounted = false;
    let postUnmountRestored = 0;

    const ws = makeWorkspace({
      saveFacts: () => {
        if (draining) return Promise.resolve(true);
        const d = deferred();
        pending.push({ kind: 'facts', d });
        return d.promise;
      },
      removeLink: () => {
        if (draining) return Promise.resolve(true);
        const d = deferred();
        pending.push({ kind: 'unlink', d });
        return d.promise;
      },
      allowLinkRelationship: () => {
        if (draining) return Promise.resolve(true);
        const d = deferred();
        pending.push({ kind: 'allow', d });
        return d.promise;
      },
      removeAliases: () => {
        if (draining) return Promise.resolve(true);
        const d = deferred();
        pending.push({ kind: 'alias', d });
        return d.promise;
      },
      restoreTrashedProject: () => {
        if (draining) return Promise.resolve({ restored: { id: 't1', slug: 'a', name: 'A' }, conflict: false, error: '' });
        const d = deferred();
        pending.push({ kind: 'restore', d });
        return d.promise;
      }
    });

    const factsCard = new KBConfirmedFactsCard();
    factsCard.workspace = ws;
    if (typeof factsCard.aboutToAppear === 'function') factsCard.aboutToAppear();

    const section = new KBCorrectionsSection();
    section.workspace = ws;
    if (typeof section.aboutToAppear === 'function') section.aboutToAppear();

    const trash = new KBTrashSheet();
    trash.workspace = ws;
    trash.onRestored = () => { if (!trashMounted) postUnmountRestored++; };
    trashMounted = true;
    trash.aboutToAppear();

    const ops = [];
    const rel = { id: 'r1', first: { kind: 'projects', id: 'p1', name: 'P1' }, second: { kind: 'people', id: 'u1', name: 'U1' } };
    const entry = { id: 't1', slug: 's1', name: 'S1', deleted_at: '2026-01-01T00:00:00Z' };

    for (let step = 0; step < 30; step++) {
      const r = rand();
      if (r < 0.14) {
        factsCard.openEditor();
        factsCard.draftText = `fact-${seed}-${step}`;
        ops.push(factsCard.saveDraft());
      } else if (r < 0.24) {
        factsCard.openEditor();
        ops.push(factsCard.deleteAllFacts());
      } else if (r < 0.36) {
        section.beginUnlink(rel);
        ops.push(section.confirmUnlink());
      } else if (r < 0.46) {
        ops.push(section.allowRemovedRow({ id: 'rm1', name: 'U1', relationship: rel }));
      } else if (r < 0.56) {
        ops.push(section.removeAlias('alias-1'));
      } else if (r < 0.66) {
        ops.push(trash.restoreItem(entry));
      } else if (r < 0.76) {
        ws.selected = { path: 'projects', id: `proj-${step}`, title: `Proj ${step}`, key: () => `projects:proj-${step}` };
        ws.detail = { meta: { pinned: `Pinned ${step}`, aliases: [] }, links: [], removed_links: [] };
        if (typeof factsCard.onSelectionChanged === 'function') factsCard.onSelectionChanged();
        if (typeof section.onSelectionChanged === 'function') section.onSelectionChanged();
      } else if (r < 0.82) {
        if (trashMounted) {
          trashMounted = false;
          if (typeof trash.aboutToDisappear === 'function') trash.aboutToDisappear();
        } else {
          trashMounted = true;
          trash.aboutToAppear();
        }
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const [req] = pending.splice(idx, 1);
        if (rand() < 0.35) {
          req.d.reject(new Error('net_err'));
        } else if (req.kind === 'restore') {
          req.d.resolve({ restored: entry, conflict: false, error: '' });
        } else {
          req.d.resolve(rand() < 0.7);
        }
        await Promise.resolve();
        await Promise.resolve();
      }
    }

    draining = true;
    while (pending.length > 0) {
      pending.shift().d.reject(new Error('drain'));
      await Promise.resolve();
      await Promise.resolve();
    }
    await Promise.allSettled(ops);

    assert.equal(factsCard.saving, false, `seed ${seed}: KBConfirmedFactsCard.saving must not wedge`);
    assert.equal(section.busy, false, `seed ${seed}: KBCorrectionsSection.busy must not wedge`);
    assert.equal(trash.restoring, false, `seed ${seed}: KBTrashSheet.restoring must not wedge`);
    assert.equal(postUnmountRestored, 0, `seed ${seed}: KBTrashSheet.onRestored must never fire after unmount`);
  }
});
