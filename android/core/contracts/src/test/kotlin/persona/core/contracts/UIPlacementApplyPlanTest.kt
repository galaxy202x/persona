package persona.core.contracts

import java.io.File
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.generated.UIPlacementApplyPlan
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementPlan
import persona.core.contracts.generated.UIPlacementPlanChangeState
import persona.core.contracts.generated.UIPlacementPlanSourceKind
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRejectCode
import persona.core.contracts.generated.UIPlacementRejection
import persona.core.contracts.generated.UIPlacementTimelineClassID
import persona.core.contracts.generated.UIPlacementTimelinePosition

class UIPlacementApplyPlanTest {
    @Serializable
    private data class PlanFixtureFile(val cases: List<PlanFixtureCase>)

    @Serializable
    private data class PlanFixtureCase(
        val name: String,
        val input: PlanFixtureInput,
        val expected: PlanFixtureExpected,
    )

    @Serializable
    private data class PlanFixtureInput(val patch: UIPlacementPatch)

    @Serializable
    private data class PlanFixtureExpected(
        val plan: UIPlacementPlan,
        val rejection: UIPlacementRejection,
    )

    private fun loadFixture(): PlanFixtureFile {
        val candidates = listOf(
            File("../../spec/fixtures/ui-placements/plan.json"),
            File("../spec/fixtures/ui-placements/plan.json"),
            File("spec/fixtures/ui-placements/plan.json"),
            File("../../../spec/fixtures/ui-placements/plan.json"),
        )
        val file = candidates.firstOrNull { it.isFile }
            ?: error("Could not locate spec/fixtures/ui-placements/plan.json from ${File(".").absolutePath}")
        return JsonCodec.decodeFromString<PlanFixtureFile>(file.readText())
    }

    @Test fun decodesSharedPlanFixturesAndBuildsBatchExclusiveApplyPlanPatches() {
        val fixture = loadFixture()
        assertEquals(2, fixture.cases.size)

        val recCase = fixture.cases.single { it.name == "recommendation_plan_all_leaves_and_states" }
        val recPlan = recCase.expected.plan
        assertEquals(UIPlacementPlanSourceKind.Recommendation, recPlan.source.kind)
        assertNull(recPlan.source.presetId)
        assertEquals(8, recPlan.changes.size)
        assertNull(recPlan.timelineChanges)
        assertEquals(UIPlacementRejectCode.PlanConflict, recCase.expected.rejection.code)
        assertTrue(recCase.expected.rejection.reread)

        val bindingChange = recPlan.changes.single { it.leaf == UIPlacementLeaf.Binding }
        assertEquals(UIPlacementPlanChangeState.New, bindingChange.state)
        assertEquals("compact", bindingChange.target.entryVariant?.raw)
        assertNull(bindingChange.target.variant)

        val variantChange = recPlan.changes.single { it.leaf == UIPlacementLeaf.Variant }
        assertNull(variantChange.id)
        assertEquals("dense", variantChange.target.variant?.raw)
        assertNull(variantChange.target.entryVariant)

        val entryVariantChange = recPlan.changes.single { it.leaf == UIPlacementLeaf.EntryVariant }
        assertEquals(UIPlacementPlanChangeState.Dormant, entryVariantChange.state)
        assertEquals("full", entryVariantChange.target.entryVariant?.raw)

        val recSnapshot = UIPlacementSnapshot(
            layout = UIPlacementLayout(owner = recPlan.owner, revision = recPlan.revision),
            recommendation = UIPlacementRecommendation(digest = "d"),
            planSupported = true,
        )
        val expectedRecOp = recCase.input.patch.operations.single() as UIPlacementApplyPlan
        val builtRecPatch = UIPlacementApplyPlanEdit(recPlan, expectedRecOp.selected).patch(recSnapshot)
        assertEquals(recCase.input.patch, builtRecPatch)

        val presetCase = fixture.cases.single { it.name == "preset_plan_with_timeline_position" }
        val presetPlan = presetCase.expected.plan
        assertEquals(UIPlacementPlanSourceKind.Preset, presetPlan.source.kind)
        assertEquals(CompactFocusPresetId, presetPlan.source.presetId)
        assertEquals(1, presetPlan.changes.size)
        val timelineChanges = requireNotNull(presetPlan.timelineChanges)
        assertEquals(2, timelineChanges.size)
        assertEquals(UIPlacementTimelineClassID.ModeChange, timelineChanges[0].classId)
        assertEquals(UIPlacementTimelinePosition.Outside, timelineChanges[0].current)
        assertEquals(UIPlacementTimelinePosition.Inside, timelineChanges[0].target)
        assertEquals(UIPlacementTimelineClassID.PatrolFollowup, timelineChanges[1].classId)
        assertNull(timelineChanges[1].current)
        assertEquals(UIPlacementTimelinePosition.Inside, timelineChanges[1].target)

        val presetSnapshot = UIPlacementSnapshot(
            layout = UIPlacementLayout(owner = presetPlan.owner, revision = presetPlan.revision),
            recommendation = UIPlacementRecommendation(digest = "d"),
            planSupported = true,
        )
        val expectedPresetOp = presetCase.input.patch.operations.single() as UIPlacementApplyPlan
        val builtPresetPatch = UIPlacementApplyPlanEdit(presetPlan, expectedPresetOp.selected).patch(presetSnapshot)
        assertEquals(presetCase.input.patch, builtPresetPatch)
    }

