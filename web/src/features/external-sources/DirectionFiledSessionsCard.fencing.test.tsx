// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, setToken } from "../../lib/api";
import { resetDirectionSessions, type DirectionDetailRead } from "../../lib/direction-sessions";
import { resetDirectionTree } from "../../lib/direction-tree";
import { reset } from "../../lib/store";
import { runMbtAsync } from "../../test/mbt-engine";

const hubEvents = vi.hoisted(() => ({
  listeners: new Map<string, Set<(msg: Record<string, unknown>) => void>>(),
}));

vi.mock("../../lib/store", async (orig) => {
  const actual = await orig<typeof import("../../lib/store")>();
  return {
    ...actual,
    onHubEvent: (type: string, fn: (msg: Record<string, unknown>) => void) => {
      if (!hubEvents.listeners.has(type)) hubEvents.listeners.set(type, new Set());
      hubEvents.listeners.get(type)!.add(fn);
      return () => {
        hubEvents.listeners.get(type)?.delete(fn);
      };
    },
  };
});

import { DirectionFiledSessionsCard } from "./DirectionFiledSessionsCard";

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

interface PendingRead {
  id: number;
  dirId: string;
  signal: AbortSignal | undefined;
  d: Deferred<DirectionDetailRead>;
  settled: boolean;
}

const fireHubEvent = (type: string, msg: Record<string, unknown> = {}) => {
  for (const fn of hubEvents.listeners.get(type) ?? []) fn(msg);
};

