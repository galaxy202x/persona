import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import * as PostPairingNetwork from '../entry/src/main/ets/core/PostPairingNetwork.ts';
import { HubAccess } from '../entry/src/main/ets/core/HubAccess.ts';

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

const sheetPath = new URL('../entry/src/main/ets/components/PostPairingNetworkSheet.ets', import.meta.url);

function createHarness(handlers = {}) {
  const source = readFileSync(sheetPath, 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct PostPairingNetworkSheet {');
  const bodyStart = source.indexOf('  private countdownTimer:', structStart);
  const firstBuilder = source.indexOf('  @Builder tabBar()', structStart);
  assert.ok(structStart > 0 && bodyStart > structStart && firstBuilder > bodyStart);

  const methodsSrc = source
    .slice(bodyStart, firstBuilder)
    .replace(/@Monitor\([^\n]*\)\s*/g, '');

  const dialogs = [];
  const toasts = [];
  const Wire = {
    bool: (obj, key, fb = false) => (typeof obj?.[key] === 'boolean' ? obj[key] : fb),
    text: (obj, key, fb = '') => (typeof obj?.[key] === 'string' ? obj[key] : fb),
    number: (obj, key, fb = 0) => (typeof obj?.[key] === 'number' ? obj[key] : fb)
  };
  const Haptics = { tap() {}, selection() {}, tick() {}, success() {}, error() {} };
  const toastCenter = { success: (m) => toasts.push(m), error: (m) => toasts.push(m) };
  const Colors = { danger: 'danger' };
  const tr = (k) => k;
  const trError = (k) => k;
  const hubCredentialOrigin = (raw) => new URL(raw).origin;
  const pasteboard = {
    MIMETYPE_TEXT_PLAIN: 'text/plain',
    createData: (_m, t) => t,
    getSystemPasteboard: () => ({ setDataSync() {} })
  };

  const wrapped = `class Harness {
  model;
  initialTab = 'addresses';
  activeTab = 'addresses';
  draftAddress = '';
  savingAddresses = false;
  reachabilityMap = {};
  cfConfigured = false;
  cfOrigin = '';
  cfClientId = '';
  cfClientSecret = '';
  cfSaving = false;
  cfError = '';
  qrTarget = 'app';
  pairCode = undefined;
  qrLoading = false;
  qrError = '';
  nowMs = 1000;
  constructor(model) { this.model = model; }
  getUIContext() { return { showAlertDialog(opts) { dialogs.push(opts); } }; }
${methodsSrc}
}`;

  const apiNames = Object.keys(PostPairingNetwork);
  const apiValues = apiNames.map((k) => PostPairingNetwork[k]);
  const Harness = new Function(
    'dialogs', 'Wire', 'Haptics', 'toastCenter', 'Colors', 'tr', 'trError', 'hubCredentialOrigin', 'pasteboard', 'HubAccess',
    ...apiNames,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(dialogs, Wire, Haptics, toastCenter, Colors, tr, trError, hubCredentialOrigin, pasteboard, HubAccess, ...apiValues);

  function makeModel(id, baseUrl) {
    let gen = 1;
    let scope = `scope:${id}`;
    const model = {
      profile: { id, baseUrl, addresses: ['https://lan.example.test'], viaAddresses: [] },
      connected: true,
      demo: false,
      connectionGeneration: () => gen,
      scope: () => scope,
      owns: (g, s) => g === gen && s === scope,
      activeRouteUrl: () => baseUrl,
      readHubAccessSummary: (hubId) => handlers.readSummary ? handlers.readSummary(hubId) : Promise.resolve({ configured: false, origin: new URL(baseUrl).origin }),
      testHubAddress: (url) => handlers.testAddress ? handlers.testAddress(url, model) : Promise.resolve({ reachable: true, latency_ms: 10 }),
      updateHubAddresses: (hubId, next) => handlers.updateAddresses ? handlers.updateAddresses(hubId, next) : Promise.resolve(true),
      updateHubAccess: (hubId, accessObj) => handlers.updateAccess ? handlers.updateAccess(hubId, accessObj) : Promise.resolve(),
      repo: () => ({
        call: (path, method, body, op, admit) => handlers.call ? handlers.call({ model, path, method, body, op, admit }) : Promise.resolve({})
      }),
      reconnect() { gen++; }
    };
    return model;
  }

  const hubA = makeModel('hub-a', 'https://hub-a.example.test');
  const hubB = makeModel('hub-b', 'https://hub-b.example.test');
  const sheet = new Harness(hubA);
  return { sheet, hubA, hubB, dialogs, toasts, source };
}

test('generatePairCode() clears qrLoading on offline early return, supplies admit predicate, and monitors model.demo', async (t) => {
  const calls = [];
  const { sheet, hubA, source } = createHarness({
    call: (req) => {
      const d = deferred();
      calls.push({ ...req, deferred: d });
      return d.promise;
    }
  });
  t.after(() => sheet.aboutToDisappear());

  assert.match(source, /@Monitor\([^)]*'model\.demo'[^)]*\)/, 'PostPairingNetworkSheet must monitor model.demo');

  sheet.aboutToAppear();
  const p1 = sheet.generatePairCode();
  assert.equal(sheet.qrLoading, true);
  assert.equal(calls.length, 1);
  assert.equal(typeof calls[0].admit, 'function', 'generatePairCode POST must pass an admit predicate');
  assert.equal(calls[0].admit(), true);

  // Going offline while generatePairCode is in flight -> offline early return MUST clear qrLoading and invalidate admit!
  hubA.connected = false;
  await sheet.generatePairCode();
  assert.equal(sheet.qrLoading, false, 'offline generatePairCode early return must not deadlock qrLoading=true');
  assert.equal(sheet.qrError, 'offline');
  assert.equal(calls[0].admit(), false, 'offline generatePairCode must invalidate prior POST admit');

  calls[0].deferred.resolve({ token: 'STALE-TOKEN', expires_at: new Date(Date.now() + 300000).toISOString() });
  await p1;
  assert.equal(sheet.pairCode, undefined, 'stale pairCode response after going offline must be dropped');
});

test('confirmRemoveAccess() is fenced against concurrent saveCloudflareAccess(), saveCloudflareAccess() fences stale loadAccessSummary(), and testAddress() sequences same-URL probes', async (t) => {
  const summaryCalls = [];
  const accessCalls = [];
  const probeCalls = [];
  const { sheet, dialogs } = createHarness({
    readSummary: (hubId) => {
      const d = deferred();
      summaryCalls.push({ hubId, deferred: d });
      return d.promise;
    },
    updateAccess: (hubId, obj) => {
      const d = deferred();
      accessCalls.push({ hubId, obj, deferred: d });
      return d.promise;
    },
    testAddress: (url) => {
      const d = deferred();
      probeCalls.push({ url, deferred: d });
      return d.promise;
    }
  });
  t.after(() => sheet.aboutToDisappear());

  sheet.aboutToAppear();
  assert.equal(summaryCalls.length, 1);
  sheet.cfConfigured = true;
  sheet.confirmRemoveAccess();
  assert.equal(dialogs.length, 1);

  // User starts saving a new CF Access token before clicking Remove in the stale dialog.
  sheet.cfClientId = 'new-id';
  sheet.cfClientSecret = 'new-secret';
  const saveP = sheet.saveCloudflareAccess();
  assert.equal(sheet.cfSaving, true);
  assert.equal(accessCalls.length, 1);

  // Confirming the older Remove dialog while save is in flight must NOT wipe inputs or fire remove!
  dialogs[0].secondaryButton.action();
  assert.equal(sheet.cfClientId, 'new-id', 'stale Remove dialog must not wipe cfClientId during active save');
  assert.equal(accessCalls.length, 1);

  accessCalls[0].deferred.resolve();
  await saveP;
  assert.equal(sheet.cfSaving, false);
  assert.equal(sheet.cfConfigured, true);

  // Initial slower loadAccessSummary() resolving after saveCloudflareAccess() must NOT overwrite cfConfigured back to false!
  summaryCalls[0].deferred.resolve({ configured: false, origin: 'https://hub-a.example.test:443' });
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.cfConfigured, true, 'stale loadAccessSummary must not clobber cfConfigured after saveCloudflareAccess');

  // Even after save finishes, confirming the pre-save Remove dialog must fail closed!
  dialogs[0].secondaryButton.action();
  assert.equal(accessCalls.length, 1, 'pre-save Remove dialog must not remove newly saved CF Access token');

  // Overlapping testAddress probes on the same URL: slower probe1 must NOT overwrite faster probe2!
  const url = 'https://hub-a.example.test';
  const probe1 = sheet.testAddress(url);
  const probe2 = sheet.testAddress(url);
  assert.equal(probeCalls.length, 2);
  probeCalls[1].deferred.resolve({ reachable: true, latency_ms: 15 });
  await probe2;
  assert.equal(sheet.reachabilityMap[url].state, 'reachable');
  assert.equal(sheet.reachabilityMap[url].latencyMs, 15);

  probeCalls[0].deferred.resolve({ reachable: false, latency_ms: 0, error: 'timeout' });
  await probe1;
  assert.equal(sheet.reachabilityMap[url].state, 'reachable', 'older probe must not overwrite newer probe result');
  assert.equal(sheet.reachabilityMap[url].latencyMs, 15);
});

