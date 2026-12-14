// @vitest-environment jsdom
// The Meetings page's Feishu meeting (docs/web/web.md "Meetings", Feishu meeting; lark-join.ts, LarkJoin.tsx): offered
// only on a hub that lists lark_meeting_join; the picker's calendar states (loading, the list, the one-tap grant,
// unavailable, empty, failed) and its number field; the main button; and the card that follows the join: joining,
// joined (the recording's page opens), waiting (read again every 15 seconds; Cancel stops it), and failed in the hub's
// words with the action its reason calls for and always a way to record with this device instead.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import { ApiError } from "../../../lib/api";
import { getState } from "../../../lib/store";
import type { LarkMeetingJoin, LarkUpcomingMeetings } from "../../../lib/lark-meeting-join-wire";

type Route = (body: Record<string, unknown> | undefined) => unknown;
const hub = vi.hoisted(() => ({ routes: new Map<string, Route>(), calls: [] as Array<{ method: string; path: string; body?: Record<string, unknown> }> }));
const nav = vi.hoisted(() => ({ to: [] as unknown[] }));
const toasts = vi.hoisted(() => [] as string[]);
const started = vi.hoisted(() => [] as unknown[][]);

vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: vi.fn(async (path: string, init?: { method?: string; json?: Record<string, unknown> }) => {
    const method = init?.method ?? "GET";
    hub.calls.push({ method, path, body: init?.json });
    const route = hub.routes.get(`${method} ${path}`);
    if (route) {
      const out = await route(init?.json);
      if (out instanceof Error) throw out;
      return out;
    }
    if (path === "/assistant") return { meeting_transcription_ready: true };
    if (path === "/extensions/-/speech-setup") throw new Error("404 page not found");
    if (path === "/kb/recordings") return { items: [] };
    if (path === "/recordings") return { now: [] };
    return {};
  }),
}));
vi.mock("../../../lib/router", async (orig) => ({ ...(await orig<typeof import("../../../lib/router")>()), navigate: (r: unknown) => void nav.to.push(r) }));
vi.mock("../../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../../ui/atoms")>()), toast: (text: string) => void toasts.push(text) }));
vi.mock("./recorder", async (orig) => ({
  ...(await orig<typeof import("./recorder")>()),
  startRecording: vi.fn(async (...args: unknown[]) => void started.push(args)),
}));

const { MeetingsPage } = await import("./MeetingsPage");
const { resetLarkForTest } = await import("./lark-join");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = (minutes: number) => new Date(Date.now() + minutes * 60_000).toISOString();
const UPCOMING: LarkUpcomingMeetings = {
  calendar: "ready",
  events: [
    { event_id: "ev-1" as never, title: "Weekly sync", start: at(-10), end: at(50), meeting_no: "123456789", is_organizer: false, organizer_name: "Alex Doe", in_progress: true, private: false },
    { event_id: "ev-2" as never, title: "Planning", start: at(90), end: at(120), meeting_no: "987654321", is_organizer: true, in_progress: false, private: true },
  ],
};

let host: HTMLDivElement;
let root: Root;

const q = <T extends Element = HTMLElement>(sel: string) => document.querySelector(sel) as T | null;
const qa = (sel: string) => [...document.querySelectorAll(sel)] as HTMLElement[];
const main = () => q<HTMLButtonElement>('[data-testid="meeting-start"]')!;
const flush = () => act(async () => {});

function answer(route: string, out: unknown | Route) {
  hub.routes.set(route, typeof out === "function" ? (out as Route) : () => out);
}

function hold(route: string) {
  let release!: (v: unknown) => void;
  hub.routes.set(route, () => new Promise((r) => (release = r)));
  return (v: unknown) => act(async () => release(v));
}

async function open({ feature = true, source = "lark" }: { feature?: boolean; source?: string } = {}) {
  Object.assign(getState(), { features: feature ? ["lark_meeting_join"] : [] });
  localStorage.setItem("persona.meetings.source", source);
  resetLarkForTest();
  await act(async () => root.render(<MeetingsPage />));
  await flush();
}

