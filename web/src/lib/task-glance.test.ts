// The at-a-glance card's words for each state (#38647), read from a To-dos row (the side panel) and from a Core task (the
// Tasks page). The two must say the same thing of the same state. Synthetic data only.
import { describe, expect, it } from "vitest";
import { coreTaskGlance, rowGlance, type CoreGlanceFacts } from "../features/tasks/glance";
import { coreDetailRow } from "../features/tasks/todo-reads";
import { t } from "../i18n";
import type { TaskDetailRow } from "../features/tasks/types";
import type { PlanTask } from "./feed";
import { GLANCE_QUIET_MS, glanceWhoEngine, todoGlance, type TaskGlance, type TodoGlanceFacts } from "./task-glance";
import type { Todo } from "./todos";
import type { Session } from "./types";

const NOW = Date.parse("2026-12-23T12:00:00Z");
const iso = (minutesAgo: number) => new Date(NOW - minutesAgo * 60_000).toISOString();

const machines = [
  { id: "m1", name: "Mac Studio", online: true },
  { id: "m2", name: "Office Linux", online: false, last_seen: iso(40) },
];
const agent = { machine_id: "m1", session_id: "s1", linked_at: iso(60), title: "Refund API", cwd: "/srv/order-service", agent: "claude" };
const session = { machine_id: "m1", session_id: "s1", agent: "claude", model: "claude-sonnet-4-5", status: "working", activity_at: iso(2), updated_at: iso(2) } as unknown as Session;
const planned = { title: "Refund API", prompt: "", machine: "m2", cwd: "/srv/order-service", launcher: "claude", model: "claude-sonnet-4-5" } as PlanTask;
const criteria = ["One", "Two", "Three"];
const supervision = (over: object = {}) => ({ supervisor: "conv1", done_when: criteria, criteria: [{ criterion: "One", state: "met" as const }], ...over });

function panel(todo: Partial<Todo>, facts: Partial<TodoGlanceFacts> = {}): TaskGlance {
  const row = { id: "t1", title: "Refund API", notes: "", done_at: null, created_at: iso(600), updated_at: iso(5), agents: [], ...todo } as unknown as Todo;
  return todoGlance(row, { now: NOW, machines, session: () => undefined, status: "not_started", ...facts });
}

function page(task: Partial<TaskDetailRow>, facts: Partial<CoreGlanceFacts> = {}, list = criteria): TaskGlance {
  const row = { id: "t1", manager: "assistant", title: "Refund API", phase: "idle", updated_at: iso(5), created_at: iso(600), notes: "", quiet: false, agents: [], done_at: null, ...task } as unknown as TaskDetailRow;
  return coreTaskGlance(row, list.map((criterion, i) => ({ criterion, state: i ? "pending" : "met" })), { now: NOW, machines, session: () => undefined, ...facts });
}

const live = { lead: session, session: () => session };
const view = (reason: string, over: object = {}) => ({ view: { phase: "working", section: "working", reason, rank: 0, ...over } }) as unknown as Partial<Todo>;

