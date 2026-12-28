import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

// Keep the model, wire types, projections and usage fallback real. Only platform boundaries and transport are fixtures.
const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['./ClientModel', 'export class ClientModel {}'],
  ['../platform/HubTransport', 'export class HttpFailure extends Error { constructor(status) { super(); this.status = status; } }'],
  ['../platform/NativeCalendarEvents', 'export const NativeCalendarEvents = {};'],
  ['../platform/NativeLiveView', 'export const nativeLiveView = { reserveMeetingRevision: () => 1, syncMeetingsFromSchedule: async () => {} };']
]);
registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: 'metrics-test:' + specifier, shortCircuit: true };
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('metrics-test:')) {
      return { format: 'module', source: stubs.get(url.slice('metrics-test:'.length)), shortCircuit: true };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(source, { mode: 'transform' }), shortCircuit: true };
  }
});

const { ResourcesModel } = await import('../entry/src/main/ets/models/ResourcesModel.ets');
const { OverviewModel } = await import('../entry/src/main/ets/models/OverviewModel.ets');
const { parseMetricsMachines, computeResourcesFleetSummary } = await import('../entry/src/main/ets/core/ResourcesCore.ts');
const { normalizeCpuTrendSamples } = await import('../entry/src/main/ets/core/OverviewCore.ts');

// devices/metrics.go MachineMetrics, proto/metrics.go MetricSample, devices/usage.go UsageCard.
// The sample's cores array contains percentages. The weighting factor is system.cores.
const hot = {
  machine_id: 'hot', online: true, system: { cores: 8, os: 'linux', memory: 10000 },
  latest: { t: 1800000000, cpu: 96, cores: [20, 30], mem_used: 9300, mem_total: 10000 },
  usage: { today: { in: 11, out: 23, cache_write: 71, cache_read: 101, req: 2 }, per_minute: 9 },
  points: [{ t: 1800000000, cpu: 12 }]
};
const noSample = { machine_id: 'idle', online: true, system: { cores: 64, memory: 65536 }, points: [] };

function clientFor(machines, histories = {}) {
  const calls = [];
  const repo = {
    async call(path, method = 'GET') {
      calls.push([method, path]);
      if (path === '/api/v1/metrics') return { machines };
      if (path === '/api/v1/usage/hours?days=1') throw new Error('hours unavailable');
      if (path === '/api/v1/tasks') return { tasks: [], counts: { open: 0 } };
      const match = /^\/api\/v1\/machines\/([^/]+)\/metrics\?range=24h$/.exec(path);
      if (match) return { range: '24h', step: 240, metrics: { machine_id: match[1], online: true, points: histories[match[1]] ?? [] } };
      return {};
    }
  };
  return {
    calls, repo: () => repo, connected: true, demo: false, features: [], profile: { id: 'local', manager: 'assistant' },
    directoryReady: false, directoryMachines: [], machines: [], todos: [], pendingDecisions: [], roster: [],
    directoryOwners: () => [], isDetached: () => false, isAppInForeground: () => false,
    scope: () => 'local/assistant', connectionGeneration: () => 1, owns: (g, s) => g === 1 && s === 'local/assistant'
  };
}

test('B40 dashboard decoding distinguishes system capacity from per-core readings and includes cache usage', () => {
  const [row] = parseMetricsMachines({ machines: [hot] });
  assert.deepEqual([row.id, row.platform, row.cores, row.cpuPercent, row.memoryPercent, row.todayTokens],
    ['hot', 'linux', 8, 96, 93, 206]);
});

test('B40 Resources and Overview surface a critical host and use its usage when hourly reads fail', async () => {
  const client = clientFor([hot]);
  const resources = new ResourcesModel();
  const overview = new OverviewModel();
  await Promise.all([resources.refresh(client, true), overview.refresh(client, true)]);
  assert.equal(client.calls.filter(([, path]) => path === '/api/v1/metrics').length, 2);
  for (const [fleet, today] of [[resources.fleetSummary, resources.todaySummary], [overview.computers.fleet, overview.tokens.today]]) {
    assert.deepEqual([fleet.cpuPercent, fleet.memoryPercent, fleet.criticalCount, fleet.anyCritical,
      fleet.exceptions.map(e => e.kind), today.source, today.todayTokens], [96, 93, 1, true, ['critical'], 'machines', 206]);
  }
  assert.deepEqual(overview.computers.previewExceptions.map(e => e.id), ['hot']);
});

test('B40 missing samples cannot dilute a fleet, while real zero and partial measurements remain valid', () => {
  const summary = (...machines) => computeResourcesFleetSummary(parseMetricsMachines({ machines }));
  const empty = summary(noSample);
  assert.deepEqual([empty.onlineCount, empty.cpuPercent, empty.memoryPercent], [1, null, null]);
  const first = { ...noSample, machine_id: 'first', latest: { mem_used: 32768, mem_total: 0 } };
  const partial = summary(first);
  assert.deepEqual([partial.cpuPercent, partial.memoryPercent], [null, 50]);
  const zero = { ...hot, machine_id: 'zero', latest: { cpu: 0, mem_used: 0, mem_total: 10000 } };
  const result = summary(hot, noSample, zero, { ...hot, online: false, machine_id: 'off' });
  assert.deepEqual([result.cpuPercent, result.memoryPercent, result.criticalCount, result.offlineCount], [48, 46.5, 1, 1]);
});

