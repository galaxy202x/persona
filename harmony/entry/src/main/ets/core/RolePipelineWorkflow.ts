/**
 * Pure domain projection & wire parsing for collaboration role pipeline stage evidence
 * and parallel review outcomes (#33956):
 * - Matching pipeline document & summary snapshots without mixing stale completion marks
 * - Parallel verification seat progress (`passed` / `changes` / `failed` / `running` / `pending`)
 * - Active stop status projection for interrupted / usage-limited / failed stages (#33033)
 * - Latest vs prior receipt matching across rework rounds & rework packet projection
 *
 * Zero ArkUI or platform imports so Node `node --test` suites can import directly.
 */

export const ROLE_PIPELINE_SEAT_STATE_LIST: readonly string[] = [
  'pending',
  'running',
  'passed',
  'changes',
  'failed'
];

export interface RolePipelinePersonalAgent {
  readonly account_id: string;
  readonly session_key: string;
  readonly name: string;
  readonly background: boolean;
}

export interface RolePipelineVerifySeat {
  readonly role: string;
  readonly state: string;
  readonly session_id: string;
  readonly machine_id: string;
  readonly head: string;
  readonly summary: string;
  readonly findings: readonly string[];
  readonly started_at: string;
}

export interface RolePipelineStage {
  readonly id: string;
  readonly kind: string;
  readonly role: string;
  readonly runtime: string;
  readonly model: string;
  readonly launcher: string;
  readonly worktree: boolean;
  readonly readonly: boolean;
  readonly prompt: string;
  readonly parallel_roles: readonly string[];
  readonly verify_seats: readonly RolePipelineVerifySeat[];
  readonly personal_agent?: RolePipelinePersonalAgent;
}

export interface RolePipelineAttempt {
  readonly stage_index: number;
  readonly role: string;
  readonly kind: string;
  readonly round: number;
  readonly head: string;
  readonly artifact_ref: string;
  readonly verdict: string;
  readonly summary: string;
  readonly findings: readonly string[];
  readonly rework_to_stage?: number;
  readonly accepted: boolean;
  readonly reason: string;
  readonly at: string;
}

export interface RolePipelineReviewCheckArtifact {
  readonly kind: string;
  readonly url?: string;
  readonly path?: string;
  readonly machine_id?: string;
  readonly label?: string;
  readonly head_oid?: string;
  readonly build?: string;
}

export interface RolePipelineReviewCheck {
  readonly criterion: string;
  readonly met: boolean;
  readonly evidence?: string;
  readonly index?: number;
  readonly artifacts?: readonly RolePipelineReviewCheckArtifact[];
}

export interface RolePipelineRework {
  readonly from_stage: number;
  readonly to_stage: number;
  readonly round: number;
  readonly findings: readonly string[];
  readonly checks?: readonly RolePipelineReviewCheck[];
  /** Server-internal idempotency key persisted with the rework; clients treat it as optional metadata. */
  readonly request_key?: string;
  readonly head: string;
  readonly artifact_ref: string;
  readonly summary: string;
  readonly at: string;
}

export interface RolePipelineSessionRef {
  readonly stage_index: number;
  readonly machine_id: string;
  readonly session_id: string;
}

export interface RolePipelinePersonalTurn {
  readonly id: string;
  readonly session_key: string;
  readonly waiting: boolean;
}

export interface RolePipelineDocument {
  readonly todo_id: string;
  readonly title: string;
  readonly stages: readonly RolePipelineStage[];
  readonly max_rework_rounds: number;
  readonly state: string;
  readonly current: number;
  readonly rework_rounds: number;
  readonly attempts: readonly RolePipelineAttempt[];
  readonly reworks: readonly RolePipelineRework[];
  readonly stage_heads: readonly string[];
  readonly stage_sessions: readonly RolePipelineSessionRef[];
  readonly personal_turn?: RolePipelinePersonalTurn;
  readonly created_at: string;
  readonly updated_at: string;
  readonly revision: number;
}

export interface RolePipelineSummarySeatView {
  readonly role: string;
  readonly state: string;
}

export interface RolePipelineSummaryStageView {
  readonly id: string;
  readonly kind: string;
  readonly role: string;
  readonly runtime: string;
  readonly done: boolean;
  readonly current: boolean;
  readonly sent_back: boolean;
  readonly verify_seats: readonly RolePipelineSummarySeatView[];
}

export interface RolePipelineSummaryHandlerView {
  readonly kind: string;
  readonly role: string;
  readonly retry_count: number;
  readonly max_retries: number;
}

export interface RolePipelineSummarySwapView {
  readonly from_role: string;
  readonly to_role: string;
}

export interface RolePipelineSummaryView {
  readonly state: string;
  /** Authoritative server effective state; '' when an older manager omits it. */
  readonly effective_state: string;
  readonly revision: number;
  readonly current: number;
  readonly total: number;
  readonly rework_rounds: number;
  readonly max_rework_rounds: number;
  readonly stages: readonly RolePipelineSummaryStageView[];
  readonly last_head: string;
  readonly last_artifact: string;
  readonly last_finding: string;
  readonly last_swap?: RolePipelineSummarySwapView;
  readonly updated_at: string;
  /** Authoritative dock visibility; undefined when an older manager omits it. */
  readonly visible_in_dock?: boolean;
  /** Authoritative attention category; '' when an older manager omits it. */
  readonly attention_state: string;
  /** True when the owner must act; undefined when an older manager omits it. */
  readonly owner_action_required?: boolean;
  readonly handler?: RolePipelineSummaryHandlerView;
  readonly human_reason: string;
  readonly suggested_actions: readonly string[];
  readonly technical_detail: string;
}