describe("the same state says the same words in the side panel and on the Tasks page", () => {
  const cases: [string, TaskGlance, TaskGlance, { text: string; tone: string }][] = [
    ["nobody has it", panel({}), page({}), { text: "还没交给 Agent", tone: "idle" }],
    ["planned, not started", panel({ plan_id: "p1" }), page({ plan_id: "p1", idle: { reason: "not_started" } }), { text: "还没开始", tone: "idle" }],
    ["in the queue", panel(view("queued"), { status: "queued" }), page({ idle: { reason: "queued" } }), { text: "没开始：在排队", tone: "idle" }],
    ["its Agent is starting", panel(view("starting", { since: iso(3) }), { starting: true }), page({ phase: "working", working: { reason: "starting", since: iso(3) } }), { text: "正在启动 Agent…", tone: "working" }],
    ["waits for another task",
      panel({ wait: { kind: "todo_handoff", waiting_on: "统一错误码", handoff_todo_id: "t0", since: iso(180) } as Todo["wait"] }),
      page({ phase: "waiting", wait: { kind: "dependency", blocked_by: [{ id: "t0", title: "统一错误码" }] } } as Partial<TaskDetailRow>),
      { text: "没开始：等「统一错误码」完成", tone: "idle" }],
    ["working, with steps",
      panel({ agents: [agent], supervision: supervision({ progress: { kind: "progress", step: 3, steps: 8, text: "Paging" } }) }, { status: "working", ...live }),
      page({ phase: "working", working: { reason: "running" }, agents: [agent], supervision: supervision({ progress: { kind: "progress", step: 3, steps: 8, text: "Paging" } }) }, live),
      { text: "正在做 · 第 3 / 8 步", tone: "working" }],
    ["its background work runs", panel({ agents: [agent], ...view("background") }, { status: "waiting", ...live }), page({ phase: "working", working: { reason: "background" }, agents: [agent] }, live), { text: "在等后台任务跑完", tone: "idle" }],
    ["its report is being checked", panel({ agents: [agent], supervision: supervision({ state: "pending_review" }) }, { status: "follow_up", ...live }), page({ phase: "working", working: { reason: "reviewing" }, agents: [agent] }, live), { text: "做完了，助手在逐条核对", tone: "working" }],
    ["its plan waits for the owner",
      panel({ agents: [agent], ...view("agent_asks", { phase: "needs_you", section: "needs_you", since: iso(3), asks: [{ id: "a", kind: "plan", home: "run" }] }) }, { status: "needs_you", ...live }),
      page({ phase: "needs_you", needs: { kind: "plan", since: iso(3) }, agents: [agent] }, live), { text: "等你：批准它的计划", tone: "attention" }],
    ["the owner checks the result", panel({ agents: [agent], supervision: supervision({ state: "user_check" }) }, live), page({ phase: "pending_review", agents: [agent] }, live), { text: "等你验收", tone: "attention" }],
    ["its Agent did not start",
      panel({ start_error: "missing", done_at: iso(10) }, { status: "failed", failure: "那台电脑上没有这个文件夹" }),
      page({ start_error: "missing", idle: { reason: "start_failed", since: iso(10) } }, { failure: "那台电脑上没有这个文件夹" }),
      { text: "没启动起来：那台电脑上没有这个文件夹", tone: "danger" }],
    ["its computer is away", panel({ agents: [{ ...agent, machine_id: "m2" }] }, { status: "follow_up" }), page({ idle: { reason: "computer_offline" }, agents: [{ ...agent, machine_id: "m2" }] }), { text: "卡住：Office Linux 没连上", tone: "danger" }],
    ["its Agents stopped", panel({ agents: [agent] }, { status: "follow_up" }), page({ idle: { reason: "stopped" }, agents: [agent] }), { text: "停下了，没有 Agent 在做", tone: "idle" }],
    ["a round finished", panel({ agents: [agent] }, { status: "unread", ...live }), page({ idle: { reason: "finished" }, agents: [agent] }, live), { text: "这一轮做完了，还没标记完成", tone: "success" }],
  ];
  it.each(cases)("%s", (_, side, full, want) => {
    for (const got of [side, full]) {
      expect(got.status.text).toBe(want.text);
      expect(got.status.tone).toBe(want.tone);
    }
  });

  it("keeps a completed round visible when the detail retains a follow-up start error (#39513)", () => {
    const got = page({ start_error: "readonly_unsupported", idle: { reason: "finished" } });
    expect(got.state).toBe("finished");
    expect(got.status.tone).toBe("success");
    expect(page({ start_error: "launcher_missing", idle: { reason: "start_failed" } }).state).toBe("start_failed");
  });

  it("does not turn a legacy follow-up failure timestamp into a completed glance", () => {
    const got = panel({
      start_error: "readonly_unsupported",
      done_at: iso(1),
      agents: [agent],
      ...view("finished_unseen", { phase: "ready", section: "just_finished" }),
    }, { status: "follow_up" });
    expect(got.state).toBe("finished");
  });

  it("keeps a needs-you prior round when no ask accompanies the retained start error", () => {
    const got = page({ phase: "needs_you", start_error: "readonly_unsupported", agents: [agent] });
    expect(got.state).toBe("needs_you");
    expect(got.status.text).not.toContain("没启动起来");
    expect(page({ phase: "needs_you", needs: { kind: "retry" }, start_error: "refused" }).state).toBe("start_failed");
  });

  it("keeps a legacy needs_you initial failure summary without prior-round evidence", () => {
    for (const needs of [undefined, { kind: "retry" as const }]) {
      const got = page({ phase: "needs_you", needs, start_error: "launcher_missing" }, { failure: "The launcher is unavailable" });
      expect(got.state).toBe("start_failed");
      expect(got.status.text).toBe("没启动起来：The launcher is unavailable");
    }
    expect(page({ phase: "needs_you", start_error: "launcher_missing", failed_start_superseded: true }).state).toBe("needs_you");
    expect(page({ phase: "needs_you", needs: { kind: "question" }, start_error: "launcher_missing" }).state).toBe("needs_you");
  });

  it("completed and cancelled say when, and have no deadline", () => {
    const at = iso(60);
    for (const got of [panel({ done_at: at, due_at: iso(120) }), page({ phase: "done", done_at: at, due_at: iso(120) })]) {
      expect(got.status.text).toMatch(/^已完成 · /);
      expect(got.due).toBeUndefined();
    }
    for (const got of [panel({ done_at: at, cancelled_at: at }), page({ phase: "cancelled", cancelled_at: at })]) expect(got.status.text).toMatch(/^已取消 · /);
  });
});

