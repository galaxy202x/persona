import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('./') && !specifier.endsWith('.ts') && !specifier.endsWith('.ets') && !specifier.endsWith('.mjs') && context.parentURL?.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  }
});

const {
  buildMeshRouteCandidates,
  candidateTlsPin,
  parsePairingLink,
  pinAppliesToUrl,
  upgradeBaseUrlWithTlsPort
} = await import('../entry/src/main/ets/core/MeshPairing.ts');
const { agentRowPreview, plainPreview } = await import('../entry/src/main/ets/core/AgentRowPreview.ts');
const { buildQuickCommandGroups } = await import('../entry/src/main/ets/core/QuickCommandPalette.ts');
const { planWidePairingReconciliation } = await import('../entry/src/main/ets/core/ShellRouteState.ts');

const PRIMARY_PIN = '71dmctsOeehBotB3dfA7hu5U9RqDaWkaZNB5KMCNLE8';
const NEXT_PIN = '82emdutPffiCpuC4egB8iv6V0SrEbXlbZOC6LNDOMF8';
const VIA_PIN = '93fnevuQggjDqvD5fhC9jw7W1TsFcYmcZPD7MOEPNG0';
const HUB_ID = 'b1a33139-db23-4902-b637-76dca6abd714';

test('reverse-proxied HTTPS pairing URL keeps port 443 and uses system CA trust even with tls= and fp=', () => {
  const link =
    `persona://pair?fp=${PRIMARY_PIN}&hub=${HUB_ID}&tls=18662&token=jp_testtoken123` +
    `&url=${encodeURIComponent('https://persona-access.warpgod.dev')}` +
    `&alt=${encodeURIComponent('https://192.168.1.10:18662')}`;

  const parsed = parsePairingLink(link);
  assert.equal(parsed.baseUrl, 'https://persona-access.warpgod.dev/');
  assert.equal(parsed.tlsPort, 18662);
  assert.equal(parsed.pin, PRIMARY_PIN);
  assert.deepEqual(parsed.alt, ['https://192.168.1.10:18662/']);

  // Reverse proxy hostname on :443 must NOT receive Hub self-signed SPKI pin
  assert.equal(pinAppliesToUrl('https://persona-access.warpgod.dev/', 18662, false), false);
  assert.equal(candidateTlsPin(PRIMARY_PIN, false, 'https://persona-access.warpgod.dev/', 18662), '');

  // Direct LAN IP / tlsPort MUST still receive Hub self-signed SPKI pin
  assert.equal(pinAppliesToUrl('https://192.168.1.10:18662/', 18662, false), true);
  assert.equal(candidateTlsPin(PRIMARY_PIN, false, 'https://192.168.1.10:18662/', 18662), PRIMARY_PIN);
  assert.equal(candidateTlsPin(PRIMARY_PIN, false, 'https://hub.example.com:18662/', 18662), PRIMARY_PIN);

  const candidates = buildMeshRouteCandidates(
    parsed.baseUrl,
    parsed.alt,
    parsed.via,
    parsed.pin,
    false,
    parsed.tlsPort,
    parsed.viaPins
  );
  assert.equal(candidates.length, 2);
  assert.equal(candidates[0].url, 'https://persona-access.warpgod.dev/');
  assert.equal(candidates[0].pin, '');
  assert.equal(candidates[1].url, 'https://192.168.1.10:18662/');
  assert.equal(candidates[1].pin, PRIMARY_PIN);
});

test('legacy HTTP pairing URL still upgrades to HTTPS on tlsPort and applies fp pin', () => {
  assert.equal(
    upgradeBaseUrlWithTlsPort('http://192.168.1.10:18660', '18662'),
    'https://192.168.1.10:18662/'
  );
  const link =
    `persona://pair?fp=${PRIMARY_PIN}&hub=${HUB_ID}&tls=18662&token=jp_legacy123` +
    `&url=${encodeURIComponent('http://primary.invalid:18660')}`;
  const parsed = parsePairingLink(link);
  assert.equal(parsed.baseUrl, 'https://primary.invalid:18662/');
  assert.equal(candidateTlsPin(parsed.pin, false, parsed.baseUrl, parsed.tlsPort), PRIMARY_PIN);
});

