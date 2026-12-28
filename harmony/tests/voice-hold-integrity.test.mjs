import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import * as wire from '../entry/src/main/ets/core/HubDictationWire.ts';
import * as talk from '../entry/src/main/ets/core/TalkCapsuleState.ts';

const read = name => readFileSync(new URL('../entry/src/main/ets/' + name + '.ets', import.meta.url), 'utf8');
const native = read('platform/NativeDictation');
const host = read('components/ConversationVoiceHost');
const capsule = read('components/ComposerTalkCapsule');
const stripStart = host.indexOf('export struct ConversationTalkCapsuleStrip');
const strip = host.slice(stripStart, host.indexOf('\n}', stripStart) + 2)
  .replace('ComposerTalkCapsuleButton({', 'return ({');
const button = capsule.slice(capsule.indexOf('export struct ComposerTalkCapsuleButton'), capsule.indexOf('export interface ComposerFieldHoldCallbacks'));
const touch = button.slice(button.indexOf('.onTouch(') + '.onTouch('.length, button.indexOf(".id('composer.talk.capsule')")).trim().slice(0, -1);
// Exercise both production touch handlers, the shared mechanics and native dictation.
// Remove the ArkUI layout and decorators, substitute the microphone and the engine.
const code = stripTypeScriptTypes([
  native.slice(native.indexOf('export interface DictationListener')),
  capsule.slice(capsule.indexOf('export interface ComposerFieldHoldCallbacks')),
  host.slice(host.indexOf('export class ConversationVoiceCoordinator'), host.indexOf('@ComponentV2')),
  strip.replace('export struct', 'export class'),
  button.slice(0, button.indexOf('  build()')) + '\n  touch = ' + touch + '\n}'
].join('\n').replaceAll('export ', '').replace('struct ComposerTalkCapsuleButton', 'class ComposerTalkCapsuleButton')
  .replace(/@Monitor\([^)]*\)\s*/g, '').replace(/@(Require|Param|Event|Trace|Local)\s+/g, ''));

const tick = () => new Promise(resolve => setImmediate(resolve));
const noop = () => {};
const yes = () => true;
const TouchType = { Down: 1, Move: 2, Up: 3, Cancel: 4 };

function harness(kind, draft = '') {
  const events = [];
  const pending = new Map();
  let next = 0;
  const later = (cb, ms) => { pending.set(++next, { cb, ms }); return next; };
  const clear = id => pending.delete(id);
  const engine = {
    setListener(listener) { this.listener = listener; },
    startListening({ sessionId }) { this.id = sessionId; this.listener.onStart(sessionId); },
    writeAudio: noop, finish: noop, cancel: noop, shutdown: noop,
    result(result = 'speech', isFinal = true) { this.listener?.onResult(this.id, { result, isFinal }); },
    complete() { this.listener?.onComplete(this.id); },
    fail() { this.listener?.onError(this.id, 100); }
  };
  const input = { starts: 0, on: noop, off: noop, async start() { this.starts++; }, async release() {} };
  const kit = {
    ...wire, ...talk, TouchType, nativeEnvironment: {}, Tokens: { maxMessage: 100000 },
    tr: k => k, toastCenter: { error: noop, info: noop }, Haptics: { tap: noop, selection: noop, error: noop },
    setTimeout: later, clearTimeout: clear, setInterval: later, clearInterval: clear,
    requestRecordingMicrophone: async () => {}, util: { generateRandomUUID: () => 'voice-test-' + (++next) },
    speechRecognizer: { createEngine: async () => engine },
    audio: {
      AudioSamplingRate: {}, AudioChannel: {}, AudioSampleFormat: {}, AudioEncodingType: {}, SourceType: {},
      createAudioCapturer: async () => input
    }
  };
  const types = Function(...Object.keys(kit), code +
    '\nreturn { ConversationVoiceCoordinator, CollapsedFieldHoldController, ComposerTalkCapsuleButton, ConversationTalkCapsuleStrip };')(...Object.values(kit));
  const model = {
    draft, draftRevision: 'v1', available: true, session: 'A', demo: false,
    connectionGeneration: () => 1, scope: () => 'test', target: () => model.session,
    dictationLocaleForChat: () => 'en-US', prepareHubDictationSocketFactory: () => undefined, agentQueuesMessages: () => false,
    updateDraft(value) { if (Buffer.byteLength(value) <= 100000) this.draft = value; }
  };
  const voice = new types.ConversationVoiceCoordinator();
  const field = new types.CollapsedFieldHoldController();
  const active = () => model.available;
  const callbacks = () => voice.makeFieldHoldCallbacks(model, active, active, active, yes, yes, () => ({}),
    () => events.push('send'), () => events.push('edit'), () => !!model.hasAttachments);
  const wrapper = Object.assign(new types.ConversationTalkCapsuleStrip(), {
    coordinator: voice, model, controlsActive: true, hasAttachments: () => !!model.hasAttachments,
    canSendCurrent: active, isComposerAvailable: active, canAdmission: yes, isMounted: yes,
    onSendDraft: () => events.push('send'), onRequestInputFocus: () => events.push('edit')
  });
  const ui = Object.assign(new types.ComposerTalkCapsuleButton(), wrapper.build(), {
    getUIContext: () => ({ getHostContext: () => ({}) })
  });
  function dispatch(type, dx = 0, dy = 0, changedOnly = false) {
    const point = { windowX: 100 + dx, windowY: 300 + dy, id: 5 };
    const event = { type, touches: changedOnly ? [] : [point], changedTouches: [point] };
    if (kind === 'capsule') {
      ui.draft = model.draft;
      ui.owner = voice.dictationOwner(model);
      ui.active = model.available;
      ui.touch(event);
    } else {
      field.handleTouch(event, active, noop, noop, noop, voice.fieldHoldCatcher, callbacks);
    }
  }
  return {
    events, engine, input, kit, model, voice, field, callbacks,
    timerCount: () => pending.size,
    async begin(beforeHold = noop) {
      dispatch(TouchType.Down);
      beforeHold();
      if (kind === 'field') {
        const [id, timer] = [...pending.entries()].find(([, t]) => t.ms === talk.TALK_FIELD_HOLD_DELAY_MS);
        pending.delete(id);
        timer.cb();
      }
      await tick();
    },
    move: (x, y) => dispatch(TouchType.Move, x, y),
    up: (x = 0, y = 0, changedOnly = false) => dispatch(TouchType.Up, x, y, changedOnly),
    cancel: () => dispatch(TouchType.Cancel, 0, 0, true)
  };
}

