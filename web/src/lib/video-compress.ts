// Browser-native local compression for oversized chat videos (#41670).
// Loaded lazily by composer-files.ts only when a picked or dropped video exceeds MAX_FILE_BYTES (0 bytes on first
// screen). Reads the original File through an object URL (never buffering the full source in JS memory), streams
// recorded chunks into OPFS when available so large outputs stay off the JS heap, preserves orientation, duration and
// audio (refusing rather than silently dropping undecodable audio), and leaves the original File untouched.

/** Default upload cap matching hub proto.MaxUploadBytes (200 MiB). */
export const DEFAULT_VIDEO_LIMIT_BYTES = 200 * 1024 * 1024;
/** Headroom reserved for container framing and VBR overshoot on the first pass (matches Apple VideoPrep). */
const FIRST_PASS_HEADROOM = 0.9;
/** Minimum usable video bitrate before rejecting a clip as too long for the upload cap. */
const MIN_VIDEO_BPS = 150_000;
/** Cap on how much of an MP4/MOV moov box we read into memory when inspecting tracks. */
const MAX_MOOV_PROBE_BYTES = 8 * 1024 * 1024;
/** Cap on EBML header bytes read when inspecting WebM/MKV tracks. */
const MAX_EBML_PROBE_BYTES = 1024 * 1024;
/** Maximum top-level ISO BMFF boxes scanned to guard against malformed inputs. */
const MAX_TOP_LEVEL_BOXES = 256;
/** MediaRecorder timeslice in ms so chunks flush steadily instead of accumulating in memory. */
const RECORDER_TIMESLICE_MS = 1000;
/** Dedicated OPFS subdirectory for temporary compressed copies. */
const OPFS_TEMP_DIR = "persona-video-prep";

export const VIDEO_FILE_EXTENSIONS = new Set([
  "mp4", "m4v", "mov", "webm", "mkv", "ogv", "avi", "3gp", "ts", "mts", "m2ts",
]);

export type VideoCompressErrorCode =
  | "unsupported_browser"
  | "unsupported_format"
  | "audio_unsupported"
  | "too_long"
  | "too_large"
  | "failed";

export class VideoCompressError extends Error {
  readonly code: VideoCompressErrorCode;
  constructor(code: VideoCompressErrorCode, message?: string) {
    super(message ?? code);
    this.name = "VideoCompressError";
    this.code = code;
  }
}

export interface VideoCompressionPlan {
  width: number;
  height: number;
  fps: number;
  videoBitsPerSecond: number;
  audioBitsPerSecond: number;
  budgetFactor: number;
}

export interface RecorderFormat {
  mimeType: string;
  ext: "mp4" | "webm";
}

export interface CompressedVideoResult {
  file: File;
  duration?: number;
  compressed: boolean;
  /** Deletes any temporary OPFS copy once upload finishes, cancels, or is evicted. */
  cleanup: () => Promise<void>;
}

export interface CompressVideoOptions {
  maxBytes?: number;
  signal?: AbortSignal;
  onProgress?: (progress: number) => void;
}

type ContainerAudioProbe = "audio" | "silent" | "unknown";

const QUALITY_TIERS: readonly { minBps: number; maxLongSide: number; maxFps: number; maxVideoBps: number }[] = [
  { minBps: 10_000_000, maxLongSide: 3840, maxFps: 30, maxVideoBps: 24_000_000 },
  { minBps: 3_500_000, maxLongSide: 1920, maxFps: 30, maxVideoBps: 12_000_000 },
  { minBps: 1_400_000, maxLongSide: 1280, maxFps: 30, maxVideoBps: 6_000_000 },
  { minBps: 600_000, maxLongSide: 960, maxFps: 30, maxVideoBps: 2_500_000 },
  { minBps: 300_000, maxLongSide: 640, maxFps: 24, maxVideoBps: 1_200_000 },
  { minBps: MIN_VIDEO_BPS, maxLongSide: 426, maxFps: 20, maxVideoBps: 600_000 },
];

const AUDIO_VIDEO_FORMATS: readonly RecorderFormat[] = [
  { mimeType: "video/mp4;codecs=avc1.640028,mp4a.40.2", ext: "mp4" },
  { mimeType: "video/mp4;codecs=avc1.4d401f,mp4a.40.2", ext: "mp4" },
  { mimeType: "video/mp4;codecs=avc1.42E01E,mp4a.40.2", ext: "mp4" },
  { mimeType: "video/mp4;codecs=avc1,mp4a.40.2", ext: "mp4" },
  { mimeType: "video/mp4;codecs=avc1,opus", ext: "mp4" },
  { mimeType: "video/webm;codecs=h264,opus", ext: "webm" },
  { mimeType: "video/webm;codecs=vp9,opus", ext: "webm" },
  { mimeType: "video/webm;codecs=vp8,opus", ext: "webm" },
  { mimeType: "video/mp4", ext: "mp4" },
  { mimeType: "video/webm", ext: "webm" },
];

