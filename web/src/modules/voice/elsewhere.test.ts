// @vitest-environment jsdom
// Calls on the owner's other devices (#21320): read once the module is in, only the ones not here; read again on the
// live_calls message and on the socket's hello; an older hub (404) is not asked again; ending one shows it ending at
// once and asks the hub; a device without a name goes by what it is. A render starts nothing: the first subscriber does.
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { LiveCall } from "../../lib/live-calls-wire";

const hub = vi.hoisted(() => ({ listeners: new Map<string, ((m: Record<string, unknown>) => void)[]>(), calls: [] as unknown[], status: 200, posts: [] as string[] }));
vi.mock("../../lib/store", () => ({
  onHubEvent: (type: string, l: (m: Record<string, unknown>) => void) => {
    hub.listeners.set(type, [...(hub.listeners.get(type) ?? []), l]);
    return () => hub.listeners.set(type, (hub.listeners.get(type) ?? []).filter((x) => x !== l));
  },
}));
vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: vi.fn(async (path: string, init?: { method?: string }) => {
      if (init?.method === "POST") {
        hub.posts.push(path);
        return {};
      }
      if (hub.status !== 200) throw new real.ApiError(hub.status, "no", {});
      return { calls: hub.calls };
    }),
  };
});

import { ApiError, api, setToken } from "../../lib/api";
import { runMbtAsync, type AsyncMbtModel } from "../../test/mbt-engine";
import { callsElsewhere, deviceLabel, endCallElsewhere, readCallsElsewhere, resetCallsElsewhere, useCallsElsewhere } from "./elsewhere";

const call = (id: string, more: Record<string, unknown> = {}) => ({
  id, kind: "voice", device: { id: "dev_phone", name: "iPhone", kind: "phone" }, machine_id: "server", session_id: "main1",
  started_at: "2026-12-03T09:00:00Z", ...more,
}) as unknown as LiveCall;
const settle = async () => {
  for (let i = 0; i < 5; i++) await Promise.resolve();
};
const tell = (type: string, m: Record<string, unknown> = {}) => hub.listeners.get(type)?.forEach((l) => l({ type, ...m }));

beforeEach(() => {
  resetCallsElsewhere();
  hub.listeners.clear();
  hub.calls = [];
  hub.status = 200;
  hub.posts = [];
  vi.mocked(api).mockClear();
});
afterEach(() => {
  resetCallsElsewhere();
  setToken("");
});

