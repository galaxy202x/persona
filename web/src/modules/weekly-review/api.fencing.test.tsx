// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { WeeklyReview } from "../../lib/weekly-review-wire";
import { runMbtAsync } from "../../test/mbt-engine";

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

interface PendingGet {
  id: number;
  path: string;
  signal?: AbortSignal;
  d: Deferred<WeeklyReview>;
  settled: boolean;
}

const hub = vi.hoisted(() => ({
  gets: [] as PendingGet[],
  nextId: 1,
}));

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: vi.fn((path: string, init: { signal?: AbortSignal } = {}) => {
    if (path.startsWith("/weekly-reviews/")) {
      const d = deferred<WeeklyReview>();
      hub.gets.push({ id: hub.nextId++, path, signal: init.signal, d, settled: false });
      return d.promise;
    }
    return Promise.reject(new Error(`unexpected ${path}`));
  }),
}));

import { setToken } from "../../lib/api";
import { PREPARING_POLL_MS, useReview } from "./api";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makeReview(id: string, state: "preparing" | "ready" | "failed", title: string, version = 1): WeeklyReview {
  return {
    id: id as WeeklyReview["id"],
    state,
    from: "2026-11-28T00:00:00Z",
    to: "2026-12-05T00:00:00Z",
    version,
    title,
    updated_at: "2026-12-05T00:00:00Z",
    pages: [],
  };
}

let host: HTMLDivElement;
let root: Root;

