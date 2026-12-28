// @vitest-environment jsdom
// A Persona chat's copy saved before copies said they are whole (#42166) can miss turns in between, and nothing in it tells.
// It is there to read while the hub cannot be asked. It is never continued, saved again, or taken for the whole chat.
import { IDBFactory } from "fake-indexeddb";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { listenSession } from "../../lib/store";
import type { Item, ItemsPage } from "../../lib/types";

interface Pending { path: string; resolve: (page: ItemsPage) => void; reject: (reason: Error) => void }
const calls: Pending[] = [];
type Listener = Parameters<typeof listenSession>[2];
let listener: Listener | undefined;
vi.mock("../../lib/api", async (original) => ({
  ...(await original<typeof import("../../lib/api")>()),
  api: (path: string) => new Promise((resolve, reject) => calls.push({ path, resolve, reject })),
}));
vi.mock("../../lib/store", async (original) => ({
  ...(await original<typeof import("../../lib/store")>()),
  listenSession: (_mid: string, _sid: string, next: Listener) => { listener = next; return () => { listener = undefined; }; },
  send: () => {},
}));

import { clearMemoryPages, feedCacheRunner, feedCacheScope, readFeedCache, writeFeedCache, type FeedCache } from "../../lib/feed-cache";
import { resetManagerChoice } from "../../lib/manager-choice";
import { getState } from "../../lib/store";
import { resetStalePullsForTests, useTranscript, type Transcript } from "./useTranscript";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let signIns = 0, root: Root, shown: Transcript, scope: string, following = true, assistant = false, folded = false;
const item = (id: string, seq: number, role: Item["role"] = "assistant", more: Partial<Item> = {}): Item => ({ id, seq, role, kind: "text", text: id, ts: "2026-11-15T10:00:00Z", ...more });
/** Turn n: its question on line 10n, its answer on the next. */
const turns = (...ns: number[]) => ns.flatMap((n) => [item(`q${n}`, n * 10, "user"), item(`a${n}`, n * 10 + 1)]);
const row = (items: Item[]) => items.map((it) => it.id).join(" ");
const names = (...ns: number[]) => row(turns(...ns));
const ids = () => row(shown.items);
const savedIds = (page: FeedCache | null) => page ? row(page.items) : "nothing";

function Probe({ sid, updatedAt, pane }: { sid: string; updatedAt?: string; pane?: boolean }) {
  shown = useTranscript("m", sid, { cache: sid === "main" && !pane ? { scope, manager: "", main: true } : undefined, updatedAt, assistant, foldBackground: folded, isFollowing: () => following });
  return null;
}
const open = (sid = "main", updatedAt?: string, pane = false) => act(async () => root.render(<Probe sid={sid} updatedAt={updatedAt} pane={pane} />));
const tick = (ms = 5) => act(async () => { await new Promise((resolve) => setTimeout(resolve, ms)); });
async function until(check: () => boolean) {
  for (let i = 0; i < 500; i++) { if (check()) return; await tick(); }
  throw new Error(`not met: ${ids()} | ${calls.map((call) => call.path).join(" ")}`);
}
const answer = (page: ItemsPage) => act(async () => calls.pop()!.resolve(page));
const fail = () => act(async () => calls.pop()!.reject(new Error("offline")));
const newest = (...ns: number[]): ItemsPage => ({ history: "h", items: turns(...ns), to_seq: ns.at(-1)! * 10 + 1, has_more: true });
const saved = async (sid = "main") => (await import("../../lib/feed-cache-idb")).readFeedCachePage(scope, "m", sid, () => true);
/** What is saved comes to be exactly these rows, and says that none is missing. */
async function savesOnly(rows: string, sid = "main") {
  let page = await saved(sid);
  for (let i = 0; i < 300 && savedIds(page) !== rows; i++) { await tick(10); page = await saved(sid); }
  expect([savedIds(page), page?.whole]).toEqual([rows, true]);
  return page!;
}
/** What the version before leaves: turns 4 to 12 are missing. */
async function leave(items = turns(1, 2, 3, 13, 14), sid = "main") {
  const page: FeedCache = { machineID: "m", sessionID: sid, items, hasMore: false, history: "h", coveredSeq: items.at(-1)!.seq, updatedAt: Date.now(), timelineKey: "r", ...(sid === "main" ? { manager: "" } : {}) };
  if (sid === "main") expect(writeFeedCache(scope, page)).toBe(true);
  expect(await (await import("../../lib/feed-cache-idb")).writeFeedCachePage(scope, page)).toBe(true);
  clearMemoryPages();
}
/** Opens the chat while the hub is away: all of the old copy is there to read. */
async function openAway() {
  await open();
  await until(() => calls.length === 1);
  await fail();
  await until(() => ids() === names(1, 2, 3, 13, 14));
}
const elsewhere = async () => { await open("other"); await until(() => calls.length > 0); await answer({ history: "o", items: turns(1), to_seq: 11, has_more: false }); calls.length = 0; };
const reload = async () => { await act(async () => root.unmount()); clearMemoryPages(); calls.length = 0; root = createRoot(document.createElement("div")); await open(); await until(() => calls.length > 0); };
const older = async () => { await act(async () => { void shown.loadEarlier(); }); return calls.at(-1)?.path; };

