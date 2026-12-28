import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { isSandboxInitialLoadUrl } from '../entry/src/main/ets/core/AssistantHTMLCard.ts';

const htmlFileViewPath = new URL('../entry/src/main/ets/components/HTMLFileView.ets', import.meta.url);

function loadHtmlFileViewHarness() {
  const source = readFileSync(htmlFileViewPath, 'utf8');
  const start = source.indexOf('  private handleLoadIntercept(');
  const end = source.indexOf('\n  build() {', start);
  assert.ok(start > 0 && end > start, 'expected handleLoadIntercept method in HTMLFileView.ets');
  const methodSrc = source.slice(start, end);
  const classSrc = `class Harness {\n  allowBlankLoad = true;\n  opened = [];\n  onOpenLink(url) { this.opened.push(url); }\n${methodSrc}\n}`;
  const Harness = new Function(
    'isSandboxInitialLoadUrl',
    stripTypeScriptTypes(classSrc, { mode: 'transform' }) + '\nreturn Harness;'
  )(isSandboxInitialLoadUrl);
  return { source, harness: new Harness() };
}

test('HTMLFileView blocks subframe, non-gesture, and persona:// navigations without invoking onOpenLink', () => {
  const { source, harness } = loadHtmlFileViewHarness();

  // Initial sandbox loadData on main frame is allowed while allowBlankLoad is armed.
  assert.equal(harness.handleLoadIntercept('data:text/html;base64,PGh0bWw+PC9odG1sPg==', true, false), false);
  assert.deepEqual(harness.opened, []);

  // Subframe navigations (e.g. <iframe src="...">) must never trigger onOpenLink, even with gesture=true.
  assert.equal(harness.handleLoadIntercept('https://evil.example/frame', false, false), true);
  assert.equal(harness.handleLoadIntercept('https://evil.example/frame-click', false, true), true);
  assert.equal(harness.handleLoadIntercept('persona://open?dest=recording&autoStart=1', false, false), true);
  assert.deepEqual(harness.opened, [], 'subframe navigations must not invoke onOpenLink');

  // Non-gesture main-frame navigations (e.g. meta refresh or script redirect) must not invoke onOpenLink.
  assert.equal(harness.handleLoadIntercept('https://evil.example/meta-refresh', true, false), true);
  assert.equal(harness.handleLoadIntercept('http://evil.example/script-redirect', true, false), true);
  assert.deepEqual(harness.opened, [], 'non-gesture redirects must not invoke onOpenLink');

  // Untrusted HTML must never be allowed to dispatch internal persona:// deep links even on user click.
  assert.equal(harness.handleLoadIntercept('persona://open?template=untrusted', true, true), true);
  assert.equal(harness.handleLoadIntercept('persona://pair?host=attacker.invalid&code=123456', true, true), true);
  assert.deepEqual(harness.opened, [], 'persona:// deep links from HTML previews must not invoke onOpenLink');

  // Explicit user-gesture main-frame http/https link clicks stay intercepted inside WebView and open via onOpenLink.
  assert.equal(harness.handleLoadIntercept('https://docs.example.com/guide', true, true), true);
  assert.equal(harness.handleLoadIntercept('http://docs.example.com/ref', true, true), true);
  assert.deepEqual(harness.opened, ['https://docs.example.com/guide', 'http://docs.example.com/ref']);

  // Verify the Web onLoadIntercept wiring forwards event.data.isRequestGesture().
  assert.match(
    source,
    /\.onLoadIntercept\(\(event\): boolean => \{[\s\S]*?event\.data\.isRequestGesture\(\)/,
    'HTMLFileView onLoadIntercept must pass event.data.isRequestGesture() to handleLoadIntercept'
  );
});
