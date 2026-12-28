// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../../test/mbt-engine";
import { recording as recordingModule } from "../module";
import type { Recording } from "./recorder";

const mocks = vi.hoisted(() => ({
  grabShared: vi.fn<() => Promise<ImageBitmap | null>>(),
  api: vi.fn<(...args: unknown[]) => Promise<unknown>>(),
}));

vi.mock("./recorder", async (orig) => ({
  ...(await orig<typeof import("./recorder")>()),
  grabShared: () => mocks.grabShared(),
}));

vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: (...args: unknown[]) => mocks.api(...args),
}));

import { PhotoButton, PhotoStrip } from "./LivePhotos";
import { addPhoto, livePhotos, photosRecording, setPhotoDeps } from "./meeting-photos";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface FakeBitmap {
  width: number;
  height: number;
  closed: boolean;
  close: ReturnType<typeof vi.fn>;
}

function makeJpegBlob(): Blob {
  const bytes = new Uint8Array([0xff, 0xd8, 0xff]);
  const blob = new Blob([bytes], { type: "image/jpeg" });
  if (typeof blob.arrayBuffer !== "function") {
    blob.arrayBuffer = async () => bytes.buffer;
  }
  return blob;
}

function fakeBitmap(): FakeBitmap {
  const b: FakeBitmap = {
    width: 100,
    height: 100,
    closed: false,
    close: vi.fn(() => {
      b.closed = true;
    }),
  };
  return b;
}

function makeRec(over: Partial<Recording> = {}): Recording {
  return {
    phase: "recording",
    id: "rec-a",
    title: "Meeting",
    source: "screen",
    shared: true,
    screen: true,
    startedAt: 1_700_000_000_000,
    seconds: 10,
    lines: [],
    interim: null,
    link: "live",
    problem: null,
    error: null,
    bookmarks: [],
    ...over,
  };
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  await act(async () => {
    for (let i = 0; i < 10; i++) await Promise.resolve();
  });
};

function dispatchImagePaste(file: File): ClipboardEvent {
  const ev = new Event("paste", { bubbles: true, cancelable: true }) as ClipboardEvent;
  Object.defineProperty(ev, "clipboardData", { value: { files: [file] } });
  document.dispatchEvent(ev);
  return ev;
}

beforeEach(async () => {
  await initI18n("en", recordingModule.locales!);
  mocks.grabShared.mockReset();
  mocks.api.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  setPhotoDeps(null);
  vi.restoreAllMocks();
});

