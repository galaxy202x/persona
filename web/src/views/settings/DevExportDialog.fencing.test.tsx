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
  flush: vi.fn(),
  buildPackage: vi.fn(),
  toasts: [] as { text: string; tone?: string }[],
}));

vi.mock("../../lib/dev-package", () => ({
  DEV_CATEGORIES: ["logs", "errors", "energy"],
  thisDevice: () => ({ platform: "web", browser: "Chrome", build: "test", hub_version: "test", utc_offset_minutes: 0 }),
  buildPackage: (...args: unknown[]) => mocks.buildPackage(...args),
}));

vi.mock("../../lib/dev-mode", () => ({
  webBuild: () => "test",
  devRecorder: () => ({ flush: () => mocks.flush(), store: {} }),
  startDevMode: () => ({ flush: () => mocks.flush(), store: {} }),
}));

vi.mock("../../ui/atoms", async (orig) => {
  const real = await orig<typeof import("../../ui/atoms")>();
  return {
    ...real,
    toast: (text: string, tone?: string) => void mocks.toasts.push({ text, tone }),
  };
});

import { initI18n } from "../../i18n";
import { createPrng } from "../../test/mbt-engine";
import { DevExportDialog } from "./DevExportDialog";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let objectUrls: string[];
let revokedUrls: string[];
let anchorClicks: number;

const flushTicks = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(async () => {
  await initI18n("en");
  mocks.flush.mockReset().mockResolvedValue(undefined);
  mocks.buildPackage.mockReset();
  mocks.toasts.length = 0;
  objectUrls = [];
  revokedUrls = [];
  anchorClicks = 0;

  vi.spyOn(URL, "createObjectURL").mockImplementation(() => {
    const u = `blob:diag-${objectUrls.length + 1}`;
    objectUrls.push(u);
    return u;
  });
  vi.spyOn(URL, "revokeObjectURL").mockImplementation((u: string) => {
    revokedUrls.push(u);
  });
  vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {
    anchorClicks += 1;
  });

  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  vi.restoreAllMocks();
});

