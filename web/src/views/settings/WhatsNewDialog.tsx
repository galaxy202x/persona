import { useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { getReadSetting, setManualRead } from "../../lib/read-setting";
import { navigate } from "../../lib/router";
import { useStore } from "../../lib/store";
import { Button, Dialog, Loading, toast } from "../../ui/atoms";
import { DisclosureButton, DisclosurePanel } from "../../ui/Disclosure";
import { fadeInStyle } from "../../ui/motion";
import {
  AUTO_POPUP_SETTING, loadChangelog, MANUAL_READ_SETTING, prLink, safeToggle, saveAutoPopupPreference,
  settingsPath, useAutoPopupPreference, type Change, type Changelog, type ChangeKind, type Highlight, type ToggleKey,
} from "./hub-changelog";
import type { ChangelogOpening } from "./open-whats-new";

const pollDelays = [1_000, 2_000, 3_000, 4_000];

function useChangelog(open: boolean, { initial, since, lang }: ChangelogOpening, owner: string) {
  const scopeKey = JSON.stringify([
    open,
    since ?? "",
    lang,
    initial?.head_sha ?? "",
    initial?.since_sha ?? "",
    initial?.locale ?? "",
    initial?.summary_status ?? "",
    initial?.summary_pending ?? false,
    owner,
  ]);
  const [renderedScope, setRenderedScope] = useState<{ key: string; initial: Changelog | undefined }>({
    key: scopeKey,
    initial,
  });
  const [data, setData] = useState<Changelog | null | undefined>(initial);
  const [polling, setPolling] = useState(initial?.summary_pending === true);
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);

  if (renderedScope.key !== scopeKey || renderedScope.initial !== initial) {
    setRenderedScope({ key: scopeKey, initial });
    setData(initial);
    setPolling(initial?.summary_pending === true);
    setFailed(false);
  }

  useEffect(() => {
    if (!open) return;
    const targetOwner = owner;
    const controller = new AbortController();
    const { signal } = controller;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const isCurrent = () => !signal.aborted && credentialOwner() === targetOwner;
    const poll = (current: Changelog, index: number) => {
      if (!isCurrent()) return;
      setPolling(current.summary_pending && index < pollDelays.length);
      if (!current.summary_pending || index >= pollDelays.length) return;
      timer = setTimeout(() => {
        void loadChangelog(since, lang, signal, true).then((next) => {
          if (!isCurrent()) return;
          if (next.head_sha !== current.head_sha || next.since_sha !== current.since_sha || next.locale !== current.locale) {
            setPolling(false);
            return;
          }
          setData(next);
          poll(next, index + 1);
        }, () => poll(current, index + 1));
      }, pollDelays[index]);
    };
    if (initial) poll(initial, 0);
    else void loadChangelog(since, lang, signal).then((result) => {
      if (!isCurrent()) return;
      setData(result);
      poll(result, 0);
    }, (error: unknown) => {
      if (!isCurrent()) return;
      if (error instanceof ApiError && error.status === 404) setData(null);
      else setFailed(true);
    });
    return () => {
      controller.abort();
      clearTimeout(timer);
    };
  }, [open, initial, since, lang, owner, attempt]);

  const retry = () => {
    setFailed(false);
    setAttempt((n) => n + 1);
  };
  return {
    data: renderedScope.key === scopeKey && renderedScope.initial === initial ? data : initial,
    polling: renderedScope.key === scopeKey && renderedScope.initial === initial ? polling : initial?.summary_pending === true,
    failed: renderedScope.key === scopeKey && renderedScope.initial === initial ? failed : false,
    retry,
  };
}

const changeGroups = [
  ["feature", "whats-new.features"],
  ["fix", "whats-new.fixes"],
  ["performance", "whats-new.performance"],
  ["improvement", "whats-new.improvements"],
  ["other", "whats-new.other_changes"],
] as const;

function PRLink({ item }: { item: Change | Highlight }) {
  const link = prLink(item);
  if (!link || item.pr_number === undefined) return null;
  return <a className="touch-hit shrink-0 text-label text-accent-ink underline underline-offset-2"
    href={link} target="_blank" rel="noopener noreferrer"
    aria-label={t("whats-new.pull_request", { number: item.pr_number })}>#{item.pr_number}</a>;
}

