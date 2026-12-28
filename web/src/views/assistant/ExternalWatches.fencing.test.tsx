// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  toasts: [] as { text: string; tone?: string }[],
  customApi: null as null | ((path: string, init?: { method?: string; headers?: Record<string, string> }) => Promise<unknown>),
}));

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: vi.fn(async (path: string, init?: { method?: string; headers?: Record<string, string> }) => {
      if (mocks.customApi) return mocks.customApi(path, init);
      throw new real.ApiError(404, "not found", {});
    }),
  };
});

vi.mock("../../ui/atoms", async (orig) => {
  const real = await orig<typeof import("../../ui/atoms")>();
  return {
    ...real,
    toast: (text: string, tone?: string) => void mocks.toasts.push({ text, tone }),
  };
});

vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  return {
    ...real,
    onHubEvent: () => () => {},
  };
});

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
});

import { initI18n, t } from "../../i18n";
import { ApiError } from "../../lib/api";
import type { ExternalWatchView } from "../../lib/watches";
import { createPrng } from "../../test/mbt-engine";
import { ExternalWatchesSection } from "./ExternalWatches";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const makeWatch = (mgr: string, id: string, status: ExternalWatchView["status"] = "active"): ExternalWatchView => ({
  id,
  title: `Watch-${mgr}-${id}`,
  source: "mail",
  source_label: "Mail",
  match_summary: `From ${mgr}@example.com`,
  on_match: "notify",
  on_match_label: "Notify me",
  one_shot: false,
  lifecycle_label: "Always on",
  status,
  status_label: status === "active" ? "Watching" : "Paused",
  trigger_count: 0,
  created_at: "2026-12-01T00:00:00Z",
  updated_at: "2026-12-01T00:00:00Z",
});

