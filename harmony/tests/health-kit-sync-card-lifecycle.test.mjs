import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { stripTypeScriptTypes } from 'node:module';

const repoRoot = path.resolve(import.meta.dirname, '..', '..');
const cardPath = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets', 'components', 'health', 'HealthKitSyncCard.ets');
const cardSrc = fs.readFileSync(cardPath, 'utf8');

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

function compileCard(nativeHealthSync) {
  const start = cardSrc.indexOf('  @Local private environment:');
  const end = cardSrc.indexOf('  build() {');
  assert.ok(start > 0 && end > start, 'Failed to locate HealthKitSyncCard class body');
  const body = cardSrc
    .slice(start, end)
    .replace(/@Local\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const classTs = `
type HealthKitSyncState = 'unavailable' | 'not_authorized' | 'ready' | 'syncing' | 'synced' | 'error';
interface HealthKitDailySummary { steps: number; calories: number; }
interface HealthKitSyncResult { state: HealthKitSyncState; summary?: HealthKitDailySummary; }
class HealthKitSyncCard {
  model: any;
  waterMl: number = 0;
  proteinGrams: number = 0;
  embedded: boolean = false;
  getUIContext(): any { return { getHostContext: () => ({ id: 'host-ctx' }) }; }
${body}
}`;
  const js = stripTypeScriptTypes(classTs, { mode: 'transform' });
  const haptics = [];
  const scope = {
    nativeEnvironment: { isCompactSlab: false, dark: false, fontScale: 1 },
    nativeHealthSync,
    Haptics: {
      tap() { haptics.push('tap'); },
      selection() { haptics.push('selection'); },
      success() { haptics.push('success'); },
      error() { haptics.push('error'); }
    }
  };
  const HealthKitSyncCard = new Function(...Object.keys(scope), `${js}\nreturn HealthKitSyncCard;`)(...Object.values(scope));
  return { HealthKitSyncCard, haptics };
}

function makeModel(scopeId = 'hub-a:mgr-1', opts = {}) {
  return {
    connected: opts.connected !== false,
    demo: opts.demo === true,
    profile: { id: opts.demo ? 'demo' : scopeId.split(':')[0], manager: scopeId.split(':')[1] || 'mgr-1' },
    scope() { return scopeId; }
  };
}

test('connectionChanged during active toggle/sync does not deadlock healthSyncBusy or abort local sync', async () => {
  const authGate = deferred();
  const syncGate = deferred();
  const optIns = [];
  let statusCalls = 0;
  const nativeHealthSync = {
    async isOptedIn() { return false; },
    async checkStatus() { statusCalls++; return 'not_authorized'; },
    async setOptIn(_host, scope, enabled) { optIns.push({ scope, enabled }); },
    async requestAuthorization() { return await authGate.promise; },
    async syncDailySummary() { return await syncGate.promise; }
  };

  const { HealthKitSyncCard } = compileCard(nativeHealthSync);
  const card = new HealthKitSyncCard();
  card.model = makeModel('hub-a:mgr-1');
  card.aboutToAppear();
  await flush();
  await flush();

  const toggleRun = card.toggleHealthKitSync(true);
  await flush();
  assert.equal(card.healthSyncBusy, true);
  assert.equal(card.healthSyncEnabled, true);

  // Hub WebSocket briefly disconnects and reconnects while Huawei Health authorization sheet is open.
  const statusBefore = statusCalls;
  card.model.connected = false;
  card.connectionChanged();
  card.model.connected = true;
  card.connectionChanged();
  await flush();

  assert.equal(statusCalls, statusBefore, 'Hub connection bounce must not disrupt active local HealthKit operation');
  assert.equal(card.healthSyncBusy, true);

  authGate.resolve('ready');
  await flush();
  assert.equal(card.healthSyncState, 'syncing');

  syncGate.resolve({ state: 'synced', summary: { steps: 4200, calories: 210 } });
  await toggleRun;

  assert.equal(card.healthSyncBusy, false, 'healthSyncBusy must clear after toggle+sync finishes');
  assert.equal(card.healthSyncState, 'synced');
  assert.deepEqual(card.healthSyncSummary, { steps: 4200, calories: 210 });
  assert.deepEqual(optIns, [{ scope: 'hub-a:mgr-1', enabled: true }]);
});

test('throwing syncDailySummary or setOptIn recovers from syncing/optimistic toggle instead of deadlocking', async () => {
  let shouldThrowOptIn = true;
  let shouldThrowSync = true;
  const nativeHealthSync = {
    async isOptedIn() { return true; },
    async checkStatus() { return 'ready'; },
    async setOptIn() {
      if (shouldThrowOptIn) throw new Error('pref_write_failed');
    },
    async requestAuthorization() { return 'ready'; },
    async syncDailySummary() {
      if (shouldThrowSync) throw new Error('health_kit_ipc_failed');
      return { state: 'synced', summary: { steps: 900, calories: 45 } };
    }
  };

  const { HealthKitSyncCard } = compileCard(nativeHealthSync);
  const card = new HealthKitSyncCard();
  card.model = makeModel('hub-a:mgr-1');
  card.aboutToAppear();
  await flush();
  await flush();
  assert.equal(card.healthSyncEnabled, true);
  assert.equal(card.healthSyncState, 'ready');

  // 1. Failing setOptIn rolls back optimistic healthSyncEnabled and clears healthSyncBusy.
  await card.toggleHealthKitSync(false);
  assert.equal(card.healthSyncBusy, false);
  assert.equal(card.healthSyncEnabled, true, 'failed setOptIn must roll back optimistic toggle state');
  assert.equal(card.healthSyncState, 'error');

  // 2. Failing syncDailySummary transitions healthSyncState out of 'syncing' to 'error' so Sync Now stays retryable.
  await card.triggerHealthKitSyncNow();
  assert.equal(card.healthSyncBusy, false);
  assert.equal(card.healthSyncState, 'error', 'throwing syncDailySummary must not leave healthSyncState wedged in syncing');

  // 3. Subsequent retry succeeds.
  shouldThrowSync = false;
  shouldThrowOptIn = false;
  await card.triggerHealthKitSyncNow();
  assert.equal(card.healthSyncBusy, false);
  assert.equal(card.healthSyncState, 'synced');
  assert.deepEqual(card.healthSyncSummary, { steps: 900, calories: 45 });
});

test('concurrent toggle calls are serialized by healthSyncBusy and opt-out refresh clears stale summary', async () => {
  const optInGate = deferred();
  const writes = [];
  let optedInFromStore = true;
  const nativeHealthSync = {
    async isOptedIn() { return optedInFromStore; },
    async checkStatus() { return 'ready'; },
    async setOptIn(_host, _scope, enabled) {
      writes.push(enabled);
      await optInGate.promise;
    },
    async requestAuthorization() { return 'ready'; },
    async syncDailySummary() { return { state: 'synced', summary: { steps: 1200, calories: 60 } }; }
  };

  const { HealthKitSyncCard } = compileCard(nativeHealthSync);
  const card = new HealthKitSyncCard();
  card.model = makeModel('hub-a:mgr-1');
  card.aboutToAppear();
  await flush();
  await flush();

  await card.triggerHealthKitSyncNow();
  assert.deepEqual(card.healthSyncSummary, { steps: 1200, calories: 60 });

  // Rapid second toggle while first setOptIn is in flight must be ignored (no out-of-order writes).
  const firstToggle = card.toggleHealthKitSync(false);
  const secondToggle = card.toggleHealthKitSync(true);
  await flush();
  assert.deepEqual(writes, [false], 'concurrent toggle must not fire overlapping setOptIn writes');

  optInGate.resolve();
  await Promise.all([firstToggle, secondToggle]);
  assert.equal(card.healthSyncBusy, false);
  assert.equal(card.healthSyncEnabled, false);
  assert.equal(card.healthSyncSummary, undefined);

  // External opt-out observed on refresh clears any retained summary.
  card.healthSyncSummary = { steps: 333, calories: 15 };
  optedInFromStore = false;
  await card.refreshHealthKitSyncState();
  assert.equal(card.healthSyncEnabled, false);
  assert.equal(card.healthSyncSummary, undefined);
});

test('HealthKitSyncCard build disables Toggle while healthSyncBusy is active', () => {
  assert.match(cardSrc, /Toggle\(\{\s*type:\s*ToggleType\.Switch,\s*isOn:\s*this\.healthSyncEnabled\s*\}\)[\s\S]*?\.enabled\(!this\.healthSyncBusy\)/);
});

test('50-seed deterministic interleaving: HealthKitSyncCard never deadlocks healthSyncBusy or leaks across Hub switches/unmount', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    let rng = seed * 2654435761 >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const pending = [];
    const optInByScope = new Map([['hub-a:m1', false], ['hub-b:m1', true]]);
    const enqueue = (label, fn) => {
      const gate = deferred();
      pending.push({ label, gate, fn });
      return gate.promise;
    };

    const nativeHealthSync = {
      isOptedIn(_host, scope) { return enqueue('isOptedIn:' + scope, () => !!optInByScope.get(scope)); },
      checkStatus() { return enqueue('checkStatus', () => 'ready'); },
      setOptIn(_host, scope, enabled) {
        return enqueue('setOptIn:' + scope, (fail) => {
          if (fail) throw new Error('io_err');
          optInByScope.set(scope, enabled);
        });
      },
      requestAuthorization() {
        return enqueue('auth', (fail) => {
          if (fail) throw new Error('auth_err');
          return 'ready';
        });
      },
      syncDailySummary() {
        return enqueue('sync', (fail) => {
          if (fail) throw new Error('sync_err');
          return { state: 'synced', summary: { steps: seed * 10, calories: seed } };
        });
      }
    };

    const { HealthKitSyncCard } = compileCard(nativeHealthSync);
    const card = new HealthKitSyncCard();
    let activeScope = 'hub-a:m1';
    card.model = makeModel(activeScope);
    card.aboutToAppear();

    for (let step = 0; step < 14; step++) {
      const action = nextInt(7);
      if (action === 0) {
        void card.toggleHealthKitSync(!card.healthSyncEnabled);
      } else if (action === 1) {
        void card.triggerHealthKitSyncNow();
      } else if (action === 2) {
        card.model.connected = !card.model.connected;
        card.connectionChanged();
      } else if (action === 3) {
        activeScope = activeScope === 'hub-a:m1' ? 'hub-b:m1' : 'hub-a:m1';
        card.model = makeModel(activeScope);
        card.profileChanged();
      } else if (action === 4) {
        void card.refreshHealthKitSyncState();
      } else if (action === 5 && pending.length > 0) {
        const idx = nextInt(pending.length);
        const item = pending.splice(idx, 1)[0];
        const fail = nextInt(4) === 0;
        try {
          item.gate.resolve(item.fn(fail));
        } catch (err) {
          item.gate.reject(err);
        }
        await flush();
      } else if (action === 6) {
        card.aboutToDisappear();
        assert.equal(card.healthSyncBusy, false, `seed ${seed}: unmount must clear healthSyncBusy`);
        card.aboutToAppear();
      }
    }

    // Drain every remaining promise in arbitrary order.
    while (pending.length > 0) {
      const idx = nextInt(pending.length);
      const item = pending.splice(idx, 1)[0];
      const fail = nextInt(5) === 0;
      try {
        item.gate.resolve(item.fn(fail));
      } catch (err) {
        item.gate.reject(err);
      }
      await flush();
    }
    await flush();

    assert.equal(card.healthSyncBusy, false, `seed ${seed}: healthSyncBusy must never deadlock after drain`);
    assert.notEqual(card.healthSyncState, 'syncing', `seed ${seed}: healthSyncState must not stay stuck in syncing`);

    // Final unmount must prevent any further mutations.
    card.aboutToDisappear();
    assert.equal(card.healthSyncBusy, false);
  }
});
