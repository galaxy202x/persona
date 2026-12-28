// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clearTaskCache, taskID, taskManagerID, type TaskSummary } from "../../features/tasks";
import { clearGroupPreview, previewGroupWrite } from "../../lib/conversation-groups";
import { getState, refreshAssistant, reset } from "../../lib/store";
import type { AssistantInfo, Session } from "../../lib/types";
import { resetTasksRailCollapsedForTest } from "../../views/tasks/tasks-split-layout";
import { clearWorkspaceCache } from "./api";
import { TaskWorkspaceBoard } from "./TaskWorkspaceBoard";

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
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function makeAssistant(manager?: string): AssistantInfo {
  const conv = (session_id: string, title: string, tags?: string[]): Session =>
    ({
      machine_id: "hub",
      session_id,
      title,
      status: "idle",
      state: "idle",
      assistant: true,
      tags,
    }) as Session;

  return {
    machine_id: "hub",
    manager,
    main: "main",
    conversation_groups_conditional: true,
    conversation_groups: [
      { tag: "launch", color: "blue" },
      { tag: "design", color: "pink" },
    ],
    conversations: [
      conv("main", "Persona"),
      conv("dir_release", "Release", ["launch"]),
      conv("dir_ui", "Design Polish", ["design"]),
      conv("dir_neutral", "Backlog"),
    ],
  } as AssistantInfo;
}

const TASKS: TaskSummary[] = [
  {
    id: taskID("todo_rel"),
    manager: taskManagerID("team-mgr"),
    title: "Ship release checklist" as never,
    phase: "needs_you",
    updated_at: "2026-12-01T10:00:00Z",
  },
  {
    id: taskID("todo_ui"),
    manager: taskManagerID("team-mgr"),
    title: "Tune column headers" as never,
    phase: "working",
    updated_at: "2026-12-01T10:05:00Z",
  },
  {
    id: taskID("todo_plain"),
    manager: taskManagerID("team-mgr"),
    title: "Triage backlog" as never,
    phase: "waiting",
    updated_at: "2026-12-01T10:10:00Z",
  },
  {
    id: taskID("todo_uncat"),
    manager: taskManagerID("team-mgr"),
    title: "Loose inbox item" as never,
    phase: "waiting",
    updated_at: "2026-12-01T10:15:00Z",
  },
];

const BOARD_RESPONSE = {
  status_groups: [
    { key: "needs_you", total_count: 1, visible_count: 1, entries: [{ todo_id: "todo_rel" }] },
    { key: "in_progress", total_count: 1, visible_count: 1, entries: [{ todo_id: "todo_ui" }] },
    { key: "todo", total_count: 2, visible_count: 2, entries: [{ todo_id: "todo_plain" }, { todo_id: "todo_uncat" }] },
    { key: "done", total_count: 2, visible_count: 2, entries: [{ todo_id: "todo_done_rel" }, { todo_id: "todo_done_plain" }] },
  ],
  direction_groups: [
    {
      direction_id: "dir_release",
      label: "Release",
      counts: { needs_you: 1, in_progress: 0, pending_review: 0, waiting: 0, done: 1, total: 2 },
      todo_ids: ["todo_rel", "todo_done_rel"],
    },
    {
      direction_id: "dir_ui",
      label: "Design Polish",
      counts: { needs_you: 0, in_progress: 1, pending_review: 0, waiting: 0, done: 0, total: 1 },
      todo_ids: ["todo_ui"],
    },
    {
      direction_id: "dir_neutral",
      label: "Backlog",
      counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 1, total: 2 },
      todo_ids: ["todo_plain", "todo_done_plain"],
    },
    {
      direction_id: "",
      label: "",
      counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 1 },
      todo_ids: ["todo_uncat"],
    },
  ],
  project_groups: [],
  pending_decisions: [],
  counts: {
    needs_you: 1,
    can_wait: 0,
    in_progress: 1,
    pending_review: 0,
    waiting: 0,
    todo: 2,
    someday: 0,
    done: 2,
    cancelled: 0,
    open_total: 4,
  },
};

const HISTORY_RESPONSE = {
  items: [
    {
      id: "todo_done_rel",
      title: "Cut release tag",
      phase: "done",
      updated_at: "2026-12-01T09:00:00Z",
      direction_id: "dir_release",
      direction_label: "Release",
    },
    {
      id: "todo_done_plain",
      title: "Archive backlog note",
      phase: "done",
      updated_at: "2026-12-01T08:00:00Z",
      direction_id: "dir_neutral",
      direction_label: "Backlog",
    },
  ],
  total_count: 2,
  next_cursor: "",
};

