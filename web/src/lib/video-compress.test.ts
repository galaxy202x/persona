// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  compressedVideoName,
  compressVideoFile,
  DEFAULT_VIDEO_LIMIT_BYTES,
  isVideoFile,
  planVideoCompression,
  probeContainerAudio,
  selectRecorderFormat,
  VideoCompressError,
} from "./video-compress";

function fourCC(tag: string): Uint8Array<ArrayBuffer> {
  return Uint8Array.from(tag, (c) => c.charCodeAt(0));
}

function box(type: string, body: Uint8Array<ArrayBuffer>): Uint8Array<ArrayBuffer> {
  const out = new Uint8Array(new ArrayBuffer(8 + body.length));
  const view = new DataView(out.buffer);
  view.setUint32(0, out.length);
  out.set(fourCC(type), 4);
  out.set(body, 8);
  return out;
}

function concat(...parts: Uint8Array<ArrayBuffer>[]): Uint8Array<ArrayBuffer> {
  const total = parts.reduce((sum, p) => sum + p.length, 0);
  const out = new Uint8Array(new ArrayBuffer(total));
  let offset = 0;
  for (const part of parts) {
    out.set(part, offset);
    offset += part.length;
  }
  return out;
}

function hdlrBox(handler: "vide" | "soun"): Uint8Array<ArrayBuffer> {
  const body = new Uint8Array(new ArrayBuffer(12));
  body.set(fourCC(handler), 8);
  return box("hdlr", body);
}

function makeSyntheticMp4(handlers: ("vide" | "soun")[]): Blob {
  const ftyp = box("ftyp", concat(fourCC("isom"), new Uint8Array(new ArrayBuffer(4))));
  const mdat = box("mdat", new Uint8Array(new ArrayBuffer(64)));
  const traks = handlers.map((h) => box("trak", box("mdia", hdlrBox(h))));
  const moov = box("moov", concat(...traks));
  return new Blob([ftyp, mdat, moov], { type: "video/mp4" });
}

function makeSyntheticWebm(trackTypes: (1 | 2)[]): Blob {
  // Minimal EBML header + Segment + Tracks + TrackEntry + TrackType (0x83)
  const ebml = new Uint8Array(new ArrayBuffer(5));
  ebml.set([0x1a, 0x45, 0xdf, 0xa3, 0x80]);
  const entries = trackTypes.map((type) => {
    const entry = new Uint8Array(new ArrayBuffer(5));
    entry.set([0xae, 0x83, 0x83, 0x81, type]);
    return entry;
  });
  const tracksBody = concat(...entries);
  const tracksHead = new Uint8Array(new ArrayBuffer(5));
  tracksHead.set([0x16, 0x54, 0xae, 0x6b, 0x80 | tracksBody.length]);
  const tracks = concat(tracksHead, tracksBody);
  const segHead = new Uint8Array(new ArrayBuffer(5));
  segHead.set([0x18, 0x53, 0x80, 0x67, 0x80 | tracks.length]);
  const segment = concat(segHead, tracks);
  return new Blob([ebml, segment], { type: "video/webm" });
}

