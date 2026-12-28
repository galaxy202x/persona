// The badge on the call that started background work. Only the step row (views/chat/ActionRow.tsx) shows it, so this
// and its words load with that row, not with the first screen; the task index it reads is in lib/tasks.ts.
import { t } from "../i18n";
import { taskFailed, taskState } from "./tasks";
import type { TaskNote } from "./types";

/** The badge on the call that started background work: "Background · running" / "Background · done" / "Background · 3 events". */
export function taskBadge(notes: TaskNote[]): { text: string; failed: boolean } {
  const events = notes.filter((n) => n.status === "event").length;
  const last = notes.findLast((n) => n.status !== "event");
  const key = taskState(last?.status);
  if (!last || !key) return { text: events > 0 ? t("lib-tasks.badge_events", { count: events }) : t("lib-tasks.badge_running"), failed: false };
  const state = t(key);
  return { text: events > 0 ? t("lib-tasks.badge_state_events", { state, count: events }) : t("lib-tasks.badge_state", { state }), failed: taskFailed(last) };
}

