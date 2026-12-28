import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const readerPath = new URL('../entry/src/main/ets/components/LinkReader.ets', import.meta.url);

function extractWebHandler(source, methodName) {
  const marker = `.${methodName}(`;
  const idx = source.indexOf(marker);
  assert.ok(idx > 0, `missing ${marker} in LinkReader.ets`);
  let start = idx + marker.length;
  let depth = 1;
  let i = start;
  while (i < source.length && depth > 0) {
    const ch = source[i];
    if (ch === '(') depth++;
    else if (ch === ')') depth--;
    i++;
  }
  assert.equal(depth, 0, `unbalanced parens for ${marker}`);
  return source.slice(start, i - 1).trim();
}

function loadLinkReaderHarness({ initialAddress = 'https://first.example.test' } = {}) {
  const source = readFileSync(readerPath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct LinkReader {');
  const fieldsStart = source.indexOf('  private controller:', structStart);
  const buildStart = source.indexOf('  build() {', structStart);
  assert.ok(structStart > 0 && fieldsStart > structStart && buildStart > fieldsStart);

  const methodsSrc = source
    .slice(fieldsStart, buildStart)
    .replace(/@Monitor\([^)]*\)\s*/g, '')
    .replace(/private controller:[^\n]+/, '  private controller: any;');

  const onAttachedExpr = extractWebHandler(source, 'onControllerAttached');
  const onPageBeginExpr = extractWebHandler(source, 'onPageBegin');
  const onPageEndExpr = extractWebHandler(source, 'onPageEnd');
  const onErrorExpr = extractWebHandler(source, 'onErrorReceive');
  const onSslExpr = extractWebHandler(source, 'onSslErrorEventReceive');

  function readerLink(value) {
    if (!value || value.length > 8192 || /[\r\n\\]/.test(value)) return '';
    try {
      const parsed = new URL(value);
      if (!['https:', 'http:'].includes(parsed.protocol.toLowerCase()) || !parsed.hostname || parsed.username || parsed.password) return '';
      return parsed.toString();
    } catch (_) {
      return '';
    }
  }
  function readerHost(value) {
    try { return new URL(readerLink(value)).hostname; } catch (_) { return ''; }
  }

  let controllerAttached = false;
  const loadedUrls = [];
  const stops = [];
  const hosts = [];

  const controller = {
    _setAttached(v) { controllerAttached = v; },
    loadUrl(u) {
      if (!controllerAttached) throw new Error('controller_not_attached');
      loadedUrls.push(u);
    },
    stop() {
      stops.push('stop');
    },
    accessBackward() {
      if (!controllerAttached) throw new Error('controller_not_attached');
      return true;
    },
    refresh() {},
    backward() {}
  };

  const wrapped = `class Harness {
  address;
  onHost;
  env = { isCompactSlab: false, fontScale: 1 };
  paneWidth = 400;
  loading = true;
  failed = false;
  progress = 0;
  backward = false;
  constructor(address, controller, onHost) {
    this.address = address;
    this.controller = controller;
    this.onHost = onHost;
  }
${methodsSrc}
  fireControllerAttached() { return (${onAttachedExpr})(); }
  firePageBegin(url) { return (${onPageBeginExpr})({ url }); }
  firePageEnd() { return (${onPageEndExpr})(); }
  fireErrorReceive(isMainFrame) { return (${onErrorExpr})({ request: { isMainFrame: () => isMainFrame } }); }
  fireSslError(handler) { return (${onSslExpr})({ handler }); }
}`;

  const Harness = new Function(
    'readerLink',
    'readerHost',
    'Tokens',
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(readerLink, readerHost, { isCompactWidth: () => false });

  const harness = new Harness(initialAddress, controller, (h) => hosts.push(h));
  if (typeof harness.aboutToAppear === 'function') harness.aboutToAppear();
  return { harness, controller, loadedUrls, stops, hosts };
}

test('LinkReader loads updated address when address changes before onControllerAttached fires', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { harness, controller, loadedUrls } = loadLinkReaderHarness({
    initialAddress: 'https://first.example.test/page'
  });
  t.after(() => harness.aboutToDisappear());

  // User switches to a second URL before the WebView finishes attaching.
  harness.address = 'https://second.example.test/page';
  harness.addressChanged();
  assert.equal(loadedUrls.length, 0);

  // ArkWeb finishes attaching (having mounted with the first URL).
  controller._setAttached(true);
  harness.fireControllerAttached();

  assert.deepEqual(
    loadedUrls,
    ['https://second.example.test/page'],
    'onControllerAttached must load the newer address instead of leaving the WebView stuck on the initial URL'
  );
});

test('LinkReader resets attached state and cancels timeout when address clears so next valid URL mounts cleanly', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { harness, controller, loadedUrls } = loadLinkReaderHarness({
    initialAddress: 'https://first.example.test/page'
  });
  t.after(() => harness.aboutToDisappear());

  controller._setAttached(true);
  harness.fireControllerAttached();
  harness.firePageBegin('https://first.example.test/page');
  assert.notEqual(harness.timeout, -1);

  // Address becomes empty/invalid -> ArkUI unmounts the Web component.
  harness.address = '';
  controller._setAttached(false);
  harness.addressChanged();

  assert.equal(harness.timeout, -1, 'clearing address must cancel pending load timeout');

  // Next valid URL arrives: Web is remounting (not attached yet).
  harness.address = 'https://third.example.test/page';
  harness.addressChanged();

  assert.equal(harness.failed, false, 'remounting with a new valid URL must not call loadUrl on a detached controller and mark failed');
  assert.equal(loadedUrls.length, 0);
});

test('LinkReader ignores post-disposal Web callbacks without leaking timeout or crashing on accessBackward', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { harness, controller, hosts } = loadLinkReaderHarness({
    initialAddress: 'https://first.example.test/page'
  });

  controller._setAttached(true);
  harness.fireControllerAttached();
  harness.aboutToDisappear();
  controller._setAttached(false);

  // Queued ArkWeb callbacks arrive after aboutToDisappear().
  harness.firePageBegin('https://first.example.test/page');
  assert.equal(harness.timeout, -1, 'post-disposal onPageBegin must not re-arm the 30s timeout timer');
  assert.equal(hosts.length, 0, 'post-disposal onPageBegin must not invoke onHost');

  assert.doesNotThrow(
    () => harness.firePageEnd(),
    'post-disposal onPageEnd must not throw when controller.accessBackward() fails on detached controller'
  );
});
