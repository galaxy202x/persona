import test from 'node:test';
import assert from 'node:assert/strict';

await import('./support/device-runtime.mjs');
const { makeClient, native, waitFor } = await import('./support/device-runtime.mjs');
const { testFixture } = await import('./support/test-resources.mjs');
const { DeviceFeatures } = await import('../entry/src/main/ets/models/DeviceFeatures.ets');
const { ClientHealthSnapshotStorage } = await import('../entry/src/main/ets/models/ClientHealthSnapshotStorage.ets');
const { nativeHealthSync } = await import('../entry/src/main/ets/platform/NativeHealthSync.ets');
const { HealthRelayNativeSource, HealthRelaySnapshotCache } = await import('../entry/src/main/ets/platform/device/HealthRelayNative.ets');
const { HealthRelayService } = await import('../entry/src/main/ets/core/HealthRelayService.ts');
const { parseHealthRelayQuery } = await import('../entry/src/main/ets/core/DeviceRelayProtocol.ts');

const NOW = Date.parse('2026-12-23T04:00:00Z');
const INSTALLATION = 'c'.repeat(64);

function healthOrigin(overrides = {}) {
  return {
    version: 1,
    manager_id: 'personal',
    installation_id: INSTALLATION,
    installation_generation: 1700000000000000,
    channel: 'health-read',
    device_id: 'device-1',
    operation: 'device.relay.call',
    scope: 'device.relay:health-read',
    issued_at: new Date(NOW - 1000).toISOString(),
    expires_at: new Date(NOW + 300000).toISOString(),
    ...overrides
  };
}

function nativeEnvironment(clock, backing) {
  return {
    context: () => ({}),
    backing: () => backing,
    scope: () => 'hub:personal',
    deviceLocked: async () => false,
    online: () => true,
    capable: () => true,
    initialize: async () => true,
    now: () => clock.value
  };
}

function workoutTools(sequences) {
  return {
    async queryHealthAccessMap(_context, entries) {
      return new Map(entries.map((entry) => [entry.name, 'granted']));
    },
    async readChunkedWorkouts() { return sequences; },
    async readLiveHealthSamplesForEntry() { return []; },
    workoutRow(seq) {
      return {
        id: 'raw-workout',
        activity: 'running',
        start: new Date(seq.startTime).toISOString(),
        end: new Date(seq.endTime).toISOString(),
        duration: seq.duration / 1000,
        source: 'test-source'
      };
    }
  };
}

function recordTools(samples) {
  return {
    ...workoutTools([]),
    async readLiveHealthSamplesForEntry() { return samples; }
  };
}

function rawStep(index, startMs, endMs) {
  return {
    id: 'raw-step-' + index,
    endMs,
    json: {
      id: 'raw-step-' + index,
      start: new Date(startMs).toISOString(),
      end: new Date(endMs).toISOString(),
      value: index + 1,
      source: 'test-source'
    }
  };
}

const createDevice = testFixture(DeviceFeatures, (device) => device.background());
const context = {};

function origin(deviceId, operation = 'device.relay.call') {
  const now = Date.now();
  return {
    version: 1,
    manager_id: 'personal',
    installation_id: INSTALLATION,
    installation_generation: 1700000000000000,
    channel: 'health-read',
    device_id: deviceId,
    operation: operation,
    scope: 'device.relay:health-read',
    issued_at: new Date(now - 1000).toISOString(),
    expires_at: new Date(now + 30000).toISOString()
  };
}

function call(deviceId, callId, payload, includeOrigin = true) {
  const frame = {
    type: 'device_relay_call',
    channel: 'health-read',
    call_id: callId,
    deadline_ms: 10000,
    payload: payload
  };
  if (includeOrigin) frame.origin_binding = origin(deviceId);
  return JSON.stringify(frame);
}

test('DeviceFeatures registers health-read separately and handles relay frames outside tool_call', async () => {
  native.reset();
  const fixture = makeClient();
  const device = createDevice();
  device.bind(fixture.model, context, () => {});
  await device.sync();

  const sent = fixture.state.transport.sent;
  const registration = sent.find((frame) => frame.type === 'device_relay_register');
  assert.ok(registration, 'a named channel registration is sent over the same authenticated socket');
  assert.equal(registration.channel, 'health-read');
  assert.equal(registration.protocol_version, 1);
  assert.deepEqual(registration.origin_binding, { version: 1, required: true });
  assert.equal(registration.tools, undefined);
  const phoneRegistration = sent.find((frame) => frame.type === 'register_phone');
  assert.ok(phoneRegistration);
  assert.equal(phoneRegistration.tools.some((tool) => tool.name && tool.name.includes('relay')), false);

  device.receive(call(registration.device_id, 'missing-origin',
    { protocol_version: 1, op: 'capabilities' }, false));
  await waitFor(() => sent.some((frame) => frame.type === 'device_relay_result' && frame.call_id === 'missing-origin'));
  const rejected = sent.find((frame) => frame.call_id === 'missing-origin');
  assert.equal(rejected.ok, false);
  assert.equal(rejected.error.code, 'origin_binding_required');

  device.receive(call(registration.device_id, 'write-denied',
    { protocol_version: 1, op: 'write_samples', samples: [] }));
  await waitFor(() => sent.some((frame) => frame.type === 'device_relay_result' && frame.call_id === 'write-denied'));
  const write = sent.find((frame) => frame.call_id === 'write-denied');
  assert.equal(write.ok, false);
  assert.equal(write.error.code, 'write_denied');

  assert.equal(sent.some((frame) => frame.type === 'tool_result' &&
    ['missing-origin', 'write-denied'].includes(frame.call_id)), false);

  device.unregisterPhone();
  const unregister = sent.find((frame) => frame.type === 'device_relay_unregister');
  assert.ok(unregister);
  assert.equal(unregister.channel, 'health-read');
});