    @Test fun applyPlanEditForwardsOpaqueKeysVerbatimWithoutParsing() {
        val plan = UIPlacementPlan(
            revision = persona.core.contracts.generated.UIPlacementRevision("rev-9"),
            scope = persona.core.contracts.generated.UIPlacementScope("android:compact"),
            source = persona.core.contracts.generated.UIPlacementPlanSource(UIPlacementPlanSourceKind.Recommendation),
            planDigest = "opaque-digest",
        )
        val opaqueKeys = listOf("opaque-key-1", "timeline#custom/opaque:2")
        val snapshot = UIPlacementSnapshot(
            layout = UIPlacementLayout(revision = plan.revision),
            recommendation = UIPlacementRecommendation(digest = "d"),
            planSupported = true,
        )
        val patch = UIPlacementApplyPlanEdit(plan, opaqueKeys).patch(snapshot)
        assertNull(patch.presetId)
        val op = patch.operations.single() as UIPlacementApplyPlan
        assertEquals("apply_plan", op.op)
        assertEquals(plan.revision, op.revision)
        assertEquals("opaque-digest", op.planDigest)
        assertEquals(opaqueKeys, op.selected)
    }

    @Test fun applyPlanEditBindsPatchRevisionToPlanRevisionEvenWhenPreviewMoved() {
        val owner = persona.core.contracts.generated.UIPlacementOwnerRef(
            kind = persona.core.contracts.generated.UIPlacementOwnerKind.HubPublic,
            hubScope = "hub",
            managerId = persona.core.contracts.generated.UIPlacementManagerID("owner"),
        )
        val plan = UIPlacementPlan(
            owner = owner,
            revision = persona.core.contracts.generated.UIPlacementRevision("rev-stale"),
            scope = persona.core.contracts.generated.UIPlacementScope("android:compact"),
            source = persona.core.contracts.generated.UIPlacementPlanSource(UIPlacementPlanSourceKind.Recommendation),
            planDigest = "digest-stale",
        )
        val movedPreview = UIPlacementSnapshot(
            layout = UIPlacementLayout(
                owner = owner,
                revision = persona.core.contracts.generated.UIPlacementRevision("rev-newer"),
            ),
            recommendation = UIPlacementRecommendation(digest = "d"),
            planSupported = true,
        )
        val patch = UIPlacementApplyPlanEdit(plan, listOf("opaque-key")).patch(movedPreview)
        val op = patch.operations.single() as UIPlacementApplyPlan
        assertEquals(owner, patch.owner)
        assertEquals(plan.revision, patch.revision)
        assertEquals(patch.revision, op.revision)
    }
}
