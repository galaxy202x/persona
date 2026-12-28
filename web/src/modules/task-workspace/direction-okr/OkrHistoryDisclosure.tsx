// Collapsible measurement history, judgment milestones and past cycles.
import { useState } from "react";
import { t } from "../../../i18n";
import { DisclosureChevron, DisclosurePanel } from "../../../ui/Disclosure";
import { Icon } from "../../../ui/icons";
import { When } from "../../../ui/When";
import type {
  OkrCycleHistory,
  OkrEvidence,
  OkrMetricSpec,
  OkrTrendEntry,
} from "../api";
import { extractMilestones, formatOkrDelta } from "./okr-model";

export interface OkrHistoryDisclosureProps {
  metric: OkrMetricSpec | null;
  entries: readonly OkrTrendEntry[];
  evidence: readonly OkrEvidence[];
  pastCycles: readonly OkrCycleHistory[];
  historyLoaded: boolean;
  historyLoading: boolean;
  archiveLoaded: boolean;
  archiveLoading: boolean;
  onRequestHistory: () => void;
}

export function OkrHistoryDisclosure({
  metric,
  entries,
  evidence,
  pastCycles,
  historyLoaded,
  historyLoading,
  archiveLoaded,
  archiveLoading,
  onRequestHistory,
}: OkrHistoryDisclosureProps) {
  const [changesOpen, setChangesOpen] = useState(false);
  const [milestonesOpen, setMilestonesOpen] = useState(false);

  const milestones = extractMilestones(evidence);
  const reversedEntries = entries.slice().reverse();

  const toggleChanges = () => {
    const next = !changesOpen;
    setChangesOpen(next);
    if (next && !historyLoaded) onRequestHistory();
  };

  const toggleMilestones = () => {
    const next = !milestonesOpen;
    setMilestonesOpen(next);
    if (next && (!historyLoaded || !archiveLoaded)) onRequestHistory();
  };

  return (
    <div className="tw-okr-disclosures" data-testid="tw-okr-disclosures">
      <div className="tw-okr-disclosure-item">
        <button
          type="button"
          aria-expanded={changesOpen}
          onClick={toggleChanges}
          className="tw-okr-disclosure-btn"
          data-testid="tw-okr-toggle-changes"
        >
          <DisclosureChevron open={changesOpen} />
          <span>
            {t("task-workspace.okr_measurements_disclosure", { count: reversedEntries.length })}
          </span>
        </button>
        <DisclosurePanel open={changesOpen}>
          <div className="tw-okr-disclosure-body" data-testid="tw-okr-changes-list">
            {historyLoading && reversedEntries.length === 0 ? (
              <p className="text-submeta text-ink-3">{t("task-workspace.okr_history_loading")}</p>
            ) : reversedEntries.length === 0 ? (
              <p className="text-submeta text-ink-3">{t("task-workspace.okr_changes_empty")}</p>
            ) : (
              reversedEntries.map((entry) => {
                const improving =
                  metric?.direction === "lower_is_better" ? entry.delta < 0 : entry.delta > 0;
                const worsening =
                  metric?.direction === "lower_is_better" ? entry.delta > 0 : entry.delta < 0;
                const tone = improving ? "good" : worsening ? "bad" : "neutral";
                return (
                  <div key={entry.id} className="tw-okr-change-row">
                    <span className="min-w-0 flex-1 truncate text-submeta text-ink-2">
                      {entry.to_measured_at ? (
                        <When at={entry.to_measured_at} />
                      ) : (
                        t("task-workspace.okr_measurement_without_time")
                      )}
                    </span>
                    <span
                      className="tw-okr-point-delta shrink-0 tabular-nums"
                      data-tone={tone}
                    >
                      {formatOkrDelta(entry.delta, metric?.unit)}
                    </span>
                  </div>
                );
              })
            )}
          </div>
        </DisclosurePanel>
      </div>

      <div className="tw-okr-disclosure-item">
        <button
          type="button"
          aria-expanded={milestonesOpen}
          onClick={toggleMilestones}
          className="tw-okr-disclosure-btn"
          data-testid="tw-okr-toggle-milestones"
        >
          <DisclosureChevron open={milestonesOpen} />
          <span>
            {t("task-workspace.okr_milestones_disclosure", {
              count: milestones.length + pastCycles.length,
            })}
          </span>
        </button>
        <DisclosurePanel open={milestonesOpen}>
          <div className="tw-okr-disclosure-body" data-testid="tw-okr-milestones-list">
            {(historyLoading || archiveLoading) &&
            milestones.length === 0 &&
            pastCycles.length === 0 ? (
              <p className="text-submeta text-ink-3">{t("task-workspace.okr_history_loading")}</p>
            ) : milestones.length === 0 && pastCycles.length === 0 ? (
              <p className="text-submeta text-ink-3">{t("task-workspace.okr_milestones_empty")}</p>
            ) : (
              <>
                {milestones.map((ms) => (
                  <div key={ms.id} className="tw-okr-milestone-row">
                    <Icon name="check" size={12} className="shrink-0 text-green" />
                    <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                      <span className="truncate text-submeta font-medium text-ink">
                        {ms.title || ms.reference || ms.id}
                      </span>
                      {ms.detail && (
                        <span className="truncate text-submeta text-ink-3">{ms.detail}</span>
                      )}
                    </div>
                    {ms.occurred_at && (
                      <When at={ms.occurred_at} className="shrink-0 text-submeta text-ink-3" />
                    )}
                  </div>
                ))}
                {pastCycles.map((item) => (
                  <div key={item.cycle.id} className="tw-okr-milestone-row">
                    <Icon name="archive" size={12} className="shrink-0 text-ink-3" />
                    <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                      <span className="truncate text-submeta font-medium text-ink">
                        {item.cycle.title}
                      </span>
                      {item.cycle.objective && (
                        <span className="truncate text-submeta text-ink-3">
                          {item.cycle.objective}
                        </span>
                      )}
                    </div>
                    <span className="tw-okr-pill" data-tone="muted">
                      {item.cycle.status === "completed"
                        ? t("task-workspace.okr_status_completed")
                        : t("task-workspace.okr_status_archived")}
                    </span>
                  </div>
                ))}
              </>
            )}
          </div>
        </DisclosurePanel>
      </div>
    </div>
  );
}
