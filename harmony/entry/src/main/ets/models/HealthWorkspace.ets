import { EditorRevision, EditorWrites } from '../core/EditorRevision.ts';
import { OperationSlot } from '../core/OperationSlot.ts';
import type { ClientViewLease } from './ClientBootstrap';
import type { ClientModel } from './ClientModel';
import type { HubRepository } from './HubRepository';
import type { MutationRecord, MutationStore } from './MutationStore';
import { ResourceRow, Wire } from './Wire';
import { HealthIntakeModel } from './HealthIntake';

const HEALTH_SPACE: string = 'health';
const CREATE_CONVERSATION_PATH: string = '/api/v1/assistant/conversations';
const OPENING_DRAFT: string = 'health-composer-opening';
const COMPOSER_DRAFT: string = 'health-workspace';
const MEMORY_INDEX: string = 'MEMORY.md';
const MAX_HEALTH_REPORT_BYTES: number = 32 * 1024 * 1024;
export const HEALTH_SUGGESTIONS: string[] = [
  'health_question_sleep', 'health_question_steps', 'health_question_resting_heart_rate', 'health_log_weight'
];

function conversationUpdatedAt(data: Record<string, Object>): number {
  const at = Date.parse(Wire.text(data, 'updated_at'));
  return Number.isFinite(at) ? at : Number.MIN_SAFE_INTEGER;
}

class HealthOwner {
  root: ClientModel;
  rootGeneration: number;
  rootScope: string;
  rootManager: string;
  client: ClientModel;
  repository: HubRepository;
  generation: number;
  scope: string;
  manager: string;
  target: string;
  machine: string = '';

  constructor(root: ClientModel, rootGeneration: number, rootScope: string, rootManager: string, client: ClientModel,
    repository: HubRepository, generation: number, scope: string, manager: string, target: string) {
    this.root = root; this.rootGeneration = rootGeneration; this.rootScope = rootScope; this.rootManager = rootManager;
    this.client = client; this.repository = repository; this.generation = generation; this.scope = scope;
    this.manager = manager; this.target = target;
  }

  connected(): boolean {
    if (!this.root.connected || !this.root.owns(this.rootGeneration, this.rootScope) || this.root.profile.manager !== this.rootManager ||
        !this.client.connected || !this.client.owns(this.generation, this.scope) || this.client.profile.manager !== this.manager) return false;
    try { return this.client.repo() === this.repository; } catch (_) { return false; }
  }
}

export class HealthMemoryFile {
  name: string = '';
  content: string = '';
  updatedAt: string = '';
  constructor(name: string = '', content: string = '', updatedAt: string = '') { this.name = name; this.content = content; this.updatedAt = updatedAt; }
}

export class HealthReport {
  row: ResourceRow = new ResourceRow();
  name: string = '';
  title: string = '';
  path: string = '';
  recordPath: string = '';
  size: number = 0;
  modifiedAt: string = '';
}

function segment(value: string): string { return encodeURIComponent(value); }

function operationId(): string {
  return 'health-' + Date.now().toString(36) + '-' + Math.floor(Math.random() * 0x7fffffff).toString(36);
}

function payload(keys: string[], values: Object[]): Record<string, Object> { return Wire.payload(keys, values); }

type HealthReceiptListener = (state: string, error: string, durable?: boolean) => void;

// The storage lease and request id, not the lifetime of a page, own this receipt.
// Only live POSTs are registered. A replacement page may observe settlement, but
// never inherits the original page's navigation or authorization.
class HealthCreate {
  private static readonly live: Map<string, HealthCreate> = new Map();
  readonly owner: HealthOwner;
  readonly operation: string = operationId();
  readonly lease: ClientViewLease;
  readonly submitted?: string;
  readonly stamp: string;
  private readonly listeners: Set<HealthReceiptListener> = new Set();
  private stopJournal?: () => void;

  constructor(owner: HealthOwner, stamp: string, submitted?: string) {
    this.owner = owner;
    this.lease = owner.client.captureView(COMPOSER_DRAFT);
    this.submitted = submitted;
    this.stamp = stamp;
  }

  private key(): string { return JSON.stringify([this.owner.scope, this.operation]); }

  private journalRecord(): MutationRecord | undefined {
    const journal = this.owner.repository.mutations;
    if (!journal || journal.scopeRetired) return undefined;
    const record = journal.record(this.operation);
    if (!record || record.id !== this.operation || record.path !== this.owner.target || record.method !== 'POST') {
      return undefined;
    }
    return record;
  }

  private notify(state: string, error: string, durable: boolean = false): void {
    Array.from(this.listeners).forEach((listener: HealthReceiptListener): void => {
      try { listener(state, error, durable); } catch (err) { console.warn('health:receipt_listener_failed', (err as Error)?.message || ''); }
    });
  }

  static lookup(owner: HealthOwner, operation: string): HealthCreate | undefined {
    if (!operation) return undefined;
    const entry = HealthCreate.live.get(JSON.stringify([owner.scope, operation]));
    if (!entry || !entry.valid() || entry.owner.manager !== owner.manager) return undefined;
    const lease = owner.client.captureView(COMPOSER_DRAFT);
    if (lease.epoch !== entry.lease.epoch || !lease.valid()) return undefined;
    if (owner.client !== entry.owner.client && (!lease.storageOwner || lease.storageOwner !== entry.lease.storageOwner ||
        !lease.storageKey || lease.storageKey !== entry.lease.storageKey)) return undefined;
    return entry;
  }

  static record(text: string, state: string, stamp: string, operation: string = '',
    submittedDraft?: string, submittedStamp?: string): string {
    const unresolved = state === 'pending' || state === 'unknown';
    const record = payload(['draft', 'write_state', 'draft_revision'], [text, unresolved ? state : '', stamp]);
    if (unresolved && operation) record['write_operation'] = operation;
    if (unresolved && submittedDraft !== undefined) {
      record['write_draft'] = submittedDraft;
      record['write_draft_revision'] = submittedStamp || '';
    }
    return JSON.stringify(record);
  }

  static submittedDraft(saved: Record<string, Object>): string | undefined {
    return Wire.has(saved, 'write_draft') ? Wire.text(saved, 'write_draft') : undefined;
  }

  static submittedStamp(saved: Record<string, Object>): string {
    return Wire.text(saved, 'write_draft_revision');
  }

  static matchesSaved(saved: Record<string, Object>, text: string, stamp: string): boolean {
    return Wire.has(saved, 'write_draft') &&
      Wire.text(saved, 'write_draft') === text &&
      Wire.text(saved, 'write_draft_revision') === stamp;
  }

  observe(listener: HealthReceiptListener): () => void {
    this.listeners.add(listener);
    return (): void => { this.listeners.delete(listener); };
  }

  valid(): boolean { return this.owner.connected() && this.lease.valid(); }
  leaseValidForOwner(): boolean {
    return this.owner.client.scope() === this.owner.scope &&
      this.owner.client.profile.manager === this.owner.manager &&
      this.lease.valid();
  }
  matches(text: string, stamp: string): boolean { return this.submitted === text && this.stamp === stamp; }

  async reserve(text: string, stamp: string, current: () => boolean,
    blocked: (operation: string) => void): Promise<boolean> {
    const valid = (): boolean => current() && this.valid();
    if (HealthCreate.live.has(this.key())) throw new Error('request_updated');
    HealthCreate.live.set(this.key(), this);
    let reserved = false;
    try {
      await EditorWrites.patch(this.owner.scope, COMPOSER_DRAFT, valid, this.lease.read, this.lease.compareAndWrite,
        (raw: string): string | undefined => {
          const saved = Wire.parse(raw);
          reserved = !['pending', 'unknown'].includes(Wire.text(saved, 'write_state'));
          if (!reserved) {
            blocked(Wire.text(saved, 'write_operation'));
            return undefined;
          }
          const latest = Wire.text(saved, 'draft', text);
          const revision = Wire.text(saved, 'draft_revision', raw ? '' : stamp);
          if (this.submitted !== undefined && !this.matches(latest, revision)) throw new Error('request_updated');
          return HealthCreate.record(latest, 'unknown', revision, this.operation,
            this.submitted, this.submitted !== undefined ? this.stamp : undefined);
        });
      if (!reserved) this.release();
      return reserved;
    } catch (failure) {
      this.release();
      throw failure as Error;
    }
  }

  // Release a reservation proven never to have reached the network. Generation
  // turnover must not strand an unsent reservation as permanently unknown.
  async releaseUnsent(error: string = 'request_updated'): Promise<boolean> {
    let applied = false;
    try {
      await EditorWrites.patch(this.owner.scope, COMPOSER_DRAFT, (): boolean => this.leaseValidForOwner(),
        this.lease.read, this.lease.compareAndWrite, (raw: string): string | undefined => {
          const saved = Wire.parse(raw);
          applied = Wire.text(saved, 'write_operation') === this.operation &&
            ['unknown', 'pending'].includes(Wire.text(saved, 'write_state'));
          if (!applied) return undefined;
          return HealthCreate.record(Wire.text(saved, 'draft'), 'failed', Wire.text(saved, 'draft_revision'), this.operation);
        });
    } catch (failure) {
      applied = false;
      console.warn('health:release_unsent_failed', (failure as Error)?.message || '');
    }
    const valid = this.leaseValidForOwner();
    try {
      this.notify(applied ? 'failed' : 'unknown', applied ? error : 'result_unknown', true);
      return applied && valid;
    } finally {
      this.release();
    }
  }

