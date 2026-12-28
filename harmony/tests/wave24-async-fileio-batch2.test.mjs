import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const CONVERTED_FILES = [
  'components/AudioFileView.ets',
  'components/InboxWorkspacePage.ets',
  'components/ImageAnnotationEditor.ets',
  'platform/LocalStorageScanner.ets',
  'platform/ShareForwardImages.ets',
  'platform/NativePreview.ets'
];

const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
const readEts = (rel) => readFileSync(new URL(rel, etsRoot), 'utf8');

test('Wave 24 batch 2 converted files contain zero fileIo.*Sync or fs.*Sync calls', () => {
  const syncPattern = /\b(?:fileIo|fs)\.[A-Za-z0-9_]*Sync\b/g;
  for (const rel of CONVERTED_FILES) {
    const src = readEts(rel);
    const matches = src.match(syncPattern) || [];
    assert.deepEqual(matches, [], `${rel} still contains sync file I/O: ${matches.join(', ')}`);
  }
});

test('Wave 24 batch 2 isolates every fileIo.close() inside try/catch so cleanup never masks primary errors', () => {
  for (const rel of CONVERTED_FILES) {
    const src = readEts(rel);
    const closeCalls = src.match(/fileIo\.close\s*\(/g) || [];
    const guardedCalls = src.match(/try\s*\{\s*await\s+fileIo\.close\s*\([^)]*\);\s*\}\s*catch\s*\(/g) || [];
    assert.equal(
      guardedCalls.length,
      closeCalls.length,
      `${rel} has unguarded fileIo.close() calls (${guardedCalls.length} guarded vs ${closeCalls.length} total)`
    );
  }
});

test('Wave 24 batch 2 LocalStorageScanner helpers are async and callers handle async clearImagePreviews', () => {
  const scanner = readEts('platform/LocalStorageScanner.ets');
  assert.equal(/entrySizeSync/.test(scanner), false);
  for (const fn of ['entrySizeAsync', 'listDirSafe', 'removeEntryRecursive', 'clearDirectoryContents']) {
    assert.match(scanner, new RegExp(`async function ${fn}\\b`), `LocalStorageScanner missing async ${fn}`);
  }
  const controller = readEts('models/ClientConnectionController.ets');
  assert.match(controller, /await clearImagePreviews\(/);
  const clientModel = readEts('models/ClientModel.ets');
  assert.match(clientModel, /Promise\.resolve\(clearImagePreviews\(/);
  assert.match(clientModel, /\.catch\(\(\):\s*void\s*=>\s*\{\s*\}\)/);
});

const ioState = {
  dirs: new Set(),
  files: new Map(),
  bundleStats: { dataSize: -1, cacheSize: -1 },
  writeMode: 'full',
  closeErr: null,
  unlinkErr: null,
  closed: [],
  unlinked: [],
  yieldCount: 0,
  uuidSeq: 0,
  opened: [],
  shown: []
};

globalThis.__w24 = ioState;
globalThis.canIUse = () => true;
globalThis.RenderingContextSettings = class RenderingContextSettings {
  constructor(antialias) { this.antialias = antialias; }
};
globalThis.OffscreenCanvasRenderingContext2D = class OffscreenCanvasRenderingContext2D {
  constructor(w, h) { this.width = w; this.height = h; this.fillStyle = ''; this.font = ''; }
  fillRect() {}
  fillText() {}
  measureText(t) { return { width: t.length * 10 }; }
  drawImage() {}
  getPixelMap() { return { async release() {} }; }
};

const asyncYield = async () => {
  ioState.yieldCount++;
  await Promise.resolve();
};

const stubModules = new Map([
  ['@kit.ArkUI', 'export const LengthMetricsUnit = { PX: 1 };'],
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.BasicServicesKit', 'export class BusinessError extends Error {}'],
  ['@kit.ArkTS', `
    const s = globalThis.__w24;
    export const util = {
      generateRandomUUID() { return '44444444-4444-4444-8444-' + String(++s.uuidSeq).padStart(12, '0'); },
      Base64Helper: class Base64Helper { decodeSync() { return new Uint8Array([1, 2, 3, 4]); } }
    };
  `],
  ['@kit.CoreFileKit', `
    const s = globalThis.__w24;
    const tick = async () => { s.yieldCount++; await Promise.resolve(); };
    const enoent = () => Object.assign(new Error('ENOENT'), { code: 13900002 });
    const listChildren = (dir) => {
      const prefix = dir + '/';
      const out = new Set();
      for (const k of [...s.dirs, ...s.files.keys()]) {
        if (!k.startsWith(prefix)) continue;
        const rest = k.slice(prefix.length);
        if (!rest) continue;
        out.add(rest.split('/')[0]);
      }
      return [...out];
    };
    export const fileIo = {
      OpenMode: { CREATE: 1, WRITE_ONLY: 2, TRUNC: 4, NOFOLLOW: 8 },
      async access(p) { await tick(); return s.dirs.has(p) || s.files.has(p); },
      async mkdir(p) { await tick(); s.dirs.add(p); },
      async listFile(p) {
        await tick();
        if (!s.dirs.has(p)) throw enoent();
        return listChildren(p);
      },
      async lstat(p) {
        await tick();
        if (!s.dirs.has(p) && !s.files.has(p)) throw enoent();
        return { isSymbolicLink: () => false, isDirectory: () => s.dirs.has(p) };
      },
      async stat(p) {
        await tick();
        if (s.dirs.has(p)) return { isDirectory: () => true, size: 0, mtime: Math.floor(Date.now() / 1000) };
        if (s.files.has(p)) {
          const entry = s.files.get(p);
          return { isDirectory: () => false, size: entry.size ?? entry.data?.byteLength ?? 0, mtime: entry.mtime ?? Math.floor(Date.now() / 1000) };
        }
        throw enoent();
      },
      async open(p) { await tick(); s.files.set(p, { data: new ArrayBuffer(0), size: 0 }); return { fd: p }; },
      async write(fd, data) {
        await tick();
        if (s.writeMode === 'throw') throw new Error('primary_write_failed');
        if (s.writeMode === 'short') return 1;
        s.files.set(fd, { data, size: data.byteLength, mtime: Math.floor(Date.now() / 1000) });
        return data.byteLength;
      },
      async close(fileOrFd) {
        await tick();
        s.closed.push(typeof fileOrFd === 'object' ? fileOrFd.fd : fileOrFd);
        if (s.closeErr) throw s.closeErr;
      },
      async unlink(p) {
        await tick();
        s.unlinked.push(p);
        if (s.unlinkErr) throw s.unlinkErr;
        if (!s.files.has(p)) throw enoent();
        s.files.delete(p);
      },
      async rmdir(p) {
        await tick();
        if (!s.dirs.has(p)) throw enoent();
        s.dirs.delete(p);
      }
    };
    export const fileUri = { getUriFromPath(p) { return 'file://' + p; } };
    export const storageStatistics = {
      async getCurrentBundleStats() { return s.bundleStats; }
    };
  `],
  ['@kit.PreviewKit', `
    const s = globalThis.__w24;
    export const filePreview = {
      async canPreview() { return true; },
      async openPreview(_ctx, info, idx) { s.opened.push({ info, idx }); },
      async closePreview() {}
    };
  `],
  ['@kit.ImageKit', `
    export const image = {
      createImagePacker() {
        return {
          async packToData() { return new Uint8Array([137, 80, 78, 71]).buffer; },
          async release() {}
        };
      }
    };
  `],
  ['@kit.ShareKit', `
    const s = globalThis.__w24;
    export const systemShare = {
      SharedData: class SharedData {
        constructor(first) { this.records = [first]; }
        addRecord(rec) { this.records.push(rec); }
      },
      ShareController: class ShareController {
        constructor(data) { this.data = data; }
        async show() { s.shown.push(this.data.records); }
      }
    };
  `],
  ['@kit.ArkData', 'export const uniformTypeDescriptor = { UniformDataType: { PNG: "general.png" } };'],
  ['../design/Strings', 'export const tr = (k) => k;'],
  ['../models/Wire', 'export const Wire = { text: (o, k) => (typeof o?.[k] === "string" ? o[k] : "") };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubModules.has(specifier)) return { url: 'w24:' + specifier, shortCircuit: true };
    if (specifier.startsWith('.') && context.parentURL && !context.parentURL.startsWith('w24:')) {
      for (const ext of ['.ts', '.ets']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('w24:')) {
      return { format: 'module', shortCircuit: true, source: stubModules.get(url.slice('w24:'.length)) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { scanLocalStorage, clearLocalStorageBucket, clearAllLocalStorageCaches } = await import('../entry/src/main/ets/platform/LocalStorageScanner.ets');
const { shareForwardImages } = await import('../entry/src/main/ets/platform/ShareForwardImages.ets');
const { clearImagePreviews, previewMessageImage, previewMessageImageGallery, previewDocument } = await import('../entry/src/main/ets/platform/NativePreview.ets');

function resetIo() {
  ioState.dirs.clear();
  ioState.files.clear();
  ioState.bundleStats = { dataSize: -1, cacheSize: -1 };
  ioState.writeMode = 'full';
  ioState.closeErr = null;
  ioState.unlinkErr = null;
  ioState.closed = [];
  ioState.unlinked = [];
  ioState.yieldCount = 0;
  ioState.uuidSeq = 0;
  ioState.opened = [];
  ioState.shown = [];
}

test('LocalStorageScanner scans recursively and clears caches asynchronously while preserving appData', async () => {
  resetIo();
  const ctx = { cacheDir: '/cache', tempDir: '/temp', filesDir: '/files' };
  ioState.dirs.add('/cache');
  ioState.dirs.add('/cache/message-images');
  ioState.dirs.add('/cache/message-images/hub-1');
  ioState.dirs.add('/cache/message-images/hub-1/nested');
  ioState.files.set('/cache/message-images/hub-1/nested/pic.png', { size: 42 });
  ioState.dirs.add('/files');
  ioState.files.set('/files/pairing.json', { size: 128 });
  // Deep chain past depth > 12 must stop cleanly without infinite recursion.
  let deep = '/cache/deep-misc';
  ioState.dirs.add(deep);
  for (let i = 0; i <= 14; i++) {
    deep += `/d${i}`;
    ioState.dirs.add(deep);
  }
  ioState.files.set(deep + '/ignored.bin', { size: 999 });

  const summary = await scanLocalStorage(ctx);
  assert.ok(ioState.yieldCount > 5, 'recursive scan must yield via async fileIo awaits');
  assert.equal(summary.buckets.find((b) => b.meta.kind === 'chatImages')?.bytes, 42);
  assert.equal(summary.buckets.find((b) => b.meta.kind === 'appData')?.bytes, 128);
  assert.equal(summary.buckets.find((b) => b.meta.kind === 'other')?.bytes, 0, 'entries past depth 12 are capped');

  assert.equal(await clearLocalStorageBucket(ctx, 'appData'), false);
  assert.equal(ioState.files.has('/files/pairing.json'), true, 'appData must never be cleared');

  assert.equal(await clearLocalStorageBucket(ctx, 'chatImages'), true);
  assert.equal(ioState.files.has('/cache/message-images/hub-1/nested/pic.png'), false);
  assert.equal(ioState.dirs.has('/cache/message-images/hub-1'), false);
  assert.equal(ioState.dirs.has('/cache/message-images'), true, 'named bucket dir stays intact while contents clear');
  assert.equal(ioState.files.has('/files/pairing.json'), true);

  assert.equal(await clearAllLocalStorageCaches(ctx), true);
  assert.equal(ioState.files.has('/files/pairing.json'), true, 'clearAll must preserve appData');
  await asyncYield();
});

test('ShareForwardImages and NativePreview isolate close() failures so primary write errors are never masked', async () => {
  const data = new Uint8Array([1, 2, 3, 4]).buffer;

  // ShareForwardImages: write throws primary error while close() and unlink() also throw.
  resetIo();
  ioState.writeMode = 'throw';
  ioState.closeErr = new Error('close_cleanup_failed');
  ioState.unlinkErr = new Error('unlink_cleanup_failed');
  await assert.rejects(
    () => shareForwardImages({ cacheDir: '/cache' }, { refs: [{ msg: 'm1', author: 'A', text: 'Hi' }], images: [] }, () => true),
    /primary_write_failed/
  );
  assert.equal(ioState.closed.length, 1);

  // NativePreview.previewMessageImage
  resetIo();
  ioState.writeMode = 'throw';
  ioState.closeErr = new Error('close_cleanup_failed');
  await assert.rejects(
    () => previewMessageImage({ cacheDir: '/cache' }, 'hub-1', data, 'image/png', () => true),
    /primary_write_failed/
  );
  assert.equal(ioState.closed.length, 1);
  assert.equal(ioState.files.size, 0);

  // NativePreview.previewMessageImageGallery
  resetIo();
  ioState.writeMode = 'short';
  ioState.closeErr = new Error('close_cleanup_failed');
  const img = {
    source: { key: 'k1', itemId: 'i1', remotePath: '', target: 't1' },
    target: 't1', scope: 's1', generation: 1, hub: 'hub-1', data, mime: 'image/png'
  };
  await assert.rejects(
    () => previewMessageImageGallery({ cacheDir: '/cache' }, 'hub-1', [img], 0, () => true),
    /preview_unavailable/
  );
  assert.equal(ioState.closed.length, 1);
  assert.equal(ioState.files.size, 0);

  // NativePreview.previewDocument
  resetIo();
  ioState.writeMode = 'throw';
  ioState.closeErr = new Error('close_cleanup_failed');
  await assert.rejects(
    () => previewDocument({ cacheDir: '/cache' }, 'hub-1', data, 'notes.pdf', 'application/pdf', () => true),
    /primary_write_failed/
  );
  assert.equal(ioState.closed.length, 1);
  assert.equal(ioState.files.size, 0);

  // NativePreview.clearImagePreviews returns a Promise and cleans up asynchronously.
  resetIo();
  const dir = '/cache/message-images/hub-1';
  ioState.dirs.add(dir);
  ioState.files.set(dir + '/11111111-1111-4111-8111-000000000001.png', { data, size: 4 });
  const promise = clearImagePreviews({ cacheDir: '/cache' }, 'hub-1');
  assert.equal(typeof promise.then, 'function');
  await promise;
  assert.equal(ioState.files.size, 0);
  assert.equal(ioState.dirs.has(dir), false);
});
