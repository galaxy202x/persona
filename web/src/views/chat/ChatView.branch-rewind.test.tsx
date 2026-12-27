// @vitest-environment jsdom
// U7 branch rewind in the live ChatView with clearFloorSeq undefined: an ordinary authoritative transcript rewrite
// retires the old branch card f2 in the feed store and timeline while installing the replacement branch card f2b.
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
    history: "h1",
    replaceEpoch: 0,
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

const feedMock = vi.hoisted(() => ({ loadFeedCalls: [] as { conversation: string; main?: boolean }[] }));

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
  return {
    ...real,
    loadFeed: async (conversation: string, options?: { main?: boolean }) => {
      feedMock.loadFeedCalls.push({ conversation, main: options?.main });
    },
    loadToday: async () => {},
  };
});

const { ChatView } = await import("../shell/chat/ChatView");
const { feedClearFence, getFeedState, receiveFeedItems, setFeedClearBoundary } = await import("../../lib/feed");
const { getState, reset, upsertSession } = await import("../../lib/store");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const userItem = (id: string, seq: number, text: string, ts: string, causalSeq: number): Item => ({
  id, seq, role: "user", kind: "text", text, ts, causal_seq: causalSeq,
});
const notice = (id: string, conversation: string, at: string, text: string, causalSeq: number, after: string, epoch = 1): FeedItem => ({
  id, conversation, at, kind: "notice", body: { text },
  after_item_id: after, causal_seq: causalSeq, causal_epoch: epoch, turn_id: `turn-${causalSeq}`,
});

const settle = async () => {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(100);
  });
};

