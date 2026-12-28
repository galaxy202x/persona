import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'persona-rewind-point:transport') return { url: specifier, shortCircuit: true };
    if (context.parentURL?.endsWith('/SessionRevision.ets')) {
      if (specifier === './ClientModel') return { url: 'persona-rewind-point:client', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'persona-rewind-point:repository', shortCircuit: true };
      if (specifier === '../platform/HubTransport') return { url: 'persona-rewind-point:transport', shortCircuit: true };
      if (specifier === '@kit.ArkTS') return { url: 'persona-rewind-point:arkts', shortCircuit: true };
      if (specifier === '../core/SessionRevision')
        return { url: new URL('../core/SessionRevision.ts', context.parentURL).href, shortCircuit: true };
      if (specifier === '../core/RewindEdit')
        return { url: new URL('../core/RewindEdit.ts', context.parentURL).href, shortCircuit: true };
      if (specifier === '../core/RewindPoints')
        return { url: new URL('../core/RewindPoints.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.'))
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'persona-rewind-point:client') return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    if (url === 'persona-rewind-point:repository') return {
      format: 'module', source: 'export class HubRepository {}\nexport const segment = encodeURIComponent;', shortCircuit: true
    };
    if (url === 'persona-rewind-point:transport') return {
      format: 'module', source: `export class HttpFailure extends Error {
        constructor(status, code, resultUnknown = false, resultPending = false, fields = {}) {
          super(code);
          this.status = status;
          this.code = code;
          this.resultUnknown = resultUnknown;
          this.resultPending = resultPending;
          this.fields = fields;
        }
      }`, shortCircuit: true
    };
    if (url === 'persona-rewind-point:arkts') return {
      format: 'module', source: `let seq = 0; export const util = {
        generateRandomUUID() { seq++; return 'rp-uuid-' + seq; },
        Base64Helper: class { decodeSync(raw) { return Buffer.from(raw, 'base64'); } },
        TextDecoder: { create: () => ({ decodeToString: data => data.toString('utf8') }) }
      };`, shortCircuit: true
    };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    if (url.endsWith('.ts')) {
      return { format: 'module', source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8')), shortCircuit: true };
    }
    return next(url, context);
  }
});

