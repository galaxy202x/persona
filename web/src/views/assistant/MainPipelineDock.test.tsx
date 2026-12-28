// @vitest-environment jsdom
// Main-conversation role-pipeline dock, launch receipt, and related blind-spot fixes.
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { collaborationRoleSlug, rolePipelineStageID, type RolePipelineSummary } from "../../lib/task-core-wire";
import type { Todo } from "../../lib/todos";

const api = vi.hoisted(() => vi.fn());
const openTask = vi.hoisted(() => vi.fn());
const openAgent = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));
vi.mock("../../lib/handoff", async (orig) => ({ ...(await orig<typeof import("../../lib/handoff")>()), openTask, openAgent }));

import { getState } from "../../lib/store";
import MainPipelineDock from "./MainPipelineDock";
import { HandoffCard } from "./Handoff";
import PipelineLaunchReceipt from "./PipelineLaunchReceipt";
import { PlanCardView } from "./AssistantPlanCard";
import { AssistantTrayContents } from "../shell/overlays/AssistantTrayContents";
import { getFeedState, type TaskPlan } from "../../lib/feed";
import { assistantEntries, directUserInteraction, type AssistantEntries } from "../../lib/assistant-entries";
import { directUserWaiting, directWaitingCount } from "../../lib/direct-waiting";
import { rolePipelineDockOwnsCount, rolePipelineHasLiveDirectAsk } from "../../lib/role-pipeline-attention";
import { makeSessionLookup } from "../../lib/todos";
import type { Interaction } from "../../lib/types";
import { taskSummaryToTodo } from "../../lib/todo-domain-wire";
import { taskID, taskManagerID, type TaskSummary } from "../../lib/task-core-wire";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const makeSummary = (over: Partial<RolePipelineSummary> = {}): RolePipelineSummary => ({
  state: "running",
  current: 0,
  total: 3,
  rework_rounds: 0,
  max_rework_rounds: 2,
  stages: [
    { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), current: true },
    { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev") },
    { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
  ],
  updated_at: "2026-12-21T08:00:00Z",
  ...over,
});

const makeTodo = (id: string, title: string, rp: RolePipelineSummary | undefined, extra: Partial<Todo> = {}): Todo => ({
  id,
  title,
  manager: "assistant",
  created_at: "2026-12-21T08:00:00Z",
  updated_at: "2026-12-21T08:00:00Z",
  role_pipeline: rp,
  ...extra,
} as unknown as Todo);

beforeEach(() => {
  api.mockReset();
  openTask.mockReset();
  openAgent.mockReset();
  vi.useRealTimers();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  Object.assign(getState(), {
    assistant: { manager: "assistant", main: "conv-main", collaboration_roles: true, conversations: [] },
    todos: [],
    sessions: {},
    sessionSummaries: [],
    interactions: [],
    answered: [],
  });
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
});

function renderDock(props: Partial<Parameters<typeof MainPipelineDock>[0]> = {}) {
  const full: Parameters<typeof MainPipelineDock>[0] = {
    mode: "capsule",
    conversation: "conv-main",
    isMain: true,
    manager: "assistant",
    open: false,
    panelId: "pipe-panel",
    onToggle: () => {},
    onClose: () => {},
    capsuleClassName: "capsule",
    ...props,
  };
  act(() => root.render(<MainPipelineDock {...full} />));
}

describe("MainPipelineDock", () => {
  it("renders nothing and makes zero requests when collaboration_roles is off", () => {
    Object.assign(getState(), {
      assistant: { manager: "assistant", main: "conv-main", collaboration_roles: false, conversations: [] },
      todos: [makeTodo("t1", "Fix login crash", makeSummary())],
    });
    renderDock();
    expect(host.textContent).toBe("");
    expect(host.querySelector("[data-pipeline-dock-capsule]")).toBeNull();
    expect(api).not.toHaveBeenCalled();
  });

  it("shows collapsed plain-language capsule by default for a single running pipeline", () => {
    Object.assign(getState(), {
      todos: [makeTodo("t1", "Fix login crash", makeSummary())],
    });
    renderDock();
    const capsule = host.querySelector<HTMLButtonElement>("[data-pipeline-dock-capsule]");
    expect(capsule).not.toBeNull();
    expect(capsule?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("[data-pipeline-micro-bar]")?.children.length).toBe(3);
    const label = host.querySelector("[data-pipeline-dock-label]")?.textContent ?? "";
    expect(label).toContain("调查 1/3");
    expect(label).not.toContain("@codeinsight");
    expect(api).not.toHaveBeenCalled();
  });

  it("expands single-pipeline card with stage rail, roles, pulse, view details, and hot swap", async () => {
    api.mockResolvedValueOnce({
      roles: [{
        role: "@review", name: "Reviewer", capability: "review", kind: "review",
        runtime: "claude", readonly: true, worktree: false, default_contract: { commit: true, verdict: true }, purpose: "",
      }],
    });
    const onClose = vi.fn();
    Object.assign(getState(), {
      todos: [makeTodo("t1", "Fix login crash", makeSummary({
        current: 1,
        stages: [
          { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), done: true },
          { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), current: true },
          { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
        ],
        last_head: "abcdef0123456789",
      }))],
    });
    renderDock({ mode: "panel", open: true, onClose });
    const panel = host.querySelector('[data-pipeline-dock-panel="single"]');
    expect(panel).not.toBeNull();
    expect(host.querySelector('[data-dock-stage="0"]')?.textContent).toContain("@codeinsight");
    expect(host.querySelector('[data-dock-stage="1"]')?.textContent).toContain("@dev");
    expect(host.querySelector("[data-pipeline-dock-pulse]")?.textContent).toBeTruthy();

    const swapBtn = host.querySelector<HTMLButtonElement>('[data-testid="pipeline-dock-swap"]');
    expect(swapBtn).not.toBeNull();
    await act(async () => { swapBtn!.click(); });
    expect(api).toHaveBeenCalledTimes(1);
    expect(api.mock.calls[0][0]).toBe("/assistant/collaboration-roles");

    const detailsBtn = host.querySelector<HTMLButtonElement>('[data-testid="pipeline-dock-details"]');
    act(() => detailsBtn!.click());
    expect(openTask).toHaveBeenCalledWith("t1");
    expect(onClose).toHaveBeenCalled();

    // Escape closes the open swap menu first; a second Escape collapses the panel.
    onClose.mockReset();
    act(() => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); });
    expect(onClose).toHaveBeenCalledTimes(0);
    act(() => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("shows honest queued status for ready pipelines", () => {
    Object.assign(getState(), {
      todos: [makeTodo("t-ready", "Queued audit", makeSummary({ state: "ready", current: 0 }))],
    });
    renderDock();
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("排队中");
  });

  it("uses the server effective_state: hides parked or closed tasks and names a receipt_missing stop", () => {
    Object.assign(getState(), {
      todos: [
        makeTodo("t-waiting", "Waiting on PR", makeSummary({ state: "running", current: 1, effective_state: "task_waiting" })),
        makeTodo("t-closed", "Accepted task", makeSummary({ state: "running", current: 1, effective_state: "closed" })),
      ],
    });
    renderDock();
    expect(host.querySelector("[data-pipeline-dock-capsule]")).toBeNull();

    Object.assign(getState(), {
      todos: [makeTodo("t-stopped", "Stopped review", makeSummary({ state: "running", current: 2, effective_state: "receipt_missing" }))],
    });
    renderDock();
    expect(host.querySelector("[data-pipeline-dock-capsule]")).not.toBeNull();
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("已停止，未收到回执");
    expect(host.querySelector("[data-pipeline-micro-bar]")?.getAttribute("data-pipeline-micro-bar")).toBe("receipt_missing");
  });

  it("keeps a failed startup pipeline visible even when the task carries done_at", () => {
    Object.assign(getState(), {
      todos: [makeTodo("t-fail-start", "Did not start", makeSummary({ state: "ready", effective_state: "failed", current: 0, stages: [
        { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight") },
        { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev") },
        { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
      ] }), { done_at: "2026-12-21T08:05:00Z" })],
    });
    renderDock();
    expect(host.querySelector("[data-pipeline-dock-capsule]")).not.toBeNull();
    expect(host.querySelector("[data-pipeline-micro-bar]")?.getAttribute("data-pipeline-micro-bar")).toBe("failed");
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("启动失败");
  });

  it("shows brief handoff transition cue when advancing stages and then settles", () => {
    vi.useFakeTimers();
    Object.assign(getState(), {
      todos: [makeTodo("t1", "Fix login crash", makeSummary({ current: 0 }))],
    });
    renderDock();
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("调查 1/3");

    Object.assign(getState(), {
      todos: [makeTodo("t1", "Fix login crash", makeSummary({
        current: 1,
        stages: [
          { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), done: true },
          { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), current: true },
          { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
        ],
      }))],
    });
    renderDock();
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("调查完成 → 实现");

    act(() => { vi.advanceTimersByTime(1600); });
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("实现 2/3");
  });

  it("sorts multiple concurrent pipelines by urgency and aggregates the capsule label", () => {
    Object.assign(getState(), {
      todos: [
        makeTodo("t-ready", "Queued task", makeSummary({ state: "ready", current: 0 })),
        makeTodo("t-run", "Running task", makeSummary({ state: "running", current: 1 })),
        makeTodo("t-rework", "Rework task", makeSummary({
          state: "rework",
          current: 1,
          rework_rounds: 1,
          last_finding: "missing edge case test",
          stages: [
            { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), current: true, sent_back: true },
            { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
          ],
        })),
        makeTodo("t-needs", "Needs user task", makeSummary({ state: "needs_user", current: 1 })),
      ],
    });
    renderDock({ mode: "capsule" });
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("4 条流水线");
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("1 项待处理");

    renderDock({ mode: "panel", open: true });
    const ordered = [...host.querySelectorAll<HTMLElement>("[data-pipeline-dock-item]")].map((el) => el.dataset.pipelineDockItem);
    expect(ordered).toEqual(["t-needs", "t-rework", "t-run", "t-ready"]);
    expect(host.querySelectorAll("[data-role-pipeline-mini]").length).toBe(4);
  });

  it("excludes parked or waiting pipelines from needsCount when supervision already parked them", () => {
    Object.assign(getState(), {
      todos: [
        makeTodo("t-run-1", "Running pipeline 1", makeSummary({ state: "running", current: 1 })),
        makeTodo("t-run-2", "Running pipeline 2", makeSummary({ state: "running", current: 0 })),
        makeTodo("t-parked-needs", "Parked child takeover", makeSummary({ state: "needs_user", current: 1 }), {
          supervision: { state: "parked", supervisor: "conv-main", parked: { summary: "waiting on child", until: "2026-12-23T00:00:00Z" } },
          view: { section: "can_wait", reason: "parked", phase: "waiting" },
        } as unknown as Partial<Todo>),
      ],
    });
    renderDock({ mode: "capsule" });
    const label = host.querySelector("[data-pipeline-dock-label]")?.textContent ?? "";
    expect(label).toContain("3 条流水线");
    expect(label).not.toContain("1 项待处理");
  });

  it("lingers briefly on completed pipelines before retiring", () => {
    vi.useFakeTimers();
    const onHasItems = vi.fn();
    Object.assign(getState(), {
      todos: [makeTodo("t1", "Ship fix", makeSummary({ state: "running", current: 2 }))],
    });
    renderDock({ onHasItemsChange: onHasItems });
    expect(host.querySelector("[data-pipeline-dock-capsule]")).not.toBeNull();

    Object.assign(getState(), {
      todos: [makeTodo("t1", "Ship fix", makeSummary({
        state: "completed",
        current: 2,
        stages: [
          { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), done: true },
          { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), done: true },
          { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review"), done: true },
        ],
      }), { done_at: "2026-12-21T08:05:00Z" })],
    });
    renderDock({ onHasItemsChange: onHasItems });
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("已完成");

    act(() => { vi.advanceTimersByTime(3100); });
    expect(host.querySelector("[data-pipeline-dock-capsule]")).toBeNull();
    expect(onHasItems).toHaveBeenLastCalledWith(false);
  });
});

describe("PipelineLaunchReceipt and HandoffCard integration", () => {
  it("renders inline launch receipt and opens task detail on click", async () => {
    const todo = makeTodo("t-pipe", "Fix login crash", makeSummary({
      current: 1,
      stages: [
        { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), done: true },
        { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), current: true },
        { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
      ],
    }), {
      agents: [{ machine_id: "m1", session_id: "s1", linked_at: "2026-12-21T08:00:00Z" }],
    } as Partial<Todo>);
    Object.assign(getState(), {
      todos: [todo],
      sessions: { m1: [{ machine_id: "m1", session_id: "s1", title: "worker", cwd: "/app", state: "working", status: "working", updated_at: "2026-12-21T08:00:00Z" }] },
    });

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <HandoffCard handoff={{ key: "h1", title: "Fix login crash", wake: "started", mid: "m1", sid: "s1", todo: "t-pipe", manager: "assistant" }} />
        </Suspense>,
      );
    });
    // Render receipt directly as well to assert deterministic markup without waiting for dynamic import flake.
    act(() => root.render(<PipelineLaunchReceipt todo={todo} />));
    const receipt = host.querySelector("[data-pipeline-launch-receipt]");
    expect(receipt).not.toBeNull();
    expect(receipt?.textContent).toContain("调查");
    expect(receipt?.textContent).toContain("实现");
    expect(receipt?.textContent).toContain("评审");
    expect(receipt?.textContent).toContain("2/3");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <HandoffCard handoff={{ key: "h1", title: "Fix login crash", wake: "started", mid: "m1", sid: "s1", todo: "t-pipe", manager: "assistant" }} />
        </Suspense>,
      );
    });
    const btn = host.querySelector<HTMLButtonElement>("[data-handoff-card]");
    expect(btn).not.toBeNull();
    act(() => btn!.click());
    expect(openTask).toHaveBeenCalledWith("t-pipe");
    expect(openAgent).not.toHaveBeenCalled();
  });
});

