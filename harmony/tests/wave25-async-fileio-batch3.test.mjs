import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { fileURLToPath } from 'node:url';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const harmonyRoot = path.resolve(__dirname, '..');
const etsRoot = path.join(harmonyRoot, 'entry', 'src', 'main', 'ets');

const CONVERTED_FILES = [
  'entrybackupability/EntryBackupAbility.ets',
  'platform/CredentialVault.ets',
  'platform/MarkdownRenderQueue.ets',
  'models/DeviceLook.ets',
  'models/ChatAttachments.ets',
  'models/NewAgentAttachments.ets',
  'platform/NativePhoneToolsExtended.ets',
  'platform/NativeVisionTools.ets',
  'platform/MessageThumbnailCache.ets',
  'components/SessionTools.ets',
  'platform/WorkspaceFileIO.ets',
  'platform/ShareFileAccess.ets',
  'platform/NativeRecording.ets'
];

const UPDATED_CALLERS = [
  'components/Conversation.ets',
  'components/TranscriptImage.ets',
  'components/ConversationPhotoViewer.ets'
];

// All 275 main-thread fileIo.*Sync calls across HarmonyOS have been eliminated (0 retained).
const RETAINED_SYNC_FILES = new Map([]);

const WAVE23_24_FILES = new Set([
  'WebPublishPage.ets', 'ExtensionPage.ets', 'HealthWorkspacePage.ets',
  'SettingsV2Subpages.ets', 'ArchivePreviewView.ets', 'RemoteDocumentPage.ets',
  'HealthReadOnlyHistorySection.ets', 'ChatExportSheet.ets',
  'AudioFileView.ets', 'InboxWorkspacePage.ets', 'ImageAnnotationEditor.ets',
  'LocalStorageScanner.ets', 'ShareForwardImages.ets', 'NativePreview.ets'
]);

function readEts(relPath) {
  return fs.readFileSync(path.join(etsRoot, relPath), 'utf8');
}

function walkFiles(dir, out = []) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) walkFiles(full, out);
    else if (entry.name.endsWith('.ets') || entry.name.endsWith('.ts')) out.push(full);
  }
  return out;
}

const syncCallRe = /\b(fileIo|fs)\.[a-zA-Z0-9_]*Sync\b/g;

test('wave 25 eliminates all fileIo/fs *Sync calls in the 9 converted files and 3 updated callers', () => {
  for (const rel of [...CONVERTED_FILES, ...UPDATED_CALLERS]) {
    const src = readEts(rel);
    const hits = src.match(syncCallRe) || [];
    assert.deepEqual(hits, [], `${rel} still contains sync fileIo/fs calls: ${hits.join(', ')}`);
  }

  // Verify global remainder outside Wave 23/24 matches only the two explicitly retained files
  const remaining = new Map();
  for (const full of walkFiles(etsRoot)) {
    const base = path.basename(full);
    if (WAVE23_24_FILES.has(base)) continue;
    const rel = path.relative(etsRoot, full).replace(/\\/g, '/');
    const hits = fs.readFileSync(full, 'utf8').match(syncCallRe) || [];
    if (hits.length > 0) remaining.set(rel, hits.length);
  }
  assert.deepEqual(
    Object.fromEntries([...remaining.entries()].sort()),
    Object.fromEntries([...RETAINED_SYNC_FILES.entries()].sort())
  );
});

