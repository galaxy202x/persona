import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const stubs = new Map([
  ['../design/Strings', 'export const tr = (k) => k;'],
  ['./HubRepository', 'export const segment = (v) => encodeURIComponent(String(v));']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'mm-fence-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      const stripped = specifier.endsWith('.ts') || specifier.endsWith('.ets') ? specifier : null;
      if (stripped) {
        const direct = new URL(stripped, context.parentURL);
        if (existsSync(direct)) return { url: direct.href, shortCircuit: true };
      }
      for (const ext of ['.ts', '.ets']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('mm-fence-stub:')) {
      return { format: 'module', shortCircuit: true, source: stubs.get(url.slice('mm-fence-stub:'.length)) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { MentionMenuModel } = await import('../entry/src/main/ets/models/MentionMenuModel.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeModel(options = {}) {
  let scope = options.scope ?? 'hub-1:mgr-1';
  let gen = options.gen ?? 1;
  let target = options.target ?? 'target-1';
  let connected = true;
  const selected = ResourceRow.from({
    id: 'conv-1',
    session_id: 'conv-1',
    machine_id: options.machineId ?? 'm1',
    title: 'Main',
    cwd: options.cwd ?? '/work/app',
    assistant: options.assistant ?? true
  }, 'conversation');

  return {
    selected,
    get connected() { return connected; },
    setConnected(v) { connected = v; },
    setScope(v) { scope = v; },
    setGen(v) { gen = v; },
    setTarget(v) { target = v; },
    profile: { id: 'p1', manager: 'mgr-1' },
    rosterDefaultId: 'mgr-1',
    viewerRole: 'full',
    sidebarConfig: '',
    mainId: 'conv-1',
    conversations: [],
    sessions: options.sessions ?? [],
    directorySessions: [],
    scope: () => scope,
    connectionGeneration: () => gen,
    target: () => target,
    owns: (g, s) => connected && g === gen && s === scope,
    isChat: () => true,
    chatCollaborationRolesEnabled: () => false,
    collaborationRoleCatalog: null,
    collaborationRoleLoading: false,
    loadCollaborationRoles: async () => {},
    fetchAssistantLeaders: async () => [],
    canReadMention: () => true,
    machineName: (mid) => 'Mac ' + mid,
    transcriptItems: () => [],
    repo: () => ({
      isDefaultManager: () => true,
      call: options.call ?? (async () => ({}))
    }),
    addMentionContext: options.addMentionContext ?? (async () => true)
  };
}

test('pickRow for workspace and session preserves draft when addMentionContext returns false or target/scope changes mid-await', async () => {
  const wsGate = deferred();
  const sessGate = deferred();
  let addCalls = 0;

  const model = makeModel({
    sessions: [
      ResourceRow.from({ id: 's2', session_id: 's2', machine_id: 'm1', title: 'Other Session', cwd: '/work/other', assistant: false }, 'session')
    ],
    call: async (path) => {
      if (path === '/api/v1/workspaces') {
        return {
          workspaces: [{ id: 'w1', title: 'AlphaRepo', machine_id: 'm1', cwd: '/work/alpha', branch: 'main', available: true }]
        };
      }
      return { entries: [] };
    },
    addMentionContext: async () => {
      addCalls++;
      return addCalls === 1 ? await wsGate.promise : await sessGate.promise;
    }
  });

  const menu = new MentionMenuModel();
  menu.setDebounceMsForTests(0);

  // Case 1: workspace addMentionContext fails (returns false) -> must return action 'none' without stripping draft.
  menu.onDraftChange(model, 'Check @Alpha', 'Check @Alpha'.length);
  await new Promise((r) => setImmediate(r));
  const wsRow = menu.rows.find((r) => r.kind === 'workspace');
  assert.ok(wsRow, 'expected workspace row');

  const p1 = menu.pickRow(model, wsRow, 'Check @Alpha');
  wsGate.resolve(false);
  const outcome1 = await p1;
  assert.equal(outcome1.action, 'none', 'failed workspace addMentionContext must return action=none');
  assert.equal(outcome1.nextDraft, undefined, 'failed workspace addMentionContext must not strip composer draft');

  // Case 2: session addMentionContext succeeds after user switched target chat -> must return action 'none'.
  menu.onDraftChange(model, 'See @Other', 'See @Other'.length);
  await new Promise((r) => setImmediate(r));
  const sessRow = menu.rows.find((r) => r.kind === 'session');
  assert.ok(sessRow, 'expected session row');

  const p2 = menu.pickRow(model, sessRow, 'See @Other');
  model.setTarget('target-2');
  sessGate.resolve(true);
  const outcome2 = await p2;
  assert.equal(outcome2.action, 'none', 'target switch during addMentionContext must fence outcome');
  assert.equal(outcome2.nextDraft, undefined, 'target switch must not return old chat nextDraft');
});

test('ensureWorkspaces failure clears loading emptyState instead of spinning forever', async () => {
  const wsGate = deferred();
  const model = makeModel({
    cwd: '',
    machineId: '',
    call: async (path) => {
      if (path === '/api/v1/workspaces') return await wsGate.promise;
      return { entries: [] };
    }
  });

  const menu = new MentionMenuModel();
  menu.setDebounceMsForTests(0);
  menu.onDraftChange(model, '@', 1);

  assert.equal(menu.emptyState, 'reading', 'initial empty menu should show reading while workspaces fetch is in flight');

  wsGate.reject(new Error('network_down'));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.notEqual(menu.emptyState, 'reading', 'failed workspaces fetch must recompute and clear reading emptyState');
});

test('resetAllCaches fences in-flight ensureWorkspaces so stale cache entries do not repopulate or break newer loads', async () => {
  const firstWs = deferred();
  const secondWs = deferred();
  let wsAttempt = 0;

  const model = makeModel({
    cwd: '',
    machineId: '',
    call: async (path) => {
      if (path === '/api/v1/workspaces') {
        wsAttempt++;
        return wsAttempt === 1 ? await firstWs.promise : await secondWs.promise;
      }
      return { entries: [] };
    }
  });

  const menu = new MentionMenuModel();
  menu.setDebounceMsForTests(0);
  menu.onDraftChange(model, '@', 1);
  assert.equal(wsAttempt, 1);

  // User switches Hub / resets caches while first workspaces fetch is still in flight.
  menu.resetAllCaches();
  menu.onDraftChange(model, '@', 1);
  assert.equal(wsAttempt, 2);
  assert.equal(menu.emptyState, 'reading');

  // Stale first fetch resolves with old data while second fetch is still pending.
  firstWs.resolve({
    workspaces: [{ id: 'stale-w', title: 'StaleHubWorkspace', machine_id: 'm-old', cwd: '/old', branch: 'main', available: true }]
  });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.equal(
    menu.rows.some((r) => r.workspace?.id === 'stale-w'),
    false,
    'stale workspaces response from before resetAllCaches must not populate rows'
  );
  assert.equal(menu.emptyState, 'reading', 'stale workspaces finally must not clear newer in-flight reading state');

  secondWs.resolve({
    workspaces: [{ id: 'fresh-w', title: 'FreshWorkspace', machine_id: 'm-new', cwd: '/new', branch: 'main', available: true }]
  });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.equal(menu.rows.some((r) => r.workspace?.id === 'fresh-w'), true);
});

test('scheduleFsRead closes stale menu when Hub ownership or target changes mid-flight', async () => {
  const fsGate = deferred();
  const model = makeModel({
    assistant: false,
    call: async (path) => {
      if (path.includes('/fs?')) return await fsGate.promise;
      return {};
    }
  });

  const menu = new MentionMenuModel();
  menu.setDebounceMsForTests(0);
  menu.onDraftChange(model, '@src/', 5);
  assert.equal(menu.open, true);
  assert.equal(menu.loading, true);

  // Target chat changes before syncOwner runs while /fs read is in flight.
  model.setTarget('target-other');
  fsGate.resolve({ entries: [{ name: 'secret.ts', dir: false }] });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.equal(menu.open, false, 'menu must close when /fs completes after target switch');
  assert.equal(menu.rows.length, 0);
});

test('bounded deterministic seeded interleaving of mention drafts, workspace/fs flights, cache resets, and target switches preserves invariants', async () => {
  function lcg(seed) {
    let s = seed >>> 0;
    return () => {
      s = (Math.imul(1664525, s) + 1013904223) >>> 0;
      return s / 0x100000000;
    };
  }

  for (let seed = 1; seed <= 25; seed++) {
    const rand = lcg(seed);
    const pendingFs = [];
    const pendingWs = [];
    let currentTarget = 't-1';
    let currentGen = 1;

    const model = makeModel({
      cwd: '/work/repo',
      machineId: 'm1',
      call: async (path) => {
        const gate = deferred();
        if (path === '/api/v1/workspaces') {
          pendingWs.push({ gen: currentGen, gate });
        } else {
          pendingFs.push({ target: currentTarget, gen: currentGen, gate });
        }
        return await gate.promise;
      }
    });

    const menu = new MentionMenuModel();
    menu.setDebounceMsForTests(0);

    for (let step = 0; step < 30; step++) {
      const op = Math.floor(rand() * 7);
      if (op === 0 || op === 1) {
        const q = rand() < 0.5 ? '@a' : `@d${step % 4}/`;
        menu.onDraftChange(model, q, q.length);
      } else if (op === 2 && pendingWs.length > 0) {
        const idx = Math.floor(rand() * pendingWs.length);
        const [item] = pendingWs.splice(idx, 1);
        if (rand() < 0.65) {
          item.gate.resolve({
            workspaces: [{ id: `w-g${item.gen}`, title: `WS${item.gen}`, machine_id: 'm1', cwd: `/ws/${item.gen}`, branch: 'main', available: true }]
          });
        } else {
          item.gate.reject(new Error('ws_fail'));
        }
        await Promise.resolve();
        await Promise.resolve();
      } else if (op === 3 && pendingFs.length > 0) {
        const idx = Math.floor(rand() * pendingFs.length);
        const [item] = pendingFs.splice(idx, 1);
        if (rand() < 0.65) {
          item.gate.resolve({ entries: [{ name: `file-${item.target}-g${item.gen}.ts`, dir: false }] });
        } else {
          item.gate.reject(new Error('fs_fail'));
        }
        await Promise.resolve();
        await Promise.resolve();
      } else if (op === 4) {
        currentTarget = currentTarget === 't-1' ? 't-2' : 't-1';
        model.setTarget(currentTarget);
        if (rand() < 0.5) menu.syncOwner(model, true);
      } else if (op === 5) {
        currentGen++;
        model.setGen(currentGen);
        if (rand() < 0.5) menu.syncOwner(model, true);
      } else if (op === 6) {
        if (rand() < 0.5) menu.resetAllCaches();
        else menu.close();
      }

      if (!menu.open) {
        assert.equal(menu.rows.length, 0, `seed=${seed}: closed menu must have zero rows`);
        assert.equal(menu.loading, false, `seed=${seed}: closed menu must not be loading`);
      } else {
        for (const r of menu.rows) {
          if (r.kind === 'workspace' && r.workspace) {
            assert.equal(
              r.workspace.id,
              `w-g${currentGen}`,
              `seed=${seed}: workspace row ${r.workspace.id} must not leak across generation ${currentGen}`
            );
          }
        }
      }
    }

    // Drain every remaining pending request and verify no stuck loading state when open with no pending requests.
    while (pendingWs.length > 0) pendingWs.shift().gate.reject(new Error('done'));
    while (pendingFs.length > 0) pendingFs.shift().gate.reject(new Error('done'));
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    assert.equal(menu.loading, false, `seed=${seed}: loading must settle to false after all fs flights complete`);
    if (menu.open && menu.rows.length === 0) {
      assert.notEqual(menu.emptyState, 'reading', `seed=${seed}: settled empty menu must not stay stuck in reading`);
    }
  }
});