describe("PipelineLaunchReceipt done honesty", () => {
  it("does not paint an accepted-but-unpassed closed pipeline all green", () => {
    const todo = makeTodo("t-closed", "Blocked work", makeSummary({
      state: "cancelled", effective_state: "closed", current: 0,
      stages: [
        { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), current: true },
        { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev") },
        { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
      ],
    }));
    act(() => root.render(<PipelineLaunchReceipt todo={todo} />));
    const bar = host.querySelector("[data-pipeline-micro-bar]");
    expect(bar?.getAttribute("data-pipeline-micro-bar")).toBe("closed");
    expect(bar?.querySelectorAll(".bg-green")).toHaveLength(0);
  });

  it("colours only stages with a server done receipt even when completed", () => {
    const todo = makeTodo("t-partial", "Partial work", makeSummary({
      state: "completed", effective_state: "completed", current: 2,
      stages: [
        { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), done: true },
        { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev") },
        { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
      ],
    }));
    act(() => root.render(<PipelineLaunchReceipt todo={todo} />));
    expect(host.querySelectorAll("[data-micro-seg]")).toHaveLength(3);
    expect(host.querySelectorAll("[data-micro-seg].bg-green")).toHaveLength(1);
  });
});

describe("Blind-spot fixes", () => {
  it("shows pipeline summary on read-only role pipelines in AssistantPlanCard", () => {
    const plan = {
      id: "plan-ro",
      conversation: "conv-main",
      state: "open",
      created_at: "2026-12-21T08:00:00Z",
      tasks: [{
        title: "Read-only architecture audit",
        prompt: "Audit the auth flow",
        machine: "m1",
        cwd: "/app",
        readonly: true,
        role_pipeline: {
          enabled: true,
          stages: [
            { id: "investigate", kind: "investigate", role: "@codeinsight", contract: { artifact: true } },
            { id: "review", kind: "review", role: "@review", contract: { verdict: true } },
          ],
        },
      }],
    } as unknown as TaskPlan;

    act(() => {
      root.render(
        <PlanCardView
          plan={plan}
          remember={false}
          scheduleGrant={false}
          editing={false}
          ultraChoice={{}}
          workspaceChoice={{}}
          setRemember={() => {}}
          setScheduleGrant={() => {}}
          setEditing={() => {}}
          setUltraChoice={() => {}}
          setWorkspaceChoice={() => {}}
          numberClass="text-[11px]"
          rememberClass="text-[12.5px]"
          rule={null}
        />,
      );
    });
    const summary = host.querySelector("[data-plan-pipeline-summary]");
    expect(summary).not.toBeNull();
    expect(summary?.textContent).toContain("调查");
    expect(summary?.textContent).toContain("评审");
  });

  it("renders RolePipelineMiniRail inside QueuedTaskRow in AssistantTrayContents", async () => {
    const queuedTodo = makeTodo("t-q", "Queued pipeline task", makeSummary({ state: "ready", current: 0 }), {
      view: { reason: "queued", phase: "queued" },
    } as unknown as Partial<Todo>);
    Object.assign(getState(), { todos: [queuedTodo] });
    const entries: AssistantEntries = {
      needsYou: [],
      verify: [],
      running: [{
        kind: "task",
        key: "t-q",
        todo: queuedTodo,
        card: { id: "c-q", todo_id: "t-q", state: "running" },
        status: "not_started",
        countsOpen: true,
      } as never],
      runningRoots: new Map([["t-q", "t-q"]]),
      shelved: [],
      parked: [],
      review: [],
      finished: [],
    };
    await act(async () => {
      root.render(
        <AssistantTrayContents
          tray="running"
          id="tray-run"
          label="进行中"
          count={1}
          openTodos={() => {}}
          close={() => {}}
          conversation="conv-main"
          entries={entries}
          waiting={[]}
          directWaiting
          wrapUp={[]}
          needsCount={0}
          ownAsks={[]}
          openRows={new Set()}
          toggleRow={() => {}}
          openOwn={() => {}}
          showShelved={false}
          toggleShelved={() => {}}
        />,
      );
    });
    await act(async () => { await Promise.resolve(); });
    expect(host.querySelector('[data-task-slot="c-q"]')).not.toBeNull();
    expect(host.querySelector("[data-role-pipeline-mini]")).not.toBeNull();
  });

  it("scopes non-main assistant conversations by origin and supervisor while hiding unrelated pipelines", () => {
    Object.assign(getState(), {
      todos: [
        makeTodo("t-origin", "Origin pipeline", makeSummary({ current: 0 }), { origin: "conv-side" }),
        makeTodo("t-sup", "Supervised pipeline", makeSummary({ current: 1 }), {
          supervision: { state: "running", supervisor: "conv-side" },
        } as unknown as Partial<Todo>),
        makeTodo("t-other", "Main chat pipeline", makeSummary({ current: 2 }), { origin: "conv-main" }),
      ],
    });
    renderDock({ mode: "panel", conversation: "conv-side", isMain: false, open: true });
    const ids = [...host.querySelectorAll<HTMLElement>("[data-pipeline-dock-item]")].map((el) => el.dataset.pipelineDockItem);
    expect(ids).toEqual(expect.arrayContaining(["t-origin", "t-sup"]));
    expect(ids).toHaveLength(2);
    expect(ids).not.toContain("t-other");
  });

  it("takes All tasks in an ordinary conversation's panel to that conversation's tasks, and the main chat's to every task (#32798)", () => {
    history.replaceState(null, "", "/");
    Object.assign(getState(), {
      todos: [
        makeTodo("t-origin", "Origin pipeline", makeSummary({ current: 0 }), { origin: "conv-side" }),
        makeTodo("t-second", "Second pipeline", makeSummary({ current: 1 }), { origin: "conv-side" }),
      ],
    });
    const allTasks = () => [...host.querySelectorAll<HTMLButtonElement>('[data-pipeline-dock-panel="multi"] button')]
      .find((button) => button.textContent?.includes(t("role-pipeline.dock_all_tasks")))!;
    renderDock({ mode: "panel", conversation: "conv-side", isMain: false, open: true });
    act(() => allTasks().click());
    expect(location.pathname + location.search).toBe("/todos?view=list&conversation=conv-side&manager=assistant");
    renderDock({ mode: "panel", conversation: "conv-main", isMain: true, open: true });
    act(() => allTasks().click());
    expect(location.pathname + location.search).toBe("/todos?view=list");
    history.replaceState(null, "", "/");
  });

  it("keeps MainPipelineDock pipeline-only while AssistantTrayContents running tray shows mixed tasks with accurate pulse count", async () => {
    const normalTodo = makeTodo("t-normal", "Update API error docs", undefined, {
      origin: "conv-side",
      view: { reason: "agent_running", phase: "working" },
    } as unknown as Partial<Todo>);
    const pipeTodo = makeTodo("t-pipe-active", "Refactor webhook idempotency", makeSummary({ current: 1 }), {
      origin: "conv-side",
      view: { reason: "agent_running", phase: "working" },
    } as unknown as Partial<Todo>);
    const completedPipe = makeTodo("t-pipe-done", "Finished pipeline", makeSummary({ state: "completed", current: 2 }), {
      origin: "conv-side",
    });
    const otherChatPipe = makeTodo("t-pipe-other", "Unrelated main pipeline", makeSummary({ current: 0 }), {
      origin: "conv-main",
    });
    const failedStart = makeTodo("t-pipe-failed", "Startup failed pipeline", makeSummary({ state: "ready", effective_state: "failed", current: 0 }), {
      origin: "conv-side", done_at: "2026-12-21T08:05:00Z", start_error: "launcher missing",
    });

    Object.assign(getState(), { todos: [normalTodo, pipeTodo, completedPipe, otherChatPipe] });
    renderDock({ mode: "capsule", conversation: "conv-side", isMain: false, open: false });
    expect(host.querySelector("[data-pipeline-dock-capsule]")?.getAttribute("data-pipeline-dock-count")).toBe("1");
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("实现 2/3");
    Object.assign(getState(), { todos: [normalTodo, pipeTodo, completedPipe, otherChatPipe, failedStart] });

    const entries: AssistantEntries = {
      needsYou: [],
      verify: [],
      running: [
        {
          kind: "task",
          key: "t-normal",
          todo: normalTodo,
          card: { id: "c-normal", todo_id: "t-normal", state: "running" },
          status: "working",
          countsOpen: true,
        } as never,
        {
          kind: "task",
          key: "t-pipe-active",
          todo: pipeTodo,
          card: { id: "c-pipe", todo_id: "t-pipe-active", state: "running" },
          status: "working",
          countsOpen: true,
        } as never,
      ],
      runningRoots: new Map([["t-normal", "t-normal"], ["t-pipe-active", "t-pipe-active"]]),
      shelved: [],
      parked: [],
      review: [],
      finished: [],
    };
    await act(async () => {
      root.render(
        <AssistantTrayContents
          tray="running"
          id="tray-mixed"
          label="进行中"
          count={2}
          openTodos={() => {}}
          close={() => {}}
          conversation="conv-side"
          entries={entries}
          waiting={[]}
          directWaiting={false}
          wrapUp={[]}
          needsCount={0}
          ownAsks={[]}
          openRows={new Set()}
          toggleRow={() => {}}
          openOwn={() => {}}
          showShelved={false}
          toggleShelved={() => {}}
        />,
      );
    });
    await act(async () => { await Promise.resolve(); });
    expect(host.querySelector("[data-pipeline-pulse]")?.textContent).toBe(t("role-pipeline.pulse", { count: 2 }));
    expect(host.querySelector('[data-task-slot="c-normal"]')).not.toBeNull();
    expect(host.querySelector('[data-task-slot="c-pipe"]')).not.toBeNull();
  });

  it("renders the tray pipeline rail outside the row button without a nested-button warning", async () => {
    const errorSpy = vi.spyOn(console, "error").mockImplementation(() => {});
    try {
      const pipeTodo = makeTodo("t-pipe-row", "Pipeline row task", makeSummary({ current: 1 }), {
        origin: "conv-side",
        view: { reason: "agent_running", phase: "working" },
      } as unknown as Partial<Todo>);
      Object.assign(getState(), { todos: [pipeTodo] });
      const entries: AssistantEntries = {
        needsYou: [],
        verify: [],
        running: [{
          kind: "task",
          key: "t-pipe-row",
          todo: pipeTodo,
          card: { id: "c-pipe-row", todo_id: "t-pipe-row", state: "running" },
          status: "working",
          countsOpen: true,
        } as never],
        runningRoots: new Map([["t-pipe-row", "t-pipe-row"]]),
        shelved: [],
        parked: [],
        review: [],
        finished: [],
      };
      await act(async () => {
        root.render(
          <AssistantTrayContents
            tray="running"
            id="tray-nested"
            label="进行中"
            count={1}
            openTodos={() => {}}
            close={() => {}}
            conversation="conv-side"
            entries={entries}
            waiting={[]}
            directWaiting={false}
            wrapUp={[]}
            needsCount={0}
            ownAsks={[]}
            openRows={new Set()}
            toggleRow={() => {}}
            openOwn={() => {}}
            showShelved={false}
            toggleShelved={() => {}}
          />,
        );
      });
      await act(async () => { await Promise.resolve(); });
      const rowButton = host.querySelector('[data-task-slot="c-pipe-row"]');
      expect(rowButton?.tagName).toBe("BUTTON");
      expect(rowButton?.querySelector("[data-role-pipeline-mini-swap]")).toBeNull();
      expect(host.querySelector("[data-role-pipeline-mini-swap]")).not.toBeNull();
      const nestingWarnings = errorSpy.mock.calls.filter((args) =>
        /cannot appear as a descendant of <button>|validateDOMNesting.*<button>/i.test(args.map(String).join(" ")));
      expect(nestingWarnings).toEqual([]);
    } finally {
      errorSpy.mockRestore();
    }
  });
});


describe("Blocked pipeline projection", () => {
  it("renders blocked pipelines as orange attention with a localized reason", () => {
    Object.assign(getState(), {
      todos: [makeTodo("t-blocked", "Blocked pipeline", makeSummary({
        state: "needs_user", effective_state: "blocked", current: 1, last_finding: "main.go:12", human_reason: "This stage needs attention.",
        stages: [
          { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), done: true },
          { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), current: true },
          { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
        ],
      }))],
    });
    renderDock();
    const label = host.querySelector("[data-pipeline-dock-label]")?.textContent ?? "";
    expect(label).toContain("编排受阻");
    expect(label).not.toContain("需要你决定");
    expect(host.querySelector("[data-pipeline-dock-capsule]")?.className).toContain("bg-orange-tint");
    renderDock({ mode: "panel", open: true });
    expect(host.querySelector("[data-pipeline-dock-pulse]")?.textContent).toContain("This stage needs attention.");
    expect(host.textContent).not.toContain("main.go:12");
    expect(host.textContent).not.toContain("需要你决定");
    expect(host.querySelector('[data-dock-stage="1"]')?.textContent).toContain("!");
    expect(host.querySelector("[data-pipeline-dock-panel='single']")?.textContent).toContain("编排受阻");
    expect(host.querySelector('[data-testid="pipeline-dock-swap"]')).toBeNull();
    expect(host.querySelector('[data-testid="pipeline-dock-cancel"]')).not.toBeNull();
    const resumeBtn = host.querySelector<HTMLButtonElement>('[data-testid="pipeline-dock-resume"]');
    expect(resumeBtn?.textContent).toContain("重试当前阶段");
  });

  it("offers continue-rework and cancel on rework-exhausted blocked dock cards and calls resume/cancel APIs", async () => {
    const pipeline = { todo_id: "t-exhausted", state: "running", stages: [], max_rework_rounds: 2, current: 0, rework_rounds: 2, created_at: "", updated_at: "" };
    const blockedTodo = makeTodo("t-exhausted", "Exhausted pipeline", makeSummary({
      state: "needs_user", effective_state: "blocked", current: 1, rework_rounds: 2, max_rework_rounds: 2,
      last_finding: "阻塞 1 | 修复边界检查",
      stages: [
        { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), done: true },
        { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@core"), current: true },
      ],
    }));
    api.mockImplementation(async (path: string) => (path === "/todos" ? { todos: [blockedTodo] } : { pipeline }));
    Object.assign(getState(), { todos: [blockedTodo] });
    renderDock({ mode: "panel", open: true });
    expect(host.querySelector('[data-testid="pipeline-dock-swap"]')).toBeNull();
    const resumeBtn = host.querySelector<HTMLButtonElement>('[data-testid="pipeline-dock-resume"]');
    expect(resumeBtn?.textContent).toContain("继续返工");
    await act(async () => { resumeBtn!.click(); });
    expect(api).toHaveBeenCalledWith("/tasks/t-exhausted/pipeline/resume", expect.objectContaining({ method: "POST" }));

    renderDock({ mode: "panel", open: true });
    const cancelBtn = host.querySelector<HTMLButtonElement>('[data-testid="pipeline-dock-cancel"]');
    expect(cancelBtn).not.toBeNull();
    await act(async () => { cancelBtn!.click(); });
    expect(api).toHaveBeenCalledWith("/tasks/t-exhausted/pipeline/cancel", expect.objectContaining({ method: "POST" }));
  });

  it("counts blocked pipelines as needing the owner in the multi-pipeline capsule", () => {
    Object.assign(getState(), {
      todos: [
        makeTodo("t-run", "Running task", makeSummary({ state: "running", current: 1 })),
        makeTodo("t-blocked", "Blocked task", makeSummary({ state: "needs_user", effective_state: "blocked", current: 1, last_finding: "handoff failed" })),
      ],
    });
    renderDock();
    const label = host.querySelector("[data-pipeline-dock-label]")?.textContent ?? "";
    expect(label).toContain("2 条流水线");
    expect(label).toContain("1 项待处理");
    expect(host.querySelector("[data-pipeline-dock-capsule]")?.getAttribute("data-pipeline-dock-needs")).toBe("1");
  });

  it("shows a passing check for a terminal passed stage instead of the running dot", () => {
    Object.assign(getState(), {
      todos: [makeTodo("t-passed", "Passed review", makeSummary({
        state: "pending_review", effective_state: "pending_review", current: 2,
        stages: [
          { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), done: true },
          { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), done: true },
          { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review"), done: true },
        ],
      }))],
    });
    renderDock({ mode: "panel", open: true });
    const stage = host.querySelector('[data-dock-stage="2"]')?.textContent ?? "";
    expect(stage).toContain("✓");
    expect(stage).not.toContain("●");
  });
});