const VIDEO_ONLY_FORMATS: readonly RecorderFormat[] = [
  { mimeType: "video/mp4;codecs=avc1.640028", ext: "mp4" },
  { mimeType: "video/mp4;codecs=avc1.4d401f", ext: "mp4" },
  { mimeType: "video/mp4;codecs=avc1.42E01E", ext: "mp4" },
  { mimeType: "video/mp4;codecs=avc1", ext: "mp4" },
  { mimeType: "video/mp4", ext: "mp4" },
  { mimeType: "video/webm;codecs=h264", ext: "webm" },
  { mimeType: "video/webm;codecs=vp9", ext: "webm" },
  { mimeType: "video/webm;codecs=vp8", ext: "webm" },
  { mimeType: "video/webm", ext: "webm" },
];

const activeOpfsNames = new Set<string>();
let sweptStaleOpfs = false;

function extOf(name: string): string {
  const base = name.split(/[\\/]/).pop()?.toLowerCase() ?? "";
  const dot = base.lastIndexOf(".");
  return dot > 0 ? base.slice(dot + 1) : "";
}

/** True when a picked or dropped file is a video by MIME type or (for generic/empty MIME) filename extension. */
export function isVideoFile(file: Pick<File, "name" | "type">): boolean {
  const mime = (file.type || "").split(";", 1)[0].trim().toLowerCase();
  if (mime.startsWith("video/")) return true;
  if (mime && mime !== "application/octet-stream") return false;
  return VIDEO_FILE_EXTENSIONS.has(extOf(file.name));
}

/** Replaces the filename extension to match the actual output container (`mp4` or `webm`). */
export function compressedVideoName(originalName: string, ext: "mp4" | "webm"): string {
  const trimmed = originalName.trim() || "video";
  const dot = trimmed.lastIndexOf(".");
  const stem = dot > 0 ? trimmed.slice(0, dot) : trimmed;
  return `${stem}.${ext}`;
}

/** Picks the best supported MediaRecorder container/codec pair for the clip. */
export function selectRecorderFormat(
  needsAudio: boolean,
  isTypeSupported?: (mime: string) => boolean,
): RecorderFormat | null {
  const check = isTypeSupported
    ?? (typeof MediaRecorder !== "undefined" && typeof MediaRecorder.isTypeSupported === "function"
      ? (m: string) => MediaRecorder.isTypeSupported(m)
      : null);
  if (!check) return null;
  const list = needsAudio ? AUDIO_VIDEO_FORMATS : VIDEO_ONLY_FORMATS;
  for (const candidate of list) {
    try {
      if (check(candidate.mimeType)) return candidate;
    } catch {
      // Ignore malformed codec checks in older browser implementations.
    }
  }
  return null;
}

function toEven(value: number): number {
  const rounded = Math.round(value);
  const even = rounded - (rounded % 2);
  return Math.max(2, even);
}

/**
 * Budgets video and audio bitrates plus target resolution from duration and upload cap, preferring the highest usable
 * quality while preserving orientation and aspect ratio. Never upscales beyond the source dimensions.
 */
export function planVideoCompression(input: {
  width: number;
  height: number;
  duration: number;
  hasAudio: boolean;
  maxBytes?: number;
  budgetFactor?: number;
  tierStepDown?: number;
}): VideoCompressionPlan {
  const maxBytes = input.maxBytes ?? DEFAULT_VIDEO_LIMIT_BYTES;
  const { width, height, duration, hasAudio } = input;
  if (!Number.isFinite(duration) || duration <= 0 || !Number.isFinite(width) || !Number.isFinite(height) || width < 2 || height < 2) {
    throw new VideoCompressError("unsupported_format");
  }
  const budgetFactor = Math.min(FIRST_PASS_HEADROOM, Math.max(0.25, input.budgetFactor ?? FIRST_PASS_HEADROOM));
  const totalBps = (maxBytes * 8 * budgetFactor) / duration;
  const audioBitsPerSecond = !hasAudio
    ? 0
    : totalBps >= 2_500_000
      ? 128_000
      : totalBps >= 800_000
        ? 96_000
        : totalBps >= 350_000
          ? 64_000
          : 48_000;
  const availableVideoBps = Math.floor(totalBps - audioBitsPerSecond);
  if (availableVideoBps < MIN_VIDEO_BPS) {
    throw new VideoCompressError("too_long");
  }
  let tierIndex = QUALITY_TIERS.findIndex((tier) => availableVideoBps >= tier.minBps);
  if (tierIndex < 0) tierIndex = QUALITY_TIERS.length - 1;
  if (input.tierStepDown && input.tierStepDown > 0) {
    tierIndex = Math.min(QUALITY_TIERS.length - 1, tierIndex + input.tierStepDown);
  }
  const tier = QUALITY_TIERS[tierIndex];
  const longSide = Math.max(width, height);
  const scale = longSide > tier.maxLongSide ? tier.maxLongSide / longSide : 1;
  const targetWidth = toEven(width * scale);
  const targetHeight = toEven(height * scale);
  // Also cap video bitrate to the smallest tier covering the actual output resolution so small clips aren't over-allocated.
  const outputLongSide = Math.max(targetWidth, targetHeight);
  let outputTier = QUALITY_TIERS[0];
  for (let i = QUALITY_TIERS.length - 1; i >= 0; i--) {
    if (outputLongSide <= QUALITY_TIERS[i].maxLongSide) {
      outputTier = QUALITY_TIERS[i];
      break;
    }
  }
  const qualityCeiling = Math.min(tier.maxVideoBps, outputTier.maxVideoBps);
  const videoBitsPerSecond = Math.max(MIN_VIDEO_BPS, Math.min(availableVideoBps, qualityCeiling));
  return {
    width: targetWidth,
    height: targetHeight,
    fps: tier.maxFps,
    videoBitsPerSecond,
    audioBitsPerSecond,
    budgetFactor,
  };
}

