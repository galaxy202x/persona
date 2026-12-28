import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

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

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if ((url.endsWith('.ts') || url.endsWith('.ets')) && url.includes('/entry/src/main/ets/')) {
      const code = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return {
        format: 'module',
        source: stripTypeScriptTypes(code, { mode: 'transform' }),
        shortCircuit: true
      };
    }
    return next(url, context);
  }
});

const modelProfiles = await import('../entry/src/main/ets/core/ModelProfiles.ts');
const wireMod = await import('../entry/src/main/ets/models/Wire.ets');

function compileModelProfilesSection() {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/ModelProfilesSection.ets', import.meta.url),
    'utf8'
  );
  const helperStart = raw.indexOf('function profilePath(');
  const structStart = raw.indexOf('export struct ModelProfilesSection {');
  const stop = raw.indexOf('  @Builder private detailSheetBuilder()', structStart);
  assert.ok(helperStart > 0 && structStart > helperStart && stop > structStart);

  const helpers = raw.slice(helperStart, raw.indexOf('@ComponentV2', helperStart));
  const body = raw
    .slice(structStart + 'export struct ModelProfilesSection {'.length, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const toastCalls = [];
  const hapticsCalls = [];

  class FakeHttpFailure extends Error {
    constructor(status, code, userMessage = '') {
      super(code || 'failed');
      this.status = status;
      this.code = code;
      this.userMessage = userMessage;
    }
  }

  const env = {
    ...modelProfiles,
    ...wireMod,
    formatCount: (_tr, _one, _many, n) => String(n),
    Haptics: {
      tap() { hapticsCalls.push('tap'); },
      success() { hapticsCalls.push('success'); },
      error() { hapticsCalls.push('error'); }
    },
    toastCenter: {
      success(msg) { toastCalls.push({ kind: 'success', msg }); },
      error(msg) { toastCalls.push({ kind: 'error', msg }); }
    },
    HttpFailure: FakeHttpFailure,
    nativeEnvironment: { isCompactSlab: false },
    tr: (k) => k,
    trError: (k) => k
  };

  const js = stripTypeScriptTypes(helpers + '\nclass Subject {' + body + '\n}', { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), js + '\nreturn Subject;')(...Object.values(env));
  return { Cls, raw, toastCalls, hapticsCalls, FakeHttpFailure };
}

const { Cls: ModelProfilesSection, raw: sectionSource, toastCalls, hapticsCalls, FakeHttpFailure } = compileModelProfilesSection();

function catalogPayload({ active = 'p1', revision = 1, names = ['p1', 'p2'] } = {}) {
  return {
    active,
    revision,
    profiles: names.map((id) => ({
      id,
      name: id.toUpperCase(),
      description: '',
      active: id === active,
      changes: []
    }))
  };
}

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
      call: (path, method = 'GET', body, idemp, admit) => {
        calls.push({ path, method, body, idemp, admit });
        return callImpl
          ? callImpl({ path, method, body, admit })
          : Promise.resolve(catalogPayload());
      }
    }),
    bumpGen: () => { gen++; return gen; },
    setScope: (next) => {
      scope = next;
      const [id, manager] = next.split(':');
      model.profile = { id, manager: manager || '' };
    }
  };
  return model;
}

test('stale pre-mutation loadCatalog() cannot overwrite newly applied/saved catalog', async () => {
  let getIdx = 0;
  const staleGet = deferred();
  const model = makeModel(({ path, method }) => {
    if (method === 'GET' && path === '/api/v1/model-profiles') {
      getIdx++;
      if (getIdx === 1) return Promise.resolve(catalogPayload({ active: 'p1', revision: 1 }));
      return staleGet.promise;
    }
    if (method === 'POST' && path.endsWith('/apply')) {
      return Promise.resolve(catalogPayload({ active: 'p2', revision: 2 }));
    }
    return Promise.resolve(catalogPayload({ active: 'p2', revision: 2 }));
  });

  const sec = new ModelProfilesSection();
  sec.model = model;
  sec.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(sec.catalog?.active, 'p1');

  // Start slow GET reload, then apply p2 before the slow GET returns.
  const staleLoadP = sec.loadCatalog();
  const applied = await sec.applyProfile('p2');
  assert.equal(applied, true);
  assert.equal(sec.catalog?.active, 'p2');
  assert.equal(sec.loading, false);

  // Stale GET resolves with old active='p1' -> must NOT overwrite active='p2'!
  staleGet.resolve(catalogPayload({ active: 'p1', revision: 1 }));
  await staleLoadP;
  assert.equal(sec.catalog?.active, 'p2', 'stale pre-mutation loadCatalog() must not clobber confirmed applyProfile() catalog');
});