async function flush(): Promise<void> {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

function Probe({ id, manager, onState }: { id: string; manager?: string; onState: (s: ReturnType<typeof useReview>) => void }) {
  const s = useReview(id, true, manager);
  onState(s);
  return <div data-title={s.review?.title ?? ""} data-error={s.error ?? ""} />;
}

beforeEach(() => {
  vi.useFakeTimers();
  localStorage.clear();
  setToken("use-review-owner-A");
  hub.gets = [];
  hub.nextId = 1;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
});

describe("useReview credential-owner subscription and replace() fencing", () => {
  it("clears previous account review immediately on credential switch, aborts in-flight poll, and loads new account", async () => {
    let latest!: ReturnType<typeof useReview>;
    act(() => root.render(<Probe id="2026-W49" onState={(s) => { latest = s; }} />));
    expect(hub.gets).toHaveLength(1);
    const reqA1 = hub.gets[0]!;

    await act(async () => {
      reqA1.settled = true;
      reqA1.d.resolve(makeReview("2026-W49", "preparing", "Owner A Secret Review"));
    });
    await flush();
    expect(latest.review?.title).toBe("Owner A Secret Review");

    // Advance one poll interval so a second Owner A read is in flight.
    await act(async () => {
      vi.advanceTimersByTime(PREPARING_POLL_MS);
      await Promise.resolve();
    });
    expect(hub.gets).toHaveLength(2);
    const reqA2 = hub.gets[1]!;

    // Switch credential owner to Owner B: Owner A's review must clear synchronously, reqA2 must abort, and Owner B must fetch.
    await act(async () => {
      setToken("use-review-owner-B");
    });
    await flush();

    expect(latest.review).toBeNull();
    expect(reqA2.signal?.aborted).toBe(true);
    expect(hub.gets).toHaveLength(3);
    const reqB = hub.gets[2]!;

    // Owner A's stale read resolves late — must NOT leak into Owner B.
    await act(async () => {
      reqA2.settled = true;
      reqA2.d.resolve(makeReview("2026-W49", "ready", "Owner A Late Leak"));
    });
    await flush();
    expect(latest.review).toBeNull();

    // Owner B's read resolves cleanly.
    await act(async () => {
      reqB.settled = true;
      reqB.d.resolve(makeReview("2026-W49", "ready", "Owner B Review"));
    });
    await flush();
    expect(latest.review?.title).toBe("Owner B Review");
  });

  it("aborts in-flight GET, clears stale error, and cancels preparing poll when replace() commits fresher review", async () => {
    let latest!: ReturnType<typeof useReview>;
    act(() => root.render(<Probe id="2026-W49" onState={(s) => { latest = s; }} />));
    const req1 = hub.gets[0]!;
    await act(async () => {
      req1.settled = true;
      req1.d.reject(new Error("transient read error"));
    });
    await flush();
    expect(latest.error).toBe("transient read error");

    // Start a reload (simulating MeetingBar onStale poll) while mutation completes via replace().
    act(() => latest.reload());
    expect(hub.gets).toHaveLength(2);
    const req2 = hub.gets[1]!;

    // MeetingBar's pickMeeting returns authoritative review v2 and calls replace().
    act(() => latest.replace(makeReview("2026-W49", "ready", "Booked Meeting v2", 2)));
    await flush();

    expect(latest.review?.title).toBe("Booked Meeting v2");
    expect(latest.error).toBeNull();
    expect(req2.signal?.aborted).toBe(true);

    // Slower pre-mutation GET settles late with stale v1 — must NOT overwrite Booked Meeting v2 or start polling.
    await act(async () => {
      req2.settled = true;
      req2.d.resolve(makeReview("2026-W49", "preparing", "Stale Pre-Booking v1", 1));
    });
    await flush();
    expect(latest.review?.title).toBe("Booked Meeting v2");
    expect(latest.review?.version).toBe(2);

    await act(async () => {
      vi.advanceTimersByTime(PREPARING_POLL_MS * 3);
      await Promise.resolve();
    });
    expect(hub.gets).toHaveLength(2);
  });

  it("MBT: preserves owner isolation, monotonic replace() freshness, and poll cleanup under seeded interleavings", async () => {
    const cov = {
      ownerSwitchCleared: 0,
      staleGetDropped: 0,
      replaceProtectedFromStaleGet: 0,
      pollFired: 0,
      freshCommit: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      hub.gets = [];
      hub.nextId = 1;
      let ownerTag: "A" | "B" = "A";
      let ownerSeq = 1;
      let reviewId = "2026-W49";
      let latest!: ReturnType<typeof useReview>;
      let epoch = 1;
      let minVersionForEpoch = 0;
      setToken(`mbt-ur-A-${ownerSeq}`);

      interface TrackedGet {
        req: PendingGet;
        owner: "A" | "B";
        reviewId: string;
        epoch: number;
        version: number;
      }
      const tracked: TrackedGet[] = [];
      let captured = 0;
      let versionCounter = 1;
      const capture = () => {
        while (captured < hub.gets.length) {
          tracked.push({
            req: hub.gets[captured]!,
            owner: ownerTag,
            reviewId,
            epoch,
            version: versionCounter++,
          });
          captured += 1;
        }
      };

      act(() => root.render(<Probe id={reviewId} onState={(s) => { latest = s; }} />));
      capture();

      type Action =
        | { type: "switchOwner" }
        | { type: "switchId" }
        | { type: "reload" }
        | { type: "replace" }
        | { type: "tickPoll" }
        | { type: "settle"; index: number; mode: "ready" | "preparing" | "fail" };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "useReview.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const pending = tracked.filter((t) => !t.req.settled);
            const choices: Action[] = [
              { type: "switchOwner" },
              { type: "switchId" },
              { type: "reload" },
              { type: "replace" },
              { type: "tickPoll" },
            ];
            if (pending.length > 0) {
              const idx = rng.int(pending.length);
              choices.push(
                { type: "settle", index: idx, mode: "ready" },
                { type: "settle", index: idx, mode: "preparing" },
                { type: "settle", index: idx, mode: "fail" },
              );
            }
            return choices;
          },
          step: async (state, action) => {
            if (action.type === "switchOwner") {
              ownerTag = ownerTag === "A" ? "B" : "A";
              ownerSeq += 1;
              epoch += 1;
              minVersionForEpoch = 0;
              await act(async () => {
                setToken(`mbt-ur-${ownerTag}-${ownerSeq}`);
              });
              await flush();
              capture();
              cov.ownerSwitchCleared += 1;
            } else if (action.type === "switchId") {
              reviewId = reviewId === "2026-W49" ? "2026-W50" : "2026-W49";
              epoch += 1;
              minVersionForEpoch = 0;
              act(() => root.render(<Probe id={reviewId} onState={(s) => { latest = s; }} />));
              await flush();
              capture();
            } else if (action.type === "reload") {
              epoch += 1;
              act(() => latest.reload());
              await flush();
              capture();
            } else if (action.type === "replace") {
              const nextVer = versionCounter++;
              epoch += 1;
              minVersionForEpoch = nextVer;
              act(() =>
                latest.replace(makeReview(reviewId, "ready", `Owner-${ownerTag} ${reviewId} Replaced-v${nextVer}`, nextVer)),
              );
              await flush();
            } else if (action.type === "tickPoll") {
              const before = hub.gets.length;
              await act(async () => {
                vi.advanceTimersByTime(PREPARING_POLL_MS);
                await Promise.resolve();
              });
              capture();
              if (hub.gets.length > before) cov.pollFired += 1;
            } else if (action.type === "settle") {
              const pending = tracked.filter((t) => !t.req.settled);
              if (pending.length > 0) {
                const pick = pending[action.index % pending.length]!;
                const isStale = pick.owner !== ownerTag || pick.reviewId !== reviewId || pick.epoch !== epoch || Boolean(pick.req.signal?.aborted);
                const replacedAhead = minVersionForEpoch > pick.version && pick.owner === ownerTag && pick.reviewId === reviewId;
                await act(async () => {
                  pick.req.settled = true;
                  if (action.mode === "fail") {
                    pick.req.d.reject(new Error("read error"));
                  } else {
                    pick.req.d.resolve(
                      makeReview(
                        pick.reviewId,
                        action.mode,
                        `Owner-${pick.owner} ${pick.reviewId} Get-v${pick.version}`,
                        pick.version,
                      ),
                    );
                  }
                });
                await flush();
                capture();
                if (isStale) {
                  cov.staleGetDropped += 1;
                  if (replacedAhead) cov.replaceProtectedFromStaleGet += 1;
                } else if (action.mode !== "fail") {
                  minVersionForEpoch = Math.max(minVersionForEpoch, pick.version);
                  cov.freshCommit += 1;
                }
              }
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            const rev = latest.review;
            if (rev) {
              const other = ownerTag === "A" ? "B" : "A";
              if (rev.title.includes(`Owner-${other}`)) {
                violations.push(`foreign owner ${other} review leaked into active owner ${ownerTag}: ${rev.title}`);
              }
              if (rev.id !== reviewId) {
                violations.push(`stale review id ${rev.id} shown for active ${reviewId}`);
              }
              if (rev.version < minVersionForEpoch) {
                violations.push(`review regressed from version ${minVersionForEpoch} to ${rev.version}`);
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

    expect(cov.ownerSwitchCleared).toBeGreaterThan(0);
    expect(cov.staleGetDropped).toBeGreaterThan(0);
    expect(cov.replaceProtectedFromStaleGet).toBeGreaterThan(0);
    expect(cov.pollFired).toBeGreaterThan(0);
    expect(cov.freshCommit).toBeGreaterThan(0);
  });
});
