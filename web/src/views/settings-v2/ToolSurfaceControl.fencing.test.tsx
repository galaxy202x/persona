// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { ApiError, credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { chooseManager, resetManagerChoice } from "../../lib/manager-choice";
import { createPrng } from "../../test/mbt-engine";
import type { ToolSurfaceConfig, ToolSurfaceMode } from "./capabilities-api";
import { ToolSurfaceControl } from "./ToolSurfaceControl";

interface GetCall {
  id: number;
  kind: "get";
  manager: string;
  owner: string;
  signal?: AbortSignal;
  settled: boolean;
  resolve: (v: ToolSurfaceConfig) => void;
  reject: (e: Error) => void;
}

interface PutCall {
  id: number;
  kind: "put";
  manager: string;
  owner: string;
  mode: ToolSurfaceMode;
  expectedConfiguredMode: ToolSurfaceMode;
  settled: boolean;
  resolve: (v: ToolSurfaceConfig) => void;
  reject: (e: Error) => void;
}

type Call = GetCall | PutCall;

const calls: Call[] = [];
let nextCallId = 1;

vi.mock("./capabilities-api", async (orig) => {
  const actual = await orig<typeof import("./capabilities-api")>();
  return {
    ...actual,
    getToolSurface: (manager: string, signal?: AbortSignal) =>
      new Promise<ToolSurfaceConfig>((resolve, reject) => {
        const entry: GetCall = {
          id: nextCallId++,
          kind: "get",
          manager,
          owner: credentialOwner(),
          signal,
          settled: false,
          resolve: (v) => {
            entry.settled = true;
            resolve(v);
          },
          reject: (e) => {
            entry.settled = true;
            reject(e);
          },
        };
        calls.push(entry);
      }),
    putToolSurface: (manager: string, mode: ToolSurfaceMode, expectedConfiguredMode: ToolSurfaceMode) =>
      new Promise<ToolSurfaceConfig>((resolve, reject) => {
        const entry: PutCall = {
          id: nextCallId++,
          kind: "put",
          manager,
          owner: credentialOwner(),
          mode,
          expectedConfiguredMode,
          settled: false,
          resolve: (v) => {
            entry.settled = true;
            resolve(v);
          },
          reject: (e) => {
            entry.settled = true;
            reject(e);
          },
        };
        calls.push(entry);
      }),
  };
});

const mkConfig = (mode: ToolSurfaceMode): ToolSurfaceConfig => ({
  configured_mode: mode,
  effective_mode: mode,
  source: "settings",
  includes_directions: false,
});

let host: HTMLDivElement;
let root: Root;

const getSwitch = () => host.querySelector<HTMLButtonElement>('[role="switch"]');
const getConfirmButton = () => document.body.querySelector<HTMLButtonElement>('[data-testid="cap-surface-confirm"]');
const getAlert = () => host.querySelector<HTMLElement>('[role="alert"]');

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  calls.length = 0;
  nextCallId = 1;
  resetManagerChoice();
  setToken("tsc-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
  await initI18n("zh-Hans");
});

