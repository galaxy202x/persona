import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const hooks = registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});
const { isCompactPairingSheet } = await import('../entry/src/main/ets/core/ShellRouteState.ts');
const { isSettingsV2CategoryPage } = await import('../entry/src/main/ets/core/SettingsV2Registry.ts');
const { INTEGRATIONS_MANAGER_HEADER } = await import('../entry/src/main/ets/core/IntegrationsV2.ts');
const explanation = await import('../entry/src/main/ets/core/ApprovalExplanation.ts');
const slots = new URL('../entry/src/main/ets/core/OperationSlot.ts', import.meta.url);
const operationSlot = existsSync(slots) ? await import(slots) : {};
hooks.deregister();

const source = path => readFileSync(new URL('../entry/src/main/ets/' + path + '.ets', import.meta.url), 'utf8');

// Execute the component's actual handlers, excluding only decorators and ArkUI builders.
function pageClass(path, methods, imports) {
  const lines = source(path).split('\n');
  const bodies = [];
  for (const [start, line] of lines.entries()) {
    const header = line.replace(/^  (?:@Monitor\([^)]*\)|@Local)\s+/, '  ');
    if (/^  private (?:readonly )?approval(?:Explain\w+|PlainExplain):/.test(header)) {
      bodies.push(header);
      continue;
    }
    const name = /^  (?:private )?(?:async )?(\w+)\(/.exec(header)?.[1];
    if (!name || !methods.test(name)) continue;
    const end = header.endsWith('}') ? start : lines.indexOf('  }', start + 1);
    assert.ok(end >= start, 'Missing closing brace for ' + name);
    bodies.push([header, ...lines.slice(start + 1, end + 1)].join('\n'));
  }
  const code = stripTypeScriptTypes('class Page {\n' + bodies.join('\n') + '\n}');
  return new Function(...Object.keys(imports), code + '\nreturn Page;')(...Object.values(imports));
}

const confirmSource = source('pages/IndexRouteHelpers').match(/export function runIndexConfirmScannedPairing[\s\S]*?\n\}/)[0];
const runIndexConfirmScannedPairing = new Function('Pairing', 'tr',
  'return ' + stripTypeScriptTypes(confirmSource.replace(/^export /, ''))
)({ parse: value => ({ initialAddress: value }) }, key => key);
const Index = pageClass('pages/Index', /^(wide|compactPairing|pairingHost|confirmScannedPairing)$/,
  { runIndexConfirmScannedPairing, isCompactPairingSheet });

function scanner() {
  const dialogs = [], connections = [];
  return Object.assign(new Index(), {
    showSheet: true, sheetKind: 'connect', pairManually: false, pairByPassword: false,
    confirmingScan: false, scanRevision: 0, pairingRevision: 1,
    model: { busy: false, connectionGeneration: () => 1, scope: () => 'local', owns: (g, s) => g === 1 && s === 'local' },
    workstation: { wide: () => false },
    dialogs, connections,
    reportPairFailure(error) { this.reported = error; },
    windowUI: () => ({ showAlertDialog: dialog => dialogs.push(dialog) }),
    connect() { connections.push(this.address); }
  });
}

test('B41 Connect after unfolding retires the compact scan and leaves the scanner usable', () => {
  const page = scanner();
  page.confirmScannedPairing('first');
  assert.equal(page.confirmingScan, true);
  page.workstation.wide = () => true;
  page.dialogs[0].secondaryButton.action();
  assert.deepEqual(page.connections, [], 'a hidden scanner must not dispatch');
  page.workstation.wide = () => false;
  page.confirmScannedPairing('second');
  assert.equal(page.dialogs.length, 2, 'returning to compact mode must accept another scan after Connect');
  page.dialogs[1].secondaryButton.action();
  assert.deepEqual(page.connections, ['second']);
  assert.equal(page.confirmingScan, false);
});

test('B41 a dismissed window that rejects the dialog must release the scanner', () => {
  const page = scanner();
  const ui = page.windowUI;
  const failure = new Error('disposed window');
  page.windowUI = () => ({ showAlertDialog() { throw failure; } });
  page.confirmScannedPairing('first');
  assert.equal(page.reported, failure);
  assert.equal(page.confirmingScan, false);
  page.windowUI = ui;
  page.confirmScannedPairing('second');
  page.dialogs[0].secondaryButton.action();
  assert.deepEqual(page.connections, ['second']);
});

test('B41 showAlertDialog calling cancel synchronously before throwing still clears scanning and reports failure', () => {
  const page = scanner();
  page.scanning = true;
  const failure = new Error('dialog failed after cancel');
  page.windowUI = () => ({
    showAlertDialog(opts) {
      opts.cancel();
      throw failure;
    }
  });
  page.confirmScannedPairing('first');
  assert.equal(page.confirmingScan, false);
  assert.equal(page.scanning, false);
  assert.equal(page.reported, failure);
});

test('B41 stale dialog callbacks cannot release a newer scan or submit twice', () => {
  const page = scanner();
  page.confirmScannedPairing('old');
  const old = page.dialogs[0];
  old.primaryButton.action();
  page.confirmScannedPairing('current');
  old.cancel();
  old.secondaryButton.action();
  assert.equal(page.confirmingScan, true);
  page.dialogs[1].secondaryButton.action();
  page.dialogs[1].secondaryButton.action();
  assert.deepEqual(page.connections, ['current']);
});

