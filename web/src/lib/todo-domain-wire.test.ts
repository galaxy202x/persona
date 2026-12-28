import { describe, expect, it } from "vitest";
import type { TaskDetailRow, TaskSummary } from "../features/tasks/types";
import { taskInConversation } from "./task-cards";
import {
  enrichDomainTaskRows,
  isPersonalDomainRow,
  mergeDomainTodoRows,
  moduleFeatureEnabled,
  narrowWaitingFallback,
  personalItemToTodo,
  strictClosedManagerIds,
  taskDetailEnrichmentNeeded,
  taskDetailToTodoRow,
  taskDomainBackboneEnabled,
  taskSummaryToTodo,
} from "./todo-domain-wire";
import { splitTodoPatchByDomain } from "./todo-patch-split";
import { failedToStart, todoStatus } from "./todos";

const summary = (over: Partial<TaskSummary> = {}): TaskSummary =>
  ({
    id: "todo_a",
    manager: "m1",
    title: "Ship it",
    phase: "working",
    updated_at: "2026-12-01T00:00:00Z",
    ...over,
  }) as TaskSummary;

describe("taskDomainBackboneEnabled", () => {
  it("is on only with the contract feature", () => {
    expect(taskDomainBackboneEnabled([])).toBe(false);
    expect(taskDomainBackboneEnabled(undefined)).toBe(false);
    expect(taskDomainBackboneEnabled(["other"])).toBe(false);
    expect(taskDomainBackboneEnabled(["tasks_contracts_v1"])).toBe(true);
  });
});

describe("moduleFeatureEnabled", () => {
  it("matches the exact feature", () => {
    expect(moduleFeatureEnabled(["module.personal-todos"], "module.personal-todos")).toBe(true);
    expect(moduleFeatureEnabled(["module.task-workspace"], "module.personal-todos")).toBe(false);
    expect(moduleFeatureEnabled(undefined, "x")).toBe(false);
  });
});

