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
  return stripTypeScriptTypes(s, { mode: 'transform' });
}

const stubs = new Map([
  ['../design/Colors', 'export const Colors = { ink: "", secondary: "", divider: "", subtle: "", danger: "", surface: "" };'],
  ['../design/Controls', 'export const SelectStyles = { inline: {} };'],
  ['../design/NormalizedPrimitives', 'export class PersonaStatusPill {}'],
  ['../design/PhoneStyle', 'export const PhoneStyle = { cardRadius: 12, surfaceEdgeWidth: () => 1, cardBorder: () => "" };'],
  ['../core/LocalePluralize', 'export const formatCount = (_tr, _one, other, n) => `${other}:${n}`;'],
  ['../design/Strings', 'export const tr = (k) => k; export const trError = (k) => k;'],
  ['../design/Tokens', 'export const Tokens = { spaceS: 8, spaceXs: 4, spaceXxs: 2, radiusControl: 8, typeSize: () => 14, typeMinScale: () => 1, typeMaxScale: () => 1 };'],
  ['../models/ClientModel', 'export class ClientModel {}'],
  ['../models/ToastCenter', 'export const toastCenter = { success() {}, error() {}, info() {} };'],
  ['../platform/Haptics', 'export const Haptics = { success() {}, error() {}, tap() {} };'],
  ['../platform/HubTransport', 'export class HttpFailure extends Error { constructor(status, code = "") { super(code || "http"); this.status = status; this.code = code; } }'],
  ['../platform/NativeEnvironment', 'export class NativeEnvironment {}; export const nativeEnvironment = { dark: false };'],
  ['./Disclosure', 'export class Disclosure {}']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: 'collab-lc-stub:' + specifier, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('collab-lc-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('collab-lc-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('CollabGroupsStatusCard.ets')) {
      return { format: 'module', source: transformComponentFile(readFileSync(new URL(url), 'utf8')), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { CollabGroupsStatusCard } = await import('../entry/src/main/ets/components/CollabGroupsStatusCard.ets');
const {
  COLLAB_GROUPS_PATH,
  COLLAB_LARK_SETTING_PATH,
  COLLAB_SETTING_PATH
} = await import('../entry/src/main/ets/core/LabsSettings.ts');

function makeModel(callImpl) {
  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const calls = [];
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-a', manager: 'mgr-1' },
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    calls,
    repo: () => ({
      call: (path, method = 'GET', body, idempotencyKey, admit) => {
        calls.push({ path, method, body, idempotencyKey, admit });
        return callImpl({ path, method, body, idempotencyKey, admit });
      }
    }),
    bumpGen: () => { gen++; return gen; },
    setScope: (next) => { scope = next; model.profile = { id: next.split(':')[0], manager: next.split(':')[1] || '' }; }
  };
  return model;
}

function settingResp(enabled = true, writable = true) {
  return { enabled, writable };
}

function larkResp(enabled = true) {
  return { enabled, topics: 2, template_group_id: 'grp-1', requests: [], bindings: [] };
}

function groupsResp() {
  return { groups: [{ id: 'grp-1', name: 'Ops', topic: 'ops', updated_at: '2026-12-28T00:00:00Z', default_policy: { mode: 'roundtable' } }] };
}

test('onModelChanged during in-flight setCollabEnabled or updateLarkSetting does not permanently wedge saving=true', async () => {
  const putDef = deferred();
  const model = makeModel(async ({ path, method }) => {
    if (method === 'PUT') return putDef.promise;
    if (path === COLLAB_SETTING_PATH) return settingResp(true, true);
    if (path === COLLAB_LARK_SETTING_PATH) return larkResp(true);
    if (path === COLLAB_GROUPS_PATH) return groupsResp();
    return {};
  });

  const card = new CollabGroupsStatusCard();
  card.model = model;
  card.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(card.setting?.enabled, true);

  // User toggles collaboration off -> saving becomes true.
  const putP = card.setCollabEnabled(false);
  assert.equal(card.saving, true);

  // Reconnect / Hub switch fires onModelChanged while PUT is still in flight.
  model.bumpGen();
  card.onModelChanged();

  // Wait for new loadAll to settle and resolve the superseded PUT.
  putDef.resolve(settingResp(false, true));
  await putP;
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(card.saving, false, 'saving must not stay permanently wedged true after onModelChanged during PUT');
  assert.equal(card.loading, false, 'loading must settle cleanly');
});

test('concurrent updateLarkSetting during loadAll and offline onModelChanged do not permanently wedge loading=true', async () => {
  const loadDef = deferred();
  let loadCalls = 0;
  const model = makeModel(async ({ path, method }) => {
    if (method === 'PUT') return larkResp(false);
    if (path === COLLAB_SETTING_PATH) {
      loadCalls++;
      if (loadCalls === 2) return loadDef.promise;
      return settingResp(true, true);
    }
    if (path === COLLAB_LARK_SETTING_PATH) return larkResp(true);
    if (path === COLLAB_GROUPS_PATH) return groupsResp();
    return {};
  });

  const card = new CollabGroupsStatusCard();
  card.model = model;
  card.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(card.loading, false);

  // Start a reload (loadCalls === 2 stays pending).
  const reloadP = card.loadAll();
  assert.equal(card.loading, true);

  // User triggers updateLarkSetting while loadAll is still in flight -> must not wedge loading=true!
  await card.updateLarkSetting({ action: 'disable' });
  loadDef.resolve(settingResp(true, true));
  await reloadP;
  assert.equal(card.loading, false, 'loading must not wedge true when a mutation supersedes loadAll');
  assert.equal(card.saving, false);

  // Also verify: disconnecting while loadAll is pending clears loading on onModelChanged.
  const offlineLoadDef = deferred();
  const card2 = new CollabGroupsStatusCard();
  const model2 = makeModel(async () => offlineLoadDef.promise);
  card2.model = model2;
  card2.aboutToAppear();
  assert.equal(card2.loading, true);
  model2.connected = false;
  card2.onModelChanged();
  assert.equal(card2.loading, false, 'disconnecting during loadAll must clear loading immediately');
  offlineLoadDef.resolve(settingResp(true, true));
  await Promise.resolve();
  assert.equal(card2.loading, false);
});

test('mutations pass an admit predicate to repo.call and reject offline writes', async () => {
  const putDef = deferred();
  let holdPut = false;
  const model = makeModel(async ({ path, method }) => {
    if (method === 'PUT') return holdPut ? putDef.promise : settingResp(false, true);
    if (path === COLLAB_SETTING_PATH) return settingResp(true, true);
    if (path === COLLAB_LARK_SETTING_PATH) return larkResp(true);
    if (path === COLLAB_GROUPS_PATH) return groupsResp();
    return {};
  });

  const card = new CollabGroupsStatusCard();
  card.model = model;
  card.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();

  // Offline write must be refused without calling repo.call.
  const callsBeforeOffline = model.calls.length;
  model.connected = false;
  await card.setCollabEnabled(false);
  await card.updateLarkSetting({ action: 'disable' });
  assert.equal(model.calls.length, callsBeforeOffline, 'offline mutations must not dispatch PUT');

  // Online mutation passes an admit predicate that turns false on Hub switch.
  model.connected = true;
  holdPut = true;
  const p = card.setCollabEnabled(false);
  const putCall = model.calls.find((c) => c.method === 'PUT');
  assert.ok(putCall, 'online setCollabEnabled must dispatch PUT');
  assert.equal(typeof putCall.admit, 'function', 'PUT call must include an admit predicate');
  assert.equal(putCall.admit(), true);

  model.setScope('hub-b:mgr-1');
  model.bumpGen();
  assert.equal(putCall.admit(), false, 'admit predicate must return false after Hub switch');

  putDef.resolve(settingResp(false, true));
  await p;
  assert.equal(card.saving, false);
});

test('deterministic 50-seed interleaving: loads, mutations, disconnects, and Hub switches never wedge loading or saving', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rand = makeRng(seed);
    const pending = [];
    let draining = false;

    const model = makeModel(({ path, method }) => {
      if (draining) {
        if (path === COLLAB_SETTING_PATH) return Promise.resolve(settingResp(true, true));
        if (path === COLLAB_LARK_SETTING_PATH) return Promise.resolve(larkResp(true));
        if (path === COLLAB_GROUPS_PATH) return Promise.resolve(groupsResp());
        return Promise.resolve({});
      }
      const d = deferred();
      pending.push({ path, method, d });
      return d.promise;
    });

    const card = new CollabGroupsStatusCard();
    card.model = model;
    card.aboutToAppear();

    const ops = [];
    let hubIdx = 0;

    for (let step = 0; step < 30; step++) {
      const r = rand();
      if (r < 0.16) {
        ops.push(card.loadAll());
      } else if (r < 0.30) {
        ops.push(card.setCollabEnabled(!(card.setting?.enabled ?? false)));
      } else if (r < 0.44) {
        ops.push(card.updateLarkSetting({ action: 'disable' }));
      } else if (r < 0.56) {
        model.connected = !model.connected;
        card.onModelChanged();
      } else if (r < 0.68) {
        hubIdx++;
        model.setScope(`hub-${hubIdx % 3}:mgr-1`);
        model.bumpGen();
        card.onModelChanged();
      } else if (r < 0.74) {
        model.bumpGen();
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const [req] = pending.splice(idx, 1);
        if (rand() < 0.3) {
          req.d.reject(new Error('net_err'));
        } else if (req.path === COLLAB_SETTING_PATH) {
          req.d.resolve(settingResp(rand() < 0.7, true));
        } else if (req.path === COLLAB_LARK_SETTING_PATH) {
          req.d.resolve(larkResp(rand() < 0.5));
        } else {
          req.d.resolve(groupsResp());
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

    assert.equal(card.loading, false, `seed ${seed}: loading wedged after drain`);
    assert.equal(card.saving, false, `seed ${seed}: saving wedged after drain`);

    // Final recovery check: reconnect and perform a load + toggle cleanly.
    model.connected = true;
    model.bumpGen();
    await card.loadAll();
    assert.equal(card.loading, false, `seed ${seed}: recovery loadAll wedged`);
    assert.equal(card.setting?.enabled, true, `seed ${seed}: recovery loadAll did not load setting`);
    await card.setCollabEnabled(false);
    assert.equal(card.saving, false, `seed ${seed}: recovery setCollabEnabled wedged`);
  }
});