describe("a side panel's row built from a Core task", () => {
  const waitsFor = (n: number) => ({ kind: "dependency", reason: "Held", blocked_by: ["Error codes", "Test data"].slice(0, n).map((title, i) => ({ id: `t${i + 2}`, title })) });
  it.each([
    ["waiting for one task", { phase: "waiting", wait: waitsFor(1) }],
    ["waiting for two", { phase: "waiting", wait: waitsFor(2) }],
    ["waiting for a person", { phase: "waiting", wait: { kind: "user", reason: "The client's answer" }, agents: [agent] }],
    ["working", { phase: "working", working: { reason: "running" }, agents: [agent] }],
    ["starting", { phase: "working", working: { reason: "starting", since: iso(1) } }],
    ["asked a question", { phase: "needs_you", needs: { kind: "question", since: iso(9) }, agents: [agent] }],
    ["to be verified", { phase: "pending_review" }],
    ["queued", { phase: "idle", idle: { reason: "queued" }, plan_id: "p1" }],
    ["offline", { phase: "idle", idle: { reason: "computer_offline" }, agents: [{ ...agent, machine_id: "m2" }] }],
    ["done", { phase: "done", done_at: iso(30) }],
  ])("%s: says what the Tasks page says", (_, over) => {
    const detail = { id: "t1", manager: "assistant", title: "Refund API", updated_at: iso(5), created_at: iso(600), notes: "", quiet: false, agents: [], done_at: null, supervision: supervision(), ...over } as unknown as TaskDetailRow;
    const facts = { now: NOW, machines, session: () => undefined };
    const row = rowGlance(coreDetailRow(detail)!, { ...facts, status: "not_started" });
    expect(row).toEqual(coreTaskGlance(detail, criteria.map((criterion, i) => ({ criterion, state: i ? "pending" : "met" })), facts));
  });
  it("shows a plan being started before the task itself says so, and never over what it waits for", () => {
    const row = (over: object) => rowGlance({ id: "t1", title: "Refund API", created_at: iso(9), updated_at: iso(5), phase: "idle", ...over } as unknown as Todo, { now: NOW, machines, session: () => undefined, status: "not_started", starting: true });
    expect(row({}).state).toBe("starting");
    expect(row({ phase: "waiting", wait: waitsFor(1) }).state).toBe("prerequisite");
  });
});

it("a Core task parked on another one's result names it on the side panel's wait, from its supervision", () => {
  const handoff = { todo_id: "t2", title: "Error codes", check: "The contract" };
  const parked = (over: object = {}) => coreDetailRow({ id: "t1", manager: "assistant", title: "Refund API", phase: "waiting", updated_at: iso(5), created_at: iso(600), notes: "", quiet: false, agents: [], done_at: null,
    wait: { kind: "dependency", reason: "Held" }, supervision: supervision({ state: "parked", parked: { reason: "Held", waiting_on: "todo_handoff", handoff } }), ...over } as unknown as TaskDetailRow)!.wait;
  expect(parked()).toMatchObject({ kind: "todo_handoff", handoff_todo_id: "t2", waiting_on: "Error codes", wake_condition: "The contract", reason: "Held" });
  // a recorded prerequisite is what the task itself says it waits for; a review that is no longer parked says nothing
  expect(parked({ wait: { kind: "dependency", blocked_by: [{ id: "t9", title: "Test data" }] } })).toMatchObject({ handoff_todo_id: "t9", waiting_on: "Test data" });
  expect(parked({ supervision: supervision({ state: "working", parked: { reason: "Held", waiting_on: "todo_handoff", handoff } }) })?.handoff_todo_id).toBeUndefined();
});

