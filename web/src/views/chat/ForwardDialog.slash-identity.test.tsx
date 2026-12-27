// @vitest-environment jsdom
// Forward to with slash-containing ids: only the source chat is left out of the colliding pair, and two colliding targets
// stay distinct rows with their own busy state (React key and busy id use the canonical session identity).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
vi.mock("../../lib/api", async (load) => ({
  ...await load<typeof import("../../lib/api")>(),
  fullItem: () => new Promise(() => {}),
}));
import { initI18n } from "../../i18n";
import { sessionRowKey } from "../../lib/child-sessions";
import type { ForwardBatch } from "../../lib/forward";
import { getState } from "../../lib/store";
import type { Session } from "../../lib/types";
import { ForwardDialog } from "./ForwardDialog";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const state = getState();
const before = { ...state };
const at = (min: number) => new Date(Date.UTC(2026, 11, 10, 12, 0) - min * 60_000).toISOString();
const agent = (mid: string, sid: string, min: number): Session =>
  ({ machine_id: mid, session_id: sid, title: `agent ${mid}/${sid}`, cwd: `/code/${sid}`, status: "idle", state: "idle", updated_at: at(min) }) as Session;
const source = agent("studio/eu", "writer", 1);
const colliding = agent("studio", "eu/writer", 2);
const other = agent("mac", "src", 3);
const machines = [
  { id: "hub", name: "Server", online: true },
  { id: "studio/eu", name: "Studio EU", online: true },
  { id: "studio", name: "Studio", online: true },
  { id: "mac", name: "Mac", online: true },
];
const batch = (mid: string, sid: string, cut = false): ForwardBatch => ({
  drafts: [{ source: { mid, sid, item: "i1", role: "user", author: "Me", chat: "src" }, raw: "hello", ...(cut ? { cut: "i1" } : {}) }],
});

let host: HTMLDivElement, root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); });
};
const rows = () => [...document.querySelectorAll<HTMLButtonElement>("[data-forward-dialog] [data-forward-target]")];

beforeEach(async () => {
  await initI18n("en");
  Object.assign(state, {
    loaded: true,
    features: [],
    machines,
    sessions: { "studio/eu": [source], studio: [colliding], mac: [other] },
    sessionSummaries: [],
    assistant: { machine_id: "hub", conversations: [] },
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  Object.assign(state, before);
  vi.restoreAllMocks();
  await initI18n("zh-Hans");
});

describe("Forward to with colliding slash-containing ids", () => {
  it("leaves only the source chat out of the colliding pair", async () => {
    act(() => root.render(<ForwardDialog batch={batch("studio/eu", "writer")} open onClose={() => {}} />));
    await flush();
    const keys = rows().map((el) => el.dataset.forwardTarget);
    expect(keys).toContain(sessionRowKey("studio", "eu/writer", ""));
    expect(keys).not.toContain(sessionRowKey("studio/eu", "writer", ""));
  });

  it("keeps both colliding targets as distinct rows with no duplicate key or busy crosstalk", async () => {
    const errors: string[] = [];
    vi.spyOn(console, "error").mockImplementation((...args: unknown[]) => { errors.push(args.map(String).join(" ")); });
    act(() => root.render(<ForwardDialog batch={batch("mac", "src", true)} open onClose={() => {}} />));
    await flush();
    const firstKey = sessionRowKey("studio/eu", "writer", "");
    const secondKey = sessionRowKey("studio", "eu/writer", "");
    expect(firstKey).not.toBe(secondKey);
    const first = rows().find((el) => el.dataset.forwardTarget === firstKey)!;
    const second = rows().find((el) => el.dataset.forwardTarget === secondKey)!;
    expect(first).toBeTruthy();
    expect(second).toBeTruthy();
    expect(errors.filter((m) => /same key/i.test(m))).toEqual([]);
    const firstText = first.textContent;
    const secondText = second.textContent;
    // Clicking one target starts its send; only that row goes busy while the other stays disabled with its own state.
    await act(async () => { first.click(); });
    expect(first.disabled).toBe(false);
    expect(second.disabled).toBe(true);
    expect(first.textContent).not.toBe(firstText);
    expect(second.textContent).toBe(secondText);
  });

  it("ignores IME keyCode 229 and Safari/WKWebView post-compositionend Enter in the search box", async () => {
    act(() => root.render(<ForwardDialog batch={batch("mac", "src", true)} open onClose={() => {}} />));
    await flush();
    const input = document.querySelector<HTMLInputElement>("[data-forward-dialog] input")!;
    expect(input).toBeTruthy();

    // keyCode 229 (Safari/older IME) must not pick the first target.
    const k229 = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    Object.defineProperty(k229, "keyCode", { value: 229 });
    await act(async () => { input.dispatchEvent(k229); });
    expect(document.querySelector("[data-forward-dialog]")?.getAttribute("aria-busy")).toBeNull();

    // Safari/WKWebView fires compositionend just before the committing Enter keydown (isComposing: false).
    await act(async () => {
      input.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true }));
      input.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "测试" }));
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    expect(document.querySelector("[data-forward-dialog]")?.getAttribute("aria-busy")).toBeNull();
  });
});
