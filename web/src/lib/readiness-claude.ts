// Whether Claude Code works on a computer: for the setup wizard and the starts that ask, which load after the first screen.
import { ApiError } from "./api";
import type { Readiness } from "./readiness";

/** The hub's own admin page (served by the hub at /admin, its own sign-in): where adding a computer is on a hub where a
 *  signed-in device cannot add one itself (no `machines_add`, 5.3). */
export const ADMIN_MACHINES = "/admin/machines";

/** The assistant restarting or a computer's link reconnecting answers 503 for a few seconds: tried again quietly (4.6, principle 4). */
export function passesBySelf(e: unknown): boolean {
  return e instanceof ApiError && (e.code === "assistant_offline" || e.code === "node_reconnecting");
}

/** The main conversation already runs: its computer, Claude Code and model all check out (4.3 B.3). */
export function claudeWorks(r: Readiness | null | undefined): boolean {
  if (!r) return false;
  const ok = (id: string) => r.steps.find((s) => s.id === id)?.state === "ok";
  return ok("computer") && ok("claude") && ok("model");
}

/** The main conversation's computer has no Claude Code (4.3 B.4): a key alone does not make it answer. */
export function claudeMissing(r: Readiness | null | undefined): boolean {
  return !!r?.steps.some((s) => s.id === "claude" && s.code === "claude_missing" && (s.state === "problem" || s.state === "todo"));
}
