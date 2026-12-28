// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, setToken } from "./api";
import {
  canConvertDirectionToPin,
  canPinConversation,
  conversationPinsSupported,
  endDirectionAndPin,
  resetConversationPinMutations,
  setConversationPinned,
} from "./assistant-conversation-pin-actions";
import {
  conversationPinIds,
  conversationPinsOrthogonal,
  isConversationPinned,
  matchesDisplayedPinnedConversation,
  parseConversationPins,
  resolveSidebarPinnedConversations,
} from "./assistant-conversation-pins";
import { readAssistantSnapshot, writeAssistantSnapshot } from "./assistant-snapshot";
import { chooseManager, resetManagerChoice } from "./manager-choice";
import { getState, refresh, reset } from "./store";
import type { AssistantInfo, Session } from "./types";

const chat = (id: string, extra: Partial<Session> = {}): Session =>
  ({
    machine_id: "hub",
    session_id: id,
    title: `Chat ${id}`,
    cwd: "/persona",
    status: "idle",
    state: "idle",
    assistant: true,
    origin: "user",
    updated_at: "2026-12-10T12:00:00Z",
    ...extra,
  }) as Session;

const json = (body: unknown, status = 200) =>
  Promise.resolve(new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } }));

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  reset();
  resetManagerChoice();
  resetConversationPinMutations();
});

afterEach(() => {
  reset();
  resetManagerChoice();
  resetConversationPinMutations();
  vi.unstubAllGlobals();
});

