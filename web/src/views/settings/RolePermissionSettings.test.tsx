// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  modelRoles: vi.fn(),
  saveModelRole: vi.fn(),
  token: "tok-owner-1",
  toasts: [] as { text: string; tone?: string }[],
}));

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    getToken: () => mocks.token,
  };
});

vi.mock("../../lib/model-profiles", async (orig) => {
  const real = await orig<typeof import("../../lib/model-profiles")>();
  return {
    ...real,
    modelRoles: (...args: unknown[]) => mocks.modelRoles(...args),
    saveModelRole: (...args: unknown[]) => mocks.saveModelRole(...args),
  };
});

vi.mock("../../ui/atoms", async (orig) => {
  const real = await orig<typeof import("../../ui/atoms")>();
  return {
    ...real,
    toast: (text: string, tone?: string) => void mocks.toasts.push({ text, tone }),
  };
});

import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import type { ModelRoles } from "../../lib/model-profiles";
import { createPrng } from "../../test/mbt-engine";
import { RolePermissionSettings } from "./RolePermissionSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};

const makeCatalog = (manager: string, revision: number, mode = "plan"): ModelRoles => ({
  revision,
  effective_default_role: `worker-${manager}`,
  roles: {
    [`worker-${manager}`]: {
      launcher: "claude",
      display_name: `Worker ${manager}`,
      permission_mode: mode,
      role_kind: "worker",
    },
    [`reviewer-${manager}`]: {
      launcher: "claude",
      display_name: `Reviewer ${manager}`,
      permission_mode: "default",
      role_kind: "worker",
    },
  },
});

