import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { formatDate, t } from "../../i18n";
import { errorText } from "../../lib/api";
import { stripBase } from "../../lib/base";
import { hubLinkTarget } from "../../lib/link-more";
import { ago } from "../../lib/format";
import { appSocketReady, onAppSocket } from "../../lib/store";
import { onTodoReadsChanged } from "../../lib/todo-read-changes";
import { domainDetailGeneration } from "../../lib/domain-detail-cache";
import { fetchTodoJourney, type TodoJourney, type TodoJourneyEvent } from "../../lib/task-story-journey";
import { storyEvidenceURL, taskStory, taskStoryEventText, type TaskStory } from "../../lib/task-story";
import type { TaskGlance } from "../../lib/task-glance";
import type { Todo } from "../../lib/todos";
import type { TaskDetailRow } from "../../features/tasks/types";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { ONE_PANE, useMedia } from "../../lib/viewport";
import type { WebUIPlacementEntryID } from "../../lib/ui-placements-registry";
import { Button, cx, useNow } from "../../ui/atoms";
import { TaskStoryDiagram } from "../tasks/TaskStoryDiagram";
import { deriveTaskStoryDiagram, resolveTaskStoryDiagramSelection, type TaskStoryDiagramSelection, type TaskStoryDiagramSlot } from "../tasks/task-story-diagram";
import { taskStoryDiagramStory } from "../tasks/task-story-diagram-story";
import { projectTasksDetailToolbar } from "../tasks/tasks-detail-toolbar-placements";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { EvidenceLinks } from "./EvidenceLink";
import {
  projectTaskStory,
  TASK_STORY_CLAIM_LINK,
  TASK_STORY_LATEST_CLAIM,
  TASK_STORY_RECORDED_CLAIM,
  TASK_STORY_REPORTED_CLAIM,
  TASK_STORY_SUMMARY_CHANGE,
  TASK_STORY_SCENE_CHANGE,
  TASK_STORY_EVENT_EVIDENCE,
  TASK_STORY_HISTORY_EVENTS,
  TASK_STORY_ORIGIN_EVENT,
  TASK_STORY_PRIOR_DECISIONS,
  TASK_STORY_JOURNEY_BODY,
  TASK_STORY_SCENE_JOURNEY,
  TASK_STORY_SHARED_JOURNEY,
} from "./task-story-placements";

const FOLD = "flex min-h-9 w-full min-w-0 items-center gap-2 text-meta font-medium text-ink pointer-coarse:min-h-11";

/** Nulls on the Core detail wire mean the same absent records as undefined on Todo. No fields are added. */
export function taskDetailStoryTodo(task: TaskDetailRow): Todo {
  return {
    ...task,
    brief: task.brief ?? undefined,
    supervision: task.supervision ?? undefined,
    ask: task.ask ?? undefined,
    decision_review: task.decision_review ?? undefined,
    delivery: task.delivery ?? undefined,
    check: task.check ?? undefined,
    result_report: task.result_report ?? undefined,
  } as Todo;
}

// Story-only fallback predicate: the shared EvidenceLink component and its call graph stay untouched.
// It mirrors its safe-URL and redundant self-/todos/<id> rejection without rendering a second host.
function canRenderStoryEvidence(link: string | undefined, todoId: string): boolean {
  const safe = storyEvidenceURL(link);
  if (!safe) return false;
  const parsed = new URL(safe);
  if (parsed.search || parsed.hash) return true;
  const path = stripBase(hubLinkTarget(safe)?.pathname ?? parsed.pathname).replace(/\/+$/, "");
  return path !== `/todos/${encodeURIComponent(todoId)}` && path !== `/todos/${todoId}`;
}

function ClaimEvidence({ todoId, claim, compact = false }: { todoId: string; claim: { url?: string; evidence?: string; id: string }; compact?: boolean; placementId?: WebUIPlacementEntryID }) {
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(ONE_PANE);
  const storyPlacement = projectTaskStory(publicPlacements, narrow ? "compact" : "regular");
  if (claim.url && canRenderStoryEvidence(claim.url, todoId)) return storyPlacement.showClaimLink
    ? <EvidenceLinks ask={{ link: claim.url }} todoId={todoId} chip="field" data-ui-placement={TASK_STORY_CLAIM_LINK} />
    : null;
  if (claim.evidence) return <span data-task-story-evidence-text title={compact ? claim.evidence : undefined}
    className={cx("min-w-0 text-ink-3 [overflow-wrap:anywhere]", compact && "truncate")}>{claim.evidence}</span>;
  return <span data-task-story-evidence-ref={claim.id} className="shrink-0 text-submeta text-ink-3">{t("task-story.evidence_recorded")}</span>;
}

