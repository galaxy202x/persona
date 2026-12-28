/**
 * Opt-in per-chat offline follow-up queue persisted cleanly per `(scope, targetKey)`.
 *
 * Fail-closed safety guarantees (aligned with `Domain.ts` `mayAutomaticallyRetryOperation`
 * and `MutationStore.ts`):
 * - Only explicitly staged offline text follow-ups enter this queue (`!connected`).
 * - Once an item begins dispatch (`sending` / `dispatchedBefore`), any crash, reload,
 *   or `'unknown'` HTTP outcome transitions it to `paused` with `receiptState = 'unknown'`
 *   and `autoSendOnReconnect = false`.
 * - Items with `receiptState === 'unknown'` or `dispatchedBefore === true` are NEVER
 *   automatically retried on reconnect or re-sent blindly.
 */

import { mayAutomaticallyRetryOperation } from './Domain.ts';
import type { OperationReceiptState } from './Domain.ts';
import { isHubStateKey } from './StorageOwnership.ts';

export const OFFLINE_OUTBOX_MAX_ITEMS_PER_CHAT = 20;
export const OFFLINE_OUTBOX_MAX_TEXT_BYTES = 100_000;
export const OFFLINE_OUTBOX_STALE_MS = 7 * 24 * 60 * 60 * 1000;

export type OfflineOutboxStatus = 'pending' | 'sending' | 'paused' | 'failed';

export interface OfflineOutboxItem {
  readonly id: string;
  // A manual retry keeps the queue identity but must use a fresh Hub operation.
  readonly dispatchId?: string;
  readonly scope: string;
  readonly targetKey: string;
  readonly text: string;
  readonly status: OfflineOutboxStatus;
  readonly autoSendOnReconnect: boolean;
  readonly receiptState: OperationReceiptState | '';
  readonly dispatchedBefore: boolean;
  readonly createdAt: number;
  readonly updatedAt: number;
  readonly lastError?: string;
}

export interface OfflineOutboxChatState {
  readonly items: OfflineOutboxItem[];
  readonly optIn: boolean;
}

export interface OfflineOutboxStorage {
  storageOwner?(): Object;
  storageSession?(): Object | undefined;
  get(key: string): Promise<string>;
  put(key: string, value: string, expectedEpoch?: number): Promise<void>;
  remove(key: string, expectedEpoch?: number): Promise<void>;
  updateRecords?(mainKey: string, epoch: number, values: Map<string, string>, deletions: string[],
    current: () => boolean, expected?: Map<string, string>): Promise<void>;
  revision?(key: string): number;
  accepts?(key: string, revision: number): boolean;
}

export type OfflineOutboxDispatchOutcome = 'sent' | 'failed_pre_dispatch' | 'failed_unknown';

export function offlineOutboxIndexKey(scope: string): string {
  return 'outbox:' + scope + ':offline-targets';
}

export function offlineOutboxChatKey(scope: string, targetKey: string): string {
  return 'outbox:' + scope + ':offline-items:' + encodeURIComponent(targetKey);
}

function utf8ByteCount(value: string): number {
  let bytes = 0;
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code < 0x80) {
      bytes += 1;
    } else if (code < 0x800) {
      bytes += 2;
    } else if (code >= 0xd800 && code <= 0xdbff && i + 1 < value.length) {
      const next = value.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        bytes += 4;
        i++;
      } else {
        bytes += 3;
      }
    } else {
      bytes += 3;
    }
  }
  return bytes;
}

export function isOfflineOutboxStale(item: OfflineOutboxItem, nowMs: number = Date.now(), maxAgeMs: number = OFFLINE_OUTBOX_STALE_MS): boolean {
  if (item.receiptState === 'unknown' || (item.status !== 'pending' && item.status !== 'failed')) return false;
  if (!Number.isFinite(item.updatedAt) || item.updatedAt <= 0) return false;
  return nowMs - item.updatedAt > maxAgeMs;
}

export function canAutoSendOfflineItem(
  item: OfflineOutboxItem,
  externalReceiptState?: OperationReceiptState
): boolean {
  if (!item || !item.text || !item.text.trim()) return false;
  if (item.status !== 'pending') return false;
  if (!item.autoSendOnReconnect) return false;
  if (item.dispatchedBefore) return false;
  if (item.receiptState === 'unknown' || externalReceiptState === 'unknown') {
    return mayAutomaticallyRetryOperation('unknown');
  }
  if ((item.receiptState === 'pending' || externalReceiptState === 'pending') && mayAutomaticallyRetryOperation('pending') === false) {
    return false;
  }
  return true;
}

