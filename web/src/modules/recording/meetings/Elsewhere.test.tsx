// @vitest-environment jsdom
// Meetings recorded on another device (docs/web/web.md "Meetings", Recorded elsewhere): the page asks the hub with
// `now=1` and shows each meeting but its own recording, with its device, name and Open; an older hub's answer without
// `now` shows nothing; and the confirm says which device records what before recording here too. A meeting the Feishu
// meeting bot records reads as Persona taking notes in the Feishu meeting, not as a device.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import { ApiError } from "../../../lib/api";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../../test/mbt-engine";
import { deviceName, ElsewhereConfirm, ElsewhereRows, endElsewhere, useRecordingsElsewhere, type RecordingNow } from "./Elsewhere";
import { MEETINGS_CHANNEL } from "./meeting-parts";

const hub = vi.hoisted(() => ({ answer: {} as unknown, asked: [] as unknown[] }));
const toasts = vi.hoisted(() => [] as string[]);
const nav = vi.hoisted(() => ({ to: [] as unknown[] }));
vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: vi.fn(async (path: string, init: unknown) => {
    hub.asked.push([path, init]);
    const answer = typeof hub.answer === "function" ? (hub.answer as (p: string) => unknown)(path) : hub.answer;
    if (answer instanceof Error) throw answer;
    return answer;
  }),
}));
vi.mock("../../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../../ui/atoms")>()), toast: (text: string) => void toasts.push(text) }));
vi.mock("../../../lib/router", async (orig) => ({ ...(await orig<typeof import("../../../lib/router")>()), navigate: (r: unknown) => void nav.to.push(r) }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const phone: RecordingNow = { id: "rec-phone", name: "Weekly product sync", device: "phone", started_at: new Date(Date.now() - 125_000).toISOString() };
const mine: RecordingNow = { id: "rec-here", name: "Meeting", device: "computer", started_at: new Date().toISOString() };

function Page({ own }: { own?: string }) {
  return <ElsewhereRows list={useRecordingsElsewhere(own)} />;
}

async function draw(own?: string) {
  await act(async () => root.render(<Page own={own} />));
  await act(async () => {});
  return host;
}

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  hub.asked = [];
  nav.to = [];
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  toasts.length = 0;
});

const click = (sel: string) => (document.querySelector(sel) as HTMLElement).click();

// #22594: End on each, through the hub (#22551), asked as the page's own End asks; this browser's other tab says so.
describe("ending one from here", () => {
  it("asks, then ends it through the hub, and the row goes once the hub says it is over", async () => {
    hub.answer = (path: string) => (path.endsWith("/stop") ? { state: "ended" } : { now: [phone] });
    const el = await draw();
    act(() => click('[data-testid="meeting-elsewhere-end"]'));
    expect(hub.asked.some((a) => (a as string[])[0].endsWith("/stop"))).toBe(false);
    await act(async () => click('[data-testid="meeting-elsewhere-end-confirm"]'));
    await act(async () => {});
    expect(hub.asked).toContainEqual(["/recordings/rec-phone/stop", { method: "POST" }]);
    expect(el.querySelector('[data-testid="meeting-elsewhere"]')).toBeNull();
  });

  it("says Ending while its recorder ends it, and the End is back when the hub refused", async () => {
    hub.answer = (path: string) => (path.endsWith("/stop") ? { state: "stopping" } : { now: [phone] });
    const el = await draw();
    act(() => click('[data-testid="meeting-elsewhere-end"]'));
    await act(async () => click('[data-testid="meeting-elsewhere-end-confirm"]'));
    expect(el.querySelector('[role="status"]')?.textContent).toBeTruthy();
    expect(el.querySelector('[data-testid="meeting-elsewhere-end"]')).toBeNull();
    act(() => root.unmount());
    root = createRoot(host);
    hub.answer = (path: string) => (path.endsWith("/stop") ? new Error("refused") : { now: [phone] });
    await draw();
    act(() => click('[data-testid="meeting-elsewhere-end"]'));
    await act(async () => click('[data-testid="meeting-elsewhere-end-confirm"]'));
    await act(async () => {});
    expect(toasts).toHaveLength(1);
    expect(host.querySelector('[data-testid="meeting-elsewhere-end"]')).not.toBeNull();
  });

  it("says plainly when the hub is too old to end it: end it on the device that records", async () => {
    hub.answer = (path: string) => (path.endsWith("/stop") ? new ApiError(404, "Not Found", { code: "not_found" }) : { now: [phone] });
    await draw();
    act(() => click('[data-testid="meeting-elsewhere-end"]'));
    await act(async () => click('[data-testid="meeting-elsewhere-end-confirm"]'));
    await act(async () => {});
    expect(toasts).toEqual(["Persona 服务器还没更新，这里结束不了。请到正在录音的那台设备上结束。"]);
    expect(host.querySelector('[data-testid="meeting-elsewhere-end"]')).not.toBeNull();
  });

  it("asks this browser's recording tab to end it at once, so even a hub too old to end it is no dead end", async () => {
    vi.stubGlobal("navigator", { ...navigator, locks: { query: async () => ({ held: [{ name: "persona-meeting-rec-here" }] }) } });
    const heard: unknown[] = [];
    const tab = new BroadcastChannel(MEETINGS_CHANNEL);
    tab.onmessage = (e) => void heard.push(e.data);
    hub.answer = (path: string) => (path.endsWith("/stop") ? new ApiError(405, "Method Not Allowed", { code: "method_not_allowed" }) : { now: [mine] });
    const el = await draw();
    act(() => click('[data-testid="meeting-elsewhere-end"]'));
    await act(async () => click('[data-testid="meeting-elsewhere-end-confirm"]'));
    await act(async () => {});
    await act(async () => new Promise((r) => setTimeout(r, 20)));
    tab.close();
    expect(heard).toEqual([{ type: "end", id: "rec-here" }]);
    expect(toasts).toEqual([]);
    expect(el.querySelector('[role="status"]')).not.toBeNull();
  });

  it("says this computer records the one another tab of this browser holds", async () => {
    vi.stubGlobal("navigator", { ...navigator, locks: { query: async () => ({ held: [{ name: "persona-meeting-rec-here" }] }) } });
    hub.answer = { now: [mine, { ...phone, device: "computer" }] };
    const el = await draw();
    const rows = [...el.querySelectorAll('[data-testid="meeting-elsewhere"] > div')];
    expect(rows.map((r) => r.getAttribute("data-here"))).toEqual(["true", null]);
  });
});

