// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  features: ["look_uploads"] as string[],
  customApi: null as null | ((path: string, init?: { method?: string; json?: unknown }) => Promise<unknown>),
}));

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  const { mockUrlSignResponse } = await import("../../test/url-sign-fixture");
  return {
    ...real,
    getToken: () => "tok",
    api: vi.fn(async (path: string, init?: { method?: string; json?: unknown }) => {
      if (path === "/auth/url-sign") return mockUrlSignResponse(init);
      if (mocks.customApi) return mocks.customApi(path, init);
      throw new real.ApiError(404, "not found", {});
    }),
  };
});

vi.mock("../../lib/store", () => ({
  onHubEvent: () => () => {},
  hubHas: (features: string[], feature: string) => features.includes(feature),
  useStore: <T,>(select: (s: { features: string[] }) => T) => select({ features: mocks.features }),
}));

import { initI18n, t } from "../../i18n";
import { ApiError } from "../../lib/api";
import type { LookView } from "../../lib/persona";
import { createPrng } from "../../test/mbt-engine";
import { PersonaPicker } from "./PersonaPicker";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const uploadedLook = (id: string, name: string): LookView => ({
  id,
  name,
  source: "upload",
  uploaded: true,
  app_icon: "persona",
  rev: "1",
  manifest: {
    format: 1,
    id,
    name,
    avatar: { sizes: { "128": "avatar.png" } },
    dot: { states: { idle: { file: "idle.png" } } },
  },
} as unknown as LookView);

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  mocks.features = ["look_uploads"];
  mocks.customApi = null;
  vi.stubGlobal("matchMedia", (q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
});

