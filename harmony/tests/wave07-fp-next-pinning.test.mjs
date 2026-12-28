import assert from 'node:assert/strict';
import test from 'node:test';
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const kits = {
  '@kit.AbilityKit': ['bundleManager'],
  '@kit.BasicServicesKit': ['deviceInfo'],
  '@kit.LocalizationKit': ['i18n'],
  '@kit.PerformanceAnalysisKit': ['hilog'],
  '@kit.CryptoArchitectureKit': ['cryptoFramework'],
  '@kit.DeviceCertificateKit': ['cert'],
  '@kit.NetworkKit': ['connection', 'socket'],
  '@kit.RemoteCommunicationKit': ['rcp'],
  '@kit.ArkTS': ['url', 'util']
};

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'libpersona_screen_video.so') return { url: 'w07-kit:empty-so', shortCircuit: true };
    if (Object.hasOwn(kits, specifier)) return { url: 'w07-kit:' + specifier, shortCircuit: true };
    if (context.parentURL?.endsWith('/HubTransport.ets') && specifier.startsWith('../core/')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/HubTransport.ets') && specifier === './BundleInfoCache') {
      return { url: new URL('./BundleInfoCache.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/HubTransport.ets') && specifier === './NativeScreenVideo') {
      return { url: new URL('./NativeScreenVideo.ets', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/NativeScreenVideo.ets') && specifier === '../core/ScreenVideoNativeContract') {
      return { url: new URL('../core/ScreenVideoNativeContract.ts', context.parentURL).href, shortCircuit: true };
    }
    if (specifier.startsWith('./') && !specifier.endsWith('.ts') && !specifier.endsWith('.ets') && context.parentURL?.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w07-kit:empty-so') return { format: 'module', shortCircuit: true, source: 'export default undefined;' };
    if (url.startsWith('w07-kit:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: kits[url.slice(8)].map(name => `export const ${name} = globalThis.w07Kit.${name};`).join('\n')
      };
    }
    if (url.endsWith('.ets')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' })
      };
    }
    return next(url, context);
  }
});

function makePin(label) {
  return createHash('sha256').update(label).digest('base64url');
}

function makeFakeDerSpki(label) {
  const payload = Buffer.from(label, 'utf8');
  return new Uint8Array([0x30, 0x20, ...Array(30).fill(0x01), ...payload]);
}

function expectedPinForSpki(spkiBytes) {
  return createHash('sha256').update(spkiBytes).digest('base64url');
}

const SPKI_A = makeFakeDerSpki('hub-key-A');
const SPKI_B = makeFakeDerSpki('hub-key-B');
const SPKI_C = makeFakeDerSpki('hub-key-C');
const PIN_A = expectedPinForSpki(SPKI_A);
const PIN_B = expectedPinForSpki(SPKI_B);
const PIN_C = expectedPinForSpki(SPKI_C);
const VIA_PIN_1 = makePin('via-member-1');
const VIA_PIN_1_NEXT = makePin('via-member-1-next');
const VIA_PIN_2 = makePin('via-member-2');
const HUB_ID = 'b1a33139-db23-4902-b637-76dca6abd714';

let activeRemoteSpki = SPKI_A;
let lastValidationCallback = null;

class FakeSocket {
  on() {}
  off() {}
  async close() {}
  async send() { throw new Error('stop_at_upgrade'); }
}
class FakeTCP extends FakeSocket {
  async connect() {}
}
class FakeTLS extends FakeSocket {
  constructor(tcp) { super(); this.tcp = tcp; }
  async bind() {}
  async connect() {}
  async getRemoteCertificate() {
    return { encodingFormat: 0, data: activeRemoteSpki };
  }
}

