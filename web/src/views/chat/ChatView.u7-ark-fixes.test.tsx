// @vitest-environment jsdom
// U7 ARK review remediations in the live ChatView: previews and optimistic cuts never mutate the shared feed store,
// settled fallback cards survive later turns, before-clear history ignores the active floor, and cleared pre-clear
// cards do not settle after a new turn.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FeedItem } from "../../lib/feed";
import type { BranchSummary, Item, Session } from "../../lib/types";
import type { Transcript } from "./useTranscript";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
  (g.CSS as { escape?: (s: string) => string } | undefined) ?? (g.CSS = {});
  (g.CSS as { escape?: (s: string) => string }).escape ??= (s: string) => s;
});

const transcriptState = vi.hoisted(() => {
  const initial: Transcript = {
    items: [],
    loading: false,
    firstRead: true,
    error: "",
    hasMore: false,
    loadingEarlier: false,
    streaming: "",
    streamEnded: false,
    notLive: false,
    history: "h1",
    replaceEpoch: 0,
    tailBranches: [],
    beforeClear: false,
    clearFloorSeq: undefined,
    loadEarlier: async () => undefined,
    expandFold: async () => true,
    reload: () => {},
  };
  let current: Transcript = initial;
  const listeners = new Set<() => void>();
  return {
    get: () => current,
    subscribe: (listener: () => void) => {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
    reset(patch: Partial<Transcript> = {}) {
      current = { ...initial, ...patch };
    },
    update(patch: Partial<Transcript>) {
      current = { ...current, ...patch };
      listeners.forEach((listener) => listener());
    },
    clearListeners() {
      listeners.clear();
    },
  };
});

const control = vi.hoisted(() => ({
  onState: undefined as ((next: unknown) => void) | undefined,
  loadFeed: [] as string[],
  loadBeforeClear: [] as string[],
}));

vi.mock("./useTranscript", async () => {
  const { useSyncExternalStore } = await import("react");
  return {
    useTranscript: () => useSyncExternalStore(transcriptState.subscribe, transcriptState.get, transcriptState.get),
  };
});
vi.mock("../../lib/panel", async (orig) => ({ ...(await orig<typeof import("../../lib/panel")>()), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("./RewindEditController", () => ({
  default: ({ onState }: { onState: (next: unknown) => void }) => {
    control.onState = onState;
    return null;
  },
}));
vi.mock("../../lib/feed", async (orig) => {
  const real = await orig<typeof import("../../lib/feed")>();
  return {
    ...real,
    loadFeed: async (conversation: string) => { control.loadFeed.push(conversation); },
    loadToday: async () => {},
    loadBeforeClearFeed: async (conversation: string) => { control.loadBeforeClear.push(conversation); },
  };
});

const { ChatView } = await import("../shell/chat/ChatView");
const { getFeedState, receiveFeedItems, setFeedClearFloor, setFeedClearFloorSeq } = await import("../../lib/feed");
const { getState, reset, upsertSession } = await import("../../lib/store");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const userItem = (id: string, seq: number, text: string, ts: string, causalSeq?: number): Item => ({
  id, seq, role: "user", kind: "text", text, ts, ...(causalSeq !== undefined ? { causal_seq: causalSeq } : {}),
});
const assistantText = (id: string, seq: number, text: string, ts: string, causalSeq?: number): Item => ({
  id, seq, role: "assistant", kind: "text", text, ts, ...(causalSeq !== undefined ? { causal_seq: causalSeq } : {}),
});
const notice = (
  id: string,
  conversation: string,
  at: string,
  text: string,
  causal: { causal_seq?: number; after_item_id?: string; causal_epoch?: number; turn_id?: string } = {},
): FeedItem => ({ id, conversation, at, kind: "notice", body: { text }, ...causal });

function upsert(id: string, state: "idle" | "working") {
  upsertSession({
    machine_id: "m",
    session_id: id,
    title: "Persona",
    status: state,
    state,
    assistant: true,
  } as Session);
}

function renderSession(sid: string, state: "idle" | "working" = "idle") {
  upsert(sid, state);
  act(() => root.render(<ChatView mid="m" sid={sid} assistant />));
}

const settle = async () => {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(100);
  });
};
const flushLazy = async () => {
  await act(async () => {
    await vi.dynamicImportSettled();
  });
  await settle();
};

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-20T12:00:00Z"));
  localStorage.clear();
  transcriptState.clearListeners();
  control.onState = undefined;
  control.loadFeed = [];
  control.loadBeforeClear = [];
  Object.assign(getState(), {
    loaded: true,
    assistant: { machine_id: "m", main: "u7-main", conversations: [] },
  });
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  transcriptState.clearListeners();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("ChatView U7 ARK remediations", () => {
  it("never rewinds the shared feed for read-only history previews or optimistic cuts", async () => {
    const sid = "u7-ark-preview";
    const u1 = userItem("u1", 1, "Preview kept live question", "2026-12-20T10:00:01Z", 1);
    const u2 = userItem("u2", 2, "Preview live branch question", "2026-12-20T10:00:03Z", 2);
    const f1 = notice("f1", sid, "2026-12-20T10:00:01.500Z", "Preview kept live card", {
      after_item_id: "u1", causal_seq: 1, causal_epoch: 1, turn_id: "u1",
    });
    const f2 = notice("f2", sid, "2026-12-20T10:00:03.500Z", "Preview live branch card", {
      after_item_id: "u2", causal_seq: 2, causal_epoch: 1, turn_id: "u2",
    });
    receiveFeedItems([f1, f2]);
    const tail: BranchSummary = {
      branch_id: "br1", group_id: "g1", anchor_item_id: "u1", kind: "rewind", item_count: 1,
    };
    transcriptState.reset({
      items: [u1, u2], hasMore: false, loading: false, firstRead: true, history: "h1", replaceEpoch: 0,
      tailBranches: [tail], beforeClear: false, clearFloorSeq: undefined,
    });
    renderSession(sid);
    await flushLazy();
    expect(control.onState).toBeTypeOf("function");
    expect(host.textContent).toContain("Preview live branch card");
    const loadCallsBefore = control.loadFeed.filter((conversation) => conversation === sid).length;

    const previewCard: FeedItem = {
      id: "archived-preview-card", conversation: sid, at: "2026-12-20T10:00:02Z", kind: "notice",
      body: { text: "Archived preview card" }, after_item_id: "u1", causal_seq: 9, causal_epoch: 1,
    };
    await act(async () => {
      control.onState!({ key: `m/${sid}`, items: [u1], feed: [previewCard], viewingHistory: true });
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(host.textContent).toContain("Archived preview card");
    expect(getFeedState().feeds[sid]?.map((item) => item.id)).toEqual(["f1", "f2"]);
    expect(control.loadFeed.filter((conversation) => conversation === sid).length).toBe(loadCallsBefore);

    // Optimistic cut: displayItems switches to reCtl.items without a viewingHistory snapshot.
    await act(async () => {
      control.onState!({ key: `m/${sid}`, items: [u1] });
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(getFeedState().feeds[sid]?.map((item) => item.id)).toEqual(["f1", "f2"]);
    expect(control.loadFeed.filter((conversation) => conversation === sid).length).toBe(loadCallsBefore);

    // Leaving the preview and optimistic cut restores the live feed cards without any store loss.
    await act(async () => {
      control.onState!({ key: `m/${sid}` });
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(host.textContent).toContain("Preview kept live card");
    expect(host.textContent).toContain("Preview live branch card");
  });

  it("keeps settled fallback cards visible when the next turn starts", async () => {
    const sid = "u7-ark-settled";
    const u1 = userItem("u1", 1, "Settled first question", "2026-12-20T10:00:01Z", 1);
    const u2 = userItem("u2", 2, "Settled next question", "2026-12-20T10:00:05Z", 2);
    const missing = notice("f-missing", sid, "2026-12-20T10:00:02Z", "Settled missing anchor card", {
      after_item_id: "u0", causal_seq: 1, causal_epoch: 1,
    });
    const free = notice("f-free", sid, "2026-12-20T10:00:03Z", "Settled free card", { causal_seq: 2, causal_epoch: 1 });
    receiveFeedItems([missing, free]);
    transcriptState.reset({
      items: [u1], hasMore: false, loading: false, firstRead: true, history: "h1", replaceEpoch: 0,
      tailBranches: [], beforeClear: false, clearFloorSeq: undefined,
    });
    renderSession(sid, "idle");
    await settle();
    expect(host.textContent).toContain("Settled missing anchor card");
    expect(host.textContent).toContain("Settled free card");

    await act(async () => {
      upsert(sid, "working");
      transcriptState.update({ items: [u1, u2] });
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(host.textContent).toContain("Settled missing anchor card");
    expect(host.textContent).toContain("Settled free card");
  });

  it("renders before-clear history and its anchored cards without the active default clear floor", async () => {
    const sid = "u7-ark-before-clear";
    const oldUser = userItem("old-u1", 10, "Before clear question", "2026-12-20T09:00:01Z", 10);
    const oldReply = assistantText("old-a1", 20, "Before clear reply", "2026-12-20T09:00:02Z", 10);
    const oldCard = notice("f-before", sid, "2026-12-20T09:00:01.500Z", "Before clear card", {
      after_item_id: "old-u1", causal_seq: 5, causal_epoch: 1,
    });
    receiveFeedItems([oldCard]);
    transcriptState.reset({
      items: [oldUser, oldReply], hasMore: false, loading: false, firstRead: true, history: "old-history",
      replaceEpoch: 0, tailBranches: [], beforeClear: true, clearFloorSeq: 100,
    });
    renderSession(sid, "idle");
    await settle();
    const text = host.textContent ?? "";
    expect(text).toContain("Before clear question");
    expect(text).toContain("Before clear reply");
    expect(text).toContain("Before clear card");
    expect(control.loadBeforeClear).toContain(sid);
  });

  it("prunes pre-clear unanchored cards so they cannot settle after a clear and a new turn", async () => {
    const sid = "u7-ark-clear-settle";
    const clearAt = "2026-12-20T10:05:00Z";
    const pre = notice("f-pre", sid, "2026-12-20T10:06:00Z", "Pre-clear free card", { causal_seq: 11, causal_epoch: 1 });
    receiveFeedItems([pre]);
    const nextUser = userItem("u-new", 102, "After clear question", "2026-12-20T10:05:01Z", 102);
    transcriptState.reset({
      items: [], hasMore: false, loading: false, firstRead: true, history: "h-old",
      replaceEpoch: 0, tailBranches: [], beforeClear: false, clearFloorSeq: undefined,
    });
    renderSession(sid, "working");
    await settle();
    expect(host.textContent).not.toContain("Pre-clear free card");

    await act(async () => {
      setFeedClearFloor(sid, clearAt);
      setFeedClearFloorSeq(sid, 101);
      upsert(sid, "idle");
      transcriptState.update({ items: [nextUser], history: "h-new", clearFloorSeq: 101 });
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(getFeedState().feeds[sid]?.some((item) => item.id === "f-pre")).toBe(false);
    expect(host.textContent).not.toContain("Pre-clear free card");
    expect(host.textContent).toContain("After clear question");
  });
});
