import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

globalThis.__wrSpoken = [];
globalThis.__wrDictations = [];

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.LocalizationKit', 'export const i18n = { getSystemLanguage: () => "en-US" };'],
  ['../design/Strings', 'export const tr = (k) => k;'],
  ['../platform/HubTransport', 'export class HttpFailure extends Error { constructor(status = 0, code = "failed") { super(code); this.status = status; this.code = code; this.userMessage = ""; } }'],
  ['../platform/NativeDictation', `
    export class NativeDictation {
      constructor(listener, source) {
        this.listener = listener;
        this.source = source;
        this.cancelled = false;
        this.startDeferred = Promise.withResolvers();
        globalThis.__wrDictations.push(this);
      }
      start() { return this.startDeferred.promise; }
      finish() {}
      cancel() { this.cancelled = true; }
    }
  `],
  ['../platform/NativeReadAloud', `
    export const nativeReadAloud = {
      speak: (_ctx, text, _title, id) => {
        globalThis.__wrSpoken.push({ text, id });
        return Promise.resolve(true);
      },
      stop: () => Promise.resolve()
    };
  `],
  ['./ClientModel', 'export class ClientModel {}'],
  ['./UrgentCallCenter', 'export const urgentCallCenter = { activeCall: undefined, hangUp: async () => {} };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'wr-fence-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('wr-fence-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('wr-fence-stub:'.length)), shortCircuit: true };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(source, { mode: 'transform' }), shortCircuit: true };
  }
});

const { WeeklyReviewModel } = await import('../entry/src/main/ets/models/WeeklyReviewModel.ets');

function makeReview(id, title) {
  return {
    id,
    state: 'ready',
    from: '2026-12-14',
    to: '2026-12-20',
    version: 1,
    title,
    updated_at: '2026-12-21T00:00:00Z',
    pages: [
      { kind: 'summary', title: 'Summary', lead: title, items: [], more: 0, measures: [], days: [], script: title },
      { kind: 'done', title: 'Done', lead: 'Highlights', items: [], more: 0, measures: [], days: [], script: 'Done' }
    ],
    sources: [],
    problem: ''
  };
}

function makeClient(hubId, call) {
  return {
    connected: true,
    demo: false,
    language: 'en',
    mainId: '',
    mainMachineId: '',
    selected: { machine: '', session: '', id: '' },
    scope: () => hubId + ':default',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === hubId + ':default',
    repo: () => ({ call })
  };
}

test('switching Hubs clears prior WeeklyReviewModel state and fences in-flight responses from the previous Hub', async () => {
  const store = new WeeklyReviewModel();

  let revA2Started;
  let releaseRevA2;
  let hubBListStarted;
  let releaseHubBList;
  const revA2InFlight = new Promise((resolve) => { revA2Started = resolve; });
  const revA2Gate = new Promise((resolve) => { releaseRevA2 = resolve; });
  const hubBListInFlight = new Promise((resolve) => { hubBListStarted = resolve; });
  const hubBListGate = new Promise((resolve) => { releaseHubBList = resolve; });

  const hubA = makeClient('hub-a', async (path) => {
    if (path === '/api/v1/weekly-reviews') {
      return { reviews: [makeReview('rev-a-1', 'Hub A Week 1')] };
    }
    if (path === '/api/v1/weekly-reviews/rev-a-1') {
      return makeReview('rev-a-1', 'Hub A Week 1');
    }
    if (path === '/api/v1/weekly-reviews/rev-a-2') {
      revA2Started();
      await revA2Gate;
      return makeReview('rev-a-2', 'Hub A Week 2');
    }
    if (path === '/api/v1/weekly-review/settings') {
      return { enabled: true, weekday: 5, hour: 17, minute: 0, call_mode: 'ring', sources: ['todos'] };
    }
    return {};
  });

  const hubB = makeClient('hub-b', async (path) => {
    if (path === '/api/v1/weekly-reviews') {
      hubBListStarted();
      await hubBListGate;
      return { reviews: [makeReview('rev-b-1', 'Hub B Week 1')] };
    }
    if (path === '/api/v1/weekly-reviews/rev-b-1') {
      return makeReview('rev-b-1', 'Hub B Week 1');
    }
    if (path === '/api/v1/weekly-review/settings') {
      return { enabled: false, weekday: 1, hour: 9, minute: 0, call_mode: 'notify', sources: ['assistant'] };
    }
    return {};
  });

  await store.loadAll(hubA);
  assert.equal(store.selected?.id, 'rev-a-1');
  assert.equal(store.reviews.length, 1);
  assert.equal(store.settings?.enabled, true);

  // Start an in-flight read on Hub A, then switch to Hub B.
  const staleHubARead = store.loadReview(hubA, 'rev-a-2');
  await revA2InFlight;

  store.bind(hubB);
  assert.equal(store.selected, undefined, 'bind() to another Hub must clear prior selected review');
  assert.deepEqual(store.reviews, [], 'bind() to another Hub must clear prior reviews list');
  assert.equal(store.settings, undefined, 'bind() to another Hub must clear prior settings');

  const loadHubB = store.loadAll(hubB);
  await hubBListInFlight;
  assert.equal(store.loading, true);

  // Stale Hub A response resolves while Hub B is still loading.
  releaseRevA2();
  await staleHubARead;

  assert.equal(store.selected, undefined, 'stale Hub A loadReview must not leak into Hub B');
  assert.equal(store.loading, true, 'stale Hub A finally block must not clear Hub B loading state');

  releaseHubBList();
  await loadHubB;
  assert.equal(store.selected?.id, 'rev-b-1');
  assert.equal(store.reviews[0]?.id, 'rev-b-1');
  assert.equal(store.loading, false);
});

