import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { stripTypeScriptTypes } from 'node:module';
import * as spaces from '../entry/src/main/ets/core/SpacesWorkspace.ts';

const repoRoot = path.resolve(import.meta.dirname, '..', '..');
const etsRoot = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets');
const sheetSrc = fs.readFileSync(path.join(etsRoot, 'components', 'SpacesSheet.ets'), 'utf8');

class FakeHttpFailure extends Error {
  constructor(status, code = '') {
    super(code || `http_${status}`);
    this.status = status;
    this.code = code;
  }
}

class FakeResourceRow {
  constructor(raw, kind = 'conversation') {
    this._raw = { ...raw };
    this.kind = kind;
    this.id = String(raw.id || raw.session_id || '');
    this.session = String(raw.session_id || raw.id || '');
    this.machine = String(raw.machine_id || '');
    this.group = String(raw.group || '');
    this.manager = String(raw.manager || '');
  }
  data() { return { ...this._raw }; }
  static from(raw, kind = 'conversation') { return new FakeResourceRow(raw, kind); }
}

const FakeWire = {
  object(res, key) {
    const v = res && res[key];
    return v && typeof v === 'object' && !Array.isArray(v) ? v : {};
  },
  text(obj, key, fallback = '') {
    const v = obj && obj[key];
    return typeof v === 'string' ? v : fallback;
  }
};

