// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { rewindTargetForItem } from "../../lib/rewind-edit";
import { rewindToPoint } from "../../lib/rewind-points";
import type { Item, Session } from "../../lib/types";
import RewindPicker, { type RewindRequest } from "./RewindPicker";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = (n: number) => new Date(Date.UTC(2026, 11, 24, 8, n)).toISOString();
const item = (id: string, seq: number, over: Partial<Item>): Item => ({ id, seq, role: "user", kind: "text", ts: at(seq), ...over }) as Item;
const newest: Item[] = [
  item("own#0", 11, { text: "my question" }),
  item("ownA#0", 12, { role: "assistant", text: "an answer" }),
  item("sup#0", 13, { text: "raw", source: { kind: "supervision", title: "Fix the build" } }),
  item("supA#0", 14, { role: "assistant", text: "checked" }),
];
const older: Item[] = [
  item("old#0", 1, { text: "an early question", before_compact: true }),
  item("oldA#0", 2, { role: "assistant", text: "early answer", before_compact: true }),
  item("rel#0", 3, { text: "from elsewhere", before_compact: true, source: { kind: "conversation", conversation_id: "c2", title: "Other" } }),
];
const session = (over: Partial<Session> = {}): Session => ({
  machine_id: "m1", session_id: "s1", assistant: true, agent: "claude", state: "idle", status: "idle", can_fork: true,
  capabilities: { read: true, send: true, rewind: true, edit_in_place: true, rewind_any_point: true }, ...over,
}) as unknown as Session;

let root: Root;
let host: HTMLDivElement;
let preview: Record<string, unknown> | { status: number; code: string };
let posts: Record<string, unknown>[];
let pages: string[];
let hub: { newest: Item[]; history: string };

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  preview = { target_item_id: "sup#0", turns: 1, supervision: 1, boundary: "supA" };
  posts = [];
  pages = [];
  hub = { newest, history: "h1" };
  vi.stubGlobal("matchMedia", (q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const u = new URL(String(url), "http://localhost");
    let body: unknown = {};
    let status = 200;
    if (u.pathname.endsWith("/items")) {
      pages.push(u.search);
      body = u.searchParams.get("before_seq") ? { items: older, has_more: false, history: hub.history } : { items: hub.newest, has_more: true, history: hub.history };
    } else if (init?.method === "POST") {
      posts.push(JSON.parse(String(init.body)) as Record<string, unknown>);
      if ("status" in preview) { status = preview.status as number; body = { code: preview.code, error: "no" }; } else body = preview;
    }
    return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  }));
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const settle = () => act(async () => { for (let i = 0; i < 8; i++) await new Promise((r) => setTimeout(r, 0)); });
async function show(node: ReactNode) {
  act(() => root.render(node));
  await settle();
}
const rows = () => [...document.querySelectorAll<HTMLElement>("[data-rewind-row]")];
const button = (words: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === words);
const click = async (el: HTMLElement | undefined | null) => { expect(el).toBeTruthy(); act(() => el!.click()); await settle(); };
const dialog = (over: Partial<Parameters<typeof RewindPicker>[0]> = {}) => (
  <RewindPicker mid="m1" sid="s1" session={session()} speaker="Persona" liveItems={newest} history="h1" onRewind={async () => {}} onClose={() => {}} {...over} />
);

