// @vitest-environment jsdom
// The sidebar's groups of Persona chats (#25940): assistant.conversation_groups, and the filter entries from an older hub.
import { showFullSidebar } from "../test/placed-entries";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
  const css = ((globalThis as { CSS?: Partial<typeof CSS> }).CSS ??= {});
  css.escape ??= (s: string) => s.replace(/[^\w-]/g, (c) => `\\${c}`);
});

import { initI18n, t } from "../i18n";
import { CODE_PROJECTS_LABS_KEY, CODE_PROJECTS_VIEW_KEY } from "../lib/code-projects-preferences";
import { getToken, setPairedToken } from "../lib/api";
import { conversationGroups, PINNED_DROP_TARGET, sameGroups, tagGroupFoldKey } from "../lib/conversation-groups";
import { movedTags } from "../lib/conversation-group-actions";
import { writeSidebarDerivedNav } from "../lib/labs";
import { writeAssistantSnapshot } from "../lib/assistant-snapshot";
import { chooseManager, MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../lib/manager-choice";
import { OP_HEADER } from "../lib/ops";
import { resetDirectionNames } from "../lib/direction-names";
import { resetDirectionTree, type DirectionTree } from "../lib/direction-tree";
import { writeSidebarConversationTreeEnabled } from "../lib/sidebar-conversation-tree";
import { getFeedState, type TaskPlan } from "../lib/feed";
import { setRecentCount } from "../lib/sidebar-recent";
import { setSidebarTimeSort } from "../lib/sidebar-time-sort";
import { connect, disconnect, getState, patchAssistant, refresh, refreshAssistant, reset, upsertSession } from "../lib/store";
import type { AssistantInfo, Session } from "../lib/types";
import { Toasts } from "../ui/atoms";
import { Sidebar } from "./shell/navigation/Sidebar";
import { HOLD_MS } from "./assistant/hold-arrange";
import { preloadHoldArrange } from "./assistant/hold-arrange-trigger";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const AT = "2026-12-01T10:00:00Z";
const conv = (session_id: string, title: string, extra: Partial<Session> = {}): Session => ({
  machine_id: "hub",
  session_id,
  title,
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  origin: "user",
  updated_at: AT,
  ...extra,
});

let host: HTMLDivElement;
let root: Root;
let assistantBody: AssistantInfo;
let plansBody: Record<string, TaskPlan>;
let directionTree: DirectionTree | undefined;
let writes: unknown[];
let failPut: boolean;
let conflictGroupWrite: boolean;
let lostListResponse: "drop" | "unknown" | undefined;
let legacyNoAtomicUnpin: boolean;
let failUnpin: boolean;

const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const groupEl = (tag: string) => host.querySelector<HTMLElement>(`[data-tag-group="${CSS.escape(tag)}"]`);
const groupToggle = (tag: string) => groupEl(tag)?.querySelector<HTMLButtonElement>("button[aria-expanded]") ?? null;
const groupLinks = (tag: string) => [...(groupEl(tag)?.querySelectorAll<HTMLAnchorElement>('a[href^="/persona/"]') ?? [])]
  .filter((a) => !a.closest("[inert]"))
  .map((a) => /\/persona\/([^?]+)/.exec(a.getAttribute("href") ?? "")?.[1]);
const allSidebarChatLinks = () => [...host.querySelectorAll<HTMLAnchorElement>('a[href^="/persona/"]')]
  .map((a) => /\/persona\/([^?]+)/.exec(a.getAttribute("href") ?? "")?.[1])
  .filter((id): id is string => Boolean(id) && id !== "new");
const setInput = (input: HTMLInputElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
};

beforeEach(async () => {
  showFullSidebar();
  localStorage.clear();
  writeSidebarDerivedNav(false);
  setRecentCount(5);
  await initI18n("zh-Hans");
  writes = [];
  failPut = false;
  conflictGroupWrite = false;
  lostListResponse = undefined;
  legacyNoAtomicUnpin = false;
  failUnpin = false;
  plansBody = {};
  directionTree = undefined;
  assistantBody = {
    manager: "assistant",
    machine_id: "hub",
    main: "main",
    leaders: ["lead-1"],
    conversation_tag_filters: null,
    conversation_groups_conditional: true,
    conversations: [
      conv("main", "Persona", { updated_at: "2026-12-01T10:10:00Z" }),
      conv("lead-1", "Pinned direction", { tags: ["planning"], updated_at: "2026-12-01T10:09:00Z" }),
      conv("c-both", "Roadmap & travel", { tags: ["trip", "planning"], updated_at: "2026-12-01T10:08:00Z" }),
      conv("c-plan", "Quarterly plan", { tags: ["planning"], state: "unread", status: "done", updated_at: "2026-12-01T10:07:00Z" }),
      conv("c-trip", "Kyoto itinerary", { tags: ["trip"], updated_at: "2026-12-01T10:06:00Z" }),
      conv("c-plain", "General chat", { updated_at: "2026-12-01T10:05:00Z" }),
      conv("c-archived", "Old trip", { tags: ["trip"], archived: true, updated_at: "2026-12-01T10:04:00Z" }),
    ],
  };
  const expectedMatches = (expected: AssistantInfo["conversation_groups"]) => Array.isArray(expected) && sameGroups(expected, conversationGroups(assistantBody));
  const rejected = (error = "conversation groups changed") => Promise.resolve(Response.json({ error }, { status: 409 }));
  vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
    const path = new URL(url, "http://hub.example.com").pathname;
    if (path === "/api/v1/assistant" && init?.method === "PUT") {
      const body = JSON.parse(String(init.body ?? "{}")) as Partial<AssistantInfo>;
      writes.push(body);
      if (failPut) return Promise.resolve(new Response(JSON.stringify({ error: "offline" }), { status: 503, headers: { "Content-Type": "application/json" } }));
      assistantBody = { ...assistantBody, ...body };
      return Promise.resolve(Response.json(assistantBody));
    }
    // Atomic whole-list writes compare the exact effective snapshot before replacing it.
    if (path === "/api/v1/assistant/conversation-groups" && init?.method === "PUT") {
      const body = JSON.parse(String(init.body ?? "{}")) as {
        conversation_groups?: AssistantInfo["conversation_groups"];
        expected_conversation_groups?: AssistantInfo["conversation_groups"];
      };
      writes.push(body);
      if (conflictGroupWrite) {
        conflictGroupWrite = false;
        assistantBody = { ...assistantBody, conversation_groups: [{ tag: "remote", color: "purple" }] };
        return Promise.resolve(new Response(JSON.stringify({ error: "conversation groups changed" }), { status: 409, headers: { "Content-Type": "application/json" } }));
      }
      if (failPut) return Promise.resolve(new Response(JSON.stringify({ error: "offline" }), { status: 503, headers: { "Content-Type": "application/json" } }));
      if (!expectedMatches(body.expected_conversation_groups)) return rejected(`list changed: ${body.expected_conversation_groups?.[0]?.tag}`);
      assistantBody = { ...assistantBody, conversation_groups: body.conversation_groups };
      if (lostListResponse === "unknown") return Promise.resolve(Response.json({ code: "timeout", delivered: "unknown" }, { status: 504 }));
      if (lostListResponse === "drop") return Promise.reject(new TypeError("Failed to fetch"));
      return Promise.resolve(Response.json({ ok: true, changed: true }));
    }
    // the hub's group routes (convtags): a move changes the chat's group tags, adds a new group at the end,
    // and atomically unpins when moving a pinned chat into a sidebar tag group (#45539)
    const moved = /^\/api\/v1\/assistant\/conversations\/([^/]+)\/group$/.exec(path);
    if (moved && init?.method === "PUT") {
      const body = JSON.parse(String(init.body ?? "{}")) as { group: string; color?: string; expected_conversation_groups?: AssistantInfo["conversation_groups"] };
      writes.push({ move: moved[1], ...body });
      if (!expectedMatches(body.expected_conversation_groups)) return rejected();
      if (failPut) return Promise.resolve(new Response(JSON.stringify({ error: "offline" }), { status: 503, headers: { "Content-Type": "application/json" } }));
      const groups = conversationGroups(assistantBody);
      assistantBody = {
        ...assistantBody,
        conversation_groups: body.group && !groups.some((g) => g.tag === body.group) ? [...groups, { tag: body.group, color: body.color as "blue" }] : assistantBody.conversation_groups,
        pinned_conversations: body.group && !legacyNoAtomicUnpin
          ? (assistantBody.pinned_conversations ?? []).filter((p) => p.conversation_id !== moved[1])
          : assistantBody.pinned_conversations,
        conversations: assistantBody.conversations.map((c) => (c.session_id === moved[1] ? { ...c, tags: movedTags(c.tags, groups, body.group) } : c)),
      };
      return Promise.resolve(Response.json({ ok: true, changed: true }));
    }
    const pinRoute = /^\/api\/v1\/assistant\/conversations\/([^/]+)\/pin$/.exec(path);
    if (pinRoute && (init?.method === "POST" || init?.method === "DELETE")) {
      const id = pinRoute[1]!;
      const pin = init.method === "POST";
      writes.push({ pin: id, on: pin });
      if (failPut || (!pin && failUnpin)) return Promise.resolve(new Response(JSON.stringify({ error: "offline" }), { status: 503, headers: { "Content-Type": "application/json" } }));
      const groups = conversationGroups(assistantBody);
      assistantBody = {
        ...assistantBody,
        pinned_conversations: pin
          ? [{ conversation_id: id, machine_id: "hub" }, ...(assistantBody.pinned_conversations ?? []).filter((p) => p.conversation_id !== id)]
          : (assistantBody.pinned_conversations ?? []).filter((p) => p.conversation_id !== id),
        conversations: pin
          ? assistantBody.conversations.map((c) => (c.session_id === id ? { ...c, tags: movedTags(c.tags, groups, "") } : c))
          : assistantBody.conversations,
      };
      return Promise.resolve(Response.json({ conversation_id: id, pinned: pin, changed: true }));
    }
    if (path === "/api/v1/assistant/conversation-groups/rename" && init?.method === "POST") {
      const body = JSON.parse(String(init.body)) as { from: string; to: string; expected_conversation_groups?: AssistantInfo["conversation_groups"] };
      writes.push({ rename: body });
      if (!expectedMatches(body.expected_conversation_groups)) return rejected();
      const { from, to } = body;
      const groups = conversationGroups(assistantBody);
      if (!groups.some(g => g.tag === from)) return rejected();
      const renamed = (tags: string[]) => [...new Set(tags.map(x => x === from ? to : x))];
      assistantBody = {
        ...assistantBody, conversation_groups: groups.map(g => g.tag === from ? { ...g, tag: to } : g),
        conversation_tag_filters: assistantBody.conversation_tag_filters?.includes(from) ? renamed(assistantBody.conversation_tag_filters) : assistantBody.conversation_tag_filters,
        conversations: assistantBody.conversations.map(c => c.tags?.includes(from) ? { ...c, tags: renamed(c.tags) } : c),
      };
      return Promise.resolve(Response.json({ ok: true, changed: true }));
    }
    if (path === "/api/v1/assistant") return Promise.resolve(Response.json(assistantBody));
    if (directionTree && url.endsWith("/assistant/directions/tree?conversation_homes=1")) return Promise.resolve(Response.json(directionTree));
    if (path === "/api/v1/assistant/conversations/main/feed") return Promise.resolve(Response.json({ items: [], plans: plansBody, task_cards: [] }));
    if (path === "/api/v1/machines") return Promise.resolve(Response.json({ machines: [{ id: "hub", name: "Hub", online: true }] }));
    return Promise.resolve(Response.json({}));
  }));
  history.replaceState(null, "", "/overview");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  await act(async () => { await vi.dynamicImportSettled(); });
  host.remove();
  reset();
  resetDirectionNames();
  resetDirectionTree();
  getFeedState().plans = {};
  delete getFeedState().feeds["main"];
  delete getFeedState().taskCards["main"];
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

async function showSidebar(route: Parameters<typeof Sidebar>[0]["route"] = { name: "home" }, withToasts = false) {
  await act(async () => root.render(<><Sidebar route={route} onSearch={() => {}} onNewAgent={() => {}} />{withToasts && <Toasts />}</>));
  await flush();
}

async function renderSidebar(route?: Parameters<typeof Sidebar>[0]["route"], withToasts = false) {
  await act(() => refresh());
  await showSidebar(route, withToasts);
}