describe("video-compress helpers", () => {
  it("classifies video files by MIME or generic extension while leaving non-videos alone", () => {
    expect(isVideoFile({ name: "clip.mp4", type: "video/mp4" })).toBe(true);
    expect(isVideoFile({ name: "clip.mov", type: "video/quicktime" })).toBe(true);
    expect(isVideoFile({ name: "screen.MOV", type: "" })).toBe(true);
    expect(isVideoFile({ name: "demo.webm", type: "application/octet-stream" })).toBe(true);
    expect(isVideoFile({ name: "archive.zip", type: "application/zip" })).toBe(false);
    expect(isVideoFile({ name: "anim.gif", type: "image/gif" })).toBe(false);
    expect(isVideoFile({ name: "notes.mp4", type: "text/plain" })).toBe(false);
  });

  it("renames output filenames to match the encoded container", () => {
    expect(compressedVideoName("Screen Recording.mov", "mp4")).toBe("Screen Recording.mp4");
    expect(compressedVideoName("clip.mkv", "webm")).toBe("clip.webm");
    expect(compressedVideoName("rawvideo", "mp4")).toBe("rawvideo.mp4");
  });

  it("prefers H.264 MP4 with audio when supported and falls back to WebM", () => {
    expect(selectRecorderFormat(true, (m) => m === "video/mp4;codecs=avc1,opus" || m === "video/webm;codecs=vp9,opus"))
      .toEqual({ mimeType: "video/mp4;codecs=avc1,opus", ext: "mp4" });
    expect(selectRecorderFormat(true, (m) => m === "video/webm;codecs=vp9,opus"))
      .toEqual({ mimeType: "video/webm;codecs=vp9,opus", ext: "webm" });
    expect(selectRecorderFormat(false, (m) => m === "video/mp4;codecs=avc1"))
      .toEqual({ mimeType: "video/mp4;codecs=avc1", ext: "mp4" });
    expect(selectRecorderFormat(true, () => false)).toBeNull();
  });

  it("budgets bitrate from duration, preserves portrait orientation, never upscales, and rejects overly long clips", () => {
    // 5-minute 1080p landscape clip with audio
    const fiveMin = planVideoCompression({ width: 1920, height: 1080, duration: 300, hasAudio: true, maxBytes: DEFAULT_VIDEO_LIMIT_BYTES });
    expect(fiveMin.width).toBe(1920);
    expect(fiveMin.height).toBe(1080);
    expect(fiveMin.audioBitsPerSecond).toBe(128_000);
    expect((fiveMin.videoBitsPerSecond + fiveMin.audioBitsPerSecond) * 300 / 8).toBeLessThanOrEqual(DEFAULT_VIDEO_LIMIT_BYTES * 0.91);

    // 45-minute 4K portrait clip with audio: steps down resolution while keeping portrait aspect ratio & even dims
    const longPortrait = planVideoCompression({ width: 2160, height: 3840, duration: 2700, hasAudio: true, maxBytes: DEFAULT_VIDEO_LIMIT_BYTES });
    expect(longPortrait.height).toBeGreaterThan(longPortrait.width);
    expect(longPortrait.width % 2).toBe(0);
    expect(longPortrait.height % 2).toBe(0);
    expect(longPortrait.height).toBeLessThanOrEqual(960);
    expect(longPortrait.audioBitsPerSecond).toBe(64_000);

    // Small 640x360 clip is never upscaled
    const small = planVideoCompression({ width: 640, height: 360, duration: 10, hasAudio: false, maxBytes: DEFAULT_VIDEO_LIMIT_BYTES });
    expect(small.width).toBe(640);
    expect(small.height).toBe(360);
    expect(small.audioBitsPerSecond).toBe(0);

    // Retry pass tightens budget and steps down resolution
    const retry = planVideoCompression({
      width: 1920, height: 1080, duration: 300, hasAudio: true, maxBytes: DEFAULT_VIDEO_LIMIT_BYTES, budgetFactor: 0.6, tierStepDown: 1,
    });
    expect(retry.videoBitsPerSecond).toBeLessThan(fiveMin.videoBitsPerSecond);
    expect(retry.width).toBeLessThan(fiveMin.width);

    // 10-hour clip cannot fit within 200 MiB at minimum usable bitrate
    expect(() => planVideoCompression({ width: 1920, height: 1080, duration: 36_000, hasAudio: true, maxBytes: DEFAULT_VIDEO_LIMIT_BYTES }))
      .toThrowError(VideoCompressError);
    try {
      planVideoCompression({ width: 1920, height: 1080, duration: 36_000, hasAudio: true, maxBytes: DEFAULT_VIDEO_LIMIT_BYTES });
    } catch (err) {
      expect((err as VideoCompressError).code).toBe("too_long");
    }
  });

  it("probes MP4/MOV and WebM container headers for audio tracks without reading full payloads", async () => {
    expect(await probeContainerAudio(makeSyntheticMp4(["vide", "soun"]))).toBe("audio");
    expect(await probeContainerAudio(makeSyntheticMp4(["vide"]))).toBe("silent");
    expect(await probeContainerAudio(makeSyntheticWebm([1, 2]))).toBe("audio");
    expect(await probeContainerAudio(makeSyntheticWebm([1]))).toBe("silent");
    expect(await probeContainerAudio(new Blob([new Uint8Array(32)]))).toBe("unknown");
  });

  it("passes through clips already within the upload cap without mutating the original", async () => {
    const small = new File([new Uint8Array(1024)], "clip.mp4", { type: "video/mp4" });
    const res = await compressVideoFile(small, { maxBytes: DEFAULT_VIDEO_LIMIT_BYTES });
    expect(res.compressed).toBe(false);
    expect(res.file).toBe(small);
    await expect(res.cleanup()).resolves.toBeUndefined();
  });

  it("rejects immediately when aborted or when MediaRecorder is unavailable", async () => {
    const big = new File([new Uint8Array(16)], "huge.mp4", { type: "video/mp4" });
    Object.defineProperty(big, "size", { value: DEFAULT_VIDEO_LIMIT_BYTES + 1024 });
    const ctl = new AbortController();
    ctl.abort();
    await expect(compressVideoFile(big, { signal: ctl.signal })).rejects.toMatchObject({ name: "AbortError" });

    // jsdom has no MediaRecorder by default -> fails cleanly with unsupported_browser
    await expect(compressVideoFile(big)).rejects.toMatchObject({ name: "VideoCompressError", code: "unsupported_browser" });
  });
});

