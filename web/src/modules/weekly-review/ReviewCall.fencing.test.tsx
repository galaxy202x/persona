// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { WeeklyReview } from "../../lib/weekly-review-wire";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";

interface Deferred<T = void> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: Error) => void;
}

function deferred<T = void>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: Error) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const hub = vi.hoisted(() => ({
  posts: [] as { path: string; body: unknown; owner: string }[],
  nav: [] as string[],
  toasts: [] as { text: string; tone?: string }[],
  onApi: null as ((path: string, init?: { method?: string; json?: unknown }) => Promise<unknown>) | null,
}));
const voice = vi.hoisted(() => ({
  said: [] as string[],
  closed: 0,
  onSay: null as ((text: string) => Promise<void> | void) | null,
}));
const told = vi.hoisted(() => new Map<string, Set<(m: Record<string, unknown>) => void>>());

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: vi.fn(async (path: string, init: { method?: string; json?: unknown } = {}) => {
      if (hub.onApi) return hub.onApi(path, init);
      hub.posts.push({ path, body: init.json, owner: actual.credentialOwner() });
      return {};
    }),
  };
});
vi.mock("../../lib/router", async (orig) => ({
  ...(await orig<typeof import("../../lib/router")>()),
  navigate: (p: string) => void hub.nav.push(p),
}));
vi.mock("../../lib/store", async (orig) => ({
  ...(await orig<typeof import("../../lib/store")>()),
  onHubEvent: (type: string, l: (m: Record<string, unknown>) => void) => {
    if (!told.has(type)) told.set(type, new Set());
    told.get(type)!.add(l);
    return () => void told.get(type)?.delete(l);
  },
}));
vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone?: string) => void hub.toasts.push({ text, tone }),
}));
vi.mock("../../core/module-host", async (orig) => ({
  ...(await orig<typeof import("../../core/module-host")>()),
  moduleOn: () => true,
  useModuleStates: () => {},
}));
vi.mock("./call-voice", async (orig) => ({
  ...(await orig<typeof import("./call-voice")>()),
  browserVoice: () => {
    let cancelHear: (() => void) | null = null;
    return {
      say: async (text: string) => {
        voice.said.push(text);
        if (voice.onSay) await voice.onSay(text);
      },
      hear: () =>
        new Promise<string | null>((resolve) => {
          cancelHear = () => {
            cancelHear = null;
            resolve(null);
          };
        }),
      ask: async () => null,
      cut: () => {
        cancelHear?.();
      },
      close: () => {
        voice.closed += 1;
        cancelHear?.();
      },
    };
  },
}));

import { initI18n, t } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import { forgetReviewCall, reviewCall, takeReviewCall } from "./call";
import { ReviewCall } from "./ReviewCall";
import { ReviewPage } from "./ReviewPage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const readyReview = (id = "2026-W49"): WeeklyReview =>
  ({
    id,
    state: "ready",
    title: `Week review ${id}`,
    from: "2026-11-28T00:00:00+08:00",
    to: "2026-12-04T17:00:00+08:00",
    version: 1,
    updated_at: "",
    pages: [
      { kind: "summary", title: "Summary", script: "Owner private metrics." },
      { kind: "next", title: "Next week", script: "Private roadmap." },
    ],
  }) as unknown as WeeklyReview;

const failedReview = (id = "2026-W49"): WeeklyReview =>
  ({
    id,
    state: "failed",
    title: `Week review ${id}`,
    problem: "Synthetic failure",
    from: "2026-11-28T00:00:00+08:00",
    to: "2026-12-04T17:00:00+08:00",
    version: 1,
    updated_at: "",
  }) as unknown as WeeklyReview;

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

async function flush(): Promise<void> {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

async function flushTimers(): Promise<void> {
  await act(async () => {
    await new Promise((r) => setTimeout(r, 10));
  });
}

let host: HTMLDivElement;
let root: Root;
let seq = 0;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setToken(`review-call-owner-a-${++seq}`);
  hub.posts = [];
  hub.nav = [];
  hub.toasts = [];
  hub.onApi = null;
  voice.said = [];
  voice.closed = 0;
  voice.onSay = null;
  told.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  await flushTimers();
  host.remove();
});