test('switching from a loading/mutating Hub A to an offline Hub B releases loading and busyAction without cross-Hub clobbering', async () => {
  const getGateA = deferred();
  const applyGateA = deferred();
  const applyGateB = deferred();
  let applyCount = 0;

  const model = makeModel(({ path, method }) => {
    if (method === 'GET') {
      if (model.profile.id === 'hub-a') return getGateA.promise;
      return Promise.resolve(catalogPayload({ active: 'p1', revision: 1 }));
    }
    if (method === 'POST' && path.endsWith('/apply')) {
      applyCount++;
      return applyCount === 1 ? applyGateA.promise : applyGateB.promise;
    }
    return Promise.resolve(catalogPayload());
  });

  const sec = new ModelProfilesSection();
  sec.model = model;
  sec.aboutToAppear();
  assert.equal(sec.loading, true);

  // Switch to offline Hub B while Hub A's loadCatalog is in flight.
  model.connected = false;
  model.setScope('hub-b:mgr-1');
  model.bumpGen();
  sec.ownerOrRevisionChanged();
  assert.equal(sec.loading, false, 'switching to offline Hub B must clear loading immediately');

  // Hub B reconnects and starts an apply while Hub A's old apply settles.
  model.connected = true;
  model.setScope('hub-a:mgr-1');
  model.bumpGen();
  sec.ownerOrRevisionChanged();
  const applyA = sec.applyProfile('p1');
  assert.equal(sec.busyAction, 'apply');

  model.setScope('hub-b:mgr-1');
  model.bumpGen();
  sec.ownerOrRevisionChanged();
  assert.equal(sec.busyAction, '', 'switching Hub must release previous Hub busyAction');

  const applyB = sec.applyProfile('p2');
  assert.equal(sec.busyAction, 'apply');

  // Hub A's stale apply rejects -> must NOT clear Hub B's in-flight busyAction!
  applyGateA.reject(new FakeHttpFailure(500, 'err'));
  await applyA;
  assert.equal(sec.busyAction, 'apply', 'stale Hub A finally must not clear Hub B active busyAction');

  applyGateB.resolve(catalogPayload({ active: 'p2', revision: 2 }));
  await applyB;
  assert.equal(sec.busyAction, '');
  getGateA.resolve(catalogPayload());
});

test('unmounting while applyProfile or captureActiveAndApply is in flight suppresses callbacks, toasts, and chained step 2', async () => {
  toastCalls.length = 0;
  hapticsCalls.length = 0;

  assert.match(
    sectionSource,
    /aboutToDisappear\s*\(\s*\)/,
    'ModelProfilesSection must implement aboutToDisappear()'
  );

  const putGate = deferred();
  let applyCalls = 0;
  let changedCalls = 0;
  const model = makeModel(({ path, method }) => {
    if (method === 'GET') return Promise.resolve(catalogPayload({ active: 'p1', revision: 1 }));
    if (method === 'PUT') return putGate.promise;
    if (method === 'POST' && path.endsWith('/apply')) {
      applyCalls++;
      return Promise.resolve(catalogPayload({ active: 'p2', revision: 3 }));
    }
    return Promise.resolve(catalogPayload());
  });

  const sec = new ModelProfilesSection();
  sec.model = model;
  sec.onCatalogChanged = () => { changedCalls++; };
  sec.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();

  const p1 = sec.catalog.profiles[0];
  const p2 = sec.catalog.profiles[1];
  const chainP = sec.captureActiveAndApply(p1, p2);

  // Unmount during step 1 (PUT capture) -> must NOT call onCatalogChanged or launch step 2 (POST /apply).
  if (typeof sec.aboutToDisappear === 'function') sec.aboutToDisappear();
  putGate.resolve(catalogPayload({ active: 'p1', revision: 2 }));
  await chainP;

  assert.equal(applyCalls, 0, 'unmounted captureActiveAndApply must not run step 2 applyProfile');
  assert.equal(changedCalls, 0, 'unmounted saveProfile must not fire onCatalogChanged');
  assert.equal(toastCalls.length, 0);
  assert.equal(hapticsCalls.length, 0);
});

