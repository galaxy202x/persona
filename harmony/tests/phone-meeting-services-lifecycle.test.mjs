import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

const sourcePath = new URL('../entry/src/main/ets/components/PhoneMeetingServices.ets', import.meta.url);

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function flushMicrotasks() {
  return new Promise((resolve) => setImmediate(resolve));
}

function loadHarness({ onInitNetwork, onSetWifi, onChoose, onChooseGuard } = {}) {
  const src = readFileSync(sourcePath, 'utf8');
  const start = src.indexOf('  private networkRevision:number=0;');
  const end = src.indexOf('  @Builder note(');
  assert.ok(start > 0 && end > start, 'expected PhoneMeetingServices method block');

  const methodsSrc = src
    .slice(start, end)
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const events = [];
  let scope = 'hub-1/mgr';
  const model = {
    connected: true,
    demo: false,
    features: ['meeting_conversation', 'meeting_live_view', 'meeting_transcription'],
    profile: { id: 'hub-1' },
    scope: () => scope,
    _setScope(next) { scope = next; }
  };

  const local = {
    enabled: false,
    busy: false,
    initialize: async () => { events.push('local.init'); }
  };

  const speech = {
    offered: true,
    guardOffered: true,
    ready: true,
    saving: false,
    guardSaving: false,
    glossary: ['term-a'],
    choices: [{ ref: 'ext-1', name: 'Ext 1', contribution: 'asr' }],
    extensionRef: 'ext-1',
    quietMinutes: 20,
    limitMinutes: 180,
    quietAutoEnd: false,
    open(m) { events.push(`speech.open:${m.scope()}`); },
    close() { events.push('speech.close'); },
    async choose(key, value) {
      events.push(`speech.choose:${key}`);
      if (onChoose) return onChoose(key, value, speech);
      return true;
    },
    async chooseGuard(field, value) {
      events.push(`speech.chooseGuard:${field}:${value}`);
      if (onChooseGuard) return onChooseGuard(field, value, speech);
      return true;
    }
  };

  const meetingAudioNetwork = {
    wifiOnly: false,
    async initialize() {
      events.push('net.init');
      if (onInitNetwork) return onInitNetwork();
    },
    async setWifiOnly(v) {
      events.push(`net.wifi:${v}`);
      if (onSetWifi) return onSetWifi(v);
      this.wifiOnly = v;
    }
  };

  const wrapped = `class Harness {
  model;
  local;
  speech;
  modal = false;
  panel = '';
  draft = '';
  capturedScope = '';
  networkReady = false;
  networkBusy = false;
  networkProblem = false;
  _hostCtx = { tag: 'ctx' };
  constructor(model, local, speech) {
    this.model = model;
    this.local = local;
    this.speech = speech;
  }
  getUIContext() {
    return { getHostContext: () => this._hostCtx };
  }
${methodsSrc}
}`;

  const tr = (k) => k;
  const Harness = new Function(
    'meetingAudioNetwork', 'tr',
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(meetingAudioNetwork, tr);

  return { harness: new Harness(model, local, speech), model, local, speech, meetingAudioNetwork, events, src };
}

test('ownerChanged after aboutToDisappear does not reopen speech or restart loadNetwork, and @Monitor watches model', async () => {
  const { harness, events, src } = loadHarness();
  harness.aboutToAppear();
  await flushMicrotasks();
  events.length = 0;

  harness.aboutToDisappear();
  assert.deepEqual(events, ['speech.close']);
  events.length = 0;

  // Post-unmount monitor callback must be a no-op (no speech.open, no net.init).
  harness.ownerChanged();
  await flushMicrotasks();
  assert.deepEqual(events, [], 'post-unmount ownerChanged must not reopen speech or call loadNetwork');

  // @Monitor must observe model replacement as well as profile/connected/features.
  assert.match(src, /@Monitor\([^)]*['"]model['"][^)]*\)\s*ownerChanged/);
});

test('saveTerms resolving after dismissing glossary and opening another sheet does not slam shut the new sheet', async () => {
  const saveGate = deferred();
  const { harness, speech } = loadHarness({
    onChoose: async () => {
      speech.saving = true;
      try {
        return await saveGate.promise;
      } finally {
        speech.saving = false;
      }
    }
  });
  harness.aboutToAppear();
  await flushMicrotasks();

  // Open glossary, tap Save (in flight).
  harness.editTerms();
  harness.draft = 'new-term';
  const saving = harness.saveTerms();
  await flushMicrotasks();
  assert.equal(harness.modal, true);

  // User dismisses glossary sheet and opens quiet-reminder sheet on the SAME Hub scope.
  if (typeof harness.openModal === 'function') {
    harness.openModal('quiet');
  } else {
    harness.modal = false;
    harness.panel = '';
    harness.draft = '';
    harness.panel = 'quiet';
    harness.modal = true;
  }
  assert.equal(harness.modal, true);
  assert.equal(harness.panel, 'quiet');

  // Earlier glossary save finishes -> MUST NOT close the newly opened quiet sheet!
  saveGate.resolve(true);
  await saving;
  assert.equal(harness.modal, true, 'stale saveTerms completion must not close a replacement modal sheet');
  assert.equal(harness.panel, 'quiet');
  harness.aboutToDisappear();
});

test('provider and guard modal choices are fenced by modal revision/scope and block duplicate concurrent taps', async () => {
  const providerGate = deferred();
  const guardGate = deferred();
  let providerCalls = 0;
  let guardCalls = 0;
  const { harness, speech, src } = loadHarness({
    onChoose: async (key) => {
      if (key === 'meeting_transcription_extension') {
        providerCalls++;
        speech.saving = true;
        try { return await providerGate.promise; } finally { speech.saving = false; }
      }
      return true;
    },
    onChooseGuard: async () => {
      guardCalls++;
      speech.guardSaving = true;
      try { return await guardGate.promise; } finally { speech.guardSaving = false; }
    }
  });
  harness.aboutToAppear();
  await flushMicrotasks();

  assert.equal(typeof harness.chooseProvider, 'function', 'PhoneMeetingServices must expose fenced chooseProvider');
  assert.equal(typeof harness.chooseGuardOption, 'function', 'PhoneMeetingServices must expose fenced chooseGuardOption');
  assert.match(src, /this\.chooseProvider\(service\.ref\)/);
  assert.match(src, /this\.chooseGuardOption\(field,\s*minutes\)/);

  // Rapid double-tap on provider row -> only one choose() call.
  harness.openModal('providers');
  const p1 = harness.chooseProvider('ext-1');
  const p2 = harness.chooseProvider('ext-1');
  await flushMicrotasks();
  assert.equal(providerCalls, 1, 'rapid double-tap on provider must not fire duplicate speech.choose');

  // Switch sheet to glossary while provider choose is still in flight -> resolving p1 must not close glossary.
  harness.editTerms();
  providerGate.resolve(true);
  await Promise.all([p1, p2]);
  assert.equal(harness.modal, true, 'stale provider choice must not close replacement glossary modal');
  assert.equal(harness.panel, 'glossary');

  // Rapid double-tap on guard row + switch sheet to limit while quiet choice is in flight.
  harness.openModal('quiet');
  const g1 = harness.chooseGuardOption('meeting_quiet_minutes', 30);
  const g2 = harness.chooseGuardOption('meeting_quiet_minutes', 30);
  await flushMicrotasks();
  assert.equal(guardCalls, 1, 'rapid double-tap on guard option must not fire duplicate speech.chooseGuard');

  harness.openModal('limit');
  guardGate.resolve(true);
  await Promise.all([g1, g2]);
  assert.equal(harness.modal, true, 'stale quiet guard choice must not close replacement limit modal');
  assert.equal(harness.panel, 'limit');

  harness.aboutToDisappear();
});

test('50-seed deterministic interleaving: modal panels and networkBusy remain fenced across switches and unmount', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    let rng = (seed * 2654435761) >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const pending = [];
    const { harness, model, speech } = loadHarness({
      onInitNetwork: () => {
        const g = deferred();
        pending.push({ kind: 'init', g });
        return g.promise;
      },
      onSetWifi: () => {
        const g = deferred();
        pending.push({ kind: 'wifi', g });
        return g.promise;
      },
      onChoose: async (key) => {
        const g = deferred();
        speech.saving = true;
        pending.push({ kind: 'choose', key, g });
        try { return await g.promise; } finally { speech.saving = false; }
      },
      onChooseGuard: async (field) => {
        const g = deferred();
        speech.guardSaving = true;
        pending.push({ kind: 'guard', field, g });
        try { return await g.promise; } finally { speech.guardSaving = false; }
      }
    });

    harness.aboutToAppear();
    for (let step = 0; step < 18; step++) {
      const op = nextInt(9);
      if (op === 0) {
        harness.editTerms();
        harness.draft = `draft-${step}`;
      } else if (op === 1) {
        if (typeof harness.openModal === 'function') harness.openModal('providers');
        else { harness.panel = 'providers'; harness.modal = true; }
      } else if (op === 2) {
        if (typeof harness.openModal === 'function') harness.openModal('quiet');
        else { harness.panel = 'quiet'; harness.modal = true; }
      } else if (op === 3) {
        void harness.saveTerms();
      } else if (op === 4 && typeof harness.chooseProvider === 'function') {
        void harness.chooseProvider('ext-1');
      } else if (op === 5 && typeof harness.chooseGuardOption === 'function') {
        void harness.chooseGuardOption('meeting_quiet_minutes', 20);
      } else if (op === 6) {
        model._setScope(model.scope() === 'hub-1/mgr' ? 'hub-2/mgr' : 'hub-1/mgr');
        harness.ownerChanged();
      } else if (op === 7) {
        void harness.setWifi(step % 2 === 0);
      } else if (op === 8 && pending.length > 0) {
        const idx = nextInt(pending.length);
        const item = pending.splice(idx, 1)[0];
        const panelBefore = harness.panel;
        const modalBefore = harness.modal;
        if (item.kind === 'choose' || item.kind === 'guard') {
          item.g.resolve(nextInt(4) !== 0);
        } else if (nextInt(4) === 0) {
          item.g.reject(new Error('err'));
        } else {
          item.g.resolve(true);
        }
        await flushMicrotasks();
        // A stale glossary/provider completion must never close an unrelated active quiet/limit sheet.
        if (item.kind === 'choose' && item.key === 'meeting_glossary' && modalBefore && panelBefore === 'quiet') {
          assert.equal(harness.modal, true, `seed ${seed}: glossary save closed active quiet sheet`);
        }
      }
    }

    // Unmount and drain everything: modal must stay closed, draft empty, networkBusy false, and post-unmount ownerChanged must not reopen.
    harness.aboutToDisappear();
    harness.ownerChanged();
    while (pending.length > 0) {
      const item = pending.shift();
      if (item.kind === 'choose' || item.kind === 'guard') item.g.resolve(false);
      else if (nextInt(2) === 0) item.g.reject(new Error('cancelled'));
      else item.g.resolve(true);
      await flushMicrotasks();
    }
    assert.equal(harness.modal, false, `seed ${seed}: modal must remain closed after unmount`);
    assert.equal(harness.panel, '', `seed ${seed}: panel must remain empty after unmount`);
    assert.equal(harness.draft, '', `seed ${seed}: draft must be cleared on unmount`);
    assert.equal(harness.networkBusy, false, `seed ${seed}: networkBusy must be false after unmount`);
  }
});
