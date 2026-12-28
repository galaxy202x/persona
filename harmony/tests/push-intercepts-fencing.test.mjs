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

const pushCore = await import('../entry/src/main/ets/core/PushIntercepts.ts');
const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');

class FakeHttpFailure extends Error {
  constructor(status, code = 'failed') {
    super(code);
    this.status = status;
    this.code = code;
  }
}

function compileSheet() {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/PushInterceptsSheet.ets', import.meta.url),
    'utf8'
  );
  const start = raw.indexOf('export struct PushInterceptsSheet {') + 'export struct PushInterceptsSheet {'.length;
  const stop = raw.indexOf('  @Builder interceptRow(', start);
  assert.ok(start > 0 && stop > start);
  const body = raw
    .slice(start, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const toasts = [];
  const env = {
    ...pushCore,
    REFRESH_INTERVAL_MS: 30000,
    ResourceRow,
    Wire,
    HttpFailure: FakeHttpFailure,
    Haptics: { tap() {}, selection() {}, success() {}, error() {} },
    toastCenter: { success: (m) => toasts.push(['success', m]), error: (m) => toasts.push(['error', m]) },
    nativeEnvironment: { isCompactSlab: false, dark: false },
    Colors: { styleEdge: '', hairlineGlass: '' },
    PhoneStyle: { cardBorder: () => '' },
    tr: (k) => k,
    trError: (k) => k
  };
  const js = stripTypeScriptTypes('class Subject {' + body + '\n}', { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), 'return ' + js)(...Object.values(env));
  return { Cls, toasts };
}

const { Cls: PushInterceptsSheet } = compileSheet();

function createModel(callImpl) {
  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-a', manager: 'mgr-1' },
    todos: [],
    directorySessions: [],
    sessions: [],
    conversations: [],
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

function makeSheet(model) {
  const s = new PushInterceptsSheet();
  s.model = model;
  s.onOpenSession = () => {};
  s.onOpenTodo = () => {};
  s.onOpenLink = () => {};
  s.onClose = () => {};
  return s;
}

test('refreshAll() clears loading and refreshing across same-Hub reconnect and supplies admit predicates', async (t) => {
  t.mock.timers.enable({ apis: ['setInterval'] });
  const calls = [];
  const model = createModel((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method, admit, deferred: d });
    return d.promise;
  });

  const sheet = makeSheet(model);
  sheet.aboutToAppear();
  sheet.refreshing = true;
  assert.equal(sheet.loading, true);
  assert.equal(calls.length, 1);
  assert.equal(typeof calls[0].admit, 'function', 'refreshAll GET must pass an admit predicate');
  assert.equal(calls[0].admit(), true);

  // Same-Hub reconnect bumps generation -> owns() becomes false.
  model.reconnect();
  assert.equal(calls[0].admit(), false, 'refreshAll admit must become false after reconnect');
  calls[0].deferred.reject(new Error('closed'));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.equal(sheet.loading, false, 'loading must not deadlock true after reconnect');
  assert.equal(sheet.refreshing, false, 'refreshing must not deadlock true after reconnect');
  sheet.aboutToDisappear();
});

test('toggleLnMode(false) bumps revision so an overlapping auto-refresh cannot re-enable mode or repopulate groups', async (t) => {
  t.mock.timers.enable({ apis: ['setInterval'] });
  const calls = [];
  const model = createModel((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method, body, admit, deferred: d });
    return d.promise;
  });

  const sheet = makeSheet(model);
  sheet.aboutToAppear();
  // Initial load: enabled=true with 1 held intercept.
  calls[0].deferred.resolve({ enabled: true });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 2);
  assert.equal(typeof calls[1].admit, 'function', 'intercepts GET must pass an admit predicate');
  calls[1].deferred.resolve({
    intercepts: [{ at: new Date().toISOString(), level: 'P1', summary: 'Held', reason: 'quiet', manager: 'mgr-1' }]
  });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.lnModeEnabled, true);
  assert.equal(sheet.groups.total, 1);

  // 30s auto-refresh starts (call #2: GET ln_mode) while user toggles mode OFF (call #3: PUT ln_mode).
  const autoRefresh = sheet.refreshAll();
  const staleModeGet = calls[2];
  const togglePromise = sheet.toggleLnMode(false);
  const putCall = calls[3];

  // PUT resolves first: confirmed disabled!
  putCall.deferred.resolve({ enabled: false });
  await togglePromise;
  assert.equal(sheet.lnModeEnabled, false);
  assert.equal(sheet.groups.total, 0);

  // Stale auto-refresh GET resolves second with old { enabled: true } -> MUST be discarded!
  staleModeGet.deferred.resolve({ enabled: true });
  await autoRefresh;
  assert.equal(sheet.lnModeEnabled, false, 'stale refreshAll must not overwrite newly disabled lnModeEnabled');
  assert.equal(sheet.groups.total, 0);
  sheet.aboutToDisappear();
});

