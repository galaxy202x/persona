import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync, existsSync } from 'node:fs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('.') && context.parentURL) {
      const base = new URL(specifier, context.parentURL);
      for (const ext of ['', '.ts', '.ets']) {
        const candidate = new URL(base.pathname + ext, base);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    if (url.endsWith('.ts')) {
      const source = readFileSync(new URL(url), 'utf8');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const workflow = await import('../entry/src/main/ets/core/RolePipelineWorkflow.ts');
const kernel = await import('../entry/src/main/ets/core/TasksKernel.ts');
const compat = await import('../entry/src/main/ets/models/TaskRouteCompat.ets');

function summary(over = {}) {
  return workflow.parseRolePipelineSummary({
    state: 'running',
    current: 0,
    total: 2,
    rework_rounds: 0,
    max_rework_rounds: 2,
    stages: [
      { id: 's1', kind: 'implement', role: 'dev', current: true },
      { id: 's2', kind: 'review', role: 'reviewer' }
    ],
    updated_at: '2026-12-23T08:00:00Z',
    ...over
  });
}

test('parses server pipeline attention, visibility, handler, reason, actions and diagnostics', () => {
  const parsed = workflow.parseRolePipelineSummary({
    state: 'needs_user',
    effective_state: 'blocked',
    revision: 7,
    current: 1,
    total: 3,
    rework_rounds: 1,
    max_rework_rounds: 3,
    stages: [
      { id: 's1', kind: 'investigate', role: 'scout', done: true },
      { id: 's2', kind: 'implement', role: 'dev', current: true },
      { id: 's3', kind: 'review', role: 'reviewer' }
    ],
    updated_at: '2026-12-23T08:00:00Z',
    visible_in_dock: true,
    attention_state: 'owner_action_required',
    owner_action_required: true,
    handler: { kind: 'stage_agent', role: 'dev', retry_count: 1, max_retries: 2 },
    human_reason: 'Stage 2 (@dev) is blocked and needs your decision.',
    suggested_actions: ['retry_stage', 'unblock', 'skip_review', 'future_action'],
    technical_detail: 'state=needs_user stage=2/3 effective=blocked; last_receipt=blocked: /usr/local/bin/check',
    last_swap: { from_role: 'coder', to_role: 'dev' },
    last_finding: 'raw finding /secret/path'
  });
  assert.equal(parsed.effective_state, 'blocked');
  assert.equal(parsed.revision, 7);
  assert.equal(parsed.visible_in_dock, true);
  assert.equal(parsed.attention_state, 'owner_action_required');
  assert.equal(parsed.owner_action_required, true);
  assert.equal(parsed.handler.kind, 'stage_agent');
  assert.equal(parsed.handler.role, 'dev');
  assert.equal(parsed.handler.retry_count, 1);
  assert.equal(parsed.handler.max_retries, 2);
  assert.equal(parsed.human_reason, 'Stage 2 (@dev) is blocked and needs your decision.');
  assert.deepEqual(parsed.suggested_actions, ['retry_stage', 'unblock', 'skip_review', 'future_action']);
  assert.equal(parsed.technical_detail.includes('/usr/local/bin/check'), true);
  assert.equal(parsed.last_swap.from_role, 'coder');
  assert.equal(parsed.last_swap.to_role, 'dev');

  // Older managers omit every new field: absent stays absent, never forged.
  const old = workflow.parseRolePipelineSummary({
    state: 'running', current: 0, total: 1,
    stages: [{ id: 's1', kind: 'implement', role: 'dev', current: true }],
    updated_at: '2026-12-23T08:00:00Z'
  });
  assert.equal(old.effective_state, '');
  assert.equal(old.visible_in_dock, undefined);
  assert.equal(old.owner_action_required, undefined);
  assert.equal(old.attention_state, '');
  assert.equal(old.handler, undefined);
  assert.equal(old.human_reason, '');
  assert.deepEqual(old.suggested_actions, []);
  assert.equal(old.technical_detail, '');
});

test('attention prefers server fields and falls back to effective state, then raw state', () => {
  assert.equal(workflow.rolePipelineAttention(summary({ effective_state: 'receipt_missing', attention_state: 'auto_processing', owner_action_required: false })), 'auto_processing');
  assert.equal(workflow.rolePipelineAttention(summary({ effective_state: 'receipt_missing', attention_state: 'owner_action_required', owner_action_required: true })), 'owner_action_required');
  assert.equal(workflow.rolePipelineAttention(summary({ effective_state: 'completed', attention_state: 'terminal', owner_action_required: false })), 'terminal');
  assert.equal(workflow.rolePipelineAttention(summary({ effective_state: 'failed', attention_state: 'auto_processing', owner_action_required: false })), 'auto_processing');
  assert.equal(workflow.rolePipelineAttention(summary({ effective_state: 'running', owner_action_required: false })), 'auto_processing');
  assert.equal(workflow.rolePipelineAttention(summary({ effective_state: 'running', owner_action_required: true })), 'owner_action_required');
  assert.equal(workflow.rolePipelineAttention(summary({ effective_state: 'needs_user' })), 'owner_action_required');
  assert.equal(workflow.rolePipelineAttention(summary({ effective_state: 'blocked' })), 'owner_action_required');
  assert.equal(workflow.rolePipelineAttention(summary({ effective_state: 'failed' })), 'owner_action_required');
  assert.equal(workflow.rolePipelineAttention(summary({ effective_state: 'interrupted' })), 'owner_action_required');
  assert.equal(workflow.rolePipelineAttention(summary({ effective_state: 'receipt_missing' })), 'auto_processing');
  assert.equal(workflow.rolePipelineAttention(summary({ effective_state: 'pending_review' })), 'auto_processing');
  assert.equal(workflow.rolePipelineAttention(summary({ state: 'rework' })), 'auto_processing');
  assert.equal(workflow.rolePipelineAttention(summary({ state: 'completed' })), 'terminal');
  assert.equal(workflow.rolePipelineAttention(summary({ state: 'cancelled' })), 'terminal');
});

test('visibility uses server visible_in_dock and never keeps closed, cancelled, superseded or completed rows', () => {
  const running = summary({ effective_state: 'running', visible_in_dock: true });
  assert.equal(workflow.rolePipelineVisibleInDock(running, {}), true);
  assert.equal(workflow.rolePipelineVisibleInDock(summary({ visible_in_dock: false }), {}), false);
  assert.equal(workflow.rolePipelineVisibleInDock(running, { done_at: '2026-12-23T08:05:00Z' }), false);
  assert.equal(workflow.rolePipelineVisibleInDock(summary({ effective_state: 'failed', visible_in_dock: true }), { cancelled_at: '2026-12-23T08:05:00Z' }), false);
  assert.equal(workflow.rolePipelineVisibleInDock(summary({ effective_state: 'failed', visible_in_dock: true }), { failed_start_superseded: true }), false);
  assert.equal(workflow.rolePipelineVisibleInDock(running, { phase: 'done' }), false);
  assert.equal(workflow.rolePipelineVisibleInDock(running, { phase: 'cancelled' }), false);
  assert.equal(workflow.rolePipelineVisibleInDock(summary({ state: 'ready', effective_state: 'failed' }), { done_at: '2026-12-23T08:05:00Z' }), true);
  for (const state of ['completed', 'cancelled', 'task_waiting', 'closed']) {
    assert.equal(workflow.rolePipelineVisibleInDock(summary({ effective_state: state }), {}), false);
  }
});

test('needsOwner excludes parked, external waits and legacy supervisor rounds; autoProcessing is separate', () => {
  const owner = summary({ effective_state: 'blocked', attention_state: 'owner_action_required', owner_action_required: true });
  assert.equal(workflow.rolePipelineNeedsOwner(owner, {}), true);
  assert.equal(workflow.rolePipelineAutoProcessing(owner, {}), false);
  const auto = summary({ effective_state: 'receipt_missing', attention_state: 'auto_processing', owner_action_required: false });
  assert.equal(workflow.rolePipelineNeedsOwner(auto, {}), false);
  assert.equal(workflow.rolePipelineAutoProcessing(auto, {}), true);
  assert.equal(workflow.rolePipelineNeedsOwner(summary({ effective_state: 'needs_user' }), { view_section: 'can_wait' }), false);
  assert.equal(workflow.rolePipelineParked({ supervision_state: 'parked' }), true);
  assert.equal(workflow.rolePipelineParked({ wait_kind: 'external_event' }), true);
  assert.equal(workflow.rolePipelineParked({ wait_kind: 'person_reply', supervision_state: 'needs_user' }), false);
  assert.equal(workflow.rolePipelineParked({ ask_for_briefing: true }), true);
  const legacy = summary({ effective_state: 'needs_user' });
  assert.equal(workflow.rolePipelineNeedsOwner(legacy, {
    supervision_state: 'needs_user', supervision_last_review_at: 'r1',
    decision_review_at: 'r1', decision_dismissal_id: 'd1'
  }), false);
  assert.equal(workflow.rolePipelineNeedsOwner(legacy, {
    supervision_state: 'needs_user', supervision_last_review_at: 'r1', decision_review_at: 'r1'
  }), true);
  assert.equal(workflow.rolePipelineNeedsOwner(legacy, {
    supervision_state: 'needs_user', supervision_last_review_at: 'r1', decision_review_at: 'r1', decision_deferred: true
  }), false);
  assert.equal(workflow.rolePipelineNeedsOwner(owner, { done_at: 'x' }), false);
});

test('urgency sinks parked and task_waiting rows behind owner action', () => {
  const owner = summary({ effective_state: 'blocked', attention_state: 'owner_action_required', owner_action_required: true });
  const parkedOwner = summary({ effective_state: 'blocked', attention_state: 'owner_action_required', owner_action_required: true });
  const parkedTask = { supervision_state: 'parked' };
  const waiting = summary({ effective_state: 'task_waiting', visible_in_dock: false });
  assert.equal(workflow.rolePipelineUrgencyRank(owner, {}), 1);
  assert.equal(workflow.rolePipelineUrgencyRank(parkedOwner, parkedTask), 6);
  assert.equal(workflow.rolePipelineUrgencyRank(waiting, {}), 7);
  assert.ok(workflow.rolePipelineUrgencyRank(owner, {}) < workflow.rolePipelineUrgencyRank(parkedOwner, parkedTask));
  assert.ok(workflow.rolePipelineUrgencyRank(parkedOwner, parkedTask) < workflow.rolePipelineUrgencyRank(waiting, {}));
});

test('hot swap and cancel follow effective state and exclude task_waiting and closed', () => {
  assert.equal(workflow.rolePipelineCanHotSwap(summary({ effective_state: 'running' })), true);
  assert.equal(workflow.rolePipelineCanHotSwap(summary({ effective_state: 'task_waiting' })), false);
  assert.equal(workflow.rolePipelineCanHotSwap(summary({ effective_state: 'closed' })), false);
  assert.equal(workflow.rolePipelineCanHotSwap(summary({ effective_state: 'pending_review' })), false);
  assert.equal(workflow.rolePipelineCanHotSwap(summary({ effective_state: 'failed' }), 'failed'), true);
  const parallel = summary({
    effective_state: 'running',
    stages: [
      { id: 's1', kind: 'verify', role: 'verifier', current: true, verify_seats: [{ role: 'sec', state: 'running' }] }
    ]
  });
  assert.equal(workflow.rolePipelineCanHotSwap(parallel), false);
  assert.equal(workflow.rolePipelineCanCancel(summary({ effective_state: 'running' })), true);
  assert.equal(workflow.rolePipelineCanCancel(summary({ effective_state: 'blocked' })), true);
  assert.equal(workflow.rolePipelineCanCancel(summary({ effective_state: 'task_waiting' })), false);
  assert.equal(workflow.rolePipelineCanCancel(summary({ effective_state: 'closed' })), false);
  assert.equal(workflow.rolePipelineCanCancel(summary({ effective_state: 'pending_review' })), false);
  assert.equal(workflow.rolePipelineCanCancel(summary({ effective_state: 'completed' })), false);
  assert.equal(workflow.rolePipelineCanCancel(summary({ effective_state: 'cancelled' })), false);
});

test('stopped state prefers effective_state and falls back to task status for an older manager', () => {
  assert.equal(workflow.rolePipelineStoppedStateFromSummary(summary({ effective_state: 'receipt_missing' }), 'interrupted'), 'receipt_missing');
  assert.equal(workflow.rolePipelineStoppedStateFromSummary(summary({ effective_state: 'running' }), 'interrupted'), undefined);
  assert.equal(workflow.rolePipelineStoppedStateFromSummary(summary({ state: 'running' }), 'interrupted'), 'interrupted');
  assert.equal(workflow.rolePipelineStoppedStateFromSummary(summary({ state: 'pending_review' }), 'failed'), undefined);
  assert.equal(workflow.rolePipelineStopStateFromEffective('usage_limit'), 'usage_limit');
  assert.equal(workflow.rolePipelineStopStateFromEffective('ready'), undefined);
});

test('attention line names handler, retry progress and stage progress', () => {
  const line = workflow.rolePipelineAttentionLine(summary({
    effective_state: 'receipt_missing',
    attention_state: 'auto_processing',
    owner_action_required: false,
    handler: { kind: 'stage_agent', role: 'dev', retry_count: 1, max_retries: 2 }
  }));
  assert.equal(line.show, true);
  assert.equal(line.attention, 'auto_processing');
  assert.equal(line.wordKey, 'role_pipeline_attention_auto');
  assert.equal(line.handlerKey, 'role_pipeline_handler_stage_agent');
  assert.equal(line.handlerRole, '@dev');
  assert.equal(line.retryKey, 'role_pipeline_handler_retry');
  assert.equal(line.retryCount, 1);
  assert.equal(line.retryMax, 2);
  assert.equal(line.step, 1);
  assert.equal(line.total, 2);
  const terminal = workflow.rolePipelineAttentionLine(summary({ effective_state: 'completed', attention_state: 'terminal' }));
  assert.equal(terminal.show, false);
  assert.equal(terminal.wordKey, '');
  const owner = workflow.rolePipelineAttentionLine(summary({
    effective_state: 'blocked', attention_state: 'owner_action_required', owner_action_required: true
  }));
  assert.equal(owner.wordKey, 'role_pipeline_attention_needs_owner');
  assert.equal(owner.handlerKey, 'role_pipeline_handler_owner');
});

test('recovery helpers filter actions, map labels and friendly errors, and fold raw diagnostics', () => {
  const s = summary({
    effective_state: 'blocked',
    attention_state: 'owner_action_required',
    owner_action_required: true,
    human_reason: 'Stage 2 (@dev) is blocked and needs your decision.',
    suggested_actions: ['retry_stage', 'unblock', 'skip_review', 'handoff_supervisor', 'archive', 'unknown_future'],
    technical_detail: 'state=blocked; task=/usr/local/bin/check',
    last_finding: 'raw finding /secret/path',
    last_head: 'abc1234567890',
    last_artifact: '/tmp/artifact'
  });
  assert.deepEqual(workflow.rolePipelineSuggestedActions(s), ['retry_stage', 'unblock', 'skip_review', 'handoff_supervisor', 'archive']);
  assert.equal(workflow.rolePipelineRecoveryLabelKey('retry_stage'), 'role_pipeline_recovery_retry_stage');
  assert.equal(workflow.rolePipelineRecoveryLabelKey('skip_review'), 'role_pipeline_recovery_skip_review');
  assert.equal(workflow.rolePipelineRecoveryLabelKey('future'), '');
  assert.deepEqual(workflow.rolePipelineRecoveryErrorKey(409), { key: 'role_pipeline_recovery_err_refresh', refresh: true });
  assert.deepEqual(workflow.rolePipelineRecoveryErrorKey(400), { key: 'role_pipeline_recovery_err_not_allowed', refresh: true });
  assert.deepEqual(workflow.rolePipelineRecoveryErrorKey(405), { key: 'role_pipeline_recovery_err_not_allowed', refresh: true });
  assert.deepEqual(workflow.rolePipelineRecoveryErrorKey(500), { key: 'role_pipeline_recovery_err_failed', refresh: false });
  assert.equal(workflow.rolePipelinePrimaryReason(s), 'Stage 2 (@dev) is blocked and needs your decision.');
  assert.equal(workflow.rolePipelinePrimaryReason(s).includes('/secret/path'), false);
  const detail = workflow.rolePipelineTechnicalDetail(s);
  assert.equal(detail.includes('/usr/local/bin/check'), true);
  assert.equal(detail.includes('abc1234567890'), true);
  assert.equal(detail.includes('raw finding /secret/path'), true);
  assert.equal(detail.includes('/tmp/artifact'), true);
  assert.equal(workflow.rolePipelineStateLabelKey(summary({ effective_state: 'blocked' })), 'workflow_state_blocked');
  assert.equal(workflow.rolePipelineStateLabelKey(summary({ effective_state: 'closed' })), 'workflow_state_closed');
  assert.equal(workflow.rolePipelineStateLabelKey(summary({ effective_state: 'task_waiting' })), 'workflow_state_task_waiting');
});

test('narrow TaskSummary origin and supervisor map without changing effective_direction_id', () => {
  const list = kernel.parseCoreTasksListResponse({
    tasks: [{
      id: 't_narrow', manager: 'assistant', title: 'Fix the export button', phase: 'working',
      updated_at: '2026-12-23T08:00:00Z', effective_direction_id: 'dir-eff',
      origin: 'conv-explore', supervisor: 'conv-sup',
      role_pipeline: { state: 'running', effective_state: 'running', current: 0, total: 1, stages: [] }
    }]
  });
  assert.equal(list.tasks[0].origin, 'conv-explore');
  assert.equal(list.tasks[0].supervisor, 'conv-sup');
  assert.equal(list.tasks[0].effective_direction_id, 'dir-eff');
  assert.equal(workflow.rolePipelineTaskInConversation(list.tasks[0], 'conv-sup', false), true);
  assert.equal(workflow.rolePipelineTaskInConversation(list.tasks[0], 'conv-explore', false), false);
  assert.equal(workflow.rolePipelineTaskInConversation(list.tasks[0], 'other', false), false);
  assert.equal(workflow.rolePipelineTaskInConversation(list.tasks[0], 'other', true), true);
  // Without a supervisor, a narrow ordinary-exploration row attributes to its origin.
  assert.equal(workflow.rolePipelineTaskInConversation({ origin: 'conv-explore', effective_direction_id: 'dir-eff' }, 'conv-explore', false), true);
  assert.equal(workflow.rolePipelineTaskInConversation({ origin: 'conv-explore', effective_direction_id: 'dir-eff' }, 'dir-eff', false), true);
  // Supervisor takes precedence over origin when a task is handed to another conversation.
  assert.equal(workflow.rolePipelineTaskInConversation({ origin: 'conv-explore', supervisor: 'dir-lead' }, 'conv-explore', false), false);
  assert.equal(workflow.rolePipelineTaskInConversation({ origin: 'conv-explore', supervisor: 'dir-lead' }, 'dir-lead', false), true);

  // Wide-row fold: server origin wins, older Hub keeps effective_direction_id as the legacy home, and supervision fills in.
  const wide = compat.taskRowToWide({
    id: 't_narrow', phase: 'working', effective_direction_id: 'dir-eff', origin: 'conv-explore', supervisor: 'conv-sup'
  });
  assert.equal(wide.origin, 'conv-explore');
  assert.equal(wide.effective_direction_id, 'dir-eff');
  assert.equal(wide.supervision.supervisor, 'conv-sup');
  assert.equal(wide.supervision.state, undefined);

  const old = compat.taskRowToWide({ id: 't_old', phase: 'working', effective_direction_id: 'dir-legacy' });
  assert.equal(old.origin, 'dir-legacy');
  assert.equal(old.effective_direction_id, 'dir-legacy');
  assert.equal(old.supervision, undefined);

  const review = compat.taskRowToWide({ id: 't_review', phase: 'pending_review', supervisor: 'conv-sup' });
  assert.equal(review.supervision.supervisor, 'conv-sup');
  assert.equal(review.supervision.state, 'user_check');

  const reviewing = compat.taskRowToWide({
    id: 't_reviewing', phase: 'working', supervisor: 'conv-sup', working: { reason: 'reviewing' }
  });
  assert.equal(reviewing.supervision.supervisor, 'conv-sup');
  assert.equal(reviewing.supervision.state, 'pending_review');

  const rich = compat.taskRowToWide({
    id: 't_rich', phase: 'working', origin: 'conv-rich',
    supervision: { supervisor: 'conv-rich', state: 'rework', round: 2 }
  });
  assert.equal(rich.supervision.state, 'rework');
  assert.equal(rich.supervision.round, 2);
});

test('pipeline write requests target canonical /tasks twins and keep the legacy /todos fallback', () => {
  const recover = kernel.buildCoreTaskPipelineRecoverRequest('t1', 'work', 'skip_review', 7, 'key-1');
  assert.equal(recover.path, '/api/v1/tasks/t1/pipeline/recover');
  assert.equal(recover.method, 'POST');
  assert.equal(recover.body.action, 'skip_review');
  assert.equal(recover.body.expected_revision, 7);
  assert.equal(recover.body.idempotency_key, 'key-1');
  assert.equal(recover.headers['X-Persona-Manager'], 'work');

  const cancel = kernel.buildCoreTaskPipelineCancelRequest('t1', 'work', 8, 'key-2');
  assert.equal(cancel.path, '/api/v1/tasks/t1/pipeline/cancel');
  assert.equal(cancel.body.expected_revision, 8);
  assert.equal(cancel.body.idempotency_key, 'key-2');

  const swap = kernel.buildCoreTaskPipelineHotSwapRequest('t1', 'work', '@reviewer', 'switch', 9, 'key-3');
  assert.equal(swap.path, '/api/v1/tasks/t1/pipeline/hot-swap');
  assert.equal(swap.body.role, '@reviewer');
  assert.equal(swap.body.reason, 'switch');
  assert.equal(swap.body.expected_revision, 9);
  assert.equal(swap.body.idempotency_key, 'key-3');

  const resume = kernel.buildCoreTaskPipelineResumeRequest('t1', 'work');
  assert.equal(resume.path, '/api/v1/tasks/t1/pipeline/resume');
  assert.equal(resume.method, 'POST');

  for (const tail of ['recover', 'cancel', 'hot-swap', 'resume']) {
    assert.equal(
      compat.legacyPathForTaskPath('/api/v1/tasks/t1/pipeline/' + tail, 'POST'),
      '/api/v1/todos/t1/pipeline/' + tail
    );
  }
});

test('recovery and attention copy ships in en, zh-Hans and ja together', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const read = (loc) => new Map(JSON.parse(readFileSync(
    new URL('../entry/src/main/resources/' + loc + '/element/role_pipeline_recovery.json', import.meta.url), 'utf8'
  )).string.map((e) => [e.name, e.value]));
  const maps = Object.fromEntries(locales.map((loc) => [loc, read(loc)]));
  const keys = Array.from(maps.base.keys()).sort();
  assert.ok(keys.includes('role_pipeline_attention_needs_owner'));
  assert.ok(keys.includes('role_pipeline_recovery_skip_confirm'));
  assert.ok(keys.includes('role_pipeline_recovery_err_refresh'));
  assert.ok(keys.includes('role_pipeline_technical_details'));
  for (const loc of locales) {
    assert.deepEqual(Array.from(maps[loc].keys()).sort(), keys, `key mismatch in ${loc}`);
    for (const [k, v] of maps[loc]) assert.ok(typeof v === 'string' && v.trim().length > 0, `empty ${loc}:${k}`);
  }
  const base = JSON.parse(readFileSync(
    new URL('../entry/src/main/resources/base/element/wave53_inbox_handoff_workflow_reviews.json', import.meta.url), 'utf8'
  ));
  const workflowKeys = new Set(base.string.map((e) => e.name));
  for (const key of ['workflow_state_blocked', 'workflow_state_receipt_missing', 'workflow_state_task_waiting', 'workflow_state_closed']) {
    assert.ok(workflowKeys.has(key), 'missing workflow state key ' + key);
  }
});


test('handedOut keeps cards, feed refs and plans, and manager filtering stays strict', () => {
  const handedOut = workflow.rolePipelineHandedOutIds(
    'conv-explore',
    [{ todo_id: 't_card' }],
    [{ kind: 'task', ref: 't_feed' }, { kind: 'message', ref: 't_ignore' }],
    { p1: { conversation: 'conv-explore', tasks: [{ todo_id: 't_plan' }] }, p2: { conversation: 'other', tasks: [{ todo_id: 't_other' }] } }
  );
  assert.deepEqual(Array.from(handedOut).sort(), ['t_card', 't_feed', 't_plan']);

  const handed = { manager: 'assistant', supervisor: 'dir_other' };
  // (a) Another supervisor's task with no card, feed item or plan here stays out.
  assert.equal(workflow.rolePipelineTaskInConversation({ id: 't_dropped', ...handed }, 'conv-explore', false, handedOut), false);
  // (b) A card, feed item or plan naming the task keeps it in this conversation.
  assert.equal(workflow.rolePipelineTaskInConversation({ id: 't_card', ...handed }, 'conv-explore', false, handedOut), true);
  assert.equal(workflow.rolePipelineTaskInConversation({ id: 't_feed', ...handed }, 'conv-explore', false, handedOut), true);
  assert.equal(workflow.rolePipelineTaskInConversation({ id: 't_plan', ...handed }, 'conv-explore', false, handedOut), true);
  // The no-supervisor branch respects handedOut too.
  assert.equal(workflow.rolePipelineTaskInConversation(
    { id: 't_origin', manager: 'assistant', origin: 'conv-other' }, 'conv-explore', false, new Set(['t_origin'])
  ), true);
  // (c) Cross-manager tasks never show even when handedOut names them.
  assert.equal(workflow.rolePipelineTaskInConversation(
    { id: 't_card', manager: 'mgr-other', supervisor: 'dir_other' }, 'conv-explore', false, handedOut, 'assistant'
  ), false);
  assert.equal(workflow.rolePipelineTaskInConversation({ id: 't_card', ...handed }, 'conv-explore', false, handedOut, 'assistant'), true);
});

test('legacy stopped stage feeds the attention line when effective_state is absent', () => {
  const legacy = summary({ state: 'running' });
  assert.equal(workflow.rolePipelineAttentionLine(legacy, 'failed').attention, 'owner_action_required');
  assert.equal(workflow.rolePipelineAttentionLine(legacy, 'failed').wordKey, 'role_pipeline_attention_needs_owner');
  assert.equal(workflow.rolePipelineAttentionLine(legacy, 'interrupted').attention, 'owner_action_required');
  assert.equal(workflow.rolePipelineAttentionLine(legacy, 'usage_limit').attention, 'auto_processing');
  assert.equal(workflow.rolePipelineAttentionLine(legacy).attention, 'auto_processing');
});


test('legacy supervisor needs_user round honours the hub decision_later round', () => {
  const legacy = summary({ state: 'needs_user' });
  const facts = {
    supervision_state: 'needs_user',
    ask_asked_at: '2026-12-21T10:00:00Z',
    decision_review_at: '2026-12-21T10:00:00Z',
    decision_later_round_at: '2026-12-21T10:00:00Z'
  };
  assert.equal(workflow.rolePipelineNeedsOwner(legacy, facts), false);
  assert.equal(workflow.rolePipelineNeedsOwner(legacy, { ...facts, decision_later_round_at: '2026-12-20T10:00:00Z' }), true);
  assert.equal(workflow.rolePipelineNeedsOwner(legacy, {
    ...facts, decision_dismissal_id: 'd1', decision_review_at: '2026-12-21T10:00:00Z', decision_later_round_at: '2026-12-21T10:00:00Z'
  }), false);
});


test('skip_review waits for explicit confirmation in the recovery control layer', () => {
  assert.equal(workflow.rolePipelineRecoveryActionAfterConfirmation('skip_review', false), '');
  assert.equal(workflow.rolePipelineRecoveryActionAfterConfirmation('skip_review', true), 'skip_review');
  assert.equal(workflow.rolePipelineRecoveryActionAfterConfirmation('retry_stage', false), 'retry_stage');
  const card = readFileSync(
    new URL('../entry/src/main/ets/components/RolePipelineWorkflowCard.ets', import.meta.url), 'utf8'
  );
  assert.match(card, /rolePipelineRecoveryActionAfterConfirmation\(action, false\)/);
  assert.match(card, /showAlertDialog\(\{[\s\S]*?secondaryButton:[\s\S]*?rolePipelineRecoveryActionAfterConfirmation\(action, true\)[\s\S]*?this\.onRecover\(confirmed\)/);
});
