import { afterEach, describe, expect, it, vi } from "vitest";
import type { BriefBody, FeedItem, TodayBody } from "./feed";
import {
  agendaRows,
  briefConversations,
  DISMISSED_RECAP_FAILURES_KEY,
  dismissRecapFailure,
  dueOf,
  followRows,
  isActiveRecapFailure,
  latestBrief,
  readDismissedRecapFailures,
  recapDay,
  recapRows,
} from "./morning";
import type { Task } from "./routines";
import type { Todo, TodoStatus } from "./todos";

const now = new Date(2026, 11, 1, 8, 42); // Monday 1 December 2026, 08:42 local
// days 1–9 are December, 20–30 the end of November (the day before "now" is 30 November)
const iso = (d: number, h: number, m = 0) => new Date(2026, d >= 20 ? 10 : 11, d, h, m).toISOString();
const task = (over: Partial<Task>): Task => ({ id: "t", title: "Routine", prompt: "", repeat: "daily", enabled: true, ...over });
const todo = (over: Partial<Todo>): Todo => ({ id: "td", title: "To-do", created_at: iso(1, 0), updated_at: iso(1, 0), ...over }) as Todo;
const brief = (over: Partial<BriefBody>): BriefBody => ({
  title: "Morning", at: iso(1, 9), hours: 12, waiting: [], failed: [], failed_total: 0, done: [], done_total: 0, accept: [], later: [], later_total: 0,
  progress: [], progress_total: 0, setup: [], contributions: [], deferred_supervision: [], ...over,
});

describe("briefConversations", () => {
  it("lists the briefing routines' chats, the one that ran last first, skipping others and repeats", () => {
    const tasks = [
      task({ id: "a", facts: true, run_session_id: "evening", last_run: iso(30, 21) }),
      task({ id: "b", facts: true, run_session_id: "morning", last_run: iso(1, 9) }),
      task({ id: "c", run_session_id: "other", last_run: iso(1, 10) }),
      task({ id: "d", facts: true, session_id: "morning", last_run: iso(1, 8) }),
    ];
    expect(briefConversations(tasks)).toEqual(["morning", "evening"]);
  });
});

describe("latestBrief", () => {
  const item = (at: string, kind: FeedItem["kind"] = "brief"): FeedItem => ({ id: at, conversation: "c", at, kind, body: { ...brief({ title: at }) } });
  it("takes the newest brief of the last day across the feeds", () => {
    const got = latestBrief([[item(iso(30, 9)), item(iso(30, 21))], [item(iso(1, 9)), item(iso(1, 9, 5), "message")]], now.getTime());
    expect(got?.title).toBe(iso(1, 9));
  });
  it("has none when the last one is older than a day", () => {
    expect(latestBrief([[item(iso(29, 9))]], now.getTime())).toBeUndefined();
  });
});

describe("recapRows", () => {
  it("lists the brief's done and failed, newest first", () => {
    const rows = recapRows(brief({
      done: [{ id: "1", title: "Blog moved", at: iso(30, 22, 40) }, { id: "2", title: "Orders fixed", at: iso(30, 18, 5) }],
      failed: [{ kind: "routine", id: "r", title: "Nightly backup", at: iso(1, 3), why: " NAS offline " }],
    }), undefined);
    expect(rows.map((r) => [r.title, r.ok, r.why])).toEqual([["Nightly backup", false, "NAS offline"], ["Blog moved", true, undefined], ["Orders fixed", true, undefined]]);
  });
  it("falls back to the Today card without a brief", () => {
    const today: TodayBody = { date: "2026-12-01", done: [{ id: "1", title: "Notes sorted" }], failed: [{ kind: "task", id: "x", title: "Deploy", at: iso(30, 19) }] };
    expect(recapRows(undefined, today).map((r) => r.title)).toEqual(["Deploy", "Notes sorted"]);
  });
});

