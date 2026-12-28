import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

globalThis.__uccSpoken = [];
globalThis.__uccSeq = 0;
globalThis.__uccVoipStates = [];
globalThis.__uccDictations = [];
globalThis.__uccDictationStartImpl = null;

const stubs = new Map([
  ['@kit.ArkTS', 'export const util = { generateRandomUUID: () => "turn-" + (++globalThis.__uccSeq) };'],
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.LocalizationKit', 'export const i18n = { getSystemLanguage: () => "en-US" };'],
  ['../design/Strings', 'export const tr = (k) => k;'],
  ['../platform/HubTransport', 'export class HttpFailure extends Error { constructor(status = 0, code = "failed") { super(code); this.status = status; this.code = code; } }'],
  ['../platform/NativeDictation', `export class NativeDictation {
    constructor(listener, tag) {
      this.listener = listener;
      this.tag = tag;
      this.cancelled = false;
      globalThis.__uccASR = listener;
      globalThis.__uccDictations.push(this);
    }
    start(ctx, locale) {
      if (globalThis.__uccDictationStartImpl) return globalThis.__uccDictationStartImpl(this, ctx, locale);
      return Promise.resolve();
    }
    finish() {}
    cancel() { this.cancelled = true; }
  }`],
  ['../platform/NativeReadAloud', 'export const nativeReadAloud = { speak: async (_ctx, text) => { globalThis.__uccSpoken.push(text); }, stop: async () => {} };'],
  ['../platform/NativeVoipCall', 'export const nativeVoipCall = { setCallbacks() {}, reportIncomingCall: async () => ({ systemCallUiShown: false }), reportCallStateChange: async (id, state) => { globalThis.__uccVoipStates.push({ id, state }); await globalThis.__uccState?.(id, state); }, reportAudioEvent: async () => {} };'],
  ['./ClientModel', 'export class ClientModel {}']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'ucc-fence-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('ucc-fence-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('ucc-fence-stub:'.length)), shortCircuit: true };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
  }
});

const { UrgentCallCenter } = await import('../entry/src/main/ets/models/UrgentCallCenter.ets');

function makeCallInfo(id, title = 'Urgent Call') {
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
    created_at: '2026-12-21T18:00:00Z'
  };
}

function makeModel(call) {
  return {
    connected: true,
    demo: false,
    language: 'en',
    pendingDecisions: [],
    decision: undefined,
    scope: () => 'hub-1:default',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub-1:default',
    refreshDecisions: async () => {},
    repo: () => ({ call })
  };
}

test('UrgentCallCenter.answerCall does not leak timers or speak intro when hung up during reportCallState', async (t) => {
  globalThis.__uccSpoken.length = 0;
  const center = new UrgentCallCenter();
  t.after(() => {
    center.clearTimers();
  });

  let answerPostStarted;
  let releaseAnswerPost;
  const answerPostInFlight = new Promise((resolve) => { answerPostStarted = resolve; });
  const answerPostGate = new Promise((resolve) => { releaseAnswerPost = resolve; });

  const info = makeCallInfo('call-1', 'Deploy Approval');
  const model = makeModel(async (path, method, body) => {
    if (method === 'POST' && path.endsWith('/call-1/state') && body?.state === 'answered') {
      answerPostStarted();
      await answerPostGate;
      return { ...info, state: 'answered' };
    }
    return { ...info, state: body?.state || 'ended' };
  });

  await center.ringIncoming(model, 'call-1', info);
  const answering = center.answerCall();
  await answerPostInFlight;

  // User hangs up while POST /state { state: 'answered' } is still in flight.
  await center.hangUp();
  assert.equal(center.phase, 'idle');
  assert.equal(center.activeCall, undefined);

  // Now the in-flight answered POST resolves.
  releaseAnswerPost();
  await answering;

  assert.equal(globalThis.__uccSpoken.length, 0, 'answerCall must not speak Persona intro after hangUp');
  assert.equal(center.elapsedTimer, -1, 'answerCall must not leak elapsedTimer setInterval after hangUp');
  assert.equal(center.maxDurationTimer, -1, 'answerCall must not leak maxDurationTimer setTimeout after hangUp');
});

test('WS call-ended event during fetchUrgentCall cancels ringIncoming so a ghost call never rings', async (t) => {
  const center = new UrgentCallCenter();
  t.after(() => {
    center.clearTimers();
  });

  let fetchStarted;
  let releaseFetch;
  const fetchInFlight = new Promise((resolve) => { fetchStarted = resolve; });
  const fetchGate = new Promise((resolve) => { releaseFetch = resolve; });

  const model = makeModel(async (path, method) => {
    if (method === 'GET' && path.endsWith('/calls/call-ghost')) {
      fetchStarted();
      await fetchGate;
      return makeCallInfo('call-ghost', 'Ghost Call');
    }
    return {};
  });

  const ringing = center.receiveUrgentCallEvent(model, { type: 'urgent_call', id: 'call-ghost', state: 'ringing' });
  await fetchInFlight;

  // Another device answered or cancelled the call before GET /calls/call-ghost resolved.
  await center.receiveUrgentCallEvent(model, { type: 'urgent_call', id: 'call-ghost', state: 'ended' });

  releaseFetch();
  await ringing;

  assert.equal(center.activeCall, undefined, 'cancelled call must not start ringing when GET resolves late');
  assert.equal(center.overlayVisible, false);
  assert.equal(center.phase, 'idle');
});

