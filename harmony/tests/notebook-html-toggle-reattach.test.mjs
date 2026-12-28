import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { encodeHtmlUtf8Base64 } from '../entry/src/main/ets/core/AssistantHTMLCard.ts';
import { buildNotebookHtmlSnippet } from '../entry/src/main/ets/core/NotebookFile.ts';

const notebookViewPath = new URL('../entry/src/main/ets/components/NotebookFileView.ets', import.meta.url);

function loadNotebookHtmlHarness() {
  const source = readFileSync(notebookViewPath, 'utf8');
  const structStart = source.indexOf('struct NotebookHtmlOutput {');
  const nextStruct = source.indexOf('@ComponentV2\nstruct NotebookFoldedTextOutput', structStart);
  assert.ok(structStart > 0 && nextStruct > structStart, 'expected NotebookHtmlOutput struct');
  const structSrc = source.slice(structStart, nextStruct);

  const methodsStart = structSrc.indexOf('  private attached: boolean = false;');
  const buildStart = structSrc.indexOf('  build() {');
  assert.ok(methodsStart > 0 && buildStart > methodsStart);
  const methodsSrc = structSrc.slice(methodsStart, buildStart).replace(/@Monitor\([^\n]*\)\s*/g, '');

  const attachMatch = structSrc.match(/\.onControllerAttached\(\(\): void => \{([\s\S]*?)\n\s*\}\)/);
  const errorMatch = structSrc.match(/\.onErrorReceive\(\(event\): void => \{([\s\S]*?)\n\s*\}\)/);
  const toggleMatch = structSrc.match(/\.onClick\(\(\): void => \{([\s\S]*?)\n\s*\}\)\s*\n\s*\.id\('file\.notebook\.html\.toggle\.'/);
  assert.ok(attachMatch && errorMatch && toggleMatch, 'expected Web callbacks and toggle handler');

  const classSrc = `class Harness {
  html = '<table><tr><td>42</td></tr></table>';
  plainText = '42';
  dark = false;
  showText = false;
  webMounted = false;
  loads = 0;
  controller = {
    stop: () => {},
    loadData: (_data, _mime, _enc) => {
      if (!this.webMounted) {
        throw new Error('Init error. The WebviewController must be associated with a Web component');
      }
      this.loads++;
    }
  };
${methodsSrc}
  mountWeb() {
    this.webMounted = true;
    ${attachMatch[1]}
  }
  unmountWeb() {
    this.webMounted = false;
  }
  triggerMainFrameError() {
    const event = { request: { isMainFrame: () => true } };
    ${errorMatch[1]}
  }
  clickToggle() {
    const prev = this.showText;
    ${toggleMatch[1]}
    if (!prev && this.showText) {
      this.unmountWeb();
    }
  }
}`;

  const Harness = new Function(
    'buildNotebookHtmlSnippet',
    'encodeHtmlUtf8Base64',
    stripTypeScriptTypes(classSrc, { mode: 'transform' }) + '\nreturn Harness;'
  )(buildNotebookHtmlSnippet, encodeHtmlUtf8Base64);
  return new Harness();
}

test('NotebookHtmlOutput can switch from rendered HTML to plain text and back to rendered HTML', () => {
  const h = loadNotebookHtmlHarness();

  // Initial mount renders HTML inside Web.
  h.mountWeb();
  assert.equal(h.showText, false);
  assert.equal(h.loads, 1);

  // User switches to plain text -> Web unmounts.
  h.clickToggle();
  assert.equal(h.showText, true);
  assert.equal(h.webMounted, false);

  // User switches back to rendered HTML -> must stay in rendered mode until Web remounts and attaches.
  h.clickToggle();
  assert.equal(h.showText, false, 'switching back to rendered HTML must not snap back to plain text before Web remounts');

  // ArkUI remounts Web and fires onControllerAttached -> HTML loads cleanly.
  h.mountWeb();
  assert.equal(h.showText, false);
  assert.equal(h.loads, 2);
});

test('NotebookHtmlOutput error fallback resets attached state so retry to rendered mode succeeds', () => {
  const h = loadNotebookHtmlHarness();
  h.mountWeb();
  assert.equal(h.loads, 1);

  // Main-frame load error switches to text fallback and unmounts Web.
  h.triggerMainFrameError();
  h.unmountWeb();
  assert.equal(h.showText, true);

  // User clicks toggle to retry rendered view -> must stay showText=false and load once Web remounts.
  h.clickToggle();
  assert.equal(h.showText, false, 'retrying rendered view after error fallback must not immediately fail on detached controller');
  h.mountWeb();
  assert.equal(h.loads, 2);
});