describe("recapRows with routines", () => {
  it("keeps a switched-off routine's failure as history, marked stopped, and leaves the others failing", () => {
    const failed = [
      { kind: "routine" as const, id: "morning", title: "Morning briefing", at: iso(1, 7, 30), why: "model unavailable" },
      { kind: "routine" as const, id: "backup", title: "Nightly backup", at: iso(30, 23) },
      { kind: "task" as const, id: "morning", title: "A task sharing the id", at: iso(30, 20) },
    ];
    const rows = recapRows(brief({ failed }), undefined, [task({ id: "morning", enabled: false }), task({ id: "backup", enabled: true })]);
    expect(rows.map((r) => [r.title, r.ok, Boolean(r.stopped)])).toEqual([
      ["Morning briefing", false, true],
      ["Nightly backup", false, false],
      ["A task sharing the id", false, false],
    ]);
  });
  it("marks nothing stopped before the routines are read", () => {
    const rows = recapRows(brief({ failed: [{ kind: "routine", id: "morning", title: "Morning briefing", at: iso(1, 7) }] }), undefined);
    expect(rows[0]?.stopped).toBeUndefined();
    expect(rows[0]?.recovered).toBeUndefined();
  });

  it("converges a routine failure to recovered when the routine later succeeded", () => {
    const failed = [
      { kind: "routine" as const, id: "patrol", title: "Patrol", at: iso(1, 6, 30), why: "503" },
      { kind: "routine" as const, id: "patrol", title: "Patrol", at: iso(1, 7, 0), why: "503" },
      { kind: "routine" as const, id: "legacy", title: "Legacy hub routine", at: iso(1, 7, 0) },
      { kind: "routine" as const, id: "still-bad", title: "Still failing", at: iso(1, 7, 0) },
      { kind: "routine" as const, id: "in-flight", title: "Currently running", at: iso(1, 7, 0) },
      { kind: "routine" as const, id: "older-ok", title: "Succeeded earlier only", at: iso(1, 7, 0) },
      { kind: "routine" as const, id: "same-ts", title: "Same timestamp", at: iso(1, 7, 0) },
      { kind: "routine" as const, id: "off-but-ok", title: "Off after recovery", at: iso(1, 7, 0) },
      { kind: "task" as const, id: "patrol", title: "Task sharing id", at: iso(1, 6, 30) },
    ];
    const routines = [
      task({ id: "patrol", enabled: true, last_status: "ok", last_phase: "succeeded", last_run: iso(1, 7, 30) }),
      task({ id: "legacy", enabled: true, last_status: "ok", last_run: iso(1, 7, 15) }),
      task({ id: "still-bad", enabled: true, last_status: "failed", last_phase: "failed", last_run: iso(1, 8, 0) }),
      task({ id: "in-flight", enabled: true, last_status: "ok", last_phase: "running", last_phase_at: iso(1, 8, 0), last_run: iso(1, 8, 0) }),
      task({ id: "older-ok", enabled: true, last_status: "ok", last_phase: "succeeded", last_run: iso(1, 6, 0) }),
      task({ id: "same-ts", enabled: true, last_status: "ok", last_phase: "succeeded", last_run: iso(1, 7, 0) }),
      task({ id: "off-but-ok", enabled: false, last_status: "ok", last_phase: "succeeded", last_run: iso(1, 8, 0) }),
    ];
    const rows = recapRows(brief({ failed }), undefined, routines);
    const byKey = Object.fromEntries(rows.map((r) => [r.key, r]));
    expect(byKey[`failed:routine:patrol:${iso(1, 6, 30)}`]?.recovered).toBe(true);
    expect(byKey[`failed:routine:patrol:${iso(1, 7, 0)}`]?.recovered).toBe(true);
    expect(byKey[`failed:routine:legacy:${iso(1, 7, 0)}`]?.recovered).toBe(true);
    expect(byKey[`failed:routine:still-bad:${iso(1, 7, 0)}`]?.recovered).toBeUndefined();
    expect(byKey[`failed:routine:in-flight:${iso(1, 7, 0)}`]?.recovered).toBeUndefined();
    expect(byKey[`failed:routine:older-ok:${iso(1, 7, 0)}`]?.recovered).toBeUndefined();
    expect(byKey[`failed:routine:same-ts:${iso(1, 7, 0)}`]?.recovered).toBeUndefined();
    expect(byKey[`failed:routine:off-but-ok:${iso(1, 7, 0)}`]?.stopped).toBe(true);
    expect(byKey[`failed:routine:off-but-ok:${iso(1, 7, 0)}`]?.recovered).toBeUndefined();
    expect(byKey[`failed:task:patrol:${iso(1, 6, 30)}`]?.recovered).toBeUndefined();
    expect(rows.filter(isActiveRecapFailure).map((r) => r.title)).toEqual([
      "Still failing",
      "Currently running",
      "Succeeded earlier only",
      "Same timestamp",
      "Task sharing id",
    ]);
  });

  it("ignores Go zero or invalid timestamps and deduplicates identical failure keys", () => {
    const failed = [
      { kind: "routine" as const, id: "zero", title: "Zero time", at: iso(1, 7, 0) },
      { kind: "routine" as const, id: "zero", title: "Zero time", at: iso(1, 7, 0) },
      { kind: "routine" as const, id: "bad-at", title: "Bad failed time", at: "not-a-date" },
    ];
    const rows = recapRows(brief({ failed }), undefined, [
      task({ id: "zero", enabled: true, last_status: "ok", last_run: "0001-01-01T00:00:00Z" }),
      task({ id: "bad-at", enabled: true, last_status: "ok", last_run: iso(1, 8, 0) }),
    ]);
    expect(rows).toHaveLength(2);
    expect(rows.every(isActiveRecapFailure)).toBe(true);
  });

  it("marks locally dismissed failure keys without suppressing a newer failure of the same routine", () => {
    const oldAt = iso(1, 6, 0);
    const newAt = iso(1, 8, 0);
    const failed = [
      { kind: "routine" as const, id: "patrol", title: "Patrol", at: oldAt },
      { kind: "routine" as const, id: "patrol", title: "Patrol", at: newAt },
      { kind: "task" as const, id: "deploy", title: "Deploy", at: oldAt },
    ];
    const dismissed = new Set([`failed:routine:patrol:${oldAt}`, `failed:task:deploy:${oldAt}`]);
    const rows = recapRows(brief({ failed }), undefined, [], dismissed);
    expect(rows.map((r) => [r.key, Boolean(r.dismissed), isActiveRecapFailure(r)])).toEqual([
      [`failed:routine:patrol:${newAt}`, false, true],
      [`failed:routine:patrol:${oldAt}`, true, false],
      [`failed:task:deploy:${oldAt}`, true, false],
    ]);
  });
});

