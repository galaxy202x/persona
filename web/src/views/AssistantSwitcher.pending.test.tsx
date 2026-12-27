// @vitest-environment jsdom
// A separate registry: this suite holds AssistantSwitcherMenu's first chunk back, then checks every entry before release.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { NARROW_QUERY } from "../ui/overlay";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const gate = vi.hoisted(() => ({ release: () => {} }));
vi.mock("./AssistantSwitcherMenu", async (load) => {
  await new Promise<void>((resolve) => { gate.release = resolve; });
  return load();
});
const hub = vi.hoisted(() => ({ calls: [] as { path: string; method: string }[], roster: null as unknown }));
vi.mock("../lib/api", async (orig) => ({
  ...(await orig<typeof import("../lib/api")>()),
  api: (path: string, init?: { method?: string }) => {
    const method = init?.method ?? "GET";
    hub.calls.push({ path, method });
    if (path === "/managers" && method === "POST") return Promise.resolve({ manager: { id: "m-new", name: "New", online: false, installing: soon(10) }, code: "mi_new", expires_at: soon(10) });
    if (path === "/managers/install/code") return Promise.resolve({ code: "mi_again", expires_at: soon(10) });
    if (path === "/managers" && method === "GET") return Promise.resolve(hub.roster);
    return Promise.resolve({});
  },
}));
vi.mock("../ui/atoms", async (original) => ({ ...(await original<typeof import("../ui/atoms")>()), toast: () => {} }));

import { chooseManager, resetManagerChoice, shownManager } from "../lib/manager-choice";
import { resetRoster, setRoster, type ManagerList } from "../lib/managers";
import { reset } from "../lib/store";
import { overlayDepth } from "../lib/back-close";
import { AssistantSwitcher, AssistantSwitchButton } from "./AssistantSwitcher";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
function soon(min: number) {
  return new Date(Date.now() + min * 60_000).toISOString();
}
const ROSTER: ManagerList = {
  default: "assistant",
  managers: [
    { id: "assistant", name: "Personal", online: true, default: true, builtin: true },
    { id: "work", name: "Work", online: true },
    { id: "install", name: "Installing", online: false, installing: soon(7) },
  ],
};
let host: HTMLDivElement;
let root: Root;
let narrow = false;
type MediaListener = (event: MediaQueryListEvent) => void;
const mediaListeners = new Set<MediaListener>();
const setNarrow = (next: boolean) => {
  narrow = next;
  mediaListeners.forEach((listener) => listener({} as MediaQueryListEvent));
};
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
const head = () => host.querySelector<HTMLButtonElement>("[data-assistant-switcher]")!;
const expanded = () => head().getAttribute("aria-expanded");
const open = async (button: HTMLElement = head()) => {
  button.focus(); // HTMLElement.click() does not focus in jsdom; a real pointer click does.
  await act(async () => button.click());
  await flush();
};
const closeWithEscape = async () => {
  act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  await vi.waitFor(() => expect(document.querySelector('[role="menu"]')).toBeNull());
};
const render = async () => {
  act(() => root.render(<><AssistantSwitcher phase="online" online={1} total={1} route={{ name: "persona" }} /><AssistantSwitchButton route={{ name: "persona" }} /></>));
  await flush();
};

beforeEach(() => {
  narrow = false;
  mediaListeners.clear();
  history.replaceState(null, "", "/");
  window.matchMedia = ((query: string) => ({
    get matches() { return query === NARROW_QUERY && narrow; },
    media: query,
    onchange: null,
    addEventListener(type: string, listener: MediaListener) { if (type === "change") mediaListeners.add(listener); },
    removeEventListener(type: string, listener: MediaListener) { if (type === "change") mediaListeners.delete(listener); },
    addListener(listener: MediaListener) { mediaListeners.add(listener); },
    removeListener(listener: MediaListener) { mediaListeners.delete(listener); },
    dispatchEvent: () => false,
  })) as unknown as typeof window.matchMedia;
  localStorage.setItem("persona.hubs", JSON.stringify([{ url: location.origin, name: "Current" }, { url: "http://other.example", name: "Other" }]));
  hub.calls = [];
  hub.roster = ROSTER;
  reset();
  resetManagerChoice();
  setRoster(ROSTER);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  gate.release();
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  localStorage.removeItem("persona.hubs");
  reset();
  resetRoster();
  resetManagerChoice();
});

