import { common } from '@kit.AbilityKit';
import { ClientModel } from './ClientModel';
import { ResourceRow, Wire } from './Wire';
import { HttpFailure } from '../platform/HubTransport';
import { NativeCalendarEvents } from '../platform/NativeCalendarEvents';
import { nativeLiveView } from '../platform/NativeLiveView';
import { projectOverviewMeetingsForLiveView } from '../core/FleetLiveState';
import { parseActiveRecordingsNow } from '../core/SupervisionFleet';
import { parseUsageHoursResponse } from '../core/TokenUsage';
import type { UsageHoursResponse } from '../core/TokenUsage';
import {
  parseFleetMachine,
  readResourcesMetrics,
  QuotaTileExpiry,
  parseResourcesQuotaAccounts
} from '../core/ResourcesCore';
import type {
  ResourcesFleetMachineInput,
  ResourcesMetricsSnapshot,
  ResourcesQuotaTileSummary,
  ResourcesQuotaAccountInput
} from '../core/ResourcesCore';
import {
  aggregateFleetCpuTrend,
  buildFallbackKnowledgeSummary,
  buildOverviewComputersSummary,
  buildOverviewNeedsYouItems,
  buildOverviewScheduleAndCalendar,
  buildOverviewTokensSummary,
  countOpenOverviewTodos,
  createDemoOverviewSnapshot,
  greetingPeriodForHour,
  isOverviewEndpointUnsupportedStatus,
  fleetCpuTrendSeries,
  parseAttentionMetricsResponse,
  parseKBStatsResponse,
  parseOverviewDigestResponse,
  parseOverviewInteractionsList,
  parseOverviewRoutinesList,
  parseOverviewTodosList,
  mergeOverviewTodoPages,
  mergeOverviewTodoRows
} from '../core/OverviewCore';
import { readAllCursorPages, readCompleteCursorPages } from './TaskRouteCompat';
import type {
  FleetCpuTrendSeries,
  OverviewAttentionMetricsData,
  OverviewCalendarSummary,
  OverviewComputersTileSummary,
  OverviewDigestData,
  OverviewGreetingPeriod,
  OverviewKnowledgeSummary,
  OverviewNeedsYouItem,
  OverviewRawInteraction,
  OverviewRawMeeting,
  OverviewRawRoutine,
  OverviewRawTodo,
  OverviewTokensTileSummary
} from '../core/OverviewCore';

const KB_FALLBACK_KINDS: readonly string[] = ['projects', 'topics', 'docs', 'meetings', 'people', 'events', 'recordings'];

interface OwnedMachineRef {
  readonly machine: ResourcesFleetMachineInput;
  readonly owner: ClientModel;
  readonly scope: string;
  readonly gen: number;
}

interface OverviewOwnerMetrics {
  readonly generation: number;
  readonly scope: string;
  readonly snapshot: ResourcesMetricsSnapshot;
}

/** Whether the target client advertises the Personal To-dos module (roster authoritative, hello fallback). */
function overviewPersonalTodosEnabled(client: ClientModel): boolean {
  const manager = client.profile?.manager || client.rosterDefaultId || '';
  const roster = client.managers || [];
  if (roster.length > 0) {
    const entry = roster.find((row: ResourceRow): boolean => row.id === manager);
    const features = entry ? Wire.strings(entry.data(), 'module_features') : [];
    if (features.includes('module.personal-todos')) return true;
    if (features.includes('modules')) return false;
  }
  const isDefault = !manager || manager === client.rosterDefaultId || roster.length === 0;
  return isDefault && (client.features || []).includes('module.personal-todos');
}

interface SystemMeetingsReadResult {
  meetings: OverviewRawMeeting[];
  ok: boolean;
}

@ObservedV2
export class OverviewModel {
  readonly quotaExpiry: QuotaTileExpiry = new QuotaTileExpiry();
  @Trace loading: boolean = false;
  @Trace greetingPeriod: OverviewGreetingPeriod = greetingPeriodForHour(new Date().getHours());
  @Trace openTodosCount: number = 0;
  @Trace recentNotificationsCount: number = 0;
  @Trace computers: OverviewComputersTileSummary = buildOverviewComputersSummary([]);
  @Trace tokens: OverviewTokensTileSummary = buildOverviewTokensSummary(null, this.computers.fleet, []);
  @Trace knowledge: OverviewKnowledgeSummary | null = null;
  @Trace knowledgeLoaded: boolean = false;
  @Trace knowledgeError: boolean = false;
  @Trace calendar: OverviewCalendarSummary = buildOverviewScheduleAndCalendar([], [], []);
  @Trace needsYou: OverviewNeedsYouItem[] = [];
  @Trace digest: OverviewDigestData | null = null;
  @Trace attention: OverviewAttentionMetricsData | null = null;
  @Trace error: string = '';
  @Trace needsYouError: string = '';
  @Trace scheduleError: string = '';
  @Trace lastLoadedMs: number = 0;

