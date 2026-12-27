package persona.feature.settings

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertIsOff
import androidx.compose.ui.test.assertIsOn
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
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
import persona.core.contracts.generated.UIPlacementClearTimelineOverride
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementManagerID
import persona.core.contracts.generated.UIPlacementOwnerKind
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSetTimelinePosition
import persona.core.contracts.generated.UIPlacementSetTimelineScene
import persona.core.contracts.generated.UIPlacementTakeOverTimeline
import persona.core.contracts.generated.UIPlacementTimelineBucket
import persona.core.contracts.generated.UIPlacementTimelineCatalogEntry
import persona.core.contracts.generated.UIPlacementTimelineClassID
import persona.core.contracts.generated.UIPlacementTimelineDisclosure
import persona.core.contracts.generated.UIPlacementTimelineEntry
import persona.core.contracts.generated.UIPlacementTimelineGrouping
import persona.core.contracts.generated.UIPlacementTimelineLeaf
import persona.core.contracts.generated.UIPlacementTimelinePosition
import persona.core.contracts.generated.UIPlacementTimelineRecommendation
import persona.core.contracts.generated.UIPlacementTimelineSection
import persona.core.contracts.generated.UIPlacementTimelineStyle
import persona.core.designsystem.LocalWindowLayout
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.WindowLayout

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
class TimelinePlacementSettingsTest {
    @get:Rule val rule = createComposeRule()

    private val owner = UIPlacementOwnerRef(
        UIPlacementOwnerKind.HubPublic, "hub", UIPlacementManagerID("layout-owner"),
    )
    private val global = UIPlacementScope("global")
    private val compact = UIPlacementScope("compact")
    private val phone = UIPlacementScope("android:compact")