test('out-of-order WeeklyReviewModel.loadReview calls do not overwrite newer selected review or reset slideIndex', async () => {
  const store = new WeeklyReviewModel();

  let rev1Started;
  let releaseRev1;
  const rev1InFlight = new Promise((resolve) => { rev1Started = resolve; });
  const rev1Gate = new Promise((resolve) => { releaseRev1 = resolve; });

  const client = makeClient('hub-1', async (path) => {
    if (path === '/api/v1/weekly-reviews/rev-1') {
      rev1Started();
      await rev1Gate;
      return makeReview('rev-1', 'Older Week');
    }
    if (path === '/api/v1/weekly-reviews/rev-2') {
      return makeReview('rev-2', 'Newer Week');
    }
    return {};
  });

  const slowRead = store.loadReview(client, 'rev-1');
  await rev1InFlight;

  const fastRead = await store.loadReview(client, 'rev-2');
  assert.equal(fastRead?.id, 'rev-2');
  assert.equal(store.selected?.id, 'rev-2');
  store.turnToSlide(1);
  assert.equal(store.slideIndex, 1);

  releaseRev1();
  await slowRead;

  assert.equal(store.selected?.id, 'rev-2', 'older slower loadReview must not overwrite newer selected review');
  assert.equal(store.slideIndex, 1, 'older slower loadReview must not reset slideIndex');
});