/** Task-side facts the pure dock/attention helpers read without a detail fetch. */
export interface RolePipelineTaskFacts {
  readonly id?: string;
  readonly manager?: string;
  readonly done_at?: string;
  readonly cancelled_at?: string;
  readonly phase?: string;
  readonly failed_start_superseded?: boolean;
  readonly wait_kind?: string;
  readonly supervision_state?: string;
  readonly view_section?: string;
  readonly ask_for_briefing?: boolean;
  readonly decision_dismissal_id?: string;
  readonly decision_review_at?: string;
  readonly supervision_last_review_at?: string;
  readonly decision_deferred?: boolean;
  readonly ask_asked_at?: string;
  readonly decision_later_round_at?: string;
  readonly origin?: string;
  readonly supervisor?: string;
  readonly effective_direction_id?: string;
  readonly direction_id?: string;
}

export type RolePipelineWorkflowTone = 'teal' | 'working' | 'needs' | 'danger' | 'neutral';

export interface RolePipelineWorkflowRow {
  readonly rowKey: string;
  readonly index: number;
  readonly stage: RolePipelineStage;
  readonly seat?: RolePipelineVerifySeat;
  readonly parallel: boolean;
  readonly titleKey: string;
  readonly roleTitle: string;
  readonly who: string;
  readonly statusKey: string;
  readonly tone: RolePipelineWorkflowTone;
}

export interface RolePipelineProgressCount {
  readonly done: number;
  readonly total: number;
}

export interface RolePipelineGroupProgress {
  readonly ended: number;
  readonly total: number;
  readonly head: string;
  readonly shortHead: string;
}

export interface RolePipelineRowDetailProjection {
  readonly latestAttempt?: RolePipelineAttempt;
  readonly priorAttempts: readonly RolePipelineAttempt[];
  readonly reworkPackets: readonly RolePipelineRework[];
  readonly fallbackHead: string;
  readonly deliveryUnconfirmed: boolean;
  readonly sessionMachineId: string;
  readonly sessionId: string;
}

function asOptBool(obj: Record<string, Object> | undefined, key: string): boolean | undefined {
  if (!obj) return undefined;
  const v = obj[key];
  return typeof v === 'boolean' ? v : undefined;
}

function asRec(raw: Object | undefined | null): Record<string, Object> | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  return raw as Record<string, Object>;
}

function asString(obj: Record<string, Object> | undefined, key: string): string {
  if (!obj) return '';
  const v = obj[key];
  return typeof v === 'string' ? v : '';
}

function asInt(obj: Record<string, Object> | undefined, key: string, fallback: number = 0): number {
  if (!obj) return fallback;
  const v = obj[key];
  return typeof v === 'number' && Number.isFinite(v) ? Math.trunc(v) : fallback;
}

function asBool(obj: Record<string, Object> | undefined, key: string, fallback: boolean = false): boolean {
  if (!obj) return fallback;
  const v = obj[key];
  return typeof v === 'boolean' ? v : fallback;
}

function asStrArray(obj: Record<string, Object> | undefined, key: string): string[] {
  if (!obj) return [];
  const raw = obj[key];
  if (!Array.isArray(raw)) return [];
  const out: string[] = [];
  for (const item of raw as Object[]) {
    if (typeof item === 'string' && item.trim()) out.push(item.trim());
  }
  return out;
}

function asRecArray(obj: Record<string, Object> | undefined, key: string): Record<string, Object>[] {
  if (!obj) return [];
  const raw = obj[key];
  if (!Array.isArray(raw)) return [];
  const out: Record<string, Object>[] = [];
  for (const item of raw as Object[]) {
    const rec = asRec(item);
    if (rec) out.push(rec);
  }
  return out;
}

export function rolePipelinePath(todoId: string): string {
  // Wave 1 (#34278): the role pipeline is dual-registered at /api/v1/tasks/{id}/pipeline by S2;
  // HubRepository retries the legacy /todos twin on a pre-handler route absence for N-1 hubs.
  return '/api/v1/tasks/' + encodeURIComponent(todoId.trim()) + '/pipeline';
}

export function shortCommitHead(head: string | undefined): string {
  return (head || '').trim().slice(0, 10);
}

export function parseRolePipelineSummary(raw: Object | undefined | null): RolePipelineSummaryView | undefined {
  const obj = asRec(raw);
  if (!obj) return undefined;
  const state = asString(obj, 'state').trim();
  const rawStages = asRecArray(obj, 'stages');
  if (!state && rawStages.length === 0) return undefined;
  const stages: RolePipelineSummaryStageView[] = [];
  for (const s of rawStages) {
    const seats: RolePipelineSummarySeatView[] = [];
    for (const seatObj of asRecArray(s, 'verify_seats')) {
      const role = asString(seatObj, 'role').trim();
      const seatState = asString(seatObj, 'state').trim();
      if (role) seats.push({ role, state: seatState });
    }
    stages.push({
      id: asString(s, 'id').trim(),
      kind: asString(s, 'kind').trim(),
      role: asString(s, 'role').trim(),
      runtime: asString(s, 'runtime').trim(),
      done: asBool(s, 'done', false),
      current: asBool(s, 'current', false),
      sent_back: asBool(s, 'sent_back', false),
      verify_seats: seats
    });
  }
  const swapObj = asRec(obj['last_swap']);
  const fromRole = asString(swapObj, 'from_role').trim();
  const toRole = asString(swapObj, 'to_role').trim();
  const lastSwap: RolePipelineSummarySwapView | undefined = fromRole || toRole
    ? { from_role: fromRole, to_role: toRole }
    : undefined;
  const handlerObj = asRec(obj['handler']);
  const handlerKind = asString(handlerObj, 'kind').trim();
  const handler: RolePipelineSummaryHandlerView | undefined = handlerObj && handlerKind
    ? {
        kind: handlerKind,
        role: asString(handlerObj, 'role').trim(),
        retry_count: asInt(handlerObj, 'retry_count', 0),
        max_retries: asInt(handlerObj, 'max_retries', 0)
      }
    : undefined;
  return {
    state,
    effective_state: asString(obj, 'effective_state').trim(),
    revision: asInt(obj, 'revision', 0),
    current: asInt(obj, 'current', 0),
    total: asInt(obj, 'total', stages.length),
    rework_rounds: asInt(obj, 'rework_rounds', 0),
    max_rework_rounds: asInt(obj, 'max_rework_rounds', 0),
    stages,
    last_head: asString(obj, 'last_head').trim(),
    last_artifact: asString(obj, 'last_artifact').trim(),
    last_finding: asString(obj, 'last_finding').trim(),
    last_swap: lastSwap,
    updated_at: asString(obj, 'updated_at').trim(),
    visible_in_dock: asOptBool(obj, 'visible_in_dock'),
    attention_state: asString(obj, 'attention_state').trim(),
    owner_action_required: asOptBool(obj, 'owner_action_required'),
    handler,
    human_reason: asString(obj, 'human_reason').trim(),
    suggested_actions: asStrArray(obj, 'suggested_actions'),
    technical_detail: asString(obj, 'technical_detail').trim()
  };
}

