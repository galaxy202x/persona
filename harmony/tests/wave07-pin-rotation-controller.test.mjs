import './support/client-model-host.mjs';
import assert from 'node:assert/strict';
import test from 'node:test';
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { stopClientTimers } from './support/test-resources.mjs';

const mockPairingNet = { calls: [], responses: new Map() };

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/Pairing.ets')) {
      if (specifier.startsWith('../core/')) {
        return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
      }
      return { url: 'w07-pair:' + specifier, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w07-pair:@kit.ArkTS') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `class URLValue extends URL { static parseURL(v) { return new URLValue(v); } get params() { return this.searchParams; } } export const url = { URL: URLValue };`
      };
    }
    if (url === 'w07-pair:@kit.BasicServicesKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export const systemDateTime = { TimeType: { STARTUP: 0 }, getUptime: () => Date.now() };`
      };
    }
    if (url === 'w07-pair:./HubTransport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export function hubCredentialOrigin(value) {
            const u = new URL(value);
            return u.protocol + '//' + u.hostname + ':' + (u.port || (u.protocol === 'https:' ? '443' : '80'));
          }
          export function normalizeBaseUrl(value) {
            const u = new URL(value);
            if (!['http:', 'https:'].includes(u.protocol) || u.username || u.password || u.hash || u.search) {
              throw new Error('invalid_endpoint');
            }
            return u.href.replace(/\\/+$/, '') + '/';
          }
          export class EndpointConfig {
            constructor(baseUrl, hubId, token, pin, managerId = '', alternateUrls = [], proxy, access,
              viaUrls = [], activeUrl = '', activeIsVia = false, hubName = '', tlsPort = 0, viaPins = {}, pinNext = '', viaPinNexts = {}) {
              Object.assign(this, {
                baseUrl: normalizeBaseUrl(baseUrl), hubId, token, pin, managerId, alternateUrls, proxy, access,
                viaUrls, activeUrl, activeIsVia, hubName, tlsPort, viaPins, pinNext, viaPinNexts
              });
            }
          }
          export class HubTransport {
            constructor(config) { this.config = config; }
            async request(path, method = 'GET', body = '') {
              globalThis.w07PairNet.calls.push({ config: this.config, path, method, body });
              const res = globalThis.w07PairNet.responses.get(this.config.baseUrl);
              if (res instanceof Error) throw res;
              if (path === '/api/v1/auth/tokens') return JSON.stringify({ id: 'dev-1', token: 'tok-1' });
              return JSON.stringify(res || { ok: true, hub_id: this.config.hubId, hub_name: 'Hub' });
            }
            async connect(onMsg) {
              onMsg(JSON.stringify({ type: 'hello', hub_id: this.config.hubId, hub_name: 'Hub' }));
            }
            close() {}
          }
        `
      };
    }
    if (url.endsWith('.ets') && context.parentURL?.endsWith('/Pairing.ets')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' })
      };
    }
    return next(url, context);
  }
});

globalThis.w07PairNet = mockPairingNet;

const { Pairing } = await import('../entry/src/main/ets/platform/Pairing.ets');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile } = await import('../entry/src/main/ets/models/Wire.ets');

function makePin(label) {
  return createHash('sha256').update(label).digest('base64url');
}

const PIN_A = makePin('rot-A');
const PIN_B = makePin('rot-B');
const PIN_C = makePin('rot-C');
const VIA_PIN_1 = makePin('via-1');
const VIA_PIN_1_NEXT = makePin('via-1-next');
const VIA_PIN_2 = makePin('via-2');
const VIA_PIN_3 = makePin('via-3');
const HUB_ID = 'b1a33139-db23-4902-b637-76dca6abd714';

function createModel(t, local) {
  const model = new ClientModel(local);
  const profile = new HubProfile(HUB_ID, 'Workspace', 'https://192.0.2.10:18662/');
  profile.hubId = HUB_ID;
  profile.pin = PIN_A;
  profile.pinNext = '';
  profile.tlsPort = 18662;
  profile.viaAddresses = ['https://relay-1.example.com:18662/'];
  profile.viaPins = { 'https://relay-1.example.com:18662/': VIA_PIN_1 };
  profile.viaPinNexts = { 'https://relay-1.example.com:18662/': VIA_PIN_1_NEXT };
  profile.manager = 'work';
  model.profile = profile;
  model.profiles = [profile];
  model.ready = true;
  const pinUpdates = [];
  model.repository = {
    transport: {
      hello() { return true; },
      updatePinSet(p, pn) { pinUpdates.push({ p, pn }); },
      close() {}
    },
    hasSessionRevision() { return true; },
    async decisions() { return []; },
    async call() { return {}; },
    close() {}
  };
  t.after(() => stopClientTimers(model));
  return { model, pinUpdates };
}

test('Pairing preserves fp_next and via_fp_next across inspect/redeem and blocks target pinNext tampering', async () => {
  mockPairingNet.calls = [];
  mockPairingNet.responses = new Map([
    ['https://192.0.2.10:18662/', new Error('offline')],
    ['https://relay-1.example.com:18662/', { ok: true, hub_id: 'member-1', center: { hub_id: HUB_ID, name: 'Primary' } }]
  ]);

  const link =
    `persona://pair?fp=${PIN_A}&fp_next=${PIN_B}&hub=${HUB_ID}&tls=18662&token=jp_pair` +
    `&url=${encodeURIComponent('https://192.0.2.10:18662')}` +
    `&via=${encodeURIComponent('https://relay-1.example.com:18662')}` +
    `&via_fp=${VIA_PIN_1}` +
    `&via_fp_next=${VIA_PIN_1_NEXT}`;

  const pairing = Pairing.parse(link);
  const target = await pairing.inspect();
  assert.equal(target.isVia, true);
  assert.equal(target.pin, VIA_PIN_1);
  assert.equal(target.pinNext, VIA_PIN_1_NEXT);

  // Tampering pinNext must fail target confirmation
  await assert.rejects(
    pairing.redeem({ ...target, pinNext: PIN_C }),
    /pairing_target_not_confirmed/
  );

  // P2 hardening: setSshRoute rejects non-canonical 43-char SPKI pins
  const manualSsh = Pairing.manual('https://192.0.2.10:18662/', 'jp_pair');
  assert.throws(() => manualSsh.setSshRoute({ close() {} }, 'B'.repeat(43)), /ssh_invalid_config/);

  const cfg = await pairing.redeem(target);
  assert.equal(cfg.pin, PIN_A);
  assert.equal(cfg.pinNext, PIN_B);
  assert.equal(cfg.viaPins['https://relay-1.example.com:18662/'], VIA_PIN_1);
  assert.equal(cfg.viaPinNexts['https://relay-1.example.com:18662/'], VIA_PIN_1_NEXT);

  const relayHealthCall = mockPairingNet.calls.find(c => c.config.baseUrl === 'https://relay-1.example.com:18662/');
  assert.equal(relayHealthCall.config.pin, VIA_PIN_1);
  assert.equal(relayHealthCall.config.pinNext, VIA_PIN_1_NEXT);
});

