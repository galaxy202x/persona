import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { localStoreDatabase } from './support/local-store-sqlite.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers } from './support/test-resources.mjs';

// Independently evaluated modules give the cold client its own process-local
// pairing counter. The SQLite database and the mock OS asset survive the restart.
const root = new URL('../entry/src/main/ets/', import.meta.url);
const { ClientModel } = await import(new URL('models/ClientModel.ets', root));
const { ClientModel: ColdClient } = await import(new URL('models/ClientModel.ets#restart/ClientModel.ets', root));
const { HubRepository } = await import(new URL('models/HubRepository.ets', root));
registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/CredentialVault.ets')) {
      if (specifier === '../core/HubAccess') return resolveArkTSImport(specifier, context.parentURL);
      return {url: 'meeting-asset:adapter', shortCircuit: true};
    }
    if (context.parentURL?.endsWith('/MeetingsBookingModel.ets')) {
      if (specifier === '../platform/HubTransport') return {url:'client-boundary:../platform/HubTransport', shortCircuit:true};
      if (specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url !== 'meeting-asset:adapter') return next(url, context);
    return { format:'module', shortCircuit:true, source: `
      export const util = { TextDecoder: { create: () => ({decodeToString: bytes => new TextDecoder().decode(bytes)}) } };
      export const readScopedAssetSecret = async (_, id) => globalThis.meetingAssets.get(id);
      export const common = {}, fileIo = {}, ScreenCredentialStore = {};
      export function validateAssetScopeId() {}
      export function removeScopedAssetSecret() { throw Error('unexpected asset mutation'); }
      export const upsertScopedAssetSecret = removeScopedAssetSecret;
    ` };
  }
});
const { CredentialVault } = await import(new URL('platform/CredentialVault.ets', root));
const { MeetingsBookingModel } = await import(new URL('models/MeetingsBookingModel.ets', root));
const pairingA = '00000001-1111-2222-3333-000000000001';
const pairingB = '00000001-1111-2222-3333-000000000002';
const join = '/api/v1/meetings/join', detail = '/api/v1/meetings/joins/wait-a';
const waiting = {provider:'feishu', join_id:'wait-a', state:'waiting', give_up_at:'2099-01-01T00:00:00Z', message:'private-title'};

function fixture(t, id) {
  const open = localStoreDatabase(t), calls = [];
  globalThis.meetingAssets = new Map();
  t.after(() => { delete globalThis.meetingAssets; });
  const count = (method, path) => calls.filter(([m,p]) => m === method && p === path).length;
  const transport = { close() {}, async request(path, method) {
    calls.push([method, path]);
    if (path.startsWith('/api/v1/meetings/upcoming?')) return JSON.stringify({
      providers:[{provider:'feishu',calendar:'ready'}], events:[], until:'2099-02-01T00:00:00Z'
    });
    if (path === '/api/v1/meetings/bookings') return '{"bookings":[]}';
    if (path === join && method === 'POST') return JSON.stringify(waiting);
    if (path === detail && method === 'GET') return JSON.stringify(waiting);
    if (path === detail && method === 'DELETE') return JSON.stringify({...waiting,state:'cancelled'});
    throw new Error('unexpected meeting request');
  }};
  async function pane(Type, { manager='work', generation=pairingA, pair=false, ambiguous=false, refresh=true } = {}) {
    const local = await open(id + '.db');
    const model = new Type(local);
    t.after(() => stopClientTimers(model));
    model.profile.id = id;
    model.profile.hubId = id;
    model.profile.manager = manager;
    const host = model.connectionHost();
    if (pair) host.retirePairing(id);
    const vault = new CredentialVault({});
    model.vault = vault;
    host.pruneShareTargets(true, model.profile);
    const asset = generation === 'legacy' ? 'fixture-only' :
      '\0persona.harmony.pairing.v2\0' + generation + '\0' + '1\0fixture-only';
    globalThis.meetingAssets.set(id, new TextEncoder().encode(asset));
    const session = await vault.get(id);
    assert.ok(session && vault.pendingSession.generation === generation);
    if (ambiguous) {
      globalThis.meetingAssets.set(id, new TextEncoder().encode(asset.replace(pairingA, pairingB)));
      await vault.get(id);
      assert.equal(vault.pendingSession.generation, '');
    }
    host.setSessionToken(session);
    model.connected = true;
    model.generation = 1;
    model.features = ['meetings_join'];
    model.repository = new HubRepository({ hubId: id, managerId: manager }, local, () => {}, manager, transport);
    const page = new MeetingsBookingModel();
    if (refresh) await page.refresh(model);
    return { model, page, local };
  }
  async function enter(Type, options) {
    const first = await pane(Type, options);
    const result = await first.page.joinByInput(first.model, '999000111', 'sample-only');
    assert.equal(result?.state, 'waiting');
    assert.equal(first.page.waitStorageFailed, false);
    first.page.reset();
    return first;
  }
  return { pane, enter, count };
}

