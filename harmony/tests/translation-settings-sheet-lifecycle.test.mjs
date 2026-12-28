import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { stripTypeScriptTypes } from 'node:module';

const repoRoot = path.resolve(import.meta.dirname, '..', '..');
const sheetPath = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets', 'components', 'TranslationSettingsSheet.ets');
const sheetSrc = fs.readFileSync(sheetPath, 'utf8');

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function flush() {
  return new Promise((resolve) => setImmediate(resolve));
}

function compileSheet() {
  const start = sheetSrc.indexOf('  @Local private env:');
  const end = sheetSrc.indexOf('  build() {');
  assert.ok(start > 0 && end > start, 'Failed to slice TranslationSettingsSheet body');
  const body = sheetSrc
    .slice(start, end)
    .replace(/@Local\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const classTs = `
type ReplyTranslationMode = 'bilingual' | 'translation';
interface TranslationPrefsData { enabled: boolean; target: string; mail: boolean; }
interface SelectOption { value: string; }
class TranslationSettingsSheet {
  model: any;
  active: boolean = true;
  onOpenModel: (purposeId: string, defaultTitle: string, rowData: Record<string, Object>, managerId: string) => void = () => {};
${body}
}`;
  const js = stripTypeScriptTypes(classTs, { mode: 'transform' });
  const store = {
    prefs: { enabled: false, target: 'zh-Hans', mail: true },
    replyMode: 'bilingual',
    savingPrefs: false,
    prefsError: ''
  };
  const haptics = [];
  class FakeResourceRow {
    constructor(id, title, kind) {
      this.id = id;
      this.title = title;
      this.kind = kind;
      this.group = '';
      this.manager = '';
    }
    isInstallingManager() { return false; }
  }
  const FakeWire = {
    object(res, key) {
      const v = res && res[key];
      return v && typeof v === 'object' && !Array.isArray(v) ? v : {};
    },
    rows(res, key) {
      const v = res && res[key];
      return Array.isArray(v) ? v : [];
    },
    text(obj, key, fallback = '') {
      const v = obj && obj[key];
      return typeof v === 'string' && v ? v : fallback;
    }
  };
  const scope = {
    DEFAULT_TRANSLATION_TARGET: 'zh-Hans',
    TRANSLATION_LANGUAGES: [
      { code: 'zh-Hans', name: 'Chinese' },
      { code: 'en', name: 'English' },
      { code: 'ja', name: 'Japanese' }
    ],
    translationLanguageName: (c) => c,
    tr: (k) => k,
    trError: (k) => k,
    nativeEnvironment: { isCompactSlab: false, dark: false },
    replyTranslationStore: store,
    ResourceRow: FakeResourceRow,
    Wire: FakeWire,
    Haptics: {
      tap() { haptics.push('tap'); },
      selection() { haptics.push('selection'); }
    }
  };
  const TranslationSettingsSheet = new Function(...Object.keys(scope), `${js}\nreturn TranslationSettingsSheet;`)(...Object.values(scope));
  return { TranslationSettingsSheet, store, haptics };
}

function makeModel(scopeId, handlers = {}) {
  let gen = 1;
  const calls = [];
  const [hubId, manager] = scopeId.split(':');
  const model = {
    connected: handlers.connected !== false,
    demo: handlers.demo === true,
    profile: { id: hubId, manager: manager || 'm1' },
    rosterDefaultId: handlers.rosterDefaultId || manager || 'm1',
    calls,
    scope() { return `${model.profile.id}:${model.profile.manager}`; },
    connectionGeneration() { return gen; },
    owns(g, s) { return g === gen && s === model.scope(); },
    bumpGeneration() { gen++; },
    listedManagers() { return []; },
    async loadTranslationLocalPrefs() {
      if (handlers.loadLocal) return await handlers.loadLocal();
    },
    async fetchTranslatePrefs() {
      if (handlers.fetchPrefs) return await handlers.fetchPrefs();
    },
    async saveTranslatePrefs(next) {
      if (handlers.savePrefs) return await handlers.savePrefs(next);
      return true;
    },
    async viewFor(ref) {
      if (handlers.viewFor) return await handlers.viewFor(ref);
      return model;
    },
    repo() {
      return {
        call(p, method = 'GET', body = {}, op = '', admit) {
          calls.push({ path: p, method, body, op, admit });
          if (handlers.call) return handlers.call(p, method, body, admit);
          return Promise.resolve({
            purpose: { id: 'translate', effective: { provider: 'p1', model: 'm-fast' } },
            providers: [{ id: 'p1', name: 'Provider One' }]
          });
        }
      };
    }
  };
  return model;
}

test('going offline mid-load clears loading spinner and switching to offline Hub B clears Hub A modelSummary/modelPurposeRow', async () => {
  const { TranslationSettingsSheet, store } = compileSheet();
  const fetchGate = deferred();
  const modelA = makeModel('hub-a:m1', {
    fetchPrefs: () => fetchGate.promise
  });

  const sheet = new TranslationSettingsSheet();
  sheet.model = modelA;
  sheet.aboutToAppear();
  await flush();
  assert.equal(sheet.loading, true);

  // Hub A goes offline while fetchTranslatePrefs is still in flight.
  modelA.connected = false;
  sheet.onOwnerChanged();
  await flush();
  assert.equal(sheet.loading, false, 'going offline mid-fetch must clear loading immediately');

  // Resolve stale fetchGate: must not re-toggle loading or run loadModelSummary.
  fetchGate.resolve();
  await flush();
  assert.equal(sheet.loading, false);
  assert.equal(modelA.calls.length, 0, 'offline/superseded loadAll must not fire loadModelSummary');

  // Load Hub A cleanly online so modelSummary & modelPurposeRow are populated.
  modelA.connected = true;
  const modelAOnline = makeModel('hub-a:m1');
  sheet.model = modelAOnline;
  sheet.onOwnerChanged();
  await flush();
  await flush();
  assert.equal(sheet.modelSummary, 'Provider One · m-fast');
  assert.equal(sheet.modelPurposeRow.id, 'translate');
  assert.equal(typeof modelAOnline.calls[0].admit, 'function', 'loadModelSummary must pass admit predicate to repo().call');

  // Switch to offline Hub B: Hub A modelSummary and modelPurposeRow must be cleared immediately.
  const modelB = makeModel('hub-b:m2', { connected: false });
  sheet.model = modelB;
  sheet.onOwnerChanged();
  await flush();
  assert.equal(sheet.modelSummary, '', 'Hub A modelSummary must not bleed into offline Hub B');
  assert.deepEqual(sheet.modelPurposeRow, {}, 'Hub A modelPurposeRow must not bleed into offline Hub B');
});

test('stale commitPrefs failure or exception from Hub A does not revert Hub B draft state', async () => {
  const { TranslationSettingsSheet, store } = compileSheet();
  const saveAGate = deferred();
  const modelA = makeModel('hub-a:m1', {
    savePrefs: () => saveAGate.promise
  });
  const modelB = makeModel('hub-b:m2', {
    fetchPrefs: async () => {
      store.prefs = { enabled: true, target: 'ja', mail: false };
    }
  });

  const sheet = new TranslationSettingsSheet();
  sheet.model = modelA;
  sheet.aboutToAppear();
  await flush();
  await flush();

  // Start saving prefs on Hub A.
  const saveA = sheet.commitPrefs({ enabled: true, target: 'en', mail: true });
  await flush();

  // Switch to Hub B while Hub A save is still pending.
  sheet.model = modelB;
  sheet.onOwnerChanged();
  await flush();
  await flush();
  assert.equal(sheet.translateEnabled, true);
  assert.equal(sheet.translateTarget, 'ja');
  assert.equal(sheet.translateMail, false);

  // Hub A save fails after store was externally reset or mutated to something else.
  store.prefs = { enabled: false, target: 'zh-Hans', mail: true };
  saveAGate.resolve(false);
  await saveA;
  assert.equal(sheet.translateTarget, 'ja', 'stale Hub A save failure must not overwrite Hub B draft via applyStoreDraft');
  assert.equal(sheet.translateMail, false);

  // Unexpected throw in saveTranslatePrefs on active Hub rolls back cleanly without unhandled rejection.
  const throwingModel = makeModel('hub-b:m2', {
    savePrefs: async () => { throw new Error('network_crash'); }
  });
  sheet.model = throwingModel;
  store.prefs = { enabled: true, target: 'ja', mail: false };
  sheet.onOwnerChanged();
  await flush();
  await flush();
  await sheet.commitPrefs({ enabled: false, target: 'en', mail: true });
  assert.equal(sheet.translateEnabled, true, 'throwing saveTranslatePrefs must roll back optimistic draft');
  assert.equal(sheet.translateTarget, 'ja');
});

test('loadAll error after disconnect/unmount does not fall through to loadModelSummary, and @Monitor tracks model', async () => {
  assert.match(sheetSrc, /@Monitor\([^)]*'model'[^)]*\)/, 'onOwnerChanged must monitor model reference swaps');

  const { TranslationSettingsSheet } = compileSheet();
  const fetchGate = deferred();
  const model = makeModel('hub-a:m1', {
    fetchPrefs: () => fetchGate.promise
  });
  const sheet = new TranslationSettingsSheet();
  sheet.model = model;
  sheet.aboutToAppear();
  await flush();

  // Unmount while fetchTranslatePrefs is pending, then reject it.
  sheet.aboutToDisappear();
  assert.equal(sheet.loading, false, 'aboutToDisappear must clear loading spinner');
  fetchGate.reject(new Error('offline'));
  await flush();
  await flush();
  assert.equal(model.calls.length, 0, 'rejected fetchTranslatePrefs after unmount must not trigger loadModelSummary');
});

