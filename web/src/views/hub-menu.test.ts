// @vitest-environment jsdom
import { act, createElement, type ComponentType } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { switchURL, type SavedHub } from "../lib/hubs";
import { goToHub, hubMenuItems, useHubBadges } from "./hub-menu";

const mocks = vi.hoisted(() => ({ toast: vi.fn() }));
vi.mock("../ui/atoms", () => ({ toast: mocks.toast }));

const hub: SavedHub = { url: "https://hub.example.com/team", label: "Other server" };
const current: SavedHub = { url: "https://current.example.com" };
const hubs = [current, hub];
const targetUrl = "https://hub.example.com/team/#hubs=saved";
const fallback = () => t("lib-api.hub_unavailable", { detail: t("hubs.switch") });

function desktop(switchHub: ReturnType<typeof vi.fn>) {
  vi.stubGlobal("personaDesktop", { switchHub });
}

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  mocks.toast.mockReset();
  vi.stubGlobal("personaDesktop", undefined);
  vi.stubGlobal("location", { href: current.url });
  localStorage.clear();
});
afterEach(() => vi.unstubAllGlobals());

describe("goToHub", () => {
  it("prefers custom navigation to the desktop bridge and preserves its promise", async () => {
    const switchHub = vi.fn();
    desktop(switchHub);
    const result = Promise.resolve("custom navigation");
    const navigateTo = vi.fn(() => result);
    const buildSwitchURL = vi.fn(() => targetUrl);
    expect(goToHub(hub, { hubs: () => hubs, buildSwitchURL, navigateTo })).toBe(result);
    await result;
    expect(buildSwitchURL).toHaveBeenCalledWith(hub.url, hubs);
    expect(navigateTo).toHaveBeenCalledWith(targetUrl, hub);
    expect(switchHub).not.toHaveBeenCalled();
    expect(location.href).toBe(current.url);
  });

  it.each([{ ok: true }, { ok: false, cancelled: true }])("resolves desktop success or cancellation: %j", async (result) => {
    const switchHub = vi.fn().mockResolvedValue(result);
    desktop(switchHub);
    await expect(goToHub(hub, { hubs })).resolves.toBeUndefined();
    expect(switchHub).toHaveBeenCalledWith(switchURL(hub.url, hubs));
    expect(location.href).toBe(current.url);
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it.each([undefined, "", "   ", "Could not open the server"])("rejects desktop failure with an explanation: %j", async (error) => {
    desktop(vi.fn().mockResolvedValue({ ok: false, error }));
    await expect(goToHub(hub, { hubs })).rejects.toThrow(error?.trim() || fallback());
    expect(location.href).toBe(current.url);
  });

  it("propagates bridge rejection", async () => {
    const error = new Error("Bridge disconnected");
    desktop(vi.fn().mockRejectedValue(error));
    await expect(goToHub(hub, { hubs })).rejects.toBe(error);
    expect(location.href).toBe(current.url);
  });

  it.each([undefined, {}])("keeps browser and older desktop navigation: %j", (bridge) => {
    vi.stubGlobal("personaDesktop", bridge);
    localStorage.setItem("persona.hubs", JSON.stringify(hubs));
    const expected = switchURL(hub.url, hubs);
    expect(goToHub(hub)).toBeUndefined();
    expect(location.href).toBe(expected);
  });
});


describe("hubMenuItems", () => {
  it("preserves menu rows and handles a synchronous custom switch", async () => {
    const onSwitch = vi.fn();
    const items = hubMenuItems(hubs, { current: () => current.url, onSwitch });
    expect(items).toHaveLength(1);
    expect(items[0]).toMatchObject({ key: `hub:${hub.url}`, label: hub.label, hint: t("hubs.switch"), divider: true });
    await items[0].onSelect?.();
    expect(onSwitch).toHaveBeenCalledWith(hub);
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it.each([false, true])("consumes custom switch failures, synchronous: %j", async (sync) => {
    const error = new Error("Could not switch servers");
    const onSwitch = () => { if (sync) throw error; return Promise.reject(error); };
    await expect(hubMenuItems(hubs, { current: current.url, onSwitch })[0].onSelect?.()).resolves.toBeUndefined();
    expect(mocks.toast).toHaveBeenCalledWith(error.message, "error");
  });

  it("consumes default desktop failure and shows a localized fallback", async () => {
    desktop(vi.fn().mockResolvedValue({ ok: false }));
    await expect(hubMenuItems(hubs, { current: current.url, hubs })[0].onSelect?.()).resolves.toBeUndefined();
    expect(mocks.toast).toHaveBeenCalledWith(fallback(), "error");
  });

  it.each([{ ok: true }, { ok: false, cancelled: true }])("keeps desktop success and cancellation silent: %j", async (result) => {
    desktop(vi.fn().mockResolvedValue(result));
    await hubMenuItems(hubs, { current: current.url, hubs })[0].onSelect?.();
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("consumes custom navigation rejection", async () => {
    const navigateTo = vi.fn().mockRejectedValue(new Error("Navigation failed"));
    await hubMenuItems(hubs, { current: current.url, hubs, navigateTo })[0].onSelect?.();
    expect(mocks.toast).toHaveBeenCalledWith("Navigation failed", "error");
  });

  it("adds only positive normalized hub badge counts", () => {
    const rows = hubMenuItems(hubs, { current: current.url, badges: { [hub.url]: 4, [current.url]: 9, invalid: 0 } });
    expect(rows[0]).toMatchObject({ badge: 4, hint: t("hubs.switch") });
    expect(hubMenuItems(hubs, { current: current.url, badges: { [hub.url]: 0 } })[0]).not.toHaveProperty("badge");
  });
});

function renderProbe(Probe: ComponentType) {
  const root = createRoot(document.createElement("div"));
  act(() => root.render(createElement(Probe)));
  return root;
}

describe("useHubBadges", () => {
  it("shares the empty snapshot with browsers and shells missing the subscription", () => {
    const read = vi.fn(() => ({ [hub.url]: 4 }));
    const seen: unknown[] = [];
    const mount = (bridge?: { hubBadges: typeof read }) => {
      function Probe() {
        seen.push(useHubBadges({ bridge }));
        return null;
      }
      const root = renderProbe(Probe);
      act(() => root.unmount());
    };
    mount();
    mount({ hubBadges: read });
    expect(seen[0]).toEqual({});
    expect(seen[0]).toBe(seen[1]);
    expect(read).not.toHaveBeenCalled();
  });

  it("sanitizes updates, skips equivalent renders and unsubscribes", () => {
    type Badges = Readonly<Record<string, number>>;
    let publish: (badges: Badges) => void = () => {};
    const unsubscribe = vi.fn();
    const bridge = {
      hubBadges: () => ({ [hub.url + "/"]: 2, zero: 0, fractional: 1.5, unsafe: Number.MAX_SAFE_INTEGER + 1 }),
      onHubBadgesChange: (callback: typeof publish) => {
        publish = callback;
        return unsubscribe;
      },
    };
    const render = vi.fn(() => useHubBadges({ bridge }));
    function Probe() {
      render();
      return null;
    }
    const root = renderProbe(Probe);
    expect(render).toHaveLastReturnedWith({ [hub.url]: 2 });
    act(() => publish({ [hub.url]: 2 }));
    expect(render).toHaveBeenCalledTimes(1);
    act(() => publish({ [hub.url]: 5 }));
    expect(render).toHaveLastReturnedWith({ [hub.url]: 5 });
    act(() => publish({}));
    expect(render).toHaveLastReturnedWith({});
    act(() => root.unmount());
    expect(unsubscribe).toHaveBeenCalledOnce();
  });
});
