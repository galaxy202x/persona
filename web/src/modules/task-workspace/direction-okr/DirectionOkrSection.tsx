// Direction OKR section embedded in Task Workspace › Direction › Overview (#39544).
// Placed below urgent write conflicts and pending decisions and above active tasks.
// It leads with lead-authored key-result judgments and shows metrics as current value,
// baseline, trend, measurement time and freshness, with optional collection controls.
// Silently degrades to null if OKR record storage is unavailable.
import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { formatDate, t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { Button, IconButton, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { Tabs, TabPanel, type TabItem } from "../../../ui/Tabs";
import {
  authorizeDirectionOkrCollection,
  decideDirectionOkrProposal,
  fetchDirectionOkrBoard,
  fetchDirectionOkrGuidance,
  fetchDirectionOkrHistory,
  isOkrUnavailableError,
  rolloverDirectionOkrCycle,
  runDirectionOkrCollection,
  unmuteDirectionOkrGuidance,
  updateDirectionOkrControls,
  type OkrBoard,
  type OkrCollectionBinding,
  type OkrCollectionRunResult,
  type OkrCycleHistory,
  type OkrCyclePhase,
  type OkrCycleStatus,
  type OkrDecisionAction,
  type OkrGuidanceStatus,
  type OkrHistoryPage,
  type OkrRolloverAction,
} from "../api";
import { OkrControlsPanel, type OkrControlKey } from "./OkrControlsPanel";
import { OkrHistoryDisclosure } from "./OkrHistoryDisclosure";
import { OkrKeyResultList } from "./OkrKeyResultList";
import { OkrMetricCard } from "./OkrMetricCard";
import { selectPrimarySeries, type OkrTimeWindow } from "./okr-model";
import { OkrPresentationPanel } from "./OkrPresentationPanel";
import { OkrProposalCard } from "./OkrProposalCard";

export interface DirectionOkrSectionProps {
  directionId: string;
  directionLabel?: string;
  manager?: string;
  owner: string;
  canWrite: boolean;
  refreshTick: number;
  "data-ui-placement"?: string;
  /** Opt-in manual collection entry; hidden unless the user enables it in layout settings. */
  collectionVisible?: boolean;
  collectionPlacement?: string;
}

function phaseStatusLabel(phase: OkrCyclePhase, status: OkrCycleStatus): string {
  if (status === "paused") return t("task-workspace.okr_status_paused");
  if (status === "completed") return t("task-workspace.okr_status_completed");
  if (status === "archived") return t("task-workspace.okr_status_archived");
  if (status === "draft") return t("task-workspace.okr_status_draft");
  switch (phase) {
    case "planning":
      return t("task-workspace.okr_phase_planning");
    case "review":
      return t("task-workspace.okr_phase_review");
    case "closed":
      return t("task-workspace.okr_phase_closed");
    default:
      return t("task-workspace.okr_phase_tracking");
  }
}

export function DirectionOkrSection(props: DirectionOkrSectionProps) {
  // Every identity-scoped value (board, guidance, history, selected KR, forms and busy flags)
  // belongs to this instance. Remounting on identity change clears it synchronously and makes
  // all in-flight response guards fail, including old history finally blocks.
  const identityKey = `${props.directionId}\u0000${props.manager ?? ""}\u0000${props.owner}`;
  return <DirectionOkrSectionInner key={identityKey} {...props} />;
}

function DirectionOkrSectionInner({
  directionId,
  manager,
  owner,
  canWrite,
  refreshTick,
  "data-ui-placement": dataUiPlacement,
  collectionVisible = false,
  collectionPlacement,
}: DirectionOkrSectionProps) {
  const [board, setBoard] = useState<OkrBoard | null>(null);
  const [guidance, setGuidance] = useState<OkrGuidanceStatus | null>(null);
  const [historyResult, setHistoryResult] = useState<{
    key: string;
    page: OkrHistoryPage;
  } | null>(null);
  const [historyLoadedKey, setHistoryLoadedKey] = useState<string | null>(null);
  const [historyLoading, setHistoryLoading] = useState(false);
  const [archiveCycles, setArchiveCycles] = useState<OkrCycleHistory[]>([]);
  const [archiveLoaded, setArchiveLoaded] = useState(false);
  const [archiveLoading, setArchiveLoading] = useState(false);
  const [historyRequested, setHistoryRequested] = useState(false);
  const [archiveRequested, setArchiveRequested] = useState(false);
  const [historyNonce, setHistoryNonce] = useState(0);
  const [loading, setLoading] = useState(true);
  const [unavailable, setUnavailable] = useState(false);
  const [loadError, setLoadError] = useState<unknown>(null);

  const krTabsId = useId();
  const [selectedMetricId, setSelectedMetricId] = useState<string>("");
  const [timeWindow, setTimeWindow] = useState<OkrTimeWindow>("30d");
  const [controlsOpen, setControlsOpen] = useState(false);
  const [busyControl, setBusyControl] = useState<OkrControlKey | "unmute" | null>(null);
  const [busyProposalAction, setBusyProposalAction] = useState<string | null>(null);
  const [localReload, setLocalReload] = useState(0);
  const [nowMs, setNowMs] = useState<number>(() => Date.now());

  const aliveRef = useRef(true);
  const busyControlRef = useRef(false);
  const busyProposalRef = useRef(false);
  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
      busyControlRef.current = false;
      busyProposalRef.current = false;
    };
  }, []);

  const activeMetricBoard = useMemo(() => {
    if (!board?.metrics.length) return null;
    if (selectedMetricId) {
      const match = board.metrics.find((m) => m.metric.id === selectedMetricId);
      if (match) return match;
    }
    return board.metrics[0] ?? null;
  }, [board, selectedMetricId]);

  const activeSeries = useMemo(
    () => (activeMetricBoard ? selectPrimarySeries(activeMetricBoard) : null),
    [activeMetricBoard],
  );
  const cycleId = board?.cycle?.cycle.id ?? "";
  const tenureId = board?.tenure_id ?? "";
  const keyResults = board?.cycle?.key_results ?? [];
  const hasKeyResults = keyResults.length > 0;
  const activeSeriesId = activeSeries?.series.id ?? "";
  const detailKey = `${cycleId}\u0000${activeSeriesId}`;
  const detailKeyRef = useRef(detailKey);
  detailKeyRef.current = detailKey;

  useEffect(() => {
    const ac = new AbortController();
    setLoading(true);
    setLoadError(null);
    setNowMs(Date.now());

    const opts = { manager, owner, signal: ac.signal };
    Promise.allSettled([
      fetchDirectionOkrBoard(directionId, opts),
      fetchDirectionOkrGuidance(directionId, opts),
    ]).then(([boardRes, guidanceRes]) => {
      if (ac.signal.aborted || !aliveRef.current) return;

      if (boardRes.status === "rejected") {
        if (isOkrUnavailableError(boardRes.reason)) {
          setUnavailable(true);
          setBoard(null);
          setGuidance(null);
        } else {
          setLoadError(boardRes.reason);
        }
        setLoading(false);
        return;
      }

      setUnavailable(false);
      const snapshot = boardRes.value;
      setBoard((prev) =>
        prev && prev.tenure_id === snapshot.tenure_id && prev.controls_revision > snapshot.controls_revision
          ? prev
          : snapshot,
      );
      if (guidanceRes.status === "fulfilled") {
        setGuidance(guidanceRes.value);
      } else if (!isOkrUnavailableError(guidanceRes.reason)) {
        // Keep board usable even if guidance read transiently fails.
        setGuidance(null);
      } else {
        setGuidance(null);
      }
      setLoading(false);
    });

    return () => ac.abort();
  }, [directionId, manager, owner, refreshTick, localReload]);

  const reloadAll = useCallback(() => {
    if (!aliveRef.current) return;
    setHistoryNonce((n) => n + 1);
    setLocalReload((n) => n + 1);
  }, []);

  const requestHistory = useCallback(() => {
    if (!aliveRef.current) return;
    setHistoryRequested(true);
    setArchiveRequested(true);
    setHistoryNonce((n) => n + 1);
  }, []);

  // Current-cycle entries and evidence are always scoped to the selected primary series.
  // Changing KR/series changes detailKey: the old page is hidden immediately, its request is
  // aborted, and (once history has been requested) a new request is issued for the new series.
  useEffect(() => {
    if (!historyRequested) return;
    const key = detailKey;
    const seriesId = activeSeriesId;
    const currentCycleId = cycleId;
    const ac = new AbortController();
    let cancelled = false;

    setHistoryResult(null);
    setHistoryLoadedKey(null);

    if (!currentCycleId || (!seriesId && !hasKeyResults)) {
      setHistoryLoading(false);
      setHistoryLoadedKey(key);
      return () => {
        cancelled = true;
        ac.abort();
      };
    }

    setHistoryLoading(true);
    fetchDirectionOkrHistory(directionId, {
      manager,
      owner,
      tenureId: tenureId || undefined,
      cycleId: currentCycleId,
      seriesId,
      limit: 50,
      signal: ac.signal,
    })
      .then((page) => {
        if (
          cancelled ||
          ac.signal.aborted ||
          !aliveRef.current ||
          detailKeyRef.current !== key
        ) {
          return;
        }
        setHistoryResult({ key, page });
        setHistoryLoadedKey(key);
      })
      .catch(() => {
        // History is supplementary; avoid disruptive toasts on disclosure open.
      })
      .finally(() => {
        if (
          !cancelled &&
          !ac.signal.aborted &&
          aliveRef.current &&
          detailKeyRef.current === key
        ) {
          setHistoryLoading(false);
        }
      });

    return () => {
      cancelled = true;
      ac.abort();
    };
  }, [
    activeSeriesId,
    cycleId,
    directionId,
    hasKeyResults,
    historyNonce,
    historyRequested,
    manager,
    owner,
    tenureId,
  ]);

  // Archived cycles are direction-level and deliberately NOT derived from the active-cycle
  // detail response. This request has no cycle_id or series_id and follows cursors if needed.
  useEffect(() => {
    if (!archiveRequested) return;
    const ac = new AbortController();
    let cancelled = false;

    setArchiveLoading(true);
    setArchiveLoaded(false);

    const load = async () => {
      const cycles: OkrCycleHistory[] = [];
      const seenCursors = new Set<string>();
      let cursor: string | undefined;
      try {
        for (;;) {
          const page = await fetchDirectionOkrHistory(directionId, {
            manager,
            owner,
            tenureId: tenureId || undefined,
            cursor,
            limit: 50,
            signal: ac.signal,
          });
          if (cancelled || ac.signal.aborted || !aliveRef.current) return;
          cycles.push(...page.cycles);
          const next = page.next_cursor;
          if (!page.has_more || !next || seenCursors.has(next)) break;
          seenCursors.add(next);
          cursor = next;
        }
        if (cancelled || !aliveRef.current) return;
        setArchiveCycles(cycles);
        setArchiveLoaded(true);
      } catch {
        // Archived cycles are supplementary too; keep the disclosure recoverable.
      } finally {
        if (!cancelled && !ac.signal.aborted && aliveRef.current) {
          setArchiveLoading(false);
        }
      }
    };

    void load();
    return () => {
      cancelled = true;
      ac.abort();
    };
  }, [archiveRequested, directionId, historyNonce, manager, owner, tenureId]);

  const handleToggleControl = useCallback(
    async (key: OkrControlKey, value: boolean) => {
      if (!board || !canWrite || !aliveRef.current || busyControlRef.current) return;
      busyControlRef.current = true;
      setBusyControl(key);
      try {
        const updated = await updateDirectionOkrControls(
          directionId,
          {
            tenure_id: board.tenure_id || undefined,
            expected_revision: board.controls_revision,
            [key]: value,
          },
          { manager, owner },
        );
        if (!aliveRef.current) return;
        setBoard((prev) =>
          prev && prev.tenure_id === board.tenure_id && prev.controls_revision <= updated.revision
            ? {
                ...prev,
                collection_binding: key === "collection_authorized" ? undefined : prev.collection_binding,
                controls: {
                  ui_visible: updated.ui_visible,
                  target_accepted: updated.target_accepted,
                  collection_authorized: updated.collection_authorized,
                  alerts_subscribed: updated.alerts_subscribed,
                },
                controls_revision: updated.revision,
              }
            : prev,
        );
        // The control response cannot tell us whether a live binding exists.
        // Re-read the board and guidance without requesting a measurement.
        if (key === "collection_authorized") setLocalReload((n) => n + 1);
        toast(t("task-workspace.okr_controls_saved"), "ok");
      } catch (err) {
        if (!aliveRef.current) return;
        toast(t("task-workspace.okr_action_failed", { error: errorText(err) }), "error");
        reloadAll();
      } finally {
        busyControlRef.current = false;
        if (aliveRef.current) setBusyControl(null);
      }
    },
    [board, canWrite, directionId, manager, owner, reloadAll],
  );

  const handleUnmute = useCallback(async () => {
    if (!canWrite || !aliveRef.current || busyControlRef.current) return;
    busyControlRef.current = true;
    setBusyControl("unmute");
    try {
      await unmuteDirectionOkrGuidance(
        directionId,
        { tenure_id: board?.tenure_id || undefined },
        { manager, owner },
      );
      if (!aliveRef.current) return;
      toast(t("task-workspace.okr_unmuted_toast"), "ok");
      reloadAll();
    } catch (err) {
      if (!aliveRef.current) return;
      toast(t("task-workspace.okr_action_failed", { error: errorText(err) }), "error");
    } finally {
      busyControlRef.current = false;
      if (aliveRef.current) setBusyControl(null);
    }
  }, [board?.tenure_id, canWrite, directionId, manager, owner, reloadAll]);

  const handleDecide = useCallback(
    async (action: OkrDecisionAction, feedback?: string): Promise<boolean> => {
      const proposal = guidance?.proposal;
      if (!proposal || !canWrite || !aliveRef.current || busyProposalRef.current) return false;
      busyProposalRef.current = true;
      setBusyProposalAction(action);
      try {
        await decideDirectionOkrProposal(
          directionId,
          proposal.id,
          {
            tenure_id: guidance.tenure_id || board?.tenure_id || undefined,
            expected_version: proposal.revision,
            decision: action,
            ...(action === "snooze" ? { snooze_days: 14 } : {}),
            ...(feedback ? { feedback } : {}),
          },
          { manager, owner },
        );
        if (!aliveRef.current) return false;
        const toastKey =
          action === "accept"
            ? "task-workspace.okr_toast_adopted"
            : action === "adjust"
              ? "task-workspace.okr_toast_adjusted"
              : action === "snooze"
                ? "task-workspace.okr_toast_snoozed"
                : "task-workspace.okr_toast_muted";
        toast(t(toastKey), "ok");
        reloadAll();
        return true;
      } catch (err) {
        if (!aliveRef.current) return false;
        // Preserve an adjustment draft and its proposal exactly as typed. Other actions can
        // safely refresh after a conflict or transient failure.
        if (action !== "adjust") reloadAll();
        toast(t("task-workspace.okr_action_failed", { error: errorText(err) }), "error");
        return false;
      } finally {
        busyProposalRef.current = false;
        if (aliveRef.current) setBusyProposalAction(null);
      }
    },
    [board?.tenure_id, canWrite, directionId, guidance, manager, owner, reloadAll],
  );

  const handleRollover = useCallback(
    async (action: OkrRolloverAction, nextTitle?: string) => {
      const cycleSnap = board?.cycle;
      if (!cycleSnap || !canWrite || !aliveRef.current || busyProposalRef.current) return;
      busyProposalRef.current = true;
      setBusyProposalAction(action);
      try {
        const nowIso = new Date().toISOString();
        const nextEndIso = new Date(Date.now() + 30 * 24 * 60 * 60 * 1000).toISOString();
        await rolloverDirectionOkrCycle(
          directionId,
          cycleSnap.cycle.id,
          {
            tenure_id: board.tenure_id || undefined,
            expected_revision: cycleSnap.revision,
            action,
            review_confirmed: true,
            ...(action === "archive_and_start_next" && nextTitle
              ? {
                  next_cycle: {
                    id: `cycle_${Date.now()}`,
                    direction_id: directionId,
                    tenure_id: board.tenure_id || cycleSnap.cycle.tenure_id,
                    title: nextTitle,
                    phase: "tracking",
                    period_start: nowIso,
                    period_end: nextEndIso,
                    status: "active",
                    metrics: cycleSnap.metrics,
                    series: cycleSnap.series,
                  },
                }
              : {}),
          },
          { manager, owner },
        );
        if (!aliveRef.current) return;
        toast(t("task-workspace.okr_toast_rollover_done"), "ok");
        reloadAll();
      } catch (err) {
        if (!aliveRef.current) return;
        toast(t("task-workspace.okr_action_failed", { error: errorText(err) }), "error");
        reloadAll();
      } finally {
        busyProposalRef.current = false;
        if (aliveRef.current) setBusyProposalAction(null);
      }
    },
    [board, canWrite, directionId, manager, owner, reloadAll],
  );

  const history = historyResult?.key === detailKey ? historyResult.page : null;
  const currentHistoryLoaded = historyLoadedKey === detailKey;

  const disclosureEntries = useMemo(() => {
    if (history) return history.entries ?? [];
    return activeSeries?.recent_entries ?? [];
  }, [activeSeries, history]);

  const pastCycles = useMemo(() => {
    return archiveCycles.filter((c) => c.cycle.id !== cycleId);
  }, [archiveCycles, cycleId]);

  // Silent graceful degradation when host does not support OKR records or routes.
  if (unavailable) return null;

  // Quiet inline placeholder while initial read resolves (never loud or bulky).
  if (loading && !board) return null;

  // Transient error: compact inline retry bar rather than loud modal/card.
  if (!board && loadError) {
    return (
      <section
        className="tw-okr-empty-bar"
        data-ui-placement={dataUiPlacement}
        data-testid="tw-okr-error-bar"
        aria-label={t("task-workspace.okr_section_heading")}
      >
        <div className="flex min-w-0 items-center gap-2 text-submeta text-ink-3">
          <Icon name="target" size={14} className="shrink-0" />
          <span className="truncate">{t("task-workspace.okr_load_error")}</span>
        </div>
        <Button tone="quiet" size="sm" icon="retry" onClick={reloadAll} testId="tw-okr-retry">
          {t("task-workspace.retry")}
        </Button>
      </section>
    );
  }

  if (!board) return null;

  const hasCycle = Boolean(board.cycle);
  const proposal = guidance?.proposal;
  const hasVisibleProposal = Boolean(
    proposal &&
      (proposal.status === "proposed" ||
        proposal.status === "draft" ||
        proposal.status === "adjustment_requested"),
  );
  const isMuted = Boolean(guidance?.muted);
  const isSnoozed = guidance?.state === "snoozed";

  // Direction-level UI visibility switch is OFF: render only a minimal one-line restore strip.
  if (!board.controls.ui_visible) {
    return (
      <section
        className="tw-okr-empty-bar"
        data-ui-placement={dataUiPlacement}
        data-testid="tw-okr-hidden-bar"
        aria-label={t("task-workspace.okr_section_heading")}
      >
        <div className="flex min-w-0 items-center gap-2 text-submeta text-ink-3">
          <Icon name="eyeOff" size={14} className="shrink-0" />
          <span className="truncate">{t("task-workspace.okr_hidden_for_direction")}</span>
        </div>
        {canWrite && (
          <Button
            tone="quiet"
            size="sm"
            busy={busyControl === "ui_visible"}
            testId="tw-okr-restore-visible"
            onClick={() => handleToggleControl("ui_visible", true)}
          >
            {t("task-workspace.okr_show_section")}
          </Button>
        )}
      </section>
    );
  }

  // Lightweight single-line empty state when no cycle and no active proposal exist.
  if (!hasCycle && !hasVisibleProposal) {
    return (
      <section
        className="flex flex-col gap-2"
        data-ui-placement={dataUiPlacement}
        data-testid="tw-okr-empty-bar"
        aria-label={t("task-workspace.okr_section_heading")}
      >
        <div className="tw-okr-empty-bar">
          <div className="flex min-w-0 flex-1 items-center gap-2 text-submeta text-ink-3">
            <Icon name={isMuted ? "bellOff" : "target"} size={14} className="shrink-0" />
            <span className="truncate">
              {isMuted
                ? t("task-workspace.okr_empty_muted")
                : isSnoozed
                  ? t("task-workspace.okr_empty_snoozed")
                  : t("task-workspace.okr_empty_guidance")}
            </span>
          </div>
          <div className="flex shrink-0 items-center gap-1">
            {isMuted && canWrite && (
              <Button
                tone="secondary"
                size="sm"
                busy={busyControl === "unmute"}
                testId="tw-okr-unmute-btn"
                onClick={handleUnmute}
              >
                {t("task-workspace.okr_resume_guidance")}
              </Button>
            )}
            <IconButton
              icon="sliders"
              size={26}
              iconSize={13}
              label={t("task-workspace.okr_controls_heading")}
              active={controlsOpen}
              testId="tw-okr-controls-trigger"
              onClick={() => setControlsOpen((v) => !v)}
            />
          </div>
        </div>
        {collectionVisible && board.collection_binding && (
          <OkrCollectionPanel
            binding={board.collection_binding}
            canWrite={canWrite}
            directionId={directionId}
            tenureId={board.tenure_id}
            manager={manager}
            owner={owner}
            placement={collectionPlacement}
            onReload={reloadAll}
          />
        )}
        {controlsOpen && (
          <OkrControlsPanel
            controls={board.controls}
            muted={isMuted}
            canWrite={canWrite}
            busyKey={busyControl}
            onToggleControl={handleToggleControl}
            onUnmute={handleUnmute}
            onClose={() => setControlsOpen(false)}
          />
        )}
      </section>
    );
  }

  const metricCard = activeMetricBoard && (
    <OkrMetricCard
      metricBoard={activeMetricBoard}
      timeWindow={timeWindow}
      onSelectWindow={setTimeWindow}
      onRefresh={reloadAll}
      nowMs={nowMs}
    />
  );

  return (
    <section
      className="tw-okr-section"
      data-ui-placement={dataUiPlacement}
      data-testid="tw-okr-section"
      aria-label={t("task-workspace.okr_section_heading")}
    >
      {/* Calm flat section header */}
      <div className="tw-okr-header">
        <div className="flex min-w-0 flex-1 flex-col gap-0.5">
          <div className="flex flex-wrap items-center gap-2">
            <h3 className="tw-overview-heading">
              {t("task-workspace.okr_section_heading")}
            </h3>
            {board.cycle && (
              <span className="tw-okr-pill" data-tone={board.cycle.cycle.status === "active" ? "accent" : "muted"}>
                {phaseStatusLabel(board.cycle.cycle.phase, board.cycle.cycle.status)}
              </span>
            )}
            {board.cycle && !board.controls.target_accepted && (
              <span className="tw-okr-pill" data-tone="attention" data-testid="tw-okr-target-unaccepted-badge">
                {t("task-workspace.okr_target_pending_acceptance")}
              </span>
            )}
          </div>
          {board.cycle && (
            <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
              <span
                className={
                  hasKeyResults
                    ? "whitespace-pre-wrap break-words text-card-title font-semibold text-ink"
                    : "truncate text-card-title font-semibold text-ink"
                }
                data-testid="tw-okr-cycle-title"
              >
                {board.cycle.cycle.title}
              </span>
              {board.cycle.cycle.objective && (
                <span
                  className={
                    hasKeyResults
                      ? "whitespace-pre-wrap break-words text-submeta text-ink-2"
                      : "truncate text-submeta text-ink-2"
                  }
                  data-testid="tw-okr-cycle-objective"
                >
                  {board.cycle.cycle.objective}
                </span>
              )}
            </div>
          )}
        </div>

        <div className="flex shrink-0 items-center gap-1">
          <IconButton
            icon="retry"
            size={28}
            iconSize={13}
            label={t("task-workspace.refresh")}
            testId="tw-okr-refresh"
            onClick={reloadAll}
          />
          <IconButton
            icon="sliders"
            size={28}
            iconSize={13}
            label={t("task-workspace.okr_controls_heading")}
            active={controlsOpen}
            testId="tw-okr-controls-trigger"
            onClick={() => setControlsOpen((v) => !v)}
          />
        </div>
      </div>

      {/* Four-way independent permission controls panel */}
      {controlsOpen && (
        <OkrControlsPanel
          controls={board.controls}
          muted={isMuted}
          canWrite={canWrite}
          busyKey={busyControl}
          onToggleControl={handleToggleControl}
          onUnmute={handleUnmute}
          onClose={() => setControlsOpen(false)}
        />
      )}

      {/* Proactive guidance proposal or achieved rollover banner */}
      {guidance && (
        <OkrProposalCard
          proposal={guidance.proposal}
          canDecide={guidance.can_decide}
          proposalExpired={guidance.proposal_expired}
          cycle={board.cycle}
          review={guidance.review}
          canWrite={canWrite}
          busyAction={busyProposalAction}
          onDecide={handleDecide}
          onRollover={handleRollover}
        />
      )}

      {/* Judgment-first key results when the cycle carries them; otherwise the metric-first legacy board. */}
      {hasKeyResults ? (
        <OkrKeyResultList
          keyResults={keyResults}
          metricBoards={board.metrics}
          timeWindow={timeWindow}
          onSelectWindow={setTimeWindow}
          onRefresh={reloadAll}
          nowMs={nowMs}
        />
      ) : board.metrics.length > 1 && activeMetricBoard ? (
        <>
          <Tabs
            idBase={krTabsId}
            label={t("task-workspace.okr_kr_list_label")}
            value={activeMetricBoard.metric.id}
            onChange={setSelectedMetricId}
            data-testid="tw-okr-kr-strip"
            items={board.metrics.map((mb): TabItem<string> => ({
              id: mb.metric.id,
              label: mb.metric.title,
              testId: `tw-okr-kr-tab-${mb.metric.id}`,
            }))}
          />
          <TabPanel idBase={krTabsId} id={activeMetricBoard.metric.id}>
            {metricCard}
          </TabPanel>
        </>
      ) : metricCard}

      {/* Default-collapsed opt-in custom detail view (same-snapshot read-only ContextView) */}
      {hasCycle && (
        <OkrPresentationPanel
          key={`${directionId}\u0000${tenureId}\u0000${cycleId}\u0000${manager ?? ""}\u0000${owner}`}
          directionId={directionId}
          tenureId={tenureId || undefined}
          manager={manager}
          owner={owner}
          refreshTick={refreshTick + localReload}
          initialPresentation={board.presentation}
        />
      )}

      {/* Collapsible recent changes & milestones */}
      {hasCycle && (
        <OkrHistoryDisclosure
          metric={activeMetricBoard?.metric ?? null}
          entries={disclosureEntries}
          evidence={history?.evidence ?? []}
          pastCycles={pastCycles}
          historyLoaded={currentHistoryLoaded}
          historyLoading={historyLoading}
          archiveLoaded={archiveLoaded}
          archiveLoading={archiveLoading}
          onRequestHistory={requestHistory}
        />
      )}

      {collectionVisible && board.collection_binding && (
        <OkrCollectionPanel
          binding={board.collection_binding}
          canWrite={canWrite}
          directionId={directionId}
          tenureId={board.tenure_id}
          manager={manager}
          owner={owner}
          placement={collectionPlacement}
          onReload={reloadAll}
        />
      )}
    </section>
  );
}