describe("assistant-conversation-pins pure helpers", () => {
  it("parses, trims, and deduplicates pinned_conversations while keeping hub order", () => {
    expect(
      parseConversationPins([
        { conversation_id: " c1 ", machine_id: " m1 " },
        { conversation_id: "c2", machine_id: "" },
        { conversation_id: "c1", machine_id: "m2" },
        { conversation_id: "", machine_id: "m1" },
        null,
      ]),
    ).toEqual([
      { conversation_id: "c1", machine_id: "m1" },
      { conversation_id: "c2", machine_id: "" },
    ]);
  });

  it("enforces role mutual exclusion across main, background_supervisor, and leaders", () => {
    const assistant = {
      main: "main-1",
      background_supervisor: "bg-1",
      leaders: ["dir-1"],
      pinned_conversations: [
        { conversation_id: "main-1", machine_id: "hub" },
        { conversation_id: "bg-1", machine_id: "hub" },
        { conversation_id: "dir-1", machine_id: "hub" },
        { conversation_id: "pin-1", machine_id: "hub" },
      ],
    };
    expect(conversationPinIds(assistant)).toEqual(["pin-1"]);
    expect(isConversationPinned(assistant, "pin-1")).toBe(true);
    expect(isConversationPinned(assistant, "dir-1")).toBe(false);
    expect(isConversationPinned(assistant, "main-1")).toBe(false);
  });

  it("allows pinning active directions in orthogonal mode while still excluding main and background_supervisor (#32533)", () => {
    const assistant = {
      main: "main-1",
      background_supervisor: "bg-1",
      leaders: ["dir-1", "dir-2"],
      conversation_pins_supported: true,
      conversation_pins_orthogonal: true,
      pinned_conversations: [
        { conversation_id: "main-1", machine_id: "hub" },
        { conversation_id: "bg-1", machine_id: "hub" },
        { conversation_id: "dir-1", machine_id: "hub" },
        { conversation_id: "pin-1", machine_id: "hub" },
      ],
    };
    expect(conversationPinsOrthogonal(assistant)).toBe(true);
    expect(conversationPinIds(assistant)).toEqual(["dir-1", "pin-1"]);
    expect(isConversationPinned(assistant, "dir-1")).toBe(true);
    expect(isConversationPinned(assistant, "dir-2")).toBe(false);
    expect(isConversationPinned(assistant, "main-1")).toBe(false);
    expect(isConversationPinned(assistant, "bg-1")).toBe(false);

    const resolved = resolveSidebarPinnedConversations({
      pins: assistant.pinned_conversations,
      main: assistant.main,
      backgroundSupervisor: assistant.background_supervisor,
      leaders: assistant.leaders,
      conversations: [chat("main-1"), chat("bg-1"), chat("dir-1"), chat("dir-2"), chat("pin-1")],
      orthogonal: true,
    });
    expect(resolved.map((s) => s.session_id)).toEqual(["dir-1", "pin-1"]);

    // Direction lead conversations can be pinned/unpinned directly in orthogonal mode, and Convert to pin is retired.
    expect(canPinConversation(chat("dir-1"), { assistant, leader: true })).toBe(true);
    expect(canPinConversation(chat("main-1"), { assistant, main: true })).toBe(false);
    expect(canPinConversation(chat("bg-1"), { assistant, builtIn: true })).toBe(false);
    expect(canPinConversation(chat("ext", { assistant: false }), { assistant, leader: true })).toBe(false);
    expect(canConvertDirectionToPin(chat("dir-1"), { assistant, leader: true })).toBe(false);
  });

  it("resolves pinned conversations in hub order including pinned scheduled tasks, excluding archived/deleted/aside/leaders", () => {
    const resolved = resolveSidebarPinnedConversations({
      pins: [
        { conversation_id: "dir-1", machine_id: "hub" },
        { conversation_id: "task-pin", machine_id: "hub" },
        { conversation_id: "archived-pin", machine_id: "hub" },
        { conversation_id: "aside-pin", machine_id: "hub" },
        { conversation_id: "deleted-pin", machine_id: "hub" },
        { conversation_id: "normal-pin", machine_id: "hub" },
      ],
      main: "main-1",
      backgroundSupervisor: "bg-1",
      leaders: ["dir-1"],
      conversations: [
        chat("main-1"),
        chat("dir-1"),
        chat("normal-pin"),
        chat("task-pin", { origin: "task" }),
        chat("archived-pin", { archived: true }),
        chat("aside-pin", { origin: "aside" }),
        chat("deleted-pin", { deleted: true }),
      ],
    });
    expect(resolved.map((s) => s.session_id)).toEqual(["task-pin", "normal-pin"]);
  });

  it("gates Pin/Convert eligibility on conversation_pins_supported, readOnly, role, origin, and manager", () => {
    const supported: Pick<AssistantInfo, "conversation_pins_supported" | "main" | "background_supervisor" | "leaders" | "manager"> = {
      conversation_pins_supported: true,
      main: "main",
      background_supervisor: "bg",
      leaders: ["dir"],
      manager: "mgr-a",
    };
    const legacy = { ...supported, conversation_pins_supported: false };

    expect(conversationPinsSupported(supported)).toBe(true);
    expect(conversationPinsSupported(supported, true)).toBe(false);
    expect(conversationPinsSupported(legacy)).toBe(false);

    expect(canPinConversation(chat("c1", { manager: "mgr-a" }), { assistant: supported })).toBe(true);
    expect(canPinConversation(chat("task-1", { origin: "task", manager: "mgr-a" }), { assistant: supported })).toBe(true);
    expect(canPinConversation(chat("c1"), { assistant: legacy })).toBe(false);
    expect(canPinConversation(chat("main"), { assistant: supported })).toBe(false);
    expect(canPinConversation(chat("bg"), { assistant: supported })).toBe(false);
    expect(canPinConversation(chat("dir"), { assistant: supported })).toBe(false);
    expect(canPinConversation(chat("c1"), { assistant: supported, main: true })).toBe(false);
    expect(canPinConversation(chat("c1"), { assistant: supported, leader: true })).toBe(false);
    expect(canPinConversation(chat("c1"), { assistant: supported, builtIn: true })).toBe(false);
    expect(canPinConversation(chat("c1", { origin: "aside" }), { assistant: supported })).toBe(false);
    expect(canPinConversation(chat("c1", { origin: "meeting" }), { assistant: supported })).toBe(false);
    expect(canPinConversation(chat("c1", { space: "health" }), { assistant: supported })).toBe(false);
    expect(canPinConversation(chat("c1", { is_subagent: true }), { assistant: supported })).toBe(false);
    expect(canPinConversation(chat("c1", { manager: "mgr-b" }), { assistant: supported })).toBe(false);

    expect(canConvertDirectionToPin(chat("dir", { manager: "mgr-a" }), { assistant: supported, leader: true })).toBe(true);
    expect(canConvertDirectionToPin(chat("dir", { manager: "mgr-a" }), { assistant: legacy, leader: true })).toBe(false);
    expect(canConvertDirectionToPin(chat("dir"), { assistant: supported, leader: false })).toBe(false);
    expect(canConvertDirectionToPin(chat("ext", { assistant: false }), { assistant: supported, leader: true })).toBe(false);
  });

  it("matches displayed pinned conversations by session_id and machine_id", () => {
    const displayed = [chat("c1", { machine_id: "hub-a" })];
    expect(matchesDisplayedPinnedConversation({ session_id: "c1", machine_id: "hub-a" }, displayed)).toBe(true);
    expect(matchesDisplayedPinnedConversation({ session_id: "c1", machine_id: "hub-b" }, displayed)).toBe(false);
    expect(matchesDisplayedPinnedConversation({ session_id: "c1", machine_id: "" }, displayed)).toBe(true);
  });

  it("strips conversation_pins_supported on restored offline snapshots while retaining pins for display", () => {
    setToken("test-token");
    try {
      const info: AssistantInfo = {
        machine_id: "hub",
        manager: "mgr-a",
        main: "main",
        leaders: ["dir"],
        pinned_conversations: [{ conversation_id: "p1", machine_id: "hub" }],
        conversation_pins_supported: true,
        conversations: [chat("main"), chat("dir"), chat("p1")],
      };
      writeAssistantSnapshot("mgr-a", "mgr-a", info);
      const restored = readAssistantSnapshot("mgr-a");
      expect(restored?.assistant.pinned_conversations).toEqual([{ conversation_id: "p1", machine_id: "hub" }]);
      expect(restored?.assistant.conversation_pins_supported).toBe(false);
      expect(conversationPinsSupported(restored?.assistant)).toBe(false);
    } finally {
      setToken("");
    }
  });
});

