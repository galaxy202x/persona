// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setPairedToken, setToken, type api } from "../../lib/api";
import { chooseManager, resetManagerChoice } from "../../lib/manager-choice";
import { createPrng } from "../../test/mbt-engine";
import { AgentApprovalRouting, type AgentRoutingProfile } from "./AgentApprovalRouting";

type Profile = AgentRoutingProfile & { manager?: string };

interface ApiCall {
  id: number;
  manager: string;
  owner: string;
  json: Record<string, unknown>;
  settled: boolean;
  resolve: (v: Profile) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
const toasts: { text: string; tone?: string }[] = [];
let nextCallId = 1;

vi.mock("../../ui/atoms", async (orig) => {
  const actual = await orig<typeof import("../../ui/atoms")>();
  return {
    ...actual,
    toast: (text: string, tone?: string) => {
      toasts.push({ text, tone });
    },
  };
});

function makeScopedApi(manager: string): typeof api {
  return (<T,>(_path: string, options?: { json?: Record<string, unknown> }) =>
    new Promise<T>((resolve, reject) => {
      const entry: ApiCall = {
        id: nextCallId++,
        manager,
        owner: credentialOwner(),
        json: options?.json ?? {},
        settled: false,
        resolve: (v) => {
          entry.settled = true;
          resolve(v as T);
        },
        reject: (e) => {
          entry.settled = true;
          reject(e);
        },
      };
      calls.push(entry);
    })) as typeof api;
}

const mkProfile = (manager: string, scope: string): Profile => ({
  manager,
  agent_card_supervision: scope,
});

let host: HTMLDivElement;
let root: Root;

const getSelect = () => host.querySelector<HTMLSelectElement>("select");
const selectScope = async (value: string) => {
  const sel = getSelect()!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(sel, value);
    sel.dispatchEvent(new Event("change", { bubbles: true }));
  });
};

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  calls.length = 0;
  toasts.length = 0;
  nextCallId = 1;
  resetManagerChoice();
  setToken("aar-init");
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