describe("RewindPicker", () => {
  it("lists the turns newest first with their source, and rewinds the chosen one once confirmed", async () => {
    const asked: RewindRequest[] = [];
    let closed = 0;
    await show(dialog({ onRewind: async (r) => { asked.push(r); }, onClose: () => { closed++; } }));
    expect(rows().map((r) => [r.dataset.rewindRow, r.dataset.source])).toEqual([["sup#0", "supervision"], ["own#0", "you"]]);
    expect(rows()[0].textContent).toContain(t("chat-rewind-list.source_supervision"));
    expect(rows()[0].textContent).toContain("Fix the build");
    await click(rows()[0].querySelector("button"));
    const text = document.querySelector("[data-rewind-confirm]")!.textContent!;
    expect(text).toContain(t("chat-rewind-list.removes", { count: 1 }));
    expect(text).toContain([t("chat-rewind-list.supervision", { count: 1 }), t("chat-rewind-list.not_sent_again")].join(" "));
    expect(text).toContain(t("chat-rewind-list.not_undone"));
    expect(asked).toEqual([]);
    await click(button(t("chat-rewind-list.rewind")));
    expect(asked).toEqual([{ kind: "point", itemId: "sup#0", text: "", stop: false, history: "h1", boundary: "supA" }]);
    expect(closed).toBe(1);
  });

  it("says that what the messages told comes up again only when the hub does that", async () => {
    preview = { target_item_id: "sup#0", turns: 1, supervision: 1, told_again: true };
    await show(dialog());
    await click(rows()[0].querySelector("button"));
    const text = document.querySelector("[data-rewind-confirm]")!.textContent!;
    expect(text).toContain([t("chat-rewind-list.supervision", { count: 1 }), t("chat-rewind-list.told_again")].join(" "));
    expect(text).not.toContain(t("chat-rewind-list.not_sent_again"));
  });

  it("hands the owner's words back only for the owner's message", async () => {
    const asked: RewindRequest[] = [];
    preview = { target_item_id: "own#0", turns: 2, supervision: 1 };
    await show(dialog({ start: "own#0", onRewind: async (r) => { asked.push(r); } }));
    await click(button(t("chat-rewind-list.rewind")));
    expect(asked[0]).toMatchObject({ itemId: "own#0", text: "my question" });
  });

  it("loads older turns and offers a branch where the context cannot be resumed", async () => {
    const forked: string[] = [];
    await show(dialog({ onFork: (id) => { forked.push(id); } }));
    await click(button(t("chat-rewind-list.load_older")));
    expect(pages[1]).toContain("before_seq=11");
    expect(rows().map((r) => r.dataset.rewindRow)).toEqual(["sup#0", "own#0", "rel#0", "old#0"]);
    const relayed = rows()[2];
    expect(relayed.getAttribute("aria-disabled")).toBeNull(); // its branch button works
    const branch = relayed.querySelector("button")!;
    expect(branch.getAttribute("aria-label")).toContain("from elsewhere"); // which turn, for a reader that hears only the button
    expect(branch.className).toContain("min-h-11");
    expect(relayed.textContent).toContain(t("chat-rewind-list.blocked_before_compact"));
    expect(rows()[3].querySelector("button")).toBeNull(); // nothing before the first turn to branch from
    await click(relayed.querySelector("button"));
    expect(forked).toEqual(["oldA#0"]);
  });

  it("stops a running turn, and says what waits", async () => {
    const asked: RewindRequest[] = [];
    preview = { target_item_id: "sup#0", turns: 1, working: true, waiting: 2 };
    await show(dialog({ start: "sup#0", session: session({ state: "working" } as Partial<Session>), onRewind: async (r) => { asked.push(r); } }));
    const text = document.querySelector("[data-rewind-confirm]")!.textContent!;
    expect(text).toContain(t("chat-rewind-list.working", { name: "Persona" }));
    expect(text).toContain(t("chat-rewind-list.waiting", { count: 2 }));
    await click(button(t("chat-rewind-list.stop_and_rewind")));
    expect(asked[0]).toMatchObject({ kind: "point", stop: true });
  });

  it("shows the earlier point a reply moves to and rewinds exactly there", async () => {
    const asked: RewindRequest[] = [];
    preview = { target_item_id: "own#0", moved: true, turns: 2 };
    await show(dialog({ start: "supA#0", onRewind: async (r) => { asked.push(r); } }));
    expect(document.querySelector("[data-rewind-confirm]")!.textContent).toContain(t("chat-rewind-list.point_moved"));
    expect(document.querySelector("[data-rewind-point]")!.textContent).toContain("my question");
    await click(button(t("chat-rewind-list.rewind")));
    expect(asked[0]).toMatchObject({ itemId: "own#0", text: "" });
  });

  it("does not offer the rewind when the point cannot be checked, and checks again on request", async () => {
    preview = { status: 409, code: "rewind_mismatch" };
    await show(dialog({ start: "sup#0" }));
    expect(button(t("chat-rewind-list.rewind"))).toBeUndefined();
    preview = { target_item_id: "sup#0", turns: 1 };
    await click(button(t("chat-rewind-list.check_again")));
    expect(button(t("chat-rewind-list.rewind"))).toBeTruthy();
  });

  it("offers only the owner's messages where any point is not supported, and asks for no preview", async () => {
    const asked: RewindRequest[] = [];
    const caps = { read: true, send: true, rewind: true, edit_in_place: true };
    await show(dialog({ session: session({ agent: "codex", capabilities: caps } as Partial<Session>), onRewind: async (r) => { asked.push(r); } }));
    expect(rows()[0].dataset.blocked).toBe("not_yours");
    expect(rows()[0].textContent).toContain(t("chat-rewind-list.blocked_not_yours"));
    await click(rows()[1].querySelector("button"));
    expect(posts).toEqual([]);
    expect(document.querySelector("[data-rewind-confirm]")!.textContent).toContain(t("chat-rewind-list.removes", { count: 2 }));
    await click(button(t("chat-rewind-list.rewind")));
    expect(asked[0]).toMatchObject({ kind: "own_message", itemId: "own#0" });
  });

  it("leads from a message's confirmation to the list of every turn", async () => {
    await show(dialog({ start: "supA#0" }));
    expect(pages).toEqual([]);
    await click(button(t("chat-rewind-list.back")));
    expect(rows().map((r) => r.dataset.rewindRow)).toEqual(["sup#0", "own#0"]);
    expect(pages).toHaveLength(1);
  });

  it("moves through the rows with the arrow keys", async () => {
    await show(dialog());
    const press = (key: string) => act(() => { document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true })); });
    expect(document.activeElement!.closest('[role="dialog"]')).toBeTruthy(); // the dialog takes the focus as it opens
    press("ArrowDown");
    expect(document.activeElement).toBe(rows()[0].querySelector("button"));
    press("ArrowDown");
    expect(document.activeElement).toBe(rows()[1].querySelector("button"));
  });

  // MF: the chat moved on behind the open confirmation, and the rewind took what had never been shown.
  const added: Item[] = [...newest, item("rel2#0", 15, { text: "one more", source: { kind: "conversation", conversation_id: "c3", title: "Late" } })];
  for (const [what, over] of [
    ["a turn was added, the token the same", { liveItems: added }],
    ["the transcript was rewritten", { liveItems: added, history: "h2" }],
    ["a turn started running", { session: session({ state: "working", status: "working" } as Partial<Session>) }],
  ] as const) {
    it(`checks again before it can be confirmed when ${what}`, async () => {
      const asked: RewindRequest[] = [];
      const open = (more: Partial<Parameters<typeof RewindPicker>[0]> = {}) => dialog({ start: "sup#0", onRewind: async (r) => { asked.push(r); }, ...more });
      await show(open());
      expect(document.querySelector("[data-rewind-changed]")).toBeNull();
      preview = { target_item_id: "sup#0", turns: 2, supervision: 1, relayed: 1, boundary: "rel2" };
      act(() => root.render(open(over)));
      const confirm = button(t("chat-rewind-list.rewind"))!;
      expect(confirm.disabled).toBe(true); // the old numbers cannot be confirmed any more
      act(() => confirm.click());
      expect(asked).toEqual([]);
      await settle();
      expect(posts).toHaveLength(2);
      const text = document.querySelector("[data-rewind-confirm]")!.textContent!;
      expect(text).toContain(t("chat-rewind-list.changed"));
      expect(text).toContain(t("chat-rewind-list.removes", { count: 2 }));
      await click(button(t("chat-rewind-list.rewind")));
      expect(asked).toMatchObject([{ itemId: "sup#0", history: "history" in over ? over.history : "h1", boundary: "rel2" }]);
    });
  }

  it("is refused for a turn the browser has not got yet, and counts again", async () => {
    const send = async (r: RewindRequest) => { if (r.kind === "point") await rewindToPoint("m1", "s1", r.itemId, r); };
    await show(dialog({ start: "sup#0", onRewind: send }));
    const counted = preview;
    preview = { status: 409, code: "rewind_mismatch" };
    await click(button(t("chat-rewind-list.rewind")));
    expect(posts.at(-1)).toMatchObject({ target_item_id: "sup#0", restore: "conversation", expected_boundary: "supA" });
    expect(document.querySelector('[role="dialog"]')!.textContent).toContain(t("chat-rewind-list.error_changed"));
    preview = { ...counted, turns: 2, boundary: "late" };
    await click(button(t("chat-rewind-list.check_again")));
    expect(document.querySelector("[data-rewind-confirm]")!.textContent).toContain(t("chat-rewind-list.removes", { count: 2 }));
    await click(button(t("chat-rewind-list.rewind")));
    expect(posts.at(-1)).toMatchObject({ restore: "conversation", expected_boundary: "late" });
  });

  it("is held to the transcript it was checked against, not to the one at the press", async () => {
    const asked: RewindRequest[] = [];
    let release = () => {};
    await show(dialog({ start: "sup#0", history: "h1", onRewind: (r) => { asked.push(r); return new Promise<void>((done) => { release = done; }); } }));
    await click(button(t("chat-rewind-list.rewind")));
    // its own rewind rewrites the transcript: nothing is asked again while it runs
    act(() => root.render(dialog({ start: "sup#0", history: "h2", onRewind: async () => {} })));
    await settle();
    expect(posts).toHaveLength(1);
    expect(asked).toMatchObject([{ history: "h1" }]);
    release();
  });

  it("lets a running turn go on: only its own steps came, and they go with it", async () => {
    const working = session({ state: "working", status: "working" } as Partial<Session>);
    preview = { target_item_id: "sup#0", turns: 1, working: true };
    await show(dialog({ start: "sup#0", session: working }));
    await show(dialog({ start: "sup#0", session: working, liveItems: [...newest, item("step#0", 15, { role: "assistant", kind: "tool_use", tool_name: "Bash" })] }));
    expect(posts).toHaveLength(1);
    expect(button(t("chat-rewind-list.stop_and_rewind"))!.disabled).toBe(false);
  });

  // MF: a message of an earlier page was counted and rewound in the chat's own window, which does not hold it.
  it("counts and rewinds a message of an earlier page in the list's own pages where any point is not supported", async () => {
    const caps = { read: true, send: true, rewind: true, edit_in_place: true };
    const early: Item[] = older.map((it) => ({ ...it, before_compact: undefined }));
    vi.mocked(fetch).mockImplementation(async (url) => {
      const before = new URL(String(url), "http://localhost").searchParams.get("before_seq");
      return new Response(JSON.stringify(before ? { items: early, has_more: false, history: "h1" } : { items: newest, has_more: true, history: "h1" }), { status: 200, headers: { "Content-Type": "application/json" } });
    });
    const asked: RewindRequest[] = [];
    await show(dialog({ session: session({ agent: "codex", capabilities: caps } as Partial<Session>), onRewind: async (r) => { asked.push(r); } }));
    await click(button(t("chat-rewind-list.load_older")));
    await click(rows().find((r) => r.dataset.rewindRow === "old#0")!.querySelector("button"));
    expect(document.querySelector("[data-rewind-confirm]")!.textContent).toContain(t("chat-rewind-list.removes", { count: 4 }));
    await click(button(t("chat-rewind-list.rewind")));
    expect(asked[0]).toMatchObject({ kind: "own_message", itemId: "old#0", history: "h1" });
    expect(asked[0].kind === "own_message" && rewindTargetForItem(asked[0].items, "old#0")).toMatchObject({ prompt: "an early question", occurrence: 1, targetItemId: "old#0" });
    expect(rewindTargetForItem(newest, "old#0")).toBeNull(); // the chat's window alone cannot name it
  });

  it("reads the list again when the chat moves on, and keeps the earlier pages", async () => {
    await show(dialog());
    await click(button(t("chat-rewind-list.load_older")));
    hub.newest = added;
    await show(dialog({ liveItems: added }));
    expect(rows().map((r) => r.dataset.rewindRow)).toEqual(["rel2#0", "sup#0", "own#0", "rel#0", "old#0"]);
    // another transcript: what was read before is not part of it
    hub = { newest, history: "h2" };
    await show(dialog({ history: "h2" }));
    expect(rows().map((r) => r.dataset.rewindRow)).toEqual(["sup#0", "own#0"]);
  });

  it("offers the whole turn from a reply in it, with the message that started it", async () => {
    const asked: RewindRequest[] = [];
    preview = { target_item_id: "supA#0", mid_turn: true, turns: 0 };
    await show(dialog({ start: "supA#0", onRewind: async (r) => { asked.push(r); } }));
    preview = { target_item_id: "sup#0", turns: 1, supervision: 1 };
    await click(button(t("chat-rewind-list.whole_turn", { source: t("chat-rewind-list.source_supervision") })));
    expect(posts.at(-1)).toEqual({ target_item_id: "sup#0", restore: "preview" });
    await click(button(t("chat-rewind-list.rewind")));
    expect(asked).toMatchObject([{ itemId: "sup#0", text: "" }]);
  });

  it("blocks same-tick back/close while rewind is already submitted and ignores stale onRewind after unmount", async () => {
    let resolveRewind!: () => void;
    const onRewind = vi.fn(() => new Promise<void>((r) => { resolveRewind = r; }));
    const onClose = vi.fn();
    await show(dialog({ start: "sup#0", onRewind, onClose }));

    const confirmBtn = document.querySelector<HTMLButtonElement>('[data-testid="rewind-confirm"]')!;
    const backBtn = document.querySelector<HTMLButtonElement>('[data-testid="rewind-choose"]')!;
    // Same-tick click on Rewind followed immediately by Choose another turn must keep confirmation mounted.
    act(() => {
      confirmBtn.click();
      backBtn.click();
    });
    expect(onRewind).toHaveBeenCalledTimes(1);
    expect(document.querySelector("[data-rewind-confirm]")).not.toBeNull();

    // Unmount before onRewind settles: late resolution must NOT invoke onClose.
    act(() => root.unmount());
    await act(async () => { resolveRewind(); });
    await settle();
    expect(onClose).not.toHaveBeenCalled();
  });
});
