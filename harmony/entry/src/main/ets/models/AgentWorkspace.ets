import type { AgentDecisionCard, AgentDecisionQueue } from './AgentDecisionQueue';
import { interactionIsDelegated } from './InteractionDecision';
import type { AgentView } from './AgentViewWire';
import { AgentViewCard, agentViews, displayView, rowView, viewPhase, viewStatusKey } from './AgentViews';
import type { ClientModel } from './ClientModel';
import { SessionRelations, sessionRelations, unavailableSessionSources } from './SessionRelations';
import { ResourceRow, Wire } from './Wire';
import { canArchiveSessionRecord } from './SessionArchive';
import { agentWorktreeEngineKind } from '../core/AgentWorktree';
import type { AgentListAdapter } from '../core/AgentListAdapter';
import { sessionCapabilities } from '../core/Domain';
import { OperationSlot, OperationTicket } from '../core/OperationSlot';
import type { AgentListInput, AgentListRow, AgentListPreferences, CoreAgentListGroup, CoreAgentListProjection } from '../core/AgentListProjection';
import { WorkingPeerOrder } from '../core/WorkingPeerOrder';
import { CoreAgentListAdapter } from '../core/AgentListAdapter';
import { phoneAgentGroups } from './AgentActivityGroups';
import type {
  CloseSpaceTarget,
  SpaceCloseDone,
  SpaceClosePreview,
  SpaceCloseUndone
} from '../core/CloseSpace';
import {
  buildCloseSpaceConfirmRequest,
  buildCloseSpacePreviewRequest,
  buildCloseSpaceUndoRequest,
  describeCloseSpaceError,
  parseSpaceCloseDone,
  parseSpaceClosePreview,
  parseSpaceCloseUndone
} from '../core/CloseSpace';
import type { SideFoldChildrenMeta, SideFoldResult, SideFoldSession, SideRollup, SideUnreadSummary } from '../core/SideFold';
import { FOLDED_AS_SIDE, SESSIONS_SIDE_FOLD_FEATURE, foldSideSessions } from '../core/SideFold';
import type { SessionHistoryLookupRow } from '../core/EngineSwitch';
import { engineSessionKey, engineSwitchHome, historicalEngineSessionKeys, parseEngineHistory } from '../core/EngineSwitch';
import { canMovePinnedIndex, reorderPinnedKeys } from '../core/SupervisionFleet';
import type { OccupiedTerminalOffer } from '../core/OccupiedTerminalClose';
import {
  buildSessionCloseBody,
  parseOccupiedTerminalClose,
  parseOccupiedTerminalOffer
} from '../core/OccupiedTerminalClose';
import { shouldShowBotmuxSessionInAgents } from '../core/BotmuxSettings';
import {
  buildHttpSeenBody,
  buildUnreadPromoteBody,
  buildUnreadPromotePath,
  canPromoteUnreadRow,
  canUnpromoteUnreadRow,
  isProjectedAgentIntroducedRow,
  isQuietUnreadRow
} from '../core/UnreadQuietRules';
import {
  filterActiveTerminalAgents,
  type ActiveTerminalAgentInput,
  type ActiveTerminalMachineInput
} from '../core/NativeTemplates';
import { machineOnline } from './MachineDashboard';

const AGENT_GROUPINGS: string[] = ['repo','space','todo','state','machine','app','recent','direction'];
export const agentGroupingLabels: Record<string,string> = {
  'repo':'agent_group_repo', 'space':'agent_group_space', 'todo':'agent_group_todo', 'state':'agent_group_state',
  'machine':'agent_group_machine', 'app':'agent_group_app', 'recent':'agent_group_recent', 'direction':'agent_group_direction'
};

interface AgentRepository {
  call(path: string, method?: string, body?: Record<string, Object>, operationId?: string, admit?: () => boolean,
    completedAsAck?: boolean, acknowledged?: (reply: Record<string, Object>) => boolean): Promise<Record<string, Object>>;
}

interface AgentOwnerSnapshot {
  root: ClientModel;
  rootScope: string;
  rootGeneration: number;
  rootPairing: number;
  revision: number;
  client: ClientModel;
  repo: AgentRepository;
  generation: number;
  pairing: number;
  scope: string;
  viewScope: string;
  manager: string;
  rowKey: string;
  rowGroup: string;
  rowTarget: string;
  actionEpoch: number;
  writing?: boolean;
}

export interface AgentEndIntent {
  readonly root: ClientModel;
  readonly owner: ClientModel;
  readonly row: ResourceRow;
  readonly action: 'close' | 'delete';
  readonly machine: string;
  readonly cwd: string;
  readonly engine: string;
  readonly current: (afterEnd: boolean) => boolean;
  readonly release: () => void;
}

interface AgentArchiveTarget {
  readonly snapshot: AgentOwnerSnapshot;
  readonly machine: string;
  readonly session: string;
  readonly path: string;
}

export interface AgentArchiveBatch {
  readonly count: number;
  readonly run: () => Promise<AgentArchiveReceipt>;
}

interface AgentArchiveReceipt {
  readonly count: number;
  readonly error: string;
  readonly undo?: AgentArchiveBatch;
}

export class WorkspaceSideFold {
  readonly listedRows: ResourceRow[];
  readonly result: SideFoldResult;
  readonly sideRowsByParent: Map<string, ResourceRow[]>;
  readonly rollupsByParent: Map<string, SideRollup>;
  readonly unreadByParent: Map<string, SideUnreadSummary>;
  readonly homeRowByChildKey: Map<string, ResourceRow>;

  constructor(
    listedRows: ResourceRow[],
    result: SideFoldResult,
    sideRowsByParent: Map<string, ResourceRow[]>,
    rollupsByParent: Map<string, SideRollup>,
    unreadByParent: Map<string, SideUnreadSummary>,
    homeRowByChildKey: Map<string, ResourceRow>
  ) {
    this.listedRows = listedRows;
    this.result = result;
    this.sideRowsByParent = sideRowsByParent;
    this.rollupsByParent = rollupsByParent;
    this.unreadByParent = unreadByParent;
    this.homeRowByChildKey = homeRowByChildKey;
  }
}

interface PreparedAgentRows {
  listed: ResourceRow[];
  fold: WorkspaceSideFold | undefined;
  sideFoldGroups: Set<string>;
}

@ObservedV2
export class AgentWorkspaceGroup {
  id: string = '';
  machineId: string = '';
  machineName: string = '';
  repositoryPath: string = '';
  repositoryName: string = '';
  worktreePath: string = '';
  worktreeName: string = '';
  branch: string = '';
  showMachine: boolean = false;
  showRepository: boolean = false;
  showWorktree: boolean = false;
  folded: boolean = false;
  parent: string = '';
  stateCounts: Record<string, Object> = {};
  spoken: string = '';
  totalRowCount: number = 0;
  memberIds: string[] = [];
  heldSeenIds: string[] = [];
  rows: ResourceRow[] = [];
  presentation: string = '';
  titleKey: string = '';
  subtitle: string = '';
  firstProject: boolean = false;
  lastProject: boolean = false;
  capped: boolean = false;

  constructor(id: string, machineId: string, machineName: string, repositoryPath: string, repositoryName: string,
    worktreePath: string, worktreeName: string, branch: string, rows: ResourceRow[] = []) {
    this.id = id; this.machineId = machineId; this.machineName = machineName; this.repositoryPath = repositoryPath;
    this.repositoryName = repositoryName; this.worktreePath = worktreePath; this.worktreeName = worktreeName;
    this.branch = branch; this.rows = rows; this.totalRowCount = rows.length;
  }
}

/** The Needs you section above every grouping but By Status, which has its own (DESIGN_SYSTEM 3.4). */
export const NEEDS_GROUP: string = 'state/needs';
const STATE_COUNT_KEYS: string[] = ['needs_you', 'error', 'working', 'unread', 'idle'];
/** Groups Collapse All leaves open (DESIGN_SYSTEM 3.4). */
const STAYS_OPEN: string[] = [NEEDS_GROUP];

/** A section By To-do or By Direction draws, as Collapse All / Expand All see it. */
export interface FoldableSection { key: string; folded: boolean; }

function segment(value: string): string { return encodeURIComponent(value); }
function rowSession(row: ResourceRow): string { return row.session || Wire.text(row.readData(), 'session_id') || row.id; }
function rowMachine(row: ResourceRow): string { return row.machine || Wire.text(row.readData(), 'machine_id'); }
interface SeenJob { key: string; path: string; body: Record<string, Object>; observedAt: string; snapshot: AgentOwnerSnapshot; }
interface SeenJobOutcome { error?: Error; stale: boolean; }
interface QuietUnreadFlags { anyQuiet: boolean; broad: boolean; }

function toEpochMs(value: string): number {
  const trimmed = (value || '').trim();
  if (!trimmed) return NaN;
  const parsed = Date.parse(trimmed);
  return Number.isFinite(parsed) ? parsed : NaN;
}

/** A copy of a row in a new state; seen also ends Just finished. */
function seenRow(item: ResourceRow, state: string): ResourceRow {
  const next = item.copy(), data = next.data();
  if (state === 'idle') {
    const work = Wire.object(data, 'work');
    if (Wire.bool(work, 'just_finished')) { work['just_finished'] = false; data['work'] = work; }
  }
  data['state'] = state; next.raw = JSON.stringify(data); next.state = state; return next;
}

function rowKey(row: ResourceRow): string { return JSON.stringify(row.group ? [row.group, row.kind, row.manager, rowMachine(row), rowSession(row)] : [row.kind, row.manager, rowMachine(row), rowSession(row)]); }
function rowSpaceKey(row: ResourceRow, space?: string): string {
  const name = space ?? Wire.text(row.readData(), 'space_name');
  return name ? rowMachine(row) + '/' + name : '';
}
export function coreRowId(row: ResourceRow): string {
  const scope = row.group ? row.group + '|' : '';
  const machine = rowMachine(row), session = rowSession(row);
  return scope + (row.manager ? row.manager + '|' + machine + '|' + session : machine + '/' + session);
}
function stringsFrom(value: Record<string, Object>, key: string, optional: boolean = false): string[] {
  if (!Wire.has(value, key) && optional) return [];
  const item = value[key];
  if (!Array.isArray(item)) throw new Error('invalid_preferences');
  const values = item as Object[];
  if (values.some((part: Object) => typeof part !== 'string')) throw new Error('invalid_preferences');
  return values.map((part: Object) => part as string);
}
function removeKey(values: string[], key: string): string[] { return values.filter((value: string) => value !== key); }
function toggleKey(values: string[], key: string): string[] {
  return values.includes(key) ? removeKey(values, key) : values.concat([key]);
}

class AgentPreferences {
  pinsSpaces: string[] = []; pinsSessions: string[] = [];
  mutesSpaces: string[] = []; mutesSessions: string[] = []; mutesAllowed: string[] = [];
}

/** Native Agents list state and the hub's pins, mutes, and read receipts. */
@ObservedV2
export class AgentWorkspace {
  @Trace groups: AgentWorkspaceGroup[] = [];
  @Trace unpinnedRows: ResourceRow[] = [];
  /** The quick filters' counts, before the filter narrows the list; Needs you counts the section's rows. */
  @Trace counts: Record<string, number> = {};
  @Trace unreadShownRows: ResourceRow[] = [];
  @Trace agentIntroducedUnreadCount: number = 0;
  @Trace revealAgentIntroducedUnread: boolean = false;
  @Trace quickFilter: string = 'all';
  @Trace filterCounts:Record<string,Object> = {};
  @Trace groupingMode: string = 'state';
  @Trace machineFilter: string = '';
  @Trace machineFilterName: string = '';
  @Trace currentHubOnly: boolean = false;
  @Trace search: string = '';
  @Trace history: boolean = false;
  @Trace selectedKey: string = '';
  @Trace loading: boolean = false;
  @Trace busy: boolean = false;
  @Trace error: string = '';
  @Trace sessionEndSignal: number = 0;
  @Trace terminalCloseOffers: Map<string, OccupiedTerminalOffer> = new Map();
  @Trace lastCloseMessage: string = '';
  @Trace pinsSpaces: string[] = [];
  @Trace pinsSessions: string[] = [];
  @Trace mutesSpaces: string[] = [];
  @Trace mutesSessions: string[] = [];
  @Trace mutesAllowed: string[] = [];
  @Trace keepSeenUnread: boolean = false;
  @Trace keptSeenCount: number = 0;
  @Trace heldSeenCount: number = 0;
  /**
   * Mirrors iOS `ChatsView.kept` and Web `keep_seen_unread` (#19622): under a quick filter (e.g. Unread),
   * sessions that matched when entering the filter stay in place after being opened/read so the reader can step through sequentially.
   */
  private filterKept: string[] = [];
  private retainedKeptByScope: Map<string, string[]> = new Map();
  private seenThisVisit: Map<string, string> = new Map();
  private shownUnseenThisVisit: Map<string, string> = new Map();

  private client: ClientModel | undefined;
  @Trace private preferences: Map<string, AgentPreferences> = new Map();
  private owner: string = '';
  private scope: string = '';
  private viewScope: string = '';
  private revision: number = 0;
  private actionEpoch: number = 0;
  private readonly operation = new OperationSlot((busy: boolean): void => { this.busy = busy; });
  private operationOwner?: AgentOwnerSnapshot;
  private batchOwnerCheck?: () => void;
  private endListener?: () => void;
  private readonly preferenceReads: Map<string, AgentOwnerSnapshot> = new Map();

  private beginAction(snapshot: AgentOwnerSnapshot): OperationTicket {
    this.operationOwner = snapshot;
    this.batchOwnerCheck = undefined;
    snapshot.writing = true;
    return this.operation.begin();
  }

  private finishAction(ticket: OperationTicket): void {
    if (!this.operation.owns(ticket)) return;
    this.operationOwner = undefined;
    this.batchOwnerCheck = undefined;
    this.operation.finish(ticket);
  }

  private beginBatchAction(check: () => void): OperationTicket {
    this.operationOwner = undefined;
    this.batchOwnerCheck = check;
    return this.operation.begin();
  }

  private finishBatchAction(ticket: OperationTicket, check: () => void): void {
    if (this.batchOwnerCheck === check) this.batchOwnerCheck = undefined;
    if (!this.operation.owns(ticket)) return;
    this.operationOwner = undefined;
    this.operation.finish(ticket);
  }

