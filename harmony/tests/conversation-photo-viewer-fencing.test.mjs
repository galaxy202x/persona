import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { sameMessageImageSource } from '../entry/src/main/ets/core/MessageImageGallery.ts';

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

const viewerPath = new URL('../entry/src/main/ets/components/ConversationPhotoViewer.ets', import.meta.url);

function createHarness(opts = {}) {
  const source = readFileSync(viewerPath, 'utf8');
  const body = source
    .slice(source.indexOf('export struct ConversationPhotoViewer'), source.indexOf('  @Builder stage()'))
    .replace('export struct ConversationPhotoViewer', 'class Viewer')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const stats = {
    sourcesCreated: 0,
    sourcesReleased: 0,
    pixelMapsCreated: 0,
    pixelMapsReleased: 0
  };
  const loads = [];
  let closed = 0;

  const image = {
    createImageSource(data) {
      stats.sourcesCreated++;
      let srcReleased = false;
      return {
        async getImageInfo() {
          if (opts.onGetImageInfo) return opts.onGetImageInfo(data);
          return { size: { width: 320, height: 240 } };
        },
        async createPixelMap() {
          if (opts.onCreatePixelMap) await opts.onCreatePixelMap(data);
          stats.pixelMapsCreated++;
          let pmReleased = false;
          return {
            data,
            async release() {
              if (!pmReleased) {
                pmReleased = true;
                stats.pixelMapsReleased++;
              }
            }
          };
        },
        async release() {
          if (!srcReleased) {
            srcReleased = true;
            stats.sourcesReleased++;
          }
        }
      };
    }
  };

  const util = {
    Base64Helper: class {
      async encodeToString(bytes) {
        if (opts.onEncodeBase64) return opts.onEncodeBase64(bytes);
        return Buffer.from(bytes).toString('base64');
      }
    }
  };

  const loadMessageImage = (model, itemId, remotePath) => {
    if (opts.onLoadImage) return opts.onLoadImage(model, itemId, remotePath);
    const d = deferred();
    loads.push({ model, itemId, remotePath, gen: model.connectionGeneration(), deferred: d });
    return d.promise;
  };

  const Viewer = new Function(
    'image',
    'loadMessageImage',
    'sameMessageImageSource',
    'util',
    stripTypeScriptTypes(body + '\n}', { mode: 'transform' }) + '\nreturn Viewer;'
  )(image, loadMessageImage, sameMessageImageSource, util);

  let gen = 1;
  let currentScope = 'scope-a';
  let currentTarget = 'chat-a';
  const model = {
    connected: true,
    profile: { id: 'hub-a', hubId: 'hub-a' },
    target: () => currentTarget,
    scope: () => currentScope,
    connectionGeneration: () => gen,
    setTarget(t) { currentTarget = t; },
    setScope(s) { currentScope = s; },
    reconnect() { gen++; }
  };

  function makeRequest(tag, selectedIndex = 0, scope = 'scope-a', hub = 'hub-a', target = 'chat-a') {
    const entries = ['0', '1', '2'].map((i) => ({
      key: `${tag}-${i}`,
      itemId: `${tag}-${i}`,
      remotePath: '',
      target
    }));
    return { scope, hub, gallery: { entries, selectedIndex, signature: tag } };
  }

  const viewer = new Viewer();
  viewer.model = model;
  viewer.request = makeRequest('req1', 0);
  viewer.cached = () => opts.cached ? opts.cached() : undefined;
  viewer.onClose = () => {
    closed++;
    viewer.aboutToDisappear();
  };

  return { viewer, model, loads, stats, source, makeRequest, getClosed: () => closed };
}

const tick = () => new Promise((r) => setImmediate(r));

