// The pure role-pipeline attention and visibility rules shared by the task tray, the pipeline dock and the needs-you
// counts. Kept in lib so the headless tray projections can read the same rule the dock draws.
import { requestHome, requestHomeMachine } from "./child-sessions";
import { decisionDismissed } from "./supervision";
import type { RolePipelineAttentionState, RolePipelineEffectiveState, RolePipelineState, RolePipelineSummary } from "./task-core-wire";
import { hubNeedsYouSection, ownerDeliveryApproval, recheckDecision } from "./todo-triage";
import { activeDecisionLater, heldForBriefing, isClosedForHistory, openAsk, type Todo } from "./todos";
import type { Interaction } from "./types";

export type EffectiveSource = RolePipelineState | Pick<RolePipelineSummary, "state" | "effective_state"> | undefined;

/** The server's effective state for a summary, or the raw state for an older manager that omits it. */
export function rolePipelineEffectiveState(source: EffectiveSource): RolePipelineEffectiveState | undefined {
  if (!source) return undefined;
  return typeof source === "string" ? source : source.effective_state ?? source.state;
}

/** True while the pipeline is an open collaboration run for conversation/dock/tray filters: everything except the
 *  settled states (completed, cancelled, task_waiting, closed). */
export function isOpenPipelineState(state: RolePipelineEffectiveState | RolePipelineState | undefined): boolean {
  return state !== undefined && state !== "completed" && state !== "cancelled" && state !== "task_waiting" && state !== "closed";
}

export type AttentionSource = Pick<RolePipelineSummary, "state" | "effective_state" | "attention_state" | "owner_action_required">;
export type DockTodoAgent = {
  machine_id: string;
  session_id: string;
  released_at?: string | null;
};

export type DockTodo = {
  id: string;
  agents?: readonly DockTodoAgent[];
  done_at?: string | null;
  cancelled_at?: string | null;
  phase?: string;
  failed_start_superseded?: boolean;
  origin?: string;
  effective_direction_id?: string;
  direction_id?: string;
  conversation_id?: string;
  quiet?: boolean;
  needs?: { kind?: string; since?: string } | null;
  freshness?: string;
  delivery?: { state?: string; gate?: string; unblock?: string; at?: string } | null;
  ask?: { asked_at?: string; outcome?: string; verdict?: string; for_briefing?: boolean } | null;
  ask_pending?: boolean;
  decision_review?: { review_at?: string; dismissal_id?: string } | null;
  decision_later?: { round_at?: string; later_until?: string } | null;
  supervision?: { supervisor?: string; state?: string; parked?: unknown; reviews?: { at?: string }[] } | null;
  view?: { section?: string; reason?: string; phase?: string; can_wait?: boolean; asks?: readonly { kind?: string; home?: string; id?: string; interaction?: string }[]; steps?: unknown } | null;
  wait?: unknown;
  role_pipeline?: RolePipelineSummary;
};

/** Whether the dock shows this pipeline. The server's visible_in_dock is authoritative; closed, cancelled,
 *  superseded and completed tasks never show. An older manager falls back to its effective state and the task's own
 *  closure clocks, keeping only a real failed start that closed on launch. */
export function rolePipelineVisibleInDock(todo: DockTodo): boolean {
  const summary = todo.role_pipeline;
  if (!summary) return false;
  if (todo.cancelled_at || todo.failed_start_superseded === true || todo.phase === "done" || todo.phase === "cancelled") return false;
  const state = rolePipelineEffectiveState(summary);
  // A closed task never lingers, even if a stale summary still says it is visible; only a real failed start that
  // closed on launch (the manager set done_at alone) stays visible.
  if (todo.done_at && state !== "failed") return false;
  if (typeof summary.visible_in_dock === "boolean") return summary.visible_in_dock;
  return isOpenPipelineState(state);
}

/** The conversation-task membership shared by the tray, the dock and the task lists: the server attribution fields
 *  first (origin, supervisor, direction), then the conversation's own plans, task cards and feed for an older Hub.
 *  The main conversation watches every task. */
export function rolePipelineInConversation(
  todo: Pick<DockTodo, "id" | "origin" | "effective_direction_id" | "direction_id" | "supervision">,
  conversation: string,
  isMain: boolean,
  handedOut?: ReadonlySet<string>,
): boolean {
  if (isMain) return true;
  if (!conversation) return false;
  // A task handed to another supervisor belongs to that supervisor, not to its origin or direction (#34324).
  const supervisor = todo.supervision?.supervisor?.trim();
  if (supervisor) return supervisor === conversation || Boolean(handedOut?.has(todo.id));
  return todo.origin === conversation ||
    todo.effective_direction_id === conversation ||
    todo.direction_id === conversation ||
    Boolean(handedOut?.has(todo.id));
}

const settledState = (state: RolePipelineEffectiveState | undefined): boolean =>
  state === undefined || state === "completed" || state === "cancelled" || state === "closed" || state === "task_waiting";

/** The single authoritative attention category of a pipeline summary. Newer managers project attention_state and
 *  owner_action_required; an older manager falls back to the same rules from effective_state. */