describe("meetings recorded on another device", () => {
  it("shows each one but this page's own, with its device, name and Open", async () => {
    hub.answer = { now: [phone, mine] };
    const el = await draw("rec-here");
    expect(hub.asked[0]).toEqual(["/recordings", { query: { now: "1" } }]);
    const rows = el.querySelectorAll('[data-testid="meeting-elsewhere"] > div');
    expect(rows).toHaveLength(1);
    expect(rows[0].textContent).toContain("Weekly product sync");
    expect(rows[0].textContent).toContain("02:05");
    act(() => (el.querySelector('[data-testid="meeting-elsewhere-open"]') as HTMLElement).click());
    expect(nav.to).toEqual(["/kb/recordings/rec-phone"]);
  });

  it("shows nothing for an older hub's answer", async () => {
    hub.answer = { days: 14, recordings: [] };
    const el = await draw();
    expect(el.querySelector('[data-testid="meeting-elsewhere"]')).toBeNull();
  });

  it("asks before recording here, naming the device and the meeting", async () => {
    const start = vi.fn();
    await act(async () => root.render(<ElsewhereConfirm other={phone} onClose={() => {}} onStart={start} />));
    const dialog = document.body.textContent ?? "";
    expect(dialog).toContain("Weekly product sync");
    act(() => (document.querySelector('[data-testid="meeting-elsewhere-start"]') as HTMLElement).click());
    expect(start).toHaveBeenCalledOnce();
  });

  it("renders lark as Feishu meeting bot and unknown devices like computer in elsewhere rows", async () => {
    const computer = deviceName("computer");
    const lark = deviceName("lark");
    expect(lark).not.toBe(computer);
    expect(lark).not.toBe(deviceName("phone"));
    expect(lark).not.toBe(deviceName("watch"));
    expect(deviceName("unknown-device")).toBe(computer);
    expect(deviceName("phone")).not.toBe(computer);
    expect(deviceName("watch")).not.toBe(computer);

    const larkRow: RecordingNow = { id: "rec-lark", name: "Team standup", device: "lark", started_at: new Date(Date.now() - 60_000).toISOString() };
    hub.answer = { now: [larkRow] };
    const el = await draw();
    const rowText = el.querySelector('[data-testid="meeting-elsewhere"]')?.textContent ?? "";
    // the bot is Persona in the online meeting, not a device of the owner's that records
    expect(rowText).toContain(t("recording.meet_now_lark"));
    expect(rowText).not.toContain(t("recording.meet_now_on", { device: lark }));
    expect(rowText).toContain("Team standup");
  });

  it("asks before recording here in the bot's words while it takes notes in a Feishu meeting", async () => {
    const bot: RecordingNow = { id: "rec-lark", name: "Team standup", device: "lark", started_at: new Date().toISOString() };
    await act(async () => root.render(<ElsewhereConfirm other={bot} onClose={() => {}} onStart={() => {}} />));
    const dialog = document.body.textContent ?? "";
    expect(dialog).toContain(t("recording.meet_now_lark_confirm_title"));
    expect(dialog).toContain(t("recording.meet_now_lark_confirm_body", { name: "Team standup" }));
    expect(dialog).not.toContain(t("recording.meet_now_confirm_title", { device: deviceName("lark") }));
  });
});

