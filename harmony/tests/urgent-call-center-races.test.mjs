import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

globalThis.__uccRSpoken = [];
globalThis.__uccRSeq = 0;
globalThis.__uccRStops = 0;
globalThis.__uccRVoipStates = [];
globalThis.__uccRReportIncomingImpl = null;
globalThis.__uccRReportStateImpl = null;

const stubs = new Map([
  ['@kit.ArkTS', 'export const util = { generateRandomUUID: () => "race-op-" + (++globalThis.__uccRSeq) };'],
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.LocalizationKit', 'export const i18n = { getSystemLanguage: () => "en-US" };'],
  ['../design/Strings', 'export const tr = (k) => k;'],
  ['../platform/HubTransport', 'export class HttpFailure extends Error { constructor(status = 0, code = "failed") { super(code); this.status = status; this.code = code; } }'],
  ['../platform/NativeDictation', 'export class NativeDictation { constructor(listener) { this.listener = listener; } start() { return Promise.resolve(); } finish() {} cancel() {} }'],
  ['../platform/NativeReadAloud', `export const nativeReadAloud = {
    speak: async (_ctx, text) => { globalThis.__uccRSpoken.push(text); },
    stop: async () => { globalThis.__uccRStops++; }
  };`],
  ['../platform/NativeVoipCall', `export const nativeVoipCall = {
    setCallbacks() {},
    reportIncomingCall: async (ctx, id, title) => {
      if (globalThis.__uccRReportIncomingImpl) return globalThis.__uccRReportIncomingImpl(ctx, id, title);
      return { systemCallUiShown: true };
    },
    reportCallStateChange: async (id, state) => {
      globalThis.__uccRVoipStates.push({ id, state });
      if (globalThis.__uccRReportStateImpl) return globalThis.__uccRReportStateImpl(id, state);
    },
    reportAudioEvent: async () => {}
  };`],
  ['./ClientModel', 'export class ClientModel {}']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'ucc-races-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('ucc-races-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('ucc-races-stub:'.length)), shortCircuit: true };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
  }
});

const { UrgentCallCenter } = await import('../entry/src/main/ets/models/UrgentCallCenter.ets');

async function flushMicrotasks(rounds = 15) {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve();
  }
}

