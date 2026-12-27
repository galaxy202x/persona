import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});

const { UIPlacementReads } = await import('../entry/src/main/ets/core/UIPlacementReads.ts');
const fixture = JSON.parse(readFileSync(new URL('../../spec/fixtures/ui-placements/wire.json', import.meta.url), 'utf8')).cases[0];
const { layout, recommendation } = fixture.input;
const { owner } = layout;
const feature = 'ui_placements_v1';
const presentation = 'ui_placements_entry_presentation_v1';
const hello = (identity = owner, features = [feature]) => ({
  hub_id: identity.hub_scope, ui_placements_owner: identity, features,
});
const response = (identity = owner, revision = layout.revision) => ({
  layout: { ...layout, owner: identity, revision }, recommendation,
});
const unavailable = async () => { throw Object.assign(new Error('offline'), { status: 503 }); };
const event = { type: 'ui_placements_changed', ...fixture.expected.invalidation };
const patch = (revision = layout.revision, identity = owner) => ({
  owner: identity, revision, operations: [{
    op: 'set_visibility', target: { scope: 'harmony:compact', region_id: 'core/conversation.header', id: 'core/conversation.topics' },
    visibility: 'hidden',
  }],
});

test('first paint uses bundled defaults while the first read is pending', async () => {
  let current, resolveRead;
  const reads = new UIPlacementReads(value => { current = value; });
  const reading = reads.connect(hello(), owner.hub_scope, () => new Promise(resolve => { resolveRead = resolve; }));
  assert.equal(current, undefined);
  resolveRead(response());
  await reading;
  assert.deepEqual(current, response());
});

test('the negotiated view follows reads, writes and post-write rereads, and never leaks into a downgraded connection', async () => {
  let current;
  let serverRevision = layout.revision;
  const requests = [];
  const reads = new UIPlacementReads(value => { current = value; });
  const get = async view => { requests.push(['GET', view]); return response(owner, serverRevision); };
  const write = async (request, view) => {
    requests.push(['PATCH', view]);
    serverRevision = 'saved';
    return response(owner, serverRevision);
  };
  const target = { scope: 'harmony:compact', region_id: 'core/composer.actions', id: 'core/composer.model' };
  const set = { op: 'set_entry_variant', target, variant: 'compact' };
  await reads.connect(hello(owner, [presentation]), owner.hub_scope, get, write);
  assert.deepEqual(requests, []);
  await reads.connect(hello(owner, [feature, presentation]), owner.hub_scope, get, write);
  assert.equal(current.entryPresentation, true);
  assert.ok(await reads.patch({ ...patch(), operations: [set] }));
  assert.equal(current.entryPresentation, true);
  assert.equal(current.layout.revision, 'saved');
  await reads.invalidate(event);
  await reads.connect(hello(), owner.hub_scope, unavailable, write);
  assert.ok(!current?.entryPresentation);
  serverRevision = layout.revision;
  await reads.connect(hello(), owner.hub_scope, get, write);
  for (const operation of [set, { op: 'set_slot', target, slot: 'in-composer' },
    { op: 'clear_override', target, leaf: 'entry_variant' }, { op: 'clear_override', target, leaf: 'slot' }]) {
    assert.equal(await reads.patch({ ...patch(), operations: [...patch().operations, operation] }), false);
  }
  assert.ok(await reads.patch(patch()));
  assert.deepEqual(requests, [
    ['GET', presentation], ['PATCH', presentation], ['GET', presentation], ['GET', presentation],
    ['GET', ''], ['PATCH', ''], ['GET', ''],
  ]);
});

test('older and unverified Hubs do not probe the route or reuse a snapshot', async () => {
  let current, gets = 0;
  const reads = new UIPlacementReads(value => { current = value; });
  const get = async () => { gets++; return response(); };
  await reads.connect(hello(), owner.hub_scope, get);
  assert.equal(gets, 1);
  for (const greeting of [
    { hub_id: owner.hub_scope, features: [] },
    { hub_id: owner.hub_scope, features: [feature] },
    hello({ ...owner, kind: 'future' }),
    { ...hello(), hub_id: 'unexpected-hub' },
  ]) {
    await reads.connect(greeting, owner.hub_scope, get);
    await reads.invalidate(event);
    assert.equal(gets, 1);
    assert.equal(current, undefined);
  }
});

