import assert from 'node:assert/strict';
import fs from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath, pathToFileURL } from 'node:url';

const testDir = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(testDir, '..', '..');
const coreDir = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets', 'core');
const modelsDir = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets', 'models');
const componentsDir = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets', 'components');
const resourcesDir = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'resources');

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier.startsWith('.') && context.parentURL) {
      const parentDir = path.dirname(fileURLToPath(context.parentURL));
      for (const ext of ['.ts', '.ets']) {
        const candidate = path.resolve(parentDir, specifier + ext);
        if (fs.existsSync(candidate)) {
          return { url: pathToFileURL(candidate).href, shortCircuit: true };
        }
      }
    }
    return nextResolve(specifier, context);
  },
});

const {
  harmonyTimelineEditor,
  resolveTimelineTakeoverOutcome,
  timelineClassLabelKey,
  timelineClearOverridePatch,
  timelineInactiveChoiceLabelKeys,
  timelineInactiveChoices,
  timelinePositionEditPatch,
  timelineScopeLabelKey,
  timelineTakeoverStillCurrent,
} = await import(pathToFileURL(path.join(coreDir, 'TimelineEdits.ts')).href);

const {
  decodePlacementRead,
  publicPlacementAccess,
  UI_PLACEMENTS_TIMELINE_V1_FEATURE,
  UI_PLACEMENTS_TIMELINE_V2_FEATURE,
} = await import(pathToFileURL(path.join(coreDir, 'UIPlacementsLegacyCompat.ts')).href);

const { placementEditorNoticeKey, UIPlacementReads } = await import(pathToFileURL(path.join(coreDir, 'UIPlacementReads.ts')).href);

const owner = { kind: 'hub_public', hub_scope: 'example-hub', manager_id: 'layout-manager' };
const recommendationDigest = 'timeline-recommendation-v2';

function makeTimelineRecommendation() {
  return {
    digest: recommendationDigest,
    baseline: [],
    timeline: {
      catalog: [
        { class_id: 'supervision', default_position: 'inside', hosts: ['web', 'ios', 'android', 'harmony'] },
        { class_id: 'patrol_followup', default_position: 'inside', hosts: ['web', 'harmony'] },
        { class_id: 'mode_change', default_position: 'outside', hosts: ['web', 'harmony'] },
        { class_id: 'draft_suggestion', default_position: 'outside', hosts: ['web'] },
      ],
      baseline: [
        {
          scope: 'global',
          initial_disclosure: 'collapsed',
          grouping: 'adjacent',
          style: 'compact',
          entries: [
            { class_id: 'supervision', position: 'inside' },
            { class_id: 'patrol_followup', position: 'inside' },
            { class_id: 'mode_change', position: 'outside' },
          ],
        },
      ],
      disclosures: ['collapsed', 'expanded'],
      groupings: ['adjacent', 'same_class', 'single'],
      styles: ['compact', 'card'],
    },
  };
}

function makeRead({
  revision = 'r1',
  adopted = false,
  overrides = [],
  effectiveTimeline = undefined,
  timelineV2 = true,
  withTimelineRec = true,
} = {}) {
  const recommendation = makeTimelineRecommendation();
  if (!withTimelineRec) delete recommendation.timeline;
  return {
    layout: {
      owner,
      revision,
      baseline: [],
      overrides: [],
      timeline: {
        adopted,
        baseline: [],
        overrides,
      },
    },
    recommendation,
    effectiveTimeline,
    timelineV2,
  };
}

test('timeline-compat.json fixture: pre-adoption inactive choices and take_over_timeline batch ordering', () => {
  const fixturePath = path.join(repoRoot, 'spec', 'fixtures', 'ui-placements', 'timeline-compat.json');
  const fixture = JSON.parse(fs.readFileSync(fixturePath, 'utf8'));
  const keepCase = fixture.cases.find((c) => c.name === 'take_over_timeline_keep_inactive_and_edit');
  assert.ok(keepCase);

  const read = {
    layout: keepCase.input.layout,
    recommendation: makeTimelineRecommendation(),
    timelineV2: true,
  };

  // Pre-existing overrides stored before adoption are surfaced as inactive choices.
  const inactive = timelineInactiveChoices(read);
  assert.deepEqual(inactive, [
    { scope: 'web:regular', kind: 'position', classId: 'mode_change', position: 'inside' },
  ]);

  const editor = harmonyTimelineEditor(read, 'compact', 'ready');
  assert.ok(editor);
  assert.equal(editor.adopted, false);
  assert.equal(editor.needsTakeover, true);
  assert.equal(editor.inactiveChoices.length, 1);
  // Only Harmony-hosted classes are exposed (draft_suggestion is web-only here).
  assert.deepEqual(editor.rows.map((r) => r.classId), ['supervision', 'patrol_followup', 'mode_change']);
  // Pre-adoption rows cannot clear overrides yet.
  assert.equal(editor.rows.every((r) => r.canRestore === false), true);

  // First edit prepends take_over_timeline as the first operation of the batch with keep_inactive_choices.
  const patchKeep = timelinePositionEditPatch(read, 'compact', 'supervision', 'outside', true);
  assert.ok(patchKeep);
  assert.equal(patchKeep.revision, 'r1');
  assert.deepEqual(patchKeep.owner, owner);
  assert.equal(patchKeep.operations.length, 2);
  assert.deepEqual(patchKeep.operations[0], {
    op: 'take_over_timeline',
    revision: 'r1',
    recommendation_digest: recommendationDigest,
    keep_inactive_choices: true,
  });
  assert.deepEqual(patchKeep.operations[1], {
    op: 'set_timeline_position',
    scope: 'harmony:compact',
    class_id: 'supervision',
    position: 'outside',
  });

  // Explicit false or omitted keep_inactive_choices discards inactive overrides.
  const patchDiscard = timelinePositionEditPatch(read, 'compact', 'supervision', 'outside', false);
  assert.equal(patchDiscard.operations[0].keep_inactive_choices, false);
  const patchOmitted = timelinePositionEditPatch(read, 'compact', 'supervision', 'outside');
  assert.equal('keep_inactive_choices' in patchOmitted.operations[0], false);
});

