import { describe, expect, it } from "vitest";
import { ApiError } from "../../lib/api";
import { resolveTargetTasksCapability } from "./target-capability";

const current = { id: "current", name: "Current", online: true, tasks_contracts_v1: true, tasks_write_routes_v1: true };
const older = { id: "older", name: "Older", online: true };
const roster = { default: current.id, managers: [current, older] };

describe("resolveTargetTasksCapability", () => {
  it("resolves the linked manager before the selected manager or the default", () => {
    const selectedManager = current.id;
    expect(resolveTargetTasksCapability({ roster, selectedManager })).toEqual({
      status: "supported", manager: current.id, canWrite: true,
    });
    const readError = new ApiError(409, "Contract unavailable", { code: "tasks_contracts_unavailable" });
    // The roster entry exists but omits the flag (the real hub never sends false): the scoped refusal confirms
    // legacy for a known manager; only a missing entry stays retryable.
    const legacyTarget = { status: "confirmed_legacy", manager: older.id, canWrite: false };
    expect(resolveTargetTasksCapability({ roster, selectedManager, linkManager: ` ${older.id} `, readError })).toEqual(legacyTarget);
    expect(resolveTargetTasksCapability({ roster, selectedManager: older.id, readError })).toEqual(legacyTarget);
    expect(resolveTargetTasksCapability({ roster }).manager).toBe(current.id);
  });

  it("recognizes an explicit denial of the read contract from the target roster entry", () => {
    const managers = [current, { ...older, tasks_contracts_v1: false }];
    expect(resolveTargetTasksCapability({ roster: { ...roster, managers }, linkManager: older.id })).toEqual({
      status: "confirmed_legacy", manager: older.id, canWrite: false,
    });
  });

  it("keeps unknown targets unknown when a roster or the target's announcement is missing", () => {
    expect(resolveTargetTasksCapability({ selectedManager: current.id })).toEqual({
      status: "unknown", manager: current.id, canWrite: false,
    });
    for (const linkManager of [older.id, "missing"]) {
      expect(resolveTargetTasksCapability({ roster, linkManager })).toEqual({
        status: "unknown", manager: linkManager, canWrite: false,
      });
    }
  });

  it("keeps confirmed Core reads available when the write routes are unannounced", () => {
    const managers = [{ ...current, tasks_write_routes_v1: undefined }];
    expect(resolveTargetTasksCapability({ roster: { ...roster, managers } })).toEqual({
      status: "supported", manager: current.id, canWrite: false,
    });
  });

  it("reports a disconnected target as offline even when it had advertised writes", () => {
    const managers = [current, { ...current, ...older, online: false }];
    expect(resolveTargetTasksCapability({ roster: { ...roster, managers }, linkManager: older.id })).toEqual({
      status: "offline", manager: older.id, canWrite: false,
    });
  });

  it.each([
    { status: 503, code: "assistant_offline", expected: "offline" },
    { status: 401, code: "unauthorized", expected: "forbidden" },
    { status: 403, code: "other_manager", expected: "forbidden" },
    { status: 404, code: "no_manager", expected: "unknown" },
  ])("uses the addressed read's $status $code over a previously advertised capability", ({ status, code, expected }) => {
    const readError = new ApiError(status, code, { code });
    expect(resolveTargetTasksCapability({ roster, linkManager: current.id, readError })).toEqual({
      status: expected, manager: current.id, canWrite: false,
    });
  });

  const contractRefusal = new ApiError(409, "Contract unavailable", { code: "tasks_contracts_unavailable" });

  it.each([
    {
      name: "no entry (manager not registered yet)",
      rosterManagers: [current],
      manager: "pending",
      expected: "unknown",
    },
    {
      name: "entry present, flag omitted (the real legacy projection)",
      rosterManagers: [current, older],
      manager: older.id,
      expected: "confirmed_legacy",
    },
    {
      name: "entry present, explicit flag false",
      rosterManagers: [current, { ...older, tasks_contracts_v1: false }],
      manager: older.id,
      expected: "confirmed_legacy",
    },
    {
      name: "entry present, flag true wins over the stale refusal",
      rosterManagers: [current],
      manager: current.id,
      expected: "supported",
    },
  ] as const)("scoped 409 + roster: $name", ({ rosterManagers, manager, expected }) => {
    const result = resolveTargetTasksCapability({
      roster: { default: current.id, managers: [...rosterManagers] },
      linkManager: manager,
      readError: contractRefusal,
    });
    expect(result.status).toBe(expected);
    if (expected === "supported") {
      expect(result).toEqual({ status: "supported", manager: current.id, canWrite: true });
    } else {
      expect(result.manager).toBe(manager);
    }
  });

  it("keeps an omitted flag unknown without a refusal so the gate keeps probing", () => {
    expect(resolveTargetTasksCapability({ roster, linkManager: older.id })).toEqual({
      status: "unknown", manager: older.id, canWrite: false,
    });
  });

  it.each([
    new ApiError(404, "Task missing", { code: "task_not_found" }),
    new ApiError(404, "Route missing", {}),
    new ApiError(409, "Other conflict", {}),
    new ApiError(500, "Read failed", {}),
    new ApiError(503, "Service unavailable", {}),
    new TypeError("Network failure"),
  ])("keeps the capability unknown after %s", (readError) => {
    expect(resolveTargetTasksCapability({ roster, linkManager: older.id, readError })).toEqual({
      status: "unknown", manager: older.id, canWrite: false,
    });
  });
});
