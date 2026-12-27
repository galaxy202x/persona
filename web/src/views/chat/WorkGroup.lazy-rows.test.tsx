// @vitest-environment jsdom
// ActionRow stays out of the first screen while work summaries are collapsed (super rule 2, #34740),
// preloads on pointer/focus intent over the summary header, and renders on demand when expanded.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ToolStep, WorkGroupNode } from "../../lib/work-groups";

const fetched = vi.hoisted(() => ({ actionRow: 0 }));
vi.mock("./ActionRow", async (load) => {
  fetched.actionRow++;
  return load();
});

import { forgetExpanded } from "./expanded";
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
  id: "lazy-work",
  live: false,
  durationMs: 2000,
  children: [{ kind: "step", step: tool("tu-1") }],
};
const props: WorkProps = { mid: "m", sid: "s", scope: "lazy:", expandFold: async () => {}, agentStatus: () => "completed" };

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  forgetExpanded();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  forgetExpanded();
});

describe("WorkGroup on-demand ActionRow loading (#34740)", () => {
  it("keeps ActionRow unloaded while collapsed, preloads on header intent, and renders rows on expand", async () => {
    act(() => root.render(<WorkGroup g={group} p={props} />));
    await flush();
    const header = host.querySelector<HTMLButtonElement>("[data-work-group] > button")!;
    expect(header.getAttribute("aria-expanded")).toBe("false");
    expect(fetched.actionRow).toBe(0);

    // Reaching the summary header preloads ActionRow before click.
    act(() => header.focus());
    await flush();
    expect(fetched.actionRow).toBe(1);

    // Expanding draws the row immediately and keeps aria-expanded stable.
    act(() => header.click());
    await flush();
    expect(header.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector('[data-tool-use="tu-1"]')).not.toBeNull();
    expect(fetched.actionRow).toBe(1);
  });
});
