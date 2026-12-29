import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { t } from "../i18n";
const startingLabel = () => t("sidebar.subtask_starting");
const statusLabel = () => t("sidebar-row-hover.status");
const sourceLabel = () => t("sidebar-row-hover.source");
import { agentId, agentName } from "../lib/agent-kind";
import { awaitsReply, justFinished, replyAsk, sessionSource, sourceName } from "../lib/agent-groups";
import { agentRoute, botLine, botStateName, type BotState } from "../lib/agent-bot";
import { providerLabel, type AgentSession } from "../lib/agents";
import { fetchMessages, mergeMessages, personalAgentDraftKey } from "../lib/agent-more";
import { sessionHarnessLabel } from "../lib/agent-chatlist-filter";
import { sessionKey } from "../lib/child-sessions";
import { conversationDirections, DIRECTION_STATE_TONE, directionStateName, hasConversationHomes, hasDirectionChildren, taskAgents, useDirectionTree } from "../lib/direction-tree";
import { computeConversationSubtaskStatuses, type ConversationSubtaskStatus } from "../lib/conversation-subtask-status";
import { storedPageDraft } from "../lib/drafts";
import { useFeed } from "../lib/feed";
import { backgroundWaiting, sessionCan, sessionPreview, sourceSubtitle, stateOf } from "../lib/format";
import { executionMachineId, machineWithHub } from "../lib/mesh";
import { plainMarkdown } from "../lib/plain-markdown";
import { launcherTitle, useProviderNames } from "../lib/provider-names";
import { exactTime, relativeTime } from "../lib/relative-time";
import { draftLine, rowLine } from "../lib/row-line";
import { modelLabel } from "../lib/session-models";
import { stateName } from "../lib/state-labels";
import { useSidebarConversationTreeEnabled } from "../lib/sidebar-conversation-tree";
import { taskSessionLookup, useStore } from "../lib/store";
import { rowCards } from "../lib/supervisor-held";
import type { Session } from "../lib/types";
import { answeredLookup } from "./assistant/answered-lookup";
import { useSettledTreeAgents } from "./use-conversation-subtask-status";
import { usePublicUIPlacements } from "../lib/ui-placements-client";
import { NARROW, useMedia } from "../lib/viewport";
import { NAV_RAIL_METRICS } from "../ui/nav-rail-metrics";
import { cx } from "../ui/atoms";
import { StatusMark } from "../ui/StatusMark";
import type { RowHover, RowHoverDetail } from "./SidebarRowHover";
import { spaceLabel } from "../lib/space-name";
import {
  NAV_HOVER_ACTIVITY,
  NAV_HOVER_BRANCH,
  NAV_HOVER_CHIPS,
  NAV_HOVER_MACHINE,
  NAV_HOVER_PREVIEW,
  NAV_HOVER_SOURCE,
  NAV_HOVER_TODO,
  NAV_HOVER_WORKSPACE,
  projectSidebarHoverCard,
  type ProjectedSidebarHoverCard,
} from "./sidebar-hover-card-placements";

import { HoverCardChipVisual as Chip, HoverCardDetailVisual as Detail, HOVER_CARD_SURFACE_CLASS } from "./SidebarLazyAtoms";

function Activity({ at, placementId }: { at?: string; placementId?: string }) {
  const exact = exactTime(at).slice(0, -3);
  if (!exact) return null;
  return <Detail label={t("sidebar-row-hover.active")} icon="clock" placementId={placementId}>
    <time dateTime={at} className="tabular-nums">{relativeTime(at, Date.now(), true)} <span className="text-ink-3">· <span className="whitespace-nowrap">{exact}</span></span></time>
  </Detail>;
}

function CardContent({ title, titleDetail, preview, chips, progress, details }: { title: string; titleDetail?: string; preview?: string; chips?: ReactNode; progress?: ReactNode; details?: readonly ReactNode[] }) {
  return <>
    <p data-ui-protected="true" className="wrap-anywhere text-sm font-semibold leading-snug text-ink">{title}</p>
    {titleDetail && <p className="mt-1 wrap-anywhere text-submeta text-ink-3">{titleDetail}</p>}
    {preview && <p data-sidebar-hover-preview data-ui-placement={NAV_HOVER_PREVIEW} className="mt-2 line-clamp-3 wrap-anywhere text-meta leading-snug text-ink-2">{preview}</p>}
    {chips && <div data-sidebar-hover-chips data-ui-placement={NAV_HOVER_CHIPS} className="mt-3 flex flex-wrap gap-1.5 text-submeta">{chips}</div>}
    {progress}
    {details && details.length > 0 && (
      <dl className="mt-3 flex flex-col gap-1.5 border-t border-line pt-3 text-submeta leading-snug">{details}</dl>
    )}
  </>;
}

