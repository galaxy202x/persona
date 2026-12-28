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

const needsYouTime = await import('../entry/src/main/ets/core/NeedsYouTime.ts');

function compileComponent(envOverrides) {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/PhoneAlarmsSettings.ets', import.meta.url),
    'utf8'
  );
  const header = 'export struct PhoneAlarmsSettings {';
  const start = raw.indexOf(header);
  const stop = raw.indexOf('  @Builder group(', start);
  assert.ok(start > 0 && stop > start);
  const body = raw
    .slice(start + header.length, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const env = {
    ...needsYouTime,
    nativeEnvironment: { isCompactSlab: false, dark: false },
    phoneAlarmChanges: { revision: 0 },
    i18n: { System: { getSystemLanguage: () => 'en' } },
    preferences: { getPreferencesSync: () => ({ getSync: () => false, putSync: () => {}, flush: async () => {} }) },
    tr: (k) => k,
    trError: (k) => k,
    ...envOverrides
  };
  const js = stripTypeScriptTypes(`class Subject {${body}\n}`, { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), `${js}\nreturn Subject;`)(...Object.values(env));
  return { Cls, raw };
}

function makeAlarm(id, kind = 'alarm', label = 'Wake') {
  return {
    id,
    kind,
    label,
    time: '08:00',
    days: [],
    endsAt: '',
    seconds: 60,
    identity: () => `${kind}:${id}`
  };
}

function createHarness(ops) {
  const dialogs = [];
  let featureContextCalls = 0;
  const { Cls } = compileComponent({
    deviceFeatures: { context: () => { featureContextCalls++; } },
    reminderAgentManager: ops.reminderAgentManager,
    notificationManager: ops.notificationManager,
    phoneAlarmGranted: ops.phoneAlarmGranted,
    nativeAlarmRows: ops.nativeAlarmRows,
    cancelNativeAlarm: ops.cancelNativeAlarm
  });

  const view = new Cls();
  view.active = true;
  view.elevated = false;
  view.getUIContext = () => ({
    getHostContext: () => ({}),
    showAlertDialog: (opts) => dialogs.push(opts)
  });
  return { view, dialogs, getFeatureContextCalls: () => featureContextCalls };
}

test('watch() re-subscribes when active returns during in-flight unsubscribeReminderState()', async (t) => {
  const subCalls = [];
  const unsubCalls = [];
  const { view } = createHarness({
    reminderAgentManager: {
      subscribeReminderState: () => {
        const d = deferred();
        subCalls.push(d);
        return d.promise;
      },
      unsubscribeReminderState: () => {
        const d = deferred();
        unsubCalls.push(d);
        return d.promise;
      }
    },
    notificationManager: {
      openNotificationSettingsWithResult: async () => {},
      requestEnableNotification: async () => {}
    },
    phoneAlarmGranted: async () => true,
    nativeAlarmRows: async () => [],
    cancelNativeAlarm: async () => {}
  });

  t.after(() => view.aboutToDisappear());
  view.aboutToAppear();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(subCalls.length, 1);

  // User leaves while subscribeReminderState is in flight -> active=false.
  view.active = false;
  view.changed();
  // subscribeReminderState resolves while inactive -> enters else await unsubscribeReminderState().
  subCalls[0].resolve();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(unsubCalls.length, 1);

  // User returns BEFORE unsubscribeReminderState resolves -> refresh() runs and calls watch() while listening=true.
  view.active = true;
  view.changed();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  // unsubscribeReminderState now completes: watch() must re-subscribe instead of permanently dying!
  unsubCalls[0].resolve();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(subCalls.length, 2, 'watch() must re-subscribe after active returns during unsubscribe');
  subCalls[1].resolve();
  await new Promise((r) => setImmediate(r));
  assert.equal(view.listened, true);
  view.aboutToDisappear();
});

test('confirmDelete(), remove(), and authorize() fence stale dialogs, admit checks, errors, and post-unmount feature refreshes', async (t) => {
  const cancels = [];
  const authDeferred = deferred();
  let rows = [makeAlarm('a1', 'alarm', 'Morning')];
  const { view, dialogs, getFeatureContextCalls } = createHarness({
    reminderAgentManager: {
      subscribeReminderState: async () => {},
      unsubscribeReminderState: async () => {}
    },
    notificationManager: {
      openNotificationSettingsWithResult: () => authDeferred.promise,
      requestEnableNotification: () => authDeferred.promise
    },
    phoneAlarmGranted: async () => true,
    nativeAlarmRows: async () => rows.slice(),
    cancelNativeAlarm: (row, admit) => {
      const d = deferred();
      cancels.push({ row, admit, deferred: d });
      return d.promise;
    }
  });

  t.after(() => view.aboutToDisappear());
  view.aboutToAppear();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(view.alarms.length, 1);

  // Open delete confirmation dialog, then navigate away and back (bumping serial) before tapping Delete.
  view.confirmDelete(view.alarms[0]);
  assert.equal(dialogs.length, 1);
  view.active = false;
  view.changed();
  view.active = true;
  view.changed();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  // Confirming the stale dialog from prior visit must fail closed!
  dialogs[0].secondaryButton.action();
  assert.equal(cancels.length, 0, 'stale confirmDelete dialog must not delete after visibility cycle');

  // Open fresh dialog and confirm -> starts cancelNativeAlarm.
  view.confirmDelete(view.alarms[0]);
  dialogs[1].secondaryButton.action();
  assert.equal(cancels.length, 1);
  assert.equal(cancels[0].admit(), true);

  // Leave and return while cancelNativeAlarm is still in flight -> admit must become false and stale failure must NOT overwrite fresh view's error!
  view.active = false;
  view.changed();
  view.active = true;
  view.changed();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(cancels[0].admit(), false, 'visibility cycle must invalidate in-flight cancelNativeAlarm admit predicate');
  assert.equal(view.busy, false, 'visibility cycle must clear busy so fresh visit is not blocked');

  cancels[0].deferred.reject(new Error('stale_cancel'));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(view.error, '', 'stale remove() failure from prior visit must not overwrite fresh view error');

  // Start authorize() then unmount before it resolves -> must NOT call features.context() post-unmount!
  view.permission = 'ask';
  const authPromise = view.authorize();
  view.aboutToDisappear();
  authDeferred.resolve();
  await authPromise;
  assert.equal(getFeatureContextCalls(), 0, 'authorize() finishing after unmount must not call features.context()');
});

