// @vitest-environment jsdom
// A call pressed where there is no conversation yet (docs/assistant/voice.md 6.14): the press's audio waits for the
// conversation the page opens, however long that takes, and the conversation's page then has DIALING_TAKE_MS to start
// the call with it. Cancel, a refused start, a new press or the time running out close that audio and leave nothing to
// start; Cancel while the conversation is still being opened shows as hanging up until that start is over (the page
// test, chat/starter-call.test.tsx, sees that state).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setToken } from "../../lib/api";
import { takeVoiceCall } from "../../lib/voice-request";
import { runMbtAsync, type AsyncMbtModel } from "../../test/mbt-engine";
import type { VoiceContexts } from "./audio-contexts";
import { dial, DIALING_TAKE_MS, hangUp, takeDialing } from "./dialing";

const toasts = vi.hoisted(() => [] as string[]);
vi.mock("../../ui/atoms", () => ({ toast: (text: string) => void toasts.push(text) }));

const contexts = () => {
  const ctx = () => ({ close: vi.fn(async () => {}), resume: vi.fn(async () => {}) });
  return { capture: ctx(), player: ctx() } as unknown as VoiceContexts & { capture: { close: ReturnType<typeof vi.fn> } };
};

type Opened = { machine_id: string; session_id: string } | null;
const openings: ((c: Opened) => void)[] = [];

/** An `open` the test settles: what the page's start would answer, after as long as the test says. */
function opening() {
  let settle!: (c: Opened) => void;
  let wanted!: () => boolean;
  const open = vi.fn((w: () => boolean) => {
    wanted = w;
    return new Promise<Opened>((r) => {
      settle = r;
      openings.push(r);
    });
  });
  return { open, settle: (c: Opened) => settle(c), wanted: () => wanted() };
}

const flush = () => vi.advanceTimersByTimeAsync(0);

beforeEach(() => {
  vi.useFakeTimers();
  localStorage.clear();
  setToken("owner-a");
  toasts.length = 0;
});
afterEach(async () => {
  hangUp();
  // every start a test left on its way settles, so no call lingers into the next test
  for (const settle of openings.splice(0)) settle(null);
  await flush();
  setToken("");
  vi.useRealTimers();
});

