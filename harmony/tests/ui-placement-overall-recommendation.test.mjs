import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
});

const {
  applyServerPlanPatch,
  defaultSelectedPlanKeys,
  formatPlanValue,
  formatPlanValueLabel,
  groupPlanChangesByRegion,
  overallRecommendationDismissKey,
  planTotalChangeCount,
} = await import('../entry/src/main/ets/core/UIPlacementProjection.ts');
const { conversationPlacementRows } = await import('../entry/src/main/ets/core/ConversationPlacements.ts');
const {
  UI_PLACEMENTS_FEATURE,
  UI_PLACEMENTS_PLAN_FEATURE,
  UI_PLACEMENTS_TIMELINE_V1_FEATURE,
} = await import('../entry/src/main/ets/core/UIPlacementsLegacyCompat.ts');
const { UIPlacementReads } = await import('../entry/src/main/ets/core/UIPlacementReads.ts');
const { layoutSectionTitleKey } = await import('../entry/src/main/ets/core/LayoutSections.ts');
const { secondaryPlacementSections, secondarySectionLabel } = await import('../entry/src/main/ets/core/SecondaryPlacements.ts');

const OWNER = { kind: 'hub_public', hub_scope: 'example-hub', manager_id: 'layout-owner' };
const SCOPE = 'harmony:compact';

function recommendationPlan(overrides = {}) {
  return {
    owner: OWNER,
    revision: overrides.revision ?? 'rev-1',
    scope: SCOPE,
    source: { kind: 'recommendation' },
    plan_digest: overrides.plan_digest ?? 'plan-digest-rec-1',
    changes: overrides.changes ?? [
      {
        key: 'opaque-k-new',
        region_id: 'core/conversation.header',
        id: 'core/conversation.topics',
        leaf: 'binding',
        write_scope: SCOPE,
        target: { visibility: 'more' },
        state: 'new',
      },
      {
        key: 'opaque-k-update',
        region_id: 'core/conversation.header',
        leaf: 'order',
        write_scope: SCOPE,
        current: { order: ['a', 'b'] },
        target: { order: ['b', 'a'] },
        state: 'update',
      },
      {
        key: 'opaque-k-override',
        region_id: 'core/composer.actions',
        id: 'core/composer.model',
        leaf: 'entry_variant',
        write_scope: SCOPE,
        current: { entry_variant: 'full' },
        target: { entry_variant: 'compact' },
        state: 'overrides',
      },
      {
        key: 'opaque-k-dormant',
        region_id: 'core/composer.actions',
        id: 'core/composer.expand',
        leaf: 'visibility',
        write_scope: SCOPE,
        current: { visibility: 'hidden' },
        target: { visibility: 'pinned' },
        state: 'dormant',
      },
    ],
    timeline_changes: overrides.timeline_changes ?? [
      {
        key: 'opaque-t-new',
        class_id: 'patrol_followup',
        write_scope: 'global',
        target: 'inside',
        state: 'new',
      },
      {
        key: 'opaque-t-override',
        class_id: 'mode_change',
        write_scope: 'global',
        current: 'outside',
        target: 'inside',
        state: 'overrides',
      },
    ],
  };
}

function readResponse(revision = 'rev-1', protectedUndo) {
  const response = {
    layout: { owner: OWNER, revision, baseline: [], overrides: [] },
    recommendation: { digest: 'digest-1', baseline: [] },
  };
  if (protectedUndo) response.protected_undo = protectedUndo;
  return response;
}

const hello = (features = [UI_PLACEMENTS_FEATURE, UI_PLACEMENTS_PLAN_FEATURE]) => ({
  hub_id: OWNER.hub_scope,
  ui_placements_owner: OWNER,
  features,
});

