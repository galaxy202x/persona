import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

function deferred() {
  let resolveFn;
  let rejectFn;
  const promise = new Promise((res, rej) => {
    resolveFn = res;
    rejectFn = rej;
  });
  return { promise, resolve: resolveFn, reject: rejectFn };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

registerHooks({
  resolve(name, context, next) {
    if (context.parentURL?.endsWith('.ets') && ['./ClientModel', '../platform/HubTransport'].includes(name)) {
      return { url: 'usage-lc:' + name, shortCircuit: true };
    }
    if (name.startsWith('.') && context.parentURL) {
      return resolveArkTSImport(name, context.parentURL);
    }
    return next(name, context);
  },
  load(url, context, next) {
    if (url.startsWith('usage-lc:')) {
      return {
        shortCircuit: true,
        format: 'module',
        source: 'export class ClientModel{};export class HttpFailure extends Error{constructor(status){super();this.status=status;}}'
      };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
    return { shortCircuit: true, format: 'module', source: stripTypeScriptTypes(cleaned) };
  }
});

const { MachineSubscriptionUsage } = await import('../entry/src/main/ets/models/MachineSubscriptionUsage.ets');
const { HttpFailure } = await import('usage-lc:../platform/HubTransport');

const NOW_ISO = '2026-12-28T12:00:00Z';
const FUTURE_ISO = '2026-12-29T12:00:00Z';

function sampleReply(id = 'acct-1', provider = 'codex') {
  return {
    accounts: [{
      id,
      name: 'Codex Pro',
      provider,
      sampled_at: NOW_ISO,
      windows: [{ label: '7d', used_percent: 40, window_minutes: 10080, resets_at: FUTURE_ISO }]
    }]
  };
}

function makeClient({
  id = 'hub-a',
  scope = `${id}/mgr-1`,
  gen = 1,
  connected = true,
  call,
  loadView,
  saveView
}) {
  let currentGen = gen;
  let currentScope = scope;
  let currentConnected = connected;
  const client = {
    profile: { id },
    get connected() { return currentConnected; },
    set connected(v) { currentConnected = v; },
    isAppInForeground: () => true,
    scope: () => currentScope,
    setScope: (s) => { currentScope = s; },
    connectionGeneration: () => currentGen,
    bumpGen: () => { currentGen++; return currentGen; },
    owns: (g, s) => g === currentGen && s === currentScope,
    repo: () => ({ call }),
    directoryOwners: () => [client],
    loadView: loadView || (async () => ''),
    saveView: saveView || (async () => {})
  };
  return client;
}

const flushMicrotasks = () => new Promise((resolve) => setImmediate(resolve));

test('transient 503 failure does not poison the 60s throttle cache for subsequent non-forced refresh', async () => {
  let calls = 0;
  let failNext = true;
  const client = makeClient({
    id: 'hub-retry',
    call: async () => {
      calls++;
      if (failNext) throw new HttpFailure(503);
      return sampleReply('recovered');
    }
  });

  const usage = new MachineSubscriptionUsage();
  await usage.refresh(client, false);
  assert.equal(calls, 1);
  assert.equal(usage.lastReadFailed, true);
  assert.equal(usage.accounts.length, 0);

  // Immediately recover: a non-forced refresh (e.g. periodic MachineDirectory tick) must retry instead of skipping for 60s.
  failNext = false;
  await usage.refresh(client, false);
  assert.equal(calls, 2, 'non-forced refresh must retry after a total read failure');
  assert.equal(usage.lastReadFailed, false);
  assert.equal(usage.accounts.length, 1);

  // Once healthy, non-forced refresh within 60s stays cached.
  await usage.refresh(client, false);
  assert.equal(calls, 2, 'healthy snapshot within 60s must remain cached');
});

test('reconnect mid-fetch invalidates source/lastFetch so non-forced refresh fetches on the new generation', async () => {
  let calls = 0;
  const firstDef = deferred();
  const client = makeClient({
    id: 'hub-reconn',
    call: async () => {
      calls++;
      if (calls === 1) return firstDef.promise;
      return sampleReply('gen-2');
    }
  });

  const usage = new MachineSubscriptionUsage();
  const p1 = usage.refresh(client, true);
  assert.equal(calls, 1);

  // Hub reconnects (same id/scope/connected=true, generation 1 -> 2) while fetch 1 is still in flight.
  client.bumpGen();

  // Case A: fetch 1 finishes after generation changed (dropped by !client.owns(epoch, base)).
  firstDef.resolve(sampleReply('stale-gen-1'));
  await p1;
  assert.equal(usage.accounts.length, 0);

  // Next non-forced refresh on generation 2 must NOT be throttled by the aborted generation-1 timestamp.
  await usage.refresh(client, false);
  assert.equal(calls, 2, 'non-forced refresh after reconnect must fetch fresh data');
  assert.equal(usage.accounts.length, 1);
  assert.equal(usage.accounts[0].id, JSON.stringify(['hub-reconn', 'gen-2']));
});

test('stale readFilter completion across client switches cannot flip filterReady early, and failed loadView retries instead of wiping preferences', async () => {
  const loadA1 = deferred();
  const loadB = deferred();
  const loadA2 = deferred();
  let aReads = 0;
  const savedWrites = [];

  const clientA = makeClient({
    id: 'hub-a',
    call: async () => sampleReply('a'),
    loadView: () => {
      aReads++;
      if (aReads === 1) return loadA1.promise;
      if (aReads === 2) return loadA2.promise;
      return Promise.resolve(JSON.stringify({ hidden: ['claude'] }));
    },
    saveView: async (_k, v) => { savedWrites.push(v); }
  });
  const clientB = makeClient({
    id: 'hub-b',
    call: async () => sampleReply('b'),
    loadView: () => loadB.promise,
    saveView: async () => {}
  });

  const usage = new MachineSubscriptionUsage();
  await usage.refresh(clientA, true); // triggers loadA1 (rev 1)
  await usage.refresh(clientB, true); // triggers loadB (rev 2)
  await usage.refresh(clientA, true); // triggers loadA2 (rev 3)
  assert.equal(usage.filterReady, false);

  // Stale loadA1 settles while loadA2 is still pending -> must NOT flip filterReady to true!
  loadA1.resolve(JSON.stringify({ hidden: ['stale'] }));
  await flushMicrotasks();
  assert.equal(usage.filterReady, false, 'stale readFilter completion must not mark filterReady true');

  // If loadA2 fails transiently, filterReady must stay false so setShown cannot overwrite saved preferences,
  // and a subsequent refresh must retry loadView.
  loadA2.reject(new Error('storage_busy'));
  await flushMicrotasks();
  assert.equal(usage.filterReady, false, 'failed loadView must not mark filterReady true');
  usage.setShown(clientA, 'codex', false);
  await flushMicrotasks();
  assert.equal(savedWrites.length, 0, 'setShown must not write partial filter after loadView failure');

  // Next refresh retries loadView and restores saved hidden providers.
  await usage.refresh(clientA, true);
  await flushMicrotasks();
  assert.equal(aReads, 3, 'refresh must retry loadView after transient storage error');
  assert.equal(usage.filterReady, true);
  assert.deepEqual(usage.hidden, ['claude']);
});

test('queued setShown write from superseded preference epoch does not overwrite disk or persisted state after switching back', async () => {
  const firstSave = deferred();
  const secondSave = deferred();
  let saveIdx = 0;
  const writes = [];
  let loadVal = JSON.stringify({ hidden: [] });

  const clientA = makeClient({
    id: 'hub-a',
    call: async () => sampleReply('a'),
    loadView: async () => loadVal,
    saveView: async (_k, body) => {
      writes.push(body);
      saveIdx++;
      if (saveIdx === 1) return firstSave.promise;
      if (saveIdx === 2) return secondSave.promise;
    }
  });
  const clientB = makeClient({
    id: 'hub-b',
    call: async () => sampleReply('b'),
    loadView: async () => JSON.stringify({ hidden: ['b-only'] }),
    saveView: async () => {}
  });

  const usage = new MachineSubscriptionUsage();
  await usage.refresh(clientA, true);
  await flushMicrotasks();
  assert.equal(usage.filterReady, true);

  // Start write #1 on clientA epoch 1 so it is actively in-flight in saveView, then queue write #2 behind it.
  usage.setShown(clientA, 'codex', false);
  await Promise.resolve();
  assert.equal(writes.length, 1, 'write #1 should have entered saveView');
  usage.setShown(clientA, 'claude', false);

  // Switch away to clientB, then back to clientA (new epoch 3 loads fresh state ['gemini']).
  await usage.refresh(clientB, true);
  await flushMicrotasks();
  loadVal = JSON.stringify({ hidden: ['gemini'] });
  await usage.refresh(clientA, true);
  await flushMicrotasks();
  assert.deepEqual(usage.hidden, ['gemini']);

  // Now release the old in-flight write #1 from epoch 1.
  // Queued write #2 from epoch 1 must be skipped (not written to disk!), and write #1 must NOT clobber persisted ['gemini'].
  firstSave.resolve();
  secondSave.resolve();
  await flushMicrotasks();

  assert.equal(writes.length, 1, 'queued stale write from superseded epoch must not call saveView');

  // Verify persisted was not clobbered by stale write #1: a failing save on epoch 3 rolls back to ['gemini'], not ['codex'].
  clientA.saveView = async () => { throw new Error('disk_full'); };
  usage.setShown(clientA, 'xai', false);
  await flushMicrotasks();
  assert.deepEqual(usage.hidden, ['gemini'], 'rollback must restore epoch-3 persisted state, not epoch-1 stale write');
});

test('deterministic 50-seed interleaving: reconnects, 503s, and preference switches converge cleanly without stale cache lockouts', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rand = makeRng(seed);
    const pendingCalls = [];
    const pendingLoads = [];
    const pendingSaves = [];
    let draining = false;
    let savedFilter = JSON.stringify({ hidden: ['claude'] });

    const makeSeedClient = (id) => makeClient({
      id,
      call: () => {
        if (draining) return Promise.resolve(sampleReply(`${id}-final`));
        const d = deferred();
        pendingCalls.push({ id, d });
        return d.promise;
      },
      loadView: () => {
        if (draining) return Promise.resolve(savedFilter);
        const d = deferred();
        pendingLoads.push({ id, d });
        return d.promise;
      },
      saveView: (_k, body) => {
        if (draining) {
          savedFilter = body;
          return Promise.resolve();
        }
        const d = deferred();
        pendingSaves.push({ id, body, d });
        return d.promise;
      }
    });

    const clientA = makeSeedClient('hub-a');
    const clientB = makeSeedClient('hub-b');
    let active = clientA;
    const usage = new MachineSubscriptionUsage();
    const ops = [];

    for (let step = 0; step < 30; step++) {
      const r = rand();
      if (r < 0.22) {
        ops.push(usage.refresh(active, rand() < 0.3));
      } else if (r < 0.34) {
        active.bumpGen();
      } else if (r < 0.44) {
        active = active === clientA ? clientB : clientA;
      } else if (r < 0.54) {
        usage.setShown(active, rand() < 0.5 ? 'codex' : 'claude', rand() < 0.5);
      } else if (r < 0.62) {
        usage.cancel();
      } else if (r < 0.76 && pendingCalls.length > 0) {
        const idx = Math.floor(rand() * pendingCalls.length);
        const [req] = pendingCalls.splice(idx, 1);
        if (rand() < 0.35) req.d.reject(new HttpFailure(503));
        else req.d.resolve(sampleReply(`${req.id}-ok`));
        await Promise.resolve();
      } else if (r < 0.88 && pendingLoads.length > 0) {
        const idx = Math.floor(rand() * pendingLoads.length);
        const [req] = pendingLoads.splice(idx, 1);
        if (rand() < 0.25) req.d.reject(new Error('io_err'));
        else req.d.resolve(savedFilter);
        await Promise.resolve();
      } else if (pendingSaves.length > 0) {
        const idx = Math.floor(rand() * pendingSaves.length);
        const [req] = pendingSaves.splice(idx, 1);
        if (rand() < 0.3) req.d.reject(new Error('save_err'));
        else {
          savedFilter = req.body;
          req.d.resolve();
        }
        await Promise.resolve();
      }
    }

    draining = true;
    while (pendingCalls.length > 0) pendingCalls.shift().d.reject(new HttpFailure(503));
    while (pendingLoads.length > 0) pendingLoads.shift().d.resolve(savedFilter);
    while (pendingSaves.length > 0) {
      const req = pendingSaves.shift();
      savedFilter = req.body;
      req.d.resolve();
    }
    await Promise.allSettled(ops);
    await flushMicrotasks();

    // After any chaos + 503/reconnect drain, a non-forced refresh MUST succeed and converge to live data + ready filter!
    active.bumpGen();
    await usage.refresh(active, false);
    await flushMicrotasks();
    assert.equal(usage.lastReadFailed, false, `seed ${seed}: recovery refresh must succeed`);
    assert.equal(usage.accounts.length, 1, `seed ${seed}: recovery refresh must load live account`);
    assert.equal(usage.accounts[0].id, JSON.stringify([active.profile.id, `${active.profile.id}-final`]));
    assert.equal(usage.filterReady, true, `seed ${seed}: filterReady must converge true`);
  }
});
