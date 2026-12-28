import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const mock = {
  enabled: false,
  sharedCalls: [],
  deletedCalls: [],
  prefGetHook: null,
  prefOpenHook: null,
  shareHook: null,
  deleteHook: null
};
globalThis.__xiaoyiSuggestionsRaceTest = mock;
globalThis.canIUse = () => true;

const kits = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.ArkData', `
    const m = globalThis.__xiaoyiSuggestionsRaceTest;
    export const preferences = {
      async getPreferences() {
        if (m.prefOpenHook) await m.prefOpenHook();
        return {
          async get(_k, fallback) {
            const val = m.enabled;
            if (m.prefGetHook) await m.prefGetHook();
            return val === undefined ? fallback : val;
          },
          async put(_k, v) { m.enabled = v; },
          async flush() {}
        };
      }
    };
  `],
  ['@kit.IntentsKit', `
    const m = globalThis.__xiaoyiSuggestionsRaceTest;
    export const insightIntent = {
      async shareIntent(_ctx, items) {
        if (m.shareHook) await m.shareHook(items);
        m.sharedCalls.push(items);
      },
      async deleteIntent(_ctx, name) {
        if (m.deleteHook) await m.deleteHook(name);
        m.deletedCalls.push(name);
      }
    };
  `]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (kits.has(specifier)) return { url: 'xy-sug-race:' + specifier, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      for (const ext of ['.ts', '.ets']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('xy-sug-race:')) {
      return { format: 'module', shortCircuit: true, source: kits.get(url.slice(12)) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '')
        .replace(/\bSuggestionSeed,\s*/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { IntentSuggestionsService } = await import('../entry/src/main/ets/xiaoyi/IntentSuggestionsService.ets');

function createDeferred() {
  let resolve;
  const promise = new Promise((res) => { resolve = res; });
  return { promise, resolve };
}

function flushMicrotasks() {
  return new Promise((resolve) => setImmediate(resolve));
}

function resetMock() {
  IntentSuggestionsService.resetSchedule();
  mock.enabled = false;
  mock.sharedCalls = [];
  mock.deletedCalls = [];
  mock.prefGetHook = null;
  mock.prefOpenHook = null;
  mock.shareHook = null;
  mock.deleteHook = null;
}

test('reverting counts back to lastSignature during an in-flight share fences stale counts and reschedules current counts', async () => {
  resetMock();
  const ctx = {};
  mock.enabled = true;

  // Initial publish of (1, 0) sets lastSignature to '1:0'.
  IntentSuggestionsService.scheduleStatusShare(ctx, 1, 0, 0);
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(mock.sharedCalls.length, 1);

  // Count jumps to (2, 0) and enters isEnabled() -> pref read pauses while in flight.
  const entered = createDeferred();
  const release = createDeferred();
  mock.prefGetHook = async () => {
    mock.prefGetHook = null;
    entered.resolve();
    await release.promise;
  };
  IntentSuggestionsService.scheduleStatusShare(ctx, 2, 0, 0);
  await entered.promise;

  // While (2, 0) is in flight, count reverts to (1, 0) which equals lastSignature.
  IntentSuggestionsService.scheduleStatusShare(ctx, 1, 0, 0);

  // Release the stale (2, 0) flight and let timers settle.
  release.resolve();
  await new Promise((r) => setTimeout(r, 20));

  // Stale (2, 0) must be fenced, and the latest (1, 0) update must win.
  assert.equal(mock.sharedCalls.length, 2, 'reverted counts must fence stale in-flight (2, 0) and publish (1, 0)');
  const lastTitles = mock.sharedCalls[mock.sharedCalls.length - 1].map((i) => i.intentEntityInfo.title).join(' ');
  assert.ok(!lastTitles.includes('2'), `expected reverted (1, 0) rather than stale (2, 0), got: ${lastTitles}`);
});

test('setEnabled(false) fences in-flight shareStatusSuggestions before preferences persistence resolves', async () => {
  resetMock();
  const ctx = {};
  mock.enabled = true;

  const enteredSharePref = createDeferred();
  const releaseSharePref = createDeferred();
  mock.prefGetHook = async () => {
    mock.prefGetHook = null;
    enteredSharePref.resolve();
    await releaseSharePref.promise;
  };

  IntentSuggestionsService.scheduleStatusShare(ctx, 3, 1, 0);
  await enteredSharePref.promise;

  // Pause setEnabled(false) inside preferences.getPreferences (before put/flush).
  const enteredDisableOpen = createDeferred();
  const releaseDisableOpen = createDeferred();
  mock.prefOpenHook = async () => {
    mock.prefOpenHook = null;
    enteredDisableOpen.resolve();
    await releaseDisableOpen.promise;
  };

  const disablePromise = IntentSuggestionsService.setEnabled(ctx, false);
  await enteredDisableOpen.promise;

  // Resume the in-flight shareStatusSuggestions while setEnabled(false) is still persisting.
  releaseSharePref.resolve();
  await flushMicrotasks();
  await flushMicrotasks();

  assert.equal(
    mock.sharedCalls.length,
    0,
    'in-flight shareStatusSuggestions must not call shareIntent after setEnabled(false) begins'
  );

  releaseDisableOpen.resolve();
  assert.equal(await disablePromise, true);
});

test('re-enabling suggestions during clearAll stops stale deleteIntent loop and prevents stale disable write', async () => {
  resetMock();
  const ctx = {};
  mock.enabled = true;

  // Pause clearAll on the very first deleteIntent call.
  const firstDeleteEntered = createDeferred();
  const releaseFirstDelete = createDeferred();
  let deleteCallsBeforeRelease = 0;
  mock.deleteHook = async () => {
    deleteCallsBeforeRelease++;
    if (deleteCallsBeforeRelease === 1) {
      firstDeleteEntered.resolve();
      await releaseFirstDelete.promise;
    }
  };

  const disablePromise = IntentSuggestionsService.setEnabled(ctx, false);
  await firstDeleteEntered.promise;

  // User re-enables suggestions while the earlier clearAll loop is still paused on catalog[0].
  assert.equal(await IntentSuggestionsService.setEnabled(ctx, true), true);
  assert.equal(mock.enabled, true);

  // Release the paused deleteIntent from the superseded clearAll.
  releaseFirstDelete.resolve();
  await disablePromise;

  assert.equal(
    mock.deletedCalls.length,
    1,
    `superseded clearAll must stop deleting remaining intents after re-enable (deleted ${mock.deletedCalls.length})`
  );
  assert.equal(mock.enabled, true, 'superseded setEnabled(false) must leave enabled preference true');
});

test('slower setEnabled(false) does not overwrite newer setEnabled(true), while status sync does not cancel setEnabled(true)', async () => {
  resetMock();
  const ctx = {};
  mock.enabled = true;

  const firstOpenEntered = createDeferred();
  const releaseFirstOpen = createDeferred();
  let opens = 0;
  mock.prefOpenHook = async () => {
    opens++;
    if (opens === 1) {
      firstOpenEntered.resolve();
      await releaseFirstOpen.promise;
    }
  };

  const staleDisable = IntentSuggestionsService.setEnabled(ctx, false);
  await firstOpenEntered.promise;

  // User immediately toggles back ON while a live status event also arrives.
  const enablePromise = IntentSuggestionsService.setEnabled(ctx, true);
  IntentSuggestionsService.scheduleStatusShare(ctx, 1, 0, 50);
  assert.equal(await enablePromise, true, 'concurrent scheduleStatusShare must not cancel setEnabled(true)');

  releaseFirstOpen.resolve();
  assert.equal(await staleDisable, false, 'superseded setEnabled(false) must abort');
  assert.equal(mock.enabled, true, 'stale setEnabled(false) must not overwrite enabled preference back to false');
  assert.equal(mock.deletedCalls.length, 0, 'stale setEnabled(false) must not run clearAll');
  IntentSuggestionsService.resetSchedule();
});
