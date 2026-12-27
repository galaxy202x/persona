// The built-in features an update would pause (docs/extensions/extensions.md "Built-ins moving to the marketplace"): the hub
// compares what a newer release carries with what is in use. Small on its own: the sidebar's Update button loads it when
// pressed, without the marketplace.
import { api } from "./api";
import { extRoot } from "./extension-api";
import type { HubUpdateStatus } from "./hub-update";
import { BUILTIN_MANAGER } from "./manager-choice";
import { bindScopedAssistant, ownedAssistant, type ScopedAssistantClient } from "./scoped-assistant-api";

/** A feature in use that the newer Persona no longer carries (Go extmgr.pausedBuiltin). */
export interface PausedFeature {
  id: string;
  name: string;
}

/** How long starting an update waits for the reminder: it never holds the update back. */
export const PAUSES_WAIT_MS = 3000;

/**
 * The features in use that stop when Persona updates to a release carrying only `carried`. None when the release does
 * not say, or when the hub does not answer in time: this is a reminder, not a gate.
 */
export async function pausedByUpdate(carried: readonly string[] | undefined, client: ScopedAssistantClient): Promise<PausedFeature[]> {
  if (!carried) return [];
  try {
    const query = new URLSearchParams({ carried: carried.join(",") });
    const answer = await client.read<{ pauses?: PausedFeature[] }>(`${extRoot()}/-/upgrades?${query}`, { timeout: PAUSES_WAIT_MS });
    return answer?.pauses ?? [];
  } catch {
    return [];
  }
}

/** The same for the sidebar's button, which knows only the version: the release's own list is read first. An update
 *  replaces the built-in assistant's program, so that is the one asked. */
export async function pausedByLatest(): Promise<PausedFeature[]> {
  try {
    const { latest } = await api<HubUpdateStatus>("/hub/update", { timeout: PAUSES_WAIT_MS });
    return await pausedByUpdate(latest?.builtin_extensions, bindScopedAssistant(ownedAssistant(BUILTIN_MANAGER), { kind: "extension-market", id: "update" }));
  } catch {
    return [];
  }
}
