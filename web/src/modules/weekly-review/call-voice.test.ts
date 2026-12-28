// Cancellation and dictation stop-lifecycle regression tests for browserVoice() (call-voice.ts).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";

const dictation = vi.hoisted(() => ({
  instances: [] as Array<{
    cb: { ready: () => void; text: (t: string) => void; level: (n: number) => void; error: (e: string) => void; done: () => void };
    start: ReturnType<typeof vi.fn>;
    stop: ReturnType<typeof vi.fn>;
    cancel: ReturnType<typeof vi.fn>;
  }>,
}));
const apiMock = vi.hoisted(() => ({
  api: vi.fn(async (_path: string, _init?: { dedupe?: boolean; signal?: AbortSignal }): Promise<unknown> => ({ to_seq: 10, items: [] as unknown[] })),
  queueToSession: vi.fn(() => ({ sent: Promise.resolve(true) })),
}));

vi.mock("../../lib/api", () => ({
  api: apiMock.api,
  sessionPath: (mid: string, sid: string) => `/machines/${mid}/sessions/${sid}`,
}));

vi.mock("../../lib/outbox-ask", () => ({
  queueToSession: apiMock.queueToSession,
}));

vi.mock("../../views/chat/dictation-hub", () => ({
  HubDictationSession: class {
    start = vi.fn(async () => {});
    stop = vi.fn();
    cancel = vi.fn();
    constructor(readonly cb: (typeof dictation.instances)[number]["cb"]) {
      dictation.instances.push(this);
    }
  },
}));

import { browserVoice } from "./call-voice";