test('hello pin rotation stages, refuses MITM/malformed, promotes fp_next -> fp, and persists across real initialize() reload', async t => {
  const { model, pinUpdates } = createModel(t);
  await model.saveProfiles();

  // 1. Unknown third pin refused
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_C, fp_next: '' }));
  assert.equal(model.profile.pin, PIN_A);
  assert.equal(model.profile.pinNext, '');
  assert.equal(pinUpdates.length, 0);

  // 2. Soak: stage PIN_B
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_A, fp_next: PIN_B }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_A);
  assert.equal(model.profile.pinNext, PIN_B);
  assert.deepEqual(pinUpdates.at(-1), { p: PIN_A, pn: PIN_B });

  // 3. Malformed non-empty fp_next (string and non-string) leaves staged PIN_B untouched
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_A, fp_next: 'not-valid' }));
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_A, fp_next: 42 }));
  assert.equal(model.profile.pin, PIN_A);
  assert.equal(model.profile.pinNext, PIN_B);

  // 4. Cutover: promote PIN_B -> pin and clear pinNext
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_B }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_B);
  assert.equal(model.profile.pinNext, '');
  assert.deepEqual(pinUpdates.at(-1), { p: PIN_B, pn: '' });

  // 5. Verify persisted JSON carries rotated primary pin, cleared pinNext, and retained viaPinNexts
  const stored = JSON.parse(await model.local.get('profiles'));
  assert.equal(stored.profiles[0].pin, PIN_B);
  assert.equal(stored.profiles[0].pinNext, '');
  assert.equal(stored.profiles[0].viaPinNexts['https://relay-1.example.com:18662/'], VIA_PIN_1_NEXT);

  // 6. Real reload via ClientModel.initialize() normalizes self-equal pinNext and drops malformed (under valid primary relay key), self-equal, and orphan viaPinNexts
  const relay2Url = 'https://relay-2.example.com:18662/';
  const relay3Url = 'https://relay-3.example.com:18662/';
  const reloaded = new ClientModel(model.local);
  t.after(() => stopClientTimers(reloaded));
  reloaded.local.open = async () => {};
  reloaded.connection.foreground = false;
  await reloaded.local.put('profiles', JSON.stringify({
    active: HUB_ID,
    profiles: [{
      ...stored.profiles[0],
      pinNext: PIN_B, // duplicate of pin -> initialize() must clear to ''
      viaAddresses: ['https://relay-1.example.com:18662/', relay2Url, relay3Url],
      viaPins: {
        'https://relay-1.example.com:18662/': VIA_PIN_1,
        [relay2Url]: VIA_PIN_2, // valid primary relay pin paired with malformed staged pin below
        [relay3Url]: VIA_PIN_3  // valid primary relay pin paired with self-equal staged pin below
      },
      viaPinNexts: {
        'https://relay-1.example.com:18662/': VIA_PIN_1_NEXT,
        [relay2Url]: 'B'.repeat(43), // malformed non-canonical trailing bits under VALID primary key
        [relay3Url]: VIA_PIN_3,      // self-equal under VALID primary key
        'https://orphan.example.com/': PIN_C
      }
    }]
  }));
  await reloaded.initialize({});
  assert.equal(reloaded.profiles.length, 1);
  assert.equal(reloaded.profile.pin, PIN_B);
  assert.equal(reloaded.profile.pinNext, '');
  assert.deepEqual(reloaded.profile.viaPins, {
    'https://relay-1.example.com:18662/': VIA_PIN_1,
    [relay2Url]: VIA_PIN_2,
    [relay3Url]: VIA_PIN_3
  });
  assert.deepEqual(reloaded.profile.viaPinNexts, { 'https://relay-1.example.com:18662/': VIA_PIN_1_NEXT });

  // 7. Authenticated HTTPS relay (`activeRouteVia = true`): forwarded center `hello` DOES persist center
  //    `pin`/`pinNext` rotation (docs/server/mesh.md:102) while NEVER clobbering the live relay transport's
  //    pin set or `viaPins`/`viaPinNexts`.
  const beforeViaUpdates = pinUpdates.length;
  model.activeUrl = 'https://relay-1.example.com:18662/';
  model.activeRouteVia = true;
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_B, fp_next: PIN_C }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_B);
  assert.equal(model.profile.pinNext, PIN_C);
  assert.equal(model.profile.viaPins['https://relay-1.example.com:18662/'], VIA_PIN_1);
  assert.equal(model.profile.viaPinNexts['https://relay-1.example.com:18662/'], VIA_PIN_1_NEXT);
  assert.equal(pinUpdates.length, beforeViaUpdates, 'relay transport pin set must not be overwritten with center pins');
  const storedAfterVia = JSON.parse(await model.local.get('profiles'));
  assert.equal(storedAfterVia.profiles[0].pin, PIN_B);
  assert.equal(storedAfterVia.profiles[0].pinNext, PIN_C);
});