  // Settle only the operation we actually reserved. Even on an ACK, a later edit
  // (including an A -> B -> A change) must keep its text and draft revision.
  async settle(state: string, error: string, fromJournal: boolean = false): Promise<boolean> {
    const unresolved = state === 'pending' || state === 'unknown';
    const journal = this.owner.repository.mutations;
    const record = this.journalRecord();
    if (unresolved && record && !['pending', 'unknown'].includes(record.state)) {
      state = record.state === 'done' ? 'done' : record.state === 'checked' ? 'checked' : 'failed';
      error = state === 'failed' ? (error || 'health_request_failed') : '';
      fromJournal = true;
    } else if (state === 'done' && record && record.state === 'done') {
      fromJournal = true;
    }
    const stillUnresolved = state === 'pending' || state === 'unknown';
    const canCommit = (): boolean => fromJournal ? this.leaseValidForOwner() : this.valid();
    let applied = false;
    let alreadyClear = false;
    try {
      await EditorWrites.patch(this.owner.scope, COMPOSER_DRAFT, canCommit,
        this.lease.read, this.lease.compareAndWrite, (raw: string): string | undefined => {
          const saved = Wire.parse(raw);
          const savedState = Wire.text(saved, 'write_state');
          if (!['unknown', 'pending'].includes(savedState)) {
            alreadyClear = true;
            return undefined;
          }
          applied = Wire.text(saved, 'write_operation') === this.operation;
          if (!applied) return undefined;
          const text = Wire.text(saved, 'draft'), stamp = Wire.text(saved, 'draft_revision');
          const consume = state === 'done' && this.matches(text, stamp);
          return HealthCreate.record(consume ? '' : text, state, consume ? '' : stamp, this.operation,
            this.submitted, this.submitted !== undefined ? this.stamp : undefined);
        });
      if (!applied && !(fromJournal && alreadyClear)) error = 'result_unknown';
    } catch (failure) {
      applied = false;
      error = (failure as Error).message === 'request_updated' ? 'request_updated' : 'health_storage_unavailable';
    }
    const valid = canCommit();
    const liveRecord = applied && stillUnresolved && valid && journal && !journal.scopeRetired ? this.journalRecord() : undefined;
    if (liveRecord && journal) {
      if (!['pending', 'unknown'].includes(liveRecord.state)) {
        const nextState = liveRecord.state === 'done' ? 'done' : liveRecord.state === 'checked' ? 'checked' : 'failed';
        const nextError = nextState === 'failed' ? 'health_request_failed' : '';
        return this.settle(nextState, nextError, true);
      }
      this.notify(state, error, fromJournal);
      if (!this.stopJournal) {
        this.stopJournal = journal.observeTerminal(liveRecord, (settled: MutationRecord): void => {
          this.stopJournal = undefined;
          const nextState = settled.state === 'done' ? 'done' : settled.state === 'checked' ? 'checked' : 'failed';
          const nextError = nextState === 'failed' ? 'health_request_failed' : '';
          void this.settle(nextState, nextError, true);
        });
      }
      return applied && valid;
    }
    try {
      const settledState = applied || (fromJournal && alreadyClear) ? state : 'unknown';
      this.notify(settledState, error, fromJournal);
      return applied && valid;
    } finally {
      this.release();
    }
  }

  private release(): void {
    this.stopJournal?.();
    this.stopJournal = undefined;
    this.listeners.clear();
    if (HealthCreate.live.get(this.key()) === this) HealthCreate.live.delete(this.key());
  }
}

// Per-record serialization shared across reopens/rebindings so a queued memory
// draft write on one binding can never race a newer edit or clear on another.
class MemoryDraftWrites {
  private static readonly queues: WeakMap<Object, Map<string, Promise<void>>> = new WeakMap();

  private static address(scope: string, key: string): string {
    return JSON.stringify([scope, key]);
  }

  private static storage(client: ClientModel, key: string): Object {
    return client.captureView(key).storageOwner || client;
  }

  static pending(client: ClientModel, scope: string, key: string): Promise<void> | undefined {
    const queues = MemoryDraftWrites.queues.get(MemoryDraftWrites.storage(client, key));
    return queues?.get(MemoryDraftWrites.address(scope, key));
  }

  static wait(client: ClientModel, scope: string, key: string): Promise<void> {
    return MemoryDraftWrites.pending(client, scope, key) || Promise.resolve();
  }

  static async run(client: ClientModel, scope: string, key: string, action: () => Promise<void>): Promise<void> {
    const storage = MemoryDraftWrites.storage(client, key);
    let queues = MemoryDraftWrites.queues.get(storage);
    if (!queues) {
      queues = new Map<string, Promise<void>>();
      MemoryDraftWrites.queues.set(storage, queues);
    }
    const address = MemoryDraftWrites.address(scope, key);
    const previous = queues.get(address) || Promise.resolve();
    const write = previous.then(action);
    const tail: Promise<void> = write.then((): void => undefined, (): void => undefined);
    queues.set(address, tail);
    try {
      await write;
    } finally {
      if (queues.get(address) === tail) queues.delete(address);
    }
  }
}

/** The native, manager-owned Health space. It never changes the selected global manager. */
@ObservedV2
export class HealthWorkspace {
  readonly intake: HealthIntakeModel = new HealthIntakeModel();
  @Trace conversations: ResourceRow[] = [];
  @Trace memories: HealthMemoryFile[] = [];
  @Trace reports: HealthReport[] = [];
  @Trace machine: string = '';
  @Trace draft: string = '';
  @Trace selectedMemory: HealthMemoryFile | undefined;
  @Trace memoryDraft: string = '';
  @Trace loading: boolean = false;
  @Trace busy: boolean = false;
  @Trace error: string = '';
  @Trace memoryError: string = '';
  @Trace writeState: string = '';
  @Trace conversationWriteState: string = '';
  @Trace memoryWriteState: string = '';
  @Trace reportUploadState: string = '';
  @Trace reportUploadAllowed: boolean = false;

  private client: ClientModel | undefined;
  private healthClient: ClientModel | undefined;
  private healthGeneration: number = -1;
  private historyReadGeneration: number = 0;
  private owner: string = '';
  private viewScope: string = '';
  private rootGeneration: number = 0;
  private rootScope: string = '';
  private rootManager: string = '';
  private revision: number = 0;
  private readRevision: number = 0;
  private memorySelectionSeq: number = 0;
  private memoryDraftRevision: number = 0;
  private memoryDraftStamp: string = '';
  private readonly composerEdits: EditorRevision = new EditorRevision();
  private readonly loadSlot = new OperationSlot((loading: boolean): void => { this.loading = loading; });
  private readonly writeSlot = new OperationSlot((busy: boolean): void => { this.busy = busy; });
  private stopObservingCreate?: () => void;
  private draftScope: string = '';
  private draftManager: string = '';
  private draftWrite: Promise<void> = Promise.resolve();
  private memoryWrite: Promise<void> = Promise.resolve();
  private draftFailure: boolean = false;
  private memoryDraftFailure: boolean = false;
  private memoryDraftFailureTarget: string = '';

  private retireBinding(): number {
    this.stopObservingCreate?.();
    this.stopObservingCreate = undefined;
    this.writeSlot.invalidate();
    // Queued storage work still runs in its original EditorWrites lane. It is
    // neither a prerequisite nor an error source for a different manager.
    this.draftWrite = Promise.resolve();
    this.memoryWrite = Promise.resolve();
    this.memoryDraftFailure = false;
    this.memoryDraftFailureTarget = '';
    return ++this.revision;
  }

  async open(client: ClientModel): Promise<void> {
    const revision = this.retireBinding(), readRev = ++this.readRevision;
    this.memorySelectionSeq++; this.memoryDraftRevision++;
    this.intake.close();
    this.client = client; this.healthClient = undefined; this.healthGeneration = -1; this.owner = '';
    this.rootGeneration = client.connectionGeneration(); this.rootScope = client.scope(); this.rootManager = client.profile.manager;
    this.viewScope = JSON.stringify([this.rootScope, this.rootManager]);
    this.conversations = []; this.memories = []; this.reports = []; this.selectedMemory = undefined;
    this.machine = ''; this.error = ''; this.memoryError = ''; this.writeState = ''; this.conversationWriteState = ''; this.memoryWriteState = '';
    this.reportUploadState = ''; this.reportUploadAllowed = false;
    this.draft = ''; this.memoryDraft = ''; this.memoryDraftStamp = ''; this.draftScope = ''; this.draftManager = ''; this.composerEdits.reset(); this.draftFailure = false;
    const loadTicket = this.loadSlot.begin();
    try {
      const owner = await this.resolveDefault(client, revision, readRev);
      if (!this.current(owner, revision) || this.readRevision !== readRev) return;
      if (!await this.bindComposer(owner, revision, readRev)) return;
      await this.load(owner, revision, readRev);
    } catch (failure) {
      if (this.revision === revision && this.readRevision === readRev) this.error = this.errorCode(failure as Error);
    } finally { this.loadSlot.finish(loadTicket); }
  }

