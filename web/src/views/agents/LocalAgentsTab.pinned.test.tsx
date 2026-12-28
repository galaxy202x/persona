// @vitest-environment jsdom
// Regression tests keeping the pinned quick chip ("📌 N" + attention dot + menu) in sync with
// the visible Pinned section in both LocalAgentsTab (derived sidebar) and SidebarDefault.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { seedAgentsDisplay } from "../../lib/agents-display";
import { writeSidebarDerivedNav } from "../../lib/labs";
import { setLook } from "../../lib/looks";
import { connect, reset } from "../../lib/store";
import * as uiPlacementsClient from "../../lib/ui-placements-client";
import type { Interaction, Session } from "../../lib/types";
import { placedEntries } from "../../test/placed-entries";
import { DEFAULT_SIDEBAR_AGENTS } from "../sidebar-placements";
import { LocalAgentsTab } from "./LocalAgentsTab";
import { Sidebar } from "../shell/navigation/Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof IntersectionObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

class FakeSocket {
  static OPEN = 1;
  static all: FakeSocket[] = [];
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  constructor() { FakeSocket.all.push(this); }
  send() {}
  close() { this.readyState = 3; }
  open() { this.readyState = 1; this.onopen?.(); }
  push(msg: Record<string, unknown>) { this.onmessage?.({ data: JSON.stringify(msg) }); }
}

const json = (body: unknown) => Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));

const makeSession = (id: string, title: string, extra: Partial<Session> = {}): Session => ({
  machine_id: "workstation",
  session_id: id,
  title,
  cwd: "/workspace/app",
  status: "working",
  state: "working",
  updated_at: "2026-12-06T09:00:00Z",
  pane_id: `w1:${id}`,
  ...extra,
});

const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 6; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  setLook("agents_view", "full");
  reset();
  // The pinned chip starts hidden by default (#44011); enable its placement to test count/dot/menu parity.
  vi.spyOn(uiPlacementsClient, "usePublicUIPlacements").mockReturnValue(
    placedEntries({ "core/navigation.sidebar-agents-pinned-chip": "pinned" }),
  );
  seedAgentsDisplay({ show_botmux: true, configured: true, show_filter: false });
  FakeSocket.all = [];
  vi.stubGlobal("WebSocket", FakeSocket);
  history.replaceState(null, "", "/persona");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setLook("agents_view", "full");
  reset();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function seedHub({
  sessions,
  pins,
  interactions = [],
  showBotmux = true,
}: {
  sessions: Session[];
  pins: string[];
  interactions?: Interaction[];
  showBotmux?: boolean;
}) {
  seedAgentsDisplay({ show_botmux: showBotmux, configured: true, show_filter: false });
  vi.stubGlobal("fetch", vi.fn((input: string) => {
    const url = new URL(input, "http://hub.example.com");
    switch (url.pathname) {
      case "/api/v1/machines":
        return json({ machines: [{ id: "workstation", name: "Workstation", online: true }] });
      case "/api/v1/sessions":
        return json({ sessions, has_more: false, remove: [], revision: "r1", total: sessions.length });
      case "/api/v1/pins":
        return json({ spaces: [], sessions: pins });
      case "/api/v1/mutes":
        return json({ spaces: [], sessions: [] });
      case "/api/v1/interactions":
        return json({ interactions });
      case "/api/v1/agents/display-settings":
        return json({ show_botmux: showBotmux, configured: true, show_filter: false });
      case "/api/v1/assistant":
        return json({ machine_id: "workstation", main: "main", name: "Assistant", conversations: [] });
      case "/api/v1/todos":
        return json({ todos: [] });
      default:
        return json({});
    }
  }));
  act(() => {
    connect();
    const sock = FakeSocket.all.at(-1)!;
    sock.open();
    sock.push({ type: "hello", features: [] });
    sock.push({ type: "sessions", machine_id: "workstation", sessions });
  });
  await flush();
}

const pinnedChip = () => host.querySelector<HTMLButtonElement>("[data-pinned-quick]");
const pinnedSection = () => [...host.querySelectorAll<HTMLElement>("[data-sidebar-group]")]
  .find((g) => g.querySelector(":scope > [data-sidebar-group-heading]")?.textContent?.includes(t("sidebar.pinned_section")));
const pinnedSectionLinks = () => [...(pinnedSection()?.querySelectorAll<HTMLAnchorElement>('a[href^="/s/"]') ?? [])]
  .map((a) => a.getAttribute("href"));

const selectAllStatusTab = async () => {
  const allBtn = host.querySelector<HTMLButtonElement>('[data-filter-key="all"]');
  if (allBtn) {
    act(() => allBtn.click());
    await flush();
  }
};

