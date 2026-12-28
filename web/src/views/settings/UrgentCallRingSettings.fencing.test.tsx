// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { createPrng } from "../../test/mbt-engine";
import { UrgentCallRingSettings } from "./UrgentCallRingSettings";

type UrgentPayload = Record<string, unknown> & { ring_computers?: boolean };

interface ApiCall {
  id: number;
  method: "GET" | "PUT";
  owner: string;
  json?: UrgentPayload;
  signal?: AbortSignal;
  settled: boolean;
  resolve: (v: unknown) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
let nextCallId = 1;

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (_path: string, options?: { method?: string; json?: UrgentPayload; signal?: AbortSignal }) =>
      new Promise((resolve, reject) => {
        const entry: ApiCall = {
          id: nextCallId++,
          method: options?.method === "PUT" ? "PUT" : "GET",
          owner: actual.credentialOwner(),
          json: options?.json,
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

let host: HTMLDivElement;
let root: Root;

const getSwitch = () => host.querySelector<HTMLButtonElement>('[role="switch"]');

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  nextCallId = 1;
  setToken("urgent-call-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("UrgentCallRingSettings fencing", () => {
  it("reloads on credentialOwner switch, prevents cross-owner whole-blob PUTs, and drops stale PUT settlements", async () => {
    await act(async () => setToken("urgent-owner-a"));
    const ownerA = credentialOwner();

    await act(async () => root.render(<UrgentCallRingSettings />));
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({ method: "GET", owner: ownerA });
    expect(calls[0].signal).toBeInstanceOf(AbortSignal);
    expect(calls[0].signal?.aborted).toBe(false);

    // Owner A hub has ring_computers: true and owner-A-specific fields.
    await act(async () =>
      calls[0].resolve({ settings: { tag: "owner-a", daily_cap: 7, ring_computers: true }, can_write: true }),
    );
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("true");

    // Start a PUT under Owner A.
    await act(async () => getSwitch()!.click());
    const putA = calls[1];
    expect(putA).toMatchObject({
      method: "PUT",
      owner: ownerA,
      json: { tag: "owner-a", daily_cap: 7, ring_computers: false },
    });
    expect(getSwitch()?.disabled).toBe(true);

    // Switch credentialOwner to Owner B while Owner A's PUT is in flight.
    await act(async () => setPairedToken("urgent-owner-b"));
    const ownerB = credentialOwner();
    expect(ownerB).not.toBe(ownerA);
    // Switch must disappear synchronously while Owner B loads.
    expect(getSwitch()).toBeNull();
    expect(calls).toHaveLength(3);
    expect(calls[2]).toMatchObject({ method: "GET", owner: ownerB });

    // Owner A's late PUT resolution must NOT resurrect the switch under Owner B.
    await act(async () => putA.resolve({ settings: { tag: "owner-a", daily_cap: 7, ring_computers: false } }));
    expect(getSwitch()).toBeNull();

    // Owner B resolves with its own settings blob and is NOT locked by Owner A's PUT.
    await act(async () =>
      calls[2].resolve({ settings: { tag: "owner-b", daily_cap: 2, ring_computers: false }, can_write: true }),
    );
    expect(getSwitch()?.getAttribute("aria-checked")).toBe("false");
    expect(getSwitch()?.disabled).toBe(false);

    // Flipping under Owner B must send ONLY Owner B's settings blob (never Owner A's).
    await act(async () => getSwitch()!.click());
    expect(calls[3]).toMatchObject({
      method: "PUT",
      owner: ownerB,
      json: { tag: "owner-b", daily_cap: 2, ring_computers: true },
    });
  });

  it("aborts in-flight GET on owner switch and unmount, and recovers when switching away from an unsupported hub", async () => {
    await act(async () => setToken("urgent-abort-a"));
    await act(async () => root.render(<UrgentCallRingSettings />));
    const getA = calls[0];
    expect(getA.signal?.aborted).toBe(false);
    // Hub A does not support ring_computers -> hidden.
    await act(async () => getA.resolve({ settings: { enabled: true }, can_write: true }));
    expect(getSwitch()).toBeNull();

    // Switch to Hub B -> must query Hub B and abort on next switch/unmount.
    await act(async () => setPairedToken("urgent-abort-b"));
    const getB = calls[1];
    expect(getB.signal?.aborted).toBe(false);

    await act(async () => setPairedToken("urgent-abort-c"));
    expect(getB.signal?.aborted).toBe(true);
    const getC = calls[2];
    expect(getC.signal?.aborted).toBe(false);

    await act(async () => root.unmount());
    expect(getC.signal?.aborted).toBe(true);
  });

  it("bounded seeded interleaving property holds across owner switches, double-clicks, and unmount", async () => {
    const seeds = [59, 89, 131, 163, 197];
    const tokens = ["tok-a", "tok-b"] as const;
    const hits = {
      ownerSwitch: 0,
      staleGetAborted: 0,
      stalePutDropped: 0,
      livePutSucceeded: 0,
      livePutFailed: 0,
      doubleClickBlocked: 0,
      unmountDrop: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      nextCallId = 1;

      await act(async () => setPairedToken(`uc-init-s${seed}`));
      let curOwner = credentialOwner();
      let mounted = true;
      let ownerEpoch = 1;
      let activeGetId: number | null = null;
      const model: {
        ring: boolean | null;
        tag: string | null;
        busy: boolean;
      } = { ring: null, tag: null, busy: false };

      interface Tracked {
        call: ApiCall;
        ownerEpoch: number;
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = () => {
        for (const c of calls) {
          if (!tracked.has(c.id)) {
            tracked.set(c.id, { call: c, ownerEpoch });
            if (c.method === "GET") activeGetId = c.id;
          }
        }
      };
      const startNewOwner = () => {
        ownerEpoch++;
        activeGetId = null;
        model.ring = null;
        model.tag = null;
        model.busy = false;
      };

      await act(async () => root.render(<UrgentCallRingSettings />));
      syncNewCalls();

      const assertInvariants = () => {
        for (const req of tracked.values()) {
          if (req.call.method === "GET" && (!mounted || req.ownerEpoch !== ownerEpoch || req.call.id !== activeGetId)) {
            expect(req.call.signal?.aborted).toBe(true);
          }
        }
        const livePuts = [...tracked.values()].filter(
          (r) => !r.call.settled && r.call.method === "PUT" && mounted && r.ownerEpoch === ownerEpoch,
        );
        expect(livePuts.length).toBeLessThanOrEqual(1);
        for (const req of livePuts) {
          expect(req.call.owner).toBe(curOwner);
          expect(req.call.json?.tag).toBe(model.tag);
        }

        if (!mounted) return;
        const sw = getSwitch();
        if (model.ring === null) {
          expect(sw).toBeNull();
        } else {
          expect(sw).not.toBeNull();
          expect(sw!.getAttribute("aria-checked")).toBe(String(model.ring));
          expect(sw!.disabled).toBe(model.busy);
        }
      };

      for (let step = 0; step < 38; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveGet = pending.find((r) => r.call.method === "GET" && mounted && r.ownerEpoch === ownerEpoch);
        const livePut = pending.find((r) => r.call.method === "PUT" && mounted && r.ownerEpoch === ownerEpoch);
        const staleReqs = pending.filter((r) => r !== liveGet && r !== livePut);
        const action = rng.int(100);

        if (!mounted) {
          if (staleReqs.length > 0 && action < 55) {
            const req = rng.pick(staleReqs);
            if (req.call.method === "GET") {
              expect(req.call.signal?.aborted).toBe(true);
              hits.staleGetAborted++;
            } else {
              hits.stalePutDropped++;
            }
            hits.unmountDrop++;
            await act(async () => {
              if (rng.bool(0.5)) req.call.resolve({ settings: { tag: `stale-${req.call.owner}`, ring_computers: true }, can_write: true });
              else req.call.reject(new Error(`stale-${req.call.id}`));
            });
          } else {
            mounted = true;
            startNewOwner();
            root = createRoot(host);
            await act(async () => root.render(<UrgentCallRingSettings />));
            syncNewCalls();
          }
          continue;
        }

        if (action < 24 && liveGet) {
          if (rng.bool(0.8)) {
            const ring = rng.bool(0.5);
            const tag = `tag-${liveGet.call.owner}-${liveGet.call.id}`;
            model.ring = ring;
            model.tag = tag;
            await act(async () => liveGet.call.resolve({ settings: { tag, ring_computers: ring }, can_write: true }));
          } else {
            model.ring = null;
            model.tag = null;
            await act(async () => liveGet.call.reject(new Error(`get-err-${liveGet.call.id}`)));
          }
        } else if (action < 52 && livePut) {
          if (rng.bool(0.55)) {
            const nextRing = livePut.call.json?.ring_computers ?? false;
            model.ring = nextRing;
            model.busy = false;
            hits.livePutSucceeded++;
            await act(async () => livePut.call.resolve({ settings: { tag: model.tag, ring_computers: nextRing } }));
          } else {
            model.busy = false;
            hits.livePutFailed++;
            await act(async () => livePut.call.reject(new Error(`put-err-${livePut.call.id}`)));
          }
        } else if (action < 62 && staleReqs.length > 0) {
          const req = rng.pick(staleReqs);
          if (req.call.method === "GET") {
            expect(req.call.signal?.aborted).toBe(true);
            hits.staleGetAborted++;
          } else {
            hits.stalePutDropped++;
          }
          await act(async () => {
            if (rng.bool(0.5)) req.call.resolve({ settings: { tag: `stale-${req.call.owner}`, ring_computers: true }, can_write: true });
            else req.call.reject(new Error(`stale-${req.call.id}`));
          });
        } else if (action < 78 && model.ring !== null && !model.busy) {
          const sw = getSwitch()!;
          const before = calls.length;
          const doDouble = rng.bool(0.45);
          model.busy = true;
          await act(async () => {
            sw.click();
            if (doDouble) sw.click();
          });
          expect(calls.length - before).toBe(1);
          if (doDouble) hits.doubleClickBlocked++;
          syncNewCalls();
        } else if (action >= 78 && action < 90) {
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          hits.ownerSwitch++;
          startNewOwner();
          syncNewCalls();
        } else if (action >= 90) {
          mounted = false;
          startNewOwner();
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
    expect(hits.staleGetAborted).toBeGreaterThan(0);
    expect(hits.stalePutDropped).toBeGreaterThan(0);
    expect(hits.livePutSucceeded).toBeGreaterThan(0);
    expect(hits.livePutFailed).toBeGreaterThan(0);
    expect(hits.doubleClickBlocked).toBeGreaterThan(0);
    expect(hits.unmountDrop).toBeGreaterThan(0);
  });
});
