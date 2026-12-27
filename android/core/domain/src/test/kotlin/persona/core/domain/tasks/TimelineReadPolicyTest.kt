package persona.core.domain.tasks

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AssistantTimelineFeature
import persona.core.contracts.Item
import persona.core.contracts.MessageSource
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.targetHistorySupportsTimeline
import persona.core.contracts.generated.TimelineAnchor
import persona.core.contracts.generated.TimelineEligibility
import persona.core.contracts.generated.TimelineEntryClass
import persona.core.contracts.generated.TimelineEntryID
import persona.core.contracts.generated.TimelineEntryMeta
import persona.core.contracts.generated.TimelineLockReason
import persona.core.contracts.generated.TimelineSourceKind
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementManagerID
import persona.core.contracts.generated.UIPlacementOwnerKind
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementTimelineBucket
import persona.core.contracts.generated.UIPlacementTimelineClassID
import persona.core.contracts.generated.UIPlacementTimelineDisclosure
import persona.core.contracts.generated.UIPlacementTimelineEntry
import persona.core.contracts.generated.UIPlacementTimelineGrouping
import persona.core.contracts.generated.UIPlacementTimelinePosition
import persona.core.contracts.generated.UIPlacementTimelineSection
import persona.core.contracts.generated.UIPlacementTimelineStyle
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.LineItem
import persona.core.domain.lines.LineOptions
import persona.core.domain.lines.chatLines

class TimelineReadPolicyTest {
    private val compactScopes = listOf(
        UIPlacementScope("android:compact"),
        UIPlacementScope("compact"),
        UIPlacementScope("global"),
    )

