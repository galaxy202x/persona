// Purified Local Sessions ("本机会话") tab for Sidebar AgentsBlock, lazy-loaded off the cold first screen so
// the default "派发任务" tab pays zero bundle cost for machine/space/repo trees, filters, and menus (#2045).
import { lazy, memo, Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { isOmittedBotHome, omitListedBotHomes } from "../../lib/agent-bot";
import { AGENT_ARCHIVES_FEATURE } from "../../lib/agent-archives";
import { AgentSelectionScope } from "./AgentSelectionScope";
import { applyDimensionFilters, buildAgentFacets, DEFAULT_DIMENSION_FILTERS, hasActiveDimensionFilters, type AgentDimensionFilters, type AgentFacetCounts } from "../../lib/agent-chatlist-filter";
import { setChatList, useChatList } from "../../lib/agent-chat-list";
import { AGENT_FILTERS, applyFilter, arrangeSpaces, extendKept, filterCounts, isAgentIntroduced, quietUnread, isBotmux, isSpaceMuted, matchesFilter, matchingKeys, removeKept, shownFilters, unreadOf, withoutBotmux, type AgentFilter, type FilterCounts } from "../../lib/agent-filter";
import { AGENT_GROUPINGS, buildAgentGroups, buildSpaces, heldPlace, HIGHLIGHTS_GROUPING, isAtsTaskSession, isHeldSeen, isQuiet, needsSeenOf, sessionHost, splitAgentSessions, type AgentGroup, type AgentGrouping, type OrdinaryAgentGrouping, type Space } from "../../lib/agent-groups";
import { pagedFilterOf, setAgentListFilters, useAgentListFilters } from "../../lib/agent-list-filters";
import { priorityOrder, priorityTrees, useActivityDates, useActivityRanks, useStabilizedActivityOrder } from "../../lib/agent-sort";
import { smartAgentOrder, smartPriorityTrees, useSmartFocusRevision } from "../../lib/smart-agent-sort";
import { chooseAgentRowStyle, chooseAgentSort, useAgentRowStyle, useAgentsDisplay, useAgentSort, useBotmuxHidden, useHideAgentIntroducedUnread, useSelectiveOnlyUnread, type AgentRowStyle, type AgentsDisplay, type AgentSort } from "../../lib/agents-display";
import { keepAgentsSnapshot, useAgentsSnapshot, type AgentsSnapshot } from "../../lib/agents-snapshot";
import { SPACE_CLOSE_FEATURE } from "../../lib/close-space-request";
import { parseSessionRowKey, sessionRowKey } from "../../lib/child-sessions";
import { markHighlightsUnsupported, useHighlightsEnabled, useShownGrouping } from "../../lib/agents-grouping";
import { scoped, useScope, useScoped, useScopedTodos } from "../../lib/current-assistant";
import { engineName } from "../../lib/engine-names";
import { backgroundWaiting, baseName, stateOf, tabLabel } from "../../lib/format";
import type { FoldedCounts } from "../../lib/folded-counts";
import { buildMachineTree, machineSessionOrder, machineSessionPresentation } from "../../lib/herdr-tree";
import { followHinted } from "../../lib/hinted-read";
import { isInFlightLaunch } from "../../lib/launch-handoff";
import { runningNow, useActiveAgentsView } from "../../lib/looks";
import { machineWithHub } from "../../lib/mesh";
import { launchDisplayEngine } from "../../lib/new-agent-open";
import type { MenuNode } from "../../lib/node-actions";
import { agentKey, isSpacePinned, pinnedSessions } from "../../lib/pins";
import { firstAndCurrent } from "../../lib/persona-nav";
import { navigate } from "../../lib/router";
import { RUNTIME_AGENTS_PATH, runtimeActiveAt, runtimeAgents, runtimeIdentity, runtimeNeedsYou, runtimeOrder, runtimeParentIdentity, runtimePlace, runtimeRemoval, supportsPagedAgents } from "../../lib/runtime-list";
import { heldCounts } from "../../lib/seen-outbox";
import { heldOrderFor, holdNotedSeen, noteShownUnseen, releaseAllSeen, releaseSeen, useSeenVisit } from "../../lib/seen-rows";
import { isMuted } from "../../lib/session-actions";
import { heldGroupForSession, JUST_FINISHED_KEY, SESSIONS_AGENT_INTRODUCED_FEATURE, SESSIONS_CATALOG_FEATURE, SESSIONS_JUST_FINISHED_FEATURE, SESSIONS_QUICK_FILTERS_FEATURE, SESSIONS_TODO_FEATURE, type GroupDimension, type TodoNames } from "../../lib/session-groups";
import { filterQuery, SESSIONS_LIST_FEATURE, type ListCounts, type ListFilters } from "../../lib/session-list";
import { boundedCounts, retryFullAgentSessions, useAgentSessions, useFullAgentSessions } from "../../lib/sessions";
import { AGENTS_FOLD, chooseAgentGrouping, leaveHighlights, pagedAgentList } from "../../lib/sidebar-api";
import { isSidebarAgent } from "../../lib/sidebar-agent";
import { useSidebarEngaged } from "../../lib/sidebar-engaged";
import { selectSidebarMachines } from "../../lib/sidebar-machines";
import { useSidebarTerminals } from "../../lib/sidebar-terminals";
import { SESSIONS_SIDE_FOLD_FEATURE } from "../../lib/side-fold";
import { useSpaceOrder } from "../../lib/space-order";
import { markAllSeenLabel } from "../../lib/state-labels";
import { getSession, getState, refresh, refreshTodos, useStore } from "../../lib/store";
import { resolveAgentsLocateMiss, useSidebarLocateContext } from "../../lib/sidebar-locate";
import { heldAsWorking, rowCards } from "../../lib/supervisor-held";
import { usePanes } from "../../lib/terminal-panes";
import { buildTerminalTree, filterTerminalTree, shellsOnly, type TermSpace } from "../../lib/terminals";
import { openTodoFromTag, sortTodos, TODO_STATUS_INFO, TODO_TONE_CLASS, type TodoStatus } from "../../lib/todos";
import type { Machine, Session } from "../../lib/types";
import { heldSidesOf, useHeldVersion } from "../../lib/use-child-sessions";
import { FoldScope, useFolded } from "../../lib/use-folded";
import { useWorkspaceCatalog } from "../../lib/workspace-catalog";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { PHONE, useMedia } from "../../lib/viewport";
import { cx, Menu, useMenu, useNow, type MenuItem } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { ListError, ListLoading } from "../../ui/ListError";
import type { MenuAt } from "../../ui/menu-model";
import { StateTally, StatusMark } from "../../ui/StatusMark";
import { AgentRowMenu, MarkSeenDialog as MarkSeenDialogContent, NodeMenu, SpaceMenu } from "../AgentMenus";
import { DeleteSessionDialog, RenameDialog, RenameSpaceDialog, SnoozeSessionDialog } from "../chat/SessionDialogs";
import { collectSnoozedSessions, isSessionSnoozed } from "../../lib/session-snooze";
import { SnoozedAgentsSection } from "./SnoozedAgentsSection";
import { lazyDialog } from "../LazyOverlay";
import type { LinkTargetSpace } from "../LinkTodoDialog";
import { reloadPage } from "../PageBoundary";
import { HerdrNotices } from "./HerdrNotices";
import { type GoFn, GroupCount, holdsRow, type NodeMenuFn, type RegFn, rowKey, type RowMenuFn, Section, SidebarGroup, TITLE_ICON_TOUCH, TITLE_ROW_TOUCH, useGroupFoldItem } from "../SidebarParts";
import { useSidebarRows } from "../sidebar-rows-surface";
import { SnapshotMenu, SnapshotNote } from "../SidebarSnapshot";
import { AtsSidebarSessions, groupFill, LooseSection, MachineSection, RepoMachineSection, SessionTally, ShellSpaceSection, SpaceSection, type SpaceMenuFn, type WorkspaceTreeActions } from "../SidebarTree";
import { WindowedRows } from "../WindowedRows";
import { useAgentReposModule, useHighlightsModule } from "./agent-chunk-loaders";
import { AgentChatListRow, AgentFilterChips } from "./AgentChatListControls";
import { activeFilterCount, agentFilterItem, agentFilterLit, AgentFilterMenuHost, type AgentFilterMenuControl, useAgentFilterMenu } from "./AgentFilterEntry";
import { AgentsAdd } from "./AgentsAdd";
import { useHasOmittedBotHomes, useSidebarBotHomes } from "./bot-homes";
import type { HeldSeenGroups } from "./GroupedSessions";
import { PagedSessionList, type PagedQuickFilters } from "./PagedSessionList";
import { useSidewaysRow } from "../../ui/use-sideways-row";
import { projectAgentsDirectory } from "./agents-directory-placements";
import {
  DEFAULT_SIDEBAR_AGENTS,
  NAV_SIDEBAR_AGENTS_ADD,
  NAV_SIDEBAR_AGENTS_MARK_ALL_SEEN,
  NAV_SIDEBAR_AGENTS_SNOOZED,
  NAV_SIDEBAR_AGENTS_COUNTS,
  NAV_SIDEBAR_AGENTS_DISPLAY,
  NAV_SIDEBAR_AGENTS_PINNED_CHIP,
  projectSidebarAgents,
  type ProjectedSidebarAgents,
} from "../sidebar-placements";

export interface LocalOnlyOptions {
  includeDispatched: boolean;
  onToggleIncludeDispatched: () => void;
  dispatchedKeys: ReadonlySet<string>;
}

// Default to active/running sessions on every fresh load rather than "all" (and remember within the page session).
let sessionAgentFilter: AgentFilter = "working";

export interface LocalAgentsTabProps {
  workspaceActions?: WorkspaceTreeActions;
  reg: RegFn;
  hover: (k: string | null) => void;
  activeKey: string;
  go: GoFn;
  onNewAgent: () => void;
  onNavigate?: () => void;
  add?: boolean;
  foldable?: boolean;
  localOnly: LocalOnlyOptions;
  hubUnreachable: boolean;
  agentsPlacement?: ProjectedSidebarAgents;
}

type AgentsDisplayProps = { dimFilters: AgentDimensionFilters; chatList: boolean; displayValue: AgentsDisplay | null };
type InternalBlockProps = LocalAgentsTabProps & { chooseGrouping: (g: AgentGrouping) => void };

const LinkTodoDialog = memo(lazyDialog(() => import("../LinkTodoDialog").then((m) => m.LinkTodoDialog)));
const PinnedQuickChip = lazy(() => import("./PinnedQuickChip"));
const ClearSeenButton = lazy(() => import("./ClearSeenButton"));
const MarkSeenDialog = memo(MarkSeenDialogContent);

const TITLE_COUNT = "text-submeta tabular-nums leading-none";
const PIN_BUTTON = cx("touch-hit relative z-10 flex shrink-0 items-center justify-center gap-0.5 rounded-chip hover:bg-hover hover:text-ink-2", TITLE_ICON_TOUCH);
const GROUPING_TEXT_BTN = "touch-hit relative z-10 flex h-6 shrink-0 items-center gap-0.5 whitespace-nowrap rounded-chip px-1 text-submeta font-medium text-ink-3 transition-colors hover:bg-hover hover:text-ink-2";

/** `sessions`: the block's visible session list (complete once loaded, filtered preview rows while loading) so the
 *  chip's count, attention dot and menu match what the list can show (#39431). */
function PinnedAgentsButton({ onNavigate, placementId, sessions }: { onNavigate?: () => void; placementId?: string; sessions?: Session[] }) {
  const hasPinned = useStore((s) => (s.pins?.sessions.length ?? 0) > 0);
  return hasPinned ? <Suspense fallback={null}><PinnedQuickChip onNavigate={onNavigate} sessions={sessions} className={PIN_BUTTON} countClassName={TITLE_COUNT} placementId={placementId} /></Suspense> : null;
}

function useReleaseSeenOnScope(machineKey: string, assistantId: string, onChange: (machineChanged: boolean) => void) {
  const prev = useRef({ machine: machineKey, assistant: assistantId });
  const cb = useRef(onChange);
  cb.current = onChange;
  useEffect(() => {
    const machineChanged = prev.current.machine !== machineKey;
    if (!machineChanged && prev.current.assistant === assistantId) return;
    prev.current = { machine: machineKey, assistant: assistantId };
    cb.current(machineChanged);
  }, [machineKey, assistantId]);
}

const agentsReadFailed = (error: string) => t("sidebar.agents_read_failed", { error });

function TodosUnread() {
  const error = useStore((s) => s.todosError) ?? "";
  return <ListError text={t("sidebar.todos_read_failed", { error })} onRetry={() => void refreshTodos()} />;
}

type ListDisplay = { value: AgentsDisplay | null; sort: AgentSort; rowStyle: AgentRowStyle };
const ROW_STYLE_CHOICES: { k: AgentRowStyle; label: () => string; icon: IconName }[] = [
  { k: "avatar", label: () => t("sidebar.style_avatar"), icon: "person" },
  { k: "compact", label: () => t("sidebar.style_compact"), icon: "list" },
  { k: "cards", label: () => t("sidebar.style_cards"), icon: "square" },
  { k: "list", label: () => t("sidebar.style_list"), icon: "menu" },
];
const SORTS: { k: AgentSort; label: () => string; hint: () => string; icon: IconName }[] = [
  { k: "smart", label: () => t("sidebar.sort_smart"), hint: () => t("sidebar.sort_smart_hint"), icon: "sparkles" },
  { k: "priority", label: () => t("sidebar.sort_priority"), hint: () => t("sidebar.sort_priority_hint"), icon: "flag" },
  { k: "updated", label: () => t("sidebar.sort_updated"), hint: () => t("sidebar.sort_updated_hint"), icon: "clock" },
  { k: "structural", label: () => t("sidebar.sort_structural"), hint: () => t("sidebar.sort_structural_hint"), icon: "list" },
];

/** One-click sort switcher on the Agents heading row with concise mode hints so each ordering strategy is unmistakable. */
function QuickSortButton({ sort, hover }: { sort: AgentSort; hover: (k: string | null) => void }) {
  const menu = useMenu();
  const active = SORTS.find((o) => o.k === sort) ?? SORTS[1]!;
  const label = t("sidebar.sort_quick_label", { sort: active.label() });
  const items: MenuItem[] = [
    // heading inside projected core/agents.directory-sort menu
    { key: "quick-sort-heading", label: t("sidebar.sort_title"), heading: true, onSelect: () => {} },
    ...SORTS.map((o): MenuItem => ({
      key: `quick-sort-${o.k}`,
      label: o.label(),
      hint: o.hint(),
      icon: o.icon,
      radio: true,
      checked: sort === o.k,
      onSelect: () => {
        chooseAgentSort(o.k);
        hover(null);
      },
    })),
  ];
  return (
    <>
      {/* projected core/agents.directory-sort quick switcher */}
      <button
        type="button"
        data-sidebar-sort-btn
        data-sort-mode={sort}
        title={`${label} · ${active.hint()}`}
        aria-label={label}
        aria-haspopup="menu"
        aria-expanded={Boolean(menu.anchor)}
        onClick={menu.open}
        className={cx(
          "touch-hit relative z-10 flex shrink-0 items-center justify-center rounded-control hover:bg-hover hover:text-ink-2",
          TITLE_ICON_TOUCH,
          sort === "smart" ? "text-accent" : "text-ink-3",
          Boolean(menu.anchor) && "bg-hover",
        )}
      >
        <Icon name={active.icon} size={12} stroke={2} />
      </button>
      {menu.anchor && (
        /* projected core/agents.directory-sort popover menu */
        <Menu anchor={menu.anchor} onClose={menu.close} align="right" width={264} items={items} />
      )}
    </>
  );
}
type EmptyWorkspacesOption = { show: boolean; onToggle: () => void };
type IncludeDispatchedOption = { show: boolean; onToggle: () => void };
type GroupingMenuOption = { groupings: readonly { key: AgentGrouping; label: string }[]; selection: AgentGrouping; onChoose: (g: AgentGrouping) => void };

function agentListItems({
  archives,
  hover,
  onNavigate,
  display,
  emptyWorkspaces,
  includeDispatched,
  grouping,
  showSort = true,
  showStyle = true,
}: {
  archives: boolean;
  hover: (k: string | null) => void;
  onNavigate?: () => void;
  display: ListDisplay;
  emptyWorkspaces?: EmptyWorkspacesOption;
  includeDispatched?: IncludeDispatchedOption;
  grouping?: GroupingMenuOption;
  showSort?: boolean;
  showStyle?: boolean;
}): MenuItem[] {
  const hasDisplay = showSort || showStyle || Boolean(grouping && grouping.groupings.length > 1) || Boolean(includeDispatched) || Boolean(emptyWorkspaces);
  const items: MenuItem[] = [
    ...(grouping && grouping.groupings.length > 1 ? [
      // projected core/agents.directory-grouping heading in overflow menu
      { key: "grouping-heading", label: t("sidebar.grouping_header"), heading: true, divider: true, onSelect: () => {} },
      ...grouping.groupings.map((g): MenuItem => ({ key: `grouping-${g.key}`, label: g.label, radio: true, checked: grouping.selection === g.key, onSelect: () => grouping.onChoose(g.key) })),
    ] : []),
    ...(showSort ? [
      // projected core/agents.directory-sort heading in overflow menu
      { key: "sort-heading", label: t("sidebar.sort_title"), heading: true, divider: true, onSelect: () => {} },
      ...SORTS.map((o): MenuItem => ({ key: `sort-${o.k}`, label: o.label(), icon: o.icon, radio: true, checked: display.sort === o.k, keepOpen: true, onSelect: () => { chooseAgentSort(o.k); hover(null); } })),
    ] : []),
    ...(showStyle ? [
      // projected core/agents.directory-style heading in overflow menu
      { key: "style-heading", label: t("sidebar.style_title"), heading: true, divider: true, onSelect: () => {} },
      ...ROW_STYLE_CHOICES.map((o): MenuItem => ({ key: `style-${o.k}`, label: o.label(), icon: o.icon, radio: true, checked: display.rowStyle === o.k, keepOpen: true, onSelect: () => { chooseAgentRowStyle(o.k); hover(null); } })),
    ] : []),
    ...(includeDispatched ? [
      // host-owned toggle for including dispatched agents in local tab
      { key: "include-dispatched", label: t("sidebar.include_dispatched"), icon: "agent" as const, checked: includeDispatched.show, keepOpen: true, divider: true, onSelect: () => { includeDispatched.onToggle(); hover(null); } },
    ] : []),
    ...(emptyWorkspaces ? [
      // host-owned toggle for empty workspaces in repo grouping
      { key: "show-empty-workspaces", label: t("sidebar.show_empty_workspaces"), icon: "folder" as const, checked: emptyWorkspaces.show, keepOpen: true, divider: !includeDispatched, onSelect: () => { emptyWorkspaces.onToggle(); hover(null); } },
    ] : []),
    ...(archives ? [
      { key: "archived", label: t("agentmenus.archived_agents"), icon: "archive" as const, divider: hasDisplay, onSelect: () => { navigate({ name: "agent-archives" }); onNavigate?.(); hover(null); } },
    ] : []),
  ];
  return items;
}

function useGroupings() {
  const highlightsEnabled = useHighlightsEnabled();
  return useMemo(
    () => [
      ...(highlightsEnabled ? [HIGHLIGHTS_GROUPING] : []),
      ...AGENT_GROUPINGS.filter((g) => g.key !== "todo"),
    ],
    [highlightsEnabled],
  );
}

const QUICK_SELECT: Record<AgentFilter, ListFilters> = {
  all: {},
  needs: { state: "needs_you" },
  unread: { state: "unread" },
  working: { state: "working", waiting: "0" },
  bg_waiting: { state: "working", waiting: "1" },
  feishu: { pane_source: "feishu" },
  terminal: { pane_source: "terminal" },
};
const HIDE_BOTMUX: ListFilters = { exclude_pane_source: "feishu" };
const SHOW_ALL: ListFilters = {};
const NO_COUNTS: FilterCounts = { needs: 0, unread: 0, working: 0, bg_waiting: 0, feishu: 0, terminal: 0 };
const PAGED_DIMENSION: Record<Exclude<OrdinaryAgentGrouping, "repo">, GroupDimension> = { todo: "todo", machine: "machine", space: "group", state: "state" };
const NO_EXCLUDED_IDS: ReadonlySet<string> = new Set();

function usePagedFacets(machines: readonly Machine[]): AgentFacetCounts {
  const summaryAgents = useAgentSessions();
  const pins = useStore((s) => s.pins);
  const botmuxHidden = useBotmuxHidden();
  const rootCounts = useSyncExternalStore(runtimeAgents.subscribe, runtimeAgents.getSnapshot, runtimeAgents.getSnapshot).counts;
  return useMemo(() => {
    const loaded = buildAgentFacets(withoutBotmux(summaryAgents.filter(isSidebarAgent), botmuxHidden), machines, pins);
    const counted = Object.entries(rootCounts?.machine ?? {}).filter(([id, n]) => id && n > 0);
    if (!counted.length) return loaded;
    const options = counted.map(([id, count]) => ({ id, count, label: machineWithHub(id, [...machines]) || id }));
    return { ...loaded, machines: options.sort((a, b) => b.count - a.count || a.label.localeCompare(b.label)) };
  }, [summaryAgents, botmuxHidden, machines, pins, rootCounts]);
}

type PagedFilterProps = { menu: AgentFilterMenuControl; filters: AgentDimensionFilters; machines: readonly Machine[]; chatList: boolean; onToggleChatList: () => void };

function PagedFilterMenu(props: PagedFilterProps) {
  return props.menu.anchor ? <OpenPagedFilterMenu {...props} /> : null;
}

function OpenPagedFilterMenu({ menu, filters, machines, chatList, onToggleChatList }: PagedFilterProps) {
  const facets = usePagedFacets(machines);
  return <AgentFilterMenuHost menu={menu} filters={filters} onChange={setAgentListFilters} facets={facets} chatList={chatList} onToggleChatList={onToggleChatList} />;
}

function PagedFilterChips({ filters, machines }: { filters: AgentDimensionFilters; machines: readonly Machine[] }) {
  const facets = usePagedFacets(machines);
  return <AgentFilterChips filters={filters} onChange={setAgentListFilters} facets={facets} />;
}

function ListMenuButton({ open, onClick, buttonRef, filter, placementId }: {
  open: boolean;
  onClick: React.MouseEventHandler<HTMLButtonElement>;
  buttonRef?: React.Ref<HTMLButtonElement>;
  filter?: { filters: AgentDimensionFilters; chatList: boolean };
  placementId?: string;
}) {
  const count = filter ? activeFilterCount(filter.filters) : 0;
  const lit = filter ? agentFilterLit(filter.filters, filter.chatList) : false;
  const label = count > 0 ? `${t("sidebar.list_menu")}, ${t("lib-agent-filter.filter")} (${count})` : t("sidebar.list_menu");
  return (
    /* host-owned Agents list options overflow trigger */
    <button ref={buttonRef} type="button" data-ui-placement={placementId} title={label} aria-label={label} aria-haspopup="menu" aria-expanded={open} onClick={onClick} data-testid="agents-list-menu" className={cx("touch-hit relative z-10 flex shrink-0 items-center justify-center gap-0.5 rounded-chip hover:bg-hover hover:text-ink-2", TITLE_ICON_TOUCH, lit ? "font-semibold text-accent" : "text-ink-3", open && "bg-hover")}>
      <Icon name="more" size={12} stroke={2} />
      {count > 0 && <span className={TITLE_COUNT}>{count}</span>}
    </button>
  );
}

const listMenuClick = (listMenu: { open: (e: React.MouseEvent<HTMLElement>) => void }, filterMenu: AgentFilterMenuControl) =>
  (e: React.MouseEvent<HTMLButtonElement>) => (filterMenu.anchor ? filterMenu.close() : listMenu.open(e));

export function LocalAgentsTab(props: LocalAgentsTabProps) {
  const bounded = useStore((s) => supportsPagedAgents(s.features));
  const byTodo = useStore((s) => s.features.includes(SESSIONS_TODO_FEATURE));
  const todosSupported = useStore((s) => s.todosSupported);
  const pins = useStore((s) => s.pins);
  const dimFilters = useAgentListFilters();
  const chatList = useChatList();
  const displayValue = useAgentsDisplay().value;
  const { grouping: rawGrouping } = useShownGrouping();
  const activeOnly = useActiveAgentsView();
  const grouping: AgentGrouping = activeOnly ? "machine" : rawGrouping === "todo" ? "machine" : rawGrouping;
  const display: AgentsDisplayProps = { dimFilters, chatList, displayValue };
  const chooseGrouping = useCallback((g: AgentGrouping) => {
    chooseAgentGrouping(g);
    const { todosError, todos } = getState();
    if (g === "todo" && todosError !== null && todos.length === 0) void refreshTodos();
    props.hover(null);
  }, [props.hover]);

  const several = useScope().several;
  const snapshot = useAgentsSnapshot();
  const botHomeKeys = useSidebarBotHomes(true);
  const hasOmittedBot = useHasOmittedBotHomes(botHomeKeys);

  if (snapshot) {
    const kept: OrdinaryAgentGrouping = activeOnly || grouping === "highlights" ? "machine" : grouping;
    return <LegacyAgentsBlock {...props} {...display} grouping={kept} chooseGrouping={chooseGrouping} snapshot={snapshot} activeOnly={activeOnly} />;
  }
  if (grouping === "highlights") {
    return (
      <HighlightsAgentsBlock
        {...props}
        {...display}
        chooseGrouping={chooseGrouping}
      />
    );
  }
  const paged = !activeOnly && !hasOmittedBot && props.localOnly.includeDispatched && grouping !== "state" && pagedAgentList({ bounded, byTodo, todosSupported, pins, stored: rawGrouping, several }) && !chatList && pagedFilterOf(dimFilters) !== null;
  return paged && grouping !== "repo" && !props.hubUnreachable
    ? <BoundedAgentsBlock {...props} {...display} grouping={grouping} todosUnread={false} chooseGrouping={chooseGrouping} />
    : <LegacyAgentsBlock {...props} {...display} grouping={grouping} chooseGrouping={chooseGrouping} activeOnly={activeOnly} />;
}

function HighlightsAgentsBlock({
  reg, hover, activeKey, go, onNewAgent, onNavigate, add = true,
  hubUnreachable, chooseGrouping, dimFilters, displayValue, agentsPlacement = DEFAULT_SIDEBAR_AGENTS,
}: InternalBlockProps & AgentsDisplayProps) {
  const groupings = useGroupings();
  const groupsRef = useRef<HTMLDivElement>(null);
  const listMenu = useMenu();
  const archives = useStore((s) => s.features.includes(AGENT_ARCHIVES_FEATURE)) && agentsPlacement.showArchives;
  const sort = useAgentSort();
  const rowStyle = useAgentRowStyle();
  const publicPlacements = usePublicUIPlacements();
  const formFactor = useMedia(PHONE) ? "compact" : "regular";
  const dirPlacements = useMemo(() => projectAgentsDirectory(publicPlacements, formFactor), [publicPlacements, formFactor]);
  const foldItem = useGroupFoldItem({ groups: groupsRef, onAction: () => hover(null) });
  const listItems = [
    ...(foldItem ? [foldItem] : []),
    ...agentListItems({
      archives,
      hover,
      onNavigate,
      display: { value: displayValue, sort, rowStyle },
      grouping: dirPlacements.groupingVisibility === "more" ? { groupings, selection: "highlights", onChoose: chooseGrouping } : undefined,
      showSort: dirPlacements.sortVisibility !== "hidden",
      showStyle: dirPlacements.styleVisibility !== "hidden",
    }),
  ];
  const { mod, error, retry } = useHighlightsModule(true);
  const onViewAll = useCallback(() => { leaveHighlights(); hover(null); }, [hover]);
  const onUnsupported = useCallback(() => {
    markHighlightsUnsupported();
    leaveHighlights();
  }, []);
  const clearQuery = useCallback(() => setAgentListFilters({ ...dimFilters, query: "" }), [dimFilters]);

  return (
    <div ref={groupsRef}>
      <AgentSelectionScope disabled={hubUnreachable} scopeKey={dimFilters.query} containerRef={groupsRef} compact>
      {(_sel, selectionBar) => (
      <SidebarGroup className="mt-1.5" heading={
        <div data-sidebar-agents-controls className="pb-1">
          <div className={cx("group/sec relative flex sidebar-heading items-center gap-1 px-2", TITLE_ROW_TOUCH)}>
            <div className="flex min-w-0 flex-1 items-center gap-1">
              {dirPlacements.groupingVisibility === "pinned" && (
                <GroupingBar groupings={groupings} selection="highlights" onChoose={chooseGrouping} />
              )}
            </div>
            {agentsPlacement.showDisplay && listItems.length > 0 && <ListMenuButton open={Boolean(listMenu.anchor)} onClick={listMenu.open} placementId={NAV_SIDEBAR_AGENTS_DISPLAY} />}
            {add && agentsPlacement.showAdd && <AgentsAdd onNewAgent={onNewAgent} onNavigate={onNavigate} className={TITLE_ICON_TOUCH} placementId={NAV_SIDEBAR_AGENTS_ADD} />}
          </div>
        </div>
      }>
        {listMenu.anchor && (
          /* menu for projected LocalAgentsTab highlights options */
          <Menu anchor={listMenu.anchor} onClose={listMenu.close} align="right" items={listItems} />
        )}
        <FoldScope.Provider value={AGENTS_FOLD}>
          <div>
            {selectionBar}
            {error ? (
              <ListError text={agentsReadFailed(error.message)} onRetry={error.chunk ? reloadPage : retry} />
            ) : mod ? (
              <mod.HighlightsList
                groupsRef={groupsRef}
                reg={reg}
                hover={hover}
                activeKey={activeKey}
                go={go}
                query={dimFilters.query}
                hubUnreachable={hubUnreachable}
                onClearQuery={dimFilters.query ? clearQuery : undefined}
                onViewAll={onViewAll}
                onUnsupported={onUnsupported}
              />
            ) : (
              <ListLoading className="py-1.5 text-label" />
            )}
          </div>
        </FoldScope.Provider>
      </SidebarGroup>
      )}
      </AgentSelectionScope>
    </div>
  );
}

function BoundedAgentsBlock({ reg, hover, activeKey, go, onNewAgent, onNavigate, add = true, grouping, todosUnread = false, chooseGrouping, dimFilters, chatList, displayValue, agentsPlacement = DEFAULT_SIDEBAR_AGENTS }: InternalBlockProps & AgentsDisplayProps & { grouping: Exclude<OrdinaryAgentGrouping, "repo">; todosUnread?: boolean }) {
  const { NavRow, SessionRow } = useSidebarRows();
  const botHomeKeys = useSidebarBotHomes(true);
  const excludeBotHome = useCallback((s: Session) => isOmittedBotHome(s, botHomeKeys), [botHomeKeys]);
  const locateCtx = useSidebarLocateContext();
  const locateReq = locateCtx.request;
  const folded = false;
  const machines = useStore(selectSidebarMachines);
  const mutes = useStore((s) => s.mutes);
  const scope = useScope();
  const visit = useSeenVisit();
  const heldOrder = useMemo(() => heldOrderFor(visit), [visit]);
  const rootAgents = useSyncExternalStore(runtimeAgents.subscribe, runtimeAgents.getSnapshot, runtimeAgents.getSnapshot);
  const rootRows = rootAgents.rows;
  useEffect(() => { if (rootAgents.loaded) keepAgentsSnapshot(machines, rootRows); }, [rootAgents.loaded, machines, rootRows]);
  useEffect(() => {
    if (!folded && rootRows.length) noteShownUnseen(needsSeenOf(rootRows, mutes), rootRows);
  }, [folded, rootRows, mutes]);
  const allLaunches = useStore((s) => s.launches);
  const launches = useMemo(() => Object.values(allLaunches).filter((launch) => launch.phase !== "ready"), [allLaunches]);
  const inFlightLaunchIds = useMemo(() => {
    let ids: Set<string> | undefined;
    for (const launch of launches) {
      if (isInFlightLaunch(launch) && launch.session) {
        ids ??= new Set();
        ids.add(runtimeIdentity(launch.session));
      }
    }
    return ids ?? NO_EXCLUDED_IDS;
  }, [launches]);
  const [launchesFolded, toggleLaunches] = useFolded("agents-launching", false, { holds: launches.some((l) => activeKey === sessionRowKey(l.machineId, l.id)), scope: AGENTS_FOLD });
  const catalog = useStore((s) => s.features.includes(SESSIONS_CATALOG_FEATURE));
  const justFinished = useStore((s) => s.features.includes(SESSIONS_JUST_FINISHED_FEATURE));
  const sideFold = useStore((s) => s.features.includes(SESSIONS_SIDE_FOLD_FEATURE));
  const archives = useStore((s) => s.features.includes(AGENT_ARCHIVES_FEATURE)) && agentsPlacement.showArchives;
  const [rowMenu, setRowMenu] = useState<{ s: Session; anchor: HTMLElement; at?: MenuAt; readSource?: () => Session | undefined } | null>(null);
  const [renaming, setRenaming] = useState<Session | null>(null);
  const [deleting, setDeleting] = useState<Session | null>(null);
  const [snoozing, setSnoozing] = useState<Session | null>(null);
  const [linkTarget, setLinkTarget] = useState<Session>();
  const closeLinkTarget = useCallback(() => setLinkTarget(undefined), []);
  const onRowMenu = useCallback<RowMenuFn>((s, anchor, at, readSource) => setRowMenu((m) => (!at && m?.anchor === anchor ? null : { s, anchor, at, readSource })), []);
  const groupings = useGroupings();
  const todos = useScopedTodos();
  const todoNames = useMemo((): TodoNames => {
    const open = sortTodos(todos.filter((td) => !td.done_at));
    const titles = new Map(open.map((td) => [td.id, td.title]));
    return { order: open.map((td) => td.id), title: (id) => titles.get(id) };
  }, [todos]);
  const quickFilters = useStore((s) => s.features.includes(SESSIONS_QUICK_FILTERS_FEATURE));
  const agentIntroducedSupported = useStore((s) => s.features.includes(SESSIONS_AGENT_INTRODUCED_FEATURE));
  const bgUnreadSupported = useStore((s) => s.features.includes("sessions_background_unread"));
  const hideAgentIntroducedPref = useHideAgentIntroducedUnread();
  const selectiveOnly = useSelectiveOnlyUnread() && bgUnreadSupported;
  const botmuxHidden = useBotmuxHidden();
  const seenMarks = useStore((s) => s.seen);
  const heldAt = useHeldVersion();
  // eslint-disable-next-line react-hooks/exhaustive-deps -- heldAt: heldSidesOf reads the held rows, which it versions
  const holdCounts = useCallback((counts: ListCounts, rows: readonly Session[]) => heldCounts(counts, rows, seenMarks, Date.now(), heldSidesOf), [seenMarks, heldAt]);
  const [savedFilter, setFilter] = useState<AgentFilter>(() => sessionAgentFilter);
  const [quickCounts, setQuickCounts] = useState<FilterCounts>(NO_COUNTS);
  const [larkCount, setLarkCount] = useState<number>();
  const [confirmSeen, setConfirmSeen] = useState<{ list: Session[]; release?: Session[] } | null>(null);
  const reportCounts = useCallback((counts: FilterCounts | undefined) => {
    setQuickCounts(counts ?? NO_COUNTS);
    setLarkCount(counts?.feishu);
  }, []);
  const filter = (botmuxHidden || larkCount === 0) && savedFilter === "feishu" ? "all" : savedFilter;
  const chooseFilter = useCallback((f: AgentFilter) => {
    sessionAgentFilter = f;
    setFilter(f);
    releaseAllSeen(needsSeenOf(runtimeAgents.getSnapshot().rows, getState().mutes));
    hover(null);
  }, [hover]);
  useReleaseSeenOnScope(dimFilters.machines.join("\u0000"), scope.id, () => {
    releaseAllSeen(needsSeenOf(runtimeAgents.getSnapshot().rows, getState().mutes));
  });
  const effectiveHideAgentIntroduced = hideAgentIntroducedPref && agentIntroducedSupported;
  const unreadRows = useMemo(
    () => unreadOf(rootRows.filter((s) => !isMuted(s, mutes) && (!effectiveHideAgentIntroduced || !quietUnread(s)))),
    [rootRows, mutes, effectiveHideAgentIntroduced],
  );
  const quick = useMemo((): PagedQuickFilters | undefined => quickFilters || botmuxHidden ? {
    select: quickFilters ? (filter === "unread" && effectiveHideAgentIntroduced ? (selectiveOnly ? { state: "unread", background_unread: "0" } : { state: "unread", agent_introduced: "0" }) : QUICK_SELECT[filter]) : SHOW_ALL,
    exclude: botmuxHidden ? HIDE_BOTMUX : SHOW_ALL,
    onCounts: reportCounts,
    hideAgentIntroducedUnread: effectiveHideAgentIntroduced,
    selectiveOnly,
    bar: () => null,
  } : undefined, [quickFilters, filter, effectiveHideAgentIntroduced, selectiveOnly, botmuxHidden, reportCounts]);
  const groupsRef = useRef<HTMLDivElement>(null);
  const listQuery = dimFilters.query;
  const narrowed = useMemo(() => pagedFilterOf(dimFilters) ?? {}, [dimFilters]);
  const sort = useAgentSort();
  const rowStyle = useAgentRowStyle();
  const publicPlacements = usePublicUIPlacements();
  const formFactor = useMedia(PHONE) ? "compact" : "regular";
  const dirPlacements = useMemo(() => projectAgentsDirectory(publicPlacements, formFactor), [publicPlacements, formFactor]);
  const engaged = useSidebarEngaged(groupsRef);
  const byUpdate = sort === "updated" && grouping !== "state";
  const listMenu = useMenu();
  const filterMenu = useAgentFilterMenu();
  const listButton = useRef<HTMLButtonElement>(null);
  const foldItem = useGroupFoldItem({ groups: groupsRef, onAction: () => hover(null), flat: chatList });
  const machineOrder = useMemo(() => machines.map((m) => m.id), [machines]);
  const pins = useStore((s) => s.pins);
  const rowOrder = useMemo(
    () => (
      sort === "smart" && grouping !== "state"
        ? { compare: smartAgentOrder({ pins, mutes }) }
        : sort === "priority" && grouping !== "state"
          ? { compare: priorityOrder() }
          : machineSessionPresentation(machines)
    ),
    [machines, sort, grouping, pins, mutes],
  );
  const rowNeedsYou = useCallback((s: Session) => s.view ? s.view.counted === true : runtimeNeedsYou(s) && !rowCards(getState().interactions, s.machine_id, s.session_id).heldOnly, []);
  const listItems = [
    ...(dirPlacements.showFilters || dirPlacements.styleVisibility !== "hidden"
      ? [agentFilterItem(dimFilters, () => filterMenu.openAt(listButton.current))]
      : []),
    ...(foldItem ? [foldItem] : []),
    ...agentListItems({
      archives,
      hover,
      onNavigate,
      display: { value: displayValue, sort, rowStyle },
      grouping: dirPlacements.groupingVisibility === "more" ? { groupings, selection: grouping, onChoose: chooseGrouping } : undefined,
      showSort: dirPlacements.sortVisibility !== "hidden",
      showStyle: dirPlacements.styleVisibility !== "hidden",
    }),
  ];
  const pagedHeldRows = useMemo(() => {
    if (listQuery.trim()) return [];
    return Object.values(visit.snapshots).filter((s) =>
      isHeldSeen(s, mutes, heldOrder)
      && (!botmuxHidden || !isBotmux(s))
      && (!(filter === "unread" && effectiveHideAgentIntroduced) || !isAgentIntroduced(s))
      && (!dimFilters.machines.length || dimFilters.machines.includes(s.machine_id))
      && !inFlightLaunchIds.has(runtimeIdentity(s))
      && !isMuted(s, mutes),
    );
  }, [visit.snapshots, mutes, heldOrder, botmuxHidden, filter, effectiveHideAgentIntroduced, dimFilters.machines, inFlightLaunchIds, listQuery]);
  const onPagedSectionRows = useCallback((rows: readonly Session[]) => {
    const currentMutes = getState().mutes;
    noteShownUnseen(needsSeenOf(rows, currentMutes), rows);
    holdNotedSeen(rows);
  }, []);
  const pagedHeld = useMemo((): HeldSeenGroups<Session> => ({
    rows: pagedHeldRows,
    sectionOf: (s) => {
      const place = heldPlace(s, heldOrder);
      return place === "just_finished" ? JUST_FINISHED_KEY : place;
    },
    groupOf: (s, dim) => heldGroupForSession(dim, runtimePlace(s), {
      spaceName: s.space_name,
      todoTitle: s.todo?.id ? (todoNames.title(s.todo.id) || s.todo.title) : undefined,
      catalog,
    }),
    onClear: (rows) => { releaseSeen(rows.map(agentKey)); hover(null); },
    onRows: onPagedSectionRows,
  }), [pagedHeldRows, heldOrder, todoNames, catalog, hover, onPagedSectionRows]);
  const pagedGrouping = useMemo(() => ({
    dimension: PAGED_DIMENSION[grouping],
    label: AGENT_GROUPINGS.find((g) => g.key === grouping)?.label ?? "",
    todos: todoNames,
    quick,
    foldScope: AGENTS_FOLD,
    rowOrder: byUpdate ? undefined : rowOrder,
    byUpdate,
    hold: engaged,
    filters: narrowed,
    bar: null,
    query: listQuery,
    chips: <><PagedFilterChips filters={dimFilters} machines={machines} />{todosUnread && <div className="-mx-1"><TodosUnread /></div>}</>,
    heldSeen: pagedHeld,
  }), [grouping, todoNames, quick, rowOrder, byUpdate, engaged, narrowed, listQuery, dimFilters, machines, todosUnread, pagedHeld]);
  const trimmedQuery = listQuery.trim();
  const quickSelect = quick?.select ?? SHOW_ALL;
  const quickExclude = quick?.exclude ?? SHOW_ALL;
  const tallyFilters = useMemo((): ListFilters => ({
    ...(trimmedQuery ? { q: trimmedQuery } : {}),
    ...quickSelect,
    ...narrowed,
    ...quickExclude,
  }), [trimmedQuery, quickSelect, narrowed, quickExclude]);
  const tallyScoped = Object.keys(tallyFilters).length > 0;
  const rootsMode = runtimeAgents.isRoots();
  const crossMode = runtimeAgents.isCrossMachineHierarchy();
  const tallyPath = `${RUNTIME_AGENTS_PATH}&${rootsMode ? `roots=1&${crossMode ? "cross_machine_hierarchy=1&" : ""}` : ""}${filterQuery(tallyFilters)}`;
  const [scopedTally, setScopedTally] = useState<{ path: string; counts: ListCounts } | null>(null);
  useEffect(() => {
    if (!folded || !tallyScoped) return;
    return followHinted<ListCounts>("sessions_list", tallyPath, (c) => {
      if (c?.state) setScopedTally({ path: tallyPath, counts: c });
    }, () => {});
  }, [folded, tallyScoped, tallyPath]);
  const tallyCounts = useMemo((): FoldedCounts => {
    const effective = tallyScoped
      ? (scopedTally?.path === tallyPath ? scopedTally.counts : null)
      : (rootAgents.counts && runtimeAgents.usesPageCounts() ? holdCounts(rootAgents.counts, rootRows) : rootAgents.counts);
    const base = effective ? boundedCounts(effective, false, effectiveHideAgentIntroduced, selectiveOnly) : { needs: 0, working: 0, waiting: 0, unread: 0 };
    const terms = trimmedQuery ? trimmedQuery.toLowerCase().split(/\s+/) : null;
    const pendingLaunches = (!quickSelect.state || quickSelect.state === "working") && quickSelect.waiting !== "1" && !quickSelect.pane_source
      ? launches.filter((l) =>
        isInFlightLaunch(l)
        && !l.session
        && (!dimFilters.machines.length || dimFilters.machines.includes(l.machineId))
        && (!terms || terms.every((term) => [l.text, l.nameHint, l.cwd, l.launcher, l.displayLauncher, l.displayEngine, l.model, l.displayModel, l.machineId, machines.find((m) => m.id === l.machineId)?.name].join("\n").toLowerCase().includes(term))),
      ).length
      : 0;
    return {
      needs_you: base.needs,
      working: base.working + pendingLaunches,
      bg_waiting: base.waiting,
      unread: base.unread,
    };
  }, [tallyScoped, scopedTally, tallyPath, rootAgents.counts, rootRows, holdCounts, effectiveHideAgentIntroduced, selectiveOnly, quickSelect, launches, dimFilters.machines, trimmedQuery, machines]);

  const locateSession = useMemo(() => {
    if (!locateReq?.session) return undefined;
    const { machineId, sessionId } = locateReq.session;
    return getSession(machineId, sessionId)
      ?? visit.snapshots[agentKey({ machine_id: machineId, session_id: sessionId })]
      ?? rootRows.find((s) => s.machine_id === machineId && s.session_id === sessionId);
  }, [locateReq, visit.snapshots, rootRows]);
  const pagedHiddenByFilter = useMemo(() => {
    if (!locateReq?.session) return false;
    const { machineId, sessionId } = locateReq.session;
    if (launches.some((l) => l.machineId === machineId && l.id === sessionId)) return false;
    if (botmuxHidden && locateSession && isBotmux(locateSession)) return true;
    if (dimFilters.machines.length > 0 && !dimFilters.machines.includes(machineId)) return true;
    if (filter !== "all" && locateSession) {
      const held = pagedHeldRows.some((s) => s.machine_id === machineId && s.session_id === sessionId);
      if (!held && !matchesFilter(locateSession, filter, mutes)) return true;
      if (filter === "unread" && effectiveHideAgentIntroduced && isAgentIntroduced(locateSession) && !held) return true;
    }
    return false;
  }, [locateReq, launches, botmuxHidden, locateSession, dimFilters.machines, filter, pagedHeldRows, mutes, effectiveHideAgentIntroduced]);
  const hasAnyPagedFilter = botmuxHidden || filter !== "all" || hasActiveDimensionFilters(dimFilters);
  const pagedAbsent = Boolean(
    locateReq?.session
    && locateSession
    && !launches.some((l) => l.machineId === locateReq.session!.machineId && l.id === locateReq.session!.sessionId)
    && (locateSession.hidden_by_directory || locateSession.hidden_in_agents || locateSession.archived || isOmittedBotHome(locateSession, botHomeKeys)),
  );
  useEffect(() => {
    if (!locateReq?.session) return;
    if (pagedHiddenByFilter) {
      locateCtx.report(locateReq.id, "hidden-by-filter");
    } else if (pagedAbsent) {
      locateCtx.report(locateReq.id, hasAnyPagedFilter ? "hidden-by-filter" : "missing");
    }
  }, [locateReq, pagedHiddenByFilter, pagedAbsent, hasAnyPagedFilter, locateCtx]);
  const onPagedLocateMiss = useCallback(() => {
    if (!locateReq?.session) return;
    locateCtx.report(locateReq.id, hasAnyPagedFilter ? "hidden-by-filter" : "missing");
  }, [locateReq, hasAnyPagedFilter, locateCtx]);
  const openPagedSession = useMemo(() => {
    if (locateReq?.session) return locateSession;
    const parsed = parseSessionRowKey(activeKey);
    return parsed ? getSession(parsed[0], parsed[1]) : undefined;
  }, [locateReq, locateSession, activeKey]);
  const selectionScopeKey = `${scope.id}|${grouping}|${filter}|${botmuxHidden}|${JSON.stringify(dimFilters)}`;

  return (
    <div ref={groupsRef}>
      <AgentSelectionScope disabled={folded} scopeKey={selectionScopeKey} containerRef={groupsRef} compact>
      {(sel, selectionBar) => (<>
      <div className={cx("group/sec relative mb-1 flex items-center gap-1 px-1 after:pointer-events-none after:absolute after:inset-x-1 after:bottom-0 after:h-px after:bg-line/70", TITLE_ROW_TOUCH)}>
        <div className="flex min-w-0 flex-1 items-center gap-1.5">
          {agentsPlacement.showPinnedChip && <PinnedAgentsButton onNavigate={onNavigate} placementId={NAV_SIDEBAR_AGENTS_PINNED_CHIP} />}
          {!folded && quickFilters && dirPlacements.showFilters && <InlineStatusTabs selection={filter} counts={quickCounts} onChoose={chooseFilter} />}
        </div>
        <div className="flex shrink-0 items-center gap-0">
          {folded && agentsPlacement.showCounts && <span data-ui-placement={NAV_SIDEBAR_AGENTS_COUNTS}><StateTally counts={tallyCounts} /></span>}
          {!folded && dirPlacements.groupingVisibility === "pinned" && <GroupingBar groupings={groupings} selection={grouping} onChoose={chooseGrouping} />}
          {agentsPlacement.showMarkAllSeen && !folded && quickFilters && unreadRows.length > 0 && (
            <MarkSeenButton unreadCount={quickCounts.unread || unreadRows.length} onMarkAllSeen={() => setConfirmSeen({ list: unreadRows })} />
          )}
          {!folded && dirPlacements.sortVisibility === "pinned" && <QuickSortButton sort={sort} hover={hover} />}
          {agentsPlacement.showDisplay && listItems.length > 0 && <ListMenuButton buttonRef={listButton} open={Boolean(listMenu.anchor || filterMenu.anchor)} onClick={listMenuClick(listMenu, filterMenu)} filter={dirPlacements.showFilters ? { filters: dimFilters, chatList } : undefined} placementId={NAV_SIDEBAR_AGENTS_DISPLAY} />}
          {add && agentsPlacement.showAdd && <AgentsAdd onNewAgent={onNewAgent} onNavigate={onNavigate} className={TITLE_ICON_TOUCH} placementId={NAV_SIDEBAR_AGENTS_ADD} />}
        </div>
      </div>
      {listMenu.anchor && (
        /* menu for projected LocalAgentsTab bounded options */
        <Menu anchor={listMenu.anchor} onClose={listMenu.close} align="right" items={listItems} />
      )}
      <PagedFilterMenu menu={filterMenu} filters={dimFilters} machines={machines} chatList={chatList} onToggleChatList={() => { setChatList(!chatList); hover(null); }} />
      {!folded && (
        <>
          {selectionBar}
          <HerdrNotices />
          {launches.length > 0 && (
            <Section title={t("sidebar.launching")} folded={launchesFolded} onToggle={toggleLaunches} right={<GroupCount n={launches.length} label={t("sidebar.launching_count", { count: launches.length })} />}>
              {launches.map((launch) => {
                const k = sessionRowKey(launch.machineId, launch.id);
                return (
                <NavRow
                  key={k}
                  k={k}
                  reg={reg}
                  hover={hover}
                  active={activeKey === k}
                  to={{ name: "session", mid: launch.machineId, sid: launch.id }}
                  go={go}
                  icon={launch.phase === "failed" ? "retry" : "agent"}
                  agent={launch.phase === "failed" ? undefined : launchDisplayEngine(launch)}
                  label={launch.text || baseName(launch.cwd) || t("sidebar.launch_untitled")}
                  hint={launch.phase === "failed" ? t("sidebar.launch_failed") : t("sidebar.launch_background")}
                />
                );
              })}
            </Section>
          )}
          <PagedSessionList
            root={runtimeAgents}
            path={RUNTIME_AGENTS_PATH}
            identity={runtimeIdentity}
            compare={runtimeOrder}
            removeIdentity={runtimeRemoval}
            parentOf={sideFold ? undefined : runtimeParentIdentity}
            excludeIdentities={inFlightLaunchIds}
            excludeRow={botHomeKeys.size ? excludeBotHome : undefined}
            event="sessions_list"
            grouping={pagedGrouping}
            activeAt={runtimeActiveAt}
            needsYou={rowNeedsYou}
            isOpen={(s) => activeKey === rowKey(s)}
            openSession={openPagedSession}
            locating={Boolean(locateReq?.session) && !pagedHiddenByFilter && !pagedAbsent}
            onLocateMiss={onPagedLocateMiss}
            catalog={catalog}
            justFinished={justFinished}
            placeOf={runtimePlace}
            holdCounts={holdCounts}
            machineOrder={machineOrder}
            label={(dimension, id) => (dimension === "machine" ? machineWithHub(id, machines) : id)}
            renderRow={(s, within, group) => {
              const k = rowKey(s);
              const where = [within === "machine" || (within === "group" && group?.places[0]?.machine) ? "" : machineWithHub(s.machine_id, machines), within === "group" ? "" : s.space_name || baseName(s.cwd)];
              return <SessionRow s={s} k={k} reg={reg} hover={hover} active={activeKey === k} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} onMenu={onRowMenu} hint={where.filter(Boolean).join(" · ")} showTodoTag={within !== "todo"} />;
            }}
          />
        </>
      )}
      {rowMenu && <AgentRowMenu s={rowMenu.s} readSource={rowMenu.readSource} anchor={rowMenu.anchor} at={rowMenu.at} onClose={() => setRowMenu(null)} onRename={setRenaming} onDelete={setDeleting} onCustomSnooze={setSnoozing} onLinkTodo={setLinkTarget} onSelectRow={sel.enter} />}
      {renaming && <RenameDialog open session={renaming} onClose={() => setRenaming(null)} />}
      {deleting && <DeleteSessionDialog open session={deleting} machineName={machineWithHub(deleting.machine_id, machines)} onClose={() => setDeleting(null)} />}
      {snoozing && <SnoozeSessionDialog open session={snoozing} onClose={() => setSnoozing(null)} />}
      <MarkSeenDialog list={confirmSeen?.list ?? null} release={confirmSeen?.release} onClose={() => setConfirmSeen(null)} />
      <LinkTodoDialog open={Boolean(linkTarget)} session={linkTarget} onClose={closeLinkTarget} />
      </>)}
      </AgentSelectionScope>
    </div>
  );
}