test('hangUp finishing late after a newer call starts ringing does not wipe the newer call', async (t) => {
  const center = new UrgentCallCenter();
  t.after(() => {
    center.clearTimers();
  });

  let endOldStarted;
  let releaseEndOld;
  const endOldInFlight = new Promise((resolve) => { endOldStarted = resolve; });
  const endOldGate = new Promise((resolve) => { releaseEndOld = resolve; });

  const oldInfo = makeCallInfo('call-old', 'Old Call');
  const newInfo = makeCallInfo('call-new', 'New Call');
  const model = makeModel(async (path, method) => {
    if (method === 'POST' && path.endsWith('/call-old/state')) {
      endOldStarted();
      await endOldGate;
      return { ...oldInfo, state: 'declined' };
    }
    return {};
  });

  await center.ringIncoming(model, 'call-old', oldInfo);
  const hangingOld = center.hangUp();
  await endOldInFlight;

  // A newer incoming call arrives before call-old's declined POST settles.
  await center.ringIncoming(model, 'call-new', newInfo);
  assert.equal(center.activeCall?.id, 'call-new');

  releaseEndOld();
  await hangingOld;

  assert.equal(center.activeCall?.id, 'call-new', 'stale hangUp must not wipe a newer incoming call');
  assert.equal(center.phase, 'ringing');
});

test('stale refreshLiveCalls resolving after a newer refresh does not restore ended live calls', async () => {
  const center = new UrgentCallCenter();
  let getCount = 0;
  let get1Started;
  let releaseGet1;
  const get1InFlight = new Promise((resolve) => { get1Started = resolve; });
  const get1Gate = new Promise((resolve) => { releaseGet1 = resolve; });

  const model = makeModel(async (path, method) => {
    if (method === 'GET' && path === '/api/v1/assistant/live-calls') {
      getCount++;
      if (getCount === 1) {
        get1Started();
        await get1Gate;
        return { calls: [{ id: 'live-1', machine_id: 'm1', session_id: 's1', title: 'Old Call', kind: 'voice', here: false, ending: false }] };
      }
      return { calls: [] };
    }
    return {};
  });

  const stale = center.refreshLiveCalls(model);
  await get1InFlight;

  await center.refreshLiveCalls(model);
  assert.deepEqual(center.liveCalls, []);

  releaseGet1();
  await stale;
  assert.deepEqual(center.liveCalls, [], 'stale refreshLiveCalls must not restore ended calls');
});

test('realtime outbound call onEnded disconnects nativeVoipCall instead of leaking active VoIP/AVSession', async (t) => {
  globalThis.__uccVoipStates.length = 0;
  const center = new UrgentCallCenter();
  t.after(() => {
    center.clearTimers();
  });

  const info = makeCallInfo('call-rt', 'Realtime Urgent Call');
  const postedStates = [];
  const model = makeModel(async (path, method, body) => {
    if (method === 'POST' && path.endsWith('/call-rt/state')) {
      postedStates.push(body?.state);
      return { ...info, state: body?.state || 'ended' };
    }
    return {};
  });

  let capturedOnEnded = null;
  center.bind(model, {}, undefined, undefined, (_mid, _sid, outbound, onEnded) => {
    capturedOnEnded = onEnded;
    outbound.onOutcome('ready');
  });

  await center.ringIncoming(model, 'call-rt', info);
  await center.answerCall();
  assert.equal(center.callMode, 'realtime');
  assert.ok(capturedOnEnded, 'realtime handler must receive onEnded callback');

  // Realtime voice call finishes.
  capturedOnEnded(14, 'Approved by voice');
  await Promise.resolve();

  assert.equal(center.phase, 'idle');
  assert.ok(
    globalThis.__uccVoipStates.some((e) => e.id === 'call-rt' && e.state === 'disconnected'),
    'realtime onEnded must disconnect nativeVoipCall so system call UI and voice_call AVSession do not stay stuck active'
  );
  assert.ok(postedStates.includes('ended'));
});

test('stale NativeDictation rejection or late completion after mute/restart does not disable active dictation or leak speech into new call', async (t) => {
  globalThis.__uccDictations.length = 0;
  let rejectRun1;
  let startCount = 0;
  globalThis.__uccDictationStartImpl = () => {
    startCount++;
    if (startCount === 1) {
      return new Promise((_resolve, reject) => { rejectRun1 = reject; });
    }
    return Promise.resolve();
  };
  t.after(() => {
    globalThis.__uccDictationStartImpl = null;
  });

  const center = new UrgentCallCenter();
  t.after(() => {
    center.clearTimers();
  });

  const forwarded = [];
  const model = makeModel(async (path, method, body) => {
    if (method === 'POST' && path.endsWith('/state')) {
      return { ...makeCallInfo(path.split('/').at(-2)), state: body?.state || 'answered' };
    }
    if (method === 'POST' && path.endsWith('/messages')) {
      forwarded.push({ path, text: body?.text });
    }
    return {};
  });

  center.bind(model, {});
  await center.ringIncoming(model, 'call-a', makeCallInfo('call-a', 'Call A'));
  await center.answerCall();

  // Start dictation turn 1, then mute (cancels run 1) and unmute + start turn 2 before run 1's start() rejects.
  center.startListeningTurn();
  assert.equal(globalThis.__uccDictations.length, 1);
  const run1 = globalThis.__uccDictations[0];

  center.setMuted(true);
  center.setMuted(false);
  center.startListeningTurn();
  assert.equal(globalThis.__uccDictations.length, 2);
  assert.equal(center.listeningSpeech, true);
  assert.equal(center.tapOnly, false);

  // Stale run1 rejects late — must NOT clobber turn 2's listeningSpeech or force tapOnly=true.
  rejectRun1(new Error('cancelled_capturer'));
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(center.listeningSpeech, true, 'stale dictation start rejection must not clear listeningSpeech of the active run');
  assert.equal(center.tapOnly, false, 'stale dictation start rejection must not force tapOnly=true on the active run');

  // Switch to Call B; a late completed() callback from Call A's run1 must NOT submit speech into Call B.
  await center.hangUp();
  const callB = { ...makeCallInfo('call-b', 'Call B'), conversation_id: 'conv-b' };
  await center.ringIncoming(model, 'call-b', callB);
  await center.answerCall();

  run1.listener.completed('approve production deploy');
  await Promise.resolve();
  await Promise.resolve();

  assert.deepEqual(
    forwarded,
    [],
    'stale dictation completion from Call A must not submit text into Call B'
  );
});

// The production call state machine, read-back gate, dispatch and callbacks are all live.
// Only transport, native speech and time-consuming platform work are replaced.
const { HttpFailure } = await import('../platform/HubTransport');

