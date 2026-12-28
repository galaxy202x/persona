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

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ts') && url.includes('/entry/src/main/ets/')) {
      return {
        format: 'module',
        source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' }),
        shortCircuit: true
      };
    }
    return next(url, context);
  }
});

const pushIntercepts = await import('../entry/src/main/ets/core/PushIntercepts.ts');

function compileSheet() {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/OwnerApprovalSheet.ets', import.meta.url),
    'utf8'
  );
  const body = raw
    .split('export struct OwnerApprovalSheet {')[1]
    .split('  build() {')[0]
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');
  const env = {
    ...pushIntercepts,
    Haptics: { selection() {}, success() {}, error() {} },
    toastCenter: { success() {}, error() {} },
    nativeEnvironment: {},
    tr: (k) => k,
    trError: (k) => k
  };
  const js = stripTypeScriptTypes('class Subject {' + body + '\n}', { mode: 'transform' });
  return new Function(...Object.keys(env), 'return ' + js)(...Object.values(env));
}

const OwnerApprovalSheet = compileSheet();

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

function serverSettings({
  manager = 'mgr-1',
  reply = false,
  persistent = false,
  phrases = ['approved']
} = {}) {
  return {
    manager,
    owner_reply_approval: reply,
    persistent_owner_action_cards: persistent,
    owner_reply_approval_phrases: phrases
  };
}

test('stale loadSettings() started before saveSwitch/savePhrases cannot clobber newly saved config or wedge loading', async () => {
  let getIdx = 0;
  const staleLoadDef = deferred();
  const model = makeModel(async ({ method, body }) => {
    if (method === 'PUT') {
      if ('owner_reply_approval' in body) {
        return serverSettings({ reply: body.owner_reply_approval, phrases: ['approved'] });
      }
      return serverSettings({ reply: true, phrases: body.owner_reply_approval_phrases });
    }
    getIdx++;
    if (getIdx === 1) return serverSettings({ reply: false, phrases: ['approved'] });
    if (getIdx === 2) return staleLoadDef.promise; // slow reload started before saveSwitch
    if (getIdx === 3) return serverSettings({ reply: true, phrases: ['approved'] }); // post-PUT verification GET
    return serverSettings({ reply: true, phrases: ['go ahead'] });
  });

  const sheet = new OwnerApprovalSheet();
  sheet.model = model;
  sheet.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(sheet.config?.owner_reply_approval, false);

  // Start a slow loadSettings() GET (getIdx === 2).
  const staleLoadP = sheet.loadSettings();
  assert.equal(sheet.loading, true);

  // While slow GET is in flight, user toggles owner_reply_approval ON and saves cleanly.
  await sheet.saveSwitch('reply', true);
  assert.equal(sheet.config?.owner_reply_approval, true);
  assert.equal(sheet.saving, false);
  assert.equal(sheet.loading, false, 'loading must not stay wedged after saveSwitch supersedes loadSettings');

  // Now the older pre-save loadSettings() GET resolves with stale reply=false -> must NOT clobber reply=true!
  staleLoadDef.resolve(serverSettings({ reply: false, phrases: ['approved'] }));
  await staleLoadP;
  assert.equal(
    sheet.config?.owner_reply_approval,
    true,
    'stale pre-save loadSettings() must not overwrite confirmed saveSwitch() state'
  );
  assert.equal(sheet.loading, false);
});

test('disconnect or generation bump during saveSwitch() rolls back unconfirmed optimistic toggle instead of keeping phantom state', async () => {
  // Case A: transient disconnect triggers onModelChanged() on the same scope while PUT is in flight.
  const putDefA = deferred();
  const modelA = makeModel(async ({ method }) => {
    if (method === 'PUT') return putDefA.promise;
    return serverSettings({ reply: false });
  });

  const sheetA = new OwnerApprovalSheet();
  sheetA.model = modelA;
  sheetA.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(sheetA.config?.owner_reply_approval, false);

  const savePA = sheetA.saveSwitch('reply', true);
  assert.equal(sheetA.config?.owner_reply_approval, true, 'optimistic toggle applied');
  assert.equal(sheetA.saving, true);

  // WebSocket drops while PUT is in flight -> onModelChanged() fires on same scope while offline.
  modelA.connected = false;
  sheetA.onModelChanged();
  putDefA.reject(new Error('offline'));
  await savePA;

  assert.equal(
    sheetA.config?.owner_reply_approval,
    false,
    'unconfirmed optimistic toggle must roll back when disconnect cancels saveSwitch on same scope'
  );
  assert.equal(sheetA.saving, false);

  // Case B: connectionGeneration() bumps mid-PUT without onModelChanged() firing.
  const putDefB = deferred();
  const modelB = makeModel(async ({ method }) => {
    if (method === 'PUT') return putDefB.promise;
    return serverSettings({ reply: false });
  });

  const sheetB = new OwnerApprovalSheet();
  sheetB.model = modelB;
  sheetB.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();

  const savePB = sheetB.saveSwitch('reply', true);
  modelB.bumpGen();
  putDefB.reject(new Error('network_reset'));
  await savePB;

  assert.equal(
    sheetB.config?.owner_reply_approval,
    false,
    'unconfirmed optimistic toggle must roll back when connectionGeneration bumps mid-PUT'
  );
  assert.equal(sheetB.saving, false);
});

