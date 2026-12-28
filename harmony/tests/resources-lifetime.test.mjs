import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

// Exercise the actual refresh, quota source and fleet projection with deferred GETs and no native runtime.
registerHooks({
  resolve(name, context, next) {
    if (context.parentURL?.endsWith('.ets') && ['./ClientModel', '../platform/HubTransport'].includes(name)) {
      return { url: 'resources-fixture:' + name, shortCircuit: true };
    }
    if (name.startsWith('.') && context.parentURL) return resolveArkTSImport(name, context.parentURL);
    return next(name, context);
  },
  load(url, context, next) {
    if (url.startsWith('resources-fixture:')) return { shortCircuit: true, format: 'module',
      source: 'export class ClientModel {} export class HttpFailure extends Error {}' };
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
    return { shortCircuit: true, format: 'module', source: stripTypeScriptTypes(source, { mode: 'transform' }) };
  }
});
const { ResourcesModel } = await import('../entry/src/main/ets/models/ResourcesModel.ets');
const fleet = await import('../entry/src/main/ets/core/ResourcesCore.ts');
const { TokenFormat } = await import('../entry/src/main/ets/core/TokenUsage.ts');

// Run the page's real lifecycle and text methods, excluding ArkUI builders.
const source = readFileSync(new URL('../entry/src/main/ets/components/ResourcesPage.ets', import.meta.url), 'utf8');
const methods = ['aboutToAppear', 'aboutToDisappear', 'onScopeOrConnectionChanged', 'syncSubscriptionsAndRefresh',
  'fleetStatusText', 'todayTokensText'].map(name => {
  const start = source.indexOf(name + '():');
  assert.ok(start >= 0, name);
  return source.slice(start, source.indexOf('\n  }', start) + 4);
});
const api = { ...fleet, TokenFormat, tr: key => key };
const Page = new Function(...Object.keys(api), 'return ' + stripTypeScriptTypes('class Page {\n' + methods.join('\n') + '\n}'))(...Object.values(api));

function snapshot(id, cpu = 15) {
  return { machines: [{ machine_id: id, online: true, latest: { cpu, mem_used: 2, mem_total: 4 },
    usage: { today: { in: 20, out: 10, cache_read: 3, cache_write: 2 } } }] };
}

function owner(id, read = () => snapshot(id)) {
  const state = {
    profile: { id }, demo: false, connected: true, generation: 1, reads: 0,
    directoryReady: false, directoryMachines: [], machines: [], directoryOwners: () => [state],
    isAppInForeground: () => true, loadView: async () => '', scope: () => id, connectionGeneration: () => state.generation,
    owns: (generation, scope) => generation === state.generation && scope === id,
    hours: () => ({}), read,
    repo: () => ({ call: async path => {
      if (path === '/api/v1/metrics') return state.read(++state.reads);
      if (path === '/api/v1/usage/hours?days=1') return state.hours();
      if (path === '/api/v1/usage/windows') return { accounts: [] };
      throw new Error('Unexpected path ' + path);
    } })
  };
  return state;
}

function pageFor(client) {
  return Object.assign(new Page(), { resources: new ResourcesModel(), model: client, initialSection: 'computers', active: true });
}

test('R24 stale completion releases its own busy ticket and a normal return refreshes', async () => {
  const first = Promise.withResolvers();
  const client = owner('one', n => n === 1 ? first.promise : snapshot('fresh'));
  const model = new ResourcesModel();
  const old = model.refresh(client);
  assert.equal(client.reads, 1);
  client.generation++;
  first.resolve(snapshot('stale'));
  await old;
  const afterOld = [model.loading, model.fleetMachines.length];
  await model.refresh(client);
  assert.deepEqual([afterOld, client.reads, model.loading, model.fleetMachines[0]?.id, model.todaySummary.todayTokens],
    [[false, 0], 2, false, 'fresh', 35]);
});

test('R24 a new generation starts while the old read is pending without duplicate in-generation work', async () => {
  const first = Promise.withResolvers(), second = Promise.withResolvers();
  const client = owner('one', n => n === 1 ? first.promise : second.promise);
  const model = new ResourcesModel();
  const old = model.refresh(client);
  client.generation++;
  const fresh = model.refresh(client);
  const duplicate = model.refresh(client);
  first.resolve(snapshot('stale'));
  await old;
  assert.deepEqual([client.reads, model.loading, model.fleetMachines.length], [2, true, 0]);
  second.resolve(snapshot('fresh'));
  await Promise.all([fresh, duplicate]);
  assert.deepEqual([model.loading, model.fleetMachines[0]?.id], [false, 'fresh']);
});

test('R24 replacing the client with the same scope and generation cannot publish the first client', async () => {
  const first = Promise.withResolvers();
  const oldClient = owner('scope', () => first.promise);
  const newClient = owner('scope', () => snapshot('replacement'));
  const model = new ResourcesModel();
  const old = model.refresh(oldClient);
  await model.refresh(newClient);
  first.resolve(snapshot('old'));
  await old;
  assert.deepEqual([newClient.reads, model.loading, model.fleetMachines[0]?.id], [1, false, 'replacement']);
});

