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

const filePerms = await import('../entry/src/main/ets/core/FilePermissions.ts');
const { Wire } = await import('../entry/src/main/ets/models/Wire.ets');

function compileSheet(toastSpy, hapticSpy) {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/FileInfoSheet.ets', import.meta.url),
    'utf8'
  );
  const header = 'export struct FileInfoSheet {';
  const start = raw.indexOf(header);
  const stop = raw.indexOf('  @Builder infoRow(', start);
  assert.ok(start > 0 && stop > start);
  const body = raw
    .slice(start + header.length, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const env = {
    ...filePerms,
    Wire,
    Tokens: { isCompactWidth: () => false },
    nativeEnvironment: { isCompactSlab: false, dark: false },
    pasteboard: {
      MIMETYPE_TEXT_PLAIN: 'text/plain',
      createData: (_t, v) => v,
      getSystemPasteboard: () => ({ setDataSync: () => {} })
    },
    toastCenter: toastSpy,
    Haptics: hapticSpy,
    tr: (k) => k,
    trError: (k) => k
  };
  const js = stripTypeScriptTypes(`class Subject {${body}\n}`, { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), `${js}\nreturn Subject;`)(...Object.values(env));
  return { Cls, raw };
}

function createHarness(statImpl, chmodImpl) {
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
  const { Cls, raw } = compileSheet(toastSpy, hapticSpy);

  let gen = 1;
  let scope = 'hub-a:mgr-1';
  let machineId = 'm1';
  const model = {
    connected: true,
    demo: false,
    features: ['file_chmod'],
    profile: { id: 'hub-a', manager: 'mgr-1' },
    machines: [{ id: 'm1', data: () => ({ home: '/home/u', os: 'linux' }) }, { id: 'm2', data: () => ({ home: '/home/u', os: 'linux' }) }],
    selected: { data: () => ({}) },
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    reconnect() { gen++; },
    switchHub(nextHub) {
      gen++;
      scope = `${nextHub}:mgr-1`;
      model.profile = { id: nextHub, manager: 'mgr-1' };
    }
  };
  const workspace = {
    currentMachineId: () => machineId,
    setMachine(nextM) { machineId = nextM; },
    boundRow: () => model.selected,
    canChmodFiles: () => true,
    statFileInfo: (p) => statImpl(p, { scope, machineId, gen }),
    chmodFile: (p, mode) => chmodImpl(p, mode, { scope, machineId, gen })
  };

  const sheet = new Cls();
  sheet.model = model;
  sheet.workspace = workspace;
  sheet.entry = { path: '/home/u/app.sh', name: 'app.sh', directory: false, symlink: false, linkBroken: false, linkTarget: '', size: 10, mtime: '' };
  sheet.onGoToRealLocation = () => {};
  sheet.onClose = () => {};
  sheet.getUIContext = () => ({
    showAlertDialog(opts) { dialogs.push(opts); }
  });
  return { model, workspace, sheet, toasts, haptics, dialogs, raw };
}

test('FileInfoSheet monitors entry/workspace/model context changes and fences same-path cross-machine stat responses', async () => {
  const stats = [];
  const { model, workspace, sheet, raw } = createHarness(
    (p, meta) => {
      const d = deferred();
      stats.push({ path: p, meta, deferred: d });
      return d.promise;
    },
    async () => 0o644
  );

  assert.match(raw, /@Monitor\([^)]*'entry'[^)]*\)/, 'FileInfoSheet must monitor entry changes');
  assert.match(raw, /@Monitor\([^)]*'model\.profile'[^)]*\)/, 'FileInfoSheet must monitor model.profile changes');

  sheet.aboutToAppear();
  assert.equal(stats.length, 1);
  assert.equal(sheet.loading, true);

  // Switch Hub/machine while same path '/home/u/app.sh' is selected.
  model.switchHub('hub-b');
  workspace.setMachine('m2');
  sheet.onContextChanged();
  assert.equal(stats.length, 2, 'context change must trigger a fresh statFileInfo');

  // Stale Hub A stat resolves after switch: must NOT overwrite Hub B info/modes or clear Hub B loading!
  stats[0].deferred.resolve({ kind: 'file', mode: 0o777, owner: 'hub-a-user', size: 111, hasSize: true });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.info, undefined, 'stale same-path stat from Hub A must not leak into Hub B');
  assert.equal(sheet.loading, true, 'stale stat finally must not clear Hub B loading');

  stats[1].deferred.resolve({ kind: 'file', mode: 0o644, owner: 'hub-b-user', size: 222, hasSize: true });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.info.owner, 'hub-b-user');
  assert.equal(sheet.originalMode, 0o644);
  assert.equal(sheet.loading, false);
  sheet.aboutToDisappear();
});

