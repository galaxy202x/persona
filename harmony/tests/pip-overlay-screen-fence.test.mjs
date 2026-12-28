import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const pipPath = new URL('../entry/src/main/ets/components/ComputerScreenPipOverlay.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function loadPipOverlayHarness({ onUpdate } = {}) {
  const source = readFileSync(pipPath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct ComputerScreenPipOverlay {');
  const bodyStart = source.indexOf('  private presenter:', structStart);
  const buildStart = source.indexOf('  build() {', structStart);
  assert.ok(structStart > 0 && bodyStart > structStart && buildStart > bodyStart);

  const methodsSrc = source
    .slice(bodyStart, buildStart)
    .replace(/@Monitor\([^)]*\)\s*/g, '')
    .replace(/private presenter:[^\n]+/, '  private presenter: any;');

  const cleared = [];
  const syncCalls = [];
  const updateSources = [];

  const presenter = {
    clear() {
      cleared.push('clear');
    },
    update(src, step) {
      updateSources.push({ src, step });
      return onUpdate ? onUpdate(src, step) : Promise.resolve({ id: `px:${src.id}` });
    }
  };

  let heldScreen = undefined;
  const pip = {
    active: true,
    row: { id: 'mac-a', title: 'Mac A' },
    phase: 'live',
    previewPixels: undefined,
    dockedScreen: () => heldScreen,
    syncFrame(px) {
      syncCalls.push({ screenId: heldScreen?.id, px });
      if (px) this.previewPixels = px;
    },
    close() {
      this.active = false;
      heldScreen = undefined;
    },
    _dock(row, screen) {
      this.row = row;
      heldScreen = screen;
      this.phase = screen.phase;
      this.previewPixels = undefined;
      this.active = true;
    }
  };

  const wrapped = `class Harness {
  topOffset = 72;
  bottomOffset = 96;
  onRestore = () => {};
  pip;
  env = { dark: false, isCompactSlab: false };
  containerWidth = 360;
  containerHeight = 720;
  livePreview = undefined;
  constructor(pip, presenter) {
    this.pip = pip;
    this.presenter = presenter;
  }
${methodsSrc}
}`;

  const Harness = new Function(
    'Colors',
    'Haptics',
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )({ positive: 'g', danger: 'r', working: 'w' }, { tap() {} });

  const harness = new Harness(pip, presenter);
  return { harness, pip, presenter, cleared, syncCalls, updateSources };
}

function makeScreen(id, frameRevision) {
  const source = { id: `fb-${id}` };
  return {
    id,
    phase: 'live',
    hasFrame: true,
    frameRevision,
    validateOwner: () => true,
    endIfModuleOff: () => false,
    isLive: () => true,
    presentationSource: () => source
  };
}

test('ComputerScreenPipOverlay discards stale Machine A thumbnail and renders Machine B on direct dock switch with matching frameRevision', async (t) => {
  t.mock.timers.enable({ apis: ['setInterval'] });
  const gateA = createDeferred();
  const gateB = createDeferred();
  const { harness, pip, syncCalls, updateSources } = loadPipOverlayHarness({
    onUpdate: (src) => (src.id === 'fb-mac-a' ? gateA.promise : gateB.promise)
  });
  t.after(() => harness.aboutToDisappear());

  const screenA = makeScreen('mac-a', 5);
  const screenB = makeScreen('mac-b', 5); // Same frameRevision as Machine A!
  pip._dock({ id: 'mac-a', title: 'Mac A' }, screenA);
  harness.aboutToAppear();
  assert.equal(updateSources.length, 1);
  assert.equal(updateSources[0].src.id, 'fb-mac-a');

  // Directly dock Machine B while pip.active stays true.
  pip._dock({ id: 'mac-b', title: 'Mac B' }, screenB);
  if (typeof harness.onPipActiveChanged === 'function') harness.onPipActiveChanged();
  harness.syncNow();

  // Machine A's stale decode resolves AFTER Machine B is docked.
  const pixelMapA = { id: 'pixels-from-mac-a' };
  gateA.resolve(pixelMapA);
  await Promise.resolve();
  await Promise.resolve();

  assert.notEqual(
    harness.livePreview,
    pixelMapA,
    'stale Machine A PixelMap must not overwrite livePreview after docking Machine B'
  );
  assert.notEqual(
    pip.previewPixels,
    pixelMapA,
    'stale Machine A PixelMap must not be pushed to pip.syncFrame after docking Machine B'
  );

  // Machine B must be decoded even though screenB.frameRevision === screenA.frameRevision (5).
  harness.syncNow();
  assert.ok(
    updateSources.some((u) => u.src.id === 'fb-mac-b'),
    'Machine B frame must be rendered even when its frameRevision equals Machine A lastRevision'
  );

  const pixelMapB = { id: 'pixels-from-mac-b' };
  gateB.resolve(pixelMapB);
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(harness.livePreview, pixelMapB);
  assert.ok(syncCalls.every((c) => c.px !== pixelMapA), 'Machine A frame must never be synced while Machine B is docked');
});

test('ComputerScreenPipOverlay ignores late renderThumbnail completion after aboutToDisappear even when pip.active remains true', async (t) => {
  t.mock.timers.enable({ apis: ['setInterval'] });
  const gateA = createDeferred();
  const { harness, pip, syncCalls } = loadPipOverlayHarness({
    onUpdate: () => gateA.promise
  });

  const screenA = makeScreen('mac-a', 1);
  pip._dock({ id: 'mac-a', title: 'Mac A' }, screenA);
  harness.aboutToAppear();

  // Overlay unmounts during a layout/fold transition while PiP stays active.
  harness.aboutToDisappear();
  const pixelMapA = { id: 'pixels-after-unmount' };
  gateA.resolve(pixelMapA);
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(harness.livePreview, undefined, 'post-unmount renderThumbnail must not assign livePreview');
  assert.equal(syncCalls.length, 0, 'post-unmount renderThumbnail must not call pip.syncFrame');
});
