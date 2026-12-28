import { ClientModel } from './ClientModel';
import { MachineSubscriptionUsage, SubscriptionAccount } from './MachineSubscriptionUsage';
import { Wire } from './Wire';
import { HttpFailure } from '../platform/HubTransport';
import { OperationSlot } from '../core/OperationSlot';
import {
  evaluateResourcesTodaySummary,
  buildResourcesTodayCurve,
  parseUsageHoursResponse
} from '../core/TokenUsage';
import type {
  ResourcesTodayCurve,
  ResourcesTodaySummary,
  UsageHoursResponse
} from '../core/TokenUsage';
import {
  computeResourcesFleetSummary,
  createDemoResourcesSnapshot,
  parseFleetMachine,
  readResourcesMetrics,
  parseResourcesQuotaAccounts,
  QuotaTileExpiry,
  selectTightestQuotaSummary
} from '../core/ResourcesCore';
import type {
  ResourcesFleetMachineInput,
  ResourcesFleetSummary,
  ResourcesMetricsSnapshot,
  ResourcesQuotaTileSummary,
  ResourcesSection
} from '../core/ResourcesCore';

interface OwnerMetrics {
  readonly generation: number;
  readonly scope: string;
  readonly snapshot: ResourcesMetricsSnapshot;
}

@ObservedV2
export class ResourcesModel {
  readonly quotaExpiry: QuotaTileExpiry = new QuotaTileExpiry();
  @Trace section: ResourcesSection = 'usage';
  @Trace loading: boolean = false;
  @Trace quotaLoaded: boolean = false;
  @Trace quotaError: boolean = false;
  @Trace todaySummary: ResourcesTodaySummary = evaluateResourcesTodaySummary(null);
  @Trace todayCurve: ResourcesTodayCurve | null = null;
  @Trace fleetSummary: ResourcesFleetSummary = computeResourcesFleetSummary([]);
  @Trace fleetMachines: ResourcesFleetMachineInput[] = [];
  @Trace subscriptions: MachineSubscriptionUsage = new MachineSubscriptionUsage();
  @Trace tightestQuota: ResourcesQuotaTileSummary | null = null;
  @Trace lastUpdatedMs: number = 0;

  private readonly loadSlot: OperationSlot = new OperationSlot((busy: boolean): void => { this.loading = busy; });
  private quotaReadRevision: number = 0;
  private quotaWatchRevision: number = 0;
  private loadedClient?: ClientModel;
  private loadedScope: string = '';
  private loadedGeneration: number = -1;
  private loadedDemo: boolean = false;

  setSection(next: ResourcesSection): void {
    this.section = next;
  }

  private invalidateReads(): void {
    this.loadSlot.invalidate();
    this.quotaReadRevision++;
    this.subscriptions.cancel();
  }

  suspend(): void {
    this.quotaExpiry.setActive(false);
    this.invalidateReads();
  }

  reset(): void {
    this.invalidateReads();
    this.quotaWatchRevision++;
    this.quotaExpiry.clear();
    this.subscriptions = new MachineSubscriptionUsage();
    this.loadedClient = undefined;
    this.loadedScope = '';
    this.loadedGeneration = -1;
    this.loadedDemo = false;
    this.quotaLoaded = false;
    this.quotaError = false;
    this.todaySummary = evaluateResourcesTodaySummary(null);
    this.todayCurve = null;
    this.fleetSummary = computeResourcesFleetSummary([]);
    this.fleetMachines = [];
    this.tightestQuota = null;
    this.lastUpdatedMs = 0;
  }

  private bind(client: ClientModel, generation: number, scope: string): void {
    if (this.loadedClient && (this.loadedClient !== client || this.loadedScope !== scope || this.loadedDemo !== client.demo)) {
      this.reset();
    } else if (!client.connected || this.loadedGeneration !== generation) {
      this.invalidateReads();
    }
    this.loadedClient = client;
    this.loadedScope = scope;
    this.loadedGeneration = generation;
    this.loadedDemo = client.demo;
  }

