// @vitest-environment jsdom
// The pinned Agents a press away (2026-12-02): nothing pinned draws nothing; otherwise "Pinned N" (with the attention
// dot while one needs you) opens a menu of them in pin order, and choosing one opens its chat.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { AgentPins } from "../../lib/pins";
import { sidebarScrollHeld } from "../../lib/sidebar-api";
import type { Session } from "../../lib/types";

const state = vi.hoisted(() => ({ sessions: [] as Session[], pins: { spaces: [], sessions: [] } as AgentPins, botHomeKeys: new Set<string>(), navigate: vi.fn() }));
vi.mock("../../lib/sessions", () => ({ useAgentSessions: () => state.sessions, useFullAgentSessions: vi.fn() }));
vi.mock("./bot-homes", () => ({ useSidebarBotHomes: () => state.botHomeKeys }));
// pins for the chip, and features for useSidebarBotHomes, which the chip calls since #42082 (empty: the Bots list is not paged).
vi.mock("../../lib/store", async (orig) => ({ ...(await orig<typeof import("../../lib/store")>()), useStore: (pick: (s: { pins: AgentPins; features: string[] }) => unknown) => pick({ pins: state.pins, features: [] }) }));
vi.mock("../../lib/router", async (orig) => ({ ...(await orig<typeof import("../../lib/router")>()), navigate: state.navigate }));
const { default: PinnedQuickChip } = await import("./PinnedQuickChip");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const agent = (id: string, title: string, s: Partial<Session> = {}): Session => ({ machine_id: "studio", session_id: id, title, cwd: "/work", status: "idle", state: "idle", updated_at: "2026-12-02T09:00:00Z", ...s });
let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  state.navigate.mockClear();
  state.botHomeKeys = new Set();
  state.sessions = [agent("a", "Fix the login page"), agent("b", "Write the release notes", { status: "blocked", state: "needs_you" }), agent("c", "Not pinned")];
  state.pins = { spaces: [], sessions: ["studio/b", "studio/a"] };
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const chip = () => host.querySelector<HTMLButtonElement>("[data-pinned-quick]");

