import type { MeetingJoinView } from '../core/MeetingsBooking';
import type { ClientModel, ClientViewLease } from './ClientModel';

export interface MeetingWaitHandle {
  readonly provider: string;
  readonly joinId: string;
}

export interface MeetingWaitSnapshot {
  readonly handle: MeetingWaitHandle | null;
  readonly revision: number;
}

export interface MeetingJoinSubmission {
  readonly join: MeetingJoinView | null;
  readonly blocked: boolean;
  readonly storageFailed: boolean;
}

interface UnsavedWait {
  readonly raw: string;
  attempted: boolean;
}

function encode(handle: MeetingWaitHandle): string {
  return JSON.stringify([handle.provider, handle.joinId]);
}

function decode(raw: string): MeetingWaitHandle | null {
  if (!raw) return null;
  const decoded = JSON.parse(raw) as Object;
  if (!Array.isArray(decoded)) throw new Error('invalid_meeting_wait');
  const fields = decoded as Object[];
  if (fields.length !== 2 || typeof fields[0] !== 'string' || typeof fields[1] !== 'string') {
    throw new Error('invalid_meeting_wait');
  }
  const handle: MeetingWaitHandle = { provider: fields[0] as string, joinId: fields[1] as string };
  if (!handle.provider.trim() || !handle.joinId.trim() || encode(handle) !== raw) throw new Error('invalid_meeting_wait');
  return handle;
}

// Only a server-issued lookup handle survives page destruction. The scoped lease fences
// forget/re-pair. Neither the invitation, passcode, label nor server message is stored.
export class MeetingWaitStore {
  private static queues: WeakMap<Object, Map<string, Promise<void>>> = new WeakMap();
  // Do not retain a page, credentials or the submitted invitation after an I/O
  // error. Peers using this database can still verify the same scoped handle.
  private static unsaved: WeakMap<Object, Map<string, UnsavedWait>> = new WeakMap();
  // Last durable handle known in this process for (owner, key), so a read outage
  // cannot stage a competing handle in `unsaved` while another wait owns disk.
  private static durable: WeakMap<Object, Map<string, string>> = new WeakMap();
  // Shared per-storageOwner slot revision bumped on settle/submit/checkpoint so
  // delayed reconciliation reads cannot resurrect a cancelled or superseded wait.
  private static revisions: WeakMap<Object, Map<string, number>> = new WeakMap();
  private readonly lease: ClientViewLease;
  private readonly owner: Object;
  private readonly key: string;
  private readonly identified: boolean;
  private readonly pairingValid: () => boolean;

  static capture(model: ClientModel): MeetingWaitStore | undefined {
    if (!model.profile?.id || typeof model.captureView !== 'function') return undefined;
    // The dial's non-secret AssetStore generation survives restart and rotates on
    // re-pair. A process counter can fence callbacks but cannot name a persisted wait.
    const generation = model.pairingStorageGeneration?.() ?? (model.pairingRevision() === 0 ? 'legacy' : '');
    const hub = model.profile.hubId || '';
    const profileId = model.profile.id;
    const capturedPairing = model.pairingRevision(profileId);
    const pairingValid = (): boolean => model.pairingRevision(profileId) === capturedPairing;
    // Unversioned credentials predate generation-aware pairing. Keep their original
    // slot, but never adopt a counter-only record into a different credential.
    const key = generation === 'legacy' ? 'meetings.waiting.v1:' + JSON.stringify([hub, 0]) :
      'meetings.waiting.v2:' + JSON.stringify([hub, generation]);
    const lease = model.captureView(key);
    return new MeetingWaitStore(lease, lease.storageOwner || model, lease.storageKey || model.scope() + ':' + key, !!generation, pairingValid);
  }

  static revisionFor(model: ClientModel, existing?: MeetingWaitStore): number | undefined {
    const store = existing || MeetingWaitStore.capture(model);
    return store ? store.receiptRevision() : undefined;
  }