test('503 and malformed replies only fall back to the same Hub and carrier', async () => {
  let current;
  const reads = new UIPlacementReads(value => { current = value; });
  await reads.connect(hello(), owner.hub_scope, unavailable);
  assert.equal(current, undefined, 'a cold failure uses the native default');
  await reads.connect(hello(), owner.hub_scope, async () => response());
  await reads.connect(hello(), owner.hub_scope, unavailable);
  assert.deepEqual(current, response());
  await reads.connect(hello(), owner.hub_scope, async () => ({ layout: { owner } }));
  assert.deepEqual(current, response());

  const otherCarrier = { ...owner, manager_id: 'other-carrier' };
  await reads.connect(hello(otherCarrier), owner.hub_scope, async () => response());
  assert.equal(current, undefined, 'a reply from the old carrier is discarded');
  const otherHub = { ...owner, hub_scope: 'other-hub' };
  await reads.connect(hello(otherHub), otherHub.hub_scope, unavailable);
  assert.equal(current, undefined, 'an identical Manager ID on a different Hub cannot hit the cache');

  let offlineReads = 0;
  const getWhileOffline = async () => { offlineReads++; return response(); };
  await reads.connect(hello(owner, []), owner.hub_scope, getWhileOffline);
  assert.deepEqual(current, response(), 'offline hello still names the unchanged carrier');
  reads.forgetHub(owner.hub_scope);
  await reads.connect(hello(owner, []), owner.hub_scope, getWhileOffline);
  assert.equal(current, undefined, 'forget removes matching cached values');
  assert.equal(offlineReads, 0);
});

test('the Hub roster can reenable reads when the announced carrier comes back', async () => {
  let current, gets = 0;
  const reads = new UIPlacementReads(value => { current = value; });
  await reads.connect(hello(owner, []), owner.hub_scope, async () => { gets++; return response(); });
  await reads.setCarrierAvailable('displayed-assistant', true);
  assert.equal(gets, 0);
  await reads.setCarrierAvailable(owner.manager_id, true);
  assert.equal(gets, 1);
  assert.deepEqual(current, response());
  await reads.setCarrierAvailable(owner.manager_id, false);
  await reads.invalidate(event);
  assert.equal(gets, 1);
  assert.deepEqual(current, response());
});

test('only a matching public invalidation rereads the route and bursts catch up after a pending read', async () => {
  const seen = [];
  let gets = 0, finishFirst;
  const reads = new UIPlacementReads(value => { if (value) seen.push(value.layout.revision); });
  const started = reads.connect(hello(), owner.hub_scope, async () => {
    gets++;
    if (gets === 1) return await new Promise(resolve => { finishFirst = resolve; });
    return response(owner, 'after-invalidation');
  });
  for (const other of [{ kind: 'assistant_private' }, { manager_id: 'other' }, { hub_scope: 'other-hub' }]) {
    await reads.invalidate({ ...event, owner: { ...owner, ...other } });
  }
  assert.equal(gets, 1);
  await reads.invalidate(event);
  await reads.invalidate(event);
  finishFirst(response());
  await started;
  assert.equal(gets, 2);
  assert.deepEqual(seen, ['after-invalidation']);
  await reads.invalidate(event);
  assert.equal(gets, 3);
});

test('a late completion after a Hub switch neither publishes nor populates the cache', async () => {
  let current, finishOld;
  const reads = new UIPlacementReads(value => { current = value; });
  const pending = reads.connect(hello(), owner.hub_scope, () => new Promise(resolve => { finishOld = resolve; }));
  const otherHub = { ...owner, hub_scope: 'other-hub' };
  await reads.connect(hello(otherHub), otherHub.hub_scope, async () => response(otherHub));
  finishOld(response());
  await pending;
  assert.deepEqual(current, response(otherHub));
  await reads.connect(hello(owner, []), owner.hub_scope, unavailable);
  assert.equal(current, undefined);
});