  private loadRevision: number = 0;
  private loadedScope: string = '';
  private loadingGeneration: number = -1;

  reset(): void {
    this.quotaExpiry.clear();
    this.loadRevision++;
    this.loadedScope = '';
    this.loadingGeneration = -1;
    this.loading = false;
    this.greetingPeriod = greetingPeriodForHour(new Date().getHours());
    this.openTodosCount = 0;
    this.recentNotificationsCount = 0;
    this.computers = buildOverviewComputersSummary([]);
    this.tokens = buildOverviewTokensSummary(null, this.computers.fleet, []);
    this.knowledge = null;
    this.knowledgeLoaded = false;
    this.knowledgeError = false;
    this.calendar = buildOverviewScheduleAndCalendar([], [], []);
    this.needsYou = [];
    this.digest = null;
    this.attention = null;
    this.error = '';
    this.needsYouError = '';
    this.scheduleError = '';
    this.lastLoadedMs = 0;
  }

  private cachedTodosFromClient(client: ClientModel): OverviewRawTodo[] {
    const rows: Record<string, Object>[] = [];
    for (const row of client.todos) {
      if (!row.id || !row.title) continue;
      const d = row.data();
      d['id'] = row.id;
      d['title'] = row.title;
      if (row.state) d['status'] = row.state;
      if (row.detail) d['summary'] = row.detail;
      rows.push(d);
    }
    return parseOverviewTodosList(rows);
  }

  private cachedInteractionsFromClient(client: ClientModel): OverviewRawInteraction[] {
    const out: OverviewRawInteraction[] = [];
    for (const dec of client.pendingDecisions) {
      if (!dec.id) continue;
      const rawObj = Wire.parse(dec.raw);
      out.push({
        id: dec.id,
        title: dec.prompt || Wire.text(rawObj, 'title') || Wire.text(rawObj, 'tool') || dec.kind,
        subtitle: dec.machine || '',
        kind: dec.kind || 'decision',
        status: dec.status || 'open',
        machineId: dec.machine || '',
        sessionId: dec.session || '',
        urgent: dec.kind === 'approval' || dec.kind === 'permission' || Wire.bool(rawObj, 'blocking'),
        displayOnly: false,
        updatedAtMs: 0
      });
    }
    return out;
  }

  private async readSystemMeetings(
    hostContext: common.Context | undefined
  ): Promise<SystemMeetingsReadResult> {
    if (!hostContext) return { meetings: [], ok: true };
    try {
      const start = new Date();
      start.setHours(0, 0, 0, 0);
      const end = new Date(start.getTime());
      end.setHours(23, 59, 59, 999);
      const result = await NativeCalendarEvents.readEventsChecked(hostContext, start.getTime(), end.getTime());
      const out: OverviewRawMeeting[] = [];
      for (const ev of result.events) {
        if (!ev.title) continue;
        out.push({
          id: ev.id,
          title: ev.title,
          location: ev.calendarName,
          startMs: ev.startMs,
          endMs: ev.endMs,
          allDay: ev.allDay
        });
      }
      return { meetings: out, ok: result.ok };
    } catch (_) {
      return { meetings: [], ok: false };
    }
  }

  private cachedMachinesFromClient(client: ClientModel): ResourcesFleetMachineInput[] {
    const rows = client.directoryReady && client.directoryMachines.length > 0
      ? client.directoryMachines
      : client.machines;
    const out: ResourcesFleetMachineInput[] = [];
    for (const row of rows) {
      if (!row.id) continue;
      out.push(parseFleetMachine(row.data(), row.id, row.title || row.id, row.state !== 'offline'));
    }
    return out;
  }

  private extractHttpStatus(err: Object): number {
    if (err instanceof HttpFailure) return err.status;
    const rec = err as Record<string, Object>;
    return typeof rec['status'] === 'number' ? (rec['status'] as number) : 0;
  }