const ACTIVE_SPACES_KEY = "persona.agentActiveSpaces";
const SHOW_EMPTY_WORKSPACES_KEY = "persona.showEmptyWorkspaces";
const emptyWorkspaceListeners = new Set<() => void>();
let emptyWorkspacesFallback: boolean | null = null;
function readShowEmptyWorkspaces(): boolean {
  try {
    const stored = localStorage.getItem(SHOW_EMPTY_WORKSPACES_KEY);
    if (stored !== null) return stored === "1";
    return emptyWorkspacesFallback ?? false;
  } catch { return emptyWorkspacesFallback ?? false; }
}
function toggleShowEmptyWorkspacesPref() {
  const next = !readShowEmptyWorkspaces();
  try {
    localStorage.setItem(SHOW_EMPTY_WORKSPACES_KEY, next ? "1" : "0");
    emptyWorkspacesFallback = null;
  } catch {
    emptyWorkspacesFallback = next;
  }
  emptyWorkspaceListeners.forEach((fn) => fn());
}
function subscribeShowEmptyWorkspaces(listener: () => void): () => void {
  emptyWorkspaceListeners.add(listener);
  const onStorage = (e: StorageEvent) => { if (e.key === SHOW_EMPTY_WORKSPACES_KEY || e.key === null) listener(); };
  window.addEventListener("storage", onStorage);
  return () => { emptyWorkspaceListeners.delete(listener); window.removeEventListener("storage", onStorage); };
}
function useShowEmptyWorkspaces(): boolean {
  return useSyncExternalStore(subscribeShowEmptyWorkspaces, readShowEmptyWorkspaces, () => false);
}
function retainedActiveSpaces(): ReadonlySet<string> | undefined {
  try {
    const stored = sessionStorage.getItem(ACTIVE_SPACES_KEY);
    if (stored === null) return undefined;
    const value: unknown = JSON.parse(stored);
    return Array.isArray(value) ? new Set(value.filter((key): key is string => typeof key === "string")) : undefined;
  } catch { return undefined; }
}

