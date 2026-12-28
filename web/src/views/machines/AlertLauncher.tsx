// The alert sheet's section for launchers that fail on a computer (#8037, docs/server/launcher-health.md): each failing
// or blocked one (what kind of failure, its error line, when it was checked, how many starts failed, a usage limit's
// reset), the ones that work there as alternatives, and Test again (the hub's own check of that launcher on that
// computer; the new record shows in place). The hub has no per-computer default launcher to switch, so the way to use
// another one is Settings › Models, which this links to.
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { formatDate, t } from "../../i18n";
import { api, credentialOwner, enc, errorText, subscribeCredentialOwner } from "../../lib/api";
import { channelLabel } from "../../lib/execution";
import { blockReason } from "../../lib/launcher-health";
import { launcherBlockedReason, launcherErrorText, launcherFailing, launcherNotLoggedIn, type LauncherHealthRecord } from "../../lib/machine-alerts";
import { providerTitle } from "../../lib/provider-names";
import { relativeTime } from "../../lib/relative-time";
import { navigate } from "../../lib/router";
import type { Launcher, Machine } from "../../lib/types";
import { Button, cx, Pill } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { settingsHref } from "../../lib/settings-href";
import { DiagnosisLoading, SheetPart } from "./AlertParts";

/** What kind of failure a record is, in a line (lib/launcher-health.ts's words where they fit). */
export function failureKind(kind: string | undefined): string {
  if (kind === "usage_limit") return t("machines-alerts.launcher_usage_limit");
  if (kind === "onboarding") return t("machines-alerts.launcher_onboarding");
  if (kind === "not_logged_in") return t("machines-alerts.launcher_not_logged_in");
  return blockReason(kind ?? "");
}

function recordTitle(r: LauncherHealthRecord, list: Launcher[] | null | undefined): string {
  if (r.channel) {
    if (r.channel_kind === "native") return channelLabel(undefined, r.channel);
    const found = list?.find((l) => l.name === r.launcher || l.name === r.channel);
    if (found) return providerTitle(found);
    return r.channel;
  }
  return providerTitle(list?.find((l) => l.name === r.launcher) ?? { name: r.launcher });
}

