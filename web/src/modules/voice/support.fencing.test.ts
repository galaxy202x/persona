// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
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

import { setToken } from "../../lib/api";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { getState, reset } from "../../lib/store";
import { helloAddresses, refreshVoice, resetVoiceProbe, useVoiceProbe, type VoiceProbe } from "./support";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface PendingFetch {
  id: number;
  kind: "extensions" | "info";
  url: string;
  signal: AbortSignal | undefined;
  d: Deferred<Response>;
  settled: boolean;
}

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

async function flush(): Promise<void> {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

const fireHubEvent = (type: string, msg: Record<string, unknown>) => {
  for (const fn of hubEvents.listeners.get(type) ?? []) fn(msg);
};

let fetches: PendingFetch[];
let nextFetchId: number;
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  reset();
  resetManagerChoice();
  resetVoiceProbe();
  setToken("voice-owner-A");
  Object.assign(getState(), { features: ["extensions"] });
  fetches = [];
  nextFetchId = 1;
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (!url.includes("/extensions") && !url.includes("/plugins")) {
        return Promise.resolve(json({}));
      }
      const kind: PendingFetch["kind"] = url.includes("/info") ? "info" : "extensions";
      const d = deferred<Response>();
      fetches.push({ id: nextFetchId++, kind, url, signal: init?.signal ?? undefined, d, settled: false });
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
  resetVoiceProbe();
  resetManagerChoice();
  reset();
  localStorage.clear();
});