test('a pending PATCH keeps the last canonical layout, previews the receipt, and actively rereads authoritative state', async () => {
  let current, status, finishPatch, finishReread, writes = 0, gets = 0;
  const reads = new UIPlacementReads(value => { current = value; }, value => { status = value; });
  const authoritative = {
    layout: response(owner, 'committed').layout,
    recommendation: { ...recommendation, digest: 'authoritative-digest' },
  };
  const get = async () => {
    gets++;
    if (gets === 1) return response();
    return new Promise(resolve => { finishReread = resolve; });
  };
  const write = request => {
    writes++;
    assert.deepEqual(request, patch());
    return new Promise(resolve => { finishPatch = resolve; });
  };
  const starting = reads.connect(hello(), owner.hub_scope, get, write);
  await reads.patch(patch());
  assert.equal(writes, 0, 'a greeting alone cannot authorize a write');
  await starting;
  await reads.patch(patch('stale'));
  await reads.patch(patch(layout.revision, { ...owner, manager_id: 'displayed-assistant' }));
  assert.equal(writes, 0, 'only the current public owner and its fresh revision can be edited');
  const saving = reads.patch(patch());
  assert.equal(status, 'saving');
  assert.deepEqual(current, response());
  await reads.patch(patch());
  assert.equal(writes, 1);
  finishPatch({ layout: response(owner, 'committed').layout });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(gets, 2, 'write success triggers an active reread even without any invalidation event');
  assert.equal(current.layout.revision, 'committed', 'instant preview stays visible while the reread is in flight');
  assert.equal(current.recommendation.digest, recommendation.digest, 'preview retains prior recommendation until GET settles');
  assert.equal(await reads.patch(patch('committed')), false, 'concurrent writes stay blocked until the reread completes');
  finishReread(authoritative);
  assert.equal(await saving, true);
  assert.equal(status, 'ready');
  assert.deepEqual(current, authoritative, 'authoritative GET replaces the preview');
});

test('409 and placement conflict codes reread once and require a fresh user action', async () => {
  for (const error of [{ status: 409 }, { code: 'revision_conflict' }, { code: 'recommendation_conflict' },
    { code: 'anchor_unavailable' }, { status: 403, code: 'owner_mismatch' }]) {
    let current, status, gets = 0;
    const sent = [];
    const reads = new UIPlacementReads(value => { current = value; }, value => { status = value; });
    await reads.connect(hello(), owner.hub_scope, async () => response(owner, gets++ === 0 ? layout.revision : 'latest'),
      async request => {
        sent.push(request.revision);
        if (sent.length === 1) throw error;
        return { layout: response(owner, 'committed').layout };
      });
    await reads.patch(patch());
    assert.equal(status, 'conflict');
    assert.deepEqual(current, response(owner, 'latest'));
    assert.equal(gets, 2);
    await reads.patch(patch());
    assert.deepEqual(sent, [layout.revision]);
    await reads.patch(patch(current.layout.revision));
    assert.deepEqual(sent, [layout.revision, 'latest']);
    assert.equal(status, 'ready');
  }
});

test('503 and older Hubs block writes even when an old snapshot was editable', async () => {
  let current, status, gets = 0, writes = 0;
  const reads = new UIPlacementReads(value => { current = value; }, value => { status = value; });
  const get = async () => response(owner, gets++ === 0 ? layout.revision : 'recovered');
  const write = async () => { writes++; return unavailable(); };
  await reads.connect(hello(), owner.hub_scope, get, write);
  await reads.patch(patch());
  assert.equal(status, 'unavailable');
  assert.deepEqual(current, response());
  await reads.patch(patch());
  assert.equal(writes, 1);
  assert.equal(gets, 1);
  await reads.retry();
  assert.equal(status, 'ready');
  assert.deepEqual(current, response(owner, 'recovered'));
  await reads.connect(hello(owner, []), owner.hub_scope, get, write);
  assert.equal(status, 'offline');
  await reads.retry();
  await reads.patch(patch('recovered'));
  assert.equal(writes, 1);
  assert.equal(gets, 2);
  await reads.connect({ hub_id: owner.hub_scope, features: [] }, owner.hub_scope, get, write);
  assert.equal(status, 'legacy');
  assert.equal(current, undefined);
  await reads.patch(patch('recovered'));
  assert.equal(writes, 1);
  assert.equal(gets, 2);
});