test('onModelChanged() resets supported=true and lnModeEnabled=false on Hub switch so a new Hub is not stuck Unsupported', async (t) => {
  t.mock.timers.enable({ apis: ['setInterval'] });
  const model = createModel(async () => {
    throw new FakeHttpFailure(404, 'not_found');
  });

  const sheet = makeSheet(model);
  sheet.aboutToAppear();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.supported, false, 'Hub A 404 marks unsupported');

  // Switch to Hub B while Hub B is offline -> must NOT stay stuck on Hub A supported=false screen!
  model.connected = false;
  model.switchHub('hub-b');
  sheet.onModelChanged();
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.supported, true, 'Hub switch must reset supported=true');
  assert.equal(sheet.lnModeEnabled, false, 'Hub switch must reset lnModeEnabled=false');
  assert.equal(sheet.loading, false);
  sheet.aboutToDisappear();
});

test('seeded interleaving: 50 seeds of refreshAll, toggleLnMode, reconnects, and Hub switches never wedge flags or leak unsupported', async (t) => {
  t.mock.timers.enable({ apis: ['setInterval'] });
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const model = createModel((path, method, body, op, admit) => {
      const d = deferred();
      pending.push({ path, method, body, admit, deferred: d });
      return d.promise;
    });

    const sheet = makeSheet(model);
    sheet.aboutToAppear();
    const ops = [];

    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.25) {
        ops.push(sheet.refreshAll());
      } else if (r < 0.45) {
        ops.push(sheet.toggleLnMode(!sheet.lnModeEnabled));
      } else if (r < 0.57) {
        model.reconnect();
      } else if (r < 0.67) {
        model.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b');
        sheet.onModelChanged();
      } else if (r < 0.75) {
        model.connected = !model.connected;
        sheet.onModelChanged();
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        const o = rng();
        if (item.method === 'PUT') {
          if (o < 0.7) item.deferred.resolve({ enabled: Boolean(item.body?.enabled) });
          else item.deferred.reject(new FakeHttpFailure(500, 'err'));
        } else if (item.path.includes('intercepts')) {
          if (o < 0.7) item.deferred.resolve({ intercepts: [] });
          else item.deferred.reject(new FakeHttpFailure(500, 'err'));
        } else {
          if (o < 0.6) item.deferred.resolve({ enabled: rng() < 0.5 });
          else if (o < 0.8) item.deferred.reject(new FakeHttpFailure(404, 'not_found'));
          else item.deferred.reject(new FakeHttpFailure(500, 'err'));
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    for (let guard = 0; guard < 30 && pending.length > 0; guard++) {
      while (pending.length > 0) {
        pending.shift().deferred.reject(new FakeHttpFailure(503, 'drain'));
      }
      await new Promise((r) => setImmediate(r));
    }
    await Promise.all(ops);

    assert.equal(sheet.loading, false, `seed=${seed}: loading leaked true`);
    assert.equal(sheet.refreshing, false, `seed=${seed}: refreshing leaked true`);
    assert.equal(sheet.togglingMode, false, `seed=${seed}: togglingMode leaked true`);
    sheet.aboutToDisappear();
  }
});