test('wave 25 isolates close() cleanup, eliminates TOCTOU stat->open, and fences state across await', () => {
  const backup = readEts('entrybackupability/EntryBackupAbility.ets');
  assert.match(backup, /private async readManifestSafely[\s\S]*await fileIo\.open\(targetPath, fileIo\.OpenMode\.READ_ONLY\)[\s\S]*await fileIo\.stat\(file\.fd\)[\s\S]*await fileIo\.read\(file\.fd/);
  assert.match(backup, /finally \{\s*if \(file !== undefined\) \{\s*try \{\s*await fileIo\.close\(file\);\s*\} catch \([^)]+\) \{[^}]+\}/);
  assert.match(backup, /await this\.writeFileAtomically\(targetPath, tmpPath, exported\.json\)/);
  assert.match(backup, /await this\.cleanupTempFiles\(\)/);

  const vault = readEts('platform/CredentialVault.ets');
  assert.match(vault, /private async readEpochFile[\s\S]*await fileIo\.open\(epochPath, fileIo\.OpenMode\.READ_ONLY \| fileIo\.OpenMode\.NOFOLLOW\)[\s\S]*await fileIo\.stat\(file\.fd\)/);
  assert.match(vault, /private async nextLockEpoch[\s\S]*try \{ await fileIo\.close\(tmp\); \} catch \([^)]+\) \{[^}]+\}[\s\S]*try \{ await fileIo\.close\(dirFile\); \} catch \([^)]+\) \{[^}]+\}/);
  assert.doesNotMatch(vault, /fileIo\.access/);

  const md = readEts('platform/MarkdownRenderQueue.ets');
  assert.match(md, /const openedStat = await fileIo\.stat\(file\.fd\)/);
  assert.match(md, /const disk = await this\.readDiskCache\(key, kind\);\s*if \(handle\?\.cancelled\) throw new Error\('render_cancelled'\);/);
  assert.match(md, /try \{ await fileIo\.close\(pngFile\); \} catch \([^)]+\) \{[^}]+\}/);
  assert.match(md, /try \{ await fileIo\.close\(metaFile\); \} catch \([^)]+\) \{[^}]+\}/);

  const attachments = readEts('models/ChatAttachments.ets');
  assert.doesNotMatch(attachments, /const info = fileIo\.stat(?:Sync)?\(uri\)/);
  assert.match(attachments, /private async copyIntoSandbox[\s\S]*const input = await fileIo\.open\(source, fileIo\.OpenMode\.READ_ONLY\)[\s\S]*const info = await fileIo\.stat\(input\.fd\)/);
  assert.match(attachments, /try \{ await fileIo\.close\(outputFd\); \} catch \([^)]+\) \{[^}]+\}\s*\}\s*try \{ await fileIo\.close\(input\.fd\); \} catch \([^)]+\) \{[^}]+\}/);
  assert.match(attachments, /private async readSandboxFile[\s\S]*const file = await fileIo\.open\(path, fileIo\.OpenMode\.READ_ONLY\)[\s\S]*const stat = await fileIo\.stat\(file\.fd\)/);

  const newAgent = readEts('models/NewAgentAttachments.ets');
  assert.match(newAgent, /async function readUriBytes[\s\S]*try \{ await fileIo\.close\(file\); \} catch \(_\) \{\}/);
  assert.equal((newAgent.match(/await readUriBytes\([^)]+\);\s*if \(epoch !== this\.sessionEpoch\) return;/g) || []).length, 2);

  const look = readEts('models/DeviceLook.ets');
  assert.match(look, /private async cachedSize[\s\S]*await fileIo\.stat\(path\)/);
  assert.match(look, /private async pruneCache[\s\S]*await fileIo\.listFile\(path\)[\s\S]*await fileIo\.rmdir\(path\)/);
  assert.match(look, /const startRevision = this\.bindRevision;[\s\S]*await this\.cachedSize\(path\)[\s\S]*this\.bindRevision !== startRevision/);

  const conv = readEts('components/Conversation.ets');
  assert.match(conv, /const bytes = await this\.attachments\.readAttachmentBytes\(id\);[\s\S]*this\.model\.target\(\) !== t/);
  const img = readEts('components/TranscriptImage.ets');
  assert.match(img, /const thumbnail = path \? await readThumbnail\(path\) : undefined;[\s\S]*this\.activityVisit !== activityVisit/);
  const viewer = readEts('components/ConversationPhotoViewer.ets');
  assert.match(viewer, /const saved = await this\.cached\(entry\);\s*if \(!valid\(\)\) return;/);
});