  private constructor(lease: ClientViewLease, owner: Object, key: string, identified: boolean, pairingValid: () => boolean) {
    this.lease = lease;
    this.owner = owner;
    this.key = JSON.stringify([key, lease.epoch]);
    this.identified = identified;
    this.pairingValid = pairingValid;
  }

  private isLeaseCurrent(): boolean {
    return this.lease.valid() && this.pairingValid();
  }

  receiptRevision(): number {
    return MeetingWaitStore.revisions.get(this.owner)?.get(this.key) || 0;
  }

  private bumpRevision(): void {
    let map = MeetingWaitStore.revisions.get(this.owner);
    if (!map) {
      map = new Map<string, number>();
      MeetingWaitStore.revisions.set(this.owner, map);
    }
    map.set(this.key, (map.get(this.key) || 0) + 1);
  }

  private knownDurable(): string {
    return MeetingWaitStore.durable.get(this.owner)?.get(this.key) || '';
  }

  private setDurable(raw: string): void {
    let map = MeetingWaitStore.durable.get(this.owner);
    if (!map) {
      map = new Map<string, string>();
      MeetingWaitStore.durable.set(this.owner, map);
    }
    map.set(this.key, raw);
  }

  private clearDurable(expected?: string): boolean {
    const map = MeetingWaitStore.durable.get(this.owner);
    if (!map || !map.has(this.key)) return false;
    if (expected !== undefined && map.get(this.key) !== expected) return false;
    map.delete(this.key);
    if (!map.size) MeetingWaitStore.durable.delete(this.owner);
    return true;
  }

  // A remount racing a previously admitted POST must wait for its receipt, even
  // if the old UI has already gone. Completed operations retain no page or lease.
  private async ordered<T>(action: () => Promise<T>): Promise<T> {
    if (!this.identified) throw new Error('request_updated');
    let queues = MeetingWaitStore.queues.get(this.owner);
    if (!queues) {
      queues = new Map<string, Promise<void>>();
      MeetingWaitStore.queues.set(this.owner, queues);
    }
    const previous = queues.get(this.key) || Promise.resolve();
    const work = previous.then(action);
    const tail = work.then((): void => {}, (): void => {});
    queues.set(this.key, tail);
    try {
      return await work;
    } finally {
      if (queues.get(this.key) === tail) queues.delete(this.key);
      if (!queues.size) MeetingWaitStore.queues.delete(this.owner);
    }
  }

  private pending(): UnsavedWait | undefined {
    return MeetingWaitStore.unsaved.get(this.owner)?.get(this.key);
  }

  private stageUnsaved(raw: string): void {
    let entries = MeetingWaitStore.unsaved.get(this.owner);
    if (!entries) {
      entries = new Map<string, UnsavedWait>();
      MeetingWaitStore.unsaved.set(this.owner, entries);
    }
    const existing = entries.get(this.key);
    if (existing && existing.raw === raw) return;
    entries.set(this.key, { raw: raw, attempted: false });
  }

  private discard(raw: string): boolean {
    const entries = MeetingWaitStore.unsaved.get(this.owner);
    if (!entries || entries.get(this.key)?.raw !== raw) return false;
    entries.delete(this.key);
    if (!entries.size) MeetingWaitStore.unsaved.delete(this.owner);
    return true;
  }

  needsRepair(handle: MeetingWaitHandle): boolean {
    return this.pending()?.raw === encode(handle);
  }

  readSnapshot(): Promise<MeetingWaitSnapshot> {
    return this.ordered(async (): Promise<MeetingWaitSnapshot> => {
      const startRev = this.receiptRevision();
      const raw = await this.lease.read();
      const pending = this.pending();
      try {
        const saved = decode(raw || pending?.raw || '');
        if (this.receiptRevision() === startRev) {
          if (raw) {
            this.setDurable(raw);
            if (pending) this.discard(pending.raw);
          } else if (!pending) {
            this.clearDurable();
          }
        }
        return { handle: saved, revision: startRev };
      } catch (error) {
        // Do not send a lookup for a broken local value. Surface the failure
        // once and let an explicit refresh read a clean or newer checkpoint.
        this.clearDurable(raw);
        await this.lease.clearIfUnchanged(raw, (): boolean => this.isLeaseCurrent());
        throw error as Error;
      }
    });
  }