describe("what the card leaves out rather than guess", () => {
  it("says a review is under way only when a report is under review, not whenever Persona works on it", () => {
    const own = panel({ agents: [agent], ...view("persona_working") }, { status: "waiting", ...live });
    expect(own.state).toBe("working");
    expect(own.status.text).toBe(page({ phase: "working", working: { reason: "running" }, agents: [agent] }, live).status.text);
    expect(panel({ agents: [agent], supervision: supervision({ state: "pending_review" }), ...view("persona_working") }, live).state).toBe("reviewing");
  });
  it.each([
    ["C:\\Users\\me\\code\\app", "app"], ["\\\\share\\work\\app\\", "app"], ["/srv/order-service/", "order-service"], ["/srv/a\\b", "a\\b"],
  ])("names the folder of %s", (cwd, folder) => {
    expect(page({ phase: "working", agents: [{ ...agent, cwd }] }).who?.folder).toBe(folder);
  });
  it("names who will do it from the task itself, the same on both pages", () => {
    const detail = { phase: "idle", idle: { reason: "not_started" }, planned_run: { machine_id: "m2", runtime: "claude", model: "claude-sonnet-4-5" } } as Partial<TaskDetailRow>;
    const who = page(detail).who;
    expect(who).toMatchObject({ runtime: "Claude Code", machine: "Office Linux", offline: true, planned: "will" });
    expect(who?.model).toBeTruthy();
    const row = coreDetailRow({ id: "t1", manager: "assistant", title: "Refund API", updated_at: iso(5), created_at: iso(600), notes: "", quiet: false, agents: [], done_at: null, ...detail } as TaskDetailRow)!;
    expect(rowGlance(row, { now: NOW, machines, session: () => undefined, status: "not_started" }).who).toEqual(who);
    // no model named: none written; the start failed: who was to do it; an Agent works on it: that Agent; an older manager: nobody
    expect(page({ planned_run: { machine_id: "m1" as never, runtime: "codex" as never } }).who).toMatchObject({ runtime: "Codex", model: undefined });
    expect(page({ ...detail, phase: "needs_you", needs: { kind: "retry" }, start_error: "refused" }).who?.planned).toBe("was");
    expect(page({ ...detail, agents: [agent] }).who?.planned).toBeUndefined();
    expect(page({ phase: "idle", idle: { reason: "not_started" }, plan_id: "p1" }).who).toBeUndefined();
  });
  it("names nobody to come on a closed task, though its plan did", () => {
    expect(panel({ done_at: iso(5) }, { planned }).who).toBeUndefined();
    expect(panel({ cancelled_at: iso(5) }, { planned }).who).toBeUndefined();
    expect(panel({}, { planned }).who?.planned).toBe("will");
  });
  it("does not take what it cannot read for a task nobody started", () => {
    expect(page({ phase: "someday_new" as never }).status.text).toBe(t("tasks-core.phase_unknown"));
    expect(page({ phase: "idle", agents: [agent] }).state).toBe("stopped");
  });
  it("an Agent that never started has not begun the task", () => {
    const never = [{ ...agent, start_error: "refused" }];
    const wait = { kind: "dependency", blocked_by: [{ id: "t2", title: "Error codes" }] } as never;
    expect(page({ phase: "waiting", wait, agents: never }).status.text).toBe(page({ phase: "waiting", wait }).status.text);
  });
  it("a failed start only the manager's view reports is one", () => {
    expect(panel(view("failed_start", { section: "needs_you" })).state).toBe("start_failed");
  });
  it("says only that the owner is needed for an ask this build does not know", () => {
    const row = page({ phase: "needs_you", needs: { kind: "someday_new" as never, since: iso(3) }, agents: [agent] }, live);
    expect(row.status.text).toBe(page({ phase: "needs_you", agents: [agent] }, live).status.text);
    expect(row.status.text).not.toContain("someday");
  });
  it("names who will do it from the plan, and nobody without one", () => {
    expect(panel({ plan_id: "p1" }, { planned }).who).toEqual({ runtime: "Claude Code", model: "Sonnet 4.5", machine: "Office Linux", offline: true, folder: "order-service", more: 0, planned: "will" });
    expect(panel({ start_error: "x", done_at: iso(1) }, { status: "failed", planned }).who?.planned).toBe("was");
    expect(panel({ plan_id: "p1" }, { planned: { ...planned, model: undefined } }).who?.model).toBeUndefined();
    expect(panel({}).who).toBeUndefined();
    expect(page({ plan_id: "p1" }).who).toBeUndefined();
  });

  it("names the engine without a model when no session is at hand", () => {
    expect(panel({ agents: [agent] }, { status: "follow_up" }).who).toEqual({ runtime: "Claude Code", model: undefined, machine: "Mac Studio", offline: undefined, folder: "order-service", more: 0 });
    expect(page({ phase: "working", agents: [agent, { ...agent, session_id: "s2" }] }, live).who).toMatchObject({ runtime: "Claude Code", model: "Sonnet 4.5", more: 1 });
  });

  it("says when it was last reported, never that it is active, without a live session", () => {
    const progress = { kind: "progress" as const, step: 3, steps: 8, text: "Paging", at: iso(6) };
    expect(page({ phase: "working", agents: [agent], supervision: supervision({ progress }) }).status.detail).toBe("Paging · 6分钟前汇报");
    expect(page({ phase: "working", agents: [agent], supervision: supervision({ progress }) }, live).status.detail).toBe("Paging · 2分钟前有动静");
  });

  it("an older manager's phase alone reads plainly", () => {
    expect(page({ phase: "working", agents: [agent] }).status.text).toBe("正在做");
    expect(page({ phase: "needs_you", agents: [agent] }).status.text).toBe("需要你");
    expect(page({ phase: "waiting", agents: [agent] }).status.text).not.toContain("没开始");
  });
});

it("a running task quiet for long says so instead of its step", () => {
  const quiet = { ...session, activity_at: new Date(NOW - GLANCE_QUIET_MS - 5 * 60_000).toISOString() } as Session;
  const got = page({ phase: "working", agents: [agent], supervision: supervision({ progress: { kind: "progress", step: 5, steps: 8, text: "Integration tests" } }) }, { lead: quiet, session: () => quiet });
  expect(got.status).toMatchObject({ text: "正在做 · 25 分钟没有动静", detail: "第 5 / 8 步 · Integration tests", icon: "clock" });
});

it("counts criteria and words the deadline by how near it is", () => {
  expect(panel({ supervision: supervision() }).checks).toEqual({ met: 1, total: 3 });
  expect(page({}).checks).toEqual({ met: 1, total: 3 });
  expect(page({}, {}, []).checks).toBeUndefined();
  expect(page({ due_at: iso(120) }).due).toEqual({ text: "已过截止 2 小时", over: true });
  expect(page({ due_at: iso(-180) }).due).toEqual({ text: "还剩 3 小时", over: false });
  expect(page({ due_at: iso(-3 * 1440) }).due).toEqual({ text: "12月26日 截止", over: false });
  expect(panel({}).due).toBeUndefined();
});