test('P1 #1: plaintext LAN http:// hello and stale scope/demo hellos never mutate or persist profile pins', async t => {
  const { model, pinUpdates } = createModel(t);
  model.activeUrl = 'http://192.168.1.10:18660/';
  await model.saveProfiles();

  // Plaintext LAN HTTP route MUST NOT accept fp_next staging or rotation.
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_A, fp_next: PIN_B }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_A);
  assert.equal(model.profile.pinNext, '');
  assert.equal(pinUpdates.length, 0);
  const storedAfterHttp = JSON.parse(await model.local.get('profiles'));
  assert.equal(storedAfterHttp.profiles[0].pin, PIN_A);
  assert.equal(storedAfterHttp.profiles[0].pinNext, '');

  // Demo mode MUST NOT accept pin rotation even on https://.
  model.activeUrl = 'https://192.0.2.10:18662/';
  model.demo = true;
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_A, fp_next: PIN_B }));
  assert.equal(model.profile.pinNext, '');
  assert.equal(pinUpdates.length, 0);
  model.demo = false;

  // Stale helloScope guard: directly invoking applyPinRotationAnnouncement with mismatched helloScope refuses mutation.
  model.connected = true;
  model.connection.helloHub = HUB_ID;
  model.connection.helloGeneration = model.connectionGeneration();
  model.connection.helloScope = 'stale-other-scope';
  model.connection.applyPinRotationAnnouncement({ fp: PIN_A, fp_next: PIN_B });
  assert.equal(model.profile.pinNext, '');
  assert.equal(pinUpdates.length, 0);
});

