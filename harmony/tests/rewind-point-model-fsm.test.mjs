import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import {
  buildRewindPointFactSpecs,
  buildRewindPointMark,
  classifyRewindPointFailure,
  containingRewindTurn,
  evaluateRewindPoint,
  listRewindTurns,
  rewindPointBlockStringKey,
  rewindPointFailureToStringKey,
  rewindTurnLine,
  rewindTurnOneLine,
  rewindTurnSourceStringKey,
} from '../entry/src/main/ets/core/RewindPoints.ts';
import {
  restoreAcknowledgedSessionDraft,
  sessionRevisionDraftStillCaptured,
} from '../entry/src/main/ets/core/ConversationRevisionLease.ts';

// Hook loader for importing real SessionRevision.ets & Wire.ets in deterministic ownership regressions.
registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/SessionRevision.ets')) {
      if (specifier === '@kit.ArkTS') return { url: 'rpm-fsm:arkts', shortCircuit: true };
      if (specifier === './ClientModel') return { url: 'rpm-fsm:client', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'rpm-fsm:repository', shortCircuit: true };
      if (specifier === '../platform/HubTransport') return { url: 'rpm-fsm:transport', shortCircuit: true };
      if (specifier === '../core/SessionRevision')
        return { url: new URL('../core/SessionRevision.ts', context.parentURL).href, shortCircuit: true };
      if (specifier === '../core/RewindEdit')
        return { url: new URL('../core/RewindEdit.ts', context.parentURL).href, shortCircuit: true };
      if (specifier === '../core/RewindPoints')
        return { url: new URL('../core/RewindPoints.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'rpm-fsm:arkts') {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'let n = 0; export const util = { generateRandomUUID: () => "uuid-" + (++n) };',
      };
    }
    if (url === 'rpm-fsm:client') {
      return { format: 'module', shortCircuit: true, source: 'export class ClientModel {}' };
    }
    if (url === 'rpm-fsm:repository') {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export class HubRepository {} export const segment = encodeURIComponent;',
      };
    }
    if (url === 'rpm-fsm:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status, code, resultUnknown = false, resultPending = false, fields = {}) {
              super(code || String(status));
              this.status = status;
              this.code = code || '';
              this.resultUnknown = resultUnknown;
              this.resultPending = resultPending;
              this.fields = fields || {};
            }
          }
        `,
      };
    }
    if (url.endsWith('.ets')) {
      const src = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src) };
    }
    return next(url, context);
  },
});

const { SessionRevision } = await import('../entry/src/main/ets/models/SessionRevision.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HttpFailure } = await import('rpm-fsm:transport');

const readEts = (rel) => readFileSync(new URL(`../entry/src/main/ets/${rel}`, import.meta.url), 'utf8');
const rawModelSrc = readEts('models/RewindPointModel.ets');

/**
 * Compiles the real RewindPointModel, RewindPointSheetHost, and createConversationRewindPointHub
 * from models/RewindPointModel.ets (optionally mutated for anti-vacuity selftests).
 */
function compileRewindModel(sourceTransform = (s) => s) {
  const transformed = sourceTransform(rawModelSrc);
  const body = transformed
    .slice(transformed.indexOf('export interface RewindPointPageResult'))
    .replace(/@ObservedV2\s*/g, '')
    .replace(/@Trace\s+/g, '')
    .replace(/^export /gm, '');

  return new Function(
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
    stripTypeScriptTypes(body) + '\nreturn { RewindPointModel, RewindPointSheetHost, createConversationRewindPointHub };',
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
}

const { RewindPointModel, RewindPointSheetHost, createConversationRewindPointHub } = compileRewindModel();

function createRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (s + 0x6d2b79f5) >>> 0;
    let t = Math.imul(s ^ (s >>> 15), 1 | s);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function pick(rng, list) {
  return list[Math.floor(rng() * list.length)];
}

/**
 * Sample transcript including:
 * - pre-compact turns (with and without preceding assistant reply for branch fallback)
 * - retired segment turn
 * - patrol & supervision turns (non-owner, must NOT restore draft)
 * - multi-part user turn on line `u3` (`u3#0` image-only + `u3#1` text) so line-level scan
 *   must inspect ALL items on the line, not just the first matching item!
 * - latest assistant reply `a3#0` and user turn `u4#0`
 */
function baseTranscript() {
  return [
    { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'First turn before compact', before_compact: true },
    { id: 'a1#0', seq: 2, role: 'assistant', kind: 'text', text: 'Reply one before compact', before_compact: true },
    { id: 'u2#0', seq: 3, role: 'user', kind: 'text', text: 'Second turn before compact', before_compact: true },
    { id: 'a2#0', seq: 4, role: 'assistant', kind: 'text', text: 'Reply two before compact', before_compact: true },
    { id: 'ret#0', seq: 5, role: 'user', kind: 'text', text: 'Retired turn', retired_segment: true },
    { id: 'patrol#0', seq: 10, role: 'user', kind: 'text', text: 'Morning check', source: { kind: 'patrol', title: 'Patrol' } },
    { id: 'patrolA#0', seq: 11, role: 'assistant', kind: 'text', text: 'All green' },
    { id: 'sup#0', seq: 20, role: 'user', kind: 'text', text: 'Supervision follow-up', source: { kind: 'supervision', title: 'Supervisor' } },
    { id: 'supA#0', seq: 21, role: 'assistant', kind: 'text', text: 'Handled' },
    { id: 'u3#0', seq: 30, role: 'user', kind: 'image', text: '' },
    { id: 'u3#1', seq: 31, role: 'user', kind: 'text', text: 'Multi-part user prompt text' },
    { id: 'a3#0', seq: 32, role: 'assistant', kind: 'text', text: 'Latest assistant reply' },
    { id: 'u4#0', seq: 40, role: 'user', kind: 'text', text: 'Newest user prompt' },
  ];
}

const TARGET_CANDIDATES = ['u4#0', 'u3#0', 'a3#0', 'sup#0', 'patrol#0'];

// --- Independent Reference Oracle Helpers (zero reliance on production RewindPoints/RewindPointModel getters) ---

function refLinePrefix(id) {
  const idx = id.indexOf('#');
  return idx >= 0 ? id.slice(0, idx) : id;
}

function refStartsTurn(item) {
  const isUserInput =
    item.role === 'user' && (item.kind === 'text' || (item.kind === 'image' && !item.tool_use_id && !item.toolUseId));
  return (isUserInput || item.wake === true) && item.queued !== true && item.withdrawn !== true;
}

function refComputeMark(world) {
  let endId = '';
  if (world.running) {
    for (let i = world.items.length - 1; i >= 0; i--) {
      if (refStartsTurn(world.items[i])) {
        endId = world.items[i].id;
        break;
      }
    }
  } else if (world.items.length > 0) {
    endId = world.items[world.items.length - 1].id;
  }
  return `h${world.historyNum}|${world.running ? 'running' : ''}|${Math.max(0, world.queuedCount)}|${endId}`;
}

/** Independent rule: inspects ALL items sharing the line prefix (not just first match). */
function refLineRestoresText(liveItems, cachedItems, listHistory, liveHistory, requestedPoint, moved) {
  if (moved === true || !requestedPoint) return false;
  const line = refLinePrefix(requestedPoint);
  const liveIds = new Set(liveItems.map((x) => x.id));
  const pool = liveItems.slice();
  if (cachedItems.length > 0 && listHistory === liveHistory) {
    for (const c of cachedItems) {
      if (!liveIds.has(c.id)) pool.push(c);
    }
  }
  for (const item of pool) {
    if (refLinePrefix(item.id) !== line) continue;
    const isOrdinaryOwnerText =
      item.role === 'user' &&
      item.kind === 'text' &&
      typeof item.text === 'string' &&
      item.text.trim().length > 0 &&
      !item.source &&
      !item.from &&
      item.wake !== true &&
      item.injected !== true &&
      item.queued !== true &&
      item.withdrawn !== true &&
      item.before_compact !== true &&
      item.retired_segment !== true;
    if (isOrdinaryOwnerText) return true;
  }
  return false;
}