globalThis.w07Kit = {
  bundleManager: {
    BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0, GET_BUNDLE_INFO_WITH_APPLICATION: 1 },
    getBundleInfoForSelfSync: () => ({ versionName: '1.0.0', versionCode: 100, appInfo: { debug: false } })
  },
  deviceInfo: { osFullName: 'HarmonyOS 7', sdkApiVersion: 26 },
  i18n: { getSystemLanguage: () => 'en-US' },
  hilog: { info() {}, warn() {}, error() {} },
  cryptoFramework: {
    createMd: () => {
      const h = createHash('sha256');
      return {
        updateSync: ({ data }) => { h.update(data); },
        digestSync: () => ({ data: new Uint8Array(h.digest()) }),
        update: async ({ data }) => { h.update(data); },
        digest: async () => ({ data: new Uint8Array(h.digest()) })
      };
    },
    createRandom: () => ({
      generateRandom: async (n) => ({ data: new Uint8Array(n).fill(1) })
    })
  },
  cert: {
    EncodingFormat: { FORMAT_DER: 0, FORMAT_PEM: 1 },
    createX509Cert: async (encoded) => ({
      getPublicKey: () => ({
        getEncoded: () => ({ data: encoded.data })
      })
    })
  },
  connection: {
    getAddressesByName: async () => [{ address: '192.0.2.10', family: 1 }]
  },
  socket: {
    Protocol: { TLSv13: 'TLSv13', TLSv12: 'TLSv12' },
    ProxyTypes: { SOCKS5: 1 },
    constructTCPSocketInstance: () => new FakeTCP(),
    constructTLSSocketInstance: (tcp) => new FakeTLS(tcp)
  },
  rcp: {
    Request: class {
      constructor(url, method, headers, content) {
        Object.assign(this, { url, method, headers, content });
      }
    },
    createSession: () => ({
      fetch: async (request) => {
        const validate = typeof request?.configuration?.security?.remoteValidation === 'function'
          ? request.configuration.security.remoteValidation
          : lastValidationCallback;
        if (validate) {
          const ok = await validate({
            x509Certs: [{ getEncoded: async () => ({ encodingFormat: 0, data: activeRemoteSpki }) }],
            pemCerts: []
          });
          if (!ok) {
            const err = new Error('pin failed');
            err.code = 2300060;
            throw err;
          }
        }
        if (typeof request?.destination === 'function') {
          request.destination(new TextEncoder().encode('{"ok":true}').buffer);
        }
        return { statusCode: 200, headers: { 'content-type': 'application/json' }, httpVersion: '1.1', timeInfo: {} };
      },
      cancel() {},
      close() {}
    })
  },
  url: {
    URL: class extends URL {
      static parseURL(value, base) { return base ? new this(value, base) : new this(value); }
    }
  },
  util: {
    Type: { BASIC_URL_SAFE: 1 },
    Base64Helper: class {
      encodeToStringSync(data) {
        return Buffer.from(data).toString('base64url');
      }
    },
    TextEncoder: class { encodeInto(v) { return new TextEncoder().encode(v); } },
    TextDecoder: {
      create: () => {
        const dec = new TextDecoder();
        return { decodeToString: (v) => dec.decode(v) };
      }
    }
  }
};

// Intercept rcp.createSession so we capture security.remoteValidation
const originalCreateSession = globalThis.w07Kit.rcp.createSession;
globalThis.w07Kit.rcp.createSession = (cfg) => {
  lastValidationCallback = typeof cfg?.requestConfiguration?.security?.remoteValidation === 'function'
    ? cfg.requestConfiguration.security.remoteValidation
    : null;
  return originalCreateSession(cfg);
};

const {
  applyPinAnnouncement,
  buildMeshRouteCandidates,
  candidateTlsPinNext,
  isValidSpkiPin,
  normalizePinSet,
  parsePairingLink,
  pinSetMatches,
  reconcileMeshRelayPins
} = await import('../entry/src/main/ets/core/MeshPairing.ts');

const { EndpointConfig, HubTransport } = await import('../entry/src/main/ets/platform/HubTransport.ets');

test('MeshPairing validates canonical SPKI base64url pins matching Apple and Go', () => {
  assert.equal(isValidSpkiPin(PIN_A), true);
  assert.equal(isValidSpkiPin(PIN_B), true);
  assert.equal(isValidSpkiPin('A'.repeat(43)), true);
  // Non-canonical trailing bits (e.g. '9' or 'B' in 43rd position)
  assert.equal(isValidSpkiPin(PIN_A.slice(0, 42) + '9'), false);
  assert.equal(isValidSpkiPin('B'.repeat(43)), false);
  // Padded base64, hex (64 chars), wrong length, whitespace
  assert.equal(isValidSpkiPin(PIN_A + '='), false);
  assert.equal(isValidSpkiPin('a'.repeat(64)), false);
  assert.equal(isValidSpkiPin('short'), false);
  assert.equal(isValidSpkiPin(' ' + PIN_A), false);
});