test('pre-adoption overrides containing only grouping (or disclosure/style) surface in inactiveChoices so user can choose keep_inactive_choices', () => {
  const groupingOnlyRead = makeRead({
    adopted: false,
    overrides: [
      { scope: 'web:regular', grouping: 'same_class' },
    ],
  });
  assert.deepEqual(timelineInactiveChoices(groupingOnlyRead), [
    { scope: 'web:regular', kind: 'grouping', grouping: 'same_class' },
  ]);
  const editor = harmonyTimelineEditor(groupingOnlyRead, 'compact', 'ready');
  assert.ok(editor);
  assert.equal(editor.needsTakeover, true);
  assert.equal(editor.inactiveChoices.length, 1);
  assert.deepEqual(editor.inactiveChoices[0], { scope: 'web:regular', kind: 'grouping', grouping: 'same_class' });

  const patchKeep = timelinePositionEditPatch(groupingOnlyRead, 'compact', 'supervision', 'outside', true);
  assert.equal(patchKeep?.operations[0]?.op, 'take_over_timeline');
  assert.equal(patchKeep?.operations[0]?.keep_inactive_choices, true);
  const patchDiscard = timelinePositionEditPatch(groupingOnlyRead, 'compact', 'supervision', 'outside', false);
  assert.equal(patchDiscard?.operations[0]?.keep_inactive_choices, false);

  // All three scene override leaves are surfaced alongside position overrides.
  const mixedRead = makeRead({
    adopted: false,
    overrides: [
      {
        scope: 'global',
        initial_disclosure: 'expanded',
        grouping: 'single',
        style: 'card',
        entries: [{ class_id: 'mode_change', position: 'inside' }],
      },
    ],
  });
  assert.deepEqual(timelineInactiveChoices(mixedRead), [
    { scope: 'global', kind: 'position', classId: 'mode_change', position: 'inside' },
    { scope: 'global', kind: 'initial_disclosure', disclosure: 'expanded' },
    { scope: 'global', kind: 'grouping', grouping: 'single' },
    { scope: 'global', kind: 'style', style: 'card' },
  ]);
});

test('subsequent adopted edits omit take_over_timeline and allow restoring overridden positions', () => {
  const adoptedRead = makeRead({
    revision: 'r2',
    adopted: true,
    overrides: [
      { scope: 'harmony:compact', entries: [{ class_id: 'supervision', position: 'outside' }] },
    ],
    effectiveTimeline: [
      {
        scope: 'harmony:compact',
        entries: [
          { class_id: 'supervision', position: 'outside' },
          { class_id: 'patrol_followup', position: 'inside' },
          { class_id: 'mode_change', position: 'outside' },
        ],
      },
    ],
  });

  assert.deepEqual(timelineInactiveChoices(adoptedRead), []);
  const editor = harmonyTimelineEditor(adoptedRead, 'compact', 'ready');
  assert.ok(editor);
  assert.equal(editor.adopted, true);
  assert.equal(editor.needsTakeover, false);
  const supRow = editor.rows.find((r) => r.classId === 'supervision');
  assert.equal(supRow.position, 'outside');
  assert.equal(supRow.canRestore, true);

  // Already adopted: no take_over_timeline op.
  const adoptedPos = timelinePositionEditPatch(adoptedRead, 'compact', 'patrol_followup', 'outside');
  assert.deepEqual(adoptedPos.operations, [
    { op: 'set_timeline_position', scope: 'harmony:compact', class_id: 'patrol_followup', position: 'outside' },
  ]);
  const clearOp = timelineClearOverridePatch(adoptedRead, 'compact', 'supervision');
  assert.deepEqual(clearOp.operations, [
    { op: 'clear_timeline_override', scope: 'harmony:compact', leaf: 'position', class_id: 'supervision' },
  ]);
  // Non-overridden class cannot be cleared.
  assert.equal(timelineClearOverridePatch(adoptedRead, 'compact', 'patrol_followup'), undefined);
});

test('fail closed on protected/unknown/non-Harmony classes and legacy Hubs without timeline_v2', () => {
  const read = makeRead({ adopted: true });
  assert.equal(timelinePositionEditPatch(read, 'compact', 'protected', 'inside'), undefined);
  assert.equal(timelinePositionEditPatch(read, 'compact', 'unknown', 'inside'), undefined);
  assert.equal(timelinePositionEditPatch(read, 'compact', 'draft_suggestion', 'inside'), undefined);
  assert.equal(timelinePositionEditPatch(read, 'compact', 'supervision', 'hidden'), undefined);
  assert.equal(timelineClearOverridePatch(makeRead({ adopted: false }), 'compact', 'supervision'), undefined);

  // Older Hub without ui_placements_timeline_v2 returns undefined so UI keeps legacy background switch.
  const legacyRead = makeRead({ timelineV2: false });
  assert.equal(harmonyTimelineEditor(legacyRead, 'compact', 'ready'), undefined);
  assert.equal(timelinePositionEditPatch(legacyRead, 'compact', 'supervision', 'outside'), undefined);
});

