package persona.feature.settings

import android.app.Application
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.state.ToggleableState
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assert
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEdit
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEditor
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementApplyPlan
import persona.core.contracts.generated.UIPlacementEntryVariantID
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementIndent
import persona.core.contracts.generated.UIPlacementIndentAnchor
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
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSlotID
import persona.core.contracts.generated.UIPlacementTimelineClassID
import persona.core.contracts.generated.UIPlacementTimelinePlanChange
import persona.core.contracts.generated.UIPlacementTimelinePosition
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
class OverallRecommendationSettingsTest {
    @get:Rule val rule = createComposeRule()

    private val owner = UIPlacementOwnerRef(
        UIPlacementOwnerKind.HubPublic, "hub", UIPlacementManagerID("layout-owner"),
    )
    private val global = UIPlacementScope("global")
    private val client = UIPlacementScope("android:compact")
    private val region = UIPlacementRegionID("core/conversation.header")
    private val overridden = UIPlacementID("core/conversation.files")
    private val safe = UIPlacementID("core/conversation.new-chat")

    private fun snapshot(
        digest: String = "digest-1",
        revision: String = "rev-1",
        planSupported: Boolean = true,
    ): UIPlacementSnapshot = UIPlacementSnapshot(
        layout = UIPlacementLayout(owner = owner, revision = UIPlacementRevision(revision)),
        recommendation = UIPlacementRecommendation(digest = digest),
        planSupported = planSupported,
    )

    private fun defaultPlan(revision: String = "rev-1", digest: String = "plan-1"): UIPlacementPlan = UIPlacementPlan(
        owner = owner,
        revision = UIPlacementRevision(revision),
        scope = client,
        source = UIPlacementPlanSource(UIPlacementPlanSourceKind.Recommendation),
        planDigest = digest,
        changes = listOf(
            UIPlacementPlanChange(
                key = "opaque-safe-key",
                regionId = region,
                id = safe,
                leaf = UIPlacementLeaf.Visibility,
                writeScope = client,
                current = UIPlacementPlanValue(visibility = UIPlacementVisibility.Pinned),
                target = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                state = UIPlacementPlanChangeState.Update,
            ),
            UIPlacementPlanChange(
                key = "opaque-override-key",
                regionId = region,
                id = overridden,
                leaf = UIPlacementLeaf.Visibility,
                writeScope = client,
                current = UIPlacementPlanValue(visibility = UIPlacementVisibility.Pinned),
                target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                state = UIPlacementPlanChangeState.Overrides,
            ),
        ),
        timelineChanges = listOf(
            UIPlacementTimelinePlanChange(
                key = "opaque-timeline-dormant",
                classId = UIPlacementTimelineClassID.ModeChange,
                writeScope = global,
                current = UIPlacementTimelinePosition.Outside,
                target = UIPlacementTimelinePosition.Inside,
                state = UIPlacementPlanChangeState.Dormant,
            ),
        ),
    )

    private class FakeEditor(
        snapshot: UIPlacementSnapshot,
        private val planProvider: (UIPlacementScope, UIPlacementPlanSource) -> UIPlacementPlan?,
        access: UIPlacementAccess = UIPlacementAccess.Ready,
        var nextEditResult: UIPlacementEditResult = UIPlacementEditResult.Saved,
    ) : UIPlacementEditor {
        override val state = MutableStateFlow(UIPlacementEditorState(snapshot, access))
        val patches = mutableListOf<UIPlacementPatch>()
        val planRequests = mutableListOf<Pair<UIPlacementScope, UIPlacementPlanSource>>()

        override fun refresh() = Unit

        override suspend fun edit(preview: UIPlacementSnapshot, change: UIPlacementEdit): UIPlacementEditResult {
            patches += change.patch(preview)
            return nextEditResult
        }

        override suspend fun fetchPlan(scope: UIPlacementScope, source: UIPlacementPlanSource): UIPlacementPlan? {
            planRequests += scope to source
            return planProvider(scope, source)
        }

        fun emit(snapshot: UIPlacementSnapshot) {
            state.value = UIPlacementEditorState(snapshot, UIPlacementAccess.Ready)
        }
    }