/** One compact, read-only evidence line. The row that owns it retains all navigation and actions. */
export function TaskStoryLatestChange({ story, todo, now, compact = true, showReported = true }: {
  story: TaskStory;
  todo: Todo;
  now: number;
  compact?: boolean;
  showReported?: boolean;
  placementId?: WebUIPlacementEntryID;
}) {
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(ONE_PANE);
  const storyPlacement = projectTaskStory(publicPlacements, narrow ? "compact" : "regular");
  const change = story.latestChange;
  const recorded = story.latestRecorded;
  const shown = change ?? recorded;
  const reported = showReported && story.latestReported && story.latestReported.text !== shown?.text ? story.latestReported : undefined;
  return (
    <div data-task-story-latest className={cx("min-w-0 text-label text-ink-2", compact ? "flex flex-wrap items-center gap-x-1.5 gap-y-0.5" : "space-y-1")}>
      <span data-story-confidence={shown?.confidence ?? "unknown"} data-story-verification={shown?.verification} className={cx("min-w-0", compact && "truncate")}>
        {change ? t("task-story.latest_verified", { change: change.text }) : recorded ? t("task-story.latest_recorded", { change: recorded.text }) : t("task-story.latest_verified_unknown")}
      </span>
      {shown && <span className="shrink-0 text-submeta text-ink-3">{!compact && " "}
        {shown.at && Number.isFinite(Date.parse(shown.at))
          ? <time dateTime={shown.at} title={formatDate(shown.at, { dateStyle: "medium", timeStyle: "short" })}>{ago(shown.at, now)}</time>
          : t("task-story.age_unknown")}
      </span>}
      {shown && storyPlacement.showLatestClaim && <>{!compact && " "}<ClaimEvidence todoId={todo.id} claim={shown} compact={compact} placementId={TASK_STORY_LATEST_CLAIM} /></>}
      {change && recorded && <div data-task-story-recorded data-story-verification="recorded" className="basis-full min-w-0 text-ink-2">
        <span>{t("task-story.latest_recorded", { change: recorded.text })}</span>
        {recorded.at && Number.isFinite(Date.parse(recorded.at)) && <> · <time className="text-submeta text-ink-3" dateTime={recorded.at}>{ago(recorded.at, now)}</time></>}
        {storyPlacement.showRecordedClaim && <ClaimEvidence todoId={todo.id} claim={recorded} compact={compact} placementId={TASK_STORY_RECORDED_CLAIM} />}
      </div>}
      {story.workers > 1 && <span data-task-story-workers className="shrink-0 text-submeta text-ink-3">{!compact && " "}{t("task-story.workers", { count: story.workers })}</span>}
      {reported && <div data-task-story-reported data-story-confidence="reported" className="basis-full min-w-0 text-ink-2">
        <span className="font-medium text-orange">{t("task-story.reported_label")}</span>{" "}
        <span className="[overflow-wrap:anywhere]">{reported.text}</span>
        {reported.at && Number.isFinite(Date.parse(reported.at)) && <> · <time className="text-submeta text-ink-3" dateTime={reported.at}>{ago(reported.at, now)}</time></>}
        {(reported.url || reported.evidence) && storyPlacement.showReportedClaim &&
          <ClaimEvidence todoId={todo.id} claim={reported} compact={compact} placementId={TASK_STORY_REPORTED_CLAIM} />}
      </div>}
    </div>
  );
}