describe("Unified attention, visibility and ordinary-conversation pipeline capsule", () => {
  const narrowSummary = (over: Partial<TaskSummary> = {}): TaskSummary => ({
    id: taskID("t_narrow"),
    manager: taskManagerID("assistant"),
    title: "Fix the export button",
    phase: "working",
    updated_at: "2026-12-23T08:00:00Z",
    working: { reason: "running" },
    origin: "conv-explore" as TaskSummary["origin"],
    role_pipeline: makeSummary({
      state: "running", effective_state: "running", revision: 5,
      visible_in_dock: true, attention_state: "auto_processing", owner_action_required: false,
      handler: { kind: "stage_agent", role: collaborationRoleSlug("@dev") },
      human_reason: "Stage 1 (@dev) is working on the task.",
      suggested_actions: [],
      updated_at: "2026-12-23T08:00:00Z",
    }),
    ...over,
  });

  afterEach(() => {
    Object.assign(getFeedState(), { feeds: {}, plans: {}, taskCards: {} });
  });

  it("shows the collaboration pipeline capsule for a narrow Core Task row in an ordinary exploration conversation", () => {
    const todo = taskSummaryToTodo(narrowSummary());
    expect(todo.effective_direction_id).toBeUndefined();
    expect(todo.origin).toBe("conv-explore");
    expect(todo.phase).toBe("working");
    Object.assign(getState(), { todos: [todo] });
    renderDock({ mode: "capsule", conversation: "conv-explore", isMain: false, manager: "assistant" });
    const capsule = host.querySelector("[data-pipeline-dock-capsule]");
    expect(capsule).not.toBeNull();
    expect(capsule?.getAttribute("data-pipeline-dock-attention")).toBe("auto_processing");
    expect(capsule?.getAttribute("data-pipeline-dock-handler")).toBe("stage_agent");
    const label = host.querySelector("[data-pipeline-dock-label]")?.textContent ?? "";
    expect(label).toContain("自动处理中");
    expect(label).toContain("调查 1/3");
    expect(api).not.toHaveBeenCalled();
  });

  it("falls back to the conversation's own plans, task cards and feed for an older Hub summary without attribution", () => {
    const oldHub = taskSummaryToTodo(narrowSummary({ origin: undefined }));
    expect(oldHub.origin).toBeUndefined();
    Object.assign(getState(), { todos: [oldHub] });
    // No attribution fields and no own plan/card/feed record: nothing in this conversation yet.
    renderDock({ mode: "capsule", conversation: "conv-explore", isMain: false, manager: "assistant" });
    expect(host.querySelector("[data-pipeline-dock-capsule]")).toBeNull();
    Object.assign(getFeedState(), {
      feeds: { "conv-explore": [{ id: "f1", conversation: "conv-explore", at: "2026-12-23T08:00:00Z", kind: "task", ref: "t_narrow" }] },
      plans: { plan_1: { id: "plan_1", conversation: "conv-explore", state: "open", tasks: [{ todo_id: "t_narrow" }], created_at: "2026-12-23T08:00:00Z" } as TaskPlan },
      taskCards: { "conv-explore": [{ id: "card_1", todo_id: "t_narrow", at: "2026-12-23T08:00:00Z", updated_at: "2026-12-23T08:00:00Z", state: "running" }] },
    });
    renderDock({ mode: "capsule", conversation: "conv-explore", isMain: false, manager: "assistant" });
    expect(host.querySelector("[data-pipeline-dock-capsule]")).not.toBeNull();
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("自动处理中");
  });

  it("never keeps a closed, cancelled, superseded or completed pipeline in the dock", () => {
    const cases: [Partial<RolePipelineSummary>, Partial<Todo>][] = [
      [{ state: "running", effective_state: "running" }, { done_at: "2026-12-23T08:05:00Z" }],
      [{ state: "running", effective_state: "failed" }, { cancelled_at: "2026-12-23T08:05:00Z" }],
      [{ state: "running", effective_state: "failed" }, { failed_start_superseded: true }],
      [{ state: "running", effective_state: "completed" }, { phase: "done" }],
      [{ state: "running", effective_state: "cancelled" }, { phase: "cancelled" }],
      [{ state: "completed", effective_state: "completed" }, { done_at: "2026-12-23T08:05:00Z" }],
    ];
    for (const [summaryOver, extra] of cases) {
      Object.assign(getState(), {
        todos: [makeTodo("t_hidden", "Done pipeline", makeSummary({
          visible_in_dock: true, attention_state: "owner_action_required", owner_action_required: true,
          ...summaryOver,
        }), extra)],
      });
      renderDock({ mode: "capsule" });
      expect(host.querySelector("[data-pipeline-dock-capsule]")).toBeNull();
    }
    Object.assign(getState(), {
      todos: [makeTodo("t_closed", "Server-hidden pipeline", makeSummary({
        state: "running", effective_state: "closed", visible_in_dock: false,
        attention_state: "terminal", owner_action_required: false,
      }))],
    });
    renderDock({ mode: "capsule" });
    expect(host.querySelector("[data-pipeline-dock-capsule]")).toBeNull();
  });

  it("distinguishes auto-processing with its handler and progress from owner action required, and exposes suggested recovery actions", () => {
    Object.assign(getState(), {
      todos: [
        makeTodo("t_auto", "Auto pipeline", makeSummary({
          state: "running", effective_state: "receipt_missing", revision: 7, visible_in_dock: true,
          attention_state: "auto_processing", owner_action_required: false,
          handler: { kind: "stage_agent", role: collaborationRoleSlug("@dev"), retry_count: 1, max_retries: 2 },
          human_reason: "Stage 1 stopped without sending its result.",
          suggested_actions: ["nudge_receipt", "retry_stage"],
        }), { origin: "conv-main" }),
        makeTodo("t_owner", "Owner pipeline", makeSummary({
          state: "needs_user", effective_state: "blocked", revision: 8, visible_in_dock: true,
          attention_state: "owner_action_required", owner_action_required: true,
          handler: { kind: "owner" },
          human_reason: "Stage 1 is blocked and needs your decision.",
          suggested_actions: ["retry_stage", "unblock", "skip_review", "archive"],
          technical_detail: "state=blocked stage=1/2 internal /usr/local/bin/check",
        }), { origin: "conv-main" }),
      ],
    });
    renderDock({ mode: "capsule" });
    const capsule = host.querySelector("[data-pipeline-dock-capsule]");
    expect(capsule?.getAttribute("data-pipeline-dock-count")).toBe("2");
    expect(capsule?.getAttribute("data-pipeline-dock-needs")).toBe("0");
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain(t("role-pipeline.dock_multi_auto", { count: 1 }));
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).not.toContain(t("role-pipeline.dock_multi_needs", { count: 1 }));

    renderDock({ mode: "panel", open: true });
    const items = [...host.querySelectorAll<HTMLElement>("[data-pipeline-dock-item]")];
    expect(items.map((el) => el.dataset.pipelineDockItem)).toEqual(["t_owner", "t_auto"]);
    const owner = host.querySelector<HTMLElement>('[data-pipeline-dock-item="t_owner"]')!;
    expect(owner.querySelector("[data-pipeline-attention]")?.getAttribute("data-pipeline-attention")).toBe("owner_action_required");
    expect(owner.textContent).toContain("需你手动处理");
    expect(owner.textContent).toContain("Stage 1 is blocked and needs your decision.");
    expect(owner.querySelector('[data-recovery-action="retry_stage"]')).not.toBeNull();
    expect(owner.querySelector('[data-recovery-action="skip_review"]')).not.toBeNull();
    expect(owner.textContent).not.toContain("/usr/local/bin/check");
    const auto = host.querySelector<HTMLElement>('[data-pipeline-dock-item="t_auto"]')!;
    expect(auto.querySelector("[data-pipeline-attention]")?.getAttribute("data-pipeline-attention")).toBe("auto_processing");
    expect(auto.textContent).toContain("自动处理中");
    expect(auto.querySelector("[data-pipeline-handler-label]")?.textContent).toContain("@dev");
    expect(auto.querySelector("[data-pipeline-handler-label]")?.textContent).toContain("1/2");
    expect(auto.querySelector("[data-pipeline-progress]")?.textContent).toBe("1/3");
    expect(auto.querySelector('[data-recovery-action="nudge_receipt"]')).not.toBeNull();
  });

  it("renders the human reason and folded technical details on a single dock card", () => {
    Object.assign(getState(), {
      todos: [makeTodo("t_owner", "Owner pipeline", makeSummary({
        state: "needs_user", effective_state: "blocked", revision: 8, visible_in_dock: true,
        attention_state: "owner_action_required", owner_action_required: true,
        handler: { kind: "owner" }, human_reason: "Stage 1 is blocked and needs your decision.",
        suggested_actions: ["retry_stage", "unblock"], technical_detail: "state=blocked internal /usr/local/bin/check",
      }), { origin: "conv-main" })],
    });
    renderDock({ mode: "panel", open: true });
    const card = host.querySelector('[data-pipeline-dock-panel="single"]')!;
    expect(card.textContent).toContain("Stage 1 is blocked and needs your decision.");
    expect(card.querySelector("[data-pipeline-technical-detail]")).toBeNull();
    expect(card.textContent).not.toContain("/usr/local/bin/check");
    const toggle = [...card.querySelectorAll<HTMLButtonElement>("[data-pipeline-technical-details] button")]
      .find((button) => button.textContent?.includes("技术详情"));
    expect(toggle).not.toBeNull();
    act(() => toggle!.click());
    expect(card.querySelector("[data-pipeline-technical-detail]")?.textContent).toContain("/usr/local/bin/check");
  });
});

