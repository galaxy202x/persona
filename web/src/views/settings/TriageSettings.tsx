// Settings › Session triage (docs/assistant/agent-work.md "Switches"): when an agent stops, the hub can read its last reply and say whether it is
// done or what it waits for, and act on it. All off until turned on here: the triage calls a model on every stopped
// turn, and "Auto-continue" / "Wake on schedule" run a turn of the agent on its own model. Saved on the hub (PUT /agents/triage), so it is
// the same on every device.
// A read that fails is not "all off" (#4491): the switches are PUT as a whole set, so drawing them off and letting one be
// flipped would write off over every other switch the hub has on. Until the hub answers there are no switches, only
// "Loading" or why it could not read them and "Retry". A hub with no such route (404) is older than the triage: it says so,
// without a "Retry" that could not help (iOS / Android do the same).
// "Remind when seen, unanswered" (#5096) is rule-based and spends no tokens: on unless the hub says false, and not tied to the main switch.
import { useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { tRich } from "../../i18n/rich";
import { api, ApiError, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import type { TriageSwitches } from "../../lib/types";
import { Button, Loading, toast } from "../../ui/atoms";
import { CompactRowHints, Group, Row, Switch } from "./SettingsParts";
import { TriageExample } from "./TriageExamples";

const FOLLOW_UP = ["decide", "auto_continue", "wake", "tool_loop", "closeout", "closeout_ask"] as const;

const OFF: TriageSwitches = { enabled: false, auto_continue: false, wake: false, decide: false };

function isTriageSwitches(v: unknown): v is TriageSwitches {
  return Boolean(v) && typeof v === "object" && !Array.isArray(v)
    && typeof (v as TriageSwitches).enabled === "boolean";
}

// the hub's default wait before Remind When Seen, Unanswered (assistant/agents_reply.go), when it does not send its own
const REPLY_REMINDER_MINUTES = 30;

/** Remind When Seen, Unanswered is on unless the hub stored it off (absent: on). */
export function replyReminderOn(sw: Pick<TriageSwitches, "reply_reminder">): boolean {
  return sw.reply_reminder !== false;
}

export function TriageSettings({ onModel }: { onModel?: () => void }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [reload, setReload] = useState(0);
  const loadKey = JSON.stringify([owner, reload]);
  const [renderedLoad, setRenderedLoad] = useState(loadKey);
  const [sw, setSw] = useState<TriageSwitches | null>(null);
  const [error, setError] = useState("");
  const [unsupported, setUnsupported] = useState(false);
  const [busy, setBusy] = useState(false);
  const followUpId = useId();
  const reminderId = useId();

  if (renderedLoad !== loadKey) {
    setRenderedLoad(loadKey);
    setSw(null);
    setError("");
    setUnsupported(false);
    setBusy(false);
  }
  const activeSw = renderedLoad === loadKey ? sw : null;
  const activeError = renderedLoad === loadKey ? error : "";
  const activeUnsupported = renderedLoad === loadKey ? unsupported : false;
  const activeBusy = renderedLoad === loadKey ? busy : false;

  const mountedRef = useRef(false);
  const viewEpochRef = useRef(0);
  const busyRef = useRef(false);
  const getCtrlRef = useRef<AbortController | null>(null);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      viewEpochRef.current++;
      busyRef.current = false;
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    viewEpochRef.current++;
    busyRef.current = false;
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    return () => {
      viewEpochRef.current++;
      busyRef.current = false;
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, [loadKey, owner]);

  useEffect(() => {
    if (credentialOwner() !== owner) return;
    const started = viewEpochRef.current;
    const ac = new AbortController();
    getCtrlRef.current = ac;
    const current = () =>
      !ac.signal.aborted &&
      mountedRef.current &&
      started === viewEpochRef.current &&
      credentialOwner() === owner;

    api<TriageSwitches>("/agents/triage", { signal: ac.signal })
      .then((r) => {
        if (!current()) return;
        if (!isTriageSwitches(r)) {
          setError(errorText(new ApiError(502, "", {}, false)));
          return;
        }
        setSw({ ...OFF, ...r });
      })
      .catch((e) => {
        if (!current()) return;
        if (e instanceof ApiError && e.status === 404) setUnsupported(true);
        else setError(errorText(e));
      })
      .finally(() => {
        if (getCtrlRef.current === ac) getCtrlRef.current = null;
      });
    return () => {
      ac.abort();
      if (getCtrlRef.current === ac) getCtrlRef.current = null;
    };
  }, [loadKey, owner]);

  const change = async (next: TriageSwitches) => {
    if (busyRef.current || !activeSw || credentialOwner() !== owner) return;
    const started = viewEpochRef.current;
    const targetOwner = owner;
    const before = activeSw;
    const current = () =>
      mountedRef.current &&
      started === viewEpochRef.current &&
      credentialOwner() === targetOwner;

    busyRef.current = true;
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    setSw(next);
    setBusy(true);
    try {
      const reply = await api<TriageSwitches>("/agents/triage", { method: "PUT", json: next });
      if (!current()) return;
      if (!isTriageSwitches(reply)) throw new ApiError(502, "", {}, false);
      setSw({ ...OFF, ...reply });
    } catch (e) {
      if (!current()) return;
      setSw(before);
      toast(t("settings-triagesettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      if (started === viewEpochRef.current && credentialOwner() === targetOwner) {
        busyRef.current = false;
        if (mountedRef.current) setBusy(false);
      }
    }
  };
  const flip = (k: "enabled" | "reply_reminder" | (typeof FOLLOW_UP)[number]) => (on: boolean) => activeSw && change({ ...activeSw, [k]: on });
  const reminderMinutes = activeSw?.reply_reminder_minutes || REPLY_REMINDER_MINUTES;

  return (
    <Group
      anchor="triage"
      title={t("settings-triagesettings.title")}
      footer={
        <>
          {tRich("settings-triagesettings.footer", {
            model: onModel ? (
              <button type="button" onClick={onModel} className="mx-0.5 text-accent hover:underline">
                {t("settings-triagesettings.model_path")}
              </button>
            ) : (
              t("settings-triagesettings.model_path_quoted")
            ),
          })}
        </>
      }
    >
      {!activeSw ? (
        activeUnsupported ? (
          <p className="px-4 py-3 text-[12.5px] text-ink-3">{t("settings-triagesettings.unsupported")}</p>
        ) : activeError ? (
          <div className="flex items-center gap-3 px-4 py-3">
            <p role="alert" className="min-w-0 flex-1 text-[12.5px] text-red">{t("settings-triagesettings.load_failed", { error: activeError })}</p>
            <Button tone="secondary" icon="retry" onClick={() => setReload((n) => n + 1)}>
              {t("settings-triagesettings.retry")}
            </Button>
          </div>
        ) : (
          <div className="px-4 py-3">
            <Loading />
          </div>
        )
      ) : (
        <CompactRowHints.Provider value={false}>
          <div>
            <Row label={t("settings-triagesettings.title")} hint={t("settings-triagesettings.enabled_hint")} wrapLabel wrapHint>
              <Switch on={activeSw.enabled} onChange={flip("enabled")} disabled={activeBusy} label={t("settings-triagesettings.title")} />
            </Row>
            <TriageExample kind="enabled" active={activeSw.enabled} />
          </div>
          <div role="group" aria-labelledby={followUpId}>
            <h3 id={followUpId} className="bg-inset px-4 py-2 text-label font-medium text-ink-2">{t("settings-triage.when_enabled")}</h3>
            <div className="divide-y divide-line">
              {FOLLOW_UP.map((field) => {
                const label = t(`settings-triagesettings.${field}`);
                const on = activeSw[field] === true;
                return (
                  <div key={field}>
                    <Row anchor={`triage-${field.replaceAll("_", "-")}`} label={label} hint={t(`settings-triagesettings.${field}_hint`)} wrapLabel wrapHint>
                      <Switch on={on} onChange={flip(field)} disabled={activeBusy || !activeSw.enabled} label={label} />
                    </Row>
                    <TriageExample kind={field} active={activeSw.enabled && on} />
                  </div>
                );
              })}
            </div>
          </div>
          <div role="group" aria-labelledby={reminderId}>
            <h3 id={reminderId} className="bg-inset px-4 py-2 text-label font-medium text-ink-2">{t("settings-triage.independent")}</h3>
            <Row anchor="triage-reply-reminder" label={t("settings-triagesettings.reply_reminder")} hint={t("settings-triagesettings.reply_reminder_hint", { minutes: reminderMinutes })} wrapLabel wrapHint>
              <Switch on={replyReminderOn(activeSw)} onChange={flip("reply_reminder")} disabled={activeBusy} label={t("settings-triagesettings.reply_reminder")} />
            </Row>
            <TriageExample kind="reply_reminder" active={replyReminderOn(activeSw)} minutes={reminderMinutes} />
          </div>
        </CompactRowHints.Provider>
      )}
    </Group>
  );
}
