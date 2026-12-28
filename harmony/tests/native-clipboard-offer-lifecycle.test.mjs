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

let changeCount = 1;
let getDataImpl = null;
let detectPatternsImpl = null;
let getMimeTypesImpl = null;
let hasDataSyncImpl = () => true;
let getPrefsImpl = null;
let flushImpl = null;
const storeMap = new Map();

globalThis.canIUse = () => true;

const hooks = {
  reset() {
    changeCount = 1;
    storeMap.clear();
    hasDataSyncImpl = () => true;
    getMimeTypesImpl = () => ['text/plain'];
    detectPatternsImpl = async () => [0];
    getDataImpl = async () => ({
      getPrimaryMimeType: () => 'text/plain',
      getPrimaryText: () => 'https://example.com'
    });
    flushImpl = async () => {};
    getPrefsImpl = async () => ({
      getSync: (k, d) => (storeMap.has(k) ? storeMap.get(k) : d),
      putSync: (k, v) => { storeMap.set(k, v); },
      flush: () => flushImpl()
    });
  },
  setChangeCount(n) { changeCount = n; },
  getChangeCount: () => changeCount,
  setGetData(fn) { getDataImpl = fn; },
  setDetectPatterns(fn) { detectPatternsImpl = fn; },
  setGetMimeTypes(fn) { getMimeTypesImpl = fn; },
  setHasDataSync(fn) { hasDataSyncImpl = fn; },
  setGetPrefs(fn) { getPrefsImpl = fn; },
  setFlush(fn) { flushImpl = fn; },
  getPrefs: () => getPrefsImpl(),
  getData: () => getDataImpl(),
  detectPatterns: (w) => detectPatternsImpl(w),
  getMimeTypes: () => getMimeTypesImpl(),
  hasDataSync: () => hasDataSyncImpl(),
  storeMap
};
globalThis.__clipLcHooks = hooks;

