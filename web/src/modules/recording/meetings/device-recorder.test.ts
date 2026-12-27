// On-device Mac meeting transcription controller tests: bridge detection, PUT /recordings/{id} device-mode creation,
// POST /recordings/{id}/live batching / gap recovery / retries (matching iOS MeetingLive), and complete+ended_at upload.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DesktopBridge, DesktopMeetingTranscriptionEvent } from "../../../lib/desktop-types";
import { desktopMeetingTranscriptionSupported, DeviceMeetingController, MAX_LIVE_BATCH, normalizeMeetingLanguage, type LiveSegment } from "./device-recorder";
import type { Recording } from "./recorder";

const settle = async () => {
  for (let i = 0; i < 6; i++) await new Promise((r) => setTimeout(r, 0));
};

function createBridgeMock(supported = true) {
  let listener: ((event: DesktopMeetingTranscriptionEvent) => void) | null = null;
  const startedWith: Array<{ readonly lang?: string } | undefined> = [];
  const pausedCalls: boolean[] = [];
  let stopCount = 0;
  let cancelCount = 0;
  let startResult: { readonly ok: boolean; readonly error?: "not-allowed" | "speech-denied" | "audio-capture" | "model-unavailable" | "unavailable" | "failed" } = { ok: true };

  const bridge: Partial<DesktopBridge> = {
    version: 1,
    platform: "darwin",
    deviceName: "Persona desktop",
    meetingTranscribeSupported: () => supported,
    startMeetingTranscription: vi.fn(async (opts) => {
      startedWith.push(opts);
      return startResult;
    }),
    pauseMeetingTranscription: vi.fn((paused: boolean) => {
      pausedCalls.push(paused);
    }),
    stopMeetingTranscription: vi.fn(() => {
      stopCount += 1;
    }),
    cancelMeetingTranscription: vi.fn(() => {
      cancelCount += 1;
    }),
    onMeetingTranscriptionEvent: vi.fn((cb: (event: DesktopMeetingTranscriptionEvent) => void) => {
      listener = cb;
      return () => {
        if (listener === cb) listener = null;
      };
    }),
  };

  return {
    bridge: bridge as DesktopBridge,
    emit: (event: DesktopMeetingTranscriptionEvent) => listener?.(event),
    hasListener: () => listener !== null,
    startedWith,
    pausedCalls,
    get stopCount() {
      return stopCount;
    },
    get cancelCount() {
      return cancelCount;
    },
    setStartResult: (r: typeof startResult) => {
      startResult = r;
    },
  };
}

function createHarness() {
  const uploads: Array<{ id: string; body: Record<string, unknown>; opts?: { keepalive?: boolean } }> = [];
  const livePosts: Array<{ id: string; body: { from: number; segments: LiveSegment[] } }> = [];
  const timers: Array<{ id: number; f: () => void; ms: number; cleared: boolean }> = [];
  let nextTimerId = 1;
  let clockNow = 1_764_000_000_000;
  const serverLive: LiveSegment[] = [];

  const openAudio = vi.fn(async () => {
    throw new Error("hub audio must not open in device mode");
  });
  const openSocket = vi.fn(() => {
    throw new Error("hub websocket must not open in device mode");
  });
  const upload = vi.fn(async (id: string, body: Record<string, unknown>, opts?: { keepalive?: boolean }) => {
    uploads.push({ id, body, opts });
    return { transcription: "device" };
  });
  const postLive = vi.fn(async (id: string, body: { from: number; segments: LiveSegment[] }) => {
    livePosts.push({ id, body });
    const fresh = body.segments.slice(Math.min(Math.max(0, serverLive.length - body.from), body.segments.length));
    serverLive.push(...fresh);
    return { next: serverLive.length, attendance: "notes", fed: 0 };
  });

  const deps = {
    openAudio,
    openSocket,
    upload,
    postLive,
    now: () => clockNow,
    uuid: () => "0d3c2b1a-0000-4000-8000-000000000042",
    setTimer: (f: () => void, ms: number) => {
      const entry = { id: nextTimerId++, f, ms, cleared: false };
      timers.push(entry);
      return entry.id;
    },
    clearTimer: (id: unknown) => {
      const entry = timers.find((t) => t.id === id);
      if (entry) entry.cleared = true;
    },
  };

  return {
    deps,
    uploads,
    livePosts,
    timers,
    serverLive,
    advanceNow: (ms: number) => {
      clockNow += ms;
    },
  };
}

beforeEach(() => vi.resetModules());
afterEach(() => vi.unstubAllGlobals());

describe("desktop meeting transcription detection and language normalization", () => {
  it("detects desktop meeting bridge availability strictly", () => {
    expect(desktopMeetingTranscriptionSupported(undefined)).toBe(false);
    expect(desktopMeetingTranscriptionSupported({ version: 1 } as DesktopBridge)).toBe(false);
    expect(desktopMeetingTranscriptionSupported(createBridgeMock(false).bridge)).toBe(false);
    expect(desktopMeetingTranscriptionSupported(createBridgeMock(true).bridge)).toBe(true);
  });

  it("normalizes Chinese and default locales", () => {
    expect(normalizeMeetingLanguage("zh-Hans-CN")).toBe("zh-CN");
    expect(normalizeMeetingLanguage("zh")).toBe("zh-CN");
    expect(normalizeMeetingLanguage("zh-Hant-TW")).toBe("zh-TW");
    expect(normalizeMeetingLanguage("en-US")).toBe("en-US");
    expect(normalizeMeetingLanguage("")).toBe("zh-CN");
  });
});

