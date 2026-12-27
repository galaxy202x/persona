import { describe, expect, it } from "vitest";
import { CLOCK_SLACK_MS, mergePlacedFailures, placeUndelivered, type OutboxEntry } from "./outbox";
import type { ChatLine } from "./turns";
import type { Item, UndeliveredMessage } from "./types";

const userLine = (id: string, iso: string): ChatLine => ({
  kind: "segment",
  id,
  live: false,
  seg: {
    id,
    steps: [],
    tools: 0,
    thoughts: 0,
    replies: 0,
    folds: [],
    user: { id: `${id}u`, text: id, images: [], contexts: [], ts: iso },
  },
});

// A user echo sent from this tab: tied to its client_msg_id, with or without the server timestamp it carries once the
// transcript catches up (the review case for #43886).
const ownEchoLine = (id: string, cmid: string, iso?: string): ChatLine => ({
  kind: "segment",
  id,
  live: false,
  seg: {
    id,
    steps: [],
    tools: 0,
    thoughts: 0,
    replies: 0,
    folds: [],
    user: { id: `${id}u`, text: id, images: [], contexts: [], client_msg_id: cmid, ...(iso === undefined ? {} : { ts: iso }) },
  },
});

const undelivered = (
  id: string,
  at: string,
  extra: Partial<UndeliveredMessage> = {},
): UndeliveredMessage => ({
  id,
  text: id,
  at,
  state: "failed",
  ...extra,
});

const outboxFailed = (id: string, iso: string): OutboxEntry => ({
  id,
  text: id,
  images: [],
  at: Date.parse(iso),
  state: "failed",
  error: "offline",
});