test('runtime: MessageThumbnailCache.readThumbnail is async, opens before stat(fd), and isolates close errors', async () => {
  const ops = [];
  const sample = new Uint8Array([1, 2, 3, 4]);
  globalThis.__w25Thumb = {
    OpenMode: { READ_ONLY: 0 },
    async open(p) { ops.push(['open', p]); return { fd: 7 }; },
    async stat(fd) { ops.push(['stat', fd]); return { size: sample.byteLength }; },
    async read(fd, buf) { ops.push(['read', fd]); new Uint8Array(buf).set(sample); return sample.byteLength; },
    async close(fd) { ops.push(['close', fd]); throw new Error('close_boom'); }
  };
  const hooks = registerHooks({
    resolve(specifier, ctx, next) {
      if (new URL(ctx.parentURL || 'file:///').pathname.endsWith('/MessageThumbnailCache.ets') && ['@kit.AbilityKit', '@kit.ArkTS', '@kit.CryptoArchitectureKit', '@kit.CoreFileKit'].includes(specifier)) {
        return { url: 'w25t:' + specifier, shortCircuit: true };
      }
      if (new URL(ctx.parentURL || 'file:///').pathname.endsWith('/MessageThumbnailCache.ets') && specifier === '../core/AttachmentTypes') {
        return { url: new URL('../core/AttachmentTypes.ts', ctx.parentURL).href, shortCircuit: true };
      }
      return next(specifier, ctx);
    },
    load(url, ctx, next) {
      if (url.startsWith('w25t:')) {
        const s = url.slice(5);
        const src = s === '@kit.CoreFileKit'
          ? 'export const fileIo = globalThis.__w25Thumb;'
          : s === '@kit.AbilityKit' ? 'export const common = {};'
          : s === '@kit.ArkTS' ? 'export const util = {};'
          : 'export const cryptoFramework = {};';
        return { format: 'module', shortCircuit: true, source: src };
      }
      if (url.startsWith('file:') && /\.(?:ets|ts)$/.test(new URL(url).pathname)) {
        return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(fs.readFileSync(fileURLToPath(url), 'utf8')) };
      }
      return next(url, ctx);
    }
  });
  try {
    const { readThumbnail } = await import('../entry/src/main/ets/platform/MessageThumbnailCache.ets?w25');
    assert.equal(await readThumbnail(''), undefined);
    assert.deepEqual(ops, []);
    const got = await readThumbnail('/cache/thumb.img');
    assert.deepEqual(new Uint8Array(got), sample);
    assert.deepEqual(ops, [['open', '/cache/thumb.img'], ['stat', 7], ['read', 7], ['close', 7]]);
  } finally {
    hooks.deregister();
    delete globalThis.__w25Thumb;
  }
});

