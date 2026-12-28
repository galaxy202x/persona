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

const copyCore = await import('../entry/src/main/ets/core/SettingsCopy.ts');
const labsCore = await import('../entry/src/main/ets/core/LabsSettings.ts');
const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');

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
    new URL('../entry/src/main/ets/components/SettingsCopySheet.ets', import.meta.url),
    'utf8'
  );
  const start = raw.indexOf('export struct SettingsCopySheet {') + 'export struct SettingsCopySheet {'.length;
  const stop = raw.indexOf('  build() {', start);
  assert.ok(start > 0 && stop > start);
  const body = raw
    .slice(start, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const toasts = [];
  const env = {
    ...copyCore,
    managerHeader: labsCore.managerHeader,
    ResourceRow,
    Wire,
    HttpFailure: FakeHttpFailure,
    Haptics: { tap() {}, selection() {} },
    toastCenter: {
      success: (m) => toasts.push(['success', m]),
      info: (m) => toasts.push(['info', m]),
      error: (m) => toasts.push(['error', m])
    },
    nativeEnvironment: { isCompactSlab: false },
    formatCount: (_tr, _one, many, n) => `${many}:${n}`,
    tr: (k) => k,
    trError: (k) => k
  };
  const js = stripTypeScriptTypes('class Subject {' + body + '\n}', { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), 'return ' + js)(...Object.values(env));
  return { Cls, raw, toasts };
}

const { Cls: SettingsCopySheet, raw: sheetSrc } = compileSheet();

function makeMgrRow(id, title) {
  const r = ResourceRow.from({ id, title, online: true }, 'manager');
  r.id = id;
  r.title = title;
  r.state = 'online';
  r.isInstallingManager = () => false;
  return r;
}

function makePreviewResponse(sourceRev, targetIds, changedKeys = copyCore.PORTABLE_COPY_KEYS.slice(0, 1)) {
  return {
    source_revision: sourceRev,
    source_values: copyCore.PORTABLE_COPY_KEYS.map((k) => ({ key: k, value: true })),
    targets: targetIds.map((id) => ({
      manager: id,
      revision: `${sourceRev}-${id}`,
      status: 'ok',
      changed_keys: changedKeys
    }))
  };
}

function createModel(callImpl) {
  let gen = 1;
  let scope = 'hub-a:mgr-src';
  let managers = [makeMgrRow('mgr-src', 'Source'), makeMgrRow('mgr-t1', 'Target 1'), makeMgrRow('mgr-t2', 'Target 2')];
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-a', manager: 'mgr-src' },
    rosterDefaultId: 'mgr-src',
    listedManagers: () => managers,
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    repo: () => ({ call: callImpl }),
    reconnect() { gen++; },
    switchHub(nextHub, nextSrc, nextTargets) {
      gen++;
      scope = `${nextHub}:${nextSrc}`;
      model.profile = { id: nextHub, manager: nextSrc };
      model.rosterDefaultId = nextSrc;
      managers = [makeMgrRow(nextSrc, nextSrc)].concat(nextTargets.map((t) => makeMgrRow(t, t)));
    }
  };
  return model;
}

function makeSheet(model, sourceManagerId = '') {
  const s = new SettingsCopySheet();
  s.model = model;
  s.sourceManagerId = sourceManagerId;
  s.sourceManagerName = '';
  s.onClose = () => {};
  return s;
}

test('SettingsCopySheet declares @Monitor for model/profile/connected/sourceManagerId', () => {
  assert.match(
    sheetSrc,
    /@Monitor\([^)]*'model'[^)]*'model\.profile'[^)]*'model\.connected'[^)]*'sourceManagerId'[^)]*\)/
  );
});

test('deselecting all keys bumps previewSeq so in-flight preview cannot repopulate previewResult or sourceValues', async () => {
  const calls = [];
  const model = createModel((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method, body, admit, deferred: d });
    return d.promise;
  });

  const sheet = makeSheet(model);
  sheet.aboutToAppear();
  assert.equal(calls.length, 1);
  assert.equal(typeof calls[0].admit, 'function', 'preview POST must supply an admit predicate');
  assert.equal(calls[0].admit(), true);

  // User unchecks all keys while initial preview is still in flight.
  sheet.selectedKeys = [];
  await sheet.runPreview([], false);
  assert.equal(sheet.previewResult, undefined);
  assert.equal(sheet.previewLoading, false);
  assert.equal(calls[0].admit(), false, 'deselecting all keys must bump previewSeq and invalidate in-flight preview admit');

  // Stale preview resolves late -> MUST NOT repopulate previewResult or sourceValues!
  calls[0].deferred.resolve(makePreviewResponse('rev-1', ['mgr-t1', 'mgr-t2']));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.previewResult, undefined, 'stale preview must not repopulate previewResult after all keys cleared');
  assert.equal(sheet.hasSourceValues, false, 'stale preview must not repopulate sourceValues after all keys cleared');
  sheet.aboutToDisappear();
});