describe("LocalAgentsTab pinned quick chip parity", () => {
  const baseProps = () => ({
    reg: () => () => {},
    hover: () => {},
    activeKey: "",
    go: () => () => {},
    onNewAgent: () => {},
    hubUnreachable: false,
    agentsPlacement: { ...DEFAULT_SIDEBAR_AGENTS, showPinnedChip: true },
  });

  it("excludes dispatched pinned sessions from chip count, attention dot, and menu until includeDispatched is enabled", async () => {
    const localWorking = makeSession("local-work", "Build watcher");
    const localBg = makeSession("local-bg", "Background check", { background_working: true, background_waiting: true });
    const dispatchedNeeds = makeSession("task-needs", "Dispatched review", {
      status: "blocked",
      state: "needs_you",
      pending_interactions: 1,
      started_by_persona: true,
    });
    const dispatchedKeys = new Set(["workstation/task-needs"]);

    await seedHub({
      sessions: [localWorking, localBg, dispatchedNeeds],
      pins: ["workstation/task-needs", "workstation/local-work", "workstation/local-bg"],
    });

    const renderTab = (includeDispatched: boolean) => act(() => root.render(
      <LocalAgentsTab
        {...baseProps()}
        localOnly={{ includeDispatched, onToggleIncludeDispatched: () => {}, dispatchedKeys }}
      />,
    ));

    renderTab(false);
    await flush();
    await selectAllStatusTab();

    expect(pinnedSectionLinks()).toEqual(["/s/workstation/local-work", "/s/workstation/local-bg"]);
    expect(pinnedChip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 2`);
    expect(pinnedChip()!.querySelector("[data-pinned-quick-needs]")).toBeNull();

    act(() => pinnedChip()!.click());
    await flush();
    const localMenuRows = [...document.querySelectorAll('[role="menu"] [role="menuitem"]')].map((r) => r.textContent);
    expect(localMenuRows).toEqual([
      expect.stringContaining("Build watcher"),
      expect.stringContaining("Background check"),
    ]);
    // Close menu before toggling includeDispatched.
    act(() => pinnedChip()!.click());
    await flush();

    renderTab(true);
    await flush();

    expect(pinnedSectionLinks()).toEqual([
      "/s/workstation/task-needs",
      "/s/workstation/local-work",
      "/s/workstation/local-bg",
    ]);
    expect(pinnedChip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 3`);
    expect(pinnedChip()!.querySelector("[data-pinned-quick-needs]")).not.toBeNull();
  });

  it("excludes hidden botmux pinned sessions from chip count, attention dot, and Pinned section", async () => {
    const local = makeSession("local-1", "Local task");
    const botmux = makeSession("botmux-1", "Group bot task", {
      pane_id: "botmux:chat-1",
      status: "blocked",
      state: "needs_you",
      pending_interactions: 1,
    });

    await seedHub({
      sessions: [local, botmux],
      pins: ["workstation/botmux-1", "workstation/local-1"],
      showBotmux: false,
    });

    act(() => root.render(
      <LocalAgentsTab
        {...baseProps()}
        localOnly={{ includeDispatched: false, onToggleIncludeDispatched: () => {}, dispatchedKeys: new Set() }}
      />,
    ));
    await flush();
    await selectAllStatusTab();

    expect(pinnedSectionLinks()).toEqual(["/s/workstation/local-1"]);
    expect(pinnedChip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 1`);
    expect(pinnedChip()!.querySelector("[data-pinned-quick-needs]")).toBeNull();
  });

  it("does not light the pinned attention dot for supervisor-held cards", async () => {
    const held = makeSession("held-1", "Supervised task", {
      status: "blocked",
      state: "needs_you",
      pending_interactions: 1,
    });
    const heldInteraction: Interaction = {
      id: "ix-1",
      machine_id: "workstation",
      session_id: "held-1",
      kind: "permission",
      tool_name: "Bash",
      summary: "Run tests",
      created_at: "2026-12-06T09:00:00Z",
      delegating: true,
    };

    await seedHub({
      sessions: [held],
      pins: ["workstation/held-1"],
      interactions: [heldInteraction],
    });

    act(() => root.render(
      <LocalAgentsTab
        {...baseProps()}
        localOnly={{ includeDispatched: false, onToggleIncludeDispatched: () => {}, dispatchedKeys: new Set() }}
      />,
    ));
    await flush();
    await selectAllStatusTab();

    expect(pinnedSectionLinks()).toEqual(["/s/workstation/held-1"]);
    expect(pinnedChip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 1`);
    expect(pinnedChip()!.querySelector("[data-pinned-quick-needs]")).toBeNull();
  });

  it("keeps offline pinned sessions beyond the 40-item Recent cap in both Pinned section and chip", async () => {
    const live = makeSession("live-1", "Active session");
    const offlineSessions = Array.from({ length: 45 }, (_, i) =>
      makeSession(`off-${i + 1}`, `Offline session ${i + 1}`, {
        status: "offline",
        state: "offline",
        // off-1 is newest; off-45 is oldest (past the 40-item Recent cap)
        updated_at: `2026-11-${String(Math.max(1, 30 - Math.floor(i / 2))).padStart(2, "0")}T${String(23 - (i % 24)).padStart(2, "0")}:00:00Z`,
      }),
    );

    await seedHub({
      sessions: [live, ...offlineSessions],
      pins: ["workstation/live-1", "workstation/off-45"],
    });

    act(() => root.render(
      <LocalAgentsTab
        {...baseProps()}
        localOnly={{ includeDispatched: false, onToggleIncludeDispatched: () => {}, dispatchedKeys: new Set() }}
      />,
    ));
    await flush();
    await selectAllStatusTab();

    expect(pinnedSectionLinks()).toEqual(["/s/workstation/live-1", "/s/workstation/off-45"]);
    expect(pinnedChip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 2`);
  });

  it("keeps SidebarDefault pinned quick chip in sync when botmux sessions are hidden", async () => {
    writeSidebarDerivedNav(false);
    const local = makeSession("local-default", "Local default task");
    const botmux = makeSession("botmux-default", "Hidden bot task", {
      pane_id: "botmux:chat-2",
      status: "blocked",
      state: "needs_you",
      pending_interactions: 1,
    });

    await seedHub({
      sessions: [local, botmux],
      pins: ["workstation/botmux-default", "workstation/local-default"],
      showBotmux: false,
    });

    act(() => root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();

    expect(pinnedSectionLinks()).toEqual(["/s/workstation/local-default"]);
    expect(pinnedChip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 1`);
    expect(pinnedChip()!.querySelector("[data-pinned-quick-needs]")).toBeNull();
  });

  it("excludes dispatched pinned sessions during paged preview and includes page-2 local pins once loaded", async () => {
    const localPage1 = makeSession("local-p1", "Page one local");
    const dispatchedPage1 = makeSession("task-p1", "Page one dispatched", {
      status: "blocked",
      state: "needs_you",
      pending_interactions: 1,
      started_by_persona: true,
    });
    const localPage2 = makeSession("local-p2", "Page two quiet local", {
      status: "offline",
      state: "offline",
      updated_at: "2026-12-01T09:00:00Z",
    });
    let resolveFull!: () => void;
    const fullGate = new Promise<void>((resolve) => { resolveFull = resolve; });

    vi.stubGlobal("fetch", vi.fn(async (input: string) => {
      const url = new URL(input, "http://hub.example.com");
      switch (url.pathname) {
        case "/api/v1/machines":
          return json({ machines: [{ id: "workstation", name: "Workstation", online: true }] });
        case "/api/v1/sessions": {
          if (url.searchParams.get("summary") === "0") {
            await fullGate;
            return json({ sessions: [localPage1, dispatchedPage1, localPage2], has_more: false, remove: [], revision: "r1", total: 3 });
          }
          return json({ sessions: [localPage1, dispatchedPage1], has_more: true, next_cursor: "c2", remove: [], revision: "r1", total: 3 });
        }
        case "/api/v1/pins":
          return json({ spaces: [], sessions: ["workstation/task-p1", "workstation/local-p1", "workstation/local-p2"] });
        case "/api/v1/mutes":
          return json({ spaces: [], sessions: [] });
        case "/api/v1/interactions":
          return json({ interactions: [] });
        case "/api/v1/agents/display-settings":
          return json({ show_botmux: true, configured: true, show_filter: false });
        case "/api/v1/assistant":
          return json({ machine_id: "workstation", main: "main", name: "Assistant", conversations: [] });
        case "/api/v1/todos":
          return json({ todos: [] });
        default:
          return json({});
      }
    }));

    act(() => {
      connect();
      const sock = FakeSocket.all.at(-1)!;
      sock.open();
      sock.push({ type: "hello", features: ["sessions_list", "sessions_lookup"] });
    });
    await flush();

    act(() => root.render(
      <LocalAgentsTab
        {...baseProps()}
        localOnly={{ includeDispatched: false, onToggleIncludeDispatched: () => {}, dispatchedKeys: new Set(["workstation/task-p1"]) }}
      />,
    ));
    await flush();
    await selectAllStatusTab();

    // During loading preview (before full list arrives), only the local page-1 pin is counted; dispatched is never leaked.
    expect(pinnedChip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 1`);
    expect(pinnedChip()!.querySelector("[data-pinned-quick-needs]")).toBeNull();

    // Once the complete list resolves, page-2 local pin joins both the chip and the Pinned section; dispatched stays excluded.
    resolveFull();
    await flush();

    expect(pinnedSectionLinks()).toEqual(["/s/workstation/local-p1", "/s/workstation/local-p2"]);
    expect(pinnedChip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 2`);
    expect(pinnedChip()!.querySelector("[data-pinned-quick-needs]")).toBeNull();
  });

  it("excludes actively snoozed pinned sessions from chip count, attention dot, and Pinned section in both sidebars", async () => {
    const activePin = makeSession("active-pin", "Active pinned task");
    const snoozedNeeds = makeSession("snoozed-pin", "Snoozed pinned task", {
      status: "blocked",
      state: "needs_you",
      pending_interactions: 1,
      snoozed_until: new Date(Date.now() + 60 * 60 * 1000).toISOString(),
    });
    const expiredSnooze = makeSession("expired-snooze", "Expired snooze task", {
      snoozed_until: new Date(Date.now() - 60 * 1000).toISOString(),
    });

    await seedHub({
      sessions: [activePin, snoozedNeeds, expiredSnooze],
      pins: ["workstation/snoozed-pin", "workstation/active-pin", "workstation/expired-snooze"],
    });

    act(() => root.render(
      <LocalAgentsTab
        {...baseProps()}
        localOnly={{ includeDispatched: false, onToggleIncludeDispatched: () => {}, dispatchedKeys: new Set() }}
      />,
    ));
    await flush();
    await selectAllStatusTab();

    expect(pinnedSectionLinks()).toEqual(["/s/workstation/active-pin", "/s/workstation/expired-snooze"]);
    expect(pinnedChip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 2`);
    expect(pinnedChip()!.querySelector("[data-pinned-quick-needs]")).toBeNull();

    act(() => pinnedChip()!.click());
    await flush();
    const menuRows = [...document.querySelectorAll('[role="menu"] [role="menuitem"]')].map((r) => r.textContent);
    expect(menuRows).toEqual([
      expect.stringContaining("Active pinned task"),
      expect.stringContaining("Expired snooze task"),
    ]);
    act(() => pinnedChip()!.click());
    await flush();

    // Verify SidebarDefault matches the exact same snooze exclusion rule.
    writeSidebarDerivedNav(false);
    act(() => root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();

    expect(pinnedSectionLinks()).toEqual(["/s/workstation/active-pin", "/s/workstation/expired-snooze"]);
    expect(pinnedChip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 2`);
    expect(pinnedChip()!.querySelector("[data-pinned-quick-needs]")).toBeNull();
  });

  it("counts only running pinned sessions in both Pinned section and chip when activeOnly look is enabled", async () => {
    const runningPin = makeSession("running-pin", "Running terminal task", {
      pane_id: "w1:running-pin",
      status: "working",
      state: "working",
    });
    const offlinePin = makeSession("offline-pin", "Offline quiet task", {
      pane_id: "w1:offline-pin",
      status: "offline",
      state: "offline",
      updated_at: "2026-12-01T09:00:00Z",
    });
    const interruptedNeeds = makeSession("interrupted-pin", "Interrupted task", {
      pane_id: "w1:interrupted-pin",
      status: "blocked",
      state: "needs_you",
      pending_interactions: 1,
      view: { phase: "needs_you", reason: { kind: "restart_interrupted" }, counted: true, rank: 10 },
    });

    await seedHub({
      sessions: [runningPin, offlinePin, interruptedNeeds],
      pins: ["workstation/interrupted-pin", "workstation/running-pin", "workstation/offline-pin"],
    });

    setLook("agents_view", "active");
    act(() => root.render(
      <LocalAgentsTab
        {...baseProps()}
        localOnly={{ includeDispatched: false, onToggleIncludeDispatched: () => {}, dispatchedKeys: new Set() }}
      />,
    ));
    await flush();
    await selectAllStatusTab();

    expect(pinnedSectionLinks()).toEqual(["/s/workstation/running-pin"]);
    expect(pinnedChip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 1`);
    expect(pinnedChip()!.querySelector("[data-pinned-quick-needs]")).toBeNull();

    // Verify SidebarDefault applies the same activeOnly scoping.
    writeSidebarDerivedNav(false);
    act(() => root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();

    expect(pinnedSectionLinks()).toEqual(["/s/workstation/running-pin"]);
    expect(pinnedChip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 1`);
    expect(pinnedChip()!.querySelector("[data-pinned-quick-needs]")).toBeNull();

    // Restoring full look brings offline and interrupted pins back to both Pinned section and chip.
    act(() => setLook("agents_view", "full"));
    await flush();

    expect(pinnedSectionLinks()).toEqual([
      "/s/workstation/interrupted-pin",
      "/s/workstation/running-pin",
      "/s/workstation/offline-pin",
    ]);
    expect(pinnedChip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 3`);
    expect(pinnedChip()!.querySelector("[data-pinned-quick-needs]")).not.toBeNull();
  });
});
