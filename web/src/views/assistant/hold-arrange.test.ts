// @vitest-environment jsdom
// Press and hold a conversation row to move it (2026-12-02): it lifts after HOLD_MS held still, a move before that is an
// ordinary press, the row under the pointer shows where it lands, the release saves the whole order and never opens
// the row, and Escape puts it back.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";

const saveOrder = vi.hoisted(() => vi.fn(async (_order: string[]) => {}));
vi.mock("../../lib/conversation-order-save", () => ({ saveConversationOrder: saveOrder }));
const { armHold, HOLD_MS } = await import("./hold-arrange");
const { getActivePlacementDrag, startPlacementDrag } = await import("../../lib/conversation-placement");

const session = (id: string): Session => ({ machine_id: "m", session_id: id, title: id, cwd: "/", status: "idle", state: "idle" });
const ROWS = ["a", "b", "c"].map(session);
let list: HTMLElement;
const row = (id: string) => list.querySelector<HTMLElement>(`[data-arrange-row="${id}"]`)!;
const pointer = (type: string, x: number, y: number) =>
  window.dispatchEvent(new PointerEvent(type, { pointerId: 1, clientX: x, clientY: y, bubbles: true, cancelable: true }));
const press = (id: string) => armHold(list, row(id), new PointerEvent("pointerdown", { pointerId: 1, clientX: 10, clientY: 10 }), () => ROWS);
const under = (id: string | null) => {
  document.elementFromPoint = () => (id ? row(id) : document.body);
};

beforeEach(() => {
  vi.useFakeTimers();
  saveOrder.mockClear();
  list = document.createElement("div");
  for (const s of ROWS) {
    const a = document.createElement("a");
    a.href = `#${s.session_id}`;
    a.dataset.arrangeRow = s.session_id;
    a.textContent = s.title ?? "";
    list.append(a);
  }
  document.body.append(list);
});
afterEach(() => {
  list.remove();
  vi.useRealTimers();
});

