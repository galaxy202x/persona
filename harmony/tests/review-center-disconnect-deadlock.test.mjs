import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const stubs = new Map([
  ['@kit.ArkTS', `export const util = { TextDecoder: { create: (enc, opts) => ({
    decodeToString: (bytes) => new TextDecoder(enc, opts).decode(bytes)
  }) } };`],
  ['../platform/HubTransport', `export class HttpFailure extends Error {
    constructor(status, code = 'request_failed') { super(code); this.status = status; this.code = code; }
  }`],
  ['./HubRepository', 'export const segment = encodeURIComponent;']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'rc-dd-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('rc-dd-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('rc-dd-stub:'.length)), shortCircuit: true };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+|@Computed\s+/g, '');
    return { source: stripTypeScriptTypes(source, { mode: 'transform' }), format: 'module', shortCircuit: true };
  }
});

const { ReviewCenterStore } = await import('../entry/src/main/ets/models/ReviewCenterStore.ets');
const { HttpFailure } = await import('rc-dd-stub:../platform/HubTransport');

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

const encodeJsonBytes = (body) => ({
  data: new TextEncoder().encode(JSON.stringify(body)).buffer,
  contentType: 'application/json'
});

function sampleReview(id = 'snap-1', overrides = {}) {
  return {
    id,
    title: 'Design Doc',
    status: 'active',
    locked: false,
    has_passcode: false,
    markdown: '# Spec\nDetails',
    comment_count: 1,
    unread_comment_count: 1,
    updated_at: '2026-12-28T10:00:00Z',
    ...overrides
  };
}

function sampleComment(id = 'c-1', overrides = {}) {
  return {
    id,
    snapshot_id: 'snap-1',
    parent_id: '',
    section_key: 'sec-1',
    body: 'Please clarify section 2',
    author_name: 'Reviewer',
    author_role: 'reviewer',
    visibility: 'public',
    resolution_status: 'open',
    resolution_note: '',
    created_at: '2026-12-28T09:00:00Z',
    updated_at: '2026-12-28T09:00:00Z',
    ...overrides
  };
}

function makeHarness({ call, requestDirect, requestBytes } = {}) {
  const state = { connected: true, generation: 1, pairing: 0, scope: 'hub-1/owner' };
  const model = {
    profile: { id: 'hub-1', manager: 'owner', name: 'Owner', baseUrl: 'https://hub.example' },
    demo: false,
    get connected() { return state.connected; },
    features: ['modules', 'module.external-review'],
    isExternalReviewModuleAllowed: () => true,
    scope: () => state.scope,
    connectionGeneration: () => state.generation,
    pairingRevision: () => state.pairing,
    activeRouteUrl: () => 'https://hub.example',
    owns: (g, s) => state.connected && g === state.generation && s === state.scope,
    observeEvents: () => () => {},
    repo: () => ({
      call: call || (async () => ({ reviews: [sampleReview()] })),
      requestDirect: requestDirect || (async () => ({})),
      transport: {
        requestBytes: requestBytes || (async () => encodeJsonBytes({
          review: sampleReview(),
          comments: [sampleComment()],
          invites: []
        }))
      }
    })
  };
  return { model, state };
}

