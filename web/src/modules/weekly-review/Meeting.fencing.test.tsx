// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { WeeklyReview } from "../../lib/weekly-review-wire";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import samples from "../../../../spec/fixtures/weekly-review/cases.json";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: Error) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: Error) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

interface PendingPick {
  id: number;
  path: string;
  body: unknown;
  owner: string;
  d: Deferred<WeeklyReview>;
}

const hub = vi.hoisted(() => ({
  nextId: 1,
  picks: [] as PendingPick[],
}));

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (path: string, init: { method?: string; json?: unknown } = {}) => {
      if (path.startsWith("/weekly-reviews/") && path.endsWith("/meeting") && init.method === "POST") {
        const d = deferred<WeeklyReview>();
        hub.picks.push({ id: hub.nextId++, path, body: init.json, owner: actual.credentialOwner(), d });
        return d.promise;
      }
      return Promise.reject(new Error(`unexpected ${path}`));
    },
  };
});

import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { MeetingBar, meetingTime } from "./Meeting";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const cases = samples as { cases: { name: string; expected: { definition: string; value: unknown } }[] };
const reviews = cases.cases.filter((c) => c.expected.definition === "WeeklyReview").map((c) => c.expected.value as WeeklyReview);
const offered = reviews.find((r) => r.meeting?.state === "offered")!;
const booked = reviews.find((r) => r.meeting?.state === "booked")!;
const bookedWithSlots: WeeklyReview = {
  ...booked,
  meeting: { ...booked.meeting!, slots: ["2026-12-05T10:00:00+08:00"] },
};
const ringingReview: WeeklyReview = {
  ...booked,
  meeting: { ...booked.meeting!, call: "ringing" },
};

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

let host: HTMLDivElement;
let root: Root;
let seq = 0;

