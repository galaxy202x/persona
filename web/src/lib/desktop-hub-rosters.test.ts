// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DesktopHubRosterReport } from "../../../spec/desktop-bridge";
import type { ManagerList } from "./managers";
import type { Interaction, Session } from "./types";

const runtimeMocks = vi.hoisted(() => ({
  roster: null as ManagerList | null,
  shown: "assistant",
  hubName: "",
  interactions: [] as Interaction[],
  sessions: [] as Session[],
  chooseManager: vi.fn(),
  switchAssistant: vi.fn(),
  navigate: vi.fn(),
  refreshReadiness: vi.fn(() => Promise.resolve()),
  directoryVisibleCards: vi.fn((cards: Interaction[]) => cards.filter((ix) => !ix.mirror_of)),
}));

vi.mock("./managers", async (orig) => ({
  ...(await orig<typeof import("./managers")>()),
  useRoster: () => runtimeMocks.roster,
}));
vi.mock("./manager-choice", async (orig) => ({
  ...(await orig<typeof import("./manager-choice")>()),
  shownManager: () => runtimeMocks.shown,
  useShownManager: () => runtimeMocks.shown,
  chooseManager: runtimeMocks.chooseManager,
}));
vi.mock("./manager-attention", async (orig) => ({
  ...(await orig<typeof import("./manager-attention")>()),
  useManagerBadges: () => ({}),
}));
vi.mock("./sessions", () => ({
  directoryVisibleCards: runtimeMocks.directoryVisibleCards,
  useAgentSessions: () => runtimeMocks.sessions,
  useCounts: () => ({ badge: 0 }),
}));
vi.mock("./store", () => ({
  useStore: <T,>(select: (s: {
    interactions: Interaction[];
    mutes: { spaces: string[]; sessions: string[] };
    machines: [];
    conn: "open";
    link: "ready";
    hubName: string;
  }) => T) => select({
    interactions: runtimeMocks.interactions,
    mutes: { spaces: [], sessions: [] },
    machines: [],
    conn: "open",
    link: "ready",
    hubName: runtimeMocks.hubName,
  }),
}));
vi.mock("./readiness", () => ({ refreshReadiness: runtimeMocks.refreshReadiness }));
vi.mock("./router", async (orig) => ({
  ...(await orig<typeof import("./router")>()),
  navigate: runtimeMocks.navigate,
  useRoute: () => ({ name: "persona" as const, sid: "conv-1" }),
}));
vi.mock("../views/AssistantSwitcher", () => ({ switchAssistant: runtimeMocks.switchAssistant }));

import { normalizedHubURL, rosterForHub } from "./desktop-hub-rosters";
import { DesktopMultiHubRuntime } from "./desktop-multi-hub-runtime";

const makeRoster = (names: string[]): ManagerList => ({
  default: "assistant",
  managers: names.map((name, i) => ({
    id: i === 0 ? "assistant" : `m-${i}`,
    name,
    builtin: i === 0,
    online: true,
    machines: 1,
    online_machines: 1,
    inbox_needs_you: 0,
  })),
});

describe("desktop Hub roster address matching", () => {
  it("normalizes trailing slashes and matches a verified route alias", () => {
    expect(normalizedHubURL("https://hub.example/team///")).toBe("https://hub.example/team");
    const roster = {
      url: "https://primary.example/",
      aliases: ["https://member.example/team///"],
      label: "Team Hub",
      phase: "online" as const,
      hasRoster: true,
      assistants: [],
      totalBadge: 0,
    };
    expect(rosterForHub("https://member.example/team/", [roster])).toBe(roster);
    expect(rosterForHub("https://elsewhere.example", [roster])).toBeUndefined();
  });
});

describe("DesktopMultiHubRuntime", () => {
  let root: Root;

  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    runtimeMocks.roster = makeRoster(["Assistant", "Work"]);
    runtimeMocks.shown = "assistant";
    runtimeMocks.hubName = "Studio Hub";
    runtimeMocks.interactions = [];
    runtimeMocks.sessions = [];
    runtimeMocks.chooseManager.mockReset();
    runtimeMocks.switchAssistant.mockReset();
    runtimeMocks.navigate.mockReset();
    runtimeMocks.refreshReadiness.mockClear();
    runtimeMocks.directoryVisibleCards.mockClear();
    root = createRoot(document.createElement("div"));
  });

  afterEach(() => {
    act(() => root.unmount());
    vi.unstubAllGlobals();
  });

  it("reports hubName, ignores selecting the current assistant, and does not re-subscribe on roster updates", () => {
    const reports: DesktopHubRosterReport[] = [];
    let selectHandler: ((managerId: string) => void) | undefined;
    const unsubscribe = vi.fn();
    const onSelectManager = vi.fn((cb: (managerId: string) => void) => {
      selectHandler = cb;
      return unsubscribe;
    });
    vi.stubGlobal("window", Object.assign(window, {
      personaDesktop: {
        setHubRoster: (report: DesktopHubRosterReport) => reports.push(report),
        onSelectManager,
        syncKnownHubs: vi.fn(),
      },
    }));

    act(() => root.render(createElement(DesktopMultiHubRuntime, { route: { name: "persona", sid: "conv-1" } })));
    expect(reports.at(-1)?.hubName).toBe("Studio Hub");
    expect(onSelectManager).toHaveBeenCalledTimes(1);

    // Selecting the already active assistant must be a no-op (no switchAssistant/navigate/toast).
    act(() => selectHandler?.("assistant"));
    expect(runtimeMocks.switchAssistant).not.toHaveBeenCalled();
    expect(runtimeMocks.chooseManager).not.toHaveBeenCalled();
    expect(runtimeMocks.navigate).not.toHaveBeenCalled();

    // Updating the roster must NOT re-register onSelectManager, yet must deliver the latest manager record.
    runtimeMocks.roster = makeRoster(["Assistant", "Work Renamed"]);
    act(() => root.render(createElement(DesktopMultiHubRuntime, { route: { name: "persona", sid: "conv-1" } })));
    expect(onSelectManager).toHaveBeenCalledTimes(1);
    expect(unsubscribe).not.toHaveBeenCalled();

    act(() => selectHandler?.("m-1"));
    expect(runtimeMocks.switchAssistant).toHaveBeenCalledTimes(1);
    expect(runtimeMocks.switchAssistant).toHaveBeenCalledWith(
      expect.objectContaining({ id: "m-1", name: "Work Renamed" }),
      { name: "persona", sid: "conv-1" },
    );
  });

  it("filters interactions through directoryVisibleCards in the single-assistant branch", () => {
    const reports: DesktopHubRosterReport[] = [];
    runtimeMocks.roster = makeRoster(["Assistant"]);
    runtimeMocks.sessions = [{
      machine_id: "m1",
      session_id: "s1",
      title: "Chat",
      cwd: "/",
      status: "idle",
      state: "idle",
      assistant: true,
    } as Session];
    runtimeMocks.interactions = [
      { id: "ix-mirror", machine_id: "m1", session_id: "s1", mirror_of: "ix-real" } as Interaction,
    ];
    vi.stubGlobal("window", Object.assign(window, {
      personaDesktop: {
        setHubRoster: (report: DesktopHubRosterReport) => reports.push(report),
      },
    }));

    act(() => root.render(createElement(DesktopMultiHubRuntime)));
    expect(runtimeMocks.directoryVisibleCards).toHaveBeenCalled();
    expect(reports.at(-1)?.totalBadge).toBe(0);
    expect(reports.at(-1)?.assistants[0]?.badge).toBe(0);
  });
});
