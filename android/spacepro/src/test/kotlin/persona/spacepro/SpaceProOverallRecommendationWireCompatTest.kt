package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementApplyPlanEdit
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementApplyPlan
import persona.core.contracts.generated.UIPlacementPlan
import persona.core.contracts.generated.UIPlacementPlanChangeState
import persona.core.contracts.generated.UIPlacementPlanSourceKind
import persona.core.contracts.generated.UIPlacementRejectCode
import persona.core.contracts.generated.UIPlacementRejection
import persona.core.contracts.generated.UIPlacementScope

/**
 * Space Pro has no overall-placement editor. These tests keep its old/new Hub decoding and server-plan write
 * boundary pinned: legacy snapshots default to `planSupported = false`, and new server plans decode cleanly with
 * opaque keys forwarded verbatim into `apply_plan`.
 */
class SpaceProOverallRecommendationWireCompatTest {
    private val androidCompact = UIPlacementScope("android:compact")
    private val ownerJson = """{"kind":"hub_public","hub_scope":"hub","manager_id":"layout-owner"}"""

    private fun decodeSnapshot(json: String): UIPlacementSnapshot =
        JsonCodec.decodeFromString<UIPlacementSnapshot>(json)

    @Test fun legacyHubWithoutPlanSupportDefaultsToDisabledAndReadOnlyNeverWrites() {
        val snapshot = decodeSnapshot(
            """
            {
              "layout": {"owner": $ownerJson, "revision": "old-rev", "baseline": [], "overrides": []},
              "recommendation": {"digest": ""},
              "protected_undo": {"revision": "old-rev", "scopes": ["global"]}
            }
            """.trimIndent(),
        )

        assertFalse(snapshot.planSupported)
        val readOnly = UIPlacementEditorState(snapshot, UIPlacementAccess.ReadOnly)
        assertEquals(UIPlacementAccess.ReadOnly, readOnly.access)
        assertFalse(readOnly.access == UIPlacementAccess.Ready)
        assertEquals(snapshot, readOnly.snapshot)
    }

    @Test fun serverRecommendationPlanDecodesAndBuildsBatchExclusiveApplyPlanPatch() {
        val snapshot = decodeSnapshot(
            """
            {
              "layout": {"owner": $ownerJson, "revision": "rev-8", "baseline": [], "overrides": []},
              "recommendation": {"digest": "digest-8", "baseline": []},
              "protected_undo": {"revision":"rev-8","scopes":["android:compact"]}
            }
            """.trimIndent(),
        ).copy(planSupported = true)

        val plan = JsonCodec.decodeFromString<UIPlacementPlan>(
            """
            {
              "owner": $ownerJson,
              "revision": "rev-8",
              "scope": "android:compact",
              "source": {"kind": "recommendation"},
              "plan_digest": "plan-digest-8",
              "changes": [
                {
                  "key": "core/conversation.header:core/conversation.new-chat:visibility",
                  "region_id": "core/conversation.header",
                  "id": "core/conversation.new-chat",
                  "leaf": "visibility",
                  "write_scope": "android:compact",
                  "current": {"visibility": "pinned"},
                  "target": {"visibility": "more"},
                  "state": "update"
                },
                {
                  "key": "core/composer.actions:core/composer.model:entry_variant",
                  "region_id": "core/composer.actions",
                  "id": "core/composer.model",
                  "leaf": "entry_variant",
                  "write_scope": "android:compact",
                  "current": {"entry_variant": "compact"},
                  "target": {"entry_variant": "full"},
                  "state": "dormant"
                }
              ]
            }
            """.trimIndent(),
        )

        assertEquals(UIPlacementPlanSourceKind.Recommendation, plan.source.kind)
        assertEquals(androidCompact, plan.scope)
        assertEquals(UIPlacementPlanChangeState.Dormant, plan.changes[1].state)
        assertEquals("full", plan.changes[1].target.entryVariant?.raw)
        assertNull(plan.changes[1].target.variant)

        val patch = UIPlacementApplyPlanEdit(plan, listOf(plan.changes[0].key)).patch(snapshot)
        assertNull(patch.presetId)
        assertEquals("rev-8", patch.revision.raw)
        val op = patch.operations.single() as UIPlacementApplyPlan
        assertEquals("plan-digest-8", op.planDigest)
        assertEquals(listOf(plan.changes[0].key), op.selected)

        val rejection = JsonCodec.decodeFromString<UIPlacementRejection>(
            """{"code":"plan_conflict","reread":true}""",
        )
        assertEquals(UIPlacementRejectCode.PlanConflict, rejection.code)
        assertEquals(true, rejection.reread)
    }
}