function refEvaluateItem(world, item) {
  if (world.isSubagent) {
    return { canRewind: false, needsStop: false, blockReason: 'unsupported', alternative: null, restoresText: false };
  }
  if (!item) {
    return { canRewind: false, needsStop: false, blockReason: 'not_yours', alternative: null, restoresText: false };
  }
  if (item.retired_segment) {
    return { canRewind: false, needsStop: false, blockReason: 'retired_segment', alternative: null, restoresText: false };
  }
  if (item.before_compact) {
    return {
      canRewind: false,
      needsStop: false,
      blockReason: 'before_compact',
      alternative: world.canFork ? 'branch' : null,
      restoresText: false,
    };
  }
  const ownerText =
    item.role === 'user' &&
    item.kind === 'text' &&
    typeof item.text === 'string' &&
    item.text.trim().length > 0 &&
    !item.source &&
    !item.from &&
    item.wake !== true &&
    item.injected !== true;
  return {
    canRewind: true,
    needsStop: world.running,
    blockReason: null,
    alternative: null,
    restoresText: ownerText,
  };
}

function deriveRefView(ref, world) {
  const curMark = ref.running || ref.done ? ref.heldMark : refComputeMark(world);
  const curKey = ref.point === null ? '' : `${ref.point}|${curMark}|${ref.attempt}`;
  const changed = curMark !== ref.chosenMark;
  const checkedValid =
    ref.checked !== null &&
    ref.point !== null &&
    ref.checked.point === ref.point &&
    ref.checked.attempt === ref.attempt &&
    ref.checked.mark === curMark &&
    (ref.checked.targetItemId === ref.point || ref.checked.moved === true);
  const ready = checkedValid && ref.failure === '' && ref.checkError === '' && !ref.running && !ref.done;
  const canRetryStop =
    ref.failureKey === 'not_stopped' &&
    checkedValid &&
    ref.retryStopKey === curKey &&
    !changed &&
    !ref.running &&
    !ref.done;
  const canConfirm = (ready || canRetryStop) && !ref.running && !ref.done;
  return { curMark, curKey, changed, checkedValid, ready, canRetryStop, canConfirm };
}