export function parseRolePipelineDocument(raw: Record<string, Object> | undefined | null): RolePipelineDocument | undefined {
  const root = asRec(raw);
  if (!root) return undefined;
  const obj = asRec(root['pipeline']) || root;
  const todoId = asString(obj, 'todo_id').trim();
  const state = asString(obj, 'state').trim();
  const rawStages = asRecArray(obj, 'stages');
  if (!todoId && !state && rawStages.length === 0) return undefined;

  const stages: RolePipelineStage[] = [];
  for (const s of rawStages) {
    const seats: RolePipelineVerifySeat[] = [];
    for (const seatObj of asRecArray(s, 'verify_seats')) {
      const seatRole = asString(seatObj, 'role').trim();
      if (!seatRole) continue;
      seats.push({
        role: seatRole,
        state: asString(seatObj, 'state').trim(),
        session_id: asString(seatObj, 'session_id').trim(),
        machine_id: asString(seatObj, 'machine_id').trim(),
        head: asString(seatObj, 'head').trim(),
        summary: asString(seatObj, 'summary').trim(),
        findings: asStrArray(seatObj, 'findings'),
        started_at: asString(seatObj, 'started_at').trim()
      });
    }
    const paObj = asRec(s['personal_agent']);
    const personalAgent: RolePipelinePersonalAgent | undefined = paObj && asString(paObj, 'account_id').trim()
      ? {
          account_id: asString(paObj, 'account_id').trim(),
          session_key: asString(paObj, 'session_key').trim(),
          name: asString(paObj, 'name').trim(),
          background: asBool(paObj, 'background', false)
        }
      : undefined;
    stages.push({
      id: asString(s, 'id').trim(),
      kind: asString(s, 'kind').trim(),
      role: asString(s, 'role').trim(),
      runtime: asString(s, 'runtime').trim(),
      model: asString(s, 'model').trim(),
      launcher: asString(s, 'launcher').trim(),
      worktree: asBool(s, 'worktree', false),
      readonly: asBool(s, 'readonly', false),
      prompt: asString(s, 'prompt'),
      parallel_roles: asStrArray(s, 'parallel_roles'),
      verify_seats: seats,
      personal_agent: personalAgent
    });
  }

  const attempts: RolePipelineAttempt[] = [];
  for (const a of asRecArray(obj, 'attempts')) {
    const reworkVal = a['rework_to_stage'];
    attempts.push({
      stage_index: asInt(a, 'stage_index', 0),
      role: asString(a, 'role').trim(),
      kind: asString(a, 'kind').trim(),
      round: asInt(a, 'round', 1),
      head: asString(a, 'head').trim(),
      artifact_ref: asString(a, 'artifact_ref').trim(),
      verdict: asString(a, 'verdict').trim(),
      summary: asString(a, 'summary').trim(),
      findings: asStrArray(a, 'findings'),
      rework_to_stage: typeof reworkVal === 'number' && Number.isFinite(reworkVal) ? Math.trunc(reworkVal) : undefined,
      accepted: asBool(a, 'accepted', true),
      reason: asString(a, 'reason').trim(),
      at: asString(a, 'at').trim()
    });
  }

  const reworks: RolePipelineRework[] = [];
  for (const r of asRecArray(obj, 'reworks')) {
    reworks.push({
      from_stage: asInt(r, 'from_stage', 0),
      to_stage: asInt(r, 'to_stage', 0),
      round: asInt(r, 'round', 1),
      findings: asStrArray(r, 'findings'),
      head: asString(r, 'head').trim(),
      artifact_ref: asString(r, 'artifact_ref').trim(),
      summary: asString(r, 'summary').trim(),
      at: asString(r, 'at').trim()
    });
  }

  const stageSessions: RolePipelineSessionRef[] = [];
  for (const ss of asRecArray(obj, 'stage_sessions')) {
    const mid = asString(ss, 'machine_id').trim();
    const sid = asString(ss, 'session_id').trim();
    if (mid && sid) {
      stageSessions.push({
        stage_index: asInt(ss, 'stage_index', 0),
        machine_id: mid,
        session_id: sid
      });
    }
  }

  const ptObj = asRec(obj['personal_turn']);
  const personalTurn: RolePipelinePersonalTurn | undefined = ptObj && asString(ptObj, 'id').trim()
    ? {
        id: asString(ptObj, 'id').trim(),
        session_key: asString(ptObj, 'session_key').trim(),
        waiting: asBool(ptObj, 'waiting', false)
      }
    : undefined;

  return {
    todo_id: todoId,
    title: asString(obj, 'title').trim(),
    stages,
    max_rework_rounds: asInt(obj, 'max_rework_rounds', 0),
    state,
    current: asInt(obj, 'current', 0),
    rework_rounds: asInt(obj, 'rework_rounds', 0),
    attempts,
    reworks,
    stage_heads: asStrArray(obj, 'stage_heads'),
    stage_sessions: stageSessions,
    personal_turn: personalTurn,
    created_at: asString(obj, 'created_at').trim(),
    updated_at: asString(obj, 'updated_at').trim(),
    revision: asInt(obj, 'revision', 0)
  };
}

