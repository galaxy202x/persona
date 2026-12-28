import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { canRenderMarkdownSource, RENDER_MAX_WIDTH_VP } from '../entry/src/main/ets/core/MarkdownRenderCache.ts';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function tick() {
  return new Promise((resolve) => setTimeout(resolve, 0));
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

const compPath = new URL('../entry/src/main/ets/components/MarkdownDiagramView.ets', import.meta.url);

function createHarness({ throwSyncOnPresent = false, rejectRelease = false } = {}) {
  const source = readFileSync(compPath, 'utf8');
  const start = source.indexOf('export struct MarkdownDiagramView {');
  const buildIdx = source.indexOf('  build() {', start);
  assert.ok(start >= 0 && buildIdx > start, 'Failed to extract MarkdownDiagramView');

  // Remove @Builder zoomContent(...) { ... } block so pure logic compiles cleanly in Node
  let body = source.slice(start, buildIdx);
  const zoomStart = body.indexOf('  @Builder zoomContent(');
  const zoomEnd = body.indexOf('  private zoomDismissed(', zoomStart);
  assert.ok(zoomStart > 0 && zoomEnd > zoomStart, 'Failed to locate zoomContent builder');
  body = body.slice(0, zoomStart) + '  zoomContent(_dialog: any): void {}\n\n' + body.slice(zoomEnd);

  body = body
    .replace('export struct MarkdownDiagramView', 'class DiagramHost')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const renders = [];
  const decodes = [];
  const createdPixels = [];
  const presentedDialogs = [];
  let syncThrowsRemaining = throwSyncOnPresent ? 1 : 0;

  const makePixelMap = (tag) => {
    const pm = {
      tag,
      released: 0,
      release() {
        pm.released++;
        return rejectRelease ? Promise.reject(new Error('release error')) : Promise.resolve();
      }
    };
    createdPixels.push(pm);
    return pm;
  };

  const queue = {
    render(kind, src, dark, points, _ctx, handle) {
      const d = deferred();
      const rec = { kind, src, dark, points, handle, settled: false, deferred: d };
      renders.push(rec);
      return d.promise;
    },
    decodePixelMap(result) {
      const d = deferred();
      const rec = { result, settled: false, deferred: d };
      decodes.push(rec);
      return d.promise;
    }
  };

  const createMarkdownRenderCancelHandle = () => ({
    cancelled: false,
    cancel() {
      this.cancelled = true;
    }
  });

  class DialogController {
    constructor() {
      this.closed = 0;
    }
    close() {
      this.closed++;
    }
  }

  const promptAction = { DialogController };
  const Colors = {
    exportCardDarkInk: 'darkInk',
    exportCardLightInk: 'lightInk',
    exportCardLightSecondary: 'lSec',
    exportCardDarkSecondary: 'dSec',
    secondary: 'sec',
    exportCardLightSurface: 'lSurf',
    exportCardDarkSurface: 'dSurf',
    codeCanvas: 'canvas',
    exportCardLightBorder: 'lBdr',
    exportCardDarkBorder: 'dBdr'
  };
  const PhoneStyle = { cardBorder: () => 'border' };
  const Motion = { reveal: () => ({}) };
  const TransitionEffect = {
    IDENTITY: {},
    OPACITY: { combine: () => ({ animation: () => ({}) }) },
    scale: () => ({})
  };
  const DialogAlignment = { Center: 0 };
  const Color = { Transparent: 0 };
  const BlurStyle = { NONE: 0 };
  const tr = (k) => k;
  const formatMathFallback = (s) => s;
  const nativeEnvironment = { dark: false, isCompactSlab: false, reduceMotion: true };
  const markdownRenderQueue = queue;

  const DiagramHost = new Function(
    'canRenderMarkdownSource',
    'RENDER_MAX_WIDTH_VP',
    'createMarkdownRenderCancelHandle',
    'promptAction',
    'Colors',
    'PhoneStyle',
    'Motion',
    'TransitionEffect',
    'DialogAlignment',
    'Color',
    'BlurStyle',
    'tr',
    'formatMathFallback',
    'nativeEnvironment',
    'markdownRenderQueue',
    stripTypeScriptTypes(body + '\n}', { mode: 'transform' }) + '\nreturn DiagramHost;'
  )(
    canRenderMarkdownSource,
    RENDER_MAX_WIDTH_VP,
    createMarkdownRenderCancelHandle,
    promptAction,
    Colors,
    PhoneStyle,
    Motion,
    TransitionEffect,
    DialogAlignment,
    Color,
    BlurStyle,
    tr,
    formatMathFallback,
    nativeEnvironment,
    markdownRenderQueue
  );

  const comp = new DiagramHost();
  comp.kind = 'mermaid';
  comp.source = 'graph TD\n  A --> B';
  comp.points = 17;
  comp.forceTheme = 'auto';
  comp.queue = queue;
  comp.getUIContext = () => ({
    getHostContext: () => ({ tag: 'ability' }),
    getPromptAction: () => ({
      presentCustomDialog(_builder, controller, opts) {
        if (syncThrowsRemaining > 0) {
          syncThrowsRemaining--;
          throw new Error('100001: detached UIContext');
        }
        const d = deferred();
        presentedDialogs.push({ controller, opts, settled: false, deferred: d });
        return d.promise;
      }
    })
  });

  return {
    comp,
    renders,
    decodes,
    createdPixels,
    presentedDialogs,
    makePixelMap,
    setSyncThrows: (n) => { syncThrowsRemaining = n; }
  };
}

test('MarkdownDiagramView fences pre-mount/post-unmount renders, releases overwritten PixelMaps, and clears loading on retire', async () => {
  const h = createHarness();

  // 1. Pre-mount @Monitor sourceChanged() with forceTheme='light' must NOT trigger queue.render
  h.comp.forceTheme = 'light';
  h.comp.sourceChanged();
  await tick();
  assert.equal(h.renders.length, 0, 'pre-mount sourceChanged() must not start render before aboutToAppear');

  // 2. Mount with auto theme and become visible -> renders and decodes pm1
  h.comp.forceTheme = 'auto';
  h.comp.aboutToAppear();
  h.comp.visibilityChanged(true);
  await tick();
  assert.equal(h.renders.length, 1);
  assert.equal(h.comp.loading, true);

  // Scroll offscreen mid-load -> retireDiagram() must cancel handle AND clear loading (no stuck spinner!)
  h.comp.visibilityChanged(false);
  assert.equal(h.renders[0].handle.cancelled, true);
  assert.equal(h.comp.loading, false, 'retireDiagram() must clear loading instead of stranding spinner');
  h.renders[0].settled = true;
  h.renders[0].deferred.resolve({ widthVp: 320, heightVp: 180 });
  await tick();
  assert.equal(h.decodes.length, 0);

  // 3. Become visible again -> finish pm1, then trigger a second loadDiagram() while pm1 is still live -> pm1 must be released, not leaked!
  h.comp.visibilityChanged(true);
  await tick();
  assert.equal(h.renders.length, 2);
  h.renders[1].settled = true;
  h.renders[1].deferred.resolve({ widthVp: 320, heightVp: 180 });
  await tick();
  const pm1 = h.makePixelMap('pm1');
  h.decodes[0].settled = true;
  h.decodes[0].deferred.resolve(pm1);
  await tick();
  assert.equal(h.comp.pixelMap, pm1);

  void h.comp.loadDiagram();
  await tick();
  h.renders[2].settled = true;
  h.renders[2].deferred.resolve({ widthVp: 400, heightVp: 200 });
  await tick();
  const pm2 = h.makePixelMap('pm2');
  h.decodes[1].settled = true;
  h.decodes[1].deferred.resolve(pm2);
  await tick();
  assert.equal(h.comp.pixelMap, pm2);
  assert.equal(pm1.released, 1, 'overwriting an existing pixelMap in loadDiagram() must release the previous PixelMap');

  // 4. Unmount -> pm2 released; late visibilityChanged(true) and sourceChanged() MUST NOT start new renders or leak PixelMaps
  h.comp.aboutToDisappear();
  assert.equal(pm2.released, 1);
  h.comp.visibilityChanged(true);
  h.comp.sourceChanged();
  await tick();
  assert.equal(h.renders.length, 3, 'disposed MarkdownDiagramView must ignore late visibilityChanged(true) and sourceChanged()');
});

test('MarkdownDiagramView recovers cleanly when presentCustomDialog throws synchronously and blocks post-unmount zoom dialog', async () => {
  const h = createHarness({ throwSyncOnPresent: true });
  h.comp.aboutToAppear();
  h.comp.visibilityChanged(true);
  await tick();
  h.renders[0].settled = true;
  h.renders[0].deferred.resolve({ widthVp: 300, heightVp: 160 });
  await tick();
  const pm = h.makePixelMap('pm');
  h.decodes[0].settled = true;
  h.decodes[0].deferred.resolve(pm);
  await tick();
  assert.equal(h.comp.pixelMap, pm);

  // Sync throw in presentCustomDialog must NOT escape uncaught or wedge zoomDialog forever!
  assert.doesNotThrow(() => h.comp.openZoomViewer(), 'sync throw from presentCustomDialog must be caught');
  assert.equal(h.comp.zoomDialog, undefined, 'zoomDialog must not remain wedged after sync presentCustomDialog failure');

  // Scrolling offscreen must still retire the PixelMap (would fail if zoomDialog stayed wedged!)
  h.comp.visibilityChanged(false);
  assert.equal(h.comp.pixelMap, undefined, 'offscreen retirement must not be blocked by failed zoom presentation');
  assert.equal(pm.released, 1);

  // Second tap after returning onscreen succeeds normally
  h.comp.visibilityChanged(true);
  await tick();
  h.comp.openZoomViewer();
  assert.equal(h.presentedDialogs.length, 1, 'zoom viewer must remain openable after an earlier sync error');

  // Unmount closes open zoom dialog and blocks any subsequent openZoomViewer()
  h.comp.aboutToDisappear();
  assert.equal(h.presentedDialogs[0].controller.closed, 1);
  h.comp.openZoomViewer();
  assert.equal(h.presentedDialogs.length, 1, 'disposed MarkdownDiagramView must not open zoom dialog');
});

test('seeded interleaving: 50 seeds of visibility, source changes, async renders/decodes, zoom dialogs, and unmount leak zero PixelMaps and never wedge zoomDialog or loading', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const h = createHarness({ rejectRelease: seed % 4 === 0 });
    let mounted = false;
    if (rng() < 0.3) {
      h.comp.sourceChanged();
    }
    mounted = true;
    h.comp.aboutToAppear();

    for (let step = 0; step < 34; step++) {
      const r = rng();
      if (r < 0.16) {
        h.comp.visibilityChanged(rng() < 0.6);
      } else if (r < 0.28) {
        h.comp.source = `graph TD\n  A${step} --> B${seed}`;
        h.comp.sourceChanged();
      } else if (r < 0.40) {
        h.setSyncThrows(rng() < 0.25 ? 1 : 0);
        h.comp.openZoomViewer();
      } else if (r < 0.50 && h.presentedDialogs.length > 0) {
        const pendingD = h.presentedDialogs.filter((d) => !d.settled);
        if (pendingD.length > 0) {
          const d = pendingD[Math.floor(rng() * pendingD.length)];
          d.settled = true;
          if (rng() < 0.3) d.deferred.reject(new Error('dialog failed'));
          else {
            d.deferred.resolve();
            if (rng() < 0.6 && d.opts?.onDidDisappear) d.opts.onDidDisappear();
          }
        }
      } else if (r < 0.72) {
        const pendingR = h.renders.filter((x) => !x.settled);
        if (pendingR.length > 0) {
          const rec = pendingR[Math.floor(rng() * pendingR.length)];
          rec.settled = true;
          if (rng() < 0.2) rec.deferred.reject(new Error('render_failed'));
          else rec.deferred.resolve({ widthVp: rng() < 0.15 ? RENDER_MAX_WIDTH_VP : 300, heightVp: 160 });
        }
      } else if (r < 0.94) {
        const pendingDec = h.decodes.filter((x) => !x.settled);
        if (pendingDec.length > 0) {
          const rec = pendingDec[Math.floor(rng() * pendingDec.length)];
          rec.settled = true;
          if (rng() < 0.15) rec.deferred.reject(new Error('decode_failed'));
          else rec.deferred.resolve(h.makePixelMap(`s${seed}-${step}`));
        }
      } else if (mounted) {
        mounted = false;
        h.comp.aboutToDisappear();
      }
      await tick();
    }

    if (mounted) {
      mounted = false;
      h.comp.aboutToDisappear();
    }
    const rendersAfter = h.renders.length;
    const dialogsAfter = h.presentedDialogs.length;

    // Drain every pending render, decode, and dialog after unmount
    for (const rec of h.renders) {
      if (!rec.settled) {
        rec.settled = true;
        rec.deferred.resolve({ widthVp: 300, heightVp: 160 });
      }
    }
    await tick();
    for (const rec of h.decodes) {
      if (!rec.settled) {
        rec.settled = true;
        rec.deferred.resolve(h.makePixelMap('late'));
      }
    }
    for (const d of h.presentedDialogs) {
      if (!d.settled) {
        d.settled = true;
        d.deferred.resolve();
      }
      if (d.opts?.onDidDisappear) d.opts.onDidDisappear();
    }
    // Fire late events after unmount
    h.comp.visibilityChanged(true);
    h.comp.sourceChanged();
    h.comp.openZoomViewer();
    await tick();
    await tick();

    assert.equal(h.renders.length, rendersAfter, `seed=${seed}: post-unmount render fired`);
    assert.equal(h.presentedDialogs.length, dialogsAfter, `seed=${seed}: post-unmount zoom dialog presented`);
    assert.equal(h.comp.pixelMap, undefined, `seed=${seed}: unmounted component retained pixelMap`);
    assert.equal(h.comp.zoomDialog, undefined, `seed=${seed}: unmounted component retained zoomDialog`);
    assert.equal(h.comp.loading, false, `seed=${seed}: unmounted component stuck loading=true`);
    for (const pm of h.createdPixels) {
      assert.equal(pm.released, 1, `seed=${seed}: leaked PixelMap ${pm.tag}`);
    }
  }
});
