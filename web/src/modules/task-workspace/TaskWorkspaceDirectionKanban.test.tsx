// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { taskID, taskManagerID, type TaskSummary } from "../../features/tasks";
import { credentialOwner } from "../../lib/api";
import { conversationID, todoID } from "../../lib/ids-wire";
import type { TodoBoardProjection } from "../../lib/todo-board-wire";
import { TaskWorkspaceDirectionKanban } from "./TaskWorkspaceDirectionKanban";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

async function flush() {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

function setInput(el: HTMLInputElement, value: string) {
  const desc = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!;
  desc.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

function makeDropEvent(taskId: string) {
  const ev = new Event("drop", { bubbles: true, cancelable: true }) as Event & {
    dataTransfer: { getData: (mime: string) => string };
  };
  Object.defineProperty(ev, "dataTransfer", {
    value: {
      getData: (mime: string) => (mime === "application/x-persona-task-id" ? taskId : ""),
    },
  });
  return ev;
}

function makeBoard(taskIds: { id: string; dir: string }[]): TodoBoardProjection {
  const dirGroupsMap = new Map<string, string[]>();
  for (const { id, dir } of taskIds) {
    const list = dirGroupsMap.get(dir) ?? [];
    list.push(id);
    dirGroupsMap.set(dir, list);
  }
  return {
    status_groups: [
      {
        key: "in_progress",
        total_count: taskIds.length,
        visible_count: taskIds.length,
        entries: taskIds.map(({ id }) => ({ todo_id: todoID(id) })),
      },
    ],
    direction_groups: [
      {
        direction_id: conversationID("dir_a"),
        label: "Direction A",
        counts: { needs_you: 0, in_progress: (dirGroupsMap.get("dir_a") ?? []).length, pending_review: 0, waiting: 0, done: 0, total: (dirGroupsMap.get("dir_a") ?? []).length },
        todo_ids: (dirGroupsMap.get("dir_a") ?? []).map(todoID),
      },
      {
        direction_id: conversationID("dir_b"),
        label: "Direction B",
        counts: { needs_you: 0, in_progress: (dirGroupsMap.get("dir_b") ?? []).length, pending_review: 0, waiting: 0, done: 0, total: (dirGroupsMap.get("dir_b") ?? []).length },
        todo_ids: (dirGroupsMap.get("dir_b") ?? []).map(todoID),
      },
      {
        direction_id: conversationID("dir_c"),
        label: "Direction C",
        counts: { needs_you: 0, in_progress: (dirGroupsMap.get("dir_c") ?? []).length, pending_review: 0, waiting: 0, done: 0, total: (dirGroupsMap.get("dir_c") ?? []).length },
        todo_ids: (dirGroupsMap.get("dir_c") ?? []).map(todoID),
      },
    ],
    project_groups: [],
    pending_decisions: [],
    sidebar_tree: [],
    counts: {
      needs_you: 0,
      can_wait: 0,
      in_progress: taskIds.length,
      pending_review: 0,
      waiting: 0,
      todo: 0,
      someday: 0,
      done: 0,
      cancelled: 0,
      open_total: taskIds.length,
    },
  };
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => {
    root.unmount();
  });
  host.remove();
  vi.restoreAllMocks();
});

