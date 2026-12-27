// Task outcomes section (#33451, usage-contract.md v1): mounts after UsageBreakdown on the token usage page and reuses
// its 1/3/7-day range. It is rendered only when the owner switch assistant.usage_task_outcomes is true; off or an
// older hub means no DOM and no request. The hub owns attribution and reconciliation; this only draws the answer and
// never matches records itself. Missing evidence stays unknown; an unreconciled window blocks cost conclusions.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { formatNumber } from "../../i18n";
import { isAbort } from "../../lib/api";
import { useShownManager } from "../../lib/manager-choice";
import { useStore } from "../../lib/store";
import { formatTokens } from "../../lib/tokens";
import {
  fetchCoverageGaps,
  fetchTaskOutcomes,
  type CoverageGapsResponse,
  type OutcomeTask,
  type TaskOutcomesResponse,
} from "../../lib/dispatch-usage";
import {
  durationText,
  matchesTaskFilter,
  rateSample,
  rateText,
  reconciliationCostSplit,
  reconciliationState,
  reconciliationTotals,
  outcomeModelLabel,
  primaryModelOf,
  medianSeconds,
  SMALL_SAMPLE_DENOMINATOR,
  sortTasksByNet,
  summarizeByPrimaryModel,
  taskCacheReadTokens,
  taskEvidenceState,
  taskNetTokens,
  taskTokens,
  taskTypeLabel,
  type PrimaryModelSummary,
  type TaskFilter,
} from "../../lib/dispatch-usage-view";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { useMedia } from "../../lib/viewport";
import { SHEET_QUERY } from "../../ui/overlay";
import { cx, Loading, Pill } from "../../ui/atoms";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { Icon } from "../../ui/icons";
import { Segmented } from "./parts";
import { EvidencePill } from "./TaskEvidencePill";
import { TaskDetailDialog } from "./TaskDetailDialog";
import {
  projectTaskOutcomes,
  TASK_OUTCOMES_PROJECT,
  TASK_OUTCOMES_MODEL,
  TASK_OUTCOMES_SORT,
  TASK_OUTCOMES_FOCUS,
  TASK_OUTCOMES_SEARCH,
  TASK_OUTCOMES_REWORK,
  TASK_OUTCOMES_ORDER,
  TASK_OUTCOMES_RESET,
  TASK_OUTCOMES_FILTER_ALL,
  TASK_OUTCOMES_FILTER_OPEN,
  TASK_OUTCOMES_FILTER_UNKNOWN,
  TASK_OUTCOMES_FILTER_UPGRADED,
  TASK_OUTCOMES_NATURE,
  TASK_OUTCOMES_OPEN_DETAIL,
  TASK_OUTCOMES_TYPE_FILTER,
} from "./task-outcomes-placements";

type NatureFilter = "real" | "drill" | "all";

// A real 7-day window can hold 100+ tasks; show the first page by default so the
// page's computers section stays reachable, with an explicit pagination action.
const TASK_LIST_PREVIEW = 10;

// Desktop task grid columns: task / model / result / net use / duration / drill chevron.
// The header row and every OutcomeRow share this exact template so columns stay aligned.
const DESKTOP_ROW_GRID = "grid grid-cols-[minmax(0,1.5fr)_minmax(0,1.2fr)_minmax(0,1fr)_72px_90px_14px] items-center gap-x-3";

interface OutcomesState {
  manager: string;
  days: number;
  data: TaskOutcomesResponse | null;
  gaps: CoverageGapsResponse | null;
  failed: boolean;
  // 404 from the list route means the hub lacks the feature or the switch is off server-side: hide the entry.
  // 403 is an authorization refusal and stays visible as an error (never treated as "off" or fake data).
  unavailable: boolean;
  loading: boolean;
}

function emptyOutcomes(manager: string, days: number, loading: boolean): OutcomesState {
  return { manager, days, data: null, gaps: null, failed: false, unavailable: false, loading };
}

function useOutcomes(days: number, active: boolean, manager: string) {
  const [state, setState] = useState<OutcomesState>(() => emptyOutcomes(manager, days, false));
  const [tick, setTick] = useState(0);
  // Monotonic request generation: a late response from an older window/assistant/retry must never fill the current view.
  const generation = useRef(0);
  useEffect(() => {
    if (!active) return;
    const gen = ++generation.current;
    const c = new AbortController();
    // A new window/assistant/retry starts from an empty view: stale tasks, metrics and gaps must not linger behind a failure.
    setState(emptyOutcomes(manager, days, true));
    fetchTaskOutcomes({ days: days as 1 | 3 | 7, signal: c.signal }).then(
      (d) => {
        if (c.signal.aborted || gen !== generation.current) return;
        setState((s) => (s.manager === manager && s.days === days
          ? { ...s, loading: false, unavailable: d === null, data: d }
          : { manager, days, data: d, gaps: null, failed: false, unavailable: d === null, loading: false }));
      },
      (e) => {
        if (c.signal.aborted || gen !== generation.current || isAbort(e)) return;
        setState((s) => (s.manager === manager && s.days === days
          ? { ...s, loading: false, failed: true }
          : { manager, days, data: null, gaps: null, failed: true, unavailable: false, loading: false }));
      },
    );
    fetchCoverageGaps({ days: days as 1 | 3 | 7, signal: c.signal }).then(
      (g) => {
        if (c.signal.aborted || gen !== generation.current || !g) return;
        setState((s) => (s.manager === manager && s.days === days
          ? { ...s, gaps: g }
          : { manager, days, data: null, gaps: g, failed: false, unavailable: false, loading: true }));
      },
      () => {}, // coverage is supplementary; its absence must not break the section
    );
    return () => c.abort();
  }, [days, active, manager, tick]);
  const retry = useCallback(() => setTick((n) => n + 1), []);
  const scoped = state.manager === manager && state.days === days ? state : emptyOutcomes(manager, days, active);
  return {
    data: scoped.data,
    gaps: scoped.gaps,
    failed: scoped.failed,
    unavailable: scoped.unavailable,
    loading: scoped.loading,
    retry,
  };
}