export function canManualSendOfflineItem(
  item: OfflineOutboxItem,
  connected: boolean,
  externalReceiptState?: OperationReceiptState
): boolean {
  if (!connected || !item || !item.text || !item.text.trim()) return false;
  if (item.status === 'sending' || item.status === 'paused') return false;
  if (item.dispatchedBefore) return false;
  if (item.receiptState === 'unknown' || externalReceiptState === 'unknown') return false;
  return true;
}

export function normalizeLoadedOfflineItem(
  raw: Record<string, Object>,
  scope: string,
  targetKey: string,
  allowInFlightSending: boolean = false
): OfflineOutboxItem | null {
  const id = typeof raw['id'] === 'string' ? (raw['id'] as string).trim() : '';
  const text = typeof raw['text'] === 'string' ? (raw['text'] as string) : '';
  if (!id || !text.trim()) return null;

  const rawStatus = typeof raw['status'] === 'string' ? (raw['status'] as string) : 'pending';
  let status: OfflineOutboxStatus =
    rawStatus === 'pending' || rawStatus === 'sending' || rawStatus === 'paused' || rawStatus === 'failed'
      ? rawStatus
      : 'paused';

  const rawReceipt = typeof raw['receiptState'] === 'string' ? (raw['receiptState'] as string) : '';
  let receiptState: OperationReceiptState | '' =
    rawReceipt === 'pending' || rawReceipt === 'done' || rawReceipt === 'failed' || rawReceipt === 'unknown'
      ? rawReceipt
      : '';

  let dispatchedBefore = raw['dispatchedBefore'] === true;
  let autoSendOnReconnect = raw['autoSendOnReconnect'] === true;
  let lastError = typeof raw['lastError'] === 'string' ? (raw['lastError'] as string) : undefined;

  // Fail closed: an item persisted as `sending` across a restart may have already crossed the wire.
  if (status === 'sending' && !allowInFlightSending) {
    status = 'paused';
    dispatchedBefore = true;
    receiptState = 'unknown';
    autoSendOnReconnect = false;
    if (!lastError) lastError = 'result_unknown';
  }
  if (receiptState === 'unknown' || (dispatchedBefore && status !== 'sending')) {
    autoSendOnReconnect = false;
    if (status === 'pending') status = 'paused';
  }

  const createdAt = typeof raw['createdAt'] === 'number' && Number.isFinite(raw['createdAt']) ? (raw['createdAt'] as number) : 0;
  const updatedAt = typeof raw['updatedAt'] === 'number' && Number.isFinite(raw['updatedAt']) ? (raw['updatedAt'] as number) : createdAt;

  return {
    id,
    dispatchId: typeof raw['dispatchId'] === 'string' ? (raw['dispatchId'] as string).trim() : undefined,
    scope: typeof raw['scope'] === 'string' && (raw['scope'] as string) ? (raw['scope'] as string) : scope,
    targetKey: typeof raw['targetKey'] === 'string' && (raw['targetKey'] as string) ? (raw['targetKey'] as string) : targetKey,
    text,
    status,
    autoSendOnReconnect,
    receiptState,
    dispatchedBefore,
    createdAt,
    updatedAt,
    lastError
  };
}

interface StoredChatQueueDoc {
  items: OfflineOutboxItem[];
  optIn: boolean;
  // The exact row read before mutation. Never persisted as part of the document.
  stored: string;
}

class OfflineQueueLanes {
  readonly chats: Map<string, Promise<void>> = new Map();
  readonly indexes: Map<string, Promise<void>> = new Map();
}

// Separate windows can hold different handles on one database. Serialize all of
// its chat and index mutations together, retaining row checks for other processes.
const lanesByOwner: WeakMap<Object, OfflineQueueLanes> = new WeakMap<Object, OfflineQueueLanes>();

interface DispatchLease {
  epoch: number;
  markerOwner?: OfflineOutboxQueue;
}

// A database session ends when its last handle closes. A cold open has no live
// dispatcher even though it shares the same purge epochs and serialization lanes.
const dispatchesBySession: WeakMap<Object, Map<string, DispatchLease>> = new WeakMap();

