import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import {
  buildRewindPointFactSpecs,
  buildRewindPointMark,
  canonicalRewindPointTarget,
  containingRewindTurn,
  listRewindTurns,
  primaryRewindTurnItemId,
  rewindPointBlockStringKey,
  rewindTurnLine,
  rewindTurnOneLine,
  rewindTurnSourceStringKey,
  stuckRewindTurn,
} from '../entry/src/main/ets/core/RewindPoints.ts';
import { evaluateRewindPoint } from '../entry/src/main/ets/core/RewindPoints.ts';
import {
  restoreAcknowledgedSessionDraft,
  sessionRevisionDraftStillCaptured,
} from '../entry/src/main/ets/core/ConversationRevisionLease.ts';
import {
  sessionRevisionEntry,
  sessionRevisionPrompts,
} from '../entry/src/main/ets/core/SessionRevision.ts';

const readEts = (rel) => readFileSync(new URL(`../entry/src/main/ets/${rel}`, import.meta.url), 'utf8');
const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
const LOCALES = ['base', 'en_US', 'zh_CN', 'ja_JP'];

// Load actual RewindPointModel, RewindPointSheetHost, and createConversationRewindPointHub without ArkUI runtime.
const sheetSrc = readEts('components/rewind/RewindPointSheet.ets');
const stuckSrc = readEts('components/RewindStuckTurn.ets');
const modelSrc = readEts('models/RewindPointModel.ets');
const modelSection = modelSrc
  .slice(modelSrc.indexOf('export interface RewindPointPageResult'))
  .replace(/@ObservedV2\s*/g, '')
  .replace(/@Trace\s+/g, '')
  .replace(/^export /gm, '');

const { RewindPointModel, RewindPointSheetHost, createConversationRewindPointHub } = new Function(
  'restoreAcknowledgedSessionDraft',
  'sessionRevisionDraftStillCaptured',
  'buildRewindPointFactSpecs',
  'buildRewindPointMark',
  'containingRewindTurn',
  'listRewindTurns',
  'rewindPointBlockStringKey',
  'rewindTurnLine',
  'rewindTurnOneLine',
  'rewindTurnSourceStringKey',
  'parseTimeMs',
  'tr',
  'Haptics',
  stripTypeScriptTypes(modelSection) + '\nreturn { RewindPointModel, RewindPointSheetHost, createConversationRewindPointHub };',
)(
  restoreAcknowledgedSessionDraft,
  sessionRevisionDraftStillCaptured,
  buildRewindPointFactSpecs,
  buildRewindPointMark,
  containingRewindTurn,
  listRewindTurns,
  rewindPointBlockStringKey,
  rewindTurnLine,
  rewindTurnOneLine,
  rewindTurnSourceStringKey,
  (v) => (typeof v === 'number' ? v : Date.parse(v)),
  (k) => k,
  { error() {}, tap() {} },
);

function sampleConversation() {
  return [
    { id: 'trip#0', seq: 1, role: 'user', kind: 'text', text: 'Plan a trip', before_compact: true },
    { id: 'tripA#0', seq: 2, role: 'assistant', kind: 'text', text: 'Two towns fit', before_compact: true },
    { id: 'old#0', seq: 3, role: 'user', kind: 'text', text: 'Under 300', before_compact: true },
    { id: 'news#0', seq: 10, role: 'user', kind: 'text', text: 'Any strikes?', source: { kind: 'patrol', title: 'Morning news' } },
    { id: 'newsA#0', seq: 11, role: 'assistant', kind: 'text', text: 'None' },
    { id: 'relay#0', seq: 20, role: 'user', kind: 'text', text: 'Check-in moved', source: { kind: 'conversation', conversation_id: 'c2', title: 'Hotel' } },
    { id: 'sup#0', seq: 30, role: 'user', kind: 'text', text: 'Two tasks need a look', source: { kind: 'supervision', title: 'Retry loop' } },
    { id: 'supA#0', seq: 31, role: 'assistant', kind: 'text', text: 'Sent it back' },
    { id: 'ask#0', seq: 40, role: 'user', kind: 'text', text: 'Book the\n second hotel' },
    { id: 'askA#0', seq: 41, role: 'assistant', kind: 'text', text: 'Which dates?' },
  ];
}

function makeWorld(target, opts = {}) {
  const state = {
    history: opts.history ?? 'h1',
    running: opts.running ?? false,
    queuedCount: opts.queuedCount ?? 0,
    items: (opts.items ?? sampleConversation()).slice(),
    previewAnswers: opts.previewAnswers ? opts.previewAnswers.slice() : [],
    defaultPreview: opts.preview ?? { targetItemId: target, turns: 1, boundary: 'askA' },
    rewindResult: opts.rewindResult ?? { done: true, prompt: opts.prompt ?? '' },
    pages: opts.pages ? opts.pages.slice() : [],
    pageError: opts.pageError ?? '',
    asked: [],
    sent: [],
    composed: [],
    composedDrafts: [],
    before: [],
    onPreview: opts.onPreview ?? (() => {}),
    onRewind: opts.onRewind ?? (() => {}),
  };

  const evaluate = (itemId, item) => {
    const candidate = item ?? state.items.find((it) => it.id === itemId);
    const hasSrc = candidate?.source?.kind ?? '';
    const session = {
      sessionId: 'conv',
      assistant: true,
      agent: 'claude',
      sourceKind: null,
      isSubagent: false,
      guest: false,
      archived: false,
      readOnly: false,
      state: state.running ? 'working' : 'idle',
      starting: false,
      pendingInteractions: 0,
      hasQueuedMessages: state.queuedCount > 0,
      hasPendingInput: false,
      switching: false,
      localSending: false,
      capabilities: { read: true, send: true, rewind: true, rewindCode: false, editInPlace: true, rewindAnyPoint: true },
    };
    const itemInput = {
      id: candidate?.id ?? itemId,
      role: candidate?.role ?? 'assistant',
      kind: candidate?.kind ?? 'text',
      text: candidate?.text ?? '',
      hasImages: false,
      imageOnly: false,
      queued: candidate?.queued === true,
      wake: candidate?.wake === true,
      from: candidate?.from ?? '',
      injected: candidate?.injected === true,
      sourceKind: hasSrc,
      beforeCompact: candidate?.before_compact === true,
      retiredSegment: candidate?.retired_segment === true,
      withdrawn: candidate?.withdrawn === true,
    };
    return evaluateRewindPoint('full', session, itemInput, opts.canFork !== false);
  };

  const hub = {
    chat: () => ({ history: state.history, running: state.running, queuedCount: state.queuedCount, items: state.items }),
    evaluate,
    page: async (beforeSeq) => {
      state.before.push(beforeSeq);
      if (state.pages.length === 0) return undefined;
      return state.pages.shift();
    },
    pageError: () => state.pageError,
    item: async () => undefined,
    preview: async (id) => {
      state.asked.push(id);
      state.onPreview(state);
      if (state.previewAnswers.length > 0) return state.previewAnswers.shift();
      return { preview: state.defaultPreview };
    },
    rewind: async (id, rewindOpts) => {
      state.sent.push({ id, ...rewindOpts });
      state.onRewind(state);
      return state.rewindResult;
    },
    compose: (words, draft) => {
      state.composed.push(words);
      state.composedDrafts.push(draft);
    },
  };
  return { state, hub };
}

test('all 4 locale packs define identical unique rewind_point_* keys with zero collisions', () => {
  const perLocale = new Map();
  for (const loc of LOCALES) {
    const dir = new URL(`${loc}/element/`, resRoot);
    const files = readdirSync(dir).filter((f) => f.endsWith('.json'));
    const allKeys = new Set();
    let featureKeys = null;
    for (const file of files) {
      const parsed = JSON.parse(readFileSync(new URL(file, dir), 'utf8'));
      if (!Array.isArray(parsed.string)) continue;
      if (file === 'rewind_any_point.json') {
        const names = parsed.string.map((entry) => entry.name);
        assert.equal(new Set(names).size, names.length, `${loc}: duplicate key inside rewind_any_point.json`);
        featureKeys = new Map();
        for (const entry of parsed.string) {
          assert.ok(entry.name.startsWith('rewind_point_'), `${loc}: unexpected key prefix ${entry.name}`);
          assert.equal(typeof entry.value, 'string');
          assert.ok(entry.value.trim().length > 0, `${loc}: empty value for ${entry.name}`);
          assert.equal(allKeys.has(entry.name), false, `${loc}: ${entry.name} collides with another resource file`);
          featureKeys.set(entry.name, entry.value);
          allKeys.add(entry.name);
        }
      } else {
        for (const entry of parsed.string) allKeys.add(entry.name);
      }
    }
    assert.ok(featureKeys && featureKeys.has('rewind_point_not_stopped'), `${loc}: missing rewind_point_not_stopped`);
    perLocale.set(loc, featureKeys);
  }

  const baseKeys = [...perLocale.get('base').keys()].sort();
  assert.ok(baseKeys.length >= 45);
  const placeholders = (text) => [...text.matchAll(/\{[a-z_]+\}/g)].map((m) => m[0]).sort();
  for (const loc of LOCALES) {
    const map = perLocale.get(loc);
    assert.deepEqual([...map.keys()].sort(), baseKeys, `${loc}: key set mismatch vs base`);
    for (const key of baseKeys) {
      assert.deepEqual(
        placeholders(map.get(key)),
        placeholders(perLocale.get('base').get(key)),
        `${loc}: placeholder mismatch for ${key}`,
      );
    }
  }
});