test('P1 #2: SSH lease owner pin adopts hello pin promotion cleanly, and falls back to controlled reconnect if unadoptable', async t => {
  // Load real SshTunnel class (including SshOwner & adoptRotatedPin) without requiring native libpersona_ssh.so.
  const sshSrc = readFileSync(new URL('../entry/src/main/ets/models/SshTunnel.ets', import.meta.url), 'utf8')
    .replace(/^import [^;]+;\n/gm, '')
    .replace(/^export /gm, '')
    .replace(/@ObservedV2\s*|@Trace\s+/g, '');
  const { SshTunnel, SshProxyLease } = new Function(
    'nativeSsh', 'url', 'util', 'netConnection', 'SshCredentialVault', 'SshDeviceIdentity',
    stripTypeScriptTypes(sshSrc, { mode: 'transform' }) + '\nreturn { SshTunnel, SshProxyLease };'
  )(
    { isOpen: () => true, close: async () => {} },
    { URL: { parseURL: v => new URL(v) } },
    { generateRandomUUID: () => 'ssh-id-1' },
    {},
    class { allow() {} },
    {}
  );

  // Case A: Real SshTunnel + active SshProxyLease stays current across hello pin promotion and sends client hello.
  const { model, pinUpdates } = createModel(t);
  model.profile.pin = PIN_A;
  model.profile.pinNext = PIN_B;
  model.profile.baseUrl = 'https://hub.example.com/'; // reverse-proxy URL with SSH proxy -> activeRouteProxied=true
  model.activeUrl = 'https://hub.example.com/';
  model.connection.activeRouteProxied = true;

  const tunnel = new SshTunnel();
  tunnel.initialize({});
  model.loadView = async () => '';
  model.viewRevision = () => 1;
  model.pairingRevision = () => 1;
  await tunnel.bind(model, () => true);
  const lease = new SshProxyLease({ id: 'lease-1', host: '127.0.0.1', port: 4444, username: 'u', password: 'p' }, () => tunnel.owner.current());
  tunnel.lease = lease;
  model.ssh = tunnel;

  let clientHelloSent = 0;
  let leaseAliveAtHello = false;
  model.repository.transport.hello = () => {
    leaseAliveAtHello = lease.isCurrent();
    clientHelloSent++;
    return leaseAliveAtHello;
  };
  assert.equal(lease.isCurrent(), true);

  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_B, fp_next: '' }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_B);
  assert.equal(model.profile.pinNext, '');
  assert.equal(lease.isCurrent(), true, 'SSH lease must stay current after authenticated pin promotion');
  assert.equal(leaseAliveAtHello, true, 'SSH lease must already be reconciled before transport.hello() sends');
  assert.equal(clientHelloSent, 1);
  assert.deepEqual(pinUpdates.at(-1), { p: PIN_B, pn: '' });

  // Negative checks on adoptRotatedPin: rejects bad pin, wrong previousPin, or mismatched client pin.
  assert.equal(tunnel.adoptRotatedPin(PIN_B, 'B'.repeat(43)), false);
  assert.equal(tunnel.adoptRotatedPin(PIN_A, PIN_C), false);
  assert.equal(tunnel.adoptRotatedPin(PIN_B, PIN_C), false);

  // Case B: If SSH owner cannot adopt the promoted pin on an SSH-proxied route, trigger controlled reconnect instead of broken hello.
  const { model: model2 } = createModel(t);
  model2.profile.pin = PIN_A;
  model2.profile.pinNext = PIN_B;
  model2.connection.activeRouteProxied = true;
  model2.ssh = { adoptRotatedPin: () => false, stop() {} };
  const reconnectReasons = [];
  model2.connection.reconnectNow = reason => reconnectReasons.push(reason);
  let brokenHelloSent = 0;
  model2.repository.transport.hello = () => { brokenHelloSent++; return true; };

  model2.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_B, fp_next: '' }));
  await new Promise(r => setImmediate(r));
  assert.equal(model2.profile.pin, PIN_B);
  assert.deepEqual(reconnectReasons, ['route']);
  assert.equal(brokenHelloSent, 0);

  // Case C: SSH watchDirect recovery probes MUST rebuild route candidates from rotated profile (B/C), never stale pre-rotation A/B.
  const { model: sshModel } = createModel(t);
  const sshProfile = new HubProfile(HUB_ID, 'SshFallback', 'https://192.0.2.10:18662/');
  sshProfile.hubId = HUB_ID;
  sshProfile.manager = 'work';
  sshProfile.pin = PIN_A;
  sshProfile.pinNext = PIN_B;
  sshProfile.tlsPort = 18662;
  sshProfile.addresses = ['https://192.0.2.11:18662/'];
  sshModel.profile = sshProfile;
  sshModel.profiles = [sshProfile];
  sshModel.vault = { get: async () => 'ssh-tok' };

  let watchProbe = null;
  const lease3 = { id: 'lease-3', host: '127.0.0.1', port: 4444, username: 'u', password: 'p', isCurrent: () => true };
  sshModel.ssh = {
    configuration: { enabled: true, routePolicy: 'fallback' },
    async bind() {},
    async acquire() { return lease3; },
    watchDirect(check) { watchProbe = check; },
    adoptRotatedPin() { return true; },
    stop() {}
  };
  const prevPairingAddr = globalThis.clientPairingAddress;
  const prevReq = globalThis.clientTestRequest;
  let probeRound = 0;
  globalThis.clientPairingAddress = async (primary) => {
    if (probeRound++ === 0) throw new Error('offline');
    return primary;
  };
  globalThis.clientTestRequest = async () => JSON.stringify({ default: 'work', managers: [{ id: 'work' }] });
  const origConnectSocket = sshModel.connection.host.connectHubSocket;
  sshModel.connection.host.connectHubSocket = async (transport) => {
    sshModel.connection.liveSocket = transport;
    return true;
  };
  const { Pairing: HostPairing } = await import('client-boundary:../platform/Pairing');
  const origSelectRoutes = HostPairing.selectRoutes;
  const observedCandidatePins = [];
  HostPairing.selectRoutes = async (candidates, hubId, manual, admit) => {
    observedCandidatePins.push(candidates.map(c => ({ url: c.url, pin: c.pin, pinNext: c.pinNext })));
    return origSelectRoutes(candidates, hubId, manual, admit);
  };
  t.after(() => {
    globalThis.clientPairingAddress = prevPairingAddr;
    globalThis.clientTestRequest = prevReq;
    sshModel.connection.host.connectHubSocket = origConnectSocket;
    HostPairing.selectRoutes = origSelectRoutes;
  });

  await sshModel.selectProfile(sshProfile, true);
  assert.ok(watchProbe, 'fallback SSH lease must register watchDirect probe');
  // Keep the real repository/routeSocket created by selectProfile so ownsRoute() stays true across hello rotation.
  sshModel.repository.transport.hello = () => true;
  sshModel.repository.transport.updatePinSet = () => {};
  sshModel.connection.liveSocket = sshModel.repository.transport;

  // Initial direct attempt (before SSH fallback) saw pre-rotation A/B.
  assert.deepEqual(observedCandidatePins[0], [
    { url: 'https://192.0.2.10:18662/', pin: PIN_A, pinNext: PIN_B },
    { url: 'https://192.0.2.11:18662/', pin: PIN_A, pinNext: PIN_B }
  ]);

  // Authenticated hello over active SSH route promotes A/B -> B/C.
  sshModel.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_B, fp_next: PIN_C }));
  await new Promise(r => setImmediate(r));
  assert.equal(sshModel.profile.pin, PIN_B);
  assert.equal(sshModel.profile.pinNext, PIN_C);

  // Subsequent SSH watchDirect recovery probe MUST rebuild candidates with fresh B/C (never stale A/B).
  const recoveredUrl = await watchProbe();
  assert.equal(recoveredUrl, 'https://192.0.2.10:18662/');
  assert.deepEqual(observedCandidatePins.at(-1), [
    { url: 'https://192.0.2.10:18662/', pin: PIN_B, pinNext: PIN_C },
    { url: 'https://192.0.2.11:18662/', pin: PIN_B, pinNext: PIN_C }
  ]);
});