/**
 * Only returns `summary` when it matches the exact same snapshot version and stage/seat layout
 * as `pipeline` so stale completion flags never bleed into an updated pipeline.
 */
export function matchingRolePipelineSummary(
  pipeline: RolePipelineDocument,
  summary: RolePipelineSummaryView | undefined
): RolePipelineSummaryView | undefined {
  if (!summary) return undefined;
  if (
    summary.updated_at !== pipeline.updated_at ||
    summary.state !== pipeline.state ||
    summary.current !== pipeline.current ||
    summary.rework_rounds !== pipeline.rework_rounds ||
    summary.total !== pipeline.stages.length ||
    summary.stages.length !== summary.total
  ) {
    return undefined;
  }
  for (let i = 0; i < summary.stages.length; i++) {
    const s = summary.stages[i];
    const stage = pipeline.stages[i];
    if (s.id !== stage.id || s.role !== stage.role || s.kind !== stage.kind) return undefined;
    if (s.verify_seats.length > 0) {
      if (s.verify_seats.length !== stage.verify_seats.length) return undefined;
      for (let j = 0; j < s.verify_seats.length; j++) {
        if (s.verify_seats[j].role !== stage.verify_seats[j].role || s.verify_seats[j].state !== stage.verify_seats[j].state) {
          return undefined;
        }
      }
    }
  }
  return summary;
}

export function canShowPipelineStageDone(summary: RolePipelineSummaryView, index: number): boolean {
  const stage = summary.stages[index];
  if (!stage) return false;
  return !stage.current && !stage.sent_back && (
    index < summary.current ||
    (index === summary.current && (summary.state === 'completed' || summary.state === 'pending_review'))
  );
}

export function computeRolePipelineProgress(
  pipeline: RolePipelineDocument,
  summary: RolePipelineSummaryView | undefined
): RolePipelineProgressCount | undefined {
  const matched = matchingRolePipelineSummary(pipeline, summary);
  if (!matched) return undefined;
  let doneCount = 0;
  for (let i = 0; i < matched.stages.length; i++) {
    const s = matched.stages[i];
    if (s.done) {
      if (!canShowPipelineStageDone(matched, i)) return undefined;
      doneCount++;
    }
  }
  return { done: doneCount, total: matched.total };
}

export type RolePipelineStopReason = 'interrupted' | 'usage_limit' | 'failed' | 'receipt_missing';

/**
 * Surfaces the task's active stop state (`interrupted` / `usage_limit` / `failed`) when a
 * pipeline is still in `ready`, `running`, or `rework` (#33033).
 */
export function rolePipelineStopState(
  pipelineState: string,
  taskStatusOrIdleReason: string
): RolePipelineStopReason | undefined {
  if (pipelineState !== 'ready' && pipelineState !== 'running' && pipelineState !== 'rework') {
    return undefined;
  }
  const clean = taskStatusOrIdleReason.trim();
  if (clean === 'interrupted' || clean === 'usage_limit' || clean === 'failed') {
    return clean;
  }
  return undefined;
}

export function rolePipelineStopStateFromEffective(effectiveState: string): RolePipelineStopReason | undefined {
  const clean = effectiveState.trim();
  if (clean === 'receipt_missing' || clean === 'interrupted' || clean === 'usage_limit' || clean === 'failed') {
    return clean;
  }
  return undefined;
}

/**
 * With a server effective_state it is authoritative and no client-side task-status guessing runs; only an older
 * summary without effective_state falls back to the task's own status (#33033).
 */
export function rolePipelineStoppedStateFromSummary(
  summary: RolePipelineSummaryView | undefined,
  taskStatusOrIdleReason: string
): RolePipelineStopReason | undefined {
  if (!summary) return undefined;
  if (summary.effective_state) return rolePipelineStopStateFromEffective(summary.effective_state);
  return rolePipelineStopState(summary.state, taskStatusOrIdleReason);
}

/** The task ids a conversation's own records name: its task cards, its feed's task items and its plans' tasks.
 *  Mirrors Web `conversationHandedOutIds`. */
export interface RolePipelineTaskCardFact {
  readonly todo_id?: string;
}

export interface RolePipelineFeedFact {
  readonly kind?: string;
  readonly ref?: string;
}

export interface RolePipelinePlanFact {
  readonly conversation?: string;
  readonly tasks?: readonly { readonly todo_id?: string }[];
}

export function rolePipelineHandedOutIds(
  conversation: string,
  cards: readonly RolePipelineTaskCardFact[],
  feed: readonly RolePipelineFeedFact[],
  plans: Record<string, RolePipelinePlanFact>
): ReadonlySet<string> {
  const ids = new Set<string>();
  for (const card of cards) {
    const id = (card.todo_id || '').trim();
    if (id) ids.add(id);
  }
  for (const item of feed) {
    const kind = item.kind || '';
    if (kind !== 'task' && kind !== 'receipt' && kind !== 'review' && kind !== 'report') continue;
    const ref = (item.ref || '').trim();
    if (ref) ids.add(ref);
  }
  for (const planId of Object.keys(plans)) {
    const plan = plans[planId];
    if ((plan.conversation || '').trim() !== conversation) continue;
    for (const task of plan.tasks || []) {
      const id = (task.todo_id || '').trim();
      if (id) ids.add(id);
    }
  }
  return ids;
}