function runBoundedSeededFsmSuite(ModelCtor, HostCtor, opts = {}) {
  const seeds = opts.seeds ?? [101, 202, 303, 404, 505, 606, 707, 808];
  const stepsPerSeed = opts.stepsPerSeed ?? 100;

  return (async () => {
    const coverage = {
      totalTransitions: 0,
      previewsResolved: 0,
      stalePreviewsIgnored: 0,
      confirmsStarted: 0,
      confirmsBlocked: 0,
      confirmsSucceeded: 0,
      stopRetriesExecuted: 0,
      chooseWhileRunningRejected: 0,
      checkAgainWhileRunningRejected: 0,
      mismatchInvalidations: 0,
      chatChangeInvalidations: 0,
      softCancelBlockedWhileRunning: 0,
      softCancelSucceeded: 0,
      ownerSwitchClosures: 0,
      subagentSyncClosures: 0,
      staleCloseIfSameIgnored: 0,
      pagesLoaded: 0,
      stalePagesIgnored: 0,
      crossHistoryPagesRejected: 0,
      branchFallbacksObserved: 0,
      composeTriggered: 0,
      composeSuppressedOnMovedOrNonUser: 0,
      multiPartLineRestored: 0,
    };

    for (const seed of seeds) {
      const rng = createRng(seed);
      const host = new HostCtor();
      const world = {
        ownerKey: 'owner-1',
        historyNum: 1,
        running: false,
        queuedCount: 0,
        canFork: true,
        isSubagent: false,
        nextSeq: 50,
        items: baseTranscript(),
      };

      let ref = { open: false, ownerKey: '', modelRef: null };
      const pendingPreviews = [];
      const pendingRewinds = [];
      const pendingPages = [];
      const staleModels = [];
      const composedLog = [];
      const rewindDispatches = [];
      const previewDispatches = [];

      const createHubFor = (holder) => ({
        chat: () => ({
          history: `h${world.historyNum}`,
          running: world.running,
          queuedCount: world.queuedCount,
          items: world.items.slice(),
        }),
        evaluate: (itemId, item) => {
          const cand = item ?? world.items.find((x) => x.id === itemId);
          return refEvaluateItem(world, cand);
        },
        page: (beforeSeq) =>
          new Promise((resolve) => {
            pendingPages.push({
              model: holder.model,
              readSeq: ++holder.pageReadSeq,
              older: beforeSeq !== undefined,
              beforeSeq,
              expectedListHistory: ref.modelRef === holder.model ? ref.listHistory : '',
              liveHistoryAtStart: `h${world.historyNum}`,
              resolve,
            });
          }),
        pageError: () => 'session_revision_timeout',
        item: async (itemId) => world.items.find((x) => x.id === itemId),
        preview: (targetItemId) =>
          new Promise((resolve) => {
            const seq = ++holder.previewSeq;
            const markAtStart = refComputeMark(world);
            const attemptAtStart = ref.modelRef === holder.model ? ref.attempt : -1;
            const historyAtStart = `h${world.historyNum}`;
            previewDispatches.push({ model: holder.model, targetItemId });
            pendingPreviews.push({
              model: holder.model,
              seq,
              targetItemId,
              markAtStart,
              attemptAtStart,
              historyAtStart,
              resolve,
            });
          }),
        rewind: (targetItemId, rewindOpts) =>
          new Promise((resolve) => {
            const entry = { model: holder.model, targetItemId, opts: { ...rewindOpts }, resolve };
            rewindDispatches.push(entry);
            pendingRewinds.push(entry);
          }),
        compose: (words, draft) => {
          composedLog.push({ model: holder.model, words, draft });
        },
      });

      const openSheet = (startId) => {
        if (host.model) staleModels.push(host.model);
        const holder = { model: null, previewSeq: 0, pageReadSeq: 0 };
        const hub = createHubFor(holder);
        host.present(world.ownerKey, startId, hub);
        holder.model = host.model;
        ref = {
          open: true,
          ownerKey: world.ownerKey,
          modelRef: host.model,
          holder,
          point: startId,
          attempt: 0,
          chosenMark: refComputeMark(world),
          checked: null,
          checkedErrorKey: '',
          running: false,
          done: false,
          heldMark: '',
          failure: '',
          failureKey: '',
          checkError: '',
          retryStopKey: '',
          listHistory: '',
          items: [],
          beforeSeq: undefined,
          more: true,
          loading: true,
          readInFlight: false,
          readHistoryAtStart: '',
          pendingRefresh: false,
          activeConfirm: null,
        };
      };

      const checkOracle = (label) => {
        assert.equal(host.open, ref.open, `${label}: host.open mismatch`);
        assert.equal(host.model !== undefined, ref.open, `${label}: host.model presence mismatch`);
        if (!ref.open) return;
        const m = host.model;
        const view = deriveRefView(ref, world);
        assert.equal(m.point, ref.point, `${label}: point mismatch`);
        assert.equal(m.attempt, ref.attempt, `${label}: attempt mismatch`);
        assert.equal(m.running, ref.running, `${label}: running mismatch`);
        assert.equal(m.done, ref.done, `${label}: done mismatch`);
        assert.equal(m.currentMark(), view.curMark, `${label}: currentMark mismatch`);
        assert.equal(m.changed, view.changed, `${label}: changed mismatch`);
        assert.equal(m.ready, view.ready, `${label}: ready mismatch`);
        assert.equal(m.canRetryStop, view.canRetryStop, `${label}: canRetryStop mismatch`);
        assert.equal(m.failureKey, ref.failureKey, `${label}: failureKey mismatch`);
        assert.equal(m.isMismatchError, ref.failureKey === 'changed' && (ref.failure !== '' || (ref.checkedErrorKey === view.curKey && ref.checkError !== '')), `${label}: isMismatchError mismatch`);
        if (m.isMismatchError) {
          assert.equal(m.ready, false, `${label}: mismatch error must never leave ready=true`);
        }

        // Verify turn-picker rows newest-first, unique IDs, and branch fallback contract.
        const seen = new Set();
        for (let i = 0; i < m.rows.length; i++) {
          const row = m.rows[i];
          assert.equal(seen.has(row.id), false, `${label}: duplicate row id ${row.id}`);
          seen.add(row.id);
          if (i > 0) {
            assert.ok(row.turn.item.seq <= m.rows[i - 1].turn.item.seq, `${label}: rows must be newest-first`);
          }
          if (row.point.canRewind) {
            assert.equal(row.branch, undefined, `${label}: rewindable row must not offer branch`);
            assert.equal(row.blockedKey, '', `${label}: rewindable row must have empty blockedKey`);
          } else if (row.point.blockReason === 'before_compact') {
            if (row.point.alternative === 'branch' && row.turn.replyBefore) {
              assert.equal(row.branch, row.turn.replyBefore, `${label}: before_compact branch target mismatch`);
              assert.equal(row.blockedKey, 'rewind_point_blocked_before_compact');
            } else {
              assert.equal(row.branch, undefined);
              assert.equal(row.blockedKey, 'rewind_point_blocked_before_compact_no_branch');
            }
          }
        }
      };

      openSheet(pick(rng, TARGET_CANDIDATES));
      checkOracle(`seed=${seed} init`);

      for (let step = 0; step < stepsPerSeed; step++) {
        coverage.totalTransitions++;
        const label = `seed=${seed} step=${step}`;
        if (!ref.open) {
          world.isSubagent = false;
          world.ownerKey = `owner-${1 + Math.floor(rng() * 3)}`;
          openSheet(pick(rng, TARGET_CANDIDATES));
          checkOracle(`${label}:reopen`);
          continue;
        }

        const m = host.model;
        const view = deriveRefView(ref, world);
        const hasPendingPreviewForCurrent = pendingPreviews.some((p) => p.model === m);

        const actions = [];
        const add = (name, weight) => {
          for (let k = 0; k < weight; k++) actions.push(name);
        };
        add('start_check', ref.point !== null && !view.ready && !view.canRetryStop && !ref.running && !ref.done ? (hasPendingPreviewForCurrent ? 2 : 8) : 1);
        if (pendingPreviews.length > 0) add('settle_preview', 10);
        add('start_confirm', view.canRetryStop ? 24 : view.ready ? 12 : 2);
        if (pendingRewinds.length > 0) add('settle_rewind', 10);
        add('choose', ref.running ? 5 : ref.done || view.canRetryStop ? 1 : 2);
        add('check_again', ref.running ? 4 : 1);
        add('mutate_chat', view.ready ? 4 : view.canRetryStop ? 2 : 1);
        add('paginate', view.canRetryStop ? 1 : 3);
        add('cancel_or_stale_close', ref.done ? 6 : view.canRetryStop ? 1 : 2);
        add('owner_or_subagent_sync', view.canRetryStop ? 1 : 2);

        const action = pick(rng, actions);

        if (action === 'start_check') {
          const dispatchesBefore = previewDispatches.length;
          const hasInFlightForCurKey = pendingPreviews.some(
            (flight) =>
              flight.model === ref.modelRef &&
              flight.seq === ref.holder.previewSeq &&
              `${flight.targetItemId}|${flight.markAtStart}|${flight.attemptAtStart}` === view.curKey,
          );
          const shouldDispatch =
            ref.point !== null &&
            view.curKey.length > 0 &&
            !ref.running &&
            !ref.done &&
            !view.checkedValid &&
            ref.checkedErrorKey !== view.curKey &&
            !hasInFlightForCurKey;
          m.runCheck().catch(() => {});
          await Promise.resolve();
          assert.equal(
            previewDispatches.length - dispatchesBefore,
            shouldDispatch ? 1 : 0,
            `${label}: runCheck dispatch count mismatch`,
          );
        } else if (action === 'settle_preview') {
          const idx = Math.floor(rng() * pendingPreviews.length);
          const flight = pendingPreviews.splice(idx, 1)[0];
          const isCurrentModel = ref.open && ref.modelRef === flight.model;
          const isLatestSeq = isCurrentModel && flight.seq === ref.holder.previewSeq;
          const curView = isCurrentModel ? deriveRefView(ref, world) : null;
          const expectedKey = `${flight.targetItemId}|${flight.markAtStart}|${flight.attemptAtStart}`;
          const stillMatching =
            isCurrentModel &&
            isLatestSeq &&
            !ref.running &&
            !ref.done &&
            ref.point === flight.targetItemId &&
            ref.attempt === flight.attemptAtStart &&
            curView.curKey === expectedKey;

          const prevPreview = m.preview;
          const prevReady = m.ready;
          const mode = rng();
          let resolved;
          if (mode < 0.78) {
            const working = rng() < 0.45;
            const moved = rng() < 0.22;
            resolved = {
              preview: {
                targetItemId: moved ? 'u4#0' : flight.targetItemId,
                turns: 1 + Math.floor(rng() * 3),
                working,
                moved,
                midTurn: flight.targetItemId === 'a3#0',
                boundary: `b-${seed}-${step}`,
              },
            };
          } else {
            const fk = pick(rng, ['changed', 'before_compact', 'retired_segment', 'timeout', 'failed']);
            resolved = { errorKey: rewindPointFailureToStringKey(fk), failureKey: fk };
          }
          flight.resolve(resolved);
          await new Promise((r) => setImmediate(r));
          coverage.previewsResolved++;

          if (stillMatching) {
            if (!resolved.preview) {
              ref.checked = null;
              ref.checkedErrorKey = expectedKey;
              ref.retryStopKey = '';
              ref.failureKey = resolved.failureKey;
              ref.checkError = resolved.errorKey;
            } else {
              ref.checked = {
                point: flight.targetItemId,
                attempt: flight.attemptAtStart,
                mark: flight.markAtStart,
                history: flight.historyAtStart,
                targetItemId: resolved.preview.targetItemId,
                moved: resolved.preview.moved === true,
                working: resolved.preview.working === true,
                boundary: resolved.preview.boundary,
              };
              ref.checkedErrorKey = '';
              ref.failure = '';
              ref.failureKey = '';
              ref.checkError = '';
              ref.retryStopKey = '';
            }
          } else {
            coverage.stalePreviewsIgnored++;
            if (isCurrentModel) {
              assert.equal(m.preview, prevPreview, `${label}: stale preview must not overwrite preview`);
              assert.equal(m.ready, prevReady, `${label}: stale preview must not change ready`);
            }
          }
        } else if (action === 'start_confirm') {
          // Independent oracle decides admission and exact expected payload!
          const dispatchesBefore = rewindDispatches.length;
          const expectedCanConfirm = view.canConfirm;
          const expectedStop = view.canConfirm && (ref.checked.working || view.canRetryStop) ? true : undefined;
          const expectedHistory = view.canConfirm && ref.checked.history ? ref.checked.history : undefined;
          const expectedBoundary = view.canConfirm ? ref.checked.boundary : undefined;
          const expectedTarget = view.canConfirm ? ref.checked.targetItemId : undefined;
          const expectedRestores = view.canConfirm
            ? refLineRestoresText(world.items, ref.items, ref.listHistory, `h${world.historyNum}`, ref.point, ref.checked.moved)
            : false;
          const wasRetryStop = view.canRetryStop;

          const confirmPromise = m.confirm();
          await Promise.resolve();

          if (!expectedCanConfirm) {
            const ok = await confirmPromise;
            assert.equal(ok, false, `${label}: oracle disallowed confirm must return false`);
            assert.equal(rewindDispatches.length, dispatchesBefore, `${label}: disallowed confirm must not dispatch`);
            coverage.confirmsBlocked++;
          } else {
            coverage.confirmsStarted++;
            assert.equal(rewindDispatches.length, dispatchesBefore + 1, `${label}: oracle allowed confirm must dispatch`);
            const sent = rewindDispatches[rewindDispatches.length - 1];
            assert.equal(sent.targetItemId, expectedTarget, `${label}: targetItemId mismatch`);
            assert.equal(sent.opts.stop, expectedStop, `${label}: stop flag mismatch`);
            assert.equal(sent.opts.expectedHistory, expectedHistory, `${label}: expectedHistory mismatch`);
            assert.equal(sent.opts.expectedBoundary, expectedBoundary, `${label}: expectedBoundary mismatch`);
            if (wasRetryStop) coverage.stopRetriesExecuted++;

            ref.heldMark = view.curMark;
            ref.running = true;
            ref.failure = '';
            ref.failureKey = '';
            ref.retryStopKey = '';
            ref.activeConfirm = {
              key: view.curKey,
              restores: expectedRestores,
              moved: ref.checked.moved,
              requestedPoint: ref.point,
            };

            // Duplicate confirm while running MUST be rejected immediately.
            const dup = await m.confirm();
            assert.equal(dup, false, `${label}: duplicate confirm while running must return false`);
            assert.equal(rewindDispatches.length, dispatchesBefore + 1);
            coverage.confirmsBlocked++;

            // Soft cancel while running MUST be blocked.
            host.close(false);
            assert.equal(host.open, true, `${label}: soft cancel while running must be blocked`);
            assert.equal(host.model, m);
            coverage.softCancelBlockedWhileRunning++;

            confirmPromise.catch(() => {});
          }
        } else if (action === 'settle_rewind') {
          const flight = pendingRewinds.shift();
          const isCurrentModel = ref.open && ref.modelRef === flight.model;
          const composeBefore = composedLog.length;
          const outcomeRoll = rng();
          let res;
          if (outcomeRoll < 0.42) {
            res = { done: true, prompt: 'Restored user draft', inputCleared: true, draftUnchanged: true };
          } else if (outcomeRoll < 0.80) {
            res = { done: false, errorKey: 'rewind_point_not_stopped', failureKey: 'not_stopped' };
          } else {
            const fk = pick(rng, ['changed', 'failed', 'timeout']);
            res = { done: false, errorKey: rewindPointFailureToStringKey(fk), failureKey: fk };
          }
          flight.resolve(res);
          await new Promise((r) => setImmediate(r));

          if (isCurrentModel) {
            const act = ref.activeConfirm;
            ref.running = false;
            ref.activeConfirm = null;
            if (res.done) {
              ref.done = true;
              coverage.confirmsSucceeded++;
              const didCompose = composedLog.length > composeBefore;
              assert.equal(didCompose, act.restores, `${label}: compose must fire iff independent oracle expects restoresText`);
              if (didCompose) {
                coverage.composeTriggered++;
                if (act.requestedPoint === 'u3#0') coverage.multiPartLineRestored++;
              } else {
                coverage.composeSuppressedOnMovedOrNonUser++;
              }
            } else {
              ref.failureKey = res.failureKey;
              ref.failure = res.errorKey;
              if (res.failureKey === 'not_stopped') {
                ref.retryStopKey = act.key;
              } else {
                ref.retryStopKey = '';
                ref.checked = null;
                ref.checkedErrorKey = '';
                if (res.failureKey === 'changed') coverage.mismatchInvalidations++;
              }
            }
          }
        } else if (action === 'choose') {
          const nextPoint = rng() < 0.30 ? null : pick(rng, TARGET_CANDIDATES);
          const pointBefore = m.point;
          const attemptBefore = m.attempt;
          m.choose(nextPoint);
          if (ref.running || ref.done) {
            assert.equal(m.point, pointBefore, `${label}: choose must be rejected while running/done`);
            assert.equal(m.attempt, attemptBefore, `${label}: choose must not bump attempt while running/done`);
            if (ref.running) coverage.chooseWhileRunningRejected++;
          } else {
            ref.failure = '';
            ref.failureKey = '';
            ref.checkError = '';
            ref.checked = null;
            ref.checkedErrorKey = '';
            ref.retryStopKey = '';
            ref.attempt++;
            ref.point = nextPoint;
            ref.chosenMark = refComputeMark(world);
          }
        } else if (action === 'check_again') {
          const attemptBefore = m.attempt;
          m.checkAgain();
          if (ref.running || ref.done) {
            assert.equal(m.attempt, attemptBefore, `${label}: checkAgain must be rejected while running/done`);
            if (ref.running) coverage.checkAgainWhileRunningRejected++;
          } else {
            ref.failure = '';
            ref.failureKey = '';
            ref.checkError = '';
            ref.checked = null;
            ref.checkedErrorKey = '';
            ref.retryStopKey = '';
            ref.attempt++;
          }
        } else if (action === 'mutate_chat') {
          const mutKind = rng();
          const wasReady = view.ready;
          const wasRetry = view.canRetryStop;
          if (mutKind < 0.35) {
            world.historyNum++;
          } else if (mutKind < 0.67) {
            world.running = !world.running;
          } else {
            world.queuedCount = (world.queuedCount + 1) % 3;
            world.items.push({
              id: `dyn${world.nextSeq}#0`,
              seq: world.nextSeq++,
              role: 'user',
              kind: 'text',
              text: `Live turn ${world.nextSeq}`,
            });
          }
          host.sync(world.ownerKey, true);
          const liveHist = `h${world.historyNum}`;
          if (ref.listHistory && ref.listHistory !== liveHist) {
            ref.holder.pageReadSeq++;
            ref.items = [];
            ref.listHistory = '';
            ref.beforeSeq = undefined;
            ref.more = true;
            ref.loading = false;
            ref.readInFlight = false;
            ref.readHistoryAtStart = '';
            ref.pendingRefresh = false;
            assert.deepEqual(m.rows, [], `${label}: history change must reset stale cached rows`);
          }
          const afterView = deriveRefView(ref, world);
          if ((wasReady && !afterView.ready) || (wasRetry && !afterView.canRetryStop)) {
            coverage.chatChangeInvalidations++;
          }
        } else if (action === 'paginate') {
          world.canFork = rng() < 0.7;
          if (rng() < 0.55) {
            const liveHist = `h${world.historyNum}`;
            m.refresh().catch(() => {});
            if (ref.readInFlight && (!liveHist || !ref.readHistoryAtStart || liveHist === ref.readHistoryAtStart)) {
              ref.pendingRefresh = true;
            } else {
              ref.pendingRefresh = false;
              ref.readInFlight = true;
              ref.readHistoryAtStart = liveHist;
              ref.loading = true;
            }
          } else if (ref.more && !ref.loading) {
            const liveHist = `h${world.historyNum}`;
            m.loadOlder().catch(() => {});
            ref.readInFlight = true;
            ref.readHistoryAtStart = liveHist;
            ref.loading = true;
          }
          await Promise.resolve();
          if (pendingPages.length > 0 && rng() < 0.85) {
            const idx = rng() < 0.35 ? 0 : pendingPages.length - 1;
            const pageFlight = pendingPages.splice(idx, 1)[0];
            const isCurrentModel = ref.open && ref.modelRef === pageFlight.model;
            const isLatestRead = isCurrentModel && pageFlight.readSeq === ref.holder.pageReadSeq;
            const rowsBefore = m.rows.map((r) => r.id);
            const loadingBefore = m.loading;
            const pagesBefore = m.pages;

            const pRoll = rng();
            let payload;
            if (pRoll < 0.14) {
              payload = undefined;
            } else if (pRoll < 0.28) {
              // Deliberately deliver a stale cross-history page to exercise cross-generation rejection!
              payload = { items: world.items.slice(0, 5), hasMore: false, history: `h${Math.max(0, world.historyNum - 1)}` };
            } else if (!pageFlight.older) {
              payload = { items: world.items.slice(5), hasMore: true, history: `h${world.historyNum}` };
            } else if (pRoll < 0.82) {
              payload = { items: world.items.slice(0, 5), hasMore: false, history: `h${world.historyNum}` };
            } else {
              payload = { items: world.items.slice(5), hasMore: true, history: `h${world.historyNum}` };
            }

            pageFlight.resolve(payload);
            await new Promise((r) => setImmediate(r));

            let triggerTrailing = false;
            let didReset = false;
            if (!isCurrentModel || !isLatestRead) {
              coverage.stalePagesIgnored++;
              if (isCurrentModel) {
                assert.deepEqual(m.rows.map((r) => r.id), rowsBefore, `${label}: stale page must not alter rows`);
                assert.equal(m.loading, loadingBefore, `${label}: stale page must not alter loading`);
                assert.equal(m.pages, pagesBefore, `${label}: stale page must not bump pages`);
              }
            } else if (!payload) {
              ref.loading = false;
              triggerTrailing = ref.pendingRefresh;
              if (!triggerTrailing) {
                assert.equal(m.loading, false);
                assert.ok(m.listError.length > 0);
              }
            } else {
              const liveHist = `h${world.historyNum}`;
              const incompatible =
                (payload.history && payload.history !== liveHist) ||
                (pageFlight.older &&
                  ((pageFlight.expectedListHistory && payload.history !== pageFlight.expectedListHistory) ||
                    (ref.listHistory && payload.history !== ref.listHistory) ||
                    pageFlight.liveHistoryAtStart !== liveHist));
              if (incompatible) {
                coverage.crossHistoryPagesRejected++;
                const staleAgainstLive = Boolean(payload.history && payload.history !== liveHist);
                const shouldReset = staleAgainstLive
                  ? Boolean(ref.listHistory && ref.listHistory !== liveHist)
                  : pageFlight.older;
                if (shouldReset) {
                  didReset = true;
                  ref.items = [];
                  ref.listHistory = '';
                  ref.beforeSeq = undefined;
                  ref.more = true;
                  ref.loading = false;
                  ref.readInFlight = false;
                  ref.readHistoryAtStart = '';
                  ref.pendingRefresh = false;
                  assert.deepEqual(m.rows, [], `${label}: cross-history page must reset stale rows`);
                  assert.equal(m.more, true);
                  assert.equal(m.loading, false);
                } else {
                  ref.loading = false;
                  triggerTrailing = ref.pendingRefresh;
                  assert.deepEqual(m.rows.map((r) => r.id), rowsBefore, `${label}: stale page must not overwrite current rows`);
                  if (!triggerTrailing) assert.equal(m.loading, false);
                }
              } else {
                const firstSeq = payload.items.length > 0 ? payload.items[0].seq : undefined;
                if (pageFlight.older) {
                  const known = new Set(ref.items.map((e) => e.id));
                  const limit = ref.beforeSeq !== undefined ? ref.beforeSeq : Number.MAX_SAFE_INTEGER;
                  const moved = firstSeq !== undefined && firstSeq < limit;
                  const fresh = payload.items.filter((e) => !known.has(e.id));
                  ref.items = fresh.concat(ref.items);
                  if (moved) ref.beforeSeq = firstSeq;
                  ref.more = payload.hasMore && moved;
                } else {
                  const lastSeq = ref.items.length > 0 ? ref.items[ref.items.length - 1].seq : -1;
                  const meets = firstSeq !== undefined && ref.listHistory.length > 0 && payload.history === ref.listHistory && lastSeq >= firstSeq;
                  if (meets && firstSeq !== undefined) {
                    ref.items = ref.items.filter((e) => e.seq < firstSeq).concat(payload.items.slice());
                  } else {
                    ref.items = payload.items.slice();
                    ref.beforeSeq = firstSeq;
                    ref.more = payload.hasMore && firstSeq !== undefined;
                  }
                  ref.listHistory = pageFlight.history ?? payload.history;
                }
                ref.loading = false;
                triggerTrailing = ref.pendingRefresh;
                coverage.pagesLoaded++;
                if (m.rows.some((r) => r.branch !== undefined)) coverage.branchFallbacksObserved++;
              }
            }
            if (isCurrentModel && isLatestRead && !didReset) {
              ref.readInFlight = false;
              ref.readHistoryAtStart = '';
              if (triggerTrailing) {
                ref.pendingRefresh = false;
                ref.readInFlight = true;
                ref.readHistoryAtStart = `h${world.historyNum}`;
                ref.loading = true;
                await Promise.resolve();
              }
            }
          }
        } else if (action === 'cancel_or_stale_close') {
          if (staleModels.length > 0 && rng() < 0.45) {
            const stale = pick(rng, staleModels);
            host.closeIfSame(stale);
            assert.equal(host.open, true, `${label}: closeIfSame(stale) must not close active sheet`);
            assert.equal(host.model, m);
            coverage.staleCloseIfSameIgnored++;
          } else if (!ref.running) {
            staleModels.push(m);
            host.close(false);
            ref.open = false;
            ref.modelRef = null;
            coverage.softCancelSucceeded++;
          }
        } else {
          staleModels.push(m);
          if (rng() < 0.5) {
            world.ownerKey = `owner-${10 + step}`;
            host.sync(world.ownerKey, true);
            ref.open = false;
            ref.modelRef = null;
            coverage.ownerSwitchClosures++;
          } else {
            world.isSubagent = true;
            host.sync(world.ownerKey, false);
            ref.open = false;
            ref.modelRef = null;
            coverage.subagentSyncClosures++;
            world.isSubagent = false;
          }
        }

        checkOracle(label);
      }

      for (const p of pendingPreviews.splice(0)) p.resolve({ errorKey: 'request_updated', failureKey: 'failed' });
      for (const r of pendingRewinds.splice(0)) r.resolve({ done: false, errorKey: 'request_updated', failureKey: 'failed' });
      for (const pg of pendingPages.splice(0)) pg.resolve(undefined);
      await new Promise((r) => setImmediate(r));
    }

    return coverage;
  })();
}