function makeDetail(dirId: string, label: string): DirectionDetailRead {
  return {
    id: dirId,
    name: label,
    sessions_unavailable: false,
    sessions: [
      {
        machine_id: "mac",
        session_id: `s-${dirId}-${label}`,
        title: `${label} Session`,
        source: "owner",
        at: "2026-12-04T09:00:00Z",
        state: "working",
      },
    ],
  };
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
let reads: PendingRead[];
let nextReadId: number;

function makeReader() {
  return (dirId: string, signal?: AbortSignal) => {
    const d = deferred<DirectionDetailRead>();
    reads.push({ id: nextReadId++, dirId, signal, d, settled: false });
    return d.promise;
  };
}

beforeEach(() => {
  localStorage.clear();
  setToken("dfs-owner-A");
  reads = [];
  nextReadId = 1;
  hubEvents.listeners.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetDirectionSessions();
  resetDirectionTree();
  reset();
  hubEvents.listeners.clear();
});

describe("DirectionFiledSessionsCard credential, scope, and gone-state fencing", () => {
  it("clears previous account sessions immediately on credential switch, aborts in-flight reads, and loads the new account", async () => {
    const reader = makeReader();
    const onDetailLoaded = vi.fn();
    act(() => {
      root.render(<DirectionFiledSessionsCard id="lead-1" readDetail={reader} onDetailLoaded={onDetailLoaded} />);
    });
    expect(reads).toHaveLength(1);
    const reqA1 = reads[0]!;

    await act(async () => {
      reqA1.settled = true;
      reqA1.d.resolve(makeDetail("lead-1", "Owner-A Secret"));
    });
    await flush();
    expect(host.textContent).toContain("Owner-A Secret Session");

    // Trigger a hello reload under Owner A so a second Owner A read is in flight, then switch to Owner B.
    act(() => fireHubEvent("hello"));
    expect(reads).toHaveLength(2);
    const reqA2 = reads[1]!;

    await act(async () => {
      setToken("dfs-owner-B");
    });
    await flush();

    // Owner A's filed sessions must clear immediately, reqA2 must abort, and Owner B must fetch fresh data.
    expect(host.textContent).not.toContain("Owner-A Secret");
    expect(reqA2.signal?.aborted).toBe(true);
    expect(reads).toHaveLength(3);
    const reqB = reads[2]!;

    // Owner A's late response resolves — must NOT overwrite Owner B or call onDetailLoaded.
    onDetailLoaded.mockClear();
    await act(async () => {
      reqA2.settled = true;
      reqA2.d.resolve(makeDetail("lead-1", "Owner-A Late Leak"));
    });
    await flush();
    expect(host.textContent).not.toContain("Owner-A Late Leak");
    expect(onDetailLoaded).not.toHaveBeenCalled();

    // Owner B's read resolves cleanly.
    await act(async () => {
      reqB.settled = true;
      reqB.d.resolve(makeDetail("lead-1", "Owner-B Work"));
    });
    await flush();
    expect(host.textContent).toContain("Owner-B Work Session");
    expect(onDetailLoaded).toHaveBeenCalledTimes(1);
  });

  it("does not resurrect stale sessions on hello reload after 404 direction_not_found", async () => {
    const reader = makeReader();
    act(() => {
      root.render(<DirectionFiledSessionsCard id="lead-del" readDetail={reader} />);
    });
    await act(async () => {
      reads[0]!.settled = true;
      reads[0]!.d.resolve(makeDetail("lead-del", "Soon Deleted"));
    });
    await flush();
    expect(host.textContent).toContain("Soon Deleted Session");

    // Hub reconnect reports 404 direction_not_found.
    act(() => fireHubEvent("hello"));
    expect(reads).toHaveLength(2);
    await act(async () => {
      reads[1]!.settled = true;
      reads[1]!.d.reject(new ApiError(404, "not found", { code: "direction_not_found" }));
    });
    await flush();
    expect(host.querySelector('[data-testid="direction-filed-sessions-gone"]')).not.toBeNull();
    expect(host.textContent).not.toContain("Soon Deleted Session");

    // A subsequent hello reload while still gone must NOT resurrect the deleted sessions while the request is pending.
    act(() => fireHubEvent("hello"));
    expect(reads).toHaveLength(3);
    expect(host.textContent).not.toContain("Soon Deleted Session");
    expect(host.querySelector('[data-testid="direction-filed-sessions-gone"]')).not.toBeNull();
  });

  it("MBT: preserves owner/direction isolation and deleted-direction permanence under seeded interleavings", async () => {
    const cov = {
      ownerSwitchCleared: 0,
      idSwitchCleared: 0,
      staleReadDropped: 0,
      gonePreservedAcrossReload: 0,
      freshReadCommitted: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      reads = [];
      nextReadId = 1;
      hubEvents.listeners.clear();
      const reader = makeReader();
      let ownerTag: "A" | "B" = "A";
      let ownerSeq = 1;
      let dirId = "dir-1";
      let epoch = 1;
      let currentGone = false;
      setToken(`mbt-dfs-A-${ownerSeq}`);

      interface Tracked {
        req: PendingRead;
        owner: "A" | "B";
        dirId: string;
        epoch: number;
      }
      const tracked: Tracked[] = [];
      let captured = 0;
      const capture = () => {
        while (captured < reads.length) {
          tracked.push({ req: reads[captured]!, owner: ownerTag, dirId, epoch });
          captured += 1;
        }
      };

      act(() => {
        root.render(<DirectionFiledSessionsCard id={dirId} readDetail={reader} />);
      });
      capture();

      type Action =
        | { type: "switchOwner" }
        | { type: "switchDir" }
        | { type: "helloReload" }
        | { type: "settle"; index: number; mode: "ok" | "notFound" | "err" };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "DirectionFiledSessionsCard.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const pending = tracked.filter((t) => !t.req.settled);
            const choices: Action[] = [
              { type: "switchOwner" },
              { type: "switchDir" },
              { type: "helloReload" },
            ];
            if (pending.length > 0) {
              const idx = rng.int(pending.length);
              choices.push(
                { type: "settle", index: idx, mode: "ok" },
                { type: "settle", index: idx, mode: "ok" },
                { type: "settle", index: idx, mode: "notFound" },
                { type: "settle", index: idx, mode: "err" },
              );
            }
            return choices;
          },
          step: async (state, action) => {
            if (action.type === "switchOwner") {
              ownerTag = ownerTag === "A" ? "B" : "A";
              ownerSeq += 1;
              epoch += 1;
              currentGone = false;
              await act(async () => {
                setToken(`mbt-dfs-${ownerTag}-${ownerSeq}`);
              });
              await flush();
              capture();
              cov.ownerSwitchCleared += 1;
            } else if (action.type === "switchDir") {
              dirId = dirId === "dir-1" ? "dir-2" : "dir-1";
              epoch += 1;
              currentGone = false;
              act(() => {
                root.render(<DirectionFiledSessionsCard id={dirId} readDetail={reader} />);
              });
              await flush();
              capture();
              cov.idSwitchCleared += 1;
            } else if (action.type === "helloReload") {
              epoch += 1;
              const wasGone = currentGone;
              act(() => fireHubEvent("hello"));
              capture();
              if (wasGone) cov.gonePreservedAcrossReload += 1;
            } else if (action.type === "settle") {
              const pending = tracked.filter((t) => !t.req.settled);
              if (pending.length > 0) {
                const pick = pending[action.index % pending.length]!;
                const isLatest =
                  pick.owner === ownerTag &&
                  pick.dirId === dirId &&
                  pick.epoch === epoch &&
                  !pick.req.signal?.aborted;
                await act(async () => {
                  pick.req.settled = true;
                  if (action.mode === "ok") {
                    pick.req.d.resolve(makeDetail(pick.dirId, `Owner-${pick.owner} Dir-${pick.dirId} R${pick.req.id}`));
                  } else if (action.mode === "notFound") {
                    pick.req.d.reject(new ApiError(404, "not found", { code: "direction_not_found" }));
                  } else {
                    pick.req.d.reject(new Error("transient err"));
                  }
                });
                await flush();
                if (!isLatest) {
                  cov.staleReadDropped += 1;
                } else if (action.mode === "ok") {
                  currentGone = false;
                  cov.freshReadCommitted += 1;
                } else if (action.mode === "notFound") {
                  currentGone = true;
                }
              }
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            const text = host.textContent ?? "";
            const otherOwner = ownerTag === "A" ? "B" : "A";
            const otherDir = dirId === "dir-1" ? "dir-2" : "dir-1";
            if (text.includes(`Owner-${otherOwner}`)) {
              violations.push(`foreign owner ${otherOwner} leaked into active owner ${ownerTag}`);
            }
            if (text.includes(`Dir-${otherDir}`)) {
              violations.push(`stale direction ${otherDir} leaked into active direction ${dirId}`);
            }
            if (currentGone && host.querySelector('[data-testid="direction-filed-sessions-gone"]') === null) {
              violations.push("gone banner vanished before a successful reload replaced it");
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
    expect(cov.idSwitchCleared).toBeGreaterThan(0);
    expect(cov.staleReadDropped).toBeGreaterThan(0);
    expect(cov.gonePreservedAcrossReload).toBeGreaterThan(0);
    expect(cov.freshReadCommitted).toBeGreaterThan(0);
  });
});