const PROGRESS_STATES = ["needs_you", "working", "starting", "review"] as const;
type ProgressState = (typeof PROGRESS_STATES)[number];

function progressState(states: string[]): ProgressState | undefined {
  return PROGRESS_STATES.find((state) => states.includes(state));
}

function progressStateLabel(state: ProgressState): string {
  return state === "starting" ? startingLabel() : directionStateName(state);
}

function progressStateTone(state: ProgressState): string {
  return state === "starting" ? "text-orange" : DIRECTION_STATE_TONE[state];
}

function ProgressStateMark({ state }: { state: ProgressState }) {
  if (state === "needs_you") return <StatusMark state="needs_you" size="sm" label={false} />;
  if (state === "working") return <StatusMark state="working" size="sm" label={false} />;
  if (state === "starting") return <StatusMark state="working" starting size="sm" label={false} />;
  return null;
}

function ConversationProgress({ id, initialSubtask }: { id: string; initialSubtask?: ConversationSubtaskStatus }) {
  const tree = useDirectionTree();
  const enabled = useSidebarConversationTreeEnabled();
  const direction = tree?.directions.find((d) => d.id === id);
  const pinned = direction && !direction.secretary;
  const node = pinned ? direction : enabled && hasConversationHomes(tree)
    ? direction ?? conversationDirections(tree).find((d) => d.id === id)
    : undefined;
  const todos = useStore((s) => s.todos);
  const sessionsMap = useStore((s) => s.sessions);
  const sessionSummaries = useStore((s) => s.sessionSummaries);
  const agentSummaries = useStore((s) => s.agentSummaries);
  const taskRows = useStore((s) => s.taskRows);
  const interactions = useStore((s) => s.interactions);
  const answered = useStore((s) => s.answered);
  const mainId = useStore((s) => s.assistant?.main);
  const backgroundSupervisor = useStore((s) => s.assistant?.background_supervisor);
  const plans = useFeed((s) => s.plans);
  const trays = useFeed((s) => s.trays);
  const deferred = useFeed((s) => s.later);

  const settledTreeAgents = useSettledTreeAgents();
  const liveSubtask = useMemo(() => {
    if (!initialSubtask && !node && !todos.length) return undefined;
    if (!todos.length && !node) return initialSubtask;
    const lookup = answeredLookup(
      taskSessionLookup({ sessions: sessionsMap, sessionSummaries, agentSummaries, taskRows }),
      interactions,
      answered,
    );
    return computeConversationSubtaskStatuses({
      directionTree: tree,
      conversationNodes: enabled && hasConversationHomes(tree) ? conversationDirections(tree) : [],
      todos,
      interactions,
      plans,
      trays,
      deferred,
      lookup,
      settledTreeAgents,
      knownConversationIds: new Set([id]),
      mainId,
      backgroundSupervisor,
    }).get(id);
  }, [initialSubtask, node, todos, sessionsMap, sessionSummaries, agentSummaries, taskRows, interactions, answered, tree, enabled, plans, trays, deferred, settledTreeAgents, id, mainId, backgroundSupervisor]);
  const subtask = liveSubtask ?? (node ? undefined : initialSubtask);
  const hasNode = hasDirectionChildren(node);
  const hasSubtask = Boolean(subtask && (subtask.activeCount > 0 || subtask.items.length > 0 || subtask.phase !== "idle"));
  if (!hasNode && !hasSubtask) return null;

  const tasks = node?.tasks ?? [];
  const sessions = node?.sessions ?? [];
  const agentKey = (a: { machine_id: string; session_id: string }) => sessionKey(a.machine_id, a.session_id);
  const taskSessions = new Set(tasks.flatMap(taskAgents).map(agentKey));
  const standalone = sessions.filter((session) => !taskSessions.has(agentKey(session)));
  const agentCount = new Set([...taskSessions, ...standalone.map(agentKey)]).size;
  const phaseSummary = subtask && subtask.phase !== "idle"
    ? subtask.phase === "needs_you"
      ? t("sidebar.leader_needs_you", { count: subtask.needsYou })
      : subtask.phase === "starting"
        ? `${startingLabel()}${subtask.activeCount > 0 ? ` · ${subtask.activeCount}` : ""}`
        : `${stateName("working")}${subtask.activeCount > 0 ? ` · ${subtask.activeCount}` : ""}`
    : "";
  const treeSummary = [
    tasks.length ? t("sidebar-row-hover.task_count", { count: tasks.length }) : "",
    agentCount ? t("sidebar.agent_count", { count: agentCount }) : "",
  ].filter(Boolean).join(" · ");
  const summary = treeSummary || phaseSummary;

  const subtaskPhaseByKey = new Map(
    (subtask?.items ?? []).map((item) => [item.key, item.phase === "running" ? "working" as const : item.phase]),
  );
  const items: Array<{ key: string; title: string; state?: ProgressState }> = [];
  const seenKeys = new Set<string>();
  for (const task of tasks) {
    const key = `task:${task.id}`;
    seenKeys.add(key);
    const classified = subtaskPhaseByKey.get(key);
    const state = classified ?? progressState([task.state, ...taskAgents(task).map((a) => a.state)]);
    items.push({ key, title: task.title, state });
  }
  for (const session of standalone) {
    const ref = agentKey(session);
    const key = `session:${ref}`;
    seenKeys.add(key);
    const classified = subtaskPhaseByKey.get(key);
    items.push({ key, title: session.title, state: classified ?? progressState([session.state]) });
  }
  for (const item of subtask?.items ?? []) {
    if (seenKeys.has(item.key)) continue;
    seenKeys.add(item.key);
    items.push({
      key: item.key,
      title: item.title,
      state: item.phase === "running" ? "working" : item.phase,
    });
  }

  const activeItems = (["needs_you", "working", "starting"] as const).flatMap((state) =>
    items.filter((item) => item.state === state).map((item) => ({ ...item, state })),
  );
  const reviewItems = items.filter((item) => item.state === "review").map((item) => ({ ...item, state: "review" as const }));
  const pool = activeItems.length >= 2 ? activeItems : [...activeItems, ...reviewItems];
  const shown = pool.slice(0, activeItems.length >= 2 ? 4 : 2);
  const hiddenCount = pool.length - shown.length;
  const label = t("sidebar-row-hover.background_work");
  return <section aria-label={label} data-sidebar-hover-progress className="mt-3 border-t border-line pt-3 text-submeta leading-snug">
    <div className="flex items-baseline justify-between gap-2">
      <span className="font-semibold text-ink-2">{label}</span>
      <span className="text-right text-ink-3 tabular-nums">{summary}</span>
    </div>
    {shown.length > 0 && <ul className="mt-1.5 flex flex-col gap-1">
      {shown.map(({ key, title, state }) => <li key={key} className="flex min-w-0 items-center justify-between gap-2">
        <span className="flex min-w-0 items-center gap-1.5">
          <ProgressStateMark state={state} />
          <span className="min-w-0 truncate text-ink-2">{title || t("lib-format.untitled_session")}</span>
        </span>
        <span className={`shrink-0 ${progressStateTone(state)}`}>{progressStateLabel(state)}</span>
      </li>)}
    </ul>}
    {hiddenCount > 0 && (
      <p data-sidebar-hover-progress-more className="mt-1 text-submeta text-ink-3 tabular-nums">
        {t("sidebar-row-hover.more_items", { count: hiddenCount })}
      </p>
    )}
  </section>;
}

