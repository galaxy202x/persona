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
    if (ctx.parentURL?.includes('/entry/src/main/ets/')) {
      if (spec.startsWith('.')) return resolveArkTSImport(spec, ctx.parentURL);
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

function compilePage() {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/SshSettingsPage.ets', import.meta.url),
    'utf8'
  );
  const header = 'export struct SshSettingsPage {';
  const start = raw.indexOf(header);
  const stop = raw.indexOf('  build() {', start);
  assert.ok(start > 0 && stop > start);
  const body = raw
    .slice(start + header.length, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const env = {
    nativeEnvironment: { isCompactSlab: false, dark: false },
    tr: (k) => k
  };
  const js = stripTypeScriptTypes(`class Subject {${body}\n}`, { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), `${js}\nreturn Subject;`)(...Object.values(env));
  return { Cls, raw };
}

const { Cls: SshSettingsPage, raw: sshRaw } = compilePage();

function makeConfig(overrides = {}) {
  const base = {
    enabled: true,
    sshHost: 'bastion-a.example.com',
    sshPort: 22,
    username: 'alice',
    hostKey: 'SHA256:AAAA',
    routePolicy: 'always',
    forwardHost: '127.0.0.1',
    forwardPort: 18660,
    keyRef: 'ref-a',
    ...overrides
  };
  const wrap = (obj) => ({
    ...obj,
    destination() {
      return { host: this.forwardHost || '127.0.0.1', port: this.forwardPort || 18660 };
    },
    copy() {
      return wrap({ ...this });
    }
  });
  return wrap(base);
}

function makeTunnel(name, cfg, saveImpl, disableImpl) {
  return {
    name,
    loaded: true,
    phase: 'idle',
    error: '',
    configuration: cfg,
    profileAddress: () => 'https://127.0.0.1:18660',
    save: (config, key, phrase, confirmed, admit) => saveImpl(name, config, key, phrase, confirmed, admit),
    disable: () => disableImpl(name)
  };
}

function createHarness(saveImpl, disableImpl) {
  const dialogs = [];
  let savedCount = 0;
  const tunnelA = makeTunnel('hub-a', makeConfig({ sshHost: 'bastion-a.example.com', hostKey: 'SHA256:AAA' }), saveImpl, disableImpl);
  const tunnelB = makeTunnel('hub-b', makeConfig({ sshHost: 'bastion-b.example.com', hostKey: 'SHA256:BBB' }), saveImpl, disableImpl);

  const page = new SshSettingsPage();
  page.tunnel = tunnelA;
  page.active = true;
  page.onSaved = () => { savedCount++; };
  page.getUIContext = () => ({
    showAlertDialog(opts) { dialogs.push(opts); }
  });
  return { page, tunnelA, tunnelB, dialogs, getSavedCount: () => savedCount };
}

test('SshSettingsPage monitors tunnel changes and clears Hub A secrets/form fields on Hub switch', () => {
  assert.match(sshRaw, /@Monitor\([^)]*'tunnel'[^)]*\)/, 'SshSettingsPage must monitor tunnel param changes');

  const { page, tunnelB } = createHarness(async () => {}, async () => {});
  page.aboutToAppear();
  page.privateKey = 'SECRET-KEY-FROM-HUB-A';
  page.passphrase = 'SECRET-PASS-FROM-HUB-A';
  page.error = 'old_error';

  // Switch tunnel from Hub A to Hub B (both loaded === true).
  page.tunnel = tunnelB;
  page.loadedChanged();
  assert.equal(page.privateKey, '', 'Hub switch must wipe Hub A privateKey');
  assert.equal(page.passphrase, '', 'Hub switch must wipe Hub A passphrase');
  assert.equal(page.sshHost, 'bastion-b.example.com', 'Hub switch must restore Hub B sshHost');
  assert.equal(page.hostKey, 'SHA256:BBB', 'Hub switch must restore Hub B hostKey');
  assert.equal(page.error, '', 'Hub switch must clear stale error');
  page.aboutToDisappear();
});