for (const kind of ['field', 'capsule']) {
  for (const [x, y, expected] of [[0, -57, []], [48, -57, ['edit']], [0, -55, ['send']]]) {
    test(`B02 ${kind} decides at lift, move -55 ends (${x},${y})`, async () => {
      const h = harness(kind);
      await h.begin();
      h.engine.result();
      h.move(x, -55);
      h.up(x, y);
      h.engine.complete();
      h.engine.complete();
      assert.deepEqual(h.events, expected);
      assert.equal(h.model.draft, expected.length ? 'speech' : '');
      assert.equal(h.timerCount(), 0);
    });
  }

  test(`B02 ${kind} changedTouches carries the final position when touches is empty`, async () => {
    const h = harness(kind);
    await h.begin();
    h.engine.result();
    h.up(0, -57, true);
    h.engine.complete();
    assert.equal(h.model.draft, '');
    assert.deepEqual(h.events, []);
    assert.equal(h.timerCount(), 0);
  });

  test(`B02 ${kind} release before engine creation cannot open the microphone later`, async () => {
    const h = harness(kind);
    const gate = Promise.withResolvers();
    h.kit.speechRecognizer.createEngine = () => gate.promise;
    await h.begin();
    h.up();
    gate.resolve(h.engine);
    await tick();
    h.engine.result();
    h.engine.complete();
    assert.equal(h.input.starts, 0);
    assert.deepEqual(h.events, []);
    assert.equal(h.timerCount(), 0);
  });

  test(`B02 ${kind} engine failure cannot send a preview`, async () => {
    const h = harness(kind);
    await h.begin();
    h.engine.result('unconfirmed', false);
    h.up();
    h.engine.fail();
    assert.ok(!h.events.includes('send'));
    assert.equal(h.timerCount(), 0);
  });

  test(`B02 ${kind} leaves a previous draft for review`, async () => {
    const h = harness(kind, 'earlier');
    await h.begin();
    h.up();
    h.engine.result();
    h.engine.complete();
    assert.equal(h.model.draft, 'earlier speech');
    assert.deepEqual(h.events, ['edit']);
    assert.equal(h.timerCount(), 0);
  });

  test(`B02 ${kind} an intervening edit wins even on the same target`, async () => {
    const h = harness(kind);
    await h.begin();
    h.up();
    h.model.draft = 'new words';
    h.model.draftRevision = 'v2';
    h.engine.result();
    h.engine.complete();
    assert.equal(h.model.draft, 'new words');
    assert.deepEqual(h.events, []);
    assert.equal(h.timerCount(), 0);
  });

  test(`B02 ${kind} a retired owner still releases the pulse and the overlay`, async () => {
    const h = harness(kind);
    await h.begin();
    h.up();
    h.model.session = 'B';
    h.model.available = false;
    h.engine.result();
    h.engine.complete();
    assert.equal(h.timerCount(), 0);
    assert.equal(h.voice.talkOverlayVisible, false);
    assert.equal(h.model.draft, '');
    assert.deepEqual(h.events, []);
  });

  test(`B02 ${kind} too much speech never submits a clipped draft`, async () => {
    const h = harness(kind);
    await h.begin();
    h.up();
    h.engine.result('x'.repeat(100001));
    h.engine.complete();
    assert.ok(h.model.draft.length === 0);
    assert.deepEqual(h.events, []);
    assert.equal(h.timerCount(), 0);
  });

  test(`B02 ${kind} never submits a rejected UTF-8 draft`, async () => {
    const h = harness(kind);
    await h.begin();
    h.up();
    h.engine.result('\u8a08'.repeat(34000));
    h.engine.complete();
    assert.ok(h.model.draft.length === 0);
    assert.deepEqual(h.events, []);
    assert.equal(h.timerCount(), 0);
  });

  test(`B02 ${kind} retyping the old contents retires the captured revision`, async () => {
    const h = harness(kind);
    await h.begin();
    h.up();
    h.model.draftRevision = 'v3';
    h.engine.result();
    h.engine.complete();
    assert.equal(h.model.draft, '');
    assert.deepEqual(h.events, []);
    assert.equal(h.timerCount(), 0);
  });

  test(`B02 ${kind} cancellation without an active touch clears the pending engine`, async () => {
    const h = harness(kind);
    await h.begin();
    h.cancel();
    assert.equal(h.timerCount(), 0);
    h.engine.result();
    h.engine.complete();
    assert.equal(h.model.draft, '');
    assert.deepEqual(h.events, []);
  });

  for (const extra of ['sourceContext', 'hasAttachments']) {
    test(`B02 ${kind} dictated text with ${extra} requires review`, async () => {
      const h = harness(kind);
      h.model[extra] = true;
      await h.begin();
      h.up();
      h.engine.result();
      h.engine.complete();
      assert.equal(h.model.draft, 'speech');
      assert.deepEqual(h.events, ['edit']);
      assert.equal(h.timerCount(), 0);
    });
  }

  test(`B02 ${kind} an unconfirmed result cannot authorize a send`, async () => {
    const h = harness(kind);
    await h.begin();
    h.engine.result('preview', false);
    h.up();
    h.engine.complete();
    assert.equal(h.model.draft, 'preview');
    assert.deepEqual(h.events, ['edit']);
    assert.equal(h.timerCount(), 0);
  });
}

