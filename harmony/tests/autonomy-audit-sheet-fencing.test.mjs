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
      if (spec === '../platform/HubTransport') return { url: 'virtual:aa-hub-transport', shortCircuit: true };
      if (spec.startsWith('.')) return resolveArkTSImport(spec, ctx.parentURL);
    }
    return next(spec, ctx);
  },
  load(url, ctx, next) {
    if (url === 'virtual:aa-hub-transport') {
      return {
        format: 'module',
        source: `export class HttpFailure extends Error { constructor(status, code = 'failed', rawBody = '') { super(code); this.status = status; this.code = code; this.rawBody = rawBody; } }`,
        shortCircuit: true
      };
    }
    if ((url.endsWith('.ets') || url.endsWith('.ts')) && url.includes('/entry/src/main/ets/')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\b|@Trace\b/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, ctx);
  }
});

const autonomyCore = await import('../entry/src/main/ets/core/AutonomyAudit.ts');
const clientLocale = await import('../entry/src/main/ets/core/ClientLocale.ts');
const { HttpFailure } = await import('virtual:aa-hub-transport');

function compileSheet(toastSpy, hapticSpy) {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/AutonomyAuditSheet.ets', import.meta.url),
    'utf8'
  );
  const helperStart = raw.indexOf('interface AuditHttpErrorInfo');
  const compIdx = raw.indexOf('@ComponentV2', helperStart);
  const header = 'export struct AutonomyAuditSheet {';
  const start = raw.indexOf(header, compIdx);
  const stop = raw.indexOf('  @Builder entryCard(', start);
  assert.ok(helperStart > 0 && compIdx > helperStart && start > compIdx && stop > start);

  const helpers = raw.slice(helperStart, compIdx);
  const body = raw
    .slice(start + header.length, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const env = {
    ...autonomyCore,
    ...clientLocale,
    HttpFailure,
    Colors: { action: '#0af', danger: '#f00' },
    DialogAlignment: { Center: 0 },
    nativeEnvironment: { isCompactSlab: false, dark: false },
    toastCenter: toastSpy,
    Haptics: hapticSpy,
    tr: (k) => k,
    trError: (k) => k
  };
  const js = stripTypeScriptTypes(`${helpers}\nclass Subject {${body}\n}`, { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), `${js}\nreturn Subject;`)(...Object.values(env));
  return { Cls, raw };
}

function makeRawEntry(id, summary) {
  return {
    id,
    action_kind: 'todo_write',
    caller_role: 'assistant',
    summary,
    tool_name: 'todo_write',
    target: 't1',
    rollback_state: 'available',
    recorded_at: '2026-12-28T00:00:00Z'
  };
}

function createHarness(callImpl) {
  const toasts = [];
  const haptics = [];
  const dialogs = [];
  const toastSpy = {
    success: (m) => toasts.push({ kind: 'success', m }),
    info: (m) => toasts.push({ kind: 'info', m }),
    error: (m) => toasts.push({ kind: 'error', m })
  };
  const hapticSpy = {
    success: () => haptics.push('success'),
    error: () => haptics.push('error'),
    tap: () => haptics.push('tap')
  };
  const { Cls } = compileSheet(toastSpy, hapticSpy);

  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const model = {
    connected: true,
    demo: false,
    language: 'en',
    rosterDefaultId: 'mgr-1',
    profile: { id: 'hub-a', manager: 'mgr-1' },
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    refreshAssistantSettings: async () => {},
    repo: () => ({ call: callImpl }),
    reconnect() { gen++; },
    switchHub(nextHub, nextMgr = 'mgr-1') {
      gen++;
      scope = `${nextHub}:${nextMgr}`;
      model.profile = { id: nextHub, manager: nextMgr };
    }
  };

  const sheet = new Cls();
  sheet.model = model;
  sheet.managerOverride = '';
  sheet.onClose = () => {};
  sheet.getUIContext = () => ({
    showAlertDialog(opts) { dialogs.push(opts); }
  });
  return { model, sheet, toasts, haptics, dialogs };
}