test('pairing parser accepts fp_next, via_fp, and via_fp_next and isolates member pins', () => {
  const link =
    `persona://pair?fp=${PRIMARY_PIN}&fp_next=${NEXT_PIN}&hub=${HUB_ID}&tls=18662&token=jp_mesh123` +
    `&url=${encodeURIComponent('https://persona-access.warpgod.dev')}` +
    `&via=${encodeURIComponent('https://member-proxy.example.com')}` +
    `&via=${encodeURIComponent('https://203.0.113.5:18662')}` +
    `&via_fp=` +
    `&via_fp=${VIA_PIN}` +
    `&via_fp_next=` +
    `&via_fp_next=${NEXT_PIN}`;

  const parsed = parsePairingLink(link);
  assert.equal(parsed.pinNext, NEXT_PIN);
  assert.equal(parsed.usesViaPairing, true);
  assert.deepEqual(parsed.via, ['https://member-proxy.example.com/', 'https://203.0.113.5:18662/']);
  assert.equal(parsed.viaPins['https://member-proxy.example.com/'], undefined);
  assert.equal(parsed.viaPins['https://203.0.113.5:18662/'], VIA_PIN);
  assert.equal(parsed.viaPinNexts['https://member-proxy.example.com/'], undefined);
  assert.equal(parsed.viaPinNexts['https://203.0.113.5:18662/'], NEXT_PIN);

  const candidates = buildMeshRouteCandidates(
    parsed.baseUrl,
    parsed.alt,
    parsed.via,
    parsed.pin,
    false,
    parsed.tlsPort,
    parsed.viaPins,
    parsed.pinNext,
    parsed.viaPinNexts
  );
  assert.equal(candidates.length, 3);
  assert.equal(candidates[0].pin, ''); // reverse-proxied primary
  assert.equal(candidates[0].pinNext, '');
  assert.equal(candidates[1].isVia, true);
  assert.equal(candidates[1].pin, ''); // reverse-proxied member (empty via_fp)
  assert.equal(candidates[1].pinNext, '');
  assert.equal(candidates[2].isVia, true);
  assert.equal(candidates[2].pin, VIA_PIN); // direct-TLS member uses ONLY its own via_fp
  assert.equal(candidates[2].pinNext, NEXT_PIN); // and retains its own via_fp_next

  // Reject malformed via_fp or extra via_fp beyond via count
  assert.throws(() => parsePairingLink(
    `persona://pair?hub=${HUB_ID}&token=jp_bad&url=${encodeURIComponent('https://a.example.com')}&via=${encodeURIComponent('https://m.example.com')}&via_fp=not-43-chars`
  ), /invalid_pairing/);
  assert.throws(() => parsePairingLink(
    `persona://pair?hub=${HUB_ID}&token=jp_bad&url=${encodeURIComponent('https://a.example.com')}&via_fp=${VIA_PIN}`
  ), /invalid_pairing/);
});

test('phonePlaceAtRoot treats Overview (12) and Resources (8, 13) as root spaces', () => {
  const src = readFileSync(new URL('../entry/src/main/ets/models/PhoneNavigation.ets', import.meta.url), 'utf8');
  assert.ok(src.includes("'overview', 'resources_hub'"));
});

test('AgentRowPreview and QuickCommandPalette strip raw Markdown markers', () => {
  const words = (k) => k;
  assert.equal(
    agentRowPreview({ attention_reason: '已完成 **`internal-code-bench/test.go`** 合并' }, 'needs_you', false, 0, words),
    '已完成 internal-code-bench/test.go 合并'
  );
  assert.equal(
    agentRowPreview({ work: { phase: 'done', line: '**本轮交付已完成**，详见 `PR #123`' } }, 'idle', false, 0, words),
    '✓ 本轮交付已完成，详见 PR #123'
  );
  assert.equal(plainPreview('**Bold** and `code` with [link](https://example.com)'), 'Bold and code with link');

  const groups = buildQuickCommandGroups(
    '',
    [{ id: 's1', title: 'Implement **IRIS/1** `zero-copy` ref', subtitle: '**Done** in `core`', state: 'unread' }],
    {}
  );
  const agentItem = groups.flatMap(g => g.entries).find(i => i.id === 'agent:s1');
  assert.ok(agentItem);
  assert.equal(agentItem.title, 'Implement IRIS/1 zero-copy ref');
  assert.equal(agentItem.subtitle, 'Done in core');
});