  hide(): void { this.retireBinding(); this.loadSlot.invalidate(); this.readRevision++; this.memorySelectionSeq++; this.memoryDraftRevision++; this.memoryDraftStamp = ''; this.intake.close(); this.client = undefined; this.healthClient = undefined; this.healthGeneration = -1; this.conversations = []; this.memories = []; this.reports = []; this.selectedMemory = undefined; this.memoryDraft = ''; }

  async refresh(): Promise<void> {
    const client = this.client;
    if (!client) return;
    if (client.scope() !== this.rootScope || client.profile.manager !== this.rootManager) {
      await this.open(client);
      return;
    }
    this.rootGeneration = client.connectionGeneration();
    let revision = this.revision;
    const readRev = ++this.readRevision;
    const loadTicket = this.loadSlot.begin();
    try {
      const owner = await this.resolveDefault(client, revision, readRev);
      if (!this.rootCurrent(client, revision, owner) || this.readRevision !== readRev) return;
      if (this.owner !== owner.manager || this.healthClient !== owner.client || this.draftScope !== owner.scope) {
        revision = this.retireBinding();
        this.selectedMemory = undefined; this.memoryDraft = ''; this.memoryDraftStamp = '';
        this.memorySelectionSeq++; this.memoryDraftRevision++;
        this.conversations = []; this.memories = []; this.reports = []; this.machine = '';
        this.writeState = ''; this.memoryWriteState = ''; this.reportUploadState = ''; this.reportUploadAllowed = false;
        if (!await this.bindComposer(owner, revision, readRev)) return;
      } else if (this.healthGeneration !== owner.generation || ['pending', 'unknown'].includes(this.conversationWriteState)) {
        if (!await this.reconcileComposer(owner, revision, readRev)) return;
      }
      if (!this.current(owner, revision, owner.target) || this.readRevision !== readRev) return;
      await this.load(owner, revision, readRev);
    } catch (failure) {
      if (this.revision === revision && this.readRevision === readRev) {
        this.error = this.errorCode(failure as Error);
        if (['health_default_manager_unavailable', 'request_updated'].includes(this.error)) {
          revision = this.retireBinding();
          this.clearOwnerState();
        }
      }
    }
    finally { this.loadSlot.finish(loadTicket); }
  }

  // An unbound editor belongs to the root workspace until manager discovery
  // completes. A dismissed page leaves its staged input available on next open.
  private async bindComposer(owner: HealthOwner, revision: number, readRev: number): Promise<boolean> {
    if ((this.draftScope && this.draftScope !== owner.scope) || (this.draftManager && this.draftManager !== owner.manager)) {
      this.composerEdits.reset(); this.draft = ''; this.draftFailure = false;
      this.conversationWriteState = '';
    }
    this.draftScope = owner.scope; this.draftManager = owner.manager;
    this.healthClient = undefined;
    this.owner = owner.manager;
    const current = (): boolean => this.current(owner, revision) && this.readRevision === readRev;
    await Promise.all([EditorWrites.wait(owner.rootScope, OPENING_DRAFT), EditorWrites.wait(owner.scope, COMPOSER_DRAFT)]);
    if (!current()) return false;
    const opening = Wire.parse(await owner.root.loadView(OPENING_DRAFT));
    if (!current()) return false;
    let saved = Wire.parse(await owner.client.loadView(COMPOSER_DRAFT));
    if (!current()) return false;
    const operation = Wire.text(saved, 'write_operation');
    let receipt = HealthCreate.lookup(owner, operation);
    if (operation && !receipt) {
      // The read may have captured the reservation while its terminal CAS
      // finished. Reconcile once without treating a missing observer as an ACK.
      await EditorWrites.wait(owner.scope, COMPOSER_DRAFT);
      if (!current()) return false;
      saved = Wire.parse(await owner.client.loadView(COMPOSER_DRAFT));
      if (!current()) return false;
      receipt = HealthCreate.lookup(owner, Wire.text(saved, 'write_operation'));
    }
    let observedJournalRecord: MutationRecord | undefined;
    const savedState = Wire.text(saved, 'write_state');
    const savedOp = Wire.text(saved, 'write_operation');
    if (!receipt && ['pending', 'unknown'].includes(savedState)) {
      const journal = owner.repository.mutations;
      const record = this.matchingCreateRecord(journal, savedOp);
      if (journal && record) {
        if (!['pending', 'unknown'].includes(record.state)) {
          await this.reconcileJournalCreate(owner, record.id, record.state);
          if (!current()) return false;
          saved = Wire.parse(await owner.client.loadView(COMPOSER_DRAFT));
          if (!current()) return false;
        } else {
          observedJournalRecord = record;
        }
      }
    }
    this.healthClient = owner.client;
    this.healthGeneration = owner.generation;
    if (receipt) this.observeCreate(receipt, owner, revision);
    else if (observedJournalRecord && owner.repository.mutations) {
      this.observeJournalCreate(owner.repository.mutations, observedJournalRecord, owner, revision);
    }
    const state = Wire.text(saved, 'write_state');
    this.conversationWriteState = ['pending', 'unknown'].includes(state) ? state : '';
    const stagedOwner = Wire.text(opening, 'manager');
    const staged = Wire.text(opening, 'draft_revision');
    if (!this.composerEdits.edited() && staged && (!stagedOwner || stagedOwner === owner.manager)) {
      this.draft = Wire.text(opening, 'draft');
      this.composerEdits.edit(staged);
    }
    if (this.composerEdits.edited()) this.persistDraft(owner.client, owner.root);
    else {
      this.draft = Wire.text(saved, 'draft');
      this.composerEdits.reset(Wire.text(saved, 'draft_revision'));
    }
    return true;
  }

  private async reconcileComposer(owner: HealthOwner, revision: number, readRev: number): Promise<boolean> {
    this.healthGeneration = owner.generation;
    const current = (): boolean => this.current(owner, revision) && this.readRevision === readRev;
    await EditorWrites.wait(owner.scope, COMPOSER_DRAFT);
    if (!current()) return false;
    let editTicket = this.composerEdits.capture();
    let saved = Wire.parse(await owner.client.loadView(COMPOSER_DRAFT));
    if (!current()) return false;
    const savedState = Wire.text(saved, 'write_state');
    const savedOp = Wire.text(saved, 'write_operation');
    const receipt = HealthCreate.lookup(owner, savedOp);
    if (receipt) {
      this.observeCreate(receipt, owner, revision);
      this.conversationWriteState = ['pending', 'unknown'].includes(savedState) ? savedState : '';
      return true;
    }
    let reconciledState = '';
    if (['pending', 'unknown'].includes(savedState)) {
      const journal = owner.repository.mutations;
      const record = this.matchingCreateRecord(journal, savedOp);
      if (journal && record) {
        if (!['pending', 'unknown'].includes(record.state)) {
          this.stopObservingCreate?.();
          this.stopObservingCreate = undefined;
          const terminal = record.state === 'done' ? 'done' : record.state === 'checked' ? 'checked' : 'failed';
          const outcome = await this.reconcileJournalCreate(owner, record.id, terminal);
          if (!current()) return false;
          if (outcome !== 'mismatch') reconciledState = terminal;
          editTicket = this.composerEdits.capture();
          saved = Wire.parse(await owner.client.loadView(COMPOSER_DRAFT));
          if (!current()) return false;
        } else {
          this.observeJournalCreate(journal, record, owner, revision);
        }
      }
    } else {
      this.stopObservingCreate?.();
      this.stopObservingCreate = undefined;
    }
    const resolvedState = Wire.text(saved, 'write_state');
    this.conversationWriteState = ['pending', 'unknown'].includes(resolvedState) ? resolvedState : reconciledState;
    if (!['pending', 'unknown'].includes(this.conversationWriteState) &&
        this.composerEdits.current(editTicket) && !this.composerEdits.edited()) {
      const storedDraft = Wire.text(saved, 'draft');
      const storedStamp = Wire.text(saved, 'draft_revision');
      if (storedDraft !== this.draft || storedStamp !== this.composerEdits.identity()) {
        this.draft = storedDraft;
        this.composerEdits.reset(storedStamp);
      }
    }
    return true;
  }

  private patchDraft(client: ClientModel, key: string, change: (raw: string) => string | undefined,
    current?: () => boolean): Promise<void> {
    const lease = client.captureView(key);
    const valid = (): boolean => (!current || current()) && lease.valid();
    return EditorWrites.patch(client.scope(), key, valid, lease.read, lease.compareAndWrite, change);
  }

