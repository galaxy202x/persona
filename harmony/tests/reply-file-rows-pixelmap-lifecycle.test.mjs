import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as ReplyFileSplit from '../entry/src/main/ets/core/ReplyFileSplit.ts';

const rowsPath = new URL('../entry/src/main/ets/components/ReplyFileRows.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function loadReplyFileRowsHarness({ onRequestBytes, onReadDisplayThumbnail } = {}) {
  const source = readFileSync(rowsPath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct ReplyFileRows {');
  const bodyStart = source.indexOf('  private mounted:', structStart);
  const firstBuilder = source.indexOf('  @Builder pictureContextMenu(', structStart);
  assert.ok(structStart > 0 && bodyStart > structStart && firstBuilder > bodyStart);

  const methodsSrc = source
    .slice(bodyStart, firstBuilder)
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const requests = [];
  const createdPixels = [];
  let pixelId = 0;

  const image = {
    createImageSource(_bytes) {
      return {
        async getImageInfo() {
          return { size: { width: 120, height: 120 } };
        },
        async createPixelMap() {
          const px = {
            id: ++pixelId,
            released: 0,
            release() {
              this.released++;
              return Promise.resolve();
            }
          };
          createdPixels.push(px);
          return px;
        },
        release() {
          return Promise.resolve();
        }
      };
    }
  };

  let connGen = 1;
  const model = {
    profile: { hubId: 'hub-1', id: 'prof-1', manager: 'mgr-a' },
    features: ['file_thumb'],
    connected: true,
    connectionGeneration: () => connGen,
    scope: () => `${model.profile.hubId}:${model.profile.id}:${model.profile.manager}:${connGen}`,
    repo: () => ({
      transport: {
        requestBytes(route) {
          requests.push({ route, manager: model.profile.manager });
          return onRequestBytes ? onRequestBytes({ route, model }) : Promise.resolve({ data: new ArrayBuffer(16) });
        }
      }
    }),
    _bumpGeneration() { connGen++; }
  };

  const readDisplayThumbnail = (path) =>
    onReadDisplayThumbnail ? onReadDisplayThumbnail(path) : Promise.resolve(undefined);
  const writeThumbnail = () => Promise.resolve();
  const thumbnailCachePath = (_ctx, hub, key) => `/cache/${hub}/${key}`;
  const thumbnailByteLimit = 256 * 1024;

  const wrapped = `class Harness {
  model;
  messageId = 'msg-1';
  filePaths = ['/work/shot.png'];
  machineId = 'mac-1';
  cwd = '/work';
  bubbleMaximum = 600;
  foldLabelTemplate = '';
  reduceMotion = false;
  onOpenFile = () => {};
  unfolded = false;
  failedPaths = [];
  thumbVersion = 0;
  constructor(model) {
    this.model = model;
  }
  getUIContext() {
    return { getHostContext: () => ({ cacheDir: '/cache' }) };
  }
${methodsSrc}
}`;

  const splitKeys = Object.keys(ReplyFileSplit);
  const splitVals = splitKeys.map((k) => ReplyFileSplit[k]);

  const Harness = new Function(
    'image',
    'readDisplayThumbnail',
    'writeThumbnail',
    'thumbnailCachePath',
    'thumbnailByteLimit',
    'Haptics',
    'Motion',
    'pasteboard',
    'toastCenter',
    'tr',
    ...splitKeys,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(
    image,
    readDisplayThumbnail,
    writeThumbnail,
    thumbnailCachePath,
    thumbnailByteLimit,
    { tap() {} },
    { run: (_ui, _opt, fn) => fn(), state: () => ({}) },
    { MIMETYPE_TEXT_PLAIN: 'text/plain', createData: () => ({}), getSystemPasteboard: () => ({ setData: async () => {} }) },
    { success() {}, error() {} },
    (k) => k,
    ...splitVals
  );

  const harness = new Harness(model);
  return { harness, model, requests, createdPixels, source };
}

test('ReplyFileRows stale scope-A exit does not clear scope-B loadingPaths entry or leak duplicate PixelMaps', async () => {
  const gateA = createDeferred();
  const gateB1 = createDeferred();
  const gateB2 = createDeferred();
  let bCall = 0;

  const { harness, requests, createdPixels } = loadReplyFileRowsHarness({
    onRequestBytes: () => {
      if (requests.length === 1) return gateA.promise;
      bCall++;
      return bCall === 1 ? gateB1.promise : gateB2.promise;
    }
  });

  harness.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(requests.length, 1);

  // Switch message scope from msg-1 to msg-2 with the same relative image path '/work/shot.png'.
  harness.messageId = 'msg-2';
  harness.inputsChanged();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(requests.length, 2);

  // Scope A's in-flight request now finishes and runs its finally block.
  gateA.resolve({ data: new ArrayBuffer(16) });
  await Promise.resolve();
  await Promise.resolve();

  // Streaming filePaths update triggers inputsChanged()/ensureThumbnails() for msg-2 while gateB1 is still in flight.
  harness.filePaths = ['/work/shot.png', '/work/notes.md'];
  harness.inputsChanged();
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(
    requests.length,
    2,
    'stale msg-1 completion must not delete msg-2 from loadingPaths and spawn a duplicate thumbnail fetch'
  );

  gateB1.resolve({ data: new ArrayBuffer(16) });
  gateB2.resolve({ data: new ArrayBuffer(16) });
  for (let i = 0; i < 6; i++) await Promise.resolve();

  // Unmount and confirm every created PixelMap was released (zero leaks).
  harness.aboutToDisappear();
  assert.ok(createdPixels.length >= 1);
  for (const px of createdPixels) {
    assert.equal(px.released, 1, `PixelMap #${px.id} must be released exactly once with zero leaks`);
  }
});

test('ReplyFileRows monitors model.profile and fences thumbnails across manager switches', async () => {
  const mgrAGate = createDeferred();
  const mgrBGate = createDeferred();

  const { harness, model, requests, createdPixels, source } = loadReplyFileRowsHarness({
    onRequestBytes: ({ model: m }) => (m.profile.manager === 'mgr-a' ? mgrAGate.promise : mgrBGate.promise)
  });

  harness.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(requests.length, 1);

  // Switch manager on the same Hub/machine/messageId.
  model.profile = { hubId: 'hub-1', id: 'prof-1', manager: 'mgr-b' };
  harness.inputsChanged();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(requests.length, 2, 'switching manager must reset scope and fetch mgr-b thumbnail');

  // Stale mgr-a response resolves late: must be discarded and released if decoded.
  mgrAGate.resolve({ data: new ArrayBuffer(16) });
  for (let i = 0; i < 6; i++) await Promise.resolve();

  assert.equal(harness.pixelFor('/work/shot.png'), undefined, 'stale mgr-a thumbnail must not populate mgr-b');

  mgrBGate.resolve({ data: new ArrayBuffer(16) });
  for (let i = 0; i < 6; i++) await Promise.resolve();
  assert.ok(harness.pixelFor('/work/shot.png'), 'mgr-b thumbnail must render cleanly');

  harness.aboutToDisappear();
  for (const px of createdPixels) {
    assert.equal(px.released, 1, `PixelMap #${px.id} must be released once`);
  }

  assert.match(
    source,
    /@Monitor\([^)]*'model\.profile'[^)]*\)\s*inputsChanged/,
    'ReplyFileRows @Monitor must observe model.profile for Hub/manager switches'
  );
});