test('parsePairingLink retains fp_next and via_fp_next, normalizes self-equality, and rejects malformed values', () => {
  const link =
    `persona://pair?fp=${PIN_A}&fp_next=${PIN_B}&hub=${HUB_ID}&tls=18662&token=jp_ok` +
    `&url=${encodeURIComponent('https://192.0.2.10:18662')}` +
    `&alt=${encodeURIComponent('https://hub.example.com')}` +
    `&via=${encodeURIComponent('https://relay-1.example.com:18662')}` +
    `&via=${encodeURIComponent('https://relay-proxy.example.com')}` +
    `&via_fp=${VIA_PIN_1}&via_fp=` +
    `&via_fp_next=${VIA_PIN_1_NEXT}&via_fp_next=`;

  const parsed = parsePairingLink(link);
  assert.equal(parsed.pin, PIN_A);
  assert.equal(parsed.pinNext, PIN_B);
  assert.equal(parsed.viaPins['https://relay-1.example.com:18662/'], VIA_PIN_1);
  assert.equal(parsed.viaPinNexts['https://relay-1.example.com:18662/'], VIA_PIN_1_NEXT);
  assert.equal(parsed.viaPins['https://relay-proxy.example.com/'], undefined);
  assert.equal(parsed.viaPinNexts['https://relay-proxy.example.com/'], undefined);

  const candidates = buildMeshRouteCandidates(
    parsed.baseUrl, parsed.alt, parsed.via, parsed.pin, false, parsed.tlsPort,
    parsed.viaPins, parsed.pinNext, parsed.viaPinNexts
  );
  assert.equal(candidates[0].pin, PIN_A);
  assert.equal(candidates[0].pinNext, PIN_B);
  // Reverse-proxied alt strips both pin and pinNext
  assert.equal(candidates[1].pin, '');
  assert.equal(candidates[1].pinNext, '');
  // Direct-TLS via relay keeps its own via_fp and via_fp_next (isolated from primary)
  assert.equal(candidates[2].pin, VIA_PIN_1);
  assert.equal(candidates[2].pinNext, VIA_PIN_1_NEXT);
  // Unpinned reverse-proxy via relay keeps empty pins
  assert.equal(candidates[3].pin, '');
  assert.equal(candidates[3].pinNext, '');

  // fp_next === fp normalized to empty
  const dupLink =
    `persona://pair?fp=${PIN_A}&fp_next=${PIN_A}&hub=${HUB_ID}&tls=18662&token=jp_dup` +
    `&url=${encodeURIComponent('https://192.0.2.10:18662')}`;
  const dupParsed = parsePairingLink(dupLink);
  assert.equal(dupParsed.pin, PIN_A);
  assert.equal(dupParsed.pinNext, '');

  // via_fp_next === via_fp normalized to empty; orphan via_fp_next without via_fp dropped
  const viaDupLink =
    `persona://pair?fp=${PIN_A}&hub=${HUB_ID}&tls=18662&token=jp_vdup` +
    `&url=${encodeURIComponent('https://192.0.2.10:18662')}` +
    `&via=${encodeURIComponent('https://relay-1.example.com:18662')}` +
    `&via=${encodeURIComponent('https://relay-2.example.com:18662')}` +
    `&via_fp=${VIA_PIN_1}&via_fp=` +
    `&via_fp_next=${VIA_PIN_1}&via_fp_next=${VIA_PIN_2}`;
  const viaDupParsed = parsePairingLink(viaDupLink);
  assert.deepEqual(viaDupParsed.viaPinNexts, {});

  // Valid fp_next without fp is dropped cleanly
  const noPrimary =
    `persona://pair?fp_next=${PIN_B}&hub=${HUB_ID}&token=jp_noprim` +
    `&url=${encodeURIComponent('https://hub.example.com')}`;
  assert.equal(parsePairingLink(noPrimary).pinNext, '');

  // Malformed fp_next or non-canonical fp_next rejected
  const badNext =
    `persona://pair?fp=${PIN_A}&fp_next=${PIN_B.slice(0, 42) + '9'}&hub=${HUB_ID}&token=jp_bad` +
    `&url=${encodeURIComponent('https://192.0.2.10:18662')}`;
  assert.throws(() => parsePairingLink(badNext), /invalid_pairing/);

  // Plaintext HTTP strips candidateTlsPinNext
  assert.equal(candidateTlsPinNext(PIN_A, PIN_B, false, 'http://192.168.1.10:18660/', 18662), '');
  assert.deepEqual(normalizePinSet('', PIN_B), { primary: '', next: '' });
  assert.deepEqual(normalizePinSet(PIN_A, PIN_A), { primary: PIN_A, next: '' });
});

