package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.CompactFocusPresetId
import persona.core.contracts.JsonCodec
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementApplyPlanEdit
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementPlanFeature
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementsFeature
import persona.core.contracts.generated.UIPlacementApplyPlan
import persona.core.contracts.generated.UIPlacementPlan
import persona.core.contracts.generated.UIPlacementPlanSourceKind
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementTimelineClassID
import persona.core.contracts.generated.UIPlacementTimelinePosition
import persona.core.contracts.SESSION_REVIEW_FEATURE
import persona.core.contracts.Session
import persona.spacepro.state.SpatialUiState
import persona.spacepro.ui.AgentToolbar
import persona.spacepro.ui.SpatialEntries

/**
 * PICO Space Pro does not host a spatial placement editor, so the server-plan preset contract is locked at the wire
 * compatibility boundary instead: native spatial defaults and managed host boundaries stay pinned, old Hubs without
 * `ui_placements_plan_v1` decode with `planSupported = false`, and new server preset plans decode cleanly including
 * separate `timeline_changes`.
 */
class SpaceProCompactFocusWireCompatTest {
    private val androidCompact = UIPlacementScope("android:compact")

    private val ownerJson = """{"kind":"hub_public","hub_scope":"hub","manager_id":"layout-owner"}"""

    private fun decodeSnapshot(json: String): UIPlacementSnapshot =
        JsonCodec.decodeFromString<UIPlacementSnapshot>(json)

    @Test fun nativeSpatialDefaultsAndManagedHostBoundaryStayPinned() {
        assertEquals(
            listOf(
                persona.spacepro.state.HubWebDestination.Inbox,
                persona.spacepro.state.HubWebDestination.Todos,
                persona.spacepro.state.HubWebDestination.Knowledge,
                persona.spacepro.state.HubWebDestination.TokenUsage,
                persona.spacepro.state.HubWebDestination.Machines,
                persona.spacepro.state.HubWebDestination.Extensions,
            ),
            SpatialEntries.workbenches,
        )
        assertEquals(
            listOf(R.string.spacepro_quick_chip_summarize_diff, R.string.spacepro_quick_chip_run_tests),
            SpatialEntries.reviewPrompts,
        )

        val agent = Session(machineId = "m", sessionId = "a")
        val capable = SpatialUiState(hubFeatures = setOf(SESSION_REVIEW_FEATURE))
        val futureOnly = SpatialUiState(hubFeatures = setOf("future-tool"))
        for (toolbar in listOf(AgentToolbar.Row, AgentToolbar.Inspector, AgentToolbar.Detached)) {
            assertEquals(toolbar != AgentToolbar.Row, toolbar.canReview(capable, agent))
            assertFalse(toolbar.canReview(futureOnly, agent))
            assertFalse(toolbar.canReview(capable, agent.copy(assistant = true)))
        }
        assertEquals(false, AgentToolbar.Detached.popOut)
    }

    @Test fun oldHubWithoutPlanCapabilityDecodesWithPlanDisabled() {
        val snapshot = decodeSnapshot(
            """
            {
              "layout": {"owner": $ownerJson, "revision": "old-rev", "baseline": [], "overrides": []},
              "recommendation": {"digest": "old-digest"},
              "protected_undo": {"revision": "old-rev", "scopes": ["global"]}
            }
            """.trimIndent(),
        )
        assertNull(snapshot.recommendation.presets)
        assertNull(snapshot.protectedUndo?.presetId)
        assertFalse(snapshot.planSupported)

        val readOnly = UIPlacementEditorState(snapshot, UIPlacementAccess.ReadOnly)
        assertEquals(UIPlacementAccess.ReadOnly, readOnly.access)
        assertFalse(readOnly.access == UIPlacementAccess.Ready)
        assertEquals(snapshot, readOnly.snapshot)
    }

    @Test fun negotiatedFeatureConstantsStayPinned() {
        assertEquals("ui_placements_v1", UIPlacementsFeature)
        assertEquals("ui_placements_plan_v1", UIPlacementPlanFeature)
    }

    @Test fun newHubServerPresetPlanDecodesChangesTimelineChangesAndBuildsApplyPlanPatch() {
        val snapshot = decodeSnapshot(
            """
            {
              "layout": {"owner": $ownerJson, "revision": "rev-7", "baseline": [], "overrides": []},
              "recommendation": {"digest": "digest-7", "baseline": [], "presets": [{"id":"compact_focus","overrides":[]}]},
              "protected_undo": {"revision":"rev-7","preset_id":"compact_focus","scopes":["global","android:compact"]}
            }
            """.trimIndent(),
        ).copy(planSupported = true)
        assertEquals(CompactFocusPresetId, snapshot.recommendation.presets?.single()?.id)
        assertEquals(CompactFocusPresetId, snapshot.protectedUndo?.presetId)

        val plan = JsonCodec.decodeFromString<UIPlacementPlan>(
            """
            {
              "owner": $ownerJson,
              "revision": "rev-7",
              "scope": "android:compact",
              "source": {"kind": "preset", "preset_id": "compact_focus"},
              "plan_digest": "preset-digest-7",
              "changes": [
                {
                  "key": "core/conversation.header::limit",
                  "region_id": "core/conversation.header",
                  "leaf": "limit",
                  "write_scope": "android:compact",
                  "current": {"limit": 4},
                  "target": {"limit": 2},
                  "state": "update"
                }
              ],
              "timeline_changes": [
                {
                  "key": "timeline:mode_change:position",
                  "class_id": "mode_change",
                  "write_scope": "global",
                  "current": "outside",
                  "target": "inside",
                  "state": "update"
                }
              ]
            }
            """.trimIndent(),
        )
        assertEquals(UIPlacementPlanSourceKind.Preset, plan.source.kind)
        assertEquals(CompactFocusPresetId, plan.source.presetId)
        assertEquals(androidCompact, plan.scope)
        val timeline = requireNotNull(plan.timelineChanges).single()
        assertEquals(UIPlacementTimelineClassID.ModeChange, timeline.classId)
        assertEquals(UIPlacementTimelinePosition.Inside, timeline.target)

        val allKeys = plan.changes.map { it.key } + plan.timelineChanges.orEmpty().map { it.key }
        val patch = UIPlacementApplyPlanEdit(plan, allKeys).patch(snapshot)
        assertNull(patch.presetId)
        val op = patch.operations.single() as UIPlacementApplyPlan
        assertEquals("preset-digest-7", op.planDigest)
        assertEquals(allKeys, op.selected)
    }
}
