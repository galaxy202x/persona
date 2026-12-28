import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

registerHooks({
  resolve(spec, ctx, next) {
    if (ctx.parentURL?.includes('/entry/src/main/ets/')) {
      if (spec.startsWith('.')) return resolveArkTSImport(spec, ctx.parentURL);
    }
    return next(spec, ctx);
  },
  load(url, ctx, next) {
    if ((url.endsWith('.ets') || url.endsWith('.ts')) && url.includes('/entry/src/main/ets/')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\b|@Trace\b/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, ctx);
  }
});

const tapesCore = await import('../entry/src/main/ets/core/MeetingTapes.ts');
const { Wire } = await import('../entry/src/main/ets/models/Wire.ets');

function compilePage(toastSpy, hapticSpy) {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/MeetingTapesPage.ets', import.meta.url),
    'utf8'
  );
  const header = 'export struct MeetingTapesPage {';
  const start = raw.indexOf(header);
  const stop = raw.indexOf('  @Builder playbackControlsCard()', start);
  assert.ok(start > 0 && stop > start);
  const body = raw
    .slice(start + header.length, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const env = {
    ...tapesCore,
    Wire,
    util: {
      TextDecoder: {
        create: () => ({ decodeToString: (u8) => new TextDecoder('utf-8').decode(u8) })
      }
    },
    nativeEnvironment: { isCompactSlab: false, dark: false },
    toastCenter: toastSpy,
    Haptics: hapticSpy,
    tr: (k) => k
  };
  const js = stripTypeScriptTypes(`class Subject {${body}\n}`, { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), `${js}\nreturn Subject;`)(...Object.values(env));
  return { Cls, raw };
}

function makeMachine(id, title, online = true) {
  return { id, title, data: () => ({ online }) };
}

function createHarness(callImpl, bytesImpl) {
  const toasts = [];
  const haptics = [];
  const toastSpy = {
    success: (m) => toasts.push({ kind: 'success', m }),
    error: (m) => toasts.push({ kind: 'error', m })
  };
  const hapticSpy = {
    success: () => haptics.push('success'),
    error: () => haptics.push('error'),
    selection: () => haptics.push('selection'),
    tap: () => haptics.push('tap')
  };
  const { Cls, raw } = compilePage(toastSpy, hapticSpy);

  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-a', manager: 'mgr-1' },
    machines: [makeMachine('m1', 'Mac A')],
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    repo: () => ({
      call: callImpl,
      transport: { requestBytes: bytesImpl }
    }),
    reconnect() { gen++; },
    switchHub(nextHub) {
      gen++;
      scope = `${nextHub}:mgr-1`;
      model.profile = { id: nextHub, manager: 'mgr-1' };
      model.machines = [makeMachine(`m-${nextHub}`, `Mac ${nextHub}`)];
    }
  };

  const page = new Cls();
  page.model = model;
  page.onClose = () => {};
  return { model, page, toasts, haptics, raw };
}

test('refreshRemoteTapes() clears remoteLoading on offline/empty early returns, supplies admit predicate, and reloads on Hub switch', async (t) => {
  const listCalls = [];
  const { model, page, raw } = createHarness(
    (path, method, body, op, admit) => {
      const d = deferred();
      listCalls.push({ path, admit, deferred: d });
      return d.promise;
    },
    async () => ({ data: new ArrayBuffer(0) })
  );
  t.after(() => page.aboutToDisappear());

  assert.match(raw, /@Monitor\([^)]*'model\.profile'[^)]*\)/, 'MeetingTapesPage must monitor model.profile changes');

  page.aboutToAppear();
  assert.equal(page.remoteLoading, true);
  assert.equal(listCalls.length, 1);
  assert.equal(typeof listCalls[0].admit, 'function', 'refreshRemoteTapes GET must supply admit predicate');
  assert.equal(listCalls[0].admit(), true);

  // Going offline mid-refresh must clear remoteLoading immediately (no deadlock!) and invalidate admit.
  model.connected = false;
  await page.refreshRemoteTapes();
  assert.equal(page.remoteLoading, false, 'offline early return must reset remoteLoading instead of deadlocking');
  assert.equal(listCalls[0].admit(), false, 'superseded refresh admit must turn false');

  listCalls[0].deferred.resolve({ entries: [{ name: 'hub-a-tape', path: '/tapes/a', is_dir: true }] });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(page.remoteTapes.length, 0, 'stale refresh response after going offline must be ignored');

  // Reconnect and load Hub A remote tape, then switch to Hub B -> Hub A remoteTapes must clear immediately!
  model.connected = true;
  const loadA = page.refreshRemoteTapes();
  listCalls[1].deferred.resolve({ entries: [{ name: 'tape-a', path: '/tapes/tape-a', is_dir: true }] });
  await loadA;
  assert.equal(page.remoteTapes.length, 1);

  model.switchHub('hub-b');
  page.onModelChanged();
  assert.equal(page.remoteTapes.length, 0, 'Hub switch must clear previous Hub remoteTapes immediately');
});