describe("press and hold to move a conversation", () => {
  it("lifts after the hold, marks where it lands, saves the new order and keeps the release from opening the row", async () => {
    press("a");
    vi.advanceTimersByTime(HOLD_MS - 1);
    expect(row("a").dataset.arrangeLifted).toBeUndefined();
    vi.advanceTimersByTime(1);
    expect(row("a").dataset.arrangeLifted).toBe("");
    expect(document.documentElement.dataset.arranging).toBe("");
    under("c");
    pointer("pointermove", 10, 60);
    expect(row("c").dataset.arrangeOver).toBe("after"); // moving down lands below it
    under("b");
    pointer("pointermove", 10, 35);
    expect(row("c").dataset.arrangeOver).toBeUndefined();
    expect(row("b").dataset.arrangeOver).toBe("after");
    under("c");
    pointer("pointermove", 10, 60);
    pointer("pointerup", 10, 60);
    await vi.runAllTimersAsync();
    expect(saveOrder).toHaveBeenCalledWith(["b", "c", "a"]);
    expect(row("a").dataset.arrangeLifted).toBeUndefined();
    expect(row("c").dataset.arrangeOver).toBeUndefined();
    expect(document.documentElement.dataset.arranging).toBeUndefined();
  });

  it("swallows the click that ends a move", () => {
    press("c");
    vi.advanceTimersByTime(HOLD_MS);
    under("a");
    pointer("pointermove", 10, 5);
    expect(row("a").dataset.arrangeOver).toBe("before"); // moving up lands above it
    pointer("pointerup", 10, 5);
    const click = new MouseEvent("click", { bubbles: true, cancelable: true });
    row("c").dispatchEvent(click);
    expect(click.defaultPrevented).toBe(true);
    vi.advanceTimersByTime(1);
    const next = new MouseEvent("click", { bubbles: true, cancelable: true });
    row("c").dispatchEvent(next);
    expect(next.defaultPrevented).toBe(false); // only that one
  });

  it("a press that moves before the hold is an ordinary press: nothing lifts", () => {
    press("a");
    pointer("pointermove", 10, 30);
    vi.advanceTimersByTime(HOLD_MS * 2);
    expect(row("a").dataset.arrangeLifted).toBeUndefined();
    pointer("pointerup", 10, 30);
    expect(saveOrder).not.toHaveBeenCalled();
  });

  describe("with groups (#25940, #39557)", () => {
    const drop = vi.fn();
    const pressed = (id: string) => armHold(list, list.querySelector<HTMLElement>(`[data-arrange-row="${id}"], [data-group-row="${id}"]`)!, new PointerEvent("pointerdown", { pointerId: 1, clientX: 10, clientY: 10 }), () => ROWS, drop);
    const point = (selector: string) => { document.elementFromPoint = () => document.querySelector(selector); };
    beforeEach(() => {
      drop.mockClear();
      list.insertAdjacentHTML("afterbegin", '<div data-arrange-group="g"><button data-arrange-group-head="g"></button><p>Drag chats here</p></div>');
    });

    it("lifts at once when the press moves, for the group alone", () => {
      pressed("a");
      point('[data-arrange-row="c"]');
      pointer("pointermove", 10, 14); // within the slop: still a click
      expect(row("a").dataset.arrangeLifted).toBeUndefined();
      pointer("pointermove", 10, 60);
      expect(row("a").dataset.arrangeLifted).toBe("");
      expect(row("c").dataset.arrangeOver).toBeUndefined(); // no order without the hold
      point("p");
      pointer("pointermove", 10, 2);
      expect(list.querySelector<HTMLElement>("[data-arrange-group-head]")!.dataset.arrangeOver).toBe("into");
      vi.advanceTimersByTime(HOLD_MS * 2); // the hold does not come in on the way
      point('[data-arrange-row="c"]');
      pointer("pointermove", 10, 60);
      expect(row("c").dataset.arrangeOver).toBeUndefined();
      point("button");
      pointer("pointermove", 10, 1);
      pointer("pointerup", 10, 1);
      expect(drop.mock.calls).toEqual([["g"]]);
      expect(saveOrder).not.toHaveBeenCalled();
      vi.advanceTimersByTime(1); // the swallowed click's listener goes
    });

    it("a click whose pointer slips within the slop stays a click; a direct drag that lands nowhere opens nothing", () => {
      const click = () => { const e = new MouseEvent("click", { bubbles: true, cancelable: true }); row("a").dispatchEvent(e); vi.advanceTimersByTime(1); return !e.defaultPrevented; };
      under("a");
      pressed("a");
      pointer("pointermove", 14, 13);
      pointer("pointerup", 14, 13);
      expect(click()).toBe(true);
      pressed("a");
      pointer("pointermove", 18, 10);
      pointer("pointerup", 18, 10);
      expect(click()).toBe(false);
      expect(drop).not.toHaveBeenCalled();
    });

    it("a row with no place of its own never changes the order, held or not", async () => {
      const a = row("a");
      a.dataset.groupRow = "a";
      delete a.dataset.arrangeRow;
      pressed("a");
      vi.advanceTimersByTime(HOLD_MS);
      expect(a.dataset.arrangeLifted).toBe("");
      point('[data-arrange-row="c"]');
      pointer("pointermove", 10, 60);
      expect(row("c").dataset.arrangeOver).toBeUndefined();
      pointer("pointerup", 10, 60);
      await vi.runAllTimersAsync();
      expect(saveOrder).not.toHaveBeenCalled();
      expect(drop).not.toHaveBeenCalled();
    });

    it("ends the announcement of a drag to the Agents section that it stopped", () => {
      startPlacementDrag({ sid: "a", mid: "m", from: "chats" });
      pressed("a");
      vi.advanceTimersByTime(HOLD_MS);
      expect(getActivePlacementDrag()).not.toBeNull(); // the hint shows while the row is held
      under(null);
      pointer("pointermove", 400, 400);
      pointer("pointerup", 400, 400);
      expect(getActivePlacementDrag()).toBeNull();
    });

    it("stops native dragstart from reaching an ancestor drag handle while hold-arrange owns the press", () => {
      const handle = document.createElement("div");
      handle.dataset.directionDragHandle = "a";
      const anchor = row("a");
      anchor.replaceWith(handle);
      handle.append(anchor);
      const handleDragStart = vi.fn();
      handle.addEventListener("dragstart", handleDragStart);
      pressed("a");
      const ev = new Event("dragstart", { bubbles: true, cancelable: true });
      handle.dispatchEvent(ev);
      expect(ev.defaultPrevented).toBe(true);
      expect(handleDragStart).not.toHaveBeenCalled();
      pointer("pointerup", 10, 10);
    });

    it("reorders pinned rows inside the same group on pointer drag and still drops across groups or cancels cleanly", () => {
      const onPinReorder = vi.fn();
      list.innerHTML = `
        <div data-pinned-conversations="" data-arrange-group=" pinned">
          <div data-arrange-group-head=" pinned">Pinned</div>
          <div data-direction-drag-item="a"><div data-direction-drag-handle="a"><a href="#a" data-group-row="a">A</a></div></div>
          <div data-direction-drag-item="b"><div data-direction-drag-handle="b"><a href="#b" data-group-row="b">B</a></div></div>
          <div data-direction-drag-item="c"><div data-direction-drag-handle="c"><a href="#c" data-group-row="c">C</a></div></div>
        </div>
        <div data-arrange-group="g:trip"><button data-arrange-group-head="g:trip">trip</button></div>
      `;
      const item = (id: string) => list.querySelector<HTMLElement>(`[data-direction-drag-item="${id}"]`)!;
      const link = (id: string) => list.querySelector<HTMLElement>(`[data-group-row="${id}"]`)!;
      vi.spyOn(item("a"), "getBoundingClientRect").mockReturnValue(DOMRect.fromRect({ x: 0, y: 0, width: 200, height: 32 }));
      vi.spyOn(item("b"), "getBoundingClientRect").mockReturnValue(DOMRect.fromRect({ x: 0, y: 32, width: 200, height: 32 }));
      vi.spyOn(item("c"), "getBoundingClientRect").mockReturnValue(DOMRect.fromRect({ x: 0, y: 64, width: 200, height: 32 }));

      // Drag a to lower half of c -> reorder ["b", "c", "a"]
      armHold(
        list,
        link("a"),
        new PointerEvent("pointerdown", { pointerId: 1, clientX: 10, clientY: 16 }),
        () => ROWS,
        drop,
        undefined,
        onPinReorder,
      );
      point('[data-group-row="c"]');
      pointer("pointermove", 10, 90);
      expect(link("a").dataset.arrangeLifted).toBe("");
      expect(item("c").dataset.arrangeOver).toBe("after");
      pointer("pointerup", 10, 90);
      expect(onPinReorder).toHaveBeenCalledWith(["b", "c", "a"]);
      expect(drop).not.toHaveBeenCalled();
      expect(link("a").dataset.arrangeLifted).toBeUndefined();
      expect(item("c").dataset.arrangeOver).toBeUndefined();

      // Drag a over c then press Escape -> cancels cleanly without reorder
      onPinReorder.mockClear();
      armHold(
        list,
        link("a"),
        new PointerEvent("pointerdown", { pointerId: 1, clientX: 10, clientY: 16 }),
        () => ROWS,
        drop,
        undefined,
        onPinReorder,
      );
      point('[data-group-row="c"]');
      pointer("pointermove", 10, 90);
      expect(link("a").dataset.arrangeLifted).toBe("");
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
      expect(link("a").dataset.arrangeLifted).toBeUndefined();
      expect(item("c").dataset.arrangeOver).toBeUndefined();
      pointer("pointerup", 10, 90);
      expect(onPinReorder).not.toHaveBeenCalled();

      // Drag a onto custom group head -> drops into group instead of reordering
      armHold(
        list,
        link("a"),
        new PointerEvent("pointerdown", { pointerId: 1, clientX: 10, clientY: 16 }),
        () => ROWS,
        drop,
        undefined,
        onPinReorder,
      );
      point('[data-arrange-group-head="g:trip"]');
      pointer("pointermove", 10, 120);
      expect(list.querySelector<HTMLElement>('[data-arrange-group-head="g:trip"]')!.dataset.arrangeOver).toBe("into");
      pointer("pointerup", 10, 120);
      expect(drop).toHaveBeenCalledWith("g:trip");
      expect(onPinReorder).not.toHaveBeenCalled();
      vi.advanceTimersByTime(1);
    });
  });

  it("Escape puts it back and saves nothing, and the release still opens nothing", () => {
    press("a");
    vi.advanceTimersByTime(HOLD_MS);
    under("c");
    pointer("pointermove", 10, 60);
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    expect(row("a").dataset.arrangeLifted).toBeUndefined();
    expect(row("c").dataset.arrangeOver).toBeUndefined();
    pointer("pointerup", 10, 60);
    const click = new MouseEvent("click", { bubbles: true, cancelable: true });
    row("a").dispatchEvent(click);
    expect(click.defaultPrevented).toBe(true);
    expect(saveOrder).not.toHaveBeenCalled();
  });

  it("a release outside the list's rows puts it back", () => {
    press("b");
    vi.advanceTimersByTime(HOLD_MS);
    under(null);
    pointer("pointermove", 400, 400);
    pointer("pointerup", 400, 400);
    expect(saveOrder).not.toHaveBeenCalled();
  });

  it("drops the move if the source becomes a temporary sidebar row during the hold", () => {
    const source = row("a");
    press("a");
    vi.advanceTimersByTime(HOLD_MS);
    under("b");
    pointer("pointermove", 10, 35);
    delete source.dataset.arrangeRow;
    pointer("pointerup", 10, 35);
    expect(saveOrder).not.toHaveBeenCalled();
    expect(source.dataset.arrangeLifted).toBeUndefined();
    expect(row("b").dataset.arrangeOver).toBeUndefined();
    vi.advanceTimersByTime(1);
  });
});
