// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { BotmuxSwitch } from "./BotmuxSwitch";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { createPrng } from "../../test/mbt-engine";

interface ApiCall {
  id: number;
  path: string;
  method: "GET" | "PUT";
  machine: string;
  owner: string;
  json?: { on: boolean };
  signal?: AbortSignal;
  settled: boolean;
  resolve: (v: { on: boolean }) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
const toasts: { text: string; tone?: string }[] = [];
let nextCallId = 1;

function parseMachine(path: string): string {
  const match = /^\/machines\/([^/]+)\/botmux$/.exec(path);
  return match ? decodeURIComponent(match[1]) : "";
}

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (path: string, options?: { method?: string; json?: { on: boolean }; signal?: AbortSignal }) =>
      new Promise<{ on: boolean }>((resolve, reject) => {
        const entry: ApiCall = {
          id: nextCallId++,
          path,
          method: options?.method === "PUT" ? "PUT" : "GET",
          machine: parseMachine(path),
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

vi.mock("../../ui/atoms", async (orig) => {
  const actual = await orig<typeof import("../../ui/atoms")>();
  return {
    ...actual,
    toast: (text: string, tone?: string) => {
      toasts.push({ text, tone });
    },
  };
});

let host: HTMLDivElement;
let root: Root;

const sw = () => host.querySelector<HTMLButtonElement>('button[data-testid="botmux-switch"][role="switch"]');

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  toasts.length = 0;
  nextCallId = 1;
  setToken("botmux-owner-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("BotmuxSwitch fencing", () => {
  it("reloads on credentialOwner switch with the same machineID, aborts prior GET, and drops stale PUT success/error", async () => {
    await act(async () => setToken("botmux-owner-a"));
    const ownerA = credentialOwner();

    await act(async () => root.render(<BotmuxSwitch machineID="mac" />));
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({ method: "GET", machine: "mac", owner: ownerA });
    expect(calls[0].signal).toBeInstanceOf(AbortSignal);
    expect(calls[0].signal?.aborted).toBe(false);

    await act(async () => calls[0].resolve({ on: true }));
    expect(sw()?.getAttribute("aria-checked")).toBe("true");

    // Start a PUT under Owner A, then switch credentialOwner on the same machineID.
    await act(async () => sw()!.click());
    expect(calls).toHaveLength(2);
    expect(calls[1]).toMatchObject({ method: "PUT", machine: "mac", owner: ownerA, json: { on: false } });
    expect(sw()?.disabled).toBe(true);

    await act(async () => setPairedToken("botmux-owner-b"));
    const ownerB = credentialOwner();
    expect(ownerB).not.toBe(ownerA);
    // Old switch must disappear synchronously while Owner B loads.
    expect(sw()).toBeNull();
    expect(calls).toHaveLength(3);
    expect(calls[2]).toMatchObject({ method: "GET", machine: "mac", owner: ownerB });

    // Owner A's late PUT failure must not resurrect the switch or fire a toast in Owner B.
    await act(async () => calls[1].reject(new Error("owner-a-put-failed")));
    expect(sw()).toBeNull();
    expect(toasts).toHaveLength(0);

    // Owner B resolves with on: true and must be interactive (not locked by Owner A's PUT).
    await act(async () => calls[2].resolve({ on: true }));
    expect(sw()?.getAttribute("aria-checked")).toBe("true");
    expect(sw()?.disabled).toBe(false);
  });

  it("blocks same-tick double-clicks and fences PUT responses across machineID switch and unmount", async () => {
    await act(async () => setToken("botmux-owner-x"));
    await act(async () => root.render(<BotmuxSwitch machineID="mac-a" />));
    await act(async () => calls[0].resolve({ on: true }));

    // Rapid same-tick double-click must only dispatch one PUT.
    await act(async () => {
      sw()!.click();
      sw()!.click();
    });
    expect(calls.filter((c) => c.method === "PUT")).toHaveLength(1);
    const putA = calls[1];

    // Switch machineID while PUT for mac-a is in flight.
    await act(async () => root.render(<BotmuxSwitch machineID="mac-b" />));
    expect(sw()).toBeNull();
    const getB = calls[2];
    expect(getB).toMatchObject({ method: "GET", machine: "mac-b" });

    // Resolving mac-a's PUT must not overwrite mac-b's loading state.
    await act(async () => putA.resolve({ on: false }));
    expect(sw()).toBeNull();

    await act(async () => getB.resolve({ on: false }));
    expect(sw()?.getAttribute("aria-checked")).toBe("false");
    expect(sw()?.disabled).toBe(false);

    // Start a PUT on mac-b, unmount before it fails, and verify no toast leaks post-unmount.
    await act(async () => sw()!.click());
    const putB = calls[3];
    expect(putB).toMatchObject({ method: "PUT", machine: "mac-b", json: { on: true } });
    await act(async () => root.unmount());
    await act(async () => putB.reject(new Error("after-unmount")));
    expect(toasts).toHaveLength(0);
  });

  it("aborts in-flight GET on machineID switch and unmount", async () => {
    await act(async () => setToken("botmux-owner-abort"));
    await act(async () => root.render(<BotmuxSwitch machineID="mac-1" />));
    const firstGet = calls[0];
    expect(firstGet.signal?.aborted).toBe(false);

    await act(async () => root.render(<BotmuxSwitch machineID="mac-2" />));
    expect(firstGet.signal?.aborted).toBe(true);
    const secondGet = calls[1];
    expect(secondGet.signal?.aborted).toBe(false);

    await act(async () => root.unmount());
    expect(secondGet.signal?.aborted).toBe(true);
  });

  it("bounded seeded interleaving property holds across owner/machine switches, double-clicks, and unmount", async () => {
    const seeds = [11, 29, 47, 73, 101];
    const machines = ["mac-a", "mac-b"] as const;
    const tokens = ["tok-a", "tok-b"] as const;
    const hits = {
      ownerSwitchSameMachine: 0,
      machineSwitch: 0,
      staleGetAborted: 0,
      stalePutDropped: 0,
      livePutSucceeded: 0,
      livePutRollback: 0,
      doubleClickBlocked: 0,
      unmountDrop: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      toasts.length = 0;
      nextCallId = 1;

      await act(async () => setPairedToken(`init-s${seed}`));
      let curOwner = credentialOwner();
      let curMachine: string = machines[0];
      let mounted = true;
      let viewEpoch = 1;
      let activeGetId: number | null = null;
      let expectedOn: boolean | null = null;
      let expectedBusy = false;
      let activePutPrev: boolean | null = null;
      let expectedToasts = 0;

      interface Tracked {
        call: ApiCall;
        viewEpoch: number;
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = () => {
        for (const c of calls) {
          if (!tracked.has(c.id)) {
            tracked.set(c.id, { call: c, viewEpoch });
            if (c.method === "GET") activeGetId = c.id;
          }
        }
      };
      const startNewView = () => {
        viewEpoch++;
        activeGetId = null;
        expectedOn = null;
        expectedBusy = false;
        activePutPrev = null;
      };

      await act(async () => root.render(<BotmuxSwitch machineID={curMachine} />));
      syncNewCalls();

      const assertInvariants = () => {
        // Every superseded GET must be aborted.
        for (const req of tracked.values()) {
          if (req.call.method === "GET" && (!mounted || req.viewEpoch !== viewEpoch || req.call.id !== activeGetId)) {
            expect(req.call.signal?.aborted).toBe(true);
          }
        }
        // At most one live PUT per active view, and every live request matches the active owner and machine.
        const livePuts = [...tracked.values()].filter(
          (r) => !r.call.settled && r.call.method === "PUT" && mounted && r.viewEpoch === viewEpoch,
        );
        expect(livePuts.length).toBeLessThanOrEqual(1);
        for (const req of tracked.values()) {
          if (!req.call.settled && mounted && req.viewEpoch === viewEpoch) {
            expect(req.call.owner).toBe(curOwner);
            expect(req.call.machine).toBe(curMachine);
          }
        }
        expect(toasts.length).toBe(expectedToasts);

        if (!mounted) return;
        const btn = sw();
        if (expectedOn === null) {
          expect(btn).toBeNull();
        } else {
          expect(btn).not.toBeNull();
          expect(btn!.getAttribute("aria-checked")).toBe(String(expectedOn));
          expect(btn!.disabled).toBe(expectedBusy);
        }
      };

      for (let step = 0; step < 36; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveGet = pending.find((r) => r.call.method === "GET" && mounted && r.viewEpoch === viewEpoch);
        const livePut = pending.find((r) => r.call.method === "PUT" && mounted && r.viewEpoch === viewEpoch);
        const staleReqs = pending.filter((r) => !mounted || r.viewEpoch !== viewEpoch);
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
              if (rng.bool(0.5)) req.call.resolve({ on: rng.bool(0.5) });
              else req.call.reject(new Error(`stale-${req.call.id}`));
            });
          } else {
            mounted = true;
            startNewView();
            root = createRoot(host);
            await act(async () => root.render(<BotmuxSwitch machineID={curMachine} />));
            syncNewCalls();
          }
          continue;
        }

        if (action < 24 && liveGet) {
          if (rng.bool(0.8)) {
            const nextOn = rng.bool(0.5);
            expectedOn = nextOn;
            await act(async () => liveGet.call.resolve({ on: nextOn }));
          } else {
            expectedOn = null;
            await act(async () => liveGet.call.reject(new Error(`get-fail-${liveGet.call.id}`)));
          }
        } else if (action < 44 && livePut) {
          if (rng.bool(0.55)) {
            const echoed = rng.bool(0.8) ? (livePut.call.json?.on ?? false) : !(livePut.call.json?.on ?? false);
            expectedOn = echoed;
            expectedBusy = false;
            activePutPrev = null;
            hits.livePutSucceeded++;
            await act(async () => livePut.call.resolve({ on: echoed }));
          } else {
            expectedOn = activePutPrev;
            expectedBusy = false;
            activePutPrev = null;
            expectedToasts++;
            hits.livePutRollback++;
            await act(async () => livePut.call.reject(new Error(`put-fail-${livePut.call.id}`)));
          }
        } else if (action < 58 && staleReqs.length > 0) {
          const req = rng.pick(staleReqs);
          if (req.call.method === "GET") {
            expect(req.call.signal?.aborted).toBe(true);
            hits.staleGetAborted++;
          } else {
            hits.stalePutDropped++;
          }
          await act(async () => {
            if (rng.bool(0.5)) req.call.resolve({ on: rng.bool(0.5) });
            else req.call.reject(new Error(`stale-${req.call.id}`));
          });
        } else if (action < 74 && expectedOn !== null && !expectedBusy) {
          const btn = sw()!;
          const before = calls.length;
          const doDouble = rng.bool(0.45);
          activePutPrev = expectedOn;
          expectedOn = !expectedOn;
          expectedBusy = true;
          await act(async () => {
            btn.click();
            if (doDouble) btn.click();
          });
          expect(calls.length - before).toBe(1);
          if (doDouble) hits.doubleClickBlocked++;
          syncNewCalls();
        } else if (action < 84) {
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          hits.ownerSwitchSameMachine++;
          startNewView();
          syncNewCalls();
        } else if (action < 93) {
          curMachine = curMachine === machines[0] ? machines[1] : machines[0];
          hits.machineSwitch++;
          startNewView();
          await act(async () => root.render(<BotmuxSwitch machineID={curMachine} />));
          syncNewCalls();
        } else {
          mounted = false;
          startNewView();
          await act(async () => root.unmount());
        }
      }

      assertInvariants();
      if (mounted) {
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.ownerSwitchSameMachine).toBeGreaterThan(0);
    expect(hits.machineSwitch).toBeGreaterThan(0);
    expect(hits.staleGetAborted).toBeGreaterThan(0);
    expect(hits.stalePutDropped).toBeGreaterThan(0);
    expect(hits.livePutSucceeded).toBeGreaterThan(0);
    expect(hits.livePutRollback).toBeGreaterThan(0);
    expect(hits.doubleClickBlocked).toBeGreaterThan(0);
    expect(hits.unmountDrop).toBeGreaterThan(0);
  });
});
