import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

function deferred() {
  let resolveFn;
  let rejectFn;
  const promise = new Promise((res, rej) => {
    resolveFn = res;
    rejectFn = rej;
  });
  return { promise, resolve: resolveFn, reject: rejectFn };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

function stripMethodBody(source, headerRegex) {
  let out = source;
  while (true) {
    const match = headerRegex.exec(out);
    if (!match) break;
    const start = match.index;
    const openBrace = out.indexOf('{', start + match[0].length - 1);
    if (openBrace < 0) break;
    let depth = 0;
    let i = openBrace;
    for (; i < out.length; i++) {
      const ch = out[i];
      if (ch === '{') depth++;
      else if (ch === '}') {
        depth--;
        if (depth === 0) {
          i++;
          break;
        }
      }
    }
    out = out.slice(0, start) + out.slice(i);
  }
  return out;
}

function transformComponentFile(raw) {
  let s = raw
    .replace(/@ComponentV2\s*/g, '')
    .replace(/@ObservedV2\s*/g, '')
    .replace(/@Trace\s+/g, '')
    .replace(/@Require\s+/g, '')
    .replace(/@Param\s+/g, '')
    .replace(/@Local\s+/g, '')
    .replace(/@Event\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '')
    .replace(/\bexport\s+struct\s+/g, 'export class ')
    .replace(/\bstruct\s+/g, 'export class ');
  s = stripMethodBody(s, /^\s*build\s*\(\s*\)\s*\{/m);
  s = stripMethodBody(s, /^\s*@Builder\s+[A-Za-z0-9_]+\s*\([^)]*\)\s*\{/m);
  return stripTypeScriptTypes(s, { mode: 'transform' });
}

const stubs = new Map([
  ['@kit.ArkTS', 'let seq = 0; export const util = { generateRandomUUID: () => `uuid-${++seq}` };'],
  ['../design/Colors', 'export const Colors = { secondary: "", danger: "", ink: "", surface: "" };'],
  ['../design/Controls', 'export const ButtonStyles = { primary: {}, secondary: {}, quiet: {} }; export const SelectStyles = { inline: {} };'],
  ['../design/PhoneStyle', 'export const PhoneStyle = { surfaceEdgeWidth: () => 1, cardBorder: () => "" };'],
  ['../design/Strings', 'export const tr = (k) => k; export const trError = (k) => k;'],
  ['../design/Tokens', 'export const Tokens = { spaceXs: 4, spaceS: 8, inset: 12, radiusCard: 12, typeSize: () => 14, typeMinScale: () => 1, typeMaxScale: () => 1 };'],
  ['../platform/NativeEnvironment', 'export const nativeEnvironment = { isCompactSlab: false, dark: false };'],
  ['../platform/HubTransport', 'export class HttpFailure extends Error { constructor(status, code = "", rawBody = "", userMessage = "") { super(code || "http"); this.status = status; this.code = code; this.rawBody = rawBody; this.userMessage = userMessage; } }'],
  ['./Disclosure', 'export class Disclosure {}'],
  ['../models/Wire', `export const Wire = {
    rows: (o, k) => (o && Array.isArray(o[k]) ? o[k] : []),
    text: (o, k, d = '') => (o && typeof o[k] === 'string' ? o[k] : d),
    object: (o, k) => (o && typeof o[k] === 'object' && o[k] ? o[k] : {}),
    parse: (s) => { try { return JSON.parse(s); } catch { return {}; } }
  };`]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: 'handoff-lc-stub:' + specifier, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('handoff-lc-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('handoff-lc-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('CompactHandoffPanel.ets')) {
      return { format: 'module', source: transformComponentFile(readFileSync(new URL(url), 'utf8')), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { HandoffActions, HandoffRange, CompactHandoffPanel } = await import('../entry/src/main/ets/components/CompactHandoffPanel.ets');

function makeModel(callImpl) {
  let gen = 1;
  let scope = 'hub-a:mgr-1';
  let target = 'chat-1';
  const model = {
    connected: true,
    profile: { id: 'hub-a', manager: 'mgr-1' },
    selected: { machine: 'mac-1' },
    collaborationRoleCatalog: { roles: [{ id: 'reviewer', label: 'Reviewer' }] },
    collaborationRoleLoading: false,
    loadCollaborationRoles: async () => {},
    chatCollaborationRolesEnabled: () => true,
    connectionGeneration: () => gen,
    scope: () => scope,
    target: () => target,
    owns: (g, s) => g === gen && s === scope,
    repo: () => ({ call: callImpl }),
    bumpGen: () => { gen++; return gen; },
    setScope: (next) => { scope = next; model.profile = { id: next.split(':')[0], manager: next.split(':')[1] || '' }; },
    setTarget: (next) => { target = next; }
  };
  return model;
}

test('HandoffActions.choose(engine) releases engineLoading on disconnect/reconnect instead of wedging permanently', async () => {
  let calls = 0;
  const firstDef = deferred();
  const model = makeModel(async (path) => {
    calls++;
    if (calls === 1) return firstDef.promise;
    assert.ok(path.includes('/launchers?purpose=agent.new'));
    return { launchers: [{ name: 'codex', display_name: 'Codex' }] };
  });

  const actions = new HandoffActions();
  actions.model = model;
  actions.todo = 'todo-1';
  actions.machine = 'mac-1';
  actions.current = () => true;
  actions.aboutToAppear();

  const p1 = actions.choose('engine');
  assert.equal(actions.engineLoading, true);

  // Transient disconnect & reconnect bumps generation while launchers GET is in flight.
  model.connected = false;
  firstDef.resolve({ launchers: [{ name: 'stale', display_name: 'Stale' }] });
  await p1;

  assert.equal(actions.engineLoading, false, 'engineLoading must not remain wedged true after disconnect');
  assert.deepEqual(actions.engines, []);

  // Reconnect and retry choosing engine: must not be locked out by stuck engineLoading!
  model.connected = true;
  model.bumpGen();
  await actions.choose('engine');
  assert.equal(calls, 2, 'subsequent choose(engine) must execute after reconnect');
  assert.equal(actions.engineLoading, false);
  assert.equal(actions.engines.length, 1);
  assert.equal(actions.engines[0].id, 'codex');
});

test('HandoffActions resets on todo/machine switch and fences older submit() finally from clearing newer asking lock', async () => {
  const firstPost = deferred();
  const secondPost = deferred();
  let postCount = 0;
  const model = makeModel(async (_path, method) => {
    if (method === 'POST') {
      postCount++;
      return postCount === 1 ? firstPost.promise : secondPost.promise;
    }
    return { launchers: [{ name: 'codex', display_name: 'Codex' }] };
  });

  const actions = new HandoffActions();
  actions.model = model;
  actions.todo = 'todo-a';
  actions.machine = 'mac-a';
  actions.current = () => true;
  actions.aboutToAppear();

  await actions.choose('role');
  actions.setTarget({ id: 'reviewer', label: '@reviewer' });
  const subA = actions.submit();
  assert.equal(actions.asking, true);

  // Switch component params to todo-b while todo-a's submit is still in flight.
  actions.todo = 'todo-b';
  actions.machine = 'mac-b';
  assert.equal(typeof actions.onScopeChanged, 'function', 'HandoffActions must define scope change monitor');
  actions.onScopeChanged();

  assert.equal(actions.action, undefined, 'old action must reset on todo switch');
  assert.equal(actions.picked, undefined, 'old picked target must reset on todo switch');
  assert.equal(actions.asking, false, 'asking must reset for new todo');

  // Start a submit on todo-b.
  await actions.choose('role');
  actions.setTarget({ id: 'reviewer', label: '@reviewer' });
  const subB = actions.submit();
  assert.equal(actions.asking, true);

  // Now todo-a's older submit settles — its finally MUST NOT clear todo-b's asking=true!
  firstPost.resolve({ handoff: { id: 'h-a', summary: 'stale summary' } });
  await subA;
  assert.equal(actions.asking, true, 'stale submit finally must not clear newer submit asking lock');
  assert.equal(actions.preview, '', 'stale submit must not populate new todo preview');

  // Finish todo-b cleanly.
  secondPost.resolve({ handoff: { id: 'h-b', summary: 'todo-b preview' } });
  await subB;
  assert.equal(actions.asking, false);
  assert.equal(actions.preview, 'todo-b preview');
});

test('HandoffRange and CompactHandoffPanel reset on prop/scope change and fence older load() finally against newer loads', async () => {
  const r1Def = deferred();
  const r2Def = deferred();
  let rangeCalls = 0;
  const rangeModel = makeModel(async () => {
    rangeCalls++;
    return rangeCalls === 1 ? r1Def.promise : r2Def.promise;
  });

  const rangeComp = new HandoffRange();
  rangeComp.model = rangeModel;
  rangeComp.range = { machine: 'm1', session: 's1', history: 'h1', fromSeq: 1, toSeq: 10, omitted: false, truncated: false };
  rangeComp.current = () => true;
  rangeComp.aboutToAppear();

  const lr1 = rangeComp.load();
  assert.equal(rangeComp.loading, true);

  // Switch to a different range while r1 is in flight.
  rangeComp.range = { machine: 'm2', session: 's2', history: 'h2', fromSeq: 5, toSeq: 20, omitted: false, truncated: false };
  assert.equal(typeof rangeComp.onRangeChanged, 'function', 'HandoffRange must define @Monitor onRangeChanged');
  rangeComp.onRangeChanged();
  assert.equal(rangeComp.next, 5);
  assert.equal(rangeComp.loading, false);

  const lr2 = rangeComp.load();
  assert.equal(rangeComp.loading, true);

  // Old load settles -> must NOT clear new load's loading=true!
  r1Def.resolve({ items: [{ seq: 1, role: 'user', text: 'stale' }], next_seq: null });
  await lr1;
  assert.equal(rangeComp.loading, true, 'stale HandoffRange load must not clear newer loading flag');
  assert.deepEqual(rangeComp.rows, []);

  r2Def.resolve({ items: [{ seq: 5, role: 'user', text: 'fresh' }], next_seq: null });
  await lr2;
  assert.equal(rangeComp.loading, false);

  // CompactHandoffPanel: prop change resets and fences older load().
  const p1Def = deferred();
  const p2Def = deferred();
  let panelCalls = 0;
  const panelModel = makeModel(async () => {
    panelCalls++;
    return panelCalls === 1 ? p1Def.promise : p2Def.promise;
  });

  const panel = new CompactHandoffPanel();
  panel.model = panelModel;
  panel.engineSwitch = { todoId: 't1', handoffId: 'hf-1', from: 'claude', to: 'codex', text: '', model: '' };
  panel.current = () => true;
  panel.aboutToAppear();
  assert.equal(panel.loading, true);

  panel.engineSwitch = { todoId: 't2', handoffId: 'hf-2', from: 'claude', to: 'codex', text: '', model: '' };
  assert.equal(typeof panel.onScopeChanged, 'function', 'CompactHandoffPanel must define @Monitor onScopeChanged');
  panel.onScopeChanged();
  assert.equal(panel.loading, true);
  assert.equal(panel.handoff, undefined);

  // Old panel load finishes -> must NOT clear loading=true for hf-2!
  p1Def.resolve({ handoffs: [{ id: 'hf-1', delivery_status: 'accepted', summary: 'old' }] });
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(panel.loading, true, 'stale CompactHandoffPanel load must not clear newer loading flag');
  assert.equal(panel.handoff, undefined);

  p2Def.resolve({ handoffs: [{ id: 'hf-2', delivery_status: 'accepted', summary: 'new' }] });
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(panel.loading, false);
  assert.equal(panel.handoff?.id, 'hf-2');
});

test('deterministic 50-seed interleaving: disconnect/reconnect/todo switches never wedge HandoffActions or CompactHandoffPanel', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rand = makeRng(seed);
    const pending = [];
    let draining = false;

    const model = makeModel((path, method) => {
      if (draining) {
        if (path.includes('/launchers')) return Promise.resolve({ launchers: [{ name: 'codex', display_name: 'Codex' }] });
        if (method === 'POST') return Promise.resolve({ handoff: { id: 'hf-final', delivery_status: 'accepted', summary: 'ok' } });
        return Promise.resolve({ handoffs: [{ id: 'hf-2', delivery_status: 'accepted', summary: 'ok' }] });
      }
      const d = deferred();
      pending.push({ path, method: method || 'GET', d });
      return d.promise;
    });

    const actions = new HandoffActions();
    actions.model = model;
    actions.todo = 'todo-1';
    actions.machine = 'mac-1';
    actions.current = () => true;
    actions.aboutToAppear();

    const panel = new CompactHandoffPanel();
    panel.model = model;
    panel.engineSwitch = { todoId: 'todo-1', handoffId: 'hf-1', from: 'claude', to: 'codex', text: '', model: '' };
    panel.current = () => true;
    panel.aboutToAppear();

    const ops = [];
    let todoIdx = 1;

    for (let step = 0; step < 30; step++) {
      const r = rand();
      if (r < 0.18) {
        ops.push(actions.choose(rand() < 0.6 ? 'engine' : 'role'));
      } else if (r < 0.30) {
        if (actions.action) actions.setTarget({ id: 'codex', label: 'Codex' });
        ops.push(actions.submit());
      } else if (r < 0.44) {
        model.connected = !model.connected;
        if (typeof actions.onScopeChanged === 'function') actions.onScopeChanged();
        if (typeof panel.onScopeChanged === 'function') panel.onScopeChanged();
      } else if (r < 0.56) {
        model.bumpGen();
      } else if (r < 0.68) {
        todoIdx++;
        actions.todo = `todo-${todoIdx}`;
        actions.machine = `mac-${todoIdx % 2}`;
        if (typeof actions.onScopeChanged === 'function') actions.onScopeChanged();
        panel.engineSwitch = { todoId: `todo-${todoIdx}`, handoffId: `hf-${todoIdx}`, from: 'claude', to: 'codex', text: '', model: '' };
        if (typeof panel.onScopeChanged === 'function') panel.onScopeChanged();
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const [req] = pending.splice(idx, 1);
        if (rand() < 0.3) {
          req.d.reject(new Error('net_err'));
        } else if (req.path.includes('/launchers')) {
          req.d.resolve({ launchers: [{ name: 'codex', display_name: 'Codex' }] });
        } else if (req.method === 'POST') {
          req.d.resolve({ handoff: { id: 'hf-post', delivery_status: 'pending', summary: 'preview' } });
        } else {
          req.d.resolve({ handoffs: [{ id: panel.engineSwitch.handoffId, delivery_status: 'accepted', summary: 'loaded' }] });
        }
        await Promise.resolve();
        await Promise.resolve();
      }
    }

    draining = true;
    while (pending.length > 0) {
      pending.shift().d.reject(new Error('drain'));
      await Promise.resolve();
    }
    await Promise.allSettled(ops);
    await Promise.resolve();
    await Promise.resolve();

    assert.equal(actions.engineLoading, false, `seed ${seed}: actions.engineLoading wedged`);
    assert.equal(actions.asking, false, `seed ${seed}: actions.asking wedged`);
    assert.equal(panel.loading, false, `seed ${seed}: panel.loading wedged`);

    // Final recovery on a clean connected state works.
    model.connected = true;
    model.bumpGen();
    await actions.choose('engine');
    assert.equal(actions.engineLoading, false, `seed ${seed}: recovery choose(engine) wedged`);
    assert.equal(actions.engines.length, 1, `seed ${seed}: recovery choose(engine) loaded launchers`);
  }
});
