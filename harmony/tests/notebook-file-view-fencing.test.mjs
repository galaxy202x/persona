import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { encodeHtmlUtf8Base64, isSandboxInitialLoadUrl } from '../entry/src/main/ets/core/AssistantHTMLCard.ts';
import { buildNotebookHtmlSnippet } from '../entry/src/main/ets/core/NotebookFile.ts';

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

const compPath = new URL('../entry/src/main/ets/components/NotebookFileView.ets', import.meta.url);

function createImageHarness({ decodeSliceOffset = 0, imgWidth = 800, imgHeight = 3200, rejectRelease = false } = {}) {
  const source = readFileSync(compPath, 'utf8');
  const start = source.indexOf('struct NotebookImageOutput {');
  const end = source.indexOf('  build() {', start);
  assert.ok(start >= 0 && end > start, 'Failed to extract NotebookImageOutput');
  const body = source
    .slice(start, end)
    .replace('struct NotebookImageOutput', 'class ImageOut')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const createdSources = [];
  const createdPixels = [];
  const createImageSourceCalls = [];
  const createPixelMapCalls = [];

  const util = {
    Base64Helper: class {
      decodeSync(b64) {
        const raw = Uint8Array.from(Buffer.from(b64, 'base64'));
        if (decodeSliceOffset <= 0) return raw;
        const backing = new Uint8Array(decodeSliceOffset + raw.length + 4);
        backing.fill(0xee);
        backing.set(raw, decodeSliceOffset);
        return backing.subarray(decodeSliceOffset, decodeSliceOffset + raw.length);
      }
    }
  };

  let nextId = 1;
  const image = {
    createImageSource(buf) {
      const id = nextId++;
      const infoDeferred = deferred();
      const pmDeferred = deferred();
      const rec = {
        id,
        byteLength: buf.byteLength,
        firstByte: new Uint8Array(buf)[0],
        released: 0,
        infoSettled: false,
        pmRequested: false,
        pmSettled: false,
        infoDeferred,
        pmDeferred,
        getImageInfo() {
          return infoDeferred.promise;
        },
        createPixelMap(opts) {
          rec.pmRequested = true;
          createPixelMapCalls.push(opts);
          return pmDeferred.promise;
        },
        release() {
          rec.released++;
          return rejectRelease ? Promise.reject(new Error('source release error')) : Promise.resolve();
        }
      };
      createImageSourceCalls.push(rec);
      createdSources.push(rec);
      return rec;
    }
  };

  const makePixelMap = (tag) => {
    const pm = {
      tag,
      released: 0,
      release() {
        pm.released++;
        return rejectRelease ? Promise.reject(new Error('pm release error')) : Promise.resolve();
      }
    };
    createdPixels.push(pm);
    return pm;
  };

  const ImageOut = new Function(
    'image',
    'util',
    stripTypeScriptTypes(body + '\n}', { mode: 'transform' }) + '\nreturn ImageOut;'
  )(image, util);

  const comp = new ImageOut();
  comp.base64 = Buffer.from([0x89, 0x50, 0x4e, 0x47]).toString('base64');

  return {
    comp,
    createdSources,
    createdPixels,
    createImageSourceCalls,
    createPixelMapCalls,
    makePixelMap,
    defaultInfo: () => ({ size: { width: imgWidth, height: imgHeight } })
  };
}

function createHtmlHarness() {
  const source = readFileSync(compPath, 'utf8');
  const start = source.indexOf('struct NotebookHtmlOutput {');
  const nextStruct = source.indexOf('@ComponentV2\nstruct NotebookFoldedTextOutput', start);
  assert.ok(start >= 0 && nextStruct > start, 'Failed to extract NotebookHtmlOutput');
  const structSrc = source.slice(start, nextStruct);
  const methodsStart = structSrc.indexOf('  private attached: boolean = false;');
  const buildStart = structSrc.indexOf('  build() {');
  const methodsSrc = structSrc.slice(methodsStart, buildStart).replace(/@Monitor\([^)]*\)\s*/g, '');

  const attachMatch = structSrc.match(/\.onControllerAttached\(\(\): void => \{([\s\S]*?)\n\s*\}\)/);
  const interceptMatch = structSrc.match(/\.onLoadIntercept\(\(event\): boolean => \{([\s\S]*?)\n\s*\}\)/);
  const pageEndMatch = structSrc.match(/\.onPageEnd\(\(event\): void => \{([\s\S]*?)\n\s*\}\)/);
  const errorMatch = structSrc.match(/\.onErrorReceive\(\(event\): void => \{([\s\S]*?)\n\s*\}\)/);
  const toggleMatch = structSrc.match(/\.onClick\(\(\): void => \{([\s\S]*?)\n\s*\}\)\s*\n\s*\.id\('file\.notebook\.html\.toggle\.'/);
  assert.ok(attachMatch && interceptMatch && pageEndMatch && errorMatch && toggleMatch);

  const classSrc = `class HtmlOut {
  html = '<table><tr><td>1</td></tr></table>';
  plainText = '1';
  dark = false;
  showText = false;
  loads = 0;
  stops = 0;
  controller = {
    stop: () => { this.stops++; },
    loadData: () => { this.loads++; }
  };
${methodsSrc}
  fireAttach() { ${attachMatch[1]} }
  fireIntercept(url, mainFrame = true) {
    const event = { data: { isMainFrame: () => mainFrame, getRequestUrl: () => url } };
    ${interceptMatch[1]}
  }
  firePageEnd(pageUrl) {
    const event = { url: pageUrl };
    ${pageEndMatch[1]}
  }
  fireError(mainFrame = true) {
    const event = { request: { isMainFrame: () => mainFrame } };
    ${errorMatch[1]}
  }
  clickToggle() { ${toggleMatch[1]} }
}`;

  const HtmlOut = new Function(
    'buildNotebookHtmlSnippet',
    'encodeHtmlUtf8Base64',
    'isSandboxInitialLoadUrl',
    stripTypeScriptTypes(classSrc, { mode: 'transform' }) + '\nreturn HtmlOut;'
  )(buildNotebookHtmlSnippet, encodeHtmlUtf8Base64, isSandboxInitialLoadUrl);

  return new HtmlOut();
}

