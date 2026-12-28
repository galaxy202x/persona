import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DesktopBridge, DesktopMeetingTranscriptionEvent } from "../../../lib/desktop-types";
import { runMbtAsync } from "../../../test/mbt-engine";
import { DeviceMeetingController, type LiveSegment } from "./device-recorder";
import type { Recording } from "./recorder";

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

async function flush(): Promise<void> {
  for (let i = 0; i < 8; i++) await Promise.resolve();
}

function createBridgeMock() {
  const listeners = new Set<(event: DesktopMeetingTranscriptionEvent) => void>();
  const bridge: Partial<DesktopBridge> = {
    version: 1,
    platform: "darwin",
    deviceName: "Persona desktop",
    meetingTranscribeSupported: () => true,
    startMeetingTranscription: vi.fn(async () => ({ ok: true as const })),
    pauseMeetingTranscription: vi.fn(),
    stopMeetingTranscription: vi.fn(() => {
      for (const l of [...listeners]) l({ type: "ended" });
    }),
    cancelMeetingTranscription: vi.fn(),
    onMeetingTranscriptionEvent: vi.fn((cb: (event: DesktopMeetingTranscriptionEvent) => void) => {
      listeners.add(cb);
      return () => {
        listeners.delete(cb);
      };
    }),
  };

  return {
    bridge: bridge as DesktopBridge,
    emit: (event: DesktopMeetingTranscriptionEvent) => {
      for (const l of [...listeners]) l(event);
    },
    emitDirect: (cb: (event: DesktopMeetingTranscriptionEvent) => void, event: DesktopMeetingTranscriptionEvent) => {
      cb(event);
    },
  };
}

interface PendingUpload {
  id: string;
  body: Record<string, unknown>;
  d: Deferred<{ transcription?: string; transcription_problem?: string; stop?: boolean }>;
  settled: boolean;
}

interface PendingLive {
  id: string;
  body: { from: number; segments: LiveSegment[] };
  d: Deferred<{ next: number; attendance?: string; fed?: number; problem?: string }>;
  settled: boolean;
}

interface TimerEntry {
  id: number;
  f: () => void;
  ms: number;
  cleared: boolean;
}

beforeEach(() => vi.resetModules());
afterEach(() => vi.unstubAllGlobals());