export function TaskStoryCurrentMeta({ story, showStatus = true, stale }: { story: TaskStory; showStatus?: boolean; stale?: boolean }) {
  return (
    <div data-task-story-current data-task-story-source-revision={story.sourceRevision} className="min-w-0 space-y-1 text-meta text-ink-2">
      {showStatus && story.current && <div className="min-w-0">
        <span data-story-confidence={story.current.confidence} className="font-medium text-ink">{story.current.text}</span>
        {story.current.detail && <span> · {story.current.detail}</span>}
        {story.current.evidenceRef && <span data-task-story-evidence-ref={story.current.evidenceRef} className="sr-only">{t("task-story.evidence_recorded")}</span>}
      </div>}
      <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-label text-ink-3">
        <span>{t("task-story.current_situation")}</span>
        {stale && <span role="status" className="text-status-needs-ink" data-task-story-stale="">{t("task-story-diagram.stale")}</span>}
        {story.asOf && Number.isFinite(Date.parse(story.asOf))
          ? <time data-task-story-as-of dateTime={story.asOf}>{t("task-story.as_of", { time: formatDate(story.asOf, { dateStyle: "medium", timeStyle: "short" }) })}</time>
          : <span data-task-story-as-of-unknown data-story-confidence="unknown">{t("task-story.as_of_unknown")}</span>}
        {story.current?.confidence === "unknown" && <span data-story-confidence="unknown">{t("task-story.confidence_unknown")}</span>}
      </div>
    </div>
  );
}

interface JourneyState {
  key: string;
  status: "loading" | "ready" | "error";
  journey?: TodoJourney | null;
  generation?: number;
  error?: unknown;
}

interface SharedJourney {
  key: string;
  state: JourneyState;
  stale: boolean;
  retry: () => void;
  selectedNodeId: TaskStoryDiagramSlot | null;
  selectNode: (node: TaskStoryDiagramSlot | null) => void;
}

const TaskStoryJourneyContext = createContext<SharedJourney | undefined>(undefined);
const journeyKey = (todo: Pick<Todo, "id" | "manager">) => `${todo.manager ?? ""}/${todo.id}`;

/** Connected summary for the Core detail, whose current main response has no Story as-of field. */
export function TaskStorySummary({ todo, glance, showStatus = false }: { todo: Todo; glance: TaskGlance; showStatus?: boolean }) {
  const now = useNow(60_000);
  const shared = useContext(TaskStoryJourneyContext);
  const journey = shared?.key === journeyKey(todo) && shared.state.status === "ready" ? shared.state.journey : undefined;
  const story = useMemo(() => taskStory({ todo, glance, journey, now }), [todo, glance, journey, now]);
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(ONE_PANE);
  const storyPlacement = projectTaskStory(publicPlacements, narrow ? "compact" : "regular");
  return <div className="min-w-0 space-y-2 rounded-control bg-surface p-3 shadow-hairline">
    <TaskStoryCurrentMeta story={story} showStatus={showStatus} stale={shared?.key === journeyKey(todo) && shared.stale} />
    {storyPlacement.showSummaryChange &&
      <TaskStoryLatestChange story={story} todo={todo} now={now} compact={false} placementId={TASK_STORY_SUMMARY_CHANGE} />}
  </div>;
}

/** Core detail renders served criteria through its existing CriterionLine mount, with a legacy render-prop fallback. */
export function TaskStoryServedCriteria({ todo, glance, children }: { todo: Todo; glance: TaskGlance; children: (served: TaskStory | undefined) => ReactNode }) {
  const now = useNow(60_000);
  const shared = useContext(TaskStoryJourneyContext);
  const journey = shared?.key === journeyKey(todo) && shared.state.status === "ready" ? shared.state.journey : undefined;
  const story = useMemo(() => taskStory({ todo, glance, journey, now }), [todo, glance, journey, now]);
  return <>{children(story.criteriaKnown === undefined ? undefined : story)}</>;
}

function EventEvidence({ event, todoId }: { event: TodoJourneyEvent; todoId: string; placementId?: WebUIPlacementEntryID }) {
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(ONE_PANE);
  const storyPlacement = projectTaskStory(publicPlacements, narrow ? "compact" : "regular");
  const url = storyEvidenceURL(event.url) ?? storyEvidenceURL(event.deep_link);
  if (url && canRenderStoryEvidence(url, todoId)) return storyPlacement.showEventEvidence
    ? <EvidenceLinks ask={{ link: url }} todoId={todoId} chip="field" data-ui-placement={TASK_STORY_EVENT_EVIDENCE} />
    : null;
  return <span data-task-story-evidence-ref={event.ref || event.id} className="shrink-0 text-submeta text-ink-3">{t("task-story.journey_record")}</span>;
}

