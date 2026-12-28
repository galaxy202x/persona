import './support/client-model-host.mjs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';
import assert from 'node:assert/strict';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers } from './support/test-resources.mjs';
import * as intel from '../entry/src/main/ets/core/CodeIntelligence.ts';

// Exercise actual session selection, workspace lifetimes and wire subscriptions with a memory-only transport.
registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/DetachedWindowSync.ts')) return resolveArkTSImport(specifier, context.parentURL);
    if (/\/(SessionWorkspace|FileTransfer|WorkspaceBrowser|RowBinding)\.ets$/.test(context.parentURL)) {
      if (['./HubRepository', '../platform/HubTransport'].includes(specifier))
        return { url: 'client-boundary:' + specifier, shortCircuit: true };
      if (specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { Wire, ResourceRow, HubProfile } = await import('../entry/src/main/ets/models/Wire.ets');
const { SessionWorkspace } = await import('../entry/src/main/ets/models/SessionWorkspace.ets');
const { reconcileBoundRows } = await import('../entry/src/main/ets/models/RowBinding.ets');
const { DetachedWindowSyncHub } = await import('../entry/src/main/ets/core/DetachedWindowSync.ts');
const source = name => readFileSync(new URL('../entry/src/main/ets/components/' + name + '.ets', import.meta.url), 'utf8');
function methods(text, start, end, bindings) {
  const body = text.slice(text.indexOf(start), text.indexOf(end, text.indexOf(start)))
    .replace(/@Monitor\([^)]*\)|@Computed/g, '');
  return new Function(...Object.keys(bindings),
    'return ' + stripTypeScriptTypes('class Surface {\n' + body + '\n}'))(...Object.values(bindings));
}
const page = source('DetachedWindowPage');
const Window = methods(page, 'onSyncRevisionChanged():', 'private detachedKindLabel(', { isDetachedWindowKind: () => true });
const Tools = methods(source('SessionTools'), 'aboutToAppear():', "@Monitor('workspace.previewFrame')", {
  ...intel, Wire, reconcileBoundRows, tr: key => key, trError: key => key
});
// Evaluate the actual component argument expressions, not a second copy of their expected bindings.
const input = page.slice(page.indexOf('SessionTools({') + 'SessionTools('.length, page.indexOf('onOpenLink:', page.indexOf('SessionTools({')));
const params = new Function('return (' + input + '});');

function row(id, machine, path, fields = {}) {
  const session = ResourceRow.from({
    id, session_id: id, machine_id: machine, cwd: path, workspace_id: 'workspace-' + id, manager: 'work',
    title: 'Session ' + id, source_kind: 'native', capabilities: { terminal: true, send: true }, ...fields
  }, 'session');
  session.group = 'hub';
  return session;
}

const drain = () => new Promise(setImmediate);

async function fixture(t, { tab = 0, late = false, sharedPath = false, firstFiles } = {}) {
  const model = new ClientModel(), frames = [], reads = [], syncHub = new DetachedWindowSyncHub();
  const a = row('A', 'mac-a', '/repo/a');
  const b = sharedPath ? row('B', 'mac-a', '/repo/a') : row('B', 'mac-b', '/repo/b');
  model.profile = Object.assign(new HubProfile('hub'), { manager: 'work', hubId: 'hub' });
  model.connected = true;
  model.foreground = false;
  model.sessions = [a, b];
  model.features = ['file_edit', 'code_intelligence', 'terminal_stream', 'terminal_control'];
  model.machines = ['mac-a', 'mac-b'].map(id => ResourceRow.from({ id, online: true, manager: 'work' }, 'machine'));
  let first = true;
  model.repository = {
    mutations: { blocked: () => [] },
    transport: { send(payload) {
      const frame = JSON.parse(payload);
      assert.ok(['fs_watch', 'terminal_subscribe', 'terminal_unsubscribe'].includes(frame.type));
      frames.push(frame);
      return true;
    } },
    async call(path, method = 'GET', _body, _id, admit) {
      assert.equal(method, 'GET');
      reads.push(path);
      if (admit && !admit()) throw new Error('scope_changed');
      if (path.includes('/fs?')) {
        if (first && firstFiles) { first = false; return firstFiles.promise; }
        const folder = new URL(path, 'https://example.invalid').searchParams.get('path');
        return { path: folder, entries: [{ name: folder.split('/').at(-1) + '.txt' }] };
      }
      return {};
    }
  };
  async function select(target) {
    await model.select(target, false);
    syncHub.publishMainSelection(model.scope(), model.profile.id, target.machine, target.session, target.title, tab);
  }
  await select(a);
  const window = Object.assign(new Window(), {
    mode: tab === 2 ? 'terminal' : 'code', scope: model.scope(), hubId: 'hub', manager: 'work', machineId: a.machine,
    sessionId: a.id, title: a.title, tab, openedAtMs: 1, activeKind() { return this.mode; },
    floatWindow: {
      syncHub, resolveOwner: scope => scope === model.scope() ? model : undefined,
      resolveDetachedRow: () => a, async closeSubWindowIfIdentityMatches() {}
    }
  });
  window.reconcileOwnerBinding();
  if (late) await select(b);
  const workspace = new SessionWorkspace();
  const tools = Object.assign(new Tools(), params.call(window), {
    workspace, surfaceVisible: true, terminalEditRevision: 0, codeIntelStatusSeq: 0, codeIntelSymbolsSeq: 0,
    fileRowBindings: [], gitRowBindings: [], stashRowBindings: [], previewRowBindings: [],
    setToolInputFocus() {}, onWorkspaceReady() {}
  });
  t.after(() => {
    tools.aboutToDisappear();
    model.setWorkspace(undefined);
    stopClientTimers(model);
  });
  tools.aboutToAppear();
  await drain();
  async function switchMain() {
    await select(b);
    window.onSyncRevisionChanged();
    Object.assign(tools, params.call(window));
    tools.selectedChanged();
    tools.rowsChanged();
    await drain();
  }
  function showMain(index) {
    const main = new SessionWorkspace();
    main.bind(model);
    main.selectTab(index);
    model.setWorkspace(main);
    main.show();
    return main;
  }
  function takeBack(target) {
    model.event(JSON.stringify({ type: 'terminal.end', machine_id: target.machine, session_id: target.id, reason: 'taken_back' }));
  }
  return { a, b, window, tools, model, workspace, reads, frames, switchMain, showMain, takeBack };
}

test('R26 a detached code window keeps its original owner, folder and editor when the primary switches sessions', async t => {
  const f = await fixture(t);
  await f.workspace.openPath('/repo/a/nested');
  const epoch = f.workspace.currentRevision();
  f.tools.terminalInput = 'not submitted';
  await f.switchMain();
  assert.equal(f.window.title, f.a.title);
  assert.equal(f.model.selected, f.b);
  assert.equal(f.workspace.currentTarget(), f.model.target(f.a));
  assert.equal(f.workspace.currentPath, '/repo/a/nested');
  assert.equal(f.workspace.currentRevision(), epoch);
  assert.equal(f.tools.terminalInput, 'not submitted');
  assert.ok(f.workspace.isCurrent());
});

test('R26 a delayed code mount cannot use the current selection for files, symbols or transfers', async t => {
  const f = await fixture(t, { late: true });
  assert.equal(f.workspace.currentMachineId(), 'mac-a');
  assert.ok(f.reads.some(path => path.includes('/mac-a/code-intel/status')));
  assert.ok(f.reads.every(path => !path.includes('mac-b')));
  assert.equal(f.workspace.fileTransfer.owner().target, f.model.target(f.a));
});

test('R26 a pending list read and its transfer owner survive a main-window selection change', async t => {
  const firstFiles = Promise.withResolvers();
  const f = await fixture(t, { firstFiles });
  const transfer = f.workspace.fileTransfer, owner = transfer.owner();
  await f.switchMain();
  firstFiles.resolve({ path: '/repo/a', entries: [{ name: 'pending.txt' }] });
  await drain();
  assert.equal(transfer.owns(owner), true);
  assert.deepEqual(f.workspace.entries.map(entry => entry.path), ['/repo/a/pending.txt']);
});

test('R26 a detached terminal receives only its own events and closing it leaves B subscribed', async t => {
  const f = await fixture(t, { tab: 2 });
  await f.switchMain();
  const main = f.showMain(2);
  f.takeBack(f.a);
  assert.equal(f.workspace.terminalTakenBack, true);
  assert.equal(main.terminalTakenBack, false);
  f.tools.aboutToDisappear();
  assert.equal(f.model.workspace, main);
  assert.equal(main.visible, true);
  f.takeBack(f.b);
  assert.equal(main.terminalTakenBack, true);
  assert.deepEqual(f.frames.filter(frame => frame.type.startsWith('terminal_')).map(frame => [frame.type, frame.session_id]),
    [['terminal_subscribe', 'A'], ['terminal_subscribe', 'B'], ['terminal_unsubscribe', 'A']]);
  f.model.setWorkspace(undefined);
  assert.equal(f.frames.at(-1).session_id, 'B');
  assert.equal(f.frames.at(-1).type, 'terminal_unsubscribe');
  assert.equal(f.model.eventListeners.size, 0);
});

test('R26 terminal reconnect captures A again even if the primary now owns B', async t => {
  const f = await fixture(t, { tab: 2 });
  await f.switchMain();
  f.model.connected = false;
  f.tools.connectionChanged();
  f.model.generation++;
  f.model.connected = true;
  f.frames.length = 0;
  f.tools.connectionChanged();
  assert.deepEqual(f.frames.map(frame => [frame.type, frame.machine_id, frame.session_id]),
    [['terminal_subscribe', 'mac-a', 'A']]);
});

test('R26 a manager change retires a detached terminal instead of rebinding it to the foreign socket', async t => {
  const f = await fixture(t, { tab: 2 });
  f.frames.length = 0;
  f.model.profile.manager = 'other';
  f.model.generation++;
  f.tools.profileChanged();
  f.tools.connectionChanged();
  assert.equal(f.workspace.isCurrent(), false);
  assert.deepEqual(f.frames, []);
});

test('R26 permissions are refreshed from the pinned session rather than the writable primary session', async t => {
  const f = await fixture(t);
  await f.switchMain();
  f.model.sessions = [row('A', 'mac-a', '/repo/a', { read_only: true }), f.b];
  assert.equal(f.workspace.canEditFiles(), false);
  assert.equal(f.showMain(0).canEditFiles(), true);
});

test('R26 closing one window cannot unsubscribe a shared machine and cwd watched by B', async t => {
  const f = await fixture(t, { sharedPath: true });
  await f.switchMain();
  const main = f.showMain(0);
  await drain();
  f.frames.length = 0;
  f.tools.aboutToDisappear();
  assert.deepEqual(f.frames.filter(frame => frame.type === 'fs_watch'), []);
  main.hide();
  assert.equal(f.frames.at(-1).type, 'fs_watch');
  assert.deepEqual(f.frames.at(-1).paths, []);
});

test('R26 ordinary tools still follow the primary selection', async t => {
  const f = await fixture(t);
  const main = f.showMain(0);
  await f.switchMain();
  assert.equal(main.isCurrent(), false);
  main.bind(f.model);
  main.show();
  assert.equal(main.currentTarget(), f.model.target(f.b));
  assert.equal(main.currentMachineId(), 'mac-b');
});

test('R26 closing a duplicate terminal view releases the wire subscription only after the last viewer leaves', async t => {
  const f = await fixture(t, { tab: 2 });
  const main = f.showMain(2);
  f.frames.length = 0;
  f.tools.aboutToDisappear();
  assert.deepEqual(f.frames, []);
  main.hide();
  assert.deepEqual(f.frames.map(frame => [frame.type, frame.session_id]), [['terminal_unsubscribe', 'A']]);
});

test('R26 a stale file watch is not released on a socket belonging to another account', async t => {
  const f = await fixture(t);
  f.frames.length = 0;
  f.model.profile.manager = 'other';
  f.model.generation++;
  f.tools.aboutToDisappear();
  assert.deepEqual(f.frames, []);
});

test('R26 file watchers on the same cwd contribute a union until each view leaves', async t => {
  const f = await fixture(t, { sharedPath: true });
  await f.workspace.openPath('/repo/a/one');
  await f.switchMain();
  const main = f.showMain(0);
  await drain();
  await main.openPath('/repo/a/two');
  assert.deepEqual(f.frames.at(-1).paths.sort(), ['/repo/a/one', '/repo/a/two']);
  f.tools.aboutToDisappear();
  assert.deepEqual(f.frames.at(-1).paths, ['/repo/a/two']);
});

test('R26 a second terminal viewer cannot cancel the first window’s active control grant', async t => {
  const f = await fixture(t, { tab: 2 });
  f.workspace.setTerminalControl(true);
  assert.ok(f.frames.at(-1).control);
  f.frames.length = 0;
  const viewer = f.showMain(2);
  assert.deepEqual(f.frames, [], 'a read-only subscribe would relinquish the existing control grant');
  f.tools.aboutToDisappear();
  assert.equal(f.frames.at(-1).type, 'terminal_subscribe');
  assert.equal(f.frames.at(-1).control, undefined);
  viewer.hide();
  assert.equal(f.frames.at(-1).type, 'terminal_unsubscribe');
});

test('R26 losing the repository before the disconnected callback does not abort teardown', async t => {
  const f = await fixture(t, { tab: 2 });
  f.model.repository = undefined;
  assert.doesNotThrow(() => f.tools.aboutToDisappear());
  assert.equal(f.workspace.terminalSubscribed, false);
  assert.equal(f.model.eventListeners.size, 0);
});

test('R26 model callbacks queued before a detached window disappears cannot reopen its workspace', async t => {
  const f = await fixture(t, { tab: 2 });
  f.tools.aboutToDisappear();
  f.frames.length = 0;
  f.reads.length = 0;
  f.tools.profileChanged();
  f.tools.connectionChanged();
  f.tools.selectedChanged();
  await drain();
  assert.equal(f.workspace.visible, false);
  assert.equal(f.model.eventListeners.size, 0);
  assert.deepEqual(f.frames, []);
  assert.deepEqual(f.reads, []);
});

// Render the existing file-menu entry and the actual sheet adapter. Only the native builders
// are replaced, so both eligibility and dispatch use the production component's expressions.
function sessionMenu(tools) {
  const text = source('SessionTools');
  const start = text.indexOf('Menu() {', text.indexOf('@Builder fileMenu()') + '@Builder fileMenu()'.length);
  const item = text.slice(start + 'Menu() {'.length, text.indexOf("MenuItem({content:tr('session_enter_path')", start));
  const sheet = text.slice(text.indexOf('accessSheet() {'), text.indexOf("@Monitor('workspace.tab') workspacePageChanged"));
  let click, mounted;
  const menuItem = () => ({
    constraintSize() { return this; }, accessibilityText() { return this; }, onClick(handler) { click = handler; }
  });
  new Function('MenuItem', 'Tokens', 'tr', stripTypeScriptTypes(item)).call(tools, menuItem, { touch: 44 }, key => key);
  const Sheet = new Function('AgentSessionControls', 'return ' + stripTypeScriptTypes('class Sheet {' + sheet + '}'))(
    binding => { mounted = binding; });
  return { click, render() { mounted = undefined; Sheet.prototype.accessSheet.call(tools); return mounted; } };
}

test('R26 session controls opened from the detached file menu still operate on A while B is selected', async t => {
  const f = await fixture(t);
  await f.switchMain();
  const menu = sessionMenu(f.tools);
  assert.equal(typeof menu.click, 'function');
  menu.click();
  const sheet = menu.render();
  assert.equal(sheet.model, f.model);
  assert.equal(sheet.row.key(), f.a.key());
  assert.equal(f.model.selected, f.b);
});

test('R26 the file menu preserves the existing session-only visibility rule when the primary leaves chat', async t => {
  const f = await fixture(t);
  f.model.selected = new ResourceRow('document', 'Document', 'knowledge');
  f.tools.selectedChanged();
  assert.equal(sessionMenu(f.tools).click, undefined);
});

test('R26 a stale file-menu action cannot reopen session controls after its owning scope retired', async t => {
  const f = await fixture(t);
  const menu = sessionMenu(f.tools);
  f.model.profile.manager = 'other';
  f.model.generation++;
  menu.click();
  assert.equal(menu.render()?.row.id, undefined);
});

test('R26 same-generation socket replacement re-registers fs_watch even when path and git flag are unchanged', async t => {
  const f = await fixture(t);
  const frames2 = [];
  f.model.repository = {
    ...f.model.repository,
    transport: {
      send(payload) {
        frames2.push(JSON.parse(payload));
        return true;
      }
    }
  };
  f.workspace.onConnected();
  assert.ok(frames2.some(frame => frame.type === 'fs_watch' && frame.machine_id === 'mac-a' && frame.paths.includes('/repo/a')));
});

test('R26 same-generation socket replacement revokes stale detached terminal control grant', async t => {
  const f = await fixture(t, { tab: 2 });
  f.workspace.setTerminalControl(true);
  f.model.event(JSON.stringify({ type: 'terminal_control', machine_id: 'mac-a', session_id: 'A', state: 'active' }));
  assert.equal(f.workspace.terminalControlState, 'active');

  const frames2 = [];
  f.model.repository = {
    ...f.model.repository,
    transport: {
      send(payload) {
        frames2.push(JSON.parse(payload));
        return true;
      }
    }
  };
  // Primary window acquires control on the replacement socket before detached reconnects.
  const main = f.showMain(2);
  main.setTerminalControl(true);
  assert.ok(frames2.some(frame => frame.type === 'terminal_subscribe' && frame.control));
  frames2.length = 0;

  // Before onConnected, detached workspace cannot send input through replacement socket2.
  assert.equal(f.workspace.canControlTerminal(), false);
  f.workspace.sendTerminalText('blocked-before-reconnect');
  f.workspace.resizeTerminal(90, 30);
  assert.deepEqual(frames2, []);

  // After onConnected at same generation, detached workspace re-joins as viewer and cannot drive.
  f.workspace.onConnected();
  assert.equal(f.workspace.terminalControlRequested, false);
  assert.equal(f.workspace.terminalControlState, 'off');
  assert.equal(f.workspace.canControlTerminal(), false);
  f.workspace.sendTerminalText('blocked-after-reconnect');
  f.workspace.resizeTerminal(100, 32);
  assert.deepEqual(frames2, []);
  main.hide();
});

test('R26 detached chmodFile enforces pinned read-only permissions even when primary selection is writable', async t => {
  const f = await fixture(t);
  f.model.features = [...f.model.features, 'file_chmod'];
  await f.switchMain();
  f.model.sessions = [row('A', 'mac-a', '/repo/a', { read_only: true }), f.b];
  assert.equal(f.workspace.canChmodFiles(), false);
  await assert.rejects(() => f.workspace.chmodFile('/repo/a/a.txt', 0o644), /write_unavailable/);
  assert.equal(f.showMain(0).canChmodFiles(), true);
});

test('R26 detached session missing from live roster fails closed for writes and chmod instead of using stale cached row', async t => {
  const f = await fixture(t);
  f.model.features = [...f.model.features, 'file_write', 'file_chmod'];
  f.workspace.bind(f.model, f.a, f.model.scope());
  f.workspace.show();
  await drain();
  assert.equal(f.workspace.canEditFiles(), true);
  assert.equal(f.workspace.canWriteTextFiles(), true);
  assert.equal(f.workspace.canChmodFiles(), true);

  // Remove session A from live roster while primary holds writable session B.
  await f.switchMain();
  f.model.sessions = [f.b];
  assert.equal(f.workspace.boundRow(), undefined);
  assert.equal(f.workspace.canEditFiles(), false);
  assert.equal(f.workspace.canWriteTextFiles(), false);
  assert.equal(f.workspace.canChmodFiles(), false);
  await assert.rejects(() => f.workspace.chmodFile('/repo/a/a.txt', 0o644), /write_unavailable/);
  const quickRes = await f.workspace.writeQuickFile('/repo/a/a.txt', 'denied');
  assert.equal(quickRes.ok, false);
});

test('R26 queued trashFiles fails closed when detached session disappears from live roster before dispatch', async t => {
  const f = await fixture(t);
  const gate = Promise.withResolvers();
  const postCalls = [];
  const origCall = f.model.repository.call;
  f.model.repository.call = async (path, method = 'GET', body, id, admit) => {
    if (method === 'POST' && path.endsWith('/files/trash')) {
      await gate.promise;
      if (admit && !admit()) throw new Error('request_updated');
      postCalls.push({ path, body });
      return { trashed: [{ path: '/repo/a/a.txt', trash_id: 't1' }] };
    }
    return origCall(path, method, body, id, admit);
  };
  const pending = f.workspace.trashFiles(['/repo/a/a.txt']);
  await drain();
  // Remove detached session A from the live roster while trash is queued in the journal.
  await f.switchMain();
  f.model.sessions = [f.b];
  gate.resolve();
  assert.equal(await pending, false);
  assert.deepEqual(postCalls, [], 'queued trashFiles must not dispatch after detached session leaves live roster');
  assert.deepEqual(f.workspace.trashUndo, []);
});

test('R26 direct terminal input and resize fail closed after detached session leaves live roster', async t => {
  const f = await fixture(t, { tab: 2 });
  f.workspace.setTerminalControl(true);
  f.model.event(JSON.stringify({ type: 'terminal_control', machine_id: 'mac-a', session_id: 'A', state: 'active' }));
  assert.equal(f.workspace.canControlTerminal(), true);

  // Remove detached session A from the live roster.
  f.frames.length = 0;
  f.model.sessions = [f.b];
  assert.equal(f.workspace.canControlTerminal(), false);
  f.workspace.sendTerminalText('should-not-send');
  f.workspace.sendTerminalKey('enter');
  f.workspace.resizeTerminal(96, 32);
  assert.deepEqual(f.frames, [], 'direct terminal input and resize must not dispatch after roster removal');
});

test('R26 a second terminal viewer hydrates immediately from the active controller and preserves split ANSI escape state', async t => {
  const f = await fixture(t, { tab: 2 });
  f.workspace.setTerminalControl(true);
  f.model.event(JSON.stringify({
    type: 'terminal', machine_id: 'mac-a', session_id: 'A', epoch: 'e1', seq: 1, full: true, cols: 40, rows: 4,
    data: Buffer.from('hello from controller\x1b[2;').toString('base64')
  }));
  f.frames.length = 0;
  const viewer = f.showMain(2);
  assert.deepEqual(f.frames, [], 'must not emit read-only terminal_subscribe');
  assert.equal(viewer.terminalText.split('\n')[0], 'hello from controller');
  assert.equal(viewer.terminalEpoch, 'e1');
  assert.equal(viewer.terminalSeq, 1);

  // Follow-up frame completes the split CSI sequence started before the second viewer joined.
  f.model.event(JSON.stringify({
    type: 'terminal', machine_id: 'mac-a', session_id: 'A', epoch: 'e1', seq: 2, full: false, cols: 40, rows: 4,
    data: Buffer.from('3HOK').toString('base64')
  }));
  assert.equal(viewer.terminalText, f.workspace.terminalText);
  assert.equal(viewer.terminalText.split('\n')[1], '  OK');

  // Fitted controller triggers /screen hydration for a joining viewer without breaking controller grant.
  let screenCalls = 0;
  const origCall = f.model.repository.call;
  f.model.repository.call = async (path, method, body, id, admit) => {
    if (path.includes('/screen?')) { screenCalls++; return { text: 'fitted screen text' }; }
    return origCall(path, method, body, id, admit);
  };
  f.model.event(JSON.stringify({ type: 'terminal_control', machine_id: 'mac-a', session_id: 'A', state: 'fitted' }));
  await drain();
  const viewer2 = f.showMain(2);
  await drain();
  assert.deepEqual(f.frames, []);
  assert.ok(screenCalls >= 1);
  assert.equal(viewer2.terminalText, 'fitted screen text');
  viewer.hide();
  viewer2.hide();
});