const DIRECTIONS_RESPONSE = {
  directions: [
    { id: "dir_release", name: "Release" },
    { id: "dir_ui", name: "Design Polish" },
    { id: "dir_neutral", name: "Backlog" },
  ],
};

describe("TaskWorkspace group colors from conversation_groups", () => {
  let host: HTMLDivElement;
  let root: Root;
  let assistantBody: AssistantInfo;

  beforeEach(() => {
    reset();
    clearGroupPreview();
    clearWorkspaceCache();
    clearTaskCache();
    resetTasksRailCollapsedForTest();
    localStorage.clear();
    assistantBody = makeAssistant("team-mgr");
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string | URL) => {
        const url = new URL(String(input), "http://hub.example.com");
        if (url.pathname === "/api/v1/assistant") return json(assistantBody);
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(BOARD_RESPONSE);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") return json(DIRECTIONS_RESPONSE);
        if (url.pathname === "/api/v1/modules/task-workspace/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") return json({ conflicts: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/merge-train") return json({ items: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/decisions") return json({ decisions: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/history") return json(HISTORY_RESPONSE);
        return json({});
      }),
    );
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    clearGroupPreview();
    vi.unstubAllGlobals();
  });

  async function renderBoard(manager = "team-mgr") {
    act(() => {
      root.render(
        <TaskWorkspaceBoard
          manager={manager}
          detailManager={manager}
          tasks={TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot" />}
        />,
      );
    });
    await flush();
  }

  it("renders semantic group colors on Kanban column headers, overview direction tags, and status-grouped task chips while keeping ungrouped directions neutral", async () => {
    assistantBody = makeAssistant("team-mgr");
    await act(async () => {
      await refreshAssistant();
    });
    const assistant = getState().assistant!;
    await renderBoard("team-mgr");

    // 1. Left rail direction section headers reflect group colors; ungrouped stays neutral
    const relDirSection = host.querySelector('[data-testid="tw-direction-section"][data-direction-id="dir_release"]')!;
    const relDirDot = relDirSection.querySelector<HTMLElement>('[data-testid="tw-direction-group-dot"]')!;
    expect(relDirSection.getAttribute("data-group-color")).toBe("blue");
    expect(relDirDot.style.background).toBe("var(--hue-blue)");

    const neutralDirSection = host.querySelector('[data-testid="tw-direction-section"][data-direction-id="dir_neutral"]')!;
    expect(neutralDirSection.getAttribute("data-group-color")).toBeNull();
    expect(neutralDirSection.querySelector('[data-testid="tw-direction-group-dot"]')).toBeNull();

    // 2. Global Overview direction cards and task direction capsules carry semantic colors
    const relOverviewCard = host.querySelector<HTMLElement>('[data-testid="tw-overview-dir-dir_release"]')!;
    expect(relOverviewCard.getAttribute("data-group-color")).toBe("blue");
    expect(relOverviewCard.style.getPropertyValue("--tw-group-hue")).toBe("var(--hue-blue)");
    expect(relOverviewCard.querySelector<HTMLElement>('[data-testid="tw-overview-dir-group-dot"]')?.style.background).toBe(
      "var(--hue-blue)",
    );

    const neutralOverviewCard = host.querySelector<HTMLElement>('[data-testid="tw-overview-dir-dir_neutral"]')!;
    expect(neutralOverviewCard.getAttribute("data-group-color")).toBeNull();
    expect(neutralOverviewCard.querySelector('[data-testid="tw-overview-dir-group-dot"]')).toBeNull();

    const relOverviewTaskDir = host.querySelector<HTMLElement>(
      '[data-testid="tw-overview-task-todo_rel"] [data-testid="tw-overview-task-direction"]',
    )!;
    expect(relOverviewTaskDir.getAttribute("data-group-color")).toBe("blue");
    expect(relOverviewTaskDir.style.background).toContain("var(--hue-blue)");

    const neutralOverviewTaskDir = host.querySelector<HTMLElement>(
      '[data-testid="tw-overview-task-todo_plain"] [data-testid="tw-overview-task-direction"]',
    );
    expect(neutralOverviewTaskDir).toBeNull();

    // 3. Multi-column Direction Kanban column headers color grouped columns and leave ungrouped & uncategorized neutral
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-overview-mode-board"]')!.click());
    await flush();

    const relCol = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-direction-id="dir_release"]')!;
    const uiCol = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-direction-id="dir_ui"]')!;
    const neutralCol = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-direction-id="dir_neutral"]')!;
    const uncatCol = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-uncategorized="true"]')!;

    expect(relCol.getAttribute("data-group-color")).toBe("blue");
    expect(relCol.getAttribute("data-group-tag")).toBe("launch");
    expect(relCol.style.getPropertyValue("--tw-group-hue")).toBe("var(--hue-blue)");
    expect(relCol.querySelector<HTMLElement>('[data-testid="tw-kanban-col-group-dot"]')?.style.background).toBe(
      "var(--hue-blue)",
    );

    expect(uiCol.getAttribute("data-group-color")).toBe("pink");
    expect(uiCol.style.getPropertyValue("--tw-group-hue")).toBe("var(--hue-pink)");
    expect(uiCol.querySelector<HTMLElement>('[data-testid="tw-kanban-col-group-dot"]')?.style.background).toBe(
      "var(--hue-pink)",
    );

    expect(neutralCol.getAttribute("data-group-color")).toBeNull();
    expect(neutralCol.querySelector('[data-testid="tw-kanban-col-group-dot"]')).toBeNull();
    expect(uncatCol.getAttribute("data-group-color")).toBeNull();
    expect(uncatCol.querySelector('[data-testid="tw-kanban-col-group-dot"]')).toBeNull();

    // 4. Optimistic group preview updates Kanban colors live without refetch
    let clearPreview: (() => void) | undefined;
    act(() => {
      clearPreview = previewGroupWrite(
        assistant,
        [
          { tag: "launch", color: "teal" },
          { tag: "design", color: "pink" },
        ],
        [{ id: "dir_neutral", tags: ["design"] }],
      );
    });
    await flush();

    expect(relCol.getAttribute("data-group-color")).toBe("teal");
    expect(relCol.style.getPropertyValue("--tw-group-hue")).toBe("var(--hue-teal)");
    expect(neutralCol.getAttribute("data-group-color")).toBe("pink");

    act(() => clearPreview?.());
    await flush();
    expect(relCol.getAttribute("data-group-color")).toBe("blue");
    expect(neutralCol.getAttribute("data-group-color")).toBeNull();

    // 5. Left-rail Status grouping renders colored direction capsules on grouped task rows and plain neutral chips on ungrouped rows
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-grouping-trigger"]')!.click());
    await flush();
    const statusItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')].find((btn) =>
      btn.textContent?.includes("Status") || btn.textContent?.includes("状态"),
    );
    expect(statusItem).toBeDefined();
    act(() => statusItem!.click());
    await flush();

    const relRowChip = host.querySelector<HTMLElement>(
      '[data-tw-task="todo_rel"] [data-testid="tw-direction-chip"]',
    )!;
    expect(relRowChip.getAttribute("data-group-color")).toBe("blue");
    expect(relRowChip.className).toContain("tw-direction-group-pill");
    expect(relRowChip.style.background).toContain("var(--hue-blue)");

    const neutralRowChip = host.querySelector<HTMLElement>(
      '[data-tw-task="todo_plain"] [data-testid="tw-direction-chip"]',
    )!;
    expect(neutralRowChip.getAttribute("data-group-color")).toBeNull();
    expect(neutralRowChip.className).not.toContain("tw-direction-group-pill");

    // 6. Clicking a grouped Kanban column title opens the direction workspace with its semantic dot in the canvas header
    act(() => relCol.querySelector<HTMLButtonElement>(".tw-kanban-col-title")!.click());
    await flush();

    const canvasDot = host.querySelector<HTMLElement>('[data-testid="tw-canvas-direction-group-dot"]')!;
    expect(canvasDot.getAttribute("data-group-color")).toBe("blue");
    expect(canvasDot.style.background).toBe("var(--hue-blue)");

    // 7. Expanding Completed history renders colored direction capsule for grouped directions and neutral text for ungrouped
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-done-fold"]')!.click());
    await flush();

    const relHistDir = host.querySelector<HTMLElement>(
      '[data-tw-task="todo_done_rel"] [data-testid="tw-history-direction"]',
    )!;
    expect(relHistDir.getAttribute("data-group-color")).toBe("blue");
    expect(relHistDir.className).toContain("tw-direction-group-pill");
    expect(relHistDir.style.background).toContain("var(--hue-blue)");

    const neutralHistDir = host.querySelector<HTMLElement>(
      '[data-tw-task="todo_done_plain"] [data-testid="tw-history-direction"]',
    )!;
    expect(neutralHistDir.getAttribute("data-group-color")).toBeNull();
    expect(neutralHistDir.className).toContain("tw-history-dir-label");
  });

  it("does not bleed colors when store assistant belongs to a different manager", async () => {
    assistantBody = makeAssistant("other-mgr");
    await act(async () => {
      await refreshAssistant();
    });
    await renderBoard("team-mgr");

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-overview-mode-board"]')!.click());
    await flush();

    const relCol = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-direction-id="dir_release"]')!;
    expect(relCol.getAttribute("data-group-color")).toBeNull();
    expect(relCol.querySelector('[data-testid="tw-kanban-col-group-dot"]')).toBeNull();
  });
});