test('pinSetMatches and applyPinAnnouncement enforce dual-pin rotation and MITM rejection', () => {
  assert.equal(pinSetMatches(PIN_A, PIN_A, PIN_B), true);
  assert.equal(pinSetMatches(PIN_B, PIN_A, PIN_B), true);
  assert.equal(pinSetMatches(PIN_C, PIN_A, PIN_B), false);
  assert.equal(pinSetMatches(PIN_A, '', PIN_B), false);

  // Soak: stage fp_next
  assert.deepEqual(applyPinAnnouncement(PIN_A, '', PIN_A, PIN_B), { primary: PIN_A, next: PIN_B });
  // Cutover: promote fp_next -> fp
  assert.deepEqual(applyPinAnnouncement(PIN_A, PIN_B, PIN_B, ''), { primary: PIN_B, next: '' });
  // Chained rotation: promote fp_next -> fp and stage PIN_C
  assert.deepEqual(applyPinAnnouncement(PIN_A, PIN_B, PIN_B, PIN_C), { primary: PIN_B, next: PIN_C });
  // Abort: clear staged fp_next
  assert.deepEqual(applyPinAnnouncement(PIN_A, PIN_B, PIN_A, ''), { primary: PIN_A, next: '' });
  // Self-equal fp_next normalized to ''
  assert.deepEqual(applyPinAnnouncement(PIN_A, '', PIN_A, PIN_A), { primary: PIN_A, next: '' });
  // Unknown third pin refused (anti-MITM)
  assert.deepEqual(applyPinAnnouncement(PIN_A, PIN_B, PIN_C, ''), { primary: PIN_A, next: PIN_B });
  // Malformed non-empty fp_next leaves staged PIN_B intact
  assert.deepEqual(applyPinAnnouncement(PIN_A, PIN_B, PIN_A, 'not-a-pin'), { primary: PIN_A, next: PIN_B });
  assert.deepEqual(applyPinAnnouncement(PIN_A, PIN_B, PIN_A, 123), { primary: PIN_A, next: PIN_B });
  // Missing fp leaves pin set untouched
  assert.deepEqual(applyPinAnnouncement(PIN_A, PIN_B, '', ''), { primary: PIN_A, next: PIN_B });
});