  revokeRowActions(): void {
    this.actionEpoch++;
    this.operationOwner = undefined;
    const check = this.batchOwnerCheck;
    this.batchOwnerCheck = undefined;
    this.operation.invalidate();
    check?.();
    this.endListener?.();
    this.sessionEndSignal++;
    this.terminalCloseOffers = new Map();
    this.lastCloseMessage = '';
  }
  private supervisorQueue: AgentDecisionQueue | undefined;
  @Trace relations: SessionRelations = new SessionRelations([]);
  @Trace sideFold: WorkspaceSideFold | undefined = undefined;
  @Trace expandedFamilies: Set<string> = new Set<string>();
  @Trace private searchFamilyHits: Set<string> | undefined = undefined;
  sideUnreadSummary(row: ResourceRow): SideUnreadSummary | undefined {
    return this.sideFold?.unreadByParent.get(row.key());
  }
  sideRowsFor(row: ResourceRow): ResourceRow[] {
    return this.sideFold?.sideRowsByParent.get(row.key()) || [];
  }
  sideRollupFor(row: ResourceRow): SideRollup {
    return this.sideFold?.rollupsByParent.get(row.key()) || { sides: 0, working: 0, needsYou: 0, unread: 0 };
  }
  sideFoldHome(row: ResourceRow): ResourceRow {
    return this.sideFold?.homeRowByChildKey.get(row.key()) || row;
  }
  resolveEngineHome(row: ResourceRow): ResourceRow {
    const sid = rowSession(row), m = rowMachine(row);
    if (!sid || !m) return row;
    const lookup: SessionHistoryLookupRow[] = this.latestSourceRows.map((item: ResourceRow): SessionHistoryLookupRow => ({
      group: item.group,
      manager: item.manager,
      machine: rowMachine(item),
      sessionId: rowSession(item),
      engineHistory: parseEngineHistory(item.readData())
    }));
    const home = engineSwitchHome(lookup, m, sid);
    if (!home) return row;
    return this.latestSourceRows.find((item: ResourceRow) =>
      rowMachine(item) === home.machine && rowSession(item) === home.sessionId && item.group === home.group
    ) || row;
  }
  private toSideFoldSession(row: ResourceRow): SideFoldSession {
    const data = row.readData();
    const state = row.state || Wire.text(data, 'state') || 'idle';
    const counted = Wire.text(data, 'counted_state') || state;
    let children: SideFoldChildrenMeta | undefined = undefined;
    if (Wire.has(data, 'children')) {
      const obj = Wire.object(data, 'children');
      children = {
        total: Wire.number(obj, 'total'),
        working: Wire.number(obj, 'working'),
        needsYou: Wire.number(obj, 'needs_you'),
        workers: Wire.number(obj, 'workers'),
        sides: Wire.number(obj, 'sides'),
        sidesWorking: Wire.number(obj, 'sides_working'),
        sidesNeedsYou: Wire.number(obj, 'sides_needs_you'),
        sidesUnread: Wire.number(obj, 'sides_unread')
      };
    }
    const pendingCount = Wire.number(data, 'pending_interactions') || (Array.isArray(data['pending_interactions']) ? (data['pending_interactions'] as Object[]).length : 0);
    const updatedMs = Date.parse(Wire.text(data, 'updated_at'));
    const sinceMs = Date.parse(Wire.text(data, 'state_since'));
    return {
      key: row.key(),
      group: row.group,
      manager: row.manager,
      machineId: rowMachine(row),
      sessionId: rowSession(row),
      title: row.title || Wire.text(data, 'title') || rowSession(row),
      state,
      countedState: counted,
      status: Wire.text(data, 'status'),
      assistant: row.kind === 'conversation' || Wire.bool(data, 'assistant'),
      awaitsReply: Wire.bool(data, 'awaits_reply'),
      waitsInBackground: Wire.bool(data, 'waits_in_background'),
      pendingInteractions: pendingCount,
      updatedAtMs: Number.isFinite(updatedMs) ? updatedMs : 0,
      stateSinceMs: Number.isFinite(sinceMs) ? sinceMs : 0,
      foldedUnder: Wire.text(data, 'folded_under'),
      foldedUnderMachineId: Wire.text(data, 'folded_under_machine_id'),
      foldedAs: Wire.text(data, 'folded_as'),
      foldedSide: Wire.text(data, 'folded_side'),
      parentAgentId: Wire.text(data, 'parent_agent_id'),
      origin: Wire.text(data, 'origin'),
      originRef: Wire.text(data, 'origin_ref'),
      children
    };
  }
  private applyFoldedMetadata(original: ResourceRow, folded: SideFoldSession): ResourceRow {
    const source = original.readData();
    const origState = original.state || Wire.text(source, 'state') || 'idle';
    const origChildren = Wire.object(source, 'children');
    const c = folded.children;
    const childrenChanged = !!c && (
      Wire.number(origChildren, 'sides') !== c.sides ||
      Wire.number(origChildren, 'sides_working') !== c.sidesWorking ||
      Wire.number(origChildren, 'sides_needs_you') !== c.sidesNeedsYou ||
      Wire.number(origChildren, 'sides_unread') !== c.sidesUnread
    );
    if (origState === folded.state && origState === original.state && !childrenChanged) return original;
    const copy = original.copy(original.group, folded.state);
    const data = copy.data();
    data['state'] = folded.state;
    if (c) {
      const childObj = Wire.has(data, 'children') ? Wire.object(data, 'children') : Wire.payload([], []);
      childObj['total'] = c.total;
      childObj['working'] = c.working;
      childObj['needs_you'] = c.needsYou;
      childObj['workers'] = c.workers;
      childObj['sides'] = c.sides;
      childObj['sides_working'] = c.sidesWorking;
      childObj['sides_needs_you'] = c.sidesNeedsYou;
      childObj['sides_unread'] = c.sidesUnread;
      data['children'] = childObj;
    }
    copy.raw = JSON.stringify(data);
    return copy;
  }
  private filterAndFoldAgentRows(rows: readonly ResourceRow[]): PreparedAgentRows {
    const historyLookup: SessionHistoryLookupRow[] = rows.map((row: ResourceRow): SessionHistoryLookupRow => ({
      group: row.group,
      manager: row.manager,
      machine: rowMachine(row),
      sessionId: rowSession(row),
      engineHistory: parseEngineHistory(row.readData())
    }));
    const hiddenHistory = historicalEngineSessionKeys(historyLookup);
    const liveRows = hiddenHistory.size > 0
      ? rows.filter((row: ResourceRow) => {
          const sid = rowSession(row), m = rowMachine(row);
          return !hiddenHistory.has(engineSessionKey(m, sid, row.group, row.manager)) &&
            !hiddenHistory.has(engineSessionKey(m, sid, '', ''));
        })
      : rows.slice();
    const owners = this.client?.directoryOwners() || [];
    const sideFoldGroups = new Set<string>();
    for (const owner of owners) {
      if (owner.features.includes(SESSIONS_SIDE_FOLD_FEATURE)) sideFoldGroups.add(owner.profile.id);
    }
    if (sideFoldGroups.size === 0 && this.client?.features.includes(SESSIONS_SIDE_FOLD_FEATURE)) {
      for (const row of liveRows) sideFoldGroups.add(row.group);
    }
    if (this.history || sideFoldGroups.size === 0) {
      return { listed: liveRows, fold: undefined, sideFoldGroups };
    }
    const rowByKey = new Map<string, ResourceRow>();
    const foldInputs: SideFoldSession[] = [];
    for (const row of liveRows) {
      rowByKey.set(row.key(), row);
      foldInputs.push(this.toSideFoldSession(row));
    }
    const foldRes = foldSideSessions(foldInputs, sideFoldGroups);
    const listed: ResourceRow[] = [];
    const updatedParents = new Map<string, ResourceRow>();
    for (const item of foldRes.listed) {
      const orig = rowByKey.get(item.key);
      if (!orig) continue;
      const next = this.applyFoldedMetadata(orig, item);
      listed.push(next);
      updatedParents.set(item.key, next);
    }
    const sideRowsByParent = new Map<string, ResourceRow[]>();
    foldRes.sidesByParent.forEach((items: SideFoldSession[], parentKey: string) => {
      const sideRows: ResourceRow[] = [];
      for (const s of items) {
        const orig = rowByKey.get(s.key);
        if (orig) sideRows.push(orig);
      }
      sideRowsByParent.set(parentKey, sideRows);
    });
    const homeRowByChildKey = new Map<string, ResourceRow>();
    foldRes.homeByRow.forEach((parentKey: string, childKey: string) => {
      const parentRow = updatedParents.get(parentKey) || rowByKey.get(parentKey);
      if (parentRow) homeRowByChildKey.set(childKey, parentRow);
    });
    const fold = new WorkspaceSideFold(
      listed,
      foldRes,
      sideRowsByParent,
      foldRes.rollupsByParent,
      foldRes.unreadByParent,
      homeRowByChildKey
    );
    return { listed, fold, sideFoldGroups };
  }
  foldedChildren(row: ResourceRow): ResourceRow[] {
    const hits = this.searchFamilyHits;
    const matchChildren = !!hits && !hits.has(coreRowId(row));
    return this.relations.children(row).filter(child => !this.isPinned(child) && (!matchChildren || hits!.has(coreRowId(child))));
  }
  familyExpanded(row: ResourceRow): boolean { return this.expandedFamilies.has(row.key()); }
  hasExpandedFamilies(): boolean { return this.expandedFamilies.size > 0; }
  expandedChildren(row: ResourceRow): ResourceRow[] {
    return this.familyExpanded(row) ? this.foldedChildren(row) : [];
  }
  toggleFamily(row: ResourceRow): void {
    if (!this.foldedChildren(row).length) return;
    const next = new Set(this.expandedFamilies);
    if (!next.delete(row.key())) next.add(row.key());
    this.expandedFamilies = next;
  }
  /** A group's rows with each opened family under its parent; Needs you lists parents only, so no child shows twice. */
  displayRows(group: AgentWorkspaceGroup): ResourceRow[] {
    if ((group.id === NEEDS_GROUP && this.groupingMode !== 'state') || !this.hasExpandedFamilies()) return group.rows;
    const rows: ResourceRow[] = [];
    for (const row of group.rows) {
      rows.push(row);
      if (this.familyExpanded(row)) rows.push(...this.foldedChildren(row));
    }
    return rows;
  }
  private displayViews: Map<ResourceRow, AgentView> = new Map<ResourceRow, AgentView>();
  private sourceRows: ResourceRow[] = [];
  private latestSourceRows: ResourceRow[] = [];
  private externalSelection: ResourceRow | undefined;
  private historyRows: ResourceRow[] = [];
  private historyLoaded: boolean = false;
  private frozenGroups: AgentWorkspaceGroup[] | undefined;
  private readingDetail: boolean = false;
  private openingView: boolean = false;
  private freezeSuppressed: boolean = false;
  private historyRequest: number = 0;
  private persistTimer: number = -1;
  private hubModeLoaded: boolean = false;
  private adapter: AgentListAdapter;
  private defaultGrouping: string;
  private preferredGrouping: string;
  @Trace private supportsTodos: boolean = false;
  @Trace private supportsDirections: boolean = false;
  private readonly standaloneView: boolean;
  private projectRows: ResourceRow[] | undefined;
  constructor(adapter?: AgentListAdapter, defaultGrouping: string = 'state', standaloneView: boolean = true) {
    this.standaloneView = standaloneView; this.hubModeLoaded = !standaloneView;
    this.groupingMode = defaultGrouping;
    this.adapter = adapter || new CoreAgentListAdapter();
    this.defaultGrouping = defaultGrouping;
    this.preferredGrouping = defaultGrouping;
  }
  @Trace private folded: string[] = [];
  private expandedIdle: string[] = [];
  private expandedQuiet: string[] = [];
  private heldSession: string = '';
  includesHub(group: string): boolean {
    const current = this.client?.profile.id;
    return !this.currentHubOnly || !current || !group || current === group;
  }
  private shownOwners(client: ClientModel): ClientModel[] {
    return client.directoryOwners().filter((owner: ClientModel) => this.includesHub(owner.profile.id));
  }
  historySupported(): boolean {
    return !!this.client && this.shownOwners(this.client).some((owner: ClientModel) => owner.features.includes('agent_session_archives'));
  }
  rowOnline(row: ResourceRow): boolean { return this.ownerFor(row)?.connected === true; }
  hasRows(): boolean { return this.groups.some((group: AgentWorkspaceGroup) => group.totalRowCount > 0); }
  /** No list has arrived yet, from the Hub or a launch snapshot: no rows means "not known yet", not "none". */
  awaitingSource(): boolean {
    return !this.history && !!this.client && !this.client.sessionsReady && !this.client.directoryReady;
  }
  /** Why an unknown list stays unknown: the owner's connection error, '' while it is still connecting. */
  sourceProblem(): string {
    if (!this.awaitingSource() || !this.client || this.client.connected || !this.client.error) return '';
    return this.client.error === 'offline' ? 'hub_unreachable' : this.client.error;
  }
  /** Each row on screen once, though Needs you repeats a row from its group. */
  visibleRows(): ResourceRow[] {
    const rows: ResourceRow[] = [], seen = new Set<string>();
    const add = (row: ResourceRow): void => { const key = rowKey(row); if (!seen.has(key)) { seen.add(key); rows.push(row); } };
    this.groups.forEach((group: AgentWorkspaceGroup) => { if (group.id !== NEEDS_GROUP) this.displayRows(group).forEach(add); });
    this.groups.forEach((group: AgentWorkspaceGroup) => { if (group.id === NEEDS_GROUP) this.displayRows(group).forEach(add); });
    return rows;
  }
  isSelected(row: ResourceRow): boolean { return this.selectedKey === rowKey(row); }
  rowMetadata(row: ResourceRow): string[] {
    const data = row.data(), machineId = rowMachine(row);
    const path = row.path || Wire.text(data, 'worktree') || Wire.text(data, 'repo_root') || Wire.text(data, 'cwd');
    const owner = this.ownerFor(row);
    const machine = machineId ? owner?.machineName(machineId) || machineId : '';
    const identity = this.client ? [this.client.groupName(row), row.manager].filter((value: string) => !!value).join(' · ') : '';
    const shortPath = path && this.client ? this.client.shortPath(path) : path;
    const state = row.state || Wire.text(data, 'status');
    const content = Wire.text(data, 'last_text') || row.detail;
    return [identity, machine, shortPath, state, content];
  }

  listMetadata(row: ResourceRow): string[] {
    const metadata = this.rowMetadata(row);
    const machineId = rowMachine(row);
    return [this.client?.groupName(row) || '', metadata[1] === machineId ? '' : metadata[1], metadata[3], metadata[4]];
  }

  isBoundTo(client: ClientModel): boolean {
    return this.client === client && this.scope === client.scope() && this.owner === client.profile.manager;
  }

  async open(client: ClientModel, readingDetail: boolean = false): Promise<void> {
    const revision = ++this.revision;
    this.client = client; this.scope = client.scope(); this.owner = client.profile.manager;
    this.viewScope = JSON.stringify([this.scope, this.owner]);
    this.revokeRowActions();
    this.preferenceReads.clear();
    this.openingView = true; this.loading = true; this.error = '';
    this.workingOrder = undefined; this.expandedFamilies = new Set<string>(); this.searchFamilyHits = undefined; this.relations = new SessionRelations([]);
    this.externalSelection = undefined; this.groups = []; this.sourceRows = []; this.latestSourceRows = []; this.projectRows = undefined; this.historyRows = []; this.historyLoaded = false; this.frozenGroups = undefined;
    this.supervisorQueue = undefined;
    this.quickFilter = 'all'; this.filterCounts = {}; this.unpinnedRows = []; this.unreadShownRows = [];
    this.agentIntroducedUnreadCount = 0; this.revealAgentIntroducedUnread = false;
    this.keepSeenUnread = client.keepSeenUnread === true;
    this.filterKept = this.keepSeenUnread ? (this.retainedKeptByScope.get(this.viewScope) || []).slice() : [];
    this.keptSeenCount = 0;
    this.resetVisitSeen();
    this.preferredGrouping = this.defaultGrouping; this.groupingMode = this.resolvedGrouping();
    this.supportsTodos = false; this.supportsDirections = false;
    this.machineFilter = ''; this.machineFilterName = ''; this.search = ''; this.history = false; this.selectedKey = '';
    this.readingDetail = false; this.freezeSuppressed = false;
    this.preferences = new Map<string, AgentPreferences>(); this.pinsSpaces = []; this.pinsSessions = []; this.mutesSpaces = []; this.mutesSessions = []; this.mutesAllowed = [];
    try {
      const values = await Promise.all([this.standaloneView ? client.loadView('agent-workspace') : Promise.resolve(''), this.hubModeLoaded ? Promise.resolve('') : client.loadView('agent-hub-mode')]);
      if (!this.loadCurrent(client, revision)) return;
      const saved = Wire.parse(values[0]);
      if (!this.hubModeLoaded) { this.currentHubOnly = values[1] === 'current'; this.hubModeLoaded = true; }
      this.quickFilter = ['all', 'needsYou', 'unread', 'working', 'backgroundWaiting', 'feishu', 'terminal'].includes(Wire.text(saved, 'quick')) ? Wire.text(saved, 'quick') :
        (Wire.text(saved, 'quick') === 'needs_you' ? 'needsYou' : 'all');
      const storedGrouping = Wire.text(saved,'grouping');
      this.preferredGrouping = AGENT_GROUPINGS.includes(storedGrouping) ? storedGrouping : this.defaultGrouping;
      this.groupingMode = this.resolvedGrouping();
      const savedMachine = Wire.text(saved, 'machine');
      this.machineFilter = this.machineForShownHub(savedMachine);
      this.machineFilterName = this.machineFilter ? Wire.text(saved, 'machine_name') : ''; this.search = Wire.text(saved, 'search');
      this.history = Wire.bool(saved, 'history');
      if (this.history && client.connected && !this.historySupported()) this.history = false;
      this.selectedKey = Wire.text(saved, 'selected');
      this.folded = Wire.strings(saved, 'folded'); this.expandedIdle = Wire.strings(saved, 'expanded_idle');
      this.expandedQuiet = Wire.strings(saved, 'expanded_quiet');
      if (this.machineFilter !== savedMachine) this.saveViewLater();
      this.latestSourceRows = this.history ? this.historyRows.slice() : this.rowsForClient(client);
      this.syncSelected(client);
      this.rebuild();
      this.setReadingDetail(readingDetail);
      if (client.connected) {
        await client.refreshDirectory();
        if (!this.loadCurrent(client, revision)) return;
        this.latestSourceRows = this.history ? this.historyRows.slice() : this.rowsForClient(client); this.rebuild();
        await this.refreshDirectoryPreferences(client, revision);
        if (!this.loadCurrent(client, revision)) return;
        if (this.history) await this.loadHistory(client, revision);
      }
    } catch (failure) {
      if (this.loadCurrent(client, revision)) this.fail(failure as Error);
    } finally {
      if (this.loadCurrent(client, revision)) { this.openingView = false; this.loading = false; this.rebuild(); }
    }
  }

