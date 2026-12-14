// The Meetings page's Feishu meeting source (docs/web/web.md "Meetings", Feishu meeting; lark-join.ts): the picker
// that goes in the quick start (today's Feishu meetings from the owner's calendar, the meeting number, an optional
// password), and the card that replaces the quick start once the owner asked Persona to join: joining, in the meeting
// (then the recording's page opens), waiting for the meeting to start (with Cancel), or failed, in the hub's words, with
// what can be done about it and always a way to record with this device instead. Only on a hub that lists
// `lark_meeting_join`; the bot never joins a meeting on its own.
import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { formatDate, t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { configureBotMeeting } from "../../../lib/feishu-bot";
import { clock, safeWebURL } from "../../../lib/format";
import type { LarkUpcomingMeeting } from "../../../lib/lark-meeting-join-wire";
import { navigate } from "../../../lib/router";
import { useStore } from "../../../lib/store";
import { Button, cx, Spinner, toast } from "../../../ui/atoms";
import { DisclosureBody, DisclosureHeader } from "../../../ui/DisclosureSection";
import { Icon } from "../../../ui/icons";
import {
  askCalendarGrant, cancelLark, groupDigits, LARK_MEETING_JOIN_FEATURE, larkState, leaveLark, meetingDigits, numberField, pollLark,
  readUpcoming, retryLark, setPick, subscribeLark, WAITING_POLL_MS, type LarkJoinView, type LarkPick, type LarkState, type Upcoming,
} from "./lark-join";

/** While the owner allows the calendar in Feishu, the page reads the meetings again this often, for this long. */
const GRANT_POLL_MS = 5_000;
const GRANT_WAIT_MS = 10 * 60_000;
/** Joined from the page: the card says so for a moment, then the recording's page opens. Later than this (the owner
 *  came back to the page), Open stays for them to press. */
const OPEN_AFTER_MS = 1_500;
const OPEN_WITHIN_MS = 4_000;

/** Reasons a second try can't help: another meeting, or the host has to change something first. */
const NO_RETRY = new Set(["meeting_not_found", "meeting_unavailable", "password_attempts", "security_blocked", "not_allowed"]);
const ASKS_PASSWORD = new Set(["password_required", "password_wrong"]);

export function useLark(): LarkState {
  return useSyncExternalStore(subscribeLark, larkState, larkState);
}

/** The hub's bot can join a meeting the owner picks: the hello lists it, and the hub has not said otherwise since. */
export function useLarkJoinOn(): boolean {
  const listed = useStore((s) => s.features.includes(LARK_MEETING_JOIN_FEATURE));
  const off = useLark().off;
  return listed && !off;
}

/** Whether the picker holds a meeting to join: a calendar row, or a typed number that is one. */
export function larkPickReady(pick: LarkPick): boolean {
  return Boolean(pick.event) || meetingDigits(pick.number) !== null;
}

/** A meeting's local clock time, 14:00 (its date, when not today, goes beside it). */
function hm(iso: string): string {
  const d = new Date(iso);
  if (!Number.isFinite(d.getTime())) return "";
  return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
}

const sameDay = (iso: string) => new Date(iso).toDateString() === new Date().toDateString();

type Loaded = { state: "loading" } | { state: "failed" } | { state: "ready"; up: Upcoming };

/** The owner's Feishu meetings: read when the picker shows and again when the page is shown again; every 5 seconds
 *  while they allow the calendar in Feishu (`granting`), for up to 10 minutes, until the hub can read it. */
function useUpcoming() {
  const [loaded, setLoaded] = useState<Loaded>({ state: "loading" });
  const [granting, setGranting] = useState<{ link: string; until: number } | null>(null);
  const alive = useRef(true);
  const read = useCallback(async (quiet: boolean) => {
    if (!quiet) setLoaded({ state: "loading" });
    try {
      const up = await readUpcoming();
      if (alive.current && up) setLoaded({ state: "ready", up });
    } catch {
      // a quiet read that fails keeps what shows; the first one says it couldn't load them
      if (alive.current && !quiet) setLoaded({ state: "failed" });
    }
  }, []);
  useEffect(() => {
    alive.current = true;
    void read(false);
    const shown = () => document.visibilityState === "visible" && void read(true);
    document.addEventListener("visibilitychange", shown);
    return () => {
      alive.current = false;
      document.removeEventListener("visibilitychange", shown);
    };
  }, [read]);
  const needsGrant = loaded.state === "ready" && loaded.up.calendar === "needs_grant";
  useEffect(() => {
    if (!granting) return;
    if (!needsGrant) return setGranting(null);
    let timer: ReturnType<typeof setTimeout>;
    const tick = () => {
      if (Date.now() > granting.until) return setGranting(null);
      if (document.visibilityState === "visible") void read(true);
      timer = setTimeout(tick, GRANT_POLL_MS);
    };
    timer = setTimeout(tick, GRANT_POLL_MS);
    return () => clearTimeout(timer);
  }, [granting, needsGrant, read]);
  return {
    loaded,
    granting,
    retry: () => void read(false),
    granted: (link: string) => setGranting({ link, until: Date.now() + GRANT_WAIT_MS }),
    noGrant: () => setLoaded((l) => (l.state === "ready" ? { state: "ready", up: { ...l.up, calendar: "unavailable" } } : l)),
  };
}

/** The picker in the quick start: today's Feishu meetings, or the meeting's number and password. */
export function LarkPicker() {
  const { pick } = useLark();
  return (
    <div data-testid="lark-picker" className="flex flex-col gap-4">
      <CalendarSection picked={pick.event?.event_id ?? null} />
      <NumberSection pick={pick} />
    </div>
  );
}

function SectionTitle({ id, children }: { id?: string; children: React.ReactNode }) {
  return <h3 id={id} className="px-1 text-label font-semibold text-ink-3">{children}</h3>;
}

function CalendarSection({ picked }: { picked: string | null }) {
  const { loaded, granting, retry, granted, noGrant } = useUpcoming();
  const headingId = useId();
  const [asking, setAsking] = useState(false);
  const allow = async () => {
    setAsking(true);
    try {
      const link = await askCalendarGrant();
      if (link === "unavailable") noGrant();
      else if (link) {
        window.open(link, "_blank", "noopener,noreferrer");
        granted(link);
      }
    } catch {
      toast(t("recording.meet_lark_grant_failed"), "error");
    } finally {
      setAsking(false);
    }
  };
  if (loaded.state === "ready" && loaded.up.calendar === "unavailable") {
    return <p data-testid="lark-calendar" data-state="unavailable" className="px-1 text-label text-ink-3">{t("recording.meet_lark_unavailable")}</p>;
  }
  const state = loaded.state === "ready" ? loaded.up.calendar : loaded.state;
  return (
    <section data-testid="lark-calendar" data-state={state} aria-labelledby={headingId} className="flex flex-col gap-1.5">
      <SectionTitle id={headingId}>{t("recording.meet_lark_today")}</SectionTitle>
      {loaded.state === "loading" ? (
        <p role="status" className="flex items-center gap-2 px-1 py-1.5 text-meta text-ink-3">
          <Spinner size={12} />
          {t("recording.meet_lark_loading")}
        </p>
      ) : loaded.state === "failed" ? (
        <div className="flex items-center gap-2 px-1">
          <p className="min-w-0 flex-1 text-meta text-ink-3">{t("recording.meet_lark_load_failed")}</p>
          <Button tone="quiet" size="sm" icon="retry" testId="lark-calendar-retry" onClick={retry}>{t("recording.meet_lark_retry")}</Button>
        </div>
      ) : loaded.up.calendar === "needs_grant" ? (
        <div data-testid="lark-grant" className="flex items-center gap-3 rounded-control bg-field px-3 py-2.5">
          <span className="flex size-8 shrink-0 items-center justify-center rounded-full bg-surface text-ink-2 shadow-hairline">
            {granting ? <Spinner size={14} /> : <Icon name="calendar" size={16} />}
          </span>
          <span className="min-w-0 flex-1">
            <span className="block text-meta font-medium text-ink">{t("recording.meet_lark_grant_title")}</span>
            <span role={granting ? "status" : undefined} className="block text-label text-ink-3">
              {granting ? t("recording.meet_lark_grant_waiting") : t("recording.meet_lark_grant_detail")}
            </span>
          </span>
          {granting ? (
            <Button tone="secondary" size="sm" href={granting.link} testId="lark-grant-again">{t("recording.meet_lark_grant_open_again")}</Button>
          ) : (
            <Button tone="primary" size="sm" busy={asking} testId="lark-grant-allow" onClick={() => void allow()}>{t("recording.meet_lark_grant_allow")}</Button>
          )}
        </div>
      ) : loaded.up.events.length === 0 ? (
        <p data-testid="lark-calendar-empty" className="px-1 py-1.5 text-meta text-ink-3">{t("recording.meet_lark_empty")}</p>
      ) : (
        <ul className="-mx-1 flex flex-col gap-0.5">
          {loaded.up.events.map((e) => (
            <li key={e.event_id}>
              <EventRow event={e} on={picked === e.event_id} />
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function EventRow({ event: e, on }: { event: LarkUpcomingMeeting; on: boolean }) {
  const organizer = !e.is_organizer && e.organizer_name?.trim() ? e.organizer_name.trim() : "";
  const otherDay = !sameDay(e.start);
  const choose = () => setPick(on ? { event: null } : { event: e, number: "", numberRefused: false });
  return (
    <button
      type="button"
      data-testid="lark-event"
      data-event={e.event_id}
      aria-pressed={on}
      onClick={choose}
      className={cx(
        "flex w-full min-w-0 items-center gap-3 rounded-control px-2 py-2 text-left",
        on ? "bg-accent-tint" : "hover:bg-hover",
      )}
    >
      <span className="flex w-11 shrink-0 flex-col text-label leading-snug tabular-nums">
        <span className="text-ink">{hm(e.start)}</span>
        <span className="text-ink-3">{hm(e.end)}</span>
      </span>
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="flex min-w-0 items-center gap-1.5">
          <span className="truncate text-meta font-medium text-ink">{e.title.trim() || t("recording.meet_lark_untitled")}</span>
          {e.private && (
            <span role="img" aria-label={t("recording.meet_lark_private")} title={t("recording.meet_lark_private")} className="flex shrink-0 text-ink-3">
              <Icon name="lock" size={12} />
            </span>
          )}
        </span>
        {(e.in_progress || organizer || otherDay) && (
          <span className="flex min-w-0 items-center gap-1.5 text-label text-ink-3">
            {e.in_progress && (
              <span data-testid="lark-event-now" className="flex shrink-0 items-center gap-1 text-green">
                <span aria-hidden className="size-1.5 rounded-full bg-green" />
                {t("recording.meet_lark_in_progress")}
              </span>
            )}
            {!e.in_progress && otherDay && <span className="shrink-0">{formatDate(e.start, { month: "short", day: "numeric" })}</span>}
            {organizer && <span className="truncate">{t("recording.meet_lark_organizer", { name: organizer })}</span>}
          </span>
        )}
      </span>
      <Icon name="check" size={15} stroke={2.2} className={cx("shrink-0 text-accent-ink", !on && "invisible")} />
    </button>
  );
}

function NumberSection({ pick }: { pick: LarkPick }) {
  const field = useRef<HTMLInputElement>(null);
  // how many digits stood before the caret, to put it back after the field was regrouped in threes
  const caret = useRef<number | null>(null);
  const [left, setLeft] = useState(false);
  const fieldId = useId();
  const errorId = useId();
  const passwordId = useId();
  useLayoutEffect(() => {
    const el = field.current;
    const digits = caret.current;
    caret.current = null;
    if (!el || digits === null || document.activeElement !== el) return;
    let at = 0;
    for (let seen = 0; at < el.value.length && seen < digits; at++) if (/\d/.test(el.value[at])) seen++;
    el.setSelectionRange(at, at);
  }, [pick.number]);
  const typed = pick.number.trim() !== "";
  const wrong = pick.numberRefused || (typed && left && meetingDigits(pick.number) === null);
  return (
    <section className="flex flex-col gap-1.5">
      <label htmlFor={fieldId} className="px-1 text-label font-semibold text-ink-3">{t("recording.meet_lark_number")}</label>
      <input
        ref={field}
        id={fieldId}
        data-testid="lark-number"
        value={pick.number}
        onChange={(e) => {
          const raw = e.target.value;
          const shown = numberField(raw);
          if (/^[\d\s-]*$/.test(raw)) caret.current = raw.slice(0, e.target.selectionStart ?? raw.length).replace(/\D/g, "").length;
          setPick({ number: shown, numberRefused: false, ...(shown.trim() ? { event: null } : {}) });
        }}
        onBlur={() => setLeft(true)}
        onFocus={() => setLeft(false)}
        placeholder={t("recording.meet_lark_number_placeholder")}
        inputMode="numeric"
        autoComplete="off"
        spellCheck={false}
        aria-invalid={wrong || undefined}
        aria-describedby={wrong ? errorId : undefined}
        className={cx(
          "h-9 rounded-control bg-field px-3 text-meta text-ink tabular-nums outline-none placeholder:text-ink-3",
          wrong && "ring-1 ring-orange",
        )}
      />
      {wrong && <p id={errorId} role="alert" className="px-1 text-label text-orange">{t("recording.meet_lark_number_invalid")}</p>}
      <DisclosureHeader
        open={pick.passwordOpen}
        onToggle={() => setPick({ passwordOpen: !pick.passwordOpen })}
        controls={passwordId}
        testId="lark-password-toggle"
        className="flex items-center gap-1.5 self-start rounded-control px-1 py-1 text-label text-ink-2 hover:text-ink"
      >
        {t("recording.meet_lark_password_optional")}
      </DisclosureHeader>
      <DisclosureBody open={pick.passwordOpen} id={passwordId}>
        <input
          data-testid="lark-password"
          value={pick.password}
          onChange={(e) => setPick({ password: e.target.value })}
          aria-label={t("recording.meet_lark_password")}
          placeholder={t("recording.meet_lark_password")}
          autoComplete="off"
          spellCheck={false}
          className="h-9 w-full rounded-control bg-field px-3 text-meta text-ink outline-none placeholder:text-ink-3"
        />
      </DisclosureBody>
    </section>
  );
}

/** Reads a waiting join again every 15 seconds while the page shows, and at once when it is shown again (or when it
 *  was restored after a reload and not read since). */
function useWaitingPoll(join: LarkJoinView) {
  const waiting = join.phase === "waiting" && Boolean(join.recordingId);
  useEffect(() => {
    if (!waiting) return;
    const readAt = larkState().join?.readAt ?? 0;
    if (Date.now() - readAt > WAITING_POLL_MS && document.visibilityState === "visible") void pollLark();
    let timer: ReturnType<typeof setTimeout>;
    const tick = () => {
      if (document.visibilityState === "visible") void pollLark();
      timer = setTimeout(tick, WAITING_POLL_MS);
    };
    timer = setTimeout(tick, WAITING_POLL_MS);
    const shown = () => document.visibilityState === "visible" && void pollLark();
    document.addEventListener("visibilitychange", shown);
    return () => {
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", shown);
    };
  }, [waiting, join.recordingId]);
}

function openRecording(id: string) {
  leaveLark();
  navigate(`/kb/recordings/${id}`);
}

/** The card in the quick start's place while Persona joins, is in, waits for, or couldn't join the meeting. */
export function LarkJoinCard({ join, onRecordHere }: { join: LarkJoinView; onRecordHere: () => void }) {
  useWaitingPoll(join);
  const { phase, recordingId, joinedAt } = join;
  useEffect(() => {
    if (phase !== "joined" || !recordingId || !joinedAt) return;
    const since = Date.now() - joinedAt;
    if (since > OPEN_WITHIN_MS) return;
    const timer = setTimeout(() => openRecording(recordingId), Math.max(0, OPEN_AFTER_MS - since));
    return () => clearTimeout(timer);
  }, [phase, recordingId, joinedAt]);
  const digits = join.request.meeting_no.replace(/\D/g, "");
  const name = join.title.trim() || t("recording.meet_lark_number_title", { number: digits.length === 9 ? groupDigits(digits) : join.request.meeting_no });
  const words =
    phase === "joining" ? t("recording.meet_lark_joining")
      : phase === "joined" ? t("recording.meet_lark_joined")
        : phase === "waiting" ? join.message || t("recording.meet_lark_waiting")
          : t("recording.meet_lark_failed_title");
  return (
    <section data-testid="lark-join" data-phase={phase} className="flex flex-col gap-3 rounded-card bg-surface p-4 shadow-card">
      <div className="flex min-w-0 items-start gap-3">
        <StatusMark phase={phase} />
        <div className="min-w-0 flex-1">
          <div className="truncate text-card-title font-semibold text-ink">{name}</div>
          <p role="status" className={cx("mt-0.5 text-meta", phase === "failed" ? "text-orange" : "text-ink-2")}>{words}</p>
        </div>
      </div>
      {phase === "joined" && (
        <div className="flex flex-wrap gap-2">
          {recordingId && (
            <Button tone="secondary" testId="lark-open" onClick={() => openRecording(recordingId)}>{t("recording.meet_now_open")}</Button>
          )}
          <Button tone="quiet" testId="lark-another" onClick={leaveLark}>{t("recording.meet_another")}</Button>
        </div>
      )}
      {phase === "waiting" && <Waiting join={join} />}
      {phase === "failed" && <Failed join={join} onRecordHere={onRecordHere} />}
    </section>
  );
}

function StatusMark({ phase }: { phase: LarkJoinView["phase"] }) {
  return (
    <span aria-hidden className={cx("flex size-9 shrink-0 items-center justify-center rounded-full", phase === "failed" ? "bg-orange-tint text-orange" : "bg-field text-ink-2")}>
      {phase === "joining" ? (
        <Spinner size={16} />
      ) : phase === "joined" ? (
        <span className="size-2.5 rounded-full bg-red" />
      ) : phase === "waiting" ? (
        <Icon name="clock" size={17} />
      ) : (
        <Icon name="warning" size={17} />
      )}
    </span>
  );
}

function Waiting({ join }: { join: LarkJoinView }) {
  const giveUp = join.giveUpAt ? clock(join.giveUpAt) : "";
  return (
    <>
      {giveUp && <p className="text-label text-ink-3">{t("recording.meet_lark_gives_up", { time: giveUp })}</p>}
      <div className="flex flex-wrap gap-2">
        <Button
          tone="secondary"
          icon="x"
          busy={join.cancelling}
          testId="lark-cancel"
          onClick={() => void cancelLark().then((done) => done || toast(t("recording.meet_lark_cancel_failed"), "error"))}
        >
          {t("recording.meet_cancel")}
        </Button>
      </div>
    </>
  );
}

function Failed({ join, onRecordHere }: { join: LarkJoinView; onRecordHere: () => void }) {
  const [password, setPassword] = useState("");
  const [enabling, setEnabling] = useState(false);
  const reason = join.reason;
  const asksPassword = Boolean(reason && ASKS_PASSWORD.has(reason));
  const retry = !join.note && !(reason && NO_RETRY.has(reason));
  const permissions = reason === "no_permission";
  const message = join.message
    || (join.note === "off" ? t("recording.meet_lark_off") : join.note === "forbidden" ? t("recording.meet_lark_forbidden") : t("recording.meet_lark_failed"));
  const enable = async () => {
    setEnabling(true);
    try {
      const res = await configureBotMeeting();
      const link = safeWebURL(res.apply_url, true);
      if (link) window.open(link, "_blank", "noopener,noreferrer");
      if (res.ok) toast(t("settings-feishubot.meetings_configure_ok"), "ok");
      else if (!link) toast(res.reason?.trim() || t("recording.meet_lark_permissions_failed"), "error");
    } catch (e) {
      toast(t("settings-feishubot.meetings_configure_failed", { error: errorText(e) }), "error");
    } finally {
      setEnabling(false);
    }
  };
  return (
    <>
      <p data-testid="lark-message" className="text-meta leading-relaxed text-ink">{message}</p>
      {asksPassword && (
        <input
          data-testid="lark-retry-password"
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          onKeyDown={(e) => e.key === "Enter" && password.trim() && void retryLark(password)}
          aria-label={t("recording.meet_lark_password")}
          placeholder={t("recording.meet_lark_password")}
          autoComplete="off"
          spellCheck={false}
          autoFocus
          className="h-9 rounded-control bg-field px-3 text-meta text-ink outline-none placeholder:text-ink-3"
        />
      )}
      <div className="flex flex-wrap items-center gap-2">
        {permissions && (
          <Button tone="primary" busy={enabling} testId="lark-permissions" onClick={() => void enable()}>
            {t("settings-feishubot.meetings_configure_button")}
          </Button>
        )}
        {retry && (
          <Button
            tone={permissions ? "secondary" : "primary"}
            icon="retry"
            testId="lark-retry"
            disabled={asksPassword && !password.trim()}
            onClick={() => void retryLark(asksPassword ? password : undefined)}
          >
            {t("recording.meet_lark_try_again")}
          </Button>
        )}
        <Button tone="quiet" testId="lark-back" onClick={leaveLark}>{t("recording.meet_lark_choose_another")}</Button>
      </div>
      <div className="-mx-4 border-t border-line" />
      <Button tone="secondary" icon="mic" testId="lark-record-here" onClick={onRecordHere} className="h-9 w-full">
        {t("recording.meet_lark_record_here")}
      </Button>
    </>
  );
}
