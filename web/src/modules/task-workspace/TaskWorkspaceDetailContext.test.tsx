// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clearTaskCache, taskID, taskManagerID, type TaskDetailsResponse } from "../../features/tasks";
import { reset } from "../../lib/store";
import { clearWorkspaceCache } from "./api";
import { TaskWorkspaceDetailContext } from "./TaskWorkspaceDetailContext";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function json(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

const flush = async () => {
  for (let i = 0; i < 10; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function setInputValue(el: HTMLInputElement, value: string) {
  const desc = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!;
  desc.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

const makeDetail = (id: string, title: string): TaskDetailsResponse => ({
  task: {
    id: taskID(id),
    manager: taskManagerID("team-mgr"),
    title: title as never,
    notes: "",
    phase: "working",
    created_at: "2026-12-01T08:00:00Z",
    updated_at: "2026-12-01T11:00:00Z",
    done_at: null,
    quiet: false,
    agents: [],
  },
  criteria: [],
  rounds: [],
  decisions: [],
  links: [],
  gates: [],
});

const EMPTY_BOARD = {
  status_groups: [],
  direction_groups: [],
  project_groups: [],
  pending_decisions: [],
  sidebar_tree: [],
  counts: {
    needs_you: 0,
    can_wait: 0,
    in_progress: 0,
    pending_review: 0,
    waiting: 0,
    todo: 0,
    someday: 0,
    done: 0,
    cancelled: 0,
    open_total: 0,
  },
};

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  clearTaskCache();
  clearWorkspaceCache();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  clearTaskCache();
  clearWorkspaceCache();
  vi.unstubAllGlobals();
});

describe("TaskWorkspaceDetailContext quick-add concurrency", () => {
  it("prevents duplicate subtask creation on rapid double-Enter before re-render", async () => {
    let createCalls = 0;
    let resolveCreate!: (res: Response) => void;

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(EMPTY_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") return json({ directions: [] });
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_a") {
          return json({ task_id: "todo_a", part_of: "", children: [], child_items: [] });
        }
        if (url.pathname === "/api/v1/tasks" && init?.method === "POST") {
          createCalls++;
          return new Promise<Response>((resolve) => {
            resolveCreate = resolve;
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_sub_1" && init?.method === "PUT") {
          return json({ task_id: "todo_sub_1", part_of: "todo_a" });
        }
        return json({});
      }),
    );

    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_a"
          manager="team-mgr"
          detail={makeDetail("todo_a", "Task A")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-subtask-quick-add-trigger"]')!.click());
    const input = host.querySelector<HTMLInputElement>('[data-testid="tw-subtask-quick-add-input"]')!;
    act(() => setInputValue(input, "Write docs"));

    act(() => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await flush();

    expect(createCalls).toBe(1);

    resolveCreate(
      new Response(
        JSON.stringify({
          task: {
            id: "todo_sub_1",
            manager: "team-mgr",
            title: "Write docs",
            updated_at: "2026-12-01T12:00:00Z",
          },
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      ),
    );
    await flush();
  });

  it("does not leak previous task's quick-add completion or busy state when switching tasks", async () => {
    let resolveCreateA!: (res: Response) => void;

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(EMPTY_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") return json({ directions: [] });
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_a") {
          return json({
            task_id: "todo_a",
            part_of: "",
            children: ["todo_a_existing"],
            child_items: [{ id: "todo_a_existing", manager: "team-mgr", title: "A existing", phase: "working" }],
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_b") {
          return json({
            task_id: "todo_b",
            part_of: "",
            children: ["todo_b_existing"],
            child_items: [{ id: "todo_b_existing", manager: "team-mgr", title: "B existing", phase: "working" }],
          });
        }
        if (url.pathname === "/api/v1/tasks" && init?.method === "POST") {
          return new Promise<Response>((resolve) => {
            resolveCreateA = resolve;
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_a_new" && init?.method === "PUT") {
          return json({ task_id: "todo_a_new", part_of: "todo_a" });
        }
        return json({});
      }),
    );

    const onMutated = vi.fn();
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_a"
          manager="team-mgr"
          detail={makeDetail("todo_a", "Task A")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={onMutated}
        />,
      ),
    );
    await flush();

    // Start quick-add on Task A (stays pending).
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-subtask-quick-add-trigger"]')!.click());
    const inputA = host.querySelector<HTMLInputElement>('[data-testid="tw-subtask-quick-add-input"]')!;
    act(() => setInputValue(inputA, "Subtask for A"));
    act(() => {
      inputA.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await flush();

    // Switch to Task B while Task A's quick-add is still in flight.
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_b"
          manager="team-mgr"
          detail={makeDetail("todo_b", "Task B")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={onMutated}
        />,
      ),
    );
    await flush();

    // Task B's quick-add must not be stuck busy from Task A.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-subtask-quick-add-trigger"]')!.click());
    const inputB = host.querySelector<HTMLInputElement>('[data-testid="tw-subtask-quick-add-input"]')!;
    expect(inputB.disabled).toBe(false);
    act(() => setInputValue(inputB, "Draft for B"));

    // Resolve Task A's create + parent link.
    resolveCreateA(
      new Response(
        JSON.stringify({
          task: {
            id: "todo_a_new",
            manager: "team-mgr",
            title: "Subtask for A",
            updated_at: "2026-12-01T12:00:00Z",
          },
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      ),
    );
    await flush();

    // Task B's subtasks and draft input must remain intact.
    const subtaskIds = [...host.querySelectorAll('[data-testid="tw-detail-subtask-row"]')].map((el) =>
      el.getAttribute("data-subtask-id"),
    );
    expect(subtaskIds).toEqual(["todo_b_existing"]);
    expect(host.querySelector<HTMLInputElement>('[data-testid="tw-subtask-quick-add-input"]')?.value).toBe(
      "Draft for B",
    );
  });

  it("aborts and ignores the background hierarchy refresh when switching tasks after quick-add settles", async () => {
    let hierarchyACalls = 0;
    let resolveBgRefreshA!: (res: Response) => void;
    let bgRefreshSignal: AbortSignal | undefined;

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(EMPTY_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") return json({ directions: [] });
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_a") {
          hierarchyACalls++;
          if (hierarchyACalls === 1) {
            return json({ task_id: "todo_a", part_of: "", children: [], child_items: [] });
          }
          bgRefreshSignal = init?.signal ?? undefined;
          return new Promise<Response>((resolve) => {
            resolveBgRefreshA = resolve;
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_b") {
          return json({
            task_id: "todo_b",
            part_of: "",
            children: ["todo_b_only"],
            child_items: [{ id: "todo_b_only", manager: "team-mgr", title: "B only", phase: "working" }],
          });
        }
        if (url.pathname === "/api/v1/tasks" && init?.method === "POST") {
          return json({
            task: {
              id: "todo_a_sub",
              manager: "team-mgr",
              title: "A sub",
              updated_at: "2026-12-01T12:00:00Z",
            },
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_a_sub" && init?.method === "PUT") {
          return json({ task_id: "todo_a_sub", part_of: "todo_a" });
        }
        return json({});
      }),
    );

    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_a"
          manager="team-mgr"
          detail={makeDetail("todo_a", "Task A")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();

    // Complete quick-add on Task A; its background hierarchy refresh stays pending.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-subtask-quick-add-trigger"]')!.click());
    const inputA = host.querySelector<HTMLInputElement>('[data-testid="tw-subtask-quick-add-input"]')!;
    act(() => setInputValue(inputA, "A sub"));
    act(() => {
      inputA.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await flush();
    expect(hierarchyACalls).toBe(2);

    // Switch to Task B while Task A's background hierarchy refresh is still in flight.
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_b"
          manager="team-mgr"
          detail={makeDetail("todo_b", "Task B")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();
    expect(bgRefreshSignal?.aborted).toBe(true);

    // Even if Task A's background refresh resolves anyway, it must not overwrite Task B's hierarchy.
    resolveBgRefreshA(
      new Response(
        JSON.stringify({
          task_id: "todo_a",
          part_of: "",
          children: ["todo_a_sub"],
          child_items: [{ id: "todo_a_sub", manager: "team-mgr", title: "A sub", phase: "idle" }],
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      ),
    );
    await flush();

    const subtaskIds = [...host.querySelectorAll('[data-testid="tw-detail-subtask-row"]')].map((el) =>
      el.getAttribute("data-subtask-id"),
    );
    expect(subtaskIds).toEqual(["todo_b_only"]);
  });
});