function EventList({ events, todoId }: { events: readonly TodoJourneyEvent[]; todoId: string; placementId?: WebUIPlacementEntryID }) {
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(ONE_PANE);
  const storyPlacement = projectTaskStory(publicPlacements, narrow ? "compact" : "regular");
  const ordered = [...events].reverse();
  return <ul className="min-w-0 divide-y divide-line">{ordered.map((event) => <li key={event.id} data-task-story-event={event.code} className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1 py-2 text-meta">
    <span className="min-w-0 flex-1 basis-full text-ink [overflow-wrap:anywhere] sm:basis-auto">{taskStoryEventText(event)}</span>
    {Number.isFinite(Date.parse(event.at)) && <time dateTime={event.at} className="shrink-0 text-label text-ink-3">{formatDate(event.at, { dateStyle: "short", timeStyle: "short" })}</time>}
    {storyPlacement.showEventEvidence && <EventEvidence event={event} todoId={todoId} placementId={TASK_STORY_EVENT_EVIDENCE} />}
  </li>)}</ul>;
}

function useJourney(todo: Todo) {
  const { id, manager, updated_at, card_version, decision_review, decision_later, ask } = todo;
  const key = journeyKey(todo);
  // The connection pill has a grace period. The evidence must go stale at the actual drop,
  // and stay stale until a read started after the next authenticated hello succeeds.
  const [{ online, generation }, setFeed] = useState(() => ({ online: appSocketReady(), generation: 0 }));
  useEffect(() => {
    const sync = (up: boolean) => setFeed((feed) => feed.online === up ? feed
      : { online: up, generation: feed.generation + (up ? 1 : 0) });
    const unsubscribe = onAppSocket(sync);
    sync(appSocketReady());
    return unsubscribe;
  }, []);
  const retry = useCallback(() => setFeed((feed) => ({ ...feed, generation: feed.generation + 1 })), []);
  // The settled push loop signals "detail" for an unchanged revision or invalidates
  // the whole detail cache before a full read. Ignore ordinary list reads.
  useEffect(() => {
    let previous = domainDetailGeneration(id).global;
    return onTodoReadsChanged((change) => {
      if (change === undefined) {
        // Only the completed list read consumes its epoch. A different task can
        // publish a write while that read is still in flight.
        const current = domainDetailGeneration(id).global;
        if (current !== previous) retry();
        previous = current;
      } else if (change === "detail" ||
        (typeof change === "object" && change.id === id && (!change.manager || !manager || change.manager === manager))) retry();
    });
  }, [id, manager, retry]);
  const [state, setState] = useState<JourneyState>({ key, status: "loading" });
  // A dismissal, undo or deferral changes the visible round without editing the task.
  useEffect(() => {
    const controller = new AbortController();
    // Refresh a loaded task in place. A task/manager switch is loading immediately through the keyed render below.
    setState((current) => current.key === key && current.status === "ready" ? { ...current, error: undefined } : { key, status: "loading" });
    void fetchTodoJourney(id, manager, controller.signal).then((journey) => {
      if (!controller.signal.aborted) setState({ key, status: "ready", generation, journey });
    }, (error: unknown) => {
      if (!controller.signal.aborted) setState((current) => current.key === key && current.status === "ready"
        ? { ...current, error }
        : { key, status: "error", error });
    });
    return () => controller.abort();
  }, [id, manager, updated_at, card_version, generation, key, ask?.asked_at,
    decision_review?.review_at, decision_review?.dismissal_id, decision_later?.receipt]);
  const current: JourneyState = state.key === key ? state : { key, status: "loading" };
  const stale = current.status === "ready" && (!online || current.generation !== generation || current.error !== undefined);
  return { state: current, stale, retry };
}

export function TaskStoryJourneyProvider({ todo, children }: { todo: Todo; children: ReactNode }) {
  const journey = useJourney(todo);
  const key = journeyKey(todo);
  const [selected, setSelected] = useState<{ key: string; node: TaskStoryDiagramSlot } | null>(null);
  const selectedNodeId = selected?.key === key ? selected.node : null;
  const selectNode = (node: TaskStoryDiagramSlot | null) => setSelected(node ? { key, node } : null);
  return <TaskStoryJourneyContext.Provider value={{ key, ...journey, selectedNodeId, selectNode }}>{children}</TaskStoryJourneyContext.Provider>;
}

function backsNode(event: TodoJourneyEvent, ids: readonly string[]) {
  return ids.includes(event.id) || (event.ref !== undefined && ids.includes(event.ref));
}