describe("dismissed recap failure storage", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("persists dismissed keys, prunes entries older than 7 days, caps size, and handles storage failures", () => {
    const bag = new Map<string, string>();
    vi.stubGlobal("localStorage", {
      getItem: (k: string) => bag.get(k) ?? null,
      setItem: (k: string, v: string) => { bag.set(k, v); },
      removeItem: (k: string) => { bag.delete(k); },
    });
    const t0 = now.getTime();
    const expired = t0 - 8 * 86_400_000;
    bag.set(DISMISSED_RECAP_FAILURES_KEY, JSON.stringify({ old: expired, kept: t0 - 1000, bad: "nope" }));
    expect(readDismissedRecapFailures(t0)).toEqual({ kept: t0 - 1000 });

    let state = readDismissedRecapFailures(t0);
    for (let i = 0; i < 120; i++) state = dismissRecapFailure(state, `k${i}`, t0 + i);
    expect(Object.keys(state)).toHaveLength(100);
    expect(state.k119).toBe(t0 + 119);
    expect(state.k0).toBeUndefined();
    expect(readDismissedRecapFailures(t0 + 120)).toEqual(state);

    bag.set(DISMISSED_RECAP_FAILURES_KEY, "{broken");
    expect(readDismissedRecapFailures(t0)).toEqual({});

    vi.stubGlobal("localStorage", {
      getItem: () => { throw new Error("blocked"); },
      setItem: () => { throw new Error("quota"); },
    });
    expect(readDismissedRecapFailures(t0)).toEqual({});
    expect(dismissRecapFailure({}, "k", t0)).toEqual({ k: t0 });
  });
});

describe("recapDay", () => {
  it("tells this morning from last night in local time, around midnight too", () => {
    expect(recapDay(iso(1, 7, 30), now)).toBe("today");
    expect(recapDay(iso(1, 0, 0), now)).toBe("today");
    expect(recapDay(new Date(2026, 10, 30, 23, 59).toISOString(), now)).toBe("yesterday");
    expect(recapDay(iso(30, 18), now)).toBe("yesterday");
    expect(recapDay(iso(29, 18), now)).toBe("earlier");
    expect(recapDay(undefined, now)).toBeUndefined();
    expect(recapDay("not a time", now)).toBeUndefined();
  });
  it("reads an offset timestamp from another zone by the local day", () => {
    const local = new Date(2026, 11, 1, 6, 15);
    const offset = -local.getTimezoneOffset();
    const sign = offset >= 0 ? "+" : "-";
    const pad = (n: number) => String(Math.abs(n)).padStart(2, "0");
    const shifted = new Date(local.getTime() + offset * 60_000).toISOString().slice(0, 19) + `${sign}${pad(Math.trunc(offset / 60))}:${pad(offset % 60)}`;
    expect(recapDay(shifted, now)).toBe("today");
    expect(recapDay(new Date(local.getTime() - 7 * 3_600_000).toISOString(), now)).toBe("yesterday");
  });
});