test('server plan default selection checks new and update across changes and timeline_changes while keeping overrides and dormant unchecked', () => {
  const plan = recommendationPlan();
  assert.deepEqual([...defaultSelectedPlanKeys(plan)], ['opaque-k-new', 'opaque-k-update', 'opaque-t-new']);

  const groups = groupPlanChangesByRegion(plan);
  assert.deepEqual(groups.map(g => g.regionId), ['core/conversation.header', 'core/composer.actions']);
  assert.equal(groups[0].changes.length, 2);
  assert.equal(groups[1].changes.length, 2);
  assert.equal(formatPlanValue({ visibility: 'pinned' }, 'visibility'), 'pinned');
  assert.equal(formatPlanValue({ limit: 3 }, 'limit'), '3');
  assert.equal(formatPlanValue({ variant: 'dense' }, 'variant'), 'dense');
  assert.equal(formatPlanValue({ entry_variant: 'compact' }, 'entry_variant'), 'compact');
  assert.equal(formatPlanValue({ visibility: 'hidden', entry_variant: 'compact' }, 'entry_variant'), 'compact');
  assert.equal(formatPlanValue({ indent: { heading_units: 1, row_units: 2, anchor: 'dot' } }, 'indent'), '1:2:dot');
});

test('dismissal keys bind owner scope, form factor and recommendation digest so editing another layout keeps dismissal', () => {
  const recDigest = 'rec-digest-1';
  const key = overallRecommendationDismissKey('hub-a/manager', 'compact', recDigest);
  assert.equal(key, JSON.stringify(['hub-a/manager', 'compact', recDigest]));
  assert.notEqual(key, overallRecommendationDismissKey('hub-b/manager', 'compact', recDigest));
  assert.notEqual(key, overallRecommendationDismissKey('hub-a/manager', 'regular', recDigest));
  assert.notEqual(key, overallRecommendationDismissKey('hub-a/manager', 'compact', 'rec-digest-2'));

  // Simulating an unrelated layout edit: layout revision and server plan_digest both change,
  // while read.recommendation.digest stays identical -> recommendation remains dismissed.
  const dismissed = [key];
  const beforeEditRead = { layout: { revision: 'rev-1' }, recommendation: { digest: recDigest } };
  const afterEditRead = { layout: { revision: 'rev-2' }, recommendation: { digest: recDigest } };
  const beforePlan = recommendationPlan({ revision: 'rev-1', plan_digest: 'plan-digest-rev-1' });
  const afterPlan = recommendationPlan({ revision: 'rev-2', plan_digest: 'plan-digest-rev-2' });
  assert.notEqual(beforePlan.plan_digest, afterPlan.plan_digest);
  const keyBefore = overallRecommendationDismissKey('hub-a/manager', 'compact', beforeEditRead.recommendation.digest);
  const keyAfter = overallRecommendationDismissKey('hub-a/manager', 'compact', afterEditRead.recommendation.digest);
  assert.equal(dismissed.includes(keyBefore), true);
  assert.equal(dismissed.includes(keyAfter), true, 'editing another layout must not resurrect a dismissed recommendation');
  // A genuinely new recommendation digest surfaces again.
  const keyNewRec = overallRecommendationDismissKey('hub-a/manager', 'compact', 'rec-digest-2');
  assert.equal(dismissed.includes(keyNewRec), false);
});

