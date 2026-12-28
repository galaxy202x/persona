import { common } from '@kit.AbilityKit';
import { fileIo, storageStatistics } from '@kit.CoreFileKit';
import {
  addLocalStorageCount,
  buildLocalStorageSummary,
  classifyLocalCacheEntry,
  classifyLocalTempEntry,
  CLEARABLE_LOCAL_STORAGE_KINDS,
  emptyLocalStorageCounts
} from '../core/LocalStorageBuckets';
import type {
  LocalStorageCounts,
  LocalStorageKind,
  LocalStorageSummary
} from '../core/LocalStorageBuckets';

async function entrySizeAsync(targetPath: string, depth: number = 0): Promise<number> {
  if (!targetPath || depth > 12) return 0;
  try {
    const st = await fileIo.stat(targetPath);
    if (!st.isDirectory()) {
      return Math.max(0, Number(st.size) || 0);
    }
    let total = 0;
    const names = await fileIo.listFile(targetPath);
    for (const name of names) {
      total += await entrySizeAsync(targetPath + '/' + name, depth + 1);
    }
    return total;
  } catch (_) {
    return 0;
  }
}

async function listDirSafe(dir: string): Promise<string[]> {
  if (!dir) return [];
  try {
    if (!(await fileIo.access(dir))) return [];
    return await fileIo.listFile(dir);
  } catch (_) {
    return [];
  }
}

async function removeEntryRecursive(targetPath: string, depth: number = 0): Promise<void> {
  if (!targetPath || depth > 12) return;
  try {
    const st = await fileIo.stat(targetPath);
    if (st.isDirectory()) {
      const names = await fileIo.listFile(targetPath);
      for (const name of names) {
        await removeEntryRecursive(targetPath + '/' + name, depth + 1);
      }
      await fileIo.rmdir(targetPath);
    } else {
      await fileIo.unlink(targetPath);
    }
  } catch (_) {
    try { await fileIo.unlink(targetPath); } catch (_e) { /* ignore */ }
  }
}

async function clearDirectoryContents(dir: string): Promise<void> {
  for (const name of await listDirSafe(dir)) {
    await removeEntryRecursive(dir + '/' + name);
  }
}

/**
 * Purely local HarmonyOS sandbox storage scanner and cache evictor.
 * Mirrors `apple/Persona/Views/Settings/StorageView.swift`: scans `cacheDir`, `tempDir`,
 * and `filesDir` into 8 semantic categories, reconciling with `storageStatistics.getCurrentBundleStats()`.
 * Never touches pairing info, AssetStore secrets, preferences, or `appData`.
 */
export async function scanLocalStorage(context: common.Context | undefined): Promise<LocalStorageSummary> {
  const scanned: LocalStorageCounts = emptyLocalStorageCounts();

  if (context) {
    const cacheDir = context.cacheDir || '';
    for (const name of await listDirSafe(cacheDir)) {
      const kind = classifyLocalCacheEntry(name);
      addLocalStorageCount(scanned, kind, await entrySizeAsync(cacheDir + '/' + name));
    }
    const tempDir = context.tempDir || '';
    for (const name of await listDirSafe(tempDir)) {
      const kind = classifyLocalTempEntry(name);
      addLocalStorageCount(scanned, kind, await entrySizeAsync(tempDir + '/' + name));
    }
    const filesDir = context.filesDir || '';
    if (filesDir) {
      addLocalStorageCount(scanned, 'appData', await entrySizeAsync(filesDir));
    }
  }

  let bundleDataBytes = -1;
  let bundleCacheBytes = -1;
  try {
    const stats = await storageStatistics.getCurrentBundleStats();
    bundleDataBytes = Math.max(0, Number(stats.dataSize) || 0);
    bundleCacheBytes = Math.max(0, Number(stats.cacheSize) || 0);
  } catch (_) {
    // Fallback strictly to directory scan totals if storageStatistics is unavailable.
  }

  return buildLocalStorageSummary(scanned, bundleDataBytes, bundleCacheBytes);
}

/**
 * Clears one clearable cache category from the local sandbox (`cacheDir` / `tempDir`).
 * Refuses to touch `appData` (settings, pairing credentials, local databases).
 */
export async function clearLocalStorageBucket(
  context: common.Context | undefined,
  kind: LocalStorageKind
): Promise<boolean> {
  if (!context || kind === 'appData') return false;
  const cacheDir = context.cacheDir || '';
  for (const name of await listDirSafe(cacheDir)) {
    if (classifyLocalCacheEntry(name) === kind) {
      const target = cacheDir + '/' + name;
      if (kind === 'other') {
        await removeEntryRecursive(target);
      } else {
        try {
          const st = await fileIo.stat(target);
          if (st.isDirectory()) await clearDirectoryContents(target);
          else await fileIo.unlink(target);
        } catch (_) {
          await removeEntryRecursive(target);
        }
      }
    }
  }
  if (kind === 'feishuMedia' || kind === 'other') {
    const tempDir = context.tempDir || '';
    for (const name of await listDirSafe(tempDir)) {
      if (classifyLocalTempEntry(name) === kind) {
        await removeEntryRecursive(tempDir + '/' + name);
      }
    }
  }
  return true;
}

/** Clears all 7 clearable cache buckets while strictly preserving `appData`. */
export async function clearAllLocalStorageCaches(context: common.Context | undefined): Promise<boolean> {
  if (!context) return false;
  for (const kind of CLEARABLE_LOCAL_STORAGE_KINDS) {
    await clearLocalStorageBucket(context, kind);
  }
  return true;
}