  hide(): void {
    if (this.keepSeenUnread && this.viewScope && this.filterKept.length > 0) {
      this.retainedKeptByScope.set(this.viewScope, this.filterKept.slice());
    } else if (this.viewScope) {
      this.retainedKeptByScope.delete(this.viewScope);
    }
    this.workingOrder = undefined; this.expandedFamilies = new Set<string>(); this.searchFamilyHits = undefined; this.relations = new SessionRelations([]);
    this.supervisorQueue = undefined; this.displayViews.clear();
    this.projectRows = undefined;
    this.filterCounts = {}; this.unpinnedRows = []; this.unreadShownRows = []; this.agentIntroducedUnreadCount = 0; this.filterKept = []; this.keptSeenCount = 0; this.resetVisitSeen();
    this.revision++; this.openingView = false; this.client = undefined; this.groups = []; this.sourceRows = []; this.latestSourceRows = []; this.historyRows = []; this.historyLoaded = false;
    this.frozenGroups = undefined; this.readingDetail = false;
    this.revokeRowActions();
    this.preferenceReads.clear();
    if (this.persistTimer !== -1) clearTimeout(this.persistTimer);
    this.persistTimer = -1;
  }

  update(client: ClientModel, readingDetail: boolean = this.readingDetail): void {
    const nextScope = JSON.stringify([client.scope(), client.profile.manager]);
    if (this.client !== client || this.viewScope !== nextScope) {
      this.open(client, readingDetail).catch(() => undefined);
      return;
    }
    const operationOwner = this.operationOwner;
    if (operationOwner && (!this.ownerActive(operationOwner) || !client.directoryOwners().includes(operationOwner.client))) {
      this.revokeRowActions();
    }
    this.batchOwnerCheck?.();
    this.endListener?.();
    this.sessionEndSignal++;
    const nextKeep = client.keepSeenUnread === true;
    if (nextKeep !== this.keepSeenUnread) {
      this.keepSeenUnread = nextKeep;
      if (!nextKeep) {
        this.filterKept = [];
        this.keptSeenCount = 0;
        this.resetVisitSeen();
        if (this.viewScope) this.retainedKeptByScope.delete(this.viewScope);
      }
    }
    if (this.history && client.connected && !this.historySupported()) {
      this.history = false; this.latestSourceRows = this.rowsForClient(client); this.saveViewLater();
    }
    this.syncSelected(client);
    this.setReadingDetail(readingDetail);
    this.latestSourceRows = this.history ? this.historyRows.slice() : this.rowsForClient(client);
    this.rebuild();
  }

  async refresh(client: ClientModel): Promise<void> {
    const nextScope = JSON.stringify([client.scope(), client.profile.manager]);
    if (this.client !== client || this.viewScope !== nextScope) { await this.open(client, this.readingDetail); return; }
    this.resetVisitSeen();
    this.filterKept = []; this.keptSeenCount = 0;
    if (this.viewScope) this.retainedKeptByScope.delete(this.viewScope);
    this.update(client, this.readingDetail);
    const snapshot = this.capture(client);
    if (!snapshot) return;
    try {
      await client.refreshDirectory();
      if (!this.ownerActive(snapshot)) return;
      this.latestSourceRows = this.history ? this.historyRows.slice() : this.rowsForClient(client); this.rebuild();
      await this.refreshDirectoryPreferences(client, this.revision);
      if (this.history) await this.loadHistory(client, this.revision);
    } catch (failure) { if (this.ownerActive(snapshot)) this.fail(failure as Error); }
  }

  setReadingDetail(value: boolean): void {
    if (value === this.readingDetail) return;
    if (value) {
      this.rebuild();
      this.readingDetail = true;
      this.freezeSuppressed = false;
      if (this.sourceReady() || this.groups.length > 0) {
        this.frozenGroups = this.copyGroups(this.groups);
      }
    } else {
      this.readingDetail = false;
      this.heldSession = '';
      this.freezeSuppressed = false;
      this.frozenGroups = undefined;
      this.rebuild();
    }
  }

  setSearch(value: string): void {
    this.releaseFreeze(); this.filterKept = []; this.search = value; this.rebuild(); this.refreezeAfterFilter(); this.saveViewLater();
  }

  private compactDisplay:boolean=false;
  private runningTerminalOnly:boolean=false;
  setCompactDisplay(value:boolean):void {
    if(this.compactDisplay===value)return;
    this.compactDisplay=value;this.rebuild();
  }
  setRunningTerminalOnly(value:boolean):void {
    if (this.runningTerminalOnly === value) return;
    this.releaseFreeze();
    this.runningTerminalOnly = value;
    this.groupingMode = this.resolvedGrouping();
    this.rebuild();
    this.refreezeAfterFilter();
  }

  clearSeenCount(): number {
    return this.quickFilter === 'unread' ? Math.max(this.keptSeenCount, this.heldSeenCount) : this.heldSeenCount;
  }

  releaseSeen(): void { this.clearFilterKept(); }

  private resetVisitSeen(): void {
    this.seenThisVisit.clear();
    this.shownUnseenThisVisit.clear();
    this.heldSession = '';
    this.heldSeenCount = 0;
  }

  private rowUnseenPlace(row: ResourceRow): string {
    const v = rowView(row);
    if (v) {
      if (v.phase === 'done') {
        if (v.reason?.kind === 'unseen') return 'unread';
        if (v.reason?.kind === 'asks' && v.reason.unseen === true) return 'unread';
        if (v.reason?.kind === 'just_finished') return 'just_finished';
      }
      return '';
    }
    if (row.state === 'unread') return 'unread';
    const data = row.data();
    if (row.state === 'idle' && Wire.bool(Wire.object(data, 'work'), 'just_finished')) return 'just_finished';
    return '';
  }

  private heldSeenPayload(): Record<string, string> {
    const out: Record<string, string> = {};
    this.seenThisVisit.forEach((place: string, id: string) => { out[id] = place; });
    if (this.heldSession && !out[this.heldSession]) out[this.heldSession] = 'unread';
    return out;
  }

  /** Resets quick-filter kept rows and visit-held seen rows (e.g. pull-to-refresh, Clear seen, or reselecting active chip). */
  clearFilterKept(): void {
    if (this.viewScope) this.retainedKeptByScope.delete(this.viewScope);
    const hadAny = this.filterKept.length > 0 || this.seenThisVisit.size > 0 || !!this.heldSession || this.heldSeenCount > 0;
    if (!hadAny) return;
    this.filterKept = [];
    this.keptSeenCount = 0;
    this.resetVisitSeen();
    this.rebuild();
  }

  setQuickFilter(value: string): void {
    if (!['all', 'needsYou', 'working', 'unread', 'backgroundWaiting', 'feishu', 'terminal'].includes(value)) return;
    if (value !== 'unread') this.revealAgentIntroducedUnread = false;
    this.releaseFreeze(); this.filterKept = []; this.keptSeenCount = 0; this.resetVisitSeen();
    if (this.viewScope) this.retainedKeptByScope.delete(this.viewScope);
    this.quickFilter = value; this.rebuild(); this.refreezeAfterFilter(); this.saveViewLater();
  }

  toggleRevealAgentIntroducedUnread(): void {
    this.releaseFreeze();
    this.revealAgentIntroducedUnread = !this.revealAgentIntroducedUnread;
    this.filterKept = [];
    this.rebuild();
    this.refreezeAfterFilter();
  }

  private quietFlagsFor(owner: ClientModel | undefined): QuietUnreadFlags {
    const client = owner || this.client;
    if (!client) return { anyQuiet: false, broad: false };
    return {
      anyQuiet: client.hasAnyQuietUnreadActive(),
      broad: client.broadHideAgentIntroducedUnread === true
    };
  }

  private quietFlags(): QuietUnreadFlags {
    return this.quietFlagsFor(this.client);
  }

  private liveUpdatedAt(key: string): string {
    const current = this.latestSourceRows.find((item: ResourceRow) => rowKey(item) === key)
      ?? this.historyRows.find((item: ResourceRow) => rowKey(item) === key);
    return current ? Wire.text(current.readData(), 'updated_at') : '';
  }

  private anyShownOwnerQuietActive(): boolean {
    if (!this.client) return false;
    return this.shownOwners(this.client).some((owner: ClientModel) => this.quietFlagsFor(owner).anyQuiet);
  }

  hidesAgentIntroducedUnread(): boolean {
    if (this.revealAgentIntroducedUnread) return false;
    return this.anyShownOwnerQuietActive();
  }

  canPromoteUnread(row: ResourceRow): boolean {
    if (!this.canMutateSession(row)) return false;
    const owner = this.ownerFor(row);
    if (!owner || !owner.connected || owner.demo) return false;
    const flags = this.quietFlagsFor(owner);
    return canPromoteUnreadRow(row.state, this.isMuted(row), row.readData(), flags.anyQuiet, flags.broad);
  }

  canUnpromoteUnread(row: ResourceRow): boolean {
    if (!this.canMutateSession(row)) return false;
    const owner = this.ownerFor(row);
    if (!owner || !owner.connected || owner.demo) return false;
    const flags = this.quietFlagsFor(owner);
    return canUnpromoteUnreadRow(row.state, this.isMuted(row), row.readData(), flags.anyQuiet, flags.broad);
  }

  unreadPromoteCandidates(): ResourceRow[] {
    if (!this.client || !this.client.connected || this.client.demo || this.history) return [];
    const out: ResourceRow[] = [];
    for (let i = 0; i < this.sourceRows.length; i++) {
      const row = this.sourceRows[i];
      if (this.canPromoteUnread(row) || this.canUnpromoteUnread(row)) out.push(row);
    }
    return out;
  }

  findPromoteCandidate(row: ResourceRow): ResourceRow | undefined {
    const target = rowKey(row);
    return this.sourceRows.find((item: ResourceRow) => rowKey(item) === target);
  }

  async promoteUnread(row: ResourceRow, promoted: boolean = true): Promise<boolean> {
    if (promoted ? !this.canPromoteUnread(row) : !this.canUnpromoteUnread(row)) return false;
    if (this.busy) return false;
    const machine = rowMachine(row), session = rowSession(row);
    const path = buildUnreadPromotePath(machine, session);
    if (!path) return false;
    const snapshot = this.captureRow(row, path);
    if (!snapshot || this.blocked(snapshot, path)) return false;
    const ticket = this.beginAction(snapshot);
    this.error = '';
    try {
      await snapshot.repo.call(path, 'POST', buildUnreadPromoteBody(promoted), '', (): boolean => this.active(snapshot));
      if (!this.ownerActive(snapshot)) return false;
      // Separate post-commit refresh so a transient refresh error never reports a saved promotion as failed.
      try {
        await this.refreshAfterMutation(snapshot);
      } catch (_) {}
      return this.ownerActive(snapshot);
    } catch (failure) {
      if (this.active(snapshot)) this.fail(failure as Error);
      return false;
    } finally {
      this.finishAction(ticket);
    }
  }

  groupingOptions(): string[] {
    return AGENT_GROUPINGS.filter((key:string)=>(key !== 'todo' || this.supportsTodos) && (key !== 'direction' || this.supportsDirections));
  }
  private resolvedGrouping(): string {
    if (this.runningTerminalOnly) return 'machine';
    if (this.preferredGrouping === 'direction' && !this.supportsDirections) return this.supportsTodos ? 'todo' : 'space';
    return this.preferredGrouping === 'todo' && !this.supportsTodos ? 'space' : this.preferredGrouping;
  }
  updateGroupingSupport(todos: boolean, directions: boolean): void {
    this.supportsTodos=todos; this.supportsDirections=directions;
    const resolved = this.resolvedGrouping();
    if (resolved === this.groupingMode) return;
    this.releaseFreeze(); this.groupingMode = resolved; this.rebuild(); this.refreezeAfterFilter();
  }
  setGroupingMode(value: string): void {
    if (!this.groupingOptions().includes(value) || value === this.preferredGrouping) return;
    this.preferredGrouping = value;
    const resolved = this.resolvedGrouping();
    if (resolved !== this.groupingMode) {
      this.releaseFreeze();
      this.groupingMode = resolved;
      this.rebuild();
      this.refreezeAfterFilter();
    }
    this.saveViewLater();
  }

  groupingFolded(id: string, fallback: boolean): boolean {
    return this.folded.includes('!'+id) ? false : this.folded.includes(id) || fallback;
  }
  toggleGroupingFold(id: string, folded: boolean): void {
    this.folded=this.folded.filter((entry:string)=>entry !== id && entry !== '!'+id).concat([folded ? '!'+id : id]);
    this.saveViewLater();
  }

  toggleFold(id: string): void {
    if (this.groups.some((group) => group.parent === 'quiet' && group.id === id)) {
      this.expandedQuiet = this.expandedQuiet.includes(id) ? removeKey(this.expandedQuiet, id) : this.expandedQuiet.concat([id]);
    } else if (id === 'state/idle') {
      this.folded = this.folded.includes('!state/idle') ? removeKey(this.folded, '!state/idle') : this.folded.concat(['!state/idle']);

    } else {
      this.folded = this.folded.includes(id) ? removeKey(this.folded, id) : this.folded.concat([id]);
    }
    this.releaseFreeze();
    this.rebuild(); this.refreezeAfterFilter(); this.saveViewLater();
  }

  idleRowsExpanded(id: string): boolean {
    return this.expandedIdle.includes(this.idleRowsKey(id));
  }

  private idleRowsKey(id: string): string {
    return id.startsWith('machine/') ? 'machine-' + id.slice(8) : id;
  }

  toggleIdleRows(id: string): void {
    id = this.idleRowsKey(id);
    this.releaseFreeze();
    this.expandedIdle = this.expandedIdle.includes(id) ? removeKey(this.expandedIdle, id) : this.expandedIdle.concat([id]);
    this.rebuild(); this.refreezeAfterFilter(); this.saveViewLater();
  }

  rememberMachineName(identity: string, name: string): void {
    if (!identity || identity !== this.machineFilter || !name || name === identity || name === this.machineFilterName) return;
    this.machineFilterName = name;
    this.saveViewLater();
  }

  async setMachineFilter(value: string, name: string = ''): Promise<void> {
    this.releaseFreeze(); this.filterKept = []; this.resetVisitSeen();
    const key = this.machineForShownHub(value);
    if (key !== this.machineFilter) this.machineFilterName = '';
    this.machineFilter = key;
    if (key && name) this.machineFilterName = name;
    this.rebuild(); this.saveViewLater();
    if (this.history) {
      const client = this.client;
      if (client) await this.loadHistory(client, this.revision, true);
      else this.refreezeAfterFilter();
    } else {
      this.refreezeAfterFilter();
    }
  }

  private machineForShownHub(value: string): string {
    if (!value || !this.currentHubOnly || !this.client?.profile.id) return value;
    let group = '';
    if (value.startsWith('[')) {
      try {
        const parts = JSON.parse(value) as string[];
        if (parts.length === 3 && typeof parts[0] === 'string') group = parts[0];
      } catch (_) {}
    } else {
      const parts = value.split('|');
      if (parts.length >= 3 || parts.length === 2 && this.client.directoryOwners().some((owner: ClientModel) => owner.profile.id === parts[0])) group = parts[0];
    }
    return this.includesHub(group) ? value : '';
  }

  async setCurrentHubOnly(value: boolean): Promise<void> {
    const client = this.client;
    if (!client || this.currentHubOnly === value) return;
    this.hubModeLoaded = true; this.currentHubOnly = value; this.releaseFreeze(); this.filterKept = []; this.resetVisitSeen();
    this.historyRequest++; this.historyRows = []; this.historyLoaded = false; this.loading = false;
    this.machineFilter = this.machineForShownHub(this.machineFilter);
    if (!this.machineFilter) this.machineFilterName = '';
    if (this.history && !this.historySupported()) this.history = false;
    this.latestSourceRows = this.history ? [] : this.rowsForClient(client);
    this.rebuild(); this.saveViewLater();
    const saved = client.saveView('agent-hub-mode', value ? 'current' : 'all').catch(() => undefined);
    if (this.history) await this.loadHistory(client, this.revision, true);
    else this.refreezeAfterFilter();
    await saved;
  }

  async setHistory(value: boolean): Promise<void> {
    if (value && !this.historySupported()) return;
    this.releaseFreeze();
    this.historyRequest++; this.loading = false;
    this.history = value;
    this.error = '';
    this.latestSourceRows = value ? [] : this.rowsForClient(this.client);
    this.rebuild(); this.saveViewLater();
    if (value && this.client) await this.loadHistory(this.client, this.revision, true);
    else this.refreezeAfterFilter();
  }

  actionTicket(row: ResourceRow): () => boolean { const snapshot = this.captureRow(row, this.sessionPath(row)); return (): boolean => !!snapshot && this.active(snapshot); }
  forgetHub(group: string): void {
    this.revokeRowActions();
    this.preferenceReads.clear();
    this.historyRequest++; this.loading = false;
    const keep = (row: ResourceRow): boolean => row.group !== group;
    this.latestSourceRows = this.latestSourceRows.filter(keep); this.historyRows = this.historyRows.filter(keep);
    if (this.externalSelection?.group === group) { this.externalSelection = undefined; this.selectedKey = ''; }
    if (this.frozenGroups) this.frozenGroups = this.frozenGroups.map((source: AgentWorkspaceGroup) => { const copy = this.copyGroup(source); copy.rows = copy.rows.filter(keep); return copy; }).filter((source: AgentWorkspaceGroup) => source.rows.length > 0);
    this.filterKept = []; this.resetVisitSeen();
    this.preferences = new Map<string, AgentPreferences>(); this.rebuild();
  }
  selectExternal(row: ResourceRow): void { this.externalSelection = row; if (this.client) this.syncSelected(this.client); }

