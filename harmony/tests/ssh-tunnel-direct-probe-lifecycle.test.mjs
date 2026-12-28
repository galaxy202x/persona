import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { randomUUID } from 'node:crypto';
import { testFixture } from './support/test-resources.mjs';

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

const tag = {
  ALIAS: 1, SECRET: 2, DATA_LABEL_CRITICAL_1: 3, DATA_LABEL_CRITICAL_2: 4,
  RETURN_TYPE: 5, ACCESSIBILITY: 6, AUTH_TYPE: 7, SYNC_TYPE: 8,
  DATA_LABEL_CRITICAL_3: 9, RETURN_LIMIT: 10, CONFLICT_RESOLUTION: 11
};
const rows = new Map();
const active = new Set();
let failRemove = false;
let addGate = undefined;
const alias = (map) => Buffer.from(map.get(tag.ALIAS) || []).toString();
const copy = (map) => new Map([...map].map(([k, v]) => [k, v instanceof Uint8Array ? new Uint8Array(v) : v]));
const matches = (row, query) => [...query].every(([k, v]) =>
  k === tag.RETURN_TYPE || k === tag.RETURN_LIMIT ||
  (v instanceof Uint8Array && row.get(k) instanceof Uint8Array && Buffer.from(v).equals(Buffer.from(row.get(k))))
);

globalThis.__sshDirectFixture = {
  util: {
    Base64Helper: class { encodeToStringSync(bytes) { return Buffer.from(bytes).toString('base64'); } },
    generateRandomUUID: randomUUID,
    TextEncoder: class { encodeInto(value) { return new TextEncoder().encode(value); } }
  },
  url: { URL: { parseURL: (value) => new URL(value) } },
  netConnection: { async getAddressesByName() { return [{ address: '192.0.2.10' }]; } },
  asset: {
    Tag: tag,
    ConflictResolution: { THROW_ERROR: 1 },
    Accessibility: { DEVICE_UNLOCKED: 2 },
    AuthType: { NONE: 0 },
    SyncType: { NEVER: 0 },
    ReturnType: { ALL: 0, ATTRIBUTES: 1 },
    async add(map) {
      if (addGate) await addGate.promise;
      rows.set(alias(map), copy(map));
    },
    async query(query) {
      return [...rows.values()]
        .filter((row) => matches(row, query))
        .slice(0, query.get(tag.RETURN_LIMIT) || Infinity)
        .map((row) => {
          const r = copy(row);
          if (query.get(tag.RETURN_TYPE) === 1) r.delete(tag.SECRET);
          return r;
        });
    },
    async remove(query) {
      if (failRemove) throw new Error('keystore_busy');
      for (const [k, row] of rows) if (matches(row, query)) rows.delete(k);
    }
  },
  bridge: {
    async open(request) {
      active.add(request.id);
      return { id: request.id, host: '127.0.0.1', port: 34567, username: 'persona', password: 'ephemeral' };
    },
    async close(id) { active.delete(id); },
    isOpen(id) { return active.has(id); }
  }
};