async function answered(t, submit, withCard = true) {
  globalThis.__uccSpoken.length = 0;
  const center = new UrgentCallCenter();
  t.after(() => center.clearTimers());
  const info = { ...makeCallInfo('call-a'), interaction_id: withCard ? 'ix-a' : '' };
  const calls = [], reports = [];
  const model = makeModel(async (path, method, body, op, admit, ...rest) => {
    if (path.endsWith('/state')) {
      reports.push({ path, body });
      return { ...info, id: path.split('/').at(-2), state: body.state };
    }
    const entry = { path, method, body, op, admit, headers: rest[4] };
    calls.push(entry);
    return submit(entry);
  });
  if (withCard) model.pendingDecisions.push({
    id: 'ix-a', kind: 'permission', status: 'open', prompt: 'Review notes', options: [],
    raw: JSON.stringify({ created_at: info.created_at })
  });
  assert.equal(await center.ringIncoming(model, info.id, info), true);
  await center.answerCall();
  globalThis.__uccSpoken.length = 0;
  return { center, model, calls, reports, info };
}

function submitDeny(center) {
  center.decideApproval(false);
  assert.equal(center.phase, 'confirming');
  return center.confirmPending();
}

test('B18 read-back records no outcome and keeps the card until a positive receipt', async (t) => {
  const gate = Promise.withResolvers();
  const { center, calls, reports, info } = await answered(t, () => gate.promise);
  center.decideApproval(false);
  assert.equal(calls.length, 0);
  const pending = center.confirmPending();
  assert.equal(center.machine.outcome, '', 'local confirmation is not a delivery receipt');
  assert.equal(center.activeCard?.id, 'ix-a');
  await center.confirmPending();
  assert.equal(calls.length, 1);
  assert.equal(calls[0].headers?.['X-Persona-Interaction-Created-At'], info.created_at);
  gate.resolve({ ok: true });
  await pending;
  assert.equal(center.activeCard, undefined);
  assert.equal(center.machine.outcome, 'Deny');
  assert.equal(globalThis.__uccSpoken.at(-1), 'urgent_call_done_prompt');
  await center.hangUp();
  assert.equal(reports.at(-1).body.outcome, 'Deny');
});

for (const [status, result, expected] of [
  ['rejected', () => { throw new HttpFailure(400, 'invalid'); }, 'failed'],
  ['already answered', () => ({ ok: true, already: true }), 'settled'],
  ['expired', () => { throw new HttpFailure(410, 'gone'); }, 'settled'],
  ['ambiguous transport failure', () => { throw new Error('connection_closed'); }, 'unknown'],
  ['unknown receipt', () => { throw Object.assign(new HttpFailure(202, 'result_unknown'), { resultUnknown: true }); }, 'unknown'],
  ['queued answer', () => { throw new HttpFailure(409, 'answer_queued'); }, 'unknown'],
  ['unconfirmed answer', () => { throw new HttpFailure(409, 'unconfirmed'); }, 'unknown'],
  ['non-acknowledgement', () => ({ ok: false }), 'failed']
]) {
  test('B18 ' + status + ' must never report or speak success', async (t) => {
    const { center, calls, reports } = await answered(t, result);
    await submitDeny(center);
    assert.equal(globalThis.__uccSpoken.includes('urgent_call_done_prompt'), false);
    assert.equal(center.machine.outcome, '');
    assert.equal(center.turnState, expected);
    if (expected === 'settled') assert.equal(center.activeCard, undefined);
    else assert.equal(center.activeCard?.id, 'ix-a');
    center.decideApproval(false);
    if (expected === 'failed') assert.equal(center.phase, 'confirming');
    else await center.confirmPending();
    assert.equal(calls.length, 1, 'no automatic retries or replay of unconfirmed decisions');
    await center.hangUp();
    assert.ok(!reports.at(-1).body.outcome);
    assert.doesNotMatch(reports.at(-1).body.transcript || '', /urgent_call_done_prompt/);
  });
}

test('B18 old call response cannot speak into a new call or turn its decline into an answered hangup', async (t) => {
  const gate = Promise.withResolvers();
  const { center, model, calls, reports } = await answered(t, () => gate.promise, false);
  const oldTurn = center.submitSpokenOrTyped('first instruction');
  await center.hangUp();
  await center.ringIncoming(model, 'call-b', makeCallInfo('call-b'));
  gate.resolve({ ok: true });
  await oldTurn;
  assert.deepEqual(globalThis.__uccSpoken, []);
  assert.deepEqual(center.lines, []);
  assert.equal(center.phase, 'ringing');
  assert.equal(calls.length, 1);
  await center.hangUp();
  assert.equal(reports.at(-1).body.state, 'declined');
  assert.ok(!reports.at(-2).body.outcome);
});

test('B18 in-flight text cannot replay and a held receipt is not delivered', async (t) => {
  const gate = Promise.withResolvers();
  const { center, calls } = await answered(t, () => gate.promise, false);
  const first = center.submitSpokenOrTyped('text one');
  const second = center.submitSpokenOrTyped('text one');
  gate.resolve({ delivered: 'later', undelivered: { id: calls[0].op, state: 'waiting' } });
  await Promise.all([first, second]);
  assert.equal(calls.length, 1);
  assert.ok(calls[0].op);
  assert.equal(calls[0].op, calls[0].body.client_msg_id);
  assert.equal(center.machine.outcome, '');
  assert.equal(center.turnState, 'held');
  assert.equal(globalThis.__uccSpoken.includes('urgent_call_forwarded_prompt'), false);
});

test('B18 a connection generation change revokes a pending turn before acknowledgement', async (t) => {
  const gate = Promise.withResolvers();
  const { center, model, calls } = await answered(t, () => gate.promise);
  const first = submitDeny(center);
  model.connectionGeneration = () => 2;
  model.owns = () => false;
  gate.resolve({ ok: true });
  await first;
  assert.equal(globalThis.__uccSpoken.includes('urgent_call_done_prompt'), false);
  assert.equal(center.machine.outcome, '');
  assert.equal(calls[0].admit(), false);
  center.decideApproval(false);
  await center.confirmPending();
  assert.equal(calls.length, 1);
});