  private ownsEditor(client: ClientModel): boolean {
    const root = this.client;
    return !!root && root.scope() === this.rootScope && root.profile.manager === this.rootManager &&
      client === this.healthClient && client.scope() === this.draftScope && client.profile.manager === this.draftManager;
  }

  setDraft(value: string): void {
    if (this.healthClient && !this.ownsEditor(this.healthClient)) { this.error = 'request_updated'; return; }
    this.composerEdits.edit(operationId());
    this.draft = value;
    this.draftFailure = false;
    if (this.healthClient) {
      this.persistDraft(this.healthClient);
      return;
    }
    const root = this.client, revision = this.revision, ticket = this.composerEdits.capture();
    if (!root || root.scope() !== this.rootScope || root.profile.manager !== this.rootManager) return;
    const raw = JSON.stringify(payload(['draft', 'draft_revision', 'manager'], [value, this.composerEdits.identity(), this.draftManager]));
    this.draftWrite = this.patchDraft(root, OPENING_DRAFT, (): string => raw).catch((failure: Error) => {
      if (this.revision === revision && !this.healthClient && this.composerEdits.current(ticket)) {
        this.draftFailure = true; this.error = this.errorCode(failure);
      }
    });
  }

  private persistDraft(client: ClientModel, stagedRoot?: ClientModel): void {
    const revision = this.revision, ticket = this.composerEdits.capture(), stamp = this.composerEdits.identity();
    const text = this.draft, rootScope = this.rootScope, scope = client.scope(), manager = client.profile.manager;
    const current = (): boolean => this.composerEdits.current(ticket) && this.revision === revision && this.healthClient === client;
    this.draftWrite = this.patchDraft(client, COMPOSER_DRAFT, (raw: string): string => {
      // Text edits cannot acknowledge a pending create from another window.
      const saved = Wire.parse(raw);
      return HealthCreate.record(text, Wire.text(saved, 'write_state'), stamp, Wire.text(saved, 'write_operation'),
        HealthCreate.submittedDraft(saved), HealthCreate.submittedStamp(saved));
    }).then(async (): Promise<void> => {
      if (stagedRoot && stagedRoot.scope() === rootScope) {
        await this.patchDraft(stagedRoot, OPENING_DRAFT, (raw: string): string | undefined =>
          Wire.text(Wire.parse(raw), 'draft_revision') === stamp ? '' : undefined);
      }
      if (current() || (this.composerEdits.current(ticket) && this.draftScope === scope && this.draftManager === manager)) {
        this.draftFailure = false;
        this.composerEdits.reset(stamp);
      }
    }).catch((failure: Error) => {
      if (current()) { this.draftFailure = true; this.error = this.errorCode(failure); }
    });
  }

  appendReportPath(path: string, prompt: string): boolean {
    if (!this.healthClient || !this.validReportPath(path)) return false;
    const current = this.draft.trim(), base = current || prompt.trim();
    if (!base) return false;
    if (base.includes(path)) return true;
    this.setDraft(base + '\n' + path);
    return true;
  }

  async startConversation(text: string = this.draft): Promise<ResourceRow | undefined> {
    const client = this.healthClient, root = this.client;
    const prompt = text.trim();
    if (!root || !client || !this.machine || !prompt || this.busy || this.createBlocked()) return undefined;
    if (!this.reportUploadAllowed) { this.error = 'health_default_manager_unavailable'; return undefined; }
    const sendingDraft = text === this.draft, submittedStamp = this.composerEdits.identity();
    const revision = this.revision, path = CREATE_CONVERSATION_PATH;
    const ticket = this.writeSlot.begin();
    let reserved = false;
    let observed = false;
    this.conversationWriteState = 'sending'; this.error = '';
    try {
      await this.draftWrite;
      if (!this.writeSlot.owns(ticket) || this.revision !== revision || this.client !== root || this.healthClient !== client) return undefined;
      if (sendingDraft && this.draftFailure) throw new Error('health_storage_unavailable');
      const owner = await this.ownerSnapshot(root, client, path, revision);
      const current = (): boolean => this.writeSlot.owns(ticket) && this.current(owner, revision, path) &&
        this.owner === owner.manager && this.healthClient === owner.client && this.machine === owner.machine;
      if (!current()) return undefined;
      const blocked = (operation: string): void => {
        this.conversationWriteState = 'pending'; this.error = 'pending_action';
        const existing = HealthCreate.lookup(owner, operation);
        if (existing) {
          this.observeCreate(existing, owner, revision);
          return;
        }
        const journal = owner.repository.mutations;
        const record = this.matchingCreateRecord(journal, operation);
        if (journal && record) this.observeJournalCreate(journal, record, owner, revision);
      };
      if (owner.client.operationBlocked(path)) {
        const blockerId = this.matchingCreateRecord(owner.repository.mutations, '')?.id || '';
        blocked(blockerId);
        const fallback = this.draft, stamp = this.composerEdits.identity();
        await this.patchDraft(client, COMPOSER_DRAFT, (raw: string): string | undefined => {
          const saved = Wire.parse(raw);
          if (['pending', 'unknown'].includes(Wire.text(saved, 'write_state'))) {
            blocked(Wire.text(saved, 'write_operation') || blockerId);
            return undefined;
          }
          return HealthCreate.record(Wire.text(saved, 'draft', fallback), 'pending', Wire.text(saved, 'draft_revision', stamp), blockerId);
        }, current);
        return undefined;
      }
      const machineList = await owner.repository.call('/api/v1/machines');
      if (!current()) return undefined;
      const expectedMachine = owner.machine;
      const machine = Wire.rows(machineList, 'machines').find((item: Record<string, Object>) => Wire.text(item, 'id') === expectedMachine);
      if (!machine || !this.machineUsable(machine, owner.manager)) {
        this.reportUploadAllowed = false; this.conversationWriteState = 'failed';
        this.error = 'health_default_manager_unavailable'; return undefined;
      }
      this.reportUploadAllowed = true;
      const receipt = new HealthCreate(owner, submittedStamp, sendingDraft ? text : undefined);
      reserved = await receipt.reserve(this.draft, this.composerEdits.identity(), current, blocked);
      if (!reserved) return undefined;
      if (!current()) {
        const released = await receipt.releaseUnsent('request_updated');
        if (this.writeSlot.owns(ticket) && this.conversationWriteState === 'sending') {
          this.error = 'request_updated';
          this.conversationWriteState = released ? 'failed' : 'unknown';
        }
        return undefined;
      }
      this.observeCreate(receipt, owner, revision);
      observed = true;
      const row = await this.postConversation(receipt, prompt, current);
      if (!row || !current()) return undefined;
      try { await this.load(owner, revision); }
      catch (failure) { if (current()) this.error = this.errorCode(failure as Error); }
      return current() ? row : undefined;
    } catch (failure) {
      if (this.writeSlot.owns(ticket) && this.revision === revision && this.healthClient === client && this.client === root) {
        this.error = this.errorCode(failure as Error);
        this.conversationWriteState = this.error === 'pending_action' ? 'pending' : 'failed';
      }
      return undefined;
    } finally {
      if (!observed && this.writeSlot.owns(ticket) && this.conversationWriteState === 'sending') {
        this.conversationWriteState = 'failed';
      }
      this.writeSlot.finish(ticket);
    }
  }

  private async postConversation(receipt: HealthCreate, prompt: string, current: () => boolean): Promise<ResourceRow | undefined> {
    const owner = receipt.owner;
    let admitted = false;
    const admit = (): boolean => {
      const ok = current() && this.reportUploadAllowed && receipt.valid();
      if (ok) admitted = true;
      return ok;
    };
    const validReply = (reply: Record<string, Object>): boolean => {
      const session = Wire.object(reply, 'session');
      const row = ResourceRow.from(session, 'conversation');
      const state = Wire.text(reply, 'state').trim().toLowerCase();
      const status = Wire.text(reply, 'status').trim().toLowerCase();
      if (state === 'failed' || status === 'failed' || state === 'unknown' || state === 'pending' ||
          status === 'unknown' || status === 'pending') {
        return false;
      }
      return !!row.id.trim() && (!Wire.has(reply, 'ok') || reply['ok'] === true) &&
        (!Wire.has(session, 'manager') || session['manager'] === owner.manager) &&
        (!Wire.has(session, 'machine_id') || session['machine_id'] === owner.machine) &&
        (!Wire.has(session, 'space') || session['space'] === HEALTH_SPACE);
    };
    let result: Record<string, Object>;
    try {
      result = await owner.repository.call(owner.target, 'POST', payload(['prompt', 'space'], [prompt, HEALTH_SPACE]),
        receipt.operation, admit, false, validReply);
    } catch (failure) {
      const error = failure as Error;
      const detail = error as Object as Record<string, Object>;
      const status = Wire.number(detail, 'status');
      const preDispatch = error.message === 'pending_action' || error.message === 'scope_retired' ||
        error.message === 'storage_unavailable' || (!admitted && error.message === 'request_updated');
      if (preDispatch) {
        await receipt.releaseUnsent(this.errorCode(error));
        if (error.message === 'pending_action' && this.ownsEditor(owner.client)) {
          const journal = owner.repository.mutations;
          const blocker = this.matchingCreateRecord(journal, '');
          if (journal && blocker) {
            this.conversationWriteState = 'pending';
            this.error = 'pending_action';
            this.observeJournalCreate(journal, blocker, owner, this.revision);
          }
        }
        return undefined;
      }
      const refused = error.message === 'request_updated' || detail['resultUnknown'] === false || (status >= 400 && status < 500);
      const state = Wire.bool(detail, 'resultPending') ? 'pending' :
        Wire.bool(detail, 'resultUnknown') || !refused ? 'unknown' : 'failed';
      await receipt.settle(state, state === 'unknown' ? 'result_unknown' : this.errorCode(error));
      return undefined;
    }
    if (!validReply(result)) {
      await receipt.settle('unknown', 'result_unknown');
      return undefined;
    }
    const session = Wire.object(result, 'session');
    const row = ResourceRow.from(session, 'conversation');
    if (!await receipt.settle('done', '') || !current()) return undefined;
    row.manager = owner.manager; row.machine = owner.machine;
    row.session = Wire.text(session, 'session_id', row.id); row.path = Wire.text(session, 'cwd');
    const data = row.data(); data['space'] = HEALTH_SPACE; row.raw = JSON.stringify(data);
    return row;
  }