describe("taskSummaryToTodo", () => {
  it("spreads the overlap and defaults created_at from updated_at", () => {
    const todo = taskSummaryToTodo(summary());
    expect(todo.id).toBe("todo_a");
    expect(todo.title).toBe("Ship it");
    expect(todo.manager).toBe("m1");
    expect(todo.created_at).toBe("2026-12-01T00:00:00Z");
    expect(todo.updated_at).toBe("2026-12-01T00:00:00Z");
    expect(todo.done_at).toBeUndefined();
  });

  it("uses an explicit created_at and folds normal priority to empty", () => {
    const todo = taskSummaryToTodo(summary({ created_at: "2026-11-01T00:00:00Z", priority: "normal" }));
    expect(todo.created_at).toBe("2026-11-01T00:00:00Z");
    expect(todo.priority).toBe("");
  });

  it("derives closed clocks from phase only when the wire omits them", () => {
    const done = taskSummaryToTodo(summary({ phase: "done" }));
    expect(done.done_at).toBe("2026-12-01T00:00:00Z");
    const cancelled = taskSummaryToTodo(summary({ phase: "cancelled" }));
    expect(cancelled.cancelled_at).toBe("2026-12-01T00:00:00Z");
    // Explicit clocks win over the phase-derived fallback.
    const explicit = taskSummaryToTodo(summary({ phase: "done", done_at: "2026-12-02T00:00:00Z" }));
    expect(explicit.done_at).toBe("2026-12-02T00:00:00Z");
  });

  it("throws on a row without an id", () => {
    expect(() => taskSummaryToTodo({} as TaskSummary)).toThrow(/id/);
  });

  it("homes a row in its resolved direction and reads a review its supervisor runs as that review (#38999)", () => {
    const todo = taskSummaryToTodo(summary({ effective_direction_id: "dir-a" as never, working: { reason: "reviewing" } }));
    expect(todo.origin).toBe("dir-a");
    expect(todo.supervision).toEqual({ supervisor: "dir-a", state: "pending_review" });
    const plain = taskSummaryToTodo(summary({ working: { reason: "running" } }));
    expect(plain.origin).toBeUndefined();
    expect(plain.supervision).toBeUndefined();
  });

  it("reads a finished task that waits for the owner's check as that check (#40216)", () => {
    const todo = taskSummaryToTodo(summary({ phase: "pending_review", effective_direction_id: "dir-a" as never }));
    expect(todo.supervision).toEqual({ supervisor: "dir-a", state: "user_check" });
    expect(taskSummaryToTodo(summary({ phase: "pending_review" })).supervision).toEqual({ supervisor: "", state: "user_check" });
    expect(taskSummaryToTodo(summary({ phase: "needs_you" })).supervision).toBeUndefined();
  });

  it("maps the server attribution fields first and keeps the direction pair unchanged", () => {
    const exploration = taskSummaryToTodo(summary({ origin: "conv-explore" as never }));
    expect(exploration.origin).toBe("conv-explore");
    expect(exploration.effective_direction_id).toBeUndefined();
    expect(exploration.supervision).toBeUndefined();

    const supervised = taskSummaryToTodo(summary({
      origin: "conv-explore" as never, supervisor: "dir-lead" as never, effective_direction_id: "dir-a" as never,
      effective_direction_name: "Growth",
    }));
    expect(supervised.origin).toBe("conv-explore");
    expect(supervised.effective_direction_id).toBe("dir-a");
    expect(supervised.effective_direction_name).toBe("Growth");
    expect(supervised.supervision).toEqual({ supervisor: "dir-lead" });

    // An older Hub omits both fields: the resolved direction remains the legacy home and supervisor floor.
    const oldHub = taskSummaryToTodo(summary({ effective_direction_id: "dir-a" as never }));
    expect(oldHub.origin).toBe("dir-a");
    expect(oldHub.supervision).toBeUndefined();
  });

  it("writes the Core wait in the To-dos wait's words", () => {
    const wait = (w: NonNullable<TaskSummary["wait"]>) => taskSummaryToTodo(summary({ phase: "waiting", wait: w })).wait;
    expect(wait({ kind: "external", reason: "Fix the layout" })).toEqual({ kind: "external_event", reason: "Fix the layout" });
    expect(wait({ kind: "user" })).toEqual({ kind: "person_reply" });
    expect(wait({ kind: "date", wake_at: "2026-12-24T00:00:00Z", until: "2026-12-25T00:00:00Z" }))
      .toEqual({ kind: "date", wake_at: "2026-12-24T00:00:00Z", until: "2026-12-25T00:00:00Z" });
    expect(wait({ kind: "usage_limit", since: "2026-12-23T08:00:00Z", wake_at: "2026-12-23T12:00:00Z" }))
      .toEqual({ kind: "usage_limit", since: "2026-12-23T08:00:00Z", wake_at: "2026-12-23T12:00:00Z" });
    expect(wait({ kind: "parked", reason: "Waiting on release window", since: "2026-12-23T07:30:00Z", until: "2026-12-24T07:30:00Z" }))
      .toEqual({ kind: "parked", reason: "Waiting on release window", since: "2026-12-23T07:30:00Z", until: "2026-12-24T07:30:00Z" });
    expect(wait({ kind: "external", reason: "CI check" })).not.toHaveProperty("since");
    expect(wait({ kind: "dependency", blocked_by: [{ id: "todo_p" as never, title: " Prepare the data " }] }))
      .toEqual({ kind: "todo_handoff", waiting_on: "Prepare the data", handoff_todo_id: "todo_p" });
    expect(wait({ kind: "someday_new" as never })).toEqual({ kind: "someday_new" });
    expect(taskSummaryToTodo(summary()).wait).toBeUndefined();
  });

  it("keeps every task a Core wait names, and lets go of them with the next read of the row", () => {
    const tasks = [{ id: "todo_p" as never, title: "Prepare the data" }, { id: "todo_q" as never, title: "Check the layout" }];
    const listed = taskSummaryToTodo(summary({ phase: "waiting", wait: { kind: "dependency", blocked_by: tasks } }));
    expect(listed.waits_for?.map((task) => task.id)).toEqual(["todo_p", "todo_q"]);
    // a pull request holds it now, which the wait does not name
    const read = taskDetailToTodoRow({ ...summary({ phase: "waiting" }), wait: { kind: "dependency" } } as never)!;
    expect({ ...listed, ...read }.waits_for).toBeUndefined();
  });
});

