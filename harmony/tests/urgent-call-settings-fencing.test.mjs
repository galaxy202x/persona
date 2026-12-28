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
  resolve(spec, ctx, next) {
    if (ctx.parentURL?.includes('/entry/src/main/ets/') && spec.startsWith('.')) {
      return resolveArkTSImport(spec, ctx.parentURL);
    }
    return next(spec, ctx);
  },
  load(url, ctx, next) {
    if ((url.endsWith('.ets') || url.endsWith('.ts')) && url.includes('/entry/src/main/ets/')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\b|@Trace\b/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, ctx);
  }
});

const urgentCore = await import('../entry/src/main/ets/core/UrgentCallSettings.ts');
const { Wire } = await import('../entry/src/main/ets/models/Wire.ets');

class FakeHttpFailure extends Error {
  constructor(status, code = 'failed', userMessage = '') {
    super(code);
    this.status = status;
    this.code = code;
    this.userMessage = userMessage;
  }
}

function compilePage() {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/UrgentCallSettingsPage.ets', import.meta.url),
    'utf8'
  );
  const start = raw.indexOf('export struct UrgentCallSettingsPage {') + 'export struct UrgentCallSettingsPage {'.length;
  const stop = raw.indexOf('  @Builder\n  private ruleEditorSheet()', start);
  assert.ok(start > 0 && stop > start);
  const body = raw
    .slice(start, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const toasts = [];
  const env = {
    ...urgentCore,
    URGENT_CALL_PATH: '/api/v1/assistant/urgent-call',
    URGENT_CALL_TEST_PATH: '/api/v1/assistant/urgent-call/test',
    RETRY_PRESETS: [1, 3, 5, 10, 15, 30],
    Wire,
    HttpFailure: FakeHttpFailure,
    Haptics: { tap() {}, selection() {}, success() {}, error() {} },
    toastCenter: {
      success: (m) => toasts.push(['success', m]),
      error: (m) => toasts.push(['error', m]),
      info: (m) => toasts.push(['info', m])
    },
    urgentCallCenter: { ringIncoming: async () => {} },
    nativeEnvironment: { isCompactSlab: false },
    formatCount: (_tr, _one, other, n) => `${other}:${n}`,
    formatCountWith: (_tr, k) => k,
    tr: (k) => k,
    trError: (k) => k
  };
  const js = stripTypeScriptTypes('class Subject {' + body + '\n}', { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), 'return ' + js)(...Object.values(env));
  return { Cls, raw, toasts };
}

const { Cls: UrgentCallSettingsPage, raw: pageSrc } = compilePage();

function makeAnswer(enabled = true, dailyCap = 3, ruleText = 'Prod outage') {
  return {
    settings: {
      enabled,
      rules: [{ id: 'r-1', text: ruleText, enabled: true }],
      daily_cap: dailyCap,
      quiet: { start: '23:00', end: '07:00' },
      retry_minutes: 5,
      ring_computers: true
    },
    today: 1,
    can_write: true,
    oncall_candidates: [{ app_id: 'cli_oncall', name: 'Oncall Bot' }]
  };
}

function createModel(callImpl) {
  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-a', manager: 'mgr-1' },
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    repo: () => ({ call: callImpl }),
    reconnect() { gen++; },
    switchHub(nextHub, nextMgr = 'mgr-1') {
      gen++;
      scope = `${nextHub}:${nextMgr}`;
      model.profile = { id: nextHub, manager: nextMgr };
    }
  };
  return model;
}

function makePage(model) {
  const p = new UrgentCallSettingsPage();
  p.model = model;
  p.active = true;
  p.getUIContext = () => ({ showTimePickerDialog() {} });
  return p;
}

test('onOwnerChanged() monitors model and clears Hub A settings, candidates, and rule editor on Hub switch', async () => {
  assert.match(pageSrc, /@Monitor\([^)]*'model'[^)]*'model\.profile'[^)]*'model\.connected'[^)]*\)/);
  const calls = [];
  const model = createModel((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method, body, admit, deferred: d });
    return d.promise;
  });

  const page = makePage(model);
  page.aboutToAppear();
  calls[0].deferred.resolve(makeAnswer(true, 3, 'Hub A rule'));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(page.settings.rules[0].text, 'Hub A rule');
  assert.equal(page.today, 1);
  assert.equal(page.oncallCandidates.length, 1);
  page.openAddRule();
  assert.equal(page.ruleEditorOpen, true);

  // Switch to Hub B while offline -> all Hub A settings, candidates, today count, and rule editor must clear!
  model.connected = false;
  model.switchHub('hub-b', 'mgr-2');
  page.onOwnerChanged();
  assert.equal(page.settings, undefined, 'Hub switch must clear previous Hub settings');
  assert.equal(page.today, undefined, 'Hub switch must clear previous Hub today count');
  assert.deepEqual(page.oncallCandidates, [], 'Hub switch must clear previous Hub oncall candidates');
  assert.equal(page.ruleEditorOpen, false, 'Hub switch must close rule editor');
  page.aboutToDisappear();
});