  async archive(row: ResourceRow): Promise<boolean> {
    const client = this.healthClient, root = this.client;
    if (!root || !client || !this.canArchiveConversation(row) || this.busy) return false;
    const revision = this.revision, target = row.key(), path = '/api/v1/assistant/conversations/' + segment(row.id) + '/archive';
    const ticket = this.writeSlot.begin(); this.writeState = 'sending'; this.error = '';
    let owner: HealthOwner | undefined;
    try {
      owner = await this.ownerSnapshot(root, client, target, revision);
      if (!this.current(owner, revision, target) || !this.canArchiveConversation(row)) return false;
      if (owner.client.operationBlocked(path)) { this.writeState = 'pending'; this.error = 'pending_action'; return false; }
      const captured = owner;
      const response = await captured.repository.call(path, 'POST', {}, operationId(),
        (): boolean => this.current(captured, revision, target) && this.canArchiveConversation(row), true);
      if (!this.current(owner, revision, target)) return false;
      if ((Wire.has(response, 'ok') && !Wire.bool(response, 'ok')) ||
        (Wire.has(response, 'archived') && !Wire.bool(response, 'archived'))) throw new Error('health_request_failed');
      this.conversations = this.conversations.filter((item: ResourceRow) => item.key() !== target);
      this.writeState = 'done';
      try { await this.readArchivedHistory(owner, revision); }
      catch (failure) { if (this.current(owner, revision, target)) this.error = this.errorCode(failure as Error); }
      return true;
    } catch (failure) {
      if (!owner) {
        if (this.revision === revision && this.healthClient === client && this.client === root) {
          this.writeState = 'failed'; this.error = this.errorCode(failure as Error);
        }
        return false;
      }
      if (!this.current(owner, revision, target)) return false;
      this.writeState = this.unknownWrite(failure as Error); this.error = this.errorCode(failure as Error);
      if (this.writeState === 'unknown' || this.writeState === 'pending') {
        try { await this.readArchivedHistory(owner, revision); } catch (_) { /* Keep the unresolved write visible. */ }
      }
      return false;
    } finally { this.writeSlot.finish(ticket); }
  }

  private async readArchivedHistory(owner: HealthOwner, revision: number): Promise<void> {
    const read = ++this.historyReadGeneration;
    const snapshot = await owner.repository.call('/api/v1/assistant?space=' + HEALTH_SPACE);
    if (read !== this.historyReadGeneration || !this.current(owner, revision, owner.target)) return;
    if (Wire.text(snapshot, 'machine_id') !== owner.machine || !Array.isArray(snapshot['conversations'])) {
      throw new Error('request_updated');
    }
    this.conversations = this.historyRows(snapshot, owner);
  }

  openMemory(file: HealthMemoryFile): void {
    const selectionSeq = ++this.memorySelectionSeq, draftRev = ++this.memoryDraftRevision;
    this.selectedMemory = file; this.memoryDraft = file.content; this.memoryDraftStamp = ''; this.memoryError = ''; this.memoryWriteState = '';
    this.memoryDraftFailure = false; this.memoryDraftFailureTarget = file.name;
    if (file.name !== MEMORY_INDEX) this.loadMemoryDraft(file, selectionSeq, draftRev).catch(() => undefined);
  }

  memoryEntries(): HealthMemoryFile[] { return this.memories.filter((file: HealthMemoryFile) => file.name !== MEMORY_INDEX); }

  indexMemory(): HealthMemoryFile | undefined { return this.memories.find((file: HealthMemoryFile) => file.name === MEMORY_INDEX); }

  canEditMemory(): boolean { return !!this.selectedMemory && this.selectedMemory.name !== MEMORY_INDEX; }

  canSaveMemory(): boolean {
    const file = this.selectedMemory;
    return !!file && this.canEditMemory() && file.content !== this.memoryDraft && !this.busy &&
      !['pending', 'unknown'].includes(this.memoryWriteState);
  }

  setMemoryDraft(value: string): void {
    const file = this.selectedMemory, client = this.healthClient, revision = this.revision;
    this.memoryDraftRevision++;
    this.memoryDraft = value;
    if (!file || !client || file.name === MEMORY_INDEX) return;
    const stamp = operationId();
    this.memoryDraftStamp = stamp;
    this.memoryDraftFailure = false; this.memoryDraftFailureTarget = file.name;
    const scope = client.scope(), manager = client.profile.manager;
    const key = this.memoryDraftKey(file.name), epoch = client.viewRevision(key), raw = JSON.stringify(payload(['content', 'revision'], [value, stamp]));
    this.memoryWrite = MemoryDraftWrites.run(client, scope, key, async (): Promise<void> => {
      if (client.scope() !== scope || client.profile.manager !== manager)
        throw new Error('health_storage_unavailable');
      await client.saveView(key, raw, epoch);
      if (client.scope() !== scope || client.profile.manager !== manager)
        throw new Error('health_storage_unavailable');
      if (this.memoryDraft === value && this.selectedMemory?.name === file.name) this.memoryDraftFailure = false;
    }).catch((failure: Error) => {
      if (this.revision === revision && this.healthClient === client && this.selectedMemory?.name === file.name && this.memoryDraft === value) {
        this.memoryDraftFailure = true;
        this.memoryDraftFailureTarget = file.name;
        this.memoryError = this.errorCode(failure);
      }
    });
  }

  async saveMemory(): Promise<boolean> {
    const file = this.selectedMemory, client = this.healthClient, root = this.client;
    if (!file || !client || !root || !this.canSaveMemory() || ['pending', 'unknown'].includes(this.memoryWriteState)) return false;
    const revision = this.revision, target = file.name, path = '/api/v1/assistant/memory/' + segment(file.name) + '?space=' + HEALTH_SPACE;
    const content = this.memoryDraft, stamp = this.memoryDraftStamp;
    const key = this.memoryDraftKey(file.name), scope = client.scope();
    const ticket = this.writeSlot.begin();
    this.memoryWriteState = 'sending'; this.memoryError = '';
    let owner: HealthOwner | undefined;
    try {
      await Promise.all([this.memoryWrite, MemoryDraftWrites.wait(client, scope, key)]);
      if (this.revision !== revision || this.selectedMemory?.name !== target || this.memoryDraft !== content) return false;
      if (this.memoryDraftFailure && this.memoryDraftFailureTarget === target) throw new Error('health_storage_unavailable');
      owner = await this.ownerSnapshot(root, client, target, revision);
      if (!this.current(owner, revision, target) || this.selectedMemory?.name !== target || this.memoryDraft !== content) return false;
      if (owner.client.operationBlocked(path)) { this.memoryWriteState = 'pending'; this.memoryError = 'pending_action'; return false; }
      const captured = owner;
      await captured.repository.call(path, 'PUT', payload(['content'], [content]), operationId(),
        (): boolean => this.current(captured, revision, target) && this.selectedMemory?.name === target && this.memoryDraft === content, true);
      if (!this.current(owner, revision, target) || this.selectedMemory?.name !== target) return false;
      this.memoryWriteState = 'done';
      file.content = content;
      try { await this.load(owner, revision); }
      catch (failure) { if (this.current(owner, revision)) this.memoryError = this.errorCode(failure as Error); }
      this.clearMemoryDraft(owner, file, content, stamp);
      return true;
    } catch (failure) {
      if (!owner || !this.current(owner, revision, target)) { if (!owner && this.revision === revision) this.memoryWriteState = 'failed'; return false; }
      this.memoryWriteState = this.unknownWrite(failure as Error); this.memoryError = this.errorCode(failure as Error); return false;
    } finally { this.writeSlot.finish(ticket); }
  }

