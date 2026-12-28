import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if ((url.endsWith('.ts') || url.endsWith('.ets')) && url.includes('/entry/src/main/ets/')) {
      const code = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return {
        format: 'module',
        source: stripTypeScriptTypes(code, { mode: 'transform' }),
        shortCircuit: true
      };
    }
    return next(url, context);
  }
});

const fleetTerminals = await import('../entry/src/main/ets/core/FleetTerminals.ts');
const homeTerminal = await import('../entry/src/main/ets/core/HomeTerminal.ts');
const secondaryPlacements = await import('../entry/src/main/ets/core/SecondaryPlacements.ts');
const wireMod = await import('../entry/src/main/ets/models/Wire.ets');

function compileHomeTerminalPage() {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/HomeTerminalPage.ets', import.meta.url),
    'utf8'
  );
  const body = raw
    .split('export struct HomeTerminalPage {')[1]
    .split('  @Builder shellActionButtons(')[0]
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');
  const hapticsCalls = [];
  const toastCalls = [];
  let textInputDepth = 0;
  const env = {
    ...fleetTerminals,
    ...homeTerminal,
    ...secondaryPlacements,
    ...wireMod,
    SAVED_COMMANDS_VIEW_KEY: 'home-terminal-saved-commands',
    Colors: { danger: 'red' },
    Haptics: {
      tap() { hapticsCalls.push('tap'); },
      selection() { hapticsCalls.push('selection'); },
      success() { hapticsCalls.push('success'); },
      error() { hapticsCalls.push('error'); }
    },
    toastCenter: {
      error(msg) { toastCalls.push({ kind: 'error', msg }); }
    },
    nativeEnvironment: {
      isCompactSlab: false,
      enterTextInput() { textInputDepth++; },
      leaveTextInput() { textInputDepth = Math.max(0, textInputDepth - 1); }
    },
    tr: (k) => k
  };
  const js = stripTypeScriptTypes('class Subject {' + body + '\n}', { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), 'return ' + js)(...Object.values(env));
  return { Cls, raw, hapticsCalls, toastCalls, getTextInputDepth: () => textInputDepth };
}

const { Cls: HomeTerminalPage, raw: pageSource, hapticsCalls, toastCalls } = compileHomeTerminalPage();

function makeMachineRow(id, name, online = true) {
  const row = new wireMod.ResourceRow(id, name, 'machine');
  row.raw = JSON.stringify({ name, online, kind: 'mac', os: 'darwin', engine: 'herdr' });
  row.group = 'hub-a';
  row.manager = 'mgr-1';
  return row;
}

function homePanesPayload(shells = [{ id: 'sh-1', pane: 'p-1', tab_id: 'tab-1', title: 'zsh', status: 'idle', cwd: '~' }]) {
  return {
    hosts: [
      {
        kind: 'herdr',
        available: true,
        new_tab: true,
        abilities: {
          home_space: true,
          new_tab: true,
          rename: true,
          close_tab: true,
          close_pane: true
        },
        workspaces: [
          {
            id: 'ws-home',
            role: 'home',
            name: 'Persona ~/',
            cwd: '~'
          }
        ],
        tabs: shells.map((s) => ({
          id: s.tab_id,
          workspace_id: 'ws-home',
          title: s.title
        })),
        panes: shells.map((s) => ({
          id: s.id,
          pane_id: s.pane,
          workspace_id: 'ws-home',
          tab_id: s.tab_id,
          title: s.title,
          status: s.status,
          cwd: s.cwd
        }))
      }
    ]
  };
}

function makeModel({ machines, callImpl, loadViewImpl } = {}) {
  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const calls = [];
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-a', manager: 'mgr-1' },
    features: ['terminal_panes', 'pane_home_space'],
    machines: machines || [makeMachineRow('mac-a', 'Mac A', true), makeMachineRow('mac-b', 'Mac B', false)],
    publicPlacementRead: undefined,
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    loadView: (k) => (loadViewImpl ? loadViewImpl(k) : Promise.resolve('')),
    viewRevision: () => 1,
    saveView: async () => {},
    calls,
    repo: () => ({
      call: (path, method = 'GET', body, idempotencyKey, admit) => {
        calls.push({ path, method, body, idempotencyKey, admit });
        return callImpl ? callImpl({ path, method, body, admit }) : Promise.resolve(homePanesPayload());
      }
    }),
    bumpGen: () => { gen++; return gen; },
    setScope: (next) => {
      scope = next;
      const [id, manager] = next.split(':');
      model.profile = { id, manager: manager || '' };
    }
  };
  return model;
}