describe("elsewhere polling and stop concurrency fencing", () => {
  it("drops stale GET /recordings?now=1 responses that settle after a newer poll (including across heldLocks)", async () => {
    const pendingPolls: Array<{ resolve: (v: unknown) => void; reject: (e: unknown) => void }> = [];
    hub.answer = (path: string) => {
      if (path === "/recordings") {
        return new Promise((resolve, reject) => {
          pendingPolls.push({ resolve, reject });
        });
      }
      return { state: "ended" };
    };
    const lockResolvers: Array<(v: { held: Array<{ name: string }> }) => void> = [];
    vi.stubGlobal("navigator", {
      ...navigator,
      locks: { query: () => new Promise((resolve) => { lockResolvers.push(resolve); }) },
    });

    await draw();
    expect(pendingPolls).toHaveLength(1);

    // Trigger a newer visibility refresh while poll #1 is still waiting for the network.
    Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(pendingPolls).toHaveLength(2);

    // Poll #2 finishes first with an empty list (recording already stopped).
    await act(async () => pendingPolls[1].resolve({ now: [] }));
    expect(host.querySelector('[data-testid="meeting-elsewhere"]')).toBeNull();

    // Poll #1 settles late with an older computer recording and slow heldLocks(); must not resurrect it.
    await act(async () => pendingPolls[0].resolve({ now: [mine] }));
    if (lockResolvers.length > 0) {
      await act(async () => lockResolvers[0]({ held: [{ name: "persona-meeting-rec-here" }] }));
    }
    expect(host.querySelector('[data-testid="meeting-elsewhere"]')).toBeNull();
  });

  it("deduplicates concurrent stop submissions and encodes recording ids", async () => {
    let resolveStop!: (v: unknown) => void;
    const recWithSlash: RecordingNow = { id: "rec/a?b", name: "Slash meeting", device: "phone", started_at: new Date().toISOString() };
    hub.answer = (path: string) => {
      if (path.endsWith("/stop")) return new Promise((resolve) => { resolveStop = resolve; });
      return { now: [recWithSlash] };
    };
    await draw();
    act(() => click('[data-testid="meeting-elsewhere-end"]'));
    const confirmBtn = document.querySelector('[data-testid="meeting-elsewhere-end-confirm"]') as HTMLElement;
    await act(async () => {
      confirmBtn.click();
      confirmBtn.click();
    });
    const stops = hub.asked.filter((a) => (a as string[])[0].endsWith("/stop"));
    expect(stops).toHaveLength(1);
    expect((stops[0] as string[])[0]).toBe("/recordings/rec%2Fa%3Fb/stop");

    await act(async () => resolveStop({ state: "ended" }));
    expect(host.querySelector('[data-testid="meeting-elsewhere"]')).toBeNull();
    // Flush the 0ms reread timer scheduled by "ended" before later tests switch to fake timers.
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
  });

  it("preserves monotonic latest-poll and stop-dedup invariants across bounded deterministic seeded interleavings", async () => {
    interface Deferred<T = unknown> {
      promise: Promise<T>;
      resolve: (v: T) => void;
      reject: (e: unknown) => void;
    }
    const mkDeferred = <T = unknown>(): Deferred<T> => {
      let resolve!: (v: T) => void;
      let reject!: (e: unknown) => void;
      const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
      return { promise, resolve, reject };
    };

    const recA: RecordingNow = { id: "rec-a", name: "Alpha", device: "phone", started_at: new Date().toISOString() };
    const recB: RecordingNow = { id: "rec-b", name: "Beta", device: "computer", started_at: new Date().toISOString() };

    type PendingPoll = { id: number; seq: number; deferred: Deferred };
    type PendingStop = { id: number; recId: "rec-a" | "rec-b"; deferred: Deferred; done: Promise<"ended" | "stopping" | null> };
    type PollPayload = "empty" | "a" | "b" | "ab" | "error" | "not_found";
    type StopOutcome = "ended" | "stopping" | "error" | "old_hub_404";

    type Action =
      | { kind: "poll" }
      | { kind: "stop"; recId: "rec-a" | "rec-b" }
      | { kind: "settle_poll"; id: number; payload: PollPayload }
      | { kind: "settle_stop"; id: number; outcome: StopOutcome };

    interface ModelState {
      readSeq: number;
      shownIds: string[];
      activeStops: Set<string>;
      nextId: number;
      polls: PendingPoll[];
      stops: PendingStop[];
    }

    const cov = {
      stalePollOkDropped: 0,
      stalePollErrorDropped: 0,
      stalePoll404Dropped: 0,
      duplicateStopDeduped: 0,
      stopEndedThenReread: 0,
      stopFailedThenRetried: 0,
    };

    const runSeed = (seed: number, steps: number) => {
      const rawPolls: Deferred[] = [];
      const rawStops: Array<{ recId: string; deferred: Deferred }> = [];
      const allStopDeferreds: Deferred[] = [];
      const retriedAfterFail = new Set<string>();
      let observed: { ids: string[]; extraPolls: number; extraStops: number } = { ids: [], extraPolls: 0, extraStops: 0 };

      const model: AsyncMbtModel<ModelState, Action, { ids: string[]; extraPolls: number; extraStops: number }> = {
        name: "elsewhere-poll-stop",
        async initial() {
          vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
          rawPolls.length = 0;
          rawStops.length = 0;
          retriedAfterFail.clear();
          hub.asked = [];
          toasts.length = 0;
          Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
          vi.stubGlobal("navigator", {
            ...navigator,
            locks: { query: async () => ({ held: [{ name: "persona-meeting-rec-b" }] }) },
          });
          hub.answer = (path: string) => {
            if (path === "/recordings") {
              const d = mkDeferred();
              rawPolls.push(d);
              return d.promise;
            }
            const m = /^\/recordings\/([^/]+)\/stop$/.exec(path);
            if (m) {
              const d = mkDeferred();
              rawStops.push({ recId: decodeURIComponent(m[1]), deferred: d });
              allStopDeferreds.push(d);
              return d.promise;
            }
            return {};
          };
          act(() => root.unmount());
          root = createRoot(host);
          await act(async () => root.render(<Page />));
          const initialPoll = rawPolls.shift()!;
          return {
            readSeq: 1,
            shownIds: [],
            activeStops: new Set<string>(),
            nextId: 2,
            polls: [{ id: 1, seq: 1, deferred: initialPoll }],
            stops: [],
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          if (s.polls.length < 3) list.push({ kind: "poll" });
          list.push({ kind: "stop", recId: rng.pick(["rec-a", "rec-b"] as const) });
          if (s.activeStops.size > 0) {
            list.push({ kind: "stop", recId: rng.pick([...s.activeStops] as Array<"rec-a" | "rec-b">) });
          }
          for (const p of s.polls) {
            list.push({ kind: "settle_poll", id: p.id, payload: rng.pick(["empty", "a", "b", "ab", "error", "not_found"] as const) });
          }
          for (const st of s.stops) {
            list.push({ kind: "settle_stop", id: st.id, outcome: rng.pick(["ended", "stopping", "error", "old_hub_404"] as const) });
          }
          return list;
        },
        async step(prev: ModelState, action: Action) {
          const s: ModelState = {
            readSeq: prev.readSeq,
            shownIds: [...prev.shownIds],
            activeStops: new Set(prev.activeStops),
            nextId: prev.nextId,
            polls: [...prev.polls],
            stops: [...prev.stops],
          };

          if (action.kind === "poll") {
            s.readSeq++;
            await act(async () => {
              document.dispatchEvent(new Event("visibilitychange"));
            });
            const d = rawPolls.shift();
            if (!d) throw new Error("expected GET /recordings poll");
            s.polls.push({ id: s.nextId++, seq: s.readSeq, deferred: d });
          } else if (action.kind === "stop") {
            if (s.activeStops.has(action.recId)) {
              cov.duplicateStopDeduped++;
              const before = rawStops.length;
              void endElsewhere(action.recId, false);
              if (rawStops.length !== before) throw new Error("duplicate stop issued network call");
            } else {
              if (retriedAfterFail.has(action.recId)) cov.stopFailedThenRetried++;
              s.activeStops.add(action.recId);
              const done = endElsewhere(action.recId, false);
              const raw = rawStops.shift();
              if (!raw || raw.recId !== action.recId) throw new Error(`expected POST stop for ${action.recId}`);
              s.stops.push({ id: s.nextId++, recId: action.recId, deferred: raw.deferred, done });
            }
          } else if (action.kind === "settle_poll") {
            const idx = s.polls.findIndex((p) => p.id === action.id);
            const p = s.polls.splice(idx, 1)[0]!;
            const stale = p.seq !== s.readSeq;
            if (action.payload === "error" || action.payload === "not_found") {
              if (stale && action.payload === "error") cov.stalePollErrorDropped++;
              if (stale && action.payload === "not_found") cov.stalePoll404Dropped++;
              const err = action.payload === "not_found" ? new ApiError(404, "not found", { code: "not_found" }) : new Error("poll failed");
              await act(async () => { p.deferred.reject(err); });
            } else {
              if (stale) cov.stalePollOkDropped++;
              const rows = action.payload === "empty" ? [] : action.payload === "a" ? [recA] : action.payload === "b" ? [recB] : [recA, recB];
              await act(async () => {
                p.deferred.resolve({ now: rows });
                await Promise.resolve();
                await Promise.resolve();
              });
              if (!stale) s.shownIds = rows.map((r) => r.id);
            }
          } else if (action.kind === "settle_stop") {
            const idx = s.stops.findIndex((st) => st.id === action.id);
            const st = s.stops.splice(idx, 1)[0]!;
            s.activeStops.delete(st.recId);
            if (action.outcome === "ended" || action.outcome === "stopping") {
              await act(async () => {
                st.deferred.resolve({ state: action.outcome });
                await st.done;
              });
              if (action.outcome === "ended") {
                cov.stopEndedThenReread++;
                await act(async () => { vi.advanceTimersByTime(0); });
                while (rawPolls.length > 0) {
                  s.readSeq++;
                  s.polls.push({ id: s.nextId++, seq: s.readSeq, deferred: rawPolls.shift()! });
                }
              }
            } else {
              retriedAfterFail.add(st.recId);
              const err = action.outcome === "old_hub_404" ? new ApiError(404, "old hub", { code: "not_found" }) : new Error("stop failed");
              await act(async () => {
                st.deferred.reject(err);
                await st.done;
              });
              // Failed stop triggers immediate rereads().
              while (rawPolls.length > 0) {
                s.readSeq++;
                s.polls.push({ id: s.nextId++, seq: s.readSeq, deferred: rawPolls.shift()! });
              }
            }
          }

          const domNames = [...host.querySelectorAll('[data-testid="meeting-elsewhere"] > div')].map((row) =>
            row.textContent?.includes("Alpha") ? "rec-a" : "rec-b",
          );
          observed = { ids: domNames, extraPolls: rawPolls.length, extraStops: rawStops.length };
          return { state: s, observed };
        },
        invariants({ stateAfter, observed: obs }) {
          const errs: string[] = [];
          if (obs.extraPolls !== 0) errs.push(`unexpected polls: ${obs.extraPolls}`);
          if (obs.extraStops !== 0) errs.push(`unexpected stops: ${obs.extraStops}`);
          if (JSON.stringify(obs.ids) !== JSON.stringify(stateAfter.shownIds)) {
            errs.push(`rendered ids ${JSON.stringify(obs.ids)} != expected ${JSON.stringify(stateAfter.shownIds)}`);
          }
          return errs;
        },
      };

      return runMbtAsync(model, seed, { steps }).finally(async () => {
        for (const d of allStopDeferreds) d.resolve({ state: "ended" });
        await Promise.resolve();
        await Promise.resolve();
        vi.useRealTimers();
      });
    };

    for (let seed = 3001; seed <= 3030; seed++) {
      const res = await runSeed(seed, 35);
      if (!res.ok) {
        const trace = res.steps.map((st) => `${st.index}: ${JSON.stringify(st.action)}`).join("\n");
        expect.fail(`seed ${seed} failed at step ${res.violation?.stepIndex}: ${res.violation?.message}\n${trace}`);
      }
    }

    expect(cov.stalePollOkDropped).toBeGreaterThan(0);
    expect(cov.stalePollErrorDropped).toBeGreaterThan(0);
    expect(cov.stalePoll404Dropped).toBeGreaterThan(0);
    expect(cov.duplicateStopDeduped).toBeGreaterThan(0);
    expect(cov.stopEndedThenReread).toBeGreaterThan(0);
    expect(cov.stopFailedThenRetried).toBeGreaterThan(0);
  });
});