test('confirmSave() dialog is fenced against concurrent disable/alwaysChanged and post-open hostKey edits (U1)', async () => {
  const saves = [];
  const disables = [];
  const { page, dialogs } = createHarness(
    (name, config, key, phrase, confirmed, admit) => {
      const d = deferred();
      saves.push({ name, config, key, phrase, admit, deferred: d });
      return d.promise;
    },
    (name) => {
      const d = deferred();
      disables.push({ name, deferred: d });
      return d.promise;
    }
  );

  page.aboutToAppear();
  page.privateKey = 'KEY-1';
  // Open verification dialog for bastion-a / SHA256:AAA.
  page.confirmSave();
  assert.equal(dialogs.length, 1);

  // While dialog is open, user starts disable().
  const disablePromise = page.disable();
  assert.equal(page.busy, true);
  assert.equal(disables.length, 1);

  // Duplicate disable() while busy must be rejected!
  void page.disable();
  assert.equal(disables.length, 1, 'disable() while busy must not issue concurrent disable');

  // Confirming the open Save dialog while disable() is in flight must NOT start concurrent save()!
  dialogs[0].secondaryButton.action();
  assert.equal(saves.length, 0, 'confirmSave dialog must not run save() while disable() is in flight');

  disables[0].deferred.resolve();
  await disablePromise;
  assert.equal(page.busy, false);

  // Even after disable completes, confirming the stale pre-disable dialog must fail closed!
  dialogs[0].secondaryButton.action();
  assert.equal(saves.length, 0, 'stale confirmSave dialog from before disable() must remain invalidated');

  // Open a fresh dialog, mutate hostKey before confirming -> U1 must fail closed!
  page.confirmSave();
  assert.equal(dialogs.length, 2);
  page.hostKey = 'SHA256:TAMPERED';
  dialogs[1].secondaryButton.action();
  assert.equal(saves.length, 0, 'confirmSave dialog must fail closed if hostKey changed after verification dialog opened');
  page.aboutToDisappear();
});

test('seeded interleaving: 50 seeds of confirmSave, alwaysChanged, disable, visibility/tunnel switches never leak secrets or deadlock busy', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const { page, tunnelA, tunnelB, dialogs } = createHarness(
      (name, config, key, phrase, confirmed, admit) => {
        const d = deferred();
        pending.push({ kind: 'save', name, key, admit, deferred: d });
        return d.promise;
      },
      (name) => {
        const d = deferred();
        pending.push({ kind: 'disable', name, deferred: d });
        return d.promise;
      }
    );

    page.aboutToAppear();
    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.16) {
        page.privateKey = `KEY-${page.tunnel.name}`;
        page.passphrase = `PASS-${page.tunnel.name}`;
      } else if (r < 0.30) {
        page.tunnel = page.tunnel === tunnelA ? tunnelB : tunnelA;
        page.loadedChanged();
        assert.equal(page.privateKey, '', `seed=${seed}: privateKey leaked across tunnel switch`);
        assert.equal(page.passphrase, '', `seed=${seed}: passphrase leaked across tunnel switch`);
      } else if (r < 0.42) {
        page.active = !page.active;
        page.visibilityChanged();
      } else if (r < 0.52) {
        page.confirmSave();
      } else if (r < 0.62) {
        void page.disable();
      } else if (r < 0.72) {
        page.alwaysChanged(!page.always);
      } else if (r < 0.82 && dialogs.length > 0) {
        const dlg = dialogs.splice(Math.floor(rng() * dialogs.length), 1)[0];
        if (rng() < 0.7) dlg.secondaryButton.action();
        else dlg.primaryButton.action();
      } else if (pending.length > 0) {
        const item = pending.splice(Math.floor(rng() * pending.length), 1)[0];
        if (rng() < 0.7) item.deferred.resolve();
        else item.deferred.reject(new Error('ssh_failed'));
      }
      await new Promise((r) => setImmediate(r));
    }

    while (pending.length > 0) pending.shift().deferred.reject(new Error('drain'));
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));

    assert.equal(page.busy, false, `seed=${seed}: busy deadlocked true`);
    page.aboutToDisappear();
    assert.equal(page.privateKey, '', `seed=${seed}: privateKey leaked after unmount`);
    assert.equal(page.passphrase, '', `seed=${seed}: passphrase leaked after unmount`);
  }
});