test('seeded interleaving: 50 seeds of refresh, watch/unwatch, delete dialogs, authorize, visibility toggles, and unmount maintain invariants', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pendingSubs = [];
    const pendingUnsubs = [];
    const pendingCancels = [];
    const pendingAuth = [];
    let granted = true;
    let activeSubs = 0;

    const { view, dialogs } = createHarness({
      reminderAgentManager: {
        subscribeReminderState: () => {
          const d = deferred();
          pendingSubs.push(d);
          return d.promise.then(() => { activeSubs++; });
        },
        unsubscribeReminderState: () => {
          const d = deferred();
          pendingUnsubs.push(d);
          return d.promise.then(() => { activeSubs = Math.max(0, activeSubs - 1); });
        }
      },
      notificationManager: {
        openNotificationSettingsWithResult: () => {
          const d = deferred();
          pendingAuth.push(d);
          return d.promise;
        },
        requestEnableNotification: () => {
          const d = deferred();
          pendingAuth.push(d);
          return d.promise;
        }
      },
      phoneAlarmGranted: async () => granted,
      nativeAlarmRows: async () => [makeAlarm('a1')],
      cancelNativeAlarm: (row, admit) => {
        const d = deferred();
        pendingCancels.push({ row, admit, deferred: d });
        return d.promise;
      }
    });

    view.aboutToAppear();
    try {
      for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.20) {
        view.active = !view.active;
        view.changed();
      } else if (r < 0.30) {
        granted = !granted;
        view.changes.revision++;
        view.changed();
      } else if (r < 0.42 && view.alarms.length > 0) {
        view.confirmDelete(view.alarms[0]);
      } else if (r < 0.52 && dialogs.length > 0) {
        const dlg = dialogs.splice(Math.floor(rng() * dialogs.length), 1)[0];
        if (rng() < 0.7) dlg.secondaryButton.action();
        else dlg.primaryButton.action();
      } else if (r < 0.60) {
        void view.authorize();
      } else if (r < 0.72 && pendingSubs.length > 0) {
        const d = pendingSubs.shift();
        if (rng() < 0.85) d.resolve(); else d.reject(new Error('sub_err'));
      } else if (r < 0.82 && pendingUnsubs.length > 0) {
        pendingUnsubs.shift().resolve();
      } else if (r < 0.92 && pendingCancels.length > 0) {
        const item = pendingCancels.shift();
        if (rng() < 0.7) item.deferred.resolve(); else item.deferred.reject(new Error('cancel_err'));
      } else if (pendingAuth.length > 0) {
        pendingAuth.shift().resolve();
      }
      await new Promise((r) => setImmediate(r));
    }

    // Stabilize while active & granted, then drain everything.
    view.active = true;
    granted = true;
    view.changed();
    for (let drain = 0; drain < 6; drain++) {
      while (pendingSubs.length > 0) pendingSubs.shift().resolve();
      while (pendingUnsubs.length > 0) pendingUnsubs.shift().resolve();
      while (pendingCancels.length > 0) pendingCancels.shift().deferred.reject(new Error('drain'));
      while (pendingAuth.length > 0) pendingAuth.shift().resolve();
      await new Promise((r) => setImmediate(r));
    }

      assert.equal(view.busy, false, `seed=${seed}: busy deadlocked true`);
      assert.equal(view.listened, true, `seed=${seed}: reminder listener lost after active/granted stabilization`);
    } finally {
      view.aboutToDisappear();
    }
    for (let drain = 0; drain < 4; drain++) {
      while (pendingSubs.length > 0) pendingSubs.shift().resolve();
      while (pendingUnsubs.length > 0) pendingUnsubs.shift().resolve();
      await new Promise((r) => setImmediate(r));
    }
    assert.equal(view.listened, false, `seed=${seed}: listener remained marked active after unmount`);
  }
});
