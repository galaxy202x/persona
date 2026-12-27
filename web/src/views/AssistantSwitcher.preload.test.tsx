// @vitest-environment jsdom
// The switcher's menu is in its own chunk; its code is fetched once the pointer, a key or a finger reaches the button,
// so the click finds it loaded and the menu opens on it rather than a beat later (#23823).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const fetched = vi.hoisted(() => ({ count: 0, disconnect: 0 }));
vi.mock("./AssistantSwitcherMenu", async (load) => {
  fetched.count++;
  return load();
});
vi.mock("./DisconnectBrowser", async (load) => {
  fetched.disconnect++;
  return load();
});
vi.mock("../lib/api", async (orig) => ({ ...(await orig<typeof import("../lib/api")>()), api: () => Promise.resolve({}) }));

import { t } from "../i18n";
import { resetManagerChoice } from "../lib/manager-choice";
import { resetRoster, setRoster, type ManagerList } from "../lib/managers";
import { reset } from "../lib/store";
import { AssistantSwitcher } from "./AssistantSwitcher";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const ROSTER: ManagerList = { default: "assistant", managers: [{ id: "assistant", name: "Personal", online: true, default: true, builtin: true }, { id: "work", name: "Work", online: true }] };
let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
const head = () => host.querySelector<HTMLButtonElement>("[data-assistant-switcher]")!;

beforeEach(() => {
  reset();
  resetManagerChoice();
  setRoster(ROSTER);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  reset();
  resetRoster();
  resetManagerChoice();
});

it("fetches its menu's code when the button is reached, not only on the click", async () => {
  act(() => root.render(<AssistantSwitcher phase="online" online={1} total={1} route={{ name: "persona" }} />));
  await flush();
  expect(fetched.count).toBe(0);
  // a key reaching the button (a pointer or a finger goes the same way)
  act(() => head().focus());
  await act(async () => { await vi.dynamicImportSettled(); });
  await flush();
  expect(fetched.count).toBe(1);
  // once: reaching it again, and the click, fetch nothing more
  act(() => head().blur());
  act(() => head().focus());
  await act(async () => head().click());
  await act(async () => { await vi.dynamicImportSettled(); });
  await flush();
  expect(fetched.count).toBe(1);
  // DisconnectBrowser stays unloaded until Disconnect is actually picked from the menu (#34740)
  expect(fetched.disconnect).toBe(0);
  const disconnectItem = await vi.waitFor(async () => {
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 0)); });
    const item = [...document.body.querySelectorAll<HTMLElement>("[role=menuitem]")].find((el) => el.textContent?.includes(t("sidebar.disconnect")));
    expect(item).toBeDefined();
    return item!;
  }, { timeout: 5000 });
  await act(async () => disconnectItem.click());
  await vi.waitFor(async () => {
    await act(async () => { await new Promise((done) => setTimeout(done, 0)); });
    expect(document.body.querySelector('[role="dialog"]')).not.toBeNull();
  }, { timeout: 3000 });
  expect(fetched.disconnect).toBe(1);
});