test('pure turn listing, stuck turn detection, marks, and preview facts match Apple #41768', () => {
  const conv = sampleConversation();
  const turns = listRewindTurns(conv);
  assert.deepEqual(turns.map((t) => t.id), ['trip#0', 'old#0', 'news#0', 'relay#0', 'sup#0', 'ask#0']);
  assert.deepEqual(turns.map((t) => t.source), ['you', 'you', 'scheduled', 'conversation', 'supervision', 'you']);
  assert.equal(turns[5].preview, 'Book the second hotel');
  assert.equal(turns[3].preview, 'Check-in moved');
  assert.deepEqual(turns.map((t) => t.replyBefore), [undefined, 'tripA#0', 'tripA#0', 'newsA#0', 'newsA#0', 'supA#0']);

  // Multi-part image+text merges into one turn; queued messages are skipped; context envelopes stripped.
  const merged = listRewindTurns([
    { id: 'm#0', seq: 1, role: 'user', kind: 'image', text: '' },
    { id: 'm#1', seq: 2, role: 'user', kind: 'text', text: '<persona-context kind="note">meta</persona-context>\nThis one' },
    { id: 'q#0', seq: 3, role: 'user', kind: 'text', text: 'Queued', queued: true },
  ]);
  assert.deepEqual(merged.map((t) => t.id), ['m#0']);
  assert.equal(merged[0].preview, 'This one');
  assert.deepEqual(merged[0].entry.map((it) => it.id), ['m#0', 'm#1']);

  assert.equal(stuckRewindTurn(conv, false), undefined);
  assert.equal(stuckRewindTurn(conv, true)?.id, 'ask#0');
  assert.equal(stuckRewindTurn([...conv, { id: 'e#0', seq: 42, role: 'assistant', kind: 'text', text: 'API Error: 500 boom' }], false)?.id, 'ask#0');
  assert.equal(stuckRewindTurn([...conv, { id: 'e#0', seq: 42, role: 'assistant', kind: 'provider_error', text: 'boom' }], false)?.id, 'ask#0');
  assert.equal(stuckRewindTurn([...conv, { id: 'n#0', seq: 42, role: 'system', kind: 'notice', text: 'Interrupted by user' }], false)?.id, 'ask#0');
  assert.equal(stuckRewindTurn([...conv, { id: 'r#0', seq: 42, role: 'assistant', kind: 'text', model_refusal: { category: 'safety' } }], false)?.id, 'ask#0');
  assert.equal(stuckRewindTurn([...conv, { id: 'f#0', seq: 42, role: 'assistant', kind: 'text', model_refusal: { fallback_model: 'alt' } }], false), undefined);
  assert.equal(stuckRewindTurn([...conv, { id: 'e#0', seq: 42, role: 'assistant', kind: 'provider_error', text: 'boom' }, { id: 'ok#0', seq: 43, role: 'assistant', kind: 'text', text: 'Done' }], false), undefined);
  assert.equal(stuckRewindTurn([...conv, { id: 'e#0', seq: 42, role: 'assistant', kind: 'provider_error', text: 'boom' }, { id: 'u2#0', seq: 43, role: 'user', kind: 'text', text: 'Retry' }], false), undefined);

  assert.equal(rewindTurnLine('supA#12'), 'supA');
  assert.equal(rewindTurnOneLine('  hello\n\tworld  '), 'hello world');
  assert.equal(containingRewindTurn('supA#0', 31, turns)?.id, 'sup#0');
  assert.equal(rewindTurnSourceStringKey('supervision'), 'rewind_point_source_supervision');
  assert.equal(rewindPointBlockStringKey('before_compact', true), 'rewind_point_blocked_before_compact');
  assert.equal(rewindPointBlockStringKey('before_compact', false), 'rewind_point_blocked_before_compact_no_branch');

  const idleMark = buildRewindPointMark('h1', false, 0, conv);
  const runMarkA = buildRewindPointMark('h1', true, 0, conv);
  const runMarkB = buildRewindPointMark('h1', true, 0, [...conv, { id: 'step#0', seq: 42, role: 'assistant', kind: 'text', text: 'Thinking' }]);
  assert.equal(runMarkA, runMarkB);
  assert.notEqual(idleMark, runMarkA);

  const facts = buildRewindPointFactSpecs(
    { targetItemId: 'sup#0', midTurn: true, turns: 2, firstMessage: true, supervision: 1, relayed: 2, toldAgain: true, working: true, waiting: 3 },
    'Persona',
  );
  assert.equal(facts[0].key, 'rewind_point_removes_mid_many');
  assert.equal(facts[0].appendKey, 'rewind_point_first_message');
  assert.deepEqual(facts[1].parts.map((p) => p.key), [
    'rewind_point_includes_supervision_1',
    'rewind_point_includes_relayed_many',
    'rewind_point_told_again',
  ]);
  assert.equal(facts[2].key, 'rewind_point_not_undone');
  assert.equal(facts[3].key, 'rewind_point_working_stops');
  assert.equal(facts[3].name, 'Persona');
  assert.equal(facts[4].key, 'rewind_point_waiting_many');
});

test('RewindPointModel enforces preview-first confirmation, lease-aware compose restore, and running-turn stop', async () => {
  const world = makeWorld('ask#0', {
    rewindResult: {
      done: true,
      prompt: 'Book the second hotel',
      inputCleared: true,
      capturedDraft: '',
      capturedDraftRevision: 'rev-1',
      draftUnchanged: true,
      canFillDraft: true,
    },
  });
  const model = new RewindPointModel('ask#0', world.hub);
  assert.equal(model.ready, false);
  assert.equal(await model.confirm(), false);
  assert.equal(world.state.sent.length, 0);

  await model.runCheck();
  assert.equal(model.ready, true);
  assert.equal(model.changed, false);
  assert.equal(model.stops, false);
  assert.equal(model.cut?.source, 'you');

  assert.equal(await model.confirm(), true);
  assert.deepEqual(world.state.sent, [{ id: 'ask#0', stop: undefined, expectedHistory: 'h1', expectedBoundary: 'askA' }]);
  assert.deepEqual(world.state.composed, ['Book the second hotel']);
  assert.deepEqual(world.state.composedDrafts, [{
    inputCleared: true,
    prompt: 'Book the second hotel',
    capturedDraft: '',
    capturedDraftRevision: 'rev-1',
    draftUnchanged: true,
    canFillDraft: true,
  }]);

  // Its own rewind advancing history must not trigger a fresh preview or duplicate rewind.
  world.state.history = 'h2';
  await model.runCheck();
  assert.equal(await model.confirm(), false);
  assert.equal(world.state.asked.length, 1);
  assert.equal(world.state.sent.length, 1);

  // Skip compose when input was kept or draft changed while rewind was in flight.
  for (const extra of [{ inputCleared: false }, { draftUnchanged: false }]) {
    const guarded = makeWorld('ask#0', { rewindResult: { done: true, prompt: 'Ignored', ...extra } });
    const gm = new RewindPointModel('ask#0', guarded.hub);
    await gm.runCheck();
    assert.equal(await gm.confirm(), true);
    assert.deepEqual(guarded.state.composed, []);
  }

  // Only owner's own unmoved message restores words.
  for (const [start, target, moved] of [
    ['sup#0', 'sup#0', false],
    ['supA#0', 'supA#0', false],
    ['ask#0', 'sup#0', true],
  ]) {
    const other = makeWorld(target, { preview: { targetItemId: target, moved, turns: 1, boundary: 'askA' }, prompt: 'Ignored' });
    const m = new RewindPointModel(start, other.hub);
    await m.runCheck();
    assert.equal(await m.confirm(), true);
    assert.deepEqual(other.state.composed, [], `must not restore composer for ${start} moved=${moved}`);
  }

  // Running turn stops via same request; streaming steps on running turn do not mark changed.
  const active = makeWorld('ask#0', { running: true, preview: { targetItemId: 'ask#0', turns: 1, working: true, boundary: 'askA' } });
  const am = new RewindPointModel('ask#0', active.hub);
  await am.runCheck();
  assert.equal(am.stops, true);
  active.state.items.push({ id: 'step#0', seq: 42, role: 'assistant', kind: 'text', text: 'Working' });
  assert.equal(am.ready, true);
  assert.equal(am.changed, false);
  assert.equal(await am.confirm(), true);
  assert.equal(active.state.sent[0].stop, true);
});