function newCollectionRequestId(): string {
  let random: string;
  try {
    random =
      typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
        ? crypto.randomUUID()
        : `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
  } catch {
    random = `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
  }
  return `web-${random}`.slice(0, 128);
}

function manualStateLabel(state: OkrCollectionBinding["manual_state"]): string {
  switch (state) {
    case "accepted":
      return t("task-workspace.okr_collection_state_accepted");
    case "execution":
      return t("task-workspace.okr_collection_state_execution");
    case "committed":
      return t("task-workspace.okr_collection_state_committed");
    case "failed":
      return t("task-workspace.okr_collection_state_failed");
    case "unknown":
      return t("task-workspace.okr_collection_state_unknown");
    default:
      return "";
  }
}

function collectionStatusLabel(binding: OkrCollectionBinding): string {
  const manual = manualStateLabel(binding.manual_state);
  if (manual) return manual;
  switch (binding.state) {
    case "bound":
      return t("task-workspace.okr_collection_active");
    case "off":
      return t("task-workspace.okr_collection_unauthorized");
    case "unbound":
      return t("task-workspace.okr_collection_unconfigured");
    default:
      return t("task-workspace.okr_collection_status_unavailable");
  }
}

function collectionStatusTone(binding: OkrCollectionBinding): "accent" | "attention" | "muted" {
  if (binding.manual_state === "failed" || binding.manual_state === "unknown") return "attention";
  if (binding.state === "bound" || binding.manual_state === "committed") return "accent";
  if (binding.state === "off" || binding.state === "unavailable") return "attention";
  return "muted";
}

