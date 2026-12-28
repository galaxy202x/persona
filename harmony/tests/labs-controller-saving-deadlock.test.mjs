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
  let state = seed >>> 0;
  return () => {
    state = (Math.imul(1664525, state) + 1013904223) >>> 0;
    return state / 0x100000000;
  };
}

class FakeHttpFailure extends Error {
  constructor(status, code, userMessage = '') {
    super(code || 'failed');
    this.status = status;
    this.code = code;
    this.userMessage = userMessage;
  }
}

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/')) {
      if (specifier.endsWith('/platform/HubTransport') || specifier === '../platform/HubTransport') {
        return { url: 'virtual:hub-transport', shortCircuit: true };
      }
      if (specifier === './HubRepository') {
        return { url: 'virtual:hub-repository', shortCircuit: true };
      }
      if (specifier === './ClientBootstrap') {
        return { url: 'virtual:client-bootstrap', shortCircuit: true };
      }
      if (specifier === './ClientModel') {
        return { url: 'virtual:client-model', shortCircuit: true };
      }
      if (specifier.startsWith('.')) {
        return resolveArkTSImport(specifier, context.parentURL);
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'virtual:hub-transport') {
      return {
        format: 'module',
        source: `export const HttpFailure = globalThis.__labsTestHttpFailure;`,
        shortCircuit: true
      };
    }
    if (url === 'virtual:hub-repository') {
      return {
        format: 'module',
        source: `export function segment(v) { return encodeURIComponent(String(v || '')); }`,
        shortCircuit: true
      };
    }
    if (url === 'virtual:client-bootstrap') {
      return {
        format: 'module',
        source: `export function managerHeaderMap(m) { return m ? { 'X-Persona-Manager': m } : undefined; }`,
        shortCircuit: true
      };
    }
    if (url === 'virtual:client-model') {
      return {
        format: 'module',
        source: `export class ClientModel {}`,
        shortCircuit: true
      };
    }
    if ((url.endsWith('.ets') || url.endsWith('.ts')) && url.includes('/entry/src/main/ets/')) {
      let src = readFileSync(new URL(url), 'utf8');
      src = src.replace(/@ObservedV2\b|@Trace\b/g, '');
      return {
        format: 'module',
        source: stripTypeScriptTypes(src, { mode: 'transform' }),
        shortCircuit: true
      };
    }
    return next(url, context);
  }
});

globalThis.__labsTestHttpFailure = FakeHttpFailure;
const { ClientAssistantLabsController } = await import('../entry/src/main/ets/models/ClientAssistantLabsController.ets');

