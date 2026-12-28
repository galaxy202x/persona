import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.ArkData', `
    export const relationalStore = { SecurityLevel: { S3: 3 } };
    export const preferences = {
      async getPreferences() {
        const data = new Map();
        return {
          getAllSync() { return Object.fromEntries(data.entries()); },
          putSync(k, v) { data.set(k, v); },
          deleteSync(k) { data.delete(k); },
          async flush() {}
        };
      }
    };
  `],
  ['@kit.BasicServicesKit', 'export {};'],
  ['@kit.DataAugmentationKit', 'export const localChatModel = {}; export const retrieval = { ChannelType: { INVERTED_INDEX_DATABASE: 0 }, Operator: { OP_EQ: 0 } };'],
  ['@kit.CoreVisionKit', 'export const textSearchImage = {};'],
  ['./IndexedArchiveStore', 'export const ARCHIVE_DB_NAME = "archive.db";']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'local-ai-timeout-stub:' + specifier, shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('local-ai-timeout-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('local-ai-timeout-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const {
  LocalAiBridge,
  setLocalAiAdaptersForTest,
  setLocalAiCapabilityProbeForTest
} = await import('../entry/src/main/ets/platform/LocalAiBridge.ets');

test('vision_insert_timeout resolving late after purgeHub deletes the purged image from CoreVisionKit', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const insertEntered = Promise.withResolvers();
  const insertDeferred = Promise.withResolvers();
  const visionStore = new Set();

  setLocalAiCapabilityProbeForTest((cap) => cap === 'SystemCapability.AI.Vision.VisionBase');
  setLocalAiAdaptersForTest({
    textSearchImage: {
      async init() { return true; },
      async insertImage(imagePath, scope) {
        insertEntered.resolve();
        const ok = await insertDeferred.promise;
        if (ok) visionStore.add(`${scope}::${imagePath}`);
        return ok;
      },
      async search() { return []; },
      async deleteImage(imagePath, scope) {
        visionStore.delete(`${scope}::${imagePath}`);
        return true;
      },
      async release() { return true; }
    }
  });

  t.after(() => {
    setLocalAiAdaptersForTest(undefined);
    setLocalAiCapabilityProbeForTest(undefined);
  });

  const bridge = new LocalAiBridge();
  const indexPromise = bridge.indexImage('hub-a', 'mgr-1', {
    imagePath: '/cache/secret-a.png',
    sessionId: 's1',
    machineId: 'm1',
    itemId: 'i1',
    title: 'Secret chart',
    caption: 'Q4 revenue'
  });

  await insertEntered.promise;

  // Trigger vision_insert_timeout (8000ms) while native insertImage is still in flight.
  t.mock.timers.tick(8000);
  await indexPromise;

  // User forgets hub-a before the slow native insertImage finishes.
  await bridge.purgeHub('hub-a');

  // Slow native insertImage now completes and writes into CoreVisionKit.
  insertDeferred.resolve(true);
  for (let i = 0; i < 6; i++) await Promise.resolve();

  assert.equal(
    visionStore.size,
    0,
    'late-resolving vision insert for a purged hub must be deleted from CoreVisionKit'
  );
  await bridge.release();
});

test('vision_init_timeout resolving late after release() releases the CoreVisionKit engine', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const initEntered = Promise.withResolvers();
  const initDeferred = Promise.withResolvers();
  let releaseCalls = 0;

  setLocalAiCapabilityProbeForTest((cap) => cap === 'SystemCapability.AI.Vision.VisionBase');
  setLocalAiAdaptersForTest({
    textSearchImage: {
      init: () => {
        initEntered.resolve();
        return initDeferred.promise;
      },
      async insertImage() { return true; },
      async search() { return []; },
      async deleteImage() { return true; },
      async release() { releaseCalls++; return true; }
    }
  });

  t.after(() => {
    setLocalAiAdaptersForTest(undefined);
    setLocalAiCapabilityProbeForTest(undefined);
  });

  const bridge = new LocalAiBridge();
  const searchPromise = bridge.searchImages('hub-a', 'mgr-1', 'diagram');
  await initEntered.promise;

  t.mock.timers.tick(8000);
  const hits = await searchPromise;
  assert.deepEqual(hits, []);

  // Bridge is released while native init() is still pending.
  await bridge.release();
  assert.equal(releaseCalls, 0);

  // Native init() finally succeeds after release().
  initDeferred.resolve(true);
  for (let i = 0; i < 4; i++) await Promise.resolve();

  assert.equal(releaseCalls, 1, 'late-initialized CoreVisionKit engine must be released after bridge.release()');
});

test('vision_init_timeout resolving late before release() tracks initialized state so release() cleans up', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const initEntered = Promise.withResolvers();
  const initDeferred = Promise.withResolvers();
  let releaseCalls = 0;

  setLocalAiCapabilityProbeForTest((cap) => cap === 'SystemCapability.AI.Vision.VisionBase');
  setLocalAiAdaptersForTest({
    textSearchImage: {
      init: () => {
        initEntered.resolve();
        return initDeferred.promise;
      },
      async insertImage() { return true; },
      async search() { return []; },
      async deleteImage() { return true; },
      async release() { releaseCalls++; return true; }
    }
  });

  t.after(() => {
    setLocalAiAdaptersForTest(undefined);
    setLocalAiCapabilityProbeForTest(undefined);
  });

  const bridge = new LocalAiBridge();
  const searchPromise = bridge.searchImages('hub-a', 'mgr-1', 'diagram');
  await initEntered.promise;

  t.mock.timers.tick(8000);
  await searchPromise;

  // Native init() finishes late before teardown.
  initDeferred.resolve(true);
  for (let i = 0; i < 4; i++) await Promise.resolve();

  await bridge.release();
  assert.equal(releaseCalls, 1, 'release() must call textSearchImage.release() when late init succeeded');
});
