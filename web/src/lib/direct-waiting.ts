import { decisionDismissed, reviewState } from "./supervision";
import { decisionLaterKey, directUserInteraction, hasOwnWait, openSupervisorNeedsUser, taskAwaitsDecision, type NeedsYouItem } from "./assistant-entries";
import { decisionKey } from "./decision-pager";
import { activeDecisionLater, coreAgentAsks, heldForBriefing, isClosedForHistory, openAsk } from "./todos";
import { hubNeedsYou, hubNeedsYouSection, ownerDeliveryApproval } from "./todo-triage";
import { rolePipelineDockOwnsCount, rolePipelineNeedsOwner } from "./role-pipeline-attention";
import type { Interaction } from "./types";

export { directUserInteraction };

/** Pending cards shown inside a task row whose hub view places it in Needs you. Cards still held by a supervisor
 *  (`delegating`) never show; non-delegating terminal dialogs, permissions and plans stay visible when the hub says
 *  an agent of this task asks (`agent_asks`, or names the card in `view.asks`) so the owner can respond in place.
 *  A Core row has no legacy view: its `needs.kind` names the ask, and a quiet task keeps its unescalated Agent cards
 *  with its supervisor (D19). */
function hubTaskInteraction(todo: Extract<NeedsYouItem, { kind: "task" }>["todo"], ix: Interaction): boolean {
  if (ix.delegating) return false;
  if (directUserInteraction(ix)) return true;
  if (todo.quiet) return false;
  const v = todo.view;
  if (v) return v.section === "needs_you" && (v.reason === "agent_asks" || Boolean(v.asks?.some((a) => a.interaction === ix.id)));
  return hubNeedsYouSection(todo) === true && coreAgentAsks(todo);
}

/** The explicit request fallback for rows without a readable hub projection. */
function ownerDecision(item: Extract<NeedsYouItem, { kind: "task" }>, ownerActionDeferred: boolean): boolean {
  const todo = item.todo;
  if (todo.done_at || item.status === "failed" || ownerActionDeferred) return false;
  // A supplied but unreadable projection can leave an open task with the default not_started status.
  if (item.status === "not_started" && !todo.view && todo.phase === undefined && !openSupervisorNeedsUser(todo)) return false;
  const review = reviewState(todo);
  const ask = openAsk(todo);
  if (review === "user_check") {
    return Boolean(ask && (ask.questions?.length || ask.outcome === "decide" || ask.outcome === "cannot"));
  }
  if (ask && (ask.questions?.length || ask.outcome === "decide" || !ask.outcome || ask.why_owner)) return true;
  return review === "needs_user";
}

