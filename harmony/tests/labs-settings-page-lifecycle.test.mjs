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
    if (url.endsWith('.ts') && url.includes('/entry/src/main/ets/')) {
      return {
        format: 'module',
        source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' }),
        shortCircuit: true
      };
    }
    return next(url, context);
  }
});

const labsSettings = await import('../entry/src/main/ets/core/LabsSettings.ts');

function compileLabsSettingsPage() {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/LabsSettingsPage.ets', import.meta.url),
    'utf8'
  );
  const start = raw.indexOf('export struct LabsSettingsPage {') + 'export struct LabsSettingsPage {'.length;
  const stop = raw.indexOf('  @Builder visualDensityMenu() {', start);
  const tailStart = raw.indexOf('  private async applyAttentionPatch(', stop);
  const tailStop = raw.indexOf('  private autoSeenLabel(', tailStart);
  assert.ok(start > 0 && stop > start && tailStart > stop && tailStop > tailStart);

  const body = (raw.slice(start, stop) + '\n' + raw.slice(tailStart, tailStop))
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const toastCalls = [];
  const notifyDrawerCalls = [];
  const ingestCalls = [];

  class FakeHttpFailure extends Error {
    constructor(status, code, userMessage = '') {
      super(code || 'failed');
      this.status = status;
      this.code = code;
      this.userMessage = userMessage;
    }
  }

  const env = {
    ...labsSettings,
    notifyVerifyDrawerChange: (val) => { notifyDrawerCalls.push(val); },
    settingsV2StateStore: {
      ingestAssistantRecord: (owner, rec) => { ingestCalls.push({ owner, rec }); }
    },
    Haptics: { tap() {}, selection() {} },
    toastCenter: {
      success: (msg) => { toastCalls.push({ kind: 'success', msg }); },
      error: (msg) => { toastCalls.push({ kind: 'error', msg }); }
    },
    HttpFailure: FakeHttpFailure,
    nativeEnvironment: { isCompactSlab: false },
    tr: (k) => k,
    trError: (k) => k
  };
  const js = stripTypeScriptTypes('class Subject {' + body + '\n}', { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), 'return ' + js)(...Object.values(env));
  return { Cls, toastCalls, notifyDrawerCalls, ingestCalls };
}

const { Cls: LabsSettingsPage, toastCalls, notifyDrawerCalls } = compileLabsSettingsPage();

function makeModel(overrides = {}) {
  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const calls = [];
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-a', manager: 'mgr-1' },
    rosterDefaultId: 'mgr-1',
    todosV2Prefs: { todos_v2_quiet_hours: '22:00-07:00' },
    todosV2Saving: false,
    todosV2Error: '',
    timelineHighlightsSupported: true,
    timelineHighlightsSaving: false,
    timelineHighlights: false,
    timelineHighlightsConflict: false,
    timelineHighlightsError: '',
    collaborationRolesSupported: true,
    collaborationRolesSaving: false,
    collaborationRolesEnabled: false,
    collaborationRolesConflict: false,
    collaborationRolesError: '',
    intelligentUIV1Supported: true,
    intelligentUIV1Saving: false,
    intelligentUIV1: false,
    intelligentUIV1Conflict: false,
    intelligentUIV1Error: '',
    visualAnswersDensitySupported: true,
    visualAnswersDensitySaving: false,
    visualAnswersDensity: 'balanced',
    visualAnswersDensityConflict: false,
    visualAnswersDensityError: '',
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    refreshAssistantSettings: async () => ({ owner_words_triage_supported: true, owner_words_triage_enabled: false }),
    markLabsSeen: async () => {},
    setTimelineHighlights: async () => true,
    setCollaborationRoles: async () => true,
    setIntelligentUIV1: async () => true,
    setVisualAnswersDensity: async () => true,
    saveTodosV2AttentionPrefs: async () => true,
    captureView: () => ({
      read: async () => '',
      write: async () => {}
    }),
    calls,
    repo: () => ({
      call: (path, method, body, idemp, admit, ...rest) => {
        calls.push({ path, method, body, idemp, admit, rest });
        return model._repoCall
          ? model._repoCall({ path, method, body, admit })
          : Promise.resolve({ owner_words_triage_supported: true, owner_words_triage_enabled: body?.owner_words_triage_enabled });
      }
    }),
    bumpGen: () => { gen++; return gen; },
    setScope: (next) => {
      scope = next;
      const [id, manager] = next.split(':');
      model.profile = { id, manager: manager || '' };
    },
    ...overrides
  };
  return model;
}

