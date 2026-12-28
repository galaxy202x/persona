// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { chooseManager, MANAGER_HEADER, resetManagerChoice } from "../../lib/manager-choice";
import { createPrng } from "../../test/mbt-engine";
import { WatchStallSettings } from "./WatchStallSettings";

interface WatchProfile {
  manager?: string;
  watch_stall_guard?: boolean;
  watch_max_wait_minutes?: number;
  watch_stall_after_minutes?: number;
  watch_stall_escalate_minutes?: number;
}

interface ApiCall {
  id: number;
  manager: string;
  owner: string;
  patch: Partial<WatchProfile>;
  settled: boolean;
  resolve: (v: WatchProfile) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
const toasts: { text: string; tone?: string }[] = [];
let nextCallId = 1;

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (_path: string, options?: { headers?: Record<string, string>; json?: Partial<WatchProfile> }) =>
      new Promise<WatchProfile>((resolve, reject) => {
        const entry: ApiCall = {
          id: nextCallId++,
          manager: options?.headers?.[MANAGER_HEADER] ?? "",
          owner: actual.credentialOwner(),
          patch: options?.json ?? {},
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

const mkProfile = (manager: string, on: boolean, maxWait = 240): WatchProfile => ({
  manager,
  watch_stall_guard: on,
  watch_max_wait_minutes: maxWait,
  watch_stall_after_minutes: 90,
  watch_stall_escalate_minutes: 30,
});

let host: HTMLDivElement;
let root: Root;

const getSwitch = () => host.querySelector<HTMLButtonElement>('[role="switch"]');
const getNumbers = () => host.querySelectorAll<HTMLInputElement>('input[type="number"]');

function setInputValue(el: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, "value")!.set!;
  setter.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  calls.length = 0;
  toasts.length = 0;
  nextCallId = 1;
  resetManagerChoice();
  setToken("watch-stall-init");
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

describe("WatchStallSettings fencing", () => {
  it("blocks same-tick double-clicks and fences PUT responses, rollbacks, and onSaved across manager switches", async () => {
    await act(async () => setToken("watch-owner-a"));
    const onSaved = vi.fn();
    const profA = mkProfile("mgr-a", true, 240);
    const profB = mkProfile("mgr-b", false, 180);

    await act(async () => root.render(<WatchStallSettings manager="mgr-a" profile={profA} onSaved={onSaved} />));
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("true");

    // Rapid same-tick double-click must only dispatch one PUT.
    await act(async () => {
      getSwitch()!.click();
      getSwitch()!.click();
    });
    expect(calls).toHaveLength(1);
    const putA = calls[0];
    expect(putA).toMatchObject({ manager: "mgr-a", patch: { watch_stall_guard: false } });

    // Switch to mgr-b while mgr-a's PUT is still in flight.
    await act(async () => root.render(<WatchStallSettings manager="mgr-b" profile={profB} onSaved={onSaved} />));
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("false");
    expect(getSwitch()?.disabled).toBe(false);

    // Late rejection from mgr-a must NOT roll mgr-b's switch to true or fire a toast.
    await act(async () => putA.reject(new Error("mgr-a-failed")));
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("false");
    expect(toasts).toHaveLength(0);
    expect(onSaved).not.toHaveBeenCalled();

    // Start another write on mgr-b, switch back to mgr-a, and resolve mgr-b's PUT: onSaved must be suppressed.
    await act(async () => getSwitch()!.click());
    const putB = calls[1];
    expect(putB).toMatchObject({ manager: "mgr-b", patch: { watch_stall_guard: true } });
    await act(async () => root.render(<WatchStallSettings manager="mgr-a" profile={profA} onSaved={onSaved} />));
    await act(async () => putB.resolve(mkProfile("mgr-b", true, 180)));
    expect(onSaved).not.toHaveBeenCalled();
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("true");
  });

  it("delivers same-scope onSaved after local unmount, suppresses cross-owner onSaved, and rolls back failed numeric drafts", async () => {
    await act(async () => setToken("watch-owner-same"));
    const onSaved = vi.fn();
    const prof = mkProfile("mgr-a", true, 240);

    await act(async () => root.render(<WatchStallSettings manager="mgr-a" profile={prof} onSaved={onSaved} />));

    // Edit number field, blur to trigger PUT, then reject -> draft rolls back to 240.
    const first = getNumbers()[0];
    await act(async () => {
      setInputValue(first, "120");
      first.focus();
      first.blur();
    });
    expect(calls).toHaveLength(1);
    await act(async () => calls[0].reject(new Error("numeric-save-failed")));
    expect(getNumbers()[0].value).toBe("240");
    expect(toasts).toHaveLength(1);

    // Trigger switch write, then unmount locally (e.g. closing disclosure) under the SAME owner.
    await act(async () => getSwitch()!.click());
    const putSame = calls[1];
    await act(async () => root.unmount());

    // Same-scope resolution after local unmount MUST still deliver onSaved.
    const savedSame = mkProfile("mgr-a", false, 240);
    await act(async () => putSame.resolve(savedSame));
    expect(onSaved).toHaveBeenCalledTimes(1);
    expect(onSaved).toHaveBeenCalledWith(savedSame);

    // Remount, start a write under Owner A, then switch credentialOwner to Owner B on the same manager.
    root = createRoot(host);
    onSaved.mockClear();
    await act(async () => root.render(<WatchStallSettings manager="mgr-a" profile={prof} onSaved={onSaved} />));
    await act(async () => getSwitch()!.click());
    const putCross = calls[2];
    expect(getSwitch()?.disabled).toBe(true);

    await act(async () => setPairedToken("watch-owner-other"));
    // Owner B must synchronously release busy lock and restore stored profile state.
    expect(getSwitch()?.disabled).toBe(false);
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("true");

    // Owner A's late PUT resolution must NOT call onSaved into Owner B.
    await act(async () => putCross.resolve(mkProfile("mgr-a", false, 240)));
    expect(onSaved).not.toHaveBeenCalled();
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("true");
  });

  it("bounded seeded interleaving property holds across manager/owner switches, double-clicks, and local unmount", async () => {
    const seeds = [19, 43, 71, 103, 137];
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

      await act(async () => setPairedToken(`ws-init-s${seed}`));
      let curOwner = credentialOwner();
      let curManager: string = managers[0];
      chooseManager(curManager);
      let mounted = true;
      let scopeEpoch = 1; // increments ONLY on manager or owner change, NOT on local unmount!
      const profiles: Record<string, WatchProfile> = {
        "mgr-a": mkProfile("mgr-a", true, 240),
        "mgr-b": mkProfile("mgr-b", false, 180),
      };
      const model: {
        on: boolean;
        busy: boolean;
        prevOn: boolean | null;
        expectedOnSaved: number;
        expectedToasts: number;
      } = {
        on: profiles[curManager].watch_stall_guard!,
        busy: false,
        prevOn: null,
        expectedOnSaved: 0,
        expectedToasts: 0,
      };

      const onSaved = vi.fn((saved: WatchProfile) => {
        if (saved.manager) profiles[saved.manager] = { ...profiles[saved.manager], ...saved };
      });

      interface Tracked {
        call: ApiCall;
        scopeEpoch: number;
        mountToken: number;
      }
      let mountToken = 1;
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = () => {
        for (const c of calls) {
          if (!tracked.has(c.id)) {
            tracked.set(c.id, { call: c, scopeEpoch, mountToken });
          }
        }
      };

      const renderCurrent = async () => {
        await act(async () =>
          root.render(<WatchStallSettings manager={curManager} profile={profiles[curManager]} onSaved={onSaved} />),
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
        expect(sw!.getAttribute("aria-checked")).toBe(String(model.on));
        expect(sw!.disabled).toBe(model.busy);
      };

      for (let step = 0; step < 36; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const livePut = pending.find((r) => mounted && r.scopeEpoch === scopeEpoch && r.mountToken === mountToken);
        const otherPuts = pending.filter((r) => r !== livePut);
        const action = rng.int(100);

        if (!mounted) {
          if (otherPuts.length > 0 && action < 55) {
            const req = rng.pick(otherPuts);
            const sameScope = req.scopeEpoch === scopeEpoch && req.call.owner === curOwner;
            if (rng.bool(0.65)) {
              const saved = mkProfile(req.call.manager, req.call.patch.watch_stall_guard ?? true, 240);
              if (sameScope) {
                model.expectedOnSaved++;
                hits.sameScopeUnmountedOnSaved++;
              } else {
                hits.crossScopeOnSavedBlocked++;
              }
              await act(async () => req.call.resolve(saved));
            } else {
              if (!sameScope) hits.crossScopeOnSavedBlocked++;
              await act(async () => req.call.reject(new Error(`unmounted-err-${req.call.id}`)));
            }
          } else if (action < 70) {
            // Switch credentialOwner while unmounted!
            const tok = rng.pick(tokens);
            await act(async () => setPairedToken(`${tok}-unm-s${seed}-${step}`));
            curOwner = credentialOwner();
            scopeEpoch++;
            hits.ownerSwitchSameManager++;
          } else {
            mounted = true;
            mountToken++;
            model.on = profiles[curManager].watch_stall_guard!;
            model.busy = false;
            model.prevOn = null;
            root = createRoot(host);
            await renderCurrent();
          }
          continue;
        }

        if (action < 28 && livePut) {
          if (rng.bool(0.6)) {
            const nextVal = livePut.call.patch.watch_stall_guard ?? model.on;
            const saved = mkProfile(livePut.call.manager, nextVal, 240);
            model.on = nextVal;
            model.busy = false;
            model.prevOn = null;
            model.expectedOnSaved++;
            hits.liveWriteSucceeded++;
            await act(async () => livePut.call.resolve(saved));
            await renderCurrent();
          } else {
            model.on = model.prevOn ?? profiles[curManager].watch_stall_guard!;
            model.busy = false;
            model.prevOn = null;
            model.expectedToasts++;
            hits.liveWriteRollback++;
            await act(async () => livePut.call.reject(new Error(`put-err-${livePut.call.id}`)));
          }
        } else if (action < 48 && otherPuts.length > 0) {
          const req = rng.pick(otherPuts);
          const sameScope = req.scopeEpoch === scopeEpoch && req.call.owner === curOwner;
          if (rng.bool(0.6)) {
            const saved = mkProfile(req.call.manager, req.call.patch.watch_stall_guard ?? true, 240);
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
          model.prevOn = model.on;
          model.on = !model.on;
          model.busy = true;
          await act(async () => {
            sw.click();
            if (doDouble) sw.click();
          });
          expect(calls.length - before).toBe(1);
          if (doDouble) hits.doubleClickBlocked++;
          syncNewCalls();
        } else if (action < 79) {
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          scopeEpoch++;
          model.on = profiles[curManager].watch_stall_guard!;
          model.busy = false;
          model.prevOn = null;
          hits.ownerSwitchSameManager++;
        } else if (action < 90) {
          curManager = curManager === managers[0] ? managers[1] : managers[0];
          chooseManager(curManager);
          scopeEpoch++;
          model.on = profiles[curManager].watch_stall_guard!;
          model.busy = false;
          model.prevOn = null;
          hits.managerSwitch++;
          await renderCurrent();
        } else {
          mounted = false;
          model.busy = false;
          model.prevOn = null;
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
