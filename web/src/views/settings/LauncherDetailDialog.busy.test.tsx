// @vitest-environment jsdom
// LauncherDetailDialog hides/deletes and restores a launcher: a rapid double click must send one request, keep the
// action button busy/disabled while it is in flight, and close only once.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { initI18n, t } from "../../i18n";
import type { ProviderView } from "../../lib/providers";
import { resetReadiness } from "../../lib/readiness";
import { getState } from "../../lib/store";
import { LauncherDetailDialog } from "./ModelProviders";

vi.mock("./ClaudeAPIWarning", () => ({
  useClaudeAPIWarning: () => ({ warning: "", ready: true, loaded: true }),
  ClaudeAPIWarning: () => null,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Call = { method: string; path: string };
let calls: Call[];
let detail: ProviderView & { source: string; hidden?: boolean };
let pending: ((response: Response) => void) | null;
let host: HTMLDivElement;
let root: Root;

const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
const button = (label: string) => [...document.body.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label);

beforeEach(async () => {
  await initI18n("en");
  calls = [];
  pending = null;
  detail = {
    name: "local-gw",
    source: "path",
    kind: "launcher",
    agent: "claude",
    api: "messages",
    base_url: "http://127.0.0.1:8088",
    model: "m1",
    models: [{ id: "m1" }],
    has_key: true,
    auth: "bearer",
  };
  Object.assign(getState(), { features: [], machines: [] });
  resetReadiness();
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input).replace(/^.*\/api\/v1/, "").split("?")[0]!;
    const method = (init?.method ?? "GET").toUpperCase();
    calls.push({ method, path });
    if (method === "DELETE" || path.endsWith("/restore")) {
      return new Promise<Response>((resolve) => { pending = resolve; });
    }
    if (method === "GET" && path.includes("/launchers/")) return Promise.resolve(json({ launcher: detail }));
    return Promise.resolve(json({}));
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("LauncherDetailDialog hide/delete and restore", () => {
  it("sends one DELETE and closes once when Hide is confirmed twice rapidly", async () => {
    const onClose = vi.fn();
    act(() => root.render(<LauncherDetailDialog name="local-gw" onClose={onClose} onChanged={() => {}} onEdit={() => {}} />));
    await flush();
    await act(async () => button(t("settings.hide_in_persona"))!.click());
    await flush();
    const confirm = button(t("settings.confirm_hide"))!;
    await act(async () => {
      confirm.click();
      confirm.click();
    });
    await flush();
    expect(calls.filter((c) => c.method === "DELETE")).toHaveLength(1);
    expect(confirm.disabled).toBe(true);
    expect(confirm.getAttribute("aria-busy")).toBe("true");
    await act(async () => pending!(json({ ok: true })));
    await flush();
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("sends one restore POST when Restore is clicked twice rapidly", async () => {
    detail = { ...detail, hidden: true };
    const onClose = vi.fn();
    act(() => root.render(<LauncherDetailDialog name="local-gw" onClose={onClose} onChanged={() => {}} onEdit={() => {}} />));
    await flush();
    const restore = button(t("settings.restore"))!;
    await act(async () => {
      restore.click();
      restore.click();
    });
    await flush();
    expect(calls.filter((c) => c.method === "POST" && c.path.endsWith("/restore"))).toHaveLength(1);
    expect(restore.disabled).toBe(true);
    expect(restore.getAttribute("aria-busy")).toBe("true");
    await act(async () => pending!(json({ ok: true })));
    await flush();
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("allows Escape and the close button to dismiss the dialog while Hide is in flight", async () => {
    const onClose = vi.fn();
    act(() => root.render(<LauncherDetailDialog name="local-gw" onClose={onClose} onChanged={() => {}} onEdit={() => {}} />));
    await flush();
    await act(async () => button(t("settings.hide_in_persona"))!.click());
    await flush();
    const confirm = button(t("settings.confirm_hide"))!;
    await act(async () => confirm.click());
    await flush();
    expect(confirm.disabled).toBe(true);
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(onClose).toHaveBeenCalledTimes(1);
    onClose.mockClear();
    const close = [...document.body.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.getAttribute("aria-label") === t("ui-atoms.close"))!;
    await act(async () => close.click());
    await flush();
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("keeps the write lock for the same launcher after closing and reopening, and the old answer does not close the new dialog", async () => {
    const onClose = vi.fn();
    const onChanged = vi.fn();
    const render = (name: string | null) => act(() => root.render(
      <LauncherDetailDialog name={name} onClose={onClose} onChanged={onChanged} onEdit={() => {}} />,
    ));
    await render("local-gw");
    await flush();
    await act(async () => button(t("settings.hide_in_persona"))!.click());
    await flush();
    await act(async () => button(t("settings.confirm_hide"))!.click());
    await flush();
    expect(calls.filter((c) => c.method === "DELETE")).toHaveLength(1);

    // Leave, then reopen the same launcher while the DELETE is still pending.
    await render(null);
    await flush();
    await render("local-gw");
    await flush();
    const hide = button(t("settings.hide_in_persona"))!;
    expect(hide).toBeDefined();
    expect(hide.disabled).toBe(true);

    await act(async () => pending!(json({ ok: true })));
    await flush();
    expect(onClose).not.toHaveBeenCalled();
    expect(onChanged).toHaveBeenCalledTimes(1);
    expect(button(t("settings.hide_in_persona"))?.disabled).toBe(false);
  });
});