test('confirmPermissionSave() enforces U1: rejects dialog if draftMode, editing state, entry, or scope changed before confirmation', async () => {
  const chmods = [];
  const { model, sheet, dialogs } = createHarness(
    async () => ({ kind: 'file', mode: 0o644, owner: 'alice', size: 10, hasSize: true }),
    (p, mode) => {
      const d = deferred();
      chmods.push({ path: p, mode, deferred: d });
      return d.promise;
    }
  );

  sheet.aboutToAppear();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  // User starts editing permissions: changes 0644 -> 0755 and opens confirmation dialog.
  sheet.editingPermissions = true;
  sheet.draftMode = 0o755;
  sheet.confirmPermissionSave();
  assert.equal(dialogs.length, 1);

  // Before confirming, draftMode mutates to 0777: confirming the 0755 dialog must NOT chmod 0777!
  sheet.draftMode = 0o777;
  dialogs[0].secondaryButton.action();
  assert.equal(chmods.length, 0, 'confirm dialog must fail closed when draftMode changed after dialog opened');

  // Open a new confirm dialog for 0700, then switch entry before confirming: must NOT chmod the new file!
  sheet.draftMode = 0o700;
  sheet.confirmPermissionSave();
  sheet.entry = { ...sheet.entry, path: '/home/u/other.sh', name: 'other.sh' };
  sheet.onContextChanged();
  dialogs[1].secondaryButton.action();
  assert.equal(chmods.length, 0, 'confirm dialog must fail closed after entry switch');

  // Wait for reload of other.sh, start chmod on other.sh, then switch Hub before chmod finishes:
  // savingMode must clear immediately and not deadlock or fire stale toast.
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  sheet.editingPermissions = true;
  sheet.draftMode = 0o600;
  sheet.confirmPermissionSave();
  dialogs[2].secondaryButton.action();
  assert.equal(chmods.length, 1);
  assert.equal(chmods[0].path, '/home/u/other.sh');
  assert.equal(chmods[0].mode, 0o600);
  assert.equal(sheet.savingMode, true);

  model.switchHub('hub-b');
  sheet.onContextChanged();
  assert.equal(sheet.savingMode, false, 'context change must reset savingMode immediately');

  chmods[0].deferred.resolve(0o600);
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.savingMode, false);
  sheet.aboutToDisappear();
});