beforeEach(async () => {
  vi.stubGlobal("indexedDB", new IDBFactory());
  resetStalePullsForTests(); resetManagerChoice();
  Object.assign(getState(), { assistant: null });
  localStorage.clear();
  localStorage.setItem("persona.token", `test-credential-${++signIns}`);
  clearMemoryPages(); scope = feedCacheScope()!; following = true; assistant = false; folded = false;
  await vi.dynamicImportSettled();
  await (await import("../../lib/feed-cache-sync")).clearFeedCacheSync();
  calls.length = 0;
  root = createRoot(document.createElement("div"));
});
afterEach(async () => { await act(async () => root.unmount()); localStorage.clear(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });

it("gives way to the newest page once the hub is back, on screen and in what is saved", async () => {
  await leave();
  await openAway();
  await tick(60);
  expect(savedIds(await saved())).toBe(names(1, 2, 3, 13, 14)); // kept until there is something better
  act(() => { void shown.refresh!(); });
  expect(calls.at(-1)!.path).not.toContain("after_seq");
  await answer(newest(14, 15));
  expect(ids()).toBe(names(14, 15));
  expect(await older()).toContain("before_seq=140");
  await answer({ history: "h", items: turns(12, 13), to_seq: 131, has_more: true });
  await savesOnly(names(12, 13, 14, 15));
  await reload();
  expect(calls.at(-1)!.path).toContain("after_seq=151"); // from here on it is continued
  await answer({ history: "h", items: turns(16), from_seq: 151, to_seq: 161 });
  await until(() => ids() === names(12, 13, 14, 15, 16));
  expect(shown.hasMore).toBe(true);
});

it("stays on screen under someone who reads further up, and is not saved again", async () => {
  await leave();
  await openAway();
  following = false;
  act(() => { void shown.refresh!(); });
  await answer(newest(14, 15));
  expect(ids()).toBe(names(1, 2, 3, 13, 14, 15));
  expect(shown.hasMore).toBe(false);
  expect((await savesOnly(names(14, 15))).hasMore).toBe(true);
  await elsewhere();
  await open();
  expect([ids(), shown.hasMore]).toEqual([names(14, 15), true]);
});

it("gives way on a reload by hand once the reader is back at the end", async () => {
  await leave();
  await openAway();
  following = false;
  act(() => { void shown.refresh!(); });
  await answer(newest(14, 15));
  expect(ids()).toBe(names(1, 2, 3, 13, 14, 15));
  following = true;
  act(() => { void shown.refresh!(); });
  await answer(newest(14, 15));
  expect([ids(), shown.hasMore]).toEqual([names(14, 15), true]);
});

const push = (n: number) => act(async () => listener!.items!({ history: "h", items: turns(n), from_seq: n * 10 - 9, to_seq: n * 10 + 1 } as never));
it("is not saved with a message that follows it, as long as the newest page cannot be had", async () => {
  await leave();
  await openAway();
  await push(15);
  expect(ids()).toBe(names(1, 2, 3, 13, 14, 15));
  await tick(1500); // past the time a save waits
  const page = await saved();
  expect([savedIds(page), page?.whole]).toEqual([names(1, 2, 3, 13, 14), undefined]);
});

it("is not saved out of the rows kept on screen: a message after the page from the socket", async () => {
  await leave();
  await openAway();
  following = false;
  await act(async () => listener!.items!({ ...newest(14, 15), from_seq: 139 } as never));
  await until(() => ids() === names(1, 2, 3, 13, 14, 15));
  await push(16);
  await savesOnly(names(14, 15, 16));
});

it("is not saved out of the rows kept on screen: a rewritten history that cannot be read", async () => {
  await leave();
  await openAway();
  following = false;
  act(() => { void shown.refresh!(); });
  await answer(newest(14, 15));
  await savesOnly(names(14, 15));
  await act(async () => listener!.items!({ history: "h2", items: [], from_seq: 1, to_seq: 1 } as never));
  await until(() => calls.length > 0);
  await fail();
  await push(16); // still of the history on screen
  await tick(1500);
  expect(savedIds(await saved())).toBe("nothing"); // the other history's rows are gone, these are not theirs
});

it("is not taken for a whole one when the view starts over with its rows kept on screen", async () => {
  await leave();
  await openAway();
  following = false;
  const run = feedCacheRunner.run!; // the newest page is not saved yet as the view starts over
  const slow = vi.spyOn(feedCacheRunner as Required<typeof feedCacheRunner>, "run").mockImplementation((op: number, ...args: unknown[]) => op === 4 ? undefined : run(op, ...args));
  act(() => { void shown.refresh!(); });
  await answer(newest(14, 15));
  calls.length = 0;
  assistant = true;
  await open();
  expect(ids()).toBe(names(1, 2, 3, 13, 14, 15));
  await until(() => calls.length > 0);
  expect(calls.at(-1)!.path).not.toContain("after_seq");
  slow.mockRestore();
  await answer(newest(14, 15));
  await push(16);
  await savesOnly(names(14, 15, 16));
});

it("is not what the chat starts from when its view is put up again a moment later", async () => {
  await leave();
  writeFeedCache(scope, { machineID: "m", sessionID: "main", manager: "", items: turns(13, 14), hasMore: true, history: "h", coveredSeq: 141, updatedAt: Date.now(), timelineKey: "r", whole: true }); // saved since
  await open();
  await until(() => calls.length === 1);
  await answer({ history: "h", items: [], from_seq: 141, to_seq: 141 });
  await tick(60); // the old copy has been read
  await act(async () => root.unmount());
  calls.length = 0;
  root = createRoot(document.createElement("div"));
  await open();
  expect([ids(), shown.hasMore]).toEqual([names(13, 14), true]);
  await until(() => calls.length === 1);
  expect(calls[0].path).toContain("after_seq=141");
  await answer({ history: "h", items: [], from_seq: 141, to_seq: 141 });
  expect(await older()).toContain("before_seq=130");
});

it("older messages asked for before the newest page is drawn are the ones before it, not before what it replaced", async () => {
  await leave(turns(1, 2, 3, 4), "agent");
  await open("agent");
  await until(() => calls.length === 1 && ids() === names(1, 2, 3, 4));
  await answer({ history: "h", items: turns(13, 14), to_seq: 141 }); // an older hub: from where, it does not say
  await until(() => calls.length === 1 && !calls[0].path.includes("after_seq"));
  await act(async () => {
    calls.pop()!.resolve(newest(13, 14));
    for (let i = 0; i < 20 && !calls.length; i++) { await new Promise((done) => setTimeout(done)); void shown.loadEarlier({ afterNewest: true }); }
  });
  expect(calls.at(-1)?.path).toContain("before_seq=130");
  await answer({ history: "h", items: turns(11, 12), to_seq: 121, has_more: true });
  expect(ids()).toBe(names(11, 12, 13, 14));
});

it("older messages asked for before a page from the socket is drawn are the ones before it", async () => {
  await leave();
  await openAway();
  await act(async () => {
    listener!.items!({ ...newest(14, 15), from_seq: 139 } as never);
    void shown.loadEarlier();
  });
  expect(calls.at(-1)?.path).toContain("before_seq=140");
});

it("older messages can be had after two pages that came before the first was drawn", async () => {
  await leave();
  await openAway();
  act(() => { void shown.refresh!(); });
  await act(async () => {
    listener!.items!({ ...newest(15), from_seq: 149 } as never);
    calls.pop()!.resolve(newest(14, 15));
    for (let i = 0; i < 30; i++) await Promise.resolve();
  });
  expect([ids(), shown.hasMore]).toEqual([names(14, 15), true]);
  expect(await older()).toContain("before_seq=140");
});

it("older messages asked for while the newest page is read again come after it, for a caller that waits", async () => {
  await leave();
  await open();
  await until(() => calls.length === 1);
  await answer(newest(13, 14));
  calls.length = 0;
  act(() => { void shown.refresh!(); }); // as the connection coming back does
  let waited: unknown, passed: unknown = "asked";
  await act(async () => { passed = await shown.loadEarlier(); void shown.loadEarlier({ afterNewest: true }).then((page) => { waited = page; }); });
  expect([passed, calls.length]).toEqual([undefined, 1]);
  await answer(newest(14, 15));
  await until(() => calls.length === 1);
  expect(calls[0].path).toContain("before_seq=130");
  await answer({ history: "h", items: turns(11, 12), to_seq: 121, has_more: true });
  await until(() => waited !== undefined);
  expect(ids()).toBe(names(11, 12, 13, 14, 15));
});

it("older messages asked for as the chat opens come before all of what was saved", async () => {
  const whole: FeedCache = { machineID: "m", sessionID: "main", manager: "", items: turns(8, 9), hasMore: true, history: "h", coveredSeq: 91, updatedAt: Date.now(), timelineKey: "r", whole: true };
  writeFeedCache(scope, whole);
  clearMemoryPages();
  let land = (_: FeedCache) => {};
  const run = feedCacheRunner.run!;
  vi.spyOn(feedCacheRunner as Required<typeof feedCacheRunner>, "run").mockImplementation((op: number, ...args: unknown[]) => op === 5 ? new Promise<FeedCache>((done) => { land = done; }) : run(op, ...args));
  await open();
  await until(() => calls.length === 1 && ids() === names(8, 9));
  act(() => { void shown.loadEarlier({ afterNewest: true }); });
  await act(async () => land({ ...whole, items: turns(5, 6, 7, 8, 9) }));
  expect(ids()).toBe(names(5, 6, 7, 8, 9));
  await answer({ history: "h", items: turns(10), from_seq: 91, to_seq: 101 });
  await until(() => calls.length === 1);
  expect(calls[0].path).toContain("before_seq=50");
});

it("a caller that waits goes by what the newest page says, not by what was known before", async () => {
  await leave(turns(13, 14), "agent"); // it says that nothing is before it
  await open("agent");
  await until(() => calls.length === 1 && ids() === names(13, 14));
  act(() => { void shown.loadEarlier({ afterNewest: true }); });
  await answer({ history: "h", items: turns(16), to_seq: 161 }); // an older hub: from where, it does not say
  await until(() => calls.length === 1);
  await answer(newest(13, 14, 15, 16));
  await until(() => calls.length === 1);
  expect(calls[0].path).toContain("before_seq=130");
  expect(shown.loadingEarlier).toBe(true);
  await answer({ history: "h", items: [], to_seq: 129, has_more: true });
  expect(shown.loadingEarlier).toBe(false);
  expect(await older()).toBeUndefined(); // nothing came, though there is more: this place is not asked for again
});

it("a caller that waits gets the turns before the page that took the place of a copy with a hole", async () => {
  await leave();
  await openAway();
  act(() => { void shown.refresh!(); });
  let page: unknown;
  act(() => { void shown.loadEarlier({ afterNewest: true }).then((it) => { page = it; }); });
  await answer(newest(14, 15));
  await until(() => calls.length === 1);
  expect(calls[0].path).toContain("before_seq=140");
  await answer({ history: "h", items: turns(12, 13), to_seq: 131, has_more: true });
  await until(() => page !== undefined);
  expect(ids()).toBe(names(12, 13, 14, 15));
});

it("a caller that waits is let go when the view goes on to another chat", async () => {
  await leave();
  await openAway();
  act(() => { void shown.refresh!(); });
  let page: unknown = "waits";
  act(() => { void shown.loadEarlier({ afterNewest: true }).then((it) => { page = it; }); });
  await open("other");
  await until(() => page === undefined);
  expect(calls.some((call) => call.path.includes("before_seq"))).toBe(false);
});

it("is not taken for a whole one by another view of the chat, such as a split pane", async () => {
  await leave();
  await open("main", undefined, true);
  await until(() => calls.length === 1);
  expect(calls[0].path).not.toContain("after_seq");
  await answer(newest(14, 15));
  await until(() => ids() === names(14, 15));
  expect(shown.hasMore).toBe(true);
  await savesOnly(names(14, 15));
});

it("gives way as well when the hub's first word comes over the socket", async () => {
  await leave();
  await openAway();
  await act(async () => listener!.items!({ ...newest(14, 15), from_seq: 139 } as never));
  await until(() => ids() === names(14, 15));
  expect(shown.hasMore).toBe(true);
  await savesOnly(names(14, 15));
});

it("gives way when it was kept back as outdated and shown because the hub was away", async () => {
  await leave();
  await openAway();
  await elsewhere();
  await open("main", new Date(Date.now() + 20 * 60_000).toISOString());
  expect(ids()).toBe("");
  await until(() => calls.length > 0);
  await fail();
  await until(() => ids() === names(1, 2, 3, 13, 14));
  act(() => { void shown.refresh!(); });
  await answer(newest(14, 15));
  expect(ids()).toBe(names(14, 15));
  await savesOnly(names(14, 15));
});

it("is not continued by what comes in after it", async () => {
  await leave();
  await openAway();
  await act(async () => listener!.items!({ history: "h", items: turns(16), from_seq: 155, to_seq: 161 } as never)); // turn 15 is missing: it is asked for
  await until(() => calls.length > 0);
  expect(calls.at(-1)!.path).not.toContain("after_seq");
  await answer(newest(15, 16));
  expect(ids()).toBe(names(15, 16));
  await savesOnly(names(15, 16));
});

// The hub counts rounds as questions the page does not, and a report's turn is kept from where its work began: the newest
// two turns of the copy reach back over the hole.
const round = (n: number) => [item(`r${n}`, n * 10, "user", { client_msg_id: `segment-once:relay-${n}`, source: { kind: "supervision" } as Item["source"], injected: { kind: "system", state: "supervise", line: "x" } as Item["injected"] }), item(`a${n}`, n * 10 + 1)];
const launch = [item("q1", 10, "user"), item("launch", 11, "assistant", { kind: "tool_use", tool_name: "Agent", tool_use_id: "call", tool_input: {} }), item("a1", 12)];
const report = [item("q13", 130, "user"), item("report", 131, "user", { task: { kind: "agent", status: "completed", tool_use_id: "call" } as Item["task"], wake: true }), item("a13", 132)];
it.each([
  ["background rounds", [...turns(1, 2, 3), ...round(12), ...round(13), ...turns(14)]],
  ["a report", [...launch, ...turns(2, 3), ...report, ...turns(14)]],
])("does not pass for the newest two turns with %s in it", async (_, items) => {
  await leave(items);
  expect(savedIds(readFeedCache(scope))).toMatch(/^q[13] /); // over the hole
  await open();
  expect(ids()).toMatch(/^q[13] /); // there at once, as ever
  await until(() => calls.length === 1);
  expect(calls[0].path).not.toContain("after_seq");
  await answer(newest(14, 15));
  expect([ids(), shown.hasMore]).toEqual([names(14, 15), true]);
  await savesOnly(names(14, 15));
});

it("an Agent chat's copy never had the fault: it is continued", async () => {
  await leave(turns(1, 2, 3, 4), "agent");
  await open("agent");
  await until(() => calls.length === 1 && ids() === names(1, 2, 3, 4));
  expect(calls[0].path).toContain("after_seq=41");
  await answer({ history: "h", items: turns(5), from_seq: 41, to_seq: 51 });
  await until(() => ids() === names(1, 2, 3, 4, 5));
  expect((await savesOnly(names(1, 2, 3, 4, 5), "agent")).hasMore).toBe(false);
});

it("does not come back with a new history that arrives before the page that replaced it is drawn", async () => {
  await import("../../lib/transcript-reconcile");
  await leave();
  await openAway();
  await act(async () => {
    listener!.items!({ ...newest(14, 15), from_seq: 139 } as never);
    listener!.items!({ ...newest(14, 15), history: "h2" } as never);
  });
  expect([ids(), shown.hasMore]).toEqual([names(14, 15), true]);
});

it("two new histories in a row that go on with the same rows keep the ones above", async () => {
  await import("../../lib/transcript-reconcile");
  await open();
  await until(() => calls.length === 1);
  await answer(newest(11, 12, 13, 14));
  await act(async () => {
    listener!.items!({ ...newest(14, 15), history: "h1" } as never);
    listener!.items!({ ...newest(14, 15), history: "h2" } as never);
  });
  expect(ids()).toBe(names(11, 12, 13, 14, 15));
});

it("older messages that were saved are there while the hub is away, by the lines the copy holds", async () => {
  const whole: FeedCache = { machineID: "m", sessionID: "main", manager: "", items: turns(8, 9), hasMore: true, history: "h", coveredSeq: 91, updatedAt: Date.now(), timelineKey: "r", whole: true };
  const run = feedCacheRunner.run!;
  let land = (_: FeedCache) => {};
  vi.spyOn(feedCacheRunner as Required<typeof feedCacheRunner>, "run").mockImplementation((op: number, ...args: unknown[]) => op === 5 ? new Promise<FeedCache>((done) => { land = done; }) : run(op, ...args));
  for (const [coveredSeq, rows] of [[79, names(5, 6, 8, 9)], [61, names(8, 9)]] as const) { // lines 62 to 79 are no messages, or nobody knows
    writeFeedCache(scope, whole);
    clearMemoryPages();
    await open();
    await until(() => calls.length === 1);
    await fail();
    await act(async () => land({ ...whole, items: turns(5, 6), coveredSeq }));
    expect(ids()).toBe(rows);
    await act(async () => root.unmount());
    calls.length = 0;
    root = createRoot(document.createElement("div"));
  }
});

it("there is more above when the first answer is of another history and a page has come over the socket", async () => {
  await leave(turns(1, 2, 3, 4), "agent");
  await open("agent");
  await until(() => calls.length === 1 && ids() === names(1, 2, 3, 4));
  await act(async () => listener!.items!({ ...newest(14, 15), history: "h2" } as never));
  await answer({ history: "h2", items: turns(5), from_seq: 41, to_seq: 51 });
  await until(() => calls.length === 1);
  await answer({ ...newest(14, 15), history: "h2" });
  expect([ids(), shown.hasMore]).toEqual([names(14, 15), true]);
});

it("older messages that came as a new history goes on stay", async () => {
  await import("../../lib/transcript-reconcile");
  await open();
  await until(() => calls.length === 1);
  await answer(newest(5, 6, 7, 8));
  await older();
  await act(async () => {
    calls.pop()!.resolve({ history: "h", items: turns(1, 2, 3, 4), to_seq: 41, has_more: false });
    for (let i = 0; i < 20; i++) await Promise.resolve();
    listener!.items!({ ...newest(8, 9), history: "h2" } as never);
  });
  expect([ids(), shown.hasMore]).toEqual([names(1, 2, 3, 4, 5, 6, 7, 8, 9), false]);
});

it("older messages of rows that are gone do not come back with the history after", async () => {
  await import("../../lib/transcript-reconcile");
  await open();
  await until(() => calls.length === 1);
  await answer(newest(13, 14));
  await older();
  await answer({ history: "h", items: turns(11, 12), to_seq: 121, has_more: true });
  const say = (history: string, items: Item[]) => act(async () => listener!.items!({ history, items, to_seq: items.at(-1)!.seq, has_more: true } as never));
  const edited = [item("q13", 130, "user", { text: "edited" }), item("b13", 131), item("q14b", 140, "user"), item("b14", 141)];
  await say("h2", edited); // rewritten from the same line on
  await say("h3", edited);
  expect(ids()).toBe(row(edited));
  await say("h4", turns(20, 21));
  await say("h5", turns(20, 21));
  expect(ids()).toBe(names(20, 21));
});

it("older messages of one chat do not come into another one", async () => {
  await import("../../lib/transcript-reconcile");
  await open();
  await until(() => calls.length === 1);
  await answer(newest(13, 14));
  await older();
  await answer({ history: "h", items: turns(11, 12), to_seq: 121, has_more: true });
  await open("other");
  await until(() => calls.length === 1);
  await answer({ ...newest(13, 14), history: "o" });
  await act(async () => listener!.items!({ ...newest(13, 14), history: "o2" } as never));
  expect(ids()).toBe(names(13, 14));
});

it("older messages asked for before the history starts over do not come in", async () => {
  await leave(turns(3, 4), "agent");
  await open("agent");
  await until(() => calls.length === 1 && ids() === names(3, 4));
  await act(async () => listener!.items!({ ...newest(14, 15), history: "h2" } as never));
  await older();
  const asked = calls.pop()!;
  await answer({ history: "h2", items: turns(5), from_seq: 41, to_seq: 51 });
  await act(async () => asked.resolve({ history: "h2", items: turns(12, 13), to_seq: 131, has_more: true }));
  await answer({ ...newest(15, 16), history: "h2" });
  expect(ids()).toBe(names(15, 16));
});

it("saved older messages that are not drawn yet stay as a new history goes on", async () => {
  await import("../../lib/transcript-reconcile");
  const whole: FeedCache = { machineID: "m", sessionID: "main", manager: "", items: turns(7, 8), hasMore: true, history: "h", coveredSeq: 81, updatedAt: Date.now(), timelineKey: "r", whole: true };
  writeFeedCache(scope, whole);
  clearMemoryPages();
  let land = (_: FeedCache) => {};
  const run = feedCacheRunner.run!;
  vi.spyOn(feedCacheRunner as Required<typeof feedCacheRunner>, "run").mockImplementation((op: number, ...args: unknown[]) => op === 5 ? new Promise<FeedCache>((done) => { land = done; }) : run(op, ...args));
  await open();
  await until(() => calls.length === 1);
  await answer({ history: "h", items: [], from_seq: 81, to_seq: 81 });
  await act(async () => {
    land({ ...whole, items: turns(1, 2, 3, 4, 5, 6, 7, 8), hasMore: false });
    for (let i = 0; i < 30; i++) await Promise.resolve();
    listener!.items!({ ...newest(8, 9), history: "h2" } as never);
  });
  expect([ids(), shown.hasMore]).toEqual([names(1, 2, 3, 4, 5, 6, 7, 8, 9), false]);
});

it("saved older messages do not come back once the history has started over", async () => {
  await import("../../lib/transcript-reconcile");
  const whole: FeedCache = { machineID: "m", sessionID: "main", manager: "", items: turns(7, 8), hasMore: true, history: "h", coveredSeq: 81, updatedAt: Date.now(), timelineKey: "r", whole: true };
  writeFeedCache(scope, whole);
  clearMemoryPages();
  const run = feedCacheRunner.run!;
  vi.spyOn(feedCacheRunner as Required<typeof feedCacheRunner>, "run").mockImplementation((op: number, ...args: unknown[]) => op === 5 ? Promise.resolve({ ...whole, items: turns(4, 5, 6, 7, 8), hasMore: false }) : run(op, ...args));
  await open();
  await until(() => calls.length === 1 && ids() === names(4, 5, 6, 7, 8));
  await answer({ history: "h2", items: turns(9), from_seq: 81, to_seq: 91 });
  await until(() => calls.length === 1);
  await answer({ ...newest(7, 8), history: "h2" });
  expect([ids(), shown.hasMore]).toEqual([names(7, 8), true]);
  await act(async () => listener!.items!({ ...newest(7, 8), history: "h3" } as never));
  expect([ids(), shown.hasMore]).toEqual([names(7, 8), true]);
});

it.each([1, 2])("what is not drawn yet as a new history comes stays, on screen and in what is saved, when that cannot be read (%i)", async (histories) => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(13, 14));
  await act(async () => {
    listener!.items!({ history: "h", items: turns(15), from_seq: 141, to_seq: 151 } as never);
    listener!.items!({ history: "h", items: [item("more", 152)], from_seq: 151, to_seq: 152 } as never); // held back for a moment
    for (let n = 1; n <= histories; n++) listener!.items!({ history: `h${n + 1}`, items: [], from_seq: 1, to_seq: 1 } as never);
    for (let i = 0; i < 30; i++) await Promise.resolve();
    calls.pop()!.reject(new Error("offline"));
    for (let i = 0; i < 30; i++) await Promise.resolve();
  });
  expect(ids()).toBe(`${names(13, 14, 15)} more`);
  await act(async () => listener!.items!({ history: "h", items: turns(16), from_seq: 152, to_seq: 161 } as never));
  await savesOnly(`${names(13, 14, 15)} more ${names(16)}`);
});