export class OfflineOutboxQueue {
  private readonly storage: OfflineOutboxStorage;
  private readonly queues: Map<string, Promise<void>>;
  private readonly indexQueues: Map<string, Promise<void>>;
  private knownScopes: Set<string> = new Set();
  private retiredScopes: Set<string> = new Set();
  private retiredHubs: Set<string> = new Set();
  private allowedScopes: Set<string> = new Set();
  private get inFlightIds(): Map<string, DispatchLease> {
    const owner = this.storage.storageSession?.() || this.storage.storageOwner?.() || this.storage;
    let leases = dispatchesBySession.get(owner);
    if (!leases) {
      leases = new Map<string, DispatchLease>();
      dispatchesBySession.set(owner, leases);
    }
    return leases;
  }

  private isDispatchActive(scope: string, targetKey: string, dispatchId: string): boolean {
    const lease = this.inFlightIds.get(this.queueKey(scope, targetKey) + '\0' + dispatchId);
    return !!lease && (!lease.markerOwner || lease.markerOwner === this) &&
      this.isScopeActive(scope, offlineOutboxChatKey(scope, targetKey), lease.epoch);
  }

  constructor(storage: OfflineOutboxStorage) {
    this.storage = storage;
    const owner = storage.storageOwner?.() || storage;
    let lanes = lanesByOwner.get(owner);
    if (!lanes) {
      lanes = new OfflineQueueLanes();
      lanesByOwner.set(owner, lanes);
    }
    this.queues = lanes.chats;
    this.indexQueues = lanes.indexes;
  }

  private queueKey(scope: string, targetKey: string): string {
    return scope + '\0' + targetKey;
  }

  private revisionOf(key: string): number {
    return typeof this.storage.revision === 'function' ? this.storage.revision(key) : 0;
  }

  private acceptsKey(key: string, epoch: number): boolean {
    return typeof this.storage.accepts === 'function' ? this.storage.accepts(key, epoch) : true;
  }

  private isScopeRetired(scope: string): boolean {
    if (this.retiredScopes.has(scope)) return true;
    if (this.allowedScopes.has(scope)) return false;
    const probe = 'outbox:' + scope;
    for (const hubId of this.retiredHubs) {
      if (isHubStateKey(probe, hubId)) return true;
    }
    return false;
  }

  private isScopeActive(scope: string, key: string, epoch: number): boolean {
    return !this.isScopeRetired(scope) && this.acceptsKey(key, epoch);
  }

  private assertScopeActive(scope: string, key: string, epoch: number): void {
    if (!this.isScopeActive(scope, key, epoch)) {
      throw new Error('scope_retired');
    }
  }

  private async runIndexSerialized<T>(scope: string, work: (epoch: number) => Promise<T>): Promise<T> {
    this.knownScopes.add(scope);
    const idxKey = offlineOutboxIndexKey(scope);
    const epoch = this.revisionOf(idxKey);
    const prev = this.indexQueues.get(scope) || Promise.resolve();
    const task = prev.catch(() => {}).then(async (): Promise<T> => {
      this.assertScopeActive(scope, idxKey, epoch);
      const res = await work(epoch);
      this.assertScopeActive(scope, idxKey, epoch);
      return res;
    });
    const tail = task.then(() => {}, () => {});
    this.indexQueues.set(scope, tail);
    try {
      return await task;
    } finally {
      if (this.indexQueues.get(scope) === tail) {
        this.indexQueues.delete(scope);
      }
    }
  }

  private async runSerialized<T>(
    scope: string,
    targetKey: string,
    work: (epoch: number) => Promise<T>
  ): Promise<T> {
    this.knownScopes.add(scope);
    const qKey = this.queueKey(scope, targetKey);
    const chatKey = offlineOutboxChatKey(scope, targetKey);
    const epoch = this.revisionOf(chatKey);
    const prev = this.queues.get(qKey) || Promise.resolve();
    const task = prev.catch(() => {}).then(async (): Promise<T> => {
      this.assertScopeActive(scope, chatKey, epoch);
      const res = await work(epoch);
      this.assertScopeActive(scope, chatKey, epoch);
      return res;
    });
    const tail = task.then(() => {}, () => {});
    this.queues.set(qKey, tail);
    try {
      return await task;
    } finally {
      if (this.queues.get(qKey) === tail) {
        this.queues.delete(qKey);
      }
    }
  }

  allowScope(scope: string): void {
    if (scope) {
      this.knownScopes.add(scope);
      this.allowedScopes.add(scope);
    }
    this.retiredScopes.delete(scope);
  }

