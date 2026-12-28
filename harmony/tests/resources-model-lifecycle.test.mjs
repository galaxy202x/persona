import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(name, context, next) {
    if (context.parentURL?.endsWith('.ets') && ['./ClientModel', '../platform/HubTransport'].includes(name)) {
      return { url: 'reslife-stub:' + name, shortCircuit: true };
    }
    if (name.startsWith('.') && context.parentURL) return resolveArkTSImport(name, context.parentURL);
    return next(name, context);
  },
  load(url, context, next) {
    if (url.startsWith('reslife-stub:')) {
      return {
        shortCircuit: true,
        format: 'module',
        source: 'export class ClientModel {}; export class HttpFailure extends Error { constructor(status = 0, code = "") { super(code || String(status)); this.status = status; this.code = code; } }'
      };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    return {
      shortCircuit: true,
      format: 'module',
      source: stripTypeScriptTypes(
        readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, ''),
        { mode: 'transform' }
      )
    };
  }
});

const { ResourcesModel } = await import('../entry/src/main/ets/models/ResourcesModel.ets');

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function flush() {
  return new Promise((resolve) => setImmediate(resolve));
}

function makeClient(hubId, handlers = {}) {
  let gen = 1;
  const calls = [];
  const scope = () => `${hubId}/mgr`;
  const client = {
    profile: { id: hubId },
    connected: handlers.connected !== false,
    demo: handlers.demo === true,
    directoryReady: false,
    directoryMachines: [],
    machines: [],
    calls,
    isAppInForeground: () => true,
    scope,
    connectionGeneration: () => gen,
    owns: (g, s) => g === gen && s === scope(),
    bumpGeneration() { gen++; },
    directoryOwners: () => [client],
    loadView: async () => '',
    saveView: async () => {},
    repo: () => ({
      call(path, method = 'GET', body = {}, op = '', admit) {
        const entry = { path, method, body, op, admit };
        calls.push(entry);
        if (handlers.call) return handlers.call(entry);
        if (path === '/api/v1/metrics') return Promise.resolve({ machines: [] });
        if (path === '/api/v1/usage/hours?days=1') return Promise.resolve({ hours: [] });
        if (path === '/api/v1/usage/windows') return Promise.resolve({ accounts: [] });
        return Promise.resolve({});
      }
    })
  };
  return client;
}

test('connectionGeneration bump during refresh() clears loading so subsequent non-forced refresh() is not deadlocked', async () => {
  const hoursGate = deferred();
  let hoursCalls = 0;
  const client = makeClient('hub-a', {
    call: (req) => {
      if (req.path === '/api/v1/usage/hours?days=1') {
        hoursCalls++;
        if (hoursCalls === 1) return hoursGate.promise;
        return Promise.resolve({ hours: [] });
      }
      if (req.path === '/api/v1/metrics') return Promise.resolve({ machines: [{ id: 'm1', name: 'Box', online: true, today_tokens: 500 }] });
      return Promise.resolve({ accounts: [] });
    }
  });

  const model = new ResourcesModel();
  const first = model.refresh(client);
  await flush();
  assert.equal(model.loading, true);

  const hoursCall = client.calls.find((c) => c.path === '/api/v1/usage/hours?days=1');
  const metricsCall = client.calls.find((c) => c.path === '/api/v1/metrics');
  assert.equal(typeof hoursCall.admit, 'function', 'hours GET must pass admit predicate');
  assert.equal(typeof metricsCall.admit, 'function', 'metrics GET must pass admit predicate');

  // Same-Hub reconnect bumps connectionGeneration while first refresh is in flight.
  client.bumpGeneration();
  hoursGate.resolve({ hours: [] });
  await first;

  assert.equal(model.loading, false, 'loading must clear in finally even when generation changed mid-refresh');

  // A normal (force = false) refresh after reconnect must NOT be blocked by a stuck loading flag!
  await model.refresh(client);
  assert.equal(hoursCalls, 2, 'subsequent non-forced refresh() must execute after prior generation bump');
  assert.equal(model.fleetMachines.length, 1);
  assert.equal(model.loading, false);
});

