// Lazy route entry for the full-page staged /agents/new composer (#38552, graduated in #40162).
// Keeps the staged page and its transitive chunk map completely off the first screen.
import { createElement, type ReactNode } from "react";
import { lazyPage } from "../../lib/lazy-page";
import type { StagedNewAgentPageProps } from "./StagedNewAgentPage";

const StagedNewAgentRoute = lazyPage(
  () => import("./staged-loader").then((m) => m.loadStagedNewAgentRoute()),
);

export function stagedNewAgentRouteNode(props: StagedNewAgentPageProps): ReactNode {
  return createElement(StagedNewAgentRoute, { key: `agent-new:${props.presetRev ?? 0}`, ...props });
}
