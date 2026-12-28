import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

const sourcePath = new URL('../entry/src/main/ets/components/RemoteDocumentPage.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function flushMicrotasks() {
  return new Promise((resolve) => setImmediate(resolve));
}

function loadRemoteDocHarness(overrides = {}) {
  const src = readFileSync(sourcePath, 'utf8');
  const start = src.indexOf('export struct RemoteDocumentPage {');
  assert.notEqual(start, -1, 'missing RemoteDocumentPage');
  const buildStart = src.indexOf('\n  build() {', start);
  assert.notEqual(buildStart, -1, 'missing build() in RemoteDocumentPage');

  // Remove @Builder methods inside the extracted slice since we test lifecycle/async logic.
  let body = src.slice(start + 'export struct RemoteDocumentPage {'.length, buildStart);
  body = body
    .replace(/@Builder\s+shareReviewSheetBuilder\(\)\s*\{[\s\S]*?\n  \}\n/g, '')
    .replace(/@Builder\s+reviewCenterSheetBuilder\(\)\s*\{[\s\S]*?\n  \}\n/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '')
    .replace(/@Require\s+/g, '')
    .replace(/@Param\s+/g, '')
    .replace(/@Event\s+/g, '')
    .replace(/@Local\s+/g, '')
    .replace(/:\s*ReviewCenterStore\s*=\s*reviewCenterStore;/g, ': any = reviewCenterStore;')
    .replace(/:\s*Visibility\b/g, ': number');

  const classSrc = `class RemoteDocumentPage {\n${body}\n}`;
  const jsCode = stripTypeScriptTypes(classSrc, { mode: 'transform' });

  const reviewStore = {
    reviews: [],
    attachCalls: 0,
    configureCalls: 0,
    attach: () => {
      reviewStore.attachCalls++;
      return () => {};
    },
    configure: () => {
      reviewStore.configureCalls++;
    }
  };

  const deps = {
    reviewCenterStore: reviewStore,
    Visibility: { Visible: 0, None: 2 },
    Wire: {
      text: (r, k, fb = '') => (r && typeof r[k] === 'string' ? r[k] : fb)
    },
    segment: (s) => encodeURIComponent(s),
    isArchiveFile: (p) => /\.(zip|tar|gz)$/i.test(p || ''),
    archiveBaseName: (p) => (p || '').split('/').pop() || 'archive',
    matchReviewSnapshotForFile: () => undefined,
    remoteDocumentShareTitle: (doc, row) => (doc && doc.name) || row.title || 'doc',
    decodeBase64ForResource: () => new Uint8Array([1, 2, 3]),
    encodeUtf8ForResource: (t) => new TextEncoder().encode(t),
    loadRemoteDocument: overrides.loadRemoteDocument || (() => Promise.resolve({ name: 'a.md', mime: 'text/markdown', text: 'A', data: new ArrayBuffer(1) })),
    previewDocument: overrides.previewDocument || (() => Promise.resolve()),
    picker: {
      DocumentSaveOptions: class {},
      DocumentViewPicker: class {
        async save() { return overrides.pickerSave ? await overrides.pickerSave() : []; }
      }
    },
    fileIo: {
      OpenMode: { READ_WRITE: 2 },
      openSync: () => ({ fd: 1 }),
      writeSync: (_fd, buf) => buf.byteLength,
      closeSync: () => {}
    }
  };

  const factory = new Function(
    ...Object.keys(deps),
    `${jsCode}\nreturn RemoteDocumentPage;`
  );
  return { RemoteDocumentPage: factory(...Object.values(deps)), reviewStore };
}

function makeRow(path, machine = 'mac-1', manager = 'mgr-1', group = 'hub-1') {
  return {
    id: path,
    path,
    title: path.split('/').pop(),
    machine,
    manager,
    session: '',
    group,
    key: () => JSON.stringify([group, 'file', manager, machine, path])
  };
}

function makeModel(overrides = {}) {
  let gen = 1;
  let scope = 'hub-1|mgr-1';
  const repoObj = {
    call: overrides.repoCall || (() => Promise.resolve({})),
    transport: {
      requestBytes: overrides.requestBytes || (() => Promise.resolve({ data: new Uint8Array([9, 9]).buffer }))
    }
  };
  const model = {
    connected: true,
    demo: false,
    features: ['file_download'],
    profile: { id: 'hub-1', hubId: 'hub-1', manager: 'mgr-1' },
    scope: () => scope,
    connectionGeneration: () => gen,
    owns: (g, s) => g === gen && s === scope,
    repo: () => repoObj,
    isExternalReviewModuleAllowed: () => true,
    switchHub: (nextId) => {
      gen++;
      scope = `${nextId}|mgr-1`;
      model.profile = { id: nextId, hubId: nextId, manager: 'mgr-1' };
    }
  };
  return model;
}