function readFourCC(view: DataView, offset: number): string {
  return String.fromCharCode(
    view.getUint8(offset),
    view.getUint8(offset + 1),
    view.getUint8(offset + 2),
    view.getUint8(offset + 3),
  );
}

function readUint64AsNumber(view: DataView, offset: number): number {
  const high = view.getUint32(offset);
  const low = view.getUint32(offset + 4);
  return high * 0x1_0000_0000 + low;
}

const ISO_BMFF_TOP_BOXES = new Set([
  "ftyp", "moov", "mdat", "free", "skip", "wide", "pnot", "uuid", "meta", "pdin", "styp", "sidx", "moof", "mfra",
]);

function scanMoovHandlers(bytes: Uint8Array, start: number, end: number, found: { video: boolean; audio: boolean }) {
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  let offset = start;
  let boxes = 0;
  while (offset + 8 <= end && boxes++ < 4096) {
    let size = view.getUint32(offset);
    const type = readFourCC(view, offset + 4);
    let header = 8;
    if (size === 1) {
      if (offset + 16 > end) break;
      size = readUint64AsNumber(view, offset + 8);
      header = 16;
    } else if (size === 0) {
      size = end - offset;
    }
    if (!Number.isFinite(size) || size < header || offset + size > end) break;
    const bodyStart = offset + header;
    const bodyEnd = offset + size;
    if (type === "hdlr") {
      // FullBox (4 bytes version+flags) + pre_defined (4 bytes) + handler_type (4 bytes)
      if (bodyStart + 12 <= bodyEnd) {
        const handler = readFourCC(view, bodyStart + 8);
        if (handler === "soun") found.audio = true;
        else if (handler === "vide") found.video = true;
      }
    } else if (type === "moov" || type === "trak" || type === "mdia") {
      scanMoovHandlers(bytes, bodyStart, bodyEnd, found);
    }
    offset = bodyEnd;
  }
}

function readBlobSlice(file: Blob, start: number, end: number): Promise<ArrayBuffer> {
  const slice = file.slice(start, end);
  if (typeof slice.arrayBuffer === "function") return slice.arrayBuffer();
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(reader.result as ArrayBuffer);
    reader.onerror = () => reject(reader.error ?? new Error("blob read failed"));
    reader.readAsArrayBuffer(slice);
  });
}

async function probeIsoBmffAudio(file: Blob): Promise<ContainerAudioProbe> {
  let offset = 0;
  let sawKnownBox = false;
  for (let i = 0; i < MAX_TOP_LEVEL_BOXES && offset + 8 <= file.size; i++) {
    const headerBuf = await readBlobSlice(file, offset, Math.min(file.size, offset + 16));
    if (headerBuf.byteLength < 8) break;
    const view = new DataView(headerBuf);
    let size = view.getUint32(0);
    const type = readFourCC(view, 4);
    let headerSize = 8;
    if (i === 0 && !ISO_BMFF_TOP_BOXES.has(type)) return "unknown";
    if (ISO_BMFF_TOP_BOXES.has(type)) sawKnownBox = true;
    if (size === 1) {
      if (headerBuf.byteLength < 16) break;
      size = readUint64AsNumber(view, 8);
      headerSize = 16;
    } else if (size === 0) {
      size = file.size - offset;
    }
    if (!Number.isFinite(size) || size < headerSize || offset + size > file.size) break;
    if (type === "moov") {
      if (size > MAX_MOOV_PROBE_BYTES) return "unknown";
      const moovBytes = new Uint8Array(await readBlobSlice(file, offset, offset + size));
      const found = { video: false, audio: false };
      scanMoovHandlers(moovBytes, headerSize, moovBytes.byteLength, found);
      if (found.audio) return "audio";
      if (found.video) return "silent";
      return "unknown";
    }
    offset += size;
  }
  return sawKnownBox ? "unknown" : "unknown";
}

function readEbmlVint(bytes: Uint8Array, offset: number, keepMarker: boolean): { value: number; length: number } | null {
  if (offset >= bytes.length) return null;
  const first = bytes[offset];
  if (first === 0) return null;
  let length = 1;
  let mask = 0x80;
  while (length <= 8 && (first & mask) === 0) {
    mask >>= 1;
    length++;
  }
  if (length > 8 || offset + length > bytes.length) return null;
  let value = keepMarker ? first : first & (mask - 1);
  for (let i = 1; i < length; i++) {
    value = value * 256 + bytes[offset + i];
  }
  return { value, length };
}