describe("Dock-owned cardless pipeline with a live direct ask", () => {
  const pipelineTodo = () => makeTodo("t-dock-live", "Dock pipeline", makeSummary({
    state: "needs_user", effective_state: "needs_user", attention_state: "owner_action_required",
    owner_action_required: true, visible_in_dock: true, current: 1,
  }), { agents: [{ machine_id: "m1", session_id: "s1", linked_at: "2026-12-21T08:00:00Z" }] } as Partial<Todo>);
  const liveAsk: Interaction = {
    id: "ix-dock-live", machine_id: "m1", session_id: "s1", kind: "question", created_at: "2026-12-21T08:01:00Z",
  };

  it("keeps tray=1, dock=0, total=1 with a live direct ask and tray=0, dock=1, total=1 without one", () => {
    const todo = pipelineTodo();
    const projection = (interactions: Interaction[]) => {
      const entries = assistantEntries({
        conversation: "conv-main", conversationMachine: "hub", main: "conv-main", todos: [todo], sessions: [],
        interactions, plans: {}, feed: [], deferred: {}, lookup: makeSessionLookup([]), now: Date.parse("2026-12-21T08:05:00Z"),
      });
      const waiting = directUserWaiting(entries.needsYou, {});
      const tray = directWaitingCount(waiting, []);
      const dock = rolePipelineDockOwnsCount(todo, rolePipelineHasLiveDirectAsk(todo, interactions, directUserInteraction)) ? 1 : 0;
      return { tray, dock, total: tray + dock };
    };
    expect(projection([liveAsk])).toEqual({ tray: 1, dock: 0, total: 1 });
    expect(projection([])).toEqual({ tray: 0, dock: 1, total: 1 });
  });

  it("reports dock needs 0 while a live direct ask owns the tray count", () => {
    const todo = pipelineTodo();
    Object.assign(getState(), { todos: [todo], interactions: [liveAsk] });
    renderDock();
    expect(host.querySelector("[data-pipeline-dock-capsule]")?.getAttribute("data-pipeline-dock-needs")).toBe("0");
    Object.assign(getState(), { interactions: [] });
    renderDock();
    expect(host.querySelector("[data-pipeline-dock-capsule]")?.getAttribute("data-pipeline-dock-needs")).toBe("1");
  });

  it("keeps the tray pipeline pulse needs at 0 while a live direct ask owns the count", async () => {
    const todo = pipelineTodo();
    const entries: AssistantEntries = {
      needsYou: [], verify: [], running: [], runningRoots: new Map(), shelved: [], parked: [], review: [], finished: [],
    };
    const renderTray = async () => {
      await act(async () => {
        root.render(
          <AssistantTrayContents
            tray="running" id="tray-dock-live" label="Running" count={1}
            openTodos={() => {}} close={() => {}} conversation="conv-main"
            entries={entries} waiting={[]} directWaiting needsCount={0} ownAsks={[]}
            openRows={new Set()} toggleRow={() => {}} openOwn={() => {}}
            showShelved={false} toggleShelved={() => {}}
          />,
        );
      });
      await act(async () => { await Promise.resolve(); });
    };
    Object.assign(getState(), { todos: [todo], interactions: [liveAsk] });
    await renderTray();
    expect(host.querySelector("[data-pipeline-pulse]")?.getAttribute("data-pipeline-needs")).toBe("0");
    Object.assign(getState(), { interactions: [] });
    await renderTray();
    expect(host.querySelector("[data-pipeline-pulse]")?.getAttribute("data-pipeline-needs")).toBe("1");
  });
});