function GroupedChanges({ changes, preview = false }: { changes: Change[]; preview?: boolean }) {
  const groups = new Map<ChangeKind | "other", Change[]>();
  for (const change of changes) {
    const kind = changeGroups.find(([name]) => name === change.kind)?.[0] ?? "other";
    const group = groups.get(kind);
    if (group) group.push(change);
    else groups.set(kind, [change]);
  }
  return (
    <div className="space-y-3">
      {changeGroups.map(([kind, label]) => {
        const entries = groups.get(kind);
        if (!entries?.length) return null;
        return <section key={kind}>
          <h3 className="text-meta font-semibold text-ink">{t(label)}</h3>
          <ul className="mt-1 space-y-1">
            {(preview ? entries.slice(0, 2) : entries).map((entry, index) => <li key={index} className="flex items-baseline justify-between gap-3 text-meta text-ink-2">
              <span className="min-w-0 break-words">{entry.title}</span>
              {!preview && <PRLink item={entry} />}
            </li>)}
          </ul>
        </section>;
      })}
    </div>
  );
}

/** Every change behind the shared fold's "Show all N" (docs/design/DESIGN_SYSTEM.md 3.10.1). Under the highlights
 *  the list opens under the button; with no highlights the preview is the list's first rows, so it grows in place and
 *  the button stays its last row. */
function AllChanges({ changes, preview = false }: { changes: Change[]; preview?: boolean }) {
  const [open, setOpen] = useState(false);
  const id = useId();
  const button = <DisclosureButton kind="all" count={changes.length} open={open} onToggle={() => setOpen((o) => !o)}
    controls={id} className="self-start" />;
  if (preview) {
    return (
      <div className="flex min-w-0 flex-col gap-2">
        <div id={id}><GroupedChanges changes={changes} preview={!open} /></div>
        {button}
      </div>
    );
  }
  return (
    <div className="flex min-w-0 flex-col">
      {button}
      <DisclosurePanel open={open} id={id}><GroupedChanges changes={changes} /></DisclosurePanel>
    </div>
  );
}

function Highlights({ items, close, owner, scopeKey }: { items: Highlight[]; close: () => void; owner: string; scopeKey: string }) {
  const preference = useAutoPopupPreference();
  const featureDecisions = useStore((s) => s.assistant?.features);
  const [renderedScope, setRenderedScope] = useState(scopeKey);
  const [undoable, setUndoable] = useState<Partial<Record<ToggleKey, boolean>>>({});
  const [working, setWorking] = useState<{ key: ToggleKey; enabling: boolean }>();
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const activeScopeRef = useRef(scopeKey);
  const pending = useRef(false);

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setUndoable({});
    setWorking(undefined);
  }

  useLayoutEffect(() => {
    if (activeScopeRef.current !== scopeKey) {
      activeScopeRef.current = scopeKey;
      scopeEpochRef.current += 1;
      pending.current = false;
    }
  }, [scopeKey]);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      pending.current = false;
    };
  }, []);

  const toggle = async (key: ToggleKey, enable: boolean) => {
    if (!mountedRef.current || pending.current) return;
    const epoch = scopeEpochRef.current;
    const targetOwner = owner;
    pending.current = true;
    setWorking({ key, enabling: enable });
    const isCurrent = () =>
      mountedRef.current &&
      scopeEpochRef.current === epoch &&
      credentialOwner() === targetOwner;
    try {
      if (key === MANUAL_READ_SETTING) {
        await setManualRead(enable);
        if (!isCurrent()) return;
        if (getReadSetting().manual !== enable) throw new Error("Hub did not confirm the read preference");
      } else if (!await saveAutoPopupPreference(enable)) {
        return;
      }
      if (!isCurrent()) return;
      setUndoable((current) => ({ ...current, [key]: enable }));
    } catch {
      if (isCurrent()) toast(t("whats-new.save_failed"), "error");
    } finally {
      if (scopeEpochRef.current === epoch) {
        pending.current = false;
        if (mountedRef.current) setWorking(undefined);
      }
    }
  };

  return (
    <div className="space-y-2" style={fadeInStyle()}>
      {items.map((item, index) => {
        const action = item.try_it;
        const key = safeToggle(action);
        const path = settingsPath(action, featureDecisions);
        let control;
        if (key && action?.action === "toggle") {
          const enabled = key === AUTO_POPUP_SETTING
            ? preference.enabled ?? action.enabled
            : undoable[key] ?? action.enabled;
          const busy = working?.key === key;
          const undo = busy ? !working.enabling : enabled && undoable[key] === true;
          control = enabled && !undo && !busy
            ? <span className="text-label font-medium text-ink-2">{t("whats-new.enabled")}</span>
            : <Button className="pointer-coarse:min-h-11" busy={busy}
                disabled={working !== undefined || (key === AUTO_POPUP_SETTING && preference.saving)}
                onClick={() => { void toggle(key, !undo); }}>
                {t(undo ? "whats-new.undo" : "whats-new.try_it")}
              </Button>;
        } else if (path) {
          control = <Button className="pointer-coarse:min-h-11" onClick={() => { close(); navigate(path); }}>{t("whats-new.open_settings")}</Button>;
        }
        return <article key={index} className="rounded-card border border-line bg-inset px-4 py-3">
          <div className="flex items-baseline justify-between gap-3">
            <h3 className="min-w-0 break-words text-card-title font-semibold text-ink">{item.title}</h3>
            <PRLink item={item} />
          </div>
          <p className="mt-1 break-words text-meta leading-relaxed text-ink-2">{item.description}</p>
          {control && <div className="mt-2">{control}</div>}
        </article>;
      })}
    </div>
  );
}