describe("AgentApprovalRouting fencing", () => {
  it("blocks same-tick duplicate changes and fences PUT responses and error toasts across manager switches", async () => {
    await act(async () => setToken("aar-owner-a"));
    chooseManager("mgr-a");
    const onSaved = vi.fn();
    const apiA = makeScopedApi("mgr-a");
    const apiB = makeScopedApi("mgr-b");

    await act(async () =>
      root.render(<AgentApprovalRouting info={mkProfile("mgr-a", "all")} manager="mgr-a" scopedApi={apiA} onSaved={onSaved} />),
    );

    // Same-tick duplicate change events must only dispatch one PUT.
    const sel = getSelect()!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(sel, "off");
      sel.dispatchEvent(new Event("change", { bubbles: true }));
      Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(sel, "supervised");
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(calls).toHaveLength(1);
    const putA = calls[0];
    expect(putA).toMatchObject({ manager: "mgr-a", json: { agent_card_supervision: "off" } });
    expect(getSelect()?.disabled).toBe(true);

    // Switch to mgr-b in place while putA is in flight.
    chooseManager("mgr-b");
    await act(async () =>
      root.render(<AgentApprovalRouting info={mkProfile("mgr-b", "supervised")} manager="mgr-b" scopedApi={apiB} onSaved={onSaved} />),
    );
    expect(getSelect()?.disabled).toBe(false);
    expect(getSelect()?.value).toBe("supervised");

    // Late resolution from mgr-a must not call onSaved.
    await act(async () => putA.resolve(mkProfile("mgr-a", "off")));
    expect(onSaved).not.toHaveBeenCalled();

    // Start a write on mgr-b, switch back to mgr-a, and reject mgr-b: no error toast on mgr-a.
    await selectScope("main_only");
    expect(calls).toHaveLength(2);
    const putB = calls[1];
    chooseManager("mgr-a");
    await act(async () =>
      root.render(<AgentApprovalRouting info={mkProfile("mgr-a", "all")} manager="mgr-a" scopedApi={apiA} onSaved={onSaved} />),
    );
    expect(getSelect()?.disabled).toBe(false);
    await act(async () => putB.reject(new Error("mgr-b-failed")));
    expect(toasts).toHaveLength(0);
    expect(onSaved).not.toHaveBeenCalled();
  });

  it("delivers same-scope onSaved after local unmount while suppressing cross-owner callbacks and toasts", async () => {
    await act(async () => setToken("aar-same"));
    chooseManager("mgr-a");
    const onSaved = vi.fn();
    const apiA = makeScopedApi("mgr-a");

    await act(async () =>
      root.render(<AgentApprovalRouting info={mkProfile("mgr-a", "all")} manager="mgr-a" scopedApi={apiA} onSaved={onSaved} />),
    );
    await selectScope("off");
    const putSame = calls[0];
    await act(async () => root.unmount());

    // Local unmount under SAME (manager, owner) must still reconcile parent via onSaved.
    await act(async () => putSame.resolve(mkProfile("mgr-a", "off")));
    expect(onSaved).toHaveBeenCalledTimes(1);
    expect(onSaved).toHaveBeenCalledWith({ agent_card_supervision: "off", agent_cards_to_owner: undefined });

    // Remount, start write, switch credentialOwner on same manager -> busy unlocks and old PUT is fenced.
    root = createRoot(host);
    onSaved.mockClear();
    await act(async () =>
      root.render(<AgentApprovalRouting info={mkProfile("mgr-a", "all")} manager="mgr-a" scopedApi={apiA} onSaved={onSaved} />),
    );
    await selectScope("main_only");
    const putCross = calls[1];
    expect(getSelect()?.disabled).toBe(true);

    await act(async () => setPairedToken("aar-other"));
    expect(getSelect()?.disabled).toBe(false);

    await act(async () => putCross.resolve(mkProfile("mgr-a", "main_only")));
    expect(onSaved).not.toHaveBeenCalled();
    expect(toasts).toHaveLength(0);
  });

  it("bounded seeded interleaving property holds across manager/owner switches, double-changes, and local unmount", async () => {
    const seeds = [37, 67, 103, 131, 167];
    const managers = ["mgr-a", "mgr-b"] as const;
    const scopes = ["main_only", "supervised", "all", "off"] as const;
    const apis = {
      "mgr-a": makeScopedApi("mgr-a"),
      "mgr-b": makeScopedApi("mgr-b"),
    } as const;
    const tokens = ["aar-tok-a", "aar-tok-b"] as const;
    const hits = {
      ownerSwitchSameManager: 0,
      managerSwitch: 0,
      sameScopeUnmountedOnSaved: 0,
      crossScopeOnSavedBlocked: 0,
      liveWriteSucceeded: 0,
      liveWriteFailed: 0,
      doubleChangeBlocked: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      toasts.length = 0;
      nextCallId = 1;

      await act(async () => setPairedToken(`aar-init-s${seed}`));
      let curOwner = credentialOwner();
      let curManager: (typeof managers)[number] = managers[0];
      chooseManager(curManager);
      let mounted = true;
      let scopeEpoch = 1;
      let mountToken = 1;
      const profiles: Record<string, Profile> = {
        "mgr-a": mkProfile("mgr-a", "all"),
        "mgr-b": mkProfile("mgr-b", "supervised"),
      };
      const model = {
        busy: false,
        expectedOnSaved: 0,
        expectedToasts: 0,
      };

      const onSaved = vi.fn((patch: AgentRoutingProfile) => {
        profiles[curManager] = { ...profiles[curManager], ...patch };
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
          root.render(
            <AgentApprovalRouting info={profiles[curManager]} manager={curManager} scopedApi={apis[curManager]} onSaved={onSaved} />,
          ),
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
        const sel = getSelect();
        expect(sel).not.toBeNull();
        expect(sel!.value).toBe(profiles[curManager].agent_card_supervision);
        expect(sel!.disabled).toBe(model.busy);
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
              const saved = mkProfile(req.call.manager, String(req.call.json.agent_card_supervision));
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
            model.busy = false;
            root = createRoot(host);
            await renderCurrent();
          }
          continue;
        }

        if (action < 28 && livePut) {
          if (rng.bool(0.6)) {
            const saved = mkProfile(livePut.call.manager, String(livePut.call.json.agent_card_supervision));
            model.busy = false;
            model.expectedOnSaved++;
            hits.liveWriteSucceeded++;
            await act(async () => livePut.call.resolve(saved));
            await renderCurrent();
          } else {
            model.busy = false;
            model.expectedToasts++;
            hits.liveWriteFailed++;
            await act(async () => livePut.call.reject(new Error(`put-err-${livePut.call.id}`)));
          }
        } else if (action < 48 && otherPuts.length > 0) {
          const req = rng.pick(otherPuts);
          const sameScope = req.mountToken !== mountToken
            ? req.call.manager === curManager && req.call.owner === curOwner
            : req.scopeEpoch === scopeEpoch && req.call.owner === curOwner;
          if (rng.bool(0.6)) {
            const saved = mkProfile(req.call.manager, String(req.call.json.agent_card_supervision));
            if (sameScope) {
              model.expectedOnSaved++;
              hits.sameScopeUnmountedOnSaved++;
            } else {
              hits.crossScopeOnSavedBlocked++;
            }
            await act(async () => req.call.resolve(saved));
            if (sameScope) await renderCurrent();
          } else {
            if (!sameScope) hits.crossScopeOnSavedBlocked++;
            await act(async () => req.call.reject(new Error(`stale-err-${req.call.id}`)));
          }
        } else if (action < 68 && !model.busy) {
          const curVal = profiles[curManager].agent_card_supervision!;
          const otherChoices = scopes.filter((s) => s !== curVal);
          const next1 = rng.pick(otherChoices);
          const next2 = rng.pick(otherChoices);
          const doDouble = rng.bool(0.45);
          const sel = getSelect()!;
          const before = calls.length;
          model.busy = true;
          await act(async () => {
            Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(sel, next1);
            sel.dispatchEvent(new Event("change", { bubbles: true }));
            if (doDouble) {
              Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(sel, next2);
              sel.dispatchEvent(new Event("change", { bubbles: true }));
            }
          });
          expect(calls.length - before).toBe(1);
          if (doDouble) hits.doubleChangeBlocked++;
          syncNewCalls();
        } else if (action < 75) {
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          scopeEpoch++;
          model.busy = false;
          hits.ownerSwitchSameManager++;
        } else if (action < 84) {
          curManager = curManager === managers[0] ? managers[1] : managers[0];
          chooseManager(curManager);
          scopeEpoch++;
          model.busy = false;
          hits.managerSwitch++;
          await renderCurrent();
        } else {
          mounted = false;
          model.busy = false;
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
    expect(hits.liveWriteFailed).toBeGreaterThan(0);
    expect(hits.doubleChangeBlocked).toBeGreaterThan(0);
  });
});
