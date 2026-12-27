// @vitest-environment jsdom
// The sidebar's Update button: an update that would pause features starts from Settings, where they are listed (#42544).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({ latest: {} as { builtin_extensions?: string[] }, pauses: [] as { id: string; name: string }[], fails: false, asked: [] as string[], started: 0, opened: [] as string[] }));
vi.mock("../../lib/router", async (original) => ({ ...(await original<typeof import("../../lib/router")>()), navigate: (to: string) => void hub.opened.push(to) }));
vi.mock("../../lib/api", async (original) => ({
  ...(await original<typeof import("../../lib/api")>()),
  api: async (path: string) => {
    if (path === "/hub/update") return { latest: hub.latest };
    if (hub.fails) throw new Error("offline");
    if (!path.includes("/-/upgrades")) return { managers: [{ id: "assistant" }], default: "assistant" };
    hub.asked.push(path.slice(path.indexOf("?")));
    return { pauses: hub.pauses };
  },
}));
vi.mock("../../lib/hub-update", async (original) => ({
  ...(await original<typeof import("../../lib/hub-update")>()),
  startHubUpdate: async () => (hub.started++, { state: "downloading" }),
}));
import HubNoticeView from "./HubNoticeView";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  Object.assign(hub, { latest: { builtin_extensions: ["briefing", "github"] }, pauses: [], fails: false, asked: [], started: 0, opened: [] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});
const press = async () => {
  await act(async () => root.render(<HubNoticeView notice={{ kind: "available", version: "v2", build: 2 }} onStatus={() => {}} onDismiss={() => {}} />));
  await act(async () => host.querySelector<HTMLElement>('[data-testid="hub-notice-update"]')?.click());
  await vi.waitFor(() => expect(hub.started + hub.opened.length).toBe(1), { timeout: 10_000 });
};

it("starts the update when nothing pauses", async () => {
  await press();
  expect(hub).toMatchObject({ asked: ["?carried=briefing%2Cgithub"], started: 1, opened: [] });
});
it("answers the press at once, before the hub does", async () => {
  await act(async () => root.render(<HubNoticeView notice={{ kind: "available", version: "v2", build: 2 }} onStatus={() => {}} onDismiss={() => {}} />));
  const button = host.querySelector<HTMLButtonElement>('[data-testid="hub-notice-update"]')!;
  act(() => button.click());
  expect([button.disabled, button.getAttribute("aria-busy"), hub.started]).toEqual([true, "true", 0]);
  await act(async () => { await vi.waitFor(() => expect(hub.started).toBe(1), { timeout: 10_000 }); });
  expect(button.disabled).toBe(false);
});
it("opens Settings when something does", async () => {
  hub.pauses = [{ id: "second-opinion", name: "Second opinion" }];
  await press();
  expect(hub).toMatchObject({ started: 0, opened: ["/settings?tab=hub"] });
});
it("starts at once when the release does not say what it carries, or the list cannot be read", async () => {
  hub.latest = {};
  await press();
  expect(hub).toMatchObject({ asked: [], started: 1, opened: [] });
  Object.assign(hub, { latest: { builtin_extensions: [] }, fails: true, started: 0 });
  await press();
  expect(hub).toMatchObject({ started: 1, opened: [] });
});