it("what is not drawn yet stays when the page is read another way and cannot be", async () => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(13, 14));
  await act(async () => {
    listener!.items!({ history: "h", items: turns(15), from_seq: 141, to_seq: 151 } as never);
    listener!.items!({ history: "h", items: [item("more", 152)], from_seq: 151, to_seq: 152 } as never); // held back for a moment
    folded = true;
    root.render(<Probe sid="main" />);
  });
  await until(() => calls.length === 1);
  await fail();
  expect(ids()).toBe(`${names(13, 14, 15)} more`);
  await act(async () => listener!.items!({ history: "h", items: turns(16), from_seq: 152, to_seq: 161 } as never));
  expect(ids()).toBe(`${names(13, 14, 15)} more ${names(16)}`);
});

it("what a page of no named history replaced does not come back either", async () => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(11, 12, 13, 14));
  await act(async () => listener!.items!({ history: "h2", items: [], from_seq: 1, to_seq: 1 } as never));
  await until(() => calls.length === 1);
  const after = [item("n13", 135, "user"), item("n14", 145)];
  await answer({ items: after, to_seq: 145, has_more: true, fallback: true } as never);
  expect(ids()).toBe(row(after));
  folded = true;
  await open();
  await until(() => calls.length > 0);
  await fail();
  expect(ids()).toBe(row(after));
});

