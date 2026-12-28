// @vitest-environment jsdom
import { act, useCallback } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { setToken } from "../../lib/api";
import { runMbtAsync } from "../../test/mbt-engine";
import { useExternalRead } from "./useExternalRead";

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
  tag: string;
  signal: AbortSignal;
  d: Deferred<string>;
  settled: boolean;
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
let nextId: number;

beforeEach(() => {
  localStorage.clear();
  setToken("ext-read-owner-A");
  reads = [];
  nextId = 1;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

function Probe({
  tag,
  enabled = true,
  onState,
}: {
  tag: string;
  enabled?: boolean;
  onState: (s: ReturnType<typeof useExternalRead<string>>) => void;
}) {
  const reader = useCallback(
    (signal: AbortSignal) => {
      const d = deferred<string>();
      reads.push({ id: nextId++, tag, signal, d, settled: false });
      return d.promise;
    },
    [tag],
  );
  const state = useExternalRead(enabled ? reader : null);
  onState(state);
  return <div data-value={state.data ?? ""} data-loading={String(state.loading)} />;
}

describe("useExternalRead credential-owner fencing and retry stability", () => {
  it("clears previous account data immediately on credential switch, aborts in-flight reads, and reloads for the new owner", async () => {
    let latest!: ReturnType<typeof useExternalRead<string>>;
    act(() => root.render(<Probe tag="manager-default" onState={(s) => { latest = s; }} />));
    expect(reads).toHaveLength(1);
    const reqA1 = reads[0]!;

    await act(async () => {
      reqA1.settled = true;
      reqA1.d.resolve("Owner-A Secret Directions");
    });
    await flush();
    expect(latest.data).toBe("Owner-A Secret Directions");
    expect(latest.loading).toBe(false);

    // Retry under Owner A so a second Owner A read is in flight, then switch to Owner B.
    act(() => latest.retry());
    expect(reads).toHaveLength(2);
    const reqA2 = reads[1]!;

    await act(async () => {
      setToken("ext-read-owner-B");
    });
    await flush();

    // Owner A data must vanish immediately, reqA2 must abort, and Owner B must start its own read.
    expect(latest.data).toBeUndefined();
    expect(latest.loading).toBe(true);
    expect(reqA2.signal.aborted).toBe(true);
    expect(reads).toHaveLength(3);
    const reqB = reads[2]!;

    // Owner A's stale read resolves late — must NOT leak into Owner B.
    await act(async () => {
      reqA2.settled = true;
      reqA2.d.resolve("Owner-A Late Leak");
    });
    await flush();
    expect(latest.data).toBeUndefined();
    expect(latest.loading).toBe(true);

    // Owner B's read resolves cleanly.
    await act(async () => {
      reqB.settled = true;
      reqB.d.resolve("Owner-B Directions");
    });
    await flush();
    expect(latest.data).toBe("Owner-B Directions");
    expect(latest.loading).toBe(false);
  });

  it("drops a synchronous post-switch settlement before React commits and keeps retry callback stable", async () => {
    let latest!: ReturnType<typeof useExternalRead<string>>;
    const retries: Array<() => void> = [];
    act(() =>
      root.render(
        <Probe
          tag="same"
          onState={(s) => {
            latest = s;
            retries.push(s.retry);
          }}
        />,
      ),
    );
    const req1 = reads[0]!;

    // Switch token synchronously and settle req1 immediately before waiting for re-render.
    setToken("ext-read-owner-B");
    req1.settled = true;
    req1.d.resolve("Owner-A Sync Race");
    await flush();

    expect(latest.data).toBeUndefined();
    expect(reads).toHaveLength(2);
    expect(retries.length).toBeGreaterThanOrEqual(2);
    expect(retries[0]).toBe(retries[1]);
  });

  it("MBT: preserves credential isolation, parameter scoping, and abort safety under seeded interleavings", async () => {
    const cov = {
      ownerSwitchCleared: 0,
      tagSwitchCleared: 0,
      retryIssued: 0,
      staleDropped: 0,
      freshCommitted: 0,
      errorCommitted: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      reads = [];
      nextId = 1;
      let ownerTag: "A" | "B" = "A";
      let ownerSeq = 1;
      let tag = "dir-1";
      let enabled = true;
      let epoch = 1;
      let latest!: ReturnType<typeof useExternalRead<string>>;
      setToken(`mbt-er-A-${ownerSeq}`);

      interface Tracked {
        req: PendingRead;
        owner: "A" | "B";
        tag: string;
        epoch: number;
      }
      const tracked: Tracked[] = [];
      let captured = 0;
      const capture = () => {
        while (captured < reads.length) {
          tracked.push({ req: reads[captured]!, owner: ownerTag, tag, epoch });
          captured += 1;
        }
      };

      act(() => root.render(<Probe tag={tag} enabled={enabled} onState={(s) => { latest = s; }} />));
      capture();

      type Action =
        | { type: "switchOwner" }
        | { type: "switchTag" }
        | { type: "toggleEnabled" }
        | { type: "retry" }
        | { type: "settle"; index: number; ok: boolean };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "useExternalRead.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const pending = tracked.filter((t) => !t.req.settled);
            const choices: Action[] = [
              { type: "switchOwner" },
              { type: "switchTag" },
              { type: "toggleEnabled" },
              { type: "retry" },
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
                setToken(`mbt-er-${ownerTag}-${ownerSeq}`);
              });
              await flush();
              capture();
              cov.ownerSwitchCleared += 1;
            } else if (action.type === "switchTag") {
              tag = tag === "dir-1" ? "dir-2" : "dir-1";
              epoch += 1;
              act(() => root.render(<Probe tag={tag} enabled={enabled} onState={(s) => { latest = s; }} />));
              await flush();
              capture();
              cov.tagSwitchCleared += 1;
            } else if (action.type === "toggleEnabled") {
              enabled = !enabled;
              epoch += 1;
              act(() => root.render(<Probe tag={tag} enabled={enabled} onState={(s) => { latest = s; }} />));
              await flush();
              capture();
            } else if (action.type === "retry") {
              if (enabled) {
                epoch += 1;
                act(() => latest.retry());
                await flush();
                capture();
                cov.retryIssued += 1;
              }
            } else if (action.type === "settle") {
              const pending = tracked.filter((t) => !t.req.settled);
              if (pending.length > 0) {
                const pick = pending[action.index % pending.length]!;
                const isLatest =
                  enabled &&
                  pick.owner === ownerTag &&
                  pick.tag === tag &&
                  pick.epoch === epoch &&
                  !pick.req.signal.aborted;
                await act(async () => {
                  pick.req.settled = true;
                  if (action.ok) {
                    pick.req.d.resolve(`Owner-${pick.owner} Tag-${pick.tag} #${pick.req.id}`);
                  } else {
                    pick.req.d.reject(new Error(`Err-${pick.owner}-${pick.tag}`));
                  }
                });
                await flush();
                if (!isLatest) cov.staleDropped += 1;
                else if (action.ok) cov.freshCommitted += 1;
                else cov.errorCommitted += 1;
              }
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            const otherOwner = ownerTag === "A" ? "B" : "A";
            const otherTag = tag === "dir-1" ? "dir-2" : "dir-1";
            if (!enabled && (latest.data !== undefined || latest.error !== undefined || latest.loading)) {
              violations.push("disabled useExternalRead exposed stale data, error, or loading state");
            }
            if (typeof latest.data === "string") {
              if (latest.data.includes(`Owner-${otherOwner}`)) {
                violations.push(`foreign owner ${otherOwner} data leaked into owner ${ownerTag}: ${latest.data}`);
              }
              if (latest.data.includes(`Tag-${otherTag}`)) {
                violations.push(`stale tag ${otherTag} data leaked into tag ${tag}: ${latest.data}`);
              }
            }
            if (latest.error instanceof Error) {
              if (latest.error.message.includes(`Err-${otherOwner}-`)) {
                violations.push(`foreign owner ${otherOwner} error leaked into owner ${ownerTag}`);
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
    expect(cov.tagSwitchCleared).toBeGreaterThan(0);
    expect(cov.retryIssued).toBeGreaterThan(0);
    expect(cov.staleDropped).toBeGreaterThan(0);
    expect(cov.freshCommitted).toBeGreaterThan(0);
    expect(cov.errorCommitted).toBeGreaterThan(0);
  });
});
