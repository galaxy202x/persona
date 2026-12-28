// What the chat on every first screen reads from lib/tool-detail.ts: a Codex patch as a diff and a long text without the
// mark the hub adds where it cut it. Their own file so that the rest of tool-detail.ts (the password cards, the answer
// parsing, the permission card's fields) loads with the cards that draw it, not on the first screen.
import type { Op } from "./diff-lines";
import { parseDiff } from "./files";

/** A Codex file change (the hub maps it to an Edit with `diff`): one block per hunk; a new or deleted file the hub
 *  sends as its whole content (no hunks) is all added, or all removed when `change` is `delete` (Android patchDiff). */
export function patchDiffs(patch: string, change?: string): Op[][] {
  if (!patch.split("\n").some((l) => l.startsWith("@@"))) {
    if (!patch) return [];
    return [patch.replace(/\n$/, "").split("\n").map((text) => ({ kind: change === "delete" ? ("del" as const) : ("add" as const), text }))];
  }
  const out: Op[][] = [];
  for (const l of parseDiff(patch)) {
    if (l.kind === "hunk") out.push([]);
    else if (l.kind === "add" || l.kind === "del" || l.kind === "context") out[out.length - 1].push({ kind: l.kind === "context" ? "same" : l.kind, text: l.text });
  }
  return out.filter((d) => d.length);
}

/** The note the hub appends where it cut a long text for the page (`\n…` then the hub's Chinese "truncated, … N bytes in all"). */
const CUT_MARK = "\n…（已截断"; // i18n-ignore: matches the hub's text

/** A cut text without the hub's note (the "Show all" button says it instead). */
export function withoutCutMark(text: string): string {
  const at = text.lastIndexOf(CUT_MARK);
  if (at < 0) return text;
  return text.slice(0, at > 0 && text[at - 1] === "\r" ? at - 1 : at);
}