test('UIPlacementReads negotiates timeline_v2 with (view, resolvedHost, timeline), submits take_over_timeline batch, rereads, and blocks timeline ops on v1 Hubs', async () => {
  const helloV2 = {
    hub_id: 'example-hub',
    features: ['ui_placements_v1', UI_PLACEMENTS_TIMELINE_V1_FEATURE, UI_PLACEMENTS_TIMELINE_V2_FEATURE],
    ui_placements_owner: owner,
  };
  const accessV2 = publicPlacementAccess(helloV2, 'example-hub');
  assert.equal(accessV2?.timeline, true);
  assert.equal(accessV2?.timelineV2, true);

  let current = {
    layout: { owner, revision: 'r1', baseline: [], overrides: [], timeline: { adopted: false, baseline: [], overrides: [] } },
    recommendation: makeTimelineRecommendation(),
    effective_timeline: makeTimelineRecommendation().timeline.baseline,
  };
  const getCalls = [];
  const patchCalls = [];
  let published;

  const reads = new UIPlacementReads((value) => { published = value; });
  await reads.connect(
    helloV2,
    'example-hub',
    async (view, resolvedHost, timeline) => {
      getCalls.push({ view, resolvedHost, timeline });
      return current;
    },
    async (patch, view, timeline) => {
      patchCalls.push({ patch, view, timeline });
      current = {
        layout: {
          owner,
          revision: 'r2',
          baseline: [],
          overrides: [],
          timeline: {
            adopted: true,
            baseline: [],
            overrides: [{ scope: 'harmony:compact', entries: [{ class_id: 'supervision', position: 'outside' }] }],
          },
        },
        recommendation: makeTimelineRecommendation(),
        effective_timeline: [
          {
            scope: 'harmony:compact',
            entries: [{ class_id: 'supervision', position: 'outside' }],
          },
        ],
      };
      return { layout: current.layout };
    },
  );

  assert.equal(getCalls.length, 1);
  assert.equal(getCalls[0].timeline, true);
  assert.equal(published?.timelineV2, true);
  assert.equal(published?.layout.timeline?.adopted, false);

  const patch = timelinePositionEditPatch(published, 'compact', 'supervision', 'outside', true);
  assert.ok(patch);
  const ok = await reads.patch(patch);
  assert.equal(ok, true);
  assert.equal(patchCalls.length, 1);
  assert.equal(patchCalls[0].timeline, true);
  assert.equal(patchCalls[0].patch.operations[0].op, 'take_over_timeline');
  assert.equal(getCalls.length, 2, 'authoritative reread ran after timeline write');
  assert.equal(published?.layout.revision, 'r2');
  assert.equal(published?.layout.timeline?.adopted, true);

  // Older Hub with only v1 blocks timeline write operations fail-closed.
  const helloV1 = {
    hub_id: 'example-hub',
    features: ['ui_placements_v1', UI_PLACEMENTS_TIMELINE_V1_FEATURE],
    ui_placements_owner: owner,
  };
  let v1PatchCount = 0;
  const v1Reads = new UIPlacementReads(() => {});
  await v1Reads.connect(
    helloV1,
    'example-hub',
    async () => ({ layout: { owner, revision: 'r1', baseline: [], overrides: [] }, recommendation: makeTimelineRecommendation() }),
    async () => { v1PatchCount += 1; return { layout: { owner, revision: 'r2', baseline: [], overrides: [] } }; },
  );
  const blocked = await v1Reads.patch({
    owner,
    revision: 'r1',
    operations: [{ op: 'take_over_timeline', revision: 'r1', recommendation_digest: recommendationDigest }],
  });
  assert.equal(blocked, false);
  assert.equal(v1PatchCount, 0);

  // decodePlacementRead retains effective_timeline when valid.
  const decoded = decodePlacementRead(current, owner);
  assert.equal(decoded?.effectiveTimeline?.[0]?.entries?.[0]?.position, 'outside');
});

test('all HarmonyOS locales ship timeline class labels, takeover notice, and scene display labels for inactive choices', () => {
  const allClasses = [
    'supervision', 'conversation_relay', 'patrol_followup', 'scheduled_task', 'settled_dispatch',
    'settled_approval', 'inbox_auto_forward', 'extension_info', 'task_done_notice', 'auto_rollover',
    'today_briefing', 'active_task_card', 'answered_receipt', 'draft_suggestion',
    'dynamic_view_report', 'compaction_recap', 'mode_change', 'device_handoff',
  ];
  const requiredUiKeys = [
    'timeline_editor_position_inside',
    'timeline_editor_position_outside',
    'timeline_editor_disclosure',
    'timeline_editor_disclosure_collapsed',
    'timeline_editor_disclosure_expanded',
    'timeline_editor_grouping',
    'timeline_editor_grouping_adjacent',
    'timeline_editor_grouping_same_class',
    'timeline_editor_grouping_single',
    'timeline_editor_style',
    'timeline_editor_style_compact',
    'timeline_editor_style_card',
    'timeline_takeover_title',
    'timeline_takeover_all_assistants_notice',
    'timeline_takeover_inactive_heading',
    'timeline_takeover_keep_inactive',
    'timeline_takeover_confirm',
    'timeline_scope_global',
    'timeline_scope_compact',
    'timeline_scope_regular',
    'timeline_scope_harmony_compact',
    'timeline_scope_harmony_regular',
    'timeline_scope_android_compact',
    'timeline_scope_android_regular',
    'timeline_scope_ios_compact',
    'timeline_scope_ios_regular',
    'timeline_scope_macos',
    'timeline_scope_web_compact',
    'timeline_scope_web_regular',
    'device_kind_other',
  ];

  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const stringEntries = JSON.parse(
      fs.readFileSync(path.join(resourcesDir, locale, 'element', 'string.json'), 'utf8'),
    ).string;
    const bgEntries = JSON.parse(
      fs.readFileSync(path.join(resourcesDir, locale, 'element', 'background_activity.json'), 'utf8'),
    ).string;
    const byName = new Map([...stringEntries, ...bgEntries].map((item) => [item.name, item.value]));

    for (const classId of allClasses) {
      const key = timelineClassLabelKey(classId);
      assert.ok(byName.get(key), `${locale} missing class label key ${key}`);
    }
    for (const key of requiredUiKeys) {
      assert.ok(byName.get(key), `${locale} missing timeline UI key ${key}`);
    }
    if (locale === 'zh_CN') {
      assert.match(byName.get('timeline_takeover_all_assistants_notice'), /将应用到所有助手/);
    }
    if (locale === 'base' || locale === 'en_US') {
      assert.match(byName.get('timeline_takeover_all_assistants_notice'), /Applies to all assistants/);
    }
  }
});