describe("weekly-review call credential owner fencing", () => {
  it("clears stored answered review calls on same-tab, cross-tab, and pre-event localStorage credential switches", () => {
    const answered = {
      id: `call_store_${++seq}`,
      kind: "review",
      machineId: "m1",
      conversationId: "c1",
      info: { review: "2026-W49", max_seconds: 600 },
    };

    expect(takeReviewCall(answered, 1000)).toBe(true);
    expect(reviewCall(answered.id)?.review).toBe("2026-W49");

    // Cross-tab switch clears the answered call store immediately.
    switchCredentialFromAnotherTab(`review-call-owner-b-${++seq}`);
    expect(reviewCall(answered.id)).toBeUndefined();

    // Same-tab switch also clears it.
    expect(takeReviewCall(answered, 2000)).toBe(true);
    expect(reviewCall(answered.id)?.answeredAt).toBe(2000);
    setToken(`review-call-owner-c-${++seq}`);
    expect(reviewCall(answered.id)).toBeUndefined();

    // Pre-storage-event localStorage write is detected synchronously on read.
    expect(takeReviewCall(answered, 3000)).toBe(true);
    const nextToken = `review-call-owner-d-${++seq}`;
    localStorage.setItem("persona.token", nextToken);
    localStorage.setItem("jarvis.token", nextToken);
    expect(reviewCall(answered.id)).toBeUndefined();
  });

  it("stops ReviewCall locally and never posts the prior owner's transcript or navigates after credential switches", async () => {
    const sayGate = deferred<void>();
    voice.onSay = () => sayGate.promise;

    const callId = `call_fence_${++seq}`;
    const call = {
      id: callId,
      review: "2026-W49",
      machineId: "m1",
      conversationId: "c1",
      maxSeconds: 600,
      answeredAt: Date.now() - 25_000,
    };

    act(() => root.render(<ReviewCall review={readyReview()} call={call} />));
    await flush();
    expect(host.querySelector('[data-testid="weekly-review-call"]')).not.toBeNull();
    expect(voice.closed).toBe(0);

    // Cross-tab credential replacement while ReviewCall is active.
    await act(async () => {
      switchCredentialFromAnotherTab(`review-call-owner-b-${++seq}`);
    });
    await flush();

    // Call must stop speaking/close locally, render null, and NEVER POST transcript under Owner B's credentials.
    expect(host.querySelector('[data-testid="weekly-review-call"]')).toBeNull();
    expect(voice.closed).toBe(1);
    expect(hub.posts).toEqual([]);
    expect(hub.nav).toEqual([]);

    // Late walk completion, live_calls event, and unmount timeout must all be suppressed.
    sayGate.resolve();
    await flush();
    act(() => told.get("live_calls")?.forEach((l) => l({ type: "live_calls", end: [callId] })));
    await flush();
    act(() => root.unmount());
    await flushTimers();

    expect(hub.posts).toEqual([]);
    expect(hub.nav).toEqual([]);
    expect(hub.toasts).toEqual([]);
  });

  it("remounts ReviewPage on credential switch, skips cross-owner transcript POST on unmount, and unblocks Try again", async () => {
    // Part 1: Active ReviewCall inside ReviewPage unmounts on cross-tab switch without posting transcript.
    const callId = `call_page_${++seq}`;
    const ownerA = credentialOwner();
    takeReviewCall({
      id: callId,
      kind: "review",
      machineId: "m1",
      conversationId: "c1",
      info: { review: "2026-W49", max_seconds: 600 },
    }, Date.now() - 15_000);
    hub.nav = [];

    const sayGate = deferred<void>();
    voice.onSay = () => sayGate.promise;
    hub.onApi = async (path, init) => {
      if (path === "/weekly-reviews/2026-W49") return readyReview("2026-W49");
      hub.posts.push({ path, body: init?.json, owner: credentialOwner() });
      return {};
    };

    act(() => root.render(<ReviewPage path={["2026-W49", "call", callId]} />));
    await flush();
    expect(host.querySelector('[data-testid="weekly-review-call"]')).not.toBeNull();

    await act(async () => {
      switchCredentialFromAnotherTab(`review-page-owner-b-${++seq}`);
    });
    await flush();
    await flushTimers();

    // No call bar rendered for Owner B, voice closed once, and ZERO cross-owner POSTs to /assistant/calls/.../state.
    expect(host.querySelector('[data-testid="weekly-review-call"]')).toBeNull();
    expect(voice.closed).toBe(1);
    expect(hub.posts.filter((p) => p.path.startsWith("/assistant/calls/") && p.owner !== ownerA)).toEqual([]);
    expect(hub.posts.filter((p) => p.path.startsWith("/assistant/calls/"))).toEqual([]);
    sayGate.resolve();
    await flush();

    // Part 2: In-flight Try again (startReview) under Owner A must not keep Owner B's button locked busy.
    const startA = deferred<{ id: string }>();
    const startB = deferred<{ id: string }>();
    let startCalls = 0;
    hub.onApi = async (path, init) => {
      if (path === "/weekly-reviews/2026-W50") return failedReview("2026-W50");
      if (path === "/weekly-reviews" && init?.method === "POST") {
        startCalls += 1;
        return startCalls === 1 ? startA.promise : startB.promise;
      }
      hub.posts.push({ path, body: init?.json, owner: credentialOwner() });
      return {};
    };

    act(() => root.render(<ReviewPage path={["2026-W50"]} />));
    await flush();
    const retryBtnA = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("weekly-review.try_again")))!;
    expect(retryBtnA).toBeDefined();
    act(() => retryBtnA.click());
    await flush();
    expect(startCalls).toBe(1);

    // Switch credential owner while Owner A's POST /weekly-reviews/run is still in flight.
    await act(async () => {
      switchCredentialFromAnotherTab(`review-page-owner-c-${++seq}`);
    });
    await flush();

    // Owner C must be able to click Try again immediately without waiting on Owner A's request.
    const retryBtnC = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("weekly-review.try_again")))!;
    expect(retryBtnC).toBeDefined();
    act(() => retryBtnC.click());
    await flush();
    expect(startCalls).toBe(2);

    // Owner A's late resolution must NOT navigate Owner C.
    startA.resolve({ id: "2026-W99-owner-a" });
    await flush();
    expect(hub.nav).not.toContain("/reviews/2026-W99-owner-a");

    // Owner C's resolution navigates normally.
    startB.resolve({ id: "2026-W51-owner-c" });
    await flush();
    expect(hub.nav).toContain("/reviews/2026-W51-owner-c");
  });

  it("enforces zero cross-owner transcript posts or navigations across bounded seeded call interleavings", async () => {
    type Action =
      | { kind: "mount"; alreadyTimeUp: boolean }
      | { kind: "settleSay"; ok: boolean }
      | { kind: "hangUp" }
      | { kind: "liveCallsEnd" }
      | { kind: "unmount" }
      | { kind: "switchOwner"; crossTab: boolean };

    interface ModelState {
      ownerSeq: number;
      ownerId: string;
      mounted: boolean;
      callOwnerSeq: number | null;
      callOwnerId: string | null;
      callId: string | null;
      ended: boolean;
      expectedPosts: number;
      expectedNavs: number;
      expectedToasts: number;
      expectedCloses: number;
    }

    const cov = {
      sameOwnerHangUp: 0,
      sameOwnerLiveCallsEnd: 0,
      sameOwnerUnmountEnd: 0,
      sameOwnerWalkOrTimeUpFinish: 0,
      switchDuringActiveCall: 0,
      crossTabSwitchDuringActiveCall: 0,
      lateSayAfterSwitchDropped: 0,
      lateLiveCallsAfterSwitchDropped: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      let ownerCounter = 1;
      let callSeq = 0;
      let pendingSays: Deferred<void>[] = [];

      hub.posts = [];
      hub.nav = [];
      hub.toasts = [];
      hub.onApi = null;
      voice.said = [];
      voice.closed = 0;
      told.clear();

      voice.onSay = () => {
        const d = deferred<void>();
        pendingSays.push(d);
        return d.promise;
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        {
          barVisible: boolean;
          posts: number;
          crossOwnerPosts: number;
          navs: number;
          toasts: number;
          closes: number;
        }
      > = {
        name: "review-call-credential-fencing",
        async initial() {
          pendingSays = [];
          await act(async () => root.unmount());
          await flushTimers();
          ownerCounter = 1;
          callSeq = 0;
          hub.posts = [];
          hub.nav = [];
          hub.toasts = [];
          voice.closed = 0;
          root = createRoot(host);
          setToken(`mbt-rc-owner-${seed}-${ownerCounter}`);
          return {
            ownerSeq: ownerCounter,
            ownerId: credentialOwner(),
            mounted: false,
            callOwnerSeq: null,
            callOwnerId: null,
            callId: null,
            ended: false,
            expectedPosts: 0,
            expectedNavs: 0,
            expectedToasts: 0,
            expectedCloses: 0,
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          if (!s.mounted) {
            list.push({ kind: "mount", alreadyTimeUp: rng.bool() });
          } else {
            if (!s.ended && s.callOwnerSeq === s.ownerSeq) {
              list.push({ kind: "hangUp" });
            }
            list.push({ kind: "liveCallsEnd" });
            list.push({ kind: "unmount" });
          }
          if (pendingSays.length > 0) {
            list.push({ kind: "settleSay", ok: rng.bool() });
          }
          list.push({ kind: "switchOwner", crossTab: rng.bool() });
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = { ...s };
          switch (action.kind) {
            case "mount": {
              const id = `mbt_call_${seed}_${++callSeq}`;
              pendingSays = [];
              const answeredAt = action.alreadyTimeUp ? Date.now() - 120_000 : Date.now() - 5_000;
              const maxSeconds = action.alreadyTimeUp ? 60 : 600;
              takeReviewCall({
                id,
                kind: "review",
                machineId: "m1",
                conversationId: "c1",
                info: { review: "2026-W49", max_seconds: maxSeconds },
              }, answeredAt);
              // takeReviewCall navigates to call page; normalize nav baseline for call-end tracking
              next.expectedNavs += 1;
              act(() =>
                root.render(
                  <ReviewCall
                    key={id}
                    review={readyReview("2026-W49")}
                    call={{ id, review: "2026-W49", machineId: "m1", conversationId: "c1", maxSeconds, answeredAt }}
                  />,
                ),
              );
              await flush();
              next.mounted = true;
              next.callOwnerSeq = s.ownerSeq;
              next.callOwnerId = s.ownerId;
              next.callId = id;
              next.ended = false;
              break;
            }
            case "settleSay": {
              const batch = pendingSays.splice(0, pendingSays.length);
              const wasActiveSameOwner = s.mounted && !s.ended && s.callOwnerSeq === s.ownerSeq;
              const wasRetired = s.callOwnerSeq !== null && s.callOwnerSeq !== s.ownerSeq;
              for (const d of batch) {
                if (action.ok) d.resolve();
                else d.reject(new Error("Synthetic tts failure"));
              }
              await flush();
              if (wasRetired) {
                cov.lateSayAfterSwitchDropped += 1;
              } else if (wasActiveSameOwner && voice.closed > next.expectedCloses) {
                // Walk or time-up finished after say settled (only ends once all pages/time-up complete).
                cov.sameOwnerWalkOrTimeUpFinish += 1;
                next.ended = true;
                next.expectedCloses += 1;
                next.expectedPosts += 1;
                next.expectedNavs += 1;
              }
              break;
            }
            case "hangUp": {
              const btn = host.querySelector<HTMLElement>('[data-testid="weekly-review-call-hang-up"]');
              if (btn) {
                act(() => btn.click());
                await flush();
                cov.sameOwnerHangUp += 1;
                next.ended = true;
                next.expectedCloses += 1;
                next.expectedPosts += 1;
                next.expectedNavs += 1;
              }
              break;
            }
            case "liveCallsEnd": {
              const id = s.callId;
              if (id) {
                const activeSameOwner = s.mounted && !s.ended && s.callOwnerSeq === s.ownerSeq;
                if (s.callOwnerSeq !== null && s.callOwnerSeq !== s.ownerSeq) {
                  cov.lateLiveCallsAfterSwitchDropped += 1;
                }
                act(() => told.get("live_calls")?.forEach((l) => l({ type: "live_calls", end: [id] })));
                await flush();
                if (activeSameOwner) {
                  cov.sameOwnerLiveCallsEnd += 1;
                  next.ended = true;
                  next.expectedCloses += 1;
                  next.expectedPosts += 1;
                  next.expectedToasts += 1;
                  next.expectedNavs += 1;
                }
              }
              break;
            }
            case "unmount": {
              const activeSameOwner = s.mounted && !s.ended && s.callOwnerSeq === s.ownerSeq;
              act(() => root.render(null));
              await flushTimers();
              if (activeSameOwner) {
                cov.sameOwnerUnmountEnd += 1;
                next.expectedCloses += 1;
                next.expectedPosts += 1;
              }
              next.mounted = false;
              next.ended = true;
              break;
            }
            case "switchOwner": {
              const wasActive = s.mounted && !s.ended && s.callOwnerSeq === s.ownerSeq;
              if (wasActive) {
                cov.switchDuringActiveCall += 1;
                if (action.crossTab) cov.crossTabSwitchDuringActiveCall += 1;
              }
              ownerCounter += 1;
              const nextToken = `mbt-rc-owner-${seed}-${ownerCounter}`;
              await act(async () => {
                if (action.crossTab) switchCredentialFromAnotherTab(nextToken);
                else setToken(nextToken);
              });
              await flush();
              next.ownerSeq = ownerCounter;
              next.ownerId = credentialOwner();
              if (wasActive) {
                next.ended = true;
                next.expectedCloses += 1;
              }
              break;
            }
          }

          if (next.callId && next.callOwnerSeq !== next.ownerSeq) {
            expect(reviewCall(next.callId)).toBeUndefined();
          }
          // Count any POST sent under an owner different from the call's owner.
          const crossOwnerPosts = hub.posts.filter((p) => {
            if (!p.path.startsWith("/assistant/calls/")) return false;
            return next.callOwnerId !== null && p.owner !== next.callOwnerId && next.callId !== null && p.path.includes(next.callId);
          }).length;

          return {
            state: next,
            observed: {
              barVisible: host.querySelector('[data-testid="weekly-review-call"]') !== null,
              posts: hub.posts.length,
              crossOwnerPosts,
              navs: hub.nav.length,
              toasts: hub.toasts.length,
              closes: voice.closed,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          const expectVisible = stateAfter.mounted && stateAfter.callOwnerSeq === stateAfter.ownerSeq;
          if (observed.barVisible !== expectVisible) {
            errs.push(`barVisible=${String(observed.barVisible)} expected=${String(expectVisible)}`);
          }
          if (observed.crossOwnerPosts !== 0) {
            errs.push(`crossOwnerPosts=${observed.crossOwnerPosts} expected=0`);
          }
          if (observed.posts !== stateAfter.expectedPosts) {
            errs.push(`posts=${observed.posts} expected=${stateAfter.expectedPosts}`);
          }
          if (observed.navs !== stateAfter.expectedNavs) {
            errs.push(`navs=${observed.navs} expected=${stateAfter.expectedNavs}`);
          }
          if (observed.toasts !== stateAfter.expectedToasts) {
            errs.push(`toasts=${observed.toasts} expected=${stateAfter.expectedToasts}`);
          }
          if (observed.closes !== stateAfter.expectedCloses) {
            errs.push(`closes=${observed.closes} expected=${stateAfter.expectedCloses}`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
      forgetReviewCall(`mbt_call_${seed}_${callSeq}`);
    };

    for (let seed = 1; seed <= 30; seed++) {
      await runSeed(seed, 25);
    }

    expect(cov.sameOwnerHangUp).toBeGreaterThan(0);
    expect(cov.sameOwnerLiveCallsEnd).toBeGreaterThan(0);
    expect(cov.sameOwnerUnmountEnd).toBeGreaterThan(0);
    expect(cov.sameOwnerWalkOrTimeUpFinish).toBeGreaterThan(0);
    expect(cov.switchDuringActiveCall).toBeGreaterThan(0);
    expect(cov.crossTabSwitchDuringActiveCall).toBeGreaterThan(0);
    expect(cov.lateSayAfterSwitchDropped).toBeGreaterThan(0);
    expect(cov.lateLiveCallsAfterSwitchDropped).toBeGreaterThan(0);
  });
});