test('fetchRemoteTape() fences error toasts and fetchingRemoteId across Hub switches', async (t) => {
  const bytesCalls = [];
  const { model, page, toasts } = createHarness(
    async () => ({ entries: [] }),
    (path) => {
      const d = deferred();
      bytesCalls.push({ path, deferred: d });
      return d.promise;
    }
  );
  t.after(() => page.aboutToDisappear());

  page.aboutToAppear();
  const tapeA = { id: 'shared-id', name: 'demo', path: '/tapes/demo', machineId: 'm1', machineName: 'Mac A' };
  const fetchA = page.fetchRemoteTape(tapeA);
  assert.equal(page.fetchingRemoteId, 'shared-id');
  assert.equal(bytesCalls.length, 1);

  // Switch Hub while Hub A download is in flight -> fetchingRemoteId clears; start download on Hub B with same id!
  model.switchHub('hub-b');
  page.onModelChanged();
  assert.equal(page.fetchingRemoteId, '', 'Hub switch must clear stale fetchingRemoteId');

  const tapeB = { id: 'shared-id', name: 'demo', path: '/tapes/demo', machineId: 'm-hub-b', machineName: 'Mac hub-b' };
  const fetchB = page.fetchRemoteTape(tapeB);
  assert.equal(page.fetchingRemoteId, 'shared-id');
  assert.equal(bytesCalls.length, 2);

  // Hub A's stale fetch rejects: must NOT toast error on Hub B and must NOT clear Hub B's fetchingRemoteId!
  bytesCalls[0].deferred.reject(new Error('hub_a_down'));
  await fetchA;
  assert.equal(toasts.length, 0, 'stale Hub A fetch failure must not fire error toast on Hub B');
  assert.equal(page.fetchingRemoteId, 'shared-id', 'stale Hub A fetch finally must not clear Hub B fetchingRemoteId');

  // Reject Hub B fetch cleanly.
  bytesCalls[1].deferred.reject(new Error('hub_b_down'));
  await fetchB;
  assert.equal(page.fetchingRemoteId, '');
  assert.equal(toasts.length, 1);
});

test('seeded interleaving: 50 seeds of refreshRemoteTapes, fetchRemoteTape, Hub switches, reconnects, offline, and unmount maintain invariants', async () => {
  const sampleTapeJson = JSON.stringify({
    title: 'Sample',
    length_sec: 10,
    lines: [{ at_sec: 1, speaker: 'A', text: 'hello' }]
  });
  const sampleBytes = new TextEncoder().encode(sampleTapeJson).buffer;

  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pendingLists = [];
    const pendingFetches = [];
    const { model, page, toasts } = createHarness(
      (path, _m, _b, _o, admit) => {
        const d = deferred();
        pendingLists.push({ path, admit, hub: model.profile.id, deferred: d });
        return d.promise;
      },
      (path) => {
        const d = deferred();
        pendingFetches.push({ path, hub: model.profile.id, deferred: d });
        return d.promise;
      }
    );

    page.aboutToAppear();
    try {
      for (let step = 0; step < 25; step++) {
        const r = rng();
        if (r < 0.18) {
          model.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b');
          page.onModelChanged();
        } else if (r < 0.28) {
          model.reconnect();
        } else if (r < 0.38) {
          model.connected = !model.connected;
          page.onModelChanged();
        } else if (r < 0.50) {
          void page.refreshRemoteTapes();
        } else if (r < 0.62) {
          void page.fetchRemoteTape({
            id: 'same-tape',
            name: 'same-tape',
            path: '/tapes/same-tape',
            machineId: model.machines[0].id,
            machineName: model.machines[0].title
          });
        } else if (r < 0.80 && pendingLists.length > 0) {
          const item = pendingLists.splice(Math.floor(rng() * pendingLists.length), 1)[0];
          if (rng() < 0.75) {
            item.deferred.resolve({ entries: [{ name: `${item.hub}-tape`, path: `/tapes/${item.hub}`, is_dir: true }] });
          } else {
            item.deferred.reject(new Error('list_err'));
          }
        } else if (pendingFetches.length > 0) {
          const item = pendingFetches.splice(Math.floor(rng() * pendingFetches.length), 1)[0];
          if (rng() < 0.7) item.deferred.resolve({ data: sampleBytes });
          else item.deferred.reject(new Error('fetch_err'));
        }
        await new Promise((r) => setImmediate(r));
      }

      while (pendingLists.length > 0) pendingLists.shift().deferred.reject(new Error('drain'));
      while (pendingFetches.length > 0) pendingFetches.shift().deferred.reject(new Error('drain'));
      await new Promise((r) => setImmediate(r));
      await new Promise((r) => setImmediate(r));

      assert.equal(page.remoteLoading, false, `seed=${seed}: remoteLoading deadlocked true`);
      assert.equal(page.fetchingRemoteId, '', `seed=${seed}: fetchingRemoteId deadlocked non-empty`);
      if (page.remoteTapes.length > 0) {
        assert.ok(
          page.remoteTapes[0].name.startsWith(model.profile.id),
          `seed=${seed}: cross-Hub remoteTape leaked (${page.remoteTapes[0].name} under ${model.profile.id})`
        );
      }
    } finally {
      const toastsBeforeUnmount = toasts.length;
      page.aboutToDisappear();
      assert.equal(page.remoteLoading, false);
      assert.equal(page.fetchingRemoteId, '');
      assert.equal(toasts.length, toastsBeforeUnmount);
    }
  }
});
