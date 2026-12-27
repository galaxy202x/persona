// @vitest-environment jsdom
// Verifies the compacted inline runtime status for the main chat and direction chats:
// - Main chat and direction runtime badges share the same accessible inline button inside the header title row
//   with polite live status semantics, portal tooltip, and true Escape dismissal even while focused.
// - Header stays memoized when only transcript streaming updates occur (no recreated JSX runtime prop).
// - PersistentAssistantStatus only renders beneath the header when a section or rotation notice exists.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { openFirstScreenGate } from "../../lib/first-screen-gate";
import type { Item, Session } from "../../lib/types";
import { PersistentAssistantStatus } from "../assistant/MainRuntimeSlot";
import { key as workspaceKey, listeners as workspaceListeners } from "../../lib/project-workspace";

const media = vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({
    media: query,
    matches: /pointer: *fine|hover: *hover/.test(query),
    addEventListener() {},
    removeEventListener() {},
  });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
  return {};
});
void media;

const apiMock = vi.hoisted(() => vi.fn(async (path: string) => {
  if (path.startsWith("/assistant?view=main-runtime")) return { session_id: "main-1", state: "running" };
  if (path.startsWith("/overview/outline")) return { group_by: "direction", view: "all", sections: [], counts: { all: 0 } };
  return {};
}));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: apiMock,
}));

const headerProbe = vi.hoisted(() => ({ renders: 0 }));
vi.mock("../shell/chat/ChatHeaderActions", async (orig) => {
  const mod = await orig<typeof import("../shell/chat/ChatHeaderActions")>();
  return {
    ...mod,
    ChatHeaderActions: (props: Parameters<typeof mod.ChatHeaderActions>[0]) => {
      headerProbe.renders += 1;
      return mod.ChatHeaderActions(props);
    },
  };
});

const transcriptState = vi.hoisted(() => ({
  items: [] as Item[],
  loading: false,
  error: "",
  hasMore: false,
  streaming: "",
  loadingEarlier: false,
}));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcriptState }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaDot: () => null }));

const { ChatView } = await import("../shell/chat/ChatView");
const { getState, reset, upsertSession } = await import("../../lib/store");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 6; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
  }
};

const setWorkspaceTrial = async (on: boolean | null) => {
  await act(async () => {
    if (on === null) localStorage.removeItem(workspaceKey);
    else localStorage.setItem(workspaceKey, on ? "1" : "0");
    workspaceListeners.forEach((listener) => listener());
  });
};

const mainSession: Session = {
  machine_id: "hub",
  session_id: "main-1",
  manager: "assistant",
  title: "Assistant",
  cwd: "",
  status: "idle",
  state: "idle",
  assistant: true,
  agent: "claude",
  capabilities: { read: true, send: true, rename: true },
};

const directionSession: Session = {
  machine_id: "hub",
  session_id: "dir-1",
  manager: "assistant",
  title: "Persona UI",
  cwd: "",
  status: "working",
  state: "working",
  assistant: true,
  agent: "claude",
  capabilities: { read: true, send: true, rename: true },
};

const noop = () => {};

beforeAll(async () => {
  await initI18n("en");
});

beforeEach(() => {
  reset();
  localStorage.clear();
  apiMock.mockClear();
  headerProbe.renders = 0;
  transcriptState.items = [];
  transcriptState.streaming = "";
  openFirstScreenGate();
  Object.assign(getState(), {
    conn: "online",
    loaded: true,
    machines: [{ id: "hub", name: "Hub", online: true }],
    assistant: {
      machine_id: "hub",
      main: "main-1",
      leaders: ["dir-1"],
      conversations: [mainSession, directionSession],
    },
  });
  upsertSession(mainSession);
  upsertSession(directionSession);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
});