const noop = () => {};
const SettingsPage = pageClass('components/SettingsPage',
  /^(scheduleOwnerChanged|settingsConnectionChanged|loadSettingsPage|basePage|aboutToDisappear|extensionTrustHeaders|\w+ApprovalPlainExplain)$/, {
    ...operationSlot, ...explanation, INTEGRATIONS_MANAGER_HEADER, Haptics: { success: noop, error: noop },
    isSettingsV2CategoryPage, ManagementRow: class {}, Wire: { text: (obj, key) => obj[key] || '' },
    HttpFailure: class extends Error {}, trError: key => key, toastCenter: { error: noop }
  });

function settings() {
  const writes = [], reads = [];
  const repo = {
    call(_path, method, body, _op, admit, _ack, _verify, _empty, _limit, headers) {
      assert.equal(admit(), true);
      const manager = headers[INTEGRATIONS_MANAGER_HEADER];
      if (method === 'GET') {
        reads.push(manager);
        return { manager, approval_plain_explain: true };
      }
      assert.equal(method, 'PUT');
      const pending = Promise.withResolvers();
      writes.push({ manager, body, finish: () => pending.resolve({ manager, ...body }) });
      return pending.promise;
    }
  };
  const model = {
    connected: true, demo: false, profile: { manager: 'first' }, epoch: 1, repo: () => repo,
    selected: { data: () => ({}) }, target: () => '',
    scope() { return this.profile.manager; },
    connectionGeneration() { return this.epoch; },
    owns(epoch, scope) { return this.epoch === epoch && this.scope() === scope; }
  };
  const page = Object.assign(new SettingsPage(), {
    model, page: 'privacy', mounted: true, active: true,
    approvalPlainExplain: false, stopConnectorStartPoll: noop, machineRevision: 0,
    management: { scheduleReceiptChat: noop, setAdmission: noop, load: noop, catalogPurposes: [] },
    syncCatalogRows: noop, syncManagementRows: noop,
    orderScheduleRunBindings: noop, loadLook: noop, syncConnectorStartPoll: noop
  });
  return { page, model, writes, reads, repo };
}

test('B48 settings reconnect during a preference write must leave the reloaded toggle writable', async () => {
  const { page, model, writes, reads } = settings();
  const saving = page.saveApprovalPlainExplain(true);
  assert.equal(writes.length, 1);
  model.connected = false;
  page.settingsConnectionChanged();
  page.scheduleOwnerChanged();
  writes[0].finish();
  await saving;
  model.connected = true;
  page.scheduleOwnerChanged();
  page.settingsConnectionChanged();
  await new Promise(setImmediate);
  assert.deepEqual(reads, ['first']);
  assert.equal(page.approvalPlainExplain, true);
  assert.equal(page.approvalExplainSaving, false, 'a completed PUT must not disable the switch after reconnect');
  const next = page.saveApprovalPlainExplain(false);
  assert.equal(writes.length, 2);
  writes[1].finish();
  await next;
  assert.equal(page.approvalPlainExplain, false);
});

test('B48 settings late completion cannot block or unlock the next manager preference write', async () => {
  const { page, model, writes, reads } = settings();
  const previous = page.saveApprovalPlainExplain(true);
  model.profile = { manager: 'second' };
  model.epoch++;
  page.scheduleOwnerChanged();
  await new Promise(setImmediate);
  assert.deepEqual(reads, ['second'], 'the switch must reload when the active manager changes');
  const current = page.saveApprovalPlainExplain(false);
  assert.deepEqual(writes.map(write => write.manager), ['first', 'second'],
    'a pending write in the previous space must not suppress a new save');
  writes[0].finish();
  await previous;
  assert.equal(page.approvalExplainSaving, true);
  assert.equal(page.approvalPlainExplain, false);
  writes[1].finish();
  await current;
  assert.equal(page.approvalExplainSaving, false);
  assert.equal(page.approvalPlainExplain, false);
});

test('B48 settings pre-save reads cannot revert an acknowledged preference', async () => {
  const { page, model, writes, repo } = settings();
  const previous = Promise.withResolvers();
  const call = repo.call;
  repo.call = (...args) => args[1] === 'GET' ? previous.promise : call(...args);
  const refresh = page.loadApprovalPlainExplain(model);
  const saving = page.saveApprovalPlainExplain(true);
  writes[0].finish();
  await saving;
  previous.resolve({ manager: 'first', approval_plain_explain: false });
  await refresh;
  assert.equal(page.approvalPlainExplain, true, 'a pre-save GET must not undo a confirmed toggle');
});

test('B48 settings dismissal releases the busy indicator independently of the pending response', async () => {
  const { page, writes } = settings();
  const old = page.saveApprovalPlainExplain(true);
  page.aboutToDisappear();
  assert.equal(page.approvalExplainSaving, false, 'teardown must retire the in-flight write');
  writes[0].finish();
  await old;
  assert.equal(page.approvalPlainExplain, undefined);
});