test('applyRecommendationAdoption sends one batch-exclusive apply_plan with opaque keys and rereads protected_undo', async () => {
  const writes = [];
  let serverState = readResponse('rev-1');
  let gets = 0;
  const reads = new UIPlacementReads(() => {});
  await reads.connect(
    hello(),
    OWNER.hub_scope,
    async () => { gets++; return serverState; },
    async request => {
      writes.push(request);
      if (request.operations[0].op === 'undo_grouped_adoption') {
        serverState = readResponse('rev-3');
        return serverState;
      }
      serverState = readResponse('rev-2', { revision: 'rev-2', scopes: [SCOPE] });
      return serverState;
    },
    async () => recommendationPlan(),
  );

  const plan = await reads.fetchPlan('compact', { kind: 'recommendation' });
  const selected = [...defaultSelectedPlanKeys(plan)];
  assert.equal(await reads.applyRecommendationAdoption(plan, selected), 'applied');
  assert.equal(gets, 2);
  assert.equal(writes.length, 1);
  assert.deepEqual(writes[0], {
    owner: OWNER,
    revision: 'rev-1',
    operations: [{
      op: 'apply_plan',
      revision: 'rev-1',
      plan_digest: 'plan-digest-rec-1',
      scope: SCOPE,
      source: { kind: 'recommendation' },
      selected: ['opaque-k-new', 'opaque-k-update', 'opaque-t-new'],
    }],
  });

  assert.equal(await reads.undoProtected(), 'undone');
  assert.equal(gets, 3);
  assert.deepEqual(writes[1], {
    owner: OWNER,
    revision: 'rev-2',
    operations: [{ op: 'undo_grouped_adoption', revision: 'rev-2' }],
  });
});

test('plan_conflict and stale plan revisions reread once without replaying; older Hubs without plan capability stay unavailable', async () => {
  let writes = 0, gets = 0;
  const reads = new UIPlacementReads(() => {});
  await reads.connect(
    hello(),
    OWNER.hub_scope,
    async () => readResponse(gets++ === 0 ? 'rev-1' : 'rev-2'),
    async () => {
      writes++;
      throw Object.assign(new Error('conflict'), { status: 409, code: 'plan_conflict' });
    },
    async () => recommendationPlan(),
  );
  const plan = await reads.fetchPlan('compact', { kind: 'recommendation' });
  assert.equal(await reads.applyRecommendationAdoption(plan, ['opaque-k-new']), 'conflict');
  assert.equal(writes, 1);
  assert.equal(gets, 2);

  // Stale revision detected before writing -> rereads without sending PATCH.
  assert.equal(await reads.applyRecommendationAdoption(recommendationPlan({ revision: 'rev-old' }), ['opaque-k-new']), 'conflict');
  assert.equal(writes, 1);
  assert.equal(gets, 3);

  // Legacy Hub without ui_placements_plan_v1 refuses plan adoption and never writes.
  let legacyWrites = 0;
  const legacy = new UIPlacementReads(() => {});
  await legacy.connect(
    hello([UI_PLACEMENTS_FEATURE]),
    OWNER.hub_scope,
    async () => readResponse('rev-1'),
    async () => { legacyWrites++; return readResponse('rev-2'); },
    async () => recommendationPlan(),
  );
  assert.equal(await legacy.fetchPlan('compact', { kind: 'recommendation' }), undefined);
  assert.equal(await legacy.applyRecommendationAdoption(recommendationPlan(), ['opaque-k-new']), 'unavailable');
  assert.equal(legacyWrites, 0);
  assert.equal(applyServerPlanPatch({ ...readResponse('rev-1'), planSupported: undefined }, recommendationPlan(), ['opaque-k-new']), undefined);
});

