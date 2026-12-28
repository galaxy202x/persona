import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { formatElapsedRecordingClock } from '../entry/src/main/ets/core/SupervisionFleet.ts';

const hostsPath = new URL('../entry/src/main/ets/pages/IndexSheetHosts.ets', import.meta.url);

function loadBuildConfig() {
  const source = readFileSync(hostsPath, 'utf8');
  const fnStart = source.indexOf('export function buildIndexDocScannerConfig(');
  const fnEnd = source.indexOf('\nexport function indexSpaceSymbol(', fnStart);
  assert.ok(fnStart >= 0 && fnEnd > fnStart);
  const fnSrc = source.slice(fnStart, fnEnd).replace(/^export /, '');

  class DocumentScannerConfig {}
  const DocType = { DOC: 1, SHEET: 2 };
  const SaveOption = { JPG: 1 };

  return new Function(
    'DocumentScannerConfig',
    'DocType',
    'SaveOption',
    stripTypeScriptTypes(fnSrc, { mode: 'transform' }) + '\nreturn buildIndexDocScannerConfig;'
  )(DocumentScannerConfig, DocType, SaveOption);
}

function loadDocScannerModalHarness({ supported = true } = {}) {
  const source = readFileSync(hostsPath, 'utf8');
  const start = source.indexOf('export struct IndexDocScannerModal {');
  const buildStart = source.indexOf('  build() {', start);
  const end = source.indexOf('\n@ComponentV2\nexport struct IndexManagerChoiceRow', start);
  assert.ok(start > 0 && buildStart > start && end > buildStart);

  const memberSrc = source
    .slice(source.indexOf('{', start) + 1, buildStart)
    .replace(/@Param\s+/g, '')
    .replace(/@Local\s+/g, '')
    .replace(/@Event\s+/g, '');

  const buildSrc = source.slice(buildStart, end);
  const NativeVisionTools = { isDocScanSupported: () => supported };
  const wrapped = `class DocScannerHarness {\n${memberSrc}\n}`;
  const Harness = new Function(
    'NativeVisionTools',
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn DocScannerHarness;'
  )(NativeVisionTools);

  return { Harness, buildSrc };
}

function loadActiveRecordingBannerHarness() {
  const source = readFileSync(hostsPath, 'utf8');
  const start = source.indexOf('export struct IndexActiveRecordingBanner {');
  const buildStart = source.indexOf('  build() {', start);
  assert.ok(start > 0 && buildStart > start);

  const memberSrc = source
    .slice(source.indexOf('{', start) + 1, buildStart)
    .replace(/@Require\s+@Param\s+/g, '')
    .replace(/@Param\s+/g, '')
    .replace(/@Local\s+/g, '')
    .replace(/@Event\s+/g, '');

  const buildSrc = source.slice(buildStart);
  const wrapped = `class BannerHarness {\n${memberSrc}\n}`;
  const Harness = new Function(
    'shellBannerMetrics',
    'nativeEnvironment',
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn BannerHarness;'
  )({ activeRecordingBannerTopPadding: (v) => v }, { isCompactSlab: false, dark: false });

  return { Harness, buildSrc };
}

test('IndexActiveRecordingBanner ticks its elapsed recording clock every second, cleans up on disappear, and keys device/startedAtMs', (t) => {
  const startMs = 1_800_000_000_000;
  t.mock.timers.enable({ apis: ['Date', 'setInterval'], now: startMs + 5_000 });

  const { Harness, buildSrc } = loadActiveRecordingBannerHarness();
  const banner = new Harness();
  assert.equal(typeof banner.aboutToAppear, 'function', 'IndexActiveRecordingBanner must implement aboutToAppear()');
  assert.equal(typeof banner.aboutToDisappear, 'function', 'IndexActiveRecordingBanner must implement aboutToDisappear()');

  banner.aboutToAppear();
  const initialClock = formatElapsedRecordingClock(startMs, banner.clockNowMs);
  assert.equal(initialClock, '00:05');

  t.mock.timers.tick(3_000);
  assert.equal(
    formatElapsedRecordingClock(startMs, banner.clockNowMs),
    '00:08',
    'banner elapsed clock must advance every second while mounted'
  );

  banner.aboutToDisappear();
  const frozenAtDisappear = banner.clockNowMs;
  t.mock.timers.tick(5_000);
  assert.equal(
    banner.clockNowMs,
    frozenAtDisappear,
    'aboutToDisappear must clear the 1s interval timer without leaking'
  );

  // Build must pass clockNowMs to formatElapsedRecordingClock and include device + startedAtMs in ForEach key.
  assert.match(buildSrc, /formatElapsedRecordingClock\(rec\.startedAtMs,\s*this\.clockNowMs\)/);
  assert.match(buildSrc, /rec\.device[\s\S]*rec\.startedAtMs/);
});

test('IndexDocScannerModal finishes cleanly when unsupported, avoids duplicate onDisAppear callbacks, and clamps non-finite maxPages', () => {
  const buildConfig = loadBuildConfig();
  assert.equal(buildConfig('doc', Number.NaN).maxShotCount, 1, 'NaN maxPages must default safely to 1');
  assert.equal(buildConfig('sheet', 3.9).maxShotCount, 3, 'fractional maxPages must floor to integer');
  assert.equal(buildConfig('doc', 50).maxShotCount, 20);

  // Unsupported device must immediately resolve empty instead of stalling on a blank sheet.
  const unsupported = loadDocScannerModalHarness({ supported: false });
  const modalUnsupported = new unsupported.Harness();
  assert.equal(typeof modalUnsupported.aboutToAppear, 'function', 'IndexDocScannerModal must implement aboutToAppear()');
  const unsupportedResults = [];
  modalUnsupported.scanGeneration = 7;
  modalUnsupported.onFinish = (uris, gen) => unsupportedResults.push({ uris, gen });
  modalUnsupported.aboutToAppear();
  assert.deepEqual(unsupportedResults, [{ uris: [], gen: 7 }]);

  // Supported device: finishOnce delivers result once and ignores subsequent onDisAppear for same generation.
  const supported = loadDocScannerModalHarness({ supported: true });
  const modalSupported = new supported.Harness();
  assert.equal(typeof modalSupported.finishOnce, 'function', 'IndexDocScannerModal must guard duplicate finish callbacks');
  const results = [];
  modalSupported.scanGeneration = 9;
  modalSupported.onFinish = (uris, gen) => results.push({ uris, gen });
  modalSupported.finishOnce(['file://scan/1.jpg']);
  modalSupported.finishOnce([]);
  assert.deepEqual(results, [{ uris: ['file://scan/1.jpg'], gen: 9 }], 'onDisAppear after onResult must not emit duplicate cancel');

  // New scanGeneration can settle independently.
  modalSupported.scanGeneration = 10;
  modalSupported.finishOnce([]);
  assert.deepEqual(results, [
    { uris: ['file://scan/1.jpg'], gen: 9 },
    { uris: [], gen: 10 }
  ]);
  assert.match(supported.buildSrc, /this\.finishOnce\(/);
});

test('IndexManagerChoiceRow avoids rendering undefined avatar initial when both title and id are empty', () => {
  const source = readFileSync(hostsPath, 'utf8');
  assert.doesNotMatch(
    source,
    /Array\.from\(this\.row\.title \|\| this\.row\.id\)\[0\]/,
    'avatar initial must fall back to a non-empty placeholder when title and id are empty'
  );
});