it("what a new history replaced does not come back when the page is read another way and cannot be", async () => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(11, 12, 13, 14));
  await act(async () => listener!.items!({ history: "h2", items: [], from_seq: 1, to_seq: 1 } as never));
  await until(() => calls.length === 1);
  const after = [item("n13", 135, "user"), item("n14", 145)];
  await answer({ history: "h2", items: after, to_seq: 145, has_more: true });
  folded = true; // another fold mode reads the page again
  await open();
  await until(() => calls.length === 1);
  await fail();
  expect(ids()).toBe(row(after));
});

it("rows of a history before do not come back with those from before a clear", async () => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(13, 14));
  await act(async () => listener!.items!({ history: "h2", items: [], from_seq: 1, to_seq: 1 } as never));
  await until(() => calls.length === 1);
  const after = [item("n13", 135, "user"), item("n14", 145)];
  await answer({ history: "h2", items: after, to_seq: 145, has_more: true });
  await act(async () => listener!.items!({ history: "h3", items: [], clear_floor_seq: 150 } as never));
  await until(() => calls.length === 1);
  await answer({ history: "h3", items: [], to_seq: 150, has_more: false, clear_floor_seq: 150 });
  expect(ids()).toBe("");
  await act(async () => { void shown.loadEarlier({ beforeClear: true }); });
  await answer({ history: "h3", items: after, to_seq: 150, has_more: false });
  expect(ids()).toBe(row(after));
  folded = true;
  await open();
  await until(() => calls.length === 1);
  await fail();
  expect(ids()).toBe(row(after));
});

