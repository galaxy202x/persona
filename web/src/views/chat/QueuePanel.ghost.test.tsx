// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi, beforeEach, afterEach } from "vitest";
import type { Session } from "../../lib/types";
import type { QueueCandidate, QueueSnapshot } from "./queue-entries";
import { QueuePanel } from "../shell/chat/QueuePanel";
import type { QueuePanelProps } from "../shell/chat/QueuePanel";
import { ApiError } from "../../lib/api";

(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const session = (queued: string[]): Session =>
  ({ machine_id: "h", session_id: "s", agent: "claude", state: "working", cwd: "/x", queued }) as Session;
const pend: QueueCandidate[] = [
  { id: "one", raw: "SS", before: [] },
  { id: "two", raw: "SS", before: ["SS"] },
];

beforeEach(() => { vi.useFakeTimers(); });
afterEach(() => { vi.useRealTimers(); });

function setup() {
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  const memory: { current: QueueSnapshot | undefined } = { current: undefined };
  let currentPending = pend;
  const removed = vi.fn((ids: string[]) => { currentPending = currentPending.filter((p) => !ids.includes(p.id)); });
  let serverQueue: string[] = [];
  const editQueue = vi.fn(async () => ({ queue: serverQueue }));
  const render = async (queued: string[], pending?: QueueCandidate[]) => {
    serverQueue = queued;
    const list = pending ?? currentPending;
    await act(async () => {
      const props: QueuePanelProps = {
        session: session(queued),
        draftKey: "d",
        canEdit: true,
        pending: list,
        optimistic: [],
        memory,
        onEditQueue: editQueue,
        onQueueRemoved: removed,
        onNotify: vi.fn(),
      };
      root.render(<QueuePanel {...props} />);
    });
  };
  const clickDelete = (i: number) =>
    act(() => {
      const btn = host.querySelectorAll("[data-queue-row]")[i]?.querySelector<HTMLElement>("[data-queue-delete]");
      btn?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
  const flush = async () => act(async () => {
    await vi.advanceTimersByTimeAsync(5000);
    for (let i = 0; i < 10; i++) await Promise.resolve();
  });
  const rows = () => [...host.querySelectorAll("[data-queue-row]")];
  return { host, root, render, clickDelete, flush, rows, removed, editQueue, pending: () => currentPending };
}

it("discards the real surviving id when the old queue snapshot arrives after the first delete", async () => {
  const t = setup();
  await t.render(["SS", "SS"]);
  t.clickDelete(1); // delete the second identical row ("two")
  await t.flush();
  expect(t.removed).toHaveBeenCalledExactlyOnceWith(["two"]);
  const afterFirst = t.pending().filter((p) => p.id !== "two");
  await t.render(["SS"], afterFirst); // the edit push
  await t.render(["SS", "SS"], afterFirst); // late copy: may briefly show an extra placeholder row
  expect(t.rows()).toHaveLength(2);
  // The authoritative kept shape returns and restores the surviving row's real id.
  await t.render(["SS"], afterFirst);
  t.clickDelete(0); // delete the surviving "one"
  await t.flush();
  expect(t.removed.mock.calls.map((c) => c[0])).toEqual([["two"], ["one"]]);
  await t.render([], []); // the empty queue push after the second delete
  expect(t.rows()).toHaveLength(0);
  t.root.unmount();
  t.host.remove();
});

it("does not discard the local message when the delete is refused with queue_changed", async () => {
  const t = setup();
  t.editQueue.mockRejectedValueOnce(new ApiError(409, "queue_changed", { code: "queue_changed" }));
  await t.render(["SS", "SS"]);
  t.clickDelete(1);
  await t.flush();
  expect(t.removed).not.toHaveBeenCalled();
  expect(t.rows()).toHaveLength(2);
  t.root.unmount();
  t.host.remove();
});

it("retires only the taken id when the server already handed off the second copy", async () => {
  const t = setup();
  t.editQueue.mockRejectedValueOnce(new ApiError(409, "taken", { code: "queue_taken" }));
  await t.render(["SS", "SS"]);
  t.clickDelete(1);
  await t.flush();
  expect(t.removed).toHaveBeenCalledExactlyOnceWith(["two"]);
  expect(t.pending().map((row) => row.id)).toEqual(["one"]);
  t.root.unmount();
  t.host.remove();
});