test('offline saves are rejected and switching from unsupported Hub A to offline Hub B resets supported flag', async () => {
  let returnUnsupported = false;
  const model = makeModel(async ({ method }) => {
    if (method === 'PUT') return serverSettings({ reply: true });
    if (returnUnsupported) return { manager: 'mgr-1' }; // missing owner_reply_approval -> unsupported
    return serverSettings({ reply: false });
  });

  const sheet = new OwnerApprovalSheet();
  sheet.model = model;
  sheet.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(sheet.config?.owner_reply_approval, false);

  // Offline toggle & phrase save must not mutate optimistically or dispatch PUT.
  const callsBeforeOffline = model.calls.length;
  model.connected = false;
  await sheet.saveSwitch('reply', true);
  sheet.phraseText = 'ship it';
  await sheet.savePhrases();
  assert.equal(model.calls.length, callsBeforeOffline, 'offline saves must not call repo.call');
  assert.equal(sheet.config?.owner_reply_approval, false, 'offline saveSwitch must not flip optimistic toggle');

  // Load unsupported Hub A -> supported becomes false.
  model.connected = true;
  returnUnsupported = true;
  await sheet.loadSettings();
  assert.equal(sheet.supported, false);

  // Switch to offline Hub B -> supported must reset to true so Hub B shows offline error instead of Hub A's unsupported state.
  model.connected = false;
  model.setScope('hub-b:mgr-1');
  model.bumpGen();
  sheet.onModelChanged();
  assert.equal(sheet.supported, true, 'switching Hub scope must reset supported from previous Hub');
  assert.equal(sheet.loading, false);
});

test('deterministic 50-seed interleaving: loads, switch/phrase saves, disconnects, and Hub switches never wedge flags or leak optimistic toggles', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rand = makeRng(seed);
    const pending = [];
    let draining = false;
    let authoritativeReply = false;
    let authoritativePersistent = false;
    let authoritativePhrases = ['approved'];

    const everServerConfirmed = new Set(['false:false']);
    const snapshot = () => {
      everServerConfirmed.add(`${authoritativeReply}:${authoritativePersistent}`);
      return serverSettings({
        reply: authoritativeReply,
        persistent: authoritativePersistent,
        phrases: authoritativePhrases.slice()
      });
    };

    const model = makeModel(({ method, body, admit }) => {
      if (draining) {
        if (method === 'PUT') {
          if ('owner_reply_approval' in body) authoritativeReply = body.owner_reply_approval;
          if ('persistent_owner_action_cards' in body) authoritativePersistent = body.persistent_owner_action_cards;
          if ('owner_reply_approval_phrases' in body) authoritativePhrases = body.owner_reply_approval_phrases.slice();
        }
        return Promise.resolve(snapshot());
      }
      const d = deferred();
      pending.push({ method, body, admit, d });
      return d.promise;
    });

    const sheet = new OwnerApprovalSheet();
    sheet.model = model;
    sheet.aboutToAppear();

    const ops = [];
    let hubIdx = 0;

    for (let step = 0; step < 30; step++) {
      const r = rand();
      if (r < 0.16) {
        ops.push(sheet.loadSettings());
      } else if (r < 0.32) {
        const field = rand() < 0.5 ? 'reply' : 'persistent';
        const cur = field === 'reply' ? (sheet.config?.owner_reply_approval ?? false) : (sheet.config?.persistent_owner_action_cards ?? false);
        ops.push(sheet.saveSwitch(field, !cur));
      } else if (r < 0.44) {
        sheet.phraseText = `ok-${seed}-${step}`;
        sheet.phrasesDirty = true;
        ops.push(sheet.savePhrases());
      } else if (r < 0.56) {
        model.connected = !model.connected;
        sheet.onModelChanged();
      } else if (r < 0.66) {
        hubIdx++;
        model.setScope(`hub-${hubIdx % 3}:mgr-1`);
        model.bumpGen();
        sheet.onModelChanged();
      } else if (r < 0.72) {
        model.bumpGen();
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const [req] = pending.splice(idx, 1);
        const forceRejectPut = req.method === 'PUT' && seed % 2 === 0;
        if (forceRejectPut || rand() < 0.35 || (req.admit && !req.admit())) {
          req.d.reject(new Error('net_err'));
        } else {
          if (req.method === 'PUT') {
            if ('owner_reply_approval' in req.body) authoritativeReply = req.body.owner_reply_approval;
            if ('persistent_owner_action_cards' in req.body) authoritativePersistent = req.body.persistent_owner_action_cards;
            if ('owner_reply_approval_phrases' in req.body) authoritativePhrases = req.body.owner_reply_approval_phrases.slice();
          }
          req.d.resolve(snapshot());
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

    assert.equal(sheet.loading, false, `seed ${seed}: loading wedged after drain`);
    assert.equal(sheet.saving, false, `seed ${seed}: saving wedged after drain`);
    assert.equal(sheet.pendingSwitchRollback, undefined, `seed ${seed}: rollback handle leaked after drain`);
    if (sheet.config) {
      const pair = `${sheet.config.owner_reply_approval}:${sheet.config.persistent_owner_action_cards}`;
      assert.ok(
        everServerConfirmed.has(pair),
        `seed ${seed}: leaked unconfirmed optimistic toggle pair ${pair} not in ${Array.from(everServerConfirmed).join(',')}`
      );
    }

    // Final recovery check: reconnect, reload, and save a switch cleanly.
    model.connected = true;
    model.bumpGen();
    authoritativeReply = false;
    await sheet.loadSettings();
    assert.equal(sheet.loading, false);
    assert.equal(sheet.config?.owner_reply_approval, false);
    await sheet.saveSwitch('reply', true);
    assert.equal(sheet.saving, false);
    assert.equal(sheet.config?.owner_reply_approval, true);
  }
});
