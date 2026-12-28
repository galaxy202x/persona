// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { runMbtAsync } from "../../test/mbt-engine";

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

interface PendingCall {
  id: number;
  kind: "getSettings" | "putSettings" | "listReviews" | "startReview";
  payload?: unknown;
  d: Deferred<unknown>;
  settled: boolean;
}

const hub = vi.hoisted(() => ({
  calls: [] as PendingCall[],
  nextId: 1,
  navigated: [] as string[],
}));

const toast = vi.hoisted(() => vi.fn());

vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast,
}));

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: vi.fn((path: string, init: { method?: string; json?: unknown } = {}) => {
    const method = (init.method ?? "GET").toUpperCase();
    let kind: PendingCall["kind"];
    if (path === "/weekly-review/settings" && method === "PUT") kind = "putSettings";
    else if (path === "/weekly-review/settings") kind = "getSettings";
    else if (path === "/weekly-reviews" && method === "POST") kind = "startReview";
    else if (path === "/weekly-reviews") kind = "listReviews";
    else return Promise.reject(new Error(`unexpected ${method} ${path}`));
    const d = deferred<unknown>();
    hub.calls.push({ id: hub.nextId++, kind, payload: init.json, d, settled: false });
    return d.promise;
  }),
}));

vi.mock("../../lib/router", async (orig) => ({
  ...(await orig<typeof import("../../lib/router")>()),
  navigate: (to: string) => void hub.navigated.push(to),
}));

import { registerModule, resetModulesForTest } from "../../core/module-host";
import { t } from "../../i18n";
import { setToken } from "../../lib/api";
import { reset } from "../../lib/store";
import { optInModules } from "../../test/opt-in-modules";
import { weeklyReview } from "./module";
import { ReviewSettings } from "./ReviewSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const makeSettings = (enabled: boolean, weekday = 5, time = "17:00") => ({
  enabled,
  weekday,
  time,
  sources: { todos: true, assistant: true, conversations: true, agents: true, chats: true, knowledge: true },
});

const makeReviewItem = (id: string, title: string) => ({
  id,
  state: "ready",
  from: "2026-11-20T17:00:00+08:00",
  to: "2026-11-27T17:00:00+08:00",
  version: 1,
  title,
  updated_at: "2026-11-27T17:00:00+08:00",
});

async function flush(): Promise<void> {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

let host: HTMLDivElement;
let root: Root;

const toggle = (label: string) =>
  host.querySelector<HTMLButtonElement>(`[role=switch][aria-label="${label}"]`);
const startButton = () =>
  Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes(t("weekly-review.review_now")));

beforeEach(() => {
  localStorage.clear();
  setToken("wr-owner-A");
  resetModulesForTest();
  registerModule(weeklyReview);
  optInModules("weekly-review");
  hub.calls = [];
  hub.nextId = 1;
  hub.navigated = [];
  toast.mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  reset();
  host.remove();
});