test('toggleKey/toggleTarget are blocked during runApply, and Hub switch resets state + fences stale runApply finally', async () => {
  const calls = [];
  const model = createModel((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method, body, admit, deferred: d });
    return d.promise;
  });

  const sheet = makeSheet(model);
  sheet.aboutToAppear();
  calls[0].deferred.resolve(makePreviewResponse('rev-a', ['mgr-t1', 'mgr-t2']));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.selectedTargets.length, 2);

  // Start apply on Hub A.
  const applyA = sheet.runApply();
  const applyCallA = calls[1];
  assert.equal(sheet.applying, true);
  assert.equal(typeof applyCallA.admit, 'function', 'apply POST must supply an admit predicate');
  assert.equal(applyCallA.admit(), true);

  // While applying, toggleKey and toggleTarget must be ignored (no mutation, no extra preview POST)!
  const keysBefore = sheet.selectedKeys.slice();
  const targetsBefore = sheet.selectedTargets.slice();
  sheet.toggleKey(keysBefore[0]);
  sheet.toggleTarget(targetsBefore[0]);
  assert.deepEqual(sheet.selectedKeys, keysBefore, 'toggleKey must be blocked while applying');
  assert.deepEqual(sheet.selectedTargets, targetsBefore, 'toggleTarget must be blocked while applying');
  assert.equal(calls.length, 2, 'toggleKey during apply must not fire preview POST');

  // Switch to Hub B -> resets Hub A state, loads Hub B preview, and starts Hub B apply.
  model.switchHub('hub-b', 'mgr-b-src', ['mgr-b-t1']);
  sheet.onContextChanged();
  assert.equal(sheet.applying, false, 'Hub switch must reset applying=false');
  assert.equal(sheet.previewResult, undefined, 'Hub switch must clear Hub A previewResult');
  assert.equal(sheet.hasSourceValues, false, 'Hub switch must clear Hub A sourceValues');
  assert.deepEqual(sheet.selectedTargets, [], 'Hub switch must clear Hub A selectedTargets');
  assert.equal(applyCallA.admit(), false, 'Hub A apply admit must fail after Hub switch');

  const previewB = calls[2];
  previewB.deferred.resolve(makePreviewResponse('rev-b', ['mgr-b-t1']));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  const applyB = sheet.runApply();
  const applyCallB = calls[3];
  assert.equal(sheet.applying, true);

  // Stale Hub A apply rejects -> MUST NOT clear Hub B's applying=true!
  applyCallA.deferred.reject(new Error('closed'));
  await applyA;
  assert.equal(sheet.applying, true, 'stale Hub A runApply finally must not clear Hub B applying lock');

  applyCallB.deferred.resolve(makePreviewResponse('rev-b', ['mgr-b-t1']));
  await applyB;
  assert.equal(sheet.applying, false);
  sheet.aboutToDisappear();
});

test('seeded interleaving: 50 seeds of previews, key/target toggles, applies, reconnects, and Hub switches never leak flags or cross-Hub state', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const model = createModel((path, method, body, op, admit) => {
      const d = deferred();
      pending.push({ path, admit, hub: model.profile.id, targets: model.listedManagers().slice(1).map((m) => m.id), deferred: d });
      return d.promise;
    });

    const sheet = makeSheet(model);
    sheet.aboutToAppear();
    const ops = [];

    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.22) {
        const k = copyCore.PORTABLE_COPY_KEYS[Math.floor(rng() * copyCore.PORTABLE_COPY_KEYS.length)];
        sheet.toggleKey(k);
      } else if (r < 0.36) {
        const tgts = model.listedManagers().slice(1).map((m) => m.id);
        if (tgts.length > 0) sheet.toggleTarget(tgts[Math.floor(rng() * tgts.length)]);
      } else if (r < 0.52) {
        ops.push(sheet.runApply());
      } else if (r < 0.62) {
        model.reconnect();
      } else if (r < 0.72) {
        if (rng() < 0.5) model.switchHub('hub-a', 'mgr-src', ['mgr-t1', 'mgr-t2']);
        else model.switchHub('hub-b', 'mgr-b-src', ['mgr-b-t1']);
        if (typeof sheet.onContextChanged === 'function') sheet.onContextChanged();
      } else if (r < 0.78) {
        model.connected = !model.connected;
        if (typeof sheet.onContextChanged === 'function') sheet.onContextChanged();
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (rng() < 0.7) {
          item.deferred.resolve(makePreviewResponse(`${item.hub}-rev`, item.targets));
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
    await new Promise((r) => setImmediate(r));

    assert.equal(sheet.previewLoading, false, `seed=${seed}: previewLoading leaked true`);
    assert.equal(sheet.applying, false, `seed=${seed}: applying leaked true`);
    if (sheet.previewResult) {
      assert.ok(
        sheet.previewResult.source_revision.startsWith(model.profile.id),
        `seed=${seed}: cross-Hub previewResult leaked (${sheet.previewResult.source_revision} under ${model.profile.id})`
      );
    }
    sheet.aboutToDisappear();
  }
});
