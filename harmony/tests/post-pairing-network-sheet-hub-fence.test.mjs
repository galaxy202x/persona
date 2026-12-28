import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as PostPairingNetwork from '../entry/src/main/ets/core/PostPairingNetwork.ts';
import { HubAccess } from '../entry/src/main/ets/core/HubAccess.ts';

const sheetPath = new URL('../entry/src/main/ets/components/PostPairingNetworkSheet.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function loadPostPairingHarness({ onTestAddress, onUpdateAddresses, onUpdateAccess, onCall, onReadAccessSummary } = {}) {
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
  const updateAccessCalls = [];
  const updateAddressCalls = [];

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

  function makeModel({ id, baseUrl, addresses = [], gen = 1, scope = `scope:${id}` }) {
    let currentGen = gen;
    let currentScope = scope;
    const model = {
      profile: { id, baseUrl, addresses, viaAddresses: [] },
      connected: true,
      demo: false,
      connectionGeneration: () => currentGen,
      scope: () => currentScope,
      owns: (g, s) => g === currentGen && s === currentScope,
      activeRouteUrl: () => baseUrl,
      readHubAccessSummary: (hubId) => onReadAccessSummary ? onReadAccessSummary(hubId) : Promise.resolve({ configured: false, origin: new URL(baseUrl).origin }),
      testHubAddress: (url) => onTestAddress ? onTestAddress(url, model) : Promise.resolve({ reachable: true, latency_ms: 12 }),
      updateHubAddresses: (hubId, next) => {
        updateAddressCalls.push({ hubId, next });
        return onUpdateAddresses ? onUpdateAddresses(hubId, next) : Promise.resolve(true);
      },
      updateHubAccess: (hubId, accessObj) => {
        updateAccessCalls.push({ hubId, accessObj });
        return onUpdateAccess ? onUpdateAccess(hubId, accessObj) : Promise.resolve();
      },
      repo: () => ({
        call: (path, method, body) => onCall ? onCall({ model, path, method, body }) : Promise.resolve({})
      }),
      _bumpGeneration() {
        currentGen++;
      }
    };
    return model;
  }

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
  constructor(model) {
    this.model = model;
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

  const apiNames = Object.keys(PostPairingNetwork);
  const apiValues = apiNames.map((k) => PostPairingNetwork[k]);

  const Harness = new Function(
    'dialogs',
    'Wire',
    'Haptics',
    'toastCenter',
    'Colors',
    'tr',
    'trError',
    'hubCredentialOrigin',
    'pasteboard',
    'HubAccess',
    ...apiNames,
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(dialogs, Wire, Haptics, toastCenter, Colors, tr, trError, hubCredentialOrigin, pasteboard, HubAccess, ...apiValues);

  const hubA = makeModel({
    id: 'hub-a',
    baseUrl: 'https://hub-a.example.test',
    addresses: ['https://lan-a.example.test', 'https://relay-a.example.test']
  });
  const hubB = makeModel({
    id: 'hub-b',
    baseUrl: 'https://hub-b.example.test',
    addresses: ['https://lan-b.example.test']
  });

  const harness = new Harness(hubA);
  harness.mounted = true;
  harness.lastHubProfileKey = harness.hubProfileKey();
  harness.cfOrigin = harness.primaryCredentialOrigin();

  function switchHub(nextModel) {
    harness.model = nextModel;
    harness.onHubProfileChanged();
  }

  return { harness, hubA, hubB, switchHub, dialogs, updateAccessCalls, updateAddressCalls };
}

test('PostPairingNetworkSheet does not delete Hub B Cloudflare Access when confirming stale Remove dialog from Hub A', async () => {
  const { harness, hubB, switchHub, dialogs, updateAccessCalls } = loadPostPairingHarness();
  harness.cfConfigured = true;
  harness.confirmRemoveAccess();
  assert.equal(dialogs.length, 1);

  switchHub(hubB);
  dialogs[0].secondaryButton.action();
  await Promise.resolve();

  assert.equal(
    updateAccessCalls.length,
    0,
    'confirming stale Remove Access dialog after switching to Hub B must not clear Hub B credentials'
  );
});

test('PostPairingNetworkSheet discards in-flight saveCloudflareAccess completion after Hub switch', async () => {
  const saveGate = createDeferred();
  const { harness, hubB, switchHub } = loadPostPairingHarness({
    onUpdateAccess: () => saveGate.promise
  });

  harness.cfClientId = 'id-hub-a.access';
  harness.cfClientSecret = 'secret-hub-a';
  const saving = harness.saveCloudflareAccess();

  switchHub(hubB);
  harness.cfClientId = 'id-hub-b-draft';
  harness.cfClientSecret = 'secret-hub-b-draft';

  saveGate.resolve();
  await saving;

  assert.equal(harness.cfConfigured, false, 'Hub A save completion must not mark Hub B as cfConfigured');
  assert.equal(harness.cfOrigin, 'https://hub-b.example.test', 'Hub A save completion must not overwrite Hub B cfOrigin');
  assert.equal(harness.cfClientId, 'id-hub-b-draft', 'Hub A save completion must not wipe Hub B draft client ID');
  assert.equal(harness.cfSaving, false, 'switching Hubs must not leave cfSaving wedged true');
});

test('PostPairingNetworkSheet discards in-flight testAddress reachability result after Hub switch', async () => {
  const probeGate = createDeferred();
  const { harness, hubB, switchHub } = loadPostPairingHarness({
    onTestAddress: () => probeGate.promise
  });

  const probing = harness.testAddress('https://hub-a.example.test');
  switchHub(hubB);
  probeGate.resolve({ reachable: true, latency_ms: 42 });
  await probing;

  assert.equal(
    harness.reachabilityMap['https://hub-a.example.test'],
    undefined,
    'Hub A reachability result must not populate Hub B reachabilityMap'
  );
});

test('PostPairingNetworkSheet prevents overlapping moveCandidate/removeCandidate writes and fences stale generatePairCode errors', async () => {
  const addrGate = createDeferred();
  const qrGate = createDeferred();
  const { harness, hubA, updateAddressCalls } = loadPostPairingHarness({
    onUpdateAddresses: () => addrGate.promise,
    onCall: () => qrGate.promise
  });

  const firstMove = harness.moveCandidate('https://relay-a.example.test', -1);
  const overlappingRemove = harness.removeCandidate('https://lan-a.example.test');
  assert.equal(updateAddressCalls.length, 1, 'overlapping removeCandidate while savingAddresses is true must be ignored');
  addrGate.resolve(true);
  await Promise.all([firstMove, overlappingRemove]);

  const qrPromise = harness.generatePairCode();
  hubA._bumpGeneration();
  qrGate.reject(new Error('connection_aborted'));
  await qrPromise;

  assert.equal(harness.qrError, '', 'stale generatePairCode rejection after connection generation change must not set qrError');
});
