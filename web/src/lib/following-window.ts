import { injectedOf } from "./injected";
import { buildTaskIndex, terminalCalls } from "./tasks";
import { isUserInput } from "./turns";
import type { Item } from "./types";

const FOLLOWING_WINDOW_ITEMS = 128;
/** With this many and no turn to start from, a followed chat is cut to its newest items wherever that is. */
const FOLLOWING_LIMIT_ITEMS = 2048;

/** Where a followed chat's window starts: about its newest 128 items, from the beginning of a turn. Nothing after an
 *  item that still needs its place is cut: a queued send, an open fold, a subagent that has not finished or whose
 *  report is in the window. The window then starts at that item's turn, so it stays one piece and an older page goes
 *  on from its start. `viewsDown`: how far down the row named after a message's block is, in views of the chat; none when
 *  there is no such row. One view of turns stays above the newest one drawn. Only whole turns go: one cut in two loses
 *  its cards, and a short rest pages the cut part in again. They go some at a time, so a chat does not change between a
 *  window of rows and all of them at every turn. */
export function followingWindowStart(
  rows: Item[], expanded: ReadonlyMap<string, { seq: number; through_seq: number } | undefined>, viewsDown?: (block: string) => number | undefined,
): number {
  if (rows.length <= FOLLOWING_WINDOW_ITEMS) return 0;
  const startsTurn = (row: Item) => isUserInput(row) && !row.queued && !row.wake && !injectedOf(row);
  const lineStart = (at: number) => {
    while (at > 0 && rows[at - 1].seq === rows[at].seq) at--;
    return at;
  };
  const cutsExpanded = (start: number) => {
    const first = rows[start].seq;
    for (const fold of expanded.values()) {
      if (fold && fold.through_seq >= first && (fold.seq < first || fold.seq === rows[start - 1].seq)) return true;
    }
    return false;
  };
  let start = -1, turns = 0, newest: number | undefined;
  const last = viewsDown ? 1 : rows.length - FOLLOWING_WINDOW_ITEMS;
  for (let at = rows.length - 1; start < 0 && at >= last; at--) {
    if (!startsTurn(rows[at])) continue;
    const from = lineStart(at), blocks = rows.slice(from, at + 1).filter(isUserInput);
    const down = viewsDown ? blocks.map((row) => viewsDown(row.id)).find((views) => views !== undefined) : -turns++;
    if (newest === undefined) newest = down;
    else if (down !== undefined && newest - down >= 1 && rows.length - at >= FOLLOWING_WINDOW_ITEMS / 2) start = from;
    at = from;
  }
  if (start <= 0 && viewsDown && rows.length <= FOLLOWING_LIMIT_ITEMS) return 0;
  if (start <= 0) { // no safe turn boundary (for example one very long turn): a hard newest window
    start = rows.length - FOLLOWING_WINDOW_ITEMS;
    if (cutsExpanded(start)) return 0;
  }
  const startsSubagent = (row: Item) => row.kind === "tool_use" && (row.tool_name === "Task" || row.tool_name === "Agent");
  const tasks = rows.some(startsSubagent) ? buildTaskIndex(rows) : undefined;
  const finished = tasks && terminalCalls(rows, tasks);
  const reported = new Set<string | undefined>(); // the calls whose result or report the window holds
  for (let end = rows.length; start > 0;) {
    if (tasks) for (const row of rows.slice(start, end)) reported.add(tasks.calls.get(row.id) ?? (row.kind === "tool_result" ? row.tool_use_id : undefined));
    end = start;
    const first = rows[start].seq;
    const needed = rows.findIndex((row, at) => at < start && (row.queued || (row.fold && row.fold.through_seq >= first) ||
      (startsSubagent(row) && (!row.tool_use_id || !finished!.has(row.tool_use_id) || reported.has(row.tool_use_id)))));
    if (needed < 0) return viewsDown && start < FOLLOWING_WINDOW_ITEMS / 2 && rows.length <= FOLLOWING_LIMIT_ITEMS ? 0 : start;
    for (start = needed; start > 0 && !startsTurn(rows[start]);) start--;
    start = lineStart(start);
  }
  return 0;
}