describe("a call pressed before its conversation exists", () => {
  it("keeps the press's audio while the conversation takes longer than a hand-off's 20 s to open, then hands it over", async () => {
    const audio = contexts();
    const o = opening();
    dial("Persona", o.open, () => audio);
    expect(o.open).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(45_000); // a cold start of the conversation's computer
    expect(o.wanted()).toBe(true);
    o.settle({ machine_id: "server", session_id: "c1" });
    await flush();
    // the request counts from now: the page still has its full time
    await vi.advanceTimersByTimeAsync(DIALING_TAKE_MS - 1_000);
    expect(takeVoiceCall("server", "c1")).toBe(true);
    expect(takeDialing("server", "c1")).toBe(audio);
    expect(audio.capture.close).not.toHaveBeenCalled(); // the call owns it now
    expect(takeDialing("server", "c1")).toBeUndefined();
  });

  it("hands the audio only to the conversation it opened", async () => {
    const o = opening();
    const audio = contexts();
    dial("Persona", o.open, () => audio);
    o.settle({ machine_id: "server", session_id: "c1" });
    await flush();
    expect(takeDialing("server", "other")).toBeUndefined();
    expect(takeVoiceCall("server", "c1")).toBe(true); // as its page does, before it takes the audio
    expect(takeDialing("server", "c1")).toBe(audio);
  });

  it("hangs up while the conversation opens: no longer wanted, its audio closed once, nothing asked of the page after", async () => {
    const o = opening();
    const audio = contexts();
    const d = dial("Persona", o.open, () => audio);
    hangUp(d);
    expect(o.wanted()).toBe(false);
    expect(audio.capture.close).toHaveBeenCalledTimes(1);
    hangUp(d); // a second Cancel changes nothing
    expect(audio.capture.close).toHaveBeenCalledTimes(1);
    // the hub opened it all the same
    o.settle({ machine_id: "server", session_id: "c1" });
    await flush();
    expect(takeVoiceCall("server", "c1")).toBe(false);
    expect(takeDialing("server", "c1")).toBeUndefined();
  });

  it("takes its request back when cancelled on the conversation's page, so that page does not start it later", async () => {
    const o = opening();
    const audio = contexts();
    const d = dial("Persona", o.open, () => audio);
    o.settle({ machine_id: "server", session_id: "c1" });
    await flush();
    hangUp({ ...d, id: d.id - 1 }); // an earlier press's record ends nothing
    expect(audio.capture.close).not.toHaveBeenCalled();
    hangUp(d);
    expect(audio.capture.close).toHaveBeenCalledTimes(1);
    expect(takeVoiceCall("server", "c1")).toBe(false);
    expect(takeDialing("server", "c1")).toBeUndefined();
  });

  it("ends when the start is refused or fails", async () => {
    const refused = opening();
    const audio = contexts();
    dial("Persona", refused.open, () => audio);
    refused.settle(null);
    await flush();
    expect(audio.capture.close).toHaveBeenCalledTimes(1);
    expect(refused.wanted()).toBe(false);
    const failed = contexts();
    dial("Persona", () => Promise.reject(new Error("offline")), () => failed);
    await flush();
    expect(failed.capture.close).toHaveBeenCalledTimes(1);
  });

  it("ends, and says the call did not start, when the conversation's page never takes it", async () => {
    const o = opening();
    const audio = contexts();
    dial("Persona", o.open, () => audio);
    o.settle({ machine_id: "server", session_id: "c3" });
    await flush();
    expect(toasts).toEqual([]);
    await vi.advanceTimersByTimeAsync(DIALING_TAKE_MS + 1);
    expect(audio.capture.close).toHaveBeenCalledTimes(1);
    expect(takeDialing("server", "c3")).toBeUndefined();
    expect(takeVoiceCall("server", "c3")).toBe(false);
    expect(toasts).toHaveLength(1);
  });

  it("ends the call on its way when another is pressed, taking back the request of one already handed over", async () => {
    const first = contexts();
    const a = opening();
    dial("Persona", a.open, () => first);
    a.settle({ machine_id: "server", session_id: "c4" });
    await flush();
    // pressed again before c4's page took it: c4 must not start a call later without that press's audio
    const second = contexts();
    dial("Persona", opening().open, () => second);
    expect(first.capture.close).toHaveBeenCalledTimes(1);
    expect(takeVoiceCall("server", "c4")).toBe(false);
    expect(second.capture.close).not.toHaveBeenCalled();
  });

  it("aborts dialing, closes audio, and drops late open settlements when credentials change", async () => {
    const first = contexts();
    const a = opening();
    dial("Persona", a.open, () => first);

    setToken("owner-b");
    expect(a.wanted()).toBe(false);
    expect(first.capture.close).toHaveBeenCalledTimes(1);

    // Late resolution from the previous credential must not arm a voice request or leak audio.
    a.settle({ machine_id: "server", session_id: "c-stale" });
    await flush();
    expect(takeVoiceCall("server", "c-stale")).toBe(false);
    expect(takeDialing("server", "c-stale")).toBeUndefined();
    await vi.advanceTimersByTimeAsync(DIALING_TAKE_MS + 1);
    expect(toasts).toEqual([]);
  });

  it("revokes an already-opened dialing handoff and cancels its timeout on credential change", async () => {
    const audio = contexts();
    const o = opening();
    dial("Persona", o.open, () => audio);
    o.settle({ machine_id: "server", session_id: "c-open" });
    await flush();

    setToken("owner-b");
    expect(audio.capture.close).toHaveBeenCalledTimes(1);
    expect(takeVoiceCall("server", "c-open")).toBe(false);
    expect(takeDialing("server", "c-open")).toBeUndefined();
    await vi.advanceTimersByTimeAsync(DIALING_TAKE_MS + 1);
    expect(toasts).toEqual([]);
  });

  it("preserves audio, voice-request, and credential-switch invariants across seeded interleavings", async () => {
    type PendingOpen = {
      dialId: number;
      owner: string;
      audio: ReturnType<typeof contexts>;
      wanted: () => boolean;
      resolve: (c: Opened) => void;
      reject: (e: unknown) => void;
      settled: boolean;
    };

    type RefDial = {
      id: number;
      owner: string;
      mid?: string;
      sid?: string;
      ending: boolean;
      openedAt?: number;
      audio: ReturnType<typeof contexts>;
      audioClosed: boolean;
      audioTaken: boolean;
    };

    type RefState = {
      owner: string;
      now: number;
      current: RefDial | null;
      allDials: RefDial[];
      pendingOpens: PendingOpen[];
      armedRequest: { mid: string; sid: string } | null;
      toastCount: number;
      nextSession: number;
    };

    type Action =
      | { kind: "dial" }
      | { kind: "settle-open"; dialId: number; outcome: "ok" | "null" | "reject"; sid: string }
      | { kind: "hangup"; stale: boolean }
      | { kind: "take"; match: boolean }
      | { kind: "tick"; ms: number }
      | { kind: "switch-owner" };

    type Observed = {
      wantedOk: boolean;
      audioCloseOk: boolean;
      takeOk: boolean;
      toastCount: number;
      expectedToasts: number;
    };

    const cov = {
      dialReplacedOpening: 0,
      dialReplacedOpened: 0,
      hangupOpening: 0,
      hangupOpened: 0,
      takeMatched: 0,
      takeMismatched: 0,
      timeoutFired: 0,
      switchWhileOpening: 0,
      switchWhileOpened: 0,
      lateOpenAfterSwitch: 0,
      lateOpenAfterHangup: 0,
      lateOpenAfterReplace: 0,
    };

    const OWNERS = ["owner-a", "owner-b"] as const;
    const SIDS = ["s1", "s2"] as const;
    let activeState: RefState | null = null;

    const closeRefAudio = (d: RefDial) => {
      if (!d.audioClosed && !d.audioTaken) {
        d.audioClosed = true;
      }
    };

    const model: AsyncMbtModel<RefState, Action, Observed> = {
      name: "voice-dialing-fencing",
      initial: () => {
        hangUp();
        toasts.length = 0;
        setToken("owner-a");
        activeState = {
          owner: "owner-a",
          now: 0,
          current: null,
          allDials: [],
          pendingOpens: [],
          armedRequest: null,
          toastCount: 0,
          nextSession: 0,
        };
        return activeState;
      },
      actions: (s, rng) => {
        const list: Action[] = [];
        const openPending = s.pendingOpens.filter((p) => !p.settled);

        if (openPending.length < 4) {
          list.push({ kind: "dial" }, { kind: "dial" }, { kind: "dial" });
        }
        if (openPending.length > 0) {
          for (let i = 0; i < 6; i++) {
            const p = rng.pick(openPending);
            const outcome = rng.pick(["ok", "ok", "ok", "null", "reject"] as const);
            list.push({ kind: "settle-open", dialId: p.dialId, outcome, sid: rng.pick(SIDS) });
          }
        }
        if (s.current) {
          list.push({ kind: "hangup", stale: false }, { kind: "hangup", stale: false }, { kind: "hangup", stale: true });
          list.push({ kind: "take", match: true }, { kind: "take", match: true }, { kind: "take", match: false });
          list.push({ kind: "tick", ms: rng.pick([5_000, 15_000, DIALING_TAKE_MS + 10] as const) });
        }
        list.push({ kind: "switch-owner" }, { kind: "switch-owner" });
        return list;
      },
      step: async (s, action) => {
        let takeOk = true;

        if (action.kind === "dial") {
          if (s.current) {
            if (s.current.sid) {
              cov.dialReplacedOpened++;
              closeRefAudio(s.current);
              s.armedRequest = null;
            } else {
              cov.dialReplacedOpening++;
              closeRefAudio(s.current);
            }
          }
          const audio = contexts();
          let resolveOpen!: (c: Opened) => void;
          let rejectOpen!: (e: unknown) => void;
          let wantedFn!: () => boolean;
          const d = dial(
            "Persona",
            (w) => {
              wantedFn = w;
              return new Promise<Opened>((res, rej) => {
                resolveOpen = res;
                rejectOpen = rej;
              });
            },
            () => audio,
          );
          const ref: RefDial = {
            id: d.id,
            owner: s.owner,
            ending: false,
            audio,
            audioClosed: false,
            audioTaken: false,
          };
          s.current = ref;
          s.allDials.push(ref);
          s.pendingOpens.push({
            dialId: d.id,
            owner: s.owner,
            audio,
            wanted: wantedFn,
            resolve: resolveOpen,
            reject: rejectOpen,
            settled: false,
          });
        } else if (action.kind === "settle-open") {
          const pending = s.pendingOpens.find((p) => p.dialId === action.dialId)!;
          pending.settled = true;
          const isCurrent = s.current?.id === pending.dialId;
          const stillWanted = isCurrent && !s.current!.ending && s.current!.owner === s.owner;

          if (!isCurrent) {
            if (pending.owner !== s.owner) cov.lateOpenAfterSwitch++;
            else cov.lateOpenAfterReplace++;
          } else if (s.current!.ending) {
            cov.lateOpenAfterHangup++;
          }

          if (action.outcome === "ok") {
            if (stillWanted) {
              s.current!.mid = "server";
              s.current!.sid = action.sid;
              s.current!.openedAt = s.now;
              s.armedRequest = { mid: "server", sid: action.sid };
            } else if (isCurrent) {
              closeRefAudio(s.current!);
              s.current = null;
            }
            pending.resolve({ machine_id: "server", session_id: action.sid });
          } else if (action.outcome === "null") {
            if (isCurrent) {
              closeRefAudio(s.current!);
              s.current = null;
            }
            pending.resolve(null);
          } else {
            if (isCurrent) {
              closeRefAudio(s.current!);
              s.current = null;
            }
            pending.reject(new Error("open failed"));
          }
          await flush();
        } else if (action.kind === "hangup") {
          if (action.stale) {
            hangUp(s.current ? { id: s.current.id - 1, label: "old", since: 0 } : null);
          } else if (s.current && !s.current.ending) {
            closeRefAudio(s.current);
            if (s.current.sid) {
              cov.hangupOpened++;
              s.armedRequest = null;
              s.current = null;
            } else {
              cov.hangupOpening++;
              s.current.ending = true;
            }
            hangUp();
          }
        } else if (action.kind === "take") {
          const cur = s.current;
          const targetSid = action.match && cur?.sid ? cur.sid : "other-sid";
          const gotAudio = takeDialing("server", targetSid);
          if (cur && cur.sid && targetSid === cur.sid && cur.owner === s.owner) {
            cov.takeMatched++;
            const gotReq = takeVoiceCall("server", targetSid);
            takeOk = gotAudio === cur.audio && gotReq === true;
            cur.audioTaken = true;
            s.armedRequest = null;
            s.current = null;
          } else {
            cov.takeMismatched++;
            takeOk = gotAudio === undefined;
          }
        } else if (action.kind === "tick") {
          s.now += action.ms;
          if (s.current && s.current.sid && s.current.openedAt !== undefined && s.now - s.current.openedAt >= DIALING_TAKE_MS) {
            cov.timeoutFired++;
            closeRefAudio(s.current);
            s.armedRequest = null;
            s.current = null;
            s.toastCount++;
          }
          await vi.advanceTimersByTimeAsync(action.ms);
        } else if (action.kind === "switch-owner") {
          const nextOwner = s.owner === OWNERS[0] ? OWNERS[1] : OWNERS[0];
          if (s.current) {
            if (s.current.sid) cov.switchWhileOpened++;
            else cov.switchWhileOpening++;
            closeRefAudio(s.current);
            s.armedRequest = null;
            s.current = null;
          }
          s.owner = nextOwner;
          setToken(nextOwner);
          await flush();
        }

        // Verify wanted() and audio close counts on all dials.
        let wantedOk = true;
        for (const p of s.pendingOpens) {
          const expectedWanted = Boolean(s.current && s.current.id === p.dialId && !s.current.ending && s.current.owner === s.owner);
          if (p.wanted() !== expectedWanted) wantedOk = false;
        }
        let audioCloseOk = true;
        for (const d of s.allDials) {
          const expectedCloses = d.audioClosed ? 1 : 0;
          if (d.audio.capture.close.mock.calls.length !== expectedCloses) audioCloseOk = false;
        }
        // When no request is armed, no session should have a lingering voice request.
        if (!s.armedRequest) {
          for (const sid of SIDS) {
            if (takeVoiceCall("server", sid)) takeOk = false;
          }
        }

        return {
          state: s,
          observed: {
            wantedOk,
            audioCloseOk,
            takeOk,
            toastCount: toasts.length,
            expectedToasts: s.toastCount,
          },
        };
      },
      invariants: ({ observed }) => {
        const errs: string[] = [];
        if (!observed.wantedOk) errs.push("wanted() disagreed with reference state");
        if (!observed.audioCloseOk) errs.push("audio close count disagreed with reference state");
        if (!observed.takeOk) errs.push("takeDialing / takeVoiceCall disagreed with reference state");
        if (observed.toastCount !== observed.expectedToasts) {
          errs.push(`toast count mismatch: actual=${observed.toastCount} expected=${observed.expectedToasts}`);
        }
        return errs;
      },
    };

    for (let seed = 1; seed <= 80; seed++) {
      try {
        const res = await runMbtAsync(model, seed, { steps: 50 });
        if (!res.ok) {
          throw new Error(`seed=${seed} step=${res.violation?.stepIndex} action=${JSON.stringify(res.violation?.action)}: ${res.violation?.message}`);
        }
      } finally {
        const current = activeState as RefState | null;
        if (current) {
          hangUp();
          for (const p of current.pendingOpens) {
            if (!p.settled) {
              p.settled = true;
              p.resolve(null);
            }
          }
          await flush();
          for (const sid of SIDS) takeVoiceCall("server", sid);
          activeState = null;
        }
      }
    }

    expect(cov.dialReplacedOpening).toBeGreaterThan(0);
    expect(cov.dialReplacedOpened).toBeGreaterThan(0);
    expect(cov.hangupOpening).toBeGreaterThan(0);
    expect(cov.hangupOpened).toBeGreaterThan(0);
    expect(cov.takeMatched).toBeGreaterThan(0);
    expect(cov.takeMismatched).toBeGreaterThan(0);
    expect(cov.timeoutFired).toBeGreaterThan(0);
    expect(cov.switchWhileOpening).toBeGreaterThan(0);
    expect(cov.switchWhileOpened).toBeGreaterThan(0);
    expect(cov.lateOpenAfterSwitch).toBeGreaterThan(0);
    expect(cov.lateOpenAfterHangup).toBeGreaterThan(0);
    expect(cov.lateOpenAfterReplace).toBeGreaterThan(0);
  });
});