// Exercise the component's submit handler instead of testing a substitute for the UI boundary.
function typedReply(center, initial) {
  const src = readFileSync(new URL('../entry/src/main/ets/components/UrgentCallScreen.ets', import.meta.url), 'utf8');
  const method = src.slice(src.indexOf('  private submitTyped('), src.indexOf('  @Builder ringingBody()'));
  const init = src.match(/\.onChange\(\(val: string\) => \{ ([^}]+) \}\)/)[1];
  const display = src.match(/text: (this\.[\w.]+),\s*placeholder: tr\(this\.urgent\.pendingDecision/)[1];
  const cls = stripTypeScriptTypes('class Reply { ' + method + ' edit(val: string){' + init + '} read(){return ' + display + '} }');
  const Reply = Function('Haptics', cls + '; return Reply')({ tap() {} });
  const view = new Reply();
  view.urgent = center;
  if (initial !== undefined) view.edit(initial);
  return view;
}

test('B18 typed failure retains text after minimization and never announces delivery', async (t) => {
  const { center, calls } = await answered(t, () => { throw new HttpFailure(400, 'failed'); }, false);
  const view = typedReply(center, 'unsent text');
  view.submitTyped();
  await new Promise((r) => setImmediate(r));
  assert.equal(view.read(), 'unsent text');
  center.minimize();
  center.restore();
  assert.equal(typedReply(center).read(), 'unsent text');
  assert.equal(center.machine.outcome, '');
  assert.equal(calls.length, 1);
  assert.equal(globalThis.__uccSpoken.includes('urgent_call_forwarded_prompt'), false);
});

test('B18 only a matching positive text receipt consumes the submitted draft', async (t) => {
  const gate = Promise.withResolvers();
  const { center, calls } = await answered(t, () => gate.promise, false);
  const view = typedReply(center, 'A');
  view.submitTyped();
  assert.equal(view.read(), 'A');
  view.edit('AB');
  gate.resolve({ ok: true });
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 1);
  assert.equal(center.machine.outcome, 'A');
  assert.equal(view.read(), 'AB');
  assert.equal(globalThis.__uccSpoken.at(-1), 'urgent_call_forwarded_prompt');
  view.submitTyped();
  await new Promise((r) => setImmediate(r));
  assert.equal(view.read(), '');
});

test('B18 old native dictation callbacks cannot submit words into the next call', async (t) => {
  const { center, model, calls } = await answered(t, () => ({ ok: true }), false);
  center.abilityContext = {};
  center.startListeningTurn();
  const late = globalThis.__uccASR;
  await center.hangUp();
  await center.ringIncoming(model, 'call-b', makeCallInfo('call-b'));
  await center.answerCall();
  center.startListeningTurn();
  late.preview('first call');
  late.completed('words from old call');
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 0);
  assert.equal(center.speechPreview, '');
  assert.equal(center.listeningSpeech, true);
  globalThis.__uccASR.completed('next call');
  assert.equal(calls.length, 1);
  assert.equal(calls[0].body.text, 'next call');
});

test('B18 native disconnect of A finishing after B answers must report the transcript of A and preserve B', async (t) => {
  const { center, model, calls, reports } = await answered(t, () => ({ ok: true }), false);
  await center.submitSpokenOrTyped('A words');
  const gate = Promise.withResolvers();
  globalThis.__uccState = async (id, state) => {
    if (id === 'call-a' && state === 'disconnected') await gate.promise;
  };
  t.after(() => { delete globalThis.__uccState; });
  const hang = center.hangUp();
  await center.ringIncoming(model, 'call-b', makeCallInfo('call-b'));
  await center.answerCall();
  await center.submitSpokenOrTyped('B words');
  gate.resolve();
  await hang;
  const end = reports.find(r => r.path.endsWith('/call-a/state') && r.body.state === 'ended');
  assert.equal(end.body.outcome, 'A words');
  assert.doesNotMatch(end.body.transcript, /B words/);
  await center.submitSpokenOrTyped('B more');
  assert.equal(calls.length, 3);
});

test('B18 an uncertain report while answering never retries or presents a connected conversation', async (t) => {
  const center = new UrgentCallCenter();
  t.after(() => center.clearTimers());
  globalThis.__uccSpoken.length = 0;
  let attempts = 0;
  const model = makeModel(async () => {
    ++attempts;
    throw Object.assign(new HttpFailure(202, 'result_unknown'), { resultUnknown: true });
  });
  await center.ringIncoming(model, 'call-a', makeCallInfo('call-a'));
  await center.answerCall();
  assert.equal(attempts, 1);
  assert.equal(center.hasActiveCall(), false);
  assert.deepEqual(globalThis.__uccSpoken, []);
});

test('B18 losing the owner revokes reporting too, including hangup', async (t) => {
  const { center, model, reports } = await answered(t, () => ({ ok: true }), false);
  model.owns = () => false;
  await center.hangUp();
  assert.deepEqual(reports.map(r => r.body.state), ['answered']);
  assert.equal(center.hasActiveCall(), false);
});

test('B18 newer input wins even when identical after an edit and undo', async (t) => {
  const gate = Promise.withResolvers();
  const { center } = await answered(t, () => gate.promise, false);
  const view = typedReply(center, 'A');
  view.submitTyped();
  view.edit('AB');
  view.edit('A');
  gate.resolve({ ok: true });
  await new Promise((r) => setImmediate(r));
  center.minimize();
  center.restore();
  assert.equal(typedReply(center).read(), 'A');
});

test('B18 a failed typed answer restores the words, without reusing a confirmation', async (t) => {
  const { center, calls } = await answered(t, () => { throw new HttpFailure(400, 'invalid'); }, false);
  center.activeCall.interaction_id = 'q1';
  center.machine.attachCard({ id: 'q1', kind: 'question', question: 'What to do?', answerableHere: true, options: [], summary: '' });
  center.syncFromMachine();
  const view = typedReply(center, 'Add the notes');
  view.submitTyped();
  assert.equal(calls.length, 0);
  assert.equal(center.phase, 'confirming');
  await center.confirmPending();
  assert.equal(view.read(), 'Add the notes');
  assert.equal(center.pendingDecision, undefined);
  assert.equal(calls.length, 1);
});