  async deleteMemory(): Promise<boolean> {
    const file = this.selectedMemory, client = this.healthClient, root = this.client;
    if (!file || !client || !root || !this.canEditMemory() || this.busy || ['pending', 'unknown', 'deleted'].includes(this.memoryWriteState)) return false;
    const revision = this.revision, target = file.name, path = '/api/v1/assistant/memory/' + segment(file.name) + '?space=' + HEALTH_SPACE;
    const key = this.memoryDraftKey(file.name), scope = client.scope();
    const ticket = this.writeSlot.begin();
    this.memoryWriteState = 'sending'; this.memoryError = '';
    let owner: HealthOwner | undefined;
    try {
      await Promise.all([this.memoryWrite, MemoryDraftWrites.wait(client, scope, key)]);
      if (this.revision !== revision || this.selectedMemory?.name !== target) return false;
      owner = await this.ownerSnapshot(root, client, target, revision);
      if (!this.current(owner, revision, target) || this.selectedMemory?.name !== target) return false;
      if (owner.client.operationBlocked(path)) { this.memoryWriteState = 'pending'; this.memoryError = 'pending_action'; return false; }
      const captured = owner;
      await captured.repository.call(path, 'DELETE', {}, operationId(),
        (): boolean => this.current(captured, revision, target) && this.selectedMemory?.name === target, true);
      if (!this.current(owner, revision, target) || this.selectedMemory?.name !== target) return false;
      this.memoryWriteState = 'deleted'; this.memories = this.memories.filter((item: HealthMemoryFile) => item.name !== target);
      this.selectedMemory = undefined; this.memoryDraft = '';
      this.memorySelectionSeq++; this.memoryDraftRevision++;
      this.clearMemoryDraft(owner, file);
      return true;
    } catch (failure) {
      if (!owner || !this.current(owner, revision, target)) { if (!owner && this.revision === revision) this.memoryWriteState = 'failed'; return false; }
      this.memoryWriteState = this.unknownWrite(failure as Error); this.memoryError = this.errorCode(failure as Error); return false;
    } finally { this.writeSlot.finish(ticket); }
  }

  async deleteReport(report: HealthReport): Promise<boolean> {
    const client = this.healthClient, root = this.client;
    if (!root || !client || !this.machine || this.busy || !report.name || report.row.manager !== this.owner ||
      report.row.machine !== this.machine || this.reports.every((item: HealthReport) => item.row.key() !== report.row.key())) return false;
    const revision = this.revision, target = report.row.key();
    const path = '/api/v1/machines/' + segment(this.machine) + '/health/reports/' + segment(report.name);
    const ticket = this.writeSlot.begin();
    this.writeState = 'sending'; this.error = '';
    let owner: HealthOwner | undefined;
    try {
      owner = await this.ownerSnapshot(root, client, target, revision);
      if (!this.current(owner, revision, target) || this.machine !== owner.machine || this.reports.every((item: HealthReport) => item.row.key() !== target)) return false;
      if (owner.client.operationBlocked(path)) { this.writeState = 'pending'; this.error = 'pending_action'; return false; }
      const captured = owner;
      await captured.repository.call(path, 'DELETE', {}, operationId(),
        (): boolean => this.current(captured, revision, target) && this.machine === captured.machine &&
          this.reports.some((item: HealthReport) => item.row.key() === target), true);
      if (!this.current(owner, revision, target) || report.row.manager !== owner.manager || report.row.machine !== this.machine) return false;
      this.writeState = 'done'; this.reports = this.reports.filter((item: HealthReport) => item.name !== report.name); return true;
    } catch (failure) {
      if (!owner || !this.current(owner, revision, target)) { if (!owner && this.revision === revision) this.writeState = 'failed'; return false; }
      this.writeState = this.unknownWrite(failure as Error); this.error = this.errorCode(failure as Error); return false;
    } finally { this.writeSlot.finish(ticket); }
  }

  composerOwner(): string {
    const child=this.healthClient;
    return JSON.stringify([this.rootScope,this.rootGeneration,this.owner,child?.scope() || '',child?.connectionGeneration(),this.machine]);
  }

  canUploadReports(): boolean {
    // The first render precedes connection to the owner's view. Read the observable readiness first
    // so ArkUI enables the existing controls when the default machine is confirmed.
    return this.reportUploadAllowed && !this.busy && !!this.machine && !!this.healthClient?.connected &&
      !!this.client?.connected && this.client.owns(this.rootGeneration,this.rootScope);
  }

  private createBlocked(): boolean {
    return ['sending', 'pending', 'unknown'].includes(this.conversationWriteState);
  }

  canStartConversation(): boolean { return this.canUploadReports() && !this.createBlocked(); }

  /** Upload one confirmed PDF/photo into this manager's Health reports directory. */
  async uploadReport(name: string, bytes: ArrayBuffer): Promise<string | undefined> {
    const client = this.healthClient, root = this.client;
    const cleanName = name.trim();
    const extension = cleanName.toLowerCase().split('.').pop() || '';
    if (!root || !client) return undefined;
    if (!this.canUploadReports()) {
      this.reportUploadState = 'failed'; this.error = 'health_default_manager_unavailable'; return undefined;
    }
    if (!this.validReportName(cleanName) || !['pdf', 'jpg', 'jpeg', 'png', 'webp', 'gif', 'bmp', 'heic', 'heif', 'avif'].includes(extension) ||
      bytes.byteLength <= 0 || bytes.byteLength > MAX_HEALTH_REPORT_BYTES) {
      this.reportUploadState = 'failed';
      this.error = bytes.byteLength > MAX_HEALTH_REPORT_BYTES ? 'health_report_file_too_large' : 'health_report_file_unsupported';
      return undefined;
    }
    const revision = this.revision;
    const path = '/api/v1/machines/' + segment(this.machine) + '/files?name=' + segment(cleanName) + '&dest=health';
    const ticket = this.writeSlot.begin();
    this.reportUploadState = 'sending'; this.error = '';
    let owner: HealthOwner | undefined;
    try {
      owner = await this.ownerSnapshot(root, client, path, revision);
      if (!this.current(owner, revision, path)) return undefined;
      if (owner.client.operationBlocked(path)) {
        this.reportUploadState = 'unknown'; this.error = 'result_unknown'; return undefined;
      }
      const machineList = await owner.repository.call('/api/v1/machines');
      if (!this.current(owner, revision, path) || this.machine !== owner.machine) return undefined;
      const expectedMachine = owner.machine;
      const machine = Wire.rows(machineList, 'machines').find((item: Record<string, Object>) => Wire.text(item, 'id') === expectedMachine);
      if (!machine || !this.machineUsable(machine, owner.manager)) {
        this.reportUploadState = 'failed'; this.error = 'health_default_manager_unavailable'; return undefined;
      }
      this.reportUploadAllowed = true;
      const captured = owner;
      const receipt = await captured.repository.upload(path, bytes, (): boolean =>
        this.current(captured, revision, path) && this.owner === captured.manager &&
        this.healthClient === captured.client && this.machine === captured.machine && this.reportUploadAllowed);
      if (!this.current(owner, revision, path)) return undefined;
      const remotePath = Wire.text(receipt, 'path');
      if (!this.validReportPath(remotePath)) {
        // The upload endpoint acknowledged a report but gave no usable location; do not offer a retry.
        this.reportUploadState = 'unknown'; this.error = 'result_unknown'; return undefined;
      }
      this.reportUploadState = 'done';
      try { await this.load(owner, revision); }
      catch (failure) { if (this.current(owner, revision, path)) this.error = this.errorCode(failure as Error); }
      if (!this.current(owner, revision, path) || this.machine !== owner.machine) return undefined;
      return remotePath;
    } catch (failure) {
      if (!owner || !this.current(owner, revision, path)) {
        if (!owner && this.revision === revision && this.healthClient === client) {
          this.reportUploadState = 'failed'; this.error = this.errorCode(failure as Error);
        }
        return undefined;
      }
      this.reportUploadState = this.unknownWrite(failure as Error);
      this.error = this.errorCode(failure as Error);
      return undefined;
    } finally { this.writeSlot.finish(ticket); }
  }

  isHealthConversation(row: ResourceRow): boolean {
    const data = row.data();
    return row.kind === 'conversation' && row.id.length > 0 && row.manager === this.owner && row.machine === this.machine &&
      Wire.text(data, 'space') === HEALTH_SPACE;
  }

  listedConversation(row: ResourceRow): ResourceRow | undefined {
    return this.isHealthConversation(row) ? this.conversations.find((item: ResourceRow) => item.key() === row.key()) : undefined;
  }

  canArchiveConversation(row: ResourceRow): boolean { return !!this.listedConversation(row); }

  openReport(report: HealthReport, record: boolean): ResourceRow | undefined {
    const path = record ? report.recordPath : report.path;
    if (!path || report.row.manager !== this.owner || report.row.machine !== this.machine ||
      this.reports.every((item: HealthReport) => item.row.key() !== report.row.key())) return undefined;
    const row = new ResourceRow(report.name, report.title, 'file');
    row.manager = this.owner; row.machine = this.machine; row.path = path; row.detail = report.name;
    return row;
  }