test('switching row after Document A loads clears stale document, closes sheets, and loads Document B', async () => {
  const loadedPaths = [];
  const { RemoteDocumentPage } = loadRemoteDocHarness({
    loadRemoteDocument: async (_model, row) => {
      loadedPaths.push(row.path);
      return { name: row.title, mime: 'text/markdown', text: `content:${row.path}`, data: new ArrayBuffer(4) };
    }
  });

  const model = makeModel();
  const page = new RemoteDocumentPage();
  page.model = model;
  page.row = makeRow('/docs/a.md');
  page.active = true;

  page.aboutToAppear();
  await flushMicrotasks();
  assert.equal(page.document.text, 'content:/docs/a.md');

  // Open share & review sheets on Document A, then switch row to Document B.
  page.shareSheetOpen = true;
  page.reviewCenterOpen = true;
  page.targetReviewId = 'rev-a';

  page.row = makeRow('/docs/b.md');
  page.changed();
  await flushMicrotasks();

  assert.deepEqual(loadedPaths, ['/docs/a.md', '/docs/b.md'], 'switching row must load Document B instead of staying stuck on Document A');
  assert.equal(page.document.text, 'content:/docs/b.md', 'displayed document must update to Document B');
  assert.equal(page.shareSheetOpen, false, 'switching row must close stale Document A share sheet');
  assert.equal(page.reviewCenterOpen, false, 'switching row must close stale Document A review center sheet');

  page.aboutToDisappear();
});

test('switching Hub profile clears loaded document from Hub A and reloads from Hub B', async () => {
  const loadedHubs = [];
  const { RemoteDocumentPage } = loadRemoteDocHarness({
    loadRemoteDocument: async (model, row) => {
      loadedHubs.push(model.profile.id);
      return { name: row.title, mime: 'text/markdown', text: `${model.profile.id}:${row.path}`, data: new ArrayBuffer(4) };
    }
  });

  const model = makeModel();
  const page = new RemoteDocumentPage();
  page.model = model;
  page.row = makeRow('/docs/shared.md');
  page.active = true;

  page.aboutToAppear();
  await flushMicrotasks();
  assert.equal(page.document.text, 'hub-1:/docs/shared.md');

  // Switch active Hub profile while viewing the same relative path.
  model.switchHub('hub-2');
  page.changed();
  await flushMicrotasks();

  assert.deepEqual(loadedHubs, ['hub-1', 'hub-2'], 'switching Hub profile must reload document from Hub B');
  assert.equal(page.document.text, 'hub-2:/docs/shared.md', 'Hub A document must not remain displayed after Hub switch');

  page.aboutToDisappear();
});

test('switching row while preview() is in flight invalidates admit predicate and releases opening state for Document B', async () => {
  const previewDeferred = createDeferred();
  let capturedAdmit = null;
  const { RemoteDocumentPage } = loadRemoteDocHarness({
    loadRemoteDocument: async (_model, row) => ({
      name: row.title,
      mime: 'text/plain',
      text: row.path,
      data: new ArrayBuffer(4)
    }),
    previewDocument: async (_host, _hubId, _data, _name, _mime, admit) => {
      capturedAdmit = admit;
      await previewDeferred.promise;
    }
  });

  const model = makeModel();
  const page = new RemoteDocumentPage();
  page.model = model;
  page.row = makeRow('/docs/a.txt');
  page.active = true;
  page.getUIContext = () => ({ getHostContext: () => ({}) });

  page.aboutToAppear();
  await flushMicrotasks();

  const previewPromise = page.preview();
  assert.equal(page.opening, true);
  assert.equal(capturedAdmit(), true);

  // Switch to Document B while Document A preview is still running.
  page.row = makeRow('/docs/b.txt');
  page.changed();
  await flushMicrotasks();

  assert.equal(capturedAdmit(), false, 'Document A preview admit predicate must become false after switching to Document B');
  assert.equal(page.opening, false, 'opening flag must reset for Document B instead of staying permanently disabled');

  previewDeferred.resolve();
  await previewPromise;
  page.aboutToDisappear();
});

test('fetchSiblingResource drops late bytes when row switches to another document on the same machine', async () => {
  const siblingDeferred = createDeferred();
  const { RemoteDocumentPage } = loadRemoteDocHarness({
    loadRemoteDocument: async (_model, row) => ({
      name: row.title,
      mime: 'text/markdown',
      text: row.path,
      data: new ArrayBuffer(4)
    })
  });

  const model = makeModel({
    requestBytes: () => siblingDeferred.promise
  });

  const page = new RemoteDocumentPage();
  page.model = model;
  page.row = makeRow('/proj-a/README.md');
  page.active = true;

  page.aboutToAppear();
  await flushMicrotasks();

  const fetchPromise = page.fetchSiblingResource('/proj-a/diagram.png');

  // Switch to Document B on the exact same machine and Hub before the sibling image returns.
  page.row = makeRow('/proj-b/README.md');
  page.changed();
  await flushMicrotasks();

  siblingDeferred.resolve({ data: new Uint8Array([10, 20, 30]).buffer });
  const bytes = await fetchPromise;

  assert.equal(bytes, undefined, 'late sibling resource bytes for Document A must be discarded after switching to Document B');
  page.aboutToDisappear();
});