describe("DevExportDialog fencing", () => {
  it("deduplicates synchronous Download/Send clicks and suppresses post-unmount downloads and error toasts", async () => {
    const pending: Array<{ resolve: (f: File) => void; reject: (e: unknown) => void }> = [];
    mocks.buildPackage.mockImplementation(() => new Promise<File>((resolve, reject) => {
      pending.push({ resolve, reject });
    }));

    await act(async () => root.render(<DevExportDialog since={null} size={1024} onClose={() => {}} />));
    await flushTicks();

    const downloadBtn = document.querySelector<HTMLButtonElement>('[data-testid="dev-export-download"]')!;
    const sendBtn = document.querySelector<HTMLButtonElement>('[data-testid="dev-export-send"]')!;

    // 1. Same-tick Download + Download + Send clicks must invoke buildPackage ONLY ONCE.
    act(() => {
      downloadBtn.click();
      downloadBtn.click();
      sendBtn.click();
    });
    await flushTicks();
    expect(mocks.flush).toHaveBeenCalledTimes(1);
    expect(pending).toHaveLength(1);

    // 2. Unmounting while download build is pending must suppress createObjectURL and anchor click!
    act(() => root.unmount());
    pending[0]!.resolve(new File(["zip"], "diag-stale.zip"));
    await flushTicks();
    expect(objectUrls).toHaveLength(0);
    expect(anchorClicks).toBe(0);
    expect(mocks.toasts).toHaveLength(0);

    // 3. Remount, start Send, unmount before rejection: must suppress error toast!
    root = createRoot(host);
    await act(async () => root.render(<DevExportDialog since={null} size={1024} onClose={() => {}} />));
    await flushTicks();
    const sendBtn2 = document.querySelector<HTMLButtonElement>('[data-testid="dev-export-send"]')!;
    act(() => sendBtn2.click());
    await flushTicks();
    expect(pending).toHaveLength(2);

    act(() => root.unmount());
    pending[1]!.reject(new Error("build crashed"));
    await flushTicks();
    expect(mocks.toasts).toHaveLength(0);
  });

  it("enforces single-flight export builds and unmount isolation across seeded interleavings", async () => {
    const hits = {
      duplicateDownloadBlocked: 0,
      duplicateSendBlocked: 0,
      downloadCompleted: 0,
      sendOpened: 0,
      unmountDownloadSuppressed: 0,
      unmountErrorSuppressed: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 7517);
      mocks.toasts.length = 0;
      objectUrls = [];
      anchorClicks = 0;

      interface PendingBuild {
        way: "download" | "send";
        resolve: (f: File) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingBuild[] = [];
      let lastWay: "download" | "send" = "download";
      mocks.flush.mockReset().mockResolvedValue(undefined);
      mocks.buildPackage.mockImplementation(() => new Promise<File>((resolve, reject) => {
        pending.push({ way: lastWay, resolve, reject });
      }));

      let mounted = true;
      await act(async () => root.render(<DevExportDialog since={null} size={2048} onClose={() => {}} />));
      await flushTicks();

      for (let step = 0; step < 22; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (pending.length > 0 && rng.bool(0.75)) {
            const [item] = pending.splice(rng.int(pending.length), 1);
            const clicksBefore = anchorClicks;
            const toastsBefore = mocks.toasts.length;
            if (rng.bool(0.45)) {
              item!.reject(new Error("unmounted-fail"));
              await flushTicks();
              expect(mocks.toasts.length).toBe(toastsBefore);
              hits.unmountErrorSuppressed += 1;
            } else {
              item!.resolve(new File(["zip"], "late.zip"));
              await flushTicks();
              expect(anchorClicks).toBe(clicksBefore);
              if (item!.way === "download") hits.unmountDownloadSuppressed += 1;
            }
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            await act(async () => root.render(<DevExportDialog since={null} size={2048} onClose={() => {}} />));
            await flushTicks();
          }
          continue;
        }

        const sendPanel = document.querySelector("[data-dev-send]");
        if (sendPanel) {
          // Click Back to return to export view.
          const backBtn = [...sendPanel.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "Back");
          if (backBtn) {
            await act(async () => backBtn.click());
            await flushTicks();
          }
          continue;
        }

        if (roll < 16) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
        } else if (roll < 42) {
          const dlBtn = document.querySelector<HTMLButtonElement>('[data-testid="dev-export-download"]');
          const sendBtn = document.querySelector<HTMLButtonElement>('[data-testid="dev-export-send"]');
          if (dlBtn && sendBtn && !dlBtn.disabled) {
            lastWay = "download";
            const before = pending.length;
            act(() => {
              dlBtn.click();
              dlBtn.click();
              sendBtn.click();
            });
            await flushTicks();
            expect(pending.length - before).toBeLessThanOrEqual(1);
            if (pending.length - before === 1) hits.duplicateDownloadBlocked += 1;
          }
        } else if (roll < 68) {
          const dlBtn = document.querySelector<HTMLButtonElement>('[data-testid="dev-export-download"]');
          const sendBtn = document.querySelector<HTMLButtonElement>('[data-testid="dev-export-send"]');
          if (dlBtn && sendBtn && !sendBtn.disabled) {
            lastWay = "send";
            const before = pending.length;
            act(() => {
              sendBtn.click();
              sendBtn.click();
              dlBtn.click();
            });
            await flushTicks();
            expect(pending.length - before).toBeLessThanOrEqual(1);
            if (pending.length - before === 1) hits.duplicateSendBlocked += 1;
          }
        } else if (pending.length > 0) {
          const [item] = pending.splice(rng.int(pending.length), 1);
          const clicksBefore = anchorClicks;
          if (rng.bool(0.35)) {
            item!.reject(new Error("fail"));
          } else {
            item!.resolve(new File(["zip"], `diag-${seed}-${step}.zip`));
          }
          await flushTicks();
          if (anchorClicks > clicksBefore) hits.downloadCompleted += 1;
          if (document.querySelector("[data-dev-send]")) hits.sendOpened += 1;
        }
      }

      if (mounted) {
        act(() => root.unmount());
        host.remove();
      }
      host = document.createElement("div");
      document.body.append(host);
      root = createRoot(host);
    }

    expect(hits.duplicateDownloadBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateSendBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.downloadCompleted).toBeGreaterThanOrEqual(2);
    expect(hits.sendOpened).toBeGreaterThanOrEqual(2);
    expect(hits.unmountDownloadSuppressed).toBeGreaterThanOrEqual(2);
    expect(hits.unmountErrorSuppressed).toBeGreaterThanOrEqual(2);
  });
});