test('B18 a terminal event revokes a pending receipt without ending a replacement call', async (t) => {
  const gate = Promise.withResolvers();
  const { center, model } = await answered(t, () => gate.promise);
  const decision = submitDeny(center);
  await center.receiveUrgentCallEvent(model, { type: 'urgent_call', id: 'call-a', state: 'ended' });
  gate.resolve({ ok: true });
  await decision;
  assert.equal(globalThis.__uccSpoken.includes('urgent_call_done_prompt'), false);
  assert.equal(center.hasActiveCall(), false);
  await center.ringIncoming(model, 'call-b', makeCallInfo('call-b'));
  await center.receiveUrgentCallEvent(model, { type: 'urgent_call', id: 'call-a', state: 'ended' });
  assert.equal(center.activeCall?.id, 'call-b');
});

test('B18 a tap retires the previous speech turn so a late final cannot count as read-back', async (t) => {
  const { center, calls } = await answered(t, () => ({ ok: true }));
  center.abilityContext = {};
  center.startListeningTurn();
  const prior = globalThis.__uccASR;
  center.decideApproval(false);
  prior.completed('confirm');
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 0);
  assert.equal(center.phase, 'confirming');
  await center.confirmPending();
  assert.equal(calls.length, 1);
});

test('B18 a switched owner cannot receive an older call report, even with a reused call ID', async (t) => {
  const { center, model, reports } = await answered(t, () => ({ ok: true }), false);
  const foreign = [];
  const other = makeModel(async path => { foreign.push(path); return {}; });
  other.scope = () => 'other';
  other.owns = (_g, s) => s === other.scope();
  await center.receiveUrgentCallEvent(other, { type: 'urgent_call', id: 'call-a', state: 'ended' });
  await center.submitSpokenOrTyped('same old call');
  await center.hangUp();
  assert.deepEqual(foreign, []);
  assert.equal(reports.at(-1).body.outcome, 'same old call');
});

test('P1 failed or non-ringing foreign ringing event never overwrites active call owner', async (t) => {
  const { center, model, calls, reports } = await answered(t, () => ({ ok: true }), false);
  for (const [label, handler, owns] of [
    ['fetch throws', async () => { throw new Error('network_down'); }, true],
    ['non-ringing call', async () => ({ ...makeCallInfo('call-foreign'), state: 'ended' }), true],
    ['mismatched id', async () => makeCallInfo('call-other'), true],
    ['stale owner', async () => makeCallInfo('call-foreign'), false]
  ]) {
    const foreignModel = makeModel(handler);
    foreignModel.scope = () => 'foreign-hub:default';
    foreignModel.owns = () => owns;
    await center.receiveUrgentCallEvent(foreignModel, { type: 'urgent_call', id: 'call-foreign', state: 'ringing' });
    assert.equal(center.activeCall?.id, 'call-a', label + ': active call must stay intact');
    assert.equal(center.canSubmitTurn(), true, label + ': active call must remain submittable');
  }
  await center.submitSpokenOrTyped('still works on modelA');
  assert.equal(calls.length, 1);
  assert.equal(calls[0].body.text, 'still works on modelA');
  await center.hangUp();
  assert.equal(reports.at(-1).body.state, 'ended');
  assert.equal(reports.at(-1).body.outcome, 'still works on modelA');
  assert.equal(center.hasActiveCall(), false);
});

test('P1 reviewOnly dictation transcript never auto-dispatches approval, text, or hangup', async (t) => {
  const { center, calls } = await answered(t, () => ({ ok: true }));
  center.abilityContext = {};
  center.decideApproval(true);
  assert.equal(center.phase, 'confirming');

  // Non-final "confirm" with reviewOnly=true must NOT dispatch approval.
  center.startListeningTurn();
  globalThis.__uccASR.completed('confirm', true);
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 0, 'reviewOnly confirm transcript must never dispatch approval');
  assert.equal(center.phase, 'confirming');
  assert.equal(center.listeningSpeech, false);
  assert.equal(center.typedInput, 'confirm', 'reviewOnly transcript is staged for explicit user review');

  // Existing typed input must not be clobbered by another reviewOnly transcript.
  center.updateTypedInput('keep my draft');
  center.startListeningTurn();
  globalThis.__uccASR.completed('confirm', true);
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 0);
  assert.equal(center.typedInput, 'keep my draft');

  // ReviewOnly "hang up" or regular words in listening phase also never dispatch or end the call.
  center.cancelPending();
  await new Promise((r) => setImmediate(r));
  center.updateTypedInput('');
  assert.equal(center.phase, 'listening');
  center.startListeningTurn();
  globalThis.__uccASR.completed('hang up', true);
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 0);
  assert.equal(center.hasActiveCall(), true);
  assert.equal(center.typedInput, 'hang up');

  // Explicit confirmation still dispatches cleanly.
  center.decideApproval(true);
  await center.confirmPending();
  assert.equal(calls.length, 1);
});

