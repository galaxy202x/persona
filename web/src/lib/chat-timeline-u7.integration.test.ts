import { afterEach, describe, expect, it, vi } from "vitest";
import {
  cleanCacheItems,
  feedCacheAfterClear,
  selectContinuousFeedCachePage,
  validItem,
  type FeedCache,
} from "./feed-cache";
import { prepareFeedCachePage } from "./feed-cache-idb";
import {
  FEED_BRANCH_REWIND_ANCHOR_LIMIT,
  applyFeedBranchRewind,
  clearFeedBranchRewind,
  clearFeedSettledFallback,
  displayLines,
  extendFeedBranchRewindTranscript,
  feedCardBranchRewindVerdict,
  feedCardRetiredByBranchRewind,
  feedCardSurvivesClearFence,
  feedClearFence,
  feedClearFloorAtNs,
  feedClearFloorInclusive,
  feedClearFloorSeq,
  feedSettledFallbackIds,
  getFeedState,
  loadEarlierFeed,
  loadFeed,
  receiveFeedItems,
  reconcileFeedBranchRewind,
  setFeedClearBoundary,
  setFeedClearFloor,
  setFeedClearFloorSeq,
  type FeedBranchRewind,
  type FeedClearFence,
  type FeedItem,
} from "./feed";
import { BUILTIN_MANAGER, noteConversation, resetManagerChoice } from "./manager-choice";
import { resetRoster, setRoster, type Manager } from "./managers";
import { connect, disconnect, reset } from "./store";
import { chatLines } from "./turns";
import type { Item } from "./types";
import { u7ClearFloorInclusive } from "./chat-timeline-u7";

const causalItem = (overrides: Partial<Item> = {}): Item => ({
  id: "u1",
  seq: 1,
  role: "user",
  kind: "text",
  text: "First question",
  ts: "2026-12-20T10:00:01Z",
  causal_seq: 1,
  ...overrides,
});

const assistantItem = (overrides: Partial<Item> = {}): Item => causalItem({
  id: "a1",
  seq: 2,
  role: "assistant",
  kind: "text",
  text: "First reply",
  ts: "2026-12-20T10:00:02Z",
  ...overrides,
});

const causalCard = (id: string, after: string, causalSeq: number, at: string, kind: FeedItem["kind"] = "notice"): FeedItem => ({
  id,
  conversation: "u7-display",
  at,
  kind,
  body: { text: `Notice ${id}` },
  after_item_id: after,
  causal_seq: causalSeq,
  causal_epoch: 1,
  turn_id: `turn-${causalSeq}`,
});

describe("U7 Web wire, store and cache propagation", () => {
  afterEach(() => {
    disconnect();
    reset();
    vi.unstubAllGlobals();
  });

  it("preserves causal fields and clear_floor_seq across HTTP pages, live WS frames and reconnect catch-up", async () => {
    const conversation = "u7-wire";
    const f1: FeedItem = { id: "f1", conversation, at: "2026-12-20T10:00:01Z", kind: "notice", turn_id: "turn-1", after_item_id: "u1", causal_seq: 1, causal_epoch: 2 };
    const f2: FeedItem = { id: "f2", conversation, at: "2026-12-20T10:00:02Z", kind: "notice", causal_seq: 2, causal_epoch: 2 };
    const live: FeedItem = { id: "f-live", conversation, at: "2026-12-20T10:00:03Z", kind: "notice", after_item_id: "u2", causal_seq: 3, causal_epoch: 2 };
    const caught: FeedItem = { id: "f-caught", conversation, at: "2026-12-20T10:00:04Z", kind: "notice", after_item_id: "u3", causal_seq: 4, causal_epoch: 2 };
    const pages = [
      { items: [f1], clear_floor_seq: 1, next_cursor: "page-2" },
      { items: [f2], clear_floor_seq: 1, next_cursor: "" },
      { items: [caught], clear_floor_seq: 1, next_cursor: "" },
    ];
    const queries: string[] = [];
    let socket: { onmessage?: (event: { data: string }) => void } | undefined;
    class Socket {
      onmessage?: (event: { data: string }) => void;
      constructor() { socket = this; }
      close() {}
    }
    vi.stubGlobal("localStorage", { getItem: () => "tok", setItem() {}, removeItem() {} });
    vi.stubGlobal("location", { protocol: "http:", host: "localhost" });
    vi.stubGlobal("WebSocket", Socket);
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://localhost");
      if (!url.pathname.endsWith("/feed")) return Response.json({});
      queries.push(url.search);
      return Response.json(pages.shift() ?? { items: [], clear_floor_seq: 1, next_cursor: "" });
    }));
    connect();
    expect(socket).toBeDefined();
    await loadFeed(conversation);
    expect(queries).toHaveLength(2);
    const stored = getFeedState().feeds[conversation];
    expect(stored.map((item) => item.id)).toEqual(["f1", "f2"]);
    expect(stored[0]).toMatchObject({ turn_id: "turn-1", after_item_id: "u1", causal_seq: 1, causal_epoch: 2 });
    expect(stored[1]).toMatchObject({ causal_seq: 2, causal_epoch: 2 });
    expect(feedClearFloorSeq(conversation)).toBe(1);
    expect(feedClearFloorInclusive(conversation)).toBe(2);
    expect(u7ClearFloorInclusive(feedClearFloorSeq(conversation))).toBe(2);

    socket!.onmessage?.({ data: JSON.stringify({ type: "assistant_feed", item: live, manager: "assistant" }) });
    expect(getFeedState().feeds[conversation].find((item) => item.id === "f-live")).toMatchObject({ after_item_id: "u2", causal_seq: 3, causal_epoch: 2 });

    socket!.onmessage?.({ data: JSON.stringify({ type: "hello", features: [], resumed: false }) });
    await vi.waitFor(() => {
      expect(getFeedState().feeds[conversation].some((item) => item.id === "f-caught")).toBe(true);
    });
    expect(getFeedState().feeds[conversation].find((item) => item.id === "f-caught")).toMatchObject({ after_item_id: "u3", causal_seq: 4, causal_epoch: 2 });
    expect(feedClearFloorSeq(conversation)).toBe(1);
  });

  it("preserves causal item fields and clear_floor_seq in the feed cache validators and IndexedDB prepared page", () => {
    const item = causalItem({
      id: "cached-1",
      seq: 12,
      turn_id: "turn-2",
      after_item_id: "u11",
      causal_seq: 7,
      causal_epoch: 3,
    });
    expect(validItem(item)).toBe(true);
    expect(validItem({ ...item, causal_seq: "7" })).toBe(false);
    expect(validItem({ ...item, after_item_id: 9 })).toBe(false);
    expect(cleanCacheItems([item])?.[0]).toMatchObject({ turn_id: "turn-2", after_item_id: "u11", causal_seq: 7, causal_epoch: 3 });
    const page: FeedCache = {
      machineID: "m1",
      sessionID: "c1",
      items: [item],
      hasMore: false,
      clearFloorSeq: 11,
    };
    const prepared = prepareFeedCachePage("scope", page);
    expect(prepared).not.toBeNull();
    expect(prepared!.clearFloorSeq).toBe(11);
    expect(prepared!.items[0]).toMatchObject({ turn_id: "turn-2", after_item_id: "u11", causal_seq: 7, causal_epoch: 3 });
    const degraded = selectContinuousFeedCachePage({ ...page, items: [causalItem({ seq: 1 }), item] }, 1, () => true);
    expect(degraded?.items).toHaveLength(1);
    expect(degraded?.items[0]).toMatchObject({ causal_seq: 7, causal_epoch: 3 });
    const clipped = feedCacheAfterClear({ ...page, items: [causalItem({ id: "old", seq: 11 }), item] }, 11);
    expect(clipped?.items.map((entry) => entry.id)).toEqual(["cached-1"]);
    expect(clipped?.clearFloorSeq).toBe(11);
    receiveFeedItems([{ ...causalCard("f-merge", "u1", 2, "2026-12-20T10:00:03Z"), turn_id: "turn-2" }]);
  });
});

describe("U7 displayLines convergence integration", () => {
  const feedRows = (rows: ReturnType<typeof displayLines>) => rows.filter((row) => row.kind === "feed").map((row) => row.id);
  const nonDay = (rows: ReturnType<typeof displayLines>) => rows.filter((row) => row.kind !== "day");

  it("holds a card while its user echo is delayed, then renders it after the exchange and before the next user", () => {
    const u1 = causalItem();
    const a1 = assistantItem();
    const u2 = causalItem({ id: "u2", seq: 3, text: "Second question", ts: "2026-12-20T10:00:05Z", causal_seq: 2 });
    const card = causalCard("f1", "u1", 1, "2026-12-20T10:00:00.500Z");
    const heldBeforeEcho = displayLines([], [card], undefined, { items: [], settled: false, hasMore: false });
    expect(feedRows(heldBeforeEcho)).toEqual([]);
    const lines = chatLines([u1, a1, u2]);
    const rows = nonDay(displayLines(lines, [card], undefined, { items: [u1, a1, u2], settled: false, hasMore: false }));
    expect(rows.map((row) => row.kind)).toEqual(["chat", "feed", "chat"]);
    const firstLine = rows[0]!.kind === "chat" && rows[0]!.line.kind === "segment" ? rows[0]!.line.seg.user?.id : undefined;
    expect(firstLine).toBe("u1");
    expect(rows[1]!.kind === "feed" ? rows[1]!.item.id : undefined).toBe("f1");
  });

  it("resolves a held missing-anchor card when a history page prepends its anchor", () => {
    const u2 = causalItem({ id: "u2", seq: 2, text: "Second question", ts: "2026-12-20T10:00:05Z", causal_seq: 2 });
    const card = causalCard("f1", "u1", 1, "2026-12-20T10:00:01.500Z");
    const tailOnly = displayLines(chatLines([u2]), [card], undefined, { items: [u2], settled: true, hasMore: true });
    expect(feedRows(tailOnly)).toEqual([]);
    const u1 = causalItem();
    const a1 = assistantItem();
    const prepended = nonDay(displayLines(chatLines([u1, a1, u2]), [card], undefined, { items: [u1, a1, u2], settled: true, hasMore: true }));
    expect(prepended.map((row) => row.kind)).toEqual(["chat", "feed", "chat"]);
    expect(prepended[1]!.kind === "feed" ? prepended[1]!.item.id : undefined).toBe("f1");
  });

  it("settles a missing-anchor or unanchored card after the highest visible user when the transcript settled or errored", () => {
    const u2 = causalItem({ id: "u2", seq: 2, text: "Second question", ts: "2026-12-20T10:00:05Z", causal_seq: 2 });
    const missingAnchor = causalCard("f-missing", "u0", 1, "2026-12-20T10:00:01Z");
    const unanchored = { ...causalCard("f-free", "", 0, "2026-12-20T10:00:02Z"), after_item_id: undefined };
    const liveHeld = nonDay(displayLines(chatLines([u2]), [missingAnchor, unanchored], undefined, { items: [u2], settled: false, hasMore: true }));
    expect(feedRows(liveHeld)).toEqual([]);
    const partialHistory = nonDay(displayLines(chatLines([u2]), [missingAnchor, unanchored], undefined, { items: [u2], settled: true, hasMore: true }));
    expect(feedRows(partialHistory)).toEqual(["feed-f-free"]);
    const settled = nonDay(displayLines(chatLines([u2]), [missingAnchor, unanchored], undefined, { items: [u2], settled: true, hasMore: false }));
    expect(settled.map((row) => row.kind)).toEqual(["chat", "feed", "feed"]);
    expect(settled.slice(1).map((row) => (row.kind === "feed" ? row.item.id : ""))).toEqual(["f-missing", "f-free"]);
    const errored = nonDay(displayLines(chatLines([u2]), [missingAnchor], undefined, { items: [u2], error: true, hasMore: true }));
    expect(errored.map((row) => row.kind)).toEqual(["chat", "feed"]);
  });

  it("clips transcript lines and cards by effective causal sequence at the inclusive clear floor", () => {
    const u1 = causalItem();
    const a1 = assistantItem();
    const u2 = causalItem({ id: "u2", seq: 3, text: "Second question", ts: "2026-12-20T10:00:05Z", causal_seq: 2 });
    const f1 = causalCard("f1", "u1", 1, "2026-12-20T10:00:01.500Z");
    const f2 = causalCard("f2", "u2", 2, "2026-12-20T10:00:04Z");
    const rows = nonDay(displayLines(chatLines([u1, a1, u2]), [f1, f2], undefined, {
      items: [u1, a1, u2],
      settled: true,
      clearFloor: u7ClearFloorInclusive(1),
    }));
    expect(rows.map((row) => row.kind)).toEqual(["chat", "feed"]);
    expect(rows[0]!.kind === "chat" && rows[0]!.line.kind === "segment" ? rows[0]!.line.seg.user?.id : undefined).toBe("u2");
    expect(rows[1]!.kind === "feed" ? rows[1]!.item.id : undefined).toBe("f2");
    // A resolved card anchored to the clipped turn drops with its anchor even when its own causal_seq is high.
    const highOwn = causalCard("f-high", "u1", 99, "2026-12-20T10:00:02Z");
    const afterClip = nonDay(displayLines(chatLines([u1, a1, u2]), [highOwn, f2], undefined, {
      items: [u1, a1, u2],
      settled: true,
      clearFloor: 2,
    }));
    expect(feedRows(afterClip)).toEqual(["feed-f2"]);
  });

  it("keeps an older hub on the safe wall-clock merge without fabricating anchors or holding cards", () => {
    const u1 = causalItem({ causal_seq: undefined });
    const u2 = causalItem({ id: "u2", seq: 2, text: "Second question", ts: "2026-12-20T10:00:05Z", causal_seq: undefined });
    const early: FeedItem = { id: "early", conversation: "u7-display", at: "2026-12-20T10:00:01.500Z", kind: "notice", body: { text: "Early" } };
    const late: FeedItem = { id: "late", conversation: "u7-display", at: "2026-12-20T10:00:06Z", kind: "notice", body: { text: "Late" } };
    const rows = nonDay(displayLines(chatLines([u1, u2]), [late, early], undefined, { items: [u1, u2], settled: false }));
    expect(rows.map((row) => row.kind)).toEqual(["chat", "feed", "chat", "feed"]);
    expect(feedRows(rows)).toEqual(["feed-early", "feed-late"]);
  });

  it("applies branch rewind replacement atomically in the feed store and updates the display order", () => {
    const conversation = "u7-rewind";
    // Feed causal_seq is an independent counter: f1 has a high own value yet its anchor u1 is kept, while f2 has a
    // low own value yet its anchor u2 lies above the transcript boundary and must retire.
    const f1: FeedItem = { id: "f1", conversation, at: "2026-12-20T10:00:01.500Z", kind: "notice", body: { text: "Card f1" }, after_item_id: "u1", causal_seq: 99, causal_epoch: 1 };
    const f2: FeedItem = { id: "f2", conversation, at: "2026-12-20T10:00:04Z", kind: "notice", body: { text: "Card f2" }, after_item_id: "u2", causal_seq: 1, causal_epoch: 1 };
    const unanchored: FeedItem = { id: "unanchored", conversation, at: "2026-12-20T10:00:02Z", kind: "notice", body: { text: "Unanchored card" }, causal_seq: 99, causal_epoch: 1 };
    const ghost: FeedItem = { id: "ghost", conversation, at: "2026-12-20T10:00:03Z", kind: "notice", body: { text: "Ghost card" }, after_item_id: "u-missing", causal_seq: 2, causal_epoch: 1 };
    const f2b: FeedItem = { id: "f2b", conversation, at: "2026-12-20T10:00:04.500Z", kind: "notice", body: { text: "Card f2b" }, after_item_id: "u2b", causal_seq: 2, causal_epoch: 2 };
    const rewind: FeedBranchRewind = {
      toTurn: 1,
      anchorCausalSeqs: new Map([["u1", 1], ["u2", 2]]),
      removedItemIds: new Set(["u2"]),
      visibleItemIds: new Set(["u1", "u2b"]),
    };
    expect(feedCardRetiredByBranchRewind(f1, rewind)).toBe(false);
    expect(feedCardRetiredByBranchRewind(f2, rewind)).toBe(true);
    expect(feedCardRetiredByBranchRewind(unanchored, rewind)).toBe(false);
    expect(feedCardRetiredByBranchRewind(ghost, rewind)).toBe(true);
    receiveFeedItems([f1, f2, unanchored, ghost]);
    applyFeedBranchRewind(conversation, { ...rewind, replacementCards: [f2b] });
    const stored = getFeedState().feeds[conversation];
    expect(stored.map((item) => item.id)).toEqual(["f1", "unanchored", "f2b"]);
    expect(stored.some((item) => item.id === "f2" || item.id === "ghost")).toBe(false);
    const u1 = causalItem();
    const u2b = causalItem({ id: "u2b", seq: 3, text: "Rewritten question", ts: "2026-12-20T10:00:04Z", causal_seq: 2 });
    const rows = nonDay(displayLines(chatLines([u1, u2b]), stored, undefined, { items: [u1, u2b], settled: true }));
    expect(feedRows(rows)).toEqual(["feed-f1", "feed-unanchored", "feed-f2b"]);
    // Even a stale feed list keeps f2 and ghost out when displayLines receives the rewrite plan directly.
    const direct = nonDay(displayLines(chatLines([u1, u2b]), [f1, f2, unanchored, ghost], undefined, {
      items: [u1, u2b],
      settled: true,
      branchRewind: { ...rewind, retiredCardIds: new Set(["f2", "ghost"]), replacementCards: [f2b] },
    }));
    expect(feedRows(direct)).toEqual(["feed-f1", "feed-unanchored", "feed-f2b"]);
    expect(feedRows(direct)).not.toContain("feed-f2");
  });

  it("does not synthesize inline positions for out-of-band dock, tray, decision or plan surfaces", () => {
    const u1 = causalItem();
    const outOfBand = [
      { surface: "dock", id: "dock-only-1" },
      { surface: "tray", id: "tray-only-1" },
      { surface: "decision", id: "decision-1" },
      { surface: "plan", id: "plan-fixed-1" },
    ];
    const f1 = causalCard("f1", "u1", 1, "2026-12-20T10:00:01.500Z");
    const rows = displayLines(chatLines([u1]), [f1], undefined, { items: [u1], settled: true });
    const ids = nonDay(rows).flatMap((row) => (row.kind === "feed" ? [row.item.id] : row.kind === "chat" ? [row.line.id] : []));
    expect(ids).toContain("f1");
    for (const entry of outOfBand) expect(ids).not.toContain(entry.id);
  });
});