  private async resolveDefault(client: ClientModel, revision: number, readRev: number = -1): Promise<HealthOwner> {
    const rootGeneration = client.connectionGeneration(), rootScope = client.scope(), rootManager = client.profile.manager;
    if (!client.connected || client.demo || !client.profile.id) throw new Error('offline');
    const rootRepo = client.repo();
    const roster = await rootRepo.call('/api/v1/managers');
    if (!client.owns(rootGeneration, rootScope) || !client.connected || this.revision !== revision) throw new Error('request_updated');
    const defaultManager = Wire.text(roster, 'default');
    if (!defaultManager) throw new Error('health_default_manager_unavailable');
    const info = Wire.rows(roster, 'managers').find((row: Record<string, Object>) => Wire.text(row, 'id') === defaultManager);
    if (!info || Wire.bool(info, 'installing') || !Wire.bool(info, 'online')) throw new Error('health_default_manager_unavailable');
    // Pin input as soon as a manager is known. A concurrent refresh must not
    // relabel the previous editor while its viewFor() is still resolving.
    if (!this.draftManager && readRev === this.readRevision) this.draftManager = defaultManager;
    const reference = ResourceRow.from(info, 'manager'); reference.manager = defaultManager;
    const view = await client.viewFor(reference);
    if (!client.owns(rootGeneration, rootScope) || this.revision !== revision || view.profile.manager !== defaultManager || !view.connected) {
      throw new Error('request_updated');
    }
    const generation = view.connectionGeneration(), scope = view.scope(), repository = view.repo();
    const target = this.healthTarget(defaultManager);
    const owner = new HealthOwner(client, rootGeneration, rootScope, rootManager, view, repository, generation, scope, defaultManager, target);
    return owner;
  }

  private async ownerSnapshot(root: ClientModel, client: ClientModel, target: string, revision: number): Promise<HealthOwner> {
    if (!this.ownsEditor(client)) throw new Error('request_updated');
    const latest = await this.resolveDefault(root, revision);
    if (!this.ownsEditor(client) || !this.rootCurrent(root, revision, latest) || !this.current(latest, revision, latest.target) || latest.manager !== this.owner || latest.client !== client)
      throw new Error('request_updated');
    const owner = new HealthOwner(root, latest.rootGeneration, latest.rootScope, latest.rootManager, latest.client, latest.repository,
      latest.generation, latest.scope, latest.manager, target);
    owner.machine = this.machine;
    return owner;
  }

  private healthTarget(manager: string): string { return JSON.stringify([manager, HEALTH_SPACE]); }

  private rootCurrent(root: ClientModel, revision: number, owner: HealthOwner): boolean {
    return this.revision === revision && this.client === root && owner.rootGeneration === this.rootGeneration &&
      owner.rootScope === this.rootScope && owner.rootManager === this.rootManager && root.connected &&
      root.owns(owner.rootGeneration, owner.rootScope) && root.profile.manager === owner.rootManager;
  }

  private current(owner: HealthOwner, revision: number, target: string = owner.target): boolean {
    return owner.target === target && this.rootCurrent(owner.root, revision, owner) &&
      (!this.healthClient || this.healthClient === owner.client) && owner.connected();
  }

  private storageCurrent(client: ClientModel, generation: number, scope: string, manager: string, revision: number): boolean {
    return this.revision === revision && this.ownsEditor(client) && client.connected && client.owns(generation, scope) &&
      client.scope() === scope && client.profile.manager === manager && manager === this.owner;
  }

  private clearOwnerState(): void {
    this.writeSlot.invalidate();
    this.intake.close();
    this.memorySelectionSeq++; this.memoryDraftRevision++; this.memoryDraftStamp = '';
    this.healthClient = undefined; this.healthGeneration = -1; this.owner = ''; this.machine = '';
    this.conversations = []; this.memories = []; this.reports = []; this.selectedMemory = undefined; this.memoryDraft = '';
    this.writeState = ''; this.conversationWriteState = ''; this.memoryWriteState = ''; this.reportUploadState = ''; this.reportUploadAllowed = false;
  }

  private async load(owner: HealthOwner, revision: number, readRev: number = ++this.readRevision): Promise<void> {
    this.intake.bind(owner.client,owner.root.features.includes('health_intake'),() => this.current(owner,revision),
      async ():Promise<boolean> => {
        const checked=await this.ownerSnapshot(owner.root,owner.client,this.healthTarget(owner.manager),revision);
        return this.current(checked,revision) && checked.manager===owner.manager;
      });
    await Promise.all([this.loadResources(owner,revision,readRev),this.intake.refresh()]);
  }
  private async loadResources(owner: HealthOwner, revision: number, readRev: number): Promise<void> {
    // The health list itself supplies the manager's configured assistant machine and health cwd.
    const read = ++this.historyReadGeneration;
    const assistant = await owner.repository.call('/api/v1/assistant?space=' + HEALTH_SPACE);
    if (!this.current(owner, revision, owner.target) || this.readRevision !== readRev) return;
    owner.machine = Wire.text(assistant, 'machine_id'); this.machine = owner.machine;
    if (!owner.machine) throw new Error('health_default_manager_unavailable');
    try {
      const machineList = await owner.repository.call('/api/v1/machines');
      if (!this.current(owner, revision, owner.target) || this.readRevision !== readRev) return;
      const expectedMachine = owner.machine;
      const machine = Wire.rows(machineList, 'machines').find((item: Record<string, Object>) => Wire.text(item, 'id') === expectedMachine);
      this.reportUploadAllowed = !!machine && this.machineUsable(machine, owner.manager);
    } catch (_) {
      if (!this.current(owner, revision, owner.target) || this.readRevision !== readRev) return;
      this.reportUploadAllowed = false;
    }
    if (read === this.historyReadGeneration) this.conversations = this.historyRows(assistant, owner);
    this.error = this.reportUploadAllowed ? '' : 'health_default_manager_unavailable';

    let memoryFailure: Error | undefined;
    try {
      const memory = await owner.repository.call('/api/v1/assistant/memory?space=' + HEALTH_SPACE);
      if (!this.current(owner, revision, owner.target) || this.readRevision !== readRev) return;
      this.memories = Wire.rows(memory, 'files').map((data: Record<string, Object>) => new HealthMemoryFile(
        Wire.text(data, 'name'), Wire.text(data, 'content'), Wire.text(data, 'updated_at'))).filter((file: HealthMemoryFile) => !!file.name);
      this.memoryError = '';
    } catch (failure) { memoryFailure = failure as Error; if (this.current(owner, revision) && this.readRevision === readRev) this.memoryError = this.errorCode(failure as Error); }

    try {
      const reports = await owner.repository.call('/api/v1/machines/' + segment(owner.machine) + '/health/reports');
      if (!this.current(owner, revision, owner.target) || this.readRevision !== readRev) return;
      this.reports = Wire.rows(reports, 'reports').map((data: Record<string, Object>) => {
        const report = new HealthReport(); report.name = Wire.text(data, 'name'); report.title = Wire.text(data, 'title', report.name);
        report.path = Wire.text(data, 'path'); report.recordPath = Wire.text(data, 'record_path');
        report.size = Wire.number(data, 'size'); report.modifiedAt = Wire.text(data, 'modified_at');
        report.row = new ResourceRow(report.name, report.title, 'health_report'); report.row.manager = owner.manager;
        report.row.machine = owner.machine; report.row.path = report.recordPath || report.path; report.row.detail = report.name;
        return report;
      }).filter((report: HealthReport) => !!report.name);
      if (!memoryFailure && this.reportUploadAllowed) this.error = '';
    } catch (failure) { if (this.current(owner, revision) && this.readRevision === readRev) this.error = this.errorCode(failure as Error); }
  }

  private async loadMemoryDraft(file: HealthMemoryFile, selectionSeq: number, draftRev: number): Promise<void> {
    const client = this.healthClient, revision = this.revision;
    if (!client) return;
    const generation = client.connectionGeneration(), scope = client.scope(), manager = client.profile.manager;
    const key = this.memoryDraftKey(file.name);
    try {
      const pending = MemoryDraftWrites.pending(client, scope, key);
      if (pending) {
        await pending;
        if (!this.storageCurrent(client, generation, scope, manager, revision) ||
          this.memorySelectionSeq !== selectionSeq || this.memoryDraftRevision !== draftRev ||
          this.selectedMemory?.name !== file.name) return;
      }
      const raw = await client.loadView(key);
      if (!this.storageCurrent(client, generation, scope, manager, revision) ||
        this.memorySelectionSeq !== selectionSeq || this.memoryDraftRevision !== draftRev ||
        this.selectedMemory?.name !== file.name || !raw) return;
      const parsed = Wire.parse(raw);
      this.memoryDraft = Wire.text(parsed, 'content', file.content);
      this.memoryDraftStamp = Wire.text(parsed, 'revision');
    } catch (_) {
      if (this.revision === revision && this.memorySelectionSeq === selectionSeq && this.selectedMemory?.name === file.name) {
        this.memoryError = 'health_storage_unavailable';
      }
    }
  }

