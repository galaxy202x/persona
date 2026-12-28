// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import type { KBEntry, KBList } from "../../../lib/kb";
import { runMbtAsync } from "../../../test/mbt-engine";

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

interface PendingApi {
  id: number;
  path: "/kb/events" | "/kb/recordings";
  signal: AbortSignal | undefined;
  d: Deferred<KBList>;
  settled: boolean;
}

const mocks = vi.hoisted(() => ({
  calls: [] as PendingApi[],
  nextId: 1,
}));

vi.mock("../../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../../lib/api")>();
  return {
    ...actual,
    api: vi.fn((path: string, opts?: { signal?: AbortSignal }) => {
      if (path === "/kb/events" || path === "/kb/recordings") {
        const d = deferred<KBList>();
        const entry: PendingApi = {
          id: mocks.nextId++,
          path,
          signal: opts?.signal,
          d,
          settled: false,
        };
        mocks.calls.push(entry);
        return d.promise;
      }
      return Promise.resolve({});
    }),
  };
});

import { setToken } from "../../../lib/api";
import { TodayMeetingsSection } from "./TodayMeetingsSection";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function localIso(hour: number, minute: number): string {
  const now = new Date();
  return new Date(now.getFullYear(), now.getMonth(), now.getDate(), hour, minute, 0, 0).toISOString();
}

function makeEvent(id: string, name: string, hour = 10): KBEntry {
  return {
    kind: "events",
    id,
    name,
    relevance: 0,
    start_at: localIso(hour, 0),
    end_at: localIso(hour + 1, 0),
  };
}

