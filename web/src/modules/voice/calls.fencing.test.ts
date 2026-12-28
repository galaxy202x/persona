// @vitest-environment jsdom
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import type { VoiceAudio, VoiceConversation, VoiceDeps, VoiceSocket } from "./conversation";

const reported = vi.hoisted(() => ({ list: [] as { boundary: string; chunk: boolean }[] }));
const outsideCalls = vi.hoisted(() => ({ current: null as unknown }));
vi.mock("../../lib/error-hook", async (load) => ({
  ...(await load<typeof import("../../lib/error-hook")>()),
  reportBoundary: (_e: unknown, boundary: string, chunk: boolean) => void reported.list.push({ boundary, chunk }),
}));
vi.mock("./outside", () => ({
  showOutside: (c: unknown) => {
    outsideCalls.current = c;
  },
}));

interface FakeAudioContextRecord {
  rate?: number;
  closed: boolean;
}

const contexts: FakeAudioContextRecord[] = [];
class FakeContext {
  closed = false;
  rate?: number;
  destination = {};
  constructor(o?: { sampleRate?: number }) {
    this.rate = o?.sampleRate;
    contexts.push(this);
  }
  resume = () => Promise.resolve();
  close() {
    this.closed = true;
    return Promise.resolve();
  }
  createConstantSource() {
    return { offset: { value: 0 }, connect: () => {}, disconnect: () => {}, start: () => {}, stop: () => {} };
  }
}

interface FakeCallHarness {
  deps: VoiceDeps;
  sockets: (VoiceSocket & { closed: boolean; sent: unknown[] })[];
  audioStopped: () => number;
}

function fakeDeps(): FakeCallHarness {
  const sockets: (VoiceSocket & { closed: boolean; sent: unknown[] })[] = [];
  let stopCount = 0;
  const audio: VoiceAudio = {
    start: async () => {},
    setInputRate: () => {},
    setMuted: () => {},
    play: () => {},
    clear: () => {},
    cue: () => {},
    stop: () => {
      stopCount += 1;
    },
    levels: () => ({ input: 0, output: 0 }),
    cancelsEcho: true,
  };
  const deps: VoiceDeps = {
    socketURL: () => "ws://127.0.0.1/api/v1/extensions/voice/ws?token=t",
    openSocket: () => {
      const s = {
        binaryType: "",
        readyState: 1,
        onopen: null,
        onmessage: null,
        onclose: null,
        closed: false,
        sent: [] as unknown[],
        send: (d: unknown) => void s.sent.push(d),
        close: () => {
          s.closed = true;
          s.readyState = 3;
        },
      };
      sockets.push(s);
      return s;
    },
    audio: () => audio,
    probe: async () => null,
    resolveModel: async () => ({ ok: true, model: "rt/m1" }),
    voice: () => undefined,
    session: () => undefined,
    now: () => 0,
    setTimer: () => 0,
    clearTimer: () => {},
  };
  return { deps, sockets, audioStopped: () => stopCount };
}

function switchCredentialFromAnotherTab(nextToken: string): void {
  const prev = localStorage.getItem("persona.token");
  localStorage.setItem("persona.token", nextToken);
  localStorage.setItem("jarvis.token", nextToken);
  window.dispatchEvent(new StorageEvent("storage", {
    key: "persona.token",
    oldValue: prev,
    newValue: nextToken,
    storageArea: localStorage,
  }));
}

const flush = async () => {
  for (let i = 0; i < 4; i++) {
    await Promise.resolve();
  }
};

const baseOwner = { mid: "m1", sid: "s1", owner: "page-1", extensionID: "voice", recent: [], label: "Assistant A" };

let seq = 0;

beforeAll(() => import("./calls").then(() => import("./call-stack")), 30_000);

