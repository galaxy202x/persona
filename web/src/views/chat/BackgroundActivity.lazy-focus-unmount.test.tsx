// @vitest-environment jsdom
// A BackgroundActivity focus run still waiting for cold detail chunks must not land after the drawer unmounts.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "../../lib/types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const rowChunk = vi.hoisted(() => ({
  calls: 0,
  gate: null as Promise<void> | null,
  release: () => {},
}));

vi.mock("./ActionRow", async (load) => {
  rowChunk.calls += 1;
  if (rowChunk.gate) await rowChunk.gate;
  return load();
});

const transcript = vi.hoisted(() => ({ items: [] as Item[] }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../../lib/ui-placements-client", () => ({ usePublicUIPlacements: () => undefined }));
vi.mock("../../lib/store", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...actual,
    onHubEvent: (type: string, fn: (msg: Record<string, unknown>) => void) =>
      actual.onHubEvent(type as never, fn as never),
  };
});

import { getState, reset, setPushGrading } from "../../lib/store";
import { resetManagerChoice } from "../../lib/manager-choice";
import BackgroundActivity from "./BackgroundActivity";

const MID = "mac";
const SID = "main-chat";
const at = (s: number) => new Date(Date.parse("2026-11-01T10:00:00Z") + s * 1000).toISOString();
const relayText =
  '<persona-context kind="context" title="来自对话「Release desk」" url="">\n' +
  "这条消息不是用户本人发的，是 Persona 的另一段对话（side-1）用 conversation_send 发来的，第 1 跳（最多 3 跳）。\n" +
  "按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 side-1；只是确认收到就不要回，免得两段对话来回发。\n" +
  "</persona-context>\nThe fictional release checks finished.";
const currentItems: Item[] = [
  { id: "r1#0", seq: 1, ts: at(1), role: "user", kind: "text", text: relayText },
  { id: "a1#0", seq: 2, ts: at(2), role: "assistant", kind: "text", text: "Build 42 passed." },
];
const oneToolSeed: Item[] = [
  { id: "old-r#0", seq: 1, ts: at(1), role: "user", kind: "text", text: relayText },
  { id: "old-tool#0", seq: 2, ts: at(2), role: "assistant", kind: "tool_use", tool_use_id: "t-old", tool_name: "Read", tool_input: { path: "README.md" } },
  { id: "old-res#0", seq: 3, ts: at(3), role: "user", kind: "tool_result", tool_use_id: "t-old", text: "content" },
  { id: "old-a#0", seq: 4, ts: at(4), role: "assistant", kind: "text", text: "Older check finished." },
];

let host: HTMLDivElement;
let root: Root;
let scrolled: Element[];
let origScroll: typeof Element.prototype.scrollIntoView;
let restoreFrames: () => void;
let pumpFrames: (rounds?: number) => Promise<void>;

function installFrames() {
  const pending = new Map<number, FrameRequestCallback>();
  const origRAF = globalThis.requestAnimationFrame;
  const origCancel = globalThis.cancelAnimationFrame;
  let nextId = 1;
  globalThis.requestAnimationFrame = ((cb: FrameRequestCallback) => {
    const id = nextId++;
    pending.set(id, cb);
    return id;
  }) as typeof requestAnimationFrame;
  globalThis.cancelAnimationFrame = ((id: number) => {
    pending.delete(id);
  }) as typeof cancelAnimationFrame;
  const pump = async (rounds = 30) => {
    for (let i = 0; i < rounds; i++) {
      const batch = [...pending.values()];
      pending.clear();
      await act(async () => {
        for (const cb of batch) cb(0);
        await Promise.resolve();
      });
    }
  };
  restoreFrames = () => {
    globalThis.requestAnimationFrame = origRAF;
    globalThis.cancelAnimationFrame = origCancel;
  };
  pumpFrames = pump;
}

// Wait for the cold chunk to actually start before unmounting; the dynamic import can lag a tick under load.
async function waitForChunkStarted() {
  // The landing run starts the chunks on its first frame; pump it, then wait for the mocked factory under load.
  await pumpFrames(1);
  for (let i = 0; i < 100 && rowChunk.calls === 0; i += 1) {
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
  }
  expect(rowChunk.calls).toBe(1);
}

beforeEach(() => {
  rowChunk.calls = 0;
  rowChunk.gate = null;
  rowChunk.release = () => {};
  reset();
  resetManagerChoice();
  setPushGrading(true);
  getState().assistant = {
    machine_id: MID,
    main: SID,
    conversations: [{ machine_id: MID, session_id: SID, status: "done", state: "idle", assistant: true }],
    main_background_to_notifications: true,
  } as never;
  getState().sessions[MID] = [{ machine_id: MID, session_id: SID, status: "done", state: "idle" }] as never;
  transcript.items = currentItems;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  scrolled = [];
  origScroll = Element.prototype.scrollIntoView;
  Element.prototype.scrollIntoView = function (this: Element) {
    scrolled.push(this);
  };
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }))));
});

afterEach(async () => {
  restoreFrames?.();
  await act(async () => root.unmount());
  host.remove();
  Element.prototype.scrollIntoView = origScroll;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("BackgroundActivity focus cancellation on unmount (#43969)", () => {
  it("drops the pending focus when the drawer unmounts before the chunk resolves", async () => {
    installFrames();
    let releaseChunk!: () => void;
    rowChunk.gate = new Promise<void>((resolve) => {
      releaseChunk = resolve;
    });

    await act(async () => {
      root.render(
        <BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} seedItems={oneToolSeed} focusTarget={{ itemId: "old-tool#0", nonce: 30 }} />,
      );
    });
    await waitForChunkStarted();

    await act(async () => root.unmount());
    releaseChunk();
    await act(async () => { await vi.dynamicImportSettled(); });
    await pumpFrames(10);

    expect(scrolled.filter((el) => el.closest("[data-background-activity]"))).toHaveLength(0);
  });
});