  selectRow(row: ResourceRow): void {
    if (row.kind !== 'session') return;
    const key = rowKey(row);
    if (!this.groups.some((group: AgentWorkspaceGroup) =>
      this.displayRows(group).some((item: ResourceRow) => item === row || rowKey(item) === key))) return;
    this.externalSelection = row; this.selectedKey = key;
    const id = coreRowId(row), place = this.rowUnseenPlace(row);
    this.heldSession = place === 'unread' ? id : '';
    if (place) {
      this.seenThisVisit.set(id, place);
      if (this.quickFilter !== 'all' && !this.filterKept.includes(id)) this.filterKept = this.filterKept.concat([id]);
    }
    this.saveViewLater();
  }

  private sessionPins(row: ResourceRow, pins: string[]): string[] {
    const key = this.sessionKey(row);
    return pins.filter(pin => pin === key || pin === (row.manager || row.group) + '|' + key);
  }
  isPinned(row: ResourceRow): boolean { return this.sessionPins(row, this.preferencesFor(row).pinsSessions).length > 0; }
  isSpacePinned(row: ResourceRow): boolean { const key = rowSpaceKey(row); return !!key && this.preferencesFor(row).pinsSpaces.includes(key); }
  isSpaceMuted(row: ResourceRow): boolean { const key = rowSpaceKey(row); return !!key && this.preferencesFor(row).mutesSpaces.includes(key); }
  isMuted(row: ResourceRow, space?: string): boolean {
    const key = this.sessionKey(row);
    const preferences = this.preferencesFor(row);
    if (preferences.mutesSessions.includes(key)) return true;
    if (!preferences.mutesSpaces.length || preferences.mutesAllowed.includes(key)) return false;
    const target = rowSpaceKey(row, space);
    return !!target && preferences.mutesSpaces.includes(target);
  }

  canRename(row: ResourceRow): boolean {
    if (!this.canMutateSession(row)) return false;
    const data = row.data(), source = Wire.text(data, 'source_kind');
    if (!source) return true;
    return Wire.bool(Wire.object(data, 'capabilities'), 'terminal');
  }

  canClose(row: ResourceRow): boolean {
    if (!this.canMutateSession(row) || this.ownerFor(row)?.viewerRole !== 'full') return false;
    const data = row.data(), source = Wire.text(data, 'source_kind'), capabilities = Wire.object(data, 'capabilities');
    if (Wire.has(capabilities, 'close')) return Wire.bool(capabilities, 'close');
    return !source || Wire.bool(capabilities, 'terminal');
  }

  canDelete(row: ResourceRow): boolean {
    if (!this.canMutateSession(row) || this.ownerFor(row)?.viewerRole !== 'full') return false;
    if (this.client?.canDeleteSessionRow) return this.client.canDeleteSessionRow(row);
    const data = row.data();
    return !Wire.bool(data, 'assistant') && !Wire.bool(data, 'starting') &&
      ['offline', 'done', 'idle', 'unknown', 'interrupted'].includes(Wire.text(data, 'status'));
  }

  canMarkSeen(row: ResourceRow): boolean {
    return this.rowBelongs(row) && (row.state === 'unread' ||
      (row.state === 'idle' && Wire.bool(Wire.object(row.data(), 'work'), 'just_finished')));
  }
  readOnly(row: ResourceRow): boolean {
    const data = row.data();
    const sid = row.session || row.id;
    return !!Wire.text(data, 'read_only_reason') || Wire.bool(data, 'read_only') || Wire.text(data, 'source_kind') === 'codex_history' ||
      sid.includes('@') || Wire.bool(data, 'is_subagent') || Wire.text(data, 'source_kind') === 'subagent_transcript';
  }

  async togglePin(row: ResourceRow, space: boolean = false): Promise<boolean> {
    const key = space ? rowSpaceKey(row) : this.sessionKey(row);
    return key ? this.changePreference('pins', key, space, row) : false;
  }

  private pinKeyCandidates(row: ResourceRow): string[] {
    const key = this.sessionKey(row);
    if (!key) return [];
    const prefix = row.manager || row.group;
    return prefix ? [key, prefix + '|' + key] : [key];
  }

  private ownerPinnedRows(row: ResourceRow): ResourceRow[] {
    const owner = this.ownerFor(row);
    const pinnedGroup = this.groups.find((group: AgentWorkspaceGroup) => group.id === 'pinned');
    if (!pinnedGroup) return [];
    return pinnedGroup.rows.filter((candidate: ResourceRow) => this.ownerFor(candidate) === owner && this.isPinned(candidate));
  }

  canMovePin(row: ResourceRow, direction: 'up' | 'down'): boolean {
    if (!this.isPinned(row) || !this.rowOnline(row) || this.busy) return false;
    const rows = this.ownerPinnedRows(row);
    const targetKey = rowKey(row);
    const idx = rows.findIndex((candidate: ResourceRow) => candidate === row || rowKey(candidate) === targetKey);
    return canMovePinnedIndex(idx, rows.length, direction);
  }

  async movePin(row: ResourceRow, direction: 'up' | 'down'): Promise<boolean> {
    if (!this.client || this.busy || !this.isPinned(row)) return false;
    const path = '/api/v1/pins';
    const snapshot = this.captureRow(row, path);
    if (!snapshot || this.blocked(snapshot, path)) return false;
    const targetKeys = this.pinKeyCandidates(row);
    if (!targetKeys.length) return false;
    const visibleSets = this.ownerPinnedRows(row).map((r: ResourceRow) => this.pinKeyCandidates(r));
    const ticket = this.beginAction(snapshot); this.error = '';
    try {
      const current = await snapshot.repo.call(path);
      if (!this.active(snapshot)) return false;
      const spaces = stringsFrom(current, 'spaces');
      const sessions = stringsFrom(current, 'sessions');
      const nextSessions = reorderPinnedKeys(sessions, targetKeys, visibleSets, direction);
      if (!nextSessions) return false;
      const body = Wire.payload(['spaces', 'sessions'], [spaces, nextSessions]);
      if (!this.active(snapshot) || this.blocked(snapshot, path)) return false;
      await snapshot.repo.call(path, 'PUT', body, '', (): boolean => this.active(snapshot));
      if (!this.ownerActive(snapshot)) return false;
      this.releaseFreeze();
      this.applyPins(spaces, nextSessions, snapshot.client);
      this.refreezeAfterFilter();
      return true;
    } catch (failure) {
      if (this.active(snapshot)) this.fail(failure as Error);
      return false;
    } finally {
      this.finishAction(ticket);
    }
  }

  async toggleMute(row: ResourceRow, space: boolean = false): Promise<boolean> {
    const key = space ? rowSpaceKey(row) : this.sessionKey(row);
    if (!key) return false;
    const snapshot = this.captureRow(row, '/api/v1/mutes');
    if (!snapshot || this.blocked(snapshot, '/api/v1/mutes')) return false;
    if (space) return this.changePreference('mutes', key, true, row);
    if (this.busy) return false;
    const ticket = this.beginAction(snapshot); this.error = '';
    try {
      const current = await snapshot.repo.call('/api/v1/mutes');
      if (!this.active(snapshot) || !this.rowBelongs(row)) return false;
      const spaces = stringsFrom(current, 'spaces');
      const sessions = stringsFrom(current, 'sessions');
      const allowed = stringsFrom(current, 'allowed', true);
      const spaceKey = rowSpaceKey(row), inherited = !!spaceKey && spaces.includes(spaceKey);
      const muted = sessions.includes(key) || (!allowed.includes(key) && inherited);
      const nextSessions = muted ? removeKey(sessions, key) : toggleKey(sessions, key);
      const nextAllowed = muted && inherited ? togglePresent(allowed, key) : removeKey(allowed, key);
      const body = Wire.payload(['spaces', 'sessions', 'allowed'], [spaces, nextSessions, nextAllowed]);
      if (!this.active(snapshot) || this.blocked(snapshot, '/api/v1/mutes')) return false;
      await snapshot.repo.call('/api/v1/mutes', 'PUT', body, '', (): boolean => this.active(snapshot));
      if (!this.ownerActive(snapshot)) return false;
      this.applyMutes(spaces, nextSessions, nextAllowed, snapshot.client); return true;
    } catch (failure) { if (this.active(snapshot)) this.fail(failure as Error); return false; }
    finally { this.finishAction(ticket); }
  }

  async rename(row: ResourceRow, title: string, tabName: string): Promise<boolean> {
    if (!this.canRename(row)) return false;
    const data = row.data(), priorTitle = Wire.text(data, 'title'), priorTab = Wire.text(data, 'slot_name');
    const nextTitle = title.trim(), nextTab = tabName.trim();
    const keys: string[] = [], values: Object[] = [];
    if (nextTitle !== priorTitle && nextTitle) { keys.push('title'); values.push(nextTitle); }
    if (Wire.text(data, 'pane_id') && nextTab !== priorTab && nextTab) { keys.push('tab_name'); values.push(nextTab); }
    if (!keys.length) return false;
    const path = this.sessionPath(row) + '/rename', snapshot = this.captureRow(row, path);
    if (!snapshot || this.blocked(snapshot, path) || this.busy) return false;
    const ticket = this.beginAction(snapshot); this.error = '';
    try {
      await snapshot.repo.call(path, 'POST', Wire.payload(keys, values), '', (): boolean => this.active(snapshot));
      if (!this.ownerActive(snapshot)) return false;
      await this.refreshAfterMutation(snapshot);
      return this.ownerActive(snapshot);
    } catch (failure) { if (this.active(snapshot)) this.fail(failure as Error); return false; }
    finally { this.finishAction(ticket); }
  }

  private archiveAllowed(owner: ClientModel): boolean {
    return owner.connected && owner.viewerRole === 'full' && owner.features.includes('agent_session_archives');
  }

  archiveAvailable(): boolean {
    return !!this.client && !this.history &&
      this.shownOwners(this.client).some((owner: ClientModel) => this.archiveAllowed(owner));
  }

  private archiveCandidate(row: ResourceRow, owner: ClientModel): boolean {
    return !this.history && row.kind === 'session' && !!this.sessionKey(row) &&
      this.archiveAllowed(owner) && canArchiveSessionRecord(row);
  }

  canArchive(row: ResourceRow): boolean {
    const owner = this.ownerFor(row);
    return !!owner && this.archiveCandidate(row, owner) && !owner.operationBlocked(this.sessionPath(row) + '/archive');
  }

  // Capture the owning Hub before opening confirmation. A restore uses the receipt
  // even though the archived row has already left the active roster.
  prepareArchiveBatch(rows: ResourceRow[]): AgentArchiveBatch {
    const targets: AgentArchiveTarget[] = [];
    const seen = new Set<string>();
    for (const row of rows) {
      const key = rowKey(row);
      if (seen.has(key) || !this.canArchive(row)) continue;
      const path = this.sessionPath(row);
      const snapshot = this.captureRow(row, path + '/archive');
      if (!snapshot) continue;
      seen.add(key);
      targets.push({ snapshot: snapshot, machine: rowMachine(row), session: rowSession(row), path: path });
    }
    return this.archiveCommand(targets, true);
  }

  private archiveCommand(targets: AgentArchiveTarget[], archived: boolean): AgentArchiveBatch {
    let submitted = false;
    const run = async (): Promise<AgentArchiveReceipt> => {
      if (submitted || this.busy) return { count: 0, error: 'pending_action' };
      submitted = true;
      return this.commitArchive(targets, archived);
    };
    return { count: targets.length, run: run };
  }

  private archiveOwnerCurrent(snapshot: AgentOwnerSnapshot): boolean {
    return this.ownerActive(snapshot) && snapshot.root.directoryOwners().includes(snapshot.client);
  }

  private scopeOwnerRow(row: ResourceRow, expectedGroup: string): ResourceRow {
    if (row.group === expectedGroup) return row;
    return row.copy(expectedGroup, row.state);
  }

  private liveOwnerRow(snapshot: AgentOwnerSnapshot): ResourceRow | undefined {
    const owner = snapshot.client;
    const expectedGroup = snapshot.rowGroup;
    return owner.sessions.find((row: ResourceRow) => {
      if (row.group && expectedGroup && row.group !== expectedGroup) return false;
      return rowKey(this.scopeOwnerRow(row, expectedGroup)) === snapshot.rowKey;
    });
  }

  private liveRosterRow(snapshot: AgentOwnerSnapshot): ResourceRow | undefined {
    const root = snapshot.root;
    if (root.directoryReady) {
      return root.directorySessions.find((row: ResourceRow) => rowKey(row) === snapshot.rowKey);
    }
    return snapshot.client.sessions.find((row: ResourceRow) => rowKey(row) === snapshot.rowKey);
  }

  private archiveAdmitted(snapshot: AgentOwnerSnapshot, archived: boolean): boolean {
    if (!this.archiveOwnerCurrent(snapshot) || !this.archiveAllowed(snapshot.client)) return false;
    if (!archived) return true;
    // Scrolling or project-scoped lists defer rendered rows. Recheck live Hub rosters
    // directly rather than letting cached projectRows mask newly active work.
    const current = this.liveRosterRow(snapshot);
    if (!current || !this.active(snapshot) || this.ownerFor(current) !== snapshot.client ||
        !this.archiveCandidate(current, snapshot.client)) return false;
    const direct = this.liveOwnerRow(snapshot);
    if (direct && !this.archiveCandidate(direct, snapshot.client)) return false;
    return true;
  }

  private async commitArchive(targets: AgentArchiveTarget[], archived: boolean): Promise<AgentArchiveReceipt> {
    const first = targets.find((target: AgentArchiveTarget) => this.archiveOwnerCurrent(target.snapshot));
    if (!first) return { count: 0, error: '' };
    let activeTarget: AgentArchiveTarget | undefined = undefined;
    let abortActive: (() => void) | undefined = undefined;
    let ticket: OperationTicket | undefined = undefined;
    const checkBatch = (): void => {
      if (activeTarget && !this.archiveOwnerCurrent(activeTarget.snapshot)) {
        abortActive?.();
      }
      if (ticket && !targets.some((item: AgentArchiveTarget) => this.archiveOwnerCurrent(item.snapshot))) {
        this.finishBatchAction(ticket, checkBatch);
      }
    };
    ticket = this.beginBatchAction(checkBatch);
    const activeTicket = ticket;
    const acknowledged = (reply: Record<string, Object>): boolean => reply['ok'] === true;
    const accepted: AgentArchiveTarget[] = [];
    const refresh = new Map<ClientModel, AgentOwnerSnapshot>();
    let error = '';
    this.error = '';
    try {
      for (const target of targets) {
        if (!this.operation.owns(activeTicket)) break;
        const snapshot = target.snapshot;
        const owner = snapshot.client;
        const path = target.path + (archived ? '/archive' : '/unarchive');
        const admit = (): boolean => this.operation.owns(activeTicket) && this.archiveAdmitted(snapshot, archived);
        if (!admit()) { error = error || 'request_updated'; continue; }
        if (owner.operationBlocked(path)) { error = error || 'pending_action'; continue; }
        activeTarget = target;
        let lost = false;
        const call = snapshot.repo.call(path, 'POST', Wire.payload([], []), '', admit, false, acknowledged);
        call.catch((): void => {});
        try {
          const reply = await new Promise<Record<string, Object>>((resolve, reject) => {
            let settled = false;
            abortActive = (): void => {
              if (settled) return;
              settled = true;
              lost = true;
              reject(new Error('request_updated'));
            };
            call.then(
              (value: Record<string, Object>): void => { if (!settled) { settled = true; resolve(value); } },
              (err: Object): void => { if (!settled) { settled = true; reject(err as Error); } }
            );
          });
          if (!this.operation.owns(activeTicket)) break;
          if (!this.archiveOwnerCurrent(snapshot)) { error = error || 'request_updated'; continue; }
          if (!acknowledged(reply)) { error = error || 'result_unknown'; continue; }
          accepted.push(target);
          refresh.set(owner, snapshot);
          // The optimistic setter keys by machine/session only. A merged directory
          // can contain that pair twice, so let its owning snapshot reconcile it.
          if (owner.directoryOwners().length === 1) owner.setConversationArchived(target.machine, target.session, archived);
        } catch (failure) {
          if (!this.operation.owns(activeTicket)) break;
          if (lost || !this.archiveOwnerCurrent(snapshot)) {
            error = error || 'request_updated';
            continue;
          }
          this.fail(failure as Error);
          error = error || this.error;
        } finally {
          activeTarget = undefined;
          abortActive = undefined;
        }
      }
      const liveAccepted = accepted.filter((target: AgentArchiveTarget) => this.archiveOwnerCurrent(target.snapshot));
      refresh.forEach((snapshot: AgentOwnerSnapshot) => {
        if (this.archiveOwnerCurrent(snapshot)) void this.refreshAfterMutation(snapshot);
      });
      if (!this.operation.owns(activeTicket) && !liveAccepted.length) return { count: 0, error: '' };
      if (archived && liveAccepted.length) {
        return { count: liveAccepted.length, error: error, undo: this.archiveCommand(liveAccepted, false) };
      }
      return { count: liveAccepted.length, error: error };
    } finally {
      activeTarget = undefined;
      abortActive = undefined;
      this.finishBatchAction(activeTicket, checkBatch);
    }
  }

