// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { addCatalogs, initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { runMbtAsync } from "../../test/mbt-engine";
import { ExecutionPoolsCard } from "./ExecutionPoolsCard";
import { executionPools } from "./module";

const toast = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));
vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  const machines = [{ id: "m1", name: "Office Mac", online: true }];
  return {
    ...real,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T): T =>
      select({ ...real.getState(), machines } as ReturnType<typeof real.getState>),
  };
});
vi.mock("../../views/execution/hooks", () => ({
  useExecutionCatalog: () => ({
    catalog: {
      runtimes: [{ runtime: "claude" }, { runtime: "codex" }],
      channels: [{ name: "gw", display_name: "Team Gateway", kind: "managed", runtimes: ["claude", "codex"] }],
      machines: [{ machine: "m1", online: true, known: true, runtimes: ["claude", "codex"], channels: ["gw", "native:claude"] }],
    },
    loading: false,
    error: "",
  }),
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
  kind: "get" | "put" | "delete" | "resolve" | "rollback" | "refreshModels";
  url: string;
  signal: AbortSignal | undefined;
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

const button = (label: string) =>
  Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === label);

function catalogFor(ownerLabel: string, rev: number, ids = ["pool-1"]) {
  return {
    revision: rev,
    pools: ids.map((id) => ({
      id,
      name: `${ownerLabel} ${id} r${rev}`,
      kind: "node",
      member_mode: "auto_matching",
      spec: { runtime: "claude", channel: "gw", model: "claude-sonnet-4-6" },
      source: "explicit",
      ready_machines: ["m1"],
      active_tasks: 0,
      available_slots: -1,
    })),
    rollbacks: [{ revision: Math.max(1, rev - 1), at: "2026-11-28T00:00:00Z", action: "save", pool: ids[0], ids }],
  };
}

function resolvePayload(ownerLabel: string, poolId: string, model: string) {
  return {
    pool_id: poolId,
    kind: "node",
    machine: `${ownerLabel}-machine`,
    candidate: 0,
    of: 1,
    spec: { runtime: "claude", channel: "gw", model },
    reason: "first",
    verdict: { spec: { runtime: "claude", model }, level: "allowed", recommended: true },
    active_tasks: 0,
  };
}

beforeEach(async () => {
  await initI18n("en");
  await addCatalogs(executionPools.locales!);
  localStorage.clear();
  setToken("epc-owner-A");
  toast.mockClear();
  reqs = [];
  nextReqId = 1;
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = (init?.method ?? "GET").toUpperCase();
      let kind: PendingReq["kind"] = "get";
      if (method === "PUT" && /\/execution\/pools\/[^/?]+$/.test(url)) kind = "put";
      else if (method === "DELETE" && url.includes("/execution/pools/")) kind = "delete";
      else if (method === "POST" && url.endsWith("/execution/pools/resolve")) kind = "resolve";
      else if (method === "POST" && url.endsWith("/execution/pools/rollback")) kind = "rollback";
      else if (method === "POST" && url.includes("/refresh-models")) kind = "refreshModels";
      const d = deferred<Response>();
      reqs.push({ id: nextReqId++, kind, url, signal: init?.signal ?? undefined, d, settled: false });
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
  vi.unstubAllGlobals();
});

describe("ExecutionPoolsCard credential and mutation fencing", () => {
  it("clears previous account pools and 404 missing state on credential switch and drops late catalog loads", async () => {
    const onMissing = vi.fn();
    await act(async () => {
      root.render(<ExecutionPoolsCard onMissing={onMissing} />);
    });
    expect(reqs).toHaveLength(1);
    const getA = reqs[0]!;

    // Owner A hub returns 404 (older hub).
    await act(async () => {
      getA.settled = true;
      getA.d.resolve(json({ error: "not found" }, 404));
    });
    await flush();
    expect(host.textContent).toBe("");
    expect(onMissing).toHaveBeenCalledTimes(1);

    // Switch to Owner B (newer hub): missing must reset and load Owner B's pools.
    await act(async () => {
      setToken("epc-owner-B");
    });
    await flush();
    expect(reqs).toHaveLength(2);
    const getB = reqs[1]!;

    await act(async () => {
      getB.settled = true;
      getB.d.resolve(json(catalogFor("Owner-B", 2, ["pool-b"])));
    });
    await flush();
    expect(host.textContent).toContain("Owner-B pool-b r2");

    // Start a resolve test on Owner B, then switch to Owner C before resolve settles.
    await act(async () => {
      button(t("execution-pools.pool_test_resolve"))!.click();
    });
    const resolveB = reqs.find((r) => r.kind === "resolve")!;
    expect(resolveB).toBeDefined();

    await act(async () => {
      setToken("epc-owner-C");
    });
    await flush();

    // Owner B's pool must vanish immediately and Owner C fetches its own catalog.
    expect(host.textContent).not.toContain("Owner-B");
    const getC = reqs.filter((r) => r.kind === "get").at(-1)!;
    await act(async () => {
      getC.settled = true;
      getC.d.resolve(json(catalogFor("Owner-C", 1, ["pool-c"])));
    });
    await flush();
    expect(host.textContent).toContain("Owner-C pool-c r1");

    // Owner B's late resolve response settles — must NOT render Owner-B machine in Owner C's card.
    await act(async () => {
      resolveB.settled = true;
      resolveB.d.resolve(json(resolvePayload("Owner-B", "pool-b", "owner-b-model")));
    });
    await flush();
    expect(host.textContent).not.toContain("Owner-B-machine");
    expect(host.textContent).toContain("Owner-C pool-c r1");
  });

  it("prevents a late DELETE from Owner A from toasting, reloading, or unlocking Owner B's active mutation", async () => {
    await act(async () => {
      root.render(<ExecutionPoolsCard />);
    });
    await act(async () => {
      reqs[0]!.settled = true;
      reqs[0]!.d.resolve(json(catalogFor("Owner-A", 1, ["pool-a"])));
    });
    await flush();
    expect(host.textContent).toContain("Owner-A pool-a r1");

    // Start DELETE on Owner A.
    await act(async () => {
      button(t("execution-pools.pool_delete"))!.click();
    });
    const delA = reqs.find((r) => r.kind === "delete")!;
    expect(delA).toBeDefined();

    // Switch to Owner B while Owner A's DELETE is pending.
    await act(async () => {
      setToken("epc-owner-B");
    });
    await flush();
    const getB = reqs.filter((r) => r.kind === "get").at(-1)!;
    await act(async () => {
      getB.settled = true;
      getB.d.resolve(json(catalogFor("Owner-B", 5, ["pool-b1", "pool-b2"])));
    });
    await flush();
    expect(host.textContent).toContain("Owner-B pool-b1 r5");

    // Start DELETE on Owner B.
    await act(async () => {
      button(t("execution-pools.pool_delete"))!.click();
    });
    const delB = reqs.filter((r) => r.kind === "delete").at(-1)!;
    expect(delB).not.toBe(delA);
    const reqCountBeforeStale = reqs.length;
    toast.mockClear();

    // Owner A's stale DELETE completes while Owner B's DELETE is still pending.
    await act(async () => {
      delA.settled = true;
      delA.d.resolve(json({ ok: true, revision: 2 }));
    });
    await flush();

    // Must NOT toast, must NOT trigger reload, and must NOT unlock Owner B's delete button.
    expect(toast).not.toHaveBeenCalled();
    expect(reqs.length).toBe(reqCountBeforeStale);
    expect(button(t("execution-pools.pool_delete"))!.disabled).toBe(true);

    // Owner B's DELETE completes normally.
    await act(async () => {
      delB.settled = true;
      delB.d.resolve(json({ ok: true, revision: 6 }));
    });
    await flush();
    expect(toast).toHaveBeenCalledTimes(1);
    expect(reqs.filter((r) => r.kind === "get")).toHaveLength(3);
  });

  it("MBT: preserves credential isolation and single-flight write locks under seeded interleavings", async () => {
    const cov = {
      ownerSwitchCleared: 0,
      staleReadDropped: 0,
      staleWriteDropped: 0,
      writeCommitted: 0,
      resolveCommitted: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      reqs = [];
      nextReqId = 1;
      toast.mockClear();
      let ownerTag: "A" | "B" = "A";
      let ownerSeq = 1;
      let epoch = 1;
      setToken(`mbt-epc-A-${ownerSeq}`);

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
        root.render(<ExecutionPoolsCard />);
      });
      capture();

      type Action =
        | { type: "switchOwner" }
        | { type: "deletePool" }
        | { type: "testResolve" }
        | { type: "settle"; index: number; status: 200 | 404 | 500 };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "ExecutionPoolsCard.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const pending = tracked.filter((t) => !t.req.settled);
            const choices: Action[] = [
              { type: "switchOwner" },
              { type: "deletePool" },
              { type: "testResolve" },
            ];
            if (pending.length > 0) {
              const idx = rng.int(pending.length);
              choices.push(
                { type: "settle", index: idx, status: 200 },
                { type: "settle", index: idx, status: 200 },
                { type: "settle", index: idx, status: 404 },
                { type: "settle", index: idx, status: 500 },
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
                setToken(`mbt-epc-${ownerTag}-${ownerSeq}`);
              });
              await flush();
              capture();
              cov.ownerSwitchCleared += 1;
            } else if (action.type === "deletePool") {
              const btn = button(t("execution-pools.pool_delete"));
              if (btn && !btn.disabled) {
                await act(async () => {
                  btn.click();
                });
                capture();
              }
            } else if (action.type === "testResolve") {
              const btn = button(t("execution-pools.pool_test_resolve"));
              if (btn && !btn.disabled) {
                await act(async () => {
                  btn.click();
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
                  if (pick.req.kind === "get") {
                    if (action.status === 200) {
                      pick.req.d.resolve(json(catalogFor(`Owner-${pick.owner}`, pick.req.id, [`pool-${pick.req.id}`])));
                    } else {
                      pick.req.d.resolve(json({ error: `err-${action.status}` }, action.status));
                    }
                  } else if (pick.req.kind === "resolve") {
                    if (action.status === 200) {
                      pick.req.d.resolve(json(resolvePayload(`Owner-${pick.owner}`, `pool-${pick.req.id}`, `m-${pick.req.id}`)));
                    } else {
                      pick.req.d.resolve(json({ error: "resolve failed" }, 500));
                    }
                  } else {
                    if (action.status === 200) {
                      pick.req.d.resolve(json({ ok: true, revision: pick.req.id + 10 }));
                    } else {
                      pick.req.d.resolve(json({ error: "write failed" }, 500));
                    }
                  }
                });
                await flush();
                capture();
                if (isStale) {
                  if (pick.req.kind === "get") cov.staleReadDropped += 1;
                  else cov.staleWriteDropped += 1;
                } else if (pick.req.kind === "delete" && action.status === 200) {
                  cov.writeCommitted += 1;
                } else if (pick.req.kind === "resolve" && action.status === 200) {
                  cov.resolveCommitted += 1;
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
              violations.push(`foreign owner ${other} pool/resolve leaked into active owner ${ownerTag} card`);
            }
            const activeWrites = tracked.filter(
              (item) =>
                (item.req.kind === "delete" || item.req.kind === "put" || item.req.kind === "rollback") &&
                !item.req.settled &&
                item.owner === ownerTag &&
                item.epoch === epoch,
            );
            if (activeWrites.length > 1) {
              violations.push(`multiple concurrent writes (${activeWrites.length}) active for owner ${ownerTag}`);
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
    expect(cov.resolveCommitted).toBeGreaterThan(0);
  });
});