function scanEbmlTrackTypes(bytes: Uint8Array, start: number, end: number, found: { video: boolean; audio: boolean }) {
  let offset = start;
  let guard = 0;
  while (offset < end && guard++ < 4096) {
    const id = readEbmlVint(bytes, offset, true);
    if (!id) break;
    const size = readEbmlVint(bytes, offset + id.length, false);
    if (!size) break;
    const bodyStart = offset + id.length + size.length;
    // Unknown-size EBML element (all data bits 1) extends to parent end.
    const unknownSize = size.length <= 4 && size.value === (1 << (7 * size.length)) - 1;
    const bodyEnd = unknownSize ? end : Math.min(end, bodyStart + size.value);
    if (bodyEnd < bodyStart) break;
    if (id.value === 0x18538067 || id.value === 0x1654ae6b || id.value === 0xae) {
      // Segment, Tracks, TrackEntry
      scanEbmlTrackTypes(bytes, bodyStart, bodyEnd, found);
    } else if (id.value === 0x83 && bodyStart < bodyEnd) {
      // TrackType: 1 = video, 2 = audio
      const trackType = bytes[bodyStart];
      if (trackType === 1) found.video = true;
      else if (trackType === 2) found.audio = true;
    }
    if (unknownSize) break;
    offset = bodyEnd;
  }
}

async function probeEbmlAudio(file: Blob): Promise<ContainerAudioProbe> {
  const head = new Uint8Array(await readBlobSlice(file, 0, Math.min(file.size, MAX_EBML_PROBE_BYTES)));
  if (head.length < 4 || head[0] !== 0x1a || head[1] !== 0x45 || head[2] !== 0xdf || head[3] !== 0xa3) {
    return "unknown";
  }
  const found = { video: false, audio: false };
  scanEbmlTrackTypes(head, 0, head.length, found);
  if (found.audio) return "audio";
  if (found.video) return "silent";
  return "unknown";
}

/**
 * Inspects only bounded container headers (never reading media payloads into memory) to tell whether the source file
 * declares an audio track. Used to prevent silent audio loss when a browser decodes video but skips an unsupported
 * audio codec (such as AC-3 or DTS).
 */
export async function probeContainerAudio(file: Blob): Promise<ContainerAudioProbe> {
  if (file.size < 12) return "unknown";
  try {
    const magic = new Uint8Array(await readBlobSlice(file, 0, 12));
    if (magic.length >= 4 && magic[0] === 0x1a && magic[1] === 0x45 && magic[2] === 0xdf && magic[3] === 0xa3) {
      return await probeEbmlAudio(file);
    }
    if (magic.length >= 8) {
      const boxType = String.fromCharCode(magic[4], magic[5], magic[6], magic[7]);
      if (ISO_BMFF_TOP_BOXES.has(boxType)) {
        return await probeIsoBmffAudio(file);
      }
    }
  } catch {
    // Fall back to runtime detection if slice reads fail.
  }
  return "unknown";
}

interface ChunkSink {
  write: (chunk: Blob) => Promise<void>;
  bytesWritten: () => number;
  finish: () => Promise<{ file: File; cleanup: () => Promise<void> }>;
  abort: () => Promise<void>;
}

interface OpfsDirHandle {
  getDirectoryHandle: (name: string, opts?: { create?: boolean }) => Promise<OpfsDirHandle>;
  getFileHandle: (name: string, opts?: { create?: boolean }) => Promise<OpfsFileHandle>;
  removeEntry: (name: string) => Promise<void>;
  keys?: () => AsyncIterable<string>;
}

interface OpfsFileHandle {
  createWritable: () => Promise<{ write: (data: Blob) => Promise<void>; close: () => Promise<void>; abort?: () => Promise<void> }>;
  getFile: () => Promise<File>;
}

async function openOpfsTempDir(): Promise<OpfsDirHandle | null> {
  try {
    const storage = typeof navigator !== "undefined" ? (navigator.storage as { getDirectory?: () => Promise<OpfsDirHandle> } | undefined) : undefined;
    if (!storage || typeof storage.getDirectory !== "function") return null;
    const root = await storage.getDirectory();
    const dir = await root.getDirectoryHandle(OPFS_TEMP_DIR, { create: true });
    if (!sweptStaleOpfs && typeof dir.keys === "function") {
      sweptStaleOpfs = true;
      void (async () => {
        try {
          for await (const entry of dir.keys!()) {
            if (!activeOpfsNames.has(entry)) {
              await dir.removeEntry(entry).catch(() => {});
            }
          }
        } catch {
          // Best-effort sweep of files left behind by a crashed tab.
        }
      })();
    }
    return dir;
  } catch {
    return null;
  }
}