function mulberry32(seed) {
  let a = seed >>> 0;
  return () => {
    a |= 0;
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function makeCallInfo(id, title = 'Urgent Call', overrides = {}) {
  return {
    id,
    title,
    body: 'Needs confirmation',
    why: 'rule',
    happening: 'Action waiting',
    machine_id: 'm1',
    conversation_id: 'conv1',
    interaction_id: '',
    review: '',
    state: 'ringing',
    attempt: 1,
    max_seconds: 60,
    created_at: '2026-12-21T18:00:00Z',
    ...overrides
  };
}

function makeModel(scope, callImpl) {
  const state = { connected: true, generation: 1, scope };
  const model = {
    get connected() { return state.connected; },
    demo: false,
    language: 'en',
    pendingDecisions: [],
    decision: undefined,
    scope: () => state.scope,
    connectionGeneration: () => state.generation,
    owns: (g, s) => state.connected && g === state.generation && s === state.scope,
    refreshDecisions: async () => {},
    repo: () => ({ call: (path, method = 'GET', body = {}) => callImpl(path, method, body, state) })
  };
  return { model, state };
}

test('remote call-ended WS event fences answerCall while disconnecting VoIP so cancelled call never activates', async (t) => {
  globalThis.__uccRSpoken.length = 0;
  globalThis.__uccRVoipStates.length = 0;
  const disconnectGate = Promise.withResolvers();
  globalThis.__uccRReportStateImpl = async (_id, state) => {
    if (state === 'disconnected') return disconnectGate.promise;
  };
  t.after(() => { globalThis.__uccRReportStateImpl = null; });

  const center = new UrgentCallCenter();
  t.after(() => { center.clearTimers(); });

  const posted = [];
  const { model } = makeModel('hub-a:work', async (path, method, body) => {
    if (method === 'POST') posted.push({ path, state: body?.state });
    return makeCallInfo('call-1', 'Deploy');
  });

  await center.ringIncoming(model, 'call-1', makeCallInfo('call-1', 'Deploy'));

  // Remote device ends/cancels the ringing call; reportCallStateChange('disconnected') is awaiting.
  const remoteCancel = center.receiveUrgentCallEvent(model, { type: 'urgent_call', id: 'call-1', state: 'ended' });
  await flushMicrotasks();

  // User taps Answer in that window: must be blocked because call-1 is already ending!
  await center.answerCall();
  disconnectGate.resolve();
  await remoteCancel;

  assert.equal(posted.some((p) => p.state === 'answered'), false, 'answerCall must not POST answered for a call being cancelled by WS');
  assert.equal(center.phase, 'idle');
  assert.equal(center.elapsedTimer, -1);
  assert.equal(center.maxDurationTimer, -1);
});

test('ringIncoming stops prior TTS and disconnects orphaned VoIP call if cancelled while reportIncomingCall is in flight', async (t) => {
  globalThis.__uccRSpoken.length = 0;
  globalThis.__uccRStops = 0;
  globalThis.__uccRVoipStates.length = 0;
  const incomingGate = Promise.withResolvers();
  let holdNextIncoming = false;
  globalThis.__uccRReportIncomingImpl = async () => {
    if (holdNextIncoming) {
      holdNextIncoming = false;
      return incomingGate.promise;
    }
    return { systemCallUiShown: true };
  };
  t.after(() => { globalThis.__uccRReportIncomingImpl = null; });

  const center = new UrgentCallCenter();
  t.after(() => { center.clearTimers(); });
  const { model } = makeModel('hub-a:work', async () => makeCallInfo('call-a', 'Call A'));

  await center.ringIncoming(model, 'call-a', makeCallInfo('call-a', 'Call A'));
  await center.answerCall();
  const stopsBeforeReplace = globalThis.__uccRStops;

  // Call B replaces Call A while Call A was active/speaking; must stop prior nativeReadAloud.
  holdNextIncoming = true;
  const ringB = center.ringIncoming(model, 'call-b', makeCallInfo('call-b', 'Call B'));
  await flushMicrotasks();
  assert.ok(globalThis.__uccRStops > stopsBeforeReplace, 'ringIncoming replacing a call must stop prior read-aloud TTS');

  // While Call B's reportIncomingCall is still in flight, Call B is declined/hung up.
  await center.declineCall();
  globalThis.__uccRVoipStates.length = 0;

  // Now Call B's reportIncomingCall finally resolves after declineCall already tore down state.
  incomingGate.resolve({ systemCallUiShown: true });
  assert.equal(await ringB, false);
  assert.ok(
    globalThis.__uccRVoipStates.some((e) => e.id === 'call-b' && e.state === 'disconnected'),
    'cancelled ringIncoming resolving late must disconnect orphaned CallServiceKit/AVSession call'
  );
  assert.equal(center.phase, 'idle');
});

test('applyTurnOutcome does not speak after hangUp while resolveCardOnHub or forwardWordsToConversation is in flight', async (t) => {
  globalThis.__uccRSpoken.length = 0;
  const forwardGate = Promise.withResolvers();
  const center = new UrgentCallCenter();
  t.after(() => { center.clearTimers(); });

  const { model } = makeModel('hub-a:work', async (path, method) => {
    if (method === 'POST' && path.endsWith('/messages')) {
      return forwardGate.promise;
    }
    return {};
  });

  await center.ringIncoming(model, 'call-fwd', makeCallInfo('call-fwd', 'Forward Call'));
  await center.answerCall();
  globalThis.__uccRSpoken.length = 0;

  // Owner speaks a message to forward to the conversation; POST /messages stays in flight.
  const turning = center.submitSpokenOrTyped('deploy after lunch');
  await flushMicrotasks();

  // Owner hangs up before POST /messages resolves.
  await center.hangUp();
  assert.equal(center.phase, 'idle');

  forwardGate.resolve({ ok: true });
  await turning;

  assert.deepEqual(globalThis.__uccRSpoken, [], 'must not speak urgent_call_forwarded_prompt after hangUp');
  assert.equal(center.phase, 'idle');
});

test('bind() across Hub/scope switch clears stale liveCalls/feedback and fences in-flight fetchUrgentCall and submitCallFeedback', async (t) => {
  const fetchGateA = Promise.withResolvers();
  const feedbackGateA = Promise.withResolvers();
  const center = new UrgentCallCenter();
  t.after(() => { center.clearTimers(); });

  const hubA = makeModel('hub-a:work', async (path, method) => {
    if (method === 'GET' && path === '/api/v1/assistant/live-calls') {
      return { calls: [{ id: 'live-a', machine_id: 'm1', session_id: 's1', title: 'Hub A Call', kind: 'voice', here: false, ending: false }] };
    }
    if (method === 'GET' && path.endsWith('/calls/call-from-a')) {
      return fetchGateA.promise;
    }
    if (method === 'POST' && path.includes('/feedback')) {
      return feedbackGateA.promise;
    }
    return {};
  });
  const hubB = makeModel('hub-b:personal', async () => ({ calls: [] }));

  center.bind(hubA.model, {});
  await center.refreshLiveCalls(hubA.model);
  assert.equal(center.liveCalls.length, 1);

  const ringA = center.ringIncoming(hubA.model, 'call-from-a');
  const fbA = center.submitCallFeedback(hubA.model, 'call-old-a', 'too_urgent');
  await flushMicrotasks();

  // User switches to Hub B.
  center.bind(hubB.model, {});
  assert.deepEqual(center.liveCalls, [], 'switching Hubs via bind() must clear previous Hub liveCalls');

  // Hub A's in-flight fetchUrgentCall and submitCallFeedback resolve late.
  fetchGateA.resolve(makeCallInfo('call-from-a', 'Stale Hub A Call'));
  feedbackGateA.resolve({ feedback: 'too_urgent', auto_tightened: true });
  assert.equal(await ringA, false, 'stale Hub A fetchUrgentCall must not ring after switching to Hub B');
  await fbA;

  assert.equal(center.activeCall, undefined, 'Hub A call must not appear after bind(Hub B)');
  assert.equal(center.feedbackSubmitted, '', 'stale Hub A feedback must not write into Hub B state');
  assert.equal(center.feedbackAutoTightened, false);
});

test('seeded interleaving property: concurrent rings, cancels, answers, turns, hangUps, and Hub switches never leak timers or post-hangup speech', async (t) => {
  const SEEDS = 50;
  const STEPS = 30;
  globalThis.__uccRReportIncomingImpl = null;
  globalThis.__uccRReportStateImpl = null;

  for (let seed = 1; seed <= SEEDS; seed++) {
    globalThis.__uccRSpoken.length = 0;
    const rand = mulberry32(seed * 2654435761 + 97);
    const pending = [];
    let draining = false;
    let callNum = 0;

    const handleCall = (scope, path, method) => {
      if (draining) {
        if (method === 'GET' && path.includes('/calls/')) return Promise.resolve(makeCallInfo(path.split('/').pop()));
        if (method === 'GET' && path.endsWith('/live-calls')) return Promise.resolve({ calls: [] });
        if (path.includes('/feedback')) return Promise.resolve({ feedback: 'helpful', auto_tightened: false });
        return Promise.resolve({ ok: true });
      }
      const gate = Promise.withResolvers();
      pending.push({ scope, path, method, gate });
      return gate.promise;
    };

    const hubA = makeModel('hub-a:work', (p, m) => handleCall('hub-a:work', p, m));
    const hubB = makeModel('hub-b:personal', (p, m) => handleCall('hub-b:personal', p, m));
    let activeHub = hubA;

    const center = new UrgentCallCenter();
    center.bind(activeHub.model, {});
    const ops = [];
    let activeId = '';

    const settleOne = async (idx) => {
      const [item] = pending.splice(idx, 1);
      if (rand() < 0.25) {
        item.gate.reject(new Error('network'));
      } else if (item.method === 'GET' && item.path.includes('/calls/')) {
        item.gate.resolve(makeCallInfo(item.path.split('/').pop()));
      } else if (item.method === 'GET' && item.path.endsWith('/live-calls')) {
        item.gate.resolve({ calls: [{ id: 'lc-' + item.scope, machine_id: 'm', session_id: 's', title: item.scope, kind: 'voice', here: false, ending: false }] });
      } else if (item.path.includes('/feedback')) {
        item.gate.resolve({ feedback: 'helpful', auto_tightened: false });
      } else {
        item.gate.resolve({ ok: true });
      }
      await flushMicrotasks(4);
    };

    for (let step = 0; step < STEPS; step++) {
      const r = rand();
      if (r < 0.16) {
        activeId = 'c-' + seed + '-' + (++callNum);
        ops.push(center.receiveUrgentCallEvent(activeHub.model, { type: 'urgent_call', id: activeId, state: 'ringing' }));
      } else if (r < 0.28 && activeId) {
        ops.push(center.receiveUrgentCallEvent(activeHub.model, { type: 'urgent_call', id: activeId, state: 'ended' }));
      } else if (r < 0.40) {
        ops.push(center.answerCall());
      } else if (r < 0.50) {
        ops.push(center.hangUp());
      } else if (r < 0.58) {
        ops.push(center.declineCall());
      } else if (r < 0.66) {
        ops.push(center.submitSpokenOrTyped('tell the agent ok'));
      } else if (r < 0.74) {
        ops.push(center.refreshLiveCalls(activeHub.model));
      } else if (r < 0.80) {
        activeHub = activeHub === hubA ? hubB : hubA;
        center.bind(activeHub.model, {});
        assert.deepEqual(center.liveCalls, [], `seed=${seed} step=${step}: bind() across Hubs must clear prior liveCalls`);
      } else if (pending.length > 0) {
        await settleOne(Math.floor(rand() * pending.length));
      }
      await flushMicrotasks(2);
    }

    // End any remaining call, drain all pending ops, and assert clean idle quiescence.
    ops.push(center.hangUp());
    draining = true;
    while (pending.length > 0) {
      await settleOne(Math.floor(rand() * pending.length));
    }
    await Promise.allSettled(ops);
    await flushMicrotasks(10);
    // Final hangUp in case a late fetch resolved just before drain finished.
    await center.hangUp();
    await flushMicrotasks(5);

    assert.equal(center.phase, 'idle', `seed=${seed}: phase must settle idle`);
    assert.equal(center.activeCall, undefined, `seed=${seed}: activeCall must be undefined when idle`);
    assert.equal(center.ringTimer, -1, `seed=${seed}: ringTimer leaked`);
    assert.equal(center.elapsedTimer, -1, `seed=${seed}: elapsedTimer leaked`);
    assert.equal(center.maxDurationTimer, -1, `seed=${seed}: maxDurationTimer leaked`);
    center.clearTimers();
  }
});
