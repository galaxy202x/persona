// Where a to-do opens once the to-do list has its own module: finding it, asking whether it is ready, and why a link fails.
// Only the pages that open such a link use this; todos-split.ts keeps what the first screen reads.
import { moduleOn, useModuleStates } from "../core/module-host";
import type { TargetTasksCapability } from "../features/tasks/target-capability";
import { api, ApiError, enc } from "./api";
import { stampedHeaders } from "./manager-choice";
import { PERSONAL_TODOS_PAGE } from "./personal-todos-address";
import type { Route } from "./router";
import type { TodosLinkStatus, TodosRoute, TodosDestination } from "./todos-split";

/** Whether the Personal To-dos module's page is up (served and not switched off here). */
export function usePersonalTodosReady(manager?: string): boolean {
  useModuleStates();
  return moduleOn(PERSONAL_TODOS_PAGE, undefined, manager);
}

export function todosLinkFailure(status: TargetTasksCapability["status"]): TodosLinkStatus | "failed" {
  return status === "supported" || status === "confirmed_legacy" ? "failed" : status;
}

/** Normalize an old address using only its target's capability and, when needed, its item projection. */
export function todosSplitTarget(route: TodosRoute, target: TargetTasksCapability, ready: boolean, personalItem?: boolean): TodosDestination {
  if (target.status === "confirmed_legacy") return { kind: "legacy", target };
  if (target.status !== "supported") return { kind: "unavailable", status: target.status };

  const { id, direction, conversation, mode, date, standalone } = route;
  const manager = route.manager ? { manager: target.manager } : {};
  const personal = (path: string[]): Extract<Route, { name: "module" }> => ({ name: "module", module: PERSONAL_TODOS_PAGE, base: PERSONAL_TODOS_PAGE, path, ...manager });
  if (route.view === "calendar" && !id && !conversation && !direction) {
    const path = ["calendar", ...(mode || date ? [mode ?? "default"] : []), ...(date ? [date] : [])];
    return { kind: "replace", route: personal(path) };
  }
  if (id && ready && !conversation && !direction) {
    if (personalItem === undefined) return { kind: "read-item", manager: target.manager, id };
    if (personalItem) return { kind: "replace", route: personal(["items", id]) };
  }
  return { kind: "replace", route: { name: "tasks", ...manager, ...(id && { id }), ...(direction && { direction }), ...(conversation && { conversation }), ...(id && standalone && { standalone: true }) } };
}

/** The roster omits its Core flag until the first snapshot. A scoped 409 confirms the target is legacy. */
export async function probeTodosTarget(manager: string, signal: AbortSignal): Promise<unknown> {
  // The Tasks client loads with the first probe, not with the first screen: only a to-do link opened before the
  // roster's flag is known gets here. A `tasks_contracts_unavailable` refusal is authoritative; there is no profile
  // switch left to re-check.
  const { readTasksRevision } = await import("../features/tasks/api");
  try {
    await readTasksRevision({ manager, signal });
  } catch (readError) {
    return readError;
  }
  return undefined;
}

/** A task with a personal schedule remains a Core task. */
export async function readPersonalItem(id: string, manager: string, signal: AbortSignal): Promise<boolean> {
  try {
    const { item } = await api<{ item?: { schedule_only?: boolean } }>(`/modules/personal-todos/items/${enc(id)}`, { headers: stampedHeaders(manager), signal });
    return item !== undefined && item.schedule_only !== true;
  } catch (e) {
    if (e instanceof ApiError && e.status === 404 && e.code !== "no_manager") return false;
    throw e;
  }
}
