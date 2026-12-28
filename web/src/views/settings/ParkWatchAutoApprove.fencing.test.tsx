// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { chooseManager, MANAGER_HEADER, resetManagerChoice } from "../../lib/manager-choice";
import { createPrng } from "../../test/mbt-engine";
import { ParkWatchAutoApprove } from "./ParkWatchAutoApprove";

interface ParkWatchProfile {
  manager?: string;
  park_watch_auto_approve?: boolean;
}

interface ApiCall {
  id: number;
  manager: string;
  owner: string;
  json: { park_watch_auto_approve: boolean };
  settled: boolean;
  resolve: (v: ParkWatchProfile) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
const toasts: { text: string; tone?: string }[] = [];
let nextCallId = 1;

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (_path: string, options?: { headers?: Record<string, string>; json?: { park_watch_auto_approve: boolean } }) =>
      new Promise<ParkWatchProfile>((resolve, reject) => {
        const entry: ApiCall = {
          id: nextCallId++,
          manager: options?.headers?.[MANAGER_HEADER] ?? "",
          owner: actual.credentialOwner(),
          json: options?.json ?? { park_watch_auto_approve: false },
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

vi.mock("../../ui/atoms", async (orig) => {
  const actual = await orig<typeof import("../../ui/atoms")>();
  return {
    ...actual,
    toast: (text: string, tone?: string) => {
      toasts.push({ text, tone });
    },
  };
});

const mkProfile = (manager: string, on: boolean): ParkWatchProfile => ({
  manager,
  park_watch_auto_approve: on,
});

let host: HTMLDivElement;
let root: Root;

const getSwitch = () => host.querySelector<HTMLButtonElement>('[role="switch"]');

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  calls.length = 0;
  toasts.length = 0;
  nextCallId = 1;
  resetManagerChoice();
  setToken("park-watch-init");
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

describe("ParkWatchAutoApprove fencing", () => {
  it("blocks same-tick double-clicks and fences PUT responses, rollbacks, and onSaved across manager switches", async () => {
    await act(async () => setToken("park-owner-a"));
    const onSaved = vi.fn();
    const profA = mkProfile("mgr-a", false);
    const profB = mkProfile("mgr-b", true);

    await act(async () => root.render(<ParkWatchAutoApprove manager="mgr-a" profile={profA} onSaved={onSaved} />));
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("false");

    // Rapid same-tick double-click must only dispatch one PUT.
    await act(async () => {
      getSwitch()!.click();
      getSwitch()!.click();
    });
    expect(calls).toHaveLength(1);
    const putA = calls[0];
    expect(putA).toMatchObject({ manager: "mgr-a", json: { park_watch_auto_approve: true } });

    // Switch to mgr-b while mgr-a's PUT is in flight.
    await act(async () => root.render(<ParkWatchAutoApprove manager="mgr-b" profile={profB} onSaved={onSaved} />));
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("true");
    expect(getSwitch()?.disabled).toBe(false);

    // Late rejection from mgr-a must not overwrite mgr-b's switch or show a toast.
    await act(async () => putA.reject(new Error("mgr-a-failed")));
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("true");
    expect(toasts).toHaveLength(0);
    expect(onSaved).not.toHaveBeenCalled();

    // Start a write on mgr-b, switch back to mgr-a, and resolve mgr-b's PUT: onSaved must be suppressed.
    await act(async () => getSwitch()!.click());
    const putB = calls[1];
    await act(async () => root.render(<ParkWatchAutoApprove manager="mgr-a" profile={profA} onSaved={onSaved} />));
    await act(async () => putB.resolve(mkProfile("mgr-b", false)));
    expect(onSaved).not.toHaveBeenCalled();
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("false");
  });

  it("delivers same-scope onSaved after local unmount while suppressing cross-owner and cross-manager callbacks", async () => {
    await act(async () => setToken("park-owner-same"));
    chooseManager("mgr-a");
    const onSaved = vi.fn();
    const prof = mkProfile("mgr-a", false);

    await act(async () => root.render(<ParkWatchAutoApprove manager="mgr-a" profile={prof} onSaved={onSaved} />));
    await act(async () => getSwitch()!.click());
    const putSame = calls[0];
    await act(async () => root.unmount());

    // Resolving after local unmount under the SAME owner & manager still reconciles parent state.
    const savedSame = mkProfile("mgr-a", true);
    await act(async () => putSame.resolve(savedSame));
    expect(onSaved).toHaveBeenCalledTimes(1);
    expect(onSaved).toHaveBeenCalledWith(savedSame);

    // Remount under Owner A, start a write, then switch credentialOwner to Owner B on the same manager.
    root = createRoot(host);
    onSaved.mockClear();
    await act(async () => root.render(<ParkWatchAutoApprove manager="mgr-a" profile={prof} onSaved={onSaved} />));
    await act(async () => getSwitch()!.click());
    const putCross = calls[1];
    expect(getSwitch()?.disabled).toBe(true);

    await act(async () => setPairedToken("park-owner-other"));
    expect(getSwitch()?.disabled).toBe(false);
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("false");

    await act(async () => putCross.resolve(mkProfile("mgr-a", true)));
    expect(onSaved).not.toHaveBeenCalled();
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("false");
  });

  it("bounded seeded interleaving property holds across manager/owner switches, double-clicks, and local unmount", async () => {
    const seeds = [23, 53, 79, 107, 149];
    const managers = ["mgr-a", "mgr-b"] as const;
    const tokens = ["tok-a", "tok-b"] as const;
    const hits = {
      ownerSwitchSameManager: 0,
      managerSwitch: 0,
      sameScopeUnmountedOnSaved: 0,
      crossScopeOnSavedBlocked: 0,
      liveWriteSucceeded: 0,
      liveWriteRollback: 0,
      doubleClickBlocked: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      toasts.length = 0;
      nextCallId = 1;

      await act(async () => setPairedToken(`pw-init-s${seed}`));
      let curOwner = credentialOwner();
      let curManager: string = managers[0];
      chooseManager(curManager);
      let mounted = true;
      let scopeEpoch = 1;
      let mountToken = 1;
      const profiles: Record<string, ParkWatchProfile> = {
        "mgr-a": mkProfile("mgr-a", false),
        "mgr-b": mkProfile("mgr-b", true),
      };
      const model: {
        value: boolean;
        busy: boolean;
        prevValue: boolean | null;
        expectedOnSaved: number;
        expectedToasts: number;
      } = {
        value: profiles[curManager].park_watch_auto_approve!,
        busy: false,
        prevValue: null,
        expectedOnSaved: 0,
        expectedToasts: 0,
      };

      const onSaved = vi.fn((saved: ParkWatchProfile) => {
        if (saved.manager) profiles[saved.manager] = { ...profiles[saved.manager], ...saved };
      });

      interface Tracked {
        call: ApiCall;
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
        await act(async () =>
          root.render(<ParkWatchAutoApprove manager={curManager} profile={profiles[curManager]} onSaved={onSaved} />),
        );
      };
      await renderCurrent();

      const assertInvariants = () => {
        const livePuts = [...tracked.values()].filter(
          (r) => !r.call.settled && mounted && r.scopeEpoch === scopeEpoch && r.mountToken === mountToken,
        );
        expect(livePuts.length).toBeLessThanOrEqual(1);
        expect(onSaved).toHaveBeenCalledTimes(model.expectedOnSaved);
        expect(toasts.length).toBe(model.expectedToasts);

        if (!mounted) return;
        const sw = getSwitch();
        expect(sw).not.toBeNull();
        expect(sw!.getAttribute("aria-checked")).toBe(String(model.value));
        expect(sw!.disabled).toBe(model.busy);
      };

      for (let step = 0; step < 48; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const livePut = pending.find((r) => mounted && r.scopeEpoch === scopeEpoch && r.mountToken === mountToken);
        const otherPuts = pending.filter((r) => r !== livePut);
        const action = rng.int(100);

        if (!mounted) {
          if (otherPuts.length > 0 && action < 55) {
            const req = rng.pick(otherPuts);
            const sameScope = req.call.manager === curManager && req.call.owner === curOwner;
            if (rng.bool(0.65)) {
              const saved = mkProfile(req.call.manager, req.call.json.park_watch_auto_approve);
              if (sameScope) {
                model.expectedOnSaved++;
                hits.sameScopeUnmountedOnSaved++;
              } else {
                hits.crossScopeOnSavedBlocked++;
              }
              await act(async () => req.call.resolve(saved));
            } else {
              if (!sameScope) hits.crossScopeOnSavedBlocked++;
              await act(async () => req.call.reject(new Error(`unm-err-${req.call.id}`)));
            }
          } else if (action < 70) {
            const tok = rng.pick(tokens);
            await act(async () => setPairedToken(`${tok}-unm-s${seed}-${step}`));
            curOwner = credentialOwner();
            scopeEpoch++;
            hits.ownerSwitchSameManager++;
          } else {
            mounted = true;
            mountToken++;
            model.value = profiles[curManager].park_watch_auto_approve!;
            model.busy = false;
            model.prevValue = null;
            root = createRoot(host);
            await renderCurrent();
          }
          continue;
        }

        if (action < 28 && livePut) {
          if (rng.bool(0.6)) {
            const nextVal = livePut.call.json.park_watch_auto_approve;
            const saved = mkProfile(livePut.call.manager, nextVal);
            model.value = nextVal;
            model.busy = false;
            model.prevValue = null;
            model.expectedOnSaved++;
            hits.liveWriteSucceeded++;
            await act(async () => livePut.call.resolve(saved));
            await renderCurrent();
          } else {
            model.value = model.prevValue ?? profiles[curManager].park_watch_auto_approve!;
            model.busy = false;
            model.prevValue = null;
            model.expectedToasts++;
            hits.liveWriteRollback++;
            await act(async () => livePut.call.reject(new Error(`put-err-${livePut.call.id}`)));
          }
        } else if (action < 48 && otherPuts.length > 0) {
          const req = rng.pick(otherPuts);
          // An in-place manager change incremented that instance's scopeEpochRef; a request from a
          // previously unmounted instance still reconciles only when both owner and chosenManager match.
          const sameScope = req.mountToken !== mountToken
            ? req.call.manager === curManager && req.call.owner === curOwner
            : req.scopeEpoch === scopeEpoch && req.call.owner === curOwner;
          if (rng.bool(0.6)) {
            const saved = mkProfile(req.call.manager, req.call.json.park_watch_auto_approve);
            if (sameScope) {
              model.expectedOnSaved++;
              hits.sameScopeUnmountedOnSaved++;
            } else {
              hits.crossScopeOnSavedBlocked++;
            }
            await act(async () => req.call.resolve(saved));
          } else {
            if (!sameScope) hits.crossScopeOnSavedBlocked++;
            await act(async () => req.call.reject(new Error(`stale-err-${req.call.id}`)));
          }
        } else if (action < 68 && !model.busy) {
          const sw = getSwitch()!;
          const before = calls.length;
          const doDouble = rng.bool(0.45);
          model.prevValue = model.value;
          model.value = !model.value;
          model.busy = true;
          await act(async () => {
            sw.click();
            if (doDouble) sw.click();
          });
          expect(calls.length - before).toBe(1);
          if (doDouble) hits.doubleClickBlocked++;
          syncNewCalls();
        } else if (action < 75) {
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          scopeEpoch++;
          model.value = profiles[curManager].park_watch_auto_approve!;
          model.busy = false;
          model.prevValue = null;
          hits.ownerSwitchSameManager++;
        } else if (action < 84) {
          curManager = curManager === managers[0] ? managers[1] : managers[0];
          chooseManager(curManager);
          scopeEpoch++;
          model.value = profiles[curManager].park_watch_auto_approve!;
          model.busy = false;
          model.prevValue = null;
          hits.managerSwitch++;
          await renderCurrent();
        } else {
          mounted = false;
          model.busy = false;
          model.prevValue = null;
          await act(async () => root.unmount());
        }
      }

      assertInvariants();
      if (mounted) {
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.ownerSwitchSameManager).toBeGreaterThan(0);
    expect(hits.managerSwitch).toBeGreaterThan(0);
    expect(hits.sameScopeUnmountedOnSaved).toBeGreaterThan(0);
    expect(hits.crossScopeOnSavedBlocked).toBeGreaterThan(0);
    expect(hits.liveWriteSucceeded).toBeGreaterThan(0);
    expect(hits.liveWriteRollback).toBeGreaterThan(0);
    expect(hits.doubleClickBlocked).toBeGreaterThan(0);
  });
});