async function createChunkSink(outputName: string, mimeType: string, maxBytes: number): Promise<ChunkSink> {
  const opfsDir = await openOpfsTempDir();
  if (opfsDir) {
    const id = typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
      ? crypto.randomUUID()
      : `${Date.now()}-${Math.random().toString(36).slice(2)}`;
    const tempName = `prep-${id}.bin`;
    let handle: OpfsFileHandle | null = null;
    let writable: { write: (data: Blob) => Promise<void>; close: () => Promise<void>; abort?: () => Promise<void> } | null = null;
    try {
      activeOpfsNames.add(tempName);
      handle = await opfsDir.getFileHandle(tempName, { create: true });
      writable = await handle.createWritable();
    } catch {
      activeOpfsNames.delete(tempName);
      await opfsDir.removeEntry(tempName).catch(() => {});
      handle = null;
      writable = null;
    }
    if (handle && writable) {
      let written = 0;
      let closed = false;
      let removed = false;
      const removeFile = async () => {
        if (removed) return;
        removed = true;
        activeOpfsNames.delete(tempName);
        await opfsDir.removeEntry(tempName).catch(() => {});
      };
      return {
        async write(chunk: Blob) {
          written += chunk.size;
          if (written > maxBytes) {
            throw new VideoCompressError("too_large");
          }
          await writable!.write(chunk);
        },
        bytesWritten: () => written,
        async finish() {
          if (!closed) {
            closed = true;
            await writable!.close();
          }
          const raw = await handle!.getFile();
          const file = new File([raw], outputName, { type: mimeType, lastModified: Date.now() });
          return { file, cleanup: removeFile };
        },
        async abort() {
          if (!closed) {
            closed = true;
            try {
              if (writable!.abort) await writable!.abort();
              else await writable!.close();
            } catch {
              // Ignore stream close errors during abort.
            }
          }
          await removeFile();
        },
      };
    }
  }

  // Fallback when OPFS is unavailable (private window, non-secure context, or test env): still bounded by maxBytes.
  const chunks: Blob[] = [];
  let written = 0;
  return {
    async write(chunk: Blob) {
      written += chunk.size;
      if (written > maxBytes) {
        chunks.length = 0;
        throw new VideoCompressError("too_large");
      }
      chunks.push(chunk);
    },
    bytesWritten: () => written,
    async finish() {
      const file = new File(chunks, outputName, { type: mimeType, lastModified: Date.now() });
      chunks.length = 0;
      return { file, cleanup: async () => {} };
    },
    async abort() {
      chunks.length = 0;
    },
  };
}

function makeAbortError(): DOMException {
  return new DOMException("aborted", "AbortError");
}

function checkAborted(signal?: AbortSignal) {
  if (signal?.aborted) throw makeAbortError();
}

type ExtendedVideoElement = HTMLVideoElement & {
  audioTracks?: { length: number };
  mozHasAudio?: boolean;
  webkitAudioDecodedByteCount?: number;
  requestVideoFrameCallback?: (cb: () => void) => number;
  cancelVideoFrameCallback?: (id: number) => void;
};

async function loadVideoMetadata(video: ExtendedVideoElement, signal?: AbortSignal, waitForFirstFrame = false): Promise<{ width: number; height: number; duration: number }> {
  const readyEvent = waitForFirstFrame ? "loadeddata" : "loadedmetadata";
  return new Promise((resolve, reject) => {
    const clean = () => {
      video.removeEventListener(readyEvent, onLoaded);
      video.removeEventListener("error", onError);
      signal?.removeEventListener("abort", onAbort);
    };
    const onLoaded = () => {
      clean();
      resolve({ width: video.videoWidth, height: video.videoHeight, duration: video.duration });
    };
    const onError = () => {
      clean();
      reject(new VideoCompressError("unsupported_format"));
    };
    const onAbort = () => {
      clean();
      reject(makeAbortError());
    };
    if (signal?.aborted) {
      onAbort();
      return;
    }
    if (waitForFirstFrame ? video.readyState >= 2 : video.readyState >= 1) {
      onLoaded();
      return;
    }
    video.addEventListener(readyEvent, onLoaded, { once: true });
    video.addEventListener("error", onError, { once: true });
    signal?.addEventListener("abort", onAbort, { once: true });
  });
}

async function resumeAudioContext(ctx: AudioContext, signal?: AbortSignal): Promise<boolean> {
  checkAborted(signal);
  if (ctx.state === "running") return true;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let onAbort: (() => void) | undefined;
  try {
    const resumePromise = ctx.resume();
    resumePromise.catch(() => {});
    await Promise.race([
      resumePromise,
      new Promise<void>((_, reject) => {
        timer = setTimeout(() => reject(new Error("audio_resume_timeout")), 2000);
        if (signal) {
          onAbort = () => reject(makeAbortError());
          signal.addEventListener("abort", onAbort, { once: true });
        }
      }),
    ]);
  } catch (e) {
    if (e instanceof DOMException && e.name === "AbortError") throw e;
    return false;
  } finally {
    if (timer !== undefined) clearTimeout(timer);
    if (onAbort) signal?.removeEventListener("abort", onAbort);
  }
  checkAborted(signal);
  return (ctx.state as AudioContextState) === "running";
}

type PassOutcome = {
  ok: true;
  file: File;
  cleanup: () => Promise<void>;
} | {
  ok: false;
  overshotBytes: number;
};

