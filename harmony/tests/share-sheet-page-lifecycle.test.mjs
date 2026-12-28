import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});

const ShareFlow = await import('../entry/src/main/ets/core/ShareExtensionFlow.ts');
const sheetPath = new URL('../entry/src/main/ets/pages/ShareSheetPage.ets', import.meta.url);

function loadShareSheetHarness({
  onCancelShareHandoff = async () => 'withdrawn',
  onStageShareHandoff = async () => true,
  onLoadShareTargets = async () => [],
  onExtractTextAndEntities = async () => ({
    ocrSupported: true,
    ocrText: '',
    prefill: { todoTitle: '', dueDate: '', dueAt: '', location: '', urls: [], emails: [] }
  }),
  onGenerateUuid = () => 'tok-1',
  onStartAbility = async () => {},
  throwStorageUIContext = false
} = {}) {
  const source = readFileSync(sheetPath, 'utf8');
  const structStart = source.indexOf('struct ShareSheetPage {');
  const buildStart = source.indexOf('  build() {', structStart);
  assert.ok(structStart > 0 && buildStart > structStart);

  const bodySrc = source
    .slice(source.indexOf('{', structStart) + 1, buildStart)
    .replace(/@Local\s+/g, '');

  const terminateCalls = [];
  const cancelCalls = [];

  const deps = {
    ...ShareFlow,
    emptyPayload: () => ShareFlow.normalizeShareExtensionPayload([]),
    ShareExtensionPreFill: {
      isOcrAvailable: () => true,
      extractTextAndEntities: (...args) => onExtractTextAndEntities(...args)
    },
    cancelShareHandoff: async (host, token) => {
      cancelCalls.push(token);
      return onCancelShareHandoff(host, token);
    },
    stageShareHandoff: (...args) => onStageShareHandoff(...args),
    loadShareTargetsFromLocalStore: (...args) => onLoadShareTargets(...args),
    nativeEnvironment: { isCompactSlab: false, fontScale: 1, update() {} },
    Strings: { bind() {} },
    Haptics: { selection() {}, tap() {} },
    formatCount: (_tr, _one, other, n) => `${other}:${n}`,
    tr: (k) => k,
    util: { generateRandomUUID: () => onGenerateUuid() },
    systemShare: { ShareAbilityResultCode: { CLOSE: 1, BACK: 0 } },
    canIUse: () => true
  };

  const wrapped = `class ShareSheetHarness {
  ${bodySrc}
  getUIContext() {
    if (getThrowStorageUIContext()) throw new Error('ui_context_detached');
    return {
      getHostContext: () => this._mockHost,
      getSharedLocalStorage: () => this._mockStorage
    };
  }
}`;

  const Sheet = new Function(
    ...Object.keys(deps),
    'getThrowStorageUIContext',
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn ShareSheetHarness;'
  )(...Object.values(deps), () => throwStorageUIContext);

  const sheet = new Sheet();
  sheet.alive = true;
  sheet.hostContext = {
    applicationInfo: { name: 'com.example.persona' },
    startAbility: (...args) => onStartAbility(...args)
  };
  sheet.session = {
    async terminateSelfWithResult(res) {
      terminateCalls.push(res.resultCode);
    },
    async terminateSelf() {
      terminateCalls.push(-1);
    }
  };
  sheet._mockHost = sheet.hostContext;
  sheet._mockStorage = null;

  return { sheet, terminateCalls, cancelCalls };
}

test('ShareSheetPage withdraws pending withdrawalToken on Cancel/Close before terminating and prevents double-terminate', async () => {
  let resolveCancel;
  const cancelGate = new Promise((r) => { resolveCancel = r; });
  const { sheet, terminateCalls, cancelCalls } = loadShareSheetHarness({
    onStartAbility: async () => { throw new Error('launch_failed'); },
    onCancelShareHandoff: async () => {
      if (cancelCalls.length === 1) return 'retry';
      return cancelGate;
    }
  });

  sheet.draftInput = 'Shared note';
  await sheet.handlePrimaryAction();
  assert.equal(sheet.withdrawalToken, 'tok-1', 'retry withdrawal must retain withdrawalToken');
  assert.equal(terminateCalls.length, 0);

  // User taps Cancel (or Close) twice while withdrawal retries.
  sheet.terminateSession(false);
  sheet.terminateSession(false);
  assert.deepEqual(cancelCalls, ['tok-1', 'tok-1'], 'Cancel must retry cancelShareHandoff once for pending withdrawalToken');
  assert.equal(terminateCalls.length, 0, 'session must not terminate before pending withdrawal settles');

  resolveCancel('withdrawn');
  await new Promise(setImmediate);
  assert.deepEqual(terminateCalls, [0], 'session must terminate once after withdrawal completes');
  assert.equal(sheet.withdrawalToken, '');
});

test('ShareSheetPage.aboutToDisappear fires best-effort cancelShareHandoff when dismissed with pending withdrawalToken', async () => {
  const { sheet, cancelCalls } = loadShareSheetHarness({
    onStartAbility: async () => { throw new Error('launch_failed'); },
    onCancelShareHandoff: async () => (cancelCalls.length === 1 ? 'retry' : 'withdrawn')
  });

  sheet.draftInput = 'Shared note';
  await sheet.handlePrimaryAction();
  assert.equal(sheet.withdrawalToken, 'tok-1');

  sheet.aboutToDisappear();
  await Promise.resolve();
  assert.deepEqual(cancelCalls, ['tok-1', 'tok-1'], 'aboutToDisappear must cancel orphaned withdrawalToken in WAL');
  assert.equal(sheet.withdrawalToken, '');
});

test('ShareSheetPage catches rejections in runPreFill and handlePrimaryAction without unhandled promise rejections', async () => {
  const { sheet } = loadShareSheetHarness({
    onExtractTextAndEntities: async () => { throw new Error('ocr_native_crash'); },
    onGenerateUuid: () => { throw new Error('uuid_unavailable'); }
  });

  await assert.doesNotReject(() => sheet.runPreFill(true), 'runPreFill must catch extraction errors instead of rejecting');
  assert.equal(sheet.extracting, false, 'extracting must reset after failed prefill');
  assert.equal(sheet.statusIsWarning, true, 'explicit OCR failure must surface warning state');

  sheet.draftInput = 'Draft text';
  await assert.doesNotReject(() => sheet.handlePrimaryAction(), 'handlePrimaryAction must catch launch setup errors');
  assert.equal(sheet.submitting, false, 'submitting must reset after failed submit');
  assert.equal(sheet.statusMessage, 'share_ext_stage_failed');
  assert.equal(sheet.statusIsWarning, true);
});

test('ShareSheetPage.aboutToAppear guards detached getUIContext().getSharedLocalStorage()', () => {
  const { sheet } = loadShareSheetHarness({ throwStorageUIContext: true });
  assert.doesNotThrow(() => sheet.aboutToAppear(), 'aboutToAppear must not crash if getUIContext() throws');
});
