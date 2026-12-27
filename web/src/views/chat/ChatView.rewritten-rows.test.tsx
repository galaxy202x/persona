// @vitest-environment jsdom
// The rows of a chat are rewritten without a rewind: a turn is recorded under other ids, or the newest page replaces the
// loaded ones after a lost connection. The hub still has every card, so each stays, and what needs the user is still counted.
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { FeedItem } from "../../lib/feed";
import type { Item, Session } from "../../lib/types";
import type { Transcript } from "./useTranscript";

const shown = vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
  return { transcript: {} as Transcript, listeners: new Set<() => void>() };
});
vi.mock("./useTranscript", async () => {
  const { useSyncExternalStore } = await import("react");
  return { useTranscript: () => useSyncExternalStore((changed) => { shown.listeners.add(changed); return () => shown.listeners.delete(changed); }, () => shown.transcript) };
});
vi.mock("../../lib/panel", async (orig) => ({ ...(await orig<typeof import("../../lib/panel")>()), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const { ChatView } = await import("../shell/chat/ChatView");
const { useMainWaiting } = await import("../assistant/use-main-waiting");
const { getFeedState, receiveFeedItems } = await import("../../lib/feed");
const { reset, upsertSession } = await import("../../lib/store");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = (second: number) => new Date(Date.UTC(2026, 10, 1, 8, 0, second)).toISOString();
const row = (id: string, seq: number, role: "user" | "assistant" = "assistant") => ({ id, seq, role, kind: "text", text: id, ts: at(seq) }) as Item;
let hub: FeedItem[] = [];

beforeEach(() => {
  vi.useFakeTimers({ now: Date.parse(at(3_000)) });
  // a read of the feed gives what is in `hub`
  vi.stubGlobal("fetch", vi.fn(async (input: string) => {
    const url = new URL(input, "http://localhost"), since = url.searchParams.get("since");
    const body = JSON.stringify(url.pathname.endsWith("/feed") ? { items: hub.filter((card) => !since || card.at > since), watermark: hub.at(-1)?.at ?? at(0), next_cursor: "" } : {});
    return { ok: true, status: 200, headers: new Headers(), text: async () => body, json: async () => JSON.parse(body) };
  }));
});
afterEach(() => { shown.listeners.clear(); reset(); vi.useRealTimers(); vi.unstubAllGlobals(); });

/** A chat with a task card and a reply that waits to be sent, neither of which names a row (few cards do). */
async function open(sid: string, items: Item[]) {
  hub = [
    { id: "task", conversation: sid, at: at(1), kind: "task", ref: "todo_1", body: { title: "Work" }, causal_seq: 1, causal_epoch: 1 },
    { id: "draft", conversation: sid, at: at(2), kind: "message", ref: "inbox-1", body: { draft: "Shall we?" }, causal_seq: 2, causal_epoch: 1 },
  ];
  receiveFeedItems(hub);
  upsertSession({ machine_id: "m", session_id: sid, title: "Persona", status: "idle", state: "idle", assistant: true } as Session);
  let needsYou = -1;
  const Sidebar = () => { needsYou = useMainWaiting({ machine_id: "m", session_id: sid } as Session).count; return null; };
  const show = (rows: Item[], history: string, replaceEpoch: number) => act(async () => {
    shown.transcript = { items: rows, history, replaceEpoch, loading: false, firstRead: true, error: "", hasMore: false, loadingEarlier: false, streaming: "",
      streamEnded: false, notLive: false, loadEarlier: async () => undefined, expandFold: async () => true, reload: () => {} };
    shown.listeners.forEach((changed) => changed());
    await vi.advanceTimersByTimeAsync(3_000);
  });
  await show(items, "h0", 0);
  const root = createRoot(document.createElement("div"));
  await act(async () => { root.render(<><ChatView mid="m" sid={sid} assistant /><Sidebar /></>); await vi.advanceTimersByTimeAsync(500); });
  const page = () => [(getFeedState().feeds[sid] ?? []).map((card) => card.id), needsYou];
  expect(page()).toEqual([["task", "draft"], 1]);
  hub = []; // nothing changes on the hub from here on, and a real one sends again only what did: the page has to keep its cards
  return { show, page, close: () => act(() => root.unmount()) };
}

it("keeps the cards when turns are recorded under other ids, however many rows that adds up to", async () => {
  const rows: Item[] = [], chat = await open("recorded-anew", rows);
  for (let turn = 1; turn <= 6; turn++) {
    const steps = (name: string) => [row(`question-${turn}`, turn * 200, "user"), ...Array.from({ length: 100 }, (_, i) => row(`${name}-${turn}-${i}`, turn * 200 + 1 + i))];
    await chat.show([...rows, ...steps("live")], `h${turn - 1}`, turn - 1);
    rows.push(...steps("recorded"));
    await chat.show([...rows], `h${turn}`, turn);
  }
  expect(chat.page()).toEqual([["task", "draft"], 1]);
  chat.close();
});

it("keeps the cards when the newest page replaces many loaded rows after a lost connection", async () => {
  const rows = Array.from({ length: 700 }, (_, i) => row(`row-${i}`, i + 1, i % 2 ? "assistant" : "user")), chat = await open("newest-page", rows);
  await chat.show(rows.slice(-100), "h0", 1);
  expect(chat.page()).toEqual([["task", "draft"], 1]);
  chat.close();
});