test('Demo exit, tlsPort/viaPins persistence, scanner lifecycle, and refresh safeguards are wired cleanly', () => {
  const wireSrc = readFileSync(new URL('../entry/src/main/ets/models/Wire.ets', import.meta.url), 'utf8');
  assert.ok(wireSrc.includes('viaPins: Record<string, string> = {};'));
  assert.ok(wireSrc.includes('clone(manager?: string): HubProfile'));
  assert.ok(wireSrc.includes('static stringMap('));

  const ctrlSrc = readFileSync(new URL('../entry/src/main/ets/models/ClientConnectionController.ets', import.meta.url), 'utf8');
  assert.ok(ctrlSrc.includes("profile.viaPins = Wire.stringMap(item, 'viaPins')"));
  assert.ok(ctrlSrc.includes("'viaPins', 'hubId', 'pin', 'tlsPort'"));
  assert.ok(ctrlSrc.includes('profile.clone(managerId)'));
  assert.ok(ctrlSrc.includes('this.model.profile.clone(id)'));
  assert.ok(ctrlSrc.includes('saved.clone(manager)'));
  assert.ok(ctrlSrc.includes('this.model.profile.clone()'));
  assert.ok(ctrlSrc.includes('resetDisconnectedState(forDemo: boolean = false)'));

  const headlessSrc = readFileSync(new URL('../entry/src/main/ets/xiaoyi/HeadlessHubService.ets', import.meta.url), 'utf8');
  assert.ok(headlessSrc.includes("profile.tlsPort = Wire.number(item, 'tlsPort', 0)"));
  assert.ok(headlessSrc.includes("profile.viaPins = Wire.stringMap(item, 'viaPins')"));
  assert.ok(headlessSrc.includes('candidateTlsPin(profile.pin, false, profile.baseUrl, profile.tlsPort || 0)'));

  const modelSrc = readFileSync(new URL('../entry/src/main/ets/models/ClientModel.ets', import.meta.url), 'utf8');
  assert.ok(modelSrc.includes('private async exitDemo(): Promise<void>'));
  assert.ok(modelSrc.includes("this.demo && id === 'demo' ? this.exitDemo()"));
  assert.ok(modelSrc.includes("await this.saveProfiles(generation, '')"));
  assert.ok(modelSrc.includes('if (this.retired || generation !== this.generation) return;'));
  assert.ok(modelSrc.includes('this.demoTransition = transition;'));

  const helpersSrc = readFileSync(new URL('../entry/src/main/ets/pages/IndexRouteHelpers.ets', import.meta.url), 'utf8');
  assert.ok(helpersSrc.includes('await phonePairScanner.scanWithSystemUI(abilityCtx)'));
  assert.ok(!helpersSrc.includes('scanBarcode.startScanForResult('));

  const indexSrc = readFileSync(new URL('../entry/src/main/ets/pages/Index.ets', import.meta.url), 'utf8');
  assert.ok(indexSrc.includes("await this.model.forgetProfile('demo')"));
  assert.ok(indexSrc.includes("this.openSheet('connect', 'scan')"));

  const storeSrc = readFileSync(new URL('../entry/src/main/ets/models/ClientSessionStore.ets', import.meta.url), 'utf8');
  assert.match(storeSrc, /const minIntervalMs = this\.backgroundBurstCount >= 6 \? 5000 : this\.backgroundBurstCount >= 3 \? 2500 : 800;/);
  assert.ok(storeSrc.includes('shouldRefreshTodo'));
  assert.ok(storeSrc.includes('allowSnapshotWrite'));
  assert.ok(storeSrc.includes('if (shouldFetchRoster) this.rosterRefreshDirty = false;'));
  assert.ok(storeSrc.includes('lastArchiveIndexAt'));

  const feedSrc = readFileSync(new URL('../entry/src/main/ets/models/AssistantFeed.ets', import.meta.url), 'utf8');
  assert.ok(feedSrc.includes('scheduleEventRefresh('));
  assert.ok(feedSrc.includes('if (fromEvent && this.todosReady)'));

  const cardSrc = readFileSync(new URL('../entry/src/main/ets/components/AssistantApprovalCard.ets', import.meta.url), 'utf8');
  assert.ok(cardSrc.includes('reviewVerdictText('));
  assert.ok(cardSrc.includes("if (verdict === 'parked') return tr('todo_wait_kind_parked')"));
  assert.ok(cardSrc.includes('const cardsBySession=new Map<string,AgentDecisionCard[]>()'));
});

