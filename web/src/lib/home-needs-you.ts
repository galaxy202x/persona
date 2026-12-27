import { isObject } from "./is-object";
import { sameManager } from "./manager-choice";
import { decisionDismissed, reviewState } from "./supervision";
import { byTime } from "./times";
import { activeDecisionLater, isCancelled, openAsk, type Todo } from "./todos";
import { hubNeedsYouSection, ownerDeliveryApproval } from "./todo-triage";
import { answerableDecisionAsk } from "./todo-blockers";
import type { Interaction } from "./types";

/** Resolve evidence through the hub's projected ask ID, within the to-do's manager. */
export function linkedDecisionEvidence(todo: Todo, interactions: readonly Interaction[]) {
  return (todo.view?.asks ?? []).flatMap((ask) => {
    if (!ask.interaction) return [];
    const interaction = interactions.find((ix) => ix.kind === "question" && ix.id === ask.interaction && sameManager(ix.manager, todo.manager));
    const raw = interaction?.context_view;
    if (!isObject(raw) || typeof raw.fallback !== "string" || !raw.fallback.trim()) return [];
    return [{ id: ask.id, label: ask.text || interaction?.questions?.[0]?.question, raw }];
  });
}

/** Open cross-direction to-do decisions waiting on the owner (`needs_user` / decide / cannot), longest waiting first. */
export function homeNeedsYouDecisions(todos: readonly Todo[], interactions: readonly Interaction[] = []): Todo[] {
  const decisions = todos
    .filter((t) => {
      if (t.done_at || isCancelled(t) || decisionDismissed(t)) return false;
      const a = openAsk(t);
      const ok = reviewState(t) === "needs_user" || a?.outcome === "decide" || a?.outcome === "cannot";
      const v = t.view;
      if (!v) return ok;
      if (v.section !== "needs_you") return false;
      if (v.reason === "agent_asks") return linkedDecisionEvidence(t, interactions).length > 0;
      return ok || v.reason === "owner_decides";
    })
    .sort((a, b) => byTime(decisionSinceAt(a), decisionSinceAt(b)) || a.id.localeCompare(b.id));
  const visible = decisions.filter((t) => !activeDecisionLater(t) &&
    (hubNeedsYouSection(t) === true || (!t.view && hubNeedsYouSection(t) === undefined)));
  const seen = new Set(visible.map((t) => t.id));
  const fallback = todos.filter((t) => {
    if (seen.has(t.id) || t.done_at || isCancelled(t)) return false;
    if (ownerDeliveryApproval(t)) return true;
    if (hubNeedsYouSection(t) !== undefined || decisionDismissed(t) || activeDecisionLater(t)) return false;
    const ask = openAsk(t);
    return reviewState(t) === "needs_user" || ask?.outcome === "decide" || ask?.outcome === "cannot";
  });
  return [...visible, ...fallback].sort((a, b) => byTime(decisionSinceAt(a), decisionSinceAt(b)) || a.id.localeCompare(b.id))
    .map((t) => t.ask && ownerDeliveryApproval(t) && !answerableDecisionAsk(t) ? { ...t, ask: undefined } : t);
}

/**
 * Decision freshness for the Overview read model. A new hub sends the server-owned `freshness` group;
 * this client trusts it when present so Web, digest and mobile share one rule. Older hubs fall back to the
 * local rule below: the lifecycle `needs_recheck` state demotes an unanswered decision after 48 hours, and
 * any owner decision waiting 7 days is demoted. These rules only decide which visual group a still-open
 * decision belongs to. They never close, dismiss or re-title a row.
 *
 * `last_reviewed_at` is deliberately NOT read here: the lifecycle sweep stamps it on every claim/renewal of
 * ordinary unchanged work (server stale_todo.go, lifecycle/loop.go), so it is bookkeeping, not evidence that a
 * decision is still current.
 */
export const DECISION_REVALIDATE_AGE_MS = 7 * 24 * 60 * 60 * 1000;

/** How long a needs_recheck ask stays urgent before it folds into the revalidation group. */
export const DECISION_NEEDS_RECHECK_MS = 48 * 60 * 60 * 1000;

