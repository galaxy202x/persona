import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const stubs = new Map([
  ['@kit.ArkTS', 'export const util = { generateRandomUUID: () => "op-switch-" + (++globalThis.__amsUuid) };'],
  ['./HubRepository', 'export const segment = encodeURIComponent;']
]);
globalThis.__amsUuid = 0;

registerHooks({
  resolve(name, context, next) {
    if (stubs.has(name)) return { url: 'data:text/javascript,' + encodeURIComponent(stubs.get(name)), shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && name.startsWith('.')) return resolveArkTSImport(name, context.parentURL);
    return next(name, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.ets')) return next(url, context);
    const text = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
    return { source: stripTypeScriptTypes(text), format: 'module', shortCircuit: true };
  }
});

const { AssistantModelSwitchController } = await import('../entry/src/main/ets/models/AssistantModelSwitch.ets');
const { ASSISTANT_MODEL_PICK_PIN_FEATURE, ASSISTANT_SEGMENTS_FEATURE } = await import('../entry/src/main/ets/core/AssistantModelSwitchLogic.ts');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

async function flushMicrotasks(rounds = 20) {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve();
  }
}

function makeRow(id = 'chat-1', machine = 'box-1', manager = 'owner') {
  const r = new ResourceRow(id, 'Main Chat', 'conversation');
  Object.assign(r, {
    session: id,
    machine,
    manager,
    raw: JSON.stringify({
      launcher: 'claude',
      requested_model: 'm-1',
      model: 'm-1',
      model_pick: { launcher: 'claude', model: 'm-1', pinned: false }
    })
  });
  return r;
}

function setup({ onCall } = {}) {
  const controller = new AssistantModelSwitchController();
  const repo = {
    async call(path, verb = 'GET', body, idempotencyKey, predicate) {
      if (predicate && !predicate()) throw { status: 0, code: 'cancelled' };
      if (onCall) {
        const custom = await onCall(path, verb, body, idempotencyKey);
        if (custom !== undefined) return custom;
      }
      if (path.includes('/segments')) {
        return { enabled: true, epoch: 3, supervision_required: false };
      }
      if (path.includes('/models?')) {
        return { models: [{ id: 'm-1', name: 'Model 1', aliases: [], efforts: ['low', 'high'] }] };
      }
      if (path.includes('/launchers')) {
        return {
          launchers: [
            { name: 'claude', display_name: 'Claude', agent: 'claude', source: 'builtin' },
            { name: 'codex', display_name: 'Codex', agent: 'codex', source: 'builtin' }
          ]
        };
      }
      return {};
    }
  };
  const client = {
    connected: true,
    demo: false,
    mainId: 'chat-1',
    mainMachineId: 'box-1',
    sidebarConfig: '{}',
    features: [ASSISTANT_SEGMENTS_FEATURE, ASSISTANT_MODEL_PICK_PIN_FEATURE],
    gen: 1,
    account: 'owner',
    scope() { return this.account; },
    connectionGeneration() { return this.gen; },
    owns(g, s) { return this.connected && g === this.gen && s === this.account; },
    repo: () => repo,
    refresh: async () => {},
    loadChat: async () => {}
  };
  return { controller, client, repo, row: makeRow() };
}

test('poll error after accepted POST /switch clears switchPending and preserves uncertain retry state', async () => {
  let postedOpId = '';
  const { controller, client, row } = setup({
    onCall: async (path, verb, _body, idempotencyKey) => {
      if (verb === 'POST' && path.endsWith('/switch')) {
        postedOpId = idempotencyKey;
        return { operation_id: idempotencyKey, phase: 'preparing', epoch: 3 };
      }
      if (verb === 'GET' && postedOpId && path.includes('/switch/' + postedOpId)) {
        throw { status: 503, code: 'service_unavailable' };
      }
      return undefined;
    }
  });

  await controller.load(client, row);
  controller.pendingSwitchTargetLauncher = 'codex';
  controller.pendingSwitchTargetModel = 'm-1';

  const ok = await controller.submitSwitch(client, row);

  assert.equal(ok, false);
  assert.equal(controller.switchPending, false, 'switchPending must not stay permanently wedged true after a poll error');
  assert.equal(controller.switchUncertain, true, 'poll failure after accepted POST must surface uncertain switch state');
  assert.equal(controller.error, 'assistant_model_switch_uncertain');
  assert.equal(controller.canRetrySwitch(), true, 'frozen switch payload must be preserved for idempotent retry after accepted POST');
  assert.equal(controller.saving, false);
  controller.dispose();
});

test('dispose cancels active pollUntilDone delay timer immediately instead of leaking a pending sleep', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { controller, client, row } = setup({
    onCall: async (path, verb) => {
      if (verb === 'POST' && path.endsWith('/switch')) {
        return { operation_id: 'op-poll-1', phase: 'preparing', epoch: 3 };
      }
      if (verb === 'GET' && path.includes('/switch/op-poll-1')) {
        return { operation_id: 'op-poll-1', phase: 'preparing' };
      }
      return undefined;
    }
  });

  await controller.load(client, row);
  controller.pendingSwitchTargetLauncher = 'codex';
  controller.pendingSwitchTargetModel = 'm-1';

  let settled = false;
  let result = null;
  const switching = controller.submitSwitch(client, row).then((value) => {
    settled = true;
    result = value;
  });

  // Allow POST /switch and first GET poll to finish so pollUntilDone enters its 350ms wait timer.
  await flushMicrotasks();
  assert.equal(settled, false);
  assert.equal(controller.switchPending, true);

  // Disposing must cancel the pending poll delay timer and settle submitSwitch immediately
  // without advancing mocked timers.
  controller.dispose();
  await flushMicrotasks();

  assert.equal(settled, true, 'dispose() must wake and cancel pollUntilDone delay timer immediately');
  assert.equal(result, false);
  await switching;
});

test('setPickPinned rolls back optimistic pin state when PUT fails after connection drops', async () => {
  const putGate = Promise.withResolvers();
  const { controller, client, row } = setup({
    onCall: async (path, verb) => {
      if (verb === 'PUT' && path.endsWith('/model')) {
        return putGate.promise;
      }
      return undefined;
    }
  });

  await controller.load(client, row);
  assert.equal(controller.pickPinned, false);

  const pinning = controller.setPickPinned(client, row, true);
  await flushMicrotasks();
  assert.equal(controller.pickPinned, true);
  assert.equal(controller.saving, true);

  // Connection drops while the PUT is in flight, then the PUT rejects.
  client.connected = false;
  putGate.reject({ status: 0, code: 'connection_lost' });

  const ok = await pinning;
  assert.equal(ok, false);
  assert.equal(controller.pickPinned, false, 'failed pin PUT must roll back optimistic pickPinned even after disconnect');
  assert.equal(controller.saving, false);
  controller.dispose();
});