describe("DeviceMeetingController and recorder.ts generation fencing", () => {
  it("ignores a late { stop: true } periodic upload from a disposed recording so it cannot kill the next recording", async () => {
    const mock = createBridgeMock();
    vi.stubGlobal("window", {
      personaDesktop: mock.bridge,
      addEventListener: () => {},
      removeEventListener: () => {},
    });
    vi.stubGlobal("navigator", { language: "en-US" });

    const uploads: PendingUpload[] = [];
    const timers: TimerEntry[] = [];
    let nextTimerId = 1;
    let nextId = 1;
    let clockNow = 1_764_000_000_000;

    const r = await import("./recorder");
    r.setRecorderDeps({
      openAudio: vi.fn(async () => {
        throw new Error("hub audio unused");
      }),
      openSocket: vi.fn(() => {
        throw new Error("hub socket unused");
      }),
      upload: vi.fn((id: string, body: Record<string, unknown>) => {
        const d = deferred<{ transcription?: string; stop?: boolean }>();
        uploads.push({ id, body, d, settled: false });
        return d.promise;
      }),
      postLive: vi.fn(async (_id, body) => ({ next: body.from + body.segments.length })),
      now: () => clockNow,
      uuid: () => `rec-${nextId++}`,
      setTimer: (f: () => void, ms: number) => {
        const entry: TimerEntry = { id: nextTimerId++, f, ms, cleared: false };
        timers.push(entry);
        return entry.id;
      },
      clearTimer: (id: unknown) => {
        const entry = timers.find((t) => t.id === id);
        if (entry) entry.cleared = true;
      },
    });

    // Start Recording 1 (rec-1) and resolve its initial create upload.
    const start1 = r.startRecording("mic", "Meeting 1", "device");
    expect(uploads).toHaveLength(1);
    uploads[0].settled = true;
    uploads[0].d.resolve({ transcription: "device" });
    await start1;

    mock.emit({ type: "ready" });
    expect(r.recording()?.id).toBe("rec-1");
    expect(r.recording()?.phase).toBe("recording");

    // Trigger the 30s periodic upload timer for rec-1, leaving that upload in flight.
    const uploadTimer = timers.find((t) => !t.cleared && t.ms === 30_000)!;
    expect(uploadTimer).toBeDefined();
    uploadTimer.f();
    expect(uploads).toHaveLength(2);
    const stalePeriodicUpload = uploads[1];
    expect(stalePeriodicUpload.id).toBe("rec-1");

    // Stop and clear rec-1, disposing controller 1 while its 30s periodic upload is still pending.
    const stop1 = r.stopRecording();
    await flush();
    const finalUpload1 = uploads[2];
    expect(finalUpload1.id).toBe("rec-1");
    finalUpload1.settled = true;
    finalUpload1.d.resolve({ transcription: "device" });
    await stop1;
    expect(r.recording()?.phase).toBe("ended");
    r.clearRecording();
    expect(r.recording()).toBeNull();

    // Start Recording 2 (rec-2) and transition it to live recording.
    const start2 = r.startRecording("mic", "Meeting 2", "device");
    const createUpload2 = uploads[3];
    expect(createUpload2.id).toBe("rec-2");
    createUpload2.settled = true;
    createUpload2.d.resolve({ transcription: "device" });
    await start2;
    mock.emit({ type: "ready" });
    expect(r.recording()?.id).toBe("rec-2");
    expect(r.recording()?.phase).toBe("recording");

    // Now rec-1's stale periodic upload resolves late with { stop: true }.
    stalePeriodicUpload.settled = true;
    stalePeriodicUpload.d.resolve({ stop: true });
    await flush();

    // rec-2 MUST stay alive and untouched!
    expect(r.recording()?.id).toBe("rec-2");
    expect(r.recording()?.phase).toBe("recording");
    expect(r.recording()?.endedElsewhere).toBeUndefined();
  });

  it("suppresses endedElsewhere on DeviceMeetingController once disposed or ending", async () => {
    const mock = createBridgeMock();
    const uploads: PendingUpload[] = [];
    const timers: TimerEntry[] = [];
    let nextTimerId = 1;
    let recState: Recording | null = null;
    const endedElsewhere = vi.fn();

    const ctrl = new DeviceMeetingController(
      {
        setInitial: (rec) => {
          recState = rec;
        },
        patch: (p) => {
          if (recState) recState = { ...recState, ...p };
        },
        meter: vi.fn(),
        state: () => recState,
        guard: vi.fn(),
        endedElsewhere,
      },
      {
        bridge: () => mock.bridge,
        upload: vi.fn((id, body) => {
          const d = deferred<{ transcription?: string; stop?: boolean }>();
          uploads.push({ id, body, d, settled: false });
          return d.promise;
        }),
        postLive: vi.fn(async () => ({ next: 0 })),
        now: () => 1_764_000_000_000,
        uuid: () => "ctrl-1",
        language: () => "en-US",
        setTimer: (f, ms) => {
          const e: TimerEntry = { id: nextTimerId++, f, ms, cleared: false };
          timers.push(e);
          return e.id;
        },
        clearTimer: (id) => {
          const e = timers.find((t) => t.id === id);
          if (e) e.cleared = true;
        },
      },
    );

    const startP = ctrl.start("Solo");
    uploads[0].settled = true;
    uploads[0].d.resolve({ transcription: "device" });
    await startP;
    mock.emit({ type: "ready" });

    // Fire 30s upload timer, then dispose controller before upload resolves.
    const upTimer = timers.find((t) => !t.cleared && t.ms === 30_000)!;
    upTimer.f();
    const pendingPeriodic = uploads[1];
    ctrl.dispose();

    pendingPeriodic.settled = true;
    pendingPeriodic.d.resolve({ stop: true });
    await flush();

    expect(endedElsewhere).not.toHaveBeenCalled();
  });

  it("ignores helper events when another controller has taken ownership of the shared desktop bridge", async () => {
    let capturedCbA: ((event: DesktopMeetingTranscriptionEvent) => void) | null = null;
    const bridge: Partial<DesktopBridge> = {
      version: 1,
      platform: "darwin",
      deviceName: "Persona desktop",
      meetingTranscribeSupported: () => true,
      startMeetingTranscription: vi.fn(async () => ({ ok: true as const })),
      stopMeetingTranscription: vi.fn(),
      cancelMeetingTranscription: vi.fn(),
      onMeetingTranscriptionEvent: vi.fn((cb: (event: DesktopMeetingTranscriptionEvent) => void) => {
        if (!capturedCbA) capturedCbA = cb;
        return () => {};
      }),
    };

    const stateBox: { current: Recording | null } = { current: null };
    const patchA = vi.fn((p: Partial<Recording>) => {
      if (stateBox.current) stateBox.current = { ...stateBox.current, ...p };
    });
    const makeCtrl = (id: string, patchFn: (p: Partial<Recording>) => void) =>
      new DeviceMeetingController(
        {
          setInitial: (rec) => {
            stateBox.current = rec;
          },
          patch: patchFn,
          meter: vi.fn(),
          state: () => stateBox.current,
          guard: vi.fn(),
        },
        {
          bridge: () => bridge as DesktopBridge,
          upload: vi.fn(async () => ({ transcription: "device" })),
          postLive: vi.fn(async () => ({ next: 1 })),
          now: () => 1_764_000_000_000,
          uuid: () => id,
          language: () => "en-US",
          setTimer: () => 1,
          clearTimer: () => {},
        },
      );

    const ctrlA = makeCtrl("rec-a", patchA);
    await ctrlA.start("A");
    // Controller B takes over the same singleton DesktopBridge while ctrlA's listener was somehow still invoked.
    const ctrlB = makeCtrl("rec-b", (p) => {
      if (stateBox.current) stateBox.current = { ...stateBox.current, ...p };
    });
    await ctrlB.start("B");
    patchA.mockClear();

    // Stale event delivered to ctrlA's old callback must be dropped completely.
    capturedCbA!({ type: "line", start: 1, end: 2, text: "Leaked from A" });
    capturedCbA!({ type: "error", code: "audio-capture" });
    await flush();

    expect(patchA).not.toHaveBeenCalled();
    expect(stateBox.current?.id).toBe("rec-b");
    expect(stateBox.current?.lines).toEqual([]);
    expect(stateBox.current?.error).toBeNull();
    ctrlA.dispose();
    ctrlB.dispose();
  });

  it("MBT: isolates consecutive device recordings across interleaved uploads, {stop:true} replies, live gaps, and teardown", async () => {
    const cov = {
      staleStopDroppedWhileNextLive: 0,
      freshStopEndedActive: 0,
      attendRecoveryStopDropped: 0,
      consecutiveRecordingsStarted: 0,
      linesDeliveredToActive: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      vi.resetModules();
      const mock = createBridgeMock();
      vi.stubGlobal("window", {
        personaDesktop: mock.bridge,
        addEventListener: () => {},
        removeEventListener: () => {},
      });
      vi.stubGlobal("navigator", { language: "en-US" });

      const uploads: PendingUpload[] = [];
      const lives: PendingLive[] = [];
      const timers: TimerEntry[] = [];
      let nextTimerId = 1;
      let nextRecNum = 1;
      let clockNow = 1_764_000_000_000;
      let lineSeq = 1;

      const r = await import("./recorder");
      r.setRecorderDeps({
        openAudio: vi.fn(async () => {
          throw new Error("hub audio unused");
        }),
        openSocket: vi.fn(() => {
          throw new Error("hub socket unused");
        }),
        upload: vi.fn((id: string, body: Record<string, unknown>) => {
          const d = deferred<{ transcription?: string; stop?: boolean }>();
          uploads.push({ id, body, d, settled: false });
          return d.promise;
        }),
        postLive: vi.fn((id: string, body: { from: number; segments: LiveSegment[] }) => {
          const d = deferred<{ next: number; attendance?: string; fed?: number; problem?: string }>();
          lives.push({ id, body, d, settled: false });
          return d.promise;
        }),
        now: () => (clockNow += 1000),
        uuid: () => `rec-${seed}-${nextRecNum++}`,
        setTimer: (f: () => void, ms: number) => {
          const entry: TimerEntry = { id: nextTimerId++, f, ms, cleared: false };
          timers.push(entry);
          return entry.id;
        },
        clearTimer: (id: unknown) => {
          const entry = timers.find((t) => t.id === id);
          if (entry) entry.cleared = true;
        },
      });

      const liveStoppedIds = new Set<string>();
      const freshStopAllowed = new Set<string>();

      type Action =
        | { type: "start" }
        | { type: "emitReady" }
        | { type: "emitLine" }
        | { type: "firePeriodicUpload" }
        | { type: "stopAndClear" }
        | { type: "cancelAndClear" }
        | { type: "settleUpload"; idx: number; stop: boolean }
        | { type: "settleLive"; idx: number; notAttending: boolean };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "DeviceRecorder.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const rec = r.recording();
            const openUploads = uploads.filter((u) => !u.settled);
            const openLives = lives.filter((l) => !l.settled);
            const hasPeriodicTimer = timers.some((t) => !t.cleared && t.ms === 30_000);
            const choices: Action[] = [];

            if (!rec || rec.phase === "ended" || rec.phase === "failed") {
              choices.push({ type: "start" }, { type: "start" }, { type: "start" });
            } else if (rec.phase === "starting") {
              choices.push({ type: "emitReady" }, { type: "emitReady" }, { type: "cancelAndClear" });
            } else if (rec.phase === "recording") {
              choices.push({ type: "emitLine" }, { type: "stopAndClear" });
              if (hasPeriodicTimer) choices.push({ type: "firePeriodicUpload" }, { type: "firePeriodicUpload" });
            } else if (rec.phase === "ending") {
              // Complete ending by settling uploads.
            }

            if (openUploads.length > 0) {
              const idx = rng.int(openUploads.length);
              choices.push(
                { type: "settleUpload", idx, stop: false },
                { type: "settleUpload", idx, stop: false },
                { type: "settleUpload", idx, stop: true },
              );
            }
            if (openLives.length > 0) {
              const idx = rng.int(openLives.length);
              choices.push(
                { type: "settleLive", idx, notAttending: false },
                { type: "settleLive", idx, notAttending: true },
              );
            }
            return choices.length > 0 ? choices : [{ type: "start" }];
          },
          step: async (state, action) => {
            const rec = r.recording();
            if (action.type === "start") {
              if (rec && (rec.phase === "ended" || rec.phase === "failed")) {
                r.clearRecording();
              }
              if (!r.recording()) {
                void r.startRecording("mic", `Meet ${nextRecNum}`, "device");
                await flush();
                // Resolve initial create upload right away so we reach starting/recording fast.
                const createUp = uploads.find((u) => !u.settled && u.id === r.recording()?.id && u.body.complete === false);
                if (createUp) {
                  createUp.settled = true;
                  createUp.d.resolve({ transcription: "device" });
                  await flush();
                }
                if (nextRecNum > 2) cov.consecutiveRecordingsStarted += 1;
              }
            } else if (action.type === "emitReady") {
              mock.emit({ type: "ready" });
              await flush();
            } else if (action.type === "emitLine") {
              const active = r.recording();
              if (active && active.phase === "recording") {
                const n = lineSeq++;
                mock.emit({ type: "line", start: n, end: n + 1, text: `Line-${active.id}-${n}` });
                await flush();
                cov.linesDeliveredToActive += 1;
              }
            } else if (action.type === "firePeriodicUpload") {
              const activeTimers = timers.filter((t) => !t.cleared && t.ms === 30_000);
              const timer = activeTimers.at(-1);
              if (timer) {
                timer.cleared = true;
                timer.f();
                await flush();
              }
            } else if (action.type === "stopAndClear") {
              const active = r.recording();
              if (active && active.phase === "recording") {
                liveStoppedIds.add(active.id);
                let stopDone = false;
                const stopP = r.stopRecording().finally(() => {
                  stopDone = true;
                });
                for (let turn = 0; turn < 8 && !stopDone; turn++) {
                  await flush();
                  for (const l of lives.filter((x) => !x.settled && x.id === active.id)) {
                    l.settled = true;
                    l.d.resolve({ next: l.body.from + l.body.segments.length });
                  }
                  for (const u of uploads.filter((x) => !x.settled && x.id === active.id && x.body.complete === true)) {
                    u.settled = true;
                    u.d.resolve({ transcription: "device" });
                  }
                  for (const t of timers.filter((x) => !x.cleared && (x.ms === 3_500 || x.ms === 4_000))) {
                    t.cleared = true;
                    t.f();
                  }
                }
                await stopP;
                r.clearRecording();
              }
            } else if (action.type === "cancelAndClear") {
              const active = r.recording();
              if (active && active.phase === "starting") {
                liveStoppedIds.add(active.id);
                r.cancelStartingRecording();
                r.clearRecording();
              }
            } else if (action.type === "settleUpload") {
              const openUploads = uploads.filter((u) => !u.settled);
              if (openUploads.length > 0) {
                const pick = openUploads[action.idx % openUploads.length];
                const activeBefore = r.recording();
                const isStale = !activeBefore || activeBefore.id !== pick.id || activeBefore.phase !== "recording";
                if (!isStale && action.stop && pick.body.complete === false) {
                  freshStopAllowed.add(pick.id);
                }
                pick.settled = true;
                pick.d.resolve(action.stop ? { stop: true } : { transcription: "device" });
                await flush();
                if (action.stop) {
                  if (isStale && activeBefore && activeBefore.phase === "recording" && activeBefore.id !== pick.id) {
                    if (liveStoppedIds.has(pick.id)) cov.staleStopDroppedWhileNextLive += 1;
                    else cov.attendRecoveryStopDropped += 1;
                  } else if (!isStale && pick.body.complete === false) {
                    cov.freshStopEndedActive += 1;
                  }
                }
              }
            } else if (action.type === "settleLive") {
              const openLives = lives.filter((l) => !l.settled);
              if (openLives.length > 0) {
                const pick = openLives[action.idx % openLives.length];
                pick.settled = true;
                if (action.notAttending) {
                  pick.d.reject({ status: 409, code: "not_attending" });
                } else {
                  pick.d.resolve({ next: pick.body.from + pick.body.segments.length });
                }
                await flush();
              }
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            const active = r.recording();
            if (active) {
              if (active.endedElsewhere && !freshStopAllowed.has(active.id)) {
                violations.push(`active recording ${active.id} was falsely endedElsewhere by a stale recording's stop response`);
              }
              for (const line of active.lines) {
                if (!line.text.startsWith(`Line-${active.id}-`)) {
                  violations.push(`foreign caption "${line.text}" leaked into recording ${active.id}`);
                }
              }
            }
            return violations;
          },
        },
        seed,
        { steps: 25 },
      );

      expect(result.ok, result.violation ? result.violation.message : undefined).toBe(true);
    }

    expect(cov.staleStopDroppedWhileNextLive).toBeGreaterThan(0);
    expect(cov.freshStopEndedActive).toBeGreaterThan(0);
    expect(cov.consecutiveRecordingsStarted).toBeGreaterThan(0);
    expect(cov.linesDeliveredToActive).toBeGreaterThan(0);
  });
});
