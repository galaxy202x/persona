// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { createPrng } from "../../test/mbt-engine";
import { GatewayQuotas, type GatewayQuota } from "./GatewayQuotas";

interface ApiCall {
  id: number;
  path: string;
  owner: string;
  signal?: AbortSignal;
  settled: boolean;
  resolve: (v: { gateways?: GatewayQuota[] }) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
let nextCallId = 1;

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (path: string, options?: { signal?: AbortSignal }) =>
      new Promise<{ gateways?: GatewayQuota[] }>((resolve, reject) => {
        const entry: ApiCall = {
          id: nextCallId++,
          path,
          owner: actual.credentialOwner(),
          signal: options?.signal,
          settled: false,
          resolve: (v) => {
            entry.settled = true;
            resolve(v);
          },
          reject: (e) => {
            entry.settled = true;
            reject(e);
          },
        };
        calls.push(entry);
      }),
  };
});

const mkGateway = (name: string, ratio = 0.3): GatewayQuota => ({
  launchers: [{ name: `${name}-launcher`, display_name: `${name} Launcher` }],
  checked_at: "2026-12-28T12:00:00Z",
  quota: {
    gateway: name.toLowerCase(),
    gateway_name: name,
    budget: [{ label: "Today", used_ratio: ratio, unit: "percent" }],
  },
});

let host: HTMLDivElement;
let root: Root;
let visibility: DocumentVisibilityState = "visible";