function Launcher({ session, launcher, tool }: { session: Session; launcher: string; tool: string }) {
  const names = useProviderNames(session.manager);
  const title = launcherTitle(launcher, names);
  if (tool && title === launcher && agentId(launcher) === agentId(session.agent)) return tool;
  const label = title === launcher ? agentName(launcher) : title;
  return <>{tool && tool.toLowerCase() !== label.toLowerCase() ? `${tool} · ${label}` : label}</>;
}

function SessionDetails({ detail, row, placement }: { detail: Extract<RowHoverDetail, { session: Session }>; row: HTMLElement; placement: ProjectedSidebarHoverCard }) {
  const { session: s } = detail;
  const { machine, ix, awaiting, finished } = useStore((store) => {
    const runningMachineId = executionMachineId(s);
    const machine = runningMachineId ? machineWithHub(runningMachineId, store.machines) : "";
    const { ix: rowAsk } = rowCards(store.interactions, s.machine_id, s.session_id);
    const ix = detail.directionId && (rowAsk?.session_id !== s.session_id || rowAsk?.machine_id !== s.machine_id || rowAsk.mirror_of) ? undefined : rowAsk;
    return { machine, ix, awaiting: awaitsReply(s, store.mutes), finished: justFinished(s, store.mutes) };
  });
  const state = s.view ? stateOf(s) : ix ? "needs_you" : !detail.directionId && detail.working ? "working" : stateOf(s);
  const waiting = backgroundWaiting(s);
  const status = state === "idle" && awaiting ? "awaits_reply" : state === "idle" && finished ? "just_finished" : state === "working" && waiting ? "bg_waiting" : state;
  const draft = detail.draft ?? draftLine({ text: storedPageDraft(`${s.machine_id}/${s.session_id}`), quoted: false });
  const line = draft ?? (s.view ? rowLine(s, ix) : ix && rowLine({ ...s, state: "needs_you" }, ix));
  const question = state === "needs_you" || awaiting ? replyAsk(s) : "";
  const preview = line ? `${line.lead ?? ""}${line.text}` : plainMarkdown(question || sessionPreview(s));
  const tool = s.agent || s.agent_label || s.agent_name || s.source_kind?.startsWith("codex_") ? sessionHarnessLabel(s) : "";
  const launcher = (s.launcher || s.model_pick?.launcher)?.trim();
  const model = (s.model || s.model_pick?.model)?.trim();
  const source = sessionSource(s);
  // The origin mark already knows whether the extension's icon and name are ready.
  const origin = row.querySelector("[data-origin-mark]")?.getAttribute("aria-label");
  const sourceDetail = s.source_kind && !sessionCan(s, "send") ? sourceSubtitle(s) : origin || (source && sourceName(source));
  const workspace = s.workspace_cwd || s.cwd || s.worktree || spaceLabel(s);
  const chips = <>
    <span className="flex items-center gap-1.5 rounded-full bg-hover px-2 py-0.5 text-ink-2">
      <span className="sr-only">{statusLabel()}</span>
      <StatusMark state={state} size="sm" label={false} awaiting={awaiting} finished={finished} waiting={waiting} />{stateName(status)}
    </span>
    <Chip label={t("sidebar-row-hover.tool")} icon="tool">{launcher ? <Launcher session={s} launcher={launcher} tool={tool} /> : tool}</Chip>
    <Chip label={t("sidebar-row-hover.model")} icon="sparkles">{model && modelLabel(model)}</Chip>
  </>;
  // where it runs, on one line: the tab, then where it came from
  const where = [detail.tab, sourceDetail].filter(Boolean).join(" · ");
  const hasActivity = Boolean(exactTime(s.updated_at).slice(0, -3));
  const details: ReactNode[] = [];
  for (const id of placement.detailOrder) {
    if (id === NAV_HOVER_ACTIVITY && hasActivity) {
      details.push(<Activity key={id} at={s.updated_at} placementId={id} />);
    } else if (id === NAV_HOVER_MACHINE && machine) {
      details.push(<Detail key={id} label={t("sidebar-row-hover.computer")} icon="machine" placementId={id}>{machine}</Detail>);
    } else if (id === NAV_HOVER_WORKSPACE && workspace) {
      details.push(<Detail key={id} label={t("sidebar-row-hover.workspace")} icon="folder" placementId={id}>{workspace}</Detail>);
    } else if (id === NAV_HOVER_BRANCH && s.branch) {
      details.push(<Detail key={id} label={t("sidebar-row-hover.branch")} icon="branch" placementId={id}>{s.branch}</Detail>);
    } else if (id === NAV_HOVER_SOURCE && where) {
      details.push(<Detail key={id} label={`${t("sidebar-row-hover.tab")} · ${sourceLabel()}`} icon="terminal" placementId={id}>{where}</Detail>);
    } else if (id === NAV_HOVER_TODO && s.todo?.title) {
      details.push(<Detail key={id} label={t("sidebar-row-hover.todo")} icon="todo" placementId={id}>{s.todo.title}</Detail>);
    }
  }
  const progressId = detail.directionId ?? (detail.subtask ? s.session_id : undefined);
  return (
    <CardContent
      title={detail.title}
      titleDetail={detail.titleDetail}
      preview={placement.showPreview ? preview : undefined}
      chips={placement.showChips ? chips : undefined}
      progress={progressId && <ConversationProgress id={progressId} initialSubtask={detail.subtask} />}
      details={details}
    />
  );
}

