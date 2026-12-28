import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const liveViewSyncs = [];
const calendarBehavior = { hasPermission: true, ok: true, events: [] };

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/OverviewModel.ets')) {
      if (specifier === '../platform/HubTransport') return { url: 'oml-stub:transport', shortCircuit: true };
      if (specifier === '../platform/NativeCalendarEvents') return { url: 'oml-stub:calendar', shortCircuit: true };
      if (specifier === '../platform/NativeLiveView') return { url: 'oml-stub:liveview', shortCircuit: true };
      if (specifier === './ClientModel') return { url: 'oml-stub:client', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'oml-stub:kit', shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'oml-stub:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed') {
              super(code);
              this.status = status;
              this.code = code;
            }
          }
        `
      };
    }
    if (url === 'oml-stub:calendar') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const NativeCalendarEvents = {
            hasReadPermission: () => globalThis.__omlCalendar.hasPermission,
            readEventsChecked: async () => ({
              events: globalThis.__omlCalendar.events,
              ok: globalThis.__omlCalendar.ok
            }),
            readEvents: async () => globalThis.__omlCalendar.events
          };
        `
      };
    }
    if (url === 'oml-stub:liveview') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          let rev = 0;
          export const nativeLiveView = {
            reserveMeetingRevision: () => ++rev,
            syncMeetingsFromSchedule: async (...args) => { globalThis.__omlLiveViewSyncs.push(args); }
          };
        `
      };
    }
    if (url === 'oml-stub:client') {
      return { format: 'module', shortCircuit: true, source: 'export class ClientModel {}' };
    }
    if (url === 'oml-stub:kit') {
      return { format: 'module', shortCircuit: true, source: 'export const util = {}; export const common = {};' };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

globalThis.__omlCalendar = calendarBehavior;
globalThis.__omlLiveViewSyncs = liveViewSyncs;

const { HttpFailure } = await import('oml-stub:transport');
const { OverviewModel } = await import('../entry/src/main/ets/models/OverviewModel.ets');
const { resourcesFleetStatus } = await import('../entry/src/main/ets/core/ResourcesCore.ts');

async function flushMicrotasks(rounds = 15) {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve();
  }
}

function mulberry32(seed) {
  let a = seed >>> 0;
  return () => {
    a |= 0;
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function makeClient(callImpl, initialState = {}) {
  const state = {
    connected: true,
    demo: false,
    generation: 1,
    scope: 'hub-1/work',
    ...initialState
  };
  const client = {
    get connected() { return state.connected; },
    get demo() { return state.demo; },
    profile: { id: 'hub-1', url: 'https://hub.example', name: 'Hub', manager: 'work' },
    features: [],
    managers: [],
    rosterDefaultId: 'work',
    machines: [],
    directoryMachines: [],
    directoryReady: false,
    sessions: [],
    todos: [],
    pendingDecisions: [],
    notifications: [],
    directoryOwners: () => [],
    isDetached: () => false,
    currentWidgetOwnerScope: () => state.scope,
    currentWidgetMeetingEpoch: () => state.generation,
    updateWidgetMeetings: () => {},
    scope: () => state.scope,
    connectionGeneration: () => state.generation,
    owns: (g, s) => state.connected && g === state.generation && s === state.scope,
    repo: () => ({
      call: (path, method = 'GET') => callImpl(path, method, state)
    })
  };
  return { client, state };
}

function defaultResponses(path, openCount = 0) {
  if (path.startsWith('/api/v1/tasks')) return { tasks: [], counts: { open: openCount } };
  if (path === '/api/v1/assistant/tasks') return { tasks: [] };
  if (path === '/api/v1/assistant/notifications') return { notifications: [] };
  if (path === '/api/v1/interactions') return { interactions: [] };
  if (path.startsWith('/api/v1/metrics')) return { machines: [] };
  if (path.startsWith('/api/v1/recordings')) return { recordings: [] };
  if (path.startsWith('/api/v1/usage/') || path.startsWith('/api/v1/kb/') ||
      path.startsWith('/api/v1/assistant/overview-digest') || path.startsWith('/api/v1/overview/')) {
    throw new HttpFailure(404, 'not_found');
  }
  return {};
}

test('OverviewModel releases loading flag when same-Hub reconnect bumps connectionGeneration mid-refresh', async () => {
  const metricsGate = Promise.withResolvers();
  let callCount = 0;
  const { client, state } = makeClient(async (path) => {
    if (path === '/api/v1/metrics') {
      callCount++;
      if (callCount === 1) return metricsGate.promise;
      return { machines: [] };
    }
    return defaultResponses(path, callCount === 1 ? 1 : 4);
  });

  const model = new OverviewModel();
  const first = model.refresh(client, false);
  await flushMicrotasks();
  assert.equal(model.loading, true);

  // Same-Hub reconnect bumps connectionGeneration without changing scope.
  state.generation++;
  metricsGate.resolve({ machines: [] });
  await first;

  assert.equal(model.loading, false, 'loading must not wedge true after generation bump mid-refresh');

  // Subsequent non-forced refresh must run and populate fresh data.
  await model.refresh(client, false);
  assert.equal(model.loading, false);
  assert.equal(model.openTodosCount, 4, 'subsequent non-forced refresh must not be skipped by wedged loading');
});

test('OverviewModel non-forced refresh on a new connectionGeneration supersedes a hanging stale generation refresh', async () => {
  const hangingGate = Promise.withResolvers();
  let metricsCalls = 0;
  const { client, state } = makeClient(async (path) => {
    if (path === '/api/v1/metrics') {
      metricsCalls++;
      if (metricsCalls === 1) return hangingGate.promise;
      return { machines: [] };
    }
    return defaultResponses(path, metricsCalls === 1 ? 2 : 7);
  });

  const model = new OverviewModel();
  const first = model.refresh(client, false);
  await flushMicrotasks();
  assert.equal(model.loading, true);

  // Hub reconnects while generation-1 refresh is still hanging on a dead socket.
  state.generation++;
  await model.refresh(client, false);
  assert.equal(model.loading, false);
  assert.equal(model.openTodosCount, 7, 'new generation refresh must supersede hanging old generation refresh');

  // Late completion of generation-1 refresh must not overwrite generation-2 data or toggle loading.
  hangingGate.resolve({ machines: [] });
  await first;
  assert.equal(model.loading, false);
  assert.equal(model.openTodosCount, 7);
});

test('OverviewModel fences in-flight refresh when client switches to offline or demo on the same scope', async () => {
  const gate = Promise.withResolvers();
  const { client, state } = makeClient(async (path) => {
    if (path === '/api/v1/metrics') return gate.promise;
    return defaultResponses(path, 9);
  });

  const model = new OverviewModel();
  const inflight = model.refresh(client, false);
  await flushMicrotasks();
  assert.equal(model.loading, true);

  // Client switches into demo mode on the same scope before the live refresh finishes.
  state.demo = true;
  await model.refresh(client, false);
  const demoOpen = model.openTodosCount;
  assert.equal(model.loading, false);

  // Late live refresh settles (even if state.connected was still true): must NOT clobber demo state.
  gate.resolve({ machines: [] });
  await inflight;
  assert.equal(model.openTodosCount, demoOpen, 'stale live refresh must not overwrite demo snapshot');
  assert.equal(model.loading, false);
});

test('OverviewModel fences QuotaTileExpiry timer callbacks against generation/ownership drop', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout', 'Date'], now: 1_700_000_000_000 });
  const now = Date.now();
  const { client, state } = makeClient(async (path) => {
    if (path === '/api/v1/usage/windows') {
      return {
        accounts: [{
          id: 'acc-1',
          provider: 'anthropic',
          name: 'Claude',
          sampled_at: new Date(now - 5_000).toISOString(),
          stale: false,
          stale_at: new Date(now + 10_000).toISOString(),
          hide_stale_windows: true,
          windows: [{ label: '5h', window_minutes: 300, used_percent: 82, resets_at: new Date(now + 3600_000).toISOString() }]
        }]
      };
    }
    return defaultResponses(path, 1);
  });

  const model = new OverviewModel();
  model.quotaExpiry.setActive(true);
  await model.refresh(client, true);
  assert.ok(model.tokens.tightestQuota !== null, 'initial quota tile should be populated');
  const beforeQuota = model.tokens.tightestQuota;

  // Ownership drops (e.g., disconnect/reconnect without reset) before the stale_at deadline fires.
  state.generation++;
  t.mock.timers.tick(15_000);

  assert.equal(model.tokens.tightestQuota, beforeQuota, 'stale quotaExpiry callback must not mutate tokens after ownership drop');
  model.reset();
});

test('seeded interleaving property: concurrent refreshes, reconnects, scope switches, demo/offline toggles, and resets never wedge loading or leak cross-scope state', async () => {
  const SEEDS = 50;
  const STEPS = 35;

  for (let seed = 1; seed <= SEEDS; seed++) {
    const rand = mulberry32(seed * 1664525 + 1013904223);
    const pending = [];
    const scopeTodos = { 'hub-1/work': 11, 'hub-2/personal': 22 };
    const { client, state } = makeClient((path, _method, st) => {
      const gate = Promise.withResolvers();
      pending.push({ path, scope: st.scope, gate });
      return gate.promise;
    });

    const model = new OverviewModel();
    const ops = [];
    let wasReset = false;

    const settleOne = async (idx) => {
      const [item] = pending.splice(idx, 1);
      if (rand() < 0.3) {
        item.gate.reject(new HttpFailure(rand() < 0.5 ? 404 : 500, 'err'));
      } else {
        try {
          item.gate.resolve(defaultResponses(item.path, scopeTodos[item.scope] || 0));
        } catch (err) {
          item.gate.reject(err);
        }
      }
      await flushMicrotasks(4);
    };

    for (let step = 0; step < STEPS; step++) {
      const r = rand();
      if (r < 0.25) {
        wasReset = false;
        ops.push(model.refresh(client, rand() < 0.35));
      } else if (r < 0.35) {
        state.generation++;
      } else if (r < 0.45) {
        state.scope = state.scope === 'hub-1/work' ? 'hub-2/personal' : 'hub-1/work';
        state.generation++;
      } else if (r < 0.52) {
        state.connected = !state.connected;
        if (state.connected) state.generation++;
      } else if (r < 0.58) {
        state.demo = !state.demo;
        state.generation++;
      } else if (r < 0.65) {
        model.reset();
        wasReset = true;
      } else if (pending.length > 0) {
        await settleOne(Math.floor(rand() * pending.length));
      }
      await flushMicrotasks(2);
    }

    while (pending.length > 0) {
      await settleOne(Math.floor(rand() * pending.length));
    }
    await Promise.allSettled(ops);
    await flushMicrotasks(8);

    assert.equal(model.loading, false, `seed=${seed}: OverviewModel.loading wedged true at quiescence`);
    if (wasReset) {
      assert.equal(model.lastLoadedMs, 0, `seed=${seed}: reset OverviewModel leaked stale lastLoadedMs`);
      assert.equal(model.openTodosCount, 0, `seed=${seed}: reset OverviewModel leaked stale openTodosCount`);
    }
    model.reset();
  }
});

test('OverviewModel surfaces errors across cached KB, 404 usage fallbacks, and Hub-local interactions when assistant is offline', async () => {
  // 1. Successful refresh with KB stats followed by total HTTP 500 failure must still surface error='failed'.
  let failAll = false;
  const { client: cachedClient } = makeClient(async (path) => {
    if (failAll) throw new HttpFailure(500, 'internal_error');
    if (path === '/api/v1/kb/stats') return { entries: { docs: 5, total: 5 }, search_index: { ready: true } };
    return defaultResponses(path, 1);
  });
  const model = new OverviewModel();
  await model.refresh(cachedClient, true);
  assert.equal(model.error, '');
  assert.equal(model.knowledge?.total, 5);

  failAll = true;
  await model.refresh(cachedClient, true);
  assert.equal(model.error, 'failed');
  assert.equal(model.needsYouError, 'failed');
  assert.equal(model.scheduleError, 'failed');

  // 2. Cold refresh with 500 everywhere except usage 404 must still surface error='failed'.
  const { client: coldClient } = makeClient(async (path) => {
    if (path.startsWith('/api/v1/usage/')) throw new HttpFailure(404, 'not_found');
    throw new HttpFailure(500, 'internal_error');
  });
  const coldModel = new OverviewModel();
  await coldModel.refresh(coldClient, true);
  assert.equal(coldModel.error, 'failed');

  // 3. Hub-local /interactions succeeding must NOT suppress 503 assistant_offline from assistant endpoints.
  const { client: assistantOfflineClient } = makeClient(async (path) => {
    if (path === '/api/v1/interactions') return { interactions: [] };
    throw new HttpFailure(503, 'assistant_offline');
  });
  const offlineModel = new OverviewModel();
  await offlineModel.refresh(assistantOfflineClient, true);
  assert.equal(offlineModel.error, 'assistant_offline');
  assert.equal(offlineModel.needsYouError, 'assistant_offline');
  assert.equal(offlineModel.scheduleError, 'assistant_offline');
});

test('OverviewModel marks scheduleError when a native calendar read or recordings endpoint fails', async () => {
  const { client } = makeClient(async (path) => defaultResponses(path, 0));
  const model = new OverviewModel();
  // Ongoing event avoids crossing local midnight when running after 23:30.
  const ongoingStart = Date.now() - 60_000;
  const ongoingEnd = Date.now() + 60_000;

  globalThis.__omlCalendar.ok = true;
  globalThis.__omlCalendar.events = [{
    id: 'ev-1',
    title: 'Design Review',
    calendarName: 'Work',
    startMs: ongoingStart,
    endMs: ongoingEnd,
    allDay: false
  }];
  await model.refresh(client, true, {});
  assert.equal(model.scheduleError, '');
  assert.equal(model.calendar.nextEvent?.title, 'Design Review');

  // Native calendar read fails on subsequent refresh -> scheduleError must be set so UI never renders false "Clear schedule".
  globalThis.__omlCalendar.ok = false;
  globalThis.__omlCalendar.events = [];
  await model.refresh(client, true, {});
  assert.equal(model.scheduleError, 'failed');

  // Confirmed empty native calendar read clears scheduleError cleanly.
  globalThis.__omlCalendar.ok = true;
  globalThis.__omlCalendar.events = [];
  await model.refresh(client, true, {});
  assert.equal(model.scheduleError, '');

  // Past meeting today + HTTP 500 on /api/v1/recordings?now=1 must still surface scheduleError='failed'.
  const { client: recFailClient } = makeClient(async (path) => {
    if (path === '/api/v1/recordings?now=1') throw new HttpFailure(500, 'request_failed');
    return defaultResponses(path, 0);
  });
  const pastStart = Date.now() - 3 * 60_000;
  const pastEnd = Date.now() - 2 * 60_000;
  globalThis.__omlCalendar.ok = true;
  globalThis.__omlCalendar.events = [{
    id: 'ev-past',
    title: 'Earlier Standup',
    calendarName: 'Work',
    startMs: pastStart,
    endMs: pastEnd,
    allDay: false
  }];
  await model.refresh(recFailClient, true, {});
  assert.equal(model.scheduleError, 'failed');
});

test('OverviewModel propagates missingOwners for failed/disconnected peers, directoryUnavailable, and malformed metrics', async () => {
  const healthyMetrics = (id) => ({
    machines: [{
      machine_id: id,
      online: true,
      latest: { cpu: 15, mem_used: 2, mem_total: 4 },
      usage: { today: { in: 20, out: 10, cache_read: 3, cache_write: 2 } }
    }]
  });

  // 1. Failed peer owner -> missingOwners=true, status='unknown' (never 'overview_computers_all_normal'), no partial token subtotal.
  const { client: local1 } = makeClient(async (path) =>
    path === '/api/v1/metrics' ? healthyMetrics('local-1') : defaultResponses(path, 0)
  );
  const { client: failingPeer } = makeClient(async () => { throw new HttpFailure(500, 'peer_down'); });
  local1.directoryOwners = () => [local1, failingPeer];
  const m1 = new OverviewModel();
  await m1.refresh(local1, true);
  assert.equal(m1.computers.fleet.missingOwners, true);
  assert.equal(m1.computers.fleet.todayTokensTotal, null, 'partial fleet must not surface a partial token subtotal');
  assert.equal(resourcesFleetStatus(m1.computers.fleet, k => k), 'unknown');
  assert.equal(m1.tokens.today.source, 'none');

  // 2. directoryUnavailable > 0 -> missingOwners=true even when local metrics succeed.
  const { client: local2 } = makeClient(async (path) =>
    path === '/api/v1/metrics' ? healthyMetrics('local-2') : defaultResponses(path, 0)
  );
  local2.directoryUnavailable = 1;
  const m2 = new OverviewModel();
  await m2.refresh(local2, true);
  assert.equal(m2.computers.fleet.missingOwners, true);
  assert.equal(m2.computers.fleet.todayTokensTotal, null);
  assert.equal(resourcesFleetStatus(m2.computers.fleet, k => k), 'unknown');

  // 3. Malformed /api/v1/metrics ({} or missing machine id) -> missingOwners=true, status='unknown' (not 'overview_computers_none').
  for (const malformed of [{}, { machines: [{}] }]) {
    const { client: local3 } = makeClient(async (path) =>
      path === '/api/v1/metrics' ? malformed : defaultResponses(path, 0)
    );
    const m3 = new OverviewModel();
    await m3.refresh(local3, true);
    assert.equal(m3.computers.fleet.missingOwners, true);
    assert.equal(resourcesFleetStatus(m3.computers.fleet, k => k), 'unknown');
  }

  // 4. Disconnected peer -> missingOwners=true; once peer connects & succeeds -> all normal + full token total.
  const { client: local4 } = makeClient(async (path) =>
    path === '/api/v1/metrics' ? healthyMetrics('local-4') : defaultResponses(path, 0)
  );
  const { client: peer4, state: peer4State } = makeClient(async (path) =>
    path === '/api/v1/metrics' ? healthyMetrics('peer-4') : defaultResponses(path, 0),
    { scope: 'hub-2/work', connected: false }
  );
  local4.directoryOwners = () => [local4, peer4];
  const m4 = new OverviewModel();
  await m4.refresh(local4, true);
  assert.equal(m4.computers.fleet.missingOwners, true);
  assert.equal(resourcesFleetStatus(m4.computers.fleet, k => k), 'unknown');

  peer4State.connected = true;
  await m4.refresh(local4, true);
  assert.equal(m4.computers.fleet.missingOwners, false);
  assert.equal(m4.computers.fleet.totalCount, 2);
  assert.equal(m4.computers.fleet.todayTokensTotal, 70);
  assert.equal(resourcesFleetStatus(m4.computers.fleet, k => k), 'overview_computers_all_normal');
});
