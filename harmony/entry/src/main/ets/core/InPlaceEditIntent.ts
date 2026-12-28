// A replacement outlives its inline editor. The normal composer draft, including
// its attachments, belongs to a different transaction and must never be modified.
// 'editing' has no admitted operation. 'draft' is a definitively rejected rewind.
export type EditPhase = 'editing' | 'draft' | 'rewinding' | 'ready' | 'sending';

export interface EditIntent {
  phase: EditPhase;
  readonly target: string;
  readonly itemId: string;
  readonly rewindId: string;
  readonly messageId: string;
  readonly prefix: string;
  readonly text: string;
  readonly original?: string;
  readonly review?: boolean;
  readonly version?: string;
  readonly turnsAfter?: number;
  readonly hiddenAfter?: number;
  readonly images: boolean;
  readonly terminal: boolean;
  groupId: string;
  branchId?: string;
  readonly precedingItemId?: string;
  history: string;
  clearDraft: string;
}

interface DraftWrite {
  value: EditIntent;
  done: Promise<void>;
}

interface EditLease {
  readonly storageOwner?: Object;
  readonly epoch?: number;
  readonly storageKey?: string;
  valid: () => boolean;
  read: () => Promise<string>;
  compareAndWrite: (expected: string, value: string) => Promise<void>;
  clearIfUnchanged: (expected: string) => Promise<void>;
}

interface FailedDraft {
  readonly epoch: number;
  readonly expected: string;
  readonly draft: EditIntent;
}

// Preserve local ordering across controllers. The storage transaction checks
// the previous value across processes and rejects a lease retired by Forget.
export class InPlaceEditJournal {
  private static readonly tails = new Map<string, Promise<void>>();
  private static readonly failureStores = new WeakMap<Object, Map<string, FailedDraft>>();
  private readonly failures: Map<string, FailedDraft>;
  private readonly key: string;
  private failed?: FailedDraft;
  private readonly lease: EditLease;
  private readonly target: string;
  private saved: string = '';
  private waiting?: DraftWrite;

  constructor(lease: EditLease, target: string) {
    this.lease = lease;
    this.target = target;
    this.key = lease.storageKey || target;
    const owner = lease.storageOwner || lease;
    this.failures = InPlaceEditJournal.failureStores.get(owner) || new Map<string, FailedDraft>();
    InPlaceEditJournal.failureStores.set(owner, this.failures);
  }

  private async serialize(action: () => Promise<void>): Promise<void> {
    const key = this.key;
    const last = InPlaceEditJournal.tails.get(key) || Promise.resolve();
    const run = last.then(action, action);
    InPlaceEditJournal.tails.set(key, run);
    try {
      await run;
    } finally {
      if (InPlaceEditJournal.tails.get(key) === run) InPlaceEditJournal.tails.delete(key);
    }
  }

  // Each caller gets an independent snapshot. A failed checkpoint write must
  // not advance the in-memory phase or make a possibly delivered send retryable.
  current(): EditIntent | undefined {
    if (!this.saved) return undefined;
    const item = JSON.parse(this.saved) as EditIntent;
    if (!item || item.target !== this.target || !['editing', 'draft', 'rewinding', 'ready', 'sending'].includes(item.phase) ||
      typeof item.prefix !== 'string' || typeof item.groupId !== 'string' || typeof item.history !== 'string' ||
      (item.branchId !== undefined && typeof item.branchId !== 'string') ||
      (item.precedingItemId !== undefined && typeof item.precedingItemId !== 'string') ||
      typeof item.clearDraft !== 'string' || typeof item.images !== 'boolean' || typeof item.terminal !== 'boolean' ||
      typeof item.text !== 'string' || typeof item.itemId !== 'string' || !item.itemId ||
      typeof item.messageId !== 'string' || typeof item.rewindId !== 'string' ||
      (item.phase === 'editing' ? (typeof item.original !== 'string' || typeof item.version !== 'string' ||
        !item.version || typeof item.review !== 'boolean' || !!item.messageId || !!item.rewindId) :
        (!item.text.trim() || !item.messageId || !item.rewindId))) {
      throw new Error('invalid_edit');
    }
    return item;
  }

