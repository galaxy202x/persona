import { useCallback, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, ApiError, credentialOwner, errorText, isAbort, pastHub, subscribeCredentialOwner } from "../../lib/api";
import { bytesBin } from "../../lib/machine-detail";
import { machinePath } from "../../lib/machine-route";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { navigate } from "../../lib/router";
import type { Machine } from "../../lib/types";
import { Button, cx, Dialog, Pill, toast } from "../../ui/atoms";
import { Row, settingsFieldClass, Switch } from "./SettingsParts";

/** Standard workspace cleanup retention presets supported by Core `/assistant`. */
export const WORKSPACE_CLEANUP_RETENTION_PRESETS = [
  "off",
  "immediate",
  "12h",
  "24h",
  "72h",
  "168h",
] as const;

export type WorkspaceCleanupRetentionPreset = (typeof WORKSPACE_CLEANUP_RETENTION_PRESETS)[number];

/** Default retention when the hub omits the field or has not stored an override yet. */
export const DEFAULT_WORKSPACE_CLEANUP_RETENTION: WorkspaceCleanupRetentionPreset = "24h";

const CUSTOM_HOURS_RE = /^([1-9]\d*)h$/;

/** Returns the effective retention string, falling back to `24h` when absent or blank. */
export function resolveWorkspaceCleanupRetention(value?: string): string {
  const trimmed = value?.trim();
  return trimmed ? trimmed : DEFAULT_WORKSPACE_CLEANUP_RETENTION;
}

export function isPresetWorkspaceCleanupRetention(value: string): value is WorkspaceCleanupRetentionPreset {
  return (WORKSPACE_CLEANUP_RETENTION_PRESETS as readonly string[]).includes(value);
}

/** Parses positive integer hour values (e.g. legacy `manager.json` `"48h"` or `"336h"`). */
export function customRetentionHours(value: string): number | null {
  const match = CUSTOM_HOURS_RE.exec(value);
  if (!match) return null;
  const hours = Number(match[1]);
  return Number.isSafeInteger(hours) && hours > 0 ? hours : null;
}

function customRetentionLabel(value: string): string {
  const hours = customRetentionHours(value);
  if (hours !== null) {
    return t("settings-assistantsettings.workspace_cleanup_retention_custom_hours", { count: hours });
  }
  return t("settings-assistantsettings.workspace_cleanup_retention_custom_raw", { value });
}

export interface WorkspaceReclaimMachineSummary {
  machine_id: string;
  name?: string;
  reachable: boolean;
  worktree_count: number;
  estimated_bytes: number;
  size_partial?: boolean;
  partial?: boolean;
  unavailable?: string;
}

export interface WorkspaceReclaimSummaryReport {
  worktree_count: number;
  estimated_bytes: number;
  size_partial?: boolean;
  online_machines: number;
  offline_machines: number;
  scanned_machines: number;
  partial?: boolean;
  cached?: boolean;
  collected_at?: string;
  machines: WorkspaceReclaimMachineSummary[];
}

export interface WorkspaceReclaimRunReport {
  dry_run: boolean;
  removed_count: number;
  skipped_count: number;
  estimated_bytes: number;
  size_partial?: boolean;
  freed_bytes?: number;
  partial?: boolean;
}

export type WorkspaceCleanupPolicyPatch =
  | { workspace_reclaim_on_pr_merged: boolean }
  | { workspace_reclaim_on_archive: boolean };

function normalizeSummary(raw: Partial<WorkspaceReclaimSummaryReport> | null | undefined): WorkspaceReclaimSummaryReport {
  const safeNum = (v: unknown) => (typeof v === "number" && Number.isFinite(v) && v >= 0 ? v : 0);
  return {
    worktree_count: safeNum(raw?.worktree_count),
    estimated_bytes: safeNum(raw?.estimated_bytes),
    size_partial: Boolean(raw?.size_partial),
    online_machines: safeNum(raw?.online_machines),
    offline_machines: safeNum(raw?.offline_machines),
    scanned_machines: safeNum(raw?.scanned_machines),
    partial: Boolean(raw?.partial),
    cached: Boolean(raw?.cached),
    collected_at: typeof raw?.collected_at === "string" ? raw.collected_at : undefined,
    machines: Array.isArray(raw?.machines) ? raw.machines : [],
  };
}

/**
 * Shared Core setting block for automatic closed task workspace cleanup retention,
 * lifecycle policy switches (PR merge immediate reclaim, session archive clean worktree reclaim),
 * and an on-demand/cached reclaimable worktree summary with confirmation-gated safe cleanup.
 * Used by both Settings v2 (`AutomationPage`) and legacy Settings (`AssistantSettings`).
 */