const BOT_MARK = { needs_you: "needs_you", working: "working", paused: "idle", unavailable: "offline", idle: "idle" } as const satisfies Record<BotState, string>;

function PersonalDetails({ title, agent, placement }: { title: string; agent: AgentSession; placement: ProjectedSidebarHoverCard }) {
  const bot = agent.bot;
  const to = agentRoute(agent);
  const draft = draftLine({ text: storedPageDraft(to.name === "session" ? `${to.mid}/${to.sid}` : personalAgentDraftKey(agent.id)), quoted: false });
  // a bot's row came with its newest words (#41197); any other agent's are read when its card opens
  const known = Boolean(draft || bot);
  const [latest, setLatest] = useState("");
  useEffect(() => {
    if (known) return;
    const controller = new AbortController();
    void fetchMessages(agent.id, undefined, 5, controller.signal).then(({ messages }) => {
      if (controller.signal.aborted) return;
      const preview = mergeMessages([], messages).reverse()
        .map((m) => plainMarkdown(m.blocks.filter((b) => b.type === "text").map((b) => b.text).join(" ")))
        .find(Boolean);
      setLatest(preview ?? "");
    }).catch(() => {});
    return () => controller.abort();
  }, [agent.id, known]);
  const at = new Date(agent.rankTimeMs);
  const atIso = agent.rankTimeMs > 0 && Number.isFinite(at.getTime()) ? at.toISOString() : undefined;
  const hasActivity = Boolean(atIso && exactTime(atIso).slice(0, -3));
  const { state } = botLine(agent);
  const said = bot ? (state === "needs_you" && bot.ask) || agent.previewText : latest;
  const chips = bot ? <>
    <span className="flex items-center gap-1.5 rounded-full bg-hover px-2 py-0.5 text-ink-2">
      <span className="sr-only">{statusLabel()}</span>
      <StatusMark state={BOT_MARK[state]} size="sm" label={false} />{botStateName(state)}
    </span>
    <Chip label={t("sidebar-row-hover.tool")} icon="tool">{bot.agent !== undefined && agentName(bot.agent, bot.agentLabel)}</Chip>
  </> : <>
    <Chip label={statusLabel()}>{stateName(agent.unreadCount > 0 ? "unread" : "idle")}</Chip>
    <Chip label={sourceLabel()} icon="link">{providerLabel(agent.provider)}</Chip>
  </>;
  const details = placement.detailOrder.flatMap((id) => {
    if (id === NAV_HOVER_ACTIVITY && hasActivity) return [<Activity key={id} at={atIso} placementId={id} />];
    if (id === NAV_HOVER_MACHINE && bot?.machineName) return [<Detail key={id} label={t("sidebar-row-hover.computer")} icon="machine" placementId={id}>{bot.machineName}</Detail>];
    return [];
  });
  return (
    <CardContent
      title={title}
      titleDetail={bot?.purpose}
      preview={placement.showPreview ? (draft ? draft.lead + draft.text : said) : undefined}
      chips={placement.showChips ? chips : undefined}
      details={details}
    />
  );
}

