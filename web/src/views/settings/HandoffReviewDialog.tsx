// The built-in features that move to the marketplace once the owner confirms, in one list with one confirmation
// (docs/extensions/extensions.md "Built-ins moving to the marketplace"). Opening it installs nothing.
import { useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { confirmHandoffs, rereadOfficialMarket, type HandoffResult, type HandoffReviewItem } from "../../lib/handoff-review";
import type { ScopedAssistantClient } from "../../lib/scoped-assistant-api";
import { Button, Dialog, Pill, Spinner } from "../../ui/atoms";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { Icon } from "../../ui/icons";
import { PermissionRow } from "./PermissionRow";

export function HandoffReviewDialog({ items, client, onReload, onClose }: {
  items: readonly HandoffReviewItem[];
  client: ScopedAssistantClient;
  onReload: () => Promise<void>;
  onClose: () => void;
}) {
  // What was confirmed stays listed with its result, though the hub no longer lists what went in.
  const [confirmed, setConfirmed] = useState<readonly HandoffReviewItem[] | null>(null);
  const [skipped, setSkipped] = useState<ReadonlySet<string>>(new Set());
  const [results, setResults] = useState<Record<string, HandoffResult>>({});
  const [busy, setBusy] = useState<"" | "confirm" | "retry">("");
  const [error, setError] = useState("");
  const live = useRef(true);
  const busyRef = useRef<"" | "confirm" | "retry">("");
  const scopeEpochRef = useRef(0);
  const scopeKey = `${client.key}\0${client.managerId}`;
  useEffect(() => {
    live.current = true;
    const epoch = ++scopeEpochRef.current;
    busyRef.current = "";
    setConfirmed(null);
    setSkipped(new Set());
    setResults({});
    setBusy("");
    setError("");
    return () => {
      live.current = false;
      if (scopeEpochRef.current === epoch) scopeEpochRef.current++;
      busyRef.current = "";
    };
  }, [scopeKey]);

  const shown = confirmed ?? items;
  const chosen = items.filter((item) => item.ready && !skipped.has(item.id));
  const failed = Object.values(results).some((r) => r.state === "failed");
  const waiting = !confirmed && items.some((item) => !item.ready);
  const confirmable = busy === "confirm" || (!confirmed && items.some((item) => item.ready));

  const confirm = async () => {
    if (busyRef.current !== "" || !live.current || confirmed !== null || chosen.length === 0) return;
    const epoch = scopeEpochRef.current;
    busyRef.current = "confirm";
    setConfirmed(items);
    setBusy("confirm");
    setError("");
    try {
      await confirmHandoffs(chosen, client.managerId, (id, result) => {
        if (live.current && epoch === scopeEpochRef.current) setResults((all) => ({ ...all, [id]: result }));
      });
      if (!live.current || epoch !== scopeEpochRef.current) return;
      await onReload();
    } catch (e) {
      if (live.current && epoch === scopeEpochRef.current) {
        setError(t("settings-handoffreview.retry_failed", { error: errorText(e) }));
      }
    } finally {
      if (epoch === scopeEpochRef.current) {
        busyRef.current = "";
        if (live.current) setBusy("");
      }
    }
  };
  // Back to the list as the hub has it now, with the marketplace read again.
  const retry = async () => {
    if (busyRef.current !== "" || !live.current) return;
    const epoch = scopeEpochRef.current;
    busyRef.current = "retry";
    setBusy("retry");
    setError("");
    try {
      try {
        await rereadOfficialMarket(client);
      } catch (e) {
        if (live.current && epoch === scopeEpochRef.current) {
          setError(t("settings-handoffreview.retry_failed", { error: errorText(e) }));
        }
      }
      if (!live.current || epoch !== scopeEpochRef.current) return;
      await onReload();
      if (!live.current || epoch !== scopeEpochRef.current) return;
      setConfirmed(null);
      setResults({});
    } catch (e) {
      if (live.current && epoch === scopeEpochRef.current) {
        setError(t("settings-handoffreview.retry_failed", { error: errorText(e) }));
      }
    } finally {
      if (epoch === scopeEpochRef.current) {
        busyRef.current = "";
        if (live.current) setBusy("");
      }
    }
  };
  const closeDialog = () => {
    if (busy !== "confirm" && busyRef.current !== "confirm") onClose();
  };
  const toggle = (id: string) => setSkipped((was) => {
    const next = new Set(was);
    if (!next.delete(id)) next.add(id);
    return next;
  });

  return (
    <Dialog
      open
      onClose={closeDialog}
      width={520}
      title={t("settings-handoffreview.title")}
      footer={
        <>
          {(waiting || (failed && !busy)) && (
            <Button tone="quiet" icon="retry" className="mr-auto whitespace-nowrap pointer-coarse:min-h-11" busy={busy === "retry"} disabled={!!busy} onClick={() => void retry()}>
              {t("settings-handoffreview.retry")}
            </Button>
          )}
          <Button tone={confirmable ? "quiet" : "primary"} className="whitespace-nowrap pointer-coarse:min-h-11" disabled={busy === "confirm"} onClick={closeDialog}>
            {t(confirmable ? "common.cancel" : "settings-handoffreview.close")}
          </Button>
          {confirmable && (
            <Button tone="primary" testId="handoff-review-confirm" className="whitespace-nowrap pointer-coarse:min-h-11" busy={busy === "confirm"} disabled={!!busy || chosen.length === 0} onClick={() => void confirm()}>
              {chosen.length ? t("settings-handoffreview.confirm", { count: chosen.length }) : t("settings-handoffreview.confirm_none")}
            </Button>
          )}
        </>
      }
    >
      <div className="space-y-3">
        <p className="text-meta leading-relaxed text-ink-2">{t("settings-handoffreview.lead")}</p>
        {error && <p role="alert" className="rounded-control bg-danger-wash px-3 py-2 text-label leading-snug break-words text-ink">{error}</p>}
        {shown.length === 0 && <p role="status" className="rounded-control bg-inset px-3 py-3 text-label text-ink-2 shadow-hairline">{t("settings-handoffreview.none")}</p>}
        {shown.length > 0 && (
          <ul className="divide-y divide-line overflow-hidden rounded-control bg-inset shadow-hairline">
            {shown.map((item) => (
              <ReviewRow key={item.id} item={item} checked={!skipped.has(item.id)} result={results[item.id]} locked={!!busy || !!confirmed} onToggle={() => toggle(item.id)} />
            ))}
          </ul>
        )}
      </div>
    </Dialog>
  );
}

function ReviewRow({ item, checked, result, locked, onToggle }: {
  item: HandoffReviewItem;
  checked: boolean;
  result?: HandoffResult;
  locked: boolean;
  onToggle: () => void;
}) {
  const added = item.added_permissions ?? [];
  const reason = t(item.reason === "needs_permission" ? "settings-handoffreview.reason_permission" : "settings-handoffreview.reason_not_saved");
  return (
    <li data-handoff-item={item.id} data-handoff-ready={item.ready ? "1" : "0"} className="space-y-2 px-3 py-3">
      <label className="flex min-w-0 items-start gap-2.5">
        <span className="flex h-5 w-4 shrink-0 items-center justify-center">
          {result?.state === "working" ? <Spinner />
            : result?.state === "done" ? <Icon name="check" size={14} stroke={2.4} className="text-green" />
            : result?.state === "failed" ? <Icon name="warning" size={14} className="text-red" />
            : item.ready ? <input type="checkbox" className="accent-[var(--accent)]" checked={checked} disabled={locked} onChange={onToggle} />
            : <Icon name="clock" size={14} className="text-ink-3" />}
        </span>
        <span className="min-w-0 flex-1">
          <span className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <span className="min-w-0 text-meta font-medium break-words text-ink">{item.name}</span>
            {item.reason === "needs_permission" && result?.state !== "done" && <Pill size="sm" tone="orange">{t("settings-handoffreview.badge_permission")}</Pill>}
          </span>
          {result?.state !== "done" && <span className="mt-0.5 block text-label leading-relaxed break-words text-ink-2">{item.ready ? reason : item.detail}</span>}
          {result && (
            <span role="status" className={result.state === "failed" ? "mt-1 block text-label leading-relaxed break-words text-red" : "mt-1 block text-label text-ink-2"}>
              {result.state === "failed" ? t("settings-handoffreview.failed", { why: result.why })
                : t(result.state === "done" ? "settings-handoffreview.done" : "settings-handoffreview.working")}
            </span>
          )}
        </span>
      </label>
      {item.ready && result?.state !== "done" && (
        <div className="space-y-2 pl-6.5">
          {added.length > 0 && (
            <div>
              <div className="mb-1 text-submeta font-medium text-orange">{t("settings-extensionmarket.added")}</div>
              <div className="divide-y divide-line overflow-hidden rounded-control bg-orange-tint shadow-hairline">
                {added.map((p) => <PermissionRow key={p.key + p.title} p={p} tone="orange" />)}
              </div>
            </div>
          )}
          <DisclosureSection lazy header={<span className="text-label text-ink-2">{t("settings-handoffreview.permissions", { count: item.permissions?.length ?? 0 })}</span>}>
            <div className="mt-1 divide-y divide-line overflow-hidden rounded-control bg-surface shadow-hairline">
              {item.permissions?.length
                ? item.permissions.map((p) => <PermissionRow key={p.key + p.title} p={p} />)
                : <p className="px-4 py-2.5 text-meta text-ink-2">{t("settings-extensionmarket.no_permissions")}</p>}
            </div>
          </DisclosureSection>
        </div>
      )}
    </li>
  );
}
