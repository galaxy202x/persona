// @vitest-environment jsdom
// The Feishu meeting number field (docs/web/web.md "Meetings", Feishu meeting): what the owner types or pastes, shown in
// threes, and the 9 digits the join sends; a meeting link gives its /j/<digits>, anything else is no meeting number.
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../../lib/api";
import type { LarkUpcomingMeeting } from "../../../lib/lark-meeting-join-wire";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../../test/mbt-engine";

const apiMock = vi.hoisted(() => vi.fn());

vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: apiMock,
}));

const {
  askCalendarGrant,
  cancelLark,
  groupDigits,
  joinLark,
  larkState,
  leaveLark,
  meetingDigits,
  numberField,
  pollLark,
  readUpcoming,
  resetLarkForTest,
  setPick,
} = await import("./lark-join");

describe("meeting numbers", () => {
  it("reads 9 digits typed with spaces or dashes", () => {
    expect(meetingDigits("123456789")).toBe("123456789");
    expect(meetingDigits("123 456 789")).toBe("123456789");
    expect(meetingDigits(" 123-456-789 ")).toBe("123456789");
  });

  it("reads the number from a pasted meeting link", () => {
    expect(meetingDigits("https://vc.feishu.cn/j/123456789")).toBe("123456789");
    expect(meetingDigits("https://vc.larksuite.com/j/987654321?from=calendar")).toBe("987654321");
  });

  it("refuses anything that is no 9-digit meeting number", () => {
    expect(meetingDigits("")).toBeNull();
    expect(meetingDigits("12345678")).toBeNull();
    expect(meetingDigits("1234567890")).toBeNull();
    expect(meetingDigits("12345678a")).toBeNull();
    expect(meetingDigits("https://vc.feishu.cn/j/1234567890")).toBeNull();
    expect(meetingDigits("https://example.com/calendar/event")).toBeNull();
  });

  it("shows digits in threes as they are typed, and a link or an invitation as its number", () => {
    expect(groupDigits("123456789")).toBe("123 456 789");
    expect(numberField("1234")).toBe("123 4");
    expect(numberField("123 456 7")).toBe("123 456 7");
    expect(numberField("123-456-789")).toBe("123 456 789");
    expect(numberField("https://vc.feishu.cn/j/123456789")).toBe("123 456 789");
    expect(numberField("Meeting ID: 123 456 789")).toBe("123 456 789");
    // two numbers in the text: which one is not guessed
    expect(numberField("123 456 789 or 987 654 321")).toBe("123 456 789 or 987 654 321");
    expect(numberField("weekly sync")).toBe("weekly sync");
  });
});

