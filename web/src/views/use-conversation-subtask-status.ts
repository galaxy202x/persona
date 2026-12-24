// React hook wiring the sidebar to the unified per-conversation subtask status rollup.
// Reads only existing in-memory stores (directionTree, store.todos/sessions/interactions/answered, feed.plans/trays)
// with zero per-row requests or polling, and stabilizes entry references to preserve SessionRow memoization.
import { useMemo, useRef, useSyncExternalStore } from "react";
import {
  computeConversationSubtaskStatuses,
  createDirectionAgentWaitObserver,
  stabilizeSubtaskStatuses,
  type ConversationSubtaskStatus,
} from "../lib/conversation-subtask-status";
import { directionTreeNow, subscribeDirectionTree, type Direction, type DirectionAgent, type DirectionTree } from "../lib/direction-tree";
import { useFeed } from "../lib/feed";
import { getState, subscribe, taskSessionLookup, useStore } from "../lib/store";
import { withInteractionLookup } from "../lib/todos";
import { answeredLookup } from "./assistant/answered-lookup";

const EMPTY_RECORD = {};
const EMPTY_LIST: never[] = [];
const NO_SETTLED_AGENTS: ReadonlySet<DirectionAgent> = new Set();
const waitListeners = new Set<() => void>();
let settledAgents = NO_SETTLED_AGENTS;
let stopObservingWaits: (() => void) | undefined;

function subscribeSettledAgents(listener: () => void) {
  waitListeners.add(listener);
  if (!stopObservingWaits) {
    const observe = createDirectionAgentWaitObserver();
    let previousTree: ReturnType<typeof directionTreeNow>;
    let previous: Pick<ReturnType<typeof getState>, "sessions" | "sessionSummaries" | "taskRows" | "interactions" | "answered"> | undefined;
    const update = () => {
      const tree = directionTreeNow();
      const state = getState();
      if (previous && tree === previousTree && state.sessions === previous.sessions && state.sessionSummaries === previous.sessionSummaries &&
        state.taskRows === previous.taskRows && state.interactions === previous.interactions && state.answered === previous.answered) return;
      previousTree = tree;
      previous = state;
      const next = observe(tree, withInteractionLookup(taskSessionLookup(state), state.interactions), state.answered);
      if (next === settledAgents) return;
      settledAgents = next;
      waitListeners.forEach((notify) => notify());
    };
    const stopTree = subscribeDirectionTree(update);
    const stopStore = subscribe(update);
    stopObservingWaits = () => {
      stopTree();
      stopStore();
      settledAgents = NO_SETTLED_AGENTS;
    };
    update();
  }
  return () => {
    waitListeners.delete(listener);
    if (waitListeners.size > 0) return;
    stopObservingWaits?.();
    stopObservingWaits = undefined;
  };
}

/** Track accepted tree snapshots even when React batches a tree read and a worker update in one render. */
export function useSettledTreeAgents() {
  return useSyncExternalStore(subscribeSettledAgents, () => settledAgents);
}

export function useConversationSubtaskStatuses(opts: {
  directionTree: DirectionTree | null | undefined;
  conversationNodes: readonly Direction[];
  knownConversationIds: ReadonlySet<string>;
  mainId?: string;
  backgroundSupervisor?: string;
  manager?: string;
}): ReadonlyMap<string, ConversationSubtaskStatus> {
  const { directionTree, conversationNodes, knownConversationIds, mainId, backgroundSupervisor, manager } = opts;
  const todos = useStore((s) => s.todos);
  const plans = useFeed((s) => s.plans);
  const trays = useFeed((s) => s.trays);
  const deferred = useFeed((s) => s.later);

  const hasWorkSources = todos.length > 0 ||
    Boolean(directionTree?.directions.length) ||
    conversationNodes.length > 0;

  // Avoid subscribing to unrelated agent session pushes when no todos or direction tree exist.
  const sessions = useStore((s) => (hasWorkSources ? s.sessions : EMPTY_RECORD));
  const sessionSummaries = useStore((s) => (hasWorkSources ? s.sessionSummaries : EMPTY_LIST));
  const agentSummaries = useStore((s) => (hasWorkSources ? s.agentSummaries : EMPTY_LIST));
  const taskRows = useStore((s) => (hasWorkSources ? s.taskRows : EMPTY_RECORD));
  const interactions = useStore((s) => (hasWorkSources ? s.interactions : EMPTY_LIST));
  const answered = useStore((s) => (hasWorkSources ? s.answered : EMPTY_RECORD));
  const settledTreeAgents = useSettledTreeAgents();

  const lookup = useMemo(
    () => (hasWorkSources
      ? answeredLookup(taskSessionLookup({ sessions, sessionSummaries, agentSummaries, taskRows }), interactions, answered)
      : undefined),
    [hasWorkSources, sessions, sessionSummaries, agentSummaries, taskRows, interactions, answered],
  );

  const prevRef = useRef<Map<string, ConversationSubtaskStatus>>(new Map());

  return useMemo(() => {
    const computed = computeConversationSubtaskStatuses({
      directionTree,
      conversationNodes,
      todos,
      interactions,
      plans,
      trays,
      deferred,
      lookup,
      settledTreeAgents,
      knownConversationIds,
      mainId,
      backgroundSupervisor,
      manager,
    });
    const stable = stabilizeSubtaskStatuses(prevRef.current, computed);
    prevRef.current = stable;
    return stable;
  }, [
    directionTree,
    conversationNodes,
    todos,
    interactions,
    plans,
    trays,
    deferred,
    lookup,
    settledTreeAgents,
    knownConversationIds,
    mainId,
    backgroundSupervisor,
    manager,
  ]);
}
