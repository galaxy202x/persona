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

const standingAuth = await import('../entry/src/main/ets/core/StandingAuth.ts');

function compileSection(toastSpy, hapticSpy) {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/AlwaysGrantsSection.ets', import.meta.url),
    'utf8'
  );
  const helperStart = raw.indexOf('const notResetConversations');
  const structHeader = 'export struct AlwaysGrantsSection {';
  const structStart = raw.indexOf(structHeader);
  const buildStart = raw.indexOf('  build() {', structStart);
  assert.ok(helperStart > 0 && structStart > helperStart && buildStart > structStart);

  const helpers = raw.slice(helperStart, raw.indexOf('@ComponentV2', helperStart));
  const body = raw
    .slice(structStart + structHeader.length, buildStart)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const env = {
    ...standingAuth,
    Colors: { danger: '#f00' },
    DialogAlignment: { Center: 0 },
    nativeEnvironment: { isCompactSlab: false, dark: false },
    toastCenter: toastSpy,
    Haptics: hapticSpy,
    tr: (k) => k,
    trError: (k) => k
  };
  const js = stripTypeScriptTypes(
    `${helpers}\nclass Subject {${body}\n}`,
    { mode: 'transform' }
  );
  const Cls = new Function(...Object.keys(env), `${js}\nreturn Subject;`)(...Object.values(env));
  return { Cls, raw };
}

function createHarness(callImpl) {
  const toasts = [];
  const haptics = [];
  const dialogs = [];
  const toastSpy = {
    success: (m) => toasts.push({ kind: 'success', m }),
    error: (m) => toasts.push({ kind: 'error', m })
  };
  const hapticSpy = {
    success: () => haptics.push('success'),
    error: () => haptics.push('error'),
    tap: () => haptics.push('tap')
  };
  const { Cls } = compileSection(toastSpy, hapticSpy);

  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const model = {
    connected: true,
    profile: { id: 'hub-a', manager: 'mgr-1' },
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    operationBlocked: () => false,
    repo: () => ({ call: callImpl }),
    reconnect() { gen++; },
    switchHub(nextHub) {
      gen++;
      scope = `${nextHub}:mgr-1`;
      model.profile = { id: nextHub, manager: 'mgr-1' };
    }
  };

  const section = new Cls();
  section.model = model;
  section.conversationId = 'conv-a';
  section.getUIContext = () => ({
    showAlertDialog(opts) { dialogs.push(opts); }
  });
  return { model, section, toasts, haptics, dialogs };
}

test('loadGrants() clears loading across same-Hub reconnect and supplies admit predicate', async () => {
  const calls = [];
  const { model, section } = createHarness((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method: method || 'GET', admit, deferred: d });
    return d.promise;
  });

  section.aboutToAppear();
  assert.equal(section.loading, true);
  assert.equal(calls.length, 1);
  assert.equal(typeof calls[0].admit, 'function', 'loadGrants GET must pass an admit predicate');
  assert.equal(calls[0].admit(), true);

  // Same-Hub reconnect bumps generation without firing @Monitor.
  model.reconnect();
  assert.equal(calls[0].admit(), false, 'loadGrants admit must turn false after reconnect');
  calls[0].deferred.reject(new Error('closed'));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(section.loading, false, 'loading must not deadlock true after reconnect');
  section.aboutToDisappear();
});