test('R28 a freshly paired wait survives a new process and recovers by GET without a second POST', async t => {
  const h = fixture(t, 'meeting-fresh');
  const first = await h.enter(ClientModel, {pair:true});
  assert.equal(first.model.pairingRevision(), 1);
  const second = await h.pane(ColdClient);
  assert.equal(second.model.pairingRevision(), 0);
  const afterRestart = {state:second.page.activeJoin?.state, blocked:!second.page.canStartJoin(), polls:h.count('GET', detail)};
  await second.page.joinByInput(second.model, '999000111');
  assert.deepEqual({...afterRestart, posts:h.count('POST',join)}, {state:'waiting',blocked:true,polls:1,posts:1});
  const stored = await Promise.all((await second.local.keys()).map(async k => [k, await second.local.get(k)]));
  assert.doesNotMatch(JSON.stringify(stored), /fixture-only|sample-only|private-title|999000111/);
  assert.equal(await second.page.cancelActiveJoin(second.model), true);
  second.page.reset();
  const third = await h.pane(ColdClient);
  assert.equal(third.page.activeJoin, null);
  assert.equal(h.count('DELETE',detail), 1);
  assert.equal(h.count('GET',detail), 1);
  assert.equal(h.count('POST',join), 1);
});

test('R28 a replacement pairing with the same process counter and profile never polls or cancels the old wait', async t => {
  const h = fixture(t, 'meeting-replaced');
  const first = await h.enter(ClientModel, {pair:true});
  const second = await h.pane(ColdClient, {pair:true, generation:pairingB});
  assert.equal(first.model.pairingRevision(), second.model.pairingRevision());
  assert.equal(h.count('GET', detail), 0);
  assert.equal(second.page.activeJoin, null);
  assert.equal(await second.page.cancelActiveJoin(second.model), false);
  assert.equal(h.count('DELETE', detail), 0);
  assert.equal(second.page.canStartJoin(), true);
  assert.equal(h.count('POST', join), 1);
});

test('R28 a new generation never claims an unbound old checkpoint, and a legacy owner can still read it', async t => {
  const id = 'meeting-upgrade', h = fixture(t, id);
  const modern = await h.pane(ClientModel, { refresh:false });
  const key = 'meetings.waiting.v1:' + JSON.stringify([id, 0]);
  const saved = JSON.stringify(['feishu','wait-a']);
  await modern.model.saveView(key, saved);
  await modern.page.refresh(modern.model);
  assert.equal(h.count('GET',detail), 0);
  assert.equal(modern.page.activeJoin, null);
  assert.equal(await modern.model.loadView(key), saved);
  const old = await h.pane(ColdClient, {generation:'legacy'});
  assert.equal(old.page.activeJoin?.joinId, waiting.join_id);
  assert.equal(h.count('GET',detail), 1);
  assert.equal(h.count('POST',join), 0);
});

test('R28 conflicting pairing receipts fail closed before join, including a direct call without initial refresh', async t => {
  const h = fixture(t, 'meeting-ambiguous');
  for (const refresh of [false, true]) {
    const {model,page} = await h.pane(ClientModel, {ambiguous:true,refresh});
    await page.joinByInput(model, '999000111');
    assert.equal(h.count('POST',join), 0);
    assert.equal(page.canStartJoin(), false);
    assert.equal(page.waitRecovery, 'unconfirmed');
  }
});

test('R28 the same pairing in a different manager is isolated even after a restart', async t => {
  const h = fixture(t, 'meeting-manager');
  await h.enter(ClientModel, {pair:true});
  const other = await h.pane(ColdClient, {manager:'other'});
  assert.equal(other.page.activeJoin, null);
  assert.equal(h.count('GET',detail), 0);
  assert.equal(h.count('POST',join), 1);
});