describe("Task-projected no-home pipeline counts on the tray only", () => {
  const projectedTodo = (extra: Partial<Todo>): Todo => makeTodo("t-dock-projected", "Projected pipeline", makeSummary({
    state: "needs_user", effective_state: "needs_user", attention_state: "owner_action_required",
    owner_action_required: true, visible_in_dock: true, current: 1,
  }), extra);
  const projections: [string, Partial<Todo>][] = [
    ["core decision", { phase: "needs_you", needs: { kind: "decision" } }],
    ["core retry", { phase: "needs_you", needs: { kind: "retry" } }],
    ["needs-you view", { view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 } }],
    ["decision ask", { ask: { outcome: "decide", verdict: "Choose", asked_at: "2026-12-21T08:00:00Z" } }],
    ["owner delivery", { phase: "pending_review", supervision: { supervisor: "", state: "user_check" }, delivery: { state: "pr", unblock: "user", gate: "Merge" } }],
  ];

  it.each(projections)("keeps %s off the dock count and tray pulse", async (_name, extra) => {
    const todo = projectedTodo(extra);
    const entries = assistantEntries({
      conversation: "conv-main", conversationMachine: "hub", main: "conv-main", todos: [todo], sessions: [],
      interactions: [], plans: {}, feed: [], deferred: {}, lookup: makeSessionLookup([]), now: Date.parse("2026-12-21T08:05:00Z"),
    });
    const waiting = directUserWaiting(entries.needsYou, {});
    const tray = directWaitingCount(waiting, []);
    const dock = rolePipelineDockOwnsCount(todo, rolePipelineHasLiveDirectAsk(todo, [], directUserInteraction)) ? 1 : 0;
    expect({ tray, dock, total: tray + dock }).toEqual({ tray: 1, dock: 0, total: 1 });

    Object.assign(getState(), { todos: [todo], interactions: [] });
    renderDock();
    expect(host.querySelector("[data-pipeline-dock-capsule]")?.getAttribute("data-pipeline-dock-needs")).toBe("0");

    await act(async () => {
      root.render(
        <AssistantTrayContents
          tray="running" id="tray-dock-projected" label="Running" count={waiting.length}
          openTodos={() => {}} close={() => {}} conversation="conv-main"
          entries={entries} waiting={waiting} directWaiting needsCount={waiting.length} ownAsks={[]}
          openRows={new Set()} toggleRow={() => {}} openOwn={() => {}}
          showShelved={false} toggleShelved={() => {}}
        />,
      );
    });
    await act(async () => { await Promise.resolve(); });
    expect(host.querySelector("[data-pipeline-pulse]")?.getAttribute("data-pipeline-needs")).toBe("0");
  });
});