function pct(v: number | null | undefined): string {
  if (v === null || v === undefined) return t("dispatch.tasks.rate_na");
  return formatNumber(v, { style: "percent", maximumFractionDigits: 1 });
}

function Metric({ label, value, sub, title }: { label: string; value: string; sub?: string; title?: string }) {
  return (
    <div className="min-w-0 rounded-control bg-inset px-2.5 py-2" data-metric={label}>
      <div className="wrap-anywhere text-submeta text-ink-3">{label}</div>
      <div className="mt-0.5 wrap-anywhere text-card-title font-semibold text-ink tabular-nums">{value}</div>
      {sub && <div className="wrap-anywhere text-submeta text-ink-3 tabular-nums" title={title ?? sub}>{sub}</div>}
    </div>
  );
}

function RateMetric({ label, rate }: {
  label: string;
  rate: { value: number | null; numerator: number; denominator: number } | null | undefined;
}) {
  const sampleHint = (rate?.denominator ?? 0) > 0 && (rate?.denominator ?? 0) < SMALL_SAMPLE_DENOMINATOR
    ? t("dispatch.sample.small")
    : null;
  const sub = [rateSample(rate), sampleHint].filter(Boolean).join(" · ");
  return <Metric label={label} value={sampleHint ? "—" : rateText(rate)} sub={sub} />;
}

const selectClass = "min-w-0 max-w-full rounded-control border border-line bg-field px-2 py-1.5 text-label text-ink";
const chip = (on: boolean) => cx("rounded-full px-2.5 py-1 text-label", on ? "bg-accent-tint text-accent-ink" : "bg-field text-ink-2 hover:bg-hover");
const modelGrid = "grid grid-cols-[minmax(0,1.4fr)_minmax(0,1.9fr)_0.7fr_1.2fr_0.85fr_1fr] items-center gap-x-3 text-right";

function reworkSummary(row: PrimaryModelSummary) {
  const confirmed = t("dispatch.review.summary", { n: row.reworkTasks, times: row.reworkCount });
  if (!row.missingRework) return confirmed;
  const missing = t("dispatch.review.missing", { count: row.missingRework });
  return row.reworkTasks ? `${confirmed} · ${missing}` : missing;
}

function ModelRow({ row, max, phone, selected, onPick, pending, showUsage }: {
  row: PrimaryModelSummary; max: number; phone: boolean; selected: boolean;
  onPick: (model: string) => void; pending: boolean; showUsage: boolean;
}) {
  const publicPlacements = usePublicUIPlacements();
  const projected = projectTaskOutcomes(publicPlacements, phone ? "compact" : "regular");
  const model = outcomeModelLabel(row.model);
  const net = (
    <span className="flex min-w-0 items-center justify-end gap-2" title={showUsage && (!row.missingRework || row.reworkTasks) ? t("dispatch.review.hot") + " · " + formatTokens(row.reworkTokens) : undefined}>
      {showUsage && max > 0 && (
        <span className="flex min-w-0 flex-1" aria-hidden="true">
          <span className="flex h-2 justify-end overflow-hidden rounded-full bg-accent" style={{ width: pctWidth(row.netTokens, max) }}>
            <span className="bg-orange" style={{ width: pctWidth(row.reworkTokens, row.netTokens) }} />
          </span>
        </span>
      )}
      <span className="min-w-14 text-right">{showUsage ? formatTokens(row.netTokens) : "—"}</span>
    </span>
  );
  const rate = pending || !row.judged ? "—" : (
    <span className="flex flex-wrap items-center justify-end gap-x-1">
      {row.smallSample ? t("dispatch.sample.small") : rateText(row.firstPass)}
      <span className="text-submeta text-ink-3">{rateSample(row.firstPass)}</span>
    </span>
  );
  const rework = (
    <span className={cx(row.reworkTasks > 0 && "text-orange")} data-rework-cell
      title={reworkSummary(row)}>
      {(!row.missingRework || row.reworkTasks > 0) && t("dispatch.compare.rework_task_full", { count: row.reworkTasks })}
      {row.missingRework > 0 && <span className="block text-submeta text-ink-2">
        {t("dispatch.review.missingShort", { count: row.missingRework })}
      </span>}
    </span>
  );
  const name = <span className="wrap-anywhere text-left font-medium" title={row.technicalIds.join(" · ")}>{model}</span>;
  const contents = phone ? (
    <span className="flex flex-col gap-1.5" data-model-compare-card={row.model}>
      <span className="flex justify-between gap-2">{name}<span>{t("dispatch.compare.rework_task_full", { count: row.tasks })}</span></span>
      {net}
      {!pending && <span className="flex flex-wrap justify-between gap-x-2" data-phone-first-pass>{t("dispatch.compare.col_first_pass")}{rate}</span>}
      <span className="flex flex-wrap justify-between gap-x-2" data-phone-rework>{t("dispatch.compare.col_rework")}{rework}</span>
      <span className="flex flex-wrap justify-between gap-x-2 text-ink-3">{t("dispatch.compare.col_p50")}<span>{durationText(row.p50Seconds)}</span></span>
    </span>
  ) : (
    <span className={modelGrid}>{name}{net}<span>{row.tasks}</span><span>{rate}</span>{rework}<span>{durationText(row.p50Seconds)}</span></span>
  );
  const style = "block w-full px-3 py-2.5 text-label text-ink tabular-nums";
  return projected.modelVisible ? (
    <button type="button" data-ui-placement={TASK_OUTCOMES_MODEL} data-model-compare-row={row.model}
      title={t("dispatch.review.drill", { model })} className={cx(style, selected ? "bg-accent-tint" : "hover:bg-hover")} aria-pressed={selected}
      onClick={() => onPick(selected ? "" : row.model)}>
      {contents}
    </button>
  ) : <div className={style} data-model-compare-row={row.model}>{contents}</div>;
}

