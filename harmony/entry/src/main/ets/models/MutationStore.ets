import { util } from '@kit.ArkTS';
import { LocalStore } from '../platform/LocalStore';
import type { UniqueLocalKey } from '../platform/LocalStore';
import { isHubStateKey } from '../core/StorageOwnership';
import { HttpFailure } from '../platform/HubTransport';
import { Wire } from './Wire';
import { canonicalMutationPath, mutationIntentKey } from './TaskRouteCompat';

export class MutationRecord {
  id: string = '';
  path: string = '';
  method: string = '';
  manager: string = ''; // The effective manager can differ from the default repository scope.
  payload: string = '';
  state: string = 'pending';
  confirmedPending: boolean = false;
  requiresReceipt: boolean = true;
  createdAt: string = '';
}

// Only state and serialization belong to the database. Each caller does I/O on
// an active open handle for the shared session, so closing either window leaves
// the other one usable and lets late settlement persist through the live handle.
class MutationJournal {
  readonly handles: WeakMap<LocalStore, MutationStore> = new WeakMap();
  readonly openLocals: Set<LocalStore> = new Set();
  readonly terminalObservers: Map<MutationRecord, Set<(record: MutationRecord) => void>> = new Map();
  readonly changeObservers: Set<() => void> = new Set();
  session: Object | undefined;
  records: MutationRecord[] = [];
  retired: boolean = false;
  loaded: boolean = false;
  loading: Promise<void> | undefined;
  writing: Promise<void> = Promise.resolve();
  retire(): void {
    this.retired = true;
    this.openLocals.clear();
    this.terminalObservers.clear();
    this.changeObservers.clear();
    this.records.forEach((record: MutationRecord) => record.payload = '');
    this.records = [];
  }
}

// Persist before admission. A restart or lost reply never silently creates a replacement write.
export class MutationStore {
  private static stores: WeakMap<Object, Map<string, MutationJournal>> = new WeakMap();
  static forgetHub(local: LocalStore, hub: string): void {
    const scopes = MutationStore.stores.get(local.storageOwner?.() || local); if (!scopes) return;
    for (const scope of scopes.keys()) if (isHubStateKey('mutations:' + scope, hub)) {
      scopes.get(scope)?.retire(); scopes.delete(scope);
    }
  }
  static shared(local: LocalStore, scope: string): MutationStore {
    const owner = local.storageOwner?.() || local;
    const session = local.storageSession?.();
    let scopes = MutationStore.stores.get(owner);
    if (!scopes) { scopes = new Map(); MutationStore.stores.set(owner, scopes); }
    let journal = scopes.get(scope);
    if (!journal || (journal.session !== undefined && journal.session !== session)) {
      journal?.retire();
      journal = new MutationJournal();
      scopes.set(scope, journal);
    }
    journal.session = session;
    if (typeof local.storageSession === 'function') journal.openLocals.add(local);
    let store = journal.handles.get(local);
    if (!store) {
      store = new MutationStore(local, scope, journal);
      journal.handles.set(local, store);
    }
    return store;
  }
  private readonly journal: MutationJournal;
  private get records(): MutationRecord[] { return this.journal.records; }
  private set records(value: MutationRecord[]) { this.journal.records = value; }
  get scopeRetired(): boolean {
    if (this.journal.retired) return true;
    if (this.journal.session === undefined) return false;
    if (this.local.storageSession?.() === this.journal.session) return false;
    for (const candidate of Array.from(this.journal.openLocals)) {
      if (candidate.storageSession?.(true) === this.journal.session) return false;
    }
    return true;
  }
  private activeLocal(): LocalStore {
    if (this.scopeRetired) throw new HttpFailure(0, 'scope_retired', true);
    // A repository can be constructed before open(). Bind at first use in that case.
    if (typeof this.local.storageSession !== 'function') return this.local;
    const own = this.local.storageSession(true);
    if (own) {
      this.journal.session = own;
      this.journal.openLocals.add(this.local);
      return this.local;
    }
    this.journal.openLocals.delete(this.local);
    for (const candidate of Array.from(this.journal.openLocals)) {
      const active = candidate.storageSession?.(true);
      if (!active) {
        this.journal.openLocals.delete(candidate);
        continue;
      }
      if (this.journal.session === undefined || active === this.journal.session) {
        this.journal.session = active;
        return candidate;
      }
      this.journal.openLocals.delete(candidate);
    }
    throw new HttpFailure(0, 'storage_unavailable', true);
  }
  private transaction<T>(action: () => Promise<T>): Promise<T> {
    const result = this.journal.writing.then(() => { this.activeLocal(); return action(); });
    this.journal.writing = result.then(() => {}, () => {});
    return result;
  }
  private key: string;
  private local: LocalStore;
  private readonly scopeManager: string;
  constructor(local: LocalStore, scope: string, journal: MutationJournal = new MutationJournal()) {
    this.journal = journal;
    this.local = local; this.key = 'mutations:' + scope;
    if (typeof local.storageSession === 'function') this.journal.openLocals.add(local);
    // HubRepository scopes the journal by JSON [hubId, managerId]; extracting the manager lets
    // canonicalization collapse a redundant ?manager=<own scope> onto legacy no-query records.
    this.scopeManager = MutationStore.scopeManagerOf(scope);
  }

