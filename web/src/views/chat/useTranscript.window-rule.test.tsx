// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import type { ItemsEvent, listenSession } from "../../lib/store";
import type { Item } from "../../lib/types";
import { useTranscript, type Transcript } from "./useTranscript";

let listener: Parameters<typeof listenSession>[2];
const row = (id: string, seq: number): Item => ({ id, seq, role: "assistant", kind: "text", text: id });
vi.mock("../../lib/api", async (original) => ({
  ...(await original<typeof import("../../lib/api")>()),
  api: () => Promise.resolve({ items: [row("first", 1)], to_seq: 1, has_more: false }),
}));
vi.mock("../../lib/store", async (original) => ({
  ...(await original<typeof import("../../lib/store")>()),
  listenSession: (_mid: string, _sid: string, next: typeof listener) => { listener = next; return () => {}; },
  send: () => {},
}));
let loads = 0;
vi.mock("../../lib/transcript-reconcile", async (original) => {
  loads++;
  return original();
});
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

// Alone in its file: the rule is loaded once for the page. A page that names no history has not loaded it before.
it("cuts a long followed chat at the next push when the rule for it is still to be loaded", async () => {
  vi.useFakeTimers();
  let shown!: Transcript;
  const isFollowing = () => true;
  function Probe() {
    shown = useTranscript("m", "chat", { isFollowing });
    return null;
  }
  const root = createRoot(document.body.appendChild(document.createElement("div")));
  await act(async () => root.render(<Probe />));
  const push = (rows: Item[], from: number, to: number) => act(() => {
    listener.items!({ type: "items", machine_id: "m", session_id: "chat", items: rows, from_seq: from, to_seq: to } as ItemsEvent);
    vi.advanceTimersByTime(1000); // rows that come close together are drawn together
  });
  push([row("second", 2)], 1, 2);
  await act(async () => { await vi.dynamicImportSettled(); });
  expect(loads).toBe(0); // a short one needs no rule
  push(Array.from({ length: 140 }, (_, at) => row(`long-${at}#${at}`, 3)), 2, 3);
  expect(shown.items).toHaveLength(142);
  await act(async () => { await vi.waitFor(() => expect(loads).toBe(1)); await import("../../lib/transcript-reconcile"); });
  push([row("next", 4)], 3, 4);
  expect(shown.items).toHaveLength(128);
  expect(shown.items.at(-1)?.id).toBe("next");
  act(() => root.unmount());
});
