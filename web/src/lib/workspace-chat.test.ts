// The Persona right-hand workspace's Agent roster (#40267): cancelled tasks leave the picker, open workers sort ahead
// of finished history and the history is capped while the shown Agent stays reachable.
import { describe, expect, it } from "vitest";
import { chatAgents, pickerChatAgents, RECENT_DONE_AGENT_LIMIT } from "./workspace-chat";
import type { Todo } from "./todos";
import type { Session } from "./types";

const agent = (sid: string) => ({ machine_id: "m1", session_id: sid, title: sid });

const todo = (id: string, patch: Partial<Todo> = {}): Todo => ({
  id, title: id, origin: "main", manager: "home", created_at: "2026-12-12T10:00:00Z",
  updated_at: "2026-12-12T10:00:00Z", agents: [agent(id)], ...patch,
} as Todo);

describe("chatAgents", () => {
  it("sorts open needs-you and working Agents ahead of closed history", () => {
    const todos = [
      todo("done-old", { updated_at: "2026-12-12T09:00:00Z", done_at: "2026-12-12T09:05:00Z", done_by: "auto" }),
      todo("working", { updated_at: "2026-12-12T11:00:00Z" }),
      todo("needs", { updated_at: "2026-12-12T10:00:00Z" }),
      todo("cancelled", { updated_at: "2026-12-12T12:00:00Z", cancelled_at: "2026-12-12T12:05:00Z" }),
    ];
    const sessions = {
      m1: [
        { machine_id: "m1", session_id: "working", title: "working", status: "working", state: "working" },
        { machine_id: "m1", session_id: "needs", title: "needs", status: "blocked", state: "needs_you" },
      ] as Session[],
    };
    const list = chatAgents(todos, sessions);
    expect(list.map((a) => a.todo.id)).toEqual(["needs", "working", "done-old", "cancelled"]);
    expect(list.find((a) => a.todo.id === "done-old")?.closed).toBe("done");
    expect(list.find((a) => a.todo.id === "cancelled")?.closed).toBe("cancelled");
  });

  it("marks a done task from its to-do even when its archived session is absent", () => {
    const list = chatAgents([todo("archived", { done_at: "2026-12-12T09:05:00Z", done_by: "auto" })], {});
    expect(list[0]?.state).toBeUndefined();
    expect(list[0]?.closed).toBe("done");
  });

  it("recognises the legacy cancelled representation without cancelled_at", () => {
    const list = chatAgents([todo("legacy", { done_at: "2026-12-12T09:05:00Z", done_by: "cancelled" })], {});
    expect(list[0]?.closed).toBe("cancelled");
  });
});

describe("pickerChatAgents", () => {
  const agents = chatAgents([
    todo("live", { updated_at: "2026-12-12T11:00:00Z" }),
    ...Array.from({ length: RECENT_DONE_AGENT_LIMIT + 3 }, (_, i) =>
      todo(`done-${i}`, { updated_at: `2026-12-12T${String(8 + i).padStart(2, "0")}:00:00Z`, done_at: "2026-12-12T09:00:00Z", done_by: "auto" })),
    todo("cancelled", { updated_at: "2026-12-12T12:00:00Z", cancelled_at: "2026-12-12T12:05:00Z" }),
  ], {});

  it("keeps open Agents active, drops cancelled ones and caps finished history", () => {
    const groups = pickerChatAgents(agents);
    expect(groups.active.map((a) => a.todo.id)).toEqual(["live"]);
    expect(groups.history).toHaveLength(RECENT_DONE_AGENT_LIMIT);
    // the newest done tasks survive the cap
    expect(groups.history.map((a) => a.todo.id)).toEqual(["done-7", "done-6", "done-5", "done-4", "done-3"]);
    expect(groups.history.some((a) => a.closed === "cancelled")).toBe(false);
  });

  it("always retains the explicitly shown finished Agent past the cap", () => {
    const shown = agents.find((a) => a.todo.id === "done-0")!;
    const groups = pickerChatAgents(agents, shown.key);
    expect(groups.history.some((a) => a.key === shown.key)).toBe(true);
    expect(groups.history).toHaveLength(RECENT_DONE_AGENT_LIMIT + 1);
  });

  it("keeps an explicitly shown cancelled Agent so its panel still has a subject", () => {
    const shown = agents.find((a) => a.todo.id === "cancelled")!;
    const groups = pickerChatAgents(agents, shown.key);
    expect(groups.active).toHaveLength(1);
    expect(groups.history.some((a) => a.key === shown.key && a.closed === "cancelled")).toBe(true);
  });
});