  private endIdentity(row: ResourceRow): string {
    const data = row.readData();
    return JSON.stringify([rowKey(row), row.title, row.path, data['title'], data['worktree'], data['cwd'], data['branch'],
      data['repo_root'], data['space_id'], data['space_kind'], data['host'], data['source_kind'], data['source_instance_id']]);
  }

  private endRevision(row: ResourceRow): string {
    const data = row.readData();
    return JSON.stringify([this.endIdentity(row), row.state, data['updated_at'], data['rev'], data['revision'],
      data['version'], data['pane_id'], data['status'], Wire.bool(data, 'starting'), data['read_only'], data['capabilities']]);
  }

  private isExpectedPostCloseRow(live: ResourceRow, identity: string): boolean {
    if (this.endIdentity(live) !== identity) return false;
    const data = live.readData();
    if (Wire.bool(data, 'starting')) return false;
    if (Wire.text(data, 'pane_id')) return false;
    const status = Wire.text(data, 'status');
    const state = live.state || Wire.text(data, 'state');
    return ['done', 'closed', 'offline'].includes(status) && ['done', 'closed', 'offline', 'idle'].includes(state);
  }

  // Keep the original row revision and authority throughout preview, terminal close,
  // optional checkout cleanup and any retry. Never resolve a new owner from a stale sheet.
  prepareSessionEnd(row: ResourceRow, action: 'close' | 'delete', changed: () => void): AgentEndIntent | undefined {
    const path = this.sessionPath(row) + (action === 'close' ? '/close' : '');
    const snapshot = this.captureRow(row, path);
    if (!snapshot || this.busy) return undefined;
    const owner = snapshot.client, root = snapshot.root, machine = rowMachine(row);
    const original = row.copy(row.group, row.state), identity = this.endIdentity(row), revision = this.endRevision(row);
    const data = original.readData(), pairing = this.pairingOf(owner), forgotten = root.forgottenEpoch;
    const rowValid = (candidate: ResourceRow, afterEnd: boolean): boolean => {
      if (this.endRevision(candidate) === revision) return true;
      return afterEnd && action === 'close' && this.isExpectedPostCloseRow(candidate, identity);
    };
    const current = (afterEnd: boolean): boolean => {
      if (!this.ownerActive(snapshot) || this.history || owner.viewerRole !== 'full' ||
          !root.directoryOwners().includes(owner) || root.forgottenEpoch !== forgotten || this.pairingOf(owner) !== pairing ||
          root.directoryOwnerFor(original) !== owner || this.endRevision(original) !== revision) return false;
      if (!this.sessionHostTrusted(owner, original)) return false;
      const live = this.liveRosterRow(snapshot);
      if (live && (owner !== root.directoryOwnerFor(live) || !rowValid(live, afterEnd))) return false;
      // Always inspect the owning Hub's direct roster too (for both root and secondary Hubs),
      // including when directorySessions has dropped the row after close.
      const direct = this.liveOwnerRow(snapshot);
      if (direct) {
        const scopedDirect = this.scopeOwnerRow(direct, snapshot.rowGroup);
        if (owner !== root.directoryOwnerFor(scopedDirect) || !rowValid(scopedDirect, afterEnd)) return false;
      }
      if (!live) return afterEnd;
      return afterEnd || (this.active(snapshot) && (action === 'close' ? this.canClose(live) : this.canDelete(live)));
    };
    if (!current(false)) return undefined;
    this.endListener = changed;
    return { root: root, owner: owner, row: original, action: action, machine: machine,
      cwd: Wire.text(data, 'worktree') || original.path || Wire.text(data, 'cwd'), engine: agentWorktreeEngineKind(data),
      current: current, release: (): void => { if (this.endListener === changed) this.endListener = undefined; } };
  }

  terminalCloseOfferFor(row: ResourceRow): OccupiedTerminalOffer | undefined {
    return this.terminalCloseOffers.get(rowKey(row));
  }

  dropTerminalCloseOffer(row: ResourceRow): void {
    const key = rowKey(row);
    if (!this.terminalCloseOffers.has(key)) return;
    const next = new Map(this.terminalCloseOffers);
    next.delete(key);
    this.terminalCloseOffers = next;
  }

  lastCloseErrorMessage(): string {
    return this.lastCloseMessage;
  }

  async close(row: ResourceRow, terminalToken: string = '', confirm?: () => boolean): Promise<boolean> {
    if (!this.canClose(row) || (confirm && !confirm())) return false;
    this.dropTerminalCloseOffer(row);
    this.lastCloseMessage = '';
    const path = this.sessionPath(row) + '/close', snapshot = this.captureRow(row, path);
    if (!snapshot || this.blocked(snapshot, path) || this.busy) return false;
    const ticket = this.beginAction(snapshot); this.error = '';
    try {
      const body = buildSessionCloseBody(terminalToken);
      const acknowledged = (reply: Record<string, Object>): boolean => {
        if (Wire.has(reply, 'ok')) return reply['ok'] === true;
        const session = Wire.object(reply, 'session'), machine = Wire.text(session, 'machine_id');
        return Wire.text(session, 'session_id') === rowSession(row) && (!machine || machine === rowMachine(row)) &&
          ['done', 'closed', 'offline'].includes(Wire.text(session, 'status') || Wire.text(session, 'state'));
      };
      const reply = await snapshot.repo.call(path, 'POST', body, '',
        (): boolean => this.active(snapshot) && (!confirm || confirm()), false, acknowledged);
      if (!acknowledged(reply)) throw new Error('result_unknown');
      if (!this.ownerActive(snapshot)) return false;
      await this.refreshAfterMutation(snapshot);
      return this.ownerActive(snapshot);
    } catch (failure) {
      if (this.active(snapshot)) {
        const refusal = parseOccupiedTerminalClose(failure as Object);
        const offer = parseOccupiedTerminalOffer(failure as Object);
        if (offer) {
          const next = new Map(this.terminalCloseOffers);
          next.set(rowKey(row), offer);
          this.terminalCloseOffers = next;
          this.lastCloseMessage = offer.message;
        } else {
          this.lastCloseMessage = refusal ? (refusal.message || 'occupied_close_plain_refusal') : '';
          this.fail(failure as Error);
        }
      }
      return false;
    } finally { this.finishAction(ticket); }
  }

  closeSpaceTargetForRow(row: ResourceRow): CloseSpaceTarget | null {
    const data = row.data();
    const machineId = rowMachine(row);
    const spaceName = Wire.text(data, 'space_name');
    const workspaceId = Wire.text(data, 'workspace_id', Wire.text(data, 'space_id'));
    const kind = Wire.text(data, 'space_kind');
    if (!machineId || (!spaceName && !workspaceId)) return null;
    const group = row.group || this.client?.profile.id || '';
    const manager = row.manager || this.client?.profile.manager || '';
    const sessions: string[] = [];
    for (const candidate of this.sourceRows) {
      if (rowMachine(candidate) !== machineId || candidate.manager !== manager) continue;
      if (group && candidate.group && candidate.group !== group) continue;
      const cData = candidate.data();
      if (Wire.bool(cData, 'assistant') || Wire.bool(cData, 'archived')) continue;
      const cSpace = Wire.text(cData, 'space_name');
      const cWorkspace = Wire.text(cData, 'workspace_id', Wire.text(cData, 'space_id'));
      const matchesSpace = (workspaceId && cWorkspace === workspaceId) || (spaceName && cSpace === spaceName);
      if (matchesSpace) {
        const sid = rowSession(candidate);
        if (sid && !sessions.includes(sid)) sessions.push(sid);
      }
    }
    if (!sessions.length) {
      const sid = rowSession(row);
      if (sid) sessions.push(sid);
    }
    return {
      group,
      manager,
      machineId,
      name: spaceName || workspaceId,
      sessions,
      workspaceId,
      kind
    };
  }

  async previewCloseSpace(target: CloseSpaceTarget): Promise<SpaceClosePreview> {
    const client = this.client;
    if (!client) throw new Error('offline');
    const owner = client.directoryOwners().find((c) => c.profile.id === target.group && c.profile.manager === target.manager) || client;
    const snapshot = this.capture(owner);
    if (!snapshot) throw new Error('offline');
    const path = '/api/v1/machines/' + segment(target.machineId) + '/spaces/close';
    if (this.blocked(snapshot, path)) throw new Error('pending_action');
    try {
      const raw = await snapshot.repo.call(path, 'POST', buildCloseSpacePreviewRequest(target), '', (): boolean => this.ownerActive(snapshot));
      if (!this.ownerActive(snapshot)) throw new Error('scope_changed');
      return parseSpaceClosePreview(raw);
    } catch (error) {
      const errObj = error as Object as Record<string, Object>;
      const status = Wire.number(errObj, 'status', 0);
      const code = Wire.text(errObj, 'code', Wire.text(errObj, 'message'));
      throw new Error(describeCloseSpaceError(status, code, error instanceof Error ? error.message : 'failed'));
    }
  }

  async confirmCloseSpace(target: CloseSpaceTarget, token: string): Promise<SpaceCloseDone> {
    if (!token || this.busy) throw new Error('pending_action');
    const client = this.client;
    if (!client) throw new Error('offline');
    const owner = client.directoryOwners().find((c) => c.profile.id === target.group && c.profile.manager === target.manager) || client;
    const snapshot = this.capture(owner);
    if (!snapshot) throw new Error('offline');
    const path = '/api/v1/machines/' + segment(target.machineId) + '/spaces/close';
    if (this.blocked(snapshot, path)) throw new Error('pending_action');
    const ticket = this.beginAction(snapshot);
    this.error = '';
    try {
      const raw = await snapshot.repo.call(path, 'POST', buildCloseSpaceConfirmRequest(token), '', (): boolean => this.ownerActive(snapshot));
      if (!this.ownerActive(snapshot)) throw new Error('scope_changed');
      const done = parseSpaceCloseDone(raw);
      await this.refreshAfterMutation(snapshot);
      return done;
    } catch (error) {
      const errObj = error as Object as Record<string, Object>;
      const status = Wire.number(errObj, 'status', 0);
      const code = Wire.text(errObj, 'code', Wire.text(errObj, 'message'));
      throw new Error(describeCloseSpaceError(status, code, error instanceof Error ? error.message : 'failed'));
    } finally {
      this.finishAction(ticket);
    }
  }

  async undoCloseSpace(target: CloseSpaceTarget, undoToken: string): Promise<SpaceCloseUndone> {
    if (!undoToken || this.busy) throw new Error('pending_action');
    const client = this.client;
    if (!client) throw new Error('offline');
    const owner = client.directoryOwners().find((c) => c.profile.id === target.group && c.profile.manager === target.manager) || client;
    const snapshot = this.capture(owner);
    if (!snapshot) throw new Error('offline');
    const path = '/api/v1/machines/' + segment(target.machineId) + '/spaces/close';
    if (this.blocked(snapshot, path)) throw new Error('pending_action');
    const ticket = this.beginAction(snapshot);
    this.error = '';
    try {
      const raw = await snapshot.repo.call(path, 'POST', buildCloseSpaceUndoRequest(undoToken), '', (): boolean => this.ownerActive(snapshot));
      if (!this.ownerActive(snapshot)) throw new Error('scope_changed');
      const undone = parseSpaceCloseUndone(raw);
      await this.refreshAfterMutation(snapshot);
      return undone;
    } catch (error) {
      const errObj = error as Object as Record<string, Object>;
      const status = Wire.number(errObj, 'status', 0);
      const code = Wire.text(errObj, 'code', Wire.text(errObj, 'message'));
      throw new Error(describeCloseSpaceError(status, code, error instanceof Error ? error.message : 'failed'));
    } finally {
      this.finishAction(ticket);
    }
  }

  async delete(row: ResourceRow, confirm?: () => boolean): Promise<boolean> {
    if (!this.canDelete(row) || (confirm && !confirm())) return false;
    const path = this.sessionPath(row), snapshot = this.captureRow(row, path);
    if (!snapshot || this.blocked(snapshot, path) || this.busy) return false;
    const ticket = this.beginAction(snapshot); this.error = '';
    try {
      const acknowledged = (reply: Record<string, Object>): boolean =>
        Wire.has(reply, 'ok') ? reply['ok'] === true : reply['deleted'] === true;
      const reply = await snapshot.repo.call(path, 'DELETE', Wire.payload([], []), '',
        (): boolean => this.active(snapshot) && (!confirm || confirm()), false, acknowledged);
      if (!acknowledged(reply)) throw new Error('result_unknown');
      if (!this.ownerActive(snapshot)) return false;
      await this.refreshAfterMutation(snapshot);
      return this.ownerActive(snapshot);
    } catch (failure) { if (this.active(snapshot)) this.fail(failure as Error); return false; }
    finally { this.finishAction(ticket); }
  }

  async markSeen(row: ResourceRow): Promise<boolean> {
    if (!this.canMarkSeen(row) || this.busy) return false;
    const path = this.sessionPath(row) + '/seen', snapshot = this.captureRow(row, path);
    if (!snapshot || this.blocked(snapshot, path)) return false;
    const id = coreRowId(row), key = rowKey(row), place = this.rowUnseenPlace(row);
    const observedAt = Wire.text(row.readData(), 'updated_at');
    const ticket = this.beginAction(snapshot); this.error = '';
    try {
      const result = await snapshot.repo.call(path, 'POST', buildHttpSeenBody(observedAt, true), '', (): boolean => this.active(snapshot));
      if (!this.ownerActive(snapshot)) return false;
      const recordedVal: Object | undefined = result ? result['recorded'] : undefined;
      const hasRecorded = typeof recordedVal === 'boolean';
      const staleByServer = hasRecorded && recordedVal === false;
      const currentUpdatedAt = this.liveUpdatedAt(key);
      const obsMs = toEpochMs(observedAt);
      const curMs = toEpochMs(currentUpdatedAt);
      const advanced = Number.isFinite(obsMs) && Number.isFinite(curMs) && curMs > obsMs;
      if (staleByServer || advanced) {
        await this.refreshAfterMutation(snapshot);
        return false;
      }
      if (this.keepSeenUnread && place) {
        this.seenThisVisit.set(id, place);
      } else {
        this.seenThisVisit.delete(id);
        this.shownUnseenThisVisit.delete(id);
        this.filterKept = removeKey(this.filterKept, id);
      }
      this.patchState(row, 'idle');
      return true;
    } catch (failure) { if (this.active(snapshot)) this.fail(failure as Error); return false; }
    finally { this.finishAction(ticket); }
  }

  /** Interrupt from the list (iOS AgentsMenus): a running or waiting turn whose source lets the owner stop it. */
  canInterrupt(row: ResourceRow): boolean {
    if (!this.canMutateSession(row) || !['working', 'needs_you'].includes(row.state)) return false;
    const data = row.data(), capabilities = Wire.object(data, 'capabilities');
    if (Wire.bool(data, 'archived') || Wire.bool(data, 'deleted')) return false;
    return sessionCapabilities({ sourceKind: Wire.text(data, 'source_kind'), readOnly: Wire.bool(data, 'read_only', Wire.bool(data, 'readonly')),
      readOnlyReason: Wire.text(data, 'read_only_reason'), capabilities: { interrupt: Wire.bool(capabilities, 'interrupt') } }).canInterrupt;
  }

  async interrupt(row: ResourceRow): Promise<boolean> {
    if (!this.canInterrupt(row) || this.busy) return false;
    const path = this.sessionPath(row) + '/interrupt', snapshot = this.captureRow(row, path);
    if (!snapshot || this.blocked(snapshot, path)) return false;
    const ticket = this.beginAction(snapshot); this.error = '';
    try {
      await snapshot.repo.call(path, 'POST', Wire.payload([], []), '', (): boolean => this.active(snapshot));
      if (!this.ownerActive(snapshot)) return false;
      await this.refreshAfterMutation(snapshot);
      return this.ownerActive(snapshot);
    } catch (failure) { if (this.active(snapshot)) this.fail(failure as Error); return false; }
    finally { this.finishAction(ticket); }
  }

  /**
   * What Mark All as Seen marks under the Unread filter (iOS `markSeen(unreadShown)`): the core's unread rows the filter
   * lists, including unread children even when the owner has its disclosure closed.
   */
  unreadToMark(): ResourceRow[] {
    if (this.quickFilter !== 'unread') return [];
    return this.unreadShownRows.filter((row: ResourceRow) =>
      row.state === 'unread' && !this.isMuted(row) && this.canMarkSeen(row));
  }