test('NotebookImageOutput blocks pre-mount/post-unmount leaks, slices subarray buffers, and downscales uniformly', async () => {
  // 1. Pre-mount @Monitor('base64') must not decode or allocate native ImageSource/PixelMap
  const h = createImageHarness({ decodeSliceOffset: 8, imgWidth: 800, imgHeight: 3200 });
  h.comp.sourceChanged();
  await tick();
  assert.equal(h.createdSources.length, 0, 'pre-mount sourceChanged() must not allocate native ImageSource');

  // 2. Mount and decode tall 800x3200 plot -> must slice subarray to 4 bytes and preserve 1:4 aspect (400x1600)
  h.comp.aboutToAppear();
  await tick();
  assert.equal(h.createdSources.length, 1);
  assert.equal(h.createdSources[0].byteLength, 4, 'must slice subarray backing buffer to exact decoded byte range');
  assert.equal(h.createdSources[0].firstByte, 0x89, 'must start at PNG header byte, not backing buffer padding');

  h.createdSources[0].infoDeferred.resolve(h.defaultInfo());
  await tick();
  assert.equal(h.createPixelMapCalls.length, 1);
  assert.deepEqual(
    h.createPixelMapCalls[0].desiredSize,
    { width: 400, height: 1600 },
    'tall 800x3200 image must scale uniformly to 400x1600 rather than distorting to 800x1600'
  );

  const pm1 = h.makePixelMap('pm1');
  h.createdSources[0].pmDeferred.resolve(pm1);
  await tick();
  assert.equal(h.comp.pixels, pm1);
  assert.equal(h.createdSources[0].released, 1);

  // 3. Post-unmount @Monitor('base64') must not decode or leak native resources
  h.comp.aboutToDisappear();
  assert.equal(pm1.released, 1);
  h.comp.base64 = Buffer.from([1, 2, 3, 4]).toString('base64');
  h.comp.sourceChanged();
  await tick();
  assert.equal(h.createdSources.length, 1, 'post-unmount sourceChanged() must not allocate native ImageSource');
});

test('NotebookHtmlOutput stops WebView on text toggle and fences late attach/error/pageEnd events after toggle or unmount', () => {
  const h = createHtmlHarness();
  if (typeof h.aboutToAppear === 'function') h.aboutToAppear();
  h.fireAttach();
  assert.equal(h.loads, 1);

  // Toggle rendered -> plain text: must stop controller
  const stopsBefore = h.stops;
  h.clickToggle();
  assert.equal(h.showText, true);
  assert.equal(h.stops, stopsBefore + 1, 'switching from rendered HTML to plain text must call controller.stop()');

  // Late onControllerAttached while in text mode must NOT loadData
  h.fireAttach();
  assert.equal(h.loads, 1, 'late attach while in text mode must not call loadData');

  // Toggle back to rendered HTML (Web not yet attached)
  h.clickToggle();
  assert.equal(h.showText, false);
  // Stale error from previous Web before new Web attaches must NOT kick user back to plain text
  h.fireError(true);
  assert.equal(h.showText, false, 'stale onErrorReceive before new Web attaches must not revert to text mode');
  // Stale onPageEnd before new Web attaches must NOT clear allowBlankLoad latch
  h.firePageEnd('data:text/html;base64,abc');
  assert.equal(h.fireIntercept('data:text/html;base64,abc', true), false, 'stale onPageEnd must not lock out new Web initial load');

  // Unmount: late onControllerAttached, contentChanged, and toggle must be ignored
  h.aboutToDisappear();
  h.fireAttach();
  h.contentChanged();
  h.clickToggle();
  assert.equal(h.loads, 1, 'disposed NotebookHtmlOutput must not call loadData on late attach/contentChanged');
  assert.equal(h.fireIntercept('about:blank', true), true, 'disposed NotebookHtmlOutput must fail closed in onLoadIntercept');
});

