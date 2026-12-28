import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { testFixture } from './support/test-resources.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'adm-fix:arkts', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'adm-fix:transport', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('../core/')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'adm-fix:arkts') return { format: 'module', source: 'export const util = {};', shortCircuit: true };
    if (url === 'adm-fix:transport') {
      return {
        format: 'module',
        source: `
          export class HttpFailure extends Error {
            constructor(status, code, resultUnknown = false, resultPending = false) {
              super(code || 'request_failed');
              this.status = status;
              this.code = code || 'request_failed';
              this.resultUnknown = resultUnknown;
              this.resultPending = resultPending;
            }
          }
        `,
        shortCircuit: true
      };
    }
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { AdminWorkspace } = await import('../entry/src/main/ets/models/AdminWorkspace.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HttpFailure } = await import('adm-fix:transport');
const createAdminWorkspace = testFixture(AdminWorkspace, (ws) => ws.hide());

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeMachine(id, manager) {
  const row = new ResourceRow(id, id, 'machine');
  row.manager = manager;
  row.raw = JSON.stringify({ id, name: id, manager, online: true, trust: 'personal' });
  return row;
}

function makeClient(options = {}) {
  const savedViews = options.savedViews ?? new Map();
  const children = options.children ?? {};
  let generation = options.generation ?? 1;
  const manager = options.manager ?? 'work';
  const client = {
    profile: { id: 'p1', manager },
    connected: options.connected !== false,
    demo: false,
    features: [],
    machines: options.machines ?? [],
    scope: () => 'p1:' + manager,
    connectionGeneration: () => generation,
    setGeneration: (g) => { generation = g; },
    owns: (g, s) => client.connected && g === generation && s === client.scope(),
    operationBlocked: () => false,
    repo: () => ({
      call: async (path, method = 'GET', body = {}, _op = '', admit) => {
        if (method !== 'GET' && admit && !admit()) throw new HttpFailure(0, 'request_updated');
        if (options.onCall) return await options.onCall({ manager, path, method, body });
        return { ok: true };
      }
    }),
    async viewFor(row) {
      if (!row.manager || row.manager === manager) return client;
      const child = children[row.manager];
      if (!child) throw new Error('offline');
      return child;
    },
    async loadView(key) {
      return savedViews.get(client.scope() + ':' + key) || '';
    },
    viewRevision(key) {
      return savedViews.get(client.scope() + ':epoch:' + key) || 0;
    },
    async saveView(key, value, expectedEpoch) {
      const epochKey = client.scope() + ':epoch:' + key;
      if (expectedEpoch !== undefined && (savedViews.get(epochKey) || 0) !== expectedEpoch) {
        throw new Error('request_updated');
      }
      savedViews.set(client.scope() + ':' + key, value);
      savedViews.set(epochKey, (savedViews.get(epochKey) || 0) + 1);
    }
  };
  return client;
}

test('loadMoveMachines skips disconnected managers instead of aborting and dropping movable machines for online managers', async () => {
  const disconnectedMgr = makeClient({ manager: 'offline-mgr', connected: false });
  const onlineMgr = makeClient({
    manager: 'online-mgr',
    connected: true,
    onCall: async ({ path }) => {
      if (path === '/api/v1/machines') {
        return { machines: [{ id: 'mac-2', name: 'Mac 2', manager: 'online-mgr', online: true }] };
      }
      return {};
    }
  });
  const root = makeClient({
    manager: 'work',
    children: { 'offline-mgr': disconnectedMgr, 'online-mgr': onlineMgr },
    onCall: async ({ path }) => {
      if (path === '/api/v1/managers') {
        return {
          default: 'work',
          managers: [
            { id: 'offline-mgr', name: 'Offline', online: true, default: false, builtin: false },
            { id: 'work', name: 'Work', online: true, default: true, builtin: true },
            { id: 'online-mgr', name: 'Online', online: true, default: false, builtin: false }
          ]
        };
      }
      if (path === '/api/v1/machines') {
        return { machines: [{ id: 'mac-1', name: 'Mac 1', manager: 'work', online: true }] };
      }
      return {};
    }
  });

  const ws = createAdminWorkspace();
  await ws.open(root, 'managers', true);

  const ids = ws.moveChoices().map((r) => r.id).sort();
  assert.deepEqual(ids, ['mac-1', 'mac-2'], 'disconnected sibling manager must not drop movable machines from connected managers');
  const onlineManagerRow = ws.managers.find((m) => m.id === 'online-mgr');
  assert.equal(ws.managerCanDelete(onlineManagerRow), false, 'manager owning mac-2 must not appear deletable');
});

test('opening engine or node_update for an explicit machine row is not overwritten by stale saved draft selected_machine', async () => {
  const savedViews = new Map();
  savedViews.set(
    'p1:work:admin-workspace:engine',
    JSON.stringify({ dirty: false, selected_machine: 'mac-old' })
  );

  const macOld = makeMachine('mac-old', 'work');
  const macNew = makeMachine('mac-new', 'work');
  const root = makeClient({
    manager: 'work',
    savedViews,
    machines: [macOld, macNew],
    onCall: async ({ path }) => {
      if (path === '/api/v1/machines') {
        return {
          machines: [
            { id: 'mac-old', name: 'Old Mac', engine: 'herdr', engine_hosts: ['herdr'], engine_default: 'herdr' },
            { id: 'mac-new', name: 'New Mac', engine: 'orca', engine_hosts: ['orca'], engine_default: 'orca' }
          ]
        };
      }
      return {};
    }
  });

  const ws = createAdminWorkspace();
  await ws.open(root, 'engine', true, macNew);

  assert.equal(ws.selectedMachine, 'mac-new', 'explicitly opened machine must not be overwritten by stale draft selected_machine');
  assert.equal(ws.selectedEngine, 'orca');
});

test('setMemoryDreaming reverts optimistic toggle when selection changes mid-flight and PUT fails', async () => {
  const putGate = deferred();
  const root = makeClient({
    manager: 'work',
    onCall: async ({ path, method }) => {
      if (path.startsWith('/api/v1/assistant/memory')) {
        return {
          files: [
            { name: 'MEMORY.md', content: 'First file', updated_at: '2026-12-01T00:00:00Z' },
            { name: 'notes.md', content: 'Second file', updated_at: '2026-12-02T00:00:00Z' }
          ]
        };
      }
      if (path === '/api/v1/assistant' && method === 'GET') {
        return { manager: 'work', memory_dreaming: false };
      }
      if (path === '/api/v1/assistant' && method === 'PUT') {
        return await putGate.promise;
      }
      return {};
    }
  });

  const ws = createAdminWorkspace();
  await ws.open(root, 'memory', true);
  assert.equal(ws.memoryDreaming, false);
  assert.equal(ws.selectedMemory, 'MEMORY.md');

  const snapshot = ws.capture('/api/v1/assistant');
  const togglePromise = ws.setMemoryDreaming(snapshot, true);
  assert.equal(ws.memoryDreaming, true);

  // User clicks another memory file on the same page while the dreaming PUT is in flight.
  ws.selectMemory('notes.md');

  // Server rejects the PUT.
  putGate.reject(new HttpFailure(500, 'server_error'));
  const ok = await togglePromise;

  assert.equal(ok, false);
  assert.equal(ws.memoryDreaming, false, 'failed dreaming toggle must roll back optimistic state even after selectMemory()');
  assert.equal(ws.memoryDreamingSaving, false);
});

test('deleteMemory loads the next remaining memory file content immediately and advances revision', async () => {
  let failRefresh = false;
  const root = makeClient({
    manager: 'work',
    onCall: async ({ path, method }) => {
      if (path.startsWith('/api/v1/assistant/memory') && method === 'GET') {
        if (failRefresh) throw new HttpFailure(503, 'offline');
        return {
          files: [
            { name: 'first.md', content: 'Alpha body', updated_at: '2026-12-01T00:00:00Z' },
            { name: 'second.md', content: 'Beta body', updated_at: '2026-12-02T00:00:00Z' }
          ]
        };
      }
      if (path === '/api/v1/assistant' && method === 'GET') {
        return { manager: 'work', memory_dreaming: false };
      }
      if (path === '/api/v1/assistant/memory/first.md' && method === 'DELETE') {
        failRefresh = true;
        return { ok: true };
      }
      return {};
    }
  });

  const ws = createAdminWorkspace();
  await ws.open(root, 'memory', true);
  assert.equal(ws.selectedMemory, 'first.md');
  assert.equal(ws.memoryDraft, 'Alpha body');

  const snap = ws.capture('/api/v1/assistant/memory/first.md');
  assert.equal(await ws.deleteMemory(snap, 'first.md'), true);
  assert.equal(ws.selectedMemory, 'second.md');
  assert.equal(ws.memoryDraft, 'Beta body', 'deleting first.md must immediately populate second.md content even if refresh fails');
  assert.equal(ws.admits(snap), false, 'deleteMemory must advance revision so prior capture is invalidated');
});

test('bounded deterministic seeded interleaving of memoryDreaming toggles, selectMemory, and server replies preserves toggle consistency', async () => {
  function lcg(seed) {
    let s = seed >>> 0;
    return () => {
      s = (Math.imul(1664525, s) + 1013904223) >>> 0;
      return s / 0x100000000;
    };
  }

  for (let seed = 1; seed <= 20; seed++) {
    const rand = lcg(seed);
    let serverDreaming = false;
    let pendingPut = null;

    const root = makeClient({
      manager: 'work',
      onCall: async ({ path, method, body }) => {
        if (path.startsWith('/api/v1/assistant/memory')) {
          return {
            files: [
              { name: 'a.md', content: 'A', updated_at: '2026-12-01T00:00:00Z' },
              { name: 'b.md', content: 'B', updated_at: '2026-12-02T00:00:00Z' }
            ]
          };
        }
        if (path === '/api/v1/assistant' && method === 'GET') {
          return { manager: 'work', memory_dreaming: serverDreaming };
        }
        if (path === '/api/v1/assistant' && method === 'PUT') {
          const gate = deferred();
          pendingPut = { requested: body.memory_dreaming, gate };
          return await gate.promise;
        }
        return {};
      }
    });

    const ws = createAdminWorkspace();
    await ws.open(root, 'memory', true);
    const inFlight = [];

    for (let step = 0; step < 20; step++) {
      const op = Math.floor(rand() * 4);
      if (op === 0 && !ws.memoryDreamingSaving) {
        const nextVal = !ws.memoryDreaming;
        inFlight.push(ws.setMemoryDreaming(ws.capture('/api/v1/assistant'), nextVal));
      } else if (op === 1) {
        ws.selectMemory(ws.selectedMemory === 'a.md' ? 'b.md' : 'a.md');
      } else if (op === 2 && pendingPut) {
        const current = pendingPut;
        pendingPut = null;
        if (rand() < 0.55) {
          serverDreaming = current.requested;
          current.gate.resolve({ manager: 'work', memory_dreaming: serverDreaming });
        } else {
          current.gate.reject(new HttpFailure(500, 'failed'));
        }
        await Promise.resolve();
        await Promise.resolve();
      } else if (op === 3 && pendingPut) {
        const current = pendingPut;
        pendingPut = null;
        // Echo wrong manager -> must fail verification and roll back.
        current.gate.resolve({ manager: 'other', memory_dreaming: current.requested });
        await Promise.resolve();
        await Promise.resolve();
      }
    }

    if (pendingPut) {
      const current = pendingPut;
      pendingPut = null;
      current.gate.reject(new HttpFailure(500, 'failed'));
    }
    await Promise.all(inFlight);

    assert.equal(ws.memoryDreamingSaving, false, `seed=${seed}: saving flag must settle to false`);
    assert.equal(
      ws.memoryDreaming,
      serverDreaming,
      `seed=${seed}: settled memoryDreaming (${ws.memoryDreaming}) must match authoritative server state (${serverDreaming})`
    );
    ws.hide();
  }
});
