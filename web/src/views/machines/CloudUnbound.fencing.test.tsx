// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { CloudHost, CloudHosts } from "../../lib/extension-wire";
import { chooseManager, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { createPrng } from "../../test/mbt-engine";

interface DeferredFetch {
  epoch: number;
  signal?: AbortSignal;
  resolve: (value: CloudHosts) => void;
  reject: (reason?: unknown) => void;
}

interface DeferredBind {
  mid: string;
  hostId: string;
  scopeKey: string;
  epoch: number;
  resolve: (value: { binding: { machine_id: string; instance: string; provider: string; extension: string } }) => void;
  reject: (reason?: unknown) => void;
}

let currentOwner = "owner-a";
const ownerListeners = new Set<() => void>();
const setOwner = (next: string) => {
  currentOwner = next;
  ownerListeners.forEach((fn) => fn());
};

const fetches: DeferredFetch[] = [];
const binds: DeferredBind[] = [];
const patchCalls: { mid: string; instance: string; scopeAtCall: string }[] = [];
let reloadCalls = 0;
let tagEpoch = 1;
let tagScopeKey = "owner-a/assistant";

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  credentialOwner: () => currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    ownerListeners.add(listener);
    return () => ownerListeners.delete(listener);
  },
}));

vi.mock("../../lib/cloud-hosts", async (orig) => {
  const actual = await orig<typeof import("../../lib/cloud-hosts")>();
  return {
    ...actual,
    useCloudStore: () => ({ providers: [{ id: "p1", extension: "ext", name: "Cloud" }], bindings: [] }),
    fetchCloudHosts: (opts?: { signal?: AbortSignal }) =>
      new Promise<CloudHosts>((resolve, reject) => {
        fetches.push({ epoch: tagEpoch, signal: opts?.signal, resolve, reject });
      }),
    bindMachineCloud: (mid: string, req: { instance: string }) =>
      new Promise((resolve, reject) => {
        binds.push({ mid, hostId: req.instance, scopeKey: tagScopeKey, epoch: tagEpoch, resolve, reject });
      }),
    patchBinding: (mid: string, binding?: { instance?: string }) => {
      patchCalls.push({ mid, instance: binding?.instance ?? "", scopeAtCall: tagScopeKey });
    },
    reloadCloud: () => {
      reloadCalls += 1;
      return Promise.resolve();
    },
  };
});

const { CloudUnbound } = await import("./CloudUnbound");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let hostEl: HTMLDivElement;
let root: Root;

const makeHost = (id: string, name = `Host ${id}`): CloudHost => ({
  extension: "ext",
  provider: "p1",
  provider_name: "Cloud",
  account: "acct",
  instance: {
    id,
    display_name: name,
    state: "running",
    region: "us-east",
  },
}) as unknown as CloudHost;

const machines = [
  { id: "m-1", name: "Alpha Box" },
  { id: "m-2", name: "Beta Box" },
];

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
};