describe("TaskWorkspaceDirectionKanban fencing and double-submit guards", () => {
  it("prevents duplicate inline quick-add task creation on rapid double-Enter before re-render", async () => {
    const req = deferred<Response>();
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(() => req.promise);
    const owner = credentialOwner();
    const board = makeBoard([{ id: "t1", dir: "dir_a" }]);
    const taskById = new Map<string, TaskSummary>([
      ["t1", { id: taskID("t1"), manager: taskManagerID("mgr-a"), title: "Task 1" as never, phase: "working", updated_at: "2026-12-01T10:00:00Z" }],
    ]);

    await act(async () => {
      root.render(
        <TaskWorkspaceDirectionKanban
          manager="mgr-a"
          owner={owner}
          canWrite
          showEmptyDirections
          board={board}
          taskById={taskById}
          hydratedTitles={{}}
          directionByTask={new Map([["t1", { id: "dir_a", label: "Direction A" }]])}
          directionOptions={[
            { id: "dir_a", label: "Direction A", count: 1 },
            { id: "dir_b", label: "Direction B", count: 0 },
          ]}
          resolveTitle={(x) => x}
          onSelectDirection={vi.fn()}
          onSelectTask={vi.fn()}
          onRefresh={vi.fn()}
        />,
      );
    });

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-add-btn-dir_a"]')!.click();
    });
    const input = host.querySelector<HTMLInputElement>('[data-testid="tw-kanban-quick-input-dir_a"]')!;
    await act(async () => {
      setInput(input, "Ship kanban guard");
    });

    await act(async () => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });

    expect(fetchSpy).toHaveBeenCalledTimes(1);
    req.resolve(jsonResponse({ task: { id: "t_new", title: "Ship kanban guard", manager: "mgr-a", updated_at: "2026-12-01T11:00:00Z" } }));
    await flush();
  });

  it("drops stale inline quick-add completion after switching managers and does not leak cards into the new manager", async () => {
    const createReq = deferred<Response>();
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation((url) => {
      if (String(url).includes("/reorganize")) {
        return Promise.resolve(jsonResponse({ updated: [{ id: "t_from_a", direction_id: "dir_a" }], transferred_ids: [] }));
      }
      return createReq.promise;
    });
    const onRefresh = vi.fn();
    const owner = credentialOwner();

    const renderForManager = (mgr: string, taskId: string, title: string) =>
      act(() => {
        root.render(
          <TaskWorkspaceDirectionKanban
            manager={mgr}
            owner={owner}
            canWrite
            showEmptyDirections
            board={makeBoard([{ id: taskId, dir: "dir_a" }])}
            taskById={new Map([[taskId, { id: taskID(taskId), manager: taskManagerID(mgr), title: title as never, phase: "working", updated_at: "2026-12-01T10:00:00Z" }]])}
            hydratedTitles={{}}
            directionByTask={new Map([[taskId, { id: "dir_a", label: "Direction A" }]])}
            directionOptions={[{ id: "dir_a", label: "Direction A", count: 1 }]}
            resolveTitle={(x) => x}
            onSelectDirection={vi.fn()}
            onSelectTask={vi.fn()}
            onRefresh={onRefresh}
          />,
        );
      });

    await renderForManager("mgr-a", "t_a", "Task A");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-add-btn-dir_a"]')!.click();
    });
    const inputA = host.querySelector<HTMLInputElement>('[data-testid="tw-kanban-quick-input-dir_a"]')!;
    await act(async () => {
      setInput(inputA, "Created on Manager A");
    });
    await act(async () => {
      inputA.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    expect(fetchSpy).toHaveBeenCalledTimes(1);

    // Switch to Manager B before Manager A's createTask settles.
    await renderForManager("mgr-b", "t_b", "Task B");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-add-btn-dir_a"]')!.click();
    });
    const inputB = host.querySelector<HTMLInputElement>('[data-testid="tw-kanban-quick-input-dir_a"]')!;
    expect(inputB.disabled).toBe(false);
    await act(async () => {
      setInput(inputB, "Draft on Manager B");
    });

    createReq.resolve(jsonResponse({ task: { id: "t_from_a", title: "Created on Manager A", manager: "mgr-a", updated_at: "2026-12-01T11:00:00Z" } }));
    await flush();

    // Manager A's card must not appear in Manager B's board, and Manager B's draft must stay intact.
    expect(host.querySelector('[data-task-id="t_from_a"]')).toBeNull();
    expect(inputB.value).toBe("Draft on Manager B");
    expect(onRefresh).not.toHaveBeenCalled();
  });

  it("drops stale move completion across manager switches and prevents overlapping move rollback from clobbering newer drops", async () => {
    const move1 = deferred<Response>();
    const move2 = deferred<Response>();
    const calls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((_url, init) => {
      const body = typeof init?.body === "string" ? init.body : "";
      calls.push(body);
      if (calls.length === 1) return move1.promise;
      return move2.promise;
    });
    const onRefresh = vi.fn();
    const owner = credentialOwner();

    const renderBoard = (mgr: string) =>
      act(() => {
        root.render(
          <TaskWorkspaceDirectionKanban
            manager={mgr}
            owner={owner}
            canWrite
            showEmptyDirections
            board={makeBoard([{ id: "t1", dir: "dir_a" }])}
            taskById={new Map([["t1", { id: taskID("t1"), manager: taskManagerID(mgr), title: "Task 1" as never, phase: "working", updated_at: "2026-12-01T10:00:00Z" }]])}
            hydratedTitles={{}}
            directionByTask={new Map([["t1", { id: "dir_a", label: "Direction A" }]])}
            directionOptions={[
              { id: "dir_a", label: "Direction A", count: 1 },
              { id: "dir_b", label: "Direction B", count: 0 },
              { id: "dir_c", label: "Direction C", count: 0 },
            ]}
            resolveTitle={(x) => x}
            onSelectDirection={vi.fn()}
            onSelectTask={vi.fn()}
            onRefresh={onRefresh}
          />,
        );
      });

    await renderBoard("mgr-a");
    const colB = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-direction-id="dir_b"]')!;
    const colC = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-direction-id="dir_c"]')!;

    // Duplicate drop onto Direction B before React re-renders should only fire one reorganize call.
    await act(async () => {
      colB.dispatchEvent(makeDropEvent("t1"));
      colB.dispatchEvent(makeDropEvent("t1"));
    });
    expect(calls).toHaveLength(1);

    // Move same task to Direction C while move 1 (to B) is still in flight.
    await act(async () => {
      colC.dispatchEvent(makeDropEvent("t1"));
    });
    expect(calls).toHaveLength(2);

    // Move 2 (to C) succeeds first.
    move2.resolve(jsonResponse({ updated: [{ id: "t1", direction_id: "dir_c" }], transferred_ids: [] }));
    await flush();
    expect(host.querySelector('[data-task-id="t1"]')?.getAttribute("data-direction-id")).toBe("dir_c");
    expect(onRefresh).toHaveBeenCalledTimes(1);

    // Move 1 (stale move to B) fails late: must NOT roll t1 back to dir_a!
    move1.resolve(jsonResponse({ error: "stale conflict" }, 409));
    await flush();
    expect(host.querySelector('[data-task-id="t1"]')?.getAttribute("data-direction-id")).toBe("dir_c");

    // Now test cross-manager fencing on an in-flight move.
    const crossMgrMove = deferred<Response>();
    vi.spyOn(globalThis, "fetch").mockImplementation(() => crossMgrMove.promise);
    onRefresh.mockClear();

    const colBAgain = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-direction-id="dir_b"]')!;
    await act(async () => {
      colBAgain.dispatchEvent(makeDropEvent("t1"));
    });

    // Switch to Manager B before mgr-a's move settles.
    await renderBoard("mgr-b");
    crossMgrMove.resolve(jsonResponse({ updated: [{ id: "t1", direction_id: "dir_b" }], transferred_ids: [] }));
    await flush();

    // Manager B's t1 must remain in dir_a and onRefresh must not be invoked by mgr-a's late response.
    expect(host.querySelector('[data-task-id="t1"]')?.getAttribute("data-direction-id")).toBe("dir_a");
    expect(onRefresh).not.toHaveBeenCalled();
  });
});
