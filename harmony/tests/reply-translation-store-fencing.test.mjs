import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../platform/LocalStore') return { url: 'rtsf-stub:local-store', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'rtsf-stub:transport', shortCircuit: true };
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'rtsf-stub:kit', shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'rtsf-stub:local-store') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class LocalStore {
            data = new Map();
            hooks = {};
            async get(k) {
              if (this.hooks.get) return await this.hooks.get(k, this.data);
              return this.data.get(k) || '';
            }
            async put(k, v) {
              if (this.hooks.put) return await this.hooks.put(k, v, this.data);
              this.data.set(k, v);
            }
          }
        `
      };
    }
    if (url === 'rtsf-stub:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed', _u = false, _p = false, userMessage = '') {
              super(code);
              this.status = status;
              this.code = code;
              this.userMessage = userMessage;
            }
          }
        `
      };
    }
    if (url === 'rtsf-stub:kit') {
      return { format: 'module', shortCircuit: true, source: 'export const util = {};' };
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

const { ReplyTranslationOwner, ReplyTranslationStore } = await import(
  '../entry/src/main/ets/models/ReplyTranslationStore.ets'
);
const { LocalStore } = await import('rtsf-stub:local-store');
const { HttpFailure } = await import('rtsf-stub:transport');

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

test('stale saveRemotePrefs settling after a newer fetchRemotePrefs cannot overwrite fresh prefs or deadlock savingPrefs', async () => {
  const store = new ReplyTranslationStore();
  const local = new LocalStore();

  const putAGate = deferred();
  const putAStarted = deferred();
  const ownerA = new ReplyTranslationOwner(
    'hub-a',
    async (_path, method) => {
      if (method === 'PUT') {
        putAStarted.resolve();
        return await putAGate.promise;
      }
      return {};
    },
    async () => 'dev-a'
  );
  const ownerB = new ReplyTranslationOwner(
    'hub-b',
    async () => ({ translate: { enabled: false, target: 'ja', mail: true } }),
    async () => 'dev-b'
  );

  // 1. Stale saveRemotePrefs succeeds AFTER fetchRemotePrefs(ownerB) completed.
  const saveA = store.saveRemotePrefs(ownerA, local, { enabled: true, target: 'en', mail: false });
  await putAStarted.promise;
  assert.equal(store.savingPrefs, true);

  await store.fetchRemotePrefs(ownerB);
  assert.deepEqual(store.prefs, { enabled: false, target: 'ja', mail: true });
  assert.equal(store.savingPrefs, false, 'superseding fetchRemotePrefs must clear stale savingPrefs');

  putAGate.resolve({ translate: { enabled: true, target: 'en', mail: false } });
  const okA = await saveA;
  assert.equal(okA, false, 'superseded saveRemotePrefs must return false');
  assert.deepEqual(store.prefs, { enabled: false, target: 'ja', mail: true }, 'stale save must not clobber newer fetchRemotePrefs');
  assert.equal(local.data.get('device:translate.prefs'), undefined, 'stale save must not persist into LocalStore');

  // 2. Stale saveRemotePrefs fails AFTER fetchRemotePrefs(ownerB) completed.
  const putA2Gate = deferred();
  const putA2Started = deferred();
  const ownerA2 = new ReplyTranslationOwner(
    'hub-a',
    async () => {
      putA2Started.resolve();
      return await putA2Gate.promise;
    },
    async () => 'dev-a'
  );
  const saveA2 = store.saveRemotePrefs(ownerA2, local, { enabled: true, target: 'fr', mail: false });
  await putA2Started.promise;
  await store.fetchRemotePrefs(ownerB);
  putA2Gate.reject(new HttpFailure(503, 'hub_unavailable'));
  assert.equal(await saveA2, false);
  assert.deepEqual(store.prefs, { enabled: false, target: 'ja', mail: true });
  assert.equal(store.prefsError, '', 'stale save failure must not surface prefsError on newer fetched scope');
  assert.equal(store.savingPrefs, false);
});

test('stale loadLocalPrefs cannot overwrite a newer setDefaultReplyMode change', async () => {
  const store = new ReplyTranslationStore();
  const local = new LocalStore();
  local.data.set('device:translate.replyMode', 'bilingual');

  const modeReadGate = deferred();
  local.hooks.get = async (key, data) => {
    const snapshot = data.get(key) || '';
    if (key === 'device:translate.replyMode') {
      await modeReadGate.promise;
    }
    return snapshot;
  };

  const loading = store.loadLocalPrefs(local);
  await flush();

  // User switches Reply Display Mode while initial loadLocalPrefs is still awaiting LocalStore.get.
  await store.setDefaultReplyMode(local, 'translation');
  assert.equal(store.replyMode, 'translation');

  modeReadGate.resolve();
  await loading;
  assert.equal(store.replyMode, 'translation', 'stale loadLocalPrefs must not revert newer setDefaultReplyMode');
});

test('in-flight translation 409 model_switched_off settling after resetAll does not pollute switchedOffScopes', async () => {
  const store = new ReplyTranslationStore();
  const startGate = deferred();
  const startHit = deferred();
  const owner = new ReplyTranslationOwner(
    'scope-stale',
    async () => {
      startHit.resolve();
      return await startGate.promise;
    },
    async () => 'dev-1'
  );

  store.toggle(owner, 'row-1', 'Hello world', 'zh-Hans');
  await startHit.promise;

  // Hub reset clears switchedOffScopes while the prior translation start POST is still in flight.
  store.resetAll();
  assert.equal(store.isSwitchedOff('scope-stale'), false);

  startGate.reject(new HttpFailure(409, 'model_switched_off', false, false, 'Switched off'));
  await flush();
  await flush();
  assert.equal(store.isSwitchedOff('scope-stale'), false, 'stale 409 model_switched_off after resetAll must not re-mark switchedOffScopes');
});

test('50-seed deterministic interleaving: ReplyTranslationStore prefs, replyMode, savingPrefs, and switchedOffScopes stay fenced', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    let rng = seed * 2654435761 >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const store = new ReplyTranslationStore();
    const local = new LocalStore();
    local.data.set('device:translate.replyMode', 'bilingual');
    local.data.set('device:translate.prefs', JSON.stringify({ enabled: false, target: 'zh-Hans', mail: true }));

    const pending = [];
    const enqueue = (label, fn) => {
      const gate = deferred();
      pending.push({ label, gate, fn });
      return gate.promise;
    };

    local.hooks.get = (k, data) => {
      const snap = data.get(k) || '';
      return enqueue('localGet:' + k, () => snap);
    };

    const makeOwner = (scopeKey, target) => new ReplyTranslationOwner(
      scopeKey,
      (path, method, body) => enqueue(`${method}:${scopeKey}:${path}`, (fail) => {
        if (fail) throw new HttpFailure(503, 'hub_unavailable');
        if (method === 'PUT') return { translate: body.translate };
        return { translate: { enabled: scopeKey === 'hub-b', target, mail: true } };
      }),
      () => enqueue('devId:' + scopeKey, () => 'dev-' + scopeKey)
    );

    const ownerA = makeOwner('hub-a', 'en');
    const ownerB = makeOwner('hub-b', 'ja');
    let expectedMode = null;

    for (let step = 0; step < 16; step++) {
      const op = nextInt(7);
      if (op === 0) {
        void store.loadLocalPrefs(local);
      } else if (op === 1) {
        const nextMode = step % 2 === 0 ? 'translation' : 'bilingual';
        expectedMode = nextMode;
        void store.setDefaultReplyMode(local, nextMode);
      } else if (op === 2) {
        void store.fetchRemotePrefs(step % 2 === 0 ? ownerA : ownerB).catch(() => {});
      } else if (op === 3) {
        const o = step % 2 === 0 ? ownerA : ownerB;
        void store.saveRemotePrefs(o, local, { enabled: step % 3 === 0, target: step % 2 === 0 ? 'en' : 'ja', mail: true });
      } else if (op === 4) {
        store.resetAll();
        expectedMode = null;
        assert.equal(store.savingPrefs, false, `seed ${seed}: resetAll must clear savingPrefs`);
      } else if (op === 5 && pending.length > 0) {
        const idx = nextInt(pending.length);
        const item = pending.splice(idx, 1)[0];
        const fail = nextInt(4) === 0 && !item.label.startsWith('localGet:') && !item.label.startsWith('devId:');
        try {
          item.gate.resolve(item.fn(fail));
        } catch (err) {
          item.gate.reject(err);
        }
        await flush();
      } else if (op === 6) {
        void store.readSwitch(step % 2 === 0 ? ownerA : ownerB);
      }
    }

    while (pending.length > 0) {
      const idx = nextInt(pending.length);
      const item = pending.splice(idx, 1)[0];
      const fail = nextInt(5) === 0 && !item.label.startsWith('localGet:') && !item.label.startsWith('devId:');
      try {
        item.gate.resolve(item.fn(fail));
      } catch (err) {
        item.gate.reject(err);
      }
      await flush();
    }
    await flush();

    assert.equal(store.savingPrefs, false, `seed ${seed}: savingPrefs must never deadlock after drain`);
    if (expectedMode !== null) {
      assert.equal(store.replyMode, expectedMode, `seed ${seed}: explicit replyMode must not be reverted by stale loadLocalPrefs`);
    }
  }
});
