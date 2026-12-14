// A Feishu meeting the owner picks (docs/web/web.md "Meetings", Feishu meeting): the Meetings page's Feishu meeting
// source, on a hub that lists `lark_meeting_join`. The owner picks one of their Feishu meetings (GET
// /api/v1/meetings/lark/upcoming) or types its number, and the hub's meeting bot joins that one meeting (POST
// /api/v1/meetings/lark/join) and records it as a meeting of its own; this browser records nothing. The hub decides what
// matters (whether the bot can join, the number's check, how long it waits, the words of a failure: the wire contract
// is schema/wire/lark-meeting-join.schema.json); this file keeps what the page shows: the picker's choice, the join in
// flight and the hub's answer, and a waiting join across a reload (localStorage), since no recording lists it anywhere
// else until its meeting starts. The page reads a waiting join again every 15 seconds while it shows (LarkJoin.tsx).
import { api, ApiError } from "../../../lib/api";
import { safeWebURL } from "../../../lib/format";
import {
  parseLarkCalendarAccess, parseLarkMeetingJoinReason, parseLarkMeetingJoinState,
  type LarkCalendarAccess, type LarkCalendarGrant, type LarkMeetingJoin, type LarkMeetingJoinReason, type LarkMeetingJoinRequest,
  type LarkUpcomingMeeting, type LarkUpcomingMeetings,
} from "../../../lib/lark-meeting-join-wire";

/** The hub's hello lists it only while its bot can join a meeting the owner picks (old hubs never do). */
export const LARK_MEETING_JOIN_FEATURE = "lark_meeting_join";

/** How often a waiting join is read again while the page shows. */
export const WAITING_POLL_MS = 15_000;

const KEPT_KEY = "persona.meetings.lark_join";
/** A link whose path ends in /j/<9 digits>, as Feishu's and Lark's meeting links do. */
const LINK = /\/j\/(\d{9})(?!\d)/;
/** One meeting number in pasted text (an invitation: "Meeting ID: 123 456 789"). */
const IN_TEXT = /(?<!\d)(\d{3})[ -]?(\d{3})[ -]?(\d{3})(?!\d)/g;

/** The 9 digits a meeting number field holds: typed, with spaces or dashes, or from a pasted meeting link's
 *  /j/<digits>. null: not a meeting number. The hub checks it again. */
export function meetingDigits(text: string): string | null {
  const link = LINK.exec(text);
  if (link) return link[1];
  if (!/^[\d\s-]*$/.test(text)) return null;
  const digits = text.replace(/\D/g, "");
  return digits.length === 9 ? digits : null;
}

/** 123 456 789: digits in threes. */
export function groupDigits(digits: string): string {
  return digits.replace(/(\d{3})(?=\d)/g, "$1 ");
}

/** What the field shows for what was typed or pasted: a meeting link's number, or the one number in a pasted
 *  invitation, as its digits in threes; typed digits in threes as they come; anything else as it is (the field then
 *  says it is no meeting number). */
export function numberField(text: string): string {
  const link = LINK.exec(text);
  if (link) return groupDigits(link[1]);
  if (/^[\d\s-]*$/.test(text)) return groupDigits(text.replace(/\D/g, ""));
  const found = [...text.matchAll(IN_TEXT)];
  return found.length === 1 ? groupDigits(found[0].slice(1).join("")) : text;
}

/** What the owner chose in the picker: a calendar row, or a typed number (one or the other), and a password. */
export interface LarkPick {
  /** The number field as it shows. */
  number: string;
  /** The calendar event picked; null while a number is typed. */
  event: LarkUpcomingMeeting | null;
  password: string;
  passwordOpen: boolean;
  /** The hub said the typed number is no meeting number (400 invalid_meeting_no). */
  numberRefused: boolean;
}

export type LarkJoinPhase = "joining" | "joined" | "waiting" | "failed";

/** A join the page shows in place of the quick start: asked (in flight), joined, waiting for the meeting, or failed. */
export interface LarkJoinView {
  phase: LarkJoinPhase;
  /** What was asked for; Try Again asks it again. Never kept with its password. */
  request: LarkMeetingJoinRequest;
  /** The calendar event's title; "" for a typed number. */
  title: string;
  recordingId?: string;
  /** Why it waits or failed, to choose what to offer; null for none, or one this app doesn't know. */
  reason: LarkMeetingJoinReason | null;
  /** The hub's words; "" when it gave none (the page says it its own way). */
  message: string;
  giveUpAt?: string;
  /** Cancel was asked and the hub has not answered yet. */
  cancelling?: boolean;
  /** A failure the hub gave no answer for: the feature is off (409), this device may not (403). */
  note?: "off" | "forbidden";
  /** When the hub said joined (ms), so the page opens the recording once, right after. */
  joinedAt?: number;
  /** When the hub was last asked about it (ms); 0 for one restored after a reload. */
  readAt: number;
}