describe("dueOf", () => {
  it("reads a day and a moment against today", () => {
    expect(dueOf({ due_date: "2026-12-01" }, now)?.due).toBe("today");
    expect(dueOf({ due_date: "2026-11-30" }, now)?.due).toBe("overdue");
    expect(dueOf({ due_at: iso(3, 15) }, now)?.due).toBe("soon");
    expect(dueOf({ due_date: "2026-12-09" }, now)?.due).toBe("later");
    expect(dueOf({}, now)).toBeUndefined();
  });
});

describe("followRows (2026-12-01 feedback: what to follow up this morning, not a backlog)", () => {
  const row = (id: string, status: TodoStatus, over: Partial<Todo> = {}) => ({ todo: todo({ id, title: id, ...over }), status });
  const ids = (r: { rows: { todo: Todo }[] }) => r.rows.map((x) => x.todo.id);

  it("keeps what the owner follows up and what is due soon, the most pressing first", () => {
    const got = followRows([
      row("follow-no-due", "follow_up"),
      row("working-due-today", "working", { due_date: "2026-12-01" }),
      row("waiting-overdue", "waiting", { due_date: "2026-11-28" }),
      row("working-no-due", "working"),
      row("not-started-later", "not_started", { due_date: "2026-12-20" }),
      row("done", "follow_up", { done_at: iso(30, 10), due_date: "2026-12-01" }),
    ], now);
    expect(ids(got)).toEqual(["waiting-overdue", "working-due-today", "follow-no-due"]);
  });

  it("does not let a future wait read as overdue, while keeping the original due day visible", () => {
    const until = new Date(2027, 0, 1, 20).toISOString();
    const got = followRows([
      row("waiting-future", "waiting", { due_date: "2026-11-28", wait: { kind: "date", until, wake_at: until } }),
      row("waiting-external", "waiting", { due_date: "2026-11-28", wait: { kind: "external_event" } }),
    ], now);
    const byId = Object.fromEntries(got.rows.map((r) => [r.todo.id, r]));
    expect(byId["waiting-future"]).toMatchObject({ due: "overdue", waitHeld: true, waitUntil: Date.parse(until) });
    expect(byId["waiting-external"]).toMatchObject({ due: "overdue", waitHeld: true });
    expect(got.moreOverdue).toEqual([]);
  });

  it("still treats an expired wait and a deadline without a wait as overdue", () => {
    const until = new Date(2026, 10, 28, 10).toISOString();
    const got = followRows([
      row("wait-expired", "waiting", { due_date: "2026-11-28", wait: { kind: "date", until, wake_at: until } }),
      row("owner-deadline", "follow_up", { due_date: "2026-11-28", owner_requested: true }),
    ], now);
    const byId = Object.fromEntries(got.rows.map((r) => [r.todo.id, r]));
    expect(byId["wait-expired"]).toMatchObject({ due: "overdue" });
    expect(byId["wait-expired"]).not.toHaveProperty("waitHeld");
    expect(byId["owner-deadline"]).toMatchObject({ due: "overdue" });
    expect(byId["owner-deadline"]).not.toHaveProperty("waitHeld");
  });

  it("counts a to-do overdue for more than a week apart, taking no place, and puts the latest overdue first", () => {
    const got = followRows([
      row("nov-15", "not_started", { due_date: "2026-11-15" }), // 16 days late
      row("nov-17", "not_started", { due_at: new Date(2026, 10, 17, 12).toISOString() }), // 14 days late
      row("nov-24", "not_started", { due_date: "2026-11-24" }), // 7 days late: still this week's
      row("nov-29", "not_started", { due_date: "2026-11-29" }),
      row("nov-30", "not_started", { due_at: iso(30, 18) }),
    ], now);
    expect(ids(got)).toEqual(["nov-30", "nov-29", "nov-24"]);
    expect(got.moreOverdue.map((x) => x.id)).toEqual(["nov-15", "nov-17"]);
  });

  it("gives overdue to-dos at most three of the six places, the rest to today, the next days and what waits", () => {
    const got = followRows([
      ...["11-26", "11-27", "11-28", "11-29", "11-30"].map((d) => row(`late-${d}`, "not_started", { due_date: `2026-${d}` })),
      row("today", "not_started", { due_date: "2026-12-01" }),
      row("in-two-days", "working", { due_date: "2026-12-03" }),
      row("waiting", "waiting"),
      row("handed-back", "follow_up"),
    ], now);
    expect(ids(got)).toEqual(["late-11-30", "late-11-29", "late-11-28", "today", "in-two-days", "waiting"]);
    expect(got.rows.filter((r) => r.due === "overdue")).toHaveLength(3);
    // the two overdue ones without a place go out of sight only into the line that counts and opens them
    expect(got.moreOverdue.map((x) => x.id)).toEqual(["late-11-27", "late-11-26"]);
  });

  it("leaves out a to-do not started without a due day: only one handed back or waiting is followed up without one", () => {
    const got = followRows([row("idea", "not_started"), row("working", "working"), row("waiting", "waiting"), row("handed-back", "follow_up")], now);
    expect(ids(got)).toEqual(["waiting", "handed-back"]);
  });

  it("shows two to-dos of one title both, told apart by their direction or project, else the day they were made", () => {
    const got = followRows([
      row("mail-a", "not_started", { title: "Outlook mail", due_date: "2026-11-30", created_at: iso(28, 9) }),
      row("mail-b", "not_started", { title: "Outlook mail", due_date: "2026-11-29", created_at: iso(27, 9) }),
      row("report-a", "waiting", { title: "Report", effective_direction_name: "Thesis" }),
      row("report-b", "waiting", { title: "Report", project: "lab-notes" }),
      row("alone", "waiting", { title: "Alone", project: "lab-notes" }),
    ], now);
    const by = Object.fromEntries(got.rows.map((r) => [r.todo.id, r]));
    expect(got.rows).toHaveLength(5);
    expect(by["mail-a"].madeOn?.getDate()).toBe(28);
    expect(by["mail-b"].madeOn?.getDate()).toBe(27);
    expect(by["report-a"].hint).toBe("Thesis");
    expect(by["report-b"].hint).toBe("lab-notes");
    expect(by.alone.hint).toBeUndefined();
    expect(by.alone.madeOn).toBeUndefined();
  });
});

