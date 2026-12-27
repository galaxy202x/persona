// What a list or a page of to-dos says about one: what it waits for, what it is, whether it is late or may be removed.
// The first screen does not say it, so it is not in todos.ts.
import { t } from "../i18n";
import { decisionDismissed, reviewState } from "./supervision";
import { openAsk, activeDecisionLater, agentWaits, todoDueBy, type Todo, type TodoAsk, type TodoStatus, type SessionLookup } from "./todos";

/** The Web's two item types, including explicit aliases accepted on reads. */
export function explicitTodoItemType(itemType: Todo["item_type"]): "personal" | "task" | undefined {
  switch (itemType) {
    case "personal":
    case "quick":
    case "concern":
      return "personal";
    case "task":
    case "goal":
      return "task";
  }
}

/** The hub's item type wins, followed by its audience and the task fields sent by older hubs. A Core summary row is a
 *  task (personal to-dos come from their own module), except an expired ask the owner rows carry (`todo_ask_…`). */
export function isAgentTask(todo: Pick<Todo, "id" | "item_type" | "audience" | "agents" | "supervision" | "origin" | "plan_id" | "brief" | "start_error" | "phase">): boolean {
  const explicit = explicitTodoItemType(todo.item_type);
  if (explicit) return explicit === "task";
  if (todo.audience === "autonomous") return true;
  if (todo.audience === "human") return false;
  if (todo.phase !== undefined && !todo.id.startsWith("todo_ask_")) return true;
  return Boolean(todo.agents?.length || todo.supervision || todo.origin || todo.plan_id || todo.brief || todo.start_error);
}

/** Its start waits for a computer or a workspace: the hub's view says so, or a Core summary row's idle reason. */
export function queuedStart(todo: Pick<Todo, "view" | "idle">): boolean {
  return todo.view ? todo.view.reason === "queued" : todo.idle?.reason === "queued";
}

/** "Nobody is working on this" and why ("closed after an error"), for an open to-do the hub found orphaned; undefined
 *  for every other. A reason this page does not know leaves the lead alone. */
export function orphanedLine(todo: Pick<Todo, "orphaned" | "done_at">): { lead: string; reason: string } | undefined {
  if (!todo.orphaned || todo.done_at) return undefined;
  const reason = todo.orphaned.reason;
  return { lead: t("lib-todos.orphaned"), reason: reason === "error" || reason === "offline" || reason === "closed" ? t(`lib-todos.orphaned_${reason}`) : "" };
}

/** The open decision a supervisor raised for the owner through task_review. */
export function taskReviewDecisionAsk(todo: Todo): TodoAsk | undefined {
  const ask = openAsk(todo);
  return !todo.done_at && !activeDecisionLater(todo) && reviewState(todo) === "needs_user" && !decisionDismissed(todo) &&
    ask?.outcome === "decide" && !ask.questions?.length ? ask : undefined;
}

/** Nothing of the task runs (it ended, stopped, or never started): the user may remove it (#1142). */
export function isRemovable(status: TodoStatus): boolean {
  return status !== "working" && status !== "needs_you";
}

/** What a waiting task waits for, in one line: the first waiting agent's own words for it (#3274). */
export function waitingLine(todo: Todo, lookup?: SessionLookup): string | undefined {
  for (const a of todo.agents ?? []) {
    if (a.released_at) continue;
    const s = lookup?.(a.machine_id, a.session_id);
    if (!s || !agentWaits(s)) continue;
    const line = (s.work?.phase === "blocked" ? s.work.line || s.work.wait : undefined)?.trim();
    if (line) return line;
  }
  return undefined;
}

/** An open todo whose due moment has passed. */
export function isOverdue(todo: Todo, now = Date.now()): boolean {
  const by = todoDueBy(todo);
  return !todo.done_at && by !== undefined && by < now;
}