registerHooks({
  resolve(specifier, context, next) {
    const stubs = {
      '@kit.CryptoArchitectureKit': 'crypto',
      '@kit.ArkTS': 'arkts',
      '@kit.AbilityKit': 'ability',
      '@kit.NetworkKit': 'network',
      '@kit.AssetStoreKit': 'asset',
      '@kit.PerformanceAnalysisKit': 'log',
      'libpersona_ssh.so': 'bridge'
    };
    if (stubs[specifier]) return { url: 'persona-ssh-direct:' + stubs[specifier], shortCircuit: true };
    if (specifier === './ClientModel' && context.parentURL?.endsWith('/SshTunnel.ets')) {
      return { url: 'persona-ssh-direct:client', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      for (const ext of ['.ets', '.ts']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    const source = {
      'persona-ssh-direct:crypto': 'export const cryptoFramework = {};',
      'persona-ssh-direct:arkts': 'export const util = globalThis.__sshDirectFixture.util; export const url = globalThis.__sshDirectFixture.url;',
      'persona-ssh-direct:ability': 'export const common = {};',
      'persona-ssh-direct:network': 'export const connection = globalThis.__sshDirectFixture.netConnection;',
      'persona-ssh-direct:asset': 'export const asset = globalThis.__sshDirectFixture.asset;',
      'persona-ssh-direct:log': 'export const hilog = { error() {} };',
      'persona-ssh-direct:bridge': 'export default globalThis.__sshDirectFixture.bridge;',
      'persona-ssh-direct:client': 'export class ClientModel {}'
    }[url];
    if (source) return { format: 'module', source, shortCircuit: true };
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const code = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(code, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { SshTunnel, SshConfiguration } = await import('../entry/src/main/ets/models/SshTunnel.ets');
const createTunnel = testFixture(SshTunnel, (tunnel) => tunnel.stop());

const KEY = '-----BEGIN OPENSSH PRIVATE KEY-----\nfixture-key\n-----END OPENSSH PRIVATE KEY-----\n';
const PIN = 'SHA256:' + Buffer.alloc(32, 1).toString('base64').replace(/=+$/, '');

function resetState() {
  rows.clear();
  active.clear();
  failRemove = false;
  addGate = undefined;
}

function makeOwner() {
  return {
    profile: { id: randomUUID(), baseUrl: 'https://hub.test:8443/', pin: 'pinned-spki' },
    demo: false,
    generation: 1,
    epoch: 0,
    pairingEpoch: 0,
    saved: '',
    retirements: [],
    pairingRevision() { return this.pairingEpoch; },
    retireHubConnections(id) { this.retirements.push(id); },
    scope() { return this.profile.id + ':manager'; },
    connectionGeneration() { return this.generation; },
    owns(g, s) { return g === this.generation && s === this.scope(); },
    viewRevision() { return this.epoch; },
    async loadView() { return this.saved; },
    async saveView(_k, value) { this.saved = value; }
  };
}

function fallbackConfig() {
  const cfg = new SshConfiguration();
  cfg.enabled = true;
  cfg.sshHost = 'ssh.test';
  cfg.username = 'user';
  cfg.hostKey = PIN;
  cfg.routePolicy = 'fallback';
  cfg.forwardHost = '127.0.0.1';
  cfg.forwardPort = 18660;
  return cfg;
}

async function setupFallbackTunnel() {
  const client = makeOwner();
  const tunnel = createTunnel();
  tunnel.initialize({});
  await tunnel.bind(client);
  await tunnel.save(fallbackConfig(), KEY, '', true);
  return { client, tunnel };
}

test('watchDirect re-registration on an active lease fires the latest callbacks and keeps polling alive', async (t) => {
  resetState();
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { tunnel } = await setupFallbackTunnel();
  const lease = await tunnel.acquire();
  assert.ok(lease?.isCurrent());

  let check1Calls = 0;
  let check2Calls = 0;
  let restore2Calls = 0;

  // Initial registration arms the 120s timer.
  tunnel.watchDirect(
    async () => { check1Calls++; throw new Error('direct_down'); },
    () => false
  );

  // Controller re-registers fresh callbacks on the SAME active lease before 120s elapses.
  tunnel.watchDirect(
    async () => {
      check2Calls++;
      if (check2Calls === 1) throw new Error('still_down');
      return 'https://hub.test:8443/';
    },
    () => { restore2Calls++; return true; }
  );

  // First 120s tick must invoke check2 (NOT stale check1) and reschedule another 120s poll.
  t.mock.timers.tick(120000);
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(check1Calls, 0, 'stale check1 must not run after watchDirect re-registration');
  assert.equal(check2Calls, 1, 'timer must run the latest registered check2 callback');

  // Second 120s tick must still fire (polling must not have died after first failure).
  t.mock.timers.tick(120000);
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(check2Calls, 2, 'fallback polling must stay alive after first check2 failure');
  assert.equal(restore2Calls, 1, 'latest restore2 must be called once direct route recovers');
});

test('late probe completion from stopped lease 1 must not clobber lease 2 directProbing guard', async (t) => {
  resetState();
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { tunnel } = await setupFallbackTunnel();

  // Lease 1 starts a slow direct probe.
  const lease1 = await tunnel.acquire();
  assert.ok(lease1?.isCurrent());
  const probe1Gate = deferred();
  tunnel.watchDirect(() => probe1Gate.promise, () => false);
  const probe1P = tunnel.probeDirectNow();

  // Lease 1 stops and Lease 2 opens and starts its own direct probe.
  tunnel.stop();
  const lease2 = await tunnel.acquire();
  assert.ok(lease2?.isCurrent());
  const probe2Gate = deferred();
  let lease2Checks = 0;
  tunnel.watchDirect(() => {
    lease2Checks++;
    return probe2Gate.promise;
  }, () => true);
  const probe2P = tunnel.probeDirectNow();
  assert.equal(lease2Checks, 1);

  // Lease 1's old probe finishes while Lease 2's probe is STILL in flight.
  probe1Gate.reject(new Error('old_lease_aborted'));
  await probe1P;

  // A second concurrent probeDirectNow() on Lease 2 must be blocked because Lease 2's probe is still running!
  const dupP = tunnel.probeDirectNow();
  await Promise.resolve();
  assert.equal(lease2Checks, 1, 'lease 1 finally must not clobber lease 2 directProbing guard');

  probe2Gate.resolve('https://hub.test:8443/');
  assert.equal(await probe2P, true);
  assert.equal(await dupP, false, 'concurrent probeDirectNow must remain serialized while lease 2 probe is in flight');
});

test('watchDirect re-registration during an in-flight probe reschedules polling with the new callbacks', async (t) => {
  resetState();
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { tunnel } = await setupFallbackTunnel();
  await tunnel.acquire();

  const probe1Gate = deferred();
  tunnel.watchDirect(() => probe1Gate.promise, () => false);
  const probe1P = tunnel.probeDirectNow();

  // While probe 1 is in flight, controller registers check2/restore2 on the same lease.
  let check2Calls = 0;
  let restore2Calls = 0;
  tunnel.watchDirect(
    async () => { check2Calls++; return 'https://hub.test:8443/'; },
    () => { restore2Calls++; return true; }
  );

  // Probe 1 fails; polling must reschedule with check2/restore2 rather than stopping permanently.
  probe1Gate.reject(new Error('direct_down'));
  await probe1P;

  t.mock.timers.tick(120000);
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(check2Calls, 1, 'watchDirect registered during an in-flight probe must still schedule next 120s poll');
  assert.equal(restore2Calls, 1);
});

test('save() succeeds cleanly when post-commit removal of the superseded key fails, and leave-sheet cancel stays idle', async () => {
  resetState();
  const { client, tunnel } = await setupFallbackTunnel();
  const oldRef = tunnel.configuration.keyRef;
  assert.ok(oldRef);

  // Replacing key when removing superseded oldRef throws must NOT fail the already-committed save.
  failRemove = true;
  await assert.doesNotReject(
    () => tunnel.save(fallbackConfig(), KEY + 'rotated', '', true),
    'post-commit cleanup of superseded key must not fail a committed save'
  );
  assert.equal(tunnel.phase, 'idle');
  assert.equal(tunnel.error, '');
  assert.notEqual(tunnel.configuration.keyRef, oldRef);
  assert.equal(JSON.parse(client.saved).keyRef, tunnel.configuration.keyRef);

  // Leaving settings sheet (admit() -> false) during vault.put must not poison tunnel.phase to failed.
  failRemove = false;
  addGate = deferred();
  let admitted = true;
  const saveP = tunnel.save(fallbackConfig(), KEY + 'cancelled', '', true, () => admitted);
  await Promise.resolve();
  admitted = false;
  addGate.resolve();
  addGate = undefined;
  await assert.rejects(saveP, /ssh_cancelled/);
  assert.equal(tunnel.phase, 'idle', 'caller-side admit cancellation must leave tunnel.phase idle instead of failed');
  assert.equal(tunnel.error, '');
});

test('deterministic 50-seed interleaving: watchDirect re-registrations, probeDirectNow, timers, and stop/reacquire preserve single-flight probe invariants', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  for (let seed = 1; seed <= 50; seed++) {
    resetState();
    const rand = makeRng(seed);
    const { tunnel } = await setupFallbackTunnel();

    let leaseEpoch = 0;
    let activeProbesOnCurrentLease = 0;
    let maxConcurrentOnCurrentLease = 0;
    let currentLease = await tunnel.acquire();
    leaseEpoch++;

    const pending = [];
    let latestRegId = 0;
    let latestCheckRanAfterRestore = 0;
    let restoredOnCurrentLease = false;

    const registerWatcher = () => {
      const regId = ++latestRegId;
      const myLeaseEpoch = leaseEpoch;
      const check = () => {
        if (myLeaseEpoch === leaseEpoch) {
          activeProbesOnCurrentLease++;
          maxConcurrentOnCurrentLease = Math.max(maxConcurrentOnCurrentLease, activeProbesOnCurrentLease);
        }
        const d = deferred();
        pending.push({ regId, myLeaseEpoch, d });
        return d.promise.finally(() => {
          if (myLeaseEpoch === leaseEpoch) activeProbesOnCurrentLease--;
        });
      };
      const restore = () => {
        if (myLeaseEpoch !== leaseEpoch) return false;
        restoredOnCurrentLease = true;
        return true;
      };
      tunnel.watchDirect(check, restore);
    };

    registerWatcher();
    const ops = [];

    for (let step = 0; step < 30; step++) {
      const r = rand();
      if (r < 0.25) {
        registerWatcher();
      } else if (r < 0.45) {
        ops.push(tunnel.probeDirectNow());
      } else if (r < 0.6) {
        t.mock.timers.tick(120000);
        await Promise.resolve();
      } else if (r < 0.72) {
        tunnel.stop();
        leaseEpoch++;
        activeProbesOnCurrentLease = 0;
        restoredOnCurrentLease = false;
        currentLease = await tunnel.acquire();
        registerWatcher();
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const [item] = pending.splice(idx, 1);
        if (rand() < 0.7) item.d.reject(new Error('direct_down'));
        else item.d.resolve('https://hub.test:8443/');
        await Promise.resolve();
        await Promise.resolve();
      }
    }

    // Drain all pending probes as failures.
    while (pending.length > 0) {
      pending.shift().d.reject(new Error('drain'));
      await Promise.resolve();
      await Promise.resolve();
    }
    await Promise.allSettled(ops);

    assert.ok(
      maxConcurrentOnCurrentLease <= 1,
      `seed ${seed}: directProbing must serialize probes on the active lease (max=${maxConcurrentOnCurrentLease})`
    );

    // If current lease wasn't restored yet, advancing 120s must still trigger the latest watcher!
    if (currentLease.isCurrent() && !restoredOnCurrentLease) {
      let finalChecks = 0;
      let finalRestores = 0;
      tunnel.watchDirect(
        async () => { finalChecks++; return 'https://hub.test:8443/'; },
        () => { finalRestores++; return true; }
      );
      t.mock.timers.tick(120000);
      await Promise.resolve();
      await Promise.resolve();
      assert.equal(finalChecks, 1, `seed ${seed}: active fallback lease must still poll on 120s tick`);
      assert.equal(finalRestores, 1, `seed ${seed}: final recovery must invoke latest restore`);
    }
    tunnel.stop();
  }
});