test('RewindPointModel & RewindPointSheetHost non-circular independent-oracle FSM test (800 transitions across 8 seeds)', async () => {
  const coverage = await runBoundedSeededFsmSuite(RewindPointModel, RewindPointSheetHost);

  assert.ok(coverage.totalTransitions >= 800, `expected >=800 transitions, got ${coverage.totalTransitions}`);
  assert.ok(coverage.previewsResolved >= 35, `too few previews resolved: ${coverage.previewsResolved}`);
  assert.ok(coverage.stalePreviewsIgnored >= 5, `stale preview overtake not exercised: ${coverage.stalePreviewsIgnored}`);
  assert.ok(coverage.confirmsStarted >= 15, `too few confirms started: ${coverage.confirmsStarted}`);
  assert.ok(coverage.confirmsBlocked >= 15, `confirm blocking not exercised: ${coverage.confirmsBlocked}`);
  assert.ok(coverage.confirmsSucceeded >= 5, `too few confirms succeeded: ${coverage.confirmsSucceeded}`);
  assert.ok(coverage.stopRetriesExecuted >= 2, `stop-retry path not exercised: ${coverage.stopRetriesExecuted}`);
  assert.ok(coverage.chooseWhileRunningRejected >= 3, `choose-while-running guard not exercised: ${coverage.chooseWhileRunningRejected}`);
  assert.ok(coverage.checkAgainWhileRunningRejected >= 2, `checkAgain-while-running guard not exercised: ${coverage.checkAgainWhileRunningRejected}`);
  assert.ok(coverage.chatChangeInvalidations >= 5, `chat-change overtake not exercised: ${coverage.chatChangeInvalidations}`);
  assert.ok(coverage.softCancelBlockedWhileRunning >= 15, `running cancel guard not exercised: ${coverage.softCancelBlockedWhileRunning}`);
  assert.ok(coverage.softCancelSucceeded >= 5, `idle cancel not exercised: ${coverage.softCancelSucceeded}`);
  assert.ok(coverage.ownerSwitchClosures >= 5, `owner switch teardown not exercised: ${coverage.ownerSwitchClosures}`);
  assert.ok(coverage.subagentSyncClosures >= 5, `subagent/ineligible teardown not exercised: ${coverage.subagentSyncClosures}`);
  assert.ok(coverage.staleCloseIfSameIgnored >= 5, `stale closeIfSame isolation not exercised: ${coverage.staleCloseIfSameIgnored}`);
  assert.ok(coverage.pagesLoaded >= 5, `turn picker pagination not exercised: ${coverage.pagesLoaded}`);
  assert.ok(coverage.crossHistoryPagesRejected >= 2, `cross-history page rejection not exercised: ${coverage.crossHistoryPagesRejected}`);
  assert.ok(coverage.branchFallbacksObserved >= 2, `branch fallback not exercised: ${coverage.branchFallbacksObserved}`);
  assert.ok(coverage.composeTriggered >= 2, `draft compose path not exercised: ${coverage.composeTriggered}`);
  assert.ok(coverage.composeSuppressedOnMovedOrNonUser >= 2, `compose suppression not exercised: ${coverage.composeSuppressedOnMovedOrNonUser}`);
});