test('an invalidation during a write reads after settlement, and a receipt from a retired connection is ignored', async () => {
  let current, finishPatch, gets = 0;
  const reads = new UIPlacementReads(value => { current = value; });
  const get = async () => response(owner, gets++ === 0 ? layout.revision : 'remote-after-save');
  const write = () => new Promise(resolve => { finishPatch = resolve; });
  await reads.connect(hello(), owner.hub_scope, get, write);
  const saving = reads.patch(patch());
  await reads.invalidate(event);
  assert.equal(gets, 1);
  finishPatch({ layout: response(owner, 'committed').layout });
  await saving;
  assert.equal(gets, 2);
  assert.equal(current.layout.revision, 'remote-after-save');

  const late = reads.patch(patch(current.layout.revision));
  const otherHub = { ...owner, hub_scope: 'other-hub' };
  await reads.connect(hello(otherHub), otherHub.hub_scope, async () => response(otherHub));
  finishPatch({ layout: response(owner, 'late').layout });
  await late;
  assert.deepEqual(current, response(otherHub));
  await reads.connect(hello(owner, []), owner.hub_scope, get, write);
  assert.equal(current.layout.revision, 'remote-after-save', 'late receipt must not poison the reconnect cache');
});

test('lost invalidation still converges via active reread with the same owner and view (public and private)', async () => {
  let current;
  const views = [];
  const reads = new UIPlacementReads(value => { current = value; });
  let serverRev = layout.revision;
  let serverDigest = recommendation.digest;
  await reads.connect(
    hello(owner, [feature, presentation]),
    owner.hub_scope,
    async view => {
      views.push(['GET', view]);
      return {
        layout: { ...layout, owner, revision: serverRev },
        recommendation: { ...recommendation, digest: serverDigest },
      };
    },
    async (_request, view) => {
      views.push(['PATCH', view]);
      serverRev = 'committed-no-notify';
      serverDigest = 'fresh-digest';
      // Receipt omits authoritative recommendation changes; no ui_placements_changed event is ever sent.
      return { layout: { ...layout, owner, revision: serverRev } };
    },
  );
  assert.equal(await reads.patch(patch()), true);
  assert.equal(current.layout.revision, 'committed-no-notify');
  assert.equal(current.recommendation.digest, 'fresh-digest');
  assert.equal(current.entryPresentation, true);
  assert.deepEqual(views, [['GET', presentation], ['PATCH', presentation], ['GET', presentation]]);

  const privateOwner = { kind: 'assistant_private', hub_scope: owner.hub_scope, manager_id: 'assistant-b' };
  const privateViews = [];
  let privateCurrent;
  let privateRev = 'priv-1';
  const privateReads = new UIPlacementReads(value => { privateCurrent = value; });
  await privateReads.connectOwner(
    { owner: privateOwner, available: true, view: presentation },
    async view => {
      privateViews.push(['GET', view]);
      return { layout: { ...layout, owner: privateOwner, revision: privateRev }, recommendation };
    },
    async (_request, view) => {
      privateViews.push(['PATCH', view]);
      privateRev = 'priv-2';
      return { layout: { ...layout, owner: privateOwner, revision: privateRev } };
    },
  );
  assert.equal(await privateReads.patch(patch('priv-1', privateOwner)), true);
  assert.equal(privateCurrent.layout.revision, 'priv-2');
  assert.deepEqual(privateViews, [['GET', ''], ['PATCH', ''], ['GET', '']]);
});