describe("voice support probe fencing", () => {
  it("clears probe and hello addresses on credential switch, aborts in-flight fetch, and skips stale /info", async () => {
    let latest: VoiceProbe = {};
    function ProbeView() {
      latest = useVoiceProbe();
      return null;
    }

    fireHubEvent("hello", { public_url: "https://owner-a.example", endpoints: ["https://owner-a.example"] });
    expect(helloAddresses().public_url).toBe("https://owner-a.example");

    await act(async () => root.render(createElement(ProbeView)));
    expect(fetches).toHaveLength(1);
    const extA1 = fetches[0]!;
    await act(async () => {
      extA1.settled = true;
      extA1.d.resolve(json({ extensions: [{ id: "voice-a", name: "Voice A", kind: "voice", status: "running" }] }));
    });
    await flush();
    expect(fetches).toHaveLength(2);
    const infoA1 = fetches[1]!;
    await act(async () => {
      infoA1.settled = true;
      infoA1.d.resolve(json({ protocol: 2, features: ["target"] }));
    });
    await flush();
    expect(latest.extensions?.[0]?.id).toBe("voice-a");
    expect(latest.info?.kind).toBe("info");

    // Start a fresh Owner A probe via hello, then switch credential owner before extA2 resolves.
    act(() => fireHubEvent("hello", { public_url: "https://owner-a-2.example" }));
    expect(fetches).toHaveLength(3);
    const extA2 = fetches[2]!;

    await act(async () => {
      setToken("voice-owner-B");
    });
    await flush();

    // Owner A's cached probe and hello addresses must clear immediately, extA2 must abort, and Owner B probes immediately.
    expect(latest.extensions).toBeUndefined();
    expect(latest.info).toBeUndefined();
    expect(helloAddresses()).toEqual({});
    expect(extA2.signal?.aborted).toBe(true);
    expect(fetches).toHaveLength(4);
    const extB = fetches[3]!;

    // Resolving Owner A's stale extA2 must NOT fire a stale /extensions/voice-a-stale/info request.
    await act(async () => {
      extA2.settled = true;
      extA2.d.resolve(json({ extensions: [{ id: "voice-a-stale", name: "Stale A", kind: "voice", status: "running" }] }));
    });
    await flush();
    expect(fetches.some((f) => f.url.includes("voice-a-stale"))).toBe(false);
    expect(latest.extensions).toBeUndefined();

    // Owner B's probe settles cleanly.
    await act(async () => {
      extB.settled = true;
      extB.d.resolve(json({ extensions: [{ id: "voice-b", name: "Voice B", kind: "voice", status: "running" }] }));
    });
    await flush();
    const infoB = fetches.find((f) => f.url.includes("/voice-b/info"))!;
    expect(infoB).toBeDefined();
    await act(async () => {
      infoB.settled = true;
      infoB.d.resolve(json({ protocol: 2, features: ["target"] }));
    });
    await flush();
    expect(latest.extensions?.[0]?.id).toBe("voice-b");
    expect(latest.info?.kind).toBe("info");
  });

  it("aborts a hung probe immediately on hello reconnect and does not block the new generation", async () => {
    let latest: VoiceProbe = {};
    function ProbeView() {
      latest = useVoiceProbe();
      return null;
    }

    await act(async () => root.render(createElement(ProbeView)));
    expect(fetches).toHaveLength(1);
    const hungExt = fetches[0]!;

    // Reconnect hello arrives while hungExt is still pending (never resolved yet).
    await act(async () => {
      fireHubEvent("hello", { public_url: "https://reconnected.example" });
    });
    await flush();

    // The hung probe must be aborted and a new generation probe must start immediately without waiting for hungExt.
    expect(hungExt.signal?.aborted).toBe(true);
    expect(fetches).toHaveLength(2);
    const freshExt = fetches[1]!;

    await act(async () => {
      freshExt.settled = true;
      freshExt.d.resolve(json({ extensions: [{ id: "voice-fresh", name: "Fresh Voice", kind: "voice", status: "running" }] }));
    });
    await flush();
    const freshInfo = fetches.find((f) => f.url.includes("/voice-fresh/info"))!;
    expect(freshInfo).toBeDefined();
    await act(async () => {
      freshInfo.settled = true;
      freshInfo.d.resolve(json({ protocol: 2, features: ["target"] }));
    });
    await flush();
    expect(latest.extensions?.[0]?.id).toBe("voice-fresh");

    // Late resolution of hungExt must neither trigger /info nor overwrite voice-fresh.
    await act(async () => {
      hungExt.settled = true;
      hungExt.d.resolve(json({ extensions: [{ id: "voice-hung", name: "Hung Voice", kind: "voice", status: "running" }] }));
    });
    await flush();
    expect(fetches.some((f) => f.url.includes("voice-hung"))).toBe(false);
    expect(latest.extensions?.[0]?.id).toBe("voice-fresh");
  });

  it("does not allow a superseded probe's finally block to unlock an active newer probe after resetVoiceProbe()", async () => {
    const p1 = refreshVoice();
    expect(fetches).toHaveLength(1);
    const oldExt = fetches[0]!;

    resetVoiceProbe();
    const p2 = refreshVoice();
    expect(fetches).toHaveLength(2);
    const curExt = fetches[1]!;

    // Old probe settles while curExt is still in flight.
    oldExt.settled = true;
    oldExt.d.reject(new Error("aborted"));
    await p1;

    // A duplicate refreshVoice() call while curExt is still active must remain single-flight.
    const p3 = refreshVoice();
    expect(fetches).toHaveLength(2);

    curExt.settled = true;
    curExt.d.resolve(json({ extensions: [] }));
    await Promise.all([p2, p3]);
  });

  it("MBT: preserves credential isolation, generation fencing, and single-flight probing under seeded interleavings", async () => {
    const cov = {
      ownerSwitchCleared: 0,
      staleDropped: 0,
      supersededHelloReprobed: 0,
      managerChanged: 0,
      freshProbeCommitted: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      resetVoiceProbe();
      resetManagerChoice();
      fetches = [];
      nextFetchId = 1;
      let ownerTag: "A" | "B" = "A";
      let ownerSeq = 1;
      let gen = 1;
      let latest: VoiceProbe = {};
      setToken(`mbt-voice-A-${ownerSeq}`);

      function ProbeView() {
        latest = useVoiceProbe();
        return null;
      }

      interface Tracked {
        req: PendingFetch;
        owner: "A" | "B";
        gen: number;
      }
      const tracked: Tracked[] = [];
      let captured = 0;
      const capture = () => {
        while (captured < fetches.length) {
          tracked.push({ req: fetches[captured]!, owner: ownerTag, gen });
          captured += 1;
        }
      };

      await act(async () => root.render(createElement(ProbeView)));
      capture();

      type Action =
        | { type: "switchOwner" }
        | { type: "hubHello" }
        | { type: "changeManager" }
        | { type: "settleLatest" }
        | { type: "settle"; index: number; ok: boolean };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "voice.support.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const pending = tracked.filter((t) => !t.req.settled);
            const hasLatest = pending.some(
              (t) => t.owner === ownerTag && t.gen === gen && !t.req.signal?.aborted,
            );
            const choices: Action[] = [
              { type: "switchOwner" },
              { type: "hubHello" },
              { type: "changeManager" },
            ];
            if (hasLatest) {
              choices.push({ type: "settleLatest" }, { type: "settleLatest" });
            }
            if (pending.length > 0) {
              const idx = rng.int(pending.length);
              choices.push(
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
              gen += 1;
              await act(async () => {
                setToken(`mbt-voice-${ownerTag}-${ownerSeq}`);
              });
              await flush();
              capture();
              cov.ownerSwitchCleared += 1;
            } else if (action.type === "hubHello") {
              const hadPending = tracked.some((t) => !t.req.settled && t.gen === gen);
              gen += 1;
              await act(async () => {
                fireHubEvent("hello", { public_url: `https://owner-${ownerTag}-${gen}.example` });
              });
              await flush();
              capture();
              if (hadPending) cov.supersededHelloReprobed += 1;
            } else if (action.type === "changeManager") {
              gen += 1;
              await act(async () => {
                setRosterDefault(`mgr-${gen}`);
              });
              await flush();
              capture();
              cov.managerChanged += 1;
            } else if (action.type === "settleLatest" || action.type === "settle") {
              const pending = tracked.filter((t) => !t.req.settled);
              const pick =
                action.type === "settleLatest"
                  ? pending.find((t) => t.owner === ownerTag && t.gen === gen && !t.req.signal?.aborted)
                  : pending.length > 0
                    ? pending[action.index % pending.length]
                    : undefined;
              const ok = action.type === "settleLatest" ? true : action.ok;
              if (pick) {
                const isLatest = pick.owner === ownerTag && pick.gen === gen && !pick.req.signal?.aborted;
                await act(async () => {
                  pick.req.settled = true;
                  if (pick.req.kind === "extensions") {
                    if (ok) {
                      pick.req.d.resolve(
                        json({
                          extensions: [
                            {
                              id: `voice-${pick.owner.toLowerCase()}-${pick.req.id}`,
                              name: `Owner-${pick.owner}`,
                              kind: "voice",
                              status: "running",
                            },
                          ],
                        }),
                      );
                    } else {
                      pick.req.d.resolve(json({ error: "ext err" }, 500));
                    }
                  } else {
                    if (ok) {
                      pick.req.d.resolve(json({ protocol: 2, features: ["target"] }));
                    } else {
                      pick.req.d.resolve(json({ error: "info err" }, 500));
                    }
                  }
                });
                await flush();
                capture();
                if (!isLatest) {
                  cov.staleDropped += 1;
                } else if (pick.req.kind === "info" && ok) {
                  cov.freshProbeCommitted += 1;
                }
              }
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            const other = ownerTag === "A" ? "B" : "A";
            const extId = latest.extensions?.[0]?.id ?? "";
            if (extId.includes(`voice-${other.toLowerCase()}-`)) {
              violations.push(`foreign owner ${other} voice extension ${extId} leaked into active owner ${ownerTag}`);
            }
            const activeExtReqs = tracked.filter(
              (t) => t.req.kind === "extensions" && !t.req.settled && t.owner === ownerTag && t.gen === gen,
            );
            if (activeExtReqs.length > 1) {
              violations.push(
                `multiple concurrent extension probes (${activeExtReqs.length}: ${activeExtReqs.map((x) => `${x.req.id}:${x.req.url}:aborted=${x.req.signal?.aborted}`).join(",")}) active for owner ${ownerTag} gen ${gen}`,
              );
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
    expect(cov.staleDropped).toBeGreaterThan(0);
    expect(cov.supersededHelloReprobed).toBeGreaterThan(0);
    expect(cov.managerChanged).toBeGreaterThan(0);
    expect(cov.freshProbeCommitted).toBeGreaterThan(0);
  });
});