function createHarness() {
  let generation = 1;
  let scope = 'hub-a:mgr-1';
  let revision = 0;
  const acceptedPayloads = [];
  const failures = [];
  let settingsAcceptedCount = 0;
  let refreshCount = 0;
  let refreshAssistantSettingsCount = 0;

  function createRepo() {
    const calls = [];
    const repo = {
      calls,
      call(path, method, body, op, admit, completedAsAck, acknowledged, emptyRequest, messageRequestBytes, extraHeaders) {
        const d = deferred();
        const entry = { path, method, body, op, admit, extraHeaders, deferred: d };
        calls.push(entry);
        return d.promise;
      }
    };
    return repo;
  }

  let repo = createRepo();

  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-a', manager: 'mgr-1' },
    rosterDefaultId: 'mgr-1',
    timelineHighlights: false,
    timelineHighlightsSupported: true,
    timelineHighlightsSaving: false,
    timelineHighlightsError: '',
    timelineHighlightsConflict: false,
    intelligentUIV1: false,
    intelligentUIV1Supported: true,
    intelligentUIV1Saving: false,
    intelligentUIV1Error: '',
    intelligentUIV1Conflict: false,
    visualAnswersDensity: 'auto',
    visualAnswersDensitySupported: true,
    visualAnswersDensitySaving: false,
    visualAnswersDensityError: '',
    visualAnswersDensityConflict: false,
    connectionGeneration: () => generation,
    scope: () => scope,
    acceptAssistantSettings(result, confirmedEdit = false, fullSnapshot = false) {
      acceptedPayloads.push({ result, confirmedEdit, fullSnapshot });
      if (fullSnapshot || Object.prototype.hasOwnProperty.call(result, 'timeline_highlights')) {
        model.timelineHighlightsSupported = typeof result.timeline_highlights === 'boolean';
        model.timelineHighlights = result.timeline_highlights === true;
      }
      if (fullSnapshot || Object.prototype.hasOwnProperty.call(result, 'intelligent_ui_v1')) {
        model.intelligentUIV1Supported = typeof result.intelligent_ui_v1 === 'boolean';
        model.intelligentUIV1 = result.intelligent_ui_v1 === true;
      }
      if (fullSnapshot || Object.prototype.hasOwnProperty.call(result, 'visual_answers_density')) {
        const v = result.visual_answers_density;
        model.visualAnswersDensitySupported = v === 'auto' || v === 'compact' || v === 'text_only';
        model.visualAnswersDensity = model.visualAnswersDensitySupported ? v : 'auto';
      }
    },
    refreshAssistantSettings: async () => {
      refreshAssistantSettingsCount++;
      return {};
    }
  };

  const host = {
    repository: () => repo,
    nextRevision: () => ++revision,
    revision: () => revision,
    owns: (g, s) => g === generation && s === scope,
    noteSettingsAccepted: () => { settingsAcceptedCount++; },
    refresh: () => { refreshCount++; },
    failure: (err) => { failures.push(err); }
  };

  const controller = new ClientAssistantLabsController(model, host);

  return {
    controller,
    model,
    host,
    acceptedPayloads,
    failures,
    getRepo: () => repo,
    getCounts: () => ({ settingsAcceptedCount, refreshCount, refreshAssistantSettingsCount, revision }),
    sameHubReconnect() {
      // Mirrors ClientConnectionController connect(keep = true): generation increments and repo rotates,
      // while *Saving flags and assistantLabsRevision are NOT reset.
      generation++;
      repo = createRepo();
      return repo;
    },
    switchHub(nextHub, nextManager = 'mgr-1') {
      // Mirrors ClientConnectionController connect(keep = false): resets Labs state and bumps revision.
      generation++;
      scope = `${nextHub}:${nextManager}`;
      model.profile = { id: nextHub, manager: nextManager };
      model.timelineHighlights = false;
      model.timelineHighlightsSupported = true;
      model.timelineHighlightsSaving = false;
      model.timelineHighlightsError = '';
      model.timelineHighlightsConflict = false;
      model.intelligentUIV1 = false;
      model.intelligentUIV1Supported = true;
      model.intelligentUIV1Saving = false;
      model.intelligentUIV1Error = '';
      model.intelligentUIV1Conflict = false;
      model.visualAnswersDensity = 'auto';
      model.visualAnswersDensitySupported = true;
      model.visualAnswersDensitySaving = false;
      model.visualAnswersDensityError = '';
      model.visualAnswersDensityConflict = false;
      revision++;
      repo = createRepo();
      return repo;
    },
    bumpExternalTodosRevision() {
      // Mirrors ClientModel.saveTodosV2AttentionPrefs incrementing assistantLabsRevision.
      revision++;
    }
  };
}

test('concurrent sibling Labs toggles do not deadlock *Saving or drop rollback/out-of-order updates', async () => {
  const h = createHarness();
  const repo = h.getRepo();

  const pTimeline = h.controller.setTimelineHighlights(true);
  const pUi = h.controller.setIntelligentUIV1(true);
  const pDensity = h.controller.setVisualAnswersDensity('compact');

  assert.equal(h.model.timelineHighlightsSaving, true);
  assert.equal(h.model.intelligentUIV1Saving, true);
  assert.equal(h.model.visualAnswersDensitySaving, true);
  assert.equal(repo.calls.length, 3);

  // Intelligent UI v1 resolves FIRST with a snapshot taken before timeline_highlights or density landed.
  repo.calls[1].deferred.resolve({
    manager: 'mgr-1',
    timeline_highlights: false,
    intelligent_ui_v1: true,
    visual_answers_density: 'auto'
  });
  assert.equal(await pUi, true);
  assert.equal(h.model.intelligentUIV1Saving, false);
  assert.equal(h.model.intelligentUIV1, true);
  // Sibling optimistic values must NOT be clobbered while their PUTs are still in flight.
  assert.equal(h.model.timelineHighlights, true);
  assert.equal(h.model.visualAnswersDensity, 'compact');

  // Timeline highlights PUT fails; it must roll back its own optimistic value and clear its saving lock.
  repo.calls[0].deferred.reject(new FakeHttpFailure(500, 'server_error', 'boom'));
  assert.equal(await pTimeline, false);
  assert.equal(h.model.timelineHighlightsSaving, false, 'timelineHighlightsSaving must unlock even after sibling toggles ran');
  assert.equal(h.model.timelineHighlights, false, 'failed toggle must roll back optimistic state');
  assert.equal(h.model.timelineHighlightsError, 'server_error');

  // Visual answers density resolves LAST with stale intelligent_ui_v1=false (server snapshot before pUi);
  // it must NOT overwrite the newer confirmed intelligent_ui_v1=true.
  repo.calls[2].deferred.resolve({
    manager: 'mgr-1',
    timeline_highlights: false,
    intelligent_ui_v1: false,
    visual_answers_density: 'compact'
  });
  assert.equal(await pDensity, true);
  assert.equal(h.model.visualAnswersDensitySaving, false);
  assert.equal(h.model.visualAnswersDensity, 'compact');
  // Note: pDensity started AFTER pUi, so its server snapshot reflects post-pUi state on server;
  // check the reverse out-of-order case below explicitly.
});

