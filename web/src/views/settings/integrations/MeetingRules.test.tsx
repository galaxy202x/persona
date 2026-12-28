// @vitest-environment jsdom
// The auto-join rules under the Feishu bot's Join online meetings (docs/web/web.md "Auto-join rules"; MeetingRules.tsx,
// meeting-rules.ts): inactive and saying why while joining is off; every rule off by default; a switch sends the whole
// set at once and a refusal puts back what the hub keeps; the title rule asks for a word before it is turned on; the
// exclusions; the meetings the rules booked, each with Skip; hidden on a hub without rules, and a failed read offers a
// retry, never an empty list.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import { ApiError } from "../../../lib/api";
import type { MeetingBooking, MeetingRuleSet } from "../../../lib/meetings-wire";
import type { ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope, type UIPlacementVisibility } from "../../../lib/ui-placements-wire";
import { MEETING_AUTO_JOIN, MEETING_AUTO_JOIN_REGION } from "./meeting-auto-join-placements";
import { keywordsProblem, parseKeywords, ruleMatches, withRule } from "./meeting-rules";
import { acceptCandidate } from "../../../test/ime";

type Route = (body: Record<string, unknown> | undefined) => unknown;
const hub = vi.hoisted(() => ({ routes: new Map<string, Route>(), calls: [] as Array<{ method: string; path: string; body?: Record<string, unknown> }> }));
const toasts = vi.hoisted(() => [] as string[]);

/** The bot's assistant, as the settings page hands it over: every request goes through it. */
async function call(method: string, path: string, json?: unknown) {
  const body = json as Record<string, unknown> | undefined;
  hub.calls.push({ method, path, body });
  const route = hub.routes.get(`${method} ${path}`);
  if (!route) throw new Error(`no route ${method} ${path}`);
  const out = await route(body);
  if (out instanceof Error) throw out;
  return out;
}
const client = {
  managerId: "builtin", key: "test",
  read: (path: string) => call("GET", path),
  request: (path: string, mutation?: { method: string; json?: unknown }) => call(mutation?.method ?? "GET", path, mutation?.json),
} as unknown as ScopedAssistantClient;
/** The owner's layout as the hub serves it: the rules' placement shown (pinned) or hidden, or none read yet. */
const layout = vi.hoisted(() => ({ placements: undefined as unknown }));
function placements(visibility: UIPlacementVisibility | null): PublicPlacements | undefined {
  if (visibility === null) return undefined;
  return {
    layout: { owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") }, revision: uIPlacementRevision("one"), baseline: [], overrides: [] },
    recommendation: { digest: "test", baseline: [] },
    effective: [{ scope: uIPlacementScope("web:regular"), region_id: uIPlacementRegionID(MEETING_AUTO_JOIN_REGION),
      entries: [{ id: uIPlacementID(MEETING_AUTO_JOIN), visibility, binding: { hosts: ["web"] } }] }],
  };
}
vi.mock("../../../lib/ui-placements-client", async (orig) => ({
  ...(await orig<typeof import("../../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => layout.placements,
}));
vi.mock("../../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../../ui/atoms")>()), toast: (text: string) => void toasts.push(text) }));

const { MeetingRules } = await import("./MeetingRules");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = (hours: number) => new Date(Date.now() + hours * 3_600_000).toISOString();
const OFF: MeetingRuleSet = { provider: "feishu" as never, rules: [{ kind: "organizer" }, { kind: "title" }, { kind: "accepted" }] };
const match = (id: string, title: string, hours: number, rule: MeetingBooking["rule"] = "organizer"): MeetingBooking => ({
  id: id as never, provider: "feishu" as never, repeat: "once", source: "rule", rule, title, created_at: at(-1),
  next: { event_id: `${id}-ev` as never, start: at(hours), end: at(hours + 1) },
});
const OWNERS: MeetingBooking = { id: "own" as never, provider: "feishu" as never, repeat: "once", source: "owner", title: "Mine", created_at: at(-1), next: { start: at(3) } };