test('B02 the pending 220ms press cannot arm capture in a newly selected conversation', async () => {
  const h = harness('field');
  await h.begin(() => { h.model.session = 'B'; });
  h.up();
  h.engine.result();
  h.engine.complete();
  assert.equal(h.input.starts, 0);
  assert.deepEqual(h.events, []);
  assert.equal(h.timerCount(), 0);
});

test('B02 cancelling a pending field hold retires transcription before unchanged draft returns', async () => {
  const h = harness('field');
  await h.begin();
  h.up();
  h.field.cancel(noop, h.voice.fieldHoldCatcher, h.callbacks(), false);
  h.voice.cancelFieldHold();
  h.engine.result();
  h.engine.complete();
  assert.equal(h.timerCount(), 0);
  assert.equal(h.voice.talkOverlayVisible, false);
  assert.equal(h.model.draft, '');
  assert.deepEqual(h.events, []);
});

test('B02 default hasAttachments predicate fails closed to review-on-release', async () => {
  const h = harness('field');
  const defaultCallbacks = () => h.voice.makeFieldHoldCallbacks(h.model, () => true, () => true, () => true, yes, yes, () => ({}),
    () => h.events.push('send'), () => h.events.push('edit'));
  assert.equal(defaultCallbacks().reviewOnRelease(), true);
});

