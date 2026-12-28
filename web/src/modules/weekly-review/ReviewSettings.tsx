// Settings › Integrations › Weekly review (docs/assistant/weekly-review.md "Settings"): whether Persona prepares a review on its own
// each week and when, what it may read, Review my week, and the past reviews. Off by default; every change is the whole
// settings object, saved at once (the hub answers the settings now in force).
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { moduleOn, useModuleStates, type ModuleSettingsProps } from "../../core/module-host";
import { formatLocale, t } from "../../i18n";
import { credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { navigate } from "../../lib/router";
import { Button, Loading, Pill, toast } from "../../ui/atoms";
import { Group, Row, RowFailed, settingsInputClass, Switch } from "../../views/settings/SettingsParts";
import { WEEKLY_REVIEW_CALL_MODES, type WeeklyReviewCallMode, type WeeklyReviewSettings, type WeeklyReviewSummary } from "../../lib/weekly-review-wire";
import { getReviewSettings, listReviews, putReviewSettings, reviewPath, startReview } from "./api";

/** Monday first, as the hub numbers them (1 Monday … 7 Sunday). */
const WEEKDAYS = [1, 2, 3, 4, 5, 6, 7];

export function ReviewSettings({ manager }: ModuleSettingsProps) {
  useModuleStates();
  const active = moduleOn("weekly-review", undefined, manager);
  return (
    <div>
      {active && <ReviewOptions key={`options:${manager ?? ""}`} manager={manager} />}
      <PastReviews key={`past:${manager ?? ""}`} canStart={active} manager={manager} />
    </div>
  );
}

function ReviewOptions({ manager }: { manager?: string }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [optionsState, setOptionsState] = useState<{
    owner: string;
    value: WeeklyReviewSettings | null;
    failed: string | null;
    busy: boolean;
  }>({ owner, value: null, failed: null, busy: false });
  const [round, setRound] = useState(0);
  const alive = useRef(true);
  const epochRef = useRef(0);
  const readSeqRef = useRef(0);
  const savingEpochRef = useRef<number | null>(null);

  const value = optionsState.owner === owner ? optionsState.value : null;
  const failed = optionsState.owner === owner ? optionsState.failed : null;
  const busy = optionsState.owner === owner ? optionsState.busy : false;
  const setFailed = (next: string | null) =>
    setOptionsState((prev) =>
      prev.owner === owner ? { ...prev, failed: next } : { owner, value: null, failed: next, busy: false },
    );

  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
      epochRef.current += 1;
      readSeqRef.current += 1;
      savingEpochRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    epochRef.current += 1;
    readSeqRef.current += 1;
    savingEpochRef.current = null;
    setOptionsState({ owner, value: null, failed: null, busy: false });
  }, [owner, manager]);

  useEffect(() => {
    const requestOwner = owner;
    const epoch = epochRef.current;
    const seq = ++readSeqRef.current;
    const current = () =>
      alive.current && epochRef.current === epoch && readSeqRef.current === seq && credentialOwner() === requestOwner;
    getReviewSettings(manager).then(
      (v) => {
        if (!current()) return;
        setOptionsState((prev) => ({
          owner: requestOwner,
          value: v,
          failed: null,
          busy: prev.owner === requestOwner ? prev.busy : false,
        }));
      },
      (e: unknown) => {
        if (!current()) return;
        setOptionsState((prev) => ({
          owner: requestOwner,
          value: prev.owner === requestOwner ? prev.value : null,
          failed: errorText(e),
          busy: prev.owner === requestOwner ? prev.busy : false,
        }));
      },
    );
    return () => {
      if (readSeqRef.current === seq) readSeqRef.current += 1;
    };
  }, [round, manager, owner]);

  const save = async (next: WeeklyReviewSettings) => {
    const requestOwner = owner;
    const epoch = epochRef.current;
    if (savingEpochRef.current === epoch || credentialOwner() !== requestOwner) return;
    const before = value;
    const current = () => alive.current && epochRef.current === epoch && credentialOwner() === requestOwner;
    savingEpochRef.current = epoch;
    readSeqRef.current += 1;
    setOptionsState({ owner: requestOwner, value: next, failed: null, busy: true }); // shown at once; put back if the hub refuses it
    try {
      const saved = await putReviewSettings(next, manager);
      if (current()) {
        setOptionsState((prev) => ({
          owner: requestOwner,
          value: saved,
          failed: null,
          busy: prev.owner === requestOwner ? prev.busy : false,
        }));
      }
    } catch (e) {
      if (current()) {
        setOptionsState((prev) => ({
          owner: requestOwner,
          value: before,
          failed: prev.owner === requestOwner ? prev.failed : null,
          busy: prev.owner === requestOwner ? prev.busy : false,
        }));
        toast(t("weekly-review.save_failed", { error: errorText(e) }), "error");
      }
    } finally {
      if (savingEpochRef.current === epoch) {
        savingEpochRef.current = null;
        if (current()) {
          setOptionsState((prev) => (prev.owner === requestOwner ? { ...prev, busy: false } : prev));
        }
      }
    }
  };

  return (
    <>
      <p className="mb-4 px-1 text-meta text-ink-2">{t("weekly-review.settings_intro")}</p>
      {failed ? (
        <Group title={t("weekly-review.settings_group")}>
          <RowFailed text={t("weekly-review.load_failed", { error: failed })} retry={t("weekly-review.retry")} onRetry={() => { setFailed(null); setRound((n) => n + 1); }} />
        </Group>
      ) : !value ? (
        <Loading />
      ) : (
        <>
          <Group title={t("weekly-review.settings_group")} footer={t("weekly-review.enabled_hint")}>
            <Row label={t("weekly-review.enabled")}>
              <Switch on={value.enabled} disabled={busy} label={t("weekly-review.enabled")} onChange={(on) => void save({ ...value, enabled: on })} />
            </Row>
            <Row label={t("weekly-review.weekday")}>
              <select className={settingsInputClass} value={value.weekday} disabled={busy || !value.enabled} aria-label={t("weekly-review.weekday")}
                onChange={(e) => void save({ ...value, weekday: Number(e.target.value) })}>
                {WEEKDAYS.map((d) => <option key={d} value={d}>{weekdayName(d)}</option>)}
              </select>
            </Row>
            <Row label={t("weekly-review.time")}>
              <input className={settingsInputClass} type="time" value={value.time} disabled={busy || !value.enabled} aria-label={t("weekly-review.time")}
                onChange={(e) => { if (/^\d{2}:\d{2}$/.test(e.target.value)) void save({ ...value, time: e.target.value }); }} />
            </Row>
          </Group>
          <Group title={t("weekly-review.sources_group")} footer={t("weekly-review.sources_hint")}>
            <Row label={t("weekly-review.source_todos")} hint={t("weekly-review.source_todos_hint")}>
              <Switch on={value.sources.todos} disabled={busy} label={t("weekly-review.source_todos")} onChange={(on) => void save({ ...value, sources: { ...value.sources, todos: on } })} />
            </Row>
            <Row label={t("weekly-review.source_assistant")} hint={t("weekly-review.source_assistant_hint")}>
              <Switch on={value.sources.assistant} disabled={busy} label={t("weekly-review.source_assistant")} onChange={(on) => void save({ ...value, sources: { ...value.sources, assistant: on } })} />
            </Row>
            <Row label={t("weekly-review.source_conversations")} hint={t("weekly-review.source_conversations_hint")}>
              <Switch on={value.sources.conversations} disabled={busy} label={t("weekly-review.source_conversations")} onChange={(on) => void save({ ...value, sources: { ...value.sources, conversations: on } })} />
            </Row>
            <Row label={t("weekly-review.source_agents")} hint={t("weekly-review.source_agents_hint")}>
              <Switch on={value.sources.agents} disabled={busy} label={t("weekly-review.source_agents")} onChange={(on) => void save({ ...value, sources: { ...value.sources, agents: on } })} />
            </Row>
            <Row label={t("weekly-review.source_chats")} hint={t("weekly-review.source_chats_hint")}>
              <Switch on={value.sources.chats} disabled={busy} label={t("weekly-review.source_chats")} onChange={(on) => void save({ ...value, sources: { ...value.sources, chats: on } })} />
            </Row>
            <Row label={t("weekly-review.source_knowledge")} hint={t("weekly-review.source_knowledge_hint")}>
              <Switch on={value.sources.knowledge} disabled={busy} label={t("weekly-review.source_knowledge")} onChange={(on) => void save({ ...value, sources: { ...value.sources, knowledge: on } })} />
            </Row>
          </Group>
          {/* the meeting's call (#19127): only where the hub's settings carry a mode this app knows, since a module from
              before refuses a PUT with a field it does not know, and a newer mode would read as one it is not */}
          {value.call !== undefined && WEEKLY_REVIEW_CALL_MODES.includes(value.call) && (
            <Group title={t("weekly-review.call_group")} footer={t("weekly-review.call_hint")}>
              <Row label={t("weekly-review.call_label")}>
                <select className={settingsInputClass} value={value.call} disabled={busy} aria-label={t("weekly-review.call_label")} data-testid="weekly-review-call-mode"
                  onChange={(e) => void save({ ...value, call: e.target.value as WeeklyReviewCallMode })}>
                  <option value="ring">{t("weekly-review.call_ring")}</option>
                  <option value="notify">{t("weekly-review.call_notify")}</option>
                </select>
              </Row>
            </Group>
          )}
        </>
      )}
    </>
  );
}