test('saveSettings() serializes concurrent PUTs, bumps loadSequence against stale GETs, and fences admit by sequence', async () => {
  const calls = [];
  const model = createModel((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method, body, admit, deferred: d });
    return d.promise;
  });

  const page = makePage(model);
  page.aboutToAppear();
  calls[0].deferred.resolve(makeAnswer(true, 3, 'Initial rule'));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  // Overlapping loadSettings() GET started before saveSettings() PUT.
  const staleLoad = page.loadSettings();
  const staleGet = calls[1];

  // Rapid double saveSettings() -> second must be rejected while first PUT is saving!
  const next1 = page.withUpdatedFlag(page.settings, 'daily_cap', 5);
  const next2 = page.withUpdatedFlag(next1, 'daily_cap', 7);
  const pSave1 = page.saveSettings(next1);
  const pSave2 = page.saveSettings(next2);
  await new Promise((r) => setImmediate(r));

  const putCalls = calls.filter((c) => c.method === 'PUT');
  assert.equal(putCalls.length, 1, 'concurrent saveSettings() must not fire overlapping full-document PUTs');
  assert.equal(staleGet.admit(), false, 'saveSettings() must bump loadSequence and invalidate stale GET admit');

  // PUT 1 succeeds with daily_cap = 5.
  putCalls[0].deferred.resolve(makeAnswer(true, 5, 'Initial rule'));
  await Promise.all([pSave1, pSave2]);
  assert.equal(page.settings.daily_cap, 5);
  assert.equal(page.saving, false);

  // Stale GET resolves late with daily_cap = 3 -> must NOT revert daily_cap!
  staleGet.deferred.resolve(makeAnswer(true, 3, 'Initial rule'));
  await staleLoad;
  assert.equal(page.settings.daily_cap, 5, 'stale loadSettings() must not overwrite freshly saved settings');
  page.aboutToDisappear();
});

test('sendTestCall() uses testSequence so a stale Hub A test call cannot clear Hub B testing lock', async () => {
  const calls = [];
  const model = createModel((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method, admit, deferred: d });
    return d.promise;
  });

  const page = makePage(model);
  page.aboutToAppear();
  calls[0].deferred.resolve(makeAnswer(true, 3, 'Hub A'));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  const pTestA = page.sendTestCall();
  const testCallA = calls[1];
  assert.equal(page.testing, true);
  assert.equal(testCallA.admit(), true);

  // Switch to Hub B and start a new test call on Hub B.
  model.switchHub('hub-b', 'mgr-2');
  page.onOwnerChanged();
  assert.equal(page.testing, false, 'Hub switch must reset testing=false');
  assert.equal(testCallA.admit(), false, 'Hub A test call admit must fail after Hub switch');

  // Complete Hub B initial load and start Hub B test call.
  const hubBGet = calls[2];
  hubBGet.deferred.resolve(makeAnswer(true, 2, 'Hub B'));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  const pTestB = page.sendTestCall();
  const testCallB = calls[3];
  assert.equal(page.testing, true);

  // Stale Hub A test call settles -> must NOT clear Hub B's testing=true lock!
  testCallA.deferred.reject(new Error('closed'));
  await pTestA;
  assert.equal(page.testing, true, 'stale Hub A sendTestCall finally must not clear Hub B testing flag');

  testCallB.deferred.resolve({ devices: 1 });
  await pTestB;
  assert.equal(page.testing, false);
  page.aboutToDisappear();
});

test('seeded interleaving: 50 seeds of load, save, test call, reconnects, and Hub switches never deadlock flags or leak cross-Hub settings', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const model = createModel((path, method, body, op, admit) => {
      const d = deferred();
      pending.push({ path, method, body, admit, hub: model.profile.id, deferred: d });
      return d.promise;
    });

    const page = makePage(model);
    page.aboutToAppear();
    const ops = [];

    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.22) {
        ops.push(page.loadSettings());
      } else if (r < 0.42 && page.settings) {
        const nextCap = (page.settings.daily_cap % 5) + 1;
        ops.push(page.saveSettings(page.withUpdatedFlag(page.settings, 'daily_cap', nextCap)));
      } else if (r < 0.54) {
        ops.push(page.sendTestCall());
      } else if (r < 0.64) {
        model.reconnect();
      } else if (r < 0.74) {
        model.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b', 'mgr-1');
        page.onOwnerChanged();
      } else if (r < 0.80) {
        model.connected = !model.connected;
        page.onOwnerChanged();
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (rng() < 0.7) {
          if (item.method === 'POST') {
            item.deferred.resolve({ devices: 1 });
          } else {
            item.deferred.resolve(makeAnswer(true, item.body?.daily_cap || 3, `${item.hub}-rule`));
          }
        } else {
          item.deferred.reject(new FakeHttpFailure(500, 'err'));
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    while (pending.length > 0) {
      pending.shift().deferred.reject(new FakeHttpFailure(503, 'drain'));
    }
    await Promise.all(ops);

    assert.equal(page.loading, false, `seed=${seed}: loading leaked true`);
    assert.equal(page.saving, false, `seed=${seed}: saving leaked true`);
    assert.equal(page.testing, false, `seed=${seed}: testing leaked true`);
    if (page.settings) {
      assert.ok(
        page.settings.rules[0].text.startsWith(model.profile.id),
        `seed=${seed}: cross-Hub urgent settings leaked (${page.settings.rules[0].text} under ${model.profile.id})`
      );
    }
    page.aboutToDisappear();
  }
});