test('deterministic 50-seed interleaving: loads, apply/save/rollback/deactivate/delete/captureAndApply, disconnects, Hub switches, and unmounts never wedge flags or fire post-unmount callbacks', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rand = makeRng(seed);
    const pending = [];
    let draining = false;
    let mountedNow = false;
    let postUnmountChanged = 0;
    let rev = 1;

    const model = makeModel(({ path, method, admit }) => {
      const makeResp = () => {
        if (method !== 'GET') rev++;
        const act = path.includes('deactivate') ? '' : path.includes('/p2') ? 'p2' : 'p1';
        return catalogPayload({ active: act, revision: rev });
      };
      if (draining) return Promise.resolve(makeResp());
      const d = deferred();
      pending.push({ path, method, admit, makeResp, d });
      return d.promise;
    });
    model.setScope('hub-0:mgr-1');

    const sec = new ModelProfilesSection();
    sec.model = model;
    sec.onCatalogChanged = () => { if (!mountedNow) postUnmountChanged++; };

    mountedNow = true;
    sec.aboutToAppear();
    const ops = [];
    let hubIdx = 0;

    for (let step = 0; step < 30; step++) {
      const r = rand();
      if (r < 0.14) {
        ops.push(sec.loadCatalog());
      } else if (r < 0.26) {
        ops.push(sec.applyProfile(rand() < 0.5 ? 'p1' : 'p2'));
      } else if (r < 0.36) {
        ops.push(sec.rollbackProfile());
      } else if (r < 0.44) {
        ops.push(sec.deactivateProfile());
      } else if (r < 0.54) {
        ops.push(sec.deleteProfile('p2'));
      } else if (r < 0.62) {
        const p1 = { id: 'p1', name: 'P1', description: '', active: true, changes: [] };
        const p2 = { id: 'p2', name: 'P2', description: '', active: false, changes: [] };
        ops.push(sec.captureActiveAndApply(p1, p2));
      } else if (r < 0.70) {
        model.connected = !model.connected;
        model.bumpGen();
        sec.ownerOrRevisionChanged();
      } else if (r < 0.78) {
        hubIdx++;
        model.setScope(`hub-${hubIdx % 3}:mgr-1`);
        model.bumpGen();
        sec.ownerOrRevisionChanged();
      } else if (r < 0.84) {
        if (mountedNow) {
          mountedNow = false;
          if (typeof sec.aboutToDisappear === 'function') sec.aboutToDisappear();
        } else {
          mountedNow = true;
          sec.aboutToAppear();
        }
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const [req] = pending.splice(idx, 1);
        if (rand() < 0.35 || (req.admit && !req.admit())) {
          req.d.reject(new FakeHttpFailure(rand() < 0.4 ? 409 : 500, 'err'));
        } else {
          req.d.resolve(req.makeResp());
        }
        await Promise.resolve();
        await Promise.resolve();
      }
    }

    draining = true;
    while (pending.length > 0) {
      pending.shift().d.reject(new FakeHttpFailure(500, 'drain'));
      await Promise.resolve();
      await Promise.resolve();
    }
    await Promise.allSettled(ops);

    assert.equal(postUnmountChanged, 0, `seed ${seed}: onCatalogChanged must never fire after unmount`);
    assert.equal(sec.loading, false, `seed ${seed}: loading wedged after drain`);
    assert.equal(sec.busyAction, '', `seed ${seed}: busyAction wedged after drain`);
  }
});