test('50-seed deterministic interleaving: loading never deadlocks and cross-Hub model/draft state never bleeds', async () => {
  const { TranslationSettingsSheet, store } = compileSheet();

  for (let seed = 1; seed <= 50; seed++) {
    let rng = seed * 2654435761 >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const pending = [];
    const enqueue = (label, fn) => {
      const gate = deferred();
      pending.push({ label, gate, fn });
      return gate.promise;
    };

    const buildHub = (scopeId, modelName) => makeModel(scopeId, {
      loadLocal: () => enqueue('local:' + scopeId, () => undefined),
      fetchPrefs: () => enqueue('fetch:' + scopeId, (fail) => {
        if (fail) throw new Error('fetch_err');
        store.prefs = { enabled: scopeId.startsWith('hub-b'), target: scopeId.startsWith('hub-b') ? 'ja' : 'en', mail: true };
      }),
      savePrefs: (next) => enqueue('save:' + scopeId, (fail) => {
        if (fail) return false;
        store.prefs = { ...next };
        return true;
      }),
      call: (_p, _m, _b, admit) => enqueue('model:' + scopeId, (fail) => {
        if (fail) throw new Error('model_err');
        if (admit && !admit()) throw new Error('stale_admit');
        return {
          purpose: { id: 'translate', scope: scopeId, effective: { provider: 'p', model: modelName } },
          providers: [{ id: 'p', name: scopeId }]
        };
      })
    });

    const models = {
      a: buildHub('hub-a:m1', 'model-A'),
      b: buildHub('hub-b:m2', 'model-B')
    };
    let activeKey = 'a';
    const sheet = new TranslationSettingsSheet();
    sheet.model = models[activeKey];
    sheet.aboutToAppear();

    for (let step = 0; step < 16; step++) {
      const op = nextInt(8);
      if (op === 0) {
        void sheet.commitPrefs({ enabled: !sheet.translateEnabled, target: activeKey === 'a' ? 'en' : 'ja', mail: step % 2 === 0 });
      } else if (op === 1) {
        sheet.model.connected = !sheet.model.connected;
        sheet.onOwnerChanged();
      } else if (op === 2) {
        activeKey = activeKey === 'a' ? 'b' : 'a';
        sheet.model = models[activeKey];
        sheet.onOwnerChanged();
      } else if (op === 3) {
        sheet.model.bumpGeneration();
      } else if (op === 4) {
        sheet.active = !sheet.active;
        sheet.onActiveChanged();
      } else if (op === 5 && pending.length > 0) {
        const idx = nextInt(pending.length);
        const item = pending.splice(idx, 1)[0];
        const fail = nextInt(4) === 0;
        try {
          item.gate.resolve(item.fn(fail));
        } catch (err) {
          item.gate.reject(err);
        }
        await flush();
      } else if (op === 6) {
        sheet.aboutToDisappear();
        assert.equal(sheet.loading, false, `seed ${seed}: unmount must clear loading`);
        sheet.aboutToAppear();
      } else if (op === 7) {
        void sheet.loadAll();
      }
    }

    while (pending.length > 0) {
      const idx = nextInt(pending.length);
      const item = pending.splice(idx, 1)[0];
      const fail = nextInt(5) === 0;
      try {
        item.gate.resolve(item.fn(fail));
      } catch (err) {
        item.gate.reject(err);
      }
      await flush();
    }
    await flush();

    assert.equal(sheet.loading, false, `seed ${seed}: loading must never deadlock after drain`);
    if (sheet.modelSummary) {
      const expectedScope = activeKey === 'a' ? 'hub-a:m1' : 'hub-b:m2';
      assert.ok(
        sheet.modelSummary.startsWith(expectedScope),
        `seed ${seed}: modelSummary (${sheet.modelSummary}) must belong to active scope ${expectedScope}`
      );
    }
    sheet.aboutToDisappear();
    assert.equal(sheet.loading, false);
  }
});