beforeEach(() => {
  vi.useFakeTimers();
  dictation.instances = [];
  apiMock.api.mockReset().mockResolvedValue({ to_seq: 10, items: [] });
  apiMock.queueToSession.mockReset().mockReturnValue({ sent: Promise.resolve(true) });
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("browserVoice cancellation and dictation finalization", () => {
  it("settles say() immediately on cut() without speechSynthesis and clears its fallback timer", async () => {
    vi.stubGlobal("speechSynthesis", undefined);
    const v = browserVoice({ language: "en", muted: () => false });
    let resolved = false;
    const p = v.say("A sentence long enough to hold the fallback timer for several seconds.").then(() => {
      resolved = true;
    });
    await Promise.resolve();
    expect(resolved).toBe(false);
    v.cut();
    await Promise.resolve();
    await Promise.resolve();
    expect(resolved).toBe(true);
    await p;
    expect(vi.getTimerCount()).toBe(0);
  });

  it("settles say() immediately on cut() even when speechSynthesis.cancel() emits no end/error event", async () => {
    const cancel = vi.fn();
    const speak = vi.fn();
    vi.stubGlobal("SpeechSynthesisUtterance", class {
      lang = "";
      voice: unknown = null;
      onend: (() => void) | null = null;
      onerror: (() => void) | null = null;
      constructor(readonly text: string) {}
    });
    vi.stubGlobal("speechSynthesis", {
      getVoices: () => [],
      speak,
      cancel,
    });
    const v = browserVoice({ language: "en", muted: () => false });
    let resolved = false;
    const p = v.say("First sentence. Second sentence.").then(() => {
      resolved = true;
    });
    await Promise.resolve();
    expect(speak).toHaveBeenCalledTimes(1);
    expect(resolved).toBe(false);
    v.cut();
    await Promise.resolve();
    await Promise.resolve();
    expect(cancel).toHaveBeenCalledTimes(1);
    expect(resolved).toBe(true);
    await p;
  });

  it("cancels a muted hear() pause immediately on cut() and clears its timer", async () => {
    vi.stubGlobal("speechSynthesis", undefined);
    const v = browserVoice({ language: "en", muted: () => true });
    let settled: string | null | undefined;
    const p = v.hear(6000).then((res) => {
      settled = res;
    });
    await Promise.resolve();
    expect(settled).toBeUndefined();
    v.cut();
    await Promise.resolve();
    expect(settled).toBeNull();
    await p;
    expect(vi.getTimerCount()).toBe(0);
  });

  it("calls session.stop() only once while waiting for dictation done after speech pauses", async () => {
    vi.stubGlobal("speechSynthesis", undefined);
    const v = browserVoice({ language: "en", muted: () => false });
    const p = v.hear(3000);
    expect(dictation.instances).toHaveLength(1);
    const session = dictation.instances[0]!;
    session.cb.ready();
    session.cb.text("when does the beta ship");

    // Advance past SPOKEN_MS (1300ms) and across several 200ms watch intervals before done arrives.
    vi.advanceTimersByTime(2400);
    expect(session.stop).toHaveBeenCalledTimes(1);

    session.cb.done();
    expect(await p).toBe("when does the beta ship");
    expect(vi.getTimerCount()).toBe(0);
  });

  it("aborts ask() polling immediately on cut() and clears its timer without extra fetches", async () => {
    vi.stubGlobal("speechSynthesis", undefined);
    const v = browserVoice({ machineId: "m1", conversationId: "c1", language: "en", muted: () => false });
    let result: string | null | undefined;
    const p = v.ask("when does the beta ship?").then((res) => {
      result = res;
    });
    // Let initial latest-items fetch and queueToSession settle into the poll sleep.
    for (let i = 0; i < 6; i++) await Promise.resolve();
    expect(apiMock.api).toHaveBeenCalledTimes(1);
    expect(result).toBeUndefined();

    v.cut();
    for (let i = 0; i < 4; i++) await Promise.resolve();
    expect(result).toBeNull();
    await p;
    expect(vi.getTimerCount()).toBe(0);
    await vi.advanceTimersByTimeAsync(10_000);
    expect(apiMock.api).toHaveBeenCalledTimes(1);
  });

  it("aborts ask() polling immediately on close() without issuing a post-close fetch", async () => {
    vi.stubGlobal("speechSynthesis", undefined);
    const v = browserVoice({ machineId: "m1", conversationId: "c1", language: "en", muted: () => false });
    let result: string | null | undefined;
    const p = v.ask("who owns release notes?").then((res) => {
      result = res;
    });
    for (let i = 0; i < 6; i++) await Promise.resolve();
    expect(apiMock.api).toHaveBeenCalledTimes(1);

    v.close();
    for (let i = 0; i < 4; i++) await Promise.resolve();
    expect(result).toBeNull();
    await p;
    expect(vi.getTimerCount()).toBe(0);
    await vi.advanceTimersByTimeAsync(10_000);
    expect(apiMock.api).toHaveBeenCalledTimes(1);
  });

  it("settles say() cleanly without rejecting when speechSynthesis.speak throws", async () => {
    const speak = vi.fn(() => {
      throw new Error("speech blocked");
    });
    vi.stubGlobal("SpeechSynthesisUtterance", class {
      lang = "";
      voice: unknown = null;
      onend: (() => void) | null = null;
      onerror: (() => void) | null = null;
      constructor(readonly text: string) {}
    });
    vi.stubGlobal("speechSynthesis", {
      getVoices: () => [],
      speak,
      cancel: vi.fn(),
    });
    const v = browserVoice({ language: "en", muted: () => false });
    await expect(v.say("Time is up.")).resolves.toBeUndefined();
    expect(speak).toHaveBeenCalledTimes(1);
  });

  it("settles hear() immediately to null and clears its watch interval when dictation start() rejects", async () => {
    vi.stubGlobal("speechSynthesis", undefined);
    const v = browserVoice({ language: "en", muted: () => false });
    let rejected = false;
    const onUnhandled = () => { rejected = true; };
    process.on("unhandledRejection", onUnhandled);
    try {
      const origPush = dictation.instances.push.bind(dictation.instances);
      dictation.instances.push = (...items) => {
        for (const item of items) {
          item.start.mockRejectedValueOnce(new Error("mic denied"));
        }
        return origPush(...items);
      };
      const p = v.hear(3000);
      for (let i = 0; i < 6; i++) await Promise.resolve();
      const result = await Promise.race([
        p,
        new Promise<string>((resolve) => {
          queueMicrotask(() => resolve("PENDING"));
        }),
      ]);
      expect(result).toBeNull();
      expect(dictation.instances[0]!.cancel).toHaveBeenCalledTimes(1);
      expect(vi.getTimerCount()).toBe(0);
      expect(rejected).toBe(false);
    } finally {
      process.off("unhandledRejection", onUnhandled);
    }
  });

  it("aborts in-flight turns=1 fetch, sent wait, and after_seq fetch immediately on cut() and close()", async () => {
    vi.stubGlobal("speechSynthesis", undefined);

    // 1. cut() while initial turns=1 api() fetch is hung
    let capturedSignal1: AbortSignal | undefined;
    apiMock.api.mockImplementationOnce((_path: string, init?: { signal?: AbortSignal }) => {
      capturedSignal1 = init?.signal;
      return new Promise(() => {});
    });
    const v1 = browserVoice({ machineId: "m1", conversationId: "c1", language: "en", muted: () => false });
    let res1: string | null | undefined;
    const p1 = v1.ask("status?").then((r) => { res1 = r; });
    await Promise.resolve();
    expect(capturedSignal1).toBeDefined();
    expect(capturedSignal1?.aborted).toBe(false);
    v1.cut();
    for (let i = 0; i < 6; i++) await Promise.resolve();
    expect(capturedSignal1?.aborted).toBe(true);
    expect(res1).toBeNull();
    await p1;

    // 2. cut() while queueToSession().sent is hung
    apiMock.api.mockResolvedValueOnce({ to_seq: 10, items: [] });
    apiMock.queueToSession.mockReturnValueOnce({ sent: new Promise<boolean>(() => {}) });
    const v2 = browserVoice({ machineId: "m1", conversationId: "c1", language: "en", muted: () => false });
    let res2: string | null | undefined;
    const p2 = v2.ask("owner?").then((r) => { res2 = r; });
    for (let i = 0; i < 4; i++) await Promise.resolve();
    expect(res2).toBeUndefined();
    v2.cut();
    for (let i = 0; i < 6; i++) await Promise.resolve();
    expect(res2).toBeNull();
    await p2;

    // 3. close() while after_seq poll api() fetch is hung
    let capturedSignal3: AbortSignal | undefined;
    apiMock.api
      .mockResolvedValueOnce({ to_seq: 10, items: [] })
      .mockImplementationOnce((_path: string, init?: { signal?: AbortSignal }) => {
        capturedSignal3 = init?.signal;
        return new Promise(() => {});
      });
    const v3 = browserVoice({ machineId: "m1", conversationId: "c1", language: "en", muted: () => false });
    let res3: string | null | undefined;
    const p3 = v3.ask("timeline?").then((r) => { res3 = r; });
    for (let i = 0; i < 6; i++) await Promise.resolve();
    await vi.advanceTimersByTimeAsync(1500);
    expect(capturedSignal3).toBeDefined();
    expect(capturedSignal3?.aborted).toBe(false);
    v3.close();
    for (let i = 0; i < 6; i++) await Promise.resolve();
    expect(capturedSignal3?.aborted).toBe(true);
    expect(res3).toBeNull();
    await p3;
    expect(vi.getTimerCount()).toBe(0);
  });

  it("maintains prompt cancellation and abort invariants across bounded seeded ask/cut/close interleavings", async () => {
    vi.stubGlobal("speechSynthesis", undefined);

    type Deferred<T = unknown> = { promise: Promise<T>; resolve: (v: T) => void; reject: (e: unknown) => void };
    const mkDeferred = <T = unknown>(): Deferred<T> => {
      let resolve!: (v: T) => void;
      let reject!: (e: unknown) => void;
      const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
      return { promise, resolve, reject };
    };

    type Phase = "idle" | "reading_latest" | "sending" | "waiting_poll" | "polling_after";
    type Action =
      | { kind: "start_ask" }
      | { kind: "cut" }
      | { kind: "close" }
      | { kind: "tick_poll" }
      | { kind: "settle_latest"; outcome: "ok" | "error" | "not_found" }
      | { kind: "settle_sent"; ok: boolean; reject?: boolean }
      | { kind: "settle_after"; outcome: "empty" | "stable" | "error" | "not_found" };

    interface State {
      closed: boolean;
      phase: Phase;
      lastReply: string;
      settledResult: string | null | undefined;
    }

    const cov = {
      cutDuringLatest: 0,
      cutDuringSent: 0,
      cutDuringWait: 0,
      cutDuringAfter: 0,
      closeDuringActiveAsk: 0,
      completedWithAnswer: 0,
      latestErrorReturnedNull: 0,
      afterErrorRecovered: 0,
    };

    const runSeed = (seed: number, steps: number) => {
      let voice!: ReturnType<typeof browserVoice>;
      let latestReq: { deferred: Deferred; signal?: AbortSignal } | null = null;
      let sentReq: Deferred<boolean> | null = null;
      let afterReq: { deferred: Deferred; signal?: AbortSignal } | null = null;
      let askSettled: { done: boolean; value: string | null | undefined } = { done: false, value: undefined };
      let activeAsk: Promise<void> | null = null;

      const model: AsyncMbtModel<State, Action, { done: boolean; value: string | null | undefined; latestAborted: boolean; afterAborted: boolean }> = {
        name: "call-voice-ask-cancellation",
        initial() {
          vi.clearAllTimers();
          latestReq = null;
          sentReq = null;
          afterReq = null;
          askSettled = { done: false, value: undefined };
          activeAsk = null;
          apiMock.api.mockReset().mockImplementation((path: string, init?: { signal?: AbortSignal }) => {
            const deferred = mkDeferred();
            if (path.includes("turns=1")) {
              latestReq = { deferred, signal: init?.signal };
            } else {
              afterReq = { deferred, signal: init?.signal };
            }
            return deferred.promise;
          });
          apiMock.queueToSession.mockReset().mockImplementation(() => {
            sentReq = mkDeferred<boolean>();
            return { sent: sentReq.promise };
          });
          voice = browserVoice({ machineId: "m1", conversationId: "c1", language: "en", muted: () => false });
          return { closed: false, phase: "idle", lastReply: "", settledResult: undefined };
        },
        actions(s: State, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          if (s.phase === "idle") {
            list.push({ kind: "start_ask" }, { kind: "start_ask" });
            list.push({ kind: "cut" });
            if (!s.closed && rng.bool(0.15)) list.push({ kind: "close" });
          } else {
            list.push({ kind: "cut" });
            if (!s.closed && rng.bool(0.25)) list.push({ kind: "close" });
            if (s.phase === "reading_latest") {
              list.push({ kind: "settle_latest", outcome: rng.pick(["ok", "ok", "error", "not_found"] as const) });
            } else if (s.phase === "sending") {
              list.push({ kind: "settle_sent", ok: rng.bool(0.75), reject: rng.bool(0.15) });
            } else if (s.phase === "waiting_poll") {
              list.push({ kind: "tick_poll" }, { kind: "tick_poll" });
            } else if (s.phase === "polling_after") {
              list.push({ kind: "settle_after", outcome: rng.pick(["stable", "stable", "empty", "error", "not_found"] as const) });
            }
          }
          return list;
        },
        async step(prev: State, action: Action) {
          const s: State = { ...prev };
          const flush = async () => {
            for (let i = 0; i < 6; i++) await Promise.resolve();
          };
          let expectLatestAborted = false;
          let expectAfterAborted = false;

          if (action.kind === "start_ask") {
            latestReq = null;
            sentReq = null;
            afterReq = null;
            askSettled = { done: false, value: undefined };
            s.lastReply = "";
            activeAsk = voice.ask("question?").then((v) => {
              askSettled = { done: true, value: v };
            });
            await flush();
            if (s.closed) {
              s.phase = "idle";
              s.settledResult = null;
            } else {
              s.phase = "reading_latest";
              s.settledResult = undefined;
            }
          } else if (action.kind === "cut") {
            if (s.phase === "reading_latest") { cov.cutDuringLatest++; expectLatestAborted = true; }
            if (s.phase === "sending") cov.cutDuringSent++;
            if (s.phase === "waiting_poll") cov.cutDuringWait++;
            if (s.phase === "polling_after") { cov.cutDuringAfter++; expectAfterAborted = true; }
            voice.cut();
            await flush();
            if (activeAsk && s.phase !== "idle") {
              await activeAsk;
              s.phase = "idle";
              s.settledResult = null;
            }
          } else if (action.kind === "close") {
            if (s.phase !== "idle") cov.closeDuringActiveAsk++;
            if (s.phase === "reading_latest") expectLatestAborted = true;
            if (s.phase === "polling_after") expectAfterAborted = true;
            s.closed = true;
            voice.close();
            await flush();
            if (activeAsk && s.phase !== "idle") {
              await activeAsk;
              s.phase = "idle";
              s.settledResult = null;
            }
          } else if (action.kind === "settle_latest" && latestReq) {
            const req = latestReq;
            latestReq = null;
            if (action.outcome === "ok") {
              req.deferred.resolve({ to_seq: 10, items: [] });
              await flush();
              s.phase = "sending";
            } else {
              cov.latestErrorReturnedNull++;
              req.deferred.reject(new Error(action.outcome));
              await flush();
              s.phase = "idle";
              s.settledResult = null;
            }
          } else if (action.kind === "settle_sent" && sentReq) {
            const req = sentReq;
            sentReq = null;
            if (action.reject) {
              req.reject(new Error("outbox fail"));
              await flush();
              s.phase = "idle";
              s.settledResult = null;
            } else if (!action.ok) {
              req.resolve(false);
              await flush();
              s.phase = "idle";
              s.settledResult = null;
            } else {
              req.resolve(true);
              await flush();
              s.phase = "waiting_poll";
            }
          } else if (action.kind === "tick_poll") {
            await vi.advanceTimersByTimeAsync(1500);
            await flush();
            s.phase = "polling_after";
          } else if (action.kind === "settle_after" && afterReq) {
            const req = afterReq;
            afterReq = null;
            if (action.outcome === "error" || action.outcome === "not_found") {
              cov.afterErrorRecovered++;
              req.deferred.reject(new Error(action.outcome));
              await flush();
              s.phase = "waiting_poll";
            } else if (action.outcome === "empty") {
              req.deferred.resolve({ items: [] });
              await flush();
              s.lastReply = "";
              s.phase = "waiting_poll";
            } else {
              req.deferred.resolve({ items: [{ id: "a1", seq: 11, role: "assistant", kind: "text", text: "Ships Friday." }] });
              await flush();
              if (s.lastReply === "Ships Friday.") {
                cov.completedWithAnswer++;
                s.phase = "idle";
                s.settledResult = "Ships Friday.";
              } else {
                s.lastReply = "Ships Friday.";
                s.phase = "waiting_poll";
              }
            }
          }

          return {
            state: s,
            observed: {
              done: askSettled.done,
              value: askSettled.value,
              latestAborted: !expectLatestAborted || Boolean(latestReq?.signal?.aborted),
              afterAborted: !expectAfterAborted || Boolean(afterReq?.signal?.aborted),
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (!observed.latestAborted) errs.push("latest fetch signal was not aborted on cut/close");
          if (!observed.afterAborted) errs.push("after_seq fetch signal was not aborted on cut/close");
          if (stateAfter.phase === "idle" && stateAfter.settledResult !== undefined) {
            if (!observed.done) errs.push("ask() did not settle immediately when returning to idle");
            if (observed.value !== stateAfter.settledResult) {
              errs.push(`ask() result ${JSON.stringify(observed.value)} != ${JSON.stringify(stateAfter.settledResult)}`);
            }
          }
          return errs;
        },
      };

      return runMbtAsync(model, seed, { steps });
    };

    for (let seed = 5001; seed <= 5060; seed++) {
      const res = await runSeed(seed, 40);
      if (!res.ok) {
        const trace = res.steps.map((st) => `${st.index}: ${JSON.stringify(st.action)}`).join("\n");
        expect.fail(`seed ${seed} failed at step ${res.violation?.stepIndex}: ${res.violation?.message}\n${trace}`);
      }
    }

    expect(cov.cutDuringLatest).toBeGreaterThan(0);
    expect(cov.cutDuringSent).toBeGreaterThan(0);
    expect(cov.cutDuringWait).toBeGreaterThan(0);
    expect(cov.cutDuringAfter).toBeGreaterThan(0);
    expect(cov.closeDuringActiveAsk).toBeGreaterThan(0);
    expect(cov.completedWithAnswer).toBeGreaterThan(0);
    expect(cov.latestErrorReturnedNull).toBeGreaterThan(0);
    expect(cov.afterErrorRecovered).toBeGreaterThan(0);
  });
});
