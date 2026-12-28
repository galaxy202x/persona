// @vitest-environment jsdom
// Issue #41235 regression tests: Accept + Return controls on user_check verification cards and
// detail-pane visibility when opening user_check items under Tasks > Needs you.
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PanelChrome } from "../shell/chat/ChatView";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
});

vi.mock("../shell/chat/ChatView", async (original) => ({
  ...(await original<typeof import("../shell/chat/ChatView")>()),
  ChatView: ({ mid, sid, panel }: { mid: string; sid: string; panel: PanelChrome }) => (
    <div data-testid="pane-chat" data-session={`${mid}/${sid}`}>
      <div data-testid="pane-chat-lead">{panel.lead}</div>
      <div data-testid="pane-chat-eyebrow">{panel.eyebrow}</div>
      {panel.openPage}
    </div>
  ),
}));

import { t } from "../../i18n";
import { clearTaskCache, taskID, taskManagerID, type TaskDetailsResponse } from "../../features/tasks";
import { settleRosterDefault } from "../../lib/manager-choice";
import { setRoster } from "../../lib/managers";
import { applyCompleteSessions, patchAssistant, reset } from "../../lib/store";
import type { Session } from "../../lib/types";
import { TasksBasicPage } from "./TasksBasicPage";
import { TaskDetailView } from "./TaskDetailView";
import {
  resetTaskPanesForTest,
  resolveTaskPanes,
  TASKS_DETAIL_FOLDED_KEY,
  TASKS_DETAIL_MIN,
  TASKS_SESSION_FOLDED_KEY,
  TASKS_SESSION_MIN,
  useTaskPanePrefs,
} from "./tasks-session-layout";
import { resetTasksRailCollapsedForTest } from "./tasks-split-layout";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const AT = "2026-12-25T08:00:00Z";
const ASKED_AT = "2026-12-25T08:05:00Z";
const MEDIUM_ROOM = TASKS_DETAIL_MIN + TASKS_SESSION_MIN - 40;
const WIDE_ROOM = 1400;

const flush = async (times = 10) => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < times; i++) await act(async () => { await Promise.resolve(); });
};

const setTextarea = (el: HTMLTextAreaElement, val: string) => {
  Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, val);
  el.dispatchEvent(new Event("input", { bubbles: true }));
};

const agentSession = (sid: string, state: NonNullable<Session["state"]>): Session => ({
  machine_id: "m1",
  session_id: sid,
  title: `Worker ${sid}`,
  cwd: "/repo",
  status: state,
  state,
  updated_at: AT,
});

function makeUserCheckDetail(id: string, over: Partial<TaskDetailsResponse["task"]> = {}): TaskDetailsResponse {
  return {
    task: {
      id: taskID(id),
      manager: taskManagerID("assistant"),
      title: `Verify ${id}`,
      notes: "Inspect the delivered result.",
      origin: "conv-main",
      phase: "pending_review",
      ask_pending: true,
      created_at: AT,
      updated_at: AT,
      done_at: null,
      quiet: false,
      agents: [{ machine_id: "m1", session_id: "s1", linked_at: AT, title: "Worker s1", agent: "claude" }],
      supervision: {
        supervisor: "conv-main",
        state: "user_check",
        reviews: [{ at: ASKED_AT, verdict: "accepted", note: "All checks passed." }],
      },
      ask: {
        verdict: "✅ 做完了：请验收结果",
        asked_at: ASKED_AT,
        card: { actions: [{ key: "later" }, { key: "dismiss", disabled: true }] },
      },
      ...over,
    },
    criteria: [],
    rounds: [],
    decisions: [],
    links: [],
    gates: [],
    handoffs: [],
  };
}