test('switching from a loading online machine to an offline machine must not wedge loading=true', async () => {
  const macAGet = deferred();
  const model = makeModel({
    machines: [makeMachineRow('mac-a', 'Mac A', true), makeMachineRow('mac-b', 'Mac B', false)],
    callImpl: () => macAGet.promise
  });

  const page = new HomeTerminalPage();
  page.model = model;
  page.initialMachineId = 'mac-a';
  page.aboutToAppear();
  assert.equal(page.loading, true);

  // User switches to offline Machine B while Machine A's GET /panes is still in flight.
  page.selectedMachineId = 'mac-b';
  await page.loadTerminal(false);
  assert.equal(page.loading, false, 'early return on offline machine must clear loading=false');

  // Machine A's stale GET resolves afterward -> must stay loading=false and not overwrite Mac B.
  macAGet.resolve(homePanesPayload());
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(page.loading, false);
  assert.equal(page.resolution?.computer?.id, 'mac-b');
});

test('openHomeShell, performCloseShell, and submitRenameShell fence post-unmount and machine-switch completions', async () => {
  hapticsCalls.length = 0;
  toastCalls.length = 0;

  // Case 1: openHomeShell resolves after unmount -> must NOT call onOpenSession/onClose or haptics
  const openGate = deferred();
  let openedSessions = 0;
  let closedCount = 0;
  const model1 = makeModel({
    callImpl: ({ method }) => (method === 'POST' ? openGate.promise : Promise.resolve(homePanesPayload()))
  });
  const page1 = new HomeTerminalPage();
  page1.model = model1;
  page1.initialMachineId = 'mac-a';
  page1.onOpenSession = () => { openedSessions++; };
  page1.onClose = () => { closedCount++; };
  page1.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();

  const openP = page1.openHomeShell(false, true);
  page1.aboutToDisappear();
  openGate.resolve({ pane: 'p-1', terminal: 'sh-1' });
  await openP;
  assert.equal(openedSessions, 0, 'unmounted openHomeShell must not navigate to onOpenSession');
  assert.equal(closedCount, 0, 'unmounted openHomeShell must not call onClose');
  assert.equal(hapticsCalls.length, 0, 'unmounted openHomeShell must not fire haptics');

  // Case 2: submitRenameShell resolves after switching to another rename target -> must NOT wipe new renameShell
  const renameGate = deferred();
  const model2 = makeModel({
    callImpl: ({ method }) => (method === 'POST' ? renameGate.promise : Promise.resolve(homePanesPayload([
      { id: 'sh-1', pane: 'p-1', tab_id: 'tab-1', title: 'one', status: 'idle', cwd: '~' },
      { id: 'sh-2', pane: 'p-2', tab_id: 'tab-2', title: 'two', status: 'idle', cwd: '~' }
    ])))
  });
  const page2 = new HomeTerminalPage();
  page2.model = model2;
  page2.initialMachineId = 'mac-a';
  page2.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();

  const [sh1, sh2] = page2.resolution.space.shells;
  page2.renameShell = sh1;
  page2.renameDraft = 'renamed-one';
  const renameP = page2.submitRenameShell();

  // Hub switches while rename is in flight -> onScopeChanged cancels in-flight rename and opens new context.
  model2.setScope('hub-b:mgr-1');
  model2.bumpGen();
  if (typeof page2.onScopeChanged === 'function') page2.onScopeChanged();
  page2.renameShell = sh2;
  page2.renameDraft = 'hub-b-draft';

  renameGate.resolve({});
  await renameP;
  assert.equal(page2.renameShell, sh2, 'stale Hub A rename completion must not clear Hub B renameShell');
  assert.equal(page2.renameDraft, 'hub-b-draft');
});

test('sendSavedCommand serializes concurrent taps and fences against unmount or machine switch during auto-open', async () => {
  const keysGate = deferred();
  let keysCalls = 0;
  const model = makeModel({
    machines: [makeMachineRow('mac-a', 'Mac A', true), makeMachineRow('mac-b', 'Mac B', true)],
    callImpl: ({ path, method }) => {
      if (method === 'POST' && path.includes('/keys')) {
        keysCalls++;
        return keysGate.promise;
      }
      return Promise.resolve(homePanesPayload());
    }
  });

  const page = new HomeTerminalPage();
  page.model = model;
  page.initialMachineId = 'mac-a';
  page.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();

  const cmd = { id: 'c1', title: 'Deploy', command: 'npm run deploy', shell: '', machineId: 'mac-a', cwd: '~' };
  const firstP = page.sendSavedCommand(cmd);
  const secondP = page.sendSavedCommand(cmd);
  assert.equal(keysCalls, 1, 'rapid double-tap on saved command must not send duplicate shell commands');

  keysGate.resolve({});
  await Promise.all([firstP, secondP]);
  assert.equal(page.busy, false);

  // Auto-open shell + machine switch mid-flight must NOT send keys to Machine A after user switched to Machine B.
  const openShellGate = deferred();
  let keysAfterSwitch = 0;
  const model2 = makeModel({
    machines: [makeMachineRow('mac-a', 'Mac A', true), makeMachineRow('mac-b', 'Mac B', true)],
    callImpl: ({ path, method }) => {
      if (method === 'GET') return Promise.resolve(homePanesPayload([]));
      if (method === 'POST' && path.includes('/keys')) {
        keysAfterSwitch++;
        return Promise.resolve({});
      }
      return openShellGate.promise;
    }
  });
  const page2 = new HomeTerminalPage();
  page2.model = model2;
  page2.initialMachineId = 'mac-a';
  page2.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();

  const sendP = page2.sendSavedCommand(cmd);
  // Switch to Machine B while auto-open shell POST on Machine A is in flight.
  page2.selectedMachineId = 'mac-b';
  openShellGate.resolve({ pane: 'p-new', terminal: 'sh-new' });
  await sendP;
  assert.equal(keysAfterSwitch, 0, 'switching machine while auto-opening shell must not send command keystrokes to old machine');
});