describe("taskDetailEnrichmentNeeded", () => {
  it("selects needs_you, pending_review and ask_pending rows only", () => {
    expect(taskDetailEnrichmentNeeded({ phase: "needs_you" })).toBe(true);
    expect(taskDetailEnrichmentNeeded({ phase: "pending_review" })).toBe(true);
    expect(taskDetailEnrichmentNeeded({ phase: "working", ask_pending: true })).toBe(true);
    expect(taskDetailEnrichmentNeeded({ phase: "idle" })).toBe(false);
    expect(taskDetailEnrichmentNeeded({ phase: "working" })).toBe(false);
    expect(taskDetailEnrichmentNeeded({ phase: "done" })).toBe(false);
  });
});

describe("taskDetailToTodoRow", () => {
  it("spreads the rich detail and normalizes clocks/priority", () => {
    const detail = {
      id: "todo_d", manager: "m1", title: "Decision", phase: "needs_you",
      created_at: "2026-12-01T00:00:00Z", updated_at: "2026-12-02T00:00:00Z",
      notes: "n", origin: "dir-a", agents: [], priority: "normal",
      ask: { verdict: "decide", asked_at: "2026-12-02T00:00:00Z", outcome: "decide" },
      supervision: { supervisor: "dir-a", state: "needs_user" },
    } as unknown as TaskDetailRow;
    const todo = taskDetailToTodoRow(detail);
    expect(todo?.id).toBe("todo_d");
    expect(todo?.priority).toBe("");
    expect(todo?.ask?.outcome).toBe("decide");
    expect(todo?.supervision?.state).toBe("needs_user");
    expect(todo?.origin).toBe("dir-a");
  });

  it("keeps follow-up diagnostics without replacing the prior round's headline status (#39513)", () => {
    const narrow = summary({ phase: "idle", idle: { reason: "finished" } });
    const detail = taskDetailToTodoRow({
      ...narrow,
      created_at: "2026-12-01T00:00:00Z",
      done_at: null,
      notes: "",
      quiet: false,
      agents: [
        { machine_id: "box", session_id: "round-1", linked_at: "2026-12-01T00:00:00Z" },
        { machine_id: "box", session_id: "round-2", linked_at: "2026-12-01T00:02:00Z", start_error: "readonly_unsupported" },
      ],
      start_error: "readonly_unsupported: follow-up launch failed",
      start_failure: { code: "readonly_unsupported", retry: true },
      retry_with: ["claude", "codex"],
    });
    expect(detail).toMatchObject({
      start_error: "readonly_unsupported: follow-up launch failed",
      start_failure: { code: "readonly_unsupported", retry: true },
      retry_with: ["claude", "codex"],
    });
    expect(failedToStart(detail!)).toBe(false);
    expect(failedToStart({ ...detail!, idle: { reason: "stopped" } })).toBe(false);
    const live = { ...detail!, phase: "working" as const, idle: undefined, working: { reason: "reviewing" as const } };
    expect(failedToStart(live)).toBe(false);
    expect(failedToStart(taskSummaryToTodo(narrow))).toBe(false);
    expect(todoStatus(detail!)).toBe(todoStatus(taskSummaryToTodo(narrow)));
    expect(todoStatus(detail!)).not.toBe("failed");
  });

  it("keeps a genuine initial Core start failure aligned with its narrow row", () => {
    const narrow = summary({ phase: "idle", idle: { reason: "start_failed" }, failed_start_superseded: false });
    const detail = taskDetailToTodoRow({
      ...narrow,
      created_at: "2026-12-01T00:00:00Z",
      updated_at: "2026-12-01T00:01:00Z",
      done_at: "2026-12-01T00:01:00Z",
      notes: "",
      quiet: false,
      agents: [],
      start_error: "launcher_missing",
    });
    expect(failedToStart(detail!)).toBe(true);
    expect(failedToStart({ ...detail!, phase: "needs_you", idle: undefined, needs: { kind: "retry" } })).toBe(true);
    expect(failedToStart({ ...detail!, phase: "needs_you", idle: undefined, needs: { kind: "retry" }, failed_start_superseded: undefined })).toBe(true);
    expect(failedToStart(taskSummaryToTodo(narrow))).toBe(true);
    expect(todoStatus(detail!)).toBe("failed");
    expect(todoStatus(taskSummaryToTodo(narrow))).toBe("failed");
  });

  it("returns undefined for a malformed detail", () => {
    expect(taskDetailToTodoRow(undefined)).toBeUndefined();
    expect(taskDetailToTodoRow({ id: "" } as TaskDetailRow)).toBeUndefined();
  });
});