/** The one projection behind both the Needs-you number and the rows that number opens. */
export function directUserWaiting(items: NeedsYouItem[], deferred: Record<string, unknown> = {}): NeedsYouItem[] {
  const out: NeedsYouItem[] = [];
  for (const item of items) {
    // A plan waiting for Start is the owner's decision (one is carded only when it needs the owner); a message draft
    // still needs its owner's explicit Send authorization.
    if (item.kind === "plan") { out.push(item); continue; }
    if (item.kind === "message") { out.push(item); continue; }
    if (item.kind === "task") {
      if (isClosedForHistory(item.todo)) continue;
      const delivery = !item.approvalElsewhere && item.status !== "failed" && ownerDeliveryApproval(item.todo);
      const briefing = heldForBriefing(item.todo);
      const hub = hubNeedsYou(item.todo, () => false);
      // assistantEntries already selects the explicit review asks that belong in this tray.
      const ownerActionDeferred = Boolean(decisionDismissed(item.todo) || activeDecisionLater(item.todo) || deferred[decisionLaterKey(item.todo)]);
      const quietOwnerDecision = !ownerActionDeferred && (
        reviewState(item.todo) === "user_check" ||
        openSupervisorNeedsUser(item.todo) ||
        taskAwaitsDecision(item.todo) ||
        item.todo.view?.reason === "owner_decides"
      );
      const quietOwnerAsk = Boolean(item.todo.quiet && hubNeedsYouSection(item.todo) === true && quietOwnerDecision);
      // A cardless role_pipeline owner action is one owner request on its scope surface (U8-CONSERVATION); the dock
      // owns only a pipeline with no scope home, and a live card already represents the same task once.
      const pipelineOwner = !item.approvalElsewhere && !briefing && !item.todo.quiet && !ownerActionDeferred &&
        rolePipelineNeedsOwner(item.todo) && !rolePipelineDockOwnsCount(item.todo, item.asks.some(directUserInteraction));
      const projectedWait = !item.approvalElsewhere && !briefing && (hub === true || quietOwnerAsk || pipelineOwner);
      const allowsLiveCard = hub !== undefined || (item.status !== "failed" &&
        (item.status !== "not_started" || item.todo.view !== undefined || item.todo.phase !== undefined || openSupervisorNeedsUser(item.todo)));
      // During a briefing hold only live direct cards count. Apply this after filtering routine permissions.
      const asks = !allowsLiveCard ? [] : projectedWait
        ? item.asks.filter((ix) => hubTaskInteraction(item.todo, ix))
        : item.asks.filter(directUserInteraction);
      const steps = item.steps && directUserWaiting(item.steps, deferred).filter((step) => step.kind === "task");
      const ownWait = delivery || (projectedWait && (!steps || hasOwnWait({ ...item, asks }) || (pipelineOwner && !asks.length))) ||
        (!item.approvalElsewhere && !briefing && hub === undefined && ownerDecision(item, ownerActionDeferred));
      if (steps?.length || ownWait || asks.length) {
        out.push({ ...item, asks, ...(steps && { steps }), ...(ownerActionDeferred && { decisionDeferred: true }) });
      }
      continue;
    }
    // A sessionless owner card follows the same asks projection as other owner decisions (D20).
    const asks = item.kind === "agent" && item.session.assistant === true
      ? item.asks.filter((ix) => !ix.delegating)
      : item.asks.filter(directUserInteraction);
    if (asks.length) out.push({ ...item, asks });
  }
  return out;
}

export function waitingAsks(item: NeedsYouItem): Interaction[] {
  if (item.kind === "task" && item.steps?.length) return [...item.asks, ...item.steps.flatMap(waitingAsks)];
  return "asks" in item ? item.asks : [];
}

/** A mirror locates a different card in chat but represents the same request in a count. */
function requestKey(ix: Interaction): string {
  return JSON.stringify([ix.manager ?? "", ix.mirror_of || ix.id]);
}

export function projectDirectWaiting(items: readonly NeedsYouItem[], ownAsks: readonly Interaction[]) {
  const cards = items.flatMap(waitingAsks);
  const listed = new Set(cards.map(decisionKey));
  const unlisted = ownAsks.filter((ix) => directUserInteraction(ix) && !listed.has(decisionKey(ix)));
  const requests = new Set(cards.map(requestKey));
  const ownRows = unlisted.filter((ix) => {
    const key = requestKey(ix);
    if (requests.has(key)) return false;
    requests.add(key);
    return true;
  });
  return { ownAsks: ownRows, count: items.length + ownRows.length };
}

export function directWaitingCount(items: readonly NeedsYouItem[], ownAsks: readonly Interaction[]): number {
  return projectDirectWaiting(items, ownAsks).count;
}

let requested = "";

/** A sidebar click survives navigation: the main chat consumes this when its existing action bar mounts. */
export function requestDirectWaiting(conversation: string): void {
  requested = conversation;
  window.dispatchEvent(new CustomEvent("persona:task-pending", { detail: conversation }));
}

export function takeDirectWaitingRequest(conversation: string): boolean {
  if (requested !== conversation) return false;
  requested = "";
  return true;
}