describe("U7 ARK review remediations", () => {
  const feedRows = (rows: ReturnType<typeof displayLines>) => rows.filter((row) => row.kind === "feed").map((row) => row.id);
  const nonDay = (rows: ReturnType<typeof displayLines>) => rows.filter((row) => row.kind !== "day");
  const noticeItem = (
    id: string,
    conversation: string,
    at: string,
    text: string,
    causal: Partial<Pick<FeedItem, "after_item_id" | "turn_id" | "causal_seq" | "causal_epoch">> = {},
  ): FeedItem => ({
    id,
    conversation,
    at,
    kind: "notice",
    body: { text },
    ...causal,
  });

  it("keeps an unanchored or missing-anchor card on the feed clear fence instead of the transcript clear floor", () => {
    const conversation = "u7-ark-p13-display";
    const oldUser = causalItem({ id: "u-old", seq: 10, text: "Clipped question", ts: "2026-12-20T10:00:01Z", causal_seq: 10 });
    const keptUser = causalItem({ id: "u-kept", seq: 102, text: "Kept question", ts: "2026-12-20T10:00:05Z", causal_seq: 102 });
    const keptReply = causalItem({
      id: "a-kept", seq: 103, role: "assistant", text: "Kept reply", ts: "2026-12-20T10:00:06Z", causal_seq: 102,
    });
    // Feed causal_seq (11, 12) is an independent counter far below transcript clear_floor_seq 100 -> inclusive floor 101.
    const unanchored = noticeItem("f-feed-11", conversation, "2026-12-20T10:00:07Z", "Feed counter card 11", { causal_seq: 11, causal_epoch: 1 });
    const missingAnchor = noticeItem("f-feed-12", conversation, "2026-12-20T10:00:08Z", "Missing anchor card 12", {
      after_item_id: "u-missing", causal_seq: 12, causal_epoch: 1,
    });
    const anchoredClipped = noticeItem("f-anchored-old", conversation, "2026-12-20T10:00:02Z", "Anchored old card", {
      after_item_id: "u-old", causal_seq: 99, causal_epoch: 1,
    });
    const rows = nonDay(displayLines(chatLines([oldUser, keptUser, keptReply]), [anchoredClipped, unanchored, missingAnchor], undefined, {
      items: [oldUser, keptUser, keptReply],
      conversation,
      settled: true,
      hasMore: false,
      clearFloor: u7ClearFloorInclusive(100),
    }));
    expect(feedRows(rows)).toEqual(["feed-f-feed-11", "feed-f-feed-12"]);
    // Transcript-space anchor clipping still drops a card whose anchor is below the active transcript floor.
    expect(feedRows(rows)).not.toContain("feed-f-anchored-old");
    // Direct display calls also use the conversation's feed clear fence (never the transcript floor) for feed rows.
    const fenceScope = "u7-ark-p13-fence-display";
    setFeedClearFloor(fenceScope, "2026-12-20T10:05:00Z");
    const staleCard = noticeItem("f-stale-display", fenceScope, "2026-12-20T10:06:00Z", "Stale display card", { causal_seq: 5, causal_epoch: 1 });
    const fencedRows = nonDay(displayLines(chatLines([keptUser]), [staleCard], undefined, {
      items: [keptUser], conversation: fenceScope, settled: true, hasMore: false, clearFloor: 101,
    }));
    expect(feedRows(fencedRows)).toEqual([]);
  });

  it("prunes pre-clear causal cards on an advancing clear boundary and rejects late stale rows by the feed clear fence", () => {
    const conversation = "u7-ark-p22-fence";
    const clearAt = "2026-12-20T10:05:00Z";
    const preUnanchored = noticeItem("pre-unanchored", conversation, "2026-12-20T10:06:00Z", "Pre unanchored", { causal_seq: 11, causal_epoch: 1 });
    const preAnchored = noticeItem("pre-anchored", conversation, "2026-12-20T10:06:01Z", "Pre anchored", {
      after_item_id: "u1", causal_seq: 12, causal_epoch: 1,
    });
    const legacyOld = noticeItem("legacy-old", conversation, "2026-12-20T10:04:00Z", "Legacy old");
    const legacyAfter = noticeItem("legacy-after", conversation, "2026-12-20T10:06:30Z", "Legacy after");
    receiveFeedItems([preUnanchored, preAnchored, legacyOld, legacyAfter]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual([
      "legacy-old", "pre-unanchored", "pre-anchored", "legacy-after",
    ]);
    setFeedClearFloor(conversation, clearAt);
    expect(feedClearFloorAtNs(conversation)).toBe(BigInt(Date.parse(clearAt)) * 1_000_000n);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 12 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["legacy-after"]);

    // The transcript clear_floor_seq coordinate never clips feed causal sequences in the store.
    setFeedClearFloorSeq(conversation, 100);
    const postClear = noticeItem("post-clear", conversation, "2026-12-20T09:00:00Z", "Post clear", { causal_seq: 13, causal_epoch: 2 });
    const staleEpoch = noticeItem("stale-epoch", conversation, "2026-12-21T00:00:00Z", "Stale epoch", { causal_seq: 14, causal_epoch: 1 });
    const staleSeq = noticeItem("stale-seq", conversation, "2026-12-21T00:00:01Z", "Stale seq", { causal_seq: 12, causal_epoch: 2 });
    const lateLegacyOld = noticeItem("legacy-late-old", conversation, "2026-12-20T10:04:30Z", "Legacy late old");
    receiveFeedItems([postClear, staleEpoch, staleSeq, lateLegacyOld]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["post-clear", "legacy-after"]);
    expect(feedCardSurvivesClearFence(postClear, feedClearFence(conversation), feedClearFloorAtNs(conversation))).toBe(true);
    expect(feedCardSurvivesClearFence(staleEpoch, feedClearFence(conversation), feedClearFloorAtNs(conversation))).toBe(false);
    expect(feedCardSurvivesClearFence(staleSeq, feedClearFence(conversation), feedClearFloorAtNs(conversation))).toBe(false);

    // A second clear advances the fence generation and pre-clear max without using transcript clear_floor_seq.
    receiveFeedItems([noticeItem("post-clear-2", conversation, "2026-12-20T09:00:01Z", "Post clear 2", { causal_seq: 15, causal_epoch: 2 })]);
    setFeedClearFloor(conversation, "2026-12-20T11:05:00Z");
    const fence2 = feedClearFence(conversation);
    expect(fence2).toEqual({ clearEpoch: 3, clearBeforeSeq: 15 });
    expect(getFeedState().feeds[conversation]?.some((item) => item.causal_epoch === 2)).toBe(false);
    const postClear3 = noticeItem("post-clear-3", conversation, "2026-12-20T11:05:01Z", "Post clear 3", { causal_seq: 16, causal_epoch: 3 });
    receiveFeedItems([postClear3]);
    expect(getFeedState().feeds[conversation]?.some((item) => item.id === "post-clear-3")).toBe(true);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 3, clearBeforeSeq: 15 });
    clearFeedSettledFallback(conversation);

    // A confirmed clear boundary observed only through the transcript clear_floor_seq advance still replaces the
    // pre-clear causal window instead of retaining every causal card.
    const seqBoundary = "u7-ark-p22-seq-boundary";
    receiveFeedItems([
      noticeItem("seq-pre", seqBoundary, "2026-12-20T10:06:00Z", "Seq pre-card", { causal_seq: 4, causal_epoch: 1 }),
      noticeItem("seq-legacy-pre", seqBoundary, "2026-12-20T10:04:00Z", "Seq legacy pre"),
    ]);
    setFeedClearFloorSeq(seqBoundary, 5);
    expect(getFeedState().feeds[seqBoundary]?.map((item) => item.id)).toEqual(["seq-legacy-pre"]);
    expect(feedClearFence(seqBoundary)).toEqual({ clearEpoch: 2, clearBeforeSeq: 4 });
    const seqPost = noticeItem("seq-post", seqBoundary, "2026-12-20T10:06:30Z", "Seq post-card", { causal_seq: 6, causal_epoch: 2 });
    receiveFeedItems([seqPost]);
    expect(getFeedState().feeds[seqBoundary]?.map((item) => item.id)).toEqual(["seq-legacy-pre", "seq-post"]);
  });

  it("matches removed turn identities during branch rewinds, including cards without after_item_id", () => {
    const conversation = "u7-ark-p23-turn";
    const kept: FeedItem = noticeItem("f-kept", conversation, "2026-12-20T10:00:01Z", "Kept", {
      after_item_id: "u1", turn_id: "u1", causal_seq: 5, causal_epoch: 1,
    });
    const turnOnly: FeedItem = noticeItem("f-turn-only", conversation, "2026-12-20T10:00:02Z", "Turn only", {
      turn_id: "u2", causal_seq: 6, causal_epoch: 1,
    });
    const runtimeTurn: FeedItem = noticeItem("f-runtime-turn", conversation, "2026-12-20T10:00:03Z", "Runtime turn", {
      turn_id: "turn-runtime-2", causal_seq: 7, causal_epoch: 1,
    });
    const rewind: FeedBranchRewind = {
      toTurn: 1,
      anchorCausalSeqs: new Map([["u1", 1], ["u2", 2]]),
      removedItemIds: new Set(["u2"]),
      removedTurnIds: new Set(["u2", "turn-runtime-2"]),
      visibleItemIds: new Set(["u1", "u2b"]),
    };
    expect(feedCardRetiredByBranchRewind(turnOnly, rewind)).toBe(true);
    expect(feedCardRetiredByBranchRewind(runtimeTurn, rewind)).toBe(true);
    expect(feedCardRetiredByBranchRewind(kept, rewind)).toBe(false);
    receiveFeedItems([kept, turnOnly, runtimeTurn]);
    applyFeedBranchRewind(conversation, rewind);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-kept"]);
  });

  it("applies structural rewind checks to late-arriving rows and exempts genuine replacements", () => {
    const conversation = "u7-ark-p24-late";
    const kept: FeedItem = noticeItem("f-late-kept", conversation, "2026-12-20T10:00:01Z", "Kept", {
      after_item_id: "u1", causal_seq: 5, causal_epoch: 1,
    });
    const rewind: FeedBranchRewind = {
      toTurn: 1,
      anchorCausalSeqs: new Map([["u1", 1], ["u2", 2]]),
      removedItemIds: new Set(["u2"]),
      removedTurnIds: new Set(["u2"]),
      visibleItemIds: new Set(["u1", "u2b"]),
      retiredCardIds: new Set(["f-retired-at-rewind"]),
    };
    const lateAnchored: FeedItem = noticeItem("f-late-anchor", conversation, "2026-12-20T10:00:02Z", "Late anchored", {
      after_item_id: "u2", causal_seq: 6, causal_epoch: 1,
    });
    const lateTurnOnly: FeedItem = noticeItem("f-late-turn", conversation, "2026-12-20T10:00:02.500Z", "Late turn only", {
      turn_id: "u2", causal_seq: 7, causal_epoch: 1,
    });
    const retiredAtRewrite: FeedItem = noticeItem("f-retired-at-rewind", conversation, "2026-12-20T10:00:03Z", "Retired id", {
      after_item_id: "u1", causal_seq: 8, causal_epoch: 1,
    });
    const replacement: FeedItem = noticeItem("f-replacement", conversation, "2026-12-20T10:00:04Z", "Replacement", {
      after_item_id: "u2b", causal_seq: 9, causal_epoch: 2,
    });
    const reusedReplacement: FeedItem = noticeItem("f-reused-replacement", conversation, "2026-12-20T10:00:05Z", "Reused replacement", {
      after_item_id: "u2b", causal_seq: 10, causal_epoch: 2,
    });
    // Structural retraction checks must still run when retiredCardIds is present.
    expect(feedCardRetiredByBranchRewind(lateAnchored, rewind)).toBe(true);
    expect(feedCardRetiredByBranchRewind(lateTurnOnly, rewind)).toBe(true);
    expect(feedCardRetiredByBranchRewind(retiredAtRewrite, rewind)).toBe(true);
    expect(feedCardRetiredByBranchRewind(replacement, rewind)).toBe(false);
    expect(feedCardRetiredByBranchRewind(reusedReplacement, { ...rewind, retiredCardIds: new Set(["f-reused-replacement"]), replacementCards: [reusedReplacement] })).toBe(false);
    expect(feedCardRetiredByBranchRewind({ ...retiredAtRewrite, causal_epoch: 2, causal_seq: 11 }, { ...rewind, rewriteEpoch: 1 })).toBe(false);
    // A stale in-flight page arriving after the rewrite cannot resurrect the retracted rows in the store.
    receiveFeedItems([kept]);
    applyFeedBranchRewind(conversation, rewind);
    receiveFeedItems([lateAnchored, lateTurnOnly, retiredAtRewrite, replacement]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-late-kept", "f-replacement"]);
    // A genuine post-rewrite replacement carrying the newer causal epoch is exempt even when it reuses a retired id.
    const reusedLate: FeedItem = { ...retiredAtRewrite, at: "2026-12-20T10:00:06Z", causal_epoch: 2, causal_seq: 11 };
    receiveFeedItems([reusedLate]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-late-kept", "f-replacement", "f-retired-at-rewind"]);
  });

  it("persists settled fallback state across turns and clears it on rewrite, clear and conversation scope", () => {
    const conversation = "u7-ark-p12-settled";
    const u1 = causalItem({ id: "u1", seq: 1, text: "First question", ts: "2026-12-20T10:00:01Z", causal_seq: 1 });
    const u2 = causalItem({ id: "u2", seq: 2, text: "Second question", ts: "2026-12-20T10:00:05Z", causal_seq: 2 });
    const free = noticeItem("f-free", conversation, "2026-12-20T10:00:02Z", "Free card", { causal_seq: 1, causal_epoch: 1 });
    const missing = noticeItem("f-missing", conversation, "2026-12-20T10:00:03Z", "Missing anchor card", {
      after_item_id: "u0", causal_seq: 2, causal_epoch: 1,
    });
    const idle = nonDay(displayLines(chatLines([u1]), [free, missing], undefined, {
      items: [u1], conversation, settled: true, hasMore: false,
    }));
    expect(feedRows(idle)).toEqual(["feed-f-free", "feed-f-missing"]);
    expect([...feedSettledFallbackIds(conversation)].sort()).toEqual(["f-free", "f-missing"]);
    // Next turn starts: settledTranscript is false, but previously settled cards stay settled instead of regressing to held.
    const working = nonDay(displayLines(chatLines([u1, u2]), [free, missing], undefined, {
      items: [u1, u2], conversation, settled: false, hasMore: false,
    }));
    expect(feedRows(working)).toEqual(["feed-f-free", "feed-f-missing"]);
    // Another conversation has an isolated settled scope.
    const other = nonDay(displayLines(chatLines([u1, u2]), [{ ...free, conversation: "u7-ark-p12-other", id: "f-other" }], undefined, {
      items: [u1, u2], conversation: "u7-ark-p12-other", settled: false, hasMore: false,
    }));
    expect(feedRows(other)).toEqual([]);
    // An authoritative rewrite clears the persisted state.
    applyFeedBranchRewind(conversation, { toTurn: 2, visibleItemIds: new Set(["u1", "u2"]) });
    expect(feedSettledFallbackIds(conversation).size).toBe(0);
    const afterRewrite = nonDay(displayLines(chatLines([u1, u2]), [free, missing], undefined, {
      items: [u1, u2], conversation, settled: false, hasMore: false,
    }));
    expect(feedRows(afterRewrite)).toEqual([]);
    // Settle again, then a clear boundary clears it too.
    const idleAgain = nonDay(displayLines(chatLines([u1, u2]), [free], undefined, {
      items: [u1, u2], conversation, settled: true, hasMore: false,
    }));
    expect(feedRows(idleAgain)).toEqual(["feed-f-free"]);
    setFeedClearFloorSeq(conversation, 1);
    const afterClear = nonDay(displayLines(chatLines([u1, u2]), [free], undefined, {
      items: [u1, u2], conversation, settled: false, hasMore: false,
    }));
    expect(feedRows(afterClear)).toEqual([]);

    // A persistent display-side rewind filter (the active rewrite retained by the chat) does not discard later settled state.
    const filteredScope = "u7-ark-p12-rewind-filter";
    const filteredCard = noticeItem("f-filtered", filteredScope, "2026-12-20T10:00:02Z", "Filtered card", { causal_seq: 1, causal_epoch: 1 });
    const displayRewind: FeedBranchRewind = {
      toTurn: 2,
      anchorCausalSeqs: new Map([["u1", 1], ["u2", 2]]),
      removedItemIds: new Set(["u-removed"]),
      visibleItemIds: new Set(["u1", "u2"]),
    };
    const filteredIdle = nonDay(displayLines(chatLines([u1]), [filteredCard], undefined, {
      items: [u1], conversation: filteredScope, settled: true, hasMore: false, branchRewind: displayRewind,
    }));
    expect(feedRows(filteredIdle)).toEqual(["feed-f-filtered"]);
    const filteredWorking = nonDay(displayLines(chatLines([u1, u2]), [filteredCard], undefined, {
      items: [u1, u2], conversation: filteredScope, settled: false, hasMore: false, branchRewind: displayRewind,
    }));
    expect(feedRows(filteredWorking)).toEqual(["feed-f-filtered"]);
  });

  it("keeps the legacy clear fence independent from causal fields and exposes fence helpers", () => {
    const fence: FeedClearFence = { clearEpoch: 2, clearBeforeSeq: 9 };
    const legacy: FeedItem = noticeItem("legacy", "u7-ark-fence-helper", "2026-12-20T10:00:00Z", "Legacy");
    const boundary: FeedItem = noticeItem("boundary", "u7-ark-fence-helper", "2026-12-20T10:00:01Z", "Boundary", { causal_seq: 9, causal_epoch: 2 });
    const post: FeedItem = noticeItem("post", "u7-ark-fence-helper", "2026-12-20T10:00:02Z", "Post", { causal_seq: 10, causal_epoch: 2 });
    expect(feedCardSurvivesClearFence(legacy, fence)).toBe(true);
    expect(feedCardSurvivesClearFence(boundary, fence)).toBe(false);
    expect(feedCardSurvivesClearFence(post, fence)).toBe(true);
    expect(feedCardSurvivesClearFence(legacy, fence, BigInt(Date.parse("2026-12-20T10:00:00Z")) * 1_000_000n)).toBe(false);
    expect(feedCardSurvivesClearFence(legacy, { clearEpoch: 0, clearBeforeSeq: 0 })).toBe(true);
    // Replacing the pre-clear window on a confirmed clear with a held card that never had an anchor must not survive to settle.
    const conversation = "u7-ark-p22-held";
    const heldPre = noticeItem("held-pre", conversation, "2026-12-20T10:10:00Z", "Held pre", { causal_seq: 3, causal_epoch: 1 });
    receiveFeedItems([heldPre]);
    setFeedClearFloor(conversation, "2026-12-20T10:05:00Z");
    expect(getFeedState().feeds[conversation]?.some((item) => item.id === "held-pre")).toBe(false);
  });
});

