// @vitest-environment jsdom
// Keep missing advice quiet without losing the individual attempt receipts.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: (path: string) => {
      if (path.startsWith("/usage/task-outcomes/detail")) {
        return Promise.resolve({
          usage: {
            todo_id: "t_multi",
            task: {
              todo_id: "t_multi", title: "Multi-attempt task", task_type: "architecture",
              status: "delivered", nature: "real", tokens: { in: 100, out: 200 },
            },
            attempts: [
              {
                attempt_id: "a_1", phase: "initial", started_at: "2026-12-16T02:40:00Z",
                requested: { model: "gemini-4-neon-xhigh", effort: "xhigh" },
                served: { model: null, effort: null, evidence: "none" },
                tokens: { input: 1000, output: 400 },
              },
              {
                attempt_id: "a_2", phase: "upgrade", started_at: "2026-12-16T03:00:00Z",
                requested: { model: "gemini-4-neon-xhigh", effort: "xhigh" },
                served: { model: "agy-neon-medium", effort: "medium", evidence: "header" },
                tokens: { input: 2000, output: 800 },
              },
            ],
            requests: [],
            events: [],
          },
        });
      }
      return Promise.reject(new Error(`unexpected ${path}`));
    },
  };
});

import { TaskDetailBody } from "./TaskDetailDialog";

let root: Root;
let host: HTMLDivElement;

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  globalThis.ResizeObserver ??= class { observe() {} disconnect() {} unobserve() {} } as unknown as typeof ResizeObserver;
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("TaskDetailBody dispatch advice note", () => {
  it("omits unavailable advice and keeps served evidence per attempt", async () => {
    await act(async () => {
      root.render(<TaskDetailBody todoId="t_multi" days={1} />);
    });
    await vi.waitFor(() => expect(host.querySelector("[data-task-detail]")).not.toBeNull());

    expect(host.querySelector("[data-dispatch-advice-note]")).toBeNull();

    // Two attempts remain independently visible: one missing receipt, one verified serve.
    expect(host.querySelectorAll("[data-attempt]")).toHaveLength(2);
    const text = host.textContent ?? "";
    expect(text).toContain("未知（缺服务端回执）");
    expect(text).toContain("agy-neon-medium");
    expect(text).not.toContain("暂无调度建议记录");
    expect(text).not.toContain("仅观察 · 未执行");
  });
});