test('ConversationLayoutSettings wires per-class position editing and takeover sheet without scene editing controls', () => {
  const editsSource = fs.readFileSync(path.join(coreDir, 'TimelineEdits.ts'), 'utf8');
  assert.equal(editsSource.includes('timelineSceneEditPatch'), false);
  assert.equal(editsSource.includes('effectiveBucketForScope'), false);
  assert.equal(editsSource.includes('timelineTakeoverFailureKey'), false);
  assert.match(editsSource, /effectiveTimelineForFormFactor/);
  assert.match(editsSource, /placementEditorNoticeKey/);

  const source = fs.readFileSync(path.join(componentsDir, 'ConversationLayoutSettings.ets'), 'utf8');
  assert.equal(source.includes('private noticeKey('), false, 'status notice mapping should live in one place');
  assert.match(source, /harmonyTimelineEditor/);
  assert.match(source, /timelinePositionEditPatch/);
  assert.match(source, /timelineClearOverridePatch/);
  assert.match(source, /timelineInactiveChoiceLabel/);
  assert.match(source, /timelineInactiveChoiceLabelKeys/);
  assert.equal(source.includes('timelineSceneEditPatch'), false);
  assert.equal(source.includes('timelineSceneCard'), false);
  assert.equal(source.includes('requestTimelineScene'), false);
  assert.match(source, /timeline_takeover_all_assistants_notice/);
  assert.match(source, /timelineTakeoverSheet/);
  assert.match(source, /timelineKeepInactive/);
  assert.match(source, /editTimelinePlacement/);
  // Legacy fallback row remains intact when timelineEditor is undefined.
  assert.match(source, /this\.backgroundActivityRow\(\)/);

  const clientSource = fs.readFileSync(path.join(modelsDir, 'ClientModel.ets'), 'utf8');
  assert.match(clientSource, /async editTimelinePlacement\(/);

  // Confirm no timelineOrResolvedHost overload remains.
  for (const file of [
    path.join(coreDir, 'UIPlacementReads.ts'),
    path.join(modelsDir, 'HubRepository.ets'),
    path.join(modelsDir, 'ClientConnectionController.ets'),
  ]) {
    assert.equal(fs.readFileSync(file, 'utf8').includes('timelineOrResolvedHost'), false, file);
  }

  // Takeover sheet reuses system close action (no duplicate Cancel footer), spans confirm full width,
  // displays inline takeover errors, preserves pending state via resolveTimelineTakeoverOutcome,
  // and routes system close through onCancel while blocking dismissal during submission.
  const takeoverSheet = source.slice(
    source.indexOf('@Builder timelineTakeoverSheet()'),
    source.indexOf('@Builder backgroundActivitySection()'),
  );
  assert.equal(takeoverSheet.includes("Button(tr('cancel'))"), false, 'takeover sheet must not add a duplicate Cancel button');
  assert.match(takeoverSheet, /if \(this\.timelineTakeoverError\) this\.detail\(this\.timelineTakeoverError\)/);
  assert.match(
    takeoverSheet,
    /Button\(tr\('timeline_takeover_confirm'\)\)[\s\S]*?\.width\('100%'\)[\s\S]*?\.id\('settings\.timeline-takeover\.confirm'\)/,
  );

  const backgroundSection = source.slice(
    source.indexOf('@Builder backgroundActivitySection()'),
    source.indexOf('@Builder placementRows('),
  );
  assert.match(backgroundSection, /showClose:\s*true/);
  assert.match(
    backgroundSection,
    /onWillDismiss:\s*\(dismiss:\s*DismissSheetAction\):\s*void\s*=>\s*\{[\s\S]*?if\s*\(!this\.timelineApplying\)\s*\{[\s\S]*?this\.onCancel\(\);[\s\S]*?dismiss\.dismiss\(\);[\s\S]*?\}/,
  );

  const confirmMethod = source.slice(
    source.indexOf('private async confirmTimelineTakeover()'),
    source.indexOf('@Builder timelineClassRow('),
  );
  assert.match(confirmMethod, /saved = await this\.model\.editTimelinePlacement\(patch\)/);
  assert.match(confirmMethod, /resolveTimelineTakeoverOutcome\(/);
  const finallyBlock = confirmMethod.slice(confirmMethod.indexOf('finally {'), confirmMethod.indexOf('const outcome'));
  assert.equal(finallyBlock.includes('timelineTakeoverOpen = false'), false, 'finally must not unconditionally close the sheet');
  assert.equal(finallyBlock.includes('timelinePendingEdit = undefined'), false, 'finally must not unconditionally drop pending edit');
});

test('unknown timeline class IDs fall back to a generic localized label across all HarmonyOS locales', () => {
  const unknownClassId = 'future_agent_digest';
  const key = timelineClassLabelKey(unknownClassId);
  assert.equal(key, 'conversation_layout_recommendation_item');
  assert.notEqual(key, undefined);
  assert.equal(key.includes(unknownClassId), false);

  const read = makeRead({
    adopted: false,
    overrides: [
      {
        scope: 'web:regular',
        entries: [
          { class_id: unknownClassId, position: 'inside' },
          { class_id: '', position: 'outside' },
        ],
      },
    ],
  });

  const choices = timelineInactiveChoices(read);
  assert.deepEqual(choices, [
    { scope: 'web:regular', kind: 'position', classId: unknownClassId, position: 'inside' },
  ]);

  const keys = timelineInactiveChoiceLabelKeys(choices[0]);
  assert.deepEqual(keys, [
    'timeline_scope_web_regular',
    'conversation_layout_recommendation_item',
    'timeline_editor_position_inside',
  ]);

  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const stringEntries = JSON.parse(
      fs.readFileSync(path.join(resourcesDir, locale, 'element', 'string.json'), 'utf8'),
    ).string;
    const byName = new Map(stringEntries.map((item) => [item.name, item.value]));
    const rendered = keys.map((k) => {
      const value = byName.get(k);
      assert.ok(value, `${locale} missing fallback label key ${k}`);
      return value;
    }).join(' · ');
    assert.equal(rendered.includes(unknownClassId), false, `${locale} leaked raw class ID in "${rendered}"`);
  }
});

test('failed takeover write with unchanged revision/digest preserves pending edit and keep_inactive choice for manual retry', async () => {
  const helloV2 = {
    hub_id: 'example-hub',
    features: ['ui_placements_v1', UI_PLACEMENTS_TIMELINE_V1_FEATURE, UI_PLACEMENTS_TIMELINE_V2_FEATURE],
    ui_placements_owner: owner,
  };

  let current = {
    layout: {
      owner,
      revision: 'r1',
      baseline: [],
      overrides: [],
      timeline: {
        adopted: false,
        baseline: [],
        overrides: [{ scope: 'web:regular', entries: [{ class_id: 'mode_change', position: 'inside' }] }],
      },
    },
    recommendation: makeTimelineRecommendation(),
    effective_timeline: makeTimelineRecommendation().timeline.baseline,
  };

  let published;
  let status = 'loading';
  let writeAttempt = 0;
  const submittedPatches = [];

  const reads = new UIPlacementReads(
    (value) => { published = value; },
    (nextStatus) => { status = nextStatus; },
  );

  await reads.connect(
    helloV2,
    'example-hub',
    async () => current,
    async (patch) => {
      writeAttempt += 1;
      submittedPatches.push(patch);
      if (writeAttempt === 1) {
        const err = new Error('transient hub error');
        err.status = 500;
        throw err;
      }
      current = {
        layout: {
          owner,
          revision: 'r2',
          baseline: [],
          overrides: [],
          timeline: {
            adopted: true,
            baseline: [],
            overrides: [
              { scope: 'web:regular', entries: [{ class_id: 'mode_change', position: 'inside' }] },
              { scope: 'harmony:compact', entries: [{ class_id: 'supervision', position: 'outside' }] },
            ],
          },
        },
        recommendation: makeTimelineRecommendation(),
        effective_timeline: [
          { scope: 'harmony:compact', entries: [{ class_id: 'supervision', position: 'outside' }] },
        ],
      };
      return { layout: current.layout };
    },
  );

  // User opens takeover sheet and toggles keep_inactive_choices = true.
  const initialEditor = harmonyTimelineEditor(published, 'compact', status);
  assert.ok(initialEditor);
  let open = true;
  let pendingEdit = { classId: 'supervision', position: 'outside' };
  let keepInactive = true;
  let errorKey = '';
  const expectedRevision = initialEditor.revision;
  const expectedDigest = initialEditor.recommendationDigest;

  // Attempt 1: transient failure with unchanged revision and digest.
  const firstPatch = timelinePositionEditPatch(published, 'compact', pendingEdit.classId, pendingEdit.position, keepInactive);
  assert.ok(firstPatch);
  const firstSaved = await reads.patch(firstPatch);
  assert.equal(firstSaved, false);
  assert.equal(status, 'failed');

  const editorAfterFailure = harmonyTimelineEditor(published, 'compact', status);
  assert.ok(editorAfterFailure);
  assert.equal(editorAfterFailure.canEdit, true);
  const firstOutcome = resolveTimelineTakeoverOutcome(
    firstSaved, editorAfterFailure, initialEditor.scope, expectedRevision, expectedDigest, status);
  assert.deepEqual(firstOutcome, { close: false, errorKey: 'conversation_layout_unconfirmed' });
  if (firstOutcome.close) {
    open = false;
    pendingEdit = undefined;
  } else {
    errorKey = firstOutcome.errorKey;
  }

  // Sheet stays open, pending edit and keepInactive choice are preserved, and failure notice is set.
  assert.equal(open, true);
  assert.deepEqual(pendingEdit, { classId: 'supervision', position: 'outside' });
  assert.equal(keepInactive, true);
  assert.equal(errorKey, 'conversation_layout_unconfirmed');

  // Attempt 2: user explicitly taps Confirm again and succeeds with the same preserved selections.
  const retryPatch = timelinePositionEditPatch(published, 'compact', pendingEdit.classId, pendingEdit.position, keepInactive);
  assert.ok(retryPatch);
  const secondSaved = await reads.patch(retryPatch);
  assert.equal(secondSaved, true);
  assert.equal(submittedPatches.length, 2);
  assert.equal(submittedPatches[1].operations[0].op, 'take_over_timeline');
  assert.equal(submittedPatches[1].operations[0].keep_inactive_choices, true);
  assert.deepEqual(submittedPatches[1].operations[1], {
    op: 'set_timeline_position',
    scope: 'harmony:compact',
    class_id: 'supervision',
    position: 'outside',
  });

  const editorAfterSuccess = harmonyTimelineEditor(published, 'compact', status);
  const secondOutcome = resolveTimelineTakeoverOutcome(
    secondSaved, editorAfterSuccess, initialEditor.scope, expectedRevision, expectedDigest, status);
  assert.deepEqual(secondOutcome, { close: true, errorKey: '' });
  if (secondOutcome.close) {
    open = false;
    pendingEdit = undefined;
    errorKey = '';
  }
  assert.equal(open, false);
  assert.equal(pendingEdit, undefined);
  assert.equal(errorKey, '');
  assert.equal(published?.layout.timeline?.adopted, true);
});

test('failed takeover write closes sheet when revision, recommendation digest, or adoption state changed, and maps unavailable status', async () => {
  const helloV2 = {
    hub_id: 'example-hub',
    features: ['ui_placements_v1', UI_PLACEMENTS_TIMELINE_V1_FEATURE, UI_PLACEMENTS_TIMELINE_V2_FEATURE],
    ui_placements_owner: owner,
  };

  let current = {
    layout: { owner, revision: 'r1', baseline: [], overrides: [], timeline: { adopted: false, baseline: [], overrides: [] } },
    recommendation: makeTimelineRecommendation(),
    effective_timeline: makeTimelineRecommendation().timeline.baseline,
  };
  let published;
  let status = 'loading';
  const reads = new UIPlacementReads((value) => { published = value; }, (next) => { status = next; });
  await reads.connect(
    helloV2,
    'example-hub',
    async () => current,
    async () => {
      // Simulate another peer committing r2 while our PATCH conflicts (409).
      current = {
        ...current,
        layout: { ...current.layout, revision: 'r2' },
      };
      const err = new Error('conflict');
      err.status = 409;
      throw err;
    },
  );

  const patch = timelinePositionEditPatch(published, 'compact', 'supervision', 'outside');
  const saved = await reads.patch(patch);
  assert.equal(saved, false);
  assert.equal(status, 'conflict');
  assert.equal(published?.layout.revision, 'r2');

  const afterConflictEditor = harmonyTimelineEditor(published, 'compact', status);
  assert.deepEqual(
    resolveTimelineTakeoverOutcome(saved, afterConflictEditor, 'harmony:compact', 'r1', recommendationDigest, status),
    { close: true, errorKey: '' },
  );

  // Recommendation digest changed with same revision -> closes.
  const digestChangedRead = makeRead({ revision: 'r1', adopted: false });
  digestChangedRead.recommendation.digest = 'timeline-recommendation-v3';
  const digestChangedEditor = harmonyTimelineEditor(digestChangedRead, 'compact', 'failed');
  assert.deepEqual(
    resolveTimelineTakeoverOutcome(false, digestChangedEditor, 'harmony:compact', 'r1', recommendationDigest, 'failed'),
    { close: true, errorKey: '' },
  );

  // Scope changed with same revision & digest -> closes.
  const scopeChangedEditor = harmonyTimelineEditor(makeRead({ revision: 'r1', adopted: false }), 'regular', 'failed');
  assert.equal(timelineTakeoverStillCurrent(scopeChangedEditor, 'harmony:compact', 'r1', recommendationDigest), false);
  assert.deepEqual(
    resolveTimelineTakeoverOutcome(false, scopeChangedEditor, 'harmony:compact', 'r1', recommendationDigest, 'failed'),
    { close: true, errorKey: '' },
  );

  // Same scope, revision & digest -> maps each status through placementEditorNoticeKey without fabricating unconfirmed.
  const unchangedRead = makeRead({ revision: 'r1', adopted: false });
  const expectedByStatus = [
    ['loading', 'conversation_layout_checking'],
    ['saving', 'saving'],
    ['legacy', 'conversation_layout_legacy'],
    ['offline', 'conversation_layout_offline'],
    ['unavailable', 'conversation_layout_offline'],
    ['conflict', 'conversation_layout_conflict'],
    ['failed', 'conversation_layout_unconfirmed'],
    ['ready', ''],
  ];
  for (const [editorStatus, expectedNotice] of expectedByStatus) {
    assert.equal(placementEditorNoticeKey(editorStatus), expectedNotice);
    const editorForStatus = harmonyTimelineEditor(unchangedRead, 'compact', editorStatus);
    assert.deepEqual(
      resolveTimelineTakeoverOutcome(false, editorForStatus, 'harmony:compact', 'r1', recommendationDigest, editorStatus),
      { close: false, errorKey: expectedNotice },
    );
  }

  // Missing editor (e.g., disconnected) -> closes.
  assert.deepEqual(
    resolveTimelineTakeoverOutcome(false, undefined, 'harmony:compact', 'r1', recommendationDigest, 'offline'),
    { close: true, errorKey: '' },
  );
});

function loadConversationLayoutSettingsClass() {
  const source = fs.readFileSync(path.join(componentsDir, 'ConversationLayoutSettings.ets'), 'utf8');
  const plain = source.slice(source.indexOf('const secondaryGroups'))
    .replace(/^  (?:@Builder (\w+)|build)\([^\n]*\) \{[\s\S]*?^  \}$/gm, '')
    .replace(/@Monitor\([^\n]*\)/g, '')
    .replace(/@(ComponentV2|Require|Param|Event|Local|Computed|Builder)\b\s*/g, '')
    .replace('export struct ConversationLayoutSettings', 'class ConversationLayoutSettings');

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
    conversationPlacementRows: () => [],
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
    harmonyTimelineEditor,
    resolveTimelineTakeoverOutcome,
    timelineClassLabelKey,
    timelineClearOverridePatch,
    timelineInactiveChoiceLabelKeys,
    timelinePositionEditPatch,
    timelineTakeoverStillCurrent,
    applyServerPlanPatch: noop,
    defaultSelectedPlanKeys: () => new Set(),
    formatPlanValueLabel: noop,
    groupPlanChangesByRegion: () => [],
    harmonyPlacementScope: (formFactor) => 'harmony:' + formFactor,
    overallRecommendationDismissKey: () => '',
    placementEditorWritable: (status) => status === 'ready' || status === 'conflict' || status === 'failed',
    placementMovePatch: noop,
    planOverrideCount: () => 0,
    planTotalChangeCount: () => 0,
    presetApplicableKeys: () => [],
    presetChangeCount: () => 0,
    presetGlobalChangeCount: () => 0,
    protectedUndoPatch: noop,
    placementEditorNoticeKey,
    isSingularCount: () => false,
    tr: (key) => key,
    deviceLook: { hiddenChatTools: [], ready: true },
    savedPromptsFor: () => ({ configure: noop, promptsFor: () => [], state: 'ready', error: '' }),
    nativeEnvironment: { isCompactSlab: false, safeBottomPx: 0 },
    overallRecommendationPreference: { load: noop, snapshot: () => [], dismiss: noop },
    nativeSheetInset: () => 0,
  };

  return new Function(
    ...Object.keys(bindings),
    stripTypeScriptTypes(plain, { mode: 'transform' }) + '\nreturn ConversationLayoutSettings;',
  )(...Object.values(bindings));
}

function createSettingsPage({ read, status = 'ready', formFactor = 'compact', viewerRole = 'full', editTimelinePlacement }) {
  const SettingsClass = loadConversationLayoutSettingsClass();
  const page = new SettingsClass();
  page.active = true;
  page.formFactor = formFactor;
  page.model = {
    connected: true,
    viewerRole,
    publicPlacementRead: read,
    publicPlacementEditorStatus: status,
    scope: () => 'example-hub',
    connectionGeneration: () => 1,
    editTimelinePlacement,
  };
  return page;
}

test('ConversationLayoutSettings: switching formFactor while takeover sheet is idle closes sheet and blocks cross-scope confirm', async () => {
  const submitted = [];
  const read = makeRead({
    revision: 'r1',
    adopted: false,
    overrides: [{ scope: 'web:regular', entries: [{ class_id: 'mode_change', position: 'inside' }] }],
  });
  const page = createSettingsPage({
    read,
    formFactor: 'compact',
    editTimelinePlacement: async (patch) => {
      submitted.push(patch);
      return true;
    },
  });

  const supervisionRow = page.timelineEditor.rows.find((row) => row.classId === 'supervision');
  assert.ok(supervisionRow);
  page.requestTimelinePosition(supervisionRow, 1, page.editorKey());
  page.timelineKeepInactive = true;
  assert.equal(page.timelineTakeoverOpen, true);
  assert.equal(page.timelineTakeoverScope, 'harmony:compact');

  // Switching compact -> regular while idle closes and resets via closeTimelineTakeoverOnChange.
  page.formFactor = 'regular';
  page.closeTimelineTakeoverOnChange();
  assert.equal(page.timelineTakeoverOpen, false);
  assert.equal(page.timelinePendingEdit, undefined);
  assert.equal(page.timelineKeepInactive, false);
  assert.equal(page.timelineTakeoverScope, '');
  assert.equal(submitted.length, 0);

  // Even if confirm runs before the monitor fires after a formFactor switch, it closes without writing.
  page.formFactor = 'compact';
  page.requestTimelinePosition(supervisionRow, 1, page.editorKey());
  page.timelineKeepInactive = true;
  page.formFactor = 'regular';
  await page.confirmTimelineTakeover();
  assert.equal(page.timelineTakeoverOpen, false);
  assert.equal(page.timelinePendingEdit, undefined);
  assert.equal(page.timelineKeepInactive, false);
  assert.equal(page.timelineTakeoverScope, '');
  assert.equal(submitted.length, 0);
});

test('ConversationLayoutSettings: switching formFactor during an in-flight takeover write waits for completion and closes on both failure and success', async () => {
  // Case 1: in-flight write fails while formFactor changes compact -> regular (revision and digest unchanged).
  {
    const submitted = [];
    let finishWrite;
    const read = makeRead({
      revision: 'r1',
      adopted: false,
      overrides: [{ scope: 'web:regular', entries: [{ class_id: 'mode_change', position: 'inside' }] }],
    });
    const page = createSettingsPage({
      read,
      formFactor: 'compact',
      editTimelinePlacement: (patch) => {
        submitted.push(patch);
        return new Promise((resolve) => { finishWrite = resolve; });
      },
    });

    const supervisionRow = page.timelineEditor.rows.find((row) => row.classId === 'supervision');
    page.requestTimelinePosition(supervisionRow, 1, page.editorKey());
    page.timelineKeepInactive = true;

    const confirmPromise = page.confirmTimelineTakeover();
    assert.equal(page.timelineApplying, true);
    assert.equal(submitted.length, 1);
    assert.equal(submitted[0].operations[1].scope, 'harmony:compact');

    // Form factor changes mid-flight: sheet waits until the write returns.
    page.formFactor = 'regular';
    page.closeTimelineTakeoverOnChange();
    assert.equal(page.timelineTakeoverOpen, true, 'sheet stays open until in-flight write returns');

    page.model.publicPlacementEditorStatus = 'failed';
    finishWrite(false);
    await confirmPromise;

    assert.equal(page.timelineApplying, false);
    assert.equal(page.timelineTakeoverOpen, false, 'sheet closes after failed write returns on changed scope');
    assert.equal(page.timelinePendingEdit, undefined);
    assert.equal(page.timelineKeepInactive, false);
    assert.equal(page.timelineTakeoverError, '');
    assert.equal(page.timelineTakeoverScope, '');
    assert.equal(submitted.length, 1, 'must not auto-retry or write to harmony:regular');
  }

  // Case 2: in-flight write succeeds while formFactor changes compact -> regular.
  {
    const submitted = [];
    let finishWrite;
    const read = makeRead({ revision: 'r1', adopted: false });
    const page = createSettingsPage({
      read,
      formFactor: 'compact',
      editTimelinePlacement: (patch) => {
        submitted.push(patch);
        return new Promise((resolve) => { finishWrite = resolve; });
      },
    });

    const supervisionRow = page.timelineEditor.rows.find((row) => row.classId === 'supervision');
    page.requestTimelinePosition(supervisionRow, 1, page.editorKey());

    const confirmPromise = page.confirmTimelineTakeover();
    assert.equal(page.timelineApplying, true);
    assert.equal(submitted.length, 1);
    assert.equal(submitted[0].operations[1].scope, 'harmony:compact');

    page.formFactor = 'regular';
    page.closeTimelineTakeoverOnChange();
    assert.equal(page.timelineTakeoverOpen, true, 'sheet stays open until in-flight write returns');

    page.model.publicPlacementRead = makeRead({ revision: 'r2', adopted: true });
    finishWrite(true);
    await confirmPromise;

    assert.equal(page.timelineApplying, false);
    assert.equal(page.timelineTakeoverOpen, false);
    assert.equal(page.timelinePendingEdit, undefined);
    assert.equal(page.timelineTakeoverScope, '');
    assert.equal(submitted.length, 1);
  }
});

test('ConversationLayoutSettings: same-scope failure preserves pending edit for manual retry, and non-submitted statuses never report unconfirmed', async () => {
  // Part A: real UIPlacementReads failure on same scope -> preserves state -> manual retry succeeds.
  const helloV2 = {
    hub_id: 'example-hub',
    features: ['ui_placements_v1', UI_PLACEMENTS_TIMELINE_V1_FEATURE, UI_PLACEMENTS_TIMELINE_V2_FEATURE],
    ui_placements_owner: owner,
  };
  let current = {
    layout: {
      owner,
      revision: 'r1',
      baseline: [],
      overrides: [],
      timeline: {
        adopted: false,
        baseline: [],
        overrides: [{ scope: 'web:regular', entries: [{ class_id: 'mode_change', position: 'inside' }] }],
      },
    },
    recommendation: makeTimelineRecommendation(),
    effective_timeline: makeTimelineRecommendation().timeline.baseline,
  };
  let attempts = 0;
  const submittedPatches = [];
  const page = createSettingsPage({
    read: undefined,
    status: 'loading',
    formFactor: 'compact',
    editTimelinePlacement: async (patch) => reads.patch(patch),
  });
  const reads = new UIPlacementReads(
    (value) => { page.model.publicPlacementRead = value; },
    (nextStatus) => { page.model.publicPlacementEditorStatus = nextStatus; },
  );
  await reads.connect(
    helloV2,
    'example-hub',
    async () => current,
    async (patch) => {
      attempts += 1;
      submittedPatches.push(patch);
      if (attempts === 1) {
        const err = new Error('transient error');
        err.status = 500;
        throw err;
      }
      current = {
        ...current,
        layout: {
          ...current.layout,
          revision: 'r2',
          timeline: {
            adopted: true,
            baseline: [],
            overrides: [
              { scope: 'web:regular', entries: [{ class_id: 'mode_change', position: 'inside' }] },
              { scope: 'harmony:compact', entries: [{ class_id: 'supervision', position: 'outside' }] },
            ],
          },
        },
      };
      return { layout: current.layout };
    },
  );

  const supervisionRow = page.timelineEditor.rows.find((row) => row.classId === 'supervision');
  page.requestTimelinePosition(supervisionRow, 1, page.editorKey());
  page.timelineKeepInactive = true;

  await page.confirmTimelineTakeover();
  assert.equal(page.timelineTakeoverOpen, true);
  assert.deepEqual(page.timelinePendingEdit?.classId, 'supervision');
  assert.equal(page.timelinePendingEdit?.position, 'outside');
  assert.equal(page.timelineKeepInactive, true);
  assert.equal(page.timelineTakeoverScope, 'harmony:compact');
  assert.equal(page.timelineTakeoverError, 'conversation_layout_unconfirmed');

  await page.confirmTimelineTakeover();
  assert.equal(page.timelineTakeoverOpen, false);
  assert.equal(page.timelinePendingEdit, undefined);
  assert.equal(submittedPatches.length, 2);
  assert.equal(submittedPatches[1].operations[0].keep_inactive_choices, true);
  assert.equal(submittedPatches[1].operations[1].scope, 'harmony:compact');

  // Part B: non-submitted statuses inside confirmTimelineTakeover use placementEditorNoticeKey and never show unconfirmed.
  let blockedWrites = 0;
  const statusPage = createSettingsPage({
    read: makeRead({ revision: 'r1', adopted: false }),
    status: 'ready',
    formFactor: 'compact',
    editTimelinePlacement: async () => {
      blockedWrites += 1;
      return false;
    },
  });
  const row = statusPage.timelineEditor.rows.find((candidate) => candidate.classId === 'supervision');
  statusPage.requestTimelinePosition(row, 1, statusPage.editorKey());

  for (const [statusCase, expectedNotice] of [
    ['loading', 'conversation_layout_checking'],
    ['saving', 'saving'],
    ['legacy', 'conversation_layout_legacy'],
    ['unavailable', 'conversation_layout_offline'],
    ['offline', 'conversation_layout_offline'],
  ]) {
    statusPage.model.publicPlacementEditorStatus = statusCase;
    statusPage.timelineTakeoverError = '';
    await statusPage.confirmTimelineTakeover();
    assert.equal(statusPage.timelineTakeoverOpen, true, `${statusCase} keeps sheet open`);
    assert.equal(statusPage.timelineTakeoverError, expectedNotice, `${statusCase} maps to ${expectedNotice}`);
    assert.equal(blockedWrites, 0, `${statusCase} must not submit a write`);
  }

  // When viewerRole is not full (canEdit effectively false) and status is ready, do not report a write failure.
  statusPage.model.publicPlacementEditorStatus = 'ready';
  statusPage.model.viewerRole = 'readonly';
  statusPage.timelineTakeoverError = 'conversation_layout_unconfirmed';
  await statusPage.confirmTimelineTakeover();
  assert.equal(statusPage.timelineTakeoverOpen, true);
  assert.equal(statusPage.timelineTakeoverError, '', 'ready without full permission must not report write failure');
  assert.equal(blockedWrites, 0);

  // All non-empty notice keys exist across all four HarmonyOS locales.
  const noticeKeys = [
    'conversation_layout_checking',
    'saving',
    'conversation_layout_legacy',
    'conversation_layout_offline',
    'conversation_layout_conflict',
    'conversation_layout_unconfirmed',
  ];
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const entries = JSON.parse(
      fs.readFileSync(path.join(resourcesDir, locale, 'element', 'string.json'), 'utf8'),
    ).string;
    const byName = new Map(entries.map((item) => [item.name, item.value]));
    for (const key of noticeKeys) {
      assert.ok(byName.get(key), `${locale} missing notice key ${key}`);
    }
  }
});