test('local planning algorithms are removed from UIPlacementProjection.ts and settings UI uses server plans gated on planSupported', () => {
  const projection = readFileSync(new URL('../entry/src/main/ets/core/UIPlacementProjection.ts', import.meta.url), 'utf8');
  assert.equal(projection.includes('planPresetApply'), false, 'local preset planning algorithm must be deleted');
  assert.equal(projection.includes('planOverallLayoutAdoption'), false, 'local overall recommendation planning algorithm must be deleted');
  assert.equal(projection.includes('buildOverallAdoptionPatch'), false, 'local overall adoption patch builder must be deleted');
  assert.equal(projection.includes('isOverallRecommendationDismissed'), false, 'unused dismissal helper must be deleted');

  const component = readFileSync(new URL('../entry/src/main/ets/components/ConversationLayoutSettings.ets', import.meta.url), 'utf8');
  assert.match(component, /read\.planSupported !== true/);
  assert.match(component, /fetchUIPlacementPlan/);
  assert.match(component, /applyServerPlanPatch/);
  assert.match(component, /defaultSelectedPlanKeys/);
  assert.match(component, /overallRecommendationDismissKey\(this\.overallScopeKey\(\), this\.formFactor, read\.recommendation\.digest\)/);
  assert.equal(component.includes('plan.plan_digest)\n'), false);
  assert.match(component, /overallTimelineGroup/);
  assert.match(component, /timeline_changes/);
  assert.match(component, /timelineClassLabelKey\(change\.class_id\)/);
  assert.equal(component.includes('private timelineClassLabel('), false, 'must reuse timelineClassLabelKey from TimelineEdits');
  assert.equal(component.includes('classId.replace('), false, 'raw English classId must never be shown directly');

  const hubRepo = readFileSync(new URL('../entry/src/main/ets/models/HubRepository.ets', import.meta.url), 'utf8');
  assert.match(hubRepo, /function publicPlacementPlanPath\(scope: string, source: UIPlacementPlanSource, view: string = '', timeline: boolean = false\)/);
  assert.match(hubRepo, /if \(timeline\) params\.push\('timeline=1'\);/);

  assert.equal(layoutSectionTitleKey('header'), 'conversation_layout_header');
  assert.equal(layoutSectionTitleKey('messages'), 'conversation_layout_messages');
  assert.equal(layoutSectionTitleKey('composer'), 'conversation_layout_composer');
  assert.equal(layoutSectionTitleKey('prompts'), 'conversation_layout_prompt_shortcuts');
  assert.equal(layoutSectionTitleKey('device'), 'meeting_this_device');
  let secondaryCount = 0;
  for (const group of ['sidebar', 'inbox', 'tasks', 'agents', 'terminal', 'files']) {
    for (const section of secondaryPlacementSections(group)) {
      assert.equal(layoutSectionTitleKey(section), secondarySectionLabel(section));
      secondaryCount++;
    }
  }
  assert.equal(secondaryCount, 13);
});