  /** Extract the manager id from a `JSON.stringify([hubId, managerId])` scope key. */
  static scopeManagerOf(scope: string): string {
    try {
      const parsed = JSON.parse(scope) as Object[];
      if (Array.isArray(parsed) && parsed.length >= 2 && typeof parsed[1] === 'string') return parsed[1] as string;
    } catch (_) { /* non-JSON test scopes: no manager to normalize against */ }
    return '';
  }
  async load(): Promise<void> {
    this.activeLocal();
    if (this.journal.loaded) return;
    if (this.journal.loading) return this.journal.loading;
    this.journal.loading = this.restore();
    try { await this.journal.loading; } finally { this.journal.loading = undefined; }
  }
  private decode(value: Record<string, Object>): MutationRecord {
    const record = new MutationRecord(); record.id = Wire.text(value, 'id');
    // Normalize an upgrade-era /todos journal path to its canonical /tasks twin so unresolved
    // writes keep blocking the equivalent post-upgrade action (cross-prefix dedup, #34278 W1b).
    record.path = canonicalMutationPath(Wire.text(value, 'path'), Wire.text(value, 'method'), this.scopeManager);
    record.manager = Wire.text(value, 'manager');
    record.method = Wire.text(value, 'method'); record.payload = Wire.text(value, 'payload'); record.createdAt = Wire.text(value, 'createdAt');
    record.state = Wire.text(value, 'state', 'unknown'); record.confirmedPending = Wire.bool(value, 'confirmedPending');
    record.requiresReceipt = Wire.bool(value, 'requiresReceipt', record.state === 'pending'); return record;
  }
  private sameOperation(a: MutationRecord, b: MutationRecord): boolean {
    return a.path === b.path && a.method === b.method &&
      (a.manager || this.scopeManager) === (b.manager || this.scopeManager);
  }
  private async restore(): Promise<void> {
    const raw = await this.activeLocal().get(this.key);
    this.activeLocal();
    // Local payloads are individually bounded at admission, rather than as one growing network response.
    const saved: Record<string, Object> = raw ? Wire.record(JSON.parse(raw) as Object) : {};
    this.records = [];
    // Older retries appended the same ID while replacing its one durable row.
    // Keep the last position so pruning cannot delete a still-indexed receipt.
    const ids = new Set<string>();
    for (const id of Wire.strings(saved, 'ids')) {
      ids.delete(id);
      ids.add(id);
    }
    for (const id of ids) {
      const value = await this.activeLocal().get(this.key + ':' + id);
      this.activeLocal();
      if (!value) throw new Error('storage_unavailable');
      const record = this.decode(Wire.record(JSON.parse(value) as Object));
      if (!id || record.id !== id) throw new Error('storage_unavailable');
      if (record.state === 'pending' && !record.confirmedPending) record.state = 'unknown'; this.records.push(record);
    }
    // Migrate the original single-row development format without discarding an uncertain operation.
    for (const value of Wire.rows(saved, 'records')) {
      const record = this.decode(value); if (record.state === 'pending' && !record.confirmedPending) record.state = 'unknown';
      if (!['pending', 'unknown'].includes(record.state)) continue;
      const existing = this.record(record.id);
      if (!record.id || (existing && !this.sameOperation(existing, record))) throw new Error('storage_unavailable');
      if (existing) continue;
      this.records.push(record);
      await this.persist(record);
    }
    await this.saveIndex(); this.journal.loaded = true;
  }
  private async persist(record: MutationRecord): Promise<void> { await this.activeLocal().put(this.key + ':' + record.id, JSON.stringify(record)); }
  private async saveIndex(recent?: MutationRecord): Promise<void> {
    const local = this.activeLocal();
    const ordered = recent ? this.records.filter((item: MutationRecord) => item !== recent).concat([recent]) : this.records;
    const terminal = ordered.filter((item: MutationRecord) => !['pending', 'unknown'].includes(item.state));
    const removed = terminal.slice(0, Math.max(0, terminal.length - 100));
    const retained = ordered.filter((item: MutationRecord) => !removed.includes(item));
    await local.put(this.key, JSON.stringify(Wire.payload(['ids'], [retained.map((item: MutationRecord) => item.id)])));
    this.activeLocal();
    this.records = retained;
    for (const record of removed) {
      const removeLocal = this.activeLocal();
      try { await removeLocal.remove(this.key + ':' + record.id); }
      catch (_) { /* Orphaned terminal rows are safe to clean on a later maintenance pass. */ }
    }
  }
  blocked(): MutationRecord[] { return this.records.filter((item: MutationRecord) => item.state === 'pending' || item.state === 'unknown'); }
  record(id: string): MutationRecord | undefined { return this.records.find((item: MutationRecord) => item.id === id); }
  observeChanged(receive: () => void): () => void {
    if (this.scopeRetired) return (): void => {};
    this.journal.changeObservers.add(receive);
    return (): void => { this.journal.changeObservers.delete(receive); };
  }
  private notifyChanged(): void {
    if (this.scopeRetired) return;
    Array.from(this.journal.changeObservers).forEach((receive: () => void): void => {
      try { receive(); }
      catch (err) { console.warn('mutation:change_observer_failed', err instanceof Error ? err.message : 'error'); }
    });
  }
  // A manager-scoped operation with no other query parameters. Go ClientOpTarget
  // stores the path and the encoded query separately, including the original manager.
  ownsReceipt(id: string, path: string, receipt: Record<string, Object>): boolean {
    const target = Wire.object(receipt, 'target');
    const encodedManager = encodeURIComponent(this.scopeManager)
      .replace(/%20/g, '+')
      .replace(/[!'()*]/g, (ch: string): string => '%' + ch.charCodeAt(0).toString(16).toUpperCase());
    const query = this.scopeManager ? 'manager=' + encodedManager : '';
    return !this.scopeRetired && !!id && Wire.text(receipt, 'id') === id.toLowerCase() && Wire.text(target, 'path') === path &&
      Wire.text(target, 'query') === query;
  }
  // A listener owns one admitted attempt, even when two windows share its journal.
  // Reusing an ID after a definite failure must never move the subscription to the retry.
  observeTerminal(record: MutationRecord, receive: (record: MutationRecord) => void): () => void {
    const observers = this.journal.terminalObservers;
    if (this.scopeRetired || this.record(record.id) !== record) return (): void => {};
    if (record.state !== 'pending' && record.state !== 'unknown') {
      receive(record);
      return (): void => {};
    }
    const listeners = observers.get(record) || new Set<(row: MutationRecord) => void>();
    listeners.add(receive);
    observers.set(record, listeners);
    return (): void => {
      listeners.delete(receive);
      if (!listeners.size) observers.delete(record);
    };
  }
  private notifyTerminal(record: MutationRecord): void {
    if (this.scopeRetired || record.state === 'pending' || record.state === 'unknown') return;
    const listeners = this.journal.terminalObservers.get(record);
    if (!listeners) return;
    this.journal.terminalObservers.delete(record);
    Array.from(listeners).forEach((receive: (row: MutationRecord) => void): void => {
      try { receive(record); }
      catch (err) { console.warn('mutation:observer_failed', err instanceof Error ? err.message : 'error'); }
    });
  }
  async begin(path: string, method: string, payload: string, id: string = '', manager: string = ''): Promise<MutationRecord> {
    await this.load();
    const record = await this.transaction(() => this.admit(path, method, payload, id, manager));
    this.notifyChanged();
    return record;
  }
  private async admit(path: string, method: string, payload: string, id: string, manager: string): Promise<MutationRecord> {
    const canonicalPath = canonicalMutationPath(path, method, this.scopeManager);
    // Compare cross-domain intent keys so an old /todos journal record and a new /tasks or
    // personal-module write to the same ledger item do not both admit (#34745 H1).
    const intent = mutationIntentKey(path, method, this.scopeManager);
    if (this.blocked().length >= 128 || this.blocked().some((item: MutationRecord) =>
      (item.path === canonicalPath && item.method === method) ||
      mutationIntentKey(item.path, item.method, this.scopeManager) === intent))
      throw new HttpFailure(0, 'pending_action', true);
    const record = new MutationRecord(); record.id = id || util.generateRandomUUID(); record.path = canonicalPath; record.method = method; record.manager = manager;
    const previous = this.record(record.id);
    if (previous) {
      // A stable client message ID can be retried only after a definite failure
      // for this same owner and operation. Give the new attempt its own handle.
      if (previous.state !== 'failed' || !this.sameOperation(previous, record)) {
        throw new HttpFailure(0, 'pending_action', true);
      }
      this.records = this.records.filter((item: MutationRecord) => item !== previous);
    }
    // This journal never replays a body. Draft stores own user content; photo Base64 cannot fit a readable RDB row.
    record.payload = '';
    record.createdAt = new Date().toISOString(); this.records.push(record);
    try { await this.persist(record); await this.saveIndex(); return record; }
    catch (_) {
      // Admission failed locally, before the caller could dispatch any network request.
      record.state = 'failed'; record.payload = '';
      try { await this.persist(record); await this.saveIndex(); } catch (_) {}
      throw new HttpFailure(0, 'storage_unavailable', false);
    }
  }
  async finish(record: MutationRecord, state: string, admit?: () => boolean): Promise<void> {
    try {
      await this.transaction(async () => {
        if (!admit || admit()) await this.settle(record, state);
      });
    } finally {
      this.notifyChanged();
    }
    this.notifyTerminal(record);
  }
  private async settle(record: MutationRecord, state: string): Promise<void> {
    if (record.state === 'done' || this.record(record.id) !== record) return;
    if (state === 'checked' && (record.state !== 'unknown' || record.requiresReceipt)) return;
    const updated = this.decode(Wire.record(JSON.parse(JSON.stringify(record)) as Object)); updated.state = state; updated.confirmedPending = state === 'pending';
    updated.requiresReceipt = state === 'pending';
    if (!['pending', 'unknown'].includes(state)) updated.payload = '';
    if (state === 'done') { record.state = 'done'; record.confirmedPending = false; record.requiresReceipt = true; record.payload = ''; }
    try {
      await this.persist(updated);
      record.state = updated.state; record.confirmedPending = updated.confirmedPending; record.requiresReceipt = updated.requiresReceipt; record.payload = updated.payload;
      // The existing index already references this durable row. Index pruning may be retried later.
      try { await this.saveIndex(); } catch (_) {}
    } catch (_) {
      if (state === 'done') {
        // Delivery is already proved. Keep that fact even if its first canonical write failed.
        record.state = 'done'; record.confirmedPending = false; record.requiresReceipt = true; record.payload = '';
        try { await this.persist(record); } catch (_) {}
        return;
      }
      // Preserve the original operation as a blocker when completion cannot be durably recorded.
      const pending = state === 'pending' || record.confirmedPending;
      record.state = pending ? 'pending' : 'unknown'; record.confirmedPending = pending;
      if (pending) record.requiresReceipt = true;
      try { await this.persist(record); } catch (_) {}
      throw new HttpFailure(0, 'receipt_storage_failed', true);
    }
  }
  /** Record the local review without erasing its request, its saved form, or any terminal history. */
  async acknowledgeRemovedRename(record:MutationRecord, viewScope:string, oldFormKey:string, snapshot:string, currentFormKey:string,
    admit:()=>boolean):Promise<boolean> {
    const acknowledged = await this.transaction(async ():Promise<boolean>=>{
      const prefix='view:'+viewScope+':worktree-request:';
      const allowed=():boolean=>this.record(record.id)===record && record.state==='unknown' && record.method==='POST' &&
        record.path.endsWith('/worktree/rename') && record.confirmedPending===false && record.requiresReceipt===false &&
        this.blocked().filter((other:MutationRecord)=>other.method===record.method && other.path===record.path).length===1 && admit();
      const form=Wire.parse(snapshot);
      if(!allowed() || oldFormKey===currentFormKey || !currentFormKey.startsWith(prefix) ||
        oldFormKey!==prefix+Wire.text(form,'target') || Wire.text(form,'id')!==record.id ||
        Wire.text(form,'action')!=='rename' || Wire.text(form,'path')!==record.path) return false;
      const readLocal=this.activeLocal();
      const key=this.key+':'+record.id,index=await readLocal.get(this.key),raw=await readLocal.get(key);
      const ids=Wire.strings(Wire.parse(index),'ids'), data=Wire.parse(raw), saved=this.decode(data);
      if(!allowed() || ids.filter((id:string)=>id===record.id).length!==1 || JSON.stringify(ids)!==JSON.stringify(this.records.map((r:MutationRecord)=>r.id)) ||
        saved.id!==record.id || saved.path!==record.path || saved.method!==record.method || saved.createdAt!==record.createdAt ||
        saved.payload!==record.payload || saved.state!=='unknown' || saved.confirmedPending || saved.requiresReceipt) return false;
      const target=JSON.parse(Wire.text(form,'target')) as Object;
      if(!Array.isArray(target) || target.length!==8 || target[0]!==viewScope || target[7]!=='rename')return false;
      const routePrefix=prefix+JSON.stringify((target as string[]).slice(0,5)).slice(0,-1)+',';
      const unique:UniqueLocalKey={prefix:routePrefix,suffix:',"rename"]',valueContains:record.id,key:oldFormKey};
      data['state']='checked';
      const ordered=this.records.filter((r:MutationRecord)=>r!==record).concat([record]);
      const values=new Map<string,string>();
      values.set(key,JSON.stringify(data));
      values.set(this.key,JSON.stringify(Wire.payload(['ids'],[ordered.map((r:MutationRecord)=>r.id)])));
      const expected=new Map<string,string>();expected.set(key,raw);expected.set(this.key,index);
      expected.set(oldFormKey,snapshot);expected.set(currentFormKey,'');
      const writeLocal=this.activeLocal();
      await writeLocal.updateRecords(key,writeLocal.revision(key),values,[],allowed,expected,unique);
      record.state='checked';this.records=ordered;return true;
    });
    if (acknowledged) {
      this.notifyChanged();
      this.notifyTerminal(record);
    }
    return acknowledged;
  }
  async acknowledge(id: string, admit?: () => boolean): Promise<void> {
    const record = this.record(id);
    if (!record || record.state !== 'unknown' || record.requiresReceipt || record.confirmedPending) return;
    try {
      await this.transaction(async () => {
        const allowed = (): boolean => this.record(id) === record && record.state === 'unknown' &&
          !record.requiresReceipt && !record.confirmedPending && (!admit || admit());
        if (!allowed()) return;
        if (admit && this.records[this.records.length-1] !== record) {
          // Persist the review order while it is still unknown. Restoring a checked row
          // can then finish an interrupted view cleanup even with a full terminal history.
          await this.saveIndex(record);
          if (!allowed()) return;
        }
        await this.settle(record, 'checked');
      });
    } finally {
      this.notifyChanged();
    }
    this.notifyTerminal(record);
  }
}