test('workout change pages use stable end positions across advancing snapshots and finish', async () => {
  const clock = { value: NOW };
  const sequences = [];
  for (let i = 0; i < 4; i++) {
    const start = NOW - 3600000 + i * 60000;
    sequences.push({
      startTime: start,
      endTime: start + 1800000,
      duration: 1800000,
      exerciseType: { id: 1 }
    });
  }
  const source = new HealthRelayNativeSource(
    nativeEnvironment(clock, undefined),
    async () => workoutTools(sequences)
  );
  const service = new HealthRelayService(source, undefined, () => clock.value);
  const binding = healthOrigin();
  const start = new Date(NOW - 7200000).toISOString();
  const end = new Date(NOW + 3600000).toISOString();
  const ids = [];
  const snapshots = [];
  let cursor = '';
  let pages = 0;

  do {
    const request = {
      protocol_version: 1, op: 'changes', types: ['workout'], start, end, limit: 1
    };
    if (cursor) request.cursor = cursor;
    const response = await service.handle(request, binding);
    assert.equal(response.items.length, 1);
    ids.push(response.items[0].record.id);
    snapshots.push(response.snapshot_at);
    cursor = response.next_cursor || '';
    pages++;
    if (!response.has_more) {
      assert.equal(response.next_cursor, undefined);
      break;
    }
    assert.ok(cursor, 'has_more pages carry a cursor');
    clock.value += 5000;
  } while (pages < 10);

  assert.equal(pages, 4, 'all four records are returned exactly once');
  assert.equal(new Set(ids).size, 4);
  assert.notEqual(snapshots[0], snapshots[1], 'snapshot time advances between rereads');
});

test('ordinary record changes keep stable end cursors across snapshot rereads', async () => {
  const clock = { value: NOW };
  const samples = [];
  for (let i = 0; i < 3; i++) {
    const end = NOW - 1800000 + i * 60000;
    samples.push(rawStep(i, end - 60000, end));
  }
  const source = new HealthRelayNativeSource(
    nativeEnvironment(clock, undefined),
    async () => recordTools(samples)
  );
  const service = new HealthRelayService(source, undefined, () => clock.value);
  const binding = healthOrigin();
  const start = new Date(NOW - 3600000).toISOString();
  const end = new Date(NOW + 60000).toISOString();
  const ids = [];
  let cursor = '';
  let pages = 0;

  do {
    const request = { protocol_version: 1, op: 'changes', types: ['steps'], start, end, limit: 1 };
    if (cursor) request.cursor = cursor;
    const response = await service.handle(request, binding);
    assert.equal(response.items.length, 1);
    ids.push(response.items[0].record.id);
    cursor = response.next_cursor || '';
    pages++;
    if (!response.has_more) break;
    clock.value += 5000;
  } while (pages < 10);

  assert.equal(pages, 3);
  assert.equal(new Set(ids).size, 3);
});

test('workout aggregate converts millisecond duration to protocol minutes', async () => {
  const clock = { value: NOW };
  const sequence = {
    startTime: NOW - 1800000,
    endTime: NOW,
    duration: 1800000,
    exerciseType: { id: 1 }
  };
  const source = new HealthRelayNativeSource(
    nativeEnvironment(clock, undefined),
    async () => workoutTools([sequence])
  );
  const query = parseHealthRelayQuery({
    protocol_version: 1,
    op: 'summaries',
    types: ['workout'],
    start: new Date(NOW - 3600000).toISOString(),
    end: new Date(NOW + 60000).toISOString()
  }, NOW);
  const page = await source.read(query);
  assert.equal(page.rows.length, 1);
  assert.equal(page.rows[0].value.value, 30);
  assert.equal(page.rows[0].value.unit, '');
});

function memoryBacking() {
  const values = new Map();
  const backing = {
    retired: false,
    removedForCleanup: [],
    async get(key) { return values.get(key) || ''; },
    async put(key, value) { values.set(key, value); },
    async remove(key) { if (!backing.retired) values.delete(key); },
    async removeForCleanup(key) {
      backing.removedForCleanup.push(key);
      values.delete(key);
    }
  };
  return backing;
}

