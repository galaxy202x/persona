// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

let badges: Record<string, number> = {};
vi.mock("../lib/manager-attention", () => ({ useManagerBadges: () => badges }));
import { t } from "../i18n";
import { resetRoster, setRoster } from "../lib/managers";
import { AssistantSwitcher, ManagerBadgesCollector } from "./AssistantSwitcher";

describe("ManagerBadgesCollector", () => {
  let host: HTMLDivElement;
  let root: Root;
  beforeEach(() => {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    badges = {};
  });
  afterEach(() => {
    act(() => root.unmount());
    host.remove();
  });

  it("publishes a real change, not another reference to the same counts", async () => {
    const onChange = vi.fn();
    badges = { other: 2 };
    await act(async () => root.render(<ManagerBadgesCollector onChange={onChange} />));
    expect(onChange).toHaveBeenCalledTimes(1);
    badges = { other: 2 };
    await act(async () => root.render(<ManagerBadgesCollector onChange={onChange} />));
    expect(onChange).toHaveBeenCalledTimes(1);
    badges = { other: 3 };
    await act(async () => root.render(<ManagerBadgesCollector onChange={onChange} />));
    expect(onChange).toHaveBeenCalledTimes(2);
    expect(onChange).toHaveBeenLastCalledWith({ other: 3 });
  });
});

describe("AssistantSwitcher Hub badges", () => {
  it.each(["desktop", "single Hub", "browser"])("shows cross-Hub waiting only with a supported multi-Hub shell (%s)", async (mode) => {
    const host = document.body.appendChild(document.createElement("div"));
    const root = createRoot(host);
    const other = "https://other.example";
    let publish: (badges: Readonly<Record<string, number>>) => void = () => {};
    const subscribe = vi.fn((callback: typeof publish) => {
      publish = callback;
      return () => {};
    });
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    vi.stubGlobal("personaDesktop", mode === "browser" ? undefined : {
      hubBadges: () => ({ [other]: 4 }),
      onHubBadgesChange: subscribe,
    });
    localStorage.setItem("persona.hubs", JSON.stringify([
      { url: location.origin, name: "Current" },
      ...(mode === "single Hub" ? [] : [{ url: other, name: "Other Hub" }]),
    ]));
    try {
      act(() => setRoster({ default: "assistant", managers: [{ id: "assistant", name: "Personal", online: true }] }));
      await act(async () => root.render(<AssistantSwitcher phase="online" online={1} total={1} route={{ name: "persona" }} />));
      const head = host.querySelector<HTMLButtonElement>("[data-assistant-switcher]")!;
      expect(Boolean(head.querySelector("[data-avatar-waiting]"))).toBe(mode === "desktop");
      expect(head.getAttribute("aria-label")).toBe(t(mode === "desktop" ? "sidebar.switcher_label_waiting" : "sidebar.switcher_label", { name: "Personal" }));
      if (mode !== "desktop") expect(subscribe).not.toHaveBeenCalled();
      await act(async () => {
        head.focus();
        await vi.dynamicImportSettled();
      });
      await act(async () => head.click());
      await vi.waitFor(() => expect(document.querySelector('[role="menu"]')).not.toBeNull());
      const row = () => [...document.querySelectorAll('[role="menuitem"]')].find(item => item.textContent?.includes("Other Hub"));
      expect(row()?.querySelector("[data-menu-badge]")?.textContent).toBe(mode === "desktop" ? "4" : undefined);
      if (mode === "desktop") {
        act(() => publish({}));
        expect(head.querySelector("[data-avatar-waiting]")).toBeNull();
        expect(row()?.querySelector("[data-menu-badge]")).toBeNull();
      }
    } finally {
      act(() => root.unmount());
      host.remove();
      resetRoster();
      localStorage.removeItem("persona.hubs");
      vi.unstubAllGlobals();
    }
  });
});