describe("ChatView inline runtime status", () => {
  it("renders the main chat runtime button inline inside the header title row, hides tooltip on Escape while focused, and keeps Header memoized across transcript updates", async () => {
    await act(async () => {
      root.render(<ChatView mid="hub" sid="main-1" assistant onToggleSidebar={noop} />);
    });
    await flush();

    const header = host.querySelector<HTMLElement>("[data-chat-header]");
    expect(header).not.toBeNull();
    const titleRow = header!.querySelector("[data-chat-title-row]");
    const status = titleRow?.querySelector<HTMLElement>('[role="status"][aria-live="polite"]');
    const runtime = status?.querySelector<HTMLButtonElement>("button[data-main-runtime]");
    expect(runtime).not.toBeNull();
    expect(runtime?.getAttribute("aria-label")).toBe(`${t("main-runtime.main")} · ${t("main-runtime.running")}`);
    // Runtime status lives only inside the header, never as a second row beneath it.
    expect(host.querySelectorAll("[data-main-runtime]")).toHaveLength(1);
    expect(document.querySelector("[data-main-runtime-tooltip]")).toBeNull();

    // Focus opens tooltip; Escape hides it visually while focus stays on the button.
    await act(async () => { runtime!.focus(); });
    expect(document.activeElement).toBe(runtime);
    expect(document.querySelector("[data-main-runtime-tooltip]")?.textContent).toBe(runtime?.getAttribute("aria-label"));
    await act(async () => { runtime!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
    expect(document.activeElement).toBe(runtime);
    expect(runtime?.getAttribute("aria-expanded")).toBe("false");
    expect(document.querySelector("[data-main-runtime-tooltip]")).toBeNull();

    // Click re-opens and Escape closes again.
    await act(async () => { runtime!.click(); });
    expect(runtime?.getAttribute("aria-expanded")).toBe("true");
    expect(document.querySelector("[data-main-runtime-tooltip]")).not.toBeNull();
    await act(async () => { runtime!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
    expect(runtime?.getAttribute("aria-expanded")).toBe("false");
    expect(document.querySelector("[data-main-runtime-tooltip]")).toBeNull();

    // Transcript-only streaming updates must not break Header's React.memo.
    transcriptState.streaming = "Hello";
    await act(async () => {
      root.render(<ChatView mid="hub" sid="main-1" assistant onToggleSidebar={noop} />);
    });
    const settledHeaderRenders = headerProbe.renders;
    for (const chunk of ["Hello world", "Hello world!", "Hello world!!"]) {
      transcriptState.streaming = chunk;
      await act(async () => {
        root.render(<ChatView mid="hub" sid="main-1" assistant onToggleSidebar={noop} />);
      });
    }
    expect(headerProbe.renders).toBe(settledHeaderRenders);
  });

  it("renders a direction's live runtime with the same accessible inline button, no extra status bar underneath, no main-runtime fetch, and memo-stable Header", async () => {
    await act(async () => {
      root.render(<ChatView mid="hub" sid="dir-1" assistant onToggleSidebar={noop} />);
    });
    await flush();

    const header = host.querySelector<HTMLElement>("[data-chat-header]");
    expect(header).not.toBeNull();
    const status = header!.querySelector<HTMLElement>('[data-chat-title-row] [role="status"][aria-live="polite"]');
    const runtime = status?.querySelector<HTMLButtonElement>("button[data-main-runtime]");
    expect(runtime).not.toBeNull();
    const expected = t("main-runtime.direction_state", { state: t("lib-state-labels.working") });
    expect(runtime?.getAttribute("aria-label")).toBe(expected);
    expect(host.querySelectorAll("[data-main-runtime]")).toHaveLength(1);
    // No role="status" banner remains beneath the header.
    const outsideStatuses = [...host.querySelectorAll('[role="status"]')].filter((el) => !header!.contains(el));
    expect(outsideStatuses).toHaveLength(0);
    expect(apiMock.mock.calls.some(([p]) => String(p).includes("view=main-runtime"))).toBe(false);

    // Accessible click + Escape dismiss works identically to the main chat badge.
    await act(async () => { runtime!.click(); });
    expect(runtime?.getAttribute("aria-expanded")).toBe("true");
    expect(document.querySelector("[data-main-runtime-tooltip]")?.textContent).toBe(expected);
    await act(async () => { runtime!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
    expect(runtime?.getAttribute("aria-expanded")).toBe("false");
    expect(document.querySelector("[data-main-runtime-tooltip]")).toBeNull();

    // Transcript-only updates must not re-render Header for direction chats either.
    const settledHeaderRenders = headerProbe.renders;
    for (const chunk of ["Step 1", "Step 1 -> Step 2"]) {
      transcriptState.streaming = chunk;
      await act(async () => {
        root.render(<ChatView mid="hub" sid="dir-1" assistant onToggleSidebar={noop} />);
      });
    }
    expect(headerProbe.renders).toBe(settledHeaderRenders);
  });

  it("omits the PersistentAssistantStatus banner underneath the header unless a section or rotation notice exists", async () => {
    const slot = document.createElement("span");
    document.body.append(slot);
    try {
      await act(async () => {
        root.render(<PersistentAssistantStatus sid="dir-1" direction={directionSession} showRuntime runtimePortal={slot} />);
      });
      await flush();
      expect(host.innerHTML).toBe("");
      expect(slot.querySelector("button[data-main-runtime]")).not.toBeNull();

      await act(async () => {
        root.render(<PersistentAssistantStatus sid="dir-1" direction={directionSession} showRuntime runtimePortal={slot} section={2} />);
      });
      await flush();
      expect(host.querySelector('[role="status"]')?.textContent).toContain(t("assistant-assistantchat.fresh_section_notice", { number: 2 }));
      expect(host.querySelector("[data-main-runtime]")).toBeNull();
      expect(slot.querySelector("button[data-main-runtime]")).not.toBeNull();
    } finally {
      slot.remove();
    }
  });

  it("swaps the idle direction pill for a neutral title icon only while the project workspace trial is on", async () => {
    const slot = document.createElement("span");
    document.body.append(slot);
    const idle: Session = { ...directionSession, status: "idle", state: "idle" };
    try {
      // Default off: the idle summary pill stays.
      await act(async () => {
        root.render(<PersistentAssistantStatus sid="dir-1" direction={idle} showRuntime runtimePortal={slot} />);
      });
      await flush();
      expect(slot.querySelector("[data-direction-idle-icon]")).toBeNull();
      expect(slot.querySelector("button[data-main-runtime]")).not.toBeNull();

      await setWorkspaceTrial(true);
      await act(async () => {
        root.render(<PersistentAssistantStatus sid="dir-1" direction={idle} showRuntime runtimePortal={slot} />);
      });
      await flush();
      const icon = slot.querySelector("[data-direction-idle-icon]");
      expect(icon).not.toBeNull();
      expect(icon?.getAttribute("aria-label")).toBe(t("sidebar.direction_badge"));
      expect(slot.querySelector("button[data-main-runtime]")).toBeNull();

      const stopped: Session = { ...directionSession, state: "offline", view: undefined };
      await act(async () => {
        root.render(<PersistentAssistantStatus sid="dir-1" direction={stopped} showRuntime runtimePortal={slot} />);
      });
      await flush();
      expect(slot.querySelector("[data-direction-idle-icon]")?.getAttribute("title")).toContain(t("lib-state-labels.offline"));
      expect(slot.querySelector("button[data-main-runtime]")).toBeNull();

      // Working and other live states keep the status pill.
      await act(async () => {
        root.render(<PersistentAssistantStatus sid="dir-1" direction={directionSession} showRuntime runtimePortal={slot} />);
      });
      await flush();
      expect(slot.querySelector("[data-direction-idle-icon]")).toBeNull();
      expect(slot.querySelector("button[data-main-runtime]")).not.toBeNull();

      await setWorkspaceTrial(false);
      await act(async () => {
        root.render(<PersistentAssistantStatus sid="dir-1" direction={idle} showRuntime runtimePortal={slot} />);
      });
      await flush();
      expect(slot.querySelector("[data-direction-idle-icon]")).toBeNull();
      expect(slot.querySelector("button[data-main-runtime]")).not.toBeNull();
    } finally {
      await setWorkspaceTrial(null);
      slot.remove();
    }
  });
});