  /** Marks every row at once and leaves Unread before the hub answers; a row the hub refuses comes back with the error shown. */
  async markAllSeen(rows: ResourceRow[] = this.unreadToMark()): Promise<number> {
    if (this.busy) return 0;
    const eligible = new Set(this.unreadToMark().map((row: ResourceRow) => rowKey(row)));
    const jobs: SeenJob[] = [];
    rows.forEach((row: ResourceRow) => {
      if (!eligible.delete(rowKey(row))) return;
      const path = this.sessionPath(row) + '/seen', snapshot = this.captureRow(row, path);
      if (snapshot && !this.blocked(snapshot, path)) {
        const observedAt = Wire.text(row.readData(), 'updated_at');
        jobs.push({
          key: rowKey(row),
          path: path,
          body: buildHttpSeenBody(observedAt, true),
          observedAt: observedAt,
          snapshot: snapshot
        });
      }
    });
    if (!jobs.length) return 0;
    const ticket = this.beginAction(jobs[0].snapshot);
    try {
      return await this.commitSeen(jobs);
    } finally {
      this.finishAction(ticket);
    }
  }

  private async commitSeen(jobs: SeenJob[]): Promise<number> {
    this.error = '';
    this.filterKept = [];
    const restore = this.markSeenLocally(new Set<string>(jobs.map((job: SeenJob) => job.key)));
    const outcomes: SeenJobOutcome[] = [];
    const batchSize = 4;
    for (let start = 0; start < jobs.length; start += batchSize) {
      const batch = jobs.slice(start, start + batchSize);
      const results = await Promise.all(batch.map(async (job: SeenJob): Promise<SeenJobOutcome> => {
        if (!this.active(job.snapshot)) return { error: new Error('request_updated'), stale: false };
        try {
          const result = await job.snapshot.repo.call(job.path, 'POST', job.body, '', (): boolean => this.active(job.snapshot));
          const recordedVal: Object | undefined = result ? result['recorded'] : undefined;
          const stale = typeof recordedVal === 'boolean' && recordedVal === false;
          return { stale };
        } catch (error) { return { error: error as Error, stale: false }; }
      }));
      outcomes.push(...results);
    }
    const failed = new Set<string>();
    const superseded = new Set<string>();
    let current = 0;
    let first: Error | undefined;
    let refreshSnapshot: AgentOwnerSnapshot | undefined;
    jobs.forEach((job: SeenJob, index: number) => {
      if (!this.ownerActive(job.snapshot)) return;
      current++;
      const outcome = outcomes[index];
      const currentUpdatedAt = this.liveUpdatedAt(job.key);
      const obsMs = toEpochMs(job.observedAt);
      const curMs = toEpochMs(currentUpdatedAt);
      const advanced = Number.isFinite(obsMs) && Number.isFinite(curMs) && curMs > obsMs;
      if (outcome.error) {
        failed.add(job.key);
        if (!first) first = outcome.error;
      } else if (outcome.stale || advanced) {
        superseded.add(job.key);
        if (!refreshSnapshot) refreshSnapshot = job.snapshot;
      }
    });
    const toRestore = new Set<string>();
    failed.forEach((k: string) => toRestore.add(k));
    superseded.forEach((k: string) => toRestore.add(k));
    if (toRestore.size) restore(toRestore);
    if (first) this.fail(first);
    if (refreshSnapshot) this.refreshAfterMutation(refreshSnapshot).catch(() => {});
    return current - toRestore.size;
  }

  private markSeenLocally(keys: Set<string>): (failed: Set<string>) => void {
    const before = new Map<ResourceRow, ResourceRow>();
    const patch = (items: ResourceRow[]): ResourceRow[] => items.map((item: ResourceRow) => {
      if (!keys.has(rowKey(item))) return item;
      // A row marked here leaves the visit's seen memory, so Keep Seen doesn't hold it back in Unread.
      const id = coreRowId(item);
      this.seenThisVisit.delete(id); this.shownUnseenThisVisit.delete(id);
      const next = seenRow(item, 'idle'); before.set(next, item); return next;
    });
    this.latestSourceRows = patch(this.latestSourceRows); this.historyRows = patch(this.historyRows); this.rebuild();
    return (failed: Set<string>): void => {
      // Only a row still as marked here goes back: a newer list from the hub wins.
      const restore = (items: ResourceRow[]): ResourceRow[] => items.map((item: ResourceRow) =>
        failed.has(rowKey(item)) && before.has(item) ? before.get(item) as ResourceRow : item);
      this.latestSourceRows = restore(this.latestSourceRows); this.historyRows = restore(this.historyRows); this.rebuild();
    };
  }

  /**
   * Collapse All / Expand All (iOS AgentsMenus): what each would change, so a button with nothing to do is off. By To-do
   * and By Direction fold the sections the page draws (iOS passes their keys too); Recently Used has nothing to fold.
   */
  canFoldAll(fold: boolean, sections: FoldableSection[] = []): boolean {
    if (this.search.trim() || this.groupingMode === 'recent') return false;
    if (this.foldsTaskSections()) {
      return sections.some((section: FoldableSection) => this.groupingFolded(section.key, section.folded) !== fold);
    }
    return this.groups.some((group: AgentWorkspaceGroup) => !STAYS_OPEN.includes(group.id) &&
      (fold ? !group.folded : group.folded && group.parent !== 'quiet'));
  }

  /**
   * Every group by the core's fold rules (Idle folds by default); Collapse All folds quiet spaces too, as iOS. Needs you,
   * the section and By Status's group, stays open, so a session that needs the owner shows without opening anything.
   */
  foldAll(fold: boolean, sections: FoldableSection[] = []): void {
    if (!this.canFoldAll(fold, sections)) return;
    if (this.foldsTaskSections()) {
      const keys = new Set<string>(sections.map((section: FoldableSection) => section.key));
      this.folded = this.folded.filter((entry: string) => !keys.has(entry.startsWith('!') ? entry.slice(1) : entry))
        .concat(sections.map((section: FoldableSection) => fold ? section.key : '!' + section.key));
      this.saveViewLater();
      return;
    }
    if (fold) {
      const next = this.folded.filter((id: string) => id !== '!state/idle');
      this.groups.forEach((group: AgentWorkspaceGroup) => {
        if (!STAYS_OPEN.includes(group.id) && group.parent !== 'quiet' && group.id !== 'state/idle' && !next.includes(group.id)) next.push(group.id);
      });
      this.folded = next; this.expandedQuiet = [];
    } else {
      this.folded = ['!state/idle'];
    }
    this.releaseFreeze(); this.rebuild(); this.refreezeAfterFilter(); this.saveViewLater();
  }

  private foldsTaskSections(): boolean { return this.groupingMode === 'todo' || this.groupingMode === 'direction'; }

  machineIdentity(row: ResourceRow): string { return JSON.stringify([row.group || this.client?.profile.id || '', row.manager, row.kind === 'machine' ? row.id : rowMachine(row)]); }

  private sessionKey(row: ResourceRow): string {
    const machine = rowMachine(row), session = rowSession(row);
    return machine && session ? machine + '/' + session : '';
  }

  private sessionPath(row: ResourceRow): string { return '/api/v1/sessions/' + segment(rowMachine(row)) + '/' + segment(rowSession(row)); }

  private rowBelongs(row: ResourceRow): boolean {
    if (row.kind !== 'session' || !rowMachine(row) || !rowSession(row)) return false;
    return this.sourceRows.some((item: ResourceRow) => rowKey(item) === rowKey(row));
  }

  private canMutateSession(row: ResourceRow): boolean {
    if (!this.client || this.history || !this.rowBelongs(row) || this.readOnly(row)) return false;
    const owner = this.ownerFor(row);
    return !!owner && owner.connected && this.sessionHostTrusted(owner, row);
  }

  private sessionHostTrusted(owner: ClientModel, row: ResourceRow): boolean {
    const machine = owner.machines.find((item: ResourceRow) => item.id === rowMachine(row) && item.manager === row.manager);
    if (!machine) return false;
    const trust = Wire.text(machine.data(), 'trust');
    return ['', 'confirmed', 'personal', 'work'].includes(trust);
  }

  private pairingOf(client: ClientModel): number {
    return typeof client.pairingRevision === 'function' ? client.pairingRevision() : 0;
  }

  private ownerFor(row: ResourceRow): ClientModel | undefined { return this.client?.directoryOwnerFor(row); }
  private capture(client: ClientModel): AgentOwnerSnapshot | undefined {
    const root = this.client;
    if (!root || !client.connected || root.scope() !== this.scope) return undefined;
    try {
      const repo = client.repo() as AgentRepository;
      return { root: root, rootScope: root.scope(), rootGeneration: root.connectionGeneration(), rootPairing: this.pairingOf(root),
        revision: this.revision, client: client, repo: repo, generation: client.connectionGeneration(), pairing: this.pairingOf(client),
        scope: client.scope(), viewScope: this.viewScope, manager: client.profile.manager, rowKey: '', rowGroup: '', rowTarget: '', actionEpoch: this.actionEpoch };
    } catch (_) { return undefined; }
  }
  private captureRow(row: ResourceRow, path: string): AgentOwnerSnapshot | undefined {
    const client = this.ownerFor(row);
    if (!client || !this.rowBelongs(row)) return undefined;
    const snapshot = this.capture(client); if (!snapshot) return undefined;
    if (client.operationBlocked(path)) { this.error = 'pending_action'; return undefined; }
    snapshot.rowKey = rowKey(row); snapshot.rowGroup = row.group; snapshot.rowTarget = client.target(row); return snapshot;
  }
  private active(snapshot: AgentOwnerSnapshot): boolean {
    if (!this.ownerActive(snapshot)) return false;
    if (snapshot.rowKey) {
      const row = this.findSourceRow(snapshot.rowKey);
      if (!row || snapshot.client.target(row) !== snapshot.rowTarget || this.ownerFor(row) !== snapshot.client) return false;
    }
    return true;
  }
  private ownerActive(snapshot: AgentOwnerSnapshot): boolean {
    if ((snapshot.rowKey || snapshot.writing) && snapshot.actionEpoch !== this.actionEpoch) return false;
    if (this.client !== snapshot.root || this.revision !== snapshot.revision || this.viewScope !== snapshot.viewScope ||
      !snapshot.root.owns(snapshot.rootGeneration, snapshot.rootScope) || !snapshot.client.owns(snapshot.generation, snapshot.scope) ||
      this.pairingOf(snapshot.root) !== snapshot.rootPairing || this.pairingOf(snapshot.client) !== snapshot.pairing ||
      !snapshot.client.connected || snapshot.client.profile.manager !== snapshot.manager) return false;
    try { return snapshot.client.repo() === snapshot.repo; } catch (_) { return false; }
  }
  private preferencesFor(row: ResourceRow): AgentPreferences {
    const owner = this.ownerFor(row), saved = owner ? this.preferences.get(owner.scope()) : undefined;
    if (saved) return saved;
    const preferences = new AgentPreferences();
    if (owner === this.client) { preferences.pinsSpaces = this.pinsSpaces; preferences.pinsSessions = this.pinsSessions; preferences.mutesSpaces = this.mutesSpaces; preferences.mutesSessions = this.mutesSessions; preferences.mutesAllowed = this.mutesAllowed; }
    return preferences;
  }
  private async refreshDirectoryPreferences(client: ClientModel, revision: number): Promise<void> {
    const owners = new Set<ClientModel>(client.directoryOwners());
    for (const owner of owners) {
      if (!this.loadCurrent(client, revision)) return;
      const snapshot = this.capture(owner);
      if (snapshot) await Promise.all([this.refreshPreference(snapshot, 'pins'), this.refreshPreference(snapshot, 'mutes')]);
    }
  }
  private findSourceRow(key: string): ResourceRow | undefined { return this.sourceRows.find((row: ResourceRow) => rowKey(row) === key); }

  private blocked(snapshot: AgentOwnerSnapshot, path: string): boolean {
    if (!this.active(snapshot)) return true;
    if (snapshot.client.operationBlocked(path)) { this.error = 'pending_action'; return true; }
    return false;
  }

  private loadCurrent(client: ClientModel, revision: number): boolean {
    return this.client === client && this.revision === revision && this.scope === client.scope() && this.owner === client.profile.manager;
  }

  // A refresh supersedes only the prior read of this owner's document. A successful
  // write retires even a read that started while the write was in flight.
  private async refreshPreference(snapshot: AgentOwnerSnapshot, kind: string): Promise<void> {
    const key = kind + ':' + snapshot.scope;
    this.preferenceReads.set(key, snapshot);
    const current = (): boolean => this.preferenceReads.get(key) === snapshot && this.ownerActive(snapshot);
    try {
      const data = await snapshot.repo.call('/api/v1/' + kind);
      if (!current()) return;
      const spaces = stringsFrom(data, 'spaces'), sessions = stringsFrom(data, 'sessions');
      if (kind === 'pins') this.applyPins(spaces, sessions, snapshot.client);
      else this.applyMutes(spaces, sessions, stringsFrom(data, 'allowed', true), snapshot.client);
    } catch (failure) {
      if (current()) this.fail(failure as Error);
    } finally {
      if (this.preferenceReads.get(key) === snapshot) this.preferenceReads.delete(key);
    }
  }

  private async changePreference(kind: string, key: string, space: boolean, row: ResourceRow): Promise<boolean> {
    if (!this.client || this.busy) return false;
    const path = '/api/v1/' + kind, snapshot = this.captureRow(row, path);
    if (!snapshot || this.blocked(snapshot, path)) return false;
    const ticket = this.beginAction(snapshot); this.error = '';
    try {
      const current = await snapshot.repo.call(path);
      if (!this.active(snapshot)) return false;
      const spaces = stringsFrom(current, 'spaces'), sessions = stringsFrom(current, 'sessions');
      if (kind === 'pins') {
        const nextSpaces = space ? toggleKey(spaces, key) : spaces;
        const existing = this.sessionPins(row, sessions);
        const nextSessions = space ? sessions : existing.length ? sessions.filter(pin => !existing.includes(pin)) : sessions.concat([key]);
        const body = Wire.payload(['spaces', 'sessions'], [nextSpaces, nextSessions]);
        if (!this.active(snapshot) || this.blocked(snapshot, path)) return false;
        await snapshot.repo.call(path, 'PUT', body, '', (): boolean => this.active(snapshot));
        if (!this.ownerActive(snapshot)) return false;
        this.releaseFreeze();
        this.applyPins(nextSpaces, nextSessions, snapshot.client);
        this.refreezeAfterFilter();
        return true;
      }
      const allowed = stringsFrom(current, 'allowed', true);
      const nextSpaces = space ? toggleKey(spaces, key) : spaces;
      const nextSessions = space ? sessions : toggleKey(sessions, key);
      const nextAllowed = space ? allowed : removeKey(allowed, key);
      const body = Wire.payload(['spaces', 'sessions', 'allowed'], [nextSpaces, nextSessions, nextAllowed]);
      if (!this.active(snapshot) || this.blocked(snapshot, path)) return false;
      await snapshot.repo.call(path, 'PUT', body, '', (): boolean => this.active(snapshot));
      if (!this.ownerActive(snapshot)) return false;
      this.applyMutes(nextSpaces, nextSessions, nextAllowed, snapshot.client); return true;
    } catch (failure) { if (this.active(snapshot)) this.fail(failure as Error); return false; }
    finally { this.finishAction(ticket); }
  }

  private applyPins(spaces: string[], sessions: string[], owner: ClientModel): void {
    this.preferenceReads.delete('pins:' + owner.scope());
    const preferences = this.preferences.get(owner.scope()) || new AgentPreferences(); preferences.pinsSpaces = spaces.slice(); preferences.pinsSessions = sessions.slice();
    this.preferences = new Map(this.preferences).set(owner.scope(), preferences);
    if (owner === this.client) { this.pinsSpaces = spaces.slice(); this.pinsSessions = sessions.slice(); } this.rebuild();
  }
  private applyMutes(spaces: string[], sessions: string[], allowed: string[], owner: ClientModel): void {
    this.preferenceReads.delete('mutes:' + owner.scope());
    const preferences = this.preferences.get(owner.scope()) || new AgentPreferences(); preferences.mutesSpaces = spaces.slice(); preferences.mutesSessions = sessions.slice(); preferences.mutesAllowed = allowed.slice();
    this.preferences = new Map(this.preferences).set(owner.scope(), preferences);
    if (owner === this.client) { this.mutesSpaces = spaces.slice(); this.mutesSessions = sessions.slice(); this.mutesAllowed = allowed.slice(); } this.rebuild();
  }

  private async refreshAfterMutation(snapshot: AgentOwnerSnapshot): Promise<void> {
    try { await snapshot.client.refresh(); } catch (_) { /* the acknowledged mutation stays authoritative; a later list event refreshes rows */ }
  }

  private patchState(row: ResourceRow, state: string): void {
    this.patchStates([row], state);
  }