interface FakeRecorderInstance {
  state: "inactive" | "recording";
  mimeType: string;
  ondataavailable: ((e: BlobEvent) => void) | null;
  onstop: (() => void) | null;
  onerror: ((e: Event) => void) | null;
  start: ReturnType<typeof vi.fn>;
  stop: ReturnType<typeof vi.fn>;
  emitChunk: (size: number) => void;
  emitStop: () => void;
}

interface PassHarnessOptions {
  duration?: number;
  width?: number;
  height?: number;
  withAudio?: boolean;
  onPassPlay?: (ctx: {
    passIndex: number;
    video: HTMLVideoElement;
    recorder: FakeRecorderInstance;
  }) => Promise<void> | void;
  onCreateWritable?: (tempName: string) => Promise<{
    write: (chunk: Blob) => Promise<void>;
    close: () => Promise<void>;
    abort: () => Promise<void>;
  }>;
  onStopEmitFinalChunk?: boolean;
  audioContextState?: AudioContextState;
  onAudioResume?: () => Promise<void>;
}

function makeOversizedFile(handlers: ("vide" | "soun")[], declaredBytes: number): File {
  const blob = makeSyntheticMp4(handlers);
  const file = new File([blob], "capture.mp4", { type: "video/mp4" });
  Object.defineProperty(file, "size", { value: declaredBytes });
  return file;
}

