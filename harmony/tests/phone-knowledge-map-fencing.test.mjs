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

const outlineCore = await import('../entry/src/main/ets/core/KnowledgeMapOutline.ts');
const { KnowledgeMapData, PhoneKnowledgeSelectionModel } = await import('../entry/src/main/ets/models/PhoneKnowledgeSelection.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

function compileMap() {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/PhoneKnowledgeMap.ets', import.meta.url),
    'utf8'
  );
  const helperStart = raw.indexOf('class MapScene');
  const compIdx = raw.indexOf('@ComponentV2', helperStart);
  const header = 'export struct PhoneKnowledgeMap {';
  const start = raw.indexOf(header, compIdx);
  const stop = raw.indexOf('  @Builder modes()', start);
  assert.ok(helperStart > 0 && compIdx > helperStart && start > compIdx && stop > start);

  const helpers = raw.slice(helperStart, compIdx);
  const body = raw
    .slice(start + header.length, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const env = {
    ...outlineCore,
    KnowledgeMapData,
    PhoneKnowledgeSelectionModel,
    ResourceRow,
    Colors: { positive: '#0a0', workingMark: '#fa0', link: '#00f' },
    Tokens: { interfaceFontVp: (p) => `${p}vp`, interfaceScaleFor: () => 1 },
    nativeEnvironment: { fontScale: 1, isCompactSlab: false, dark: false },
    tr: (k) => k
  };
  const js = stripTypeScriptTypes(`${helpers}\nclass Subject {${body}\n}`, { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), `${js}\nreturn Subject;`)(...Object.values(env));
  return { Cls, raw };
}

const { Cls: PhoneKnowledgeMap, raw: mapRaw } = compileMap();

function createHarness(callImpl) {
  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const openedEntries = [];
  const model = {
    connected: true,
    language: 'en',
    profile: { id: 'hub-a', manager: 'mgr-1' },
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    observeEvents: () => () => {},
    reportError: () => {},
    repo: () => ({ call: callImpl }),
    reconnect() { gen++; },
    switchHub(nextHub) {
      gen++;
      scope = `${nextHub}:mgr-1`;
      model.profile = { id: nextHub, manager: 'mgr-1' };
    }
  };

  const view = new PhoneKnowledgeMap();
  view.model = model;
  view.onEntry = (row) => openedEntries.push(row);
  view.onSelection = () => {};
  return { model, view, openedEntries };
}

test('same-Hub reconnect does not permanently brick mode switches, Retry, or node interactions', async () => {
  const { model, view, openedEntries } = createHarness(async (path) => {
    if (path.startsWith('/api/v1/kb/topics?')) {
      return { items: [{ id: 't1', name: 'Topic One' }] };
    }
    if (path.startsWith('/api/v1/kb/topics/t1')) {
      return { detail: { id: 't1', name: 'Topic One', points: [{ kind: 'fact', text: 'Point A' }] } };
    }
    if (path.startsWith('/api/v1/kb/projects?')) {
      return { items: [{ id: 'p1', name: 'Project One', status: 'active' }] };
    }
    if (path.startsWith('/api/v1/kb/projects/p1')) {
      return { detail: { id: 'p1', name: 'Project One', status: 'active', summary: 'Active project' } };
    }
    if (path.startsWith('/api/v1/assistant')) {
      return { kb_topics: true };
    }
    return { items: [] };
  });

  view.aboutToAppear();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(view.busy, false);
  assert.equal(view.problem, false);
  assert.ok(view.lines.length > 0, 'initial topics outline must load');

  // Same-Hub reconnect bumps connectionGeneration() without firing @Monitor('model.profile', 'model.connected').
  model.reconnect();

  // Switching to Projects tab after reconnect must succeed instead of failing permanently with problem=true!
  await view.selectMode('projects');
  assert.equal(view.problem, false, 'selectMode(projects) must recover after same-Hub reconnect');
  assert.ok(view.lines.length > 0, 'projects outline must render after same-Hub reconnect');

  // Tapping an entry after reconnect must still work!
  view.openEntry('projects', 'p1', 'Project One');
  assert.equal(openedEntries.length, 1, 'openEntry must remain responsive after same-Hub reconnect');
  view.aboutToDisappear();
});

test('PhoneKnowledgeMap monitors model, fences post-unmount ownerChanged, and handles reader.open() rejections cleanly', async () => {
  assert.match(mapRaw, /@Monitor\([^)]*'model'[^)]*\)/, 'PhoneKnowledgeMap must monitor model param replacement');

  let openCalls = 0;
  let rejectNextOpen = false;
  const { model, view } = createHarness(async () => ({ items: [] }));
  const origOpen = view.reader.open.bind(view.reader);
  view.reader.open = async (client, mapOnly) => {
    openCalls++;
    if (rejectNextOpen) {
      rejectNextOpen = false;
      throw new Error('open_failed');
    }
    return origOpen(client, mapOnly);
  };

  view.aboutToAppear();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(openCalls, 1);

  // If reader.open rejects on Hub switch, busy must clear to false and problem must become true (no unhandled rejection).
  rejectNextOpen = true;
  model.switchHub('hub-b');
  view.ownerChanged();
  assert.equal(view.busy, true, 'Hub switch begin() must set busy=true immediately instead of flashing empty state');
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(view.busy, false, 'rejected reader.open must clear busy to false');
  assert.equal(view.problem, true, 'rejected reader.open must surface problem=true for Retry');

  // Unmount: a stray ownerChanged() after aboutToDisappear() must NOT reopen reader!
  const opensBeforeUnmount = openCalls;
  view.aboutToDisappear();
  model.switchHub('hub-a');
  view.ownerChanged();
  await new Promise((r) => setImmediate(r));
  assert.equal(openCalls, opensBeforeUnmount, 'ownerChanged after unmount must not reopen reader');
});

