// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NewAgentLaunchPatch } from "../../core/module-host";
import { initI18n } from "../../i18n";
import { runMbtAsync } from "../../test/mbt-engine";
import type { ExecutionPoolCatalogView, ExecutionPoolView } from "./api";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

interface PendingPoolsCall {
  id: number;
  d: Deferred<ExecutionPoolCatalogView>;
  settled: boolean;
}

const mocks = vi.hoisted(() => ({
  calls: [] as PendingPoolsCall[],
  nextId: 1,
}));

vi.mock("./api", async (orig) => {
  const actual = await orig<typeof import("./api")>();
  return {
    ...actual,
    executionPools: vi.fn(() => {
      const d = deferred<ExecutionPoolCatalogView>();
      const entry: PendingPoolsCall = { id: mocks.nextId++, d, settled: false };
      mocks.calls.push(entry);
      return d.promise;
    }),
  };
});

import { setToken } from "../../lib/api";
import { NewAgentPoolChoice } from "./NewAgentPoolChoice";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makePool(id: string, name: string, kind: "node" | "api" = "node"): ExecutionPoolView {
  return {
    id,
    name,
    kind,
    ready_machines: ["m1"],
    active_tasks: 0,
    available_slots: 2,
  };
}

function makeCatalog(pools: ExecutionPoolView[]): ExecutionPoolCatalogView {
  return { revision: 1, pools, rollbacks: [] };
}