describe("Sidebar Recent keeps the open conversation in view", () => {
  const row = (id: string) => host.querySelector<HTMLAnchorElement>(`a[href="/persona/${id}"]`);
  const recentIds = () => [...(host.querySelector('a[href="/history"]')?.parentElement
    ?.querySelectorAll<HTMLAnchorElement>('a[href^="/persona/"]') ?? [])].map((a) => a.pathname.split("/").at(-1));
  const toggle = (label: string) => [...host.querySelectorAll<HTMLButtonElement>("button[aria-expanded]")]
    .find((button) => button.textContent === label);
  const top = ["recent-a", "recent-b", "recent-c", "recent-d", "recent-e"];
  const overflow = () => {
    assistantBody.conversation_tag_filters = ["trip"];
    assistantBody.conversations = [
      conv("main", "Persona"),
      conv("lead-1", "Pinned direction"),
      conv("tagged", "Tagged chat", { tags: ["trip"] }),
      ...top.map((id) => conv(id, id)),
      conv("older", "Older chat", { updated_at: "2026-11-01T10:00:00Z" }),
    ];
  };

  it("opens both folds for each selected older chat and restores the five rows on departure", async () => {
    overflow();
    assistantBody.conversations.push(conv("older-2", "Another older chat", { updated_at: "2026-10-01T10:00:00Z" }));
    plansBody = { review: { id: "review", conversation: "older", state: "open", created_at: AT, tasks: [] } };
    localStorage.setItem("fold:persona", "1");
    localStorage.setItem("fold:recent-chats", "1");
    await renderSidebar();
    expect(toggle(t("sidebar.persona_chats"))?.getAttribute("aria-expanded")).toBe("false");

    await showSidebar({ name: "persona", sid: "older" });
    expect(toggle(t("sidebar.persona_chats"))?.getAttribute("aria-expanded")).toBe("true");
    expect(toggle(t("sidebar.recent_chats"))?.getAttribute("aria-expanded")).toBe("true");
    expect(row("older")?.getAttribute("aria-current")).toBe("page");
    expect(row("older")?.closest("[inert]")).toBeNull();
    expect(recentIds()).toEqual(["older", ...top]);
    expect(host.querySelector("[data-direction-counts]")?.textContent).toBe(t("sidebar.leader_needs_you", { count: 1 }));
    expect(localStorage.getItem("fold:persona")).toBe("1");
    expect(localStorage.getItem("fold:recent-chats")).toBe("1");

    act(() => toggle(t("sidebar.recent_chats"))!.click());
    expect(toggle(t("sidebar.recent_chats"))?.getAttribute("aria-expanded")).toBe("false");
    act(() => toggle(t("sidebar.persona_chats"))!.click());
    expect(toggle(t("sidebar.persona_chats"))?.getAttribute("aria-expanded")).toBe("false");
    await showSidebar({ name: "persona", sid: "older-2" });
    expect(toggle(t("sidebar.persona_chats"))?.getAttribute("aria-expanded")).toBe("true");
    expect(toggle(t("sidebar.recent_chats"))?.getAttribute("aria-expanded")).toBe("true");
    expect(row("older-2")?.getAttribute("aria-current")).toBe("page");
    expect(recentIds()).toEqual(["older-2", ...top]);

    await showSidebar({ name: "persona", sid: top[0] });
    expect(recentIds()).toEqual(top);
    expect(row("older")).toBeNull();
    expect(row(top[0])?.getAttribute("aria-current")).toBe("page");
    expect(host.querySelector("[data-direction-counts]")).toBeNull();
    expect(writes).toEqual([]);
  });

  it("leaves the main chat, new chat, pinned directions, pinned tags, and the top five in their existing places", async () => {
    overflow();
    await renderSidebar();
    for (const sid of ["main", "lead-1", "tagged", top[4]!]) {
      await showSidebar({ name: "persona", sid });
      expect(recentIds()).toEqual(top);
      if (sid !== "main") expect(host.querySelectorAll(`a[href="/persona/${sid}"][aria-current="page"]`)).toHaveLength(1);
    }
    await showSidebar({ name: "persona-new" });
    expect(recentIds()).toEqual(top);
  });

  it.each([
    { id: "task", extra: { origin: "task" }, fromStore: false, withDirection: true },
    { id: "background", extra: { origin: "task" }, fromStore: false, withDirection: false },
    { id: "archived", extra: { archived: true }, fromStore: true, withDirection: true },
    { id: "archived", extra: { archived: true }, fromStore: false, withDirection: false },
  ])("shows the open $id chat with an empty Recent list (live only: $fromStore, grouped: $withDirection)", async ({ id, extra, fromStore, withDirection }) => {
    const selected = conv(id, "Opened from history", extra);
    if (!withDirection) assistantBody.leaders = [];
    if (id === "background") assistantBody.background_supervisor = id;
    assistantBody.conversations = [conv("main", "Persona"), ...(withDirection ? [conv("lead-1", "Pinned direction")] : [])];
    if (!fromStore) assistantBody.conversations.push(selected);
    await renderSidebar({ name: "persona", sid: id });
    if (fromStore) {
      expect(row(id)).toBeNull();
      await act(async () => { upsertSession(selected); });
    }
    expect(recentIds()).toEqual([id]);
    expect(row(id)?.getAttribute("aria-current")).toBe("page");
    expect(row(id)?.hasAttribute("data-arrange-row")).toBe(false);
    await showSidebar({ name: "persona" });
    expect(row(id)).toBeNull();
  });

  it("reveals a folded Code projects row in Other and shows a filtered task in Recent", async () => {
    overflow();
    assistantBody.conversations.push(conv("task", "Scheduled task chat", { origin: "task" }));
    localStorage.setItem(CODE_PROJECTS_LABS_KEY, "1");
    localStorage.setItem(CODE_PROJECTS_VIEW_KEY, "1");
    localStorage.setItem("fold:agents", "1");
    localStorage.setItem("fold:code-projects-other", "1");
    await renderSidebar({ name: "persona", sid: "older" });
    expect(row("older")?.getAttribute("aria-current")).toBe("page");
    expect(row("older")?.closest("[data-code-project-other]")).toBeTruthy();
    expect(row("older")?.closest("[inert]")).toBeNull();
    expect(toggle(t("sidebar.recent_chats"))).toBeUndefined();
    expect(localStorage.getItem("fold:agents")).toBe("1");

    await showSidebar({ name: "persona", sid: "task" });
    expect(recentIds()).toEqual(["task"]);
    expect(row("task")?.getAttribute("aria-current")).toBe("page");
    expect(row("task")?.closest("[data-code-project-other]")).toBeNull();
  });

  it("keeps the open older chat's standard menu actions available", async () => {
    overflow();
    await renderSidebar({ name: "persona", sid: "older" });
    const older = row("older")!;
    expect(older.getAttribute("aria-current")).toBe("page");
    act(() => { older.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })); });
    await flush();
    const menu = document.querySelector('[role="menu"]');
    expect(menu?.textContent).toContain(t("conversation-menu.rename"));
    expect(menu?.textContent).toContain(t("conversation-menu.archive"));
    expect(menu?.textContent).toContain(t("conversation-menu.copy_id"));
    expect(menu?.textContent).not.toContain(t("conversation-order.menu_move_up"));
  });

  it("keeps reorder gestures and order writes on the ordinary rows", async () => {
    overflow();
    assistantBody.conversation_tag_filters = null;
    assistantBody.conversation_order = [...top];
    await renderSidebar({ name: "persona", sid: "older" });
    const older = row("older")!;
    expect(older.getAttribute("aria-current")).toBe("page");
    expect(older.hasAttribute("data-arrange-row")).toBe(false);
    expect(row("recent-a")?.dataset.arrangeRow).toBe("recent-a");
    preloadHoldArrange();
    await flush();
    const hit = vi.fn((): Element => older);
    const point = Object.getOwnPropertyDescriptor(document, "elementFromPoint");
    Object.defineProperty(document, "elementFromPoint", { configurable: true, value: hit });
    const pointer = (target: EventTarget, type: string) => target.dispatchEvent(new PointerEvent(type, {
      bubbles: true, cancelable: true, pointerType: "mouse", pointerId: 1,
    }));
    vi.useFakeTimers();
    try {
      act(() => {
        pointer(older, "pointerdown");
        vi.advanceTimersByTime(HOLD_MS);
      });
      expect(older.hasAttribute("data-arrange-lifted")).toBe(false);
      act(() => pointer(window, "pointerup"));
      act(() => {
        pointer(row("recent-a")!, "pointerdown");
        vi.advanceTimersByTime(HOLD_MS);
        pointer(window, "pointermove");
      });
      expect(row("recent-a")?.hasAttribute("data-arrange-lifted")).toBe(true);
      expect(older.hasAttribute("data-arrange-over")).toBe(false);
      await act(async () => { pointer(window, "pointerup"); await vi.runOnlyPendingTimersAsync(); });
      expect(writes).toEqual([]);
      expect(getState().assistant?.conversation_order).toEqual(top);

      hit.mockReturnValue(row("recent-c")!);
      await act(async () => {
        pointer(row("recent-a")!, "pointerdown");
        vi.advanceTimersByTime(HOLD_MS);
        pointer(window, "pointermove");
        pointer(window, "pointerup");
        await vi.runOnlyPendingTimersAsync();
      });
      expect(writes).toEqual([{ conversation_order: ["recent-b", "recent-c", "recent-a", "recent-d", "recent-e", "tagged", "older"] }]);
    } finally {
      vi.useRealTimers();
      if (point) Object.defineProperty(document, "elementFromPoint", point);
      else Reflect.deleteProperty(document, "elementFromPoint");
    }
  });
});