describe("U7 ARK rework clear-fence boundaries", () => {
  const feedRows = (rows: ReturnType<typeof displayLines>) => rows.filter((row) => row.kind === "feed").map((row) => row.id);
  const nonDay = (rows: ReturnType<typeof displayLines>) => rows.filter((row) => row.kind !== "day");
  const noticeItem = (
    id: string,
    conversation: string,
    at: string,
    text: string,
    causal: Partial<Pick<FeedItem, "after_item_id" | "turn_id" | "causal_seq" | "causal_epoch">> = {},
  ): FeedItem => ({
    id,
    conversation,
    at,
    kind: "notice",
    body: { text },
    ...causal,
  });

  afterEach(() => {
    disconnect();
    reset();
    vi.unstubAllGlobals();
  });

  it("applies paired clear_floor_at and clear_floor_seq once, keeps post-clear epoch=2 rows and advances once for a true next clear", () => {
    const conversation = "u7-ark-rework-pair";
    const clearAt = "2026-12-20T10:05:00Z";
    const nextClearAt = "2026-12-20T11:05:00Z";
    const pre = noticeItem("pair-pre", conversation, "2026-12-20T10:06:00Z", "Pre clear", { causal_seq: 11, causal_epoch: 1 });
    const postLive = noticeItem("pair-post-live", conversation, "2026-12-20T10:06:01Z", "Post live", { causal_seq: 12, causal_epoch: 2 });
    receiveFeedItems([pre, postLive]);
    setFeedClearFloor(conversation, clearAt);
    setFeedClearFloorSeq(conversation, 101);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 11 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["pair-post-live"]);
    const postServer = noticeItem("pair-post-server", conversation, "2026-12-20T10:06:02Z", "Post server", { causal_seq: 13, causal_epoch: 2 });
    receiveFeedItems([postServer]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["pair-post-live", "pair-post-server"]);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 11 });

    setFeedClearBoundary(conversation, { at: nextClearAt, seq: 102 });
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 3, clearBeforeSeq: 13 });
    expect(getFeedState().feeds[conversation]?.some((item) => item.causal_epoch === 2)).toBe(false);
    const postClear3 = noticeItem("pair-post-clear-3", conversation, "2026-12-20T11:05:01Z", "Post clear 3", { causal_seq: 14, causal_epoch: 3 });
    receiveFeedItems([postClear3]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["pair-post-clear-3"]);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 3, clearBeforeSeq: 13 });

    // The paired signals in reverse order also advance once and preserve the post-clear epoch=2 row.
    const reverse = "u7-ark-rework-pair-reverse";
    const reversePre = noticeItem("reverse-pre", reverse, "2026-12-20T10:06:00Z", "Reverse pre", { causal_seq: 11, causal_epoch: 1 });
    const reversePost = noticeItem("reverse-post", reverse, "2026-12-20T10:06:01Z", "Reverse post", { causal_seq: 12, causal_epoch: 2 });
    receiveFeedItems([reversePre, reversePost]);
    setFeedClearFloorSeq(reverse, 101);
    setFeedClearFloor(reverse, clearAt);
    expect(feedClearFence(reverse)).toEqual({ clearEpoch: 2, clearBeforeSeq: 11 });
    expect(getFeedState().feeds[reverse]?.map((item) => item.id)).toEqual(["reverse-post"]);

    // A true next clear with an unchanged transcript clear_floor_seq still advances the fence exactly once.
    const sameSeq = "u7-ark-rework-pair-same-seq";
    const samePre = noticeItem("same-pre", sameSeq, "2026-12-20T10:06:00Z", "Same seq pre", { causal_seq: 11, causal_epoch: 1 });
    const samePost = noticeItem("same-post", sameSeq, "2026-12-20T10:06:01Z", "Same seq post", { causal_seq: 12, causal_epoch: 2 });
    receiveFeedItems([samePre, samePost]);
    setFeedClearFloor(sameSeq, clearAt);
    setFeedClearFloorSeq(sameSeq, 101);
    setFeedClearFloor(sameSeq, nextClearAt);
    setFeedClearFloorSeq(sameSeq, 101);
    expect(feedClearFence(sameSeq)).toEqual({ clearEpoch: 3, clearBeforeSeq: 12 });
    expect(getFeedState().feeds[sameSeq]?.some((item) => item.causal_epoch === 2)).toBe(false);
  });

  it("aligns an empty-store clear fence upward on post-clear epoch rows, rejects stale epoch rows and keeps out-of-order same-generation rows", () => {
    const conversation = "u7-ark-rework-align";
    setFeedClearFloorSeq(conversation, 101);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    const post = noticeItem("align-post", conversation, "2026-12-20T10:05:01Z", "Aligned post", { causal_seq: 16, causal_epoch: 3 });
    receiveFeedItems([post]);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 3, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["align-post"]);
    const outOfOrder = noticeItem("align-ooo", conversation, "2026-12-20T10:05:02Z", "Aligned early seq", { causal_seq: 15, causal_epoch: 3 });
    const stale = noticeItem("align-stale", conversation, "2026-12-20T10:05:03Z", "Stale epoch", { causal_seq: 10, causal_epoch: 2 });
    receiveFeedItems([outOfOrder, stale]);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 3, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["align-post", "align-ooo"]);

    // An equal-epoch post-clear row confirms and freezes the inferred epoch 2 fence, so a later epoch 3 row stays at
    // epoch 2 instead of raising the fence and deleting the confirmed row.
    const confirmed = "u7-ark-rework-align-confirmed";
    setFeedClearFloorSeq(confirmed, 101);
    const confirmedFirst = noticeItem("align-confirmed-first", confirmed, "2026-12-20T10:05:01Z", "Confirmed first", { causal_seq: 10, causal_epoch: 2 });
    receiveFeedItems([confirmedFirst]);
    expect(feedClearFence(confirmed)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[confirmed]?.map((item) => item.id)).toEqual(["align-confirmed-first"]);
    const confirmedLater = noticeItem("align-confirmed-later", confirmed, "2026-12-20T10:05:02Z", "Confirmed later", { causal_seq: 16, causal_epoch: 3 });
    receiveFeedItems([confirmedLater]);
    expect(feedClearFence(confirmed)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[confirmed]?.map((item) => item.id)).toEqual(["align-confirmed-first", "align-confirmed-later"]);

    // A stale pre-clear row below the fence never finalizes the provisional fence; a later epoch 3 row still aligns.
    const staleGuard = "u7-ark-rework-align-stale-guard";
    setFeedClearFloorSeq(staleGuard, 101);
    const staleBelow = noticeItem("align-stale-below", staleGuard, "2026-12-20T10:05:01Z", "Stale below fence", { causal_seq: 10, causal_epoch: 1 });
    receiveFeedItems([staleBelow]);
    expect(feedClearFence(staleGuard)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[staleGuard]?.map((item) => item.id) ?? []).toEqual([]);
    const staleGuardPost = noticeItem("align-stale-guard-post", staleGuard, "2026-12-20T10:05:02Z", "Post after stale", { causal_seq: 16, causal_epoch: 3 });
    receiveFeedItems([staleGuardPost]);
    expect(feedClearFence(staleGuard)).toEqual({ clearEpoch: 3, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[staleGuard]?.map((item) => item.id)).toEqual(["align-stale-guard-post"]);

    // The next true clear advances from the aligned generation 3 to 4.
    setFeedClearBoundary(conversation, { at: "2026-12-20T11:05:00Z", seq: 102 });
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 4, clearBeforeSeq: 16 });
    const post4 = noticeItem("align-post-4", conversation, "2026-12-20T11:05:01Z", "Post 4", { causal_seq: 17, causal_epoch: 4 });
    const stale3 = noticeItem("align-stale-3", conversation, "2026-12-20T11:05:02Z", "Stale 3", { causal_seq: 16, causal_epoch: 3 });
    receiveFeedItems([post4, stale3]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["align-post-4"]);
  });

  it("aligns the clear fence and prunes stale lower-epoch rows received through loadFeed", async () => {
    const conversation = "u7-ark-rework-loadfeed";
    setFeedClearFloorSeq(conversation, 101);
    const staleBelow = noticeItem("load-buffered-stale", conversation, "2026-12-20T10:05:00Z", "Buffered stale", { causal_seq: 10, causal_epoch: 1 });
    receiveFeedItems([staleBelow]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id) ?? []).toEqual([]);
    const pageItems = [
      noticeItem("load-page-stale", conversation, "2026-12-20T10:05:01Z", "Page stale", { causal_seq: 11, causal_epoch: 1 }),
      noticeItem("load-page-post", conversation, "2026-12-20T10:05:02Z", "Page post", { causal_seq: 16, causal_epoch: 3 }),
      noticeItem("load-page-early-seq", conversation, "2026-12-20T10:05:03Z", "Page early seq", { causal_seq: 15, causal_epoch: 3 }),
    ];
    vi.stubGlobal("localStorage", { getItem: () => "tok", setItem() {}, removeItem() {} });
    vi.stubGlobal("location", { protocol: "http:", host: "localhost" });
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://localhost");
      if (!url.pathname.endsWith("/feed")) return Response.json({});
      return Response.json({ items: pageItems, clear_floor_seq: 101, next_cursor: "" });
    }));
    await loadFeed(conversation);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 3, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["load-page-post", "load-page-early-seq"]);
  });

  it("ignores stale boundary replays while pending and advances the fence once for the real next boundary", () => {
    const conversation = "u7-ark-rework-round2-stale-at";
    const T1 = "2026-12-20T10:05:00Z";
    const T2 = "2026-12-20T11:05:00Z";
    const pre = noticeItem("r2-pre", conversation, "2026-12-20T10:06:00Z", "Round2 pre", { causal_seq: 11, causal_epoch: 1 });
    const post = noticeItem("r2-post", conversation, "2026-12-20T10:06:01Z", "Round2 post", { causal_seq: 12, causal_epoch: 2 });
    const post2 = noticeItem("r2-post2", conversation, "2026-12-20T10:06:02Z", "Round2 post2", { causal_seq: 13, causal_epoch: 2 });
    receiveFeedItems([pre, post, post2]);
    setFeedClearBoundary(conversation, { at: T1, seq: 101 });
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 11 });
    // Identical boundary replay is idempotent.
    setFeedClearBoundary(conversation, { at: T1, seq: 101 });
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 11 });

    // at-only new clear leaves pending="seq" while the store still has only the prior fence evidence.
    setFeedClearFloor(conversation, T2);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 3, clearBeforeSeq: 13 });
    // Stale replay of the older full pair must neither clear pending nor advance the fence.
    setFeedClearBoundary(conversation, { at: T1, seq: 101 });
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 3, clearBeforeSeq: 13 });
    // The complete boundary of the new clear pairs with the pending at-only boundary and advances once.
    setFeedClearBoundary(conversation, { at: T2, seq: 202 });
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 3, clearBeforeSeq: 13 });
    const epoch3 = noticeItem("r2-post3", conversation, "2026-12-20T11:05:01Z", "Round2 epoch3", { causal_seq: 14, causal_epoch: 3 });
    receiveFeedItems([epoch3]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["r2-post3"]);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 3, clearBeforeSeq: 13 });
  });

  it("symmetric seq-only pending boundary ignores stale pair replays and pairs the newer at once", () => {
    const conversation = "u7-ark-rework-round2-stale-seq";
    const T1 = "2026-12-20T10:05:00Z";
    const T2 = "2026-12-20T11:05:00Z";
    const S2 = 202;
    const pre = noticeItem("r2s-pre", conversation, "2026-12-20T10:06:00Z", "Round2s pre", { causal_seq: 11, causal_epoch: 1 });
    const post = noticeItem("r2s-post", conversation, "2026-12-20T10:06:01Z", "Round2s post", { causal_seq: 12, causal_epoch: 2 });
    receiveFeedItems([pre, post]);

    // seq-only clear boundary advances once and leaves pending="at".
    setFeedClearFloorSeq(conversation, S2);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 11 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["r2s-post"]);
    // Old full pair replay while pending="at" must be ignored symmetrically (no pending clear, no at snapshot, no
    // fence advance).
    setFeedClearBoundary(conversation, { at: T1, seq: 101 });
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 11 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["r2s-post"]);
    // The real newer at pairs with the pending seq-only boundary without advancing the fence again.
    setFeedClearBoundary(conversation, { at: T2, seq: S2 });
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 11 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["r2s-post"]);
    const epoch2AfterPair = noticeItem("r2s-post2", conversation, "2026-12-20T11:05:01Z", "Round2s epoch2", { causal_seq: 13, causal_epoch: 2 });
    receiveFeedItems([epoch2AfterPair]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["r2s-post", "r2s-post2"]);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 11 });
  });

  it("still clips transcript-space clear floor cards without comparing feed causal_seq to clear_floor_seq", () => {
    const conversation = "u7-ark-rework-display";
    const oldUser = causalItem({ id: "old-u", seq: 10, text: "Old question", ts: "2026-12-20T10:00:01Z", causal_seq: 10 });
    const keptUser = causalItem({ id: "kept-u", seq: 102, text: "Kept question", ts: "2026-12-20T10:00:05Z", causal_seq: 102 });
    const keptReply = causalItem({ id: "kept-a", seq: 103, role: "assistant", text: "Kept reply", ts: "2026-12-20T10:00:06Z", causal_seq: 102 });
    setFeedClearFloorSeq(conversation, 101);
    const unanchored = noticeItem("rework-unanchored", conversation, "2026-12-20T10:00:07Z", "Feed 11", { causal_seq: 11, causal_epoch: 2 });
    const clippedAnchor = noticeItem("rework-clipped", conversation, "2026-12-20T10:00:02Z", "Anchored old", { after_item_id: "old-u", causal_seq: 99, causal_epoch: 2 });
    const rows = nonDay(displayLines(chatLines([oldUser, keptUser, keptReply]), [clippedAnchor, unanchored], undefined, {
      items: [oldUser, keptUser, keptReply],
      conversation,
      settled: true,
      hasMore: false,
      clearFloor: u7ClearFloorInclusive(100),
    }));
    expect(feedRows(rows)).toEqual(["feed-rework-unanchored"]);
  });

  it("finalizes a provisional clear fence after one alignment and freezes it on branch rewrite", () => {
    const single = "u7-ark-r4-provisional-once";
    setFeedClearFloorSeq(single, 101);
    expect(feedClearFence(single)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    receiveFeedItems([noticeItem("r4-first", single, "2026-12-20T10:05:01Z", "R4 first", { causal_seq: 16, causal_epoch: 3 })]);
    expect(feedClearFence(single)).toEqual({ clearEpoch: 3, clearBeforeSeq: 0 });
    receiveFeedItems([noticeItem("r4-later", single, "2026-12-20T10:05:02Z", "R4 later", { causal_seq: 17, causal_epoch: 4 })]);
    expect(feedClearFence(single)).toEqual({ clearEpoch: 3, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[single]?.map((item) => item.id)).toEqual(["r4-first", "r4-later"]);

    const rewritten = "u7-ark-r4-provisional-rewrite";
    setFeedClearFloorSeq(rewritten, 101);
    expect(feedClearFence(rewritten)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    applyFeedBranchRewind(rewritten, { toTurn: 1, removedItemIds: new Set(["u0"]), visibleItemIds: new Set(["u9"]) });
    receiveFeedItems([noticeItem("r4-rewrite-epoch3", rewritten, "2026-12-20T10:05:01Z", "R4 rewrite epoch3", {
      after_item_id: "u9", causal_seq: 16, causal_epoch: 3,
    })]);
    expect(feedClearFence(rewritten)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[rewritten]?.map((item) => item.id)).toEqual(["r4-rewrite-epoch3"]);
  });

  it("finalizes a provisional clear fence on equal-epoch arrivals in separate, batched and reverse-batched batches", () => {
    const clearAt = "2026-12-20T10:02:00Z";
    const setup = (conversation: string) => {
      setFeedClearBoundary(conversation, { at: clearAt, seq: 202 });
      expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    };
    const post = (conversation: string) => noticeItem("r5-post", conversation, "2026-12-20T10:03:01Z", "Post clear row", {
      after_item_id: "u9", causal_seq: 204, causal_epoch: 2,
    });
    const rewrite = (conversation: string) => noticeItem("r5-f10b", conversation, "2026-12-20T10:04:31Z", "Post clear rewrite row", {
      after_item_id: "u10b", causal_seq: 206, causal_epoch: 3,
    });

    const separate = "u7-ark-r5-a1-separate";
    setup(separate);
    receiveFeedItems([post(separate)]);
    expect(feedClearFence(separate)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[separate]?.map((item) => item.id)).toEqual(["r5-post"]);
    receiveFeedItems([rewrite(separate)]);
    expect(feedClearFence(separate)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[separate]?.map((item) => item.id)).toEqual(["r5-post", "r5-f10b"]);

    const forward = "u7-ark-r5-a1-batch-forward";
    setup(forward);
    receiveFeedItems([post(forward), rewrite(forward)]);
    expect(feedClearFence(forward)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[forward]?.map((item) => item.id)).toEqual(["r5-post", "r5-f10b"]);

    const reverse = "u7-ark-r5-a1-batch-reverse";
    setup(reverse);
    receiveFeedItems([rewrite(reverse), post(reverse)]);
    expect(feedClearFence(reverse)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[reverse]?.map((item) => item.id)).toEqual(["r5-post", "r5-f10b"]);

    const multiClear = "u7-ark-r5-a1-multi-clear";
    setup(multiClear);
    const epoch5 = noticeItem("r5-epoch5", multiClear, "2026-12-20T10:05:01Z", "Epoch 5 row", { causal_seq: 216, causal_epoch: 5 });
    receiveFeedItems([epoch5]);
    expect(feedClearFence(multiClear)).toEqual({ clearEpoch: 5, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[multiClear]?.map((item) => item.id)).toEqual(["r5-epoch5"]);
    const epoch4 = noticeItem("r5-epoch4", multiClear, "2026-12-20T10:05:02Z", "Epoch 4 row", { causal_seq: 215, causal_epoch: 4 });
    receiveFeedItems([epoch4]);
    expect(feedClearFence(multiClear)).toEqual({ clearEpoch: 5, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[multiClear]?.map((item) => item.id)).toEqual(["r5-epoch5"]);
  });

  it("keeps a frozen provisional fence and post-clear cards across branch rewind and late arrivals", () => {
    const conversation = "u7-ark-r5-a2-freeze";
    setFeedClearBoundary(conversation, { at: "2026-12-20T10:02:00Z", seq: 202 });
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    applyFeedBranchRewind(conversation, {
      toTurn: 203,
      anchorCausalSeqs: new Map([["u9", 203], ["u10", 303]]),
      removedItemIds: new Set(["u10"]),
      removedTurnIds: new Set(["turn-205"]),
      visibleItemIds: new Set(["u9", "u10b"]),
    });
    const rewrite = noticeItem("r5-a2-f10b", conversation, "2026-12-20T10:04:31Z", "A2 rewrite row", {
      after_item_id: "u10b", turn_id: "turn-206", causal_seq: 206, causal_epoch: 3,
    });
    receiveFeedItems([rewrite]);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    const post = noticeItem("r5-a2-post", conversation, "2026-12-20T10:03:01Z", "A2 post row", {
      after_item_id: "u9", turn_id: "turn-204", causal_seq: 204, causal_epoch: 2,
    });
    receiveFeedItems([post]);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    const lateOld = noticeItem("r5-a2-old", conversation, "2026-12-20T10:04:01Z", "A2 old branch row", {
      after_item_id: "u10", turn_id: "turn-205", causal_seq: 205, causal_epoch: 2,
    });
    receiveFeedItems([lateOld]);
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 0 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["r5-a2-post", "r5-a2-f10b"]);
  });

  it("does not let a pre-boundary post-clear rewrite bump corrupt the clear epoch", () => {
    const conversation = "u7-ark-r5-pre-boundary-rewrite";
    const oldCard = noticeItem("r5-pre-old", conversation, "2026-12-20T10:00:03.500Z", "Old branch row", {
      after_item_id: "u2", causal_seq: 50, causal_epoch: 1,
    });
    receiveFeedItems([oldCard]);
    applyFeedBranchRewind(conversation, {
      toTurn: 0,
      anchorCausalSeqs: new Map([["u1", 1], ["u2", 2]]),
      removedItemIds: new Set(["u1", "u2"]),
      visibleItemIds: new Set(["u9", "u10"]),
      visibleTranscriptMinSeq: 203,
    });
    const post = noticeItem("r5-pre-post", conversation, "2026-12-20T10:03:01Z", "Pre boundary post row", {
      after_item_id: "u9", causal_seq: 204, causal_epoch: 2,
    });
    const parent = noticeItem("r5-pre-parent", conversation, "2026-12-20T10:04:01Z", "Pre boundary parent row", {
      after_item_id: "u10", causal_seq: 205, causal_epoch: 2,
    });
    receiveFeedItems([post, parent]);
    setFeedClearBoundary(conversation, { at: "2026-12-20T10:02:00Z", seq: 202 });
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 50 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["r5-pre-post", "r5-pre-parent"]);
  });

  it("keeps the clear epoch at the boundary generation when a post-clear rewrite precedes a late boundary", () => {
    const conversation = "u7-ark-r5-late-boundary-rewrite";
    const oldCard = noticeItem("r5-late-old", conversation, "2026-12-20T10:00:03.500Z", "Late old row", {
      after_item_id: "u2", causal_seq: 50, causal_epoch: 1,
    });
    receiveFeedItems([oldCard]);
    applyFeedBranchRewind(conversation, {
      toTurn: 0,
      anchorCausalSeqs: new Map([["u1", 1], ["u2", 2]]),
      removedItemIds: new Set(["u1", "u2"]),
      visibleItemIds: new Set(["u9", "u10"]),
      visibleTranscriptMinSeq: 203,
    });
    const post = noticeItem("r5-late-post", conversation, "2026-12-20T10:03:01Z", "Late post row", {
      after_item_id: "u9", causal_seq: 204, causal_epoch: 2,
    });
    const parent = noticeItem("r5-late-parent", conversation, "2026-12-20T10:04:01Z", "Late parent row", {
      after_item_id: "u10", causal_seq: 205, causal_epoch: 2,
    });
    receiveFeedItems([post, parent]);
    applyFeedBranchRewind(conversation, {
      toTurn: 203,
      anchorCausalSeqs: new Map([["u9", 203], ["u10", 303]]),
      removedItemIds: new Set(["u10"]),
      visibleItemIds: new Set(["u9", "u10b"]),
      visibleTranscriptMinSeq: 203,
    });
    const replacement = noticeItem("r5-late-f10b", conversation, "2026-12-20T10:04:31Z", "Late rewrite row", {
      after_item_id: "u10b", causal_seq: 206, causal_epoch: 3,
    });
    receiveFeedItems([replacement]);
    setFeedClearBoundary(conversation, { at: "2026-12-20T10:02:00Z", seq: 202 });
    expect(feedClearFence(conversation)).toEqual({ clearEpoch: 2, clearBeforeSeq: 50 });
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["r5-late-post", "r5-late-f10b"]);
  });
});