test('#42223 contract: plan fetch forwards timeline=1, no-op apply_plan receipt succeeds, and 413/500/503 map cleanly', async () => {
  const planCalls = [];
  const patchCalls = [];
  let gets = 0;
  let status;
  const reads = new UIPlacementReads(() => {}, (next) => { status = next; });
  await reads.connect(
    hello([UI_PLACEMENTS_FEATURE, 'ui_placements_entry_presentation_v1', UI_PLACEMENTS_TIMELINE_V1_FEATURE, UI_PLACEMENTS_PLAN_FEATURE]),
    OWNER.hub_scope,
    async (view, resolvedHost, timeline) => {
      gets++;
      assert.equal(timeline, true);
      return readResponse('rev-1');
    },
    async (patch, view, timeline) => {
      patchCalls.push({ patch, view, timeline });
      // #42223 returns 200 OK with unchanged revision on server-side no-op apply_plan.
      return readResponse('rev-1');
    },
    async (scope, source, view, timeline) => {
      planCalls.push({ scope, source, view, timeline });
      return recommendationPlan();
    },
  );

  const plan = await reads.fetchPlan('compact', { kind: 'recommendation' });
  assert.ok(plan);
  assert.equal(planCalls.length, 1);
  assert.equal(planCalls[0].view, 'ui_placements_entry_presentation_v1');
  assert.equal(planCalls[0].timeline, true);

  assert.equal(await reads.applyRecommendationAdoption(plan, ['opaque-k-new']), 'applied');
  assert.equal(patchCalls.length, 1);
  assert.equal(patchCalls[0].timeline, true);
  assert.equal('preset_id' in patchCalls[0].patch, false, '#42223 rejects non-empty preset_id on apply_plan');
  assert.equal(gets, 2);
  assert.equal(status, 'ready');

  // 413 / too_large maps to 'invalid' (recommendation limit notice) instead of unconfirmed failure.
  const tooLargeReads = new UIPlacementReads(() => {}, (next) => { status = next; });
  await tooLargeReads.connect(
    hello(),
    OWNER.hub_scope,
    async () => readResponse('rev-1'),
    async () => { throw Object.assign(new Error('too large'), { status: 413, code: 'too_large' }); },
    async () => recommendationPlan(),
  );
  const bigPlan = await tooLargeReads.fetchPlan('compact', { kind: 'recommendation' });
  assert.equal(await tooLargeReads.applyRecommendationAdoption(bigPlan, ['opaque-k-new']), 'invalid');

  // Unknown 500 error maps to 'failed' (unconfirmed).
  const failedReads = new UIPlacementReads(() => {}, (next) => { status = next; });
  await failedReads.connect(
    hello(),
    OWNER.hub_scope,
    async () => readResponse('rev-1'),
    async () => { throw Object.assign(new Error('boom'), { status: 500 }); },
    async () => recommendationPlan(),
  );
  const failPlan = await failedReads.fetchPlan('compact', { kind: 'recommendation' });
  assert.equal(await failedReads.applyRecommendationAdoption(failPlan, ['opaque-k-new']), 'failed');
  assert.equal(status, 'failed');

  // Older Hub without ui_placements_plan_v1 blocks raw apply_plan via patch() fail-closed while single-item edits still work.
  let legacySingleWrites = 0;
  const legacyReads = new UIPlacementReads(() => {});
  let legacyState = readResponse('rev-1');
  await legacyReads.connect(
    hello([UI_PLACEMENTS_FEATURE]),
    OWNER.hub_scope,
    async () => legacyState,
    async (patch) => {
      legacySingleWrites++;
      assert.notEqual(patch.operations[0].op, 'apply_plan');
      legacyState = readResponse('rev-2');
      return legacyState;
    },
    async () => recommendationPlan(),
  );
  const blockedPlanPatch = {
    owner: OWNER,
    revision: 'rev-1',
    operations: [{
      op: 'apply_plan',
      revision: 'rev-1',
      plan_digest: 'plan-digest-rec-1',
      scope: SCOPE,
      source: { kind: 'recommendation' },
      selected: ['opaque-k-new'],
    }],
  };
  assert.equal(await legacyReads.patch(blockedPlanPatch), false);
  assert.equal(legacySingleWrites, 0);
  const singleEditOk = await legacyReads.patch({
    owner: OWNER,
    revision: 'rev-1',
    operations: [{
      op: 'set_visibility',
      target: { scope: SCOPE, region_id: 'core/conversation.header', id: 'core/conversation.topics' },
      visibility: 'more',
    }],
  });
  assert.equal(singleEditOk, true);
  assert.equal(legacySingleWrites, 1);
});