export function WorkspaceCleanupRetentionRow({
  value,
  reclaimOnPRMerged,
  reclaimOnArchive,
  disabled,
  policyDisabled,
  manager,
  machines,
  onChange,
  onPolicyChange,
}: {
  value?: string;
  reclaimOnPRMerged?: boolean;
  reclaimOnArchive?: boolean;
  disabled?: boolean;
  policyDisabled?: boolean;
  manager?: string;
  machines?: readonly Machine[];
  onChange: (value: string) => void;
  onPolicyChange?: (patch: WorkspaceCleanupPolicyPatch) => void;
}) {
  const resolved = resolveWorkspaceCleanupRetention(value);
  const isCustom = !isPresetWorkspaceCleanupRetention(resolved);
  const showPolicies = typeof reclaimOnPRMerged === "boolean" || typeof reclaimOnArchive === "boolean";

  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scope = JSON.stringify([manager ?? "", owner]);
  const [renderedScope, setRenderedScope] = useState(scope);
  const [summary, setSummary] = useState<WorkspaceReclaimSummaryReport | null>(null);
  const [summaryLoading, setSummaryLoading] = useState(false);
  const [summaryError, setSummaryError] = useState<"unsupported" | "error" | null>(null);
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [cleanBusy, setCleanBusy] = useState(false);

  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const activeScopeRef = useRef(scope);
  const cleanBusyRef = useRef(false);
  const summaryCtrlRef = useRef<AbortController | null>(null);
  const cleanCtrlRef = useRef<AbortController | null>(null);

  if (renderedScope !== scope) {
    setRenderedScope(scope);
    setSummary(null);
    setSummaryLoading(false);
    setSummaryError(null);
    setConfirmOpen(false);
    setCleanBusy(false);
  }

  useLayoutEffect(() => {
    if (activeScopeRef.current !== scope) {
      activeScopeRef.current = scope;
      scopeEpochRef.current += 1;
      cleanBusyRef.current = false;
      summaryCtrlRef.current?.abort();
      summaryCtrlRef.current = null;
      cleanCtrlRef.current?.abort();
      cleanCtrlRef.current = null;
    }
  }, [scope]);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      cleanBusyRef.current = false;
      summaryCtrlRef.current?.abort();
      summaryCtrlRef.current = null;
      cleanCtrlRef.current?.abort();
      cleanCtrlRef.current = null;
    };
  }, []);

  const scopedHeaders = manager ? { [MANAGER_HEADER]: manager } : undefined;

  const loadSummary = useCallback(async (refresh: boolean, allowDuringClean = false) => {
    if (!mountedRef.current || (!allowDuringClean && cleanBusyRef.current)) return;
    const epoch = scopeEpochRef.current;
    const targetOwner = owner;
    summaryCtrlRef.current?.abort();
    const ctrl = new AbortController();
    summaryCtrlRef.current = ctrl;
    setSummaryLoading(true);
    setSummaryError(null);
    const isCurrent = () =>
      mountedRef.current &&
      !ctrl.signal.aborted &&
      summaryCtrlRef.current === ctrl &&
      scopeEpochRef.current === epoch &&
      credentialOwner() === targetOwner;
    try {
      const path = refresh
        ? "/assistant/workspace-reclaim/summary?refresh=1"
        : "/assistant/workspace-reclaim/summary";
      const raw = await api<WorkspaceReclaimSummaryReport>(path, {
        headers: scopedHeaders,
        signal: ctrl.signal,
        timeout: pastHub(30_000),
      });
      if (!isCurrent()) return;
      setSummary(normalizeSummary(raw));
    } catch (e) {
      if (isAbort(e) || !isCurrent()) return;
      if (e instanceof ApiError && (e.status === 404 || e.status === 405)) {
        setSummaryError("unsupported");
      } else {
        setSummaryError("error");
      }
    } finally {
      if (summaryCtrlRef.current === ctrl) {
        summaryCtrlRef.current = null;
        if (mountedRef.current && scopeEpochRef.current === epoch) {
          setSummaryLoading(false);
        }
      }
    }
  }, [manager, owner]);

  const runClean = useCallback(async () => {
    if (!mountedRef.current || cleanBusyRef.current) return;
    const epoch = scopeEpochRef.current;
    const targetOwner = owner;
    cleanBusyRef.current = true;
    summaryCtrlRef.current?.abort();
    summaryCtrlRef.current = null;
    setSummaryLoading(false);
    const ctrl = new AbortController();
    cleanCtrlRef.current = ctrl;
    setCleanBusy(true);
    const isCurrent = () =>
      mountedRef.current &&
      !ctrl.signal.aborted &&
      cleanCtrlRef.current === ctrl &&
      scopeEpochRef.current === epoch &&
      credentialOwner() === targetOwner;
    try {
      const res = await api<WorkspaceReclaimRunReport>("/assistant/workspace-reclaim/run", {
        method: "POST",
        headers: scopedHeaders,
        json: { confirm: true },
        signal: ctrl.signal,
        timeout: pastHub(120_000),
      });
      if (!isCurrent()) return;
      setConfirmOpen(false);
      const removed = res?.removed_count ?? 0;
      const skipped = res?.skipped_count ?? 0;
      const bytes = typeof res?.freed_bytes === "number" && res.freed_bytes > 0
        ? res.freed_bytes
        : (res?.estimated_bytes ?? 0);
      if (removed === 0) {
        toast(t("settings-assistantsettings.workspace_reclaim_done_none"));
      } else {
        const doneText = t("settings-assistantsettings.workspace_reclaim_done", {
          count: removed,
          size: bytesBin(bytes),
        });
        toast(
          skipped > 0
            ? t("settings-assistantsettings.workspace_reclaim_done_with_skipped", {
                done: doneText,
                skipped,
              })
            : doneText,
        );
      }
      void loadSummary(true, true);
    } catch (e) {
      if (isAbort(e) || !isCurrent()) return;
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      if (cleanCtrlRef.current === ctrl) {
        cleanCtrlRef.current = null;
        if (mountedRef.current && scopeEpochRef.current === epoch) {
          cleanBusyRef.current = false;
          setCleanBusy(false);
        }
      }
    }
  }, [manager, owner, loadSummary]);

  const storageMachineId = (() => {
    if (summary) {
      const withReclaimable = summary.machines.find((m) => m.worktree_count > 0);
      if (withReclaimable) return withReclaimable.machine_id;
      const online = summary.machines.find((m) => m.reachable);
      if (online) return online.machine_id;
      if (summary.machines.length > 0) return summary.machines[0].machine_id;
    }
    if (machines && machines.length > 0) {
      const online = machines.find((m) => m.online);
      return (online ?? machines[0]).id;
    }
    return null;
  })();

  const formattedSize = summary ? bytesBin(summary.estimated_bytes) : "";
  const summaryLine = (() => {
    if (summaryLoading && !summary) return t("settings-assistantsettings.workspace_reclaim_summary_loading");
    if (summaryError === "unsupported") return t("settings-assistantsettings.workspace_reclaim_summary_unsupported");
    if (summaryError === "error") return t("settings-assistantsettings.workspace_reclaim_summary_unavailable");
    if (!summary) return t("settings-assistantsettings.workspace_reclaim_summary_idle");
    if (summary.online_machines === 0 && summary.offline_machines > 0) {
      return t("settings-assistantsettings.workspace_reclaim_summary_offline");
    }
    if (summary.worktree_count === 0) {
      return t("settings-assistantsettings.workspace_reclaim_summary_empty");
    }
    return t(
      summary.size_partial
        ? "settings-assistantsettings.workspace_reclaim_summary_count_at_least"
        : "settings-assistantsettings.workspace_reclaim_summary_count",
      { count: summary.worktree_count, size: formattedSize },
    );
  })();

  const canClean = !disabled && !cleanBusy && !summaryLoading && (summary?.worktree_count ?? 0) > 0;

  return (
    <>
      <Row
        anchor="workspace-cleanup-retention"
        label={t("settings-assistantsettings.workspace_cleanup_retention")}
        hint={t("settings-assistantsettings.workspace_cleanup_retention_hint")}
        wrapHint
        stackOnNarrow
      >
        <select
          aria-label={t("settings-assistantsettings.workspace_cleanup_retention")}
          value={resolved}
          disabled={disabled}
          className={cx(settingsFieldClass, "w-full sm:w-auto")}
          onChange={(e) => onChange(e.target.value)}
        >
          {isCustom && (
            <option value={resolved}>{customRetentionLabel(resolved)}</option>
          )}
          {WORKSPACE_CLEANUP_RETENTION_PRESETS.map((preset) => (
            <option key={preset} value={preset}>
              {t(`settings-assistantsettings.workspace_cleanup_retention_${preset}`)}
            </option>
          ))}
        </select>
      </Row>

      {showPolicies && onPolicyChange && (
        <>
          {typeof reclaimOnPRMerged === "boolean" && (
            <Row
              anchor="workspace-reclaim-on-pr-merged"
              label={t("settings-assistantsettings.workspace_reclaim_on_pr_merged")}
              hint={t("settings-assistantsettings.workspace_reclaim_on_pr_merged_hint")}
              wrapHint
            >
              <Switch
                on={reclaimOnPRMerged}
                disabled={disabled || policyDisabled}
                onChange={(on) => onPolicyChange({ workspace_reclaim_on_pr_merged: on })}
                label={t("settings-assistantsettings.workspace_reclaim_on_pr_merged")}
              />
            </Row>
          )}
          {typeof reclaimOnArchive === "boolean" && (
            <Row
              anchor="workspace-reclaim-on-archive"
              label={t("settings-assistantsettings.workspace_reclaim_on_archive")}
              hint={t("settings-assistantsettings.workspace_reclaim_on_archive_hint")}
              wrapHint
            >
              <Switch
                on={reclaimOnArchive}
                disabled={disabled || policyDisabled}
                onChange={(on) => onPolicyChange({ workspace_reclaim_on_archive: on })}
                label={t("settings-assistantsettings.workspace_reclaim_on_archive")}
              />
            </Row>
          )}
        </>
      )}

      {showPolicies && (
        <Row
          anchor="workspace-reclaim-summary"
          label={t("settings-assistantsettings.workspace_reclaim_summary_label")}
          hint={t("settings-assistantsettings.workspace_reclaim_summary_hint")}
          wrapHint
          stackOnNarrow
        >
          <div className="flex w-full flex-col items-start gap-2 sm:w-auto sm:items-end">
            <div className="flex flex-wrap items-center gap-1.5 text-submeta text-ink-2" data-workspace-reclaim-status="">
              <span className="font-medium text-ink">{summaryLine}</span>
              {summary && summary.offline_machines > 0 && summary.online_machines > 0 && (
                <Pill>{t("settings-assistantsettings.workspace_reclaim_summary_partial_offline", { offline: summary.offline_machines })}</Pill>
              )}
              {summary?.partial && (
                <Pill tone="orange">{t("settings-assistantsettings.workspace_reclaim_summary_partial")}</Pill>
              )}
            </div>
            <div className="flex flex-wrap items-center gap-1.5">
              <Button
                size="sm"
                tone="secondary"
                disabled={summaryLoading || cleanBusy}
                onClick={() => void loadSummary(summary !== null)}
                data-workspace-reclaim-check=""
              >
                {summary
                  ? t("settings-assistantsettings.workspace_reclaim_refresh")
                  : t("settings-assistantsettings.workspace_reclaim_check")}
              </Button>
              {canClean && (
                <Button
                  size="sm"
                  tone="primary"
                  disabled={!canClean}
                  onClick={() => setConfirmOpen(true)}
                  data-workspace-reclaim-clean=""
                >
                  {cleanBusy
                    ? t("settings-assistantsettings.workspace_reclaim_cleaning")
                    : t("settings-assistantsettings.workspace_reclaim_clean_now")}
                </Button>
              )}
              {storageMachineId && (
                <Button
                  size="sm"
                  tone="quiet"
                  onClick={() => navigate(machinePath(storageMachineId, { subview: "storage" }))}
                  data-workspace-reclaim-storage=""
                >
                  {t("settings-assistantsettings.workspace_reclaim_open_storage")}
                </Button>
              )}
            </div>
          </div>
        </Row>
      )}

      <Dialog
        open={confirmOpen}
        onClose={() => { if (!cleanBusy) setConfirmOpen(false); }}
        title={t("settings-assistantsettings.workspace_reclaim_confirm_title")}
        footer={(
          <>
            <Button tone="secondary" disabled={cleanBusy} onClick={() => setConfirmOpen(false)}>
              {t("common.cancel")}
            </Button>
            <Button tone="danger" disabled={cleanBusy} onClick={() => void runClean()} data-workspace-reclaim-confirm="">
              {cleanBusy
                ? t("settings-assistantsettings.workspace_reclaim_cleaning")
                : t("settings-assistantsettings.workspace_reclaim_confirm_action")}
            </Button>
          </>
        )}
      >
        <div className="space-y-2 text-meta text-ink-2">
          <p>
            {t("settings-assistantsettings.workspace_reclaim_confirm_body", {
              count: summary?.worktree_count ?? 0,
              size: formattedSize,
            })}
          </p>
          <p className="text-submeta text-ink-3">
            {t("settings-assistantsettings.workspace_reclaim_confirm_note")}
          </p>
        </div>
      </Dialog>
    </>
  );
}
