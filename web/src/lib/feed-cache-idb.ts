// Async multi-session IndexedDB backing for conversation feed pages. The lazy module holds each session's newest
// page and its sync cursors, bounded by bytes and entries with a least-recently-used eviction order. Every record is
// partitioned by the caller's feedCacheScope(), and clearing removes all rows so sign-out, credential changes,
// conversation deletion and history resets never leave a transcript behind.
import { cleanCacheItems, FEED_CACHE_MAX_SESSION_BYTES, selectContinuousFeedCachePage, validItem, type FeedCache } from "./feed-cache";
import type { Item } from "./types";

export const FEED_CACHE_IDB_NAME = "persona-feed-cache";
export const FEED_CACHE_IDB_STORE = "pages";
export const FEED_CACHE_IDB_MAX_BYTES = 50 * 1024 * 1024;
export const FEED_CACHE_IDB_MAX_ENTRIES = 500;
export const FEED_CACHE_IDB_MAX_ITEMS = 2000;
/** Per-session record budget; the store-wide LRU cap above is shared across sessions. */
export const FEED_CACHE_IDB_MAX_SESSION_BYTES = FEED_CACHE_MAX_SESSION_BYTES;

const VERSION = 1;
const BY_AGE = "byAge";
const BY_SESSION = "bySession";
const BY_SCOPE = "byScope";

interface StoredPage extends FeedCache {
  scope: string;
  bytes: number;
  lastUsed: number;
}

let connection: Promise<IDBDatabase | undefined> | undefined;
let connectionFactory: IDBFactory | undefined;
let wipeGeneration = 0;
let stampCounter = 0;

function stamp(): number {
  const now = Date.now();
  stampCounter = Math.max(now, stampCounter + 1);
  return stampCounter;
}

function database(): Promise<IDBDatabase | undefined> {
  const factory = globalThis.indexedDB;
  if (connection && connectionFactory === factory) return connection;
  if (connection) void connection.then((db) => db?.close()).catch(() => {});
  connectionFactory = factory;
  const opening = new Promise<IDBDatabase | undefined>((resolve) => {
    let request: IDBOpenDBRequest | undefined;
    try {
      request = globalThis.indexedDB?.open(FEED_CACHE_IDB_NAME, VERSION);
    } catch {
      request = undefined;
    }
    if (!request) { resolve(undefined); return; }
    let blocked = false;
    request.onupgradeneeded = () => {
      const db = request!.result;
      if (db.objectStoreNames.contains(FEED_CACHE_IDB_STORE)) db.deleteObjectStore(FEED_CACHE_IDB_STORE);
      const store = db.createObjectStore(FEED_CACHE_IDB_STORE, { keyPath: ["scope", "machineID", "sessionID"] });
      store.createIndex(BY_AGE, ["lastUsed", "bytes"]);
      store.createIndex(BY_SESSION, ["machineID", "sessionID"]);
      store.createIndex(BY_SCOPE, "scope");
    };
    request.onblocked = () => {
      blocked = true;
      resolve(undefined);
    };
    request.onerror = () => {
      clearConnection();
      resolve(undefined);
    };
    request.onsuccess = () => {
      const db = request!.result;
      if (blocked) { db.close(); return; }
      const close = () => {
        db.close();
        clearConnection();
      };
      db.onversionchange = close;
      db.onclose = clearConnection;
      resolve(db);
    };
  }).catch(() => {
    clearConnection();
    return undefined;
  });
  function clearConnection() {
    if (connection === opening) connection = undefined;
  }
  connection = opening;
  return opening;
}

function transact(db: IDBDatabase, mode: IDBTransactionMode, work: (store: IDBObjectStore) => void): Promise<void> {
  return new Promise((resolve, reject) => {
    let tx: IDBTransaction;
    try {
      tx = db.transaction(FEED_CACHE_IDB_STORE, mode);
    } catch (error) {
      reject(error);
      return;
    }
    let failed: unknown;
    tx.oncomplete = () => resolve();
    tx.onabort = () => reject(failed ?? tx.error ?? new Error("feed cache transaction aborted"));
    try {
      work(tx.objectStore(FEED_CACHE_IDB_STORE));
    } catch (error) {
      failed = error;
      try { tx.abort(); } catch { /* the transaction may already be aborted */ }
      reject(error);
    }
  });
}