/** Server-attributed conversation membership with the supervisor taking precedence over origin and direction. */
export function rolePipelineTaskInConversation(
  task: RolePipelineTaskFacts,
  conversation: string,
  isMain: boolean,
  handedOut?: ReadonlySet<string>,
  manager?: string
): boolean {
  const owner = (manager || '').trim();
  if (owner && (task.manager || '').trim() && (task.manager || '').trim() !== owner) return false;
  if (isMain) return true;
  const target = (conversation || '').trim();
  if (!target) return false;
  const named = !!task.id && !!handedOut && handedOut.has(task.id);
  const supervisor = (task.supervisor || '').trim();
  if (supervisor) return supervisor === target || named;
  return (task.origin || '').trim() === target ||
    (task.effective_direction_id || '').trim() === target ||
    (task.direction_id || '').trim() === target ||
    named;
}

export type RolePipelineAttentionValue = 'owner_action_required' | 'auto_processing' | 'terminal';

export const ROLE_PIPELINE_ACTIVE_EFFECTIVE_STATES: readonly string[] = [
  'ready',
  'running',
  'rework',
  'pending_review',
  'needs_user',
  'blocked',
  'receipt_missing',
  'interrupted',
  'usage_limit',
  'failed'
];

/** The server's effective state for a summary, or the raw state for an older manager that omits it. */
export function rolePipelineEffectiveState(summary: RolePipelineSummaryView | undefined): string {
  if (!summary) return '';
  return summary.effective_state || summary.state;
}

export function rolePipelineIsOpenEffectiveState(state: string): boolean {
  return !!state && state !== 'completed' && state !== 'cancelled' &&
    state !== 'task_waiting' && state !== 'closed';
}

/**
 * The single authoritative attention category of a pipeline summary. Newer managers project attention_state and
 * owner_action_required; an older manager falls back to the same rules from effective_state and the stopped stage.
 */
export function rolePipelineAttention(
  summary: RolePipelineSummaryView | undefined,
  stopped?: RolePipelineStopReason
): RolePipelineAttentionValue {
  if (!summary) return 'terminal';
  if (summary.attention_state === 'owner_action_required' ||
    summary.attention_state === 'auto_processing' ||
    summary.attention_state === 'terminal') {
    return summary.attention_state;
  }
  const state = rolePipelineEffectiveState(summary);
  if (state === 'completed' || state === 'cancelled' || state === 'closed' || state === 'task_waiting') {
    return 'terminal';
  }
  if (typeof summary.owner_action_required === 'boolean') {
    return summary.owner_action_required ? 'owner_action_required' : 'auto_processing';
  }
  if (!summary.effective_state && (stopped === 'interrupted' || stopped === 'failed')) {
    return 'owner_action_required';
  }
  if (state === 'needs_user' || state === 'blocked' || state === 'failed' || state === 'interrupted') {
    return 'owner_action_required';
  }
  return 'auto_processing';
}

/** A parked or externally waiting pipeline is handled outside the dock's "needs you" count. */
export function rolePipelineParked(task: RolePipelineTaskFacts): boolean {
  if ((task.supervision_state || '').trim() === 'parked') return true;
  if ((task.view_section || '').trim() === 'can_wait') return true;
  if (task.ask_for_briefing === true) return true;
  const waitKind = (task.wait_kind || '').trim();
  return waitKind !== '' && (task.supervision_state || '').trim() !== 'needs_user';
}

/**
 * Whether the dock shows this pipeline. The server's visible_in_dock is authoritative; closed, cancelled,
 * superseded and completed tasks never show. An older manager falls back to its effective state and the task's
 * own closure clocks, keeping only a real failed start that closed on launch.
 */
export function rolePipelineVisibleInDock(
  summary: RolePipelineSummaryView | undefined,
  task: RolePipelineTaskFacts
): boolean {
  if (!summary) return false;
  if ((task.cancelled_at || '').trim() !== '') return false;
  if (task.failed_start_superseded === true) return false;
  const phase = (task.phase || '').trim();
  if (phase === 'done' || phase === 'cancelled') return false;
  const state = rolePipelineEffectiveState(summary);
  if ((task.done_at || '').trim() !== '' && state !== 'failed') return false;
  if (!rolePipelineIsOpenEffectiveState(state)) return false;
  if (typeof summary.visible_in_dock === 'boolean') return summary.visible_in_dock;
  return true;
}

/** Whether this pipeline belongs in the owner's "needs you" count. */
export function rolePipelineNeedsOwner(
  summary: RolePipelineSummaryView | undefined,
  task: RolePipelineTaskFacts,
  stopped?: RolePipelineStopReason
): boolean {
  if (!summary || !rolePipelineVisibleInDock(summary, task)) return false;
  if (rolePipelineAttention(summary, stopped) !== 'owner_action_required') return false;
  if (rolePipelineParked(task)) return false;
  if (!summary.attention_state && typeof summary.owner_action_required !== 'boolean' &&
    rolePipelineEffectiveState(summary) === 'needs_user' && (task.supervision_state || '').trim() === 'needs_user') {
    const reviewAt = (task.decision_review_at || '').trim();
    const dismissal = (task.decision_dismissal_id || '').trim();
    if (dismissal) {
      const latest = (task.supervision_last_review_at || '').trim() || reviewAt;
      if (reviewAt === latest) return false;
    }
    const askAt = (task.ask_asked_at || '').trim();
    const round = askAt || reviewAt;
    const laterRound = (task.decision_later_round_at || '').trim();
    const serverDeferred = !dismissal && !!laterRound && laterRound === round;
    if (task.decision_deferred === true || serverDeferred) return false;
  }
  return true;
}

/** Whether the pipeline is handled automatically (Persona, a stage Agent or the supervisor), not by the owner. */
export function rolePipelineAutoProcessing(
  summary: RolePipelineSummaryView | undefined,
  task: RolePipelineTaskFacts,
  stopped?: RolePipelineStopReason
): boolean {
  return !!summary && rolePipelineVisibleInDock(summary, task) &&
    rolePipelineAttention(summary, stopped) === 'auto_processing';
}