test('NotebookFileView keys cells and outputs by document revision and output kind to prevent cross-notebook state leaks', () => {
  const source = readFileSync(compPath, 'utf8');
  assert.match(source, /docRevision/, 'NotebookFileView must track a document revision');
  const outputForEach = source.slice(source.indexOf('ForEach(cell.outputs'), source.indexOf(".id('file.notebook.cell.'"));
  assert.match(outputForEach, /docRevision/, 'output ForEach key must include docRevision');
  assert.match(outputForEach, /output\.kind/, 'output ForEach key must include output.kind');
  const cellForEach = source.slice(source.indexOf('ForEach(this.doc.cells'), source.indexOf(".id('file.notebook.root')"));
  assert.match(
    cellForEach,
    /String\(this\.docRevision\) \+ ':' \+ String\(cell\.id\) \+ ':' \+ cell\.kind/,
    'cell ForEach key must include docRevision'
  );
});

test('seeded interleaving: 50 seeds of NotebookImageOutput decodes and NotebookHtmlOutput toggles/callbacks leak zero PixelMaps/ImageSources and fire zero post-unmount loads', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const img = createImageHarness({ decodeSliceOffset: seed % 3 === 0 ? 4 : 0, rejectRelease: seed % 5 === 0 });
    const html = createHtmlHarness();

    let mounted = false;
    if (rng() < 0.3) {
      // Pre-mount monitor firing
      img.comp.sourceChanged();
    }
    mounted = true;
    img.comp.aboutToAppear();
    if (typeof html.aboutToAppear === 'function') html.aboutToAppear();

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.20) {
        img.comp.base64 = Buffer.from([0x89, step & 0xff, seed & 0xff, 0x47]).toString('base64');
        img.comp.sourceChanged();
      } else if (r < 0.45 && img.createdSources.length > 0) {
        const pending = img.createdSources.filter((s) => !s.infoSettled || (s.pmRequested && !s.pmSettled));
        if (pending.length > 0) {
          const s = pending[Math.floor(rng() * pending.length)];
          if (!s.infoSettled) {
            s.infoSettled = true;
            if (rng() < 0.15) s.infoDeferred.reject(new Error('decode'));
            else s.infoDeferred.resolve({ size: { width: 1200 + (step * 70), height: 600 + (step * 90) } });
          } else if (s.pmRequested && !s.pmSettled) {
            s.pmSettled = true;
            if (rng() < 0.15) s.pmDeferred.reject(new Error('pm'));
            else s.pmDeferred.resolve(img.makePixelMap(`s${seed}-${step}`));
          }
        }
      } else if (r < 0.60) {
        html.clickToggle();
      } else if (r < 0.72) {
        html.fireAttach();
      } else if (r < 0.82) {
        html.fireError(rng() < 0.8);
      } else if (r < 0.90) {
        html.firePageEnd(rng() < 0.3 ? 'about:blank' : 'data:text/html;base64,ok');
      } else if (r < 0.96) {
        html.dark = !html.dark;
        html.contentChanged();
      } else if (mounted) {
        mounted = false;
        img.comp.aboutToDisappear();
        html.aboutToDisappear();
      }
      await tick();
    }

    if (mounted) {
      mounted = false;
      img.comp.aboutToDisappear();
      html.aboutToDisappear();
    }

    const sourcesAfterUnmount = img.createdSources.length;
    const loadsAfterUnmount = html.loads;

    // Drain every pending decode after unmount
    for (const s of img.createdSources) {
      if (!s.infoSettled) {
        s.infoSettled = true;
        s.infoDeferred.resolve({ size: { width: 100, height: 100 } });
      }
    }
    await tick();
    for (const s of img.createdSources) {
      if (s.pmRequested && !s.pmSettled) {
        s.pmSettled = true;
        s.pmDeferred.resolve(img.makePixelMap('late'));
      }
    }
    // Fire late monitors and Web callbacks after unmount
    img.comp.sourceChanged();
    html.fireAttach();
    html.fireError(true);
    html.firePageEnd('data:text/html;base64,late');
    html.contentChanged();
    html.clickToggle();

    await tick();
    await tick();

    assert.equal(img.createdSources.length, sourcesAfterUnmount, `seed=${seed}: post-unmount sourceChanged created ImageSource`);
    assert.equal(img.comp.pixels, undefined, `seed=${seed}: unmounted NotebookImageOutput retains PixelMap`);
    for (const s of img.createdSources) {
      assert.equal(s.released, 1, `seed=${seed}: leaked ImageSource #${s.id}`);
    }
    for (const pm of img.createdPixels) {
      assert.equal(pm.released, 1, `seed=${seed}: leaked PixelMap ${pm.tag}`);
    }
    assert.equal(html.loads, loadsAfterUnmount, `seed=${seed}: post-unmount NotebookHtmlOutput loaded WebView`);
  }
});
