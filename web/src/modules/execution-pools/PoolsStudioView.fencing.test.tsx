// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { addCatalogs, initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import { runMbtAsync } from "../../test/mbt-engine";
import { executionPools as executionPoolsModule } from "./module";
import { resetPoolSlotsForTest } from "./pool-slots";
import { PoolsStudioView } from "./PoolsStudioView";

const toast = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));
vi.mock("./ExecutionPoolsCard", () => ({
  ExecutionPoolsCard: () => <div data-testid="mock-execution-pools-card">Pools Card</div>,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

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

interface PendingReq {
  id: number;
  kind: "pools" | "config" | "patch";
  url: string;
  body?: unknown;
  d: Deferred<Response>;
  settled: boolean;
}

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

async function flush(): Promise<void> {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

let reqs: PendingReq[];
let nextReqId: number;
let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  await addCatalogs(executionPoolsModule.locales!);
  localStorage.clear();
  setToken("studio-owner-A");
  toast.mockClear();
  resetPoolSlotsForTest();
  reqs = [];
  nextReqId = 1;
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = (init?.method ?? "GET").toUpperCase();
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      const kind: PendingReq["kind"] =
        url.includes("/model-config/purposes/") && method === "PATCH"
          ? "patch"
          : url.endsWith("/model-config")
            ? "config"
            : "pools";
      const d = deferred<Response>();
      reqs.push({ id: nextReqId++, kind, url, body, d, settled: false });
      return d.promise;
    }),
  );
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetPoolSlotsForTest();
  vi.unstubAllGlobals();
});

function poolsPayload(ownerLabel: string, ids: string[]) {
  return {
    revision: 1,
    pools: ids.map((id) => ({
      id,
      name: `${ownerLabel} ${id}`,
      kind: "node",
      ready_machines: ["m1"],
      active_tasks: 0,
      available_slots: -1,
    })),
    rollbacks: [],
  };
}

function configPayload(mainPool: string, agentPool?: string) {
  return {
    purposes: [
      { id: "assistant.main", name: "Main chat", group: "", kind: "launcher", override: {}, effective: {}, revision: 2, pool: mainPool },
      { id: "agent.new", name: "Default Agent", group: "", kind: "launcher", override: {}, effective: {}, revision: 1, ...(agentPool ? { pool: agentPool } : {}) },
    ],
    providers: [],
  };
}