test('P1 pending foreign call B terminal event cancels its stale GET while active call A is live', async (t) => {
  const { center, model: modelA, calls, reports } = await answered(t, () => ({ ok: true }), false);
  const fetchB = Promise.withResolvers();
  let fetchBStarted;
  const fetchBEntered = new Promise((r) => { fetchBStarted = r; });

  const modelB = makeModel(async (path, method) => {
    if (method === 'GET' && path.endsWith('/calls/call-b')) {
      fetchBStarted();
      return fetchB.promise;
    }
    return {};
  });
  modelB.scope = () => 'hub-b:work';
  modelB.owns = (g, s) => g === 1 && s === 'hub-b:work';

  const ringingB = center.receiveUrgentCallEvent(modelB, { type: 'urgent_call', id: 'call-b', state: 'ringing' });
  await fetchBEntered;

  // Call B ends on modelB before its GET /calls/call-b resolves.
  await center.receiveUrgentCallEvent(modelB, { type: 'urgent_call', id: 'call-b', state: 'ended' });

  // Stale GET for B resolves late claiming state=ringing: must NOT replace active call A!
  fetchB.resolve(makeCallInfo('call-b', 'Stale Foreign Call B'));
  await ringingB;

  assert.equal(center.activeCall?.id, 'call-a', 'stale foreign GET must not replace active call A');
  assert.equal(center.phase, 'listening');
  assert.equal(center.canSubmitTurn(), true);
  await center.submitSpokenOrTyped('turn on A');
  assert.equal(calls.length, 1);
  assert.equal(calls[0].body.text, 'turn on A');
  await center.hangUp();
  assert.equal(reports.at(-1).body.outcome, 'turn on A');
});

test('P1 switching owners via bind() tears down active call, typed draft, mic, timers, and VoIP', async (t) => {
  globalThis.__uccVoipStates.length = 0;
  globalThis.__uccDictations.length = 0;
  const lifecycle = [];
  const prevLifecycle = UrgentCallCenter.onUrgentCallLifecycle;
  UrgentCallCenter.onUrgentCallLifecycle = (active) => { lifecycle.push(active); };
  t.after(() => { UrgentCallCenter.onUrgentCallLifecycle = prevLifecycle; });

  const { center, model: modelA, calls } = await answered(t, () => ({ ok: true }));
  center.bind(modelA, {});
  center.updateTypedInput('private draft for hub A');
  center.startListeningTurn();
  const micRun = globalThis.__uccDictations.at(-1);
  assert.equal(center.listeningSpeech, true);
  assert.equal(micRun.cancelled, false);
  assert.notEqual(center.elapsedTimer, -1);
  assert.notEqual(center.maxDurationTimer, -1);
  assert.equal(center.overlayVisible, true);

  const modelB = makeModel(async (path, method, body) => {
    if (method === 'POST' && path.endsWith('/state')) {
      return { ...makeCallInfo('call-b'), state: body?.state || 'answered' };
    }
    return { ok: true };
  });
  modelB.scope = () => 'hub-b:personal';
  modelB.owns = (g, s) => g === 1 && s === 'hub-b:personal';

  // Switch owner to modelB while call A is live with mic and typed draft active.
  center.bind(modelB, {});

  assert.equal(center.phase, 'idle');
  assert.equal(center.activeCall, undefined);
  assert.equal(center.overlayVisible, false);
  assert.equal(center.typedInput, '', 'typed draft from previous owner must be cleared');
  assert.equal(center.listeningSpeech, false, 'listening state must be cleared on owner switch');
  assert.equal(micRun.cancelled, true, 'active microphone dictation must be cancelled on owner switch');
  assert.equal(center.ringTimer, -1);
  assert.equal(center.elapsedTimer, -1);
  assert.equal(center.maxDurationTimer, -1);
  assert.equal(lifecycle.at(-1), false);
  assert.ok(
    globalThis.__uccVoipStates.some((e) => e.id === 'call-a' && e.state === 'disconnected'),
    'previous owner VoIP call must be disconnected on owner switch'
  );

  // Late dictation callback from old mic must do nothing.
  micRun.listener.completed('approve');
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 0);

  // New owner B can cleanly receive and answer its own call.
  assert.equal(await center.ringIncoming(modelB, 'call-b', makeCallInfo('call-b', 'Call B')), true);
  await center.answerCall();
  assert.equal(center.activeCall?.id, 'call-b');
  assert.equal(center.canSubmitTurn(), true);
  await center.hangUp();
});

test('P1 (#3a) same-model reconnect tears down active call, mic, timers, VoIP, and draft on bind() and terminal event', async (t) => {
  // Sub-case 1: bind() runs after same-model generation bump, followed by terminal WS event.
  {
    globalThis.__uccVoipStates.length = 0;
    globalThis.__uccDictations.length = 0;
    const center = new UrgentCallCenter();
    t.after(() => center.clearTimers());

    let gen = 1;
    const info = makeCallInfo('call-a', 'Call A');
    const model = {
      connected: true,
      demo: false,
      language: 'en',
      pendingDecisions: [],
      decision: undefined,
      scope: () => 'hub-1:default',
      connectionGeneration: () => gen,
      owns: (g, s) => g === gen && s === 'hub-1:default',
      refreshDecisions: async () => {},
      repo: () => ({
        call: async (path, method, body) => {
          if (method === 'POST' && path.endsWith('/state')) return { ...info, state: body?.state || 'answered' };
          return { ok: true };
        }
      })
    };

    center.bind(model, {});
    assert.equal(await center.ringIncoming(model, 'call-a', info), true);
    await center.answerCall();
    center.updateTypedInput('draft before reconnect');
    center.startListeningTurn();
    const micRun = globalThis.__uccDictations.at(-1);
    assert.equal(center.hasActiveCall(), true);
    assert.equal(micRun.cancelled, false);
    assert.notEqual(center.elapsedTimer, -1);

    // Same model reconnects to generation 2, bind() runs, then terminal event arrives.
    gen = 2;
    center.bind(model, {});
    await center.receiveUrgentCallEvent(model, { type: 'urgent_call', id: 'call-a', state: 'ended' });

    assert.equal(center.hasActiveCall(), false, 'reconnected bind() must tear down stale active call');
    assert.equal(center.phase, 'idle');
    assert.equal(micRun.cancelled, true, 'reconnected bind() must cancel stale microphone');
    assert.equal(center.listeningSpeech, false);
    assert.equal(center.elapsedTimer, -1, 'reconnected bind() must clear elapsedTimer');
    assert.equal(center.maxDurationTimer, -1, 'reconnected bind() must clear maxDurationTimer');
    assert.equal(center.typedInput, '', 'reconnected bind() must clear stale draft');
    assert.ok(
      globalThis.__uccVoipStates.some((e) => e.id === 'call-a' && e.state === 'disconnected'),
      'reconnected bind() must disconnect stale VoIP call'
    );
  }

  // Sub-case 2: terminal WS event arrives after same-model reconnect even BEFORE bind() runs.
  {
    globalThis.__uccVoipStates.length = 0;
    globalThis.__uccDictations.length = 0;
    const center = new UrgentCallCenter();
    t.after(() => center.clearTimers());

    let gen = 1;
    const info = makeCallInfo('call-a2', 'Call A2');
    const model = {
      connected: true,
      demo: false,
      language: 'en',
      pendingDecisions: [],
      decision: undefined,
      scope: () => 'hub-1:default',
      connectionGeneration: () => gen,
      owns: (g, s) => g === gen && s === 'hub-1:default',
      refreshDecisions: async () => {},
      repo: () => ({
        call: async (path, method, body) => {
          if (method === 'POST' && path.endsWith('/state')) return { ...info, state: body?.state || 'answered' };
          return { ok: true };
        }
      })
    };

    center.bind(model, {});
    assert.equal(await center.ringIncoming(model, 'call-a2', info), true);
    await center.answerCall();
    center.updateTypedInput('draft before ws end');
    center.startListeningTurn();
    const micRun = globalThis.__uccDictations.at(-1);

    gen = 2;
    await center.receiveUrgentCallEvent(model, { type: 'urgent_call', id: 'call-a2', state: 'ended' });

    assert.equal(center.hasActiveCall(), false, 'terminal WS event after reconnect must tear down stale call');
    assert.equal(center.phase, 'idle');
    assert.equal(micRun.cancelled, true, 'terminal WS event after reconnect must cancel stale microphone');
    assert.equal(center.elapsedTimer, -1);
    assert.equal(center.maxDurationTimer, -1);
    assert.equal(center.typedInput, '');
    assert.ok(globalThis.__uccVoipStates.some((e) => e.id === 'call-a2' && e.state === 'disconnected'));
  }
});