function collectionReasonText(reason?: string): string {
  switch (reason) {
    case "already_running":
      return t("task-workspace.okr_collection_reason_busy");
    case "not_eligible":
      return t("task-workspace.okr_collection_reason_not_eligible");
    case "unknown":
      return t("task-workspace.okr_collection_reason_unknown");
    default:
      return t("task-workspace.okr_collection_reason_failed");
  }
}

interface OkrCollectionPanelProps {
  binding: OkrCollectionBinding;
  canWrite: boolean;
  directionId: string;
  tenureId: string;
  manager?: string;
  owner: string;
  placement?: string;
  onReload: () => void;
}

// Optional, default-hidden owner action (#41000). It only exists on a server
// that publishes collection_binding; older hubs simply render nothing.
function OkrCollectionPanel({
  binding,
  canWrite,
  directionId,
  tenureId,
  manager,
  owner,
  placement,
  onReload,
}: OkrCollectionPanelProps) {
  const [busy, setBusy] = useState<"run" | "authorize" | null>(null);
  const [outcome, setOutcome] = useState<OkrCollectionRunResult | null>(null);
  const aliveRef = useRef(true);
  const busyRef = useRef<"run" | "authorize" | null>(null);
  const scopeEpochRef = useRef(0);
  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
      scopeEpochRef.current += 1;
      busyRef.current = null;
    };
  }, []);

  useEffect(() => {
    scopeEpochRef.current += 1;
    busyRef.current = null;
    setBusy(null);
    setOutcome(null);
  }, [directionId, tenureId, manager, owner]);

  const runCollection = useCallback(async () => {
    if (busyRef.current !== null) return;
    const epoch = scopeEpochRef.current;
    busyRef.current = "run";
    setBusy("run");
    setOutcome(null);
    try {
      const result = await runDirectionOkrCollection(
        directionId,
        newCollectionRequestId(),
        { manager, owner, tenureId: tenureId || undefined },
      );
      if (!aliveRef.current || scopeEpochRef.current !== epoch) return;
      setOutcome(result);
      if (result.state === "committed") {
        toast(t("task-workspace.okr_collection_run_done"), "ok");
      }
      // Reload the authoritative board; the response timestamp is never trusted alone.
      onReload();
    } catch (err) {
      if (!aliveRef.current || scopeEpochRef.current !== epoch) return;
      toast(t("task-workspace.okr_action_failed", { error: errorText(err) }), "error");
      onReload();
    } finally {
      if (aliveRef.current && scopeEpochRef.current === epoch) {
        busyRef.current = null;
        setBusy(null);
      }
    }
  }, [directionId, manager, owner, tenureId, onReload]);

  const authorizeCollector = useCallback(async () => {
    if (busyRef.current !== null) return;
    const epoch = scopeEpochRef.current;
    busyRef.current = "authorize";
    setBusy("authorize");
    try {
      await authorizeDirectionOkrCollection(directionId, {
        manager,
        owner,
        tenureId: tenureId || undefined,
      });
      if (!aliveRef.current || scopeEpochRef.current !== epoch) return;
      toast(t("task-workspace.okr_collection_authorize_done"), "ok");
      onReload();
    } catch (err) {
      if (!aliveRef.current || scopeEpochRef.current !== epoch) return;
      toast(t("task-workspace.okr_action_failed", { error: errorText(err) }), "error");
    } finally {
      if (aliveRef.current && scopeEpochRef.current === epoch) {
        busyRef.current = null;
        setBusy(null);
      }
    }
  }, [directionId, manager, owner, tenureId, onReload]);

  const measuredAt = binding.last_measured_at
    ? formatDate(binding.last_measured_at, { dateStyle: "medium", timeStyle: "short" })
    : "";
  const pending = binding.manual_state === "accepted" || binding.manual_state === "execution";
  const outcomeText = outcome
    ? [manualStateLabel(outcome.state), outcome.reason ? collectionReasonText(outcome.reason) : ""]
        .filter(Boolean)
        .join(" — ")
    : "";
  const canRun = canWrite && Boolean(binding.manual_allowed);
  const canAuthorize = canWrite && !binding.manual_allowed && binding.state === "bound";

  return (
    <div
      className="tw-okr-controls-panel"
      data-ui-placement={placement}
      data-testid="tw-okr-collection-panel"
    >
      <div className="flex flex-wrap items-center gap-2">
        <Icon name="activity" size={14} className="shrink-0 text-ink-2" />
        <span className="text-card-title text-sm font-semibold text-ink">
          {t("task-workspace.okr_collection_panel_heading")}
        </span>
        <span
          className="tw-okr-pill"
          data-tone={collectionStatusTone(binding)}
          data-testid="tw-okr-collection-status"
        >
          {collectionStatusLabel(binding)}
        </span>
      </div>
      <div className="flex min-w-0 flex-col gap-1 text-submeta text-ink-3">
        {measuredAt ? (
          <span data-testid="tw-okr-collection-measured">
            {t("task-workspace.okr_last_measured_prefix")}: {measuredAt}
          </span>
        ) : (
          <span>{t("task-workspace.okr_collection_no_measurement")}</span>
        )}
        {pending && (
          <span data-testid="tw-okr-collection-pending">
            {t("task-workspace.okr_collection_request_pending")}
          </span>
        )}
        {outcomeText && (
          <span data-testid="tw-okr-collection-outcome">{outcomeText}</span>
        )}
      </div>
      {(canRun || canAuthorize) && (
        <div className="flex flex-wrap items-center gap-2">
          {canRun && (
            <Button
              tone="primary"
              size="sm"
              icon="play"
              busy={busy === "run"}
              disabled={busy !== null}
              testId="tw-okr-collection-run"
              onClick={runCollection}
            >
              {t("task-workspace.okr_collection_run_action")}
            </Button>
          )}
          {canAuthorize && (
            <Button
              tone="secondary"
              size="sm"
              icon="shield-check"
              busy={busy === "authorize"}
              disabled={busy !== null}
              testId="tw-okr-collection-authorize"
              onClick={authorizeCollector}
            >
              {t("task-workspace.okr_collection_authorize_action")}
            </Button>
          )}
        </div>
      )}
    </div>
  );
}