function setVisibility(next: DocumentVisibilityState) {
  visibility = next;
  document.dispatchEvent(new Event("visibilitychange"));
}

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  nextCallId = 1;
  visibility = "visible";
  Object.defineProperty(document, "visibilityState", {
    configurable: true,
    get: () => visibility,
  });
  setToken("gw-quotas-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("GatewayQuotas fencing", () => {
  it("resets list and 404 latch on credentialOwner switch, aborts in-flight GET, and drops stale owner responses", async () => {
    await act(async () => setToken("gw-owner-a"));
    const ownerA = credentialOwner();

    await act(async () => root.render(<GatewayQuotas />));
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({ path: "/launchers/quotas", owner: ownerA });
    expect(calls[0].signal).toBeInstanceOf(AbortSignal);
    expect(calls[0].signal?.aborted).toBe(false);

    // Hub A lacks the route (404 -> latches gone for Hub A).
    await act(async () => calls[0].reject(new ApiError(404, "not found", {})));
    expect(host.querySelector("[data-gateway-quotas]")).toBeNull();

    // Switching to Owner B MUST clear the 404 latch and immediately query Hub B.
    await act(async () => setPairedToken("gw-owner-b"));
    const ownerB = credentialOwner();
    expect(ownerB).not.toBe(ownerA);
    expect(calls).toHaveLength(2);
    expect(calls[1]).toMatchObject({ path: "/launchers/quotas", owner: ownerB });

    await act(async () => calls[1].resolve({ gateways: [mkGateway("OwnerBGateway")] }));
    expect(host.textContent).toContain("OwnerBGateway");

    // Start a refresh on Owner B via visibility cycle, then switch to Owner C before it resolves.
    await act(async () => {
      setVisibility("hidden");
      setVisibility("visible");
    });
    const ownerBRefresh = calls[2];
    expect(ownerBRefresh.owner).toBe(ownerB);

    await act(async () => setPairedToken("gw-owner-c"));
    const ownerC = credentialOwner();
    expect(ownerBRefresh.signal?.aborted).toBe(true);
    // Owner B's cards must disappear synchronously on switch to Owner C.
    expect(host.querySelector("[data-gateway-quotas]")).toBeNull();
    expect(calls[3]).toMatchObject({ path: "/launchers/quotas", owner: ownerC });

    // Late settlement from Owner B must not overwrite Owner C.
    await act(async () => ownerBRefresh.resolve({ gateways: [mkGateway("OwnerBStale")] }));
    expect(host.textContent).not.toContain("OwnerBStale");

    // Unmount aborts Owner C's in-flight GET.
    await act(async () => root.unmount());
    expect(calls[3].signal?.aborted).toBe(true);
  });

  it("aborts superseded polls on visibility return and prevents out-of-order stale poll overwrites", async () => {
    await act(async () => setToken("gw-poll-order"));
    await act(async () => root.render(<GatewayQuotas />));
    const poll1 = calls[0];
    expect(poll1.signal?.aborted).toBe(false);

    // Tab hides and becomes visible again while poll1 is still in flight -> poll1 aborted, poll2 starts.
    await act(async () => {
      setVisibility("hidden");
      setVisibility("visible");
    });
    expect(poll1.signal?.aborted).toBe(true);
    expect(calls).toHaveLength(2);
    const poll2 = calls[1];

    // poll2 resolves first with fresh data; poll1 resolves late with stale data -> fresh data must win!
    await act(async () => poll2.resolve({ gateways: [mkGateway("FreshGW")] }));
    expect(host.textContent).toContain("FreshGW");

    await act(async () => poll1.resolve({ gateways: [mkGateway("StaleGW")] }));
    expect(host.textContent).toContain("FreshGW");
    expect(host.textContent).not.toContain("StaleGW");
  });

  it("bounded seeded interleaving property holds across owner switches, visibility polls, 404 latches, and unmount", async () => {
    const seeds = [43, 73, 109, 139, 173];
    const tokens = ["tok-a", "tok-b"] as const;
    const hits = {
      ownerSwitch: 0,
      visibilityPoll: 0,
      staleGetAborted: 0,
      liveResolve: 0,
      live404Latch: 0,
      post404OwnerRecovery: 0,
      unmountAbort: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      nextCallId = 1;
      visibility = "visible";

      await act(async () => setPairedToken(`gw-init-s${seed}`));
      let curOwner = credentialOwner();
      let mounted = true;
      let ownerEpoch = 1;
      let activeGetId: number | null = null;
      const model: {
        gateway: string | null;
        gone: boolean;
      } = { gateway: null, gone: false };

      interface Tracked {
        call: ApiCall;
        ownerEpoch: number;
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = () => {
        for (const c of calls) {
          if (!tracked.has(c.id)) {
            tracked.set(c.id, { call: c, ownerEpoch });
            activeGetId = c.id;
          }
        }
      };

      await act(async () => root.render(<GatewayQuotas />));
      syncNewCalls();

      const assertInvariants = () => {
        for (const req of tracked.values()) {
          if (!req.call.settled && (!mounted || req.ownerEpoch !== ownerEpoch || req.call.id !== activeGetId)) {
            expect(req.call.signal?.aborted).toBe(true);
          }
        }
        const liveGets = [...tracked.values()].filter(
          (r) => !r.call.settled && mounted && r.ownerEpoch === ownerEpoch && r.call.id === activeGetId,
        );
        expect(liveGets.length).toBeLessThanOrEqual(1);

        if (!mounted) return;
        const text = host.textContent ?? "";
        for (const req of tracked.values()) {
          if (req.call.owner !== curOwner) {
            expect(text).not.toContain(`GW-${req.call.owner}-${req.call.id}`);
          }
        }
        if (model.gateway === null) {
          expect(host.querySelector("[data-gateway-quotas]")).toBeNull();
        } else {
          expect(text).toContain(model.gateway);
        }
      };

      for (let step = 0; step < 36; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveGet = pending.find((r) => mounted && r.ownerEpoch === ownerEpoch && r.call.id === activeGetId);
        const staleReqs = pending.filter((r) => r !== liveGet);
        const action = rng.int(100);

        if (!mounted) {
          if (staleReqs.length > 0 && action < 55) {
            const req = rng.pick(staleReqs);
            expect(req.call.signal?.aborted).toBe(true);
            hits.staleGetAborted++;
            await act(async () => {
              if (rng.bool(0.5)) req.call.resolve({ gateways: [mkGateway(`GW-${req.call.owner}-${req.call.id}`)] });
              else req.call.reject(new ApiError(404, "not found", {}));
            });
          } else {
            mounted = true;
            ownerEpoch++;
            activeGetId = null;
            model.gateway = null;
            model.gone = false;
            visibility = "visible";
            root = createRoot(host);
            await act(async () => root.render(<GatewayQuotas />));
            syncNewCalls();
          }
          continue;
        }

        if (action < 30 && liveGet) {
          const outcome = rng.int(10);
          if (outcome < 6) {
            const gw = `GW-${liveGet.call.owner}-${liveGet.call.id}`;
            model.gateway = gw;
            hits.liveResolve++;
            await act(async () => liveGet.call.resolve({ gateways: [mkGateway(gw)] }));
          } else if (outcome < 8) {
            model.gateway = null;
            model.gone = true;
            hits.live404Latch++;
            await act(async () => liveGet.call.reject(new ApiError(404, "not found", {})));
          } else {
            // Transient 500 keeps previous list and does NOT latch 404.
            await act(async () => liveGet.call.reject(new ApiError(500, "boom", {})));
          }
        } else if (action < 48 && staleReqs.length > 0) {
          const req = rng.pick(staleReqs);
          expect(req.call.signal?.aborted).toBe(true);
          hits.staleGetAborted++;
          await act(async () => {
            if (rng.bool(0.5)) req.call.resolve({ gateways: [mkGateway(`GW-${req.call.owner}-${req.call.id}`)] });
            else req.call.reject(new ApiError(404, "not found", {}));
          });
        } else if (action < 68) {
          const before = calls.length;
          await act(async () => {
            setVisibility("hidden");
            setVisibility("visible");
          });
          if (model.gone) {
            expect(calls.length).toBe(before);
          } else {
            expect(calls.length).toBe(before + 1);
            hits.visibilityPoll++;
            syncNewCalls();
          }
        } else if (action < 86) {
          const wasGone = model.gone;
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          ownerEpoch++;
          activeGetId = null;
          model.gateway = null;
          model.gone = false;
          hits.ownerSwitch++;
          if (wasGone) hits.post404OwnerRecovery++;
          syncNewCalls();
        } else {
          if (liveGet) hits.unmountAbort++;
          mounted = false;
          ownerEpoch++;
          activeGetId = null;
          await act(async () => root.unmount());
        }
      }

      assertInvariants();
      if (mounted) {
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.ownerSwitch).toBeGreaterThan(0);
    expect(hits.visibilityPoll).toBeGreaterThan(0);
    expect(hits.staleGetAborted).toBeGreaterThan(0);
    expect(hits.liveResolve).toBeGreaterThan(0);
    expect(hits.live404Latch).toBeGreaterThan(0);
    expect(hits.post404OwnerRecovery).toBeGreaterThan(0);
    expect(hits.unmountAbort).toBeGreaterThan(0);
  });
});