  private patchStates(rows: ResourceRow[], state: string): void {
    const keys = new Set<string>(rows.map((row: ResourceRow) => rowKey(row)));
    const patch = (items: ResourceRow[]): ResourceRow[] => items.map((item: ResourceRow) => {
      if (!keys.has(rowKey(item))) return item;
      const next = item.copy(), data = next.data();
      if (state === 'idle') {
        const work = Wire.object(data, 'work');
        if (Wire.bool(work, 'just_finished')) { work['just_finished'] = false; data['work'] = work; }
      }
      data['state'] = state; next.raw = JSON.stringify(data); next.state = state; return next;
    });
    this.latestSourceRows = patch(this.latestSourceRows); this.historyRows = patch(this.historyRows); this.rebuild();
  }

  private async loadHistory(client: ClientModel, revision: number, refreezeAfterLoad: boolean = false): Promise<void> {
    if (!this.history || !this.historySupported() || client.demo) { if (refreezeAfterLoad) this.refreezeAfterFilter(); return; }
    const request = ++this.historyRequest, machine = this.machineFilter;
    const owners = new Set<ClientModel>(this.shownOwners(client));
    this.loading = true; this.error = ''; const rows: ResourceRow[] = [];
    try {
      for (const owner of owners) {
        if (!this.loadCurrent(client, revision) || request !== this.historyRequest || machine !== this.machineFilter) return;
        if (!owner.features.includes('agent_session_archives')) continue;
        const snapshot = this.capture(owner); if (!snapshot) continue;
        const machineId = this.archiveMachineFor(machine, owner, client);
        if (machineId === undefined) continue;
        const current = (): boolean => this.loadCurrent(client, revision) && this.ownerActive(snapshot) &&
          request === this.historyRequest && machine === this.machineFilter;
        try {
          const archived = await owner.archives.read(path => snapshot.repo.call(path), owner.profile.id || '', owner.profile.manager, machineId, current);
          if (!current()) return;
          archived.forEach((row: ResourceRow) => {
            if (shouldShowBotmuxSessionInAgents(row.readData(), owner.showBotmux, owner.showBotmuxSupported, owner.demo)) {
              rows.push(row);
            }
          });
        } catch (failure) { if (this.ownerActive(snapshot)) this.fail(failure as Error); }
      }
      if (!this.loadCurrent(client, revision) || request !== this.historyRequest || machine !== this.machineFilter) return;
      if ((refreezeAfterLoad || !this.historyLoaded) && this.readingDetail) { this.freezeSuppressed = false; this.frozenGroups = undefined; }
      this.historyRows = rows; this.historyLoaded = true; this.latestSourceRows = rows.slice(); this.rebuild();
    } finally { if (this.loadCurrent(client, revision) && request === this.historyRequest) { this.loading = false; if (refreezeAfterLoad && this.freezeSuppressed) this.refreezeAfterFilter(); } }
  }

  private archiveMachineFor(filter: string, owner: ClientModel, root: ClientModel): string | undefined {
    if (!filter) return '';
    if (!filter.startsWith('[') && !filter.includes('|')) return filter;
    let parts: string[] = [];
    if (filter.startsWith('[')) {
      try { parts = JSON.parse(filter) as string[]; } catch (_) { return undefined; }
      if (!Array.isArray(parts) || parts.length !== 3 || !parts.every((part: string) => typeof part === 'string')) return undefined;
    } else {
      parts = filter.split('|');
      if (parts.length === 2) {
        const group = root.directoryOwners().some((candidate: ClientModel) => candidate.profile.id === parts[0]);
        parts = group ? [parts[0], '', parts[1]] : ['', parts[0], parts[1]];
      }
    }
    if (parts.length !== 3 || !parts[2] || parts[0] && parts[0] !== owner.profile.id || parts[1] && parts[1] !== owner.profile.manager) return undefined;
    return parts[2];
  }

  private rowsForClient(client: ClientModel | undefined): ResourceRow[] {
    if (!client) return [];
    return (this.projectRows || (client.directoryReady ? client.directorySessions : client.sessions)).filter((row: ResourceRow) => {
      if (row.kind !== 'session' || !this.includesHub(row.group)) return false;
      const data = row.readData();
      const owner = client.directoryOwnerFor(row) || client;
      return !Wire.bool(data, 'archived') && !Wire.bool(data, 'assistant') &&
        shouldShowBotmuxSessionInAgents(data, owner.showBotmux, owner.showBotmuxSupported, owner.demo);
    });
  }

  syncSelected(client: ClientModel): void {
    const selected = this.externalSelection || client.selected;
    if (!selected.kind) { if (this.externalSelection) this.selectedKey = ''; return; }
    const key = selected.kind === 'session' ? rowKey(selected) : '';
    const next = key && this.sourceRows.some((row: ResourceRow) => rowKey(row) === key) ? key : '';
    if (next === this.selectedKey) return;
    this.selectedKey = next; this.saveViewLater();
  }

  private releaseFreeze(): void {
    if (!this.readingDetail) return;
    this.freezeSuppressed = true; this.frozenGroups = undefined;
  }

  quickCountsKnown(): boolean { return this.sourceReady() && !this.loading && Object.keys(this.filterCounts).length > 0; }

  private sourceReady(): boolean { return !this.openingView && (this.history ? this.historyLoaded : !!this.client && (this.client.directoryReady || this.client.sessionsReady) && !this.client.directoryLoading); }

  private refreezeAfterFilter(): void {
    if (!this.readingDetail) return;
    this.freezeSuppressed = false;
    if (this.sourceReady() || this.groups.length > 0) this.frozenGroups = this.copyGroups(this.groups);
  }

  updateSupervisorCards(client: ClientModel, queue?: AgentDecisionQueue): void {
    if (!this.isBoundTo(client)) return;
    const had = this.supervisorQueue?.cards?.length || 0;
    this.supervisorQueue = queue;
    // Only a session from an older manager is decided with these cards; its own view already is.
    if ((had || queue?.cards?.length) && this.latestSourceRows.some((row: ResourceRow): boolean => !rowView(row))) this.rebuild();
  }

  private effectiveKept(): string[] {
    const merged: string[] = [];
    const seen = new Set<string>();
    const add = (id: string): void => {
      if (id && !seen.has(id)) { seen.add(id); merged.push(id); }
    };
    if (this.frozenGroups) {
      this.frozenGroups.forEach((group) => group.memberIds.forEach(add));
    }
    if (this.quickFilter !== 'all') {
      this.filterKept.forEach(add);
    }
    return merged;
  }

  private workingOrder: WorkingPeerOrder | undefined;

  workingPriority(row: ResourceRow): number | undefined {
    const view = this.familyView(row);
    return viewPhase(view) === 'working' ? view.rank : undefined;
  }

  private stabilizeWorking(groups: CoreAgentListGroup[], unpinned: string[], byId: Map<string, ResourceRow>): string[] {
    // Archived history keeps its date order. Entering Recent or changing filters starts a fresh projection;
    // subsequent heartbeats preserve running peers within the chronological slots picked by that view.
    if (this.history) { this.workingOrder = undefined; return unpinned; }
    const scope = JSON.stringify([this.viewScope, this.groupingMode, this.quickFilter, this.machineFilter,
      this.currentHubOnly, this.search]);
    const next = new WorkingPeerOrder(scope, this.workingOrder);
    const ranks = new Map<string, number>();
    byId.forEach((row: ResourceRow, id: string) => {
      const rank = this.workingPriority(row);
      if (rank !== undefined) ranks.set(id, rank);
    });
    const workingRank = (id: string): number | undefined => ranks.get(id);
    const idOf = (id: string): string => id;
    const inventory = next.arrange('inventory', unpinned, idOf, workingRank);
    const sectionPriority = (group: CoreAgentListGroup): number | undefined => {
      const first = byId.get(group.rows[0]);
      if (!first || group.id === 'pinned' || group.id.startsWith('state/') || this.isSpacePinned(first) || this.isSpaceMuted(first)) return undefined;
      let priority = Number.MAX_SAFE_INTEGER;
      for (const id of group.rows) {
        const rank = ranks.get(id);
        if (rank === undefined) return undefined;
        priority = Math.min(priority, Math.floor(rank / 10));
      }
      return priority;
    };
    if (this.groupingMode === 'space') {
      const ordered = next.arrange('spaces', groups, (group: CoreAgentListGroup): string => group.id,
        (group: CoreAgentListGroup): number | undefined => group.parent ? undefined : sectionPriority(group));
      if (ordered !== groups) ordered.forEach((group: CoreAgentListGroup, index: number) => { groups[index] = group; });
    }
    if (this.groupingMode === 'app') {
      // Only the implicit recency tie between projects of the same app is sticky. Codex project
      // indices and the catch-all bucket retain the explicit position given by the app projection.
      for (let i = 0; i < groups.length; i++) {
        if (groups[i].presentation !== 'app-project') continue;
        const start = i, parent = groups[i].parent;
        while (i + 1 < groups.length && groups[i + 1].presentation === 'app-project' && groups[i + 1].parent === parent) i++;
        const siblings = groups.slice(start, i + 1);
        const ordered = next.arrange('projects/' + parent, siblings, (group: CoreAgentListGroup): string => group.id,
          (group: CoreAgentListGroup): number | undefined => {
            if (!group.title || group.fixedProjectOrder) return undefined;
            return sectionPriority(group);
          });
        if (ordered !== siblings) ordered.forEach((group: CoreAgentListGroup, index: number) => {
          groups[start + index] = group;
          group.firstProject = index === 0;
          group.lastProject = index === ordered.length - 1;
        });
      }
    }
    // Harmony asks for ordinary rows from the core, not synthetic tab headers. Pin sections retain
    // their chosen order. Filtering/folding/capping still admits the members selected by each layout.
    for (const group of groups) {
      if (group.id === 'pinned' || group.presentation === 'app-parent') continue;
      const ordered = next.arrange(group.id, group.rows, idOf, workingRank);
      if (ordered === group.rows) continue;
      group.rows = ordered;
      if (group.folded || !group.visible_rows.length) continue;
      if (group.capped) group.visible_rows = ordered.slice(0, group.visible_rows.length);
      else {
        const visible = new Set(group.visible_rows);
        group.visible_rows = ordered.filter((id: string) => visible.has(id));
      }
    }
    this.workingOrder = next;
    return inventory;
  }

  rebuild(): void {
    const latestById = new Map<string, ResourceRow>();
    this.latestSourceRows.forEach((row: ResourceRow) => latestById.set(coreRowId(row), row));
    if (this.keepSeenUnread && this.shownUnseenThisVisit.size > 0) {
      this.shownUnseenThisVisit.forEach((place: string, id: string) => {
        const row = latestById.get(id);
        if (row && !this.rowUnseenPlace(row)) this.seenThisVisit.set(id, place);
      });
    }
    Array.from(this.seenThisVisit.keys()).forEach((id: string) => {
      if (!latestById.has(id)) this.seenThisVisit.delete(id);
    });
    let groups: CoreAgentListGroup[];
    let counts: Record<string, Object>;
    const byId = new Map<string, ResourceRow>();
    let unpinned: string[];
    let unreadIds: string[];
    let matchedMembers: string[] | undefined;
    const previousViews = this.displayViews;
    try {
      let sourceRows = this.latestSourceRows;
      if (this.runningTerminalOnly && this.client) {
        const owners = this.shownOwners(this.client);
        const machines: ActiveTerminalMachineInput[] = owners.flatMap((owner: ClientModel): ActiveTerminalMachineInput[] =>
          owner.machines.map((m: ResourceRow): ActiveTerminalMachineInput => ({
            id: m.id,
            group: owner.profile.id,
            manager: m.manager || owner.profile.manager,
            online: machineOnline(m)
          }))
        );
        interface TaggedRow extends ActiveTerminalAgentInput { row: ResourceRow; }
        const tagged: TaggedRow[] = sourceRows.map((row: ResourceRow): TaggedRow => {
          const data = row.readData();
          return {
            row,
            machineId: rowMachine(row),
            sessionId: rowSession(row),
            machineGroup: row.group,
            machineManager: row.manager,
            paneId: Wire.text(data, 'pane_id'),
            paneSource: Wire.text(data, 'pane_source') || undefined,
            source: Wire.text(data, 'source') || undefined,
            spaceKind: Wire.text(data, 'space_kind') || undefined,
            host: Wire.text(data, 'host') || undefined,
            sourceKind: Wire.text(data, 'source_kind') || undefined,
            sourceInstanceId: Wire.text(data, 'source_instance_id') || undefined,
            state: row.state || Wire.text(data, 'state'),
            status: Wire.text(data, 'status'),
            hiddenByDirectory: Wire.bool(data, 'hidden_by_directory'),
            archived: Wire.bool(data, 'archived'),
            assistant: Wire.bool(data, 'assistant')
          };
        });
        sourceRows = filterActiveTerminalAgents<TaggedRow>(tagged, machines, true).map((item: TaggedRow) => item.row);
      }
      const prepared = this.filterAndFoldAgentRows(sourceRows);
      this.sideFold = prepared.fold;
      const relations = sessionRelations(
        prepared.listed,
        unavailableSessionSources(this.client?.directoryOwners() || []),
        this.relations,
        prepared.sideFoldGroups
      );
      relations.rows.forEach(row => byId.set(coreRowId(row), row));
      const input = this.makeListInput(relations);
      const projection = this.adapter.project(input);
      groups = phoneAgentGroups(input,projection);
      unpinned = projection.unpinned || [];
      unreadIds = projection.unread_shown || [];
      matchedMembers = projection.matchedMembers;
      this.searchFamilyHits = this.search.trim() && matchedMembers ? new Set<string>(matchedMembers) : undefined;
      this.filterCounts = projection.filter_counts || {};
      counts = projection.counts || {};
      // The core matches the query (including machine and quick filters) before it hides
      // offline rows from its ordinary groups. Offer those readable matches once.
      if (this.search.trim() && projection.filtered) {
        const grouped = new Set(groups.flatMap(group => group.rows));
        const offline = projection.filtered.filter(id => {
          const row = byId.get(id);
          if (!row || row.state !== 'offline' || grouped.has(id) || !relations.find(row)) return false;
          return Wire.bool(Wire.object(row.readData(), 'capabilities'), 'read', true);
        });
        if (offline.length) groups = groups.concat([{id:'state/offline', title:'', rows:offline, visible_rows:offline, folded:false}]);
      }
      this.relations = relations;
      this.agentIntroducedUnreadCount = Wire.number(projection.counts, 'agentIntroducedUnread');
    } catch (_) {
      // Preserve both rows and action authority from the same successful snapshot.
      this.displayViews = previousViews;
      this.error = 'failed';
      return;
    }
    this.sourceRows = this.relations.rows;
    if (this.client) this.syncSelected(this.client);
    const nextShownUnseen = new Map<string, string>();
    this.sourceRows.forEach((row: ResourceRow) => {
      const place = this.rowUnseenPlace(row);
      if (place) nextShownUnseen.set(coreRowId(row), place);
    });
    this.shownUnseenThisVisit = nextShownUnseen;
    const heldSeenSet = new Set<string>();
    groups.forEach((group) => (group.held_seen || []).forEach((id: string) => heldSeenSet.add(id)));
    this.heldSeenCount = heldSeenSet.size;
    this.unreadShownRows = unreadIds.flatMap((id: string): ResourceRow[] => {
      const row = byId.get(id);
      return row ? [row] : [];
    });
    const unreadSet = new Set<string>(unreadIds);
    const activeUnreadSet = new Set<string>();
    this.sourceRows.forEach((row: ResourceRow) => {
      const id = coreRowId(row);
      const v = rowView(row);
      const isUnread = unreadSet.has(id) || (v ? viewStatusKey(v) === 'unread' : Wire.text(row.readData(), 'state') === 'unread');
      if (isUnread) activeUnreadSet.add(id);
    });
    if (this.quickFilter !== 'all' && !this.readingDetail) {
      const nextKept = new Set<string>(this.filterKept.filter((id: string) => byId.has(id)));
      if (matchedMembers) matchedMembers.forEach((id: string) => nextKept.add(id));
      else groups.forEach((group) => group.rows.forEach((id: string) => { if (byId.has(id)) nextKept.add(id); }));
      this.filterKept = Array.from(nextKept);
      this.keptSeenCount = this.quickFilter === 'unread'
        ? Math.max(this.filterKept.filter((id: string) => !activeUnreadSet.has(id)).length, this.heldSeenCount)
        : 0;
      if (this.keepSeenUnread && this.viewScope) this.retainedKeptByScope.set(this.viewScope, this.filterKept.slice());
    } else if (this.quickFilter === 'all' && this.filterKept.length) {
      this.filterKept = [];
      this.keptSeenCount = 0;
      if (this.viewScope) this.retainedKeptByScope.delete(this.viewScope);
    } else if (this.quickFilter !== 'unread') {
      this.keptSeenCount = 0;
    }
    const needs = this.needsGroup(groups, byId);
    const nextCounts: Record<string, number> = {};
    ['needsYou', 'unread', 'working', 'backgroundWaiting'].forEach((key: string) => {
      nextCounts[key] = Wire.number(this.filterCounts, key, Wire.number(counts, key));
    });
    if (JSON.stringify(nextCounts) !== JSON.stringify(this.counts)) this.counts = nextCounts;
    if (this.readingDetail && !this.freezeSuppressed && this.frozenGroups) {
      const frozenIds = new Set<string>(this.frozenGroups.flatMap((group) => group.memberIds));
      const rowsById = new Map<string, ResourceRow>();
      groups.forEach((group) => group.visible_rows.forEach((id) => {
        const row = byId.get(id);
        if (frozenIds.has(id) && row) rowsById.set(id, row);
      }));
      this.groups = this.frozenGroups.map((group) => {
        const copy = this.copyGroup(group);
        const projected = groups.find((entry) => entry.id === group.id);
        if (projected) {
          copy.folded = projected.folded;
          copy.heldSeenIds = Array.isArray(projected.held_seen) ? projected.held_seen.slice() : copy.heldSeenIds;
        }
        copy.rows = [];
        if (group.presentation !== 'app-parent' && !copy.folded) {
          const previous = group.presentation ? group.rows.map((row:ResourceRow)=>coreRowId(row)) : group.memberIds;
          previous.forEach((id: string) => { const row = (group.id === NEEDS_GROUP ? byId : rowsById).get(id); if (row) copy.rows.push(row); });
        }
        return copy;
      }).filter((group) => group.rows.length > 0 || group.totalRowCount > 0);
      return;
    }
    unpinned = this.stabilizeWorking(groups, unpinned, byId);
    this.unpinnedRows = unpinned.flatMap((id:string):ResourceRow[]=>{ const row=byId.get(id); return row ? [row] : []; });
    this.groups = groups.map((group) => {
      const native = new AgentWorkspaceGroup(group.id, '', group.title, '', '', '', '', '');
      native.folded = group.folded; native.parent = group.parent || '';
      native.stateCounts = group.state_counts || (group.id.startsWith('machine/') ? this.stateCounts(group.rows, byId) : {});
      native.spoken = group.spoken || ''; native.totalRowCount = group.rows.length;
      native.memberIds = group.rows.slice();
      native.heldSeenIds = Array.isArray(group.held_seen) ? group.held_seen.slice() : [];
      native.presentation = group.presentation || ''; native.titleKey = group.titleKey || ''; native.capped = !!group.capped; native.subtitle=group.subtitle || '';
      native.firstProject=!!group.firstProject; native.lastProject=!!group.lastProject;
      native.showMachine = group.id.startsWith('machine/');
      native.rows = [];
      group.visible_rows.forEach((id: string) => { const row = byId.get(id); if (row) native.rows.push(row); });
      return native;
    });
    if (needs && !this.groups.some((group: AgentWorkspaceGroup) => group.id === NEEDS_GROUP)) this.groups.unshift(needs);
    if (this.readingDetail && this.sourceReady() && !this.freezeSuppressed && !this.frozenGroups) this.frozenGroups = this.copyGroups(this.groups);
  }