beforeEach(async () => {
  await initI18n("en");
  mocks.toasts.length = 0;
  mocks.customApi = null;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("ExternalWatchesSection fencing", () => {
  it("deduplicates synchronous pause/resume and delete clicks and isolates state across viewKey switches", async () => {
    interface PendingReq {
      method: string;
      path: string;
      mgr: string;
      resolve: (v: unknown) => void;
      reject: (e: unknown) => void;
    }
    const pending: PendingReq[] = [];
    mocks.customApi = (path, init) => {
      const mgr = init?.headers?.["X-Test-Mgr"] ?? "";
      return new Promise((resolve, reject) => {
        pending.push({ method: init?.method ?? "GET", path, mgr, resolve, reject });
      });
    };

    const now = new Date("2026-12-28T12:00:00Z");
    const renderMgr = (mgr: string) => {
      act(() => root.render(
        <ExternalWatchesSection
          viewKey={`owner:${mgr}`}
          cacheAllowed={false}
          originManager={mgr}
          readOptions={{ headers: { "X-Test-Mgr": mgr } }}
          current={() => true}
          now={now}
          refreshSignal={0}
        />,
      ));
    };

    renderMgr("mgr-a");
    await flush();
    expect(pending).toHaveLength(1);
    pending[0]!.resolve({ watches: [makeWatch("mgr-a", "w1", "active")], counts: { active: 1, paused: 0, completed: 0, total: 1 } });
    await flush();
    expect(host.textContent).toContain("Watch-mgr-a-w1");

    // 1. Synchronous double-click on Pause must issue ONLY ONE POST /pause.
    const pauseBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("assistant-watches.pause_label", { title: "Watch-mgr-a-w1" })}"]`)!;
    act(() => {
      pauseBtn.click();
      pauseBtn.click();
    });
    const pauses = pending.filter((p) => p.method === "POST" && p.path.endsWith("/pause"));
    expect(pauses).toHaveLength(1);

    // 2. Switch viewKey to mgr-b while mgr-a's pause is in flight: mgr-a watch must clear immediately!
    renderMgr("mgr-b");
    await flush();
    expect(host.textContent).not.toContain("Watch-mgr-a-w1");

    const getB = pending.find((p) => p.method === "GET" && p.mgr === "mgr-b")!;
    getB.resolve({ watches: [makeWatch("mgr-b", "wb1", "active")], counts: { active: 1, paused: 0, completed: 0, total: 1 } });
    await flush();
    expect(host.textContent).toContain("Watch-mgr-b-wb1");

    // Late mgr-a pause resolves/rejects: must NOT emit a toast or overwrite mgr-b!
    pauses[0]!.reject(new ApiError(500, "mgr-a-pause-boom", {}));
    await flush();
    expect(mocks.toasts).toHaveLength(0);
    expect(host.textContent).toContain("Watch-mgr-b-wb1");
    expect(host.textContent).not.toContain("Watch-mgr-a-w1");

    // 3. Open delete confirmation on mgr-b watch and double-click Confirm Delete synchronously: only ONE DELETE!
    const trashBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("assistant-watches.delete_label", { title: "Watch-mgr-b-wb1" })}"]`)!;
    await act(async () => trashBtn.click());
    await flush();
    const dialog = document.querySelector<HTMLElement>('[role="dialog"]')!;
    const confirmBtn = [...dialog.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("assistant-watches.delete_confirm"),
    )!;
    act(() => {
      confirmBtn.click();
      confirmBtn.click();
    });
    const deletes = pending.filter((p) => p.method === "DELETE");
    expect(deletes).toHaveLength(1);

    // Unmount while DELETE is pending: late resolution must NOT emit toast.
    act(() => root.unmount());
    deletes[0]!.resolve({});
    await flush();
    expect(mocks.toasts).toHaveLength(0);
  });

  it("enforces single-flight toggle/delete and scope/unmount isolation across seeded interleavings", async () => {
    const managers = ["mgr-a", "mgr-b", "mgr-c"] as const;
    const hits = {
      duplicateToggleBlocked: 0,
      duplicateDeleteBlocked: 0,
      staleGetDropped: 0,
      staleMutationDropped: 0,
      abaSwitch: 0,
      unmountSettledSafely: 0,
    };

    const now = new Date("2026-12-28T12:00:00Z");

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 9721);
      mocks.toasts.length = 0;

      interface PendingOp {
        kind: "get" | "toggle" | "delete";
        mgr: string;
        watchId?: string;
        epoch: number;
        resolve: (v: unknown) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingOp[] = [];
      let mounted = true;
      let activeMgr: string = managers[0];
      let prevMgr = "";
      let epoch = 1;

      mocks.customApi = (path, init) => {
        const mgr = init?.headers?.["X-Test-Mgr"] ?? "";
        const method = init?.method ?? "GET";
        const kind: PendingOp["kind"] = method === "GET" ? "get" : method === "DELETE" ? "delete" : "toggle";
        const m = /^\/assistant\/watches\/([^/]+)/.exec(path);
        const watchId = m ? decodeURIComponent(m[1]) : undefined;
        return new Promise((resolve, reject) => {
          pending.push({ kind, mgr, watchId, epoch, resolve, reject });
        });
      };

      const renderCurrent = () => {
        act(() => root.render(
          <ExternalWatchesSection
            viewKey={`owner:${activeMgr}`}
            cacheAllowed={false}
            originManager={activeMgr}
            readOptions={{ headers: { "X-Test-Mgr": activeMgr } }}
            current={() => true}
            now={now}
            refreshSignal={0}
          />,
        ));
      };

      renderCurrent();
      await flush();

      for (let step = 0; step < 30; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (pending.length > 0 && rng.bool(0.75)) {
            const [op] = pending.splice(rng.int(pending.length), 1);
            const toastsBefore = mocks.toasts.length;
            if (rng.bool(0.4)) op!.reject(new ApiError(500, "unmounted", {}));
            else if (op!.kind === "get") op!.resolve({ watches: [makeWatch(op!.mgr, "w1")], counts: { active: 1, paused: 0, completed: 0, total: 1 } });
            else if (op!.kind === "toggle") op!.resolve({ watch: makeWatch(op!.mgr, op!.watchId ?? "w1", "paused") });
            else op!.resolve({});
            await flush();
            expect(mocks.toasts.length).toBe(toastsBefore);
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            epoch += 1;
            renderCurrent();
            await flush();
          }
          continue;
        }

        if (roll < 18) {
          const others = managers.filter((m) => m !== activeMgr);
          const next = prevMgr && prevMgr !== activeMgr && rng.bool(0.45) ? prevMgr : rng.pick(others);
          if (next === prevMgr) hits.abaSwitch += 1;
          prevMgr = activeMgr;
          activeMgr = next;
          epoch += 1;
          renderCurrent();
          await flush();
        } else if (roll < 23) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          epoch += 1;
        } else if (roll < 44) {
          // Try synchronous double-click on Pause/Resume.
          const title = `Watch-${activeMgr}-w1`;
          const toggleBtn = host.querySelector<HTMLButtonElement>(
            `button[aria-label="${t("assistant-watches.pause_label", { title })}"], button[aria-label="${t("assistant-watches.resume_label", { title })}"]`,
          );
          if (toggleBtn && !toggleBtn.disabled) {
            const before = pending.filter((p) => p.kind === "toggle").length;
            act(() => {
              toggleBtn.click();
              toggleBtn.click();
            });
            const after = pending.filter((p) => p.kind === "toggle").length;
            expect(after - before).toBeLessThanOrEqual(1);
            if (after - before === 1) hits.duplicateToggleBlocked += 1;
            await flush();
          }
        } else if (roll < 64) {
          // Open delete dialog or double-click Confirm Delete.
          const dialog = document.querySelector<HTMLElement>('[role="dialog"]');
          if (dialog) {
            const confirmBtn = [...dialog.querySelectorAll<HTMLButtonElement>("button")].find(
              (b) => b.textContent?.trim() === t("assistant-watches.delete_confirm"),
            );
            if (confirmBtn && !confirmBtn.disabled) {
              const before = pending.filter((p) => p.kind === "delete").length;
              act(() => {
                confirmBtn.click();
                confirmBtn.click();
              });
              const after = pending.filter((p) => p.kind === "delete").length;
              expect(after - before).toBeLessThanOrEqual(1);
              if (after - before === 1) hits.duplicateDeleteBlocked += 1;
              await flush();
            }
          } else {
            const title = `Watch-${activeMgr}-w1`;
            const trashBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("assistant-watches.delete_label", { title })}"]`);
            if (trashBtn && !trashBtn.disabled) {
              await act(async () => trashBtn.click());
              await flush();
            }
          }
        } else if (pending.length > 0) {
          const staleMuts = pending.map((p, i) => ({ p, i })).filter(({ p }) => p.kind !== "get" && (p.mgr !== activeMgr || p.epoch !== epoch));
          const activeGets = pending.map((p, i) => ({ p, i })).filter(({ p }) => p.kind === "get" && p.mgr === activeMgr && p.epoch === epoch);
          let idx: number;
          if (staleMuts.length > 0 && rng.bool(0.5)) idx = rng.pick(staleMuts).i;
          else if (activeGets.length > 0 && rng.bool(0.6)) idx = rng.pick(activeGets).i;
          else idx = rng.int(pending.length);

          const [op] = pending.splice(idx, 1);
          const isStale = op!.mgr !== activeMgr || op!.epoch !== epoch;
          const fail = rng.bool(0.35);
          const toastsBefore = mocks.toasts.length;

          if (fail) op!.reject(new ApiError(500, `boom-${op!.mgr}`, {}));
          else if (op!.kind === "get") op!.resolve({ watches: [makeWatch(op!.mgr, "w1")], counts: { active: 1, paused: 0, completed: 0, total: 1 } });
          else if (op!.kind === "toggle") op!.resolve({ watch: makeWatch(op!.mgr, op!.watchId ?? "w1", "paused") });
          else op!.resolve({});
          await flush();

          if (isStale) {
            expect(mocks.toasts.length).toBe(toastsBefore);
            if (op!.kind === "get") hits.staleGetDropped += 1;
            else hits.staleMutationDropped += 1;
          }

          const text = host.textContent ?? "";
          for (const other of managers) {
            if (other !== activeMgr) expect(text).not.toContain(`Watch-${other}-`);
          }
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

    expect(hits.duplicateToggleBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateDeleteBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.staleGetDropped).toBeGreaterThanOrEqual(4);
    expect(hits.staleMutationDropped).toBeGreaterThanOrEqual(2);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(4);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
  });
});