function pctWidth(value: number, total: number) {
  return total > 0 ? `${100 * value / total}%` : "0%";
}

function sortedModels(summaries: PrimaryModelSummary[], key: string) {
  const value = (s: PrimaryModelSummary) => {
    switch (key) {
      case "first": return s.smallSample ? -1 : s.firstPass?.value ?? -1;
      case "tasks": return s.tasks;
      case "rework": return s.reworkTasks || (s.missingRework ? -1 : 0);
      case "time": return s.p50Seconds ?? -1;
      default: return s.netTokens;
    }
  };
  return [...summaries].sort((a, b) => value(b) - value(a));
}

function reviewSummary(groups: PrimaryModelSummary[], pending: boolean, showUsage: boolean) {
  const net = groups.reduce((sum, group) => sum + group.netTokens, 0);
  const reworked = groups.reduce((sum, group) => sum + group.reworkTokens, 0);
  const n = groups.reduce((sum, group) => sum + group.reworkTasks, 0);
  const missing = groups.reduce((sum, group) => sum + group.missingRework, 0);
  const judged = groups.reduce((sum, group) => sum + group.judged, 0);
  const passed = groups.reduce((sum, group) => sum + (group.firstPass?.numerator ?? 0), 0);
  const small = judged < SMALL_SAMPLE_DENOMINATOR;
  const canCompare = !pending && showUsage && !small && net > 0;
  const lead = canCompare && groups.length > 1
    ? groups.filter(g => !g.smallSample && g.judged && g.reworkTokens > 0).sort((a, b) => b.reworkTokens - a.reworkTokens)[0]
    : undefined;
  const headline = pending ? [t("dispatch.review.waiting"), missing ? t("dispatch.review.missing", { count: missing }) : ""].filter(Boolean).join(" ")
    : missing && n && canCompare ? t("dispatch.review.partialShare", {
      // Keep all delivered usage in the denominator and never round the minimum up.
      n, count: missing, share: pct(Math.floor(reworked * 1000 / net) / 1000),
    })
    : missing && n ? t("dispatch.review.partial", { n, count: missing })
    : missing ? t("dispatch.review.missing", { count: missing })
    : !n ? t("dispatch.review.zero")
    : small ? t("dispatch.review.few", { n })
    : showUsage && net ? t("dispatch.review.headline", { n, share: pct(reworked / net) })
    : t("dispatch.review.single", { n });
  return { net, n, missing, judged, passed, small, lead, headline };
}

function ReconcileStrip({ data }: { data: TaskOutcomesResponse }) {
  const state = reconciliationState(data);
  const totals = reconciliationTotals(data);
  const cost = reconciliationCostSplit(data);
  if (!state.known) return null;
  if (state.ok) {
    return (
      <div className="flex flex-col gap-1 rounded-control bg-green-tint px-3 py-2" data-reconcile="ok">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-label">
          <Pill tone="green" size="sm"><Icon name="check" size={11} />{t("dispatch.reconcile.balanced")}</Pill>
          <span className="text-ink">
            {t("dispatch.reconcile.formula", {
              attributed: formatTokens(totals.attributed),
              unattributed: formatTokens(totals.unattributed),
              total: formatTokens(totals.source),
            })}
          </span>
        </div>
        <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-submeta text-ink-3" data-net-strip>
          <Icon name="info" size={12} className="shrink-0" />
          <span className="text-ink-2 tabular-nums" title={t("dispatch.net.strip_hint", { cacheRead: formatTokens(cost.cacheRead) })}>
            {t("dispatch.net.strip", { net: formatTokens(cost.net) })}
          </span>
          <span title={t("dispatch.net.strip_hint", { cacheRead: formatTokens(cost.cacheRead) })}>
            {t("dispatch.net.strip_hint", { cacheRead: formatTokens(cost.cacheRead) })}
          </span>
        </div>
      </div>
    );
  }
  return (
    <div className="flex flex-wrap items-center gap-x-2 gap-y-1 rounded-control px-3 py-2 text-label" style={{ background: "var(--danger-wash)" }} data-reconcile="diff">
      <Pill tone="red" size="sm"><Icon name="warning" size={11} />{t("dispatch.reconcile.unbalanced")}</Pill>
      <span className="text-ink">
        {t("dispatch.reconcile.diff", { diff: formatTokens(state.diffTokens) })}
      </span>
    </div>
  );
}

function CoverageFootnote({ gaps }: { gaps: CoverageGapsResponse | null }) {
  // The coverage line speaks request counts, never token amounts: estimated requests from a gap row, falling back
  // to the served-model missing receipt count. It must not read as a token figure or stack onto the total.
  const estimatedRequests = (gaps?.gaps ?? []).reduce((sum, g) => sum + (g.estimatedRequests ?? g.observedRequests ?? 0), 0);
  const missing = gaps?.fieldMissingRates.find((f) => f.field === "served_model");
  const hasRequestCount = estimatedRequests > 0 || (gaps?.gaps ?? []).some((g) => g.estimatedRequests != null || g.observedRequests != null);
  return (
    <div className="flex flex-col gap-1 pt-2 text-submeta text-ink-3" data-coverage-line>
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        <Icon name="info" size={12} />
        <span>{t("dispatch.coverage.title")}</span>
        {hasRequestCount
          ? <span className="text-ink-2 tabular-nums">{t("dispatch.coverage.gap_requests_estimated", { count: formatNumber(estimatedRequests) })}</span>
          : <span className="text-ink-2">{t("dispatch.coverage.gap_requests_unknown")}</span>}
        {missing && missing.missing > 0 && (
          <span>{t("dispatch.coverage.served_missing", { count: formatNumber(missing.missing) })}</span>
        )}
      </div>
      <span className="pl-5">{t("dispatch.coverage.not_double_counted")}</span>
    </div>
  );
}

