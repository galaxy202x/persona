// @vitest-environment jsdom
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import { PoolSlotsBoard, usePoolSlots } from "./PoolSlotsBoard";
import {
  registerPoolPanel,
  registerPoolSlotGroup,
  resetPoolSlotsForTest,
  type PoolBindingContext,
  type PoolSlotReference,
} from "./pool-slots";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: Error) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: Error) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function switchCredentialFromAnotherTab(nextToken: string): void {
  const prev = localStorage.getItem("persona.token");
  localStorage.setItem("persona.token", nextToken);
  localStorage.setItem("jarvis.token", nextToken);
  window.dispatchEvent(new StorageEvent("storage", {
    key: "persona.token",
    oldValue: prev,
    newValue: nextToken,
    storageArea: localStorage,
  }));
}

async function flush(): Promise<void> {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

let host: HTMLDivElement;
let root: Root;
let seq = 0;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  resetPoolSlotsForTest();
  setToken(`pool-slots-owner-a-${++seq}`);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetPoolSlotsForTest();
});

describe("PoolSlotsBoard credential owner fencing", () => {
  it("clears stale panelRefs immediately, reloads for the new owner, and drops in-flight prior-owner refs on in-tab and cross-tab switches", async () => {
    const reqs: { owner: string; d: Deferred<readonly PoolSlotReference[]> }[] = [];
    let observed!: ReturnType<typeof usePoolSlots>;

    function Harness({ ctx }: { ctx: PoolBindingContext }) {
      const slots = usePoolSlots(ctx);
      observed = slots;
      return (
        <PoolSlotsBoard
          slots={slots}
          ctx={ctx}
          pools={[{ id: "p1", name: "Pool 1", kind: "node" }]}
          renderBinding={() => null}
        />
      );
    }

    registerPoolSlotGroup({ id: "core", labelKey: "Core", order: 10, defaultOpen: true });
    registerPoolPanel({
      id: "projects",
      group: "core",
      titleKey: "Projects",
      hintKey: "Per-project pool",
      references: () => {
        const d = deferred<readonly PoolSlotReference[]>();
        reqs.push({ owner: credentialOwner(), d });
        return d.promise;
      },
      load: async () => () => null,
    });

    await act(async () => {
      root.render(<Harness ctx={{ purposes: [] }} />);
    });
    await flush();
    expect(reqs).toHaveLength(1);

    // Owner A's refs load.
    await act(async () => {
      reqs[0]!.d.resolve([{ poolId: "p1", label: "Owner A Secret Project" }]);
    });
    await flush();
    expect(observed.panelRefs.projects).toEqual([{ poolId: "p1", label: "Owner A Secret Project" }]);
    expect(observed.references.get("p1")).toEqual(["Owner A Secret Project"]);

    // Trigger another Owner A reload and leave it in flight.
    act(() => {
      void observed.reloadRefs();
    });
    expect(reqs).toHaveLength(2);
    const inFlightA = reqs[1]!;

    // Cross-tab credential switch to Owner B: Owner A's refs MUST disappear immediately and a new fetch for Owner B starts.
    await act(async () => {
      switchCredentialFromAnotherTab(`pool-slots-owner-b-${++seq}`);
    });
    await flush();
    expect(observed.panelRefs).toEqual({});
    expect(observed.references.get("p1")).toBeUndefined();
    expect(reqs).toHaveLength(3);

    // Owner A's late in-flight reload settles: MUST NOT leak into Owner B.
    await act(async () => {
      inFlightA.d.resolve([{ poolId: "p1", label: "Owner A Late Leak" }]);
    });
    await flush();
    expect(observed.panelRefs).toEqual({});
    expect(observed.references.get("p1")).toBeUndefined();

    // Owner B's fetch settles cleanly.
    await act(async () => {
      reqs[2]!.d.resolve([{ poolId: "p1", label: "Owner B Project" }]);
    });
    await flush();
    expect(observed.panelRefs.projects).toEqual([{ poolId: "p1", label: "Owner B Project" }]);
    expect(observed.references.get("p1")).toEqual(["Owner B Project"]);

    // Pre-storage-event localStorage token replacement: an in-flight Owner B reload settling MUST be dropped.
    act(() => {
      void observed.reloadRefs();
    });
    expect(reqs).toHaveLength(4);
    const inFlightB = reqs[3]!;
    const nextToken = `pool-slots-owner-c-${++seq}`;
    localStorage.setItem("persona.token", nextToken);
    localStorage.setItem("jarvis.token", nextToken);

    await act(async () => {
      inFlightB.d.resolve([{ poolId: "p1", label: "Owner B Pre-Event Leak" }]);
    });
    await flush();
    expect(observed.panelRefs).toEqual({});
    expect(observed.references.get("p1")).toBeUndefined();
  });

  it("remounts expanded lazy pool panels when the credential owner changes", async () => {
    let mountCount = 0;
    function StatefulPanel() {
      const [instanceId] = useState(() => ++mountCount);
      const [draft, setDraft] = useState("clean");
      return (
        <div>
          <span data-testid="panel-instance">{instanceId}</span>
          <span data-testid="panel-draft">{draft}</span>
          <button type="button" data-testid="panel-mutate" onClick={() => setDraft("owner-a-dirty")}>
            Mutate
          </button>
        </div>
      );
    }

    function Harness({ ctx }: { ctx: PoolBindingContext }) {
      const slots = usePoolSlots(ctx);
      return (
        <PoolSlotsBoard
          slots={slots}
          ctx={ctx}
          pools={[{ id: "p1", name: "Pool 1", kind: "node" }]}
          renderBinding={() => null}
        />
      );
    }

    registerPoolSlotGroup({ id: "core", labelKey: "Core", order: 10, defaultOpen: true });
    registerPoolPanel({
      id: "projects",
      group: "core",
      titleKey: "Projects",
      hintKey: "Per-project pool",
      references: async () => [],
      load: async () => StatefulPanel,
    });

    await act(async () => {
      root.render(<Harness ctx={{ purposes: [] }} />);
    });
    await flush();

    // Expand panel and dirty Owner A's local panel state.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="pool-panel-toggle-projects"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="panel-instance"]')?.textContent).toBe("1");
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="panel-mutate"]')!.click());
    expect(host.querySelector('[data-testid="panel-draft"]')?.textContent).toBe("owner-a-dirty");

    // Cross-tab credential switch must remount the expanded panel with clean state.
    await act(async () => {
      switchCredentialFromAnotherTab(`pool-slots-panel-owner-b-${++seq}`);
    });
    await flush();
    expect(host.querySelector('[data-testid="panel-instance"]')?.textContent).toBe("2");
    expect(host.querySelector('[data-testid="panel-draft"]')?.textContent).toBe("clean");
  });

  it("preserves single-owner panelRefs and latest-sequence invariants across bounded seeded interleavings", async () => {
    interface PendingRefCall {
      id: number;
      ownerSeq: number;
      panelId: string;
      label: string;
      d: Deferred<readonly PoolSlotReference[]>;
    }

    type Action =
      | { kind: "reload" }
      | { kind: "addSecondPanel" }
      | { kind: "switchOwner"; crossTab: boolean }
      | { kind: "settle"; callId: number; ok: boolean };

    interface ModelState {
      ownerSeq: number;
      hasSecondPanel: boolean;
      activeWaveSeq: number;
      waveToOwner: Record<number, number>;
      pending: (PendingRefCall & { waveSeq: number })[];
      settledByWave: Record<number, Record<string, string | undefined>>;
      expectedByPanel: Record<string, string | undefined>;
    }

    const cov = {
      switchOwnerWithLoadedRefs: 0,
      crossTabSwitchWithInFlightRefs: 0,
      staleOwnerResolveDropped: 0,
      staleSameOwnerWaveDropped: 0,
      sameOwnerResolveApplied: 0,
      sameOwnerRejectHandled: 0,
      secondPanelAddedMidFlight: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      resetPoolSlotsForTest();
      let ownerCounter = 1;
      let nextCallId = 1;
      let waveCounter = 0;
      const pendingByWave = new Map<number, PendingRefCall[]>();
      let observed!: ReturnType<typeof usePoolSlots>;

      const makeRefsFn = (panelId: string) => () => {
        const d = deferred<readonly PoolSlotReference[]>();
        const entry: PendingRefCall = {
          id: nextCallId++,
          ownerSeq: ownerCounter,
          panelId,
          label: `${panelId}-o${ownerCounter}-w${waveCounter}`,
          d,
        };
        const list = pendingByWave.get(waveCounter) ?? [];
        list.push(entry);
        pendingByWave.set(waveCounter, list);
        return d.promise;
      };

      function Harness() {
        const slots = usePoolSlots({ purposes: [] });
        observed = slots;
        return (
          <PoolSlotsBoard
            slots={slots}
            ctx={{ purposes: [] }}
            pools={[{ id: "p1", name: "Pool 1", kind: "node" }]}
            renderBinding={() => null}
          />
        );
      }

      const model: AsyncMbtModel<
        ModelState,
        Action,
        {
          projectsLabel: string | undefined;
          routinesLabel: string | undefined;
          foreignLeak: boolean;
        }
      > = {
        name: "pool-slots-board-credential-fencing",
        async initial() {
          await act(async () => root.unmount());
          root = createRoot(host);
          resetPoolSlotsForTest();
          ownerCounter = 1;
          nextCallId = 1;
          waveCounter = 1;
          pendingByWave.clear();
          setToken(`mbt-pools-owner-${seed}-${ownerCounter}`);

          registerPoolSlotGroup({ id: "core", labelKey: "Core", order: 10, defaultOpen: true });
          registerPoolPanel({
            id: "projects",
            group: "core",
            titleKey: "Projects",
            hintKey: "Projects",
            references: makeRefsFn("projects"),
            load: async () => () => null,
          });

          await act(async () => {
            root.render(<Harness />);
          });
          await flush();
          const initialCalls = (pendingByWave.get(waveCounter) ?? []).map((c) => ({ ...c, waveSeq: waveCounter }));
          return {
            ownerSeq: ownerCounter,
            hasSecondPanel: false,
            activeWaveSeq: waveCounter,
            waveToOwner: { [waveCounter]: ownerCounter },
            pending: initialCalls,
            settledByWave: { [waveCounter]: {} },
            expectedByPanel: {},
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          list.push({ kind: "reload" });
          if (!s.hasSecondPanel) list.push({ kind: "addSecondPanel" });
          list.push({ kind: "switchOwner", crossTab: rng.bool() });
          if (s.pending.length > 0) {
            // Bias slightly toward settling active wave calls so loaded states are reached frequently.
            const activeCalls = s.pending.filter((c) => c.waveSeq === s.activeWaveSeq);
            const pickFrom = activeCalls.length > 0 && rng.bool() ? activeCalls : s.pending;
            const c = rng.pick(pickFrom);
            list.push({ kind: "settle", callId: c.id, ok: rng.bool() });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = {
            ...s,
            waveToOwner: { ...s.waveToOwner },
            pending: [...s.pending],
            settledByWave: Object.fromEntries(Object.entries(s.settledByWave).map(([k, v]) => [k, { ...v }])),
            expectedByPanel: { ...s.expectedByPanel },
          };

          switch (action.kind) {
            case "reload": {
              waveCounter += 1;
              await act(async () => {
                void observed.reloadRefs();
              });
              const created = (pendingByWave.get(waveCounter) ?? []).map((c) => ({ ...c, waveSeq: waveCounter }));
              next.activeWaveSeq = waveCounter;
              next.waveToOwner[waveCounter] = s.ownerSeq;
              next.settledByWave[waveCounter] = {};
              next.pending.push(...created);
              break;
            }
            case "addSecondPanel": {
              if (s.pending.some((c) => c.waveSeq === s.activeWaveSeq)) cov.secondPanelAddedMidFlight += 1;
              waveCounter += 1;
              await act(async () => {
                registerPoolPanel({
                  id: "routines",
                  group: "core",
                  titleKey: "Routines",
                  hintKey: "Routines",
                  references: makeRefsFn("routines"),
                  load: async () => () => null,
                });
              });
              await flush();
              const created = (pendingByWave.get(waveCounter) ?? []).map((c) => ({ ...c, waveSeq: waveCounter }));
              next.hasSecondPanel = true;
              next.activeWaveSeq = waveCounter;
              next.waveToOwner[waveCounter] = s.ownerSeq;
              next.settledByWave[waveCounter] = {};
              next.pending.push(...created);
              break;
            }
            case "switchOwner": {
              if (Object.values(s.expectedByPanel).some((v) => v !== undefined)) cov.switchOwnerWithLoadedRefs += 1;
              if (action.crossTab && s.pending.some((c) => c.ownerSeq === s.ownerSeq)) {
                cov.crossTabSwitchWithInFlightRefs += 1;
              }
              ownerCounter += 1;
              waveCounter += 1;
              const nextToken = `mbt-pools-owner-${seed}-${ownerCounter}`;
              await act(async () => {
                if (action.crossTab) switchCredentialFromAnotherTab(nextToken);
                else setToken(nextToken);
              });
              await flush();
              const created = (pendingByWave.get(waveCounter) ?? []).map((c) => ({ ...c, waveSeq: waveCounter }));
              next.ownerSeq = ownerCounter;
              next.activeWaveSeq = waveCounter;
              next.waveToOwner[waveCounter] = ownerCounter;
              next.settledByWave[waveCounter] = {};
              next.expectedByPanel = {};
              next.pending.push(...created);
              break;
            }
            case "settle": {
              const target = next.pending.find((c) => c.id === action.callId)!;
              next.pending = next.pending.filter((c) => c.id !== action.callId);
              await act(async () => {
                if (action.ok) target.d.resolve([{ poolId: "p1", label: target.label }]);
                else target.d.reject(new Error("Synthetic panel ref error"));
              });
              await flush();

              next.settledByWave[target.waveSeq][target.panelId] = action.ok ? target.label : undefined;
              const waveStillPending = next.pending.some((c) => c.waveSeq === target.waveSeq);
              if (!waveStillPending) {
                const waveOwner = next.waveToOwner[target.waveSeq];
                if (waveOwner !== next.ownerSeq) {
                  cov.staleOwnerResolveDropped += 1;
                } else if (target.waveSeq !== next.activeWaveSeq) {
                  cov.staleSameOwnerWaveDropped += 1;
                } else {
                  if (action.ok) cov.sameOwnerResolveApplied += 1;
                  else cov.sameOwnerRejectHandled += 1;
                  next.expectedByPanel = { ...next.settledByWave[target.waveSeq] };
                }
              }
              break;
            }
          }

          const pLabel = observed.panelRefs.projects?.[0]?.label;
          const rLabel = observed.panelRefs.routines?.[0]?.label;
          const ownerTag = `-o${next.ownerSeq}-`;
          const foreignLeak =
            (pLabel !== undefined && !pLabel.includes(ownerTag)) ||
            (rLabel !== undefined && !rLabel.includes(ownerTag));

          return {
            state: next,
            observed: {
              projectsLabel: pLabel,
              routinesLabel: rLabel,
              foreignLeak,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.foreignLeak) {
            errs.push(`foreign owner leak in panelRefs: projects=${String(observed.projectsLabel)} routines=${String(observed.routinesLabel)}`);
          }
          if (observed.projectsLabel !== stateAfter.expectedByPanel.projects) {
            errs.push(`projects=${String(observed.projectsLabel)} expected=${String(stateAfter.expectedByPanel.projects)}`);
          }
          if (observed.routinesLabel !== stateAfter.expectedByPanel.routines) {
            errs.push(`routines=${String(observed.routinesLabel)} expected=${String(stateAfter.expectedByPanel.routines)}`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    };

    for (let seed = 1; seed <= 30; seed++) {
      await runSeed(seed, 25);
    }

    expect(cov.switchOwnerWithLoadedRefs).toBeGreaterThan(0);
    expect(cov.crossTabSwitchWithInFlightRefs).toBeGreaterThan(0);
    expect(cov.staleOwnerResolveDropped).toBeGreaterThan(0);
    expect(cov.staleSameOwnerWaveDropped).toBeGreaterThan(0);
    expect(cov.sameOwnerResolveApplied).toBeGreaterThan(0);
    expect(cov.sameOwnerRejectHandled).toBeGreaterThan(0);
    expect(cov.secondPanelAddedMidFlight).toBeGreaterThan(0);
  });
});
