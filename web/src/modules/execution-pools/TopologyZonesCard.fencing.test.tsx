// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { addCatalogs, initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { runMbtAsync } from "../../test/mbt-engine";
import { executionPools } from "./module";
import { TopologyZonesCard } from "./TopologyZonesCard";

const toast = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));
vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  const machines = [
    { id: "m1", name: "Office Mac", online: true },
    { id: "m2", name: "Home Server", online: true },
  ];
  return {
    ...real,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T): T =>
      select({ ...real.getState(), machines } as ReturnType<typeof real.getState>),
  };
});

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
  method: "GET" | "PUT";
  url: string;
  body?: Record<string, unknown>;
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
  Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes(label));
const nameInput = () =>
  host.querySelector(`input[placeholder="${t("execution-pools.zones_name_placeholder")}"]`) as HTMLInputElement | null;

function setInputValue(input: HTMLInputElement, value: string): void {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  setter.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
}

beforeEach(async () => {
  await initI18n("en");
  await addCatalogs(executionPools.locales!);
  localStorage.clear();
  setToken("topo-owner-A");
  toast.mockClear();
  reqs = [];
  nextReqId = 1;
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = ((init?.method ?? "GET").toUpperCase() === "PUT" ? "PUT" : "GET") as "GET" | "PUT";
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : undefined;
      const d = deferred<Response>();
      reqs.push({ id: nextReqId++, method, url, body, d, settled: false });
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

describe("TopologyZonesCard credential and mutation fencing", () => {
  it("clears previous account zones and 404 missing state on credential owner switch and drops late reads", async () => {
    await act(async () => {
      root.render(<TopologyZonesCard />);
    });
    expect(reqs).toHaveLength(1);
    const getA = reqs[0]!;

    // Owner A hub returns 404 (older hub without topology).
    await act(async () => {
      getA.settled = true;
      getA.d.resolve(json({ error: "not found" }, 404));
    });
    await flush();
    expect(host.textContent).toBe("");

    // Switch to Owner B (newer hub): missing flag must reset and fetch Owner B's topology.
    await act(async () => {
      setToken("topo-owner-B");
    });
    await flush();
    expect(reqs).toHaveLength(2);
    const getB = reqs[1]!;

    await act(async () => {
      getB.settled = true;
      getB.d.resolve(
        json({
          revision: 3,
          zones: [{ id: "z-b", name: "Owner B Cluster", machines: ["m1"] }],
          project_routes: [],
        }),
      );
    });
    await flush();
    expect(host.textContent).toContain("Owner B Cluster");

    // Trigger conflict reload under Owner B, then switch to Owner C while Owner B's GET is pending.
    await act(async () => {
      button(t("execution-pools.pool_delete"))!.click();
    });
    const putB = reqs[2]!;
    await act(async () => {
      putB.settled = true;
      putB.d.resolve(json({ error: "conflict" }, 409));
    });
    await flush();
    expect(reqs).toHaveLength(4);
    const getB2 = reqs[3]!;

    await act(async () => {
      setToken("topo-owner-C");
    });
    await flush();
    expect(host.textContent).not.toContain("Owner B Cluster");
    expect(reqs).toHaveLength(5);
    const getC = reqs[4]!;

    // Owner B's stale GET resolves late — must be dropped.
    await act(async () => {
      getB2.settled = true;
      getB2.d.resolve(
        json({
          revision: 4,
          zones: [{ id: "z-b-late", name: "Owner B Late Leak", machines: ["m1"] }],
          project_routes: [],
        }),
      );
    });
    await flush();
    expect(host.textContent).not.toContain("Owner B Late Leak");

    // Owner C's GET resolves cleanly.
    await act(async () => {
      getC.settled = true;
      getC.d.resolve(
        json({
          revision: 1,
          zones: [{ id: "z-c", name: "Owner C Cluster", machines: ["m2"] }],
          project_routes: [],
        }),
      );
    });
    await flush();
    expect(host.textContent).toContain("Owner C Cluster");
    expect(host.textContent).not.toContain("Owner B");
  });

  it("prevents a late PUT from Owner A from overwriting Owner B or unlocking Owner B's active mutation", async () => {
    await act(async () => {
      root.render(<TopologyZonesCard />);
    });
    const getA = reqs[0]!;
    await act(async () => {
      getA.settled = true;
      getA.d.resolve(
        json({
          revision: 2,
          zones: [{ id: "z-a", name: "Owner A Zone", machines: ["m1"] }],
          project_routes: [],
        }),
      );
    });
    await flush();
    expect(host.textContent).toContain("Owner A Zone");

    // Start a Delete PUT on Owner A.
    await act(async () => {
      button(t("execution-pools.pool_delete"))!.click();
    });
    expect(reqs).toHaveLength(2);
    const putA = reqs[1]!;

    // Switch to Owner B while Owner A's PUT is still in flight.
    await act(async () => {
      setToken("topo-owner-B");
    });
    await flush();
    expect(host.textContent).not.toContain("Owner A Zone");
    expect(reqs).toHaveLength(3);
    const getB = reqs[2]!;

    await act(async () => {
      getB.settled = true;
      getB.d.resolve(
        json({
          revision: 5,
          zones: [
            { id: "z-b1", name: "Owner B First", machines: ["m1"] },
            { id: "z-b2", name: "Owner B Second", machines: ["m2"] },
          ],
          project_routes: [],
        }),
      );
    });
    await flush();
    expect(host.textContent).toContain("Owner B First");

    // Owner B starts its own Delete PUT.
    await act(async () => {
      button(t("execution-pools.pool_delete"))!.click();
    });
    expect(reqs).toHaveLength(4);
    const putB = reqs[3]!;
    expect(putB.method).toBe("PUT");

    toast.mockClear();

    // Owner A's stale PUT finishes while Owner B's PUT is still in flight.
    await act(async () => {
      putA.settled = true;
      putA.d.resolve(
        json({
          ok: true,
          revision: 3,
          zones: [{ id: "z-a-ghost", name: "Owner A Ghost Zone", machines: [] }],
          project_routes: [],
        }),
      );
    });
    await flush();

    // Must NOT overwrite Owner B's UI, must NOT toast, and must NOT unlock Owner B's busy guard.
    expect(host.textContent).not.toContain("Owner A Ghost Zone");
    expect(host.textContent).toContain("Owner B First");
    expect(toast).not.toHaveBeenCalled();

    const deleteButtons = Array.from(host.querySelectorAll("button")).filter((b) =>
      b.textContent?.includes(t("execution-pools.pool_delete")),
    );
    expect(deleteButtons.every((b) => b.disabled)).toBe(true);

    // Attempting another delete click while Owner B's PUT is still pending must be blocked.
    await act(async () => {
      deleteButtons[1]?.click();
    });
    expect(reqs.filter((r) => r.method === "PUT")).toHaveLength(2);

    // Owner B's PUT completes normally.
    await act(async () => {
      putB.settled = true;
      putB.d.resolve(
        json({
          ok: true,
          revision: 6,
          zones: [{ id: "z-b2", name: "Owner B Second", machines: ["m2"] }],
          project_routes: [],
        }),
      );
    });
    await flush();
    expect(host.textContent).toContain("Owner B Second");
    expect(host.textContent).not.toContain("Owner B First");
    expect(toast).toHaveBeenCalledWith(t("execution-pools.pool_topology_saved"));
  });

  it("disables Add, Cancel, and draft controls while a zone save is in flight", async () => {
    await act(async () => {
      root.render(<TopologyZonesCard />);
    });
    await act(async () => {
      reqs[0]!.settled = true;
      reqs[0]!.d.resolve(
        json({
          revision: 1,
          zones: [{ id: "z1", name: "Office", machines: ["m1"] }],
          project_routes: [],
        }),
      );
    });
    await flush();

    await act(async () => {
      button(t("execution-pools.zones_add"))!.click();
    });
    const input = nameInput()!;
    await act(async () => {
      setInputValue(input, "Studio");
    });
    await act(async () => {
      button(t("execution.channel_save"))!.click();
    });
    expect(reqs).toHaveLength(2);
    expect(reqs[1]!.method).toBe("PUT");

    // While PUT is in flight, Add, Cancel, input, and checkboxes must be disabled so draft cannot be clobbered.
    expect(button(t("execution-pools.zones_add"))!.disabled).toBe(true);
    expect(button(t("common.cancel"))!.disabled).toBe(true);
    expect(nameInput()!.disabled).toBe(true);
    const checkboxes = Array.from(host.querySelectorAll<HTMLInputElement>('input[type="checkbox"]'));
    expect(checkboxes.length).toBeGreaterThan(0);
    expect(checkboxes.every((c) => c.disabled)).toBe(true);
  });

  it("MBT: preserves credential isolation and single-flight write locks under seeded interleavings", async () => {
    const cov = {
      ownerSwitchCleared: 0,
      staleReadDropped: 0,
      staleWriteDropped: 0,
      writeCommitted: 0,
      conflictReloaded: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      reqs = [];
      nextReqId = 1;
      toast.mockClear();
      let ownerTag: "A" | "B" = "A";
      let ownerSeq = 1;
      let epoch = 1;
      setToken(`mbt-topo-A-${ownerSeq}`);

      interface TrackedReq {
        req: PendingReq;
        owner: "A" | "B";
        epoch: number;
      }
      const tracked: TrackedReq[] = [];
      let captured = 0;
      const capture = () => {
        while (captured < reqs.length) {
          tracked.push({ req: reqs[captured]!, owner: ownerTag, epoch });
          captured += 1;
        }
      };

      await act(async () => {
        root.render(<TopologyZonesCard />);
      });
      capture();

      type Action =
        | { type: "switchOwner" }
        | { type: "deleteFirst" }
        | { type: "settle"; index: number; status: 200 | 404 | 409 | 500 };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "TopologyZonesCard.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const pending = tracked.filter((t) => !t.req.settled);
            const choices: Action[] = [{ type: "switchOwner" }, { type: "deleteFirst" }];
            if (pending.length > 0) {
              const idx = rng.int(pending.length);
              choices.push(
                { type: "settle", index: idx, status: 200 },
                { type: "settle", index: idx, status: 200 },
                { type: "settle", index: idx, status: 409 },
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
                setToken(`mbt-topo-${ownerTag}-${ownerSeq}`);
              });
              await flush();
              capture();
              cov.ownerSwitchCleared += 1;
            } else if (action.type === "deleteFirst") {
              const delBtn = button(t("execution-pools.pool_delete"));
              if (delBtn && !delBtn.disabled) {
                await act(async () => {
                  delBtn.click();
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
                  if (pick.req.method === "GET") {
                    if (action.status === 200) {
                      pick.req.d.resolve(
                        json({
                          revision: pick.req.id,
                          zones: [{ id: `z-${pick.req.id}`, name: `Owner-${pick.owner} Zone-${pick.req.id}`, machines: ["m1"] }],
                          project_routes: [],
                        }),
                      );
                    } else {
                      pick.req.d.resolve(json({ error: `err-${action.status}` }, action.status));
                    }
                  } else {
                    if (action.status === 200) {
                      pick.req.d.resolve(
                        json({
                          ok: true,
                          revision: pick.req.id + 100,
                          zones: [{ id: `z-put-${pick.req.id}`, name: `Owner-${pick.owner} Saved-${pick.req.id}`, machines: ["m2"] }],
                          project_routes: [],
                        }),
                      );
                    } else {
                      pick.req.d.resolve(json({ error: `put-err-${action.status}` }, action.status));
                    }
                  }
                });
                await flush();
                capture();
                if (isStale) {
                  if (pick.req.method === "GET") cov.staleReadDropped += 1;
                  else cov.staleWriteDropped += 1;
                } else if (pick.req.method === "PUT") {
                  if (action.status === 200) cov.writeCommitted += 1;
                  else if (action.status === 409) cov.conflictReloaded += 1;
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
              violations.push(`foreign owner ${other} zone leaked into active owner ${ownerTag} view`);
            }
            const activePuts = tracked.filter(
              (item) => item.req.method === "PUT" && !item.req.settled && item.owner === ownerTag && item.epoch === epoch,
            );
            if (activePuts.length > 1) {
              violations.push(`multiple concurrent PUTs (${activePuts.length}) active for owner ${ownerTag} epoch ${epoch}`);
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
    expect(cov.conflictReloaded).toBeGreaterThan(0);
  });
});
