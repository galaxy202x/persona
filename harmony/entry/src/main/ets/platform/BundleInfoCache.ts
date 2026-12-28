import { bundleManager } from '@kit.AbilityKit';

export interface BundleInfoReader {
  getSync: (flags: number) => bundleManager.BundleInfo;
  getAsync?: (flags: number) => Promise<bundleManager.BundleInfo>;
}

const defaultReader: BundleInfoReader = {
  getSync: (flags: number): bundleManager.BundleInfo => bundleManager.getBundleInfoForSelfSync(flags),
  getAsync: (flags: number): Promise<bundleManager.BundleInfo> => bundleManager.getBundleInfoForSelf(flags)
};

let activeReader: BundleInfoReader = defaultReader;
let cachedDefault: bundleManager.BundleInfo | undefined = undefined;
let cachedWithApp: bundleManager.BundleInfo | undefined = undefined;
let pendingDefault: Promise<bundleManager.BundleInfo | undefined> | undefined = undefined;
let pendingWithApp: Promise<bundleManager.BundleInfo | undefined> | undefined = undefined;
let cacheGeneration: number = 0;

function defaultFlag(): number {
  return bundleManager.BundleFlag?.GET_BUNDLE_INFO_DEFAULT ?? 0;
}

function withAppFlag(): number {
  return bundleManager.BundleFlag?.GET_BUNDLE_INFO_WITH_APPLICATION ?? 1;
}

/**
 * Returns process-cached self BundleInfo.
 * Bundle metadata (name, versionName, versionCode, appInfo.debug) is immutable
 * for the lifetime of a process; caching avoids repeated synchronous BMS IPC.
 * Failures are never cached so a transient early call can recover on retry.
 */
export function getCachedBundleInfo(withApplication: boolean = false): bundleManager.BundleInfo | undefined {
  if (withApplication) {
    if (cachedWithApp) return cachedWithApp;
    try {
      const info = activeReader.getSync(withAppFlag());
      if (info && typeof info === 'object') {
        cachedWithApp = info;
        if (!cachedDefault) cachedDefault = info;
        return info;
      }
    } catch (_) {
      return undefined;
    }
    return undefined;
  }
  if (cachedDefault) return cachedDefault;
  if (cachedWithApp) {
    cachedDefault = cachedWithApp;
    return cachedDefault;
  }
  try {
    const info = activeReader.getSync(defaultFlag());
    if (info && typeof info === 'object') {
      cachedDefault = info;
      return info;
    }
  } catch (_) {
    return undefined;
  }
  return undefined;
}

/**
 * Async process-cached self BundleInfo with in-flight promise coalescing.
 * Falls back to the cached sync reader if the async SDK binding is unavailable.
 */
export async function getCachedBundleInfoAsync(
  withApplication: boolean = false
): Promise<bundleManager.BundleInfo | undefined> {
  if (withApplication && cachedWithApp) return cachedWithApp;
  if (!withApplication && (cachedDefault || cachedWithApp)) return cachedDefault || cachedWithApp;

  if (withApplication && pendingWithApp) return pendingWithApp;
  if (!withApplication && pendingDefault) return pendingDefault;
  if (!withApplication && pendingWithApp) return pendingWithApp;

  const gen = cacheGeneration;
  const run = async (): Promise<bundleManager.BundleInfo | undefined> => {
    try {
      const flag = withApplication ? withAppFlag() : defaultFlag();
      const info = typeof activeReader.getAsync === 'function'
        ? await activeReader.getAsync(flag)
        : activeReader.getSync(flag);
      if (gen !== cacheGeneration) return info && typeof info === 'object' ? info : undefined;
      if (info && typeof info === 'object') {
        if (withApplication) {
          cachedWithApp = info;
          if (!cachedDefault) cachedDefault = info;
        } else {
          cachedDefault = info;
        }
        return info;
      }
    } catch (_) {
      return undefined;
    }
    return undefined;
  };

  const task = run();
  if (withApplication) {
    pendingWithApp = task;
    try {
      return await task;
    } finally {
      if (pendingWithApp === task) pendingWithApp = undefined;
    }
  } else {
    pendingDefault = task;
    try {
      return await task;
    } finally {
      if (pendingDefault === task) pendingDefault = undefined;
    }
  }
}

export function getCachedBundleName(fallback: string = ''): string {
  const info = getCachedBundleInfo(false);
  return typeof info?.name === 'string' && info.name ? info.name : fallback;
}

export function getCachedVersionName(fallback: string = ''): string {
  const info = getCachedBundleInfo(false);
  return typeof info?.versionName === 'string' && info.versionName ? info.versionName : fallback;
}

export function getCachedVersionCode(): number {
  const info = getCachedBundleInfo(false);
  const code = info?.versionCode;
  return typeof code === 'number' && Number.isFinite(code) && code > 0 ? code : 0;
}

export function isDebugBundle(): boolean {
  const info = getCachedBundleInfo(true);
  return info?.appInfo?.debug === true;
}

export function setBundleInfoReaderForTest(reader?: BundleInfoReader): void {
  activeReader = reader || defaultReader;
  resetBundleInfoCacheForTest();
}

export function resetBundleInfoCacheForTest(): void {
  cacheGeneration++;
  cachedDefault = undefined;
  cachedWithApp = undefined;
  pendingDefault = undefined;
  pendingWithApp = undefined;
}