test('FSM oracle tamper/mutant selftest: stripping expectedHistory, expectedBoundary, or running choose-guard MUST fail', async () => {
  // Mutant 1: remove expectedHistory from outgoing confirm payload.
  const m1 = compileRewindModel((src) => {
    const mutated = src.replace('expectedHistory,', 'expectedHistory: undefined,');
    assert.notEqual(mutated, src, 'mutant 1 must modify source');
    return mutated;
  });
  await assert.rejects(
    () => runBoundedSeededFsmSuite(m1.RewindPointModel, m1.RewindPointSheetHost, { seeds: [101, 202, 303], stepsPerSeed: 80 }),
    /expectedHistory mismatch/,
    'oracle must catch missing expectedHistory',
  );

  // Mutant 2: remove expectedBoundary from outgoing confirm payload.
  const m2 = compileRewindModel((src) => {
    const mutated = src.replace('expectedBoundary,', 'expectedBoundary: undefined,');
    assert.notEqual(mutated, src, 'mutant 2 must modify source');
    return mutated;
  });
  await assert.rejects(
    () => runBoundedSeededFsmSuite(m2.RewindPointModel, m2.RewindPointSheetHost, { seeds: [101, 202, 303], stepsPerSeed: 80 }),
    /expectedBoundary mismatch/,
    'oracle must catch missing expectedBoundary',
  );

  // Mutant 3: allow choose() while running (Finding #1 P0 bug!).
  const m3 = compileRewindModel((src) => {
    const mutated = src.replace('choose(id: string | null): void {\n    if (this.running || this.done) return;', 'choose(id: string | null): void {');
    assert.notEqual(mutated, src, 'mutant 3 must modify source');
    return mutated;
  });
  await assert.rejects(
    () => runBoundedSeededFsmSuite(m3.RewindPointModel, m3.RewindPointSheetHost, { seeds: [101, 202, 303], stepsPerSeed: 80 }),
    /choose must be rejected while running/,
    'oracle must catch choose() allowed while running',
  );
});

