import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

const HOST_PATH = new URL('../entry/src/main/ets/components/MarkdownRenderHost.ets', import.meta.url);

function extractBalancedBlock(src, startIdx, openChar, closeChar) {
  let depth = 0;
  let inSingle = false;
  let inDouble = false;
  let inTemplate = false;
  let escaped = false;
  for (let i = startIdx; i < src.length; i++) {
    const ch = src[i];
    if (escaped) {
      escaped = false;
      continue;
    }
    if (ch === '\\' && (inSingle || inDouble || inTemplate)) {
      escaped = true;
      continue;
    }
    if (!inDouble && !inTemplate && ch === '\'') {
      inSingle = !inSingle;
      continue;
    }
    if (!inSingle && !inTemplate && ch === '"') {
      inDouble = !inDouble;
      continue;
    }
    if (!inSingle && !inDouble && ch === '`') {
      inTemplate = !inTemplate;
      continue;
    }
    if (inSingle || inDouble || inTemplate) continue;
    if (ch === openChar) {
      depth++;
    } else if (ch === closeChar) {
      depth--;
      if (depth === 0) {
        return src.slice(startIdx, i + 1);
      }
    }
  }
  throw new Error(`unterminated ${openChar}...${closeChar} block at ${startIdx}`);
}

function extractCallbackExpr(src, modifierName) {
  const marker = `.${modifierName}(`;
  const idx = src.indexOf(marker);
  assert.notEqual(idx, -1, `missing ${marker} in MarkdownRenderHost.ets`);
  const callParens = extractBalancedBlock(src, idx + modifierName.length + 1, '(', ')');
  return callParens.slice(1, -1).trim();
}

function loadMarkdownRenderHostClass({ webview, image, markdownRenderQueue }) {
  const src = readFileSync(HOST_PATH, 'utf8');
  const bridgeIdx = src.indexOf('class MarkdownRenderBridgeHost');
  const structIdx = src.indexOf('export struct MarkdownRenderHost {');
  const buildIdx = src.indexOf('  build() {', structIdx);
  assert.notEqual(bridgeIdx, -1, 'missing MarkdownRenderBridgeHost');
  assert.notEqual(structIdx, -1, 'missing MarkdownRenderHost');
  assert.notEqual(buildIdx, -1, 'missing build()');

  const onPageEndExpr = extractCallbackExpr(src.slice(buildIdx), 'onPageEnd');
  const onRenderExitedExpr = extractCallbackExpr(src.slice(buildIdx), 'onRenderExited');

  const helperDefs = src.slice(bridgeIdx, structIdx).replace(/@ComponentV2\s*/g, '');
  const structHeaderAndMethods = src
    .slice(structIdx, buildIdx)
    .replace('export struct MarkdownRenderHost {', 'class MarkdownRenderHost {')
    .replace(/@Local\s+/g, '');

  const tsCode = [
    helperDefs,
    structHeaderAndMethods,
    '  getUIContext(): { getHostContext(): Object } { return { getHostContext: () => ({}) }; }',
    `  triggerOnPageEnd(): void { (${onPageEndExpr})(); }`,
    `  triggerOnRenderExited(): void { (${onRenderExitedExpr})(); }`,
    '}'
  ].join('\n');

  const jsCode = stripTypeScriptTypes(tsCode) + '\nreturn MarkdownRenderHost;';
  const factory = new Function(
    'webview',
    'image',
    'markdownRenderQueue',
    'extractMathAlphaFromWhiteMatte',
    'extractRgbaFromWhiteBlackMatte',
    'hasMatteForegroundPixels',
    'isAllowedMarkdownRenderUrl',
    'RENDER_MAX_WIDTH_VP',
    jsCode
  );

  return factory(
    webview,
    image,
    markdownRenderQueue,
    () => new Uint8Array(0),
    () => new Uint8Array(0),
    () => true,
    () => true,
    680
  );
}

function createFakeQueue() {
  return {
    executor: undefined,
    registerCalls: [],
    unregisterCalls: [],
    ensureHostDir() {},
    registerExecutor(fn) {
      this.registerCalls.push(fn);
      this.executor = fn;
    },
    unregisterExecutor(fn) {
      this.unregisterCalls.push(fn);
      if (this.executor === fn) {
        this.executor = undefined;
      }
    }
  };
}