const {
  evaluateRewindPoint,
  classifyRewindPointFailure,
  rewindPointFailureToStringKey,
  buildRewindPreviewBody,
  buildRewindAnyPointBody,
  decodeRewindPreview,
} = await import('../entry/src/main/ets/core/RewindPoints.ts');
const { SessionRevision } = await import('../entry/src/main/ets/models/SessionRevision.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HttpFailure } = await import('persona-rewind-point:transport');

const fixture = JSON.parse(
  readFileSync(new URL('../../spec/fixtures/rewind-edit/rewind_points.json', import.meta.url), 'utf8'),
);

function mapSessionInput(raw) {
  const caps = raw.capabilities;
  return {
    sessionId: raw.session_id,
    assistant: raw.assistant === true,
    assistantKind: raw.assistant_kind,
    agent: raw.agent ?? '',
    sourceKind: raw.source_kind ?? null,
    isSubagent: raw.is_subagent === true,
    guest: raw.guest === true,
    archived: raw.archived === true,
    readOnly: raw.read_only === true,
    state: raw.state ?? 'idle',
    starting: raw.starting === true,
    pendingInteractions: raw.pending_interactions ?? 0,
    hasQueuedMessages: raw.has_queued_messages === true,
    hasPendingInput: raw.has_pending_input === true,
    switching: raw.switching === true,
    localSending: raw.local_sending === true,
    capabilities: caps ? {
      read: caps.read,
      send: caps.send,
      rewind: caps.rewind,
      rewindCode: caps.rewind_code,
      editInPlace: caps.edit_in_place,
      rewindAnyPoint: caps.rewind_any_point,
    } : null,
  };
}

function mapItemInput(raw) {
  return {
    id: raw.id,
    role: raw.role ?? '',
    kind: raw.kind ?? '',
    text: raw.text ?? '',
    hasImages: raw.has_images === true,
    imageOnly: raw.image_only === true,
    queued: raw.queued === true,
    wake: raw.wake === true,
    from: raw.from ?? '',
    injected: raw.injected === true,
    sourceKind: raw.source_kind ?? '',
    beforeCompact: raw.before_compact === true,
    retiredSegment: raw.retired_segment === true,
    withdrawn: raw.withdrawn === true,
  };
}

function baseSession(overrides = {}) {
  return {
    sessionId: 'conv-1',
    assistant: true,
    agent: 'claude',
    sourceKind: null,
    isSubagent: false,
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
    capabilities: {
      read: true,
      send: true,
      rewind: true,
      rewindCode: false,
      editInPlace: true,
      rewindAnyPoint: true,
    },
    ...overrides,
  };
}

function baseItem(overrides = {}) {
  return {
    id: 'u1#0',
    role: 'user',
    kind: 'text',
    text: 'hello',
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
    ...overrides,
  };
}

function createHarness(options = {}) {
  const calls = [];
  const directCalls = [];
  const rowData = {
    id: 'conv-1',
    session_id: 'conv-1',
    machine_id: 'm1',
    manager: 'personal',
    title: 'Persona',
    state: 'idle',
    status: 'idle',
    agent: 'claude',
    assistant: true,
    can_fork: true,
    capabilities: {
      read: true,
      send: true,
      rewind: true,
      rewind_code: false,
      edit_in_place: true,
      rewind_any_point: true,
    },
    ...(options.session || {}),
  };
  const sessionRow = ResourceRow.from(rowData, options.rowKind || 'session');
  const repository = {
    async call(path, method = 'GET', body = {}, op = '', admit, _ack, _acknowledged, _empty, _bytes, _headers, customTimeout) {
      const entry = { path, method, body: structuredClone(body), op, customTimeout };
      calls.push(entry);
      if (admit && !admit()) throw new HttpFailure(0, 'request_updated');
      if (options.handleCall) {
        const result = await options.handleCall(entry);
        if (result !== undefined) return structuredClone(result);
      }
      if (path.endsWith('/rewind')) {
        return {
          prompt: 'hello',
          restore: body.restore,
          input_cleared: true,
          code_restored: false,
          branch_id: 'br-1',
          branch_group_id: 'bg-1',
          history: 'h-after',
        };
      }
      if (path.includes('/items?')) {
        return {
          items: [
            { id: 'u2#0', seq: 20, role: 'user', kind: 'text', text: 'Second' },
            { id: 'a2#0', seq: 21, role: 'assistant', kind: 'text', text: 'Reply' },
          ],
          has_more: true,
          history: 'h1',
        };
      }
      return {};
    },
    async requestDirect(path, method = 'POST', body = {}, timeout) {
      const entry = { path, method, body: structuredClone(body), timeout };
      directCalls.push(entry);
      if (options.handleDirect) {
        const result = await options.handleDirect(entry);
        if (result !== undefined) return structuredClone(result);
      }
      return {
        target_item_id: body.target_item_id,
        turns: 2,
        moved: false,
        mid_turn: false,
        supervision: 1,
        relayed: 0,
        working: false,
        waiting: 1,
        told_again: true,
        boundary: 'a2',
      };
    },
  };

  let connected = true;
  let generation = 1;
  const model = {
    selected: sessionRow,
    connected: true,
    draft: options.draft ?? '',
    draftRevision: options.draftRevision ?? 'd1',
    viewerRole: options.viewerRole ?? 'full',
    decision: options.decision,
    scope: () => 'hub:personal',
    target: (targetRow = model.selected) => JSON.stringify(['hub:personal', targetRow.kind, targetRow.machine, targetRow.id]),
    connectionGeneration: () => generation,
    owns: (g, s) => g === generation && s === 'hub:personal',
    repo: () => repository,
    operationBlocked: (p) => options.operationBlocked?.(p) === true,
    hasLocalSendInFlight: () => options.localSending === true,
    revisionSessionRow: () => sessionRow,
    revisionConversationRow: () => undefined,
  };
  Object.defineProperty(model, 'connected', {
    get: () => connected,
    set: (v) => { connected = v; },
  });

  const revision = new SessionRevision();
  const items = options.items ?? [
    { id: 'u1#0', seq: 10, role: 'user', kind: 'text', text: 'First question' },
    { id: 'a1#0', seq: 11, role: 'assistant', kind: 'text', text: 'First answer' },
    { id: 's1#0', seq: 12, role: 'user', kind: 'text', text: 'Supervision', injected: true, source: { kind: 'supervision' } },
  ];
  revision.open(model, sessionRow, items, true, options.history ?? 'h1', []);
  return {
    revision,
    model,
    calls,
    directCalls,
    disconnect: () => { connected = false; },
    bumpGeneration: () => { generation++; },
  };
}

test('replays all 26 shared rewind_points.json fixture cases', () => {
  assert.equal(fixture.version, 1);
  assert.equal(fixture.cases.length, 26);
  for (const c of fixture.cases) {
    const actual = evaluateRewindPoint(
      c.input.viewer_role,
      mapSessionInput(c.input.session),
      mapItemInput(c.input.item),
      c.input.session.can_fork === true,
    );
    assert.deepEqual(actual, {
      canRewind: c.expected.can_rewind,
      needsStop: c.expected.needs_stop,
      blockReason: c.expected.block_reason,
      alternative: c.expected.alternative,
      restoresText: c.expected.restores_text,
    }, `fixture case '${c.name}': ${c.description}`);
  }
});

test('evaluateRewindPoint covers extra edge branches and priority order', () => {
  // starting sets needsStop when rewindAnyPoint is true
  assert.deepEqual(
    evaluateRewindPoint('full', baseSession({ starting: true }), baseItem(), true),
    { canRewind: true, needsStop: true, blockReason: null, alternative: null, restoresText: true },
  );
  // pendingInteractions > 0 sets needsStop even when state is idle
  assert.deepEqual(
    evaluateRewindPoint('full', baseSession({ pendingInteractions: 2 }), baseItem(), true),
    { canRewind: true, needsStop: true, blockReason: null, alternative: null, restoresText: true },
  );
  // subagent flag and '@' in sessionId both block as unsupported
  assert.equal(
    evaluateRewindPoint('full', baseSession({ isSubagent: true }), baseItem(), true).blockReason,
    'unsupported',
  );
  assert.equal(
    evaluateRewindPoint('full', baseSession({ sessionId: 'conv-1@child' }), baseItem(), true).blockReason,
    'unsupported',
  );
  // readOnly session, answer_only viewer, and send=false all block as read_only
  assert.equal(
    evaluateRewindPoint('full', baseSession({ readOnly: true }), baseItem(), true).blockReason,
    'read_only',
  );
  assert.equal(
    evaluateRewindPoint('answer_only', baseSession(), baseItem(), true).blockReason,
    'read_only',
  );
  assert.equal(
    evaluateRewindPoint('full', baseSession({ capabilities: { read: true, send: false, rewind: true, rewindAnyPoint: true } }), baseItem(), true).blockReason,
    'read_only',
  );
  // retired_segment wins over before_compact and switching; before_compact wins over switching
  assert.deepEqual(
    evaluateRewindPoint('full', baseSession({ switching: true }), baseItem({ retiredSegment: true, beforeCompact: true }), true),
    { canRewind: false, needsStop: false, blockReason: 'retired_segment', alternative: null, restoresText: false },
  );
  assert.deepEqual(
    evaluateRewindPoint('full', baseSession({ switching: true }), baseItem({ beforeCompact: true }), true),
    { canRewind: false, needsStop: false, blockReason: 'before_compact', alternative: 'branch', restoresText: false },
  );
  // whitespace-only owner message does not restore composer text
  assert.equal(
    evaluateRewindPoint('full', baseSession(), baseItem({ text: '   \n\t  ' }), true).restoresText,
    false,
  );
  // image-only owner message without rewindAnyPoint still allows rewind (with editInPlace) but restoresText is false
  assert.deepEqual(
    evaluateRewindPoint(
      'full',
      baseSession({ capabilities: { read: true, send: true, rewind: true, rewindCode: false, editInPlace: true } }),
      baseItem({ kind: 'image', text: '', imageOnly: true, hasImages: true }),
      true,
    ),
    { canRewind: true, needsStop: false, blockReason: null, alternative: null, restoresText: false },
  );
  // null capabilities without rewindAnyPoint rejects non-user as not_yours and user as unsupported
  assert.equal(
    evaluateRewindPoint('full', baseSession({ capabilities: null }), baseItem({ role: 'assistant' }), true).blockReason,
    'not_yours',
  );
  assert.equal(
    evaluateRewindPoint('full', baseSession({ capabilities: null }), baseItem(), true).blockReason,
    'unsupported',
  );
  // archived beats read_only and guest
  assert.equal(
    evaluateRewindPoint('read_only', baseSession({ archived: true, guest: true }), baseItem(), true).blockReason,
    'archived',
  );
});

test('classifyRewindPointFailure and string key mapping match Rewind.pointFailure', () => {
  assert.equal(classifyRewindPointFailure(409, 'rewind_busy', { reason: 'not_stopped' }), 'not_stopped');
  assert.equal(classifyRewindPointFailure(409, 'rewind_busy', { reason: 'other' }), 'changed');
  assert.equal(classifyRewindPointFailure(409, 'rewind_busy'), 'changed');
  assert.equal(classifyRewindPointFailure(409, 'rewind_mismatch'), 'changed');
  assert.equal(classifyRewindPointFailure(409, 'rewind_before_compact'), 'before_compact');
  assert.equal(classifyRewindPointFailure(409, 'before_compact'), 'before_compact');
  assert.equal(classifyRewindPointFailure(409, 'rewind_retired_segment'), 'retired_segment');
  assert.equal(classifyRewindPointFailure(409, 'retired_segment'), 'retired_segment');
  assert.equal(classifyRewindPointFailure(409, 'dialog_open'), 'dialog_open');
  assert.equal(classifyRewindPointFailure(409, 'input_draft'), 'input_draft');
  assert.equal(classifyRewindPointFailure(409, 'rewind_unsupported'), 'unsupported');
  assert.equal(classifyRewindPointFailure(409, 'node_outdated'), 'unsupported');
  assert.equal(classifyRewindPointFailure(409, 'rewind_nothing'), 'nothing');
  assert.equal(classifyRewindPointFailure(404, 'not_found'), 'hub_outdated');
  assert.equal(classifyRewindPointFailure(405, 'method_not_allowed'), 'hub_outdated');
  assert.equal(classifyRewindPointFailure(404, 'gone'), 'failed');
  assert.equal(classifyRewindPointFailure(403, 'forbidden'), 'full_access');
  assert.equal(classifyRewindPointFailure(0, 'request_timeout'), 'timeout');
  assert.equal(classifyRewindPointFailure(500, 'rewind_failed'), 'failed');

  assert.equal(rewindPointFailureToStringKey('not_stopped'), 'rewind_point_not_stopped');
  assert.equal(rewindPointFailureToStringKey('changed'), 'session_revision_mismatch');
  assert.equal(rewindPointFailureToStringKey('before_compact'), 'session_revision_before_compact');
  assert.equal(rewindPointFailureToStringKey('retired_segment'), 'session_revision_retired_segment');
  assert.equal(rewindPointFailureToStringKey('hub_outdated'), 'session_revision_hub_outdated');
  assert.equal(rewindPointFailureToStringKey('full_access'), 'session_revision_full_access');
  assert.equal(rewindPointFailureToStringKey('timeout'), 'session_revision_timeout');
  assert.equal(rewindPointFailureToStringKey('failed'), 'session_revision_failed');
});

test('buildRewindPreviewBody and buildRewindAnyPointBody produce exact wire payloads', () => {
  assert.deepEqual(buildRewindPreviewBody('u2#0'), {
    target_item_id: 'u2#0',
    restore: 'preview',
  });
  assert.deepEqual(Object.keys(buildRewindPreviewBody('u2#0')), ['target_item_id', 'restore']);

  assert.deepEqual(buildRewindAnyPointBody('u2#0'), {
    target_item_id: 'u2#0',
    restore: 'conversation',
    reason: 'rewind',
  });
  assert.deepEqual(
    buildRewindAnyPointBody('u2#0', { stop: false, expectedHistory: '', expectedBoundary: '' }),
    { target_item_id: 'u2#0', restore: 'conversation', reason: 'rewind' },
  );
  assert.deepEqual(
    buildRewindAnyPointBody('u2#0', {
      stop: true,
      expectedHistory: 'hist-1',
      expectedBoundary: 'line-9',
    }),
    {
      target_item_id: 'u2#0',
      restore: 'conversation',
      reason: 'rewind',
      stop: true,
      expected_history: 'hist-1',
      expected_boundary: 'line-9',
    },
  );
});

test('decodeRewindPreview decodes full, zero, minimal, and invalid responses', () => {
  assert.deepEqual(decodeRewindPreview({
    target_item_id: 's1#0',
    moved: true,
    mid_turn: true,
    turns: 3,
    first_message: true,
    supervision: 1,
    relayed: 2,
    working: true,
    waiting: 4,
    told_again: true,
    boundary: 'a9',
  }), {
    targetItemId: 's1#0',
    moved: true,
    midTurn: true,
    turns: 3,
    firstMessage: true,
    supervision: 1,
    relayed: 2,
    working: true,
    waiting: 4,
    toldAgain: true,
    boundary: 'a9',
  });

  // Zero numeric counts and false booleans are preserved.
  assert.deepEqual(decodeRewindPreview({
    target_item_id: 'u1#0',
    moved: false,
    turns: 0,
    supervision: 0,
    relayed: 0,
    waiting: 0,
    told_again: false,
    boundary: '',
  }), {
    targetItemId: 'u1#0',
    moved: false,
    midTurn: undefined,
    turns: 0,
    firstMessage: undefined,
    supervision: 0,
    relayed: 0,
    working: undefined,
    waiting: 0,
    toldAgain: false,
    boundary: undefined,
  });

  assert.equal(decodeRewindPreview(null), undefined);
  assert.equal(decodeRewindPreview([]), undefined);
  assert.equal(decodeRewindPreview({ turns: 1 }), undefined);
  assert.equal(decodeRewindPreview({ target_item_id: '', turns: 1 }), undefined);
  assert.equal(decodeRewindPreview({ target_item_id: 'u1#0' }), undefined);
  assert.equal(decodeRewindPreview({ target_item_id: 'u1#0', turns: -1 }), undefined);
  assert.equal(decodeRewindPreview({ target_item_id: 'u1#0', turns: Number.NaN }), undefined);
});

test('SessionRevision rewindPointEligibility and capability extraction honor rewind_any_point', () => {
  const { revision } = createHarness({
    session: { state: 'working', status: 'working', can_fork: true },
    items: [
      { id: 'u0#0', seq: 1, role: 'user', kind: 'text', text: 'Old', before_compact: true },
      { id: 's1#0', seq: 2, role: 'user', kind: 'text', text: 'Sup', injected: true, source: { kind: 'supervision' } },
      { id: 'u1#0', seq: 3, role: 'user', kind: 'text', text: 'Mine' },
    ],
  });
  assert.deepEqual(revision.rewindPointEligibility('u0#0'), {
    canRewind: false,
    needsStop: false,
    blockReason: 'before_compact',
    alternative: 'branch',
    restoresText: false,
  });
  assert.deepEqual(revision.rewindPointEligibility('s1#0'), {
    canRewind: true,
    needsStop: true,
    blockReason: null,
    alternative: null,
    restoresText: false,
  });
  assert.deepEqual(revision.rewindPointEligibility('u1#0'), {
    canRewind: true,
    needsStop: true,
    blockReason: null,
    alternative: null,
    restoresText: true,
  });
  // External picker item not present in current transcript snapshot
  assert.deepEqual(
    revision.rewindPointEligibility('p1#0', { id: 'p1#0', seq: 0, role: 'assistant', kind: 'text', text: 'Reply' }),
    { canRewind: true, needsStop: true, blockReason: null, alternative: null, restoresText: false },
  );
  // Missing item without pickerItem returns not_yours
  assert.equal(revision.rewindPointEligibility('missing#0').blockReason, 'not_yours');

  // Without rewind_any_point, supervision is rejected as not_yours
  const legacy = createHarness({
    session: { capabilities: { read: true, send: true, rewind: true, rewind_code: false, edit_in_place: true } },
  });
  assert.equal(legacy.revision.rewindPointEligibility('s1#0').blockReason, 'not_yours');
  assert.equal(legacy.revision.rewindPointEligibility('u1#0').restoresText, true);
});

test('SessionRevision.previewRewindPoint uses requestDirect with 30s timeout and classifies failures', async () => {
  const { revision, calls, directCalls } = createHarness();
  const preview = await revision.previewRewindPoint('s1#0');
  assert.equal(calls.length, 0);
  assert.equal(directCalls.length, 1);
  assert.equal(directCalls[0].method, 'POST');
  assert.equal(directCalls[0].path, '/api/v1/sessions/m1/conv-1/rewind');
  assert.deepEqual(directCalls[0].body, { target_item_id: 's1#0', restore: 'preview' });
  assert.equal(directCalls[0].timeout, 30000);
  assert.deepEqual(preview, {
    targetItemId: 's1#0',
    turns: 2,
    moved: false,
    midTurn: false,
    firstMessage: undefined,
    supervision: 1,
    relayed: 0,
    working: false,
    waiting: 1,
    toldAgain: true,
    boundary: 'a2',
  });

  // Malformed response
  const bad = createHarness({ handleDirect: () => ({ target_item_id: 's1#0' }) });
  assert.equal(await bad.revision.previewRewindPoint('s1#0'), undefined);
  assert.equal(bad.revision.rewindPointFailureKey, 'failed');
  assert.equal(bad.revision.rewindPointError, 'session_revision_failed');

  // Older hub 404 -> hub_outdated
  const old = createHarness({
    handleDirect: () => { throw new HttpFailure(404, 'not_found'); },
  });
  assert.equal(await old.revision.previewRewindPoint('s1#0'), undefined);
  assert.equal(old.revision.rewindPointFailureKey, 'hub_outdated');
  assert.equal(old.revision.rewindPointError, 'session_revision_hub_outdated');

  // Stale owner after await drops result
  let staleRef;
  const stale = createHarness({
    handleDirect: () => {
      staleRef.bumpGeneration();
      return { target_item_id: 's1#0', turns: 1 };
    },
  });
  staleRef = stale;
  assert.equal(await stale.revision.previewRewindPoint('s1#0'), undefined);
});

test('SessionRevision.rewindToPoint sends exact payload with 110s timeout and gates unsafe states', async () => {
  const { revision, calls } = createHarness({ draft: '' });
  const outcome = await revision.rewindToPoint(
    's1#0',
    { stop: true, expectedHistory: 'h1', expectedBoundary: 'a2' },
    'op-explicit',
  );
  assert.equal(calls.length, 1);
  assert.equal(calls[0].method, 'POST');
  assert.equal(calls[0].path, '/api/v1/sessions/m1/conv-1/rewind');
  assert.equal(calls[0].op, 'op-explicit');
  assert.equal(calls[0].customTimeout, 110000);
  assert.deepEqual(calls[0].body, {
    target_item_id: 's1#0',
    restore: 'conversation',
    reason: 'rewind',
    stop: true,
    expected_history: 'h1',
    expected_boundary: 'a2',
  });
  assert.equal(outcome.state, 'done');
  assert.equal(outcome.branchId, 'br-1');
  assert.equal(outcome.history, 'h-after');
  assert.equal(outcome.canFillDraft, true);

  // Refuses when rewind_any_point is absent
  const legacy = createHarness({
    session: { capabilities: { read: true, send: true, rewind: true, edit_in_place: true } },
  });
  const legacyOutcome = await legacy.revision.rewindToPoint('u1#0');
  assert.equal(legacyOutcome.state, 'failed');
  assert.equal(legacyOutcome.error, 'session_revision_unsupported');
  assert.equal(legacy.calls.length, 0);

  // Refuses before_compact item present in snapshot
  const compact = createHarness({
    items: [{ id: 'u0#0', seq: 1, role: 'user', kind: 'text', text: 'Old', before_compact: true }],
  });
  const compactOutcome = await compact.revision.rewindToPoint('u0#0');
  assert.equal(compactOutcome.state, 'failed');
  assert.equal(compactOutcome.failureKey, 'before_compact');
  assert.equal(compactOutcome.error, 'session_revision_before_compact');
  assert.equal(compact.calls.length, 0);

  // Allows rewinding older turn picker item not in current snapshot while checking session gates
  const picker = createHarness();
  const pickerOutcome = await picker.revision.rewindToPoint('older#0', { expectedBoundary: 'olderA' });
  assert.equal(pickerOutcome.state, 'done');
  assert.deepEqual(picker.calls[0].body, {
    target_item_id: 'older#0',
    restore: 'conversation',
    reason: 'rewind',
    expected_boundary: 'olderA',
  });

  // Classifies rewind_busy with reason=not_stopped vs rewind_mismatch
  const notStopped = createHarness({
    handleCall: () => { throw new HttpFailure(409, 'rewind_busy', false, false, { reason: 'not_stopped' }); },
  });
  const nsOutcome = await notStopped.revision.rewindToPoint('s1#0', { stop: true });
  assert.equal(nsOutcome.state, 'failed');
  assert.equal(nsOutcome.failureKey, 'not_stopped');
  assert.equal(nsOutcome.error, 'rewind_point_not_stopped');
  assert.equal(notStopped.revision.rewindPointFailureKey, 'not_stopped');

  const mismatch = createHarness({
    handleCall: () => { throw new HttpFailure(409, 'rewind_mismatch'); },
  });
  const mmOutcome = await mismatch.revision.rewindToPoint('s1#0');
  assert.equal(mmOutcome.state, 'failed');
  assert.equal(mmOutcome.failureKey, 'changed');
  assert.equal(mmOutcome.error, 'session_revision_mismatch');

  // Pending / unknown transport outcomes preserve state
  const pending = createHarness({
    handleCall: () => { throw new HttpFailure(202, 'pending', true, true); },
  });
  const pOutcome = await pending.revision.rewindToPoint('s1#0');
  assert.equal(pOutcome.state, 'pending');
  assert.equal(pOutcome.error, 'pending');

  const timeout = createHarness({
    handleCall: () => { throw new Error('request_timeout'); },
  });
  const tOutcome = await timeout.revision.rewindToPoint('s1#0');
  assert.equal(tOutcome.state, 'unknown');
  assert.equal(tOutcome.failureKey, 'timeout');
  assert.equal(tOutcome.error, 'session_revision_timeout');
});

test('SessionRevision.loadTurnPickerPage requests turns=20&lazy_images=1&fold_work=1 and optional before_seq', async () => {
  const { revision, calls } = createHarness();
  const first = await revision.loadTurnPickerPage();
  assert.equal(calls.length, 1);
  assert.equal(calls[0].method, 'GET');
  assert.equal(calls[0].path, '/api/v1/sessions/m1/conv-1/items?turns=20&lazy_images=1&fold_work=1');
  assert.equal(calls[0].customTimeout, 30000);
  assert.equal(first.hasMore, true);
  assert.equal(first.history, 'h1');
  assert.equal(first.items.length, 2);

  const older = await revision.loadTurnPickerPage(20.9);
  assert.equal(calls.length, 2);
  assert.equal(calls[1].path, '/api/v1/sessions/m1/conv-1/items?turns=20&lazy_images=1&fold_work=1&before_seq=20');
  assert.equal(older.items.length, 2);

  // Filters invalid array entries and handles failure cleanly
  const bad = createHarness({
    handleCall: () => ({ items: [null, 'skip', [], { id: 'ok#0', seq: 1, role: 'user', kind: 'text', text: 'Hi' }], has_more: false, history: 'h2' }),
  });
  const filtered = await bad.revision.loadTurnPickerPage(10);
  assert.equal(filtered.items.length, 1);
  assert.equal(filtered.items[0].id, 'ok#0');
  assert.equal(filtered.hasMore, false);

  const failing = createHarness({
    handleCall: () => { throw new HttpFailure(500, 'server_error'); },
  });
  assert.equal(await failing.revision.loadTurnPickerPage(), undefined);
  assert.equal(failing.revision.rewindPointError, 'server_error');

  // Stale owner returns undefined without saving error
  let staleRef;
  const stale = createHarness({
    handleCall: () => {
      staleRef.disconnect();
      return { items: [], has_more: false, history: 'h1' };
    },
  });
  staleRef = stale;
  assert.equal(await stale.revision.loadTurnPickerPage(), undefined);
});