test('R24 hidden Resources releases its visit, reopens the same tab and ignores late replies', async () => {
  const first = Promise.withResolvers(), second = Promise.withResolvers();
  const client = owner('one', n => n === 1 ? first.promise : second.promise);
  const page = pageFor(client), tasks = [];
  const refresh = page.resources.refresh.bind(page.resources);
  page.resources.refresh = (...args) => { const job = refresh(...args); tasks.push(job); return job; };
  page.aboutToAppear();
  page.active = false;
  page.onScopeOrConnectionChanged();
  const hidden = page.resources.loading;
  page.active = true;
  page.onScopeOrConnectionChanged();
  first.resolve(snapshot('first'));
  await tasks[0];
  const reopened = [client.reads, page.resources.loading, page.resources.fleetMachines.length];
  page.aboutToDisappear();
  second.resolve(snapshot('second'));
  await Promise.all(tasks);
  assert.deepEqual([hidden, reopened, page.resources.loading, page.resources.section, page.resources.fleetMachines.length],
    [false, [2, true, 0], false, 'computers', 0]);
});

test('R24 a failed peer does not turn a partial fleet or its token subtotal into a complete reading', async () => {
  const local = owner('local'), peer = owner('peer', () => { throw new Error('disconnected'); });
  local.directoryOwners = () => [local, peer];
  local.directoryReady = true;
  local.directoryMachines = ['local', 'peer'].map(id => ({ id, title: id, state: 'online', data: () => ({ online: true }) }));
  const page = pageFor(local);
  await page.resources.refresh(local);
  assert.deepEqual([page.resources.fleetSummary.cpuPercent, page.fleetStatusText(), page.todayTokensText()], [15, 'unknown', 'unknown']);
  peer.read = () => snapshot('peer');
  await page.resources.refresh(local);
  assert.deepEqual([page.resources.fleetSummary.totalCount, page.fleetStatusText(), page.todayTokensText()],
    [2, 'overview_computers_all_normal', '70']);
});

test('R24 failed or malformed empty fleet reads differ from a confirmed empty directory', async () => {
  const client = owner('local');
  const page = pageFor(client);
  const statuses = [];
  for (const read of [() => ({ machines: [] }), () => { throw new Error('offline'); }, () => ({}),
    () => ({ machines: [{}] }), () => snapshot('local')]) {
    client.read = read;
    await page.resources.refresh(client);
    statuses.push(page.fleetStatusText());
  }
  assert.deepEqual(statuses, ['overview_computers_none', 'unknown', 'unknown', 'unknown', 'overview_computers_all_normal']);
  const status = rows => fleet.resourcesFleetStatus(fleet.computeResourcesFleetSummary(rows), key => key);
  assert.equal(status([]), 'overview_computers_none');
  assert.equal(status(fleet.parseMetricsMachines(snapshot('healthy'))), 'overview_computers_all_normal');
});

test('R24 available critical readings remain visible when a second owner disconnects', async () => {
  const local = owner('local', () => snapshot('hot', 97)), remote = owner('peer');
  remote.connected = false;
  local.directoryOwners = () => [local, remote];
  const page = pageFor(local);
  await page.resources.refresh(local);
  assert.deepEqual([page.resources.fleetSummary.incomplete, page.fleetStatusText(), remote.reads],
    [true, 'overview_computers_crit_count', 0]);
});

test('R24 a peer that changed generation while hours were loading cannot contribute its prior metrics', async () => {
  const local = owner('local'), peer = owner('peer', () => snapshot('old', 99));
  const hours = Promise.withResolvers();
  local.hours = () => hours.promise;
  local.directoryOwners = () => [local, peer];
  const page = pageFor(local);
  const pending = page.resources.refresh(local);
  await new Promise(resolve => setImmediate(resolve));
  peer.generation++;
  hours.resolve({ usage: { pace: { today: 411 } } });
  await pending;
  assert.deepEqual([page.resources.fleetMachines.map(m => m.id), page.fleetStatusText(), page.todayTokensText()],
    [['local'], 'unknown', '411']);
});

test('R24 expired quota clears immediately upon resume after suspend even when follow-up refresh fails', async t => {
  const baseNow = Date.parse('2026-12-01T12:00:00Z');
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: baseNow });
  const staleAt = new Date(baseNow + 2000).toISOString();
  const resetsAt = new Date(baseNow + 3600_000).toISOString();
  let failWindows = false;
  const client = owner('one');
  client.repo = () => ({
    call: async path => {
      if (path === '/api/v1/metrics') return snapshot('one');
      if (path === '/api/v1/usage/hours?days=1') return {};
      if (path === '/api/v1/usage/windows') {
        if (failWindows) throw new Error('offline');
        return {
          accounts: [{
            id: 'acc-exp',
            name: 'Claude',
            provider: 'anthropic',
            hide_stale_windows: true,
            stale: false,
            sampled_at: new Date(baseNow - 1000).toISOString(),
            stale_at: staleAt,
            windows: [{ label: '5h', window_minutes: 300, used_percent: 82, resets_at: resetsAt }]
          }]
        };
      }
      throw new Error('Unexpected path ' + path);
    }
  });
  const page = pageFor(client);
  page.aboutToAppear();
  await page.resources.refresh(client, true);
  assert.equal(page.resources.tightestQuota?.accountId, 'acc-exp');

  // Hide page -> suspend() -> quota deadline passes while suspended -> follow-up windows read fails.
  page.active = false;
  page.onScopeOrConnectionChanged();
  failWindows = true;
  t.mock.timers.tick(5000);
  assert.equal(page.resources.tightestQuota?.accountId, 'acc-exp', 'timer must pause while suspended');

  // Resume page -> quotaExpiry.setActive(true) must immediately retire the expired quota without waiting for network!
  page.active = true;
  page.onScopeOrConnectionChanged();
  assert.equal(page.resources.tightestQuota, null, 'expired quota must clear immediately on resume after suspend');
});
