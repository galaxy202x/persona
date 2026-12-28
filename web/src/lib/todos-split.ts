import type { TargetTasksCapability } from "../features/tasks/target-capability";
import { useShownManager } from "./manager-choice";
import { useRoster } from "./managers";
import type { Route } from "./router";
import { useStore } from "./store";

export { isPersonalTodosAddress, PERSONAL_TODOS_PAGE } from "./personal-todos-address";

/** Whether the Task Kernel reads are on for the assistant shown: its roster entry's flag, else the hub's. */
export function useTodosSplit(): boolean {
  const roster = useRoster();
  const shown = useShownManager();
  return managerContractsEnabled(roster, shown, useStoreHubContracts());
}

function useStoreHubContracts(): boolean {
  return useStore((s) => s.features.includes("tasks_contracts_v1"));
}

/**
 * Whether the named manager (or the shown one when omitted) publishes the Core Task contract. The roster entry is
 * authoritative; before the roster arrives the hub hello's aggregate flag is the fallback. The retired profile
 * `tasks_kernel` is never consulted.
 */
export function useManagerTaskContracts(manager?: string): boolean {
  const shown = useShownManager();
  const roster = useRoster();
  const hub = useStoreHubContracts();
  return managerContractsEnabled(roster, manager || shown, hub);
}

function managerContractsEnabled(
  roster: ReturnType<typeof useRoster>,
  manager: string | null | undefined,
  hubContracts: boolean,
): boolean {
  const entry = roster?.managers.find((m) => m.id === manager);
  return entry ? entry.tasks_contracts_v1 === true : hubContracts;
}

export type TodosRoute = Extract<Route, { name: "todos" }>;
type LegacyTarget = Extract<TargetTasksCapability, { status: "confirmed_legacy" }>;
export type TodosLinkStatus = "unknown" | "offline" | "forbidden";

export type TodosDestination =
  | { kind: "legacy"; target: LegacyTarget }
  | { kind: "unavailable"; status: TodosLinkStatus }
  | { kind: "read-item"; manager: string; id: string }
  | { kind: "replace"; route: Extract<Route, { name: "tasks" | "module" }> };