it("keeps every entry dismissible before its chunk, then keeps selection and dialog ownership", async () => {
  await render();

  // Main menu: modified Tab and IME do not dismiss; plain Tab does, before the menu can commit its own listeners.
  await open();
  expect(expanded()).toBe("true");
  expect(document.querySelector('[role="menu"]')).toBeNull();
  act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true, ctrlKey: true })));
  act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true, isComposing: true })));
  expect(expanded()).toBe("true");
  act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true })));
  await vi.waitFor(() => expect(expanded()).toBe("false"));

  await open();
  act(() => document.dispatchEvent(new Event("pointerdown", { bubbles: true })));
  await vi.waitFor(() => expect(expanded()).toBe("false"));

  await open();
  act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, isComposing: true })));
  await act(async () => Promise.resolve());
  expect(expanded()).toBe("true");
  await closeWithEscape();
  await vi.waitFor(() => expect(expanded()).toBe("false"));
  expect(document.activeElement).toBe(head());

  // Settings' Switch and a sole assistant's head (a menu with one assistant too) use the same pending boundary, not an
  // eager shortcut around it.
  const settings = host.querySelector<HTMLElement>("[data-settings-switch]")!;
  await open(settings);
  expect(settings.getAttribute("aria-expanded")).toBe("true");
  expect(document.querySelector('[role="menu"]')).toBeNull();
  await closeWithEscape();
  await vi.waitFor(() => expect(settings.getAttribute("aria-expanded")).toBe("false"));

  act(() => setRoster({ default: "assistant", managers: [ROSTER.managers[0]] }));
  await flush();
  expect(head().getAttribute("data-assistant-switcher")).toBe("assistant");
  await open();
  expect(expanded()).toBe("true");
  expect(document.querySelector('[role="menu"]')).toBeNull();
  await closeWithEscape();
  await vi.waitFor(() => expect(expanded()).toBe("false"));
  expect(document.activeElement).toBe(head());

  // Narrow Back is armed eagerly and is released without leaving a second entry once the loaded menu takes over.
  act(() => setRoster(ROSTER));
  await flush();
  act(() => setNarrow(true));
  await open();
  await act(async () => {
    history.back();
    window.dispatchEvent(new PopStateEvent("popstate"));
  });
  await vi.waitFor(() => expect(expanded()).toBe("false"));
  act(() => setNarrow(false));

  // A cold open can be invalidated by the roster itself: Settings' Switch disappears with the roster, but its owner
  // remains (the sidebar's head stays, now a menu with any roster). Releasing that vanished anchor must also release
  // narrow Back and the global Escape handler.
  act(() => setNarrow(true));
  const switchButton = host.querySelector<HTMLElement>("[data-settings-switch]")!;
  await open(switchButton);
  expect(switchButton.getAttribute("aria-expanded")).toBe("true");
  expect(overlayDepth(history.state)).toBe(1);
  act(() => setRoster(null));
  await flush();
  expect(host.querySelector("[data-settings-switch]")).toBeNull();
  expect(host.querySelector("[data-assistant-switcher]")).not.toBeNull();
  await vi.waitFor(() => expect(overlayDepth(history.state)).toBe(0));
  const outside = document.createElement("input");
  document.body.append(outside);
  outside.focus();
  const escape = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
  act(() => { window.dispatchEvent(escape); });
  expect(escape.defaultPrevented).toBe(false);
  expect(document.activeElement).toBe(outside);
  outside.remove();
  act(() => setRoster(ROSTER));
  await flush();
  act(() => setNarrow(false));

  // A choice made while the chunk is out is read by the menu that eventually lands, not by a stale opening snapshot.
  await open();
  act(() => chooseManager("work"));
  await act(async () => {
    gate.release();
    await vi.dynamicImportSettled();
  });
  await flush();
  await vi.waitFor(async () => {
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 0)); });
    expect(document.querySelector('[role="menu"]')).not.toBeNull();
  }, { timeout: 5000 });
  expect(document.querySelectorAll('[role="menu"]')).toHaveLength(1);
  expect(shownManager()).toBe("work");
  expect(document.querySelector('[role="menuitemradio"][aria-checked="true"]')?.textContent).toContain("Work");

  act(() => setNarrow(true));
  expect(overlayDepth(history.state)).toBe(1);
  act(() => document.dispatchEvent(new Event("pointerdown", { bubbles: true })));
  await vi.waitFor(() => expect(expanded()).toBe("false"));
  await act(async () => history.back());
  await vi.waitFor(() => expect(overlayDepth(history.state)).toBe(0));
  act(() => setNarrow(false));

  await open();
  const newRow = [...document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((r) => r.textContent === "新建助手")!;
  await act(async () => newRow.click());
  await act(async () => { await vi.dynamicImportSettled(); });
  await flush();
  expect(document.querySelector('[role="menu"]')).toBeNull();
  expect(document.body.querySelector('[role="dialog"][aria-modal="true"]')?.textContent).toContain("新建助手");
  const cancel = [...document.body.querySelectorAll<HTMLButtonElement>('[role="dialog"][aria-modal="true"] button')].find((b) => b.textContent === "取消")!;
  await act(async () => cancel.click());
  await flush();

  await open();
  const installing = [...document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((r) => r.textContent?.includes("Installing"))!;
  await act(async () => installing.click());
  await flush();
  expect(document.querySelector('[role="menu"]')).toBeNull();
  expect(document.body.querySelector('[role="dialog"][aria-modal="true"]')?.textContent).toContain("mi_again");
  expect(hub.calls.some((c) => c.path === "/managers/install/code" && c.method === "POST")).toBe(true);

  const done = [...document.body.querySelectorAll<HTMLButtonElement>('[role="dialog"][aria-modal="true"] button')].find((b) => b.textContent === "完成")!;
  await act(async () => done.click());
  await flush();
  await open();
  const disconnect = [...document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((r) => r.textContent === "断开当前浏览器…")!;
  await act(async () => disconnect.click());
  await act(async () => { await vi.dynamicImportSettled(); });
  await flush();
  expect(document.querySelector('[role="menu"]')).toBeNull();
  expect(document.body.querySelector('[role="dialog"][aria-modal="true"]')).not.toBeNull();
}, 60_000);
