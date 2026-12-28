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
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ts') && url.includes('/entry/src/main/ets/')) {
      return {
        format: 'module',
        source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' }),
        shortCircuit: true
      };
    }
    return next(url, context);
  }
});

const remoteFileEdit = await import('../entry/src/main/ets/core/RemoteFileEdit.ts');

function compileFileEditSheet() {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/FileEditSheet.ets', import.meta.url),
    'utf8'
  );
  const helpers = raw
    .slice(0, raw.indexOf('@ComponentV2'))
    .replace(/^import[\s\S]*?;\s*/gm, '')
    .replaceAll('export ', '');
  const body = raw
    .split('export struct FileEditSheet {')[1]
    .split('  build() {')[0]
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');
  const hapticsCalls = [];
  const toastCalls = [];
  const env = {
    ...remoteFileEdit,
    Haptics: {
      selection() { hapticsCalls.push('selection'); },
      success() { hapticsCalls.push('success'); }
    },
    toastCenter: {
      success(msg) { toastCalls.push({ kind: 'success', msg }); }
    },
    nativeEnvironment: { isCompactSlab: false },
    Tokens: { isCompactWidth: () => false },
    tr: (k) => k,
    trError: (k) => k
  };
  const js = stripTypeScriptTypes(helpers + '\nclass Subject {' + body + '\n}', { mode: 'transform' });
  const { Subject: Cls, FileEditDismissal } = new Function(...Object.keys(env), js + '\nreturn { Subject, FileEditDismissal };')(...Object.values(env));
  return { Cls, FileEditDismissal, hapticsCalls, toastCalls };
}

const { Cls: FileEditSheet, FileEditDismissal, hapticsCalls, toastCalls } = compileFileEditSheet();

function makeWorkspace(overrides = {}) {
  return {
    selectedFile: '/repo/a.txt',
    selectedFileName: 'a.txt',
    selectedFileText: 'hello\n',
    selectedFileRevision: 'rev-1',
    selectedFileMtime: 'm1',
    selectedFileSha256: 'sha-1',
    currentPath: '/repo',
    cwd: '/repo',
    fileError: '',
    isCurrent: () => true,
    currentTarget: () => 'target-1',
    currentRevision: () => 1,
    fileSelectionRevision: () => 1,
    folderSelectionRevision: () => 1,
    fileEditEligibility: () => ({ editable: true, reasonKey: '' }),
    canWriteTextFiles: () => true,
    loadMachineFilePreview: async () => ({
      ok: true,
      preview: {
        name: 'a.txt',
        text: 'hello\n',
        binary: false,
        truncated: false,
        editable: true,
        size: 6,
        mtime: 'm1',
        sha256: 's1',
        revision: 'r1'
      },
      error: ''
    }),
    saveMachineFileContent: async () => ({
      ok: true, status: 200, sensitiveConfirmationRequired: false, sensitiveReason: '',
      revision: 'r2', mtime: 'm2', sha256: 's2', error: ''
    }),
    writeQuickFile: async (path) => ({ ok: true, status: 200, path, revision: 'rev-2', mtime: 'm2', error: '' }),
    saveSelectedAsCopy: async () => ({ ok: true, status: 200, path: '/repo/a copy.txt', revision: 'rev-2', mtime: 'm2', error: '' }),
    reloadSelectedFile: async () => true,
    ...overrides
  };
}