describe("PoolsStudioView credential and slot mutation fencing", () => {
  it("clears previous account pools immediately on credential switch and drops late loadData responses", async () => {
    await act(async () => {
      root.render(<PoolsStudioView />);
    });
    expect(reqs).toHaveLength(2);
    const [poolsA1, cfgA1] = reqs;

    await act(async () => {
      poolsA1!.settled = true;
      cfgA1!.settled = true;
      poolsA1!.d.resolve(json(poolsPayload("Owner-A", ["pool-a1"])));
      cfgA1!.d.resolve(json(configPayload("pool-a1")));
    });
    await flush();
    expect(host.textContent).toContain("Owner-A pool-a1");

    // Start a reload under Owner A, then switch to Owner B before it resolves.
    await act(async () => {
      window.dispatchEvent(new Event("persona:execution-pools-changed"));
    });
    expect(reqs).toHaveLength(4);
    const [poolsA2, cfgA2] = reqs.slice(2);

    await act(async () => {
      setToken("studio-owner-B");
    });
    await flush();

    // Owner A pools must vanish immediately and Owner B fetches its own pools.
    expect(host.textContent).not.toContain("Owner-A");
    expect(reqs).toHaveLength(6);
    const [poolsB, cfgB] = reqs.slice(4);

    // Owner A's late reload settles — must be dropped.
    await act(async () => {
      poolsA2!.settled = true;
      cfgA2!.settled = true;
      poolsA2!.d.resolve(json(poolsPayload("Owner-A-Late", ["pool-a-late"])));
      cfgA2!.d.resolve(json(configPayload("pool-a-late")));
    });
    await flush();
    expect(host.textContent).not.toContain("Owner-A-Late");

    // Owner B's load settles cleanly.
    await act(async () => {
      poolsB!.settled = true;
      cfgB!.settled = true;
      poolsB!.d.resolve(json(poolsPayload("Owner-B", ["pool-b1"])));
      cfgB!.d.resolve(json(configPayload("pool-b1")));
    });
    await flush();
    expect(host.textContent).toContain("Owner-B pool-b1");
    expect(host.textContent).not.toContain("Owner-A");
  });

  it("prevents a late slot PATCH from Owner A from toasting, reloading, or unlocking Owner B's active slot write", async () => {
    await act(async () => {
      root.render(<PoolsStudioView />);
    });
    await act(async () => {
      reqs[0]!.settled = true;
      reqs[1]!.settled = true;
      reqs[0]!.d.resolve(json(poolsPayload("Owner-A", ["pool-a1", "pool-a2"])));
      reqs[1]!.d.resolve(json(configPayload("pool-a1")));
    });
    await flush();

    // Open usage board and start a slot write under Owner A.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="pool-usage-entry"]')!.click();
    });
    await flush();

    const agentSelectA = host.querySelector<HTMLSelectElement>('[data-pool-slot="agent"] select')!;
    await act(async () => {
      agentSelectA.value = "pool:pool-a2";
      agentSelectA.dispatchEvent(new Event("change", { bubbles: true }));
    });
    const patchA = reqs.find((r) => r.kind === "patch")!;
    expect(patchA).toBeDefined();

    // Switch to Owner B while Owner A's PATCH is still in flight.
    await act(async () => {
      setToken("studio-owner-B");
    });
    await flush();
    const ownerBReads = reqs.filter((r) => !r.settled && r.kind !== "patch");
    expect(ownerBReads).toHaveLength(2);
    await act(async () => {
      ownerBReads[0]!.settled = true;
      ownerBReads[1]!.settled = true;
      ownerBReads[0]!.d.resolve(json(poolsPayload("Owner-B", ["pool-b1", "pool-b2"])));
      ownerBReads[1]!.d.resolve(json(configPayload("pool-b1")));
    });
    await flush();

    // Start a slot write under Owner B.
    const agentSelectB = host.querySelector<HTMLSelectElement>('[data-pool-slot="agent"] select')!;
    expect(agentSelectB.disabled).toBe(false);
    await act(async () => {
      agentSelectB.value = "pool:pool-b2";
      agentSelectB.dispatchEvent(new Event("change", { bubbles: true }));
    });
    const patchesAfterB = reqs.filter((r) => r.kind === "patch");
    expect(patchesAfterB).toHaveLength(2);
    const patchB = patchesAfterB[1]!;
    const reqCountBeforeStale = reqs.length;
    toast.mockClear();

    // Settle Owner A's stale PATCH while Owner B's PATCH is still in flight.
    await act(async () => {
      patchA.settled = true;
      patchA.d.resolve(json({ ok: true }));
    });
    await flush();

    // Must NOT toast, must NOT trigger reload, and must NOT unlock Owner B's slot select.
    expect(toast).not.toHaveBeenCalled();
    expect(reqs.length).toBe(reqCountBeforeStale);
    expect(host.querySelector<HTMLSelectElement>('[data-pool-slot="chat"] select')!.disabled).toBe(true);

    // Attempting another slot write while Owner B's PATCH is pending must stay blocked.
    const chatSelectB = host.querySelector<HTMLSelectElement>('[data-pool-slot="chat"] select')!;
    await act(async () => {
      chatSelectB.value = "pool:pool-b2";
      chatSelectB.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(reqs.filter((r) => r.kind === "patch")).toHaveLength(2);

    // Settle Owner B's PATCH cleanly.
    await act(async () => {
      patchB.settled = true;
      patchB.d.resolve(json({ ok: true }));
    });
    await flush();
    expect(toast).toHaveBeenCalledTimes(1);
    expect(reqs.length).toBeGreaterThan(reqCountBeforeStale);
  });

  it("MBT: preserves credential isolation and single-flight slot writes under seeded interleavings", async () => {
    const cov = {
      ownerSwitchCleared: 0,
      staleReadDropped: 0,
      staleWriteDropped: 0,
      writeCommitted: 0,
      eventReloaded: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      reqs = [];
      nextReqId = 1;
      toast.mockClear();
      let ownerTag: "A" | "B" = "A";
      let ownerSeq = 1;
      let epoch = 1;
      setToken(`mbt-studio-A-${ownerSeq}`);

      interface Tracked {
        req: PendingReq;
        owner: "A" | "B";
        epoch: number;
      }
      const tracked: Tracked[] = [];
      let captured = 0;
      const capture = () => {
        while (captured < reqs.length) {
          tracked.push({ req: reqs[captured]!, owner: ownerTag, epoch });
          captured += 1;
        }
      };

      await act(async () => {
        root.render(<PoolsStudioView />);
      });
      await flush();
      // Open usage board so slot selects can be exercised directly.
      await act(async () => {
        host.querySelector<HTMLButtonElement>('[data-testid="pool-usage-entry"]')?.click();
      });
      capture();

      type Action =
        | { type: "switchOwner" }
        | { type: "dispatchEvent" }
        | { type: "writeSlot" }
        | { type: "settle"; index: number; ok: boolean };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "PoolsStudioView.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const pending = tracked.filter((t) => !t.req.settled);
            const choices: Action[] = [
              { type: "switchOwner" },
              { type: "dispatchEvent" },
              { type: "writeSlot" },
            ];
            if (pending.length > 0) {
              const idx = rng.int(pending.length);
              choices.push(
                { type: "settle", index: idx, ok: true },
                { type: "settle", index: idx, ok: true },
                { type: "settle", index: idx, ok: false },
              );
            }
            return choices;
          },
          step: async (state, action) => {
            if (action.type === "switchOwner") {
              ownerTag = ownerTag === "A" ? "B" : "A";
              ownerSeq += 1;
              epoch += 1;
              await act(async () => {
                setToken(`mbt-studio-${ownerTag}-${ownerSeq}`);
              });
              await flush();
              capture();
              cov.ownerSwitchCleared += 1;
            } else if (action.type === "dispatchEvent") {
              await act(async () => {
                window.dispatchEvent(new Event("persona:execution-pools-changed"));
              });
              capture();
              cov.eventReloaded += 1;
            } else if (action.type === "writeSlot") {
              const sel = host.querySelector<HTMLSelectElement>('[data-pool-slot="agent"] select');
              if (sel && !sel.disabled && sel.options.length > 1) {
                const opt = sel.options[1]!.value;
                await act(async () => {
                  sel.value = opt;
                  sel.dispatchEvent(new Event("change", { bubbles: true }));
                });
                capture();
              }
            } else if (action.type === "settle") {
              const pending = tracked.filter((t) => !t.req.settled);
              if (pending.length > 0) {
                const pick = pending[action.index % pending.length]!;
                const isStale = pick.owner !== ownerTag || pick.epoch !== epoch;
                await act(async () => {
                  pick.req.settled = true;
                  if (pick.req.kind === "pools") {
                    if (action.ok) {
                      const pid = `pool-${pick.owner}-${pick.req.id}`;
                      pick.req.d.resolve(json(poolsPayload(`Owner-${pick.owner}`, [pid])));
                    } else {
                      pick.req.d.resolve(json({ error: "pools err" }, 500));
                    }
                  } else if (pick.req.kind === "config") {
                    if (action.ok) {
                      pick.req.d.resolve(json(configPayload(`pool-${pick.owner}-${pick.req.id}`)));
                    } else {
                      pick.req.d.resolve(json({ error: "cfg err" }, 500));
                    }
                  } else {
                    if (action.ok) {
                      pick.req.d.resolve(json({ ok: true }));
                    } else {
                      pick.req.d.resolve(json({ error: "patch err" }, 500));
                    }
                  }
                });
                await flush();
                capture();
                if (isStale) {
                  if (pick.req.kind === "patch") cov.staleWriteDropped += 1;
                  else cov.staleReadDropped += 1;
                } else if (pick.req.kind === "patch" && action.ok) {
                  cov.writeCommitted += 1;
                }
              }
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            const text = host.textContent ?? "";
            const other = ownerTag === "A" ? "B" : "A";
            if (text.includes(`Owner-${other}`)) {
              violations.push(`foreign owner ${other} pool leaked into active owner ${ownerTag} studio view`);
            }
            const activePatches = tracked.filter(
              (item) => item.req.kind === "patch" && !item.req.settled && item.owner === ownerTag && item.epoch === epoch,
            );
            if (activePatches.length > 1) {
              violations.push(`multiple concurrent slot PATCHes (${activePatches.length}) active for owner ${ownerTag}`);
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

    expect(cov.ownerSwitchCleared).toBeGreaterThan(0);
    expect(cov.staleReadDropped).toBeGreaterThan(0);
    expect(cov.staleWriteDropped).toBeGreaterThan(0);
    expect(cov.writeCommitted).toBeGreaterThan(0);
    expect(cov.eventReloaded).toBeGreaterThan(0);
  });
});