describe("narrowWaitingFallback", () => {
  it("maps pending_review to the calm user_check state and needs_you to needs_user", () => {
    expect(narrowWaitingFallback({ phase: "pending_review", effective_direction_id: "dir-a" as never }))
      .toEqual({ supervision: { supervisor: "dir-a", state: "user_check" } });
    expect(narrowWaitingFallback({ phase: "needs_you", effective_direction_id: "dir-a" as never }))
      .toEqual({ supervision: { supervisor: "dir-a", state: "needs_user" } });
    expect(narrowWaitingFallback({ phase: "needs_you" }).supervision?.supervisor).toBe("");
  });
});

describe("enrichDomainTaskRows", () => {
  const waiting = summary({ id: "w1" as TaskSummary["id"], phase: "needs_you", effective_direction_id: "dir-a" as never });
  const verify = summary({ id: "v1" as TaskSummary["id"], phase: "pending_review" });
  const working = summary({ id: "r1" as TaskSummary["id"], phase: "working" });

  it("folds detail rows over summaries and floors waiting rows without details", () => {
    const details = new Map([["w1", { id: "w1", ask: { outcome: "decide" } } as never]]);
    const rows = enrichDomainTaskRows([waiting, verify, working], details);
    const byId = new Map(rows.map((r) => [r.id, r]));
    expect(byId.get("w1")?.ask).toEqual({ outcome: "decide" });
    // No detail for the verify row: conservative user_check floor keeps it classifiable.
    expect(byId.get("v1")?.supervision).toMatchObject({ state: "user_check" });
    // Ordinary working rows stay narrow with no synthesized supervision.
    expect(byId.get("r1")?.supervision).toBeUndefined();
  });

  it("does not keep a summary's check on a task whose detail has moved on (#40216)", () => {
    const [row] = enrichDomainTaskRows([verify], new Map([["v1", { id: "v1", phase: "working", working: { reason: "running" } } as never]]));
    expect(row).toMatchObject({ phase: "working" });
    expect(row?.supervision).toBeUndefined();
  });

  it("preserves effective_direction_id without forging origin when detail lacks origin/supervisor", () => {
    const details = new Map([["w1", { id: "w1", ask: { outcome: "decide" } } as never]]);
    const rows = enrichDomainTaskRows([waiting], details);
    expect(rows[0].origin).toBeUndefined();
    expect(rows[0].effective_direction_id).toBe("dir-a");
    expect(taskInConversation(rows[0], "dir-a")).toBe(true);
    expect(taskInConversation(rows[0], "dir-other")).toBe(false);
  });

  it("keeps the summary's server attribution when a detail read omits origin and supervisor", () => {
    const attributed = summary({ origin: "conv-explore" as never, supervisor: "dir-lead" as never });
    const [row] = enrichDomainTaskRows([attributed], new Map([["todo_a", { id: "todo_a", phase: "working" } as never]]));
    expect(row.origin).toBe("conv-explore");
    expect(row.supervision).toEqual({ supervisor: "dir-lead" });
  });

  it("prefers the detail's own effective_direction_id and keeps real origin/supervisor intact", () => {
    const supervised = enrichDomainTaskRows([waiting], new Map([["w1", { id: "w1", supervision: { supervisor: "dir-b" } } as never]]));
    expect(supervised[0].origin).toBeUndefined();
    expect(supervised[0].effective_direction_id).toBe("dir-a");
    expect(taskInConversation(supervised[0], "dir-a")).toBe(true);
    expect(taskInConversation(supervised[0], "dir-b")).toBe(true);

    const origin = enrichDomainTaskRows(
      [waiting],
      new Map([["w1", { id: "w1", origin: "conv-main", effective_direction_id: "dir-detail" } as never]]),
    );
    expect(origin[0].origin).toBe("conv-main");
    expect(origin[0].effective_direction_id).toBe("dir-detail");
    expect(taskInConversation(origin[0], "conv-main")).toBe(true);
    expect(taskInConversation(origin[0], "dir-detail")).toBe(true);
  });
});