    private fun snapshot(
        timelineV2: Boolean = true,
        adopted: Boolean? = true,
        effectiveTimeline: List<UIPlacementTimelineBucket>? = listOf(
            UIPlacementTimelineBucket(
                scope = UIPlacementScope("global"),
                initialDisclosure = UIPlacementTimelineDisclosure.Collapsed,
                grouping = UIPlacementTimelineGrouping.Adjacent,
                style = UIPlacementTimelineStyle.Compact,
                entries = listOf(
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.Supervision, UIPlacementTimelinePosition.Outside),
                ),
            ),
        ),
    ): UIPlacementSnapshot = UIPlacementSnapshot(
        layout = UIPlacementLayout(
            owner = UIPlacementOwnerRef(UIPlacementOwnerKind.HubPublic, "hub-1", UIPlacementManagerID("assistant")),
            revision = UIPlacementRevision("r1"),
            timeline = adopted?.let { UIPlacementTimelineSection(adopted = it) },
        ),
        recommendation = UIPlacementRecommendation(digest = "d1"),
        effectiveTimeline = effectiveTimeline,
        timelineV2 = timelineV2,
    )

    @Test
    fun requiresV2AdoptedAndHistorySupportToActivate() {
        val active = resolveTimelineReadPolicy(snapshot(), compactScopes, historySupportsTimeline = true)
        assertNotNull(active)
        assertEquals(setOf(TimelineEntryClass.PatrolFollowup), active!!.insideClasses)

        // Missing ui_placements_timeline_v2 -> stay on legacy path.
        assertNull(resolveTimelineReadPolicy(snapshot(timelineV2 = false), compactScopes, historySupportsTimeline = true))
        // Unadopted timeline -> stay on legacy path.
        assertNull(resolveTimelineReadPolicy(snapshot(adopted = false), compactScopes, historySupportsTimeline = true))
        assertNull(resolveTimelineReadPolicy(snapshot(adopted = null), compactScopes, historySupportsTimeline = true))
        // Target conversation history does not support fold_classes -> stay on legacy path.
        assertNull(resolveTimelineReadPolicy(snapshot(), compactScopes, historySupportsTimeline = false))
        // Missing effective_timeline bucket -> stay on legacy path.
        assertNull(resolveTimelineReadPolicy(snapshot(effectiveTimeline = emptyList()), compactScopes, historySupportsTimeline = true))
    }

    @Test
    fun multiManagerHistoryCapabilityDoesNotInheritDefaultManagerFlagForOtherManagers() {
        val roster = ManagerRoster(
            managers = listOf(
                HubManager(id = "assistant", isDefault = true, online = true),
                HubManager(id = "work", online = true, assistantTimelineV1 = null),
                HubManager(id = "upgraded", online = true, assistantTimelineV1 = true),
                HubManager(id = "legacy", online = true, assistantTimelineV1 = false),
            ),
            defaultId = "assistant",
        )
        val features = listOf(AssistantTimelineFeature)
        assertTrue(targetHistorySupportsTimeline(features, "assistant", "assistant", roster))
        assertFalse(targetHistorySupportsTimeline(features, "work", "assistant", roster))
        assertTrue(targetHistorySupportsTimeline(features, "upgraded", "assistant", roster))
        assertFalse(targetHistorySupportsTimeline(features, "legacy", "assistant", roster))
        assertFalse(targetHistorySupportsTimeline(emptyList(), "assistant", "assistant", roster))
    }

    @Test
    fun exactScopeSelectionPrefersNarrowestWithoutClientInheritanceMerge() {
        val snap = snapshot(
            effectiveTimeline = listOf(
                UIPlacementTimelineBucket(
                    scope = UIPlacementScope("global"),
                    entries = listOf(
                        UIPlacementTimelineEntry(UIPlacementTimelineClassID.Supervision, UIPlacementTimelinePosition.Inside),
                        UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                    ),
                ),
                UIPlacementTimelineBucket(
                    scope = UIPlacementScope("android:compact"),
                    entries = listOf(
                        UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                    ),
                ),
            ),
        )
        val policy = resolveTimelineReadPolicy(snap, compactScopes, historySupportsTimeline = true)!!
        assertEquals(UIPlacementScope("android:compact"), policy.scope)
        assertEquals(setOf(TimelineEntryClass.PatrolFollowup), policy.insideClasses)
    }

    @Test
    fun blankScopeAndUnknownSceneValuesFailClosedAndKeepAllEntriesVisible() {
        val invalidScope = snapshot(
            effectiveTimeline = listOf(
                UIPlacementTimelineBucket(
                    scope = UIPlacementScope(""),
                    entries = listOf(
                        UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                    ),
                ),
            ),
        )
        val blank = resolveTimelineReadPolicy(invalidScope, listOf(UIPlacementScope("")), historySupportsTimeline = true)!!
        assertFalse(blank.valid)
        assertTrue(blank.insideClasses.isEmpty())

        val unknownDisclosure = snapshot(
            effectiveTimeline = listOf(
                UIPlacementTimelineBucket(
                    scope = UIPlacementScope("global"),
                    initialDisclosure = UIPlacementTimelineDisclosure.Unknown("peek"),
                    entries = listOf(
                        UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                    ),
                ),
            ),
        )
        val disclosurePolicy = resolveTimelineReadPolicy(unknownDisclosure, compactScopes, historySupportsTimeline = true)!!
        assertFalse(disclosurePolicy.valid)
        assertTrue(disclosurePolicy.insideClasses.isEmpty())

        val unknownGrouping = snapshot(
            effectiveTimeline = listOf(
                UIPlacementTimelineBucket(
                    scope = UIPlacementScope("global"),
                    grouping = UIPlacementTimelineGrouping.Unknown("by_hour"),
                    entries = listOf(
                        UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                    ),
                ),
            ),
        )
        val groupingPolicy = resolveTimelineReadPolicy(unknownGrouping, compactScopes, historySupportsTimeline = true)!!
        assertFalse(groupingPolicy.valid)
        assertTrue(groupingPolicy.insideClasses.isEmpty())

        val unknownStyle = snapshot(
            effectiveTimeline = listOf(
                UIPlacementTimelineBucket(
                    scope = UIPlacementScope("global"),
                    style = UIPlacementTimelineStyle.Unknown("banner"),
                    entries = listOf(
                        UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                    ),
                ),
            ),
        )
        val stylePolicy = resolveTimelineReadPolicy(unknownStyle, compactScopes, historySupportsTimeline = true)!!
        assertFalse(stylePolicy.valid)
        assertTrue(stylePolicy.insideClasses.isEmpty())
    }

    @Test
    fun assessTimelineEntryKeepsFailedPendingUnconfirmedProtectedAndUnknownVisible() {
        val policy = resolveTimelineReadPolicy(
            snapshot(
                effectiveTimeline = listOf(
                    UIPlacementTimelineBucket(
                        scope = UIPlacementScope("global"),
                        entries = listOf(
                            UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                            UIPlacementTimelineEntry(UIPlacementTimelineClassID.Supervision, UIPlacementTimelinePosition.Outside),
                        ),
                    ),
                ),
            ),
            compactScopes,
            historySupportsTimeline = true,
        )!!
        val validAnchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 10L, throughSeq = 12L)

        // Movable & inside -> Inside
        assertEquals(
            TimelineDisposition.Inside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:p1"),
                    classId = TimelineEntryClass.PatrolFollowup,
                    eligibility = TimelineEligibility.Movable,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )

        // Failed / alert -> Outside
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:f1"),
                    classId = TimelineEntryClass.PatrolFollowup,
                    eligibility = TimelineEligibility.LockedOutside,
                    lockReason = TimelineLockReason.FailureOrAlert,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )

        // Pending / waiting confirmation -> Outside
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:w1"),
                    classId = TimelineEntryClass.PatrolFollowup,
                    eligibility = TimelineEligibility.LockedOutside,
                    lockReason = TimelineLockReason.Pending,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )

        // Unconfirmed / unfinished -> Outside
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:u1"),
                    classId = TimelineEntryClass.PatrolFollowup,
                    eligibility = TimelineEligibility.LockedOutside,
                    lockReason = TimelineLockReason.Unconfirmed,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )

        // Protected class -> Outside
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:pr1"),
                    classId = TimelineEntryClass.Protected,
                    eligibility = TimelineEligibility.Movable,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )

        // Unknown class (wire "unknown" and future string) -> Outside
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:unk1"),
                    classId = TimelineEntryClass.UnknownValue,
                    eligibility = TimelineEligibility.Movable,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:unk2"),
                    classId = TimelineEntryClass.Unknown("future_class"),
                    eligibility = TimelineEligibility.Movable,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )

        // Position outside -> Outside
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:sup1"),
                    classId = TimelineEntryClass.Supervision,
                    eligibility = TimelineEligibility.Movable,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )

        // Missing anchor locator -> Outside
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:noanchor"),
                    classId = TimelineEntryClass.PatrolFollowup,
                    eligibility = TimelineEligibility.Movable,
                    anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript),
                ),
                policy,
            ).disposition,
        )
    }

    @Test
    fun assistantConversationFoldsOnlyPolicyInsideClassesAndKeepsFailedPendingUnfinishedVisible() {
        val policy = resolveTimelineReadPolicy(snapshot(), compactScopes, historySupportsTimeline = true)!!
        val patrolInput = Item(
            id = "p1", seq = 1, role = "user", kind = "text", text = "patrol run",
            source = MessageSource(kind = "patrol", title = "Nightly check"),
        )
        val patrolReply = Item(id = "p2", seq = 2, role = "assistant", kind = "text", text = "all good")
        val supInput = Item(
            id = "s1", seq = 3, role = "user", kind = "text", text = "supervise task",
            source = MessageSource(kind = "supervision", title = "Task watch"),
        )
        val supReply = Item(id = "s2", seq = 4, role = "assistant", kind = "text", text = "checked")
        val failedPatrolInput = Item(
            id = "f1", seq = 5, role = "user", kind = "text", text = "patrol failed",
            source = MessageSource(kind = "patrol", title = "Broken job"),
        )
        val failedPatrolReply = Item(
            id = "f2", seq = 6, role = "assistant", kind = "text",
            text = "API Error: upstream failed", isError = true,
        )
        val pendingPatrolInput = Item(
            id = "w1", seq = 7, role = "user", kind = "text", text = "patrol waiting",
            source = MessageSource(kind = "patrol", title = "Needs approval"),
        )
        val pendingPatrolAsk = Item(
            id = "w2", seq = 8, role = "assistant", kind = "tool_use",
            toolUseId = "ask-1", toolName = "ask_user",
        )
        val items = listOf(
            patrolInput, patrolReply,
            supInput, supReply,
            failedPatrolInput, failedPatrolReply,
            pendingPatrolInput, pendingPatrolAsk,
        )
        val patrolMeta = TimelineEntryMeta(
            id = TimelineEntryID("transcript:round:p1"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 1L, throughSeq = 2L),
        )
        val lines = chatLines(items.map(::LineItem), LineOptions(live = true)).lines
        val projected = AssistantConversation.project(
            lines = lines,
            items = items,
            folding = BackgroundFolding(
                rounds = true,
                unified = true,
                active = ActivePendingSignals(activeToolUseIds = setOf("ask-1")),
                timelinePolicy = policy,
                timelineEntries = listOf(patrolMeta),
            ),
            inline = true,
            supervisingConversation = true,
        )
        // Patrol round folded into BackgroundRound; supervision (position=outside), failed patrol, and live/pending
        // patrol all remain directly visible in foreground.
        assertTrue(projected.foreground.any { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("p1") })
        assertTrue(projected.foreground.any { it is ChatLine.Row && it.id == "s1" })
        assertTrue(projected.foreground.any { it is ChatLine.Row && it.id == "f1" })
        assertTrue(projected.foreground.any { it is ChatLine.Row && it.id == "w1" })
        assertTrue(projected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("s1") })
        assertTrue(projected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("f1") })
        assertTrue(projected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("w1") })
    }

    @Test
    fun lockedOutsideTimelineMetadataOverridesClientFolding() {
        val policy = resolveTimelineReadPolicy(snapshot(), compactScopes, historySupportsTimeline = true)!!
        val patrolInput = Item(
            id = "p1", seq = 10, role = "user", kind = "text", text = "patrol run",
            source = MessageSource(kind = "patrol", title = "Nightly check"),
        )
        val patrolReply = Item(id = "p2", seq = 11, role = "assistant", kind = "text", text = "all good")
        val lockedMeta = TimelineEntryMeta(
            id = TimelineEntryID("transcript:round:p1"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.LockedOutside,
            lockReason = TimelineLockReason.Unconfirmed,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 10L, throughSeq = 11L),
        )
        val items = listOf(patrolInput, patrolReply)
        val projected = AssistantConversation.project(
            lines = chatLines(items.map(::LineItem), LineOptions(live = false)).lines,
            items = items,
            folding = BackgroundFolding(
                rounds = true,
                unified = true,
                timelinePolicy = policy,
                timelineEntries = listOf(lockedMeta),
            ),
            inline = true,
            supervisingConversation = true,
        )
        assertTrue(projected.foreground.any { it is ChatLine.Row && it.id == "p1" })
        assertTrue(projected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("p1") })
    }

    @Test
    fun missingTimelineMetadataKeepsTruncatedLiveAndCacheRestoredRoundsVisible() {
        val policy = resolveTimelineReadPolicy(snapshot(), compactScopes, historySupportsTimeline = true)!!
        // 1. Truncated final round: round 1 has complete Movable metadata (folds), while final round 2 has no
        // metadata (server withheld because it could not prove a stable complete range) and MUST remain visible.
        val completeInput = Item(
            id = "p1", seq = 10, role = "user", kind = "text", text = "patrol complete",
            source = MessageSource(kind = "patrol", title = "Nightly check"),
        )
        val completeReply = Item(id = "p2", seq = 11, role = "assistant", kind = "text", text = "all good")
        val truncatedInput = Item(
            id = "p3", seq = 12, role = "user", kind = "text", text = "patrol truncated",
            source = MessageSource(kind = "patrol", title = "Tail check"),
        )
        val truncatedReply = Item(id = "p4", seq = 13, role = "assistant", kind = "text", text = "partial")
        val completeMeta = TimelineEntryMeta(
            id = TimelineEntryID("transcript:round:p1"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 10L, throughSeq = 11L),
        )
        val truncatedItems = listOf(completeInput, completeReply, truncatedInput, truncatedReply)
        val truncatedProjected = AssistantConversation.project(
            lines = chatLines(truncatedItems.map(::LineItem), LineOptions(live = false)).lines,
            items = truncatedItems,
            folding = BackgroundFolding(
                rounds = true,
                unified = true,
                timelinePolicy = policy,
                timelineEntries = listOf(completeMeta),
            ),
            inline = true,
            supervisingConversation = true,
        )
        assertTrue(truncatedProjected.foreground.any { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("p1") })
        assertTrue(truncatedProjected.foreground.any { it is ChatLine.Row && it.id == "p3" })
        assertTrue(truncatedProjected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("p3") })

        // 2. Live incremental round (arrived via after_seq without timeline_entries) stays visible.
        val incrementalInput = Item(
            id = "inc1", seq = 20, role = "user", kind = "text", text = "patrol increment",
            source = MessageSource(kind = "patrol", title = "Live update"),
        )
        val incrementalReply = Item(id = "inc2", seq = 21, role = "assistant", kind = "text", text = "done")
        val incItems = listOf(completeInput, completeReply, incrementalInput, incrementalReply)
        val incProjected = AssistantConversation.project(
            lines = chatLines(incItems.map(::LineItem), LineOptions(live = false)).lines,
            items = incItems,
            folding = BackgroundFolding(
                rounds = true,
                unified = true,
                timelinePolicy = policy,
                timelineEntries = listOf(completeMeta),
            ),
            inline = true,
            supervisingConversation = true,
        )
        assertTrue(incProjected.foreground.any { it is ChatLine.Row && it.id == "inc1" })
        assertTrue(incProjected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("inc1") })

        // 3. Cache-restored snapshot (empty timelineEntries) keeps all rounds visible until server metadata arrives.
        val cachedProjected = AssistantConversation.project(
            lines = chatLines(listOf(completeInput, completeReply).map(::LineItem), LineOptions(live = false)).lines,
            items = listOf(completeInput, completeReply),
            folding = BackgroundFolding(
                rounds = true,
                unified = true,
                timelinePolicy = policy,
                timelineEntries = emptyList(),
            ),
            inline = true,
            supervisingConversation = true,
        )
        assertTrue(cachedProjected.foreground.any { it is ChatLine.Row && it.id == "p1" })
        assertTrue(cachedProjected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("p1") })
    }

    @Test
    fun indexedTimelineMetadataMatchesByRoundIdSeqIdAndTranscriptAnchor() {
        val policy = resolveTimelineReadPolicy(snapshot(), compactScopes, historySupportsTimeline = true)!!
        val r1In = Item("r1", 10, role = "user", kind = "text", text = "one", source = MessageSource(kind = "patrol"))
        val r1Out = Item("r1-a", 11, role = "assistant", kind = "text", text = "ok")
        val r2In = Item("r2", 20, role = "user", kind = "text", text = "two", source = MessageSource(kind = "patrol"))
        val r2Out = Item("r2-a", 21, role = "assistant", kind = "text", text = "ok")
        val r3In = Item("r3", 30, role = "user", kind = "text", text = "three", source = MessageSource(kind = "patrol"))
        val r3Out = Item("r3-a", 31, role = "assistant", kind = "text", text = "ok")
        val r4In = Item("r4", 40, role = "user", kind = "text", text = "four", source = MessageSource(kind = "patrol"))
        val r4Out = Item("r4-a", 41, role = "assistant", kind = "text", text = "ok")

        val metaById = TimelineEntryMeta(
            id = TimelineEntryID("transcript:round:r1"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 10L, throughSeq = 11L),
        )
        val metaBySeqId = TimelineEntryMeta(
            id = TimelineEntryID("transcript:round:seq:20"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 20L, throughSeq = 21L),
        )
        val metaByAnchorSeq = TimelineEntryMeta(
            id = TimelineEntryID("custom:entry:30"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 30L, throughSeq = 31L),
        )
        // Earliest matching metadata wins when both anchor.seq and round id exist (matching firstOrNull semantics).
        val r4LockedFirst = TimelineEntryMeta(
            id = TimelineEntryID("custom:first:40"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.LockedOutside,
            lockReason = TimelineLockReason.Unconfirmed,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 40L, throughSeq = 41L),
        )
        val r4MovableSecond = TimelineEntryMeta(
            id = TimelineEntryID("transcript:round:r4"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 40L, throughSeq = 41L),
        )
        val items = listOf(r1In, r1Out, r2In, r2Out, r3In, r3Out, r4In, r4Out)
        val projected = AssistantConversation.project(
            lines = chatLines(items.map(::LineItem), LineOptions(live = false)).lines,
            items = items,
            folding = BackgroundFolding(
                rounds = true,
                unified = true,
                timelinePolicy = policy,
                timelineEntries = listOf(metaById, metaBySeqId, metaByAnchorSeq, r4LockedFirst, r4MovableSecond),
            ),
            inline = true,
            supervisingConversation = true,
        )
        val foldedRoundIds = projected.foreground
            .filterIsInstance<ChatLine.Extra>()
            .mapNotNull { it.payload as? UnifiedBackgroundGroup }
            .flatMap { it.members }
            .filterIsInstance<UnifiedFoldMember.Round>()
            .map { it.round.id }
        assertEquals(
            listOf(BackgroundFolding.lineId("r1"), BackgroundFolding.lineId("r2"), BackgroundFolding.lineId("r3")),
            foldedRoundIds,
        )
        assertTrue(projected.foreground.none { it is ChatLine.Row && it.id in setOf("r1", "r2", "r3") })
        assertTrue(projected.foreground.any { it is ChatLine.Row && it.id == "r4" })
        assertTrue(projected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("r4") })
    }

    @Test
    fun mainAndDirectionConversationsQualifyWhileSideConversationsDoNot() {
        val leaders = setOf("dir-1", "dir-2")
        assertTrue(BackgroundFolding.supervisesConversation("main-chat", main = "main-chat", leaders = leaders))
        assertTrue(BackgroundFolding.supervisesConversation("dir-1", main = "main-chat", leaders = leaders))
        assertFalse(BackgroundFolding.supervisesConversation("side-chat", main = "main-chat", leaders = leaders))
    }
}