test('runtime: MarkdownRenderQueue guards TOCTOU file growth and handle cancellation across await', async () => {
  let statCalls = 0;
  let cancelHandle;
  globalThis.__w25Md = {
    files: new Map(),
    OpenMode: { READ_ONLY: 0, CREATE: 1, WRITE_ONLY: 2, TRUNC: 4 },
    async readText(p) {
      const v = this.files.get(p);
      if (typeof v !== 'string') throw new Error('missing');
      return v;
    },
    async stat(target) {
      statCalls++;
      if (typeof target === 'string') return { size: 100 }; // preflight sees small PNG
      return { size: 17 * 1024 * 1024 }; // opened fd grew past 16 MiB cap (TOCTOU)
    },
    async open(p) {
      if (cancelHandle) cancelHandle.cancel();
      return { fd: 11 };
    },
    async read() { throw new Error('must_not_read_oversized_fd'); },
    async close() { throw new Error('close_error_must_be_isolated'); }
  };
  const stubs = {
    '@kit.AbilityKit': 'export const common = {}; export const AbilityConstant = { MemoryLevel: {} };',
    '@kit.CoreFileKit': 'export const fileIo = globalThis.__w25Md;',
    '@kit.ArkTS': 'export const util = { Base64Helper: class { encodeToStringSync(a){ return Buffer.from(a).toString("base64"); } decodeSync(s){ return new Uint8Array(Buffer.from(s,"base64")); } } };',
    '@kit.ImageKit': 'export const image = {};'
  };
  const hooks = registerHooks({
    resolve(specifier, ctx, next) {
      if (Object.prototype.hasOwnProperty.call(stubs, specifier)) {
        return { url: 'w25m:' + specifier, shortCircuit: true };
      }
      if (specifier === './NativeMemoryOptimizer') return { url: 'w25m:opt', shortCircuit: true };
      if (specifier === './NativeEnvironment') return { url: 'w25m:env', shortCircuit: true };
      if (ctx.parentURL?.startsWith('file:') && /\.(?:ets|ts)$/.test(new URL(ctx.parentURL).pathname) && specifier.startsWith('.')) {
        const base = new URL(specifier + '.ts', ctx.parentURL);
        if (fs.existsSync(base)) return { url: base.href, shortCircuit: true };
      }
      return next(specifier, ctx);
    },
    load(url, ctx, next) {
      if (url.startsWith('w25m:')) {
        const k = url.slice(5);
        const src = k === 'opt'
          ? 'export const nativeMemoryOptimizer = { addTrimListener() { return () => {}; } };'
          : k === 'env' ? 'export const nativeEnvironment = { activePaneCount: 1 };' : stubs[k];
        return { format: 'module', shortCircuit: true, source: src };
      }
      if (url.startsWith('file:') && /\.(?:ets|ts)$/.test(new URL(url).pathname)) {
        return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(fs.readFileSync(fileURLToPath(url), 'utf8')) };
      }
      return next(url, ctx);
    }
  });
  try {
    const { renderCacheKey } = await import('../entry/src/main/ets/core/MarkdownRenderCache.ts');
    const { MarkdownRenderQueue, createMarkdownRenderCancelHandle } = await import('../entry/src/main/ets/platform/MarkdownRenderQueue.ets?w25');
    const q = new MarkdownRenderQueue();
    q.setCacheDir('/cache');
    const key = renderCacheKey('inlineMath', 'x^2', false, 14);
    globalThis.__w25Md.files.set(`/cache/markdown-render/${key}.json`, JSON.stringify({ widthVp: 10, heightVp: 10 }));
    assert.equal(await q.readDiskCache(key, 'inlineMath'), undefined);
    assert.equal(statCalls, 2, 'readDiskCache must re-stat opened fd after open()');

    cancelHandle = createMarkdownRenderCancelHandle();
    await assert.rejects(
      q.render('inlineMath', 'x^2', false, 14, undefined, cancelHandle),
      /render_cancelled/
    );
  } finally {
    hooks.deregister();
    delete globalThis.__w25Md;
  }
});