test('transient WebSocket disconnect mid-mutation releases mutating, savingSettingsId, and digestBusy', async () => {
  const patchGate = Promise.withResolvers();
  const digestGate = Promise.withResolvers();
  const { model, state } = makeHarness({
    requestDirect: async (path, method) => {
      if (method === 'PATCH') return patchGate.promise;
      if (method === 'POST' && path.endsWith('/digest')) return digestGate.promise;
      return { review: sampleReview('snap-1', { locked: true }) };
    }
  });

  const store = new ReviewCenterStore();
  store.configure(model);
  await flushMicrotasks();

  const locking = store.setShareLocked('snap-1', true, model);
  const digesting = store.sendDigest('snap-1', model);
  await flushMicrotasks();
  assert.equal(store.mutating, true);
  assert.equal(store.savingSettingsId, 'snap-1');
  assert.equal(store.digestBusy, true);

  // Transient disconnect drops model.connected (so model.owns becomes false) without changing generation.
  state.connected = false;
  store.configure(model);
  patchGate.reject(new HttpFailure(0, 'network_down'));
  digestGate.reject(new HttpFailure(0, 'network_down'));

  assert.equal(await locking, false);
  assert.equal(await digesting, undefined);
  assert.equal(store.mutating, false, 'mutating must not deadlock true after transient disconnect');
  assert.equal(store.savingSettingsId, '', 'savingSettingsId must not deadlock non-empty after transient disconnect');
  assert.equal(store.digestBusy, false, 'digestBusy must not deadlock true after transient disconnect');

  // Reconnect on same generation: subsequent mutations must NOT be blocked!
  state.connected = true;
  store.configure(model);
  store.dispose();
});

test('transient disconnect mid-refreshList and mid-openShare releases loadingList and loadingDetail', async () => {
  const listGate = Promise.withResolvers();
  const detailGate = Promise.withResolvers();
  let listCalls = 0;
  const { model, state } = makeHarness({
    call: async () => {
      listCalls++;
      if (listCalls === 1) return { reviews: [sampleReview()] };
      return listGate.promise;
    },
    requestBytes: async () => detailGate.promise
  });

  const store = new ReviewCenterStore();
  store.configure(model);
  await flushMicrotasks();

  const listing = store.refreshList(model);
  const opening = store.openShare('snap-1', model);
  await flushMicrotasks();
  assert.equal(store.loadingList, true);
  assert.equal(store.loadingDetail, true);

  state.connected = false;
  store.configure(model);
  listGate.reject(new HttpFailure(0, 'offline'));
  detailGate.reject(new HttpFailure(0, 'offline'));

  await listing;
  await opening;
  assert.equal(store.loadingList, false, 'loadingList must not wedge true on transient disconnect');
  assert.equal(store.loadingDetail, false, 'loadingDetail must not wedge true on transient disconnect');
  store.dispose();
});

test('updateCommentResolution rolls back optimistic resolution and releases mutating on transient disconnect', async () => {
  for (const outcome of ['reject', 'resolve']) {
    const patchGate = Promise.withResolvers();
    const { model, state } = makeHarness({
      requestDirect: async (path, method) => {
        if (method === 'PATCH' && path.includes('/resolution')) return patchGate.promise;
        return {};
      }
    });

    const store = new ReviewCenterStore();
    store.configure(model);
    await flushMicrotasks();
    await store.openShare('snap-1', model);
    assert.equal(store.detail.comments[0].resolution_status, 'open');

    const resolving = store.updateCommentResolution('snap-1', 'c-1', 'resolved', 'Fixed', model);
    await flushMicrotasks();
    assert.equal(store.mutating, true);
    assert.equal(store.detail.comments[0].resolution_status, 'resolved');

    // Transient disconnect drops model.owns() mid-PATCH while keeping the detail view open.
    state.connected = false;
    store.configure(model);
    if (outcome === 'reject') {
      patchGate.reject(new HttpFailure(0, 'offline'));
    } else {
      patchGate.resolve({
        comment: sampleComment('c-1', { resolution_status: 'resolved', resolution_note: 'Fixed', updated_at: '2026-12-28T11:00:00Z' }),
        event: { id: 'ev-1', snapshot_id: 'snap-1', comment_id: 'c-1', actor_role: 'owner', event_kind: 'status_change', to_status: 'resolved', note: 'Fixed' }
      });
    }

    assert.equal(await resolving, false);
    assert.equal(store.mutating, false, `mutating must release on disconnect (${outcome})`);
    assert.equal(store.detail.comments[0].resolution_status, 'open', `optimistic resolution must roll back on disconnect (${outcome})`);
    store.dispose();
  }
});