export interface LarkState {
  pick: LarkPick;
  join: LarkJoinView | null;
  /** The hub answered that it can't join meetings (409 lark_meeting_join_off, or 403 for this device): the option goes
   *  until the page loads again. */
  off: boolean;
}

const EMPTY_PICK: LarkPick = { number: "", event: null, password: "", passwordOpen: false, numberRefused: false };

let state: LarkState = { pick: EMPTY_PICK, join: restore(), off: false };
const listeners = new Set<() => void>();
/** Moves on with every join asked or left: an answer that comes after is not this join's. */
let gen = 0;

export const larkState = () => state;
export function subscribeLark(l: () => void): () => void {
  listeners.add(l);
  return () => void listeners.delete(l);
}

function set(next: Partial<LarkState>) {
  const before = state.join;
  state = { ...state, ...next };
  if (state.join !== before) keep(state.join);
  listeners.forEach((l) => l());
}

export function setPick(p: Partial<LarkPick>) {
  set({ pick: { ...state.pick, ...p } });
}

/** A waiting join outlives a reload: until its meeting starts the hub lists no recording for it. */
function keep(join: LarkJoinView | null) {
  try {
    if (join?.phase === "waiting" && join.recordingId) {
      const { password: _password, ...request } = join.request;
      localStorage.setItem(KEPT_KEY, JSON.stringify({ request, title: join.title, recording_id: join.recordingId, give_up_at: join.giveUpAt }));
    } else {
      localStorage.removeItem(KEPT_KEY);
    }
  } catch {
    // no storage: the wait shows in this page only
  }
}

function restore(): LarkJoinView | null {
  try {
    const raw = JSON.parse(localStorage.getItem(KEPT_KEY) ?? "null") as Record<string, unknown> | null;
    const request = raw?.request as LarkMeetingJoinRequest | undefined;
    if (!raw || typeof raw.recording_id !== "string" || typeof request?.meeting_no !== "string") return null;
    return {
      phase: "waiting", request, title: typeof raw.title === "string" ? raw.title : "", recordingId: raw.recording_id, reason: null,
      message: "", giveUpAt: typeof raw.give_up_at === "string" ? raw.give_up_at : undefined, readAt: 0,
    };
  } catch {
    return null;
  }
}

const isOff = (e: unknown) => e instanceof ApiError && e.status === 409 && e.code === "lark_meeting_join_off";

/** Takes the hub's answer about the join on screen. */
function take(answer: LarkMeetingJoin | null | undefined, now: number) {
  const cur = state.join;
  if (!cur) return;
  const phase = parseLarkMeetingJoinState(String(answer?.state ?? ""));
  const why = answer?.reason ? parseLarkMeetingJoinReason(String(answer.reason)) : null;
  const reason = typeof why === "string" ? why : null;
  const message = typeof answer?.message === "string" ? answer.message.trim() : "";
  const recordingId = typeof answer?.recording_id === "string" && answer.recording_id ? answer.recording_id : cur.recordingId;
  const base = { ...cur, recordingId, readAt: now, cancelling: false, note: undefined };
  if (phase === "cancelled") return set({ join: null });
  if (phase === "joined") return set({ join: { ...base, phase: "joined", reason: null, message: "", joinedAt: cur.phase === "joined" ? cur.joinedAt : now } });
  if (phase === "waiting") return set({ join: { ...base, phase: "waiting", reason, message, giveUpAt: answer?.give_up_at ?? cur.giveUpAt } });
  // failed, or a state this app does not know yet: said as a failure, in the hub's words when it has some
  set({ join: { ...base, phase: "failed", reason, message } });
}

function fail(note?: "off" | "forbidden") {
  const cur = state.join;
  if (!cur) return;
  set({ join: { ...cur, phase: "failed", reason: null, message: "", note, readAt: Date.now() }, ...(note === "off" ? { off: true } : {}) });
}

/** Asks the hub's bot to join; the page shows Joining at once, then the hub's answer. */
export async function joinLark(request: LarkMeetingJoinRequest, title: string): Promise<void> {
  const mine = ++gen;
  set({ join: { phase: "joining", request, title, reason: null, message: "", readAt: Date.now() }, pick: { ...state.pick, numberRefused: false } });
  try {
    const answer = await api<LarkMeetingJoin>("/meetings/lark/join", { method: "POST", json: request });
    if (mine === gen) take(answer, Date.now());
  } catch (e) {
    if (mine !== gen) return;
    if (e instanceof ApiError && e.status === 400 && e.code === "invalid_meeting_no" && !request.event_id) {
      // the field says so, with what was typed still in it
      set({ join: null, pick: { ...state.pick, numberRefused: true } });
      return;
    }
    if (isOff(e)) return fail("off");
    if (e instanceof ApiError && e.status === 403) return fail("forbidden");
    fail();
  }
}