const NO_SESSIONS: Session[] = [];

function LegacyAgentsBlock({ reg, hover, activeKey, go, onNewAgent, onNavigate, workspaceActions, add = true, grouping, hubUnreachable, chooseGrouping, dimFilters, chatList, displayValue, snapshot, localOnly, agentsPlacement = DEFAULT_SIDEBAR_AGENTS, activeOnly = false }: InternalBlockProps & AgentsDisplayProps & { grouping: OrdinaryAgentGrouping; snapshot?: AgentsSnapshot; activeOnly?: boolean }) {
  const { InGroupFill, NavRow, SessionRow } = useSidebarRows();
  const locateCtx = useSidebarLocateContext();
  const locateReq = locateCtx.request;
  const scope = useScope();
  const sidebarMachines = useStore(selectSidebarMachines);
  const ownIds = useStore((s) => (scope.several ? scoped(s.machines, scope).map((m) => m.id) : null));
  const machines = useMemo(() => {
    if (snapshot) return snapshot.machines;
    if (!ownIds) return sidebarMachines;
    const own = new Set(ownIds);
    return sidebarMachines.filter((m) => own.has(m.id));
  }, [ownIds, sidebarMachines, snapshot]);
  const structuralOrder = useMemo(() => machineSessionOrder(machines), [machines]);
  const pagedTransport = useStore((s) => s.features.includes(SESSIONS_LIST_FEATURE));
  const full = useFullAgentSessions(true);
  const { loaded, error: listError } = full;
  const every = snapshot ? snapshot.sessions : full.sessions;
  const summaryAgents = useAgentSessions();
  const allLaunches = useStore((s) => s.launches);
  const launches = useMemo(() => Object.values(allLaunches).filter((launch) => launch.phase !== "ready"), [allLaunches]);
  const inFlightLaunchKeys = useMemo(() => {
    const keys = new Set<string>();
    for (const launch of launches) {
      if (isInFlightLaunch(launch) && launch.session) keys.add(`${launch.machineId}\u0000${launch.session.session_id}`);
    }
    return keys;
  }, [launches]);
  const [agents, previewAgents] = useMemo(() => {
    const visible = (rows: Session[]) => rows.filter((s) =>
      isSidebarAgent(s)
      && (!inFlightLaunchKeys.size || !inFlightLaunchKeys.has(`${s.machine_id}\u0000${s.session_id}`))
      && (localOnly.includeDispatched || !localOnly.dispatchedKeys.has(`${s.machine_id}/${s.session_id}`)),
    );
    const primary = every;
    return [visible(primary), pagedTransport ? visible(summaryAgents) : []];
  }, [every, summaryAgents, pagedTransport, inFlightLaunchKeys, localOnly]);
  const botHomeKeys = useSidebarBotHomes(true);
  const allBeforeBots = useScoped(agents);
  const previewBeforeBots = useScoped(previewAgents);
  const all = useMemo(() => omitListedBotHomes(allBeforeBots, botHomeKeys) as Session[], [allBeforeBots, botHomeKeys]);
  const previewAll = useMemo(() => omitListedBotHomes(previewBeforeBots, botHomeKeys) as Session[], [previewBeforeBots, botHomeKeys]);
  const omittedBotMachines = useMemo(() => {
    if (!botHomeKeys.size || all.length === allBeforeBots.length) return null;
    const ids = new Set<string>();
    for (const s of allBeforeBots) if (isOmittedBotHome(s, botHomeKeys)) ids.add(s.machine_id);
    return ids;
  }, [allBeforeBots, all.length, botHomeKeys]);
  useEffect(() => { if (!snapshot && loaded && !hubUnreachable) keepAgentsSnapshot(machines, agents); }, [snapshot, loaded, hubUnreachable, machines, agents]);
  const mutes = useStore((s) => s.mutes);
  const pins = useStore((s) => s.pins);
  const interactions = useStore((s) => s.interactions);
  const setDimFilters = setAgentListFilters;
  const toggleChatList = () => {
    setChatList(!chatList);
    hover(null);
  };
  const chooseGroupingOutOfChatList = useCallback((g: AgentGrouping) => {
    setChatList(false);
    chooseGrouping(g);
  }, [chooseGrouping]);
  const shownGrouping: OrdinaryAgentGrouping = grouping === "todo" ? "machine" : grouping;
  const catalog = useWorkspaceCatalog(shownGrouping === "repo");
  const agentRepos = useAgentReposModule(shownGrouping === "repo");
  const availableGroupings = useGroupings();
  const listMenu = useMenu();
  const [savedFilter, setFilter] = useState<AgentFilter>(() => sessionAgentFilter);
  const [kept, setKept] = useState<ReadonlySet<string>>(() => new Set());
  const showEmptyWorkspaces = useShowEmptyWorkspaces();
  const botmuxHidden = useBotmuxHidden();
  const effectiveHideAgentIntroduced = useHideAgentIntroducedUnread();
  const sort = useAgentSort();
  const rowStyle = useAgentRowStyle();
  const groupsRef = useRef<HTMLDivElement>(null);
  const engaged = useSidebarEngaged(groupsRef);
  const rawFocusRev = useSmartFocusRevision();
  const heldFocusRevRef = useRef(rawFocusRev);
  if (!engaged) heldFocusRevRef.current = rawFocusRev;
  const focusRev = heldFocusRevRef.current;
  const byUpdate = sort === "updated" && shownGrouping !== "state";
  const activityDates = useActivityDates(agents, engaged);
  const activityRanks = useActivityRanks(agents, engaged);
  const activity = useStabilizedActivityOrder(agents, engaged, byUpdate);
  const byPriority = useMemo(() => priorityOrder(activityRanks, activityDates), [activityRanks, activityDates]);
  const smartOn = sort === "smart" && shownGrouping !== "state";
  const priorityOn = sort === "priority" && shownGrouping !== "state";
  const spaceOrder = useSpaceOrder(priorityOn || smartOn);
  const bySmart = useMemo(
    () => (smartOn ? smartAgentOrder({ pins, mutes, rankOf: activityRanks, dateOf: activityDates }) : undefined),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- focusRev triggers smart comparator refresh when not hovered
    [smartOn, pins, mutes, activityRanks, activityDates, focusRev],
  );
  const smartTrees = useMemo(
    () => (smartOn ? smartPriorityTrees({ pins, mutes, rankOf: activityRanks, dateOf: activityDates }, spaceOrder) : undefined),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- focusRev triggers smart tree refresh when not hovered
    [smartOn, pins, mutes, activityRanks, activityDates, spaceOrder, focusRev],
  );
  const priority = useMemo(() => (priorityOn ? priorityTrees(activityRanks, activityDates, spaceOrder) : undefined), [priorityOn, activityRanks, activityDates, spaceOrder]);
  const rowOrder = byUpdate ? activity.byUpdated : bySmart ? bySmart : priorityOn ? byPriority : structuralOrder;
  const listed = useMemo(() => heldAsWorking(withoutBotmux(all, botmuxHidden), interactions), [all, botmuxHidden, interactions]);
  const previewListed = useMemo(() => [...withoutBotmux(previewAll, botmuxHidden)].sort(rowOrder), [previewAll, botmuxHidden, rowOrder]);
  const previewBase = useMemo(() => heldAsWorking(withoutBotmux(previewAll, botmuxHidden), interactions), [previewAll, botmuxHidden, interactions]);
  const facets = useMemo(() => buildAgentFacets(listed, machines, pins), [listed, machines, pins]);
  const dimActive = hasActiveDimensionFilters(dimFilters);
  const clock = useNow(60_000, dimActive);
  const evalCtx = useMemo(() => ({
    machines, pins, interactions, now: Date.now(),
    repositoryText: !chatList && agentRepos.mod ? (s: Session) => agentRepos.mod?.repositorySearchText(s, catalog) : undefined,
  }), [listed, dimFilters, machines, pins, interactions, clock, chatList, agentRepos.mod, catalog]);
  const { sessions: dimFiltered, plan: searchPlan } = useMemo(
    () => applyDimensionFilters(listed, dimFilters, evalCtx, facets),
    [listed, dimFilters, evalCtx, facets],
  );
  const { live, recent: offline } = useMemo(() => {
    const split = splitAgentSessions(dimFiltered, machines,
      chatList ? undefined : shownGrouping === "machine" || shownGrouping === "space" ? isAtsTaskSession
        : shownGrouping === "repo" && agentRepos.mod ? (s) => agentRepos.mod!.hasWorkspacePin(s, catalog.workspaces, catalog.manager) : undefined);
    return activeOnly ? { live: runningNow(split.live, machines), recent: NO_SESSIONS } : split;
  }, [dimFiltered, machines, shownGrouping, chatList, catalog, agentRepos.mod, activeOnly]);
  const filter = savedFilter === "feishu" && !live.some((s) => matchesFilter(s, "feishu", mutes)) ? "all" : savedFilter;
  const visit = useSeenVisit();
  const heldOrder = useMemo(() => heldOrderFor(visit), [visit]);
  const needsSeen = useMemo(() => needsSeenOf(live, mutes), [live, mutes]);
  useEffect(() => {
    noteShownUnseen(needsSeen, live);
  }, [needsSeen, live]);
  const snoozeClock = useNow(30_000, dimFiltered.some((s) => Boolean(s.snoozed_until)) || previewBase.some((s) => Boolean(s.snoozed_until)));
  const snoozedLiveKeys = useMemo(() => {
    const nowMs = Date.now();
    const keys = new Set<string>();
    for (const s of live) if (isSessionSnoozed(s, nowMs)) keys.add(agentKey(s));
    return keys;
    // eslint-disable-next-line react-hooks/exhaustive-deps -- snoozeClock refreshes expiry boundaries
  }, [live, snoozeClock]);
  const matching = useMemo(() => matchingKeys(live, filter, mutes, effectiveHideAgentIntroduced), [live, filter, mutes, effectiveHideAgentIntroduced, snoozeClock]);
  const seeded = useRef<number>(null);
  const lastHiddenMode = useRef(effectiveHideAgentIntroduced);
  useLayoutEffect(() => {
    if (!loaded) return;
    if (seeded.current !== visit.generation || (filter === "unread" && lastHiddenMode.current !== effectiveHideAgentIntroduced)) {
      seeded.current = visit.generation;
      lastHiddenMode.current = effectiveHideAgentIntroduced;
      setKept(matching);
      return;
    }
    lastHiddenMode.current = effectiveHideAgentIntroduced;
    if (filter !== "all") setKept((cur) => extendKept(cur, matching, snoozedLiveKeys));
  }, [loaded, filter, matching, snoozedLiveKeys, visit.generation, effectiveHideAgentIntroduced]);
  const filtered = filter !== "all" || dimActive;
  const sidebarTerminals = useSidebarTerminals();
  const wantsShells = sidebarTerminals && !activeOnly && !chatList && filter === "all" && (shownGrouping === "machine" || shownGrouping === "space");
  const { listing: panes, refresh: refreshPanes } = usePanes(machines, wantsShells);
  const visibleShellTrees = useMemo(() => {
    if (!wantsShells) return undefined;
    const machineFilter = dimFilters.machines.length > 0 ? new Set(dimFilters.machines) : null;
    const query = dimFilters.query.trim();
    const out: Record<string, TermSpace[]> = {};
    for (const m of machines) {
      if (machineFilter && !machineFilter.has(m.id)) continue;
      let spaces = shellsOnly(buildTerminalTree(panes[m.id]?.data, []));
      if (query) spaces = filterTerminalTree(spaces, query, machineWithHub(m.id, machines));
      if (spaces.length > 0) out[m.id] = spaces;
    }
    return Object.keys(out).length ? out : undefined;
  }, [wantsShells, machines, panes, dimFilters.machines, dimFilters.query]);
  const { needs, unread, working, bg_waiting, feishu, terminal, agent_introduced_unread: legacyAgentIntroducedUnread = 0 } = useMemo(() => filterCounts(live, mutes, effectiveHideAgentIntroduced), [live, mutes, effectiveHideAgentIntroduced, snoozeClock]);
  const filterTotals = useMemo(() => ({ needs, unread, working, bg_waiting, feishu, terminal, agent_introduced_unread: legacyAgentIntroducedUnread }), [needs, unread, working, bg_waiting, feishu, terminal, legacyAgentIntroducedUnread]);
  const shown = useMemo(() => applyFilter(live, filter, mutes, kept, effectiveHideAgentIntroduced), [live, filter, mutes, kept, effectiveHideAgentIntroduced, snoozeClock]);
  const { snoozed: snoozedAgents, snoozedKeys: snoozedKeySet } = useMemo(
    () => collectSnoozedSessions(shown, offline, filter, agentKey, Date.now()),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- snoozeClock refreshes expiry boundaries
    [filter, shown, offline, snoozeClock],
  );
  const pinnedChipSessions = useMemo(() => {
    const nowMs = Date.now();
    let base: Session[];
    if (loaded || snapshot || !pagedTransport) {
      base = activeOnly ? live : dimFiltered;
    } else {
      const preview = dimActive ? applyDimensionFilters(previewBase, dimFilters, evalCtx).sessions : previewBase;
      base = activeOnly ? runningNow(preview, machines) : preview;
    }
    return base.filter((s) => !snoozedKeySet.has(agentKey(s)) && !isSessionSnoozed(s, nowMs));
    // eslint-disable-next-line react-hooks/exhaustive-deps -- snoozeClock refreshes expiry boundaries
  }, [loaded, snapshot, pagedTransport, activeOnly, live, dimFiltered, dimActive, previewBase, dimFilters, evalCtx, machines, snoozedKeySet, snoozeClock]);
  const pinnedAgents = useMemo(
    () => pinnedSessions(filter !== "all" ? shown : activeOnly ? live : dimFiltered, pins)
      .filter((s) => !snoozedKeySet.has(agentKey(s)))
      .filter((s) => !isSessionSnoozed(s, Date.now())),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- snoozeClock refreshes expiry boundaries
    [filter, shown, activeOnly, live, dimFiltered, pins, snoozedKeySet, snoozeClock],
  );
  const unpinned = useMemo(() => {
    const keys = new Set([...pinnedAgents.map(agentKey), ...snoozedKeySet]);
    return keys.size ? shown.filter((s) => !keys.has(agentKey(s))) : shown;
  }, [shown, pinnedAgents, snoozedKeySet]);
  const chatListUnpinned = useMemo(() => [...unpinned].sort(rowOrder), [unpinned, rowOrder]);
  const recent = useMemo(() => (filter !== "all" ? [] : offline.filter((s) => !pinnedAgents.some((p) => agentKey(p) === agentKey(s))).filter((s) => !snoozedKeySet.has(agentKey(s)))), [filter, offline, pinnedAgents, snoozedKeySet]);
  const atsByMachine = useMemo(() => {
    const groups = new Map<string, Session[]>();
    if (shownGrouping !== "space" || chatList) return groups;
    for (const s of unpinned) {
      if (!isAtsTaskSession(s)) continue;
      const rows = groups.get(s.machine_id);
      if (rows) rows.push(s);
      else groups.set(s.machine_id, [s]);
    }
    return groups;
  }, [unpinned, shownGrouping, chatList]);
  const { spaces, loose } = useMemo(() => {
    const built = buildSpaces(atsByMachine.size ? unpinned.filter((s) => !isAtsTaskSession(s)) : unpinned, machines);
    const placed = { spaces: built.spaces.map((sp) => ({ ...sp, sessions: [...sp.sessions].sort(rowOrder) })), loose: [...built.loose].sort(rowOrder) };
    return byUpdate ? activity.projectsByUpdate(placed) : smartTrees ? smartTrees.projects(placed) : priority ? priority.projects(placed) : placed;
  }, [unpinned, machines, rowOrder, byUpdate, activity, smartTrees, priority, atsByMachine]);
  const groups = useMemo(() => {
    if (shownGrouping === "space" || shownGrouping === "repo" || shownGrouping === "machine") return [];
    return buildAgentGroups(unpinned, machines, "state", mutes, undefined, heldOrder);
  }, [unpinned, machines, shownGrouping, mutes, heldOrder]);
  const loadingPreview = !loaded && !chatList && !filtered && !hubUnreachable && !listError && previewListed.length > 0;
  const listNote = snapshot ? null : hubUnreachable ? <p className="px-2 py-1 text-xs leading-normal text-ink-3">{t("sidebar.agents_offline")}</p>
    : !loaded && listError ? <ListError text={agentsReadFailed(listError)} onRetry={retryFullAgentSessions} />
    : shownGrouping === "repo" && !chatList && agentRepos.error ? (
      agentRepos.error.chunk
        ? <ListError text={t("pageboundary.chunk_title")} action={t("pageboundary.reload")} onRetry={reloadPage} />
        : <ListError text={agentsReadFailed(agentRepos.error.message)} onRetry={agentRepos.retry} />
    )
    : (shownGrouping === "repo" && !chatList && !agentRepos.mod) || (!loaded && every.length === 0) ? <ListLoading className="py-1" />
    : null;
  const repoMachines = useMemo(() => {
    if (shownGrouping !== "repo" || !agentRepos.mod) return [];
    const built = agentRepos.mod.buildRepoMachineTree(unpinned, machines, { ...catalog, hiddenSources: botmuxHidden ? ["botmux"] : undefined, navigationSessions: [...shown, ...pinnedAgents.filter((p) => !shown.includes(p))], hideEmpty: filtered, showEmptyWorkspaces, compareSessions: rowOrder, atsGroup: true });
    const sorted = byUpdate ? activity.repoMachinesByUpdate(built) : smartTrees ? smartTrees.repoMachines(built) : priority ? priority.repoMachines(built) : built;
    return agentRepos.mod.groupRepoProjects(sorted, !byUpdate && !smartTrees && !priority);
  }, [unpinned, machines, shownGrouping, agentRepos.mod, catalog, shown, pinnedAgents, filtered, showEmptyWorkspaces, botmuxHidden, rowOrder, byUpdate, activity, smartTrees, priority]);
  const machineTree = useMemo(() => {
    if (shownGrouping !== "machine") return [];
    const built = buildMachineTree(machines, unpinned, {
      pins,
      hideEmpty: filtered,
      keepMachine: visibleShellTrees ? (id) => Boolean(visibleShellTrees[id]?.length) : undefined,
      atsGroup: true,
    }).filter((m) => m.sessions.length > 0 || !omittedBotMachines?.has(m.machine.id) || Boolean(visibleShellTrees?.[m.machine.id]?.length));
    return byUpdate ? activity.machineTreeByUpdate(built) : smartTrees ? smartTrees.machineTree(built) : priority ? priority.machineTree(built) : built;
  }, [shownGrouping, machines, unpinned, pins, filtered, visibleShellTrees, omittedBotMachines, byUpdate, activity, smartTrees, priority]);
  const unreadShown = filter === "unread" ? unreadOf(shown) : [];
  const unreadLive = useMemo(
    () => unreadOf(live.filter((s) => !isMuted(s, mutes) && !quietUnread(s))),
    [live, mutes],
  );
  const filterInputs = useRef({ live, mutes, needsSeen });
  useLayoutEffect(() => { filterInputs.current = { live, mutes, needsSeen }; }, [live, mutes, needsSeen]);
  const choose = useCallback((f: AgentFilter) => {
    sessionAgentFilter = f;
    setFilter(f);
    const hideNext = f === "unread";
    setKept(matchingKeys(filterInputs.current.live, f, filterInputs.current.mutes, hideNext));
    releaseAllSeen(filterInputs.current.needsSeen);
    hover(null);
  }, [hover]);
  useReleaseSeenOnScope(dimFilters.machines.join("\u0000"), scope.id, (machineChanged) => {
    if (machineChanged) setKept(new Set());
    releaseAllSeen(filterInputs.current.needsSeen);
  });
  const clearSectionSeen = useCallback((keys: string[]) => {
    releaseSeen(keys);
    setKept((cur) => removeKept(cur, keys));
    hover(null);
  }, [hover]);
  const [rowMenu, setRowMenu] = useState<{ s: Session; anchor: HTMLElement; at?: MenuAt; readSource?: () => Session | undefined } | null>(null);
  const [spaceMenu, setSpaceMenu] = useState<{ sp: Space; anchor: HTMLElement; at?: MenuAt; fold?: MenuNode["fold"] } | null>(null);
  const [nodeMenu, setNodeMenu] = useState<{ node: MenuNode; at: MenuAt; header?: string } | null>(null);
  const [renaming, setRenaming] = useState<Session | null>(null);
  const [renamingSpace, setRenamingSpace] = useState<Session | null>(null);
  const [deleting, setDeleting] = useState<Session | null>(null);
  const [snoozing, setSnoozing] = useState<Session | null>(null);
  const archives = useStore((s) => s.features.includes(AGENT_ARCHIVES_FEATURE)) && agentsPlacement.showArchives;
  const [confirmSeen, setConfirmSeen] = useState<{ list: Session[]; release?: Session[] } | null>(null);
  const onRowMenu = useCallback<RowMenuFn>((s, anchor, at, readSource) => setRowMenu((m) => (!at && m?.anchor === anchor ? null : { s, anchor, at, readSource })), []);
  const spaceClose = useStore((s) => s.features.includes(SPACE_CLOSE_FEATURE));
  const onSpaceMenu = useCallback<SpaceMenuFn>((sp, anchor, at, fold) => setSpaceMenu((m) => (!at && m?.anchor === anchor ? null : { sp, anchor, at, fold })), []);
  const onNodeMenu = useCallback<NodeMenuFn>((node, at, header, toggle) => setNodeMenu((m) => (toggle && m?.at.anchor && m.at.anchor === at.anchor ? null : { node, at, header })), []);
  const snoozeSidebarPlacement = projectSidebarAgents(usePublicUIPlacements(), useMedia(PHONE) ? "compact" : "regular");
  const [recentFolded, toggleRecent] = useFolded("recent", true, { holds: holdsRow(recent, activeKey), scope: AGENTS_FOLD });
  const [snoozedFolded, toggleSnoozed] = useFolded("agents-snoozed", true, { holds: holdsRow(snoozedAgents, activeKey), scope: AGENTS_FOLD });
  const [pinnedFolded, togglePinned] = useFolded("agents-pinned", false, { holds: holdsRow(pinnedAgents, activeKey), scope: AGENTS_FOLD });
  const [launchesFolded, toggleLaunches] = useFolded("agents-launching", false, { holds: launches.some((l) => activeKey === sessionRowKey(l.machineId, l.id)), scope: AGENTS_FOLD });
  const [showAllRecent, setShowAllRecent] = useState(false);
  const recentShown = showAllRecent ? recent : firstAndCurrent(recent, 8, (s) => rowKey(s) === activeKey);
  const recentRows = (
    <>
      <WindowedRows items={recentShown} holds={(s) => rowKey(s) === activeKey} render={(s) => {
        const key = sessionRowKey(s.machine_id, s.session_id);
        return <SessionRow key={key} s={s} k={key} reg={reg} hover={hover} active={activeKey === key} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} onMenu={onRowMenu} />;
      }} />
      {recent.length > 8 && (
        /* expands recent sessions preview in place */
        <button type="button" onClick={() => setShowAllRecent((x) => !x)} className="relative z-10 w-full rounded-row px-2 py-1 text-left text-label text-ink-3 hover:text-ink-2 [@media(pointer:coarse)]:min-h-11">
          {showAllRecent ? t("sidebar.show_less") : t("sidebar.show_more", { count: recent.length - recentShown.length })}
        </button>
      )}
    </>
  );
  const [linkTargetSession, setLinkTargetSession] = useState<Session | undefined>();
  const [linkTargetSpace, setLinkTargetSpace] = useState<LinkTargetSpace | undefined>();
  const closeLinkSession = useCallback(() => setLinkTargetSession(undefined), []);
  const closeLinkSpace = useCallback(() => setLinkTargetSpace(undefined), []);
  const closeMarkSeen = useCallback(() => setConfirmSeen(null), []);
  const clearKept = useCallback(() => setKept(new Set()), []);

  const retainedActive = useRef<{ value: ReadonlySet<string> | undefined } | undefined>(undefined);
  if (retainedActive.current === undefined) retainedActive.current = { value: retainedActiveSpaces() };
  const storedActive = retainedActive.current.value;
  const busy = (sp: Space) => sp.sessions.some((s) => {
    const selected = activeKey === rowKey(s);
    if (storedActive === undefined) return !isQuiet(s, mutes, heldOrder) || selected;
    const state = stateOf(s);
    return selected || (!isQuiet(s, mutes, heldOrder) && (state !== "working" || backgroundWaiting(s)));
  });
  const arrangedSpaces = arrangeSpaces(spaces, { pins, mutes, filtered, busy, retainedActive: storedActive });
  useLayoutEffect(() => {
    if (!loaded || filtered || shownGrouping !== "space") return;
    const keys = arrangedSpaces.active.map((sp) => sp.key);
    retainedActive.current = { value: new Set(keys) };
    try {
      const value = JSON.stringify(keys);
      if (sessionStorage.getItem(ACTIVE_SPACES_KEY) !== value) sessionStorage.setItem(ACTIVE_SPACES_KEY, value);
    } catch { /* ignore storage errors */ }
  }, [arrangedSpaces, filtered, shownGrouping, loaded]);
  const { active, idle } = arrangedSpaces;
  const [idleFolded, toggleIdle] = useFolded("idle-spaces", true, { holds: idle.some((sp) => holdsRow(sp.sessions, activeKey)), scope: AGENTS_FOLD });
  useEffect(() => {
    if (!locateReq?.session) return;
    const { machineId, sessionId } = locateReq.session;
    const match = (s: Session) => s.machine_id === machineId && s.session_id === sessionId;
    const inLaunches = launches.some((l) => l.machineId === machineId && l.id === sessionId);
    const inVisible = pinnedAgents.some(match)
      || unpinned.some(match)
      || recent.some(match)
      || inLaunches;
    if (inVisible) return;
    const target = getSession(machineId, sessionId) ?? every.find(match);
    if (target && isOmittedBotHome(target, botHomeKeys)) {
      locateCtx.report(locateReq.id, "missing");
      return;
    }
    const status = resolveAgentsLocateMiss({
      target,
      botmuxExcluded: Boolean(botmuxHidden && target && isBotmux(target)),
      machineExcluded: dimFilters.machines.length > 0 && !dimFilters.machines.includes(machineId) && !inLaunches,
      anyFilter: botmuxHidden || dimActive || filter !== "all" || !localOnly.includeDispatched,
      inRoster: all.some(match) || every.some(match),
      loaded,
      fromSnapshot: Boolean(snapshot),
      listFailed: hubUnreachable || (!loaded && Boolean(listError)) || (shownGrouping === "repo" && !chatList && Boolean(agentRepos.error)),
      listPending: Boolean(listNote),
    });
    if (status) locateCtx.report(locateReq.id, status);
  }, [locateReq, locateCtx, shownGrouping, pinnedAgents, unpinned, recent, launches, every, all, botmuxHidden, loaded, snapshot, listNote, listError, hubUnreachable, chatList, agentRepos.error, dimActive, dimFilters.machines, filter, localOnly.includeDispatched]);
  const filterMenu = useAgentFilterMenu();
  const listButton = useRef<HTMLButtonElement>(null);
  const publicPlacements = usePublicUIPlacements();
  const formFactor = useMedia(PHONE) ? "compact" : "regular";
  const dirPlacements = useMemo(() => {
    const projected = projectAgentsDirectory(publicPlacements, formFactor);
    return activeOnly ? { ...projected, groupingVisibility: "hidden" as const } : projected;
  }, [publicPlacements, formFactor, activeOnly]);
  const foldItem = useGroupFoldItem({ groups: groupsRef, onAction: () => hover(null), flat: chatList });
  const tree = { machines, reg, hover, activeKey, go, mutes, onSpaceMenu, onRowMenu, onNodeMenu, onNavigate, held: engaged, stale: Boolean(snapshot) };
  const listItems = [
    ...(dirPlacements.showFilters || dirPlacements.styleVisibility !== "hidden"
      ? [agentFilterItem(dimFilters, () => filterMenu.openAt(listButton.current))]
      : []),
    ...(foldItem ? [foldItem] : []),
    ...agentListItems({
      archives, hover, onNavigate,
      display: { value: displayValue, sort, rowStyle },
      grouping: dirPlacements.groupingVisibility === "more" ? { groupings: availableGroupings, selection: shownGrouping, onChoose: chooseGroupingOutOfChatList } : undefined,
      showSort: dirPlacements.sortVisibility !== "hidden",
      showStyle: dirPlacements.styleVisibility !== "hidden",
      emptyWorkspaces: shownGrouping === "repo" && !chatList ? { show: showEmptyWorkspaces, onToggle: toggleShowEmptyWorkspacesPref } : undefined,
      includeDispatched: { show: localOnly.includeDispatched, onToggle: localOnly.onToggleIncludeDispatched },
    }),
  ];

  const visibleSelectableSessions = useMemo(() => {
    if (snapshot) return [];
    if (loadingPreview) return previewListed;
    return [
      ...(pinnedFolded ? [] : pinnedAgents),
      ...(chatList ? chatListUnpinned
        : shownGrouping === "space" ? [
            ...[...atsByMachine.values()].flat(),
            ...active.flatMap((sp) => sp.sessions),
            ...(idleFolded ? [] : idle.flatMap((sp) => sp.sessions)),
            ...loose,
          ]
        : unpinned),
      ...(recentFolded ? [] : recent),
    ];
  }, [snapshot, loadingPreview, previewListed, pinnedFolded, pinnedAgents, chatList, chatListUnpinned, shownGrouping, atsByMachine, active, idleFolded, idle, loose, unpinned, recentFolded, recent]);
  const selectionScopeKey = `${scope.id}|${shownGrouping}|${chatList}|${filter}|${botmuxHidden}|${localOnly.includeDispatched}|${JSON.stringify(dimFilters)}`;

  return (
    <div ref={groupsRef}>
      <AgentSelectionScope disabled={Boolean(snapshot)} visibleSessions={visibleSelectableSessions} scopeKey={selectionScopeKey} containerRef={groupsRef} compact>
      {(sel, selectionBar) => (<>
      <SidebarGroup className="mt-1.5" heading={
        <div data-sidebar-agents-controls className="pb-1">
          <div className={cx("group/sec relative flex items-center gap-1 px-1 after:pointer-events-none after:absolute after:inset-x-1 after:bottom-0 after:h-px after:bg-line/70", TITLE_ROW_TOUCH)}>
            <div className="flex min-w-0 flex-1 items-center gap-1.5">
              {agentsPlacement.showPinnedChip && <PinnedAgentsButton onNavigate={onNavigate} sessions={pinnedChipSessions} placementId={NAV_SIDEBAR_AGENTS_PINNED_CHIP} />}
              {dirPlacements.showFilters && <InlineStatusTabs selection={filter} counts={filterTotals} onChoose={choose} />}
            </div>
            <div className="flex shrink-0 items-center gap-0">
              {dirPlacements.groupingVisibility === "pinned" && <GroupingBar groupings={availableGroupings} selection={shownGrouping} onChoose={chooseGroupingOutOfChatList} />}
              {agentsPlacement.showMarkAllSeen && !snapshot && (filter === "unread" ? unreadShown.length : unreadLive.length) > 0 && (
                <MarkSeenButton
                  unreadCount={filterTotals.unread}
                  onMarkAllSeen={() => setConfirmSeen({ list: filter === "unread" ? unreadShown : unreadLive, release: shown })}
                />
              )}
              {dirPlacements.sortVisibility === "pinned" && <QuickSortButton sort={sort} hover={hover} />}
              {agentsPlacement.showDisplay && listItems.length > 0 && <ListMenuButton buttonRef={listButton} open={Boolean(listMenu.anchor || filterMenu.anchor)} onClick={listMenuClick(listMenu, filterMenu)} filter={dirPlacements.showFilters ? { filters: dimFilters, chatList } : undefined} placementId={NAV_SIDEBAR_AGENTS_DISPLAY} />}
              {add && !snapshot && agentsPlacement.showAdd && <AgentsAdd onNewAgent={onNewAgent} onNavigate={onNavigate} className={TITLE_ICON_TOUCH} placementId={NAV_SIDEBAR_AGENTS_ADD} />}
            </div>
          </div>
        </div>
      }>
        {listMenu.anchor && (
          /* menu for projected LocalAgentsTab legacy options */
          <Menu anchor={listMenu.anchor} onClose={listMenu.close} align="right" items={listItems} />
        )}
        <AgentFilterMenuHost menu={filterMenu} filters={dimFilters} onChange={setDimFilters} facets={facets} chatList={chatList} onToggleChatList={toggleChatList} />
        <FoldScope.Provider value={AGENTS_FOLD}>
          <div className={snapshot && !loadingPreview ? "opacity-80" : undefined}>
            {selectionBar}
            {snapshot && !loadingPreview && <SnapshotNote at={snapshot.at} offline={hubUnreachable} />}
            <AgentFilterChips filters={dimFilters} onChange={setDimFilters} facets={facets} plan={searchPlan} />
            <HerdrNotices />
            {!listNote && filtered && shown.length === 0 && pinnedAgents.length === 0 && !visibleShellTrees && (
              <div className="mt-2 flex items-center gap-2 px-2 py-1.5 text-label text-ink-3">
                <span className="min-w-0 flex-1 truncate">{filter !== "all" ? t("sidebar.filter_empty", { filter: AGENT_FILTERS.find((f) => f.key === filter)!.label }) : t("sidebar.no_match")}</span>
                {/* host-protected filter reset when empty */}
                <button type="button" onClick={() => { choose("all"); setDimFilters(DEFAULT_DIMENSION_FILTERS); }} className="touch-hit relative z-10 shrink-0 whitespace-nowrap rounded-control px-1.5 py-0.5 text-label font-medium text-accent-ink hover:bg-hover">{t("sidebar.show_all")}</button>
              </div>
            )}
            {pinnedAgents.length > 0 && (
              <Section title={<span className="flex items-center gap-1"><Icon name="pin" size={10} stroke={2.2} />{t("sidebar.pinned_section")}</span>} folded={pinnedFolded} onToggle={togglePinned} right={<SessionTally sessions={pinnedAgents} folded={pinnedFolded} />}>
                <InGroupFill.Provider value={rowStyle !== "cards"}>
                  <div className={groupFill(rowStyle)}>
                    {pinnedAgents.map((s) => {
                      const key = sessionRowKey(s.machine_id, s.session_id);
                      if (chatList) {
                        return <AgentChatListRow key={key} s={s} k={key} reg={reg} hover={hover} active={activeKey === key} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} pinned mutes={mutes} filters={dimFilters} ctx={evalCtx} onMenu={onRowMenu} />;
                      }
                      return <SessionRow key={key} s={s} k={key} reg={reg} hover={hover} active={activeKey === key} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} onMenu={onRowMenu} />;
                    })}
                  </div>
                </InGroupFill.Provider>
              </Section>
            )}
            {launches.length > 0 && (
              <Section title={t("sidebar.launching")} folded={launchesFolded} onToggle={toggleLaunches} right={<GroupCount n={launches.length} label={t("sidebar.launching_count", { count: launches.length })} />}>
                {launches.map((launch) => {
                  const k = sessionRowKey(launch.machineId, launch.id);
                  return (
                  <NavRow
                    key={k}
                    k={k}
                    reg={reg}
                    hover={hover}
                    active={activeKey === k}
                    to={{ name: "session", mid: launch.machineId, sid: launch.id }}
                    go={go}
                    icon={launch.phase === "failed" ? "retry" : "agent"}
                    agent={launch.phase === "failed" ? undefined : launchDisplayEngine(launch)}
                    label={launch.text || baseName(launch.cwd) || t("sidebar.launch_untitled")}
                    hint={launch.phase === "failed" ? t("sidebar.launch_failed") : t("sidebar.launch_background")}
                  />
                  );
                })}
              </Section>
            )}
            {loadingPreview ? (
              <>
                {listNote}
                <div data-agents-preview className="mt-1 flex flex-col gap-px">
                  <WindowedRows items={previewListed} holds={(s) => rowKey(s) === activeKey} render={(s) => {
                    const key = sessionRowKey(s.machine_id, s.session_id);
                    return <SessionRow key={key} s={s} k={key} reg={reg} hover={hover} active={activeKey === key} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} onMenu={onRowMenu} />;
                  }} />
                </div>
              </>
            ) : listNote ?? (chatList ? (
              <div className="mt-1 flex flex-col gap-1" data-testid="agent-chatlist-section">
                <WindowedRows items={chatListUnpinned} holds={(s) => rowKey(s) === activeKey} render={(s) => {
                  const key = sessionRowKey(s.machine_id, s.session_id);
                  return <AgentChatListRow key={key} s={s} k={key} reg={reg} hover={hover} active={activeKey === key} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} pinned={false} mutes={mutes} filters={dimFilters} ctx={evalCtx} onMenu={onRowMenu} />;
                }} />
              </div>
            ) : shownGrouping === "space" ? (
              <>
                {machines.map((m) => {
                  const rows = atsByMachine.get(m.id);
                  return rows && <AtsSidebarSessions key={m.id} rows={rows} machine={atsByMachine.size > 1 ? machineWithHub(m.id, machines) : undefined} {...tree} />;
                })}
                {active.map((sp) => {
                  const matched = visibleShellTrees?.[sp.machineId]?.filter((ts) => ts.label === sp.name);
                  const online = machines.find((m) => m.id === sp.machineId)?.online !== false;
                  return <SpaceSection key={sp.key} sp={sp} machineName={machines.length > 1 ? machineWithHub(sp.machineId, machines) : undefined} shells={matched?.length ? matched : undefined} online={online} reg={reg} hover={hover} activeKey={activeKey} go={go} pinned={isSpacePinned(sp.machineId, sp.name, pins)} muted={isSpaceMuted(sp, mutes)} onMenu={onSpaceMenu} onRowMenu={onRowMenu} onNodeMenu={onNodeMenu} onNavigate={onNavigate} />;
                })}
                {visibleShellTrees && machines.flatMap((m) =>
                  (visibleShellTrees[m.id] ?? [])
                    .filter((ts) => !active.some((sp) => sp.machineId === m.id && sp.name === ts.label))
                    .map((ts) => (
                      <ShellSpaceSection
                        key={`shell:${m.id}/${ts.host}:${ts.id}`}
                        mid={m.id}
                        online={m.online}
                        sp={ts}
                        machineName={machines.length > 1 ? machineWithHub(m.id, machines) : undefined}
                        reg={reg}
                        hover={hover}
                        activeKey={activeKey}
                        go={go}
                        onNodeMenu={onNodeMenu}
                      />
                    )),
                )}
                {idle.length > 0 && (
                  <Section title={t("sidebar.idle_spaces", { count: idle.length })} folded={idleFolded} onToggle={toggleIdle}>
                    <WindowedRows items={idle.flatMap((sp) => sp.sessions.map((s) => ({ sp, s })))} holds={({ s }) => rowKey(s) === activeKey} render={({ sp, s }) => {
                      const fallback = sp.sessions.length > 1 && tabLabel(s);
                      const key = sessionRowKey(s.machine_id, s.session_id);
                      return <SessionRow key={key} s={s} k={key} reg={reg} hover={hover} active={activeKey === key} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} tabFallback={fallback ? `${sp.name} › ${fallback}` : undefined} onMenu={onRowMenu} />;
                    }} />
                  </Section>
                )}
                {loose.length > 0 && <LooseSection sessions={loose} reg={reg} hover={hover} activeKey={activeKey} go={go} onRowMenu={onRowMenu} />}
              </>
            ) : shownGrouping === "machine" ? machineTree.map((m) => (
              <MachineSection key={m.key} m={m} shells={visibleShellTrees?.[m.machine.id]} {...tree} />
            )) : shownGrouping === "repo" ? (
              repoMachines.map((m) => (
                <RepoMachineSection key={m.key} m={m} flat={repoMachines.length <= 1} machines={machines} reg={reg} hover={hover} activeKey={activeKey} go={go} onRowMenu={onRowMenu} {...workspaceActions} />
              ))
            ) : groups.map((group) => (
              <AgentSection key={group.key} group={group} byTodo={false} reg={reg} hover={hover} activeKey={activeKey} go={go} onRowMenu={onRowMenu} onNavigate={onNavigate} onClearSeen={clearSectionSeen} />
            )))}
            {recent.length > 0 && (
              <Section title={t("sidebar.recent")} folded={recentFolded} onToggle={toggleRecent} right={<GroupCount n={recent.length} label={t("sidebar.agent_count", { count: recent.length })} />}>
                {recentRows}
              </Section>
            )}
            {snoozeSidebarPlacement.showSnoozed && snoozedAgents.length > 0 && (
              <SnoozedAgentsSection
                data-ui-placement={NAV_SIDEBAR_AGENTS_SNOOZED}
                sessions={snoozedAgents}
                folded={snoozedFolded}
                onToggle={toggleSnoozed}
                activeKey={activeKey}
                reg={reg}
                hover={hover}
                go={go}
                onRowMenu={onRowMenu}
              />
            )}
          </div>
        </FoldScope.Provider>
      </SidebarGroup>
      {snapshot && (rowMenu || spaceMenu || nodeMenu) && (
        <SnapshotMenu
          at={nodeMenu?.at ?? (rowMenu ? rowMenu.at ?? { anchor: rowMenu.anchor } : spaceMenu ? spaceMenu.at ?? { anchor: spaceMenu.anchor } : {})}
          onClose={() => { setRowMenu(null); setSpaceMenu(null); setNodeMenu(null); }}
        />
      )}
      {rowMenu && !snapshot && <AgentRowMenu s={rowMenu.s} readSource={rowMenu.readSource} anchor={rowMenu.anchor} at={rowMenu.at} onClose={() => setRowMenu(null)} onRename={setRenaming} onDelete={setDeleting} onCustomSnooze={setSnoozing} onLinkTodo={setLinkTargetSession} onSelectRow={sel.enter} />}
      {spaceMenu && !snapshot && (
        <SpaceMenu
          sp={spaceMenu.sp}
          anchor={spaceMenu.anchor}
          at={spaceMenu.at}
          fold={spaceMenu.fold}
          byProject={spaceClose && (shownGrouping === "space" || shownGrouping === "machine")}
          onClose={() => setSpaceMenu(null)}
          onRename={setRenamingSpace}
          onMarkSeen={(list, release) => setConfirmSeen({ list, release })}
          onLinkTodo={(sp) => setLinkTargetSpace({ machineId: sp.machineId, space: sp.name })}
        />
      )}
      {nodeMenu && !snapshot && <NodeMenu node={nodeMenu.node} at={nodeMenu.at} header={nodeMenu.header} onClose={() => setNodeMenu(null)} changed={() => { void refresh().catch(() => {}); void refreshPanes(); }} />}
      {renaming && <RenameDialog open session={renaming} onClose={() => setRenaming(null)} />}
      {renamingSpace && <RenameSpaceDialog open session={renamingSpace} onClose={() => setRenamingSpace(null)} />}
      {deleting && <DeleteSessionDialog open session={deleting} machineName={machineWithHub(deleting.machine_id, machines)} onClose={() => setDeleting(null)} />}
      {snoozing && <SnoozeSessionDialog open session={snoozing} onClose={() => setSnoozing(null)} />}
      <MarkSeenDialog list={confirmSeen?.list ?? null} release={confirmSeen?.release} onClose={closeMarkSeen} onDone={clearKept} />
      <LinkTodoDialog open={Boolean(linkTargetSession)} session={linkTargetSession} onClose={closeLinkSession} />
      <LinkTodoDialog open={Boolean(linkTargetSpace)} space={linkTargetSpace} onClose={closeLinkSpace} />
      </>)}
      </AgentSelectionScope>
    </div>
  );
}