describe("ToolSurfaceControl fencing", () => {
  it("clears stale config when switching to an unsupported manager and blocks same-tick duplicate confirms", async () => {
    await act(async () => setToken("tsc-owner-a"));
    chooseManager("mgr-a");
    const onChanged = vi.fn();

    await act(async () => root.render(<ToolSurfaceControl manager="mgr-a" onChanged={onChanged} />));
    expect(calls).toHaveLength(1);
    await act(async () => (calls[0] as GetCall).resolve(mkConfig("legacy")));
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("false");

    // Open confirm dialog and double-click Confirm in the same tick: only one PUT may fire.
    await act(async () => getSwitch()!.click());
    const confirmBtn = getConfirmButton();
    expect(confirmBtn).not.toBeNull();
    await act(async () => {
      confirmBtn!.click();
      confirmBtn!.click();
    });
    expect(calls.filter((c) => c.kind === "put")).toHaveLength(1);
    const putA = calls[1] as PutCall;
    expect(putA).toMatchObject({ manager: "mgr-a", mode: "compact", expectedConfiguredMode: "legacy" });

    // Switch to mgr-b which returns 404 unsupported: mgr-a's config and dialog must clear immediately.
    chooseManager("mgr-b");
    await act(async () => root.render(<ToolSurfaceControl manager="mgr-b" onChanged={onChanged} />));
    expect(getSwitch()).toBeNull();
    expect(getConfirmButton()).toBeNull();
    const getB = calls[2] as GetCall;
    expect(getB).toMatchObject({ kind: "get", manager: "mgr-b" });
    await act(async () => getB.reject(new ApiError(404, "not found", { code: "not_found" })));
    expect(getSwitch()).toBeNull();

    // Late 409 conflict from mgr-a's PUT must not call onChanged, set saveError, or trigger reload on mgr-b.
    const countBefore = calls.length;
    await act(async () => putA.reject(new ApiError(409, "conflict", { code: "conflict" })));
    expect(onChanged).not.toHaveBeenCalled();
    expect(getAlert()).toBeNull();
    expect(calls.length).toBe(countBefore);
  });

  it("delivers same-scope onChanged after local unmount while fencing credential-owner switches", async () => {
    await act(async () => setToken("tsc-same"));
    chooseManager("mgr-a");
    const onChanged = vi.fn();

    await act(async () => root.render(<ToolSurfaceControl manager="mgr-a" onChanged={onChanged} />));
    await act(async () => (calls[0] as GetCall).resolve(mkConfig("legacy")));
    await act(async () => getSwitch()!.click());
    await act(async () => getConfirmButton()!.click());
    const putSame = calls[1] as PutCall;

    // Local unmount under SAME (manager, owner): resolving PUT still calls onChanged once.
    await act(async () => root.unmount());
    await act(async () => putSame.resolve(mkConfig("compact")));
    expect(onChanged).toHaveBeenCalledTimes(1);

    // Remount under Owner A, start PUT, switch to Owner B: must re-fetch and suppress Owner A's PUT.
    root = createRoot(host);
    onChanged.mockClear();
    await act(async () => root.render(<ToolSurfaceControl manager="mgr-a" onChanged={onChanged} />));
    await act(async () => (calls[2] as GetCall).resolve(mkConfig("legacy")));
    await act(async () => getSwitch()!.click());
    await act(async () => getConfirmButton()!.click());
    const putOldOwner = calls[3] as PutCall;

    await act(async () => setPairedToken("tsc-other"));
    expect(getSwitch()).toBeNull();
    expect(getConfirmButton()).toBeNull();
    const getNewOwner = calls[4] as GetCall;
    expect(getNewOwner.kind).toBe("get");
    await act(async () => getNewOwner.resolve(mkConfig("legacy")));
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("false");

    await act(async () => putOldOwner.resolve(mkConfig("compact")));
    expect(onChanged).not.toHaveBeenCalled();
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("false");
  });

  it("bounded seeded interleaving property holds across GET/PUT races, manager/owner switches, double-clicks, and unmount", async () => {
    const seeds = [41, 71, 107, 137, 173];
    const managers = ["mgr-a", "mgr-b"] as const;
    const tokens = ["tsc-tok-a", "tsc-tok-b"] as const;
    const hits = {
      getLive: 0,
      getStale: 0,
      putSuccessLive: 0,
      putFailLive: 0,
      sameScopeUnmountedOnChanged: 0,
      crossScopeOnChangedBlocked: 0,
      managerSwitch: 0,
      ownerSwitch: 0,
      doubleConfirmBlocked: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      nextCallId = 1;

      await act(async () => setPairedToken(`tsc-init-s${seed}`));
      let curOwner = credentialOwner();
      let curManager: (typeof managers)[number] = managers[0];
      chooseManager(curManager);
      let mounted = true;
      let scopeEpoch = 1;
      let mountToken = 1;
      const model: {
        mode: ToolSurfaceMode | null;
        pending: ToolSurfaceMode | null;
        saving: boolean;
        saveError: boolean;
        expectedOnChanged: number;
      } = {
        mode: null,
        pending: null,
        saving: false,
        saveError: false,
        expectedOnChanged: 0,
      };

      const onChanged = vi.fn();

      interface Tracked {
        call: Call;
        scopeEpoch: number;
        mountToken: number;
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = () => {
        for (const c of calls) {
          if (!tracked.has(c.id)) tracked.set(c.id, { call: c, scopeEpoch, mountToken });
        }
      };

      const renderCurrent = async () => {
        await act(async () => root.render(<ToolSurfaceControl manager={curManager} onChanged={onChanged} />));
        syncNewCalls();
      };
      await renderCurrent();

      const assertInvariants = () => {
        const livePuts = [...tracked.values()].filter(
          (r) => !r.call.settled && r.call.kind === "put" && mounted && r.scopeEpoch === scopeEpoch && r.mountToken === mountToken,
        );
        expect(livePuts.length).toBeLessThanOrEqual(1);
        expect(onChanged).toHaveBeenCalledTimes(model.expectedOnChanged);

        if (!mounted) return;
        const sw = getSwitch();
        if (model.mode === null) {
          expect(sw).toBeNull();
        } else {
          expect(sw).not.toBeNull();
          expect(sw!.getAttribute("aria-checked")).toBe(String(model.mode === "compact"));
          expect(sw!.disabled).toBe(model.saving);
        }
        expect(Boolean(getConfirmButton())).toBe(model.pending !== null);
        expect(Boolean(getAlert())).toBe(model.saveError);
      };

      for (let step = 0; step < 52; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveReqs = pending.filter((r) => mounted && r.scopeEpoch === scopeEpoch && r.mountToken === mountToken);
        const livePut = liveReqs.find((r) => r.call.kind === "put");
        const liveGet = liveReqs.find((r) => r.call.kind === "get" && !r.call.signal?.aborted);
        const otherReqs = pending.filter((r) => r !== livePut && r !== liveGet);
        const action = rng.int(100);

        if (!mounted) {
          if (otherReqs.length > 0 && action < 55) {
            const req = rng.pick(otherReqs);
            if (req.call.kind === "get") {
              hits.getStale++;
              await act(async () => (req.call as GetCall).resolve(mkConfig("compact")));
            } else {
              const put = req.call as PutCall;
              const sameScope = put.manager === curManager && put.owner === curOwner;
              if (rng.bool(0.65)) {
                if (sameScope) {
                  model.expectedOnChanged++;
                  hits.sameScopeUnmountedOnChanged++;
                } else {
                  hits.crossScopeOnChangedBlocked++;
                }
                await act(async () => put.resolve(mkConfig(put.mode)));
              } else {
                if (!sameScope) hits.crossScopeOnChangedBlocked++;
                await act(async () => put.reject(new Error(`unm-err-${put.id}`)));
              }
            }
          } else if (action < 70) {
            const tok = rng.pick(tokens);
            await act(async () => setPairedToken(`${tok}-unm-s${seed}-${step}`));
            curOwner = credentialOwner();
            scopeEpoch++;
            hits.ownerSwitch++;
          } else {
            mounted = true;
            mountToken++;
            scopeEpoch++;
            model.mode = null;
            model.pending = null;
            model.saving = false;
            model.saveError = false;
            root = createRoot(host);
            await renderCurrent();
          }
          continue;
        }

        if (action < 22 && liveGet) {
          const mode: ToolSurfaceMode = rng.bool(0.5) ? "compact" : "legacy";
          model.mode = mode;
          hits.getLive++;
          await act(async () => (liveGet.call as GetCall).resolve(mkConfig(mode)));
        } else if (action < 42 && livePut) {
          const put = livePut.call as PutCall;
          if (rng.bool(0.6)) {
            model.mode = put.mode;
            model.pending = null;
            model.saving = false;
            model.saveError = false;
            model.expectedOnChanged++;
            hits.putSuccessLive++;
            await act(async () => put.resolve(mkConfig(put.mode)));
          } else {
            model.pending = null;
            model.saving = false;
            model.saveError = true;
            hits.putFailLive++;
            await act(async () => put.reject(new Error(`put-err-${put.id}`)));
          }
        } else if (action < 58 && otherReqs.length > 0) {
          const req = rng.pick(otherReqs);
          if (req.call.kind === "get") {
            hits.getStale++;
            await act(async () => (req.call as GetCall).resolve(mkConfig("compact")));
          } else {
            const put = req.call as PutCall;
            const sameScope = req.mountToken !== mountToken
              ? put.manager === curManager && put.owner === curOwner
              : req.scopeEpoch === scopeEpoch && put.owner === curOwner;
            if (rng.bool(0.6)) {
              if (sameScope) {
                model.expectedOnChanged++;
                hits.sameScopeUnmountedOnChanged++;
              } else {
                hits.crossScopeOnChangedBlocked++;
              }
              await act(async () => put.resolve(mkConfig(put.mode)));
            } else {
              if (!sameScope) hits.crossScopeOnChangedBlocked++;
              await act(async () => put.reject(new Error(`stale-err-${put.id}`)));
            }
          }
        } else if (action < 78 && model.mode !== null && !model.saving) {
          if (model.pending === null) {
            const nextMode: ToolSurfaceMode = model.mode === "compact" ? "legacy" : "compact";
            model.pending = nextMode;
            model.saveError = false;
            await act(async () => getSwitch()!.click());
          } else {
            const btn = getConfirmButton()!;
            const before = calls.length;
            const doDouble = rng.bool(0.45);
            model.saving = true;
            await act(async () => {
              btn.click();
              if (doDouble) btn.click();
            });
            expect(calls.length - before).toBe(1);
            if (doDouble) hits.doubleConfirmBlocked++;
            syncNewCalls();
          }
        } else if (action < 85) {
          const tok = rng.pick(tokens);
          scopeEpoch++;
          model.mode = null;
          model.pending = null;
          model.saving = false;
          model.saveError = false;
          hits.ownerSwitch++;
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          syncNewCalls();
        } else if (action < 92) {
          curManager = curManager === managers[0] ? managers[1] : managers[0];
          chooseManager(curManager);
          scopeEpoch++;
          model.mode = null;
          model.pending = null;
          model.saving = false;
          model.saveError = false;
          hits.managerSwitch++;
          await renderCurrent();
        } else {
          mounted = false;
          model.mode = null;
          model.pending = null;
          model.saving = false;
          model.saveError = false;
          await act(async () => root.unmount());
        }
      }

      assertInvariants();
      if (mounted) {
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.getLive).toBeGreaterThan(0);
    expect(hits.getStale).toBeGreaterThan(0);
    expect(hits.putSuccessLive).toBeGreaterThan(0);
    expect(hits.putFailLive).toBeGreaterThan(0);
    expect(hits.sameScopeUnmountedOnChanged).toBeGreaterThan(0);
    expect(hits.crossScopeOnChangedBlocked).toBeGreaterThan(0);
    expect(hits.managerSwitch).toBeGreaterThan(0);
    expect(hits.ownerSwitch).toBeGreaterThan(0);
    expect(hits.doubleConfirmBlocked).toBeGreaterThan(0);
  });
});
