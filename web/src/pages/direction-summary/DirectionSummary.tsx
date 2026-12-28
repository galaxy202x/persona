// Standalone four-section bird's-eye overview for a direction detail screen.
// Loaded lazily inside DirectionDetail so cold first-screen budgets stay untouched.
// Consumes only public i18n, lib, ui, and DirectionMarks boundaries.
import { useState } from "react";
import { t } from "../../i18n";
import type { DirectionTaskState } from "../../lib/direction-tree";
import { when, whenExact } from "../../lib/format";
import { stateName } from "../../lib/state-labels";
import { isMeaningfulTime } from "../../lib/times";
import type { TodoWaitKind } from "../../lib/todo-wait-wire";
import { Icon } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";
import { DirectionStateText } from "../../views/DirectionMarks";

export interface DirectionSummaryRunningItem {
  id: string;
  title: string;
  state: DirectionTaskState;
  waitKind?: TodoWaitKind;
  clickable?: boolean;
}

export interface DirectionSummaryDecisionItem {
  taskId: string;
  title: string;
  question?: string;
  costOfWaiting?: string;
}

export interface DirectionSummaryProps {
  /** Owner-written direction notes from /api/v1/assistant/leaders (real hub field; never relabeled as goal). */
  notes?: string;
  notesAt?: string | null;
  /** Latest progress.reached reported by the direction lead (never presented as verified delivery). */
  reached?: string;
  reachedAt?: string;
  /** Whether the direction lead has submitted a progress snapshot (even if it omitted `reached`). */
  hasProgressReport: boolean;
  directionLoading: boolean;
  directionFailed: boolean;
  /** Live execution state taken strictly from the scoped direction tree, never from progress.doing or legacy todo lists. */
  runningStatus: "loading" | "unavailable" | "ready";
  /** True only when the hub direction tree reports active execution (`running: true`). */
  runningActive: boolean;
  runningItems: readonly DirectionSummaryRunningItem[];
  runningTotalCount: number;
  /** Current pending ask status, strictly distinguishing loading, unavailable, and confirmed empty. */
  decisionStatus: "loading" | "unavailable" | "ready";
  decisionLoading: boolean;
  decisionDetailFailed: boolean;
  decision: DirectionSummaryDecisionItem | null;
  pendingTotalCount: number;
  onOpenTask: (taskId: string) => void;
}

const RUNNING_PREVIEW_LIMIT = 2;
const LONG_NOTES_CHARS = 120;
const LONG_NOTES_LINES = 3;

function isLongNotes(text: string): boolean {
  if (text.length > LONG_NOTES_CHARS) return true;
  let lines = 1;
  for (let i = 0; i < text.length; i += 1) {
    if (text.charCodeAt(i) === 10) {
      lines += 1;
      if (lines > LONG_NOTES_LINES) return true;
    }
  }
  return false;
}

