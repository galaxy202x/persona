// Supporting metric card for judged key results and metric-only legacy cycles.
// It shows only the measured current value, starting value, trend, measurement time and expiry.
import { useEffect, useMemo } from "react";
import { t } from "../../../i18n";
import { Button } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { onSegmentKey, SegmentedTrack } from "../../../ui/Segmented";
import { When } from "../../../ui/When";
import type { OkrMetricBoard } from "../api";
import {
  buildTrendPoints,
  deriveOkrFreshness,
  filterTrendWindow,
  formatOkrDelta,
  formatOkrValue,
  hasOkrBaselineValue,
  hasOkrCurrentMeasurement,
  isOkrTimedWindowAvailable,
  OKR_TIME_WINDOWS,
  resolveOkrWindowValues,
  selectPrimarySeries,
  type OkrTimeWindow,
} from "./okr-model";
import { OkrTrendChart } from "./OkrTrendChart";

export interface OkrMetricCardProps {
  metricBoard: OkrMetricBoard;
  timeWindow: OkrTimeWindow;
  onSelectWindow: (next: OkrTimeWindow) => void;
  onRefresh?: () => void;
  nowMs: number;
}

export function OkrMetricCard({
  metricBoard,
  timeWindow,
  onSelectWindow,
  onRefresh,
  nowMs,
}: OkrMetricCardProps) {
  const { metric } = metricBoard;
  const seriesState = useMemo(() => selectPrimarySeries(metricBoard), [metricBoard]);
  const freshness = useMemo(() => deriveOkrFreshness(seriesState), [seriesState]);

  const allPoints = useMemo(() => (seriesState ? buildTrendPoints(seriesState) : []), [seriesState]);
  const timedSelectionAvailable = !isOkrTimedWindowAvailable(seriesState, timeWindow);
  const activeWindow: OkrTimeWindow = timedSelectionAvailable ? "all" : timeWindow;
  const windowValues = useMemo(
    () => (seriesState ? resolveOkrWindowValues(seriesState, activeWindow) : null),
    [seriesState, activeWindow],
  );
  const windowed = useMemo(
    () => filterTrendWindow(allPoints, activeWindow, nowMs),
    [allPoints, activeWindow, nowMs],
  );

  useEffect(() => {
    if (seriesState && timedSelectionAvailable) onSelectWindow("all");
  }, [seriesState, timedSelectionAvailable, onSelectWindow]);

  const hasUnavailableTimedWindow = Boolean(
    seriesState &&
      OKR_TIME_WINDOWS.some(
        (window) => window !== "all" && !isOkrTimedWindowAvailable(seriesState, window),
      ),
  );

  const hasCurrent = hasOkrCurrentMeasurement(seriesState);
  const hasBaseline = hasOkrBaselineValue(metric, seriesState);
  const collectionState = seriesState?.collection_state;
  const showCollectionIssue =
    collectionState === "offline" ||
    collectionState === "unauthorized" ||
    collectionState === "unconfigured";
  const showFreshnessIssue = freshness.state !== "fresh";
  const isStale = freshness.state === "stale";

  const freshnessLabel = (() => {
    switch (freshness.state) {
      case "stale":
        return t("task-workspace.okr_data_stale");
      case "missing":
        return t("task-workspace.okr_data_missing");
      case "untrusted":
        return t("task-workspace.okr_data_untrusted");
      case "provisional":
        return t("task-workspace.okr_data_provisional");
      default:
        return null;
    }
  })();

  return (
    <div className="tw-okr-metric-body" data-testid={`tw-okr-metric-${metric.id}`}>
      {(showFreshnessIssue || showCollectionIssue) && (
        <div className="tw-okr-status-strip" data-testid="tw-okr-freshness-strip">
          {freshnessLabel && (
            <span
              className="tw-okr-axis-pill"
              data-axis="freshness"
              data-tone={freshness.state === "stale" || freshness.state === "provisional" ? "attention" : "danger"}
              data-testid="tw-okr-axis-freshness"
            >
              <Icon name="clock" size={12} className="shrink-0" />
              {freshnessLabel}
            </span>
          )}
          {collectionState === "offline" && (
            <span className="tw-okr-axis-pill" data-axis="collection" data-tone="danger" data-testid="tw-okr-axis-collection">
              <Icon name="warning" size={12} className="shrink-0" />
              {t("task-workspace.okr_collection_offline")}
            </span>
          )}
          {collectionState === "unauthorized" && (
            <span className="tw-okr-axis-pill" data-axis="collection" data-tone="attention" data-testid="tw-okr-axis-collection">
              <Icon name="warning" size={12} className="shrink-0" />
              {t("task-workspace.okr_collection_unauthorized")}
            </span>
          )}
          {collectionState === "unconfigured" && (
            <span className="tw-okr-axis-pill" data-axis="collection" data-tone="attention" data-testid="tw-okr-axis-collection">
              <Icon name="activity" size={12} className="shrink-0" />
              {t("task-workspace.okr_collection_unconfigured")}
            </span>
          )}
          {isStale && freshness.lastMeasuredAt && (
            <span className="tw-okr-stale-note" data-testid="tw-okr-stale-timestamp">
              {t("task-workspace.okr_stale_last_valid_prefix")} <When at={freshness.lastMeasuredAt} className="font-medium text-ink" />
            </span>
          )}
          {collectionState === "offline" && onRefresh && (
            <Button tone="quiet" size="sm" icon="retry" testId="tw-okr-recheck-btn" onClick={onRefresh}>
              {t("task-workspace.okr_recheck")}
            </Button>
          )}
        </div>
      )}

      <div className="tw-okr-headline">
        <div className="flex min-w-0 flex-col gap-1">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-meta font-semibold text-ink">{metric.title}</span>
            {metric.statistic && <span className="tw-okr-stat-chip">{metric.statistic}</span>}
            {metric.ratio_scope && (
              <span className="tw-okr-scope-chip" data-testid="tw-okr-ratio-scope">
                {t("task-workspace.okr_ratio_scope", {
                  numerator: metric.ratio_scope.numerator_id,
                  denominator: metric.ratio_scope.denominator_id,
                })}
                {metric.ratio_scope.population_id ? ` · ${metric.ratio_scope.population_id}` : ""}
              </span>
            )}
          </div>

          <div className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5 tabular-nums">
            <span
              className="tw-okr-current-val"
              data-stale={isStale ? "true" : "false"}
              data-empty={hasCurrent ? "false" : "true"}
              data-testid="tw-okr-current-value"
            >
              {hasCurrent && seriesState
                ? formatOkrValue(seriesState.current, metric.unit)
                : t("task-workspace.okr_no_data")}
            </span>
            {isStale && hasCurrent && (
              <span className="text-submeta text-attention">({t("task-workspace.okr_last_valid_label")})</span>
            )}
          </div>
        </div>
      </div>

      {seriesState && (
        <div className="tw-okr-facts-strip tabular-nums">
          <span>
            <span className="text-ink-3">{t("task-workspace.okr_fact_baseline")} </span>
            <span className="font-medium text-ink" data-testid="tw-okr-baseline-value">
              {hasBaseline ? formatOkrValue(seriesState.baseline, metric.unit) : "—"}
            </span>
          </span>
          <span>
            <span className="text-ink-3">{t("task-workspace.okr_fact_net_change")} </span>
            <span className="font-medium text-ink" data-testid="tw-okr-net-change-value">
              {hasCurrent ? formatOkrDelta(seriesState.net_change, metric.unit) : "—"}
            </span>
          </span>
        </div>
      )}

      <div className="tw-okr-window-bar">
        <SegmentedTrack
          role="radiogroup"
          label={t("task-workspace.okr_window_label")}
          className="inline-flex shrink-0 items-center gap-0.5 rounded-control p-0.5"
          thumbClassName="rounded-chip"
        >
          {OKR_TIME_WINDOWS.map((window, index) => {
            const available = isOkrTimedWindowAvailable(seriesState, window);
            const unavailable = window !== "all" && !available;
            const selected = window === activeWindow;
            return (
              <button
                key={window}
                type="button"
                role="radio"
                aria-checked={selected}
                aria-label={unavailable ? `${window}: ${t("task-workspace.okr_window_unavailable")}` : undefined}
                data-testid={`tw-okr-window-${window}`}
                data-available={available ? "true" : "false"}
                data-selected={selected}
                tabIndex={selected ? 0 : -1}
                disabled={unavailable}
                title={unavailable ? t("task-workspace.okr_window_unavailable") : undefined}
                onClick={() => {
                  if (!unavailable && !selected) onSelectWindow(window);
                }}
                onKeyDown={(event) =>
                  onSegmentKey(event, index, OKR_TIME_WINDOWS.length, (next) => {
                    const nextWindow = OKR_TIME_WINDOWS[next]!;
                    if (nextWindow !== activeWindow) onSelectWindow(nextWindow);
                  })
                }
                className="relative z-[1] whitespace-nowrap rounded-chip px-2 py-0.5 text-submeta font-medium transition-colors motion-reduce:transition-none disabled:cursor-not-allowed disabled:opacity-50 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent"
              >
                {window === "all" ? t("task-workspace.okr_window_all") : window}
              </button>
            );
          })}
        </SegmentedTrack>

        <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 text-submeta tabular-nums">
          <span data-testid="tw-okr-window-delta">
            <span className="text-ink-3">
              {t("task-workspace.okr_dim_window_delta", {
                window: activeWindow === "all" ? t("task-workspace.okr_window_all") : activeWindow,
              })}{" "}
            </span>
            <span className="font-medium text-ink">
              {!hasCurrent
                ? t("task-workspace.okr_no_data")
                : windowValues?.delta == null
                  ? t("task-workspace.okr_window_unavailable")
                  : formatOkrDelta(windowValues.delta, metric.unit)}
            </span>
          </span>
          {windowValues?.eventCount != null && (
            <span className="text-ink-3" data-testid="tw-okr-window-event-count">
              {t("task-workspace.okr_window_event_count", { count: windowValues.eventCount })}
            </span>
          )}
          {freshness.lastMeasuredAt && (
            <span className="text-ink-3" data-testid="tw-okr-last-measured">
              {t("task-workspace.okr_last_measured_prefix")}{" "}
              <When at={freshness.lastMeasuredAt} className="text-ink-2" />
            </span>
          )}
        </div>
      </div>

      {hasUnavailableTimedWindow && (
        <p className="text-submeta text-ink-3" data-testid="tw-okr-window-unavailable-note">
          {t("task-workspace.okr_window_timed_unavailable")}
        </p>
      )}

      <OkrTrendChart metric={metric} points={windowed.points} stale={isStale} />
    </div>
  );
}