test('multi-scope inactive choices label every row with localized scope and never leak raw scope strings', () => {
  const scopes = [
    'global',
    'compact',
    'regular',
    'harmony:compact',
    'harmony:regular',
    'web:compact',
    'web:regular',
    'ios:compact',
    'ios:regular',
    'android:compact',
    'android:regular',
    'macos:regular',
    'future:compact',
  ];
  const read = makeRead({
    adopted: false,
    overrides: [
      { scope: 'global', entries: [{ class_id: 'patrol_followup', position: 'inside' }], grouping: 'same_class' },
      { scope: 'harmony:compact', entries: [{ class_id: 'patrol_followup', position: 'outside' }] },
      { scope: 'harmony:regular', entries: [{ class_id: 'patrol_followup', position: 'inside' }] },
      { scope: 'web:regular', entries: [{ class_id: 'patrol_followup', position: 'outside' }], style: 'card' },
      { scope: 'compact', entries: [{ class_id: 'patrol_followup', position: 'inside' }] },
      { scope: 'regular', entries: [{ class_id: 'patrol_followup', position: 'outside' }] },
      { scope: 'future:compact', entries: [{ class_id: 'patrol_followup', position: 'outside' }] },
    ],
  });

  const choices = timelineInactiveChoices(read);
  assert.equal(choices.length, 9);
  assert.equal(timelineScopeLabelKey('future:compact'), 'device_kind_other');

  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const stringEntries = JSON.parse(
      fs.readFileSync(path.join(resourcesDir, locale, 'element', 'string.json'), 'utf8'),
    ).string;
    const bgEntries = JSON.parse(
      fs.readFileSync(path.join(resourcesDir, locale, 'element', 'background_activity.json'), 'utf8'),
    ).string;
    const byName = new Map([...stringEntries, ...bgEntries].map((item) => [item.name, item.value]));

    // Every known scope resolves to a non-empty localized label without raw wire tokens.
    const scopeLabels = scopes.map((scope) => {
      const label = byName.get(timelineScopeLabelKey(scope));
      assert.ok(label, `${locale} missing label for scope ${scope}`);
      assert.equal(label.includes(':'), false, `${locale} leaked raw scope token in ${label}`);
      return label;
    });
    assert.equal(new Set(scopeLabels).size, scopes.length, `${locale} should give distinct labels to every distinct scope`);

    // Same class across phone, tablet, Web, form factors, global, and unknown scope renders distinct rows.
    const renderedRows = choices.map((choice) => {
      const keys = timelineInactiveChoiceLabelKeys(choice);
      assert.equal(keys.length, 3);
      const rendered = keys.map((key) => {
        const value = byName.get(key);
        assert.ok(value, `${locale} missing value for key ${key}`);
        return value;
      }).join(' · ');
      assert.equal(rendered.includes(choice.scope), false, `${locale} leaked raw scope ${choice.scope} in "${rendered}"`);
      return rendered;
    });
    assert.equal(new Set(renderedRows).size, renderedRows.length, `${locale} multi-scope rows must not look duplicated`);
  }
});
