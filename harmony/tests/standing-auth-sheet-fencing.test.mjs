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

const standingAuth = await import('../entry/src/main/ets/core/StandingAuth.ts');
const { Wire } = await import('../entry/src/main/ets/models/Wire.ets');

function compileSheet(toastSpy, hapticSpy) {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/StandingAuthSheet.ets', import.meta.url),
    'utf8'
  );
  const header = 'export struct StandingAuthSheet {';
  const start = raw.indexOf(header);
  const stop = raw.indexOf('  @Builder segmentSwitch()', start);
  assert.ok(start > 0 && stop > start);
  const body = raw
    .slice(start + header.length, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const env = {
    ...standingAuth,
    Wire,
    Colors: { danger: '#f00' },
    DialogAlignment: { Center: 0 },
    nativeEnvironment: { isCompactSlab: false, dark: false },
    toastCenter: toastSpy,
    Haptics: hapticSpy,
    formatCount: (_tr, _one, key, n) => `${key}:${n}`,
    tr: (k) => k,
    trError: (k) => k
  };
  const js = stripTypeScriptTypes(`class Subject {${body}\n}`, { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), `${js}\nreturn Subject;`)(...Object.values(env));
  return { Cls, raw };
}

function makeGrant(id, directory) {
  return {
    id,
    machine_id: 'm1',
    directory,
    actions: ['write'],
    conditions: [],
    reversible: true,
    source: 'main_chat',
    quote: '',
    granted_at: ''
  };
}

function createHarness(callImpl) {
  const toasts = [];
  const haptics = [];
  const dialogs = [];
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
  const { Cls } = compileSheet(toastSpy, hapticSpy);

  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const model = {
    connected: true,
    profile: { id: 'hub-a', manager: 'mgr-1' },
    conversations: [],
    selected: undefined,
    mainId: 'main-a',
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    machineName: (id) => id,
    operationBlocked: () => false,
    repo: () => ({ call: callImpl }),
    reconnect() { gen++; },
    switchHub(nextHub, nextMgr = 'mgr-1') {
      gen++;
      scope = `${nextHub}:${nextMgr}`;
      model.profile = { id: nextHub, manager: nextMgr };
      model.mainId = `main-${nextHub}`;
    }
  };

  const sheet = new Cls();
  sheet.model = model;
  sheet.initialTab = 'standing';
  sheet.onClose = () => {};
  sheet.getUIContext = () => ({
    showAlertDialog(opts) { dialogs.push(opts); }
  });
  return { model, sheet, toasts, haptics, dialogs };
}

test('loadStanding() clears loading on same-Hub reconnect and supplies admit predicate', async () => {
  const calls = [];
  const { model, sheet } = createHarness((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method: method || 'GET', admit, deferred: d });
    return d.promise;
  });

  sheet.aboutToAppear();
  assert.equal(sheet.loading, true);
  assert.equal(calls.length, 1);
  assert.equal(typeof calls[0].admit, 'function', 'loadStanding GET must pass an admit predicate');
  assert.equal(calls[0].admit(), true);

  model.reconnect();
  assert.equal(calls[0].admit(), false, 'reconnect must invalidate GET admit predicate');
  calls[0].deferred.reject(new Error('closed'));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.loading, false, 'loading must not deadlock true after reconnect');
  sheet.aboutToDisappear();
});

test('Hub switch clears stale grants and revokedIds so Hub A grants never leak onto Hub B or hide Hub B grants', async () => {
  const calls = [];
  const { model, sheet, dialogs } = createHarness((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method: method || 'GET', admit, deferred: d });
    return d.promise;
  });

  sheet.aboutToAppear();
  calls[0].deferred.resolve({
    authorizations: [makeGrant('grant-1', '/hub-a/repo'), makeGrant('grant-2', '/hub-a/other')]
  });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.grants.length, 2);

  // Revoke grant-1 on Hub A -> adds 'grant-1' to revokedIds.
  sheet.confirmRevoke(sheet.grants[0]);
  dialogs[0].secondaryButton.action();
  calls[1].deferred.resolve({ ok: true });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.grants.length, 1);

  // Switch to Hub B: stale Hub A grants & revokedIds must be cleared immediately.
  model.switchHub('hub-b');
  sheet.onModelChanged();
  assert.equal(sheet.grants, undefined, 'Hub switch must clear previous Hub grants immediately');

  // Even if Hub B's first load fails transiently, Hub A grants must not remain visible.
  calls[2].deferred.reject(Object.assign(new Error('boom'), { status: 500 }));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.grants, undefined);
  assert.equal(sheet.failureKind, 'unavailable');

  // Hub B later returns a grant with id 'grant-1': Hub A's revokedIds must NOT hide it!
  void sheet.loadStanding();
  calls[3].deferred.resolve({
    authorizations: [makeGrant('grant-1', '/hub-b/repo')]
  });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.grants?.length, 1, 'Hub A revokedIds must not suppress Hub B grant with same id');
  assert.equal(sheet.grants[0].directory, '/hub-b/repo');
  sheet.aboutToDisappear();
});