test('RewindPointModel handles chat changes, boundary mismatch, stop timeout retry, and turn re-selection', async () => {
  const mutators = [
    ['turn added', (s) => s.items.push({ id: 'late#0', seq: 50, role: 'user', kind: 'text', text: 'Late' })],
    ['history changed', (s) => { s.history = 'h2'; }],
    ['turn started', (s) => { s.running = true; }],
    ['queue grew', (s) => { s.queuedCount = 1; }],
  ];
  for (const [label, mutate] of mutators) {
    const w = makeWorld('sup#0');
    const m = new RewindPointModel('sup#0', w.hub);
    await m.runCheck();
    mutate(w.state);
    assert.equal(m.ready, false, label);
    assert.equal(m.changed, true, label);
    assert.equal(await m.confirm(), false, label);
    assert.equal(w.state.sent.length, 0, label);
    await m.runCheck();
    assert.equal(m.ready, true, label);
    assert.deepEqual(w.state.asked, ['sup#0', 'sup#0'], label);
  }

  // Overtaken preview is discarded.
  const overtaken = makeWorld('sup#0', { onPreview: (s) => { s.history = 'h2'; } });
  const om = new RewindPointModel('sup#0', overtaken.hub);
  await om.runCheck();
  assert.equal(om.ready, false);
  assert.equal(om.preview, undefined);

  // Boundary mismatch keeps error visible until checkAgain / re-selection.
  const mm = makeWorld('sup#0', {
    previewAnswers: [
      { preview: { targetItemId: 'sup#0', turns: 1, boundary: 'b1' } },
      { preview: { targetItemId: 'sup#0', turns: 2, boundary: 'b2' } },
    ],
    rewindResult: { done: false, errorKey: 'session_revision_mismatch', failureKey: 'changed' },
  });
  const mmm = new RewindPointModel('sup#0', mm.hub);
  await mmm.runCheck();
  assert.equal(await mmm.confirm(), false);
  assert.equal(mmm.isMismatchError, true);
  assert.equal(mmm.canRetryStop, false);
  mmm.choose(null);
  mmm.choose('sup#0');
  assert.equal(mmm.error, '');
  assert.equal(mmm.ready, false);
  await mmm.runCheck();
  assert.equal(mmm.preview?.boundary, 'b2');
  assert.equal(mm.state.asked.length, 2);

  // Stop-first timeout (`rewind_point_not_stopped`) allows direct retry with stop: true, until chat changes.
  const ns = makeWorld('sup#0', {
    running: true,
    preview: { targetItemId: 'sup#0', turns: 1, working: true, boundary: 'b1' },
    rewindResult: { done: false, errorKey: 'rewind_point_not_stopped', failureKey: 'not_stopped' },
  });
  const nsm = new RewindPointModel('sup#0', ns.hub);
  await nsm.runCheck();
  assert.equal(await nsm.confirm(), false);
  assert.equal(nsm.failureKey, 'not_stopped');
  assert.equal(nsm.error, 'rewind_point_not_stopped');
  assert.equal(nsm.canRetryStop, true);
  ns.state.rewindResult = { done: true, prompt: '' };
  assert.equal(await nsm.confirm(), true);
  assert.equal(ns.state.sent.length, 2);
  assert.equal(ns.state.sent[1].stop, true);
});

test('RewindPointModel paginates turn picker newest-first and stops on non-advancing page', async () => {
  const conv = sampleConversation();
  const w = makeWorld('ask#0', {
    pages: [
      { items: conv.slice(3), hasMore: true, history: 'h1' },
      { items: conv.slice(0, 3), hasMore: false, history: 'h1' },
    ],
  });
  const m = new RewindPointModel('ask#0', w.hub);
  m.choose(null);
  await m.refresh();
  assert.deepEqual(m.rows.map((r) => r.id), ['ask#0', 'sup#0', 'relay#0', 'news#0']);
  assert.equal(m.more, true);
  await m.loadOlder();
  assert.deepEqual(w.state.before, [undefined, 10]);
  assert.equal(m.more, false);
  assert.deepEqual(m.rows.map((r) => r.id).slice(-2), ['old#0', 'trip#0']);
  assert.equal(m.rows[4].point.canRewind, false);
  assert.equal(m.rows[4].branch, 'tripA#0');
  assert.equal(m.rows[4].blockedKey, 'rewind_point_blocked_before_compact');
  assert.equal(m.rows[5].branch, undefined);
  assert.equal(m.rows[5].blockedKey, 'rewind_point_blocked_before_compact_no_branch');

  // Non-advancing page terminates list.
  const stuck = makeWorld('ask#0', {
    pages: [
      { items: conv.slice(3), hasMore: true, history: 'h1' },
      { items: conv.slice(3), hasMore: true, history: 'h1' },
    ],
  });
  const sm = new RewindPointModel('ask#0', stuck.hub);
  await sm.refresh();
  await sm.loadOlder();
  assert.equal(sm.more, false);
  assert.equal(sm.rows.length, 4);
});

test('RewindPointSheetHost guards close during running and ignores stale onDone', () => {
  const host = new RewindPointSheetHost();
  const w1 = makeWorld('ask#0');
  host.present('owner-a', 'ask#0', w1.hub);
  const first = host.model;
  assert.equal(host.open, true);
  first.running = true;
  host.close(false);
  assert.equal(host.open, true, 'must not dismiss while running');
  first.running = false;
  host.sync('owner-a', true);
  assert.equal(host.open, true);
  assert.equal(first.markVersion, 1);

  // Switch conversation while open: closes sheet.
  host.sync('owner-b', true);
  assert.equal(host.open, false);
  assert.equal(host.model, undefined);

  // Late onDone from an older sheet leaves newer sheet open.
  host.present('owner-b', 'sup#0', makeWorld('sup#0').hub);
  host.closeIfSame(first);
  assert.equal(host.open, true);
  host.closeIfSame(host.model);
  assert.equal(host.open, false);
});

