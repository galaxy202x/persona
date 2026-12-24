// A planned task whose Agent did not start (#10365): why by its code, read before the hub's text, and the other
// launcher "Use … instead" starts it on. The Retry itself is lib/feed.test.ts's, with retryTask.
import { describe, expect, it } from "vitest";
import { t } from "../i18n";
import type { TaskPlan } from "./feed";
import { startFailureRowLine } from "./start-failure";
import { beingStarted, planTaskOf, retryLauncher, startFailureCodeLine, TASK_RETRY_LAUNCHER_FEATURE, type StartFailureCode } from "./start-retry";
import type { Todo } from "./todos";

describe("a failed start's next steps", () => {
  it("reads the plan task's code before the text: a launcher the terminal can't run, a workspace in the way", () => {
    // the hub's long sentence (the shells, the file it could not run) stays for the details; Chinese text no longer wins
    const long = "示例电脑 上新开的终端标签页（bash）运行不了启动模型入口「work」要用的「/opt/p/personad」……"; // i18n-ignore
    const terminal = { error_code: "launcher_missing", error_args: { where: "terminal", launcher: "work", missing: "/opt/p/personad" } };
    const short = t("lib-start-retry.start_code_launcher_terminal", { launcher: "work" });
    // the Needs you row's line (views/assistant/FailedTaskRow.tsx): the code's, else the text's
    const row = (raw: string, coded?: StartFailureCode) => startFailureCodeLine(coded) ?? startFailureRowLine(raw);
    expect(startFailureCodeLine(terminal)).toBe(short);
    expect(row(long, terminal)).toBe(short);
    expect(row("checkout path exists", { error_code: "worktree_path_taken", error_args: { path: "/w/task" } })).toBe(t("lib-start-retry.start_code_worktree_path_taken"));
    // a launcher missing from the computer's list, or a code the page does not know: the text says it
    expect(startFailureCodeLine({ error_code: "launcher_missing", error_args: { where: "list", launcher: "work" } })).toBeUndefined();
    expect(row("rpc: connection closed", { error_code: "something_new" })).toBe(t("assistant-tasks.start_cause_connection_lost"));
    expect(row(long)).toBe(long);
  });

  it("suggests the plan task's first other launcher only where the hub takes it", () => {
    const task = { title: "t", prompt: "p", machine: "box", cwd: "/w", todo_id: "t1", error: "x", retry_with: ["claude", "work2"] };
    expect(retryLauncher(task, [TASK_RETRY_LAUNCHER_FEATURE])).toBe("claude");
    expect(retryLauncher(task, ["todo_seen"])).toBeUndefined();
    expect(retryLauncher({ ...task, retry_with: [] }, [TASK_RETRY_LAUNCHER_FEATURE])).toBeUndefined();
    // a to-do a plan took over through todo_id has no plan id: the plan that holds it is found all the same
    const todo: Todo = { id: "t1", title: "t", created_at: "2026-11-04T10:00:00Z", updated_at: "2026-11-04T10:00:00Z", origin: "c1", agents: [] };
    const plans: Record<string, TaskPlan> = { p1: { id: "p1", conversation: "c1", state: "started", tasks: [task] } };
    expect(planTaskOf(todo, plans)).toBe(task);
    expect(planTaskOf(todo, { p1: { ...plans.p1, state: "dismissed" } })).toBeUndefined();
  });
});

describe("beingStarted: the server's word first, then a wait or a review, the plan last", () => {
  const AT = "2026-12-22T08:00:00Z";
  const task = (more: Record<string, unknown> = {}) => ({ id: "t1", title: "Repaint the fence", created_at: AT, updated_at: AT, plan_id: "p1", ...more }) as unknown as Todo;
  const plan = (error?: string) => ({ p1: { id: "p1", conversation: "main", state: "started", created_at: AT, tasks: [{ title: "Repaint the fence", prompt: "", machine: "m", cwd: "/demo", todo_id: "t1", error }] } }) as unknown as Record<string, TaskPlan>;
  const view = (phase: string, reason: string) => ({ view: { phase, section: phase, reason, rank: 0 } });
  const review = (state: string) => ({ supervision: { supervisor: "main", state, reviews: [{ at: AT, verdict: state }], parked: state === "parked" ? { reason: "Later", waiting_on: "date" } : undefined } });
  const wait = { wait: { kind: "todo_handoff", waiting_on: "Buy the paint" } };

  it("is not one put off to Someday, though it keeps the plan that made it", () => {
    expect(beingStarted(task(view("someday", "deferred")), plan())).toBe(false);
    expect(beingStarted(task({ phase: "idle" }), plan())).toBe(false); // a Core row: idle
  });

  it("is one the server says is starting, with or without its plan", () => {
    expect(beingStarted(task({ plan_id: undefined, ...view("working", "starting") }), {})).toBe(true);
    // the server says nobody works on it: the old plan does not bring the start back. A Core row under way reads queued
    // until its Agent is linked, so an idle one whose Agent was unlinked is not starting either
    expect(beingStarted(task(view("todo", "rest")), plan())).toBe(false);
    for (const reason of ["not_started", "stopped", "finished"]) expect(beingStarted(task({ plan_id: undefined, phase: "idle", idle: { reason } }), plan()), reason).toBe(false);
  });

  it("gives way to a wait and to a review, but not to work sent back", () => {
    expect(beingStarted(task(wait), plan())).toBe(false);
    expect(beingStarted(task({ ...wait, phase: "waiting" }), plan())).toBe(false);
    for (const state of ["pending_review", "user_check", "needs_user", "accepted", "parked"]) expect(beingStarted(task(review(state)), plan()), state).toBe(false);
    expect(beingStarted(task(review("rework")), plan())).toBe(true);
  });

  it.each(["waiting", "needs_you", "pending_review", "done", "cancelled"])("is not a Core row at %s that has no review or wait at hand (#40216)", (phase) => {
    expect(beingStarted(task({ phase }), plan())).toBe(false);
  });

  it("is a Core row at work only while the server says its Agent is starting (#40216)", () => {
    expect(beingStarted(task({ phase: "working", working: { reason: "starting" } }), plan())).toBe(true);
    for (const reason of ["running", "background", "reviewing"]) expect(beingStarted(task({ phase: "working", working: { reason } }), plan()), reason).toBe(false);
  });

  it("is not one whose start failed or that is closed", () => {
    expect(beingStarted(task(), plan("the computer is offline"))).toBe(false);
    expect(beingStarted(task(view("working", "starting")), plan("the computer is offline"))).toBe(false);
    expect(beingStarted(task({ start_error: "the computer is offline" }), plan())).toBe(false);
    expect(beingStarted(task({ done_at: AT }), plan())).toBe(false);
  });

  it("goes by the plan when the server says nothing: made by one, taken over by one, or by none", () => {
    expect(beingStarted(task(), {})).toBe(true);
    expect(beingStarted(task({ plan_id: undefined }), plan())).toBe(true);
    expect(beingStarted(task({ plan_id: undefined }), {})).toBe(false);
  });
});