beforeEach(() => {
  vi.resetModules();
  localStorage.clear();
  contexts.length = 0;
  reported.list = [];
  outsideCalls.current = null;
  vi.stubGlobal("AudioContext", FakeContext);
  vi.stubGlobal("navigator", { mediaDevices: { getUserMedia: () => new Promise(() => {}) } });
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("voiceCalls credential owner fencing", () => {
  it("ends live attached and detached calls and tears down outside/beforeunload state on same-tab and cross-tab credential switches", async () => {
    const apiMod = await import("../../lib/api");
    const { voiceCalls } = await import("./calls");
    apiMod.setToken(`voice-owner-a-${++seq}`);

    const addSpy = vi.spyOn(window, "addEventListener");
    const removeSpy = vi.spyOn(window, "removeEventListener");

    // 1. Live attached call ended on same-tab credential switch.
    const h1 = fakeDeps();
    const call1 = await voiceCalls.start({ ...baseOwner, deps: h1.deps });
    expect(call1).not.toBeNull();
    await flush();
    expect(voiceCalls.current).toBe(call1);
    expect(outsideCalls.current).not.toBeNull();
    expect(addSpy.mock.calls.some(([type]) => type === "beforeunload")).toBe(true);

    apiMod.setToken(`voice-owner-b-${++seq}`);
    expect(voiceCalls.current).toBeNull();
    expect(voiceCalls.liveLabel).toBeNull();
    expect(voiceCalls.callOn(baseOwner)).toBeNull();
    expect(call1!.over).toBe(true);
    expect(h1.audioStopped()).toBeGreaterThanOrEqual(1);
    expect(outsideCalls.current).toBeNull();
    expect(removeSpy.mock.calls.some(([type]) => type === "beforeunload")).toBe(true);

    // 2. Detached live call ended on cross-tab StorageEvent credential switch.
    const h2 = fakeDeps();
    const call2 = await voiceCalls.start({ ...baseOwner, deps: h2.deps });
    expect(call2).not.toBeNull();
    voiceCalls.leave(baseOwner);
    expect(voiceCalls.current).toBe(call2);
    expect(voiceCalls.liveLabel).toBe("Assistant A");

    switchCredentialFromAnotherTab(`voice-owner-c-${++seq}`);
    expect(voiceCalls.current).toBeNull();
    expect(voiceCalls.liveLabel).toBeNull();
    expect(call2!.over).toBe(true);
    expect(outsideCalls.current).toBeNull();

    // Adopting under the new owner must NOT attach the prior owner's call.
    voiceCalls.adopt({ mid: "m1", sid: "s1", owner: "page-2" });
    expect(voiceCalls.callOn({ mid: "m1", sid: "s1", owner: "page-2" })).toBeNull();

    addSpy.mockRestore();
    removeSpy.mockRestore();
  });

  it("clears ended Continue/detached calls across credential switches so the new owner cannot see or resume them", async () => {
    const apiMod = await import("../../lib/api");
    const { voiceCalls } = await import("./calls");
    apiMod.setToken(`voice-ended-a-${++seq}`);

    // Attached ended call (Continue row).
    const h1 = fakeDeps();
    const call1 = await voiceCalls.start({ ...baseOwner, deps: h1.deps });
    call1!.end({ kind: "lost" });
    expect(voiceCalls.callOn(baseOwner)).toBe(call1);

    switchCredentialFromAnotherTab(`voice-ended-b-${++seq}`);
    expect(voiceCalls.current).toBeNull();
    expect(voiceCalls.callOn(baseOwner)).toBeNull();
    voiceCalls.resume(baseOwner);
    expect(voiceCalls.current).toBeNull();

    // Detached ended call waiting in live strip.
    const h2 = fakeDeps();
    const call2 = await voiceCalls.start({ ...baseOwner, deps: h2.deps });
    voiceCalls.leave(baseOwner);
    call2!.end({ kind: "lost" });
    expect(voiceCalls.current).toBe(call2);

    apiMod.setToken(`voice-ended-c-${++seq}`);
    expect(voiceCalls.current).toBeNull();
  });

  it("cancels pending start(), closes opened AudioContexts, and drops late load results/errors on credential switches", async () => {
    const apiMod = await import("../../lib/api");
    const { voiceCalls } = await import("./calls");
    apiMod.setToken(`voice-pending-a-${++seq}`);

    let resolveUi!: () => void;
    const uiPromise = new Promise<void>((res) => {
      resolveUi = res;
    });
    const pendingStart = voiceCalls.start({ ...baseOwner, ui: () => uiPromise });
    expect(contexts).toHaveLength(2);
    expect(contexts.every((c) => !c.closed)).toBe(true);

    // Cross-tab switch while call-stack/ui load is still pending.
    switchCredentialFromAnotherTab(`voice-pending-b-${++seq}`);
    expect(contexts.every((c) => c.closed)).toBe(true);

    resolveUi();
    expect(await pendingStart).toBeNull();
    expect(voiceCalls.current).toBeNull();
    expect(reported.list).toEqual([]);
  });

  it("drops pending start() and its chunk-load error even if another tab writes localStorage before storage event arrives", async () => {
    const apiMod = await import("../../lib/api");
    const { voiceCalls } = await import("./calls");
    apiMod.setToken(`voice-pending-err-a-${++seq}`);

    let rejectUi!: (e: Error) => void;
    const uiPromise = new Promise<void>((_, rej) => {
      rejectUi = rej;
    });
    const pendingStart = voiceCalls.start({ ...baseOwner, ui: () => uiPromise });
    expect(contexts).toHaveLength(2);

    // Another tab updates localStorage without delivering storage event before rejection settles.
    const nextToken = `voice-pending-err-b-${++seq}`;
    localStorage.setItem("persona.token", nextToken);
    localStorage.setItem("jarvis.token", nextToken);

    rejectUi(new TypeError("Chunk failed for old owner"));
    expect(await pendingStart).toBeNull();
    expect(contexts.every((c) => c.closed)).toBe(true);
    expect(reported.list).toEqual([]);
    expect(voiceCalls.current).toBeNull();
  });

  it("maintains single-owner call lifecycle and audio cleanup invariants across bounded seeded interleavings", async () => {
    type PageId = "page-1" | "page-2";
    type Action =
      | { kind: "start"; page: PageId; deferUi: boolean }
      | { kind: "settleUi"; ok: boolean }
      | { kind: "leave"; page: PageId }
      | { kind: "adopt"; page: PageId }
      | { kind: "callLost" }
      | { kind: "resume"; page: PageId }
      | { kind: "dismiss" }
      | { kind: "end" }
      | { kind: "switchOwner"; crossTab: boolean };

    interface PendingUi {
      id: number;
      ownerSeq: number;
      page: PageId;
      resolve: () => void;
      reject: (e: Error) => void;
      promise: Promise<VoiceConversation | null>;
    }

    interface ModelState {
      ownerSeq: number;
      stackLoaded: boolean;
      pendingOwnerSeq: number | null;
      pendingPage: PageId | null;
      pendingUiId: number | null;
      activeOwnerSeq: number | null;
      activePage: PageId | null;
      activeOver: boolean;
    }

    const cov = {
      switchDuringLiveAttached: 0,
      switchDuringLiveDetached: 0,
      switchDuringEndedCall: 0,
      switchDuringPendingLoad: 0,
      crossTabSwitches: 0,
      stalePendingResolveDropped: 0,
      stalePendingRejectDropped: 0,
      detachedAdoptSucceeded: 0,
      resumeSameOwnerSucceeded: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      vi.resetModules();
      localStorage.clear();
      contexts.length = 0;
      reported.list = [];
      outsideCalls.current = null;

      const apiMod = await import("../../lib/api");
      const { voiceCalls } = await import("./calls");

      let ownerCounter = 1;
      let uiCounter = 0;
      let activeUi: PendingUi | null = null;
      let activeCallRef: VoiceConversation | null = null;

      const makePageOwner = (page: PageId) => ({
        mid: "m1",
        sid: "s1",
        owner: page,
        extensionID: "voice",
        recent: [],
        label: `Call-${ownerCounter}`,
      });

      const model: AsyncMbtModel<
        ModelState,
        Action,
        {
          hasCurrent: boolean;
          currentOver: boolean | null;
          liveLabelPresent: boolean;
          page1Bound: boolean;
          page2Bound: boolean;
          outsideActive: boolean;
          unclosedContexts: number;
        }
      > = {
        name: "voice-calls-credential-fencing",
        async initial() {
          ownerCounter = 1;
          uiCounter = 0;
          activeUi = null;
          activeCallRef = null;
          apiMod.setToken(`mbt-voice-owner-${seed}-${ownerCounter}`);
          return {
            ownerSeq: ownerCounter,
            stackLoaded: false,
            pendingOwnerSeq: null,
            pendingPage: null,
            pendingUiId: null,
            activeOwnerSeq: null,
            activePage: null,
            activeOver: false,
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          const page = rng.pick(["page-1", "page-2"] as const);
          if (!s.stackLoaded && activeUi === null) {
            list.push({ kind: "start", page, deferUi: true });
          } else {
            list.push({ kind: "start", page, deferUi: false });
          }
          if (activeUi !== null) {
            list.push({ kind: "settleUi", ok: rng.bool() });
          }
          if (s.activeOwnerSeq !== null) {
            if (!s.activeOver) list.push({ kind: "callLost" });
            if (s.activePage !== null) list.push({ kind: "leave", page: s.activePage });
            else {
              list.push({ kind: "adopt", page });
              if (s.activeOver) list.push({ kind: "dismiss" });
            }
            if (s.activeOver && s.activePage !== null) list.push({ kind: "resume", page: s.activePage });
            list.push({ kind: "end" });
          }
          list.push({ kind: "switchOwner", crossTab: rng.bool() });
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = { ...s };
          switch (action.kind) {
            case "start": {
              const o = makePageOwner(action.page);
              if (s.stackLoaded) {
                const call = await voiceCalls.start({ ...o, deps: fakeDeps().deps });
                activeCallRef = call;
                next.activeOwnerSeq = s.ownerSeq;
                next.activePage = action.page;
                next.activeOver = false;
              } else if (action.deferUi && activeUi === null) {
                let resolve!: () => void;
                let reject!: (e: Error) => void;
                const uiP = new Promise<void>((res, rej) => {
                  resolve = res;
                  reject = rej;
                });
                const p = voiceCalls.start({ ...o, ui: () => uiP });
                activeUi = {
                  id: ++uiCounter,
                  ownerSeq: s.ownerSeq,
                  page: action.page,
                  resolve,
                  reject,
                  promise: p,
                };
                next.pendingOwnerSeq = s.ownerSeq;
                next.pendingPage = action.page;
                next.pendingUiId = activeUi.id;
              } else {
                // Warm start while another cold ui promise is in flight: reuse or replace pending cleanly.
                if (activeUi !== null && next.pendingOwnerSeq === s.ownerSeq && next.pendingPage === action.page) {
                  void voiceCalls.start(o);
                } else {
                  const p = voiceCalls.start({ ...o, deps: fakeDeps().deps });
                  if (activeUi === null) {
                    const call = await p;
                    if (call) {
                      activeCallRef = call;
                      next.stackLoaded = true;
                      next.activeOwnerSeq = s.ownerSeq;
                      next.activePage = action.page;
                      next.activeOver = false;
                    }
                  } else {
                    // Existing in-flight loadStack promise is shared; update expected pending owner/page.
                    next.pendingOwnerSeq = s.ownerSeq;
                    next.pendingPage = action.page;
                    next.pendingUiId = activeUi.id;
                    activeUi = { ...activeUi, ownerSeq: s.ownerSeq, page: action.page, promise: p };
                  }
                }
              }
              break;
            }
            case "settleUi": {
              const u = activeUi!;
              activeUi = null;
              const stale = next.pendingOwnerSeq !== s.ownerSeq || next.pendingUiId !== u.id;
              if (action.ok) {
                u.resolve();
                const started = await u.promise;
                await flush();
                next.stackLoaded = true;
                if (stale) {
                  cov.stalePendingResolveDropped += 1;
                  expect(started).toBeNull();
                } else {
                  activeCallRef = started;
                  next.activeOwnerSeq = s.ownerSeq;
                  next.activePage = u.page;
                  next.activeOver = false;
                }
              } else {
                u.reject(new TypeError("Synthetic chunk load error"));
                const started = await u.promise;
                await flush();
                expect(started).toBeNull();
                if (stale) cov.stalePendingRejectDropped += 1;
              }
              next.pendingOwnerSeq = null;
              next.pendingPage = null;
              next.pendingUiId = null;
              break;
            }
            case "leave": {
              voiceCalls.leave(makePageOwner(action.page));
              if (next.pendingOwnerSeq === s.ownerSeq && next.pendingPage === action.page) {
                next.pendingOwnerSeq = null;
                next.pendingPage = null;
                next.pendingUiId = null;
              }
              if (next.activeOwnerSeq === s.ownerSeq && next.activePage === action.page) {
                if (next.activeOver) {
                  next.activeOwnerSeq = null;
                  next.activePage = null;
                  next.activeOver = false;
                  activeCallRef = null;
                } else {
                  next.activePage = null;
                }
              }
              break;
            }
            case "adopt": {
              voiceCalls.adopt(makePageOwner(action.page));
              if (next.activeOwnerSeq === s.ownerSeq && next.activePage === null) {
                cov.detachedAdoptSucceeded += 1;
                next.activePage = action.page;
              }
              break;
            }
            case "callLost": {
              if (activeCallRef && !activeCallRef.over) {
                activeCallRef.end({ kind: "lost" });
                next.activeOver = true;
              }
              break;
            }
            case "resume": {
              voiceCalls.resume(makePageOwner(action.page));
              if (next.activeOwnerSeq === s.ownerSeq && next.activePage === action.page && next.activeOver) {
                cov.resumeSameOwnerSucceeded += 1;
                next.activeOver = false;
              }
              break;
            }
            case "dismiss": {
              voiceCalls.dismiss();
              if (next.activeOwnerSeq === s.ownerSeq && next.activePage === null && next.activeOver) {
                next.activeOwnerSeq = null;
                next.activePage = null;
                next.activeOver = false;
                activeCallRef = null;
              }
              break;
            }
            case "end": {
              voiceCalls.end();
              next.pendingOwnerSeq = null;
              next.pendingPage = null;
              next.pendingUiId = null;
              next.activeOwnerSeq = null;
              next.activePage = null;
              next.activeOver = false;
              activeCallRef = null;
              break;
            }
            case "switchOwner": {
              if (s.activeOwnerSeq !== null) {
                if (s.activeOver) cov.switchDuringEndedCall += 1;
                else if (s.activePage !== null) cov.switchDuringLiveAttached += 1;
                else cov.switchDuringLiveDetached += 1;
              }
              if (s.pendingOwnerSeq !== null) cov.switchDuringPendingLoad += 1;
              if (action.crossTab) cov.crossTabSwitches += 1;

              ownerCounter += 1;
              const nextToken = `mbt-voice-owner-${seed}-${ownerCounter}`;
              if (action.crossTab) switchCredentialFromAnotherTab(nextToken);
              else apiMod.setToken(nextToken);

              next.ownerSeq = ownerCounter;
              next.pendingOwnerSeq = null;
              next.pendingPage = null;
              next.pendingUiId = null;
              next.activeOwnerSeq = null;
              next.activePage = null;
              next.activeOver = false;
              activeCallRef = null;
              break;
            }
          }

          const cur = voiceCalls.current;
          return {
            state: next,
            observed: {
              hasCurrent: cur !== null,
              currentOver: cur ? cur.over : null,
              liveLabelPresent: voiceCalls.liveLabel !== null,
              page1Bound: voiceCalls.callOn(makePageOwner("page-1")) !== null,
              page2Bound: voiceCalls.callOn(makePageOwner("page-2")) !== null,
              outsideActive: outsideCalls.current !== null,
              unclosedContexts: contexts.filter((c) => !c.closed).length,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          const expectCurrent = stateAfter.activeOwnerSeq === stateAfter.ownerSeq;
          if (observed.hasCurrent !== expectCurrent) {
            errs.push(`hasCurrent=${String(observed.hasCurrent)} expected=${String(expectCurrent)}`);
          }
          const expectLive = expectCurrent && !stateAfter.activeOver;
          if (observed.liveLabelPresent !== expectLive) {
            errs.push(`liveLabelPresent=${String(observed.liveLabelPresent)} expected=${String(expectLive)}`);
          }
          if (observed.outsideActive !== expectLive) {
            errs.push(`outsideActive=${String(observed.outsideActive)} expected=${String(expectLive)}`);
          }
          const expectP1 = expectCurrent && stateAfter.activePage === "page-1";
          const expectP2 = expectCurrent && stateAfter.activePage === "page-2";
          if (observed.page1Bound !== expectP1) errs.push(`page1Bound=${String(observed.page1Bound)} expected=${String(expectP1)}`);
          if (observed.page2Bound !== expectP2) errs.push(`page2Bound=${String(observed.page2Bound)} expected=${String(expectP2)}`);
          if (!expectCurrent && stateAfter.pendingOwnerSeq === null && observed.unclosedContexts !== 0) {
            errs.push(`leaked ${observed.unclosedContexts} unclosed AudioContext(s)`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    };

    for (let seed = 1; seed <= 30; seed++) {
      await runSeed(seed, 25);
    }

    expect(cov.switchDuringLiveAttached).toBeGreaterThan(0);
    expect(cov.switchDuringLiveDetached).toBeGreaterThan(0);
    expect(cov.switchDuringEndedCall).toBeGreaterThan(0);
    expect(cov.switchDuringPendingLoad).toBeGreaterThan(0);
    expect(cov.crossTabSwitches).toBeGreaterThan(0);
    expect(cov.stalePendingResolveDropped).toBeGreaterThan(0);
    expect(cov.stalePendingRejectDropped).toBeGreaterThan(0);
    expect(cov.detachedAdoptSucceeded).toBeGreaterThan(0);
    expect(cov.resumeSameOwnerSucceeded).toBeGreaterThan(0);
  });
});