function loadConversationLayoutSettingsForPlanDisplay() {
  const source = readFileSync(new URL('../entry/src/main/ets/components/ConversationLayoutSettings.ets', import.meta.url), 'utf8');
  const monitors = new Map();
  for (const match of source.matchAll(/@Monitor\(([^\n]*)\)\s*\n\s*(?:private\s+)?(\w+)\s*\(/g)) {
    const watched = [...match[1].matchAll(/'([^']+)'/g)].map(item => item[1]);
    monitors.set(match[2], watched);
  }
  const plain = source.slice(source.indexOf('const secondaryGroups'))
    .replace(/^  (?:@Builder (\w+)|build)\([^\n]*\) \{[\s\S]*?^  \}$/gm, '')
    .replace(/@Monitor\([^\n]*\)/g, '')
    .replace(/@(ComponentV2|Require|Param|Event|Local|Computed|Builder)\b\s*/g, '')
    .replace('export struct ConversationLayoutSettings', 'class ConversationLayoutSettings');

  const LABELS = {
    new_chat: 'New Chat',
    assistant_share_title: 'Share',
    ask_on_side: 'Ask on Side',
    export_chat: 'Export',
    topics_title: 'Topics',
    files: 'Files',
    terminal: 'Terminal',
    background_activity: 'Background Activity',
    conversation_layout_recommendation_item: 'Item',
    conversation_layout_recommendation_new: 'New',
    conversation_layout_recommendation_unset: 'Unset',
    conversation_layout_recommendation_current: 'Current: {value}',
    conversation_layout_recommendation_next: 'Recommended: {value}',
    conversation_layout_value_pinned: 'Pinned',
    conversation_layout_value_more: 'More',
    conversation_layout_hidden: 'Hidden',
    conversation_layout_model_full: 'Full',
    conversation_layout_model_compact: 'Compact',
    conversation_layout_background_fold: 'Folded',
    agent_expand: 'Expanded',
  };

  const noop = () => undefined;
  const bindings = {
    BACKGROUND_ACTIVITY_PLACEMENT_ID: 'core/message.process-blocks.background-activity',
    COMPACT_FOCUS_PRESET_ID: 'compact_focus',
    Colors: {},
    ButtonStyles: {},
    SelectStyles: {},
    PhoneSettingsRow: noop,
    Symbols: {},
    Tokens: {},
    ComposerModelLabel: noop,
    SidebarLayoutSettings: noop,
    LayoutMoveButtons: noop,
    composerModelEditor: noop,
    deviceChatToolRows: () => [],
    conversationPlacementReset: noop,
    conversationPlacementRows,
    messageProcessBlocksRegion: 'core/message.process-blocks',
    modelID: 'core/composer.model',
    savedPromptPlacementRegion: 'core/composer.saved-prompts',
    savedPromptPlacementReset: noop,
    savedPromptPlacementRows: () => [],
    secondaryPlacementReset: noop,
    secondaryPlacementRows: () => [],
    secondaryPlacementSections: () => [],
    secondarySectionLabel: () => '',
    sidebarConversationsVariantEditor: noop,
    isSidebarDerivedNavEnabled: () => false,
    layoutSectionTitleKey: () => '',
    harmonyTimelineEditor: noop,
    resolveTimelineTakeoverOutcome: noop,
    timelineClassLabelKey: () => '',
    timelineClearOverridePatch: noop,
    timelineInactiveChoiceLabelKeys: () => [],
    timelinePositionEditPatch: noop,
    timelineTakeoverStillCurrent: () => false,
    applyServerPlanPatch: noop,
    defaultSelectedPlanKeys,
    formatPlanValue,
    formatPlanValueLabel,
    groupPlanChangesByRegion: () => [],
    harmonyPlacementScope: (formFactor) => 'harmony:' + formFactor,
    overallRecommendationDismissKey,
    placementEditorWritable: () => true,
    placementMovePatch: noop,
    planOverrideCount: () => 0,
    planTotalChangeCount,
    presetApplicableKeys: () => [],
    presetChangeCount: () => 0,
    presetGlobalChangeCount: () => 0,
    protectedUndoPatch: noop,
    placementEditorNoticeKey: () => '',
    isSingularCount: () => false,
    tr: (key) => LABELS[key] ?? key,
    deviceLook: { hiddenChatTools: [], ready: true },
    savedPromptsFor: () => ({ configure: noop, promptsFor: () => [], state: 'ready', error: '' }),
    nativeEnvironment: { isCompactSlab: false, safeBottomPx: 0 },
    overallRecommendationPreference: { load: noop, snapshot: () => [], dismiss: noop },
    nativeSheetInset: () => 0,
  };

  const SettingsClass = new Function(
    ...Object.keys(bindings),
    stripTypeScriptTypes(plain, { mode: 'transform' }) + '\nreturn ConversationLayoutSettings;',
  )(...Object.values(bindings));
  SettingsClass.__monitors = monitors;
  return SettingsClass;
}

test('order plan changes render localized control names joined by middle dot instead of raw IDs', () => {
  // formatPlanValue itself must never return comma-joined raw IDs.
  assert.equal(
    formatPlanValue({ order: ['core/conversation.new-chat', 'core/conversation.topics'] }, 'order'),
    undefined,
  );

  // Pure helper resolves both current and target orders via entryLabel and keeps non-order leaves intact.
  const lookup = (regionId, id) => ({
    'core/conversation.header|core/conversation.new-chat': 'New Chat',
    'core/conversation.header|core/conversation.topics': 'Topics',
    'core/conversation.header|core/conversation.share': 'Share',
  }[regionId + '|' + id] ?? 'Item');
  const labelToken = (token) => token === 'pinned' ? 'Pinned' : (token === 'compact' ? 'Compact' : String(token));

  assert.equal(
    formatPlanValueLabel(
      'core/conversation.header',
      { order: ['core/conversation.new-chat', 'core/conversation.topics', 'core/conversation.unknown'] },
      'order',
      lookup,
      labelToken,
    ),
    'New Chat · Topics · Item',
  );
  assert.equal(
    formatPlanValueLabel('core/conversation.header', { order: [] }, 'order', lookup, labelToken),
    undefined,
  );
  assert.equal(
    formatPlanValueLabel('core/conversation.header', undefined, 'order', lookup, labelToken),
    undefined,
  );
  assert.equal(
    formatPlanValueLabel('core/conversation.header', { visibility: 'pinned' }, 'visibility', lookup, labelToken),
    'Pinned',
  );
  assert.equal(
    formatPlanValueLabel('core/composer.actions', { entry_variant: 'compact' }, 'entry_variant', lookup, labelToken),
    'Compact',
  );

  // ConversationLayoutSettings.overallChangeDetail resolves both current and target order IDs via overallEntryLabel.
  const SettingsClass = loadConversationLayoutSettingsForPlanDisplay();
  const page = new SettingsClass();
  page.active = true;
  page.formFactor = 'compact';
  page.model = {
    connected: true,
    viewerRole: 'full',
    publicPlacementRead: undefined,
    publicPlacementEditorStatus: 'ready',
  };

  const orderChange = {
    key: 'opaque-order',
    region_id: 'core/conversation.header',
    leaf: 'order',
    write_scope: SCOPE,
    current: { order: ['core/conversation.new-chat', 'core/conversation.topics', 'core/conversation.unknown'] },
    target: { order: ['core/conversation.topics', 'core/conversation.new-chat'] },
    state: 'update',
  };
  const orderDetail = page.overallChangeDetail(orderChange);
  assert.equal(orderDetail, 'Current: New Chat · Topics · Item · Recommended: Topics · New Chat');
  assert.equal(orderDetail.includes('core/'), false, 'order detail must never expose raw core/ IDs');

  const newOrderDetail = page.overallChangeDetail({
    key: 'opaque-order-new',
    region_id: 'core/conversation.header',
    leaf: 'order',
    write_scope: SCOPE,
    target: { order: ['core/conversation.share', 'core/conversation.export'] },
    state: 'new',
  });
  assert.equal(newOrderDetail, 'New · Recommended: Share · Export');
  assert.equal(newOrderDetail.includes('core/'), false);

  // Non-order leaves keep their existing display untouched.
  assert.equal(
    page.overallChangeDetail({
      key: 'opaque-vis',
      region_id: 'core/conversation.header',
      id: 'core/conversation.topics',
      leaf: 'visibility',
      write_scope: SCOPE,
      current: { visibility: 'hidden' },
      target: { visibility: 'pinned' },
      state: 'update',
    }),
    'Current: Hidden · Recommended: Pinned',
  );
  assert.equal(
    page.overallChangeDetail({
      key: 'opaque-limit',
      region_id: 'core/conversation.header',
      leaf: 'limit',
      write_scope: SCOPE,
      current: { limit: 1 },
      target: { limit: 2 },
      state: 'update',
    }),
    'Current: 1 · Recommended: 2',
  );
});

test('recommendation sheet closes and blocks submit when plan_digest changes at the same layout revision', async () => {
  const SettingsClass = loadConversationLayoutSettingsForPlanDisplay();
  const notifyMonitors = (page, changedProp) => {
    for (const [method, watched] of SettingsClass.__monitors.entries()) {
      if (watched.includes(changedProp)) page[method]();
    }
  };

  const planA = recommendationPlan({ revision: 'rev-1', plan_digest: 'plan-digest-A' });
  const planB = recommendationPlan({ revision: 'rev-1', plan_digest: 'plan-digest-B' });
  const appliedCalls = [];
  let resolveNextPlan;

  const page = new SettingsClass();
  page.active = true;
  page.formFactor = 'compact';
  page.model = {
    connected: true,
    viewerRole: 'full',
    publicPlacementRead: { ...readResponse('rev-1'), planSupported: true },
    publicPlacementEditorStatus: 'ready',
    scope: () => 'example-hub',
    connectionGeneration: () => 1,
    fetchUIPlacementPlan: (_formFactor, source) => {
      if (source.kind === 'recommendation') {
        return new Promise((resolve) => { resolveNextPlan = resolve; });
      }
      return Promise.resolve(undefined);
    },
    applyOverallRecommendation: async (plan, selected) => {
      appliedCalls.push({ plan, selected: [...selected] });
      return 'applied';
    },
  };
  page.serverRecommendationPlan = planA;

  // Open the sheet on planA (rev-1, plan-digest-A).
  page.onExpand();
  assert.equal(page.overallOpen, true);
  assert.deepEqual(page.overallSelected, ['opaque-k-new', 'opaque-k-update', 'opaque-t-new']);

  // Recommendation-only refresh arrives with the SAME layout revision 'rev-1'.
  page.model.publicPlacementRead = {
    layout: { owner: OWNER, revision: 'rev-1', baseline: [], overrides: [] },
    recommendation: { digest: 'digest-2', baseline: [] },
    planSupported: true,
  };
  notifyMonitors(page, 'model.publicPlacementRead');
  // Before the replacement plan resolves, planA is still loaded so the sheet has not yet seen plan-digest-B.
  assert.equal(page.overallOpen, true);

  // Replacement planB arrives asynchronously with the SAME revision 'rev-1' and a NEW plan_digest.
  resolveNextPlan(planB);
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(page.serverRecommendationPlan, planB);
  notifyMonitors(page, 'serverRecommendationPlan');

  // 1) Monitor must close the open sheet when serverRecommendationPlan updates to a new plan_digest.
  assert.equal(page.overallOpen, false, 'sheet must close when serverRecommendationPlan plan_digest changes at the same revision');

  // 2) Even if onConfirm races before the monitor closes the sheet, it must close without submitting.
  page.serverRecommendationPlan = planA;
  page.onExpand();
  assert.equal(page.overallOpen, true);
  page.serverRecommendationPlan = planB;
  await page.onConfirm();
  assert.equal(page.overallOpen, false, 'onConfirm must close the sheet when plan_digest no longer matches the opened preview');
  assert.equal(appliedCalls.length, 0, 'onConfirm must not submit when plan_digest changed at the same revision');

  // 3) Matching revision and plan_digest still submits normally.
  page.serverRecommendationPlan = planB;
  page.onExpand();
  assert.equal(page.overallOpen, true);
  await page.onConfirm();
  assert.equal(appliedCalls.length, 1);
  assert.equal(appliedCalls[0].plan.plan_digest, 'plan-digest-B');
  assert.equal(page.overallOpen, false);
});