test('seeded interleaving property: concurrent loads, mutations, disconnects, reconnects, and closeShare never wedge ReviewCenterStore flags', async () => {
  const SEEDS = 50;
  const STEPS = 35;

  for (let seed = 1; seed <= SEEDS; seed++) {
    const rand = mulberry32(seed * 2246822519 + 3266489917);
    const pending = [];
    let draining = false;

    const immediate = (kind, path, method) => {
      if (kind === 'call') return { reviews: [sampleReview()] };
      if (kind === 'bytes') return encodeJsonBytes({ review: sampleReview(), comments: [sampleComment()], invites: [] });
      if (method === 'PATCH' && path.includes('/resolution')) {
        return {
          comment: sampleComment('c-1', { resolution_status: 'resolved', resolution_note: 'ok', updated_at: '2026-12-28T11:00:00Z' }),
          event: { id: 'ev-1', snapshot_id: 'snap-1', comment_id: 'c-1', actor_role: 'owner', event_kind: 'status_change', to_status: 'resolved', note: 'ok' }
        };
      }
      if (method === 'PATCH') return { review: sampleReview('snap-1', { locked: true, status: 'locked' }) };
      if (method === 'POST' && path.endsWith('/digest')) return { digest: 'ok', sent: true };
      if (method === 'POST' && path.endsWith('/seen')) {
        return { review: sampleReview('snap-1', { unread_comment_count: 0, owner_seen_at: '2026-12-28T11:00:00Z' }) };
      }
      return { review: sampleReview(), public_url: 'https://hub.example/r/snap-1' };
    };

    const enqueue = (kind, path, method) => {
      if (draining) return Promise.resolve(immediate(kind, path, method));
      const gate = Promise.withResolvers();
      pending.push({ kind, path, method, gate });
      return gate.promise;
    };

    const { model, state } = makeHarness({
      call: (path, method = 'GET') => enqueue('call', path, method),
      requestDirect: (path, method) => enqueue('direct', path, method),
      requestBytes: (path, method = 'GET') => enqueue('bytes', path, method)
    });

    const store = new ReviewCenterStore();
    store.configure(model);
    const ops = [];

    const settleOne = async (idx) => {
      const [item] = pending.splice(idx, 1);
      if (rand() < 0.35) {
        item.gate.reject(new HttpFailure(0, 'network'));
      } else {
        item.gate.resolve(immediate(item.kind, item.path, item.method));
      }
      await flushMicrotasks(4);
    };

    for (let step = 0; step < STEPS; step++) {
      const r = rand();
      if (r < 0.14) ops.push(store.refreshList(model));
      else if (r < 0.28) ops.push(store.openShare('snap-1', model));
      else if (r < 0.34) store.closeShare();
      else if (r < 0.44) ops.push(store.setShareLocked('snap-1', true, model));
      else if (r < 0.54) ops.push(store.updateCommentResolution('snap-1', 'c-1', 'resolved', 'ok', model));
      else if (r < 0.62) ops.push(store.sendDigest('snap-1', model));
      else if (r < 0.70) ops.push(store.markAllCommentsRead('snap-1', model));
      else if (r < 0.78) {
        state.connected = !state.connected;
        store.configure(model);
      } else if (r < 0.84) {
        state.generation++;
        state.connected = true;
        store.configure(model);
      } else if (pending.length > 0) {
        await settleOne(Math.floor(rand() * pending.length));
      }
      await flushMicrotasks(2);
    }

    draining = true;
    while (pending.length > 0) {
      await settleOne(Math.floor(rand() * pending.length));
    }
    await Promise.allSettled(ops);
    await flushMicrotasks(10);

    assert.equal(store.loadingList, false, `seed=${seed}: loadingList wedged true`);
    assert.equal(store.loadingDetail, false, `seed=${seed}: loadingDetail wedged true`);
    assert.equal(store.mutating, false, `seed=${seed}: mutating wedged true`);
    assert.equal(store.savingSettingsId, '', `seed=${seed}: savingSettingsId wedged non-empty`);
    assert.equal(store.digestBusy, false, `seed=${seed}: digestBusy wedged true`);
    store.dispose();
  }
});
