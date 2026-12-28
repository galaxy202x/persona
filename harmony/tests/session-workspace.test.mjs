import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/SessionWorkspace.ets') || context.parentURL?.endsWith('/FileTransfer.ets')) {
      if (specifier === '@kit.ArkTS') return { url: 'persona-session:arkts', shortCircuit: true };
      if (specifier === './ClientModel') return { url: 'persona-session:client', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'persona-session:repository', shortCircuit: true };
      if (specifier === '../platform/HubTransport') return { url: 'persona-session:transport', shortCircuit: true };
      if (specifier === '../core/FilePermissions') return { url: new URL('../core/FilePermissions.ts', context.parentURL).href, shortCircuit: true };
      if (specifier === '../core/OperationSlot') return { url: new URL('../core/OperationSlot.ts', context.parentURL).href, shortCircuit: true };
      if (specifier === '../core/TerminalFit') return { url: new URL('../core/TerminalFit.ts', context.parentURL).href, shortCircuit: true };
      if (specifier === '../core/RemoteFileEdit') return { url: new URL('../core/RemoteFileEdit.ts', context.parentURL).href, shortCircuit: true };
      if (specifier === '../core/FileArchive') return { url: new URL('../core/FileArchive.ts', context.parentURL).href, shortCircuit: true };
      if (specifier === '../core/WorkerWorkspaceSync') return { url: new URL('../core/WorkerWorkspaceSync.ts', context.parentURL).href, shortCircuit: true };
      if (specifier === './WorkspaceBrowser') return { url: new URL('./WorkspaceBrowser.ets', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.'))
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'persona-session:arkts') return { format: 'module', source: 'export const util={generateRandomUUID:()=>crypto.randomUUID()};', shortCircuit: true };
    if (url === 'persona-session:client') return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    if (url === 'persona-session:repository') return { format: 'module', source: 'export const segment = encodeURIComponent;', shortCircuit: true };
    if (url === 'persona-session:transport') return { format: 'module', source: `
      export class HubTransport {}
      export class HttpFailure extends Error {
        constructor(status, code, resultUnknown = false, resultPending = false) {
          super(code); this.status = status; this.code = code; this.resultUnknown = resultUnknown; this.resultPending = resultPending;
        }
      }`, shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { SessionWorkspace } = await import('../entry/src/main/ets/models/SessionWorkspace.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HttpFailure } = await import('persona-session:transport');

function clone(value) { return structuredClone(value); }
function waitForTurn() { return new Promise((resolve) => setTimeout(resolve, 0)); }

function session(id = 's1', fields = {}) {
  return ResourceRow.from({ id, session_id: id, machine_id: 'm1', manager: 'work', cwd: '/repo', workspace_id: 'w1', ...fields }, 'session');
}

function machine(fields = {}) {
  return ResourceRow.from({ id: 'm1', manager: 'work', name: 'MacBook', online: true, trust: '', ...fields }, 'machine');
}

function fixture(t, options = {}) {
  const state = { scope: 'hub:work', generation: 3, calls: [], attempts: [], uploads: [], blocked: [], beforeDispatch: undefined,
    handle: options.handle, features: options.features || ['file_edit', 'upload_dir', 'file_download', 'git_write', 'terminal_control', 'preview'] };
  const repository = {
    mutations: { blocked: () => state.blocked },
    transport: {
      sent: [],
      send(value) { this.sent.push(value); },
      stream(path) {
        const child = { path, closed: false, sent: [], callbacks: undefined,
          async connect(text, status, binary) { this.callbacks = { text, status, binary }; status('ready'); },
          send(value) { this.sent.push(value); return true; }, close() { this.closed = true; } };
        state.previewStream = child; return child;
      }
    },
    async call(path, method = 'GET', body = {}, _op = '', admit) {
      const call = { path, method, body: clone(body) };
      state.attempts.push(call);
      if (state.beforeDispatch) { const before = state.beforeDispatch; state.beforeDispatch = undefined; await before(call); }
      if (admit && !admit()) throw new HttpFailure(0, 'request_updated');
      state.calls.push(call);
      try {
        if (state.handle) {
          const result = await state.handle(call, state);
          if (result !== undefined) return clone(result);
        }
      } catch (error) {
        if (error.resultUnknown || error.resultPending) state.blocked.push({ path, method });
        throw error;
      }
      if (path.includes('/fs?')) return { path: '/repo', entries: [] };
      if (path.includes('/git/status')) return { is_repo: true, branch: 'main', upstream: 'origin/main', files: [], stashes: [] };
      if (path.includes('/git/branches')) return { branches: [{ name: 'main', current: true }, { name: 'topic', current: false }] };
      if (path.includes('/screen?')) return { text: 'terminal screen' };
      if (path.includes('/preview/servers')) return { servers: [{ name: 'web', port: 5173, url: 'http://localhost:5173/', command: ['npm', 'run', 'dev'], cwd: '/repo', listening: true }] };
      if (path.includes('/files/trash')) return { trashed: [{ path: '/repo/a.txt', trash_id: 'opaque-trash-id' }] };
      return { ok: true };
    },
    async upload(path, bytes, admit) {
      const attempt = { path, bytes };
      state.attempts.push(attempt);
      if (state.beforeDispatch) { const before = state.beforeDispatch; state.beforeDispatch = undefined; await before(attempt); }
      if (admit && !admit()) throw new HttpFailure(0, 'request_updated');
      state.uploads.push(attempt);
      return { path: '/repo/upload.bin' };
    }
  };
  const client = {
    selected: options.selected || session('s1', options.session || {}),
    machines: options.machines || [machine(options.machine || {})],
    profile: { manager: 'work' }, connected: options.connected !== false, demo: false,
    features: state.features,
    scope: () => state.scope,
    connectionGeneration: () => state.generation,
    owns: (generation, scope) => generation === state.generation && scope === state.scope,
    target(row = client.selected) { return JSON.stringify([state.scope, row.key()]); },
    repo: () => repository,
    viewRevision: () => 0,
    captureView: () => ({epoch:0,valid:()=>true,read:async()=>'',write:async()=>{}}),
    loadView: async () => '',
    saveView: async () => {},
    observeEvents: () => () => {},
    machineName: () => 'MacBook'
  };
  const workspace = new SessionWorkspace();
  t.after(() => workspace.hide());
  workspace.bind(client); workspace.show();
  return { state, client, repository, workspace };
}

test('an unsupported terminal keeps its page subscription until the polling page leaves', async (t) => {
  const { state, repository, workspace } = fixture(t, { features: ['terminal_stream', 'terminal_control'] });
  const sent = [];
  repository.transport = { send: (raw) => sent.push(JSON.parse(raw)) };
  try {
    workspace.onConnected();
    workspace.selectTab(2);
    assert.equal(sent.filter((msg) => msg.type === 'terminal_subscribe').length, 1);
    workspace.receiveTerminal({ error: 'unsupported stream', unsupported: true });
    await waitForTurn();
    assert.ok(state.calls.some((call) => call.path.includes('/screen?')));
    assert.equal(sent.filter((msg) => msg.type === 'terminal_unsubscribe').length, 0);
    workspace.hide();
    assert.equal(sent.filter((msg) => msg.type === 'terminal_unsubscribe').length, 1);
    workspace.hide();
    assert.equal(sent.filter((msg) => msg.type === 'terminal_unsubscribe').length, 1);
  } finally {
    workspace.hide();
  }
});

test('file changes use the registered rename, move, trash and restore routes with exact bodies', async (t) => {
  const { state, workspace } = fixture(t);
  await waitForTurn();
  assert.equal(workspace.canEditFiles(), true);

  assert.equal(await workspace.renameFile('/repo/a.txt', 'renamed.txt'), true);
  assert.deepEqual(state.calls.find((call) => call.method === 'POST'), {
    path: '/api/v1/machines/m1/files/rename', method: 'POST', body: { path: '/repo/a.txt', cwd: '/repo', name: 'renamed.txt' }
  });
  assert.equal(await workspace.moveFiles(['/repo/renamed.txt'], '/repo/archive', 'keep'), true);
  assert.deepEqual(state.calls.find((call) => call.path.endsWith('/files/move')).body,
    { paths: ['/repo/renamed.txt'], cwd: '/repo', dir: '/repo/archive', conflict: 'keep' });
  assert.equal(await workspace.trashFiles(['/repo/renamed.txt']), true);
  assert.deepEqual(workspace.trashUndo.map((item) => [item.path, item.trashId]), [['/repo/a.txt', 'opaque-trash-id']]);
  assert.equal(await workspace.restoreTrash(), true);
  assert.deepEqual(state.calls.find((call) => call.path.endsWith('/files/restore')).body, { trash_ids: ['opaque-trash-id'] });
  workspace.hide();
});

test('file conflict is recoverable, while an uncertain write blocks further file edits', async (t) => {
  let uncertain = false;
  const { state, workspace } = fixture(t, { handle(call) {
    if (call.method === 'POST' && call.path.endsWith('/files/move')) throw new HttpFailure(409, 'exists');
    if (uncertain && call.method === 'POST' && call.path.endsWith('/files/rename')) throw new HttpFailure(0, 'result_unknown', true);
    return undefined;
  } });
  await waitForTurn();
  assert.equal(await workspace.moveFiles(['/repo/a.txt'], '/repo/target'), false);
  assert.equal(workspace.fileWriteState, 'conflict');
  uncertain = true;
  assert.equal(await workspace.renameFile('/repo/a.txt', 'next.txt'), false);
  assert.equal(workspace.fileWriteState, 'unknown');
  assert.equal(workspace.canEditFiles(), false);
  workspace.hide();
});

test('a target switch between journal admission and dispatch prevents stale file and upload writes', async (t) => {
  const { state, client, workspace } = fixture(t);
  await waitForTurn();
  state.beforeDispatch = async () => { client.selected = session('s2'); };
  assert.equal(await workspace.renameFile('/repo/a.txt', 'stale.txt'), false);
  assert.equal(state.calls.some((call) => call.path.endsWith('/files/rename')), false);
  client.selected = session('s1');
  state.generation++;
  workspace.bind(client); workspace.show();
  await waitForTurn();
  state.beforeDispatch = async () => { client.selected = session('s2'); };
  await assert.rejects(workspace.uploadFile('upload.bin', new Uint8Array([1]).buffer), /request_updated/);
  assert.equal(state.uploads.length, 0);
  workspace.hide();
});

test('git writes use registered bodies and stay acknowledged when the follow-up status read fails', async (t) => {
  let failStatus = false;
  const { state, workspace } = fixture(t, { handle(call) {
    if (failStatus && call.method === 'GET' && call.path.includes('/git/status')) throw new Error('status_offline');
    return undefined;
  } });
  await waitForTurn();
  workspace.selectTab(1); await workspace.loadGit();
  assert.equal(workspace.canWriteGit(), true);

  const file = Object.assign({ path: '/repo/a.txt' }, { staged: false, unstaged: true, untracked: false });
  assert.equal(await workspace.stageGitFile(file), true);
  assert.deepEqual(state.calls.find((call) => call.path.endsWith('/git/stage')).body, { cwd: '/repo', paths: ['/repo/a.txt'] });
  assert.equal(await workspace.commitGit('ship it'), true);
  assert.deepEqual(state.calls.find((call) => call.path.endsWith('/git/commit')).body, { cwd: '/repo', message: 'ship it' });
  assert.equal(await workspace.pushGit(true), true);
  assert.deepEqual(state.calls.find((call) => call.path.endsWith('/git/push')).body, { cwd: '/repo', set_upstream: true });
  assert.equal(await workspace.switchGit('topic'), true);
  assert.deepEqual(state.calls.find((call) => call.path.endsWith('/git/switch')).body, { cwd: '/repo', branch: 'topic' });
  assert.equal(await workspace.stashGit('push', '', 'save point', true), true);
  assert.deepEqual(state.calls.find((call) => call.path.endsWith('/git/stash')).body,
    { cwd: '/repo', op: 'push', message: 'save point', untracked: true });
  failStatus = true;
  assert.equal(await workspace.commitGit('ack is durable'), true);
  await waitForTurn();
  assert.equal(workspace.gitWriteState, 'acknowledged');
  workspace.hide();
});

test('unknown git and terminal key outcomes remain blocked without a replay', async (t) => {
  const { state, workspace } = fixture(t, { handle(call) {
    if (call.method === 'POST' && (call.path.endsWith('/git/commit') || call.path.endsWith('/keys')))
      throw new HttpFailure(0, 'result_unknown', true);
    return undefined;
  } });
  await waitForTurn();
  workspace.selectTab(1); await workspace.loadGit();
  assert.equal(await workspace.commitGit('may have committed'), false);
  assert.equal(workspace.gitWriteState, 'unknown');
  assert.equal(workspace.canWriteGit(), false);

  workspace.selectTab(2); await waitForTurn();
  assert.equal(workspace.terminalTextMode, true);
  assert.equal(workspace.terminalControlRequested, false);
  workspace.setTerminalControl(true);
  assert.equal(await workspace.submitTerminalInput('typed text'), false);
  assert.equal(workspace.terminalControlRequested, false);
  assert.equal(state.calls.filter((call) => call.path.endsWith('/keys')).length, 1);
  assert.equal(await workspace.submitTerminalInput('typed text'), false);
  assert.equal(state.calls.filter((call) => call.path.endsWith('/keys')).length, 1);
  workspace.hide();
});

test('workspace mutations are disabled for an unconfirmed, offline, or read-only session', async (t) => {
  const pending = fixture(t, { machine: { trust: 'pending' } });
  await waitForTurn();
  assert.equal(pending.workspace.canEditFiles(), false);
  assert.equal(pending.workspace.canWriteGit(), false);
  pending.workspace.hide();

  const offline = fixture(t, { machine: { online: false } });
  await waitForTurn();
  assert.equal(offline.workspace.canEditFiles(), false);
  offline.workspace.hide();

  const readOnly = fixture(t, { session: { read_only: true } });
  await waitForTurn();
  assert.equal(readOnly.workspace.canEditFiles(), false);
  readOnly.workspace.hide();
});

test('legacy snapshot links open the unified terminal; text input needs consent and sends one request', async (t) => {
  const { state, workspace } = fixture(t);
  try {
    workspace.selectTab(3); await waitForTurn();
    assert.equal(workspace.tab, 2);
    assert.equal(workspace.terminalTextMode, true);
    assert.equal(workspace.terminalText, 'terminal screen');
    assert.equal(await workspace.submitTerminalInput('example'), false);
    workspace.sendTerminalKey('ctrl_c');
    assert.equal(state.calls.filter(call => call.path.endsWith('/keys')).length, 0);
    assert.equal(workspace.canControlTerminal(), true);
    workspace.setTerminalControl(true);
    assert.equal(await workspace.submitTerminalInput('example'), true);
    workspace.sendTerminalKey('not-a-key');
    workspace.sendTerminalKey('ctrl_c');
    await waitForTurn();
    assert.deepEqual(state.calls.filter(call => call.path.endsWith('/keys')).map(call => call.body), [
      { keys: ['enter'], text: 'example' }, { keys: ['ctrl+c'], text: '' }
    ]);
    workspace.setTerminalControl(false);
    assert.equal(await workspace.submitTerminalInput('example'), false);
  } finally { workspace.hide(); }
});

test('the local demo can display its bundled terminal snapshot without enabling real input', async (t) => {
  const { client, workspace } = fixture(t);
  client.demo = true;
  try {
    workspace.selectTab(2); await waitForTurn();
    assert.equal(workspace.terminalTextMode, true);
    assert.equal(workspace.terminalText, 'terminal screen');
    assert.equal(workspace.canControlTerminal(), false);
    workspace.setTerminalControl(true);
    assert.equal(await workspace.submitTerminalInput('sample'), false);
  } finally { workspace.hide(); }
});

test('text input admits its own journal record but rejects a released control grant before dispatch', async (t) => {
  const { state, workspace } = fixture(t);
  try {
    workspace.selectTab(2); await waitForTurn();
    workspace.setTerminalControl(true);
    state.beforeDispatch = call => state.blocked.push({path: call.path, method: 'POST'});
    assert.equal(await workspace.submitTerminalInput('first'), true);
    state.blocked = [];
    state.beforeDispatch = () => { workspace.setTerminalControl(false); workspace.setTerminalControl(true); };
    assert.equal(await workspace.submitTerminalInput('second'), false);
    assert.equal(state.calls.filter(call => call.path.endsWith('/keys')).length, 1);
  } finally { workspace.hide(); }
});

test('real-time terminal frames position complete lines and resume split CSI commands', (t) => {
  const { workspace } = fixture(t, { features: ['terminal_stream'] });
  const send = (seq, text) => workspace.onEvent({ type: 'terminal', machine_id: 'm1', session_id: 's1',
    epoch: 'sample', seq, full: seq === 1, cols: 80, rows: 15, data: Buffer.from(text).toString('base64') });
  try {
    workspace.selectTab(2);
    send(1, '\x1b[2J\x1b[12;1Hterminal sample\x1b[K');
    const rows = Array(15).fill('');
    rows[11] = 'terminal sample';
    assert.deepEqual(workspace.terminalText.split('\n'), rows);

    send(2, '\x1b[3;');
    send(3, '4fOK\x1b[1D!\x1b[0C.\x1b[Hhome');
    rows[2] = '   O! .';
    rows[0] = 'home';
    assert.deepEqual(workspace.terminalText.split('\n'), rows);
  } finally { workspace.hide(); }
});

test('only unsupported streaming falls back; late events cannot grant text input or start parallel polls', async (t) => {
  const { state, client, workspace } = fixture(t, {features: ['terminal_control', 'terminal_stream']});
  let resolveSnapshot;
  state.handle = call => call.path.includes('/screen?') ? new Promise(done => { resolveSnapshot = done; }) : undefined;
  const event = (type, data) => workspace.onEvent({type, machine_id: 'm1', session_id: 's1', ...data});
  try {
    workspace.selectTab(2);
    event('terminal', {epoch: 'sample-epoch', seq: 1, full: true, cols: 80, rows: 24,
      data: Buffer.from('sample live output').toString('base64')});
    assert.equal(workspace.terminalText.trim(), 'sample live output');
    assert.equal(await workspace.submitTerminalInput('before consent'), false);
    workspace.setTerminalControl(true);
    event('terminal_control', {state: 'active'});
    assert.equal(await workspace.submitTerminalInput('sample input'), true);
    assert.equal(state.calls.some(call => call.path.endsWith('/keys')), false);
    event('terminal', {error: 'temporary'});
    event('terminal_control', {state: 'unsupported'});
    assert.equal(workspace.terminalTextMode, false);
    assert.equal(state.calls.filter(call => call.path.includes('/screen?')).length, 0);
    workspace.setTerminalControl(true);
    event('terminal', {error: 'stream unavailable', unsupported: true});
    event('terminal', {error: 'stream unavailable', unsupported: true});
    event('terminal_control', {state: 'active'});
    assert.equal(workspace.terminalTextMode, true);
    assert.equal(workspace.terminalControlState, 'off');
    assert.equal(await workspace.submitTerminalInput('example'), false);
    assert.equal(state.calls.filter(call => call.path.includes('/screen?')).length, 1);
    workspace.onDisconnected();
    workspace.onConnected();
    assert.equal(workspace.terminalTextMode, false);
    resolveSnapshot({text: 'stale snapshot'});
    await waitForTurn();
    assert.notEqual(workspace.terminalText, 'stale snapshot');
    assert.equal(workspace.terminalPollTimer, -1);
    client.features = ['terminal_control'];
    workspace.onDisconnected(); workspace.onConnected();
    assert.equal(workspace.terminalTextMode, true);
    resolveSnapshot({text: 'fresh snapshot'});
    await waitForTurn();
    assert.equal(workspace.terminalText, 'fresh snapshot');
  } finally { workspace.hide(); }
});

test('dev preview opens the authorized native stream without putting the Hub token in its URL', async (t) => {
  const { state, workspace } = fixture(t);
  await waitForTurn();
  workspace.selectTab(4); await waitForTurn();
  assert.equal(await workspace.openPreview(5173, '/guide', 'web'), true);
  assert.equal(state.previewStream.path, '/api/v1/machines/m1/preview/connect?port=5173&path=%2Fguide&w=390&h=844&dpr=1&mobile=1');
  assert.equal(state.previewStream.path.includes('token'), false);
  workspace.hide();
});

// Drain the asynchronous repository callbacks without advancing mocked poll timers.
const flushSessionCallbacks = () => new Promise(resolve => setImmediate(resolve));

async function previewFixture(t) {
  const context = fixture(t);
  context.state.handle = call => call.path.includes('/preview/servers?') ? {
    servers: [{name: 'web', port: 5173, command: ['npm', 'run', 'dev'], cwd: '/repo', listening: false}]
  } : undefined;
  context.workspace.selectTab(4);
  await flushSessionCallbacks();
  assert.equal(context.workspace.previewServers[0].port, 5173);
  return context;
}

test('B44 late port admission cannot redirect input intended for the new preview to the old server', async t => {
  const { workspace, state } = await previewFixture(t);
  const portA = Promise.withResolvers();
  state.handle = call => call.path.endsWith('/ports/5173/open') ? portA.promise : undefined;
  const old = workspace.openPreview(5173, '/old', 'first');
  assert.ok(state.calls.some(call => call.path.endsWith('/ports/5173/open')));
  assert.equal(await workspace.openPreview(8080, '/next', 'second'), true);
  const next = state.previewStream;
  portA.resolve({ok: true});
  await old;
  const action = {t: 'nav', url: '/next/guide'};
  assert.equal(workspace.sendPreviewAction(action, workspace.currentRevision(), workspace.currentTarget()), true);
  assert.deepEqual(next.sent.map(packet => JSON.parse(packet)), [action]);
  assert.equal(state.previewStream, next);
  assert.equal(workspace.previewPort, 8080);
});

test('B44 rejecting an old preview stream handshake cannot close the newer live stream', async t => {
  const { workspace, state, repository } = await previewFixture(t);
  const connecting = Promise.withResolvers(), handshake = Promise.withResolvers();
  const open = repository.transport.stream;
  repository.transport.stream = path => {
    const stream = open(path);
    if (path.includes('port=5173&')) stream.connect = () => { connecting.resolve(); return handshake.promise; };
    return stream;
  };
  const old = workspace.openPreview(5173, '/old', 'first');
  await connecting.promise;
  assert.equal(await workspace.openPreview(8080, '/next', 'second'), true);
  const next = state.previewStream;
  handshake.reject(new Error('closed'));
  await old;
  assert.deepEqual([next.closed, workspace.previewState, workspace.previewError], [false, 'live', '']);
  assert.equal(workspace.sendPreviewAction({t: 'back'}, workspace.currentRevision(), workspace.currentTarget()), true);
});

test('B44 cancelling a preview while its port is opening prevents a delayed stream resurrection', async t => {
  const { workspace, state } = await previewFixture(t);
  const pending = Promise.withResolvers();
  state.handle = call => call.path.endsWith('/ports/5173/open') ? pending.promise : undefined;
  const opening = workspace.openPreview(5173, '/', 'web');
  workspace.closePreview();
  pending.resolve({ok: true});
  await opening;
  assert.equal(workspace.previewState, 'idle');
  assert.equal(state.previewStream, undefined);
});

test('B44 overdue failed server poll leaves starting at the 90 second deadline and stops retries', async t => {
  const { workspace, state } = await previewFixture(t);
  t.mock.timers.enable({apis: ['Date', 'setTimeout'], now: 1000});
  let polls = 0;
  state.handle = call => {
    if (call.path.includes('/preview/servers?')) { polls++; throw new Error('offline'); }
  };
  assert.equal(await workspace.startPreview('web'), true);
  for (let tick = 0; tick < 60; tick++) {
    t.mock.timers.tick(1500);
    await flushSessionCallbacks();
  }
  assert.ok(polls > 0);
  assert.deepEqual([workspace.previewState, workspace.previewError, workspace.previewStartingName], ['failed', 'preview_start_slow', '']);
  const stopped = polls;
  t.mock.timers.tick(3000);
  await flushSessionCallbacks();
  assert.equal(polls, stopped);
});

test('B44 a rejected earlier start cannot replace a newer direct preview with an error', async t => {
  const { workspace, state } = await previewFixture(t);
  const pending = Promise.withResolvers();
  state.handle = call => call.path.endsWith('/preview/start') ? pending.promise : undefined;
  const old = workspace.startPreview('web');
  assert.equal(await workspace.openPreview(8080, '/next', 'second'), true);
  pending.reject(new Error('offline'));
  await old;
  assert.deepEqual([workspace.previewState, workspace.previewError, workspace.previewStartingName], ['live', '', '']);
});

test('B44 the view cannot display a superseded port error after opening another preview', async t => {
  const {workspace, state} = await previewFixture(t);
  const source = readFileSync(new URL('../entry/src/main/ets/components/SessionTools.ets', import.meta.url), 'utf8');
  const handler = source.slice(source.indexOf('  private openReadyPreview('), source.indexOf('  private previewAction('));
  const page = new (Function('return ' + stripTypeScriptTypes('class Preview {\n' + handler + '\n}'))())();
  Object.assign(page, {workspace, transferError: '', errorText: error => error.message});
  const portA = Promise.withResolvers();
  state.handle = call => call.path.endsWith('/ports/5173/open') ? portA.promise : undefined;
  page.openReadyPreview({port: 5173, name: 'first', url: 'http://localhost:5173/original'});
  page.openReadyPreview({port: 8080, name: 'next', url: 'http://localhost:8080/next'});
  await flushSessionCallbacks();
  assert.equal(workspace.previewState, 'live');
  portA.reject(new Error('offline'));
  await flushSessionCallbacks();
  assert.equal(page.transferError, '');
  assert.equal(page.previewPathDraft, '/next');
  assert.equal(workspace.previewState, 'live');
});

test('B44 an outstanding server poll cannot outlive the deadline or revive an expired preview', async t => {
  const {workspace, state} = await previewFixture(t);
  const poll = Promise.withResolvers();
  t.mock.timers.enable({apis: ['Date', 'setTimeout'], now: 1000});
  state.handle = call => call.path.includes('/preview/servers?') ? poll.promise : undefined;
  assert.equal(await workspace.startPreview('web'), true);
  t.mock.timers.tick(1500);
  await flushSessionCallbacks();
  t.mock.timers.tick(88500);
  const expired = [workspace.previewState, workspace.previewError];
  poll.resolve({servers: [{name: 'web', port: 5173, listening: true}]});
  await flushSessionCallbacks();
  assert.deepEqual(expired, ['failed', 'preview_start_slow']);
  assert.equal(state.previewStream, undefined);
  assert.equal(workspace.previewState, 'failed');
});

test('B44 a late preview server list cannot undo the latest refresh', async t => {
  const {workspace, state} = await previewFixture(t);
  const earlier = Promise.withResolvers();
  state.handle = call => call.path.includes('/preview/servers?') ? earlier.promise : undefined;
  const stale = workspace.loadPreviewServers();
  state.handle = call => call.path.includes('/preview/servers?') ? {servers: [{name: 'next', port: 8080}]} : undefined;
  await workspace.loadPreviewServers();
  earlier.resolve({servers: [{name: 'old', port: 5173}]});
  await stale;
  assert.deepEqual(workspace.previewServers.map(server => server.name), ['next']);
});

test('B44 a start confirmation for an older server list cannot authorize a changed command under the same name', async t => {
  const {workspace, state, client} = await previewFixture(t);
  const source = readFileSync(new URL('../entry/src/main/ets/components/SessionTools.ets', import.meta.url), 'utf8');
  const handlers = source.slice(source.indexOf('  private previewCommandWord('), source.indexOf('  private openReadyPreview('));
  const page = new (Function('tr', 'return ' + stripTypeScriptTypes('class Preview {\n' + handlers + '\n}'))(key => key))();
  let dialog;
  Object.assign(page, {workspace, model: client, transferError: '',
    getUIContext: () => ({showAlertDialog: options => { dialog = options; }})});
  page.confirmStartPreview(workspace.previewServers[0]);
  assert.match(dialog.message, /npm run dev/);
  state.handle = call => call.path.includes('/preview/servers?') ?
    {servers: [{name: 'web', port: 5173, command: ['npm', 'run', 'preview']}]} : undefined;
  await workspace.loadPreviewServers();
  dialog.secondaryButton.action();
  await flushSessionCallbacks();
  assert.equal(state.calls.filter(call => call.path.endsWith('/preview/start')).length, 0);
  assert.equal(page.transferError, 'request_updated');
});

test('a current preview launch can poll, become live and stay live through the old deadline', async t => {
  const {workspace, state} = await previewFixture(t);
  t.mock.timers.enable({apis: ['Date', 'setTimeout'], now: 1000});
  assert.equal(await workspace.startPreview('web'), true);
  state.handle = undefined;
  t.mock.timers.tick(1500);
  await flushSessionCallbacks();
  assert.equal(workspace.previewState, 'live');
  t.mock.timers.tick(90000);
  await flushSessionCallbacks();
  assert.equal(state.previewStream.closed, false);
  assert.equal(workspace.previewState, 'live');
});

const zipReply = {path: '/repo/example.zip', name: 'example.zip', size: 123, files: 1};

test('B48 session returning from another tab after a ZIP completes must allow another archive', async t => {
  const zip = Promise.withResolvers();
  const {workspace, state} = fixture(t, {
    features: ['file_zip'], handle: call => call.path.endsWith('/files/zip') ? zip.promise : undefined
  });
  assert.equal(workspace.canZipFiles(), true);
  const creating = workspace.zipFiles(['/repo/notes.txt']);
  assert.ok(state.calls.some(call => call.path.endsWith('/files/zip')));
  workspace.selectTab(1);
  zip.resolve(zipReply);
  await creating;
  workspace.selectTab(0);
  assert.equal(workspace.canZipFiles(), true);
  assert.equal(workspace.fileOperationBusy, false);
});

test('B48 session a failed ZIP during disconnection cannot disable archiving after reconnect', async t => {
  const zip = Promise.withResolvers();
  const {workspace, client} = fixture(t, {
    features: ['file_zip'], handle: call => call.path.endsWith('/files/zip') ? zip.promise : undefined
  });
  const creating = workspace.zipFiles(['/repo/notes.txt']);
  assert.equal(workspace.fileOperationBusy, true);
  client.connected = false;
  workspace.onDisconnected();
  zip.reject(new HttpFailure(400, 'failed'));
  await creating;
  client.connected = true;
  workspace.onConnected();
  assert.equal(workspace.canZipFiles(), true);
  assert.equal(workspace.fileOperationBusy, false);
});

test('B48 session a late archive status poll cannot regress a completed ZIP to running', async t => {
  const zip = Promise.withResolvers(), status = Promise.withResolvers();
  const {workspace, state} = fixture(t, {
    features: ['file_zip'], handle: call => call.path.endsWith('/files/zip') ? zip.promise :
      call.path.includes('/files/operations/') ? status.promise : undefined
  });
  t.mock.timers.enable({apis: ['setTimeout']});
  const creating = workspace.zipFiles(['/repo/notes.txt']);
  const id = workspace.fileOperation.id;
  t.mock.timers.tick(650);
  await flushSessionCallbacks();
  assert.ok(state.calls.some(call => call.path.endsWith('/files/operations/' + id)));
  zip.resolve(zipReply);
  await creating;
  assert.equal(workspace.fileOperation.state, 'done');
  status.resolve({id, kind: 'zip', state: 'running', files_done: 0, files_total: 1});
  await flushSessionCallbacks();
  assert.equal(workspace.fileOperation.state, 'done');
});

test('B48 session a superseded ZIP cannot finish a newer archive or cancel its progress timer', async t => {
  const old = Promise.withResolvers(), next = Promise.withResolvers();
  let started = 0;
  const {workspace, state} = fixture(t, {
    features: ['file_zip'], handle: call => call.path.endsWith('/files/zip') ? (++started === 1 ? old.promise : next.promise) : undefined
  });
  t.mock.timers.enable({apis: ['setTimeout']});
  const first = workspace.zipFiles(['/repo/a.txt']);
  workspace.selectTab(1);
  workspace.selectTab(0);
  const second = workspace.zipFiles(['/repo/b.txt']);
  const currentId = workspace.fileOperation.id;
  old.resolve(zipReply);
  await first;
  assert.equal(started, 2);
  assert.equal(workspace.fileOperationBusy, true);
  assert.equal(workspace.fileOperation.id, currentId);
  assert.equal(workspace.fileOperation.state, 'running');
  t.mock.timers.tick(650);
  await flushSessionCallbacks();
  assert.deepEqual(state.calls.filter(call => call.path.includes('/files/operations/')).map(call => call.path),
    ['/api/v1/machines/m1/files/operations/' + currentId]);
  next.resolve(zipReply);
  await second;
  assert.equal(workspace.fileOperationBusy, false);
});

test('B48 session an unresolved ZIP receipt blocks another write until the journal clears it', async t => {
  const {workspace, state} = fixture(t, {
    features: ['file_zip'], handle: call => {
      if (call.path.endsWith('/files/zip')) throw new HttpFailure(0, 'result_unknown', true);
    }
  });
  await workspace.zipFiles(['/repo/notes.txt']);
  assert.equal(workspace.fileOperationBusy, false);
  assert.equal(workspace.canZipFiles(), false);
  await workspace.zipFiles(['/repo/notes.txt']);
  assert.equal(state.calls.filter(call => call.path.endsWith('/files/zip')).length, 1);
  state.blocked = [];
  assert.equal(workspace.canZipFiles(), true);
});

test('B48 session returning from an old archive picker after switching tabs cannot write bytes or clear a new selection', async t => {
  const {workspace, repository} = fixture(t, {
    features: ['file_zip'], handle: call => call.path.endsWith('/files/zip') ? zipReply : undefined
  });
  repository.transport.requestBytes = async () => ({data: new ArrayBuffer(123), contentType: 'application/zip'});
  const pending = Promise.withResolvers(), picking = Promise.withResolvers(), writes = [];
  const picker = {DocumentSaveOptions: class {}, DocumentViewPicker: class {
    save() { picking.resolve(); return pending.promise; }
  }};
  const fileIo = {OpenMode: {READ_WRITE: 1}, openSync: () => ({fd: 1}), closeSync() {},
    writeSync: (_fd, data) => { writes.push(data.byteLength); return data.byteLength; }};
  const source = readFileSync(new URL('../entry/src/main/ets/components/SessionTools.ets', import.meta.url), 'utf8');
  const handler = source.slice(source.indexOf('  private async saveDownloadZip('), source.indexOf('  private confirmFileEdit('));
  const Page = Function('picker', 'fileIo', 'Haptics', 'defaultZipFileName',
    'return ' + stripTypeScriptTypes('class View {\n' + handler + '\n}'))(picker, fileIo, {success() {}}, () => 'example.zip');
  const page = Object.assign(new Page(), {workspace, pickerBusy: false, transferError: '', uiContext() {}, errorText: e => e.message});
  const saving = page.saveDownloadZip(['/repo/notes.txt']);
  await picking.promise;
  workspace.selectTab(1);
  workspace.selectTab(0);
  page.selectedFilePaths = ['/repo/new.txt'];
  pending.resolve(['memory://test-output']);
  await saving;
  assert.deepEqual(writes, []);
  assert.deepEqual(page.selectedFilePaths, ['/repo/new.txt']);
  assert.equal(page.transferError, '');
});

test('B48 session a document chosen for one session never uploads into a rebound workspace', async t => {
  const {workspace, state, client} = fixture(t);
  const pending = Promise.withResolvers(), reads = [];
  const picker = {DocumentSelectOptions: class {}, DocumentViewPicker: class { select() { return pending.promise; } }};
  const source = readFileSync(new URL('../entry/src/main/ets/components/SessionTools.ets', import.meta.url), 'utf8');
  const handler = source.slice(source.indexOf('  private async pickUpload('), source.indexOf('  private readPickedFile('));
  const Page = Function('picker', 'return ' + stripTypeScriptTypes('class View {\n' + handler + '\n}'))(picker);
  const page = Object.assign(new Page(), {workspace, transferError: '', uiContext() {}, errorText: e => e.message,
    readPickedFile: uri => { reads.push(uri); return {name: 'notes.txt', data: new ArrayBuffer(1)}; }});
  assert.equal(workspace.canUploadFiles(), true);
  const uploading = page.pickUpload();
  state.handle = call => call.path.includes('/fs?') ? {path: '/other', entries: []} : undefined;
  client.selected = session('s2', {cwd: '/other'});
  workspace.bind(client);
  workspace.show();
  await flushSessionCallbacks();
  assert.equal(workspace.currentPath, '/other');
  pending.resolve(['memory://notes.txt']);
  await uploading;
  assert.deepEqual(state.uploads.map(call => call.path), []);
  assert.deepEqual(reads, []);
  await page.pickUpload();
  assert.equal(state.uploads.length, 1);
  assert.match(state.uploads[0].path, /dir=%2Fother/);
  assert.deepEqual(reads, ['memory://notes.txt']);
});

test('B48 session a stale individual file save cannot replace feedback from the current tab', async t => {
  const {workspace, repository} = fixture(t);
  workspace.selectedFile = '/repo/notes.txt';
  repository.transport.requestBytes = async () => ({data: new ArrayBuffer(1), contentType: 'text/plain'});
  const pending = Promise.withResolvers(), picking = Promise.withResolvers();
  const picker = {DocumentSaveOptions: class {}, DocumentViewPicker: class {
    save() { picking.resolve(); return pending.promise; }
  }};
  const source = readFileSync(new URL('../entry/src/main/ets/components/SessionTools.ets', import.meta.url), 'utf8');
  const handler = source.slice(source.indexOf('  private async saveDownload('), source.indexOf('  private sizeText('));
  const Page = Function('picker', 'return ' + stripTypeScriptTypes('class View {\n' + handler + '\n}'))(picker);
  const page = Object.assign(new Page(), {workspace, transferError: '', uiContext() {}, fileOpen: true, errorText: e => e.message});
  const saving = page.saveDownload();
  await picking.promise;
  workspace.selectTab(1);
  page.transferError = 'newer';
  pending.resolve(['memory://new-file']);
  await saving;
  assert.equal(page.transferError, 'newer');
});

function fittedPollFixture(t) {
  const original = Promise.withResolvers(), refreshed = Promise.withResolvers();
  let reads = 0;
  const {workspace} = fixture(t, {
    features: ['terminal_stream', 'terminal_control', 'terminal_fit'],
    handle: call => call.path.includes('/screen?') ? (++reads === 1 ? original.promise : refreshed.promise) : undefined
  });
  const fit = () => {
    workspace.setTerminalControl(true);
    workspace.onEvent({type: 'terminal_control', machine_id: 'm1', session_id: 's1', state: 'fitted'});
  };
  workspace.selectTab(2);
  workspace.setTerminalRenderVisible(true);
  fit();
  assert.equal(reads, 1);
  return {workspace, original, refreshed, fit, reads: () => reads};
}

test('B48 session a screen reply during released control cannot strand the next fitted poll', async t => {
  const {workspace, original, refreshed, fit, reads} = fittedPollFixture(t);
  workspace.setTerminalControl(false);
  original.resolve({text: 'stale'});
  await flushSessionCallbacks();
  fit();
  refreshed.resolve({text: 'fresh'});
  await flushSessionCallbacks();
  assert.equal(reads(), 2);
  assert.equal(workspace.terminalText, 'fresh');
});

test('B48 session a fitted control round trip fences delayed screen text from the earlier grant', async t => {
  const {workspace, original, refreshed, fit, reads} = fittedPollFixture(t);
  workspace.setTerminalControl(false);
  fit();
  refreshed.resolve({text: 'fresh'});
  await flushSessionCallbacks();
  original.resolve({text: 'stale'});
  await flushSessionCallbacks();
  assert.equal(workspace.terminalText, 'fresh');
  assert.equal(reads(), 2);
});

test('file transfer follows late capabilities of the captured connection and immediately revokes them',async(t)=>{
  const {client,state,workspace}=fixture(t, {features:[]});
  const entry={name:'sample.txt',path:'/repo/sample.txt',directory:false,symlink:false,size:20,ignored:false};
  try {
    assert.equal(workspace.canSendFile(entry),false);
    client.features=['file_transfer'];
    assert.equal(workspace.canSendFile(entry),true);
    client.features=[];assert.equal(workspace.canSendFile(entry),false);
    client.features=['file_transfer'];state.generation++;
    assert.equal(workspace.canSendFile(entry),false);
  } finally {workspace.hide();}
});

const {folderCrumbs,parentFolder,indexWorkspaceFiles,findWorkspaceFiles,patchLines}=await import('../entry/src/main/ets/models/WorkspaceBrowser.ets');

test('each reachable breadcrumb keeps its own path, including the session directory when browsing deeper',()=>{
  const root='/Users/me',session=root+'/code/weather';
  const flags=(list)=>list.map(c=>[c.path,c.home,c.current,c.session]);
  assert.deepEqual(flags(folderCrumbs(session,root,session)),[
    [root,true,false,false],[root+'/code',false,false,false],[session,false,true,true]
  ]);
  const sub=folderCrumbs(session+'/Sources',root,session+'/');
  assert.deepEqual(flags(sub).slice(-2),[[session,false,false,true],[session+'/Sources',false,true,false]]);
  assert.equal(folderCrumbs('/Users/meal/code',root,session).some(c=>c.home||c.session),false);
  assert.deepEqual(flags(folderCrumbs('C:\\Users\\me\\repo\\src','C:\\Users\\me','c:\\Users\\me\\Repo'))[1],['C:\\Users\\me\\repo',false,false,true]);
  assert.deepEqual(flags(folderCrumbs('\\\\host\\share\\code','','\\\\host\\share'))[0],['\\\\host\\share',false,false,true]);
  assert.equal(folderCrumbs('/etc','',session)[0].home,false);
});

test('a measured breadcrumb keeps the current folder in view without moving a manually scrolled path',()=>{
  const source=readFileSync(new URL('../entry/src/main/ets/components/SessionTools.ets',import.meta.url),'utf8');
  const method=source.match(/^  private placeCurrentFolder\([\s\S]+?^  \}/m)[0];
  class Frame { constructor(run){this.run=run;} }
  const Page=new Function('FolderLayoutFrame','ScrollAlign','return '+stripTypeScriptTypes('class Page {'+method+'}'))(Frame,{END:'end'});
  const page=new Page(),frames=[],calls=[];let current=true;
  Object.assign(page,{filePathIdentity:'scope/weather',pathCrumbs:[{},{},{}],workspace:{isCurrent:()=>current},
    folderScroller:{scrollToIndex:(...args)=>calls.push(args)},getUIContext:()=>({postFrameCallback:f=>frames.push(f)})});
  const layout=(owner,width,height=44)=>page.placeCurrentFolder(owner,{width,height});
  layout('scope/weather',0);assert.equal(frames.length,0);
  layout('scope/weather',214);layout('scope/weather',214);assert.equal(frames.length,1);
  frames.shift().run();assert.deepEqual(calls,[[2,false,'end']]);
  layout('scope/weather',214);assert.equal(frames.length,0,'reading back toward home is not interrupted');
  layout('scope/weather',186,53.3);
  page.filePathIdentity='scope/another';layout('scope/another',186,53.3);
  frames.shift().run();assert.equal(calls.length,1,'a retired path cannot scroll its sibling');
  frames.shift().run();assert.equal(calls.length,2);
  layout('scope/another',180,53.3);current=false;frames.shift().run();assert.equal(calls.length,2);
  assert.match(source,/listDirection\(Axis.Horizontal\)\.stackFromEnd\(true\)\.alignListItem\(ListItemAlign.Center\)/);
});

test('folder history traverses above the session folder, clears stale rows and invalidates forward on a new branch',async(t)=>{
  const {workspace,state}=fixture(t);
  await waitForTurn();
  state.handle=async call=>{
    if (call.path.includes('/fs?')) {
      const path=new URL(call.path,'https://test.invalid').searchParams.get('path');
      return {path,entries:[{name:'source',dir:true}]};
    }
  };
  await workspace.openPath('/repo/Sources');
  assert.equal(workspace.currentPath,'/repo/Sources');
  await workspace.openPath('/repo/Sources/App');
  await workspace.historyFolder(false);assert.equal(workspace.currentPath,'/repo/Sources');
  await workspace.historyFolder(true);assert.equal(workspace.currentPath,'/repo/Sources/App');
  await workspace.historyFolder(false);await workspace.openPath('/repo/Tests');assert.deepEqual(workspace.folderForward,[]);
  await workspace.openPath('/repo');workspace.openParent();await waitForTurn();assert.equal(workspace.currentPath,'/');
  assert.equal(parentFolder('/'),'');
  assert.deepEqual(folderCrumbs('/Users/me/code/weather','/Users/me').map(x=>[x.title,x.path]),
    [['~','/Users/me'],['code','/Users/me/code'],['weather','/Users/me/code/weather']]);
  assert.deepEqual(folderCrumbs('C:\\Users\\me\\repo','C:\\Users\\me').map(x=>x.path),['C:\\Users\\me','C:\\Users\\me\\repo']);
  assert.equal(parentFolder('C:\\one'),'C:\\');
  assert.equal(parentFolder('\\\\host\\share\\one'),'\\\\host\\share');
  assert.equal(parentFolder('\\\\host\\share'),'');
  assert.ok(state.calls.every(call=>call.method==='GET'));
  workspace.hide();
});

test('recursive file search preserves relative scope, derives folders, respects hidden files, and drops a stale response after navigation',async(t)=>{
  const {workspace,state}=fixture(t);await waitForTurn();let resolve;
  state.handle=async call=>{
    if (call.path.includes('/fs/find')) return new Promise(r=>{ resolve=r; });
    if (call.path.includes('/fs?')) return {path:new URL(call.path,'https://test.invalid').searchParams.get('path'),entries:[]};
  };
  const read=workspace.loadFileIndex();await waitForTurn();await workspace.openPath('/repo/other');
  resolve({files:['wrong-owner.txt']});await read;
  assert.equal(workspace.findRoot,'');assert.deepEqual(workspace.findNames,[]);
  const names=['Sources/a.swift','Sources/deep/b.swift','.hidden/file.swift','../bad.swift','/absolute.swift','C:\\unsafe.swift','Sources/a.swift','readme','readme.archive'];
  const idx=indexWorkspaceFiles(names,false);
  assert.deepEqual(findWorkspaceFiles(idx,'deep').map(x=>[x.relative,x.directory]),[['Sources/deep',true],['Sources/deep/b.swift',false]]);
  assert.deepEqual(findWorkspaceFiles(idx,'swift').map(x=>x.relative),['Sources/a.swift','Sources/deep/b.swift']);
  assert.deepEqual(findWorkspaceFiles(indexWorkspaceFiles(names,true),'.hidden').map(x=>x.relative),['.hidden','.hidden/file.swift']);
  assert.equal(findWorkspaceFiles(idx,'readme',1)[0].relative,'readme');workspace.hide();
});

test('a status refresh retains the commit page only for the same history, and commit inspection drops the previous selection',async(t)=>{
  const {workspace,state}=fixture(t);
  const sha=n=>n.toString(16).padStart(40,'0');
  let base=1, release, oldShow;
  state.handle=async call=>{
    if (call.path.includes('/git/status')) return {is_repo:true,branch:'main',commits:Array.from({length:30},(_,i)=>({hash:sha(base+i),subject:'row '+(base+i)})),files:[]};
    if (call.path.includes('/git/log')) { assert.equal(new URL(call.path,'https://test.invalid').searchParams.get('skip'),'30');return new Promise(r=>{release=r}); }
    if (call.path.includes('/git/show')) {
      const id=new URL(call.path,'https://test.invalid').searchParams.get('hash');if(id===sha(1))return new Promise(r=>{oldShow=r});
      return {commit:{hash:id,subject:'selected'},files:[],diff:'selected diff'};
    }
  };
  workspace.selectTab(1);await waitForTurn();assert.equal(workspace.gitCommits.length,30);assert.equal(workspace.gitMoreCommits,true);
  const old=workspace.showGitCommit(sha(1));await waitForTurn();await workspace.showGitCommit(sha(2));
  oldShow({commit:{hash:sha(1)},files:[],diff:'wrong diff'});await old;assert.equal(workspace.gitShow.diff,'selected diff');
  const page=workspace.olderGitCommits();await waitForTurn();release({commits:[{hash:sha(30)},{hash:sha(31)}],has_more:false});await page;
  assert.equal(workspace.gitCommits.length,31);assert.equal(workspace.gitMoreCommits,false);
  await workspace.loadGit();assert.equal(workspace.gitCommits.length,31);
  base=5;await workspace.loadGit();assert.equal(workspace.gitCommits.length,30);assert.equal(workspace.gitMoreCommits,true);
  const stale=workspace.olderGitCommits();await waitForTurn();base=70;await workspace.loadGit();
  release({commits:[{hash:sha(888)}],has_more:false});await stale;assert.equal(workspace.gitCommits.length,30);
  assert.equal(workspace.gitCommits[0].hash,sha(70));assert.ok(state.calls.every(call=>call.method==='GET'));workspace.hide();
});

test('switching between staged and working-tree patches cannot display the wrong half, and line numbers restart at each hunk',async(t)=>{
  const {workspace,state}=fixture(t);const pending=[];
  state.handle=async call=>{
    if(call.path.includes('/git/status'))return {is_repo:true,branch:'main',files:[{path:'Sources/App.swift',index:'M',worktree:'M'}],commits:[]};
    if(call.path.includes('/git/diff?'))return new Promise(r=>pending.push({staged:new URL(call.path,'https://test.invalid').searchParams.get('staged'),resolve:r}));
  };
  workspace.selectTab(1);await waitForTurn();
  const a=workspace.openGitDiff(workspace.gitFiles[0],false);await waitForTurn();
  const b=workspace.openGitDiff(workspace.gitFiles[0],true);await waitForTurn();
  pending[1].resolve({diff:'staged patch'});await b;pending[0].resolve({diff:'stale working patch'});await a;
  assert.deepEqual(pending.map(x=>x.staged),['0','1']);assert.equal(workspace.gitDiff,'staged patch');
  const c=workspace.loadGitDiff();await waitForTurn();workspace.closeGitDiff();pending[2].resolve({diff:'closed'});await c;
  assert.equal(workspace.gitDiff,'');assert.equal(workspace.gitDiffBusy,false);
  const patch='--- a/a\n+++ b/a\n@@ -8,2 +12,2 @@\n-removed\n+added\n both\n@@ -22 +90 @@\n next';
  assert.deepEqual(patchLines(patch).map(v=>[v.kind,v.oldLine,v.newLine]),[
    ['meta','',''],['meta','',''],['hunk','',''],['removed','8',''],['added','','12'],['context','9','13'],['hunk','',''],['context','22','90']]);
  assert.ok(state.calls.every(call=>call.method==='GET'));workspace.hide();
});

test('folder changes replace names, symlink targets and modification times as one listing even when the previous folder returns late',async(t)=>{
  const {workspace,state}=fixture(t);
  await waitForTurn();let finishOld;
  state.handle=async call=>{
    if (!call.path.includes('/fs?')) return;
    const path=new URL(call.path,'https://fixture.invalid').searchParams.get('path');
    if (path==='/repo/old') return new Promise(resolve=>{finishOld=resolve});
    return {path,entries:[{name:'name with space.md',dir:false,mtime:'2026-11-20T06:41:00Z',symlink:true,link_target:'../README.md',link_broken:false,size:12}]};
  };
  const old=workspace.openPath('/repo/old');await waitForTurn();assert.deepEqual(workspace.entries,[]);
  await workspace.openPath('/repo/new');finishOld({path:'/repo/old',entries:[{name:'stale.md',mtime:'2023-01-01T00:00:00Z'}]});await old;
  assert.equal(workspace.currentPath,'/repo/new');
  assert.deepEqual(workspace.entries.map(f=>[f.name,f.path,f.mtime,f.linkTarget,f.linkBroken]),[
    ['name with space.md','/repo/new/name with space.md','2026-11-20T06:41:00Z','../README.md',false]]);
  const {workspaceAgeMinutes}=await import('../entry/src/main/ets/models/WorkspaceBrowser.ets');
  const now=Date.parse('2026-11-20T06:43:30Z');assert.equal(workspaceAgeMinutes(workspace.entries[0].mtime,now),2);
  assert.equal(workspaceAgeMinutes('0001-01-01T00:00:00Z',now),-1);assert.equal(workspaceAgeMinutes('not-a-date',now),-1);
  const index=indexWorkspaceFiles(['one\\two.cs','\\\\server\\share\\no.cs'],false,true);
  assert.deepEqual(findWorkspaceFiles(index,'two').map(h=>h.relative),['one/two.cs']);
  assert.deepEqual(findWorkspaceFiles(indexWorkspaceFiles(['literal\\backslash.txt'],false),'literal').map(h=>h.relative),['literal\\backslash.txt']);
  workspace.hide();
});

test('commit file navigation selects the matching immutable patch, including missing, deleted and renamed paths', async () => {
  const {commitFilePatch} = await import('../entry/src/main/ets/models/WorkspaceBrowser.ets');
  const added = 'diff --git a/first file b/first file\n--- /dev/null\n+++ b/first file\n@@ -0,0 +1 @@\n+first';
  const deleted = 'diff --git a/deleted b/deleted\n--- a/deleted\n+++ /dev/null\n@@ -1 +0,0 @@\n-old';
  const renamed = 'diff --git a/old b/renamed b/prefix\nsimilarity index 100%\nrename from old\nrename to renamed b/prefix';
  const encoded = String.raw`diff --git "a/\303\251" "b/\303\251"
--- "a/\303\251"
+++ "b/\303\251"
@@ -1 +1 @@
-old
+nouveau`;
  const patch = [added,deleted,renamed,encoded].join('\n');
  assert.equal(commitFilePatch(patch,'first file'),added);
  assert.equal(commitFilePatch(patch,'deleted'),deleted);
  assert.equal(commitFilePatch(patch,'renamed b/prefix'),renamed);
  assert.equal(commitFilePatch(patch,'é'),encoded);
  assert.equal(commitFilePatch(patch,'prefix'),'');
  assert.equal(commitFilePatch(patch,'missing'),'');
  assert.equal(patchLines(added, true)[0].kind,'hunk');
  assert.equal(patchLines('Binary files differ', true)[0].text,'Binary files differ');
  assert.equal(patchLines(added)[0].kind,'meta');
});

test('file and folder marks use the first changed descendant in this repository and expire with its owner', async (t) => {
  const files = [
    {path: 'Sources/Sub/App.swift', index: '.', worktree: 'M'},
    {path: 'Sources/Other.swift', index: 'A', worktree: '.'},
    {path: 'Readme.md', index: '?', worktree: '?'}
  ];
  const {workspace, state} = fixture(t, {handle: ({path}) => path.includes('/git/status') ? {is_repo:true, root:'/repo', files} : undefined});
  await waitForTurn();
  assert.equal(workspace.fileGitMark({path:'/repo/Sources'}), 'M');
  assert.equal(workspace.fileGitMark({path:'/repo/Sources/Sub'}), 'M');
  assert.equal(workspace.fileGitMark({path:'/repo/Sources/Other.swift'}), 'A');
  assert.equal(workspace.fileGitMark({path:'/repo/Readme.md'}), 'U');
  assert.equal(workspace.fileGitMark({path:'/repo/Source'}), '');
  const pending = Promise.withResolvers();
  state.handle = ({path}) => path.includes('/git/status') ? pending.promise : undefined;
  const refresh = workspace.loadFileGitMarks();
  workspace.selectTab(1);
  pending.resolve({is_repo:true, root:'/repo', files:[{path:'Sources',index:'D',worktree:'.'}]});
  await refresh;
  assert.equal(workspace.fileGitMark({path:'/repo/Sources'}), 'M');
  workspace.hide();
});

test('a branch pull request is owner-scoped, cached by pushed head and creatable only from a confirmed pushed branch', async (t) => {
  let branch = 'feature', ahead = 1, currentPR = null;
  const {workspace, state} = fixture(t, {handle: (call) => {
    if (call.path.includes('/git/status')) return {is_repo:true, root:'/repo', branch, upstream:'origin/'+branch, ahead, head:{hash:branch}, files:[], commits:[]};
    if (call.path.includes('/git/pr?')) return {branch, pr:currentPR};
    if (call.path.endsWith('/git/pr') && call.method==='POST') {
      currentPR={number:7, title:call.body.title}; return {branch,pr:currentPR};
    }
  }});
  workspace.selectTab(1);
  await waitForTurn();
  assert.equal(workspace.branchPushedForPr(),false);
  assert.equal(await workspace.createPullRequest(branch,'Reviewed','Body','main',true),false);
  await workspace.loadGit();
  assert.equal(state.calls.filter(c=>c.path.includes('/git/pr?')).length,1);
  ahead=0;
  await workspace.loadGit();
  await waitForTurn();
  assert.equal(workspace.branchPushedForPr(),true);
  assert.equal(await workspace.createPullRequest('other','Reviewed','Body','main',true),false);
  assert.equal(await workspace.createPullRequest(branch,'  Reviewed  ','Body','main',true),true);
  await waitForTurn();
  assert.equal(workspace.gitPrAnswer.pr.number,7);
  assert.equal(await workspace.createPullRequest(branch,'Duplicate','Body','main',true),false);
  const writes=state.calls.filter(c=>c.method==='POST' && c.path.endsWith('/git/pr'));
  assert.equal(writes.length,1);
  assert.deepEqual(writes[0].body,{cwd:'/repo',title:'Reviewed',body:'Body',base:'main',draft:true});
  const delayed=Promise.withResolvers();
  state.handle=({path})=> path.includes('/git/pr?') ? delayed.promise : undefined;
  const refresh=workspace.loadGitPullRequest(true);
  workspace.selectTab(0);
  delayed.resolve({branch,pr:{number:42}});
  await refresh;
  assert.equal(workspace.gitPrAnswer.pr.number,7);
  workspace.hide();
});

test('the Git footer stages every reported path once and unstages only when all changes were already staged',async(t)=>{
  let files=[{path:'a',index:'M',worktree:'.'},{path:'b',index:'M',worktree:'M'}];
  const status=()=>({is_repo:true,root:'/repo',branch:'main',files,commits:[]});
  const {workspace,state}=fixture(t, {handle(call){
    if (call.method==='POST' && call.path.endsWith('/git/stage')) {
      files=files.map(file=>({...file,index:call.body.unstage ? '.' : 'M',worktree:call.body.unstage ? 'M' : '.'}));
      return {status:status()};
    }
    if (call.path.includes('/git/status')) return status();
  }});
  workspace.selectTab(1); await waitForTurn();
  assert.equal(workspace.allFilesStaged(),false);
  assert.equal(await workspace.toggleAllGitFiles(),true); await waitForTurn();
  assert.equal(workspace.allFilesStaged(),true);
  assert.equal(await workspace.toggleAllGitFiles(),true);
  assert.deepEqual(state.calls.filter(c=>c.method==='POST').map(c=>c.body),[
    {cwd:'/repo',paths:['a','b']},{cwd:'/repo',paths:['a','b'],unstage:true}]);
  workspace.hide();
});

test('pull uses the tracked checkout, installs the returned status, and works on Hubs predating git_write',async(t)=>{
  let behind=2;
  const status=()=>({is_repo:true,root:'/repo',branch:'main',upstream:'origin/main',behind,files:[],commits:[{hash:behind?'old':'new'}]});
  const {workspace,state}=fixture(t, {features:[],handle:call=>{
    if(call.path.includes('/git/status')) return status();
    if(call.path.endsWith('/git/pull')){
      assert.equal(call.method,'POST');assert.deepEqual(call.body,{cwd:'/repo'});
      const updated=behind>0;behind=0;return {updated,status:status()};
    }
  }});
  workspace.selectTab(1);await waitForTurn();
  assert.equal(workspace.canWriteGit(),false);assert.equal(workspace.canPullGit(),true);
  assert.equal(await workspace.pullGit(),true);
  assert.equal(workspace.gitPullState,'updated');assert.equal(workspace.gitStatus.behind,0);assert.equal(workspace.gitCommits[0].hash,'new');
  assert.equal(await workspace.pullGit(),true);assert.equal(workspace.gitPullState,'current');
  assert.equal(state.calls.filter(c=>c.path.endsWith('/git/pull')).length,2);
});

test('pull rejects missing and deleted upstreams, read-only sessions and a branch changed before dispatch',async(t)=>{
  const {workspace,state}=fixture(t);
  workspace.selectTab(1);await waitForTurn();
  const tracked={is_repo:true,root:'/repo',branch:'main',upstream:'origin/main',files:[],commits:[]};
  for(const change of [{upstream:''},{gone:true},{branch:''}]){
    workspace.gitStatus={...tracked,...change};assert.equal(await workspace.pullGit(),false);
  }
  workspace.gitStatus=tracked;
  const readOnly=fixture(t, {session:{read_only:true}});
  readOnly.workspace.selectTab(1);await waitForTurn();readOnly.workspace.gitStatus=tracked;
  assert.equal(await readOnly.workspace.pullGit(),false);
  state.beforeDispatch=()=>{workspace.gitStatus={...tracked,branch:'another',upstream:'origin/another'};};
  assert.equal(await workspace.pullGit(),false);
  assert.equal(state.calls.filter(c=>c.path.endsWith('/git/pull')).length,0);
});

test('pull reports a refused dirty checkout and cannot apply an in-flight reply to another branch',async(t)=>{
  const tracked={is_repo:true,root:'/repo',branch:'main',upstream:'origin/main',files:[],commits:[]};
  let pending,first=true;
  const {workspace,state}=fixture(t, {handle:call=>{
    if(call.path.includes('/git/status')) return tracked;
    if(call.path.endsWith('/git/pull')){
      if(first){first=false;throw new HttpFailure(409,'dirty_worktree');}
      return new Promise(resolve=>{pending=resolve;});
    }
  }});
  workspace.selectTab(1);await waitForTurn();assert.equal(await workspace.pullGit(),false);assert.equal(workspace.gitWriteState,'failed');
  assert.equal(workspace.hasGitPullIssue(),true);
  const attempt=workspace.pullGit();await waitForTurn();assert.equal(workspace.gitPullState,'pulling');
  assert.equal(await workspace.pullGit(),false);
  assert.equal(workspace.gitPullState,'pulling');
  workspace.gitStatus={...tracked,branch:'other',upstream:'origin/other'};
  pending({status:tracked,updated:true});await attempt;
  assert.equal(workspace.gitStatus.branch,'other');assert.equal(workspace.gitPullState,'');
  assert.equal(state.calls.filter(c=>c.path.endsWith('/git/pull')).length,2);
});

test('pull rechecks dirty files on the original checkout before dispatching a write',async(t)=>{
  let files=[{path:'owned.txt',index:'.',worktree:'M'}];
  const status=()=>({is_repo:true,root:'/repo',branch:'main',upstream:'origin/main',files,commits:[]});
  const {workspace,state}=fixture(t, {handle:call=>{
    if(call.path.includes('/git/status')) return status();
    if(call.path.endsWith('/git/pull')) return {updated:false,status:status()};
  }});
  workspace.selectTab(1);await waitForTurn();
  assert.equal(await workspace.pullGit(),false);
  assert.equal(workspace.gitPullState,'failed');
  assert.equal(workspace.gitWriteError,'session_git_pull_uncommitted_changes');
  assert.equal(state.calls.filter(c=>c.path.endsWith('/git/pull')).length,0);
  files=[];assert.equal(await workspace.pullGit(),true);
  assert.equal(workspace.gitPullState,'current');
  assert.equal(workspace.hasGitPullIssue(),false);
  assert.equal(state.calls.filter(c=>c.path.endsWith('/git/pull')).length,1);
});

test('branch feedback distinguishes a definite refusal from an unconfirmed pull',async(t)=>{
  let branch='main';
  const status=()=>({is_repo:true,root:'/repo',branch,upstream:'origin/'+branch,files:[],commits:[]});
  let denied=true;
  const {workspace,state}=fixture(t, {handle:call=>{
    if (call.path.includes('/git/status')) return status();
    if (call.path.endsWith('/git/pull')) {
      if (denied) throw new HttpFailure(409,'not_fast_forward');
      throw new HttpFailure(0,'result_unknown',true);
    }
  }});
  workspace.selectTab(1);await waitForTurn();
  assert.equal(await workspace.pullGit(),false);
  assert.equal(workspace.gitPullState,'failed');
  assert.equal(workspace.gitWriteError,'session_git_pull_not_fast_forward');
  assert.equal(workspace.canPullGit(),true);
  branch='release';await workspace.loadGit();
  assert.equal(workspace.gitPullState,'');
  assert.equal(workspace.gitWriteError,'');
  denied=false;assert.equal(await workspace.pullGit(),false);
  assert.equal(workspace.gitPullState,'unknown');
  assert.equal(workspace.gitWriteState,'unknown');
  assert.equal(workspace.canPullGit(),false);
  assert.equal(await workspace.pullGit(),false);
  assert.equal(state.calls.filter(call=>call.path.endsWith('/git/pull')).length,2);
});

test('terminal_control handles Hub state "fitted" and "taken" with server error cleanly', async (t) => {
  const { repository, workspace } = fixture(t, { features: ['terminal_stream', 'terminal_control', 'terminal_fit'] });
  const sent = [];
  repository.transport = { send: (raw) => sent.push(JSON.parse(raw)) };
  try {
    workspace.onConnected();
    workspace.selectTab(2);
    workspace.setTerminalControl(true);
    const sub = sent.filter((m) => m.type === 'terminal_subscribe').pop();
    assert.equal(sub?.fit, true);

    workspace.onEvent({ type: 'terminal_control', machine_id: 'm1', session_id: 's1', state: 'fitted', cols: 44, rows: 28 });
    await waitForTurn();
    assert.equal(workspace.terminalControlState, 'fitted');
    assert.equal(workspace.terminalFitted, true);
    assert.equal(workspace.terminalFitCols, 44);
    assert.equal(workspace.terminalFitRows, 28);
    assert.equal(workspace.terminalTakenBack, false);

    workspace.onEvent({ type: 'terminal_control', machine_id: 'm1', session_id: 's1', state: 'taken', error: 'Control taken at desktop' });
    assert.equal(workspace.terminalTakenBack, true);
    assert.equal(workspace.terminalControlRequested, false);
    assert.equal(workspace.terminalControlState, 'taken');
    assert.equal(workspace.terminalFitted, false);
    assert.equal(workspace.terminalFitCols, 0);
    assert.equal(workspace.terminalFitRows, 0);
    assert.equal(workspace.terminalError, 'Control taken at desktop');
  } finally {
    workspace.hide();
  }
});

test('hidden terminal defers renderTerminal while advancing seq and flushes exactly once on resume', () => {
  const workspace = new SessionWorkspace();
  workspace.bind({
    connected: true,
    features: [],
    selected: session('s-hidden', { capabilities: { files: true, git: true, terminal: true } }),
    profile: { id: 'p1', manager: 'work' },
    connectionGeneration: () => 1,
    scope: () => 'p1',
    owns: () => true,
    target: () => 'm1/s-hidden',
    captureView: () => ({ read: async () => '', write: async () => {}, valid: () => true }),
    repo: () => ({ call: async () => ({}), send: () => {}, subscribe: () => () => {} })
  });
  let renderCalls = 0;
  const origRender = workspace.renderTerminal.bind(workspace);
  workspace.renderTerminal = () => { renderCalls++; return origRender(); };
  workspace.terminalGridCols = 40;
  workspace.terminalGridRows = 10;
  workspace.resetTerminalGrid(40, 10);
  workspace.setTerminalRenderVisible(false);

  for (let i = 1; i <= 100; i++) {
    workspace.receiveTerminal({
      epoch: 'ep1',
      seq: i,
      full: i === 1,
      cols: 40,
      rows: 10,
      data: Buffer.from(`L${i}\r\n`, 'utf8').toString('base64')
    });
  }
  assert.equal(renderCalls, 0, 'hidden terminal must perform 0 renderTerminal calls');
  assert.equal(workspace.terminalSeq, 100);

  workspace.setTerminalRenderVisible(true);
  assert.equal(renderCalls, 1, 'resume must render exactly once');
  assert.match(workspace.terminalText, /L100/);
});

test('isWithinFolderPath handles filesystem roots, UNC shares, and Windows case/separator rules', async () => {
  const { isWithinFolderPath } = await import('../entry/src/main/ets/models/WorkspaceBrowser.ets');
  assert.equal(isWithinFolderPath('/', '/etc/hosts'), true);
  assert.equal(isWithinFolderPath('/', '/'), true);
  assert.equal(isWithinFolderPath('/', 'relative/path'), false);
  assert.equal(isWithinFolderPath('/repo/', '/repo/sub'), true);
  assert.equal(isWithinFolderPath('/repo', '/repo2'), false);
  assert.equal(isWithinFolderPath('/Repo', '/repo/sub'), false);

  assert.equal(isWithinFolderPath('C:\\', 'C:\\Users\\app'), true);
  assert.equal(isWithinFolderPath('C:\\', 'C:\\'), true);
  assert.equal(isWithinFolderPath('C:/', 'c:\\Users\\app'), true);
  assert.equal(isWithinFolderPath('C:\\', 'D:\\Users\\app'), false);
  assert.equal(isWithinFolderPath('C:\\Repo', 'c:/repo/sub/file.txt'), true);
  assert.equal(isWithinFolderPath('C:\\Repo', 'C:\\Repo2\\file.txt'), false);
  assert.equal(isWithinFolderPath('\\\\Host\\Share', '\\\\host\\share\\dir'), true);
  assert.equal(isWithinFolderPath('\\\\Host\\Share', '\\\\host\\share2\\dir'), false);
  assert.equal(isWithinFolderPath('', '/repo'), false);
  assert.equal(isWithinFolderPath('/repo', ''), false);
});

test('commitFilePatch handles CRLF diffs, single-side quoted diff --git headers, and quoted combined diff headers', async () => {
  const { commitFilePatch } = await import('../entry/src/main/ets/models/WorkspaceBrowser.ets');
  const crlfFirst = [
    'diff --git a/src/a.ts b/src/a.ts',
    '--- a/src/a.ts',
    '+++ b/src/a.ts',
    '@@ -1 +1 @@',
    '-old',
    '+new'
  ].join('\r\n');
  const crlfSecond = [
    'diff --git a/src/b.ts b/src/b.ts',
    '--- a/src/b.ts',
    '+++ b/src/b.ts',
    '@@ -1 +1 @@',
    '-x',
    '+y'
  ].join('\r\n');
  assert.equal(commitFilePatch(crlfFirst + '\r\n' + crlfSecond, 'src/a.ts'), crlfFirst);
  assert.equal(commitFilePatch(crlfFirst + '\r\n' + crlfSecond, 'src/b.ts'), crlfSecond);

  const dstQuotedOnly = String.raw`diff --git a/assets/old.png "b/assets/\303\251.png"
Binary files a/assets/old.png and "b/assets/\303\251.png" differ`;
  const srcQuotedOnly = String.raw`diff --git "a/assets/\303\251.png" b/assets/new name.png
Binary files "a/assets/\303\251.png" and b/assets/new name.png differ`;
  const combinedQuoted = String.raw`diff --cc "docs/\303\251.png"
Binary files differ`;
  const combinedLongQuoted = String.raw`diff --combined "docs/more \303\251.png"
Binary files differ`;
  const mixed = [dstQuotedOnly, srcQuotedOnly, combinedQuoted, combinedLongQuoted].join('\n');
  assert.equal(commitFilePatch(mixed, 'assets/é.png'), dstQuotedOnly);
  assert.equal(commitFilePatch(mixed, 'assets/new name.png'), srcQuotedOnly);
  assert.equal(commitFilePatch(mixed, 'docs/é.png'), combinedQuoted);
  assert.equal(commitFilePatch(mixed, 'docs/more é.png'), combinedLongQuoted);
});

test('patchLines resets hunk numbering across diff --cc / diff --combined boundaries and strips CRLF', async () => {
  const { patchLines } = await import('../entry/src/main/ets/models/WorkspaceBrowser.ets');
  const multi = [
    'diff --git a/first.ts b/first.ts',
    '--- a/first.ts',
    '+++ b/first.ts',
    '@@ -1 +1 @@',
    '-a',
    '+b',
    'diff --cc second.ts',
    '--- a/second.ts',
    '+++ b/second.ts',
    '@@ -5 +5 @@',
    '-old',
    '+new',
    'diff --combined third.ts',
    '--- a/third.ts',
    '+++ b/third.ts'
  ].join('\r\n');
  const parsed = patchLines(multi);
  assert.ok(parsed.every((line) => !line.text.endsWith('\r')));
  assert.deepEqual(
    parsed.map((line) => [line.kind, line.oldLine, line.newLine, line.text]),
    [
      ['meta', '', '', 'diff --git a/first.ts b/first.ts'],
      ['meta', '', '', '--- a/first.ts'],
      ['meta', '', '', '+++ b/first.ts'],
      ['hunk', '', '', '@@ -1 +1 @@'],
      ['removed', '1', '', '-a'],
      ['added', '', '1', '+b'],
      ['meta', '', '', 'diff --cc second.ts'],
      ['meta', '', '', '--- a/second.ts'],
      ['meta', '', '', '+++ b/second.ts'],
      ['hunk', '', '', '@@ -5 +5 @@'],
      ['removed', '5', '', '-old'],
      ['added', '', '5', '+new'],
      ['meta', '', '', 'diff --combined third.ts'],
      ['meta', '', '', '--- a/third.ts'],
      ['meta', '', '', '+++ b/third.ts']
    ]
  );
});

test('saveMachineFileContent revalidates selectedFile and fileReadEpoch after PUT (save A -> open B race)', async (t) => {
  let resolvePutA;
  const files = {
    '/repo/a.txt': { name: 'a.txt', text: 'content A v1', size: 12, mime: 'text/plain', revision: 'rev-a1', mtime: '2026-12-28T10:00:00Z', sha256: 'sha-a1' },
    '/repo/b.txt': { name: 'b.txt', text: 'content B v1', size: 12, mime: 'text/plain', revision: 'rev-b1', mtime: '2026-12-28T10:01:00Z', sha256: 'sha-b1' },
  };
  const { workspace } = fixture(t, {
    features: ['file_write', 'file_edit'],
    handle: (call) => {
      if (call.method === 'GET' && call.path.includes('/file?')) {
        const match = /path=([^&]+)/.exec(call.path);
        const p = decodeURIComponent(match[1]);
        return files[p];
      }
      if (call.method === 'PUT' && call.path.endsWith('/files/content')) {
        return new Promise((resolve) => {
          resolvePutA = resolve;
        });
      }
      return undefined;
    },
  });

  // 1. Open file A and start saving A.
  await workspace.openFile('/repo/a.txt', 'a.txt');
  assert.equal(workspace.selectedFile, '/repo/a.txt');
  assert.equal(workspace.selectedFileText, 'content A v1');
  const saveAPromise = workspace.saveMachineFileContent('  /repo/a.txt  ', 'content A v2', '2026-12-28T10:00:00Z', 'sha-a1', 'rev-a1');
  await waitForTurn();

  // 2. While A's PUT is in flight, user opens file B.
  await workspace.openFile('/repo/b.txt', 'b.txt');
  assert.equal(workspace.selectedFile, '/repo/b.txt');
  assert.equal(workspace.selectedFileText, 'content B v1');
  assert.equal(workspace.selectedFileRevision, 'rev-b1');

  // 3. A's PUT now resolves: selection changed to B, so A settles as request_updated and MUST NOT overwrite B!
  resolvePutA({ path: '/repo/a.txt', canonical_path: '/repo/a.txt', revision: 'rev-a2', mtime: '2026-12-28T10:02:00Z', sha256: 'sha-a2', size: 12 });
  const outcomeA = await saveAPromise;
  assert.equal(outcomeA.ok, false);
  assert.equal(outcomeA.error, 'request_updated');
  assert.equal(workspace.selectedFile, '/repo/b.txt');
  assert.equal(workspace.selectedFileText, 'content B v1', 'saving A must not overwrite B text');
  assert.equal(workspace.selectedFileRevision, 'rev-b1', 'saving A must not overwrite B revision');
  assert.equal(workspace.selectedFileMtime, '2026-12-28T10:01:00Z', 'saving A must not overwrite B mtime');
  assert.equal(workspace.selectedFileSha256, 'sha-b1', 'saving A must not overwrite B sha256');

  // 4a. Same-file reopen race: start saving B, reopen B (newer selectionRevision + fileReadEpoch), then resolve older PUT -> newer read wins!
  const saveBPromise = workspace.saveMachineFileContent('/repo/b.txt', 'stale B edit', '2026-12-28T10:01:00Z', 'sha-b1', 'rev-b1');
  await waitForTurn();
  files['/repo/b.txt'] = { name: 'b.txt', text: 'fresh reloaded B v3', size: 19, mime: 'text/plain', revision: 'rev-b3', mtime: '2026-12-28T10:03:00Z', sha256: 'sha-b3' };
  await workspace.openFile('/repo/b.txt', 'b.txt');
  assert.equal(workspace.selectedFileText, 'fresh reloaded B v3');

  resolvePutA({ path: '/repo/b.txt', canonical_path: '/repo/b.txt', revision: 'rev-b2-stale', mtime: '2026-12-28T10:02:30Z', sha256: 'sha-b2-stale', size: 12 });
  const outcomeB = await saveBPromise;
  assert.equal(outcomeB.ok, false);
  assert.equal(outcomeB.error, 'request_updated');
  assert.equal(workspace.selectedFileText, 'fresh reloaded B v3', 'stale PUT for B must not clobber newer read generation');
  assert.equal(workspace.selectedFileRevision, 'rev-b3');
  assert.equal(workspace.selectedFileSha256, 'sha-b3');

  // 4b. In-place reload race (same selectionRevision, newer fileReadEpoch): older PUT must still not overwrite the newer reload!
  const saveReloadRace = workspace.saveMachineFileContent('/repo/b.txt', 'stale reload edit', '2026-12-28T10:03:00Z', 'sha-b3', 'rev-b3');
  await waitForTurn();
  files['/repo/b.txt'] = { name: 'b.txt', text: 'in-place reload B v4', size: 20, mime: 'text/plain', revision: 'rev-b4', mtime: '2026-12-28T10:03:30Z', sha256: 'sha-b4' };
  assert.equal(await workspace.reloadSelectedFile(), true);
  assert.equal(workspace.selectedFileText, 'in-place reload B v4');
  resolvePutA({ path: '/repo/b.txt', canonical_path: '/repo/b.txt', revision: 'rev-b3-stale', mtime: '2026-12-28T10:03:15Z', sha256: 'sha-b3-stale', size: 17 });
  const outcomeReloadRace = await saveReloadRace;
  assert.equal(outcomeReloadRace.ok, true);
  assert.equal(workspace.selectedFileText, 'in-place reload B v4', 'post-PUT fileReadEpoch check must preserve in-place reload');
  assert.equal(workspace.selectedFileRevision, 'rev-b4');
  assert.equal(workspace.selectedFileSha256, 'sha-b4');

  // 5. Normal uncontested save with whitespace-padded path still updates active selected file cleanly.
  const saveCleanP = workspace.saveMachineFileContent('  /repo/b.txt  ', 'clean B v5', '2026-12-28T10:03:30Z', 'sha-b4', 'rev-b4');
  await waitForTurn();
  resolvePutA({ path: '/repo/b.txt', canonical_path: '/repo/b.txt', revision: 'rev-b5', mtime: '2026-12-28T10:04:00Z', sha256: 'sha-b5', size: 10 });
  const cleanRes = await saveCleanP;
  assert.equal(cleanRes.ok, true);
  assert.equal(workspace.selectedFileText, 'clean B v5');
  assert.equal(workspace.selectedFileRevision, 'rev-b5');
  assert.equal(workspace.selectedFileSha256, 'sha-b5');
});

// File offsets are byte cursors within one revision, not positions in an evolving path.
const pagePath = '/repo/settings.txt';
const prefixPage = { path: pagePath, name: 'settings.txt', revision: 'v1', size: 8,
  offset: 0, next: 4, truncated: true, text: 'OLD\n', mime: 'text/plain' };
const tailPage = { ...prefixPage, offset: 4, next: 0, truncated: false, text: 'end\n' };
async function textReader(t, pages) {
  const offsets = [], writes = [];
  const { workspace } = fixture(t, { features: ['file_stream', 'file_edit', 'file_write'], handle(call) {
    if (call.path.includes('/file?')) {
      offsets.push(new URL(call.path, 'https://local.invalid').searchParams.get('offset'));
      const result = pages.shift();
      if (result instanceof Error) throw result;
      return result;
    }
    if (call.path.endsWith('/files/write')) {
      writes.push(call.body);
      return { path: pagePath, revision: 'saved', size: Buffer.byteLength(call.body.text) };
    }
  } });
  await workspace.openFile(pagePath, 'settings.txt');
  const more = async () => {
    workspace.loadMoreText();
    for (let i = 0; i < 10 && workspace.fileReadBusy; i++) await new Promise(setImmediate);
    assert.equal(workspace.fileReadBusy, false);
  };
  return { w: workspace, offsets, writes, more };
}

for (const [label, start, tail] of [
  ['the Go 2 MiB line boundary followed by a smaller replacement',
    { size: (2 << 20) + 32 }, { revision: 'v2', text: 'config=active\n', size: 18 }],
  ['equal-size replacement', {}, { revision: 'v2', sha256: 'foreign' }],
  ['version missing on the final page', {}, { revision: undefined }],
  ['new revision on a previously unversioned stream', { revision: undefined }, {}],
  ['a path change with an equal revision', {}, { path: '/repo/other.txt' }],
  ['non-adjacent byte offsets', {}, { offset: 3 }],
  ['missing server offset on continuation', {}, { offset: undefined }],
  ['a changed size without a new revision', {}, { size: 7, text: 'end' }],
  ['a changed modification time', { mtime: 'yesterday' }, { mtime: 'today' }],
  ['a changed whole-file digest', { sha256: 'original' }, { sha256: 'replacement' }],
  ['a binary replacement', {}, { text: undefined, data: 'dGVzdA==' }],
  ['a short tail without a cursor', {}, { text: 'x' }],
  ['a regressing cursor', {}, { truncated: true, next: 4, text: 'a' }],
  ['a UTF-16 cursor for a UTF-8 character', {}, { truncated: true, next: 5, text: '中' }]
]) test('R45 never compose mixed text pages after ' + label, async t => {
  const initial = { ...prefixPage, ...start };
  const { w, offsets, writes, more } = await textReader(t, [initial, { ...tailPage, ...tail }]);
  assert.equal(w.selectedFileText, 'OLD\n');
  assert.equal(w.fileEditEligibility().editable, false);
  await more();
  if (w.fileEditEligibility().editable) {
    await w.writeQuickFile(pagePath, w.selectedFileText + 'extra\n', false, w.selectedFileRevision);
  }
  assert.deepEqual(writes, [], 'mixed text must not be writable under the replacement revision');
  assert.equal(w.selectedFileText, initial.text);
  assert.equal(w.selectedFileRevision, initial.revision ?? '');
  assert.equal(w.selectedFileSize, initial.size);
  assert.equal(w.fileEditEligibility().editable, false);
  assert.equal(w.fileError, 'file_changed');
  assert.equal(w.fileHasMore, false);
  await more();
  assert.deepEqual(offsets, ['0', '4']);
});

test('R45 a failed continuation remains partial until a full reload replaces its content', async t => {
  const full = { ...prefixPage, text: 'NEW\nend\n', truncated: false, next: 0, revision: 'v2' };
  const { w, more, offsets } = await textReader(t, [prefixPage, { ...tailPage, revision: 'v2' }, full]);
  await more();
  assert.equal(w.fileEditEligibility().editable, false);
  assert.equal(await w.reloadSelectedFile(), true);
  assert.equal(w.fileError, '');
  assert.equal(w.selectedFileText, full.text);
  assert.equal(w.selectedFileRevision, 'v2');
  assert.equal(w.fileEditEligibility().editable, true);
  assert.deepEqual(offsets, ['0', '4', '0']);
});

test('R45 an unversioned multi-page preview stays readable but is never writable', async t => {
  const { w, more } = await textReader(t, [prefixPage, tailPage].map(page => ({ ...page, revision: undefined })));
  await more();
  assert.equal(w.selectedFileText, 'OLD\nend\n');
  assert.equal(w.fileHasMore, false);
  assert.equal(w.fileError, '');
  assert.equal(w.fileEditEligibility().editable, false);
});

test('R45 an unversioned full reload must not inherit the last open revision', async t => {
  const plain = { ...tailPage, offset: 0, size: 4 };
  const { w } = await textReader(t, [plain, { ...plain, text: 'new\n', revision: undefined }]);
  assert.equal(await w.reloadSelectedFile(), true);
  assert.equal(w.selectedFileText, 'new\n');
  assert.equal(w.selectedFileRevision, '');
  assert.equal(w.fileEditEligibility().editable, true);
});

test('R45 validated CRLF and multi-byte text pages remain editable without missing a byte', async t => {
  const parts = ['\uFEFF中\r\n', '😀', '!\n'];
  let cursor = 0;
  const pages = parts.map((text, i) => {
    const offset = cursor;
    cursor += Buffer.byteLength(text);
    return { ...prefixPage, text, size: Buffer.byteLength(parts.join('')), offset,
      next: i < 2 ? cursor : 0, truncated: i < 2 };
  });
  const { w, more, offsets } = await textReader(t, pages);
  await more();
  assert.equal(w.fileEditEligibility().editable, false);
  await more();
  assert.deepEqual(offsets, ['0', '8', '12']);
  assert.equal(w.selectedFileText, parts.join(''));
  assert.equal(w.fileEditEligibility().editable, true);
  assert.equal(w.fileError, '');
});

for (const again of [true,false]) test('R45 a late ' + (again ? 'reload' : 'continuation') + ' cannot update a new instance of the same file', async t => {
  const late = Promise.withResolvers();
  const plain = { ...tailPage, offset: 0, size: 4 };
  const { w } = await textReader(t, [again ? plain : prefixPage, late.promise, { ...plain, text: 'NEW\n', revision: 'v2' }]);
  const reload = again ? w.reloadSelectedFile() : w.loadMoreText();
  w.closeFile();
  await w.openFile(pagePath, 'settings.txt');
  late.resolve(again ? plain : tailPage);
  if (again) assert.equal(await reload, false);
  await new Promise(setImmediate);
  assert.equal(w.selectedFileText, 'NEW\n');
  assert.equal(w.selectedFileRevision, 'v2');
  assert.equal(w.fileEditEligibility().editable, true);
});

test('R45 malformed initial page size cannot grant write admission', async t => {
  const { w } = await textReader(t, [{ ...tailPage, offset: 0, text: 'x' }]);
  assert.equal(w.fileEditEligibility().editable, false);
  assert.equal(w.fileError, 'file_changed');
});

test('R45 file.read omits text on an empty text file, but a directory is not an edit buffer', async t => {
  const empty = { ...tailPage, offset: 0, size: 0, text: undefined, is_dir: false };
  const { w } = await textReader(t, [empty, { ...empty, is_dir: true }]);
  assert.equal(w.selectedFileIsText, true);
  assert.equal(w.selectedFileText, '');
  assert.equal(w.fileEditEligibility().editable, true);
  await w.openFile(pagePath, 'settings.txt');
  assert.equal(w.fileEditEligibility().editable, false);
});

test('R45 a transient page error offers a retry at the exact unconsumed byte offset', async t => {
  const { w, more, offsets } = await textReader(t, [prefixPage, new Error('offline'), tailPage]);
  await more();
  assert.equal(w.fileHasMore, true);
  assert.equal(w.selectedFileText, 'OLD\n');
  assert.equal(w.fileEditEligibility().editable, false);
  await more();
  assert.equal(w.selectedFileText, 'OLD\nend\n');
  assert.equal(w.fileError, '');
  assert.deepEqual(offsets, ['0', '4', '4']);
});

test('R45 a legacy clipped preview without a continuation stays visible but read-only', async t => {
  const { w } = await textReader(t, [{ ...prefixPage, next: undefined }]);
  assert.equal(w.selectedFileText, prefixPage.text);
  assert.equal(w.fileHasMore, false);
  assert.equal(w.fileEditEligibility().editable, false);
});

test('R45 the last page of a virtual file can report a previously unknown length', async t => {
  const { w, more } = await textReader(t, [{ ...prefixPage, size: 0 }, tailPage]);
  await more();
  assert.equal(w.selectedFileText, 'OLD\nend\n');
  assert.equal(w.selectedFileSize, 8);
  assert.equal(w.fileError, '');
});

test('R48 writeQuickFile and saveMachineFileContent recheck write permissions at journal dispatch', async t => {
  for (const kind of ['quick', 'cas']) {
    const { state, client, workspace } = fixture(t, {
      features: ['file_edit', 'file_write'],
      handle(call) {
        if (call.path.includes('/file?')) {
          return { name: 'a.txt', path: '/repo/a.txt', text: 'v1', revision: 'r1', mtime: 'm1', sha256: 's1', size: 2, mime: 'text/plain', editable: true };
        }
        return undefined;
      }
    });
    await waitForTurn();
    await workspace.openFile('/repo/a.txt', 'a.txt');
    state.calls.length = 0;

    // Session becomes read_only while mutation waits in the journal before dispatch.
    state.beforeDispatch = async () => { client.selected = session('s1', { read_only: true }); };
    if (kind === 'quick') {
      const res = await workspace.writeQuickFile('/repo/a.txt', 'v2', false, 'r1', 's1', false);
      assert.equal(res.ok, false);
      assert.equal(state.calls.filter(c => c.path.endsWith('/files/write')).length, 0);
    } else {
      const res = await workspace.saveMachineFileContent('/repo/a.txt', 'v2', 'm1', 's1', 'r1');
      assert.equal(res.ok, false);
      assert.equal(state.calls.filter(c => c.path.endsWith('/files/content')).length, 0);
    }
    workspace.hide();
  }
});

test('R48 writeQuickFile and saveMachineFileContent recheck file_write feature revocation at dispatch', async t => {
  for (const kind of ['quick', 'cas']) {
    const { state, client, workspace } = fixture(t, {
      features: ['file_edit', 'file_write'],
      handle(call) {
        if (call.path.includes('/file?')) {
          return { name: 'a.txt', path: '/repo/a.txt', text: 'v1', revision: 'r1', mtime: 'm1', sha256: 's1', size: 2, mime: 'text/plain', editable: true };
        }
        return undefined;
      }
    });
    await waitForTurn();
    await workspace.openFile('/repo/a.txt', 'a.txt');
    state.calls.length = 0;

    state.beforeDispatch = async () => { client.features = []; };
    if (kind === 'quick') {
      const res = await workspace.writeQuickFile('/repo/a.txt', 'v2', false, 'r1', 's1', false);
      assert.equal(res.ok, false);
      assert.equal(state.calls.filter(c => c.path.endsWith('/files/write')).length, 0);
    } else {
      const res = await workspace.saveMachineFileContent('/repo/a.txt', 'v2', 'm1', 's1', 'r1');
      assert.equal(res.ok, false);
      assert.equal(state.calls.filter(c => c.path.endsWith('/files/content')).length, 0);
    }
    workspace.hide();
  }
});

test('R48 same-generation socket replacement revokes text-mode control and fences queued text-mode keys', async t => {
  const { state, repository, workspace } = fixture(t, { features: ['terminal_control'] });
  try {
    workspace.selectTab(2);
    await waitForTurn();
    assert.equal(workspace.terminalTextMode, true);
    workspace.setTerminalControl(true);
    assert.equal(workspace.terminalControlRequested, true);
    assert.equal(workspace.terminalControlState, 'active');

    // Queue a text-mode /keys request and replace transport at the same generation while it waits in the journal.
    const gate = Promise.withResolvers();
    state.beforeDispatch = async () => gate.promise;
    const queued = workspace.submitTerminalInput('before-socket-swap');
    await waitForTurn();
    repository.transport = { sent: [], send(v) { this.sent.push(v); } };
    assert.equal(workspace.canControlTerminal(), false);
    workspace.onConnected();
    assert.equal(workspace.terminalControlRequested, false);
    assert.equal(workspace.terminalControlState, 'off');
    gate.resolve();
    assert.equal(await queued, false);
    assert.equal(state.calls.filter(c => c.path.endsWith('/keys')).length, 0);
  } finally { workspace.hide(); }
});

test('R48 queued fitted-terminal fallback keys are rejected at dispatch after control revocation or ABA', async t => {
  const { state, workspace } = fixture(t, { features: ['terminal_stream', 'terminal_control', 'terminal_fit'] });
  try {
    workspace.selectTab(2);
    workspace.setTerminalControl(true);
    workspace.onEvent({ type: 'terminal_control', machine_id: 'm1', session_id: 's1', state: 'fitted' });
    await waitForTurn();
    assert.equal(workspace.canUseFallbackKeys(), true);

    // Control revoked (and even re-granted via ABA) before dispatch must reject the queued fallback key.
    state.beforeDispatch = () => {
      workspace.setTerminalControl(false);
      workspace.setTerminalControl(true);
      workspace.onEvent({ type: 'terminal_control', machine_id: 'm1', session_id: 's1', state: 'fitted' });
    };
    assert.equal(await workspace.sendTerminalFallbackKeys(['enter'], 'stale-fitted-cmd'), false);
    assert.equal(state.calls.filter(c => c.path.endsWith('/keys')).length, 0);

    // Control stays active -> fallback key dispatches cleanly.
    assert.equal(await workspace.sendTerminalFallbackKeys(['enter'], 'live-fitted-cmd'), true);
    assert.equal(state.calls.filter(c => c.path.endsWith('/keys')).length, 1);
  } finally { workspace.hide(); }
});