test('seeded interleaving: 50 seeds of QR gen, CF save/remove, address probes, Hub/demo switches, reconnects, and unmount maintain invariants', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pendingQr = [];
    const pendingAccess = [];
    const pendingProbes = [];
    const { sheet, hubA, hubB, dialogs } = createHarness({
      call: (req) => {
        const d = deferred();
        pendingQr.push({ hub: req.model.profile.id, admit: req.admit, deferred: d });
        return d.promise;
      },
      updateAccess: (hubId, obj) => {
        const d = deferred();
        pendingAccess.push({ hubId, obj, deferred: d });
        return d.promise;
      },
      testAddress: (url, model) => {
        const d = deferred();
        pendingProbes.push({ url, hub: model.profile.id, deferred: d });
        return d.promise;
      }
    });

    sheet.aboutToAppear();
    try {
      for (let step = 0; step < 25; step++) {
        const r = rng();
        if (r < 0.16) {
          sheet.model = sheet.model === hubA ? hubB : hubA;
          sheet.onHubProfileChanged();
        } else if (r < 0.24) {
          sheet.model.demo = !sheet.model.demo;
          sheet.onHubProfileChanged();
        } else if (r < 0.32) {
          sheet.model.connected = !sheet.model.connected;
        } else if (r < 0.40) {
          sheet.model.reconnect();
        } else if (r < 0.50) {
          void sheet.generatePairCode();
        } else if (r < 0.58) {
          sheet.cfClientId = 'id-1';
          sheet.cfClientSecret = 'sec-1';
          void sheet.saveCloudflareAccess();
        } else if (r < 0.65) {
          sheet.confirmRemoveAccess();
        } else if (r < 0.72 && dialogs.length > 0) {
          const dlg = dialogs.splice(Math.floor(rng() * dialogs.length), 1)[0];
          if (rng() < 0.7) dlg.secondaryButton.action();
          else dlg.primaryButton.action();
        } else if (r < 0.80) {
          void sheet.testAddress(sheet.primaryHubUrl());
        } else if (r < 0.88 && pendingQr.length > 0) {
          const item = pendingQr.splice(Math.floor(rng() * pendingQr.length), 1)[0];
          if (rng() < 0.7) {
            item.deferred.resolve({
              token: `${item.hub}-token`,
              expires_at: new Date(Date.now() + 300000).toISOString()
            });
          } else {
            item.deferred.reject(new Error('qr_err'));
          }
        } else if (r < 0.94 && pendingAccess.length > 0) {
          const item = pendingAccess.splice(Math.floor(rng() * pendingAccess.length), 1)[0];
          if (rng() < 0.7) item.deferred.resolve();
          else item.deferred.reject(new Error('cf_err'));
        } else if (pendingProbes.length > 0) {
          const item = pendingProbes.splice(Math.floor(rng() * pendingProbes.length), 1)[0];
          item.deferred.resolve({ reachable: true, latency_ms: 20 });
        }
        await new Promise((r) => setImmediate(r));
      }

      // On every odd seed, test unmounting while operations may still be in flight!
      if (seed % 2 === 1) {
        sheet.aboutToDisappear();
        assert.equal(sheet.cfClientSecret, '', `seed=${seed}: cfClientSecret leaked after unmount`);
        assert.equal(sheet.qrLoading, false, `seed=${seed}: qrLoading leaked true after unmount`);
        assert.equal(sheet.cfSaving, false, `seed=${seed}: cfSaving leaked true after unmount`);
      }

      while (pendingQr.length > 0) pendingQr.shift().deferred.reject(new Error('drain'));
      while (pendingAccess.length > 0) pendingAccess.shift().deferred.reject(new Error('drain'));
      while (pendingProbes.length > 0) pendingProbes.shift().deferred.reject(new Error('drain'));
      await new Promise((r) => setImmediate(r));
      await new Promise((r) => setImmediate(r));

      assert.equal(sheet.qrLoading, false, `seed=${seed}: qrLoading deadlocked true`);
      assert.equal(sheet.cfSaving, false, `seed=${seed}: cfSaving deadlocked true`);
      if (sheet.pairCode) {
        assert.ok(
          sheet.pairCode.token.startsWith(sheet.model.profile.id),
          `seed=${seed}: cross-Hub pairCode leaked (${sheet.pairCode.token} under ${sheet.model.profile.id})`
        );
      }
    } finally {
      sheet.aboutToDisappear();
      assert.equal(sheet.cfClientSecret, '', `seed=${seed}: cfClientSecret leaked after unmount`);
      assert.equal(sheet.qrLoading, false);
      assert.equal(sheet.cfSaving, false);
    }
  }
});