test('stale revoke finally does not clear a newer conversation revokingHash for the same key_hash, and unmount suppresses late side effects', async () => {
  const calls = [];
  const { section, toasts, haptics, dialogs } = createHarness((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method: method || 'GET', admit, deferred: d });
    return d.promise;
  });

  section.aboutToAppear();
  calls[0].deferred.resolve({ grants: [{ key_hash: 'same-hash', tool_name: 'Bash', created_at: '' }] });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(section.grants.length, 1);

  // Start revoke on conv-a.
  section.confirmRevoke(section.grants[0]);
  assert.equal(dialogs.length, 1);
  dialogs[0].secondaryButton.action();
  assert.equal(section.revokingHash, 'same-hash');
  assert.equal(calls.length, 2);
  const revokeA = calls[1];

  // Switch to conv-b, which has a grant with the identical key_hash.
  section.conversationId = 'conv-b';
  section.onContextChanged();
  assert.equal(section.revokingHash, '');
  calls[2].deferred.resolve({ grants: [{ key_hash: 'same-hash', tool_name: 'Bash', created_at: '' }] });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  // Start revoke on conv-b.
  section.confirmRevoke(section.grants[0]);
  dialogs[1].secondaryButton.action();
  assert.equal(section.revokingHash, 'same-hash');
  assert.equal(calls.length, 4);
  const revokeB = calls[3];

  // Now conv-a's stale DELETE settles: must NOT clear conv-b's revokingHash!
  revokeA.deferred.resolve({ ok: true });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(
    section.revokingHash,
    'same-hash',
    'stale DELETE finally from conv-a must not clear conv-b active revokingHash'
  );

  // Unmount before conv-b settles: must suppress late toast/haptic and invalidate pending confirm dialog.
  section.aboutToDisappear();
  assert.equal(revokeB.admit(), false, 'unmount must invalidate in-flight DELETE admit');
  revokeB.deferred.resolve({ ok: true, restart_required: true });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(toasts.length, 0, 'late revoke completion after unmount must not fire toast');
  assert.equal(haptics.length, 0, 'late revoke completion after unmount must not fire haptics');
});

test('loadGrants() trims conversationId consistently when checking response freshness', async () => {
  const calls = [];
  const { section } = createHarness((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method: method || 'GET', admit, deferred: d });
    return d.promise;
  });

  section.conversationId = '  conv-trim  ';
  section.aboutToAppear();
  calls[0].deferred.resolve({ grants: [{ key_hash: 'k1', tool_name: 'Read', created_at: '' }] });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(section.grants?.length, 1, 'trimmed conversationId should accept its own GET response');
  assert.equal(section.loading, false);
  section.aboutToDisappear();
});

test('seeded interleaving: 50 seeds of loadGrants, confirmRevoke, conv/Hub switches, reconnects, and unmount maintain invariants', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const { model, section, toasts, dialogs } = createHarness((path, method, body, op, admit) => {
      const d = deferred();
      pending.push({
        path,
        method: method || 'GET',
        admit,
        hub: model.profile.id,
        conv: section.conversationId.trim(),
        deferred: d
      });
      return d.promise;
    });

    section.aboutToAppear();
    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.2) {
        section.conversationId = rng() < 0.5 ? 'conv-a' : 'conv-b';
        section.onContextChanged();
      } else if (r < 0.32) {
        model.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b');
        section.onContextChanged();
      } else if (r < 0.42) {
        model.reconnect();
      } else if (r < 0.50) {
        model.connected = !model.connected;
        section.onContextChanged();
      } else if (r < 0.62 && section.grants && section.grants.length > 0) {
        section.confirmRevoke(section.grants[0]);
      } else if (r < 0.72 && dialogs.length > 0) {
        const dlg = dialogs.splice(Math.floor(rng() * dialogs.length), 1)[0];
        if (rng() < 0.7) dlg.secondaryButton.action();
        else dlg.primaryButton.action();
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (item.method === 'GET') {
          if (rng() < 0.75) {
            item.deferred.resolve({
              grants: [{ key_hash: 'shared-hash', tool_name: `${item.hub}:${item.conv}`, created_at: '' }]
            });
          } else {
            item.deferred.reject(Object.assign(new Error('err'), { status: 500 }));
          }
        } else {
          if (rng() < 0.7) item.deferred.resolve({ ok: true, restart_required: false });
          else item.deferred.reject(new Error('fail'));
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    // Drain all remaining requests while mounted.
    while (pending.length > 0) {
      pending.shift().deferred.reject(new Error('drain'));
    }
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));

    assert.equal(section.loading, false, `seed=${seed}: loading deadlocked true`);
    assert.equal(section.revokingHash, '', `seed=${seed}: revokingHash deadlocked non-empty`);
    if (section.grants && section.grants.length > 0) {
      const expectedPrefix = `${model.profile.id}:${section.conversationId.trim()}`;
      assert.equal(
        section.grants[0].tool_name,
        expectedPrefix,
        `seed=${seed}: cross-scope grant leaked (${section.grants[0].tool_name} under ${expectedPrefix})`
      );
    }

    const toastsBeforeUnmount = toasts.length;
    section.aboutToDisappear();
    for (const dlg of dialogs) dlg.secondaryButton.action();
    await new Promise((r) => setImmediate(r));
    assert.equal(toasts.length, toastsBeforeUnmount, `seed=${seed}: dialog after unmount triggered side effects`);
  }
});