test('disconnect or Hub switch during toggleOwnerWordsTriage must not deadlock ownerWordsTriageSaving or leak optimistic toggle', async () => {
  toastCalls.length = 0;

  // Case A: transient disconnect / generation bump on same Hub mid-PATCH
  const patchGateA = deferred();
  const modelA = makeModel({
    _repoCall: () => patchGateA.promise
  });
  const pageA = new LabsSettingsPage();
  pageA.model = modelA;
  pageA.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(pageA.ownerWordsTriageSupported, true);
  assert.equal(pageA.ownerWordsTriageEnabled, false);

  const togglePA = pageA.toggleOwnerWordsTriage(true);
  assert.equal(pageA.ownerWordsTriageSaving, true);
  assert.equal(pageA.ownerWordsTriageEnabled, true);

  // Transient disconnect bumps generation mid-PATCH.
  modelA.connected = false;
  modelA.bumpGen();
  pageA.onScopeChanged();
  patchGateA.reject(new Error('offline'));
  await togglePA;

  assert.equal(
    pageA.ownerWordsTriageSaving,
    false,
    'ownerWordsTriageSaving must not remain wedged true after disconnect/generation bump'
  );
  assert.equal(
    pageA.ownerWordsTriageEnabled,
    false,
    'unconfirmed optimistic ownerWordsTriageEnabled must roll back on same-scope disconnect'
  );

  // Case B: switching from supported Hub A to offline Hub B must reset ownerWordsTriageSupported and ownerWordsTriageSaving
  const patchGateB = deferred();
  const modelB = makeModel({
    _repoCall: () => patchGateB.promise
  });
  const pageB = new LabsSettingsPage();
  pageB.model = modelB;
  pageB.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();
  const togglePB = pageB.toggleOwnerWordsTriage(true);

  modelB.connected = false;
  modelB.setScope('hub-b:mgr-1');
  modelB.bumpGen();
  pageB.onScopeChanged();
  patchGateB.reject(new Error('switched'));
  await togglePB;

  assert.equal(pageB.ownerWordsTriageSaving, false, 'switching Hubs must release ownerWordsTriageSaving');
  assert.equal(pageB.ownerWordsTriageSupported, false, 'switching Hubs must reset previous Hub ownerWordsTriageSupported');
  assert.equal(pageB.ownerWordsTriageEnabled, false, 'switching Hubs must reset previous Hub ownerWordsTriageEnabled');
});

test('loadAndMarkSeen must not wedge loading=true when generation bumps or page becomes inactive mid-load', async () => {
  const loadGate = deferred();
  const model = makeModel({
    refreshAssistantSettings: () => loadGate.promise
  });
  const page = new LabsSettingsPage();
  page.model = model;
  page.active = true;
  page.aboutToAppear();
  assert.equal(page.loading, true);

  // Connection generation bumps (or page becomes inactive) while refreshAssistantSettings is in flight.
  page.active = false;
  page.onScopeChanged();
  model.bumpGen();
  loadGate.resolve({ owner_words_triage_supported: true, owner_words_triage_enabled: true });
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(page.loading, false, 'loading must not remain wedged true after generation bump or deactivation');
});

test('stale initial readVerifyDrawerPref cannot overwrite user toggleVerifyDrawer, and cross-Hub toggle cannot leak toasts or drawer state', async () => {
  toastCalls.length = 0;
  notifyDrawerCalls.length = 0;

  const readGate = deferred();
  const model = makeModel({
    captureView: () => ({
      read: () => readGate.promise,
      write: async () => {}
    })
  });
  const page = new LabsSettingsPage();
  page.model = model;
  page.aboutToAppear();

  // User toggles Verify Drawer ON before initial readVerifyDrawerPref resolves with false.
  await page.toggleVerifyDrawer(true);
  assert.equal(page.verifyDrawerEnabled, true);

  readGate.resolve('false');
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(
    page.verifyDrawerEnabled,
    true,
    'stale initial readVerifyDrawerPref must not overwrite an explicit user toggleVerifyDrawer'
  );

  // Hub switch during toggleTimelineHighlights / toggleIntelligentUIV1 / selectVisualAnswersDensity / applyAttentionPatch must not toast for old Hub.
  const hlGate = deferred();
  const model2 = makeModel({
    setTimelineHighlights: () => hlGate.promise
  });
  const page2 = new LabsSettingsPage();
  page2.model = model2;
  page2.aboutToAppear();
  await Promise.resolve();
  const hlP = page2.toggleTimelineHighlights(true);

  model2.setScope('hub-b:mgr-1');
  model2.bumpGen();
  page2.onScopeChanged();

  hlGate.resolve(true);
  await hlP;
  assert.equal(toastCalls.length, 0, 'stale Hub A toggleTimelineHighlights must not emit toast after switching to Hub B');
});