describe("personalItemToTodo", () => {
  it("maps the personal item into the Todo cache shape with human classification", () => {
    const todo = personalItemToTodo(
      {
        id: "todo_p",
        title: "Buy milk",
        notes: "oat",
        created_at: "2026-12-01T00:00:00Z",
        updated_at: "2026-12-01T01:00:00Z",
        due_date: "2026-12-03",
        priority: "high",
      },
      "m1",
    );
    expect(todo).toMatchObject({
      id: "todo_p",
      title: "Buy milk",
      notes: "oat",
      manager: "m1",
      due_date: "2026-12-03",
      priority: "high",
      item_type: "personal",
      audience: "human",
      done_at: null,
    });
  });

  it("throws without an id", () => {
    expect(() => personalItemToTodo({ id: "", title: "x", created_at: "", updated_at: "" })).toThrow(/id/);
  });
});

describe("mergeDomainTodoRows", () => {
  it("deduplicates by id with Core tasks winning and keeps order", () => {
    const core = [taskSummaryToTodo(summary({ id: "shared" as TaskSummary["id"], title: "core" }))];
    const personal = [
      personalItemToTodo({ id: "shared", title: "personal", created_at: "a", updated_at: "b" }),
      personalItemToTodo({ id: "p2", title: "p2", created_at: "a", updated_at: "b" }),
    ];
    const merged = mergeDomainTodoRows(core, personal);
    expect(merged.map((t) => t.id)).toEqual(["shared", "p2"]);
    expect(merged[0].title).toBe("core");
  });

  it("drops malformed rows", () => {
    expect(mergeDomainTodoRows([{ id: "a" } as never], [{ id: "" } as never])).toEqual([{ id: "a" }]);
  });
});

describe("splitTodoPatchByDomain", () => {
  it("partitions personal schedule scalars out of the Core patch", () => {
    const { core, personal } = splitTodoPatchByDomain({
      title: "x", done: true, due_at: "2026-12-03T10:00:00Z", due_date: "2026-12-03", remind_at: null, priority: "high",
    });
    expect(core).toEqual({ title: "x", done: true, due_at: "2026-12-03T10:00:00Z", priority: "high" });
    expect(personal).toEqual({ due_date: "2026-12-03", remind_at: null });
  });

  it("leaves non-schedule patches entirely on Core", () => {
    const { core, personal } = splitTodoPatchByDomain({ project: "p", part_of: "g" });
    expect(core).toEqual({ project: "p", part_of: "g" });
    expect(personal).toEqual({});
  });
});

describe("isPersonalDomainRow", () => {
  it("recognizes explicit personal classification and human audience", () => {
    expect(isPersonalDomainRow({ item_type: "personal" })).toBe(true);
    expect(isPersonalDomainRow({ audience: "human" })).toBe(true);
    expect(isPersonalDomainRow({ item_type: "task" })).toBe(false);
    expect(isPersonalDomainRow(undefined)).toBe(false);
  });
});

describe("strictClosedManagerIds", () => {
  it("orders the default first, then installed roster managers, row stamps and the local fallback without duplicates", () => {
    const roster = {
      default: "assistant",
      managers: [
        { id: "assistant" },
        { id: "worker-a" },
        { id: "installing", installing: "code" },
      ],
    };
    expect(strictClosedManagerIds(roster, ["worker-a", "row-only", "assistant"], "assistant")).toEqual([
      "assistant", "worker-a", "row-only",
    ]);
  });

  it("falls back to row stamps and the local default before the roster lands", () => {
    expect(strictClosedManagerIds(null, ["m-row"], "assistant")).toEqual(["m-row", "assistant"]);
    expect(strictClosedManagerIds(undefined, [], "assistant")).toEqual(["assistant"]);
  });
});

describe("task freshness wire", () => {
  it("keeps the server freshness group through the summary and detail adapters", () => {
    const row = taskSummaryToTodo(summary({ phase: "needs_you", freshness: "recheck", freshness_reason: "needs_recheck_age" }));
    expect(row.freshness).toBe("recheck");
    expect(row.freshness_reason).toBe("needs_recheck_age");
    const detail = taskDetailToTodoRow({
      ...summary({ phase: "needs_you", freshness: "recheck", freshness_reason: "needs_recheck_age" }),
      notes: "",
      created_at: "2026-12-01T00:00:00Z",
      done_at: null,
      quiet: false,
      agents: [],
    } as unknown as TaskDetailRow);
    expect(detail?.freshness).toBe("recheck");
    expect(detail?.freshness_reason).toBe("needs_recheck_age");
  });
});
