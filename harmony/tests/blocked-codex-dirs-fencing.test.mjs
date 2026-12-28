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
    if (ctx.parentURL?.includes('/entry/src/main/ets/') && spec.startsWith('.')) {
      return resolveArkTSImport(spec, ctx.parentURL);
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

const blockedCore = await import('../entry/src/main/ets/core/BlockedCodexDirs.ts');
const { Wire } = await import('../entry/src/main/ets/models/Wire.ets');

class FakeHttpFailure extends Error {
  constructor(status, code = 'failed', userMessage = '') {
    super(code);
    this.status = status;
    this.code = code;
    this.userMessage = userMessage;
  }
}

function compileSheet() {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/BlockedCodexDirsSheet.ets', import.meta.url),
    'utf8'
  );
  const start = raw.indexOf('export struct BlockedCodexDirsSheet {') + 'export struct BlockedCodexDirsSheet {'.length;
  const stop = raw.indexOf('  build() {', start);
  assert.ok(start > 0 && stop > start);
  const body = raw
    .slice(start, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  let uuidSeq = 0;
  const toasts = [];
  const env = {
    ...blockedCore,
    Wire,
    HttpFailure: FakeHttpFailure,
    util: { generateRandomUUID: () => `uuid-${++uuidSeq}` },
    Haptics: { tap() {}, selection() {} },
    toastCenter: { success: (m) => toasts.push(['success', m]), error: (m) => toasts.push(['error', m]) },
    nativeEnvironment: { isCompactSlab: false },
    Tokens: { isCompactWidth: () => false },
    formatCount: (_tr, _one, many, n) => `${many}:${n}`,
    tr: (k) => k
  };
  const js = stripTypeScriptTypes('class Subject {' + body + '\n}', { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), 'return ' + js)(...Object.values(env));
  return { Cls, raw, toasts };
}

const { Cls: BlockedCodexDirsSheet, raw: sheetSrc } = compileSheet();

function createModel(callImpl) {
  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-a', manager: 'mgr-1' },
    machines: [],
    directoryOwnerFor: () => model,
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    repo: () => ({ call: callImpl }),
    reconnect() { gen++; },
    switchHub(nextHub) {
      gen++;
      scope = `${nextHub}:mgr-1`;
      model.profile = { id: nextHub, manager: 'mgr-1' };
    }
  };
  return model;
}

function makeSheet(model, machineId = 'm-1') {
  const s = new BlockedCodexDirsSheet();
  s.model = model;
  s.machineId = machineId;
  s.machineLabel = machineId;
  s.canEdit = true;
  s.onClose = () => {};
  s.onUpdated = () => {};
  return s;
}

test('BlockedCodexDirsSheet declares @Monitor for model/profile/connected changes', () => {
  assert.match(
    sheetSrc,
    /@Monitor\([^)]*'model\.profile'[^)]*'model\.connected'[^)]*\)/,
    'BlockedCodexDirsSheet must monitor model.profile and model.connected to reset and reload across Hub switches'
  );
});

test('machineChanged() resets loading and previous machine state so switching to an offline machine does not deadlock or leak', async () => {
  const calls = [];
  const model = createModel((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method, body, admit, deferred: d });
    return d.promise;
  });

  const sheet = makeSheet(model, 'm-1');
  sheet.aboutToAppear();
  assert.equal(sheet.loading, true);
  assert.equal(calls.length, 1);
  assert.equal(typeof calls[0].admit, 'function', 'loadDirs GET must pass an admit predicate');

  // Resolve m-1 with discovered dirs and blocked rules.
  calls[0].deferred.resolve({
    machine_id: 'm-1',
    home: '/Users/alice',
    live: true,
    dirs: [{ path: '/Users/alice/work', blocked: true, blocked_by: '~/work' }],
    blocked: ['~/work']
  });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.state.blocked.length, 1);

  // Start another load on m-1, then switch to m-2 while offline.
  const reloadPromise = sheet.loadDirs();
  assert.equal(sheet.loading, true);
  model.connected = false;
  sheet.machineId = 'm-2';
  sheet.machineChanged();
  await new Promise((r) => setImmediate(r));

  assert.equal(sheet.loading, false, 'switching to offline machine must reset loading=false');
  assert.deepEqual(sheet.state.blocked, [], 'switching machines must clear previous machine blocked rules');
  assert.deepEqual(sheet.state.dirs, [], 'switching machines must clear previous machine dirs');
  assert.equal(sheet.error, 'codex_dirs_unavailable');

  calls[1].deferred.resolve({ machine_id: 'm-1', home: '/Users/alice', live: true, dirs: [], blocked: ['~/stale'] });
  await reloadPromise;
  assert.equal(sheet.loading, false);
  assert.deepEqual(sheet.state.blocked, []);
  sheet.aboutToDisappear();
});