function OutcomeRow({ task, phone, onOpen, showUsage }: { showUsage: boolean; task: OutcomeTask; phone: boolean; onOpen: (t: OutcomeTask) => void }) {
  const publicPlacements = usePublicUIPlacements();
  const projected = projectTaskOutcomes(publicPlacements, phone ? "compact" : "regular");
  const state = taskEvidenceState(task);
  const evidence = state === "unknown" ? null : <EvidencePill state={state} />;
  const o = task.outcome;
  // Open tasks stay open even when an upgrade is already in progress; only delivered tasks get pass/rework words.
  const result = task.status === "open"
    ? t("dispatch.row.open")
    : o?.qualityReworks
      ? t("dispatch.row.rework", { count: o.qualityReworks })
      : o?.firstPass ? t("dispatch.row.first_pass")
      : (o?.upgrades ?? 0) > 0 ? t("dispatch.filter.upgraded") : t("dispatch.row.delivered");
  // Prefer the requested model, but fall back to the source-reported model when the
  // request name is absent: the hub still has a real reported_model for those rows.
  const route = Array.from(new Set(
    task.models
      .map((m) => m.requestedModel || m.reportedModel)
      .filter((m): m is string => !!m),
  ));
  const routeLabel = route.join(" → ") || t("dispatch.detail.unknown_model");
  // Dense rows show a short readable model label; the full technical id stays in the tooltip and detail dialog.
  const shortRouteLabel = outcomeModelLabel(primaryModelOf(task).short);
  const projectLabel = task.projectName ?? task.projectKey ?? null;
  const knownType = !!task.taskType && task.taskType !== "unknown";
  const netTokens = taskNetTokens(task);
  const totalTokens = taskTokens(task);
  const cacheRead = taskCacheReadTokens(task);
  const netTip = t("dispatch.net.row_tip", {
    net: formatTokens(netTokens),
    total: formatTokens(totalTokens),
    cacheRead: formatTokens(cacheRead),
  });
  const body = phone ? (
    <span className="flex flex-col gap-1">
      <span className="flex items-center gap-1.5">
        {knownType && <Pill size="sm">{taskTypeLabel(task.taskType)}</Pill>}
        <span className="min-w-0 flex-1 wrap-anywhere text-meta text-ink">{task.title || t("dispatch.tasks.untitled")}</span>
        {projected.openDetailVisible && <Icon name="chevronRight" size={13} className="shrink-0 text-ink-3" />}
      </span>
      <span className="flex items-start gap-1.5 text-submeta text-ink-3">
        <Icon name="sparkles" size={12} className="mt-0.5 shrink-0" />
        <span className="min-w-0 flex-1 truncate" title={routeLabel}>{shortRouteLabel}</span>
        {evidence}
      </span>
      {projectLabel && <span className="truncate text-submeta text-ink-3">{projectLabel}</span>}
      <span className="flex flex-wrap items-baseline justify-between gap-2 text-label text-ink-2">
        <span>{result}</span>
        <span title={showUsage ? netTip : undefined}>{showUsage ? formatTokens(netTokens) : "—"}</span>
        <span>{durationText(task.durationSeconds)}</span>
      </span>
    </span>
  ) : (
    <>
      <span className="min-w-0">
        <span className="flex items-center gap-1.5">
          {knownType && <Pill size="sm">{taskTypeLabel(task.taskType)}</Pill>}
          <span className="truncate text-meta text-ink" title={task.title ?? undefined}>{task.title || t("dispatch.tasks.untitled")}</span>
        </span>
        {projectLabel && (
          <span className="mt-0.5 block truncate text-submeta text-ink-3">{projectLabel}</span>
        )}
      </span>
      <span className="min-w-0">
        <span className="flex items-start gap-1 text-label text-ink-2">
          <Icon name="sparkles" size={12} className="mt-0.5 shrink-0 text-ink-3" />
          <span className="min-w-0 truncate" title={routeLabel}>{shortRouteLabel}</span>
        </span>
        {evidence && <span className="mt-1 block">{evidence}</span>}
      </span>
      <span className="wrap-anywhere text-label text-ink-2">{result}</span>
      <span className="text-right text-label text-ink-2 tabular-nums" title={showUsage ? netTip : undefined}>{showUsage ? formatTokens(netTokens) : "—"}</span>
      <span className="text-right text-label text-ink-3 tabular-nums">{durationText(task.durationSeconds)}</span>
      {projected.openDetailVisible
        ? <Icon name="chevronRight" size={14} className="text-ink-3" />
        : <span aria-hidden="true" />}
    </>
  );
  const rowClass = cx(
    "tu-row w-full text-left",
    phone ? "py-2" : cx(DESKTOP_ROW_GRID, "py-2"),
  );
  // open-detail is a governance-hidden entry by factory default. Hiding the entry must
  // only remove drill-down affordance, never the row's readable content (or it becomes an
  // invisible aria-hidden shell after the owner enables the feature switch). Keep the
  // ternary shape so the placement-conditioned control keeps its governed condition.
  return projected.openDetailVisible ? (
    <button
      type="button"
      data-ui-placement={TASK_OUTCOMES_OPEN_DETAIL}
      className={rowClass}
      onClick={() => onOpen(task)}
      aria-label={`${task.title} · ${taskTypeLabel(task.taskType)}`}
      data-task-row={task.todoId}
    >
      {body}
    </button>
  ) : (
    <div className={rowClass} data-task-row={task.todoId}>
      {body}
    </div>
  );
}

