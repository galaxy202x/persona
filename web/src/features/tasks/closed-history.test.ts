import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, setToken } from "../../lib/api";
import { resetRoster, setRoster } from "../../lib/managers";
import { getState, putTodo, refreshTodos, reset, updateTodoCache } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import { deleteTodo } from "../../lib/todo-writes";
import type { Session } from "../../lib/types";
import { resolveConversationDerived } from "../../lib/session-relations";
import {
  closedHistoryError,
  forgetScopedTaskMembership,
  invalidateScopedTaskMembership,
  loadConversationHistoryPage,
  loadOlderClosed,
  noteScopedConversationTasks,
  resetScopedConversationMemberships,
  scopedTaskIdsForConversation,
} from "./closed-history";

const api = vi.hoisted(() => vi.fn<(path: string, init?: RequestInit) => Promise<unknown>>());
vi.mock("../../lib/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/api")>()),
  api,
}));

beforeEach(() => {
  reset();
  resetScopedConversationMemberships();
  // The strict `/tasks?filter=closed` transport is capability-gated; advertise the contract for these tests.
  getState().features = ["tasks_contracts_v1"];
  api.mockReset();
});

afterEach(() => {
  vi.unstubAllGlobals();
  reset();
  resetScopedConversationMemberships();
  resetRoster();
});