test('unmounting while save(), saveAsCopy(), or reloadRemote() is in flight must not invoke onSaved/onClose/toasts or start conflict preview', async () => {
  hapticsCalls.length = 0;
  toastCalls.length = 0;

  // Case 1: CAS save resolves after unmount
  const casSaveGate = deferred();
  let savedEvents = 0;
  let closeEvents = 0;
  let previewCalls = 0;

  const ws1 = makeWorkspace({
    loadMachineFilePreview: async () => {
      previewCalls++;
      return {
        ok: true,
        preview: { name: 'a.txt', text: 'v0', binary: false, truncated: false, editable: true, size: 2, mtime: 'm1', sha256: 's1', revision: 'r1' },
        error: ''
      };
    },
    saveMachineFileContent: () => casSaveGate.promise
  });

  const sheet1 = new FileEditSheet();
  sheet1.workspace = ws1;
  sheet1.dismissal = new FileEditDismissal();
  sheet1.mode = 'cas';
  sheet1.onSaved = () => { savedEvents++; };
  sheet1.onClose = () => { closeEvents++; };
  sheet1.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(previewCalls, 1);

  sheet1.draftText = 'v1';
  const saveP = sheet1.save(false, false);
  sheet1.aboutToDisappear();

  casSaveGate.resolve({ ok: true, status: 200, sensitiveConfirmationRequired: false, sensitiveReason: '', revision: 'r2', mtime: 'm2', sha256: 's2', error: '' });
  await saveP;
  assert.equal(savedEvents, 0, 'unmounted save() must not call onSaved');
  assert.equal(closeEvents, 0, 'unmounted save() must not call onClose');
  assert.equal(toastCalls.length, 0, 'unmounted save() must not show toast');
  assert.equal(hapticsCalls.length, 0, 'unmounted save() must not fire haptics');

  // Case 2: CAS 409 conflict resolves after unmount -> must NOT spawn inspectCasRemoteVersion
  const conflictGate = deferred();
  const ws2 = makeWorkspace({
    loadMachineFilePreview: async () => {
      previewCalls++;
      return {
        ok: true,
        preview: { name: 'a.txt', text: 'v0', binary: false, truncated: false, editable: true, size: 2, mtime: 'm1', sha256: 's1', revision: 'r1' },
        error: ''
      };
    },
    saveMachineFileContent: () => conflictGate.promise
  });
  const sheet2 = new FileEditSheet();
  sheet2.workspace = ws2;
  sheet2.dismissal = new FileEditDismissal();
  sheet2.mode = 'cas';
  sheet2.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();
  const previewsBeforeConflict = previewCalls;

  sheet2.draftText = 'v1';
  const conflictSaveP = sheet2.save(false, false);
  sheet2.aboutToDisappear();
  conflictGate.resolve({
    ok: false, status: 409, conflict: { code: 'file_changed' },
    sensitiveConfirmationRequired: false, sensitiveReason: '', revision: '', mtime: '', sha256: '', error: 'file_changed'
  });
  await conflictSaveP;
  assert.equal(previewCalls, previewsBeforeConflict, 'unmounted 409 response must not spawn inspectCasRemoteVersion');

  // Case 3: saveAsCopy resolves after unmount
  const copyGate = deferred();
  const ws3 = makeWorkspace({ saveSelectedAsCopy: () => copyGate.promise });
  const sheet3 = new FileEditSheet();
  sheet3.workspace = ws3;
  sheet3.dismissal = new FileEditDismissal();
  sheet3.mode = 'edit';
  sheet3.onSaved = () => { savedEvents++; };
  sheet3.onClose = () => { closeEvents++; };
  sheet3.aboutToAppear();

  const copyP = sheet3.saveAsCopy();
  sheet3.aboutToDisappear();
  copyGate.resolve({ ok: true, status: 200, path: '/repo/a copy.txt', revision: 'r2', mtime: 'm2', error: '' });
  await copyP;
  assert.equal(savedEvents, 0, 'unmounted saveAsCopy() must not call onSaved');
  assert.equal(closeEvents, 0, 'unmounted saveAsCopy() must not call onClose');

  // Case 4: reloadRemote resolves after unmount
  const reloadGate = deferred();
  const ws4 = makeWorkspace({
    reloadSelectedFile: async () => {
      const ok = await reloadGate.promise;
      ws4.selectedFileText = 'remote-updated';
      return ok;
    }
  });
  const sheet4 = new FileEditSheet();
  sheet4.workspace = ws4;
  sheet4.dismissal = new FileEditDismissal();
  sheet4.mode = 'edit';
  sheet4.aboutToAppear();
  const reloadP = sheet4.reloadRemote();
  sheet4.aboutToDisappear();
  reloadGate.resolve(true);
  await reloadP;
  assert.equal(sheet4.draftText, 'hello\n', 'unmounted reloadRemote() must not overwrite draftText');
  assert.equal(hapticsCalls.length, 0, 'unmounted reloadRemote() must not fire haptics');
});

