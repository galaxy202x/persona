// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, getToken, setPairedToken, setToken } from "../../lib/api";
import { chooseManager, MANAGER_HEADER, resetManagerChoice } from "../../lib/manager-choice";
import { createPrng } from "../../test/mbt-engine";
import { AgentAutoNaming, type AgentAutoNamingState } from "./AgentAutoNaming";

interface ApiCall {
  id: number;
  manager: string;
  owner: string;
  token: string;
  json: Partial<AgentAutoNamingState>;
  settled: boolean;
  resolve: (v: AgentAutoNamingState) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
let nextCallId = 1;

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (
      _path: string,
      options?: {
        headers?: Record<string, string>;
        token?: string;
        tokenOwner?: string;
        json?: Partial<AgentAutoNamingState>;
      },
    ) =>
      new Promise<AgentAutoNamingState>((resolve, reject) => {
        const entry: ApiCall = {
          id: nextCallId++,
          manager: options?.headers?.[MANAGER_HEADER] ?? "",
          owner: options?.tokenOwner ?? actual.credentialOwner(),
          token: options?.token ?? actual.getToken(),
          json: options?.json ?? {},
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

const mkInfo = (
  manager: string,
  overrides: Partial<AgentAutoNamingState> = {},
): AgentAutoNamingState => ({
  manager,
  agent_auto_naming: true,
  agent_auto_naming_max: 5,
  agent_auto_naming_interval_hours: 24,
  ...overrides,
});

let host: HTMLDivElement;
let root: Root;

const getMainSwitch = () => host.querySelectorAll<HTMLButtonElement>('[role="switch"]')[0] ?? null;
const getAlert = () => host.querySelector<HTMLElement>('[role="alert"]');
const getMaxInput = () => host.querySelectorAll<HTMLInputElement>('input[type="number"]')[0] ?? null;

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  calls.length = 0;
  nextCallId = 1;
  resetManagerChoice();
  setToken("auto-naming-init");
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

describe("AgentAutoNaming fencing", () => {
  it("fences PUT responses, errors, busy lock, and drafts across in-place manager switches and same-tick double-clicks", async () => {
    await act(async () => setToken("an-owner-a"));
    const ownerA = credentialOwner();
    chooseManager("mgr-a");
    const onSaved = vi.fn();
    const infoA = mkInfo("mgr-a", { agent_auto_naming: true, agent_auto_naming_max: 5 });
    const infoB = mkInfo("mgr-b", { agent_auto_naming: true, agent_auto_naming_max: 5 });

    await act(async () => root.render(<AgentAutoNaming info={infoA} manager="mgr-a" owner={ownerA} onSaved={onSaved} />));

    // Type an uncommitted draft in mgr-a, then start a toggle write (with same-tick double-click).
    const inputA = getMaxInput()!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(inputA, "99");
      inputA.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(getMaxInput()?.value).toBe("99");

    await act(async () => {
      getMainSwitch()!.click();
      getMainSwitch()!.click();
    });
    expect(calls).toHaveLength(1);
    const putA = calls[0];
    expect(putA).toMatchObject({ manager: "mgr-a", owner: ownerA, json: { agent_auto_naming: false } });
    expect(getMainSwitch()?.disabled).toBe(true);

    // Switch manager in place (no key remount, matching AutomationPage / AssistantSettings).
    chooseManager("mgr-b");
    await act(async () => root.render(<AgentAutoNaming info={infoB} manager="mgr-b" owner={ownerA} onSaved={onSaved} />));
    // Must immediately unlock busy and discard mgr-a's draft even though maximum is identical (5).
    expect(getMainSwitch()?.disabled).toBe(false);
    expect(getMaxInput()?.value).toBe("5");

    // Stale mgr-a resolution must not call onSaved or affect mgr-b.
    await act(async () => putA.resolve(mkInfo("mgr-a", { agent_auto_naming: false })));
    expect(onSaved).not.toHaveBeenCalled();

    // Start a write on mgr-b, switch back to mgr-a, then reject mgr-b: no error on mgr-a.
    await act(async () => getMainSwitch()!.click());
    expect(calls).toHaveLength(2);
    const putB = calls[1];
    chooseManager("mgr-a");
    await act(async () => root.render(<AgentAutoNaming info={infoA} manager="mgr-a" owner={ownerA} onSaved={onSaved} />));
    expect(getMainSwitch()?.disabled).toBe(false);
    await act(async () => putB.reject(new Error("mgr-b-failed")));
    expect(getAlert()).toBeNull();
    expect(onSaved).not.toHaveBeenCalled();
  });

  it("recovers from credential-owner switches without wedging admission, uses fresh token, and delivers same-scope onSaved after local unmount", async () => {
    await act(async () => setToken("an-token-1"));
    const ownerA = credentialOwner();
    chooseManager("mgr-a");
    const onSaved = vi.fn();
    const infoA = mkInfo("mgr-a", { agent_auto_naming: false });

    await act(async () => root.render(<AgentAutoNaming info={infoA} manager="mgr-a" owner={ownerA} onSaved={onSaved} />));
    await act(async () => getMainSwitch()!.click());
    expect(calls).toHaveLength(1);
    const putA = calls[0];
    expect(putA.token).toBe("an-token-1");

    // Switch credential owner while putA is in flight.
    await act(async () => setPairedToken("an-token-2"));
    const ownerB = credentialOwner();
    expect(ownerB).not.toBe(ownerA);
    await act(async () => root.render(<AgentAutoNaming info={infoA} manager="mgr-a" owner={ownerB} onSaved={onSaved} />));
    expect(getMainSwitch()?.disabled).toBe(false);

    // Settling old owner's PUT must not call onSaved or wedge admission.
    await act(async () => putA.resolve(mkInfo("mgr-a", { agent_auto_naming: true })));
    expect(onSaved).not.toHaveBeenCalled();

    // New owner must be able to save using the current token (not the mount-captured an-token-1).
    await act(async () => getMainSwitch()!.click());
    expect(calls).toHaveLength(2);
    const putB = calls[1];
    expect(putB.token).toBe("an-token-2");
    expect(putB.owner).toBe(ownerB);

    // Local unmount on the SAME (manager, owner) must still deliver onSaved reconciliation.
    await act(async () => root.unmount());
    const savedB = mkInfo("mgr-a", { agent_auto_naming: true });
    await act(async () => putB.resolve(savedB));
    expect(onSaved).toHaveBeenCalledTimes(1);
    expect(onSaved).toHaveBeenCalledWith({
      agent_auto_naming: true,
      agent_auto_naming_max: 5,
      agent_auto_naming_interval_hours: 24,
    });
  });

  it("bounded seeded interleaving property holds across manager/owner switches, double-clicks, and local unmount", async () => {
    const seeds = [19, 41, 73, 109, 151];
    const managers = ["mgr-a", "mgr-b"] as const;
    const tokens = ["an-tok-a", "an-tok-b"] as const;
    const hits = {
      ownerSwitchSameManager: 0,
      managerSwitch: 0,
      sameScopeUnmountedOnSaved: 0,
      crossScopeOnSavedBlocked: 0,
      liveWriteSucceeded: 0,
      liveWriteFailed: 0,
      doubleClickBlocked: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      nextCallId = 1;

      await act(async () => setPairedToken(`an-init-s${seed}`));
      let curOwner = credentialOwner();
      let curManager: string = managers[0];
      chooseManager(curManager);
      let mounted = true;
      let scopeEpoch = 1;
      let mountToken = 1;
      const infos: Record<string, AgentAutoNamingState> = {
        "mgr-a": mkInfo("mgr-a", { agent_auto_naming: false }),
        "mgr-b": mkInfo("mgr-b", { agent_auto_naming: true }),
      };
      const model = {
        busy: false,
        hasError: false,
        expectedOnSaved: 0,
      };

      const onSaved = vi.fn((patch: AgentAutoNamingState) => {
        infos[curManager] = { ...infos[curManager], ...patch };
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
          root.render(<AgentAutoNaming info={infos[curManager]} manager={curManager} owner={curOwner} onSaved={onSaved} />),
        );
      };
      await renderCurrent();

      const assertInvariants = () => {
        const livePuts = [...tracked.values()].filter(
          (r) => !r.call.settled && mounted && r.scopeEpoch === scopeEpoch && r.mountToken === mountToken,
        );
        expect(livePuts.length).toBeLessThanOrEqual(1);
        expect(onSaved).toHaveBeenCalledTimes(model.expectedOnSaved);

        if (!mounted) return;
        const sw = getMainSwitch();
        expect(sw).not.toBeNull();
        expect(sw!.getAttribute("aria-checked")).toBe(String(infos[curManager].agent_auto_naming));
        expect(sw!.disabled).toBe(model.busy);
        expect(Boolean(getAlert())).toBe(model.hasError);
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
              const saved = mkInfo(req.call.manager, req.call.json);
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
            model.hasError = false;
            root = createRoot(host);
            await renderCurrent();
          }
          continue;
        }

        if (action < 28 && livePut) {
          if (rng.bool(0.6)) {
            const saved = mkInfo(livePut.call.manager, livePut.call.json);
            model.busy = false;
            model.hasError = false;
            model.expectedOnSaved++;
            hits.liveWriteSucceeded++;
            await act(async () => livePut.call.resolve(saved));
            await renderCurrent();
          } else {
            model.busy = false;
            model.hasError = true;
            hits.liveWriteFailed++;
            await act(async () => livePut.call.reject(new Error(`put-err-${livePut.call.id}`)));
          }
        } else if (action < 48 && otherPuts.length > 0) {
          const req = rng.pick(otherPuts);
          const sameScope = req.mountToken !== mountToken
            ? req.call.manager === curManager && req.call.owner === curOwner
            : req.scopeEpoch === scopeEpoch && req.call.owner === curOwner;
          if (rng.bool(0.6)) {
            const saved = mkInfo(req.call.manager, req.call.json);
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
          const sw = getMainSwitch()!;
          const before = calls.length;
          const doDouble = rng.bool(0.45);
          model.busy = true;
          model.hasError = false;
          await act(async () => {
            sw.click();
            if (doDouble) sw.click();
          });
          expect(calls.length - before).toBe(1);
          expect(calls[calls.length - 1].token).toBe(getToken());
          if (doDouble) hits.doubleClickBlocked++;
          syncNewCalls();
        } else if (action < 75) {
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          scopeEpoch++;
          model.busy = false;
          model.hasError = false;
          hits.ownerSwitchSameManager++;
          await renderCurrent();
        } else if (action < 84) {
          curManager = curManager === managers[0] ? managers[1] : managers[0];
          chooseManager(curManager);
          scopeEpoch++;
          model.busy = false;
          model.hasError = false;
          hits.managerSwitch++;
          await renderCurrent();
        } else {
          mounted = false;
          model.busy = false;
          model.hasError = false;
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
    expect(hits.doubleClickBlocked).toBeGreaterThan(0);
  });
});