describe("conversation-scoped history: Core /tasks filter (#34745)", () => {
  const conv = "conv_target";
  const summary = {
    id: "task_closed", title: "Closed Core task", phase: "done", manager: "work",
    updated_at: "2026-12-20T00:00:00Z", done_at: "2026-12-20T00:00:00Z",
  };
  const legacyRow = {
    id: "legacy_closed", title: "Closed legacy task", done_at: "2026-12-19T00:00:00Z",
    created_at: "2026-12-01T00:00:00Z", updated_at: "2026-12-19T00:00:00Z", manager: "work",
  };
  const rosterWith = (flag: boolean | undefined, online = true) => setRoster({
    default: "work",
    managers: [{ id: "work", name: "Work", online, tasks_contracts_v1: true, tasks_conversation_filter_v1: flag }],
  });
  const conversationSession = (id: string): Session => ({
    machine_id: "m1", manager: "work", session_id: id, title: id, assistant: true,
    cwd: "", status: "idle", updated_at: "2026-12-20T00:00:00Z",
  });
  const derivedTodosFor = (conversationId: string) => {
    const conversation = conversationSession(conversationId);
    return resolveConversationDerived({
      conversation,
      sessions: [],
      conversations: [conversation],
      todos: getState().todos,
      machineNames: new Map(),
      scopedTaskIds: scopedTaskIdsForConversation(conversationId),
    }).derivedTodos.map((todo) => todo.id);
  };
  const cachedRow = (id: string, patch: Partial<Todo> = {}): Todo => ({
    id, title: id, manager: "work", created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-20T00:00:00Z", done_at: "2026-12-20T00:00:00Z", ...patch,
  });

  it("reads the closed Core page with the conversation query, manager header and cursor", async () => {
    rosterWith(true);
    api.mockResolvedValueOnce({ tasks: [summary], next_cursor: "task-cursor-2" });

    const result = await loadConversationHistoryPage({ conversationId: conv, manager: "work", cursor: "task-cursor-1" });

    const [path, init] = api.mock.calls[0]!;
    const url = new URL(path, "http://hub");
    expect(url.pathname).toBe("/tasks");
    expect(url.searchParams.get("related_conversation_id")).toBe(conv);
    expect(url.searchParams.get("filter")).toBe("closed");
    expect(url.searchParams.get("cursor")).toBe("task-cursor-1");
    expect(new Headers(init?.headers).get("X-Persona-Manager")).toBe("work");
    expect(result).toMatchObject({ nextCursor: "task-cursor-2", hasMore: true });
    expect(result.rows.map((row) => row.id)).toEqual(["task_closed"]);
    expect(getState().todos.map((row) => row.id)).toContain("task_closed");
    expect(getState().olderClosedTodos.map((row) => row.id)).toContain("task_closed");
    expect(api).toHaveBeenCalledTimes(1);
  });

  it("sends include=owner_rows on the first Core page and every cursor page", async () => {
    rosterWith(true);
    api.mockResolvedValueOnce({ tasks: [], next_cursor: "task-cursor-2" });
    api.mockResolvedValueOnce({ tasks: [], next_cursor: undefined });

    await loadConversationHistoryPage({ conversationId: conv, manager: "work" });
    await loadConversationHistoryPage({
      conversationId: conv, manager: "work", cursor: "task-cursor-2", transport: "tasks",
    });

    expect(api.mock.calls).toHaveLength(2);
    for (const [path] of api.mock.calls) {
      const url = new URL(path, "http://hub");
      expect(url.searchParams.get("include")).toBe("owner_rows");
      expect(url.searchParams.get("related_conversation_id")).toBe(conv);
    }
    expect(new URL(api.mock.calls[1]![0], "http://hub").searchParams.get("cursor")).toBe("task-cursor-2");
  });

  it("keeps the exact legacy /todos read when the target manager lacks the capability", async () => {
    rosterWith(false);
    api.mockResolvedValueOnce({ todos: [legacyRow], has_more: true, next_cursor: "legacy-2" });

    const result = await loadConversationHistoryPage({ conversationId: conv, manager: "work" });

    const [path] = api.mock.calls[0]!;
    const url = new URL(path, "http://hub");
    expect(url.pathname).toBe("/todos");
    expect(url.searchParams.get("related_conversation_id")).toBe(conv);
    expect(url.searchParams.get("fields")).toBe("list");
    expect(url.searchParams.get("filter")).toBeNull();
    expect(result).toMatchObject({ nextCursor: "legacy-2", hasMore: true });
    expect(result.rows.map((row) => row.id)).toEqual(["legacy_closed"]);
  });

  it("uses the aggregate hello flag only while the roster row is unknown", async () => {
    resetRoster();
    getState().features = ["tasks_contracts_v1", "tasks_conversation_filter_v1"];
    api.mockResolvedValueOnce({ tasks: [], next_cursor: undefined });
    await loadConversationHistoryPage({ conversationId: conv, manager: "work" });
    expect(new URL(api.mock.calls[0]![0], "http://hub").pathname).toBe("/tasks");
  });

  it("makes one legacy retry on a stale capability 409, then pages with the legacy cursor", async () => {
    rosterWith(true);
    const refusal = new ApiError(409, "conversation filter unavailable", { code: "task_conversation_filter_unavailable" });
    api.mockRejectedValueOnce(refusal);
    api.mockResolvedValueOnce({ todos: [legacyRow], has_more: true, next_cursor: "legacy-2" });
    api.mockResolvedValueOnce({ todos: [], has_more: false });

    const first = await loadConversationHistoryPage({ conversationId: conv, manager: "work" });
    expect(first).toMatchObject({ nextCursor: "legacy-2", transport: "legacy" });
    const second = await loadConversationHistoryPage({
      conversationId: conv, manager: "work", cursor: first.nextCursor, transport: first.transport,
    });
    expect(second.transport).toBe("legacy");
    expect(api.mock.calls).toHaveLength(3);
    expect(new URL(api.mock.calls[0]![0], "http://hub").pathname).toBe("/tasks");
    expect(new URL(api.mock.calls[1]![0], "http://hub").pathname).toBe("/todos");
    expect(new URL(api.mock.calls[2]![0], "http://hub").pathname).toBe("/todos");
    expect(new URL(api.mock.calls[2]![0], "http://hub").searchParams.get("cursor")).toBe("legacy-2");
  });

  it("does not replay a later Core cursor against /todos after an error", async () => {
    rosterWith(true);
    const refusal = new ApiError(400, "invalid cursor", { code: "invalid_task_cursor" });
    api.mockRejectedValueOnce(refusal);
    await expect(loadConversationHistoryPage({ conversationId: conv, manager: "work", cursor: "task-cursor-1" }))
      .rejects.toBe(refusal);
    expect(api).toHaveBeenCalledTimes(1);
  });

  it.each([
    ["no resolved direction", undefined],
    ["another resolved direction", "conv_other"],
  ])("keeps a cold closed row with %s visible to conversation-derived relations", async (_label, direction) => {
    rosterWith(true);
    const id = direction ? "cold_other_direction" : "cold_no_direction";
    const childId = `${id}_child`;
    updateTodoCache(() => ({ todos: [cachedRow(childId, { part_of: id })] }));
    api.mockResolvedValueOnce({
      tasks: [{ ...summary, id, ...(direction ? { effective_direction_id: direction } : {}) }],
      next_cursor: undefined,
    });

    const result = await loadConversationHistoryPage({ conversationId: conv, manager: "work" });

    const row = result.rows.find((todo) => todo.id === id)!;
    // The wire row is untouched; the proved membership lives in the per-conversation overlay.
    expect(row.conversation_id).toBeUndefined();
    expect(row.effective_direction_id).toBe(direction);
    expect(row.origin).toBe(direction);
    expect(scopedTaskIdsForConversation(conv)?.has(id)).toBe(true);
    expect(derivedTodosFor(conv)).toEqual(expect.arrayContaining([id, childId]));
  });

  it("keeps cached rows and their fields/position, recording only the separate membership overlay", async () => {
    rosterWith(true);
    const before = cachedRow("row_before");
    const existing = cachedRow("cold_existing", {
      title: "Cached title", origin: "conv_other", effective_direction_id: "conv_other",
    });
    const after = cachedRow("row_after");
    updateTodoCache(() => ({ todos: [before, existing, after], olderClosedTodos: [existing] }));
    api.mockResolvedValueOnce({
      tasks: [{ ...summary, id: existing.id, title: "Server title", effective_direction_id: "conv_other" }],
      next_cursor: undefined,
    });

    await loadConversationHistoryPage({ conversationId: conv, manager: "work" });

    expect(getState().todos.map((todo) => todo.id)).toEqual([before.id, existing.id, after.id]);
    const merged = getState().todos[1]!;
    expect(merged.title).toBe("Cached title");
    expect(merged.origin).toBe("conv_other");
    expect(merged.effective_direction_id).toBe("conv_other");
    expect(merged.conversation_id).toBeUndefined();
    expect(getState().olderClosedTodos).toHaveLength(1);
    expect(getState().olderClosedTodos[0]).toMatchObject({ id: existing.id, origin: "conv_other" });
    expect(getState().olderClosedTodos[0]?.conversation_id).toBeUndefined();
    expect(scopedTaskIdsForConversation(conv)?.has(existing.id)).toBe(true);
    expect(derivedTodosFor(conv)).toContain(existing.id);
  });

  it("does not rewrite an existing matching origin, direction or known conversation", async () => {
    rosterWith(true);
    const matchingOrigin = cachedRow("matching_origin", { origin: conv, effective_direction_id: "conv_other" });
    const knownConversation = cachedRow("known_conversation", { conversation_id: "conv_other" });
    updateTodoCache(() => ({ todos: [matchingOrigin, knownConversation] }));
    api.mockResolvedValueOnce({
      tasks: [
        { ...summary, id: matchingOrigin.id, effective_direction_id: "conv_other" },
        { ...summary, id: knownConversation.id },
        { ...summary, id: "current_direction", effective_direction_id: conv },
      ],
      next_cursor: undefined,
    });

    const result = await loadConversationHistoryPage({ conversationId: conv, manager: "work" });

    expect(getState().todos.find((todo) => todo.id === matchingOrigin.id)).toMatchObject({
      origin: conv, effective_direction_id: "conv_other",
    });
    expect(getState().todos.find((todo) => todo.id === matchingOrigin.id)?.conversation_id).toBeUndefined();
    expect(getState().todos.find((todo) => todo.id === knownConversation.id)?.conversation_id).toBe("conv_other");
    expect(result.rows.find((todo) => todo.id === "current_direction")).toMatchObject({
      origin: conv, effective_direction_id: conv,
    });
    expect(result.rows.find((todo) => todo.id === "current_direction")?.conversation_id).toBeUndefined();
  });

  it("keeps conversations A and B memberships independent for the same cold closed task", async () => {
    rosterWith(true);
    const id = "cold_shared";
    api.mockResolvedValue({
      tasks: [{ ...summary, id, effective_direction_id: "conv_other" }],
      next_cursor: undefined,
    });

    await loadConversationHistoryPage({ conversationId: "conv_a", manager: "work" });
    await loadConversationHistoryPage({ conversationId: "conv_b", manager: "work" });

    expect(scopedTaskIdsForConversation("conv_a")?.has(id)).toBe(true);
    expect(scopedTaskIdsForConversation("conv_b")?.has(id)).toBe(true);
    expect(scopedTaskIdsForConversation("conv_unrelated")).toBeUndefined();
    // The two scoped reads share one cache row and never write either conversation into its wire field.
    expect(getState().todos.filter((todo) => todo.id === id)).toHaveLength(1);
    expect(getState().todos.find((todo) => todo.id === id)).toMatchObject({
      origin: "conv_other", effective_direction_id: "conv_other",
    });
    expect(getState().todos.find((todo) => todo.id === id)?.conversation_id).toBeUndefined();
    expect(derivedTodosFor("conv_a")).toContain(id);
    expect(derivedTodosFor("conv_b")).toContain(id);
    expect(derivedTodosFor("conv_unrelated")).not.toContain(id);
  });

  it("survives a global /tasks refresh without losing either membership or changing part_of/origin", async () => {
    rosterWith(true);
    const id = "cold_shared";
    const childId = `${id}_child`;
    updateTodoCache(() => ({
      todos: [cachedRow(childId, { part_of: id, origin: "conv_other", effective_direction_id: "conv_other" })],
      olderClosedTodos: [cachedRow(childId, { part_of: id, origin: "conv_other", effective_direction_id: "conv_other" })],
    }));
    api.mockImplementation(async (path, init) => {
      const options = (init ?? {}) as RequestInit & {
        query?: Record<string, string>;
        onResponse?: (headers: Headers, status: number) => void;
      };
      const url = new URL(path, "http://hub");
      for (const [key, value] of Object.entries(options.query ?? {})) url.searchParams.set(key, value);
      if (url.searchParams.has("related_conversation_id")) {
        return { tasks: [{ ...summary, id, effective_direction_id: "conv_other" }], next_cursor: undefined };
      }
      if (url.searchParams.get("filter") === "active") {
        options.onResponse?.(new Headers({ "X-Persona-Tasks-Owner-Rows": "1" }), 200);
        return { tasks: [], next_cursor: undefined };
      }
      // The global closed window still holds the task: applyTodos replaces the cached copy.
      return {
        tasks: [
          { ...summary, id, effective_direction_id: "conv_other" },
          { ...summary, id: childId, part_of: id, effective_direction_id: "conv_other" },
        ],
        next_cursor: undefined,
      };
    });

    await loadConversationHistoryPage({ conversationId: "conv_a", manager: "work" });
    await loadConversationHistoryPage({ conversationId: "conv_b", manager: "work" });
    await refreshTodos();

    const parent = getState().todos.find((todo) => todo.id === id)!;
    expect(parent.origin).toBe("conv_other");
    expect(parent.effective_direction_id).toBe("conv_other");
    expect(parent.conversation_id).toBeUndefined();
    const child = getState().todos.find((todo) => todo.id === childId)!;
    expect(child.part_of).toBe(id);
    expect(child.origin).toBe("conv_other");
    expect(child.effective_direction_id).toBe("conv_other");
    // The overlay, not the replaceable wire row, still proves both conversations' membership.
    expect(scopedTaskIdsForConversation("conv_a")?.has(id)).toBe(true);
    expect(scopedTaskIdsForConversation("conv_b")?.has(id)).toBe(true);
    expect(derivedTodosFor("conv_a")).toEqual(expect.arrayContaining([id, childId]));
    expect(derivedTodosFor("conv_b")).toEqual(expect.arrayContaining([id, childId]));
  });

  it("replaces only the reread conversation after a complete Core read disproves a stale task", async () => {
    rosterWith(true);
    updateTodoCache(() => ({ todos: [cachedRow("stale"), cachedRow("current")] }));
    noteScopedConversationTasks(conv, ["stale", "current"]);
    noteScopedConversationTasks("conv_other", ["stale"]);
    api.mockResolvedValueOnce({ tasks: [{ ...summary, id: "current" }], next_cursor: undefined });

    await loadConversationHistoryPage({ conversationId: conv, manager: "work" });

    expect([...(scopedTaskIdsForConversation(conv) ?? [])]).toEqual(["current"]);
    expect(scopedTaskIdsForConversation("conv_other")?.has("stale")).toBe(true);
    expect(derivedTodosFor(conv)).toEqual(["current"]);
  });

  it("reconciles a first-page reread at the terminal cursor page", async () => {
    rosterWith(true);
    noteScopedConversationTasks(conv, ["stale", "kept"]);
    api.mockResolvedValueOnce({ tasks: [{ ...summary, id: "kept" }], next_cursor: "task-cursor-2" });
    api.mockResolvedValueOnce({ tasks: [], next_cursor: undefined });

    const first = await loadConversationHistoryPage({ conversationId: conv, manager: "work" });
    expect(scopedTaskIdsForConversation(conv)?.has("stale")).toBe(true);

    await loadConversationHistoryPage({
      conversationId: conv, manager: "work", cursor: first.nextCursor, transport: "tasks",
    });

    expect(scopedTaskIdsForConversation(conv)?.has("stale")).toBe(false);
    expect(scopedTaskIdsForConversation(conv)?.has("kept")).toBe(true);
  });

  it("does not let a late first page from a superseded reread repollute the completed set", async () => {
    rosterWith(true);
    let resolveOld!: (value: unknown) => void;
    api.mockImplementationOnce(() => new Promise((resolve) => { resolveOld = resolve; }));
    api.mockResolvedValueOnce({ tasks: [{ ...summary, id: "newer" }], next_cursor: undefined });

    const older = loadConversationHistoryPage({ conversationId: conv, manager: "work" });
    const newer = loadConversationHistoryPage({ conversationId: conv, manager: "work" });
    await newer;
    resolveOld({ tasks: [{ ...summary, id: "late_old" }], next_cursor: undefined });
    await older;

    expect(scopedTaskIdsForConversation(conv)?.has("newer")).toBe(true);
    expect(scopedTaskIdsForConversation(conv)?.has("late_old")).toBeFalsy();
  });

  it("keeps previous proofs when a legacy page cannot prove that the server applied the filter", async () => {
    rosterWith(false);
    noteScopedConversationTasks(conv, ["stale"]);
    api.mockResolvedValueOnce({ todos: [legacyRow], has_more: false });

    await loadConversationHistoryPage({ conversationId: conv, manager: "work" });

    expect(scopedTaskIdsForConversation(conv)?.has("stale")).toBe(true);
    expect(scopedTaskIdsForConversation(conv)?.has(legacyRow.id)).toBe(false);
  });

  it("records legacy closed rows attributed via effective_direction_id or direction_id", async () => {
    rosterWith(false);
    const effDirRow = { ...legacyRow, id: "legacy_eff_dir", origin: "main", effective_direction_id: conv };
    const explicitDirRow = { ...legacyRow, id: "legacy_explicit_dir", origin: "main", direction_id: conv };
    const otherDirRow = { ...legacyRow, id: "legacy_other_dir", origin: "main", effective_direction_id: "conv_other" };
    api.mockResolvedValueOnce({ todos: [effDirRow, explicitDirRow, otherDirRow], has_more: false });

    await loadConversationHistoryPage({ conversationId: conv, manager: "work" });

    expect(scopedTaskIdsForConversation(conv)?.has("legacy_eff_dir")).toBe(true);
    expect(scopedTaskIdsForConversation(conv)?.has("legacy_explicit_dir")).toBe(true);
    expect(scopedTaskIdsForConversation(conv)?.has("legacy_other_dir")).toBe(false);
  });

  it("excludes cross-direction part_of children and their agents when resolving derivedTodos for a direction", async () => {
    rosterWith(false);
    const parentInA = { ...legacyRow, id: "parent_a", origin: "main", effective_direction_id: "dir_a" };
    const crossDirChild = cachedRow("child_b", {
      origin: "main",
      part_of: "parent_a",
      effective_direction_id: "dir_b",
      agents: [{ machine_id: "m1", session_id: "agent_b", title: "Worker B", linked_at: "2026-12-19T00:00:00Z" }],
    });
    const sameDirChild = cachedRow("child_a", {
      origin: "main",
      part_of: "parent_a",
      effective_direction_id: "dir_a",
    });
    const undirectedChild = cachedRow("child_none", {
      origin: "main",
      part_of: "parent_a",
    });
    const directlyOwnedCrossChild = cachedRow("child_direct_a", {
      origin: "dir_a",
      part_of: "parent_a",
      effective_direction_id: "dir_b",
    });
    updateTodoCache(() => ({ todos: [crossDirChild, sameDirChild, undirectedChild, directlyOwnedCrossChild] }));
    api.mockResolvedValueOnce({ todos: [parentInA], has_more: false });

    await loadConversationHistoryPage({ conversationId: "dir_a", manager: "work" });

    const dirConv = conversationSession("dir_a");
    const derived = resolveConversationDerived({
      conversation: dirConv,
      sessions: [],
      conversations: [dirConv],
      todos: getState().todos,
      machineNames: new Map(),
      scopedTaskIds: scopedTaskIdsForConversation("dir_a"),
    });
    const derivedIds = derived.derivedTodos.map((todo) => todo.id);
    expect(derivedIds).toEqual(expect.arrayContaining(["parent_a", "child_a", "child_none", "child_direct_a"]));
    expect(derivedIds).not.toContain("child_b");
    const derivedAgentIds = [...derived.derivedRecentAndActive, ...derived.derivedOlder].map((item) => item.sid);
    expect(derivedAgentIds).not.toContain("agent_b");
  });

  it("forgets stale direction membership when a task moves or clears direction via putTodo or legacy refresh", async () => {
    getState().features = [];
    const moved = cachedRow("dir_moved", { origin: "main", effective_direction_id: "dir_a", direction_id: "dir_a" });
    const cleared = cachedRow("dir_cleared", { origin: "main", effective_direction_id: "dir_a", direction_id: "dir_a" });
    const refreshed = cachedRow("dir_refreshed", { origin: "main", effective_direction_id: "dir_a" });
    updateTodoCache(() => ({ todos: [moved, cleared, refreshed] }));
    noteScopedConversationTasks("dir_a", ["dir_moved", "dir_cleared", "dir_refreshed"]);
    noteScopedConversationTasks("conv_other", ["dir_moved", "dir_cleared", "dir_refreshed"]);

    putTodo({ ...moved, effective_direction_id: "dir_b", direction_id: "dir_b" });
    putTodo({ ...cleared, effective_direction_id: "", direction_id: "" });

    expect(scopedTaskIdsForConversation("dir_a")?.has("dir_moved")).toBeFalsy();
    expect(scopedTaskIdsForConversation("dir_a")?.has("dir_cleared")).toBeFalsy();
    expect(derivedTodosFor("dir_a")).not.toContain("dir_moved");
    expect(derivedTodosFor("dir_a")).not.toContain("dir_cleared");
    expect(scopedTaskIdsForConversation("conv_other")?.has("dir_moved")).toBe(true);
    expect(scopedTaskIdsForConversation("conv_other")?.has("dir_cleared")).toBe(true);

    api.mockImplementation(async (path) => {
      if (path.split("?")[0] === "/todos") {
        return {
          todos: [
            { ...moved, effective_direction_id: "dir_b", direction_id: "dir_b" },
            { ...cleared, effective_direction_id: undefined, direction_id: undefined },
            cachedRow("dir_refreshed", { origin: "main" }),
          ],
        };
      }
      return {};
    });

    await refreshTodos({ invalidate: true });

    expect(scopedTaskIdsForConversation("dir_a")?.has("dir_refreshed")).toBeFalsy();
    expect(derivedTodosFor("dir_a")).not.toContain("dir_refreshed");
    expect(scopedTaskIdsForConversation("conv_other")?.has("dir_refreshed")).toBe(true);
  });

  it("drops only the removed direct conversation when a cached row explicitly moves or clears a task", () => {
    updateTodoCache(() => ({
      todos: [
        cachedRow("moved", { conversation_id: conv }),
        cachedRow("cleared", { origin: conv }),
      ],
    }));
    noteScopedConversationTasks(conv, ["moved", "cleared"]);
    noteScopedConversationTasks("conv_other", ["moved", "cleared"]);

    putTodo({ ...cachedRow("moved"), conversation_id: "conv_new" });
    putTodo({ ...cachedRow("cleared"), origin: "" });

    expect(scopedTaskIdsForConversation(conv)?.has("moved")).toBeFalsy();
    expect(scopedTaskIdsForConversation(conv)?.has("cleared")).toBeFalsy();
    // The same task can still be proved by another conversation; an unrelated overlay is not cleared.
    expect(scopedTaskIdsForConversation("conv_other")?.has("moved")).toBe(true);
    expect(scopedTaskIdsForConversation("conv_other")?.has("cleared")).toBe(true);
  });

  it("invalidates a moved conversation when a relation-complete legacy refresh replaces the row", async () => {
    getState().features = [];
    updateTodoCache(() => ({ todos: [cachedRow("moved", { conversation_id: conv })] }));
    noteScopedConversationTasks(conv, ["moved"]);
    noteScopedConversationTasks("conv_other", ["moved"]);
    api.mockImplementation(async (path) => {
      if (path.split("?")[0] === "/todos") {
        return { todos: [cachedRow("moved", { conversation_id: "conv_new" })] };
      }
      return {};
    });

    await refreshTodos({ invalidate: true });

    expect(scopedTaskIdsForConversation(conv)?.has("moved")).toBeFalsy();
    expect(scopedTaskIdsForConversation("conv_other")?.has("moved")).toBe(true);
  });

  it("invalidates with a keep set and forgets a deleted task from every conversation", async () => {
    noteScopedConversationTasks("conv_a", ["moved", "deleted"]);
    noteScopedConversationTasks("conv_b", ["moved", "deleted"]);

    invalidateScopedTaskMembership("moved", ["conv_b"]);
    expect(scopedTaskIdsForConversation("conv_a")?.has("moved")).toBeFalsy();
    expect(scopedTaskIdsForConversation("conv_b")?.has("moved")).toBe(true);

    api.mockResolvedValueOnce({ ok: true });
    await deleteTodo("deleted");

    expect(scopedTaskIdsForConversation("conv_a")?.has("deleted")).toBeFalsy();
    expect(scopedTaskIdsForConversation("conv_b")?.has("deleted")).toBeFalsy();
    expect(scopedTaskIdsForConversation("conv_b")?.has("moved")).toBe(true);
    // Targeted forgetting leaves other IDs in the same conversation untouched.
    forgetScopedTaskMembership("moved", ["conv_b"]);
    expect(scopedTaskIdsForConversation("conv_b")?.has("moved")).toBeFalsy();
  });

  it("does not read the omitted conversation_id in a narrow Core refresh as a clear", async () => {
    rosterWith(true);
    updateTodoCache(() => ({ todos: [cachedRow("moved", { conversation_id: conv })] }));
    noteScopedConversationTasks(conv, ["moved"]);
    api.mockImplementation(async (path, init) => {
      const url = new URL(path, "http://hub");
      const options = (init ?? {}) as RequestInit & {
        onResponse?: (headers: Headers, status: number) => void;
      };
      if (url.pathname !== "/tasks") return {};
      if (url.searchParams.get("filter") === "active") {
        options.onResponse?.(new Headers({ "X-Persona-Tasks-Owner-Rows": "1" }), 200);
        return { tasks: [{ ...summary, id: "moved" }], next_cursor: undefined };
      }
      return { tasks: [], next_cursor: undefined };
    });

    await refreshTodos({ invalidate: true });

    expect(getState().todos.find((todo) => todo.id === "moved")?.conversation_id).toBeUndefined();
    expect(scopedTaskIdsForConversation(conv)?.has("moved")).toBe(true);
  });

  it("drops proved memberships when the credential changes", () => {
    const values = new Map<string, string>();
    vi.stubGlobal("localStorage", {
      getItem: (key: string) => values.get(key) ?? null,
      setItem: (key: string, value: string) => { values.set(key, String(value)); },
      removeItem: (key: string) => { values.delete(key); },
    });
    setToken("overlay-owner-one");
    noteScopedConversationTasks("conv_a", ["task_one"]);
    expect(scopedTaskIdsForConversation("conv_a")?.has("task_one")).toBe(true);
    setToken("overlay-owner-two");
    expect(scopedTaskIdsForConversation("conv_a")).toBeUndefined();
  });
});