describe("PersonaPicker and DeleteLookDialog fencing", () => {
  it("blocks duplicate synchronous Delete clicks, disables Cancel while deleting, and fences late settlements across unmount", async () => {
    const deletes: Array<{ id: string; resolve: (v: unknown) => void; reject: (e: unknown) => void }> = [];
    const looks = [uploadedLook("look-a", "Look Alpha"), uploadedLook("look-b", "Look Beta")];

    mocks.customApi = (path, init) => {
      if (path === "/looks") return Promise.resolve({ looks, current: { id: "persona", effective: "persona" } });
      if (path.startsWith("/looks/uploads/") && init?.method === "DELETE") {
        const id = decodeURIComponent(path.split("/").pop()!);
        return new Promise((resolve, reject) => deletes.push({ id, resolve, reject }));
      }
      return Promise.reject(new ApiError(404, "not found", {}));
    };

    await act(async () => root.render(<PersonaPicker />));
    await flush();

    // Open DeleteLookDialog for Look Alpha.
    const trashAlpha = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("assistant-persona.delete_label", { name: "Look Alpha" })}"]`)!;
    await act(async () => trashAlpha.click());
    await flush();

    const dialog = document.querySelector<HTMLElement>('[role="dialog"]')!;
    const deleteBtn = [...dialog.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("assistant-persona.delete"),
    )!;
    const cancelBtn = [...dialog.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("common.cancel"),
    )!;

    // 1. Same-tick double-click on Delete must issue ONLY ONE DELETE request.
    act(() => {
      deleteBtn.click();
      deleteBtn.click();
    });
    expect(deletes).toHaveLength(1);
    expect(deletes[0]!.id).toBe("look-a");
    await flush();

    // 2. Cancel button must be disabled while deletion is in flight (cannot close dialog mid-DELETE).
    expect(cancelBtn.disabled).toBe(true);
    await act(async () => cancelBtn.click());
    await flush();
    expect(document.querySelector('[role="dialog"]')).not.toBeNull();

    // 3. Unmounting while deletion is pending and then rejecting late must settle cleanly without errors.
    act(() => root.unmount());
    await act(async () => deletes[0]!.reject(new ApiError(500, "late delete failure", {})));
    await flush();
  });

  it("blocks duplicate synchronous Retry clicks on failed look loads", async () => {
    const loads: Array<{ resolve: (v: unknown) => void; reject: (e: unknown) => void }> = [];
    mocks.customApi = (path) => {
      if (path === "/looks") return new Promise((resolve, reject) => loads.push({ resolve, reject }));
      return Promise.reject(new ApiError(404, "not found", {}));
    };

    await act(async () => root.render(<PersonaPicker />));
    expect(loads).toHaveLength(1);
    await act(async () => loads[0]!.reject(new Error("offline")));
    await flush();

    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("assistant-persona.retry"),
    )!;
    // Same-tick synchronous double-click on Retry must issue ONLY ONE GET /looks.
    act(() => {
      retryBtn.click();
      retryBtn.click();
    });
    expect(loads).toHaveLength(2);
    await act(async () => loads[1]!.resolve({ looks: [], current: { id: "persona", effective: "persona" } }));
    await flush();
  });

  it("maintains single-flight deletes, retry fencing, and unmount isolation across seeded interleavings", async () => {
    const hits = {
      duplicateDeleteBlocked: 0,
      duplicateRetryBlocked: 0,
      deleteSucceeded: 0,
      deleteFailed: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 8291);
      localStorage.clear();

      interface PendingReq {
        kind: "load" | "delete";
        id?: string;
        resolve: (v: unknown) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingReq[] = [];
      let serverLooks: LookView[] = [
        uploadedLook("look-a", "Look Alpha"),
        uploadedLook("look-b", "Look Beta"),
        uploadedLook("look-c", "Look Gamma"),
      ];
      let mounted = true;

      mocks.customApi = (path, init) => {
        if (path === "/looks") {
          return new Promise((resolve, reject) => pending.push({ kind: "load", resolve, reject }));
        }
        if (path.startsWith("/looks/uploads/") && init?.method === "DELETE") {
          const id = decodeURIComponent(path.split("/").pop()!);
          return new Promise((resolve, reject) => pending.push({ kind: "delete", id, resolve, reject }));
        }
        return Promise.reject(new ApiError(404, "not found", {}));
      };

      await act(async () => root.render(<PersonaPicker />));
      await flush();

      for (let step = 0; step < 30; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (pending.length > 0 && rng.bool(0.75)) {
            const [req] = pending.splice(rng.int(pending.length), 1);
            if (rng.bool(0.4)) {
              await act(async () => req!.reject(new ApiError(500, "unmounted-err", {})));
            } else if (req!.kind === "load") {
              await act(async () => req!.resolve({ looks: [...serverLooks], current: { id: "persona", effective: "persona" } }));
            } else {
              serverLooks = serverLooks.filter((l) => l.id !== req!.id);
              await act(async () => req!.resolve({ current: { id: "persona", effective: "persona" } }));
            }
            await flush();
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            await act(async () => root.render(<PersonaPicker />));
            await flush();
          }
          continue;
        }

        if (roll < 10) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
        } else if (roll < 42) {
          // If dialog is open, double-click Delete synchronously; else open delete dialog for a visible uploaded look.
          const dialog = document.querySelector<HTMLElement>('[role="dialog"]');
          if (dialog) {
            const deleteBtn = [...dialog.querySelectorAll<HTMLButtonElement>("button")].find(
              (b) => b.textContent?.trim() === t("assistant-persona.delete"),
            );
            if (deleteBtn && !deleteBtn.disabled) {
              const before = pending.filter((p) => p.kind === "delete").length;
              act(() => {
                deleteBtn.click();
                deleteBtn.click();
              });
              const after = pending.filter((p) => p.kind === "delete").length;
              expect(after - before).toBeLessThanOrEqual(1);
              if (after - before === 1) hits.duplicateDeleteBlocked += 1;
              await flush();
            }
          } else {
            const trashBtns = serverLooks
              .map((l) => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("assistant-persona.delete_label", { name: l.name })}"]`))
              .filter((b): b is HTMLButtonElement => b !== null);
            if (trashBtns.length > 0) {
              await act(async () => rng.pick(trashBtns).click());
              await flush();
            }
          }
        } else if (roll < 56) {
          // If Retry button is shown, double-click Retry synchronously.
          const retryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
            (b) => b.textContent?.trim() === t("assistant-persona.retry"),
          );
          if (retryBtn && !retryBtn.disabled) {
            const before = pending.filter((p) => p.kind === "load").length;
            act(() => {
              retryBtn.click();
              retryBtn.click();
            });
            const after = pending.filter((p) => p.kind === "load").length;
            expect(after - before).toBeLessThanOrEqual(1);
            if (after - before === 1) hits.duplicateRetryBlocked += 1;
            await flush();
          }
        } else if (pending.length > 0) {
          const delIdx = pending.findIndex((p) => p.kind === "delete");
          const idx = delIdx >= 0 && rng.bool(0.65) ? delIdx : rng.int(pending.length);
          const [req] = pending.splice(idx, 1);
          const fail = req!.kind === "load" ? rng.bool(0.35) : rng.bool(0.5);
          if (fail) {
            await act(async () => req!.reject(new ApiError(500, "err", {})));
            if (req!.kind === "delete") hits.deleteFailed += 1;
          } else if (req!.kind === "load") {
            await act(async () => req!.resolve({ looks: [...serverLooks], current: { id: "persona", effective: "persona" } }));
          } else {
            serverLooks = serverLooks.filter((l) => l.id !== req!.id);
            await act(async () => req!.resolve({ current: { id: "persona", effective: "persona" } }));
            hits.deleteSucceeded += 1;
          }
          await flush();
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

    expect(hits.duplicateDeleteBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateRetryBlocked).toBeGreaterThanOrEqual(3);
    expect(hits.deleteSucceeded).toBeGreaterThanOrEqual(2);
    expect(hits.deleteFailed).toBeGreaterThanOrEqual(2);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
  });
});