test('older sibling PUT resolving after a newer sibling PUT does not clobber the newer sibling value', async () => {
  const h = createHarness();
  const repo = h.getRepo();

  const pTimeline = h.controller.setTimelineHighlights(true);
  const pUi = h.controller.setIntelligentUIV1(true);

  // Newer call (pUi) resolves first and confirms intelligent_ui_v1 = true.
  repo.calls[1].deferred.resolve({
    manager: 'mgr-1',
    timeline_highlights: false,
    intelligent_ui_v1: true,
    visual_answers_density: 'auto'
  });
  assert.equal(await pUi, true);
  assert.equal(h.model.intelligentUIV1, true);
  assert.equal(h.model.intelligentUIV1Saving, false);

  // Older call (pTimeline) resolves second with a pre-pUi snapshot containing intelligent_ui_v1 = false.
  repo.calls[0].deferred.resolve({
    manager: 'mgr-1',
    timeline_highlights: true,
    intelligent_ui_v1: false,
    visual_answers_density: 'auto'
  });
  assert.equal(await pTimeline, true);
  assert.equal(h.model.timelineHighlights, true);
  assert.equal(h.model.timelineHighlightsSaving, false);
  assert.equal(h.model.intelligentUIV1, true, 'older sibling response must not overwrite newer confirmed intelligent_ui_v1');
});

test('same-Hub reconnect unlocks *Saving without clobbering post-reconnect toggles, and admit gates dispatch', async () => {
  const h = createHarness();
  const repo1 = h.getRepo();

  const p1 = h.controller.setTimelineHighlights(true);
  assert.equal(h.model.timelineHighlightsSaving, true);
  assert.equal(typeof repo1.calls[0].admit, 'function', 'PUT must supply an admit predicate');
  assert.equal(repo1.calls[0].admit(), true);

  // Disconnect then same-Hub reconnect (keep = true): generation increments, *Saving stays true until settled.
  h.model.connected = false;
  assert.equal(repo1.calls[0].admit(), false, 'admit must fail when disconnected');
  h.model.connected = true;
  const repo2 = h.sameHubReconnect();
  assert.equal(repo1.calls[0].admit(), false, 'admit must fail after generation/repo change');

  // Old request rejects when old repo closes -> must clear timelineHighlightsSaving so user is not deadlocked!
  repo1.calls[0].deferred.reject(new Error('closed'));
  assert.equal(await p1, false);
  assert.equal(h.model.timelineHighlightsSaving, false, 'same-Hub reconnect must not deadlock timelineHighlightsSaving');
  assert.equal(h.failures.length, 0, 'retired connection failure must not surface an error');

  // Now user switches Hub while a new toggle is in flight, and immediately starts a toggle on Hub B.
  const pA = h.controller.setIntelligentUIV1(true);
  const oldCallA = repo2.calls[0];
  const repoB = h.switchHub('hub-b', 'mgr-2');
  const pB = h.controller.setIntelligentUIV1(true);
  assert.equal(h.model.intelligentUIV1Saving, true);

  // Hub A's stale call settles while Hub B's call is still in flight -> must NOT clear Hub B's saving flag!
  oldCallA.deferred.reject(new Error('stale'));
  assert.equal(await pA, false);
  assert.equal(h.model.intelligentUIV1Saving, true, 'stale Hub A toggle must not clear Hub B saving flag');

  repoB.calls[0].deferred.resolve({
    manager: 'mgr-2',
    timeline_highlights: false,
    intelligent_ui_v1: true,
    visual_answers_density: 'auto'
  });
  assert.equal(await pB, true);
  assert.equal(h.model.intelligentUIV1Saving, false);
  assert.equal(h.model.intelligentUIV1, true);
});

