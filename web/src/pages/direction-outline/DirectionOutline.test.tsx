// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { DOUBLE_PRESS_MS } from "../../lib/click-intent";
import { parseOutlineAnswer, parseOutlineNode, type OutlineAnswer, type OutlineClient, type OutlineNode, type OutlineQuery } from "../../lib/overview-outline";
import { DirectionOutline, OUTLINE_UNDO_MS, type DirectionOutlineProps } from "./DirectionOutline";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const NOW = new Date(2026, 11, 22, 15, 0);

function leaf(id: string, extra: Record<string, unknown> = {}) {
  return { id, direction_id: "d1", kind: "question", source_kind: "chat", title: `Item ${id}`, status: "concluded", revision: 1, read: false,
    updated_at: new Date(2026, 11, 22, 9, 5).toISOString(), source_conversation_id: "c1", source_message_anchor: `segment:${id}`, ...extra };
}

function answer(nodes: unknown[], extra: Record<string, unknown> = {}): OutlineAnswer {
  return parseOutlineAnswer({ group_by: "direction", view: "all", today: "2026-12-22",
    sections: [{ key: "d1", label: "Direction one", nodes: [{ id: "g1", kind: "group", title: "Group one", children: nodes }] }],
    counts: { all: nodes.length, unread: 1, read: 1, active_blocked: 1, cleared: 0 }, ...extra });
}

function fakeClient(first: OutlineAnswer) {
  const calls: string[] = [];
  const queries: OutlineQuery[] = [];
  let current = first;
  const client: OutlineClient = {
    list: vi.fn(async (q: OutlineQuery) => { queries.push(q); return current; }),
    add: vi.fn(),
    edit: vi.fn(async (id: string, e) => { calls.push(`edit ${id} ${e.title}`); return {} as never; }),
    ack: vi.fn(async (id: string, on: boolean) => { calls.push(`${on ? "ack" : "unack"} ${id}`); return {} as never; }),
    clear: vi.fn(async (id: string) => { calls.push(`clear ${id}`); return 1; }),
    restore: vi.fn(async (id: string) => { calls.push(`restore ${id}`); return 1; }),
    clearRead: vi.fn(async (d?: string) => { calls.push(`clear-read ${d ?? "*"}`); return 1; }),
    prompt: vi.fn(async () => ({ scope: "global", customInstructions: "", requireExplicitSubject: true, inherited: true, inheritedFrom: "default", updatedAt: null, effectivePrompt: "P" })),
    putPrompt: vi.fn(),
    resetPrompt: vi.fn(),
  } as unknown as OutlineClient;
  return { client, calls, queries, set: (a: OutlineAnswer) => { current = a; } };
}

let root: Root;
let host: HTMLDivElement;

beforeAll(async () => {
  await initI18n("en");
});
beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
});

async function render(props: Partial<DirectionOutlineProps> & { client: OutlineClient }) {
  await act(async () => {
    root.render(<DirectionOutline place="overview" onOpen={() => {}} now={() => NOW} {...props} />);
  });
}

const q = <T extends Element = HTMLElement>(sel: string) => host.querySelector<T & HTMLElement>(sel);
const press = async (el: Element | null) => act(async () => { (el as HTMLElement).click(); });
const wait = async (ms: number) => act(async () => { vi.advanceTimersByTime(ms); });