// --- Deterministic Regressions for Review Findings #1–#4, #6, #8 ---

test('Regression #1 (P0): choose() while running is rejected and stop-retry binds strictly to checked point/attempt', async () => {
  const sent = [];
  let resolveRewind;
  const items = baseTranscript();
  const hub = {
    chat: () => ({ history: 'h1', running: true, queuedCount: 0, items }),
    evaluate: (_id, item) => refEvaluateItem({ isSubagent: false, running: true, canFork: true }, item),
    page: async () => ({ items, hasMore: false, history: 'h1' }),
    pageError: () => '',
    item: async (id) => items.find((x) => x.id === id),
    preview: async (id) => ({ preview: { targetItemId: id, turns: 1, working: true, boundary: 'b-' + id } }),
    rewind: (id, opts) =>
      new Promise((resolve) => {
        sent.push({ id, opts });
        resolveRewind = resolve;
      }),
    compose: () => {},
  };

  const m = new RewindPointModel('u4#0', hub);
  await m.runCheck();
  assert.equal(m.ready, true);

  const firstAttempt = m.confirm();
  await Promise.resolve();
  assert.equal(m.running, true);
  assert.equal(sent.length, 1);
  assert.equal(sent[0].id, 'u4#0');

  // Attempt to switch selection to B (`sup#0`) while A (`u4#0`) is running: MUST be rejected!
  m.choose('sup#0');
  assert.equal(m.point, 'u4#0', 'choose() during running must not change point');

  // A returns `not_stopped`: retry binds strictly to A.
  resolveRewind({ done: false, errorKey: 'rewind_point_not_stopped', failureKey: 'not_stopped' });
  assert.equal(await firstAttempt, false);
  assert.equal(m.point, 'u4#0');
  assert.equal(m.ready, false);
  assert.equal(m.canRetryStop, true);

  // Now switch selection to B while idle: canRetryStop MUST clear so confirm cannot dispatch A!
  m.choose('sup#0');
  assert.equal(m.point, 'sup#0');
  assert.equal(m.canRetryStop, false);
  assert.equal(m.ready, false);
  assert.equal(await m.confirm(), false, 'confirm must refuse after switching point away from not_stopped preview');
  assert.equal(sent.length, 1, 'must NEVER dispatch A again after choosing B');

  // Re-check B, hit not_stopped, retry dispatches B with stop: true.
  await m.runCheck();
  const retryP = m.confirm();
  await Promise.resolve();
  resolveRewind({ done: false, errorKey: 'rewind_point_not_stopped', failureKey: 'not_stopped' });
  assert.equal(await retryP, false);
  assert.equal(m.canRetryStop, true);

  const retry2P = m.confirm();
  await Promise.resolve();
  assert.equal(sent.length, 3);
  assert.equal(sent[2].id, 'sup#0');
  assert.equal(sent[2].opts.stop, true);
  resolveRewind({ done: true, prompt: '' });
  assert.equal(await retry2P, true);
});

test('Regression #2 (P1): cross-history older page is discarded and live transcript text wins over stale cached items', async () => {
  const world = {
    history: 'h1',
    items: [
      { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'OLD H1 text' },
      { id: 'u2#0', seq: 10, role: 'user', kind: 'text', text: 'H1 later turn' },
    ],
  };
  let resolveOlderPage;
  let pageCall = 0;
  const hub = {
    chat: () => ({ history: world.history, running: false, queuedCount: 0, items: world.items }),
    evaluate: (_id, item) => refEvaluateItem({ isSubagent: false, running: false, canFork: true }, item),
    page: (beforeSeq) => {
      pageCall++;
      if (pageCall === 1) {
        return Promise.resolve({ items: [world.items[1]], hasMore: true, history: 'h1' });
      }
      return new Promise((resolve) => {
        resolveOlderPage = resolve;
      });
    },
    pageError: () => '',
    item: async (id) => world.items.find((x) => x.id === id),
    preview: async (id) => ({ preview: { targetItemId: id, turns: 1, boundary: 'b1' } }),
    rewind: async () => ({ done: true, prompt: '' }),
    compose: () => {},
  };

  const m = new RewindPointModel('u1#0', hub);
  await m.refresh();
  assert.deepEqual(m.rows.map((r) => r.id), ['u2#0']);

  // Start loading older h1 page, then replace transcript h1 -> h2 reusing item ID `u1#0` with NEW text!
  const olderPromise = m.loadOlder();
  await Promise.resolve();
  world.history = 'h2';
  world.items = [
    { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'LIVE H2 text' },
  ];

  // Stale h1 older page resolves: MUST NOT merge h1 items into h2!
  resolveOlderPage({ items: [{ id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'OLD H1 text' }], hasMore: false, history: 'h1' });
  await olderPromise;
  assert.deepEqual(m.rows, [], 'incompatible older page must reset pagination instead of mixing h1 into h2');

  // Preview `u1#0` on h2 MUST show LIVE H2 text, never stale H1 cached text!
  await m.runCheck();
  assert.equal(m.ready, true);
  assert.equal(m.cut?.words, 'LIVE H2 text', 'resolveCut must prefer live h2 transcript over stale h1 picker cache');
});

test('Regression #2b (P1, Astra r2) & P2 (Helium r2): chronological merge preserves whole-turn identity and resetPagination fences late page errors', async () => {
  const u1 = { id: 'u1#0', seq: 10, role: 'user', kind: 'text', text: 'Earlier turn U1' };
  const u2Cached = { id: 'u2#0', seq: 20, role: 'user', kind: 'text', text: 'Second turn U2 cached' };
  const u2Live = { id: 'u2#0', seq: 20, role: 'user', kind: 'text', text: 'Second turn U2 live' };
  const a2 = { id: 'a2#0', seq: 21, role: 'assistant', kind: 'text', text: 'Reply A2 to U2' };

  // Case A: cached picker has [U2@20, A2@21], live transcript has [U1@10, U2@20, A2@21].
  const worldA = { history: 'h1', items: [u1, u2Live, a2] };
  const hubA = {
    chat: () => ({ history: worldA.history, running: false, queuedCount: 0, items: worldA.items }),
    evaluate: (_id, item) => refEvaluateItem({ isSubagent: false, running: false, canFork: true }, item),
    page: async () => ({ items: [u2Cached, a2], hasMore: true, history: 'h1' }),
    pageError: () => 'session_revision_timeout',
    item: async (id) => [u1, u2Live, a2].find((x) => x.id === id),
    preview: async (id) => ({ preview: { targetItemId: id, turns: 1, boundary: 'b-a2' } }),
    rewind: async () => ({ done: true, prompt: '' }),
    compose: () => {},
  };
  const mA = new RewindPointModel('a2#0', hubA);
  await mA.refresh();
  await mA.runCheck();
  assert.equal(mA.ready, true);
  assert.equal(mA.cut?.reply, true);
  assert.equal(mA.cut?.turn?.id, 'u2#0', 'chronological merge must identify U2 (not older U1) as containing whole turn for A2');
  assert.equal(mA.cut?.turn?.preview, 'Second turn U2 live', 'live item content must override same-ID cached item');

  // Case B: cached picker has [U2@20, A2@21], live transcript only has older [U1@10].
  const worldB = { history: 'h1', items: [u1] };
  let resolveStaleRead;
  let readNum = 0;
  const hubB = {
    chat: () => ({ history: worldB.history, running: false, queuedCount: 0, items: worldB.items }),
    evaluate: (_id, item) => refEvaluateItem({ isSubagent: false, running: false, canFork: true }, item),
    page: () => {
      readNum++;
      if (readNum === 1) return Promise.resolve({ items: [u2Cached, a2], hasMore: true, history: 'h1' });
      return new Promise((resolve) => { resolveStaleRead = resolve; });
    },
    pageError: () => 'session_revision_timeout',
    item: async (id) => [u1, u2Cached, a2].find((x) => x.id === id),
    preview: async (id) => ({ preview: { targetItemId: id, turns: 1, boundary: 'b-a2' } }),
    rewind: async () => ({ done: true, prompt: '' }),
    compose: () => {},
  };
  const mB = new RewindPointModel('a2#0', hubB);
  await mB.refresh();
  await mB.runCheck();
  assert.equal(mB.ready, true);
  assert.equal(mB.cut?.reply, true);
  assert.equal(mB.cut?.turn?.id, 'u2#0', 'chronological merge with live=[U1@10] and cache=[U2@20,A2@21] must still pick U2 for A2');

  // Case C (Helium P2): in-flight read() failing with undefined after history-change resetPagination() must NOT write stale listError.
  const inflightOlder = mB.loadOlder();
  await Promise.resolve();
  worldB.history = 'h2';
  mB.noteChatChanged(); // triggers resetPagination() -> increments this.reads
  assert.equal(mB.listError, '');
  resolveStaleRead(undefined);
  await inflightOlder;
  assert.equal(mB.listError, '', 'resetPagination() must fence late in-flight read() errors from writing stale listError');
  assert.deepEqual(mB.rows, []);
});