test('seeded interleaving: 50 seeds of stat, chmod, confirm dialogs, entry/machine/Hub switches, reconnects, and unmount maintain invariants', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pendingStats = [];
    const pendingChmods = [];
    const { model, workspace, sheet, toasts, dialogs } = createHarness(
      (p, meta) => {
        const d = deferred();
        pendingStats.push({ path: p, owner: `${meta.scope}:${meta.machineId}:${p}`, deferred: d });
        return d.promise;
      },
      (p, mode, meta) => {
        const d = deferred();
        pendingChmods.push({ path: p, mode, meta, deferred: d });
        return d.promise;
      }
    );

    sheet.aboutToAppear();
    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.16) {
        model.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b');
        sheet.onContextChanged();
      } else if (r < 0.28) {
        workspace.setMachine(rng() < 0.5 ? 'm1' : 'm2');
        sheet.onContextChanged();
      } else if (r < 0.40) {
        const name = rng() < 0.5 ? 'a.sh' : 'b.sh';
        sheet.entry = { ...sheet.entry, path: `/home/u/${name}`, name };
        sheet.onContextChanged();
      } else if (r < 0.48) {
        model.reconnect();
      } else if (r < 0.58 && sheet.hasMode) {
        sheet.editingPermissions = true;
        sheet.draftMode = rng() < 0.5 ? 0o755 : 0o600;
        sheet.confirmPermissionSave();
      } else if (r < 0.68 && dialogs.length > 0) {
        const dlg = dialogs.splice(Math.floor(rng() * dialogs.length), 1)[0];
        if (rng() < 0.7) dlg.secondaryButton.action();
        else dlg.primaryButton.action();
      } else if (r < 0.84 && pendingStats.length > 0) {
        const item = pendingStats.splice(Math.floor(rng() * pendingStats.length), 1)[0];
        if (rng() < 0.8) item.deferred.resolve({ kind: 'file', mode: 0o644, owner: item.owner, size: 10, hasSize: true });
        else item.deferred.reject(new Error('stat_fail'));
      } else if (pendingChmods.length > 0) {
        const item = pendingChmods.splice(Math.floor(rng() * pendingChmods.length), 1)[0];
        if (rng() < 0.7) item.deferred.resolve(item.mode);
        else item.deferred.reject(new Error('chmod_fail'));
      }
      await new Promise((r) => setImmediate(r));
    }

    while (pendingStats.length > 0) pendingStats.shift().deferred.reject(new Error('drain'));
    while (pendingChmods.length > 0) pendingChmods.shift().deferred.reject(new Error('drain'));
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));

    assert.equal(sheet.loading, false, `seed=${seed}: loading deadlocked true`);
    assert.equal(sheet.savingMode, false, `seed=${seed}: savingMode deadlocked true`);
    if (sheet.info && sheet.info.owner) {
      const expectedOwner = `${model.scope()}:${workspace.currentMachineId()}:${sheet.entry.path}`;
      assert.equal(
        sheet.info.owner,
        expectedOwner,
        `seed=${seed}: cross-context FileInfoData leaked (${sheet.info.owner} under ${expectedOwner})`
      );
    }

    const toastsBeforeUnmount = toasts.length;
    sheet.aboutToDisappear();
    for (const dlg of dialogs) dlg.secondaryButton.action();
    await new Promise((r) => setImmediate(r));
    assert.equal(toasts.length, toastsBeforeUnmount, `seed=${seed}: post-unmount dialog leaked toast`);
  }
});

test('detached read-only row blocks FileInfoSheet permission editing even when primary selection is writable', async () => {
  const chmods = [];
  const { model, workspace, sheet, dialogs } = createHarness(
    async () => ({ kind: 'file', mode: 0o644, owner: 'alice', size: 10, hasSize: true }),
    async (p, mode) => { chmods.push({ p, mode }); return mode; }
  );
  const detachedReadOnly = { key: () => 'session:m1:A', data: () => ({ read_only: true }) };
  model.selected = { key: () => 'session:m2:B', data: () => ({ read_only: false }) };
  workspace.boundRow = () => detachedReadOnly;
  workspace.canChmodFiles = () => false;
  sheet.row = detachedReadOnly;

  sheet.aboutToAppear();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.equal(sheet.canEditPermissions(), false);
  sheet.editingPermissions = true;
  sheet.draftMode = 0o755;
  sheet.confirmPermissionSave();
  assert.equal(dialogs.length, 0, 'read-only detached row must not open chmod confirmation dialog');
  assert.equal(chmods.length, 0);
  sheet.aboutToDisappear();
});