test('out-of-order invalidations and late reads during post-write reread keep newest canonical state', async () => {
  const seen = [];
  let current, status, gets = 0;
  let resolveSecondGet, resolveThirdGet;
  const reads = new UIPlacementReads(value => { current = value; if (value) seen.push(value.layout.revision); }, value => { status = value; });
  const get = async () => {
    gets++;
    if (gets === 1) return response(owner, layout.revision);
    if (gets === 2) return new Promise(resolve => { resolveSecondGet = resolve; });
    if (gets === 3) return new Promise(resolve => { resolveThirdGet = resolve; });
    return response(owner, 'delayed-check');
  };
  const write = async () => ({ layout: response(owner, 'local-preview').layout });
  await reads.connect(hello(), owner.hub_scope, get, write);

  const saving = reads.patch(patch());
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(gets, 2);
  assert.equal(current.layout.revision, 'local-preview', 'preview stays visible while post-write GET is pending');

  // An invalidation arrives while post-write GET #1 is in flight (out-of-order newer remote commit).
  await reads.invalidate({ ...event, revision: 'newer-remote' });
  resolveSecondGet(response(owner, 'stale-reread'));
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(gets, 3, 'invalidation during reread queues a fresh authoritative GET');
  assert.equal(current.layout.revision, 'local-preview', 'superseded GET does not flicker over the preview');

  resolveThirdGet(response(owner, 'newest-authoritative'));
  assert.equal(await saving, true);
  assert.equal(status, 'ready');
  assert.equal(current.layout.revision, 'newest-authoritative');
  assert.equal(seen.includes('stale-reread'), false, 'superseded GET must never be published');

  // A delayed out-of-order notification carrying an older revision still triggers a clean reread.
  await reads.invalidate({ ...event, revision: layout.revision });
  assert.equal(gets, 4);
  assert.equal(current.layout.revision, 'delayed-check');
});

test('carrier bounce out-of-order GET after post-write reread cannot overwrite newer connection state', async () => {
  let current, gets = 0;
  let resolveStalePostWriteGet;
  const reads = new UIPlacementReads(value => { current = value; });
  const get = async () => {
    gets++;
    if (gets === 1) return response(owner, layout.revision);
    if (gets === 2) return new Promise(resolve => { resolveStalePostWriteGet = resolve; });
    return response(owner, 'reconnected-latest');
  };
  const write = async () => ({ layout: response(owner, 'preview-before-bounce').layout });
  await reads.connect(hello(), owner.hub_scope, get, write);

  const saving = reads.patch(patch());
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(gets, 2);
  assert.equal(current.layout.revision, 'preview-before-bounce');

  // Carrier drops and comes back before the old post-write GET resolves.
  await reads.setCarrierAvailable(owner.manager_id, false);
  await reads.setCarrierAvailable(owner.manager_id, true);
  assert.equal(gets, 3);
  assert.equal(current.layout.revision, 'reconnected-latest');

  // The slow pre-bounce post-write GET resolves late and must be ignored, while the committed save stays reported saved.
  resolveStalePostWriteGet(response(owner, 'stale-pre-bounce'));
  assert.equal(await saving, true, 'valid receipt already confirmed the save');
  assert.equal(current.layout.revision, 'reconnected-latest');

  // Cache holds the reconnected authoritative snapshot, never the stale pre-bounce GET.
  await reads.connect(hello(owner, []), owner.hub_scope, unavailable, write);
  assert.equal(current.layout.revision, 'reconnected-latest');
});