describe("closed to-do history (strict /tasks domain)", () => {
  it("keeps each manager's error until that manager's page succeeds", async () => {
    updateTodoCache(() => ({ closedCursors: {
      a: { has_more: true, next_cursor: "a-1" },
      b: { has_more: true, next_cursor: "b-1" },
    } }));
    api.mockRejectedValueOnce(new Error("First manager unavailable"));
    api.mockRejectedValueOnce(new Error("Second manager unavailable"));
    api.mockResolvedValueOnce({ tasks: [], next_cursor: undefined });

    await loadOlderClosed();
    expect(closedHistoryError(getState(), "a")).toBe("First manager unavailable");
    expect(closedHistoryError(getState(), "b")).toBe("Second manager unavailable");

    await loadOlderClosed("b");
    expect(closedHistoryError(getState(), "a")).toBe("First manager unavailable");
    expect(closedHistoryError(getState(), "b")).toBeNull();
    // Every non-session page now reads the Core closed domain with the manager header and the same owner_rows
    // projection the backbone seeded the cursor from.
    const paths = api.mock.calls.map(([path]) => path);
    expect(paths.every((p) => p.startsWith("/tasks?filter=closed&"))).toBe(true);
    expect(paths.every((p) => p.includes("include=owner_rows"))).toBe(true);
    expect(api.mock.calls.map(([, init]) => new Headers(init?.headers).get("X-Persona-Manager"))).toEqual(["a", "b", "b"]);
  });

  it("associates a failure with the cursor reached after skipping an empty page", async () => {
    updateTodoCache(() => ({ closedCursors: { a: { has_more: true, next_cursor: "a-1" } } }));
    api.mockResolvedValueOnce({ tasks: [], next_cursor: "a-2" });
    api.mockRejectedValueOnce(new Error("Page unavailable"));

    await loadOlderClosed("a");

    expect(getState().closedCursors.a).toEqual({ has_more: true, next_cursor: "a-2" });
    expect(closedHistoryError(getState(), "a")).toBe("Page unavailable");
    expect(api.mock.calls[0][0]).toContain("filter=closed");
    expect(api.mock.calls[0][0]).toContain("cursor=a-1");
  });

  it("maps closed task summaries into the cache and advances the opaque cursor", async () => {
    updateTodoCache(() => ({ closedCursors: { a: { has_more: true, next_cursor: "a-1" } } }));
    api.mockResolvedValueOnce({
      tasks: [
        { id: "todo_done", title: "Done", phase: "done", updated_at: "2026-12-01T00:00:00Z", done_at: "2026-12-01T00:00:00Z" },
        { id: "todo_open", title: "Open", phase: "working", updated_at: "2026-12-02T00:00:00Z" },
      ],
      next_cursor: "a-2",
    });

    await loadOlderClosed("a");

    const ids = getState().todos.map((t) => t.id);
    expect(ids).toContain("todo_done");
    // Only closed rows join the history cache.
    expect(getState().olderClosedTodos.map((t) => t.id)).toContain("todo_done");
    expect(getState().olderClosedTodos.map((t) => t.id)).not.toContain("todo_open");
    expect(getState().closedCursors.a).toEqual({ has_more: true, next_cursor: "a-2" });
  });

  it("routes a legacy base64 cursor to /todos even when the strict contract is advertised", async () => {
    const legacyCursor = Buffer.from(JSON.stringify({ created_at: "2026-10-01T00:00:00Z", id: "todo_boundary" })).toString("base64url");
    updateTodoCache(() => ({ closedCursors: { assistant: { has_more: true, next_cursor: legacyCursor } } }));
    api.mockResolvedValueOnce({
      todos: [{ id: "todo_legacy_older", title: "Older", done_at: "2026-10-01T00:00:00Z", created_at: "2026-10-01T00:00:00Z", updated_at: "2026-10-01T00:00:00Z" }],
      has_more: false,
    });

    await loadOlderClosed("assistant");

    expect(api.mock.calls[0]![0]).toContain("/todos?");
    expect(api.mock.calls[0]![0]).toContain(`cursor=${legacyCursor}`);
    expect(api.mock.calls[0]![0]).not.toContain("/tasks");
    expect(getState().todos.map((t) => t.id)).toContain("todo_legacy_older");
  });
});