/** Asks again, with the password the owner typed for a meeting that asks for one. */
export function retryLark(password?: string): Promise<void> {
  const cur = state.join;
  if (!cur) return Promise.resolve();
  const typed = password?.trim();
  return joinLark(typed ? { ...cur.request, password: typed } : cur.request, cur.title);
}

/** Reads a waiting join again: joined, still waiting, failed (the hub stopped waiting), or gone (404: the hub no
 *  longer tracks it, as after a restart; done). Anything else is asked again at the next turn. */
export async function pollLark(): Promise<void> {
  const cur = state.join;
  if (!cur || cur.phase !== "waiting" || !cur.recordingId || cur.cancelling) return;
  const mine = gen;
  try {
    const answer = await api<LarkMeetingJoin>(`/meetings/lark/join/${encodeURIComponent(cur.recordingId)}`);
    if (mine === gen && state.join?.recordingId === cur.recordingId) take(answer, Date.now());
  } catch (e) {
    if (mine !== gen || state.join?.recordingId !== cur.recordingId) return;
    if (e instanceof ApiError && e.status === 404) return set({ join: null });
    if (isOff(e)) return set({ join: null, off: true });
  }
}

/** Stops a waiting join through the recording's stop (the wait is the recording to be): back to the picker. False:
 *  the hub refused or could not be reached, and the wait goes on. */
export async function cancelLark(): Promise<boolean> {
  const cur = state.join;
  if (!cur) return true;
  if (!cur.recordingId) {
    leaveLark();
    return true;
  }
  set({ join: { ...cur, cancelling: true } });
  try {
    await api<{ state?: string }>(`/recordings/${encodeURIComponent(cur.recordingId)}/stop`, { method: "POST" });
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 404)) {
      if (state.join?.recordingId === cur.recordingId) set({ join: { ...state.join, cancelling: false } });
      return false;
    }
    // nothing left to stop
  }
  if (state.join?.recordingId === cur.recordingId) leaveLark();
  return true;
}

/** Back to the picker, with what was picked still there. */
export function leaveLark() {
  gen++;
  set({ join: null });
}

/** The owner's Feishu meetings as the page shows them: a calendar access this app does not know reads as
 *  unavailable (type the number), and an event without what a row needs is left out. */
export interface Upcoming {
  calendar: LarkCalendarAccess;
  events: LarkUpcomingMeeting[];
}

const usable = (e: unknown): e is LarkUpcomingMeeting => {
  const x = e as Partial<LarkUpcomingMeeting> | null;
  return Boolean(x && typeof x.event_id === "string" && x.event_id && typeof x.meeting_no === "string" && typeof x.start === "string"
    && Number.isFinite(Date.parse(x.start)));
};

/** GET …/upcoming. null: the hub can't join meetings after all (409), or not for this device (403); the option goes.
 *  Throws on anything else (the page says it couldn't load them, and typing a number still works). */
export async function readUpcoming(): Promise<Upcoming | null> {
  try {
    const r = await api<LarkUpcomingMeetings>("/meetings/lark/upcoming");
    const access = parseLarkCalendarAccess(String(r?.calendar ?? ""));
    const calendar: LarkCalendarAccess = typeof access === "string" ? access : "unavailable";
    const events = calendar === "ready" && Array.isArray(r.events) ? r.events.filter(usable) : [];
    // the picked meeting as the hub has it now; one no longer listed (it ended) is no longer picked
    const picked = state.pick.event;
    if (picked) {
      const now = events.find((e) => e.event_id === picked.event_id) ?? null;
      if (now?.meeting_no !== picked.meeting_no || now?.title !== picked.title) setPick({ event: now });
    }
    return { calendar, events };
  } catch (e) {
    if (isOff(e) || (e instanceof ApiError && e.status === 403)) {
      set({ off: true });
      return null;
    }
    throw e;
  }
}

/** POST …/calendar-grant: the Feishu page that lets the bot's app read the owner's calendar. "unavailable": the hub
 *  doesn't offer it (503), so the number is typed; null: the hub can't join meetings after all. Throws otherwise. */
export async function askCalendarGrant(): Promise<string | "unavailable" | null> {
  try {
    const r = await api<LarkCalendarGrant>("/meetings/lark/calendar-grant", { method: "POST" });
    const link = safeWebURL(r?.link, true);
    if (!link) throw new Error("no link");
    return link;
  } catch (e) {
    if (isOff(e)) {
      set({ off: true });
      return null;
    }
    if (e instanceof ApiError && e.status === 503) return "unavailable";
    throw e;
  }
}

/** For tests: a fresh page. */
export function resetLarkForTest() {
  gen++;
  state = { pick: EMPTY_PICK, join: restore(), off: false };
  listeners.forEach((l) => l());
}