const object = (value: unknown): value is Record<string, unknown> => !!value && typeof value === "object" && !Array.isArray(value);
const numbers = (value: Record<string, unknown>, fields: string[]) => fields.every((field) => value[field] === undefined || (typeof value[field] === "number" && Number.isFinite(value[field])));

function pageFromRecord(value: unknown): FeedCache | null {
  if (!object(value)) return null;
  if (typeof value.scope !== "string" || !value.scope || typeof value.machineID !== "string" || !value.machineID
    || typeof value.sessionID !== "string" || !value.sessionID) return null;
  if (typeof value.bytes !== "number" || !Number.isFinite(value.bytes) || value.bytes < 0) return null;
  if (typeof value.lastUsed !== "number" || !Number.isFinite(value.lastUsed)) return null;
  if (typeof value.hasMore !== "boolean" || !Array.isArray(value.items) || value.items.length > FEED_CACHE_IDB_MAX_ITEMS || !value.items.every(validItem)) return null;
  if (value.manager !== undefined && typeof value.manager !== "string") return null;
  if (value.history !== undefined && typeof value.history !== "string") return null;
  if (value.timelineKey !== undefined && typeof value.timelineKey !== "string") return null;
  if (!numbers(value, ["clearFloorSeq", "coveredSeq", "rev", "updatedAt"])) return null;
  const page: FeedCache = {
    machineID: value.machineID,
    sessionID: value.sessionID,
    items: value.items,
    hasMore: value.hasMore,
  };
  if (value.manager !== undefined) page.manager = value.manager as string;
  if (value.history !== undefined) page.history = value.history as string;
  if (value.clearFloorSeq !== undefined) page.clearFloorSeq = value.clearFloorSeq as number;
  if (value.coveredSeq !== undefined) page.coveredSeq = value.coveredSeq as number;
  if (value.rev !== undefined) page.rev = value.rev as number;
  if (value.updatedAt !== undefined) page.updatedAt = value.updatedAt as number;
  if (value.timelineKey !== undefined) page.timelineKey = value.timelineKey as string;
  if (value.whole === true) page.whole = true;
  return page;
}

function stringBytes(value: string): number {
  let bytes = 0;
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code < 0x80) bytes += 1;
    else if (code < 0x800) bytes += 2;
    else if (code >= 0xd800 && code <= 0xdbff) { bytes += 4; i++; }
    else bytes += 3;
  }
  return bytes;
}

function estimateBytes(value: unknown, depth = 0): number {
  if (depth > 32) return 0;
  if (value === null || value === undefined) return 4;
  switch (typeof value) {
    case "string": return stringBytes(value) + 2;
    case "number": return 9;
    case "boolean": return 5;
    case "object": {
      if (Array.isArray(value)) {
        let total = 2;
        for (const entry of value) total += 1 + estimateBytes(entry, depth + 1);
        return total;
      }
      let total = 2;
      for (const [key, entry] of Object.entries(value as Record<string, unknown>)) {
        if (entry === undefined) continue;
        total += 4 + stringBytes(key) + estimateBytes(entry, depth + 1);
      }
      return total;
    }
    default: return 0;
  }
}

// Kept with each cached item, which is never written to: a chat at work is saved again and again.
const itemBytes = new WeakMap<Item, number>();
function recordBytes(record: StoredPage): number {
  let total = estimateBytes({ ...record, items: [] });
  for (const item of record.items) {
    let bytes = itemBytes.get(item);
    if (bytes === undefined) itemBytes.set(item, bytes = estimateBytes(item, 2));
    total += 1 + bytes;
  }
  return total;
}