test('saveBlocked() blocks saving while initial load is in flight and bumps loadSeq so stale loadDirs cannot overwrite saved rules', async () => {
  const calls = [];
  const model = createModel((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method, body, admit, deferred: d });
    return d.promise;
  });

  const sheet = makeSheet(model, 'm-1');
  sheet.aboutToAppear();
  assert.equal(sheet.loading, true);
  assert.equal(calls.length, 1);

  // Attempting to add a rule BEFORE initial load completes must be blocked so existing server rules are not wiped!
  const earlySavePromise = sheet.saveBlocked(['~/tmp']);
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.filter((c) => c.method === 'PUT').length, 0, 'saveBlocked must not dispatch PUT while initial load is in flight');
  assert.equal(await earlySavePromise, false, 'saveBlocked must reject while initial load is in flight');

  // Finish initial load.
  calls[0].deferred.resolve({
    machine_id: 'm-1',
    home: '/Users/alice',
    live: true,
    dirs: [{ path: '/Users/alice/tmp', blocked: false }],
    blocked: ['~/existing']
  });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(sheet.state.blocked, ['~/existing']);

  // Start a background loadDirs (call #1), then immediately save a new rule (call #2) which completes FIRST!
  const staleLoad = sheet.loadDirs();
  // Finish load #1? Wait: if loading is true during refresh, test concurrent loadDirs started BEFORE saveBlocked completes:
  // First verify saving while state is already loaded for m-1 vs stale load resolving after save:
  calls[1].deferred.resolve({
    machine_id: 'm-1',
    home: '/Users/alice',
    live: true,
    dirs: [{ path: '/Users/alice/tmp', blocked: false }],
    blocked: ['~/existing']
  });
  await staleLoad;

  // Now trigger saveBlocked() and while PUT is in flight, verify admit predicate and loadSeq bumping.
  const savePromise = sheet.saveBlocked(['~/existing', '~/tmp']);
  const putCall = calls.find((c) => c.method === 'PUT');
  assert.ok(putCall, 'saveBlocked must issue PUT after initial load');
  assert.equal(typeof putCall.admit, 'function', 'saveBlocked PUT must pass an admit predicate');
  assert.equal(putCall.admit(), true);

  // Suppose a stale loadDirs started right before PUT resolved:
  const overlappingLoad = sheet.loadDirs();
  const overlappingGet = calls[calls.length - 1];

  // PUT resolves FIRST with updated rules!
  putCall.deferred.resolve({
    machine_id: 'm-1',
    home: '/Users/alice',
    live: true,
    dirs: [{ path: '/Users/alice/tmp', blocked: true, blocked_by: '~/tmp' }],
    blocked: ['~/existing', '~/tmp']
  });
  assert.equal(await savePromise, true);
  assert.deepEqual(sheet.state.blocked, ['~/existing', '~/tmp']);

  // Overlapping stale GET resolves SECOND with pre-save rules -> must NOT overwrite saved rules!
  overlappingGet.deferred.resolve({
    machine_id: 'm-1',
    home: '/Users/alice',
    live: true,
    dirs: [{ path: '/Users/alice/tmp', blocked: false }],
    blocked: ['~/existing']
  });
  await overlappingLoad;
  assert.deepEqual(
    sheet.state.blocked,
    ['~/existing', '~/tmp'],
    'stale loadDirs resolving after saveBlocked must not revert saved rules'
  );
  sheet.aboutToDisappear();
});

test('seeded interleaving: 50 seeds of loadDirs, saveBlocked, machineChanged, Hub switches, and unmount never wedge loading/saving or leak cross-machine state', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const model = createModel((path, method, body, op, admit) => {
      const d = deferred();
      const mid = path.includes('m-1') ? 'm-1' : 'm-2';
      pending.push({ path, method, mid, admit, deferred: d });
      return d.promise;
    });

    const sheet = makeSheet(model, 'm-1');
    sheet.aboutToAppear();
    const ops = [];

    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.25) {
        ops.push(sheet.loadDirs());
      } else if (r < 0.45) {
        ops.push(sheet.saveBlocked([`~/rule-${step}`]));
      } else if (r < 0.58) {
        sheet.machineId = rng() < 0.5 ? 'm-1' : 'm-2';
        sheet.machineChanged();
      } else if (r < 0.68) {
        model.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b');
        if (typeof sheet.ownerContextChanged === 'function') sheet.ownerContextChanged();
      } else if (r < 0.76) {
        model.connected = !model.connected;
        if (typeof sheet.ownerContextChanged === 'function') sheet.ownerContextChanged();
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (rng() < 0.7) {
          item.deferred.resolve({
            machine_id: item.mid,
            home: '/Users/alice',
            live: true,
            dirs: [{ path: `/Users/alice/${item.mid}`, blocked: false }],
            blocked: item.method === 'PUT' ? [`~/${item.mid}-saved`] : [`~/${item.mid}`]
          });
        } else {
          item.deferred.reject(new FakeHttpFailure(500, 'err'));
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    while (pending.length > 0) {
      pending.shift().deferred.reject(new FakeHttpFailure(503, 'drain'));
    }
    await Promise.all(ops);

    assert.equal(sheet.loading, false, `seed=${seed}: loading leaked true`);
    assert.equal(sheet.saving, false, `seed=${seed}: saving leaked true`);
    if (sheet.state.machineId) {
      assert.equal(sheet.state.machineId, sheet.machineId, `seed=${seed}: cross-machine state leaked`);
    }
    sheet.aboutToDisappear();
  }
});