  private seedMachinesFromClient(client: ClientModel): ResourcesFleetMachineInput[] {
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

  // Use the same successful windows read for the summary and the visible account cards.
  async refreshQuotas(client: ClientModel): Promise<void> {
    const scope = client.scope(), generation = client.connectionGeneration();
    this.bind(client, generation, scope);
    if (!client.connected || client.demo || !client.isAppInForeground()) return;
    const readRevision = ++this.quotaReadRevision;
    const source = this.subscriptions;
    await source.refresh(client, true);
    if (readRevision !== this.quotaReadRevision || this.loadedClient !== client || this.loadedScope !== scope || !client.owns(generation, scope)) return;
    const rows = source.accounts.map((account: SubscriptionAccount) => Wire.parse(account.snapshot));
    const accounts = parseResourcesQuotaAccounts(Wire.payload(['accounts'], [rows]));
    const now = Date.now();
    this.tightestQuota = selectTightestQuotaSummary(accounts, now);
    const watchRevision = ++this.quotaWatchRevision;
    this.quotaExpiry.watch(accounts, now, (tile: ResourcesQuotaTileSummary | null) => {
      if (watchRevision !== this.quotaWatchRevision || this.loadedClient !== client || this.loadedScope !== scope || !client.owns(generation, scope)) {
        return;
      }
      this.tightestQuota = tile;
      this.quotaError = source.lastReadFailed && tile === null;
    });
    this.quotaLoaded = true;
    this.quotaError = source.lastReadFailed && this.tightestQuota === null;
  }

  async refresh(client: ClientModel, force: boolean = false): Promise<void> {
    const scope = client.scope();
    const generation = client.connectionGeneration();
    this.bind(client, generation, scope);

    if (client.demo) {
      this.quotaWatchRevision++;
      this.quotaExpiry.clear();
      const demo = createDemoResourcesSnapshot();
      this.todaySummary = demo.todaySummary;
      this.todayCurve = demo.todayCurve;
      this.fleetMachines = demo.fleetMachines;
      this.fleetSummary = demo.fleetSummary;
      this.tightestQuota = demo.tightestQuota;
      this.quotaLoaded = true;
      this.quotaError = false;
      this.lastUpdatedMs = Date.now();
      return;
    }

    if (!client.connected) {
      this.quotaWatchRevision++;
      this.quotaExpiry.clear();
      const fallbackMachines = this.seedMachinesFromClient(client);
      this.fleetMachines = fallbackMachines;
      this.fleetSummary = computeResourcesFleetSummary(fallbackMachines, true);
      if (this.todaySummary.source !== 'pace' && this.todaySummary.source !== 'hours') {
        this.todaySummary = evaluateResourcesTodaySummary(null);
      }
      return;
    }

    if (!force && this.loadSlot.busy) return;
    const ticket = this.loadSlot.begin();
    try {
      await this.load(client, (): boolean => this.loadSlot.owns(ticket) && client.connected &&
        !client.demo && this.loadedClient === client && this.loadedScope === scope && client.owns(generation, scope));
    } finally {
      // Changing connections forbids publication but must not strand the previous visit's loading state.
      this.loadSlot.finish(ticket);
    }
  }

  private owners(client: ClientModel): ClientModel[] {
    const owners = client.directoryOwners();
    return owners.length > 0 ? owners : [client];
  }

  private async load(client: ClientModel, stillCurrent: () => boolean): Promise<void> {
    let hoursResp: UsageHoursResponse | null = null;
    let hoursOk = false;
    const hoursTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/usage/hours?days=1', 'GET', {}, '', stillCurrent);
        if (!stillCurrent()) return;
        hoursResp = parseUsageHoursResponse(raw);
        hoursOk = true;
      } catch (err) {
        if (err instanceof HttpFailure && (err.status === 404 || err.status === 405)) {
          hoursOk = true;
        }
      }
    })();

    const snapshots = new Map<ClientModel, OwnerMetrics>();
    const metricsTask = Promise.allSettled(this.owners(client).map(async (owner: ClientModel): Promise<void> => {
      if (!owner.connected) return;
      const generation = owner.connectionGeneration(), scope = owner.scope();
      const admitOwner = (): boolean => owner.owns(generation, scope) && stillCurrent();
      const raw = await owner.repo().call('/api/v1/metrics', 'GET', {}, '', admitOwner);
      if (!admitOwner()) return;
      snapshots.set(owner, { generation, scope, snapshot: readResourcesMetrics(raw) });
    }));

    const windowsTask = this.refreshQuotas(client);
    await Promise.allSettled([hoursTask, metricsTask, windowsTask]);
    if (!stillCurrent()) return;

    // The roster and individual connections can change while waiting for slower hours or quota reads.
    // Reconcile by owner identity at publication. A rejected read leaves no snapshot for that owner.
    let missingOwners = client.directoryUnavailable > 0;
    const collectedMachines: ResourcesFleetMachineInput[] = [];
    const seenMachineIds = new Set<string>();
    for (const owner of this.owners(client)) {
      const result = snapshots.get(owner);
      if (!result || !owner.connected || !owner.owns(result.generation, result.scope)) {
        missingOwners = true;
        continue;
      }
      if (!result.snapshot.complete) missingOwners = true;
      for (const machine of result.snapshot.machines) {
        const key = JSON.stringify([result.scope, machine.id]);
        if (seenMachineIds.has(key)) continue;
        seenMachineIds.add(key);
        collectedMachines.push(machine);
      }
    }
    const finalMachines = !collectedMachines.length && missingOwners ? this.seedMachinesFromClient(client) : collectedMachines;
    this.fleetMachines = finalMachines;
    this.fleetSummary = computeResourcesFleetSummary(finalMachines, missingOwners);
    if (hoursOk) {
      this.todaySummary = evaluateResourcesTodaySummary(hoursResp, this.fleetSummary.todayTokensTotal);
      this.todayCurve = buildResourcesTodayCurve(hoursResp);
    } else if (this.lastUpdatedMs === 0 || (this.todaySummary.source !== 'pace' && this.todaySummary.source !== 'hours')) {
      this.todaySummary = evaluateResourcesTodaySummary(null, this.fleetSummary.todayTokensTotal);
    }
    this.lastUpdatedMs = Date.now();
  }
}