test('P1 Conversation.ets wires live hasAttachments into both field-hold and capsule voice entry modes', async () => {
  const conversation = read('components/Conversation');

  // Extract both production call sites from Conversation.ets and execute their exact lambdas.
  const fieldStart = conversation.indexOf('private fieldHoldCallbacks():');
  assert.ok(fieldStart >= 0, 'fieldHoldCallbacks must exist in Conversation.ets');
  const fieldBlock = conversation.slice(fieldStart, conversation.indexOf('\n  }', fieldStart) + 4);
  const fieldArgsMatch = fieldBlock.match(/makeFieldHoldCallbacks\(([\s\S]*?)\n\s*\);/);
  assert.ok(fieldArgsMatch, 'fieldHoldCallbacks must call makeFieldHoldCallbacks(...)');
  const fieldLambdaMatch = fieldArgsMatch[1].match(/\(\):\s*boolean\s*=>\s*[^\n,]+this\.attachments[^\n,]*/);
  assert.ok(fieldLambdaMatch, 'fieldHoldCallbacks must pass hasAttachments predicate to makeFieldHoldCallbacks');

  const stripCallStart = conversation.indexOf('ConversationTalkCapsuleStrip({');
  assert.ok(stripCallStart >= 0, 'ConversationTalkCapsuleStrip call site must exist in Conversation.ets');
  const stripBlock = conversation.slice(stripCallStart, conversation.indexOf('})', stripCallStart) + 2);
  const stripLambdaMatch = stripBlock.match(/hasAttachments:\s*(\(\):\s*boolean\s*=>\s*[^\n,]+)/);
  assert.ok(stripLambdaMatch, 'ConversationTalkCapsuleStrip must bind hasAttachments predicate');

  const compilePredicate = (expr) => Function('return (' + stripTypeScriptTypes(expr) + ')();');
  const fieldHasAttachments = (ctx) => compilePredicate(fieldLambdaMatch[0]).call(ctx);
  const stripHasAttachments = (ctx) => compilePredicate(stripLambdaMatch[1]).call(ctx);

  for (const [label, state, expectedReview] of [
    ['empty ordinary draft releases directly to send', { busy: false, queueRecoveryPending: false, attachments: [] }, false],
    ['staged attachment forces review-on-release', { busy: false, queueRecoveryPending: false, attachments: [{ id: 'a1' }] }, true],
    ['busy attachment preparation forces review-on-release', { busy: true, queueRecoveryPending: false, attachments: [] }, true],
    ['pending queue recovery forces review-on-release', { busy: false, queueRecoveryPending: true, attachments: [] }, true]
  ]) {
    const ctx = { attachments: state };
    const hField = harness('field');
    const cb = hField.voice.makeFieldHoldCallbacks(
      hField.model, () => true, () => true, () => true, yes, yes, () => ({}),
      () => hField.events.push('send'), () => hField.events.push('edit'),
      () => fieldHasAttachments(ctx)
    );
    assert.equal(cb.reviewOnRelease(), expectedReview, 'field-hold: ' + label);

    const hCapsule = harness('capsule');
    const wrapper = Object.assign(
      new (Function(...Object.keys(hCapsule.kit), code + '\nreturn ConversationTalkCapsuleStrip;')(...Object.values(hCapsule.kit)))(),
      {
        coordinator: hCapsule.voice,
        model: hCapsule.model,
        controlsActive: true,
        hasAttachments: () => stripHasAttachments(ctx),
        canSendCurrent: () => true,
        isComposerAvailable: () => true,
        canAdmission: yes,
        isMounted: yes,
        onSendDraft: () => hCapsule.events.push('send'),
        onRequestInputFocus: () => hCapsule.events.push('edit')
      }
    );
    assert.equal(wrapper.build().reviewOnRelease(), expectedReview, 'capsule: ' + label);

    // End-to-end hold-release check using the compiled Conversation.ets predicates for BOTH modes.
    hField.model.hasAttachments = fieldHasAttachments(ctx);
    await hField.begin();
    hField.up();
    hField.engine.result('hello');
    hField.engine.complete();
    assert.deepEqual(hField.events, [expectedReview ? 'edit' : 'send'], 'e2e field release: ' + label);

    hCapsule.model.hasAttachments = stripHasAttachments(ctx);
    await hCapsule.begin();
    hCapsule.up();
    hCapsule.engine.result('hello');
    hCapsule.engine.complete();
    assert.deepEqual(hCapsule.events, [expectedReview ? 'edit' : 'send'], 'e2e capsule release: ' + label);
  }
});

for (const kind of ['field', 'capsule']) {
  test(`P1 ${kind} latches reviewOnRelease at finger-up so false->true->false never auto-sends after showing release-to-edit`, async () => {
    const h = harness(kind);
    // 1. Start recording on an ordinary empty draft (hasAttachments = false).
    h.model.hasAttachments = false;
    await h.begin();

    // 2. While held, an attachment begins preparing -> UI shows "Release to edit" at finger-up.
    h.model.hasAttachments = true;
    h.up();

    // 3. Before transcription completes, attachment preparation fails/cancels (hasAttachments = false).
    h.model.hasAttachments = false;
    h.engine.result('spoken while attachment preparing');
    h.engine.complete();

    assert.equal(h.model.draft, 'spoken while attachment preparing');
    assert.deepEqual(h.events, ['edit'], 'must stay in edit/review after finger-up saw reviewOnRelease=true');
    assert.equal(h.timerCount(), 0);

    // 4. Subsequent ordinary hold on an empty draft resets the latch cleanly and sends directly.
    h.model.draft = '';
    h.model.draftRevision = 'v2';
    h.events.length = 0;
    await h.begin();
    h.up();
    h.engine.result('ordinary next send');
    h.engine.complete();
    assert.equal(h.model.draft, 'ordinary next send');
    assert.deepEqual(h.events, ['send'], 'latched review flag must reset cleanly after finish');
    assert.equal(h.timerCount(), 0);
  });
}