describe("placeUndelivered (#38509 Web Phase 1)", () => {
  const oldLine = userLine("L_old", "2026-12-24T10:00:00Z");
  const midLine = userLine("L_mid", "2026-12-24T10:10:00Z");
  const newLine = userLine("L_new", "2026-12-24T10:20:00Z");
  const lines = [oldLine, midLine, newLine];

  it("places terminal failed rows before the first newer line with two-minute clock slack", () => {
    const failed = undelivered("f1", "2026-12-24T10:05:00Z");
    const placed = placeUndelivered(lines, [failed]);
    expect([...placed.before.entries()].map(([k, v]) => [k, v.map((m) => m.id)])).toEqual([["L_mid", ["f1"]]]);
    expect(placed.rest).toEqual([]);

    // Within 2 minutes of L_mid (10:10 - 2m = 10:08): does not jump before L_mid, anchors before L_new instead.
    const nearTie = undelivered("f_near", "2026-12-24T10:08:30Z");
    const nearPlaced = placeUndelivered(lines, [nearTie]);
    expect([...nearPlaced.before.entries()].map(([k, v]) => [k, v.map((m) => m.id)])).toEqual([["L_new", ["f_near"]]]);
    expect(nearPlaced.rest).toEqual([]);
  });

  it("keeps active waiting rows anchored at the bottom regardless of timestamp", () => {
    const waiting = [
      undelivered("w_send", "2026-12-24T10:01:00Z", { state: "waiting" }),
      undelivered("w_receipt", "2026-12-24T10:02:00Z", { state: "waiting", reason: "awaiting_receipt" }),
      undelivered("w_queue", "2026-12-24T10:03:00Z", { state: "waiting", queued: true }),
      undelivered("w_bg", "2026-12-24T10:04:00Z", { state: "waiting", blocker: "background_tasks" }),
    ];
    const placed = placeUndelivered(lines, waiting);
    expect(placed.before.size).toBe(0);
    expect(placed.rest.map((m) => m.id)).toEqual(["w_send", "w_receipt", "w_queue", "w_bg"]);
  });

  it("places receipt_expired terminal failures in the timeline alongside ordinary failed entries", () => {
    const expired = undelivered("exp1", "2026-12-24T10:05:00Z", { state: "failed", reason: "receipt_expired" });
    const placed = placeUndelivered(lines, [expired]);
    expect([...placed.before.entries()].map(([k, v]) => [k, v.map((m) => m.id)])).toEqual([["L_mid", ["exp1"]]]);
    expect(placed.rest).toEqual([]);
  });

  it("sorts multiple failures sharing one anchor chronologically with stable input tie-break", () => {
    const fLate = undelivered("f_late", "2026-12-24T10:14:00Z");
    const tieA = undelivered("tie_a", "2026-12-24T10:12:00Z");
    const tieB = undelivered("tie_b", "2026-12-24T10:12:00Z");
    const tieC = undelivered("tie_c", "2026-12-24T10:12:00Z");
    const placed = placeUndelivered(lines, [fLate, tieA, tieB, tieC]);
    expect(placed.before.get("L_new")?.map((m) => m.id)).toEqual(["tie_a", "tie_b", "tie_c", "f_late"]);
    expect(placed.rest).toEqual([]);
  });

  it("keeps failed rows with no newer line, empty history, or invalid timestamps at the bottom", () => {
    const afterAll = undelivered("f_after", "2026-12-24T10:30:00Z");
    const blank = undelivered("f_blank", "");
    const invalid = undelivered("f_bad", "not-a-timestamp");
    const placed = placeUndelivered(lines, [afterAll, blank, invalid]);
    expect(placed.before.size).toBe(0);
    expect(placed.rest.map((m) => m.id)).toEqual(["f_after", "f_blank", "f_bad"]);

    const onEmpty = placeUndelivered([], [undelivered("f1", "2026-12-24T10:05:00Z"), undelivered("w1", "2026-12-24T10:06:00Z", { state: "waiting" })]);
    expect(onEmpty.before.size).toBe(0);
    expect(onEmpty.rest.map((m) => m.id)).toEqual(["f1", "w1"]);
  });

  it("treats sentinel timestamps (Go zero, Unix epoch, Apple zero, far future) as unknown so failures stay visible in rest", () => {
    const sentinels = [
      undelivered("f_go_zero", "0001-01-01T00:00:00Z"),
      undelivered("f_epoch", "1970-01-01T00:00:00Z"),
      undelivered("f_apple_zero", "2001-01-01T00:00:00Z"),
      undelivered("f_far_future", "9999-12-31T23:59:59Z"),
    ];
    const historyFrom = Date.parse("2026-12-24T10:00:00Z");
    // Without historyFrom: must not jump before L_old, must stay in rest.
    const unwindowed = placeUndelivered(lines, sentinels);
    expect(unwindowed.before.size).toBe(0);
    expect(unwindowed.rest.map((m) => m.id)).toEqual(["f_go_zero", "f_epoch", "f_apple_zero", "f_far_future"]);
    // With historyFrom: must not be omitted as older-than-window, must stay in rest.
    const windowed = placeUndelivered(lines, sentinels, historyFrom);
    expect(windowed.before.size).toBe(0);
    expect(windowed.rest.map((m) => m.id)).toEqual(["f_go_zero", "f_epoch", "f_apple_zero", "f_far_future"]);
    // A line carrying a far-future sentinel timestamp must not anchor real failures.
    const futureLine = userLine("L_sentinel", "9999-12-31T23:59:59Z");
    const realFailed = undelivered("f_real", "2026-12-24T10:30:00Z");
    const withSentinelLine = placeUndelivered([...lines, futureLine], [realFailed]);
    expect(withSentinelLine.before.size).toBe(0);
    expect(withSentinelLine.rest.map((m) => m.id)).toEqual(["f_real"]);
  });

  it("anchors a failure before this tab's own echo by its send time, even without a server timestamp", () => {
    const failedAt = Date.parse("2026-12-24T10:05:00Z");
    const failed = undelivered("f1", new Date(failedAt).toISOString());
    const echo = ownEchoLine("L_echo", "cmid-echo");
    const sentAt = (id: string) => (id === "cmid-echo" ? failedAt + 60_000 : undefined);

    // The echo is still only the local send bubble: no server `ts` yet, so server-only anchoring sees no line.
    const placed = placeUndelivered([echo], [failed], undefined, sentAt);
    expect([...placed.before.entries()].map(([k, v]) => [k, v.map((m) => m.id)])).toEqual([["L_echo", ["f1"]]]);
    expect(placed.rest).toEqual([]);
  });

  it("anchors a failure before an own echo sent within a minute using the send time, not server time minus slack", () => {
    const failedAt = Date.parse("2026-12-24T10:05:00Z");
    const sentAtMs = failedAt + 30_000; // the echo leaves this tab 30 seconds after the failure
    const failed = undelivered("f1", new Date(failedAt).toISOString());
    const echo = ownEchoLine("L_echo", "cmid-echo", new Date(sentAtMs).toISOString());
    const sentAt = (id: string) => (id === "cmid-echo" ? sentAtMs : undefined);

    // Server time minus the two-minute clock slack would read 10:03:30, before the 10:05 failure, leaving it in rest.
    const placed = placeUndelivered([echo], [failed], undefined, sentAt);
    expect([...placed.before.entries()].map(([k, v]) => [k, v.map((m) => m.id)])).toEqual([["L_echo", ["f1"]]]);
    expect(placed.rest).toEqual([]);
  });

  it("keeps the two-minute server slack for lines not sent from this tab", () => {
    const failedAt = Date.parse("2026-12-24T10:05:00Z");
    const failed = undelivered("f1", new Date(failedAt).toISOString());
    const remote = userLine("L_remote", new Date(failedAt + 30_000).toISOString());

    // No client_msg_id / sentAt: the line keeps the existing server-time slack semantics (10:05:30 - 2m = 10:03:30).
    const placed = placeUndelivered([remote], [failed], undefined, () => undefined);
    expect(placed.before.size).toBe(0);
    expect(placed.rest.map((m) => m.id)).toEqual(["f1"]);
  });

  it("supports supervision and server background_fold lines as timeline anchors", () => {
    const supervision: ChatLine = {
      kind: "supervision",
      id: "sup1",
      live: false,
      lines: [userLine("child1", "2026-12-24T10:10:00Z")],
    };
    const serverFold: ChatLine = {
      kind: "background_fold",
      id: "fold1",
      item: { id: "fold1", seq: 2, role: "system", kind: "fold", ts: "2026-12-24T10:20:00Z" } as Item,
    };
    const f1 = undelivered("f1", "2026-12-24T10:05:00Z");
    const f2 = undelivered("f2", "2026-12-24T10:15:00Z");
    const placed = placeUndelivered([supervision, serverFold], [f1, f2]);
    expect([...placed.before.entries()].map(([k, v]) => [k, v.map((m) => m.id)])).toEqual([
      ["sup1", ["f1"]],
      ["fold1", ["f2"]],
    ]);
    expect(placed.rest).toEqual([]);
  });

  it("omits failed entries older than historyFrom (with clock slack) until older pages load while keeping waiting and invalid-ts rows", () => {
    const historyFrom = Date.parse("2026-12-24T10:00:00Z");
    const tooOld = undelivered("f_too_old", new Date(historyFrom - CLOCK_SLACK_MS - 1).toISOString());
    const atSlack = undelivered("f_at_slack", new Date(historyFrom - CLOCK_SLACK_MS).toISOString());
    const inWindow = undelivered("f_in_window", "2026-12-24T10:05:00Z");
    const oldWaiting = undelivered("w_old", "2026-12-20T10:00:00Z", { state: "waiting" });
    const invalidTs = undelivered("f_invalid", "not-a-time");

    const scoped = placeUndelivered(lines, [tooOld, atSlack, inWindow, oldWaiting, invalidTs], historyFrom);
    expect([...scoped.before.entries()].map(([k, v]) => [k, v.map((m) => m.id)])).toEqual([
      ["L_mid", ["f_at_slack", "f_in_window"]],
    ]);
    expect(scoped.rest.map((m) => m.id)).toEqual(["w_old", "f_invalid"]);

    // Once all history is loaded (historyFrom undefined), the older failure returns in chronological position.
    const full = placeUndelivered(lines, [tooOld, atSlack, inWindow, oldWaiting, invalidTs], undefined);
    expect([...full.before.entries()].map(([k, v]) => [k, v.map((m) => m.id)])).toEqual([
      ["L_old", ["f_too_old"]],
      ["L_mid", ["f_at_slack", "f_in_window"]],
    ]);
    expect(full.rest.map((m) => m.id)).toEqual(["w_old", "f_invalid"]);
  });

  it("does not apply a far-future or more-than-a-day-ahead historyFrom cutoff, keeping real failures visible", () => {
    const failed = undelivered("f1", "2026-12-24T10:05:00Z");
    const sentinelFrom = Date.parse("9999-12-31T23:59:59Z");
    const fastClockFrom = Date.now() + 2 * 86_400_000;

    for (const historyFrom of [sentinelFrom, fastClockFrom, Number.NaN]) {
      const placed = placeUndelivered(lines, [failed], historyFrom);
      expect([...placed.before.entries()].map(([k, v]) => [k, v.map((m) => m.id)]), `historyFrom=${historyFrom}`)
        .toEqual([["L_mid", ["f1"]]]);
      expect(placed.rest, `historyFrom=${historyFrom}`).toEqual([]);
    }

    // A real past boundary still cuts the window (the existing rule stays intact).
    const oldFailure = undelivered("f_old", "2026-12-20T10:00:00Z");
    const pastFrom = Date.parse("2026-12-24T10:00:00Z");
    const windowed = placeUndelivered(lines, [failed, oldFailure], pastFrom);
    expect([...windowed.before.entries()].map(([k, v]) => [k, v.map((m) => m.id)])).toEqual([["L_mid", ["f1"]]]);
    expect(windowed.rest).toEqual([]);
  });

  it("places every in-window row in exactly one bucket with mixed failed and waiting entries", () => {
    const rows = [
      undelivered("f1", "2026-12-24T10:05:00Z"),
      undelivered("w1", "2026-12-24T10:06:00Z", { state: "waiting" }),
      undelivered("f2", "2026-12-24T10:15:00Z"),
      undelivered("w2", "2026-12-24T10:25:00Z", { state: "waiting" }),
      undelivered("f3", "2026-12-24T10:30:00Z"),
    ];
    const placed = placeUndelivered(lines, rows);
    expect([...placed.before.entries()].map(([k, v]) => [k, v.map((m) => m.id)])).toEqual([
      ["L_mid", ["f1"]],
      ["L_new", ["f2"]],
    ]);
    expect(placed.rest.map((m) => m.id)).toEqual(["w1", "w2", "f3"]);
    const allIds = [...[...placed.before.values()].flat().map((m) => m.id), ...placed.rest.map((m) => m.id)];
    expect(allIds).toHaveLength(rows.length);
    expect(new Set(allIds).size).toBe(rows.length);
  });
});

describe("mergePlacedFailures (#38509 Web Phase 1)", () => {
  it("interleaves local failed outbox and server failed undelivered chronologically with deterministic tie-breaks", () => {
    const outbox = [
      outboxFailed("o1", "2026-12-24T10:02:00Z"),
      outboxFailed("o_tie", "2026-12-24T10:05:00Z"),
      outboxFailed("o3", "2026-12-24T10:07:00Z"),
    ];
    const server = [
      undelivered("u1", "2026-12-24T10:03:00Z"),
      undelivered("u_tie", "2026-12-24T10:05:00Z"),
      undelivered("u3", "2026-12-24T10:06:00Z"),
    ];
    const merged = mergePlacedFailures(outbox, server);
    expect(merged.map((item) => (item.kind === "outbox" ? `outbox:${item.entry.id}` : `undelivered:${item.message.id}`))).toEqual([
      "outbox:o1",
      "undelivered:u1",
      "outbox:o_tie",
      "undelivered:u_tie",
      "undelivered:u3",
      "outbox:o3",
    ]);
  });
});