test('seeded interleaving: 50 seeds of mode switches, refreshes, reconnects, Hub switches, and unmount maintain invariants', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const { model, view } = createHarness((path) => {
      const d = deferred();
      pending.push({ path, hub: model.profile.id, deferred: d });
      return d.promise;
    });

    view.aboutToAppear();
    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.20) {
        model.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b');
        view.ownerChanged();
      } else if (r < 0.34) {
        model.reconnect();
      } else if (r < 0.44) {
        model.connected = !model.connected;
        view.ownerChanged();
      } else if (r < 0.62) {
        void view.selectMode(rng() < 0.5 ? 'topics' : 'projects', rng() < 0.4);
      } else if (pending.length > 0) {
        const item = pending.splice(Math.floor(rng() * pending.length), 1)[0];
        if (rng() < 0.8) {
          if (item.path.includes('/api/v1/assistant')) {
            item.deferred.resolve({ kb_topics: true });
          } else if (/\/kb\/(topics|projects)\//.test(item.path)) {
            item.deferred.resolve({ detail: { id: 'id1', name: `${item.hub}-item`, status: 'active' } });
          } else {
            item.deferred.resolve({ items: [{ id: 'id1', name: `${item.hub}-item`, status: 'active' }] });
          }
        } else {
          item.deferred.reject(new Error('net_err'));
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    for (let drain = 0; drain < 6; drain++) {
      while (pending.length > 0) pending.shift().deferred.reject(new Error('drain'));
      await new Promise((r) => setImmediate(r));
    }

    assert.equal(view.busy, false, `seed=${seed}: busy deadlocked true`);
    if (view.lines.length > 0) {
      assert.ok(
        view.lines[0].node.title.startsWith(model.profile.id) || view.lines[0].node.title === 'map_projects_active',
        `seed=${seed}: cross-Hub node leaked (${view.lines[0].node.title} under ${model.profile.id})`
      );
    }
    view.aboutToDisappear();
    assert.equal(view.busy, false, `seed=${seed}: busy leaked after unmount`);
  }
});