export function rolePipelineAttention(source: AttentionSource | undefined): RolePipelineAttentionState {
  if (!source) return "terminal";
  if (source.attention_state) return source.attention_state;
  const state = rolePipelineEffectiveState(source);
  if (settledState(state)) return "terminal";
  if (typeof source.owner_action_required === "boolean") {
    return source.owner_action_required ? "owner_action_required" : "auto_processing";
  }
  // Older managers omit attention_state: needs_user, blocked, failed and interrupted ask for the owner; ready,
  // running, rework, pending_review, receipt_missing, usage_limit and task_waiting are handled automatically.
  return state === "needs_user" || state === "blocked" || state === "failed" || state === "interrupted"
    ? "owner_action_required" : "auto_processing";
}

/** A parked or externally waiting pipeline is handled outside the dock's "needs you" count. */
export function rolePipelineParked(todo: Pick<DockTodo, "supervision" | "view" | "wait">): boolean {
  if (todo.supervision?.state === "parked" || Boolean(todo.supervision?.parked)) return true;
  if (todo.view?.section === "can_wait") return true;
  return todo.wait != null && todo.supervision?.state !== "needs_user";
}

/** Whether this pipeline belongs in the owner's "needs you" count: visible in the dock, the server (or an older
 *  manager's state) says owner action is required, and it is not parked outside the owner's action. */
export function rolePipelineNeedsOwner(todo: DockTodo): boolean {
  const summary = todo.role_pipeline;
  if (!summary || !rolePipelineVisibleInDock(todo)) return false;
  if (rolePipelineAttention(summary) !== "owner_action_required") return false;
  if (rolePipelineParked(todo)) return false;
  // Older managers did not fold a supervisor's own needs_user round into the task's phase; a dismissed or deferred
  // supervisor round is not the owner's action. Newer managers project the authoritative attention_state instead.
  if (!summary.attention_state && typeof summary.owner_action_required !== "boolean" &&
    rolePipelineEffectiveState(summary) === "needs_user" && todo.supervision?.state === "needs_user") {
    const dismissed = !!todo.decision_review?.dismissal_id &&
      todo.decision_review.review_at === (todo.supervision.reviews?.at(-1)?.at || todo.decision_review.review_at);
    const round = todo.ask?.asked_at ?? todo.decision_review?.review_at;
    const deferred = !todo.decision_review?.dismissal_id && !!todo.decision_later?.round_at && todo.decision_later.round_at === round;
    if (dismissed || deferred) return false;
  }
  return true;
}

/** Whether the pipeline is handled automatically (Persona, a stage Agent or the supervisor), not by the owner. */
export function rolePipelineAutoProcessing(todo: DockTodo): boolean {
  const summary = todo.role_pipeline;
  return Boolean(summary) && rolePipelineVisibleInDock(todo) && rolePipelineAttention(summary) === "auto_processing";
}

/** Whether the cardless pipeline has its own conversation home (origin, direction or supervisor). A pipeline with a
 *  home counts on that scope's surface; the dock is a non-additive view of the same slot (U8-PIPELINE-ONCE). */
export function rolePipelineHasScopeHome(todo: Pick<DockTodo, "origin" | "effective_direction_id" | "direction_id" | "conversation_id" | "supervision">): boolean {
  return Boolean(todo.origin?.trim() || todo.effective_direction_id?.trim() || todo.direction_id?.trim() ||
    todo.conversation_id?.trim() || todo.supervision?.supervisor?.trim());
}

/** Whether a live direct ask/card belongs to one of this pipeline's active Agents. The caller supplies the direct
 *  card predicate so this headless rule shares the tray's exact definition without importing the tray module. */
export function rolePipelineHasLiveDirectAsk(
  todo: Pick<DockTodo, "agents">,
  interactions: readonly Interaction[],
  isDirect: (ix: Interaction) => boolean,
): boolean {
  const agents = (todo.agents ?? []).filter((agent) => !agent.released_at);
  if (!agents.length) return false;
  return interactions.some((ix) => {
    if (!isDirect(ix)) return false;
    const homeMachine = requestHomeMachine(ix);
    const homeSession = requestHome(ix);
    return agents.some((agent) =>
      (agent.machine_id === ix.machine_id && agent.session_id === ix.session_id) ||
      (agent.machine_id === homeMachine && agent.session_id === homeSession));
  });
}

/** Whether the task itself carries a task-level tray request already owned by the tray: an owner delivery approval,
 *  or an active, un-suppressed needs-you projection (a Core `needs_you` phase/view, or a decision ask when the hub
 *  sent no readable section). Hidden decisions (quiet, briefing-held, closed, dismissed, deferred or recheck) are not
 *  counted on the tray and stay out of this rule. */
export function rolePipelineHasTrayTaskRequest(todo: DockTodo): boolean {
  const task = todo as unknown as Todo;
  if (ownerDeliveryApproval(task)) return true;
  if (todo.quiet || heldForBriefing(task) || isClosedForHistory(task) || decisionDismissed(task) ||
    activeDecisionLater(task) || recheckDecision(task)) return false;
  const section = hubNeedsYouSection(task);
  return section === true || (section === undefined && openAsk(task)?.outcome === "decide");
}

/** Whether the pipeline dock owns the owner-attention count: only a cardless owner-action pipeline with no scope
 *  surface home (slot == dock), no live direct ask/card already counted on the chat tray, and no task-level tray
 *  request. A scope-homed, live-asked or task-projected pipeline is counted on its owning surface and the dock shows
 *  it as a view, never an additive count. */
export function rolePipelineDockOwnsCount(todo: DockTodo, hasLiveAsk = false): boolean {
  return rolePipelineNeedsOwner(todo) && !rolePipelineHasScopeHome(todo) && !hasLiveAsk && !rolePipelineHasTrayTaskRequest(todo);
}