test('deterministic 50-seed interleaving: loads, triage/verify toggles, disconnects, deactivation, and Hub switches never wedge flags or leak optimistic triage', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rand = makeRng(seed);
    const pending = [];
    let draining = false;
    let hubAuthoritativeTriage = new Map([['hub-0:mgr-1', false], ['hub-1:mgr-1', false], ['hub-2:mgr-1', false]]);
    let confirmedForScope = new Map([
      ['hub-0:mgr-1', new Set([false])],
      ['hub-1:mgr-1', new Set([false])],
      ['hub-2:mgr-1', new Set([false])]
    ]);

    const model = makeModel({
      refreshAssistantSettings: () => {
        const sc = model.scope();
        const makeResp = () => {
          const val = hubAuthoritativeTriage.get(sc) ?? false;
          confirmedForScope.get(sc)?.add(val);
          return { owner_words_triage_supported: true, owner_words_triage_enabled: val };
        };
        if (draining) return Promise.resolve(makeResp());
        const d = deferred();
        pending.push({ kind: 'load', scope: sc, makeResp, d });
        return d.promise;
      },
      _repoCall: ({ body, admit }) => {
        const sc = model.scope();
        const nextVal = body?.owner_words_triage_enabled === true;
        const makeResp = () => {
          hubAuthoritativeTriage.set(sc, nextVal);
          confirmedForScope.get(sc)?.add(nextVal);
          return { owner_words_triage_supported: true, owner_words_triage_enabled: nextVal };
        };
        if (draining) return Promise.resolve(makeResp());
        const d = deferred();
        pending.push({ kind: 'triagePatch', scope: sc, admit, makeResp, d });
        return d.promise;
      },
      captureView: () => ({
        read: () => {
          if (draining) return Promise.resolve('false');
          const d = deferred();
          pending.push({ kind: 'readVerify', d });
          return d.promise;
        },
        write: () => {
          if (draining) return Promise.resolve();
          const d = deferred();
          pending.push({ kind: 'writeVerify', d });
          return d.promise;
        }
      })
    });
    model.setScope('hub-0:mgr-1');

    const page = new LabsSettingsPage();
    page.model = model;
    page.active = true;
    page.aboutToAppear();
    const ops = [];
    let hubIdx = 0;

    for (let step = 0; step < 30; step++) {
      const r = rand();
      if (r < 0.16) {
        page.loadAndMarkSeen();
      } else if (r < 0.34) {
        ops.push(page.toggleOwnerWordsTriage(!page.ownerWordsTriageEnabled));
      } else if (r < 0.48) {
        ops.push(page.toggleVerifyDrawer(!page.verifyDrawerEnabled));
      } else if (r < 0.58) {
        model.connected = !model.connected;
        model.bumpGen();
        page.onScopeChanged();
      } else if (r < 0.68) {
        hubIdx++;
        model.setScope(`hub-${hubIdx % 3}:mgr-1`);
        model.bumpGen();
        page.onScopeChanged();
      } else if (r < 0.76) {
        page.active = !page.active;
        page.onScopeChanged();
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const [req] = pending.splice(idx, 1);
        const forceRejectPatch = req.kind === 'triagePatch' && seed % 2 === 0;
        if (forceRejectPatch || rand() < 0.35 || (req.admit && !req.admit())) {
          req.d.reject(new Error('net_err'));
        } else if (req.kind === 'readVerify') {
          req.d.resolve(rand() < 0.5 ? 'true' : 'false');
        } else if (req.kind === 'writeVerify') {
          req.d.resolve();
        } else {
          req.d.resolve(req.makeResp());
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
    await Promise.resolve();
    await Promise.resolve();

    assert.equal(page.loading, false, `seed ${seed}: loading wedged after drain`);
    assert.equal(page.ownerWordsTriageSaving, false, `seed ${seed}: ownerWordsTriageSaving wedged after drain`);
    assert.equal(page.verifyDrawerSaving, false, `seed ${seed}: verifyDrawerSaving wedged after drain`);
    if (page.ownerWordsTriageSupported) {
      const allowed = confirmedForScope.get(model.scope()) || new Set([false]);
      assert.ok(
        allowed.has(page.ownerWordsTriageEnabled),
        `seed ${seed}: unconfirmed optimistic ownerWordsTriageEnabled=${page.ownerWordsTriageEnabled} leaked`
      );
    }

    // Recovery check: online + active reload + toggle must work cleanly.
    page.active = true;
    model.connected = true;
    model.bumpGen();
    hubAuthoritativeTriage.set(model.scope(), false);
    page.onScopeChanged();
    await Promise.resolve();
    await Promise.resolve();
    assert.equal(page.loading, false);
    await page.toggleOwnerWordsTriage(true);
    assert.equal(page.ownerWordsTriageSaving, false);
    assert.equal(page.ownerWordsTriageEnabled, true);
  }
});