export function DirectionSummary({
  notes,
  notesAt,
  reached,
  reachedAt,
  hasProgressReport,
  directionLoading,
  directionFailed,
  runningStatus,
  runningActive,
  runningItems,
  runningTotalCount,
  decisionStatus,
  decisionLoading,
  decisionDetailFailed,
  decision,
  pendingTotalCount,
  onOpenTask,
}: DirectionSummaryProps) {
  const [notesExpanded, setNotesExpanded] = useState(false);
  const cleanNotes = notes?.trim() || "";
  const collapsibleNotes = isLongNotes(cleanNotes);
  const validNotesAt = notesAt && isMeaningfulTime(notesAt) ? notesAt : undefined;
  const cleanReached = reached?.trim() || "";
  const validReachedAt = reachedAt && isMeaningfulTime(reachedAt) ? reachedAt : undefined;
  const previewRunning = runningItems.slice(0, RUNNING_PREVIEW_LIMIT);
  const extraRunning = Math.max(0, runningTotalCount - previewRunning.length);
  const isLiveRunning = runningStatus === "ready" && runningActive;
  const hasTasksWithoutActiveAgent = runningStatus === "ready" && !runningActive && previewRunning.length > 0;
  const extraPending = Math.max(0, pendingTotalCount - (decision ? 1 : 0));

  return (
    <section
      data-testid="direction-summary"
      aria-label={t("direction-summary.region_label")}
      className="mt-3 grid min-w-0 grid-cols-1 gap-2.5 sm:grid-cols-2"
    >
      <div
        data-testid="direction-summary-notes"
        className="min-w-0 rounded-card border border-line bg-inset p-3"
      >
        <div className="flex flex-wrap items-center justify-between gap-2 text-label text-ink-2">
          <h2 className="inline-flex min-w-0 items-center gap-1.5 font-medium text-ink">
            <Icon name="file" size={13} className="shrink-0 text-ink-3" />
            <span>{t("direction-summary.notes_heading")}</span>
          </h2>
          {cleanNotes && validNotesAt && (
            <time
              dateTime={validNotesAt}
              title={whenExact(validNotesAt)}
              className="min-w-0 max-w-full text-submeta text-ink-3 [overflow-wrap:anywhere]"
            >
              {t("direction-summary.notes_updated", { time: when(validNotesAt) })}
            </time>
          )}
        </div>
        {cleanNotes ? (
          <>
            <p
              data-testid="direction-summary-notes-body"
              className={
                collapsibleNotes && !notesExpanded
                  ? "mt-1.5 line-clamp-3 text-meta leading-relaxed text-ink whitespace-pre-wrap [overflow-wrap:anywhere]"
                  : "mt-1.5 text-meta leading-relaxed text-ink whitespace-pre-wrap [overflow-wrap:anywhere]"
              }
            >
              {cleanNotes}
            </p>
            {collapsibleNotes && (
              <button
                type="button"
                data-testid="direction-summary-notes-toggle"
                aria-expanded={notesExpanded}
                onClick={() => setNotesExpanded((open) => !open)}
                className="mt-1 inline-flex min-h-8 items-center rounded-control px-1.5 text-label font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent max-sm:min-h-11 pointer-coarse:min-h-11"
              >
                {notesExpanded ? t("direction-summary.notes_collapse") : t("direction-summary.notes_expand")}
              </button>
            )}
          </>
        ) : directionLoading ? (
          <p className="mt-1.5 text-label text-ink-3">{t("direction-summary.notes_loading")}</p>
        ) : directionFailed ? (
          <p className="mt-1.5 text-label text-ink-3">{t("direction-summary.notes_unavailable")}</p>
        ) : (
          <p className="mt-1.5 text-label text-ink-3">{t("direction-summary.notes_empty")}</p>
        )}
      </div>

      <div
        data-testid="direction-summary-reached"
        className="min-w-0 rounded-card border border-line bg-inset p-3"
      >
        <div className="flex flex-wrap items-center justify-between gap-2 text-label text-ink-2">
          <h2 className="inline-flex min-w-0 items-center gap-1.5 font-medium text-ink">
            <Icon name="clock" size={13} className="shrink-0 text-ink-3" />
            <span>{t("direction-summary.reached_heading")}</span>
          </h2>
        </div>
        {cleanReached ? (
          <>
            <p className="mt-1.5 text-meta leading-relaxed text-ink whitespace-normal [overflow-wrap:anywhere]">{cleanReached}</p>
            <p className="mt-1.5 text-submeta text-ink-3">
              {validReachedAt ? (
                <time dateTime={validReachedAt} title={whenExact(validReachedAt)}>
                  {t("direction-summary.reached_reported_at", { time: when(validReachedAt) })}
                </time>
              ) : (
                t("direction-summary.reached_reported_unknown_time")
              )}
            </p>
          </>
        ) : hasProgressReport ? (
          <>
            <p className="mt-1.5 text-label text-ink-2">{t("direction-summary.reached_no_new_result")}</p>
            <p className="mt-1.5 text-submeta text-ink-3">
              {validReachedAt ? (
                <time dateTime={validReachedAt} title={whenExact(validReachedAt)}>
                  {t("direction-summary.reached_reported_at", { time: when(validReachedAt) })}
                </time>
              ) : (
                t("direction-summary.reached_reported_unknown_time")
              )}
            </p>
          </>
        ) : directionLoading ? (
          <p className="mt-1.5 text-label text-ink-3">{t("direction-summary.reached_loading")}</p>
        ) : directionFailed ? (
          <p className="mt-1.5 text-label text-ink-3">{t("direction-summary.reached_unavailable")}</p>
        ) : (
          <p className="mt-1.5 text-label text-ink-3">{t("direction-summary.reached_empty")}</p>
        )}
      </div>

      <div
        data-testid="direction-summary-running"
        className="min-w-0 rounded-card border border-line bg-inset p-3"
      >
        <div className="flex flex-wrap items-center justify-between gap-2 text-label text-ink-2">
          <h2 className="inline-flex min-w-0 items-center gap-1.5 font-medium text-ink">
            {isLiveRunning ? <StatusMark state="working" size="sm" label={false} /> : <Icon name="activity" size={13} className="shrink-0 text-ink-3" />}
            <span>{t("direction-summary.running_heading")}</span>
          </h2>
        </div>
        {runningStatus === "loading" ? (
          <p className="mt-1.5 text-label text-ink-3">{t("direction-summary.running_loading")}</p>
        ) : runningStatus === "unavailable" ? (
          <p className="mt-1.5 text-label text-ink-3">{t("direction-summary.running_unavailable")}</p>
        ) : previewRunning.length > 0 ? (
          <>
            {hasTasksWithoutActiveAgent && (
              <p className="mt-1.5 text-submeta text-ink-3">{t("direction-summary.running_no_active_agent")}</p>
            )}
            <ul className="mt-1.5 flex flex-col gap-1">
              {previewRunning.map((item) => (
                <li key={item.id} className="min-w-0">
                  {item.clickable !== false ? (
                    <button
                      type="button"
                      onClick={() => onOpenTask(item.id)}
                      className="flex w-full min-w-0 items-center justify-between gap-2 rounded-control px-1.5 py-1.5 text-left text-meta text-ink transition-colors hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent max-sm:min-h-11 pointer-coarse:min-h-11"
                    >
                      <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{item.title}</span>
                      <DirectionStateText state={item.state} waitKind={item.waitKind} />
                    </button>
                  ) : (
                    <div className="flex min-w-0 items-center justify-between gap-2 px-1.5 py-1 text-meta text-ink">
                      <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{item.title}</span>
                      <span className="shrink-0 text-submeta font-semibold text-orange">{stateName("working")}</span>
                    </div>
                  )}
                </li>
              ))}
            </ul>
            {extraRunning > 0 && (
              <p className="mt-1.5 text-submeta text-ink-3">{t("direction-summary.running_more", { count: extraRunning })}</p>
            )}
          </>
        ) : runningActive ? (
          <p className="mt-1.5 text-meta text-ink-2">{t("direction-summary.running_active_fallback")}</p>
        ) : (
          <p className="mt-1.5 text-label text-ink-3">{t("direction-summary.running_empty")}</p>
        )}
      </div>

      <div
        data-testid="direction-summary-decision"
        className="min-w-0 rounded-card border border-line bg-inset p-3"
      >
        <div className="flex flex-wrap items-center justify-between gap-2 text-label text-ink-2">
          <h2 className="inline-flex min-w-0 items-center gap-1.5 font-medium text-ink">
            {decision || pendingTotalCount > 0 ? (
              <span className="size-1.5 shrink-0 rounded-full bg-status-needs" aria-hidden />
            ) : (
              <Icon name="bell" size={13} className="shrink-0 text-ink-3" />
            )}
            <span>{t("direction-summary.decision_heading")}</span>
          </h2>
        </div>
        {decision ? (
          <div className="mt-1.5 min-w-0">
            <button
              type="button"
              onClick={() => onOpenTask(decision.taskId)}
              className="flex w-full min-w-0 items-center justify-between gap-2 rounded-control px-1.5 py-1.5 text-left text-meta font-medium text-ink transition-colors hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent max-sm:min-h-11 pointer-coarse:min-h-11"
            >
              <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{decision.title}</span>
              <Icon name="chevronRight" size={12} className="shrink-0 text-ink-3" />
            </button>
            {decision.question ? (
              <p className="mt-1 px-1.5 text-meta leading-relaxed text-ink-2 whitespace-normal [overflow-wrap:anywhere]">
                {decision.question}
              </p>
            ) : decisionLoading ? (
              <p className="mt-1 px-1.5 text-label text-ink-3">{t("direction-summary.decision_loading")}</p>
            ) : decisionDetailFailed ? (
              <p className="mt-1 px-1.5 text-label text-ink-3">{t("direction-summary.decision_detail_unavailable")}</p>
            ) : null}
            {decision.costOfWaiting && (
              <p
                data-testid="direction-summary-cost-of-waiting"
                className="mt-1.5 rounded-control bg-field px-2.5 py-1.5 text-label leading-relaxed text-status-needs-ink whitespace-normal [overflow-wrap:anywhere]"
              >
                {t("direction-summary.decision_cost_of_waiting", { cost: decision.costOfWaiting })}
              </p>
            )}
            <p className="mt-1.5 px-1.5 text-submeta text-ink-3">{t("direction-summary.decision_handle_in_needs_you")}</p>
            {extraPending > 0 && (
              <p className="mt-1 px-1.5 text-submeta text-ink-3">{t("direction-summary.decision_more", { count: extraPending })}</p>
            )}
          </div>
        ) : decisionStatus === "loading" || decisionLoading ? (
          <p className="mt-1.5 text-label text-ink-3">{t("direction-summary.decision_loading")}</p>
        ) : decisionStatus === "unavailable" ? (
          <p className="mt-1.5 text-label text-ink-3">{t("direction-summary.decision_unavailable")}</p>
        ) : pendingTotalCount > 0 ? (
          <p className="mt-1.5 text-label text-ink-2">{t("direction-summary.decision_pending_in_list", { count: pendingTotalCount })}</p>
        ) : (
          <p className="mt-1.5 text-label text-ink-3">{t("direction-summary.decision_empty")}</p>
        )}
      </div>
    </section>
  );
}
