import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const previewPath = new URL('../entry/src/main/ets/components/WebPublishPreview.ets', import.meta.url);

function loadPreviewHarness(address) {
  const source = readFileSync(previewPath, 'utf8');
  const methodsStart = source.indexOf('  private timer: number = -1;');
  const buildStart = source.indexOf('  build() {');
  assert.ok(methodsStart > 0 && buildStart > methodsStart, 'expected methods and build in WebPublishPreview.ets');
  const interceptMatch = source.match(/\.onLoadIntercept\(([\s\S]*?)\)\n\s*\.onSslErrorEventReceive/);
  assert.ok(interceptMatch, 'expected .onLoadIntercept handler in WebPublishPreview.ets');

  const classBody = source.slice(methodsStart, buildStart);
  const handlerExpr = interceptMatch[1].trim();
  const classSrc = `class Harness {\n  address = ${JSON.stringify(address)};\n  controller = { stopped: 0, stop() { this.stopped++; } };\n  failed = false;\n  loading = true;\n${classBody}\n  runLoadIntercept(event) { const fn = ${handlerExpr}; return fn(event); }\n}`;
  const Harness = new Function(stripTypeScriptTypes(classSrc, { mode: 'transform' }) + '\nreturn Harness;')();
  return new Harness();
}

function makeEvent(url, mainFrame) {
  return {
    data: {
      getRequestUrl: () => url,
      isMainFrame: () => mainFrame
    }
  };
}

test('WebPublishPreview blocks subframe navigations and off-address main-frame navigations, and stops controller on disappear', () => {
  const target = 'https://pages.example.com/preview/draft-1';
  const harness = loadPreviewHarness(target);

  // Exact main-frame preview URL is allowed.
  assert.equal(harness.runLoadIntercept(makeEvent(target, true)), false);

  // Different main-frame URL is blocked.
  assert.equal(harness.runLoadIntercept(makeEvent('https://evil.example/phish', true)), true);

  // Any iframe / subframe navigation must be blocked, even if same-origin or external.
  assert.equal(
    harness.runLoadIntercept(makeEvent('https://evil.example/tracker', false)),
    true,
    'external subframe navigation must be blocked'
  );
  assert.equal(
    harness.runLoadIntercept(makeEvent(target, false)),
    true,
    'subframe navigation must be blocked'
  );
  assert.equal(
    harness.runLoadIntercept(makeEvent('persona://open?dest=assistant', false)),
    true,
    'deep-link subframe navigation must be blocked'
  );

  // Disappearing cancels pending load on the WebviewController.
  harness.aboutToDisappear();
  assert.equal(harness.controller.stopped, 1, 'aboutToDisappear must stop the WebView controller');
});