describe("device-mode meeting recorder", () => {
  it("creates a device-mode recording, streams lines to POST /live, and finishes with complete + ended_at", async () => {
    const mock = createBridgeMock(true);
    vi.stubGlobal("window", {
      personaDesktop: mock.bridge,
      addEventListener: () => {},
      removeEventListener: () => {},
    });
    vi.stubGlobal("navigator", { language: "zh-Hans" });

    const h = createHarness();
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);

    await r.startRecording("mic", "Mac端上转写自测", "device");
    expect(h.deps.openAudio).not.toHaveBeenCalled();
    expect(h.deps.openSocket).not.toHaveBeenCalled();
    expect(h.uploads).toHaveLength(1);
    expect(h.uploads[0].body).toMatchObject({
      device: "computer",
      kind: "meeting",
      transcription: "device",
      room: { attendance: "notes" },
      title: "Mac端上转写自测",
      language: "zh-CN",
      segments: [],
      bookmarks: [],
      complete: false,
    });
    expect(h.uploads[0].body.ended_at).toBeUndefined();
    expect(mock.startedWith).toEqual([{ lang: "zh-CN" }]);
    expect(r.recording()?.phase).toBe("starting");

    mock.emit({ type: "ready" });
    expect(r.recording()?.phase).toBe("recording");
    expect(r.recording()?.transcription).toBe("device");
    expect(r.recording()?.link).toBe("live");

    mock.emit({ type: "level", rms: 0.62 });
    expect(r.meterLevel.current).toBe(0.62);

    mock.emit({ type: "interim", start: 0.2, end: 1.4, text: "大家好，今天讨论" });
    expect(r.recording()?.interim).toEqual({ start: 0.2, text: "大家好，今天讨论" });

    mock.emit({ type: "line", start: 0.2, end: 2.8, text: "大家好，今天讨论端上转写方案。" });
    await settle();
    expect(r.recording()?.interim).toBeNull();
    expect(r.recording()?.lines).toEqual([{ start: 0.2, text: "大家好，今天讨论端上转写方案。", n: 0 }]);
    expect(h.livePosts).toEqual([
      {
        id: "0d3c2b1a-0000-4000-8000-000000000042",
        body: { from: 0, segments: [{ start: 0.2, end: 2.8, text: "大家好，今天讨论端上转写方案。" }] },
      },
    ]);

    r.pauseRecording(true);
    expect(mock.pausedCalls).toEqual([true]);
    expect(r.recording()?.phase).toBe("paused");
    expect(r.meterLevel.current).toBe(0);

    r.pauseRecording(false);
    expect(mock.pausedCalls).toEqual([true, false]);
    expect(r.recording()?.phase).toBe("recording");

    r.bookmark();
    expect(r.recording()?.bookmarks).toEqual([2.8]);

    // Stop waits for trailing finalized sentence + ended, flushes /live, then PUT complete:true + ended_at.
    h.advanceNow(5_000);
    const stopping = r.stopRecording();
    expect(mock.stopCount).toBe(1);
    mock.emit({ type: "line", start: 3.1, end: 5.4, text: "音频完全留在本机。" });
    mock.emit({ type: "ended" });
    await stopping;

    expect(mock.hasListener()).toBe(false);
    expect(r.recording()?.phase).toBe("ended");
    expect(h.serverLive).toEqual([
      { start: 0.2, end: 2.8, text: "大家好，今天讨论端上转写方案。" },
      { start: 3.1, end: 5.4, text: "音频完全留在本机。" },
    ]);
    expect(h.livePosts.at(-1)).toEqual({
      id: "0d3c2b1a-0000-4000-8000-000000000042",
      body: { from: 1, segments: [{ start: 3.1, end: 5.4, text: "音频完全留在本机。" }] },
    });
    const finalUpload = h.uploads.at(-1)!.body;
    expect(finalUpload).toMatchObject({
      device: "computer",
      kind: "meeting",
      transcription: "device",
      room: { attendance: "notes" },
      complete: true,
      duration: 5.4,
      bookmarks: [{ at: 2.8, label: "" }],
      segments: [
        { start: 0.2, end: 2.8, text: "大家好，今天讨论端上转写方案。" },
        { start: 3.1, end: 5.4, text: "音频完全留在本机。" },
      ],
    });
    expect(typeof finalUpload.ended_at).toBe("string");
  });

  it("handles 409 live_gap, 409 not_attending re-upload, network backoff, and 200-line batching", async () => {
    const mock = createBridgeMock(true);
    vi.stubGlobal("window", {
      personaDesktop: mock.bridge,
      addEventListener: () => {},
      removeEventListener: () => {},
    });
    const h = createHarness();
    const r = await import("./recorder");

    // 1) 409 not_attending -> re-uploads PUT /recordings/{id}, then retries POST /live
    // 2) 409 live_gap with next: 0 -> rewinds to next and resends
    // 3) 503 -> marks link down, retries after backoff timer
    let attempt = 0;
    h.deps.postLive.mockImplementation(async (id, body) => {
      h.livePosts.push({ id, body });
      attempt += 1;
      if (attempt === 1) throw Object.assign(new Error("not attending"), { status: 409, code: "not_attending" });
      if (attempt === 2) throw Object.assign(new Error("live gap"), { status: 409, code: "live_gap", body: { code: "live_gap", next: 0 } });
      if (attempt === 3) throw Object.assign(new Error("unavailable"), { status: 503, code: "kb_unavailable" });
      const fresh = body.segments.slice(Math.min(Math.max(0, h.serverLive.length - body.from), body.segments.length));
      h.serverLive.push(...fresh);
      return { next: h.serverLive.length, attendance: "notes", fed: 0 };
    });

    r.setRecorderDeps(h.deps);
    await r.startRecording("mic", "Retry test", "device");
    mock.emit({ type: "ready" });
    mock.emit({ type: "line", start: 1, end: 2, text: "第一句。" });
    await settle();

    // After attempt 1 (not_attending -> PUT #2), attempt 2 (live_gap), attempt 3 (503 -> link down + 2s backoff timer)
    expect(h.uploads).toHaveLength(2);
    expect(r.recording()?.link).toBe("down");
    const retryTimer = h.timers.find((t) => !t.cleared && t.ms === 2_000)!;
    expect(retryTimer).toBeDefined();
    retryTimer.f();
    await settle();
    expect(r.recording()?.link).toBe("live");
    expect(h.serverLive).toEqual([{ start: 1, end: 2, text: "第一句。" }]);

    // Batching: emit 205 more lines rapidly while holding the first post so the next send batches at MAX_LIVE_BATCH (200) + 5.
    let releaseBatch: (() => void) | null = null;
    const batches: Array<{ from: number; count: number }> = [];
    h.deps.postLive.mockImplementation(async (_id, body) => {
      batches.push({ from: body.from, count: body.segments.length });
      if (batches.length === 1) {
        await new Promise<void>((res) => {
          releaseBatch = res;
        });
      }
      h.serverLive.push(...body.segments);
      return { next: h.serverLive.length, attendance: "notes", fed: 0 };
    });

    mock.emit({ type: "line", start: 2, end: 3, text: "占位触发发送。" });
    for (let i = 0; i < MAX_LIVE_BATCH + 5; i++) {
      mock.emit({ type: "line", start: 4 + i, end: 5 + i, text: `第 ${i + 1} 句。` });
    }
    releaseBatch!();
    await settle();
    expect(batches).toEqual([
      { from: 1, count: 1 },
      { from: 2, count: MAX_LIVE_BATCH },
      { from: 2 + MAX_LIVE_BATCH, count: 5 },
    ]);
  });

  it("maps native helper start failures cleanly and cancels on page leave", async () => {
    const mock = createBridgeMock(true);
    vi.stubGlobal("window", {
      personaDesktop: mock.bridge,
      addEventListener: () => {},
      removeEventListener: () => {},
    });
    const h = createHarness();
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);

    await r.startRecording("mic", "", "device");
    mock.emit({ type: "error", code: "model-unavailable", message: "no zh-CN model" });
    expect(r.recording()).toMatchObject({ phase: "failed", error: "model_unavailable" });

    r.clearRecording();
    mock.setStartResult({ ok: true });
    await r.startRecording("mic", "Leave test", "device");
    mock.emit({ type: "ready" });
    mock.emit({ type: "line", start: 0, end: 2, text: "离开前的一句。" });
    await settle();
    r.leaveRecording();
    expect(mock.cancelCount).toBe(1);
    expect(h.uploads.at(-1)?.opts).toEqual({ keepalive: true });
    const leaveBody = h.uploads.at(-1)?.body as Record<string, unknown>;
    // pagehide keepalive is a lightweight complete marker: segment/bookmark arrays are empty (the line already
    // reached the hub via POST /live, which is the source of truth for device minutes).
    expect(leaveBody).toMatchObject({ complete: true, transcription: "device" });
    expect(leaveBody.segments).toEqual([]);
    expect(leaveBody.bookmarks).toEqual([]);
    expect(h.livePosts.at(-1)?.body.segments).toEqual([{ start: 0, end: 2, text: "离开前的一句。" }]);
  });

  it("fails with model_unavailable and cancels the helper when ready never arrives", async () => {
    const mock = createBridgeMock(true);
    vi.stubGlobal("window", {
      personaDesktop: mock.bridge,
      addEventListener: () => {},
      removeEventListener: () => {},
    });
    const h = createHarness();
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);

    await r.startRecording("mic", "Slow first-run assets", "device");
    expect(r.recording()?.phase).toBe("starting");
    const readyTimer = h.timers.find((t) => t.ms === 120_000 && !t.cleared);
    expect(readyTimer).toBeDefined();
    readyTimer!.f();
    await settle();

    expect(r.recording()).toMatchObject({ phase: "failed", error: "model_unavailable", link: "down" });
    expect(mock.cancelCount).toBe(1);
    expect(mock.hasListener()).toBe(false);
    expect(h.uploads[0]?.body).toMatchObject({ complete: false, transcription: "device" });
  });

  it("cancelStartingRecording returns to the quick start without an error and cancels the helper once", async () => {
    const mock = createBridgeMock(true);
    vi.stubGlobal("window", {
      personaDesktop: mock.bridge,
      addEventListener: () => {},
      removeEventListener: () => {},
    });
    const h = createHarness();
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);

    await r.startRecording("mic", "Cancel me", "device");
    expect(r.recording()?.phase).toBe("starting");
    r.cancelStartingRecording();
    expect(r.recording()).toMatchObject({ phase: "failed", error: null });
    expect(mock.cancelCount).toBe(1);
    expect(mock.hasListener()).toBe(false);

    // Starting again disposes the failed controller; dispose must not issue a second helper cancel.
    await r.startRecording("mic", "Second try", "device");
    expect(mock.cancelCount).toBe(1);
    expect(r.recording()?.phase).toBe("starting");
  });

  it("cancels a late-starting helper, skips readyTimer, and preserves clean cancel state when cancelled mid-start", async () => {
    const mock = createBridgeMock(true);
    let resolveStart!: (res: { ok: boolean; error?: "unavailable" }) => void;
    (mock.bridge.startMeetingTranscription as ReturnType<typeof vi.fn>).mockImplementationOnce(
      () => new Promise((res) => { resolveStart = res; }),
    );
    vi.stubGlobal("window", {
      personaDesktop: mock.bridge,
      addEventListener: () => {},
      removeEventListener: () => {},
    });
    const h = createHarness();
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);

    const starting = r.startRecording("mic", "Cancel mid-start", "device");
    await settle();
    expect(r.recording()?.phase).toBe("starting");

    r.cancelStartingRecording();
    expect(mock.cancelCount).toBe(1);
    expect(r.recording()).toMatchObject({ phase: "failed", error: null });

    resolveStart({ ok: true });
    await starting;

    // Late start resolution must cancel the newly started native engine and must not leak a 120s readyTimer.
    expect(mock.cancelCount).toBe(2);
    expect(h.timers.filter((t) => !t.cleared && t.ms === 120_000)).toEqual([]);
    expect(r.recording()).toMatchObject({ phase: "failed", error: null });

    // Late start failure after cancel must not overwrite the clean cancelled state with an error banner.
    r.clearRecording();
    (mock.bridge.startMeetingTranscription as ReturnType<typeof vi.fn>).mockImplementationOnce(
      () => new Promise((res) => { resolveStart = res; }),
    );
    const starting2 = r.startRecording("mic", "Cancel before failure", "device");
    await settle();
    r.cancelStartingRecording();
    resolveStart({ ok: false, error: "unavailable" });
    await starting2;
    expect(r.recording()).toMatchObject({ phase: "failed", error: null });

    // Rejected initial upload after cancel must not overwrite the clean cancelled state either.
    r.clearRecording();
    let rejectUpload!: (err: Error) => void;
    h.deps.upload.mockImplementationOnce(() => new Promise((_res, rej) => { rejectUpload = rej; }));
    const starting3 = r.startRecording("mic", "Cancel before upload fails", "device");
    r.cancelStartingRecording();
    rejectUpload(new Error("network down"));
    await starting3;
    expect(r.recording()).toMatchObject({ phase: "failed", error: null });
  });

  it("does not arm readyTimer after ready arrives before startMeetingTranscription resolves and clears stop flush timer", async () => {
    const mock = createBridgeMock(true);
    let resolveStart!: (res: { ok: boolean }) => void;
    (mock.bridge.startMeetingTranscription as ReturnType<typeof vi.fn>).mockImplementationOnce(
      () => new Promise((res) => { resolveStart = res; }),
    );
    vi.stubGlobal("window", {
      personaDesktop: mock.bridge,
      addEventListener: () => {},
      removeEventListener: () => {},
    });
    const h = createHarness();
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);

    const starting = r.startRecording("mic", "Early ready", "device");
    await settle();
    mock.emit({ type: "ready" });
    expect(r.recording()?.phase).toBe("recording");

    resolveStart({ ok: true });
    await starting;
    expect(h.timers.filter((t) => !t.cleared && t.ms === 120_000)).toEqual([]);

    const stopping = r.stopRecording();
    mock.emit({ type: "line", start: 0, end: 1, text: "Final sentence." });
    mock.emit({ type: "ended" });
    await stopping;
    expect(h.timers.filter((t) => !t.cleared && t.ms === 4_000)).toEqual([]);
  });

  it("bounds repeated 409 live_gap recoveries and falls back to backoff retry", async () => {
    const mock = createBridgeMock(true);
    vi.stubGlobal("window", {
      personaDesktop: mock.bridge,
      addEventListener: () => {},
      removeEventListener: () => {},
    });
    const h = createHarness();
    let liveAttempts = 0;
    h.deps.postLive.mockImplementation(async () => {
      liveAttempts += 1;
      if (liveAttempts > 10) throw Object.assign(new Error("gone"), { status: 410 });
      throw Object.assign(new Error("live gap"), { status: 409, code: "live_gap", body: { code: "live_gap", next: 0 } });
    });

    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);
    await r.startRecording("mic", "Gap loop test", "device");
    mock.emit({ type: "ready" });
    mock.emit({ type: "line", start: 0, end: 1, text: "Loop guard." });
    await settle();

    expect(liveAttempts).toBe(3);
    expect(r.recording()?.link).toBe("down");
    expect(h.timers.find((t) => !t.cleared && t.ms === 2_000)).toBeDefined();
  });

  it("bounds repeated 409 not_attending re-uploads and honors stop from recovery upload", async () => {
    const mock = createBridgeMock(true);
    vi.stubGlobal("window", {
      personaDesktop: mock.bridge,
      addEventListener: () => {},
      removeEventListener: () => {},
    });
    const h = createHarness();
    let liveAttempts = 0;
    h.deps.postLive.mockImplementation(async () => {
      liveAttempts += 1;
      if (liveAttempts > 10) throw Object.assign(new Error("gone"), { status: 410 });
      throw Object.assign(new Error("not attending"), { status: 409, code: "not_attending" });
    });

    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);
    await r.startRecording("mic", "Not attending loop", "device");
    mock.emit({ type: "ready" });
    mock.emit({ type: "line", start: 0, end: 1, text: "First." });
    await settle();

    // Initial upload + at most 1 recovery re-upload, then backoff instead of spinning forever.
    expect(liveAttempts).toBe(2);
    expect(h.uploads).toHaveLength(2);
    expect(r.recording()?.link).toBe("down");
    expect(h.timers.find((t) => !t.cleared && t.ms === 2_000)).toBeDefined();

    // Recovery upload returning { stop: true } notifies endedElsewhere and stops live retries.
    const endedElsewhere = vi.fn();
    let state: ReturnType<typeof r.recording> = null;
    const h2 = createHarness();
    let uploads2 = 0;
    h2.deps.upload.mockImplementation(async (id, body, opts) => {
      h2.uploads.push({ id, body, opts });
      uploads2 += 1;
      return uploads2 === 1 ? { transcription: "device" } : { transcription: "device", stop: true };
    });
    let live2 = 0;
    h2.deps.postLive.mockImplementation(async () => {
      live2 += 1;
      throw Object.assign(new Error("not attending"), { status: 409, code: "not_attending" });
    });
    const ctrl = new DeviceMeetingController(
      {
        setInitial: (rec) => { state = rec; },
        patch: (p) => { if (state) state = { ...state, ...p }; },
        meter: () => {},
        state: () => state,
        guard: () => {},
        endedElsewhere,
      },
      {
        bridge: () => mock.bridge,
        upload: h2.deps.upload,
        postLive: h2.deps.postLive,
        now: h2.deps.now,
        uuid: h2.deps.uuid,
        setTimer: h2.deps.setTimer,
        clearTimer: h2.deps.clearTimer,
      },
    );
    await ctrl.start("Stopped elsewhere");
    mock.emit({ type: "ready" });
    mock.emit({ type: "line", start: 0, end: 1, text: "Stopped." });
    await settle();

    expect(endedElsewhere).toHaveBeenCalledTimes(1);
    expect(live2).toBe(1);
  });

  it("clears stop wait timer and skips post-disposal cancel, upload, and patch when disposed during stop()", async () => {
    const mock = createBridgeMock(true);
    const h = createHarness();
    let state: Recording | null = null;
    const getState = (): Recording | null => state;
    const patches: Array<Record<string, unknown>> = [];
    const ctrl = new DeviceMeetingController(
      {
        setInitial: (rec) => { state = rec; },
        patch: (p) => {
          patches.push(p as Record<string, unknown>);
          if (state) state = { ...state, ...p };
        },
        meter: () => {},
        state: getState,
        guard: () => {},
      },
      {
        bridge: () => mock.bridge,
        upload: h.deps.upload,
        postLive: h.deps.postLive,
        now: h.deps.now,
        uuid: h.deps.uuid,
        setTimer: h.deps.setTimer,
        clearTimer: h.deps.clearTimer,
      },
    );

    await ctrl.start("Dispose during stop");
    mock.emit({ type: "ready" });
    expect(getState()?.phase).toBe("recording");

    const stopping = ctrl.stop();
    expect(mock.stopCount).toBe(1);
    const stopWaitTimer = h.timers.find((t) => t.ms === 3_500 && !t.cleared);
    expect(stopWaitTimer).toBeDefined();

    // Disposing while waiting for native ended must clear the 3.5s timer, settle stop(), and not cancel/upload/patch.
    const uploadsBefore = h.uploads.length;
    const patchesBefore = patches.length;
    ctrl.dispose();
    expect(stopWaitTimer!.cleared).toBe(true);

    // Even if the timer callback were triggered, it must not call cancelMeetingTranscription.
    stopWaitTimer!.f();
    await stopping;

    expect(mock.cancelCount).toBe(0);
    expect(h.uploads).toHaveLength(uploadsBefore);
    expect(patches.slice(patchesBefore)).toEqual([]);
  });

  it("cleans up bridge, clock timer, and interim text on mid-recording error and stops without waiting", async () => {
    const mock = createBridgeMock(true);
    const h = createHarness();
    let state: Recording | null = null;
    const getState = (): Recording | null => state;
    let meter = 0;
    const ctrl = new DeviceMeetingController(
      {
        setInitial: (rec) => { state = rec; },
        patch: (p) => { if (state) state = { ...state, ...p }; },
        meter: (rms) => { meter = rms; },
        state: getState,
        guard: () => {},
      },
      {
        bridge: () => mock.bridge,
        upload: h.deps.upload,
        postLive: h.deps.postLive,
        now: h.deps.now,
        uuid: h.deps.uuid,
        setTimer: h.deps.setTimer,
        clearTimer: h.deps.clearTimer,
      },
    );

    await ctrl.start("Helper crash mid-meeting");
    mock.emit({ type: "ready" });
    mock.emit({ type: "level", rms: 0.7 });
    mock.emit({ type: "line", start: 0, end: 2.5, text: "First captured line." });
    mock.emit({ type: "interim", start: 2.6, end: 3.1, text: "Partial sentence" });
    await settle();

    const clockTimer = h.timers.find((t) => t.ms === 1_000 && !t.cleared);
    expect(clockTimer).toBeDefined();
    expect(getState()?.interim).toEqual({ start: 2.6, text: "Partial sentence" });

    mock.emit({ type: "error", code: "audio-capture", message: "mic disconnected" });

    expect(getState()?.phase).toBe("recording");
    expect(getState()?.error).toBe("audio_capture");
    expect(getState()?.interim).toBeNull();
    expect(meter).toBe(0);
    expect(mock.hasListener()).toBe(false);
    expect(clockTimer!.cleared).toBe(true);

    // Pause is ignored after the helper has exited.
    ctrl.pause(true);
    expect(mock.pausedCalls).toEqual([]);
    expect(getState()?.phase).toBe("recording");

    // Stop finishes immediately without stalling on STOP_WAIT_MS or calling stop/cancel on the dead helper.
    await ctrl.stop();
    expect(mock.stopCount).toBe(0);
    expect(mock.cancelCount).toBe(0);
    expect(h.timers.filter((t) => t.ms === 3_500)).toEqual([]);
    expect(getState()?.phase).toBe("ended");
    expect(h.uploads.at(-1)?.body).toMatchObject({ complete: true, duration: 2.5 });
  });

  it("surfaces failure and cleans up when the helper emits ended unexpectedly mid-recording", async () => {
    const mock = createBridgeMock(true);
    const h = createHarness();
    let state: Recording | null = null;
    const getState = (): Recording | null => state;
    let meter = 0;
    const ctrl = new DeviceMeetingController(
      {
        setInitial: (rec) => { state = rec; },
        patch: (p) => { if (state) state = { ...state, ...p }; },
        meter: (rms) => { meter = rms; },
        state: getState,
        guard: () => {},
      },
      {
        bridge: () => mock.bridge,
        upload: h.deps.upload,
        postLive: h.deps.postLive,
        now: h.deps.now,
        uuid: h.deps.uuid,
        setTimer: h.deps.setTimer,
        clearTimer: h.deps.clearTimer,
      },
    );

    await ctrl.start("Unexpected helper exit");
    mock.emit({ type: "ready" });
    mock.emit({ type: "level", rms: 0.5 });
    mock.emit({ type: "interim", start: 1.0, end: 1.5, text: "In progress" });
    const clockTimer = h.timers.find((t) => t.ms === 1_000 && !t.cleared);
    expect(clockTimer).toBeDefined();

    mock.emit({ type: "ended" });

    expect(getState()?.phase).toBe("recording");
    expect(getState()?.error).toBe("failed");
    expect(getState()?.interim).toBeNull();
    expect(meter).toBe(0);
    expect(mock.hasListener()).toBe(false);
    expect(clockTimer!.cleared).toBe(true);

    await ctrl.stop();
    expect(mock.stopCount).toBe(0);
    expect(mock.cancelCount).toBe(0);
    expect(getState()?.phase).toBe("ended");
  });

  it("cancels a late-starting native helper after cancel() + clearRecording() (dispose), without cancelling a replacement controller", async () => {
    const mock = createBridgeMock(true);
    let resolveFirst!: (res: { ok: boolean }) => void;
    (mock.bridge.startMeetingTranscription as ReturnType<typeof vi.fn>).mockImplementationOnce(
      () => new Promise((res) => { resolveFirst = res; }),
    );
    vi.stubGlobal("window", {
      personaDesktop: mock.bridge,
      addEventListener: () => {},
      removeEventListener: () => {},
    });
    const h = createHarness();
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);

    // 1) Cancel and clear/dispose before startMeetingTranscription resolves: no replacement exists,
    // so the late { ok: true } MUST cancel the orphaned native helper.
    const starting1 = r.startRecording("mic", "Cancel then clear", "device");
    await settle();
    r.cancelStartingRecording();
    expect(mock.cancelCount).toBe(1);
    r.clearRecording();
    expect(r.recording()).toBeNull();

    resolveFirst({ ok: true });
    await starting1;
    expect(mock.cancelCount).toBe(2);
    expect(mock.hasListener()).toBe(false);

    // 2) Cancel, clear, and immediately start a replacement controller on the same bridge:
    // when the stale first start resolves { ok: true }, it MUST NOT cancel the replacement controller.
    let resolveStale!: (res: { ok: boolean }) => void;
    let resolveReplacement!: (res: { ok: boolean }) => void;
    (mock.bridge.startMeetingTranscription as ReturnType<typeof vi.fn>)
      .mockImplementationOnce(() => new Promise((res) => { resolveStale = res; }))
      .mockImplementationOnce(() => new Promise((res) => { resolveReplacement = res; }));

    const starting2 = r.startRecording("mic", "Stale first", "device");
    await settle();
    r.cancelStartingRecording();
    expect(mock.cancelCount).toBe(3);
    r.clearRecording();

    const starting3 = r.startRecording("mic", "Replacement", "device");
    await settle();

    resolveStale({ ok: true });
    await starting2;
    expect(mock.cancelCount).toBe(3);

    resolveReplacement({ ok: true });
    await starting3;
    mock.emit({ type: "ready" });
    expect(r.recording()?.phase).toBe("recording");
    expect(mock.hasListener()).toBe(true);
  });

  it("settles stop() immediately without hanging 3.5s or double-cancelling when startMeetingTranscription resolves or fails mid-stop", async () => {
    const outcomes: Array<{ label: string; settleStart: (res: (v: { ok: boolean; error?: "unavailable" }) => void, rej: (e: Error) => void) => void; expectedCancels: number }> = [
      { label: "ok:true", settleStart: (res) => res({ ok: true }), expectedCancels: 1 },
      { label: "ok:false", settleStart: (res) => res({ ok: false, error: "unavailable" }), expectedCancels: 0 },
      { label: "reject", settleStart: (_res, rej) => rej(new Error("ipc dropped")), expectedCancels: 0 },
    ];

    for (const outcome of outcomes) {
      const mock = createBridgeMock(true);
      let resolveStart!: (res: { ok: boolean; error?: "unavailable" }) => void;
      let rejectStart!: (err: Error) => void;
      (mock.bridge.startMeetingTranscription as ReturnType<typeof vi.fn>).mockImplementationOnce(
        () => new Promise((res, rej) => { resolveStart = res; rejectStart = rej; }),
      );
      const h = createHarness();
      let state: Recording | null = null;
      const getState = (): Recording | null => state;
      const ctrl = new DeviceMeetingController(
        {
          setInitial: (rec) => { state = rec; },
          patch: (p) => { if (state) state = { ...state, ...p }; },
          meter: () => {},
          state: getState,
          guard: () => {},
        },
        {
          bridge: () => mock.bridge,
          upload: h.deps.upload,
          postLive: h.deps.postLive,
          now: h.deps.now,
          uuid: h.deps.uuid,
          setTimer: h.deps.setTimer,
          clearTimer: h.deps.clearTimer,
        },
      );

      const starting = ctrl.start(`Stop during start (${outcome.label})`);
      await settle();
      expect(getState()?.phase).toBe("starting");

      const stopping = ctrl.stop();
      const stopWaitTimer = h.timers.find((t) => t.ms === 3_500 && !t.cleared);
      expect(stopWaitTimer).toBeDefined();

      outcome.settleStart(resolveStart, rejectStart);
      await starting;
      await stopping;

      expect(stopWaitTimer!.cleared).toBe(true);
      expect(mock.cancelCount).toBe(outcome.expectedCancels);
      expect(mock.hasListener()).toBe(false);
      expect(getState()?.phase).toBe("ended");
      expect(h.timers.filter((t) => !t.cleared)).toEqual([]);
    }
  });

  it("preserves bridge ownership, zero helper leaks, and zero dangling timers across bounded seeded lifecycle interleavings", async () => {
    const SEEDS = [17, 42, 103, 991, 2027, 4099];
    const STEPS = 35;
    const flushMicrotasks = async () => {
      for (let i = 0; i < 8; i++) await Promise.resolve();
    };
    const nextRand = (state: { s: number }) => {
      state.s = (Math.imul(state.s, 1664525) + 1013904223) >>> 0;
      return state.s / 0x1_0000_0000;
    };

    for (const seed of SEEDS) {
      const rng = { s: seed };
      const model: {
        activeListener: ((event: DesktopMeetingTranscriptionEvent) => void) | null;
        activeController: ActiveSlot | null;
      } = {
        activeListener: null,
        activeController: null,
      };
      let runningHelperToken: number | null = null;
      let latestIssuedToken = 0;
      let nextHelperToken = 1;
      const pendingStarts: Array<{
        token: number;
        resolve: (res: { ok: boolean; error?: "unavailable" }) => void;
        reject: (err: Error) => void;
      }> = [];
      let cancelledForeignToken = false;

      const bridgePartial: Partial<DesktopBridge> = {
        version: 1,
        platform: "darwin",
        deviceName: "Persona desktop",
        meetingTranscribeSupported: () => true,
        startMeetingTranscription: () => new Promise((resolve, reject) => {
          const token = nextHelperToken++;
          latestIssuedToken = token;
          pendingStarts.push({ token, resolve, reject });
        }),
        pauseMeetingTranscription: () => {},
        stopMeetingTranscription: () => {
          if (runningHelperToken !== null) {
            runningHelperToken = null;
            model.activeListener?.({ type: "ended" });
          }
        },
        cancelMeetingTranscription: () => {
          if (runningHelperToken !== null && model.activeController && model.activeController.token === runningHelperToken && model.activeController.live) {
            cancelledForeignToken = true;
          }
          runningHelperToken = null;
        },
        onMeetingTranscriptionEvent: (cb) => {
          model.activeListener = cb;
          return () => {
            if (model.activeListener === cb) model.activeListener = null;
          };
        },
      };
      const bridge = bridgePartial as DesktopBridge;

      interface ActiveSlot {
        ctrl: DeviceMeetingController;
        token: number | null;
        state: Recording | null;
        live: boolean;
        stopPromise: Promise<void> | null;
        startPromise: Promise<void>;
        timers: Array<{ id: number; f: () => void; ms: number; cleared: boolean }>;
      }

      const retiredControllers: ActiveSlot[] = [];
      let timerId = 1;

      const retireActive = () => {
        const cur = model.activeController;
        if (!cur) return;
        cur.live = false;
        const phase = cur.state?.phase;
        if (phase === "recording" || phase === "paused") {
          cur.ctrl.leave();
        }
        cur.ctrl.dispose();
        retiredControllers.push(cur);
        model.activeController = null;
      };

      const spawnController = () => {
        retireActive();
        const timers: Array<{ id: number; f: () => void; ms: number; cleared: boolean }> = [];
        const slot: ActiveSlot = {
          ctrl: null as unknown as DeviceMeetingController,
          token: null,
          state: null,
          live: true,
          stopPromise: null,
          startPromise: Promise.resolve(),
          timers,
        };
        slot.ctrl = new DeviceMeetingController(
          {
            setInitial: (rec) => { slot.state = rec; },
            patch: (p) => { if (slot.state) slot.state = { ...slot.state, ...p }; },
            meter: () => {},
            state: () => slot.state,
            guard: () => {},
          },
          {
            bridge: () => bridge,
            upload: async () => ({ transcription: "device" }),
            postLive: async (_id, b) => ({ next: b.from + b.segments.length }),
            now: () => 1_764_000_000_000,
            uuid: () => `seeded-${seed}-${nextHelperToken}`,
            setTimer: (f, ms) => {
              const entry = { id: timerId++, f, ms, cleared: false };
              timers.push(entry);
              return entry.id;
            },
            clearTimer: (id) => {
              const entry = timers.find((t) => t.id === id);
              if (entry) entry.cleared = true;
            },
          },
        );
        model.activeController = slot;
        slot.startPromise = slot.ctrl.start(`Seeded ${seed}`);
      };

      spawnController();
      await flushMicrotasks();
      if (pendingStarts.length > 0 && model.activeController) {
        model.activeController.token = pendingStarts.at(-1)!.token;
      }

      for (let step = 0; step < STEPS; step++) {
        const pick = Math.floor(nextRand(rng) * 8);
        if (pick === 0 && pendingStarts.length > 0) {
          const idx = nextRand(rng) < 0.5 ? 0 : pendingStarts.length - 1;
          const [entry] = pendingStarts.splice(idx, 1);
          const roll = nextRand(rng);
          if (roll < 0.65) {
            if (entry.token === latestIssuedToken) runningHelperToken = entry.token;
            entry.resolve({ ok: true });
          } else if (roll < 0.85) {
            entry.resolve({ ok: false, error: "unavailable" });
          } else {
            entry.reject(new Error("bridge failure"));
          }
        } else if (pick === 1 && model.activeController) {
          model.activeController.live = false;
          model.activeController.ctrl.cancel();
        } else if (pick === 2 && model.activeController) {
          model.activeController.live = false;
          model.activeController.stopPromise = model.activeController.ctrl.stop();
        } else if (pick === 3 && model.activeController) {
          model.activeController.live = false;
          model.activeController.ctrl.leave();
        } else if (pick === 4 && model.activeController) {
          retireActive();
        } else if (pick === 5) {
          spawnController();
          await flushMicrotasks();
          if (pendingStarts.length > 0 && model.activeController && model.activeController.token === null) {
            model.activeController.token = pendingStarts.at(-1)!.token;
          }
        } else if (pick === 6 && model.activeListener) {
          model.activeListener({ type: "ready" });
        } else if (pick === 7 && model.activeListener) {
          runningHelperToken = null;
          model.activeListener({ type: "ended" });
        }
        await flushMicrotasks();
        expect(cancelledForeignToken, `seed=${seed} step=${step} cancelled live replacement`).toBe(false);
      }

      // Quiesce: retire any remaining active controller and settle every pending start.
      if (model.activeController) {
        model.activeController.live = false;
        model.activeController.ctrl.cancel();
        retireActive();
      }
      while (pendingStarts.length > 0) {
        const entry = pendingStarts.shift()!;
        if (entry.token === latestIssuedToken) runningHelperToken = entry.token;
        entry.resolve({ ok: true });
        await flushMicrotasks();
      }
      for (const slot of retiredControllers) {
        await slot.startPromise;
        if (slot.stopPromise) await slot.stopPromise;
        expect(slot.timers.filter((t) => !t.cleared), `seed=${seed} leaked timers`).toEqual([]);
      }
      expect(runningHelperToken, `seed=${seed} leaked native helper`).toBeNull();
      expect(model.activeListener, `seed=${seed} leaked bridge listener`).toBeNull();
      expect(cancelledForeignToken, `seed=${seed} cancelled live replacement`).toBe(false);
    }
  });
});