test('Regression #3 (P1) & #8 (P2): SessionRevision & createConversationRewindPointHub enforce ownership, leave/return epoch, draft lease, and stale-owner isolation', async () => {
  let generation = 1;
  let connected = true;
  let scope = 'hub:1';
  let draft = 'user typed';
  let draftRevision = 'rev-1';
  const persisted = [];
  const dialogs = [];
  const reloaded = [];
  let resolveRewindCall;

  const rowA = ResourceRow.from(
    {
      id: 'conv-a',
      session_id: 'conv-a',
      machine_id: 'm1',
      state: 'idle',
      capabilities: { read: true, send: true, rewind: true, rewind_any_point: true },
    },
    'conversation',
  );
  const rowB = ResourceRow.from(
    {
      id: 'conv-b',
      session_id: 'conv-b',
      machine_id: 'm1',
      state: 'idle',
      capabilities: { read: true, send: true, rewind: true, rewind_any_point: true },
    },
    'conversation',
  );

  const itemsA = [{ id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Original prompt' }];
  const repo = {
    async requestDirect() {
      return { target_item_id: 'u1#0', turns: 1, boundary: 'b1' };
    },
    call(_path, method) {
      if (method === 'POST') {
        return new Promise((resolve) => {
          resolveRewindCall = resolve;
        });
      }
      return Promise.resolve({ items: itemsA, has_more: false, history: 'h1' });
    },
  };

  const client = {
    selected: rowA,
    get connected() { return connected; },
    get draft() { return draft; },
    get draftRevision() { return draftRevision; },
    viewerRole: 'full',
    scope: () => scope,
    connectionGeneration: () => generation,
    owns: (g, s) => g === generation && s === scope,
    target: (r = client.selected) => `${scope}:${r.key()}`,
    repo: () => repo,
    operationBlocked: () => false,
    updateDraft(next) {
      draft = next;
      draftRevision = 'rev-updated-' + persisted.length;
    },
    async persistDraft() {
      persisted.push(draft);
    },
  };

  const rev = new SessionRevision();
  rev.open(client, rowA, itemsA, true, 'h1', []);

  // Case 3A: Generation changes during execute -> MUST NOT settle as state='done' or return old prompt.
  const inflight = rev.rewindToPoint('u1#0', { expectedHistory: 'h1', expectedBoundary: 'b1' });
  await Promise.resolve();
  generation = 2; // Reconnect bumps connectionGeneration while PUT is in flight!
  resolveRewindCall({ prompt: 'Original prompt', input_cleared: true, restore: 'conversation' });
  const staleOutcome = await inflight;
  assert.notEqual(staleOutcome.state, 'done', 'generation change during execute must never return done');
  assert.equal(staleOutcome.error, 'request_updated');
  assert.equal(staleOutcome.prompt, '', 'stale owner outcome must not leak old prompt');
  assert.equal(staleOutcome.canFillDraft, false);

  // Case 8 (P2): Stale owner calling previewRewindPoint / loadTurnPickerPage must NOT overwrite shared rewindPointError.
  rev.open(client, rowA, itemsA, true, 'h1', []);
  rev.rewindPointError = 'existing_active_error';
  generation = 3; // Make rev stale relative to its bound generation=2
  assert.equal(await rev.previewRewindPoint('u1#0'), undefined);
  assert.equal(await rev.loadTurnPickerPage(), undefined);
  assert.equal(rev.rewindPointError, 'existing_active_error', 'stale owner must not mutate shared rewindPointError');

  // Case 3B: Leaving conversation A -> visiting B -> returning to A within SAME connectionGeneration MUST invalidate hub!
  rev.open(client, rowA, itemsA, true, 'h1', []);
  let visRev = 1;
  const hubA = createConversationRewindPointHub({
    uiContext: { showAlertDialog: (cfg) => dialogs.push(cfg) },
    model: client,
    revisions: rev,
    snapshot: () => ({ history: 'h1', running: false, queuedCount: 0, items: itemsA }),
    visibilityRevision: () => visRev,
    onCacheError: () => {},
    onReloadOriginal: (still) => { if (still()) reloaded.push('reloaded'); },
  });
  // Leave A -> B -> return to A (same generation=3!)
  client.selected = rowB;
  rev.open(client, rowB, [], true, 'h2', []);
  client.selected = rowA;
  rev.open(client, rowA, itemsA, true, 'h1', []);
  const afterReturn = await hubA.preview('u1#0');
  assert.equal(afterReturn.preview, undefined, 'leaving and returning to same target within one generation must invalidate hub');
  assert.equal(afterReturn.errorKey, 'request_updated');

  // Case 3C: Draft deliberately cleared by user during execution -> draftUnchanged=false -> MUST NOT repopulate!
  draft = 'draft before rewind';
  draftRevision = 'rev-before';
  visRev = 2;
  const hubClear = createConversationRewindPointHub({
    uiContext: { showAlertDialog: (cfg) => dialogs.push(cfg) },
    model: client,
    revisions: rev,
    snapshot: () => ({ history: 'h1', running: false, queuedCount: 0, items: itemsA }),
    visibilityRevision: () => visRev,
    onCacheError: () => {},
    onReloadOriginal: () => {},
  });
  const mClear = new RewindPointModel('u1#0', hubClear);
  await mClear.runCheck();
  const clearP = mClear.confirm();
  await Promise.resolve();
  // User deliberately clears draft while rewind is executing!
  draft = '';
  draftRevision = 'rev-user-cleared';
  resolveRewindCall({ prompt: 'Original prompt', input_cleared: true, restore: 'conversation' });
  assert.equal(await clearP, true);
  assert.equal(draft, '', 'must NOT repopulate a draft the user deliberately cleared during execution');
  assert.equal(dialogs.length, 0);

  // Case 3D: inputCleared === false -> MUST NOT overwrite draft!
  draft = '';
  draftRevision = 'rev-empty';
  const hubNoClear = createConversationRewindPointHub({
    uiContext: { showAlertDialog: (cfg) => dialogs.push(cfg) },
    model: client,
    revisions: rev,
    snapshot: () => ({ history: 'h1', running: false, queuedCount: 0, items: itemsA }),
    visibilityRevision: () => visRev,
    onCacheError: () => {},
    onReloadOriginal: () => {},
  });
  const mNoClear = new RewindPointModel('u1#0', hubNoClear);
  await mNoClear.runCheck();
  const noClearP = mNoClear.confirm();
  await Promise.resolve();
  resolveRewindCall({ prompt: 'Original prompt', input_cleared: false, restore: 'conversation' });
  assert.equal(await noClearP, true);
  assert.equal(draft, '', 'inputCleared=false must not fill composer draft');

  // Case 3E: Non-empty unchanged draft + inputCleared=true -> prompts dialog; if user edits draft before confirm, dialog refuses!
  draft = 'keep my draft';
  draftRevision = 'rev-keep';
  const hubDialog = createConversationRewindPointHub({
    uiContext: { showAlertDialog: (cfg) => dialogs.push(cfg) },
    model: client,
    revisions: rev,
    snapshot: () => ({ history: 'h1', running: false, queuedCount: 0, items: itemsA }),
    visibilityRevision: () => visRev,
    onCacheError: () => {},
    onReloadOriginal: () => {},
  });
  const mDialog = new RewindPointModel('u1#0', hubDialog);
  await mDialog.runCheck();
  const dlgP = mDialog.confirm();
  await Promise.resolve();
  resolveRewindCall({ prompt: 'Original prompt', input_cleared: true, restore: 'conversation' });
  assert.equal(await dlgP, true);
  assert.equal(dialogs.length, 1, 'non-empty unchanged draft must ask before replacing');
  // User edits draft while dialog is visible, then clicks confirm: lease check MUST block overwrite!
  draft = 'newer edit while dialog open';
  draftRevision = 'rev-newer';
  dialogs[0].secondaryButton.action();
  await Promise.resolve();
  assert.equal(draft, 'newer edit while dialog open', 'stale dialog confirm must not overwrite edited draft');
});

test('Regression #4 (P1): rewind_mismatch invalidates ready=true and SessionRevision preserves pending latch across rejections', async () => {
  // Part A: RewindPointModel invalidates preview on rewind_mismatch.
  let rewindCalls = 0;
  let previewCalls = 0;
  const items = baseTranscript();
  const hub = {
    chat: () => ({ history: 'h1', running: false, queuedCount: 0, items }),
    evaluate: (_id, item) => refEvaluateItem({ isSubagent: false, running: false, canFork: true }, item),
    page: async () => ({ items, hasMore: false, history: 'h1' }),
    pageError: () => '',
    item: async (id) => items.find((x) => x.id === id),
    preview: async (id) => {
      previewCalls++;
      return { preview: { targetItemId: id, turns: 1, boundary: 'b' + previewCalls } };
    },
    rewind: async () => {
      rewindCalls++;
      if (rewindCalls === 1) return { done: false, errorKey: 'session_revision_mismatch', failureKey: 'changed' };
      return { done: true, prompt: '' };
    },
    compose: () => {},
  };

  const m = new RewindPointModel('u4#0', hub);
  await m.runCheck();
  assert.equal(m.ready, true);
  assert.equal(await m.confirm(), false);
  assert.equal(m.isMismatchError, true);
  assert.equal(m.ready, false, 'rewind_mismatch MUST invalidate ready so stale preview cannot be reused');
  assert.equal(m.canRetryStop, false);
  assert.equal(await m.confirm(), false, 'second confirm after mismatch MUST refuse without fresh preview');
  assert.equal(rewindCalls, 1);

  m.checkAgain();
  await m.runCheck();
  assert.equal(m.ready, true);
  assert.equal(await m.confirm(), true);
  assert.equal(rewindCalls, 2);

  // Part B: SessionRevision preserves pending latch across repeated rejected attempts.
  let callCount = 0;
  const row = ResourceRow.from(
    { id: 'c1', session_id: 'c1', machine_id: 'm1', state: 'idle', capabilities: { read: true, send: true, rewind: true, rewind_any_point: true } },
    'conversation',
  );
  const mockRepo = {
    call: async () => {
      callCount++;
      throw new HttpFailure(202, 'pending', true, true);
    },
  };
  const client = {
    selected: row,
    connected: true,
    draft: '',
    draftRevision: 'd1',
    viewerRole: 'full',
    scope: () => 'hub:1',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub:1',
    target: (r = row) => 'hub:1:' + r.key(),
    repo: () => mockRepo,
    operationBlocked: () => false,
  };
  const rev = new SessionRevision();
  rev.open(client, row, items, true, 'h1', []);

  const first = await rev.rewindToPoint('u4#0');
  assert.equal(first.state, 'pending');
  assert.equal(rev.rewindState, 'pending');
  assert.equal(callCount, 1);

  // Second attempt while pending MUST NOT overwrite rewindState='pending' with 'failed'!
  const second = await rev.rewindToPoint('u4#0');
  assert.equal(second.state, 'pending');
  assert.equal(second.error, 'pending_action');
  assert.equal(rev.rewindState, 'pending', 'rejected attempt while pending must preserve pending latch');
  assert.equal(callCount, 1);

  // Even an attempt with an invalid/before_compact target while pending must NOT weaken the pending latch!
  const thirdInvalid = await rev.rewindToPoint('u1#0');
  assert.equal(thirdInvalid.state, 'pending');
  assert.equal(rev.rewindState, 'pending', 'before_compact attempt while pending must preserve pending latch');

  // Fourth valid attempt is STILL blocked because pending latch stayed intact!
  const fourth = await rev.rewindToPoint('u4#0');
  assert.equal(fourth.state, 'pending');
  assert.equal(callCount, 1, 'pending latch must keep blocking subsequent rewind dispatches until reconciled');
});

test('Regression #6 (P1, Helium): currentMark() reads @Trace markVersion so ArkUI V2 tracks noteChatChanged()', () => {
  const items = baseTranscript();
  const hub = {
    chat: () => ({ history: 'h1', running: false, queuedCount: 0, items }),
    evaluate: (_id, item) => refEvaluateItem({ isSubagent: false, running: false, canFork: true }, item),
    page: async () => ({ items, hasMore: false, history: 'h1' }),
    pageError: () => '',
    item: async () => undefined,
    preview: async () => ({ preview: { targetItemId: 'u4#0', turns: 1, boundary: 'b1' } }),
    rewind: async () => ({ done: true, prompt: '' }),
    compose: () => {},
  };

  const m = new RewindPointModel('u4#0', hub);
  let markVersionVal = m.markVersion;
  let reads = 0;
  Object.defineProperty(m, 'markVersion', {
    get() {
      reads++;
      return markVersionVal;
    },
    set(v) {
      markVersionVal = v;
    },
    configurable: true,
  });

  m.currentMark();
  assert.ok(reads >= 1, 'currentMark() must read @Trace markVersion for ArkUI V2 reactivity');
  const beforeKey = reads;
  void m.checkKey;
  assert.ok(reads > beforeKey, 'checkKey getter must transitively read markVersion');
  const beforeChanged = reads;
  void m.changed;
  assert.ok(reads > beforeChanged, 'changed getter must transitively read markVersion');
  const beforeReady = reads;
  void m.ready;
  assert.ok(reads > beforeReady, 'ready getter must transitively read markVersion');
  const beforeRetry = reads;
  void m.canRetryStop;
  assert.ok(reads > beforeRetry, 'canRetryStop getter must transitively read markVersion');
  m.noteChatChanged();
  assert.equal(markVersionVal, 1);
});

test('RewindPointModel explicit overtake & subagent exclusion edge cases', async () => {
  const resolvers = [];
  const chatState = {
    history: 'h1',
    running: false,
    queuedCount: 0,
    items: baseTranscript(),
  };
  const hub = {
    chat: () => ({ ...chatState, items: chatState.items.slice() }),
    evaluate: (id, item) => refEvaluateItem({ isSubagent: false, running: chatState.running, canFork: true }, item ?? chatState.items.find((x) => x.id === id)),
    page: async () => ({ items: chatState.items.slice(), hasMore: false, history: chatState.history }),
    pageError: () => '',
    item: async (id) => chatState.items.find((x) => x.id === id),
    preview: (targetItemId) => new Promise((resolve) => resolvers.push({ targetItemId, resolve })),
    rewind: async () => ({ done: true, prompt: 'Draft restored' }),
    compose: () => {},
  };

  const m = new RewindPointModel('u4#0', hub);
  const firstCheck = m.runCheck();
  m.choose('u3#0');
  const secondCheck = m.runCheck();
  assert.equal(resolvers.length, 2);

  resolvers[1].resolve({ preview: { targetItemId: 'u3#0', turns: 2, boundary: 'b-u3' } });
  await secondCheck;
  assert.equal(m.ready, true);
  assert.equal(m.preview?.targetItemId, 'u3#0');

  resolvers[0].resolve({ preview: { targetItemId: 'u4#0', turns: 1, boundary: 'b-u4-stale' } });
  await firstCheck;
  assert.equal(m.preview?.targetItemId, 'u3#0', 'stale older preview must not overwrite newer preview');

  // Subagent exclusion across both @-id and explicit isSubagent flag.
  for (const rewindAnyPoint of [true, false]) {
    for (const variant of [
      { sessionId: 'main@worker', isSubagent: false },
      { sessionId: 'plain-id', isSubagent: true },
    ]) {
      const elig = evaluateRewindPoint(
        'full',
        {
          sessionId: variant.sessionId,
          assistant: true,
          agent: 'claude',
          sourceKind: variant.isSubagent ? 'subagent_transcript' : null,
          isSubagent: variant.isSubagent,
          guest: false,
          archived: false,
          readOnly: false,
          state: 'idle',
          starting: false,
          pendingInteractions: 0,
          hasQueuedMessages: false,
          hasPendingInput: false,
          switching: false,
          localSending: false,
          capabilities: { read: true, send: true, rewind: true, rewindAnyPoint },
        },
        {
          id: 'u4#0',
          role: 'user',
          kind: 'text',
          text: 'Newest user prompt',
          hasImages: false,
          imageOnly: false,
          queued: false,
          wake: false,
          from: '',
          injected: false,
          sourceKind: '',
          beforeCompact: false,
          retiredSegment: false,
          withdrawn: false,
        },
        true,
      );
      assert.equal(elig.canRewind, false);
      assert.equal(elig.blockReason, 'unsupported');
      assert.equal(elig.alternative, null);
      assert.equal(elig.restoresText, false);
    }
  }
});