test('B40 cache-only directory rows are not measurements in either page', async () => {
  const client = clientFor([]);
  client.connected = false;
  client.machines = [{ id: 'node', title: 'Node', state: 'online', data: () => ({ online: true, cores: 4 }) }];
  const resources = new ResourcesModel();
  const overview = new OverviewModel();
  await Promise.all([resources.refresh(client), overview.refresh(client)]);
  assert.deepEqual([resources.fleetSummary, overview.computers.fleet].map(f => [f.onlineCount, f.cpuPercent, f.memoryPercent]),
    [[1, null, null], [1, null, null]]);
  assert.equal(client.calls.length, 0);
});

test('B40 measured zero usage differs from a machine that never reported usage', async () => {
  const client = clientFor([noSample]);
  const resources = new ResourcesModel();
  await resources.refresh(client);
  assert.equal(resources.todaySummary.source, 'none');
  const zero = { ...noSample, usage: { today: { in: 0, out: 0, cache_read: 0, cache_write: 0, req: 0 } } };
  await resources.refresh(clientFor([zero]), true);
  assert.deepEqual([resources.todaySummary.source, resources.todaySummary.todayTokens], ['machines', 0]);
});

test('B40 nested metric history is read without losing legacy points, samples and cards support', () => {
  const [legacy] = parseMetricsMachines({ cards: [{ id: 'legacy', cpu: { percent: 45, cores: 4 },
    memory: { used: 400, total: 800 }, usage: { today: 1200 } }] });
  assert.deepEqual([legacy.cpuPercent, legacy.cores, legacy.memoryPercent, legacy.todayTokens], [45, 4, 50, 1200]);
  assert.deepEqual(normalizeCpuTrendSamples({ samples: [{ cpu_percent: 45 }] }), [0.45]);
  assert.deepEqual(normalizeCpuTrendSamples({ points: [{ cpu: { percent: 25 } }] }), [0.25]);
  const points = [{ t: 1800000000, cpu: 0 }, { t: 1800000240, cpu: 96 }];
  assert.deepEqual(normalizeCpuTrendSamples({ metrics: { machine_id: 'hot', points }, range: '24h', step: 240 }), [0, 0.96]);
});

test('B40 Overview aligns server timestamps by local half-hour, excludes missing samples and keeps gaps', async t => {
  // PersonaWire OverviewSummary.Computers: per-host mean first, then core weights, from local midnight.
  const midnight = new Date(2026, 11, 21, 0, 0, 0).getTime();
  t.mock.timers.enable({ apis: ['Date'], now: midnight + 75 * 60_000 });
  const point = (minute, cpu) => ({ t: midnight / 1000 + 60 * minute, cpu });
  const client = clientFor([hot, { ...noSample, machine_id: 'small', system: { cores: 2 } }], {
    hot: [point(-4, 100), point(0, 10), point(4, 30), { t: midnight / 1000 + 480, gap: true }, point(64, 80), point(80, 100)],
    small: [point(0, 70), point(32, undefined), point(36, 110)]
  });
  const overview = new OverviewModel();
  await overview.refresh(client, true);
  assert.equal(client.calls.filter(([, path]) => path.endsWith('/metrics?range=24h')).length, 2);
  assert.deepEqual(overview.computers.cpuTrend.map(v => v === null ? null : Math.round(v * 100)), [30, null, 80]);
});

// Exercise the view's real text decisions in isolation. No ArkUI renderer runs in Node.
async function tileMethod(page, name) {
  const source = readFileSync(new URL('../entry/src/main/ets/components/' + page + '.ets', import.meta.url), 'utf8');
  const start = source.indexOf('  private ' + name + '(');
  const body = source.slice(start, source.indexOf('\n  }', start) + 4);
  const deps = { ...await import('../entry/src/main/ets/core/ResourcesCore.ts'), tr: key => key };
  const view = stripTypeScriptTypes('class Tile {\n' + body + '\n}');
  return new Function(...Object.keys(deps), 'return ' + view)(...Object.values(deps)).prototype[name];
}

test('B40 both tiles distinguish online without telemetry from a measured idle computer', async () => {
  const statuses = [];
  for (const page of ['ResourcesPage', 'OverviewPage']) {
    const label = await tileMethod(page, 'fleetStatusText');
    for (const machine of [noSample, { ...hot, latest: { cpu: 0, mem_used: 0, mem_total: 100 } }]) {
      const fleetSummary = computeResourcesFleetSummary(parseMetricsMachines({ machines: [machine] }));
      statuses.push(label.call({ resources: { fleetSummary }, overview: { computers: { fleet: fleetSummary } } }));
    }
  }
  assert.deepEqual(statuses, ['unknown', 'overview_computers_all_normal', 'unknown', 'overview_computers_all_normal']);
});

test('B40 Overview labels the critical reading when only memory is critical', async () => {
  const metric = await tileMethod('OverviewPage', 'exceptionMetric');
  assert.equal(metric({ kind: 'critical', cpuPercent: 79, memoryPercent: 98 }), 'MEM 98%');
});

test('B40 Overview never lets an offline machine or previous-day samples populate today’s graph', async t => {
  const midnight = new Date(2026, 11, 21, 0, 0, 0).getTime();
  t.mock.timers.enable({ apis: ['Date'], now: midnight + 2 * 60_000 });
  const early = [{ t: midnight / 1000, cpu: 90 }];
  const overview = new OverviewModel();
  const offline = clientFor([{ ...hot, online: false }], { hot: early });
  await overview.refresh(offline, true);
  assert.deepEqual(offline.calls.filter(([, path]) => path.includes('/machines/')), []);
  assert.deepEqual(overview.computers.cpuTrend, []);
  const online = clientFor([hot], { hot: early });
  await overview.refresh(online, true);
  assert.deepEqual(overview.computers.cpuTrend, [0.9]);
  t.mock.timers.tick(86_400_000);
  await overview.refresh(online, true);
  assert.deepEqual(overview.computers.cpuTrend, []);
});