    private fun timelineSnapshot(
        timelineV2: Boolean = true,
        adopted: Boolean = false,
        overrides: List<UIPlacementTimelineBucket> = emptyList(),
        effective: List<UIPlacementTimelineBucket>? = null,
    ): UIPlacementSnapshot = UIPlacementSnapshot(
        layout = UIPlacementLayout(
            owner = owner,
            revision = UIPlacementRevision("rev-1"),
            timeline = UIPlacementTimelineSection(
                adopted = adopted,
                overrides = overrides,
            ),
        ),
        recommendation = UIPlacementRecommendation(
            digest = "timeline-digest-1",
            timeline = UIPlacementTimelineRecommendation(
                catalog = listOf(
                    UIPlacementTimelineCatalogEntry(
                        classId = UIPlacementTimelineClassID.Supervision,
                        hosts = listOf("android", "web"),
                        defaultPosition = UIPlacementTimelinePosition.Inside,
                    ),
                    UIPlacementTimelineCatalogEntry(
                        classId = UIPlacementTimelineClassID.ModeChange,
                        hosts = listOf("android"),
                        defaultPosition = UIPlacementTimelinePosition.Outside,
                    ),
                    UIPlacementTimelineCatalogEntry(
                        classId = UIPlacementTimelineClassID.TodayBriefing,
                        hosts = listOf("web"),
                        defaultPosition = UIPlacementTimelinePosition.Outside,
                    ),
                ),
                // Even when the server advertises scene options for other platforms, Android does not render them yet
                // and must not expose ineffective controls.
                disclosures = listOf(UIPlacementTimelineDisclosure.Collapsed, UIPlacementTimelineDisclosure.Expanded),
                groupings = listOf(UIPlacementTimelineGrouping.Adjacent, UIPlacementTimelineGrouping.Single),
                styles = listOf(UIPlacementTimelineStyle.Compact, UIPlacementTimelineStyle.Card),
            ),
        ),
        effectiveTimeline = effective ?: listOf(
            UIPlacementTimelineBucket(
                scope = phone,
                entries = listOf(
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.Supervision, UIPlacementTimelinePosition.Inside),
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.ModeChange, UIPlacementTimelinePosition.Outside),
                ),
                initialDisclosure = UIPlacementTimelineDisclosure.Collapsed,
                grouping = UIPlacementTimelineGrouping.Single,
                style = UIPlacementTimelineStyle.Card,
            ),
        ),
        timelineV2 = timelineV2,
    )

    private class FakeEditor(
        snapshot: UIPlacementSnapshot,
        access: UIPlacementAccess = UIPlacementAccess.Ready,
        var onEdit: suspend (UIPlacementSnapshot, UIPlacementPatch) -> UIPlacementEditResult = { _, _ -> UIPlacementEditResult.Saved },
    ) : UIPlacementEditor {
        override val state = MutableStateFlow(UIPlacementEditorState(snapshot, access))
        val patches = mutableListOf<UIPlacementPatch>()

        override fun refresh() = Unit

        override suspend fun edit(preview: UIPlacementSnapshot, change: UIPlacementEdit): UIPlacementEditResult {
            val patch = change.patch(preview)
            patches += patch
            return onEdit(preview, patch)
        }
    }

    private fun render(editor: UIPlacementEditor) {
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                InterfaceLayoutSettingsPage(editor, "Assistant", null, emptyList(), {}, {})
            }
        }
    }

    private fun choice(label: String) = rule.onNode(hasText(label) and hasAnyAncestor(isDialog()))

    @Test fun oldHubWithoutTimelineV2HidesTimelineSection() {
        val editor = FakeEditor(timelineSnapshot(timelineV2 = false))
        render(editor)
        rule.onNodeWithText("Timeline").assertDoesNotExist()
        assertTrue(editor.patches.isEmpty())
    }

    @Test fun editorOmitsUnsupportedSceneControlsAndShowsOnlyPerCategoryPositions() {
        val editor = FakeEditor(timelineSnapshot(adopted = true))
        render(editor)

        rule.onNodeWithText("Timeline").performClick()
        rule.onNodeWithText("Supervision updates").assertExists()
        rule.onNodeWithText("Mode changes").assertExists()
        // Web-only class and unsupported Android scene options must not appear.
        rule.onNodeWithText("Today's briefing").assertDoesNotExist()
        rule.onNodeWithText("Default state").assertDoesNotExist()
        rule.onNodeWithText("Grouping").assertDoesNotExist()
        rule.onNodeWithText("Appearance").assertDoesNotExist()

        // Editing a category position never submits set_timeline_scene.
        rule.onNodeWithText("Mode changes").performClick()
        choice("Background group").performClick()
        rule.waitForIdle()

        val patch = editor.patches.single()
        assertTrue(patch.operations.none { it is UIPlacementSetTimelineScene })
        val setPos = patch.operations.single() as UIPlacementSetTimelinePosition
        assertEquals(phone, setPos.scope)
        assertEquals(UIPlacementTimelineClassID.ModeChange, setPos.classId)
        assertEquals(UIPlacementTimelinePosition.Inside, setPos.position)
    }

    @Test fun emptyAndroidCatalogHidesTimelineSectionEvenWhenSceneChoicesExist() {
        val onlyWebCatalog = timelineSnapshot(adopted = true).let { base ->
            base.copy(
                recommendation = base.recommendation.copy(
                    timeline = base.recommendation.timeline!!.copy(
                        catalog = listOf(
                            UIPlacementTimelineCatalogEntry(
                                classId = UIPlacementTimelineClassID.TodayBriefing,
                                hosts = listOf("web"),
                                defaultPosition = UIPlacementTimelinePosition.Outside,
                            ),
                        ),
                    ),
                ),
            )
        }
        val editor = FakeEditor(onlyWebCatalog)
        render(editor)
        rule.onNodeWithText("Timeline").assertDoesNotExist()
        assertTrue(editor.patches.isEmpty())
    }

    @Test fun firstEditShowsAllAssistantsNoticeAndSubmitsTakeOverFirst() {
        val editor = FakeEditor(timelineSnapshot(adopted = false))
        render(editor)

        rule.onNodeWithText("Timeline").performClick()
        rule.onNodeWithText("Mode changes").performClick()

        choice("Background group").performClick()
        // Confirmation dialog must explain that timeline layout applies to all assistants.
        rule.onNodeWithText("Apply timeline layout to all assistants?").assertExists()
        rule.onNodeWithText("apply to all assistants", substring = true).assertExists()
        rule.onNodeWithText("Pending change: Mode changes (On timeline → Background group)").assertExists()
        // No PATCH has been sent before confirmation.
        assertTrue(editor.patches.isEmpty())

        rule.onNodeWithText("Apply to all assistants").performClick()
        rule.waitForIdle()

        val patch = editor.patches.single()
        assertEquals(UIPlacementRevision("rev-1"), patch.revision)
        assertEquals(2, patch.operations.size)
        val takeover = patch.operations[0] as UIPlacementTakeOverTimeline
        assertEquals(UIPlacementRevision("rev-1"), takeover.revision)
        assertEquals("timeline-digest-1", takeover.recommendationDigest)
        assertNull(takeover.keepInactiveChoices)
        val setPos = patch.operations[1] as UIPlacementSetTimelinePosition
        assertEquals(phone, setPos.scope)
        assertEquals(UIPlacementTimelineClassID.ModeChange, setPos.classId)
        assertEquals(UIPlacementTimelinePosition.Inside, setPos.position)
    }

    @Test fun firstEditWithInactiveChoicesListsPositionsAndSceneOverridesAndLetsUserKeepThem() {
        val inactive = listOf(
            UIPlacementTimelineBucket(
                scope = phone,
                entries = listOf(
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.Supervision, UIPlacementTimelinePosition.Outside),
                ),
                initialDisclosure = UIPlacementTimelineDisclosure.Expanded,
                grouping = UIPlacementTimelineGrouping.Adjacent,
                style = UIPlacementTimelineStyle.Compact,
            ),
        )
        val editor = FakeEditor(timelineSnapshot(adopted = false, overrides = inactive))
        render(editor)

        rule.onNodeWithText("Timeline").performClick()
        rule.onNodeWithText("Mode changes").performClick()
        choice("Background group").performClick()

        rule.onNodeWithText("Previously saved choices not yet active (4)").assertExists()
        rule.onNodeWithText("Android phone · Supervision updates: On timeline").assertExists()
        rule.onNodeWithText("Android phone · Default state: Expanded").assertExists()
        rule.onNodeWithText("Android phone · Grouping: Merge adjacent").assertExists()
        rule.onNodeWithText("Android phone · Appearance: Compact").assertExists()
        rule.onNodeWithTag("timeline-keep-inactive-row").performClick()
        rule.onNodeWithText("Apply to all assistants").performClick()
        rule.waitForIdle()

        val patch = editor.patches.single()
        assertTrue(patch.operations.none { it is UIPlacementSetTimelineScene })
        val takeover = patch.operations[0] as UIPlacementTakeOverTimeline
        assertEquals(true, takeover.keepInactiveChoices)
        val setPos = patch.operations[1] as UIPlacementSetTimelinePosition
        assertEquals(phone, setPos.scope)
        assertEquals(UIPlacementTimelineClassID.ModeChange, setPos.classId)
        assertEquals(UIPlacementTimelinePosition.Inside, setPos.position)
    }

    @Test fun editsAndRestoresWriteOnlyCurrentClientScopeWithoutTouchingGlobalOrCompactOverrides() {
        val existingOverrides = listOf(
            UIPlacementTimelineBucket(
                scope = global,
                entries = listOf(
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.Supervision, UIPlacementTimelinePosition.Inside),
                ),
            ),
            UIPlacementTimelineBucket(
                scope = compact,
                entries = listOf(
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.ModeChange, UIPlacementTimelinePosition.Outside),
                ),
            ),
            UIPlacementTimelineBucket(
                scope = phone,
                entries = listOf(
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.Supervision, UIPlacementTimelinePosition.Inside),
                ),
            ),
        )
        val editor = FakeEditor(timelineSnapshot(adopted = true, overrides = existingOverrides))
        render(editor)

        rule.onNodeWithText("Timeline").performClick()
        rule.onNodeWithText("Supervision updates").performClick()
        choice("On timeline").performClick()
        rule.waitForIdle()

        // No takeover dialog when already adopted; writes ONLY android:compact without clearing global or compact.
        rule.onNodeWithText("Apply timeline layout to all assistants?").assertDoesNotExist()
        val editPatch = editor.patches.single()
        assertTrue(editPatch.operations.none { it is UIPlacementTakeOverTimeline })
        val setPos = editPatch.operations.single() as UIPlacementSetTimelinePosition
        assertEquals(phone, setPos.scope)
        assertEquals(UIPlacementTimelineClassID.Supervision, setPos.classId)
        assertEquals(UIPlacementTimelinePosition.Outside, setPos.position)

        // Single-item restore on Mode changes is disabled because only compact (not android:compact) has an override.
        rule.onNodeWithText("Mode changes").performClick()
        choice("Restore default").assertIsNotEnabled()
        choice("Background group").performClick()
        rule.waitForIdle()

        // Section reset clears ONLY android:compact overrides, never touching global or compact.
        rule.onNodeWithText("Restore defaults for this section").performClick()
        rule.waitForIdle()
        val resetPatch = editor.patches.last()
        val clear = resetPatch.operations.single() as UIPlacementClearTimelineOverride
        assertEquals(phone, clear.scope)
        assertEquals(UIPlacementTimelineLeaf.Position, clear.leaf)
        assertEquals(UIPlacementTimelineClassID.Supervision, clear.classId)
    }

    @Test fun sectionResetIsHiddenWhenOnlyGlobalOrCompactOverridesExist() {
        val nonClientOverrides = listOf(
            UIPlacementTimelineBucket(
                scope = global,
                entries = listOf(
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.Supervision, UIPlacementTimelinePosition.Inside),
                ),
            ),
            UIPlacementTimelineBucket(
                scope = compact,
                entries = listOf(
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.ModeChange, UIPlacementTimelinePosition.Outside),
                ),
            ),
        )
        val editor = FakeEditor(timelineSnapshot(adopted = true, overrides = nonClientOverrides))
        render(editor)

        rule.onNodeWithText("Timeline").performClick()
        rule.onNodeWithText("Restore defaults for this section").assertDoesNotExist()
    }

    @Test fun readOnlyHubDisablesTimelineEdits() {
        val editor = FakeEditor(timelineSnapshot(adopted = true), access = UIPlacementAccess.ReadOnly)
        render(editor)

        rule.onNodeWithText("Timeline").performClick()
        rule.onNodeWithText("Mode changes").performClick()
        rule.onNodeWithText("Apply timeline layout to all assistants?").assertDoesNotExist()
        assertTrue(editor.patches.isEmpty())
    }

    @Config(sdk = [35], qualifiers = "zh-rCN-w360dp-h960dp-xhdpi")
    @Test fun chineseFirstEditShowsExactAllAssistantsExplanation() {
        val editor = FakeEditor(timelineSnapshot(adopted = false))
        render(editor)

        rule.onNodeWithText("时间线").performClick()
        rule.onNodeWithText("模式切换提示").performClick()
        choice("收进后台组").performClick()

        rule.onNodeWithText("将应用到所有助手", substring = true).assertExists()
    }

    @Test fun inactiveChoicesDistinguishScopesAndUseLocalizedGenericFallbacksWithoutRawIds() {
        val multiScopeInactive = listOf(
            UIPlacementTimelineBucket(
                scope = UIPlacementScope("web:regular"),
                entries = listOf(
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.Supervision, UIPlacementTimelinePosition.Outside),
                ),
            ),
            UIPlacementTimelineBucket(
                scope = phone,
                entries = listOf(
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.Supervision, UIPlacementTimelinePosition.Outside),
                ),
            ),
            UIPlacementTimelineBucket(
                scope = UIPlacementScope("watch:compact"),
                entries = listOf(
                    UIPlacementTimelineEntry(
                        UIPlacementTimelineClassID.Unknown("future_signal"),
                        UIPlacementTimelinePosition.Unknown("floating_dock"),
                    ),
                ),
            ),
        )
        val editor = FakeEditor(timelineSnapshot(adopted = false, overrides = multiScopeInactive))
        render(editor)

        rule.onNodeWithText("Timeline").performClick()
        rule.onNodeWithText("Mode changes").performClick()
        choice("Background group").performClick()

        rule.onNodeWithText("Previously saved choices not yet active (3)").assertExists()
        // Same class across two scopes must show distinct localized scope names rather than duplicate lines.
        rule.onNodeWithText("Web · Supervision updates: On timeline").assertExists()
        rule.onNodeWithText("Android phone · Supervision updates: On timeline").assertExists()
        // Unknown scope, class, and position must use generic localized labels and never expose raw IDs or English wire names.
        rule.onNodeWithText("Other device · Other category: Other option").assertExists()
        rule.onNodeWithText("watch:compact", substring = true).assertDoesNotExist()
        rule.onNodeWithText("future_signal", substring = true).assertDoesNotExist()
        rule.onNodeWithText("Future Signal", substring = true).assertDoesNotExist()
        rule.onNodeWithText("floating_dock", substring = true).assertDoesNotExist()
    }

    @Test fun takeoverFailurePreservesDialogCheckboxAndAllowsManualRetryWithoutAutoRetry() {
        val inactive = listOf(
            UIPlacementTimelineBucket(
                scope = UIPlacementScope("web:regular"),
                entries = listOf(
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.Supervision, UIPlacementTimelinePosition.Outside),
                ),
            ),
        )
        var attempts = 0
        val editor = FakeEditor(timelineSnapshot(adopted = false, overrides = inactive))
        editor.onEdit = { _, _ ->
            attempts++
            if (attempts == 1) UIPlacementEditResult.Failed else UIPlacementEditResult.Saved
        }
        render(editor)

        rule.onNodeWithText("Timeline").performClick()
        rule.onNodeWithText("Mode changes").performClick()
        choice("Background group").performClick()

        rule.onNodeWithTag("timeline-keep-inactive-row").performClick()
        rule.onNodeWithTag("timeline-keep-inactive-checkbox", useUnmergedTree = true).assertIsOn()
        rule.onNodeWithText("Apply to all assistants").performClick()
        rule.waitForIdle()

        // First attempt failed with unchanged revision & digest: dialog stays open, edit & checkbox preserved,
        // inline error shown, and no automatic retry happened.
        assertEquals(1, editor.patches.size)
        rule.onNodeWithText("Apply timeline layout to all assistants?").assertExists()
        rule.onNodeWithText("Pending change: Mode changes (On timeline → Background group)").assertExists()
        rule.onNodeWithTag("timeline-keep-inactive-checkbox", useUnmergedTree = true).assertIsOn()
        rule.onNodeWithTag("timeline-takeover-error").assertExists()

        // Manual retry succeeds and closes the dialog, still carrying keepInactiveChoices = true.
        rule.onNodeWithText("Apply to all assistants").performClick()
        rule.waitForIdle()
        assertEquals(2, editor.patches.size)
        val retryTakeover = editor.patches.last().operations.first() as UIPlacementTakeOverTimeline
        assertEquals(true, retryTakeover.keepInactiveChoices)
        rule.onNodeWithText("Apply timeline layout to all assistants?").assertDoesNotExist()
    }

    @Test fun takeoverInFlightIsNonDismissibleAndClosesWithConflictWhenRevisionOrDigestChanges() {
        val gate = CompletableDeferred<UIPlacementEditResult>()
        val initial = timelineSnapshot(adopted = false)
        val editor = FakeEditor(initial)
        editor.onEdit = { _, _ -> gate.await() }
        render(editor)

        rule.onNodeWithText("Timeline").performClick()
        rule.onNodeWithText("Mode changes").performClick()
        choice("Background group").performClick()
        rule.onNodeWithText("Apply to all assistants").performClick()
        rule.waitForIdle()

        // While submitting, Cancel is disabled and tapping it cannot dismiss the dialog.
        rule.onNodeWithText("Cancel").assertIsNotEnabled()
        rule.onNodeWithText("Apply timeline layout to all assistants?").assertExists()

        // Simulate server revision moving before the failed result returns -> dialog closes and reports conflict.
        editor.state.value = UIPlacementEditorState(
            initial.copy(layout = initial.layout.copy(revision = UIPlacementRevision("rev-2"))),
            UIPlacementAccess.Ready,
        )
        gate.complete(UIPlacementEditResult.Failed)
        rule.waitForIdle()

        rule.onNodeWithText("Apply timeline layout to all assistants?").assertDoesNotExist()
        rule.onNodeWithText("The layout has changed.", substring = true).assertExists()

        // Also verify recommendation digest changing while dialog is open closes it with conflict notice.
        val snap2 = editor.state.value.snapshot!!
        val digestGate = CompletableDeferred<UIPlacementEditResult>()
        editor.onEdit = { _, _ -> digestGate.await() }
        rule.onNodeWithText("Mode changes").performClick()
        choice("Background group").performClick()
        rule.onNodeWithText("Apply to all assistants").performClick()
        rule.waitForIdle()

        editor.state.value = UIPlacementEditorState(
            snap2.copy(recommendation = snap2.recommendation.copy(digest = "timeline-digest-2")),
            UIPlacementAccess.Ready,
        )
        digestGate.complete(UIPlacementEditResult.Unavailable)
        rule.waitForIdle()

        rule.onNodeWithText("Apply timeline layout to all assistants?").assertDoesNotExist()
        rule.onNodeWithText("The layout has changed.", substring = true).assertExists()
    }

    @Test fun takeoverBindsOriginatingScopeClosesOnFormChangeWhenIdleAndWaitsThenClosesWhenInFlight() {
        val windowLayout = mutableStateOf(WindowLayout(regular = false))
        val inactive = listOf(
            UIPlacementTimelineBucket(
                scope = UIPlacementScope("web:regular"),
                entries = listOf(
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.Supervision, UIPlacementTimelinePosition.Outside),
                ),
            ),
        )
        val initial = timelineSnapshot(adopted = false, overrides = inactive)
        val editor = FakeEditor(initial)
        rule.setContent {
            CompositionLocalProvider(LocalWindowLayout provides windowLayout.value) {
                PersonaTheme(reduceMotion = true) {
                    InterfaceLayoutSettingsPage(editor, "Assistant", null, emptyList(), {}, {})
                }
            }
        }

        // 1. Open takeover dialog on Compact, check keepInactive, then switch to Regular while idle -> closes & clears.
        rule.onNodeWithText("Timeline").performClick()
        rule.onNodeWithText("Mode changes").performClick()
        choice("Background group").performClick()
        rule.onNodeWithTag("timeline-keep-inactive-row").performClick()
        rule.onNodeWithTag("timeline-keep-inactive-checkbox", useUnmergedTree = true).assertIsOn()

        rule.runOnIdle { windowLayout.value = WindowLayout(regular = true) }
        rule.waitForIdle()
        rule.onNodeWithText("Apply timeline layout to all assistants?").assertDoesNotExist()
        rule.onNodeWithText("The layout has changed.", substring = true).assertDoesNotExist()
        assertTrue(editor.patches.isEmpty())

        // Opening again on Regular starts fresh (unchecked) and targets android:regular.
        rule.onNodeWithText("Mode changes").performClick()
        choice("Background group").performClick()
        rule.onNodeWithTag("timeline-keep-inactive-checkbox", useUnmergedTree = true).assertIsOff()
        rule.onNodeWithText("Cancel").performClick()
        rule.waitForIdle()

        // 2. Start submit on Regular, then switch to Compact mid-flight -> dialog stays open until write returns,
        // the submitted op stays bound to android:regular (never android:compact), and closes once the write returns.
        val gate = CompletableDeferred<UIPlacementEditResult>()
        editor.onEdit = { _, _ -> gate.await() }
        rule.onNodeWithText("Mode changes").performClick()
        choice("Background group").performClick()
        rule.onNodeWithText("Apply to all assistants").performClick()
        rule.waitForIdle()

        val submitted = editor.patches.single().operations[1] as UIPlacementSetTimelinePosition
        assertEquals(UIPlacementScope("android:regular"), submitted.scope)

        // Form factor changes mid-flight: dialog must remain open while saving is still running.
        rule.runOnIdle { windowLayout.value = WindowLayout(regular = false) }
        rule.waitForIdle()
        rule.onNodeWithText("Apply timeline layout to all assistants?").assertExists()

        // Once the in-flight write returns, the dialog closes and surfaces the write failure in page status.
        gate.complete(UIPlacementEditResult.Failed)
        rule.waitForIdle()
        rule.onNodeWithText("Apply timeline layout to all assistants?").assertDoesNotExist()
        rule.onNodeWithText("Couldn't confirm the change.", substring = true).assertExists()
    }

    @Test fun takeoverDialogShowsPageAccessStatusWithoutWriteFailureForNonReadyStates() {
        val initial = timelineSnapshot(adopted = false)
        val editor = FakeEditor(initial)
        render(editor)

        rule.onNodeWithText("Timeline").performClick()
        rule.onNodeWithText("Mode changes").performClick()
        choice("Background group").performClick()
        rule.onNodeWithText("Apply timeline layout to all assistants?").assertExists()

        val nonReadyExpectations = listOf(
            UIPlacementAccess.Loading to "Loading layout…",
            UIPlacementAccess.ReadOnly to "Layout settings are read-only on this connection.",
            UIPlacementAccess.Unsupported to "Update the hub to edit this layout.",
            UIPlacementAccess.Unavailable to "Layout editing is temporarily unavailable. Try again when the connection returns.",
        )
        for ((access, expectedCopy) in nonReadyExpectations) {
            editor.state.value = UIPlacementEditorState(initial, access)
            rule.waitForIdle()
            rule.onNodeWithTag("timeline-takeover-error").assertTextEquals(expectedCopy)
            rule.onNodeWithText("Couldn't confirm the change.", substring = true).assertDoesNotExist()
            rule.onNodeWithText("Apply to all assistants").assertIsNotEnabled()
        }
        assertTrue(editor.patches.isEmpty())

        // Returning to Ready re-enables Confirm; only a real failed write shows the write-failure copy.
        editor.onEdit = { _, _ -> UIPlacementEditResult.Failed }
        editor.state.value = UIPlacementEditorState(initial, UIPlacementAccess.Ready)
        rule.waitForIdle()
        rule.onNodeWithTag("timeline-takeover-error").assertDoesNotExist()
        rule.onNodeWithText("Apply to all assistants").performClick()
        rule.waitForIdle()

        assertEquals(1, editor.patches.size)
        rule.onNodeWithTag("timeline-takeover-error")
            .assertTextEquals("Couldn't confirm the change. Review the current choice and try again.")
    }
}