test('external assistantLabsRevision bump from todosV2 save does not break in-flight Labs toggles', async () => {
  const h = createHarness();
  const repo = h.getRepo();

  const pDensity = h.controller.setVisualAnswersDensity('text_only');
  assert.equal(h.model.visualAnswersDensitySaving, true);
  h.bumpExternalTodosRevision();

  repo.calls[0].deferred.resolve({
    manager: 'mgr-1',
    timeline_highlights: false,
    intelligent_ui_v1: false,
    visual_answers_density: 'text_only'
  });
  assert.equal(await pDensity, true);
  assert.equal(h.model.visualAnswersDensitySaving, false);
  assert.equal(h.model.visualAnswersDensity, 'text_only');
});

test('seeded interleaving: 50 seeds of concurrent toggles, reconnects, Hub switches, and 409/errors never deadlock *Saving', async () => {
  const densities = ['auto', 'compact', 'text_only'];
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const h = createHarness();
    const pending = [];

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.22) {
        const nextVal = !h.model.timelineHighlights;
        const repo = h.getRepo();
        const before = repo.calls.length;
        const promise = h.controller.setTimelineHighlights(nextVal);
        if (repo.calls.length > before) {
          pending.push({ kind: 'tl', target: nextVal, manager: h.model.profile.manager, call: repo.calls[repo.calls.length - 1], promise });
        }
      } else if (r < 0.44) {
        const nextVal = !h.model.intelligentUIV1;
        const repo = h.getRepo();
        const before = repo.calls.length;
        const promise = h.controller.setIntelligentUIV1(nextVal);
        if (repo.calls.length > before) {
          pending.push({ kind: 'ui', target: nextVal, manager: h.model.profile.manager, call: repo.calls[repo.calls.length - 1], promise });
        }
      } else if (r < 0.64) {
        const nextVal = densities[Math.floor(rng() * densities.length)];
        const repo = h.getRepo();
        const before = repo.calls.length;
        const promise = h.controller.setVisualAnswersDensity(nextVal);
        if (repo.calls.length > before) {
          pending.push({ kind: 'density', target: nextVal, manager: h.model.profile.manager, call: repo.calls[repo.calls.length - 1], promise });
        }
      } else if (r < 0.74) {
        h.sameHubReconnect();
      } else if (r < 0.82) {
        h.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b', rng() < 0.5 ? 'mgr-1' : 'mgr-2');
      } else if (r < 0.88) {
        h.bumpExternalTodosRevision();
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        const outcome = rng();
        if (outcome < 0.5) {
          item.call.deferred.resolve({
            manager: item.manager,
            timeline_highlights: item.kind === 'tl' ? item.target : h.model.timelineHighlights,
            intelligent_ui_v1: item.kind === 'ui' ? item.target : h.model.intelligentUIV1,
            visual_answers_density: item.kind === 'density' ? item.target : h.model.visualAnswersDensity
          });
        } else if (outcome < 0.75) {
          item.call.deferred.reject(new FakeHttpFailure(409, 'configuration_conflict'));
        } else {
          item.call.deferred.reject(new FakeHttpFailure(500, 'network_error'));
        }
        await item.promise;
      }
    }

    // Drain all remaining in-flight promises in seeded order.
    while (pending.length > 0) {
      const idx = Math.floor(rng() * pending.length);
      const item = pending.splice(idx, 1)[0];
      if (rng() < 0.5) {
        item.call.deferred.resolve({
          manager: item.manager,
          timeline_highlights: item.kind === 'tl' ? item.target : false,
          intelligent_ui_v1: item.kind === 'ui' ? item.target : false,
          visual_answers_density: item.kind === 'density' ? item.target : 'auto'
        });
      } else {
        item.call.deferred.reject(new FakeHttpFailure(503, 'offline'));
      }
      await item.promise;
    }

    assert.equal(h.model.timelineHighlightsSaving, false, `seed=${seed}: timelineHighlightsSaving leaked true`);
    assert.equal(h.model.intelligentUIV1Saving, false, `seed=${seed}: intelligentUIV1Saving leaked true`);
    assert.equal(h.model.visualAnswersDensitySaving, false, `seed=${seed}: visualAnswersDensitySaving leaked true`);
  }
});