function installPassHarness(opts: PassHarnessOptions = {}) {
  const duration = opts.duration ?? 10;
  const width = opts.width ?? 1280;
  const height = opts.height ?? 720;
  const recorders: FakeRecorderInstance[] = [];
  const passVideos: HTMLVideoElement[] = [];
  const opfsRemoved: string[] = [];
  const opfsCreated: string[] = [];
  const opfsFiles = new Map<string, Blob[]>();
  const origCreateObjectURL = URL.createObjectURL;
  const origRevokeObjectURL = URL.revokeObjectURL;
  const origMediaStream = globalThis.MediaStream;
  const origMediaRecorder = globalThis.MediaRecorder;
  const origAudioContext = globalThis.AudioContext;
  const origStorage = navigator.storage;
  const origCreateElement = document.createElement.bind(document);

  let videoCount = 0;
  let passIndex = 0;

  URL.createObjectURL = vi.fn(() => "blob:mock-video");
  URL.revokeObjectURL = vi.fn();

  class FakeMediaStream {
    private tracks: MediaStreamTrack[];
    constructor(tracks: MediaStreamTrack[] = []) {
      this.tracks = tracks;
    }
    getTracks() { return this.tracks; }
    getVideoTracks() { return this.tracks; }
    getAudioTracks() { return this.tracks; }
  }

  class FakeMediaRecorder implements FakeRecorderInstance {
    static isTypeSupported = vi.fn(() => true);
    state: "inactive" | "recording" = "inactive";
    mimeType: string;
    ondataavailable: ((e: BlobEvent) => void) | null = null;
    onstop: (() => void) | null = null;
    onerror: ((e: Event) => void) | null = null;
    start = vi.fn(() => {
      this.state = "recording";
    });
    stop = vi.fn(() => {
      if (this.state === "inactive") return;
      if (opts.onStopEmitFinalChunk) {
        this.emitChunk(16);
      }
      this.state = "inactive";
      this.onstop?.();
    });
    constructor(_stream: MediaStream, init?: MediaRecorderOptions) {
      this.mimeType = init?.mimeType || "video/mp4";
      recorders.push(this);
    }
    emitChunk(size: number) {
      this.ondataavailable?.({ data: new Blob([new Uint8Array(size)]) } as BlobEvent);
    }
    emitStop() {
      this.state = "inactive";
      this.onstop?.();
    }
  }

  class FakeAudioContext {
    state: AudioContextState = opts.audioContextState ?? "suspended";
    resume = vi.fn(async () => {
      if (opts.onAudioResume) {
        await opts.onAudioResume();
      }
      this.state = "running";
    });
    createMediaElementSource = vi.fn(() => ({ connect: vi.fn() }));
    createMediaStreamDestination = vi.fn(() => ({
      stream: new FakeMediaStream([{ stop: vi.fn() } as unknown as MediaStreamTrack]),
    }));
    close = vi.fn(async () => {
      this.state = "closed";
    });
  }

  const fakeDir = {
    getDirectoryHandle: vi.fn(async () => fakeDir),
    getFileHandle: vi.fn(async (name: string) => {
      opfsCreated.push(name);
      if (!opfsFiles.has(name)) opfsFiles.set(name, []);
      return {
        createWritable: async () => {
          if (opts.onCreateWritable) {
            return opts.onCreateWritable(name);
          }
          return {
            write: async (chunk: Blob) => {
              opfsFiles.get(name)?.push(chunk);
            },
            close: async () => {},
            abort: async () => {
              opfsFiles.set(name, []);
            },
          };
        },
        getFile: async () => new File(opfsFiles.get(name) ?? [], name, { type: "video/mp4" }),
      };
    }),
    removeEntry: vi.fn(async (name: string) => {
      opfsRemoved.push(name);
      opfsFiles.delete(name);
    }),
  };

  Object.defineProperty(navigator, "storage", {
    configurable: true,
    value: {
      getDirectory: vi.fn(async () => fakeDir),
    },
  });

  globalThis.MediaStream = FakeMediaStream as unknown as typeof MediaStream;
  globalThis.MediaRecorder = FakeMediaRecorder as unknown as typeof MediaRecorder;
  globalThis.AudioContext = FakeAudioContext as unknown as typeof AudioContext;

  const createElSpy = vi.spyOn(document, "createElement").mockImplementation(((tagName: string, options?: ElementCreationOptions) => {
    const el = origCreateElement(tagName, options);
    const lower = tagName.toLowerCase();
    if (lower === "canvas") {
      const canvas = el as HTMLCanvasElement;
      canvas.getContext = vi.fn(() => ({ drawImage: vi.fn() })) as unknown as typeof canvas.getContext;
      (canvas as HTMLCanvasElement & { captureStream?: (fps?: number) => MediaStream }).captureStream = vi.fn(
        () => new FakeMediaStream([{ stop: vi.fn() } as unknown as MediaStreamTrack]) as unknown as MediaStream,
      );
      return canvas;
    }
    if (lower === "video") {
      const video = el as HTMLVideoElement;
      const isProbe = videoCount++ === 0;
      let currentTime = 0;
      let ended = false;
      Object.defineProperty(video, "videoWidth", { configurable: true, get: () => width });
      Object.defineProperty(video, "videoHeight", { configurable: true, get: () => height });
      Object.defineProperty(video, "duration", { configurable: true, get: () => duration });
      Object.defineProperty(video, "readyState", { configurable: true, get: () => 2 });
      Object.defineProperty(video, "currentTime", {
        configurable: true,
        get: () => currentTime,
        set: (v: number) => { currentTime = v; },
      });
      Object.defineProperty(video, "ended", {
        configurable: true,
        get: () => ended,
      });
      video.pause = vi.fn();
      video.load = vi.fn();
      const origDispatch = video.dispatchEvent.bind(video);
      video.dispatchEvent = (event: Event) => {
        if (event.type === "ended") ended = true;
        return origDispatch(event);
      };
      if (!isProbe) {
        passVideos.push(video);
        video.play = vi.fn(async () => {
          const idx = passIndex++;
          const recorder = recorders[idx];
          await opts.onPassPlay?.({ passIndex: idx, video, recorder });
        });
      }
      return video;
    }
    return el;
  }) as typeof document.createElement);

  return {
    recorders,
    passVideos,
    opfsCreated,
    opfsRemoved,
    restore() {
      createElSpy.mockRestore();
      URL.createObjectURL = origCreateObjectURL;
      URL.revokeObjectURL = origRevokeObjectURL;
      globalThis.MediaStream = origMediaStream;
      globalThis.MediaRecorder = origMediaRecorder;
      globalThis.AudioContext = origAudioContext;
      Object.defineProperty(navigator, "storage", { configurable: true, value: origStorage });
    },
  };
}