describe("agendaRows", () => {
  it("puts today's meetings, due to-dos and routines in time order", () => {
    const today: TodayBody = { date: "2026-12-01", meetings: [{ start: iso(1, 14), end: iso(1, 14, 30), title: "1:1" }, { start: iso(1, 10, 30), end: iso(1, 11, 30), title: "Weekly" }, { start: iso(2, 9), end: iso(2, 10), title: "Tomorrow" }] };
    const todos = [todo({ id: "tls", title: "Renew TLS", due_date: "2026-12-01" }), todo({ id: "later", title: "Later", due_date: "2026-12-05" })];
    const tasks = [
      task({ id: "brief", title: "Morning brief", last_run: iso(1, 9 - 1), last_status: "ok", next_run: iso(2, 9) }),
      task({ id: "review", title: "Evening review", next_run: iso(1, 21, 30) }),
      task({ id: "inbox", title: "Inbox sweep", repeat: "interval", every_minutes: 60, last_run: iso(1, 8), next_run: iso(1, 9) }),
      task({ id: "off", title: "Off one", enabled: false, next_run: iso(1, 12) }),
    ];
    const pending = task({ id: "running", title: "In progress", last_phase_at: iso(1, 8), last_phase: "running" });
    expect(agendaRows(today, [], [pending], now).find((r) => r.kind === "routine")?.phase).toBe("running");
    expect(agendaRows(today, todos, tasks, now).map((r) => r.title)).toEqual(["Renew TLS", "Morning brief", "Weekly", "1:1", "Evening review"]);
    expect(agendaRows(today, todos, [task({ id: "b", title: "B", last_run: iso(1, 3), last_status: "failed" })], now).find((r) => r.kind === "routine")?.ran).toBe("failed");
  });
});