/** Urgency order: stopped/needs-owner > rework > running > pending_review > other active > parked > terminal. */
export function rolePipelineUrgencyRank(
  summary: RolePipelineSummaryView | undefined,
  task: RolePipelineTaskFacts,
  stopped?: RolePipelineStopReason
): number {
  const attention = rolePipelineAttention(summary, stopped);
  if (attention === 'terminal') return 7;
  const state = rolePipelineEffectiveState(summary);
  if (state === 'task_waiting' || state === 'closed') return 7;
  if (rolePipelineParked(task)) return 6;
  if (attention === 'owner_action_required') {
    return stopped === 'interrupted' || stopped === 'failed' ? 0 : 1;
  }
  if (state === 'rework') return 2;
  if (state === 'running') return 3;
  if (state === 'pending_review') return 4;
  return 5;
}

/** Hot swap is offered only while the effective state accepts it; task_waiting and closed refuse it. */
export function rolePipelineCanHotSwap(
  summary: RolePipelineSummaryView | undefined,
  stopped?: RolePipelineStopReason
): boolean {
  if (!summary) return false;
  const state = rolePipelineEffectiveState(summary);
  if (state === 'task_waiting' || state === 'closed') return false;
  const storedActive = summary.state === 'ready' || summary.state === 'running' || summary.state === 'rework';
  const eligible = state === 'ready' || state === 'running' || state === 'rework' || (!!stopped && storedActive);
  if (!eligible) return false;
  const stage = summary.stages[Math.min(Math.max(summary.current, 0), Math.max(summary.stages.length - 1, 0))];
  return !stage || !stage.verify_seats || stage.verify_seats.length === 0;
}

export function rolePipelineCanCancel(summary: RolePipelineSummaryView | undefined): boolean {
  if (!summary) return false;
  const state = rolePipelineEffectiveState(summary);
  return state !== 'pending_review' && state !== 'completed' && state !== 'cancelled' &&
    state !== 'task_waiting' && state !== 'closed';
}

export function rolePipelineCanResume(summary: RolePipelineSummaryView | undefined): boolean {
  if (!summary) return false;
  return rolePipelineEffectiveState(summary) === 'blocked' && summary.suggested_actions.length === 0;
}

export function rolePipelineResumeLabelKey(summary: RolePipelineSummaryView): string {
  const stage = summary.stages[Math.min(Math.max(summary.current, 0), Math.max(summary.stages.length - 1, 0))];
  const verdict = !!stage && (stage.kind === 'review' || stage.kind === 'verify');
  return verdict && summary.rework_rounds >= summary.max_rework_rounds
    ? 'role_pipeline_resume_rework'
    : 'role_pipeline_resume_stage';
}

export interface RolePipelineAttentionLineView {
  readonly attention: RolePipelineAttentionValue;
  readonly wordKey: string;
  readonly handlerKey: string;
  readonly handlerRole: string;
  readonly retryKey: string;
  readonly retryCount: number;
  readonly retryMax: number;
  readonly step: number;
  readonly total: number;
  readonly show: boolean;
}

function rolePipelineHandle(role: string): string {
  const clean = (role || '').trim();
  if (!clean) return '';
  return clean.startsWith('@') ? clean : '@' + clean;
}

/** The server-recommended attention category and current handler/progress line shared by pipeline surfaces. */
export function rolePipelineAttentionLine(
  summary: RolePipelineSummaryView,
  stopped?: RolePipelineStopReason
): RolePipelineAttentionLineView {
  const attention = rolePipelineAttention(summary, stopped);
  const wordKey = attention === 'owner_action_required'
    ? 'role_pipeline_attention_needs_owner'
    : attention === 'auto_processing'
      ? 'role_pipeline_attention_auto'
      : '';
  const handler = summary.handler;
  let handlerKey = '';
  let handlerRole = '';
  if (handler) {
    if (handler.kind === 'stage_agent') {
      if (handler.role) {
        handlerKey = 'role_pipeline_handler_stage_agent';
        handlerRole = rolePipelineHandle(handler.role);
      } else {
        handlerKey = 'role_pipeline_handler_stage_agent_plain';
      }
    } else if (handler.kind === 'supervisor') {
      handlerKey = 'role_pipeline_handler_supervisor';
    } else if (handler.kind === 'external_wait') {
      handlerKey = 'role_pipeline_handler_external_wait';
    } else if (handler.kind === 'owner') {
      handlerKey = 'role_pipeline_handler_owner';
    }
  }
  if (!handlerKey) {
    if (attention === 'owner_action_required') {
      handlerKey = 'role_pipeline_handler_owner';
    } else {
      const stage = summary.stages[Math.min(Math.max(summary.current, 0), Math.max(summary.stages.length - 1, 0))];
      if (stage && stage.role) {
        handlerKey = 'role_pipeline_handler_stage_agent';
        handlerRole = rolePipelineHandle(stage.role);
      } else {
        handlerKey = 'role_pipeline_handler_stage_agent_plain';
      }
    }
  }
  const retryKey = handler && handler.max_retries > 0 ? 'role_pipeline_handler_retry' : '';
  const total = summary.total || summary.stages.length;
  const step = Math.min(Math.max(total, 1), Math.max(1, summary.current + 1));
  return {
    attention,
    wordKey,
    handlerKey,
    handlerRole,
    retryKey,
    retryCount: handler ? handler.retry_count : 0,
    retryMax: handler ? handler.max_retries : 0,
    step,
    total,
    show: attention !== 'terminal'
  };
}

export const ROLE_PIPELINE_RECOVERY_ACTION_LIST: readonly string[] = [
  'retry_stage',
  'retry_start',
  'nudge_receipt',
  'unblock',
  'skip_review',
  'handoff_supervisor',
  'archive'
];

/** The recovery action a control may send: `skip_review` is gated behind an explicit confirmation. */
export function rolePipelineRecoveryActionAfterConfirmation(action: string, confirmed: boolean): string {
  if (action === 'skip_review' && !confirmed) return '';
  return action;
}