test('P1 (#3b) owner switch cancels active/launching realtime voice and clears previous owner callbacks', async (t) => {
  globalThis.__uccVoipStates.length = 0;
  const center = new UrgentCallCenter();
  t.after(() => center.clearTimers());

  const endedVoiceCallsA = [];
  const startedRealtimeA = [];
  const reviewOpenedA = [];
  let capturedAbortA = null;
  let abortListenerFired = false;
  let capturedOnEndedA = null;

  const modelA = makeModel(async (path, method, body) => {
    if (method === 'POST' && path.endsWith('/state')) {
      return { ...makeCallInfo(path.split('/').at(-2)), state: body?.state || 'answered' };
    }
    return { ok: true };
  });
  modelA.scope = () => 'hub-a:work';
  modelA.owns = (g, s) => g === 1 && s === 'hub-a:work';

  const modelB = makeModel(async (path, method, body) => {
    if (method === 'POST' && path.endsWith('/state')) {
      return { ...makeCallInfo('call-rt-b'), state: body?.state || 'answered' };
    }
    return { ok: true };
  });
  modelB.scope = () => 'hub-b:personal';
  modelB.owns = (g, s) => g === 1 && s === 'hub-b:personal';

  center.bind(
    modelA,
    {},
    (reviewId, callId) => { reviewOpenedA.push({ reviewId, callId }); },
    (callIds) => { endedVoiceCallsA.push(callIds); },
    (mid, sid, outbound, onEnded) => {
      startedRealtimeA.push({ mid, sid, callId: outbound.callId, title: outbound.contextPacket?.title || '' });
      capturedAbortA = outbound.abortHandle;
      outbound.abortHandle.onAbort(() => { abortListenerFired = true; });
      capturedOnEndedA = onEnded;
      outbound.onOutcome('ready');
    }
  );

  const infoA = {
    ...makeCallInfo('call-rt-a', 'Hub A Realtime'),
    context_packet: { call_id: 'call-rt-a', title: 'Hub A Secret', opening_line: 'Hi A' }
  };
  await center.ringIncoming(modelA, 'call-rt-a', infoA);
  await center.answerCall();
  assert.equal(center.callMode, 'realtime');
  assert.equal(startedRealtimeA.length, 1);
  assert.equal(capturedAbortA.aborted, false);

  // Switch to Owner B without passing Owner B callbacks: Owner A's realtime session MUST be aborted/ended and callbacks cleared!
  center.bind(modelB, {});
  assert.equal(capturedAbortA.aborted, true, 'owner switch must abort previous owner realtime handle');
  assert.equal(abortListenerFired, true, 'owner switch must notify abort listeners');
  assert.deepEqual(endedVoiceCallsA, [['call-rt-a']], 'owner switch must invoke previous owner onRemoteEndVoiceCall');
  assert.equal(center.phase, 'idle');
  assert.ok(globalThis.__uccVoipStates.some((e) => e.id === 'call-rt-a' && e.state === 'disconnected'));

  // Late onEnded from Owner A's torn-down realtime session must be ignored.
  capturedOnEndedA(42, 'stale transcript A');
  await Promise.resolve();

  // Owner B answers its own call: Owner A's callback MUST NOT receive Owner B's call context!
  const infoB = {
    ...makeCallInfo('call-rt-b', 'Hub B Secret'),
    machine_id: 'machine-b',
    conversation_id: 'conv-b',
    context_packet: { call_id: 'call-rt-b', title: 'Hub B Confidential', opening_line: 'Hi B' }
  };
  await center.ringIncoming(modelB, 'call-rt-b', infoB);
  await center.answerCall();
  assert.equal(startedRealtimeA.length, 1, 'previous owner realtime callback must never receive new owner call context');
  assert.equal(center.callMode, 'walkie_talkie');
  assert.deepEqual(reviewOpenedA, []);
  await center.hangUp();

  // Also test switching owners while launchOutboundCall is STILL pending (in flight before onOutcome).
  let pendingAbort = null;
  const endedPendingA = [];
  center.bind(
    modelA,
    {},
    undefined,
    (callIds) => { endedPendingA.push(callIds); },
    (_mid, _sid, outbound) => { pendingAbort = outbound.abortHandle; }
  );
  await center.ringIncoming(modelA, 'call-rt-pending', makeCallInfo('call-rt-pending', 'Launching A'));
  const answeringPending = center.answerCall();
  await new Promise((r) => setImmediate(r));
  assert.ok(pendingAbort, 'realtime launch should have started');
  assert.equal(pendingAbort.aborted, false);

  center.bind(modelB, {});
  await answeringPending;
  assert.equal(pendingAbort.aborted, true, 'owner switch during realtime launch must abort pending launch immediately');
  assert.deepEqual(endedPendingA, [['call-rt-pending']]);
  assert.equal(center.phase, 'idle');

  // Even a direct foreign ringIncoming(modelB) without a prior bind(modelB) must cancel A's realtime and clear A's callbacks.
  let directAbortA = null;
  const directEndedA = [];
  const directStartedA = [];
  center.bind(
    modelA,
    {},
    undefined,
    (callIds) => { directEndedA.push(callIds); },
    (_mid, _sid, outbound) => {
      directStartedA.push(outbound.callId);
      directAbortA = outbound.abortHandle;
      outbound.onOutcome('ready');
    }
  );
  await center.ringIncoming(modelA, 'call-rt-a3', makeCallInfo('call-rt-a3', 'Live A3'));
  await center.answerCall();
  assert.equal(center.callMode, 'realtime');
  assert.equal(directAbortA.aborted, false);
  await center.ringIncoming(modelB, 'call-rt-b3', makeCallInfo('call-rt-b3', 'Direct B3'));
  assert.equal(directAbortA.aborted, true);
  assert.deepEqual(directEndedA, [['call-rt-a3']]);
  await center.answerCall();
  assert.deepEqual(directStartedA, ['call-rt-a3'], 'direct ringIncoming owner switch must not pass B3 into A callback');
  await center.hangUp();
});