test('renderBytes() releases PixelMap if GIF Base64 encode throws and load() never deadlocks loading=true on ownership loss or unmount', async () => {
  let failEncode = true;
  const { viewer, loads, stats } = createHarness({
    onEncodeBase64: async () => {
      if (failEncode) throw new Error('encode_oom');
      return 'R0lGODlh';
    }
  });

  viewer.aboutToAppear();
  await tick();
  assert.equal(loads.length, 1);
  loads[0].deferred.resolve({ data: new Uint8Array([71, 73, 70]).buffer, mime: 'image/gif' });
  await tick();
  await tick();

  assert.equal(viewer.failed, true);
  assert.equal(viewer.loading, false);
  assert.equal(stats.pixelMapsCreated, 1);
  assert.equal(stats.pixelMapsReleased, 1, 'PixelMap must be released when Base64Helper.encodeToString throws');
  assert.equal(stats.sourcesReleased, stats.sourcesCreated);

  // Ownership loss mid-load (e.g. active toggled false without closing) must NOT deadlock loading=true!
  failEncode = false;
  const p = viewer.load();
  assert.equal(viewer.loading, true);
  viewer.active = false;
  loads[1].deferred.resolve({ data: new Uint8Array([137, 80, 78, 71]).buffer, mime: 'image/png' });
  await p;
  assert.equal(viewer.loading, false, 'loading must clear in finally when ticket matches even after owns() turns false');
  assert.equal(viewer.pixels, undefined, 'unowned load must not commit pixels');

  // Unmounting mid-load must also clear loading immediately!
  viewer.active = true;
  void viewer.load();
  assert.equal(viewer.loading, true);
  viewer.aboutToDisappear();
  assert.equal(viewer.loading, false, 'aboutToDisappear must clear loading=false');
  loads[2].deferred.reject(new Error('aborted'));
  await tick();
  assert.equal(stats.pixelMapsReleased, stats.pixelMapsCreated);
});

test('requestChanged() resets viewer for new request, connectionChanged() deduplicates same-gen loads but retries on reconnect, and select/onAnnotate enforce owns()', async () => {
  const { viewer, model, loads, stats, source, makeRequest } = createHarness();

  assert.match(source, /@Monitor\([^)]*'model'[^)]*\)/, 'ownerChanged must monitor model replacement');
  assert.match(source, /@Monitor\('request'\)/, 'viewer must monitor request changes');
  assert.match(source, /if\s*\(\s*this\.owns\(\)\s*&&\s*this\.loadedOriginal\s*\)\s*this\.onAnnotate\(/, 'onAnnotate click must verify this.owns()');

  viewer.aboutToAppear();
  await tick();
  assert.equal(loads.length, 1);
  assert.equal(loads[0].itemId, 'req1-0');

  // Same-generation connectionChanged() while already loading must NOT start a duplicate fetch!
  viewer.connectionChanged();
  await tick();
  assert.equal(loads.length, 1, 'connectionChanged during active same-generation load must not duplicate network fetch');

  // Reconnect (generation bump) while prior load hangs MUST start a fresh load!
  model.reconnect();
  viewer.connectionChanged();
  await tick();
  assert.equal(loads.length, 2, 'connectionChanged after generation bump must restart load');

  // Stale gen-1 completion must be ignored; gen-2 commits cleanly.
  const staleBytes = new Uint8Array([1, 2, 3]).buffer;
  const freshBytes = new Uint8Array([4, 5, 6]).buffer;
  loads[0].deferred.resolve({ data: staleBytes, mime: 'image/png' });
  await tick();
  assert.equal(viewer.pixels, undefined, 'stale generation load must not commit pixels');
  loads[1].deferred.resolve({ data: freshBytes, mime: 'image/png' });
  await tick();
  assert.equal(viewer.pixels.data, freshBytes);
  assert.equal(viewer.full, true);

  // Switching request on a mounted viewer must release old pixels, reset zoom/index/full, and load new request!
  viewer.zoom = 2.5;
  viewer.request = makeRequest('req2', 2);
  viewer.requestChanged();
  await tick();
  assert.equal(viewer.index, 2);
  assert.equal(viewer.zoom, 1);
  assert.equal(viewer.full, false);
  assert.equal(viewer.loadedOriginal, undefined);
  assert.equal(loads.length, 3);
  assert.equal(loads[2].itemId, 'req2-2');
  assert.equal(stats.pixelMapsReleased, 1, 'old PixelMap must be released on request switch');

  // Unmounting fences select() so post-unmount gestures cannot start new loads.
  viewer.aboutToDisappear();
  viewer.select(1);
  await tick();
  assert.equal(loads.length, 3, 'select() after unmount must not start a new load');
  loads[2].deferred.reject(new Error('aborted'));
  await tick();
  assert.equal(stats.pixelMapsReleased, stats.pixelMapsCreated);
});