export function rolePipelineSuggestedActions(summary: RolePipelineSummaryView | undefined): string[] {
  if (!summary) return [];
  return summary.suggested_actions.filter((action: string): boolean => ROLE_PIPELINE_RECOVERY_ACTION_LIST.includes(action));
}

export function rolePipelineRecoveryLabelKey(action: string): string {
  switch (action) {
    case 'retry_stage': return 'role_pipeline_recovery_retry_stage';
    case 'retry_start': return 'role_pipeline_recovery_retry_start';
    case 'nudge_receipt': return 'role_pipeline_recovery_nudge_receipt';
    case 'unblock': return 'role_pipeline_recovery_unblock';
    case 'skip_review': return 'role_pipeline_recovery_skip_review';
    case 'handoff_supervisor': return 'role_pipeline_recovery_handoff_supervisor';
    case 'archive': return 'role_pipeline_recovery_archive';
    default: return '';
  }
}

/** Friendly recovery refusal copy: never the raw internal error. A conflict or stale revision also refreshes. */
export function rolePipelineRecoveryErrorKey(status: number | undefined): { key: string; refresh: boolean } {
  if (status === 409) return { key: 'role_pipeline_recovery_err_refresh', refresh: true };
  if (status === 400 || status === 403 || status === 404 || status === 405) {
    return { key: 'role_pipeline_recovery_err_not_allowed', refresh: true };
  }
  return { key: 'role_pipeline_recovery_err_failed', refresh: false };
}

/** Plain-language reason shown on the main row; raw evidence never appears here. */
export function rolePipelinePrimaryReason(summary: RolePipelineSummaryView | undefined): string {
  return (summary?.human_reason || '').trim();
}

/** Raw diagnostics for the folded technical-details view: technical_detail plus legacy evidence fields. */
export function rolePipelineTechnicalDetail(summary: RolePipelineSummaryView | undefined): string {
  if (!summary) return '';
  const parts: string[] = [];
  const detail = (summary.technical_detail || '').trim();
  if (detail) parts.push(detail);
  const head = (summary.last_head || '').trim();
  if (head) parts.push('last_head=' + head);
  const artifact = (summary.last_artifact || '').trim();
  if (artifact) parts.push('last_artifact=' + artifact);
  const finding = (summary.last_finding || '').trim();
  if (finding) parts.push('last_finding=' + finding);
  return parts.join('\n');
}

/** The stored state label key, preferring the server effective state when present. */
export function rolePipelineStateLabelKey(
  summary: RolePipelineSummaryView | undefined,
  stopped?: RolePipelineStopReason
): string {
  if (stopped) return rolePipelineStateKey(stopped);
  return rolePipelineStateKey(rolePipelineEffectiveState(summary));
}

export function rolePipelineSeatStateKey(state: string): string {
  switch (state) {
    case 'pending': return 'workflow_seat_pending';
    case 'running': return 'workflow_seat_running';
    case 'passed': return 'workflow_seat_passed';
    case 'changes': return 'workflow_seat_changes';
    case 'failed': return 'workflow_seat_failed';
    default: return 'workflow_stage_unknown';
  }
}

export function rolePipelineStageKindKey(kind: string): string {
  switch (kind) {
    case 'investigate': return 'workflow_kind_investigate';
    case 'design': return 'workflow_kind_design';
    case 'implement': return 'workflow_kind_implement';
    case 'verify': return 'workflow_kind_verify';
    case 'review': return 'workflow_kind_review';
    case 'custom': return 'workflow_kind_custom';
    default: return 'workflow_stage_unknown';
  }
}

export function rolePipelineStateKey(state: string): string {
  switch (state) {
    case 'ready': return 'workflow_state_ready';
    case 'running': return 'workflow_state_running';
    case 'rework': return 'workflow_state_rework';
    case 'pending_review': return 'workflow_state_pending_review';
    case 'completed': return 'workflow_state_completed';
    case 'needs_user': return 'workflow_state_needs_user';
    case 'cancelled': return 'workflow_state_cancelled';
    case 'blocked': return 'workflow_state_blocked';
    case 'receipt_missing': return 'workflow_state_receipt_missing';
    case 'interrupted': return 'workflow_state_interrupted';
    case 'usage_limit': return 'workflow_state_usage_limit';
    case 'failed': return 'workflow_state_failed';
    case 'task_waiting': return 'workflow_state_task_waiting';
    case 'closed': return 'workflow_state_closed';
    default: return 'workflow_stage_unknown';
  }
}

export function rolePipelineReceiptVerdictKey(attempt: RolePipelineAttempt): string {
  if (!attempt.accepted) return 'workflow_receipt_refused';
  if (attempt.kind === 'blocked') return 'workflow_status_blocked';
  if (attempt.verdict === 'changes') return 'workflow_receipt_changes';
  if (attempt.verdict === 'pass') return 'workflow_receipt_pass';
  return 'workflow_receipt_received';
}

export function computeParallelGroupProgress(stage: RolePipelineStage): RolePipelineGroupProgress | undefined {
  const seats = stage.verify_seats;
  if (!seats || seats.length === 0 || seats.length > 4) return undefined;
  const head = seats[0].head;
  if (!head) return undefined;
  if (stage.parallel_roles.length > 0 && stage.parallel_roles.length !== seats.length) return undefined;
  const seenRoles = new Set<string>();
  let ended = 0;
  for (const s of seats) {
    if (s.head !== head) return undefined;
    if (stage.parallel_roles.length > 0 && !stage.parallel_roles.includes(s.role)) return undefined;
    if (!ROLE_PIPELINE_SEAT_STATE_LIST.includes(s.state)) return undefined;
    if (seenRoles.has(s.role)) return undefined;
    seenRoles.add(s.role);
    if (s.state === 'passed' || s.state === 'failed' || s.state === 'changes') ended++;
  }
  return { ended, total: seats.length, head, shortHead: shortCommitHead(head) };
}

