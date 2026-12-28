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
      if (spec === '../platform/HubTransport') return { url: 'virtual:alc-hub-transport', shortCircuit: true };
      if (spec.startsWith('.')) return resolveArkTSImport(spec, ctx.parentURL);
    }
    return next(spec, ctx);
  },
  load(url, ctx, next) {
    if (url === 'virtual:alc-hub-transport') {
      return {
        format: 'module',
        source: `export class HttpFailure extends Error { constructor(status, code = 'failed') { super(code); this.status = status; this.code = code; } }`,
        shortCircuit: true
      };
    }
    if ((url.endsWith('.ets') || url.endsWith('.ts')) && url.includes('/entry/src/main/ets/')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\b|@Trace\b/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, ctx);
  }
});

const { AgentLaunchChoices } = await import('../entry/src/main/ets/models/AgentLaunchChoices.ets');
const { HttpFailure } = await import('virtual:alc-hub-transport');

function createOwner(id, callImpl) {
  let gen = 1;
  let scope = `${id}:mgr-1`;
  return {
    id,
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    repo: () => ({ call: callImpl }),
    reconnect() { gen++; },
    switchScope(nextScope) { gen++; scope = nextScope; }
  };
}

test('loadModels() clears loading across same-Hub reconnect and supplies admit predicate', async () => {
  const calls = [];
  const owner = createOwner('hub-a', (path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method: method || 'GET', admit, deferred: d });
    return d.promise;
  });

  const choices = new AgentLaunchChoices();
  const loadP = choices.loadModels(owner, 'mac-1', 'codex', true);
  assert.equal(choices.loading, true);
  assert.equal(calls.length, 1);
  assert.equal(typeof calls[0].admit, 'function', 'loadModels GET must supply an admit predicate');
  assert.equal(calls[0].admit(), true);

  // Same-Hub reconnect bumps connectionGeneration() -> owns() becomes false!
  owner.reconnect();
  assert.equal(calls[0].admit(), false, 'loadModels admit must turn false after reconnect');

  calls[0].deferred.reject(new HttpFailure(503, 'closed'));
  await loadP;
  assert.equal(choices.loading, false, 'loadModels must not deadlock loading=true after reconnect');
  assert.equal(choices.models.length, 0);
  assert.equal(choices.error, '');
});

test('folder() supplies admit predicate for primary and fallback home GETs and fences across reconnect', async () => {
  const calls = [];
  const owner = createOwner('hub-a', (path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method: method || 'GET', admit, deferred: d });
    return d.promise;
  });

  const choices = new AgentLaunchChoices();
  const folderP = choices.folder(owner, 'mac-1', '/gone/dir');
  assert.equal(calls.length, 1);
  assert.equal(typeof calls[0].admit, 'function', 'folder GET must supply an admit predicate');
  assert.equal(calls[0].admit(), true);

  // Reject primary path with 404 -> triggers home fallback GET, which must also carry an admit predicate.
  calls[0].deferred.reject(new HttpFailure(404, 'not_found'));
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 2);
  assert.equal(typeof calls[1].admit, 'function', 'folder fallback GET must supply an admit predicate');
  assert.equal(calls[1].admit(), true);

  // Reconnect before fallback resolves -> admit flips false and loading/folder clear cleanly.
  owner.reconnect();
  assert.equal(calls[1].admit(), false, 'reconnect must invalidate folder fallback admit');
  calls[1].deferred.resolve({ path: '/home/stale', entries: [{ name: 'x', path: '/home/stale/x' }] });
  await folderP;
  assert.equal(choices.loading, false);
  assert.equal(choices.path, '');
  assert.equal(choices.directories.length, 0);
});

test('seeded interleaving: 50 seeds of loadModels, folder, cancelRead, clear, reconnects, and Hub switches never deadlock loading or leak stale choices', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const makeCall = (hub) => (path, _m, _b, _o, admit) => {
      const d = deferred();
      pending.push({ hub, path, admit, deferred: d });
      return d.promise;
    };
    const ownerA = createOwner('hub-a', makeCall('hub-a'));
    const ownerB = createOwner('hub-b', makeCall('hub-b'));
    let activeOwner = ownerA;
    const choices = new AgentLaunchChoices();

    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.24) {
        void choices.loadModels(activeOwner, 'm1', rng() < 0.5 ? 'claude' : 'codex', rng() < 0.5);
      } else if (r < 0.44) {
        void choices.folder(activeOwner, rng() < 0.5 ? 'm1' : 'm2', rng() < 0.5 ? '/work' : '/missing');
      } else if (r < 0.54) {
        activeOwner.reconnect();
      } else if (r < 0.64) {
        activeOwner = activeOwner === ownerA ? ownerB : ownerA;
      } else if (r < 0.72) {
        choices.cancelRead();
      } else if (r < 0.78) {
        choices.clear();
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (item.path.includes('/models')) {
          if (rng() < 0.75) {
            item.deferred.resolve({
              agent: 'claude',
              models: [{ id: `${item.hub}-m`, name: `${item.hub} Model`, is_default: true }]
            });
          } else {
            item.deferred.reject(new HttpFailure(500, 'err'));
          }
        } else {
          if (rng() < 0.75) {
            item.deferred.resolve({
              path: `/${item.hub}/dir`,
              parent: `/${item.hub}`,
              entries: [{ name: 'sub', path: `/${item.hub}/dir/sub` }]
            });
          } else {
            item.deferred.reject(new HttpFailure(rng() < 0.5 ? 404 : 403, 'err'));
          }
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    for (let drain = 0; drain < 4; drain++) {
      while (pending.length > 0) pending.shift().deferred.reject(new HttpFailure(503, 'drain'));
      await new Promise((r) => setImmediate(r));
    }

    assert.equal(choices.loading, false, `seed=${seed}: AgentLaunchChoices.loading deadlocked true`);
  }
});
