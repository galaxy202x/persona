// Existing Health data stays in the permanent Core read-only archive (#13430, #41609).
// This file owns only that read-only routing rule; it never imports a feature module.
import { moduleOn } from "../core/module-host";
import type { Route } from "./router";

export const HEALTH_TRACK = "health";

/** Whether the built-in Health space must use its read-only default-panel view. The legacy built-in Web Health
 *  module is retired (#41609), so stored Health conversations, reports, memory, and history always stay readable. */
export function healthReadOnly(slug: string): boolean {
  return slug === HEALTH_TRACK && !moduleOn(HEALTH_TRACK);
}

/** Whether the permanent Health archive guard is active, without a session row or its space in hand.
 *  Cold-start entry points (/s/..., /persona/...) wait for the initial session list (`!s.loaded`) before mounting
 *  a writable chat view so stored Health conversations redirect cleanly to the read-only archive. */
export function healthModuleOff(): boolean {
  return !moduleOn(HEALTH_TRACK);
}

function conversationRoute(path: readonly string[], at?: string): Route {
  const fresh = !path.length || (path[0] === "new" && !path[1]);
  return { name: "track", slug: HEALTH_TRACK, ...(fresh ? { fresh: true } : { sid: path[0] }), ...(at && !fresh ? { at } : {}) };
}

/** The read-only route for an old Health address, or null when an enabled module owns it (or it is not Health).
 *  Both /health and its /tracks/health alias are accepted so bookmarks always land on the permanent archive.
 *  A message link's `at` survives the move, so the archive opens at that message. */
export function healthReadOnlyRoute(segments: readonly string[], at?: string): Route | null {
  if (!healthReadOnly(HEALTH_TRACK)) return null;
  if (segments[0] === HEALTH_TRACK) return conversationRoute(segments.slice(1), at);
  if (segments[0] === "tracks" && segments[1] === HEALTH_TRACK) return conversationRoute(segments.slice(2), at);
  return null;
}
