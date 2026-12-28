import {
  Component,
  lazy,
  Suspense,
  useCallback,
  useEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
  useSyncExternalStore,
  type ReactNode,
} from "react";
import { t } from "../../i18n";
import { credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { lazyPage } from "../../lib/lazy-page";
import type { DirectionDetailRead } from "../../lib/direction-sessions";
import { useDirectionSessionsOn } from "../../lib/direction-sessions-gate";
import { useDirectionOutlineLab } from "../../lib/labs";
import { directionTitle, type DirectionTree } from "../../lib/direction-tree";
import { messageManager, sameManager, useChosenManager, useKnownDefault, useShownManager } from "../../lib/manager-choice";
import { navigate, type Route } from "../../lib/router";
import { onHubEvent, useStore } from "../../lib/store";
import { decisionDismissed } from "../../lib/supervision";
import { onTodoReadsChanged } from "../../lib/todo-read-changes";
import {
  activeDecisionLater,
  heldForBriefing,
  isCancelled,
  isClosedForHistory,
  openAsk,
  type Todo,
  type TodoAsk,
} from "../../lib/todos";
import type {
  DirectionSummaryDecisionItem,
  DirectionSummaryRunningItem,
} from "../../pages/direction-summary/DirectionSummary";
import { Button, IconButton, Loading } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { DirectionStateText } from "../../views/DirectionMarks";
import { RowFailed } from "../../views/settings/SettingsParts";
import {
  hasActiveTreeAgent,
  readDirectionTaskDetail,
  readExternalDirections,
  readScopedDirectionTree,
  type ExternalDirectionInfo,
} from "./api";
import { CandidateFence, type TaskFetchResolution } from "./direction-fence";
import { ExternalSourcesEntry } from "./ExternalSourcesEntry";

// The direction's question outline (#38708), as the daily feed (today / yesterday / earlier), with its Labs switch on.
const DirectionDetailOutline = lazyPage(() => import("../../pages/direction-outline/OverviewOutline").then((m) => m.DirectionDetailOutline));
const DirectionSummary = lazyPage(
  () => import("../../pages/direction-summary/DirectionSummary").then((m) => m.DirectionSummary),
  { listed: false },
);
const DirectionFiledSessionsCard = lazy(() =>
  import("./DirectionFiledSessionsCard").then((m) => ({ default: m.DirectionFiledSessionsCard })),
);

/** Isolates DirectionSummary chunk/render failures so the task list, Back button, and task links stay usable. */
class DirectionSummaryBoundary extends Component<
  { resetKey: string; children: ReactNode },
  { failed: boolean }
> {
  state = { failed: false };

  static getDerivedStateFromError(): { failed: boolean } {
    return { failed: true };
  }

  componentDidUpdate(prevProps: { resetKey: string }) {
    if (prevProps.resetKey !== this.props.resetKey && this.state.failed) {
      this.setState({ failed: false });
    }
  }

  render() {
    if (this.state.failed) {
      return (
        <div
          data-testid="direction-summary-error"
          role="status"
          className="mt-3 rounded-card border border-line bg-inset px-3.5 py-2.5"
        >
          <p className="text-meta text-ink-3">{t("external-sources.direction_unavailable")}</p>
        </div>
      );
    }
    return this.props.children;
  }
}

function sameScopedManager(
  rowManager: string | undefined,
  targetManager: string,
  hasExplicitManager: boolean,
  knownDefault: string,
): boolean {
  // Before the roster settles, never match unstamped default-manager rows against an explicit manager prop.
  if (!rowManager && hasExplicitManager && !knownDefault) return false;
  return sameManager(rowManager, targetManager);
}

function belongsToDirection(
  td: Todo,
  directionId: string,
  manager: string,
  hasExplicitManager: boolean,
  knownDefault: string,
): boolean {
  if (!sameScopedManager(td.manager, manager, hasExplicitManager, knownDefault)) return false;
  const dirId = td.effective_direction_id?.trim() || td.direction_id?.trim();
  return dirId === directionId;
}

function currentOpenAsk(td: Todo | undefined): TodoAsk | undefined {
  if (!td || td.done_at || isCancelled(td) || isClosedForHistory(td)) return undefined;
  const ask = openAsk(td);
  if (!ask) return undefined;
  if (decisionDismissed(td) || activeDecisionLater(td) || heldForBriefing(td)) return undefined;
  return ask;
}

function isDecisionSuppressedOrSettled(td: Todo): boolean {
  if (td.done_at || isCancelled(td) || isClosedForHistory(td)) return true;
  if (decisionDismissed(td) || activeDecisionLater(td) || heldForBriefing(td)) return true;
  if (currentOpenAsk(td)) return false;
  if (td.phase !== undefined && td.phase !== "needs_you") return true;
  if (td.core_summary !== true && td.ask === null && td.phase !== "needs_you") return true;
  return false;
}

function askSummaryQuestion(ask: TodoAsk): string {
  return ask.headline?.trim() || ask.question?.trim() || ask.verdict.trim();
}

function todoRoundSignature(td: Todo | undefined): string {
  if (!td) return "";
  return JSON.stringify([
    td.card_version ?? "",
    td.phase ?? "",
    td.ask_pending === true ? "1" : td.ask_pending === false ? "0" : "",
    td.ask?.asked_at ?? "",
    td.decision_review?.review_at ?? "",
    td.decision_review?.dismissal_id ?? "",
    td.decision_later?.round_at ?? "",
    td.updated_at ?? "",
  ]);
}

function hubMessageMatchesManager(msg: Record<string, unknown>, targetManager: string): boolean {
  return sameManager(messageManager(msg), targetManager);
}

function classifyTaskDetail(todo: Todo | null, notFound: boolean | undefined, directionId: string, manager: string): TaskFetchResolution {
  if (notFound) return { notFound: true, todo: null, excluded: true, hasOpenAsk: false };
  if (!todo) return { todo: null, excluded: false, hasOpenAsk: false };
  const todoDir = todo.effective_direction_id?.trim() || todo.direction_id?.trim() || "";
  const wrongDirection = Boolean(todoDir && todoDir !== directionId);
  const wrongManager = Boolean(todo.manager && !sameManager(todo.manager, manager));
  return {
    todo,
    excluded: wrongDirection || wrongManager || isDecisionSuppressedOrSettled(todo),
    hasOpenAsk: Boolean(currentOpenAsk(todo)),
  };
}

// Coalesces bursts of directions frames into one leader/tree refresh while bounding refresh frequency.
const LIVE_REFRESH_COALESCE_MS = 120;

type DirectionsReadState = {
  scopeKey: string;
  data?: ExternalDirectionInfo[];
  error?: unknown;
  loading: boolean;
};

type ScopedTreeState = {
  scopeKey: string;
  status: "loading" | "ready" | "unavailable";
  tree: DirectionTree | null;
};

export function DirectionDetail({ id, manager: named, onToggleSidebar, backRoute = { name: "todos" } }: {
  id: string;
  manager?: string;
  onToggleSidebar?: () => void;
  backRoute?: Route;
}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const chosen = useChosenManager();
  const knownDefault = useKnownDefault();
  const current = useShownManager();
  const manager = named ?? current;
  const hasExplicitManager = named !== undefined;
  // When no explicit manager is given and neither switcher nor roster has settled, let bindScopedAssistant
  // use currentAssistant so its provisional-default fence guards against a non-"assistant" hub default.
  const requestManager = named ?? (chosen || knownDefault || undefined);
  const isDefaultManager = knownDefault ? manager === knownDefault : (!chosen && manager === current);
  const scopeKey = JSON.stringify([owner, manager, knownDefault, chosen ?? "", id]);
  const allTodos = useStore((s) => s.todos);
  const todosLoaded = useStore((s) => s.todosLoaded);
  const todosSupported = useStore((s) => s.todosSupported);
  const todosError = useStore((s) => s.todosError);

  const showFiledSessions = useDirectionSessionsOn();
  const directionOutlineOn = useDirectionOutlineLab();
  const [filedState, setFiledState] = useState<{ scopeKey: string; detail: DirectionDetailRead } | null>(null);
  const filedDetail = filedState?.scopeKey === scopeKey ? filedState.detail : null;
  useEffect(() => {
    setFiledState((prev) => (prev?.scopeKey === scopeKey ? prev : null));
  }, [scopeKey]);
  const handleFiledDetailLoaded = useCallback(
    (detail: DirectionDetailRead) => setFiledState({ scopeKey, detail }),
    [scopeKey],
  );

  // Scoped /assistant/leaders read with live background refresh (keeps prior valid report visible until newer arrives).
  const [leadersRefreshTick, setLeadersRefreshTick] = useState(0);
  const [directionsState, setDirectionsState] = useState<DirectionsReadState>({ scopeKey: "", loading: true });
  const leadersGenRef = useRef(0);

  useEffect(() => {
    const gen = ++leadersGenRef.current;
    const controller = new AbortController();
    setDirectionsState((prev) =>
      prev.scopeKey === scopeKey && prev.data !== undefined
        ? prev
        : { scopeKey, loading: true },
    );
    void readExternalDirections(requestManager, controller.signal, true).then(
      (data) => {
        if (controller.signal.aborted || leadersGenRef.current !== gen || owner !== credentialOwner()) return;
        setDirectionsState({ scopeKey, data, loading: false });
      },
      (error: unknown) => {
        if (controller.signal.aborted || leadersGenRef.current !== gen || owner !== credentialOwner()) return;
        setDirectionsState((prev) =>
          prev.scopeKey === scopeKey && prev.data !== undefined
            ? { ...prev, loading: false }
            : { scopeKey, error, loading: false },
        );
      },
    );
    return () => {
      leadersGenRef.current += 1;
      controller.abort();
    };
  }, [scopeKey, requestManager, owner, leadersRefreshTick]);

  const directions = directionsState.scopeKey === scopeKey
    ? directionsState
    : { scopeKey, loading: true, data: undefined, error: undefined };
  const retryDirections = useCallback(() => setLeadersRefreshTick((n) => n + 1), []);

  // Scoped direction tree bound to (credentialOwner, manager, generation, seq); survives route remounts.
  const [treeRefreshTick, setTreeRefreshTick] = useState(0);
  const [treeState, setTreeState] = useState<ScopedTreeState>({ scopeKey: "", status: "loading", tree: null });
  const treeGenRef = useRef(0);

  useEffect(() => {
    const gen = ++treeGenRef.current;
    const controller = new AbortController();
    setTreeState((prev) =>
      prev.scopeKey === scopeKey && prev.status === "ready"
        ? prev
        : { scopeKey, status: "loading", tree: null },
    );
    void readScopedDirectionTree(requestManager, controller.signal).then((result) => {
      if (controller.signal.aborted || treeGenRef.current !== gen || owner !== credentialOwner()) return;
      if (result.status === "stale") return;
      if (result.snapshot.owner !== owner || !sameManager(result.snapshot.manager, manager)) return;
      if (result.status === "ready") {
        setTreeState({ scopeKey, status: "ready", tree: result.tree });
      } else {
        setTreeState((prev) =>
          prev.scopeKey === scopeKey && prev.status === "ready"
            ? prev
            : { scopeKey, status: "unavailable", tree: null },
        );
      }
    });
    return () => {
      treeGenRef.current += 1;
      controller.abort();
    };
  }, [scopeKey, requestManager, owner, treeRefreshTick]);

  // Live convergence while open: refresh leader progress reports and scoped tree on hub events or tab visibility.
  useEffect(() => {
    const refreshLive = () => {
      setLeadersRefreshTick((n) => n + 1);
      setTreeRefreshTick((n) => n + 1);
    };
    let directionsTimer: ReturnType<typeof setTimeout> | undefined;
    let directionsPending = false;
    const scheduleDirectionsRefresh = () => {
      directionsPending = true;
      if (directionsTimer !== undefined) return;
      directionsTimer = setTimeout(() => {
        directionsTimer = undefined;
        if (!directionsPending) return;
        directionsPending = false;
        refreshLive();
      }, LIVE_REFRESH_COALESCE_MS);
    };
    const offDirections = onHubEvent("directions", (msg) => {
      if (hubMessageMatchesManager(msg, manager)) scheduleDirectionsRefresh();
    });
    const offHello = onHubEvent("hello", () => refreshLive());
    const offTodos = onTodoReadsChanged((change) => {
      if (change === "reset") refreshLive();
    });
    const onVisible = () => {
      if (typeof document !== "undefined" && document.visibilityState === "visible") refreshLive();
    };
    if (typeof document !== "undefined") document.addEventListener("visibilitychange", onVisible);
    return () => {
      if (directionsTimer !== undefined) clearTimeout(directionsTimer);
      offDirections();
      offHello();
      offTodos();
      if (typeof document !== "undefined") document.removeEventListener("visibilitychange", onVisible);
    };
  }, [manager]);

  const activeTreeState: ScopedTreeState = treeState.scopeKey === scopeKey
    ? treeState
    : { scopeKey, status: "loading", tree: null };
  const effectiveTree = activeTreeState.status === "ready" ? activeTreeState.tree : undefined;

  const direction = directions.data?.find((entry) => entry.id === id);
  const scopedTreeNode = useMemo(
    () => (effectiveTree ? effectiveTree.directions.find((d) => d.id === id && !d.secretary) : undefined),
    [effectiveTree, id],
  );
  const title = direction?.name || direction?.title || (scopedTreeNode ? directionTitle(scopedTreeNode) : "") || filedDetail?.name || t("external-sources.untitled");
  const hasKnownTitle = Boolean(direction || scopedTreeNode || filedDetail?.name);

  const projectedTasks = scopedTreeNode?.tasks;
  const legacyTasks = useMemo(() => {
    if (projectedTasks) return [];
    const now = Date.now();
    return allTodos.filter((td) => {
      if (!belongsToDirection(td, id, manager, hasExplicitManager, knownDefault)) return false;
      if (td.done_at || isCancelled(td)) return false;
      if (td.view?.section === "someday" || (td.someday_until && Date.parse(td.someday_until) > now)) return false;
      return true;
    });
  }, [projectedTasks, allTodos, id, manager, hasExplicitManager, knownDefault]);

  const activeTasks = projectedTasks ?? legacyTasks;
  const visibleTasks = activeTasks;
  const needsYouCount = projectedTasks
    ? scopedTreeNode?.counts.needs_you ?? 0
    : legacyTasks.filter((td) => td.view?.section === "needs_you" || Boolean(openAsk(td))).length;

  const scopedTodosById = useMemo(() => {
    const map = new Map<string, Todo>();
    for (const td of allTodos) {
      if (!sameScopedManager(td.manager, manager, hasExplicitManager, knownDefault)) continue;
      const dirId = td.effective_direction_id?.trim() || td.direction_id?.trim();
      const supId = td.supervision?.supervisor?.trim();
      if (dirId !== id && (dirId || supId !== id)) continue;
      if (!map.has(td.id)) map.set(td.id, td);
    }
    return map;
  }, [allTodos, id, manager, hasExplicitManager, knownDefault]);

  // Wait for the same-assistant direction tree to settle before choosing a fallback candidate so a single
  // visit never fetches task A from legacyTodos and then task B when the tree arrives.
  const { loadedAskDecision, fallbackCandidate, rawPendingTotal } = useMemo(() => {
    if (activeTreeState.status === "loading") {
      return {
        loadedAskDecision: undefined,
        fallbackCandidate: undefined,
        rawPendingTotal: 0,
      };
    }

    if (projectedTasks !== undefined) {
      const treeNeedsYou = projectedTasks.filter((task) => task.state === "needs_you");
      let suppressedCount = 0;
      const eligible: typeof treeNeedsYou = [];
      for (const task of treeNeedsYou) {
        const loaded = scopedTodosById.get(task.id);
        if (loaded && isDecisionSuppressedOrSettled(loaded)) {
          suppressedCount += 1;
          continue;
        }
        eligible.push(task);
      }
      const total = Math.max(eligible.length, (scopedTreeNode?.counts.needs_you ?? 0) - suppressedCount);
      for (const task of eligible) {
        const loaded = scopedTodosById.get(task.id);
        const ask = currentOpenAsk(loaded);
        if (loaded && ask) {
          const cost = ask.cost_of_waiting?.trim() || undefined;
          return {
            loadedAskDecision: {
              taskId: task.id,
              title: loaded.title || task.title,
              question: askSummaryQuestion(ask),
              ...(cost ? { costOfWaiting: cost } : {}),
            } satisfies DirectionSummaryDecisionItem,
            fallbackCandidate: undefined,
            rawPendingTotal: total,
          };
        }
      }
      const first = eligible[0];
      return {
        loadedAskDecision: undefined,
        fallbackCandidate: first ? { id: first.id, title: first.title } : undefined,
        rawPendingTotal: total,
      };
    }

    const legacyNeedsYou = legacyTasks.filter((td) => {
      if (isDecisionSuppressedOrSettled(td)) return false;
      return Boolean(currentOpenAsk(td)) || td.phase === "needs_you" || td.ask_pending === true || td.view?.section === "needs_you" || td.supervision?.state === "needs_user";
    });
    for (const td of legacyNeedsYou) {
      const ask = currentOpenAsk(td);
      if (ask) {
        const cost = ask.cost_of_waiting?.trim() || undefined;
        return {
          loadedAskDecision: {
            taskId: td.id,
            title: td.title,
            question: askSummaryQuestion(ask),
            ...(cost ? { costOfWaiting: cost } : {}),
          } satisfies DirectionSummaryDecisionItem,
          fallbackCandidate: undefined,
          rawPendingTotal: legacyNeedsYou.length,
        };
      }
    }
    const first = legacyNeedsYou[0];
    return {
      loadedAskDecision: undefined,
      fallbackCandidate: first ? { id: first.id, title: first.title } : undefined,
      rawPendingTotal: legacyNeedsYou.length,
    };
  }, [activeTreeState.status, projectedTasks, scopedTreeNode?.counts.needs_you, scopedTodosById, legacyTasks]);

  // Strict per-visit initial fetch budget of 1: once granted to a candidate task ID during this visit,
  // never fan out to fetch a second different task; subsequent updates coalesce only for that candidate.
  const fenceRef = useRef<CandidateFence | null>(null);
  if (fenceRef.current === null) fenceRef.current = new CandidateFence();
  const fence = fenceRef.current;
  const [, rerender] = useReducer((n: number) => n + 1, 0);

  const boundedCandidateId = fence.syncBudget(scopeKey, Boolean(loadedAskDecision), fallbackCandidate?.id);
  const boundedCandidate = boundedCandidateId && fallbackCandidate?.id === boundedCandidateId ? fallbackCandidate : undefined;
  const candidateId = boundedCandidate?.id;
  const candidateScopeKey = candidateId ? JSON.stringify([scopeKey, candidateId]) : "";
  const candidateStoreSig = candidateId ? todoRoundSignature(scopedTodosById.get(candidateId)) : "";
  fence.setLatestStoreSig(candidateStoreSig);

  // Give each entry into a candidateScopeKey a unique visit id so A -> undefined -> A never flashes stale state.
  const visitId = fence.enterCandidateScope(candidateScopeKey);
  const revalidateCount = fence.revalidateCountFor(candidateScopeKey);

  // Track genuine store round changes without re-fetching when the store merely hydrates an already in-flight candidate.
  useEffect(() => {
    if (fence.observeStoreSig(candidateScopeKey, candidateStoreSig)) rerender();
  }, [fence, candidateScopeKey, candidateStoreSig]);

  // Re-validate this same candidate when another window, hub push, or reconnect signals a change -
  // including recovering from a transient detail-fetch failure.
  useEffect(() => {
    if (!candidateScopeKey || !candidateId) return;
    const offReads = onTodoReadsChanged((change) => {
      if (fence.onReadsChanged(change, candidateScopeKey, candidateId, manager, isDefaultManager)) rerender();
    });
    const offDirections = onHubEvent("directions", (msg) => {
      if (!hubMessageMatchesManager(msg, manager)) return;
      if (fence.onDirectionsFrame(true, candidateScopeKey)) rerender();
    });
    const offHello = onHubEvent("hello", () => {
      if (fence.onHello(candidateScopeKey)) rerender();
    });
    return () => {
      offReads();
      offDirections();
      offHello();
    };
  }, [fence, candidateScopeKey, candidateId, manager, isDefaultManager]);

  const fetchKey = candidateScopeKey ? `${visitId}\u0000${candidateScopeKey}\u0000${revalidateCount}` : "";

  useEffect(() => {
    const request = fence.beginFetch(fetchKey, candidateScopeKey, candidateId ?? "");
    if (!request.active) return;
    const controller = new AbortController();
    rerender();
    void readDirectionTaskDetail(requestManager, candidateId!, controller.signal).then(
      ({ todo, notFound }) => {
        if (!fence.isFetchResponseCurrent(request, controller.signal.aborted, owner, credentialOwner())) return;
        fence.completeFetchSuccess(request, classifyTaskDetail(todo, notFound, id, manager));
        rerender();
      },
      () => {
        if (!fence.isFetchResponseCurrent(request, controller.signal.aborted, owner, credentialOwner())) return;
        fence.completeFetchFailure(request);
        rerender();
      },
    );
    return () => {
      fence.cancelFetch();
      controller.abort();
    };
  }, [fence, fetchKey, candidateScopeKey, candidateId, requestManager, manager, id, owner]);

  const currentFetchedAsk = fetchKey ? fence.currentFetchedAsk(fetchKey) : null;

  const { decisionStatus, summaryDecision, decisionLoading, decisionDetailFailed, pendingTotalCount } = useMemo(() => {
    if (activeTreeState.status === "loading") {
      return {
        decisionStatus: "loading" as const,
        summaryDecision: null,
        decisionLoading: true,
        decisionDetailFailed: false,
        pendingTotalCount: 0,
      };
    }

    const treeAuthoritative = activeTreeState.status === "ready" && scopedTreeNode !== undefined;
    const noSourceStatus = (): "loading" | "unavailable" | "ready" => {
      if (treeAuthoritative) return "ready";
      if (!todosLoaded && todosSupported && !todosError) return "loading";
      if (!todosSupported || Boolean(todosError) || !isDefaultManager) return "unavailable";
      return "ready";
    };

    if (loadedAskDecision) {
      return {
        decisionStatus: "ready" as const,
        summaryDecision: loadedAskDecision,
        decisionLoading: false,
        decisionDetailFailed: false,
        pendingTotalCount: rawPendingTotal,
      };
    }
    if (!fallbackCandidate) {
      return {
        decisionStatus: noSourceStatus(),
        summaryDecision: null,
        decisionLoading: false,
        decisionDetailFailed: false,
        pendingTotalCount: rawPendingTotal,
      };
    }
    if (!boundedCandidate) {
      // Initial budget was already spent on another task during this visit: show honest count without extra fetches.
      return {
        decisionStatus: "ready" as const,
        summaryDecision: null,
        decisionLoading: false,
        decisionDetailFailed: false,
        pendingTotalCount: rawPendingTotal,
      };
    }
    if (!currentFetchedAsk || currentFetchedAsk.status === "loading") {
      return {
        decisionStatus: "ready" as const,
        summaryDecision: { taskId: boundedCandidate.id, title: boundedCandidate.title } satisfies DirectionSummaryDecisionItem,
        decisionLoading: true,
        decisionDetailFailed: false,
        pendingTotalCount: rawPendingTotal,
      };
    }
    if (currentFetchedAsk.status === "excluded") {
      return {
        decisionStatus: "ready" as const,
        summaryDecision: null,
        decisionLoading: false,
        decisionDetailFailed: false,
        pendingTotalCount: Math.max(0, rawPendingTotal - 1),
      };
    }
    if (currentFetchedAsk.status === "failed") {
      return {
        decisionStatus: "ready" as const,
        summaryDecision: { taskId: boundedCandidate.id, title: boundedCandidate.title } satisfies DirectionSummaryDecisionItem,
        decisionLoading: false,
        decisionDetailFailed: true,
        pendingTotalCount: rawPendingTotal,
      };
    }
    const detail = currentFetchedAsk.todo;
    if (detail) {
      const ask = currentOpenAsk(detail);
      if (ask) {
        const cost = ask.cost_of_waiting?.trim() || undefined;
        return {
          decisionStatus: "ready" as const,
          summaryDecision: {
            taskId: detail.id,
            title: detail.title || boundedCandidate.title,
            question: askSummaryQuestion(ask),
            ...(cost ? { costOfWaiting: cost } : {}),
          } satisfies DirectionSummaryDecisionItem,
          decisionLoading: false,
          decisionDetailFailed: false,
          pendingTotalCount: rawPendingTotal,
        };
      }
    }
    return {
      decisionStatus: "ready" as const,
      summaryDecision: { taskId: boundedCandidate.id, title: boundedCandidate.title } satisfies DirectionSummaryDecisionItem,
      decisionLoading: false,
      decisionDetailFailed: false,
      pendingTotalCount: rawPendingTotal,
    };
  }, [
    activeTreeState.status,
    scopedTreeNode,
    todosLoaded,
    todosSupported,
    todosError,
    isDefaultManager,
    loadedAskDecision,
    fallbackCandidate,
    boundedCandidate,
    currentFetchedAsk,
    rawPendingTotal,
  ]);

  const { runningStatus, runningActive, runningItems, runningTotalCount } = useMemo(() => {
    if (activeTreeState.status === "loading") {
      return {
        runningStatus: "loading" as const,
        runningActive: false,
        runningItems: [] as DirectionSummaryRunningItem[],
        runningTotalCount: 0,
      };
    }
    if (activeTreeState.status !== "ready" || !scopedTreeNode) {
      // Without a live direction tree for this direction, never present flat legacy todo rows as live execution state.
      return {
        runningStatus: "unavailable" as const,
        runningActive: false,
        runningItems: [] as DirectionSummaryRunningItem[],
        runningTotalCount: 0,
      };
    }
    const rawWorkingTasks = (scopedTreeNode.tasks ?? []).filter((task) => task.state === "working");
    // Prefer tasks with an actively executing agent while preserving direction-tree order within each group.
    const liveTasks = rawWorkingTasks.filter((task) => hasActiveTreeAgent(task.agents));
    const quietWorkingTasks = rawWorkingTasks.filter((task) => !hasActiveTreeAgent(task.agents));
    const workingTasks: DirectionSummaryRunningItem[] = [...liveTasks, ...quietWorkingTasks].map((task) => ({
      id: task.id,
      title: task.title,
      state: task.state,
      waitKind: task.wait_kind,
      clickable: true,
    }));
    const workingSessions: DirectionSummaryRunningItem[] = (scopedTreeNode.sessions ?? [])
      .filter((session) => session.state === "working")
      .map((session) => ({
        id: `${session.machine_id}/${session.session_id}`,
        title: session.title || session.session_id,
        state: "working",
        clickable: false,
      }));
    const combined = [...workingTasks, ...workingSessions];
    return {
      runningStatus: "ready" as const,
      // Strictly follow the hub direction tree's `running` flag; task state `working` alone does not mean active execution.
      runningActive: scopedTreeNode.running === true,
      runningItems: combined.slice(0, 2),
      runningTotalCount: combined.length,
    };
  }, [activeTreeState.status, scopedTreeNode]);

  const showSummary = hasKnownTitle || directions.loading || activeTreeState.status === "loading" || activeTasks.length > 0;
  const openTask = useCallback((taskId: string) => navigate({ name: "todos", id: taskId, manager }), [manager]);

  const handleBack = () => {
    const state = history.state as { fromTodos?: boolean } | null;
    if (state?.fromTodos && history.length > 1) {
      history.back();
      return;
    }
    navigate(backRoute);
  };

  return (
    <div className="h-full min-w-0 overflow-y-auto">
      <div className="mx-auto max-w-3xl px-4 py-4 sm:px-6">
        <div className="flex flex-wrap items-center gap-2">
          <Button tone="quiet" className="-ml-4 min-h-11" icon="chevronLeft" onClick={handleBack}>{t("todos.back_to_list")}</Button>
          {onToggleSidebar && <IconButton icon="sidebar" label={t("agents-agentsview.sidebar")} onClick={onToggleSidebar} className="ml-auto lg:hidden" />}
        </div>
        <h1 className="mt-3 text-card-title font-semibold text-ink [overflow-wrap:anywhere]">{hasKnownTitle ? title : t("external-sources.direction_details")}</h1>
        {showSummary && (
          <DirectionSummaryBoundary resetKey={scopeKey}>
            <Suspense fallback={null}>
              <DirectionSummary
                key={scopeKey}
                notes={direction?.notes}
                notesAt={direction?.notes_at}
                reached={direction?.progress?.reached}
                reachedAt={direction?.progress?.at}
                hasProgressReport={Boolean(direction?.progress)}
                directionLoading={directions.loading}
                directionFailed={directions.error !== undefined || Boolean(directions.data && !direction)}
                runningStatus={runningStatus}
                runningActive={runningActive}
                runningItems={runningItems}
                runningTotalCount={runningTotalCount}
                decisionStatus={decisionStatus}
                decisionLoading={decisionLoading}
                decisionDetailFailed={decisionDetailFailed}
                decision={summaryDecision}
                pendingTotalCount={pendingTotalCount}
                onOpenTask={openTask}
              />
            </Suspense>
          </DirectionSummaryBoundary>
        )}
        {activeTasks.length > 0 && (
          <section
            data-testid="direction-detail-todos-summary"
            aria-label={t("todos.v2_direction_active_summary_label")}
            className="mt-3 rounded-card border border-line bg-inset px-3.5 py-2.5"
          >
            <div className="flex flex-wrap items-center justify-between gap-2 text-label text-ink-2">
              <span className="inline-flex items-center gap-1.5 font-medium text-ink">
                <Icon name="target" size={13} className="shrink-0 text-ink-3" />
                <span>{t("todos.v2_direction_active_count", { count: activeTasks.length })}</span>
              </span>
              {needsYouCount > 0 && (
                <span className="inline-flex items-center gap-1 rounded-full bg-field px-2 py-0.5 text-submeta font-medium text-status-needs-ink tabular-nums">
                  <span className="size-1.5 rounded-full bg-status-needs" aria-hidden />
                  {t("todos.v2_header_needs_you", { count: needsYouCount })}
                </span>
              )}
            </div>
            <ul className="mt-2 flex flex-col gap-1">
              {visibleTasks.map((td) => (
                <li key={td.id}>
                  <button
                    type="button"
                    onClick={() => navigate({ name: "todos", id: td.id, manager })}
                    className="flex w-full items-center justify-between gap-2 rounded-control px-2 py-1 text-left text-meta text-ink transition-colors hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent"
                  >
                    <span className="min-w-0 flex-1 truncate">{td.title}</span>
                    {"state" in td && <DirectionStateText state={td.state} waitKind={td.wait_kind} />}
                    <Icon name="chevronRight" size={12} className="shrink-0 text-ink-3" />
                  </button>
                </li>
              ))}
            </ul>
          </section>
        )}
        {directionOutlineOn && (
          <div data-direction-detail-outline className="mt-4">
            <Suspense fallback={null}><DirectionDetailOutline direction={id} manager={manager} /></Suspense>
          </div>
        )}
        {showFiledSessions && (
          <Suspense fallback={null}>
            <DirectionFiledSessionsCard key={scopeKey} id={id} manager={manager} onDetailLoaded={handleFiledDetailLoaded} />
          </Suspense>
        )}
        {directions.loading && <Loading />}
        {directions.error !== undefined && <RowFailed text={errorText(directions.error)} retry={t("todos.retry")} onRetry={retryDirections} />}
        {directions.data && !direction && !showFiledSessions && <p className="mt-3 text-meta text-ink-3">{t("external-sources.direction_unavailable")}</p>}
        {direction && <ExternalSourcesEntry id={id} manager={manager} kind="direction" title={title} />}
      </div>
    </div>
  );
}