test('HubTransport accepts primary or fp_next, rejects unknown third pin, and inherits on stream()', async () => {
  const cfg = new EndpointConfig(
    'https://192.0.2.10:18662/', HUB_ID, 'tok', PIN_A, '', [], undefined, undefined,
    ['https://relay-1.example.com:18662/'], '', false, 'Hub', 18662,
    { 'https://relay-1.example.com:18662/': VIA_PIN_1 },
    PIN_B,
    { 'https://relay-1.example.com:18662/': VIA_PIN_1_NEXT }
  );
  assert.equal(cfg.pin, PIN_A);
  assert.equal(cfg.pinNext, PIN_B);
  assert.equal(cfg.viaPinNexts['https://relay-1.example.com:18662/'], VIA_PIN_1_NEXT);

  const dupCfg = new EndpointConfig('https://192.0.2.10:18662/', HUB_ID, 'tok', PIN_A, '', [], undefined, undefined,
    ['https://relay-1.example.com:18662/'], '', false, 'Hub', 18662,
    { 'https://relay-1.example.com:18662/': VIA_PIN_1 },
    PIN_A,
    { 'https://relay-1.example.com:18662/': VIA_PIN_1 }
  );
  assert.equal(dupCfg.pinNext, '');
  assert.deepEqual(dupCfg.viaPinNexts, {});

  const transport = new HubTransport(cfg);
  assert.deepEqual(transport.getPinSet(), { primary: PIN_A, next: PIN_B });

  // RCP TLS validation: primary accepted
  activeRemoteSpki = SPKI_A;
  await transport.request('/api/v1/health');

  // RCP TLS validation: staged fp_next accepted
  activeRemoteSpki = SPKI_B;
  await transport.request('/api/v1/health');

  // RCP TLS validation: unknown third pin rejected with tls_pin_mismatch
  activeRemoteSpki = SPKI_C;
  await assert.rejects(() => transport.request('/api/v1/health'), /tls_pin_mismatch/);

  // Direct TLS WebSocket connectSecure: fp_next accepted (reaches stop_at_upgrade instead of hub_pin_mismatch)
  activeRemoteSpki = SPKI_B;
  const wsAccept = new HubTransport(cfg);
  await assert.rejects(() => wsAccept.connect(() => {}, () => {}), /stop_at_upgrade/);
  wsAccept.close();

  // Direct TLS WebSocket connectSecure: unknown third pin rejected with hub_pin_mismatch
  activeRemoteSpki = SPKI_C;
  const wsReject = new HubTransport(cfg);
  await assert.rejects(() => wsReject.connect(() => {}, () => {}), /hub_pin_mismatch/);
  wsReject.close();

  // updatePinSet promotes B -> primary and clears next; now A is rejected and B is accepted
  transport.updatePinSet(PIN_B, '');
  assert.deepEqual(transport.getPinSet(), { primary: PIN_B, next: '' });
  activeRemoteSpki = SPKI_A;
  await assert.rejects(() => transport.request('/api/v1/health'), /tls_pin_mismatch/);
  activeRemoteSpki = SPKI_B;
  await transport.request('/api/v1/health');

  // Child stream() inherits updated pin set
  transport.updatePinSet(PIN_B, PIN_C);
  const child = transport.stream('/api/v1/ws');
  assert.deepEqual(child.getPinSet(), { primary: PIN_B, next: PIN_C });
  child.close();

  // P2 hardenings: reject unpinning an already-pinned HTTPS transport and reject non-canonical pins in EndpointConfig
  assert.throws(() => transport.updatePinSet('', ''), /invalid_pin/);
  assert.deepEqual(transport.getPinSet(), { primary: PIN_B, next: PIN_C });
  assert.throws(() => new EndpointConfig('https://192.0.2.10:18662/', HUB_ID, 'tok', 'B'.repeat(43)), /invalid_pin/);
  assert.throws(() => new EndpointConfig(
    'https://192.0.2.10:18662/', HUB_ID, 'tok', PIN_A, '', [], undefined, undefined,
    ['https://relay-1.example.com:18662/'], '', false, 'Hub', 18662,
    { 'https://relay-1.example.com:18662/': 'B'.repeat(43) }
  ), /invalid_pin/);
  assert.throws(() => new EndpointConfig(
    'https://192.0.2.10:18662/', HUB_ID, 'tok', PIN_A, '', [], undefined, undefined,
    ['https://relay-1.example.com:18662/'], '', false, 'Hub', 18662,
    { 'https://relay-1.example.com:18662/': VIA_PIN_1 },
    PIN_B,
    { 'https://relay-1.example.com:18662/': 'B'.repeat(43) }
  ), /invalid_pin/);
  transport.close();
});