let host: HTMLDivElement;
let root: Root;
const q = <T extends Element = HTMLElement>(sel: string) => document.querySelector(sel) as T | null;
const flush = () => act(async () => {});
const sw = (label: string) => q<HTMLButtonElement>(`[role="switch"][aria-label="${label}"]`);
const button = (text: string) => [...document.querySelectorAll("button")].find((b) => b.textContent === text) as HTMLButtonElement | undefined;
const answer = (route: string, out: unknown | Route) => hub.routes.set(route, typeof out === "function" ? (out as Route) : () => out);
const puts = () => hub.calls.filter((c) => c.method === "PUT");
/** The field its <label> names. */
const field = (label: string) => {
  const l = [...document.querySelectorAll("label")].find((x) => x.textContent === label)!;
  return document.getElementById(l.htmlFor) as HTMLInputElement;
};

async function show(joinOn = true) {
  await act(async () => root.render(<MeetingRules client={client} joinOn={joinOn} />));
  await flush();
}

function typeInto(input: HTMLInputElement, value: string) {
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  set.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
}

beforeEach(() => {
  layout.placements = placements("pinned"); // the owner turned the rules on in Settings › Labs
  hub.routes.clear();
  hub.calls.length = 0;
  toasts.length = 0;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  answer("GET /meetings/rules", { sets: [OFF] });
  answer("GET /meetings/bookings", { bookings: [] });
  answer("GET /meetings/upcoming?days=1", { providers: [{ provider: "feishu", calendar: "ready" }], events: [], until: at(24) });
  answer("PUT /meetings/rules", (body: Record<string, unknown> | undefined) => body);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("auto-join rules", () => {
  it("shows nothing and asks the hub nothing while the placement is hidden, and everything once it is on", async () => {
    for (const hidden of [null, "hidden"] as const) {
      layout.placements = placements(hidden);
      await show();
      expect(host.textContent).toBe("");
      expect(q("[data-meeting-rules]")).toBeNull();
      expect(hub.calls).toEqual([]);
      await show(false);
      expect(host.textContent).toBe("");
    }
    layout.placements = placements("pinned");
    await show();
    expect(sw(t("settings-feishubot.rules_organizer"))).not.toBeNull();
    expect(host.textContent).toContain(t("settings-feishubot.rules_intro"));
    expect(hub.calls.map((c) => `${c.method} ${c.path}`)).toContain("GET /meetings/rules");
  });

  it("lists the rules' meetings with Skip only under the placement", async () => {
    answer("GET /meetings/rules", { sets: [withRule(OFF, "organizer", { on: true })] });
    answer("GET /meetings/bookings", { bookings: [match("b1", "Planning", 2)] });
    await show();
    expect(button(t("settings-feishubot.rules_skip"))).toBeDefined();
    layout.placements = placements("hidden");
    await show();
    expect(button(t("settings-feishubot.rules_skip"))).toBeUndefined();
    expect(host.textContent).not.toContain("Planning");
  });

  it("is inactive and says why while Join online meetings is off, asking the hub nothing", async () => {
    await show(false);
    expect(host.textContent).toContain(t("settings-feishubot.rules_needs_join"));
    expect(q('[role="switch"]')).toBeNull();
    expect(hub.calls).toEqual([]);
  });

  it("shows every rule off by default, private and unanswered meetings skipped, and no meetings list", async () => {
    await show();
    for (const key of ["rules_organizer", "rules_title", "rules_accepted"]) {
      expect(sw(t(`settings-feishubot.${key}`))?.getAttribute("aria-checked")).toBe("false");
    }
    expect(sw(t("settings-feishubot.rules_skip_private"))?.getAttribute("aria-checked")).toBe("true");
    expect(sw(t("settings-feishubot.rules_skip_unanswered"))?.getAttribute("aria-checked")).toBe("true");
    expect(host.textContent).toContain(t("settings-feishubot.rules_declined"));
    expect(q("[data-rules-matches]")).toBeNull();
    expect(hub.calls.some((c) => c.path.startsWith("/meetings/upcoming"))).toBe(false); // no rule on: the calendar is not read
  });

  it("turns a rule on at once, sending the whole set", async () => {
    await show();
    await act(async () => sw(t("settings-feishubot.rules_organizer"))!.click());
    await flush();
    expect(puts()).toHaveLength(1);
    expect(puts()[0].body).toEqual({ ...OFF, rules: [{ kind: "organizer", on: true }, { kind: "title" }, { kind: "accepted" }] });
    expect(sw(t("settings-feishubot.rules_organizer"))?.getAttribute("aria-checked")).toBe("true");
    expect(q("[data-rules-matches]")?.textContent).toContain(t("settings-feishubot.rules_no_matches"));
  });

  it("puts back what the hub keeps when it refuses a change, and says so", async () => {
    let release!: () => void;
    answer("PUT /meetings/rules", () => new Promise((resolve) => {
      release = () => resolve(new ApiError(503, "The meetings cannot be kept now.", { error: "The meetings cannot be kept now.", code: "unavailable" }));
    }));
    await show();
    await act(async () => sw(t("settings-feishubot.rules_accepted"))!.click());
    expect(sw(t("settings-feishubot.rules_accepted"))?.getAttribute("aria-checked")).toBe("true"); // shown at once
    await act(async () => release());
    await flush();
    expect(sw(t("settings-feishubot.rules_accepted"))?.getAttribute("aria-checked")).toBe("false");
    expect(toasts.join(" ")).toContain("The meetings cannot be kept now");
  });

  it("asks for a word before the title rule is turned on, then sends it with the words", async () => {
    await show();
    await act(async () => sw(t("settings-feishubot.rules_title"))!.click());
    expect(puts()).toHaveLength(0);
    expect(host.textContent).toContain(t("settings-feishubot.rules_keywords_needed"));
    const input = field(t("settings-feishubot.rules_keywords"));
    const save = () => [...input.closest("[data-row]")!.querySelectorAll("button")].find((b) => b.textContent === t("settings-feishubot.rules_save"))!;
    expect(save().disabled).toBe(true);
    await act(async () => typeInto(input, "Review, weekly  sync, review"));
    await act(async () => save().click());
    await flush();
    expect(puts()).toHaveLength(1);
    expect(puts()[0].body?.rules).toEqual([{ kind: "organizer" }, { kind: "title", on: true, keywords: ["Review", "weekly sync"] }, { kind: "accepted" }]);
    expect(sw(t("settings-feishubot.rules_title"))?.getAttribute("aria-checked")).toBe("true");
  });

  it("saves keywords on Enter, but not on the Enter that accepts an input method's candidate", async () => {
    answer("GET /meetings/rules", { sets: [withRule(OFF, "title", { on: true, keywords: ["Review"] })] });
    await show();
    const input = field(t("settings-feishubot.rules_keywords"));
    await act(async () => typeInto(input, "Review, 周会"));
    await acceptCandidate(input);
    expect(puts()).toEqual([]);
    await act(async () => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    expect(puts()).toHaveLength(1);
  });

  it("refuses a keyword list the hub would refuse before sending it", async () => {
    await show();
    const input = field(t("settings-feishubot.rules_exclude"));
    await act(async () => typeInto(input, "x".repeat(41)));
    expect(host.textContent).toContain(t("settings-feishubot.rules_keywords_over_length"));
    const save = [...input.closest("[data-row]")!.querySelectorAll("button")].find((b) => b.textContent === t("settings-feishubot.rules_save"))!;
    expect(save.disabled).toBe(true);
    await act(async () => typeInto(input, "1:1, Interview"));
    await act(async () => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await flush();
    expect(puts()[0].body?.exclude_keywords).toEqual(["1:1", "Interview"]);
  });

  it("lets private and unanswered meetings in when the owner turns their skip off", async () => {
    await show();
    await act(async () => sw(t("settings-feishubot.rules_skip_private"))!.click());
    await flush();
    expect(puts()[0].body?.include_private).toBe(true);
    await act(async () => sw(t("settings-feishubot.rules_skip_unanswered"))!.click());
    await flush();
    expect(puts()[1].body).toMatchObject({ include_private: true, include_unanswered: true });
  });

  it("lists the meetings the rules booked with why, and skips one at once", async () => {
    answer("GET /meetings/rules", { sets: [withRule(OFF, "organizer", { on: true })] });
    answer("GET /meetings/bookings", { bookings: [match("b1", "Planning", 2), OWNERS, match("b2", "Budget review", 26, "title")] });
    let skipped = "";
    answer("POST /meetings/bookings/b1/skip", () => {
      skipped = "b1";
      return { ...match("b1", "Planning", 2), next: undefined };
    });
    await show();
    const list = q("[data-rules-matches]")!;
    expect(list.textContent).toContain("Planning");
    expect(list.textContent).toContain(t("settings-feishubot.rules_match_organizer"));
    expect(list.textContent).toContain(t("settings-feishubot.rules_match_title"));
    expect(list.textContent).not.toContain("Mine"); // the owner's own booking is not a rule's
    const row = [...list.querySelectorAll("[data-row]")].find((r) => r.textContent?.includes("Planning"))!;
    await act(async () => (row.querySelector("button") as HTMLButtonElement).click());
    expect(q("[data-rules-matches]")!.textContent).not.toContain("Planning");
    await flush();
    expect(skipped).toBe("b1");
  });

  it("brings a skipped meeting back when the hub refuses the skip", async () => {
    answer("GET /meetings/rules", { sets: [withRule(OFF, "organizer", { on: true })] });
    answer("GET /meetings/bookings", { bookings: [match("b1", "Planning", 2)] });
    answer("POST /meetings/bookings/b1/skip", () => new ApiError(503, "Try again later.", { error: "Try again later.", code: "unavailable" }));
    await show();
    await act(async () => button(t("settings-feishubot.rules_skip"))!.click());
    await flush();
    expect(toasts.join(" ")).toContain("Try again later");
    expect(q("[data-rules-matches]")!.textContent).toContain("Planning");
  });

  it("says when the calendar cannot be read for the rules", async () => {
    answer("GET /meetings/rules", { sets: [withRule(OFF, "organizer", { on: true })] });
    answer("GET /meetings/upcoming?days=1", { providers: [{ provider: "feishu", calendar: "needs_grant" }], events: [], until: at(24) });
    await show();
    expect(q("[data-rules-matches]")!.textContent).toContain(t("settings-feishubot.rules_calendar_needed"));
  });

  it("shows nothing on a hub without rules, and a retry when the read failed", async () => {
    answer("GET /meetings/rules", () => new ApiError(404, "404 page not found", {}));
    await show();
    expect(host.textContent).toBe("");
    act(() => root.unmount());
    root = createRoot(host);
    answer("GET /meetings/rules", () => new ApiError(503, "unavailable", { error: "unavailable", code: "unavailable" }));
    await show();
    expect(host.textContent).toContain(t("settings-feishubot.rules_failed"));
    answer("GET /meetings/rules", { sets: [OFF] });
    await act(async () => button(t("settings-feishubot.rules_retry"))!.click());
    await flush();
    expect(sw(t("settings-feishubot.rules_organizer"))).not.toBeNull();
  });
});

describe("auto-join rules: the details", () => {
  it("asks whether the calendar can be read once the first rule is turned on here", async () => {
    answer("GET /meetings/upcoming?days=1", { providers: [{ provider: "feishu", calendar: "needs_grant" }], events: [], until: at(24) });
    await show();
    expect(hub.calls.some((c) => c.path.startsWith("/meetings/upcoming"))).toBe(false);
    await act(async () => sw(t("settings-feishubot.rules_organizer"))!.click());
    await flush();
    await flush();
    expect(hub.calls.filter((c) => c.path.startsWith("/meetings/upcoming"))).toHaveLength(1);
    expect(q("[data-rules-matches]")!.textContent).toContain(t("settings-feishubot.rules_calendar_needed"));
  });

  it("says when this server cannot read the calendar at all, apart from asking to allow it", async () => {
    answer("GET /meetings/rules", { sets: [withRule(OFF, "organizer", { on: true })] });
    answer("GET /meetings/upcoming?days=1", { providers: [{ provider: "feishu", calendar: "unavailable" }], events: [], until: at(24) });
    await show();
    const list = q("[data-rules-matches]")!.textContent;
    expect(list).toContain(t("settings-feishubot.rules_calendar_unavailable"));
    expect(list).not.toContain(t("settings-feishubot.rules_calendar_needed"));
  });

  it("sends nothing when the title rule is turned on and off again before it had a word", async () => {
    await show();
    await act(async () => sw(t("settings-feishubot.rules_title"))!.click());
    await act(async () => sw(t("settings-feishubot.rules_title"))!.click());
    await flush();
    expect(puts()).toHaveLength(0);
    expect(sw(t("settings-feishubot.rules_title"))?.getAttribute("aria-checked")).toBe("false");
  });

  it("holds Skip while a change is being saved", async () => {
    answer("GET /meetings/rules", { sets: [withRule(OFF, "organizer", { on: true })] });
    answer("GET /meetings/bookings", { bookings: [match("b1", "Planning", 2)] });
    let release!: () => void;
    answer("PUT /meetings/rules", (body: Record<string, unknown> | undefined) => new Promise((resolve) => { release = () => resolve(body); }));
    await show();
    expect(button(t("settings-feishubot.rules_skip"))!.disabled).toBe(false);
    await act(async () => sw(t("settings-feishubot.rules_accepted"))!.click());
    expect(button(t("settings-feishubot.rules_skip"))!.disabled).toBe(true);
    await act(async () => release());
    await flush();
    expect(button(t("settings-feishubot.rules_skip"))!.disabled).toBe(false);
  });
});

describe("meeting-rules helpers", () => {
  it("reads keywords split by any script's commas, without repeats", () => {
    expect(parseKeywords(" Review，周会、 review ;; weekly   sync ")).toEqual(["Review", "周会", "weekly sync"]);
    expect(parseKeywords("")).toEqual([]);
    expect(keywordsProblem(Array.from({ length: 21 }, (_, i) => `w${i}`))).toBe("count");
    expect(keywordsProblem(["x".repeat(41)])).toBe("length");
    expect(keywordsProblem(["ok"])).toBe("");
  });

  it("keeps every known rule once, in order", () => {
    const set = withRule({ provider: "feishu" as never, rules: [{ kind: "accepted", on: true }] }, "title", { on: true, keywords: ["x"] });
    expect(set.rules).toEqual([{ kind: "organizer" }, { kind: "title", on: true, keywords: ["x"] }, { kind: "accepted", on: true }]);
  });

  it("lists only the rules' bookings with a meeting", () => {
    const withoutNext = { ...match("b3", "Gone", 1), next: undefined };
    expect(ruleMatches([match("b1", "A", 1), OWNERS, withoutNext]).map((b) => b.id)).toEqual(["b1"]);
  });
});

describe("auto-join rules concurrency and cross-assistant fencing", () => {
  const makeClient = (managerId: string, onCall: (method: string, path: string, json?: unknown) => Promise<unknown>) =>
    ({
      managerId,
      key: `client:${managerId}`,
      read: (path: string) => onCall("GET", path),
      request: (path: string, mutation?: { method: string; json?: unknown }) => onCall(mutation?.method ?? "GET", path, mutation?.json),
    }) as unknown as ScopedAssistantClient;

  it("drops stale readRules, saveRules, and skipMatch settlements after switching assistants and prevents stale visibilitychange reads from reverting a save", async () => {
    type Deferred = { resolve: (v: unknown) => void; reject: (e: unknown) => void };
    const defer = (): [Promise<unknown>, Deferred] => {
      let resolve!: (v: unknown) => void;
      let reject!: (e: unknown) => void;
      const p = new Promise((res, rej) => { resolve = res; reject = rej; });
      return [p, { resolve, reject }];
    };

    const [saveAPromise, saveADef] = defer();
    const [visReadPromise, visReadDef] = defer();
    let clientBReads = 0;
    let clientBPuts = 0;

    const clientA = makeClient("assistant-a", async (method, path, body) => {
      if (method === "GET" && path === "/meetings/rules") return { sets: [withRule(OFF, "organizer", { on: true })] };
      if (method === "GET" && path === "/meetings/bookings") return { bookings: [match("a-book", "Alpha Standup", 2)] };
      if (method === "GET" && path.startsWith("/meetings/upcoming")) return { providers: [{ provider: "feishu", calendar: "ready" }], events: [], until: at(24) };
      if (method === "PUT" && path === "/meetings/rules") {
        void body;
        return saveAPromise;
      }
      return {};
    });

    const clientB = makeClient("assistant-b", async (method, path, body) => {
      if (method === "GET" && path === "/meetings/rules") {
        clientBReads++;
        if (clientBReads === 1) return { sets: [OFF] };
        return visReadPromise;
      }
      if (method === "GET" && path === "/meetings/bookings") return { bookings: [] };
      if (method === "GET" && path.startsWith("/meetings/upcoming")) return { providers: [{ provider: "feishu", calendar: "ready" }], events: [], until: at(24) };
      if (method === "PUT" && path === "/meetings/rules") {
        clientBPuts++;
        return body;
      }
      return {};
    });

    await act(async () => root.render(<MeetingRules client={clientA} joinOn />));
    await flush();
    expect(sw(t("settings-feishubot.rules_organizer"))?.getAttribute("aria-checked")).toBe("true");
    expect(host.textContent).toContain("Alpha Standup");

    // Start saving on Assistant A, then switch to Assistant B before Assistant A's PUT settles.
    await act(async () => sw(t("settings-feishubot.rules_accepted"))!.click());
    await act(async () => root.render(<MeetingRules client={clientB} joinOn />));
    await flush();
    expect(sw(t("settings-feishubot.rules_organizer"))?.getAttribute("aria-checked")).toBe("false");
    expect(host.textContent).not.toContain("Alpha Standup");

    // Assistant A's save fails late: must NOT overwrite Assistant B's rules or toast on Assistant B.
    toasts.length = 0;
    await act(async () => saveADef.reject(new ApiError(503, "assistant-a-boom", { error: "assistant-a-boom" })));
    await flush();
    expect(sw(t("settings-feishubot.rules_organizer"))?.getAttribute("aria-checked")).toBe("false");
    expect(toasts).toEqual([]);

    // Trigger a quiet visibilitychange read on Assistant B, then toggle organizer ON (saving) before that read settles.
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
    await act(async () => { document.dispatchEvent(new Event("visibilitychange")); });
    await flush();
    expect(clientBReads).toBe(2);

    // Double-click organizer switch synchronously: must issue only 1 PUT.
    const orgSwitch = sw(t("settings-feishubot.rules_organizer"))!;
    await act(async () => {
      orgSwitch.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
      orgSwitch.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    });
    await flush();
    expect(clientBPuts).toBe(1);
    expect(sw(t("settings-feishubot.rules_organizer"))?.getAttribute("aria-checked")).toBe("true");

    // Stale pre-save visibilitychange read resolves with OFF: must NOT revert Assistant B's saved organizer=true!
    await act(async () => visReadDef.resolve({ sets: [OFF] }));
    await flush();
    expect(sw(t("settings-feishubot.rules_organizer"))?.getAttribute("aria-checked")).toBe("true");
  });

  it("preserves cross-assistant, sequence, and duplicate-submit invariants across seeded interleavings", async () => {
    const mulberry32 = (seed: number) => {
      let state = seed >>> 0;
      return () => {
        state = (state + 0x6d2b79f5) >>> 0;
        let value = state;
        value = Math.imul(value ^ (value >>> 15), value | 1);
        value ^= value + Math.imul(value ^ (value >>> 7), value | 61);
        return ((value ^ (value >>> 14)) >>> 0) / 4294967296;
      };
    };

    const hits = {
      assistantSwitchWhilePending: 0,
      abaSwitch: 0,
      staleReadDropped: 0,
      staleSaveDropped: 0,
      staleSkipDropped: 0,
      duplicateSaveBlocked: 0,
      duplicateSkipBlocked: 0,
      staleVisibilityReadDroppedAfterSave: 0,
    };

    const assistantIds = ["asst-a", "asst-b", "asst-c"] as const;

    for (let seed = 1; seed <= 16; seed++) {
      const rng = mulberry32(seed * 2654435761);
      toasts.length = 0;

      type ReqKind = "rules" | "bookings" | "save" | "skip";
      interface PendingReq {
        id: number;
        kind: ReqKind;
        assistantId: string;
        epoch: number;
        seq: number;
        bookingId?: string;
        body?: MeetingRuleSet;
        resolve: (v: unknown) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingReq[] = [];
      let nextId = 1;
      let currentAsst: string = assistantIds[seed % assistantIds.length]!;
      let prevAsst = "";
      let currentEpoch = 1;
      let readSeqInEpoch = 0;
      let saveCountInEpoch = 0;
      let skipCountInEpoch = 0;
      let currentSaveInFlight: PendingReq | null = null;
      const serverRules = new Map<string, MeetingRuleSet>(
        assistantIds.map((id) => [id, withRule(OFF, "organizer", { on: id === "asst-a" })]),
      );

      const clients = new Map(
        assistantIds.map((asstId) => [
          asstId,
          makeClient(asstId, (method, path, body) => {
            if (method === "GET" && path.startsWith("/meetings/upcoming")) {
              return Promise.resolve({ providers: [{ provider: "feishu", calendar: "ready" }], events: [], until: at(24) });
            }
            return new Promise((resolve, reject) => {
              let kind: ReqKind = "rules";
              let seq = 0;
              let bookingId: string | undefined;
              if (method === "GET" && path === "/meetings/rules") {
                kind = "rules";
                seq = asstId === currentAsst ? ++readSeqInEpoch : 99;
              } else if (method === "GET" && path === "/meetings/bookings") {
                kind = "bookings";
                seq = asstId === currentAsst ? readSeqInEpoch : 99;
              } else if (method === "PUT" && path === "/meetings/rules") {
                kind = "save";
                if (asstId === currentAsst) saveCountInEpoch++;
              } else if (method === "POST" && path.includes("/skip")) {
                kind = "skip";
                bookingId = path.split("/")[3];
                if (asstId === currentAsst) skipCountInEpoch++;
              }
              pending.push({
                id: nextId++,
                kind,
                assistantId: asstId,
                epoch: currentEpoch,
                seq,
                bookingId,
                body: body as MeetingRuleSet | undefined,
                resolve,
                reject,
              });
            });
          }),
        ]),
      );

      const assertNoForeignMeeting = (label: string) => {
        const text = host.textContent ?? "";
        for (const other of assistantIds) {
          if (other !== currentAsst) {
            expect(text, `seed=${seed} ${label}: foreign meeting from ${other} shown on ${currentAsst}`).not.toContain(`Meeting-${other}`);
          }
        }
      };

      const settleReq = async (idx: number, fail: boolean) => {
        const [req] = pending.splice(idx, 1);
        if (!req) return;
        const stale = req.epoch !== currentEpoch;
        const toastsBefore = toasts.length;
        if (stale && (req.kind === "rules" || req.kind === "bookings")) hits.staleReadDropped++;
        if (stale && req.kind === "save") hits.staleSaveDropped++;
        if (stale && req.kind === "skip") hits.staleSkipDropped++;
        if (!stale && req.kind === "rules" && req.seq < readSeqInEpoch) hits.staleVisibilityReadDroppedAfterSave++;

        await act(async () => {
          if (fail) {
            req.reject(new ApiError(503, `err-${req.assistantId}`, { error: `err-${req.assistantId}` }));
          } else if (req.kind === "rules") {
            req.resolve({ sets: [serverRules.get(req.assistantId)!] });
          } else if (req.kind === "bookings") {
            req.resolve({ bookings: [match(`bk-${req.assistantId}`, `Meeting-${req.assistantId}`, 2)] });
          } else if (req.kind === "save") {
            if (req.body) serverRules.set(req.assistantId, req.body);
            req.resolve(req.body ?? serverRules.get(req.assistantId)!);
          } else if (req.kind === "skip") {
            req.resolve({ ...match(req.bookingId ?? "bk", `Meeting-${req.assistantId}`, 2), next: undefined });
          }
        });
        await flush();

        if (req === currentSaveInFlight) currentSaveInFlight = null;
        if (stale && (req.kind === "save" || req.kind === "skip")) {
          expect(toasts.length, `seed=${seed}: stale ${req.kind} emitted toast`).toBe(toastsBefore);
        }
        assertNoForeignMeeting(`settle-${req.kind}-${req.id}`);
      };

      const ensureLoaded = async () => {
        for (const kind of ["rules", "bookings"] as const) {
          const idx = pending.findIndex((r) => r.epoch === currentEpoch && r.kind === kind);
          if (idx >= 0) await settleReq(idx, false);
        }
      };

      await act(async () => root.render(<MeetingRules client={clients.get(currentAsst)!} joinOn />));
      await flush();
      await ensureLoaded();

      for (let step = 0; step < 12; step++) {
        const roll = rng();
        if (roll < 0.25) {
          // Trigger visibilitychange read + save race
          await ensureLoaded();
          if (!currentSaveInFlight) {
            Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
            await act(async () => { document.dispatchEvent(new Event("visibilitychange")); });
            await flush();
            const swEl = sw(t("settings-feishubot.rules_accepted"));
            if (swEl && !swEl.disabled) {
              const before = saveCountInEpoch;
              await act(async () => {
                swEl.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
                swEl.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
              });
              await flush();
              expect(saveCountInEpoch).toBe(before + 1);
              hits.duplicateSaveBlocked++;
              readSeqInEpoch++; // save supersedes prior visibilitychange read
              currentSaveInFlight = [...pending].reverse().find((r) => r.epoch === currentEpoch && r.kind === "save") ?? null;
            }
          }
        } else if (roll < 0.45) {
          // Trigger Skip with duplicate click
          await ensureLoaded();
          const skipBtn = button(t("settings-feishubot.rules_skip"));
          if (skipBtn && !skipBtn.disabled && !currentSaveInFlight) {
            const alreadyPending = pending.some((r) => r.epoch === currentEpoch && r.kind === "skip");
            const before = skipCountInEpoch;
            await act(async () => {
              skipBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
              skipBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
            });
            await flush();
            expect(skipCountInEpoch).toBe(alreadyPending ? before : before + 1);
            hits.duplicateSkipBlocked++;
          }
        } else if (roll < 0.72) {
          // Switch assistant (bias toward ABA)
          if (pending.some((r) => r.epoch === currentEpoch)) hits.assistantSwitchWhilePending++;
          const others = assistantIds.filter((id) => id !== currentAsst);
          const nextAsst = prevAsst && prevAsst !== currentAsst && rng() < 0.5 ? prevAsst : others[Math.floor(rng() * others.length)]!;
          if (nextAsst === prevAsst) hits.abaSwitch++;
          prevAsst = currentAsst;
          currentAsst = nextAsst;
          currentEpoch++;
          readSeqInEpoch = 0;
          saveCountInEpoch = 0;
          skipCountInEpoch = 0;
          currentSaveInFlight = null;
          await act(async () => root.render(<MeetingRules client={clients.get(currentAsst)!} joinOn />));
          await flush();
          assertNoForeignMeeting(`switch-${currentAsst}`);
        } else if (pending.length > 0) {
          const staleIdx = pending.findIndex((r) => r.epoch !== currentEpoch);
          const pickIdx = staleIdx >= 0 && rng() < 0.65 ? staleIdx : Math.floor(rng() * pending.length);
          await settleReq(pickIdx, rng() < 0.3);
        }
      }

      while (pending.length > 0) {
        await settleReq(Math.floor(rng() * pending.length), rng() < 0.25);
      }

      act(() => root.unmount());
      root = createRoot(host);
    }

    expect(hits.assistantSwitchWhilePending).toBeGreaterThanOrEqual(6);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.staleReadDropped).toBeGreaterThanOrEqual(5);
    expect(hits.staleSaveDropped).toBeGreaterThanOrEqual(3);
    expect(hits.duplicateSaveBlocked).toBeGreaterThanOrEqual(5);
    expect(hits.duplicateSkipBlocked).toBeGreaterThanOrEqual(2);
    expect(hits.staleVisibilityReadDroppedAfterSave).toBeGreaterThanOrEqual(3);
  });
});