function makeFallbackRec(id: string, eventId: string, name: string): KBEntry {
  return {
    kind: "recordings",
    id,
    name,
    recording_kind: "meeting",
    relevance: 0,
    start_at: localIso(10, 5),
    meeting_ref: { kind: "events", id: eventId, name: "Linked" },
  };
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
  setToken("owner-token-A");
  mocks.calls = [];
  mocks.nextId = 1;
  Object.defineProperty(document, "visibilityState", {
    configurable: true,
    value: "visible",
  });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("TodayMeetingsSection load fencing and transient failure resilience", () => {
  it("aborts superseded visibilitychange reloads and ignores slower out-of-order responses", async () => {
    await act(async () => {
      root.render(<TodayMeetingsSection refreshKey={1} />);
    });
    expect(mocks.calls).toHaveLength(2);
    const [ev1, rec1] = mocks.calls;

    // Trigger a visibilitychange reload before the first load completes.
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(mocks.calls).toHaveLength(4);
    const [ev2, rec2] = mocks.calls.slice(2);
    expect(ev1.signal?.aborted).toBe(true);
    expect(rec1.signal?.aborted).toBe(true);

    // Newer load (2) settles first.
    await act(async () => {
      ev2.settled = true;
      rec2.settled = true;
      ev2.d.resolve({ items: [makeEvent("ev-fresh", "Fresh Meeting")] });
      rec2.d.resolve({ items: [makeFallbackRec("rec-fresh", "ev-fresh", "Fresh Rec")] });
    });
    await flush();

    expect(host.textContent).toContain("Fresh Meeting");
    expect(host.textContent).toContain("Fresh Rec");

    // Stale load (1) resolves late — must NOT overwrite fresher data.
    await act(async () => {
      ev1.settled = true;
      rec1.settled = true;
      ev1.d.resolve({ items: [makeEvent("ev-stale", "Stale Meeting")] });
      rec1.d.resolve({ items: [] });
    });
    await flush();

    expect(host.textContent).toContain("Fresh Meeting");
    expect(host.textContent).toContain("Fresh Rec");
    expect(host.textContent).not.toContain("Stale Meeting");
  });

  it("preserves already-loaded meetings and linked recordings when a background refresh fails transiently", async () => {
    await act(async () => {
      root.render(<TodayMeetingsSection refreshKey={1} />);
    });
    const [ev1, rec1] = mocks.calls;
    await act(async () => {
      ev1.settled = true;
      rec1.settled = true;
      ev1.d.resolve({ items: [makeEvent("ev-1", "Loaded Standup")] });
      rec1.d.resolve({ items: [makeFallbackRec("rec-1", "ev-1", "Standup Recording")] });
    });
    await flush();

    expect(host.textContent).toContain("Loaded Standup");
    expect(host.textContent).toContain("Standup Recording");

    // Background refresh fails transiently on both endpoints.
    await act(async () => {
      root.render(<TodayMeetingsSection refreshKey={2} />);
    });
    const [ev2, rec2] = mocks.calls.slice(2);
    await act(async () => {
      ev2.settled = true;
      rec2.settled = true;
      ev2.d.reject(new Error("hub temporarily unreachable"));
      rec2.d.reject(new Error("hub temporarily unreachable"));
    });
    await flush();

    // Previously loaded events and fallback recordings must remain visible.
    expect(host.textContent).toContain("Loaded Standup");
    expect(host.textContent).toContain("Standup Recording");
    expect(host.querySelector('[data-testid="today-meetings-empty"]')).toBeNull();
  });

  it("clears previous account meetings immediately and drops late responses across credential owner switches", async () => {
    await act(async () => {
      root.render(<TodayMeetingsSection refreshKey={1} />);
    });
    const [evA1, recA1] = mocks.calls;
    await act(async () => {
      evA1.settled = true;
      recA1.settled = true;
      evA1.d.resolve({ items: [makeEvent("ev-a", "Account A Secret Sync")] });
      recA1.d.resolve({ items: [] });
    });
    await flush();
    expect(host.textContent).toContain("Account A Secret Sync");

    // Start a refresh under Account A, then switch credential owner to Account B before it settles.
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    const [evA2, recA2] = mocks.calls.slice(2);

    await act(async () => {
      setToken("owner-token-B");
    });
    await flush();

    // Account A meetings must vanish immediately and in-flight A calls must abort.
    expect(host.textContent).not.toContain("Account A Secret Sync");
    expect(evA2.signal?.aborted).toBe(true);
    expect(recA2.signal?.aborted).toBe(true);

    // Resolve Account A's late in-flight load after switching to B.
    await act(async () => {
      evA2.settled = true;
      recA2.settled = true;
      evA2.d.resolve({ items: [makeEvent("ev-a-late", "Account A Late Leak")] });
      recA2.d.resolve({ items: [] });
    });
    await flush();
    expect(host.textContent).not.toContain("Account A Late Leak");

    // Account B's fresh load populates cleanly.
    const callsB = mocks.calls.slice(4);
    expect(callsB).toHaveLength(2);
    await act(async () => {
      callsB[0].settled = true;
      callsB[1].settled = true;
      callsB[0].d.resolve({ items: [makeEvent("ev-b", "Account B Review")] });
      callsB[1].d.resolve({ items: [] });
    });
    await flush();
    expect(host.textContent).toContain("Account B Review");
    expect(host.textContent).not.toContain("Account A");
  });

  it("MBT: preserves monotonic freshness, transient-error resilience, and credential isolation under seeded interleavings", async () => {
    const cov = {
      staleBatchDropped: 0,
      transientErrorPreserved: 0,
      ownerSwitchCleared: 0,
      freshUpdateCommitted: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      mocks.calls = [];
      mocks.nextId = 1;
      let ownerTag: "A" | "B" = "A";
      setToken("mbt-owner-A");
      let refreshKey = 1;
      let batchCounter = 0;

      interface Batch {
        batchId: number;
        owner: "A" | "B";
        rev: number;
        evCall: PendingApi;
        recCall: PendingApi;
      }

      const batches: Batch[] = [];
      let committedRevByOwner: Record<"A" | "B", number> = { A: 0, B: 0 };
      let currentBatchId = 0;

      const captureNewBatches = () => {
        while (batches.length * 2 + 1 < mocks.calls.length) {
          const idx = batches.length * 2;
          batchCounter += 1;
          currentBatchId = batchCounter;
          batches.push({
            batchId: batchCounter,
            owner: ownerTag,
            rev: batchCounter,
            evCall: mocks.calls[idx],
            recCall: mocks.calls[idx + 1],
          });
        }
      };

      await act(async () => {
        root.render(<TodayMeetingsSection refreshKey={refreshKey} />);
      });
      captureNewBatches();

      type Action =
        | { type: "visibilityReload" }
        | { type: "bumpRefreshKey" }
        | { type: "switchOwner" }
        | { type: "settleBatch"; index: number; evOk: boolean; recOk: boolean };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "TodayMeetingsSection.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const pendingBatches = batches.filter((b) => !b.evCall.settled || !b.recCall.settled);
            const choices: Action[] = [
              { type: "visibilityReload" },
              { type: "bumpRefreshKey" },
              { type: "switchOwner" },
            ];
            if (pendingBatches.length > 0) {
              const idx = rng.int(pendingBatches.length);
              choices.push(
                { type: "settleBatch", index: idx, evOk: true, recOk: true },
                { type: "settleBatch", index: idx, evOk: true, recOk: true },
                { type: "settleBatch", index: idx, evOk: false, recOk: true },
                { type: "settleBatch", index: idx, evOk: true, recOk: false },
                { type: "settleBatch", index: idx, evOk: false, recOk: false },
              );
            }
            return choices;
          },
          step: async (state, action) => {
            if (action.type === "visibilityReload") {
              await act(async () => {
                document.dispatchEvent(new Event("visibilitychange"));
              });
              captureNewBatches();
            } else if (action.type === "bumpRefreshKey") {
              refreshKey += 1;
              await act(async () => {
                root.render(<TodayMeetingsSection refreshKey={refreshKey} />);
              });
              captureNewBatches();
            } else if (action.type === "switchOwner") {
              ownerTag = ownerTag === "A" ? "B" : "A";
              committedRevByOwner = { A: 0, B: 0 };
              await act(async () => {
                setToken(ownerTag === "A" ? `mbt-owner-A-${batchCounter}` : `mbt-owner-B-${batchCounter}`);
              });
              await flush();
              captureNewBatches();
              cov.ownerSwitchCleared += 1;
            } else if (action.type === "settleBatch") {
              const pendingBatches = batches.filter((b) => !b.evCall.settled || !b.recCall.settled);
              if (pendingBatches.length > 0) {
                const pick = pendingBatches[action.index % pendingBatches.length];
                const isLatest =
                  pick.batchId === currentBatchId &&
                  pick.owner === ownerTag &&
                  !pick.evCall.signal?.aborted &&
                  !pick.recCall.signal?.aborted;
                const hadCommitted = committedRevByOwner[ownerTag] > 0;

                await act(async () => {
                  if (!pick.evCall.settled) {
                    pick.evCall.settled = true;
                    if (action.evOk) {
                      pick.evCall.d.resolve({
                        items: [makeEvent(`ev-${pick.owner}-${pick.rev}`, `Owner-${pick.owner} Rev-${pick.rev}`)],
                      });
                    } else {
                      pick.evCall.d.reject(new Error("transient events error"));
                    }
                  }
                  if (!pick.recCall.settled) {
                    pick.recCall.settled = true;
                    if (action.recOk) {
                      pick.recCall.d.resolve({
                        items: [makeFallbackRec(`rec-${pick.owner}-${pick.rev}`, `ev-${pick.owner}-${pick.rev}`, `Rec-${pick.owner}-${pick.rev}`)],
                      });
                    } else {
                      pick.recCall.d.reject(new Error("transient recordings error"));
                    }
                  }
                });
                await flush();

                if (!isLatest) {
                  cov.staleBatchDropped += 1;
                } else if (action.evOk) {
                  committedRevByOwner[ownerTag] = pick.rev;
                  cov.freshUpdateCommitted += 1;
                } else if (hadCommitted) {
                  cov.transientErrorPreserved += 1;
                }
              }
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            const text = host.textContent ?? "";
            const otherOwner = ownerTag === "A" ? "B" : "A";
            if (text.includes(`Owner-${otherOwner}`)) {
              violations.push(`foreign owner ${otherOwner} leaked into active owner ${ownerTag} view`);
            }
            const committedRev = committedRevByOwner[ownerTag];
            if (committedRev > 0) {
              const expectedLabel = `Owner-${ownerTag} Rev-${committedRev}`;
              if (!text.includes(expectedLabel)) {
                violations.push(`expected committed meeting "${expectedLabel}" to remain visible, got "${text}"`);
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

    expect(cov.staleBatchDropped).toBeGreaterThan(0);
    expect(cov.transientErrorPreserved).toBeGreaterThan(0);
    expect(cov.ownerSwitchCleared).toBeGreaterThan(0);
    expect(cov.freshUpdateCommitted).toBeGreaterThan(0);
  });
});