test('reconcileMeshRelayPins enforces hub isolation, tlsPort scoping, rotation continuity, and multi-endpoint lockstep', () => {
  const r1 = 'https://relay-1.example.com:18662/';
  const r1Ip = 'https://203.0.113.10:18662/';
  const rProxy = 'https://relay-1.example.com/';
  const basePins = { [r1]: VIA_PIN_1, [r1Ip]: VIA_PIN_1 };
  const baseNexts = { [r1]: VIA_PIN_1_NEXT, [r1Ip]: VIA_PIN_1_NEXT };

  // 1. Center hub, empty hubId, unknown MITM pin, and off-tlsPort reverse-proxy URL are all ignored.
  const ignored = reconcileMeshRelayPins(HUB_ID, basePins, baseNexts, [
    { hubId: HUB_ID, center: false, endpoints: [r1], tlsPort: 18662, hasFp: true, fp: VIA_PIN_1_NEXT, hasValidFpNext: true, fpNext: VIA_PIN_2 },
    { hubId: 'center-2', center: true, endpoints: [r1], tlsPort: 18662, hasFp: true, fp: VIA_PIN_1_NEXT, hasValidFpNext: true, fpNext: VIA_PIN_2 },
    { hubId: '', center: false, endpoints: [r1], tlsPort: 18662, hasFp: true, fp: VIA_PIN_1_NEXT, hasValidFpNext: true, fpNext: VIA_PIN_2 },
    { hubId: 'relay-1', center: false, endpoints: [r1], tlsPort: 18662, hasFp: true, fp: PIN_C, hasValidFpNext: true, fpNext: '' },
    { hubId: 'relay-1', center: false, endpoints: [rProxy, 'http://192.168.1.9:18660'], tlsPort: 18662, hasFp: true, fp: VIA_PIN_1_NEXT, hasValidFpNext: true, fpNext: VIA_PIN_2 }
  ]);
  assert.equal(ignored.changed, false);
  assert.deepEqual(ignored.updatedKeys, []);
  assert.deepEqual(ignored.viaPins, basePins);
  assert.deepEqual(ignored.viaPinNexts, baseNexts);

  // 2. Non-center relay rotates both endpoints in lockstep across A/B -> B/C while skipping off-tlsPort reverse proxy.
  const promoted = reconcileMeshRelayPins(HUB_ID, basePins, baseNexts, [
    {
      hubId: 'relay-1',
      center: false,
      endpoints: [rProxy, 'https://RELAY-1.EXAMPLE.COM:18662', r1Ip],
      tlsPort: 18662,
      hasFp: true,
      fp: VIA_PIN_1_NEXT,
      hasValidFpNext: true,
      fpNext: VIA_PIN_2
    }
  ]);
  assert.equal(promoted.changed, true);
  assert.deepEqual(promoted.updatedKeys, [r1, r1Ip]);
  assert.deepEqual(promoted.viaPins, { [r1]: VIA_PIN_1_NEXT, [r1Ip]: VIA_PIN_1_NEXT });
  assert.deepEqual(promoted.viaPinNexts, { [r1]: VIA_PIN_2, [r1Ip]: VIA_PIN_2 });

  // 3. Invalid fp_next flag preserves existing staged pins without mutating.
  const invalidNext = reconcileMeshRelayPins(HUB_ID, promoted.viaPins, promoted.viaPinNexts, [
    { hubId: 'relay-1', center: false, endpoints: [r1], tlsPort: 18662, hasFp: true, fp: VIA_PIN_1_NEXT, hasValidFpNext: false, fpNext: '' }
  ]);
  assert.equal(invalidNext.changed, false);
  assert.deepEqual(invalidNext.viaPinNexts, { [r1]: VIA_PIN_2, [r1Ip]: VIA_PIN_2 });

  // 4. Cutover B/C -> C clears staged viaPinNexts even when tlsPort is omitted (0, e.g., offline paired peer record).
  const cutover = reconcileMeshRelayPins(HUB_ID, promoted.viaPins, promoted.viaPinNexts, [
    { hubId: 'relay-1', center: false, endpoints: [r1, r1Ip], tlsPort: 0, hasFp: true, fp: VIA_PIN_2, hasValidFpNext: true, fpNext: '' }
  ]);
  assert.equal(cutover.changed, true);
  assert.deepEqual(cutover.viaPins, { [r1]: VIA_PIN_2, [r1Ip]: VIA_PIN_2 });
  assert.deepEqual(cutover.viaPinNexts, {});

  // 5. Order-independent fail-closed rejection on overlapping canonical URLs across distinct member hubIds:
  //    reversing row order produces identical rejection for the conflicted URL while allowing non-conflicting siblings.
  const r2 = 'https://relay-2.example.com:18662/';
  const conflictPins = { [r1]: VIA_PIN_1, [r2]: VIA_PIN_2 };
  const conflictNexts = { [r1]: VIA_PIN_1_NEXT };
  const hubClaimA = {
    hubId: 'relay-a', center: false, endpoints: ['https://RELAY-1.example.com:18662'], tlsPort: 18662,
    hasFp: true, fp: VIA_PIN_1_NEXT, hasValidFpNext: true, fpNext: PIN_B
  };
  const hubClaimB = {
    hubId: 'relay-b', center: false, endpoints: ['https://relay-1.example.com:18662/'], tlsPort: 18662,
    hasFp: true, fp: VIA_PIN_1_NEXT, hasValidFpNext: true, fpNext: PIN_C
  };
  const siblingClean = {
    hubId: 'relay-clean', center: false, endpoints: [r2], tlsPort: 18662,
    hasFp: true, fp: VIA_PIN_2, hasValidFpNext: true, fpNext: PIN_A
  };
  const forward = reconcileMeshRelayPins(HUB_ID, conflictPins, conflictNexts, [hubClaimA, hubClaimB, siblingClean]);
  const reversed = reconcileMeshRelayPins(HUB_ID, conflictPins, conflictNexts, [siblingClean, hubClaimB, hubClaimA]);
  assert.deepEqual(forward, reversed, 'reconcileMeshRelayPins must be permutation-invariant');
  assert.equal(forward.changed, true);
  assert.deepEqual(forward.updatedKeys, [r2]);
  assert.equal(forward.viaPins[r1], VIA_PIN_1, 'ambiguous overlapping URL must fail closed');
  assert.equal(forward.viaPinNexts[r1], VIA_PIN_1_NEXT, 'ambiguous overlapping URL must keep staged pin intact');
  assert.equal(forward.viaPins[r2], VIA_PIN_2);
  assert.equal(forward.viaPinNexts[r2], PIN_A);

  // Even when a second distinct hubId announces the exact same pin on the same URL, distinct hubId overlap fails closed.
  const samePinDistinctHubsA = reconcileMeshRelayPins(HUB_ID, { [r1]: VIA_PIN_1 }, { [r1]: VIA_PIN_1_NEXT }, [
    { hubId: 'relay-a', center: false, endpoints: [r1], tlsPort: 18662, hasFp: true, fp: VIA_PIN_1_NEXT, hasValidFpNext: true, fpNext: PIN_B },
    { hubId: 'relay-b', center: false, endpoints: [r1], tlsPort: 18662, hasFp: true, fp: VIA_PIN_1_NEXT, hasValidFpNext: true, fpNext: PIN_B }
  ]);
  assert.equal(samePinDistinctHubsA.changed, false);
  assert.equal(samePinDistinctHubsA.viaPins[r1], VIA_PIN_1);

  // Same hubId appearing twice with chained/conflicting announcements also fails closed in both orders (no sequential chaining).
  const chained1 = { hubId: 'relay-a', center: false, endpoints: [r1], tlsPort: 18662, hasFp: true, fp: VIA_PIN_1_NEXT, hasValidFpNext: true, fpNext: PIN_B };
  const chained2 = { hubId: 'relay-a', center: false, endpoints: [r1], tlsPort: 18662, hasFp: true, fp: PIN_B, hasValidFpNext: true, fpNext: PIN_C };
  const sameHubFwd = reconcileMeshRelayPins(HUB_ID, { [r1]: VIA_PIN_1 }, { [r1]: VIA_PIN_1_NEXT }, [chained1, chained2]);
  const sameHubRev = reconcileMeshRelayPins(HUB_ID, { [r1]: VIA_PIN_1 }, { [r1]: VIA_PIN_1_NEXT }, [chained2, chained1]);
  assert.deepEqual(sameHubFwd, sameHubRev);
  assert.equal(sameHubFwd.changed, false);
});