  // Project search renders the same Agent groups, with its own query, machine and quick filter.
  // The standalone Agents view persists its own filters independently.
  setProjectSearch(root:ClientModel, rows:ResourceRow[], query:string, quick:string, machine:string, grouping:string,
    decisions:AgentDecisionQueue): void {
    if (this.standaloneView || !this.isBoundTo(root)) return;
    this.projectRows=rows; this.search=query; this.quickFilter=quick; this.supervisorQueue=decisions;
    const filter = this.machineForShownHub(machine);
    if (filter !== this.machineFilter) this.machineFilterName = '';
    this.machineFilter = filter;
    this.preferredGrouping=AGENT_GROUPINGS.includes(grouping) ? grouping : this.defaultGrouping;
    this.groupingMode=this.resolvedGrouping();
    this.latestSourceRows=this.rowsForClient(root);
    this.rebuild();
  }

  // Projects shares the Agents search and pane-source projection, with its own machine, query and reading position.
  repositoryQuery(root:ClientModel, sessions:ResourceRow[], query:string, quick:string, machine:string):CoreAgentListProjection {
    const bound = this.isBoundTo(root);
    const machines = root.directoryMachines.map((row:ResourceRow):Record<string,Object> =>
      ({ 'id':row.id, 'name':row.title, 'group':row.group, 'manager':row.manager }));
    const prepared = this.filterAndFoldAgentRows(sessions);
    return this.adapter.project({
      rows:this.listRows(prepared.listed), includeSourceFilters:true, grouping:'repo', quick, query, machineFilter:machine,
      // `now` lets the core resolve a `since:` window; the projection never reads a clock, so without it
      // every row would fall outside the window and the search would come back empty.
      kept:[], history:false, reading:false, machines,
      coreSettings:{ 'sort':'state', 'include_filter_counts':true, 'agent_view':true, 'now':new Date().toISOString() },
      interactions:this.viewCards(),
      preferencesFor:(row:AgentListRow):AgentListPreferences => bound ? this.preferencesFor(row.source as ResourceRow) : new AgentPreferences(),
      machineIdentity:(row:AgentListRow):string => rowMachine(row.source as ResourceRow),
      machineName:(row:AgentListRow):string => root.machineName(rowMachine(row.source as ResourceRow))
    });
  }

  private listRows(source:ResourceRow[]):AgentListRow[] {
    return source.map((row:ResourceRow):AgentListRow => {
      const raw = row.data();
      raw['machine_id'] = rowMachine(row); raw['session_id'] = rowSession(row); raw['title'] = row.title;
      raw['cwd'] = row.path; raw['state'] = row.state; raw['manager'] = row.manager; raw['app_hub_group'] = row.group;
      return {id:coreRowId(row), raw, source:row};
    });
  }

  // The pending cards a session from an older manager is decided with (the core's AgentView fallback); the
  // manager's own Session.view already carries them.
  private viewCards(): Record<string, Object>[] {
    const queue = this.supervisorQueue;
    if (!queue) return [];
    return queue.cards.map((card: AgentDecisionCard): Record<string, Object> => ({
      'app_hub_group': card.owner.profile.id, 'manager': card.manager, 'machine_id': card.machine, 'session_id': card.session,
      'id': card.request.id, 'kind': card.request.kind, 'delegating': interactionIsDelegated(card.request) }));
  }

  sessionDisplayView(row: ResourceRow): AgentView {
    return this.displayViews.get(row) || displayView(row);
  }

  /** The most urgent phase of the folded family. A parent's own reason survives a tie. */
  familyView(row: ResourceRow, relations: SessionRelations = this.relations): AgentView {
    let view = this.sessionDisplayView(row);
    for (const child of relations.children(row)) {
      if (this.isPinned(child)) continue;
      const childView = this.sessionDisplayView(child);
      if (childView.phase !== view.phase && childView.rank < view.rank) view = childView;
    }
    return view;
  }

  familyState(row: ResourceRow, relations: SessionRelations = this.relations): string {
    const phase = viewPhase(this.familyView(row, relations));
    return phase === 'done' ? 'unread' : phase === 'idle' && row.state === 'offline' ? 'offline' : phase;
  }

  /** Batch legacy fallback per manager with the same pending cards and mutes the core list reads. */
  private updateDisplayViews(rows: ResourceRow[]): void {
    const managers = new Map<string, ResourceRow[]>();
    for (const row of rows) {
      const key = JSON.stringify([row.group, row.manager]);
      const group = managers.get(key);
      if (group) group.push(row);
      else managers.set(key, [row]);
    }
    const views = new Map<ResourceRow, AgentView>();
    managers.forEach((group: ResourceRow[]) => {
      const first = group[0];
      const cards: AgentViewCard[] = (this.supervisorQueue?.cards || [])
        .filter((card: AgentDecisionCard): boolean => card.manager === first.manager && (card.owner.profile.id || '') === first.group)
        .map((card: AgentDecisionCard): AgentViewCard => ({
          machine_id: card.machine, session_id: card.session, id: card.request.id, kind: card.request.kind,
          delegating: interactionIsDelegated(card.request)
        }));
      const resolved = agentViews(group, cards, (row: ResourceRow): boolean => this.isMuted(row), new Set<string>());
      group.forEach((row: ResourceRow, index: number) => views.set(row, resolved[index]));
    });
    this.displayViews = views;
  }

  /** Every agent that waits for the user, once, above the computers and spaces whose folds could hide it.
   * A family whose folded side chat or subtask waits is listed by its parent row, as the core sorts it. */
  private needsGroup(groups: CoreAgentListGroup[], byId: Map<string, ResourceRow>): AgentWorkspaceGroup | undefined {
    if (groups.some((group: CoreAgentListGroup) => group.id === NEEDS_GROUP) || this.groupingMode === 'state' || this.search.trim() || (this.quickFilter !== 'all' && this.quickFilter !== 'needsYou')) return undefined;
    const ids: string[] = [], rows: ResourceRow[] = [], seen = new Set<string>();
    groups.forEach((group: CoreAgentListGroup) => group.rows.forEach((id: string) => {
      const row = byId.get(id);
      if (!row || this.familyState(row) !== 'needs_you' || seen.has(id)) return;
      seen.add(id); ids.push(id); rows.push(row);
    }));
    if (!rows.length) return undefined;
    const group = new AgentWorkspaceGroup(NEEDS_GROUP, '', '', '', '', '', '', '', rows);
    group.memberIds = ids;
    return group;
  }

  /** A computer's header counts what its folded rows hide, as the core does for spaces. */
  private stateCounts(ids: string[], byId: Map<string, ResourceRow>): Record<string, Object> {
    const counts: Record<string, Object> = {};
    let unknown = 0;
    ids.forEach((id: string) => {
      const row = byId.get(id), state = row ? this.familyState(row) : '';
      if (STATE_COUNT_KEYS.includes(state)) counts[state] = Wire.number(counts, state) + 1;
      else unknown++;
    });
    if (unknown) counts['unknown'] = unknown;
    return counts;
  }

  private makeListInput(relations: SessionRelations = this.relations): AgentListInput {
    this.updateDisplayViews(relations.rows);
    const searching = !!this.search.trim();
    const anyShownQuiet = this.anyShownOwnerQuietActive();
    const rows: AgentListRow[] = relations.rows.map((row: ResourceRow): AgentListRow => {
      // Projection overrides are top-level. Keep the wire snapshot intact for row rendering and search.
      const data = row.readData();
      const raw: Record<string, Object> = {};
      for (const key of Object.keys(data)) {
        if (searching || key !== 'last_text') raw[key] = data[key];
      }
      raw['machine_id'] = rowMachine(row); raw['session_id'] = rowSession(row); raw['title'] = row.title;
      raw['cwd'] = row.path; raw['state'] = row.state; raw['manager'] = row.manager; raw['app_hub_group'] = row.group;
      const root = relations.root(row);
      const view = this.familyView(row, relations);
      const own = this.sessionDisplayView(row);
      raw['view'] = own as Object;
      // Preserve canonical provenance on row.data(). Project effective quiet state per resolved row owner
      // so list folding and canPromoteUnread() agree across mixed-owner quiet policies.
      // persona-core only reads `is_subagent` inside `is_agent_introduced()` (sort/session.rs:316);
      // subagent family grouping uses `familyRoot`, computed from canonical row.readData() above.
      const rowOwner = this.ownerFor(row);
      const rowFlags: QuietUnreadFlags = rowOwner ? this.quietFlagsFor(rowOwner) : { anyQuiet: false, broad: false };
      raw['agent_introduced'] = anyShownQuiet
        ? isQuietUnreadRow(data, rowFlags.anyQuiet, rowFlags.broad)
        : isProjectedAgentIntroducedRow(data, false, false);
      raw['is_subagent'] = false;
      return {id: coreRowId(row), raw, source: row, familyRoot: root && !this.isPinned(row) ? coreRowId(root) : undefined,
        familyView: view === own ? undefined : view as Object as Record<string, Object>};
    });
    const coreSettings: Record<string, Object> = { 'inventory': searching, 'sort': 'state', 'folded': this.quickFilter !== 'all' && this.filterKept.length > 0 && !this.folded.includes('state/idle') && !this.folded.includes('!state/idle') ? this.folded.concat(['!state/idle']) : this.folded, 'expanded_idle': this.expandedIdle, 'expanded_quiet': this.expandedQuiet,
      'compact': this.compactDisplay, 'history': this.history, 'include_filter_counts': true, 'held': this.heldSession,
      'held_seen': this.heldSeenPayload(),
      'hide_agent_introduced_unread': this.hidesAgentIntroducedUnread(),
      'agent_view': true };
    // Only a search can contain a time window. A clock value on every ordinary refresh invalidates the native sort cache.
    if (searching) coreSettings['now'] = new Date().toISOString();
    return {rows, includeSourceFilters:true, history: this.history, grouping: this.groupingMode, quick: this.quickFilter,
      machineFilter: this.machineFilter, query: this.search, reading: this.readingDetail,
      kept: this.effectiveKept(),
      machines: (this.client ? this.shownOwners(this.client) : []).flatMap((owner: ClientModel): Record<string, Object>[] => {
        const current: Record<string, Object>[] = owner.machines.map((row: ResourceRow): Record<string, Object> =>
          ({ 'id': row.id, 'name': row.title, 'group': owner.profile.id, 'manager': row.manager || owner.profile.manager }));
        this.historyRows.filter((session) => (session.group || owner.profile.id) === owner.profile.id && session.manager === owner.profile.manager)
          .forEach((session) => {
            if (!current.some((machine) => machine['id'] === rowMachine(session))) {
              current.push({ 'id': rowMachine(session), 'name': this.ownerFor(session)?.machineName(rowMachine(session)) || rowMachine(session),
                'group': owner.profile.id, 'manager': session.manager });
            }
          });
        return current;
      }),
      coreSettings,
      interactions: this.viewCards(),
      preferencesFor: (row: AgentListRow): AgentListPreferences => this.preferencesFor(row.source as ResourceRow),
      machineIdentity: (row: AgentListRow): string => this.machineIdentity(row.source as ResourceRow),
      machineName: (row: AgentListRow): string => {
        const source = row.source as ResourceRow;
        const machine = this.ownerFor(source)?.machines.find((item: ResourceRow) => item.id === rowMachine(source) && item.manager === source.manager);
        return machine?.title || rowMachine(source);
      }};
  }

  private copyGroup(group: AgentWorkspaceGroup): AgentWorkspaceGroup {
    const copy = new AgentWorkspaceGroup(group.id, group.machineId, group.machineName, group.repositoryPath, group.repositoryName,
      group.worktreePath, group.worktreeName, group.branch, group.rows.slice());
    copy.showMachine = group.showMachine; copy.showRepository = group.showRepository; copy.showWorktree = group.showWorktree;
    copy.presentation = group.presentation; copy.titleKey = group.titleKey; copy.capped = group.capped; copy.subtitle=group.subtitle;
    copy.firstProject=group.firstProject; copy.lastProject=group.lastProject;
    copy.folded = group.folded; copy.parent = group.parent; copy.stateCounts = group.stateCounts;
    copy.spoken = group.spoken; copy.totalRowCount = group.totalRowCount; copy.memberIds = group.memberIds.slice(); copy.heldSeenIds = group.heldSeenIds.slice(); return copy;
  }

  private copyGroups(groups: AgentWorkspaceGroup[]): AgentWorkspaceGroup[] { return groups.map((group: AgentWorkspaceGroup) => this.copyGroup(group)); }

  private fail(failure: Error): void {
    const detail = failure as Error as Object as Record<string, Object>;
    this.error = Wire.bool(detail, 'resultPending') ? 'pending' : Wire.bool(detail, 'resultUnknown') ? 'result_unknown' :
      Wire.text(detail, 'message') === 'pending_action' ? 'pending_action' : Wire.text(detail, 'message') === 'invalid_preferences' ? 'failed' : 'failed';
  }

  private saveViewLater(): void {
    if (!this.standaloneView) return;
    if (this.persistTimer !== -1) clearTimeout(this.persistTimer);
    const client = this.client, revision = this.revision, viewScope = this.viewScope;
    this.persistTimer = setTimeout(() => {
      this.persistTimer = -1;
      if (!client || !this.loadCurrent(client, revision) || this.viewScope !== viewScope) return;
      const values: Object[] = [this.quickFilter, this.preferredGrouping, this.machineFilter, this.search, this.history, this.selectedKey,
        this.folded, this.expandedIdle, this.expandedQuiet, this.machineFilter ? this.machineFilterName : ''];
      client.saveView('agent-workspace', JSON.stringify(Wire.payload(['quick', 'grouping', 'machine', 'search', 'history', 'selected',
        'folded', 'expanded_idle', 'expanded_quiet', 'machine_name'], values)))
        .catch(() => undefined);
    }, 180);
  }
}

function togglePresent(values: string[], key: string): string[] { return values.includes(key) ? values : values.concat([key]); }