const stubs = new Map([
  ['@kit.AbilityKit', 'export {};'],
  ['@kit.ArkData', `export const preferences = {
    getPreferences: () => globalThis.__clipLcHooks.getPrefs()
  };`],
  ['@kit.BasicServicesKit', `export const pasteboard = {
    Pattern: { URL: 0, HTTP_URL: 1, EMAIL_ADDRESS: 2, NUMBER: 3, FLIGHT_NUMBER: 4 },
    getSystemPasteboard: () => ({
      getChangeCount: () => globalThis.__clipLcHooks.getChangeCount(),
      hasDataSync: () => globalThis.__clipLcHooks.hasDataSync(),
      getMimeTypes: () => globalThis.__clipLcHooks.getMimeTypes(),
      detectPatterns: (w) => globalThis.__clipLcHooks.detectPatterns(w),
      getData: () => globalThis.__clipLcHooks.getData()
    })
  };`],
  ['../models/Wire', `export const Wire = {
    text: (o, k) => (o && typeof o[k] === 'string' ? o[k] : ''),
    bool: (o, k) => Boolean(o && o[k]),
    object: (o, k) => (o && typeof o[k] === 'object' && o[k] ? o[k] : {}),
    payload: (keys, vals) => {
      const out = {};
      for (let i = 0; i < keys.length; i++) out[keys[i]] = vals[i];
      return out;
    }
  };
  export class ResourceRow {}`]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'clip-lc-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('clip-lc-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('clip-lc-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { NativeClipboardOfferWatcher } = await import('../entry/src/main/ets/platform/NativeClipboardOffer.ets');

function makeModel(machineId = 'mac-a', callImpl) {
  let gen = 1;
  let scope = '["hub-1","personal"]';
  const profile = { id: 'hub-1' };
  const calls = [];
  const repoObj = {
    async call(path, method, body, idempotencyKey, admit) {
      calls.push({ path, method, body, idempotencyKey, admit });
      if (callImpl) return callImpl({ path, method, body, idempotencyKey, admit });
      return {};
    }
  };
  return {
    connected: true,
    demo: false,
    profile,
    machines: [
      {
        id: machineId,
        title: 'Work Mac',
        state: 'online',
        data: () => ({ id: machineId, name: 'Work Mac', path: machineId, online: true, clipboard: { usable: true } })
      }
    ],
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    repo: () => repoObj,
    calls,
    switchHub(nextId, nextScope) {
      gen++;
      profile.id = nextId;
      scope = nextScope;
    }
  };
}

test('readInlinePasteOnTap rejects TOCTOU clipboard mutation before tap and during OS consent getData()', async () => {
  hooks.reset();
  const watcher = new NativeClipboardOfferWatcher();

  // Case 1: Inline prompt shown for changeCount 10, then password copied (changeCount 11) right before tap.
  hooks.setChangeCount(10);
  await watcher.refreshInlineMetadata();
  assert.equal(watcher.inlineKind, 'text');
  assert.equal(watcher.inlineChangeCount, 10);

  let getDataCalls = 0;
  hooks.setChangeCount(11);
  hooks.setGetData(async () => {
    getDataCalls++;
    return {
      getPrimaryMimeType: () => 'text/plain',
      getPrimaryText: () => 'secret-password-before-tap'
    };
  });

  const beforeTapRes = await watcher.readInlinePasteOnTap();
  assert.equal(beforeTapRes.text, '', 'must not paste secret copied between inline prompt render and tap');
  assert.equal(getDataCalls, 0, 'must not even invoke getData when changeCount already mutated');

  // Case 2: changeCount matches at tap (12), then mutates to 13 while OS consent prompt awaits getData().
  hooks.setChangeCount(12);
  await watcher.refreshInlineMetadata();
  assert.equal(watcher.inlineKind, 'text');
  let pixelMapExtracted = false;
  hooks.setGetData(async () => {
    hooks.setChangeCount(13);
    return {
      getPrimaryMimeType: () => 'text/plain',
      getPrimaryText: () => 'secret-otp-during-consent',
      getPrimaryPixelMap: () => { pixelMapExtracted = true; return { id: 'leaked-pm' }; }
    };
  });

  const midConsentRes = await watcher.readInlinePasteOnTap();
  assert.equal(midConsentRes.text, '', 'must not return secret copied while consent dialog was open');
  assert.equal(midConsentRes.pixelMap, undefined);
  assert.equal(pixelMapExtracted, false, 'must not extract PixelMap after changeCount mutated');
});

test('onBackground during onForeground initialize() or persistSeen() prevents publishing activeOffer while backgrounded', async () => {
  // Case A: onBackground() happens while onForeground() is awaiting initialize().
  hooks.reset();
  hooks.storeMap.set('clipboard.offerOnReturn', true);
  hooks.storeMap.set('clipboard.seenChangeCount', 5);
  hooks.setChangeCount(5);

  const initDef = deferred();
  let initEntered = false;
  hooks.setGetPrefs(async () => {
    if (!initEntered) {
      initEntered = true;
      await initDef.promise;
    }
    return {
      getSync: (k, d) => (hooks.storeMap.has(k) ? hooks.storeMap.get(k) : d),
      putSync: (k, v) => { hooks.storeMap.set(k, v); },
      flush: async () => {}
    };
  });

  const watcherA = new NativeClipboardOfferWatcher();
  const model = makeModel('mac-a');
  const fgPromise = watcherA.onForeground({}, model);
  await Promise.resolve();
  assert.equal(initEntered, true);

  // User switches app to background while initialize() is awaiting preferences, then copies a URL in another app.
  watcherA.onBackground();
  hooks.setChangeCount(6);
  initDef.resolve();
  await fgPromise;

  assert.equal(watcherA.activeOffer, undefined, 'must not publish activeOffer after backgrounding during initialize()');

  // Case B: onBackground() happens while onForeground() is awaiting persistSeen().
  hooks.reset();
  const watcherB = new NativeClipboardOfferWatcher();
  const ctx = {};
  await watcherB.initialize(ctx);
  await watcherB.setEnabled(ctx, true);
  hooks.setChangeCount(10);
  watcherB.onBackground();
  hooks.setChangeCount(11);
  watcherB.inlineComposerFocused = true;

  let detectCalls = 0;
  hooks.setDetectPatterns(async () => {
    detectCalls++;
    return [0];
  });
  const flushDef = deferred();
  hooks.setFlush(() => flushDef.promise);

  const fgB = watcherB.onForeground(ctx, model);
  await Promise.resolve();
  await Promise.resolve();
  watcherB.onBackground();
  flushDef.resolve();
  await fgB;

  assert.equal(watcherB.activeOffer, undefined, 'must not publish activeOffer after backgrounding during persistSeen()');
  assert.equal(detectCalls, 0, 'must not call detectPatterns() after backgrounding during persistSeen()');
});

test('setEnabled toggle or dismiss during in-flight detectPatterns() fences stale foreground offer', async () => {
  hooks.reset();
  const watcher = new NativeClipboardOfferWatcher();
  const ctx = {};
  const model = makeModel('mac-a');
  await watcher.initialize(ctx);
  await watcher.setEnabled(ctx, true);
  hooks.setChangeCount(20);
  watcher.onBackground();
  hooks.setChangeCount(21);

  const detectDef = deferred();
  const detectStarted = deferred();
  hooks.setDetectPatterns(async () => {
    detectStarted.resolve();
    await detectDef.promise;
    return [0];
  });

  const fgPromise = watcher.onForeground(ctx, model);
  await detectStarted.promise;

  // User disables and re-enables clipboard offer while detectPatterns() is in flight.
  await watcher.setEnabled(ctx, false);
  await watcher.setEnabled(ctx, true);
  detectDef.resolve();
  await fgPromise;

  assert.equal(
    watcher.activeOffer,
    undefined,
    'stale detectPatterns() from before setEnabled toggle must not revive offer'
  );
});

test('sendOfferToMachine passes an admit predicate to repo.call and skips persisting lastMachinePath after Hub switch mid-PUT', async () => {
  hooks.reset();
  const watcher = new NativeClipboardOfferWatcher();
  const ctx = {};
  const putDef = deferred();
  const putStarted = deferred();
  const model = makeModel('mac-a', async () => {
    putStarted.resolve();
    await putDef.promise;
    return {};
  });

  await watcher.initialize(ctx);
  await watcher.setEnabled(ctx, true);
  hooks.setChangeCount(40);
  watcher.onBackground();
  hooks.setChangeCount(41);
  await watcher.onForeground(ctx, model);
  assert.ok(watcher.activeOffer);

  const sendP = watcher.sendOfferToMachine(model);
  await putStarted.promise;

  assert.equal(model.calls.length, 1);
  assert.equal(typeof model.calls[0].admit, 'function', 'repo.call must receive an admit predicate');
  assert.equal(model.calls[0].admit(), true, 'admit must return true while original Hub owns connection');

  // Switch Hub while PUT is in flight.
  model.switchHub('hub-2', '["hub-2","personal"]');
  assert.equal(model.calls[0].admit(), false, 'admit must return false once Hub switched');

  putDef.resolve();
  const ok = await sendP;
  assert.equal(ok, false, 'sendOfferToMachine must return false when ownership dropped during PUT');
  assert.equal(hooks.storeMap.get('clipboard.lastMachine'), undefined, 'must not persist stale Hub machine path after Hub switch');
});

test('deterministic 50-seed interleaving: foreground/background/toggle/inline TOCTOU never leaks secrets or shows offers while away', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    hooks.reset();
    const rand = makeRng(seed);
    const pending = [];
    let draining = false;
    let isAway = true;

    const enqueueGate = (kind) => {
      if (draining) return Promise.resolve();
      const d = deferred();
      pending.push({ kind, d });
      return d.promise;
    };

    const ctx = {};
    const model = makeModel('mac-seed', async () => {
      await enqueueGate('put');
      return {};
    });
    const watcher = new NativeClipboardOfferWatcher();
    await watcher.initialize(ctx);
    await watcher.setEnabled(ctx, true);

    hooks.setFlush(() => enqueueGate('flush'));
    hooks.setDetectPatterns(async () => {
      await enqueueGate('detect');
      return [0];
    });
    hooks.setGetData(async () => {
      const capturedAtStart = hooks.getChangeCount();
      await enqueueGate('getData');
      const nowC = hooks.getChangeCount();
      return {
        getPrimaryMimeType: () => 'text/plain',
        getPrimaryText: () => (nowC === capturedAtStart ? `ok-${capturedAtStart}` : `SECRET-${nowC}`)
      };
    });

    const ops = [];
    let leakedSecret = false;

    for (let step = 0; step < 30; step++) {
      const r = rand();
      if (r < 0.16) {
        hooks.setChangeCount(hooks.getChangeCount() + 1);
      } else if (r < 0.30) {
        isAway = false;
        ops.push(watcher.onForeground(ctx, model));
      } else if (r < 0.44) {
        isAway = true;
        watcher.onBackground();
        assert.equal(watcher.activeOffer, undefined, `seed ${seed}: onBackground must clear activeOffer`);
      } else if (r < 0.54) {
        ops.push(watcher.setEnabled(ctx, rand() < 0.5));
      } else if (r < 0.62) {
        watcher.dismiss();
      } else if (r < 0.72) {
        ops.push(watcher.refreshInlineMetadata());
      } else if (r < 0.80) {
        ops.push(
          watcher.readInlinePasteOnTap().then((res) => {
            if (res.text.startsWith('SECRET-')) leakedSecret = true;
          })
        );
      } else if (r < 0.86) {
        ops.push(watcher.sendOfferToMachine(model));
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const [item] = pending.splice(idx, 1);
        item.d.resolve();
        await Promise.resolve();
        await Promise.resolve();
        if (isAway) {
          assert.equal(watcher.activeOffer, undefined, `seed ${seed}: activeOffer must never appear while backgrounded`);
        }
      }
    }

    draining = true;
    isAway = true;
    watcher.onBackground();
    while (pending.length > 0) {
      pending.shift().d.resolve();
      await Promise.resolve();
      await Promise.resolve();
    }
    await Promise.allSettled(ops);
    await Promise.resolve();

    assert.equal(leakedSecret, false, `seed ${seed}: TOCTOU secret must never be returned by readInlinePasteOnTap`);
    assert.equal(watcher.activeOffer, undefined, `seed ${seed}: activeOffer must stay undefined while backgrounded`);
    assert.equal(watcher.busy, false, `seed ${seed}: busy must never wedge`);
  }
});
