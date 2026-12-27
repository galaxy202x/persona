package persona.feature.settings

import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.CompactFocusPresetId
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEdit
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEditor
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementApplyPlan
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementManagerID
import persona.core.contracts.generated.UIPlacementOwnerKind
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementPlan
import persona.core.contracts.generated.UIPlacementPlanChange
import persona.core.contracts.generated.UIPlacementPlanChangeState
import persona.core.contracts.generated.UIPlacementPlanSource
import persona.core.contracts.generated.UIPlacementPlanSourceKind
import persona.core.contracts.generated.UIPlacementPlanValue
import persona.core.contracts.generated.UIPlacementPreset
import persona.core.contracts.generated.UIPlacementProtectedUndo
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementTimelineClassID
import persona.core.contracts.generated.UIPlacementTimelinePlanChange
import persona.core.contracts.generated.UIPlacementTimelinePosition
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class CompactFocusPresetSettingsTest {
    @get:Rule val rule = createComposeRule()

    private val owner = UIPlacementOwnerRef(UIPlacementOwnerKind.HubPublic, "hub", UIPlacementManagerID("owner"))
    private val global = UIPlacementScope("global")
    private val client = UIPlacementScope("android:compact")
    private val headerRegion = UIPlacementRegionID("core/conversation.header")
    private val processRegion = UIPlacementRegionID("core/message.process-blocks")
    private val filesId = UIPlacementID("core/conversation.files")
    private val bgId = UIPlacementID("core/message.background-activity")

    private fun snapshot(
        planSupported: Boolean = true,
        withPreset: Boolean = true,
        withPresetUndo: Boolean = false,
    ): UIPlacementSnapshot = UIPlacementSnapshot(
        layout = UIPlacementLayout(owner, UIPlacementRevision("rev-1")),
        recommendation = UIPlacementRecommendation(
            digest = "digest-1",
            presets = if (withPreset) listOf(UIPlacementPreset(id = CompactFocusPresetId)) else null,
        ),
        protectedUndo = if (withPresetUndo) {
            UIPlacementProtectedUndo(
                revision = UIPlacementRevision("rev-1"),
                presetId = CompactFocusPresetId,
                scopes = listOf(global),
            )
        } else null,
        planSupported = planSupported,
    )

    private fun presetPlan(
        includeGlobal: Boolean = true,
        includeTimeline: Boolean = false,
        empty: Boolean = false,
    ): UIPlacementPlan = UIPlacementPlan(
        owner = owner,
        revision = UIPlacementRevision("rev-1"),
        scope = client,
        source = UIPlacementPlanSource(UIPlacementPlanSourceKind.Preset, CompactFocusPresetId),
        planDigest = "preset-plan-1",
        changes = if (empty) emptyList() else buildList {
            add(
                UIPlacementPlanChange(
                    key = "opaque-limit",
                    regionId = headerRegion,
                    leaf = UIPlacementLeaf.Limit,
                    writeScope = client,
                    current = UIPlacementPlanValue(limit = 4),
                    target = UIPlacementPlanValue(limit = 2),
                    state = UIPlacementPlanChangeState.Update,
                ),
            )
            add(
                UIPlacementPlanChange(
                    key = "opaque-files",
                    regionId = headerRegion,
                    id = filesId,
                    leaf = UIPlacementLeaf.Visibility,
                    writeScope = client,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.Pinned),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                    state = UIPlacementPlanChangeState.Update,
                ),
            )
            if (includeGlobal) {
                add(
                    UIPlacementPlanChange(
                        key = "opaque-bg",
                        regionId = processRegion,
                        id = bgId,
                        leaf = UIPlacementLeaf.Visibility,
                        writeScope = global,
                        current = UIPlacementPlanValue(visibility = UIPlacementVisibility.Pinned),
                        target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                        state = UIPlacementPlanChangeState.Update,
                    ),
                )
            }
        },
        timelineChanges = if (!empty && includeTimeline) {
            listOf(
                UIPlacementTimelinePlanChange(
                    key = "opaque-tl-mode",
                    classId = UIPlacementTimelineClassID.ModeChange,
                    writeScope = global,
                    current = UIPlacementTimelinePosition.Outside,
                    target = UIPlacementTimelinePosition.Inside,
                    state = UIPlacementPlanChangeState.Update,
                ),
            )
        } else null,
    )

    private fun editorFor(
        snapshot: UIPlacementSnapshot,
        patches: MutableList<UIPlacementPatch>,
        plan: UIPlacementPlan? = presetPlan(),
        access: UIPlacementAccess = UIPlacementAccess.Ready,
        editResult: () -> UIPlacementEditResult = { UIPlacementEditResult.Saved },
        onFetchPlan: () -> Unit = {},
    ): UIPlacementEditor =
        object : UIPlacementEditor {
            override val state = MutableStateFlow(UIPlacementEditorState(snapshot, access))
            override fun refresh() = Unit
            override suspend fun edit(preview: UIPlacementSnapshot, change: UIPlacementEdit): UIPlacementEditResult {
                patches += change.patch(preview)
                return editResult()
            }

            override suspend fun fetchPlan(scope: UIPlacementScope, source: UIPlacementPlanSource): UIPlacementPlan? {
                if (source.kind == UIPlacementPlanSourceKind.Preset && source.presetId == CompactFocusPresetId) {
                    onFetchPlan()
                    return plan
                }
                return null
            }
        }

    private fun render(editor: UIPlacementEditor) {
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                InterfaceLayoutSettingsPage(editor, "Assistant", null, emptyList(), {}, {})
            }
        }
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun oldHubWithoutPlanCapabilityHidesTheCompactFocusEntry() {
        val patches = mutableListOf<UIPlacementPatch>()
        render(editorFor(snapshot(planSupported = false, withPreset = true), patches))
        rule.onNodeWithText("Compact Focus").assertDoesNotExist()
        // Single-item editing stays visible when plan capability is absent.
        rule.onNodeWithText("Composer tools").assertExists()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun readOnlyHubHidesTheCompactFocusTriggerEvenWhenPlanAvailable() {
        val patches = mutableListOf<UIPlacementPatch>()
        render(editorFor(snapshot(planSupported = true), patches, access = UIPlacementAccess.ReadOnly))
        rule.onNodeWithText("Compact Focus").assertDoesNotExist()
        assertEquals(0, patches.size)
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun presetEntryOpensConfirmationAndAppliesBatchExclusiveServerPlan() {
        val patches = mutableListOf<UIPlacementPatch>()
        render(editorFor(snapshot(), patches, plan = presetPlan(includeGlobal = true, includeTimeline = true)))
        rule.waitForIdle()

        rule.onNodeWithText("Compact Focus").performClick()
        rule.onNodeWithText("Apply Compact Focus?").assertExists()
        rule.onNodeWithText("Apply").performClick()
        rule.waitForIdle()

        val patch = patches.single()
        assertNull(patch.presetId)
        assertEquals(UIPlacementRevision("rev-1"), patch.revision)
        val applyOp = patch.operations.single() as UIPlacementApplyPlan
        assertEquals(UIPlacementPlanSourceKind.Preset, applyOp.source.kind)
        assertEquals(CompactFocusPresetId, applyOp.source.presetId)
        assertEquals("preset-plan-1", applyOp.planDigest)
        assertEquals(
            listOf("opaque-limit", "opaque-files", "opaque-bg", "opaque-tl-mode"),
            applyOp.selected,
        )
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun presetProtectedUndoUsesDistinctPresetCopyAndStillUsesGroupedUndo() {
        val patches = mutableListOf<UIPlacementPatch>()
        val editor = editorFor(snapshot(withPresetUndo = true), patches)
        render(editor)
        rule.waitForIdle()

        rule.onNodeWithText("Undo Compact Focus").assertExists()
        rule.onNodeWithText("Undo Compact Focus").performClick()
        rule.waitForIdle()

        val patch = patches.single()
        assertNull(patch.presetId)
        assertEquals("undo_grouped_adoption", patch.operations.single().op)
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun confirmationDisclosesSameSizeAndroidScopeAndGlobalReachWhenGlobalOrTimelineChange() {
        val patches = mutableListOf<UIPlacementPatch>()
        render(editorFor(snapshot(), patches, plan = presetPlan(includeGlobal = false, includeTimeline = true)))
        rule.waitForIdle()

        rule.onNodeWithText("Compact Focus").performClick()
        rule.onNodeWithText("Apply Compact Focus?").assertExists()

        rule.onNodeWithText("every Android device using this layout size", substring = true).assertExists()
        rule.onNodeWithText("Background Activity is a global switch", substring = true).assertExists()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun confirmationKeepsSameSizeScopeButOmitsGlobalDisclosureWhenNoGlobalChange() {
        val patches = mutableListOf<UIPlacementPatch>()
        render(editorFor(snapshot(), patches, plan = presetPlan(includeGlobal = false, includeTimeline = false)))
        rule.waitForIdle()

        rule.onNodeWithText("Compact Focus").performClick()
        rule.onNodeWithText("Apply Compact Focus?").assertExists()

        rule.onNodeWithText("every Android device using this layout size", substring = true).assertExists()
        rule.onNodeWithText("Background Activity is a global switch", substring = true).assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun emptyServerPlanMarksCompactFocusAlreadyAppliedWithoutOpeningDialog() {
        val patches = mutableListOf<UIPlacementPatch>()
        render(editorFor(snapshot(), patches, plan = presetPlan(empty = true)))
        rule.waitForIdle()

        rule.onNodeWithText("Compact Focus is already applied").assertExists()
        rule.onNodeWithText("Compact Focus").performClick()
        rule.onNodeWithText("Apply Compact Focus?").assertDoesNotExist()
        assertEquals(0, patches.size)
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun dormantPresetChangesAreExcludedFromSubmissionAndGlobalDisclosure() {
        val patches = mutableListOf<UIPlacementPatch>()
        val planWithDormant = UIPlacementPlan(
            owner = owner,
            revision = UIPlacementRevision("rev-1"),
            scope = client,
            source = UIPlacementPlanSource(UIPlacementPlanSourceKind.Preset, CompactFocusPresetId),
            planDigest = "preset-plan-dormant",
            changes = listOf(
                UIPlacementPlanChange(
                    key = "opaque-limit",
                    regionId = headerRegion,
                    leaf = UIPlacementLeaf.Limit,
                    writeScope = client,
                    current = UIPlacementPlanValue(limit = 4),
                    target = UIPlacementPlanValue(limit = 2),
                    state = UIPlacementPlanChangeState.Update,
                ),
                UIPlacementPlanChange(
                    key = "opaque-dormant-global",
                    regionId = processRegion,
                    id = bgId,
                    leaf = UIPlacementLeaf.Visibility,
                    writeScope = global,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.Pinned),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.Dormant,
                ),
            ),
            timelineChanges = listOf(
                UIPlacementTimelinePlanChange(
                    key = "opaque-dormant-timeline",
                    classId = UIPlacementTimelineClassID.ModeChange,
                    writeScope = global,
                    current = UIPlacementTimelinePosition.Outside,
                    target = UIPlacementTimelinePosition.Inside,
                    state = UIPlacementPlanChangeState.Dormant,
                ),
            ),
        )
        render(editorFor(snapshot(), patches, plan = planWithDormant))
        rule.waitForIdle()

        rule.onNodeWithText("Compact Focus").performClick()
        rule.onNodeWithText("Apply Compact Focus?").assertExists()
        // Dormant global/timeline entries are excluded from submission, so global disclosure is omitted.
        rule.onNodeWithText("Background Activity is a global switch", substring = true).assertDoesNotExist()
        rule.onNodeWithText("Apply").performClick()
        rule.waitForIdle()

        val applyOp = patches.single().operations.single() as UIPlacementApplyPlan
        assertEquals(listOf("opaque-limit"), applyOp.selected)
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun dormantOnlyServerPlanMarksCompactFocusAlreadyAppliedWithoutOpeningDialog() {
        val patches = mutableListOf<UIPlacementPatch>()
        val dormantOnly = UIPlacementPlan(
            owner = owner,
            revision = UIPlacementRevision("rev-1"),
            scope = client,
            source = UIPlacementPlanSource(UIPlacementPlanSourceKind.Preset, CompactFocusPresetId),
            planDigest = "preset-plan-dormant-only",
            changes = listOf(
                UIPlacementPlanChange(
                    key = "opaque-dormant",
                    regionId = headerRegion,
                    id = filesId,
                    leaf = UIPlacementLeaf.Visibility,
                    writeScope = client,
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                    state = UIPlacementPlanChangeState.Dormant,
                ),
            ),
        )
        render(editorFor(snapshot(), patches, plan = dormantOnly))
        rule.waitForIdle()

        rule.onNodeWithText("Compact Focus is already applied").assertExists()
        rule.onNodeWithText("Compact Focus").performClick()
        rule.onNodeWithText("Apply Compact Focus?").assertDoesNotExist()
        assertEquals(0, patches.size)
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun tooLargeConflictAndUnknownOutcomesShowDistinctFeedbackAndReloadOnConflict() {
        val patches = mutableListOf<UIPlacementPatch>()
        var nextResult = UIPlacementEditResult.TooLarge
        var fetchCount = 0
        render(
            editorFor(
                snapshot = snapshot(),
                patches = patches,
                editResult = { nextResult },
                onFetchPlan = { fetchCount++ },
            ),
        )
        rule.waitForIdle()
        val initialFetches = fetchCount

        // Over-limit (413 too_large)
        rule.onNodeWithText("Compact Focus").performClick()
        rule.onNodeWithText("Apply").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Too many changes are selected. Clear some choices before applying.").assertExists()

        // Conflict (409) reloads server plan
        nextResult = UIPlacementEditResult.Conflict
        rule.onNodeWithText("Compact Focus").performClick()
        rule.onNodeWithText("Apply").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("The layout has changed. Review the current choice and try again.").assertExists()
        assertEquals(initialFetches + 1, fetchCount)

        // Unknown outcome (Failed)
        nextResult = UIPlacementEditResult.Failed
        rule.onNodeWithText("Compact Focus").performClick()
        rule.onNodeWithText("Apply").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Couldn't confirm the change. Review the current choice and try again.").assertExists()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun filtersUnrecognizedPresetChangesAndUnknownTimelineClassesBeforeApplyAndDisclosure() {
        val patches = mutableListOf<UIPlacementPatch>()
        // Condensed real android:compact compact_focus preset payload + unrecognized entry & unknown timeline class.
        val plan = UIPlacementPlan(
            owner = owner,
            revision = UIPlacementRevision("rev-1"),
            scope = client,
            source = UIPlacementPlanSource(UIPlacementPlanSourceKind.Preset, CompactFocusPresetId),
            planDigest = "preset-plan-mixed",
            changes = listOf(
                UIPlacementPlanChange(
                    key = "core/conversation.header::limit",
                    regionId = headerRegion,
                    leaf = UIPlacementLeaf.Limit,
                    writeScope = client,
                    target = UIPlacementPlanValue(limit = 2),
                    state = UIPlacementPlanChangeState.Update,
                ),
                UIPlacementPlanChange(
                    key = "core/conversation.header:core/conversation.new-chat:visibility",
                    regionId = headerRegion,
                    id = UIPlacementID("core/conversation.new-chat"),
                    leaf = UIPlacementLeaf.Visibility,
                    writeScope = client,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.Pinned),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                    state = UIPlacementPlanChangeState.New,
                ),
                UIPlacementPlanChange(
                    key = "core/navigation.sidebar-conversations::limit",
                    regionId = UIPlacementRegionID("core/navigation.sidebar-conversations"),
                    leaf = UIPlacementLeaf.Limit,
                    writeScope = client,
                    target = UIPlacementPlanValue(limit = 3),
                    state = UIPlacementPlanChangeState.Update,
                ),
                UIPlacementPlanChange(
                    key = "core/composer.actions:core/composer.camera:visibility",
                    regionId = UIPlacementRegionID("core/composer.actions"),
                    id = UIPlacementID("core/composer.camera"),
                    leaf = UIPlacementLeaf.Visibility,
                    writeScope = client,
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.New,
                ),
            ),
            timelineChanges = listOf(
                UIPlacementTimelinePlanChange(
                    key = "timeline:future_signal",
                    classId = UIPlacementTimelineClassID.Unknown("future_signal"),
                    writeScope = global,
                    current = UIPlacementTimelinePosition.Outside,
                    target = UIPlacementTimelinePosition.Inside,
                    state = UIPlacementPlanChangeState.New,
                ),
            ),
        )
        render(editorFor(snapshot(), patches, plan = plan))
        rule.waitForIdle()

        rule.onNodeWithText("Compact Focus").performClick()
        rule.onNodeWithText("Apply Compact Focus?").assertExists()
        // Unknown timeline class was filtered out, so global disclosure is omitted.
        rule.onNodeWithText("Background Activity is a global switch", substring = true).assertDoesNotExist()
        rule.onNodeWithText("Apply").performClick()
        rule.waitForIdle()

        val applyOp = patches.single().operations.single() as UIPlacementApplyPlan
        assertEquals(UIPlacementRevision("rev-1"), applyOp.revision)
        assertEquals("preset-plan-mixed", applyOp.planDigest)
        assertEquals(client, applyOp.scope)
        assertEquals(UIPlacementPlanSource(UIPlacementPlanSourceKind.Preset, CompactFocusPresetId), applyOp.source)
        assertEquals(
            listOf(
                "core/conversation.header::limit",
                "core/conversation.header:core/conversation.new-chat:visibility",
                "core/navigation.sidebar-conversations::limit",
            ),
            applyOp.selected,
        )
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
    @Test fun unrecognizedOnlyPresetPlanMarksCompactFocusAlreadyApplied() {
        val patches = mutableListOf<UIPlacementPatch>()
        val plan = UIPlacementPlan(
            owner = owner,
            revision = UIPlacementRevision("rev-1"),
            scope = client,
            source = UIPlacementPlanSource(UIPlacementPlanSourceKind.Preset, CompactFocusPresetId),
            planDigest = "preset-plan-unrecognized-only",
            changes = listOf(
                UIPlacementPlanChange(
                    key = "unknown-entry",
                    regionId = UIPlacementRegionID("core/composer.actions"),
                    id = UIPlacementID("core/composer.camera"),
                    leaf = UIPlacementLeaf.Visibility,
                    writeScope = client,
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.New,
                ),
            ),
            timelineChanges = listOf(
                UIPlacementTimelinePlanChange(
                    key = "unknown-timeline",
                    classId = UIPlacementTimelineClassID.Unknown("future_signal"),
                    writeScope = global,
                    current = UIPlacementTimelinePosition.Outside,
                    target = UIPlacementTimelinePosition.Inside,
                    state = UIPlacementPlanChangeState.New,
                ),
            ),
        )
        render(editorFor(snapshot(), patches, plan = plan))
        rule.waitForIdle()

        rule.onNodeWithText("Compact Focus is already applied").assertExists()
        rule.onNodeWithText("Compact Focus").performClick()
        rule.onNodeWithText("Apply Compact Focus?").assertDoesNotExist()
        assertEquals(0, patches.size)
    }
}