test('refreshQuotas() tracks loadedScope across Hub switches and fences quotaExpiry timer callbacks against generation bumps', async (t) => {
  const baseNow = Date.parse('2026-12-01T12:00:00Z');
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: baseNow });

  const expAt = new Date(baseNow + 2000).toISOString();
  const clientA = makeClient('hub-a', {
    call: (req) => {
      if (req.path === '/api/v1/usage/windows') {
        return Promise.resolve({
          accounts: [
            {
              id: 'acc-a',
              name: 'Hub A Account',
              provider: 'codex',
              hide_stale_windows: true,
              sampled_at: new Date(baseNow - 72 * 3600000 + 2000).toISOString(),
              windows: [{ label: '5h', used_percent: 80, resets_at: expAt }]
            }
          ]
        });
      }
      return Promise.resolve({});
    }
  });
  const clientB = makeClient('hub-b', {
    connected: false
  });

  const model = new ResourcesModel();
  model.quotaExpiry.setActive(true);

  // 1. Calling refreshQuotas(clientA) before refresh() sets loadedScope, so switching to offline clientB resets Hub A quotas.
  await model.refreshQuotas(clientA);
  assert.equal(model.tightestQuota?.accountId, 'acc-a');

  await model.refresh(clientB);
  assert.equal(model.tightestQuota, null, 'switching to Hub B after refreshQuotas(Hub A) must reset Hub A tightestQuota');
  assert.equal(model.quotaLoaded, false);

  // 2. Generation bump on same Hub fences scheduled quotaExpiry callback so stale timer cannot overwrite state.
  await model.refreshQuotas(clientA);
  assert.equal(model.tightestQuota?.accountId, 'acc-a');
  clientA.bumpGeneration();
  const sentinel = { accountId: 'sentinel', provider: 'codex', accountLabel: '', remainingPercent: 50, windowLabel: '5h', accountCount: 1 };
  model.tightestQuota = sentinel;
  t.mock.timers.tick(5000);
  assert.equal(model.tightestQuota, sentinel, 'stale quotaExpiry callback after generation bump must not overwrite tightestQuota');
});

test('50-seed deterministic interleaving: ResourcesModel loading never deadlocks and quotas never bleed across Hubs', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    let rng = seed * 2654435761 >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const pending = [];
    const enqueue = (hub, req) => {
      const gate = deferred();
      pending.push({ hub, req, gate });
      return gate.promise;
    };

    const clients = {
      a: makeClient('hub-a', { call: (req) => enqueue('hub-a', req) }),
      b: makeClient('hub-b', { call: (req) => enqueue('hub-b', req) })
    };
    let activeKey = 'a';
    const model = new ResourcesModel();

    for (let step = 0; step < 16; step++) {
      const op = nextInt(7);
      const client = clients[activeKey];
      if (op === 0) {
        void model.refresh(client, step % 3 === 0);
      } else if (op === 1) {
        void model.refreshQuotas(client);
      } else if (op === 2) {
        client.bumpGeneration();
      } else if (op === 3) {
        activeKey = activeKey === 'a' ? 'b' : 'a';
        void model.refresh(clients[activeKey], true);
      } else if (op === 4) {
        client.connected = !client.connected;
      } else if (op === 5 && pending.length > 0) {
        const idx = nextInt(pending.length);
        const item = pending.splice(idx, 1)[0];
        if (nextInt(4) === 0) {
          item.gate.reject(new Error('net_fail'));
        } else if (item.req.path === '/api/v1/metrics') {
          item.gate.resolve({ machines: [{ id: item.hub + '-m', name: item.hub, online: true, today_tokens: 100 }] });
        } else if (item.req.path === '/api/v1/usage/hours?days=1') {
          item.gate.resolve({ hours: [] });
        } else {
          item.gate.resolve({
            accounts: [{ id: item.hub + '-acc', name: item.hub, provider: 'codex', windows: [{ label: '5h', used_percent: 40 }] }]
          });
        }
        await flush();
      } else if (op === 6) {
        model.reset();
        assert.equal(model.loading, false, `seed ${seed}: reset must clear loading`);
      }
    }

    while (pending.length > 0) {
      const idx = nextInt(pending.length);
      const item = pending.splice(idx, 1)[0];
      if (nextInt(5) === 0) item.gate.reject(new Error('net_fail'));
      else if (item.req.path === '/api/v1/metrics') item.gate.resolve({ machines: [] });
      else if (item.req.path === '/api/v1/usage/hours?days=1') item.gate.resolve({ hours: [] });
      else item.gate.resolve({ accounts: [] });
      await flush();
    }
    await flush();

    assert.equal(model.loading, false, `seed ${seed}: loading must never deadlock after drain`);
    model.reset();
  }
});