beforeEach(() => {
  mocks.modelRoles.mockReset();
  mocks.saveModelRole.mockReset();
  mocks.token = "tok-owner-1";
  mocks.toasts.length = 0;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("RolePermissionSettings fencing", () => {
  it("blocks duplicate synchronous submits, prevents stale GET from overwriting a save, and isolates manager/owner switches", async () => {
    interface PendingGet {
      manager: string;
      opts?: { token?: string; tokenOwner?: string; signal?: AbortSignal };
      resolve: (v: ModelRoles) => void;
      reject: (e: unknown) => void;
    }
    interface PendingSave {
      id: string;
      manager: string;
      opts?: { token?: string; tokenOwner?: string };
      resolve: (v: ModelRoles) => void;
      reject: (e: unknown) => void;
    }

    const gets: PendingGet[] = [];
    const saves: PendingSave[] = [];

    mocks.modelRoles.mockImplementation((manager: string, opts?: PendingGet["opts"]) => new Promise<ModelRoles>((resolve, reject) => {
      gets.push({ manager, opts, resolve, reject });
    }));
    mocks.saveModelRole.mockImplementation((id: string, _body: unknown, manager: string, opts?: PendingSave["opts"]) => new Promise<ModelRoles>((resolve, reject) => {
      saves.push({ id, manager, opts, resolve, reject });
    }));

    act(() => root.render(
      <RolePermissionSettings manager="mgr-a" owner="owner-1" providers={[]} isCurrent={() => true} defaultMode="auto" />,
    ));
    await flush();
    expect(gets).toHaveLength(1);
    gets[0]!.resolve(makeCatalog("mgr-a", 1, "plan"));
    await flush();

    // 1. Rapid double-click on inline "Reset" must issue only ONE saveModelRole PUT.
    const resetBtn = host.querySelector<HTMLButtonElement>("[data-role-permission-stricter] button")!;
    act(() => {
      resetBtn.click();
      resetBtn.click();
    });
    expect(saves).toHaveLength(1);

    // 2. While inline reset is in flight, clicking another role row must NOT open an editor dialog.
    const reviewerRow = host.querySelector<HTMLElement>('[data-role-permission="reviewer-mgr-a"] [role="button"], [data-role-permission="reviewer-mgr-a"] button');
    if (reviewerRow) {
      act(() => reviewerRow.click());
      await flush();
    }
    expect(document.querySelector('[role="dialog"]')).toBeNull();

    // 3. Switch manager + owner while mgr-a's save is still in flight: token must update and mgr-a catalog must clear.
    mocks.token = "tok-owner-2";
    act(() => root.render(
      <RolePermissionSettings manager="mgr-b" owner="owner-2" providers={[]} isCurrent={() => true} defaultMode="auto" />,
    ));
    await flush();
    expect(host.querySelector('[data-role-permission="worker-mgr-a"]')).toBeNull();
    expect(gets).toHaveLength(2);
    expect(gets[1]!.opts?.token).toBe("tok-owner-2");
    gets[1]!.resolve(makeCatalog("mgr-b", 10, "plan"));
    await flush();
    expect(host.querySelector('[data-role-permission="worker-mgr-b"]')).not.toBeNull();

    // Late mgr-a save resolves now: must NOT overwrite mgr-b's catalog or emit a toast!
    saves[0]!.resolve(makeCatalog("mgr-a", 2, ""));
    await flush();
    expect(host.querySelector('[data-role-permission="worker-mgr-b"]')).not.toBeNull();
    expect(host.querySelector('[data-role-permission="worker-mgr-a"]')).toBeNull();
    expect(mocks.toasts).toHaveLength(0);

    // 4. Stale GET resolving AFTER a newer save must NOT regress catalog permissions.
    // Trigger an error then Retry to have an in-flight GET while catalog is already displayed.
    const resetBtnB = host.querySelector<HTMLButtonElement>("[data-role-permission-stricter] button")!;
    act(() => resetBtnB.click());
    expect(saves).toHaveLength(2);
    expect(saves[1]!.opts?.token).toBe("tok-owner-2");
    // Fail save with 500 so Retry button appears, click Retry to start a GET, then perform a successful save before GET resolves.
    saves[1]!.reject(new ApiError(500, "temporary", {}));
    await flush();
    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("settings-modelconfiguration.retry"),
    )!;
    act(() => retryBtn.click());
    await flush();
    expect(gets).toHaveLength(3);
    const slowGet = gets[2]!;

    // Click Reset again and resolve the save BEFORE slowGet resolves.
    const resetBtnB2 = host.querySelector<HTMLButtonElement>("[data-role-permission-stricter] button")!;
    act(() => resetBtnB2.click());
    expect(saves).toHaveLength(3);
    saves[2]!.resolve(makeCatalog("mgr-b", 11, ""));
    await flush();
    // Stricter warning on worker-mgr-b is gone because worker-mgr-b now follows default.
    expect(host.querySelector('[data-role-permission="worker-mgr-b"] [data-role-permission-stricter]')).toBeNull();

    // Now the older slowGet resolves with stale revision 10 ("plan"): must NOT regress UI back to stricter warning!
    slowGet.resolve(makeCatalog("mgr-b", 10, "plan"));
    await flush();
    expect(host.querySelector('[data-role-permission="worker-mgr-b"] [data-role-permission-stricter]')).toBeNull();
  });

  it("enforces single-flight saves, read/write ordering, and manager/unmount isolation across seeded interleavings", async () => {
    const managers = ["mgr-a", "mgr-b", "mgr-c"] as const;
    const hits = {
      duplicateSaveBlocked: 0,
      staleGetDroppedAfterSave: 0,
      crossManagerGetDropped: 0,
      crossManagerSaveDropped: 0,
      abaSwitch: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 5381);
      mocks.toasts.length = 0;

      interface PendingReq {
        kind: "get" | "save";
        manager: string;
        epoch: number;
        seq: number;
        revision: number;
        resolve: (v: ModelRoles) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingReq[] = [];
      let mounted = true;
      let activeMgr: string = managers[0];
      let prevMgr = "";
      let epoch = 1;
      let seqCounter = 0;
      let latestSavedSeqInEpoch = 0;
      const revByMgr: Record<string, number> = { "mgr-a": 1, "mgr-b": 1, "mgr-c": 1 };

      mocks.modelRoles.mockImplementation((manager: string) => new Promise<ModelRoles>((resolve, reject) => {
        pending.push({ kind: "get", manager, epoch, seq: ++seqCounter, revision: revByMgr[manager]!, resolve, reject });
      }));
      mocks.saveModelRole.mockImplementation((_id: string, body: { revision?: number }, manager: string) => new Promise<ModelRoles>((resolve, reject) => {
        const nextRev = (body?.revision ?? revByMgr[manager]!) + 1;
        pending.push({ kind: "save", manager, epoch, seq: ++seqCounter, revision: nextRev, resolve, reject });
      }));

      const renderMgr = () => {
        act(() => root.render(
          <RolePermissionSettings manager={activeMgr} owner={`owner-${activeMgr}`} providers={[]} isCurrent={() => true} defaultMode="auto" />,
        ));
      };
      renderMgr();
      await flush();

      for (let step = 0; step < 30; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (pending.length > 0 && rng.bool(0.7)) {
            const [req] = pending.splice(rng.int(pending.length), 1);
            const toastsBefore = mocks.toasts.length;
            if (rng.bool(0.4)) req!.reject(new ApiError(500, "unmounted", {}));
            else req!.resolve(makeCatalog(req!.manager, req!.revision, ""));
            await flush();
            expect(mocks.toasts.length).toBe(toastsBefore);
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.appendChild(host);
            root = createRoot(host);
            mounted = true;
            epoch += 1;
            latestSavedSeqInEpoch = 0;
            renderMgr();
            await flush();
          }
          continue;
        }

        if (roll < 20) {
          // Switch manager (including ABA).
          const others = managers.filter((m) => m !== activeMgr);
          const next = prevMgr && prevMgr !== activeMgr && rng.bool(0.45) ? prevMgr : rng.pick(others);
          if (next === prevMgr) hits.abaSwitch += 1;
          prevMgr = activeMgr;
          activeMgr = next;
          epoch += 1;
          latestSavedSeqInEpoch = 0;
          renderMgr();
          await flush();
        } else if (roll < 25) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          epoch += 1;
          latestSavedSeqInEpoch = 0;
        } else if (roll < 48) {
          // Double-click inline Reset button for worker role if visible and enabled.
          const resetBtn = host.querySelector<HTMLButtonElement>(`[data-role-permission="worker-${activeMgr}"] [data-role-permission-stricter] button`);
          if (resetBtn && !resetBtn.disabled) {
            const before = pending.filter((p) => p.kind === "save").length;
            act(() => {
              resetBtn.click();
              resetBtn.click();
            });
            const after = pending.filter((p) => p.kind === "save").length;
            expect(after - before).toBeLessThanOrEqual(1);
            if (after - before === 1) hits.duplicateSaveBlocked += 1;
            await flush();
          } else {
            // If error retry is shown, click it to spawn a fresh GET.
            const retryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
              (b) => b.textContent?.trim() === t("settings-modelconfiguration.retry"),
            );
            if (retryBtn) {
              act(() => retryBtn.click());
              await flush();
            }
          }
        } else if (pending.length > 0) {
          const staleSaves = pending.map((p, i) => ({ p, i })).filter(({ p }) => p.kind === "save" && p.manager !== activeMgr);
          const activeGets = pending.map((p, i) => ({ p, i })).filter(({ p }) => p.kind === "get" && p.manager === activeMgr && p.epoch === epoch);
          let idx: number;
          if (staleSaves.length > 0 && rng.bool(0.5)) idx = rng.pick(staleSaves).i;
          else if (activeGets.length > 0 && rng.bool(0.55)) idx = rng.pick(activeGets).i;
          else idx = rng.int(pending.length);

          const [req] = pending.splice(idx, 1);
          const isStaleScope = req!.manager !== activeMgr || req!.epoch !== epoch;
          const fail = rng.bool(0.35);
          const toastsBefore = mocks.toasts.length;

          if (fail) {
            if (req!.kind === "save" && rng.bool(0.4)) {
              req!.reject(new ApiError(409, "conflict", {}));
            } else {
              req!.reject(new ApiError(500, `fail-${req!.manager}`, {}));
            }
          } else if (req!.kind === "save") {
            revByMgr[req!.manager] = req!.revision;
            if (!isStaleScope) latestSavedSeqInEpoch = Math.max(latestSavedSeqInEpoch, req!.seq);
            req!.resolve(makeCatalog(req!.manager, req!.revision, ""));
          } else {
            // GET returns stricter mode "plan" so any stale GET overwriting a settled "" save is immediately detectable!
            req!.resolve(makeCatalog(req!.manager, req!.revision, "plan"));
          }
          await flush();

          if (isStaleScope) {
            expect(mocks.toasts.length).toBe(toastsBefore);
            if (req!.kind === "get" && req!.manager !== activeMgr) hits.crossManagerGetDropped += 1;
            if (req!.kind === "save" && req!.manager !== activeMgr) hits.crossManagerSaveDropped += 1;
          } else if (req!.kind === "get" && !fail && req!.seq < latestSavedSeqInEpoch) {
            // Stale GET started before a settled save in the same epoch must not regress UI back to stricter mode.
            expect(host.querySelector(`[data-role-permission="worker-${activeMgr}"] [data-role-permission-stricter]`)).toBeNull();
            hits.staleGetDroppedAfterSave += 1;
          }

          // Active DOM must never contain another manager's role rows.
          for (const other of managers) {
            if (other !== activeMgr) {
              expect(host.querySelector(`[data-role-permission="worker-${other}"]`)).toBeNull();
            }
          }
        }
      }

      if (mounted) {
        act(() => root.unmount());
        host.remove();
      }
      host = document.createElement("div");
      document.body.appendChild(host);
      root = createRoot(host);
    }

    expect(hits.duplicateSaveBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.crossManagerGetDropped).toBeGreaterThanOrEqual(4);
    expect(hits.crossManagerSaveDropped).toBeGreaterThanOrEqual(2);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(4);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
  });
});
