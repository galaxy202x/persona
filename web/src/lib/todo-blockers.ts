// What keeps a to-do's pull request from merging, and the question of its that a decision can answer: for the to-do pages and cards, which load after the first screen.
import { decisionDismissed } from "./supervision";
import type { TriageSection } from "./todo-triage";
import { activeDecisionLater, askOptions, failedToStart, heldForBriefing, isCancelled, isClosedForHistory, isSupersededFailedStart, openAsk, type PRFacts, type Todo } from "./todos";

/** What holds one PR (its own facts), or the to-do's current PR when none is given. */
export function prBlockers(todo: Todo, facts: PRFacts | undefined = todo.pr_status): string[] {
  if (!facts) return [];
  const blockers: string[] = [];
  if (facts.review === "required") blockers.push("review_required");
  if (facts.review === "changes_requested") blockers.push("changes_requested");
  if (facts.checks === "failure") blockers.push("checks_failed");
  if (facts.checks === "pending") blockers.push("checks_pending");
  if (facts.conflicts) blockers.push("conflicts");
  if (!blockers.length) blockers.push("waiting_maintainer");
  return blockers;
}

/** The current decision with an answer the owner can submit from the task row. */
export function answerableDecisionAsk(todo: Todo, locallyDeferred = false) {
  if (todo.done_at || isCancelled(todo) || locallyDeferred || decisionDismissed(todo) || activeDecisionLater(todo) || heldForBriefing(todo)) return undefined;
  const ask = openAsk(todo);
  if (ask?.outcome === "decide" && (ask.questions?.length || askOptions(ask).length || ask.recommend)) return ask;
}

/** Whether a to-do's checkbox shows it open: not closed, or a failed start still waiting on the owner (rule 1), which
 *  the hub closed itself and the page counts as open (#3713). Ticking an open one closes it (`done: true`: for a failed
 *  start the hub clears its start error, so it moves to Just finished); unticking a closed one reopens it. */
export function checksAsOpen(todo: Todo, section?: TriageSection): boolean {
  if (isSupersededFailedStart(todo)) return false;
  if (failedToStart(todo) && section === "done") return false;
  return !isClosedForHistory(todo);
}