function QuietAttributionRow({ reason, tokens }: { reason: string; tokens: { in?: number; cache_read?: number; cache_write?: number; out?: number } }) {
  const labelKey = `dispatch.unattributed.${reason}`;
  const label = t(labelKey) === labelKey ? reason : t(labelKey);
  return (
    <div className="flex items-center justify-between gap-3 py-1.5 text-label text-ink-3" data-unattributed={reason}>
      <span className="min-w-0 truncate">{label}</span>
      <span className="shrink-0 tabular-nums">{formatTokens((tokens.in ?? 0) + (tokens.out ?? 0) + (tokens.cache_read ?? 0) + (tokens.cache_write ?? 0))}</span>
    </div>
  );
}

/** Unattributed reasons are supporting detail: collapsed to one compact summary line by default. */
function UnattributedBreakdown({ reconciliation, gaps }: {
  reconciliation: TaskOutcomesResponse["reconciliation"];
  gaps: CoverageGapsResponse | null;
}) {
  const [open, setOpen] = useState(false);
  const toggleExpanded = () => setOpen((v) => !v);
  const reasons = reconciliation?.reasons ?? [];
  const total = reasons.reduce(
    (sum, r) => sum + (r.tokens.in ?? 0) + (r.tokens.out ?? 0) + (r.tokens.cache_read ?? 0) + (r.tokens.cache_write ?? 0),
    0,
  );
  return (
    <div className="border-t border-line pt-1" data-unattributed-breakdown>
      <button
        type="button"
        className="flex w-full items-center gap-1.5 rounded-control py-1.5 text-left text-label text-ink-2 hover:bg-hover"
        data-unattributed-toggle
        aria-expanded={open}
        onClick={toggleExpanded}
      >
        <Icon name="chevronRight" size={13} className={cx("shrink-0 text-ink-3 transition-transform", open && "rotate-90")} />
        <span className="min-w-0 truncate">{t("dispatch.unattributed.toggle")}</span>
        {reconciliation && <span className="shrink-0 tabular-nums text-ink-3">{formatTokens(total)}</span>}
      </button>
      {open && (
        <div className="max-w-xl pb-1 pl-5" data-unattributed-detail>
          {reasons.map((r) => (
            <QuietAttributionRow key={r.reason} reason={r.reason} tokens={r.tokens} />
          ))}
          <CoverageFootnote gaps={gaps} />
        </div>
      )}
    </div>
  );
}

function projectId(task: OutcomeTask) {
  return task.projectKey ? "key:" + task.projectKey : "name:" + (task.projectName ?? "");
}

