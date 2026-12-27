import type { ReactNode } from "react";
import { moduleOn, useModuleStates } from "../core/module-host";
import { preloadOnIntent } from "../lib/lazy-page";
import { useChosenManager } from "../lib/manager-choice";
import { onDemand } from "../lib/on-demand";
import { isPersonalTodosAddress, PERSONAL_TODOS_PAGE } from "../lib/personal-todos-address";
import type { Route } from "../lib/router";
import type { TodosRoute } from "../lib/todos-split";
import { PageLoading } from "../ui/atoms";

const body = onDemand(() => import("./TodosSplitGateBody"));
preloadOnIntent("todos", () => body.load());

/** Preloads the split-gate body chunk (used by tests to avoid cold-transform timeouts under parallel load). */
export const preloadTodosSplitGate = () => body.load();

export function TodosSplitGate(props: { route: TodosRoute; onToggleSidebar?: () => void }) {
  const mod = body.useModule(true);
  return mod ? <mod.TodosSplitGateBody {...props} /> : <PageLoading />;
}

/** Keep calendar setup and its requests scoped to the manager in the address. */
export function PersonalTodosGate({ route, onToggleSidebar, children }: { route: Route; onToggleSidebar?: () => void; children: ReactNode }) {
  useModuleStates();
  const chosenManager = useChosenManager();
  const gated = isPersonalTodosAddress(route) && !moduleOn(
    PERSONAL_TODOS_PAGE,
    undefined,
    (route.name === "module"
      ? route.manager
      : route.name === "not-found"
        ? new URLSearchParams(route.path.split("?", 2)[1]).get("manager") ?? undefined
        : undefined) ?? chosenManager ?? undefined,
  );
  const mod = body.useModule(gated);
  if (!gated) return children;
  return mod ? <mod.PersonalTodosGateBody route={route} onToggleSidebar={onToggleSidebar}>{children}</mod.PersonalTodosGateBody> : <PageLoading />;
}
