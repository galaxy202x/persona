// How far a plan is: for the plan card and the running bar, which load after the first screen.
import type { Todo } from "./work-groups";

/** done / total, the current step (in progress, else the next pending, else the last), and its 1-based number. */
export function planProgress(todos: Todo[]): { done: number; total: number; current: string; step: number; allDone: boolean } {
  const done = todos.filter((t) => t.status === "completed").length;
  const total = todos.length;
  const active = todos.findIndex((t) => t.status === "in_progress");
  const pending = todos.findIndex((t) => t.status === "pending");
  const idx = active >= 0 ? active : pending >= 0 ? pending : Math.max(0, total - 1);
  const allDone = total > 0 && done >= total;
  return { done, total, current: todos[idx]?.content ?? "", step: allDone ? total : idx + 1, allDone };
}