/** Explicit server verdicts that the decision's premise is gone (the ask expired, or its recipient is invalid). */
const REVALIDATE_LIFECYCLE_STATES = new Set(["expired", "recipient_invalid"]);
const DECISION_REVALIDATION_REASONS = new Set<DecisionRevalidationReason>(["lifecycle_state", "source_expired", "needs_recheck_age", "aged", "source_unknown", "source_check_due"]);

export type DecisionRevalidationReason = "lifecycle_state" | "source_expired" | "needs_recheck_age" | "aged" | "source_unknown" | "source_check_due";
export type DecisionFreshnessGroup = "current" | "recheck";

export interface DecisionFreshness {
  group: DecisionFreshnessGroup;
  reasons: DecisionRevalidationReason[];
}

function parseClock(value: string | null | undefined): number | undefined {
  if (!value) return undefined;
  const ms = Date.parse(value);
  return Number.isFinite(ms) ? ms : undefined;
}

/** When the owner decision began waiting: the ask round, the latest supervision review, then row clocks. */
export function decisionSinceAt(todo: Todo): string | undefined {
  return openAsk(todo)?.asked_at || todo.supervision?.reviews?.at(-1)?.at || todo.updated_at || todo.created_at;
}

/** The same waiting start as epoch milliseconds, or undefined when no clock parses. */
export function decisionWaitingSince(todo: Todo): number | undefined {
  return parseClock(decisionSinceAt(todo));
}

/**
 * Classify one already-selected decision. Every signal is conservative: a row moves to the revalidation group
 * only on an explicit terminal server state (expired/recipient_invalid), a past source expiry, or the owner
 * decision having waited at least DECISION_REVALIDATE_AGE_MS. No lifecycle bookkeeping clock can bypass the age rule.
 */
export function decisionFreshness(todo: Todo, now: number = Date.now()): DecisionFreshness {
  // A new hub owns the rule and the digest uses it; only fall back when the field is absent.
  if (todo.freshness === "recheck") {
    const reason = (todo.freshness_reason ?? "").trim().toLowerCase() as DecisionRevalidationReason;
    return { group: "recheck", reasons: DECISION_REVALIDATION_REASONS.has(reason) ? [reason] : [] };
  }
  if (todo.freshness === "current") return { group: "current", reasons: [] };

  const reasons: DecisionRevalidationReason[] = [];
  const state = (todo.lifecycle_state ?? "").trim().toLowerCase();
  if (REVALIDATE_LIFECYCLE_STATES.has(state)) reasons.push("lifecycle_state");

  const expiresAt = parseClock(todo.expires_at);
  if (expiresAt !== undefined && expiresAt <= now) reasons.push("source_expired");

  const since = decisionWaitingSince(todo);
  if (since !== undefined) {
    const age = now - since;
    if (state === "needs_recheck" && age >= DECISION_NEEDS_RECHECK_MS) reasons.push("needs_recheck_age");
    if (age >= DECISION_REVALIDATE_AGE_MS) reasons.push("aged");
  }

  return { group: reasons.length > 0 ? "recheck" : "current", reasons };
}

export interface DecisionPartition {
  /** Urgent decisions with a fresh server signal; the headline "needs you" count uses these. */
  current: Todo[];
  /** Stale/expired-source/no-fresh-evidence decisions kept accessible in the lower revalidation group. */
  recheck: Todo[];
  /** Stable reason codes per recheck id, for tests and future per-row hints. */
  recheckReasons: Record<string, DecisionRevalidationReason[]>;
}

/** Partition an already-ordered decision list while preserving its order inside each group. */
export function partitionDecisionTodos(todos: readonly Todo[], now: number = Date.now()): DecisionPartition {
  const out: DecisionPartition = { current: [], recheck: [], recheckReasons: {} };
  for (const todo of todos) {
    const freshness = decisionFreshness(todo, now);
    if (freshness.group === "recheck") {
      out.recheck.push(todo);
      out.recheckReasons[todo.id] = freshness.reasons;
    } else {
      out.current.push(todo);
    }
  }
  return out;
}