async function evictAfterWrite(store: IDBObjectStore): Promise<void> {
  const entries: { key: IDBValidKey; bytes: number }[] = [];
  const cursorReq = store.index(BY_AGE).openKeyCursor();
  cursorReq.onsuccess = () => {
    const cursor = cursorReq.result;
    if (!cursor) {
      let total = entries.reduce((sum, entry) => sum + entry.bytes, 0);
      let count = entries.length;
      let index = 0;
      try {
        while (index < entries.length && (total > FEED_CACHE_IDB_MAX_BYTES || count > FEED_CACHE_IDB_MAX_ENTRIES)) {
          const victim = entries[index++];
          store.delete(victim.key);
          total -= victim.bytes;
          count -= 1;
        }
      } catch {
        try { store.transaction.abort(); } catch { /* already aborted */ }
      }
      return;
    }
    const key = cursor.key as [number, number] | number[] | number;
    const bytes = Array.isArray(key) ? Number(key[1] ?? 0) : 0;
    entries.push({ key: cursor.primaryKey, bytes });
    cursor.continue();
  };
}

// Read one session's newest cached page and mark it as recently used.
export async function readFeedCachePage(
  scope: string, machineID: string, sessionID: string, current: () => boolean = () => true,
): Promise<FeedCache | null> {
  if (!scope || !machineID || !sessionID || !current()) return null;
  const db = await database();
  if (!db || !current()) return null;
  let page: FeedCache | null = null;
  try {
    await transact(db, "readwrite", (store) => {
      const request = store.get([scope, machineID, sessionID]);
      request.onsuccess = () => {
        const stored = request.result;
        if (stored === undefined) return;
        const parsed = pageFromRecord(stored);
        if (!parsed || (stored as StoredPage).scope !== scope || parsed.machineID !== machineID || parsed.sessionID !== sessionID) {
          store.delete([scope, machineID, sessionID]);
          return;
        }
        page = parsed;
        const touched: StoredPage = { scope, ...parsed, bytes: (stored as StoredPage).bytes, lastUsed: stamp() };
        store.put(touched);
      };
    });
  } catch {
    return null;
  }
  if (!current()) return null;
  return page;
}

function pageShapeValid(page: unknown): page is FeedCache {
  if (!object(page) || typeof page.machineID !== "string" || !page.machineID
    || typeof page.sessionID !== "string" || !page.sessionID) return false;
  if (typeof page.hasMore !== "boolean" || !Array.isArray(page.items) || !page.items.every(validItem)) return false;
  if (!numbers(page, ["clearFloorSeq", "coveredSeq", "rev", "updatedAt"])) return false;
  if (page.manager !== undefined && typeof page.manager !== "string") return false;
  if (page.history !== undefined && typeof page.history !== "string") return false;
  if (page.timelineKey !== undefined && typeof page.timelineKey !== "string") return false;
  return true;
}

function pageFields(page: FeedCache): FeedCache {
  const clean: FeedCache = { machineID: page.machineID, sessionID: page.sessionID, items: page.items, hasMore: page.hasMore };
  if (page.manager !== undefined) clean.manager = page.manager;
  if (page.history !== undefined) clean.history = page.history;
  if (page.clearFloorSeq !== undefined) clean.clearFloorSeq = page.clearFloorSeq;
  if (page.coveredSeq !== undefined) clean.coveredSeq = page.coveredSeq;
  if (page.rev !== undefined) clean.rev = page.rev;
  if (page.updatedAt !== undefined) clean.updatedAt = page.updatedAt;
  if (page.timelineKey !== undefined) clean.timelineKey = page.timelineKey;
  if (page.whole) clean.whole = true;
  return clean;
}

function recordFor(scope: string, page: FeedCache, lastUsed = 0): StoredPage {
  return { scope, ...pageFields(page), bytes: 0, lastUsed };
}

function preparedRecord(scope: string, page: unknown): { page: FeedCache; record: StoredPage } | null {
  if (typeof scope !== "string" || !scope || !pageShapeValid(page)) return null;
  if (page.items.length <= FEED_CACHE_IDB_MAX_ITEMS) {
    const items = cleanCacheItems(page.items);
    if (!items) return null;
    const direct = pageFields({ ...page, items });
    const record = recordFor(scope, direct, stamp());
    record.bytes = recordBytes(record);
    if (record.bytes <= FEED_CACHE_IDB_MAX_SESSION_BYTES) return { page: direct, record };
  }
  // Over item count or byte budget: trim only from the oldest end and force hasMore: true.
  const clean = selectContinuousFeedCachePage(page, FEED_CACHE_IDB_MAX_ITEMS, (candidate) => {
    const probe = recordFor(scope, candidate);
    probe.bytes = recordBytes(probe);
    return probe.bytes <= FEED_CACHE_IDB_MAX_SESSION_BYTES;
  }, cleanCacheItems);
  if (!clean) return null;
  const record = recordFor(scope, clean, stamp());
  record.bytes = recordBytes(record);
  return record.bytes <= FEED_CACHE_IDB_MAX_SESSION_BYTES ? { page: clean, record } : null;
}