describe("Sidebar collapsible pinned tag groups", () => {
  it("keeps the history footer in Recent when tags group every recent chat", async () => {
    assistantBody.leaders = [];
    assistantBody.conversation_tag_filters = ["planning", "trip"];
    assistantBody.conversations = assistantBody.conversations.filter((c) => c.session_id !== "c-plain");
    localStorage.setItem("fold:recent-chats", "1");
    await renderSidebar();

    const recent = [...host.querySelectorAll<HTMLButtonElement>('[role="heading"] button')].find((b) => b.textContent === t("sidebar.recent_chats"))!;
    const help = () => host.querySelector(`button[aria-label="${t("ui-atoms.about", { name: t("sidebar.recent_chats") })}"]`);
    expect(recent.getAttribute("aria-expanded")).toBe("false");
    expect(help()).toBeNull();
    expect(host.querySelector('a[href="/history"]')).toBeNull();
    expect(groupLinks("trip")).toContain("c-trip");
    act(() => recent.click());
    const footer = host.querySelector<HTMLAnchorElement>('a[href="/history"]')!;
    expect(footer.textContent).toContain(t("sidebar.view_all_chats"));
    expect(footer.parentElement!.children).toHaveLength(1);
    expect(footer.closest("[data-tag-group]")).toBeNull();
    expect(recent.parentElement!.parentElement!.contains(help())).toBe(true);
  });

  it("renders no tag groups by default when conversation_tag_filters is null, empty, or unsupported", async () => {
    await renderSidebar();
    expect(host.querySelectorAll("[data-tag-group]")).toHaveLength(0);
    expect(allSidebarChatLinks()).toEqual(["lead-1", "c-both", "c-plan", "c-trip", "c-plain"]);

    assistantBody.conversation_tag_filters = [];
    await renderSidebar();
    expect(host.querySelectorAll("[data-tag-group]")).toHaveLength(0);

    delete assistantBody.conversation_tag_filters;
    await renderSidebar();
    expect(host.querySelectorAll("[data-tag-group]")).toHaveLength(0);
    expect(host.querySelector("[data-conversation-group-editor]")).toBeNull();
  });

  it("groups conversations by first matching pinned tag, preserves main/leaders/ungrouped, and handles empty groups", async () => {
    assistantBody.conversation_tag_filters = ["planning", "trip", "reading"];
    await renderSidebar();

    expect([...host.querySelectorAll<HTMLElement>("[data-tag-group]")].map((el) => el.dataset.tagGroup)).toEqual(["planning", "trip", "reading"]);
    // c-both carries ["trip", "planning"] -> appears ONLY in "planning" (first pinned match), never duplicated.
    expect(groupLinks("planning")).toEqual(["c-both", "c-plan"]);
    expect(groupLinks("trip")).toEqual(["c-trip"]);
    // An empty group starts collapsed with count 0; opening it shows where chats can be dragged.
    expect(groupToggle("reading")?.getAttribute("aria-expanded")).toBe("false");
    expect(groupEl("reading")?.textContent).toContain("0");
    act(() => groupToggle("reading")!.click());
    await flush();
    expect(groupToggle("reading")?.getAttribute("aria-expanded")).toBe("true");
    expect(groupEl("reading")?.textContent).toContain(t("conversation-groups.drop_here"));

    // Main chat stays pinned, leader stays in Pinned, archived stays hidden, ungrouped chat stays in Recent, and no chat id duplicates.
    expect(host.querySelector('a[aria-description="Persona 主对话"]')).not.toBeNull();
    const visibleIds = allSidebarChatLinks();
    expect(visibleIds).toEqual(["lead-1", "c-both", "c-plan", "c-trip", "c-plain"]);
    expect(new Set(visibleIds).size).toBe(visibleIds.length);
  });

  it("includes older tagged conversations beyond recentCount inside their pinned tag group", async () => {
    setRecentCount(5);
    assistantBody.conversation_tag_filters = ["trip"];
    assistantBody.conversations = [
      conv("main", "Persona", { updated_at: "2026-12-01T10:20:00Z" }),
      conv("u1", "Recent 1", { updated_at: "2026-12-01T10:16:00Z" }),
      conv("u2", "Recent 2", { updated_at: "2026-12-01T10:15:00Z" }),
      conv("u3", "Recent 3", { updated_at: "2026-12-01T10:14:00Z" }),
      conv("u4", "Recent 4", { updated_at: "2026-12-01T10:13:00Z" }),
      conv("u5", "Recent 5", { updated_at: "2026-12-01T10:12:00Z" }),
      conv("u6", "Recent 6", { updated_at: "2026-12-01T10:11:00Z" }),
      conv("c-old-trip", "Archived-age trip", { tags: ["trip"], updated_at: "2026-12-01T10:01:00Z" }),
    ];
    await renderSidebar();
    // c-old-trip is older than the 5-chat Recent window, yet stays visible under its pinned tag group.
    expect(groupLinks("trip")).toEqual(["c-old-trip"]);
    // Recent holds the 5 newest ungrouped chats (u1..u5), capping u6.
    expect(allSidebarChatLinks()).toEqual(["c-old-trip", "u1", "u2", "u3", "u4", "u5"]);
  });

  it("tallies only drawn chats in Persona chats header: excludes hidden truncated ungrouped chats while counting older pinned-group chats", async () => {
    setRecentCount(5);
    assistantBody.leaders = [];
    assistantBody.conversation_tag_filters = ["trip"];
    assistantBody.conversations = [
      conv("main", "Persona", { updated_at: "2026-12-01T10:20:00Z" }),
      conv("u1", "Visible Recent 1", { updated_at: "2026-12-01T10:16:00Z" }),
      conv("u2", "Visible Recent 2", { updated_at: "2026-12-01T10:15:00Z" }),
      conv("u3", "Visible Recent 3", { updated_at: "2026-12-01T10:14:00Z" }),
      conv("u4", "Visible Recent 4", { updated_at: "2026-12-01T10:13:00Z" }),
      conv("u5", "Visible Recent 5", { updated_at: "2026-12-01T10:12:00Z" }),
      // Truncated beyond recentCount and not in any pinned tag group -> never drawn in sidebar.
      conv("u6", "Hidden Ungrouped", { updated_at: "2026-12-01T10:11:00Z" }),
      // Beyond recentCount too, but unread -> drawn under Recent all the same (#28535), so counted.
      conv("u7", "Unread Ungrouped", { state: "unread", status: "done", updated_at: "2026-12-01T10:10:00Z" }),
      // Older than recentCount, but rendered inside the pinned "trip" group -> must stay counted.
      conv("c-old-trip", "Older Pinned Trip", { tags: ["trip"], updated_at: "2026-12-01T10:01:00Z" }),
    ];
    plansBody = {
      pVisibleRecent: { id: "pVisibleRecent", conversation: "u1", state: "open", created_at: AT, tasks: [] },
      pHiddenUngrouped: { id: "pHiddenUngrouped", conversation: "u6", state: "open", created_at: AT, tasks: [] },
      pUnreadUngrouped: { id: "pUnreadUngrouped", conversation: "u7", state: "open", created_at: AT, tasks: [] },
      pOldPinnedTag: { id: "pOldPinnedTag", conversation: "c-old-trip", state: "open", created_at: AT, tasks: [] },
    };
    await renderSidebar();

    expect(host.querySelector('a[href="/persona/u6"]')).toBeNull();
    expect(host.querySelector('a[href="/persona/u1"]')).not.toBeNull();
    expect(host.querySelector('a[href="/persona/u7"]')).not.toBeNull();
    expect(host.querySelector('a[href="/persona/c-old-trip"]')).not.toBeNull();

    // Header must count u1 and u7 (visible Recent) + c-old-trip (drawn in pinned group) = 3, excluding hidden u6.
    const headerTally = () => host.querySelector<HTMLElement>("[data-sidebar-rows] [data-direction-counts]")?.textContent ?? "";
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 3 }));

    // Folding Recent hides u1 and u7 -> header drops to 1 (c-old-trip only).
    const recentToggle = [...host.querySelectorAll<HTMLButtonElement>('[role="heading"] button')].find((b) => b.textContent?.includes(t("sidebar.recent_chats")))!;
    act(() => recentToggle.click());
    await flush();
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 1 }));
  });

  it("keeps a fold independent when a group name matches an object property", async () => {
    assistantBody.conversation_groups = [{ tag: "constructor", color: "green" }, { tag: "trip", color: "blue" }];
    assistantBody.conversations = [conv("main", "Persona"), conv("code", "Code", { tags: ["constructor"] }), conv("trip", "Trip", { tags: ["trip"] })];
    await renderSidebar();
    expect(groupLinks("constructor")).toEqual(["code"]);
    act(() => groupToggle("constructor")!.click());
    await flush();
    expect(groupToggle("constructor")?.getAttribute("aria-expanded")).toBe("false");
    expect(groupLinks("trip")).toEqual(["trip"]);
    act(() => root.render(<Sidebar route={{ name: "persona", sid: "code" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(groupToggle("constructor")?.getAttribute("aria-expanded")).toBe("true");
    expect(localStorage.getItem("fold:" + tagGroupFoldKey("constructor"))).toBe("1");
  });

  it("excludes folded pinned tag groups from Persona chats header tally and restores them on expand or active-chat reveal", async () => {
    assistantBody.leaders = [];
    assistantBody.conversation_tag_filters = ["planning", "trip"];
    plansBody = {
      pPlan: { id: "pPlan", conversation: "c-plan", state: "open", created_at: AT, tasks: [] },
      pTrip: { id: "pTrip", conversation: "c-trip", state: "open", created_at: AT, tasks: [] },
    };
    await renderSidebar();

    const headerTally = () => host.querySelector<HTMLElement>("[data-sidebar-rows] [data-direction-counts]")?.textContent ?? "";
    const groupNeedsYouTally = (tag: string) => groupEl(tag)?.querySelector('[data-testid="state-tally"] [data-state="needs_you"]')?.textContent ?? null;

    // Both groups expanded: header counts c-plan + c-trip = 2; neither group shows a folded tally.
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 2 }));
    expect(groupNeedsYouTally("planning")).toBeNull();

    // Fold "planning": its rows hide, its own heading shows needs_you=1, and Persona chats header drops to 1 (c-trip only).
    act(() => groupToggle("planning")!.click());
    await flush();
    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("false");
    expect(groupLinks("planning")).toEqual([]);
    expect(groupNeedsYouTally("planning")).toBe("1");
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 1 }));

    // Folding the whole Persona chats section still preserves the folded UnreadTally for hidden unread chats (c-plan).
    const personaToggle = [...host.querySelectorAll<HTMLButtonElement>("button[aria-expanded]")].find((b) => b.textContent?.includes(t("sidebar.persona_chats")))!;
    act(() => personaToggle.click());
    await flush();
    expect(personaToggle.getAttribute("aria-expanded")).toBe("false");
    expect(personaToggle.parentElement?.querySelector('[data-testid="state-tally"] [data-state="unread"]')?.textContent).toBe("1");
    act(() => personaToggle.click());
    await flush();
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 1 }));

    // Re-expanding "planning" hides its folded tally and restores Persona chats header to 2.
    act(() => groupToggle("planning")!.click());
    await flush();
    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("true");
    expect(groupLinks("planning")).toEqual(["lead-1", "c-both", "c-plan"]);
    expect(groupNeedsYouTally("planning")).toBeNull();
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 2 }));

    // Fold "planning" again, then navigate to c-plan: active-chat reveal opens the group without overwriting localStorage
    // and immediately restores Persona chats header tally to 2.
    act(() => groupToggle("planning")!.click());
    await flush();
    expect(localStorage.getItem(`fold:${tagGroupFoldKey("planning")}`)).toBe("1");
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 1 }));

    act(() => root.render(<Sidebar route={{ name: "persona", sid: "c-plan" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("true");
    expect(localStorage.getItem(`fold:${tagGroupFoldKey("planning")}`)).toBe("1");
    expect(groupNeedsYouTally("planning")).toBeNull();
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 2 }));
  });

  it("persists collapse/expand state to localStorage, shows folded unread tally, and auto-reveals active chat", async () => {
    assistantBody.conversation_tag_filters = ["planning", "trip"];
    await renderSidebar();

    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("true");
    act(() => groupToggle("planning")!.click());
    await flush();

    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("false");
    expect(localStorage.getItem(`fold:${tagGroupFoldKey("planning")}`)).toBe("1");
    // Folded group shows its unread tally (c-plan is unread).
    expect(groupEl("planning")?.querySelector('[data-testid="state-tally"] [data-state="unread"]')?.textContent).toBe("1");

    // Remount keeps "planning" folded from localStorage.
    act(() => root.unmount());
    root = createRoot(host);
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("false");

    // Navigating to a conversation inside the folded group opens it without overwriting localStorage.
    act(() => root.render(<Sidebar route={{ name: "persona", sid: "c-both" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("true");
    expect(localStorage.getItem(`fold:${tagGroupFoldKey("planning")}`)).toBe("1");
  });

  it("respects custom conversation_order within tag groups", async () => {
    assistantBody.conversation_tag_filters = ["planning", "trip"];
    assistantBody.conversation_order = ["c-plan", "c-both"];
    await renderSidebar();
    expect(groupLinks("planning")).toEqual(["c-plan", "c-both"]);
  });

  it("localizes tag group copy in en, zh-Hans, and ja", async () => {
    assistantBody.conversation_tag_filters = ["reading"];
    await renderSidebar();
    for (const [lang, expectedEmpty] of [
      ["en", "Drag chats here"],
      ["zh-Hans", "把对话拖到这里"],
      ["ja", "ここにチャットをドラッグ"],
    ] as const) {
      await initI18n(lang);
      act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
      await flush();
      if (groupToggle("reading")?.getAttribute("aria-expanded") === "false") {
        act(() => groupToggle("reading")!.click());
        await flush();
      }
      expect(groupEl("reading")?.textContent).toContain(expectedEmpty);
    }
  });
});

describe.each([false, true])("Sidebar conversation groups (#25940, derived=%s)", derived => {
  beforeEach(() => { writeSidebarDerivedNav(derived); });
  const writeIds = () => vi.mocked(fetch).mock.calls.filter(([, init]) => ["POST", "PUT"].includes(init?.method ?? "")).map(([, init]) => new Headers(init?.headers).get(OP_HEADER));
  const row = (id: string) => host.querySelector<HTMLAnchorElement>(`a[href="/persona/${id}"]`);
  const openMenu = async (id: string) => {
    act(() => { row(id)!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })); });
    await flush();
  };
  const menuItem = (label: string) => [...document.querySelectorAll<HTMLButtonElement>('[role="menu"] button')].find((b) => b.textContent?.includes(label));
  const choose = async (label: string) => {
    act(() => menuItem(label)!.click());
    await flush();
  };
  const openCapsule = async (tag: string) => {
    await act(async () => { groupToggle(tag)!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })); });
    await flush();
  };
  const editCapsule = async (tag: string) => {
    await act(async () => { host.querySelector<HTMLButtonElement>(`button[aria-label="${t("conversation-groups.edit_named", { name: tag })}"]`)!.click(); });
    await flush();
  };
  const twoGroups = () => ([{ tag: "planning", color: "blue" }, { tag: "trip", color: "green" }] as const).map(g => ({ ...g }));
  const editor = (mode: "new" | "edit") => document.querySelector<HTMLElement>(`[data-conversation-group-editor="${mode}"]`);
  const enter = async (input: HTMLInputElement, value: string) => {
    act(() => setInput(input, value));
    act(() => { input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })); });
    await flush();
  };

  it("moves a chat into a new group, into another group and out again from its menu", async () => {
    assistantBody.conversation_groups = [{ tag: "trip", color: "green" }];
    await renderSidebar();
    expect(groupLinks("trip")).toEqual(["c-both", "c-trip"]);

    await openMenu("c-plain");
    expect(menuItem(t("conversation-groups.remove_from_group"))).toBeUndefined();
    await choose(t("conversation-groups.new_group"));
    // c-both carries planning but is in trip already, so only c-plan would join a planning group
    act(() => setInput(editor("new")!.querySelector("input")!, "planning"));
    await flush();
    expect(editor("new")!.textContent).toContain(t("conversation-groups.others_join", { count: 1, name: "planning" }));
    await enter(editor("new")!.querySelector("input")!, "reading");
    expect(writes.at(-1)).toEqual({ move: "c-plain", group: "reading", color: "blue", expected_conversation_groups: [{ tag: "trip", color: "green" }] });
    expect(groupLinks("reading")).toEqual(["c-plain"]);
    expect(editor("new")).toBeNull();

    await openMenu("c-plain");
    await choose(t("conversation-groups.move_to_group"));
    await choose("trip");
    expect(writes.at(-1)).toEqual({ move: "c-plain", group: "trip", expected_conversation_groups: [{ tag: "trip", color: "green" }, { tag: "reading", color: "blue" }] });
    expect(groupLinks("trip")).toEqual(["c-both", "c-trip", "c-plain"]);
    expect(groupLinks("reading")).toEqual([]);

    await openMenu("c-plain");
    await choose(t("conversation-groups.remove_from_group"));
    expect(writes.at(-1)).toEqual({ move: "c-plain", group: "", expected_conversation_groups: [{ tag: "trip", color: "green" }, { tag: "reading", color: "blue" }] });
    expect(groupLinks("trip")).toEqual(["c-both", "c-trip"]);
    // the main chat and a pinned direction have no group items
    await openMenu("lead-1");
    expect(menuItem(t("conversation-groups.new_group"))).toBeUndefined();
  });

  it("moves a conversation tree from its row menu and reserves the disclosure column only in its current group", async () => {
    const groups = twoGroups();
    assistantBody.conversation_groups = groups;
    writeSidebarConversationTreeEnabled(true);
    directionTree = { directions: [], conversations: [{
      id: "c-both", name: "", running: true, counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
      sessions: [{ machine_id: "hub", session_id: "worker", title: "Trip notes", state: "working", source: "leader" }],
    }] };
    await renderSidebar();
    const slot = (id: string) => row(id)?.closest(".group\\/row")?.querySelector<HTMLElement>("[data-conversation-slot]");
    expect(slot("c-both")?.dataset.conversationSlot).toBe("disclosure");
    expect(slot("c-plan")?.dataset.conversationSlot).toBe("spacer");
    expect(slot("c-trip")).toBeNull();
    act(() => slot("c-both")!.click());
    await flush();
    expect(groupEl("planning")?.querySelector('a[href="/s/hub/worker"]')).not.toBeNull();

    await openMenu("c-both");
    await choose(t("conversation-groups.move_to_group"));
    await choose("trip");
    expect(writes).toEqual([{ move: "c-both", group: "trip", expected_conversation_groups: groups }]);
    expect(groupLinks("trip")).toContain("c-both");
    expect(slot("c-both")?.dataset.conversationSlot).toBe("disclosure");
    expect(slot("c-trip")?.dataset.conversationSlot).toBe("spacer");
    expect(slot("c-plan")).toBeNull();
  });

  it("recolors, renames and ungroups a group from its capsule", async () => {
    assistantBody.conversation_groups = [{ tag: "planning", color: "blue" }, { tag: "trip", color: "green" }];
    await renderSidebar();
    const edit = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("conversation-groups.edit_named", { name: "planning" })}"]`)!;
    act(() => edit.click());
    await flush();
    act(() => editor("edit")!.querySelector<HTMLButtonElement>(`button[aria-label="${t("conversation-groups.color_pink")}"]`)!.click());
    await flush();
    expect(writes.at(-1)).toEqual({ conversation_groups: [{ tag: "planning", color: "pink" }, { tag: "trip", color: "green" }], expected_conversation_groups: [{ tag: "planning", color: "blue" }, { tag: "trip", color: "green" }] });

    await enter(editor("edit")!.querySelector("input")!, "plans");
    expect(writes.at(-1)).toEqual({ rename: { from: "planning", to: "plans", expected_conversation_groups: [{ tag: "planning", color: "pink" }, { tag: "trip", color: "green" }] } });
    expect(writeIds().every(Boolean)).toBe(true);
    expect(new Set(writeIds()).size).toBe(2);
    expect(groupLinks("plans")).toEqual(["c-both", "c-plan"]);
    expect(groupEl("planning")).toBeNull();

    const capsule = groupEl("trip")!.querySelector<HTMLButtonElement>("[data-arrange-group-head]")!;
    act(() => { capsule.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })); });
    await flush();
    await choose(t("conversation-groups.ungroup"));
    expect(writes.at(-1)).toEqual({ conversation_groups: [{ tag: "plans", color: "pink" }], expected_conversation_groups: [{ tag: "plans", color: "pink" }, { tag: "trip", color: "green" }] });
    expect(groupEl("trip")).toBeNull();
    // its chat keeps the tag and is back among the ungrouped
    expect(allSidebarChatLinks()).toContain("c-trip");
  });

  it("reconciles a 409 with the remote whole-list snapshot instead of restoring stale optimistic state", async () => {
    assistantBody.conversation_groups = [{ tag: "planning", color: "blue" }];
    await renderSidebar();
    conflictGroupWrite = true;
    const edit = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("conversation-groups.edit_named", { name: "planning" })}"]`)!;
    act(() => edit.click());
    await flush();
    act(() => editor("edit")!.querySelector<HTMLButtonElement>(`button[aria-label="${t("conversation-groups.color_pink")}"]`)!.click());
    await flush();
    expect(assistantBody.conversation_groups).toEqual([{ tag: "remote", color: "purple" }]);
    expect(groupEl("remote")).not.toBeNull();
    expect(groupEl("planning")).toBeNull();
  });

  it.each(["retry refused", "unknown", "unknown then list changed"])("only offers Undo for a confirmed ungroup: %s", async delivery => {
    const tag = `${derived ? "B" : "A"} ${delivery}`;
    const before = [{ tag, color: "blue" } as const];
    assistantBody.conversation_groups = before;
    await renderSidebar(undefined, true);
    await openCapsule(tag);
    vi.mocked(fetch).mockClear();
    const refused = delivery === "retry refused";
    lostListResponse = refused ? "drop" : "unknown";
    await choose(t("conversation-groups.ungroup"));
    const reads = () => vi.mocked(fetch).mock.calls.filter(([url]) => url === "/api/v1/assistant");
    await act(async () => { await vi.waitFor(() => expect(reads()).toHaveLength(1), { timeout: 3000 }); });
    expect(getState().assistant?.conversation_groups).toEqual([]);
    expect(groupEl(tag)).toBeNull();
    expect(new Headers(reads()[0][1]?.headers).get(MANAGER_HEADER)).toBe("assistant");
    expect(new Headers(reads()[0][1]?.headers).has("If-None-Match")).toBe(false);
    expect(writes).toEqual(Array(refused ? 2 : 1).fill({ conversation_groups: [], expected_conversation_groups: before }));
    const ids = writeIds();
    expect(ids[0]).toBeTruthy();
    expect(new Set(ids).size).toBe(1);
    const undo = [...document.querySelectorAll<HTMLButtonElement>('[aria-live="polite"] button')].find(b =>
      b.textContent === t("conversation-groups.undo") && b.parentElement?.textContent?.includes(t("conversation-groups.ungrouped", { name: tag })));
    if (refused) {
      expect(undo).toBeUndefined();
      expect(document.body.textContent).toContain(t("conversation-groups.save_failed", { error: `list changed: ${tag}` }));
      return;
    }
    expect(undo).toBeDefined();
    lostListResponse = undefined;
    if (delivery === "unknown then list changed") {
      assistantBody.conversation_groups = twoGroups();
      await act(async () => { await refreshAssistant(); });
    }
    await act(async () => { undo!.click(); });
    await flush();
    if (delivery === "unknown then list changed") {
      expect(writes).toHaveLength(1);
      expect(getState().assistant?.conversation_groups).toEqual(twoGroups());
    } else {
      expect(writes[1]).toEqual({ conversation_groups: before, expected_conversation_groups: [] });
      expect(writeIds()[1]).toBeTruthy();
      expect(writeIds()[1]).not.toBe(ids[0]);
      expect(groupEl(tag)).not.toBeNull();
    }
  });

  it.each([
    { target: "capsule", replaced: false }, { target: "row", replaced: false }, { target: "row", replaced: true },
  ])("binds a cross-group row move on pointerdown (target: $target; profile replaced: $replaced)", async ({ target, replaced }) => {
    assistantBody.conversation_groups = [{ tag: "trip", color: "green" }];
    await renderSidebar();
    preloadHoldArrange();
    await flush();
    const landing = () => target === "capsule" ? groupToggle("trip")! : row("c-trip")!;
    const point = Object.getOwnPropertyDescriptor(document, "elementFromPoint");
    Object.defineProperty(document, "elementFromPoint", { configurable: true, value: landing });
    const pointer = (target: EventTarget, type: string) => target.dispatchEvent(new PointerEvent(type, { bubbles: true, cancelable: true, pointerType: "mouse", pointerId: 1 }));
    vi.useFakeTimers();
    try {
      const held = row("c-plain")!;
      act(() => { pointer(held, "pointerdown"); });
      if (replaced) await act(async () => { await refreshAssistant(); });
      expect(held).toBe(row("c-plain"));
      act(() => { vi.advanceTimersByTime(HOLD_MS); pointer(window, "pointermove"); });
      expect(landing().dataset.arrangeOver).toBe(target === "capsule" ? "into" : "before");
      await act(async () => { pointer(window, "pointerup"); await vi.runOnlyPendingTimersAsync(); });
    } finally {
      vi.useRealTimers();
      if (point) Object.defineProperty(document, "elementFromPoint", point);
      else Reflect.deleteProperty(document, "elementFromPoint");
    }
    await flush();
    // A profile read again with the same groups does not end the drag (#39557); what must end it is tested below.
    expect(writes).toEqual([{ move: "c-plain", group: "trip", expected_conversation_groups: [{ tag: "trip", color: "green" }] }]);
    expect(groupLinks("trip")).toEqual(["c-both", "c-trip", "c-plain"]);
  });

  it("creates the first group with an explicit [] even if the chat list has saved filters", async () => {
    assistantBody.conversation_groups = [];
    assistantBody.conversation_tag_filters = ["trip"];
    await renderSidebar();
    expect(groupEl("trip")).toBeNull();
    await openMenu("c-plain");
    await choose(t("conversation-groups.new_group"));
    await enter(editor("new")!.querySelector("input")!, "first");
    expect(writes).toEqual([{ move: "c-plain", group: "first", color: "blue", expected_conversation_groups: [] }]);
    expect(groupLinks("first")).toEqual(["c-plain"]);
  });

  describe("live conversation updates", () => {
    let socket: WebSocket;
    beforeEach(async () => {
      assistantBody.settings_revision = "rev-a";
      assistantBody.conversation_groups = twoGroups();
      await renderSidebar();
      vi.stubGlobal("WebSocket", class {
        constructor() { socket = this as unknown as WebSocket; }
        close() {}
      });
      act(() => connect());
    });
    afterEach(() => act(() => disconnect()));

    const chat = (id: string) => getState().assistant!.conversations.find(row => row.session_id === id)!;
    const push = async (id: string, change: Partial<Session>) => {
      const data = JSON.stringify({ type: "sessions_delta", machine_id: "hub", upsert: [{ ...chat(id), ...change }], remove: [] });
      await act(async () => {
        socket.onmessage!(new MessageEvent("message", { data }));
        await new Promise(resolve => requestAnimationFrame(resolve));
      });
      await flush();
    };
    const working = { state: "working", status: "working" } as const;

    it("keeps New group and its draft through another chat's status pushes", async () => {
      const profile = getState().assistant!;
      const target = chat("c-plain");
      await openMenu("c-plain");
      const create = menuItem(t("conversation-groups.new_group"))!;
      expect(create).toBeTruthy();
      await push("c-trip", working);
      expect(chat("c-trip").state).toBe("working");
      expect(chat("c-plain")).toBe(target);
      expect(getState().assistant).not.toBe(profile);
      expect(getState().assistant!.settings_revision).toBe(profile.settings_revision);
      expect(getState().assistant!.conversation_groups).toBe(profile.conversation_groups);
      act(() => create.click());
      await flush();
      expect(editor("new")).toBeTruthy();
      const field = editor("new")!.querySelector("input")!;
      act(() => setInput(field, "reading"));
      await push("c-trip", { state: "idle", status: "idle" });
      expect(editor("new")?.querySelector("input")?.value).toBe("reading");
      await enter(field, "reading");
      expect(writes).toEqual([{ move: "c-plain", group: "reading", color: "amber", expected_conversation_groups: twoGroups() }]);
      expect(groupLinks("reading")).toContain("c-plain");
    });

    it("does not replay stale tags from another row when moving a newly grouped chat", async () => {
      await push("c-plain", { tags: [] });
      await openMenu("c-plain");
      await choose(t("conversation-groups.new_group"));
      await enter(editor("new")!.querySelector("input")!, "reading");
      expect(chat("c-plain").tags).toEqual(["reading"]);
      await openMenu("c-plain");
      await choose(t("conversation-groups.move_to_group"));
      await push("c-trip", working);
      expect(chat("c-plain").tags).toEqual(["reading"]);
      await choose("trip");
      expect(writes).toHaveLength(2);
      expect(groupLinks("trip")).toContain("c-plain");
    });

    it("keeps the open move submenu usable through a status push", async () => {
      await openMenu("c-plain");
      await choose(t("conversation-groups.move_to_group"));
      await push("c-trip", working);
      expect(menuItem("trip")).toBeTruthy();
      await choose("trip");
      expect(writes).toEqual([{ move: "c-plain", group: "trip", expected_conversation_groups: twoGroups() }]);
      expect(groupLinks("trip")).toContain("c-plain");
    });

    it("keeps the capsule draft through a status push", async () => {
      await editCapsule("planning");
      const field = editor("edit")!.querySelector("input")!;
      act(() => setInput(field, "plans"));
      await push("c-trip", working);
      expect(editor("edit")?.querySelector("input")?.value).toBe("plans");
      await enter(field, "plans");
      expect(writes).toEqual([{ rename: { from: "planning", to: "plans", expected_conversation_groups: twoGroups() } }]);
    });

    it.each(["c-plain", "c-trip"])("retires an editor when tags change on %s", async id => {
      await openMenu("c-plain");
      await choose(t("conversation-groups.new_group"));
      expect(editor("new")).toBeTruthy();
      await push(id, { tags: ["changed"] });
      expect(editor("new")).toBeNull();
      expect(writes).toEqual([]);
    });
  });

  it("does not let an open row submenu borrow authority after a manager round trip", async () => {
    assistantBody.conversation_groups = twoGroups();
    await renderSidebar();
    await openMenu("c-plain");
    await choose(t("conversation-groups.move_to_group"));
    const old = menuItem("trip")!;
    expect(old).toBeDefined();
    await act(async () => { chooseManager("other"); chooseManager(null); await refreshAssistant(); });
    if (old.isConnected) await act(async () => { old.click(); });
    await flush();
    expect(writes).toEqual([]);
    expect(groupLinks("trip")).not.toContain("c-plain");
  });

  it("does not recolor, rename, or create from an editor after an identical-looking profile replaced its source", async () => {
    assistantBody.conversation_groups = twoGroups();
    await renderSidebar();
    await editCapsule("planning");
    const field = editor("edit")!.querySelector("input")!;
    act(() => setInput(field, "retired edit"));
    // Even a replacement that reuses every field (including the list references) retires the old editor.
    const before = getState().assistant;
    act(() => patchAssistant({}));
    expect(getState().assistant).not.toBe(before);
    expect(getState().assistant).toEqual(before);
    expect(editor("edit")).toBeNull();
    await openMenu("c-plain");
    await choose(t("conversation-groups.new_group"));
    const create = editor("new")!.querySelector("input")!;
    act(() => setInput(create, "retired creation"));
    await act(async () => { await refreshAssistant(); });
    expect(editor("new")).toBeNull();
    expect(writes).toEqual([]);
  });

  it.each([false, true])("binds the capsule menu order to the original list (profile replaced: %s)", async replaced => {
    assistantBody.conversation_groups = twoGroups();
    await renderSidebar();
    await openCapsule("trip");
    const up = menuItem(t("conversation-groups.move_up"))!;
    expect(up).toBeDefined();
    if (replaced) await act(async () => { await refreshAssistant(); });
    await act(async () => { up.click(); });
    await flush();
    expect(writes).toEqual(replaced ? [] : [{ conversation_groups: twoGroups().reverse(), expected_conversation_groups: twoGroups() }]);
  });

  it.each([false, true])("binds capsule reorder at dragstart (same-token pairing before drop: %s)", async repaired => {
    assistantBody.conversation_groups = twoGroups();
    await renderSidebar();
    const drag = (element: Element, type: string) => {
      const event = new MouseEvent(type, { bubbles: true, cancelable: true, clientY: -1 });
      Object.defineProperty(event, "dataTransfer", { value: { setData() {} } });
      element.dispatchEvent(event);
    };
    act(() => drag(groupToggle("trip")!, "dragstart"));
    const target = groupEl("planning")!;
    act(() => drag(target, "dragover"));
    expect(target.querySelector('[data-group-drop-line="before"]')).not.toBeNull();
    if (repaired) await act(async () => { setPairedToken(getToken()); await refreshAssistant(); });
    act(() => drag(target, "drop"));
    await flush();
    expect(writes).toEqual(repaired ? [] : [{ conversation_groups: twoGroups().reverse(), expected_conversation_groups: twoGroups() }]);
  });

  // The items used to leave the menu, and a drop did nothing, whenever a change could not be made at that moment.
  describe("keeps the groups in the menu and answers a drop when they cannot be changed for a moment (#39511)", () => {
    let socket: WebSocket;
    const served = () => vi.mocked(fetch).getMockImplementation()!;
    const path = (url: unknown) => new URL(String(url), "http://hub.example.com").pathname;
    /** Answers the requests `match` picks with `answer` first; `next` is the ordinary answer. */
    const intercept = (match: (path: string, method: string) => boolean, answer: (next: () => Promise<Response>) => Promise<Response>) => {
      const ordinary = served();
      vi.mocked(fetch).mockImplementation((url, init) => {
        const next = () => ordinary(url, init) as Promise<Response>;
        return match(path(url), init?.method ?? "GET") ? answer(next) : next();
      });
    };
    const moves = (at: string, method: string) => method === "PUT" && at.endsWith("/group");
    const reads = (at: string, method: string) => method === "GET" && at === "/api/v1/assistant";
    /** Holds what `match` picks until the returned function lets it go on. */
    const hold = (match: (path: string, method: string) => boolean) => {
      let open!: () => void;
      const gate = new Promise<void>((done) => { open = done; });
      intercept(match, async (next) => { await gate; return next(); });
      return async () => { open(); await flush(); await flush(); };
    };
    const settle = async (ok: () => boolean) => { await vi.waitFor(async () => { await flush(); expect(ok()).toBe(true); }, { timeout: 3000 }); };
    const say = (key: Parameters<typeof t>[0]) => t(key);
    const items = () => [t("conversation-groups.new_group"), t("conversation-groups.move_to_group")].map(menuItem);
    const expectGreyed = (reason: string) => {
      for (const item of items()) { expect(item).toBeTruthy(); expect(item!.disabled).toBe(true); }
      expect(items()[0]!.textContent).toContain(reason);
    };
    const expectReady = () => { for (const item of items()) { expect(item).toBeTruthy(); expect(item!.disabled).toBe(false); } };
    const drop = async (id: string, tag: string, midway?: () => Promise<void> | void) => {
      preloadHoldArrange();
      await flush();
      const point = Object.getOwnPropertyDescriptor(document, "elementFromPoint");
      Object.defineProperty(document, "elementFromPoint", { configurable: true, value: () => groupToggle(tag) });
      const pointer = (target: EventTarget, type: string) => target.dispatchEvent(new PointerEvent(type, { bubbles: true, cancelable: true, pointerType: "mouse", pointerId: 1 }));
      vi.useFakeTimers();
      try {
        act(() => { pointer(row(id)!, "pointerdown"); vi.advanceTimersByTime(HOLD_MS); pointer(window, "pointermove"); });
        expect(groupToggle(tag)!.dataset.arrangeOver).toBe("into");
        if (midway) await act(async () => { await midway(); });
        await act(async () => { pointer(window, "pointerup"); await vi.advanceTimersByTimeAsync(0); });
      } finally {
        vi.useRealTimers();
        if (point) Object.defineProperty(document, "elementFromPoint", point);
        else Reflect.deleteProperty(document, "elementFromPoint");
      }
      await flush();
    };
    const toMove = async (id: string, tag: string) => {
      await openMenu(id);
      await choose(t("conversation-groups.move_to_group"));
      await choose(tag);
    };
    const event = (msg: object) => { socket.onmessage!(new MessageEvent("message", { data: JSON.stringify(msg) })); };
    const pushCount = async (count: number) => { await act(async () => event({ type: "assistant_settings", manager: "assistant", sidebar: { unarchived_chat_count: count } })); await flush(); };
    const connected = async () => {
      await renderSidebar(undefined, true);
      vi.stubGlobal("WebSocket", class { constructor() { socket = this as unknown as WebSocket; } close() {} });
      act(() => connect());
    };
    const moved = (id: string) => writes.filter((w) => (w as { move?: string }).move === id);

    beforeEach(() => { assistantBody.conversation_groups = twoGroups(); });
    afterEach(() => act(() => { disconnect(); resetManagerChoice(); }));

    it("1. while the last change is being saved, slowly", async () => {
      await renderSidebar(undefined, true);
      const release = hold(moves);
      await toMove("c-plan", "trip");
      expect(groupLinks("trip")).toContain("c-plan");
      await openMenu("c-plain");
      expectGreyed(say("conversation-groups.hold_saving"));
      act(() => menuItem(t("conversation-groups.new_group"))!.click());
      expect(editor("new")).toBeNull();
      await drop("c-plain", "trip");
      expect(document.body.textContent).toContain(say("conversation-groups.hold_saving"));
      expect(writes).toEqual([]);
      await openMenu("c-both"); // another row's menu, open when the save ends
      expectGreyed(say("conversation-groups.hold_saving"));
      await release();
      expect(moved("c-plan")).toHaveLength(1);
      expectReady();
      await drop("c-plain", "trip");
      expect(moved("c-plain")).toHaveLength(1);
      expect(groupLinks("trip")).toContain("c-plain");
    });

    it("1. while the last change cannot reach the server and is sent again", async () => {
      await renderSidebar(undefined, true);
      let away = true;
      intercept(moves, (next) => (away ? Promise.reject(new TypeError("Failed to fetch")) : next()));
      await toMove("c-plan", "trip");
      await openMenu("c-plain");
      expectGreyed(say("conversation-groups.hold_saving"));
      await drop("c-plain", "trip");
      expect(document.body.textContent).toContain(say("conversation-groups.hold_saving"));
      expect(writes).toEqual([]);
      away = false;
      await openMenu("c-both");
      await settle(() => items()[0]?.disabled === false);
      expect(moved("c-plan")).toHaveLength(1);
      expect(groupLinks("trip")).toContain("c-plan");
    });

    it("2. through a push of the chat count: the open menu, a drag, a save and a draft all go on", async () => {
      await connected();
      await openMenu("c-plain");
      await choose(t("conversation-groups.move_to_group"));
      await pushCount(3);
      await choose("trip");
      expect(moved("c-plain")).toEqual([{ move: "c-plain", group: "trip", expected_conversation_groups: twoGroups() }]);

      await drop("c-plan", "trip", () => event({ type: "assistant_settings", manager: "assistant", sidebar: { unarchived_chat_count: 4 } }));
      expect(moved("c-plan")).toHaveLength(1);
      expect(groupLinks("trip")).toContain("c-plan");

      const release = hold(moves);
      await toMove("c-plain", "planning");
      expect(groupLinks("planning")).toContain("c-plain");
      await pushCount(2);
      expect(groupLinks("planning")).toContain("c-plain");
      await release();
      expect(groupLinks("planning")).toContain("c-plain");

      await openMenu("c-trip");
      await choose(t("conversation-groups.new_group"));
      act(() => setInput(editor("new")!.querySelector("input")!, "draft"));
      await pushCount(1);
      expect(editor("new")?.querySelector("input")?.value).toBe("draft");
    });

    it("2. through a re-read of the same profile: the open menu writes against the new one, a save stays drawn, a drag goes on", async () => {
      await renderSidebar(undefined, true);
      await openMenu("c-plain");
      await act(async () => { await refreshAssistant(); });
      await flush();
      expectReady();
      await choose(t("conversation-groups.move_to_group"));
      await choose("trip");
      expect(moved("c-plain")).toEqual([{ move: "c-plain", group: "trip", expected_conversation_groups: twoGroups() }]);

      const release = hold(moves);
      await toMove("c-plain", "planning");
      await act(async () => { await refreshAssistant(); }); // read before the write is in
      await flush();
      expect(groupLinks("planning")).toContain("c-plain");
      await openMenu("c-both");
      expectGreyed(say("conversation-groups.hold_saving"));
      await release();
      expect(groupLinks("planning")).toContain("c-plain");

      await drop("c-plan", "trip", async () => { await refreshAssistant(); });
      expect(moved("c-plan")).toEqual([{ move: "c-plan", group: "trip", expected_conversation_groups: twoGroups() }]);
    });

    // what binding a drag to its press was for: it never writes for another login or assistant, or over a list that changed
    it.each(["the group is gone", "the chat is gone", "another assistant and back", "signed in again"])("a drag writes nothing and says so when, on the way: %s", async (change) => {
      await renderSidebar(undefined, true);
      await drop("c-plain", "trip", async () => {
        if (change === "the group is gone") assistantBody = { ...assistantBody, conversation_groups: [twoGroups()[0]!] };
        if (change === "the chat is gone") assistantBody = { ...assistantBody, conversations: assistantBody.conversations.filter((c) => c.session_id !== "c-plain") };
        if (change === "another assistant and back") { chooseManager("other"); chooseManager(null); }
        if (change === "signed in again") setPairedToken(getToken());
        await refreshAssistant();
      });
      expect(writes).toEqual([]);
      expect(document.body.textContent).toContain(say("conversation-groups.hold_changed"));
    });

    it("3. while the page shows its saved copy, until the profile is read", async () => {
      setPairedToken("fixture"); // a signed-out browser keeps no copy
      reset();
      writeAssistantSnapshot("", "assistant", assistantBody);
      const release = hold(reads);
      const load = refreshAssistant();
      await showSidebar(undefined, true);
      expect(groupLinks("trip")).toEqual(["c-trip"]);
      await openMenu("c-plain");
      expectGreyed(say("conversation-groups.hold_loading"));
      await drop("c-plain", "trip");
      expect(document.body.textContent).toContain(say("conversation-groups.hold_loading"));
      expect(writes).toEqual([]);
      await openMenu("c-plan");
      await release();
      await act(async () => { await load; });
      await flush();
      expectReady();
    });

    it("4. until the list of assistants says which one is the default", async () => {
      resetManagerChoice();
      assistantBody.manager = "second";
      await renderSidebar(undefined, true);
      await openMenu("c-plain");
      expectGreyed(say("conversation-groups.hold_loading"));
      await drop("c-plain", "trip");
      expect(document.body.textContent).toContain(say("conversation-groups.hold_loading"));
      expect(writes).toEqual([]);
      await act(async () => { setRosterDefault("second"); });
      await flush();
      await openMenu("c-plan");
      expectReady();
      await drop("c-plain", "trip");
      expect(moved("c-plain")).toHaveLength(1);
    });

    it.runIf(!derived)("5. for a scheduled task's chat, drawn only while it is open", async () => {
      assistantBody.conversations.push(conv("c-task", "Morning reminder", { origin: "task" }));
      await renderSidebar({ name: "persona", sid: "c-task" }, true);
      await openMenu("c-task");
      expectGreyed(say("conversation-groups.hold_task"));
      expect(row("c-task")!.hasAttribute("data-arrange-row")).toBe(false);
    });

    it("6. allows a pinned chat to move directly into a group (atomically unpinning) and hides Remove from group (#45539)", async () => {
      assistantBody.conversations = assistantBody.conversations.map((c) =>
        c.session_id === "c-plain" ? { ...c, tags: ["pin-only-tag"] } : c,
      );
      assistantBody.pinned_conversations = [
        { conversation_id: "c-plan", machine_id: "hub" },
        { conversation_id: "c-plain", machine_id: "hub" },
      ];
      await renderSidebar(undefined, true);
      expect(groupLinks("planning")).not.toContain("c-plan");

      // A pinned chat lives in Pinned rather than any tag group, so Remove from group stays hidden
      // while New group… and Move to group are directly usable.
      await openMenu("c-plan");
      expectReady();
      expect(menuItem(t("conversation-groups.remove_from_group"))).toBeUndefined();

      // Creating a new group from an unpinned chat still excludes pinned-only chats from the count preview.
      await openMenu("c-trip");
      await choose(t("conversation-groups.new_group"));
      expect(editor("new")!.textContent).not.toContain("pin-only-tag");
      act(() => setInput(editor("new")!.querySelector("input")!, "pin-only-tag"));
      await flush();
      expect(editor("new")!.textContent).not.toContain(t("conversation-groups.others_join", { count: 1, name: "pin-only-tag" }));
      act(() => editor("new")!.querySelector<HTMLButtonElement>("button")!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
      await flush();

      // Moving a pinned chat directly to "trip" atomically unpins it and places it in "trip" with no duplicate rendering.
      await openMenu("c-plain");
      expectReady();
      await choose(t("conversation-groups.move_to_group"));
      await choose("trip");
      expect(moved("c-plain")).toHaveLength(1);
      expect(groupLinks("trip")).toContain("c-plain");
      expect(host.querySelectorAll('[data-pinned-conversations] a[href*="/persona/c-plain"]')).toHaveLength(0);
    });

    it("7. allows a pinned direction in orthogonal pin mode to move directly into a group across en, zh-Hans, and ja (#45539)", async () => {
      assistantBody.conversation_pins_supported = true;
      assistantBody.conversation_pins_orthogonal = true;
      assistantBody.pinned_conversations = [
        { conversation_id: "lead-1", machine_id: "hub" },
        { conversation_id: "c-plain", machine_id: "hub" },
      ];
      await renderSidebar(undefined, true);
      expect(groupLinks("planning")).not.toContain("lead-1");

      for (const lang of ["en", "zh-Hans", "ja"] as const) {
        await initI18n(lang);
        await showSidebar(undefined, true);
        await openMenu("lead-1");
        expectReady();
        expect(menuItem(t("conversation-groups.remove_from_group"))).toBeUndefined();
      }
      await choose(t("conversation-groups.move_to_group"));
      await choose("trip");
      expect(moved("lead-1")).toHaveLength(1);
      expect(groupLinks("trip")).toContain("lead-1");
      expect(host.querySelectorAll('[data-pinned-conversations] a[href*="/persona/lead-1"]')).toHaveLength(0);
    });

    it.runIf(!derived)("8. for a pinned scheduled task chat: task hold by default, ready when recent_task_chats is on", async () => {
      assistantBody.conversations.push(conv("c-task-pin", "Pinned reminder", { origin: "task", tags: ["planning"] }));
      assistantBody.pinned_conversations = [{ conversation_id: "c-task-pin", machine_id: "hub" }];
      await renderSidebar(undefined, true);
      await openMenu("c-task-pin");
      expectGreyed(say("conversation-groups.hold_task"));
      expect(menuItem(t("conversation-groups.remove_from_group"))).toBeUndefined();

      assistantBody = { ...assistantBody, recent_task_chats: true };
      await act(async () => { await refreshAssistant(); });
      await flush();
      await openMenu("c-task-pin");
      expectReady();
      expect(menuItem(t("conversation-groups.remove_from_group"))).toBeUndefined();
    });

    // Global holds (loading / stale scope) still protect pinned rows while keeping Remove from group hidden.
    it("9. a pinned chat in a restored snapshot keeps the loading hold without Remove from group", async () => {
      assistantBody.pinned_conversations = [{ conversation_id: "c-plan", machine_id: "hub" }];
      setPairedToken("fixture"); // a signed-out browser keeps no copy
      reset();
      writeAssistantSnapshot("", "assistant", assistantBody);
      const release = hold(reads);
      const load = refreshAssistant();
      await showSidebar(undefined, true);

      await openMenu("c-plan");
      expectGreyed(say("conversation-groups.hold_loading"));
      expect(menuItem(t("conversation-groups.remove_from_group"))).toBeUndefined();

      // Once the real profile loads, the pinned chat's group actions become directly usable.
      await release();
      await act(async () => { await load; });
      await flush();
      await openMenu("c-plan");
      expectReady();
      expect(menuItem(t("conversation-groups.remove_from_group"))).toBeUndefined();
    });

    it("10. a pinned chat keeps the stale-scope hold after the login scope moves on", async () => {
      assistantBody.pinned_conversations = [{ conversation_id: "c-plan", machine_id: "hub" }];
      await renderSidebar(undefined, true);
      await openMenu("c-plan");
      expectReady();

      // The open menu was bound to the old credential scope; re-pairing retires that scope while the menu stays open.
      act(() => setPairedToken(getToken()));
      await act(async () => { await refreshAssistant(); });
      await flush();
      expectGreyed(say("conversation-groups.hold_changed"));
      // The stale-scope hold replaces only the explanation; the pinned row still belongs to no tag group.
      expect(menuItem(t("conversation-groups.remove_from_group"))).toBeUndefined();
    });

    it("11. a pinned chat on a live, current profile offers direct group actions without Remove from group", async () => {
      assistantBody.pinned_conversations = [{ conversation_id: "c-plan", machine_id: "hub" }];
      await renderSidebar(undefined, true);
      await openMenu("c-plan");
      expectReady();
      expect(menuItem(t("conversation-groups.remove_from_group"))).toBeUndefined();
      expect(writes).toEqual([]);
    });

    // Re-pairing retires the open menu's scope while the new login still has no live profile: both global holds apply.
    it("12. a stale scope outranks the loading hold when both are present (#41178 follow-up)", async () => {
      assistantBody.pinned_conversations = [{ conversation_id: "c-plan", machine_id: "hub" }];
      await renderSidebar(undefined, true);
      await openMenu("c-plan");
      expectReady();

      const release = hold(reads);
      act(() => setPairedToken(getToken()));
      const load = refreshAssistant();
      await showSidebar(undefined, true);

      // scopeCurrent is false and groupHold is loading at once; the scope-first order must show changed.
      const menuText = () => [...document.querySelectorAll('[role="menu"]')].map((m) => m.textContent ?? "").join("");
      expectGreyed(say("conversation-groups.hold_changed"));
      expect(menuText()).not.toContain(say("conversation-groups.hold_loading"));
      expect(menuItem(t("conversation-groups.remove_from_group"))).toBeUndefined();

      await release();
      await act(async () => { await load; });
      await flush();
      await openMenu("c-plan");
      expectReady();
    });

    it.runIf(!derived)("13. a tagged scheduled task chat keeps the changed-scope hold without Remove from group", async () => {
      assistantBody.conversations.push(conv("c-task", "Morning reminder", { origin: "task", tags: ["planning"] }));
      await renderSidebar({ name: "persona", sid: "c-task" }, true);
      await openMenu("c-task");
      expectGreyed(say("conversation-groups.hold_task"));
      expect(menuItem(t("conversation-groups.remove_from_group"))).toBeUndefined();

      act(() => setPairedToken(getToken()));
      await act(async () => { await refreshAssistant(); });
      await flush();
      expectGreyed(say("conversation-groups.hold_changed"));
      expect(menuItem(t("conversation-groups.remove_from_group"))).toBeUndefined();
    });

    it.runIf(!derived)("14. a tagged scheduled task chat in a restored snapshot keeps the loading hold without Remove from group", async () => {
      assistantBody.conversations.push(conv("c-task", "Morning reminder", { origin: "task", tags: ["planning"] }));
      setPairedToken("fixture");
      reset();
      writeAssistantSnapshot("", "assistant", assistantBody);
      const release = hold(reads);
      const load = refreshAssistant();
      await showSidebar({ name: "persona", sid: "c-task" }, true);
      await openMenu("c-task");
      expectGreyed(say("conversation-groups.hold_loading"));
      expect(menuItem(t("conversation-groups.remove_from_group"))).toBeUndefined();
      await release();
      await act(async () => { await load; });
      await flush();
    });
  });

  describe("a chat dragged into, between and out of groups (#39557)", () => {
    const under = { hit: null as Element | null };
    let point: PropertyDescriptor | undefined;
    const pointer = (target: EventTarget, type: string, x = 10, y = 10) => target.dispatchEvent(new PointerEvent(type, { bubbles: true, cancelable: true, pointerType: "mouse", pointerId: 1, clientX: x, clientY: y }));
    /** Presses `id`, holds it still for HOLD_MS (`held`) or not, moves it over `hit` and lets go. */
    const drag = async (id: string, hit: () => Element | null, held: boolean) => {
      preloadHoldArrange();
      await flush();
      vi.useFakeTimers();
      let marked: string | undefined;
      let click = true;
      try {
        act(() => { pointer(row(id)!, "pointerdown"); if (held) vi.advanceTimersByTime(HOLD_MS); under.hit = hit(); pointer(window, "pointermove", 10, 60); });
        marked = document.querySelector<HTMLElement>("[data-arrange-over]")?.dataset.arrangeOver;
        await act(async () => { pointer(window, "pointerup", 10, 60); click = row(id)?.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 1 })) ?? false; await vi.advanceTimersByTimeAsync(0); });
      } finally { vi.useRealTimers(); }
      await flush();
      return { marked, opened: click };
    };
    const recentHead = () => host.querySelector('[data-arrange-group-head=""]');
    const orderWrites = () => writes.filter((w) => "conversation_order" in (w as object));
    const moves = () => writes.map((w) => { const { move, group } = w as { move?: string; group?: string }; return `${move}→${group}`; });

    beforeEach(() => {
      assistantBody.leaders = [];
      assistantBody.conversation_groups = [...twoGroups(), { tag: "empty", color: "pink" }];
      // one stays in Recent throughout: the three-column layout draws no Recent, and so no way out, without a chat in it
      assistantBody.conversations.push(conv("c-more", "Weekend", { updated_at: "2026-12-01T10:03:00Z" }), conv("c-stay", "Garden", { updated_at: "2026-12-01T10:02:00Z" }));
      point = Object.getOwnPropertyDescriptor(document, "elementFromPoint");
      Object.defineProperty(document, "elementFromPoint", { configurable: true, value: () => under.hit });
    });
    afterEach(() => {
      if (point) Object.defineProperty(document, "elementFromPoint", point);
      else Reflect.deleteProperty(document, "elementFromPoint");
      act(() => { setSidebarTimeSort("off"); });
    });

    it.each([
      { sort: "off", held: true }, { sort: "off", held: false }, { sort: "hour", held: true }, { sort: "hour", held: false },
    ] as const)("moves in, across, into a folded and an empty group, and out (time sort: $sort, held first: $held)", async ({ sort, held }) => {
      setSidebarTimeSort(sort);
      await renderSidebar();
      expect(await drag("c-plain", () => groupToggle("trip"), held)).toEqual({ marked: "into", opened: false });
      expect(groupLinks("trip")).toContain("c-plain");
      await drag("c-plain", () => row("c-plan"), held); // among another group's rows
      expect(groupLinks("planning")).toContain("c-plain");
      act(() => { if (groupToggle("trip")!.getAttribute("aria-expanded") === "true") groupToggle("trip")!.click(); });
      await flush();
      await drag("c-plain", () => groupToggle("trip"), held);
      expect(moves().at(-1)).toBe("c-plain→trip");
      act(() => { if (groupToggle("empty")!.getAttribute("aria-expanded") === "false") groupToggle("empty")!.click(); });
      await flush();
      await drag("c-more", () => groupEl("empty")!.querySelector("p"), held); // on "Drag chats here" itself
      expect(groupLinks("empty")).toEqual(["c-more"]);
      await drag("c-more", recentHead, held);
      expect(moves()).toEqual(["c-plain→trip", "c-plain→planning", "c-plain→trip", "c-more→empty", "c-more→"]);
      expect(orderWrites()).toEqual([]);
    });

    it.each([
      { sort: "off", held: false }, { sort: "hour", held: true }, { sort: "hour", held: false },
    ] as const)("never changes the order, marks nothing and opens nothing over its own group (time sort: $sort, held first: $held)", async ({ sort, held }) => {
      setSidebarTimeSort(sort);
      await renderSidebar();
      expect(await drag("c-plain", () => row("c-more"), held)).toEqual({ marked: undefined, opened: false });
      expect(await drag("c-plain", () => document.body, held)).toEqual({ marked: undefined, opened: false });
      expect(writes).toEqual([]);
    });

    it("still changes the order after a hold in the manual order", async () => {
      await renderSidebar();
      expect((await drag("c-plain", () => row("c-more"), true)).marked).toBe("after");
      expect(orderWrites()).toHaveLength(1);
      expect(moves()).toHaveLength(1);
    });

    it("lets a chat waiting for you go into a group, and none be taken out by dropping it there", async () => {
      assistantBody.conversations.push(conv("c-ask", "Which hotel?", { state: "needs_you", status: "needs_input", pending_interactions: 1 }));
      await renderSidebar();
      expect(row("c-ask")!.closest("[data-waiting-chats]")).not.toBeNull();
      if (!derived) {
        await drag("c-trip", () => row("c-ask"), false);
        expect(writes).toEqual([]);
      }
      await drag("c-ask", () => groupToggle("trip"), false);
      expect(moves()).toEqual(["c-ask→trip"]);
      expect(orderWrites()).toEqual([]);
    });

    it("lets the open chat past Recent's count go into a group, but not a scheduled task's", async () => {
      setRecentCount(1);
      assistantBody.conversations.push(conv("c-old", "Last year", { updated_at: "2026-01-01T10:00:00Z" }), conv("c-task", "Morning reminder", { origin: "task" }));
      await renderSidebar({ name: "persona", sid: "c-old" });
      await drag("c-old", () => groupToggle("trip"), false);
      expect(moves()).toEqual(["c-old→trip"]);
      if (derived) return;
      await showSidebar({ name: "persona", sid: "c-task" });
      expect(row("c-task")!.matches("[data-arrange-row], [data-group-row]")).toBe(false);
    });

    it("drags between Pinned, custom tag groups, and Recent (#45539)", async () => {
      assistantBody.conversation_pins_supported = true;
      assistantBody.conversation_pins_orthogonal = true;
      assistantBody.pinned_conversations = [{ conversation_id: "c-more", machine_id: "hub" }];
      await renderSidebar();
      // Pinned row supports cross-group drag (data-group-row, not Recent order data-arrange-row).
      expect(row("c-more")!.matches("[data-group-row]")).toBe(true);
      expect(row("c-more")!.hasAttribute("data-arrange-row")).toBe(false);
      // Drag Pinned -> custom tag group "trip" atomically moves into trip and unpins.
      await drag("c-more", () => groupToggle("trip"), false);
      expect(moves()).toEqual(["c-more→trip"]);
      expect(groupLinks("trip")).toContain("c-more");
      expect(host.querySelectorAll('[data-pinned-conversations] a[href*="/persona/c-more"]')).toHaveLength(0);
      // Drag custom tag group -> Pinned quick group pins the chat and removes it from the tag group.
      const pinnedHead = () => host.querySelector(`[data-arrange-group-head="${PINNED_DROP_TARGET}"]`);
      assistantBody.pinned_conversations = [{ conversation_id: "c-plan", machine_id: "hub" }];
      await act(async () => { await refreshAssistant(); });
      await flush();
      await drag("c-trip", pinnedHead, false);
      expect(writes.some((w) => (w as { pin?: string; on?: boolean }).pin === "c-trip" && (w as { on?: boolean }).on === true)).toBe(true);
      expect(groupLinks("trip")).not.toContain("c-trip");
      // Drag Pinned -> Recent unpins to Recent.
      await drag("c-plan", () => recentHead(), false);
      expect(writes.some((w) => (w as { pin?: string; on?: boolean }).pin === "c-plan" && (w as { on?: boolean }).on === false)).toBe(true);
    });

    it("reorders multiple pinned chats via pointer drag without leaving opacity-50 stuck on any exit path", async () => {
      assistantBody.conversation_pins_supported = true;
      assistantBody.conversation_pins_orthogonal = true;
      assistantBody.leaders = ["c-more", "c-plan", "c-trip"];
      assistantBody.pinned_conversations = [
        { conversation_id: "c-more", machine_id: "hub" },
        { conversation_id: "c-plan", machine_id: "hub" },
        { conversation_id: "c-trip", machine_id: "hub" },
      ];
      await renderSidebar();
      const item = (id: string) => host.querySelector<HTMLElement>(`[data-direction-drag-item="${id}"]`)!;
      const handle = (id: string) => host.querySelector<HTMLElement>(`[data-direction-drag-handle="${id}"]`)!;
      vi.spyOn(item("c-more"), "getBoundingClientRect").mockReturnValue(DOMRect.fromRect({ x: 0, y: 0, width: 220, height: 32 }));
      vi.spyOn(item("c-plan"), "getBoundingClientRect").mockReturnValue(DOMRect.fromRect({ x: 0, y: 32, width: 220, height: 32 }));
      vi.spyOn(item("c-trip"), "getBoundingClientRect").mockReturnValue(DOMRect.fromRect({ x: 0, y: 64, width: 220, height: 32 }));

      preloadHoldArrange();
      await flush();

      // Simulate real browser sequence: pointerdown -> pointermove -> native dragstart (which browser fires on draggable handle) -> pointerup.
      vi.useFakeTimers();
      try {
        act(() => {
          pointer(row("c-more")!, "pointerdown", 10, 16);
          under.hit = row("c-trip");
          pointer(window, "pointermove", 10, 90);
          handle("c-more").dispatchEvent(new Event("dragstart", { bubbles: true, cancelable: true }));
        });
        expect(item("c-more").hasAttribute("data-direction-dragging")).toBe(false);
        expect(row("c-more")!.hasAttribute("data-arrange-lifted")).toBe(true);
        expect(item("c-trip").dataset.arrangeOver).toBe("after");
        await act(async () => {
          pointer(window, "pointerup", 10, 90);
          await vi.advanceTimersByTimeAsync(0);
        });
      } finally {
        vi.useRealTimers();
      }
      await flush();

      const orderAfter = [...host.querySelectorAll<HTMLElement>("[data-direction-drag-item]")].map((el) => el.getAttribute("data-direction-drag-item"));
      expect(orderAfter).toEqual(["c-plan", "c-trip", "c-more"]);
      expect(host.querySelector("[data-direction-dragging]")).toBeNull();
      expect(host.querySelector("[data-arrange-lifted]")).toBeNull();
      expect(host.querySelector("[data-arrange-over]")).toBeNull();
      expect(document.documentElement.hasAttribute("data-arranging")).toBe(false);

      // Re-press, drag to self / outside / Escape: never leaves dragging or lifted state behind.
      for (const mode of ["self", "outside", "escape"] as const) {
        vi.useFakeTimers();
        try {
          act(() => {
            pointer(row("c-plan")!, "pointerdown", 10, 16);
            under.hit = mode === "self" ? row("c-plan") : mode === "outside" ? document.body : row("c-more");
            pointer(window, "pointermove", 10, mode === "outside" ? 300 : 90);
            handle("c-plan").dispatchEvent(new Event("dragstart", { bubbles: true, cancelable: true }));
            if (mode === "escape") {
              window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
            }
          });
          await act(async () => {
            pointer(window, "pointerup", 10, mode === "outside" ? 300 : 90);
            await vi.advanceTimersByTimeAsync(0);
          });
        } finally {
          vi.useRealTimers();
        }
        await flush();
        expect(host.querySelector("[data-direction-dragging]")).toBeNull();
        expect(host.querySelector("[data-arrange-lifted]")).toBeNull();
        expect(host.querySelector("[data-arrange-over]")).toBeNull();
        expect(document.documentElement.hasAttribute("data-arranging")).toBe(false);
      }
      const orderUnchanged = [...host.querySelectorAll<HTMLElement>("[data-direction-drag-item]")].map((el) => el.getAttribute("data-direction-drag-item"));
      expect(orderUnchanged).toEqual(["c-plan", "c-trip", "c-more"]);
    });

    it("keeps a custom group literally named __pinned__ distinct from the Pinned drop target (#45539)", async () => {
      assistantBody.conversation_pins_supported = true;
      assistantBody.conversation_pins_orthogonal = true;
      assistantBody.pinned_conversations = [{ conversation_id: "c-plan", machine_id: "hub" }];
      assistantBody.conversation_groups = [...twoGroups(), { tag: "__pinned__", color: "amber" }];
      await renderSidebar();
      await drag("c-more", () => groupToggle("__pinned__"), false);
      expect(moves()).toEqual(["c-more→__pinned__"]);
      expect(writes.some((w) => "pin" in (w as object))).toBe(false);
      expect(groupLinks("__pinned__")).toContain("c-more");
    });

    it("falls back to explicit unpin on an older hub that does not atomically unpin during Pinned -> group move (#45539)", async () => {
      assistantBody.conversation_pins_supported = true;
      assistantBody.conversation_pins_orthogonal = true;
      assistantBody.pinned_conversations = [{ conversation_id: "c-more", machine_id: "hub" }];
      legacyNoAtomicUnpin = true;
      await renderSidebar();
      await drag("c-more", () => groupToggle("trip"), false);
      await flush();
      expect(writes.filter((w) => "move" in (w as object)).map((w) => {
        const { move, group } = w as { move?: string; group?: string };
        return `${move}→${group}`;
      })).toEqual(["c-more→trip"]);
      expect(writes.some((w) => (w as { pin?: string; on?: boolean }).pin === "c-more" && (w as { on?: boolean }).on === false)).toBe(true);
      expect(groupLinks("trip")).toContain("c-more");
      expect(host.querySelectorAll('[data-pinned-conversations] a[href*="/persona/c-more"]')).toHaveLength(0);
    });

    it("surfaces unconfirmed error and rolls back preview if older-hub fallback unpin fails (#45539)", async () => {
      assistantBody.conversation_pins_supported = true;
      assistantBody.conversation_pins_orthogonal = true;
      assistantBody.pinned_conversations = [{ conversation_id: "c-more", machine_id: "hub" }];
      legacyNoAtomicUnpin = true;
      failUnpin = true;
      await renderSidebar(undefined, true);
      await drag("c-more", () => groupToggle("trip"), false);
      await flush();
      await flush();
      expect(document.body.textContent).toContain(t("conversation-groups.unconfirmed"));
      expect(host.querySelectorAll('[data-pinned-conversations] a[href*="/persona/c-more"]')).toHaveLength(1);
    });
  });

  it("draws an older hub's filter entries as groups without offering to change them", async () => {
    delete assistantBody.conversation_groups_conditional;
    assistantBody.conversation_tag_filters = ["trip"];
    await renderSidebar();
    expect(groupLinks("trip")).toEqual(["c-both", "c-trip"]);
    expect(host.querySelector(`button[aria-label="${t("conversation-groups.edit_named", { name: "trip" })}"]`)).toBeNull();
    await openMenu("c-plain");
    expect(menuItem(t("conversation-groups.new_group"))).toBeUndefined();
  });

  describe("unpinned directions inside tag groups (#42328)", () => {
    const under = { hit: null as Element | null };
    let point: PropertyDescriptor | undefined;
    const pointer = (target: EventTarget, type: string, x = 10, y = 10) => target.dispatchEvent(new PointerEvent(type, {
      bubbles: true, cancelable: true, pointerType: "mouse", pointerId: 1, clientX: x, clientY: y,
    }));
    const dragRow = async (id: string, hit: () => Element | null, held: boolean) => {
      preloadHoldArrange();
      await flush();
      vi.useFakeTimers();
      let lifted = false;
      let marked: string | undefined;
      try {
        act(() => {
          pointer(row(id)!, "pointerdown");
          if (held) vi.advanceTimersByTime(HOLD_MS);
          under.hit = hit();
          pointer(window, "pointermove", 10, 60);
        });
        lifted = row(id)?.hasAttribute("data-arrange-lifted") ?? false;
        marked = document.querySelector<HTMLElement>("[data-arrange-over]")?.dataset.arrangeOver;
        await act(async () => {
          pointer(window, "pointerup", 10, 60);
          await vi.advanceTimersByTimeAsync(0);
        });
      } finally {
        vi.useRealTimers();
      }
      await flush();
      return { lifted, marked };
    };
    const recentHead = () => host.querySelector('[data-arrange-group-head=""]');
    const orderWrites = () => writes.filter((w) => "conversation_order" in (w as object));
    const groupMoves = () => writes
      .filter((w) => "move" in (w as object))
      .map((w) => { const { move, group } = w as { move?: string; group?: string }; return `${move}→${group}`; });

    beforeEach(() => {
      assistantBody.conversation_pins_supported = true;
      assistantBody.conversation_pins_orthogonal = true;
      assistantBody.pinned_conversations = [];
      assistantBody.conversation_groups = twoGroups();
      point = Object.getOwnPropertyDescriptor(document, "elementFromPoint");
      Object.defineProperty(document, "elementFromPoint", { configurable: true, value: () => under.hit });
    });

    afterEach(() => {
      if (point) Object.defineProperty(document, "elementFromPoint", point);
      else Reflect.deleteProperty(document, "elementFromPoint");
      act(() => { setSidebarTimeSort("off"); });
    });

    it("gives unpinned direction rows inside tag groups data-arrange-row and supports hold-to-reorder alongside menu Move up/down", async () => {
      await renderSidebar();
      expect(groupLinks("planning")).toEqual(["lead-1", "c-both", "c-plan"]);
      expect(row("lead-1")?.dataset.arrangeRow).toBe("lead-1");
      expect(row("lead-1")?.dataset.groupRow).toBeUndefined();

      expect(await dragRow("lead-1", () => row("c-plan"), true)).toEqual({ lifted: true, marked: "after" });
      expect(orderWrites()).toHaveLength(1);
      expect(groupLinks("planning")).toEqual(["c-both", "c-plan", "lead-1"]);

      await openMenu("lead-1");
      expect(menuItem(t("conversation-order.menu_move_up"))?.disabled).toBe(false);
      await choose(t("conversation-order.menu_move_up"));
      expect(orderWrites()).toHaveLength(2);
      expect(groupLinks("planning")).toEqual(["c-both", "lead-1", "c-plan"]);
    });

    it.each(["off", "hour"] as const)("drags an unpinned direction across tag groups and out to Recent (time sort: %s)", async (sort) => {
      setSidebarTimeSort(sort);
      await renderSidebar();
      expect(row("lead-1")?.dataset.arrangeRow).toBe(sort === "off" ? "lead-1" : undefined);
      expect(row("lead-1")?.dataset.groupRow).toBe(sort === "hour" ? "lead-1" : undefined);

      if (sort === "hour") {
        expect(await dragRow("lead-1", () => row("c-plan"), true)).toEqual({ lifted: true, marked: undefined });
        expect(writes).toEqual([]);
      }

      expect(await dragRow("lead-1", () => groupToggle("trip"), false)).toEqual({ lifted: true, marked: "into" });
      expect(groupLinks("trip")).toContain("lead-1");
      expect(groupLinks("planning")).not.toContain("lead-1");

      expect(await dragRow("lead-1", recentHead, false)).toEqual({ lifted: true, marked: "into" });
      expect(groupLinks("trip")).not.toContain("lead-1");
      expect(groupMoves()).toEqual(["lead-1→trip", "lead-1→"]);
      expect(orderWrites()).toEqual([]);
    });

    it("keeps expanded direction disclosure and child links out of hold-arrange while dragging the direction row works", async () => {
      writeSidebarConversationTreeEnabled(true);
      directionTree = {
        directions: [{
          id: "lead-1",
          name: "Pinned direction",
          running: false,
          counts: { working: 0, needs_you: 0, stuck: 0, review: 0 },
          tasks: [{ id: "todo-1", title: "Direction task", state: "working", agents: [{ machine_id: "mac", session_id: "s-dir-1", title: "Direction agent", state: "working" }] }],
          sessions: [],
        }],
        conversations: [],
      };
      await renderSidebar();

      const directionBox = host.querySelector<HTMLElement>('[data-direction="lead-1"]')!;
      const chevron = directionBox.querySelector<HTMLButtonElement>('button[aria-expanded]')!;
      expect(chevron.closest("[data-arrange-row], [data-group-row]")).toBeNull();
      act(() => chevron.click());
      await flush();
      expect(chevron.getAttribute("aria-expanded")).toBe("true");
      const childLink = directionBox.querySelector<HTMLAnchorElement>('[data-direction-children] [data-conversation-agent]')!;
      expect(childLink).not.toBeNull();
      expect(childLink.closest("[data-arrange-row], [data-group-row]")).toBeNull();

      preloadHoldArrange();
      await flush();
      vi.useFakeTimers();
      try {
        act(() => {
          pointer(chevron, "pointerdown");
          vi.advanceTimersByTime(HOLD_MS);
        });
        expect(row("lead-1")?.hasAttribute("data-arrange-lifted")).toBe(false);
        act(() => pointer(window, "pointerup"));

        act(() => {
          pointer(childLink, "pointerdown");
          vi.advanceTimersByTime(HOLD_MS);
        });
        expect(row("lead-1")?.hasAttribute("data-arrange-lifted")).toBe(false);
        act(() => pointer(window, "pointerup"));
      } finally {
        vi.useRealTimers();
      }

      expect(await dragRow("lead-1", () => row("c-plan"), true)).toEqual({ lifted: true, marked: "after" });
      expect(orderWrites()).toHaveLength(1);
      expect(groupLinks("planning")).toEqual(["c-both", "c-plan", "lead-1"]);
    });

    it("keeps pinned directions draggable to groups while leaving legacy directions and non-editable time-sorted rows off hold-arrange", async () => {
      assistantBody.leaders = ["lead-1", "lead-2"];
      assistantBody.conversations.push(conv("lead-2", "Second direction", { tags: ["planning"], updated_at: "2026-12-01T10:08:30Z" }));
      assistantBody.pinned_conversations = [
        { conversation_id: "lead-1", machine_id: "hub" },
        { conversation_id: "lead-2", machine_id: "hub" },
      ];
      await renderSidebar();
      expect(row("lead-1")?.matches("[data-group-row]")).toBe(true);
      expect(row("lead-1")?.hasAttribute("data-arrange-row")).toBe(false);
      expect(row("lead-2")?.matches("[data-group-row]")).toBe(true);
      expect(host.querySelector('[data-direction-drag-item="lead-1"]')).not.toBeNull();
      expect(host.querySelector('[data-direction-drag-handle="lead-1"]')).not.toBeNull();

      // Legacy non-orthogonal directions stay in Directions section without hold-arrange attributes.
      assistantBody.conversation_pins_orthogonal = false;
      assistantBody.pinned_conversations = [];
      await renderSidebar();
      expect(row("lead-1")?.matches("[data-arrange-row], [data-group-row]")).toBe(false);
      expect(host.querySelector('[data-direction-drag-item="lead-1"]')).not.toBeNull();

      // Read-only hub + time sort (no pins): neither manual arrange nor group drag is enabled.
      assistantBody.conversation_pins_orthogonal = true;
      assistantBody.conversation_pins_supported = false;
      delete assistantBody.conversation_groups_conditional;
      assistantBody.conversation_groups = null;
      assistantBody.conversation_tag_filters = ["planning"];
      setSidebarTimeSort("hour");
      await renderSidebar();
      expect(row("lead-1")?.matches("[data-arrange-row], [data-group-row]")).toBe(false);
    });
  });

  describe("direction row group menu freshness and race safety (#42313)", () => {
    let socket: WebSocket;
    beforeEach(() => {
      assistantBody.conversation_pins_supported = true;
      assistantBody.conversation_pins_orthogonal = true;
      assistantBody.pinned_conversations = [];
      assistantBody.settings_revision = "rev-1";
      assistantBody.conversation_groups = twoGroups();
    });
    afterEach(() => {
      act(() => { disconnect(); resetManagerChoice(); });
    });

    const connectSocket = () => {
      vi.stubGlobal("WebSocket", class {
        constructor() { socket = this as unknown as WebSocket; }
        close() {}
      });
      act(() => connect());
    };

    it("refreshes open direction group menu items when settings_revision and groups update in the background", async () => {
      await renderSidebar(undefined, true);
      connectSocket();
      await openMenu("lead-1");
      expect(menuItem(t("conversation-groups.new_group"))?.disabled).toBe(false);
      expect(menuItem(t("conversation-groups.move_to_group"))?.disabled).toBe(false);
      expect(menuItem(t("conversation-groups.remove_from_group"))?.disabled).toBe(false);

      // Background WS assistant_settings advances settings_revision and adds a new group while the menu stays open.
      const updatedGroups = [...twoGroups(), { tag: "urgent", color: "orange" as const }];
      assistantBody = {
        ...assistantBody,
        settings_revision: "rev-2",
        conversation_groups: updatedGroups,
      };
      await act(async () => {
        socket.onmessage!(new MessageEvent("message", { data: JSON.stringify({ type: "assistant_settings", manager: "assistant" }) }));
      });
      await flush();

      expect(menuItem(t("conversation-groups.new_group"))?.disabled).toBe(false);
      expect(menuItem(t("conversation-groups.move_to_group"))?.disabled).toBe(false);
      expect(menuItem(t("conversation-groups.remove_from_group"))?.disabled).toBe(false);

      await choose(t("conversation-groups.move_to_group"));
      expect(menuItem("urgent")).toBeTruthy();
      await choose("urgent");
      expect(writes.at(-1)).toEqual({ move: "lead-1", group: "urgent", expected_conversation_groups: updatedGroups });
      expect(groupLinks("urgent")).toContain("lead-1");
    });

    it("submits with the latest revision when settings_revision advances right as a group menu item is clicked", async () => {
      await renderSidebar(undefined, true);
      await openMenu("lead-1");
      await choose(t("conversation-groups.move_to_group"));
      const tripBtn = menuItem("trip")!;
      expect(tripBtn).toBeTruthy();

      // Advance settings_revision in the store synchronously right before the click handler resolves,
      // before React commits a new menu render.
      assistantBody = { ...assistantBody, settings_revision: "rev-2" };
      act(() => {
        patchAssistant({ settings_revision: "rev-2" });
        tripBtn.click();
      });
      await flush();

      expect(writes.at(-1)).toEqual({ move: "lead-1", group: "trip", expected_conversation_groups: twoGroups() });
      expect(groupLinks("trip")).toContain("lead-1");

      // Clicking Remove from group during a synchronous settings_revision race also succeeds against latest state.
      await openMenu("lead-1");
      const removeBtn = menuItem(t("conversation-groups.remove_from_group"))!;
      expect(removeBtn).toBeTruthy();
      assistantBody = { ...assistantBody, settings_revision: "rev-3" };
      act(() => {
        patchAssistant({ settings_revision: "rev-3" });
        removeBtn.click();
      });
      await flush();
      expect(writes.at(-1)).toEqual({ move: "lead-1", group: "", expected_conversation_groups: twoGroups() });
      expect(groupLinks("trip")).not.toContain("lead-1");

      // Clicking New group… during a synchronous settings_revision race opens the editor cleanly against rev-4.
      await openMenu("lead-1");
      const newBtn = menuItem(t("conversation-groups.new_group"))!;
      assistantBody = { ...assistantBody, settings_revision: "rev-4" };
      act(() => {
        patchAssistant({ settings_revision: "rev-4" });
        newBtn.click();
      });
      await flush();
      await flush();
      expect(editor("new")).not.toBeNull();
    });

    it("refuses a racing menu click if the chosen group was deleted, the direction was deleted/pinned, or scope/offline holds apply", async () => {
      await renderSidebar(undefined, true);

      // 1) Target group deleted before click resolves -> refuse without recreating the deleted group.
      await openMenu("lead-1");
      await choose(t("conversation-groups.move_to_group"));
      const tripBtn = menuItem("trip")!;
      assistantBody = { ...assistantBody, settings_revision: "rev-2", conversation_groups: [twoGroups()[0]!] };
      act(() => {
        patchAssistant({ settings_revision: "rev-2", conversation_groups: [twoGroups()[0]!] });
        tripBtn.click();
      });
      await flush();
      expect(writes).toEqual([]);
      expect(document.body.textContent).toContain(t("conversation-groups.hold_changed"));

      // 2) Direction pinned right before click resolves -> still moves atomically from Pinned into "trip" (#45539).
      assistantBody = { ...assistantBody, settings_revision: "rev-3", conversation_groups: twoGroups() };
      await act(async () => { await refreshAssistant(); });
      await flush();
      await openMenu("lead-1");
      await choose(t("conversation-groups.move_to_group"));
      const tripBtn2 = menuItem("trip")!;
      act(() => {
        patchAssistant({ settings_revision: "rev-4", pinned_conversations: [{ conversation_id: "lead-1", machine_id: "hub" }] });
        tripBtn2.click();
      });
      await flush();
      expect(writes.filter((w) => (w as { move?: string }).move === "lead-1")).toHaveLength(1);
      expect(groupLinks("trip")).toContain("lead-1");
      writes.length = 0;

      // 3) Stale scope (re-pair / manager round trip) racing with click -> refuse with changed hold, zero writes.
      assistantBody = { ...assistantBody, settings_revision: "rev-5", pinned_conversations: [] };
      await act(async () => { await refreshAssistant(); });
      await flush();
      await openMenu("lead-1");
      await choose(t("conversation-groups.move_to_group"));
      const tripBtn3 = menuItem("trip")!;
      act(() => {
        chooseManager("other");
        chooseManager(null);
        tripBtn3.click();
      });
      await flush();
      expect(writes).toEqual([]);
      expect(document.body.textContent).toContain(t("conversation-groups.hold_changed"));

      // 4) Direction deleted right before click resolves -> refuse cleanly without dirty write.
      assistantBody = { ...assistantBody, settings_revision: "rev-6" };
      await act(async () => { await refreshAssistant(); });
      await flush();
      await openMenu("lead-1");
      await choose(t("conversation-groups.move_to_group"));
      const tripBtn4 = menuItem("trip")!;
      const liveDir = getState().assistant!.conversations.find((c) => c.session_id === "lead-1")!;
      act(() => {
        upsertSession({ ...liveDir, deleted: true });
        tripBtn4.click();
      });
      await flush();
      expect(writes).toEqual([]);
    });

    it("preserves offline snapshot loading hold on an unpinned direction and recovers once live profile loads", async () => {
      setPairedToken("fixture");
      reset();
      writeAssistantSnapshot("", "assistant", assistantBody);
      let releaseRead!: () => void;
      const readGate = new Promise<void>((resolve) => { releaseRead = resolve; });
      const baseFetch = vi.mocked(fetch).getMockImplementation()!;
      vi.mocked(fetch).mockImplementation((url, init) => {
        const path = new URL(String(url), "http://hub.example.com").pathname;
        if (path === "/api/v1/assistant" && (init?.method ?? "GET") === "GET") {
          return readGate.then(() => baseFetch(url, init));
        }
        return baseFetch(url, init);
      });
      const loading = refreshAssistant();
      await showSidebar(undefined, true);

      await openMenu("lead-1");
      expect(menuItem(t("conversation-groups.new_group"))?.disabled).toBe(true);
      expect(menuItem(t("conversation-groups.move_to_group"))?.disabled).toBe(true);
      expect(menuItem(t("conversation-groups.new_group"))?.textContent).toContain(t("conversation-groups.hold_loading"));

      releaseRead();
      await act(async () => { await loading; });
      await flush();

      expect(menuItem(t("conversation-groups.new_group"))?.disabled).toBe(false);
      expect(menuItem(t("conversation-groups.move_to_group"))?.disabled).toBe(false);
      expect(writes).toEqual([]);
    });

    it("keeps group items when direction machine_id normalizes against assistant.machine_id across refreshes", async () => {
      assistantBody.conversations = assistantBody.conversations.map((c) =>
        c.session_id === "lead-1" ? { ...c, machine_id: "" } : c,
      );
      await renderSidebar(undefined, true);
      await openMenu("lead-1");
      expect(menuItem(t("conversation-groups.move_to_group"))?.disabled).toBe(false);

      // Refresh fills canonical machine_id ("hub") and advances settings_revision.
      assistantBody = {
        ...assistantBody,
        settings_revision: "rev-2",
        conversations: assistantBody.conversations.map((c) =>
          c.session_id === "lead-1" ? { ...c, machine_id: "hub" } : c,
        ),
      };
      await act(async () => { await refreshAssistant(); });
      await flush();

      expect(menuItem(t("conversation-groups.move_to_group"))?.disabled).toBe(false);
      await choose(t("conversation-groups.move_to_group"));
      await choose("trip");
      expect(writes.at(-1)).toEqual({ move: "lead-1", group: "trip", expected_conversation_groups: twoGroups() });
      expect(groupLinks("trip")).toContain("lead-1");
    });

    it("hides group items and refuses writes if the open menu target moves to Agents or is deleted via live sessions_delta", async () => {
      await renderSidebar(undefined, true);
      connectSocket();
      await openMenu("c-plain");
      expect(menuItem(t("conversation-groups.new_group"))).toBeTruthy();

      const target = getState().assistant!.conversations.find((c) => c.session_id === "c-plain")!;
      await act(async () => {
        socket.onmessage!(new MessageEvent("message", {
          data: JSON.stringify({ type: "sessions_delta", machine_id: "hub", upsert: [{ ...target, listed_in_agents: true }], remove: [] }),
        }));
        await new Promise((resolve) => requestAnimationFrame(resolve));
      });
      await flush();

      expect(menuItem(t("conversation-groups.new_group"))).toBeUndefined();
      expect(menuItem(t("conversation-groups.move_to_group"))).toBeUndefined();
      expect(writes).toEqual([]);
    });

    it.runIf(!derived)("blocks a racing task-chat menu move or new-group editor when recent_task_chats flips from true to false before React commits", async () => {
      assistantBody = {
        ...assistantBody,
        recent_task_chats: true,
        conversations: [
          ...assistantBody.conversations,
          conv("c-task", "Morning reminder", { origin: "task", tags: ["planning"] }),
        ],
      };
      await renderSidebar(undefined, true);
      expect(groupLinks("planning")).toContain("c-task");

      // 1) Move to group racing with recent_task_chats: true -> false -> blocked with task hold, zero writes.
      await openMenu("c-task");
      await choose(t("conversation-groups.move_to_group"));
      const tripBtn = menuItem("trip")!;
      expect(tripBtn).toBeTruthy();
      assistantBody = { ...assistantBody, recent_task_chats: false, settings_revision: "rev-2" };
      act(() => {
        patchAssistant({ recent_task_chats: false, settings_revision: "rev-2" });
        tripBtn.click();
      });
      await flush();
      expect(writes).toEqual([]);
      expect(document.body.textContent).toContain(t("conversation-groups.hold_task"));
      expect(groupLinks("trip")).not.toContain("c-task");

      // 2) New group… racing with recent_task_chats: true -> false -> editor stays closed with task hold.
      assistantBody = { ...assistantBody, recent_task_chats: true, settings_revision: "rev-3" };
      await act(async () => { await refreshAssistant(); });
      await flush();
      await openMenu("c-task");
      const newBtn = menuItem(t("conversation-groups.new_group"))!;
      expect(newBtn.disabled).toBe(false);
      assistantBody = { ...assistantBody, recent_task_chats: false, settings_revision: "rev-4" };
      act(() => {
        patchAssistant({ recent_task_chats: false, settings_revision: "rev-4" });
        newBtn.click();
      });
      await flush();
      await flush();
      expect(editor("new")).toBeNull();
      expect(writes).toEqual([]);
      expect(document.body.textContent).toContain(t("conversation-groups.hold_task"));

      // 3) Control: when recent_task_chats stays true across a settings_revision bump, moving the task chat succeeds.
      assistantBody = { ...assistantBody, recent_task_chats: true, settings_revision: "rev-5" };
      await act(async () => { await refreshAssistant(); });
      await flush();
      await openMenu("c-task");
      await choose(t("conversation-groups.move_to_group"));
      const tripBtnOk = menuItem("trip")!;
      assistantBody = { ...assistantBody, recent_task_chats: true, settings_revision: "rev-6" };
      act(() => {
        patchAssistant({ settings_revision: "rev-6" });
        tripBtnOk.click();
      });
      await flush();
      expect(writes.at(-1)).toEqual({ move: "c-task", group: "trip", expected_conversation_groups: twoGroups() });
      expect(groupLinks("trip")).toContain("c-task");
    });
  });
});