describe("U7 branch rewind across unloaded earlier history", () => {
  const legacyManager: Manager = { id: BUILTIN_MANAGER, name: "Assistant", online: true };
  const tailManager: Manager = { id: "tail-u7-rewind", name: "Tail", online: true, feed_tail: true };
  const feedRows = (rows: ReturnType<typeof displayLines>) => rows.filter((row) => row.kind === "feed").map((row) => row.id);
  const nonDay = (rows: ReturnType<typeof displayLines>) => rows.filter((row) => row.kind !== "day");
  const noticeItem = (
    id: string,
    conversation: string,
    at: string,
    text: string,
    causal: Partial<Pick<FeedItem, "after_item_id" | "turn_id" | "causal_seq" | "causal_epoch">> = {},
  ): FeedItem => ({
    id,
    conversation,
    at,
    kind: "notice",
    body: { text },
    ...causal,
  });
  const transcriptItems = (): Item[] => [
    causalItem({ id: "u1", seq: 1, text: "Older question one", ts: "2026-12-20T10:00:01Z", causal_seq: 1 }),
    causalItem({ id: "u2", seq: 2, text: "Older question two", ts: "2026-12-20T10:00:02Z", causal_seq: 2 }),
    causalItem({ id: "u3", seq: 3, text: "Older question three", ts: "2026-12-20T10:00:03Z", causal_seq: 3 }),
    causalItem({ id: "u4", seq: 4, text: "Window question four", ts: "2026-12-20T10:00:04Z", causal_seq: 4 }),
  ];
  const windowRewind = (earlierHistoryPending = true): FeedBranchRewind => ({
    toTurn: 4,
    anchorCausalSeqs: new Map([["u4", 4], ["u5", 5]]),
    removedItemIds: new Set(["u5"]),
    removedTurnIds: new Set(["u5", "turn-5"]),
    visibleItemIds: new Set(["u4"]),
    visibleTranscriptMinSeq: 4,
    earlierHistoryPending,
    rewriteEpoch: 1,
  });
  const setupTail = async (
    conversation: string,
    firstPage: FeedItem[],
    olderPages: Record<string, { items: FeedItem[]; older_cursor?: string }> = {},
    firstOlderCursor?: string,
  ) => {
    setRoster({ managers: [legacyManager, tailManager], default: legacyManager.id });
    noteConversation(conversation, tailManager.id);
    vi.stubGlobal("localStorage", { getItem: () => "tok", setItem() {}, removeItem() {} });
    vi.stubGlobal("location", { protocol: "http:", host: "localhost" });
    const queries: string[] = [];
    const fetcher = vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://localhost");
      if (!url.pathname.endsWith("/feed")) return Response.json({});
      queries.push(url.search);
      const cursor = url.searchParams.get("older_cursor");
      if (cursor) {
        const page = olderPages[cursor] ?? { items: [] };
        return Response.json({ items: page.items, ...(page.older_cursor !== undefined ? { older_cursor: page.older_cursor } : {}) });
      }
      return Response.json({
        items: firstPage,
        watermark: "2026-12-20T10:00:06Z",
        ...(firstOlderCursor !== undefined ? { older_cursor: firstOlderCursor } : {}),
      });
    });
    vi.stubGlobal("fetch", fetcher);
    await loadFeed(conversation);
    return { queries, fetcher };
  };
  const windowCards = (conversation: string) => ({
    f4: noticeItem("f4", conversation, "2026-12-20T10:00:04.100Z", "Window card four", {
      after_item_id: "u4", turn_id: "turn-4", causal_seq: 71, causal_epoch: 1,
    }),
    f5: noticeItem("f5", conversation, "2026-12-20T10:00:05.100Z", "Retracted window card five", {
      after_item_id: "u5", turn_id: "turn-5", causal_seq: 72, causal_epoch: 1,
    }),
  });
  const olderCards = (conversation: string) => ({
    // Divergent coordinate spaces: the independent feed counter (44) is far above transcript toTurn (4).
    c1: noticeItem("c1", conversation, "2026-12-20T10:00:01.100Z", "Older causal card one", {
      after_item_id: "u1", turn_id: "turn-1", causal_seq: 44, causal_epoch: 1,
    }),
    legacyC1: noticeItem("legacy-c1", conversation, "2026-12-20T10:00:01.200Z", "Older legacy card one", {
      after_item_id: "u1",
    }),
    staleAnchor5: noticeItem("stale-anchor-5", conversation, "2026-12-20T10:05:00Z", "Stale retracted anchor five", {
      after_item_id: "u5", turn_id: "turn-5", causal_seq: 90, causal_epoch: 1,
    }),
    staleTurn5: noticeItem("stale-turn-5", conversation, "2026-12-20T10:05:01Z", "Stale retracted turn five", {
      turn_id: "turn-5", causal_seq: 91, causal_epoch: 1,
    }),
    // Divergent coordinate spaces: the independent feed counter (1) is below transcript toTurn (4), yet its
    // anchor u7 is not loaded or retained so it must defer instead of leaking into the active feed.
    tail7: noticeItem("tail-7", conversation, "2026-12-20T10:05:02Z", "Unloaded retracted tail seven", {
      after_item_id: "u7", turn_id: "turn-7", causal_seq: 1, causal_epoch: 1,
    }),
  });

  afterEach(() => {
    disconnect();
    reset();
    resetRoster();
    resetManagerChoice();
    vi.unstubAllGlobals();
  });

  it("classifies keep, defer and retire without comparing feed causal_seq with transcript space", () => {
    const conversation = "u7-rewind-earlier-unit";
    const rewind = windowRewind();
    const cards = windowCards(conversation);
    const older = olderCards(conversation);
    const replacement = noticeItem("f-replacement", conversation, "2026-12-20T10:00:08Z", "New epoch replacement", {
      after_item_id: "u9", causal_seq: 1, causal_epoch: 2,
    });
    const retired = noticeItem("f-retired-id", conversation, "2026-12-20T10:00:01.300Z", "Retired card id", {
      after_item_id: "u1", causal_seq: 44, causal_epoch: 1,
    });
    const anchorSeqBeyond = noticeItem("f-anchor-seq-beyond", conversation, "2026-12-20T10:00:07Z", "Anchor seq beyond", {
      after_item_id: "u7", causal_seq: 1, causal_epoch: 1,
    });
    const unanchored = noticeItem("f-unanchored", conversation, "2026-12-20T10:00:02.500Z", "Unanchored", {
      causal_seq: 1, causal_epoch: 1,
    });
    const vanished = noticeItem("f-vanished", conversation, "2026-12-20T10:00:01.500Z", "Vanished anchor", {
      after_item_id: "u-missing", causal_seq: 1, causal_epoch: 1,
    });
    expect(feedCardBranchRewindVerdict(cards.f4, rewind)).toBe("keep");
    expect(feedCardBranchRewindVerdict(older.c1, rewind)).toBe("defer");
    expect(feedCardBranchRewindVerdict(older.legacyC1, rewind)).toBe("defer");
    expect(feedCardBranchRewindVerdict(older.tail7, rewind)).toBe("defer");
    expect(feedCardBranchRewindVerdict(older.tail7, { ...rewind, earlierHistoryPending: false })).toBe("defer");
    expect(feedCardBranchRewindVerdict(older.staleAnchor5, rewind)).toBe("retire");
    expect(feedCardBranchRewindVerdict(older.staleTurn5, rewind)).toBe("retire");
    expect(feedCardBranchRewindVerdict(retired, { ...rewind, retiredCardIds: new Set(["f-retired-id"]) })).toBe("retire");
    expect(feedCardBranchRewindVerdict({ ...retired, causal_epoch: 2 }, {
      ...rewind, retiredCardIds: new Set(["f-retired-id"]),
    })).toBe("keep");
    expect(feedCardBranchRewindVerdict(anchorSeqBeyond, rewind)).toBe("defer");
    expect(feedCardBranchRewindVerdict(anchorSeqBeyond, {
      ...rewind, anchorCausalSeqs: new Map([["u4", 4], ["u7", 7]]), visibleItemIds: new Set(["u4"]),
    })).toBe("retire");
    expect(feedCardBranchRewindVerdict(replacement, rewind)).toBe("keep");
    expect(feedCardBranchRewindVerdict(unanchored, rewind)).toBe("keep");
    expect(feedCardBranchRewindVerdict(vanished, { ...rewind, earlierHistoryPending: false })).toBe("defer");
    // Display/store filtering drops deferred cards until their anchor arrives, while keep cards stay drawn.
    expect(feedCardRetiredByBranchRewind(older.c1, rewind)).toBe(true);
    expect(feedCardRetiredByBranchRewind(cards.f4, rewind)).toBe(false);
    expect(feedCardRetiredByBranchRewind(vanished, { ...rewind, earlierHistoryPending: false })).toBe(true);
  });

  it("keeps a divergent-coordinate older card when the transcript loads before the older feed page", async () => {
    const conversation = "u7-rewind-earlier-transcript-first";
    const cards = windowCards(conversation);
    const older = olderCards(conversation);
    const transcript = transcriptItems();
    const { queries } = await setupTail(conversation, [cards.f4, cards.f5], {
      "older-1": { items: [older.c1, older.legacyC1, older.staleAnchor5, older.staleTurn5, older.tail7], older_cursor: "" },
    }, "older-1");
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4", "f5"]);
    applyFeedBranchRewind(conversation, windowRewind());
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);
    const extended = extendFeedBranchRewindTranscript(conversation, transcript, false);
    expect(extended).toBeDefined();
    const context = extended ?? windowRewind();
    await loadEarlierFeed(conversation, Date.parse(cards.f4.at));
    expect(queries.some((query) => query.includes("older_cursor=older-1"))).toBe(true);
    const stored = getFeedState().feeds[conversation] ?? [];
    expect(stored.map((item) => item.id)).toEqual(["c1", "legacy-c1", "f4"]);
    const rows = nonDay(displayLines(chatLines(transcript), stored, undefined, {
      items: transcript, conversation, settled: true, hasMore: false, branchRewind: context,
    }));
    expect(feedRows(rows)).toEqual(expect.arrayContaining(["feed-c1", "feed-legacy-c1", "feed-f4"]));
    expect(feedRows(rows)).not.toContain("feed-stale-anchor-5");
    expect(feedRows(rows)).not.toContain("feed-stale-turn-5");
    expect(feedRows(rows)).not.toContain("feed-tail-7");
  });

  it("defers a divergent-coordinate older card that arrives before its anchor and promotes it when u1 loads", async () => {
    const conversation = "u7-rewind-earlier-feed-first";
    const cards = windowCards(conversation);
    const older = olderCards(conversation);
    const transcript = transcriptItems();
    await setupTail(conversation, [cards.f4, cards.f5], {
      "older-1": { items: [older.c1, older.legacyC1, older.staleAnchor5, older.staleTurn5, older.tail7], older_cursor: "" },
    }, "older-1");
    applyFeedBranchRewind(conversation, windowRewind());
    await loadEarlierFeed(conversation, Date.parse(cards.f4.at));
    // Unknown anchors (including the low-feed-counter tail card) are deferred, never exposed in the active feed.
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);
    const before = nonDay(displayLines(chatLines(transcript), [
      cards.f4, older.c1, older.legacyC1, older.staleAnchor5, older.staleTurn5, older.tail7,
    ], undefined, {
      items: transcript, conversation, settled: true, hasMore: false, branchRewind: windowRewind(),
    }));
    expect(feedRows(before)).not.toContain("feed-c1");
    expect(feedRows(before)).not.toContain("feed-legacy-c1");
    expect(feedRows(before)).not.toContain("feed-tail-7");
    const extended = extendFeedBranchRewindTranscript(conversation, transcript, false);
    expect(extended).toBeDefined();
    const context = extended ?? windowRewind();
    const stored = getFeedState().feeds[conversation] ?? [];
    expect(stored.map((item) => item.id)).toEqual(["c1", "legacy-c1", "f4"]);
    const rows = nonDay(displayLines(chatLines(transcript), stored, undefined, {
      items: transcript, conversation, settled: true, hasMore: false, branchRewind: context,
    }));
    expect(feedRows(rows)).toEqual(expect.arrayContaining(["feed-c1", "feed-legacy-c1", "feed-f4"]));
    expect(feedRows(rows)).not.toContain("feed-tail-7");
    expect(feedRows(rows)).not.toContain("feed-stale-anchor-5");
    expect(feedRows(rows)).not.toContain("feed-stale-turn-5");
  });

  it("promotes deferred cards across multiple scroll-up pages without stalling the feed cursor", async () => {
    const conversation = "u7-rewind-earlier-multipage";
    const cards = windowCards(conversation);
    const older = olderCards(conversation);
    const c2 = noticeItem("c2", conversation, "2026-12-20T10:00:02.100Z", "Older causal card two", {
      after_item_id: "u2", turn_id: "turn-2", causal_seq: 22, causal_epoch: 1,
    });
    const c3 = noticeItem("c3", conversation, "2026-12-20T10:00:03.100Z", "Older causal card three", {
      after_item_id: "u3", turn_id: "turn-3", causal_seq: 33, causal_epoch: 1,
    });
    const transcript = transcriptItems();
    const { queries } = await setupTail(conversation, [cards.f4, cards.f5], {
      "older-1": { items: [c3, older.c1], older_cursor: "older-2" },
      "older-2": { items: [c2], older_cursor: "" },
    }, "older-1");
    applyFeedBranchRewind(conversation, windowRewind());
    await loadEarlierFeed(conversation, Date.parse(cards.f4.at));
    expect(queries.some((query) => query.includes("older_cursor=older-1"))).toBe(true);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);

    extendFeedBranchRewindTranscript(conversation, [transcript[2]!, transcript[3]!], true);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c3", "f4"]);
    await loadEarlierFeed(conversation, Date.parse(transcript[2]!.ts!));
    expect(queries.some((query) => query.includes("older_cursor=older-2"))).toBe(true);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c3", "f4"]);

    const extended = extendFeedBranchRewindTranscript(conversation, transcript, false);
    expect(extended).toBeDefined();
    const stored = getFeedState().feeds[conversation] ?? [];
    expect(stored.map((item) => item.id)).toEqual(["c1", "c2", "c3", "f4"]);
    const rows = nonDay(displayLines(chatLines(transcript), stored, undefined, {
      items: transcript, conversation, settled: true, hasMore: false, branchRewind: extended ?? windowRewind(),
    }));
    expect(feedRows(rows)).toEqual(expect.arrayContaining(["feed-c1", "feed-c2", "feed-c3", "feed-f4"]));
  });

  it("defers a pre-existing older-anchored card on rewind and promotes it when its anchor loads", async () => {
    const conversation = "u7-rewind-earlier-already-stored";
    const cards = windowCards(conversation);
    const older = olderCards(conversation);
    await setupTail(conversation, [older.c1, older.legacyC1, cards.f4, cards.f5]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c1", "legacy-c1", "f4", "f5"]);
    const context = applyFeedBranchRewind(conversation, windowRewind());
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);
    expect(context.retiredCardIds?.has("c1")).toBeFalsy();
    expect(context.retiredCardIds?.has("legacy-c1")).toBeFalsy();
    const neverMaterialized = noticeItem("f-never", conversation, "2026-12-20T10:00:01.400Z", "Never materialized", {
      after_item_id: "u-missing", causal_seq: 3, causal_epoch: 1,
    });
    receiveFeedItems([neverMaterialized]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);
    const transcript = transcriptItems();
    const extended = extendFeedBranchRewindTranscript(conversation, transcript, false);
    expect(extended).toBeDefined();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c1", "legacy-c1", "f4"]);
    const rows = nonDay(displayLines(chatLines(transcript), getFeedState().feeds[conversation] ?? [], undefined, {
      items: transcript, conversation, settled: true, hasMore: false, branchRewind: extended ?? windowRewind(),
    }));
    expect(feedRows(rows)).toEqual(expect.arrayContaining(["feed-c1", "feed-legacy-c1", "feed-f4"]));
    expect(feedRows(rows)).not.toContain("feed-f-never");
  });

  it("keeps a forward-anchor card deferred across history exhaustion until its transcript item arrives", async () => {
    const conversation = "u7-rewind-forward-race";
    const cards = windowCards(conversation);
    await setupTail(conversation, [cards.f4, cards.f5]);
    applyFeedBranchRewind(conversation, windowRewind(false));
    const forward = noticeItem("f6", conversation, "2026-12-20T10:06:00.100Z", "Forward anchored card", {
      after_item_id: "u6", causal_seq: 66, causal_epoch: 1,
    });
    const vanished = noticeItem("f-gone", conversation, "2026-12-20T10:06:01Z", "Vanished forward card", {
      after_item_id: "u-gone", causal_seq: 67, causal_epoch: 1,
    });
    const newerEpoch = noticeItem("f-new-epoch", conversation, "2026-12-20T10:06:02Z", "Newer epoch forward card", {
      after_item_id: "u9", causal_seq: 1, causal_epoch: 2,
    });
    receiveFeedItems([forward, vanished, newerEpoch]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4", "f-new-epoch"]);
    const u4 = causalItem({ id: "u4", seq: 4, text: "Window question four", ts: "2026-12-20T10:00:04Z", causal_seq: 4 });
    const u6 = causalItem({ id: "u6", seq: 6, text: "Forward question six", ts: "2026-12-20T10:06:00Z", causal_seq: 6 });
    const extended = extendFeedBranchRewindTranscript(conversation, [u4, u6], false);
    expect(extended).toBeDefined();
    const stored = getFeedState().feeds[conversation] ?? [];
    expect(stored.map((item) => item.id)).toEqual(["f4", "f6", "f-new-epoch"]);
    const rows = nonDay(displayLines(chatLines([u4, u6]), stored, undefined, {
      items: [u4, u6], conversation, settled: true, hasMore: false, branchRewind: extended ?? windowRewind(false),
    }));
    expect(feedRows(rows)).toContain("feed-f6");
    expect(feedRows(rows)).not.toContain("feed-f-gone");
  });

  it("reclassifies deferred cards across chained rewinds and preserves visibleTranscriptMinSeq", async () => {
    const conversation = "u7-rewind-chained-deferred";
    const cards = windowCards(conversation);
    await setupTail(conversation, [cards.f4, cards.f5]);
    applyFeedBranchRewind(conversation, windowRewind());
    const fU1 = noticeItem("f-u1", conversation, "2026-12-20T10:00:01.100Z", "Deferred anchor one", {
      after_item_id: "u1", causal_seq: 44, causal_epoch: 1,
    });
    const fU3 = noticeItem("f-u3", conversation, "2026-12-20T10:00:03.100Z", "Deferred anchor three", {
      after_item_id: "u3", causal_seq: 33, causal_epoch: 1,
    });
    receiveFeedItems([fU1, fU3]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f4"]);
    const u3 = causalItem({ id: "u3", seq: 3, text: "Older question three", ts: "2026-12-20T10:00:03Z", causal_seq: 3 });
    const u4 = causalItem({ id: "u4", seq: 4, text: "Window question four", ts: "2026-12-20T10:00:04Z", causal_seq: 4 });
    const context1Extended = extendFeedBranchRewindTranscript(conversation, [u3, u4], true);
    expect(context1Extended?.visibleTranscriptMinSeq).toBe(3);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-u3", "f4"]);
    const context2 = applyFeedBranchRewind(conversation, {
      toTurn: 0,
      anchorCausalSeqs: new Map([["u3", 3], ["u4", 4]]),
      removedItemIds: new Set(["u3", "u4"]),
      removedTurnIds: new Set(["u3", "u4"]),
      visibleItemIds: new Set(),
      earlierHistoryPending: true,
    });
    expect(context2.visibleTranscriptMinSeq).toBe(3);
    expect(context2.retiredCardIds?.has("f-u3")).toBe(true);
    expect(context2.retiredCardIds?.has("f4")).toBe(true);
    expect(context2.retiredCardIds?.has("f-u1")).toBeFalsy();
    expect(getFeedState().feeds[conversation]?.map((item) => item.id) ?? []).toEqual([]);
    const u1 = causalItem({ id: "u1", seq: 1, text: "Older question one", ts: "2026-12-20T10:00:01Z", causal_seq: 1 });
    const u2 = causalItem({ id: "u2", seq: 2, text: "Older question two", ts: "2026-12-20T10:00:02Z", causal_seq: 2 });
    const extended = extendFeedBranchRewindTranscript(conversation, [u1, u2], false);
    expect(extended).toBeDefined();
    const stored = getFeedState().feeds[conversation] ?? [];
    expect(stored.map((item) => item.id)).toEqual(["f-u1"]);
    const rows = nonDay(displayLines(chatLines([u1, u2]), stored, undefined, {
      items: [u1, u2], conversation, settled: true, hasMore: false, branchRewind: extended ?? context2,
    }));
    expect(feedRows(rows)).toContain("feed-f-u1");
  });

  it("clears deferred cards on clear boundaries and explicit rewind resets", async () => {
    const resetConversation = "u7-rewind-clear-deferred-reset";
    const resetCards = windowCards(resetConversation);
    await setupTail(resetConversation, [resetCards.f4, resetCards.f5]);
    applyFeedBranchRewind(resetConversation, windowRewind());
    const resetDeferred = noticeItem("f-reset-deferred", resetConversation, "2026-12-20T10:00:01.500Z", "Reset deferred card", {
      after_item_id: "u-reset", causal_seq: 5, causal_epoch: 1,
    });
    receiveFeedItems([resetDeferred]);
    expect(getFeedState().feeds[resetConversation]?.some((item) => item.id === "f-reset-deferred")).toBe(false);
    clearFeedBranchRewind(resetConversation);
    applyFeedBranchRewind(resetConversation, {
      toTurn: 10, anchorCausalSeqs: new Map(), removedItemIds: new Set(), removedTurnIds: new Set(),
      visibleItemIds: new Set(["u-reset"]), earlierHistoryPending: false, rewriteEpoch: 2,
    });
    expect(getFeedState().feeds[resetConversation]?.some((item) => item.id === "f-reset-deferred")).toBe(false);

    const clearConversation = "u7-rewind-clear-deferred-boundary";
    const clearCards = windowCards(clearConversation);
    await setupTail(clearConversation, [clearCards.f4, clearCards.f5]);
    applyFeedBranchRewind(clearConversation, windowRewind());
    const clearDeferred = noticeItem("f-clear-deferred", clearConversation, "2026-12-20T10:00:01.500Z", "Clear deferred card", {
      after_item_id: "u-clear", causal_seq: 5, causal_epoch: 1,
    });
    receiveFeedItems([clearDeferred]);
    expect(getFeedState().feeds[clearConversation]?.some((item) => item.id === "f-clear-deferred")).toBe(false);
    setFeedClearBoundary(clearConversation, { at: "2026-12-20T10:05:00Z", seq: 202 });
    applyFeedBranchRewind(clearConversation, {
      toTurn: 10, anchorCausalSeqs: new Map(), removedItemIds: new Set(), removedTurnIds: new Set(),
      visibleItemIds: new Set(["u-clear"]), earlierHistoryPending: false, rewriteEpoch: 3,
    });
    expect(getFeedState().feeds[clearConversation]?.some((item) => item.id === "f-clear-deferred")).toBe(false);
  });
});