function compileSpacesSheet() {
  const start = sheetSrc.indexOf('  @Local private env:');
  const end = sheetSrc.indexOf('  @Builder emptyState(');
  assert.ok(start > 0 && end > start);
  const body = sheetSrc
    .slice(start, end)
    .replace(/@Local\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');
  const classTs = `type SpacesMode = 'list' | 'home' | 'edit_md' | 'create';\n` +
    `function parseTrackResponseFallback(raw: Record<string, Object>, fallback: any): any { return parseTrack(raw) || fallback; }\n` +
    `class SpacesSheet {\n${body}\n}`;
  const js = stripTypeScriptTypes(classTs, { mode: 'transform' });

  const toasts = [];
  const haptics = [];
  const dialogs = [];
  const scope = {
    ...spaces,
    HttpFailure: FakeHttpFailure,
    ResourceRow: FakeResourceRow,
    Wire: FakeWire,
    DialogAlignment: { Center: 'center' },
    Colors: { danger: 'danger' },
    util: { generateRandomUUID: () => 'uuid-1' },
    isDeletedConversation: () => false,
    tr: (k) => k,
    trError: (k) => `err:${k}`,
    nativeEnvironment: { isCompactSlab: false, dark: false },
    nativeHarmonyShare: { resolveWindowId: () => 0, register() {}, unregister() {} },
    buildTextSharedData: () => null,
    Haptics: {
      tap() { haptics.push('tap'); },
      selection() { haptics.push('selection'); },
      success() { haptics.push('success'); },
      error() { haptics.push('error'); }
    },
    toastCenter: {
      success(m) { toasts.push({ kind: 'success', m }); },
      error(m) { toasts.push({ kind: 'error', m }); }
    }
  };
  const SpacesSheet = new Function(...Object.keys(scope), `${js}\nreturn SpacesSheet;`)(...Object.values(scope));
  return { SpacesSheet, toasts, haptics, dialogs };
}

function flush() {
  return new Promise((resolve) => setImmediate(resolve));
}

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeModel(scopeId, callHandler) {
  let gen = 1;
  const calls = [];
  const model = {
    connected: true,
    demo: false,
    profile: { id: scopeId, manager: 'mgr-1' },
    mainMachineId: 'm1',
    conversations: [],
    calls,
    connectionGeneration() { return gen; },
    scope() { return scopeId; },
    owns(g, s) { return (model.connected || model.demo) && g === gen && s === scopeId; },
    bumpGeneration() { gen++; },
    disconnect() { model.connected = false; gen++; },
    reconnect() { model.connected = true; gen++; },
    async loadView() { return ''; },
    viewRevision() { return 1; },
    async saveView() {},
    repo() {
      return {
        call(url, method = 'GET', body = {}, op = '', admit) {
          const entry = { url, method, body, op, admit };
          calls.push(entry);
          return callHandler(entry, calls.length);
        }
      };
    }
  };
  return model;
}

function makeSheet(SpacesSheet, model, dialogs) {
  const openedConversations = [];
  let closeCount = 0;
  const sheet = new SpacesSheet();
  sheet.model = model;
  sheet.initialSlug = '';
  sheet.backRevision = 0;
  sheet.onCanStepBackChange = () => {};
  sheet.onOpenConversation = (row) => openedConversations.push(row);
  sheet.onOpenHomeTerminal = () => {};
  sheet.onClose = () => { closeCount++; };
  sheet.getUIContext = () => ({
    showAlertDialog(d) { dialogs.push(d); }
  });
  return { sheet, openedConversations, getCloseCount: () => closeCount };
}

const sampleTrackA = {
  slug: 'space-a',
  kind: 'space',
  title: 'Space A',
  icon: 'book',
  description: 'A',
  default_categories: [],
  template: '',
  config: { schema: 1, sidebar: { group: 'spaces', order: 1, icon: 'book' } },
  builtin: false,
  archived: false,
  revision: 1
};
const sampleTrackB = {
  ...sampleTrackA,
  slug: 'space-b',
  title: 'Space B'
};

test('loadTracks and loadSpaceHome clear loading/conversationsLoading/mdLoading on generation bump and pass admit', async () => {
  const { SpacesSheet, dialogs } = compileSpacesSheet();
  const gates = [];
  const model = makeModel('hub-a', (call) => {
    const g = deferred();
    gates.push({ call, gate: g });
    return g.promise;
  });
  const { sheet } = makeSheet(SpacesSheet, model, dialogs);
  sheet.aboutToAppear();
  await flush();
  assert.equal(sheet.loading, true);
  assert.equal(typeof gates[0].call.admit, 'function', 'loadTracks GET must pass admit');
  assert.equal(gates[0].call.admit(), true);

  // Generation bump mid-loadTracks -> loading must NOT stay wedged true
  model.bumpGeneration();
  assert.equal(gates[0].call.admit(), false);
  gates[0].gate.resolve({ tracks: [sampleTrackA] });
  await flush();
  assert.equal(sheet.loading, false, 'loading must clear even after generation bump');

  // Open Space A home, then bump generation mid-loadSpaceHome -> both spinners must clear
  sheet.openSpaceHome('space-a');
  assert.equal(sheet.conversationsLoading, true);
  assert.equal(sheet.mdLoading, true);
  const convCall = gates.find((g) => g.call.url === spaces.spaceConversationsPath('space-a'));
  const mdCall = gates.find((g) => g.call.url === spaces.spaceMdPath('space-a'));
  assert.ok(convCall && mdCall);
  assert.equal(typeof convCall.call.admit, 'function', 'loadSpaceHome conversations GET must pass admit');
  assert.equal(typeof mdCall.call.admit, 'function', 'loadSpaceHome md GET must pass admit');

  model.bumpGeneration();
  convCall.gate.resolve({ conversations: [] });
  mdCall.gate.resolve({ content: '# A', digest: 'd1' });
  await flush();
  assert.equal(sheet.conversationsLoading, false, 'conversationsLoading must clear after generation bump');
  assert.equal(sheet.mdLoading, false, 'mdLoading must clear after generation bump');
});

test('navigating away from Space Home blocks late auto-resume hijack and stale sendStarterPrompt/saveMdEditor cross-space bleed', async () => {
  const { SpacesSheet, dialogs } = compileSpacesSheet();
  const gates = [];
  const model = makeModel('hub-a', (call) => {
    if (call.url === spaces.tracksPath()) return Promise.resolve({ tracks: [sampleTrackA, sampleTrackB] });
    const g = deferred();
    gates.push({ call, gate: g });
    return g.promise;
  });
  const { sheet, openedConversations, getCloseCount } = makeSheet(SpacesSheet, model, dialogs);
  sheet.aboutToAppear();
  await flush();

  // Case 1: Enable auto-resume, open Space A, immediately tap Back to list before Space A conversations return
  sheet.autoResumeEnabled = true;
  sheet.openSpaceHome('space-a');
  const convGateA = gates.find((g) => g.call.url === spaces.spaceConversationsPath('space-a')).gate;
  const mdGateA = gates.find((g) => g.call.url === spaces.spaceMdPath('space-a')).gate;

  sheet.handleHeaderClose(); // back to 'list'
  assert.equal(sheet.mode, 'list');
  assert.equal(sheet.conversationsLoading, false, 'leaving Space Home must clear conversationsLoading');
  assert.equal(sheet.mdLoading, false, 'leaving Space Home must clear mdLoading');

  // Space A's conversations arrive late with a resumable conversation -> must NOT yank-close the sheet!
  convGateA.resolve({
    conversations: [{ id: 'conv-a', session_id: 'conv-a', space: 'space-a', updated_at: new Date().toISOString() }]
  });
  mdGateA.resolve({ content: '# Space A', digest: 'da' });
  await flush();
  assert.equal(getCloseCount(), 0, 'late auto-resume after leaving Space Home must not close sheet');
  assert.equal(openedConversations.length, 0, 'late auto-resume must not open Space A conversation');

  // Case 2: Start saveMdEditor on Space A, tap Back -> open Space B -> edit Space B -> Space A save resolves late
  // Space A's saved markdown must NOT overwrite Space B's spaceMd/editorMd!
  sheet.autoResumeEnabled = false;
  sheet.openSpaceHome('space-a');
  sheet.openMdEditor();
  sheet.applyLoadedEditorMd(spaces.parseSpaceMdResponse({ content: '# Space A\n\nOld A', digest: 'da1' }), true);
  sheet.setEditorPartText(0, '# Space A\n\nEdited A');
  const savePA = sheet.saveMdEditor();
  const putGateA = gates.find((g) => g.call.method === 'PUT' && g.call.url === spaces.spaceMdPath('space-a')).gate;

  sheet.handleHeaderClose(); // edit_md -> home
  sheet.handleHeaderClose(); // home -> list
  sheet.openSpaceHome('space-b');
  sheet.spaceMd = spaces.parseSpaceMdResponse({ content: '# Space B', digest: 'db1' });

  putGateA.resolve({ content: '# Space A\n\nEdited A', digest: 'da2' });
  await savePA;
  assert.equal(sheet.spaceMd.digest, 'db1', 'late Space A saveMdEditor must not overwrite Space B spaceMd');
  assert.equal(sheet.editorSaving, false);
});

test('confirmArchiveSpace after unmount is blocked, and aboutToDisappear / onModelChanged clear all busy flags', async () => {
  const { SpacesSheet, dialogs } = compileSpacesSheet();
  const gates = [];
  const modelA = makeModel('hub-a', (call) => {
    const g = deferred();
    gates.push({ call, gate: g });
    return g.promise;
  });
  const modelB = makeModel('hub-b', () => Promise.resolve({ tracks: [] }));
  const { sheet } = makeSheet(SpacesSheet, modelA, dialogs);
  sheet.aboutToAppear();
  await flush();

  // Open archive confirm dialog, then unmount, then tap secondary button -> must NOT start archive or leave archiving=true
  sheet.confirmArchiveSpace(spaces.parseTrack(sampleTrackA));
  assert.equal(dialogs.length, 1);
  sheet.aboutToDisappear();
  assert.equal(sheet.loading, false, 'aboutToDisappear must reset loading');
  dialogs[0].secondaryButton.action();
  await flush();
  assert.equal(sheet.archiving, false, 'confirmArchiveSpace after unmount must not start archiving');
  assert.equal(gates.some((g) => g.call.method === 'PUT'), false, 'unmounted confirm dialog must not send PUT');

  // Re-mount, start Space Home load on Hub A, switch to Hub B -> Hub A spinners must clear immediately
  sheet.aboutToAppear();
  sheet.openSpaceHome('space-a');
  assert.equal(sheet.conversationsLoading, true);
  assert.equal(sheet.mdLoading, true);
  sheet.model = modelB;
  sheet.onModelChanged();
  assert.equal(sheet.conversationsLoading, false, 'Hub switch must clear conversationsLoading');
  assert.equal(sheet.mdLoading, false, 'Hub switch must clear mdLoading');
  assert.equal(sheet.editorLoading, false);
  await flush();
});

test('50-seed deterministic interleaving never wedges any SpacesSheet spinner/busy flag or leaks cross-Hub/cross-space state', async () => {
  const { SpacesSheet, dialogs } = compileSpacesSheet();

  function mulberry32(seed) {
    let a = seed >>> 0;
    return () => {
      a = (a + 0x6D2B79F5) >>> 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  for (let seed = 1; seed <= 50; seed++) {
    const rand = mulberry32(seed * 647 + 41);
    const pending = [];
    const mkHub = (scopeId) => makeModel(scopeId, (call) => {
      const g = deferred();
      pending.push({ scope: scopeId, call, gate: g });
      return g.promise;
    });
    const hubs = [mkHub('hub-a'), mkHub('hub-b')];
    let cur = 0;
    const { sheet } = makeSheet(SpacesSheet, hubs[0], dialogs);
    sheet.aboutToAppear();
    await flush();

    for (let step = 0; step < 22; step++) {
      const r = rand();
      const scopeId = hubs[cur].scope();
      if (r < 0.12) {
        cur = 1 - cur;
        sheet.model = hubs[cur];
        sheet.onModelChanged();
      } else if (r < 0.22) {
        if (hubs[cur].connected) hubs[cur].disconnect();
        else hubs[cur].reconnect();
        sheet.onModelChanged();
      } else if (r < 0.30) {
        hubs[cur].bumpGeneration();
      } else if (r < 0.40) {
        sheet.openSpaceHome(`${scopeId}-s1`);
      } else if (r < 0.48) {
        sheet.openMdEditor();
      } else if (r < 0.56) {
        sheet.openCreateSpace();
      } else if (r < 0.64) {
        sheet.handleHeaderClose();
      } else if (r < 0.72) {
        sheet.composerDraft = 'hello';
        void sheet.sendStarterPrompt();
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (rand() < 0.75) {
          if (item.call.url === spaces.tracksPath()) {
            item.gate.resolve({ tracks: [{ ...sampleTrackA, slug: `${item.scope}-s1`, title: item.scope }] });
          } else if (item.call.url.includes('/conversations')) {
            item.gate.resolve({ conversations: [] });
          } else if (item.call.url === spaces.spaceMdPath(`${item.scope}-s1`)) {
            item.gate.resolve({ content: `# ${item.scope}`, digest: `d-${item.scope}` });
          } else if (item.call.url === spaces.trackKindsPath()) {
            item.gate.resolve({ kinds: [{ kind: 'space', label: 'Space' }] });
          } else {
            item.gate.resolve({ session: { id: 'c1', space: `${item.scope}-s1` } });
          }
        } else {
          item.gate.reject(new FakeHttpFailure(500, 'err'));
        }
        await flush();
      }
      await flush();
    }

    while (pending.length > 0) {
      const item = pending.shift();
      item.gate.reject(new FakeHttpFailure(500, 'drain'));
      await flush();
    }
    await flush();

    assert.equal(sheet.loading, false, `seed=${seed}: loading wedged`);
    assert.equal(sheet.conversationsLoading, false, `seed=${seed}: conversationsLoading wedged`);
    assert.equal(sheet.mdLoading, false, `seed=${seed}: mdLoading wedged`);
    assert.equal(sheet.editorLoading, false, `seed=${seed}: editorLoading wedged`);
    assert.equal(sheet.editorSaving, false, `seed=${seed}: editorSaving wedged`);
    assert.equal(sheet.archiving, false, `seed=${seed}: archiving wedged`);
    assert.equal(sheet.createBusy, false, `seed=${seed}: createBusy wedged`);
    assert.equal(sheet.startingConversation, false, `seed=${seed}: startingConversation wedged`);

    const activeScope = hubs[cur].scope();
    for (const track of sheet.allTracks) {
      assert.ok(track.slug.startsWith(`${activeScope}-`), `seed=${seed}: cross-Hub track leaked (${track.slug} vs ${activeScope})`);
    }
    if (sheet.spaceMd && sheet.spaceMd.digest) {
      assert.equal(sheet.spaceMd.digest, `d-${activeScope}`, `seed=${seed}: cross-Hub spaceMd leaked`);
    }

    sheet.aboutToDisappear();
    assert.equal(sheet.loading, false);
    assert.equal(sheet.conversationsLoading, false);
    assert.equal(sheet.mdLoading, false);
    assert.equal(sheet.editorLoading, false);
  }
});