describe("DirectionOutline", () => {
  it("draws five tabs with counts, source icons, status marks and stamps", async () => {
    const f = fakeClient(answer([leaf("a"), leaf("b", { source_kind: "task", status: "interrupted" }), leaf("c", { read: true, status: "blocked" })]));
    await render({ client: f.client });
    const tabs = [...host.querySelectorAll('[role="radio"]')].map((t) => t.textContent);
    expect(tabs).toEqual(["All3", "Unread1", "Read1", "Active / blocked1", "Cleared"]);
    expect(q('[data-outline-node="a"] [data-outline-source]')?.dataset.outlineSource).toBe("chat");
    expect(q('[data-outline-node="b"] [data-outline-source]')?.dataset.outlineSource).toBe("task");
    expect(q('[data-outline-node="b"] [data-outline-status]')?.dataset.outlineStatus).toBe("interrupted");
    expect(q('[data-outline-node="c"] [data-outline-status]')?.dataset.outlineStatus).toBe("blocked");
    expect(q('[data-outline-node="a"]')?.textContent).toContain("09:05");
    expect(q('[data-outline-node="c"]')?.className).toContain("opacity-55");
    expect(q('[data-outline-node="c"] [data-outline-check]')?.dataset.outlineCheck).toBe("read");
    expect(f.queries[0]).toEqual({ direction: undefined, groupBy: "direction", view: "all" });
  });

  it("widens the main conversation's outline to every direction with Show all, and back", async () => {
    const f = fakeClient(answer([leaf("a")]));
    const onClose = vi.fn();
    const onCounts = vi.fn();
    await render({ client: f.client, place: "main-chat", direction: "", onClose, onCounts });
    expect(f.queries[0]).toEqual({ direction: "", groupBy: "day", view: "all" });
    expect(onCounts).toHaveBeenLastCalledWith(expect.objectContaining({ all: 1 }));
    await press([...host.querySelectorAll("button")].find((b) => b.textContent === "Show all")!);
    expect(f.queries.at(-1)).toEqual({ direction: undefined, groupBy: "direction", view: "all" });
    await press([...host.querySelectorAll("button")].find((b) => b.textContent === "This conversation only")!);
    expect(f.queries.at(-1)?.direction).toBe("");
    await press(q('[aria-label="Close outline"]'));
    expect(onClose).toHaveBeenCalled();
  });

  it("creates a group in the direction the form offers after Show all widens the main conversation's outline", async () => {
    // Review fix: the form opened on the main conversation must not keep its "" destination once the scope widens.
    const two = answer([leaf("a")], { sections: [
      { key: "d1", label: "Direction one", nodes: [{ id: "g1", kind: "group", title: "Group one", children: [leaf("a")] }] },
      { key: "d2", label: "Direction two", nodes: [{ id: "g2", kind: "group", title: "Group two", children: [leaf("b", { direction_id: "d2" })] }] },
    ] });
    for (const [label, first, expected] of [["one offered direction", answer([leaf("a")]), "d1"], ["two offered directions", two, "d1"]] as const) {
      const f = fakeClient(first);
      (f.client.add as ReturnType<typeof vi.fn>).mockResolvedValue({});
      await render({ client: f.client, place: "main-chat", direction: "" });
      await press(q("[data-outline-new-group]"));
      await press([...host.querySelectorAll("button")].find((b) => b.textContent === "Show all")!);
      expect(f.queries.at(-1)?.direction, label).toBeUndefined();
      const form = q("[data-outline-new-group-form]");
      expect(form, label).not.toBeNull();
      const select = form!.querySelector("select");
      expect(select?.value ?? "d1", label).toBe(expected);
      const input = form!.querySelector("input")!;
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Trip planning");
        input.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await act(async () => { form!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })); });
      expect(f.client.add, label).toHaveBeenCalledWith({ directionId: expected, kind: "group", title: "Trip planning" }, undefined);
      act(() => root.unmount());
      root = createRoot(host);
    }
  });

  it("offers no Show all or close outside a pinned outline", async () => {
    const f = fakeClient(answer([leaf("a")]));
    await render({ client: f.client, place: "direction-detail", direction: "d1" });
    expect([...host.querySelectorAll("button")].some((b) => b.textContent === "Show all")).toBe(false);
    expect(q('[aria-label="Close outline"]')).toBeNull();
  });

  it("asks the manager for the tab picked", async () => {
    const f = fakeClient(answer([leaf("a")]));
    await render({ client: f.client });
    await press(host.querySelectorAll('[role="radio"]')[4]);
    expect(f.queries.at(-1)?.view).toBe("cleared");
  });

  it("marks read on one press of ✓ only after the double-press window, and unread again", async () => {
    const f = fakeClient(answer([leaf("a")]));
    await render({ client: f.client });
    await press(q('[data-outline-node="a"] [data-outline-check]'));
    expect(f.calls).toEqual([]);
    f.set(answer([leaf("a", { read: true })]));
    await wait(DOUBLE_PRESS_MS);
    expect(f.calls).toEqual(["ack a"]);
    expect(q('[data-outline-node="a"] [data-outline-check]')?.dataset.outlineCheck).toBe("read");
    expect(q('[data-outline-node="a"]')?.className).toContain("opacity-55");
    await press(q('[data-outline-node="a"] [data-outline-check]'));
    await wait(DOUBLE_PRESS_MS);
    expect(f.calls.at(-1)).toBe("unack a");
  });

  it("reads and clears on a double press, shows Undo in place, and Undo puts it back unread", async () => {
    const f = fakeClient(answer([leaf("a"), leaf("b")]));
    await render({ client: f.client });
    const check = q('[data-outline-node="a"] [data-outline-check]');
    await press(check);
    await press(check);
    expect(f.calls).toEqual(["ack a", "clear a"]);
    expect(q('[data-outline-undo="a"]')).not.toBeNull();
    await press(q('[data-outline-undo="a"] button'));
    expect(f.calls).toEqual(["ack a", "clear a", "restore a", "unack a"]);
    expect(q('[data-outline-undo="a"]')).toBeNull();
  });

  it("clears one row with ×, and the Undo goes after five seconds", async () => {
    const f = fakeClient(answer([leaf("a")]));
    await render({ client: f.client });
    const before = f.queries.length;
    await press(q('[data-outline-node="a"] [aria-label="Clear"]'));
    expect(f.calls).toEqual(["clear a"]);
    expect(q('[data-outline-undo="a"]')).not.toBeNull();
    await wait(OUTLINE_UNDO_MS);
    expect(q('[data-outline-undo="a"]')).toBeNull();
    expect(f.queries.length).toBeGreaterThan(before);
  });

  it("opens the source conversation at its anchor on one press of the row, and edits on two", async () => {
    const f = fakeClient(answer([leaf("a")]));
    const onOpen = vi.fn();
    await render({ client: f.client, onOpen });
    await press(q('[data-outline-node="a"] [data-outline-open]'));
    await wait(DOUBLE_PRESS_MS);
    expect(onOpen).toHaveBeenCalledWith(expect.objectContaining({ conversation: "c1", at: "segment:a" }));
    onOpen.mockClear();
    const body = q('[data-outline-node="a"] [data-outline-open]');
    await press(body);
    await press(body);
    expect(onOpen).not.toHaveBeenCalled();
    const input = q<HTMLInputElement>('[data-outline-node="a"] input');
    expect(input?.value).toBe("Item a");
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      set.call(input, "Renamed");
      input!.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => { input!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })); });
    expect(f.calls).toEqual(["edit a Renamed"]);
  });

  it("restores a cleared row with ↩ and clears every read item", async () => {
    const f = fakeClient(answer([leaf("a", { cleared_at: "2026-12-22T01:00:00Z" })]));
    await render({ client: f.client });
    await press(q('[data-outline-node="a"] [aria-label="Put back in the outline"]'));
    expect(f.calls).toEqual(["restore a"]);
    await press([...host.querySelectorAll("button")].find((b) => b.textContent === "Clear all read")!);
    expect(f.calls.at(-1)).toBe("clear-read *");
  });

  it("opens a direction's details from its header and switches to the daily feed", async () => {
    const f = fakeClient(answer([leaf("a")]));
    const onOpenDirection = vi.fn();
    await render({ client: f.client, onOpenDirection });
    await press([...host.querySelectorAll("button")].find((b) => b.textContent === "Direction one")!);
    expect(onOpenDirection).toHaveBeenCalledWith("d1");
    await press([...host.querySelectorAll("button")].find((b) => b.textContent === "By day")!);
    expect(f.queries.at(-1)?.groupBy).toBe("day");
  });

  it("reads one direction as a daily feed on its detail page", async () => {
    const f = fakeClient(parseOutlineAnswer({ group_by: "day", direction_id: "d1", sections: [{ key: "today", nodes: [leaf("a")] }, { key: "yesterday", nodes: [] }, { key: "earlier", nodes: [] }] }));
    await render({ client: f.client, place: "direction-detail", direction: "d1" });
    expect(f.queries[0]).toEqual({ direction: "d1", groupBy: "day", view: "all" });
    const heads = [...host.querySelectorAll("[data-outline-section]")].map((s) => s.firstElementChild?.textContent);
    expect(heads).toEqual(["Today", "Yesterday", "Earlier"]);
  });

  it("picks a view in a radio group, not tabs, one keyboard stop with the counts", async () => {
    const f = fakeClient(answer([leaf("a")]));
    await render({ client: f.client });
    expect(host.querySelector('[role="tablist"], [role="tab"]')).toBeNull();
    const group = q('[role="radiogroup"]');
    expect(group?.getAttribute("aria-label")).toBe("Outline views");
    const radios = [...host.querySelectorAll<HTMLElement>('[role="radio"]')];
    expect(radios.map((r) => r.getAttribute("aria-checked"))).toEqual(["true", "false", "false", "false", "false"]);
    expect(radios.map((r) => r.tabIndex)).toEqual([0, -1, -1, -1, -1]);
    await act(async () => { radios[0]!.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true })); });
    expect(f.queries.at(-1)?.view).toBe("unread");
    expect(q('[data-outline-view="unread"]')?.getAttribute("aria-checked")).toBe("true");
  });

  it("gives every row-end icon button a 44 × 44 touch target", async () => {
    const f = fakeClient(answer([leaf("a"), leaf("b", { cleared_at: "2026-12-22T01:00:00Z" })]));
    await render({ client: f.client });
    for (const label of ["Mark read (press twice to clear)", "Rename", "Clear"]) {
      expect(q(`[data-outline-node="a"] [aria-label="${label}"]`)?.className).toContain("touch-hit");
    }
    expect(q('[data-outline-node="b"] [aria-label="Put back in the outline"]')?.className).toContain("touch-hit");
    await press(q('[data-outline-node="a"] [data-outline-check]'));
    await wait(DOUBLE_PRESS_MS);
    expect(q('[data-outline-node="a"] [data-outline-check]')?.className).toContain("touch-hit");
  });

  it("renames a group from a keyboard-reachable ✎", async () => {
    const f = fakeClient(answer([leaf("a")]));
    await render({ client: f.client });
    const pencil = q<HTMLButtonElement>('[data-outline-group] [data-outline-group-rename]');
    expect(pencil?.tagName).toBe("BUTTON");
    expect(pencil?.getAttribute("aria-label")).toBe("Rename group “Group one”");
    expect(pencil?.className).toContain("focus-visible:opacity-100");
    await press(pencil);
    const input = q<HTMLInputElement>("[data-outline-group] input");
    expect(input?.value).toBe("Group one");
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Renamed group");
      input!.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => { input!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })); });
    expect(f.calls).toEqual(["edit g1 Renamed group"]);
  });

  it("drops a pending Undo's reload when the view changes, so the old query never draws over the new one", async () => {
    const f = fakeClient(answer([leaf("a")]));
    await render({ client: f.client });
    await press(q('[data-outline-node="a"] [aria-label="Clear"]'));
    expect(q('[data-outline-undo="a"]')).not.toBeNull();
    await press(q('[data-outline-view="read"]'));
    expect(q('[data-outline-undo="a"]')).toBeNull();
    const reads = f.queries.length;
    await wait(OUTLINE_UNDO_MS);
    expect(f.queries.length).toBe(reads);
    expect(f.queries.at(-1)?.view).toBe("read");
  });

  it("reads with the query on screen when an Undo ends after the grouping changed", async () => {
    const f = fakeClient(answer([leaf("a")]));
    await render({ client: f.client });
    await press(q('[data-outline-node="a"] [aria-label="Clear"]'));
    await press([...host.querySelectorAll("button")].find((b) => b.textContent === "By day")!);
    await wait(OUTLINE_UNDO_MS);
    expect(f.queries.every((x, i) => i === 0 || x.groupBy === "day")).toBe(true);
  });

  it("puts the read mark back and reads again when the manager refuses it", async () => {
    const f = fakeClient(answer([leaf("a")]));
    let fail!: (e: Error) => void;
    f.client.ack = vi.fn(() => new Promise<never>((_, reject) => { fail = reject; }));
    await render({ client: f.client });
    await press(q('[data-outline-node="a"] [data-outline-check]'));
    await wait(DOUBLE_PRESS_MS);
    expect(q('[data-outline-node="a"] [data-outline-check]')?.dataset.outlineCheck).toBe("read");
    const reads = f.queries.length;
    await act(async () => { fail(new Error("refused")); });
    expect(q('[data-outline-node="a"] [data-outline-check]')?.dataset.outlineCheck).toBe("unread");
    expect(f.queries.length).toBe(reads + 1);
    expect(q('[role="alert"]')?.textContent).toBe("Couldn't save that change. The outline shows what was saved.");
  });

  it("puts the old title back and reads again when a rename is refused", async () => {
    const f = fakeClient(answer([leaf("a")]));
    f.client.edit = vi.fn(async () => { throw new Error("refused"); });
    await render({ client: f.client });
    await press(q('[data-outline-node="a"] [aria-label="Rename"]'));
    const input = q<HTMLInputElement>('[data-outline-node="a"] input');
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Renamed");
      input!.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const reads = f.queries.length;
    await act(async () => { input!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })); });
    expect(q('[data-outline-node="a"] [data-outline-open]')?.textContent).toBe("Item a");
    expect(f.queries.length).toBe(reads + 1);
    expect(q('[role="alert"]')).not.toBeNull();
  });

  it("restores only after a slow clear has landed, so Undo is never cleared again", async () => {
    const f = fakeClient(answer([leaf("a")]));
    let landed!: () => void;
    f.client.clear = vi.fn((id: string) => new Promise<number>((resolve) => { landed = () => { f.calls.push(`clear ${id}`); resolve(1); }; }));
    await render({ client: f.client });
    const check = q('[data-outline-node="a"] [data-outline-check]');
    await press(check);
    await press(check);
    await press(q('[data-outline-undo="a"] button'));
    expect(f.calls).toEqual(["ack a"]);
    await act(async () => { landed(); });
    expect(f.calls).toEqual(["ack a", "clear a", "restore a", "unack a"]);
  });

  it("names its manager on every read and change", async () => {
    const f = fakeClient(answer([leaf("a")]));
    await render({ client: f.client, manager: "m2" });
    expect(f.client.list).toHaveBeenLastCalledWith(expect.anything(), "m2");
    await press(q('[data-outline-node="a"] [aria-label="Clear"]'));
    expect(f.client.clear).toHaveBeenLastCalledWith("a", "m2");
    await press([...host.querySelectorAll("button")].find((b) => b.textContent === "Clear all read")!);
    expect(f.client.clearRead).toHaveBeenLastCalledWith(undefined, "m2");
    const reads = f.queries.length;
    await render({ client: f.client, manager: "m3" });
    expect(f.queries.length).toBe(reads + 1);
    expect(f.client.list).toHaveBeenLastCalledWith(expect.anything(), "m3");
  });

  it("drops in-flight list onCounts after unmount and fences post-write refreshes across manager switches and unmount", async () => {
    const onCounts = vi.fn();
    const listResolvers: Array<(a: OutlineAnswer) => void> = [];
    const f = fakeClient(answer([leaf("a", { read: true })]));
    f.client.list = vi.fn(() => new Promise<OutlineAnswer>((resolve) => { listResolvers.push(resolve); }));
    await render({ client: f.client, manager: "m1", onCounts });
    expect(listResolvers).toHaveLength(1);

    // Unmount before list settles: late response must not fire onCounts.
    act(() => root.unmount());
    await act(async () => { listResolvers[0](answer([leaf("a", { read: true })])); });
    expect(onCounts).not.toHaveBeenCalled();

    // Remount under m1, start clearRead (also rapid double-click) and ack, then switch to m2.
    root = createRoot(host);
    listResolvers.length = 0;
    let resolveAck!: () => void;
    let resolveClearRead!: () => void;
    f.client.list = vi.fn(async (_q, m) => answer([leaf(m === "m2" ? "b" : "a", { read: true })]));
    f.client.ack = vi.fn(() => new Promise<OutlineNode>((resolve) => { resolveAck = () => resolve(parseOutlineNode(leaf("a"))); }));
    f.client.clearRead = vi.fn(() => new Promise<number>((resolve) => { resolveClearRead = () => resolve(1); }));

    await render({ client: f.client, manager: "m1", onCounts });
    const clearBtn = [...host.querySelectorAll("button")].find((b) => b.textContent === "Clear all read")!;
    await act(async () => {
      clearBtn.click();
      clearBtn.click();
    });
    expect(f.client.clearRead).toHaveBeenCalledTimes(1);

    const checkBtn = q('[data-outline-node="a"] [data-outline-check]')!;
    await act(async () => { checkBtn.click(); });
    await act(async () => { vi.advanceTimersByTime(DOUBLE_PRESS_MS); });
    expect(f.client.ack).toHaveBeenCalledTimes(1);

    // Switch manager to m2 while m1's ack and clearRead are still in flight.
    await render({ client: f.client, manager: "m2", onCounts });
    const listCountAfterSwitch = (f.client.list as ReturnType<typeof vi.fn>).mock.calls.length;

    // Superseded m1 writes settle: must not trigger extra refreshes on m2.
    await act(async () => {
      resolveAck();
      resolveClearRead();
    });
    expect((f.client.list as ReturnType<typeof vi.fn>).mock.calls.length).toBe(listCountAfterSwitch);
  });

  it("preserves manager-generation and unmount fencing across bounded deterministic seeded interleavings", async () => {
    const { runMbtAsync } = await import("../../test/mbt-engine");

    type Deferred<T = unknown> = { promise: Promise<T>; resolve: (v: T) => void; reject: (e: unknown) => void };
    const mkDeferred = <T = unknown>(): Deferred<T> => {
      let resolve!: (v: T) => void;
      let reject!: (e: unknown) => void;
      const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
      return { promise, resolve, reject };
    };

    type PendingOp =
      | { id: number; kind: "list"; seq: number; manager: "m1" | "m2"; deferred: Deferred<OutlineAnswer> }
      | { id: number; kind: "ack"; gen: number; manager: "m1" | "m2"; deferred: Deferred<OutlineNode> }
      | { id: number; kind: "clear_read"; gen: number; manager: "m1" | "m2"; deferred: Deferred<number> };

    type Action =
      | { kind: "switch_manager"; manager: "m1" | "m2" }
      | { kind: "click_ack" }
      | { kind: "click_clear_read" }
      | { kind: "unmount" }
      | { kind: "settle"; id: number; outcome: "ok" | "error" | "not_found" };

    interface ModelState {
      mounted: boolean;
      manager: "m1" | "m2";
      managerGen: number;
      listSeq: number;
      clearReadInFlight: boolean;
      readyForManager: boolean;
      countsCalls: number;
      nextId: number;
      pending: PendingOp[];
    }

    const cov = {
      staleListAfterSwitchDropped: 0,
      staleListAfterUnmountDropped: 0,
      staleAckAfterSwitchNoRefresh: 0,
      staleClearReadAfterSwitchNoRefresh: 0,
      staleWriteAfterUnmountNoRefresh: 0,
      duplicateClearReadSuppressed: 0,
      staleError404Dropped: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      const rawLists: Array<{ manager: string; deferred: Deferred<OutlineAnswer> }> = [];
      const rawAcks: Array<{ manager: string; deferred: Deferred<OutlineNode> }> = [];
      const rawClearReads: Array<{ manager: string; deferred: Deferred<number> }> = [];
      const queuedAckGens: number[] = [];
      let countsCalls = 0;

      const onCounts = () => { countsCalls++; };
      const client = {
        list: vi.fn((_q: unknown, m?: string) => {
          const d = mkDeferred<OutlineAnswer>();
          rawLists.push({ manager: m ?? "", deferred: d });
          return d.promise;
        }),
        ack: vi.fn((_id: string, _on: boolean, m?: string) => {
          const d = mkDeferred<OutlineNode>();
          rawAcks.push({ manager: m ?? "", deferred: d });
          return d.promise;
        }),
        clearRead: vi.fn((_scope?: string, m?: string) => {
          const d = mkDeferred<number>();
          rawClearReads.push({ manager: m ?? "", deferred: d });
          return d.promise;
        }),
        add: vi.fn(),
        edit: vi.fn(),
        clear: vi.fn(),
        restore: vi.fn(),
        prompt: vi.fn(),
        putPrompt: vi.fn(),
        resetPrompt: vi.fn(),
      } as unknown as OutlineClient;

      const model: import("../../test/mbt-engine").AsyncMbtModel<ModelState, Action, { countsCalls: number; extraLists: number; extraClearReads: number }> = {
        name: "direction-outline-manager-unmount-fence",
        async initial() {
          rawLists.length = 0;
          rawAcks.length = 0;
          rawClearReads.length = 0;
          queuedAckGens.length = 0;
          countsCalls = 0;
          act(() => root.unmount());
          root = createRoot(host);
          await render({ client, manager: "m1", onCounts });
          const first = rawLists.shift()!;
          return {
            mounted: true,
            manager: "m1",
            managerGen: 1,
            listSeq: 1,
            clearReadInFlight: false,
            readyForManager: false,
            countsCalls: 0,
            nextId: 2,
            pending: [{ id: 1, kind: "list", seq: 1, manager: "m1", deferred: first.deferred }],
          };
        },
        actions(s, rng) {
          const list: Action[] = [];
          if (s.mounted) {
            list.push({ kind: "switch_manager", manager: s.manager === "m1" ? "m2" : "m1" });
            if (s.readyForManager) {
              list.push({ kind: "click_ack" });
              list.push({ kind: "click_clear_read" });
              if (s.clearReadInFlight) list.push({ kind: "click_clear_read" });
            }
            if (s.pending.length > 0 && rng.bool(0.2)) list.push({ kind: "unmount" });
          }
          for (const op of s.pending) {
            list.push({ kind: "settle", id: op.id, outcome: rng.pick(["ok", "ok", "error", "not_found"] as const) });
          }
          return list;
        },
        async step(prev, action) {
          const s: ModelState = {
            ...prev,
            pending: [...prev.pending],
          };

          if (action.kind === "switch_manager" && s.mounted) {
            s.manager = action.manager;
            s.managerGen++;
            s.listSeq++;
            s.readyForManager = false;
            s.clearReadInFlight = false;
            await render({ client, manager: action.manager, onCounts });
            const nextList = rawLists.shift();
            if (!nextList || nextList.manager !== action.manager) throw new Error(`expected list for ${action.manager}`);
            s.pending.push({ id: s.nextId++, kind: "list", seq: s.listSeq, manager: action.manager, deferred: nextList.deferred });
          } else if (action.kind === "click_ack" && s.mounted && s.readyForManager) {
            const btn = host.querySelector<HTMLElement>(`[data-outline-node="row-${s.manager}"] [data-outline-check]`);
            if (btn) {
              queuedAckGens.push(s.managerGen);
              await act(async () => { btn.click(); });
              await act(async () => { vi.advanceTimersByTime(DOUBLE_PRESS_MS); });
              // Only the first queued ack on this node starts immediately; subsequent ones wait in serial().
              if (rawAcks.length > 0) {
                const raw = rawAcks.shift()!;
                const ackGen = queuedAckGens.shift()!;
                s.pending.push({ id: s.nextId++, kind: "ack", gen: ackGen, manager: raw.manager as "m1" | "m2", deferred: raw.deferred });
              }
            }
          } else if (action.kind === "click_clear_read" && s.mounted && s.readyForManager) {
            const btn = [...host.querySelectorAll("button")].find((b) => b.textContent === "Clear all read");
            if (btn && !btn.disabled) {
              if (s.clearReadInFlight) {
                cov.duplicateClearReadSuppressed++;
                await act(async () => { btn.click(); });
              } else {
                s.clearReadInFlight = true;
                await act(async () => { btn.click(); });
                const raw = rawClearReads.shift();
                if (!raw) throw new Error("expected clearRead call");
                s.pending.push({ id: s.nextId++, kind: "clear_read", gen: s.managerGen, manager: s.manager, deferred: raw.deferred });
              }
            }
          } else if (action.kind === "unmount" && s.mounted) {
            s.mounted = false;
            s.listSeq++;
            act(() => root.unmount());
          } else if (action.kind === "settle") {
            const idx = s.pending.findIndex((p) => p.id === action.id);
            const op = s.pending.splice(idx, 1)[0]!;
            if (op.kind === "list") {
              const live = s.mounted && op.seq === s.listSeq;
              if (!live) {
                if (!s.mounted) cov.staleListAfterUnmountDropped++;
                else cov.staleListAfterSwitchDropped++;
              }
              if (action.outcome === "ok") {
                const ans = answer([leaf(`row-${op.manager}`, { read: true })]);
                await act(async () => { op.deferred.resolve(ans); });
                if (live) {
                  s.readyForManager = true;
                  s.countsCalls++;
                }
              } else {
                if (!live && action.outcome === "not_found") cov.staleError404Dropped++;
                await act(async () => { op.deferred.reject(new Error(action.outcome)); });
              }
            } else if (op.kind === "ack") {
              const live = s.mounted && op.gen === s.managerGen;
              if (!live) {
                if (!s.mounted) cov.staleWriteAfterUnmountNoRefresh++;
                else cov.staleAckAfterSwitchNoRefresh++;
              }
              if (action.outcome === "ok") {
                await act(async () => { op.deferred.resolve(parseOutlineNode(leaf(`row-${op.manager}`))); });
              } else {
                if (!live && action.outcome === "not_found") cov.staleError404Dropped++;
                await act(async () => { op.deferred.reject(new Error(action.outcome)); });
              }
              // Drain any queued serial ack or live refresh emitted by this settlement.
              while (rawAcks.length > 0) {
                const nextAck = rawAcks.shift()!;
                const ackGen = queuedAckGens.shift()!;
                s.pending.push({ id: s.nextId++, kind: "ack", gen: ackGen, manager: nextAck.manager as "m1" | "m2", deferred: nextAck.deferred });
              }
              if (live) {
                while (rawLists.length > 0) {
                  const nextList = rawLists.shift()!;
                  s.listSeq++;
                  s.pending.push({ id: s.nextId++, kind: "list", seq: s.listSeq, manager: nextList.manager as "m1" | "m2", deferred: nextList.deferred });
                }
              }
            } else if (op.kind === "clear_read") {
              const live = s.mounted && op.gen === s.managerGen;
              if (!live) {
                if (!s.mounted) cov.staleWriteAfterUnmountNoRefresh++;
                else cov.staleClearReadAfterSwitchNoRefresh++;
              }
              if (live) s.clearReadInFlight = false;
              if (action.outcome === "ok") {
                await act(async () => { op.deferred.resolve(1); });
              } else {
                if (!live && action.outcome === "not_found") cov.staleError404Dropped++;
                await act(async () => { op.deferred.reject(new Error(action.outcome)); });
              }
              if (live) {
                while (rawLists.length > 0) {
                  const nextList = rawLists.shift()!;
                  s.listSeq++;
                  s.pending.push({ id: s.nextId++, kind: "list", seq: s.listSeq, manager: nextList.manager as "m1" | "m2", deferred: nextList.deferred });
                }
              }
            }
          }

          return {
            state: s,
            observed: {
              countsCalls,
              extraLists: rawLists.length,
              extraClearReads: rawClearReads.length,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.extraLists !== 0) errs.push(`spurious list() calls after switch/unmount: ${observed.extraLists}`);
          if (observed.extraClearReads !== 0) errs.push(`duplicate clearRead() calls: ${observed.extraClearReads}`);
          if (observed.countsCalls !== stateAfter.countsCalls) {
            errs.push(`onCounts calls ${observed.countsCalls} != expected ${stateAfter.countsCalls}`);
          }
          return errs;
        },
      };

      return runMbtAsync(model, seed, { steps });
    };

    for (let seed = 6001; seed <= 6040; seed++) {
      const res = await runSeed(seed, 35);
      if (!res.ok) {
        const trace = res.steps.map((st) => `${st.index}: ${JSON.stringify(st.action)}`).join("\n");
        expect.fail(`seed ${seed} failed at step ${res.violation?.stepIndex}: ${res.violation?.message}\n${trace}`);
      }
    }

    expect(cov.staleListAfterSwitchDropped).toBeGreaterThan(0);
    expect(cov.staleListAfterUnmountDropped).toBeGreaterThan(0);
    expect(cov.staleAckAfterSwitchNoRefresh).toBeGreaterThan(0);
    expect(cov.staleClearReadAfterSwitchNoRefresh).toBeGreaterThan(0);
    expect(cov.staleWriteAfterUnmountNoRefresh).toBeGreaterThan(0);
    expect(cov.duplicateClearReadSuppressed).toBeGreaterThan(0);
    expect(cov.staleError404Dropped).toBeGreaterThan(0);
  });
});