it("what is saved keeps its earlier turns when an empty page cannot be read a second time", async () => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(13, 14));
  folded = true;
  await open();
  await until(() => calls.length === 1);
  await answer({ history: "h", items: [], to_seq: 141, has_more: false });
  await until(() => calls.length === 1); // it is asked for again a moment later
  await fail();
  await push(15);
  expect(ids()).toBe(names(13, 14, 15));
  expect((await savesOnly(names(13, 14, 15))).hasMore).toBe(true);
});

it("a long chat stays as short as it is drawn when a new history cannot be read", async () => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(...Array.from({ length: 90 }, (_, i) => i + 10)));
  await push(100);
  const drawn = ids();
  expect(drawn).not.toContain("q10 ");
  await act(async () => listener!.items!({ history: "h2", items: [], from_seq: 1, to_seq: 1 } as never));
  await until(() => calls.length === 1);
  await fail();
  expect(ids()).toBe(drawn);
});

it("older rows that were let go again leave no hole when a new history goes on", async () => {
  await import("../../lib/transcript-reconcile");
  await open();
  await until(() => calls.length === 1);
  await answer(newest(...Array.from({ length: 70 }, (_, i) => i + 50)));
  following = false;
  await older();
  await answer({ history: "h", items: turns(48, 49), to_seq: 491, has_more: true });
  following = true;
  await push(120); // back at the end: the first rows go
  const first = shown.items[0].seq;
  expect(first).toBeGreaterThan(500);
  await act(async () => listener!.items!({ ...newest(118, 119, 120, 121), history: "h2" } as never));
  expect(shown.items[0].seq).toBe(first);
});