test('edits typed while save() is in flight must not be marked saved or discarded by onClose()', async () => {
  const saveGate = deferred();
  let savedText = '';
  let closeCalls = 0;
  let savedCalls = 0;

  const ws = makeWorkspace({
    writeQuickFile: (_path, text) => {
      savedText = text;
      return saveGate.promise;
    }
  });

  const sheet = new FileEditSheet();
  sheet.workspace = ws;
  sheet.dismissal = new FileEditDismissal();
  sheet.mode = 'edit';
  sheet.onSaved = () => { savedCalls++; };
  sheet.onClose = () => { closeCalls++; };
  sheet.aboutToAppear();

  sheet.draftText = 'v1';
  const saveP = sheet.save(false, false);
  assert.equal(savedText, 'v1');

  // User types additional characters while the network save is still in flight.
  sheet.draftText = 'v1 + unsaved v2';
  saveGate.resolve({ ok: true, status: 200, path: '/repo/a.txt', revision: 'rev-2', mtime: 'm2', error: '' });
  await saveP;

  assert.equal(sheet.baselineBody, 'v1', 'baselineBody must reflect the submitted snapshot v1, not unsubmitted v2');
  assert.equal(sheet.isDirty, true, 'sheet must remain dirty when draftText diverged during in-flight save');
  assert.equal(closeCalls, 0, 'sheet must not auto-close and discard edits typed during in-flight save');
  assert.equal(savedCalls, 0, 'parent sheet dismissal callback must wait until latest edits are saved');
});

test('inspectCasRemoteVersion bumping previewSeq must not wedge loadingCas, and transport throws must be caught cleanly', async () => {
  const casLoadGate = deferred();
  let callNum = 0;

  const ws = makeWorkspace({
    loadMachineFilePreview: async () => {
      callNum++;
      if (callNum === 1) return casLoadGate.promise;
      throw new Error('transport_reset');
    },
    writeQuickFile: async () => { throw new Error('unexpected_network_throw'); },
    saveSelectedAsCopy: async () => { throw new Error('unexpected_copy_throw'); },
    reloadSelectedFile: async () => { throw new Error('unexpected_reload_throw'); }
  });

  const sheet = new FileEditSheet();
  sheet.workspace = ws;
  sheet.dismissal = new FileEditDismissal();
  sheet.mode = 'cas';
  sheet.aboutToAppear();
  assert.equal(sheet.loadingCas, true);

  // Trigger a conflict preview while initial CAS load is in flight (must not wedge loadingCas or throw unhandled).
  await assert.doesNotReject(() => sheet.inspectCasRemoteVersion('/repo/a.txt'));
  casLoadGate.resolve({
    ok: true,
    preview: { name: 'a.txt', text: 'v0', binary: false, truncated: false, editable: true, size: 2, mtime: 'm1', sha256: 's1', revision: 'r1' },
    error: ''
  });
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(sheet.loadingCas, false, 'loadingCas must not remain wedged after inspectCasRemoteVersion ran');

  // Unexpected rejections from workspace methods must not cause unhandled rejections and must release saving.
  const sheetEdit = new FileEditSheet();
  sheetEdit.workspace = ws;
  sheetEdit.dismissal = new FileEditDismissal();
  sheetEdit.mode = 'edit';
  sheetEdit.aboutToAppear();
  sheetEdit.draftText = 'edited';
  await assert.doesNotReject(() => sheetEdit.save(false, false));
  assert.equal(sheetEdit.saving, false);
  assert.ok(sheetEdit.errorText.length > 0);

  await assert.doesNotReject(() => sheetEdit.saveAsCopy());
  assert.equal(sheetEdit.saving, false);
  assert.ok(sheetEdit.errorText.length > 0);

  await assert.doesNotReject(() => sheetEdit.reloadRemote());
  assert.equal(sheetEdit.saving, false);
  assert.ok(sheetEdit.errorText.length > 0);
});