test('disconnect, hub switch, and 503 during post-write reread never poison cache and fail closed', async () => {
  // 1. disconnect() while post-write GET is in flight.
  let current, status, resolveReread, gets = 0;
  const reads = new UIPlacementReads(value => { current = value; }, value => { status = value; });
  const get = async () => {
    gets++;
    if (gets === 1) return response(owner, 'initial-auth');
    return new Promise(resolve => { resolveReread = resolve; });
  };
  const write = async () => ({ layout: response(owner, 'preview-rev').layout });
  await reads.connect(hello(), owner.hub_scope, get, write);
  const saving = reads.patch(patch('initial-auth'));
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(current.layout.revision, 'preview-rev');
  reads.disconnect();
  assert.equal(status, 'offline');
  resolveReread(response(owner, 'late-after-disconnect'));
  assert.equal(await saving, true, 'a committed receipt reports saved even if the reread disconnects');
  await reads.connect(hello(owner, []), owner.hub_scope, unavailable, write);
  assert.equal(current.layout.revision, 'initial-auth', 'preview and late GET after disconnect never poison the cache');

  // 2. Hub switch while post-write GET is in flight.
  gets = 0;
  await reads.connect(hello(), owner.hub_scope, get, write);
  const savingSwitch = reads.patch(patch('initial-auth'));
  await new Promise(resolve => setImmediate(resolve));
  const otherHub = { ...owner, hub_scope: 'other-hub' };
  await reads.connect(hello(otherHub), otherHub.hub_scope, async () => response(otherHub, 'other-hub-rev'));
  resolveReread(response(owner, 'late-old-hub'));
  assert.equal(await savingSwitch, true, 'valid receipt remains saved even after switching Hubs during reread');
  assert.deepEqual(current, response(otherHub, 'other-hub-rev'));
  await reads.connect(hello(owner, []), owner.hub_scope, unavailable, write);
  assert.equal(current.layout.revision, 'initial-auth', 'old Hub cache remains untouched');

  // 3. 503 during post-write GET reports saved (valid receipt), surfaces unavailable status, and blocks further writes until retry succeeds.
  let rereadAttempts = 0;
  let writeCount = 0;
  const rereadReads = new UIPlacementReads(value => { current = value; }, value => { status = value; });
  await rereadReads.connect(
    hello(),
    owner.hub_scope,
    async () => {
      rereadAttempts++;
      if (rereadAttempts === 1) return response(owner, 'rev-1');
      if (rereadAttempts === 2) return unavailable();
      return response(owner, 'rev-2-recovered');
    },
    async () => {
      writeCount++;
      return { layout: response(owner, 'rev-2-preview').layout };
    },
  );
  assert.equal(await rereadReads.patch(patch('rev-1')), true, 'valid receipt confirms the save even when the follow-up reread returns 503');
  assert.equal(status, 'unavailable');
  assert.equal(current.layout.revision, 'rev-2-preview', 'instant preview stays visible until authoritative reread succeeds');
  assert.equal(await rereadReads.patch(patch('rev-2-preview')), false, 'further writes stay blocked until reread recovers');
  assert.equal(writeCount, 1);
  await rereadReads.retry();
  assert.equal(status, 'ready');
  assert.equal(current.layout.revision, 'rev-2-recovered');
});

test('features_changed follows the owner on one connection', async () => {
  let current, status, count = 0, revision = 'first';
  const features = [feature, presentation, 'ui_placements_resolved_v1', 'ui_placements_plan_v1', 'ui_placements_timeline_v2'];
  const reads = new UIPlacementReads(value => { current = value; }, value => { status = value; });
  const read = async () => { count++; return response(owner, revision); };
  const changed = (identity, list) => reads.connect(hello(identity, list), identity.hub_scope, read, undefined, undefined, false);

  await reads.connect(hello(owner, []), owner.hub_scope, read);
  assert.deepEqual([status, count], ['offline', 0]);
  await changed(owner, features);
  assert.deepEqual([status, count], ['ready', 1]);
  const shown = current;
  assert.ok(shown.timelineV2);

  // Another feature came or went: the placements are the same.
  await changed(owner, [...features, 'example']);
  assert.deepEqual([status, count], ['ready', 1]);

  // The owner leaves: its layout stays, read-only. It is back: one read, the layout on screen all the while.
  await changed(owner, []);
  await changed(owner, ['example']);
  assert.deepEqual([status, count], ['offline', 1]);
  assert.equal(current, shown);
  assert.equal(await reads.patch(patch('first')), false);
  revision = 'back';
  const back = changed(owner, features);
  assert.equal(current, shown);
  await back;
  assert.deepEqual([status, count, current.layout.revision], ['ready', 2, 'back']);

  // A capability that really changed starts over, and another owner's layout never stays.
  await changed(owner, [feature]);
  assert.equal(count, 3);
  assert.ok(!current.timelineV2);
  await changed({ ...owner, manager_id: 'another-owner' }, []);
  assert.equal(current, undefined);
});

test('repeated features do not end an edit', async () => {
  let status, count = 0, finish, serverRevision = layout.revision;
  const reads = new UIPlacementReads(() => {}, value => { status = value; });
  const read = async () => { count++; return response(owner, serverRevision); };
  const write = () => new Promise(resolve => { finish = resolve; });
  await reads.connect(hello(), owner.hub_scope, read, write);
  const saving = reads.patch(patch());
  await reads.connect(hello(owner, [feature, 'example']), owner.hub_scope, read, write, undefined, false);
  assert.deepEqual([status, count], ['saving', 1]);
  serverRevision = 'saved';
  finish(response(owner, serverRevision));
  assert.equal(await saving, true);
  assert.deepEqual([status, count], ['ready', 2]); // the write's own reread
});
