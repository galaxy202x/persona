import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function tick() {
  return new Promise((resolve) => setTimeout(resolve, 0));
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

const sheetPath = new URL('../entry/src/main/ets/components/StarredMessagesSheet.ets', import.meta.url);

function createHarness() {
  const source = readFileSync(sheetPath, 'utf8');
  const start = source.indexOf('export struct StarredMessagesSheet');
  const end = source.indexOf('  @Builder searchBar()');
  assert.ok(start >= 0 && end > start, 'Failed to extract StarredMessagesSheet logic');
  const body = source
    .slice(start, end)
    .replace('export struct StarredMessagesSheet', 'class Sheet')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const verifyCalls = [];
  const startCalls = [];
  const stopCalls = [];
  const configureCalls = [];
  const openedStars = [];
  const haptics = [];
  const toasts = [];

  const starredStore = {
    readers: 0,
    snapshots: [],
    state: 'ready',
    canWrite: true,
    startReading(m) {
      this.readers++;
      startCalls.push(m.scope());
    },
    stopReading() {
      this.readers = Math.max(0, this.readers - 1);
      stopCalls.push(this.readers);
    },
    configure(m) {
      configureCalls.push({ scope: m.scope(), gen: m.connectionGeneration(), connected: m.connected });
      return true;
    },
    verifyOriginal(m, star) {
      const d = deferred();
      verifyCalls.push({ model: m, scope: m.scope(), gen: m.connectionGeneration(), star, deferred: d });
      return d.promise;
    }
  };

  const Haptics = {
    tap: () => haptics.push('tap'),
    selection: () => haptics.push('selection'),
    error: () => haptics.push('error')
  };
  const toastCenter = {
    show: (m) => toasts.push({ kind: 'show', m }),
    error: (m) => toasts.push({ kind: 'error', m })
  };
  const pasteboard = {
    MIMETYPE_TEXT_PLAIN: 'text/plain',
    createData: (_t, v) => v,
    getSystemPasteboard: () => ({ setDataSync() {} })
  };
  const i18n = { System: { getSystemLanguage: () => 'en-US' } };
  const intl = { DateTimeFormat: class { format() { return 'now'; } } };
  const tr = (k) => k;
  const nativeEnvironment = { dark: false, isCompactSlab: false };
  const clipMarkdownPreview = (text) => ({ preview: text, truncated: false });
  const filterStarredSnapshots = (snaps) => snaps;

  const Sheet = new Function(
    'starredStore',
    'Haptics',
    'toastCenter',
    'pasteboard',
    'i18n',
    'intl',
    'tr',
    'nativeEnvironment',
    'clipMarkdownPreview',
    'filterStarredSnapshots',
    stripTypeScriptTypes(body + '\n}', { mode: 'transform' }) + '\nreturn Sheet;'
  )(
    starredStore,
    Haptics,
    toastCenter,
    pasteboard,
    i18n,
    intl,
    tr,
    nativeEnvironment,
    clipMarkdownPreview,
    filterStarredSnapshots
  );

  let gen = 1;
  let scope = 'hubA:mgrA';
  const model = {
    connected: true,
    demo: false,
    features: ['starred_messages'],
    language: 'en-US',
    profile: { id: 'hubA', manager: 'mgrA' },
    scope() { return scope; },
    connectionGeneration() { return gen; },
    owns(g, s) { return this.connected && g === gen && s === scope; },
    switchHub(id) {
      scope = `${id}:mgr`;
      gen++;
      this.profile = { id, manager: 'mgr' };
    },
    reconnect() { gen++; }
  };

  const sheet = new Sheet();
  sheet.model = model;
  sheet.onOpenOriginal = (star) => openedStars.push(star.id);
  sheet.onClose = () => {};

  return {
    sheet,
    model,
    starredStore,
    verifyCalls,
    startCalls,
    stopCalls,
    configureCalls,
    openedStars,
    haptics,
    toasts
  };
}

test('StarredMessagesSheet sequences openOriginal() taps and fences navigation across unmount and Hub switches', async () => {
  const h = createHarness();
  h.sheet.aboutToAppear();
  assert.equal(h.starredStore.readers, 1);

  const starA = { id: 'star-A', text: 'Alpha' };
  const starB = { id: 'star-B', text: 'Beta' };

  // Tap star A, then immediately tap star B before star A finishes verifying
  const pA = h.sheet.openOriginal(starA);
  const pB = h.sheet.openOriginal(starB);
  await tick();
  assert.equal(h.verifyCalls.length, 2);
  assert.equal(h.sheet.checkingId, 'star-B');

  // Star A resolves FIRST -> must NOT navigate to star A or clear star B's checkingId!
  h.verifyCalls[0].deferred.resolve('verified');
  await pA;
  await tick();
  assert.deepEqual(h.openedStars, [], 'superseded star A verification must not navigate');
  assert.equal(h.sheet.checkingId, 'star-B', 'superseded star A completion must not clear star B checkingId');

  // Star B resolves -> navigates to star B cleanly
  h.verifyCalls[1].deferred.resolve('verified');
  await pB;
  await tick();
  assert.deepEqual(h.openedStars, ['star-B']);
  assert.equal(h.sheet.checkingId, '');

  // Unmount while verification is in flight -> must NOT navigate after close!
  const pC = h.sheet.openOriginal(starA);
  await tick();
  h.sheet.aboutToDisappear();
  assert.equal(h.starredStore.readers, 0);
  h.verifyCalls[2].deferred.resolve('verified');
  await pC;
  await tick();
  assert.deepEqual(h.openedStars, ['star-B'], 'post-unmount verification must not trigger onOpenOriginal');
});

test('StarredMessagesSheet resets search/expanded/check state and reconfigures StarredStore on Hub switch without leaking readers', async () => {
  const h = createHarness();
  h.sheet.aboutToAppear();
  h.sheet.query = 'secret Hub A query';
  h.sheet.expandedIds = ['star-1'];
  h.sheet.unavailableIds = ['star-2'];
  h.sheet.failedCheckIds = ['star-3'];

  const starA = { id: 'star-A', text: 'Hub A msg' };
  const pA = h.sheet.openOriginal(starA);
  await tick();
  assert.equal(h.verifyCalls.length, 1);

  // Switch Hub -> must reconfigure store without double-incrementing readers and reset all local Hub A state!
  h.model.switchHub('hubB');
  if (typeof h.sheet.ownerChanged === 'function') h.sheet.ownerChanged();
  assert.equal(h.starredStore.readers, 1, 'Hub switch must not leak StarredStore reader count');
  assert.equal(h.configureCalls.length, 1, 'Hub switch must call store.configure(model)');
  assert.equal(h.sheet.query, '', 'Hub switch must clear query');
  assert.deepEqual(h.sheet.expandedIds, [], 'Hub switch must clear expandedIds');
  assert.deepEqual(h.sheet.unavailableIds, [], 'Hub switch must clear unavailableIds');
  assert.deepEqual(h.sheet.failedCheckIds, [], 'Hub switch must clear failedCheckIds');
  assert.equal(h.sheet.checkingId, '', 'Hub switch must clear checkingId');

  // Stale Hub A verifyOriginal resolves -> must NOT navigate or poison Hub B's unavailableIds/failedCheckIds
  h.verifyCalls[0].deferred.resolve('unavailable');
  await pA;
  await tick();
  assert.deepEqual(h.sheet.unavailableIds, [], 'stale Hub A verification must not write unavailableIds on Hub B');
  assert.deepEqual(h.openedStars, []);
});

test('seeded interleaving: 50 seeds of openOriginal, Hub switches, reconnects, and unmount maintain balanced readers and zero stale navigations', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const h = createHarness();
    let mounted = false;

    if (rng() < 0.3 && typeof h.sheet.ownerChanged === 'function') {
      h.sheet.ownerChanged(); // pre-mount monitor must be no-op
      assert.equal(h.configureCalls.length, 0, `seed=${seed}: pre-mount monitor configured store`);
    }
    h.sheet.aboutToAppear();
    mounted = true;

    const stars = [{ id: 's1', text: 'one' }, { id: 's2', text: 'two' }, { id: 's3', text: 'three' }];
    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.28 && mounted) {
        const st = stars[Math.floor(rng() * stars.length)];
        void h.sheet.openOriginal(st);
      } else if (r < 0.42) {
        h.model.switchHub(`hub-${Math.floor(rng() * 3)}`);
        if (typeof h.sheet.ownerChanged === 'function') h.sheet.ownerChanged();
      } else if (r < 0.52) {
        h.model.reconnect();
        if (typeof h.sheet.ownerChanged === 'function') h.sheet.ownerChanged();
      } else if (r < 0.88 && h.verifyCalls.length > 0) {
        const call = h.verifyCalls.splice(Math.floor(rng() * h.verifyCalls.length), 1)[0];
        if (rng() < 0.15) call.deferred.reject(new Error('net'));
        else call.deferred.resolve(['verified', 'unavailable', 'failed'][Math.floor(rng() * 3)]);
      } else if (r >= 0.94 && mounted) {
        mounted = false;
        h.sheet.aboutToDisappear();
      }
      await tick();
    }

    if (mounted) {
      mounted = false;
      h.sheet.aboutToDisappear();
    }
    const openedAfterUnmount = h.openedStars.length;
    while (h.verifyCalls.length > 0) {
      h.verifyCalls.shift().deferred.resolve('verified');
    }
    await tick();
    await tick();

    assert.equal(h.starredStore.readers, 0, `seed=${seed}: StarredStore readers leaked (${h.starredStore.readers})`);
    assert.equal(h.sheet.checkingId, '', `seed=${seed}: checkingId deadlocked`);
    assert.equal(h.openedStars.length, openedAfterUnmount, `seed=${seed}: post-unmount verification triggered onOpenOriginal`);
  }
});