test('RewindPointSheet & RewindStuckTurn ArkUI V2 hygiene, governance placement, unique IDs, and wiring', () => {
  for (const [label, src] of [
    ['components/rewind/RewindPointSheet.ets', sheetSrc],
    ['components/RewindStuckTurn.ets', stuckSrc],
  ]) {
    assert.deepEqual(src.match(/#[0-9A-Fa-f]{6,8}\b/g) ?? [], [], `${label}: no hardcoded hex colors`);
    assert.doesNotMatch(src, /:\s*(?:any|unknown)\b|\bas\s+(?:any|unknown)\b/, `${label}: ArkTS strict types`);
    const textCount = (src.match(/\bText\(/g) ?? []).length;
    const minCount = (src.match(/\.minFontScale\(Tokens\.typeMinScale\(/g) ?? []).length;
    const maxCount = (src.match(/\.maxFontScale\(Tokens\.typeMaxScale\(/g) ?? []).length;
    assert.ok(textCount > 0, `${label}: expected Text() calls`);
    assert.equal(minCount, textCount, `${label}: every Text() must set minFontScale`);
    assert.equal(maxCount, textCount, `${label}: every Text() must set maxFontScale`);
  }

  // Canonical Apple #41768 naming & discovery.py allowlisted recovery hook (no *Button struct name).
  assert.match(stuckSrc, /export struct RewindStuckTurn\b/);
  assert.doesNotMatch(stuckSrc, /RewindStuckTurnButton/);
  assert.match(stuckSrc, /private recover\(\): void/);
  assert.match(stuckSrc, /\.onClick\(\(\) => this\.recover\(\)\)/);
  assert.doesNotMatch(sheetSrc, /RewindStuckTurn/);

  // Every .id(...) literal across RewindPointSheet.ets and RewindStuckTurn.ets is unique and absent from Conversation.ets.
  const convSrc = readEts('components/Conversation.ets');
  const sheetIds = [...sheetSrc.matchAll(/\.id\('([^']+)'/g)].map((m) => m[1]);
  const stuckIds = [...stuckSrc.matchAll(/\.id\('([^']+)'/g)].map((m) => m[1]);
  const literalIds = [...sheetIds, ...stuckIds];
  assert.ok(sheetIds.length >= 15);
  assert.deepEqual(stuckIds, ['chat.rewind_stuck_turn']);
  assert.equal(new Set(literalIds).size, literalIds.length, 'duplicate literal .id() across rewind UI components');
  for (const id of literalIds) {
    assert.equal(convSrc.includes(`.id('${id}'`), false, `ID collision with Conversation.ets: ${id}`);
  }

  // Subagent guard, visibilityRevision lease, @Trace @Monitor, and rewind-any-point wiring.
  assert.match(convSrc, /this\.messages\.isSubagentSession\(\)/);
  assert.match(convSrc, /this\.messages\.supportsRewindAnyPoint\(\)/);
  assert.match(convSrc, /visibilityRevision:\s*\(\):\s*number\s*=>\s*this\.messages\.revisionVisibilityRevision/);
  assert.match(convSrc, /stuckRewindItemId:\s*this\.messages\.stuckRewindTurnItemId\(\)/);
  // Scope dismissal assertions strictly to the rewindPoint bindSheet statement (never an earlier unrelated bindSheet).
  const rewindSheetMatch = convSrc.match(/\.bindSheet\(\$\$this\.rewindPoint\.open,[^\n]+/);
  assert.ok(rewindSheetMatch, 'missing rewindPoint.open bindSheet');
  const rewindSheetStmt = rewindSheetMatch[0];
  assert.match(rewindSheetStmt, /this\.branchHistorySheetContent\(true\)/);
  assert.match(rewindSheetStmt, /onWillAppear:\s*\(\):\s*void\s*=>\s*\{\s*this\.rewindPoint\.beginPresentation\(\);\s*\}/);
  assert.match(rewindSheetStmt, /onWillDismiss:\s*\(action:\s*DismissSheetAction\):\s*void\s*=>\s*\{\s*if\s*\(this\.rewindPoint\.canDismiss\(\)\)\s*action\.dismiss\(\);\s*\}/);
  assert.match(rewindSheetStmt, /onDisappear:\s*\(\):\s*void\s*=>\s*\{\s*this\.rewindPoint\.endPresentation\(\);\s*\}/);
  const branchSheetMatch = convSrc.match(/\.bindSheet\(\$\$this\.branchPickerOpen,[^\n]+/);
  assert.ok(branchSheetMatch, 'missing branchPickerOpen bindSheet');
  assert.match(branchSheetMatch[0], /this\.branchHistorySheetContent\(false\)/);

  assert.match(convSrc, /@Monitor\('revisions\.branchRevision',\s*'revisions\.branchLoading',\s*'revisions\.editState',\s*'revisions\.editItemId',\s*'revisions\.editOptimisticText'\)\s*\n\s*revisionViewChanged\(\)/);
  assert.match(convSrc, /@Monitor\('active',\s*'messages\.viewingHistory',\s*'model',\s*'model\.profile',\s*'model\.connected',\s*'model\.selected',\s*'model\.sessions',\s*'model\.conversations',\s*'model\.decision',\s*'model\.viewerRole',\s*'model\.revisionItemsVersion',\s*'revisions\.branchRevision',\s*'revisions\.branchLoading',\s*'revisions\.editState'\)\s*\n\s*private syncRewindPoint\(\)/);
  assert.doesNotMatch(convSrc, /@Monitor\([^)]*'model\.transcriptVersion'/);
  assert.ok(convSrc.trimEnd().split('\n').length < 3500, `Conversation.ets must stay < 3500 lines`);

  // ArkUI V2 reactivity & P2 UI details in RewindPointModel / RewindPointSheet / NormalizedPrimitives.
  assert.match(modelSrc, /@Trace private checkedKey: string = '';/);
  assert.match(modelSrc, /@Trace private checkedPoint: string \| null = null;/);
  assert.match(modelSrc, /@Trace private checkedAttempt: number = -1;/);
  assert.match(modelSrc, /@Trace private retryStopKey: string = '';/);
  assert.match(sheetSrc, /closeEnabled:\s*!this\.model\.running/);
  assert.match(sheetSrc, /void this\.model\.retryList\(\)/);
  assert.match(sheetSrc, /primaryRewindTurnItemId\(row\.turn\.entry\)/);
  assert.match(sheetSrc, /primaryRewindTurnItemId\(this\.model\.cut\.turn\.entry\)/);
  assert.match(sheetSrc, /row\.turn\.preview/);
  assert.match(readEts('design/NormalizedPrimitives.ets'), /@Param closeEnabled: boolean = true;/);

  assert.match(readEts('components/ConversationTranscriptList.ets'), /stuckRewindItemId:\s*this\.stuckRewindItemId/);
  const branchViews = readEts('components/BranchHistoryViews.ets');
  assert.match(branchViews, /import \{ RewindPointSheet \} from '\.\/rewind\/RewindPointSheet';/);
  assert.match(branchViews, /import \{ RewindStuckTurn \} from '\.\/RewindStuckTurn';/);
  assert.match(branchViews, /RewindStuckTurn\(\{[\s\S]*?enabledState:\s*this\.enabledState/);
  assert.doesNotMatch(branchViews, /RewindStuckTurnButton/);
  assert.match(branchViews, /@Param rewindOnly: boolean = false;/);
  assert.match(branchViews, /RewindPointSheet\(\{/);

  assert.match(modelSrc, /createConversationRewindPointHub/);
  assert.doesNotMatch(readEts('components/ConversationControllers.ets'), /RewindPointSheet/);
  assert.doesNotMatch(readEts('models/ConversationMessages.ets'), /from '\.\.\/components\//);
  assert.doesNotMatch(modelSrc, /from '\.\.\/components\//);

  // Index.ets stays below 4000 lines.
  const indexLines = readEts('pages/Index.ets').trimEnd().split('\n').length;
  assert.ok(indexLines < 4000, `Index.ets expected < 4000 lines, got ${indexLines}`);
});

test('Conversation messageAction and runMessageAction gate subagents and route rewind_any_point to RewindPointSheet', () => {
  const convSrc = readEts('components/Conversation.ets');
  const extract = (name) => {
    const start = convSrc.indexOf('  private ' + name + '(');
    assert.ok(start >= 0, `missing ${name}`);
    const firstLine = convSrc.slice(start, convSrc.indexOf('\n', start));
    return firstLine.endsWith('}') ? firstLine : convSrc.slice(start, convSrc.indexOf('\n  }', start) + 4);
  };
  const code = ['messageMore', 'messagePinned', 'canUseMessageRevision', 'messageAction', 'runMessageAction'].map(extract).join('\n');
  const Host = new Function(
    'tr',
    'Symbols',
    '$r',
    'translationActionLabel',
    stripTypeScriptTypes('class Host {\n' + code + '\n}') + '\nreturn Host;',
  )((k) => k, {}, (k) => k, () => 'translate');

  const msg = { id: 'm1', itemId: 'item-1#0', ownerTarget: 'chat-a', role: 'assistant', text: 'Reply', historical: false };
  const makeHost = (opts = {}) => {
    const calls = [];
    const host = Object.assign(new Host(), {
      active: true,
      viewingHistory: false,
      model: { target: () => 'chat-a', canAskOnTheSide: () => false, sideParentRow: () => undefined },
      readAloud: { active: false },
      messagePlacements: { visibility: new Map([['core/message.rewind-conversation', 'more'], ['core/message.fork', 'more']]), edited: new Set() },
      messages: {
        isSubagentSession: () => opts.subagent === true,
        supportsRewindAnyPoint: () => opts.rewindAnyPoint === true,
        offersTranslation: () => false,
        captureRevisionMenuLease: () => {},
      },
      revisions: {
        branchLoading: opts.branchLoading === true,
        editState: opts.editState ?? 'idle',
        canFork: () => true,
        canRewind: () => opts.legacyRewind !== false,
        canRewindCode: () => false,
        rewindPointEligibility: () => opts.pointEligibility ?? { canRewind: true, blockReason: null },
      },
      messageEligibility: () => ({ blockReason: opts.legacyBlockReason ?? null }),
      openRewindPointSheet: (id) => calls.push(['sheet', id]),
      openRewindConfirmation: (m, mode) => calls.push(['legacy', m.itemId, mode]),
    });
    return { host, calls };
  };

  // Subagent session suppresses message revision actions.
  const sub = makeHost({ subagent: true, rewindAnyPoint: true });
  assert.equal(sub.host.messageAction(msg, 'core/message.rewind-conversation'), undefined);
  assert.equal(sub.host.messageAction(msg, 'core/message.fork'), undefined);

  // Rewind-any-point routes to RewindPointSheet and shows disabled row for before_compact/retired_segment.
  const anyPt = makeHost({ rewindAnyPoint: true });
  assert.deepEqual(anyPt.host.messageAction(msg, 'core/message.rewind-conversation'), {
    id: 'core/message.rewind-conversation',
    label: 'rewind_to_here',
    enabled: true,
  });
  anyPt.host.runMessageAction(msg, 'core/message.rewind-conversation');
  assert.deepEqual(anyPt.calls, [['sheet', 'item-1#0']]);

  for (const reason of ['before_compact', 'retired_segment']) {
    const blocked = makeHost({ rewindAnyPoint: true, pointEligibility: { canRewind: false, blockReason: reason } });
    assert.deepEqual(blocked.host.messageAction(msg, 'core/message.rewind-conversation'), {
      id: 'core/message.rewind-conversation',
      label: 'rewind_to_here',
      enabled: false,
    });
    blocked.host.runMessageAction(msg, 'core/message.rewind-conversation');
    assert.deepEqual(blocked.calls, []);
  }

  // P2 #2: rewind menu item is visibly disabled while branchLoading or in-place editing.
  for (const busy of [{ branchLoading: true }, { editState: 'editing' }]) {
    const busyHost = makeHost({ rewindAnyPoint: true, ...busy });
    assert.deepEqual(busyHost.host.messageAction(msg, 'core/message.rewind-conversation'), {
      id: 'core/message.rewind-conversation',
      label: 'rewind_to_here',
      enabled: false,
    });
    busyHost.host.runMessageAction(msg, 'core/message.rewind-conversation');
    assert.deepEqual(busyHost.calls, []);
  }

  // Legacy capability falls back to openRewindConfirmation.
  const legacy = makeHost({ rewindAnyPoint: false });
  legacy.host.runMessageAction(msg, 'core/message.rewind-conversation');
  assert.deepEqual(legacy.calls, [['legacy', 'item-1#0', 'conversation']]);
});

test('P1 #1: multipart image-first target (m#0 -> m#1) canonicalizes cleanly and rejects cross-line mismatch', async () => {
  const multipartItems = [
    { id: 'm#0', seq: 1, role: 'user', kind: 'image', text: '' },
    { id: 'm#1', seq: 2, role: 'user', kind: 'text', text: '<persona-context kind="note">meta</persona-context>\nThis one' },
    { id: 'a#0', seq: 3, role: 'assistant', kind: 'text', text: 'Reply' },
  ];
  assert.equal(primaryRewindTurnItemId(multipartItems.slice(0, 2)), 'm#1');
  assert.equal(canonicalRewindPointTarget('m#0', multipartItems), 'm#1');
  assert.equal(canonicalRewindPointTarget('m#1', multipartItems), 'm#1');
  assert.equal(canonicalRewindPointTarget('a#0', multipartItems), 'a#0');
  assert.equal(primaryRewindTurnItemId([{ id: 'img#0', seq: 1, role: 'user', kind: 'image', text: '' }]), 'img#0');

  // Server canonicalizes requested m#0 -> m#1 on the same line without moved: true.
  const w = makeWorld('m#0', {
    items: multipartItems,
    preview: { targetItemId: 'm#1', turns: 1, boundary: 'a' },
    rewindResult: { done: true, prompt: 'This one', inputCleared: true, draftUnchanged: true },
  });
  const m = new RewindPointModel('m#0', w.hub);
  await m.runCheck();
  assert.equal(m.ready, true, 'same-line canonicalization m#0 -> m#1 must succeed without moved: true');
  assert.equal(m.error, '');
  assert.equal(m.cut?.source, 'you');
  assert.equal(m.cut?.words, 'This one');
  assert.equal(await m.confirm(), true);
  assert.deepEqual(w.state.sent, [{ id: 'm#1', stop: undefined, expectedHistory: 'h1', expectedBoundary: 'a' }]);
  assert.deepEqual(w.state.composed, ['This one']);

  // Cross-line mismatch without moved: true must still be rejected.
  const mismatch = makeWorld('m#0', {
    items: multipartItems,
    preview: { targetItemId: 'other#0', turns: 1, boundary: 'a' },
  });
  const mm = new RewindPointModel('m#0', mismatch.hub);
  await mm.runCheck();
  assert.equal(mm.ready, false);
  assert.equal(mm.error, 'session_revision_failed');

  // R2 P1 #1: Cross-line thinking-only -> assistant text canonicalization (rewind_point_test.go:83)
  // succeeds with midTurn: true and moved: false (both loaded in snapshot and fetched via hub.item).
  const thinkingTranscript = [
    { id: 'u1#0', seq: 10, role: 'user', kind: 'text', text: 'Run tools' },
    { id: '90b77456#0', seq: 20, role: 'assistant', kind: 'thinking', text: 'Thinking step' },
    { id: 'd8d5dc22#0', seq: 21, role: 'assistant', kind: 'text', text: 'Answer after thinking' },
  ];
  const thinkWorld = makeWorld('d8d5dc22#0', {
    items: thinkingTranscript,
    preview: { targetItemId: '90b77456#0', midTurn: true, moved: false, turns: 1, boundary: 'd8d5dc22' },
  });
  const tm = new RewindPointModel('d8d5dc22#0', thinkWorld.hub);
  await tm.runCheck();
  assert.equal(tm.ready, true, 'thinking-only -> text cross-line canonicalization must be accepted when midTurn=true');
  assert.equal(tm.error, '');
  assert.equal(await tm.confirm(), true);
  assert.deepEqual(thinkWorld.state.sent, [{ id: '90b77456#0', stop: undefined, expectedHistory: 'h1', expectedBoundary: 'd8d5dc22' }]);

  // Folded thinking-only item fetched via hub.item() WITH a real `kind: 'fold'` placeholder at the
  // folded sequence in `items` is also accepted cleanly.
  const foldedWorld = makeWorld('d8d5dc22#0', {
    items: [
      thinkingTranscript[0],
      { id: 'fold-20', seq: 20, role: 'assistant', kind: 'fold', text: '1 step' },
      thinkingTranscript[2],
    ],
    preview: { targetItemId: '90b77456#0', midTurn: true, moved: false, turns: 1, boundary: 'd8d5dc22' },
  });
  let fetchedIds = [];
  foldedWorld.hub.item = async (id) => {
    fetchedIds.push(id);
    return id === '90b77456#0' ? thinkingTranscript[1] : undefined;
  };
  const fm = new RewindPointModel('d8d5dc22#0', foldedWorld.hub);
  await fm.runCheck();
  assert.equal(fm.ready, true, 'folded thinking-only item with fold placeholder at same seq must be accepted');
  assert.deepEqual(fetchedIds, ['90b77456#0'], 'must reuse prefetched item without duplicate hub.item call');

  // Non-thinking cross-line item with midTurn=true and moved=false MUST still be rejected.
  const nonThinkingMid = makeWorld('d8d5dc22#0', {
    items: [
      { id: 'u1#0', seq: 10, role: 'user', kind: 'text', text: 'Run tools' },
      { id: 'prev#0', seq: 20, role: 'assistant', kind: 'text', text: 'Earlier visible reply' },
      { id: 'd8d5dc22#0', seq: 21, role: 'assistant', kind: 'text', text: 'Later reply' },
    ],
    preview: { targetItemId: 'prev#0', midTurn: true, moved: false, turns: 1, boundary: 'd8d5dc22' },
  });
  const nm = new RewindPointModel('d8d5dc22#0', nonThinkingMid.hub);
  await nm.runCheck();
  assert.equal(nm.ready, false, 'non-thinking cross-line mismatch without moved=true must still fail');
});

test('P1 #2, P1 #3, P2 #1, P2 #3: RewindPointSheet.syncContent() dedupes in-flight checks, tracks first error, retries failed refresh, and refreshes on listSignature change', async () => {
  const syncStart = sheetSrc.indexOf('  private syncContent(): void {');
  assert.ok(syncStart >= 0, 'missing syncContent');
  const syncBody = sheetSrc.slice(syncStart, sheetSrc.indexOf('\n  }', syncStart) + 4);
  const SheetHarness = new Function(
    stripTypeScriptTypes(
      'class SheetHarness {\n' +
        '  model: any;\n' +
        '  lastListModel: any = undefined;\n' +
        '  lastListMark: string = "";\n' +
        '  lastListPointNull: boolean = false;\n' +
        syncBody +
        '\n}',
    ) + '\nreturn SheetHarness;',
  )();

  // 1) Streaming markVersion bumps while preview is in flight MUST NOT starve or duplicate preview.
  let resolvePreview;
  let previewCalls = 0;
  let listSig = 'h1|1|0|0|0|0|1|full|0|1';
  const items = sampleConversation();
  let pageCalls = [];
  let pageResponses = [];
  const hub = {
    chat: () => ({ history: 'h1', running: true, queuedCount: 0, items, listSignature: listSig }),
    evaluate: (id, item) => makeWorld(id, { items }).hub.evaluate(id, item),
    page: async (beforeSeq) => {
      pageCalls.push(beforeSeq);
      return pageResponses.shift();
    },
    pageError: () => 'offline',
    item: async () => undefined,
    preview: (id) => {
      previewCalls++;
      return new Promise((resolve) => { resolvePreview = () => resolve({ preview: { targetItemId: id, turns: 1, working: true, boundary: 'b1' } }); });
    },
    rewind: async () => ({ done: true, prompt: '' }),
    compose: () => {},
  };
  const model = new RewindPointModel('ask#0', hub);
  const sheet = new SheetHarness();
  sheet.model = model;
  sheet.syncContent();
  assert.equal(previewCalls, 1);
  // Rapid streaming updates bump markVersion and invoke syncContent repeatedly.
  for (let i = 0; i < 5; i++) {
    items.push({ id: `tok#${i}`, seq: 100 + i, role: 'assistant', kind: 'text', text: 'streaming' });
    model.noteChatChanged();
    sheet.syncContent();
  }
  assert.equal(previewCalls, 1, 'streaming updates on same checkKey must not cancel or duplicate in-flight preview');
  resolvePreview();
  await new Promise((r) => setImmediate(r));
  assert.equal(model.ready, true, 'single in-flight preview must complete despite streaming updates');

  // 2) First preview failure reads both @Trace checkedKey and @Trace checkError on initial render so UI subscribes.
  const failWorld = makeWorld('ask#0', { previewAnswers: [{ errorKey: 'session_revision_timeout', failureKey: 'timeout' }] });
  const failModel = new RewindPointModel('ask#0', failWorld.hub);
  let checkedKeyReads = 0;
  let checkErrorReads = 0;
  let checkedKeyVal = failModel.checkedKey;
  let checkErrorVal = failModel.checkError;
  Object.defineProperty(failModel, 'checkedKey', {
    get() { checkedKeyReads++; return checkedKeyVal; },
    set(v) { checkedKeyVal = v; },
    configurable: true,
  });
  Object.defineProperty(failModel, 'checkError', {
    get() { checkErrorReads++; return checkErrorVal; },
    set(v) { checkErrorVal = v; },
    configurable: true,
  });
  assert.equal(failModel.error, '');
  assert.ok(checkedKeyReads >= 1, 'initial error read must subscribe to @Trace checkedKey');
  assert.ok(checkErrorReads >= 1, 'initial error read must subscribe to @Trace checkError without short-circuiting');
  await failModel.runCheck();
  assert.equal(failModel.error, 'session_revision_timeout');
  assert.equal(failModel.ready, false);

  // 3) listMark dedupe refreshes when listSignature (pendingInteractions/revision) changes under identical mark,
  //    and skips redundant refresh when unrelated session state does not change listSignature.
  pageResponses = [
    { items: sampleConversation(), hasMore: false, history: 'h1' },
    undefined, // simulated failed refresh on an already-exhausted list (more === false)
    { items: sampleConversation(), hasMore: false, history: 'h1' },
  ];
  model.choose(null);
  sheet.syncContent();
  await new Promise((r) => setImmediate(r));
  assert.equal(pageCalls.length, 1);
  assert.equal(model.more, false);

  // Unrelated session update: markVersion bumps, listMark unchanged -> NO refresh spam.
  model.noteChatChanged();
  sheet.syncContent();
  await new Promise((r) => setImmediate(r));
  assert.equal(pageCalls.length, 1, 'unchanged listMark must not spam refresh()');

  // pendingInteractions changes while [history, running, queuedCount, endId] stays identical -> triggers refresh (which fails).
  listSig = 'h1|1|0|1|1|0|1|full|0|1';
  model.noteChatChanged();
  sheet.syncContent();
  await new Promise((r) => setImmediate(r));
  assert.equal(pageCalls.length, 2, 'pendingInteractions/listSignature change must trigger refresh()');
  assert.equal(model.listError, 'offline');
  assert.equal(model.more, false);

  // Failed refresh on exhausted list (more === false) MUST retry refresh via retryList().
  await model.retryList();
  assert.equal(pageCalls.length, 3, 'retryList() must retry failed refresh even when more === false');
  assert.equal(pageCalls[2], undefined, 'retryList() after failed refresh must pass beforeSeq=undefined');
  assert.equal(model.listError, '');

  // 4) R2 P1 #2: Rapid concurrent refresh() ticks coalesce instead of aborting/starving turn-picker loading.
  const pendingRefreshes = [];
  const coalesceHub = {
    chat: () => ({ history: 'h1', running: true, queuedCount: 0, items: sampleConversation() }),
    evaluate: (id, item) => makeWorld(id).hub.evaluate(id, item),
    page: () => new Promise((resolve) => pendingRefreshes.push(resolve)),
    pageError: () => 'offline',
    item: async () => undefined,
    preview: async (id) => ({ preview: { targetItemId: id, turns: 1, boundary: 'b1' } }),
    rewind: async () => ({ done: true, prompt: '' }),
    compose: () => {},
  };
  const cm = new RewindPointModel('ask#0', coalesceHub);
  cm.choose(null);
  void cm.refresh();
  void cm.refresh();
  void cm.refresh();
  void cm.refresh();
  assert.equal(pendingRefreshes.length, 1, 'concurrent same-history refreshes must coalesce without aborting the in-flight request');
  pendingRefreshes.shift()({ items: sampleConversation(), hasMore: false, history: 'h1' });
  await new Promise((r) => setImmediate(r));
  assert.equal(cm.pages, 1, 'first refresh must complete and populate rows instead of being starved');
  assert.ok(cm.rows.length > 0);
  assert.equal(pendingRefreshes.length, 1, 'coalesced ticks must schedule exactly one trailing refresh');
  pendingRefreshes.shift()({ items: sampleConversation(), hasMore: false, history: 'h1' });
  await new Promise((r) => setImmediate(r));
  assert.equal(cm.pages, 2);
  assert.equal(pendingRefreshes.length, 0);

  // 5) R3 P1 #2: 4 consecutive loadOlder() steps with concurrent same-history queue-bump refreshes
  //    MUST let each in-flight loadOlder() commit first and preserve older rows (`old#0`) across trailing refreshes.
  const conv = sampleConversation();
  const pagedSlices = [
    { before: undefined, page: { items: conv.slice(7), hasMore: true, history: 'h1' } },   // supA#0, ask#0, askA#0 (seq 31..41)
    { before: 31, page: { items: conv.slice(5, 7), hasMore: true, history: 'h1' } },       // relay#0, sup#0 (seq 20..30)
    { before: 20, page: { items: conv.slice(3, 5), hasMore: true, history: 'h1' } },       // news#0, newsA#0 (seq 10..11)
    { before: 10, page: { items: conv.slice(2, 3), hasMore: true, history: 'h1' } },       // old#0 (seq 3)
    { before: 3, page: { items: conv.slice(0, 2), hasMore: false, history: 'h1' } },       // trip#0, tripA#0 (seq 1..2)
  ];
  let queuedCount = 0;
  const inflightPages = [];
  const loadOlderHub = {
    chat: () => ({ history: 'h1', running: false, queuedCount, items: conv.slice(7) }),
    evaluate: (id, item) => makeWorld(id, { items: conv }).hub.evaluate(id, item),
    page: (beforeSeq) => new Promise((resolve) => inflightPages.push({ beforeSeq, resolve })),
    pageError: () => 'offline',
    item: async () => undefined,
    preview: async (id) => ({ preview: { targetItemId: id, turns: 1, boundary: 'b1' } }),
    rewind: async () => ({ done: true, prompt: '' }),
    compose: () => {},
  };
  const lm = new RewindPointModel('ask#0', loadOlderHub);
  lm.choose(null);
  void lm.refresh();
  assert.equal(inflightPages.length, 1);
  inflightPages.shift().resolve(pagedSlices[0].page);
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(lm.rows.map((r) => r.id), ['ask#0']);

  for (let step = 1; step <= 4; step++) {
    void lm.loadOlder();
    assert.equal(inflightPages.length, 1, `step ${step}: loadOlder should dispatch`);
    assert.equal(inflightPages[0].beforeSeq, pagedSlices[step].before);
    // Concurrent same-history queue bump triggers refresh() while loadOlder() is in flight!
    queuedCount++;
    lm.noteChatChanged();
    void lm.refresh();
    assert.equal(inflightPages.length, 1, `step ${step}: same-history refresh must coalesce instead of preempting loadOlder`);
    // Resolve loadOlder() -> older rows commit, then exactly one trailing refresh dispatches.
    inflightPages.shift().resolve(pagedSlices[step].page);
    await new Promise((r) => setImmediate(r));
    assert.equal(inflightPages.length, 1, `step ${step}: trailing refresh must dispatch after loadOlder commits`);
    assert.equal(inflightPages[0].beforeSeq, undefined);
    // Resolve trailing newest-page refresh -> must merge with and preserve older rows!
    inflightPages.shift().resolve(pagedSlices[0].page);
    await new Promise((r) => setImmediate(r));
    assert.equal(inflightPages.length, 0);
  }
  assert.equal(lm.more, false);
  assert.ok(lm.rows.some((r) => r.id === 'old#0'), 'old#0 must land and stay preserved across concurrent same-history refreshes');
  assert.deepEqual(lm.rows.map((r) => r.id), ['ask#0', 'sup#0', 'relay#0', 'news#0', 'old#0', 'trip#0']);
});

test('P1 #4 & P1 #5: RewindStuckTurn.recover(), openRewindPointSheet() double-tap & guards, stale onDisappear, and history transition revocation', async () => {
  // 1) Executable RewindStuckTurn.recover() honors enabledState.
  const recStart = stuckSrc.indexOf('  private recover(): void {');
  assert.ok(recStart >= 0);
  const recBody = stuckSrc.slice(recStart, stuckSrc.indexOf('\n  }', recStart) + 4);
  const StuckHarness = new Function(
    'Haptics',
    stripTypeScriptTypes(
      'class StuckHarness {\n  itemId: string = "ask#0";\n  enabledState: boolean = true;\n  onRecover: (id: string) => void = () => {};\n' +
        recBody +
        '\n}',
    ) + '\nreturn StuckHarness;',
  )({ tap() {} });
  const recovered = [];
  const stuckComp = new StuckHarness();
  stuckComp.onRecover = (id) => recovered.push(id);
  stuckComp.enabledState = false;
  stuckComp.recover();
  assert.deepEqual(recovered, [], 'disabled RewindStuckTurn must not fire onRecover');
  stuckComp.enabledState = true;
  stuckComp.recover();
  assert.deepEqual(recovered, ['ask#0']);

  // 2) Executable Conversation.openRewindPointSheet(): branchPickerOpen transition, double-tap dedupe, branchLoading/editState/stuck revalidation.
  const convSrc = readEts('components/Conversation.ets');
  const openStart = convSrc.indexOf('  private openRewindPointSheet(');
  assert.ok(openStart >= 0);
  const openBody = convSrc.slice(openStart, convSrc.indexOf('\n  }', openStart) + 4);
  const OpenHarness = new Function(
    'rewindTurnLine',
    'createConversationRewindPointHub',
    stripTypeScriptTypes('class OpenHarness {\n' + openBody + '\n}') + '\nreturn OpenHarness;',
  )(rewindTurnLine, () => makeWorld('m#1').hub);

  const conv = new OpenHarness();
  Object.assign(conv, {
    active: true,
    viewingHistory: false,
    branchPickerOpen: true,
    branchPickerGroup: { group_id: 'g1' },
    rewindPoint: new RewindPointSheetHost(),
    model: {
      connected: true,
      selected: { key: () => 'k1' },
      connectionGeneration: () => 1,
      scope: () => 's1',
      target: () => 't1',
      loadChat: async () => {},
    },
    revisions: {
      branchLoading: false,
      editState: 'idle',
      rewindPointEligibility: () => ({ canRewind: true }),
    },
    messages: {
      supportsRewindAnyPoint: () => true,
      canonicalRewindItemId: (id) => (id === 'm#0' ? 'm#1' : id),
      stuckRewindTurnItemId: () => 'm#1',
      rewindPointChatSnapshot: () => ({ history: 'h1', running: false, queuedCount: 0, items: [] }),
      revisionVisibilityRevision: 1,
      revisionCacheError: '',
    },
    getUIContext: () => ({ showAlertDialog() {} }),
  });

  // Blocked during branchLoading or in-place edit.
  conv.revisions.branchLoading = true;
  conv.openRewindPointSheet('m#0', true);
  assert.equal(conv.rewindPoint.open, false);
  conv.revisions.branchLoading = false;
  conv.revisions.editState = 'editing';
  conv.openRewindPointSheet('m#0', true);
  assert.equal(conv.rewindPoint.open, false);
  conv.revisions.editState = 'idle';

  // Stuck revalidation rejects stale stuck item ID.
  conv.messages.stuckRewindTurnItemId = () => '';
  conv.openRewindPointSheet('m#0', true);
  assert.equal(conv.rewindPoint.open, false);
  conv.messages.stuckRewindTurnItemId = () => 'm#1';

  // Opening from branchPickerOpen closes branchPickerOpen and canonicalizes m#0 -> m#1.
  conv.openRewindPointSheet('m#0', true);
  assert.equal(conv.branchPickerOpen, false);
  assert.equal(conv.branchPickerGroup, undefined);
  assert.equal(conv.rewindPoint.open, true);
  const firstModel = conv.rewindPoint.model;
  assert.equal(firstModel.point, 'm#1');

  // Rapid double-tap with m#0 or m#1 does NOT replace the active model.
  conv.openRewindPointSheet('m#0', true);
  conv.openRewindPointSheet('m#1', false);
  assert.equal(conv.rewindPoint.model, firstModel, 'double-tap must reuse active model without replacing it');

  // 3) R2 P1 #4: ArkUI bindSheet retiring-sheet lifecycle promotes queued replacement only on onDisappear,
  //    and close(true) / owner switch cancels a queued replacement before exit finishes.
  const host = new RewindPointSheetHost();
  host.present('owner-a', 'ask#0', makeWorld('ask#0').hub);
  const sheetA = host.model;
  host.beginPresentation(); // A appears
  host.close(true); // A starts exiting (retiringCount = 1)
  assert.equal(host.open, false);
  // Request replacement B BEFORE A's onDisappear fires: must queue B without flipping open=true prematurely.
  host.present('owner-a', 'sup#0', makeWorld('sup#0').hub);
  assert.equal(host.open, false, 'must wait for retiring A onDisappear before opening B');
  assert.equal(host.model, undefined);
  assert.equal(host.isShowing('owner-a', 'sup#0'), true, 'double-tap guard recognizes queued pending replacement');
  // A's onDisappear fires -> promotes B and opens cleanly!
  host.endPresentation();
  assert.equal(host.open, true, 'retiring A onDisappear must promote queued replacement B');
  const sheetB = host.model;
  assert.equal(sheetB?.point, 'sup#0');
  assert.notEqual(sheetA, sheetB);
  host.beginPresentation(); // B appears
  // Test cancelling a queued replacement on close(true) / owner switch before B exits:
  host.close(true); // B starts exiting (retiringCount = 1)
  host.present('owner-a', 'news#0', makeWorld('news#0').hub); // C queued
  assert.equal(host.open, false);
  host.sync('owner-b', true); // owner switched -> cancels queued C
  host.endPresentation(); // B's onDisappear finishes -> C must NOT open!
  assert.equal(host.open, false, 'cancelled pending replacement must not open after retiring sheet finishes');
  assert.equal(host.model, undefined);
  // Running sheet dismissal protection & R3 P1 #4 interactive canDismiss() -> present(B) -> endPresentation():
  host.present('owner-b', 'news#0', makeWorld('news#0').hub);
  const sheetC = host.model;
  host.beginPresentation();
  sheetC.running = true;
  assert.equal(host.canDismiss(), false, 'canDismiss must reject while active sheet is running');
  host.endPresentation();
  assert.equal(host.open, true);
  sheetC.running = false;
  // Interactive dismissal (onWillDismiss -> canDismiss() -> action.dismiss()):
  assert.equal(host.canDismiss(), true);
  assert.equal(host.open, false, 'interactive canDismiss must mark sheet retiring immediately');
  assert.equal(host.model, undefined);
  // Replacement presented BEFORE interactive exit's onDisappear arrives:
  host.present('owner-b', 'ask#0', makeWorld('ask#0').hub);
  assert.equal(host.open, false, 'replacement after interactive canDismiss must wait for retiring onDisappear');
  assert.equal(host.model, undefined);
  assert.equal(host.isShowing('owner-b', 'ask#0'), true);
  // Retiring sheet C's onDisappear finishes -> promotes replacement D and keeps it alive!
  host.endPresentation();
  assert.equal(host.open, true, 'retiring interactive sheet onDisappear must promote queued replacement');
  const sheetD = host.model;
  assert.equal(sheetD?.point, 'ask#0');
  host.beginPresentation();
  assert.equal(host.open, true);
  assert.equal(host.model, sheetD);
  // Closing D interactively with no replacement ends cleanly closed:
  assert.equal(host.canDismiss(), true);
  host.close(true); // extra close before onDisappear must NOT double-increment retiringCount
  host.endPresentation();
  assert.equal(host.open, false);
  assert.equal(host.model, undefined);

  // 4) R2 P1 #3: Production Conversation.syncRewindPoint() + ConversationMessages.syncHistoryRevisionVisibility()
  //    advance revisionVisibilityRevision on branchLoading=true and viewingHistory=true, revoking in-flight rewind ACKs.
  const msgsSrc = readEts('models/ConversationMessages.ets');
  assert.match(msgsSrc, /this\.syncHistoryRevisionVisibility\(view\.viewing_history \|\| keepBranchWhileLoading, this\.revisions\.branchLoading\)/);
  const extractMsgMethod = (sig) => {
    const start = msgsSrc.indexOf(sig);
    assert.ok(start >= 0, `missing ${sig}`);
    const firstLine = msgsSrc.slice(start, msgsSrc.indexOf('\n', start));
    return firstLine.endsWith('}') ? firstLine : msgsSrc.slice(start, msgsSrc.indexOf('\n  }', start) + 4);
  };
  const VisHarness = new Function(
    stripTypeScriptTypes(
      'class VisHarness {\n' +
        '  viewingHistory: boolean = false;\n' +
        '  wasBranchLoading: boolean = false;\n' +
        '  revisionVisibilityRevision: number = 10;\n' +
        '  revisionMenuLease: any = { id: "lease" };\n' +
        '  supportsRewindAnyPoint(): boolean { return true; }\n' +
        extractMsgMethod('  syncHistoryRevisionVisibility(') + '\n' +
        extractMsgMethod('  private invalidateRevisionMenuContext(') + '\n' +
        '}',
    ) + '\nreturn VisHarness;',
  )();
  const syncRewindStart = convSrc.indexOf('  private syncRewindPoint(): void {');
  assert.ok(syncRewindStart >= 0, 'missing Conversation.syncRewindPoint');
  const syncRewindBody = convSrc.slice(syncRewindStart, convSrc.indexOf('\n  }', syncRewindStart) + 4);
  const SyncRewindHarness = new Function(
    stripTypeScriptTypes('class SyncRewindHarness {\n' + syncRewindBody + '\n}') + '\nreturn SyncRewindHarness;',
  )();

  const visState = new VisHarness();
  let resolveRewind;
  let reloaded = 0;
  let dialogs = 0;
  let draft = 'keep draft';
  const row = { key: () => 'r1', machine: 'm1', session: 's1', id: 's1', data: () => ({ can_fork: true }) };
  const client = {
    selected: row,
    connected: true,
    draft,
    draftRevision: 'd1',
    connectionGeneration: () => 1,
    scope: () => 'sc',
    target: () => 'tg',
    owns: () => true,
    updateDraft: (w) => { draft = w; client.draft = w; },
    persistDraft: async () => {},
  };
  const rev = {
    isCurrent: () => true,
    currentEpoch: () => 1,
    branchLoading: false,
    rewindPointEligibility: () => ({ canRewind: true, needsStop: false, blockReason: null, alternative: null, restoresText: true }),
    canFork: () => false,
    fingerprint: () => '',
    previewRewindPoint: async () => ({ targetItemId: 'ask#0', turns: 1, boundary: 'b1' }),
    rewindToPoint: () => new Promise((resolve) => { resolveRewind = resolve; }),
  };
  const hub = createConversationRewindPointHub({
    uiContext: { showAlertDialog: () => { dialogs++; } },
    model: client,
    revisions: rev,
    snapshot: () => ({ history: 'h1', running: false, queuedCount: 0, items: sampleConversation() }),
    visibilityRevision: () => visState.revisionVisibilityRevision,
    onCacheError: () => {},
    onReloadOriginal: (still) => { if (still()) reloaded++; },
  });
  const syncHost = new RewindPointSheetHost();
  const ownerKey = JSON.stringify([client.connectionGeneration(), client.scope(), client.target()]);
  syncHost.present(ownerKey, 'ask#0', hub);
  const inflightModel = syncHost.model;
  const convSync = Object.assign(new SyncRewindHarness(), {
    active: true,
    viewingHistory: false,
    model: client,
    revisions: rev,
    messages: visState,
    rewindPoint: syncHost,
  });

  await inflightModel.runCheck();
  const confirmP = inflightModel.confirm();
  await Promise.resolve();
  // Branch load starts -> production Conversation.syncRewindPoint() fires via @Monitor('revisions.branchLoading')!
  rev.branchLoading = true;
  convSync.syncRewindPoint();
  assert.equal(visState.revisionVisibilityRevision, 11, 'syncRewindPoint on branchLoading=true must bump revisionVisibilityRevision');
  assert.equal(visState.revisionMenuLease, undefined);
  assert.equal(syncHost.open, false, 'syncRewindPoint on branchLoading=true must close rewind sheet');
  resolveRewind({
    state: 'done',
    prompt: 'Rewound words',
    inputCleared: true,
    capturedDraft: 'keep draft',
    capturedDraftRevision: 'd1',
    draftUnchanged: true,
    canFillDraft: false,
  });
  assert.equal(await confirmP, false, 'branchLoading transition via syncRewindPoint must revoke in-flight rewind ACK');
  assert.equal(reloaded, 0, 'revoked rewind ACK must not reload conversation');
  assert.equal(dialogs, 0, 'revoked rewind ACK must not show draft replacement dialog');
  assert.equal(draft, 'keep draft', 'revoked rewind ACK must not modify draft');
  // Entering viewingHistory after branchLoading finishes also bumps revisionVisibilityRevision cleanly.
  rev.branchLoading = false;
  convSync.syncRewindPoint();
  const beforeHist = visState.revisionVisibilityRevision;
  convSync.viewingHistory = true;
  convSync.syncRewindPoint();
  assert.equal(visState.revisionVisibilityRevision, beforeHist + 1);
});

test('P1 #6: unloaded before_compact reply withholds row.branch so UI never offers a dead-end Branch button', async () => {
  const conv = sampleConversation();
  const row = { key: () => 'r1', machine: 'm1', session: 's1', id: 's1', data: () => ({ can_fork: true }) };
  const client = {
    selected: row,
    connected: true,
    draft: '',
    draftRevision: 'd1',
    connectionGeneration: () => 1,
    scope: () => 'sc',
    target: () => 'tg',
    owns: () => true,
  };
  let loadedReplies = new Set(); // tripA#0 is NOT loaded in live SessionRevision.items
  const rev = {
    isCurrent: () => true,
    currentEpoch: () => 1,
    rewindPointEligibility: (id, item) => makeWorld(id, { items: conv, canFork: true }).hub.evaluate(id, item),
    canFork: (replyId) => loadedReplies.has(replyId),
    fingerprint: (replyId) => (loadedReplies.has(replyId) ? 'fp-' + replyId : ''),
    loadTurnPickerPage: async () => ({ items: conv, hasMore: false, history: 'h1' }),
    rewindPointError: '',
  };
  const hub = createConversationRewindPointHub({
    uiContext: { showAlertDialog: () => {} },
    model: client,
    revisions: rev,
    snapshot: () => ({ history: 'h1', running: false, queuedCount: 0, items: conv.slice(4) }),
    visibilityRevision: () => 1,
    onCacheError: () => {},
    onReloadOriginal: () => {},
  });

  // Unloaded replyBefore ('tripA#0') -> row.branch withheld, copy switches to no-branch variant.
  const m1 = new RewindPointModel('ask#0', hub);
  m1.choose(null);
  await m1.refresh();
  const oldRowUnloaded = m1.rows.find((r) => r.id === 'old#0');
  assert.equal(oldRowUnloaded?.point.blockReason, 'before_compact');
  assert.equal(oldRowUnloaded?.branch, undefined, 'unloaded reply must withhold Branch button');
  assert.equal(oldRowUnloaded?.blockedKey, 'rewind_point_blocked_before_compact_no_branch');

  // Once replyBefore ('tripA#0') IS loaded in live SessionRevision.items -> row.branch offered cleanly.
  loadedReplies = new Set(['tripA#0']);
  const m2 = new RewindPointModel('ask#0', hub);
  m2.choose(null);
  await m2.refresh();
  const oldRowLoaded = m2.rows.find((r) => r.id === 'old#0');
  assert.equal(oldRowLoaded?.branch, 'tripA#0');
  assert.equal(oldRowLoaded?.blockedKey, 'rewind_point_blocked_before_compact');
});

test('P1 #7: stuckRewindTurnItemId() caches across renders without copying transcriptItems and SessionRevision indexes prompts once per snapshot', () => {
  const msgsSrc = readEts('models/ConversationMessages.ets');
  const extractMsg = (name) => {
    const start = msgsSrc.indexOf('  ' + name + '(');
    assert.ok(start >= 0, `missing ConversationMessages.${name}`);
    const firstLine = msgsSrc.slice(start, msgsSrc.indexOf('\n', start));
    return firstLine.endsWith('}') ? firstLine : msgsSrc.slice(start, msgsSrc.indexOf('\n  }', start) + 4);
  };
  const WireStub = {
    text: (obj, key) => (obj && typeof obj[key] === 'string' ? obj[key] : ''),
    bool: (obj, key) => obj?.[key] === true,
  };
  const MsgHarness = new Function(
    'Wire',
    'stuckRewindTurn',
    'canonicalRewindPointTarget',
    stripTypeScriptTypes(
      'class MsgHarness {\n' +
        '  viewingHistory: boolean = false;\n' +
        '  stuckRewindCacheKey: string = "";\n' +
        '  stuckRewindCacheSelRaw: string = "";\n' +
        '  stuckRewindCacheSessRaw: string = "";\n' +
        '  stuckRewindCacheConvRaw: string = "";\n' +
        '  stuckRewindCacheValue: string = "";\n' +
        extractMsg('stuckRewindTurnItemId') +
        '\n}',
    ) + '\nreturn MsgHarness;',
  )(WireStub, stuckRewindTurn, canonicalRewindPointTarget);

  let transcriptCopies = 0;
  let items = [
    { id: 'm#0', seq: 1, role: 'user', kind: 'image', text: '' },
    { id: 'm#1', seq: 2, role: 'user', kind: 'text', text: 'Failed prompt' },
    { id: 'e#0', seq: 3, role: 'assistant', kind: 'provider_error', text: 'boom' },
  ];
  const selRow = {
    key: () => 'row-1',
    state: 'idle',
    raw: '{"capabilities":{"rewind_any_point":true}}',
    data: () => ({ capabilities: { rewind_any_point: true } }),
  };
  const m = new MsgHarness();
  Object.assign(m, {
    supportsRewindAnyPoint: () => true,
    model: {
      connected: true,
      isChat: () => true,
      selected: selRow,
      target: () => 't1',
      revisionItemsVersion: 1,
      viewerRole: 'full',
      decision: undefined,
      revisionSessionRow: () => selRow,
      revisionConversationRow: () => undefined,
      hasLocalSendInFlight: () => false,
      hasCompactionInFlight: () => false,
      transcriptItems: () => {
        transcriptCopies++;
        return items.slice();
      },
    },
    revisions: {
      rewindState: 'idle',
      branchLoading: false,
      editState: 'idle',
      branchRevision: 0,
      currentEpoch: () => 1,
      isCurrent: () => true,
      rewindPointEligibility: () => ({ canRewind: true }),
    },
  });

  // First call computes & canonicalizes multipart m#0 -> m#1.
  assert.equal(m.stuckRewindTurnItemId(), 'm#1');
  assert.equal(transcriptCopies, 1);
  // Repeated renders hit O(1) cache without copying transcriptItems().
  assert.equal(m.stuckRewindTurnItemId(), 'm#1');
  assert.equal(m.stuckRewindTurnItemId(), 'm#1');
  assert.equal(transcriptCopies, 1, 'repeated renders must not copy transcriptItems() on cache hit');
  // Bumping revisionItemsVersion invalidates cache and recomputes.
  m.model.revisionItemsVersion = 2;
  items = [...items, { id: 'ok#0', seq: 4, role: 'assistant', kind: 'text', text: 'Recovered' }];
  assert.equal(m.stuckRewindTurnItemId(), '');
  assert.equal(transcriptCopies, 2);

  // SessionRevision promptForItem and findItemById each build their map ONCE per items snapshot.
  const revSrc = readEts('models/SessionRevision.ets');
  const pStart = revSrc.indexOf('  private promptForItem(');
  assert.ok(pStart >= 0, 'missing SessionRevision.promptForItem');
  const pBody = revSrc.slice(pStart, revSrc.indexOf('\n  }', pStart) + 4);
  const fStart = revSrc.indexOf('  private findItemById(');
  assert.ok(fStart >= 0, 'missing SessionRevision.findItemById');
  const fBody = revSrc.slice(fStart, revSrc.indexOf('\n  }', fStart) + 4);
  let promptScans = 0;
  const RevPromptHarness = new Function(
    'sessionRevisionEntry',
    'sessionRevisionPrompts',
    stripTypeScriptTypes(
      'class RevPromptHarness {\n' +
        '  items: any[] = [];\n' +
        '  itemIndexSnapshot: any = undefined;\n' +
        '  itemById: Map<string, any> = new Map();\n' +
        '  promptIndexSnapshot: any = undefined;\n' +
        '  promptByEntry: Map<string, any> = new Map();\n' +
        fBody + '\n' +
        pBody + '\n' +
        '}',
    ) + '\nreturn RevPromptHarness;',
  )(sessionRevisionEntry, (list) => {
    promptScans++;
    return sessionRevisionPrompts(list);
  });
  const rh = new RevPromptHarness();
  rh.items = sampleConversation();
  assert.ok(rh.promptForItem('ask#0'));
  assert.ok(rh.promptForItem('trip#0'));
  assert.ok(rh.promptForItem('old#0'));
  assert.equal(rh.promptForItem('sup#0'), undefined);
  assert.equal(promptScans, 1, 'prompt index must scan snapshot only once across multiple turn lookups');
  // R2 P1 #5: itemById map is built once per snapshot and serves O(1) lookups for present and absent items.
  const firstItem = rh.findItemById('tripA#0');
  const firstMap = rh.itemById;
  assert.equal(firstItem?.id, 'tripA#0');
  assert.equal(rh.findItemById('missing#0'), undefined);
  assert.equal(rh.findItemById('askA#0')?.id, 'askA#0');
  assert.equal(rh.itemById, firstMap, 'itemById map must be reused across lookups on the same snapshot');
  // Replacing snapshot rebuilds both indices once.
  rh.items = sampleConversation();
  assert.ok(rh.promptForItem('ask#0'));
  assert.equal(promptScans, 2);
  assert.equal(rh.findItemById('tripA#0')?.id, 'tripA#0');
  assert.notEqual(rh.itemById, firstMap, 'new snapshot must rebuild itemById map');

  // R2 P1 #2 & P2 #1: rewindPointChatSnapshot omits streaming revisionItemsVersion while running and tracks pending_switch.
  const snapBody = extractMsg('rewindPointChatSnapshot');
  const SnapHarness = new Function(
    'Wire',
    stripTypeScriptTypes('class SnapHarness {\n' + snapBody + '\n}') + '\nreturn SnapHarness;',
  )({
    text: (obj, key) => (obj && typeof obj[key] === 'string' ? obj[key] : ''),
    bool: (obj, key) => obj?.[key] === true,
    number: (obj, key) => (obj && typeof obj[key] === 'number' ? obj[key] : 0),
    object: (obj, key) => (obj && obj[key] && typeof obj[key] === 'object' ? obj[key] : {}),
  });
  let sessPayload = { state: 'working', pending_switch: {} };
  const snapRow = {
    machine: 'm1',
    session: 's1',
    id: 's1',
    state: 'working',
    data: () => sessPayload,
  };
  const sh = Object.assign(new SnapHarness(), {
    model: {
      selected: snapRow,
      decision: undefined,
      viewerRole: 'full',
      revisionItemsVersion: 10,
      revisionSessionRow: () => snapRow,
      revisionConversationRow: () => undefined,
      transcriptHistory: () => 'h1',
      transcriptItems: () => [],
    },
    revisions: { branchRevision: 0 },
  });
  const s1 = sh.rewindPointChatSnapshot().listSignature;
  sh.model.revisionItemsVersion = 11;
  const s2 = sh.rewindPointChatSnapshot().listSignature;
  assert.equal(s1, s2, 'streaming revisionItemsVersion ticks while running must not churn listSignature');
  sessPayload = { state: 'working', pending_switch: { target: 'codex' } };
  const s3 = sh.rewindPointChatSnapshot().listSignature;
  assert.notEqual(s2, s3, 'pending_switch change must update listSignature');
});