function stubTaskFetch(
  details: Record<string, TaskDetailsResponse>,
  extra?: (url: URL, init?: RequestInit) => Promise<Response | undefined> | Response | undefined,
) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string, init?: RequestInit) => {
      const url = new URL(input, location.origin);
      const custom = await extra?.(url, init);
      if (custom) return custom;
      const match = url.pathname.match(/^\/api\/v1\/tasks\/([^/]+)$/);
      if (match && details[match[1]!]) return Response.json(details[match[1]!]);
      if (url.pathname.endsWith("/timeline")) return Response.json({ id: "x", manager: "assistant", events: [] });
      return Response.json({});
    }),
  );
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  resetTaskPanesForTest();
  resetTasksRailCollapsedForTest();
  clearTaskCache();
  settleRosterDefault();
  setRoster({
    default: "assistant",
    managers: [{ id: "assistant", name: "Home", online: true, tasks_contracts_v1: true, tasks_decision_later_v1: true }],
  });
  applyCompleteSessions([agentSession("s1", "idle"), agentSession("s2", "working")], [], {
    assistant: {
      manager: "assistant",
      machine_id: "m1",
      main: "conv-main",
      conversations: [],
      task_detail_tabs: false,
      verify_drawer: false,
      review_report: false,
    },
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  setRoster(null);
  clearTaskCache();
  localStorage.clear();
  resetTaskPanesForTest();
  resetTasksRailCollapsedForTest();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const render = async (node: ReactNode) => {
  await act(async () => { root.render(node); });
  await flush();
};
const q = <T extends Element = HTMLElement>(testId: string) => host.querySelector<T & HTMLElement>(`[data-testid="${testId}"]`);
const detailEl = () => host.querySelector<HTMLElement>(".tasks-panes-detail")!;
const askCard = () => q("task-ask-card");
const askCardButton = (label: string) =>
  [...(askCard()?.querySelectorAll<HTMLButtonElement>("button") ?? [])].find((b) => b.textContent?.trim() === label);

function PaneHost({ taskId, room }: { taskId: string; room: number }) {
  const panes = resolveTaskPanes({ narrow: false, room, prefs: useTaskPanePrefs() });
  return <TaskDetailView key={taskId} taskId={taskId} manager="assistant" canWrite panes={panes} />;
}

describe("TaskDetailView user_check verification actions (#41235)", () => {
  it.each([false, true])("renders Accept and Return buttons (task_detail_tabs=%s) with mutual exclusion and refresh", async (tabbed) => {
    patchAssistant({ task_detail_tabs: tabbed, verify_drawer: false, review_report: false });
    const detail = makeUserCheckDetail("todo_vc1");
    const calls: { method: string; path: string; body?: unknown }[] = [];
    let detailReads = 0;
    let resolveRoute!: () => void;
    let resolveAccept!: () => void;

    stubTaskFetch({}, async (url, init) => {
      const method = init?.method ?? "GET";
      if (method === "POST") {
        const body = init?.body ? JSON.parse(String(init.body)) : undefined;
        calls.push({ method, path: url.pathname, body });
        if (url.pathname.endsWith("/route")) {
          await new Promise<void>((r) => { resolveRoute = r; });
          return Response.json({ item: { id: "it_1", kind: "routed", at: AT, conversation: "conv-main", body: {} } });
        }
        if (url.pathname === "/api/v1/tasks/todo_vc1/accept") {
          await new Promise<void>((r) => { resolveAccept = r; });
          return Response.json({ ok: true });
        }
        return Response.json({ ok: true });
      }
      if (url.pathname === "/api/v1/tasks/todo_vc1") {
        detailReads++;
        return Response.json(detail);
      }
      return undefined;
    });

    const onMutated = vi.fn();
    await render(<TaskDetailView taskId="todo_vc1" manager="assistant" canWrite onMutated={onMutated} />);

    expect(askCard()?.textContent).toContain("✅ 做完了：请验收结果");
    if (tabbed) expect(askCard()?.closest('[role="tabpanel"]')).toBeNull();
    const acceptBtn = askCardButton(t("tasks-core.ask_accept"));
    const returnBtn = askCardButton(t("criterion-review.acceptance_return_short"));
    expect(acceptBtn?.disabled).toBe(false);
    expect(returnBtn?.disabled).toBe(false);

    // Return flow: Accept disables while Return is in flight, then dialog closes and detail reloads.
    await act(async () => { returnBtn!.click(); });
    const dialog = document.querySelector('[role="dialog"]')!;
    await act(async () => { setTextarea(dialog.querySelector("textarea")!, "Missing edge case coverage"); });
    const submitBtn = [...dialog.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("criterion-review.acceptance_return_short"),
    )!;
    const readsBeforeReturn = detailReads;
    act(() => { submitBtn.click(); });
    await flush(3);
    expect(askCardButton(t("tasks-core.ask_accept"))?.disabled).toBe(true);

    await act(async () => { resolveRoute(); });
    await flush();
    expect(calls).toContainEqual({
      method: "POST",
      path: "/api/v1/assistant/conversations/conv-main/route",
      body: {
        todo_id: "todo_vc1",
        text: t("criterion-review.goal_return_message", { reason: "Missing edge case coverage" }),
        asked_at: ASKED_AT,
        verification: true,
      },
    });
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(onMutated).toHaveBeenCalledTimes(1);
    expect(detailReads).toBeGreaterThan(readsBeforeReturn);

    // Accept flow: Return disables while Accept is in flight.
    act(() => { askCardButton(t("tasks-core.ask_accept"))!.click(); });
    await flush(3);
    expect(askCardButton(t("criterion-review.acceptance_return_short"))?.disabled).toBe(true);
    await act(async () => { resolveAccept(); });
    await flush();
    expect(calls).toContainEqual({
      method: "POST",
      path: "/api/v1/tasks/todo_vc1/accept",
      body: { asked_at: ASKED_AT },
    });
    expect(onMutated).toHaveBeenCalledTimes(2);
  });

  it("shows acceptance recheck status, disables Accept while recheck is pending, and keeps Return enabled", async () => {
    stubTaskFetch({
      todo_recheck: makeUserCheckDetail("todo_recheck", {
        supervision: {
          supervisor: "conv-main",
          state: "user_check",
          acceptance_recheck: { reason: "delivery", requested_at: ASKED_AT, queued: true },
          reviews: [{ at: ASKED_AT, verdict: "accepted", note: "Waiting recheck." }],
        },
      }),
    });
    await render(<TaskDetailView taskId="todo_recheck" manager="assistant" canWrite />);
    expect(askCard()?.querySelector("[data-acceptance-recheck]")).not.toBeNull();
    expect(askCardButton(t("tasks-core.ask_accept"))?.disabled).toBe(true);
    expect(askCardButton(t("criterion-review.acceptance_return_short"))?.disabled).toBe(false);
  });

  it("renders Accept and Return fallback controls when user_check has no ask payload", async () => {
    const detail = makeUserCheckDetail("todo_vc_legacy", { ask: null, ask_pending: false });
    const patches: { path: string; body: unknown }[] = [];
    stubTaskFetch({ todo_vc_legacy: detail }, (url, init) => {
      if (init?.method !== "PATCH") return undefined;
      patches.push({ path: url.pathname, body: JSON.parse(String(init.body)) });
      return Response.json({ task: { ...detail.task, phase: "done", done_at: AT } });
    });

    await render(<TaskDetailView taskId="todo_vc_legacy" manager="assistant" canWrite />);
    expect(askCard()?.textContent).toContain("All checks passed.");
    const acceptBtn = askCardButton(t("tasks-core.ask_accept"));
    expect(acceptBtn).toBeDefined();
    expect(askCardButton(t("criterion-review.acceptance_return_short"))).toBeDefined();

    await act(async () => { acceptBtn!.click(); });
    await flush();
    expect(patches).toEqual([{ path: "/api/v1/tasks/todo_vc_legacy", body: { done: true } }]);
  });

  it("does not render a Return button for non-user_check conclusion asks", async () => {
    stubTaskFetch({
      todo_conc: makeUserCheckDetail("todo_conc", {
        phase: "needs_you",
        supervision: { supervisor: "conv-main", state: "needs_user" },
        ask: { outcome: "cannot", verdict: "Blocked by missing credentials", asked_at: ASKED_AT },
      }),
    });
    await render(<TaskDetailView taskId="todo_conc" manager="assistant" canWrite />);
    expect(askCardButton(t("tasks-core.ask_ack"))).toBeDefined();
    expect(askCardButton(t("criterion-review.acceptance_return_short"))).toBeUndefined();
  });

  it("disables both Accept and Return when the task manager is read-only", async () => {
    stubTaskFetch({ todo_ro: makeUserCheckDetail("todo_ro") });
    await render(<TaskDetailView taskId="todo_ro" manager="assistant" canWrite={false} />);
    expect(askCardButton(t("tasks-core.ask_accept"))?.disabled).toBe(true);
    expect(askCardButton(t("criterion-review.acceptance_return_short"))?.disabled).toBe(true);
  });
});

describe("TaskDetailView pane visibility for user_check tasks (#41235)", () => {
  it.each([false, true])("keeps verification visible on a medium window with session open (task_detail_tabs=%s), allowing manual chat switch and return", async (tabbed) => {
    patchAssistant({ task_detail_tabs: tabbed, verify_drawer: false, review_report: false });
    localStorage.setItem(TASKS_SESSION_FOLDED_KEY, "0");
    resetTaskPanesForTest();
    stubTaskFetch({
      todo_vc1: makeUserCheckDetail("todo_vc1"),
      todo_vc2: makeUserCheckDetail("todo_vc2"),
    });

    await render(<PaneHost taskId="todo_vc1" room={MEDIUM_ROOM} />);
    expect(detailEl().hidden).toBe(false);
    expect(q("tasks-session-pane")).toBeNull();
    expect(askCardButton(t("tasks-core.ask_accept"))).toBeDefined();
    expect(askCardButton(t("criterion-review.acceptance_return_short"))).toBeDefined();
    expect(localStorage.getItem(TASKS_SESSION_FOLDED_KEY)).toBe("0");

    await act(async () => { q<HTMLButtonElement>("tasks-toggle-session")!.click(); });
    expect(detailEl().hidden).toBe(true);
    expect(q("pane-chat")?.getAttribute("data-session")).toBe("m1/s1");

    await act(async () => { q("pane-chat-lead")!.querySelector<HTMLButtonElement>('[data-testid="tasks-toggle-detail"]')!.click(); });
    expect(detailEl().hidden).toBe(false);
    expect(q("tasks-session-pane")).toBeNull();

    // Switching to another user_check task after re-opening session reveals its verification card immediately.
    await act(async () => { q<HTMLButtonElement>("tasks-toggle-session")!.click(); });
    expect(detailEl().hidden).toBe(true);
    await render(<PaneHost taskId="todo_vc2" room={MEDIUM_ROOM} />);
    expect(detailEl().hidden).toBe(false);
    expect(q("tasks-session-pane")).toBeNull();
    expect(askCard()?.textContent).toContain("✅ 做完了：请验收结果");
  });

  it("reveals detail alongside session on a wide window when detail was previously folded, and still allows folding again", async () => {
    localStorage.setItem(TASKS_SESSION_FOLDED_KEY, "0");
    localStorage.setItem(TASKS_DETAIL_FOLDED_KEY, "1");
    resetTaskPanesForTest();
    stubTaskFetch({ todo_wide: makeUserCheckDetail("todo_wide") });

    await render(<PaneHost taskId="todo_wide" room={WIDE_ROOM} />);
    expect(detailEl().hidden).toBe(false);
    expect(q("pane-chat")?.getAttribute("data-session")).toBe("m1/s1");
    expect(askCardButton(t("tasks-core.ask_accept"))).toBeDefined();
    expect(askCardButton(t("criterion-review.acceptance_return_short"))).toBeDefined();
    expect(localStorage.getItem(TASKS_DETAIL_FOLDED_KEY)).toBe("1");

    await act(async () => { q("pane-chat-lead")!.querySelector<HTMLButtonElement>('[data-testid="tasks-toggle-detail"]')!.click(); });
    expect(detailEl().hidden).toBe(true);
    expect(q("pane-chat")?.getAttribute("data-session")).toBe("m1/s1");
  });

  it("reveals verification when selecting a user_check item under Tasks > Needs you on a medium desktop window", async () => {
    patchAssistant({ task_detail_tabs: true, verify_drawer: false, review_report: false });
    localStorage.setItem(TASKS_SESSION_FOLDED_KEY, "0");
    resetTaskPanesForTest();

    const detail = makeUserCheckDetail("todo_vc_list");
    const workingDetail: TaskDetailsResponse = {
      task: {
        id: taskID("todo_work"),
        manager: taskManagerID("assistant"),
        title: "Background refactor",
        notes: "",
        phase: "working",
        created_at: AT,
        updated_at: AT,
        done_at: null,
        quiet: false,
        agents: [{ machine_id: "m1", session_id: "s2", linked_at: AT, title: "Worker s2", agent: "claude" }],
      },
      criteria: [],
      rounds: [],
      decisions: [],
      links: [],
      gates: [],
      handoffs: [],
    };
    const summaries = [
      { id: detail.task.id, manager: detail.task.manager, title: detail.task.title, phase: detail.task.phase, ask_pending: true, created_at: AT, updated_at: AT, done_at: null, quiet: false },
      { id: workingDetail.task.id, manager: workingDetail.task.manager, title: workingDetail.task.title, phase: workingDetail.task.phase, created_at: AT, updated_at: AT, done_at: null, quiet: false },
    ];

    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      const width = this.classList.contains("tasks-core-detail-host") ? MEDIUM_ROOM : 1024;
      return { x: 0, y: 0, width, height: 768, top: 0, left: 0, right: width, bottom: 768, toJSON: () => ({}) } as DOMRect;
    });
    stubTaskFetch({ todo_vc_list: detail, todo_work: workingDetail }, (url) => {
      if (url.pathname === "/api/v1/tasks") return Response.json({ tasks: summaries, counts: { open: 2, closed: 0, needs_you: 1 } });
      return undefined;
    });

    await render(<TasksBasicPage selectedId="todo_vc_list" manager="assistant" />);
    const needsYouRadio = [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) =>
      b.textContent?.includes(t("tasks-core.filter_needs_you")),
    )!;
    await act(async () => { needsYouRadio.click(); });
    await flush();
    expect(host.querySelector('[data-task-row="todo_vc_list"]')).not.toBeNull();
    expect(detailEl().hidden).toBe(false);
    expect(q("tasks-session-pane")).toBeNull();
    expect(askCardButton(t("tasks-core.ask_accept"))).toBeDefined();
    expect(askCardButton(t("criterion-review.acceptance_return_short"))).toBeDefined();

    // Open Agent chat via header button, then re-click row in Needs you to bring back verification.
    await act(async () => { q<HTMLButtonElement>("task-open-active-agent")!.click(); });
    expect(detailEl().hidden).toBe(true);
    expect(q("pane-chat")?.getAttribute("data-session")).toBe("m1/s1");

    await act(async () => { host.querySelector<HTMLButtonElement>('[data-task-row="todo_vc_list"]')!.click(); });
    await flush();
    expect(detailEl().hidden).toBe(false);
    expect(q("tasks-session-pane")).toBeNull();

    // Ordinary working task still follows medium-width auto-fold.
    await render(<TasksBasicPage selectedId="todo_work" manager="assistant" />);
    expect(detailEl().hidden).toBe(true);
    expect(q("pane-chat")?.getAttribute("data-session")).toBe("m1/s2");
  });
});

