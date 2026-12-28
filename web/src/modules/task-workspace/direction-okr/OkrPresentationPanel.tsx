// Default-collapsed, opt-in custom detail presentation panel for Direction OKR (#41219).
// - Never fetches `presentation=view` until the user explicitly expands it.
// - Always keeps the authoritative numeric header and native trend chart above intact.
// - Reuses the existing read-only `ContextView` renderer (table / matrix_grid / chart) with
//   whole-view degradation to plain-text summary / native board notice when unsupported.
// - Pins pagination to one `observation_id` / `fact_digest` snapshot and detects snapshot or
//   layout drift cleanly without mixing batches.
// - Bounds automatic refreshes to visible pages only (`document.visibilityState === "visible"`).
// - Clears state and aborts in-flight requests on credential change or scope remount.
import { useCallback, useEffect, useId, useRef, useState } from "react";
import { t } from "../../../i18n";
import { credentialOwner, errorText, subscribeCredentialOwner } from "../../../lib/api";
import { Button, IconButton } from "../../../ui/atoms";
import { ContextView, type ContextViewDegradeReason } from "../../../ui/ContextView";
import { DisclosureChevron, DisclosurePanel } from "../../../ui/Disclosure";
import { Icon } from "../../../ui/icons";
import { When } from "../../../ui/When";
import {
  fetchDirectionOkrBoard,
  isAbortLikeError,
  type OkrFreshnessState,
  type OkrPresentationKind,
  type OkrPresentationView,
} from "../api";
import {
  computePresentationPageRange,
  detectPresentationDrift,
  extractContextViewFallback,
  extractPresentationAnchor,
  OKR_PRESENTATION_MAX_AUTO_REFRESHES,
  OKR_PRESENTATION_REFRESH_INTERVAL_MS,
  type OkrPresentationAnchor,
  type OkrPresentationDriftKind,
} from "./okr-presentation-model";

export interface OkrPresentationPanelProps {
  directionId: string;
  tenureId?: string;
  manager?: string;
  owner: string;
  /** Parent refresh tick; only refreshes when the panel is already expanded. */
  refreshTick: number;
  /** Optional pre-populated presentation state from the parent board response. */
  initialPresentation?: OkrPresentationView;
  /** Override visibility-bounded refresh interval (primarily for deterministic tests). */
  refreshIntervalMs?: number;
  /** Override max bounded auto-refreshes per expanded session. */
  maxAutoRefreshes?: number;
}

function kindLabel(kind?: OkrPresentationKind): string {
  switch (kind) {
    case "matrix_grid":
      return t("task-workspace.okr_presentation_kind_matrix");
    case "chart":
      return t("task-workspace.okr_presentation_kind_chart");
    default:
      return t("task-workspace.okr_presentation_kind_table");
  }
}

function freshnessLabel(state?: OkrFreshnessState): string | null {
  switch (state) {
    case "fresh":
      return t("task-workspace.okr_data_fresh");
    case "stale":
      return t("task-workspace.okr_data_stale");
    case "missing":
      return t("task-workspace.okr_data_missing");
    default:
      return null;
  }
}

function freshnessTone(state?: OkrFreshnessState): "green" | "attention" | "danger" | "muted" {
  switch (state) {
    case "fresh":
      return "green";
    case "stale":
      return "attention";
    case "missing":
      return "danger";
    default:
      return "muted";
  }
}

function isPageVisible(): boolean {
  return typeof document === "undefined" || document.visibilityState === "visible";
}

