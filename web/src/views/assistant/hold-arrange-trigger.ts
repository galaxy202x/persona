// Press and hold a conversation row to move it (the owner, 2026-12-02; Arrange chats' mode and its menu entry went with
// it). This first-screen part only notices a press on a list's rows (`data-arrange-row` or `data-group-row` on each, the
// handler on the list); the hold, the drag, the drop and their look load with ./hold-arrange, fetched when a pointer
// comes over the list.
// A mouse or a pen only: a finger's long press keeps opening the row's menu, whose Move up / Move down do the same.
import type { Session } from "../../lib/types";

type HoldArrange = typeof import("./hold-arrange");
let loaded: HoldArrange | undefined;
const load = () => import("./hold-arrange").then((m) => (loaded = m));

/** A pointer over the list: fetch the drag ahead of the press. */
export function preloadHoldArrange() {
  if (!loaded) void load().catch(() => {});
}

/** The list's pointerdown: arms the hold on the row pressed. `rows` gives the order the list is drawn from; `prepareGroup`
 *  binds a cross-group drop to this press, before the list or the login can change; `onPinReorder` saves a same-section
 *  Pinned reorder when the row sits inside `[data-direction-drag-item]`. */
export function holdArrangeDown(
  e: React.PointerEvent<HTMLElement>,
  rows: () => readonly Session[],
  prepareGroup?: (id: string) => ((group: string) => void) | undefined,
  onPinReorder?: (order: string[]) => void,
) {
  if (e.button !== 0 || (e.pointerType !== "mouse" && e.pointerType !== "pen") || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
  const row = (e.target as Element).closest<HTMLElement>("[data-arrange-row], [data-group-row]");
  if (!row || !e.currentTarget.contains(row)) return;
  const list = e.currentTarget, group = prepareGroup?.((row.dataset.arrangeRow ?? row.dataset.groupRow)!);
  const arm = (m: HoldArrange, at?: PointerEvent) =>
    onPinReorder ? m.armHold(list, row, e.nativeEvent, rows, group, at, onPinReorder) : m.armHold(list, row, e.nativeEvent, rows, group, at);
  if (loaded) return arm(loaded);
  // The drag comes with the pointer over the list (preloadHoldArrange). Pressed before it is in, the press waits for it
  // and goes on from where the pointer is; let go first, or with the drag never in, it stays a click (#39595).
  let at: PointerEvent | undefined;
  const wait = new AbortController();
  for (const type of ["pointermove", "pointerup", "pointercancel", "dragstart"]) window.addEventListener(type, (n) => {
    if (type === "pointermove") at = n as PointerEvent;
    else if (type !== "dragstart") wait.abort();
    // the browser's own drag of the row's link would take the pointer away
    else if (group) { n.preventDefault(); n.stopPropagation(); }
  }, { capture: true, signal: wait.signal });
  void load().then((m) => { if (!wait.signal.aborted) { wait.abort(); arm(m, at); } }, () => wait.abort());
}