  private memoryDraftKey(name: string): string { return 'health-memory-draft:' + JSON.stringify([this.owner, name]); }

  private clearMemoryDraft(owner: HealthOwner, file: HealthMemoryFile, expectedContent?: string, expectedStamp?: string): void {
    const revision = this.revision;
    if (!this.current(owner, revision, owner.target)) return;
    const client = owner.client, generation = owner.generation, scope = owner.scope, manager = owner.manager;
    const key = this.memoryDraftKey(file.name);
    const lease = client.captureView(key);
    this.memoryWrite = MemoryDraftWrites.run(client, scope, key, async (): Promise<void> => {
      if (!this.storageCurrent(client, generation, scope, manager, revision)) return;
      if (expectedContent !== undefined) {
        const saved = await client.loadView(key);
        if (!saved) return;
        const parsed = Wire.parse(saved);
        const storedContent = Wire.text(parsed, 'content');
        const storedStamp = Wire.text(parsed, 'revision');
        if (storedContent !== expectedContent || (storedStamp && storedStamp !== expectedStamp)) return;
        if (lease.compareAndWrite) {
          if (!lease.valid()) return;
          await lease.compareAndWrite(saved, '');
          return;
        }
      }
      await client.saveView(key, '');
    }).catch(() => undefined);
  }

  private matchingCreateRecord(journal: MutationStore | undefined, operation: string): MutationRecord | undefined {
    if (!journal || journal.scopeRetired) return undefined;
    if (operation) {
      const record = journal.record(operation);
      return record && record.id === operation && record.path === CREATE_CONVERSATION_PATH && record.method === 'POST'
        ? record : undefined;
    }
    return journal.blocked().find((record: MutationRecord): boolean =>
      record.path === CREATE_CONVERSATION_PATH && record.method === 'POST');
  }

  private async reconcileJournalCreate(owner: HealthOwner, operation: string, state: string): Promise<string> {
    const lease = owner.client.captureView(COMPOSER_DRAFT);
    const terminal = state === 'done' ? 'done' : state === 'checked' ? 'checked' : 'failed';
    const leaseValid = (): boolean => owner.client.scope() === owner.scope &&
      owner.client.profile.manager === owner.manager && lease.valid();
    let outcome = 'mismatch';
    try {
      await EditorWrites.patch(owner.scope, COMPOSER_DRAFT, leaseValid,
        lease.read, lease.compareAndWrite, (raw: string): string | undefined => {
          const saved = Wire.parse(raw);
          const savedState = Wire.text(saved, 'write_state');
          const savedOp = Wire.text(saved, 'write_operation');
          if (!['unknown', 'pending'].includes(savedState)) {
            outcome = 'already_clear';
            return undefined;
          }
          if (savedOp && savedOp !== operation) {
            outcome = 'mismatch';
            return undefined;
          }
          const text = Wire.text(saved, 'draft'), stamp = Wire.text(saved, 'draft_revision');
          const consume = terminal === 'done' && HealthCreate.matchesSaved(saved, text, stamp);
          outcome = 'cleared';
          return HealthCreate.record(consume ? '' : text, terminal, consume ? '' : stamp, operation);
        });
    } catch (_) {
      return 'mismatch';
    }
    return outcome;
  }

  private observeJournalCreate(journal: MutationStore, record: MutationRecord, owner: HealthOwner, revision: number): void {
    this.stopObservingCreate?.();
    const lease = owner.client.captureView(COMPOSER_DRAFT);
    this.stopObservingCreate = journal.observeTerminal(record, (settled: MutationRecord): void => {
      this.stopObservingCreate = undefined;
      const nextState = settled.state === 'done' ? 'done' : settled.state === 'checked' ? 'checked' : 'failed';
      const nextError = nextState === 'failed' ? 'health_request_failed' : '';
      void this.reconcileJournalCreate(owner, settled.id, nextState).then(async (outcome: string): Promise<void> => {
        if (outcome === 'mismatch' || this.revision !== revision || !this.ownsEditor(owner.client) ||
            owner.client.scope() !== owner.scope || owner.client.profile.manager !== owner.manager || !lease.valid()) return;
        this.conversationWriteState = nextState;
        this.error = nextError;
        if (nextState === 'done' && !this.composerEdits.edited()) {
          const editTicket = this.composerEdits.capture();
          try {
            const latest = Wire.parse(await owner.client.loadView(COMPOSER_DRAFT));
            if (this.revision === revision && this.ownsEditor(owner.client) &&
                this.composerEdits.current(editTicket) && !this.composerEdits.edited()) {
              const storedDraft = Wire.text(latest, 'draft');
              const storedStamp = Wire.text(latest, 'draft_revision');
              if (storedDraft !== this.draft || storedStamp !== this.composerEdits.identity()) {
                this.draft = storedDraft;
                this.composerEdits.reset(storedStamp);
              }
            }
          } catch (failure) {
            console.warn('health:composer_reload_after_journal_done_failed', (failure as Error)?.message || '');
          }
        }
      });
    });
  }

  private observeCreate(receipt: HealthCreate, owner: HealthOwner, revision: number): void {
    this.stopObservingCreate?.();
    this.stopObservingCreate = receipt.observe((state: string, error: string, durable: boolean = false): void => {
      const terminal = state !== 'pending' && state !== 'unknown';
      if (terminal) this.stopObservingCreate = undefined;
      const live = durable
        ? (this.revision === revision && this.ownsEditor(owner.client) && receipt.leaseValidForOwner())
        : (this.revision === revision && this.ownsEditor(owner.client) && this.current(owner, revision) && receipt.valid());
      if (!live) return;
      this.conversationWriteState = state;
      this.error = error;
      if (state === 'done' && receipt.matches(this.draft, this.composerEdits.identity())) {
        this.composerEdits.reset();
        this.draft = '';
      }
    });
  }

  private historyRows(assistant: Record<string, Object>, owner: HealthOwner): ResourceRow[] {
    const inSpace = Wire.rows(assistant, 'conversations').filter((data: Record<string, Object>) =>
      !Wire.bool(data, 'archived') && (!Wire.text(data, 'space') || Wire.text(data, 'space') === HEALTH_SPACE));
    inSpace.sort((a: Record<string, Object>, b: Record<string, Object>): number => conversationUpdatedAt(b) - conversationUpdatedAt(a));
    return inSpace.map((data: Record<string, Object>) => {
      const row = ResourceRow.from(data, 'conversation'); row.manager = owner.manager;
      row.machine = Wire.text(data, 'machine_id', owner.machine); row.session = Wire.text(data, 'session_id', row.id);
      row.path = Wire.text(data, 'cwd');
      const stamp = row.data(); stamp['space'] = HEALTH_SPACE; row.raw = JSON.stringify(stamp);
      return row;
    }).filter((row: ResourceRow) => !row.isDone());
  }

  private unknownWrite(error: Error): string {
    const data = error as Object as Record<string, Object>;
    return Wire.bool(data, 'resultPending') ? 'pending' : Wire.bool(data, 'resultUnknown') ? 'unknown' : 'failed';
  }

  private errorCode(error: Error): string {
    const known = ['offline', 'request_updated', 'permission_denied', 'pending_action', 'result_unknown',
      'health_default_manager_unavailable', 'storage_unavailable', 'health_storage_unavailable',
      'health_report_file_too_large', 'health_report_file_unsupported', 'health_report_node_outdated'];
    const data = error as Object as Record<string, Object>;
    const status = Wire.number(data, 'status');
    return error.message === 'node_outdated' ? 'health_report_node_outdated' :
      known.includes(error.message) ? error.message : status === 401 || status === 403 ? 'permission_denied' :
      Wire.bool(data, 'resultPending') ? 'pending' : Wire.bool(data, 'resultUnknown') ? 'result_unknown' : 'health_request_failed';
  }

  private machineUsable(machine: Record<string, Object>, manager: string): boolean {
    return Wire.text(machine, 'id').length > 0 &&
      (!Wire.text(machine, 'manager') || Wire.text(machine, 'manager') === manager) &&
      Wire.bool(machine, 'online') && (!Wire.has(machine,'trust') || typeof machine['trust']==='string') &&
      ['', 'personal', 'work'].includes(Wire.text(machine, 'trust')) &&
      !Wire.bool(machine, 'pending') && !Wire.bool(machine, 'pending_confirm');
  }

  private validReportName(name: string): boolean {
    return !!name && name.length <= 255 && name === name.trim() && name !== '.' && name !== '..' &&
      !/[\/\\\u0000-\u001f]/.test(name);
  }

  private validReportPath(path: string): boolean {
    return (/^\//.test(path) || /^[A-Za-z]:[\\/]/.test(path)) && /[\\/]reports[\\/]/.test(path);
  }
}