/** Review my week, then the kept reviews, newest first; each opens its presenter. */
function PastReviews({ canStart, manager }: { canStart: boolean; manager?: string }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [pastState, setPastState] = useState<{
    owner: string;
    list: WeeklyReviewSummary[] | null;
    failed: string | null;
    starting: boolean;
  }>({ owner, list: null, failed: null, starting: false });
  const [round, setRound] = useState(0);
  const alive = useRef(true);
  const epochRef = useRef(0);
  const readSeqRef = useRef(0);
  const startingEpochRef = useRef<number | null>(null);

  const list = pastState.owner === owner ? pastState.list : null;
  const failed = pastState.owner === owner ? pastState.failed : null;
  const starting = pastState.owner === owner ? pastState.starting : false;
  const setFailed = (next: string | null) =>
    setPastState((prev) =>
      prev.owner === owner ? { ...prev, failed: next } : { owner, list: null, failed: next, starting: false },
    );

  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
      epochRef.current += 1;
      readSeqRef.current += 1;
      startingEpochRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    epochRef.current += 1;
    readSeqRef.current += 1;
    startingEpochRef.current = null;
    setPastState({ owner, list: null, failed: null, starting: false });
  }, [owner, manager]);

  useEffect(() => {
    const requestOwner = owner;
    const epoch = epochRef.current;
    const seq = ++readSeqRef.current;
    const current = () =>
      alive.current && epochRef.current === epoch && readSeqRef.current === seq && credentialOwner() === requestOwner;
    listReviews(manager).then(
      (v) => {
        if (!current()) return;
        setPastState((prev) => ({
          owner: requestOwner,
          list: v.reviews ?? [],
          failed: null,
          starting: prev.owner === requestOwner ? prev.starting : false,
        }));
      },
      (e: unknown) => {
        if (!current()) return;
        setPastState((prev) => ({
          owner: requestOwner,
          list: prev.owner === requestOwner ? prev.list : null,
          failed: errorText(e),
          starting: prev.owner === requestOwner ? prev.starting : false,
        }));
      },
    );
    return () => {
      if (readSeqRef.current === seq) readSeqRef.current += 1;
    };
  }, [round, manager, owner]);

  const start = async () => {
    const requestOwner = owner;
    const epoch = epochRef.current;
    if (startingEpochRef.current === epoch || credentialOwner() !== requestOwner) return;
    const current = () => alive.current && epochRef.current === epoch && credentialOwner() === requestOwner;
    startingEpochRef.current = epoch;
    setPastState((prev) =>
      prev.owner === requestOwner ? { ...prev, starting: true } : { owner: requestOwner, list: null, failed: null, starting: true },
    );
    try {
      const r = await startReview(manager);
      if (current()) navigate(reviewPath(r.id, manager));
    } catch (e) {
      if (current()) toast(t("weekly-review.start_failed", { error: errorText(e) }), "error");
    } finally {
      if (startingEpochRef.current === epoch) {
        startingEpochRef.current = null;
        if (current()) {
          setPastState((prev) => (prev.owner === requestOwner ? { ...prev, starting: false } : prev));
        }
      }
    }
  };
  return (
    <Group title={t("weekly-review.past_group")} right={canStart && <Button tone="primary" icon="play" busy={starting} onClick={() => void start()}>{t("weekly-review.review_now")}</Button>}>
      {failed ? (
        <RowFailed text={t("weekly-review.load_failed", { error: failed })} retry={t("weekly-review.retry")} onRetry={() => { setFailed(null); setRound((n) => n + 1); }} />
      ) : !list ? (
        <div className="px-4 py-3"><Loading /></div>
      ) : list.length === 0 ? (
        <p className="px-4 py-3 text-meta text-ink-3">{t("weekly-review.none_yet")}</p>
      ) : (
        list.map((r) => (
          <Row key={r.id} label={r.title} hint={rangeText(r.from, r.to)} onClick={() => navigate(reviewPath(r.id, manager))}>
            {r.state === "preparing" && <Pill tone="accent" size="sm">{t("weekly-review.state_preparing")}</Pill>}
            {r.state === "failed" && <Pill tone="red" size="sm">{t("weekly-review.state_failed")}</Pill>}
          </Row>
        ))
      )}
    </Group>
  );
}

/** Weekday d (1 Monday … 7 Sunday) in the interface language; 2024-01-01 was a Monday. */
function weekdayName(d: number): string {
  return new Intl.DateTimeFormat(formatLocale(), { weekday: "long", timeZone: "UTC" }).format(new Date(Date.UTC(2024, 0, d)));
}

/** The window as its dates, the last inclusive (the day of its last instant: `to` is exclusive). */
function rangeText(from: string, to: string): string {
  const f = new Date(from);
  const e = new Date(new Date(to).getTime() - 1);
  if (Number.isNaN(f.getTime()) || Number.isNaN(e.getTime())) return "";
  const day = new Intl.DateTimeFormat(formatLocale(), { month: "short", day: "numeric" });
  return t("weekly-review.window", { from: day.format(f), to: day.format(e) });
}
