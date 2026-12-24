// End-to-end regression for the #38519 domain-backbone cutover: narrow `/tasks` summaries must be enriched with the
// rich projections the Needs-you / To-verify surfaces need, otherwise the decisions and user_check cards vanish from
// the main conversation tray, a direction conversation and the Overview.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { assistantEntries } from "./assistant-entries";
import { directUserWaiting, directWaitingCount } from "./direct-waiting";
import { homeNeedsYouDecisions } from "./home-needs-you";
import { getState, putTodo, refreshTodos, reset } from "./store";
import { taskCardSlots, taskInConversation } from "./task-cards";
import { hubNeedsYou, ownerNeeds } from "./todo-triage";
import { taskSummaryToTodo } from "./todo-domain-wire";
import { dismissTaskDecision } from "../features/tasks/api";
import { heldForBriefing, type Todo } from "./todos";
import type { Interaction } from "./types";

const T1 = "2026-12-10T08:00:00Z";
const T2 = "2026-12-12T09:30:00Z";
const MAIN = "main-conv";
const DIR_A = "dir-a";

// The exact narrow shape `GET /api/v1/tasks?filter=active` returns for a waiting decision.
const decisionSummary = {
  id: "todo_decision_1",
  manager: "assistant",
  title: "Choose the rollout plan",
  phase: "needs_you",
  ask_pending: true,
  effective_direction_id: DIR_A,
  created_at: T1,
  updated_at: T2,
};

// The exact narrow shape the captured production report had for a six-task user_check batch.
// The captured production rows carry no effective_direction_id: they belong to the main conversation through the
// rich detail's origin/supervision, which the narrow summary omits.
const verifySummary = {
  id: "todo_verify_1",
  manager: "assistant",
  title: "Summarize the knowledge video",
  phase: "pending_review",
  ask_pending: true,
  quiet: true,
  created_at: "2026-12-12T08:45:45Z",
  updated_at: "2026-12-17T04:28:22Z",
};

const workingSummary = {
  id: "todo_working_1",
  manager: "assistant",
  title: "Still implementing",
  phase: "working",
  created_at: T1,
  updated_at: T2,
};

const decisionDetail = {
  ...decisionSummary,
  notes: "Pick one plan",
  origin: DIR_A,
  quiet: false,
  agents: [{ machine_id: "m1", session_id: "s1" }],
  supervision: { supervisor: DIR_A, state: "needs_user", reviews: [{ at: T2, verdict: "needs_user" }] },
  ask: {
    verdict: "needs_decision",
    asked_at: T2,
    outcome: "decide",
    question: "Which rollout plan?",
    options: [{ label: "Plan A" }, { label: "Plan B" }],
  },
};

const verifyDetail = {
  ...verifySummary,
  notes: "Finished and accepted by the supervisor",
  origin: MAIN,
  quiet: true,
  agents: [{ machine_id: "m1", session_id: "s2", released_at: T2 }],
  supervision: {
    supervisor: MAIN,
    state: "user_check",
    reviews: [{ at: T2, verdict: "accepted", user_check: true }],
  },
  // The captured production user_check ask carries verdict/asked_at/card but no outcome/questions.
  ask: { verdict: "done", asked_at: T2 },
};

function json(body: unknown, init?: ResponseInit) {
  // The strict active reader (#38720) treats a missing X-Persona-Tasks-Owner-Rows marker as an N-1 hub and falls
  // back to the legacy /todos ledger. These mocks emulate a manager that honors include=owner_rows.
  return new Response(JSON.stringify(body), {
    headers: { "Content-Type": "application/json", "X-Persona-Tasks-Owner-Rows": "1" },
    ...init,
  });
}

beforeEach(() => {
  reset();
  getState().features = ["tasks_contracts_v1"];
  vi.stubGlobal("localStorage", { getItem: () => "mock-token", setItem: () => {}, removeItem: () => {} });
});

