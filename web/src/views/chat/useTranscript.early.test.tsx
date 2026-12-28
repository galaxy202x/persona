// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { currentLanguage } from "../../i18n";
import { credentialOwner, sessionPath, setToken } from "../../lib/api";
import { PAGE, prefetchSessionItems, startEarlyReads, takeEarlyAssistant, takeEarlyItems } from "../../lib/early-reads";
import { clearMemoryPages, feedCacheRunner, feedCacheScope, type FeedCache, readMemoryPage, writeFeedCache } from "../../lib/feed-cache";
import type { listenSession } from "../../lib/store";
import type { Item, ItemsPage } from "../../lib/types";
import { ITEMS_AUTO_RETRY_DELAYS_MS, resetStalePullsForTests, useTranscript, type Transcript, type TranscriptTimelineRead } from "./useTranscript";

const { send } = vi.hoisted(() => ({ send: vi.fn() }));
type Listener = Parameters<typeof listenSession>[2];
let listener: Listener | undefined;
vi.mock("../../lib/store", async (load) => ({
  ...await load<typeof import("../../lib/store")>(),
  listenSession: (_mid: string, _sid: string, next: Listener) => {
    listener = next;
    return () => { listener = undefined; };
  },
  send,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const mainPath = sessionPath("m", "main");
const pageURL = `/api/v1${mainPath}/items?${PAGE}`;
const catchUpURL = `/api/v1${mainPath}/items?after_seq=1&lazy_images=1`;
const at = "2026-11-15T10:00:00Z";
const withinSlack = "2026-11-15T10:00:00.500Z";
const later = "2026-11-15T10:00:03Z";
const item = (id: string, seq: number, ts = at): Item => ({ id, seq, ts, role: "assistant", kind: "text", text: id });
const earlyPage: ItemsPage = { history: "v1", items: [item("early", 1)], to_seq: 1, has_more: false };
const fetcher = vi.fn<typeof fetch>();
const requestedItems = () => fetcher.mock.calls.map(([url]) => url).filter((url) => String(url).includes("/items?"));
let root: Root;
let shown: Transcript;

function Probe({ mid = "m", sid = "main", foldBackground, timeline, ...opts }: {
  mid?: string;
  sid?: string;
  updatedAt?: string;
  rev?: number;
  foldBackground?: boolean;
  timeline?: TranscriptTimelineRead;
  onNewestItemsRequested?: () => void;
  onFirstItemsRead?: () => void;
}) {
  shown = useTranscript(mid, sid, { ...opts, foldBackground, timeline });
  return <div>{shown.items.map((row) => row.text).join("|")}</div>;
}

const render = (props: Parameters<typeof Probe>[0] = {}) => act(async () => root.render(<Probe {...props} />));
const advance = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
function deferredResponse() {
  let resolve!: (response: Response) => void;
  const promise = new Promise<Response>((done) => { resolve = done; });
  return { promise, resolve };
}
function startEarly(response: Response | Promise<Response> = Response.json(earlyPage)) {
  expect(writeFeedCache(feedCacheScope(), {
    machineID: "m", sessionID: "main", items: [item("cached", 1)], hasMore: false,
  })).toBe(true);
  fetcher.mockResolvedValueOnce(Response.json({ conversations: [] })).mockImplementationOnce(async () => response);
  startEarlyReads();
  expect(requestedItems()).toEqual([pageURL]);
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-11-15T10:05:00Z"));
  vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
  vi.spyOn(document, "hidden", "get").mockReturnValue(false);
  vi.spyOn(navigator, "onLine", "get").mockReturnValue(true);
  history.replaceState(null, "", "/");
  localStorage.setItem("persona.language", currentLanguage());
  setToken("saved-token");
  resetStalePullsForTests();
  fetcher.mockReset().mockImplementation(async (url) => { throw new Error(`Unexpected request: ${url}`); });
  send.mockClear();
  vi.stubGlobal("fetch", fetcher);
  root = createRoot(document.createElement("div"));
});

afterEach(() => {
  act(() => root.unmount());
  takeEarlyAssistant({ owner: credentialOwner(), token: "saved-token", page: "", route: "" });
  takeEarlyItems(mainPath, credentialOwner());
  setToken("");
  localStorage.clear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

function holdSavedPage() {
  vi.stubGlobal("indexedDB", {});
  let finish!: (page: FeedCache | null) => void;
  const pending = new Promise<FeedCache | null>((resolve) => { finish = resolve; });
  const run = vi.spyOn(feedCacheRunner, "run").mockImplementation((op) => op === 5 ? pending : undefined);
  return { run, finish };
}

it.each(["v1", "different"])("paints a ready transcript before IndexedDB and joins only matching older history (%s)", async (history) => {
  const { run, finish } = holdSavedPage();
  fetcher.mockResolvedValueOnce(Response.json({ ...earlyPage, items: [item("newest", 2)], to_seq: 2, has_more: true }));
  prefetchSessionItems("m", "main");
  await render();
  expect(run.mock.calls.filter(([op]) => op === 5)).toHaveLength(1);
  expect(shown.items.map((row) => row.id)).toEqual(["newest"]);
  expect(shown.loading).toBe(false);
  await act(async () => finish({
    machineID: "m", sessionID: "main", history, whole: true, hasMore: false,
    items: [item("older", 1), item("old-copy", 2)], coveredSeq: 2,
  }));
  expect(shown.items.map((row) => row.id)).toEqual(history === "v1" ? ["older", "newest"] : ["newest"]);
  expect(requestedItems()).toEqual([pageURL]);
});

it.each([true, false])("only fast-tracks an offline page if there is no database (empty %s)", async (empty) => {
  const { finish } = holdSavedPage();
  vi.stubGlobal("indexedDB", { databases: async () => empty ? [] : [{ name: "persona-feed-cache" }] });
  fetcher.mockResolvedValueOnce(Response.json({ ...earlyPage, partial: true, fallback: true }));
  prefetchSessionItems("m", "main");
  await render();
  expect(shown.items.map((row) => row.id)).toEqual(empty ? ["early"] : []);
  await act(async () => finish(null));
  expect(shown.items.map((row) => row.id)).toEqual(["early"]);
  expect(shown.notLive).toBe(true);
  expect(requestedItems()).toEqual([pageURL]);
});

it("still shows IndexedDB first when the prefetched transcript is slow", async () => {
  const { finish } = holdSavedPage();
  const pending = deferredResponse();
  fetcher.mockReturnValueOnce(pending.promise);
  prefetchSessionItems("m", "main");
  await render();
  await act(async () => finish({
    machineID: "m", sessionID: "main", history: "v1", whole: true, hasMore: false,
    items: [item("cached", 1)], coveredSeq: 1,
  }));
  expect(shown.items.map((row) => row.id)).toEqual(["cached"]);
  await act(async () => pending.resolve(Response.json({ ...earlyPage, items: [item("cached", 1), item("next", 2)], to_seq: 2 })));
  expect(shown.items.map((row) => row.id)).toEqual(["cached", "next"]);
  expect(requestedItems()).toEqual([pageURL]);
});

it("uses the early page once, notifies the first-screen callbacks, and subscribes from its cursor", async () => {
  startEarly();
  const onNewestItemsRequested = vi.fn();
  const onFirstItemsRead = vi.fn();
  await render({ onNewestItemsRequested, onFirstItemsRead });

  expect(requestedItems()).toEqual([pageURL]);
  expect(shown.items.map((row) => row.id)).toEqual(["early"]);
  expect(onNewestItemsRequested).toHaveBeenCalledOnce();
  expect(onFirstItemsRead).toHaveBeenCalledOnce();
  expect(send).toHaveBeenCalledWith(expect.objectContaining({ type: "subscribe", since_seq: 1 }));
  expect(takeEarlyItems(mainPath, credentialOwner())).toBeUndefined();
});

it("falls back to one ordinary read and shows the ordinary read's error", async () => {
  startEarly(Response.json({ error: "Early request failed" }, { status: 503 }));
  fetcher.mockResolvedValueOnce(Response.json({ error: "The computer is offline" }, { status: 409 }));
  await render();

  expect(requestedItems()).toEqual([pageURL, pageURL]);
  expect(shown.error).toBe("The computer is offline");
  expect(shown.pageError).toBe("The computer is offline");
  expect(shown.pageErrorKind).toBe("unavailable");
});

it("lets a successful fallback cover the revision known when it starts and catches up once for the next revision", async () => {
  const early = deferredResponse();
  startEarly(early.promise);
  await render({ updatedAt: at, rev: 1 });
  await render({ updatedAt: withinSlack, rev: 2 });
  fetcher.mockResolvedValueOnce(Response.json({ ...earlyPage, items: [item("fallback", 1, withinSlack)] }));
  await act(async () => early.resolve(Response.json({}, { status: 503 })));

  expect(shown.items.map((row) => row.id)).toEqual(["fallback"]);
  await advance(6_000);
  expect(requestedItems()).toEqual([pageURL, pageURL]);

  fetcher.mockResolvedValueOnce(Response.json({ ...earlyPage, items: [item("new", 2, later)], to_seq: 2, from_seq: 1 }));
  await render({ updatedAt: later, rev: 3 });
  await advance(18_000);
  expect(requestedItems()).toEqual([pageURL, pageURL, catchUpURL]);
  expect(shown.items.map((row) => row.id)).toEqual(["fallback", "new"]);
});

it("keeps the early page for the matching conversation's first read after a switch", async () => {
  startEarly();
  fetcher.mockResolvedValueOnce(Response.json({ ...earlyPage, items: [item("other", 1)] }));
  await render({ mid: "other-machine", sid: "other-session" });

  expect(requestedItems()).toEqual([pageURL, `/api/v1/sessions/other-machine/other-session/items?${PAGE}`]);
  expect(shown.items.map((row) => row.id)).toEqual(["other"]);
  await render();
  expect(shown.items.map((row) => row.id)).toEqual(["early"]);
  expect(requestedItems()).toEqual([pageURL, `/api/v1/sessions/other-machine/other-session/items?${PAGE}`]);
});

it.each(["before", "after"] as const)("catches up once when a newer session row arrives %s the early page is applied", async (arrival) => {
  startEarly();
  fetcher.mockResolvedValueOnce(Response.json({ ...earlyPage, items: [item("new", 2, withinSlack)], to_seq: 2, from_seq: 1 }));
  // Both timestamps are within the stale-page check's tolerance, so the catch-up must come from the revision.
  await render(arrival === "before" ? { updatedAt: withinSlack, rev: 2 } : { updatedAt: at, rev: 1 });
  expect(shown.items.map((row) => row.id)).toEqual(["early"]);
  if (arrival === "after") await render({ updatedAt: withinSlack, rev: 2 });

  await advance(6_000);
  expect(requestedItems()).toEqual([pageURL, catchUpURL]);
  expect(shown.items.map((row) => row.id)).toEqual(["early", "new"]);
  await advance(12_000);
  expect(requestedItems()).toEqual([pageURL, catchUpURL]);
});

it("checks a revision known at mount only once when the early page already covers it", async () => {
  startEarly();
  fetcher.mockResolvedValueOnce(Response.json({ ...earlyPage, items: [], to_seq: 1, from_seq: 1 }));
  await render({ updatedAt: at, rev: 1 });

  await advance(18_000);
  expect(requestedItems()).toEqual([pageURL, catchUpURL]);
  expect(shown.items.map((row) => row.id)).toEqual(["early"]);
});

it("does not catch up without a revision or a newer timestamp", async () => {
  startEarly();
  await render({ updatedAt: at });

  await advance(18_000);
  expect(requestedItems()).toEqual([pageURL]);
});

it.each(["reconnect", "clear", "manual refresh", "history replacement"])("uses a fresh read after %s when an early page became available after mount", async (trigger) => {
  fetcher.mockResolvedValueOnce(Response.json({ ...earlyPage, items: [item("first", 1)] }));
  await render();
  fetcher.mockClear();
  startEarly();
  const newHistory = trigger === "clear" || trigger === "history replacement";
  fetcher.mockResolvedValueOnce(Response.json({
    ...earlyPage, history: newHistory ? "v2" : "v1", items: [item("fresh", 2)], to_seq: 2,
    ...(trigger === "clear" ? { clear_floor_seq: 1 } : {}),
  }));

  await act(async () => {
    if (trigger === "reconnect") listener!.reconnected!();
    if (trigger === "clear") shown.applyClear!("v2", 1);
    if (trigger === "manual refresh") shown.reload();
    if (trigger === "history replacement") listener!.items!({ machine_id: "m", session_id: "main", history: "v2", items: [] });
  });

  expect(requestedItems()).toEqual([pageURL, pageURL]);
  expect(shown.items.at(-1)?.id).toBe("fresh");
  await expect(takeEarlyItems(mainPath, credentialOwner())).resolves.toEqual(earlyPage);
});

it("reuses a hover prefetch for a metadata-only adopted timeline read without a second items request", async () => {
  // No cached seed and no startup early read: the pointer-down prefetch is the only request in flight.
  clearMemoryPages();
  fetcher.mockResolvedValueOnce(Response.json(earlyPage));
  prefetchSessionItems("m", "main");
  expect(requestedItems()).toEqual([pageURL]);

  await render({
    foldBackground: false,
    timeline: { meta: true, foldClasses: "", cacheKey: "policy-all-outside" },
  });
  expect(requestedItems()).toEqual([pageURL]);
  expect(shown.items.map((row) => row.id)).toEqual(["early"]);
});

it("does not reuse a hover prefetch across different fold_classes", async () => {
  clearMemoryPages();
  fetcher.mockResolvedValueOnce(Response.json(earlyPage));
  prefetchSessionItems("m", "main");
  expect(requestedItems()).toEqual([pageURL]);

  fetcher.mockResolvedValueOnce(Response.json({ ...earlyPage, items: [item("policy", 1)] }));
  await render({
    foldBackground: true,
    timeline: { meta: true, foldClasses: "mode_change", cacheKey: "policy-mode-change" },
  });
  expect(requestedItems()).toHaveLength(2);
  expect(requestedItems()[1]).toContain("fold_classes=mode_change");
  expect(shown.items.map((row) => row.id)).toEqual(["policy"]);
});

it("does not apply an early page after unmount, even if the same conversation has remounted", async () => {
  const early = deferredResponse();
  startEarly(early.promise);
  const read = deferredResponse();
  const onFirstItemsRead = vi.fn();
  await render({ onFirstItemsRead });
  await act(async () => root.render(null));
  fetcher.mockImplementationOnce(() => read.promise);
  await render();
  expect(requestedItems()).toEqual([pageURL, pageURL]);

  await act(async () => early.resolve(Response.json(earlyPage)));
  expect(shown.items).toEqual([]);
  expect(readMemoryPage(feedCacheScope(), "m", "main")).toBeNull();
  expect(onFirstItemsRead).not.toHaveBeenCalled();

  await act(async () => read.resolve(Response.json({ ...earlyPage, items: [item("remounted", 1)] })));
  expect(shown.items.map((row) => row.id)).toEqual(["remounted"]);
});

it("does not apply or save a pending early page after switching conversations", async () => {
  const early = deferredResponse();
  startEarly(early.promise);
  const onFirstItemsRead = vi.fn();
  await render({ onFirstItemsRead });
  fetcher.mockResolvedValueOnce(Response.json({ ...earlyPage, items: [item("other", 1)] }));
  await render({ sid: "other" });

  await act(async () => early.resolve(Response.json(earlyPage)));
  expect(shown.items.map((row) => row.id)).toEqual(["other"]);
  expect(readMemoryPage(feedCacheScope(), "m", "main")).toBeNull();
  expect(onFirstItemsRead).not.toHaveBeenCalled();
  expect(send).not.toHaveBeenCalledWith(expect.objectContaining({ type: "subscribe", session_id: "main" }));
});

it("uses an ordinary read for automatic retries even if early items become available", async () => {
  fetcher.mockResolvedValueOnce(Response.json({ error: "The hub timed out" }, { status: 504 }));
  await render();
  expect(shown.autoRetryPending).toBe(true);
  fetcher.mockClear();

  startEarly();
  fetcher.mockResolvedValueOnce(Response.json({ ...earlyPage, items: [item("retry", 1)] }));
  await advance(ITEMS_AUTO_RETRY_DELAYS_MS[0]);

  expect(requestedItems()).toEqual([pageURL, pageURL]);
  expect(shown.items.map((row) => row.id)).toEqual(["retry"]);
  await expect(takeEarlyItems(mainPath, credentialOwner())).resolves.toEqual(earlyPage);
});