describe("PinnedQuickChip", () => {
  it("draws nothing without a pinned Agent", () => {
    state.pins = { spaces: [], sessions: [] };
    const onNavigate = vi.fn();
    act(() => root.render(<PinnedQuickChip onNavigate={onNavigate} />));
    expect(chip()).toBeNull();
  });

  it("says how many are pinned, marks one that needs you, and opens them in pin order", () => {
    const onNavigate = vi.fn();
    act(() => root.render(<PinnedQuickChip onNavigate={onNavigate} />));
    expect(chip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 2`);
    expect(chip()!.querySelector("[data-pinned-quick-needs]")).not.toBeNull();
    act(() => chip()!.click());
    const rows = [...document.querySelectorAll('[role="menu"] [role="menuitem"]')];
    expect(rows.map((r) => r.textContent)).toEqual([expect.stringContaining("Write the release notes"), expect.stringContaining("Fix the login page")]);
    act(() => (rows[1] as HTMLElement).click());
    expect(state.navigate).toHaveBeenCalledWith({ name: "session", mid: "studio", sid: "a" });
    expect(onNavigate).toHaveBeenCalledOnce();
    // the list keeps its scroll for this move (no jump up to the Pinned group); another row's move still follows
    expect(sidebarScrollHeld("s:studio/a")).toBe(true);
    expect(sidebarScrollHeld("s:studio/b")).toBe(false);
    expect(sidebarScrollHeld("s:studio/a", Date.now() + 5000)).toBe(false);
  });

  it("marks the one on screen in the sidebar's current-row shade", () => {
    history.replaceState(null, "", "/s/studio/a");
    act(() => root.render(<PinnedQuickChip />));
    act(() => chip()!.click());
    const rows = [...document.querySelectorAll<HTMLElement>('[role="menu"] [role="menuitem"]')];
    expect(rows.map((r) => r.getAttribute("aria-current"))).toEqual([null, "page"]);
    expect(rows[1].className).toContain("bg-hover-2");
    history.replaceState(null, "", "/");
  });

  // #22669: the store's rows are the paged list's, newest first; a pinned Agent quiet for a while is not among them, so
  // the block hands over its complete visible list, and every visible pin is in the menu
  it("lists a pin the paged rows lack from the complete list it is given", () => {
    state.pins = { spaces: [], sessions: ["studio/old", "studio/b", "studio/a"] };
    const complete = [
      agent("old", "Quiet since yesterday", { status: "offline", state: "idle" }),
      agent("b", "Write the release notes", { status: "blocked", state: "needs_you" }),
      agent("a", "Fix the login page"),
    ];
    act(() => root.render(<PinnedQuickChip sessions={complete} />));
    expect(chip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 3`);
    act(() => chip()!.click());
    const rows = [...document.querySelectorAll('[role="menu"] [role="menuitem"]')];
    expect(rows.map((r) => r.textContent)).toEqual([expect.stringContaining("Quiet since yesterday"), expect.stringContaining("Write the release notes"), expect.stringContaining("Fix the login page")]);
  });

  it("does not backfill excluded store rows into count, menu, or attention dot when sessions are provided", () => {
    // Store still holds pinned session "b" (needs_you), e.g. a dispatched or hidden session filtered out by the caller.
    const visible = [agent("a", "Fix the login page")];
    act(() => root.render(<PinnedQuickChip sessions={visible} />));
    expect(chip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 1`);
    expect(chip()!.querySelector("[data-pinned-quick-needs]")).toBeNull();
    act(() => chip()!.click());
    const rows = [...document.querySelectorAll('[role="menu"] [role="menuitem"]')];
    expect(rows.map((r) => r.textContent)).toEqual([expect.stringContaining("Fix the login page")]);
  });

  it("draws nothing when the caller's visible sessions exclude every pinned row", () => {
    act(() => root.render(<PinnedQuickChip sessions={[]} />));
    expect(chip()).toBeNull();
  });

  it("follows view.counted for the attention dot so uncounted needs_you rows do not light it", () => {
    state.sessions = [
      agent("a", "Fix the login page"),
      agent("b", "Write the release notes", {
        status: "blocked",
        state: "needs_you",
        view: { phase: "needs_you", reason: { kind: "cards", n: 1, held: true }, counted: false, rank: 11 },
      }),
    ];
    act(() => root.render(<PinnedQuickChip />));
    expect(chip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 2`);
    expect(chip()!.querySelector("[data-pinned-quick-needs]")).toBeNull();

    state.sessions = [
      agent("a", "Fix the login page"),
      agent("b", "Write the release notes", {
        status: "blocked",
        state: "needs_you",
        view: { phase: "needs_you", reason: { kind: "cards", n: 1 }, counted: true, rank: 10 },
      }),
    ];
    act(() => root.render(<PinnedQuickChip />));
    expect(chip()!.querySelector("[data-pinned-quick-needs]")).not.toBeNull();
  });

  it("omits listed bot Home Chats from count, attention dot, and menu without backfilling store rows", () => {
    const botHome = agent("bot-home", "Bot home chat", {
      status: "blocked",
      state: "needs_you",
      bot: { id: "bot-1", home: true },
    });
    state.pins = { spaces: [], sessions: ["studio/bot-home", "studio/b", "studio/a"] };
    state.botHomeKeys = new Set(["s:studio/bot-home"]);
    // Pass botHome and a (omitting b as excluded by caller); botHome is filtered by omitListedBotHomes and b is not backfilled.
    act(() => root.render(<PinnedQuickChip sessions={[botHome, agent("a", "Fix the login page")]} />));
    expect(chip()!.getAttribute("aria-label")).toBe(`${t("sidebar.pinned_section")} 1`);
    expect(chip()!.querySelector("[data-pinned-quick-needs]")).toBeNull();
    act(() => chip()!.click());
    const rows = [...document.querySelectorAll('[role="menu"] [role="menuitem"]')];
    expect(rows.map((r) => r.textContent)).toEqual([expect.stringContaining("Fix the login page")]);
  });

  it("has no attention dot when none needs you", () => {
    state.sessions = state.sessions.map((s) => ({ ...s, status: "idle", state: "idle" }));
    act(() => root.render(<PinnedQuickChip />));
    expect(chip()!.querySelector("[data-pinned-quick-needs]")).toBeNull();
  });
});
