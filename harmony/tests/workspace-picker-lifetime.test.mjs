import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const root = new URL('../entry/src/main/ets/', import.meta.url);
const source = path => readFileSync(new URL(path, root), 'utf8');
const code = source('components/SessionTools.ets');
const adapter = new URL('platform/WorkspaceFileIO.ets', root);
registerHooks({
  resolve(id, context, next) {
    if (/\/(SessionWorkspace|FileTransfer|WorkspaceBrowser)\.ets$/.test(context.parentURL)) {
      if (['@kit.ArkTS', './ClientModel', './HubRepository', '../platform/HubTransport'].includes(id))
        return { url: 'picker-mocks:native', shortCircuit: true };
      if (id.startsWith('.')) return resolveArkTSImport(id, context.parentURL);
    }
    return next(id, context);
  },
  load(url, context, next) {
    if (url === 'picker-mocks:native') return { format: 'module', shortCircuit: true, source:
      'export class ClientModel {} export class HubTransport {} export class HttpFailure extends Error {} ' +
      'export const util={generateRandomUUID:()=>crypto.randomUUID()},segment=encodeURIComponent;' };
    if (url.endsWith('.ets')) return { format: 'module', shortCircuit: true,
      source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '')) };
    return next(url, context);
  }
});
const { SessionWorkspace } = await import('../entry/src/main/ets/models/SessionWorkspace.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { defaultZipFileName } = await import('../entry/src/main/ets/core/RemoteFileEdit.ts');
const until = (start, end) => code.slice(code.indexOf(start), code.indexOf(end, code.indexOf(start)));
const handlers = [
  until('const TRANSFER_LIMIT:', 'class FolderLayoutFrame'),
  until('class PickedFile {', '@ComponentV2'),
  'class Tools {',
  until('  private errorText(', '  private openEntry('),
  until('  private async compressPathsToCurrentFolder(', '  private confirmFileEdit('),
  until('  private async previewSelectedFile(', '  private async decodePreviewFrame('),
  until('  private async pickUpload(', '  private sizeText('),
  '}'
].join('\n');
// Both versions execute their own production handlers. Supply only the file provider, native picker and UI context.
const io = existsSync(adapter) ? readFileSync(adapter, 'utf8').replace(/^import .*$/gm, '').replace(/^export /gm, '') : '';
const createTools = new Function('fileIo', 'picker', 'filePreview', 'fileUri', 'Haptics', 'util', 'canIUse',
  'tr', 'trError', 'defaultZipFileName', 'toastCenter', stripTypeScriptTypes(io + '\n' + handlers) + '\nreturn Tools;');
const tick = () => new Promise(setImmediate);
const bytes = text => new TextEncoder().encode(text).buffer;
const target = 'memory:///chosen';
const input = 'memory:///selected%20%2B%20%F0%9F%93%84.pdf';
const first = '/repo/first.pdf';
const second = '/repo/second.doc';
const limit = 32 * 1024 * 1024;

function provider(state) {
  const handles = new Map();
  let next = 1;
  const methods = {
    open(uri, flags) {
      if (flags & 4) state.files.set(uri, Buffer.alloc(0));
      if (!state.files.has(uri)) state.files.set(uri, Buffer.alloc(0));
      const file = { fd: next++, uri, offset: 0 };
      handles.set(file.fd, file);
      state.opened++;
      return file;
    },
    stat(key) {
      if (typeof key === 'string' && key.startsWith('/cache')) return { size: 1 };
      const uri = typeof key === 'string' ? key : handles.get(key).uri;
      return { size: state.size ?? state.files.get(uri).length };
    },
    read(fd, buffer) {
      state.blocks.push(buffer.byteLength);
      const f = handles.get(fd), data = state.files.get(f.uri);
      const count = Math.min(buffer.byteLength, data.length - f.offset, state.readLimit);
      new Uint8Array(buffer).set(data.subarray(f.offset, f.offset + count));
      f.offset += count;
      return count;
    },
    write(fd, buffer) {
      state.blocks.push(buffer.byteLength);
      const f = handles.get(fd), data = state.files.get(f.uri);
      const count = Math.min(state.writeLimit, buffer.byteLength);
      const result = Buffer.alloc(Math.max(data.length, f.offset + count));
      data.copy(result);
      Buffer.from(buffer).copy(result, f.offset, 0, count);
      state.files.set(f.uri, result);
      f.offset += count;
      return count;
    },
    truncate(fd, length) { const f = handles.get(fd); state.files.set(f.uri, state.files.get(f.uri).subarray(0, length)); },
    close(handle) {
      assert.ok(handles.delete(typeof handle === 'number' ? handle : handle.fd), 'a descriptor is closed once');
      state.closed++;
    },
    listFile(dir) { return [...state.files.keys()].filter(k => k.startsWith(dir + '/')).map(k => k.split('/').at(-1)); },
    mkdir() {},
    unlink(path) { state.removed.push(path); state.files.delete(path); }
  };
  const api = { OpenMode: { READ_ONLY: 1, READ_WRITE: 2, TRUNC: 4, CREATE: 8, WRITE_ONLY: 16 } };
  for (const [name, method] of Object.entries(methods)) {
    const dispatch = args => {
      if (state.fail === name && name !== 'close' || name === 'write' && state.failAfterFirst && state.blocks.length) throw new Error('io_failed');
      if (name === 'write' && state.failWriteOnce && state.blocks.length >= state.failWriteOnce) {
        state.failWriteOnce = 0;
        throw new Error('io_failed');
      }
      if (name === 'unlink' && state.failUnlink) throw new Error('io_failed');
      const result = method(...args);
      if (state.fail === name || (name === 'close' && state.failClose)) throw new Error('io_failed');
      return result;
    };
    api[name + 'Sync'] = (...args) => { state.sync.push(name); return dispatch(args); };
    api[name] = async (...args) => {
      if (state.waitFor === name) {
        state.waitFor = '';
        await state.gate.promise;
      }
      return dispatch(args);
    };
  }
  return api;
}

const session = id => ResourceRow.from({ id, session_id: id, machine_id: 'm', cwd: '/repo', manager: 'owner' }, 'session');
async function fixture(t) {
  const state = {
    files: new Map([[input, Buffer.from('document')]]), opened: 0, closed: 0, sync: [], blocks: [], removed: [],
    readLimit: Infinity, writeLimit: Infinity, gate: Promise.withResolvers(), requests: [], uploads: [],
    remote: bytes('xyz'), successes: 0, opens: [], closes: 0, generation: 1,
    select: async () => [input], save: async () => [target], canPreview: async () => true
  };
  const picker = { DocumentSelectOptions: class {}, DocumentSaveOptions: class {}, DocumentViewPicker: class {
    select(opts) { assert.equal(opts.maxSelectNumber, 1); return state.select(); }
    save(opts) { assert.ok(opts.newFileNames[0]); return state.save(); }
  } };
  const preview = {
    canPreview: (...args) => state.canPreview(...args),
    async openPreview(_ctx, request) { state.opens.push(request); if (state.onOpen) await state.onOpen(request); },
    async closePreview() { state.closes++; }
  };
  const fileUri = { getUriFromPath(path) { state.convertedAfterWrite = state.files.has(path); return path; } };
  const Tools = createTools(provider(state), picker, preview, fileUri, {success: () => state.successes++},
    {generateRandomUUID: () => crypto.randomUUID()}, () => true, x => x, x => x, defaultZipFileName, { success() {}, error() {} });
  const repository = {
    transport: { send() { return true; }, async requestBytes() { return { data: state.remote, contentType: 'text/plain' }; } },
    mutations: { blocked: () => [] },
    async call(url, method = 'GET', body, _op, admit) {
      if (admit && !admit()) throw Error('scope_changed');
      const u = new URL(url, 'https://fixture.invalid');
      if (u.pathname.endsWith('/fs')) {
        const path = u.searchParams.get('path');
        if (state.list) return state.list(path);
        return { path, entries: [] };
      }
      if (u.pathname.endsWith('/files/zip')) return state.zip ? state.zip() :
        { name: 'export.zip', path: '/temp/export.zip', files: 1, size: state.remote.byteLength };
      if (u.pathname.endsWith('/file')) {
        const path = u.searchParams.get('path');
        return { name: path.split('/').at(-1), path, text: 'abc', mime: path === first ? 'application/pdf' : 'application/msword', revision: 'r1', size: 3 };
      }
      return {};
    },
    async upload(url, buffer, admit) {
      if (state.beforeUpload) await state.beforeUpload();
      if (!admit()) throw Error('request_updated');
      const q = new URL(url, 'https://fixture.invalid').searchParams;
      state.uploads.push([q.get('dir'), q.get('name'), Buffer.from(buffer)]);
    }
  };
  const client = {
    selected: session('s1'), profile: { id: 'hub', manager: 'owner' }, connected: true, demo: false,
    machines: [ResourceRow.from({ id: 'm', manager: 'owner', online: true }, 'machine')],
    features: ['file_download', 'file_zip', 'file_stream', 'upload_dir', 'file_edit', 'file_write'],
    connectionGeneration: () => state.generation, scope: () => 'hub:owner', owns: (g, s) => g === state.generation && s === 'hub:owner',
    target: (row = client.selected) => row.key(), repo: () => repository, observeEvents: () => () => {},
    captureView: () => ({epoch: 0, valid: () => true, read: async () => '', write: async () => {}})
  };
  const w = new SessionWorkspace(), ctx = { cacheDir: '/cache' };
  w.bind(client);
  w.show();
  const page = Object.assign(new Tools(), { workspace: w, uiContext: () => ctx, fileOpen: true, transferError: '',
    previewCopies: [], previewBusy: false, fileSelectMode: true, selectedFilePaths: [first] });
  await tick();
  await w.openFile(first, 'first.pdf');
  assert.equal(w.canUploadFiles(), true);
  assert.equal(w.selectedFileMime, 'application/pdf');
  t.after(() => {
    w.hide();
    assert.equal(state.closed, state.opened, 'close every file descriptor');
    assert.equal(w.filePickerBusy, false);
  });
  return { w, client, page, state };
}

function start(page, kind) {
  if (kind === 'upload') return page.pickUpload();
  if (kind === 'single') return page.saveDownload();
  if (kind === 'preview') return page.previewSelectedFile();
  return page.saveDownloadZip([first]);
}

for (const kind of ['upload', 'single', 'zip']) test('R43 canonical directory reply keeps a pending ' + kind + ' admitted', async t => {
  const { page, w, state } = await fixture(t);
  const reply = Promise.withResolvers();
  state.list = path => path === 'subdir' ? reply.promise : {path, entries: []};
  state.select = state.save = () => state.gate.promise;
  const opening = w.openPath('subdir');
  const choosing = start(page, kind);
  await tick();
  assert.equal(w.currentPath, 'subdir');
  assert.equal(w.filePickerBusy, true);
  reply.resolve({ path: '/repo/subdir', entries: [] });
  await opening;
  state.gate.resolve([kind === 'upload' ? input : target]);
  await choosing;
  if (kind === 'upload') assert.deepEqual(state.uploads, [['/repo/subdir', 'selected + 📄.pdf', state.files.get(input)]]);
  else assert.deepEqual(state.files.get(target), Buffer.from(state.remote));
  assert.equal(page.transferError, '');
  assert.equal(w.filePickerBusy, false);
});

for (const edge of ['folder ABA', 'tab ABA', 'session', 'reconnect', 'hide']) {
  test('R43 upload never crosses ' + edge, async t => {
    const { page, w, state, client } = await fixture(t);
    state.select = () => state.gate.promise;
    const choosing = page.pickUpload();
    if (edge === 'folder ABA') { await w.openPath('/repo/next'); await w.historyFolder(false); }
    if (edge === 'tab ABA') { w.selectTab(1); w.selectTab(0); }
    if (edge === 'session') { client.selected = session('s2'); w.bind(client); w.show(); }
    if (edge === 'reconnect') { w.onDisconnected(); state.generation++; w.onConnected(); }
    if (edge === 'hide') { w.hide(); w.show(); }
    state.gate.resolve([input]);
    await choosing;
    assert.deepEqual(state.uploads, []);
    assert.equal(state.opened, 0);
    assert.equal(w.filePickerBusy, false);
  });
}

test('R43 final upload admission rejects a folder ABA during the mutation journal wait', async t => {
  const { page, w, state } = await fixture(t);
  let started = false;
  state.beforeUpload = () => { started = true; return state.gate.promise; };
  const pending = page.pickUpload();
  await tick();
  assert.ok(started);
  await w.openPath('/other');
  await w.openPath('/repo');
  state.gate.resolve();
  await pending;
  assert.deepEqual(state.uploads, []);
});

test('R43 a later folder can pick a file before the old picker returns, without losing its busy state', async t => {
  const { page, w, state } = await fixture(t);
  const later = Promise.withResolvers();
  let count = 0;
  state.select = () => (++count === 1 ? state.gate.promise : later.promise);
  const firstChoice = page.pickUpload();
  await w.openPath('/repo/next');
  const nextChoice = page.pickUpload();
  state.gate.resolve([input]);
  await firstChoice;
  assert.equal(count, 2);
  assert.equal(w.filePickerBusy, true);
  later.resolve([input]);
  await nextChoice;
  assert.deepEqual(state.uploads.map(row => row[0]), ['/repo/next']);
});

test('R43 a stale save cannot claim a file reopened at the same path', async t => {
  const { page, w, state } = await fixture(t);
  state.save = () => state.gate.promise;
  const saving = page.saveDownload();
  await tick();
  w.closeFile();
  await w.openFile(second, 'second.doc');
  await w.openFile(first, 'first.pdf');
  state.gate.resolve([target]);
  await saving;
  assert.equal(state.opened, 0);
});

for (const kind of ['upload', 'single', 'zip', 'preview']) {
  test('R44 ' + kind + ' performs bounded asynchronous provider I/O', async t => {
    const { state, page, w } = await fixture(t);
    state.remote = new Uint8Array(1024 * 1024).fill(73).buffer;
    state.files.set(input, Buffer.from(state.remote));
    await start(page, kind);
    assert.deepEqual(state.sync, []);
    assert.ok(state.blocks.length > 1);
    assert.ok(state.blocks.every(n => n <= 256 * 1024));
    assert.equal(state.closed, 1);
    assert.equal(w.filePickerBusy, false);
    assert.equal(page.transferError, '');
    if (kind === 'upload') assert.deepEqual(state.uploads[0][2], state.files.get(input));
    else assert.deepEqual(state.files.get(kind === 'preview' ? state.opens[0].uri : target), Buffer.from(state.remote));
  });
}

test('R44 uploading a document assembles partial reads in byte order', async t => {
  const { state, page } = await fixture(t);
  state.readLimit = 2;
  await page.pickUpload();
  assert.deepEqual(state.uploads, [['/repo', 'selected + 📄.pdf', state.files.get(input)]]);
});

for (const kind of ['single', 'zip']) {
  test('R44 ' + kind + ' handles partial writes and removes the previous destination suffix', async t => {
    const { state, page } = await fixture(t);
    state.writeLimit = 1;
    state.files.set(target, Buffer.from('12345678'));
    await start(page, kind);
    assert.deepEqual(state.files.get(target), Buffer.from('xyz'));
    assert.equal(page.transferError, '');
    assert.equal(state.successes, kind === 'zip' ? 1 : 0);
  });
}

for (const failure of ['stat', 'read', 'write', 'close', 'no-progress-read', 'no-progress-write']) {
  test('R44 provider ' + failure + ' never reports completion or leaks a descriptor', async t => {
    const { state, page, w } = await fixture(t);
    state.fail = failure;
    if (failure === 'no-progress-read') state.readLimit = 0;
    if (failure === 'no-progress-write') state.writeLimit = 0;
    await start(page, failure.endsWith('write') || failure === 'close' ? 'zip' : 'upload');
    assert.ok(page.transferError);
    assert.deepEqual(state.uploads, []);
    assert.equal(state.successes, 0);
    assert.equal(state.closed, state.opened);
    assert.ok(state.blocks.length <= 1);
    assert.equal(w.filePickerBusy, false);
  });
}

for (const size of [0, limit + 1]) test('R44 refuse picked size ' + size + ' before reading data', async t => {
  const { state, page } = await fixture(t);
  state.size = size;
  await page.pickUpload();
  assert.equal(page.transferError, 'session_tools_transfer_limit');
  assert.deepEqual(state.uploads, []);
  assert.deepEqual(state.blocks, []);
});

test('R44 leaving a directory during an asynchronous read cancels before dispatch', async t => {
  const { state, page, w } = await fixture(t);
  state.waitFor = 'read';
  const upload = page.pickUpload();
  await tick();
  await w.openPath('/other');
  state.gate.resolve();
  await upload;
  assert.deepEqual(state.uploads, []);
  assert.equal(state.opened, 1);
  assert.equal(state.closed, 1);
});

test('R44 an old partial archive write cannot erase the next save to that URI', async t => {
  const { state, page, w } = await fixture(t);
  state.waitFor = 'write';
  state.writeLimit = 1;
  const earlier = page.saveDownloadZip([first]);
  await tick();
  w.selectTab(1);
  w.selectTab(0);
  state.remote = bytes('fresh');
  page.selectedFilePaths = [second];
  const later = page.saveDownload();
  await tick();
  state.gate.resolve();
  await Promise.all([earlier, later]);
  assert.deepEqual(state.files.get(target), Buffer.from('fresh'));
  assert.deepEqual(state.removed, []);
  assert.deepEqual(page.selectedFilePaths, [second]);
  assert.equal(state.successes, 0);
});

for (const kind of ['upload', 'single', 'zip']) test('R44 ' + kind + ' picker cancellation releases the ticket without I/O', async t => {
  const { state, page, w } = await fixture(t);
  state.select = state.save = async () => [];
  await start(page, kind);
  assert.equal(state.opened, 0);
  assert.equal(w.filePickerBusy, false);
  assert.equal(page.transferError, '');
});

for (const edge of ['replace', 'ABA', 'exit']) test('R46 an old preview capability answer is ignored after ' + edge, async t => {
  const { state, page, w } = await fixture(t);
  let asked = false;
  state.canPreview = () => { asked = true; return state.gate.promise; };
  const pending = page.previewSelectedFile();
  await tick();
  assert.ok(asked);
  if (edge === 'exit') w.hide();
  else {
    w.closeFile();
    await w.openFile(second, 'second.doc');
    if (edge === 'ABA') await w.openFile(first, 'first.pdf');
  }
  page.transferError = 'newer feedback';
  state.gate.resolve(true);
  await pending;
  assert.deepEqual(state.opens, []);
  assert.equal(page.transferError, 'newer feedback');
  assert.equal(state.closed, state.opened);
});

test('R46 a delayed open of A cannot close the newer preview of B', async t => {
  const { state, page, w } = await fixture(t);
  state.onOpen = () => state.opens.length === 1 ? state.gate.promise : Promise.resolve();
  const pending = page.previewSelectedFile();
  await tick();
  w.closeFile();
  await w.openFile(second, 'second.doc');
  await page.previewSelectedFile();
  state.gate.resolve();
  await pending;
  assert.deepEqual(state.opens.map(p => [p.title, p.mimeType]),
    [['first.pdf', 'application/pdf'], ['second.doc', 'application/msword']]);
  assert.equal(state.closes, 0);
});

test('R46 failed preview cleanup removes only its own cache entry', async t => {
  const { state, page } = await fixture(t);
  state.canPreview = async () => false;
  await page.previewSelectedFile();
  assert.equal(state.removed.length, 1);
  assert.ok(state.removed[0].startsWith('/cache/session-workspace-previews/'));
  assert.ok(state.files.has(input));
  assert.equal(page.transferError, 'session_tools_preview_unavailable');
});

test('R43 a same-directory ZIP operation keeps its success after canonicalization', async t => {
  const { page, w, state } = await fixture(t);
  const listing = Promise.withResolvers();
  state.list = path => path === 'subdir' ? listing.promise : { path, entries: [] };
  state.zip = () => state.gate.promise;
  const opening = w.openPath('subdir');
  const compressing = page.compressPathsToCurrentFolder([first]);
  listing.resolve({ path: '/repo/subdir', entries: [] });
  await opening;
  state.gate.resolve({ path: '/repo/subdir/out.zip', name: 'out.zip', files: 1, size: 3 });
  await compressing;
  assert.equal(state.successes, 1);
  assert.deepEqual(page.selectedFilePaths, []);
});

test('R44 an exactly 32 MiB document fits without an extra read beyond the cap', async t => {
  const { page, state } = await fixture(t);
  state.files.set(input, Buffer.alloc(limit, 65));
  await page.pickUpload();
  assert.equal(state.uploads.length, 1);
  assert.equal(state.uploads[0][2].length, limit);
  assert.ok(state.uploads[0][2].equals(state.files.get(input)));
});

test('R44 stale open cannot truncate a file that was never admitted for writing', async t => {
  const { page, state, w } = await fixture(t);
  state.files.set(target, Buffer.from('original'));
  state.waitFor = 'open';
  const pending = page.saveDownload();
  await tick();
  w.closeFile();
  state.gate.resolve();
  await pending;
  assert.equal(state.files.get(target).toString(), 'original');
  assert.deepEqual(state.removed, []);
});

test('R44 an error after partial output does not leave a successful-looking ZIP fragment', async t => {
  const { page, state } = await fixture(t);
  state.writeLimit = 1;
  state.failAfterFirst = true;
  await page.saveDownloadZip([first]);
  assert.equal(state.files.get(target).length, 0);
  assert.ok(page.transferError);
  assert.equal(state.successes, 0);
  assert.deepEqual(state.removed, []);
});

test('R46 native preview resolves the URI of an existing file and keeps only eight managed copies', async t => {
  const { state, page } = await fixture(t);
  const folder = '/cache/session-workspace-previews/';
  state.files.set(folder + 'unrelated', Buffer.alloc(1));
  for (let i = 0; i < 8; i++) state.files.set(folder + 'previous-document-' + i + '.pdf', Buffer.alloc(1));
  await page.previewSelectedFile();
  assert.equal(state.convertedAfterWrite, true);
  assert.equal([...state.files.keys()].filter(k => k.startsWith(folder)).length, 9);
  assert.ok(state.files.has(folder + 'unrelated'));
});

test('R46 old capability failure leaves the newer preview in progress', async t => {
  const { page, state, w } = await fixture(t);
  const later = Promise.withResolvers();
  let attempts = 0;
  state.canPreview = () => ++attempts === 1 ? state.gate.promise : later.promise;
  const earlier = page.previewSelectedFile();
  await tick();
  w.closeFile();
  await w.openFile(second, 'second.doc');
  const current = page.previewSelectedFile();
  await tick();
  state.gate.reject(Error('old failure'));
  await earlier;
  assert.equal(w.filePickerBusy, true);
  assert.equal(page.transferError, '');
  later.resolve(true);
  await current;
  assert.equal(w.filePickerBusy, false);
  assert.deepEqual(state.opens.map(request => request.title), ['second.doc']);
});

// Normalize provider failures at the platform boundary, before they reach a visible notice.
for (const [kind, op, expected] of [
  ['upload', 'open', 'session_tools_file_read_failed'],
  ['upload', 'stat', 'session_tools_file_read_failed'],
  ['upload', 'read', 'session_tools_file_read_failed'],
  ['upload', 'close', 'session_tools_file_read_failed'],
  ['single', 'open', 'file_transfer_status_failed'],
  ['single', 'write', 'file_transfer_status_failed'],
  ['zip', 'truncate', 'file_transfer_status_failed'],
  ['zip', 'close', 'file_transfer_status_failed'],
  ['preview', 'listFile', 'session_tools_preview_unavailable'],
  ['preview', 'open', 'session_tools_preview_unavailable'],
  ['preview', 'write', 'session_tools_preview_unavailable'],
  ['preview', 'close', 'session_tools_preview_unavailable'],
  ['preview', 'unlink', 'session_tools_preview_unavailable']
]) test('R48 ' + kind + ' presents the localized recovery notice after ' + op + ' fails', async t => {
  const { state, page, w } = await fixture(t);
  state.fail = op;
  if (op === 'unlink') state.canPreview = async () => false;
  await start(page, kind);
  assert.equal(page.transferError, expected);
  assert.equal(w.filePickerBusy, false);
  assert.equal(state.successes, 0);
  assert.equal(state.uploads.length, 0);
  assert.equal(state.closed, state.opened);
});

test('R48 keep the transfer-limit notice distinct from provider failures', async t => {
  const { state, page } = await fixture(t);
  state.size = limit + 1;
  await page.pickUpload();
  assert.equal(page.transferError, 'session_tools_transfer_limit');
});

test('readPickedFile preserves URI filename sanitization across query, fragment, traversal, and control characters', async t => {
  const { state, page } = await fixture(t);
  for (const [uri, expected] of [
    ['memory:///dir/report.txt?token=secret#frag', 'report.txt'],
    ['memory:///dir/%2E%2E%2Fnested%2Fclean%00name.txt', 'cleanname.txt'],
    ['memory:///dir/..', 'upload'],
    ['memory:///dir/%2E', 'upload']
  ]) {
    state.files.set(uri, Buffer.from('ok'));
    state.select = async () => [uri];
    state.uploads.length = 0;
    await page.pickUpload();
    assert.equal(state.uploads.length, 1, uri);
    assert.equal(state.uploads[0][1], expected, uri);
  }
});

for (const kind of ['single', 'zip']) {
  test('R48 mid-write cancellation of ' + kind + ' restores pre-existing destination bytes instead of truncating to zero', async t => {
    const { state, page, w } = await fixture(t);
    state.files.set(target, Buffer.from('existing-important-data'));
    state.writeLimit = 1;
    state.waitFor = 'write';
    const pending = start(page, kind);
    await tick();
    if (kind === 'single') w.closeFile();
    else w.selectTab(1);
    state.gate.resolve();
    await pending;
    assert.equal(state.files.get(target).toString(), 'existing-important-data');
    assert.equal(state.closed, state.opened);
    assert.deepEqual(state.removed, []);
  });
}

test('R48 mid-write transient failure restores pre-existing destination bytes', async t => {
  const { state, page } = await fixture(t);
  state.files.set(target, Buffer.from('existing-important-data'));
  state.writeLimit = 1;
  state.failWriteOnce = 2; // 1 backup read + 1 partial write, then fail once so restore succeeds
  await page.saveDownloadZip([first]);
  assert.equal(state.files.get(target).toString(), 'existing-important-data');
  assert.equal(page.transferError, 'file_transfer_status_failed');
  assert.equal(state.successes, 0);
  assert.equal(state.closed, state.opened);
});

test('R48 overwriting a pre-existing destination larger than 32 MiB fails closed without mutating it', async t => {
  const { state, page } = await fixture(t);
  state.files.set(target, Buffer.from('protected-large-sentinel'));
  state.size = limit + 1;
  await page.saveDownload();
  assert.equal(page.transferError, 'session_tools_transfer_limit');
  assert.equal(state.files.get(target).toString(), 'protected-large-sentinel');
  assert.deepEqual(state.blocks, []);
  assert.equal(state.closed, state.opened);
});

test('R48 zero-byte download cancelled during truncation restores pre-existing destination bytes', async t => {
  const { state, page, w } = await fixture(t);
  state.files.set(target, Buffer.from('keep-before-zero-byte'));
  state.remote = new ArrayBuffer(0);
  state.waitFor = 'truncate';
  const pending = page.saveDownload();
  await tick();
  w.closeFile();
  state.gate.resolve();
  await pending;
  assert.equal(state.files.get(target).toString(), 'keep-before-zero-byte');
  assert.equal(state.closed, state.opened);
});

test('R48 cleanup close or unlink errors never mask a primary transfer_limit or cancellation error', async t => {
  const f1 = await fixture(t);
  f1.state.size = limit + 1;
  f1.state.failClose = true;
  await f1.page.pickUpload();
  assert.equal(f1.page.transferError, 'session_tools_transfer_limit');
  assert.equal(f1.state.closed, f1.state.opened);

  const f2 = await fixture(t);
  f2.state.waitFor = 'read';
  f2.state.failClose = true;
  const upload = f2.page.pickUpload();
  await tick();
  await f2.w.openPath('/other');
  f2.state.gate.resolve();
  await upload;
  assert.equal(f2.page.transferError, '');
  assert.equal(f2.state.closed, f2.state.opened);

  const f3 = await fixture(t);
  f3.state.canPreview = () => f3.state.gate.promise;
  f3.state.failUnlink = true;
  const preview = f3.page.previewSelectedFile();
  await tick();
  f3.w.closeFile();
  f3.page.transferError = 'newer feedback';
  f3.state.gate.resolve(true);
  await preview;
  assert.equal(f3.page.transferError, 'newer feedback');
  assert.equal(f3.state.closed, f3.state.opened);
});