describe("U7 branch rewind bounded anchors and zero-copy reconciliation", () => {
  const noticeItem = (
    id: string,
    conversation: string,
    at: string,
    text: string,
    causal: Partial<Pick<FeedItem, "after_item_id" | "turn_id" | "causal_seq" | "causal_epoch">> = {},
  ): FeedItem => ({
    id,
    conversation,
    at,
    kind: "notice",
    body: { text },
    ...causal,
  });
  const ts = (seq: number) => new Date(Date.UTC(2026, 11, 20, 10, 0, 0) + seq * 1000).toISOString();

  it("returns the exact stored rewind record and anchor collections when nothing changes", () => {
    const conversation = "u7-rewind-zero-copy";
    const u4 = causalItem({ id: "u4", seq: 4, text: "Kept u4", ts: ts(4), causal_seq: 4 });
    const f4 = noticeItem("f4", conversation, ts(4.5), "Kept card", { after_item_id: "u4", causal_seq: 71, causal_epoch: 1 });
    receiveFeedItems([f4]);
    const initial = applyFeedBranchRewind(conversation, {
      toTurn: 4,
      anchorCausalSeqs: new Map([["u4", 4]]),
      removedItemIds: new Set(["u5"]),
      removedTurnIds: new Set(["u5"]),
      visibleItemIds: new Set(["u4"]),
      earlierHistoryPending: true,
      rewriteEpoch: 1,
    });
    const snapshot = [u4];
    const first = extendFeedBranchRewindTranscript(conversation, snapshot, false);
    expect(first).toBeDefined();
    expect(first).not.toBe(initial);
    const second = extendFeedBranchRewindTranscript(conversation, snapshot, false);
    expect(second).toBe(first);
    expect(second!.visibleItemIds).toBe(first!.visibleItemIds);
    expect(second!.anchorCausalSeqs).toBe(first!.anchorCausalSeqs);
    const third = extendFeedBranchRewindTranscript(conversation, [u4], false);
    expect(third).toBe(second);

    const u6 = causalItem({ id: "u6", seq: 6, text: "New tail", ts: ts(6), causal_seq: 6 });
    const grown = extendFeedBranchRewindTranscript(conversation, [u4, u6], false);
    expect(grown).not.toBe(second);
    expect(grown!.visibleItemIds).not.toBe(second!.visibleItemIds);
    expect([...(grown!.visibleItemIds ?? new Set<string>())]).toEqual(["u4", "u6"]);

    const revised = causalItem({ id: "u4", seq: 9, text: "Kept u4", ts: ts(4), causal_seq: 9 });
    const anchorUpdated = extendFeedBranchRewindTranscript(conversation, [revised, u6], false);
    expect(anchorUpdated).not.toBe(grown);
    expect(anchorUpdated!.visibleItemIds).toBe(grown!.visibleItemIds);
    expect(anchorUpdated!.anchorCausalSeqs?.get("u4")).toBe(9);
    const stableAgain = extendFeedBranchRewindTranscript(conversation, [revised, u6], false);
    expect(stableAgain).toBe(anchorUpdated);
  });

  it("bounds every rewind anchor collection by the explicit constant", () => {
    const conversation = "u7-rewind-bound-companion";
    const ids = Array.from({ length: FEED_BRANCH_REWIND_ANCHOR_LIMIT + 50 }, (_, index) => `anchor-${index}`);
    const context = applyFeedBranchRewind(conversation, {
      toTurn: 10,
      anchorCausalSeqs: new Map(ids.map((id, index) => [id, index + 1])),
      visibleItemIds: new Set(ids),
      removedItemIds: new Set(ids),
      removedTurnIds: new Set(ids),
      retiredCardIds: new Set(ids),
      earlierHistoryPending: false,
    });
    expect(context.visibleItemIds?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    expect(context.anchorCausalSeqs?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    expect(context.removedItemIds?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    expect(context.removedTurnIds?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    expect(context.retiredCardIds?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
  });

  it("keeps the anchor window bounded across 5,000+ historical items and promotes protected deferred anchors", () => {
    const conversation = "u7-rewind-bounded-history";
    const kept = causalItem({ id: "h6000", seq: 6000, text: "Kept window item", ts: ts(6000), causal_seq: 6000 });
    const keptCard = noticeItem("f-kept", conversation, ts(6000.5), "Kept window card", {
      after_item_id: "h6000", causal_seq: 9000, causal_epoch: 1,
    });
    receiveFeedItems([keptCard]);
    const initial = applyFeedBranchRewind(conversation, {
      toTurn: 6000,
      anchorCausalSeqs: new Map([["h6000", 6000]]),
      removedItemIds: new Set(["h7000"]),
      removedTurnIds: new Set(["h7000"]),
      visibleItemIds: new Set(["h6000"]),
      earlierHistoryPending: true,
      rewriteEpoch: 1,
    });
    expect(initial.visibleItemIds?.size).toBeLessThanOrEqual(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    const olderCard = noticeItem("c-old", conversation, ts(1.5), "Older history card", {
      after_item_id: "h1", causal_seq: 4400, causal_epoch: 1,
    });
    receiveFeedItems([olderCard]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["f-kept"]);

    const olderItems: Item[] = [];
    for (let seq = 1; seq <= 5999; seq++) {
      olderItems.push(causalItem({ id: `h${seq}`, seq, text: `History ${seq}`, ts: ts(seq), causal_seq: seq }));
    }
    let snapshot: Item[] = [kept];
    let context: FeedBranchRewind | undefined = initial;
    for (let end = 5999; end >= 1; end -= 200) {
      const start = Math.max(1, end - 199);
      const chunk = olderItems.slice(start - 1, end);
      snapshot = [...chunk, ...snapshot];
      context = extendFeedBranchRewindTranscript(conversation, snapshot, start > 1);
      expect(context).toBeDefined();
      expect(context!.visibleItemIds?.size ?? 0).toBeLessThanOrEqual(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
      expect(context!.anchorCausalSeqs?.size ?? 0).toBeLessThanOrEqual(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
      if (end > 200) expect(getFeedState().feeds[conversation]?.some((item) => item.id === "c-old")).toBe(false);
    }
    expect(context!.visibleItemIds?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    expect(context!.visibleItemIds?.has("h1")).toBe(true);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c-old", "f-kept"]);

    // After h1 promoted, the next reconciliation drops the no-longer-protected historical anchor and returns to the
    // newest bounded live window; repeating it then reuses the exact stored record.
    const settled = extendFeedBranchRewindTranscript(conversation, snapshot, false);
    expect(settled).not.toBe(context);
    expect(settled!.visibleItemIds?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    expect(settled!.visibleItemIds?.has("h1")).toBe(false);
    const stable = extendFeedBranchRewindTranscript(conversation, snapshot, false);
    expect(stable).toBe(settled);
    expect(stable!.visibleItemIds).toBe(settled!.visibleItemIds);
    const trimmed = snapshot.slice(-5);
    const afterTrim = extendFeedBranchRewindTranscript(conversation, trimmed, false);
    expect(afterTrim).toBe(settled);
    expect(afterTrim!.visibleItemIds?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    expect(getFeedState().feeds[conversation]?.some((item) => item.id === "c-old")).toBe(true);
  });
});

describe("U7 bounded deterministic seeded rewind exploration", () => {
  const mulberry32 = (seed: number) => {
    let value = seed >>> 0;
    return () => {
      value = (value + 0x6D2B79F5) >>> 0;
      let next = value;
      next = Math.imul(next ^ (next >>> 15), next | 1);
      next ^= next + Math.imul(next ^ (next >>> 7), next | 61);
      return ((next ^ (next >>> 14)) >>> 0) / 4294967296;
    };
  };
  const ts = (seq: number) => new Date(Date.UTC(2026, 11, 20, 10, 0, 0) + seq * 1000).toISOString();
  const makeItem = (id: string, seq: number): Item => ({
    id,
    seq,
    role: "user",
    kind: "text",
    text: `Item ${id}`,
    ts: ts(seq),
    causal_seq: seq,
  });
  const makeCard = (id: string, conversation: string, after: string | null, causalSeq: number): FeedItem => ({
    id,
    conversation,
    at: ts(causalSeq),
    kind: "notice",
    body: { text: `Card ${id}` },
    ...(after !== null ? { after_item_id: after } : {}),
    causal_seq: causalSeq,
    causal_epoch: 1,
  });

  it("interleaves rewinds, pagination, trims, remounts, before-clear transitions, streaming ticks and stale pages", () => {
    const seeds = [0x4275, 0x40625, 0x5eed, 0x0ff1ce];
    for (const [seedIndex, seed] of seeds.entries()) {
      const random = mulberry32(seed);
      const conversation = `u7-rewind-seed-${seedIndex}`;
      const initialTail = makeItem("t-keep", 9000);
      let snapshot: Item[] = [initialTail];
      let generation = 1;
      let historyPending = true;
      let beforeClear = false;
      const deliveredCards = new Map<string, FeedItem>();
      const staleCard = makeCard("c-stale-tail", conversation, "t-remove", 1);
      const keptCard = makeCard("c-kept", conversation, "t-keep", 9000);
      receiveFeedItems([keptCard]);
      deliveredCards.set(keptCard.id, keptCard);
      let retiredIds = new Set<string>(["c-stale-tail"]);
      let context: FeedBranchRewind | undefined = applyFeedBranchRewind(conversation, {
        toTurn: 9000,
        anchorCausalSeqs: new Map([["t-keep", 9000], ["t-remove", 10000]]),
        removedItemIds: new Set(["t-remove"]),
        removedTurnIds: new Set(["t-remove"]),
        visibleItemIds: new Set(["t-keep"]),
        earlierHistoryPending: historyPending,
        rewriteEpoch: generation,
      });
      for (const id of context.retiredCardIds ?? []) retiredIds.add(id);
      let oldestSeq = 8999;
      let newestSeq = 10001;
      let cardCounter = 0;
      const assertConverged = () => {
        if (context) {
          expect(context.visibleItemIds?.size ?? 0).toBeLessThanOrEqual(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
          expect(context.anchorCausalSeqs?.size ?? 0).toBeLessThanOrEqual(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
          expect(context.removedItemIds?.size ?? 0).toBeLessThanOrEqual(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
          expect(context.retiredCardIds?.size ?? 0).toBeLessThanOrEqual(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
        }
        const active = getFeedState().feeds[conversation] ?? [];
        const activeIds = active.map((card) => card.id);
        expect(new Set(activeIds).size).toBe(activeIds.length);
        for (const id of retiredIds) expect(activeIds).not.toContain(id);
        if (context && !beforeClear) {
          const liveIds = new Set(snapshot.map((item) => item.id));
          for (const card of deliveredCards.values()) {
            if (retiredIds.has(card.id)) continue;
            const anchor = card.after_item_id ?? null;
            if (anchor === null || liveIds.has(anchor)) {
              expect(activeIds, `seed ${seedIndex} card ${card.id} should have converged`).toContain(card.id);
            }
          }
        }
      };

      for (let step = 0; step < 48; step++) {
        const roll = random();
        if (roll < 0.2) {
          const count = 1 + Math.floor(random() * 6);
          const chunk: Item[] = [];
          for (let index = 0; index < count; index++) {
            chunk.unshift(makeItem(`h${oldestSeq}`, oldestSeq));
            oldestSeq--;
          }
          snapshot = [...chunk, ...snapshot];
          historyPending = random() < 0.5;
          context = extendFeedBranchRewindTranscript(conversation, snapshot, historyPending);
          expect(context).toBeDefined();
        } else if (roll < 0.34) {
          const seq = newestSeq++;
          const item = makeItem(`f${seq}`, seq);
          const lateCard = makeCard(`c-late-${cardCounter++}`, conversation, item.id, seq + 1000);
          receiveFeedItems([lateCard]);
          deliveredCards.set(lateCard.id, lateCard);
          snapshot = [...snapshot, item];
          expect(getFeedState().feeds[conversation]?.some((card) => card.id === lateCard.id)).toBe(false);
          historyPending = false;
          context = extendFeedBranchRewindTranscript(conversation, snapshot, historyPending);
          expect(context).toBeDefined();
          expect(getFeedState().feeds[conversation]?.some((card) => card.id === lateCard.id)).toBe(true);
        } else if (roll < 0.46) {
          if (snapshot.length > 8) {
            const removeCount = 1 + Math.floor(random() * 3);
            snapshot = snapshot.slice(removeCount);
          }
          if (random() < 0.5) snapshot = [...snapshot, makeItem(`f${newestSeq}`, newestSeq++)];
          historyPending = random() < 0.5;
          context = extendFeedBranchRewindTranscript(conversation, snapshot, historyPending);
          expect(context).toBeDefined();
        } else if (roll < 0.58) {
          // Remount with the already-loaded snapshot reconciles deferred cards and reuses the unchanged record.
          context = extendFeedBranchRewindTranscript(conversation, snapshot, historyPending);
          expect(context).toBeDefined();
          const repeat = extendFeedBranchRewindTranscript(conversation, snapshot, historyPending);
          if (context && repeat && !beforeClear) expect(repeat).toBe(context as FeedBranchRewind);
        } else if (roll < 0.7) {
          // Before-clear view loads a snapshot without promoting, then leaving reconciles against it.
          const seq = newestSeq++;
          const item = makeItem(`b${seq}`, seq);
          const deferred = makeCard(`c-before-${cardCounter++}`, conversation, item.id, seq + 1500);
          receiveFeedItems([deferred]);
          deliveredCards.set(deferred.id, deferred);
          beforeClear = true;
          snapshot = [...snapshot, item];
          expect(getFeedState().feeds[conversation]?.some((card) => card.id === deferred.id)).toBe(false);
          assertConverged();
          beforeClear = false;
          historyPending = false;
          context = extendFeedBranchRewindTranscript(conversation, snapshot, historyPending);
          expect(context).toBeDefined();
          expect(getFeedState().feeds[conversation]?.some((card) => card.id === deferred.id)).toBe(true);
        } else if (roll < 0.82) {
          // Stale feed page delivery cannot resurrect a retracted tail card or duplicate an active id.
          receiveFeedItems([staleCard]);
          expect(getFeedState().feeds[conversation]?.some((card) => card.id === staleCard.id)).toBe(false);
          const staleReplay = makeCard("c-stale-anchor", conversation, "t-remove", 5);
          receiveFeedItems([staleReplay]);
          expect(getFeedState().feeds[conversation]?.some((card) => card.id === staleReplay.id)).toBe(false);
          retiredIds.add("c-stale-anchor");
        } else if (roll < 0.92) {
          // Interleaved branch rewind trims the tail and keeps earlier deferred cards deferrable.
          if (snapshot.length > 4) {
            const cutIndex = snapshot.length - (1 + Math.floor(random() * 2));
            const cutItem = snapshot[cutIndex]!;
            const post = snapshot.slice(0, cutIndex);
            const toTurn = post.length ? (post.at(-1)!.causal_seq ?? post.at(-1)!.seq ?? 0) : 0;
            const removed = snapshot.slice(cutIndex).map((item) => item.id);
            const anchorSeqs = new Map(snapshot.map((item) => [item.id, item.causal_seq ?? item.seq ?? 0]));
            generation++;
            const next = applyFeedBranchRewind(conversation, {
              toTurn,
              anchorCausalSeqs: anchorSeqs,
              removedItemIds: new Set(removed),
              removedTurnIds: new Set([...removed, cutItem.id]),
              visibleItemIds: new Set(post.map((item) => item.id)),
              earlierHistoryPending: true,
              rewriteEpoch: generation,
            });
            snapshot = post;
            historyPending = true;
            retiredIds = new Set(next.retiredCardIds ?? []);
            for (const id of removed) retiredIds.add(id);
            context = extendFeedBranchRewindTranscript(conversation, snapshot, historyPending);
            expect(context).toBeDefined();
          }
        } else {
          // Unchanged streaming tick preserves reference identity and bounded collections.
          const stable = extendFeedBranchRewindTranscript(conversation, snapshot, historyPending);
          if (context && stable) expect(stable).toBe(context);
          context = stable;
          const repeated = extendFeedBranchRewindTranscript(conversation, snapshot, historyPending);
          if (context && repeated) expect(repeated).toBe(context);
        }
        assertConverged();
      }
      // Final convergence and zero-copy pass over the final live snapshot.
      context = extendFeedBranchRewindTranscript(conversation, snapshot, historyPending);
      expect(context).toBeDefined();
      const finalRepeat = extendFeedBranchRewindTranscript(conversation, snapshot, historyPending);
      expect(finalRepeat).toBe(context);
      assertConverged();
      // Unique active ids, none from retired sets, and bounded records remain stable after repeated reconciliation.
      clearFeedBranchRewind(conversation);
      expect(getFeedState().feeds[conversation]?.some((card) => card.id === staleCard.id)).toBe(false);
    }
  });
});

describe("U7 branch rewind retraction overflow and incremental fast path", () => {
  const ts = (ms: number) => new Date(Date.UTC(2026, 11, 20, 10, 0, 0) + ms * 1000).toISOString();
  const noticeItem = (
    id: string,
    conversation: string,
    at: string,
    text: string,
    causal: Partial<Pick<FeedItem, "after_item_id" | "turn_id" | "causal_seq" | "causal_epoch">> = {},
  ): FeedItem => ({
    id,
    conversation,
    at,
    kind: "notice",
    body: { text },
    ...causal,
  });

  it("retires >512 turn-only cards immediately and never resurrects evicted turns on stale replay", () => {
    const conversation = "u7-rewind-overflow-turns";
    const removedTurnIds = new Set<string>();
    const cards: FeedItem[] = [];
    for (let index = 0; index < 600; index++) {
      const turnId = `audit-turn-${index}`;
      removedTurnIds.add(turnId);
      cards.push(noticeItem(`audit-c-${index}`, conversation, ts(index), `Turn card ${index}`, {
        turn_id: turnId, causal_seq: index + 1, causal_epoch: 1,
      }));
    }
    const unknownCard = noticeItem("audit-unknown", conversation, ts(699), "Unproven turn card", {
      turn_id: "audit-unknown", causal_seq: 700, causal_epoch: 1,
    });
    const keptAnchored = noticeItem("keep-anchor", conversation, ts(700), "Kept anchored", {
      after_item_id: "u-keep", turn_id: "turn-keep", causal_seq: 701, causal_epoch: 1,
    });
    const retiredAnchored = noticeItem("retire-anchor", conversation, ts(701), "Retired anchored", {
      after_item_id: "u-removed", turn_id: "turn-removed", causal_seq: 702, causal_epoch: 1,
    });
    receiveFeedItems([...cards, unknownCard, keptAnchored, retiredAnchored]);
    const context = applyFeedBranchRewind(conversation, {
      toTurn: 100,
      anchorCausalSeqs: new Map([["u-keep", 1]]),
      visibleItemIds: new Set(["u-keep"]),
      removedItemIds: new Set(["u-removed"]),
      removedTurnIds,
      earlierHistoryPending: false,
      rewriteEpoch: 1,
    });
    expect(context.removedTurnIds?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    expect(context.retiredCardIds?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    expect(context.removedTurnIdsTruncated).toBe(true);
    expect(context.retiredCardIdsTruncated).toBe(true);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["keep-anchor"]);

    receiveFeedItems([...cards, unknownCard, retiredAnchored]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["keep-anchor"]);
  });

  it("fails closed to defer for truncated removed turns while history is pending and converges on surviving pages", () => {
    const conversation = "u7-rewind-overflow-pending";
    const removedTurnIds = new Set<string>();
    for (let index = 0; index < 600; index++) removedTurnIds.add(`turn-rm-${index}`);
    const removedCard = noticeItem("c-removed", conversation, ts(1), "Removed turn card", {
      turn_id: "turn-rm-0", causal_seq: 1, causal_epoch: 1,
    });
    const unknownCard = noticeItem("c-unknown", conversation, ts(2), "Unknown turn card", {
      turn_id: "turn-unknown", causal_seq: 2, causal_epoch: 1,
    });
    const aliveCard = noticeItem("c-alive", conversation, ts(3), "Alive turn card", {
      turn_id: "turn-alive", causal_seq: 3, causal_epoch: 1,
    });
    receiveFeedItems([removedCard, unknownCard, aliveCard]);
    const context = applyFeedBranchRewind(conversation, {
      toTurn: 50,
      visibleItemIds: new Set(["u-new"]),
      survivingTurnIds: new Set(["u-new"]),
      removedTurnIds,
      earlierHistoryPending: true,
      rewriteEpoch: 1,
    });
    expect(context.removedTurnIds?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    expect(context.removedTurnIdsTruncated).toBe(true);
    expect(context.retiredCardIds?.has("c-removed")).toBe(true);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id) ?? []).toEqual([]);
    receiveFeedItems([unknownCard]);
    expect(getFeedState().feeds[conversation]?.some((item) => item.id === "c-unknown")).toBe(false);

    const aliveItem = causalItem({
      id: "turn-alive", seq: 10, text: "Alive older page", ts: ts(10), causal_seq: 10, turn_id: "turn-alive",
    });
    const extended = extendFeedBranchRewindTranscript(conversation, [aliveItem], false);
    expect(extended).toBeDefined();
    expect(extended?.earlierHistoryPending).toBe(false);
    expect(extended?.removedTurnIdsTruncated).toBe(true);
    expect(extended?.removedTurnIds?.size ?? 0).toBeLessThanOrEqual(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    const active = getFeedState().feeds[conversation]?.map((item) => item.id) ?? [];
    expect(active).toContain("c-alive");
    expect(active).not.toContain("c-unknown");
    expect(active).not.toContain("c-removed");
    receiveFeedItems([removedCard, unknownCard, aliveCard]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c-alive"]);

    const chained = applyFeedBranchRewind(conversation, {
      toTurn: 60,
      visibleItemIds: new Set(["turn-alive"]),
      survivingTurnIds: new Set(["turn-alive"]),
      earlierHistoryPending: false,
      rewriteEpoch: 2,
    });
    expect(chained.removedTurnIdsTruncated).toBe(true);
    expect(chained.removedTurnIds?.size ?? 0).toBeLessThanOrEqual(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c-alive"]);
    receiveFeedItems([removedCard, unknownCard]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c-alive"]);
  });

  it("keeps unchanged and streaming tail snapshots O(delta) over 5,000+ loaded items", () => {
    const conversation = "u7-rewind-incremental-window";
    const reads = { count: 0 };
    const snapshot: Item[] = [];
    for (let index = 0; index < 5000; index++) {
      const seq = index + 1;
      const item = causalItem({ id: `h${seq}`, seq, text: `History ${seq}`, ts: ts(seq), causal_seq: seq });
      Object.defineProperty(item, "id", { configurable: true, enumerable: true, get() { reads.count++; return `h${seq}`; } });
      Object.defineProperty(item, "seq", { configurable: true, enumerable: true, get() { reads.count++; return seq; } });
      Object.defineProperty(item, "causal_seq", { configurable: true, enumerable: true, get() { reads.count++; return seq; } });
      snapshot.push(item);
    }
    applyFeedBranchRewind(conversation, {
      toTurn: 5000,
      anchorCausalSeqs: new Map([["h5000", 5000]]),
      visibleItemIds: new Set(["h5000"]),
      earlierHistoryPending: false,
      rewriteEpoch: 1,
    });
    const first = extendFeedBranchRewindTranscript(conversation, snapshot, false);
    expect(first).toBeDefined();
    expect(first!.visibleItemIds?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    reads.count = 0;
    const unchanged = extendFeedBranchRewindTranscript(conversation, snapshot, false);
    expect(unchanged).toBe(first);
    expect(unchanged!.visibleItemIds).toBe(first!.visibleItemIds);
    expect(reads.count).toBe(0);

    const appended = [...snapshot, causalItem({ id: "h5001", seq: 5001, text: "Streaming tail", ts: ts(5001), causal_seq: 5001 })];
    reads.count = 0;
    const streamed = extendFeedBranchRewindTranscript(conversation, appended, false);
    expect(streamed).not.toBe(first);
    expect(streamed!.visibleItemIds?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    expect(streamed!.visibleItemIds?.has("h5001")).toBe(true);
    expect(reads.count).toBe(0);
    reads.count = 0;
    expect(extendFeedBranchRewindTranscript(conversation, appended, false)).toBe(streamed);
    expect(reads.count).toBe(0);

    // The incremental tail and prefix-prepend paths match a fresh full-scan replay of the same snapshots.
    const reference = "u7-rewind-incremental-reference";
    applyFeedBranchRewind(reference, {
      toTurn: 5000,
      anchorCausalSeqs: new Map([["h5000", 5000]]),
      visibleItemIds: new Set(["h5000"]),
      earlierHistoryPending: false,
      rewriteEpoch: 1,
    });
    const windowView = (context: FeedBranchRewind | undefined) => ({
      visible: [...(context?.visibleItemIds ?? [])].sort(),
      anchors: [...(context?.anchorCausalSeqs?.entries() ?? [])].sort(([a], [b]) => a.localeCompare(b)),
      pending: context?.earlierHistoryPending,
      remaining: context?.removedTurnIds?.size,
    });
    expect(windowView(streamed)).toEqual(windowView(extendFeedBranchRewindTranscript(reference, appended, false)));
    const prepended = [causalItem({ id: "h0", seq: 0, text: "Older page", ts: ts(0), causal_seq: 0 }), ...appended];
    const incrementalPrefix = extendFeedBranchRewindTranscript(conversation, prepended, true);
    const fullPrefix = extendFeedBranchRewindTranscript(reference, prepended, true);
    expect(windowView(incrementalPrefix)).toEqual(windowView(fullPrefix));
    expect(incrementalPrefix?.visibleItemIds?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
  });
});

describe("U7 chained rewind invalidates stale surviving-turn proof", () => {
  const ts = (ms: number) => new Date(Date.UTC(2026, 11, 20, 10, 0, 0) + ms * 1000).toISOString();
  const noticeItem = (
    id: string,
    conversation: string,
    at: string,
    text: string,
    causal: Partial<Pick<FeedItem, "after_item_id" | "turn_id" | "causal_seq" | "causal_epoch">> = {},
  ): FeedItem => ({
    id,
    conversation,
    at,
    kind: "notice",
    body: { text },
    ...causal,
  });

  afterEach(() => {
    disconnect();
    reset();
  });

  it("rebuilds surviving proof across a chained rewrite and re-proves older surviving turns through reconciliation", () => {
    const conversation = "u7-rewind-chained-stale-proof";
    const staleTurn = "turn-t";
    const staleItem = "u-t";
    const first = applyFeedBranchRewind(conversation, {
      toTurn: 10,
      anchorCausalSeqs: new Map([["u-t", 10]]),
      visibleItemIds: new Set(["u-t"]),
      survivingTurnIds: new Set(["u-t", staleTurn]),
      removedItemIds: new Set(["u-tail"]),
      removedTurnIds: new Set(["u-tail", "turn-tail"]),
      earlierHistoryPending: true,
      rewriteEpoch: 1,
    });
    expect(first.survivingTurnIds?.has(staleTurn)).toBe(true);
    expect(first.survivingTurnIds?.has(staleItem)).toBe(true);

    // Chained rewrite 2 retracts the previously proven turn plus >512 accumulated removals, evicting it from both
    // bounded retraction sets. The new rewrite must neither carry the previous proof nor keep retracted identities
    // that the caller also supplied in its post-rewrite proof.
    const removedItemIds = new Set<string>([staleItem]);
    const removedTurnIds = new Set<string>([staleTurn]);
    for (let index = 0; index < FEED_BRANCH_REWIND_ANCHOR_LIMIT + 40; index++) {
      const id = `rm-${String(index).padStart(3, "0")}`;
      removedItemIds.add(id);
      removedTurnIds.add(`turn-${id}`);
    }
    const second = applyFeedBranchRewind(conversation, {
      toTurn: 2,
      anchorCausalSeqs: new Map([["u-surv", 2]]),
      visibleItemIds: new Set(["u-surv"]),
      survivingTurnIds: new Set(["u-surv", "turn-surv", staleItem, staleTurn]),
      removedItemIds,
      removedTurnIds,
      earlierHistoryPending: true,
      rewriteEpoch: 2,
    });
    expect(second.removedItemIds?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    expect(second.removedTurnIds?.size).toBe(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    expect(second.removedItemIdsTruncated).toBe(true);
    expect(second.removedTurnIdsTruncated).toBe(true);
    expect(second.removedItemIds?.has(staleItem)).toBe(false);
    expect(second.removedTurnIds?.has(staleTurn)).toBe(false);
    expect(second.survivingTurnIds?.has(staleTurn)).toBe(false);
    expect(second.survivingTurnIds?.has(staleItem)).toBe(false);
    expect(second.survivingTurnIds?.has("turn-surv")).toBe(true);
    expect(second.survivingTurnIds?.has("u-surv")).toBe(true);

    const staleCard = noticeItem("c-stale", conversation, ts(1), "Delayed pre-rewrite turn card", {
      turn_id: staleTurn, causal_seq: 1, causal_epoch: 1,
    });
    const survivorCard = noticeItem("c-survivor", conversation, ts(2), "Surviving post-rewrite turn card", {
      turn_id: "turn-surv", causal_seq: 2, causal_epoch: 1,
    });
    const olderCard = noticeItem("c-older", conversation, ts(3), "Older surviving turn card", {
      turn_id: "turn-older", causal_seq: 3, causal_epoch: 1,
    });
    expect(feedCardBranchRewindVerdict(staleCard, second)).toBe("defer");
    expect(feedCardBranchRewindVerdict(survivorCard, second)).toBe("keep");
    expect(feedCardBranchRewindVerdict(olderCard, second)).toBe("defer");

    receiveFeedItems([staleCard, survivorCard, olderCard]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c-survivor"]);

    const keptRemovedItemId = [...(second.removedItemIds ?? [])].sort().at(-1)!;
    const keptRemovedTurnId = [...(second.removedTurnIds ?? [])].sort().at(-1)!;
    const olderPage = [
      causalItem({ id: "u-old", seq: 1, text: "Older page question", ts: ts(1), causal_seq: 1, turn_id: "turn-older" }),
      causalItem({ id: "u-surv", seq: 2, text: "Surviving question", ts: ts(2), causal_seq: 2, turn_id: "turn-surv" }),
      causalItem({
        id: keptRemovedItemId, seq: 3, text: "Retracted id replay", ts: ts(3), causal_seq: 3, turn_id: keptRemovedTurnId,
      }),
    ];
    const reconciled = reconcileFeedBranchRewind(conversation, olderPage, false);
    expect(reconciled).toBeDefined();
    expect(reconciled!.earlierHistoryPending).toBe(false);
    expect(reconciled!.survivingTurnIds?.has("turn-older")).toBe(true);
    expect(reconciled!.survivingTurnIds?.has("u-old")).toBe(true);
    expect(reconciled!.survivingTurnIds?.has(staleTurn)).toBe(false);
    expect(reconciled!.survivingTurnIds?.has(keptRemovedItemId)).toBe(false);
    expect(reconciled!.survivingTurnIds?.has(keptRemovedTurnId)).toBe(false);
    expect(reconciled!.survivingTurnIds?.size ?? 0).toBeLessThanOrEqual(FEED_BRANCH_REWIND_ANCHOR_LIMIT);
    expect(feedCardBranchRewindVerdict(staleCard, reconciled!)).toBe("retire");
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c-survivor", "c-older"]);
    receiveFeedItems([staleCard]);
    expect(getFeedState().feeds[conversation]?.map((item) => item.id)).toEqual(["c-survivor", "c-older"]);
    expect(reconcileFeedBranchRewind(conversation, olderPage, false)).toBe(reconciled);
    clearFeedBranchRewind(conversation);

    // A chained rewrite whose incoming removal evidence is already evicted beyond the bound still must not carry a
    // previously proven turn forward when the post-rewrite proof omits it.
    const evictedConversation = "u7-rewind-chained-evicted-proof";
    const evictedTurn = "turn-e";
    const evictedItem = "u-e";
    const evictedFirst = applyFeedBranchRewind(evictedConversation, {
      toTurn: 10,
      anchorCausalSeqs: new Map([["u-e", 10]]),
      visibleItemIds: new Set(["u-e"]),
      survivingTurnIds: new Set(["u-e", evictedTurn]),
      earlierHistoryPending: true,
      rewriteEpoch: 1,
    });
    expect(evictedFirst.survivingTurnIds?.has(evictedTurn)).toBe(true);
    const evictedRemovedItems = new Set<string>();
    const evictedRemovedTurns = new Set<string>();
    for (let index = 0; index < FEED_BRANCH_REWIND_ANCHOR_LIMIT + 40; index++) {
      const id = `evicted-rm-${String(index).padStart(3, "0")}`;
      evictedRemovedItems.add(id);
      evictedRemovedTurns.add(`turn-${id}`);
    }
    const evictedSecond = applyFeedBranchRewind(evictedConversation, {
      toTurn: 2,
      anchorCausalSeqs: new Map([["u-e-surv", 2]]),
      visibleItemIds: new Set(["u-e-surv"]),
      survivingTurnIds: new Set(["u-e-surv", "turn-e-surv"]),
      removedItemIds: evictedRemovedItems,
      removedTurnIds: evictedRemovedTurns,
      earlierHistoryPending: true,
      rewriteEpoch: 2,
    });
    expect(evictedSecond.removedItemIdsTruncated).toBe(true);
    expect(evictedSecond.removedTurnIdsTruncated).toBe(true);
    expect(evictedSecond.survivingTurnIds?.has(evictedTurn)).toBe(false);
    expect(evictedSecond.survivingTurnIds?.has(evictedItem)).toBe(false);
    const evictedCard = noticeItem("c-evicted-stale", evictedConversation, ts(1), "Stale turn card", {
      turn_id: evictedTurn, causal_seq: 1, causal_epoch: 1,
    });
    expect(feedCardBranchRewindVerdict(evictedCard, evictedSecond)).toBe("defer");
    receiveFeedItems([evictedCard]);
    expect(getFeedState().feeds[evictedConversation]?.some((item) => item.id === "c-evicted-stale") ?? false).toBe(false);
    clearFeedBranchRewind(evictedConversation);
  });
});