  private clearInFlightForScope(scope: string): void {
    const prefix = scope + '\0';
    for (const key of Array.from(this.inFlightIds.keys())) {
      if (key.startsWith(prefix)) {
        this.inFlightIds.delete(key);
      }
    }
  }

  forgetHub(hubId: string): void {
    if (!hubId) return;
    this.retiredHubs.add(hubId);
    for (const scope of Array.from(this.allowedScopes)) {
      if (isHubStateKey('outbox:' + scope, hubId)) {
        this.allowedScopes.delete(scope);
      }
    }
    for (const scope of this.knownScopes) {
      if (isHubStateKey('outbox:' + scope, hubId)) {
        this.retiredScopes.add(scope);
        this.clearInFlightForScope(scope);
      }
    }
    for (const qKey of Array.from(this.queues.keys())) {
      const sep = qKey.indexOf('\0');
      const scope = sep >= 0 ? qKey.slice(0, sep) : qKey;
      if (isHubStateKey('outbox:' + scope, hubId)) {
        this.retiredScopes.add(scope);
        this.clearInFlightForScope(scope);
      }
    }
    for (const flightKey of Array.from(this.inFlightIds.keys())) {
      const sep = flightKey.indexOf('\0');
      const scope = sep >= 0 ? flightKey.slice(0, sep) : flightKey;
      if (isHubStateKey('outbox:' + scope, hubId)) {
        this.inFlightIds.delete(flightKey);
      }
    }
  }

  private async readDoc(scope: string, targetKey: string, epoch: number, nowMs: number): Promise<StoredChatQueueDoc> {
    const key = offlineOutboxChatKey(scope, targetKey);
    const stored = await this.storage.get(key);
    this.assertScopeActive(scope, key, epoch);
    const doc: StoredChatQueueDoc = { items: [], optIn: false, stored };
    if (!stored) return doc;

    // An unreadable row may still hold the user's only copy. Never overwrite it as empty.
    const parsed = this.parseRecord(stored);
    doc.optIn = parsed['optIn'] === true;
    const rawItems = parsed['items'];
    if (!Array.isArray(rawItems)) throw new Error('cache_unavailable');
    let changed = false;
    for (const rawItem of rawItems as Object[]) {
      if (!rawItem || typeof rawItem !== 'object' || Array.isArray(rawItem)) throw new Error('cache_unavailable');
      const row = rawItem as Record<string, Object>;
      const id = typeof row['id'] === 'string' ? (row['id'] as string).trim() : '';
      const dispatchId = typeof row['dispatchId'] === 'string' ? (row['dispatchId'] as string).trim() : '';
      const inFlight = !!id && row['status'] === 'sending' && this.isDispatchActive(scope, targetKey, dispatchId || id);
      const item = normalizeLoadedOfflineItem(row, scope, targetKey, inFlight);
      if (!item) throw new Error('cache_unavailable');
      if (isOfflineOutboxStale(item, nowMs)) {
        // Expiry revokes automatic dispatch. The text stays available through Edit.
        doc.items.push({
          id: item.id, dispatchId: item.dispatchId, scope: item.scope, targetKey: item.targetKey, text: item.text,
          status: 'paused', autoSendOnReconnect: false, receiptState: item.receiptState,
          dispatchedBefore: item.dispatchedBefore, createdAt: item.createdAt, updatedAt: item.updatedAt,
          lastError: item.lastError
        });
        changed = true;
      } else {
        doc.items.push(item);
        if (row['status'] === 'sending' && !inFlight) changed = true;
      }
    }
    // Commit revocations even when this was a rejected claim with no subsequent write.
    if (changed) await this.saveDoc(scope, targetKey, doc, epoch);
    return doc;
  }

  private parseRecord(raw: string): Record<string, Object> {
    try {
      const value = JSON.parse(raw) as Record<string, Object>;
      if (value && typeof value === 'object' && !Array.isArray(value)) return value;
    } catch (_) {
      throw new Error('cache_unavailable');
    }
    throw new Error('cache_unavailable');
  }

  private targetsFrom(raw: string): string[] {
    if (!raw) return [];
    const targets = this.parseRecord(raw)['targets'];
    if (!Array.isArray(targets)) throw new Error('cache_unavailable');
    const unique = new Set<string>();
    for (const target of targets as Object[]) {
      if (typeof target !== 'string' || !target) throw new Error('cache_unavailable');
      unique.add(target);
    }
    return Array.from(unique);
  }