export function OkrPresentationPanel({
  directionId,
  tenureId,
  manager,
  owner,
  refreshTick,
  initialPresentation,
  refreshIntervalMs = OKR_PRESENTATION_REFRESH_INTERVAL_MS,
  maxAutoRefreshes = OKR_PRESENTATION_MAX_AUTO_REFRESHES,
}: OkrPresentationPanelProps) {
  const panelId = useId();
  const [open, setOpen] = useState(false);
  const [presentation, setPresentation] = useState<OkrPresentationView | null>(
    initialPresentation ?? null,
  );
  const [anchor, setAnchor] = useState<OkrPresentationAnchor | null>(() =>
    extractPresentationAnchor(initialPresentation),
  );
  const [loaded, setLoaded] = useState(Boolean(initialPresentation));
  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState<unknown>(null);
  const [drift, setDrift] = useState<OkrPresentationDriftKind>(null);
  const [degradeReason, setDegradeReason] = useState<ContextViewDegradeReason | null>(null);
  const [autoRefreshCount, setAutoRefreshCount] = useState(0);

  const scopeKey = `${owner}\0${manager ?? ""}\0${directionId}\0${tenureId ?? ""}`;
  const aliveRef = useRef(true);
  const requestSeqRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);
  const inFlightRef = useRef(false);
  const foregroundInFlightRef = useRef(false);
  const activeScopeRef = useRef(scopeKey);
  activeScopeRef.current = scopeKey;
  const prevScopeRef = useRef(scopeKey);
  const anchorRef = useRef<OkrPresentationAnchor | null>(anchor);
  anchorRef.current = anchor;
  const currentPageRef = useRef<number>(presentation?.page ?? 1);
  currentPageRef.current = presentation?.page ?? 1;
  const openRef = useRef(open);
  openRef.current = open;
  const prevRefreshTickRef = useRef(refreshTick);

  const abortInFlight = useCallback(() => {
    requestSeqRef.current += 1;
    abortRef.current?.abort();
    abortRef.current = null;
    inFlightRef.current = false;
    foregroundInFlightRef.current = false;
  }, []);

  const resetLocalState = useCallback(() => {
    abortInFlight();
    setOpen(false);
    setPresentation(null);
    setAnchor(null);
    setLoaded(false);
    setLoading(false);
    setLoadError(null);
    setDrift(null);
    setDegradeReason(null);
    setAutoRefreshCount(0);
  }, [abortInFlight]);

  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
      abortInFlight();
    };
  }, [abortInFlight]);

  // Reset cached presentation and abort in-flight fetches when scope props change directly without remount.
  useEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      resetLocalState();
    }
  }, [resetLocalState, scopeKey]);

  // Clear cached presentation immediately when the logged-in account changes
  // (including cross-tab storage updates), even before parent props remount this scope.
  useEffect(() => subscribeCredentialOwner(resetLocalState), [resetLocalState]);

  const fetchPage = useCallback(
    async (opts: {
      page: number;
      pinAnchor: boolean;
      resetAutoBudget?: boolean;
      background?: boolean;
    }) => {
      if (!aliveRef.current) return;
      if (opts.background && inFlightRef.current) return;

      abortInFlight();
      const seq = ++requestSeqRef.current;
      const reqScope = activeScopeRef.current;
      const reqCredOwner = credentialOwner();
      const ac = new AbortController();
      abortRef.current = ac;
      inFlightRef.current = true;
      if (!opts.background) foregroundInFlightRef.current = true;

      if (!opts.background) {
        setLoading(true);
        setLoadError(null);
      }
      if (opts.resetAutoBudget) {
        setAutoRefreshCount(0);
      }

      const pinned = opts.pinAnchor ? anchorRef.current : null;
      try {
        const board = await fetchDirectionOkrBoard(directionId, {
          manager,
          owner,
          tenureId: tenureId || undefined,
          presentation: "view",
          page: opts.page,
          observationId: pinned?.observationId || undefined,
          signal: ac.signal,
        });
        if (
          ac.signal.aborted ||
          !aliveRef.current ||
          requestSeqRef.current !== seq ||
          activeScopeRef.current !== reqScope ||
          credentialOwner() !== reqCredOwner
        ) {
          return;
        }

        const incoming = board.presentation ?? null;
        setLoaded(true);
        setLoadError(null);

        if (opts.pinAnchor && pinned) {
          const detectedDrift = detectPresentationDrift(pinned, incoming);
          if (detectedDrift) {
            setDrift(detectedDrift);
            return;
          }
        }

        setDrift(null);
        setDegradeReason(null);
        setPresentation(incoming);
        if (incoming?.status === "active") {
          const nextAnchor = extractPresentationAnchor(incoming);
          setAnchor(opts.pinAnchor && pinned ? pinned : nextAnchor);
        } else {
          setAnchor(null);
        }
      } catch (err) {
        if (
          isAbortLikeError(err) ||
          ac.signal.aborted ||
          !aliveRef.current ||
          requestSeqRef.current !== seq ||
          activeScopeRef.current !== reqScope ||
          credentialOwner() !== reqCredOwner
        ) {
          return;
        }
        if (!opts.background) {
          setLoadError(err);
        }
      } finally {
        if (requestSeqRef.current === seq) {
          inFlightRef.current = false;
          foregroundInFlightRef.current = false;
          if (abortRef.current === ac) abortRef.current = null;
          if (aliveRef.current && !opts.background) {
            setLoading(false);
          }
        }
      }
    },
    [abortInFlight, directionId, manager, owner, tenureId],
  );

  // When the parent triggers an explicit refresh while expanded, reload the latest snapshot;
  // when collapsed, mark cached state stale so the next expansion loads fresh data without eager fetching.
  useEffect(() => {
    if (prevRefreshTickRef.current === refreshTick) return;
    prevRefreshTickRef.current = refreshTick;
    if (!openRef.current) {
      setLoaded(false);
      setDrift(null);
      setAutoRefreshCount(0);
      return;
    }
    void fetchPage({ page: 1, pinAnchor: false, resetAutoBudget: true });
  }, [fetchPage, refreshTick]);

  // Visibility-aware bounded refresh: only active while expanded, displaying an active snapshot,
  // free of drift, under the refresh budget, and while the browser tab is visible.
  useEffect(() => {
    if (
      !open ||
      presentation?.status !== "active" ||
      drift !== null ||
      autoRefreshCount >= maxAutoRefreshes ||
      refreshIntervalMs <= 0
    ) {
      return;
    }

    let timer: ReturnType<typeof setTimeout> | null = null;
    const clearTimer = () => {
      if (timer !== null) {
        clearTimeout(timer);
        timer = null;
      }
    };

    const armTimer = () => {
      clearTimer();
      if (!isPageVisible() || !aliveRef.current) return;
      timer = setTimeout(() => {
        timer = null;
        if (!aliveRef.current || !openRef.current || !isPageVisible()) return;
        setAutoRefreshCount((count) => count + 1);
        const page = currentPageRef.current;
        void fetchPage({
          page,
          pinAnchor: page > 1,
          background: true,
        });
      }, refreshIntervalMs);
    };

    const handleVisibilityChange = () => {
      if (isPageVisible()) {
        armTimer();
      } else {
        clearTimer();
      }
    };

    armTimer();
    document.addEventListener("visibilitychange", handleVisibilityChange);
    return () => {
      clearTimer();
      document.removeEventListener("visibilitychange", handleVisibilityChange);
    };
  }, [
    autoRefreshCount,
    drift,
    fetchPage,
    maxAutoRefreshes,
    open,
    presentation?.status,
    refreshIntervalMs,
  ]);

  const handleToggle = useCallback(() => {
    const next = !open;
    setOpen(next);
    if (next && !loaded && !loading && !foregroundInFlightRef.current) {
      void fetchPage({ page: 1, pinAnchor: false, resetAutoBudget: true });
    } else if (!next) {
      abortInFlight();
      setLoading(false);
    }
  }, [abortInFlight, fetchPage, loaded, loading, open]);

  const handleReloadLatest = useCallback(() => {
    if (loading || foregroundInFlightRef.current) return;
    void fetchPage({ page: 1, pinAnchor: false, resetAutoBudget: true });
  }, [fetchPage, loading]);

  const handleGoToPage = useCallback(
    (targetPage: number) => {
      if (targetPage < 1 || loading || foregroundInFlightRef.current) return;
      void fetchPage({ page: targetPage, pinAnchor: true });
    },
    [fetchPage, loading],
  );

  // If the server explicitly already reported unconfigured before opening, stay hidden.
  if (!open && initialPresentation?.status === "unconfigured") {
    return null;
  }

  const pageRange = presentation ? computePresentationPageRange(presentation) : null;
  const fallbackText = presentation?.status === "active" ? extractContextViewFallback(presentation.view) : null;
  const missingViewPayload = presentation?.status === "active" && !fallbackText;
  const showClientDegradedBanner =
    presentation?.status === "active" &&
    (missingViewPayload || degradeReason === "unsupported_component" || degradeReason === "render_error");
  const freshnessText = freshnessLabel(presentation?.freshness_state);
  const autoRefreshPaused =
    open && presentation?.status === "active" && !drift && autoRefreshCount >= maxAutoRefreshes;

  return (
    <div className="tw-okr-presentation" data-testid="tw-okr-presentation">
      <div className="tw-okr-presentation-trigger-row">
        <button
          type="button"
          aria-expanded={open}
          aria-controls={panelId}
          onClick={handleToggle}
          className="tw-okr-disclosure-btn"
          data-testid="tw-okr-toggle-presentation"
        >
          <DisclosureChevron open={open} />
          <Icon name="layers" size={13} className="shrink-0 text-ink-3" />
          <span>{t("task-workspace.okr_presentation_disclosure")}</span>
        </button>
      </div>

      <DisclosurePanel open={open}>
        <div
          id={panelId}
          className="tw-okr-presentation-panel"
          data-testid="tw-okr-presentation-panel"
        >
          {loading && !presentation && (
            <p className="text-submeta text-ink-3" data-testid="tw-okr-presentation-loading">
              {t("task-workspace.okr_presentation_loading")}
            </p>
          )}

          {loadError != null && !loading && (
            <div
              className="tw-okr-presentation-notice"
              data-tone="attention"
              data-testid="tw-okr-presentation-error"
              role="status"
            >
              <div className="flex min-w-0 flex-1 items-start gap-2">
                <Icon name="warning" size={14} className="mt-0.5 shrink-0 text-attention" />
                <span className="text-submeta text-ink">
                  {t("task-workspace.okr_presentation_load_error", {
                    error: errorText(loadError),
                  })}
                </span>
              </div>
              <Button
                tone="secondary"
                size="sm"
                icon="retry"
                testId="tw-okr-presentation-retry"
                onClick={handleReloadLatest}
              >
                {t("task-workspace.retry")}
              </Button>
            </div>
          )}

          {loaded && !loading && !loadError && (!presentation || presentation.status === "unconfigured") && (
            <div
              className="tw-okr-presentation-notice"
              data-tone="muted"
              data-testid="tw-okr-presentation-unconfigured"
              role="status"
            >
              <div className="flex min-w-0 flex-1 items-start gap-2">
                <Icon name="info" size={14} className="mt-0.5 shrink-0 text-ink-3" />
                <span className="text-submeta text-ink-2">
                  {t("task-workspace.okr_presentation_unconfigured")}
                </span>
              </div>
            </div>
          )}

          {loaded && !loading && !loadError && presentation && presentation.status === "no_facts" && (
            <div
              className="tw-okr-presentation-notice"
              data-tone="muted"
              data-testid="tw-okr-presentation-no-facts"
              role="status"
            >
              <div className="flex min-w-0 flex-1 items-start gap-2">
                <Icon name="info" size={14} className="mt-0.5 shrink-0 text-ink-3" />
                <span className="text-submeta text-ink-2">
                  {t("task-workspace.okr_presentation_no_facts")}
                </span>
              </div>
              <IconButton
                icon="retry"
                size={26}
                iconSize={13}
                label={t("task-workspace.okr_presentation_refresh")}
                testId="tw-okr-presentation-refresh"
                onClick={handleReloadLatest}
              />
            </div>
          )}

          {loaded && !loading && !loadError && presentation && presentation.status === "view_too_large" && (
            <div
              className="tw-okr-presentation-notice"
              data-tone="attention"
              data-testid="tw-okr-presentation-too-large"
              role="status"
            >
              <div className="flex min-w-0 flex-1 items-start gap-2">
                <Icon name="info" size={14} className="mt-0.5 shrink-0 text-attention" />
                <div className="flex min-w-0 flex-col gap-0.5">
                  <span className="text-submeta font-medium text-ink">
                    {t("task-workspace.okr_presentation_too_large_title")}
                  </span>
                  <span className="text-submeta text-ink-2">
                    {t("task-workspace.okr_presentation_too_large_desc")}
                  </span>
                </div>
              </div>
            </div>
          )}

          {loaded && !loading && !loadError && presentation && presentation.status === "contract_changed" && (
            <div
              className="tw-okr-presentation-notice"
              data-tone="attention"
              data-testid="tw-okr-presentation-contract-changed"
              role="status"
            >
              <div className="flex min-w-0 flex-1 items-start gap-2">
                <Icon name="warning" size={14} className="mt-0.5 shrink-0 text-attention" />
                <div className="flex min-w-0 flex-col gap-0.5">
                  <span className="text-submeta font-medium text-ink">
                    {t("task-workspace.okr_presentation_contract_changed_title")}
                  </span>
                  <span className="text-submeta text-ink-2">
                    {t("task-workspace.okr_presentation_contract_changed_desc")}
                  </span>
                </div>
              </div>
            </div>
          )}

          {loaded && !loading && !loadError && presentation && presentation.status === "coherence_conflict" && (
            <div
              className="tw-okr-presentation-notice"
              data-tone="attention"
              data-testid="tw-okr-presentation-coherence-conflict"
              role="status"
            >
              <div className="flex min-w-0 flex-1 items-start gap-2">
                <Icon name="warning" size={14} className="mt-0.5 shrink-0 text-attention" />
                <div className="flex min-w-0 flex-col gap-0.5">
                  <span className="text-submeta font-medium text-ink">
                    {t("task-workspace.okr_presentation_snapshot_changed_title")}
                  </span>
                  <span className="text-submeta text-ink-2">
                    {t("task-workspace.okr_presentation_snapshot_changed_desc")}
                  </span>
                </div>
              </div>
              <Button
                tone="secondary"
                size="sm"
                icon="retry"
                testId="tw-okr-presentation-reload-latest"
                onClick={handleReloadLatest}
              >
                {t("task-workspace.okr_presentation_reload_latest")}
              </Button>
            </div>
          )}

          {presentation && presentation.status === "active" && pageRange && (
            <>
              {/* Calm metadata bar: kind, coverage/completeness, freshness, measured time, revision, manual refresh */}
              <div className="tw-okr-presentation-meta" data-testid="tw-okr-presentation-meta">
                <div className="tw-okr-presentation-meta-pills">
                  <span className="tw-okr-pill" data-tone="muted" data-testid="tw-okr-presentation-kind">
                    {kindLabel(presentation.kind)}
                  </span>

                  {pageRange.totalRows > 0 && (
                    <span
                      className="tw-okr-pill tabular-nums"
                      data-tone={pageRange.isCompleteScope ? "green" : "accent"}
                      data-complete={pageRange.isCompleteScope ? "true" : "false"}
                      data-testid="tw-okr-presentation-scope"
                    >
                      {pageRange.isCompleteScope
                        ? t("task-workspace.okr_presentation_scope_complete", {
                            total: pageRange.totalRows,
                          })
                        : t("task-workspace.okr_presentation_scope_paged", {
                            start: pageRange.startRow,
                            end: pageRange.endRow,
                            total: pageRange.totalRows,
                          })}
                    </span>
                  )}

                  {freshnessText && (
                    <span
                      className="tw-okr-pill"
                      data-tone={freshnessTone(presentation.freshness_state)}
                      data-testid="tw-okr-presentation-freshness"
                    >
                      {freshnessText}
                    </span>
                  )}

                  {presentation.measured_at && (
                    <span className="text-submeta text-ink-3" data-testid="tw-okr-presentation-measured-at">
                      {t("task-workspace.okr_last_measured_prefix")}{" "}
                      <When at={presentation.measured_at} className="text-ink-2" />
                    </span>
                  )}

                  {presentation.layout_revision !== undefined && presentation.layout_revision > 0 && (
                    <span
                      className="text-submeta text-ink-3 tabular-nums"
                      data-testid="tw-okr-presentation-revision"
                    >
                      {t("task-workspace.okr_presentation_layout_version", {
                        version: presentation.layout_revision,
                      })}
                    </span>
                  )}
                </div>

                <IconButton
                  icon="retry"
                  size={26}
                  iconSize={13}
                  disabled={loading}
                  label={t("task-workspace.okr_presentation_refresh")}
                  testId="tw-okr-presentation-refresh"
                  onClick={handleReloadLatest}
                />
              </div>

              {/* Snapshot or layout drift banner during same-snapshot pagination */}
              {drift && (
                <div
                  className="tw-okr-presentation-notice"
                  data-tone="attention"
                  data-drift={drift}
                  data-testid="tw-okr-presentation-drift"
                  role="status"
                >
                  <div className="flex min-w-0 flex-1 items-start gap-2">
                    <Icon name="warning" size={14} className="mt-0.5 shrink-0 text-attention" />
                    <div className="flex min-w-0 flex-col gap-0.5">
                      <span className="text-submeta font-medium text-ink">
                        {drift === "layout_changed"
                          ? t("task-workspace.okr_presentation_layout_changed_title")
                          : t("task-workspace.okr_presentation_snapshot_changed_title")}
                      </span>
                      <span className="text-submeta text-ink-2">
                        {drift === "layout_changed"
                          ? t("task-workspace.okr_presentation_layout_changed_desc")
                          : t("task-workspace.okr_presentation_snapshot_changed_desc")}
                      </span>
                    </div>
                  </div>
                  <Button
                    tone="secondary"
                    size="sm"
                    icon="retry"
                    disabled={loading}
                    testId="tw-okr-presentation-reload-latest"
                    onClick={handleReloadLatest}
                  >
                    {t("task-workspace.okr_presentation_reload_latest")}
                  </Button>
                </div>
              )}

              {/* Whole-view degradation notice when unsupported/invalid components force fallback */}
              {showClientDegradedBanner && (
                <div
                  className="tw-okr-presentation-notice"
                  data-tone="muted"
                  data-testid="tw-okr-presentation-degraded"
                  role="status"
                >
                  <div className="flex min-w-0 flex-1 items-start gap-2">
                    <Icon name="info" size={14} className="mt-0.5 shrink-0 text-ink-3" />
                    <span className="text-submeta text-ink-2">
                      {missingViewPayload
                        ? t("task-workspace.okr_presentation_degraded_native")
                        : t("task-workspace.okr_presentation_degraded_text")}
                    </span>
                  </div>
                </div>
              )}

              {/* Reused read-only ContextView renderer (never custom per-domain components) */}
              {!missingViewPayload && (
                <div
                  className="tw-okr-presentation-view"
                  aria-busy={loading}
                  data-testid="tw-okr-presentation-view"
                >
                  <ContextView raw={presentation.view} onDegrade={setDegradeReason} />
                </div>
              )}

              {/* Same-snapshot pagination footer */}
              {(pageRange.totalPages > 1 || pageRange.hasPrev || pageRange.hasNext) && (
                <nav
                  className="tw-okr-presentation-pager"
                  aria-label={t("task-workspace.okr_presentation_pagination_label")}
                  data-testid="tw-okr-presentation-pager"
                >
                  <span
                    className="text-submeta text-ink-3 tabular-nums"
                    aria-live="polite"
                    data-testid="tw-okr-presentation-page-info"
                  >
                    {t("task-workspace.okr_presentation_page_status", {
                      page: pageRange.page,
                      totalPages: pageRange.totalPages,
                      totalRows: pageRange.totalRows,
                    })}
                  </span>

                  <div className="flex shrink-0 items-center gap-1.5">
                    <Button
                      tone="secondary"
                      size="sm"
                      disabled={!pageRange.hasPrev || loading}
                      testId="tw-okr-presentation-prev"
                      onClick={() => handleGoToPage(pageRange.page - 1)}
                    >
                      {t("task-workspace.okr_presentation_prev_page")}
                    </Button>
                    <Button
                      tone="secondary"
                      size="sm"
                      disabled={!pageRange.hasNext || loading}
                      testId="tw-okr-presentation-next"
                      onClick={() => handleGoToPage(pageRange.page + 1)}
                    >
                      {t("task-workspace.okr_presentation_next_page")}
                    </Button>
                  </div>
                </nav>
              )}

              {autoRefreshPaused && (
                <p
                  className="text-submeta text-ink-3"
                  data-testid="tw-okr-presentation-refresh-paused"
                >
                  {t("task-workspace.okr_presentation_refresh_paused")}
                </p>
              )}
            </>
          )}
        </div>
      </DisclosurePanel>
    </div>
  );
}