describe("compressVideoFile pass lifecycle", () => {
  let activeRestore: (() => void) | null = null;

  afterEach(() => {
    activeRestore?.();
    activeRestore = null;
  });

  it("rejects when MediaRecorder stops prematurely before video playback ends, even past 75% duration", async () => {
    const harness = installPassHarness({
      duration: 10,
      onPassPlay: ({ video, recorder }) => {
        video.currentTime = 9;
        recorder.emitChunk(128);
        // Recorder terminates early without video ever reaching `ended`.
        recorder.emitStop();
      },
    });
    activeRestore = harness.restore;

    const file = makeOversizedFile(["vide"], 2_000_000);
    await expect(compressVideoFile(file, { maxBytes: 1_000_000 })).rejects.toMatchObject({
      name: "VideoCompressError",
      code: "failed",
    });
    expect(harness.opfsRemoved).toEqual(harness.opfsCreated);
  });

  it("rejects streams that fire ended immediately at currentTime 0 on a >= 1s clip", async () => {
    const harness = installPassHarness({
      duration: 10,
      onPassPlay: ({ video, recorder }) => {
        video.currentTime = 0;
        recorder.emitChunk(128);
        video.dispatchEvent(new Event("ended"));
      },
    });
    activeRestore = harness.restore;

    const file = makeOversizedFile(["vide"], 2_000_000);
    await expect(compressVideoFile(file, { maxBytes: 1_000_000 })).rejects.toMatchObject({
      name: "VideoCompressError",
      code: "unsupported_format",
    });
    expect(harness.opfsRemoved).toEqual(harness.opfsCreated);
  });

  it("aborts immediately without starting MediaRecorder or video.play when cancelled during OPFS sink setup", async () => {
    const ctl = new AbortController();
    const harness = installPassHarness({
      duration: 10,
      onCreateWritable: async () => {
        ctl.abort();
        return {
          write: async () => {},
          close: async () => {},
          abort: async () => {},
        };
      },
      onPassPlay: ({ video, recorder }) => {
        video.currentTime = 10;
        recorder.emitChunk(128);
        video.dispatchEvent(new Event("ended"));
      },
    });
    activeRestore = harness.restore;

    const file = makeOversizedFile(["vide"], 2_000_000);
    await expect(compressVideoFile(file, { maxBytes: 1_000_000, signal: ctl.signal })).rejects.toMatchObject({
      name: "AbortError",
    });
    expect(harness.recorders[0]?.start).not.toHaveBeenCalled();
    expect(harness.passVideos[0]?.play).not.toHaveBeenCalled();
    expect(harness.opfsRemoved).toEqual(harness.opfsCreated);
  });

  it("detaches AbortSignal listeners after pass 1 VBR overshoot and audio resume with zero unhandled rejections", async () => {
    const ctl = new AbortController();
    const activeAbortListeners = new Set<EventListenerOrEventListenerObject>();
    const origAdd = ctl.signal.addEventListener.bind(ctl.signal);
    const origRemove = ctl.signal.removeEventListener.bind(ctl.signal);
    ctl.signal.addEventListener = ((type: string, listener: EventListenerOrEventListenerObject, options?: boolean | AddEventListenerOptions) => {
      if (type === "abort") activeAbortListeners.add(listener);
      return origAdd(type, listener, options);
    }) as typeof ctl.signal.addEventListener;
    ctl.signal.removeEventListener = ((type: string, listener: EventListenerOrEventListenerObject, options?: boolean | EventListenerOptions) => {
      if (type === "abort") activeAbortListeners.delete(listener);
      return origRemove(type, listener, options);
    }) as typeof ctl.signal.removeEventListener;

    const harness = installPassHarness({
      duration: 10,
      onPassPlay: ({ passIndex, video, recorder }) => {
        if (passIndex === 0) {
          // Exceed maxBytes (1_000_000) to trigger VBR overshoot retry path without settling playbackDone.
          recorder.emitChunk(1_200_000);
          return;
        }
        // Pass 2 succeeds cleanly.
        video.currentTime = 10;
        recorder.emitChunk(1_024);
        video.dispatchEvent(new Event("ended"));
      },
    });
    activeRestore = harness.restore;

    const file = makeOversizedFile(["vide", "soun"], 2_000_000);
    const result = await compressVideoFile(file, { maxBytes: 1_000_000, signal: ctl.signal });
    expect(result.compressed).toBe(true);
    expect(result.file.size).toBe(1_024);
    expect(activeAbortListeners.size).toBe(0);

    // Aborting the caller's signal after compression must not fire stale listeners or unhandled rejections.
    ctl.abort();
    await new Promise((r) => setTimeout(r, 10));
    await result.cleanup();
    expect(harness.opfsRemoved).toEqual(harness.opfsCreated);
  });

  it("stops MediaRecorder and waits for in-flight OPFS write to finish before calling writable.abort on cancellation", async () => {
    const ctl = new AbortController();
    const events: string[] = [];
    let releaseWrite!: () => void;
    const writeStarted = new Promise<void>((resolve) => {
      releaseWrite = resolve;
    });
    let resolveInFlightWrite!: () => void;

    const harness = installPassHarness({
      duration: 10,
      onStopEmitFinalChunk: true,
      onCreateWritable: async () => ({
        write: async (chunk: Blob) => {
          events.push(`write-start:${chunk.size}`);
          releaseWrite();
          await new Promise<void>((resolve) => {
            resolveInFlightWrite = resolve;
          });
          events.push(`write-end:${chunk.size}`);
        },
        close: async () => {
          events.push("close");
        },
        abort: async () => {
          events.push("abort");
        },
      }),
      onPassPlay: ({ recorder }) => {
        recorder.emitChunk(256);
      },
    });
    activeRestore = harness.restore;

    const file = makeOversizedFile(["vide"], 2_000_000);
    const promise = compressVideoFile(file, { maxBytes: 1_000_000, signal: ctl.signal });
    const settled = promise.then(
      () => ({ ok: true as const }),
      (err) => ({ ok: false as const, err }),
    );

    await writeStarted;
    ctl.abort();
    // Yield so abort handling runs while the first write is still in flight.
    await new Promise((r) => setTimeout(r, 10));
    expect(events).toEqual(["write-start:256"]);

    resolveInFlightWrite();
    const outcome = await settled;
    expect(outcome.ok).toBe(false);
    if (!outcome.ok) {
      expect(outcome.err).toMatchObject({ name: "AbortError" });
    }
    // writable.abort must happen strictly after the in-flight write completes, and final stop chunk must not be written.
    expect(events).toEqual(["write-start:256", "write-end:256", "abort"]);
    expect(harness.opfsRemoved).toEqual(harness.opfsCreated);
  });

  it("detaches AbortSignal listeners and cleans up OPFS when video.play() rejects", async () => {
    const ctl = new AbortController();
    const activeAbortListeners = new Set<EventListenerOrEventListenerObject>();
    const origAdd = ctl.signal.addEventListener.bind(ctl.signal);
    const origRemove = ctl.signal.removeEventListener.bind(ctl.signal);
    ctl.signal.addEventListener = ((type: string, listener: EventListenerOrEventListenerObject, options?: boolean | AddEventListenerOptions) => {
      if (type === "abort") activeAbortListeners.add(listener);
      return origAdd(type, listener, options);
    }) as typeof ctl.signal.addEventListener;
    ctl.signal.removeEventListener = ((type: string, listener: EventListenerOrEventListenerObject, options?: boolean | EventListenerOptions) => {
      if (type === "abort") activeAbortListeners.delete(listener);
      return origRemove(type, listener, options);
    }) as typeof ctl.signal.removeEventListener;

    const harness = installPassHarness({
      duration: 10,
      onPassPlay: () => {
        throw new DOMException("blocked", "NotAllowedError");
      },
    });
    activeRestore = harness.restore;

    const file = makeOversizedFile(["vide"], 2_000_000);
    await expect(compressVideoFile(file, { maxBytes: 1_000_000, signal: ctl.signal })).rejects.toMatchObject({
      name: "VideoCompressError",
      code: "audio_unsupported",
    });
    expect(activeAbortListeners.size).toBe(0);
    expect(harness.opfsRemoved).toEqual(harness.opfsCreated);

    ctl.abort();
    await new Promise((r) => setTimeout(r, 10));
  });

  it("preserves too_large retry semantics when recorder.onerror fires instead of onstop after sink overshoot", async () => {
    const harness = installPassHarness({
      duration: 10,
      onPassPlay: ({ passIndex, video, recorder }) => {
        if (passIndex === 0) {
          recorder.stop.mockImplementation(() => {
            recorder.state = "inactive";
            recorder.onerror?.({ error: new Error("encoder reset") } as unknown as Event);
          });
          recorder.emitChunk(1_200_000);
          return;
        }
        video.currentTime = 10;
        recorder.emitChunk(512);
        video.dispatchEvent(new Event("ended"));
      },
    });
    activeRestore = harness.restore;

    const file = makeOversizedFile(["vide"], 2_000_000);
    const result = await compressVideoFile(file, { maxBytes: 1_000_000 });
    expect(result.compressed).toBe(true);
    expect(result.file.size).toBe(512);
    await result.cleanup();
    expect(harness.opfsRemoved).toEqual(harness.opfsCreated);
  });

  it("rejects a premature MediaRecorder stop even if playback ends while an OPFS write is still pending", async () => {
    let writeStarted!: () => void;
    const writing = new Promise<void>((resolve) => {
      writeStarted = resolve;
    });
    let releaseWrite!: () => void;
    let activeVideo!: HTMLVideoElement;

    const harness = installPassHarness({
      duration: 10,
      onCreateWritable: async () => ({
        write: async () => {
          writeStarted();
          await new Promise<void>((resolve) => {
            releaseWrite = resolve;
          });
        },
        close: async () => {},
        abort: async () => {},
      }),
      onPassPlay: ({ video, recorder }) => {
        activeVideo = video;
        video.currentTime = 5;
        recorder.emitChunk(256);
        // Recorder stops prematurely while the OPFS write is still in flight.
        recorder.emitStop();
      },
    });
    activeRestore = harness.restore;

    const file = makeOversizedFile(["vide"], 2_000_000);
    const promise = compressVideoFile(file, { maxBytes: 1_000_000 });
    const settled = promise.then(
      () => ({ ok: true as const }),
      (err) => ({ ok: false as const, err }),
    );

    await writing;
    // Playback reaches ended before the pending OPFS write finishes.
    activeVideo.currentTime = 10;
    activeVideo.dispatchEvent(new Event("ended"));
    await new Promise((r) => setTimeout(r, 10));
    releaseWrite();

    const outcome = await settled;
    expect(outcome.ok).toBe(false);
    if (!outcome.ok) {
      expect(outcome.err).toMatchObject({ name: "VideoCompressError", code: "failed" });
    }
    expect(harness.opfsRemoved).toEqual(harness.opfsCreated);
  });
});