  private async saveDoc(scope: string, targetKey: string, doc: StoredChatQueueDoc, epoch: number): Promise<void> {
    const chatKey = offlineOutboxChatKey(scope, targetKey);
    const idxKey = offlineOutboxIndexKey(scope);
    const content = doc.items.length || doc.optIn ? JSON.stringify({ items: doc.items, optIn: doc.optIn }) : '';
    await this.runIndexSerialized(scope, async (indexEpoch: number): Promise<void> => {
      const current = (): boolean => this.isScopeActive(scope, chatKey, epoch) &&
        this.isScopeActive(scope, idxKey, indexEpoch);
      const previous = await this.storage.get(idxKey);
      if (!current()) throw new Error('scope_retired');
      const targets = this.targetsFrom(previous);
      const index = targets.indexOf(targetKey);
      if (content && index < 0) targets.push(targetKey);
      if (!content && index >= 0) targets.splice(index, 1);
      const next = targets.length ? JSON.stringify({ targets }) : '';
      if (this.storage.updateRecords) {
        const values = new Map<string, string>();
        const deletions: string[] = [];
        const expected = new Map<string, string>();
        expected.set(chatKey, doc.stored);
        expected.set(idxKey, previous);
        if (content) values.set(chatKey, content);
        else deletions.push(chatKey);
        if (next !== previous) {
          if (next) values.set(idxKey, next);
          else deletions.push(idxKey);
        }
        await this.storage.updateRecords(chatKey, epoch, values, deletions, current, expected);
      } else {
        // In-memory adapters have no transaction. Reserve the target before accepting
        // its first message so an index write failure cannot leave a queued duplicate.
        if (next !== previous) await this.writeRow(idxKey, next, indexEpoch);
        if (!current()) throw new Error('scope_retired');
        try {
          await this.writeRow(chatKey, content, epoch);
        } catch (error) {
          if (next !== previous && current()) await this.writeRow(idxKey, previous, indexEpoch);
          throw error as Error;
        }
      }
      doc.stored = content;
    });
  }

  private async writeRow(key: string, value: string, epoch: number): Promise<void> {
    if (value) await this.storage.put(key, value, epoch);
    else await this.storage.remove(key, epoch);
  }

  async listScopeTargets(scope: string): Promise<string[]> {
    if (!scope) return [];
    this.knownScopes.add(scope);
    return this.runIndexSerialized(scope, async (): Promise<string[]> => {
      return this.targetsFrom(await this.storage.get(offlineOutboxIndexKey(scope)));
    });
  }