it.each(["cancel", "timeout"])("releases a stalled verification return on %s", async (action) => {
  const detail = makeUserCheckDetail("todo_slow");
  let signal: AbortSignal | null | undefined;
  const onMutated = vi.fn();
  stubTaskFetch({ todo_slow: detail }, (url, init) => {
    if (!url.pathname.endsWith("/route")) return;
    signal = init?.signal;
    return new Promise<Response>((_, reject) => {
      signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")));
    });
  });
  await render(<TaskDetailView taskId="todo_slow" manager="assistant" canWrite onMutated={onMutated} />);
  const openReturn = () => askCardButton(t("criterion-review.acceptance_return_short"))!.click();
  await act(async () => openReturn());
  const dialog = document.querySelector('[role="dialog"]')!;
  const button = (label: string) => [...dialog.querySelectorAll("button")].find((b) => b.textContent?.trim() === label)!;
  await act(async () => setTextarea(dialog.querySelector("textarea")!, "Add sources"));
  vi.useFakeTimers();
  try {
    await act(async () => button(t("criterion-review.acceptance_return_short")).click());
    expect(askCardButton(t("tasks-core.ask_accept"))?.disabled).toBe(true);
    if (action === "cancel") {
      await act(async () => button(t("common.cancel")).click());
      expect(document.querySelector('[role="dialog"]')).toBeNull();
      await act(async () => openReturn());
    } else {
      await act(async () => { await vi.advanceTimersByTimeAsync(20_000); });
      expect(dialog.textContent).toContain(t("lib-api.computer_timeout"));
    }
    expect(signal?.aborted).toBe(true);
    expect(document.querySelector("textarea")?.value).toBe("Add sources");
    expect(askCardButton(t("tasks-core.ask_accept"))?.disabled).toBe(false);
    expect(onMutated).not.toHaveBeenCalled();
  } finally {
    vi.useRealTimers();
  }
});