/** Prepare the exact degraded page IndexedDB would store for `page` without writing it. */
export function prepareFeedCachePage(scope: string, page: FeedCache): FeedCache | null {
  return preparedRecord(scope, page)?.page ?? null;
}

async function writeRecord(record: StoredPage, current: () => boolean): Promise<boolean> {
  const generation = wipeGeneration;
  const db = await database();
  if (!db || generation !== wipeGeneration || !current()) return false;
  let written = false;
  try {
    await transact(db, "readwrite", (store) => {
      if (generation !== wipeGeneration || !current()) return;
      written = true;
      store.put(record);
      evictAfterWrite(store);
    });
  } catch {
    return false;
  }
  return written && current();
}

// Write one session's cached page, replacing its previous record and evicting least-recently-used records to keep
// the store within its byte and entry bounds. A page that cannot be prepared leaves any existing record untouched.
export async function writeFeedCachePage(
  scope: string, page: FeedCache, current: () => boolean = () => true,
): Promise<boolean> {
  if (!scope || !current()) return false;
  const prepared = preparedRecord(scope, page);
  if (!prepared) return false;
  return writeRecord(prepared.record, current);
}

/** Write a page already returned by `prepareFeedCachePage`, skipping a second sanitize/degrade pass. */
export async function writePreparedFeedCachePage(
  scope: string, page: FeedCache, current: () => boolean = () => true,
): Promise<boolean> {
  if (!scope || !current() || !pageShapeValid(page) || page.items.length > FEED_CACHE_IDB_MAX_ITEMS) return false;
  const record = recordFor(scope, page, stamp());
  record.bytes = recordBytes(record);
  if (record.bytes > FEED_CACHE_IDB_MAX_SESSION_BYTES) return false;
  return writeRecord(record, current);
}

export async function deleteFeedCachePage(scope: string, machineID: string, sessionID: string): Promise<void> {
  if (!scope || !machineID || !sessionID) return;
  const db = await database();
  if (!db) return;
  try {
    await transact(db, "readwrite", (store) => { store.delete([scope, machineID, sessionID]); });
  } catch { /* best effort */ }
}

async function deleteByIndex(indexName: string, query: IDBValidKey): Promise<void> {
  const db = await database();
  if (!db) return;
  try {
    await transact(db, "readwrite", (store) => {
      const request = store.index(indexName).openKeyCursor(query);
      request.onsuccess = () => {
        const cursor = request.result;
        if (!cursor) return;
        store.delete(cursor.primaryKey);
        cursor.continue();
      };
    });
  } catch { /* best effort */ }
}

// Remove every cached page of one conversation across all credential scopes.
export async function deleteFeedCacheConversation(machineID: string, sessionID: string): Promise<void> {
  if (!machineID || !sessionID) return;
  await deleteByIndex(BY_SESSION, [machineID, sessionID]);
}

// Remove every cached page under one feed cache scope.
export async function deleteFeedCacheScope(scope: string): Promise<void> {
  if (!scope) return;
  await deleteByIndex(BY_SCOPE, scope);
}

// Wipe every cached page and fence in-flight writes from older generations.
export async function clearFeedCacheIDB(): Promise<void> {
  wipeGeneration++;
  const db = await database();
  if (!db) return;
  try {
    await transact(db, "readwrite", (store) => { store.clear(); });
  } catch { /* best effort */ }
}

export const clearFeedCacheDB = clearFeedCacheIDB;
export const deleteSessionFeedCache = deleteFeedCacheConversation;
export const readSessionFeedCache = readFeedCachePage;
export const writeSessionFeedCache = writeFeedCachePage;
