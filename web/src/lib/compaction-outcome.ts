// How a compaction went and what a new main conversation is asked with: for the cards and dialogs that load after the first screen.
import { formatDate, t } from "../i18n";
import { DONE_RECENT_MS, FAILED_RECENT_MS, type CompactionView } from "./compaction";
import type { Compaction } from "./types";

export const FRESH_SESSION_EVENT = "persona:fresh-session";

export const NEW_MAIN_PATH = "/assistant/main/new";

/** POST /assistant/main/new's body: carry the old conversation's summary or nothing; `expect` the main conversation
 *  this device has, so a main another device just replaced is not archived by mistake (409 main_changed). */
export function newMainBody(carry: boolean, expect: string): { carry: "summary" | "none"; expect: string } {
  return { carry: carry ? "summary" : "none", expect };
}

/** The title the hub gives the archived main conversation: "old main chat · until Nov 4" (in Chinese). */
export function archivedMainTitle(now: Date = new Date()): string {
  return t("lib-compaction.archived_title", { date: formatDate(now, { month: "short", day: "numeric" }) });
}

/** What the chat shows for a conversation's compaction: running while it runs; done / failed only for a change
 *  this page saw (`prev`, the state it saw before) or one that just finished, never an old one on every open.
 *  `dismissed`: the key of a failure the user closed. */
export function compactionView(c: Compaction | undefined, prev: Compaction["state"] | undefined, now: number, dismissed?: string): CompactionView {
  if (!c) return null;
  if (c.state === "running") return { kind: "running" };
  const key = `${c.started_at}|${c.state}`;
  const finished = Date.parse(c.finished_at ?? "");
  const age = Number.isFinite(finished) ? now - finished : Infinity;
  const seen = prev === "running";
  if (c.state === "done") return seen || age <= DONE_RECENT_MS ? { kind: "done", key } : null;
  if (c.state === "failed") {
    if (dismissed === key) return null;
    return seen || age <= FAILED_RECENT_MS ? { kind: "failed", key, error: c.error?.trim() || t("lib-compaction.unknown_error") } : null;
  }
  return null;
}
