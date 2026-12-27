// A voice call asked for from outside its page (#20818's web side): taken once, by its conversation only, and not after
// it waited too long; a newer request replaces an older one, and listeners hear each.
import { afterEach, describe, expect, it, vi } from "vitest";
import { onVoiceRequest, requestVoiceCall, takeVoiceCall, takeVoiceCallRequest } from "./voice-request";
import { pendingVoiceRequest } from "./voice-request-state";

afterEach(() => vi.useRealTimers());

describe("a voice call requested from outside its page", () => {
  it("is taken once, by its own conversation", () => {
    requestVoiceCall("server", "conv_1");
    expect(takeVoiceCall("server", "conv_2")).toBe(false);
    expect(takeVoiceCall("server", "conv_1")).toBe(true);
    expect(takeVoiceCall("server", "conv_1")).toBe(false);
  });

  it("is not taken after it waited too long, and a newer one replaces it", () => {
    vi.useFakeTimers();
    requestVoiceCall("server", "conv_1");
    vi.advanceTimersByTime(21_000);
    expect(takeVoiceCall("server", "conv_1")).toBe(false);
    requestVoiceCall("server", "conv_1");
    requestVoiceCall("server", "conv_2");
    expect(takeVoiceCall("server", "conv_1")).toBe(false);
    expect(takeVoiceCall("server", "conv_2")).toBe(true);
  });

  // a call pressed on the new-conversation page asks once its conversation is open, for longer (voice.md 6.14)
  it("waits as long as it asked for", () => {
    vi.useFakeTimers();
    requestVoiceCall("server", "conv_1", 30_000);
    vi.advanceTimersByTime(29_000);
    expect(takeVoiceCall("server", "conv_1")).toBe(true);
    requestVoiceCall("server", "conv_1", 30_000);
    vi.advanceTimersByTime(31_000);
    expect(takeVoiceCall("server", "conv_1")).toBe(false);
  });

  it("tells its listeners", () => {
    const heard = vi.fn();
    const off = onVoiceRequest(heard);
    requestVoiceCall("server", "conv_1");
    off();
    requestVoiceCall("server", "conv_1");
    expect(heard).toHaveBeenCalledTimes(1);
    takeVoiceCall("server", "conv_1");
  });

  it("settles a superseded outbound request with fallback and aborts its signal without losing the replacement", () => {
    vi.useFakeTimers();
    const outcomes: string[] = [];
    requestVoiceCall("server", "conv_1", undefined, {
      callID: "call_1",
      fallbackAfterMs: 2_000,
      onOutcome: (o) => outcomes.push(`1:${o}`),
    });
    const firstSignal = pendingVoiceRequest()?.outbound?.signal;
    expect(firstSignal?.aborted).toBe(false);
    // Replacing pending outbound call_1 must settle call_1 with fallback immediately while installing call_2.
    requestVoiceCall("server", "conv_2", undefined, {
      callID: "call_2",
      fallbackAfterMs: 2_000,
      onOutcome: (o) => outcomes.push(`2:${o}`),
    });
    expect(outcomes).toEqual(["1:fallback"]);
    expect(firstSignal?.aborted).toBe(true);
    const taken = takeVoiceCallRequest("server", "conv_2");
    expect(taken?.outbound?.callID).toBe("call_2");
    expect(taken?.outbound?.signal?.aborted).toBe(false);
    taken?.outbound?.onOutcome?.("ready");
    expect(outcomes).toEqual(["1:fallback", "2:ready"]);
    expect(taken?.outbound?.signal?.aborted).toBe(false);
  });

  it("still installs and notifies the replacement when a superseded outbound callback throws", () => {
    vi.useFakeTimers();
    const heard = vi.fn();
    const off = onVoiceRequest(heard);
    try {
      requestVoiceCall("server", "conv_1", undefined, {
        callID: "call_1",
        fallbackAfterMs: 2_000,
        onOutcome: () => {
          throw new Error("superseded callback boom");
        },
      });
      expect(() => requestVoiceCall("server", "conv_2")).toThrow("superseded callback boom");
      expect(heard).toHaveBeenCalledTimes(2);
      expect(takeVoiceCall("server", "conv_2")).toBe(true);
    } finally {
      off();
    }
  });

  it("preserves a re-entrant replacement queued by the superseded outbound callback", () => {
    vi.useFakeTimers();
    const outcomes: string[] = [];
    requestVoiceCall("server", "conv_1", undefined, {
      callID: "call_1",
      fallbackAfterMs: 2_000,
      onOutcome: (o) => {
        outcomes.push(`1:${o}`);
        requestVoiceCall("server", "conv_3");
      },
    });
    requestVoiceCall("server", "conv_2", undefined, {
      callID: "call_2",
      fallbackAfterMs: 2_000,
      onOutcome: (o) => outcomes.push(`2:${o}`),
    });
    expect(outcomes).toEqual(["1:fallback", "2:fallback"]);
    expect(takeVoiceCall("server", "conv_3")).toBe(true);
  });

  it("falls back to the default deadline when fallbackAfterMs or fallback_after_ms is non-positive or non-finite", () => {
    vi.useFakeTimers();
    for (const bad of [0, -50, Number.NaN, Number.POSITIVE_INFINITY]) {
      const outcomes: string[] = [];
      requestVoiceCall("server", "conv_bad", undefined, {
        callID: "call_bad",
        fallbackAfterMs: bad,
        contextPacket: { call_id: "call_bad", title: "Alert", opening_line: "Hi", fallback_after_ms: bad },
        onOutcome: (o) => outcomes.push(o),
      });
      vi.advanceTimersByTime(1_000);
      expect(outcomes).toEqual([]);
      const taken = takeVoiceCallRequest("server", "conv_bad");
      expect(taken?.outbound?.fallbackAfterMs).toBe(2_000);
      vi.advanceTimersByTime(1_000);
      expect(outcomes).toEqual(["fallback"]);
      expect(taken?.outbound?.signal?.aborted).toBe(true);
    }
  });
});