describe("LivePhotos concurrency, starting-phase paste, and switch fencing", () => {
  it("ignores pasted images while the recording is still starting", async () => {
    const posts: Array<{ recording: string; body: Record<string, unknown> }> = [];
    setPhotoDeps({
      encode: async () => makeJpegBlob(),
      post: async (recId, body) => {
        posts.push({ recording: recId, body });
      },
      uuid: () => "photo-1",
      objectURL: () => "blob:1",
      revoke: vi.fn(),
    });

    await act(async () => {
      root.render(<PhotoButton rec={makeRec({ id: "rec-starting", phase: "starting" })} />);
    });
    await flush();

    const file = new File([new Uint8Array([1, 2, 3])], "shot.png", { type: "image/png" });
    let ev!: ClipboardEvent;
    await act(async () => {
      ev = dispatchImagePaste(file);
    });
    await flush();

    expect(ev.defaultPrevented).toBe(false);
    expect(posts).toHaveLength(0);
  });

  it("blocks synchronous duplicate Screenshot clicks before re-render", async () => {
    let resolveGrab!: (bmp: ImageBitmap | null) => void;
    mocks.grabShared.mockImplementation(() => new Promise((res) => { resolveGrab = res; }));
    const posts: Array<{ recording: string; body: Record<string, unknown> }> = [];
    let seq = 0;
    setPhotoDeps({
      encode: async () => makeJpegBlob(),
      post: async (recId, body) => { posts.push({ recording: recId, body }); },
      uuid: () => `p-${++seq}`,
      objectURL: () => `blob:${seq}`,
      revoke: vi.fn(),
    });

    await act(async () => {
      root.render(<PhotoButton rec={makeRec({ id: "rec-a", seconds: 12 })} />);
    });
    await flush();

    const btn = host.querySelector<HTMLButtonElement>("[data-testid=meeting-screenshot]")!;
    await act(async () => {
      btn.click();
      btn.click();
    });
    expect(mocks.grabShared).toHaveBeenCalledTimes(1);

    const bmp = fakeBitmap();
    await act(async () => resolveGrab(bmp as unknown as ImageBitmap));
    await flush();
    expect(posts).toHaveLength(1);
  });

  it("closes stale grabbed ImageBitmap and does not wipe the new recording's strip on recording switch or unmount", async () => {
    const grabResolvers: Array<(bmp: ImageBitmap | null) => void> = [];
    mocks.grabShared.mockImplementation(() => new Promise((res) => { grabResolvers.push(res); }));
    const posts: Array<{ recording: string; body: Record<string, unknown> }> = [];
    const revoke = vi.fn();
    let seq = 0;
    setPhotoDeps({
      encode: async (img) => {
        if ("close" in img && typeof img.close === "function") img.close();
        return makeJpegBlob();
      },
      post: async (recId, body) => { posts.push({ recording: recId, body }); },
      uuid: () => `p3-${++seq}`,
      objectURL: () => `blob:t3-${seq}`,
      revoke,
    });

    const recA = makeRec({ id: "rec-a", seconds: 5 });
    const recB = makeRec({ id: "rec-b", seconds: 1 });
    await act(async () => {
      root.render(
        <>
          <PhotoButton rec={recA} />
          <PhotoStrip rec={recA} />
        </>,
      );
    });
    await flush();

    // Start screenshot grab on rec-a
    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-testid=meeting-screenshot]")!.click();
    });
    expect(grabResolvers).toHaveLength(1);

    // Switch to rec-b and add a photo to rec-b
    await act(async () => {
      root.render(
        <>
          <PhotoButton rec={recB} />
          <PhotoStrip rec={recB} />
        </>,
      );
    });
    await act(async () => {
      await addPhoto("rec-b", 2, new Blob([new Uint8Array([1])], { type: "image/png" }));
    });
    await flush();
    expect(photosRecording()).toBe("rec-b");
    expect(livePhotos()).toHaveLength(1);
    const recBUrl = livePhotos()[0]!.url;
    revoke.mockClear();

    // Now rec-a's grabShared resolves late: must close the bitmap and MUST NOT wipe rec-b's strip or revoke rec-b's URL
    const staleBmp = fakeBitmap();
    await act(async () => grabResolvers[0]!(staleBmp as unknown as ImageBitmap));
    await flush();

    expect(staleBmp.close).toHaveBeenCalledTimes(1);
    expect(photosRecording()).toBe("rec-b");
    expect(livePhotos()).toHaveLength(1);
    expect(revoke).not.toHaveBeenCalledWith(recBUrl);
    expect(posts.filter((p) => p.recording === "rec-a")).toHaveLength(0);

    // Start grab on rec-b, then unmount before it resolves: bitmap must still be closed and not uploaded
    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-testid=meeting-screenshot]")!.click();
    });
    expect(grabResolvers).toHaveLength(2);
    await act(async () => root.unmount());
    const unmountedBmp = fakeBitmap();
    await act(async () => grabResolvers[1]!(unmountedBmp as unknown as ImageBitmap));
    await flush();
    expect(unmountedBmp.close).toHaveBeenCalledTimes(1);
    expect(posts).toHaveLength(1);

    root = createRoot(host);
  });

  it("URL-encodes recording IDs in default browser photo POST path", async () => {
    mocks.api.mockResolvedValue({ ok: true });
    setPhotoDeps({
      encode: async () => makeJpegBlob(),
      uuid: () => "enc-1",
      objectURL: () => "blob:enc-1",
      revoke: vi.fn(),
    });

    await addPhoto("rec/a?b", 4, new Blob([new Uint8Array([1])], { type: "image/png" }));
    expect(mocks.api).toHaveBeenCalledWith(
      "/recordings/rec%2Fa%3Fb/photos",
      expect.objectContaining({ method: "POST" }),
    );
  });

  it("preserves grab single-flight, bitmap cleanup, and paste-phase gating across bounded seeded interleavings", async () => {
    interface PendingGrab {
      id: number;
      recId: "rec-a" | "rec-b";
      epoch: number;
      resolve: (bmp: ImageBitmap | null) => void;
    }

    type Action =
      | { kind: "grab" }
      | { kind: "double_grab" }
      | { kind: "paste" }
      | { kind: "toggle_starting" }
      | { kind: "switch_rec"; recId: "rec-a" | "rec-b" }
      | { kind: "settle_grab"; grabId: number; hasFrame: boolean }
      | { kind: "remount" };

    interface ModelState {
      recId: "rec-a" | "rec-b";
      starting: boolean;
      epoch: number;
      inFlightGrabId: number | null;
      pendingGrabs: PendingGrab[];
      uploadedFor: Record<"rec-a" | "rec-b", number>;
      unclosedBitmaps: number;
    }

    const cov = {
      doubleGrabBlocked: 0,
      pasteIgnoredWhileStarting: 0,
      pasteAcceptedWhileRecording: 0,
      staleGrabClosedBitmap: 0,
      freshGrabUploaded: 0,
      switchDuringGrab: 0,
      remountDuringGrab: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      let nextGrabId = 1;
      let grabCalls = 0;
      let activeEpoch = 1;
      let activeRec: "rec-a" | "rec-b" = "rec-a";
      let seq = 0;
      const uploaded: Record<"rec-a" | "rec-b", number> = { "rec-a": 0, "rec-b": 0 };
      const allBitmaps: FakeBitmap[] = [];
      let pendingQueue: PendingGrab[] = [];

      mocks.grabShared.mockImplementation(() => {
        grabCalls += 1;
        return new Promise((resolve) => {
          pendingQueue.push({ id: nextGrabId++, recId: activeRec, epoch: activeEpoch, resolve });
        });
      });

      setPhotoDeps({
        encode: async (img) => {
          if ("close" in img && typeof img.close === "function") img.close();
          return makeJpegBlob();
        },
        post: async (recId) => {
          if (recId === "rec-a" || recId === "rec-b") uploaded[recId] += 1;
        },
        uuid: () => `mbt-${++seq}`,
        objectURL: () => `blob:mbt-${seq}`,
        revoke: vi.fn(),
      });

      const renderRec = async (recId: "rec-a" | "rec-b", starting: boolean) => {
        await act(async () => {
          root.render(<PhotoButton rec={makeRec({ id: recId, phase: starting ? "starting" : "recording" })} />);
        });
        await flush();
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { grabDelta: number; uploadedA: number; uploadedB: number; unclosed: number; btnDisabled: boolean }
      > = {
        name: "live-photos-grab-paste-fencing",
        async initial() {
          nextGrabId = 1;
          grabCalls = 0;
          activeEpoch = 1;
          activeRec = "rec-a";
          uploaded["rec-a"] = 0;
          uploaded["rec-b"] = 0;
          allBitmaps.length = 0;
          pendingQueue = [];
          await act(async () => root.unmount());
          root = createRoot(host);
          await renderRec("rec-a", false);
          return {
            recId: "rec-a",
            starting: false,
            epoch: 1,
            inFlightGrabId: null,
            pendingGrabs: [],
            uploadedFor: { "rec-a": 0, "rec-b": 0 },
            unclosedBitmaps: 0,
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          list.push({ kind: "grab" });
          if (!s.starting && s.inFlightGrabId === null) list.push({ kind: "double_grab" });
          list.push({ kind: "paste" });
          list.push({ kind: "toggle_starting" });
          list.push({ kind: "switch_rec", recId: s.recId === "rec-a" ? "rec-b" : "rec-a" });
          if (s.pendingGrabs.length > 0) {
            const g = rng.pick(s.pendingGrabs);
            list.push({ kind: "settle_grab", grabId: g.id, hasFrame: rng.bool(0.75) });
          }
          list.push({ kind: "remount" });
          return list;
        },
        async step(s: ModelState, action: Action) {
          const grabsBefore = grabCalls;
          let next: ModelState = {
            ...s,
            pendingGrabs: [...s.pendingGrabs],
            uploadedFor: { ...s.uploadedFor },
          };

          switch (action.kind) {
            case "grab": {
              const btn = host.querySelector<HTMLButtonElement>("[data-testid=meeting-screenshot]")!;
              await act(async () => btn.click());
              await flush();
              if (!s.starting && s.inFlightGrabId === null) {
                const created = pendingQueue[pendingQueue.length - 1]!;
                next.inFlightGrabId = created.id;
                next.pendingGrabs.push(created);
              }
              break;
            }
            case "double_grab": {
              const btn = host.querySelector<HTMLButtonElement>("[data-testid=meeting-screenshot]")!;
              await act(async () => {
                btn.click();
                btn.click();
              });
              await flush();
              cov.doubleGrabBlocked += 1;
              if (!s.starting && s.inFlightGrabId === null) {
                const created = pendingQueue[pendingQueue.length - 1]!;
                next.inFlightGrabId = created.id;
                next.pendingGrabs.push(created);
              }
              break;
            }
            case "paste": {
              const file = new File([new Uint8Array([1, 2])], "p.png", { type: "image/png" });
              await act(async () => {
                dispatchImagePaste(file);
              });
              await flush();
              if (s.starting) {
                cov.pasteIgnoredWhileStarting += 1;
              } else {
                cov.pasteAcceptedWhileRecording += 1;
                next.uploadedFor[s.recId] += 1;
              }
              break;
            }
            case "toggle_starting": {
              const nextStarting = !s.starting;
              await renderRec(s.recId, nextStarting);
              next.starting = nextStarting;
              break;
            }
            case "switch_rec": {
              if (s.inFlightGrabId !== null) cov.switchDuringGrab += 1;
              activeEpoch += 1;
              activeRec = action.recId;
              await renderRec(action.recId, s.starting);
              next.recId = action.recId;
              next.epoch = activeEpoch;
              next.inFlightGrabId = null;
              break;
            }
            case "settle_grab": {
              const target = next.pendingGrabs.find((g) => g.id === action.grabId)!;
              next.pendingGrabs = next.pendingGrabs.filter((g) => g.id !== action.grabId);
              const bmp = action.hasFrame ? fakeBitmap() : null;
              if (bmp) allBitmaps.push(bmp);
              const isCurrent = target.epoch === s.epoch && target.recId === s.recId && s.inFlightGrabId === target.id;
              await act(async () => target.resolve(bmp as unknown as ImageBitmap | null));
              await flush();
              if (isCurrent) {
                next.inFlightGrabId = null;
                if (bmp && !s.starting) {
                  cov.freshGrabUploaded += 1;
                  next.uploadedFor[target.recId] += 1;
                } else if (bmp) {
                  cov.staleGrabClosedBitmap += 1;
                }
              } else if (bmp) {
                cov.staleGrabClosedBitmap += 1;
              }
              break;
            }
            case "remount": {
              if (s.inFlightGrabId !== null) cov.remountDuringGrab += 1;
              activeEpoch += 1;
              await act(async () => root.unmount());
              root = createRoot(host);
              await renderRec(s.recId, s.starting);
              next.epoch = activeEpoch;
              next.inFlightGrabId = null;
              break;
            }
          }

          const btn = host.querySelector<HTMLButtonElement>("[data-testid=meeting-screenshot]")!;
          return {
            state: next,
            observed: {
              grabDelta: grabCalls - grabsBefore,
              uploadedA: uploaded["rec-a"],
              uploadedB: uploaded["rec-b"],
              unclosed: allBitmaps.filter((b) => !b.closed).length,
              btnDisabled: btn.disabled,
            },
          };
        },
        invariants({ stateBefore, stateAfter, action, observed }) {
          const errs: string[] = [];
          const expectedGrab =
            (action.kind === "grab" || action.kind === "double_grab") &&
            !stateBefore.starting &&
            stateBefore.inFlightGrabId === null
              ? 1
              : 0;
          if (observed.grabDelta !== expectedGrab) {
            errs.push(`grabDelta=${observed.grabDelta} expected=${expectedGrab} on ${action.kind}`);
          }
          if (observed.uploadedA !== stateAfter.uploadedFor["rec-a"] || observed.uploadedB !== stateAfter.uploadedFor["rec-b"]) {
            errs.push(`uploads=(${observed.uploadedA},${observed.uploadedB}) expected=(${stateAfter.uploadedFor["rec-a"]},${stateAfter.uploadedFor["rec-b"]})`);
          }
          if (observed.unclosed !== 0) {
            errs.push(`leaked ${observed.unclosed} unclosed ImageBitmap(s)`);
          }
          const expectedDisabled = stateAfter.starting || stateAfter.inFlightGrabId !== null;
          if (observed.btnDisabled !== expectedDisabled) {
            errs.push(`btnDisabled=${String(observed.btnDisabled)} expected=${String(expectedDisabled)}`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    };

    for (let seed = 1; seed <= 25; seed++) {
      await runSeed(seed, 30);
    }

    expect(cov.doubleGrabBlocked).toBeGreaterThan(0);
    expect(cov.pasteIgnoredWhileStarting).toBeGreaterThan(0);
    expect(cov.pasteAcceptedWhileRecording).toBeGreaterThan(0);
    expect(cov.staleGrabClosedBitmap).toBeGreaterThan(0);
    expect(cov.freshGrabUploaded).toBeGreaterThan(0);
    expect(cov.switchDuringGrab).toBeGreaterThan(0);
    expect(cov.remountDuringGrab).toBeGreaterThan(0);
  });
});