test('P1 #3: credentials_require_https pauses reconnect cleanly including synchronous roster transport construction and failure()', async t => {
  const { model } = createModel(t);
  model.connected = false;
  model.reconnectPaused = false;
  model.connectionFailure(new Error('credentials_require_https'));
  assert.equal(model.error, 'credentials_require_https');
  assert.equal(model.reconnectPaused, true);
  assert.equal(model.reconnectTimer, -1);

  // Neither scheduleReconnect nor network handover event may restart reconnect loop
  model.scheduleReconnect();
  assert.equal(model.reconnectTimer, -1);
  model.handleNetworkResilienceEvent('available', true, true, false, 'wifi');
  assert.equal(model.reconnectTimer, -1);
  assert.equal(model.error, 'credentials_require_https');

  // Reconnect rejection path failure(credentials_require_https) must preserve pause instead of collapsing to 'failed'
  model.error = '';
  model.reconnectPaused = false;
  model.connection.failure(new Error('credentials_require_https'));
  assert.equal(model.error, 'credentials_require_https');
  assert.equal(model.reconnectPaused, true);
  assert.equal(model.reconnectTimer, -1);

  // Synchronous throw during roster HubTransport construction inside selectProfile/connectProfile must be caught & paused
  // on BOTH single-candidate AND automatic multi-candidate routes (must never defer to 'offline' + scheduleReconnect).
  for (const alternates of [[], ['https://alt.example.com:18662/']]) {
    const { model: dialModel } = createModel(t);
    const httpProfile = new HubProfile(HUB_ID, 'PublicHTTP', 'http://hub.example.com/');
    httpProfile.hubId = HUB_ID;
    httpProfile.manager = 'work';
    httpProfile.pin = PIN_A;
    httpProfile.addresses = alternates;
    httpProfile.manualAddressOrder = false;
    dialModel.profile = httpProfile;
    dialModel.profiles = [httpProfile];
    dialModel.vault = { get: async () => 'tok-non-lan' };
    const prevTransports = globalThis.clientTestTransports;
    const prevPairingAddr = globalThis.clientPairingAddress;
    globalThis.clientPairingAddress = async () => 'http://hub.example.com/';
    globalThis.clientTestTransports = {
      push(cfg) {
        if (cfg.baseUrl.startsWith('http://') && cfg.token) throw new Error('credentials_require_https');
      }
    };
    try {
      await dialModel.selectProfile(httpProfile, true);
    } finally {
      globalThis.clientTestTransports = prevTransports;
      globalThis.clientPairingAddress = prevPairingAddr;
    }
    assert.equal(dialModel.error, 'credentials_require_https', `alternates=${alternates.length}`);
    assert.equal(dialModel.reconnectPaused, true, `alternates=${alternates.length}`);
    assert.equal(dialModel.reconnectTimer, -1, `alternates=${alternates.length}`);
  }
});

test('P1 #5 & #6: HeadlessHubService normalizes reloaded pins, propagates relay pin/pinNext, and aborts roster probe on lost ownership', async () => {
  const { fixture, HeadlessHubService, HubTransport, Pairing } = await import('./xiaoyi-runtime-fixture.mjs');
  const { hub, store } = fixture();
  const relayUrl = 'https://relay-1.example.com:18662/';
  const relayMalformedUrl = 'https://relay-2.example.com:18662/';
  const relaySelfEqUrl = 'https://relay-3.example.com:18662/';

  store.set('profiles', JSON.stringify({
    active: HUB_ID,
    profiles: [{
      id: HUB_ID,
      hubId: HUB_ID,
      name: 'Primary',
      baseUrl: 'https://192.0.2.10:18662/',
      manager: '',
      pin: PIN_A,
      pinNext: PIN_A, // duplicate -> parseProfiles must normalize to ''
      tlsPort: 18662,
      viaAddresses: [relayUrl, relayMalformedUrl, relaySelfEqUrl],
      viaPins: {
        [relayUrl]: VIA_PIN_1,
        [relayMalformedUrl]: VIA_PIN_2, // valid primary relay key with malformed staged pin below
        [relaySelfEqUrl]: VIA_PIN_3     // valid primary relay key with self-equal staged pin below
      },
      viaPinNexts: {
        [relayUrl]: VIA_PIN_1_NEXT,
        [relayMalformedUrl]: 'B'.repeat(43), // malformed non-canonical staged pin under VALID primary key
        [relaySelfEqUrl]: VIA_PIN_3,         // self-equal staged pin under VALID primary key
        'https://orphan.example.com/': PIN_C
      }
    }]
  }));
  Object.assign(hub.vault, { async get() { return 'headless-tok'; } });

  // 1. Reload normalization & relay pin/pinNext propagation through Pairing.reachableRoute into roster probe and active transport.
  const routeCalls = [];
  HubTransport.created = [];
  HubTransport.requests = [];
  HubTransport.roster = { default: 'work', managers: [{ id: 'work' }] };
  Pairing.onReachableRoute = async (baseUrl, alts, via, hubId, pin, admit, _access, _reqCheck, _manual, tlsPort, viaPins, pinNext, viaPinNexts) => {
    routeCalls.push({ baseUrl, via, hubId, pin, tlsPort, viaPins, pinNext, viaPinNexts, admitted: admit() });
    return { url: relayUrl, isVia: true, pin: VIA_PIN_1, pinNext: VIA_PIN_1_NEXT };
  };

  try {
    const conn = await HeadlessHubService.prototype.openConnection.call(hub, HUB_ID);
    assert.equal(conn.profile.pin, PIN_A);
    assert.equal(conn.profile.pinNext, '');
    assert.deepEqual(conn.profile.viaPins, {
      [relayUrl]: VIA_PIN_1,
      [relayMalformedUrl]: VIA_PIN_2,
      [relaySelfEqUrl]: VIA_PIN_3
    });
    assert.deepEqual(conn.profile.viaPinNexts, { [relayUrl]: VIA_PIN_1_NEXT });
    assert.equal(routeCalls.length, 1);
    assert.equal(routeCalls[0].admitted, true);
    assert.equal(routeCalls[0].pin, PIN_A);
    assert.equal(routeCalls[0].pinNext, '');
    assert.deepEqual(routeCalls[0].viaPinNexts, { [relayUrl]: VIA_PIN_1_NEXT });
    // Both roster probe and final HubTransport received the winning relay's pin & pinNext.
    assert.equal(HubTransport.created.length, 2);
    for (const cfg of HubTransport.created) {
      assert.equal(cfg.baseUrl, relayUrl);
      assert.equal(cfg.activeIsVia, true);
      assert.equal(cfg.pin, VIA_PIN_1);
      assert.equal(cfg.pinNext, VIA_PIN_1_NEXT);
    }

    // 2. P1 #5: Lost ownership during Pairing.reachableRoute (`request_updated`) MUST abort and NEVER probe /api/v1/managers on old primary.
    HubTransport.created = [];
    HubTransport.requests = [];
    Pairing.onReachableRoute = async (_baseUrl, _alts, _via, _hubId, _pin, admit) => {
      store.set('selection_epoch', '99');
      assert.equal(admit(), false);
      throw new Error('request_updated');
    };
    await assert.rejects(
      HeadlessHubService.prototype.openConnection.call(hub, HUB_ID),
      err => err.code === 'xiaoyi_auth_expired'
    );
    assert.equal(HubTransport.requests.length, 0, 'lost ownership must not issue authenticated /api/v1/managers roster probe');

    // 3. P1 #5: Even when route selection throws a generic offline error after ownership switched, checkSnapshotOwner blocks fallback probe.
    store.set('selection_epoch', '100');
    Pairing.onReachableRoute = async () => {
      store.set('selection_epoch', '101');
      throw new Error('offline');
    };
    await assert.rejects(
      HeadlessHubService.prototype.openConnection.call(hub, HUB_ID),
      err => err.code === 'xiaoyi_auth_expired'
    );
    assert.equal(HubTransport.requests.length, 0, 'generic route error after lost ownership must not fall through to old primary roster probe');
  } finally {
    Pairing.onReachableRoute = undefined;
    HubTransport.created = undefined;
    HubTransport.requests = undefined;
  }
});