it("a caller that waits goes on with a page from the socket while the read hangs", async () => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(8, 9));
  act(() => { void shown.refresh!(); });
  act(() => { void shown.loadEarlier({ afterNewest: true }); });
  await act(async () => listener!.items!({ ...newest(20, 21), history: "h2" } as never));
  await until(() => calls.length === 2);
  expect(calls[1].path).toContain("before_seq=200");
});

it("a caller that waits does not wait again for the next page while that read still hangs", async () => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(8, 9));
  act(() => { void shown.refresh!(); });
  await act(async () => listener!.items!({ ...newest(20, 21), history: "h2" } as never));
  for (const [line, page] of [[200, turns(18, 19)], [180, turns(16, 17)]] as const) {
    act(() => { void shown.loadEarlier({ afterNewest: true }); });
    await until(() => calls.length === 2);
    expect(calls[1].path).toContain(`before_seq=${line}`);
    await answer({ history: "h2", items: page, to_seq: page.at(-1)!.seq, has_more: true });
  }
  expect(ids()).toBe(names(16, 17, 18, 19, 20, 21));
});

it("a caller that waits goes on with the rows there are when the page cannot be read", async () => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(8, 9));
  act(() => { void shown.refresh!(); });
  act(() => { void shown.loadEarlier({ afterNewest: true }); });
  await fail();
  await until(() => calls.length === 1);
  expect(calls[0].path).toContain("before_seq=80");
});