  async loadChat(scope: string, targetKey: string, nowMs: number = Date.now()): Promise<OfflineOutboxChatState> {
    if (!scope || !targetKey) return { items: [], optIn: false };
    return this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxChatState> => {
      const doc = await this.readDoc(scope, targetKey, epoch, nowMs);
      return { items: doc.items.slice(), optIn: doc.optIn };
    });
  }

  async setOptIn(scope: string, targetKey: string, optIn: boolean, nowMs: number = Date.now()): Promise<OfflineOutboxChatState> {
    if (!scope || !targetKey) return { items: [], optIn: false };
    return this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxChatState> => {
      const doc = await this.readDoc(scope, targetKey, epoch, nowMs);
      doc.optIn = optIn;
      await this.saveDoc(scope, targetKey, doc, epoch);
      return { items: doc.items.slice(), optIn: doc.optIn };
    });
  }

  async stage(
    scope: string,
    targetKey: string,
    id: string,
    text: string,
    autoSendOnReconnect: boolean = false,
    nowMs: number = Date.now()
  ): Promise<OfflineOutboxItem> {
    const cleanId = (id || '').trim();
    if (!scope || !targetKey || !cleanId) throw new Error('invalid_offline_item');
    if (!text || !text.trim()) throw new Error('empty_offline_item');
    if (utf8ByteCount(text) > OFFLINE_OUTBOX_MAX_TEXT_BYTES) {
      throw new Error('chat_attachment_text_too_large');
    }
    return this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxItem> => {
      const doc = await this.readDoc(scope, targetKey, epoch, nowMs);
      const existing = doc.items.find((it: OfflineOutboxItem) => it.id === cleanId);
      if (existing) return existing;
      if (doc.items.length >= OFFLINE_OUTBOX_MAX_ITEMS_PER_CHAT) {
        throw new Error('offline_queue_full');
      }
      const item: OfflineOutboxItem = {
        id: cleanId,
        scope,
        targetKey,
        text,
        status: 'pending',
        autoSendOnReconnect: autoSendOnReconnect === true,
        receiptState: '',
        dispatchedBefore: false,
        createdAt: nowMs,
        updatedAt: nowMs
      };
      doc.items.push(item);
      await this.saveDoc(scope, targetKey, doc, epoch);
      return item;
    });
  }

  async updateText(
    scope: string,
    targetKey: string,
    id: string,
    nextText: string,
    nowMs: number = Date.now()
  ): Promise<OfflineOutboxItem | undefined> {
    if (!nextText || !nextText.trim()) throw new Error('empty_offline_item');
    if (utf8ByteCount(nextText) > OFFLINE_OUTBOX_MAX_TEXT_BYTES) {
      throw new Error('chat_attachment_text_too_large');
    }
    return this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxItem | undefined> => {
      const doc = await this.readDoc(scope, targetKey, epoch, nowMs);
      const idx = doc.items.findIndex((it: OfflineOutboxItem) => it.id === id);
      if (idx < 0) return undefined;
      const cur = doc.items[idx];
      if (cur.status === 'sending' || cur.status === 'paused' || cur.receiptState === 'unknown' || cur.dispatchedBefore) {
        return undefined;
      }
      const updated: OfflineOutboxItem = {
        id: cur.id,
        dispatchId: cur.dispatchId,
        scope: cur.scope,
        targetKey: cur.targetKey,
        text: nextText,
        status: 'pending',
        autoSendOnReconnect: cur.autoSendOnReconnect,
        receiptState: '',
        dispatchedBefore: false,
        createdAt: cur.createdAt,
        updatedAt: nowMs
      };
      doc.items[idx] = updated;
      await this.saveDoc(scope, targetKey, doc, epoch);
      return updated;
    });
  }

  async setAutoSend(
    scope: string,
    targetKey: string,
    id: string,
    autoSendOnReconnect: boolean,
    nowMs: number = Date.now()
  ): Promise<OfflineOutboxItem | undefined> {
    return this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxItem | undefined> => {
      const doc = await this.readDoc(scope, targetKey, epoch, nowMs);
      const idx = doc.items.findIndex((it: OfflineOutboxItem) => it.id === id);
      if (idx < 0) return undefined;
      const cur = doc.items[idx];
      // Fail closed: unknown / previously dispatched items cannot opt back into auto-send.
      const nextAuto = (cur.receiptState === 'unknown' || cur.dispatchedBefore || cur.status === 'sending' || cur.status === 'paused')
        ? false
        : autoSendOnReconnect === true;
      const updated: OfflineOutboxItem = {
        id: cur.id,
        dispatchId: cur.dispatchId,
        scope: cur.scope,
        targetKey: cur.targetKey,
        text: cur.text,
        status: cur.status,
        autoSendOnReconnect: nextAuto,
        receiptState: cur.receiptState,
        dispatchedBefore: cur.dispatchedBefore,
        createdAt: cur.createdAt,
        updatedAt: nowMs,
        lastError: cur.lastError
      };
      doc.items[idx] = updated;
      await this.saveDoc(scope, targetKey, doc, epoch);
      return updated;
    });
  }

  async markSending(
    scope: string,
    targetKey: string,
    id: string,
    nowMs: number = Date.now()
  ): Promise<OfflineOutboxItem | undefined> {
    // A bare persisted marker does not promise a live transport in another window.
    return this.claim(scope, targetKey, id, 'manual', nowMs, id, this);
  }

  async claimForDispatch(scope: string, targetKey: string, id: string, mode: 'automatic' | 'manual',
    nowMs: number = Date.now(), dispatchId: string = id, expected?: OfflineOutboxItem): Promise<OfflineOutboxItem | undefined> {
    return this.claim(scope, targetKey, id, mode, nowMs, dispatchId, undefined, expected);
  }

  private async claim(scope: string, targetKey: string, id: string, mode: 'automatic' | 'manual', nowMs: number,
    dispatchId: string, markerOwner?: OfflineOutboxQueue, expected?: OfflineOutboxItem): Promise<OfflineOutboxItem | undefined> {
    return this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxItem | undefined> => {
      const doc = await this.readDoc(scope, targetKey, epoch, nowMs);
      const idx = doc.items.findIndex((it: OfflineOutboxItem): boolean => it.id === id);
      if (idx < 0) return undefined;
      const cur = doc.items[idx];
      // A drain snapshot can predate a revocation. Decide under the same lock as setAutoSend.
      if (cur.scope !== scope || cur.targetKey !== targetKey || !dispatchId) return undefined;
      // updatedAt also changes when auto-send is revoked. A manual claim still
      // owns the same attempt and text after that preference change.
      if (expected && (cur.dispatchId !== expected.dispatchId || cur.status !== expected.status ||
        cur.text !== expected.text || cur.createdAt !== expected.createdAt || cur.receiptState !== expected.receiptState)) return undefined;
      if (mode === 'automatic' ? !canAutoSendOfflineItem(cur) : !canManualSendOfflineItem(cur, true)) return undefined;
      const updated: OfflineOutboxItem = {
        id: cur.id,
        dispatchId,
        scope: cur.scope,
        targetKey: cur.targetKey,
        text: cur.text,
        status: 'sending',
        autoSendOnReconnect: false,
        receiptState: 'pending',
        dispatchedBefore: true,
        createdAt: cur.createdAt,
        updatedAt: nowMs
      };
      const flightKey = this.queueKey(scope, targetKey) + '\0' + dispatchId;
      const leases = this.inFlightIds;
      doc.items[idx] = updated;
      await this.saveDoc(scope, targetKey, doc, epoch);
      if (this.isScopeActive(scope, offlineOutboxChatKey(scope, targetKey), epoch)) {
        leases.set(flightKey, { epoch, markerOwner });
      }
      return updated;
    });
  }

  async settleDispatchResult(
    scope: string,
    targetKey: string,
    id: string,
    outcome: OfflineOutboxDispatchOutcome,
    errorCode: string = '',
    nowMs: number = Date.now(),
    dispatchId: string = id
  ): Promise<OfflineOutboxChatState> {
    const flightKey = this.queueKey(scope, targetKey) + '\0' + dispatchId;
    const leases = this.inFlightIds, lease = leases.get(flightKey);
    try {
      return await this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxChatState> => {
        const doc = await this.readDoc(scope, targetKey, epoch, nowMs);
        const idx = doc.items.findIndex((it: OfflineOutboxItem): boolean => it.id === id &&
          it.scope === scope && it.targetKey === targetKey && it.dispatchedBefore &&
          (it.dispatchId || it.id) === dispatchId && (!lease || lease.epoch === epoch));
        if (idx < 0) {
          return { items: doc.items.slice(), optIn: doc.optIn };
        }
        if (outcome === 'sent') {
          doc.items.splice(idx, 1);
        } else {
          const cur = doc.items[idx];
          const isUnknown = outcome === 'failed_unknown' ||
            cur.receiptState === 'unknown' ||
            (cur.status !== 'sending' && cur.dispatchedBefore);
          doc.items[idx] = {
            id: cur.id,
            dispatchId,
            scope: cur.scope,
            targetKey: cur.targetKey,
            text: cur.text,
            status: isUnknown ? 'paused' : 'failed',
            autoSendOnReconnect: false,
            receiptState: isUnknown ? 'unknown' : 'failed',
            dispatchedBefore: isUnknown ? true : false,
            createdAt: cur.createdAt,
            updatedAt: nowMs,
            lastError: errorCode || cur.lastError || (isUnknown ? 'result_unknown' : 'offline')
          };
        }
        await this.saveDoc(scope, targetKey, doc, epoch);
        return { items: doc.items.slice(), optIn: doc.optIn };
      });
    } finally {
      if (lease && leases.get(flightKey) === lease) leases.delete(flightKey);
    }
  }

  // A confirmed receipt may arrive after timeout, reload, or an explicit retry.
  // Compare the wire identity again under the chat lock before retiring any row.
  async applyConfirmedReceipts(scope: string, targetKey: string, delivered: Set<string>,
    failed: Set<string> = new Set<string>()): Promise<OfflineOutboxChatState> {
    return this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxChatState> => {
      const now = Date.now(), doc = await this.readDoc(scope, targetKey, epoch, now);
      let changed = false;
      for (let i = doc.items.length - 1; i >= 0; i--) {
        const item = doc.items[i];
        if (item.scope !== scope || item.targetKey !== targetKey || !item.dispatchedBefore) continue;
        const dispatchId = item.dispatchId || item.id, lower = dispatchId.toLowerCase();
        if (delivered.has(lower)) {
          doc.items.splice(i, 1);
          changed = true;
        } else if (item.receiptState === 'unknown' && failed.has(lower)) {
          // An explicit failure from the journal permits a new manual attempt only.
          doc.items[i] = {
            id: item.id, scope, targetKey, text: item.text, dispatchId,
            createdAt: item.createdAt, updatedAt: now, status: 'failed', receiptState: 'failed',
            dispatchedBefore: false, autoSendOnReconnect: false, lastError: 'send_failed'
          };
          changed = true;
        }
      }
      if (changed) await this.saveDoc(scope, targetKey, doc, epoch);
      return { items: doc.items.slice(), optIn: doc.optIn };
    });
  }

  async remove(scope: string, targetKey: string, id: string, nowMs: number = Date.now()): Promise<OfflineOutboxChatState> {
    return this.removeAfter(scope, targetKey, id, nowMs);
  }

  // Hold the dispatch lock through the durable handoff. A rejected draft write leaves the source intact.
  async transferToDraft(scope: string, targetKey: string, id: string,
    persist: (item: OfflineOutboxItem) => Promise<boolean>): Promise<OfflineOutboxChatState> {
    return this.removeAfter(scope, targetKey, id, Date.now(), persist);
  }

  private async removeAfter(scope: string, targetKey: string, id: string, nowMs: number,
    persist?: (item: OfflineOutboxItem) => Promise<boolean>): Promise<OfflineOutboxChatState> {
    return this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxChatState> => {
      const doc = await this.readDoc(scope, targetKey, epoch, nowMs);
      const index = doc.items.findIndex((it: OfflineOutboxItem): boolean => it.id === id);
      const item = doc.items[index];
      if (item && item.scope === scope && item.targetKey === targetKey && item.status !== 'sending') {
        if (persist) {
          if (item.dispatchedBefore || item.receiptState === 'unknown') return { items: doc.items.slice(), optIn: doc.optIn };
          // These are two independent stores. Disarm under the dispatch lock *before* committing
          // the draft, so a crash or failed final removal leaves only a recoverable, paused copy.
          const key = offlineOutboxChatKey(scope, targetKey);
          this.assertScopeActive(scope, key, epoch);
          doc.items[index] = {
            id,
            dispatchId: item.dispatchId,
            scope,
            targetKey,
            text: item.text,
            status: 'paused',
            autoSendOnReconnect: false,
            receiptState: item.receiptState,
            dispatchedBefore: false,
            createdAt: item.createdAt,
            updatedAt: nowMs,
            lastError: item.lastError
          };
          await this.saveDoc(scope, targetKey, doc, epoch);
          let committed = false;
          try {
            committed = await persist(item);
          } catch (err) {
            doc.items[index] = item;
            if (this.isScopeActive(scope, key, epoch)) {
              try {
                await this.saveDoc(scope, targetKey, doc, epoch);
              } catch (_) {
                // Preserve the original draft-persistence error if rollback also fails.
              }
            }
            throw err;
          }
          if (!committed) {
            doc.items[index] = item;
            if (this.isScopeActive(scope, key, epoch)) {
              await this.saveDoc(scope, targetKey, doc, epoch);
            }
            return { items: doc.items.slice(), optIn: doc.optIn };
          }
        }
        doc.items.splice(index, 1);
        await this.saveDoc(scope, targetKey, doc, epoch);
      }
      return { items: doc.items.slice(), optIn: doc.optIn };
    });
  }

  async clearScope(scope: string): Promise<void> {
    if (!scope) return;
    this.clearInFlightForScope(scope);
    const targets = await this.listScopeTargets(scope);
    for (let i = 0; i < targets.length; i++) {
      const targetKey = targets[i];
      await this.runSerialized(scope, targetKey, async (epoch: number): Promise<void> => {
        const chatKey = offlineOutboxChatKey(scope, targetKey);
        const stored = await this.storage.get(chatKey);
        await this.saveDoc(scope, targetKey, { items: [], optIn: false, stored }, epoch);
      });
    }
    const idxKey = offlineOutboxIndexKey(scope);
    await this.runIndexSerialized(scope, async (indexEpoch: number): Promise<void> => {
      const current = (): boolean => this.isScopeActive(scope, idxKey, indexEpoch);
      const previous = await this.storage.get(idxKey);
      if (!current() || !previous) return;
      if (this.targetsFrom(previous).length > 0) return;
      if (this.storage.updateRecords) {
        const values = new Map<string, string>();
        const expected = new Map<string, string>();
        expected.set(idxKey, previous);
        await this.storage.updateRecords(idxKey, indexEpoch, values, [idxKey], current, expected);
      } else {
        await this.writeRow(idxKey, '', indexEpoch);
      }
    });
  }
}