test('ma-review P1: helloFeaturesList advertises endpoints and live endpoints events rotate TLS pins safely', async t => {
  const { model, pinUpdates } = createModel(t);
  await model.saveProfiles();

  // 1. client_hello features list MUST advertise 'endpoints' (with or without notify).
  assert.equal(model.helloFeaturesList(true).includes('endpoints'), true);
  assert.equal(model.helloFeaturesList(false).includes('endpoints'), true);

  let advertisedFeatures = [];
  model.repository.transport.hello = (features) => {
    advertisedFeatures = features.slice();
    return true;
  };

  // 2. endpoints event BEFORE authenticated hello MUST be ignored (no mutation, no persist).
  model.event(JSON.stringify({
    type: 'endpoints',
    endpoints: [{ url: 'https://192.0.2.10:18662', kind: 'ipv4', port: 18662, scheme: 'https' }],
    fp: PIN_A,
    fp_next: PIN_B
  }));
  assert.equal(model.profile.pin, PIN_A);
  assert.equal(model.profile.pinNext, '');
  assert.equal(pinUpdates.length, 0);

  // 3. Authenticate the long-lived HTTPS session with initial hello (no rotation staged yet).
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_A }));
  await new Promise(r => setImmediate(r));
  assert.equal(advertisedFeatures.includes('endpoints'), true);
  assert.equal(model.profile.pin, PIN_A);
  assert.equal(model.profile.pinNext, '');

  // 4. Live prepare via `endpoints` event: stages PIN_B on profile, live transport, route candidates, and persisted storage.
  model.event(JSON.stringify({
    type: 'endpoints',
    endpoints: [{ url: 'https://192.0.2.10:18662', kind: 'ipv4', port: 18662, scheme: 'https' }],
    fp: PIN_A,
    fp_next: PIN_B
  }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_A);
  assert.equal(model.profile.pinNext, PIN_B);
  assert.deepEqual(pinUpdates.at(-1), { p: PIN_A, pn: PIN_B });
  const persistedPrepared = JSON.parse(await model.local.get('profiles'));
  assert.equal(persistedPrepared.profiles[0].pin, PIN_A);
  assert.equal(persistedPrepared.profiles[0].pinNext, PIN_B);

  // 5. Malformed / unknown MITM `endpoints` frames must leave staged PIN_B intact.
  const updatesBeforeBad = pinUpdates.length;
  model.event(JSON.stringify({ type: 'endpoints', endpoints: [], fp: PIN_C, fp_next: '' }));
  model.event(JSON.stringify({ type: 'endpoints', endpoints: [], fp: PIN_A, fp_next: 'not-valid' }));
  model.event(JSON.stringify({ type: 'endpoints', endpoints: [], fp: PIN_A, fp_next: 99 }));
  assert.equal(model.profile.pin, PIN_A);
  assert.equal(model.profile.pinNext, PIN_B);
  assert.equal(pinUpdates.length, updatesBeforeBad);

  // 6. Live commit via `endpoints` event (`fp_next` omitted): promotes PIN_B -> pin, clears pinNext, reconciles SSH & transport.
  const adopted = [];
  model.connection.activeRouteProxied = true;
  model.ssh = {
    adoptRotatedPin(prev, next) { adopted.push({ prev, next }); return true; },
    stop() {}
  };
  model.event(JSON.stringify({
    type: 'endpoints',
    endpoints: [{ url: 'https://192.0.2.10:18662', kind: 'ipv4', port: 18662, scheme: 'https' }],
    fp: PIN_B
  }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_B);
  assert.equal(model.profile.pinNext, '');
  assert.deepEqual(adopted, [{ prev: PIN_A, next: PIN_B }]);
  assert.deepEqual(pinUpdates.at(-1), { p: PIN_B, pn: '' });
  const directCandidate = model.connection.routeCandidates(model.profile)[0];
  assert.equal(directCandidate.pin, PIN_B);
  assert.equal(directCandidate.pinNext, '');
  const persistedCommitted = JSON.parse(await model.local.get('profiles'));
  assert.equal(persistedCommitted.profiles[0].pin, PIN_B);
  assert.equal(persistedCommitted.profiles[0].pinNext, '');

  // 7. Live abort via `endpoints` event: stage PIN_C then abort (fp_next omitted) clears pinNext.
  model.connection.activeRouteProxied = false;
  model.event(JSON.stringify({ type: 'endpoints', endpoints: [], fp: PIN_B, fp_next: PIN_C }));
  assert.equal(model.profile.pinNext, PIN_C);
  model.event(JSON.stringify({ type: 'endpoints', endpoints: [], fp: PIN_B }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_B);
  assert.equal(model.profile.pinNext, '');
  assert.deepEqual(pinUpdates.at(-1), { p: PIN_B, pn: '' });

  // 8. Plaintext `http://` (direct or via) and demo mode MUST reject center pin rotation via `endpoints`;
  //    authenticated HTTPS relay (`activeRouteVia = true`) MUST persist center `prepare` + `commit` without
  //    calling `transport.updatePinSet` with center pins or touching `viaPins`/`viaPinNexts`.
  const updatesBeforeBlocked = pinUpdates.length;
  model.activeUrl = 'http://192.168.1.10:18660/';
  model.event(JSON.stringify({ type: 'endpoints', endpoints: [], fp: PIN_B, fp_next: PIN_C }));
  assert.equal(model.profile.pinNext, '');

  model.activeRouteVia = true;
  model.event(JSON.stringify({ type: 'endpoints', endpoints: [], fp: PIN_B, fp_next: PIN_C }));
  assert.equal(model.profile.pinNext, '', 'plaintext http:// relay must still fail closed');
  model.activeRouteVia = false;

  model.activeUrl = 'https://192.0.2.10:18662/';
  model.demo = true;
  model.event(JSON.stringify({ type: 'endpoints', endpoints: [], fp: PIN_B, fp_next: PIN_C }));
  assert.equal(model.profile.pinNext, '');
  model.demo = false;

  model.activeUrl = 'https://relay-1.example.com:18662/';
  model.activeRouteVia = true;
  model.event(JSON.stringify({ type: 'endpoints', endpoints: [], fp: PIN_B, fp_next: PIN_C }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_B);
  assert.equal(model.profile.pinNext, PIN_C);
  assert.equal(pinUpdates.length, updatesBeforeBlocked, 'relay transport must not receive center prepare pins');

  model.event(JSON.stringify({ type: 'endpoints', endpoints: [], fp: PIN_C }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_C);
  assert.equal(model.profile.pinNext, '');
  assert.equal(model.profile.viaPins['https://relay-1.example.com:18662/'], VIA_PIN_1);
  assert.equal(model.profile.viaPinNexts['https://relay-1.example.com:18662/'], VIA_PIN_1_NEXT);
  assert.equal(pinUpdates.length, updatesBeforeBlocked, 'relay transport must not receive center commit pins');
  assert.equal(model.connection.routeCandidates(model.profile)[0].pin, PIN_C);
  const persistedViaCenterCommit = JSON.parse(await model.local.get('profiles'));
  assert.equal(persistedViaCenterCommit.profiles[0].pin, PIN_C);
  assert.equal(persistedViaCenterCommit.profiles[0].pinNext, '');

  // 9. Unadoptable SSH promotion on `endpoints` triggers controlled reconnect('route').
  const { model: sshFallbackModel } = createModel(t);
  sshFallbackModel.profile.pin = PIN_A;
  sshFallbackModel.profile.pinNext = PIN_B;
  sshFallbackModel.connection.activeRouteProxied = true;
  sshFallbackModel.ssh = { adoptRotatedPin: () => false, stop() {} };
  const reasons = [];
  sshFallbackModel.connection.reconnectNow = reason => reasons.push(reason);
  sshFallbackModel.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_A, fp_next: PIN_B }));
  sshFallbackModel.event(JSON.stringify({ type: 'endpoints', endpoints: [], fp: PIN_B }));
  assert.equal(sshFallbackModel.profile.pin, PIN_B);
  assert.equal(sshFallbackModel.profile.pinNext, '');
  assert.deepEqual(reasons, ['route']);
});

