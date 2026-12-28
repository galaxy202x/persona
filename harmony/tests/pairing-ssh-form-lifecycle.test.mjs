import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

const formPath = new URL('../entry/src/main/ets/components/PairingSshForm.ets', import.meta.url);

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function flushMicrotasks() {
  return new Promise((resolve) => setImmediate(resolve));
}

function loadHarness({ onPublicIdentity, onObserve, onTestForward } = {}) {
  const source = readFileSync(formPath, 'utf8');
  const start = source.indexOf('  private viewEpoch: number = 0;');
  const end = source.indexOf('  @Builder devicePublicKey()');
  assert.ok(start > 0 && end > start, 'expected PairingSshForm method block');

  const methodsSrc = source.slice(start, end);

  class SshConfiguration {
    sshHost = '';
    sshPort = 22;
    username = '';
    hostKey = '';
    routePolicy = 'fallback';
    forwardHost = '127.0.0.1';
    forwardPort = 18660;
    deviceIdentity = true;
    copy() {
      const c = new SshConfiguration();
      Object.assign(c, this);
      return c;
    }
    destination() {
      return { host: this.forwardHost, port: this.forwardPort };
    }
  }

  let checkVersion = 0;
  let cancelCount = 0;
  const configuredHistory = [];
  const draft = {
    configured: false,
    configuration: new SshConfiguration(),
    hubPin: '',
    serverRevision: () => checkVersion,
    cancelServerCheck() {
      cancelCount++;
      checkVersion++;
    },
    observeServer(host, port) {
      checkVersion++;
      if (onObserve) return onObserve(host, port, checkVersion);
      return Promise.resolve({ algorithm: 'ssh-ed25519', fingerprint: 'SHA256:' + 'A'.repeat(43) });
    },
    testForward(config, privateKey, phrase, deviceKey, targetHost, targetPort) {
      checkVersion++;
      if (onTestForward) return onTestForward(config, { privateKey, phrase, deviceKey, targetHost, targetPort, rev: checkVersion });
      return Promise.resolve();
    },
    configure(config, privateKey, phrase, pin, confirmed, useDeviceKey) {
      this.cancelServerCheck();
      this.configuration = config.copy();
      this.hubPin = pin;
      this.configured = true;
      configuredHistory.push({ host: config.sshHost, port: config.sshPort, hostKey: config.hostKey, pin, useDeviceKey });
    },
    clear() {
      this.cancelServerCheck();
      this.configuration = new SshConfiguration();
      this.hubPin = '';
      this.configured = false;
    },
    _bumpRev() { checkVersion++; }
  };

  const dialogs = [];
  const toasts = [];
  let doneCount = 0;

  const SshDeviceIdentity = {
    publicIdentity(label) {
      if (onPublicIdentity) return onPublicIdentity(label);
      return Promise.resolve({
        line: 'ssh-ed25519 AAAATEST',
        fingerprint: 'SHA256:' + 'B'.repeat(43),
        restrictedLine: () => 'restrict ssh-ed25519 AAAATEST'
      });
    }
  };
  const pasteboard = {
    MIMETYPE_TEXT_PLAIN: 'text/plain',
    createData: (_mime, text) => text,
    getSystemPasteboard: () => ({ setData: async () => {} })
  };
  const deviceInfo = { productModel: 'TestPhone' };
  const tr = (k) => k;
  const isPairingAddress = () => false;
  const Pairing = { parse: () => ({ initialAddress: '' }) };
  const normalizeBaseUrl = (s) => s;

  const wrapped = `class Harness {
  draft;
  hubAddress = '';
  onDone = () => { _onDone(); };
  onClose = () => {};
  host = '';
  port = '22';
  username = '';
  fingerprint = '';
  pin = '';
  privateKeyText = '';
  phrase = '';
  error = '';
  identity = undefined;
  importing = false;
  checking = false;
  targetHost = '';
  targetPort = '';
  always = false;
  constructor(draft) { this.draft = draft; }
  getUIContext() {
    return {
      showAlertDialog(opts) { dialogs.push(opts); },
      getPromptAction() { return { showToast(opts) { toasts.push(opts); } }; }
    };
  }
${methodsSrc}
}`;

  const Harness = new Function(
    'SshConfiguration', 'SshDeviceIdentity', 'pasteboard', 'deviceInfo', 'tr',
    'isPairingAddress', 'Pairing', 'normalizeBaseUrl', 'dialogs', 'toasts', '_onDone',
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(
    SshConfiguration, SshDeviceIdentity, pasteboard, deviceInfo, tr,
    isPairingAddress, Pairing, normalizeBaseUrl, dialogs, toasts, () => { doneCount++; }
  );

  return {
    harness: new Harness(draft),
    draft,
    dialogs,
    toasts,
    configuredHistory,
    getDoneCount: () => doneCount,
    getCancelCount: () => cancelCount
  };
}

test('Trust dialog double-tap does not fire duplicate testForward and clear() mid-testForward prevents route resurrection', async () => {
  const testGate = deferred();
  let testForwardCalls = 0;
  const { harness, draft, dialogs, configuredHistory, getDoneCount } = loadHarness({
    onTestForward: () => {
      testForwardCalls++;
      return testGate.promise;
    }
  });

  harness.aboutToAppear();
  await flushMicrotasks();
  harness.host = 'ssh.example.com';
  harness.port = '22';
  harness.username = 'alice';

  await harness.verify();
  assert.equal(dialogs.length, 1, 'verify() should show host-key Trust dialog');

  // Rapid double-tap on Trust button -> must dispatch only ONE testForward().
  dialogs[0].secondaryButton.action();
  dialogs[0].secondaryButton.action();
  await flushMicrotasks();
  assert.equal(testForwardCalls, 1, 'double-tapping Trust must not launch concurrent duplicate testForward calls');

  // While testForward is in flight, draft.clear() runs (e.g. pairing sheet cancelled/removed).
  draft.clear();
  testGate.resolve();
  await flushMicrotasks();
  await flushMicrotasks();

  assert.equal(configuredHistory.length, 0, 'testAndSave must not call draft.configure() after draft.clear() bumped serverRevision');
  assert.equal(getDoneCount(), 0, 'stale testAndSave must not call onDone() after draft.clear()');
  harness.aboutToDisappear();
});

test('serverChanged invalidates open Trust dialog without discarding mount publicIdentity, and stale errors do not overwrite error', async () => {
  const idGate = deferred();
  const obsGate1 = deferred();
  const { harness, dialogs, configuredHistory, getCancelCount } = loadHarness({
    onPublicIdentity: () => idGate.promise,
    onObserve: (host) => {
      if (host === 'old.example.com') return obsGate1.promise;
      return Promise.resolve({ algorithm: 'ssh-ed25519', fingerprint: 'SHA256:' + 'C'.repeat(43) });
    }
  });

  harness.aboutToAppear();
  // User edits host BEFORE publicIdentity resolves on mount -> identity must STILL populate!
  harness.host = 'old.example.com';
  harness.serverChanged();
  idGate.resolve({
    line: 'ssh-ed25519 AAAATEST',
    fingerprint: 'SHA256:' + 'B'.repeat(43),
    restrictedLine: () => 'restrict ssh-ed25519 AAAATEST'
  });
  await flushMicrotasks();
  assert.ok(harness.identity, 'serverChanged during mount must not discard SshDeviceIdentity.publicIdentity result');

  // Start verify() on old.example.com, then edit host to new.example.com before old observeServer rejects.
  harness.username = 'alice';
  const v1 = harness.verify();
  await flushMicrotasks();
  const cancelsBefore = getCancelCount();
  harness.host = 'new.example.com';
  harness.serverChanged();
  assert.ok(getCancelCount() > cancelsBefore, 'serverChanged must cancel active server check');

  // Old observeServer fails with ssh_connect_failed -> must NOT overwrite error on fresh form!
  obsGate1.reject(new Error('ssh_connect_failed'));
  await v1;
  assert.equal(harness.error, '', 'stale observeServer failure after serverChanged must not write this.error');

  // Verify new.example.com shows Trust dialog, then edit server again before tapping Trust -> Trust must be ignored!
  await harness.verify();
  assert.equal(dialogs.length, 1);
  harness.host = 'other.example.com';
  harness.serverChanged();
  dialogs[0].secondaryButton.action();
  await flushMicrotasks();
  assert.equal(configuredHistory.length, 0, 'stale Trust dialog after serverChanged must not save old host');
  harness.aboutToDisappear();
});

test('removeRoute cancels active checks and aboutToDisappear resets checking flag', async () => {
  const testGate = deferred();
  const { harness, draft, dialogs, configuredHistory } = loadHarness({
    onTestForward: () => testGate.promise
  });

  harness.aboutToAppear();
  await flushMicrotasks();
  harness.host = 'ssh.example.com';
  harness.username = 'alice';

  await harness.verify();
  assert.equal(dialogs.length, 1);
  dialogs[0].secondaryButton.action();
  await flushMicrotasks();
  assert.equal(harness.checking, true);

  // Confirming removeRoute while testForward is pending must cancel check and prevent resurrection.
  harness.removeRoute();
  assert.equal(dialogs.length, 2);
  dialogs[1].secondaryButton.action();
  testGate.resolve();
  await flushMicrotasks();
  await flushMicrotasks();
  assert.equal(configuredHistory.length, 0, 'in-flight testAndSave must not resurrect route removed via removeRoute()');
  assert.equal(draft.configured, false);

  // Unmounting while checking=true must reset checking=false.
  harness.checking = true;
  harness.aboutToDisappear();
  assert.equal(harness.checking, false, 'aboutToDisappear must reset checking to false');
});

test('50-seed deterministic interleaving: no route resurrection, no duplicate concurrent testForward, clean unmount', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    let rng = (seed * 2654435761) >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const pending = [];
    let staleHostSaves = 0;
    const { harness, draft, dialogs } = loadHarness({
      onObserve: (host) => {
        const g = deferred();
        pending.push({ kind: 'observe', host, g });
        return g.promise;
      },
      onTestForward: (config) => {
        const g = deferred();
        pending.push({ kind: 'test', host: config.sshHost, g });
        return g.promise;
      }
    });
    const origConfigure = draft.configure.bind(draft);
    draft.configure = (config, ...rest) => {
      if (config.sshHost !== harness.host.trim()) staleHostSaves++;
      origConfigure(config, ...rest);
    };

    harness.aboutToAppear();
    await flushMicrotasks();
    harness.host = 'host-0.example.com';
    harness.username = 'alice';

    for (let step = 0; step < 18; step++) {
      const op = nextInt(7);
      if (op === 0) {
        void harness.verify();
      } else if (op === 1 && dialogs.length > 0) {
        const d = dialogs[nextInt(dialogs.length)];
        d.secondaryButton.action();
      } else if (op === 2) {
        harness.host = `host-${step}.example.com`;
        harness.serverChanged();
      } else if (op === 3) {
        harness.removeRoute();
      } else if (op === 4) {
        draft.clear();
      } else if (op >= 5 && pending.length > 0) {
        const idx = nextInt(pending.length);
        const item = pending.splice(idx, 1)[0];
        if (nextInt(3) === 0) {
          item.g.reject(new Error('ssh_connect_failed'));
        } else if (item.kind === 'observe') {
          item.g.resolve({ algorithm: 'ssh-ed25519', fingerprint: 'SHA256:' + 'D'.repeat(43) });
        } else {
          item.g.resolve();
        }
        await flushMicrotasks();
      }
    }

    // Remove route, unmount, and drain everything: draft must remain cleared and checking=false.
    draft.clear();
    harness.aboutToDisappear();
    while (pending.length > 0) {
      const item = pending.shift();
      if (nextInt(2) === 0) item.g.reject(new Error('ssh_cancelled'));
      else if (item.kind === 'observe') item.g.resolve({ algorithm: 'ssh-ed25519', fingerprint: 'SHA256:' + 'E'.repeat(43) });
      else item.g.resolve();
      await flushMicrotasks();
    }

    assert.equal(draft.configured, false, `seed ${seed}: late testForward must not resurrect cleared route after unmount`);
    assert.equal(harness.checking, false, `seed ${seed}: checking must be false after unmount`);
    assert.equal(staleHostSaves, 0, `seed ${seed}: stale host from before serverChanged must never be saved`);
  }
});
