import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const mock = {
  enabled: false,
  sharedCalls: [],
  deletedCalls: [],
  prefGetHook: null,
  shareHook: null
};
globalThis.__xiaoyiSuggestionsTest = mock;
globalThis.canIUse = () => true;

const kits = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.ArkData', `
    const m = globalThis.__xiaoyiSuggestionsTest;
    export const preferences = {
      async getPreferences() {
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
    const m = globalThis.__xiaoyiSuggestionsTest;
    export const insightIntent = {
      async shareIntent(_ctx, items) {
        if (m.shareHook) await m.shareHook(items);
        m.sharedCalls.push(items);
      },
      async deleteIntent(_ctx, name) {
        m.deletedCalls.push(name);
      }
    };
  `]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (kits.has(specifier)) return { url: 'xy-sug:' + specifier, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      for (const ext of ['.ts', '.ets']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('xy-sug:')) {
      return { format: 'module', shortCircuit: true, source: kits.get(url.slice(7)) };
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

const flush = () => new Promise((resolve) => setTimeout(resolve, 15));

function resetMock() {
  IntentSuggestionsService.resetSchedule();
  mock.enabled = false;
  mock.sharedCalls = [];
  mock.deletedCalls = [];
  mock.prefGetHook = null;
  mock.shareHook = null;
}

test('enabling XiaoYi suggestions clears cached disabled signature so identical counts still share', async () => {
  resetMock();
  const ctx = {};

  // App runs status sync while suggestions are still disabled -> caches disabled signature 0:0.
  IntentSuggestionsService.scheduleStatusShare(ctx, 0, 0, 0);
  await flush();
  assert.equal(mock.sharedCalls.length, 0);

  // User opts in via settings -> subsequent sync with the same counts (0, 0) must share.
  assert.equal(await IntentSuggestionsService.setEnabled(ctx, true), true);
  IntentSuggestionsService.scheduleStatusShare(ctx, 0, 0, 0);
  await flush();
  assert.equal(
    mock.sharedCalls.length,
    1,
    'scheduleStatusShare after setEnabled(true) must not be suppressed by a prior disabled signature'
  );
});

test('clearAll during in-flight shareStatusSuggestions fences stale shareIntent and does not poison lastSignature', async () => {
  resetMock();
  const ctx = {};
  mock.enabled = true;

  let enteredGet;
  const enteredGetP = new Promise((resolve) => { enteredGet = resolve; });
  let releaseGet;
  const releaseGetP = new Promise((resolve) => { releaseGet = resolve; });

  mock.prefGetHook = async () => {
    mock.prefGetHook = null;
    enteredGet();
    await releaseGetP;
  };

  IntentSuggestionsService.scheduleStatusShare(ctx, 2, 1, 0);
  await enteredGetP;

  // User forgets the Hub (clearAll) while the previous shareStatusSuggestions is awaiting isEnabled().
  await IntentSuggestionsService.clearAll(ctx);
  assert.ok(mock.deletedCalls.length > 0);

  // Stale flight resumes after clearAll -> must NOT call shareIntent or write lastSignature.
  releaseGet();
  await flush();
  assert.equal(
    mock.sharedCalls.length,
    0,
    'in-flight shareStatusSuggestions must not call shareIntent after clearAll'
  );

  // After re-pairing a Hub with the same counts (2, 1), sharing must proceed normally.
  IntentSuggestionsService.scheduleStatusShare(ctx, 2, 1, 0);
  await flush();
  assert.equal(
    mock.sharedCalls.length,
    1,
    'stale flight must not poison lastSignature for subsequent scheduleStatusShare'
  );
});

test('clearAll during in-flight shareIntent does not write stale lastSignature after resolution', async () => {
  resetMock();
  const ctx = {};
  mock.enabled = true;

  let enteredShare;
  const enteredShareP = new Promise((resolve) => { enteredShare = resolve; });
  let releaseShare;
  const releaseShareP = new Promise((resolve) => { releaseShare = resolve; });

  mock.shareHook = async () => {
    mock.shareHook = null;
    enteredShare();
    await releaseShareP;
  };

  IntentSuggestionsService.scheduleStatusShare(ctx, 1, 0, 0);
  await enteredShareP;

  // Hub forget resets schedule while shareIntent IPC is already in flight.
  await IntentSuggestionsService.clearAll(ctx);
  releaseShare();
  await flush();
  assert.equal(mock.sharedCalls.length, 1);

  // Re-scheduling with (1, 0) must still publish because clearAll invalidated the previous run.
  IntentSuggestionsService.scheduleStatusShare(ctx, 1, 0, 0);
  await flush();
  assert.equal(
    mock.sharedCalls.length,
    2,
    'completion of pre-clearAll shareIntent must not suppress post-clearAll scheduleStatusShare'
  );
});