async function flush(): Promise<void> {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setToken("pool-choice-owner-A");
  mocks.calls = [];
  mocks.nextId = 1;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("NewAgentPoolChoice fencing and selection consistency", () => {
  it("clears the offered launch patch when a refresh removes the previously selected pool", async () => {
    let lastOffer: NewAgentLaunchPatch | undefined;
    const offer = vi.fn((patch: NewAgentLaunchPatch | undefined) => {
      lastOffer = patch;
    });

    await act(async () => {
      root.render(<NewAgentPoolChoice open machineId="m1" offer={offer} />);
    });
    expect(mocks.calls).toHaveLength(1);

    // First load populates pool-alpha; user selects it.
    await act(async () => {
      mocks.calls[0]!.settled = true;
      mocks.calls[0]!.d.resolve(makeCatalog([makePool("pool-alpha", "Alpha Pool")]));
    });
    await flush();

    const select = host.querySelector('[data-testid="new-agent-execution-pool"]') as HTMLSelectElement;
    expect(select).not.toBeNull();
    await act(async () => {
      select.value = "pool-alpha";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(lastOffer).toEqual({ pool: "pool-alpha", stickyMachine: "m1", launcher: "" });

    // Close and reopen, then select the stale pool before the fresh catalog arrives without it.
    await act(async () => {
      root.render(<NewAgentPoolChoice open={false} machineId="m1" offer={offer} />);
    });
    await act(async () => {
      root.render(<NewAgentPoolChoice open machineId="m1" offer={offer} />);
    });
    expect(mocks.calls).toHaveLength(2);

    // Stale pool list must not remain selectable while the reopened sheet awaits fresh data.
    expect(host.querySelector('[data-testid="new-agent-execution-pool"]')).toBeNull();

    // Fresh catalog arrives with pool-alpha removed and only pool-beta present.
    await act(async () => {
      mocks.calls[1]!.settled = true;
      mocks.calls[1]!.d.resolve(makeCatalog([makePool("pool-beta", "Beta Pool")]));
    });
    await flush();

    const freshSelect = host.querySelector('[data-testid="new-agent-execution-pool"]') as HTMLSelectElement;
    expect(freshSelect.value).toBe("");
    expect(lastOffer).toBeUndefined();
  });

  it("clears previous account pools and drops late responses across credential owner switches", async () => {
    let lastOffer: NewAgentLaunchPatch | undefined;
    const offer = vi.fn((patch: NewAgentLaunchPatch | undefined) => {
      lastOffer = patch;
    });

    await act(async () => {
      root.render(<NewAgentPoolChoice open machineId="m1" offer={offer} />);
    });
    expect(mocks.calls).toHaveLength(1);
    await act(async () => {
      mocks.calls[0]!.settled = true;
      mocks.calls[0]!.d.resolve(makeCatalog([makePool("pool-a", "Account A Secret Pool")]));
    });
    await flush();

    const selectA = host.querySelector('[data-testid="new-agent-execution-pool"]') as HTMLSelectElement;
    await act(async () => {
      selectA.value = "pool-a";
      selectA.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(lastOffer).toEqual({ pool: "pool-a", stickyMachine: "m1", launcher: "" });

    // Reopen under Account A so an in-flight read for Account A is pending, then switch to Account B.
    await act(async () => {
      root.render(<NewAgentPoolChoice open={false} machineId="m1" offer={offer} />);
    });
    await act(async () => {
      root.render(<NewAgentPoolChoice open machineId="m1" offer={offer} />);
    });
    expect(mocks.calls).toHaveLength(2);
    const callA2 = mocks.calls[1]!;

    await act(async () => {
      setToken("pool-choice-owner-B");
    });
    await flush();

    // Account A's pool and launch patch must be gone immediately, and Account B fetches its own pools.
    expect(host.textContent).not.toContain("Account A Secret Pool");
    expect(lastOffer).toBeUndefined();
    expect(mocks.calls).toHaveLength(3);
    const callB = mocks.calls[2]!;

    // Account A's late response resolves after switching to Account B — must be dropped.
    await act(async () => {
      callA2.settled = true;
      callA2.d.resolve(makeCatalog([makePool("pool-a-late", "Account A Late Leak")]));
    });
    await flush();
    expect(host.textContent).not.toContain("Account A Late Leak");
    expect(host.querySelector('[data-testid="new-agent-execution-pool"]')).toBeNull();

    // Account B's response commits cleanly.
    await act(async () => {
      callB.settled = true;
      callB.d.resolve(makeCatalog([makePool("pool-b", "Account B Pool")]));
    });
    await flush();
    expect(host.textContent).toContain("Account B Pool");
    expect(host.textContent).not.toContain("Account A");
  });

  it("drops stale responses across rapid close/reopen and clears offer on unmount", async () => {
    let lastOffer: NewAgentLaunchPatch | undefined;
    const offer = vi.fn((patch: NewAgentLaunchPatch | undefined) => {
      lastOffer = patch;
    });

    await act(async () => {
      root.render(<NewAgentPoolChoice open machineId="m1" offer={offer} />);
    });
    const call1 = mocks.calls[0]!;

    // Close and immediately reopen before call1 resolves.
    await act(async () => {
      root.render(<NewAgentPoolChoice open={false} machineId="m1" offer={offer} />);
    });
    await act(async () => {
      root.render(<NewAgentPoolChoice open machineId="m1" offer={offer} />);
    });
    expect(mocks.calls).toHaveLength(2);
    const call2 = mocks.calls[1]!;

    // Newer call resolves first with fresh pool.
    await act(async () => {
      call2.settled = true;
      call2.d.resolve(makeCatalog([makePool("pool-fresh", "Fresh Pool")]));
    });
    await flush();
    expect(host.textContent).toContain("Fresh Pool");

    // Stale call1 resolves late — must NOT overwrite Fresh Pool.
    await act(async () => {
      call1.settled = true;
      call1.d.resolve(makeCatalog([makePool("pool-stale", "Stale Pool")]));
    });
    await flush();
    expect(host.textContent).toContain("Fresh Pool");
    expect(host.textContent).not.toContain("Stale Pool");

    // Select Fresh Pool, then unmount directly while open — offer must reset to undefined.
    const select = host.querySelector('[data-testid="new-agent-execution-pool"]') as HTMLSelectElement;
    await act(async () => {
      select.value = "pool-fresh";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(lastOffer).toEqual({ pool: "pool-fresh", stickyMachine: "m1", launcher: "" });

    await act(async () => {
      root.unmount();
    });
    expect(lastOffer).toBeUndefined();
    root = createRoot(host);
  });

  it("MBT: preserves credential isolation, freshness, and select/offer consistency under seeded interleavings", async () => {
    const cov = {
      staleResponseDropped: 0,
      ownerSwitchCleared: 0,
      validPoolOffered: 0,
      closeClearedOffer: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      mocks.calls = [];
      mocks.nextId = 1;
      let ownerTag: "A" | "B" = "A";
      let ownerSeq = 1;
      let open = true;
      let lastOffer: NewAgentLaunchPatch | undefined;
      const offer = (patch: NewAgentLaunchPatch | undefined) => {
        lastOffer = patch;
      };
      setToken(`mbt-pool-A-${ownerSeq}`);

      interface TrackedCall {
        call: PendingPoolsCall;
        owner: "A" | "B";
        epoch: number;
      }
      const tracked: TrackedCall[] = [];
      let currentEpoch = 1;
      let capturedCount = 0;

      const captureCalls = () => {
        while (capturedCount < mocks.calls.length) {
          tracked.push({ call: mocks.calls[capturedCount]!, owner: ownerTag, epoch: currentEpoch });
          capturedCount += 1;
        }
      };

      await act(async () => {
        root.render(<NewAgentPoolChoice open={open} machineId="m1" offer={offer} />);
      });
      captureCalls();

      type Action =
        | { type: "toggleOpen" }
        | { type: "switchOwner" }
        | { type: "selectFirstPool" }
        | { type: "settleCall"; index: number; ok: boolean };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "NewAgentPoolChoice.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const pending = tracked.filter((t) => !t.call.settled);
            const choices: Action[] = [
              { type: "toggleOpen" },
              { type: "switchOwner" },
              { type: "selectFirstPool" },
            ];
            if (pending.length > 0) {
              const idx = rng.int(pending.length);
              choices.push(
                { type: "settleCall", index: idx, ok: true },
                { type: "settleCall", index: idx, ok: true },
                { type: "settleCall", index: idx, ok: false },
              );
            }
            return choices;
          },
          step: async (state, action) => {
            if (action.type === "toggleOpen") {
              open = !open;
              currentEpoch += 1;
              await act(async () => {
                root.render(<NewAgentPoolChoice open={open} machineId="m1" offer={offer} />);
              });
              await flush();
              captureCalls();
              if (!open) cov.closeClearedOffer += 1;
            } else if (action.type === "switchOwner") {
              ownerTag = ownerTag === "A" ? "B" : "A";
              ownerSeq += 1;
              currentEpoch += 1;
              await act(async () => {
                setToken(`mbt-pool-${ownerTag}-${ownerSeq}`);
              });
              await flush();
              captureCalls();
              cov.ownerSwitchCleared += 1;
            } else if (action.type === "selectFirstPool") {
              const select = host.querySelector('[data-testid="new-agent-execution-pool"]') as HTMLSelectElement | null;
              if (select && select.options.length > 1) {
                const targetVal = select.options[1]!.value;
                await act(async () => {
                  select.value = targetVal;
                  select.dispatchEvent(new Event("change", { bubbles: true }));
                });
                await flush();
                if (lastOffer?.pool === targetVal) cov.validPoolOffered += 1;
              }
            } else if (action.type === "settleCall") {
              const pending = tracked.filter((t) => !t.call.settled);
              if (pending.length > 0) {
                const pick = pending[action.index % pending.length]!;
                const isLatest = open && pick.epoch === currentEpoch && pick.owner === ownerTag;
                await act(async () => {
                  pick.call.settled = true;
                  if (action.ok) {
                    const pid = `pool-${pick.owner}-${pick.call.id}`;
                    pick.call.d.resolve(makeCatalog([makePool(pid, `Owner-${pick.owner} Pool-${pick.call.id}`)]));
                  } else {
                    pick.call.d.reject(new Error("transient catalog error"));
                  }
                });
                await flush();
                if (!isLatest) cov.staleResponseDropped += 1;
              }
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            const text = host.textContent ?? "";
            const other = ownerTag === "A" ? "B" : "A";
            if (text.includes(`Owner-${other}`)) {
              violations.push(`foreign owner ${other} pool leaked into active owner ${ownerTag} view`);
            }
            if (!open && lastOffer !== undefined) {
              violations.push(`closed sheet still offered launch patch ${JSON.stringify(lastOffer)}`);
            }
            const select = host.querySelector('[data-testid="new-agent-execution-pool"]') as HTMLSelectElement | null;
            if (lastOffer?.pool) {
              if (!select) {
                violations.push(`offered pool ${lastOffer.pool} while select is not rendered`);
              } else {
                const optionValues = Array.from(select.options).map((o) => o.value);
                if (!optionValues.includes(lastOffer.pool)) {
                  violations.push(`offered pool ${lastOffer.pool} is absent from rendered options ${optionValues.join(",")}`);
                }
                if (select.value !== lastOffer.pool) {
                  violations.push(`select value "${select.value}" diverged from offered pool "${lastOffer.pool}"`);
                }
              }
            }
            return violations;
          },
        },
        seed,
        { steps: 25 },
      );

      expect(result.ok, result.violation ? result.violation.message : undefined).toBe(true);
      act(() => root.unmount());
      root = createRoot(host);
    }

    expect(cov.staleResponseDropped).toBeGreaterThan(0);
    expect(cov.ownerSwitchCleared).toBeGreaterThan(0);
    expect(cov.validPoolOffered).toBeGreaterThan(0);
    expect(cov.closeClearedOffer).toBeGreaterThan(0);
  });
});
