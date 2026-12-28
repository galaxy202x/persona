// Shared connected-work summary card for ExternalSourceSettings (legacy & detail pages) and IntegrationsFlow (v2).
// Consumes the Phase 2B (#18047) & #18452 external binding summary contract: server-paginated active and finished
// rows (with seamless client-only fallback on older hubs), incremental expand/collapse, error retry without losing
// loaded items, and distinct completed/cancelled badges.
import { useCallback, useEffect, useId, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { credentialOwner, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { defaultManager } from "../../lib/manager-choice";
import { href, onLinkClick, type Route } from "../../lib/router";
import { useStore } from "../../lib/store";
import { Button, cx, Loading } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Group, Pill, Row, RowFailed } from "../../views/settings/SettingsParts";
import {
  dedupeExternalBindings,
  externalBindingSummary,
  externalBindingSummaryKey,
  externalFinishedBindingSummary,
  externalTargetStatus,
  normalizeExternalBindingSummary,
  readExternalDirections,
  type BindingMatch,
  type ExternalBindingSummary,
  type ExternalSummaryPage,
} from "./api";
import { externalRefLabel } from "./ReferenceFields";
import { useExternalRead } from "./useExternalRead";

const INITIAL_VISIBLE = 5;
const EXPAND_STEP = 10;

interface PagedExtra {
  scope: string;
  base: unknown;
  bindings: BindingMatch[];
  page?: ExternalSummaryPage;
  nextOffset: number;
  loading: boolean;
  error?: unknown;
}

export interface ExternalBindingSummaryRead {
  data?: ExternalBindingSummary;
  error?: unknown;
  loading: boolean;
  retry: () => void;
}

/** Shared summary read hook so a container (such as IntegrationsFlow) and ConnectedWorkGroup share one request. */
export function useExternalBindingSummary(
  manager: string,
  provider?: string,
  channel?: string,
  reloadKey = 0,
): ExternalBindingSummaryRead {
  const read = useCallback(
    (signal: AbortSignal) => {
      void reloadKey;
      return externalBindingSummary(manager, provider, channel, signal, "active", { limit: INITIAL_VISIBLE, offset: 0 });
    },
    [manager, provider, channel, reloadKey],
  );
  return useExternalRead(read);
}

export interface ConnectedWorkGroupProps {
  manager: string;
  provider?: string;
  channel?: string;
  summary: ExternalBindingSummaryRead;
  title?: string;
  footer?: string;
  hideEmpty?: boolean;
  /** Render finished/cancelled work inside its own clearly labeled subsection below active rows. */
  separateFinishedSection?: boolean;
}

export function ConnectedWorkGroup({
  manager,
  provider,
  channel,
  summary,
  title,
  footer,
  hideEmpty = false,
  separateFinishedSection = false,
}: ConnectedWorkGroupProps) {
  const listId = useId();
  const finishedListId = useId();
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = JSON.stringify([owner, manager, provider ?? "", channel ?? ""]);
  const [viewState, setViewState] = useState({
    scope: scopeKey,
    includeDone: false,
    visibleCount: INITIAL_VISIBLE,
  });
  const includeDone = viewState.scope === scopeKey ? viewState.includeDone : false;
  const visibleCount = viewState.scope === scopeKey ? viewState.visibleCount : INITIAL_VISIBLE;

  const [activeExtraState, setActiveExtraState] = useState<PagedExtra | null>(null);
  const [finishedExtraState, setFinishedExtraState] = useState<PagedExtra | null>(null);
  const mountedRef = useRef(true);
  const activeScopeRef = useRef(scopeKey);
  activeScopeRef.current = scopeKey;
  const prevScopeRef = useRef(scopeKey);
  const activeFetchRef = useRef<AbortController | null>(null);
  const finishedFetchRef = useRef<AbortController | null>(null);
  const activeReqSeqRef = useRef(0);
  const finishedReqSeqRef = useRef(0);
  const loadingMoreRef = useRef(false);

  const abortActiveFetch = useCallback(() => {
    activeReqSeqRef.current += 1;
    activeFetchRef.current?.abort();
    activeFetchRef.current = null;
    if (!finishedFetchRef.current) loadingMoreRef.current = false;
  }, []);

  const abortFinishedFetch = useCallback(() => {
    finishedReqSeqRef.current += 1;
    finishedFetchRef.current?.abort();
    finishedFetchRef.current = null;
    if (!activeFetchRef.current) loadingMoreRef.current = false;
  }, []);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      abortActiveFetch();
      abortFinishedFetch();
    };
  }, [abortActiveFetch, abortFinishedFetch]);

  useEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      abortActiveFetch();
      abortFinishedFetch();
      setViewState({ scope: scopeKey, includeDone: false, visibleCount: INITIAL_VISIBLE });
      setActiveExtraState(null);
      setFinishedExtraState(null);
    }
  }, [abortActiveFetch, abortFinishedFetch, scopeKey]);

  const normalizedSummary = useMemo(
    () => normalizeExternalBindingSummary(summary.data),
    [summary.data],
  );
  const { omittedDoneCount, totalCount, hasServerCounts, doneOnlySupported } = normalizedSummary;
  const activeExtra = activeExtraState && activeExtraState.scope === scopeKey && activeExtraState.base === summary.data
    ? activeExtraState
    : null;
  const bindings = useMemo(
    () => (activeExtra?.bindings.length ? dedupeExternalBindings([...normalizedSummary.bindings, ...activeExtra.bindings]) : normalizedSummary.bindings),
    [normalizedSummary.bindings, activeExtra],
  );
  const activePage = activeExtra?.page ?? normalizedSummary.page;
  const activePaged = normalizedSummary.page !== undefined;
  const activeNextOffset = activeExtra ? activeExtra.nextOffset : normalizedSummary.nextOffset;
  const activeHasMore = Boolean(activePage?.has_more);
  const activeServerTotal = activePage ? activePage.total : totalCount;

  useEffect(() => {
    return () => {
      abortActiveFetch();
    };
  }, [abortActiveFetch, scopeKey, summary.data]);

  const readFinished = useCallback(
    (signal: AbortSignal) => {
      void owner;
      return externalFinishedBindingSummary(
        manager,
        provider,
        channel,
        signal,
        doneOnlySupported,
        { limit: INITIAL_VISIBLE, offset: 0 },
      );
    },
    [owner, manager, provider, channel, doneOnlySupported],
  );
  const finished = useExternalRead(includeDone && summary.data ? readFinished : null);
  const finishedExtra = finishedExtraState && finishedExtraState.scope === scopeKey && finishedExtraState.base === finished.data
    ? finishedExtraState
    : null;
  const finishedBindings = useMemo(() => {
    const base = finished.data?.bindings ?? [];
    return finishedExtra?.bindings.length ? dedupeExternalBindings([...base, ...finishedExtra.bindings]) : base;
  }, [finished.data, finishedExtra]);
  const finishedPage = finishedExtra?.page ?? finished.data?.page;
  const finishedPaged = finished.data?.page !== undefined;
  const finishedNextOffset = finishedExtra ? finishedExtra.nextOffset : (finished.data?.nextOffset ?? 0);
  const finishedHasMore = Boolean(finishedPage?.has_more);
  const finishedServerTotal = finishedPage ? finishedPage.total : (finished.data?.totalCount ?? 0);

  useEffect(() => {
    return () => {
      abortFinishedFetch();
    };
  }, [abortFinishedFetch, scopeKey, finished.data, includeDone]);

  const hasDirectionTarget = useMemo(
    () => bindings.some((b) => b.target_kind === "direction") || finishedBindings.some((b) => b.target_kind === "direction"),
    [bindings, finishedBindings],
  );
  const readDirections = useCallback((signal: AbortSignal) => {
    void owner;
    return readExternalDirections(manager, signal);
  }, [owner, manager]);
  const directions = useExternalRead(hasDirectionTarget ? readDirections : null);
  const todos = useStore((state) => state.todos);
  const todoTitles = useMemo(
    () => new Map(todos.filter((row) => (row.manager ?? defaultManager()) === manager).map((row) => [row.id, row.title])),
    [todos, manager],
  );
  const directionTitles = useMemo(
    () => new Map(directions.data?.map((row) => [row.id, row.name || row.title])),
    [directions.data],
  );

  const showFlows = !hideEmpty || summary.loading || summary.error !== undefined || bindings.length > 0 || omittedDoneCount > 0 || includeDone;
  if (!showFlows) return null;

  const finishedKeys = new Set(finishedBindings.map(externalBindingSummaryKey));
  const activeBindings = finishedKeys.size
    ? bindings.filter((binding) => !finishedKeys.has(externalBindingSummaryKey(binding)))
    : bindings;
  const overlapCount = bindings.length - activeBindings.length;
  const totalActiveExpected = activePaged
    ? Math.max(activeBindings.length, activeServerTotal - overlapCount)
    : activeBindings.length;
  const totalFinishedExpected = includeDone
    ? (finishedPaged ? Math.max(finishedBindings.length, finishedServerTotal) : finishedBindings.length)
    : 0;

  // Give finished work its own preview and spend any expansion beyond the active rows on more finished rows.
  const visibleActive = activeBindings.slice(0, visibleCount);
  const finishedLimit = INITIAL_VISIBLE + Math.max(0, visibleCount - Math.max(INITIAL_VISIBLE, totalActiveExpected));
  const visibleFinished = includeDone ? finishedBindings.slice(0, finishedLimit) : [];
  const visibleCombined = [...visibleActive, ...visibleFinished];

  const remainingActive = Math.max(0, totalActiveExpected - visibleActive.length);
  const remainingFinished = includeDone ? Math.max(0, totalFinishedExpected - visibleFinished.length) : 0;
  const remainingCount = remainingActive + remainingFinished;
  const hasMoreServer = activeHasMore || (includeDone && finishedHasMore);
  const canShowMore = remainingCount > 0 || (activePaged && activeHasMore) || (includeDone && finishedPaged && finishedHasMore);
  const nextExpandCount = remainingCount > 0 ? Math.min(remainingCount, EXPAND_STEP) : EXPAND_STEP;
  const canShowFewer = visibleCount > INITIAL_VISIBLE && visibleCombined.length >
    Math.min(activeBindings.length, INITIAL_VISIBLE) + Math.min(includeDone ? finishedBindings.length : 0, INITIAL_VISIBLE);
  const loadingMore = Boolean(activeExtra?.loading || finishedExtra?.loading);
  const loadMoreError = activeExtra?.error ?? finishedExtra?.error;
  const showFinishedToggle = Boolean(summary.data) && (includeDone || omittedDoneCount > 0);
  const showControlsBar = visibleCombined.length > 0 && (canShowMore || canShowFewer || showFinishedToggle || loadMoreError !== undefined);
  const activeHeaderTotal = activePaged
    ? totalActiveExpected
    : Math.max(activeBindings.length, totalCount - overlapCount);
  const visibleTotal = activeHeaderTotal + (includeDone && finished.data ? totalFinishedExpected : 0);
  const headerCount = summary.data && visibleTotal > 0
    ? t(!(includeDone && finished.data) && hasServerCounts ? "external-sources.flows_count_active" : "external-sources.flows_count_total", { count: visibleTotal })
    : undefined;

  const fetchNextActivePage = (targetVisible: number) => {
    const baseSnapshot = summary.data;
    const prevBindings = activeExtra?.bindings ?? [];
    const prevPage = activePage;
    const offset = activeNextOffset;
    const reqScope = activeScopeRef.current;
    const reqOwner = credentialOwner();
    abortActiveFetch();
    const seq = ++activeReqSeqRef.current;
    const controller = new AbortController();
    activeFetchRef.current = controller;
    loadingMoreRef.current = true;
    setActiveExtraState({
      scope: reqScope,
      base: baseSnapshot,
      bindings: prevBindings,
      page: prevPage,
      nextOffset: offset,
      loading: true,
    });
    void externalBindingSummary(manager, provider, channel, controller.signal, "active", { limit: EXPAND_STEP, offset }).then(
      (raw) => {
        if (
          controller.signal.aborted ||
          !mountedRef.current ||
          activeReqSeqRef.current !== seq ||
          activeScopeRef.current !== reqScope ||
          credentialOwner() !== reqOwner
        ) {
          return;
        }
        if (activeFetchRef.current === controller) activeFetchRef.current = null;
        if (!finishedFetchRef.current) loadingMoreRef.current = false;
        const pageData = normalizeExternalBindingSummary(raw);
        const mergedExtra = dedupeExternalBindings([...prevBindings, ...pageData.bindings]);
        const nextPage = pageData.page
          ? { ...pageData.page, has_more: pageData.rawCount > 0 ? pageData.page.has_more : false }
          : prevPage
            ? { ...prevPage, has_more: false }
            : undefined;
        const nextOffset = pageData.page ? pageData.page.offset + pageData.rawCount : offset + pageData.rawCount;
        setActiveExtraState({
          scope: reqScope,
          base: baseSnapshot,
          bindings: mergedExtra,
          page: nextPage,
          nextOffset,
          loading: false,
        });
        setViewState((prev) => ({
          scope: reqScope,
          includeDone: prev.scope === reqScope ? prev.includeDone : false,
          visibleCount: Math.max(prev.scope === reqScope ? prev.visibleCount : INITIAL_VISIBLE, targetVisible),
        }));
      },
      (error) => {
        if (
          controller.signal.aborted ||
          isAbort(error) ||
          !mountedRef.current ||
          activeReqSeqRef.current !== seq ||
          activeScopeRef.current !== reqScope ||
          credentialOwner() !== reqOwner
        ) {
          return;
        }
        if (activeFetchRef.current === controller) activeFetchRef.current = null;
        if (!finishedFetchRef.current) loadingMoreRef.current = false;
        setActiveExtraState({
          scope: reqScope,
          base: baseSnapshot,
          bindings: prevBindings,
          page: prevPage,
          nextOffset: offset,
          loading: false,
          error,
        });
      },
    );
  };

  const fetchNextFinishedPage = (targetVisible: number) => {
    const baseSnapshot = finished.data;
    const prevBindings = finishedExtra?.bindings ?? [];
    const prevPage = finishedPage;
    const offset = finishedNextOffset;
    const reqScope = activeScopeRef.current;
    const reqOwner = credentialOwner();
    abortFinishedFetch();
    const seq = ++finishedReqSeqRef.current;
    const controller = new AbortController();
    finishedFetchRef.current = controller;
    loadingMoreRef.current = true;
    setFinishedExtraState({
      scope: reqScope,
      base: baseSnapshot,
      bindings: prevBindings,
      page: prevPage,
      nextOffset: offset,
      loading: true,
    });
    void externalFinishedBindingSummary(manager, provider, channel, controller.signal, doneOnlySupported, { limit: EXPAND_STEP, offset }).then(
      (pageData) => {
        if (
          controller.signal.aborted ||
          !mountedRef.current ||
          finishedReqSeqRef.current !== seq ||
          activeScopeRef.current !== reqScope ||
          credentialOwner() !== reqOwner
        ) {
          return;
        }
        if (finishedFetchRef.current === controller) finishedFetchRef.current = null;
        if (!activeFetchRef.current) loadingMoreRef.current = false;
        const mergedExtra = dedupeExternalBindings([...prevBindings, ...pageData.bindings]);
        const nextPage = pageData.page
          ? { ...pageData.page, has_more: pageData.rawCount > 0 ? pageData.page.has_more : false }
          : prevPage
            ? { ...prevPage, has_more: false }
            : undefined;
        const nextOffset = pageData.page ? pageData.page.offset + pageData.rawCount : offset + pageData.rawCount;
        setFinishedExtraState({
          scope: reqScope,
          base: baseSnapshot,
          bindings: mergedExtra,
          page: nextPage,
          nextOffset,
          loading: false,
        });
        setViewState((prev) => ({
          scope: reqScope,
          includeDone: prev.scope === reqScope ? prev.includeDone : true,
          visibleCount: Math.max(prev.scope === reqScope ? prev.visibleCount : INITIAL_VISIBLE, targetVisible),
        }));
      },
      (error) => {
        if (
          controller.signal.aborted ||
          isAbort(error) ||
          !mountedRef.current ||
          finishedReqSeqRef.current !== seq ||
          activeScopeRef.current !== reqScope ||
          credentialOwner() !== reqOwner
        ) {
          return;
        }
        if (finishedFetchRef.current === controller) finishedFetchRef.current = null;
        if (!activeFetchRef.current) loadingMoreRef.current = false;
        setFinishedExtraState({
          scope: reqScope,
          base: baseSnapshot,
          bindings: prevBindings,
          page: prevPage,
          nextOffset: offset,
          loading: false,
          error,
        });
      },
    );
  };

  const handleShowMore = () => {
    if (loadingMore || loadingMoreRef.current) return;
    if (remainingActive > 0 || (activePaged && activeHasMore && visibleActive.length >= activeBindings.length)) {
      const targetVisible = visibleCount + EXPAND_STEP;
      if (activePaged && activeHasMore && activeBindings.length < targetVisible) {
        fetchNextActivePage(targetVisible);
        return;
      }
      setViewState({ scope: scopeKey, includeDone, visibleCount: targetVisible });
      return;
    }
    if (includeDone && (remainingFinished > 0 || (finishedPaged && finishedHasMore))) {
      const nextVisible = Math.max(visibleCount, totalActiveExpected) + EXPAND_STEP;
      const targetFinished = finishedLimit + EXPAND_STEP;
      if (finishedPaged && finishedHasMore && finishedBindings.length < targetFinished) {
        fetchNextFinishedPage(nextVisible);
        return;
      }
      setViewState({ scope: scopeKey, includeDone, visibleCount: nextVisible });
      return;
    }
    if (hasMoreServer) {
      setViewState({ scope: scopeKey, includeDone, visibleCount: visibleCount + EXPAND_STEP });
    }
  };
  const handleShowFewer = () => {
    abortActiveFetch();
    abortFinishedFetch();
    setActiveExtraState((prev) => (prev && prev.loading ? { ...prev, loading: false } : prev));
    setFinishedExtraState((prev) => (prev && prev.loading ? { ...prev, loading: false } : prev));
    setViewState({
      scope: scopeKey,
      includeDone,
      visibleCount: INITIAL_VISIBLE,
    });
  };
  const toggleFinished = (
    <Button
      tone="quiet"
      className="min-h-11 whitespace-nowrap"
      aria-pressed={includeDone}
      aria-controls={separateFinishedSection ? finishedListId : listId}
      onClick={() => {
        const nextIncludeDone = !includeDone;
        if (!nextIncludeDone) {
          abortFinishedFetch();
          setFinishedExtraState((prev) => (prev && prev.loading ? { ...prev, loading: false } : prev));
        }
        setViewState({ scope: scopeKey, includeDone: nextIncludeDone, visibleCount });
      }}
    >
      {includeDone ? t("external-sources.hide_finished") : t("external-sources.show_finished", { count: omittedDoneCount })}
    </Button>
  );

  const renderBindingRow = (binding: BindingMatch) => {
    const { external_ref: ref, target_kind: kind, target_id: id } = binding;
    const label = binding.target_title?.trim()
      || (kind === "direction" ? directionTitles : todoTitles).get(id)?.trim()
      || t(`external-sources.${kind}`);
    const status = externalTargetStatus(binding);
    const done = status === "completed" || status === "cancelled";
    const target: Route = kind === "todo" ? { name: "todos", id, manager } : { name: "todos", direction: id, manager };
    return (
      <li key={externalBindingSummaryKey(binding)} data-completed={status === "completed" || undefined} data-target-status={status}>
        <a
          href={href(target)}
          onClick={(e) => onLinkClick(e, target)}
          className="flex min-h-11 items-center gap-3 px-4 py-2.5 hover:bg-hover focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent"
        >
          <div className="min-w-0 flex-1 [overflow-wrap:anywhere]">
            <span className={cx("text-meta font-medium", done ? "text-ink-2" : "text-ink")}>{label}</span>
            <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-submeta text-ink-3">
              <span>{externalRefLabel(ref)}</span>
              {done && (
                <Pill tone={status === "completed" ? "green" : undefined}>
                  {t(status === "cancelled" ? "external-sources.cancelled" : "external-sources.completed")}
                </Pill>
              )}
              {binding.source === "repository_link" && <Pill>{t("external-sources.repository_link")}</Pill>}
            </div>
          </div>
          <Icon name="chevronRight" size={12} className="shrink-0 text-ink-3" />
        </a>
      </li>
    );
  };

  const renderFinishedBlock = includeDone && separateFinishedSection && (
    <div id={finishedListId} data-connected-work-finished className="border-t border-line">
      <div className="flex items-center justify-between gap-2 bg-inset px-4 py-1.5 text-submeta font-medium text-ink-3">
        <span>{t("external-sources.finished_section")}</span>
        {finished.data && (
          <span className="tabular-nums">{t("external-sources.flows_count_total", { count: totalFinishedExpected })}</span>
        )}
      </div>
      {finished.loading && <div className="px-4 py-3"><Loading /></div>}
      {finished.error !== undefined && <RowFailed text={errorText(finished.error)} retry={t("todos.retry")} onRetry={finished.retry} />}
      {visibleFinished.length > 0 && (
        <ul className="divide-y divide-line">
          {visibleFinished.map(renderBindingRow)}
        </ul>
      )}
    </div>
  );

  return (
    <Group
      anchor="connected-work"
      title={title ?? t("external-sources.flows")}
      right={headerCount && <span className="shrink-0 text-label text-ink-3 tabular-nums" data-connected-work-count>{headerCount}</span>}
      footer={footer}
    >
      {summary.loading && <div className="px-4 py-3"><Loading /></div>}
      {summary.error !== undefined && <RowFailed text={errorText(summary.error)} retry={t("todos.retry")} onRetry={summary.retry} />}
      {!separateFinishedSection && finished.loading && <div className="px-4 py-3"><Loading /></div>}
      {!separateFinishedSection && finished.error !== undefined && <RowFailed text={errorText(finished.error)} retry={t("todos.retry")} onRetry={finished.retry} />}

      {summary.data && !visibleActive.length && (showFinishedToggle ? (
        <div className="flex flex-wrap items-center justify-between gap-2 px-4 py-1.5" data-connected-work-empty-active>
          <span className="text-meta text-ink-2">{t("external-sources.no_active_flows")}</span>
          {!visibleFinished.length && toggleFinished}
        </div>
      ) : (
        <Row label={t("external-sources.no_flows")} wrapHint />
      ))}

      {separateFinishedSection ? (
        <>
          {visibleActive.length > 0 && (
            <ul id={listId} className="divide-y divide-line">
              {visibleActive.map(renderBindingRow)}
            </ul>
          )}
          {renderFinishedBlock}
        </>
      ) : (
        visibleCombined.length > 0 && (
          <ul id={listId} className="divide-y divide-line">
            {visibleCombined.map(renderBindingRow)}
          </ul>
        )
      )}

      {loadMoreError !== undefined && (
        <RowFailed text={errorText(loadMoreError)} retry={t("todos.retry")} onRetry={handleShowMore} />
      )}

      {showControlsBar && (
        <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-1" data-connected-work-controls>
          {(canShowMore || canShowFewer) && (
            <div className="flex flex-wrap items-center gap-1">
              {canShowMore && (
                <Button
                  tone="quiet"
                  className="min-h-11 whitespace-nowrap"
                  busy={loadingMore}
                  disabled={loadingMore}
                  expanded={false}
                  aria-controls={listId}
                  data-connected-work-load-more
                  onClick={handleShowMore}
                >
                  {t("external-sources.show_more", { count: nextExpandCount })}
                </Button>
              )}
              {canShowFewer && (
                <Button tone="quiet" className="min-h-11 whitespace-nowrap" disabled={loadingMore} expanded aria-controls={listId} onClick={handleShowFewer}>
                  {t("external-sources.show_fewer")}
                </Button>
              )}
            </div>
          )}
          {showFinishedToggle && toggleFinished}
        </div>
      )}
    </Group>
  );
}