export default function WhatsNewDialog({ open, request, onDismiss }: {
  open: boolean;
  request: ChangelogOpening;
  onDismiss: (data?: Changelog) => void;
}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const dialogScope = JSON.stringify([open, request.since ?? "", request.lang, owner]);
  const [renderedScope, setRenderedScope] = useState(dialogScope);
  const [disabling, setDisabling] = useState(false);

  const mountedRef = useRef(true);
  const openRef = useRef(open);
  const scopeEpochRef = useRef(0);
  const activeScopeRef = useRef(dialogScope);
  const disablingRef = useRef(false);

  if (renderedScope !== dialogScope) {
    setRenderedScope(dialogScope);
    setDisabling(false);
  }

  useLayoutEffect(() => {
    openRef.current = open;
  }, [open]);

  useLayoutEffect(() => {
    if (activeScopeRef.current !== dialogScope) {
      activeScopeRef.current = dialogScope;
      scopeEpochRef.current += 1;
      disablingRef.current = false;
    }
  }, [dialogScope]);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      disablingRef.current = false;
    };
  }, []);

  const { data, polling, failed, retry } = useChangelog(open, request, owner);
  const preference = useAutoPopupPreference();
  const close = () => onDismiss(data ?? undefined);
  const disableAutoPopup = async () => {
    if (!mountedRef.current || !openRef.current || disablingRef.current) return;
    const epoch = scopeEpochRef.current;
    const targetOwner = owner;
    disablingRef.current = true;
    setDisabling(true);
    const isCurrent = () =>
      mountedRef.current &&
      openRef.current &&
      scopeEpochRef.current === epoch &&
      credentialOwner() === targetOwner;
    try {
      const ok = await saveAutoPopupPreference(false);
      if (ok && isCurrent()) toast(t("whats-new.auto_disabled"), "ok");
    } catch {
      if (isCurrent()) toast(t("whats-new.save_failed"), "error");
    } finally {
      if (scopeEpochRef.current === epoch) {
        disablingRef.current = false;
        if (mountedRef.current) setDisabling(false);
      }
    }
  };
  const showOptOut = (preference.enabled ?? data?.auto_popup_enabled) === true || preference.saving || disabling;
  const highlights = data?.summary_status === "cached" ? data.highlights : [];
  const highlightsScope = JSON.stringify([dialogScope, data?.head_sha ?? "", data?.since_sha ?? ""]);
  return (
    <Dialog open={open} onClose={close} title={t("whats-new.title")} width={520} footer={<>
      {showOptOut && <Button tone="quiet" className="mr-auto pointer-coarse:min-h-11" busy={preference.saving || disabling} disabled={preference.saving || disabling}
        onClick={() => { void disableAutoPopup(); }}>{t("whats-new.disable_auto")}</Button>}
      <Button tone="primary" className="pointer-coarse:min-h-11" onClick={close}>{t("settings-hubsettings.got_it")}</Button>
    </>}>
      {data === undefined && (failed ? <div className="flex flex-wrap items-center gap-3">
        <p role="alert" className="text-meta text-ink-2">{t("whats-new.load_failed")}</p>
        <Button className="pointer-coarse:min-h-11" onClick={retry}>{t("whats-new.retry")}</Button>
      </div> : <Loading />)}
      {(data === null || (data && !data.changes.length && !highlights.length)) &&
        <p className="text-meta text-ink-2">{t("whats-new.empty")}</p>}
      {data && (highlights.length > 0 || data.changes.length > 0) && (
        <div className="space-y-3">
          {polling && <p role="status" className="text-meta text-ink-2">{t("whats-new.summary_pending")}</p>}
          {highlights.length > 0 && <Highlights items={highlights} close={close} owner={owner} scopeKey={highlightsScope} />}
          {data.changes.length > 0 && <AllChanges changes={data.changes} preview={!highlights.length} />}
          {data.truncated && <p className="text-label text-ink-2">{t("whats-new.recent_only")}</p>}
        </div>
      )}
    </Dialog>
  );
}