describe("cancelLark and pollLark fencing", () => {
  beforeEach(() => {
    apiMock.mockReset();
    resetLarkForTest();
  });

  it("ignores in-flight pollLark responses and errors while cancelLark is pending and deduplicates repeat cancels", async () => {
    let resolvePoll!: (v: unknown) => void;
    let resolveStop!: (v: unknown) => void;

    apiMock.mockResolvedValueOnce({ state: "waiting", recording_id: "rec-1", message: "Waiting" });
    await joinLark({ meeting_no: "123456789" }, "Standup");
    expect(larkState().join?.phase).toBe("waiting");

    apiMock.mockImplementationOnce(() => new Promise((res) => { resolvePoll = res; }));
    const pollPromise = pollLark();

    apiMock.mockImplementationOnce(() => new Promise((res) => { resolveStop = res; }));
    const cancel1 = cancelLark();
    expect(larkState().join?.cancelling).toBe(true);

    // A second cancel while the first is in flight must not issue another stop POST.
    const cancel2 = await cancelLark();
    expect(cancel2).toBe(true);
    expect(apiMock).toHaveBeenCalledTimes(3); // join + poll + 1 stop

    // The earlier poll resolves while cancel is still in flight; it must not clear `cancelling`.
    resolvePoll({ state: "waiting", recording_id: "rec-1", message: "Still waiting" });
    await pollPromise;
    expect(larkState().join?.cancelling).toBe(true);
    expect(larkState().join?.phase).toBe("waiting");

    resolveStop({ state: "stopped" });
    expect(await cancel1).toBe(true);
    expect(larkState().join).toBeNull();
  });

  it("ignores a stale pollLark error while cancelLark is pending and fences stale cancelLark completions across generations", async () => {
    let rejectPoll!: (err: unknown) => void;
    let resolveStop!: (v: unknown) => void;

    apiMock.mockResolvedValueOnce({ state: "waiting", recording_id: "rec-2", message: "Waiting" });
    await joinLark({ meeting_no: "123456789" }, "Sync");

    apiMock.mockImplementationOnce(() => new Promise((_res, rej) => { rejectPoll = rej; }));
    const pollPromise = pollLark();

    apiMock.mockImplementationOnce(() => new Promise((res) => { resolveStop = res; }));
    const cancelPromise = cancelLark();
    expect(larkState().join?.cancelling).toBe(true);

    // Poll rejects with join_not_found while cancel is pending; must not clear join out from under cancel.
    rejectPoll(new ApiError(404, "not found", { error: "not found", code: "join_not_found" }));
    await pollPromise;
    expect(larkState().join?.cancelling).toBe(true);

    // Leave and rejoin the same recording before the old stop finishes.
    leaveLark();
    apiMock.mockResolvedValueOnce({ state: "waiting", recording_id: "rec-2", message: "Rejoined" });
    await joinLark({ meeting_no: "123456789" }, "Sync");

    resolveStop({ state: "stopped" });
    await cancelPromise;
    expect(larkState().join?.recordingId).toBe("rec-2");
    expect(larkState().join?.message).toBe("Rejoined");
  });

  it("ignores stale pollLark responses and errors after a newer poll settled the join as joined or failed", async () => {
    let resolveSlowPoll!: (v: unknown) => void;
    let rejectSlowPoll!: (err: unknown) => void;

    apiMock.mockResolvedValueOnce({ state: "waiting", recording_id: "rec-3", message: "Waiting" });
    await joinLark({ meeting_no: "123456789" }, "Design Review");
    expect(larkState().join?.phase).toBe("waiting");

    // Earlier poll hangs while a subsequent poll sees the bot join.
    apiMock.mockImplementationOnce(() => new Promise((res) => { resolveSlowPoll = res; }));
    const slowPoll = pollLark();

    apiMock.mockImplementationOnce(() => new Promise((_res, rej) => { rejectSlowPoll = rej; }));
    const slowErrorPoll = pollLark();

    apiMock.mockResolvedValueOnce({ state: "joined", recording_id: "rec-3" });
    await pollLark();
    expect(larkState().join?.phase).toBe("joined");
    const joinedAt = larkState().join?.joinedAt;

    // Late "waiting" response from the first poll must not revert "joined" back to "waiting".
    resolveSlowPoll({ state: "waiting", recording_id: "rec-3", message: "Still waiting" });
    await slowPoll;
    expect(larkState().join?.phase).toBe("joined");
    expect(larkState().join?.joinedAt).toBe(joinedAt);

    // Late join_not_found error from an earlier poll must not clear the settled "joined" state.
    rejectSlowPoll(new ApiError(404, "not found", { error: "not found", code: "join_not_found" }));
    await slowErrorPoll;
    expect(larkState().join?.phase).toBe("joined");

    // Repeat for a join that settled as "failed".
    resetLarkForTest();
    let resolveStaleBeforeFail!: (v: unknown) => void;
    apiMock.mockResolvedValueOnce({ state: "waiting", recording_id: "rec-4", message: "Waiting" });
    await joinLark({ meeting_no: "123456789" }, "Retro");

    apiMock.mockImplementationOnce(() => new Promise((res) => { resolveStaleBeforeFail = res; }));
    const stalePoll = pollLark();

    apiMock.mockResolvedValueOnce({ state: "failed", recording_id: "rec-4", message: "Meeting ended", retryable: false });
    await pollLark();
    expect(larkState().join?.phase).toBe("failed");
    expect(larkState().join?.message).toBe("Meeting ended");

    resolveStaleBeforeFail({ state: "waiting", recording_id: "rec-4", message: "Still waiting" });
    await stalePoll;
    expect(larkState().join?.phase).toBe("failed");
    expect(larkState().join?.message).toBe("Meeting ended");
  });
});

