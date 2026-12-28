import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { stripTypeScriptTypes } from 'node:module';
import * as share from '../entry/src/main/ets/core/AgentSharing.ts';

const repoRoot = path.resolve(import.meta.dirname, '..', '..');
const sitePath = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets', 'components', 'SharingAddress.ets');
const siteSrc = fs.readFileSync(sitePath, 'utf8');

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

function compileSharingAddress() {
  const start = siteSrc.indexOf('  @Local private site?:');
  const end = siteSrc.indexOf('  @Builder addressText(');
  assert.ok(start > 0 && end > start, 'Failed to slice SharingAddress class body');
  const body = siteSrc
    .slice(start, end)
    .replace(/@Local\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const classTs = `
class SharingAddress {
  model: any;
  initial: any = undefined;
  active: boolean = true;
  disabled: boolean = false;
  onSaved: () => void = () => {};
  onSaving: (busy: boolean) => void = () => {};
  env: any = { isCompactSlab: false };
${body}
}`;
  const js = stripTypeScriptTypes(classTs, { mode: 'transform' });
  const toasts = [];
  const scope = {
    ...share,
    url: { URL: { parseURL: (v) => new URL(v) } },
    tr: (k) => k,
    Wire: {
      payload: (keys, values) => Object.fromEntries(keys.map((k, i) => [k, values[i]]))
    },
    toastCenter: {
      success: (m) => toasts.push({ kind: 'success', m }),
      error: (m) => toasts.push({ kind: 'error', m })
    }
  };
  const SharingAddress = new Function(...Object.keys(scope), `${js}\nreturn SharingAddress;`)(...Object.values(scope));
  return { SharingAddress, toasts };
}

const readySite = {
  ready: true,
  can_edit: true,
  origin: 'https://share.example.test',
  source: 'settings',
  default_origin: 'https://hub.example.test'
};

function makeModel(scopeId, handlers = {}) {
  let gen = 1;
  const calls = [];
  const model = {
    connected: true,
    demo: false,
    viewerRole: 'full',
    profile: { id: scopeId, manager: 'm1' },
    scope() { return scopeId; },
    connectionGeneration() { return gen; },
    owns(g, s) { return g === gen && s === scopeId; },
    bumpGeneration() { gen++; },
    isUsingViaRoute() { return false; },
    activeRouteUrl() { return 'https://hub.example.test/'; },
    repo() {
      return {
        call(p, method = 'GET', body = {}, op = '', admit, ...rest) {
          calls.push({ kind: 'call', path: p, method, body, admit });
          if (handlers.call) return handlers.call(p, method, body, admit);
          return Promise.resolve(readySite);
        },
        requestDirect(p, method, body, timeout, headers) {
          calls.push({ kind: 'direct', path: p, method, body, headers });
          if (handlers.direct) return handlers.direct(p, method, body, headers);
          return Promise.resolve(readySite);
        }
      };
    }
  };
  return { model, calls };
}

test('unmounting while writeOrigin is in flight immediately releases parent onSaving(false) and busy', async () => {
  const { SharingAddress } = compileSharingAddress();
  const putGate = deferred();
  const { model } = makeModel('hub-a', {
    direct: () => putGate.promise
  });
  const savingEvents = [];
  const addr = new SharingAddress();
  addr.model = model;
  addr.initial = share.parseSharingSite(readySite);
  addr.onSaving = (v) => savingEvents.push(v);

  addr.aboutToAppear();
  await flush();
  assert.deepEqual(savingEvents, [], 'initial open must not emit spurious onSaving(false)');

  addr.address = 'https://new.example.test';
  const saveTask = addr.save();
  await flush();
  assert.equal(addr.busy, true);
  assert.deepEqual(savingEvents, [true]);

  // Parent sheet closes / unmounts SharingAddress while PUT is still pending.
  addr.aboutToDisappear();
  assert.equal(addr.busy, false, 'aboutToDisappear must clear busy');
  assert.deepEqual(savingEvents, [true, false], 'aboutToDisappear must release parent onSaving(false) lock');

  putGate.resolve({ ...readySite, origin: 'https://new.example.test' });
  await saveTask;
  assert.deepEqual(savingEvents, [true, false], 'late PUT settle must not emit duplicate onSaving(false)');
  assert.equal(addr.busy, false);
});

test('connectionGeneration bump during open() or writeOrigin() never deadlocks busy or parent onSaving', async () => {
  const { SharingAddress } = compileSharingAddress();
  const getGate = deferred();
  const putGate = deferred();
  const { model } = makeModel('hub-a', {
    call: () => getGate.promise,
    direct: () => putGate.promise
  });
  const savingEvents = [];
  const addr = new SharingAddress();
  addr.model = model;
  addr.onSaving = (v) => savingEvents.push(v);

  // 1. Generation bump during open() GET.
  const openTask = addr.open();
  addr.live = true;
  // Re-run open with live=true
  const openTask2 = addr.open();
  await flush();
  assert.equal(addr.busy, true);
  assert.deepEqual(savingEvents, [], 'overlapping open() must not emit spurious onSaving(false) when no save was active');

  model.bumpGeneration();
  getGate.resolve(readySite);
  await Promise.all([openTask, openTask2]);
  assert.equal(addr.busy, false, 'open() finally must clear busy even after a connectionGeneration bump');

  // 2. Generation bump during writeOrigin() PUT.
  addr.initial = share.parseSharingSite(readySite);
  await addr.open();
  addr.address = 'https://updated.example.test';
  const putTask = addr.save();
  await flush();
  assert.equal(addr.busy, true);
  assert.deepEqual(savingEvents, [true]);

  model.bumpGeneration();
  putGate.resolve({ ...readySite, origin: 'https://updated.example.test' });
  await putTask;
  assert.equal(addr.busy, false, 'writeOrigin() finally must clear busy after connectionGeneration bump');
  assert.deepEqual(savingEvents, [true, false], 'writeOrigin() finally must release onSaving(false) after connectionGeneration bump');
});

test('50-seed deterministic interleaving: onSaving(true)/(false) stays balanced and busy never deadlocks', async () => {
  const { SharingAddress } = compileSharingAddress();

  for (let seed = 1; seed <= 50; seed++) {
    let rng = seed * 2654435761 >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const pending = [];
    const enqueue = (kind) => {
      const gate = deferred();
      pending.push({ kind, gate });
      return gate.promise;
    };

    let activeHub = 'hub-a';
    const models = {
      'hub-a': makeModel('hub-a', {
        call: () => enqueue('get:hub-a'),
        direct: () => enqueue('put:hub-a')
      }).model,
      'hub-b': makeModel('hub-b', {
        call: () => enqueue('get:hub-b'),
        direct: () => enqueue('put:hub-b')
      }).model
    };

    let parentSaving = false;
    let transitions = 0;
    const addr = new SharingAddress();
    addr.model = models[activeHub];
    addr.onSaving = (v) => {
      assert.notEqual(v, parentSaving, `seed ${seed}: redundant onSaving(${v}) transition`);
      parentSaving = v;
      transitions++;
    };

    addr.aboutToAppear();

    for (let step = 0; step < 16; step++) {
      const op = nextInt(7);
      if (op === 0) {
        addr.address = `https://s${seed}-${step}.example.test`;
        void addr.save();
      } else if (op === 1) {
        void addr.restore();
      } else if (op === 2) {
        void addr.open();
      } else if (op === 3) {
        addr.model.bumpGeneration();
      } else if (op === 4) {
        activeHub = activeHub === 'hub-a' ? 'hub-b' : 'hub-a';
        addr.model = models[activeHub];
        addr.contextChanged();
      } else if (op === 5 && pending.length > 0) {
        const idx = nextInt(pending.length);
        const item = pending.splice(idx, 1)[0];
        if (nextInt(4) === 0) {
          item.gate.reject(new Error('net_fail'));
        } else {
          item.gate.resolve({ ...readySite, origin: `https://ok-${seed}-${step}.example.test` });
        }
        await flush();
      } else if (op === 6) {
        addr.aboutToDisappear();
        assert.equal(parentSaving, false, `seed ${seed}: parentSaving must be false after unmount`);
        assert.equal(addr.busy, false, `seed ${seed}: busy must be false after unmount`);
        addr.aboutToAppear();
      }
    }

    while (pending.length > 0) {
      const idx = nextInt(pending.length);
      const item = pending.splice(idx, 1)[0];
      if (nextInt(5) === 0) item.gate.reject(new Error('net_fail'));
      else item.gate.resolve(readySite);
      await flush();
    }
    await flush();

    assert.equal(addr.busy, false, `seed ${seed}: busy must never deadlock after drain`);
    assert.equal(parentSaving, false, `seed ${seed}: parentSaving must be false after drain`);
    addr.aboutToDisappear();
    assert.equal(parentSaving, false);
    assert.ok(transitions >= 0);
  }
});