  private isAssistantOfflineError(err: Object): boolean {
    if (err instanceof HttpFailure) {
      return err.status === 503 && err.code === 'assistant_offline';
    }
    const rec = err as Record<string, Object>;
    return rec['status'] === 503 && rec['code'] === 'assistant_offline';
  }

  /**
   * Read-only Morning Overview refresh. Strictly issues `GET` calls only.
   */
  async refresh(client: ClientModel, force: boolean = false, hostContext?: common.Context): Promise<void> {
    const scope = client.scope();
    const generation = client.connectionGeneration();
    if (this.loadedScope && this.loadedScope !== scope) {
      this.reset();
    }
    this.loadedScope = scope;
    this.greetingPeriod = greetingPeriodForHour(new Date().getHours());

    if (client.demo) {
      this.loadRevision++;
      this.loadingGeneration = -1;
      this.quotaExpiry.clear();
      const demo = createDemoOverviewSnapshot();
      this.openTodosCount = demo.openTodosCount;
      this.computers = demo.computers;
      this.tokens = demo.tokens;
      this.knowledge = demo.knowledge;
      this.knowledgeLoaded = true;
      this.knowledgeError = false;
      this.calendar = demo.calendar;
      this.needsYou = demo.needsYou;
      this.digest = demo.digest;
      this.attention = demo.attention;
      this.recentNotificationsCount = 2;
      this.error = '';
      this.needsYouError = '';
      this.scheduleError = '';
      this.loading = false;
      this.lastLoadedMs = Date.now();
      return;
    }

    // Populate immediately from client caches so UI feels instantaneous while live GETs run.
    const cachedTodos = this.cachedTodosFromClient(client);
    const cachedMachines = this.cachedMachinesFromClient(client);
    const cachedInteractions = this.cachedInteractionsFromClient(client);
    if (cachedMachines.length > 0 && this.computers.fleet.totalCount === 0) {
      const cachedIncomplete = !client.connected || (client.directoryUnavailable || 0) > 0;
      this.computers = buildOverviewComputersSummary(cachedMachines, [], cachedIncomplete);
      if (this.tokens.today.source === 'none') {
        this.tokens = buildOverviewTokensSummary(null, this.computers.fleet, []);
      }
    }
    if (cachedTodos.length > 0 && this.lastLoadedMs === 0) {
      this.openTodosCount = countOpenOverviewTodos(cachedTodos);
      this.needsYou = buildOverviewNeedsYouItems(cachedInteractions, cachedTodos);
      this.calendar = buildOverviewScheduleAndCalendar([], cachedTodos, []);
    }

    if (!client.connected) {
      this.loadRevision++;
      this.loadingGeneration = -1;
      this.error = 'offline';
      this.needsYouError = 'offline';
      this.scheduleError = 'offline';
      this.loading = false;
      return;
    }
    if (!force && this.loading && this.loadingGeneration === generation) return;

    const rev = ++this.loadRevision;
    this.loadingGeneration = generation;
    this.loading = true;
    const stillCurrent = (): boolean => this.loadRevision === rev && client.owns(generation, scope);
    try {
      const meetingRevision = nativeLiveView.reserveMeetingRevision();
    const requestWidgetScope = typeof client.currentWidgetOwnerScope === 'function'
      ? client.currentWidgetOwnerScope()
      : `${client.profile?.id || ''}\0${client.profile?.manager || ''}\0${client.demo ? '1' : '0'}`;
    const requestWidgetEpoch: number = typeof client.currentWidgetMeetingEpoch === 'function'
      ? client.currentWidgetMeetingEpoch()
      : 0;
    const owners = client.directoryOwners();
    const activeOwners = owners.length > 0 ? owners : [client];

    const ownerSnapshots = new Map<ClientModel, OverviewOwnerMetrics>();
    let metricsAnyOk = false;
    let cpuTrend: Array<number | null> = [];
    let hoursResp: UsageHoursResponse | null = null;
    let hoursOk = false;
    let hoursFreshOk = false;
    let quotaAccounts: ResourcesQuotaAccountInput[] = [];
    let windowsOk = false;
    let windowsFreshOk = false;
    let liveTodos: OverviewRawTodo[] = cachedTodos;
    let openCount: number | undefined;
    let todosOk = false;
    let todosError = '';
    let liveInteractions: OverviewRawInteraction[] = cachedInteractions;
    let interactionsOk = false;
    let interactionsError = '';
    let liveRoutines: OverviewRawRoutine[] = [];
    let routinesOk = false;
    let routinesError = '';
    let liveMeetings: OverviewRawMeeting[] = [];
    let meetingsLoaded = false;
    let calendarError = '';
    let nextKnowledge: OverviewKnowledgeSummary | null = this.knowledge;
    let nextKnowledgeLoaded = this.knowledgeLoaded;
    let nextKnowledgeError = false;
    let kbFreshOk = false;
    let nextDigest: OverviewDigestData | null = null;
    let digestSettledOk = false;
    let nextAttention: OverviewAttentionMetricsData | null = null;
    let attentionSettledOk = false;
    let nextNotifCount = this.recentNotificationsCount;
    let assistantOfflineError = false;
    let anyCoreRequestFailed = false;
    const recordCoreFailure = (err: Object): string => {
      if (isOverviewEndpointUnsupportedStatus(this.extractHttpStatus(err))) return '';
      anyCoreRequestFailed = true;
      if (this.isAssistantOfflineError(err)) {
        assistantOfflineError = true;
        return 'assistant_offline';
      }
      return 'failed';
    };

    const fleetTask = (async (): Promise<void> => {
      await Promise.allSettled(activeOwners.map(async (owner: ClientModel): Promise<void> => {
        if (!owner.connected) return;
        const oGen = owner.connectionGeneration();
        const oScope = owner.scope();
        try {
          const raw = await owner.repo().call('/api/v1/metrics', 'GET');
          if (!owner.owns(oGen, oScope) || !stillCurrent()) return;
          const snapshot = readResourcesMetrics(raw);
          ownerSnapshots.set(owner, { generation: oGen, scope: oScope, snapshot });
          if (snapshot.complete) metricsAnyOk = true;
        } catch (err) {
          recordCoreFailure(err as Object);
        }
      }));
      if (!stillCurrent()) return;
      const seenRefs = new Set<string>();
      const ownedMachineRefs: OwnedMachineRef[] = [];
      for (const owner of activeOwners) {
        const entry = ownerSnapshots.get(owner);
        if (!entry || !owner.connected || !owner.owns(entry.generation, entry.scope)) continue;
        for (const m of entry.snapshot.machines) {
          const key = JSON.stringify([entry.scope, m.id]);
          if (seenRefs.has(key)) continue;
          seenRefs.add(key);
          ownedMachineRefs.push({ machine: m, owner, scope: entry.scope, gen: entry.generation });
        }
      }
      const onlineRefs = ownedMachineRefs.filter((ref: OwnedMachineRef) => ref.machine.online).slice(0, 6);
      const seriesList: FleetCpuTrendSeries[] = [];
      const chartTime = Date.now();
      await Promise.allSettled(onlineRefs.map(async (ref: OwnedMachineRef): Promise<void> => {
        if (!ref.owner.owns(ref.gen, ref.scope) || !stillCurrent()) return;
        const history = await ref.owner.repo().call(
          '/api/v1/machines/' + encodeURIComponent(ref.machine.id) + '/metrics?range=24h', 'GET'
        );
        if (!ref.owner.owns(ref.gen, ref.scope) || !stillCurrent()) return;
        seriesList.push(fleetCpuTrendSeries(history, ref.machine.cores, chartTime));
      }));
      if (stillCurrent()) cpuTrend = aggregateFleetCpuTrend(seriesList);
    })();

    const hoursTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/usage/hours?days=1', 'GET');
        if (stillCurrent()) {
          hoursResp = parseUsageHoursResponse(raw);
          hoursOk = true;
          hoursFreshOk = true;
        }
      } catch (err) {
        if (isOverviewEndpointUnsupportedStatus(this.extractHttpStatus(err as Object))) {
          hoursOk = true;
        } else {
          recordCoreFailure(err as Object);
        }
      }
    })();

    const windowsTask = Promise.allSettled(activeOwners.map(async (owner: ClientModel): Promise<void> => {
      if (!owner.connected) return;
      const oGen = owner.connectionGeneration();
      const oScope = owner.scope();
      try {
        const raw = await owner.repo().call('/api/v1/usage/windows', 'GET');
        if (!owner.owns(oGen, oScope) || !stillCurrent()) return;
        for (const acc of parseResourcesQuotaAccounts(raw)) {
          quotaAccounts.push(acc);
        }
        windowsOk = true;
        windowsFreshOk = true;
      } catch (err) {
        if (isOverviewEndpointUnsupportedStatus(this.extractHttpStatus(err as Object))) {
          windowsOk = true;
        } else {
          recordCoreFailure(err as Object);
        }
      }
    }));

    const kbTask = (async (): Promise<void> => {
      const featureAdvertised = client.features.length === 0 || client.features.includes('kb_stats');
      let tryFallback = !featureAdvertised;
      if (featureAdvertised) {
        try {
          const rawStats = await client.repo().call('/api/v1/kb/stats', 'GET');
          if (!stillCurrent()) return;
          nextKnowledge = parseKBStatsResponse(rawStats);
          nextKnowledgeLoaded = true;
          nextKnowledgeError = false;
          kbFreshOk = true;
          return;
        } catch (err) {
          const status = this.extractHttpStatus(err as Object);
          if (isOverviewEndpointUnsupportedStatus(status)) {
            tryFallback = true;
          } else {
            recordCoreFailure(err as Object);
          }
        }
      }
      if (tryFallback) {
        const counts: Record<string, number> = {};
        let anySuccess = false;
        await Promise.allSettled(KB_FALLBACK_KINDS.map(async (kind: string): Promise<void> => {
          try {
            const rawList = await client.repo().call('/api/v1/kb/' + kind, 'GET');
            if (!stillCurrent()) return;
            const listObj = rawList as Record<string, Object>;
            const arr = Array.isArray(listObj['items'])
              ? (listObj['items'] as Object[])
              : Array.isArray(listObj[kind])
                ? (listObj[kind] as Object[])
                : [];
            counts[kind] = arr.length;
            anySuccess = true;
          } catch (err) {
            recordCoreFailure(err as Object);
          }
        }));
        if (!stillCurrent()) return;
        if (anySuccess) {
          nextKnowledge = buildFallbackKnowledgeSummary(counts);
          nextKnowledgeLoaded = true;
          nextKnowledgeError = false;
          kbFreshOk = true;
          return;
        }
      }
      if (!stillCurrent()) return;
      // Never remain stuck in permanent loading state if KB endpoints fail.
      nextKnowledgeLoaded = true;
      nextKnowledgeError = nextKnowledge === null;
    })();

    const todosTask = (async (): Promise<void> => {
      try {
        // H1 domain cutover + #38498 MA P2 #3/#5: page the canonical Core task list to completion (Core
        // defaults to 50/page; follow next_cursor), and when Personal To-dos is advertised merge the owner
        // reminder page so personal reminders survive the open count, needs-you and calendar projections.
        // The parser accepts {tasks}/{todos}/{items} and the Core phase vocabulary. Any module failure
        // degrades to Core-only; a Core failure keeps the existing caught-empty behavior.
        const tasksRead = await readAllCursorPages('/api/v1/tasks', (path: string): Promise<Record<string, Object>> =>
          client.repo().call(path, 'GET'));
        if (!stillCurrent()) return;
        const first = tasksRead.pages[0];
        const coreOpen = Wire.number(Wire.object(first, 'counts'), 'open', -1);
        if (Wire.has(first, 'tasks') && Number.isSafeInteger(coreOpen) && coreOpen >= 0) openCount = coreOpen;
        if (tasksRead.capped) return;
        let mergedRaw: OverviewRawTodo[] = parseOverviewTodosList(mergeOverviewTodoPages(tasksRead.pages));
        if (overviewPersonalTodosEnabled(client)) {
          try {
            const personalRead = await readCompleteCursorPages('/api/v1/modules/personal-todos/items',
              (path: string): Promise<Record<string, Object>> => client.repo().call(path, 'GET'));
            if (stillCurrent() && personalRead.pages.length > 0 &&
              (Wire.has(personalRead.pages[0], 'items') || Wire.has(personalRead.pages[0], 'todos'))) {
              const personalRows = parseOverviewTodosList(mergeOverviewTodoPages(personalRead.pages));
              const coreSize = mergedRaw.length;
              mergedRaw = mergeOverviewTodoRows(mergedRaw, personalRows);
              if (openCount !== undefined) openCount += countOpenOverviewTodos(mergedRaw.slice(coreSize));
            }
          } catch (_) {
            // Module off / 403 / 500: Overview keeps the Core rows; the strict transport already retried absence.
          }
        }
        if (stillCurrent()) {
          liveTodos = mergedRaw;
          todosOk = true;
        }
      } catch (err) {
        todosError = recordCoreFailure(err as Object);
      }
    })();

    const interactionsTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/interactions', 'GET');
        if (stillCurrent()) {
          liveInteractions = parseOverviewInteractionsList(raw);
          interactionsOk = true;
        }
      } catch (err) {
        interactionsError = recordCoreFailure(err as Object);
      }
    })();

    const routinesTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/assistant/tasks', 'GET');
        if (stillCurrent()) {
          liveRoutines = parseOverviewRoutinesList(raw);
          routinesOk = true;
        }
      } catch (err) {
        routinesError = recordCoreFailure(err as Object);
      }
    })();

    const calendarAndRecordingsTask = (async (): Promise<void> => {
      const calendarRead = await this.readSystemMeetings(hostContext);
      if (!stillCurrent()) return;
      const meetings: OverviewRawMeeting[] = calendarRead.meetings;
      let loaded = calendarRead.ok;
      if (!calendarRead.ok) {
        calendarError = 'failed';
      }
      try {
        const rawRec = await client.repo().call('/api/v1/recordings?now=1', 'GET');
        if (stillCurrent()) {
          for (const rec of parseActiveRecordingsNow(rawRec)) {
            if (!rec.name) continue;
            meetings.push({
              id: 'rec-' + rec.id,
              title: rec.name,
              location: rec.device,
              startMs: rec.startedAtMs > 0 ? rec.startedAtMs : null,
              endMs: null,
              allDay: false
            });
          }
          loaded = calendarRead.ok;
        }
      } catch (err) {
        const unsupported = isOverviewEndpointUnsupportedStatus(this.extractHttpStatus(err as Object));
        if (unsupported) {
          loaded = calendarRead.ok;
        } else {
          if (meetings.length === 0) loaded = false;
          if (!calendarError) {
            calendarError = this.isAssistantOfflineError(err as Object) ? 'assistant_offline' : 'failed';
          }
        }
      }
      if (stillCurrent()) {
        liveMeetings = meetings;
        meetingsLoaded = loaded;
      }
    })();

    const notificationsTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/assistant/notifications', 'GET');
        if (!stillCurrent()) return;
        const items = Array.isArray(raw['notifications'])
          ? (raw['notifications'] as Object[])
          : Array.isArray(raw['items'])
            ? (raw['items'] as Object[])
            : [];
        nextNotifCount = items.length;
      } catch (_) {}
    })();

    const digestTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/assistant/overview-digest?axis=category&limit=5', 'GET');
        if (stillCurrent()) {
          nextDigest = parseOverviewDigestResponse(raw);
          digestSettledOk = true;
        }
      } catch (err) {
        if (isOverviewEndpointUnsupportedStatus(this.extractHttpStatus(err as Object))) {
          digestSettledOk = true;
        }
      }
    })();

    const attentionTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/overview/attention-metrics', 'GET');
        if (stillCurrent()) {
          nextAttention = parseAttentionMetricsResponse(raw);
          attentionSettledOk = true;
        }
      } catch (err) {
        if (isOverviewEndpointUnsupportedStatus(this.extractHttpStatus(err as Object))) {
          attentionSettledOk = true;
        }
      }
    })();

    await Promise.allSettled([
      fleetTask,
      hoursTask,
      windowsTask,
      kbTask,
      todosTask,
      interactionsTask,
      routinesTask,
      calendarAndRecordingsTask,
      notificationsTask,
      digestTask,
      attentionTask
    ]);
    if (!stillCurrent()) return;

    const latestOwners = client.directoryOwners();
    const currentOwners = latestOwners.length > 0 ? latestOwners : [client];
    let missingOwners = (client.directoryUnavailable || 0) > 0;
    const liveMachines: ResourcesFleetMachineInput[] = [];
    const seenLive = new Set<string>();
    for (const owner of currentOwners) {
      const entry = ownerSnapshots.get(owner);
      if (!entry || !owner.connected || !owner.owns(entry.generation, entry.scope)) {
        missingOwners = true;
        continue;
      }
      if (!entry.snapshot.complete) missingOwners = true;
      for (const m of entry.snapshot.machines) {
        const key = JSON.stringify([entry.scope, m.id]);
        if (seenLive.has(key)) continue;
        seenLive.add(key);
        liveMachines.push(m);
      }
    }
    const finalMachines = liveMachines.length > 0 ? liveMachines : (missingOwners ? cachedMachines : []);
    const computersSummary = (metricsAnyOk || missingOwners || finalMachines.length > 0 || this.lastLoadedMs === 0)
      ? buildOverviewComputersSummary(finalMachines, cpuTrend, missingOwners)
      : this.computers;
    this.computers = computersSummary;

    const quotaNow = Date.now();
    if (hoursOk || windowsOk) {
      this.quotaExpiry.watch(quotaAccounts, quotaNow, (tile: ResourcesQuotaTileSummary | null) => {
        if (this.loadRevision !== rev || !client.owns(generation, scope)) return;
        this.tokens = { today: this.tokens.today, tightestQuota: tile };
      });
    }
    if (hoursOk) {
      this.tokens = buildOverviewTokensSummary(hoursResp, computersSummary.fleet, quotaAccounts, quotaNow);
    } else if (windowsOk) {
      const fallback = buildOverviewTokensSummary(null, computersSummary.fleet, quotaAccounts, quotaNow);
      if (this.tokens.today.source === 'pace' || this.tokens.today.source === 'hours') {
        this.tokens = { today: this.tokens.today, tightestQuota: fallback.tightestQuota };
      } else {
        this.tokens = fallback;
      }
    } else if (this.lastLoadedMs === 0 || (this.tokens.today.source !== 'pace' && this.tokens.today.source !== 'hours')) {
      const nextFallback = buildOverviewTokensSummary(null, computersSummary.fleet, [], Date.now());
      this.tokens = { today: nextFallback.today, tightestQuota: this.tokens.tightestQuota };
    }

    this.knowledge = nextKnowledge;
    this.knowledgeLoaded = nextKnowledgeLoaded;
    this.knowledgeError = nextKnowledgeError;
    if (openCount !== undefined || todosOk || this.lastLoadedMs === 0) {
      this.openTodosCount = openCount ?? countOpenOverviewTodos(liveTodos);
    }
    if (todosOk || interactionsOk || this.lastLoadedMs === 0) {
      this.needsYou = buildOverviewNeedsYouItems(liveInteractions, liveTodos, 6);
    }
    if (todosOk || routinesOk || liveMeetings.length > 0 || this.lastLoadedMs === 0) {
      this.calendar = buildOverviewScheduleAndCalendar(liveMeetings, liveTodos, liveRoutines, Date.now());
    }
    if (meetingsLoaded && !client.isDetached() && client.profile.id) {
      const projectedMeetings = projectOverviewMeetingsForLiveView(liveMeetings);
      nativeLiveView.syncMeetingsFromSchedule(
        projectedMeetings,
        Date.now(),
        client.profile.id,
        client.profile.manager,
        meetingRevision
      ).catch(() => {});
      if (typeof client.updateWidgetMeetings === 'function') {
        client.updateWidgetMeetings(projectedMeetings, requestWidgetScope, requestWidgetEpoch);
      }
    }
    this.recentNotificationsCount = nextNotifCount;
    if (digestSettledOk) {
      this.digest = nextDigest;
    }
    if (attentionSettledOk) {
      this.attention = nextAttention;
    }
    const anyLiveSuccess = metricsAnyOk || hoursFreshOk || windowsFreshOk ||
      kbFreshOk || todosOk || interactionsOk || routinesOk;
    this.needsYouError = (todosError === 'assistant_offline' || interactionsError === 'assistant_offline')
      ? 'assistant_offline'
      : (todosError || interactionsError);
    this.scheduleError = (todosError === 'assistant_offline' || routinesError === 'assistant_offline' || calendarError === 'assistant_offline')
      ? 'assistant_offline'
      : (todosError || routinesError || calendarError);
    if (assistantOfflineError && (!anyLiveSuccess || todosError === 'assistant_offline' || routinesError === 'assistant_offline')) {
      this.error = 'assistant_offline';
    } else if (anyCoreRequestFailed && !anyLiveSuccess) {
      this.error = 'failed';
    } else {
      this.error = '';
    }
    this.lastLoadedMs = Date.now();
    } finally {
      if (this.loadRevision === rev) {
        this.loading = false;
        this.loadingGeneration = -1;
      }
    }
  }
}