async function type(sel: string, value: string) {
  const input = q<HTMLInputElement>(sel)!;
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  await act(async () => {
    set.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

const click = (sel: string) => act(async () => q(sel)!.click());

beforeEach(() => {
  localStorage.clear();
  hub.routes.clear();
  hub.calls = [];
  nav.to = [];
  toasts.length = 0;
  started.length = 0;
  answer("GET /meetings/lark/upcoming", UPCOMING);
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  Object.assign(getState(), { features: [] });
});

describe("the Feishu meeting source", () => {
  it("is not offered by a hub without lark_meeting_join, even when it was the source last time", async () => {
    await open({ feature: false });
    expect(q('[data-testid="lark-picker"]')).toBeNull();
    expect(main().textContent).toBe(t("recording.meet_start_meeting"));
    await click('[data-testid="meeting-source"]');
    const rows = qa('[role="menuitemradio"]').map((r) => r.textContent ?? "");
    expect(rows.length).toBe(3);
    expect(rows.some((r) => r.includes(t("recording.meet_source_lark")))).toBe(false);
    expect(hub.calls.some((c) => c.path.startsWith("/meetings/lark"))).toBe(false);
  });

  it("is offered beside the sound sources; choosing it shows the picker and turns the main button into Let Persona join", async () => {
    await open({ source: "mic" });
    expect(main().textContent).toBe(t("recording.meet_start_meeting"));
    await click('[data-testid="meeting-source"]');
    const lark = qa('[role="menuitemradio"]').find((r) => r.textContent?.includes(t("recording.meet_source_lark")))!;
    expect(lark).toBeTruthy();
    await act(async () => lark.click());
    await flush();
    expect(localStorage.getItem("persona.meetings.source")).toBe("lark");
    expect(q('[data-testid="lark-picker"]')).not.toBeNull();
    expect(main().textContent).toBe(t("recording.meet_lark_join"));
    expect(main().disabled).toBe(true);
    // nothing is recorded here: no transcription choice, the bot's words instead of the privacy line
    expect(host.textContent).toContain(t("recording.meet_lark_info"));
    expect(host.textContent).not.toContain(t("recording.meet_hub_privacy"));
  });

  it("goes when the hub answers that its bot can't join meetings (409)", async () => {
    answer("GET /meetings/lark/upcoming", new ApiError(409, "off", { code: "lark_meeting_join_off" }));
    await open();
    expect(q('[data-testid="lark-picker"]')).toBeNull();
    expect(main().textContent).toBe(t("recording.meet_start_meeting"));
  });
});

describe("the picker", () => {
  it("says it is loading the meetings until the hub answers", async () => {
    const release = hold("GET /meetings/lark/upcoming");
    await open();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("loading");
    expect(q('[data-testid="lark-calendar"] [role="status"]')?.textContent).toContain(t("recording.meet_lark_loading"));
    await release(UPCOMING);
    expect(qa('[data-testid="lark-event"]')).toHaveLength(2);
  });

  it("lists today's meetings with the one going on, who organizes it and which are private; picking one enables the join", async () => {
    await open();
    const rows = qa('[data-testid="lark-event"]');
    expect(rows).toHaveLength(2);
    expect(rows[0].textContent).toContain("Weekly sync");
    expect(rows[0].querySelector('[data-testid="lark-event-now"]')?.textContent).toBe(t("recording.meet_lark_in_progress"));
    expect(rows[0].textContent).toContain(t("recording.meet_lark_organizer", { name: "Alex Doe" }));
    expect(rows[0].querySelector('[role="img"]')).toBeNull();
    expect(rows[1].querySelector('[data-testid="lark-event-now"]')).toBeNull();
    expect(rows[1].textContent).not.toContain(t("recording.meet_lark_organizer", { name: "" }).trim());
    expect(rows[1].querySelector('[role="img"]')?.getAttribute("aria-label")).toBe(t("recording.meet_lark_private"));

    await act(async () => rows[0].click());
    expect(rows[0].getAttribute("aria-pressed")).toBe("true");
    expect(main().disabled).toBe(false);
    // nothing to name here: the hub names the bot's recording after the event
    expect(q(`input[aria-label="${t("recording.meet_meeting_name")}"]`)).toBeNull();

    // typing a number lets go of the row, and picking a row clears the number
    await type('[data-testid="lark-number"]', "4");
    expect(rows[0].getAttribute("aria-pressed")).toBe("false");
    await act(async () => rows[1].click());
    expect(q<HTMLInputElement>('[data-testid="lark-number"]')!.value).toBe("");
  });

  it("offers the one-tap calendar grant, opens Feishu's page and reads the meetings again every 5 seconds until it is allowed", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const opened: unknown[][] = [];
    vi.stubGlobal("open", (...args: unknown[]) => void opened.push(args));
    answer("GET /meetings/lark/upcoming", { calendar: "needs_grant", events: [] });
    answer("POST /meetings/lark/calendar-grant", { link: "https://accounts.example.com/authorize?code=ABCD" });
    await open();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("needs_grant");
    expect(q('[data-testid="lark-grant"]')?.textContent).toContain(t("recording.meet_lark_grant_title"));
    await click('[data-testid="lark-grant-allow"]');
    await flush();
    expect(opened[0]?.[0]).toBe("https://accounts.example.com/authorize?code=ABCD");
    expect(q('[data-testid="lark-grant"]')?.textContent).toContain(t("recording.meet_lark_grant_waiting"));
    const reads = () => hub.calls.filter((c) => c.path === "/meetings/lark/upcoming").length;
    const before = reads();
    await act(async () => vi.advanceTimersByTime(5_000));
    await flush();
    expect(reads()).toBe(before + 1);
    answer("GET /meetings/lark/upcoming", UPCOMING);
    await act(async () => vi.advanceTimersByTime(5_000));
    await flush();
    expect(qa('[data-testid="lark-event"]')).toHaveLength(2);
    const settled = reads();
    await act(async () => vi.advanceTimersByTime(20_000));
    expect(reads()).toBe(settled);
  });

  it("asks for the number when the calendar can't be read, and when the hub doesn't offer the grant", async () => {
    answer("GET /meetings/lark/upcoming", { calendar: "unavailable", events: [] });
    await open();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("unavailable");
    expect(q('[data-testid="lark-calendar"]')?.textContent).toBe(t("recording.meet_lark_unavailable"));
    expect(q('[data-testid="lark-number"]')).not.toBeNull();

    act(() => root.unmount());
    root = createRoot(host);
    vi.stubGlobal("open", () => {});
    answer("GET /meetings/lark/upcoming", { calendar: "needs_grant", events: [] });
    answer("POST /meetings/lark/calendar-grant", new ApiError(503, "not offered", { code: "unavailable" }));
    await open();
    await click('[data-testid="lark-grant-allow"]');
    await flush();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("unavailable");
  });

  it("says when there is no meeting in the next 12 hours", async () => {
    answer("GET /meetings/lark/upcoming", { calendar: "ready", events: [] });
    await open();
    expect(q('[data-testid="lark-calendar-empty"]')?.textContent).toBe(t("recording.meet_lark_empty"));
  });

  it("says quietly when the meetings couldn't be read, with Retry, and a typed number still works", async () => {
    answer("GET /meetings/lark/upcoming", new ApiError(502, "bad gateway", { code: "lark_calendar_failed" }));
    await open();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("failed");
    expect(q('[data-testid="lark-calendar"]')?.textContent).toContain(t("recording.meet_lark_load_failed"));
    await type('[data-testid="lark-number"]', "123456789");
    expect(main().disabled).toBe(false);
    answer("GET /meetings/lark/upcoming", UPCOMING);
    await click('[data-testid="lark-calendar-retry"]');
    await flush();
    expect(qa('[data-testid="lark-event"]')).toHaveLength(2);
  });

  it("shows the number in threes, takes a pasted meeting link, and says so once a wrong one is left", async () => {
    await open();
    const field = () => q<HTMLInputElement>('[data-testid="lark-number"]')!;
    await type('[data-testid="lark-number"]', "123456789");
    expect(field().value).toBe("123 456 789");
    expect(main().disabled).toBe(false);
    await type('[data-testid="lark-number"]', "https://vc.feishu.cn/j/987654321");
    expect(field().value).toBe("987 654 321");
    expect(main().disabled).toBe(false);
    await type('[data-testid="lark-number"]', "12345");
    expect(main().disabled).toBe(true);
    expect(field().getAttribute("aria-invalid")).toBeNull();
    await act(async () => field().dispatchEvent(new FocusEvent("focusout", { bubbles: true })));
    expect(field().getAttribute("aria-invalid")).toBe("true");
    expect(q('[role="alert"]')?.textContent).toBe(t("recording.meet_lark_number_invalid"));
  });
});

describe("joining", () => {
  it("says Persona is joining at once, then that it is in the meeting, and opens its recording", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const release = hold("POST /meetings/lark/join");
    await open();
    await act(async () => qa('[data-testid="lark-event"]')[0].click());
    await act(async () => main().click());
    expect(q('[data-testid="lark-join"]')?.getAttribute("data-phase")).toBe("joining");
    expect(q('[data-testid="lark-join"]')?.textContent).toContain(t("recording.meet_lark_joining"));
    expect(hub.calls.find((c) => c.method === "POST")?.body).toEqual({ meeting_no: "123456789", event_id: "ev-1" });
    // nothing records in this browser
    expect(started).toHaveLength(0);
    await release({ recording_id: "rec-bot", state: "joined" });
    expect(q('[data-testid="lark-join"]')?.getAttribute("data-phase")).toBe("joined");
    expect(q('[data-testid="lark-join"]')?.textContent).toContain(t("recording.meet_lark_joined"));
    expect(q('[data-testid="lark-open"]')).not.toBeNull();
    await act(async () => vi.advanceTimersByTime(1_500));
    expect(nav.to).toEqual(["/kb/recordings/rec-bot"]);
    expect(q('[data-testid="lark-join"]')).toBeNull();
  });

  it("sends a typed number's digits with its password", async () => {
    answer("POST /meetings/lark/join", { recording_id: "rec-bot", state: "joined" });
    await open();
    await type('[data-testid="lark-number"]', "123-456-789");
    await click('[data-testid="lark-password-toggle"]');
    await type('[data-testid="lark-password"]', " 2468 ");
    await act(async () => main().click());
    expect(hub.calls.find((c) => c.method === "POST")?.body).toEqual({ meeting_no: "123456789", password: "2468" });
  });

  it("waits for a meeting that hasn't started, reads it again every 15 seconds, and Cancel stops the wait", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const giveUp = at(60);
    answer("POST /meetings/lark/join", { recording_id: "rec-wait", state: "waiting", reason: "not_started", message: "The meeting hasn't started yet (hub).", give_up_at: giveUp });
    answer("GET /meetings/lark/join/rec-wait", { recording_id: "rec-wait", state: "waiting", reason: "not_started", give_up_at: giveUp });
    answer("POST /recordings/rec-wait/stop", { state: "ended" });
    await open();
    await type('[data-testid="lark-number"]', "123456789");
    await act(async () => main().click());
    await flush();
    const card = () => q('[data-testid="lark-join"]');
    expect(card()?.getAttribute("data-phase")).toBe("waiting");
    expect(card()?.textContent).toContain("The meeting hasn't started yet (hub).");
    const d = new Date(giveUp);
    expect(card()?.textContent).toContain(`${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`);
    expect(JSON.parse(localStorage.getItem("persona.meetings.lark_join") ?? "{}").recording_id).toBe("rec-wait");
    const polls = () => hub.calls.filter((c) => c.path === "/meetings/lark/join/rec-wait").length;
    expect(polls()).toBe(0);
    await act(async () => vi.advanceTimersByTime(15_000));
    await flush();
    expect(polls()).toBe(1);
    // the hub gave no words this time: the page's own
    expect(card()?.textContent).toContain(t("recording.meet_lark_waiting"));
    await click('[data-testid="lark-cancel"]');
    await flush();
    expect(hub.calls.some((c) => c.method === "POST" && c.path === "/recordings/rec-wait/stop")).toBe(true);
    expect(card()).toBeNull();
    expect(q<HTMLInputElement>('[data-testid="lark-number"]')?.value).toBe("123 456 789");
    expect(localStorage.getItem("persona.meetings.lark_join")).toBeNull();
  });

  it("shows a wait kept from before a reload and reads it at once; a 404 means the hub no longer tracks it", async () => {
    localStorage.setItem("persona.meetings.lark_join", JSON.stringify({ request: { meeting_no: "123456789" }, title: "Weekly sync", recording_id: "rec-kept" }));
    answer("GET /meetings/lark/join/rec-kept", new ApiError(404, "not found", { code: "not_found" }));
    Object.assign(getState(), { features: ["lark_meeting_join"] });
    resetLarkForTest();
    await act(async () => root.render(<MeetingsPage />));
    expect(hub.calls.some((c) => c.path === "/meetings/lark/join/rec-kept")).toBe(true);
    await flush();
    expect(q('[data-testid="lark-join"]')).toBeNull();
    expect(q('[data-testid="meeting-quick-start"]')).not.toBeNull();
  });

  it("goes on into the meeting when a waiting join is read as joined", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    answer("POST /meetings/lark/join", { recording_id: "rec-wait", state: "waiting", reason: "not_started" });
    answer("GET /meetings/lark/join/rec-wait", { recording_id: "rec-wait", state: "joined" });
    await open();
    await type('[data-testid="lark-number"]', "123456789");
    await act(async () => main().click());
    await flush();
    await act(async () => vi.advanceTimersByTime(15_000));
    await flush();
    expect(q('[data-testid="lark-join"]')?.getAttribute("data-phase")).toBe("joined");
    await act(async () => vi.advanceTimersByTime(1_500));
    expect(nav.to).toEqual(["/kb/recordings/rec-wait"]);
  });

  it("says in the number field when the hub refuses the number", async () => {
    answer("POST /meetings/lark/join", new ApiError(400, "bad", { code: "invalid_meeting_no" }));
    await open();
    await type('[data-testid="lark-number"]', "123456789");
    await act(async () => main().click());
    await flush();
    expect(q('[data-testid="lark-join"]')).toBeNull();
    expect(q('[data-testid="lark-number"]')?.getAttribute("aria-invalid")).toBe("true");
  });
});