test('retired-account cleanup uses the captured old backing and scope', async () => {
  const clock = { value: NOW };
  const oldBacking = memoryBacking();
  const newBacking = memoryBacking();
  let backing = oldBacking;
  let scope = 'hub:old';
  const cache = new HealthRelaySnapshotCache({
    ...nativeEnvironment(clock, undefined),
    backing: () => backing,
    scope: () => scope
  });
  const origin = healthOrigin();
  await cache.remember(origin, { op: 'changes' }, [{
    id: 'record-1', endMs: NOW - 1000, source: 'source-a', value: { id: 'record-1' }
  }], NOW);

  oldBacking.retired = true;
  backing = newBacking;
  scope = 'hub:new';
  await cache.clearAccount('hub:old', oldBacking);
  assert.equal(oldBacking.removedForCleanup.length, 1);
  assert.match(oldBacking.removedForCleanup[0], /^health:watch:snapshot:hub:old:relay_/);
  assert.equal(newBacking.removedForCleanup.length, 0);
});

test('DeviceFeatures prepares old-account cleanup before replacing the health backing', async () => {
  native.reset();
  const first = makeClient();
  const oldBacking = memoryBacking();
  first.model.healthSnapshotBacking = () => oldBacking;
  const device = createDevice();
  device.setHealthSnapshotStore(undefined);
  device.bind(first.model, context, () => {});
  await device.sync();
  const relay = device.deviceRelay;
  assert.ok(relay);

  let backingAtPrepare;
  const prepare = relay.prepareAccountSwitch.bind(relay);
  relay.prepareAccountSwitch = (scope) => {
    backingAtPrepare = device.healthStoreBacking;
    return prepare(scope);
  };

  const second = makeClient({ manager: 'work' });
  const newBacking = memoryBacking();
  second.model.healthSnapshotBacking = () => newBacking;
  device.bind(second.model, context, () => {});

  assert.equal(backingAtPrepare, oldBacking);
  assert.equal(device.healthStoreBacking, newBacking);
  device.unregisterPhone();
});

test('HealthRelaySnapshotCache.clearAccount and clearScopeData purge persisted relay snapshots after app restart', async () => {
  const clock = { value: NOW };
  const rows = new Map();
  const fakeLocalStore = {
    revision: () => 0,
    accepts: () => true,
    async get(key) { return rows.get(key) || ''; },
    async put(key, value) { rows.set(key, value); },
    async remove(key) { rows.delete(key); },
    async keys(prefix = '') {
      return Array.from(rows.keys()).filter((k) => k.startsWith(prefix));
    }
  };

  let oldActive = true;
  const oldStorage = new ClientHealthSnapshotStorage(fakeLocalStore, 'hub:old', () => oldActive);
  const newStorage = new ClientHealthSnapshotStorage(fakeLocalStore, 'hub:new', () => true);

  // Process 1 writes relay snapshots for both hub:old and hub:new
  const cacheBeforeRestartOld = new HealthRelaySnapshotCache({
    ...nativeEnvironment(clock, oldStorage),
    backing: () => oldStorage,
    scope: () => 'hub:old'
  });
  const cacheBeforeRestartNew = new HealthRelaySnapshotCache({
    ...nativeEnvironment(clock, newStorage),
    backing: () => newStorage,
    scope: () => 'hub:new'
  });
  const origin = healthOrigin();
  await cacheBeforeRestartOld.remember(origin, { op: 'changes' }, [{
    id: 'record-old', endMs: NOW - 1000, source: 'source-a', value: { id: 'record-old' }
  }], NOW);
  await cacheBeforeRestartNew.remember(origin, { op: 'changes' }, [{
    id: 'record-new', endMs: NOW - 1000, source: 'source-b', value: { id: 'record-new' }
  }], NOW);

  const oldKey = Array.from(rows.keys()).find((k) => k.startsWith('health:watch:snapshot:hub:old:relay_'));
  const newKey = Array.from(rows.keys()).find((k) => k.startsWith('health:watch:snapshot:hub:new:relay_'));
  assert.ok(oldKey, 'old scope relay snapshot persisted');
  assert.ok(newKey, 'new scope relay snapshot persisted');

  // Simulate app restart: fresh HealthRelaySnapshotCache instance has an empty in-memory knownKeys set.
  oldActive = false;
  const cacheAfterRestart = new HealthRelaySnapshotCache({
    ...nativeEnvironment(clock, newStorage),
    backing: () => newStorage,
    scope: () => 'hub:new'
  });
  await cacheAfterRestart.clearAccount('hub:old', oldStorage);
  assert.equal(rows.has(oldKey), false, 'persisted old-account relay snapshot must be purged after restart');
  assert.equal(rows.has(newKey), true, 'new-account relay snapshot must stay intact');

  // clearScopeData must also remove persisted relay snapshots for the target scope
  await nativeHealthSync.clearScopeData(newStorage, 'hub:new');
  assert.equal(rows.has(newKey), false, 'clearScopeData must purge persisted relay snapshots');
});