export function TaskStoryDiagramScene({ todo }: { todo: Todo }) {
  const shared = useContext(TaskStoryJourneyContext);
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(ONE_PANE);
  const visible = projectTasksDetailToolbar(publicPlacements, narrow ? "compact" : "regular").showStoryDiagram;
  const matches = shared?.key === journeyKey(todo);
  const selectedNodeId = matches && visible ? shared.selectedNodeId : null;
  useEffect(() => {
    if (matches && !visible && shared.selectedNodeId) shared.selectNode(null);
  }, [matches, visible, shared]);
  const journey = matches && shared.state.status === "ready" ? shared.state.journey : undefined;
  const story = useMemo(() => taskStoryDiagramStory(todo, journey), [todo, journey]);
  if (!matches || !shared || !visible || shared.state.status !== "ready") return null;
  const placement = projectTaskStory(publicPlacements, narrow ? "compact" : "regular");
  const historyVisible = placement.showSharedJourney && placement.showJourneyBody && placement.showHistoryEvents;
  return <TaskStoryDiagram key={shared.key} story={story} connected={!shared.stale} narrow={narrow}
    selectionContext={historyVisible ? undefined : (node) => {
      // A single selected record, not a second history list. Never reveal hidden links.
      const event = journey?.events.findLast((item) => backsNode(item, node.evidence_ids));
      return <>
        {event ? taskStoryEventText(event) : node.label}
        {event && Number.isFinite(Date.parse(event.at)) && <> · <time dateTime={event.at}>{formatDate(event.at, { dateStyle: "short", timeStyle: "short" })}</time></>}
      </>;
    }}
    selectedNodeId={selectedNodeId} onSelectNode={(selection) => shared.selectNode(selection?.node_id ?? null)} />;
}

function JourneyError({ error, retry }: { error: unknown; retry: () => void }) {
  return <div role="alert" className="mb-2 flex flex-wrap items-center gap-2 text-meta text-ink-2">
    <span className="min-w-0 flex-1">{t("task-story.history_unknown")} · {errorText(error)}</span>
    <Button tone="quiet" size="sm" icon="retry" onClick={retry}>{t("tasks-core.retry")}</Button>
  </div>;
}

function JourneyBody({ todo, state, retry, selection }: { todo: Todo; state: JourneyState; retry: () => void; placementId?: WebUIPlacementEntryID; selection?: TaskStoryDiagramSelection | null }) {
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(ONE_PANE);
  const storyPlacement = projectTaskStory(publicPlacements, narrow ? "compact" : "regular");
  if (state.status === "loading") return <p role="status" className="text-meta text-ink-3">{t("task-story.history_loading")}</p>;
  if (state.status === "error") return <JourneyError error={state.error} retry={retry} />;
  const refreshError = state.error !== undefined && <JourneyError error={state.error} retry={retry} />;
  if (!state.journey || state.journey.events.length === 0) return <>{refreshError}<p data-task-story-history-unknown data-story-confidence="unknown" className="text-meta text-ink-3">{t("task-story.history_unknown")}</p></>;
  const story = taskStory({ todo, journey: state.journey, now: Date.now() });
  const candidates = selection ? state.journey?.events ?? [] : story.history;
  const history = selection ? candidates.filter((event) => backsNode(event, selection.evidence_ids)) : candidates;
  return <>
    {refreshError}
    {history.length > 0 && storyPlacement.showHistoryEvents
      ? <EventList events={history} todoId={todo.id} placementId={TASK_STORY_HISTORY_EVENTS} />
      : history.length > 0 ? null : <p data-task-story-filtered={selection ? "" : undefined} className="text-meta text-ink-3">{t("task-story.no_material_history")}</p>}
    {story.historyLimits.length > 0 && <p data-task-story-history-limits className="mt-2 text-label text-ink-3">{t("task-story.history_limited")} · {story.historyLimits.map((limit) => t(["reopens_latest_only", "reviews_bounded", "field_edits_unavailable", "run_outcomes_from_current_links", "run_activity_from_current_sessions", "topology_current_only"].includes(limit) ? `task-story.history_limit_${limit}` : "task-story.history_limit_unknown")).join(" · ")}</p>}
  </>;
}