describe("ReviewSettings credential and mutation fencing", () => {
  it("clears previous account settings and past reviews immediately on credential switch and drops late reads", async () => {
    act(() => root.render(<ReviewSettings tab="weekly-review" />));
    expect(hub.calls).toHaveLength(2);
    const getSetA = hub.calls.find((c) => c.kind === "getSettings")!;
    const listA = hub.calls.find((c) => c.kind === "listReviews")!;

    await act(async () => {
      getSetA.settled = true;
      listA.settled = true;
      getSetA.d.resolve(makeSettings(true, 2, "09:30"));
      listA.d.resolve({ reviews: [makeReviewItem("rev-a1", "Owner A Confidential Review")] });
    });
    await flush();
    expect(host.textContent).toContain("Owner A Confidential Review");
    expect(toggle(t("weekly-review.enabled"))?.getAttribute("aria-checked")).toBe("true");

    // Switch to Owner B: Owner A's reviews and switches must vanish immediately and Owner B must fetch fresh data.
    await act(async () => {
      setToken("wr-owner-B");
    });
    await flush();
    expect(host.textContent).not.toContain("Owner A Confidential Review");
    expect(toggle(t("weekly-review.enabled"))).toBeNull();
    expect(hub.calls).toHaveLength(4);
    const getSetB = hub.calls.slice(2).find((c) => c.kind === "getSettings")!;
    const listB = hub.calls.slice(2).find((c) => c.kind === "listReviews")!;

    // Switch to Owner C while Owner B's reads are still in flight.
    await act(async () => {
      setToken("wr-owner-C");
    });
    await flush();
    expect(hub.calls).toHaveLength(6);
    const getSetC = hub.calls.slice(4).find((c) => c.kind === "getSettings")!;
    const listC = hub.calls.slice(4).find((c) => c.kind === "listReviews")!;

    // Owner B's stale reads settle late — must be dropped.
    await act(async () => {
      getSetB.settled = true;
      listB.settled = true;
      getSetB.d.resolve(makeSettings(true, 4, "14:00"));
      listB.d.resolve({ reviews: [makeReviewItem("rev-b-late", "Owner B Late Leak")] });
    });
    await flush();
    expect(host.textContent).not.toContain("Owner B Late Leak");
    expect(toggle(t("weekly-review.enabled"))).toBeNull();

    // Owner C's reads commit cleanly.
    await act(async () => {
      getSetC.settled = true;
      listC.settled = true;
      getSetC.d.resolve(makeSettings(false, 5, "17:00"));
      listC.d.resolve({ reviews: [makeReviewItem("rev-c1", "Owner C Review")] });
    });
    await flush();
    expect(host.textContent).toContain("Owner C Review");
    expect(toggle(t("weekly-review.enabled"))?.getAttribute("aria-checked")).toBe("false");
  });

  it("prevents a late PUT or POST from Owner A from unlocking Owner B's active mutation or navigating", async () => {
    act(() => root.render(<ReviewSettings tab="weekly-review" />));
    const getSetA = hub.calls.find((c) => c.kind === "getSettings")!;
    const listA = hub.calls.find((c) => c.kind === "listReviews")!;
    await act(async () => {
      getSetA.settled = true;
      listA.settled = true;
      getSetA.d.resolve(makeSettings(false));
      listA.d.resolve({ reviews: [] });
    });
    await flush();

    // Start both a settings PUT and a Review my week POST under Owner A.
    await act(async () => {
      toggle(t("weekly-review.enabled"))!.click();
      startButton()!.click();
    });
    const putA = hub.calls.find((c) => c.kind === "putSettings")!;
    const startA = hub.calls.find((c) => c.kind === "startReview")!;
    expect(putA).toBeDefined();
    expect(startA).toBeDefined();

    // Switch to Owner B while Owner A's PUT and POST are still in flight.
    await act(async () => {
      setToken("wr-owner-B");
    });
    await flush();
    const getSetB = hub.calls.filter((c) => c.kind === "getSettings").at(-1)!;
    const listB = hub.calls.filter((c) => c.kind === "listReviews").at(-1)!;
    await act(async () => {
      getSetB.settled = true;
      listB.settled = true;
      getSetB.d.resolve(makeSettings(false));
      listB.d.resolve({ reviews: [] });
    });
    await flush();

    // Start Owner B's own PUT and POST.
    await act(async () => {
      toggle(t("weekly-review.enabled"))!.click();
      startButton()!.click();
    });
    const putB = hub.calls.filter((c) => c.kind === "putSettings").at(-1)!;
    const startB = hub.calls.filter((c) => c.kind === "startReview").at(-1)!;
    expect(putB).not.toBe(putA);
    expect(startB).not.toBe(startA);

    // Owner A's stale PUT rejects and stale POST resolves while Owner B's mutations are still pending.
    toast.mockClear();
    await act(async () => {
      putA.settled = true;
      putA.d.reject(new Error("Owner A save error"));
      startA.settled = true;
      startA.d.resolve(makeReviewItem("rev-a-stale", "Stale A"));
    });
    await flush();

    // Must NOT toast, must NOT navigate, and must NOT unlock Owner B's switches or start button.
    expect(toast).not.toHaveBeenCalled();
    expect(hub.navigated).toEqual([]);
    expect(toggle(t("weekly-review.source_todos"))!.disabled).toBe(true);

    // Clicking another switch or Start while Owner B's requests are pending must stay blocked.
    await act(async () => {
      toggle(t("weekly-review.source_todos"))!.click();
      startButton()!.click();
    });
    expect(hub.calls.filter((c) => c.kind === "putSettings")).toHaveLength(2);
    expect(hub.calls.filter((c) => c.kind === "startReview")).toHaveLength(2);

    // Settle Owner B's PUT and POST cleanly.
    await act(async () => {
      putB.settled = true;
      putB.d.resolve(putB.payload);
      startB.settled = true;
      startB.d.resolve(makeReviewItem("rev-b-new", "Owner B New"));
    });
    await flush();
    expect(hub.navigated).toEqual(["/reviews/rev-b-new"]);
    expect(toggle(t("weekly-review.enabled"))?.getAttribute("aria-checked")).toBe("true");
  });

  it("MBT: preserves credential isolation and single-flight write locks under seeded interleavings", async () => {
    const cov = {
      ownerSwitchCleared: 0,
      staleReadDropped: 0,
      stalePutDropped: 0,
      staleStartDropped: 0,
      putCommitted: 0,
      startCommitted: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      hub.calls = [];
      hub.nextId = 1;
      hub.navigated = [];
      toast.mockClear();
      let ownerTag: "A" | "B" = "A";
      let ownerSeq = 1;
      let epoch = 1;
      setToken(`mbt-wr-A-${ownerSeq}`);

      interface Tracked {
        call: PendingCall;
        owner: "A" | "B";
        epoch: number;
      }
      const tracked: Tracked[] = [];
      let captured = 0;
      const capture = () => {
        while (captured < hub.calls.length) {
          tracked.push({ call: hub.calls[captured]!, owner: ownerTag, epoch });
          captured += 1;
        }
      };

      act(() => root.render(<ReviewSettings tab="weekly-review" />));
      capture();

      type Action =
        | { type: "switchOwner" }
        | { type: "toggleEnabled" }
        | { type: "startReview" }
        | { type: "settle"; index: number; ok: boolean };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "ReviewSettings.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const pending = tracked.filter((t) => !t.call.settled);
            const choices: Action[] = [
              { type: "switchOwner" },
              { type: "toggleEnabled" },
              { type: "startReview" },
            ];
            if (pending.length > 0) {
              const idx = rng.int(pending.length);
              choices.push(
                { type: "settle", index: idx, ok: true },
                { type: "settle", index: idx, ok: true },
                { type: "settle", index: idx, ok: false },
              );
            }
            return choices;
          },
          step: async (state, action) => {
            if (action.type === "switchOwner") {
              ownerTag = ownerTag === "A" ? "B" : "A";
              ownerSeq += 1;
              epoch += 1;
              hub.navigated = [];
              await act(async () => {
                setToken(`mbt-wr-${ownerTag}-${ownerSeq}`);
              });
              await flush();
              capture();
              cov.ownerSwitchCleared += 1;
            } else if (action.type === "toggleEnabled") {
              const sw = toggle(t("weekly-review.enabled"));
              if (sw && !sw.disabled) {
                await act(async () => {
                  sw.click();
                });
                capture();
              }
            } else if (action.type === "startReview") {
              const btn = startButton();
              if (btn && !btn.disabled) {
                await act(async () => {
                  btn.click();
                });
                capture();
              }
            } else if (action.type === "settle") {
              const pending = tracked.filter((t) => !t.call.settled);
              if (pending.length > 0) {
                const pick = pending[action.index % pending.length]!;
                const isStale = pick.owner !== ownerTag || pick.epoch !== epoch;
                await act(async () => {
                  pick.call.settled = true;
                  if (pick.call.kind === "getSettings") {
                    if (action.ok) pick.call.d.resolve(makeSettings(pick.owner === "A"));
                    else pick.call.d.reject(new Error("settings load err"));
                  } else if (pick.call.kind === "listReviews") {
                    if (action.ok) {
                      pick.call.d.resolve({
                        reviews: [makeReviewItem(`rev-${pick.owner}-${pick.call.id}`, `Owner-${pick.owner} Review-${pick.call.id}`)],
                      });
                    } else {
                      pick.call.d.reject(new Error("list load err"));
                    }
                  } else if (pick.call.kind === "putSettings") {
                    if (action.ok) pick.call.d.resolve(pick.call.payload);
                    else pick.call.d.reject(new Error("put err"));
                  } else {
                    if (action.ok) pick.call.d.resolve(makeReviewItem(`start-${pick.owner}-${pick.call.id}`, "Started"));
                    else pick.call.d.reject(new Error("start err"));
                  }
                });
                await flush();
                capture();
                if (isStale) {
                  if (pick.call.kind === "putSettings") cov.stalePutDropped += 1;
                  else if (pick.call.kind === "startReview") cov.staleStartDropped += 1;
                  else cov.staleReadDropped += 1;
                } else if (pick.call.kind === "putSettings" && action.ok) {
                  cov.putCommitted += 1;
                } else if (pick.call.kind === "startReview" && action.ok) {
                  cov.startCommitted += 1;
                }
              }
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            const text = host.textContent ?? "";
            const other = ownerTag === "A" ? "B" : "A";
            if (text.includes(`Owner-${other}`)) {
              violations.push(`foreign owner ${other} review leaked into active owner ${ownerTag} settings`);
            }
            const activePuts = tracked.filter(
              (item) => item.call.kind === "putSettings" && !item.call.settled && item.owner === ownerTag && item.epoch === epoch,
            );
            if (activePuts.length > 1) {
              violations.push(`multiple concurrent settings PUTs (${activePuts.length}) for owner ${ownerTag}`);
            }
            const activeStarts = tracked.filter(
              (item) => item.call.kind === "startReview" && !item.call.settled && item.owner === ownerTag && item.epoch === epoch,
            );
            if (activeStarts.length > 1) {
              violations.push(`multiple concurrent startReview POSTs (${activeStarts.length}) for owner ${ownerTag}`);
            }
            const badNav = hub.navigated.find((nav) => nav.includes(`start-${other}-`));
            if (badNav) {
              violations.push(`stale navigation to foreign owner ${other}: ${badNav}`);
            }
            return violations;
          },
        },
        seed,
        { steps: 25 },
      );

      expect(result.ok, result.violation ? result.violation.message : undefined).toBe(true);
      act(() => root.unmount());
      root = createRoot(host);
    }

    expect(cov.ownerSwitchCleared).toBeGreaterThan(0);
    expect(cov.staleReadDropped).toBeGreaterThan(0);
    expect(cov.stalePutDropped).toBeGreaterThan(0);
    expect(cov.staleStartDropped).toBeGreaterThan(0);
    expect(cov.putCommitted).toBeGreaterThan(0);
    expect(cov.startCommitted).toBeGreaterThan(0);
  });
});