async function renderRewindCase(conversation: string, changeHistoryAndEpoch: boolean) {
  const u1 = userItem("u1", 1, "U7 kept question", "2026-12-20T10:00:01Z", 1);
  const u2 = userItem("u2", 2, "U7 old branch question", "2026-12-20T10:00:03Z", 2);
  const u2b = userItem("u2b", 3, "U7 new branch question", "2026-12-20T10:00:03.500Z", 2);
  // Independent feed causal_seq values: f1 high and kept by its anchor; f2 low and retired by its anchor.
  const f1 = notice("f1", conversation, "2026-12-20T10:00:01.500Z", "U7 kept card", 99, "u1");
  const f2 = notice("f2", conversation, "2026-12-20T10:00:03.500Z", "U7 old branch card", 1, "u2");
  const f2b = notice("f2b", conversation, "2026-12-20T10:00:04Z", "U7 new branch card", 2, "u2b", 2);
  receiveFeedItems([f1, f2]);
  transcriptState.reset({ items: [u1, u2], hasMore: false, loading: false, firstRead: true, history: "h1", replaceEpoch: 0 });
  upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
  act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
  await settle();
  const before = host.textContent ?? "";
  expect(before).toContain("U7 kept card");
  expect(before).toContain("U7 old branch card");
  expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f1", "f2"]);
  const callsBefore = feedMock.loadFeedCalls.filter((call) => call.conversation === conversation).length;

  act(() => {
    receiveFeedItems([f2b]);
    transcriptState.update(changeHistoryAndEpoch
      ? { items: [u1, u2b], history: "h2", replaceEpoch: 1 }
      : { items: [u1, u2b] });
  });
  await settle();

  const after = host.textContent ?? "";
  expect(after).toContain("U7 kept card");
  expect(after).toContain("U7 new branch question");
  expect(after).toContain("U7 new branch card");
  expect(after).not.toContain("U7 old branch question");
  expect(after).not.toContain("U7 old branch card");
  expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f1", "f2b"]);
  const callsAfter = feedMock.loadFeedCalls.filter((call) => call.conversation === conversation).length;
  expect(callsAfter).toBeGreaterThan(callsBefore);
  expect(transcriptState.get().clearFloorSeq).toBeUndefined();
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-20T12:00:00Z"));
  localStorage.clear();
  transcriptState.clearListeners();
  feedMock.loadFeedCalls = [];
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

describe("ChatView U7 branch rewind", () => {
  it("retires the old branch card on an ordinary rewrite with changed history and replace epoch", async () => {
    await renderRewindCase("u7-chat-rewind-meta", true);
  });

  it("retires the old branch card when only the transcript tail changes and clearFloorSeq is undefined", async () => {
    await renderRewindCase("u7-chat-rewind-tail", false);
  });

  it("resets feed rewind state across a two-stage clear and keeps a post-clear anchored card", async () => {
    const conversation = "u7-chat-clear-two-stage";
    const u1 = userItem("u1", 1, "U7 pre-clear question one", "2026-12-20T10:00:01Z", 1);
    const u2 = userItem("u2", 2, "U7 pre-clear question two", "2026-12-20T10:00:03Z", 2);
    const oldCard = notice("f-old", conversation, "2026-12-20T10:00:03.500Z", "U7 pre-clear card", 50, "u2", 1);
    receiveFeedItems([oldCard]);
    transcriptState.reset({ items: [u1, u2], hasMore: false, loading: false, firstRead: true, history: "h1", replaceEpoch: 0, clearFloorSeq: undefined });
    upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();
    expect(host.textContent).toContain("U7 pre-clear card");
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-old"]);

    await act(async () => {
      setFeedClearBoundary(conversation, { at: "2026-12-20T10:05:00Z", seq: 202 });
      transcriptState.update({ items: [], history: "h-clear", clearFloorSeq: 202, replaceEpoch: 1 });
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(getFeedState().feeds[conversation]?.some((item) => item.id === "f-old")).toBe(false);

    const u9 = userItem("u9", 203, "U7 post-clear question", "2026-12-20T10:06:00Z", 203);
    const post = notice("f-post", conversation, "2026-12-20T10:06:01Z", "U7 post-clear card", 204, "u9", 2);
    await act(async () => {
      transcriptState.update({ items: [u9], history: "h-clear", clearFloorSeq: 202, replaceEpoch: 1 });
      receiveFeedItems([post]);
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-post"]);
    expect(host.textContent).toContain("U7 post-clear card");
  });

  it("resets a prior branch rewind across a later two-stage clear and keeps epoch=3 post-clear cards", async () => {
    const conversation = "u7-chat-rewind-then-clear";
    const u1 = userItem("u1", 1, "U7 branch kept question", "2026-12-20T10:00:01Z", 1);
    const u2 = userItem("u2", 2, "U7 branch old question", "2026-12-20T10:00:03Z", 2);
    const u2b = userItem("u2b", 3, "U7 branch new question", "2026-12-20T10:00:03.500Z", 2);
    const kept = notice("f-kept", conversation, "2026-12-20T10:00:01.500Z", "U7 branch kept card", 99, "u1", 1);
    const retired = notice("f-retired", conversation, "2026-12-20T10:00:03.500Z", "U7 branch retired card", 1, "u2", 1);
    receiveFeedItems([kept, retired]);
    transcriptState.reset({ items: [u1, u2], hasMore: false, loading: false, firstRead: true, history: "h1", replaceEpoch: 0, clearFloorSeq: undefined });
    upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-kept", "f-retired"]);

    await act(async () => {
      transcriptState.update({ items: [u1, u2b], history: "h-branch", replaceEpoch: 1 });
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-kept"]);

    await act(async () => {
      setFeedClearBoundary(conversation, { at: "2026-12-20T10:05:00Z", seq: 202 });
      transcriptState.update({ items: [], history: "h-clear", clearFloorSeq: 202, replaceEpoch: 2 });
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(getFeedState().feeds[conversation]?.some((item) => item.causal_epoch === 1)).toBe(false);

    const u9 = userItem("u9", 203, "U7 rewind clear question", "2026-12-20T10:06:00Z", 203);
    const post = notice("f-post-rewind-clear", conversation, "2026-12-20T10:06:01Z", "U7 rewind clear post card", 204, "u9", 3);
    await act(async () => {
      transcriptState.update({ items: [u9], history: "h-clear", clearFloorSeq: 202, replaceEpoch: 2 });
      receiveFeedItems([post]);
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-post-rewind-clear"]);
    expect(host.textContent).toContain("U7 rewind clear post card");
  });

  it("resets feed rewind context on a single-stage clear so later post-clear anchors are not hidden", async () => {
    const conversation = "u7-chat-clear-batch";
    const u1 = userItem("u1", 1, "U7 batch pre-clear question one", "2026-12-20T10:00:01Z", 1);
    const u2 = userItem("u2", 2, "U7 batch pre-clear question two", "2026-12-20T10:00:03Z", 2);
    const oldCard = notice("f-batch-old", conversation, "2026-12-20T10:00:03.500Z", "U7 batch pre-clear card", 50, "u2", 1);
    receiveFeedItems([oldCard]);
    transcriptState.reset({ items: [u1, u2], hasMore: false, loading: false, firstRead: true, history: "h1", replaceEpoch: 0, clearFloorSeq: undefined });
    upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();
    expect(host.textContent).toContain("U7 batch pre-clear card");

    const u9 = userItem("u9", 203, "U7 batch clear question", "2026-12-20T10:06:00Z", 203);
    const post1 = notice("f-batch-post1", conversation, "2026-12-20T10:06:01Z", "U7 batch clear first card", 204, "u9", 2);
    await act(async () => {
      setFeedClearBoundary(conversation, { at: "2026-12-20T10:05:00Z", seq: 202 });
      transcriptState.update({ items: [u9], history: "h-clear", clearFloorSeq: 202, replaceEpoch: 1 });
      receiveFeedItems([post1]);
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-batch-post1"]);
    expect(host.textContent).toContain("U7 batch clear first card");

    const u10 = userItem("u10", 303, "U7 batch late question", "2026-12-20T10:07:00Z", 303);
    const post2 = notice("f-batch-post2", conversation, "2026-12-20T10:07:01Z", "U7 batch clear later card", 205, "u10", 2);
    await act(async () => {
      transcriptState.update({ items: [u9, u10], history: "h-clear", clearFloorSeq: 202, replaceEpoch: 1 });
      receiveFeedItems([post2]);
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-batch-post1", "f-batch-post2"]);
    expect(host.textContent).toContain("U7 batch clear later card");
  });


  it("shows a post-rewrite replacement that reuses a retired card id with a newer causal epoch", async () => {
    const conversation = "u7-chat-rewind-reused";
    const u1 = userItem("u1", 1, "U7 kept question", "2026-12-20T10:00:01Z", 1);
    const u2 = userItem("u2", 2, "U7 old branch question", "2026-12-20T10:00:03Z", 2);
    const u2b = userItem("u2b", 3, "U7 new branch question", "2026-12-20T10:00:03.500Z", 2);
    const reusedId = "f-reused";
    const retired = notice(reusedId, conversation, "2026-12-20T10:00:03.500Z", "U7 retired card", 1, "u2", 1);
    const replacement = notice(reusedId, conversation, "2026-12-20T10:00:04Z", "U7 fresh replacement card", 2, "u2b", 2);
    receiveFeedItems([retired]);
    transcriptState.reset({ items: [u1, u2], hasMore: false, loading: false, firstRead: true, history: "h1", replaceEpoch: 0 });
    upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();
    expect(host.textContent).toContain("U7 retired card");
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual([reusedId]);

    await act(async () => {
      transcriptState.update({ items: [u1, u2b] });
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(getFeedState().feeds[conversation]?.some((item) => item.id === reusedId)).toBe(false);
    await act(async () => {
      receiveFeedItems([replacement]);
      await vi.advanceTimersByTimeAsync(100);
    });
    const stored = getFeedState().feeds[conversation];
    expect(stored?.map((item) => item.id)).toEqual([reusedId]);
    expect(stored?.[0]?.causal_epoch).toBe(2);
    expect(host.textContent).toContain("U7 fresh replacement card");
    expect(host.textContent).not.toContain("U7 retired card");
  });

  type ClearOrder = "two-stage" | "batch" | "boundary-before-page" | "page-before-boundary";
  const runClearThenBranchRewrite = async (conversation: string, order: ClearOrder, replacementEpoch = 3) => {
    const u1 = userItem("u1", 1, "U7 pre clear q1", "2026-12-20T10:00:01Z", 1);
    const u2 = userItem("u2", 2, "U7 pre clear q2", "2026-12-20T10:00:03Z", 2);
    const u9 = userItem("u9", 203, "U7 post clear q9", "2026-12-20T10:03:00Z", 203);
    const u10 = userItem("u10", 303, "U7 post clear q10", "2026-12-20T10:04:00Z", 303);
    const u10b = userItem("u10b", 303, "U7 rewritten q10b", "2026-12-20T10:04:30Z", 303);
    const oldCard = notice("f-old", conversation, "2026-12-20T10:00:03.500Z", "U7 pre clear card", 50, "u2", 1);
    const post = notice("f-post", conversation, "2026-12-20T10:03:01Z", "U7 post clear card", 204, "u9", 2);
    const parent = notice("f-parent", conversation, "2026-12-20T10:04:01Z", "U7 cleared parent card", 205, "u10", 2);
    const replacement = notice("f-replacement", conversation, "2026-12-20T10:04:31Z", "U7 rewritten replacement card", 206, "u10b", replacementEpoch);
    const clearAt = "2026-12-20T10:02:00Z";
    receiveFeedItems([oldCard]);
    transcriptState.reset({ items: [u1, u2], hasMore: false, loading: false, firstRead: true, history: "h1", replaceEpoch: 0, clearFloorSeq: undefined });
    upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();
    expect(host.textContent).toContain("U7 pre clear card");

    if (order === "two-stage") {
      await act(async () => {
        setFeedClearBoundary(conversation, { at: clearAt, seq: 202 });
        transcriptState.update({ items: [], history: "h-clear", clearFloorSeq: 202, replaceEpoch: 1 });
        await vi.advanceTimersByTimeAsync(100);
      });
      await act(async () => {
        transcriptState.update({ items: [u9, u10], history: "h-clear", clearFloorSeq: 202, replaceEpoch: 1 });
        receiveFeedItems([post, parent]);
        await vi.advanceTimersByTimeAsync(100);
      });
    } else if (order === "batch") {
      await act(async () => {
        setFeedClearBoundary(conversation, { at: clearAt, seq: 202 });
        transcriptState.update({ items: [u9, u10], history: "h-clear", clearFloorSeq: 202, replaceEpoch: 1 });
        receiveFeedItems([post, parent]);
        await vi.advanceTimersByTimeAsync(100);
      });
    } else if (order === "boundary-before-page") {
      await act(async () => {
        setFeedClearBoundary(conversation, { at: clearAt, seq: 202 });
        await vi.advanceTimersByTimeAsync(100);
      });
      await act(async () => {
        transcriptState.update({ items: [u9, u10], history: "h-clear", clearFloorSeq: 202, replaceEpoch: 1 });
        receiveFeedItems([post, parent]);
        await vi.advanceTimersByTimeAsync(100);
      });
    } else {
      await act(async () => {
        transcriptState.update({ items: [u9, u10], history: "h-clear", replaceEpoch: 1, clearFloorSeq: undefined });
        receiveFeedItems([post, parent]);
        await vi.advanceTimersByTimeAsync(100);
      });
      await act(async () => {
        setFeedClearBoundary(conversation, { at: clearAt, seq: 202 });
        transcriptState.update({ history: "h-clear", clearFloorSeq: 202, replaceEpoch: 1 });
        await vi.advanceTimersByTimeAsync(100);
      });
    }
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 50 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-post", "f-parent"]);
    expect(host.textContent).toContain("U7 post clear card");
    expect(host.textContent).toContain("U7 cleared parent card");

    await act(async () => {
      transcriptState.update({ items: [u9, u10b], replaceEpoch: 2 });
      receiveFeedItems([replacement]);
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 50 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-post", "f-replacement"]);
    expect(host.textContent).toContain("U7 post clear card");
    expect(host.textContent).toContain("U7 rewritten replacement card");
    expect(host.textContent).not.toContain("U7 cleared parent card");
    expect(host.textContent).not.toContain("U7 pre clear card");
  };

  it("keeps the post-clear epoch card alongside its branch rewind replacement across a two-stage clear", async () => {
    await runClearThenBranchRewrite("u7-clear-order-two-stage", "two-stage");
  });

  it("keeps the post-clear epoch card alongside its branch rewind replacement across a batch clear", async () => {
    await runClearThenBranchRewrite("u7-clear-order-batch", "batch");
  });

  it("keeps the post-clear epoch card alongside its branch rewind replacement when boundary arrives before page", async () => {
    await runClearThenBranchRewrite("u7-clear-order-boundary-first", "boundary-before-page");
  });

  it("keeps the post-clear epoch card alongside its branch rewind replacement when page arrives before boundary", async () => {
    await runClearThenBranchRewrite("u7-clear-order-page-first", "page-before-boundary");
  });

  it("keeps post-clear cards with a same-epoch replacement across a two-stage clear", async () => {
    await runClearThenBranchRewrite("u7-clear-order-two-stage-same-epoch", "two-stage", 2);
  });

  it("keeps post-clear cards with a same-epoch replacement across a batch clear", async () => {
    await runClearThenBranchRewrite("u7-clear-order-batch-same-epoch", "batch", 2);
  });

  it("keeps post-clear cards with a same-epoch replacement when boundary arrives before page", async () => {
    await runClearThenBranchRewrite("u7-clear-order-boundary-first-same-epoch", "boundary-before-page", 2);
  });

  it("keeps post-clear cards with a same-epoch replacement when page arrives before boundary", async () => {
    await runClearThenBranchRewrite("u7-clear-order-page-first-same-epoch", "page-before-boundary", 2);
  });

  it.each([["reused", 1], ["advancing", 2]])("retires the turn-one branch card on a %s seq rewrite", async (label, replacementSeq) => {
    const conversation = `u7-chat-rewind-turn-one-${label}`;
    const u1 = userItem("u1", 1, "U7 turn one question", "2026-12-20T10:00:01Z", 1);
    const u1b = userItem("u1b", replacementSeq, "U7 turn one replacement", "2026-12-20T10:00:02Z", replacementSeq);
    const f1 = notice("f1", conversation, "2026-12-20T10:00:01.500Z", "U7 turn one card", 10, "u1", 1);
    receiveFeedItems([f1]);
    transcriptState.reset({ items: [u1], hasMore: false, loading: false, firstRead: true, history: "h1", replaceEpoch: 0, clearFloorSeq: undefined });
    upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();
    expect(host.textContent).toContain("U7 turn one card");
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f1"]);
    const callsBefore = feedMock.loadFeedCalls.filter((call) => call.conversation === conversation).length;

    await act(async () => {
      transcriptState.update({ items: [u1b], history: "h2", replaceEpoch: 1 });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(host.textContent).toContain("U7 turn one replacement");
    expect(host.textContent).not.toContain("U7 turn one card");
    expect(getFeedState().feeds[conversation]?.some((item) => item.id === "f1")).toBe(false);
    const callsAfter = feedMock.loadFeedCalls.filter((call) => call.conversation === conversation).length;
    expect(callsAfter).toBeGreaterThan(callsBefore);

    await act(async () => {
      receiveFeedItems([f1]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.some((item) => item.id === "f1")).toBe(false);
    expect(host.textContent).not.toContain("U7 turn one card");
  });

  const runEmptyStorePostClearRewrite = async (conversation: string, mode: "separate" | "batch" | "reverse") => {
    const clearAt = "2026-12-20T10:02:00Z";
    const u9 = userItem("u9", 203, "U7 r5 post clear q9", "2026-12-20T10:03:00Z", 203);
    const u10 = userItem("u10", 303, "U7 r5 post clear q10", "2026-12-20T10:04:00Z", 303);
    const u10b = userItem("u10b", 303, "U7 r5 post clear q10b", "2026-12-20T10:04:30Z", 303);
    const post = notice("f-post", conversation, "2026-12-20T10:03:01Z", "U7 r5 post clear card", 204, "u9", 2);
    const parent = notice("f-parent", conversation, "2026-12-20T10:04:01Z", "U7 r5 cleared parent card", 205, "u10", 2);
    const replacement = notice("f10b", conversation, "2026-12-20T10:04:31Z", "U7 r5 post clear replacement", 206, "u10b", 3);
    setFeedClearBoundary(conversation, { at: clearAt, seq: 202 });
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    transcriptState.reset({ items: [u9, u10], hasMore: false, loading: false, firstRead: true, history: "h-clear", replaceEpoch: 0, clearFloorSeq: 202 });
    upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();

    if (mode === "separate") {
      await act(async () => {
        receiveFeedItems([post, parent]);
        await vi.advanceTimersByTimeAsync(100);
      });
      await settle();
      expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
      expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-post", "f-parent"]);
      await act(async () => {
        receiveFeedItems([replacement]);
        await vi.advanceTimersByTimeAsync(100);
      });
      await settle();
    } else {
      const batch = mode === "batch" ? [post, parent, replacement] : [replacement, post, parent];
      await act(async () => {
        receiveFeedItems(batch);
        await vi.advanceTimersByTimeAsync(100);
      });
      await settle();
    }
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-post", "f-parent", "f10b"]);

    await act(async () => {
      transcriptState.update({ items: [u9, u10b], replaceEpoch: 1 });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-post", "f10b"]);
    expect(host.textContent).toContain("U7 r5 post clear card");
    expect(host.textContent).toContain("U7 r5 post clear replacement");
    expect(host.textContent).not.toContain("U7 r5 cleared parent card");
  };

  it("keeps the post-clear card and rewrite card on an empty-store clear with separate arrivals", async () => {
    await runEmptyStorePostClearRewrite("u7-r5-empty-clear-separate", "separate");
  });

  it("keeps both empty-store post-clear cards when they arrive in one batch", async () => {
    await runEmptyStorePostClearRewrite("u7-r5-empty-clear-batch", "batch");
  });

  it("keeps both empty-store post-clear cards when a reverse batch starts with the rewrite card", async () => {
    await runEmptyStorePostClearRewrite("u7-r5-empty-clear-reverse", "reverse");
  });

  it("freezes the provisional fence on a branch rewrite and keeps delayed post-clear cards", async () => {
    const conversation = "u7-r5-empty-clear-frozen";
    const u9 = userItem("u9", 203, "U7 r5 frozen q9", "2026-12-20T10:03:00Z", 203);
    const u10 = userItem("u10", 303, "U7 r5 frozen q10", "2026-12-20T10:04:00Z", 303);
    const u10b = userItem("u10b", 303, "U7 r5 frozen q10b", "2026-12-20T10:04:30Z", 303);
    setFeedClearBoundary(conversation, { at: "2026-12-20T10:02:00Z", seq: 202 });
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    transcriptState.reset({ items: [u9, u10], hasMore: false, loading: false, firstRead: true, history: "h-clear", replaceEpoch: 0, clearFloorSeq: 202 });
    upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();

    await act(async () => {
      transcriptState.update({ items: [u9, u10b], replaceEpoch: 1 });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    const replacement = notice("f10b", conversation, "2026-12-20T10:04:31Z", "U7 r5 frozen replacement", 206, "u10b", 3);
    await act(async () => {
      receiveFeedItems([replacement]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    const post = notice("f-post", conversation, "2026-12-20T10:03:01Z", "U7 r5 frozen post", 204, "u9", 2);
    await act(async () => {
      receiveFeedItems([post]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    const lateOld = notice("f-late-old", conversation, "2026-12-20T10:04:01Z", "U7 r5 frozen late old", 205, "u10", 2);
    await act(async () => {
      receiveFeedItems([lateOld]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-post", "f10b"]);
    expect(host.textContent).toContain("U7 r5 frozen post");
    expect(host.textContent).toContain("U7 r5 frozen replacement");
    expect(host.textContent).not.toContain("U7 r5 frozen late old");
  });

  it("does not arm clear suppression when the page is already post-clear before a later full rewrite", async () => {
    const conversation = "u7-r5-post-clear-page-suppress";
    const u9 = userItem("u9", 203, "U7 r5 page q9", "2026-12-20T10:03:00Z", 203);
    const u10 = userItem("u10", 303, "U7 r5 page q10", "2026-12-20T10:04:00Z", 303);
    const u9b = userItem("u9b", 203, "U7 r5 page q9b", "2026-12-20T10:04:30Z", 203);
    const u10b = userItem("u10b", 303, "U7 r5 page q10b", "2026-12-20T10:04:40Z", 303);
    const post = notice("f-post", conversation, "2026-12-20T10:03:01Z", "U7 r5 page card", 204, "u9", 2);
    transcriptState.reset({ items: [u9, u10], hasMore: false, loading: false, firstRead: true, history: "h-pre", replaceEpoch: 0, clearFloorSeq: undefined });
    upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();

    await act(async () => {
      setFeedClearBoundary(conversation, { at: "2026-12-20T10:02:00Z", seq: 202 });
      transcriptState.update({ history: "h-clear", clearFloorSeq: 202, replaceEpoch: 1 });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    await act(async () => {
      receiveFeedItems([post]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-post"]);
    expect(host.textContent).toContain("U7 r5 page card");
    const callsBefore = feedMock.loadFeedCalls.filter((call) => call.conversation === conversation).length;

    await act(async () => {
      transcriptState.update({ items: [u9b, u10b], history: "h-rewrite", replaceEpoch: 2 });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.some((item) => item.id === "f-post")).toBe(false);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    const callsAfter = feedMock.loadFeedCalls.filter((call) => call.conversation === conversation).length;
    expect(callsAfter).toBeGreaterThan(callsBefore);

    await act(async () => {
      receiveFeedItems([post]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.some((item) => item.id === "f-post")).toBe(false);
    expect(host.textContent).not.toContain("U7 r5 page card");
  });

  it("does not let armed clear suppression swallow a real branch rewrite that retains a prefix", async () => {
    const conversation = "u7-clear-suppress-retained";
    const u1 = userItem("u1", 1, "U7 suppress kept q1", "2026-12-20T10:00:01Z", 1);
    const u2 = userItem("u2", 2, "U7 suppress removed q2", "2026-12-20T10:00:03Z", 2);
    const u2b = userItem("u2b", 3, "U7 suppress replacement q2b", "2026-12-20T10:00:03.500Z", 2);
    const guard = notice("f-guard", conversation, "2026-12-20T10:00:03.500Z", "U7 guard card", 10, "u2", 2);
    receiveFeedItems([guard]);
    transcriptState.reset({ items: [u1, u2], hasMore: false, loading: false, firstRead: true, history: "h1", replaceEpoch: 0, clearFloorSeq: undefined });
    upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();
    await act(async () => {
      setFeedClearBoundary(conversation, { at: "2026-12-20T10:05:00Z", seq: 202 });
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-guard"]);
    const callsBefore = feedMock.loadFeedCalls.filter((call) => call.conversation === conversation).length;
    await act(async () => {
      transcriptState.update({ items: [u1, u2b] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.some((item) => item.id === "f-guard")).toBe(false);
    const callsAfter = feedMock.loadFeedCalls.filter((call) => call.conversation === conversation).length;
    expect(callsAfter).toBeGreaterThan(callsBefore);
  });

  it("keeps the stored branch rewind filter when toggling the before-clear history view", async () => {
    const conversation = "u7-chat-before-clear-view";
    const u1 = userItem("u1", 1, "U7 before clear view q1", "2026-12-20T10:00:01Z", 1);
    const u2 = userItem("u2", 2, "U7 before clear view q2", "2026-12-20T10:00:03Z", 2);
    const u2b = userItem("u2b", 3, "U7 before clear view q2b", "2026-12-20T10:00:03.500Z", 2);
    const kept = notice("f-view-keep", conversation, "2026-12-20T10:00:01.500Z", "U7 view keep card", 99, "u1", 1);
    const retired = notice("f-view-retire", conversation, "2026-12-20T10:00:03.500Z", "U7 view retired card", 1, "u2", 1);
    receiveFeedItems([kept, retired]);
    transcriptState.reset({ items: [u1, u2], hasMore: false, loading: false, firstRead: true, history: "h1", replaceEpoch: 0, clearFloorSeq: undefined });
    upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();
    await act(async () => {
      transcriptState.update({ items: [u1, u2b] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-view-keep"]);
    expect(host.textContent).not.toContain("U7 view retired card");

    await act(async () => {
      transcriptState.update({ beforeClear: true });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    const lateStale = notice("f-view-late-stale", conversation, "2026-12-20T10:00:04Z", "U7 view late stale card", 2, "u2", 1);
    await act(async () => {
      receiveFeedItems([lateStale]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-view-keep"]);
    expect(host.textContent).not.toContain("U7 view late stale card");

    await act(async () => {
      transcriptState.update({ beforeClear: false });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.some((item) => item.id === "f-view-late-stale")).toBe(false);
  });
});

describe("ChatView U7 branch rewind with unloaded earlier history", () => {
  const legacyNotice = (id: string, conversation: string, at: string, text: string, after: string): FeedItem => ({
    id, conversation, at, kind: "notice", body: { text }, after_item_id: after,
  });
  const renderWindow = async (conversation: string, transcript: Item[], cards: FeedItem[], hasMore = true) => {
    receiveFeedItems(cards);
    transcriptState.reset({ items: transcript, hasMore, loading: false, firstRead: true, history: "h1", replaceEpoch: 0 });
    upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();
  };
  const windowFixtures = (conversation: string) => {
    const u1 = userItem("u1", 1, "U7 window earlier question one", "2026-12-20T10:00:01Z", 1);
    const u2 = userItem("u2", 2, "U7 window earlier question two", "2026-12-20T10:00:02Z", 2);
    const u3 = userItem("u3", 3, "U7 window earlier question three", "2026-12-20T10:00:03Z", 3);
    const u4 = userItem("u4", 4, "U7 window question four", "2026-12-20T10:00:04Z", 4);
    const u5 = userItem("u5", 5, "U7 window retracted question five", "2026-12-20T10:00:05Z", 5);
    const u6 = userItem("u6", 6, "U7 window forward question six", "2026-12-20T10:06:00Z", 6);
    // Divergent coordinate spaces: c1's independent feed counter (44) is far above transcript toTurn (4), and
    // tail7's independent feed counter (1) is below it.
    const f4 = notice("f4", conversation, "2026-12-20T10:00:04.100Z", "U7 window retained card", 71, "u4");
    const f5 = notice("f5", conversation, "2026-12-20T10:00:05.100Z", "U7 window retracted card", 72, "u5");
    const c1 = notice("c1", conversation, "2026-12-20T10:00:01.100Z", "U7 window older causal card", 44, "u1");
    const legacyC1 = legacyNotice("legacy-c1", conversation, "2026-12-20T10:00:01.200Z", "U7 window older legacy card", "u1");
    const c3 = notice("c3", conversation, "2026-12-20T10:00:03.100Z", "U7 window older card three", 33, "u3");
    const c4 = notice("c4", conversation, "2026-12-20T10:00:04.050Z", "U7 window card four", 34, "u4");
    const tail7: FeedItem = {
      id: "tail-7", conversation, at: "2026-12-20T10:05:02Z", kind: "notice",
      body: { text: "U7 window unloaded tail card" }, after_item_id: "u7", causal_seq: 1, causal_epoch: 1,
    };
    const staleTurn: FeedItem = {
      id: "stale-turn-5", conversation, at: "2026-12-20T10:05:01Z", kind: "notice",
      body: { text: "U7 window stale turn card" }, turn_id: "u5", causal_seq: 90, causal_epoch: 1,
    };
    return { u1, u2, u3, u4, u5, u6, f4, f5, c1, legacyC1, c3, c4, tail7, staleTurn };
  };

  it("defers a divergent-coordinate older card that arrives before its anchor and promotes it when u1 loads", async () => {
    const conversation = "u7-chat-rewind-earlier-feed-first";
    const fx = windowFixtures(conversation);
    await renderWindow(conversation, [fx.u4, fx.u5], [fx.f4, fx.f5]);
    expect(host.textContent).toContain("U7 window retained card");
    expect(host.textContent).toContain("U7 window retracted card");

    await act(async () => {
      transcriptState.update({ items: [fx.u4] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);
    expect(host.textContent).not.toContain("U7 window retracted card");

    await act(async () => {
      receiveFeedItems([fx.c1, fx.legacyC1, fx.tail7, fx.staleTurn, { ...fx.f5, at: "2026-12-20T10:05:00Z" }]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    // Unknown anchors stay deferred and invisible; retracted replays are dropped.
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);
    const before = host.textContent ?? "";
    expect(before).not.toContain("U7 window older causal card");
    expect(before).not.toContain("U7 window older legacy card");
    expect(before).not.toContain("U7 window unloaded tail card");
    expect(before).not.toContain("U7 window stale turn card");
    expect(before).not.toContain("U7 window retracted card");

    await act(async () => {
      transcriptState.update({ items: [fx.u1, fx.u2, fx.u3, fx.u4], hasMore: false });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c1", "legacy-c1", "f4"]);
    const after = host.textContent ?? "";
    expect(after).toContain("U7 window earlier question one");
    expect(after).toContain("U7 window older causal card");
    expect(after).toContain("U7 window older legacy card");
    expect(after).not.toContain("U7 window unloaded tail card");
    expect(after).not.toContain("U7 window stale turn card");
    expect(after).not.toContain("U7 window retracted card");
  });

  it("keeps a divergent-coordinate older card when the earlier transcript page loads before the feed page", async () => {
    const conversation = "u7-chat-rewind-earlier-transcript-first";
    const fx = windowFixtures(conversation);
    await renderWindow(conversation, [fx.u4, fx.u5], [fx.f4, fx.f5]);
    await act(async () => {
      transcriptState.update({ items: [fx.u4] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    await act(async () => {
      transcriptState.update({ items: [fx.u1, fx.u2, fx.u3, fx.u4], hasMore: false });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(host.textContent).not.toContain("U7 window older causal card");
    await act(async () => {
      receiveFeedItems([fx.c1, fx.legacyC1, fx.tail7, fx.staleTurn]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c1", "legacy-c1", "f4"]);
    const after = host.textContent ?? "";
    expect(after).toContain("U7 window older causal card");
    expect(after).toContain("U7 window older legacy card");
    expect(after).not.toContain("U7 window unloaded tail card");
    expect(after).not.toContain("U7 window stale turn card");
  });

  it("defers an already-stored older-history card across rewind and promotes it after u1 loads", async () => {
    const conversation = "u7-chat-rewind-earlier-stored";
    const fx = windowFixtures(conversation);
    await renderWindow(conversation, [fx.u4, fx.u5], [fx.c1, fx.legacyC1, fx.f4, fx.f5]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c1", "legacy-c1", "f4", "f5"]);

    await act(async () => {
      transcriptState.update({ items: [fx.u4] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);
    expect(host.textContent).not.toContain("U7 window older causal card");
    expect(host.textContent).not.toContain("U7 window older legacy card");

    await act(async () => {
      receiveFeedItems([fx.tail7, fx.staleTurn, fx.f5]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);

    await act(async () => {
      transcriptState.update({ items: [fx.u1, fx.u2, fx.u3, fx.u4], hasMore: false });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c1", "legacy-c1", "f4"]);
    const after = host.textContent ?? "";
    expect(after).toContain("U7 window older causal card");
    expect(after).toContain("U7 window older legacy card");
    expect(after).not.toContain("U7 window unloaded tail card");
    expect(after).not.toContain("U7 window stale turn card");
    expect(after).not.toContain("U7 window retracted card");
  });

  it("keeps a forward-anchor card across history exhaustion until its transcript item arrives", async () => {
    const conversation = "u7-chat-rewind-forward-race";
    const fx = windowFixtures(conversation);
    const forward: FeedItem = {
      id: "f6", conversation, at: "2026-12-20T10:06:00.100Z", kind: "notice",
      body: { text: "U7 window forward anchored card" }, after_item_id: "u6", causal_seq: 66, causal_epoch: 1,
    };
    const vanished: FeedItem = {
      id: "f-gone", conversation, at: "2026-12-20T10:06:01Z", kind: "notice",
      body: { text: "U7 window vanished forward card" }, after_item_id: "u-gone", causal_seq: 67, causal_epoch: 1,
    };
    const newerEpoch: FeedItem = {
      id: "f-new-epoch", conversation, at: "2026-12-20T10:06:02Z", kind: "notice",
      body: { text: "U7 window newer epoch card" }, after_item_id: "u9", causal_seq: 1, causal_epoch: 2,
    };
    await renderWindow(conversation, [fx.u4, fx.u5], [fx.f4, fx.f5], false);
    await act(async () => {
      transcriptState.update({ items: [fx.u4] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    await act(async () => {
      receiveFeedItems([forward, vanished, newerEpoch]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4", "f-new-epoch"]);
    const before = host.textContent ?? "";
    expect(before).not.toContain("U7 window forward anchored card");
    expect(before).not.toContain("U7 window vanished forward card");

    await act(async () => {
      transcriptState.update({ items: [fx.u4, fx.u6] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4", "f6", "f-new-epoch"]);
    const after = host.textContent ?? "";
    expect(after).toContain("U7 window forward anchored card");
    expect(after).not.toContain("U7 window vanished forward card");
  });

  it("reclassifies deferred cards across chained rewinds while retiring newly retracted cards", async () => {
    const conversation = "u7-chat-rewind-chained-earlier";
    const fx = windowFixtures(conversation);
    await renderWindow(conversation, [fx.u4, fx.u5], [fx.f4, fx.f5, fx.c1, fx.legacyC1, fx.c3, fx.c4]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual([
      "c1", "legacy-c1", "c3", "c4", "f4", "f5",
    ]);

    await act(async () => {
      transcriptState.update({ items: [fx.u4] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c4", "f4"]);
    const afterFirst = host.textContent ?? "";
    expect(afterFirst).not.toContain("U7 window older causal card");
    expect(afterFirst).not.toContain("U7 window older card three");
    expect(afterFirst).not.toContain("U7 window retracted card");

    await act(async () => {
      transcriptState.update({ items: [fx.u3, fx.u4] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c3", "c4", "f4"]);
    const afterPage = host.textContent ?? "";
    expect(afterPage).toContain("U7 window older card three");
    expect(afterPage).not.toContain("U7 window older causal card");
    expect(afterPage).not.toContain("U7 window older legacy card");

    await act(async () => {
      transcriptState.update({ items: [fx.u1, fx.u2], hasMore: false });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c1", "legacy-c1"]);
    const after = host.textContent ?? "";
    expect(after).toContain("U7 window older causal card");
    expect(after).toContain("U7 window older legacy card");
    expect(after).not.toContain("U7 window older card three");
    expect(after).not.toContain("U7 window card four");
    expect(after).not.toContain("U7 window retained card");
    expect(after).not.toContain("U7 window retracted card");
  });

  it("hides a vanished unknown anchor on a full-window rewrite with no unloaded earlier history", async () => {
    const conversation = "u7-chat-rewind-full-window-vanished";
    const u1 = userItem("u1", 1, "U7 full window kept question", "2026-12-20T10:00:01Z", 1);
    const u2 = userItem("u2", 2, "U7 full window removed question", "2026-12-20T10:00:02Z", 2);
    const f1 = notice("f1", conversation, "2026-12-20T10:00:01.100Z", "U7 full window kept card", 71, "u1");
    const f2 = notice("f2", conversation, "2026-12-20T10:00:02.100Z", "U7 full window removed card", 72, "u2");
    const ghost: FeedItem = {
      id: "ghost", conversation, at: "2026-12-20T10:00:01.500Z", kind: "notice",
      body: { text: "U7 full window vanished card" }, after_item_id: "u-missing", causal_seq: 1, causal_epoch: 1,
    };
    receiveFeedItems([f1, f2]);
    transcriptState.reset({ items: [u1, u2], hasMore: false, loading: false, firstRead: true, history: "h1", replaceEpoch: 0 });
    upsertSession({ machine_id: "m", session_id: conversation, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f1", "f2"]);

    await act(async () => {
      transcriptState.update({ items: [u1] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f1"]);

    await act(async () => {
      receiveFeedItems([ghost]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f1"]);
    expect(host.textContent).not.toContain("U7 full window vanished card");
  });

  it("keeps a newer-epoch forward card immediately and promotes a same-epoch forward card when u6 arrives", async () => {
    const conversation = "u7-chat-rewind-post-forward";
    const fx = windowFixtures(conversation);
    const newEpoch = notice("f-new-epoch", conversation, "2026-12-20T10:06:01Z", "U7 forward new epoch card", 1, "u9", 2);
    const forward = notice("f-forward", conversation, "2026-12-20T10:06:02Z", "U7 forward anchored card", 66, "u6", 1);
    const forwardSameId = notice("f-forward-same", conversation, "2026-12-20T10:06:03Z", "U7 forward same epoch card", 67, "u6", 1);
    await renderWindow(conversation, [fx.u4, fx.u5], [fx.f4, fx.f5], false);
    await act(async () => {
      transcriptState.update({ items: [fx.u4] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    await act(async () => {
      receiveFeedItems([newEpoch, forward, forwardSameId]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4", "f-new-epoch"]);

    await act(async () => {
      transcriptState.update({ items: [fx.u4, fx.u6] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual([
      "f4", "f-new-epoch", "f-forward", "f-forward-same",
    ]);
    const after = host.textContent ?? "";
    expect(after).toContain("U7 forward new epoch card");
    expect(after).toContain("U7 forward anchored card");
    expect(after).toContain("U7 forward same epoch card");
    expect(after).not.toContain("U7 forward retracted card");
  });

  it("keeps earlier-history results across a later clear boundary without reviving pre-clear cards", async () => {
    const conversation = "u7-chat-rewind-clear-earlier";
    const fx = windowFixtures(conversation);
    await renderWindow(conversation, [fx.u4, fx.u5], [fx.f4, fx.f5]);
    await act(async () => {
      transcriptState.update({ items: [fx.u4] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    await act(async () => {
      transcriptState.update({ items: [fx.u1, fx.u2, fx.u3, fx.u4], hasMore: false });
      receiveFeedItems([fx.c1, fx.legacyC1]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c1", "legacy-c1", "f4"]);
    expect(host.textContent).toContain("U7 window older causal card");

    await act(async () => {
      setFeedClearBoundary(conversation, { at: "2026-12-20T10:05:00Z", seq: 202 });
      transcriptState.update({ items: [], history: "h-clear", clearFloorSeq: 202, replaceEpoch: 1 });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.filter((item) => item.causal_epoch === 1) ?? []).toEqual([]);
    const u9 = userItem("u9", 203, "U7 clear earlier post question", "2026-12-20T10:06:00Z", 203);
    const post = notice("f-post", conversation, "2026-12-20T10:06:01Z", "U7 clear earlier post card", 204, "u9", 3);
    await act(async () => {
      transcriptState.update({ items: [u9], history: "h-clear", clearFloorSeq: 202, replaceEpoch: 1 });
      receiveFeedItems([post]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-post"]);
    const after = host.textContent ?? "";
    expect(after).toContain("U7 clear earlier post card");
    expect(after).not.toContain("U7 window older causal card");
    expect(after).not.toContain("U7 window older legacy card");
  });

  it("reconciles deferred older-history cards on an offline remount against the cached transcript snapshot", async () => {
    const conversation = "u7-chat-rewind-offline-remount";
    const fx = windowFixtures(conversation);
    await renderWindow(conversation, [fx.u3, fx.u4, fx.u5], [fx.f4, fx.f5]);
    await act(async () => {
      transcriptState.update({ items: [fx.u3, fx.u4] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);
    await act(async () => {
      receiveFeedItems([fx.c1]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);
    expect(host.textContent).not.toContain("U7 window older causal card");

    act(() => root.render(null));
    const offlineFetch = vi.fn(async () => { throw new TypeError("offline"); });
    vi.stubGlobal("fetch", offlineFetch);
    transcriptState.reset({
      items: [fx.u1, fx.u2, fx.u3, fx.u4],
      hasMore: false,
      loading: false,
      firstRead: true,
      history: "h-remount",
      replaceEpoch: 1,
      clearFloorSeq: undefined,
    });
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c1", "f4"]);
    expect(host.textContent).toContain("U7 window older causal card");
  });

  it("reconciles deferred cards on a conversation switch back to a cached snapshot", async () => {
    const conversation = "u7-chat-rewind-switch-a";
    const other = "u7-chat-rewind-switch-b";
    const fx = windowFixtures(conversation);
    await renderWindow(conversation, [fx.u3, fx.u4, fx.u5], [fx.f4, fx.f5]);
    await act(async () => {
      transcriptState.update({ items: [fx.u3, fx.u4] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    await act(async () => {
      receiveFeedItems([fx.c1]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);

    upsertSession({ machine_id: "m", session_id: other, title: "Other", status: "idle", state: "idle", assistant: true } as Session);
    transcriptState.reset({
      items: [userItem("ub1", 1, "U7 other conversation question", "2026-12-20T10:01:00Z", 1)],
      hasMore: false,
      loading: false,
      firstRead: true,
      history: "h-other",
      replaceEpoch: 0,
      clearFloorSeq: undefined,
    });
    act(() => root.render(<ChatView mid="m" sid={other} assistant />));
    await settle();
    expect(host.textContent).not.toContain("U7 window older causal card");

    transcriptState.reset({
      items: [fx.u1, fx.u2, fx.u3, fx.u4],
      hasMore: false,
      loading: false,
      firstRead: true,
      history: "h-switch-back",
      replaceEpoch: 1,
      clearFloorSeq: undefined,
    });
    act(() => root.render(<ChatView mid="m" sid={conversation} assistant />));
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c1", "f4"]);
    expect(host.textContent).toContain("U7 window older causal card");
  });

  it("reconciles deferred cards when leaving the before-clear history view", async () => {
    const conversation = "u7-chat-rewind-leave-before-clear";
    const fx = windowFixtures(conversation);
    await renderWindow(conversation, [fx.u3, fx.u4, fx.u5], [fx.f4, fx.f5]);
    await act(async () => {
      transcriptState.update({ items: [fx.u3, fx.u4] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    await act(async () => {
      receiveFeedItems([fx.c1]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);

    await act(async () => {
      transcriptState.update({ items: [fx.u1, fx.u2, fx.u3, fx.u4], hasMore: false, beforeClear: true });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);
    expect(host.textContent).not.toContain("U7 window older causal card");

    await act(async () => {
      transcriptState.update({ beforeClear: false });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c1", "f4"]);
    expect(host.textContent).toContain("U7 window older causal card");
  });

  it("reconciles deferred cards on a non-rewind leading-slice / prefix trim", async () => {
    const conversation = "u7-chat-rewind-prefix-trim";
    const fx = windowFixtures(conversation);
    await renderWindow(conversation, [fx.u3, fx.u4, fx.u5], [fx.f4, fx.f5]);
    await act(async () => {
      transcriptState.update({ items: [fx.u3, fx.u4] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);
    const forward: FeedItem = {
      id: "f6", conversation, at: "2026-12-20T10:06:00.100Z", kind: "notice",
      body: { text: "U7 window prefix trim forward card" }, after_item_id: "u6", causal_seq: 66, causal_epoch: 1,
    };
    await act(async () => {
      receiveFeedItems([forward]);
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);
    expect(host.textContent).not.toContain("U7 window prefix trim forward card");
    const callsBefore = feedMock.loadFeedCalls.filter((call) => call.conversation === conversation).length;

    await act(async () => {
      transcriptState.update({ items: [fx.u4, fx.u6] });
      await vi.advanceTimersByTimeAsync(100);
    });
    await settle();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4", "f6"]);
    expect(host.textContent).toContain("U7 window prefix trim forward card");
    const callsAfter = feedMock.loadFeedCalls.filter((call) => call.conversation === conversation).length;
    expect(callsAfter).toBe(callsBefore);
  });
});