  async load(): Promise<EditIntent | undefined> {
    await this.serialize(async () => {
      this.saved = await this.lease.read();
      if (!this.lease.valid()) throw new Error('request_updated');
      this.failed = this.failures.get(this.key);
      const failed = this.failed;
      if (!failed) return;
      // Re-pair and an intervening successful write both supersede a local retry.
      if (failed.epoch !== (this.lease.epoch ?? 0) || failed.expected !== this.saved) {
        this.discardFailure();
        return;
      }
      try {
        await this.commit(failed.draft);
      } catch (error) {
        if (!this.failed || !this.lease.valid() || (error as Error).message === 'request_updated') throw error as Error;
      }
    });
    return this.failed?.draft ?? this.current();
  }

  hasUnsavedDraft(): boolean { return this.failed !== undefined; }

  private discardFailure(): void {
    if (this.failed && this.failures.get(this.key) === this.failed) this.failures.delete(this.key);
    this.failed = undefined;
  }

  private canAdvance(next: EditIntent): boolean {
    const previous = this.current();
    if (!previous || previous.phase === 'draft' || previous.phase === 'editing') {
      return (!previous || previous.itemId === next.itemId) && (next.phase === 'editing' || next.phase === 'rewinding');
    }
    if (next.rewindId !== previous.rewindId || next.messageId !== previous.messageId ||
      next.itemId !== previous.itemId || next.text !== previous.text || next.prefix !== previous.prefix) return false;
    if (previous.phase === 'rewinding') return next.phase === 'draft' || next.phase === 'ready';
    return previous.phase === 'ready' ? next.phase === 'sending' : next.phase === 'ready';
  }

  private async commit(next: EditIntent, admit?: () => boolean): Promise<void> {
    if (next.target !== this.target || !this.lease.valid() || this.failures.get(this.key) !== this.failed ||
      !this.canAdvance(next)) throw new Error('request_updated');
    const raw = JSON.stringify(next);
    try {
      await this.lease.compareAndWrite(this.saved, raw);
    } catch (error) {
      if (admit && !admit()) throw new Error('request_updated');
      // An uncommitted local draft may survive a transient disk failure in this
      // process. Never shadow a conflicting writer or a network operation.
      if (next.phase === 'editing' && this.lease.valid() && (error as Error).message !== 'request_updated') {
        this.failed = {epoch: this.lease.epoch ?? 0, expected: this.saved, draft: next};
        this.failures.set(this.key, this.failed);
      }
      throw error as Error;
    }
    this.saved = raw;
    this.discardFailure();
  }

  // Queue the write immediately so a new controller's load cannot overtake it.
  // Only the last keystroke waiting behind an in-flight write needs a checkpoint.
  checkpoint(next: EditIntent): Promise<void> {
    if (next.phase !== 'editing') return Promise.reject(new Error('request_updated'));
    if (this.waiting) {
      this.waiting.value = next;
      return this.waiting.done;
    }
    const slot: DraftWrite = { value: next, done: Promise.resolve() };
    this.waiting = slot;
    slot.done = this.serialize(async () => {
      if (this.waiting === slot) this.waiting = undefined;
      await this.commit(slot.value);
    });
    return slot.done;
  }

  async save(next: EditIntent, admit?: () => boolean): Promise<void> {
    this.waiting = undefined;
    await this.serialize(async () => {
      if (admit && !admit()) throw new Error('request_updated');
      const previous = this.failed ? JSON.stringify(this.failed.draft) : this.saved;
      await this.commit(next, admit);
      // A disconnected editor never submitted this rewind. The next reader is
      // queued behind us, so restore the exact prior draft before it can load.
      if (admit && !admit()) {
        if (previous) {
          await this.lease.compareAndWrite(this.saved, previous);
          this.saved = previous;
        } else if (next.phase === 'editing') {
          await this.lease.clearIfUnchanged(this.saved);
          this.saved = '';
        } else {
          next.phase = 'draft';
          await this.commit(next);
        }
        throw new Error('request_updated');
      }
    });
  }

  async clear(): Promise<void> {
    this.waiting = undefined;
    await this.serialize(async () => {
      if (!this.lease.valid() || this.failures.get(this.key) !== this.failed) throw new Error('request_updated');
      const expected = this.saved;
      if (expected) await this.lease.clearIfUnchanged(expected);
      this.discardFailure();
      this.saved = '';
    });
  }
}