function seatTone(state: string): RolePipelineWorkflowTone {
  if (state === 'passed') return 'teal';
  if (state === 'changes') return 'needs';
  if (state === 'failed') return 'danger';
  if (state === 'running') return 'working';
  return 'neutral';
}

export function buildRolePipelineWorkflowRows(
  pipeline: RolePipelineDocument,
  summary: RolePipelineSummaryView | undefined,
  stopState?: RolePipelineStopReason,
  effectiveState?: string
): RolePipelineWorkflowRow[] {
  const matched = matchingRolePipelineSummary(pipeline, summary);
  const state = effectiveState || pipeline.state;
  const rows: RolePipelineWorkflowRow[] = [];

  for (let index = 0; index < pipeline.stages.length; index++) {
    const stage = pipeline.stages[index];
    const projection = matched ? matched.stages[index] : undefined;
    const isCurrent = index === pipeline.current;
    const seats = stage.verify_seats.slice(0, 4);
    const parallel = seats.length > 1;
    const who = !parallel ? (stage.personal_agent?.name || stage.role) : '';
    const titleKey = parallel
      ? (stage.kind === 'review' ? 'workflow_review_summary' : 'workflow_verify_summary')
      : rolePipelineStageKindKey(stage.kind);

    let statusKey = '';
    let tone: RolePipelineWorkflowTone = 'neutral';
    if (isCurrent && stopState) {
      statusKey = stopState === 'interrupted'
        ? 'core_tasks_phase_interrupted'
        : stopState === 'usage_limit'
          ? 'core_tasks_wait_usage_limit'
          : stopState === 'receipt_missing'
            ? 'workflow_state_receipt_missing'
            : 'failed';
      tone = stopState === 'usage_limit' || stopState === 'receipt_missing' ? 'needs' : 'danger';
    } else if (isCurrent && (state === 'needs_user' || state === 'blocked' || pipeline.personal_turn?.waiting)) {
      statusKey = state === 'blocked' ? 'workflow_state_blocked' : 'workflow_awaiting_agent';
      tone = 'needs';
    } else if (isCurrent && (state === 'running' || state === 'ready' || state === 'rework')) {
      statusKey = rolePipelineStateKey(state);
      tone = state === 'rework' ? 'needs' : 'working';
    } else if (projection?.sent_back) {
      statusKey = 'workflow_seat_changes';
      tone = 'needs';
    } else if (matched && projection?.done && canShowPipelineStageDone(matched, index)) {
      statusKey = 'workflow_state_completed';
      tone = 'teal';
    } else if (isCurrent && (state === 'cancelled' || state === 'closed' || state === 'task_waiting')) {
      statusKey = rolePipelineStateKey(state);
      tone = 'neutral';
    }

    if (parallel) {
      for (const seat of seats) {
        rows.push({
          rowKey: stage.id + '::' + seat.role,
          index,
          stage,
          seat,
          parallel: false,
          titleKey: '',
          roleTitle: seat.role,
          who: '',
          statusKey: rolePipelineSeatStateKey(seat.state),
          tone: seatTone(seat.state)
        });
      }
    }

    rows.push({
      rowKey: stage.id,
      index,
      stage,
      parallel,
      titleKey,
      roleTitle: '',
      who,
      statusKey,
      tone
    });
  }

  return rows;
}

export function projectRolePipelineRowDetail(
  row: RolePipelineWorkflowRow,
  pipeline: RolePipelineDocument
): RolePipelineRowDetailProjection {
  const seat = row.seat;
  const stage = row.stage;
  const index = row.index;

  const receipts: RolePipelineAttempt[] = [];
  for (let i = pipeline.attempts.length - 1; i >= 0; i--) {
    const a = pipeline.attempts[i];
    if (a.stage_index === index && (!seat || a.role === seat.role)) {
      receipts.push(a);
    }
  }

  const candidate = !row.parallel && !seat && receipts.length > 0 && receipts[0].role === stage.role
    ? receipts[0]
    : undefined;
  const latestAttempt = candidate && (
    candidate.round === pipeline.rework_rounds + 1 ||
    (
      index < pipeline.current &&
      candidate.round <= pipeline.rework_rounds &&
      pipeline.reworks.length === pipeline.rework_rounds &&
      pipeline.reworks.every((r: RolePipelineRework): boolean => r.round < candidate.round || r.to_stage > index)
    )
  )
    ? candidate
    : undefined;

  const priorAttempts = latestAttempt ? receipts.slice(1) : receipts;

  const reworkPackets: RolePipelineRework[] = [];
  if (row.parallel) {
    for (let i = pipeline.reworks.length - 1; i >= 0; i--) {
      if (pipeline.reworks[i].from_stage === index) reworkPackets.push(pipeline.reworks[i]);
    }
  }

  const fallbackHead = !latestAttempt && receipts.length === 0 && pipeline.rework_rounds === 0 && index < pipeline.stage_heads.length
    ? pipeline.stage_heads[index]
    : '';
  const deliveryUnconfirmed = index === pipeline.current && !!pipeline.personal_turn?.id && !pipeline.personal_turn.session_key;

  let sessionMachineId = '';
  let sessionId = '';
  if (!row.parallel && !stage.personal_agent) {
    if (seat && seat.machine_id && seat.session_id) {
      sessionMachineId = seat.machine_id;
      sessionId = seat.session_id;
    } else {
      for (let i = pipeline.stage_sessions.length - 1; i >= 0; i--) {
        const s = pipeline.stage_sessions[i];
        if (s.stage_index === index && s.machine_id && s.session_id) {
          sessionMachineId = s.machine_id;
          sessionId = s.session_id;
          break;
        }
      }
    }
  }

  return {
    latestAttempt,
    priorAttempts,
    reworkPackets,
    fallbackHead,
    deliveryUnconfirmed,
    sessionMachineId,
    sessionId
  };
}