function createFakeWebviewModule({ onRunJavaScript, onWebPageSnapshot } = {}) {
  const controllers = [];
  class FakeWebviewController {
    constructor() {
      this.stopped = 0;
      this.jsCalls = [];
      controllers.push(this);
    }
    static enableWholeWebPageDrawing() {}
    stop() {
      this.stopped++;
    }
    runJavaScript(script, cb) {
      this.jsCalls.push({ script, hasCb: typeof cb === 'function' });
      if (onRunJavaScript) {
        return onRunJavaScript(this, script, cb);
      }
      if (typeof cb === 'function') {
        cb(undefined, '');
        return undefined;
      }
      return Promise.resolve('');
    }
    webPageSnapshot(opts, cb) {
      if (onWebPageSnapshot) {
        onWebPageSnapshot(this, opts, cb);
        return;
      }
      cb(new Error('not_implemented'), undefined);
    }
  }
  return {
    controllers,
    webview: { WebviewController: FakeWebviewController }
  };
}

function createFakeImageModule() {
  return {
    PixelMapFormat: { RGBA_8888: 3, BGRA_8888: 4 },
    AlphaType: { PREMUL: 2 },
    createPixelMapFromPixels: async () => ({
      release: async () => {}
    }),
    createImagePacker: () => ({
      packToData: async () => new Uint8Array([137, 80, 78, 71]).buffer,
      release: async () => {}
    })
  };
}

test('late onPageEnd after aboutToDisappear does not re-register disposed host or overwrite active host', () => {
  const queue = createFakeQueue();
  const { webview } = createFakeWebviewModule();
  const Host = loadMarkdownRenderHostClass({
    webview,
    image: createFakeImageModule(),
    markdownRenderQueue: queue
  });

  const oldHost = new Host();
  const newHost = new Host();

  oldHost.aboutToAppear();
  oldHost.aboutToDisappear();

  newHost.aboutToAppear();
  newHost.triggerOnPageEnd();
  assert.equal(queue.executor, newHost.executor, 'new host must own the global render queue');

  // Delayed onPageEnd from oldHost's tearing-down ArkWeb arrives after unmount.
  oldHost.triggerOnPageEnd();

  assert.equal(oldHost.pageReady, false, 'disposed host must remain not ready');
  assert.equal(
    queue.executor,
    newHost.executor,
    'late onPageEnd from disposed host must not overwrite active host on markdownRenderQueue'
  );
  assert.equal(queue.registerCalls.length, 1, 'disposed host must not call registerExecutor');
});

test('onRenderExited after aboutToDisappear does not recreate WebviewController or bump webEpoch', () => {
  const queue = createFakeQueue();
  const { webview, controllers } = createFakeWebviewModule();
  const Host = loadMarkdownRenderHostClass({
    webview,
    image: createFakeImageModule(),
    markdownRenderQueue: queue
  });

  const host = new Host();
  host.aboutToAppear();
  host.triggerOnPageEnd();
  assert.equal(controllers.length, 1);
  assert.equal(host.webEpoch, 0);

  host.aboutToDisappear();
  const controllerBeforeExit = host.controller;

  host.triggerOnRenderExited();

  assert.equal(host.webEpoch, 0, 'disposed host must not bump webEpoch on late onRenderExited');
  assert.equal(host.controller, controllerBeforeExit, 'disposed host must not allocate a new WebviewController');
  assert.equal(controllers.length, 1, 'no new WebviewController instance should be created after disposal');
});

test('live host still recovers from onRenderExited by recreating WebviewController and bumping webEpoch', () => {
  const queue = createFakeQueue();
  const { webview, controllers } = createFakeWebviewModule();
  const Host = loadMarkdownRenderHostClass({
    webview,
    image: createFakeImageModule(),
    markdownRenderQueue: queue
  });

  const host = new Host();
  host.aboutToAppear();
  host.triggerOnPageEnd();
  assert.equal(queue.executor, host.executor);

  host.triggerOnRenderExited();
  assert.equal(host.pageReady, false);
  assert.equal(queue.executor, undefined);
  assert.equal(host.webEpoch, 1);
  assert.equal(controllers.length, 2);

  host.triggerOnPageEnd();
  assert.equal(host.pageReady, true);
  assert.equal(queue.executor, host.executor);
});