describe("a join that failed", () => {
  async function fail(join: Partial<LarkMeetingJoin> | Error) {
    answer("POST /meetings/lark/join", join);
    await open();
    await act(async () => qa('[data-testid="lark-event"]')[0].click());
    await act(async () => main().click());
    await flush();
    expect(q('[data-testid="lark-join"]')?.getAttribute("data-phase")).toBe("failed");
  }

  it("shows the hub's words, Try again and a way to record here instead", async () => {
    const message = "This meeting doesn't allow AI assistants. Ask the host to turn it on.";
    await fail({ state: "failed", reason: "agents_not_allowed", message });
    expect(q('[data-testid="lark-message"]')?.textContent).toBe(message);
    expect(q('[data-testid="lark-retry"]')).not.toBeNull();
    expect(q('[data-testid="lark-record-here"]')?.textContent).toBe(t("recording.meet_lark_record_here"));
    expect(q('[data-testid="lark-permissions"]')).toBeNull();
    expect(q('[data-testid="lark-retry-password"]')).toBeNull();
    answer("POST /meetings/lark/join", { recording_id: "rec-bot", state: "joined" });
    await click('[data-testid="lark-retry"]');
    await flush();
    expect(q('[data-testid="lark-join"]')?.getAttribute("data-phase")).toBe("joined");
    expect(hub.calls.filter((c) => c.path === "/meetings/lark/join")).toHaveLength(2);
  });

  it("asks for the password the meeting wants and tries again with it", async () => {
    await fail({ state: "failed", reason: "password_required", message: "This meeting needs a password." });
    expect(q<HTMLButtonElement>('[data-testid="lark-retry"]')?.disabled).toBe(true);
    await type('[data-testid="lark-retry-password"]', "2468");
    answer("POST /meetings/lark/join", { recording_id: "rec-bot", state: "joined" });
    await click('[data-testid="lark-retry"]');
    expect(hub.calls.filter((c) => c.path === "/meetings/lark/join").at(-1)?.body).toEqual({ meeting_no: "123456789", event_id: "ev-1", password: "2468" });
  });

  it("offers Enable meeting permissions when the bot's app lacks them, opening Feishu's apply page", async () => {
    const opened: unknown[][] = [];
    vi.stubGlobal("open", (...args: unknown[]) => void opened.push(args));
    answer("POST /bots/feishu/meetings/configure", { ok: false, configured: false, published: false, apply_url: "https://open.example.com/apply?scopes=vc" });
    await fail({ state: "failed", reason: "no_permission", message: "Persona's Feishu app doesn't have meeting permissions." });
    expect(q('[data-testid="lark-permissions"]')?.textContent).toBe(t("settings-feishubot.meetings_configure_button"));
    await click('[data-testid="lark-permissions"]');
    await flush();
    expect(hub.calls.some((c) => c.method === "POST" && c.path === "/bots/feishu/meetings/configure")).toBe(true);
    expect(opened[0]?.[0]).toBe("https://open.example.com/apply?scopes=vc");
    expect(q('[data-testid="lark-retry"]')).not.toBeNull();
  });

  it("offers no second try where it can't help, and survives a reason and a state it doesn't know", async () => {
    await fail({ state: "failed", reason: "meeting_not_found", message: "No meeting has this number." });
    expect(q('[data-testid="lark-retry"]')).toBeNull();
    expect(q('[data-testid="lark-back"]')).not.toBeNull();
    act(() => root.unmount());
    root = createRoot(host);
    await fail({ state: "parked" as never, reason: "new_reason" as never });
    expect(q('[data-testid="lark-message"]')?.textContent).toBe(t("recording.meet_lark_failed"));
    expect(q('[data-testid="lark-retry"]')).not.toBeNull();
  });

  it("records with this device instead: the microphone, named after the meeting", async () => {
    localStorage.setItem("persona.meetings.consented.hub", "1");
    await fail({ state: "failed", reason: "agents_not_allowed" });
    await click('[data-testid="lark-record-here"]');
    await flush();
    expect(started).toEqual([["mic", "Weekly sync", "hub"]]);
    expect(q('[data-testid="lark-join"]')).toBeNull();
    expect(main().textContent).toBe(t("recording.meet_start_meeting"));
    expect(q<HTMLInputElement>(`input[aria-label="${t("recording.meet_meeting_name")}"]`)?.value).toBe("Weekly sync");
  });

  it("goes back to the picker with Choose another meeting", async () => {
    await fail({ state: "failed", reason: "meeting_unavailable" });
    await click('[data-testid="lark-back"]');
    expect(q('[data-testid="lark-picker"]')).not.toBeNull();
    expect(qa('[data-testid="lark-event"]')[0].getAttribute("aria-pressed")).toBe("true");
  });

  it("says this device may not ask (403) and offers only the way back and recording here", async () => {
    await fail(new ApiError(403, "forbidden", { code: "forbidden" }));
    expect(q('[data-testid="lark-message"]')?.textContent).toBe(t("recording.meet_lark_forbidden"));
    expect(q('[data-testid="lark-retry"]')).toBeNull();
    expect(q('[data-testid="lark-record-here"]')).not.toBeNull();
  });
});
