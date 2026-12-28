// A task's status in words for the Tasks pages (#24266): the hub's Core phase, and for an idle task why it is idle, so
// work an Agent already did does not read "not started". An older hub sends no `idle`: the phase alone, as before.
import { t } from "../../i18n";
import { stateName } from "../../lib/state-labels";
import {
  parseCoreTaskIdleReason,
  parseCoreTaskNeedsKind,
  parseCoreTaskPhase,
  type CoreTaskIdleReason,
  type CoreTaskNeedsKind,
} from "../../lib/task-core-wire";
import { parseTaskWaitKind, type CoreTaskWait } from "../../lib/task-wait-wire";
import type { TaskSummary } from "./types";

/** The words for each reason: the shared state names where one exists (lib/state-labels.ts), the plain idle phase for
 *  a task nobody has started, and the Tasks page's own words for the rest. */
function idleWords(reason: CoreTaskIdleReason): string {
  switch (reason) {
    case "not_started":
      return t("tasks-core.phase_idle");
    case "queued":
      return stateName("queued");
    case "start_failed":
      return stateName("failed");
    case "finished":
      return stateName("follow_up");
    case "stopped":
      return t("tasks-core.idle_stopped");
    case "computer_offline":
      return t("tasks-core.idle_computer_offline");
  }
}

/** The words for what a needs_you task asks of the owner, reusing the shared task-glance and state-label copy. */
function needsWords(kind: CoreTaskNeedsKind): string {
  switch (kind) {
    case "decision":
      return t("task-glance.needs_decision");
    case "verify":
      return t("task-glance.verify");
    case "retry":
      return stateName("failed");
    case "signin":
      return t("task-glance.needs_signin");
    case "steps_proposed":
      return t("task-glance.needs_steps_proposed");
    case "duplicate":
      return t("task-glance.needs_duplicate");
    case "question":
      return t("task-glance.needs_question");
    case "plan":
      return t("task-glance.needs_plan");
    case "tool":
      return t("task-glance.needs_tool");
    case "secret":
      return t("task-glance.needs_secret");
    case "form":
      return t("task-glance.needs_form");
    case "terminal":
      return t("task-glance.needs_terminal");
  }
}

/** Why an idle task is idle, in words; undefined for any other phase, a hub that does not say, or a reason this build
 *  does not know. */
export function taskIdleText(task: Pick<TaskSummary, "phase" | "idle">): string | undefined {
  if (task.phase !== "idle" || !task.idle) return undefined;
  const reason = parseCoreTaskIdleReason(task.idle.reason);
  return typeof reason === "string" ? idleWords(reason) : undefined;
}

/** What a needs_you task asks of the owner, in words; undefined for any other phase, a hub that does not say, or a
 *  kind this build does not know. */
export function taskNeedsText(task: Pick<TaskSummary, "phase" | "needs">): string | undefined {
  if (task.phase !== "needs_you" || !task.needs) return undefined;
  const kind = parseCoreTaskNeedsKind(task.needs.kind);
  return typeof kind === "string" ? needsWords(kind) : undefined;
}

/** The task's status label: why it is idle or what it needs from you when the hub says, else its phase. */
export function taskStatusLabel(task: Pick<TaskSummary, "phase" | "idle" | "needs">): string {
  const idle = taskIdleText(task);
  if (idle) return idle;
  const needs = taskNeedsText(task);
  if (needs) return needs;
  const phase = parseCoreTaskPhase(task.phase);
  return typeof phase === "string" ? t(`tasks-core.phase_${phase}`) : t("tasks-core.phase_unknown");
}

/** Direction or project label for a task list row: prefers effective_direction_name, falls back to project. */
export function taskScopeLabel(task: Pick<TaskSummary, "effective_direction_name" | "project">): string | undefined {
  const direction = task.effective_direction_name?.trim();
  if (direction) return direction;
  const project = task.project?.trim();
  return project || undefined;
}

function nonEmptyTime(value?: string): string | undefined {
  const trimmed = value?.trim();
  return trimmed || undefined;
}

/** Phase-relevant activity timestamp for a task list row, falling back to updated_at when absent or from older
 *  managers. */
export function taskActivityTime(
  task: Pick<TaskSummary, "phase" | "updated_at" | "cancelled_at" | "done_at" | "needs" | "working" | "idle">,
): string {
  switch (parseCoreTaskPhase(task.phase)) {
    case "cancelled":
      return nonEmptyTime(task.cancelled_at) ?? nonEmptyTime(task.done_at) ?? task.updated_at;
    case "done":
      return nonEmptyTime(task.done_at) ?? task.updated_at;
    case "needs_you":
      return nonEmptyTime(task.needs?.since) ?? task.updated_at;
    case "working":
      return nonEmptyTime(task.working?.since) ?? task.updated_at;
    case "idle":
      return nonEmptyTime(task.idle?.since) ?? task.updated_at;
    default:
      return task.updated_at;
  }
}

/** A second line for a row whose status the row does not spell out (the workspace rail): why it is idle, except
 *  "not started", which is what a plain idle row already means. */
export function taskIdleCue(task: Pick<TaskSummary, "phase" | "idle"> | undefined): string | undefined {
  if (!task || task.idle?.reason === "not_started") return undefined;
  return taskIdleText(task);
}

/** What a waiting task waits for, in words (#26743): the task blocking it when the hub names one ("Blocked by Organize
 *  the test data", "… and 2 more"), else the hub's own reason, else the words for the kind of wait. */
export function taskWaitWords(wait: CoreTaskWait | undefined): string {
  if (!wait) return "";
  const by = (wait.blocked_by ?? []).filter((p) => p.title.trim());
  if (by.length === 1) return t("tasks-core.blocked_by", { title: by[0].title.trim() });
  if (by.length > 1) return t("tasks-core.blocked_by_more", { title: by[0].title.trim(), count: by.length - 1 });
  const reason = wait.reason?.trim();
  if (reason) return reason;
  const kind = parseTaskWaitKind(wait.kind);
  return t(`tasks-core.wait_${typeof kind === "string" ? kind : "unknown"}`);
}