  read(): Promise<MeetingWaitHandle | null> {
    return this.readSnapshot().then((snapshot: MeetingWaitSnapshot): MeetingWaitHandle | null => snapshot.handle);
  }

  private async keep(raw: string, guard?: () => boolean): Promise<void> {
    if (guard && !guard()) throw new Error('scope_retired');
    if (this.lease.compareAndWrite) await this.lease.compareAndWrite('', raw, guard);
    else await this.lease.write(raw);
  }

  private async checkpoint(raw: string, guard?: () => boolean): Promise<void> {
    try {
      await this.keep(raw, guard);
      this.setDurable(raw);
      this.discard(raw);
    } catch (error) {
      const msg = (error as Error).message;
      if (this.isLeaseCurrent() && (!guard || guard()) && msg !== 'request_updated' && msg !== 'scope_retired') {
        this.stageUnsaved(raw);
      }
      throw error as Error;
    }
  }

  // Only a matching status GET can repair an accepted join. A timer gets one
  // extra write per lost receipt. A deliberate refresh may retry after recovery.
  repair(handle: MeetingWaitHandle, explicit: boolean, current: () => boolean): Promise<'saved' | 'pending' | 'replaced'> {
    const raw = encode(handle), startRev = this.receiptRevision();
    return this.ordered(async (): Promise<'saved' | 'pending' | 'replaced'> => {
      if (!current() || !this.isLeaseCurrent() || this.receiptRevision() !== startRev) return 'replaced';
      const entry = this.pending();
      if (entry && entry.raw === raw && !explicit && entry.attempted) return 'pending';
      const saved = await this.lease.read();
      if (!current() || !this.isLeaseCurrent() || this.receiptRevision() !== startRev) return 'replaced';
      if (saved) {
        this.setDurable(saved);
        this.discard(raw);
        return saved === raw ? 'saved' : 'replaced';
      }
      this.clearDurable();
      if (!entry || entry !== this.pending() || entry.raw !== raw) return 'replaced';
      if (!explicit && entry.attempted) return 'pending';
      entry.attempted = true;
      const commitGuard = (): boolean => current() && this.isLeaseCurrent() &&
        this.receiptRevision() === startRev && this.pending() === entry && entry.raw === raw;
      try {
        await this.keep(raw, commitGuard);
      } catch (error) {
        const msg = (error as Error).message;
        if (msg === 'scope_retired' || !current() || !this.isLeaseCurrent() ||
          this.receiptRevision() !== startRev || this.pending() !== entry) {
          return 'replaced';
        }
        if (msg === 'request_updated') {
          this.discard(raw);
          let actual = '';
          try { actual = await this.lease.read(); } catch (_) { actual = ''; }
          if (!current() || !this.isLeaseCurrent()) return 'replaced';
          if (actual) this.setDurable(actual);
          return actual === raw ? 'saved' : 'replaced';
        }
        throw error as Error;
      }
      this.setDurable(raw);
      this.discard(raw);
      return 'saved';
    });
  }

