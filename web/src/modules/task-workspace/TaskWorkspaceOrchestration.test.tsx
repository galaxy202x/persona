// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { taskID, taskManagerID, type TaskDetailsResponse } from "../../features/tasks";
import { credentialOwner } from "../../lib/api";
import { TaskWorkspaceOrchestration } from "./TaskWorkspaceOrchestration";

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

function makeDetail(id: string, title: string, manager = "mgr-a"): TaskDetailsResponse {
  return {
    task: {
      id: taskID(id),
      manager: taskManagerID(manager),
      title: title as never,
      phase: "working",
      updated_at: "2026-12-01T10:00:00Z",
    },
    gates: [],
    runs: [],
    conversations: [],
    repositories: [],
  } as unknown as TaskDetailsResponse;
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

describe("TaskWorkspaceOrchestration mutation fencing and double-submit guards", () => {
  it("prevents duplicate parent saves on rapid clicks and fences late completions across task switches", async () => {
    const req = deferred<Response>();
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(() => req.promise);
    const onHierarchyChanged = vi.fn();
    const onMutated = vi.fn();
    const owner = credentialOwner();

    const renderTask = (id: string, title: string) =>
      act(() => {
        root.render(
          <TaskWorkspaceOrchestration
            taskId={id}
            manager="mgr-a"
            owner={owner}
            detail={makeDetail(id, title)}
            canWrite
            hierarchy={{ task_id: id, part_of: "", children: [] }}
            candidateTasks={[
              { id: "task_parent", title: "Parent Task" },
              { id: "task_a", title: "Task A" },
              { id: "task_b", title: "Task B" },
            ]}
            resolveTitle={(x) => x}
            onOpenTask={vi.fn()}
            onHierarchyChanged={onHierarchyChanged}
            onMutated={onMutated}
          />,
        );
      });

    await renderTask("task_a", "Task A");
    const editBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-hierarchy-edit-parent-trigger"]')!;
    await act(async () => {
      editBtn.click();
    });
    const input = host.querySelector<HTMLInputElement>('[data-testid="tw-hierarchy-parent-input"]')!;
    await act(async () => {
      setInput(input, "task_parent");
    });

    const saveBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-hierarchy-save"]')!;
    await act(async () => {
      saveBtn.click();
      saveBtn.click();
    });

    expect(fetchSpy).toHaveBeenCalledTimes(1);

    // Switch to Task B before Task A's parent save settles.
    await renderTask("task_b", "Task B");
    const editBtnB = host.querySelector<HTMLButtonElement>('[data-testid="tw-hierarchy-edit-parent-trigger"]')!;
    await act(async () => {
      editBtnB.click();
    });
    const saveBtnB = host.querySelector<HTMLButtonElement>('[data-testid="tw-hierarchy-save"]')!;
    expect(saveBtnB.disabled).toBe(false);

    req.resolve(jsonResponse({ task_id: "task_a", part_of: "task_parent" }));
    await flush();

    expect(onHierarchyChanged).not.toHaveBeenCalled();
    expect(onMutated).not.toHaveBeenCalled();
  });

  it("drops stale detach-parent errors after switching to another task", async () => {
    const req = deferred<Response>();
    vi.spyOn(globalThis, "fetch").mockImplementation(() => req.promise);
    const onHierarchyChanged = vi.fn();
    const owner = credentialOwner();

    const renderTask = (id: string, title: string, partOf: string) =>
      act(() => {
        root.render(
          <TaskWorkspaceOrchestration
            taskId={id}
            manager="mgr-a"
            owner={owner}
            detail={makeDetail(id, title)}
            canWrite
            hierarchy={{ task_id: id, part_of: partOf, children: [] }}
            candidateTasks={[]}
            resolveTitle={(x) => x}
            onOpenTask={vi.fn()}
            onHierarchyChanged={onHierarchyChanged}
            onMutated={vi.fn()}
          />,
        );
      });

    await renderTask("task_a", "Task A", "task_parent");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-hierarchy-edit-parent-trigger"]')!.click();
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-hierarchy-detach"]')!.click();
    });

    await renderTask("task_b", "Task B", "");

    req.resolve(jsonResponse({ error: "parent locked" }, 409));
    await flush();

    expect(host.querySelector('[data-testid="tw-hierarchy-error"]')).toBeNull();
    expect(onHierarchyChanged).not.toHaveBeenCalled();
  });

  it("prevents duplicate split submissions and drops stale receipts after switching tasks", async () => {
    const req = deferred<Response>();
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(() => req.promise);
    const onHierarchyChanged = vi.fn();
    const onMutated = vi.fn();
    const owner = credentialOwner();

    const renderTask = (id: string, title: string) =>
      act(() => {
        root.render(
          <TaskWorkspaceOrchestration
            taskId={id}
            manager="mgr-a"
            owner={owner}
            detail={makeDetail(id, title)}
            canWrite
            hierarchy={{ task_id: id, part_of: "", children: [] }}
            candidateTasks={[]}
            resolveTitle={(x) => x}
            onOpenTask={vi.fn()}
            onHierarchyChanged={onHierarchyChanged}
            onMutated={onMutated}
          />,
        );
      });

    await renderTask("task_a", "Task A");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-orch-btn-split"]')!.click();
    });
    await act(async () => {
      setInput(host.querySelector<HTMLInputElement>('[data-testid="tw-split-title-0"]')!, "Part 1");
      setInput(host.querySelector<HTMLInputElement>('[data-testid="tw-split-title-1"]')!, "Part 2");
    });

    const form = host.querySelector<HTMLFormElement>('[data-testid="tw-split-panel"] form')!;
    await act(async () => {
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });

    expect(fetchSpy).toHaveBeenCalledTimes(1);

    await renderTask("task_b", "Task B");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-orch-btn-split"]')!.click();
    });
    const submitB = host.querySelector<HTMLButtonElement>('[data-testid="tw-split-submit"]')!;
    expect(submitB.disabled).toBe(false);

    req.resolve(
      jsonResponse({
        source_id: "task_a",
        children: [
          { id: "child_1", title: "Part 1" },
          { id: "child_2", title: "Part 2" },
        ],
        moved_blockers: 0,
      }),
    );
    await flush();

    expect(host.querySelector('[data-testid="tw-split-receipt"]')).toBeNull();
    expect(onHierarchyChanged).not.toHaveBeenCalled();
    expect(onMutated).not.toHaveBeenCalled();
  });

  it("prevents duplicate merge confirms and drops stale receipts after switching tasks", async () => {
    const req = deferred<Response>();
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(() => req.promise);
    const onHierarchyChanged = vi.fn();
    const onMutated = vi.fn();
    const owner = credentialOwner();

    const renderTask = (id: string, title: string) =>
      act(() => {
        root.render(
          <TaskWorkspaceOrchestration
            taskId={id}
            manager="mgr-a"
            owner={owner}
            detail={makeDetail(id, title)}
            canWrite
            hierarchy={{ task_id: id, part_of: "", children: [] }}
            candidateTasks={[{ id: "task_src", title: "Source Task" }]}
            resolveTitle={(x) => x}
            onOpenTask={vi.fn()}
            onHierarchyChanged={onHierarchyChanged}
            onMutated={onMutated}
          />,
        );
      });

    await renderTask("task_a", "Task A");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-orch-btn-merge"]')!.click();
    });
    await act(async () => {
      setInput(host.querySelector<HTMLInputElement>('[data-testid="tw-merge-source-input"]')!, "task_src");
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-merge-request-btn"]')!.click();
    });

    const confirmBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-merge-confirm-btn"]')!;
    await act(async () => {
      confirmBtn.click();
      confirmBtn.click();
    });

    expect(fetchSpy).toHaveBeenCalledTimes(1);

    await renderTask("task_b", "Task B");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-orch-btn-merge"]')!.click();
    });

    req.resolve(
      jsonResponse({
        target_id: "task_a",
        source_id: "task_src",
        reparented_children: ["child_reparented"],
        transferred_blockers: 0,
        transferred_links: 0,
      }),
    );
    await flush();

    expect(host.querySelector('[data-testid="tw-merge-receipt"]')).toBeNull();
    expect(onHierarchyChanged).not.toHaveBeenCalled();
    expect(onMutated).not.toHaveBeenCalled();
  });
});