test('aboutToDisappear() fences in-flight revokes and open confirm dialogs from firing late side effects', async () => {
  const calls = [];
  const { sheet, toasts, haptics, dialogs } = createHarness((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method: method || 'GET', admit, deferred: d });
    return d.promise;
  });

  sheet.aboutToAppear();
  calls[0].deferred.resolve({ authorizations: [makeGrant('g1', '/hub-a/repo'), makeGrant('g2', '/hub-a/repo2')] });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  // Open confirm for g1, start revoke; also open confirm for g2 without clicking yet.
  sheet.confirmRevoke(sheet.grants[0]);
  dialogs[0].secondaryButton.action();
  sheet.confirmRevoke(sheet.grants[0]);
  assert.equal(calls.length, 2);
  const revokeCall = calls[1];

  // Unmount sheet before revoke settles or second dialog is clicked.
  sheet.aboutToDisappear();
  assert.equal(revokeCall.admit(), false, 'unmount must invalidate in-flight DELETE admit');
  dialogs[1].secondaryButton.action();
  assert.equal(calls.length, 2, 'dialog confirmed after unmount must not dispatch DELETE');

  revokeCall.deferred.resolve({ ok: true });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(toasts.length, 0, 'unmounted sheet must not emit late revoke toast');
  assert.equal(haptics.length, 0, 'unmounted sheet must not emit late revoke haptics');
});

test('seeded interleaving: 50 seeds of loads, revokes, reconnects, Hub/manager switches, and unmount maintain invariants', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const { model, sheet, toasts, dialogs } = createHarness((path, method, body, op, admit) => {
      const d = deferred();
      pending.push({
        path,
        method: method || 'GET',
        admit,
        scope: model.scope(),
        deferred: d
      });
      return d.promise;
    });

    sheet.aboutToAppear();
    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.22) {
        const nextHub = rng() < 0.5 ? 'hub-a' : 'hub-b';
        const nextMgr = rng() < 0.5 ? 'mgr-1' : 'mgr-2';
        model.switchHub(nextHub, nextMgr);
        sheet.onModelChanged();
      } else if (r < 0.34) {
        model.reconnect();
      } else if (r < 0.44) {
        model.connected = !model.connected;
        sheet.onModelChanged();
      } else if (r < 0.54) {
        void sheet.loadStanding();
      } else if (r < 0.64 && sheet.grants && sheet.grants.length > 0) {
        sheet.confirmRevoke(sheet.grants[0]);
      } else if (r < 0.72 && dialogs.length > 0) {
        const dlg = dialogs.splice(Math.floor(rng() * dialogs.length), 1)[0];
        if (rng() < 0.7) dlg.secondaryButton.action();
        else dlg.primaryButton.action();
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (item.method === 'GET') {
          if (rng() < 0.75) {
            item.deferred.resolve({
              authorizations: [makeGrant('g-shared', `/${item.scope}/dir`)]
            });
          } else {
            item.deferred.reject(Object.assign(new Error('err'), { status: rng() < 0.3 ? 403 : 500 }));
          }
        } else {
          if (rng() < 0.7) item.deferred.resolve({ ok: true });
          else item.deferred.reject(Object.assign(new Error('fail'), { status: 500 }));
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    while (pending.length > 0) {
      pending.shift().deferred.reject(new Error('drain'));
    }
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));

    assert.equal(sheet.loading, false, `seed=${seed}: loading deadlocked true`);
    assert.equal(sheet.pullRefreshing, false, `seed=${seed}: pullRefreshing deadlocked true`);
    if (sheet.grants && sheet.grants.length > 0) {
      const expectedDir = `/${model.scope()}/dir`;
      assert.equal(
        sheet.grants[0].directory,
        expectedDir,
        `seed=${seed}: cross-scope grant leaked (${sheet.grants[0].directory} under ${expectedDir})`
      );
    }

    const toastsBeforeUnmount = toasts.length;
    sheet.aboutToDisappear();
    for (const dlg of dialogs) dlg.secondaryButton.action();
    await new Promise((r) => setImmediate(r));
    assert.equal(toasts.length, toastsBeforeUnmount, `seed=${seed}: post-unmount dialog leaked toast`);
  }
});