describe("deadline while a task waits", () => {
  const futureUntil = new Date(NOW + 2 * 86_400_000).toISOString();
  const pastUntil = new Date(NOW - 2 * 3_600_000).toISOString();

  it("keeps a future scheduled wait from reading as overdue on the side panel and Tasks page", () => {
    const wait = { kind: "date" as const, until: futureUntil, wake_at: futureUntil, waiting_on: "1月1日复查" };
    const side = panel({ due_at: iso(120), wait }, { status: "waiting" });
    expect(side.due).toMatchObject({ over: false, held: true });
    expect(side.due?.text).toContain("原截止");
    expect(side.due?.originalText).toBe(t("task-glance.due_over", { age: "2 小时" }));

    const full = page({ phase: "waiting", due_at: iso(120), wait });
    expect(full.due).toMatchObject({ over: false, held: true });
  });

  it("still marks an expired scheduled wait as overdue", () => {
    const wait = { kind: "date" as const, until: pastUntil, wake_at: pastUntil };
    expect(panel({ due_at: iso(120), wait }, { status: "waiting" }).due).toEqual({ text: "已过截止 2 小时", over: true });
    expect(page({ phase: "waiting", due_at: iso(120), wait }).due).toEqual({ text: "已过截止 2 小时", over: true });
  });

  it("keeps a deadline overdue when there is no active wait, including an owner-requested task row", () => {
    // owner_requested records who requested the task, not who set its due time; without an active wait the deadline
    // remains the conservative overdue signal.
    const ownerRequested = panel({ due_at: iso(120), owner_requested: true }, { status: "follow_up" });
    expect(ownerRequested.due).toEqual({ text: "已过截止 2 小时", over: true });
    expect(page({ due_at: iso(120) }).due).toEqual({ text: "已过截止 2 小时", over: true });
  });
});

it("an unconfirmed criterion reads the same in the side panel and on the Tasks page, in every language", async () => {
  for (const language of ["en", "zh-Hans", "ja"]) {
    const review = (await import(`../i18n/locales/${language}/criterion-review.json`)).default as Record<string, string>;
    const tasks = (await import(`../i18n/locales/${language}/tasks-core.json`)).default as Record<string, string>;
    expect(review.acceptance_open, language).toBe(tasks.criterion_unchecked);
  }
});