const GroupingBar = memo(function GroupingBar({ groupings, selection, onChoose }: { groupings: readonly { key: AgentGrouping; label: string; short: string }[]; selection: AgentGrouping; onChoose: (g: AgentGrouping) => void }) {
  const menu = useMenu();
  const current = groupings.find((g) => g.key === selection);
  if (groupings.length < 2 || !current) return null;
  const primaryKeys = new Set<AgentGrouping>(["highlights", "machine"]);
  const primary = groupings.filter((g) => primaryKeys.has(g.key));
  const secondary = groupings.filter((g) => !primaryKeys.has(g.key));
  const ordered = [...primary, ...secondary];
  const firstSecondary = secondary[0]?.key;
  const items: MenuItem[] = ordered.map((g) => ({
    key: g.key,
    label: g.label,
    radio: true,
    checked: g.key === selection,
    ...(g.key === firstSecondary && primary.length > 0 ? { divider: true } : {}),
    onSelect: () => onChoose(g.key),
  }));
  return (
    <>
      {/* projected core/agents.directory-grouping trigger */}
      <button
        type="button"
        data-grouping-trigger
        aria-haspopup="menu"
        aria-expanded={Boolean(menu.anchor)}
        aria-label={`${t("sidebar.grouping_header")}: ${current.label}`}
        title={t("sidebar.grouping_header")}
        onClick={menu.open}
        className={cx(GROUPING_TEXT_BTN, menu.anchor && "bg-hover text-ink-2")}
      >
        {current.label}
        <Icon name="chevron" size={10} stroke={2.2} className="shrink-0 opacity-75" />
      </button>
      {menu.anchor && (
        /* projected core/agents.directory-grouping popover menu */
        <Menu anchor={menu.anchor} onClose={menu.close} align="right" width={180} header={t("sidebar.grouping_header")} items={items} />
      )}
    </>
  );
});

