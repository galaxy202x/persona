import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as AssistantHTMLCardCore from '../entry/src/main/ets/core/AssistantHTMLCard.ts';
import * as McpAppsBridge from '../entry/src/main/ets/core/McpAppsBridge.ts';

const cardPath = new URL('../entry/src/main/ets/components/AssistantHTMLCard.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeFakeController() {
  let attached = false;
  const loads = [];
  const stops = [];
  const jsRuns = [];
  return {
    get _attached() { return attached; },
    _setAttached(v) { attached = v; },
    loads,
    stops,
    jsRuns,
    stop() {
      stops.push('stop');
    },
    loadUrl(url) {
      if (!attached) throw new Error('controller_not_attached');
      loads.push({ kind: 'url', url });
    },
    loadData(data, mime, encoding) {
      if (!attached) throw new Error('controller_not_attached');
      loads.push({ kind: 'data', data, mime, encoding });
    },
    runJavaScript(code) {
      if (!attached) throw new Error('controller_not_attached');
      jsRuns.push(code);
      return Promise.resolve('');
    }
  };
}

function loadHTMLCardHarness({ performHTMLAction } = {}) {
  const source = readFileSync(cardPath, 'utf8');
  const helperStart = source.indexOf('class HTMLCardBridgeHost {');
  const structStart = source.indexOf('@ComponentV2\nexport struct AssistantHTMLCard {');
  const bodyStart = source.indexOf('  private inlineAttached:', structStart);
  const firstBuilder = source.indexOf('  @Builder\n  private sandboxedWeb(', structStart);
  assert.ok(helperStart > 0 && structStart > helperStart && bodyStart > structStart && firstBuilder > bodyStart);

  const helperSrc = source.slice(helperStart, structStart);
  const methodsSrc = source
    .slice(bodyStart, firstBuilder)
    .replace(/@Monitor\([^\n]*\)\s*/g, '');

  const inlineController = makeFakeController();
  const modalController = makeFakeController();
  const dialogs = [];
  let uuidCounter = 0;

  const util = { generateRandomUUID: () => `uuid-${++uuidCounter}` };
  const Wire = {
    text: (obj, key) => (typeof obj?.[key] === 'string' ? obj[key] : ''),
    bool: (obj, key) => obj?.[key] === true
  };
  const Colors = {
    styleID: 'default',
    stylePage: '#FFFFFF',
    styleCard: '#F7F7F7',
    styleEdge: '#E0E0E0',
    hasCustomAccent: false,
    interfaceAccent: ''
  };
  const tr = (k) => k;
  const assistantViewOpenTarget = (u) => (u && u.startsWith('https://') ? u : '');
  class WebResourceResponse {
    setResponseCode() {}
    setReasonMessage() {}
    setResponseData() {}
    setResponseEncoding() {}
    setResponseMimeType() {}
    setResponseIsReady() {}
  }

  const wrapped = `${helperSrc}
class Harness {
  model;
  item;
  componentKey = 'card-1';
  active = true;
  autoRun = true;
  onOpenLink = () => {};
  env = { dark: false, foreground: true, isCompactSlab: false };
  onScreen = false;
  stopped = false;
  running = false;
  expanded = false;
  budgetOwned = false;
  webEpoch = 0;
  adaptiveHeight = undefined;
  containerWidth = 360;
  inlineController;
  modalController;
  constructor(model, item, inlineCtrl, modalCtrl) {
    this.model = model;
    this.item = item;
    this.inlineController = inlineCtrl;
    this.modalController = modalCtrl;
  }
  getUIContext() {
    return {
      showAlertDialog(opts) {
        dialogs.push(opts);
      }
    };
  }
${methodsSrc}
}`;

  const coreKeys = Object.keys(AssistantHTMLCardCore);
  const coreVals = coreKeys.map((k) => AssistantHTMLCardCore[k]);
  const mcpKeys = Object.keys(McpAppsBridge);
  const mcpVals = mcpKeys.map((k) => McpAppsBridge[k]);

  const Harness = new Function(
    'util',
    'Wire',
    'Colors',
    'tr',
    'assistantViewOpenTarget',
    'WebResourceResponse',
    ...coreKeys,
    ...mcpKeys,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(util, Wire, Colors, tr, assistantViewOpenTarget, WebResourceResponse, ...coreVals, ...mcpVals);

  const model = {
    htmlExecutionEnabled: true,
    visualAnswersDensity: 'balanced',
    intelligentUIV1: false,
    htmlBridgeEnabled: true,
    htmlAnswered: false,
    htmlFallbackText: 'fallback',
    viewVersion: 1,
    revision: 1,
    performHTMLAction
  };
  const item = { key: 'card-1', html: '<div>v1</div>', title: 'Card', streaming: false };
  const harness = new Harness(model, item, inlineController, modalController);
  return { harness, model, item, inlineController, modalController, dialogs };
}

test('AssistantHTMLCard resets inlineAttached on off-screen teardown so re-entry sourceChanged does not crash and stopExecution', (t) => {
  const { harness, inlineController } = loadHTMLCardHarness();
  t.after(() => harness.aboutToDisappear());

  harness.aboutToAppear();
  harness.visibleAreaChanged(true, 1);
  // Mount inline WebView and attach controller.
  inlineController._setAttached(true);
  harness.inlineAttached = true;
  harness.loadIntoController(inlineController, true);
  assert.equal(inlineController.loads.filter((l) => l.kind === 'data').length, 1);

  // User scrolls off-screen: isExecuting() flips false and ArkUI unmounts inline Web.
  harness.visibleAreaChanged(false, 0);
  inlineController._setAttached(false);

  // User scrolls back on-screen: Web is mounting, onControllerAttached has NOT fired yet,
  // and a streaming/source update arrives before attach completes.
  harness.visibleAreaChanged(true, 1);
  harness.item = { key: 'card-1', html: '<div>v2</div>', title: 'Card', streaming: false };
  harness.sourceChanged();

  assert.equal(harness.stopped, false, 'sourceChanged before remounted Web attaches must not call stopExecution()');
  assert.equal(harness.isExecuting(), true, 'card must remain executing while waiting for onControllerAttached');

  // Now ArkWeb finishes mounting and fires onControllerAttached.
  inlineController._setAttached(true);
  harness.inlineAttached = true;
  harness.loadIntoController(inlineController, true);
  assert.equal(inlineController.loads.filter((l) => l.kind === 'data').length, 2, 'remounted inline Web must load v2 HTML cleanly');
});

test('AssistantHTMLCard clears attached state on fullscreen expand and system-Back modal dismissal', (t) => {
  const { harness, inlineController, modalController } = loadHTMLCardHarness();
  t.after(() => harness.aboutToDisappear());

  harness.aboutToAppear();
  harness.visibleAreaChanged(true, 1);
  inlineController._setAttached(true);
  harness.inlineAttached = true;
  harness.loadIntoController(inlineController, true);

  // Guest switches to fullscreen modal: inline Web unmounts while modal Web mounts.
  harness.applyDisplayMode('fullscreen');
  inlineController._setAttached(false);
  assert.equal(harness.inlineAttached, false, 'expanding to fullscreen must mark inlineController detached');

  modalController._setAttached(true);
  harness.modalAttached = true;
  harness.loadIntoController(modalController, false);

  // User dismisses bindContentCover via system Back (two-way $$this.expanded flips false).
  harness.expanded = false;
  modalController._setAttached(false);
  if (typeof harness.expandedChanged === 'function') harness.expandedChanged();

  assert.equal(harness.modalAttached, false, 'system-Back dismissal must mark modalController detached');
  assert.equal(harness.inlineAttached, false, 'inlineController must stay detached until remounted Web attaches');

  // Theme or source update before remounted inline Web attaches must not throw into stopExecution().
  harness.item = { key: 'card-1', html: '<div>after-back</div>', title: 'Card', streaming: false };
  harness.sourceChanged();
  assert.equal(harness.stopped, false, 'sourceChanged immediately after Back dismissal must not kill the card');
});

test('AssistantHTMLCard fences late confirmBridgeRequest completion when model.viewVersion advances', async (t) => {
  const actionGate = createDeferred();
  const { harness, model, inlineController } = loadHTMLCardHarness({
    performHTMLAction: () => actionGate.promise
  });
  t.after(() => harness.aboutToDisappear());

  harness.aboutToAppear();
  harness.visibleAreaChanged(true, 1);
  inlineController._setAttached(true);
  harness.inlineAttached = true;
  harness.loadIntoController(inlineController, true);

  const reqV1 = { kind: 'reply', text: 'Approve v1', url: '' };
  assert.equal(harness.actionState.receive(reqV1, false), true);
  harness.confirmBridgeRequest(reqV1, harness.instanceNonce, 1);

  // Before v1 completes, the conversation advances to viewVersion 2 and restarts/reloads the card.
  model.viewVersion = 2;
  harness.actionState.restart();
  harness.item = { key: 'card-1', html: '<div>v2</div>', title: 'Card', streaming: false };
  harness.sourceChanged();

  // Now stale v1 reply completes with ok=true.
  actionGate.resolve(true);
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(
    harness.actionState.consumed,
    false,
    'stale viewVersion=1 reply completion must not lock actionState.consumed on viewVersion=2'
  );
  const reqV2 = { kind: 'reply', text: 'Approve v2', url: '' };
  assert.equal(harness.actionState.receive(reqV2, false), true, 'viewVersion=2 must still accept a reply action');
});