test('loadAudit() clears loading across same-Hub reconnect and supplies admit predicate', async () => {
  const calls = [];
  const { model, sheet } = createHarness((path, method, body, op, admit, _ack, _p, _r, _t, headers) => {
    const d = deferred();
    calls.push({ path, method: method || 'GET', admit, headers, deferred: d });
    return d.promise;
  });

  sheet.aboutToAppear();
  assert.equal(sheet.loading, true);
  assert.equal(calls.length, 1);
  assert.equal(typeof calls[0].admit, 'function', 'loadAudit GET must pass an admit predicate');
  assert.equal(calls[0].admit(), true);

  // Same-Hub reconnect bumps generation without firing @Monitor.
  model.reconnect();
  assert.equal(calls[0].admit(), false, 'loadAudit admit must become false after reconnect');
  calls[0].deferred.reject(new HttpFailure(503, 'closed'));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.loading, false, 'loading must not deadlock true after reconnect');
  sheet.aboutToDisappear();
});

test('scope/managerOverride switch clears stale entries and fences open confirmRollback dialogs and rollbackSeq', async () => {
  const calls = [];
  const { model, sheet, dialogs } = createHarness((path, method, body, op, admit, _ack, _p, _r, _t, headers) => {
    const d = deferred();
    calls.push({ path, method: method || 'GET', admit, headers, deferred: d });
    return d.promise;
  });

  sheet.aboutToAppear();
  calls[0].deferred.resolve({ entries: [makeRawEntry('e-a', 'mgr-1 entry')] });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.entries.length, 1);

  // Open confirmRollback dialog under mgr-1, then switch managerOverride to mgr-2 before confirming.
  sheet.confirmRollback(sheet.entries[0]);
  assert.equal(dialogs.length, 1);
  sheet.managerOverride = 'mgr-2';
  sheet.onScopeChanged();
  assert.equal(sheet.entries.length, 0, 'switching managerOverride must immediately clear stale entries');

  // Confirming the stale mgr-1 dialog must NOT send a rollback POST under mgr-2!
  dialogs[0].secondaryButton.action();
  assert.equal(calls.filter((c) => c.method === 'POST').length, 0, 'stale rollback dialog must not dispatch POST after managerOverride change');

  // Resolve mgr-2 GET and start rollback on mgr-2.
  calls[1].deferred.resolve({ entries: [makeRawEntry('e-b', 'mgr-2 entry')] });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  sheet.confirmRollback(sheet.entries[0]);
  dialogs[1].secondaryButton.action();
  const postB = calls.find((c) => c.method === 'POST');
  assert.ok(postB);
  assert.equal(typeof postB.admit, 'function', 'performRollback POST must pass an admit predicate');
  assert.equal(postB.admit(), true);
  assert.equal(sheet.rollingBackId, 'e-b');

  // Switch Hub while postB is in flight -> rollingBackId clears; start rollback on Hub B;
  // when postB settles later, it must NOT clear Hub B's rollingBackId!
  model.switchHub('hub-b', 'mgr-3');
  sheet.managerOverride = '';
  sheet.onScopeChanged();
  assert.equal(sheet.rollingBackId, '', 'Hub switch must clear stale rollingBackId');
  assert.equal(postB.admit(), false, 'Hub switch must invalidate prior rollback admit predicate');

  const getHubB = calls[calls.length - 1];
  getHubB.deferred.resolve({ entries: [makeRawEntry('e-c', 'hub-b entry')] });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  sheet.confirmRollback(sheet.entries[0]);
  dialogs[2].secondaryButton.action();
  assert.equal(sheet.rollingBackId, 'e-c');

  // Settle stale postB now: must not clobber e-c!
  postB.deferred.reject(new HttpFailure(500, 'stale'));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.rollingBackId, 'e-c', 'stale rollback finally must not clear newer rollback rollingBackId');

  // Unmount invalidates in-flight Hub B rollback.
  const postC = calls[calls.length - 1];
  sheet.aboutToDisappear();
  assert.equal(postC.admit(), false, 'aboutToDisappear must invalidate rollback admit');
  assert.equal(sheet.rollingBackId, '');
});

