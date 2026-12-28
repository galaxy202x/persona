import { deleteConversation, readDashboardCount } from "./conversation-delete-action";
import { afterEach, expect, it, vi } from "vitest";
import { applyCompleteSessions, getSession, getState, markConversationDeleted, refreshAssistant, reset, upsertSession } from "./store";
import { conversationDeleteAllowed } from "./conversation-delete";
import type { Session } from "./types";

const row = (patch: Partial<Session> = {}): Session => ({ machine_id: "hub", session_id: "chat", status: "idle", title: "Trip", cwd: "", assistant: true, ...patch });
afterEach(() => { reset(); vi.unstubAllGlobals(); });

it("only offers deletion for ordinary inactive assistant conversations on a capable hub", () => {
  const opts = { supported: true, main: false, builtIn: false, pending: false, pinned: false, leader: false, grouped: false };
  expect(conversationDeleteAllowed(row(), opts)).toBe(true);
  for (const patch of [{ supported: false }, { main: true }, { builtIn: true }, { pending: true }, { pinned: true }, { leader: true }, { grouped: true }]) {
    expect(conversationDeleteAllowed(row(), { ...opts, ...patch })).toBe(false);
  }
  // Unpinning or removing from a sidebar group restores delete eligibility immediately.
  expect(conversationDeleteAllowed(row(), { ...opts, pinned: false, grouped: false })).toBe(true);
  // Archived conversations keep stored tags, so custom sidebar group protection does not block deleting them.
  expect(conversationDeleteAllowed(row({ archived: true }), { ...opts, grouped: true })).toBe(true);
  for (const patch of [{ status: "working" }, { status: "blocked" }, { starting: true }, { waiting: true }, { background_working: true }, { deleted: true }, { assistant: false }]) expect(conversationDeleteAllowed(row(patch), opts)).toBe(false);
});

it("removes cached rows and never lets a late complete read or push revive a deleted chat", () => {
  upsertSession(row());
  upsertSession(row({ machine_id: "other" }));
  markConversationDeleted("hub", "chat");
  expect(getState().sessions.hub).toEqual([]);
  expect(getSession("hub", "chat")?.deleted).toBe(true);
  expect(getSession("other", "chat")?.deleted).not.toBe(true);
  upsertSession(row());
  applyCompleteSessions([row()]);
  expect(getState().sessions.hub).toEqual([]);
  expect(getSession("hub", "chat")?.deleted).toBe(true);
  reset();
  upsertSession(row());
  expect(getSession("hub", "chat")?.deleted).not.toBe(true);
});

it("filters an assistant read which started before deletion", async () => {
  vi.stubGlobal("localStorage", { getItem: () => "tok", setItem() {}, removeItem() {} });
  let release!: (r: Response) => void;
  vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((r) => { release = r; })));
  const reading = refreshAssistant();
  markConversationDeleted("hub", "chat");
  release(new Response(JSON.stringify({ machine_id: "hub", main: "main", conversations: [row()] })));
  await reading;
  expect(getState().assistant?.conversations).toEqual([]);
});

it("does not apply a deletion response from before an account reset", async () => {
  vi.stubGlobal("localStorage", { getItem: () => "tok", setItem() {}, removeItem() {} });
  let release!: (r: Response) => void;
  vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((r) => { release = r; })));
  const deleting = deleteConversation(row());
  reset();
  upsertSession(row());
  release(new Response('{"ok":true,"deleted":true}'));
  await deleting;
  expect(getSession("hub", "chat")?.deleted).not.toBe(true);
});

it("recognizes an explicit tombstone DTO and denies all session capabilities", () => {
  upsertSession(row());
  applyCompleteSessions([row({ deleted: true, status: "offline", title: "Conversation deleted" })]);
  expect(getState().sessions.hub).toEqual([]);
  expect(getSession("hub", "chat")).toMatchObject({ deleted: true, title: "", capabilities: {} });
});

it("uses the row's manager and machine and keeps linked tasks when another device deleted it", async () => {
  vi.stubGlobal("localStorage", { getItem: () => "tok", setItem() {}, removeItem() {} });
  const fetcher = vi.fn(async (_url: string, _init?: RequestInit) => Response.json({ error: "Deleted", code: "conversation_deleted" }, { status: 410 }));
  vi.stubGlobal("fetch", fetcher);
  const tasks = getState().todos;
  await deleteConversation(row({ manager: "manager-other" }));
  expect(new Headers(fetcher.mock.calls[0][1]?.headers).get("X-Persona-Manager")).toBe("manager-other");
  expect(getSession("hub", "chat")?.deleted).toBe(true);
  expect(getState().todos).toBe(tasks);
});

it("previews the count on the selected manager and machine with a read-only request", async () => {
  vi.stubGlobal("localStorage", { getItem: () => "tok", setItem() {}, removeItem() {} });
  const fetcher = vi.fn(async (_url: string, _init?: RequestInit) => Response.json({ dashboard_count: 2 }));
  vi.stubGlobal("fetch", fetcher);
  expect(await readDashboardCount(row({ manager: "manager-other" }))).toBe(2);
  const [[url, init]] = fetcher.mock.calls;
  expect(String(url)).toContain("/assistant/conversations/chat/delete-preview?machine_id=hub");
  expect(init?.method ?? "GET").toBe("GET");
  expect(new Headers(init?.headers).get("X-Persona-Manager")).toBe("manager-other");
});

it("sends end_direction=true, clears leaders/pins, and refreshes the direction tree", async () => {
  vi.stubGlobal("localStorage", { getItem: () => "tok", setItem() {}, removeItem() {} });
  getState().assistant = {
    machine_id: "hub",
    main: "main",
    leaders: ["chat", "keep-dir"],
    pinned_conversations: [{ conversation_id: "chat", machine_id: "hub" }],
    conversations: [row()],
  } as NonNullable<ReturnType<typeof getState>["assistant"]>;
  const fetcher = vi.fn(async (url: string, init?: RequestInit) => {
    if (init?.method === "DELETE") return Response.json({ ok: true, deleted: true, direction_ended: true });
    if (String(url).includes("/assistant/directions/tree")) return Response.json({ directions: [] });
    return Response.json({});
  });
  vi.stubGlobal("fetch", fetcher);
  await deleteConversation(row(), { endDirection: true });
  const deleteCall = fetcher.mock.calls.find(([, init]) => init?.method === "DELETE");
  expect(deleteCall).toBeDefined();
  expect(JSON.parse(deleteCall![1]?.body as string)).toEqual({ machine_id: "hub", end_direction: true });
  expect(getSession("hub", "chat")?.deleted).toBe(true);
  expect(getState().assistant?.leaders).toEqual(["keep-dir"]);
  expect(getState().assistant?.pinned_conversations).toEqual([]);
  expect(fetcher.mock.calls.some(([url]) => String(url).includes("/assistant/directions/tree"))).toBe(true);
});