export function TaskOutcomesSection({ range }: { range: number }) {
  const manager = useShownManager();
  const enabled = useStore((s) => s.assistant?.usage_task_outcomes === true);
  const phone = useMedia(SHEET_QUERY);
  const publicPlacements = usePublicUIPlacements();
  const projected = projectTaskOutcomes(publicPlacements, phone ? "compact" : "regular");
  const days = useMemo(() => ([1, 3, 7] as const)[range] ?? 7, [range]);
  const { data, gaps, failed, unavailable, retry } = useOutcomes(days, enabled, manager);
  // The hub currently labels every task "unknown" until the drill classifier ships
  // (#33504 wire gap); default to all so the list is never empty on a real window.
  const [nature, setNature] = useState<NatureFilter>("all");
  const [filter, setFilter] = useState<TaskFilter | "rework">("all");
  const [typeFilter, setTypeFilter] = useState<string>("all");
  const [openDetail, setOpenDetail] = useState<{ id: string; title: string | null; manager: string; days: number } | null>(null);
  const activeDetail = openDetail && openDetail.manager === manager && openDetail.days === days ? openDetail : null;

  const openTask = useCallback((task: OutcomeTask) => {
    setOpenDetail({ id: task.todoId, title: task.title || null, manager, days });
  }, [manager, days]);
  const closeDetail = useCallback(() => {
    setOpenDetail(null);
  }, []);

  // Switching window or assistant invalidates the open detail: its evidence belongs to the previous slice.
  useEffect(() => { setOpenDetail(null); }, [days, manager]);
  useEffect(() => { if (!data) closeDetail(); }, [data, closeDetail]);
  const [project, setProject] = useState("");
  const [pending, setPending] = useState(false);
  const [model, setModel] = useState("");
  const [search, setSearch] = useState("");
  const [sort, setSort] = useState("net");
  const [order, setOrder] = useState("net");
  const [limit, setLimit] = useState(TASK_LIST_PREVIEW);
  const list = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!projected.searchVisible) setSearch("");
    if (!projected.modelVisible && !(projected.focusVisible && projected.resetVisible)) setModel("");
    if ((!projected.filterUpgradedVisible && filter === "upgraded") ||
      (!projected.filterUnknownVisible && filter === "unknown") ||
      (!projected.reworkVisible && !(projected.focusVisible && projected.resetVisible) && filter === "rework")) setFilter("all");
    if (!projected.openDetailVisible) closeDetail();
  }, [projected.searchVisible, projected.modelVisible, projected.focusVisible, projected.filterUpgradedVisible,
    projected.filterUnknownVisible, projected.reworkVisible, projected.resetVisible, projected.openDetailVisible, filter, closeDetail]);
  const clearFilters = useCallback(() => {
    setModel("");
    setOrder("net");
    setSearch("");
    setFilter("all");
    setLimit(TASK_LIST_PREVIEW);
  }, []);
  const drill = (key: string, rework = false) => {
    clearFilters();
    setModel(key);
    if (rework) setFilter("rework");
    list.current?.focus({ preventScroll: true });
    list.current?.scrollIntoView?.({ block: "start" });
  };
  useEffect(() => {
    clearFilters();
    setSort("net");
    setProject("");
    setTypeFilter("all");
    setNature("all");
    setPending(false);
  }, [days, manager, clearFilters]);
  useEffect(() => setLimit(TASK_LIST_PREVIEW), [filter, search, order]);
  const all = useMemo(() => data ? [...data.tasks, ...data.openTasks] : [], [data]);
  const projects = useMemo(() => {
    const options = new Map<string, { id: string; name: string }>();
    for (const task of all) {
      const id = projectId(task);
      options.set(id, { id, name: task.projectName || task.projectKey || t("dispatch.review.none") });
    }
    return Array.from(options.values());
  }, [all]);
  const types = Array.from(new Set(all.map(task => task.taskType)));
  const visibleTasks = useMemo(() => all.filter(task =>
    (!projected.projectVisible || !project || projectId(task) === project) &&
    (!projected.typeFilterVisible || typeFilter === "all" || task.taskType === typeFilter) &&
    (!projected.natureVisible || nature === "all" || (task.nature === "drill") === (nature === "drill"))
  ), [all, project, typeFilter, nature, projected.projectVisible, projected.typeFilterVisible, projected.natureVisible]);
  const delivered = useMemo(() => visibleTasks.filter((x) => x.status !== "open"), [visibleTasks]);
  const open = useMemo(() => visibleTasks.filter((x) => x.status === "open"), [visibleTasks]);
  const isOpen = projected.filterOpenVisible && pending;
  const cohort = isOpen ? open : delivered;
  const median = useMemo(() => medianSeconds(cohort.map(task => task.durationSeconds ?? 0)), [cohort]);
  const groups = useMemo(() => summarizeByPrimaryModel(cohort), [cohort]);
  const selected = groups.find(g => g.model === model);
  const showUsage = reconciliationState(data).ok;
  const activeOrder = !projected.orderVisible ? "net" : !showUsage && order === "net" ? "rework" : order;
  const tasks = useMemo(() => {
    const term = search.trim().toLocaleLowerCase();
    const matches = cohort.filter(task => {
      if (selected && primaryModelOf(task).short !== selected.model) return false;
      if (term && ![task.title, task.projectName, task.projectKey].some(v => v?.toLocaleLowerCase().includes(term))) return false;
      const reworks = task.outcome?.qualityReworks;
      return filter === "rework" ? reworks != null && reworks > 0 : matchesTaskFilter(task, filter);
    });
    if (activeOrder === "time") return matches.sort((a, b) => (b.durationSeconds ?? -1) - (a.durationSeconds ?? -1));
    if (activeOrder === "rework") return matches.sort((a, b) => (b.outcome?.qualityReworks ?? -1) - (a.outcome?.qualityReworks ?? -1));
    return showUsage ? sortTasksByNet(matches) : matches;
  }, [cohort, selected, filter, activeOrder, search, showUsage]);
  const filteredGroup = useMemo(() => {
    if (!selected || !tasks.length) return null;
    return tasks.length === selected.tasks ? selected : summarizeByPrimaryModel(tasks)[0];
  }, [selected, tasks]);
  const toggleExpanded = () => setLimit(v => v >= tasks.length ? TASK_LIST_PREVIEW : v + TASK_LIST_PREVIEW);
  const modelOrder = !projected.sortVisible || (isOpen && sort === "first") || (!showUsage && sort === "net")
    ? (showUsage ? "net" : "tasks") : sort;
  const sorted = useMemo(() => sortedModels(groups, modelOrder), [groups, modelOrder]);
  const { net, n, missing, judged, passed, small, lead, headline } = reviewSummary(groups, isOpen, showUsage);
  const rates = data?.rates;
  const route = rates?.routeFulfillmentRate;
  if (!enabled || unavailable) return null;
  return (
    <section className="mt-5" data-tu="task-outcomes" data-task-outcomes>
      <div className="tu-head flex-wrap justify-between gap-2">
        <h2 className="text-card-title font-semibold text-ink">{t("dispatch.title")}</h2>
        {data && all.length > 0 && <div className="flex min-w-0 flex-wrap items-center gap-2">
          {projected.natureVisible && all.some(task => task.nature === "drill") && (
            <Segmented compact data-ui-placement={TASK_OUTCOMES_NATURE} label={t("dispatch.nature.label")}
              value={nature} options={[
                { v: "real", label: t("dispatch.nature.real") },
                { v: "drill", label: t("dispatch.nature.drill") },
                { v: "all", label: t("dispatch.nature.all") },
              ]} onChange={v => { setNature(v); clearFilters(); }} />
          )}
          {projected.typeFilterVisible && types.some(ty => ty !== "unknown") && (
            <select className={selectClass} value={typeFilter} data-ui-placement={TASK_OUTCOMES_TYPE_FILTER}
              aria-label={t("dispatch.filter.type_label")} data-task-type-filter
              onChange={e => { setTypeFilter(e.target.value); clearFilters(); }}>
              <option value="all">{t("dispatch.filter.type_all")}</option>
              {types.map(ty => <option key={ty} value={ty}>{taskTypeLabel(ty)}</option>)}
            </select>
          )}
          {projected.projectVisible && projects.length > 1 && (
            <select data-ui-placement={TASK_OUTCOMES_PROJECT} aria-label={t("dispatch.detail.project")}
              value={project} className={cx(selectClass, "max-w-48")} onChange={e => { setProject(e.target.value); clearFilters(); }}>
              <option value="">{t("dispatch.review.projects")}</option>
              {projects.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
            </select>
          )}
          {projected.filterOpenVisible && (
            <Segmented compact data-ui-placement={TASK_OUTCOMES_FILTER_OPEN} label={t("dispatch.table.col_result")}
              value={isOpen ? "open" : "delivered"}
              options={[
                { v: "delivered", label: t("dispatch.review.delivered", { n: delivered.length }) },
                { v: "open", label: t("dispatch.review.pending", { n: open.length }) },
              ]}
              onChange={v => { setPending(v === "open"); clearFilters(); }} />
          )}
        </div>}
      </div>
      {failed && !data ? (
        <div className="flex flex-col items-center gap-2 py-6" data-load-failed>
          <span className="text-meta text-ink-3">{t("dispatch.load_failed")}</span>
          <button type="button" className="text-label text-accent-ink" onClick={retry}>{t("tokencalendar.retry")}</button>
        </div>
      ) : !data ? <div className="py-8"><Loading /></div> : (
        <div className="flex flex-col gap-3">
          {!showUsage && (data.reconciliation ? <ReconcileStrip data={data} /> : <p className="text-meta text-ink-2">{t("dispatch.tasks.rate_na")}</p>)}
          {cohort.length ? <>
            <div className="rounded-card bg-surface px-4 py-3 shadow-card">
              <h3 className="text-base font-semibold text-ink" aria-live="polite" data-outcome-headline>{headline}</h3>
              {!isOpen && n > 0 && showUsage && <p className="mt-1 text-meta text-ink-2">
                {lead && t(missing ? "dispatch.review.confirmedLead" : "dispatch.review.lead", { model: outcomeModelLabel(lead.model), n: lead.reworkTasks, net: formatTokens(lead.reworkTokens) })}
                {" "}{t("dispatch.review.whole")}
              </p>}
              <p className="mt-1 text-label text-ink-2">{t("dispatch.review.caution")}</p>
              <div className="mt-3 flex flex-wrap items-center gap-x-5 gap-y-2 border-t border-line pt-2 text-label text-ink-2 tabular-nums">
                {showUsage && <span>{t("dispatch.review.net")} <b className="text-ink">{formatTokens(net)}</b></span>}
                {!isOpen && <span>{t("dispatch.metric.first_pass")} <b className="text-ink">{small ? t("dispatch.sample.small") : pct(passed / judged)}</b> {passed} / {judged}</span>}
                <span>{t("dispatch.review.median")} <b className="text-ink">{durationText(median)}</b></span>
                {n > 0 && !isOpen && projected.resetVisible && projected.focusVisible && (
                  <button type="button" data-ui-placement={TASK_OUTCOMES_FOCUS} className="ml-auto text-accent-ink"
                    onClick={() => drill(lead?.model ?? "", true)}>{t("dispatch.review.focus")} →</button>
                )}
              </div>
            </div>
            <section className="rounded-card bg-surface shadow-card" data-model-compare>
              <div className="flex flex-wrap items-center gap-2 px-3 pt-3">
                <h3 className="mr-auto text-card-title font-semibold text-ink">{t("dispatch.review.group")}</h3>
                {showUsage && <div className="flex flex-wrap items-center gap-x-3 text-submeta text-ink-2">
                  <span><span className="mr-1 inline-block size-2 rounded-sm bg-accent" />{missing ? t("dispatch.review.other") : t("dispatch.review.plain")}</span>
                  <span><span className="mr-1 inline-block size-2 rounded-sm bg-orange" />{t("dispatch.review.hot")}</span>
                </div>}
                {projected.sortVisible && (
                  <select data-ui-placement={TASK_OUTCOMES_SORT} className={selectClass} aria-label={t("dispatch.review.modelsort")}
                    value={modelOrder} onChange={e => setSort(e.target.value)}>
                    {showUsage && <option value="net">{t("dispatch.compare.col_net")} ↓</option>}
                    <option value="tasks">{t("dispatch.compare.col_tasks")} ↓</option>
                    {!isOpen && <option value="first">{t("dispatch.compare.col_first_pass")} ↓</option>}
                    <option value="rework">{t("dispatch.review.allRework")} ↓</option>
                    <option value="time">{t("dispatch.compare.col_p50")} ↓</option>
                  </select>
                )}
              </div>
              <p className="px-3 py-2 text-submeta text-ink-3">{t("dispatch.review.groupHelp")}</p>
              {!phone && <div className={cx(modelGrid, "bg-page px-3 py-2 text-submeta text-ink-3")}>
                <span className="text-left">{t("dispatch.compare.col_model")}</span>
                <span>{t("dispatch.compare.col_net")}</span><span>{t("dispatch.compare.col_tasks")}</span>
                <span>{isOpen ? "—" : t("dispatch.compare.col_first_pass")}</span>
                <span>{t("dispatch.review.allRework")}</span><span>{t("dispatch.compare.col_p50")}</span>
              </div>}
              <div className="divide-y divide-line" data-model-compare-cards={phone || undefined}>
                {sorted.map(row => <ModelRow key={row.model} row={row} max={groups[0].netTokens} phone={phone}
                  selected={row.model === model} onPick={drill} pending={isOpen} showUsage={showUsage} />)}
              </div>
            </section>
            <div className="scroll-mt-4 rounded-card bg-surface px-3 py-3 shadow-card" ref={list} tabIndex={-1}>
              <div className="flex flex-wrap items-center gap-2">
                <h3 className="text-card-title font-semibold text-ink">{t("dispatch.review.tasks")} · {tasks.length}</h3>
                {selected && <span className="text-label text-accent-ink">
                  {outcomeModelLabel(selected.model)}
                  {filteredGroup && <> · {reworkSummary(filteredGroup)}</>}
                </span>}
                {projected.resetVisible && (selected || filter !== "all" || search) && (
                  <button type="button" data-ui-placement={TASK_OUTCOMES_RESET} className="ml-auto text-label text-accent-ink" onClick={clearFilters}>{t("dispatch.review.reset")}</button>
                )}
              </div>
              <div className="my-3 flex flex-wrap items-center gap-1.5">
                {projected.searchVisible && (
                  <input type="search" data-ui-placement={TASK_OUTCOMES_SEARCH} className={selectClass}
                    value={search} placeholder={t("dispatch.review.search")} aria-label={t("dispatch.review.search")}
                    onChange={e => setSearch(e.target.value)} />
                )}
                {projected.filterAllVisible && (
                  <button type="button" data-ui-placement={TASK_OUTCOMES_FILTER_ALL} data-filter="all" className={chip(filter === "all")}
                    onClick={() => setFilter("all")}>{t("dispatch.filter.all")}</button>
                )}
                {projected.reworkVisible && (
                  <button type="button" data-ui-placement={TASK_OUTCOMES_REWORK} data-filter="rework" className={chip(filter === "rework")}
                    onClick={() => setFilter(filter === "rework" ? "all" : "rework")}>{t("dispatch.review.allRework")}</button>
                )}
                {projected.filterUpgradedVisible && (
                  <button type="button" data-ui-placement={TASK_OUTCOMES_FILTER_UPGRADED} data-filter="upgraded" className={chip(filter === "upgraded")}
                    onClick={() => setFilter(filter === "upgraded" ? "all" : "upgraded")}>{t("dispatch.filter.upgraded")}</button>
                )}
                {projected.filterUnknownVisible && (
                  <button type="button" data-ui-placement={TASK_OUTCOMES_FILTER_UNKNOWN} data-filter="unknown" className={chip(filter === "unknown")}
                    onClick={() => setFilter(filter === "unknown" ? "all" : "unknown")}>{t("dispatch.filter.unknown")}</button>
                )}
                {projected.orderVisible && (
                  <select data-ui-placement={TASK_OUTCOMES_ORDER} className={cx(selectClass, "ml-auto")} aria-label={t("dispatch.review.order")}
                    value={activeOrder} onChange={e => setOrder(e.target.value)}>
                    {showUsage && <option value="net">{t("dispatch.review.most")}</option>}
                    <option value="rework">{t("dispatch.review.repeat")}</option>
                    <option value="time">{t("dispatch.review.long")}</option>
                  </select>
                )}
              </div>
              {!phone && <div className={cx(DESKTOP_ROW_GRID, "border-b border-line pb-1 text-submeta text-ink-3")} data-task-table-head>
                <span>{t("dispatch.table.col_task")}</span><span>{t("dispatch.table.col_model")}</span><span>{t("dispatch.table.col_result")}</span>
                <span className="text-right">{t("dispatch.table.col_net")}</span><span className="text-right">{t("dispatch.table.col_time")}</span>
                <span aria-hidden="true" />
              </div>}
              <div className="divide-y divide-line">
                {tasks.slice(0, limit).map(task => <OutcomeRow key={task.todoId} task={task} phone={phone} onOpen={openTask} showUsage={showUsage} />)}
              </div>
              {!tasks.length && <p className="py-6 text-center text-meta text-ink-3">{t("dispatch.review.filtered")}</p>}
              {tasks.length > TASK_LIST_PREVIEW && (
                <button type="button" className="w-full rounded-control py-2 text-label text-accent-ink hover:bg-hover"
                  data-task-list-toggle aria-expanded={limit > TASK_LIST_PREVIEW} onClick={toggleExpanded}>
                  {limit >= tasks.length ? t("dispatch.list.collapse") : t("dispatch.review.more", { n: tasks.length - limit })}
                </button>
              )}
            </div>
          </> : <p className="py-6 text-center text-meta text-ink-3">{t(all.length ? "dispatch.review.filtered" : "dispatch.review.empty")}</p>}
          {!projected.filterOpenVisible && open.length > 0 && (
            <DisclosureSection className="rounded-card bg-surface px-3 py-2" data-open-section
              headerClassName="touch-hit flex items-center gap-1.5 text-meta text-ink-2" header={t("dispatch.review.pending", { n: open.length })}>
              {open.map(task => <OutcomeRow key={task.todoId} task={task} phone={phone} onOpen={openTask} showUsage={showUsage} />)}
            </DisclosureSection>
          )}
          <DisclosureSection className="rounded-card bg-surface px-3 py-2 text-label text-ink-2"
            headerClassName="touch-hit flex items-center gap-1.5 py-1" header={t("dispatch.review.help")}>
            {showUsage && <ReconcileStrip data={data} />}
            <div className="my-2 flex flex-wrap gap-2">
              <RateMetric label={t("dispatch.metric.first_pass")} rate={rates?.firstPassRate} />
              <RateMetric label={t("dispatch.metric.rework")} rate={rates?.reworkRate} />
              <RateMetric label={t("dispatch.metric.upgrade_resolved")} rate={rates?.upgradeResolutionRate} />
              {route && route.denominator > 0 && route.value !== null && <RateMetric label={t("dispatch.metric.route_fulfillment")} rate={route} />}
            </div>
            {(data.reconciliation || gaps) && <UnattributedBreakdown reconciliation={data.reconciliation} gaps={gaps} />}
          </DisclosureSection>
        </div>
      )}
      <TaskDetailDialog taskId={activeDetail?.id ?? null} title={activeDetail?.title ?? undefined} days={days} cutoffAt={data?.cutoffAt} onClose={closeDetail} />
    </section>
  );
}
