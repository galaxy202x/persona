// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { conversationID } from "../../lib/ids-wire";
import { resetManagerChoice } from "../../lib/manager-choice";
import {
  clearTaskCache,
  getCachedTaskDetail,
  getCachedTaskList,
  setCachedTaskDetail,
  setCachedTaskList,
} from "./cache";
import {
  taskID,
  taskManagerID,
  type TaskDetailRow,
  type TaskDetailsResponse,
  type TaskSummary,
} from "./types";

function makeDetail(overrides: Partial<TaskDetailRow> = {}): TaskDetailsResponse {
  return {
    task: {
      id: taskID("todo_1"),
      manager: taskManagerID("m1"),
      title: "Ship release",
      notes: "Detailed notes",
      phase: "working",
      created_at: "2026-12-01T00:00:00Z",
      updated_at: "2026-12-01T10:00:00Z",
      done_at: null,
      quiet: false,
      agents: [],
      ...overrides,
    },
    criteria: [],
    rounds: [],
    decisions: [],
  };
}

describe("setCachedTaskDetail list cache synchronization", () => {
  beforeEach(() => {
    clearTaskCache();
    resetManagerChoice();
  });

  afterEach(() => {
    clearTaskCache();
    resetManagerChoice();
  });

  it("projects authoritative TaskSummary metadata from detail.task without leaking detail-only fields", () => {
    const pipeline: NonNullable<TaskSummary["role_pipeline"]> = {
      state: "running",
      current: 0,
      total: 1,
      rework_rounds: 0,
      max_rework_rounds: 2,
      stages: [],
      updated_at: "2026-12-01T08:00:00Z",
    };
    const existing: TaskSummary = {
      id: taskID("todo_1"),
      manager: taskManagerID("m1"),
      title: "Original title",
      phase: "needs_you",
      updated_at: "2026-12-01T09:00:00Z",
      created_at: "2026-12-01T00:00:00Z",
      effective_direction_id: conversationID("dir_1"),
      effective_direction_name: "Release Ops",
      project: "api",
      needs: { kind: "decision", since: "2026-12-01T08:30:00Z" },
      role_pipeline: pipeline,
      ask_pending: true,
      priority: "high",
      due_at: "2026-12-02T09:00:00Z",
      part_of: taskID("parent_1"),
      seen_at: "2026-12-01T08:45:00Z",
      failed_start_superseded: false,
    };
    setCachedTaskList(
      "m1",
      {
        tasks: [existing],
        counts: { open: 1, closed: 0, needs_you: 1 },
        fetchedAt: 100,
      },
      "replace",
      "active",
    );

    const detail = makeDetail({
      title: "Refreshed title",
      phase: "needs_you",
      freshness: "recheck",
      freshness_reason: "source_unknown",
      freshness_checked_at: "2026-12-05T09:30:00Z",
      story_progress: { at: "2026-12-05T08:00:00Z", criterion: "Drafted the update", verification: "verified" },
      updated_at: "2026-12-01T09:30:00Z",
      effective_direction_id: conversationID("dir_1"),
      effective_direction_name: "Release Ops",
      project: "api",
      needs: { kind: "decision", since: "2026-12-01T08:30:00Z" },
      role_pipeline: pipeline,
      ask_pending: true,
      priority: "high",
      due_at: "2026-12-02T09:00:00Z",
      part_of: taskID("parent_1"),
      seen_at: "2026-12-01T08:45:00Z",
      failed_start_superseded: false,
      agents: [
        {
          machine_id: "mac-1",
          session_id: "sess_1",
          linked_at: "2026-12-01T08:00:00Z",
          title: "Worker",
          agent: "claude",
        },
      ],
    });
    setCachedTaskDetail("m1", "todo_1", detail);

    const synced = getCachedTaskList("m1", "active")?.tasks[0];
    expect(synced).toEqual({
      ...existing,
      title: "Refreshed title",
      freshness: "recheck",
      freshness_reason: "source_unknown",
      freshness_checked_at: "2026-12-05T09:30:00Z",
      story_progress: { at: "2026-12-05T08:00:00Z", criterion: "Drafted the update", verification: "verified" },
      updated_at: "2026-12-01T09:30:00Z",
    });
    expect(Object.prototype.hasOwnProperty.call(synced, "notes")).toBe(false);
    expect(Object.prototype.hasOwnProperty.call(synced, "agents")).toBe(false);
    expect(getCachedTaskDetail("m1", "todo_1")?.detail.task.agents).toHaveLength(1);
  });

  it("clears optional metadata and same-phase fields when omitted by authoritative detail.task", () => {
    const pipeline: NonNullable<TaskSummary["role_pipeline"]> = {
      state: "running",
      current: 0,
      total: 1,
      rework_rounds: 0,
      max_rework_rounds: 2,
      stages: [],
      updated_at: "2026-12-01T08:00:00Z",
    };
    const needsRow: TaskSummary = {
      id: taskID("todo_needs"),
      manager: taskManagerID("m1"),
      title: "Cleared optional fields",
      phase: "needs_you",
      updated_at: "2026-12-01T09:00:00Z",
      created_at: "2026-12-01T00:00:00Z",
      effective_direction_id: conversationID("dir_1"),
      effective_direction_name: "Release Ops",
      project: "api",
      needs: { kind: "decision", since: "2026-12-01T08:30:00Z" },
      role_pipeline: pipeline,
      ask_pending: true,
      priority: "high",
      due_at: "2026-12-02T09:00:00Z",
      part_of: taskID("parent_1"),
      seen_at: "2026-12-01T08:45:00Z",
      failed_start_superseded: false,
      quiet: true,
    };
    const workingRow: TaskSummary = {
      id: taskID("todo_work"),
      manager: taskManagerID("m1"),
      title: "Working without reason",
      phase: "working",
      updated_at: "2026-12-01T09:00:00Z",
      working: { reason: "starting", since: "2026-12-01T08:30:00Z" },
    };
    const idleRow: TaskSummary = {
      id: taskID("todo_idle"),
      manager: taskManagerID("m1"),
      title: "Idle without reason",
      phase: "idle",
      updated_at: "2026-12-01T09:00:00Z",
      idle: { reason: "queued", since: "2026-12-01T08:00:00Z" },
    };

    setCachedTaskList(
      "m1",
      {
        tasks: [needsRow, workingRow, idleRow],
        counts: { open: 3, closed: 0, needs_you: 1 },
        fetchedAt: 100,
      },
      "replace",
      "active",
    );

    // Server omits cleared omitempty/omitzero fields in detail.task, even within the same phase.
    // Minimal mock with empty created_at falls back to existing.created_at.
    setCachedTaskDetail(
      "m1",
      "todo_needs",
      makeDetail({
        id: taskID("todo_needs"),
        title: "Cleared optional fields",
        phase: "needs_you",
        created_at: "",
        updated_at: "2026-12-01T09:30:00Z",
        quiet: false,
      }),
    );
    setCachedTaskDetail(
      "m1",
      "todo_work",
      makeDetail({
        id: taskID("todo_work"),
        title: "Working without reason",
        phase: "working",
        updated_at: "2026-12-01T09:35:00Z",
      }),
    );
    setCachedTaskDetail(
      "m1",
      "todo_idle",
      makeDetail({
        id: taskID("todo_idle"),
        title: "Idle without reason",
        phase: "idle",
        updated_at: "2026-12-01T09:40:00Z",
      }),
    );

    const rows = getCachedTaskList("m1", "active")?.tasks ?? [];
    expect(rows[0]).toEqual({
      id: taskID("todo_needs"),
      manager: taskManagerID("m1"),
      title: "Cleared optional fields",
      phase: "needs_you",
      created_at: "2026-12-01T00:00:00Z",
      updated_at: "2026-12-01T09:30:00Z",
    });
    for (const clearedKey of [
      "effective_direction_id",
      "effective_direction_name",
      "project",
      "needs",
      "role_pipeline",
      "ask_pending",
      "priority",
      "due_at",
      "part_of",
      "seen_at",
      "failed_start_superseded",
      "quiet",
    ]) {
      expect(Object.prototype.hasOwnProperty.call(rows[0], clearedKey)).toBe(false);
    }
    expect(Object.prototype.hasOwnProperty.call(rows[1], "working")).toBe(false);
    expect(Object.prototype.hasOwnProperty.call(rows[2], "idle")).toBe(false);
  });

  it("updates direction/project, phase metadata, timestamps, seen_at, and quiet from fresher detail rows", () => {
    const needsRow: TaskSummary = {
      id: taskID("todo_needs"),
      manager: taskManagerID("m1"),
      title: "Review plan",
      phase: "needs_you",
      updated_at: "2026-12-01T09:00:00Z",
      effective_direction_name: "Old Direction",
      project: "old-proj",
      needs: { kind: "decision", since: "2026-12-01T08:00:00Z" },
      seen_at: "2026-12-01T08:10:00Z",
    };
    const workingRow: TaskSummary = {
      id: taskID("todo_work"),
      manager: taskManagerID("m1"),
      title: "Build package",
      phase: "working",
      updated_at: "2026-12-01T09:00:00Z",
      working: { reason: "starting", since: "2026-12-01T08:30:00Z" },
      quiet: true,
    };
    const idleRow: TaskSummary = {
      id: taskID("todo_idle"),
      manager: taskManagerID("m1"),
      title: "Draft guide",
      phase: "idle",
      updated_at: "2026-12-01T09:00:00Z",
      idle: { reason: "queued", since: "2026-12-01T08:00:00Z" },
    };
    const doneRow: TaskSummary = {
      id: taskID("todo_done"),
      manager: taskManagerID("m1"),
      title: "Close sprint",
      phase: "done",
      updated_at: "2026-12-01T09:00:00Z",
      done_at: "2026-12-01T08:50:00Z",
    };
    const cancelledRow: TaskSummary = {
      id: taskID("todo_cancel"),
      manager: taskManagerID("m1"),
      title: "Drop prototype",
      phase: "cancelled",
      updated_at: "2026-12-01T09:00:00Z",
      done_at: "2026-12-01T08:40:00Z",
      cancelled_at: "2026-12-01T08:45:00Z",
    };

    setCachedTaskList(
      "m1",
      {
        tasks: [needsRow, workingRow, idleRow, doneRow, cancelledRow],
        counts: { open: 3, closed: 2, needs_you: 1 },
        fetchedAt: 100,
      },
      "replace",
      "active",
    );

    setCachedTaskDetail(
      "m1",
      "todo_needs",
      makeDetail({
        id: taskID("todo_needs"),
        title: "Review plan",
        phase: "needs_you",
        updated_at: "2026-12-01T09:30:00Z",
        effective_direction_id: conversationID("dir_new"),
        effective_direction_name: "New Direction",
        project: "web",
        needs: { kind: "verify", since: "2026-12-01T09:15:00Z" },
        seen_at: "2026-12-01T09:20:00Z",
        quiet: true,
      }),
    );

    setCachedTaskDetail(
      "m1",
      "todo_work",
      makeDetail({
        id: taskID("todo_work"),
        title: "Build package",
        phase: "working",
        updated_at: "2026-12-01T09:40:00Z",
        working: { reason: "reviewing", since: "2026-12-01T09:35:00Z" },
        quiet: false,
      }),
    );

    setCachedTaskDetail(
      "m1",
      "todo_idle",
      makeDetail({
        id: taskID("todo_idle"),
        title: "Draft guide",
        phase: "idle",
        updated_at: "2026-12-01T09:45:00Z",
        idle: { reason: "stopped", since: "2026-12-01T09:40:00Z" },
      }),
    );

    setCachedTaskDetail(
      "m1",
      "todo_done",
      makeDetail({
        id: taskID("todo_done"),
        title: "Close sprint",
        phase: "done",
        updated_at: "2026-12-01T09:55:00Z",
        done_at: "2026-12-01T09:52:00Z",
      }),
    );

    setCachedTaskDetail(
      "m1",
      "todo_cancel",
      makeDetail({
        id: taskID("todo_cancel"),
        title: "Drop prototype",
        phase: "cancelled",
        updated_at: "2026-12-01T09:56:00Z",
        done_at: "2026-12-01T08:40:00Z",
        cancelled_at: "2026-12-01T09:55:00Z",
      }),
    );

    const rows = getCachedTaskList("m1", "active")?.tasks ?? [];
    expect(rows[0]).toMatchObject({
      effective_direction_id: conversationID("dir_new"),
      effective_direction_name: "New Direction",
      project: "web",
      needs: { kind: "verify", since: "2026-12-01T09:15:00Z" },
      seen_at: "2026-12-01T09:20:00Z",
      quiet: true,
    });
    expect(rows[1]?.working).toEqual({ reason: "reviewing", since: "2026-12-01T09:35:00Z" });
    expect(rows[1]?.quiet).toBeUndefined();
    expect(rows[2]?.idle).toEqual({ reason: "stopped", since: "2026-12-01T09:40:00Z" });
    expect(rows[3]?.done_at).toBe("2026-12-01T09:52:00Z");
    expect(rows[4]?.cancelled_at).toBe("2026-12-01T09:55:00Z");
    expect(rows[4]?.done_at).toBe("2026-12-01T08:40:00Z");
  });

  it("updates wait when present and clears stale wait when absent on detail", () => {
    setCachedTaskList(
      "m1",
      {
        tasks: [
          {
            id: taskID("todo_1"),
            manager: taskManagerID("m1"),
            title: "Wait for CI",
            phase: "waiting",
            updated_at: "2026-12-01T09:00:00Z",
            effective_direction_name: "Infra",
            wait: { kind: "external", reason: "CI run" },
          },
        ],
        counts: { open: 1, closed: 0, needs_you: 0 },
        fetchedAt: 100,
      },
      "replace",
      "active",
    );

    setCachedTaskDetail(
      "m1",
      "todo_1",
      makeDetail({
        title: "Wait for review",
        phase: "waiting",
        updated_at: "2026-12-01T09:10:00Z",
        effective_direction_name: "Infra",
        wait: { kind: "user", reason: "Owner review" },
      }),
    );
    expect(getCachedTaskList("m1", "active")?.tasks[0]?.wait).toEqual({
      kind: "user",
      reason: "Owner review",
    });
    expect(getCachedTaskList("m1", "active")?.tasks[0]?.effective_direction_name).toBe("Infra");

    setCachedTaskDetail(
      "m1",
      "todo_1",
      makeDetail({
        title: "Resumed",
        phase: "working",
        updated_at: "2026-12-01T09:20:00Z",
        effective_direction_name: "Infra",
        working: { reason: "running" },
      }),
    );
    const resumed = getCachedTaskList("m1", "active")?.tasks[0];
    expect(resumed?.wait).toBeUndefined();
    expect(Object.prototype.hasOwnProperty.call(resumed, "wait")).toBe(false);
    expect(resumed?.working).toEqual({ reason: "running" });
    expect(resumed?.effective_direction_name).toBe("Infra");
  });

  it("clears stale phase-scoped metadata, closed timestamps, and null seen_at across phase transitions", () => {
    setCachedTaskList(
      "m1",
      {
        tasks: [
          {
            id: taskID("todo_1"),
            manager: taskManagerID("m1"),
            title: "Lifecycle task",
            phase: "needs_you",
            updated_at: "2026-12-01T08:00:00Z",
            effective_direction_name: "Core",
            needs: { kind: "plan", since: "2026-12-01T07:50:00Z" },
            ask_pending: true,
            seen_at: "2026-12-01T07:55:00Z",
          },
        ],
        counts: { open: 1, closed: 0, needs_you: 1 },
        fetchedAt: 100,
      },
      "replace",
      "active",
    );

    // needs_you -> working: clears needs, ask_pending, and null seen_at
    setCachedTaskDetail(
      "m1",
      "todo_1",
      makeDetail({
        title: "Lifecycle task",
        phase: "working",
        updated_at: "2026-12-01T08:10:00Z",
        effective_direction_name: "Core",
        working: { reason: "starting", since: "2026-12-01T08:05:00Z" },
        seen_at: null,
      }),
    );
    let row = getCachedTaskList("m1", "active")?.tasks[0];
    expect(row?.needs).toBeUndefined();
    expect(row?.ask_pending).toBeUndefined();
    expect(row?.seen_at).toBeUndefined();
    expect(row?.working).toEqual({ reason: "starting", since: "2026-12-01T08:05:00Z" });
    expect(row?.effective_direction_name).toBe("Core");

    // working -> idle: clears working
    setCachedTaskDetail(
      "m1",
      "todo_1",
      makeDetail({
        title: "Lifecycle task",
        phase: "idle",
        updated_at: "2026-12-01T08:20:00Z",
        effective_direction_name: "Core",
        idle: { reason: "finished", since: "2026-12-01T08:18:00Z" },
      }),
    );
    row = getCachedTaskList("m1", "active")?.tasks[0];
    expect(row?.working).toBeUndefined();
    expect(row?.idle).toEqual({ reason: "finished", since: "2026-12-01T08:18:00Z" });

    // idle -> cancelled: clears idle, sets cancelled_at and done_at
    setCachedTaskDetail(
      "m1",
      "todo_1",
      makeDetail({
        title: "Lifecycle task",
        phase: "cancelled",
        updated_at: "2026-12-01T08:30:00Z",
        effective_direction_name: "Core",
        done_at: "2026-12-01T08:30:00Z",
        cancelled_at: "2026-12-01T08:30:00Z",
      }),
    );
    row = getCachedTaskList("m1", "active")?.tasks[0];
    expect(row?.idle).toBeUndefined();
    expect(row?.done_at).toBe("2026-12-01T08:30:00Z");
    expect(row?.cancelled_at).toBe("2026-12-01T08:30:00Z");

    // cancelled -> reopened idle: clears cancelled_at and done_at
    setCachedTaskDetail(
      "m1",
      "todo_1",
      makeDetail({
        title: "Lifecycle task",
        phase: "idle",
        updated_at: "2026-12-01T08:40:00Z",
        effective_direction_name: "Core",
        done_at: null,
        cancelled_at: null,
        idle: { reason: "not_started" },
      }),
    );
    row = getCachedTaskList("m1", "active")?.tasks[0];
    expect(row?.done_at).toBeUndefined();
    expect(row?.cancelled_at).toBeUndefined();
    expect(row?.idle).toEqual({ reason: "not_started" });
    expect(row?.effective_direction_name).toBe("Core");
  });

  it("syncs across multiple cached filter scopes for the matching manager without touching other managers", () => {
    const m1Row: TaskSummary = {
      id: taskID("shared"),
      manager: taskManagerID("m1"),
      title: "M1 task",
      phase: "needs_you",
      updated_at: "2026-12-01T08:00:00Z",
      effective_direction_name: "Alpha",
      needs: { kind: "tool", since: "2026-12-01T07:55:00Z" },
    };
    const m2Row: TaskSummary = {
      id: taskID("shared"),
      manager: taskManagerID("m2"),
      title: "M2 task",
      phase: "needs_you",
      updated_at: "2026-12-01T08:00:00Z",
      effective_direction_name: "Beta",
      needs: { kind: "plan", since: "2026-12-01T07:50:00Z" },
    };

    setCachedTaskList("m1", { tasks: [m1Row], counts: { open: 1, closed: 0, needs_you: 1 }, fetchedAt: 100 }, "replace", "active");
    setCachedTaskList("m1", { tasks: [m1Row], counts: { open: 1, closed: 0, needs_you: 1 }, fetchedAt: 100 }, "replace", "needs_you");
    setCachedTaskList("m2", { tasks: [m2Row], counts: { open: 1, closed: 0, needs_you: 1 }, fetchedAt: 100 }, "replace", "active");

    setCachedTaskDetail(
      "m1",
      "shared",
      makeDetail({
        id: taskID("shared"),
        manager: taskManagerID("m1"),
        title: "M1 renamed",
        phase: "needs_you",
        updated_at: "2026-12-01T08:15:00Z",
        effective_direction_name: "Alpha",
        needs: { kind: "tool", since: "2026-12-01T07:55:00Z" },
      }),
    );

    expect(getCachedTaskList("m1", "active")?.tasks[0]).toMatchObject({
      title: "M1 renamed",
      effective_direction_name: "Alpha",
      needs: { kind: "tool", since: "2026-12-01T07:55:00Z" },
    });
    expect(getCachedTaskList("m1", "needs_you")?.tasks[0]).toMatchObject({
      title: "M1 renamed",
      effective_direction_name: "Alpha",
      needs: { kind: "tool", since: "2026-12-01T07:55:00Z" },
    });
    expect(getCachedTaskList("m2", "active")?.tasks[0]).toEqual(m2Row);
  });
});