describe("calls on the owner's other devices", () => {
  it("shows only the calls not here, and reads again on live_calls and hello", async () => {
    hub.calls = [call("voice-1"), call("voice-2", { here: true })];
    expect(callsElsewhere()).toEqual([]); // the first look starts the read
    await settle();
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-1"]);
    hub.calls = [];
    tell("live_calls");
    await settle();
    expect(callsElsewhere()).toEqual([]);
    hub.calls = [call("voice-3")];
    tell("hello");
    await settle();
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-3"]);
    expect(vi.mocked(api)).toHaveBeenCalledTimes(3);
  });

  it("starts reading when the first component subscribes, not while one renders", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    hub.calls = [call("voice-1")];
    function Calls() {
      return createElement("span", null, useCallsElsewhere().map((c) => c.id).join(","));
    }
    expect(renderToStaticMarkup(createElement(Calls))).toBe("<span></span>"); // a render alone: no read, no listener
    expect(vi.mocked(api)).not.toHaveBeenCalled();
    expect(hub.listeners.size).toBe(0);
    const host = document.createElement("div");
    const root = createRoot(host);
    await act(async () => root.render(createElement(Calls)));
    await act(settle);
    expect(host.textContent).toBe("voice-1");
    expect(vi.mocked(api)).toHaveBeenCalledTimes(1);
    act(() => root.unmount());
  });

  it("asks an older hub once (404) and shows nothing", async () => {
    hub.status = 404;
    callsElsewhere();
    await settle();
    tell("live_calls");
    await readCallsElsewhere();
    expect(callsElsewhere()).toEqual([]);
    expect(vi.mocked(api)).toHaveBeenCalledTimes(1);
  });

  it("keeps what shows when a read fails otherwise", async () => {
    hub.calls = [call("voice-1")];
    callsElsewhere();
    await settle();
    hub.status = 503;
    tell("live_calls");
    await settle();
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-1"]);
  });

  it("shows a call ending at once and asks the hub to end it", async () => {
    hub.calls = [call("voice-1")];
    callsElsewhere();
    await settle();
    const done = endCallElsewhere(callsElsewhere()[0]!);
    expect(callsElsewhere()[0]!.ending).toBe(true);
    await done;
    expect(hub.posts).toEqual(["/assistant/live-calls/voice-1/end"]);
  });

  it("names a device by the hub's name, else by what it is", () => {
    expect(deviceLabel(call("a"))).toBe("iPhone");
    expect(deviceLabel(call("a", { device: { id: "d", kind: "phone" } }))).toBe(t("voice.device_phone"));
    expect(deviceLabel(call("a", { device: { id: "d", name: "  ", kind: "web" } }))).toBe(t("voice.device_web"));
    expect(deviceLabel(call("a", { device: { id: "d" } }))).toBe(t("voice.device_other"));
  });

  it("ignores a stale 404 rejection from a superseded read without latching missing", async () => {
    let rejectFirst!: (err: unknown) => void;
    const first = new Promise<never>((_resolve, reject) => {
      rejectFirst = reject;
    });
    vi.mocked(api).mockImplementationOnce(() => first);

    const p1 = readCallsElsewhere();
    hub.calls = [call("voice-2")];
    await readCallsElsewhere();
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-2"]);

    rejectFirst(new ApiError(404, "not found", {}));
    await p1;
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-2"]);

    hub.calls = [call("voice-3")];
    await readCallsElsewhere();
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-3"]);
  });

  it("clears calls, drops stale in-flight reads, and resets the 404 latch on credential change", async () => {
    setToken("owner-a");
    hub.calls = [call("voice-a")];
    callsElsewhere();
    await settle();
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-a"]);

    let resolveStale!: (value: { calls: unknown[] }) => void;
    const stale = new Promise<{ calls: unknown[] }>((resolve) => {
      resolveStale = resolve;
    });
    vi.mocked(api).mockImplementationOnce(() => stale);
    const pending = readCallsElsewhere();

    setToken("owner-b");
    expect(callsElsewhere()).toEqual([]);

    resolveStale({ calls: [call("voice-stale")] });
    await pending;
    expect(callsElsewhere()).toEqual([]);

    // Latch 404 on an older hub, then switch credentials to a newer hub.
    hub.status = 404;
    await readCallsElsewhere();
    expect(callsElsewhere()).toEqual([]);

    hub.status = 200;
    hub.calls = [call("voice-c")];
    setToken("owner-c");
    tell("hello");
    await settle();
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-c"]);
  });

  it("preserves optimistic ending across pre-end reads settling during or after POST /end", async () => {
    hub.calls = [call("voice-1")];
    callsElsewhere();
    await settle();
    expect(callsElsewhere().map((c) => ({ id: c.id, ending: !!c.ending }))).toEqual([
      { id: "voice-1", ending: false },
    ]);

    let resolvePreRead!: (value: { calls: unknown[] }) => void;
    const preRead = new Promise<{ calls: unknown[] }>((resolve) => {
      resolvePreRead = resolve;
    });
    let resolveEnd!: (value: unknown) => void;
    const endReq = new Promise<unknown>((resolve) => {
      resolveEnd = resolve;
    });

    vi.mocked(api)
      .mockImplementationOnce(() => preRead)
      .mockImplementationOnce((path: string) => {
        hub.posts.push(path);
        return endReq;
      });

    const pRead = readCallsElsewhere();
    const pEnd = endCallElsewhere(callsElsewhere()[0]!);
    expect(callsElsewhere()[0]!.ending).toBe(true);

    // Pre-end read arrives with voice-1 not ending yet and a second call voice-2.
    resolvePreRead({ calls: [call("voice-1"), call("voice-2")] });
    await pRead;
    expect(callsElsewhere().map((c) => ({ id: c.id, ending: !!c.ending }))).toEqual([
      { id: "voice-1", ending: true },
      { id: "voice-2", ending: false },
    ]);

    // Another read started before POST /end resolves still must not revert ending after POST /end succeeds.
    let resolveMidRead!: (value: { calls: unknown[] }) => void;
    const midRead = new Promise<{ calls: unknown[] }>((resolve) => {
      resolveMidRead = resolve;
    });
    vi.mocked(api).mockImplementationOnce(() => midRead);
    const pMid = readCallsElsewhere();

    resolveEnd({});
    await pEnd;

    resolveMidRead({ calls: [call("voice-1"), call("voice-2")] });
    await pMid;
    expect(callsElsewhere().map((c) => ({ id: c.id, ending: !!c.ending }))).toEqual([
      { id: "voice-1", ending: true },
      { id: "voice-2", ending: false },
    ]);

    // A fresh read started after POST /end settled is authoritative.
    hub.calls = [call("voice-2")];
    await readCallsElsewhere();
    expect(callsElsewhere().map((c) => ({ id: c.id, ending: !!c.ending }))).toEqual([
      { id: "voice-2", ending: false },
    ]);
  });

  it("deduplicates concurrent endCallElsewhere calls for the same call", async () => {
    hub.calls = [call("voice-1")];
    callsElsewhere();
    await settle();

    let resolveEnd!: (value: unknown) => void;
    const endReq = new Promise<unknown>((resolve) => {
      resolveEnd = resolve;
    });
    vi.mocked(api).mockImplementationOnce((path: string) => {
      hub.posts.push(path);
      return endReq;
    });

    const target = callsElsewhere()[0]!;
    const p1 = endCallElsewhere(target);
    const p2 = endCallElsewhere(target);
    expect(p1).toBe(p2);
    expect(hub.posts).toEqual(["/assistant/live-calls/voice-1/end"]);

    resolveEnd({});
    await Promise.all([p1, p2]);
  });

  it("ignores stale endCallElsewhere failure after a credential round-trip", async () => {
    setToken("owner-a");
    hub.calls = [call("voice-1")];
    callsElsewhere();
    await settle();
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-1"]);

    let rejectEnd!: (err: unknown) => void;
    const endReq = new Promise<never>((_resolve, reject) => {
      rejectEnd = reject;
    });
    vi.mocked(api).mockImplementationOnce((path: string) => {
      hub.posts.push(path);
      return endReq;
    });

    const pEnd = endCallElsewhere(callsElsewhere()[0]!);
    setToken("owner-b");
    setToken("owner-a");

    const callsBeforeReject = vi.mocked(api).mock.calls.length;
    rejectEnd(new ApiError(503, "down", {}));
    await pEnd;
    await settle();
    expect(vi.mocked(api).mock.calls.length).toBe(callsBeforeReject);
    expect(callsElsewhere()).toEqual([]);
  });

  it("preserves read/end/credential fencing across seeded interleavings", async () => {
    type Deferred<T> = { promise: Promise<T>; resolve: (v: T) => void; reject: (e: unknown) => void };
    const defer = <T,>(): Deferred<T> => {
      let resolve!: (v: T) => void;
      let reject!: (e: unknown) => void;
      const promise = new Promise<T>((res, rej) => {
        resolve = res;
        reject = rej;
      });
      return { promise, resolve, reject };
    };

    type PendingRead = {
      id: number;
      seq: number;
      epoch: number;
      owner: string;
      deferred: Deferred<{ calls: LiveCall[] }>;
      settled: boolean;
    };
    type PendingEnd = {
      id: number;
      callId: string;
      epoch: number;
      owner: string;
      deferred: Deferred<unknown>;
      done: Promise<void>;
      settled: boolean;
    };

    type RefState = {
      started: boolean;
      epoch: number;
      owner: string;
      asked: number;
      missing: boolean;
      elsewhere: Array<{ id: string; ending: boolean }>;
      endingInFlight: Map<string, { owner: string; epoch: number; endId: number }>;
      endingAckedAt: Map<string, { owner: string; floor: number }>;
      pendingReads: PendingRead[];
      pendingEnds: PendingEnd[];
      readQueue: Array<Deferred<{ calls: LiveCall[] }>>;
      endQueue: Array<Deferred<unknown>>;
      nextReqId: number;
      postCount: number;
      duplicateSharedOk: boolean;
    };

    type Action =
      | { kind: "start" }
      | { kind: "read"; via: "direct" | "live_calls" | "hello" }
      | { kind: "settle-read"; reqId: number; outcome: "ok" | "404" | "503"; remote: Array<{ id: string; ending: boolean }>; includeHere: boolean }
      | { kind: "end-call"; callId: string }
      | { kind: "settle-end"; reqId: number; ok: boolean; errStatus: 404 | 503 }
      | { kind: "switch-owner" };

    type Observed = {
      actual: Array<{ id: string; ending: boolean }>;
      expected: Array<{ id: string; ending: boolean }>;
      actualPosts: number;
      expectedPosts: number;
      duplicateSharedOk: boolean;
    };

    const cov = {
      preEndReadWhileInFlight: 0,
      preEndReadAfterAck: 0,
      postAckAuthoritativeRead: 0,
      duplicateEndSuppressed: 0,
      endErrorReread: 0,
      staleEndErrorAfterSwitch: 0,
      stale404Ignored: 0,
      fresh404Latched: 0,
      credentialRoundTrip: 0,
    };

    const OWNERS = ["owner-a", "owner-b"] as const;
    const CALL_IDS = ["c1", "c2"] as const;

    let activeState: RefState | null = null;

    const model: AsyncMbtModel<RefState, Action, Observed> = {
      name: "voice-elsewhere-fencing",
      initial: () => {
        resetCallsElsewhere();
        hub.listeners.clear();
        hub.calls = [];
        hub.status = 200;
        hub.posts = [];
        vi.mocked(api).mockReset();
        setToken("owner-a");
        const readQueue: Array<Deferred<{ calls: LiveCall[] }>> = [];
        const endQueue: Array<Deferred<unknown>> = [];
        vi.mocked(api).mockImplementation((path: string, init?: { method?: string }) => {
          if (init?.method === "POST") {
            hub.posts.push(path);
            const next = endQueue.shift();
            if (!next) throw new Error(`unexpected POST ${path}`);
            return next.promise;
          }
          const next = readQueue.shift();
          if (!next) throw new Error(`unexpected GET ${path}`);
          return next.promise;
        });
        activeState = {
          started: false,
          epoch: 0,
          owner: "owner-a",
          asked: 0,
          missing: false,
          elsewhere: [],
          endingInFlight: new Map(),
          endingAckedAt: new Map(),
          pendingReads: [],
          pendingEnds: [],
          readQueue,
          endQueue,
          nextReqId: 0,
          postCount: 0,
          duplicateSharedOk: true,
        };
        return activeState;
      },
      actions: (s, rng) => {
        if (!s.started) return [{ kind: "start" }];
        const list: Action[] = [];
        const openReads = s.pendingReads.filter((r) => !r.settled);
        const openEnds = s.pendingEnds.filter((e) => !e.settled);

        if (openReads.length < 4) {
          for (let i = 0; i < 4; i++) {
            list.push({ kind: "read", via: rng.pick(["direct", "live_calls", "hello"] as const) });
          }
        }
        if (openReads.length > 0) {
          for (let i = 0; i < 7; i++) {
            const req = rng.pick(openReads);
            const outcome = rng.pick(["ok", "ok", "ok", "404", "503"] as const);
            const remote = CALL_IDS.filter(() => rng.bool(0.65)).map((id) => ({ id, ending: rng.bool(0.15) }));
            list.push({ kind: "settle-read", reqId: req.id, outcome, remote, includeHere: rng.bool(0.25) });
          }
        }
        if (openEnds.length < 4) {
          for (let i = 0; i < 6; i++) {
            const callId = s.elsewhere.length > 0 && rng.bool(0.8) ? rng.pick(s.elsewhere).id : rng.pick(CALL_IDS);
            list.push({ kind: "end-call", callId });
          }
        }
        if (openEnds.length > 0) {
          for (let i = 0; i < 6; i++) {
            const req = rng.pick(openEnds);
            list.push({ kind: "settle-end", reqId: req.id, ok: rng.bool(0.55), errStatus: rng.bool(0.5) ? 404 : 503 });
          }
        }
        list.push({ kind: "switch-owner" }, { kind: "switch-owner" });
        return list;
      },
      step: async (s, action) => {
        s.duplicateSharedOk = true;
        if (action.kind === "start") {
          const d = defer<{ calls: LiveCall[] }>();
          s.readQueue.push(d);
          s.started = true;
          s.asked++;
          s.pendingReads.push({ id: ++s.nextReqId, seq: s.asked, epoch: s.epoch, owner: s.owner, deferred: d, settled: false });
          callsElsewhere();
        } else if (action.kind === "read") {
          if (!s.missing) {
            const d = defer<{ calls: LiveCall[] }>();
            s.readQueue.push(d);
            const seq = ++s.asked;
            s.pendingReads.push({ id: ++s.nextReqId, seq, epoch: s.epoch, owner: s.owner, deferred: d, settled: false });
          }
          if (action.via === "direct") void readCallsElsewhere();
          else tell(action.via);
        } else if (action.kind === "settle-read") {
          const req = s.pendingReads.find((r) => r.id === action.reqId)!;
          req.settled = true;
          const isFresh = req.seq === s.asked && req.epoch === s.epoch && req.owner === s.owner;
          if (action.outcome === "ok") {
            const wireCalls = action.remote.map((c) => call(c.id, c.ending ? { ending: true } : {}));
            if (action.includeHere) wireCalls.push(call("here-call", { here: true }));
            if (isFresh) {
              const present = new Set(action.remote.map((c) => c.id));
              for (const [id, entry] of [...s.endingAckedAt.entries()]) {
                if (entry.owner !== req.owner || req.seq > entry.floor || !present.has(id)) {
                  if (entry.owner === req.owner && req.seq > entry.floor) cov.postAckAuthoritativeRead++;
                  s.endingAckedAt.delete(id);
                }
              }
              s.elsewhere = action.remote.map((c) => {
                if (c.ending) return { id: c.id, ending: true };
                const inf = s.endingInFlight.get(c.id);
                if (inf && inf.epoch === req.epoch && inf.owner === req.owner) {
                  cov.preEndReadWhileInFlight++;
                  return { id: c.id, ending: true };
                }
                const ack = s.endingAckedAt.get(c.id);
                if (ack && ack.owner === req.owner && req.seq <= ack.floor) {
                  cov.preEndReadAfterAck++;
                  return { id: c.id, ending: true };
                }
                return { id: c.id, ending: false };
              });
            }
            req.deferred.resolve({ calls: wireCalls });
          } else if (action.outcome === "404") {
            if (isFresh) {
              cov.fresh404Latched++;
              s.missing = true;
              s.elsewhere = [];
            } else {
              cov.stale404Ignored++;
            }
            req.deferred.reject(new ApiError(404, "not found", {}));
          } else {
            req.deferred.reject(new ApiError(503, "down", {}));
          }
        } else if (action.kind === "end-call") {
          const existing = s.endingInFlight.get(action.callId);
          if (existing && existing.epoch === s.epoch && existing.owner === s.owner) {
            cov.duplicateEndSuppressed++;
            const p = endCallElsewhere(call(action.callId));
            const openEnd = s.pendingEnds.find((e) => e.id === existing.endId);
            if (openEnd && p !== openEnd.done) s.duplicateSharedOk = false;
          } else {
            const d = defer<unknown>();
            s.endQueue.push(d);
            s.postCount++;
            s.elsewhere = s.elsewhere.map((c) => (c.id === action.callId ? { ...c, ending: true } : c));
            const endId = ++s.nextReqId;
            const done = endCallElsewhere(call(action.callId));
            s.endingInFlight.set(action.callId, { owner: s.owner, epoch: s.epoch, endId });
            s.pendingEnds.push({ id: endId, callId: action.callId, epoch: s.epoch, owner: s.owner, deferred: d, done, settled: false });
          }
        } else if (action.kind === "settle-end") {
          const req = s.pendingEnds.find((e) => e.id === action.reqId)!;
          req.settled = true;
          const sameContext = req.epoch === s.epoch && req.owner === s.owner;
          if (action.ok) {
            if (sameContext) {
              if (s.endingInFlight.get(req.callId)?.endId === req.id) s.endingInFlight.delete(req.callId);
              s.endingAckedAt.set(req.callId, { owner: req.owner, floor: s.asked });
            }
            req.deferred.resolve({});
          } else {
            if (sameContext) {
              if (s.endingInFlight.get(req.callId)?.endId === req.id) s.endingInFlight.delete(req.callId);
              s.endingAckedAt.delete(req.callId);
              if (!s.missing) {
                cov.endErrorReread++;
                const d = defer<{ calls: LiveCall[] }>();
                s.readQueue.push(d);
                const seq = ++s.asked;
                s.pendingReads.push({ id: ++s.nextReqId, seq, epoch: s.epoch, owner: s.owner, deferred: d, settled: false });
              }
            } else {
              cov.staleEndErrorAfterSwitch++;
            }
            req.deferred.reject(new ApiError(action.errStatus, "err", {}));
          }
          await req.done;
        } else if (action.kind === "switch-owner") {
          const nextOwner = s.owner === OWNERS[0] ? OWNERS[1] : OWNERS[0];
          if (nextOwner === "owner-a" && s.epoch >= 1) cov.credentialRoundTrip++;
          s.owner = nextOwner;
          s.epoch++;
          s.asked++;
          s.missing = false;
          s.elsewhere = [];
          s.endingInFlight.clear();
          s.endingAckedAt.clear();
          setToken(nextOwner);
        }

        await settle();
        return {
          state: s,
          observed: {
            actual: callsElsewhere().map((c) => ({ id: String(c.id), ending: !!c.ending })),
            expected: s.elsewhere.map((c) => ({ ...c })),
            actualPosts: hub.posts.length,
            expectedPosts: s.postCount,
            duplicateSharedOk: s.duplicateSharedOk,
          },
        };
      },
      invariants: ({ observed }) => {
        const errors: string[] = [];
        if (JSON.stringify(observed.actual) !== JSON.stringify(observed.expected)) {
          errors.push(`elsewhere mismatch: actual=${JSON.stringify(observed.actual)} expected=${JSON.stringify(observed.expected)}`);
        }
        if (observed.actualPosts !== observed.expectedPosts) {
          errors.push(`POST count mismatch: actual=${observed.actualPosts} expected=${observed.expectedPosts}`);
        }
        if (!observed.duplicateSharedOk) {
          errors.push("concurrent endCallElsewhere did not return shared in-flight promise");
        }
        return errors;
      },
    };

    for (let seed = 1; seed <= 80; seed++) {
      try {
        const res = await runMbtAsync(model, seed, { steps: 55 });
        if (!res.ok) {
          throw new Error(`seed=${seed} step=${res.violation?.stepIndex} action=${JSON.stringify(res.violation?.action)}: ${res.violation?.message}`);
        }
      } finally {
        const current = activeState as RefState | null;
        if (current) {
          for (const r of current.pendingReads) {
            if (!r.settled) {
              r.settled = true;
              r.deferred.resolve({ calls: [] });
            }
          }
          for (const e of current.pendingEnds) {
            if (!e.settled) {
              e.settled = true;
              e.deferred.resolve({});
            }
          }
          await settle();
          activeState = null;
        }
        resetCallsElsewhere();
      }
    }

    expect(cov.preEndReadWhileInFlight).toBeGreaterThan(0);
    expect(cov.preEndReadAfterAck).toBeGreaterThan(0);
    expect(cov.postAckAuthoritativeRead).toBeGreaterThan(0);
    expect(cov.duplicateEndSuppressed).toBeGreaterThan(0);
    expect(cov.endErrorReread).toBeGreaterThan(0);
    expect(cov.staleEndErrorAfterSwitch).toBeGreaterThan(0);
    expect(cov.stale404Ignored).toBeGreaterThan(0);
    expect(cov.fresh404Latched).toBeGreaterThan(0);
    expect(cov.credentialRoundTrip).toBeGreaterThan(0);
  });
});