describe("readUpcoming and askCalendarGrant concurrency fencing", () => {
  const mkEvent = (id: string, title = id, meetingNo = "123456789"): LarkUpcomingMeeting => ({
    event_id: id as never,
    title,
    start: "2030-03-10T10:00:00Z",
    end: "2030-03-10T11:00:00Z",
    meeting_no: meetingNo,
    is_organizer: true,
    in_progress: false,
    private: false,
  });

  beforeEach(() => {
    localStorage.clear();
    apiMock.mockReset();
    resetLarkForTest();
  });

  it("drops stale readUpcoming completions and errors so they cannot clear a newer pick or flip off", async () => {
    let resolveSlow!: (v: unknown) => void;
    let rejectStaleErr!: (e: unknown) => void;

    apiMock.mockImplementationOnce(() => new Promise((res) => { resolveSlow = res; }));
    const slowRead = readUpcoming();

    apiMock.mockImplementationOnce(() => new Promise((_res, rej) => { rejectStaleErr = rej; }));
    const staleErrRead = readUpcoming();

    const ev1 = mkEvent("ev-1", "Weekly Sync");
    apiMock.mockResolvedValueOnce({ calendar: "ready", events: [ev1] });
    const latest = await readUpcoming();
    expect(latest?.calendar).toBe("ready");
    expect(latest?.events.map((e) => e.event_id)).toEqual(["ev-1"]);

    setPick({ event: ev1 });
    expect(larkState().pick.event?.event_id).toBe("ev-1");

    // Stale first read settles with empty events; must return null and preserve the picked event.
    resolveSlow({ calendar: "ready", events: [] });
    expect(await slowRead).toBeNull();
    expect(larkState().pick.event?.event_id).toBe("ev-1");

    // Stale second read fails with lark_meeting_join_off; must not throw or hide the feature.
    rejectStaleErr(new ApiError(409, "off", { error: "off", code: "lark_meeting_join_off" }));
    expect(await staleErrRead).toBeNull();
    expect(larkState().off).toBe(false);
  });

  it("deduplicates concurrent askCalendarGrant requests and fences older readUpcoming calls on grant completion", async () => {
    let resolveRead!: (v: unknown) => void;
    let resolveGrant!: (v: unknown) => void;

    apiMock.mockImplementationOnce(() => new Promise((res) => { resolveRead = res; }));
    const preGrantRead = readUpcoming();

    apiMock.mockImplementationOnce(() => new Promise((res) => { resolveGrant = res; }));
    const grant1 = askCalendarGrant();
    const grant2 = askCalendarGrant();
    expect(await grant2).toBeNull();
    expect(apiMock).toHaveBeenCalledTimes(2); // 1 upcoming + 1 calendar-grant

    resolveGrant({ link: "https://example.com/grant-1" });
    expect(await grant1).toBe("https://example.com/grant-1");

    // Pre-grant upcoming read finishes late; must be fenced as stale (null) instead of reverting grant state.
    resolveRead({ calendar: "needs_grant", events: [], grant_pending: false });
    expect(await preGrantRead).toBeNull();
  });

  it("satisfies the bounded seeded reference model across overlapping reads, grants, picks, and stale settlements", async () => {
    type Deferred<T = unknown> = { promise: Promise<T>; resolve: (v: T) => void; reject: (e: unknown) => void };
    const mkDeferred = <T = unknown>(): Deferred<T> => {
      let resolve!: (v: T) => void;
      let reject!: (e: unknown) => void;
      const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
      return { promise, resolve, reject };
    };

    type Pending =
      | { id: number; kind: "read"; gen: number; deferred: Deferred; done: Promise<unknown> }
      | { id: number; kind: "grant"; gen: number; deferred: Deferred; done: Promise<unknown> };

    type Outcome = "ready_ev1" | "ready_empty" | "needs_grant" | "grant_link" | "grant_unavailable" | "not_found" | "error" | "off";

    type Action =
      | { kind: "read" }
      | { kind: "grant" }
      | { kind: "pick"; evId: "ev-1" | "ev-2" | null }
      | { kind: "reset" }
      | { kind: "settle"; id: number; outcome: Outcome };

    interface State {
      off: boolean;
      pickedId: string | null;
      readGen: number;
      grantGen: number;
      grantInFlight: boolean;
      nextId: number;
      pending: Pending[];
      lastResult: { kind: "read" | "grant" | "none"; value: unknown; threw: boolean };
    }

    const cov = {
      staleReadAfterNewerReadOk: 0,
      staleReadAfterNewerReadError: 0,
      staleReadAfterNewerRead404: 0,
      staleReadAfterGrantLink: 0,
      staleReadAfterGrantUnavailable: 0,
      duplicateGrantSuppressed: 0,
      currentReadClearedMissingPick: 0,
      staleReadPreservedPick: 0,
    };

    const runOne = (seed: number, steps: number) => {
      const rawCalls: Array<{ method: string; path: string; deferred: Deferred }> = [];
      let lastOutcome: { kind: "read" | "grant" | "none"; value: unknown; threw: boolean } = { kind: "none", value: undefined, threw: false };

      const model: AsyncMbtModel<State, Action, {
        off: boolean;
        pickedId: string | null;
        extraCalls: number;
        lastResult: { kind: "read" | "grant" | "none"; value: unknown; threw: boolean };
      }> = {
        name: "lark-join-upcoming-grant",
        initial() {
          rawCalls.length = 0;
          lastOutcome = { kind: "none", value: undefined, threw: false };
          localStorage.clear();
          apiMock.mockReset();
          resetLarkForTest();
          apiMock.mockImplementation((path: string, init?: { method?: string }) => {
            const deferred = mkDeferred();
            rawCalls.push({ method: init?.method ?? "GET", path, deferred });
            return deferred.promise;
          });
          return {
            off: false,
            pickedId: null,
            readGen: 0,
            grantGen: 0,
            grantInFlight: false,
            nextId: 1,
            pending: [],
            lastResult: { kind: "none", value: undefined, threw: false },
          };
        },
        actions(s: State, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          const pendingReads = s.pending.filter((p) => p.kind === "read").length;
          if (pendingReads < 3) list.push({ kind: "read" });
          list.push({ kind: "grant" });
          if (s.grantInFlight) list.push({ kind: "grant" });
          list.push({ kind: "pick", evId: rng.pick(["ev-1", "ev-2", null] as const) });
          if (rng.bool(0.1)) list.push({ kind: "reset" });
          for (const req of s.pending) {
            if (req.kind === "read") {
              const outcomes: readonly Outcome[] = ["ready_ev1", "ready_empty", "needs_grant", "not_found", "error", "off"];
              list.push({ kind: "settle", id: req.id, outcome: rng.pick(outcomes) });
            } else {
              const outcomes: readonly Outcome[] = ["grant_link", "grant_link", "grant_unavailable", "not_found", "error", "off"];
              list.push({ kind: "settle", id: req.id, outcome: rng.pick(outcomes) });
            }
          }
          return list;
        },
        async step(prev: State, action: Action) {
          const s: State = {
            ...prev,
            pending: [...prev.pending],
            lastResult: { kind: "none", value: undefined, threw: false },
          };
          lastOutcome = { kind: "none", value: undefined, threw: false };

          const takeCall = (method: string, path: string) => {
            const idx = rawCalls.findIndex((c) => c.method === method && c.path === path);
            if (idx === -1) throw new Error(`missing call ${method} ${path}`);
            return rawCalls.splice(idx, 1)[0]!;
          };

          if (action.kind === "read") {
            s.readGen++;
            const done = readUpcoming().then(
              (v) => ({ value: v, threw: false }),
              (e) => ({ value: e, threw: true }),
            );
            const call = takeCall("GET", "/meetings/lark/upcoming");
            s.pending.push({ id: s.nextId++, kind: "read", gen: s.readGen, deferred: call.deferred, done });
          } else if (action.kind === "grant") {
            if (s.grantInFlight) {
              cov.duplicateGrantSuppressed++;
              const res = await askCalendarGrant();
              lastOutcome = { kind: "grant", value: res, threw: false };
              s.lastResult = { kind: "grant", value: null, threw: false };
            } else {
              s.grantInFlight = true;
              s.grantGen++;
              const done = askCalendarGrant().then(
                (v) => ({ value: v, threw: false }),
                (e) => ({ value: e, threw: true }),
              );
              const call = takeCall("POST", "/meetings/lark/calendar-grant");
              s.pending.push({ id: s.nextId++, kind: "grant", gen: s.grantGen, deferred: call.deferred, done });
            }
          } else if (action.kind === "pick") {
            if (action.evId === null) {
              setPick({ event: null });
              s.pickedId = null;
            } else {
              setPick({ event: mkEvent(action.evId) });
              s.pickedId = action.evId;
            }
          } else if (action.kind === "reset") {
            resetLarkForTest();
            s.off = false;
            s.pickedId = null;
            s.readGen++;
            s.grantGen++;
            s.grantInFlight = false;
          } else if (action.kind === "settle") {
            const idx = s.pending.findIndex((p) => p.id === action.id);
            const req = s.pending.splice(idx, 1)[0]!;
            if (req.kind === "read") {
              const stale = req.gen !== s.readGen;
              if (action.outcome === "ready_ev1" || action.outcome === "ready_empty" || action.outcome === "needs_grant") {
                if (stale) {
                  cov.staleReadAfterNewerReadOk++;
                  if (s.pickedId !== null && action.outcome !== "ready_ev1") cov.staleReadPreservedPick++;
                }
                const payload = action.outcome === "ready_ev1"
                  ? { calendar: "ready", events: [mkEvent("ev-1")] }
                  : action.outcome === "ready_empty"
                    ? { calendar: "ready", events: [] }
                    : { calendar: "needs_grant", events: [], grant_pending: false };
                req.deferred.resolve(payload);
                const r = await req.done as { value: unknown; threw: boolean };
                lastOutcome = { kind: "read", value: r.value === null ? null : (r.value as { calendar: string }).calendar, threw: r.threw };
                if (stale) {
                  s.lastResult = { kind: "read", value: null, threw: false };
                } else {
                  if (s.pickedId !== null) {
                    const keep = action.outcome === "ready_ev1" && s.pickedId === "ev-1";
                    if (!keep) {
                      cov.currentReadClearedMissingPick++;
                      s.pickedId = null;
                    }
                  }
                  s.lastResult = {
                    kind: "read",
                    value: action.outcome === "needs_grant" ? "needs_grant" : "ready",
                    threw: false,
                  };
                }
              } else {
                if (stale && action.outcome === "not_found") cov.staleReadAfterNewerRead404++;
                if (stale && action.outcome === "error") cov.staleReadAfterNewerReadError++;
                const err = action.outcome === "off"
                  ? new ApiError(409, "off", { error: "off", code: "lark_meeting_join_off" })
                  : action.outcome === "not_found"
                    ? new ApiError(404, "not found", { error: "not found", code: "join_not_found" })
                    : new Error("read failed");
                req.deferred.reject(err);
                const r = await req.done as { value: unknown; threw: boolean };
                lastOutcome = { kind: "read", value: r.threw ? "err" : r.value, threw: r.threw };
                if (stale) {
                  s.lastResult = { kind: "read", value: null, threw: false };
                } else if (action.outcome === "off") {
                  s.off = true;
                  s.lastResult = { kind: "read", value: null, threw: false };
                } else {
                  s.lastResult = { kind: "read", value: "err", threw: true };
                }
              }
            } else {
              const grantCurrent = req.gen === s.grantGen;
              const hadCurrentRead = s.pending.some((p) => p.kind === "read" && p.gen === s.readGen);
              if (action.outcome === "grant_link") {
                const link = `https://example.com/grant-${req.id}`;
                req.deferred.resolve({ link });
                const r = await req.done as { value: unknown; threw: boolean };
                lastOutcome = { kind: "grant", value: r.threw ? "err" : r.value, threw: r.threw };
                if (grantCurrent) {
                  if (hadCurrentRead) cov.staleReadAfterGrantLink++;
                  s.grantInFlight = false;
                  s.readGen++;
                  s.lastResult = { kind: "grant", value: link, threw: false };
                } else {
                  s.lastResult = { kind: "grant", value: null, threw: false };
                }
              } else if (action.outcome === "grant_unavailable") {
                req.deferred.reject(new ApiError(503, "unavail", { error: "unavail", code: "lark_calendar_grant_unavailable" }));
                const r = await req.done as { value: unknown; threw: boolean };
                lastOutcome = { kind: "grant", value: r.threw ? "err" : r.value, threw: r.threw };
                if (grantCurrent) {
                  if (hadCurrentRead) cov.staleReadAfterGrantUnavailable++;
                  s.grantInFlight = false;
                  s.readGen++;
                  s.lastResult = { kind: "grant", value: "unavailable", threw: false };
                } else {
                  s.lastResult = { kind: "grant", value: null, threw: false };
                }
              } else {
                const err = action.outcome === "off"
                  ? new ApiError(409, "off", { error: "off", code: "lark_meeting_join_off" })
                  : action.outcome === "not_found"
                    ? new ApiError(404, "not found", { error: "not found", code: "join_not_found" })
                    : new Error("grant failed");
                req.deferred.reject(err);
                const r = await req.done as { value: unknown; threw: boolean };
                lastOutcome = { kind: "grant", value: r.threw ? "err" : r.value, threw: r.threw };
                if (grantCurrent) {
                  s.grantInFlight = false;
                  if (action.outcome === "off") {
                    s.off = true;
                    s.lastResult = { kind: "grant", value: null, threw: false };
                  } else {
                    s.lastResult = { kind: "grant", value: "err", threw: true };
                  }
                } else {
                  s.lastResult = { kind: "grant", value: null, threw: false };
                }
              }
            }
          }

          return {
            state: s,
            observed: {
              off: larkState().off,
              pickedId: larkState().pick.event?.event_id ?? null,
              extraCalls: rawCalls.length,
              lastResult: lastOutcome,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const issues: string[] = [];
          if (observed.extraCalls !== 0) issues.push(`unexpected API calls: ${observed.extraCalls}`);
          if (observed.off !== stateAfter.off) issues.push(`off mismatch: got ${observed.off} want ${stateAfter.off}`);
          if (observed.pickedId !== stateAfter.pickedId) issues.push(`pickedId mismatch: got ${observed.pickedId} want ${stateAfter.pickedId}`);
          if (JSON.stringify(observed.lastResult) !== JSON.stringify(stateAfter.lastResult)) {
            issues.push(`result mismatch: got ${JSON.stringify(observed.lastResult)} want ${JSON.stringify(stateAfter.lastResult)}`);
          }
          return issues;
        },
      };
      return runMbtAsync(model, seed, { steps });
    };

    for (let seed = 2001; seed <= 2080; seed++) {
      const res = await runOne(seed, 60);
      if (!res.ok) {
        const trace = res.steps.map((st) => `${st.index}: ${JSON.stringify(st.action)}`).join("\n");
        expect.fail(`seed ${seed} failed at step ${res.violation?.stepIndex}: ${res.violation?.message}\n${trace}`);
      }
    }

    expect(cov.staleReadAfterNewerReadOk).toBeGreaterThan(0);
    expect(cov.staleReadAfterNewerReadError).toBeGreaterThan(0);
    expect(cov.staleReadAfterNewerRead404).toBeGreaterThan(0);
    expect(cov.staleReadAfterGrantLink).toBeGreaterThan(0);
    expect(cov.staleReadAfterGrantUnavailable).toBeGreaterThan(0);
    expect(cov.duplicateGrantSuppressed).toBeGreaterThan(0);
    expect(cov.currentReadClearedMissingPick).toBeGreaterThan(0);
    expect(cov.staleReadPreservedPick).toBeGreaterThan(0);
  });
});
