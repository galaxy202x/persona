// Two readings of the entries that only the task trays make, which load on demand.
// Kept apart so that the first screen, which reads only the other file, does not carry it.
import { startInFlight, type TaskPlan } from "./feed";
import { reviewState } from "./supervision";
import { openAsk, type Todo } from "./todos";
import { isAgentTask, taskReviewDecisionAsk } from "./todo-lines";
import { isClosedTodo, unmetPrerequisiteIds, openSupervisorNeedsUser, type RunningTask, type NeedsYouItem } from "./assistant-entries";

/** An untouched personal to-do can be folded once live work, projected waits and legacy dispatch signals are ruled out. */
export function isNotStartedTask(item: RunningTask, byId: ReadonlyMap<string, Todo>, plans?: Record<string, TaskPlan>): boolean {
  const todo = byId.get(item.todo.id) ?? item.todo;
  // a Core summary row has no view: it is untouched when its manager says so (idle, not started; Someday says nothing)
  const core = !todo.view && todo.phase !== undefined;
  if (item.status !== "not_started" || item.activity || isClosedTodo(todo) || (!todo.view && !core && isAgentTask(todo))) return false;
  if (todo.kind === "concern" || todo.item_type === "concern" || (todo.view && todo.view.reason !== "rest")) return false;
  if (core && todo.idle?.reason !== "not_started") return false;
  if (todo.wait || todo.primary_wait || todo.result_report || todo.check || todo.supervision?.parked || reviewState(todo)) return false;
  if (todo.repo_gate || todo.pr_status || todo.other_prs?.length) return false;
  return !todo.agents?.some((agent) => !agent.released_at && !agent.dismissed_at) &&
    !todo.active_blockers?.length && unmetPrerequisiteIds(todo, byId).length === 0 && (Boolean(todo.view) || !startInFlight(todo, plans ?? {}));
}

/** Needs you's rows by conversation (#4314, docs/assistant/assistant.md "Background rounds"): review decisions
 *  follow their supervisor. Personal verifications are in Main's own group and their supervisor's tray. Rows
 *  showing a live Agent interaction follow their origin. This conversation's group comes
 *  first, then the others in the order their first row appears; the rows and their order within a group are as given,
 *  so the entry's count is unchanged. One group when every row is this conversation's. */
export function needsYouBySupervisor(items: readonly NeedsYouItem[], conversation: string, isMain = false): { supervisor: string; items: NeedsYouItem[] }[] {
  const groups = new Map<string, NeedsYouItem[]>([[conversation, []]]);
  for (const item of items) {
    let supervisor = conversation;
    if (item.kind === "task") {
      const { todo, asks } = item;
      const shown = !asks.length && !openAsk(todo) && !taskReviewDecisionAsk(todo) && item.steps?.[0] ? item.steps[0] : item;
      const target = shown.todo;
      if (!shown.asks.length && reviewState(target) === "user_check") {
        supervisor = isMain ? conversation : target.supervision?.supervisor || target.origin || conversation;
      } else {
        supervisor = (!shown.asks.length && openSupervisorNeedsUser(target) && target.supervision?.supervisor) || todo.origin || conversation;
      }
    } else if (item.kind === "plan") {
      supervisor = item.plan.conversation || conversation;
    }
    const group = groups.get(supervisor);
    if (group) group.push(item);
    else groups.set(supervisor, [item]);
  }
  return [...groups].map(([supervisor, rows]) => ({ supervisor, items: rows }));
}