test('runtime: ChatAttachments.copyIntoSandbox isolates output close failure and still closes input fd', async () => {
  const events = [];
  const srcBytes = new Uint8Array([10, 20, 30, 40]);
  globalThis.__w25Ca = {
    files: new Map([['file://src/a.bin', srcBytes]]),
    OpenMode: { READ_ONLY: 0, WRITE_ONLY: 1, CREATE: 64, TRUNC: 512 },
    async stat(target) {
      if (typeof target === 'string') return { size: 0, isDirectory: () => true };
      return { size: srcBytes.byteLength };
    },
    async mkdir() {},
    async open(p, mode) {
      events.push(['open', p]);
      if (mode === 0) return { fd: 101 };
      return { fd: 202 };
    },
    async read(fd, buf, opts) {
      events.push(['read', fd]);
      const n = Math.min(opts.length, srcBytes.byteLength);
      new Uint8Array(buf).set(srcBytes.subarray(0, n));
      return n;
    },
    async write(fd, data, opts) {
      events.push(['write', fd]);
      return opts.length;
    },
    async close(fd) {
      events.push(['close', fd]);
      if (fd === 202) throw new Error('output_close_failed');
    },
    async unlink(p) { events.push(['unlink', p]); }
  };
  const stubs = {
    '@kit.AbilityKit': 'export const common = {}; export const wantConstant = { Flags: {} };',
    '@kit.ArkTS': 'export const util = { generateRandomUUID: () => "id", Base64Helper: class {}, TextEncoder: { create: () => ({ encodeInto: s => new TextEncoder().encode(s) }) } };',
    '@kit.BasicServicesKit': 'export class BusinessError extends Error {}',
    '@kit.ArkData': 'export const dataSharePredicates = {};',
    '@kit.CoreFileKit': 'export const fileIo = globalThis.__w25Ca; export const fileUri = { getUriFromPath: p => p }; export const picker = {};',
    '@kit.ImageKit': 'export const image = {};',
    '@kit.MediaLibraryKit': 'export const photoAccessHelper = {};',
    '../platform/HubTransport': 'export class HttpFailure extends Error {}',
    '../platform/LocalStore': 'export class LocalStore {}',
    '../design/Strings': 'export const tr = k => k;',
    './ChatDraftStore': 'export class DraftForwardImage { constructor(id = "", mime = "", data = "", item = "") { this.id = id; this.mime = mime; this.data = data; this.item = item; } }',
    './Wire': 'export class ImageLimits {} export class ResourceRow {} export const Wire = {};'
  };
  const hooks = registerHooks({
    resolve(specifier, ctx, next) {
      if (Object.prototype.hasOwnProperty.call(stubs, specifier)) {
        return { url: 'w25c:' + specifier, shortCircuit: true };
      }
      if (ctx.parentURL?.startsWith('file:') && new URL(ctx.parentURL).pathname.endsWith('/ChatAttachments.ets') && specifier.startsWith('../core/')) {
        return { url: new URL(specifier + '.ts', ctx.parentURL).href, shortCircuit: true };
      }
      return next(specifier, ctx);
    },
    load(url, ctx, next) {
      if (url.startsWith('w25c:')) {
        return { format: 'module', shortCircuit: true, source: stubs[url.slice(5)] };
      }
      if (url.startsWith('file:') && /\.(?:ets|ts)$/.test(new URL(url).pathname)) {
        const raw = fs.readFileSync(fileURLToPath(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
        return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw) };
      }
      return next(url, ctx);
    }
  });
  try {
    const { ChatAttachments } = await import('../entry/src/main/ets/models/ChatAttachments.ets?w25');
    const ca = new ChatAttachments();
    ca.storageDirectory = '/app/files/chat-attachments';
    const copied = await ca.copyIntoSandbox('file://src/a.bin', '/app/files/chat-attachments/12345678-1234-1234-1234-123456789abc.bin', 1024);
    assert.deepEqual(copied, { size: 4 });
    assert.ok(events.some(e => e[0] === 'close' && e[1] === 202));
    assert.ok(events.some(e => e[0] === 'close' && e[1] === 101), 'input fd must still be closed if output close throws');
  } finally {
    hooks.deregister();
    delete globalThis.__w25Ca;
  }
});

test('runtime: NewAgentAttachments aborts pickFiles cleanly if sessionEpoch advances during readUriBytes', async () => {
  let instance;
  let uploads = 0;
  globalThis.__w25Na = {
    OpenMode: { READ_ONLY: 0 },
    async open() { return { fd: 3 }; },
    async stat() { return { size: 4 }; },
    async read(_fd, buf) {
      instance.reset(); // bumps sessionEpoch while reading URI bytes
      new Uint8Array(buf).set([1, 2, 3, 4]);
      return 4;
    },
    async close() { throw new Error('close_err'); }
  };
  const stubs = {
    '@kit.ArkTS': 'export const util = { generateRandomUUID: () => "u1" };',
    '@kit.CoreFileKit': 'export const fileIo = globalThis.__w25Na; export const picker = { DocumentSelectOptions: class {}, DocumentViewPicker: class { async select() { return ["file:///doc.txt"]; } } };',
    '@kit.MediaLibraryKit': 'export const photoAccessHelper = {};',
    './ChatAttachments': 'export class ChatAttachments {} export class ChatImagePayload {}',
    './HubRepository': 'export const segment = s => s;',
    './Wire': 'export class ResourceRow {} export const Wire = {};',
    '../design/Strings': 'export const tr = k => k;'
  };
  const hooks = registerHooks({
    resolve(specifier, ctx, next) {
      if (Object.prototype.hasOwnProperty.call(stubs, specifier)) {
        return { url: 'w25n:' + specifier, shortCircuit: true };
      }
      if (ctx.parentURL?.startsWith('file:') && new URL(ctx.parentURL).pathname.endsWith('/NewAgentAttachments.ets') && specifier === '../core/NewAgentStart') {
        return { url: new URL(specifier + '.ts', ctx.parentURL).href, shortCircuit: true };
      }
      return next(specifier, ctx);
    },
    load(url, ctx, next) {
      if (url.startsWith('w25n:')) return { format: 'module', shortCircuit: true, source: stubs[url.slice(5)] };
      if (url.startsWith('file:') && /\.(?:ets|ts)$/.test(new URL(url).pathname)) {
        const raw = fs.readFileSync(fileURLToPath(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
        return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw) };
      }
      return next(url, ctx);
    }
  });
  try {
    const { NewAgentAttachments } = await import('../entry/src/main/ets/models/NewAgentAttachments.ets?w25');
    instance = new NewAgentAttachments();
    const owner = {
      scope: () => 's', connectionGeneration: () => 1, owns: () => true,
      repo: () => ({ upload: async () => { uploads++; return { path: '/x' }; } })
    };
    await instance.pickFiles(owner, 'm1', 'mk1', 'Mac');
    assert.equal(uploads, 0, 'stale pickFiles must not upload after sessionEpoch changes during readUriBytes');
    assert.equal(instance.files.length, 0);
  } finally {
    hooks.deregister();
    delete globalThis.__w25Na;
  }
});