const InlineStatusTabs = memo(function InlineStatusTabs({
  selection,
  counts,
  onChoose,
}: {
  selection: AgentFilter;
  counts: FilterCounts;
  onChoose: (f: AgentFilter) => void;
}) {
  const keys = shownFilters(selection, counts);
  const row = useSidewaysRow({ chosen: selection });
  if (keys.length < 2) return null;
  return (
    <div
      ref={row}
      role="radiogroup"
      aria-label={t("sidebar.quick_filters")}
      data-local-status-tabs
      className="flex min-w-0 flex-1 items-center gap-2 overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
    >
      {keys.map((k) => {
        const f = AGENT_FILTERS.find((x) => x.key === k)!;
        const selected = k === selection;
        const n = k === "all" ? undefined : counts[k];
        const countText = n !== undefined && (n > 0 || k === "working") ? n : undefined;
        return (
          /* projected core/agents.directory-filters status tab */
          <button
            key={k}
            type="button"
            role="radio"
            aria-checked={selected}
            data-filter-key={k}
            onClick={() => onChoose(k)}
            className={cx(
              "relative z-10 flex h-7 shrink-0 items-center gap-1 whitespace-nowrap border-b-2 px-0.5 text-label transition-colors",
              selected ? "border-ink font-medium text-ink" : "border-transparent text-ink-3 hover:text-ink-2",
            )}
          >
            <span>{f.label}</span>
            {countText !== undefined && (
              <span className={cx("shrink-0 text-submeta tabular-nums", selected ? "text-ink-2" : "text-ink-3/80")}>
                {countText}
              </span>
            )}
          </button>
        );
      })}
    </div>
  );
});