test('HomeTerminalPage observes model.profile/connected to clear stale Hub data and fences loadSavedCommands', async () => {
  assert.match(
    pageSource,
    /@Monitor\([^)]*'model\.profile'[^)]*\)/,
    'HomeTerminalPage must monitor model.profile to reset stale terminal state on Hub switch'
  );

  const savedCmdsGate = deferred();
  const model = makeModel({
    loadViewImpl: () => savedCmdsGate.promise
  });

  const page = new HomeTerminalPage();
  page.model = model;
  page.initialMachineId = 'mac-a';
  page.aboutToAppear();

  // User adds a command before initial loadSavedCommands resolves -> stale load must not overwrite it.
  page.newCommandTitle = 'My Cmd';
  page.newCommandText = 'ls -la';
  page.addSavedCommand();
  const countAfterAdd = page.savedCommands.length;

  savedCmdsGate.resolve(JSON.stringify([{ id: 'old', title: 'Old', command: 'echo old', shell: '', machineId: '', cwd: '~' }]));
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(
    page.savedCommands.length,
    countAfterAdd,
    'stale initial loadSavedCommands must not overwrite locally edited savedCommands'
  );
});

test('deterministic 50-seed interleaving: loads, shell opens, saved commands, renames, closes, machine/Hub switches, and unmounts never wedge flags or leak post-unmount navigation', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rand = makeRng(seed);
    const pending = [];
    let draining = false;
    let mountedNow = false;
    let postUnmountNav = 0;

    const model = makeModel({
      machines: [makeMachineRow('mac-a', 'Mac A', true), makeMachineRow('mac-b', 'Mac B', seed % 2 === 0)],
      callImpl: ({ path, method }) => {
        if (draining) {
          if (method === 'GET') return Promise.resolve(homePanesPayload());
          return Promise.resolve({ pane: 'p-1', terminal: 'sh-1' });
        }
        const d = deferred();
        pending.push({ path, method, d });
        return d.promise;
      }
    });

    const page = new HomeTerminalPage();
    page.model = model;
    page.initialMachineId = 'mac-a';
    page.onOpenSession = () => { if (!mountedNow) postUnmountNav++; };
    page.onClose = () => { if (!mountedNow) postUnmountNav++; };

    mountedNow = true;
    page.aboutToAppear();
    const ops = [];
    let hubIdx = 0;

    for (let step = 0; step < 28; step++) {
      const r = rand();
      if (r < 0.14) {
        page.selectedMachineId = rand() < 0.5 ? 'mac-a' : 'mac-b';
        ops.push(page.loadTerminal(false));
      } else if (r < 0.28) {
        ops.push(page.openHomeShell(rand() < 0.5, true));
      } else if (r < 0.40) {
        ops.push(page.sendSavedCommand({ id: 'c1', title: 'Status', command: 'git status', shell: '', machineId: '', cwd: '~' }));
      } else if (r < 0.50) {
        const sh = page.resolution?.space.shells[0];
        if (sh) ops.push(page.performCloseShell(page.selectedMachineId, sh));
      } else if (r < 0.60) {
        const sh = page.resolution?.space.shells[0];
        if (sh) {
          page.renameShell = sh;
          page.renameDraft = `tab-${step}`;
          ops.push(page.submitRenameShell());
        }
      } else if (r < 0.68) {
        hubIdx++;
        model.setScope(`hub-${hubIdx % 3}:mgr-1`);
        model.bumpGen();
        if (typeof page.onScopeChanged === 'function') page.onScopeChanged();
      } else if (r < 0.74) {
        if (mountedNow) {
          mountedNow = false;
          page.aboutToDisappear();
        } else {
          mountedNow = true;
          page.aboutToAppear();
        }
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const [req] = pending.splice(idx, 1);
        if (rand() < 0.3) req.d.reject(new Error('net_err'));
        else if (req.method === 'GET') req.d.resolve(homePanesPayload());
        else req.d.resolve({ pane: 'p-1', terminal: 'sh-1' });
        await Promise.resolve();
        await Promise.resolve();
      }
    }

    draining = true;
    while (pending.length > 0) {
      pending.shift().d.reject(new Error('drain'));
      await Promise.resolve();
      await Promise.resolve();
    }
    await Promise.allSettled(ops);

    assert.equal(postUnmountNav, 0, `seed ${seed}: onOpenSession/onClose must never fire after unmount`);
    assert.equal(page.loading, false, `seed ${seed}: loading must not wedge after drain`);
    assert.equal(page.busy, false, `seed ${seed}: busy must not wedge after drain`);
  }
});