it("a caller that waits is not kept by a read that hangs once another one has brought the page", async () => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(8, 9));
  act(() => { void shown.refresh!(); });
  calls.pop(); // never answered
  act(() => { void shown.loadEarlier({ afterNewest: true }); });
  await act(async () => listener!.items!({ history: "h2", items: [], from_seq: 1, to_seq: 1 } as never));
  await until(() => calls.length === 1);
  await answer({ ...newest(10, 11), history: "h2" });
  await until(() => calls.length === 1);
  expect(calls[0].path).toContain("before_seq=100");
});

it.each([
  ["the history has started over", { history: "h2", items: turns(9), from_seq: 81, to_seq: 91 }],
  ["the hub has fewer lines than the copy", { history: "h", items: [], from_seq: 81, to_seq: 50 }],
])("a caller that waits does so for the page that is read once %s", async (_why, first) => {
  await leave(turns(7, 8), "agent");
  await open("agent");
  await until(() => calls.length === 1 && ids() === names(7, 8));
  await act(async () => listener!.items!({ ...newest(14, 15), history: first.history } as never));
  await answer(first);
  await until(() => calls.length === 1);
  act(() => { void shown.loadEarlier({ afterNewest: true }); });
  await answer({ ...newest(16, 17), history: first.history });
  await until(() => calls.length === 1);
  expect(calls[0].path).toContain("before_seq=160");
});