test('seeded interleaving: 50 seeds of select, request swap, reconnect, GIF encode errors, ownership toggle, and unmount leak zero PixelMaps or ImageSources', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    let encodeFailNext = false;
    const { viewer, model, loads, stats, makeRequest } = createHarness({
      onEncodeBase64: async (bytes) => {
        if (encodeFailNext) {
          encodeFailNext = false;
          throw new Error('gif_encode_fail');
        }
        return Buffer.from(bytes).toString('base64');
      }
    });

    viewer.aboutToAppear();
    let reqCounter = 1;
    try {
      for (let step = 0; step < 30; step++) {
        const r = rng();
        if (r < 0.16) {
          viewer.select(Math.floor(rng() * 3));
        } else if (r < 0.28) {
          reqCounter++;
          viewer.request = makeRequest(`r${reqCounter}`, Math.floor(rng() * 3));
          viewer.requestChanged();
        } else if (r < 0.38) {
          model.reconnect();
          viewer.connectionChanged();
        } else if (r < 0.48) {
          model.connected = !model.connected;
          viewer.connectionChanged();
        } else if (r < 0.56) {
          viewer.active = !viewer.active;
          if (!viewer.active && rng() < 0.3) {
            viewer.ownerChanged();
          }
        } else if (r < 0.64) {
          encodeFailNext = true;
          void viewer.load();
        } else if (r < 0.90 && loads.length > 0) {
          const item = loads.splice(Math.floor(rng() * loads.length), 1)[0];
          if (rng() < 0.7) {
            const mime = rng() < 0.35 ? 'image/gif' : 'image/png';
            const tagBuf = new TextEncoder().encode(`${item.itemId}@g${item.gen}`).buffer;
            item.deferred.resolve({ data: tagBuf, mime });
          } else {
            item.deferred.reject(new Error('net_err'));
          }
        } else if (r >= 0.95) {
          viewer.aboutToDisappear();
        }
        await tick();
      }

      while (loads.length > 0) {
        loads.shift().deferred.reject(new Error('drain'));
      }
      for (let i = 0; i < 4; i++) await tick();

      assert.equal(viewer.loading, false, `seed=${seed}: loading deadlocked true after drain`);
      if (viewer.pixels && viewer.mounted) {
        const label = new TextDecoder().decode(viewer.pixels.data);
        const expectedItem = viewer.request.gallery.entries[viewer.index].itemId;
        assert.ok(
          label.startsWith(`${expectedItem}@`),
          `seed=${seed}: wrong photo rendered (${label} vs expected ${expectedItem})`
        );
      }
    } finally {
      viewer.aboutToDisappear();
      for (let i = 0; i < 4; i++) await tick();
      assert.equal(viewer.loading, false, `seed=${seed}: loading stuck true after unmount`);
      assert.equal(viewer.pixels, undefined, `seed=${seed}: pixels retained after unmount`);
      assert.equal(
        stats.pixelMapsReleased,
        stats.pixelMapsCreated,
        `seed=${seed}: native PixelMap leak (${stats.pixelMapsCreated} created, ${stats.pixelMapsReleased} released)`
      );
      assert.equal(
        stats.sourcesReleased,
        stats.sourcesCreated,
        `seed=${seed}: native ImageSource leak (${stats.sourcesCreated} created, ${stats.sourcesReleased} released)`
      );
    }
  }
});
