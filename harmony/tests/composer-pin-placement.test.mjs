import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { registerHooks } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
});

const { HARMONY_UI_PLACEMENTS_RELEASED } = await import('../entry/src/main/ets/core/UIPlacementsReleasedGen.ts');
const { conversationPlacementRows, composerModelPinVisibility } =
  await import('../entry/src/main/ets/core/ConversationPlacements.ts');
const { entryIn, projectUIPlacements } = await import('../entry/src/main/ets/core/UIPlacementProjection.ts');

const PIN_ID = 'core/composer.pin-conversation-model';
const REGION_ID = 'core/composer.actions';
const REGION = { id: REGION_ID, entries: [PIN_ID], variants: [] };
const OWNER = { kind: 'hub_public', hub_scope: 'pin-hub', manager_id: 'carrier' };

function releasedGen(form) {
  return HARMONY_UI_PLACEMENTS_RELEASED.find(
    (region) => region.regionId === REGION_ID && region.scope === `harmony:${form}`,
  );
}

function resolvedRead(form, visibility, source = 'released') {
  return {
    layout: { owner: OWNER, revision: 'r-1', baseline: [], overrides: [] },
    recommendation: { digest: 'd-1', baseline: [] },
    resolved: [{
      scope: `harmony:${form}`,
      region_id: REGION_ID,
      count_rule: 'overflow',
      entries: [{ id: PIN_ID, visibility, source }],
    }],
  };
}

function layoutRead(form, visibility) {
  const bucket = {
    scope: `harmony:${form}`,
    region_id: REGION_ID,
    entries: [{ id: PIN_ID, visibility, binding: { hosts: ['harmony'] } }],
  };
  return {
    layout: { owner: OWNER, revision: 'r-1', baseline: [bucket], overrides: [] },
    recommendation: { digest: 'd-1', baseline: [bucket] },
  };
}

test('pin-conversation-model ships pinned in both Harmony released scopes', () => {
  for (const form of ['compact', 'regular']) {
    const gen = releasedGen(form);
    assert.ok(gen, `missing ${REGION_ID} harmony:${form}`);
    const pin = gen.entries.find((entry) => entry.id === PIN_ID);
    assert.ok(pin, `${PIN_ID} missing from released harmony:${form}`);
    assert.equal(pin.visibility, 'pinned', 'the model sheet switch must keep its shipped visible default');
  }
});

test('the layout settings composer section lists the model pin row with its native fallback', () => {
  for (const form of ['compact', 'regular']) {
    const rows = conversationPlacementRows(undefined, form, 'ready', 'composer');
    const row = rows.find((candidate) => candidate.id === PIN_ID);
    assert.ok(row, `${PIN_ID} must be a managed composer row`);
    assert.equal(row.visibility, 'pinned');
    assert.equal(row.canEdit, false, 'no Hub recommendation before the binding is adopted');
  }
});

for (const form of ['compact', 'regular']) {
  test(`unadopted resolved Harmony layout keeps the model pin visible (${form})`, () => {
    // A released entry has not been adopted: the client preserves its legacy visible switch.
    assert.equal(composerModelPinVisibility(resolvedRead(form, 'pinned', 'released'), form), undefined);
  });

  test(`adopted Harmony layout governs the model pin (${form})`, () => {
    assert.equal(composerModelPinVisibility(resolvedRead(form, 'hidden', 'adopted'), form), 'hidden');
    assert.equal(composerModelPinVisibility(resolvedRead(form, 'pinned', 'override'), form), 'pinned');
  });

  test(`older Hub without the Harmony scope leaves the model pin unmanaged and visible (${form})`, () => {
    const oldHub = {
      layout: { owner: OWNER, revision: 'r-old', baseline: [], overrides: [] },
      recommendation: { digest: 'd-old', baseline: [] },
    };
    assert.equal(composerModelPinVisibility(oldHub, form), undefined);
    const projected = projectUIPlacements(oldHub.layout, oldHub.recommendation, REGION, form);
    assert.equal(entryIn(projected, PIN_ID), undefined);
    // AssistantModelSheet renders while visibility is not hidden.
    assert.notEqual(entryIn(projected, PIN_ID)?.visibility, 'hidden');
  });

  test(`adopting other composer entries does not adopt the released pin leaf (${form})`, () => {
    const read = resolvedRead(form, 'pinned', 'released');
    read.resolved[0].entries.unshift({
      id: 'core/composer.model', visibility: 'pinned', source: 'adopted',
    });
    assert.equal(composerModelPinVisibility(read, form), undefined);
  });

  test(`layout-only reads project the Harmony-bound pin (${form})`, () => {
    assert.equal(composerModelPinVisibility(layoutRead(form, 'pinned'), form), 'pinned');
    assert.equal(composerModelPinVisibility(layoutRead(form, 'hidden'), form), 'hidden');
  });
}

test('AssistantModelSheet gates the existing switch on the governed pin visibility and registers the host', () => {
  const sheet = readFileSync(
    new URL('../entry/src/main/ets/components/AssistantModelSheet.ets', import.meta.url), 'utf8');
  assert.match(sheet, /private pinVisible\(\): boolean \{[\s\S]*composerModelPinVisibility/);
  assert.match(sheet, /if \(this\.controller\.canPinCurrentPick[\s\S]*&& this\.pinVisible\(\)\)/);
  assert.match(sheet, /\.id\('core\/composer\.pin-conversation-model'\)/);

  const slots = JSON.parse(readFileSync(
    new URL('../../spec/ui-governance/slots.json', import.meta.url), 'utf8'));
  const record = slots.slots.find((slot) =>
    (slot.client === 'harmony' || slot.client === 'harmonyos') &&
    Object.prototype.hasOwnProperty.call(
      slot.binding, 'harmony/entry/src/main/ets/components/AssistantModelSheet.ets'));
  assert.ok(record, 'AssistantModelSheet must be bound in the Harmony slot catalog');
});