    @Before fun clearDismissals() {
        ApplicationProvider.getApplicationContext<Application>()
            .getSharedPreferences("layout-recommendation-updates", 0)
            .edit().clear().commit()
    }

    private fun render(editor: UIPlacementEditor) {
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                InterfaceLayoutSettingsPage(editor, "Assistant", null, emptyList(), {}, {})
            }
        }
    }

    private fun assertCheckbox(tag: String, state: ToggleableState) {
        rule.onNodeWithTag(tag, useUnmergedTree = true).assert(
            SemanticsMatcher.expectValue(SemanticsProperties.ToggleableState, state),
        )
    }

    @Test fun oldHubWithoutPlanCapabilityHidesRowAndKeepsSingleItemSettings() {
        val legacy = FakeEditor(
            snapshot = snapshot(planSupported = false),
            planProvider = { _, _ -> defaultPlan() },
        )
        render(legacy)
        rule.onNodeWithText("Recommended layout updates").assertDoesNotExist()
        // Single-item editing sections stay visible on old Hubs.
        rule.onNodeWithText("Composer tools").assertExists()
        assertEquals(0, legacy.planRequests.size)
    }

    @Test fun readOnlyHubHidesTheRowAndNeverWrites() {
        val readOnly = FakeEditor(
            snapshot = snapshot(),
            planProvider = { _, _ -> defaultPlan() },
            access = UIPlacementAccess.ReadOnly,
        )
        render(readOnly)
        rule.onNodeWithText("Recommended layout updates").assertDoesNotExist()
        assertEquals(0, readOnly.patches.size)
    }

    @Test fun previewPreselectsNewAndUpdateAndSubmitsBatchExclusiveApplyPlan() {
        val plan = defaultPlan()
        val editor = FakeEditor(
            snapshot = snapshot(),
            planProvider = { _, source ->
                if (source.kind == UIPlacementPlanSourceKind.Recommendation) plan else null
            },
        )
        render(editor)
        rule.waitForIdle()

        rule.onNodeWithText("Recommended layout updates").performClick()
        rule.onNodeWithText("Review layout updates").assertExists()
        rule.onNodeWithText("Replaces your custom setting", substring = true).assertExists()
        rule.onNodeWithText("Activates a saved choice that was not active yet", substring = true).assertExists()
        assertCheckbox("overall-change-opaque-safe-key", ToggleableState.On)
        assertCheckbox("overall-change-opaque-override-key", ToggleableState.Off)
        assertCheckbox("overall-change-opaque-timeline-dormant", ToggleableState.Off)

        rule.onNodeWithText("Apply selected").performClick()
        rule.waitForIdle()

        val patch = editor.patches.single()
        assertNull(patch.presetId)
        val applyOp = patch.operations.single() as UIPlacementApplyPlan
        assertEquals("plan-1", applyOp.planDigest)
        assertEquals(listOf("opaque-safe-key"), applyOp.selected)
    }

    @Test fun optingIntoOverrideAndTimelineChangesForwardsAllOpaqueKeys() {
        val plan = defaultPlan()
        val editor = FakeEditor(
            snapshot = snapshot(),
            planProvider = { _, source ->
                if (source.kind == UIPlacementPlanSourceKind.Recommendation) plan else null
            },
        )
        render(editor)
        rule.waitForIdle()

        rule.onNodeWithText("Recommended layout updates").performClick()
        rule.onNodeWithTag("overall-change-row-opaque-override-key").performClick()
        rule.onNodeWithTag("overall-change-row-opaque-timeline-dormant").performClick()
        rule.onNodeWithText("Apply selected").performClick()
        rule.waitForIdle()

        val patch = editor.patches.single()
        val applyOp = patch.operations.single() as UIPlacementApplyPlan
        assertEquals(
            listOf("opaque-safe-key", "opaque-override-key", "opaque-timeline-dormant"),
            applyOp.selected,
        )
    }

    @Test fun previewShowsNativeActionNamesLocalizedPresentationValuesAndTimelineChanges() {
        val messageRegion = UIPlacementRegionID("core/message.footer")
        val composerRegion = UIPlacementRegionID("core/composer.actions")
        val copy = UIPlacementID("core/message.copy")
        val attachments = UIPlacementID("core/composer.open-attachments")
        val model = UIPlacementID("core/composer.model")
        val plan = UIPlacementPlan(
            owner = owner,
            revision = UIPlacementRevision("rev-1"),
            scope = client,
            source = UIPlacementPlanSource(UIPlacementPlanSourceKind.Recommendation),
            planDigest = "plan-localized",
            changes = listOf(
                UIPlacementPlanChange(
                    key = "k-new-chat",
                    regionId = region,
                    id = safe,
                    leaf = UIPlacementLeaf.Visibility,
                    writeScope = client,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.Pinned),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                    state = UIPlacementPlanChangeState.Update,
                ),
                UIPlacementPlanChange(
                    key = "k-indent",
                    regionId = region,
                    leaf = UIPlacementLeaf.Indent,
                    writeScope = client,
                    current = UIPlacementPlanValue(indent = UIPlacementIndent(1, 1, UIPlacementIndentAnchor.Disclosure)),
                    target = UIPlacementPlanValue(indent = UIPlacementIndent(2, 4, UIPlacementIndentAnchor.Dot)),
                    state = UIPlacementPlanChangeState.Update,
                ),
                UIPlacementPlanChange(
                    key = "k-copy",
                    regionId = messageRegion,
                    id = copy,
                    leaf = UIPlacementLeaf.Visibility,
                    writeScope = client,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.Pinned),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.Update,
                ),
                UIPlacementPlanChange(
                    key = "k-attach",
                    regionId = composerRegion,
                    id = attachments,
                    leaf = UIPlacementLeaf.Visibility,
                    writeScope = client,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.Pinned),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.Update,
                ),
                UIPlacementPlanChange(
                    key = "k-slot",
                    regionId = composerRegion,
                    id = model,
                    leaf = UIPlacementLeaf.Slot,
                    writeScope = client,
                    current = UIPlacementPlanValue(slot = UIPlacementSlotID("in-composer")),
                    target = UIPlacementPlanValue(slot = UIPlacementSlotID("bottom-bar")),
                    state = UIPlacementPlanChangeState.Update,
                ),
                UIPlacementPlanChange(
                    key = "k-entry-variant",
                    regionId = composerRegion,
                    id = model,
                    leaf = UIPlacementLeaf.EntryVariant,
                    writeScope = client,
                    current = UIPlacementPlanValue(entryVariant = UIPlacementEntryVariantID("full")),
                    target = UIPlacementPlanValue(entryVariant = UIPlacementEntryVariantID("compact")),
                    state = UIPlacementPlanChangeState.Update,
                ),
            ),
            timelineChanges = listOf(
                UIPlacementTimelinePlanChange(
                    key = "k-timeline-patrol",
                    classId = UIPlacementTimelineClassID.PatrolFollowup,
                    writeScope = global,
                    current = UIPlacementTimelinePosition.Outside,
                    target = UIPlacementTimelinePosition.Inside,
                    state = UIPlacementPlanChangeState.New,
                ),
            ),
        )
        render(
            FakeEditor(
                snapshot = snapshot(),
                planProvider = { _, source ->
                    if (source.kind == UIPlacementPlanSourceKind.Recommendation) plan else null
                },
            ),
        )
        rule.waitForIdle()

        rule.onNodeWithText("Recommended layout updates").performClick()
        rule.onNodeWithText("New chat · Visibility").assertExists()
        rule.onNodeWithText("Copy · Visibility").assertExists()
        rule.onNodeWithText("Add attachments and quick messages · Visibility").assertExists()
        rule.onNodeWithText("Model · Placement").assertExists()
        rule.onNodeWithText("Model · Action style").assertExists()
        rule.onNodeWithText("Composer row → Bottom bar").assertExists()
        rule.onNodeWithText("Full name → Compact").assertExists()
        rule.onNodeWithText("Headings 2, messages 4 · Status dot", substring = true).assertExists()
        rule.onNodeWithText("Patrol follow-ups").assertExists()
        rule.onNodeWithText("On timeline → Background group").assertExists()

        rule.onNodeWithText("in-composer", substring = true).assertDoesNotExist()
        rule.onNodeWithText("bottom-bar", substring = true).assertDoesNotExist()
    }

    @Test fun ignoringSuppressesOnlyTheCurrentDigestAndNewRecommendationsResurface() {
        val editor = FakeEditor(
            snapshot = snapshot(digest = "digest-1", revision = "rev-1"),
            planProvider = { _, source ->
                if (source.kind == UIPlacementPlanSourceKind.Recommendation) {
                    defaultPlan(revision = "rev-1", digest = "plan-1")
                } else null
            },
        )
        render(editor)
        rule.waitForIdle()

        rule.onNodeWithContentDescription("Ignore this recommendation version").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Recommended layout updates").assertDoesNotExist()

        editor.emit(snapshot(digest = "digest-2", revision = "rev-1"))
        rule.waitForIdle()
        rule.onNodeWithText("Recommended layout updates").assertExists()
    }

    @Test fun tooLargeConflictAndUnknownOutcomesShowDistinctFeedbackAndReloadOnConflict() {
        val plan = defaultPlan()
        val editor = FakeEditor(
            snapshot = snapshot(),
            planProvider = { _, source ->
                if (source.kind == UIPlacementPlanSourceKind.Recommendation) plan else null
            },
        )
        render(editor)
        rule.waitForIdle()
        val initialFetches = editor.planRequests.size

        // Over-limit (413 too_large)
        editor.nextEditResult = UIPlacementEditResult.TooLarge
        rule.onNodeWithText("Recommended layout updates").performClick()
        rule.onNodeWithText("Apply selected").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Too many changes are selected. Clear some choices before applying.").assertExists()

        // Conflict (409 revision_conflict / plan_conflict) reloads plan
        editor.nextEditResult = UIPlacementEditResult.Conflict
        rule.onNodeWithText("Recommended layout updates").performClick()
        rule.onNodeWithText("Apply selected").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("The layout has changed. Review the current choice and try again.").assertExists()
        assertEquals(initialFetches + 1, editor.planRequests.size)

        // Unknown outcome (Failed)
        editor.nextEditResult = UIPlacementEditResult.Failed
        rule.onNodeWithText("Recommended layout updates").performClick()
        rule.onNodeWithText("Apply selected").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Couldn't confirm the change. Review the current choice and try again.").assertExists()
    }

    @Config(sdk = [35], qualifiers = "zh-rCN-w360dp-h960dp-xhdpi")
    @Test fun filtersUnrecognizedEntriesRegionsOrdersAndTimelineClassesWhileKeepingRealAndroidActionsLocalized() {
        val headerRegion = UIPlacementRegionID("core/conversation.header")
        val sidebarRegion = UIPlacementRegionID("core/navigation.sidebar-conversations")
        val filePreviewRegion = UIPlacementRegionID("core/files.preview-toolbar")
        val agentRowRegion = UIPlacementRegionID("core/agents.row-menu")
        val fileBrowserRegion = UIPlacementRegionID("core/files.browser-toolbar")
        val linkPreviewRegion = UIPlacementRegionID("core/web-and-document-preview.toolbar")
        val composerRegion = UIPlacementRegionID("core/composer.actions")
        val messageRegion = UIPlacementRegionID("core/message.footer")
        val unrecognizedRegion = UIPlacementRegionID("core/conversation.chrome")

        // Condensed real android:compact empty-layout recommendation payload + unrecognized items.
        val realAndroidKeys = listOf(
            "core/conversation.header::limit",
            "core/navigation.sidebar-conversations::limit",
            "core/files.preview-toolbar:core/files.preview-share:binding",
            "core/agents.row-menu:core/agents.row-share:binding",
            "core/agents.row-menu:core/agents.row-fork:binding",
            "core/files.browser-toolbar:core/files.open-terminal-here:binding",
            "core/files.browser-toolbar:core/files.download-folder-zip:binding",
            "core/files.browser-toolbar:core/files.compress:binding",
            "core/files.browser-toolbar:core/files.browser-share:binding",
            "core/web-and-document-preview.toolbar:core/web-and-document-preview.open-app:binding",
            "core/web-and-document-preview.toolbar:core/web-and-document-preview.share:binding",
        )
        val plan = UIPlacementPlan(
            owner = owner,
            revision = UIPlacementRevision("rev-1"),
            scope = client,
            source = UIPlacementPlanSource(UIPlacementPlanSourceKind.Recommendation),
            planDigest = "plan-real-android-mixed",
            changes = listOf(
                UIPlacementPlanChange(
                    key = realAndroidKeys[0],
                    regionId = headerRegion,
                    leaf = UIPlacementLeaf.Limit,
                    writeScope = client,
                    target = UIPlacementPlanValue(limit = 4),
                    state = UIPlacementPlanChangeState.Update,
                ),
                UIPlacementPlanChange(
                    key = realAndroidKeys[1],
                    regionId = sidebarRegion,
                    leaf = UIPlacementLeaf.Limit,
                    writeScope = client,
                    target = UIPlacementPlanValue(limit = 5),
                    state = UIPlacementPlanChangeState.Update,
                ),
                UIPlacementPlanChange(
                    key = realAndroidKeys[2],
                    regionId = filePreviewRegion,
                    id = UIPlacementID("core/files.preview-share"),
                    leaf = UIPlacementLeaf.Binding,
                    writeScope = global,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.New,
                ),
                UIPlacementPlanChange(
                    key = realAndroidKeys[3],
                    regionId = agentRowRegion,
                    id = UIPlacementID("core/agents.row-share"),
                    leaf = UIPlacementLeaf.Binding,
                    writeScope = global,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.New,
                ),
                UIPlacementPlanChange(
                    key = realAndroidKeys[4],
                    regionId = agentRowRegion,
                    id = UIPlacementID("core/agents.row-fork"),
                    leaf = UIPlacementLeaf.Binding,
                    writeScope = global,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.New,
                ),
                UIPlacementPlanChange(
                    key = realAndroidKeys[5],
                    regionId = fileBrowserRegion,
                    id = UIPlacementID("core/files.open-terminal-here"),
                    leaf = UIPlacementLeaf.Binding,
                    writeScope = global,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.New,
                ),
                UIPlacementPlanChange(
                    key = realAndroidKeys[6],
                    regionId = fileBrowserRegion,
                    id = UIPlacementID("core/files.download-folder-zip"),
                    leaf = UIPlacementLeaf.Binding,
                    writeScope = global,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.New,
                ),
                UIPlacementPlanChange(
                    key = realAndroidKeys[7],
                    regionId = fileBrowserRegion,
                    id = UIPlacementID("core/files.compress"),
                    leaf = UIPlacementLeaf.Binding,
                    writeScope = global,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.New,
                ),
                UIPlacementPlanChange(
                    key = realAndroidKeys[8],
                    regionId = fileBrowserRegion,
                    id = UIPlacementID("core/files.browser-share"),
                    leaf = UIPlacementLeaf.Binding,
                    writeScope = global,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.New,
                ),
                UIPlacementPlanChange(
                    key = realAndroidKeys[9],
                    regionId = linkPreviewRegion,
                    id = UIPlacementID("core/web-and-document-preview.open-app"),
                    leaf = UIPlacementLeaf.Binding,
                    writeScope = global,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.New,
                ),
                UIPlacementPlanChange(
                    key = realAndroidKeys[10],
                    regionId = linkPreviewRegion,
                    id = UIPlacementID("core/web-and-document-preview.share"),
                    leaf = UIPlacementLeaf.Binding,
                    writeScope = global,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.New,
                ),
                // Order change mixing recognized and unrecognized controls: keeps recognized order only.
                UIPlacementPlanChange(
                    key = "core/composer.actions::order",
                    regionId = composerRegion,
                    leaf = UIPlacementLeaf.Order,
                    writeScope = client,
                    current = UIPlacementPlanValue(
                        order = listOf(
                            UIPlacementID("core/composer.model"),
                            UIPlacementID("core/composer.camera"),
                            UIPlacementID("core/composer.expand"),
                        ),
                    ),
                    target = UIPlacementPlanValue(
                        order = listOf(
                            UIPlacementID("core/composer.expand"),
                            UIPlacementID("core/composer.camera"),
                            UIPlacementID("core/composer.model"),
                        ),
                    ),
                    state = UIPlacementPlanChangeState.New,
                ),
                // Order change where only an unrecognized entry moves: no visible change on Android -> filtered out.
                UIPlacementPlanChange(
                    key = "core/message.footer::order-noop",
                    regionId = messageRegion,
                    leaf = UIPlacementLeaf.Order,
                    writeScope = client,
                    current = UIPlacementPlanValue(
                        order = listOf(
                            UIPlacementID("core/message.copy"),
                            UIPlacementID("core/message.future-only"),
                            UIPlacementID("core/message.quote"),
                        ),
                    ),
                    target = UIPlacementPlanValue(
                        order = listOf(
                            UIPlacementID("core/message.copy"),
                            UIPlacementID("core/message.quote"),
                            UIPlacementID("core/message.future-only"),
                        ),
                    ),
                    state = UIPlacementPlanChangeState.New,
                ),
                // Unrecognized entry in a known region -> filtered out.
                UIPlacementPlanChange(
                    key = "core/composer.actions:core/composer.camera:binding",
                    regionId = composerRegion,
                    id = UIPlacementID("core/composer.camera"),
                    leaf = UIPlacementLeaf.Binding,
                    writeScope = client,
                    current = UIPlacementPlanValue(visibility = UIPlacementVisibility.More),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.New,
                ),
                // Unrecognized region -> filtered out.
                UIPlacementPlanChange(
                    key = "core/conversation.chrome::limit",
                    regionId = unrecognizedRegion,
                    leaf = UIPlacementLeaf.Limit,
                    writeScope = client,
                    target = UIPlacementPlanValue(limit = 3),
                    state = UIPlacementPlanChangeState.Update,
                ),
            ),
            timelineChanges = listOf(
                UIPlacementTimelinePlanChange(
                    key = "timeline:patrol_followup",
                    classId = UIPlacementTimelineClassID.PatrolFollowup,
                    writeScope = global,
                    current = UIPlacementTimelinePosition.Outside,
                    target = UIPlacementTimelinePosition.Inside,
                    state = UIPlacementPlanChangeState.New,
                ),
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
        val editor = FakeEditor(
            snapshot = snapshot(),
            planProvider = { _, source ->
                if (source.kind == UIPlacementPlanSourceKind.Recommendation) plan else null
            },
        )
        render(editor)
        rule.waitForIdle()

        // Only 13 recognized changes are counted (11 real Android + 1 recognized order + 1 known timeline).
        rule.onNodeWithText("查看此布局尺寸的可用更改（13 项）。").assertExists()

        rule.onNodeWithText("推荐布局更新").performClick()
        rule.onNodeWithText("查看布局更新").assertExists()

        // All 9 real Android secondary actions display localized Chinese labels, never English identifier fallbacks.
        rule.onNodeWithTag("overall-change-row-${realAndroidKeys[3]}").performScrollTo()
        rule.onNodeWithText("分享对话 · 添加到布局").assertExists()
        rule.onNodeWithText("分支到新聊天 · 添加到布局").assertExists()
        rule.onNodeWithTag("overall-change-row-${realAndroidKeys[5]}").performScrollTo()
        rule.onNodeWithText("在此打开终端 · 添加到布局").assertExists()
        rule.onNodeWithText("打包下载此文件夹 · 添加到布局").assertExists()
        rule.onNodeWithText("压缩为 ZIP · 添加到布局").assertExists()
        rule.onNodeWithTag("overall-change-row-${realAndroidKeys[9]}").performScrollTo()
        rule.onNodeWithText("在飞书中打开 · 添加到布局").assertExists()
        assertEquals(3, rule.onAllNodesWithText("分享 · 添加到布局").fetchSemanticsNodes().size)

        // Order change skips unrecognized control (core/composer.camera).
        rule.onNodeWithTag("overall-change-row-core/composer.actions::order").performScrollTo()
        rule.onNodeWithText("模型 · 展开输入框 → 展开输入框 · 模型").assertExists()

        // Known timeline class is kept; unknown timeline class and unrecognized items are absent.
        rule.onNodeWithTag("overall-change-row-timeline:patrol_followup").performScrollTo()
        rule.onNodeWithText("例行巡检跟进").assertExists()
        rule.onNodeWithText("Camera", substring = true).assertDoesNotExist()
        rule.onNodeWithText("Future Signal", substring = true).assertDoesNotExist()
        rule.onNodeWithText("Future Only", substring = true).assertDoesNotExist()
        rule.onNodeWithText("Browser Share", substring = true).assertDoesNotExist()
        rule.onNodeWithText("conversation.chrome", substring = true).assertDoesNotExist()

        rule.onNodeWithText("应用所选更改").performClick()
        rule.waitForIdle()

        val patch = editor.patches.single()
        val applyOp = patch.operations.single() as UIPlacementApplyPlan
        assertEquals(UIPlacementRevision("rev-1"), applyOp.revision)
        assertEquals("plan-real-android-mixed", applyOp.planDigest)
        assertEquals(client, applyOp.scope)
        assertEquals(UIPlacementPlanSource(UIPlacementPlanSourceKind.Recommendation), applyOp.source)
        assertEquals(
            realAndroidKeys + listOf("core/composer.actions::order", "timeline:patrol_followup"),
            applyOp.selected,
        )
    }

    @Test fun hidesRecommendationRowWhenOnlyUnrecognizedChangesRemain() {
        val plan = UIPlacementPlan(
            owner = owner,
            revision = UIPlacementRevision("rev-1"),
            scope = client,
            source = UIPlacementPlanSource(UIPlacementPlanSourceKind.Recommendation),
            planDigest = "plan-unrecognized-only",
            changes = listOf(
                UIPlacementPlanChange(
                    key = "unknown-entry",
                    regionId = UIPlacementRegionID("core/composer.actions"),
                    id = UIPlacementID("core/composer.camera"),
                    leaf = UIPlacementLeaf.Binding,
                    writeScope = client,
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Hidden),
                    state = UIPlacementPlanChangeState.New,
                ),
                UIPlacementPlanChange(
                    key = "unknown-region",
                    regionId = UIPlacementRegionID("core/conversation.chrome"),
                    leaf = UIPlacementLeaf.Limit,
                    writeScope = client,
                    target = UIPlacementPlanValue(limit = 3),
                    state = UIPlacementPlanChangeState.Update,
                ),
                UIPlacementPlanChange(
                    key = "unknown-order",
                    regionId = UIPlacementRegionID("core/composer.actions"),
                    leaf = UIPlacementLeaf.Order,
                    writeScope = client,
                    target = UIPlacementPlanValue(order = listOf(UIPlacementID("core/composer.camera"))),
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
        render(
            FakeEditor(
                snapshot = snapshot(),
                planProvider = { _, source ->
                    if (source.kind == UIPlacementPlanSourceKind.Recommendation) plan else null
                },
            ),
        )
        rule.waitForIdle()

        rule.onNodeWithText("Recommended layout updates").assertDoesNotExist()
    }

    @Test fun filterRecognizedPlacementPlanPreservesIdentityAndFiltersUnrecognizedItems() {
        val raw = UIPlacementPlan(
            owner = owner,
            revision = UIPlacementRevision("rev-42"),
            scope = UIPlacementScope("android:regular"),
            source = UIPlacementPlanSource(UIPlacementPlanSourceKind.Recommendation),
            planDigest = "digest-keep-verbatim",
            changes = listOf(
                UIPlacementPlanChange(
                    key = "saved-prompt-keep",
                    regionId = UIPlacementRegionID("core/composer.saved-prompts"),
                    id = UIPlacementID("saved-prompt/fill_draft/daily"),
                    leaf = UIPlacementLeaf.Visibility,
                    writeScope = UIPlacementScope("android:regular"),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Pinned),
                    state = UIPlacementPlanChangeState.New,
                ),
                UIPlacementPlanChange(
                    key = "saved-prompt-empty-drop",
                    regionId = UIPlacementRegionID("core/composer.saved-prompts"),
                    id = UIPlacementID("saved-prompt/fill_draft/"),
                    leaf = UIPlacementLeaf.Visibility,
                    writeScope = UIPlacementScope("android:regular"),
                    target = UIPlacementPlanValue(visibility = UIPlacementVisibility.Pinned),
                    state = UIPlacementPlanChangeState.New,
                ),
                UIPlacementPlanChange(
                    key = "order-strip-unknown",
                    regionId = UIPlacementRegionID("core/composer.actions"),
                    leaf = UIPlacementLeaf.Order,
                    writeScope = UIPlacementScope("android:regular"),
                    current = null,
                    target = UIPlacementPlanValue(
                        order = listOf(
                            UIPlacementID("core/composer.camera"),
                            UIPlacementID("core/composer.model"),
                            UIPlacementID("core/composer.expand"),
                        ),
                    ),
                    state = UIPlacementPlanChangeState.New,
                ),
            ),
            timelineChanges = listOf(
                UIPlacementTimelinePlanChange(
                    key = "tl-keep",
                    classId = UIPlacementTimelineClassID.ModeChange,
                    writeScope = global,
                    target = UIPlacementTimelinePosition.Inside,
                    state = UIPlacementPlanChangeState.New,
                ),
                UIPlacementTimelinePlanChange(
                    key = "tl-drop",
                    classId = UIPlacementTimelineClassID.Unknown("future_only"),
                    writeScope = global,
                    target = UIPlacementTimelinePosition.Inside,
                    state = UIPlacementPlanChangeState.New,
                ),
            ),
        )

        val filtered = filterRecognizedPlacementPlan(raw)
        assertEquals(raw.owner, filtered.owner)
        assertEquals(raw.revision, filtered.revision)
        assertEquals(raw.scope, filtered.scope)
        assertEquals(raw.source, filtered.source)
        assertEquals(raw.planDigest, filtered.planDigest)
        assertEquals(listOf("saved-prompt-keep", "order-strip-unknown"), filtered.changes.map { it.key })
        assertEquals(
            listOf(UIPlacementID("core/composer.model"), UIPlacementID("core/composer.expand")),
            filtered.changes[1].target.order,
        )
        assertEquals(listOf("tl-keep"), filtered.timelineChanges?.map { it.key })
    }
}