test('going offline bumps loadSeq so earlier in-flight GET cannot repopulate entries', async () => {
  const calls = [];
  const { model, sheet } = createHarness((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method: method || 'GET', admit, deferred: d });
    return d.promise;
  });

  sheet.aboutToAppear();
  assert.equal(calls.length, 1);
  model.connected = false;
  sheet.onScopeChanged();
  assert.equal(calls[0].admit(), false, 'going offline must invalidate prior GET admit');
  // Re-establish connected state without triggering a new fetch (simulating race window).
  model.connected = true;
  calls[0].deferred.resolve({ entries: [makeRawEntry('stale-1', 'stale')] });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.entries.length, 0, 'pre-offline GET must not repopulate entries after loadSeq bump');
  sheet.aboutToDisappear();
});

test('seeded interleaving: 50 seeds of loads, managerOverride/Hub switches, reconnects, rollbacks, and unmount maintain invariants', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const { model, sheet, toasts, dialogs } = createHarness((path, method, body, op, admit, _ack, _p, _r, _t, headers) => {
      const d = deferred();
      pending.push({
        path,
        method: method || 'GET',
        admit,
        tag: `${model.profile.id}:${sheet.managerOverride || model.profile.manager}`,
        deferred: d
      });
      return d.promise;
    });

    sheet.aboutToAppear();
    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.18) {
        model.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b', rng() < 0.5 ? 'mgr-1' : 'mgr-2');
        sheet.onScopeChanged();
      } else if (r < 0.30) {
        sheet.managerOverride = rng() < 0.33 ? '' : (rng() < 0.5 ? 'mgr-x' : 'mgr-y');
        sheet.onScopeChanged();
      } else if (r < 0.40) {
        model.reconnect();
      } else if (r < 0.48) {
        model.connected = !model.connected;
        sheet.onScopeChanged();
      } else if (r < 0.56) {
        sheet.filterReversible = sheet.filterReversible === 'all' ? 'true' : 'all';
        void sheet.loadAudit();
      } else if (r < 0.66 && sheet.entries.length > 0) {
        sheet.confirmRollback(sheet.entries[0]);
      } else if (r < 0.74 && dialogs.length > 0) {
        const dlg = dialogs.splice(Math.floor(rng() * dialogs.length), 1)[0];
        if (rng() < 0.7) dlg.secondaryButton.action();
        else dlg.primaryButton.action();
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (item.method === 'GET') {
          if (rng() < 0.75) {
            item.deferred.resolve({ entries: [makeRawEntry('e1', `${item.tag} item`)] });
          } else {
            item.deferred.reject(new HttpFailure(500, 'err'));
          }
        } else {
          if (rng() < 0.7) item.deferred.resolve({ summary: 'rolled back', entry: { ...makeRawEntry('e1', `${item.tag} item`), rollback_state: 'rolled_back' } });
          else item.deferred.reject(new HttpFailure(409, 'rollback_conflict'));
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    while (pending.length > 0) {
      pending.shift().deferred.reject(new HttpFailure(503, 'drain'));
    }
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));

    assert.equal(sheet.loading, false, `seed=${seed}: loading deadlocked true`);
    assert.equal(sheet.rollingBackId, '', `seed=${seed}: rollingBackId deadlocked non-empty`);
    if (sheet.entries.length > 0) {
      const expectedTag = `${model.profile.id}:${sheet.managerOverride || model.profile.manager}`;
      assert.ok(
        sheet.entries[0].summary.startsWith(expectedTag),
        `seed=${seed}: cross-scope audit entry leaked (${sheet.entries[0].summary} under ${expectedTag})`
      );
    }

    const toastsBeforeUnmount = toasts.length;
    sheet.aboutToDisappear();
    for (const dlg of dialogs) dlg.secondaryButton.action();
    await new Promise((r) => setImmediate(r));
    assert.equal(toasts.length, toastsBeforeUnmount, `seed=${seed}: post-unmount dialog triggered side effects`);
  }
});