test('ma-review P2: hello.mesh.hubs[] advances relay viaPins/viaPinNexts across A->B->C cutover safely', async t => {
  const relay1Url = 'https://relay-1.example.com:18662/';
  const relay1IpUrl = 'https://203.0.113.10:18662/';
  const relay2Url = 'https://relay-2.example.com:18662/';
  const relayProxyUrl = 'https://relay-proxy.example.com/';

  const { model, pinUpdates } = createModel(t);
  model.profile.viaAddresses = [relay1Url, relay1IpUrl, relay2Url, relayProxyUrl];
  model.profile.viaPins = {
    [relay1Url]: VIA_PIN_1,
    [relay1IpUrl]: VIA_PIN_1,
    [relay2Url]: VIA_PIN_2
  };
  model.profile.viaPinNexts = {
    [relay1Url]: VIA_PIN_1_NEXT,
    [relay1IpUrl]: VIA_PIN_1_NEXT
  };
  await model.saveProfiles();

  // 1. Plaintext LAN http:// hello MUST NOT advance relay pins.
  model.activeUrl = 'http://192.168.1.10:18660/';
  model.event(JSON.stringify({
    type: 'hello',
    hub_id: HUB_ID,
    mesh: {
      hubs: [{
        hub_id: 'relay-hub-1',
        center: false,
        online: true,
        endpoints: ['https://relay-1.example.com:18662'],
        tls_port: 18662,
        fp: VIA_PIN_1_NEXT,
        fp_next: VIA_PIN_3
      }]
    }
  }));
  assert.equal(model.profile.viaPins[relay1Url], VIA_PIN_1);
  assert.equal(model.profile.viaPinNexts[relay1Url], VIA_PIN_1_NEXT);

  // 2. Authenticated relay session (`activeRouteVia = true` on relay-1 after A->B cutover):
  //    `hello.mesh.hubs[]` promotes relay-1 A/B -> B/C on BOTH endpoints, updates live relay transport,
  //    ignores center/empty-hub-id/MITM/malformed entries, and never pins reverse-proxied relayProxyUrl.
  model.activeUrl = relay1Url;
  model.activeRouteVia = true;
  model.event(JSON.stringify({
    type: 'hello',
    hub_id: HUB_ID,
    fp: PIN_A,
    mesh: {
      hubs: [
        // Center hub entry must be ignored even if endpoints overlap
        { hub_id: HUB_ID, center: true, self: true, endpoints: ['https://relay-1.example.com:18662'], tls_port: 18662, fp: PIN_C },
        // Missing hub_id must be ignored
        { hub_id: '', center: false, endpoints: ['https://relay-2.example.com:18662'], tls_port: 18662, fp: VIA_PIN_2, fp_next: VIA_PIN_3 },
        // Legitimate relay-1 rotation: promotes VIA_PIN_1_NEXT (B) and stages VIA_PIN_3 (C), skipping plain http & reverse-proxy URLs
        {
          hub_id: 'relay-hub-1',
          center: false,
          online: true,
          endpoints: [
            'http://192.168.1.50:18660',
            'https://relay-proxy.example.com',
            'https://relay-1.example.com:18662',
            'https://203.0.113.10:18662'
          ],
          tls_port: 18662,
          fp: VIA_PIN_1_NEXT,
          fp_next: VIA_PIN_3
        },
        // Relay-2 with unknown MITM fp must be rejected
        {
          hub_id: 'relay-hub-2',
          center: false,
          online: true,
          endpoints: ['https://relay-2.example.com:18662'],
          tls_port: 18662,
          fp: PIN_C,
          fp_next: ''
        }
      ]
    }
  }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.viaPins[relay1Url], VIA_PIN_1_NEXT);
  assert.equal(model.profile.viaPinNexts[relay1Url], VIA_PIN_3);
  assert.equal(model.profile.viaPins[relay1IpUrl], VIA_PIN_1_NEXT);
  assert.equal(model.profile.viaPinNexts[relay1IpUrl], VIA_PIN_3);
  assert.equal(model.profile.viaPins[relay2Url], VIA_PIN_2);
  assert.equal(model.profile.viaPinNexts[relay2Url], undefined);
  assert.equal(model.profile.viaPins[relayProxyUrl], undefined, 'reverse-proxied relay must never gain a pin');
  assert.deepEqual(pinUpdates.at(-1), { p: VIA_PIN_1_NEXT, pn: VIA_PIN_3 });

  // Verify persisted profile carries promoted B and staged C for relay-1.
  const storedAfterStep1 = JSON.parse(await model.local.get('profiles'));
  assert.equal(storedAfterStep1.profiles[0].viaPins[relay1Url], VIA_PIN_1_NEXT);
  assert.equal(storedAfterStep1.profiles[0].viaPinNexts[relay1Url], VIA_PIN_3);

  // 3. On a subsequent `hello.mesh.hubs[]` (real server wire shape — `endpoints` has no `mesh` field):
  //    malformed / non-string fp_next for relay-1 preserves staged C while relay-2 still stages PIN_C cleanly,
  //    and overlapping conflicting hub claims fail closed.
  model.event(JSON.stringify({
    type: 'hello',
    hub_id: HUB_ID,
    fp: PIN_A,
    mesh: {
      hubs: [
        { hub_id: 'relay-hub-1', center: false, online: true, endpoints: [relay1Url], tls_port: 18662, fp: VIA_PIN_1_NEXT, fp_next: 12345 },
        { hub_id: 'relay-hub-2', center: false, online: true, endpoints: [relay2Url], tls_port: 18662, fp: VIA_PIN_2, fp_next: PIN_C }
      ]
    }
  }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.viaPins[relay1Url], VIA_PIN_1_NEXT);
  assert.equal(model.profile.viaPinNexts[relay1Url], VIA_PIN_3);
  assert.equal(model.profile.viaPins[relay2Url], VIA_PIN_2);
  assert.equal(model.profile.viaPinNexts[relay2Url], PIN_C);

  // 4. Second relay cutover (B -> C): promotes C into viaPins, clears viaPinNexts, updates live transport & routeCandidates.
  model.event(JSON.stringify({
    type: 'hello',
    hub_id: HUB_ID,
    fp: PIN_A,
    mesh: {
      hubs: [{
        hub_id: 'relay-hub-1',
        center: false,
        online: true,
        endpoints: ['https://relay-1.example.com:18662', 'https://203.0.113.10:18662'],
        tls_port: 18662,
        fp: VIA_PIN_3
      }]
    }
  }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.viaPins[relay1Url], VIA_PIN_3);
  assert.equal(model.profile.viaPinNexts[relay1Url], undefined);
  assert.equal(model.profile.viaPins[relay1IpUrl], VIA_PIN_3);
  assert.equal(model.profile.viaPinNexts[relay1IpUrl], undefined);
  assert.deepEqual(pinUpdates.at(-1), { p: VIA_PIN_3, pn: '' });

  const candidates = model.connection.routeCandidates(model.profile);
  const relay1Candidate = candidates.find(c => c.url === relay1Url);
  assert.equal(relay1Candidate.isVia, true);
  assert.equal(relay1Candidate.pin, VIA_PIN_3);
  assert.equal(relay1Candidate.pinNext, '');
});