test('NativeRecording.ets and ShareFileAccess.ets contain zero fileIo.*Sync calls and use async double-buffered playback and atomic async doc writes', () => {
  const rec = readEts('platform/NativeRecording.ets');
  const allSyncHits = rec.match(syncCallRe) || [];
  assert.deepEqual(allSyncHits, [], `Expected 0 sync calls in NativeRecording.ets, got ${allSyncHits.join(', ')}`);

  const shareAccess = readEts('platform/ShareFileAccess.ets');
  const shareSyncHits = shareAccess.match(syncCallRe) || [];
  assert.deepEqual(shareSyncHits, [], `Expected 0 sync calls in ShareFileAccess.ets, got ${shareSyncHits.join(', ')}`);

  // Verify async document writes and playback prefetch use async fileIo APIs and sanitize close/fsync catches
  assert.match(rec, /async initialize[\s\S]*await fileIo\.stat\(this\.directory\)[\s\S]*await fileIo\.mkdir\(this\.directory, true\)/);
  assert.match(rec, /private async ensureCapacity[\s\S]*await fileIo\.listFile\(this\.directory\)[\s\S]*await fileIo\.stat/);
  assert.match(rec, /async readMeetingPCM[\s\S]*await fileIo\.open[\s\S]*await fileIo\.stat\(file\.fd\)[\s\S]*await fileIo\.read\(file\.fd[\s\S]*cleanup:recording_pcm_close/);
  assert.match(rec, /private async syncAndCloseFd[\s\S]*await fileIo\.fsync\(fd\)[\s\S]*cleanup:recording_fsync[\s\S]*await fileIo\.close\(fd\)[\s\S]*cleanup:recording_close/);
  assert.match(rec, /async truncateTrailingAudio[\s\S]*typeof fileIo\.truncate === 'function'[\s\S]*await fileIo\.truncate/);
  assert.match(rec, /async forgetProfile[\s\S]*await fileIo\.listFile\(this\.directory\)[\s\S]*await fileIo\.readText\(path\)[\s\S]*await fileIo\.unlink\(ownedPath\)/);
  assert.match(rec, /private async runTranscription[\s\S]*await fileIo\.open\(path[\s\S]*await fileIo\.read\(input\.fd[\s\S]*cleanup:recording_asr_close/);
  assert.match(rec, /private async writeDocumentUnlocked[\s\S]*await fileIo\.open[\s\S]*await fileIo\.write[\s\S]*await fileIo\.fsync[\s\S]*await fileIo\.close[\s\S]*await fileIo\.rename/);
  assert.match(rec, /async loadRoom[\s\S]*await fileIo\.access[\s\S]*await fileIo\.readText/);
  assert.match(rec, /async playLocal[\s\S]*await fileIo\.read\(file\.fd, chunkBuf/);
  assert.doesNotMatch(rec, /fileIo\.truncateSync/);
});