test('deterministic 50-seed interleaving: CAS loads, saves, conflicts, copies, reloads, edits, and unmounts never wedge flags or fire post-unmount callbacks', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rand = makeRng(seed);
    const pending = [];
    let draining = false;
    let mountedNow = false;
    let postUnmountCallbacks = 0;

    const ws = makeWorkspace({
      loadMachineFilePreview: (_path, _root, apply) => {
        if (draining) {
          return Promise.resolve({
            ok: true,
            preview: { name: 'a.txt', text: `seed-${seed}`, binary: false, truncated: false, editable: true, size: 8, mtime: 'm1', sha256: 's1', revision: 'r1' },
            error: ''
          });
        }
        const d = deferred();
        pending.push({ kind: apply ? 'casLoad' : 'conflictPreview', d });
        return d.promise;
      },
      saveMachineFileContent: (_path, text) => {
        if (draining) {
          return Promise.resolve({ ok: true, status: 200, sensitiveConfirmationRequired: false, sensitiveReason: '', revision: 'r2', mtime: 'm2', sha256: 's2', error: '' });
        }
        const d = deferred();
        pending.push({ kind: 'casSave', text, d });
        return d.promise;
      },
      writeQuickFile: (path, text) => {
        if (draining) return Promise.resolve({ ok: true, status: 200, path, revision: 'r2', mtime: 'm2', error: '' });
        const d = deferred();
        pending.push({ kind: 'quickSave', path, text, d });
        return d.promise;
      },
      saveSelectedAsCopy: () => {
        if (draining) return Promise.resolve({ ok: true, status: 200, path: '/repo/a copy.txt', revision: 'r2', mtime: 'm2', error: '' });
        const d = deferred();
        pending.push({ kind: 'copy', d });
        return d.promise;
      },
      reloadSelectedFile: () => {
        if (draining) return Promise.resolve(true);
        const d = deferred();
        pending.push({ kind: 'reload', d });
        return d.promise;
      }
    });

    const sheet = new FileEditSheet();
    sheet.workspace = ws;
    sheet.dismissal = new FileEditDismissal();
    sheet.mode = seed % 2 === 0 ? 'cas' : 'edit';
    sheet.onSaved = () => { if (!mountedNow) postUnmountCallbacks++; };
    sheet.onClose = () => { if (!mountedNow) postUnmountCallbacks++; };

    mountedNow = true;
    sheet.aboutToAppear();
    const ops = [];

    for (let step = 0; step < 26; step++) {
      const r = rand();
      if (r < 0.16) {
        sheet.draftText = `draft-${seed}-${step}`;
      } else if (r < 0.32) {
        ops.push(sheet.save(rand() < 0.2, rand() < 0.2));
      } else if (r < 0.44) {
        ops.push(sheet.saveAsCopy());
      } else if (r < 0.56) {
        ops.push(sheet.reloadRemote());
      } else if (r < 0.64) {
        if (mountedNow) {
          mountedNow = false;
          sheet.aboutToDisappear();
        } else {
          mountedNow = true;
          sheet.aboutToAppear();
        }
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const [req] = pending.splice(idx, 1);
        const roll = rand();
        if (roll < 0.2) {
          req.d.reject(new Error('net_err'));
        } else if (req.kind === 'casLoad' || req.kind === 'conflictPreview') {
          req.d.resolve({
            ok: true,
            preview: { name: 'a.txt', text: `remote-${step}`, binary: false, truncated: false, editable: true, size: 10, mtime: `m-${step}`, sha256: `s-${step}`, revision: `r-${step}` },
            error: ''
          });
        } else if (req.kind === 'casSave') {
          if (roll < 0.45) {
            req.d.resolve({ ok: false, status: 409, conflict: { code: 'file_changed' }, sensitiveConfirmationRequired: false, sensitiveReason: '', revision: '', mtime: '', sha256: '', error: 'file_changed' });
          } else {
            req.d.resolve({ ok: true, status: 200, sensitiveConfirmationRequired: false, sensitiveReason: '', revision: `r-${step}`, mtime: `m-${step}`, sha256: `s-${step}`, error: '' });
          }
        } else if (req.kind === 'quickSave') {
          req.d.resolve({ ok: true, status: 200, path: req.path, revision: `r-${step}`, mtime: `m-${step}`, error: '' });
        } else if (req.kind === 'copy') {
          req.d.resolve({ ok: true, status: 200, path: '/repo/a copy.txt', revision: `r-${step}`, mtime: `m-${step}`, error: '' });
        } else {
          req.d.resolve(true);
        }
        await Promise.resolve();
        await Promise.resolve();
      }
    }

    draining = true;
    while (pending.length > 0) {
      pending.shift().d.reject(new Error('drain'));
      await Promise.resolve();
      await Promise.resolve();
    }
    await Promise.allSettled(ops);

    assert.equal(postUnmountCallbacks, 0, `seed ${seed}: onSaved/onClose must never fire after unmount`);
    assert.equal(sheet.saving, false, `seed ${seed}: saving must not wedge after drain`);
    assert.equal(sheet.loadingCas, false, `seed ${seed}: loadingCas must not wedge after drain`);
  }
});