const { previewGap: gap, previewWidth } = NAV_RAIL_METRICS;

export default function SidebarRowHoverCard({ hover: { row, sidebar, detail }, onClose }: { hover: RowHover; onClose: () => void }) {
  const id = useId();
  const panel = useRef<HTMLDivElement>(null);
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const placement = useMemo(
    () => projectSidebarHoverCard(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  useLayoutEffect(() => {
    const card = panel.current!;
    const place = () => {
      const anchor = row.getBoundingClientRect();
      if (!row.isConnected || !anchor.height || row.closest("[inert]")) return onClose();
      const screenW = document.documentElement.clientWidth || window.innerWidth;
      const screenH = document.documentElement.clientHeight || window.innerHeight;
      const right = sidebar.getBoundingClientRect().right;
      const room = screenW - right - gap * 2;
      const width = Math.min(previewWidth, room >= previewWidth / 2 ? room : screenW - gap * 2);
      card.style.width = `${width}px`;
      card.style.maxHeight = `${screenH - gap * 2}px`;
      card.style.left = `${Math.max(gap, Math.min(right + gap, screenW - width - gap))}px`;
      card.style.top = `${Math.max(gap, Math.min(anchor.top, screenH - card.offsetHeight - gap))}px`;
    };
    place();
    const previous = row.getAttribute("aria-describedby");
    const description = previous ? `${previous} ${id}` : id;
    row.setAttribute("aria-describedby", description);
    const resize = new ResizeObserver(place);
    resize.observe(card);
    resize.observe(row);
    resize.observe(sidebar);
    return () => {
      resize.disconnect();
      if (row.getAttribute("aria-describedby") !== description) return;
      if (previous) row.setAttribute("aria-describedby", previous);
      else row.removeAttribute("aria-describedby");
    };
  }, [id, row, sidebar, onClose]);

  return createPortal(
    <div ref={panel} id={id} role="tooltip" data-sidebar-row-hover-card className={cx("pointer-events-none fixed z-40", HOVER_CARD_SURFACE_CLASS)}>
      {"session" in detail ? <SessionDetails detail={detail} row={row} placement={placement} /> : <PersonalDetails title={detail.title} agent={detail.agent} placement={placement} />}
    </div>,
    document.body,
  );
}