const button = (text: string) => [...host.querySelectorAll("button")].find((b) => b.textContent === text);

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setToken(`meeting-owner-a-${++seq}`);
  hub.nextId = 1;
  hub.picks = [];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("MeetingBar credential owner fencing", () => {
  it("resets busy lock, error banner, and Change mode on in-tab and cross-tab credential switches and fences late settlements", async () => {
    const shown: WeeklyReview[] = [];
    let staleCount = 0;
    const render = (review: WeeklyReview = offered, manager = "work") =>
      act(() => {
        root.render(
          <MeetingBar
            review={review}
            manager={manager}
            onReview={(r) => shown.push(r)}
            onStale={() => {
              staleCount += 1;
            }}
          />,
        );
      });

    // 1. Owner A starts picking a slot; buttons are disabled while in flight.
    render(offered);
    const slotLabel = meetingTime(offered.meeting!.slots![0]!);
    act(() => button(slotLabel)!.click());
    expect(hub.picks).toHaveLength(1);
    expect(button(slotLabel)!.disabled).toBe(true);
    const pickA = hub.picks[0]!;

    // 2. Cross-tab credential switch while Owner A's pick is still in flight.
    await act(async () => {
      switchCredentialFromAnotherTab(`meeting-owner-b-${++seq}`);
    });
    await flush();

    // Owner B must immediately see unlocked controls and be able to submit a fresh pick.
    expect(button(slotLabel)!.disabled).toBe(false);
    act(() => button(slotLabel)!.click());
    expect(hub.picks).toHaveLength(2);
    expect(button(slotLabel)!.disabled).toBe(true);
    const pickB = hub.picks[1]!;

    // Owner A's late settlement MUST NOT call onReview, MUST NOT clear Owner B's busy state or sendingRef.
    await act(async () => {
      pickA.d.resolve(booked);
    });
    await flush();
    expect(shown).toEqual([]);
    expect(button(slotLabel)!.disabled).toBe(true);

    // Owner B's pick fails -> error alert shown for Owner B, onStale called once.
    await act(async () => {
      pickB.d.reject(new Error("Owner B slot taken"));
    });
    await flush();
    expect(staleCount).toBe(1);
    expect(host.querySelector('[role="alert"]')?.textContent).toBe("Owner B slot taken");

    // 3. Same-tab credential switch clears Owner B's error alert and Change mode immediately.
    render(bookedWithSlots);
    act(() => button(t("weekly-review.meeting_change"))!.click());
    expect(button(t("weekly-review.meeting_keep"))).toBeTruthy();

    await act(async () => {
      setToken(`meeting-owner-c-${++seq}`);
    });
    await flush();
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(button(t("weekly-review.meeting_keep"))).toBeUndefined();

    // 4. Pre-storage-event cross-tab localStorage write blocks stale click without posting.
    render(offered);
    const beforeCount = hub.picks.length;
    const nextToken = `meeting-owner-d-${++seq}`;
    localStorage.setItem("persona.token", nextToken);
    localStorage.setItem("jarvis.token", nextToken);
    act(() => button(slotLabel)!.click());
    await flush();
    expect(hub.picks).toHaveLength(beforeCount);
  });

  it("stops firing stale onStale call-poll ticks across pre-event localStorage credential replacement", () => {
    vi.useFakeTimers();
    try {
      let stale = 0;
      act(() => {
        root.render(
          <MeetingBar
            review={ringingReview}
            onReview={() => {}}
            onStale={() => {
              stale += 1;
            }}
          />,
        );
      });
      act(() => vi.advanceTimersByTime(5000));
      expect(stale).toBe(1);

      // Another tab replaces the credential before the next poll tick fires.
      const nextToken = `meeting-poll-owner-b-${++seq}`;
      localStorage.setItem("persona.token", nextToken);
      localStorage.setItem("jarvis.token", nextToken);
      act(() => vi.advanceTimersByTime(5000));
      expect(stale).toBe(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it("maintains busy, error, change-mode, and settlement fencing invariants across bounded seeded interleavings", async () => {
    type Mgr = "work" | "home";
    type Action =
      | { kind: "pickSlot" }
      | { kind: "toggleChange"; enter: boolean }
      | { kind: "switchManager"; manager: Mgr }
      | { kind: "switchOwner"; crossTab: boolean }
      | { kind: "settle"; pickId: number; ok: boolean };

    interface TrackedPick {
      id: number;
      ownerSeq: number;
      manager: Mgr;
      scopeEpoch: number;
      d: Deferred<WeeklyReview>;
    }

    interface ModelState {
      ownerSeq: number;
      manager: Mgr;
      scopeEpoch: number;
      bookedMode: boolean;
      changing: boolean;
      busyPickId: number | null;
      hasError: boolean;
      pending: TrackedPick[];
      reviewUpdates: number;
      staleCalls: number;
    }

    const cov = {
      switchOwnerWhileBusy: 0,
      crossTabSwitchWhileBusy: 0,
      switchOwnerWithError: 0,
      switchOwnerInChangingMode: 0,
      staleResolveDropped: 0,
      staleRejectDropped: 0,
      sameScopeResolveApplied: 0,
      sameScopeRejectApplied: 0,
      lateOwnerAFinallyDidNotUnlockOwnerB: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      hub.nextId = 1;
      hub.picks = [];
      let ownerCounter = 1;
      let scopeEpoch = 1;
      let reviewUpdates = 0;
      let staleCalls = 0;
      const seenIds = new Set<number>();
      let currentBooked = false;

      const renderCurrent = (mgr: Mgr, isBooked: boolean) => {
        currentBooked = isBooked;
        act(() => {
          root.render(
            <MeetingBar
              review={isBooked ? bookedWithSlots : offered}
              manager={mgr}
              onReview={() => {
                reviewUpdates += 1;
              }}
              onStale={() => {
                staleCalls += 1;
              }}
            />,
          );
        });
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        {
          disabled: boolean;
          hasError: boolean;
          changing: boolean;
          reviewUpdates: number;
          staleCalls: number;
        }
      > = {
        name: "meeting-bar-credential-fencing",
        async initial() {
          hub.nextId = 1;
          hub.picks = [];
          seenIds.clear();
          ownerCounter = 1;
          scopeEpoch = 1;
          reviewUpdates = 0;
          staleCalls = 0;
          await act(async () => root.unmount());
          root = createRoot(host);
          setToken(`mbt-meeting-owner-${seed}-${ownerCounter}`);
          renderCurrent("work", false);
          return {
            ownerSeq: ownerCounter,
            manager: "work",
            scopeEpoch,
            bookedMode: false,
            changing: false,
            busyPickId: null,
            hasError: false,
            pending: [],
            reviewUpdates: 0,
            staleCalls: 0,
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          const canPick = (!s.bookedMode || s.changing) && s.busyPickId === null;
          if (canPick) list.push({ kind: "pickSlot" });
          if (s.bookedMode && !s.changing) list.push({ kind: "toggleChange", enter: true });
          if (s.changing) list.push({ kind: "toggleChange", enter: false });
          const otherMgr: Mgr = s.manager === "work" ? "home" : "work";
          list.push({ kind: "switchManager", manager: otherMgr });
          list.push({ kind: "switchOwner", crossTab: rng.bool() });
          if (s.pending.length > 0) {
            const p = rng.pick(s.pending);
            list.push({ kind: "settle", pickId: p.id, ok: rng.bool() });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = { ...s, pending: [...s.pending] };
          switch (action.kind) {
            case "pickSlot": {
              const targetReview = s.bookedMode ? bookedWithSlots : offered;
              const label = meetingTime(targetReview.meeting!.slots![0]!);
              act(() => button(label)!.click());
              const created = hub.picks.find((p) => !seenIds.has(p.id));
              expect(created).toBeDefined();
              seenIds.add(created!.id);
              next.pending.push({
                id: created!.id,
                ownerSeq: s.ownerSeq,
                manager: s.manager,
                scopeEpoch: s.scopeEpoch,
                d: created!.d,
              });
              next.busyPickId = created!.id;
              next.hasError = false;
              break;
            }
            case "toggleChange": {
              const label = action.enter ? t("weekly-review.meeting_change") : t("weekly-review.meeting_keep");
              act(() => button(label)!.click());
              next.changing = action.enter;
              break;
            }
            case "switchManager": {
              scopeEpoch += 1;
              renderCurrent(action.manager, !currentBooked);
              next.manager = action.manager;
              next.scopeEpoch = scopeEpoch;
              next.bookedMode = currentBooked;
              next.changing = false;
              next.busyPickId = null;
              next.hasError = false;
              break;
            }
            case "switchOwner": {
              if (s.busyPickId !== null) {
                cov.switchOwnerWhileBusy += 1;
                if (action.crossTab) cov.crossTabSwitchWhileBusy += 1;
              }
              if (s.hasError) cov.switchOwnerWithError += 1;
              if (s.changing) cov.switchOwnerInChangingMode += 1;
              ownerCounter += 1;
              scopeEpoch += 1;
              const nextToken = `mbt-meeting-owner-${seed}-${ownerCounter}`;
              await act(async () => {
                if (action.crossTab) switchCredentialFromAnotherTab(nextToken);
                else setToken(nextToken);
              });
              await flush();
              next.ownerSeq = ownerCounter;
              next.scopeEpoch = scopeEpoch;
              next.changing = false;
              next.busyPickId = null;
              next.hasError = false;
              break;
            }
            case "settle": {
              const p = next.pending.find((x) => x.id === action.pickId)!;
              next.pending = next.pending.filter((x) => x.id !== action.pickId);
              const isCurrent = p.ownerSeq === next.ownerSeq && p.scopeEpoch === next.scopeEpoch;
              const anotherActiveBusy = !isCurrent && next.busyPickId !== null;
              await act(async () => {
                if (action.ok) p.d.resolve(booked);
                else p.d.reject(new Error("Synthetic refusal"));
              });
              await flush();
              if (!isCurrent) {
                if (action.ok) cov.staleResolveDropped += 1;
                else cov.staleRejectDropped += 1;
                if (anotherActiveBusy) cov.lateOwnerAFinallyDidNotUnlockOwnerB += 1;
              } else if (action.ok) {
                cov.sameScopeResolveApplied += 1;
                next.reviewUpdates += 1;
                next.changing = false;
                next.busyPickId = null;
              } else {
                cov.sameScopeRejectApplied += 1;
                next.staleCalls += 1;
                next.hasError = true;
                next.busyPickId = null;
              }
              break;
            }
          }

          const targetReview = currentBooked ? bookedWithSlots : offered;
          const slotBtn = button(meetingTime(targetReview.meeting!.slots![0]!));
          const callNowBtn = button(t("weekly-review.meeting_call_now"));
          const anyPickBtn = slotBtn ?? callNowBtn;

          return {
            state: next,
            observed: {
              disabled: anyPickBtn ? anyPickBtn.disabled : false,
              hasError: host.querySelector('[role="alert"]') !== null,
              changing: button(t("weekly-review.meeting_keep")) !== undefined,
              reviewUpdates,
              staleCalls,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          const expectDisabled = stateAfter.busyPickId !== null && (!stateAfter.bookedMode || stateAfter.changing);
          if ((!stateAfter.bookedMode || stateAfter.changing) && observed.disabled !== expectDisabled) {
            errs.push(`disabled=${String(observed.disabled)} expected=${String(expectDisabled)}`);
          }
          if (observed.hasError !== stateAfter.hasError) {
            errs.push(`hasError=${String(observed.hasError)} expected=${String(stateAfter.hasError)}`);
          }
          if (observed.changing !== stateAfter.changing) {
            errs.push(`changing=${String(observed.changing)} expected=${String(stateAfter.changing)}`);
          }
          if (observed.reviewUpdates !== stateAfter.reviewUpdates) {
            errs.push(`reviewUpdates=${observed.reviewUpdates} expected=${stateAfter.reviewUpdates}`);
          }
          if (observed.staleCalls !== stateAfter.staleCalls) {
            errs.push(`staleCalls=${observed.staleCalls} expected=${stateAfter.staleCalls}`);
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

    expect(cov.switchOwnerWhileBusy).toBeGreaterThan(0);
    expect(cov.crossTabSwitchWhileBusy).toBeGreaterThan(0);
    expect(cov.switchOwnerWithError).toBeGreaterThan(0);
    expect(cov.switchOwnerInChangingMode).toBeGreaterThan(0);
    expect(cov.staleResolveDropped).toBeGreaterThan(0);
    expect(cov.staleRejectDropped).toBeGreaterThan(0);
    expect(cov.sameScopeResolveApplied).toBeGreaterThan(0);
    expect(cov.sameScopeRejectApplied).toBeGreaterThan(0);
    expect(cov.lateOwnerAFinallyDidNotUnlockOwnerB).toBeGreaterThan(0);
  });
});
