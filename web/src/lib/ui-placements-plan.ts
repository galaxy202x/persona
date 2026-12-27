// What only the layout settings ask of the public UI placements: the server's plan for a scope, and whether it can make
// one. The first screen reads and saves placements through ui-placements-client.ts.
import { useSyncExternalStore } from "react";
import { ApiError, api, credentialOwner } from "./api";
import {
  PUBLIC_PATH, capabilities, capabilityListeners, ownerKey, publicPlacementsCapabilities, publicStore, type PublicPlacementCapabilities,
} from "./ui-placements-client";
import { publicPlacementOwner } from "./ui-placements-legacy-compat";
import type { UIPlacementPlan, UIPlacementPlanSource, UIPlacementScope } from "./ui-placements-wire";

function subscribePublicUIPlacementCapabilities(listener: () => void): () => void {
  capabilityListeners.add(listener);
  return () => { capabilityListeners.delete(listener); };
}

export function usePublicUIPlacementsCapabilities(): PublicPlacementCapabilities {
  return useSyncExternalStore(
    subscribePublicUIPlacementCapabilities,
    publicPlacementsCapabilities,
    publicPlacementsCapabilities,
  );
}

/**
 * Fetch a stateless server-computed diff plan (`ui_placements_plan_v1`) for one scope against the current
 * recommendation or a named preset. Preserves the active public GET negotiation parameters.
 */
export async function fetchPublicUIPlacementPlan(options: {
  scope: UIPlacementScope;
  source: UIPlacementPlanSource;
  signal?: AbortSignal;
}): Promise<UIPlacementPlan> {
  const connection = publicStore.live;
  if (!capabilities.planV1 || !connection || publicStore.readOnly) {
    throw new ApiError(404, "UI placement plans are unavailable", { code: "unsupported" });
  }
  const params = new URLSearchParams(connection.view.startsWith("?") ? connection.view.slice(1) : "");
  params.set("scope", options.scope);
  params.set("source", options.source.kind);
  if (options.source.kind === "preset" && options.source.preset_id) {
    params.set("preset", options.source.preset_id);
  }
  const controller = new AbortController();
  const abort = () => controller.abort();
  if (connection.lifetime.signal.aborted || options.signal?.aborted) {
    controller.abort();
  } else {
    connection.lifetime.signal.addEventListener("abort", abort, { once: true });
    options.signal?.addEventListener("abort", abort, { once: true });
  }
  const key = ownerKey(connection.owner);
  const current = () =>
    !controller.signal.aborted &&
    connection.credential === credentialOwner() &&
    publicStore.live === connection;
  try {
    const plan = await api<UIPlacementPlan>(`${PUBLIC_PATH}/plan?${params.toString()}`, {
      signal: controller.signal,
      priority: "low",
      skipManagerSelection: true,
      isAuthContextCurrent: current,
    });
    const planOwner = publicPlacementOwner(plan?.owner);
    const expectedPresetId = options.source.kind === "preset" ? options.source.preset_id : undefined;
    if (
      !plan ||
      !planOwner ||
      ownerKey(planOwner) !== key ||
      typeof plan.revision !== "string" ||
      plan.revision === "" ||
      typeof plan.plan_digest !== "string" ||
      plan.plan_digest === "" ||
      plan.scope !== options.scope ||
      plan.source?.kind !== options.source.kind ||
      (plan.source.preset_id ?? undefined) !== expectedPresetId ||
      !Array.isArray(plan.changes) ||
      (plan.timeline_changes !== undefined && !Array.isArray(plan.timeline_changes))
    ) {
      throw new Error("Invalid public UI placement plan response");
    }
    return plan;
  } finally {
    connection.lifetime.signal.removeEventListener("abort", abort);
    options.signal?.removeEventListener("abort", abort);
  }
}
