// @vitest-environment jsdom
// A recovery notice makes the hub push one changed reply. The update speaks for that reply's line only: rows lost
// before it must still be read from where the chat really is.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { clearMemoryPages } from "../../lib/feed-cache";
import type { ItemsEvent, listenSession } from "../../lib/store";
import type { Item, ItemsPage } from "../../lib/types";

const calls: string[] = [];
type Listener = Parameters<typeof listenSession>[2];
let listener: Listener | undefined;

const row = (seq: number): Item =>
  ({ id: `i${seq}`, seq, role: "assistant", kind: "text", text: `row ${seq}`, ts: "2026-11-06T00:00:00Z" }) as Item;
const interrupted = { ...row(105), kind: "notice", text: "Interrupted" } as Item;

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: vi.fn(async (path: string): Promise<ItemsPage> => {
    calls.push(path);
    const after = /after_seq=(\d+)/.exec(path)?.[1];
    if (after === undefined) return { items: [row(100)], history: "h1", to_seq: 100 } as ItemsPage;
    const rest = [row(101), row(102), row(103), row(104), interrupted].filter((i) => i.seq > Number(after));
    return { items: rest, history: "h1", from_seq: Number(after), to_seq: 106 } as ItemsPage;
  }),
}));
vi.mock("../../lib/store", async (orig) => ({
  ...(await orig<typeof import("../../lib/store")>()),
  send: vi.fn(),
  listenSession: (_mid: string, _sid: string, l: Listener) => {
    listener = l;
    return () => (listener = undefined);
  },
}));

const { resetStalePullsForTests, useTranscript } = await import("./useTranscript");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let shown: Item[] = [];
function Probe() {
  shown = useTranscript("m1", "s1", {}).items;
  return null;
}

let root: Root;
beforeEach(async () => {
  vi.useFakeTimers();
  calls.length = 0;
  root = createRoot(document.createElement("div"));
  act(() => root.render(<Probe />));
  await act(async () => {}); // the first page
  expect(shown.map((i) => i.seq)).toEqual([100]);
});
afterEach(() => {
  act(() => root.unmount());
  clearMemoryPages();
  resetStalePullsForTests();
  vi.useRealTimers();
});

const push = (e: Partial<ItemsEvent>) => act(() => listener!.items!(e as ItemsEvent));
const wait = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
const fills = () => calls.filter((c) => c.includes("after_seq="));
// The frame RefreshPage builds (server/internal/hub/transcripttext/interrupted_reply.go).
const refresh = { history: "h1", from_seq: 104, to_seq: 105, items: [interrupted] };

it("reads rows lost before the changed reply", async () => {
  push(refresh); // 101-104 never came
  await wait(1600);
  expect(fills()).toHaveLength(1);
  expect(fills()[0]).toContain("after_seq=100&");
  expect(shown.map((i) => i.seq)).toEqual([100, 101, 102, 103, 104, 105]);
  expect(shown.at(-1)).toMatchObject({ kind: "notice", text: "Interrupted" });
});

it("does not move a gap fill that is already waiting", async () => {
  push({ history: "h1", from_seq: 103, to_seq: 104, items: [row(104)] }); // 101-103 were lost
  await wait(400);
  push(refresh);
  await wait(1200);
  expect(fills()).toHaveLength(1);
  expect(fills()[0]).toContain("after_seq=100&");
  expect(shown.map((i) => i.seq)).toEqual([100, 101, 102, 103, 104, 105]);
});

it("asks for nothing when the chat already has the reply's line", async () => {
  push({ history: "h1", from_seq: 100, to_seq: 106, items: [row(101), row(102), row(103), row(104), row(105)] });
  push(refresh);
  await wait(1600);
  expect(fills()).toHaveLength(0);
  expect(shown.map((i) => i.seq)).toEqual([100, 101, 102, 103, 104, 105]);
  expect(shown.at(-1)).toMatchObject({ kind: "notice", text: "Interrupted" });
});
