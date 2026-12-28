import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../platform/LocalStore') return { url: 'rtpr-stub:local-store', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'rtpr-stub:transport', shortCircuit: true };
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'rtpr-stub:kit', shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'rtpr-stub:local-store') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class LocalStore {
            data = new Map();
            async get(k) { return this.data.get(k) || ''; }
            async put(k, v) { this.data.set(k, v); }
          }
        `
      };
    }
    if (url === 'rtpr-stub:transport') {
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
    if (url === 'rtpr-stub:kit') {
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
const { LocalStore } = await import('rtpr-stub:local-store');
const { HttpFailure } = await import('rtpr-stub:transport');

test('stale fetchRemotePrefs response does not overwrite a newer saveRemotePrefs or newer fetchRemotePrefs', async () => {
  const store = new ReplyTranslationStore();
  const local = new LocalStore();

  let resolveOldGet;
  let get1Started;
  const oldGetGate = new Promise((resolve) => { resolveOldGet = resolve; });
  const get1InFlight = new Promise((resolve) => { get1Started = resolve; });
  let getCount = 0;

  const owner = new ReplyTranslationOwner(
    'scope-1',
    async (_path, method, body) => {
      if (method === 'GET') {
        getCount++;
        if (getCount === 1) {
          get1Started();
          await oldGetGate;
          return { translate: { enabled: false, target: 'zh-CN', mail: true } };
        }
        return { translate: { enabled: true, target: 'ja', mail: false } };
      }
      return body;
    },
    async () => 'dev-1'
  );

  // 1. Start GET #1 (slow), wait until its HTTP request is in flight, then save new prefs.
  const slowGet = store.fetchRemotePrefs(owner);
  await get1InFlight;
  const saved = await store.saveRemotePrefs(owner, local, { enabled: true, target: 'en', mail: false });
  assert.equal(saved, true);
  assert.deepEqual(store.prefs, { enabled: true, target: 'en', mail: false });

  // Stale GET #1 resolves afterwards and must NOT overwrite the saved prefs.
  resolveOldGet();
  await slowGet;
  assert.deepEqual(store.prefs, { enabled: true, target: 'en', mail: false });

  // 2. Two overlapping GETs: wait until GET A is in flight, then run GET B, then resolve GET A.
  let resolveGetA;
  let getAStarted;
  const getAGate = new Promise((resolve) => { resolveGetA = resolve; });
  const getAInFlight = new Promise((resolve) => { getAStarted = resolve; });
  let secondPhaseCount = 0;
  const owner2 = new ReplyTranslationOwner(
    'scope-1',
    async () => {
      secondPhaseCount++;
      if (secondPhaseCount === 1) {
        getAStarted();
        await getAGate;
        return { translate: { enabled: false, target: 'zh-CN', mail: true } };
      }
      return { translate: { enabled: true, target: 'fr', mail: true } };
    },
    async () => 'dev-1'
  );
  const getA = store.fetchRemotePrefs(owner2);
  await getAInFlight;
  const getB = store.fetchRemotePrefs(owner2);
  await getB;
  assert.deepEqual(store.prefs, { enabled: true, target: 'fr', mail: true });
  resolveGetA();
  await getA;
  assert.deepEqual(store.prefs, { enabled: true, target: 'fr', mail: true });
});

test('overlapping failed saveRemotePrefs calls revert to the last confirmed state instead of an unconfirmed optimistic write', async () => {
  const store = new ReplyTranslationStore();
  const local = new LocalStore();
  await local.put('device:translate.prefs', JSON.stringify({ enabled: false, target: 'zh-Hans', mail: true }));
  await store.loadLocalPrefs(local);
  assert.deepEqual(store.prefs, { enabled: false, target: 'zh-Hans', mail: true });

  let rejectFirst;
  let rejectSecond;
  let putCount = 0;
  const owner = new ReplyTranslationOwner(
    'scope-1',
    async () => {
      putCount++;
      if (putCount === 1) {
        return new Promise((_resolve, reject) => { rejectFirst = reject; });
      }
      return new Promise((_resolve, reject) => { rejectSecond = reject; });
    },
    async () => 'dev-1'
  );

  // User rapidly toggles enabled -> true, then target -> 'en', and both PUTs fail.
  const first = store.saveRemotePrefs(owner, local, { enabled: true, target: 'zh-Hans', mail: true });
  const second = store.saveRemotePrefs(owner, local, { enabled: true, target: 'en', mail: true });
  await Promise.resolve();
  await Promise.resolve();

  rejectFirst(new HttpFailure(503, 'hub_unavailable'));
  rejectSecond(new HttpFailure(503, 'hub_unavailable'));
  const [ok1, ok2] = await Promise.all([first, second]);
  assert.equal(ok1, false);
  assert.equal(ok2, false);
  assert.deepEqual(
    store.prefs,
    { enabled: false, target: 'zh-Hans', mail: true },
    'prefs must revert to the last confirmed value rather than the failed first optimistic state'
  );
  assert.equal(store.savingPrefs, false);
});

test('a switched-off translation is read once a minute per scope, noted from a refusal, and forgotten on reset', async () => {
  const store = new ReplyTranslationStore();
  const calls = [];
  let disabled = true;
  const owner = new ReplyTranslationOwner('scope-off', async (path, method) => {
    calls.push([method, path]);
    if (method === 'POST') throw new HttpFailure(409, 'model_switched_off', false, false, 'Translation is switched off.');
    return { purpose: disabled ? { id: 'translate', can_disable: true, disabled: true } : { id: 'translate', can_disable: true } };
  }, async () => 'dev-1');
  assert.equal(store.isSwitchedOff('scope-off'), false);
  await store.readSwitch(owner);
  await store.readSwitch(owner);
  assert.equal(store.isSwitchedOff('scope-off'), true);
  assert.equal(store.isSwitchedOff('another-scope'), false);
  assert.deepEqual(calls, [['GET', '/api/v1/model-config/purposes/translate']]);

  store.resetAll();
  disabled = false;
  await store.readSwitch(owner);
  assert.equal(store.isSwitchedOff('scope-off'), false);
  // Switched off meanwhile: the press is refused in the hub's words, and nothing offers another.
  const entry = store.toggle(owner, 'row-1', 'Hello there', 'zh-Hans');
  for (let i = 0; i < 50 && entry.phase !== 'failed'; i++) await new Promise((resolve) => setImmediate(resolve));
  assert.equal(entry.error, 'Translation is switched off.');
  assert.equal(store.isSwitchedOff('scope-off'), true);
});

test('a hub that does not answer leaves translation offered and is asked again', async () => {
  const store = new ReplyTranslationStore();
  let asked = 0;
  const owner = new ReplyTranslationOwner('scope-old', async () => { asked++; throw new HttpFailure(404, 'not_found'); }, async () => 'dev-1');
  await store.readSwitch(owner);
  await store.readSwitch(owner);
  assert.equal(asked, 2);
  assert.equal(store.isSwitchedOff('scope-old'), false);
});

test('in-flight saveRemotePrefs resolving or failing after resetAll does not overwrite Hub B prefs or stick savingPrefs', async () => {
  const store = new ReplyTranslationStore();
  const local = new LocalStore();

  let putAStarted;
  let releasePutA;
  const putAInFlight = new Promise((resolve) => { putAStarted = resolve; });
  const putAGate = new Promise((resolve) => { releasePutA = resolve; });

  const ownerA = new ReplyTranslationOwner(
    'hub-a',
    async (_path, method) => {
      if (method === 'PUT') {
        putAStarted();
        await putAGate;
        return { translate: { enabled: true, target: 'en', mail: false } };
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

  // Hub A starts saving prefs; before PUT completes, user switches Hubs (resetAll + fetchRemotePrefs for Hub B).
  const saveA = store.saveRemotePrefs(ownerA, local, { enabled: true, target: 'en', mail: false });
  await putAInFlight;
  assert.equal(store.savingPrefs, true);

  store.resetAll();
  assert.equal(store.savingPrefs, false, 'resetAll must clear in-flight savingPrefs indicator');

  await store.fetchRemotePrefs(ownerB);
  assert.deepEqual(store.prefs, { enabled: false, target: 'ja', mail: true });

  // Hub A's stale PUT resolves late — must NOT clobber Hub B's prefs or LocalStore!
  releasePutA();
  const okA = await saveA;
  assert.equal(okA, false, 'stale Hub A save after resetAll must return false');
  assert.deepEqual(
    store.prefs,
    { enabled: false, target: 'ja', mail: true },
    'stale Hub A saveRemotePrefs must not overwrite Hub B prefs'
  );
  assert.equal(await local.get('device:translate.prefs'), '', 'stale Hub A save must not persist into LocalStore after resetAll');

  // Same for a stale PUT that rejects after resetAll + Hub B fetch.
  let putA2Started;
  let rejectPutA2;
  const putA2InFlight = new Promise((resolve) => { putA2Started = resolve; });
  const putA2Gate = new Promise((_resolve, reject) => { rejectPutA2 = reject; });
  const ownerA2 = new ReplyTranslationOwner(
    'hub-a',
    async () => {
      putA2Started();
      return await putA2Gate;
    },
    async () => 'dev-a'
  );

  const saveA2 = store.saveRemotePrefs(ownerA2, local, { enabled: true, target: 'fr', mail: false });
  await putA2InFlight;
  store.resetAll();
  await store.fetchRemotePrefs(ownerB);
  rejectPutA2(new HttpFailure(503, 'hub_unavailable'));
  assert.equal(await saveA2, false);
  assert.deepEqual(store.prefs, { enabled: false, target: 'ja', mail: true }, 'stale Hub A save failure must not revert Hub B prefs');
  assert.equal(store.prefsError, '', 'stale Hub A save failure must not surface error on Hub B');
});

test('in-flight readSwitch resolving after resetAll does not re-mark scope switched off', async () => {
  const store = new ReplyTranslationStore();
  let getStarted;
  let releaseGet;
  const getInFlight = new Promise((resolve) => { getStarted = resolve; });
  const getGate = new Promise((resolve) => { releaseGet = resolve; });

  const owner = new ReplyTranslationOwner(
    'scope-stale',
    async () => {
      getStarted();
      await getGate;
      return { purpose: { id: 'translate', can_disable: true, disabled: true } };
    },
    async () => 'dev-1'
  );

  const reading = store.readSwitch(owner);
  await getInFlight;

  store.resetAll();
  releaseGet();
  await reading;

  assert.equal(store.isSwitchedOff('scope-stale'), false, 'stale readSwitch resolving after resetAll must not mark scope switched off');
});
