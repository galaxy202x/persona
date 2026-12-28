// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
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

const mocks = vi.hoisted(() => ({
  fullItem: vi.fn(),
  addContext: vi.fn(),
  navigate: vi.fn(),
  api: vi.fn(),
}));

vi.mock("../../lib/api", async (load) => ({
  ...(await load<typeof import("../../lib/api")>()),
  api: (path: string, init?: RequestInit) => mocks.api(path, init),
  fullItem: (...args: unknown[]) => mocks.fullItem(...args),
}));
vi.mock("../../lib/links", async (load) => ({
  ...(await load<typeof import("../../lib/links")>()),
  addContext: (...args: unknown[]) => mocks.addContext(...args),
}));
vi.mock("../../lib/router", async (load) => ({
  ...(await load<typeof import("../../lib/router")>()),
  navigate: (...args: unknown[]) => mocks.navigate(...args),
}));

import { initI18n } from "../../i18n";
import type { ForwardBatch } from "../../lib/forward";
import { getState } from "../../lib/store";
import type { Session } from "../../lib/types";
import { ForwardDialog } from "./ForwardDialog";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const state = getState();
const before = { ...state };
const agent = (sid: string, title: string): Session =>
  ({ machine_id: "mac", session_id: sid, title, cwd: `/code/${sid}`, status: "idle", state: "idle", updated_at: "2026-12-10T12:00:00Z" }) as Session;

const src = agent("src", "Source chat");
const dest = agent("dest", "Destination chat");

function makeBatch(itemId: string, sent = vi.fn()): ForwardBatch {
  return {
    drafts: [{
      source: { mid: "mac", sid: "src", item: itemId, role: "user", author: "Me", chat: src.title },
      raw: `short ${itemId}`,
      cut: itemId,
    }],
    sent,
  };
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(async () => {
  await initI18n("en");
  mocks.fullItem.mockReset();
  mocks.addContext.mockReset();
  mocks.navigate.mockReset();
  mocks.api.mockReset();
  mocks.api.mockImplementation(() => new Promise(() => {}));
  Object.assign(state, {
    loaded: true,
    features: ["sessions_list"],
    machines: [{ id: "mac", name: "Work Mac", online: true }],
    sessions: { mac: [src, dest] },
    sessionSummaries: [src, dest],
    assistant: { machine_id: "hub", main: "main", conversations: [] },
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  Object.assign(state, before);
  await initI18n("zh-Hans");
});

describe("ForwardDialog lifecycle and double-submit guards", () => {
  it("deduplicates rapid double-clicks on a target before React re-renders", async () => {
    let resolveFull!: (value: { text: string }) => void;
    mocks.fullItem.mockImplementation(() => new Promise<{ text: string }>((resolve) => { resolveFull = resolve; }));
    const onClose = vi.fn();
    const sent = vi.fn();
    const batch = makeBatch("i1", sent);

    act(() => root.render(<ForwardDialog batch={batch} open onClose={onClose} />));
    const targetBtn = document.querySelector<HTMLButtonElement>('[data-forward-target="mac/dest"]')!;
    act(() => {
      targetBtn.click();
      targetBtn.click();
    });
    expect(mocks.fullItem).toHaveBeenCalledTimes(1);

    await act(async () => { resolveFull({ text: "full text i1" }); });
    await flush();
    expect(mocks.addContext).toHaveBeenCalledTimes(1);
    expect(mocks.navigate).toHaveBeenCalledTimes(1);
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(sent).toHaveBeenCalledTimes(1);
  });

  it("drops late delivery if the dialog closes while completing a forward", async () => {
    let resolveFull!: (value: { text: string }) => void;
    mocks.fullItem.mockImplementation(() => new Promise<{ text: string }>((resolve) => { resolveFull = resolve; }));
    const onClose = vi.fn();
    const sent = vi.fn();
    const batch = makeBatch("i2", sent);

    act(() => root.render(<ForwardDialog batch={batch} open onClose={onClose} />));
    act(() => document.querySelector<HTMLButtonElement>('[data-forward-target="mac/dest"]')!.click());
    expect(mocks.fullItem).toHaveBeenCalledTimes(1);

    // User closes the dialog while fullItem is still in flight.
    act(() => root.render(<ForwardDialog batch={batch} open={false} onClose={onClose} />));

    await act(async () => { resolveFull({ text: "full text i2" }); });
    await flush();
    expect(mocks.addContext).not.toHaveBeenCalled();
    expect(mocks.navigate).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    expect(sent).not.toHaveBeenCalled();
  });

  it("resets stale query and error when reopening or switching batch", async () => {
    mocks.fullItem.mockRejectedValueOnce(new Error("hub offline"));
    const onClose = vi.fn();
    const batch1 = makeBatch("i3");
    const batch2 = makeBatch("i4");

    act(() => root.render(<ForwardDialog batch={batch1} open onClose={onClose} />));
    const field = document.querySelector<HTMLInputElement>("[data-forward-dialog] input")!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, "Destination");
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => document.querySelector<HTMLButtonElement>('[data-forward-target="mac/dest"]')!.click());
    await flush();
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("hub offline");

    // Reopen with a new batch: previous query and error must be cleared.
    act(() => root.render(<ForwardDialog batch={batch2} open={false} onClose={onClose} />));
    act(() => root.render(<ForwardDialog batch={batch2} open onClose={onClose} />));
    await flush();
    expect(document.querySelector<HTMLInputElement>("[data-forward-dialog] input")?.value).toBe("");
    expect(document.querySelector('[role="alert"]')).toBeNull();
  });
});