test('in-flight askOpenQuestion settling after stopWalkthrough or Hub switch does not speak aloud or overwrite new Hub detour', async () => {
  globalThis.__wrSpoken.length = 0;
  const store = new WeeklyReviewModel();

  const hubAPostStarted = Promise.withResolvers();
  const hubAPostGate = Promise.withResolvers();
  const hubBPostStarted = Promise.withResolvers();
  const hubBPostGate = Promise.withResolvers();

  const hubA = {
    ...makeClient('hub-a', async (_path, method) => {
      if (method === 'POST') {
        hubAPostStarted.resolve();
        await hubAPostGate.promise;
        return { ok: true };
      }
      return {};
    }),
    mainMachineId: 'm-a',
    mainId: 'conv-a'
  };
  const hubB = {
    ...makeClient('hub-b', async (_path, method) => {
      if (method === 'POST') {
        hubBPostStarted.resolve();
        await hubBPostGate.promise;
        return { ok: true };
      }
      return {};
    }),
    mainMachineId: 'm-b',
    mainId: 'conv-b'
  };

  store.startWalkthrough(hubA, makeReview('rev-a', 'Hub A Review'));
  const spokenBeforeDetour = globalThis.__wrSpoken.length;
  const staleDetour = store.askOpenQuestion(hubA, 'What slipped on Hub A?');
  await hubAPostStarted.promise;

  // Switch to Hub B and start a new detour while Hub A detour POST is still pending.
  store.startWalkthrough(hubB, makeReview('rev-b', 'Hub B Review'));
  const hubBDetour = store.askOpenQuestion(hubB, 'Status on Hub B?');
  await hubBPostStarted.promise;
  const spokenBeforeHubASettle = globalThis.__wrSpoken.length;
  const captionsBeforeHubASettle = store.captions.length;

  hubAPostGate.resolve();
  const staleResult = await staleDetour;

  assert.equal(staleResult, '', 'stale Hub A detour must return empty after Hub switch');
  assert.equal(store.detourPending, true, 'stale Hub A detour must not clear Hub B detourPending');
  assert.equal(store.detourAnswer, '', 'stale Hub A detour must not write Hub B detourAnswer');
  assert.equal(store.captions.length, captionsBeforeHubASettle, 'stale Hub A detour must not inject captions into Hub B');
  assert.equal(
    globalThis.__wrSpoken.length,
    spokenBeforeHubASettle,
    'stale Hub A detour must not trigger read-aloud after Hub switch'
  );

  // Stop walkthrough while Hub B detour is in flight; Hub B settlement must also stay silent.
  await store.stopWalkthrough();
  assert.equal(store.detourPending, false);
  const spokenAfterStop = globalThis.__wrSpoken.length;
  const captionsAfterStop = store.captions.length;

  hubBPostGate.resolve();
  const stoppedResult = await hubBDetour;
  assert.equal(stoppedResult, '', 'detour settling after stopWalkthrough must return empty');
  assert.equal(store.detourAnswer, '', 'detour settling after stopWalkthrough must not populate detourAnswer');
  assert.equal(store.captions.length, captionsAfterStop, 'detour settling after stopWalkthrough must not append captions');
  assert.equal(
    globalThis.__wrSpoken.length,
    spokenAfterStop,
    'detour settling after stopWalkthrough must not speak aloud'
  );
  assert.ok(spokenBeforeDetour >= 1);
});

test('stale NativeDictation callbacks and start rejection after stopWalkthrough/restart do not fire commands or clear active listening', async () => {
  globalThis.__wrSpoken.length = 0;
  globalThis.__wrDictations.length = 0;
  const store = new WeeklyReviewModel();

  const hub = makeClient('hub-a', async () => ({}));
  store.bind(hub, {});
  store.startWalkthrough(hub, makeReview('rev-a', 'Weekly Review'));
  store.startVoiceCommandListen(hub);
  assert.equal(store.voiceListening, true);
  assert.equal(globalThis.__wrDictations.length, 1);
  const run1 = globalThis.__wrDictations[0];

  // Stop walkthrough, start a fresh walkthrough and a fresh dictation run2.
  await store.stopWalkthrough();
  store.startWalkthrough(hub, makeReview('rev-a', 'Weekly Review'));
  store.startVoiceCommandListen(hub);
  assert.equal(store.voiceListening, true);
  assert.equal(globalThis.__wrDictations.length, 2);
  const run2 = globalThis.__wrDictations[1];

  const spokenBeforeStale = globalThis.__wrSpoken.length;

  // Stale run1 emits late completed("next") and late start rejection.
  run1.listener.completed('next');
  run1.startDeferred.reject(new Error('cancelled'));
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(store.slideIndex, 0, 'stale dictation completed callback must not advance slide');
  assert.equal(store.voiceListening, true, 'stale dictation callback/rejection must not clear active run2 voiceListening');
  assert.equal(globalThis.__wrSpoken.length, spokenBeforeStale, 'stale dictation callback must not speak a slide');

  // Active run2 still works and cleans up properly.
  run2.startDeferred.resolve();
  run2.listener.preview('checking');
  assert.equal(store.voicePreview, 'checking');
  await store.stopWalkthrough();
  assert.equal(store.voiceListening, false);
});
