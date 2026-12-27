// @vitest-environment jsdom
// Cold WorkGroup detail chunks delay the exact-row focus in BackgroundActivity; the landing must wait for them and
// must not let a superseded target land after a switch (#43969 ma-review P2).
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
  { id: "a1#0", seq: 2, ts: at(2), role: "assistant", kind: "text", text: "Build 42 passed every fictional check." },
];
const twoToolSeed: Item[] = [
  { id: "old-r#0", seq: 1, ts: at(1), role: "user", kind: "text", text: relayText },
  { id: "old-tool#0", seq: 2, ts: at(2), role: "assistant", kind: "tool_use", tool_use_id: "t-old", tool_name: "Read", tool_input: { path: "README.md" } },
  { id: "old-res#0", seq: 3, ts: at(3), role: "user", kind: "tool_result", tool_use_id: "t-old", text: "content" },
  { id: "other-tool#0", seq: 4, ts: at(4), role: "assistant", kind: "tool_use", tool_use_id: "t-other", tool_name: "Bash", tool_input: { command: "echo hi" } },
  { id: "other-res#0", seq: 5, ts: at(5), role: "user", kind: "tool_result", tool_use_id: "t-other", text: "hi" },
  { id: "old-a#0", seq: 6, ts: at(6), role: "assistant", kind: "text", text: "Older check finished." },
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

// The detail chunk starts from the row mount / the first landing frame; under a busy worker the dynamic import can
// reach its mocked factory a tick later than one setTimeout, so wait for it bounded rather than assuming it flushed.
async function waitForChunkStarted() {
  // The landing run starts the chunks on its first frame; pump it, then wait for the mocked factory under load.
  await pumpFrames(1);
  for (let i = 0; i < 100 && rowChunk.calls === 0; i += 1) {
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
  }
  expect(rowChunk.calls).toBe(1);
}

function configureStore() {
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
}

async function renderFocus(seed: Item[], itemId: string, nonce: number) {
  transcript.items = currentItems;
  await act(async () => {
    root.render(
      <BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} seedItems={seed} focusTarget={{ itemId, nonce }} />,
    );
  });
}

beforeEach(() => {
  rowChunk.calls = 0;
  rowChunk.gate = null;
  rowChunk.release = () => {};
  configureStore();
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

describe("BackgroundActivity cold work-detail chunk focus (#43969)", () => {
  it("waits for the chunk and a target switch lands only on the latest exact tool row", async () => {
    installFrames();
    let releaseChunk!: () => void;
    rowChunk.gate = new Promise<void>((resolve) => {
      releaseChunk = resolve;
    });

    // First request targets the other tool while its chunk is still cold.
    await renderFocus(twoToolSeed, "other-tool#0", 20);
    await waitForChunkStarted();
    expect(document.querySelector('[data-items~="other-tool#0"]')).toBeNull();

    // A new request for old-tool#0 supersedes the first before the chunk settles.
    await renderFocus(twoToolSeed, "old-tool#0", 21);
    // Pump frames while cold: the old one-frame read falls back to the round; the fixed read waits for the chunk.
    await pumpFrames(3);

    releaseChunk();
    await act(async () => { await vi.dynamicImportSettled(); });
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    await pumpFrames(10);

    const oldRow = document.querySelector<HTMLElement>('[data-items~="old-tool#0"]');
    expect(oldRow).not.toBeNull();
    const focusScrolls = scrolled.filter((el) => el.closest("[data-background-activity]"));
    expect(focusScrolls).toHaveLength(1);
    expect(focusScrolls[0]).toBe(oldRow);
    expect(focusScrolls[0]?.getAttribute("data-tool-use")).toBe("t-old");
    expect(scrolled.some((el) => el.getAttribute("data-tool-use") === "t-other")).toBe(false);
  });
});