test('executeSpec finally skips clearOut JS after disposal and catches async clearOut rejection when active', async () => {
  const unhandled = [];
  const onUnhandled = (reason) => unhandled.push(reason);
  process.on('unhandledRejection', onUnhandled);

  try {
    // Part 1: host is disposed mid-render during snapshot capture -> finally must NOT invoke clearOut JS.
    const queue1 = createFakeQueue();
    let host1;
    let releaseSnapshot;
    const mod1 = createFakeWebviewModule({
      onRunJavaScript(_ctrl, script, cb) {
        if (typeof cb === 'function') {
          const idMatch = script.match(/"(job-\d+)"/);
          const id = idMatch ? idMatch[1] : 'job-1';
          cb(undefined, '');
          queueMicrotask(() => {
            host1.bridgeProxy.onDone(JSON.stringify({ id, rect: [0, 0, 80, 24] }));
          });
          return undefined;
        }
        return Promise.reject(new Error('controller_disposed'));
      },
      onWebPageSnapshot(_ctrl, _opts, cb) {
        releaseSnapshot = () => cb(new Error('snapshot_cancelled'), undefined);
      }
    });
    const Host1 = loadMarkdownRenderHostClass({
      webview: mod1.webview,
      image: createFakeImageModule(),
      markdownRenderQueue: queue1
    });
    host1 = new Host1();
    host1.aboutToAppear();
    host1.triggerOnPageEnd();

    const jobPromise = host1.executor({
      key: 'k1',
      kind: 'inlineMath',
      source: 'x^2',
      points: 16,
      dark: false
    });

    await new Promise((r) => setTimeout(r, 10));
    assert.equal(typeof releaseSnapshot, 'function', 'snapshot should be in flight');

    host1.aboutToDisappear();
    releaseSnapshot();

    await assert.rejects(jobPromise);
    await new Promise((r) => setTimeout(r, 10));

    const clearCalls1 = host1.controller.jsCalls.filter((c) => c.script.includes('clearOut'));
    assert.equal(clearCalls1.length, 0, 'finally must not invoke clearOut runJavaScript after host disposal');
    assert.equal(unhandled.length, 0, 'disposal during render must not leave unhandled rejections');

    // Part 2: render succeeds on an active host, but clearOut Promise rejects asynchronously during teardown.
    const queue2 = createFakeQueue();
    let host2;
    const fakePixelMap = {
      getImageInfo: async () => ({
        size: { width: 80, height: 24 },
        pixelFormat: 3
      }),
      readPixelsSync: ({ pixels }) => {
        const view = new Uint8Array(pixels);
        view.set([255, 255, 255, 255]);
      },
      crop: async () => {},
      getBytesNumberPerRow: () => 80 * 4,
      getPixelBytesNumber: () => 80 * 24 * 4,
      readAllPixelsToBuffer: async () => {},
      release: async () => {}
    };
    const mod2 = createFakeWebviewModule({
      onRunJavaScript(_ctrl, script, cb) {
        if (typeof cb === 'function') {
          const idMatch = script.match(/"(job-\d+)"/);
          const id = idMatch ? idMatch[1] : 'job-1';
          cb(undefined, '');
          queueMicrotask(() => {
            host2.bridgeProxy.onDone(JSON.stringify({ id, rect: [0, 0, 80, 24] }));
          });
          return undefined;
        }
        return Promise.reject(new Error('webview_tearing_down'));
      },
      onWebPageSnapshot(_ctrl, _opts, cb) {
        cb(undefined, { status: true, imagePixelMap: fakePixelMap });
      }
    });
    const Host2 = loadMarkdownRenderHostClass({
      webview: mod2.webview,
      image: createFakeImageModule(),
      markdownRenderQueue: queue2
    });
    host2 = new Host2();
    host2.aboutToAppear();
    host2.triggerOnPageEnd();

    const out = await host2.executor({
      key: 'k2',
      kind: 'inlineMath',
      source: 'a+b',
      points: 16,
      dark: false
    });
    assert.equal(out.key, 'k2');
    await new Promise((r) => setTimeout(r, 10));

    const clearCalls2 = host2.controller.jsCalls.filter((c) => c.script.includes('clearOut'));
    assert.equal(clearCalls2.length, 1, 'active host should still call clearOut after render');
    assert.equal(unhandled.length, 0, 'async clearOut rejection must be caught and not become unhandled');
  } finally {
    process.off('unhandledRejection', onUnhandled);
  }
});