test('P1 (#3a r4) ringIncoming before bind() after same-model reconnect disconnects prior active VoIP call', async (t) => {
  globalThis.__uccVoipStates.length = 0;
  globalThis.__uccDictations.length = 0;
  const center = new UrgentCallCenter();
  t.after(() => center.clearTimers());

  let g = 1;
  const modelA = {
    connected: true,
    demo: false,
    language: 'en',
    pendingDecisions: [],
    decision: undefined,
    scope: () => 'hub-1:default',
    connectionGeneration: () => g,
    owns: (gen, s) => gen === g && s === 'hub-1:default',
    refreshDecisions: async () => {},
    repo: () => ({
      call: async (path, method, body) => {
        if (method === 'POST' && path.endsWith('/state')) {
          return { ...makeCallInfo(path.split('/').at(-2)), state: body?.state || 'answered' };
        }
        return { ok: true };
      }
    })
  };

  center.bind(modelA, {});
  assert.equal(await center.ringIncoming(modelA, 'prior', makeCallInfo('prior', 'Prior Call')), true);
  await center.answerCall();
  center.updateTypedInput('draft prior');
  center.startListeningTurn();
  const micPrior = globalThis.__uccDictations.at(-1);
  assert.equal(center.hasActiveCall(), true);
  assert.equal(micPrior.cancelled, false);

  // Reconnect bumps generation; ringIncoming('next') arrives BEFORE bind(modelA, {}).
  g++;
  assert.equal(await center.ringIncoming(modelA, 'next', makeCallInfo('next', 'Next Call')), true);
  center.bind(modelA, {});
  await center.receiveUrgentCallEvent(modelA, { type: 'urgent_call', id: 'prior', state: 'ended' });

  assert.equal(micPrior.cancelled, true, 'prior mic must be cancelled when ringIncoming replaces prior call');
  assert.equal(center.typedInput, '', 'prior draft must be cleared');
  assert.ok(
    globalThis.__uccVoipStates.some((e) => e.id === 'prior' && e.state === 'disconnected'),
    'prior active VoIP call must be disconnected when ringIncoming replaces it before bind()'
  );
  assert.equal(center.activeCall?.id, 'next', 'new call on generation 2 must stay active');
  assert.equal(center.phase, 'ringing');
  await center.hangUp();
});

test('P1 (#3b r4) receiveLiveCallsEvent from foreign model with identical scope/generation cannot preserve previous owner callbacks', async (t) => {
  const center = new UrgentCallCenter();
  t.after(() => center.clearTimers());

  const startedA = [];
  const endedA = [];
  const mkSameScopeModel = () => ({
    connected: true,
    demo: false,
    language: 'en',
    pendingDecisions: [],
    decision: undefined,
    scope: () => 'hub-same:work',
    connectionGeneration: () => 1,
    owns: (gen, s) => gen === 1 && s === 'hub-same:work',
    refreshDecisions: async () => {},
    repo: () => ({
      call: async (path, method, body) => {
        if (method === 'GET' && path === '/api/v1/assistant/live-calls') return { calls: [] };
        if (method === 'POST' && path.endsWith('/state')) {
          return { ...makeCallInfo(path.split('/').at(-2)), state: body?.state || 'answered' };
        }
        return { ok: true };
      }
    })
  });

  const modelA = mkSameScopeModel();
  const modelB = mkSameScopeModel();

  center.bind(
    modelA,
    {},
    undefined,
    (callIds) => { endedA.push(callIds); },
    (_mid, _sid, outbound) => {
      startedA.push(outbound.callId);
      outbound.onOutcome('ready');
    }
  );

  // Foreign model B (identical scope & generation) sends live_calls event BEFORE bind(modelB, {}).
  await center.receiveLiveCallsEvent(modelB, { type: 'live_calls', end: [] });
  center.bind(modelB, {});

  assert.equal(await center.ringIncoming(modelB, 'B', makeCallInfo('B', 'Model B Call')), true);
  await center.answerCall();

  assert.deepEqual(startedA, [], 'model A realtime callback must NEVER receive model B call');
  assert.deepEqual(endedA, [], 'model A remote-end callback must NEVER fire for model B');
  assert.equal(center.callMode, 'walkie_talkie');
  await center.hangUp();
});