const MarkSeenButton = memo(function MarkSeenButton({ unreadCount, onMarkAllSeen }: { unreadCount: number; onMarkAllSeen: () => void }) {
  if (unreadCount <= 0) return null;
  return (
    <button
      type="button"
      data-mark-all-seen-inline
      data-ui-placement={NAV_SIDEBAR_AGENTS_MARK_ALL_SEEN}
      onClick={onMarkAllSeen}
      title={markAllSeenLabel(unreadCount)}
      aria-label={markAllSeenLabel(unreadCount)}
      className="touch-hit flex size-6 shrink-0 items-center justify-center rounded-full text-green hover:bg-hover active:scale-[0.96]"
    >
      <Icon name="check" size={13} stroke={2.4} />
    </button>
  );
});

function AgentSection({ group, byTodo, showHost, reg, hover, activeKey, go, onRowMenu, onNavigate, onClearSeen }: { group: AgentGroup; byTodo?: boolean; showHost?: boolean; reg: RegFn; hover: (k: string | null) => void; activeKey: string; go: GoFn; onRowMenu: RowMenuFn; onNavigate?: () => void; onClearSeen?: (keys: string[]) => void }) {
  const { SessionRow } = useSidebarRows();
  const [folded, toggle] = useFolded(group.key, group.folded, { follow: true, holds: holdsRow(group.sessions, activeKey) });
  const row = (s: Session) => {
    const key = sessionRowKey(s.machine_id, s.session_id);
    return <SessionRow key={key} s={s} k={key} reg={reg} hover={hover} active={activeKey === key} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} host={showHost && sessionHost(s) !== "herdr" ? engineName(sessionHost(s)) : undefined} showTodoTag={!byTodo} onMenu={onRowMenu} />;
  };

  const statusInfo = group.todoStatus ? TODO_STATUS_INFO[group.todoStatus as TodoStatus] : undefined;
  const statusTone = statusInfo ? TODO_TONE_CLASS[statusInfo.tone] : "text-ink-3";

  const titleNode = group.todoId ? (
    <span className="flex min-w-0 items-center gap-1.5">
      <Icon name="todo" size={12} stroke={2} className="shrink-0 text-ink-3" />
      <span
        onClick={(e) => {
          e.stopPropagation();
          openTodoFromTag(group.todoId!, navigate, onNavigate);
        }}
        className="truncate normal-case tracking-normal hover:underline hover:text-ink cursor-pointer"
      >
        {group.name}
      </span>
    </span>
  ) : (
    <span className="flex min-w-0 items-center gap-1.5">
      {group.state && <span aria-hidden><StatusMark state={group.state} size="sm" waiting={group.waiting} /></span>}
      <span className="truncate">{group.name}</span>
    </span>
  );

  const heldRows = group.heldSeen ?? [];
  const counted = group.state === "needs_you" ? group.sessions.filter((s) => s.view ? s.view.counted : true).length : Math.max(0, group.sessions.length - heldRows.length);
  const countNode = <GroupCount n={counted} label={t("sidebar.agent_count", { count: counted })} />;
  const rightNode = group.todoStatus ? (
    <span className={cx("text-submeta font-semibold tracking-normal normal-case", statusTone)}>
      {statusInfo?.label}
    </span>
  ) : heldRows.length > 0 && onClearSeen ? (
    <span className="flex shrink-0 items-center gap-1.5">
      <Suspense fallback={null}><ClearSeenButton count={heldRows.length} onClear={() => onClearSeen(heldRows.map(agentKey))} /></Suspense>
      {countNode}
    </span>
  ) : countNode;

  return (
    <Section title={titleNode} folded={folded} onToggle={toggle} right={rightNode}>
      <WindowedRows items={group.sessions} holds={(s) => rowKey(s) === activeKey} render={row} />
    </Section>
  );
}