const openLine = () => hostEl.querySelector<HTMLButtonElement>('[data-testid="cloud-unbound-line"]');
const linkButtons = () => [...document.querySelectorAll<HTMLButtonElement>('[data-testid="cloud-unbound-link"]')];
const menuItems = () => [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')];

beforeEach(async () => {
  await initI18n("en");
  resetManagerChoice();
  setRosterDefault("assistant");
  currentOwner = "owner-a";
  ownerListeners.clear();
  fetches.length = 0;
  binds.length = 0;
  patchCalls.length = 0;
  reloadCalls = 0;
  tagEpoch = 1;
  tagScopeKey = "owner-a/assistant";
  hostEl = document.createElement("div");
  document.body.append(hostEl);
  root = createRoot(hostEl);
});

afterEach(() => {
  act(() => root.unmount());
  hostEl.remove();
  resetManagerChoice();
});

describe("CloudUnbound concurrency and scope fencing", () => {
  it("blocks synchronous duplicate bindMachineCloud submissions", async () => {
    act(() => root.render(<CloudUnbound machines={machines} />));
    act(() => openLine()!.click());
    await flush();
    expect(fetches).toHaveLength(1);
    fetches.shift()!.resolve({ hosts: [makeHost("inst-1", "VM One")], problems: [] });
    await flush();

    act(() => linkButtons()[0]!.click());
    await flush();
    const firstItem = menuItems()[0]!;
    act(() => {
      firstItem.click();
      firstItem.click();
    });
    expect(binds).toHaveLength(1);
  });

  it("reconciles patchBinding/reloadCloud on same-scope local unmount without firing a leaked fetchCloudHosts", async () => {
    act(() => root.render(<CloudUnbound machines={machines} />));
    act(() => openLine()!.click());
    await flush();
    fetches.shift()!.resolve({ hosts: [makeHost("inst-1", "VM One")], problems: [] });
    await flush();

    act(() => linkButtons()[0]!.click());
    await flush();
    act(() => menuItems()[0]!.click());
    expect(binds).toHaveLength(1);
    const pendingBind = binds.shift()!;
    const fetchesBeforeUnmount = fetches.length;

    // Local unmount in the SAME (owner-a, assistant) scope while bind is in flight.
    act(() => root.unmount());
    pendingBind.resolve({ binding: { machine_id: "m-1", instance: "inst-1", provider: "p1", extension: "ext" } });
    await flush();

    // Same-scope reconciliation MUST run so global cloud store reflects the persisted bind,
    // while local fetchCloudHosts MUST NOT fire after unmount.
    expect(patchCalls).toHaveLength(1);
    expect(patchCalls[0]!.mid).toBe("m-1");
    expect(reloadCalls).toBe(1);
    expect(fetches).toHaveLength(fetchesBeforeUnmount);
  });

  it("suppresses cross-scope patchBinding, reloadCloud, and stale host rendering on manager or account switch", async () => {
    act(() => root.render(<CloudUnbound machines={machines} />));
    act(() => openLine()!.click());
    await flush();
    fetches.shift()!.resolve({ hosts: [makeHost("inst-a", "VM Scope A")], problems: [] });
    await flush();
    expect(document.body.textContent).toContain("VM Scope A");

    act(() => linkButtons()[0]!.click());
    await flush();
    act(() => menuItems()[0]!.click());
    const bindA = binds.shift()!;

    // Switch credential owner while bindA is in flight -> dialog resets and closes.
    tagScopeKey = "owner-b/assistant";
    await act(async () => setOwner("owner-b"));
    await flush();
    expect(document.body.textContent).not.toContain("VM Scope A");

    const fetchesBefore = fetches.length;
    bindA.resolve({ binding: { machine_id: "m-1", instance: "inst-a", provider: "p1", extension: "ext" } });
    await flush();
    expect(patchCalls).toHaveLength(0);
    expect(reloadCalls).toBe(0);
    expect(fetches).toHaveLength(fetchesBefore);

    // Reopen on owner-b, start fetch, switch manager -> stale fetch must not populate new manager.
    act(() => openLine()!.click());
    await flush();
    const fetchB = fetches.shift()!;
    tagScopeKey = "owner-b/work";
    await act(async () => chooseManager("work"));
    await flush();
    fetchB.resolve({ hosts: [makeHost("inst-stale", "Stale Manager VM")], problems: [] });
    await flush();
    expect(document.body.textContent).not.toContain("Stale Manager VM");
  });

  it("holds lock, cross-scope isolation, and same-scope unmount reconciliation across seeded interleavings (MBT)", async () => {
    const hits = {
      bindDupBlocked: 0,
      crossScopeBindDropped: 0,
      sameScopeUnmountReconciled: 0,
      staleFetchDropped: 0,
      managerSwitch: 0,
      ownerSwitch: 0,
      liveBindReconciled: 0,
    };

    const managers = ["assistant", "work", "ops"];

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 8291);
      fetches.length = 0;
      binds.length = 0;
      patchCalls.length = 0;
      reloadCalls = 0;
      resetManagerChoice();
      setRosterDefault("assistant");
      currentOwner = "owner-a";
      let activeManager = "assistant";
      let mounted = true;
      tagEpoch = 1;
      tagScopeKey = `${currentOwner}/${activeManager}`;

      const renderComp = () => {
        act(() => root.render(<CloudUnbound machines={machines} />));
      };

      renderComp();
      await flush();

      for (let step = 0; step < 34; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (binds.length > 0 && rng.bool(0.75)) {
            const sameIdx = binds.findIndex((b) => b.scopeKey === tagScopeKey);
            const idx = sameIdx >= 0 && rng.bool(0.6) ? sameIdx : rng.int(binds.length);
            const [op] = binds.splice(idx, 1);
            const patchesBefore = patchCalls.length;
            const reloadsBefore = reloadCalls;
            const fetchesBefore = fetches.length;
            const fail = rng.bool(0.25);
            if (fail) op!.reject(new Error("bind-failed"));
            else op!.resolve({ binding: { machine_id: op!.mid, instance: op!.hostId, provider: "p1", extension: "ext" } });
            await flush();
            // Never spawn a leaked fetchCloudHosts while unmounted.
            expect(fetches.length).toBe(fetchesBefore);
            if (!fail && op!.scopeKey === tagScopeKey) {
              expect(patchCalls.length).toBe(patchesBefore + 1);
              expect(reloadCalls).toBe(reloadsBefore + 1);
              hits.sameScopeUnmountReconciled += 1;
            } else {
              expect(patchCalls.length).toBe(patchesBefore);
              expect(reloadCalls).toBe(reloadsBefore);
              if (op!.scopeKey !== tagScopeKey) hits.crossScopeBindDropped += 1;
            }
          } else if (fetches.length > 0 && rng.bool(0.5)) {
            const [f] = fetches.splice(rng.int(fetches.length), 1);
            f!.resolve({ hosts: [makeHost(`unm-${seed}-${step}`, `UnmVM-${seed}-${step}`)], problems: [] });
            await flush();
            hits.staleFetchDropped += 1;
          } else {
            hostEl = document.createElement("div");
            document.body.append(hostEl);
            root = createRoot(hostEl);
            mounted = true;
            tagEpoch += 1;
            renderComp();
            await flush();
          }
          continue;
        }

        if (roll < 14) {
          const next = rng.pick(managers.filter((m) => m !== activeManager));
          activeManager = next;
          tagEpoch += 1;
          tagScopeKey = `${currentOwner}/${activeManager}`;
          await act(async () => chooseManager(next));
          hits.managerSwitch += 1;
          await flush();
        } else if (roll < 22) {
          const nextOwner = currentOwner === "owner-a" ? "owner-b" : "owner-a";
          tagEpoch += 1;
          tagScopeKey = `${nextOwner}/${activeManager}`;
          await act(async () => setOwner(nextOwner));
          hits.ownerSwitch += 1;
          await flush();
        } else if (roll < 35) {
          act(() => root.unmount());
          hostEl.remove();
          mounted = false;
          tagEpoch += 1;
        } else if (roll < 68) {
          // Open dialog, prime fetch if needed, open link menu, attempt synchronous double-click on first machine.
          if (linkButtons().length === 0) {
            const liveFetchIdx = fetches.findIndex((f) => f.epoch === tagEpoch);
            if (liveFetchIdx >= 0) {
              const [f] = fetches.splice(liveFetchIdx, 1);
              f!.resolve({ hosts: [makeHost(`h-${seed}-${step}`, `VM-${seed}-${step}`)], problems: [] });
              await flush();
            } else if (openLine()) {
              act(() => openLine()!.click());
              await flush();
            }
          }
          const lBtns = linkButtons();
          if (lBtns.length > 0 && !lBtns[0]!.disabled) {
            act(() => lBtns[0]!.click());
            await flush();
            const items = menuItems();
            if (items.length > 0 && !items[0]!.disabled) {
              const before = binds.length;
              act(() => {
                items[0]!.click();
                items[0]!.click();
              });
              expect(binds.length - before).toBeLessThanOrEqual(1);
              if (binds.length - before === 1) hits.bindDupBlocked += 1;
              await flush();
            }
          }
        } else if (binds.length > 0) {
          const crossIdx = binds.findIndex((b) => b.scopeKey !== tagScopeKey);
          const idx = crossIdx >= 0 && rng.bool(0.6) ? crossIdx : rng.int(binds.length);
          const [op] = binds.splice(idx, 1);
          const sameScope = op!.scopeKey === tagScopeKey;
          const sameEpoch = op!.epoch === tagEpoch;
          const fail = rng.bool(0.3);
          const patchesBefore = patchCalls.length;
          const reloadsBefore = reloadCalls;
          const fetchesBefore = fetches.length;

          if (fail) op!.reject(new Error("bind-fail"));
          else op!.resolve({ binding: { machine_id: op!.mid, instance: op!.hostId, provider: "p1", extension: "ext" } });
          await flush();

          if (!sameScope) {
            expect(patchCalls.length).toBe(patchesBefore);
            expect(reloadCalls).toBe(reloadsBefore);
            expect(fetches.length).toBe(fetchesBefore);
            hits.crossScopeBindDropped += 1;
          } else if (!fail) {
            expect(patchCalls.length).toBe(patchesBefore + 1);
            expect(reloadCalls).toBe(reloadsBefore + 1);
            if (sameEpoch) {
              expect(fetches.length).toBe(fetchesBefore + 1);
              hits.liveBindReconciled += 1;
            }
          }
        } else if (fetches.length > 0) {
          const staleIdx = fetches.findIndex((f) => f.epoch !== tagEpoch);
          const idx = staleIdx >= 0 ? staleIdx : rng.int(fetches.length);
          const [f] = fetches.splice(idx, 1);
          const marker = `VM-fetch-${seed}-${step}-e${f!.epoch}`;
          f!.resolve({ hosts: [makeHost(`f-${seed}-${step}`, marker)], problems: [] });
          await flush();
          if (f!.epoch !== tagEpoch) {
            expect(document.body.textContent).not.toContain(marker);
            hits.staleFetchDropped += 1;
          }
        }
      }

      if (mounted) {
        act(() => root.unmount());
        hostEl.remove();
      }
      hostEl = document.createElement("div");
      document.body.append(hostEl);
      root = createRoot(hostEl);
    }

    expect(hits.bindDupBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.crossScopeBindDropped).toBeGreaterThanOrEqual(3);
    expect(hits.sameScopeUnmountReconciled).toBeGreaterThanOrEqual(2);
    expect(hits.staleFetchDropped).toBeGreaterThanOrEqual(3);
    expect(hits.managerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.liveBindReconciled).toBeGreaterThanOrEqual(4);
  });
});
