// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { applyFilter, extendKept, filterCounts, matchesFilter, matchingKeys } from "./agent-filter";
import { formatSnoozeWakeTime, isSessionSnoozed } from "./session-snooze";
import { snoozePresetUntil, toDateTimeLocalValue } from "./session-snooze-presets";
import type { Session } from "./types";

function makeSession(overrides: Partial<Session> = {}): Session {
  return {
    machine_id: "mac",
    session_id: "s1",
    title: "PR review",
    cwd: "/repo/app",
    status: "done",
    state: "unread",
    updated_at: "2026-12-27T08:00:00Z",
    started_by_persona: true,
    assistant: false,
    pending_interactions: 0,
    ...overrides,
  } as Session;
}

describe("session-snooze helpers", () => {
  it("detects active vs expired snooze deadlines", () => {
    const now = Date.parse("2026-12-27T10:00:00Z");
    expect(isSessionSnoozed(makeSession(), now)).toBe(false);
    expect(isSessionSnoozed(makeSession({ snoozed_until: "2026-12-27T12:00:00Z" }), now)).toBe(true);
    expect(isSessionSnoozed(makeSession({ snoozed_until: "2026-12-27T10:00:00Z" }), now)).toBe(false);
    expect(isSessionSnoozed(makeSession({ snoozed_until: "2026-12-27T09:59:59Z" }), now)).toBe(false);
  });

  it("computes quick presets strictly in the future", () => {
    const morning = new Date(2026, 11, 27, 10, 30, 0, 0);
    expect(Date.parse(snoozePresetUntil("2h", morning))).toBe(morning.getTime() + 2 * 3600 * 1000);
    const tonight = new Date(snoozePresetUntil("tonight", morning));
    expect(tonight.getHours()).toBe(20);
    expect(tonight.getDate()).toBe(27);
    const tomorrow = new Date(snoozePresetUntil("tomorrow_morning", morning));
    expect(tomorrow.getHours()).toBe(9);
    expect(tomorrow.getDate()).toBe(28);

    // Late evening falls forward by 2h instead of targeting past 20:00.
    const late = new Date(2026, 11, 27, 21, 0, 0, 0);
    expect(Date.parse(snoozePresetUntil("tonight", late))).toBe(late.getTime() + 2 * 3600 * 1000);
  });

  it("formats wake times and datetime-local values", () => {
    const now = new Date(2026, 11, 27, 10, 0, 0, 0);
    const laterToday = new Date(2026, 11, 27, 14, 30, 0, 0);
    expect(formatSnoozeWakeTime(laterToday.toISOString(), now, "en-US")).not.toBe("");
    expect(toDateTimeLocalValue(laterToday)).toBe("2026-12-27T14:30");
  });

  it("excludes actively snoozed sessions from sidebar unread/needs counts and filters", () => {
    const future = new Date(Date.now() + 2 * 3600 * 1000).toISOString();
    const snoozedUnread = makeSession({ session_id: "sn1", state: "unread", snoozed_until: future });
    const activeUnread = makeSession({ session_id: "ac1", state: "unread" });
    const mutes = { spaces: [], sessions: [] };

    const counts = filterCounts([snoozedUnread, activeUnread], mutes);
    expect(counts.unread).toBe(1);
    expect(matchesFilter(snoozedUnread, "unread", mutes)).toBe(false);
    expect(matchesFilter(activeUnread, "unread", mutes)).toBe(true);
    expect(matchesFilter(snoozedUnread, "all", mutes)).toBe(true);
  });

  it("never seeds snoozed sessions into kept on filter selection or reload restore across state filters", () => {
    const now = Date.parse("2026-12-27T10:00:00Z");
    const future = "2026-12-27T12:00:00Z";
    const mutes = { spaces: [], sessions: [] };
    const rows = [
      makeSession({ session_id: "u-active", state: "unread" }),
      makeSession({ session_id: "u-snoozed", state: "unread", snoozed_until: future }),
      makeSession({ session_id: "n-active", state: "needs_you", view: { phase: "needs_you", counted: true, rank: 1 } }),
      makeSession({ session_id: "n-snoozed", state: "needs_you", view: { phase: "needs_you", counted: true, rank: 1 }, snoozed_until: future }),
      makeSession({ session_id: "w-active", state: "working", status: "working" }),
      makeSession({ session_id: "w-snoozed", state: "working", status: "working", snoozed_until: future }),
      makeSession({ session_id: "bg-active", state: "working", status: "working", background_waiting: true }),
      makeSession({ session_id: "bg-snoozed", state: "working", status: "working", background_waiting: true, snoozed_until: future }),
    ];

    for (const [filter, want] of [
      ["unread", ["u-active"]],
      ["needs", ["n-active"]],
      ["working", ["w-active"]],
      ["bg_waiting", ["bg-active"]],
    ] as const) {
      const seeded = matchingKeys(rows, filter, mutes, false, now);
      expect([...seeded]).toEqual(want.map((id) => `mac/${id}`));
      expect(applyFilter(rows, filter, mutes, seeded, false, now).map((s) => s.session_id)).toEqual(want);
    }
  });

  it("removes a kept session from active state filters as soon as it becomes snoozed and prunes it on extendKept", () => {
    const now = Date.parse("2026-12-27T10:00:00Z");
    const future = "2026-12-27T12:00:00Z";
    const mutes = { spaces: [], sessions: [] };

    // User opens the Unread filter: both u1 and u2 are seeded into kept.
    const before = [
      makeSession({ session_id: "u1", state: "unread" }),
      makeSession({ session_id: "u2", state: "unread" }),
    ];
    const kept = matchingKeys(before, "unread", mutes, false, now);
    expect([...kept]).toEqual(["mac/u1", "mac/u2"]);

    // u1 becomes snoozed while u2 becomes idle (already opened/seen) and u3 arrives unread.
    const after = [
      makeSession({ session_id: "u1", state: "unread", snoozed_until: future }),
      makeSession({ session_id: "u2", state: "idle" }),
      makeSession({ session_id: "u3", state: "unread" }),
    ];

    // Even before kept is updated, applyFilter suppresses u1 immediately while retaining seen u2.
    expect(applyFilter(after, "unread", mutes, kept, false, now).map((s) => s.session_id)).toEqual(["u2", "u3"]);

    // extendKept prunes newly snoozed keys and admits newly matching u3 without re-adding u1.
    const matchingAfter = matchingKeys(after, "unread", mutes, false, now);
    const nextKept = extendKept(kept, matchingAfter, new Set(["mac/u1"]));
    expect([...nextKept].sort()).toEqual(["mac/u2", "mac/u3"]);
    expect(applyFilter(after, "unread", mutes, nextKept, false, now).map((s) => s.session_id)).toEqual(["u2", "u3"]);

    // Once snooze expires, u1 matches again naturally.
    const afterExpiry = Date.parse("2026-12-27T12:00:01Z");
    expect([...matchingKeys(after, "unread", mutes, false, afterExpiry)].sort()).toEqual(["mac/u1", "mac/u3"]);
  });
});