test('Pairing callbacks guard stale trust/cancel/catch mutations and clear scanAllowWide on throw', async () => {
  const helpersSrc = readFileSync(new URL('../entry/src/main/ets/pages/IndexRouteHelpers.ets', import.meta.url), 'utf8');
  const start = helpersSrc.indexOf('export function runIndexConfirmScannedPairing(');
  const end = helpersSrc.indexOf('export function indexPermissionChoiceTitle(');
  const code = stripTypeScriptTypes(helpersSrc.slice(start, end).replaceAll('export ', ''));
  const compile = (deps) => new Function(...Object.keys(deps), `${code}\nreturn { runIndexConfirmScannedPairing, runIndexChoosePairingPhoto, runIndexConnectPairing };`)(...Object.values(deps));

  // 1. Stale trust dialog callbacks & catch never mutate a reopened attempt.
  let dialog, rejectInspect, inspectCalled = 0;
  let verifying = false, cancels = 0, failures = 0, redeems = 0;
  let activeAttempt = true, sameSheet = true, scanning = false, scanRev = 0;
  const fns = compile({
    tr: k => k,
    canIUse: () => true,
    scanCore: { isDefaultScanSupported: () => true, ScanType: { QR_CODE: 1 } },
    phonePairScanner: { scanWithSystemUI: async () => 'persona://pair?url=https://hub.example' },
    photoAccessHelper: {}, detectBarcode: {}, hilog: { error() {} },
    isPairingAddress: () => true,
    classifyUnrecognizedPairQr: () => 'phone_pair_qr_unrecognized',
    Pairing: { parse: () => ({ initialAddress: 'https://hub.example', setCloudflareAccess() {} }), manual: () => ({ setCloudflareAccess() {} }) }
  });
  const baseHost = () => ({
    uiContext: { getHostContext: () => ({}), showAlertDialog: d => { dialog = d; } },
    model: { busy: false, error: '', connectionGeneration: () => 1, scope: () => 's', owns: () => true },
    pairSsh: {
      cancelAttempt: () => { cancels++; },
      prepare: () => ({ inspect: () => inspectCalled++ === 0
        ? Promise.resolve({ name: 'Hub', baseUrl: 'https://hub.example', hubId: 'h1' })
        : new Promise((_, rej) => { rejectInspect = rej; }) })
    },
    address: 'persona://pair?url=https://hub.example', pairCode: '', accessID: '', accessSecret: '',
    getScanning: () => scanning, setScanning: v => { scanning = v; },
    nextScanRevision: () => ++scanRev, getScanRevision: () => scanRev,
    getConfirmingScan: () => false, setConfirmingScan() {},
    setVerifyingTrust: v => { verifying = v; },
    setScanAllowWide() {},
    isPhotoActive: () => sameSheet, isScanActive: () => sameSheet,
    isConnectCurrent: () => activeAttempt,
    stillSamePairingRevision: () => sameSheet,
    onScannedConfirmed() {},
    redeemPairing: async () => { redeems++; },
    onPairFailure: () => { failures++; }
  });
  await fns.runIndexConnectPairing(baseHost());
  assert.equal(verifying, true);
  activeAttempt = false;
  sameSheet = false;
  dialog.cancel();
  dialog.primaryButton.action();
  dialog.secondaryButton.action();
  assert.equal(verifying, true);
  assert.equal(cancels, 0);
  assert.equal(redeems, 0);

  // Reconnect (same sheet open, stale connectionGeneration) still clears verifyingTrust without redeeming.
  sameSheet = true;
  dialog.secondaryButton.action();
  assert.equal(verifying, false);
  assert.equal(redeems, 0);
  verifying = true;
  dialog.cancel();
  assert.equal(verifying, false);
  assert.equal(cancels, 1);

  verifying = true;
  cancels = 0;
  activeAttempt = true;
  sameSheet = true;
  const inflight = fns.runIndexConnectPairing(baseHost());
  activeAttempt = false;
  sameSheet = false;
  rejectInspect(new Error('late_error'));
  await inflight;
  assert.equal(verifying, true);
  assert.equal(cancels, 0);
  assert.equal(failures, 0);

  // 2. scanAllowWide and scanning both reset even when nextScanRevision advances inside runIndexConfirmScannedPairing.
  const wideStates = [];
  const throwingFns = compile({
    tr: k => k,
    canIUse: () => true,
    scanCore: { isDefaultScanSupported: () => true, ScanType: { QR_CODE: 1 } },
    phonePairScanner: { scanWithSystemUI: async () => 'persona://pair?url=https://hub.example' },
    photoAccessHelper: {}, detectBarcode: {}, hilog: { error() {} },
    isPairingAddress: () => true,
    classifyUnrecognizedPairQr: () => 'phone_pair_qr_unrecognized',
    Pairing: { parse: () => { throw new Error('boom'); }, manual: () => ({}) }
  });
  sameSheet = true;
  const throwHost = baseHost();
  throwHost.setScanAllowWide = v => wideStates.push(v);
  throwHost.uiContext.showAlertDialog = () => { throw new Error('dialog_failed'); };
  await throwingFns.runIndexChoosePairingPhoto(throwHost, true, true);
  assert.deepEqual(wideStates, []);
  assert.equal(scanning, false);
  wideStates.length = 0;
  const dialogThrowFns = compile({
    tr: k => k,
    canIUse: () => true,
    scanCore: { isDefaultScanSupported: () => true, ScanType: { QR_CODE: 1 } },
    phonePairScanner: { scanWithSystemUI: async () => 'persona://pair?url=https://hub.example' },
    photoAccessHelper: {}, detectBarcode: {}, hilog: { error() {} },
    isPairingAddress: () => true,
    classifyUnrecognizedPairQr: () => 'phone_pair_qr_unrecognized',
    Pairing: { parse: () => ({ initialAddress: 'https://hub.example' }) }
  });
  let confirming = false;
  throwHost.getConfirmingScan = () => confirming;
  throwHost.setConfirmingScan = v => { confirming = v; };
  await dialogThrowFns.runIndexChoosePairingPhoto(throwHost, true, true);
  assert.deepEqual(wideStates, [true, false]);
  assert.equal(confirming, false);
  assert.equal(scanning, false);

  // 3. Index.ets pairingHost separates sameScope (dialogs/password) from sameAttempt (redeem/connect).
  const indexSrc = readFileSync(new URL('../entry/src/main/ets/pages/Index.ets', import.meta.url), 'utf8');
  assert.match(indexSrc, /private pairingHost\(\): IndexPairingHost \{\s*const model = this\.model, revision = this\.pairingRevision;\s*const generation = model\.connectionGeneration\(\), scope = model\.scope\(\);/);
  assert.match(indexSrc, /const sameScope = \(\): boolean => sameSheet\(\) && model\.scope\(\) === scope;/);
  assert.match(indexSrc, /isPasswordActive: \(addr: string\): boolean => sameScope\(\) && this\.pairByPassword && this\.address === addr,/);
  assert.match(indexSrc, /onClose: \(\) => \{\s*this\.pairingRevision\+\+; this\.scanRevision\+\+; phonePasswordLogin\.cancel\(\); this\.pairSsh\.cancelAttempt\(\);/);
  const previewSrc = readFileSync(new URL('../entry/src/main/ets/components/PhonePairPreview.ets', import.meta.url), 'utf8');
  assert.match(previewSrc, /if \(this\.lifetime !== lifetime\) return;\s*if \(this\.owner === owner\) this\.owner = 0;/);
});

test('Wave 6 wide-mode pairing fixes: photo QR allowWide try/finally, credentials_require_https expandAccess, and wide state reconciliation', async () => {
  const helpersSrc = readFileSync(new URL('../entry/src/main/ets/pages/IndexRouteHelpers.ets', import.meta.url), 'utf8');

  // 1. classifyIndexPairFailure expands Cloudflare Access on credentials_require_https iff Access credentials were supplied.
  const classifyStart = helpersSrc.indexOf('export interface PairFailureResolution {');
  const classifyEnd = helpersSrc.indexOf('export function resolveStarredRowForOpen(');
  const classifyCode = stripTypeScriptTypes(helpersSrc.slice(classifyStart, classifyEnd).replaceAll('export ', ''));
  const { classifyIndexPairFailure } = new Function('tr', `${classifyCode}\nreturn { classifyIndexPairFailure };`)(k => k);

  assert.deepEqual(
    classifyIndexPairFailure(new Error('credentials_require_https'), true),
    { diagnosticCode: 'credentials_require_https', errorKey: 'credentials_require_https', expandAccess: true }
  );
  assert.deepEqual(
    classifyIndexPairFailure(new Error('credentials_require_https'), false),
    { diagnosticCode: 'credentials_require_https', errorKey: 'credentials_require_https', expandAccess: false }
  );
  assert.deepEqual(
    classifyIndexPairFailure(new Error('credentials_require_https')),
    { diagnosticCode: 'credentials_require_https', errorKey: 'credentials_require_https', expandAccess: false }
  );

  // 2. runIndexChoosePairingPhoto sets setScanAllowWide(true) for photo QR (useSystemScan === false) and resets on throw.
  const pairStart = helpersSrc.indexOf('export function runIndexConfirmScannedPairing(');
  const pairEnd = helpersSrc.indexOf('export function indexPermissionChoiceTitle(');
  const pairCode = stripTypeScriptTypes(helpersSrc.slice(pairStart, pairEnd).replaceAll('export ', ''));
  const compilePair = (deps) => new Function(...Object.keys(deps), `${pairCode}\nreturn { runIndexConfirmScannedPairing, runIndexChoosePairingPhoto, runIndexConnectPairing };`)(...Object.values(deps));

  const wideStates = [];
  let confirming = false, scanning = false, scanRev = 0, dialogShown = false;
  const photoDeps = (dialogImpl) => ({
    tr: k => k,
    canIUse: () => true,
    scanCore: { isDefaultScanSupported: () => true, ScanType: { QR_CODE: 1 } },
    phonePairScanner: { scanWithSystemUI: async () => '' },
    photoAccessHelper: {
      PhotoSelectOptions: class {},
      PhotoViewMIMETypes: { IMAGE_TYPE: 'image' },
      PhotoViewPicker: class { async select() { return { photoUris: ['file://qr.png'] }; } }
    },
    detectBarcode: { decode: async () => [{ originalValue: 'persona://pair?url=https://hub.example' }] },
    hilog: { error() {} },
    isPairingAddress: () => true,
    classifyUnrecognizedPairQr: () => 'phone_pair_qr_unrecognized',
    Pairing: { parse: () => ({ initialAddress: 'https://hub.example', setCloudflareAccess() {} }), manual: () => ({ setCloudflareAccess() {} }) }
  });
  const photoHost = (dialogImpl) => ({
    uiContext: { getHostContext: () => ({}), showAlertDialog: dialogImpl },
    model: { busy: false, error: '', connectionGeneration: () => 1, scope: () => 's', owns: () => true },
    address: '', pairCode: '', accessID: '', accessSecret: '',
    getScanning: () => scanning, setScanning: v => { scanning = v; },
    nextScanRevision: () => ++scanRev, getScanRevision: () => scanRev,
    getConfirmingScan: () => confirming, setConfirmingScan: v => { confirming = v; },
    setScanAllowWide: v => wideStates.push(v),
    isPhotoActive: () => true, isScanActive: () => true,
    isConnectCurrent: () => true, stillSamePairingRevision: () => true,
    onScannedConfirmed() {}, redeemPairing: async () => {}, onPairFailure() {}
  });

  // Photo QR success on wide mode keeps scanAllowWide=true while confirmation dialog is open.
  const okFns = compilePair(photoDeps());
  await okFns.runIndexChoosePairingPhoto(photoHost(() => { dialogShown = true; }), false, true);
  assert.equal(dialogShown, true);
  assert.equal(confirming, true);
  assert.equal(scanning, false);
  assert.deepEqual(wideStates, [true]);

  // Photo QR dialog throw resets scanAllowWide=false inside try/finally and clears scanning.
  wideStates.length = 0;
  confirming = false;
  await okFns.runIndexChoosePairingPhoto(photoHost(() => { throw new Error('dialog_failed'); }), false, true);
  assert.deepEqual(wideStates, [true, false]);
  assert.equal(confirming, false);
  assert.equal(scanning, false);

  // 3. runIndexConnectPairing works cleanly when wide-mode pairingHost omits pairSsh (undefined).
  let trustDialog, inspectCount = 0;
  const wideConnectFns = compilePair({
    ...photoDeps(),
    Pairing: {
      parse: () => ({
        setCloudflareAccess(id, sec) { assert.equal(id, ''); assert.equal(sec, ''); },
        inspect: async () => { inspectCount++; return { name: 'WideHub', baseUrl: 'https://hub.example/', hubId: 'h1' }; }
      }),
      manual: () => { throw new Error('unexpected_manual'); }
    }
  });
  const wideConnectHost = {
    ...photoHost(d => { trustDialog = d; }),
    pairSsh: undefined,
    address: 'persona://pair?url=https://hub.example'
  };
  await wideConnectFns.runIndexConnectPairing(wideConnectHost);
  assert.equal(inspectCount, 1);
  assert.ok(trustDialog);
  trustDialog.cancel();

  // 4. planWidePairingReconciliation reconciles invisible compact-only auth fields and compact scans on wide connect.
  const baseState = {
    isWideConnect: true,
    pairByPassword: false,
    passwordAuthorizing: false,
    editingPairSsh: false,
    pairAccessID: '',
    pairAccessSecret: '',
    pairAccessExpanded: false,
    pairSshConfigured: false,
    verifyingTrust: false,
    confirmingScan: false,
    compactScanActive: false,
    scanAllowWide: false
  };
  assert.equal(planWidePairingReconciliation(baseState).reconcile, false);
  assert.equal(planWidePairingReconciliation({ ...baseState, isWideConnect: false, pairByPassword: true, pairAccessID: 'id' }).reconcile, false);

  assert.deepEqual(
    planWidePairingReconciliation({ ...baseState, pairByPassword: true }),
    { reconcile: true, bumpPairingRevision: false, clearTransport: false, cancelPasswordLogin: true, retireCompactScan: false }
  );
  assert.deepEqual(
    planWidePairingReconciliation({ ...baseState, pairByPassword: true, passwordAuthorizing: true }),
    { reconcile: true, bumpPairingRevision: true, clearTransport: true, cancelPasswordLogin: true, retireCompactScan: false }
  );
  assert.deepEqual(
    planWidePairingReconciliation({ ...baseState, pairAccessID: 'cf-id', pairAccessSecret: 'cf-sec' }),
    { reconcile: true, bumpPairingRevision: true, clearTransport: true, cancelPasswordLogin: false, retireCompactScan: false }
  );
  assert.deepEqual(
    planWidePairingReconciliation({ ...baseState, pairSshConfigured: true }),
    { reconcile: true, bumpPairingRevision: true, clearTransport: true, cancelPasswordLogin: false, retireCompactScan: false }
  );
  assert.deepEqual(
    planWidePairingReconciliation({ ...baseState, editingPairSsh: true }),
    { reconcile: true, bumpPairingRevision: true, clearTransport: true, cancelPasswordLogin: false, retireCompactScan: false }
  );
  assert.deepEqual(
    planWidePairingReconciliation({ ...baseState, pairAccessExpanded: true }),
    { reconcile: true, bumpPairingRevision: false, clearTransport: false, cancelPasswordLogin: false, retireCompactScan: false }
  );

  // P1 #4: compact-to-wide fold mid-photo-scan or mid-confirmation retires compact scan without disturbing active wide scan.
  assert.deepEqual(
    planWidePairingReconciliation({ ...baseState, compactScanActive: true }),
    { reconcile: true, bumpPairingRevision: false, clearTransport: false, cancelPasswordLogin: false, retireCompactScan: true }
  );
  assert.deepEqual(
    planWidePairingReconciliation({ ...baseState, confirmingScan: true, scanAllowWide: false }),
    { reconcile: true, bumpPairingRevision: false, clearTransport: false, cancelPasswordLogin: false, retireCompactScan: true }
  );
  assert.equal(
    planWidePairingReconciliation({ ...baseState, confirmingScan: true, scanAllowWide: true }).reconcile,
    false
  );

  // P1 #4 defense-in-depth: runIndexConfirmScannedPairing never wedges confirmingScan=true when isScanActive is false
  // (either immediately after unfolding mid-photo-picker or when mode changes while dialog is open).
  let wedgedDialog = null, confirmedCount = 0;
  confirming = false;
  const inactiveHost = {
    ...photoHost(d => { wedgedDialog = d; }),
    isScanActive: () => false,
    onScannedConfirmed: () => { confirmedCount++; }
  };
  okFns.runIndexConfirmScannedPairing(inactiveHost, 'persona://pair?url=https://hub.example');
  assert.equal(confirming, false, 'must immediately clear confirmingScan if isScanActive is false');
  assert.equal(wedgedDialog, null, 'must not show confirmation dialog that cannot be confirmed or cancelled');

  let scanActiveNow = true;
  let staleDialog = null;
  confirming = false;
  const unfoldedHost = {
    ...photoHost(d => { staleDialog = d; }),
    isScanActive: () => scanActiveNow,
    onScannedConfirmed: () => { confirmedCount++; }
  };
  okFns.runIndexConfirmScannedPairing(unfoldedHost, 'persona://pair?url=https://hub.example');
  assert.equal(confirming, true);
  assert.ok(staleDialog);
  scanActiveNow = false;
  staleDialog.secondaryButton.action();
  assert.equal(confirming, false, 'Connect after unfold must clear confirmingScan instead of wedging busy');
  assert.equal(confirmedCount, 0, 'stale unfolded Connect must not submit');
  // Cancel after unfold also clears confirmingScan.
  scanActiveNow = true;
  okFns.runIndexConfirmScannedPairing(unfoldedHost, 'persona://pair?url=https://hub.example');
  assert.equal(confirming, true);
  scanActiveNow = false;
  staleDialog.primaryButton.action();
  assert.equal(confirming, false, 'Cancel after unfold must clear confirmingScan instead of wedging busy');

  // 5. Index.ets wires wide-mode state reconciliation, compactScanActive retirement, and strips compact-only auth from wide pairingHost.
  const indexSrc = readFileSync(new URL('../entry/src/main/ets/pages/Index.ets', import.meta.url), 'utf8');
  assert.ok(indexSrc.includes("this.pairByPassword = !this.wide() && connectionStart === 'password';"));
  assert.ok(indexSrc.includes('this.reconcileWidePairingState();'));
  assert.ok(indexSrc.includes('if (plan.retireCompactScan)'));
  assert.ok(indexSrc.includes('if (!allowWide) this.compactScanActive = true;'));
  assert.ok(indexSrc.includes('pairSsh: wideMode ? undefined : this.pairSsh,'));
  assert.ok(indexSrc.includes("accessID: wideMode ? '' : this.pairAccessID,"));
  assert.ok(indexSrc.includes("accessSecret: wideMode ? '' : this.pairAccessSecret,"));
  assert.ok(indexSrc.includes('if (resolved.expandAccess && this.compactPairing()) this.pairAccessExpanded = true;'));
});
