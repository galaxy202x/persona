import { beforeAll, describe, expect, it } from "vitest";
import { initI18n } from "../../i18n";
import {
  taskActivityTime,
  taskIdleCue,
  taskIdleText,
  taskNeedsText,
  taskScopeLabel,
  taskStatusLabel,
} from "./status";

beforeAll(async () => {
  await initI18n("en");
});

describe("task status words (#24266)", () => {
  it("says why an idle task is idle when the hub does", () => {
    expect(taskStatusLabel({ phase: "idle", idle: { reason: "stopped", since: "2026-11-11T09:00:00Z" } })).toBe("Nobody is working on this");
    expect(taskStatusLabel({ phase: "idle", idle: { reason: "start_failed" } })).toBe("Didn't start");
    expect(taskStatusLabel({ phase: "idle", idle: { reason: "queued" } })).toBe("Queued");
    expect(taskStatusLabel({ phase: "idle", idle: { reason: "finished" } })).toBe("Follow-up");
    expect(taskStatusLabel({ phase: "idle", idle: { reason: "computer_offline" } })).toBe("Computer offline");
    expect(taskStatusLabel({ phase: "idle", idle: { reason: "not_started" } })).toBe("Open");
  });

  it("refines needs_you status labels by needs.kind and falls back for unknown or older hubs", () => {
    expect(taskStatusLabel({ phase: "needs_you", needs: { kind: "decision", since: "2026-12-01T10:00:00Z" } })).toBe("Needs you: make a decision");
    expect(taskStatusLabel({ phase: "needs_you", needs: { kind: "verify" } })).toBe("Ready for you to check");
    expect(taskStatusLabel({ phase: "needs_you", needs: { kind: "retry" } })).toBe("Didn't start");
    expect(taskStatusLabel({ phase: "needs_you", needs: { kind: "signin" } })).toBe("Needs you: sign in again");
    expect(taskStatusLabel({ phase: "needs_you", needs: { kind: "steps_proposed" } })).toBe("Needs you: confirm the steps");
    expect(taskStatusLabel({ phase: "needs_you", needs: { kind: "duplicate" } })).toBe("Needs you: is it a duplicate?");
    expect(taskStatusLabel({ phase: "needs_you", needs: { kind: "question" } })).toBe("Needs you: answer its question");
    expect(taskStatusLabel({ phase: "needs_you", needs: { kind: "plan" } })).toBe("Needs you: approve its plan");
    expect(taskStatusLabel({ phase: "needs_you", needs: { kind: "tool" } })).toBe("Needs you: approve an action");
    expect(taskStatusLabel({ phase: "needs_you", needs: { kind: "secret" } })).toBe("Needs you: enter a password or key");
    expect(taskStatusLabel({ phase: "needs_you", needs: { kind: "form" } })).toBe("Needs you: fill in a form");
    expect(taskStatusLabel({ phase: "needs_you", needs: { kind: "terminal" } })).toBe("Needs you: approve or answer in its terminal");

    expect(taskStatusLabel({ phase: "needs_you" })).toBe("Needs you");
    expect(taskStatusLabel({ phase: "needs_you", needs: { kind: "future_kind" as "plan" } })).toBe("Needs you");
    expect(taskNeedsText({ phase: "working", needs: { kind: "plan" } })).toBeUndefined();
    expect(taskStatusLabel({ phase: "working", needs: { kind: "plan" } })).toBe("Working");
  });

  it("keeps the phase alone for an older hub, another phase or a reason this build does not know", () => {
    expect(taskStatusLabel({ phase: "idle" })).toBe("Open");
    expect(taskStatusLabel({ phase: "working", idle: { reason: "stopped" } })).toBe("Working");
    expect(taskStatusLabel({ phase: "idle", idle: { reason: "a_later_reason" as "stopped" } })).toBe("Open");
    expect(taskIdleText({ phase: "done", idle: { reason: "stopped" } })).toBeUndefined();
  });

  it("gives a rail row a second line except for a task nobody has started", () => {
    expect(taskIdleCue({ phase: "idle", idle: { reason: "stopped" } })).toBe("Nobody is working on this");
    expect(taskIdleCue({ phase: "idle", idle: { reason: "not_started" } })).toBeUndefined();
    expect(taskIdleCue({ phase: "idle" })).toBeUndefined();
    expect(taskIdleCue(undefined)).toBeUndefined();
  });

  it("derives direction or project scope label with N-1 empty fallbacks", () => {
    expect(taskScopeLabel({ effective_direction_name: "  Release Ops  ", project: "api" })).toBe("Release Ops");
    expect(taskScopeLabel({ effective_direction_name: "   ", project: "  api  " })).toBe("api");
    expect(taskScopeLabel({ project: "web" })).toBe("web");
    expect(taskScopeLabel({ effective_direction_name: "", project: "   " })).toBeUndefined();
    expect(taskScopeLabel({})).toBeUndefined();
  });

  it("selects phase activity timestamps and falls back to updated_at when absent", () => {
    const updated = "2026-12-01T12:00:00Z";
    expect(taskActivityTime({ phase: "cancelled", cancelled_at: "2026-12-01T11:00:00Z", done_at: "2026-12-01T10:00:00Z", updated_at: updated })).toBe("2026-12-01T11:00:00Z");
    expect(taskActivityTime({ phase: "cancelled", done_at: "2026-12-01T10:00:00Z", updated_at: updated })).toBe("2026-12-01T10:00:00Z");
    expect(taskActivityTime({ phase: "cancelled", updated_at: updated })).toBe(updated);
    expect(taskActivityTime({ phase: "done", done_at: "2026-12-01T09:00:00Z", updated_at: updated })).toBe("2026-12-01T09:00:00Z");
    expect(taskActivityTime({ phase: "done", updated_at: updated })).toBe(updated);
    expect(taskActivityTime({ phase: "needs_you", needs: { kind: "plan", since: "2026-12-01T08:30:00Z" }, updated_at: updated })).toBe("2026-12-01T08:30:00Z");
    expect(taskActivityTime({ phase: "needs_you", needs: { kind: "plan" }, updated_at: updated })).toBe(updated);
    expect(taskActivityTime({ phase: "working", working: { reason: "starting", since: "2026-12-01T08:00:00Z" }, updated_at: updated })).toBe("2026-12-01T08:00:00Z");
    expect(taskActivityTime({ phase: "working", updated_at: updated })).toBe(updated);
    expect(taskActivityTime({ phase: "idle", idle: { reason: "stopped", since: "2026-12-01T07:00:00Z" }, updated_at: updated })).toBe("2026-12-01T07:00:00Z");
    expect(taskActivityTime({ phase: "idle", updated_at: updated })).toBe(updated);
    expect(taskActivityTime({ phase: "waiting", updated_at: updated })).toBe(updated);
    expect(taskActivityTime({ phase: "pending_review", updated_at: updated })).toBe(updated);
    expect(taskActivityTime({ phase: "future_phase" as "working", updated_at: updated })).toBe(updated);
  });
});
