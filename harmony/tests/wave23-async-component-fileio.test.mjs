import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const TARGET_FILES = [
  'components/WebPublishPage.ets',
  'components/ExtensionPage.ets',
  'components/HealthWorkspacePage.ets',
  'components/SettingsV2Subpages.ets',
  'components/ArchivePreviewView.ets',
  'components/RemoteDocumentPage.ets',
  'components/health/HealthReadOnlyHistorySection.ets',
  'components/ChatExportSheet.ets',
];

const readEts = (rel) => readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');

test('all 8 Wave 23 UI components contain zero blocking fileIo/fs *Sync calls', () => {
  for (const rel of TARGET_FILES) {
    const src = readEts(rel);
    const matches = src.match(/\b(?:fileIo|fs)\.\w*Sync\b/g) ?? [];
    assert.deepEqual(matches, [], `${rel} still contains sync file I/O: ${matches.join(', ')}`);
  }
});

test('every fileIo.open in the 8 components is awaited and paired with error-isolated async close in finally', () => {
  const guardedCloseRe = /finally\s*\{\s*try\s*\{\s*await\s+fileIo\.close\([^)]+\);\s*\}\s*catch\s*\([^)]*\)\s*\{[^}]*\}\s*\}/g;
  for (const rel of TARGET_FILES) {
    const src = readEts(rel);
    const totalOpens = (src.match(/\bfileIo\.open\(/g) ?? []).length;
    const awaitedOpens = (src.match(/\bawait\s+fileIo\.open\(/g) ?? []).length;
    const totalCloses = (src.match(/\bfileIo\.close\(/g) ?? []).length;
    const guardedCloses = (src.match(guardedCloseRe) ?? []).length;
    assert.ok(totalOpens >= 1, `${rel} expected at least one fileIo.open call`);
    assert.equal(awaitedOpens, totalOpens, `${rel} has unawaited fileIo.open`);
    assert.equal(totalCloses, totalOpens, `${rel} open/close count mismatch`);
    assert.equal(guardedCloses, totalCloses, `${rel} has fileIo.close without try/catch isolation inside finally`);
  }
});

test('converted helpers are async and callers await them or discard promises with void', () => {
  const health = readEts('components/HealthWorkspacePage.ets');
  assert.match(health, /private async readReport\([^)]*\): Promise<HealthPickedReport>/);
  assert.equal((health.match(/await this\.readReport\(/g) ?? []).length, 2);
  assert.match(health, /\.onClick\(\(\) => \{\s*void this\.pickReportDocuments\(\);\s*\}\)/);
  assert.match(health, /\.onClick\(\(\) => \{\s*void this\.pickReportPhotos\(\);\s*\}\)/);

  const settings = readEts('components/SettingsV2Subpages.ets');
  assert.match(settings, /async function readArchiveBase64\([^)]*\): Promise<ArchivePayload>/);
  assert.match(settings, /payload = await readArchiveBase64\(/);

  const chatExport = readEts('components/ChatExportSheet.ets');
  assert.match(chatExport, /private async prepareExportDir\([^)]*\): Promise<string>/);
  assert.equal((chatExport.match(/await this\.prepareExportDir\(/g) ?? []).length, 3);
});

test('close() failure never masks a primary read error in readArchiveBase64', async () => {
  const src = readEts('components/SettingsV2Subpages.ets');
  const start = src.indexOf('async function readArchiveBase64(');
  const end = src.indexOf('function skillBucketLabelKey(');
  assert.ok(start >= 0 && end > start, 'could not locate readArchiveBase64');
  const js = stripTypeScriptTypes(src.slice(start, end), { mode: 'transform' });

  let closes = 0;
  const fileIo = {
    OpenMode: { READ_ONLY: 0 },
    async open() { return { fd: 7 }; },
    async stat() { return { size: 16 }; },
    async read() { throw new Error('primary_read_error'); },
    async close() {
      closes++;
      throw new Error('secondary_close_error');
    },
  };
  const util = {
    Base64Helper: class {
      encodeToStringSync() { return ''; }
    },
  };
  const readArchiveBase64 = new Function('fileIo', 'util', js + '\nreturn readArchiveBase64;')(fileIo, util);

  await assert.rejects(() => readArchiveBase64('file:///tmp/demo.zip', 1024), /primary_read_error/);
  assert.equal(closes, 1);
});

test('prepareExportDir awaits access, mkdir, listFile, stat, and stale unlink cleanly', async () => {
  const src = readEts('components/ChatExportSheet.ets');
  const start = src.indexOf('  private async prepareExportDir(');
  const end = src.indexOf('  private async shareMarkdown(');
  assert.ok(start >= 0 && end > start, 'could not locate prepareExportDir');
  const js = stripTypeScriptTypes('class Sheet {\n  chatTitle = "Demo / Test";\n' + src.slice(start, end) + '\n}', { mode: 'transform' });

  const calls = [];
  const fileIo = {
    async access() { calls.push('access'); return false; },
    async mkdir(_p, recursive) { calls.push(`mkdir:${recursive}`); },
    async listFile() { calls.push('listFile'); return ['stale.md', 'fresh.md', 'other.png']; },
    async stat(p) {
      calls.push(`stat:${p}`);
      return { mtime: p.endsWith('stale.md') ? 1 : Math.floor(Date.now() / 1000) };
    },
    async unlink(p) { calls.push(`unlink:${p}`); },
  };
  const util = { generateRandomUUID: () => '12345678-aaaa-bbbb-cccc-000000000000' };
  const Sheet = new Function('fileIo', 'util', js + '\nreturn Sheet;')(fileIo, util);
  const path = await new Sheet().prepareExportDir({ cacheDir: '/cache' }, '.md');
  assert.equal(path, '/cache/chat-export/Demo-Test-12345678.md');
  assert.deepEqual(calls, [
    'access',
    'mkdir:true',
    'listFile',
    'stat:/cache/chat-export/stale.md',
    'unlink:/cache/chat-export/stale.md',
    'stat:/cache/chat-export/fresh.md',
  ]);
});
