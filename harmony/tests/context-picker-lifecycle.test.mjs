import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ets') && specifier === './Wire') {
      return { url: new URL('./Wire.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('/Wire.ets')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const pickerPath = new URL('../entry/src/main/ets/components/ContextPicker.ets', import.meta.url);

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function flushMicrotasks() {
  return new Promise((resolve) => setImmediate(resolve));
}

function loadPickerHarness({ onCall, onKnowledge, onTodos, onInbox } = {}) {
  const source = readFileSync(pickerPath, 'utf8');
  const start = source.indexOf('  private queryTimer: number = -1;');
  const end = source.indexOf('  build() {');
  assert.ok(start > 0 && end > start, 'expected ContextPicker method body');

  const body = source
    .slice(start, end)
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  class HttpFailure extends Error {
    constructor(status = 500, code = 'failed') {
      super(code);
      this.status = status;
      this.code = code;
    }
  }

  const wrapped = `class Harness {
  model;
  kind = 'knowledge';
  active = true;
  onSelect = () => {};
  onRetired = () => {};
  rows = [];
  query = '';
  loading = true;
  failed = false;
  errorKey = 'failed';
  knowledgeKind = 'projects';
  constructor(model) { this.model = model; }
${body}
}`;

  const KNOWLEDGE_KINDS = ['projects', 'chats', 'people', 'docs', 'meetings', 'events', 'recordings'];
  const tr = (k) => k;
  const Harness = new Function(
    'ResourceRow', 'Wire', 'segment', 'KNOWLEDGE_KINDS', 'HttpFailure', 'tr',
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(ResourceRow, Wire, encodeURIComponent, KNOWLEDGE_KINDS, HttpFailure, tr);

  const calls = [];
  let gen = 1;
  let scope = 'hub-1/work';
  let target = 'chat-1';
  const repo = {
    async call(path, method = 'GET', bodyArg, contentType, admit) {
      calls.push({ kind: 'call', path, method, hasAdmit: typeof admit === 'function', admit });
      if (onCall) return onCall({ path, method, admit });
      return { results: [] };
    },
    async knowledge(k) {
      calls.push({ kind: 'knowledge', k });
      if (onKnowledge) return onKnowledge(k);
      return [];
    },
    async todos() {
      calls.push({ kind: 'todos' });
      if (onTodos) return onTodos();
      return [];
    },
    async inbox() {
      calls.push({ kind: 'inbox' });
      if (onInbox) return onInbox();
      return [];
    }
  };
  const model = {
    connected: true,
    profile: { id: 'hub-1', manager: 'work' },
    selected: { id: 'chat-1' },
    target: () => target,
    scope: () => scope,
    connectionGeneration: () => gen,
    owns: (g, s) => g === gen && s === scope,
    repo: () => repo,
    _setGen(g) { gen = g; },
    _setScope(s) { scope = s; },
    _setTarget(t) { target = t; }
  };

  return { harness: new Harness(model), model, repo, calls, source, HttpFailure };
}

test('ownerChanged fires onRetired at most once while mounted, never after unmount, and cancels pending queryTimer', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { harness, model, calls, source } = loadPickerHarness();
  let retiredCount = 0;
  harness.onRetired = () => { retiredCount++; };

  harness.aboutToAppear();
  await flushMicrotasks();
  calls.length = 0;

  // Type a search query to arm the 250ms debounce timer, then unmount.
  harness.queryChanged('roadmap');
  harness.aboutToDisappear();
  assert.equal(harness.queryTimer, -1, 'aboutToDisappear must reset queryTimer to -1');

  // Post-unmount reactive monitor callbacks MUST NOT fire onRetired()!
  harness.ownerChanged();
  harness.ownerChanged();
  assert.equal(retiredCount, 0, 'ownerChanged after aboutToDisappear must not call onRetired()');

  // Mounted retirement: arm timer, retire on target switch, ensure timer is cancelled and onRetired fires exactly once.
  const h2 = loadPickerHarness();
  let retired2 = 0;
  h2.harness.onRetired = () => { retired2++; };
  h2.harness.aboutToAppear();
  await flushMicrotasks();
  h2.calls.length = 0;

  h2.harness.queryChanged('budget');
  h2.model._setTarget('chat-2');
  h2.harness.ownerChanged();
  h2.harness.ownerChanged();
  t.mock.timers.tick(300);
  await flushMicrotasks();

  assert.equal(retired2, 1, 'ownerChanged must invoke onRetired() once per lifecycle, not repeatedly');
  assert.equal(h2.calls.length, 0, 'retiring picker must cancel pending search debounce timer');
  assert.match(source, /@Monitor\([^)]*['"]model['"][^)]*['"]kind['"][^)]*\)\s*ownerChanged/);
});

test('load() clears loading spinner on generation drop and passes admit predicate in loadKnowledge()', async () => {
  const gate = deferred();
  const { harness, model, calls } = loadPickerHarness({
    onCall: () => gate.promise
  });
  harness.aboutToAppear();
  await flushMicrotasks();

  // Trigger a knowledge search and drop generation mid-flight.
  harness.query = 'invoice';
  const req = harness.load();
  await flushMicrotasks();
  assert.equal(harness.loading, true);
  const searchCall = calls.find((c) => c.kind === 'call');
  assert.ok(searchCall, 'expected kb-search call');
  assert.equal(searchCall.hasAdmit, true, 'loadKnowledge must pass an admit predicate to repository.call()');

  // Generation bumps while request is in flight -> admit() must reject and finally must still clear loading.
  model._setGen(2);
  assert.equal(searchCall.admit(), false, 'admit predicate must return false once generation changed');
  gate.resolve({ results: [] });
  await req;
  assert.equal(harness.loading, false, 'loading spinner must clear even when load() completes after generation change');
  harness.aboutToDisappear();
});

test('selectKnowledgeKind bounds-checks index and cancels pending queryTimer', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { harness, calls, source } = loadPickerHarness();
  harness.aboutToAppear();
  await flushMicrotasks();
  calls.length = 0;

  assert.match(source, /selectKnowledgeKind\(/, 'Select.onSelect should delegate to bounds-checked selectKnowledgeKind');
  harness.queryChanged('pending');
  harness.selectKnowledgeKind(-1);
  harness.selectKnowledgeKind(999);
  assert.equal(harness.knowledgeKind, 'projects', 'out-of-bounds index must not corrupt knowledgeKind');

  harness.query = '';
  harness.selectKnowledgeKind(4); // 'meetings'
  assert.equal(harness.knowledgeKind, 'meetings');
  assert.equal(harness.queryTimer, -1, 'selecting a knowledge kind must cancel pending queryTimer');
  t.mock.timers.tick(300);
  await flushMicrotasks();
  assert.equal(calls.length, 1, 'cancelled queryTimer must not fire a duplicate load after selecting kind');
  harness.aboutToDisappear();
});

test('50-seed deterministic interleaving: loading never wedges and onRetired fires <= 1 time while mounted', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    let rng = (seed * 2654435761) >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const pending = [];
    const { harness, model } = loadPickerHarness({
      onCall: () => { const g = deferred(); pending.push({ kind: 'call', g }); return g.promise; },
      onKnowledge: () => { const g = deferred(); pending.push({ kind: 'knowledge', g }); return g.promise; }
    });
    let retiredCount = 0;
    let unmountedAtRetire = false;
    harness.onRetired = () => {
      retiredCount++;
      if (!harness.mounted) unmountedAtRetire = true;
    };

    harness.aboutToAppear();
    for (let step = 0; step < 18; step++) {
      const op = nextInt(7);
      if (op === 0) {
        harness.query = `q-${step}`;
        void harness.load();
      } else if (op === 1) {
        harness.queryChanged(`deb-${step}`);
      } else if (op === 2) {
        model.connected = !model.connected;
        harness.ownerChanged();
      } else if (op === 3) {
        model._setGen(model.connectionGeneration() + 1);
        harness.ownerChanged();
      } else if (op === 4) {
        model._setTarget(`chat-${step}`);
        harness.ownerChanged();
      } else if (op === 5 && pending.length > 0) {
        const idx = nextInt(pending.length);
        const item = pending.splice(idx, 1)[0];
        if (nextInt(3) === 0) item.g.reject(new Error('net'));
        else item.g.resolve(item.kind === 'call' ? { results: [] } : []);
        await flushMicrotasks();
      } else if (op === 6 && typeof harness.selectKnowledgeKind === 'function') {
        harness.selectKnowledgeKind(nextInt(10) - 1);
      }
    }

    harness.aboutToDisappear();
    harness.ownerChanged();
    while (pending.length > 0) {
      const item = pending.shift();
      if (nextInt(2) === 0) item.g.reject(new Error('cancelled'));
      else item.g.resolve(item.kind === 'call' ? { results: [] } : []);
      await flushMicrotasks();
    }

    assert.equal(unmountedAtRetire, false, `seed ${seed}: onRetired must never fire after unmount`);
    assert.ok(retiredCount <= 1, `seed ${seed}: onRetired must fire at most once (got ${retiredCount})`);
    assert.equal(harness.loading, false, `seed ${seed}: loading must be false after unmount drain`);
    assert.equal(harness.queryTimer, -1, `seed ${seed}: queryTimer must be cleared on unmount`);
  }
});