it("older messages that were asked for before the rows were replaced do not come in", async () => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(8, 9));
  act(() => { void shown.refresh!(); });
  act(() => { void shown.loadEarlier({ afterNewest: true }); });
  await answer(newest(8, 9));
  await until(() => calls.length === 1);
  const asked = calls.pop()!;
  await act(async () => listener!.items!({ ...newest(20, 21), history: "h2" } as never));
  await act(async () => asked.resolve({ history: "h2", items: turns(6, 7), to_seq: 71, has_more: true }));
  expect(ids()).toBe(names(20, 21));
  await savesOnly(names(20, 21));
});

it("turns that nobody sent are asked for when a new history could not be read and the old one goes on", async () => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(13, 14));
  await act(async () => listener!.items!({ history: "h2", items: [], from_seq: 1, to_seq: 1 } as never));
  await until(() => calls.length > 0);
  await fail();
  await push(17); // 15 and 16 went by meanwhile
  act(() => { void shown.refresh!(); });
  while (calls.length) await fail();
  await act(async () => listener!.items!(newest(17, 18) as never));
  for (let asked = 0; asked < 4 && !ids().includes("q15"); asked++) { // a hub answers with its newest two turns, or with what is new
    await until(() => calls.length > 0);
    await answer(calls.at(-1)!.path.includes("after_seq") ? { history: "h", items: turns(15, 16, 17, 18), from_seq: 141, to_seq: 181 } : newest(17, 18));
  }
  expect(ids()).toBe(names(13, 14, 15, 16, 17, 18));
  expect((await savesOnly(ids())).hasMore).toBe(true);
});

it("turns are asked for when catching up took too long and the newest page does not meet the rows", async () => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(13, 14));
  await push(60);
  for (let n = 15; n < 23; n++) { // the hub has more each time, until the page is asked for instead
    await until(() => calls.at(-1)?.path.includes("after_seq") === true);
    await answer({ history: "h", items: turns(n), from_seq: n * 10 - 9, to_seq: n * 10 + 1, more_after: true });
  }
  await until(() => calls.length > 0 && !calls.at(-1)!.path.includes("after_seq"));
  await fail();
  calls.length = 0;
  act(() => { void shown.refresh!(); });
  await answer(newest(60, 61));
  await until(() => calls.at(-1)?.path.includes("after_seq=221") === true);
});

it("a step the reader opened goes with the rows it belonged to, and its fold comes back", async () => {
  const fold = item("f14", 143, "assistant", { kind: "fold", text: "", fold: { items: 2, tools: 2, thoughts: 0, through_seq: 145 } as Item["fold"] });
  const page = [...turns(13), item("q14", 140, "user"), fold, item("a14", 146)];
  await leave(turns(3, 13));
  await open();
  await until(() => calls.length === 1);
  following = false;
  await answer({ history: "h", items: page, to_seq: 146, has_more: true });
  await act(async () => { void shown.expandFold(fold); });
  await answer({ history: "h", items: [item("t1", 143, "assistant", { kind: "tool_use", tool_name: "x", tool_input: {} }), item("t2", 145, "assistant", { kind: "tool_result" })] });
  expect(ids()).toContain("q14 t1 t2 a14");
  following = true;
  await act(async () => listener!.items!({ history: "h", items: page, from_seq: 129, to_seq: 146, has_more: true } as never));
  expect(ids()).toBe(row(page));
});

it("pages back from the rewrite when a known gap precedes the overlap", async () => {
  await import("../../lib/transcript-reconcile");
  await open();
  await until(() => calls.length === 1);
  await answer(newest(1, 2));
  await act(async () => listener!.items!({ ...newest(5), committed_to_seq: 51 } as never));
  await until(() => ids().includes("q5"));
  await act(async () => listener!.items!({ ...newest(5, 6), history: "h2" } as never));
  expect(await older()).toContain("before_seq=50");
  await answer({ ...newest(3, 4), history: "h2" });
  expect(ids()).toContain(names(3, 4, 5, 6));
});

it("keeps earlier turns on an empty refresh with a concurrent push", async () => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(1, 2));
  act(() => { void shown.refresh!(); });
  await push(3);
  await answer({ history: "h", items: [], to_seq: 21, has_more: false });
  expect(ids()).toBe(names(1, 2, 3));
  await until(() => calls.length === 1);
  await fail();
  expect((await savesOnly(ids())).hasMore).toBe(true);
});

it("never saves replaced rows when a second rewrite fails before paint", async () => {
  await open();
  await until(() => calls.length === 1);
  await answer(newest(1, 2));
  await act(async () => {
    listener!.items!({ ...newest(7, 8), history: "h2" } as never);
    listener!.items!({ history: "h3", items: [], from_seq: 1, to_seq: 1 } as never);
    for (let i = 0; i < 30; i++) await Promise.resolve();
    calls.pop()!.reject(new Error("offline"));
  });
  await act(async () => listener!.items!({ history: "h2", items: turns(9), from_seq: 81, to_seq: 91 } as never));
  expect(ids()).toBe(names(7, 8, 9));
  await savesOnly(ids());
});

it.each([0, 1])("records whether the first push starts at the beginning (from %i)", async (from) => {
  await open();
  await until(() => calls.length === 1);
  await answer({ history: "h", items: [], to_seq: 0, has_more: false });
  await act(async () => listener!.items!({ history: "h", items: [item("answer", from + 1)], from_seq: from, to_seq: from + 1 } as never));
  expect((await savesOnly("answer")).hasMore).toBe(from > 0);
  expect(shown.hasMore).toBe(from > 0);
});
