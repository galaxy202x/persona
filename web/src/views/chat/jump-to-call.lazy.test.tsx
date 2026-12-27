// @vitest-environment jsdom
// Programmatic jump-to-call (landOnCall / landOnStepDom) waits for cold WorkGroup detail chunks before burning
// its bounded animation-frame landing budget (ma-review follow-up on #34740).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ToolStep, WorkGroupNode } from "../../lib/work-groups";

const gate = vi.hoisted(() => {
  let release!: () => void;
  const ready = new Promise<void>((resolve) => { release = resolve; });
  return { ready, release, calls: 0 };
});

vi.mock("./ActionRow", async (load) => {
  gate.calls++;
  await gate.ready;
  return load();
});

import { forgetExpanded } from "./expanded";
import { useCallSeeker } from "./jump";
import { landOnCall } from "./jump-to-call";
import { landOnStepDom } from "./plan-step-anchors";
import { WorkGroup, type WorkProps } from "./WorkGroup";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
globalThis.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
} as unknown as typeof ResizeObserver;

const tool = (id: string): ToolStep => ({
  kind: "tool",
  id,
  use: { id, seq: 1, role: "assistant", kind: "tool_use", tool_name: "Bash", tool_use_id: id, tool_input: { command: "echo hi" } },
  result: { id: `${id}-r`, seq: 2, role: "user", kind: "tool_result", tool_use_id: id, text: "hi" },
  images: [],
});
const group: WorkGroupNode = {
  kind: "group",
  id: "cold-jump-group",
  live: false,
  durationMs: 2000,
  children: [{ kind: "step", step: tool("tu-cold") }],
};
const scope = "cold-jump:";
const props: WorkProps = { mid: "m", sid: "s", scope, expandFold: async () => {}, agentStatus: () => "completed" };

function ScrolledGroup() {
  useCallSeeker(scope, [group]);
  return (
    <div data-chat-scroll>
      <button type="button" data-origin>origin</button>
      <WorkGroup g={group} p={props} />
    </div>
  );
}

let host: HTMLDivElement;
let root: Root;

const drain = async (rounds = 8) => {
  for (let i = 0; i < rounds; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  forgetExpanded();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  vi.restoreAllMocks();
  act(() => root.unmount());
  host.remove();
  forgetExpanded();
});

describe("jump-to-call cold detail-chunk readiness (#34740)", () => {
  it("awaits cold WorkGroup detail chunks before counting landing frames in landOnCall and landOnStepDom", async () => {
    const queuedFrames: FrameRequestCallback[] = [];
    vi.spyOn(window, "requestAnimationFrame").mockImplementation((cb) => {
      queuedFrames.push(cb);
      return queuedFrames.length;
    });

    act(() => root.render(<ScrolledGroup />));
    await drain();
    expect(gate.calls).toBe(0);
    expect(host.querySelector('[data-tool-use="tu-cold"]')).toBeNull();

    const scroller = host.querySelector<HTMLElement>("[data-chat-scroll]")!;
    scroller.scrollTo = vi.fn();
    const origin = host.querySelector<HTMLElement>("[data-origin]")!;
    let landedRow: HTMLElement | null = null;

    let callResult: boolean | undefined;
    let domResult: boolean | undefined;
    const callPromise = landOnCall({
      call: "tu-cold",
      scope,
      items: [],
      expand: async () => {},
      current: () => true,
      scroller: () => scroller,
      start: () => {},
      land: (row) => { landedRow = row; },
    }).then((v) => (callResult = v));
    const domPromise = landOnStepDom({ anchor: { call: "tu-cold" }, scope, origin }).then((v) => (domResult = v));

    await drain();
    expect(gate.calls).toBe(1);

    // Pump 50 frames (> landOnCall's 40-frame and landOnStepDom's 20-frame budgets) while ActionRow is still cold:
    // neither jump may exhaust its frame budget or report failure before the detail chunks settle.
    for (let step = 0; step < 50; step++) {
      const batch = queuedFrames.splice(0);
      await act(async () => {
        for (const cb of batch) cb(performance.now());
        await Promise.resolve();
      });
    }
    expect(callResult).toBeUndefined();
    expect(domResult).toBeUndefined();

    // Release the cold chunk and drive animation frames to settle both jumps.
    gate.release();
    await act(async () => { await vi.dynamicImportSettled(); });
    await drain();
    for (let step = 0; step < 6; step++) {
      const batch = queuedFrames.splice(0);
      await act(async () => {
        for (const cb of batch) cb(performance.now());
        await Promise.resolve();
      });
    }

    expect(await callPromise).toBe(true);
    expect(await domPromise).toBe(true);
    expect(landedRow).toBe(host.querySelector('[data-tool-use="tu-cold"]'));
  });
});