  remember(handle: MeetingWaitHandle, expectedRevision?: number, guard?: () => boolean): Promise<void> {
    const raw = encode(handle);
    if (expectedRevision !== undefined && this.receiptRevision() !== expectedRevision) {
      return Promise.reject(new Error('request_updated'));
    }
    const commitGuard = (): boolean => this.isLeaseCurrent() &&
      (expectedRevision === undefined || this.receiptRevision() === expectedRevision) &&
      (!guard || guard());
    return this.ordered(async (): Promise<void> => {
      if (!commitGuard()) throw new Error('request_updated');
      const existing = this.pending();
      if (existing && existing.raw !== raw) throw new Error('request_updated');
      const known = this.knownDurable();
      if (known && known !== raw) throw new Error('request_updated');
      let saved = '';
      try {
        saved = await this.lease.read();
      } catch (error) {
        const msg = (error as Error).message;
        if (commitGuard() && msg !== 'request_updated' && msg !== 'scope_retired' && !this.pending() && !this.knownDurable()) {
          this.stageUnsaved(raw);
        }
        throw error as Error;
      }
      if (!commitGuard()) throw new Error('request_updated');
      if (saved === raw) { this.setDurable(raw); this.discard(raw); return; }
      if (saved) { this.setDurable(saved); throw new Error('request_updated'); }
      this.clearDurable();
      const currentPending = this.pending();
      if (currentPending && currentPending.raw !== raw) throw new Error('request_updated');
      await this.checkpoint(raw, commitGuard);
    });
  }

  submit(post: () => Promise<MeetingJoinView | null>): Promise<MeetingJoinSubmission> {
    if (!this.identified || !this.isLeaseCurrent() || MeetingWaitStore.queues.get(this.owner)?.has(this.key)) {
      const blocked: MeetingJoinSubmission = { join: null, blocked: true, storageFailed: !this.identified };
      return Promise.resolve(blocked);
    }
    return this.ordered(async (): Promise<MeetingJoinSubmission> => {
      if (!this.isLeaseCurrent()) return { join: null, blocked: true, storageFailed: false };
      try {
        if (this.pending()) return { join: null, blocked: true, storageFailed: false };
        const saved = await this.lease.read();
        if (saved) { this.setDurable(saved); return { join: null, blocked: true, storageFailed: false }; }
        this.clearDurable();
      } catch (_) {
        return { join: null, blocked: true, storageFailed: true };
      }
      if (!this.isLeaseCurrent()) return { join: null, blocked: true, storageFailed: false };
      const join = await post();
      if (join?.state === 'waiting' && this.isLeaseCurrent()) {
        this.bumpRevision();
        try {
          await this.checkpoint(encode({ provider: join.provider, joinId: join.joinId }), (): boolean => this.isLeaseCurrent());
        } catch (error) {
          const msg = (error as Error).message;
          if (msg === 'scope_retired' || !this.isLeaseCurrent()) {
            return { join: join, blocked: false, storageFailed: false };
          }
          // A storage error must not turn an accepted join into a failed POST.
          return { join: join, blocked: false, storageFailed: true };
        }
      }
      return { join: join, blocked: false, storageFailed: false };
    });
  }

  settle(handle: MeetingWaitHandle): Promise<void> {
    const raw = encode(handle);
    // Only bump the shared slot revision when this settle actually removes a
    // live unsaved/durable/stored wait; a redundant settle for an already-gone
    // handle must be a strict no-op so it cannot abort a newer wait's commit.
    let bumped = this.discard(raw);
    if (this.clearDurable(raw)) bumped = true;
    if (bumped) this.bumpRevision();
    return this.ordered(async (): Promise<void> => {
      if (!this.isLeaseCurrent()) return;
      let clearedCache = this.discard(raw);
      if (this.clearDurable(raw)) clearedCache = true;
      if (clearedCache && !bumped) {
        this.bumpRevision();
        bumped = true;
      }
      if (bumped) {
        await this.lease.clearIfUnchanged(raw, (): boolean => this.isLeaseCurrent());
        return;
      }
      let onDisk = '';
      let readFailed = false;
      try {
        onDisk = await this.lease.read();
      } catch (_) {
        readFailed = true;
      }
      if (readFailed) {
        await this.lease.clearIfUnchanged(raw, (): boolean => this.isLeaseCurrent());
        if (!bumped && !this.pending() && !this.knownDurable()) this.bumpRevision();
        return;
      }
      if (onDisk === raw) {
        await this.lease.clearIfUnchanged(raw, (): boolean => this.isLeaseCurrent());
        if (!bumped) this.bumpRevision();
      } else if (onDisk) {
        this.setDurable(onDisk);
      }
    });
  }
}