afterEach(() => {
  reset();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function stubHubFetch() {
  const detailCalls: string[] = [];
  const fetchMock = vi.fn((url: string) => {
    const u = new URL(url, "http://hub");
    const path = u.pathname;
    if (path === "/api/v1/tasks" && u.searchParams.get("filter") === "active") {
      return json({ tasks: [decisionSummary, verifySummary, workingSummary] });
    }
    if (path === "/api/v1/tasks") return json({ tasks: [] });
    if (path.startsWith("/api/v1/tasks/") && !path.includes("/timeline")) {
      const id = path.split("/").pop() ?? "";
      detailCalls.push(id);
      if (id === decisionSummary.id) return json({ task: decisionDetail, decisions: [], rounds: [], criteria: [] });
      if (id === verifySummary.id) return json({ task: verifyDetail, decisions: [], rounds: [], criteria: [] });
      return json({ error: "task_not_found" }, { status: 404 });
    }
    if (path === "/api/v1/todos") return json({ todos: [] });
    return json({});
  });
  vi.stubGlobal("fetch", fetchMock);
  return { fetchMock, detailCalls };
}

describe("domain backbone needs-you regression (#38519)", () => {
  it("the narrow summary adapter alone carries no rich decision fields (the production defect)", () => {
    const narrow = taskSummaryToTodo(decisionSummary as never);
    expect(narrow.ask).toBeUndefined();
    expect(narrow.supervision).toBeUndefined();
    expect(narrow.view).toBeUndefined();
    // its home is the direction the summary resolved (#38999); the decision itself still needs the detail read
    expect(narrow.origin).toBe(DIR_A);
  });

  it("enriches waiting rows with bounded detail reads and renders them in all three surfaces", async () => {
    const { detailCalls } = stubHubFetch();
    await refreshTodos();

    const byId = new Map(getState().todos.map((t) => [t.id, t]));
    const decision = byId.get(decisionSummary.id);
    const verify = byId.get(verifySummary.id);
    const working = byId.get(workingSummary.id);
    expect(decision).toBeDefined();
    expect(verify).toBeDefined();
    // Rich projections were folded onto the cache rows.
    expect(decision?.ask?.outcome).toBe("decide");
    expect(decision?.supervision?.state).toBe("needs_user");
    expect(decision?.origin).toBe(DIR_A);
    expect(verify?.supervision?.state).toBe("user_check");
    expect(verify?.ask?.asked_at).toBe(T2);
    expect(verify?.origin).toBe(MAIN);
    // Only the two waiting rows got detail reads; the ordinary working row did not (no N+1 storm).
    expect(detailCalls.sort()).toEqual([decisionSummary.id, verifySummary.id].sort());
    expect(working?.ask).toBeUndefined();

    // A second unchanged backbone refresh reuses the detail cache: no duplicate detail fan-out.
    await refreshTodos();
    expect(detailCalls).toHaveLength(2);

    // Main conversation bottom tray: the decision is Needs you; the user_check row is To verify, not Running.
    const mainEntries = assistantEntries({
      conversation: MAIN,
      main: MAIN,
      todos: getState().todos,
      sessions: [],
      interactions: [],
      plans: {},
      feed: [],
      now: Date.parse(T2) + 1000,
    });
    const needsIds = mainEntries.needsYou.map((i) => i.kind === "task" ? i.todo.id : i.key);
    expect(needsIds).toContain(decisionSummary.id);
    const verifyIds = mainEntries.verify.map((i) => i.todo.id);
    expect(verifyIds).toContain(verifySummary.id);
    expect(verifyIds).not.toContain(decisionSummary.id);
    expect(mainEntries.running.map((i) => i.kind === "task" ? i.todo.id : i.key)).not.toContain(verifySummary.id);

    // Direction conversation bottom tray: the decision homes to dir-a via origin/effective direction.
    const dirEntries = assistantEntries({
      conversation: DIR_A,
      todos: getState().todos,
      sessions: [],
      interactions: [],
      plans: {},
      feed: [],
      now: Date.parse(T2) + 1000,
    });
    const dirNeedsIds = dirEntries.needsYou.map((i) => i.kind === "task" ? i.todo.id : i.key);
    expect(dirNeedsIds).toContain(decisionSummary.id);
    // The verify row belongs to the main direction, not dir-a.
    expect(dirEntries.verify.map((i) => i.todo.id)).not.toContain(verifySummary.id);

    // Overview "Needs you" decisions.
    const home = homeNeedsYouDecisions(getState().todos);
    expect(home.map((t) => t.id)).toContain(decisionSummary.id);
    // user_check is the calm verification layer, not an owner decision in the Overview decision list.
    expect(home.map((t) => t.id)).not.toContain(verifySummary.id);
  });

  it("keeps a waiting row visible when its detail read fails (classification fallback, no silent drop)", async () => {
    const fetchMock = vi.fn((url: string) => {
      const u = new URL(url, "http://hub");
      const path = u.pathname;
      if (path === "/api/v1/tasks" && u.searchParams.get("filter") === "active") {
        return json({ tasks: [decisionSummary, verifySummary] });
      }
      if (path === "/api/v1/tasks") return json({ tasks: [] });
      if (path.startsWith("/api/v1/tasks/")) return json({ error: "boom" }, { status: 500 });
      return json({});
    });
    vi.stubGlobal("fetch", fetchMock);
    await refreshTodos();

    const mainEntries = assistantEntries({
      conversation: MAIN,
      main: MAIN,
      todos: getState().todos,
      sessions: [],
      interactions: [],
      plans: {},
      feed: [],
      now: Date.parse(T2) + 1000,
    });
    // The decision fallback stays in Needs you rather than disappearing.
    expect(mainEntries.needsYou.map((i) => i.kind === "task" ? i.todo.id : i.key)).toContain(decisionSummary.id);
    // The user_check fallback still reaches To verify and is not misfiled as Running.
    expect(mainEntries.verify.map((i) => i.todo.id)).toContain(verifySummary.id);
    expect(mainEntries.running.map((i) => i.kind === "task" ? i.todo.id : i.key)).not.toContain(verifySummary.id);
  });

  it("homes a direction row whose detail lacks origin/supervisor via effective_direction_id without forging origin (#40070)", async () => {
    // A Core detail that carries the effective direction but neither origin nor supervision supervisor.
    const bareSummary = {
      id: "todo_bare_dir",
      manager: "assistant",
      title: "Bare direction decision",
      phase: "needs_you",
      ask_pending: true,
      effective_direction_id: DIR_A,
      created_at: T1,
      updated_at: T2,
    };
    const bareDetail = {
      id: bareSummary.id,
      manager: "assistant",
      title: bareSummary.title,
      phase: "needs_you",
      updated_at: T2,
      created_at: T1,
      effective_direction_id: DIR_A,
      agents: [],
      ask: { verdict: "decide", asked_at: T2, outcome: "decide", question: "Which way?" },
    };
    const fetchMock = vi.fn((url: string) => {
      const u = new URL(url, "http://hub");
      const path = u.pathname;
      if (path === "/api/v1/tasks" && u.searchParams.get("filter") === "active") {
        return json({ tasks: [bareSummary] });
      }
      if (path === "/api/v1/tasks") return json({ tasks: [] });
      if (path === `/api/v1/tasks/${bareSummary.id}`) return json({ task: bareDetail, decisions: [], rounds: [], criteria: [] });
      return json({});
    });
    vi.stubGlobal("fetch", fetchMock);
    await refreshTodos();

    const row = getState().todos.find((t) => t.id === bareSummary.id);
    expect(row?.origin).toBeUndefined();
    expect(row?.effective_direction_id).toBe(DIR_A);
    expect(taskInConversation(row!, DIR_A)).toBe(true);
    expect(taskInConversation(row!, "dir-other")).toBe(false);

    const dirEntries = assistantEntries({
      conversation: DIR_A,
      todos: getState().todos,
      sessions: [],
      interactions: [],
      plans: {},
      feed: [],
      now: Date.parse(T2) + 1000,
    });
    expect(dirEntries.needsYou.map((i) => i.kind === "task" ? i.todo.id : i.key)).toContain(bareSummary.id);
  });

  it("attributes origin=main tasks with effective_direction_id=dir-a to the direction tray and honors Core heldForBriefing boundaries (#40070)", async () => {
    const dirNeedsSummary = {
      id: "todo_main_origin_needs",
      manager: "assistant",
      title: "Main-origin decision in direction",
      phase: "needs_you",
      ask_pending: true,
      effective_direction_id: DIR_A,
      created_at: T1,
      updated_at: T2,
    };
    const dirVerifySummary = {
      id: "todo_main_origin_verify",
      manager: "assistant",
      title: "Main-origin verify in direction",
      phase: "pending_review",
      ask_pending: true,
      effective_direction_id: DIR_A,
      created_at: T1,
      updated_at: T2,
    };
    const dirBriefingHeldSummary = {
      id: "todo_main_origin_briefing_held",
      manager: "assistant",
      title: "Briefing-held decision in direction",
      phase: "needs_you",
      ask_pending: true,
      effective_direction_id: DIR_A,
      created_at: T1,
      updated_at: T2,
    };
    const detailsById: Record<string, Record<string, unknown>> = {
      [dirNeedsSummary.id]: {
        ...dirNeedsSummary,
        origin: MAIN,
        agents: [],
        supervision: { supervisor: MAIN, state: "needs_user" },
        ask: { verdict: "Approve rollout", asked_at: T2, outcome: "decide", for_briefing: false },
      },
      [dirVerifySummary.id]: {
        ...dirVerifySummary,
        origin: MAIN,
        agents: [],
        supervision: { supervisor: MAIN, state: "user_check" },
        ask: { verdict: "Please verify", asked_at: T2 },
      },
      [dirBriefingHeldSummary.id]: {
        ...dirBriefingHeldSummary,
        origin: MAIN,
        agents: [],
        supervision: { supervisor: MAIN, state: "needs_user" },
        ask: { verdict: "Wait for briefing", asked_at: T2, outcome: "decide", for_briefing: true },
      },
    };
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const u = new URL(url, "http://hub");
      if (u.pathname === "/api/v1/tasks" && u.searchParams.get("filter") === "active") {
        return json({ tasks: [dirNeedsSummary, dirVerifySummary, dirBriefingHeldSummary] });
      }
      if (u.pathname === "/api/v1/tasks") return json({ tasks: [] });
      if (u.pathname.startsWith("/api/v1/tasks/") && !u.pathname.includes("/timeline")) {
        const id = u.pathname.split("/").pop() ?? "";
        const task = detailsById[id];
        return task ? json({ task, decisions: [], rounds: [], criteria: [] }) : json({ error: "task_not_found" }, { status: 404 });
      }
      return json({});
    }));
    await refreshTodos();

    const todos = getState().todos;
    const byId = new Map(todos.map((t) => [t.id, t]));
    expect(byId.get(dirNeedsSummary.id)?.origin).toBe(MAIN);
    expect(byId.get(dirNeedsSummary.id)?.effective_direction_id).toBe(DIR_A);
    expect(heldForBriefing(byId.get(dirNeedsSummary.id)!)).toBe(false);
    expect(heldForBriefing(byId.get(dirBriefingHeldSummary.id)!)).toBe(true);

    const slots = taskCardSlots(DIR_A, [], [], {}, todos);
    expect(slots.map((s) => s.todo_id)).toEqual([dirBriefingHeldSummary.id, dirNeedsSummary.id, dirVerifySummary.id]);

    const dirEntries = assistantEntries({
      conversation: DIR_A,
      main: MAIN,
      todos,
      sessions: [],
      interactions: [],
      plans: {},
      feed: [],
      now: Date.parse(T2) + 1000,
    });
    expect(dirEntries.needsYou.map((i) => i.kind === "task" ? i.todo.id : i.key)).toEqual([dirNeedsSummary.id]);
    expect(dirEntries.verify.map((i) => i.todo.id)).toEqual([dirVerifySummary.id]);

    // A readable legacy Needs you view with reason=owner_decides still releases a briefing hold.
    const releasedLegacy: Todo = {
      ...byId.get(dirBriefingHeldSummary.id)!,
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    };
    expect(heldForBriefing(releasedLegacy)).toBe(false);
  });

  it("does not replay a cached pre-write decision_later when updated_at stays unchanged (#38691 P2)", async () => {
    const laterSummary = {
      id: "todo_later_1",
      manager: "assistant",
      title: "Defer this decision",
      phase: "needs_you",
      ask_pending: true,
      effective_direction_id: DIR_A,
      created_at: T1,
      updated_at: T2, // deliberately unchanged by the decision-later write
    };
    let laterValue: unknown = null;
    const detailCalls: string[] = [];
    const fetchMock = vi.fn((url: string) => {
      const u = new URL(url, "http://hub");
      const path = u.pathname;
      if (path === "/api/v1/tasks" && u.searchParams.get("filter") === "active") {
        return json({ tasks: [laterSummary] });
      }
      if (path === "/api/v1/tasks") return json({ tasks: [] });
      if (path.startsWith("/api/v1/tasks/") && !path.includes("/timeline")) {
        detailCalls.push(path);
        return json({
          task: { ...laterSummary, ask: { verdict: "decide", asked_at: T2, outcome: "decide" }, decision_later: laterValue },
          decisions: [], rounds: [], criteria: [],
        });
      }
      if (path === "/api/v1/todos") return json({ todos: [] });
      return json({});
    });
    vi.stubGlobal("fetch", fetchMock);

    await refreshTodos();
    const first = getState().todos.find((t) => t.id === laterSummary.id);
    expect(first?.decision_later).toBeFalsy();
    expect(detailCalls).toHaveLength(1);

    // The user defers: the write stores decision_later outside the task row, so updated_at stays T2. The local
    // confirmed-write path (DecisionLater.saved -> putTodo) invalidates the detail cache before refresh.
    laterValue = { round_at: T2, later_until: "2026-12-23T08:00:00Z", receipt: "later_r1" };
    putTodo({ id: laterSummary.id, decision_later: laterValue } as Todo);
    await refreshTodos();

    const after = getState().todos.find((t) => t.id === laterSummary.id);
    expect(after?.decision_later?.receipt).toBe("later_r1");
    // The stale cached detail must not be reused: a second detail read happened.
    expect(detailCalls.length).toBeGreaterThanOrEqual(2);

    // Resume (DELETE decision-later): the server state is gone but the summary timestamp still does not move.
    laterValue = null;
    putTodo({ id: laterSummary.id, decision_later: undefined } as Todo);
    await refreshTodos();
    const resumed = getState().todos.find((t) => t.id === laterSummary.id);
    expect(resumed?.decision_later).toBeFalsy();
  });

  it("invalidates the detail cache when decision-dismiss writes land through the tasks API (#38691 P2)", async () => {
    const dismissSummary = {
      id: "todo_dismiss_1",
      manager: "assistant",
      title: "Dismissable review",
      phase: "needs_you",
      ask_pending: true,
      effective_direction_id: DIR_A,
      created_at: T1,
      updated_at: T2,
    };
    let review: unknown = null;
    const detailCalls: string[] = [];
    const fetchMock = vi.fn((url: string, init?: RequestInit) => {
      const u = new URL(url, "http://hub");
      const path = u.pathname;
      if (path === "/api/v1/tasks" && u.searchParams.get("filter") === "active") {
        return json({ tasks: [dismissSummary] });
      }
      if (path.includes("/decision-dismiss")) {
        return json({ review_at: T2, dismissal_id: "dismiss_1" });
      }
      if (path.includes("/decision-undo-dismiss")) {
        return json({ review_at: T2 });
      }
      if (path === "/api/v1/tasks") return json({ tasks: [] });
      if (path.startsWith("/api/v1/tasks/") && !path.includes("/timeline")) {
        detailCalls.push(`${init?.method ?? "GET"} ${path}`);
        return json({
          task: { ...dismissSummary, ask: { verdict: "decide", asked_at: T2, outcome: "decide" }, decision_review: review },
          decisions: [], rounds: [], criteria: [],
        });
      }
      if (path === "/api/v1/todos") return json({ todos: [] });
      return json({});
    });
    vi.stubGlobal("fetch", fetchMock);

    await refreshTodos();
    expect(detailCalls).toHaveLength(1);

    review = { review_at: T2, dismissal_id: "dismiss_1" };
    await dismissTaskDecision(dismissSummary.id, T2, "assistant");
    await refreshTodos();

    const row = getState().todos.find((t) => t.id === dismissSummary.id);
    expect(row?.decision_review?.dismissal_id).toBe("dismiss_1");
    expect(detailCalls.filter((c) => c.startsWith("GET"))).toHaveLength(2);
  });

  it("refetches details on the push-shaped invalidating refresh so cross-device writes are not masked (#38691 P2)", async () => {
    const remoteSummary = {
      id: "todo_remote_1",
      manager: "assistant",
      title: "Changed on another device",
      phase: "needs_you",
      ask_pending: true,
      effective_direction_id: DIR_A,
      created_at: T1,
      updated_at: T2,
    };
    let laterValue: unknown = null;
    const detailCalls: string[] = [];
    const fetchMock = vi.fn((url: string) => {
      const u = new URL(url, "http://hub");
      const path = u.pathname;
      if (path === "/api/v1/tasks" && u.searchParams.get("filter") === "active") {
        return json({ tasks: [remoteSummary] });
      }
      if (path === "/api/v1/tasks/revision") {
        return new Response("{}", { status: 404, headers: { "Content-Type": "application/json" } });
      }
      if (path === "/api/v1/tasks") return json({ tasks: [] });
      if (path.startsWith("/api/v1/tasks/") && !path.includes("/timeline")) {
        detailCalls.push(path);
        return json({
          task: { ...remoteSummary, ask: { verdict: "decide", asked_at: T2, outcome: "decide" }, decision_later: laterValue },
          decisions: [], rounds: [], criteria: [],
        });
      }
      if (path === "/api/v1/todos") return json({ todos: [] });
      return json({});
    });
    vi.stubGlobal("fetch", fetchMock);

    await refreshTodos();
    expect(detailCalls).toHaveLength(1);

    // A ordinary refresh still reuses the fresh cache (no N+1 storm).
    await refreshTodos();
    expect(detailCalls).toHaveLength(1);

    // Another device defers the decision; this tab only learns via the WS todos push. The push hook wired in
    // todosPushed calls refreshTodos({ invalidateDetails: true }); that option must drop the cache and refetch.
    laterValue = { round_at: T2, later_until: "2026-12-23T08:00:00Z", receipt: "later_remote" };
    await refreshTodos({ invalidateDetails: true });

    const row = getState().todos.find((t) => t.id === remoteSummary.id);
    expect(row?.decision_later?.receipt).toBe("later_remote");
    expect(detailCalls.length).toBeGreaterThanOrEqual(2);
  });


  it("surfaces quiet main-chat Core Tasks decisions without a legacy view end to end", async () => {
    const quietSummary = (id: string, extra: Record<string, unknown> = {}) => ({
      id,
      manager: "assistant",
      title: `Quiet ${id}`,
      phase: "needs_you",
      ask_pending: true,
      quiet: true,
      created_at: T1,
      updated_at: T2,
      ...extra,
    });
    const summaries = [
      quietSummary("todo_quiet_decide"),
      quietSummary("todo_quiet_review", { ask_pending: false }),
      quietSummary("todo_quiet_delivery"),
      quietSummary("todo_quiet_briefing"),
      quietSummary("todo_quiet_dismissed"),
      quietSummary("todo_quiet_later"),
      quietSummary("todo_quiet_permission", { needs: { kind: "tool", since: T2 } }),
      quietSummary("todo_quiet_escalated", { needs: { kind: "tool", since: T2 } }),
      quietSummary("todo_loud_permission", { quiet: false, needs: { kind: "tool", since: T2 } }),
    ];
    const details: Record<string, Record<string, unknown>> = {
      todo_quiet_decide: {
        ask: { verdict: "Ship the release?", asked_at: T2, outcome: "decide", question: "Which option?", options: [{ label: "A" }, { label: "B" }] },
        supervision: { supervisor: MAIN, state: "needs_user", reviews: [{ at: T2, verdict: "needs_user" }] },
      },
      todo_quiet_review: {
        supervision: { supervisor: MAIN, state: "needs_user", reviews: [{ at: T2, verdict: "needs_user", reason: "Card-less review" }] },
      },
      todo_quiet_delivery: {
        ask: { verdict: "Approve the release", asked_at: T2 },
        delivery: { state: "pr", unblock: "user", gate: "Merge the release" },
        supervision: { supervisor: MAIN, state: "user_check", reviews: [{ at: T2, verdict: "accepted" }] },
      },
      todo_quiet_briefing: {
        ask: { verdict: "Wait for the briefing", asked_at: T2, outcome: "decide", for_briefing: true },
        supervision: { supervisor: MAIN, state: "needs_user", reviews: [{ at: T2, verdict: "needs_user" }] },
      },
      todo_quiet_dismissed: {
        ask: { verdict: "Old decision", asked_at: T2, outcome: "decide" },
        decision_review: { review_at: T2, dismissal_id: "dis_1" },
        supervision: { supervisor: MAIN, state: "needs_user", reviews: [{ at: T2, verdict: "needs_user" }] },
      },
      todo_quiet_later: {
        ask: { verdict: "Later", asked_at: T2, outcome: "decide" },
        decision_later: { round_at: T2, later_until: "2099-01-01T00:00:00Z", receipt: "dl_1" },
        supervision: { supervisor: MAIN, state: "needs_user", reviews: [{ at: T2, verdict: "needs_user" }] },
      },
      todo_quiet_permission: { needs: { kind: "tool", since: T2 }, agents: [{ machine_id: "m1", session_id: "s_perm" }] },
      todo_quiet_escalated: { needs: { kind: "tool", since: T2 }, agents: [{ machine_id: "m1", session_id: "s_esc" }] },
      todo_loud_permission: { quiet: false, needs: { kind: "tool", since: T2 }, agents: [{ machine_id: "m1", session_id: "s_pub" }] },
    };
    const fetchMock = vi.fn((url: string) => {
      const u = new URL(url, "http://hub");
      const path = u.pathname;
      if (path === "/api/v1/tasks" && u.searchParams.get("filter") === "active") return json({ tasks: summaries });
      if (path === "/api/v1/tasks") return json({ tasks: [] });
      if (path.startsWith("/api/v1/tasks/") && !path.includes("/timeline")) {
        const id = path.split("/").pop() ?? "";
        const summary = summaries.find((s) => s.id === id);
        if (!summary) return json({ error: "task_not_found" }, { status: 404 });
        return json({
          task: { ...summary, origin: MAIN, agents: [], ...(details[id] ?? {}) },
          decisions: [], rounds: [], criteria: [],
        });
      }
      if (path === "/api/v1/todos") return json({ todos: [] });
      return json({});
    });
    vi.stubGlobal("fetch", fetchMock);
    await refreshTodos();

    const byId = new Map(getState().todos.map((t) => [t.id, t]));
    for (const id of ["todo_quiet_decide", "todo_quiet_review", "todo_quiet_delivery", "todo_quiet_briefing"]) {
      expect(byId.get(id)?.view).toBeUndefined();
      expect(byId.get(id)?.phase).toBe("needs_you");
    }
    expect(byId.get("todo_quiet_decide")?.quiet).toBe(true);
    expect(byId.get("todo_quiet_decide")?.ask?.outcome).toBe("decide");

    // #1731: quiet Core rows stay out of the global To-dos badge, while non-quiet needs_you rows count.
    expect(hubNeedsYou(byId.get("todo_quiet_decide")!, () => false)).toBe(false);
    expect(hubNeedsYou(byId.get("todo_loud_permission")!, () => false)).toBe(true);
    const badge = ownerNeeds(getState().todos, undefined, Date.parse(T2) + 1000);
    for (const id of ["todo_quiet_decide", "todo_quiet_review", "todo_quiet_delivery"]) expect(badge.has(id)).toBe(false);

    const permission = (id: string, session: string, extra: Partial<Interaction> = {}): Interaction => ({
      id, kind: "permission", machine_id: "m1", session_id: session, created_at: T2, tool_name: "Bash", ...extra,
    });
    const interactions = [
      permission("ix_perm", "s_perm"),
      permission("ix_esc", "s_esc", { delegate: { reason: "Owner approval required", recommend: "Allow" } }),
      permission("ix_pub", "s_pub"),
    ];
    const entries = assistantEntries({
      conversation: MAIN, main: MAIN, todos: getState().todos, sessions: [], interactions,
      plans: {}, feed: [], now: Date.parse(T2) + 1000,
    });
    const waiting = directUserWaiting(entries.needsYou);
    const waitingIds = waiting.filter((item) => item.kind === "task").map((item) => item.todo.id);
    expect([...waitingIds].sort()).toEqual([
      "todo_loud_permission",
      "todo_quiet_decide",
      "todo_quiet_delivery",
      "todo_quiet_escalated",
      "todo_quiet_review",
    ]);
    expect(directWaitingCount(waiting, [])).toBe(5);
    const byTask = new Map(waiting.filter((item) => item.kind === "task").map((item) => [item.todo.id, item.asks.map((ask) => ask.id)]));
    expect(byTask.get("todo_quiet_decide")).toEqual([]);
    expect(byTask.get("todo_quiet_review")).toEqual([]);
    expect(byTask.get("todo_quiet_delivery")).toEqual([]);
    expect(byTask.get("todo_quiet_escalated")).toEqual(["ix_esc"]);
    expect(byTask.get("todo_loud_permission")).toEqual(["ix_pub"]);
    expect(waitingIds).not.toContain("todo_quiet_briefing");
    expect(waitingIds).not.toContain("todo_quiet_dismissed");
    expect(waitingIds).not.toContain("todo_quiet_later");
    expect(waitingIds).not.toContain("todo_quiet_permission");

    const home = homeNeedsYouDecisions(getState().todos).map((t) => t.id);
    for (const id of ["todo_quiet_decide", "todo_quiet_review", "todo_quiet_delivery"]) expect(home).toContain(id);
    for (const id of ["todo_quiet_dismissed", "todo_quiet_later", "todo_quiet_permission", "todo_quiet_escalated", "todo_loud_permission"]) {
      expect(home).not.toContain(id);
    }
  });

  it("takes the waiting rows' cards from the list and reads no detail, push after push (#39368)", async () => {
    const card = (detail: typeof decisionDetail | typeof verifyDetail, version: string, extra = {}) => {
      const { notes: _long, ...task } = detail;
      return { id: detail.id, manager: "team", version, task: { ...task, notes_preview: "Pick one plan", ...extra } };
    };
    const stamped = [decisionSummary, verifySummary, workingSummary].map((row) => ({ ...row, manager: "team" }));
    let cards = [card(decisionDetail, "v1"), card(verifyDetail, "v1")];
    const asked: string[] = [];
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const u = new URL(url, "http://hub");
      asked.push(u.pathname + u.search);
      if (u.pathname === "/api/v1/tasks" && u.searchParams.get("filter") === "active") {
        return json({ tasks: stamped, ...(u.searchParams.get("cards") === "waiting" ? { cards } : {}) });
      }
      return json({ tasks: [], todos: [] });
    }));
    const row = (id: string) => getState().todos.find((t) => t.id === id);

    await refreshTodos();
    expect(row(decisionSummary.id)).toMatchObject({ manager: "team", origin: DIR_A, card_version: "v1", notes_preview: "Pick one plan", ask: { outcome: "decide" } });
    expect(row(verifySummary.id)).toMatchObject({ origin: MAIN, supervision: { state: "user_check" } });
    expect(row(workingSummary.id)?.card_version).toBeUndefined();
    expect(homeNeedsYouDecisions(getState().todos).map((t) => t.id)).toContain(decisionSummary.id);

    // another device puts the decision off: neither updated_at nor the summary moves, only the card
    cards = [card(decisionDetail, "v2", { decision_later: { round_at: T2, later_until: "2026-12-23T08:00:00Z", receipt: "later_remote" } }), cards[1]];
    await refreshTodos({ invalidateDetails: true });
    expect(row(decisionSummary.id)).toMatchObject({ card_version: "v2", decision_later: { receipt: "later_remote" } });
    expect(row(verifySummary.id)?.card_version).toBe("v1");
    expect(asked.filter((path) => path.startsWith("/api/v1/tasks/"))).toEqual([]);
  });

  it("reads the detail of a waiting row whose manager sends no card", async () => {
    const { fetchMock, detailCalls } = stubHubFetch();
    const answer = fetchMock.getMockImplementation()!;
    fetchMock.mockImplementation((url: string) => {
      const u = new URL(url, "http://hub");
      if (u.pathname !== "/api/v1/tasks" || u.searchParams.get("filter") !== "active") return answer(url);
      return json({ tasks: [decisionSummary, verifySummary], cards: [{ id: decisionSummary.id, manager: "assistant", version: "v1", task: decisionDetail }] });
    });
    await refreshTodos();
    expect(detailCalls).toEqual([verifySummary.id]);
    expect(getState().todos.map((t) => t.supervision?.state)).toEqual(["needs_user", "user_check"]);
  });
});
