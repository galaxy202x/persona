// @vitest-environment jsdom
// U7 chat timeline convergence in the live ChatView: delayed echoes never let cards flash ahead, history prepend
// resolves held anchors, clear floors drop older cards, and older hubs keep the wall-clock rendering.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FeedItem } from "../../lib/feed";
import type { Item, Session } from "../../lib/types";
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

const feedState = vi.hoisted(() => ({
  feeds: {} as Record<string, FeedItem[]>,
  listeners: new Set<() => void>(),
  setFor(conversation: string, next: FeedItem[]) {
    feedState.feeds = { ...feedState.feeds, [conversation]: next };
    feedState.listeners.forEach((listener) => listener());
  },
  clear() {
    feedState.feeds = {};
  },
}));

vi.mock("./useTranscript", async () => {
  const { useSyncExternalStore } = await import("react");
  return {
    useTranscript: () => useSyncExternalStore(transcriptState.subscribe, transcriptState.get, transcriptState.get),
  };
});
vi.mock("../../lib/panel", async (orig) => ({ ...(await orig<typeof import("../../lib/panel")>()), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("../../lib/feed", async (orig) => {
  const real = await orig<typeof import("../../lib/feed")>();
  const { useSyncExternalStore } = await import("react");
  return {
    ...real,
    loadFeed: async () => {},
    loadToday: async () => {},
    useFeed: <T,>(select: (state: ReturnType<typeof real.getFeedState>) => T): T =>
      useSyncExternalStore(
        (listener) => {
          feedState.listeners.add(listener);
          return () => feedState.listeners.delete(listener);
        },
        () => select({ ...real.getFeedState(), feeds: feedState.feeds }),
        () => select({ ...real.getFeedState(), feeds: feedState.feeds }),
      ),
  };
});

const { ChatView } = await import("../shell/chat/ChatView");
const { setFeedClearFloorSeq } = await import("../../lib/feed");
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
const notice = (id: string, conversation: string, at: string, text: string, causal: { causal_seq?: number; after_item_id?: string; causal_epoch?: number; turn_id?: string } = {}): FeedItem => ({
  id, conversation, at, kind: "notice", body: { text }, ...causal,
});

function renderSession(sid: string, state: "idle" | "working" = "idle") {
  upsertSession({
    machine_id: "m",
    session_id: sid,
    title: "Persona",
    status: state,
    state,
    assistant: true,
  } as Session);
  act(() => root.render(<ChatView mid="m" sid={sid} assistant />));
}

const settle = async () => {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(100);
  });
};

const orderInText = (text: string, needle: string) => text.indexOf(needle);

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-20T12:00:00Z"));
  localStorage.clear();
  transcriptState.clearListeners();
  feedState.clear();
  feedState.listeners.clear();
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
  feedState.listeners.clear();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("ChatView U7 timeline convergence", () => {
  it("holds a card until its delayed user echo is visible and never renders it ahead of the user", async () => {
    const sid = "u7-chat-delayed";
    const u1 = userItem("u1", 1, "U7 delayed question", "2026-12-20T10:00:02Z", 1);
    const a1 = assistantText("a1", 2, "U7 delayed reply", "2026-12-20T10:00:03Z", 1);
    const u2 = userItem("u2", 3, "U7 next question", "2026-12-20T10:00:05Z", 2);
    const card = notice("f-delayed", sid, "2026-12-20T10:00:00.500Z", "U7 delayed card", {
      after_item_id: "u1", causal_seq: 1, causal_epoch: 1, turn_id: "turn-1",
    });
    feedState.setFor(sid, [card]);
    transcriptState.reset({ items: [], hasMore: false, loading: false, firstRead: true });
    renderSession(sid, "working");
    await settle();
    expect(host.textContent).not.toContain("U7 delayed card");

    transcriptState.update({ items: [u1, a1, u2] });
    await settle();
    const text = host.textContent ?? "";
    expect(text).toContain("U7 delayed question");
    expect(text).toContain("U7 delayed card");
    expect(orderInText(text, "U7 delayed card")).toBeGreaterThan(orderInText(text, "U7 delayed question"));
    expect(orderInText(text, "U7 delayed card")).toBeLessThan(orderInText(text, "U7 next question"));
  });

  it("resolves a held missing-anchor card after a history page prepends its anchor", async () => {
    const sid = "u7-chat-prepend";
    const u1 = userItem("u1", 1, "U7 first question", "2026-12-20T10:00:01Z", 1);
    const u2 = userItem("u2", 2, "U7 second question", "2026-12-20T10:00:05Z", 2);
    const card = notice("f-history", sid, "2026-12-20T10:00:02Z", "U7 history card", {
      after_item_id: "u1", causal_seq: 1, causal_epoch: 1, turn_id: "turn-1",
    });
    feedState.setFor(sid, [card]);
    transcriptState.reset({ items: [u2], hasMore: true, loading: false, firstRead: true });
    renderSession(sid);
    await settle();
    expect(host.textContent).toContain("U7 second question");
    expect(host.textContent).not.toContain("U7 history card");

    transcriptState.update({ items: [u1, u2], hasMore: true });
    await settle();
    const text = host.textContent ?? "";
    expect(text).toContain("U7 history card");
    expect(orderInText(text, "U7 history card")).toBeGreaterThan(orderInText(text, "U7 first question"));
    expect(orderInText(text, "U7 history card")).toBeLessThan(orderInText(text, "U7 second question"));
  });

  it("drops older transcript lines and cards below the inclusive clear floor", async () => {
    const sid = "u7-chat-clear";
    setFeedClearFloorSeq(sid, 1);
    const u1 = userItem("u1", 1, "U7 old question", "2026-12-20T10:00:01Z", 1);
    const a1 = assistantText("a1", 2, "U7 old reply", "2026-12-20T10:00:02Z", 1);
    const u2 = userItem("u2", 3, "U7 kept question", "2026-12-20T10:00:05Z", 2);
    const oldCard = notice("f-old", sid, "2026-12-20T10:00:01.500Z", "U7 old card", {
      after_item_id: "u1", causal_seq: 1, causal_epoch: 2,
    });
    const keptCard = notice("f-kept", sid, "2026-12-20T10:00:04Z", "U7 kept card", {
      after_item_id: "u2", causal_seq: 2, causal_epoch: 2,
    });
    feedState.setFor(sid, [oldCard, keptCard]);
    transcriptState.reset({ items: [u1, a1, u2], hasMore: false, loading: false, firstRead: true });
    renderSession(sid);
    await settle();
    const text = host.textContent ?? "";
    expect(text).not.toContain("U7 old question");
    expect(text).not.toContain("U7 old reply");
    expect(text).not.toContain("U7 old card");
    expect(text).toContain("U7 kept question");
    expect(text).toContain("U7 kept card");
    expect(orderInText(text, "U7 kept card")).toBeGreaterThan(orderInText(text, "U7 kept question"));
  });

  it("keeps older hubs rendering their cards normally by wall-clock without causal fields", async () => {
    const sid = "u7-chat-legacy";
    const u1 = userItem("u1", 1, "Legacy first question", "2026-12-20T10:00:01Z");
    const u2 = userItem("u2", 3, "Legacy second question", "2026-12-20T10:00:05Z");
    const early = notice("f-early", sid, "2026-12-20T10:00:02Z", "Legacy early card");
    const late = notice("f-late", sid, "2026-12-20T10:00:06Z", "Legacy late card");
    feedState.setFor(sid, [early, late]);
    transcriptState.reset({ items: [u1, u2], hasMore: false, loading: false, firstRead: true });
    renderSession(sid, "working");
    await settle();
    const text = host.textContent ?? "";
    expect(text).toContain("Legacy early card");
    expect(text).toContain("Legacy late card");
    expect(orderInText(text, "Legacy early card")).toBeGreaterThan(orderInText(text, "Legacy first question"));
    expect(orderInText(text, "Legacy early card")).toBeLessThan(orderInText(text, "Legacy second question"));
    expect(orderInText(text, "Legacy late card")).toBeGreaterThan(orderInText(text, "Legacy second question"));
  });
});