describe("assistant-conversation-pins mutations and Manager scoping", () => {
  it("sends explicit X-Persona-Manager header on pin/unpin/end-and-pin and applies optimistic updates", async () => {
    const calls: Array<{ path: string; method: string; manager: string | null }> = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string, init?: RequestInit) => {
        const path = new URL(url, "http://x").pathname;
        const headers = new Headers(init?.headers);
        calls.push({ path, method: init?.method ?? "GET", manager: headers.get("X-Persona-Manager") });
        if (path === "/api/v1/assistant") {
          return json({
            machine_id: "hub",
            manager: "mgr-2",
            online: true,
            main: "main",
            leaders: ["dir-1"],
            pinned_conversations: [],
            conversation_pins_supported: true,
            conversations: [chat("main", { manager: "mgr-2" }), chat("dir-1", { manager: "mgr-2" }), chat("c1", { manager: "mgr-2" })],
          });
        }
        if (path === "/api/v1/assistant/conversations/c1/pin" && init?.method === "POST") {
          return json({ conversation_id: "c1", pinned: true, changed: true });
        }
        if (path === "/api/v1/assistant/conversations/c1/pin" && init?.method === "DELETE") {
          return json({ conversation_id: "c1", pinned: false, changed: true });
        }
        if (path === "/api/v1/assistant/directions/dir-1/end-and-pin" && init?.method === "POST") {
          return json({ conversation_id: "dir-1", pinned: true, changed: true, ended: true });
        }
        return json({});
      }),
    );

    chooseManager("mgr-2");
    await refresh();
    expect(getState().assistant?.manager).toBe("mgr-2");

    await setConversationPinned(chat("c1", { manager: "mgr-2" }), true);
    expect(getState().assistant?.pinned_conversations?.map((p) => p.conversation_id)).toEqual(["c1"]);

    await setConversationPinned(chat("c1", { manager: "mgr-2" }), false);
    expect(getState().assistant?.pinned_conversations).toEqual([]);

    await endDirectionAndPin(chat("dir-1", { manager: "mgr-2" }));
    expect(getState().assistant?.leaders).toEqual([]);
    expect(getState().assistant?.pinned_conversations?.map((p) => p.conversation_id)).toEqual(["dir-1"]);

    const mutations = calls.filter((c) => c.method !== "GET");
    expect(mutations).toEqual([
      { path: "/api/v1/assistant/conversations/c1/pin", method: "POST", manager: "mgr-2" },
      { path: "/api/v1/assistant/conversations/c1/pin", method: "DELETE", manager: "mgr-2" },
      { path: "/api/v1/assistant/directions/dir-1/end-and-pin", method: "POST", manager: "mgr-2" },
    ]);
  });

  it("rolls back optimistic pin and never falls back from /end-and-pin to /end on failure", async () => {
    const mutationPaths: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string, init?: RequestInit) => {
        const path = new URL(url, "http://x").pathname;
        if (init?.method && init.method !== "GET") mutationPaths.push(`${init.method} ${path}`);
        if (path === "/api/v1/assistant") {
          return json({
            machine_id: "hub",
            online: true,
            main: "main",
            leaders: ["dir-1"],
            pinned_conversations: [{ conversation_id: "p0", machine_id: "hub" }],
            conversation_pins_supported: true,
            conversations: [chat("main"), chat("dir-1"), chat("p0"), chat("c1")],
          });
        }
        if (path === "/api/v1/assistant/conversations/c1/pin") {
          return json({ error: "pin limit reached", code: "conversation_pin_limit" }, 409);
        }
        if (path === "/api/v1/assistant/directions/dir-1/end-and-pin") {
          return json({ error: "role conflict", code: "conversation_role_conflict" }, 409);
        }
        return json({});
      }),
    );

    await refresh();
    await expect(setConversationPinned(chat("c1"), true)).rejects.toBeInstanceOf(ApiError);
    expect(getState().assistant?.pinned_conversations?.map((p) => p.conversation_id)).toEqual(["p0"]);

    await expect(endDirectionAndPin(chat("dir-1"))).rejects.toBeInstanceOf(ApiError);
    expect(getState().assistant?.leaders).toEqual(["dir-1"]);
    expect(getState().assistant?.pinned_conversations?.map((p) => p.conversation_id)).toEqual(["p0"]);
    expect(mutationPaths).not.toContain("POST /api/v1/assistant/directions/dir-1/end");
  });

  it("refuses speculative writes when conversation_pins_supported is false", async () => {
    const fetchMock = vi.fn((url: string) => {
      const path = new URL(url, "http://x").pathname;
      if (path === "/api/v1/assistant") {
        return json({
          machine_id: "hub",
          online: true,
          main: "main",
          leaders: ["dir-1"],
          conversation_pins_supported: false,
          conversations: [chat("main"), chat("dir-1"), chat("c1")],
        });
      }
      return json({});
    });
    vi.stubGlobal("fetch", fetchMock);

    await refresh();
    fetchMock.mockClear();

    await expect(setConversationPinned(chat("c1"), true)).rejects.toThrow();
    await expect(endDirectionAndPin(chat("dir-1"))).rejects.toThrow();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("pins active direction leads and atomically unpins+ends them optimistically with rollback on failure (#32533, #40229)", async () => {
    let failUnpin = false;
    let unpinLeaderSnapshot: string[] | undefined;
    let treeRefreshes = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string, init?: RequestInit) => {
        const path = new URL(url, "http://x").pathname;
        if (path === "/api/v1/assistant") {
          return json({
            machine_id: "hub",
            online: true,
            main: "main",
            leaders: ["dir-1"],
            pinned_conversations: [],
            conversation_pins_supported: true,
            conversation_pins_orthogonal: true,
            conversations: [chat("main"), chat("dir-1"), chat("c1")],
          });
        }
        if (path === "/api/v1/assistant/directions/tree") {
          treeRefreshes++;
          return json({ directions: [] });
        }
        if (path === "/api/v1/assistant/conversations/dir-1/pin" && init?.method === "POST") {
          return json({ conversation_id: "dir-1", pinned: true, changed: true });
        }
        if (path === "/api/v1/assistant/conversations/dir-1/pin" && init?.method === "DELETE") {
          unpinLeaderSnapshot = getState().assistant?.leaders;
          if (failUnpin) return json({ error: "temporary error" }, 500);
          return json({ conversation_id: "dir-1", pinned: false, changed: true, ended: true });
        }
        return json({});
      }),
    );

    await refresh();
    await setConversationPinned(chat("dir-1"), true);
    expect(getState().assistant?.pinned_conversations?.map((p) => p.conversation_id)).toEqual(["dir-1"]);
    expect(getState().assistant?.leaders).toEqual(["dir-1"]);

    failUnpin = true;
    await expect(setConversationPinned(chat("dir-1"), false)).rejects.toBeInstanceOf(ApiError);
    // Optimistically removed leader while in flight, then rolled back on failure.
    expect(unpinLeaderSnapshot).toEqual([]);
    expect(getState().assistant?.leaders).toEqual(["dir-1"]);

    failUnpin = false;
    treeRefreshes = 0;
    await setConversationPinned(chat("dir-1"), true);
    await setConversationPinned(chat("dir-1"), false);
    expect(getState().assistant?.pinned_conversations).toEqual([]);
    expect(getState().assistant?.leaders).toEqual([]);
    expect(treeRefreshes).toBeGreaterThanOrEqual(1);
  });

  it("optimistically clears sidebar group tags when pinning a grouped chat, preserves ordinary tags, and rolls back on error (#45539)", async () => {
    const groupedChat = chat("grp-1", { tags: ["work", "urgent"] });
    const seed = () => {
      getState().assistant = {
        machine_id: "mac-1",
        manager: "assistant",
        main: "main-1",
        conversation_pins_supported: true,
        conversation_pins_orthogonal: true,
        conversation_groups: [{ tag: "work", color: "blue" }],
        leaders: ["grp-1"],
        pinned_conversations: [],
        conversations: [groupedChat],
      } as unknown as AssistantInfo;
    };
    seed();

    let inFlightTags: string[] | undefined;
    let fail = true;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.endsWith("/api/v1/assistant/conversations/grp-1/pin") && init?.method === "POST") {
        inFlightTags = getState().assistant?.conversations.find((c) => c.session_id === "grp-1")?.tags;
        if (fail) {
          return new Response(JSON.stringify({ error: "conflict" }), { status: 409, headers: { "Content-Type": "application/json" } });
        }
        return new Response(JSON.stringify({ conversation_id: "grp-1", pinned: true, changed: true }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (url.endsWith("/api/v1/assistant")) {
        return new Response(JSON.stringify(getState().assistant), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      return new Response(JSON.stringify({}), { status: 200, headers: { "Content-Type": "application/json" } });
    }));

    // Failure path: optimistically strips group tag "work" while keeping ordinary tag "urgent", then rolls back on 409.
    await expect(setConversationPinned(groupedChat, true)).rejects.toBeInstanceOf(ApiError);
    expect(inFlightTags).toEqual(["urgent"]);
    expect(getState().assistant?.conversations.find((c) => c.session_id === "grp-1")?.tags).toEqual(["work", "urgent"]);
    expect(getState().assistant?.pinned_conversations).toEqual([]);
    expect(getState().assistant?.leaders).toEqual(["grp-1"]);

    // Success path: strips group tag, keeps ordinary tag, adds pin, and keeps grp-1 continuously in leaders.
    fail = false;
    await setConversationPinned(groupedChat, true);
    expect(getState().assistant?.conversations.find((c) => c.session_id === "grp-1")?.tags).toEqual(["urgent"]);
    expect(getState().assistant?.pinned_conversations).toEqual([{ conversation_id: "grp-1", machine_id: "hub" }]);
    expect(getState().assistant?.leaders).toEqual(["grp-1"]);
  });
});