describe("planned role, runtime, model, and reasoning effort on unstarted tasks (#42252)", () => {
  it("extracts role, runtime, model, and reasoning effort from a resolved plan task", () => {
    const rich = {
      title: "Refund API",
      prompt: "",
      machine: "m1",
      cwd: "/srv/order-service",
      tier: "dev",
      launcher: "codex",
      resolved: {
        runtime: "codex",
        model: "gpt-5.4",
        effort: "medium",
        preset: "dev",
        sources: { model: "preset", effort: "preset" },
      },
    } as PlanTask;
    const who = panel({ plan_id: "p1" }, { planned: rich }).who;
    expect(who).toEqual({
      role: "@dev",
      runtime: "Codex",
      model: "GPT-5.4",
      effort: "Medium",
      machine: "Mac Studio",
      offline: undefined,
      folder: "order-service",
      more: 0,
      planned: "will",
    });
    expect(glanceWhoEngine(who!)).toBe("@dev · Codex · GPT-5.4 (Medium)");
  });

  it("formats partial fields cleanly without stray separators or empty parentheses", () => {
    expect(glanceWhoEngine({ role: "@dev", runtime: "Codex", model: "GPT-5.4" })).toBe("@dev · Codex · GPT-5.4");
    expect(glanceWhoEngine({ runtime: "Codex", model: "GPT-5.4", effort: "High" })).toBe("Codex · GPT-5.4 (High)");
    expect(glanceWhoEngine({ role: "@fast", runtime: "Codex", effort: "Low" })).toBe("@fast · Codex (Low)");
    expect(glanceWhoEngine({ role: "@dev", runtime: "Codex" })).toBe("@dev · Codex");
    expect(glanceWhoEngine({ runtime: "Codex" })).toBe("Codex");
    expect(glanceWhoEngine({ runtime: "Codex", model: "", effort: "" })).toBe("Codex");
    expect(glanceWhoEngine({ runtime: "Codex", model: "GPT-5.4 (Medium)", effort: "Medium" })).toBe("Codex · GPT-5.4 (Medium)");
  });

  it("omits launcher-default or placeholder models and efforts instead of guessing", () => {
    const launcherDefault = {
      title: "Refund API",
      prompt: "",
      machine: "m1",
      cwd: "/srv/order-service",
      launcher: "codex",
      resolved: {
        runtime: "codex",
        model: "gpt-5.4",
        effort: "high",
        sources: { model: "launcher_default", effort: "launcher_default" },
      },
    } as PlanTask;
    const who = panel({ plan_id: "p1" }, { planned: launcherDefault }).who;
    expect(who).toMatchObject({ runtime: "Codex", model: undefined });
    expect(who?.role).toBeUndefined();
    expect(who?.effort).toBeUndefined();
    expect(glanceWhoEngine(who!)).toBe("Codex");

    const placeholders = {
      title: "Refund API",
      prompt: "",
      machine: "m1",
      cwd: "/srv/order-service",
      launcher: "codex",
      model: "default",
      effort: "auto",
    } as PlanTask;
    const whoPlaceholders = panel({ plan_id: "p1" }, { planned: placeholders }).who;
    expect(whoPlaceholders?.model).toBeUndefined();
    expect(whoPlaceholders?.effort).toBeUndefined();
    expect(glanceWhoEngine(whoPlaceholders!)).toBe("Codex");
  });

  const planOf = (over: Omit<Partial<PlanTask>, "dispatch"> & { dispatch?: Partial<NonNullable<PlanTask["dispatch"]>> }) =>
    ({ title: "Refund API", prompt: "", machine: "m1", cwd: "/srv/order-service", ...over }) as PlanTask;

  it("does not infer a role from requested_preset, dispatch.tier, or tier when planned.resolved omits preset", () => {
    const whoNoRole = panel({ plan_id: "p1" }, {
      planned: planOf({ tier: "dev", launcher: "claude", dispatch: { tier: "dev", launcher: "claude" }, resolved: { runtime: "codex", requested_preset: "requested" } }),
    }).who;
    expect(whoNoRole?.role).toBeUndefined();
    expect(whoNoRole?.runtime).toBe("Codex");
    expect(glanceWhoEngine(whoNoRole!)).toBe("Codex");

    const blankRole = planOf({ tier: "fast", dispatch: { tier: "dev" }, resolved: { runtime: "codex", preset: "   ", requested_preset: "requested" } });
    expect(panel({ plan_id: "p1" }, { planned: blankRole }).who?.role).toBeUndefined();
  });

  it("does not resurrect stale dispatch or plan models when planned.resolved uses launcher_default or omits model", () => {
    const whoDefaultModel = panel({ plan_id: "p1" }, {
      planned: planOf({
        launcher: "codex",
        model: "claude-opus-4-6",
        dispatch: { model: "claude-opus-4-6", actual_model: "claude-opus-4-6" },
        resolved: { runtime: "codex", model: "gpt-5.4", wire_model: "gpt-5.4", actual_model: "gpt-5.4", sources: { model: "launcher_default" } },
      }),
    }).who;
    expect(whoDefaultModel?.model).toBeUndefined();
    expect(glanceWhoEngine(whoDefaultModel!)).toBe("Codex");

    const whoOmittedModel = panel({ plan_id: "p1" }, {
      planned: planOf({
        launcher: "codex",
        model: "claude-opus-4-6",
        dispatch: { model: "claude-opus-4-6", actual_model: "claude-opus-4-6" },
        resolved: { runtime: "codex", preset: "dev" },
      }),
    }).who;
    expect(whoOmittedModel?.model).toBeUndefined();
    expect(glanceWhoEngine(whoOmittedModel!)).toBe("@dev · Codex");

    const explicitWire = planOf({ launcher: "codex", resolved: { runtime: "codex", wire_model: "gpt-5.4", sources: { model: "explicit" } } });
    expect(panel({ plan_id: "p1" }, { planned: explicitWire }).who?.model).toBe("GPT-5.4");
  });

  it("does not resurrect dropped or launcher_default efforts from dispatch or plan fields", () => {
    const whoDefaultEffort = panel({ plan_id: "p1" }, {
      planned: planOf({
        launcher: "codex",
        effort: "high",
        dispatch: { effort: "high" },
        resolved: { runtime: "codex", effort: "high", wire_effort: "high", sources: { effort: "launcher_default" } },
      }),
    }).who;
    expect(whoDefaultEffort?.effort).toBeUndefined();
    expect(glanceWhoEngine(whoDefaultEffort!)).toBe("Codex");

    const whoDroppedEffort = panel({ plan_id: "p1" }, {
      planned: planOf({
        launcher: "codex",
        effort: "high",
        dispatch: { effort: "high" },
        resolved: { runtime: "codex", model: "gpt-5.4", sources: { model: "preset" } },
      }),
    }).who;
    expect(whoDroppedEffort?.model).toBe("GPT-5.4");
    expect(whoDroppedEffort?.effort).toBeUndefined();
    expect(glanceWhoEngine(whoDroppedEffort!)).toBe("Codex · GPT-5.4");
  });

  it("keeps planned.resolved authoritative for runtime and avoids falling back to stale launchers", () => {
    const unknownRuntime = planOf({ launcher: "claude", dispatch: { launcher: "claude" }, resolved: { runtime: "unknown", legacy_launcher: "codex" } });
    expect(panel({ plan_id: "p1" }, { planned: unknownRuntime }).who?.runtime).toBe("Codex");

    const whoOmittedRuntime = panel({ plan_id: "p1" }, {
      planned: planOf({ launcher: "claude", dispatch: { launcher: "claude" }, resolved: { preset: "dev" } }),
    }).who;
    expect(whoOmittedRuntime?.runtime).toBe("");
    expect(whoOmittedRuntime?.role).toBe("@dev");
    expect(glanceWhoEngine(whoOmittedRuntime!)).toBe("@dev");
  });

  it("falls back to dispatch and plan fields for older plans without a resolved snapshot", () => {
    const whoDispatch = panel({ plan_id: "p1" }, {
      planned: planOf({
        tier: "fast", launcher: "claude", model: "claude-sonnet-4-5", effort: "low",
        dispatch: { tier: "dev", launcher: "codex", model: "gpt-5.4", effort: "medium" },
      }),
    }).who;
    expect(whoDispatch).toMatchObject({ role: "@dev", runtime: "Codex", model: "GPT-5.4", effort: "Medium" });
    expect(glanceWhoEngine(whoDispatch!)).toBe("@dev · Codex · GPT-5.4 (Medium)");

    const whoPlanOnly = panel({ plan_id: "p1" }, {
      planned: planOf({ tier: "fast", launcher: "claude", model: "claude-sonnet-4-5", effort: "low" }),
    }).who;
    expect(whoPlanOnly).toMatchObject({ role: "@fast", runtime: "Claude Code", model: "Sonnet 4.5", effort: "Low" });
    expect(glanceWhoEngine(whoPlanOnly!)).toBe("@fast · Claude Code · Sonnet 4.5 (Low)");
  });

  it("merges cached plan details with planned_run on Core task detail and falls back cleanly for older hubs", () => {
    const rich = {
      title: "Refund API",
      prompt: "",
      machine: "m1",
      cwd: "/srv/order-service",
      tier: "fast",
      effort: "low",
      resolved: {
        runtime: "codex",
        model: "gpt-5.4",
        effort: "low",
        preset: "fast",
        sources: { model: "preset", effort: "preset" },
      },
    } as PlanTask;
    const fromCoreWithPlan = page(
      { phase: "waiting", wait: { kind: "dependency", blocked_by: [{ id: "t0", title: "Setup" }] } as never, planned_run: { machine_id: "m1" as never, runtime: "codex" as never } },
      { planned: rich },
    );
    expect(fromCoreWithPlan.who).toMatchObject({
      role: "@fast",
      runtime: "Codex",
      model: "GPT-5.4",
      effort: "Low",
      planned: "will",
    });

    const olderHub = page({ planned_run: { machine_id: "m1" as never, runtime: "codex" as never } });
    expect(olderHub.who).toMatchObject({ runtime: "Codex", model: undefined, planned: "will" });
    expect(olderHub.who?.role).toBeUndefined();
    expect(olderHub.who?.effort).toBeUndefined();
    expect(glanceWhoEngine(olderHub.who!)).toBe("Codex");
  });

  it("renders full role, runtime, model, and effort from planned_run alone without feed plan cache", () => {
    const fullRun = {
      machine_id: "m1" as never,
      runtime: "codex",
      model: "gpt-5.4",
      preset: "dev",
      effort: "medium",
    };
    const unstarted = page({ phase: "idle", idle: { reason: "not_started" }, planned_run: fullRun });
    expect(unstarted.who).toEqual({
      role: "@dev",
      runtime: "Codex",
      model: "GPT-5.4",
      effort: "Medium",
      machine: "Mac Studio",
      offline: undefined,
      folder: undefined,
      more: 0,
      planned: "will",
    });
    expect(glanceWhoEngine(unstarted.who!)).toBe("@dev · Codex · GPT-5.4 (Medium)");

    const row = coreDetailRow({
      id: "t1",
      manager: "assistant",
      title: "Refund API",
      phase: "idle",
      idle: { reason: "not_started" },
      updated_at: iso(5),
      created_at: iso(600),
      notes: "",
      quiet: false,
      agents: [],
      done_at: null,
      planned_run: fullRun,
    } as unknown as TaskDetailRow)!;
    expect(rowGlance(row, { now: NOW, machines, session: () => undefined, status: "not_started" }).who).toEqual(unstarted.who);

    const waiting = page({
      phase: "waiting",
      wait: { kind: "dependency", blocked_by: [{ id: "t0", title: "Setup" }] } as never,
      planned_run: fullRun,
    });
    expect(waiting.who).toEqual(unstarted.who);

    const queued = page({ phase: "idle", idle: { reason: "queued" }, planned_run: fullRun });
    expect(queued.who).toEqual(unstarted.who);

    const failed = page({ phase: "needs_you", needs: { kind: "retry" }, start_error: "refused", planned_run: fullRun });
    expect(failed.who).toMatchObject({ role: "@dev", runtime: "Codex", model: "GPT-5.4", effort: "Medium", planned: "was" });

    expect(page({ phase: "done", done_at: iso(5), planned_run: fullRun }).who).toBeUndefined();
    expect(page({ phase: "cancelled", cancelled_at: iso(5), planned_run: fullRun }).who).toBeUndefined();
    const liveWho = page({ phase: "working", agents: [agent], planned_run: fullRun }, live).who;
    expect(liveWho).toMatchObject({ runtime: "Claude Code", model: "Sonnet 4.5" });
    expect(liveWho?.planned).toBeUndefined();
    expect(liveWho?.role).toBeUndefined();
    expect(liveWho?.effort).toBeUndefined();
  });

  it("handles partial fields, role-only planned_run, normalization, and placeholder effort filtering", () => {
    const presetAndRuntime = page({ planned_run: { machine_id: "m1" as never, runtime: "codex", preset: " @Dev " } });
    expect(presetAndRuntime.who).toMatchObject({ role: "@dev", runtime: "Codex", model: undefined });
    expect(presetAndRuntime.who?.effort).toBeUndefined();
    expect(glanceWhoEngine(presetAndRuntime.who!)).toBe("@dev · Codex");

    const noPreset = page({ planned_run: { machine_id: "m1" as never, runtime: "codex", model: "gpt-5.4", effort: "  HIGH  " } });
    expect(noPreset.who).toMatchObject({ runtime: "Codex", model: "GPT-5.4", effort: "High" });
    expect(noPreset.who?.role).toBeUndefined();
    expect(glanceWhoEngine(noPreset.who!)).toBe("Codex · GPT-5.4 (High)");

    const noModel = page({ planned_run: { machine_id: "m1" as never, runtime: "codex", preset: "fast", effort: "xhigh" } });
    expect(noModel.who).toMatchObject({ role: "@fast", runtime: "Codex", model: undefined, effort: "XHigh" });
    expect(glanceWhoEngine(noModel.who!)).toBe("@fast · Codex (XHigh)");

    const presetOnly = page({ planned_run: { machine_id: "m1" as never, runtime: "", preset: "dev" } });
    expect(presetOnly.who).toMatchObject({ role: "@dev", runtime: "", model: undefined, planned: "will" });
    expect(glanceWhoEngine(presetOnly.who!)).toBe("@dev");

    const presetAndEffortOnly = page({ planned_run: { machine_id: "m1" as never, runtime: "unknown", preset: "dev", effort: "low" } });
    expect(presetAndEffortOnly.who).toMatchObject({ role: "@dev", runtime: "", effort: "Low", planned: "will" });
    expect(glanceWhoEngine(presetAndEffortOnly.who!)).toBe("@dev (Low)");

    expect(page({ planned_run: { machine_id: "m1" as never, runtime: "", effort: "high" } }).who).toBeUndefined();

    for (const placeholder of ["launcher_default", "LAUNCHER_DEFAULT", "auto", " Auto ", "default", "DEFAULT", "   "]) {
      const got = page({
        planned_run: { machine_id: "m1" as never, runtime: "codex", model: "gpt-5.4", preset: "dev", effort: placeholder },
      });
      expect(got.who?.effort, placeholder).toBeUndefined();
      expect(glanceWhoEngine(got.who!), placeholder).toBe("@dev · Codex · GPT-5.4");
    }
  });

  it("prefers authoritative planned_run preset and effort over cached plans without resurrecting stale fields", () => {
    const staleCached = planOf({
      tier: "fast",
      launcher: "claude",
      model: "claude-sonnet-4-5",
      effort: "low",
      dispatch: { tier: "fast", launcher: "claude", model: "claude-sonnet-4-5", effort: "low" },
      resolved: {
        runtime: "claude",
        model: "claude-sonnet-4-5",
        preset: "fast",
        effort: "low",
        sources: { model: "preset", effort: "launcher_default" },
      },
    });
    const runWins = page(
      { planned_run: { machine_id: "m1" as never, runtime: "codex", model: "gpt-5.4", preset: "review", effort: "high" } },
      { planned: staleCached },
    );
    expect(runWins.who).toMatchObject({ role: "@review", runtime: "Codex", model: "GPT-5.4", effort: "High" });
    expect(glanceWhoEngine(runWins.who!)).toBe("@review · Codex · GPT-5.4 (High)");

    // Explicit placeholder effort on planned_run never resurrects stale cached effort.
    const cachedWithEffort = planOf({
      effort: "high",
      dispatch: { effort: "high" },
      resolved: { runtime: "codex", model: "gpt-5.4", preset: "dev", effort: "high", sources: { model: "preset", effort: "preset" } },
    });
    for (const placeholder of ["launcher_default", "auto", "default"]) {
      const got = page(
        { planned_run: { machine_id: "m1" as never, runtime: "codex", model: "gpt-5.4", preset: "dev", effort: placeholder } },
        { planned: cachedWithEffort },
      );
      expect(got.who?.effort, placeholder).toBeUndefined();
    }

    // When planned_run omits preset/effort (older hub or server omission) and planned.resolved exists,
    // never fall back to requested_preset, dispatch.tier, planned.tier, dispatch.effort, or planned.effort.
    const resolvedOmitted = planOf({
      tier: "dev",
      effort: "high",
      dispatch: { tier: "dev", effort: "high" },
      resolved: {
        runtime: "codex",
        requested_preset: "requested",
        model: "gpt-5.4",
        effort: "high",
        sources: { model: "preset", effort: "launcher_default" },
      },
    });
    const noResurrect = page(
      { planned_run: { machine_id: "m1" as never, runtime: "codex", model: "gpt-5.4" } },
      { planned: resolvedOmitted },
    );
    expect(noResurrect.who?.role).toBeUndefined();
    expect(noResurrect.who?.effort).toBeUndefined();
    expect(glanceWhoEngine(noResurrect.who!)).toBe("Codex · GPT-5.4");

    // Legacy plan without resolved still fills missing preset/effort when talking to an older hub.
    const legacyPlan = planOf({
      tier: "fast",
      effort: "low",
      dispatch: { tier: "dev", effort: "medium" },
    });
    const legacyFallback = page(
      { planned_run: { machine_id: "m1" as never, runtime: "codex", model: "gpt-5.4" } },
      { planned: legacyPlan },
    );
    expect(legacyFallback.who).toMatchObject({ role: "@dev", runtime: "Codex", model: "GPT-5.4", effort: "Medium" });
  });

  it("provides complete task-glance planned-who copy across en, zh-Hans, and ja", async () => {
    for (const language of ["en", "zh-Hans", "ja"]) {
      const catalog = (await import(`../i18n/locales/${language}/task-glance.json`)).default as Record<string, string>;
      expect(catalog.who_will, language).toContain("{who}");
      expect(catalog.who_was, language).toContain("{who}");
      expect(catalog.who_with_effort, language).toContain("{target}");
      expect(catalog.who_with_effort, language).toContain("{effort}");
    }
  });
});