export function LauncherSection({ machine, records, onRecords, onReload }: { machine: Machine; records: readonly LauncherHealthRecord[]; onRecords: (records: LauncherHealthRecord[]) => void; onReload?: () => void }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = JSON.stringify([machine.id, owner]);
  const mine = records.filter((r) => r.machine === machine.id);
  const failing = mine.filter(launcherFailing);
  const notLoggedIn = mine.filter(launcherNotLoggedIn);
  const [renderedScope, setRenderedScope] = useState(scopeKey);
  const [list, setList] = useState<Launcher[] | null | undefined>(undefined);
  const [checking, setChecking] = useState("");
  const [checked, setChecked] = useState<Record<string, string>>({});

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setList(undefined);
    setChecking("");
    setChecked({});
  }
  const activeList = renderedScope === scopeKey ? list : undefined;
  const activeChecking = renderedScope === scopeKey ? checking : "";
  const activeChecked = renderedScope === scopeKey ? checked : {};

  const mountedRef = useRef(false);
  const scopeEpochRef = useRef(0);
  const checkingRef = useRef("");
  const getCtrlRef = useRef<AbortController | null>(null);
  const onRecordsRef = useRef(onRecords);
  const onReloadRef = useRef(onReload);
  useLayoutEffect(() => {
    onRecordsRef.current = onRecords;
    onReloadRef.current = onReload;
  });

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current++;
      checkingRef.current = "";
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    scopeEpochRef.current++;
    checkingRef.current = "";
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    return () => {
      scopeEpochRef.current++;
      checkingRef.current = "";
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, [scopeKey]);

  useEffect(() => {
    if (credentialOwner() !== owner) return;
    const started = scopeEpochRef.current;
    const ac = new AbortController();
    getCtrlRef.current = ac;
    const current = () =>
      !ac.signal.aborted &&
      mountedRef.current &&
      started === scopeEpochRef.current &&
      credentialOwner() === owner;

    api<{ launchers?: Launcher[] }>(`/machines/${enc(machine.id)}/launchers`, { signal: ac.signal })
      .then(
        (r) => {
          if (current()) setList(r.launchers ?? []);
        },
        () => {
          if (current()) setList(null);
        },
      )
      .finally(() => {
        if (getCtrlRef.current === ac) getCtrlRef.current = null;
      });
    return () => {
      ac.abort();
      if (getCtrlRef.current === ac) getCtrlRef.current = null;
    };
  }, [machine.id, owner, scopeKey]);

  const unavailable = new Set([...failing, ...notLoggedIn].map((r) => r.launcher));
  const healthy = (activeList ?? []).filter((l) => !unavailable.has(l.name) && (!l.health || (!launcherFailing(l.health) && !launcherNotLoggedIn(l.health))));

  const testAgain = async (launcher: string) => {
    if (checkingRef.current || !machine.online || credentialOwner() !== owner) return;
    const started = scopeEpochRef.current;
    const targetMachine = machine.id;
    const targetOwner = owner;
    const deliverRecords = onRecordsRef.current;
    const deliverReload = onReloadRef.current;
    const sameOwner = () => credentialOwner() === targetOwner;
    const currentView = () => mountedRef.current && started === scopeEpochRef.current && sameOwner();

    checkingRef.current = launcher;
    setChecking(launcher);
    try {
      const r = await api<{ records?: LauncherHealthRecord[] }>(
        `/launchers/health/check?machine=${enc(targetMachine)}&launcher=${enc(launcher)}`,
        { method: "POST", timeout: 180_000 },
      );
      if (!sameOwner()) return;
      const got = (r.records ?? []).filter((x) => x.launcher === launcher);
      deliverRecords(got);
      // No record for it (#14534): the one shown may be gone or newer on the hub, so the sheet shows what it holds now.
      if (!got.length) deliverReload?.();
      if (!currentView()) return;
      const now = got[0];
      setChecked((c) => ({
        ...c,
        [launcher]: !now
          ? t("machines-alerts.launcher_no_result")
          : launcherFailing(now)
            ? t("machines-alerts.launcher_still_failing")
            : launcherNotLoggedIn(now)
              ? t("machines-alerts.launcher_still_not_logged_in")
              : t("machines-alerts.launcher_works"),
      }));
    } catch (e) {
      if (currentView()) {
        setChecked((c) => ({ ...c, [launcher]: t("machines-alerts.launcher_check_failed", { error: errorText(e) }) }));
      }
    } finally {
      if (started === scopeEpochRef.current && sameOwner()) {
        checkingRef.current = "";
        if (mountedRef.current) setChecking("");
      }
    }
  };

  return (
    <>
      <SheetPart part="what">
        {!failing.length && <p className="text-meta text-ink-2">{t("machines-alerts.launcher_all_ok")}</p>}
        <ul className="space-y-2" data-testid="failing-launchers">
          {failing.map((r) => (
            <li key={r.channel || r.launcher} className="rounded-control bg-field px-3 py-2" data-launcher={r.launcher} data-channel={r.channel} data-state={r.state}>
              <div className="flex items-center gap-2">
                <Icon name="terminal" size={13} className={r.state === "blocked" ? "text-red" : "text-orange"} />
                <span className="min-w-0 flex-1 truncate text-meta font-medium text-ink">{recordTitle(r, activeList)}</span>
                <span className="shrink-0 text-submeta text-ink-2">{r.state === "blocked" ? t("machines-alerts.launcher_blocked") : t("machines-alerts.launcher_failing")}</span>
              </div>
              <p className="mt-0.5 text-meta text-ink-2">{failureKind(r.kind)}</p>
              {launcherErrorText(r) && <p className="mt-0.5 line-clamp-3 break-words font-mono text-submeta text-ink-3" title={launcherErrorText(r)}>{launcherErrorText(r)}</p>}
              {(r.endpoints?.length ?? 0) > 0 && (
                <div className="mt-1 flex flex-wrap gap-1" data-testid="endpoint-health-list">
                  {r.endpoints!.map((ep) => (
                    <Pill key={ep.protocol} size="sm" tone={ep.state === "ok" ? "green" : launcherFailing(ep) ? "red" : undefined}>
                      {ep.protocol} · {ep.state === "ok" ? t("machines-alerts.launcher_ok") : t("machines-alerts.launcher_failing")}
                    </Pill>
                  ))}
                </div>
              )}
              <p className="mt-1 text-submeta text-ink-3 tabular-nums">
                {[
                  r.checked_at && t("machines-alerts.launcher_checked", { time: relativeTime(r.checked_at) }),
                  (r.fails ?? 0) > 0 && t("machines-alerts.launcher_fails", { count: r.fails ?? 0 }),
                  r.resets_at && t("machines-alerts.launcher_resets", { time: formatDate(Date.parse(r.resets_at), { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }) }),
                ].filter(Boolean).join(" · ")}
              </p>
              {launcherBlockedReason(r) && <p className="mt-0.5 text-submeta text-ink-3">{launcherBlockedReason(r)}</p>}
              <div className="mt-1.5 flex flex-wrap items-center gap-2">
                <Button size="sm" icon="retry" busy={activeChecking === r.launcher} disabled={!!activeChecking || !machine.online} onClick={() => void testAgain(r.launcher)} testId="test-again">
                  {t("machines-alerts.test_again")}
                </Button>
                {activeChecked[r.launcher] && <span className="text-submeta text-ink-2" role="status">{activeChecked[r.launcher]}</span>}
              </div>
            </li>
          ))}
        </ul>
        {notLoggedIn.length > 0 && (
          <div className="mt-3" data-testid="not-logged-in-channels">
            <h4 className="mb-1.5 text-submeta font-medium text-ink-3">{t("machines-alerts.launcher_not_logged_in_section")}</h4>
            <ul className="space-y-1.5">
              {notLoggedIn.map((r) => (
                <li key={r.channel || r.launcher} className="rounded-control bg-field px-3 py-2" data-launcher={r.launcher} data-channel={r.channel} data-state={r.state}>
                  <div className="flex items-center gap-2">
                    <span className="min-w-0 flex-1 truncate text-meta font-medium text-ink">{recordTitle(r, activeList)}</span>
                    <Pill size="sm">{t("machines-alerts.launcher_not_logged_in")}</Pill>
                  </div>
                  <p className="mt-0.5 text-submeta text-ink-3">{t("machines-alerts.launcher_not_logged_in_hint")}</p>
                </li>
              ))}
            </ul>
          </div>
        )}
      </SheetPart>
      <SheetPart part="why">
        <p className="text-meta leading-relaxed text-ink-2">{t("machines-alerts.launcher_why")}</p>
      </SheetPart>
      <SheetPart part="do">
        <h4 className="mb-1 text-meta font-medium text-ink">{t("machines-alerts.launcher_alternatives")}</h4>
        {activeList === undefined && <DiagnosisLoading label={t("machines-alerts.launcher_loading")} />}
        {activeList === null && <p className="text-meta text-ink-3">{t("machines-alerts.launcher_list_failed")}</p>}
        {activeList && (healthy.length ? (
          <ul className="flex flex-wrap gap-1.5" data-testid="healthy-launchers">
            {healthy.map((l) => (
              <li key={l.name} className={cx("inline-flex h-6 items-center gap-1 rounded-full bg-field px-2 text-label text-ink")}>
                <Icon name="check" size={11} className="text-green" />
                {providerTitle(l)}
              </li>
            ))}
          </ul>
        ) : (
          <p className="text-meta text-ink-3">{t("machines-alerts.launcher_no_alternative")}</p>
        ))}
        <p className="mt-2 text-submeta text-ink-3">{t("machines-alerts.launcher_switch_note")}</p>
        <div className="mt-1.5">
          <Button size="sm" tone="quiet" icon="sliders" onClick={() => navigate(settingsHref("models", null, false, null, "providers"))}>
            {t("machines-alerts.launcher_settings")}
          </Button>
        </div>
      </SheetPart>
    </>
  );
}