function TaskStoryJourneyView({ todo, state, retry, selectedNodeId }: { todo: Todo; state: JourneyState; retry: () => void; placementId?: WebUIPlacementEntryID; selectedNodeId?: TaskStoryDiagramSlot | null }) {
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(ONE_PANE);
  const storyPlacement = projectTaskStory(publicPlacements, narrow ? "compact" : "regular");
  const showDiagram = projectTasksDetailToolbar(publicPlacements, narrow ? "compact" : "regular").showStoryDiagram;
  const selection = showDiagram && selectedNodeId && state.status === "ready"
    ? resolveTaskStoryDiagramSelection(deriveTaskStoryDiagram(taskStoryDiagramStory(todo, state.journey), { narrow }), selectedNodeId)
    : null;
  if (!storyPlacement.showJourneyBody) return null;
  return <section data-task-story-history data-testid="task-story-history" className="min-w-0 rounded-control bg-surface p-3 shadow-hairline">
    <h3 className="mb-1 text-meta font-semibold text-ink-2">{t("task-story.history")}</h3>
    <JourneyBody todo={todo} state={state} retry={retry} selection={selection} placementId={TASK_STORY_JOURNEY_BODY} />
  </section>;
}

/** Material Journey history only; conversation rounds and raw tool logs stay in their existing surfaces. */
export function TaskStoryJourney({ todo }: { todo: Todo }) {
  const shared = useContext(TaskStoryJourneyContext);
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(ONE_PANE);
  const storyPlacement = projectTaskStory(publicPlacements, narrow ? "compact" : "regular");
  if (shared?.key !== journeyKey(todo)) return null;
  return storyPlacement.showSharedJourney
    ? <TaskStoryJourneyView todo={todo} state={shared.state} retry={shared.retry} selectedNodeId={shared.selectedNodeId} placementId={TASK_STORY_SHARED_JOURNEY} />
    : null;
}

/** Full side-panel Story. Existing actionable decision and origin components are slots, not duplicated here. */
export function TaskStoryScene({ todo, glance, current, description, decision, criteria, origin, children }: {
  todo: Todo;
  glance: TaskGlance;
  current?: ReactNode;
  description?: ReactNode;
  decision?: ReactNode;
  criteria?: ReactNode;
  origin?: ReactNode;
  children?: ReactNode;
}) {
  const now = useNow(60_000);
  const { state, retry, stale } = useJourney(todo);
  const journey = state.status === "ready" ? state.journey : undefined;
  const story = useMemo(() => taskStory({ todo, glance, journey, now }), [todo, glance, journey, now]);
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(ONE_PANE);
  const storyPlacement = projectTaskStory(publicPlacements, narrow ? "compact" : "regular");
  const showOrigin = Boolean(story.origin && storyPlacement.showOriginEvent);
  const showPriorDecisions = story.priorDecisions.length > 0 && storyPlacement.showPriorDecisions;
  const hasOrigin = Boolean(origin || showOrigin || showPriorDecisions);
  return <div data-task-story-scene className="min-w-0 space-y-3">
    <section className="min-w-0 space-y-2">
      {current}
      <TaskStoryCurrentMeta story={story} showStatus={!current} stale={stale} />
      {storyPlacement.showSceneChange &&
        <TaskStoryLatestChange story={story} todo={todo} now={now} compact={false} placementId={TASK_STORY_SCENE_CHANGE} />}
      {description}
    </section>
    {decision}
    {criteria}
    {hasOrigin && <DisclosureSection testId="task-story-origin" lazy headerClassName={FOLD}
      header={showPriorDecisions ? t("task-story.origin_decisions", { count: story.priorDecisions.length }) : t("task-story.origin")} bodyClassName="space-y-2 pb-2 pl-5">
      {origin}
      {showOrigin && story.origin &&
        <EventList events={[story.origin]} todoId={todo.id} placementId={TASK_STORY_ORIGIN_EVENT} />}
      {showPriorDecisions &&
        <EventList events={story.priorDecisions} todoId={todo.id} placementId={TASK_STORY_PRIOR_DECISIONS} />}
    </DisclosureSection>}
    {storyPlacement.showSceneJourney && <section data-task-story-history data-testid="task-story-history" className="min-w-0">
      <h3 className="mb-1 text-meta font-semibold text-ink-2">{t("task-story.history")}</h3>
      <JourneyBody todo={todo} state={state} retry={retry} placementId={TASK_STORY_SCENE_JOURNEY} />
    </section>}
    {children}
  </div>;
}