async function runCompressionPass(opts: {
  sourceUrl: string;
  outputName: string;
  duration: number;
  plan: VideoCompressionPlan;
  format: RecorderFormat;
  needsAudio: boolean;
  containerAudio: ContainerAudioProbe;
  maxBytes: number;
  signal?: AbortSignal;
  onProgress?: (progress: number) => void;
}): Promise<PassOutcome> {
  checkAborted(opts.signal);
  const video = document.createElement("video") as ExtendedVideoElement;
  video.preload = "auto";
  video.playsInline = true;
  video.muted = !opts.needsAudio;
  video.volume = opts.needsAudio ? 1 : 0;
  video.src = opts.sourceUrl;

  let audioCtx: AudioContext | null = null;
  let canvasStream: MediaStream | null = null;
  let combinedStream: MediaStream | null = null;
  let recorder: MediaRecorder | null = null;
  let rvfcId: number | null = null;
  let drawTimer: ReturnType<typeof setInterval> | null = null;
  let stopped = false;
  let mediaCleaned = false;
  let acceptingChunks = true;
  let cleanPlayback: (() => void) | null = null;
  let sink: ChunkSink | null = null;
  let writeChain = Promise.resolve();
  let sinkError: unknown = null;

  const stopTracks = (stream: MediaStream | null) => {
    stream?.getTracks().forEach((track) => {
      try { track.stop(); } catch { /* ignore */ }
    });
  };

  const cleanupMedia = async () => {
    if (mediaCleaned) return;
    mediaCleaned = true;
    stopped = true;
    cleanPlayback?.();
    cleanPlayback = null;
    if (rvfcId !== null && typeof video.cancelVideoFrameCallback === "function") {
      try { video.cancelVideoFrameCallback(rvfcId); } catch { /* ignore */ }
      rvfcId = null;
    }
    if (drawTimer !== null) {
      clearInterval(drawTimer);
      drawTimer = null;
    }
    try {
      if (recorder && recorder.state !== "inactive") recorder.stop();
    } catch { /* ignore */ }
    try {
      video.pause();
      video.removeAttribute("src");
      video.load();
    } catch { /* ignore */ }
    stopTracks(combinedStream);
    stopTracks(canvasStream);
    if (audioCtx) {
      const closing = audioCtx;
      audioCtx = null;
      await closing.close().catch(() => {});
    }
  };

  try {
    await loadVideoMetadata(video, opts.signal, true);
    checkAborted(opts.signal);

    const canvas = document.createElement("canvas");
    canvas.width = opts.plan.width;
    canvas.height = opts.plan.height;
    const ctx = canvas.getContext("2d");
    if (!ctx || typeof canvas.captureStream !== "function") {
      throw new VideoCompressError("unsupported_browser");
    }
    // Paint the decoded first frame before starting capture so output never starts with a black lead-in frame.
    if (video.readyState >= 2) {
      ctx.drawImage(video, 0, 0, canvas.width, canvas.height);
    }
    canvasStream = canvas.captureStream(opts.plan.fps);
    const tracks: MediaStreamTrack[] = [...canvasStream.getVideoTracks()];

    if (opts.needsAudio) {
      const AudioCtor = typeof AudioContext !== "undefined"
        ? AudioContext
        : (globalThis as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext;
      if (!AudioCtor) {
        throw new VideoCompressError("audio_unsupported");
      }
      audioCtx = new AudioCtor();
      const running = await resumeAudioContext(audioCtx, opts.signal);
      if (!running) {
        throw new VideoCompressError("audio_unsupported");
      }
      const sourceNode = audioCtx.createMediaElementSource(video);
      const destNode = audioCtx.createMediaStreamDestination();
      // Route only to MediaRecorder's MediaStreamDestination, never to audioCtx.destination, so playback stays silent.
      sourceNode.connect(destNode);
      const audioTracks = destNode.stream.getAudioTracks();
      if (!audioTracks.length) {
        throw new VideoCompressError("audio_unsupported");
      }
      tracks.push(...audioTracks);
    }

    combinedStream = new MediaStream(tracks);
    const recorderOptions: MediaRecorderOptions = {
      mimeType: opts.format.mimeType,
      videoBitsPerSecond: opts.plan.videoBitsPerSecond,
      ...(opts.needsAudio && opts.plan.audioBitsPerSecond > 0
        ? { audioBitsPerSecond: opts.plan.audioBitsPerSecond }
        : {}),
    };
    try {
      recorder = new MediaRecorder(combinedStream, recorderOptions);
    } catch {
      throw new VideoCompressError("unsupported_browser");
    }

    const actualMime = recorder.mimeType || opts.format.mimeType;
    sink = await createChunkSink(opts.outputName, actualMime, opts.maxBytes);
    checkAborted(opts.signal);

    let lastProgressAt = 0;
    let lastProgress = -1;
    const reportProgress = () => {
      if (!opts.onProgress || opts.duration <= 0) return;
      const now = Date.now();
      const ratio = Math.min(0.99, Math.max(0, video.currentTime / opts.duration));
      if (now - lastProgressAt >= 180 || Math.abs(ratio - lastProgress) >= 0.02) {
        lastProgressAt = now;
        lastProgress = ratio;
        opts.onProgress(ratio);
      }
    };

    const drawCurrentFrame = () => {
      if (stopped || video.readyState < 2) return;
      ctx.drawImage(video, 0, 0, canvas.width, canvas.height);
      reportProgress();
    };

    const scheduleVideoFrame = () => {
      if (stopped) return;
      if (typeof video.requestVideoFrameCallback === "function") {
        rvfcId = video.requestVideoFrameCallback(() => {
          rvfcId = null;
          drawCurrentFrame();
          if (!stopped && !video.ended) scheduleVideoFrame();
        });
      }
    };

    let finishRecording!: () => void;
    let failRecording!: (err: unknown) => void;
    const recorderDone = new Promise<void>((resolve, reject) => {
      finishRecording = resolve;
      failRecording = reject;
    });
    // Avoid unhandled rejection if playback aborts before recorder.onerror settles.
    recorderDone.catch(() => {});

    let playbackEnded = false;
    let recorderStoppedEarly = false;

    recorder.ondataavailable = (event: BlobEvent) => {
      if (!event.data || event.data.size === 0 || sinkError || !acceptingChunks) return;
      const chunk = event.data;
      writeChain = writeChain.then(async () => {
        if (sinkError || !acceptingChunks || !sink) return;
        try {
          await sink.write(chunk);
        } catch (err) {
          sinkError = err;
          acceptingChunks = false;
          try {
            if (recorder && recorder.state !== "inactive") recorder.stop();
          } catch {
            failRecording(err);
          }
          try { video.pause(); } catch { /* ignore */ }
        }
      });
    };
    recorder.onstop = () => {
      if (!playbackEnded && !sinkError) {
        recorderStoppedEarly = true;
      }
      finishRecording();
    };
    recorder.onerror = (event: Event) => {
      const err = (event as { error?: unknown }).error;
      failRecording(err ?? new VideoCompressError("failed"));
    };

    const playbackDone = new Promise<void>((resolve, reject) => {
      const onEnded = () => {
        playbackEnded = true;
        clean();
        resolve();
      };
      const onError = () => {
        clean();
        reject(new VideoCompressError("unsupported_format"));
      };
      const onAbortPlay = () => {
        clean();
        reject(makeAbortError());
      };
      const clean = () => {
        video.removeEventListener("ended", onEnded);
        video.removeEventListener("error", onError);
        video.removeEventListener("timeupdate", reportProgress);
        opts.signal?.removeEventListener("abort", onAbortPlay);
        if (cleanPlayback === clean) cleanPlayback = null;
      };
      cleanPlayback = clean;
      if (opts.signal?.aborted) {
        onAbortPlay();
        return;
      }
      video.addEventListener("ended", onEnded, { once: true });
      video.addEventListener("error", onError, { once: true });
      video.addEventListener("timeupdate", reportProgress);
      opts.signal?.addEventListener("abort", onAbortPlay, { once: true });
    });
    // Avoid unhandled rejection if the pass exits via recorderDone, sinkError, or video.play() failure.
    playbackDone.catch(() => {});

    recorder.start(RECORDER_TIMESLICE_MS);
    scheduleVideoFrame();
    // Backup timer keeps frames flowing if a background tab throttles video-frame callbacks.
    drawTimer = setInterval(drawCurrentFrame, Math.max(33, Math.round(1000 / opts.plan.fps)));

    try {
      await video.play();
    } catch (e) {
      if (opts.signal?.aborted) throw makeAbortError();
      if (e instanceof DOMException && e.name === "NotAllowedError") {
        throw new VideoCompressError("audio_unsupported");
      }
      throw new VideoCompressError("unsupported_format");
    }

    const recorderExit = recorderDone.then(
      async () => {
        await writeChain;
        if (sinkError) throw sinkError;
        if (recorderStoppedEarly || !playbackEnded) throw new VideoCompressError("failed");
      },
      async (err) => {
        await writeChain;
        throw sinkError ?? err;
      },
    );
    recorderExit.catch(() => {});

    await Promise.race([playbackDone, recorderExit]);

    checkAborted(opts.signal);
    if (sinkError) throw sinkError;
    if (recorderStoppedEarly || !playbackEnded) {
      await writeChain;
      if (sinkError) throw sinkError;
      throw new VideoCompressError("failed");
    }

    // Draw the final frame before stopping the recorder.
    drawCurrentFrame();
    const audioDecodedBytes = typeof video.webkitAudioDecodedByteCount === "number"
      ? video.webkitAudioDecodedByteCount
      : undefined;
    const endedAt = video.currentTime;

    if (recorder.state !== "inactive") {
      recorder.stop();
    }
    try {
      await recorderDone;
    } catch (recErr) {
      await writeChain;
      throw sinkError ?? recErr;
    }
    await writeChain;
    if (sinkError) throw sinkError;
    if (recorderStoppedEarly) throw new VideoCompressError("failed");
    checkAborted(opts.signal);

    // Guard against silent audio loss: if the container declared an audio track and Chromium decoded zero audio bytes,
    // the browser could not decode the audio codec (e.g. AC-3/DTS). Refuse instead of uploading a muted copy.
    if (opts.containerAudio === "audio" && audioDecodedBytes === 0) {
      throw new VideoCompressError("audio_unsupported");
    }
    // Guard against truncated playback (for example, corrupt stream ending far short of its declared duration).
    if (opts.duration >= 1 && (!Number.isFinite(endedAt) || endedAt < opts.duration * 0.75)) {
      throw new VideoCompressError("unsupported_format");
    }

    const finished = await sink.finish();
    sink = null;
    if (finished.file.size === 0) {
      await finished.cleanup();
      throw new VideoCompressError("failed");
    }
    if (finished.file.size > opts.maxBytes) {
      const overshotBytes = finished.file.size;
      await finished.cleanup();
      return { ok: false, overshotBytes };
    }
    return { ok: true, file: finished.file, cleanup: finished.cleanup };
  } catch (err) {
    acceptingChunks = false;
    await cleanupMedia();
    await writeChain.catch(() => {});
    if (err instanceof VideoCompressError && err.code === "too_large" && sink) {
      const overshotBytes = Math.max(opts.maxBytes + 1, sink.bytesWritten());
      await sink.abort();
      sink = null;
      checkAborted(opts.signal);
      return { ok: false, overshotBytes };
    }
    if (sink) {
      await sink.abort();
      sink = null;
    }
    throw err;
  } finally {
    await cleanupMedia();
  }
}

/**
 * Compresses an oversized video locally into a browser-native MP4 or WebM copy within `maxBytes`, leaving the original
 * `File` intact. Videos already within `maxBytes` pass through untouched.
 */
export async function compressVideoFile(file: File, opts: CompressVideoOptions = {}): Promise<CompressedVideoResult> {
  const maxBytes = opts.maxBytes ?? DEFAULT_VIDEO_LIMIT_BYTES;
  checkAborted(opts.signal);
  if (file.size <= maxBytes) {
    return { file, compressed: false, cleanup: async () => {} };
  }
  if (typeof document === "undefined" || typeof URL === "undefined" || typeof MediaRecorder === "undefined") {
    throw new VideoCompressError("unsupported_browser");
  }

  const containerAudio = await probeContainerAudio(file);
  checkAborted(opts.signal);

  const sourceUrl = URL.createObjectURL(file);
  try {
    const probeVideo = document.createElement("video") as ExtendedVideoElement;
    probeVideo.preload = "metadata";
    probeVideo.playsInline = true;
    probeVideo.muted = true;
    probeVideo.src = sourceUrl;

    let meta: { width: number; height: number; duration: number };
    let runtimeHasAudio: boolean | undefined;
    try {
      meta = await loadVideoMetadata(probeVideo, opts.signal);
      if (probeVideo.audioTracks && typeof probeVideo.audioTracks.length === "number") {
        runtimeHasAudio = probeVideo.audioTracks.length > 0;
      } else if (typeof probeVideo.mozHasAudio === "boolean") {
        runtimeHasAudio = probeVideo.mozHasAudio;
      }
    } finally {
      try {
        probeVideo.removeAttribute("src");
        probeVideo.load();
      } catch { /* ignore */ }
    }

    checkAborted(opts.signal);
    const confirmedSilent = containerAudio === "silent" && runtimeHasAudio !== true;
    const needsAudio = !confirmedSilent;
    const format = selectRecorderFormat(needsAudio);
    if (!format) {
      throw new VideoCompressError(needsAudio ? "audio_unsupported" : "unsupported_browser");
    }

    const outputName = compressedVideoName(file.name, format.ext);
    let plan = planVideoCompression({
      width: meta.width,
      height: meta.height,
      duration: meta.duration,
      hasAudio: needsAudio,
      maxBytes,
    });

    for (let attempt = 0; attempt < 2; attempt++) {
      checkAborted(opts.signal);
      const outcome = await runCompressionPass({
        sourceUrl,
        outputName,
        duration: meta.duration,
        plan,
        format,
        needsAudio,
        containerAudio,
        maxBytes,
        signal: opts.signal,
        onProgress: opts.onProgress,
      });
      if (outcome.ok) {
        opts.onProgress?.(1);
        return {
          file: outcome.file,
          duration: meta.duration,
          compressed: true,
          cleanup: outcome.cleanup,
        };
      }
      if (attempt === 0) {
        // VBR overshoot: tighten budget proportionally and step down one resolution tier for the retry pass.
        const ratio = Math.min(0.72, (maxBytes * 0.84) / Math.max(outcome.overshotBytes, maxBytes + 1));
        plan = planVideoCompression({
          width: meta.width,
          height: meta.height,
          duration: meta.duration,
          hasAudio: needsAudio,
          maxBytes,
          budgetFactor: plan.budgetFactor * ratio,
          tierStepDown: 1,
        });
      }
    }
    throw new VideoCompressError("too_large");
  } finally {
    URL.revokeObjectURL(sourceUrl);
  }
}
