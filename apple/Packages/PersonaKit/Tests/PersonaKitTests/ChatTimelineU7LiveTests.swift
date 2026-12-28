import Foundation
import Testing
@testable import PersonaKit

/// Live Apple chat timeline convergence (`U7.LiveTimeline`): chronological cards, missing-anchor hold, anchor resolution,
/// settled fallback and error reveal, clear_floor_seq inclusive mapping, branch rewind defer/promote across pagination,
/// scope switches and before-clear, chained rewind proof invalidation and out-of-order convergence.
struct ChatTimelineU7LiveTests {
    private func item(
        _ id: String, _ role: U7.Role, turn: Int64, causalSeq: Int64? = nil, turnID: String? = nil, ns: Int64
    ) -> U7.Item {
        U7.Item(id: id, role: role, turn: turn, causalSeq: causalSeq, turnID: turnID, atNs: ns, atMs: ns / 1_000_000)
    }

    private func card(
        _ id: String, causalSeq: Int64? = nil, epoch: Int64? = 1, turnID: String? = nil,
        after: String? = nil, ns: Int64
    ) -> U7.FeedCard {
        U7.FeedCard(
            id: id, kind: "card", causalSeq: causalSeq, causalEpoch: epoch,
            turnID: turnID, afterItemID: after, atNs: ns, atMs: ns / 1_000_000
        )
    }

    private func entries(_ items: [U7.Item], lineIDs: [String: String]? = nil) -> [U7.ProjectedEntry] {
        items.map { item in
            U7.ProjectedEntry(
                id: lineIDs?[item.id] ?? item.id, role: item.role, turn: item.turn, causalSeq: item.causalSeq,
                atNs: item.atNs, atMs: item.atMs,
                anchors: [U7.Anchor(id: item.id, causalSeq: U7.itemCausalSeq(item))]
            )
        }
    }

    // MARK: - Chronological cards, missing-anchor hold and settled fallback

    @Test func liveTimelineHoldsCardsUntilAnchorVisibleOrSettledError() {
        let timeline = U7.LiveTimeline(conversation: "conv-hold")
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, ns: 1_000_000_000)
        let a1 = item("a1", .assistant, turn: 1, causalSeq: 1, ns: 1_100_000_000)
        let u2 = item("u2", .user, turn: 2, causalSeq: 2, ns: 2_000_000_000)
        let a2 = item("a2", .assistant, turn: 2, causalSeq: 2, ns: 2_100_000_000)
        let anchored = card("f-anchor", causalSeq: 77, turnID: "u2", after: "u2", ns: 2_200_000_000)
        let unanchored = card("f-unanchored", causalSeq: 78, turnID: nil, after: nil, ns: 3_000_000_000)

        // Only the explicit anchor waits for u2.
        let live = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1]), cards: [anchored, unanchored], transcriptItems: [u1, a1],
            settled: false, error: false, hasMore: false
        ))
        #expect(live.causalActive)
        #expect(live.order == ["u1", "a1", "f-unanchored"])
        #expect(live.held == ["f-anchor"])
        #expect(Set(live.order).isDisjoint(with: Set(live.held)))

        // The missing anchor may still arrive on an older page.
        let settledPending = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1]), cards: [anchored, unanchored], transcriptItems: [u1, a1],
            settled: true, error: false, hasMore: true
        ))
        #expect(settledPending.order == ["u1", "a1", "f-unanchored"])
        #expect(settledPending.held == ["f-anchor"])
        #expect(settledPending.settled.isEmpty)
        #expect(timeline.settledFallbackIDs.isEmpty)
        #expect(!settledPending.order.contains("f-anchor"))
        #expect(settledPending.order.firstIndex(of: "u1")! < settledPending.order.firstIndex(of: "f-unanchored")!)

        // The anchor page arrives: the anchored card resolves automatically and sorts after the turn's item.
        let resolved = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1, u2, a2]), cards: [anchored, unanchored],
            transcriptItems: [u1, a1, u2, a2], settled: true, error: false, hasMore: false
        ))
        #expect(resolved.order == ["u1", "a1", "u2", "a2", "f-anchor", "f-unanchored"])
        #expect(resolved.resolved.contains("f-anchor"))
        #expect(resolved.held.isEmpty)

        // Error reveal: a missing-anchor card settles even with older history pending, after the known user item.
        let errorTimeline = U7.LiveTimeline(conversation: "conv-error")
        let errorReveal = errorTimeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1]), cards: [anchored], transcriptItems: [u1, a1],
            settled: true, error: true, hasMore: true
        ))
        #expect(errorReveal.order == ["u1", "a1", "f-anchor"])
        #expect(errorReveal.settled.contains("f-anchor"))
        #expect(errorReveal.order.firstIndex(of: "u1")! < errorReveal.order.firstIndex(of: "f-anchor")!)

        // Legacy hub without causal fields fabricates no anchors: cards keep the wall-clock fallback order.
        let legacyTimeline = U7.LiveTimeline(conversation: "conv-legacy")
        let legacyCard = card("legacy-1", causalSeq: nil, epoch: nil, turnID: nil, after: nil, ns: 500_000_000)
        let legacy = legacyTimeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [legacyCard], transcriptItems: [u1], settled: false
        ))
        #expect(!legacy.causalActive)
        #expect(legacy.order == ["legacy-1", "u1"])
        #expect(legacy.held.isEmpty)
    }

    // MARK: - Clear floor mapping

    @Test func onlyMissingAnchorsPersistAndChangingToChronologicalDropsFallback() {
        let timeline = U7.LiveTimeline(conversation: "changed-anchor")
        let first = item("first", .user, turn: 1, ns: 100)
        let next = item("next", .user, turn: 2, ns: 200)
        let missing = card("missing", causalSeq: 8, after: "absent", ns: 120)
        let free = card("free", causalSeq: 9, after: "", ns: 130)
        let idle = timeline.project(.init(entries: entries([first]), cards: [missing, free], transcriptItems: [first], settled: true))
        #expect(idle.order == ["first", "missing", "free"])
        #expect(timeline.settledFallbackIDs == ["missing"])
        let items = [first, next]
        var input = U7.LiveProjectInput(entries: entries(items), cards: [missing, free], transcriptItems: items)
        let working = timeline.project(input)
        #expect(working.order == ["first", "free", "next", "missing"])
        #expect(working.settled == ["missing"])
        input.cards[0].afterItemID = nil
        let changed = timeline.project(input)
        #expect(changed.order == ["first", "missing", "free", "next"])
        #expect(changed.held.isEmpty && changed.settled.isEmpty)
        #expect(timeline.settledFallbackIDs.isEmpty)
    }

    @Test func chronologicalWindowRespectsProcessEndsAndBoundsSkewByNextInput() {
        let timeline = U7.LiveTimeline(conversation: "mixed-window")
        let items = [item("first", .user, turn: 1, ns: 100), item("reply", .assistant, turn: 1, ns: 150),
                     item("second", .user, turn: 2, ns: 200)]
        let cards = [
            card("after", causalSeq: 7, ns: 210), card("old", causalSeq: 1, ns: 50),
            card("edge", causalSeq: 2, ns: 100), card("record", causalSeq: 3, ns: 120),
            card("task", causalSeq: 4, ns: 130), card("anchor", causalSeq: 5, after: "first", ns: 300),
            card("tie", causalSeq: 6, ns: 200), card("held", causalSeq: 8, after: "unknown", ns: 90),
        ]
        var input = U7.LiveProjectInput(entries: entries(items), cards: cards, transcriptItems: items, hasMore: true)
        input.earliest = items[0].timestamp
        input.processEnds = ["reply": items[1].timestamp]
        input.processRecords = ["record"]
        let partial = timeline.project(input)
        #expect(partial.order == ["first", "edge", "record", "reply", "task", "anchor", "second", "tie", "after"])
        #expect(partial.held == ["held"])
        input.earliest = nil
        input.processEnds = [:]
        let full = timeline.project(input)
        #expect(full.order == ["old", "first", "reply", "edge", "record", "task", "anchor", "second", "tie", "after"])
        #expect(full.held == ["held"])
    }

    @Test func stampedOnlyFeedAdvancesFenceWithoutAnyTranscript() {
        let timeline = U7.LiveTimeline(conversation: "empty-direction")
        let old = card("old", causalSeq: 11, epoch: 3, ns: 900)
        let initial = timeline.project(.init(cards: [old]))
        #expect(initial.causalActive && initial.order == ["old"])
        timeline.recordClearBoundary(clearFloorSeq: 100, clearFloorAtNs: 500)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 4, clearBeforeSeq: 11))
        let fresh = card("fresh", causalSeq: 12, epoch: 4, ns: 400)
        let legacy = card("legacy", epoch: nil, ns: 500)
        let newer = card("newer", epoch: nil, ns: 501)
        for settled in [false, true] {
            let result = timeline.project(.init(cards: [old, fresh, legacy, newer], settled: settled))
            #expect(result.order == ["fresh", "newer"])
            #expect(result.held.isEmpty && result.settled.isEmpty && result.clipped.isEmpty)
            #expect(timeline.settledFallbackIDs.isEmpty)
        }
        let history = timeline.project(.init(cards: [old, legacy], beforeClear: true))
        #expect(history.order == ["legacy", "old"])
    }

    @Test func chronologicalRewindRetiresByTurnButKeepsExplicitReplacement() {
        let timeline = U7.LiveTimeline(conversation: "turn-replacement")
        let first = item("first", .user, turn: 1, turnID: "kept", ns: 100)
        let next = item("next", .user, turn: 2, turnID: "removed", ns: 200)
        let old = card("old", causalSeq: 2, turnID: "removed", ns: 220)
        let replacement = card("replacement", causalSeq: 3, epoch: 2, turnID: "removed", ns: 230)
        timeline.syncTranscript([first, next])
        timeline.syncFeed([old])
        timeline.applyBranchRewind(toTurn: 1, replacementCards: [replacement])
        let result = timeline.project(.init(entries: entries([first]), cards: [old, replacement], transcriptItems: [first]))
        #expect(timeline.cardIsRetiredByActiveRewind(old))
        #expect(!timeline.cardIsRetiredByActiveRewind(replacement))
        #expect(result.order == ["first", "replacement"])
        #expect(result.held.isEmpty && result.settled.isEmpty)
    }

    @Test func liveClearFloorUsesInclusiveWireMappingAndClearsRewindState() {
        let timeline = U7.LiveTimeline(conversation: "conv-floor")
        let items = [
            item("u1", .user, turn: 1, causalSeq: 1, ns: 1_000_000_000),
            item("u2", .user, turn: 2, causalSeq: 2, ns: 2_000_000_000),
            item("u3", .user, turn: 3, causalSeq: 3, ns: 3_000_000_000),
        ]
        let cards = [
            card("c1", causalSeq: 1, epoch: 1, turnID: "u1", after: "u1", ns: 1_100),
            card("c2", causalSeq: 2, epoch: 2, turnID: "u2", after: "u2", ns: 2_100),
            card("c-anchor-clip", causalSeq: 99, epoch: 2, turnID: "u2", after: "u2", ns: 2_200),
            card("c-odd", causalSeq: 1, epoch: 2, turnID: "u3", after: "u3", ns: 3_100),
        ]
        #expect(timeline.inclusiveClearFloor == 0)
        timeline.recordClearFloorSeq(1)
        #expect(timeline.wireClearFloorSeq == 1)
        #expect(timeline.inclusiveClearFloor == 2)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 0))
        let first = timeline.project(U7.LiveProjectInput(
            entries: entries(items), cards: cards, transcriptItems: items, settled: true
        ))
        #expect(first.causalActive)
        #expect(first.order == ["u2", "c2", "c-anchor-clip", "u3", "c-odd"])
        #expect(!first.order.contains("u1"))
        #expect(!first.order.contains("c1"), "pre-clear epoch rows stay behind the feed clear fence")
        #expect(first.order.contains("c-anchor-clip"))
        #expect(first.order.contains("c-odd"), "own low feed causal_seq never overrides a visible anchor")

        // A stale lower clear_floor_seq never retreats the floor.
        timeline.recordClearFloorSeq(0)
        #expect(timeline.inclusiveClearFloor == 2)

        // Advancing the wire floor clears the superseded rewind/deferred/settled fallback state (inclusive + 1).
        timeline.recordClearFloorSeq(2)
        #expect(timeline.inclusiveClearFloor == 3)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 3, clearBeforeSeq: 99))
        let postSecond = card("c-odd2", causalSeq: 100, epoch: 3, turnID: "u3", after: "u3", ns: 3_200)
        let second = timeline.project(U7.LiveProjectInput(
            entries: entries(items), cards: cards + [postSecond], transcriptItems: items, settled: true
        ))
        #expect(second.order == ["u3", "c-odd2"])
        #expect(!second.order.contains("c-odd"), "an advancing clear fence drops the prior generation")
        #expect(timeline.deferredCardIDs.isEmpty)
        #expect(timeline.rewindContext == nil)
        #expect(U7.clearFloorInclusive(2) == 3)
        #expect(U7.clearFloorInclusive(nil) == 0)
    }

    // MARK: - Branch rewind, pagination, scope switch and before-clear

    @Test func liveBranchRewindDefersThenPromotesAcrossPaginationScopeAndBeforeClear() {
        let timeline = U7.LiveTimeline(conversation: "conv-rewind")
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let u4 = item("u4", .user, turn: 4, causalSeq: 4, turnID: "turn-4", ns: 4_000_000_000)
        let u2 = item("u2", .user, turn: 2, causalSeq: 2, turnID: "turn-2", ns: 2_000_000_000)
        let keepCard = card("c-keep", causalSeq: 44, turnID: "turn-1", after: "u1", ns: 1_100)
        let tailCard = card("c-tail", causalSeq: 1, turnID: "turn-4", after: "u4", ns: 4_100)
        let olderCard = card("c-older", causalSeq: 45, turnID: "turn-2", after: "u2", ns: 2_100)

        // Initial projection loads the tail cards and resolves the visible anchor only.
        let before = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, u4]), cards: [keepCard, tailCard], transcriptItems: [u1, u4], settled: true
        ))
        #expect(before.order == ["u1", "c-keep", "u4", "c-tail"])

        // Authoritative rewrite to turn 1 retracts u4: c-tail retires; c-older (anchor not loaded) defers.
        timeline.syncTranscript([u1, u4], earlierHistoryPending: true)
        timeline.syncFeed([keepCard, tailCard])
        timeline.applyBranchRewind(toTurn: 1, earlierHistoryPending: true)
        #expect(timeline.retiredCardIDs.contains("c-tail"))
        let after = timeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [keepCard, tailCard, olderCard], transcriptItems: [u1],
            settled: true, earlierHistoryPending: true
        ))
        #expect(after.order == ["u1", "c-keep"])
        #expect(after.deferred == ["c-older"])
        #expect(after.held.contains("c-older"))
        #expect(!after.order.contains("c-tail"))
        #expect(!after.order.contains("c-older"))

        // A stale feed page replay cannot resurrect the retired card.
        let stale = timeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [tailCard, keepCard, olderCard], transcriptItems: [u1],
            settled: true, earlierHistoryPending: true
        ))
        #expect(!stale.order.contains("c-tail"))
        #expect(!stale.held.contains("c-tail"))
        #expect(!stale.deferred.contains("c-tail"))

        // Prepending the older transcript page that holds u2 reconciles the window and promotes c-older.
        let prepended = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, u2]), cards: [keepCard, tailCard, olderCard],
            transcriptItems: [u1, u2], settled: true, earlierHistoryPending: false
        ))
        #expect(prepended.order == ["u1", "c-keep", "u2", "c-older"])
        #expect(prepended.resolved.contains("c-older"))
        #expect(prepended.deferred.isEmpty)
        #expect(!prepended.order.contains("c-tail"))

        // Conversation/scope switch reconciles deferred cards against the already-loaded snapshot.
        let scopeTimeline = U7.LiveTimeline(conversation: "conv-scope")
        scopeTimeline.syncTranscript([u1], earlierHistoryPending: true)
        scopeTimeline.syncFeed([keepCard, olderCard])
        scopeTimeline.applyBranchRewind(toTurn: 1, earlierHistoryPending: true)
        let deferredScope = scopeTimeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [keepCard, olderCard], transcriptItems: [u1],
            settled: true, earlierHistoryPending: true
        ))
        #expect(deferredScope.deferred == ["c-older"])
        let switched = scopeTimeline.project(U7.LiveProjectInput(
            entries: entries([u1, u2]), cards: [keepCard, olderCard], transcriptItems: [u1, u2],
            settled: true, earlierHistoryPending: false
        ))
        #expect(switched.order == ["u1", "c-keep", "u2", "c-older"])
        #expect(switched.deferred.isEmpty)

        // Before-clear view keeps the deferred buffer untouched while older items load, then reconciles on leave.
        let clearTimeline = U7.LiveTimeline(conversation: "conv-before-clear")
        clearTimeline.syncTranscript([u1], earlierHistoryPending: true)
        clearTimeline.syncFeed([keepCard, olderCard])
        clearTimeline.applyBranchRewind(toTurn: 1, earlierHistoryPending: true)
        let beforeClear = clearTimeline.project(U7.LiveProjectInput(
            entries: entries([u1, u2]), cards: [keepCard, olderCard], transcriptItems: [u1, u2],
            settled: true, beforeClear: true, earlierHistoryPending: true
        ))
        #expect(beforeClear.order.contains("c-older"), "pre-clear view renders older anchored cards transiently")
        #expect(clearTimeline.deferredCardIDs == ["c-older"], "before-clear loading does not promote deferred cards")
        let afterLeave = clearTimeline.project(U7.LiveProjectInput(
            entries: entries([u1, u2]), cards: [keepCard, olderCard], transcriptItems: [u1, u2],
            settled: true, beforeClear: false, earlierHistoryPending: false
        ))
        #expect(afterLeave.order == ["u1", "c-keep", "u2", "c-older"])
        #expect(afterLeave.deferred.isEmpty)
    }

    @Test func liveChainedRewindInvalidatesStaleSurvivingProof() {
        let timeline = U7.LiveTimeline(conversation: "conv-chained", anchorLimit: 3)
        let uS = item("u-s", .user, turn: 2, causalSeq: 2, turnID: "turn-s", ns: 2_000_000_000)
        let turnT = item("turn-t", .user, turn: 3, causalSeq: 3, turnID: "turn-t", ns: 3_000_000_000)
        let uTail = item("u-tail", .user, turn: 4, causalSeq: 4, turnID: "turn-tail", ns: 4_000_000_000)
        timeline.syncTranscript([uS, turnT, uTail], earlierHistoryPending: true)
        timeline.applyBranchRewind(toTurn: 3, earlierHistoryPending: true)
        #expect(timeline.rewindContext?.survivingTurnIDs.contains("turn-t") == true)

        // Queue three node-log items while disconnected; chained rewrite 2 retracts them and turn-t, overflowing.
        timeline.syncTranscript([uS, turnT], earlierHistoryPending: true)
        for index in 1...3 {
            let turn = Int64(4 + index)
            timeline.syncTranscript(
                timeline.transcriptItems + [item(
                    "u-z\(index)", .user, turn: turn, causalSeq: turn, turnID: "turn-z\(index)",
                    ns: turn * 1_000_000_000
                )],
                earlierHistoryPending: true
            )
        }
        // The live transcript snapshot after rewrite 1 holds turn-t; rewrite 2 retracts it and the queued items.
        let snapshot = timeline.transcriptItems
        timeline.applyBranchRewind(toTurn: 2, earlierHistoryPending: true)
        #expect(snapshot.count >= 2)
        let rewind = timeline.rewindContext
        #expect(rewind != nil)
        #expect(rewind?.survivingTurnIDs.contains("turn-t") != true)
        #expect(rewind?.removedTurnIDsTruncated == true || rewind?.removedItemIDsTruncated == true)
        #expect((rewind?.removedTurnIDs.count ?? 0) <= 3)
        #expect((rewind?.survivingTurnIDs.count ?? 0) <= 3)

        let staleCard = card("c-stale-turn", causalSeq: 1, turnID: "turn-t", after: nil, ns: 900)
        let unknownCard = card("c-unknown", causalSeq: 2, turnID: "turn-unknown", after: nil, ns: 950)
        let olderCard = card("c-older", causalSeq: 3, turnID: "turn-older-alive", after: nil, ns: 1_500)
        let survivorCard = card("c-survivor", causalSeq: 4, turnID: "turn-s", after: nil, ns: 2_100)
        let pending = timeline.project(U7.LiveProjectInput(
            entries: entries([uS]), cards: [staleCard, unknownCard, olderCard, survivorCard],
            transcriptItems: timeline.rewindContext?.visibleItemIDs.compactMap { id in
                timeline.transcriptItems.first { $0.id == id }
            } ?? [uS],
            settled: true, earlierHistoryPending: true
        ))
        #expect(pending.deferred.contains("c-stale-turn"))
        #expect(pending.deferred.contains("c-unknown"))
        #expect(!pending.order.contains("c-stale-turn"))
        #expect(pending.order.contains("c-survivor"), "a genuinely surviving turn-only card keeps immediately")

        // Older page proves turn-older-alive; stale and unknown cards retire once history is complete.
        let uOld = item("u-old", .user, turn: 1, causalSeq: 1, turnID: "turn-older-alive", ns: 1_000_000_000)
        let complete = timeline.project(U7.LiveProjectInput(
            entries: entries([uOld, uS]), cards: [staleCard, unknownCard, olderCard, survivorCard],
            transcriptItems: [uOld, uS], settled: true, earlierHistoryPending: false
        ))
        #expect(complete.deferred.isEmpty)
        #expect(!complete.order.contains("c-stale-turn"))
        #expect(!complete.order.contains("c-unknown"))
        #expect(complete.order.contains("c-older"))
        #expect(complete.order.contains("c-survivor"))
        // A later stale page replay cannot resurrect them.
        let replay = timeline.project(U7.LiveProjectInput(
            entries: entries([uOld, uS]), cards: [staleCard, unknownCard, olderCard, survivorCard],
            transcriptItems: [uOld, uS], settled: true, earlierHistoryPending: false
        ))
        #expect(!replay.order.contains("c-stale-turn"))
        #expect(!replay.deferred.contains("c-stale-turn"))
    }

    // MARK: - Out-of-order convergence property

    @Test func liveTimelineConvergesUnderOutOfOrderChunks() {
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, ns: 1_000_000_000)
        let a1 = item("a1", .assistant, turn: 1, causalSeq: 1, ns: 1_100_000_000)
        let u2 = item("u2", .user, turn: 2, causalSeq: 2, ns: 2_000_000_000)
        let a2 = item("a2", .assistant, turn: 2, causalSeq: 2, ns: 2_100_000_000)
        let u3 = item("u3", .user, turn: 3, causalSeq: 3, ns: 3_000_000_000)
        let a3 = item("a3", .assistant, turn: 3, causalSeq: 3, ns: 3_100_000_000)
        let cards = [
            card("c1", causalSeq: 44, turnID: "u1", after: "u1", ns: 1_200_000_000),
            card("c2", causalSeq: 45, turnID: "a2", after: "a2", ns: 2_200_000_000),
            card("c3", causalSeq: 46, turnID: "u3", after: "u3", ns: 3_200_000_000),
            card("c4", causalSeq: 47, turnID: nil, after: nil, ns: 4_000_000_000),
        ]
        let canonical = U7.LiveTimeline(conversation: "conv-canonical")
        let canonicalResult = canonical.project(U7.LiveProjectInput(
            entries: entries([u1, a1, u2, a2, u3, a3]), cards: cards,
            transcriptItems: [u1, a1, u2, a2, u3, a3], settled: true, earlierHistoryPending: false
        ))
        #expect(canonicalResult.order == ["u1", "a1", "c1", "u2", "a2", "c2", "u3", "a3", "c3", "c4"])

        let chunks: [[U7.Item]] = [
            [u3, a3],
            [u1, a1],
            [u2, a2],
        ]
        for permutation in [[0, 1, 2], [2, 0, 1], [1, 2, 0], [2, 1, 0]] {
            let timeline = U7.LiveTimeline(conversation: "conv-shuffled")
            var loaded: [U7.Item] = []
            for chunkIndex in permutation {
                loaded = chunks[chunkIndex] + loaded
                let result = timeline.project(U7.LiveProjectInput(
                    entries: entries(loaded), cards: cards, transcriptItems: loaded,
                    settled: true, hasMore: true, earlierHistoryPending: true
                ))
                for id in result.order where id.hasPrefix("c") {
                    guard let c = cards.first(where: { $0.id == id }), let anchor = c.afterItemID else { continue }
                    #expect(result.order.contains(anchor), "card \(id) rendered before its anchor \(anchor)")
                }
                #expect(Set(result.held).isDisjoint(with: Set(result.order)))
            }
            let final = timeline.project(U7.LiveProjectInput(
                entries: entries(loaded), cards: cards, transcriptItems: loaded,
                settled: true, earlierHistoryPending: false
            ))
            #expect(final.order == canonicalResult.order, "permutation \(permutation) diverged")
            #expect(final.held.isEmpty)
        }
    }

    @Test func liveFeedClearFenceDropsReplayedPreClearCardsInDefaultReads() {
        let timeline = U7.LiveTimeline(conversation: "conv-fence")
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let u2 = item("u2", .user, turn: 101, causalSeq: 101, turnID: "turn-2", ns: 5_000_000_000)
        let preUnanchored = card("pre-unanchored", causalSeq: 11, epoch: 1, turnID: nil, after: nil, ns: 9_000_000_000)
        let preAnchored = card("pre-anchored", causalSeq: 12, epoch: 1, turnID: "turn-1", after: "u1", ns: 9_000_000_000)
        let before = timeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [preUnanchored, preAnchored], transcriptItems: [u1], settled: false
        ))
        #expect(before.order == ["u1", "pre-anchored", "pre-unanchored"])
        #expect(before.held.isEmpty)
        timeline.recordClearBoundary(clearFloorSeq: 100, clearFloorAtNs: 4_000_000_000)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 12))
        let postCard = card("post-card", causalSeq: 13, epoch: 2, turnID: "turn-2", after: "u2", ns: 6_000_000_000)
        let staleEpoch = card("stale-epoch", causalSeq: 14, epoch: 1, turnID: nil, after: nil, ns: 9_900_000_000)
        let staleSeq = card("stale-seq", causalSeq: 12, epoch: 2, turnID: "turn-2", after: "old-anchor", ns: 9_900_000_000)
        let defaultRead = timeline.project(U7.LiveProjectInput(
            entries: entries([u2]), cards: [postCard, staleEpoch, staleSeq, preUnanchored, preAnchored],
            transcriptItems: [u2], settled: true, hasMore: false
        ))
        #expect(defaultRead.order == ["u2", "post-card"])
        #expect(!defaultRead.order.contains("stale-epoch"))
        #expect(!defaultRead.order.contains("stale-seq"))
        #expect(!defaultRead.order.contains("pre-unanchored"))
        #expect(!defaultRead.order.contains("pre-anchored"))
        #expect(defaultRead.held.isEmpty)
        #expect(defaultRead.settled.isEmpty)
        let legacy = U7.FeedCard(id: "legacy", kind: "notice", atNs: 500, atMs: 0)
        #expect(U7.cardSurvivesClearFence(legacy, timeline.feedClearFence))

        // The pre-clear history view keeps the earlier cards visible without the default fence.
        let historyRead = timeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [preUnanchored, preAnchored], transcriptItems: [u1],
            settled: true, beforeClear: true, earlierHistoryPending: false
        ))
        #expect(historyRead.order.contains("pre-anchored"))
        #expect(historyRead.order.contains("pre-unanchored"))
        #expect(!historyRead.settled.contains("pre-unanchored"))

        // An empty-store clear aligns its provisional fence upward once to the first post-clear generation.
        let fresh = U7.LiveTimeline(conversation: "conv-fence-align")
        fresh.recordClearFloorSeq(101)
        #expect(fresh.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 0))
        let u3 = item("u3", .user, turn: 102, causalSeq: 102, turnID: "turn-3", ns: 6_000_000_000)
        let epoch3 = card("epoch3", causalSeq: 16, epoch: 3, turnID: nil, after: nil, ns: 6_100_000_000)
        let alignedFirst = fresh.project(U7.LiveProjectInput(
            entries: entries([u3]), cards: [epoch3], transcriptItems: [u3], settled: true
        ))
        #expect(fresh.feedClearFence == U7.FeedClearFence(clearEpoch: 3, clearBeforeSeq: 0))
        #expect(alignedFirst.order == ["u3", "epoch3"])
        let staleEpoch2 = card("stale-epoch2", causalSeq: 10, epoch: 2, turnID: nil, after: nil, ns: 6_200_000_000)
        let aligned = fresh.project(U7.LiveProjectInput(
            entries: entries([u3]), cards: [epoch3, staleEpoch2], transcriptItems: [u3], settled: true
        ))
        #expect(fresh.feedClearFence == U7.FeedClearFence(clearEpoch: 3, clearBeforeSeq: 0))
        #expect(aligned.order == ["u3", "epoch3"])
        #expect(!aligned.order.contains("stale-epoch2"))
    }

    @Test func liveRemoteTailRewriteRetiresRemovedAnchorsAndKeepsSurvivingTurn() {
        let timeline = U7.LiveTimeline(conversation: "conv-remote-rewind")
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let a1 = item("a1", .assistant, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_100_000_000)
        let u2 = item("u2", .user, turn: 2, causalSeq: 2, turnID: "turn-2", ns: 2_000_000_000)
        let a2 = item("a2", .assistant, turn: 2, causalSeq: 2, turnID: "turn-2", ns: 2_100_000_000)
        let u3 = item("u3", .user, turn: 3, causalSeq: 3, turnID: "turn-3", ns: 3_000_000_000)
        let c1 = card("c1", causalSeq: 41, epoch: 1, turnID: "turn-1", after: "u1", ns: 1_200_000_000)
        let c2 = card("c2", causalSeq: 42, epoch: 1, turnID: "turn-2", after: "u2", ns: 2_200_000_000)
        let c2a = card("c2a", causalSeq: 43, epoch: 1, turnID: "turn-2", after: "a2", ns: 2_300_000_000)
        let c3 = card("c3", causalSeq: 44, epoch: 1, turnID: "turn-3", after: "u3", ns: 3_200_000_000)
        let initial = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1, u2, a2, u3]), cards: [c1, c2, c2a, c3],
            transcriptItems: [u1, a1, u2, a2, u3], settled: true
        ))
        #expect(initial.order == ["u1", "a1", "c1", "u2", "a2", "c2", "c2a", "u3", "c3"])
        #expect(timeline.rewindContext == nil)
        // Another client rewinds the loaded tail including a same-turn assistant item while user u2 survives.
        let detected = timeline.syncTranscript([u1, a1, u2], earlierHistoryPending: false)
        #expect(detected)
        #expect(timeline.rewindContext != nil)
        #expect(timeline.retiredCardIDs.contains("c2a"))
        #expect(timeline.retiredCardIDs.contains("c3"))
        #expect(!timeline.retiredCardIDs.contains("c2"))
        let after = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1, u2]), cards: [c1, c2, c2a, c3],
            transcriptItems: [u1, a1, u2], settled: true
        ))
        #expect(after.order == ["u1", "a1", "c1", "u2", "c2"])
        #expect(after.held.isEmpty)
        #expect(after.deferred.isEmpty)
        // A stale replay cannot bring the retired cards back.
        let replay = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1, u2]), cards: [c1, c2, c2a, c3],
            transcriptItems: [u1, a1, u2], settled: true
        ))
        #expect(!replay.order.contains("c2a"))
        #expect(!replay.order.contains("c3"))
    }

    @Test func liveTranscriptSyncDistinguishesPaginationClearAndBeforeClearFromRemoteRewind() {
        let timeline = U7.LiveTimeline(conversation: "conv-remote-distinguish")
        let old = item("old", .user, turn: 1, causalSeq: 1, turnID: "turn-old", ns: 1_000_000_000)
        let live = item("live", .user, turn: 2, causalSeq: 2, turnID: "turn-live", ns: 2_000_000_000)
        #expect(!timeline.syncTranscript([live], earlierHistoryPending: true))
        #expect(timeline.rewindContext == nil)
        // Normal older-page pagination adds a leading item and never records a branch rewrite.
        #expect(!timeline.syncTranscript([old, live], earlierHistoryPending: false))
        #expect(timeline.rewindContext == nil)
        // A leading-slice trim removes only the oldest loaded item, not a tail.
        #expect(!timeline.syncTranscript([live], earlierHistoryPending: false))
        #expect(timeline.rewindContext == nil)
        // Before-clear toggles do not record a branch rewrite.
        #expect(!timeline.syncTranscript([old, live], beforeClear: true, earlierHistoryPending: false))
        #expect(timeline.rewindContext == nil)
        #expect(!timeline.syncTranscript([live], beforeClear: false, earlierHistoryPending: false))
        #expect(timeline.rewindContext == nil)

        let clearTimeline = U7.LiveTimeline(conversation: "conv-clear-distinguish")
        let oldUser = item("old-user", .user, turn: 1, causalSeq: 1, turnID: "turn-old", ns: 1_000_000_000)
        let oldCard = card("old-card", causalSeq: 2, epoch: 1, turnID: "turn-old", after: "old-user", ns: 1_100_000_000)
        _ = clearTimeline.project(U7.LiveProjectInput(
            entries: entries([oldUser]), cards: [oldCard], transcriptItems: [oldUser], settled: true
        ))
        clearTimeline.recordClearBoundary(clearFloorSeq: 10, clearFloorAtNs: 1_500_000_000)
        let newUser = item("new-user", .user, turn: 11, causalSeq: 11, turnID: "turn-new", ns: 2_000_000_000)
        #expect(!clearTimeline.syncTranscript([newUser], earlierHistoryPending: false))
        #expect(clearTimeline.rewindContext == nil)
        #expect(clearTimeline.retiredCardIDs.isEmpty)
        let clearedRead = clearTimeline.project(U7.LiveProjectInput(
            entries: entries([newUser]), cards: [oldCard], transcriptItems: [newUser], settled: true
        ))
        #expect(clearedRead.order == ["new-user"])

        // A frozen leading-slice projection never records a remote rewrite while the real live tail is withheld.
        let frozenProjectionTimeline = U7.LiveTimeline(conversation: "conv-frozen-slice")
        let f1 = item("f1", .user, turn: 1, causalSeq: 1, ns: 1_000_000_000)
        let f2 = item("f2", .assistant, turn: 1, causalSeq: 1, ns: 1_100_000_000)
        _ = frozenProjectionTimeline.syncTranscript([f1])
        #expect(!frozenProjectionTimeline.syncTranscript([f1, f2], earlierHistoryPending: false, allowsRemoteRewind: false))
        #expect(frozenProjectionTimeline.rewindContext == nil)
    }

    @Test func rewindEvidenceKeepsSurvivingUserTurnForSameTurnAssistantAndToolItems() {
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let a1 = item("a1", .assistant, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_100_000_000)
        let u2 = item("u2", .user, turn: 2, causalSeq: 2, turnID: "turn-2", ns: 2_000_000_000)
        let tool2 = item("tool2", .assistant, turn: 2, causalSeq: 2, turnID: "turn-2", ns: 2_050_000_000)
        let a2 = item("a2", .assistant, turn: 2, causalSeq: 2, turnID: "turn-2", ns: 2_100_000_000)
        let u3 = item("u3", .user, turn: 3, causalSeq: 3, turnID: "turn-3", ns: 3_000_000_000)
        let evidence = U7.rewindEvidence(previous: [u1, a1, u2, tool2, a2, u3], current: [u1, a1, u2])
        #expect(evidence.toTurn == 2)
        #expect(evidence.removedItemIDs == ["tool2", "a2", "u3"])
        #expect(!evidence.removedTurnIDs.contains("turn-2"))
        #expect(evidence.removedTurnIDs.contains("turn-3"))
        #expect(evidence.visibleItemIDs == ["u1", "a1", "u2"])
        #expect(evidence.survivingTurnIDs.contains("turn-2"))
        #expect(evidence.anchorCausalSeqs["u2"] == 2)

        let timeline = U7.LiveTimeline(conversation: "conv-local-evidence")
        let keepUser = card("keep-user", causalSeq: 41, epoch: 1, turnID: "turn-2", after: "u2", ns: 2_200_000_000)
        let retireTool = card("retire-tool", causalSeq: 42, epoch: 1, turnID: "turn-2", after: "tool2", ns: 2_250_000_000)
        let retireLater = card("retire-later", causalSeq: 43, epoch: 1, turnID: "turn-3", after: "u3", ns: 3_200_000_000)
        _ = timeline.syncTranscript([u1, a1, u2, tool2, a2, u3], earlierHistoryPending: false, allowsRemoteRewind: false)
        _ = timeline.syncFeed([keepUser, retireTool, retireLater])
        _ = timeline.applyBranchRewind(toTurn: evidence.toTurn, earlierHistoryPending: false, evidence: evidence)
        #expect(timeline.retiredCardIDs.contains("retire-tool"))
        #expect(timeline.retiredCardIDs.contains("retire-later"))
        #expect(!timeline.retiredCardIDs.contains("keep-user"))
        let after = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1, u2]), cards: [keepUser, retireTool, retireLater],
            transcriptItems: [u1, a1, u2], settled: true
        ))
        #expect(after.order.contains("keep-user"))
        #expect(!after.order.contains("retire-tool"))
        #expect(!after.order.contains("retire-later"))
    }

    @Test func rewindEvidenceWithoutOverlapKeepsSurvivingOlderSnapshot() {
        let earlier = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let later = item("u3", .user, turn: 3, causalSeq: 3, turnID: "turn-3", ns: 3_000_000_000)
        let evidence = U7.rewindEvidence(previous: [later], current: [earlier])
        #expect(evidence.toTurn == 0)
        #expect(evidence.removedItemIDs == ["u3"])
        #expect(evidence.visibleItemIDs == ["u1"])
        let timeline = U7.LiveTimeline(conversation: "conv-no-overlap")
        let keep = card("keep-older", causalSeq: 51, epoch: 1, turnID: "turn-1", after: "u1", ns: 1_100_000_000)
        _ = timeline.syncTranscript([earlier], earlierHistoryPending: false, allowsRemoteRewind: false)
        _ = timeline.syncFeed([keep])
        _ = timeline.applyBranchRewind(toTurn: evidence.toTurn, earlierHistoryPending: false, evidence: evidence)
        #expect(timeline.transcriptItems.map(\.id) == ["u1"])
        #expect(!timeline.retiredCardIDs.contains("keep-older"))
        let after = timeline.project(U7.LiveProjectInput(
            entries: entries([earlier]), cards: [keep], transcriptItems: [earlier], settled: true
        ))
        #expect(after.order == ["u1", "keep-older"])
    }

    // MARK: - Clear-fence generation lag, provisional mixed epochs and out-of-order post-clear cards

    @Test func liveFreshLoadOfPreClearEpochRowsThenClearAdvancesFencePastObservedEpoch() {
        // Fresh client loads an already-cleared conversation (surviving epoch-2 rows), then a new /clear commits.
        let cleared = U7.LiveTimeline(conversation: "conv-fresh-cleared")
        let u2 = item("u2", .user, turn: 2, causalSeq: 2, turnID: "turn-2", ns: 2_000_000_000)
        let preEpoch2 = card("pre-e2", causalSeq: 50, epoch: 2, turnID: nil, after: nil, ns: 2_100_000_000)
        let loaded = cleared.project(U7.LiveProjectInput(
            entries: entries([u2]), cards: [preEpoch2], transcriptItems: [u2], settled: true
        ))
        #expect(loaded.order == ["u2", "pre-e2"])
        cleared.recordClearBoundary(clearFloorSeq: 100, clearFloorAtNs: 4_000_000_000)
        #expect(cleared.feedClearFence?.clearEpoch == 3)
        #expect((cleared.feedClearFence?.clearBeforeSeq ?? 0) >= 50)
        let u3 = item("u3", .user, turn: 101, causalSeq: 101, turnID: "turn-3", ns: 5_000_000_000)
        let postEpoch3 = card("post-e3", causalSeq: 51, epoch: 3, turnID: nil, after: nil, ns: 5_100_000_000)
        let replayEpoch2 = card("replay-e2", causalSeq: 50, epoch: 2, turnID: nil, after: nil, ns: 9_000_000_000)
        let replayEpoch1 = card("replay-e1", causalSeq: 49, epoch: 1, turnID: nil, after: nil, ns: 9_100_000_000)
        let afterClear = cleared.project(U7.LiveProjectInput(
            entries: entries([u3]), cards: [postEpoch3, replayEpoch2, replayEpoch1],
            transcriptItems: [u3], settled: true
        ))
        #expect(afterClear.order == ["u3", "post-e3"])
        #expect(!afterClear.order.contains("replay-e2"))
        #expect(!afterClear.order.contains("replay-e1"))
        #expect(afterClear.held.isEmpty)
        #expect(!afterClear.settled.contains("replay-e2"))
        #expect(!afterClear.settled.contains("replay-e1"))

        // Fresh client loads a cleared and rewound conversation (surviving epochs 2 and 3), then a new /clear commits.
        let rewound = U7.LiveTimeline(conversation: "conv-fresh-rewound")
        let preEpoch2b = card("pre-e2b", causalSeq: 50, epoch: 2, turnID: nil, after: nil, ns: 2_100_000_000)
        let preEpoch3 = card("pre-e3", causalSeq: 51, epoch: 3, turnID: nil, after: nil, ns: 2_200_000_000)
        let rewoundLoaded = rewound.project(U7.LiveProjectInput(
            entries: entries([u2]), cards: [preEpoch2b, preEpoch3], transcriptItems: [u2], settled: true
        ))
        #expect(rewoundLoaded.order == ["u2", "pre-e2b", "pre-e3"])
        rewound.recordClearBoundary(clearFloorSeq: 100, clearFloorAtNs: 4_100_000_000)
        #expect(rewound.feedClearFence?.clearEpoch == 4)
        #expect((rewound.feedClearFence?.clearBeforeSeq ?? 0) >= 51)
        let postEpoch4 = card("post-e4", causalSeq: 52, epoch: 4, turnID: nil, after: nil, ns: 5_200_000_000)
        let rewoundAfter = rewound.project(U7.LiveProjectInput(
            entries: entries([u3]), cards: [postEpoch4, preEpoch3, preEpoch2b],
            transcriptItems: [u3], settled: true
        ))
        #expect(rewoundAfter.order == ["u3", "post-e4"])
        #expect(!rewoundAfter.order.contains("pre-e3"))
        #expect(!rewoundAfter.order.contains("pre-e2b"))

        // Fresh client loads a rewound-only conversation (surviving epoch-1 plus post-rewind epoch-2 rows), then clears.
        let rewindOnly = U7.LiveTimeline(conversation: "conv-fresh-rewind-only")
        let survivorEpoch1 = card("survivor-e1", causalSeq: 40, epoch: 1, turnID: nil, after: nil, ns: 2_050_000_000)
        let replacementEpoch2 = card("replacement-e2", causalSeq: 50, epoch: 2, turnID: nil, after: nil, ns: 2_250_000_000)
        let rewindLoaded = rewindOnly.project(U7.LiveProjectInput(
            entries: entries([u2]), cards: [survivorEpoch1, replacementEpoch2],
            transcriptItems: [u2], settled: true
        ))
        #expect(rewindLoaded.order == ["u2", "survivor-e1", "replacement-e2"])
        rewindOnly.recordClearBoundary(clearFloorSeq: 100, clearFloorAtNs: 4_200_000_000)
        #expect(rewindOnly.feedClearFence?.clearEpoch == 3)
        #expect((rewindOnly.feedClearFence?.clearBeforeSeq ?? 0) >= 50)
        let rewindAfter = rewindOnly.project(U7.LiveProjectInput(
            entries: entries([u3]), cards: [postEpoch3, replacementEpoch2, survivorEpoch1],
            transcriptItems: [u3], settled: true
        ))
        #expect(rewindAfter.order == ["u3", "post-e3"])
        #expect(!rewindAfter.order.contains("replacement-e2"))
        #expect(!rewindAfter.order.contains("survivor-e1"))
    }

    @Test func liveProvisionalMixedEpochSurvivorsThenSecondClearDropsPreClearAndReplays() {
        let timeline = U7.LiveTimeline(conversation: "conv-provisional-mixed")
        timeline.recordClearBoundary(clearFloorSeq: 100, clearFloorAtNs: 4_000_000_000)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 0))
        let u2 = item("u2", .user, turn: 102, causalSeq: 102, turnID: "turn-2", ns: 4_100_000_000)
        let mixedEpoch2 = card("mixed-e2", causalSeq: 50, epoch: 2, turnID: nil, after: nil, ns: 4_200_000_000)
        let mixedEpoch3 = card("mixed-e3", causalSeq: 51, epoch: 3, turnID: nil, after: nil, ns: 4_300_000_000)
        let first = timeline.project(U7.LiveProjectInput(
            entries: entries([u2]), cards: [mixedEpoch2, mixedEpoch3], transcriptItems: [u2], settled: true
        ))
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 0))
        #expect(first.order == ["u2", "mixed-e2", "mixed-e3"])

        timeline.recordClearBoundary(clearFloorSeq: 200, clearFloorAtNs: 7_600_000_000)
        #expect(timeline.feedClearFence?.clearEpoch == 4)
        #expect((timeline.feedClearFence?.clearBeforeSeq ?? 0) >= 51)
        let u3 = item("u3", .user, turn: 202, causalSeq: 202, turnID: "turn-3", ns: 8_000_000_000)
        let postEpoch4 = card("post-e4", causalSeq: 52, epoch: 4, turnID: nil, after: nil, ns: 8_100_000_000)
        let second = timeline.project(U7.LiveProjectInput(
            entries: entries([u3]), cards: [postEpoch4, mixedEpoch3, mixedEpoch2],
            transcriptItems: [u3], settled: true
        ))
        #expect(second.order == ["u3", "post-e4"])
        #expect(!second.order.contains("mixed-e3"))
        #expect(!second.order.contains("mixed-e2"))
        #expect(second.held.isEmpty)
        #expect(!second.settled.contains("mixed-e3"))
        #expect(!second.settled.contains("mixed-e2"))
    }

    @Test func liveOutOfOrderPostClearCardBeforeClearBoundaryIsPreserved() {
        let timeline = U7.LiveTimeline(conversation: "conv-out-of-order-clear")
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 900_000_000)
        let preEpoch1 = card("pre-e1", causalSeq: 50, epoch: 1, turnID: nil, after: nil, ns: 1_000_000_000)
        let before = timeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [preEpoch1], transcriptItems: [u1], settled: true
        ))
        #expect(before.order == ["u1", "pre-e1"])
        // The post-clear card reaches the client over the live socket before the clear boundary signal, and the
        // render path re-projects the full feed snapshot before the boundary arrives.
        let postEpoch2 = card("post-e2", causalSeq: 51, epoch: 2, turnID: nil, after: nil, ns: 2_000_000_000)
        _ = timeline.syncFeed([preEpoch1, postEpoch2], live: true)
        _ = timeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [preEpoch1, postEpoch2],
            transcriptItems: [u1], settled: true
        ))
        timeline.recordClearBoundary(clearFloorSeq: 100, clearFloorAtNs: 2_100_000_000)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 50))
        let u2 = item("u2", .user, turn: 102, causalSeq: 102, turnID: "turn-2", ns: 3_000_000_000)
        let after = timeline.project(U7.LiveProjectInput(
            entries: entries([u2]), cards: [postEpoch2, preEpoch1], transcriptItems: [u2], settled: true
        ))
        #expect(after.order == ["post-e2", "u2"])
        #expect(!after.order.contains("pre-e1"))

        // The same boundary ordering holds for a second clear: the live post-clear epoch-4 card survives.
        let secondTimeline = U7.LiveTimeline(conversation: "conv-out-of-order-clear-second")
        let preEpoch2b = card("pre-e2c", causalSeq: 60, epoch: 2, turnID: nil, after: nil, ns: 1_000_000_000)
        let uA = item("uA", .user, turn: 1, causalSeq: 1, turnID: "turn-a", ns: 900_000_000)
        _ = secondTimeline.project(U7.LiveProjectInput(
            entries: entries([uA]), cards: [preEpoch2b], transcriptItems: [uA], settled: true
        ))
        secondTimeline.recordClearBoundary(clearFloorSeq: 100, clearFloorAtNs: 1_500_000_000)
        #expect(secondTimeline.feedClearFence == U7.FeedClearFence(clearEpoch: 3, clearBeforeSeq: 60))
        let postEpoch4 = card("post-e4c", causalSeq: 61, epoch: 4, turnID: nil, after: nil, ns: 2_000_000_000)
        _ = secondTimeline.syncFeed([postEpoch4], live: true)
        secondTimeline.recordClearBoundary(clearFloorSeq: 200, clearFloorAtNs: 2_500_000_000)
        #expect(secondTimeline.feedClearFence == U7.FeedClearFence(clearEpoch: 4, clearBeforeSeq: 60))
        let uB = item("uB", .user, turn: 202, causalSeq: 202, turnID: "turn-b", ns: 3_000_000_000)
        let secondAfter = secondTimeline.project(U7.LiveProjectInput(
            entries: entries([uB]), cards: [postEpoch4, preEpoch2b], transcriptItems: [uB], settled: true
        ))
        #expect(secondAfter.order == ["post-e4c", "uB"])
        #expect(!secondAfter.order.contains("pre-e2c"))
    }

    @Test func livePerCardProvenanceAdvancesLoadedEpochPastCachedPreClearRows() {
        // A timeline rebuilt after eviction receives the cached feed list again plus a genuinely new live card:
        // only the live card is marked live, so the cached epoch-3 row still lifts the loaded epoch before a clear.
        let timeline = U7.LiveTimeline(conversation: "conv-per-card-live")
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let cachedPreEpoch3 = card("cached-e3", causalSeq: 50, epoch: 3, turnID: nil, after: nil, ns: 2_000_000_000)
        let newLiveEpoch4 = card("new-live-e4", causalSeq: 51, epoch: 4, turnID: nil, after: nil, ns: 2_100_000_000)
        #expect(timeline.syncFeed([cachedPreEpoch3, newLiveEpoch4], liveCardIDs: [newLiveEpoch4.id]))
        let loaded = timeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [cachedPreEpoch3, newLiveEpoch4],
            transcriptItems: [u1], settled: true
        ))
        #expect(loaded.order == ["u1", "cached-e3", "new-live-e4"])

        timeline.recordClearBoundary(clearFloorSeq: 100, clearFloorAtNs: 4_000_000_000)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 4, clearBeforeSeq: 50))
        let u2 = item("u2", .user, turn: 102, causalSeq: 102, turnID: "turn-2", ns: 5_000_000_000)
        let delayedEpoch3 = card("delayed-e3", causalSeq: 50, epoch: 3, turnID: nil, after: nil, ns: 9_000_000_000)
        let afterClear = timeline.project(U7.LiveProjectInput(
            entries: entries([u2]), cards: [newLiveEpoch4, delayedEpoch3, cachedPreEpoch3],
            transcriptItems: [u2], settled: true
        ))
        #expect(afterClear.order == ["new-live-e4", "u2"])
        #expect(!afterClear.order.contains("delayed-e3"))
        #expect(!afterClear.order.contains("cached-e3"))
        #expect(afterClear.held.isEmpty)
    }

    @Test func liveConfirmedLoadPromotesLiveOnlyCardToLoadedEpoch() {
        let liveOnly = card("live-e3", causalSeq: 50, epoch: 3, turnID: nil, after: nil, ns: 1_000_000_000)
        // A card known only from a live push stays provisional: a clear infers clearEpoch 2 and keeps it.
        let unconfirmed = U7.LiveTimeline(conversation: "conv-confirmed-before")
        #expect(unconfirmed.syncFeed([liveOnly], liveCardIDs: [liveOnly.id]))
        unconfirmed.recordClearBoundary(clearFloorSeq: 100, clearFloorAtNs: 2_000_000_000)
        #expect(unconfirmed.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 0))
        #expect(unconfirmed.cardSurvivesFeedClearFence(liveOnly))

        // An authoritative HTTP feed load returns the same card: it is promoted to loaded provenance and lifts the
        // loaded epoch, so the next clear moves past epoch 3 and drops the pre-clear card and its replays.
        let confirmed = U7.LiveTimeline(conversation: "conv-confirmed-after")
        #expect(confirmed.syncFeed([liveOnly], liveCardIDs: [liveOnly.id]))
        #expect(confirmed.syncFeed([liveOnly], confirmedLoadedIDs: [liveOnly.id]))
        confirmed.recordClearBoundary(clearFloorSeq: 100, clearFloorAtNs: 2_000_000_000)
        #expect(confirmed.feedClearFence == U7.FeedClearFence(clearEpoch: 4, clearBeforeSeq: 50))
        let postClear = card("post-e4", causalSeq: 51, epoch: 4, turnID: nil, after: nil, ns: 3_000_000_000)
        let delayedReplay = card("replay-e3", causalSeq: 50, epoch: 3, turnID: nil, after: nil, ns: 3_100_000_000)
        let u2 = item("u2", .user, turn: 102, causalSeq: 102, turnID: "turn-2", ns: 2_500_000_000)
        let after = confirmed.project(U7.LiveProjectInput(
            entries: entries([u2]), cards: [liveOnly, postClear, delayedReplay],
            transcriptItems: [u2], settled: true
        ))
        #expect(confirmed.feedClearFence == U7.FeedClearFence(clearEpoch: 4, clearBeforeSeq: 50))
        #expect(after.order == ["u2", "post-e4"])
        #expect(!after.order.contains("live-e3"))
        #expect(!after.order.contains("replay-e3"))
    }

    @Test func liveEvictedTimelineProjectKeepsLiveOnlyPostClearCardAcrossClearAndConfirmedReload() {
        // A timeline rebuilt after eviction projects the cached feed before any live merge. The cached epoch-4 card
        // arrived through a live WebSocket push, so the projection must keep its per-card live-only provenance.
        let timeline = U7.LiveTimeline(conversation: "conv-evict-live-only")
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let liveEpoch4 = card("live-e4", causalSeq: 51, epoch: 4, turnID: nil, after: nil, ns: 2_000_000_000)
        let projected = timeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [liveEpoch4], transcriptItems: [u1], settled: true,
            liveCardIDs: [liveEpoch4.id]
        ))
        #expect(projected.order == ["u1", "live-e4"])
        #expect(timeline.liveOnlyCardIDs == [liveEpoch4.id])
        #expect(timeline.feedClearFence == nil)

        // The clear boundary for the clear that produced the epoch-4 card arrives next: the fence must not overshoot
        // past the live-only epoch (it would infer 5 and drop the legitimate post-clear card).
        timeline.recordClearBoundary(clearFloorSeq: 100, clearFloorAtNs: 4_000_000_000)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 0))
        #expect(timeline.cardSurvivesFeedClearFence(liveEpoch4))

        // The authoritative HTTP reload confirms the same card: it promotes to loaded provenance and still survives.
        #expect(timeline.syncFeed([liveEpoch4], confirmedLoadedIDs: [liveEpoch4.id]))
        #expect(timeline.liveOnlyCardIDs.isEmpty)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 0))
        #expect(timeline.cardSurvivesFeedClearFence(liveEpoch4))
        let u2 = item("u2", .user, turn: 102, causalSeq: 102, turnID: "turn-2", ns: 5_000_000_000)
        let staleEpoch1 = card("replay-e1", causalSeq: 49, epoch: 1, turnID: nil, after: nil, ns: 9_000_000_000)
        let afterReload = timeline.project(U7.LiveProjectInput(
            entries: entries([u2]), cards: [liveEpoch4, staleEpoch1], transcriptItems: [u2], settled: true
        ))
        #expect(afterReload.order == ["live-e4", "u2"])
        #expect(!afterReload.order.contains("replay-e1"))
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 0))
    }

    @Test func liveEvictedTimelineProjectKeepsLiveOnlyPostClearCardAndDropsPreClearRow() {
        // Eviction retains a cached loaded pre-clear row (epoch 3) and a cached live-only post-clear card (epoch 4).
        let timeline = U7.LiveTimeline(conversation: "conv-evict-mixed")
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let cachedPreEpoch3 = card("cached-e3", causalSeq: 50, epoch: 3, turnID: nil, after: nil, ns: 2_000_000_000)
        let liveEpoch4 = card("live-e4", causalSeq: 51, epoch: 4, turnID: nil, after: nil, ns: 2_100_000_000)
        // The reopen projection runs before any merge and must carry the per-card live provenance.
        let projected = timeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [cachedPreEpoch3, liveEpoch4], transcriptItems: [u1], settled: true,
            liveCardIDs: [liveEpoch4.id]
        ))
        #expect(projected.order == ["u1", "cached-e3", "live-e4"])
        #expect(timeline.liveOnlyCardIDs == [liveEpoch4.id])
        #expect(timeline.feedClearFence == nil)

        // The clear boundary advances past the loaded epoch-3 row only: clearEpoch 4, never 5.
        timeline.recordClearBoundary(clearFloorSeq: 100, clearFloorAtNs: 4_000_000_000)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 4, clearBeforeSeq: 50))
        #expect(timeline.cardSurvivesFeedClearFence(liveEpoch4))
        #expect(!timeline.cardSurvivesFeedClearFence(cachedPreEpoch3))

        let u2 = item("u2", .user, turn: 102, causalSeq: 102, turnID: "turn-2", ns: 5_000_000_000)
        let delayedEpoch3 = card("delayed-e3", causalSeq: 50, epoch: 3, turnID: nil, after: nil, ns: 9_000_000_000)
        let afterClear = timeline.project(U7.LiveProjectInput(
            entries: entries([u2]), cards: [liveEpoch4, delayedEpoch3, cachedPreEpoch3],
            transcriptItems: [u2], settled: true
        ))
        #expect(afterClear.order == ["live-e4", "u2"])
        #expect(!afterClear.order.contains("delayed-e3"))
        #expect(!afterClear.order.contains("cached-e3"))
        #expect(afterClear.held.isEmpty)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 4, clearBeforeSeq: 50))
    }

    @Test func liveBranchRewindKeepsLiveOnlyCardProvenance() {
        // A rebuilt timeline synced with per-card live provenance keeps the live-only card distinct across a rewind.
        let timeline = U7.LiveTimeline(conversation: "conv-rewind-provenance")
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let cachedPreEpoch3 = card("cached-e3", causalSeq: 50, epoch: 3, turnID: nil, after: nil, ns: 2_000_000_000)
        let liveEpoch4 = card("live-e4", causalSeq: 51, epoch: 4, turnID: nil, after: nil, ns: 2_100_000_000)
        #expect(timeline.syncFeed([cachedPreEpoch3, liveEpoch4], liveCardIDs: [liveEpoch4.id]))
        #expect(timeline.liveOnlyCardIDs == [liveEpoch4.id])
        #expect(!timeline.syncTranscript([u1], earlierHistoryPending: false, allowsRemoteRewind: false))
        #expect(timeline.applyBranchRewind(toTurn: 1, earlierHistoryPending: false) != nil)
        #expect(timeline.rewindContext?.rewriteEpoch == 4)
        #expect(timeline.liveOnlyCardIDs == [liveEpoch4.id])
        #expect(!timeline.liveOnlyCardIDs.contains(cachedPreEpoch3.id))
        let after = timeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [cachedPreEpoch3, liveEpoch4], transcriptItems: [u1],
            settled: true, liveCardIDs: [liveEpoch4.id]
        ))
        #expect(after.order == ["u1", "cached-e3", "live-e4"])
    }

    @Test func liveProjectStateCardsRestoreLoadedEpochAndHighWaterWithoutRenderingHiddenCards() {
        // Eviction rebuilds the timeline while the drawn feed omits hidden cards (for example a loaded pre-clear
        // receipt). The complete cached state cards restore causalLoadedEpoch and the pre-clear high water, while the
        // projection output still renders only the drawn subset.
        let timeline = U7.LiveTimeline(conversation: "conv-evict-state-cards")
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let hiddenPreEpoch3 = card("hidden-receipt-e3", causalSeq: 50, epoch: 3, turnID: nil, after: nil, ns: 2_000_000_000)
        let liveEpoch4 = card("live-e4", causalSeq: 60, epoch: 4, turnID: nil, after: nil, ns: 2_100_000_000)
        // The hidden loaded card is only in stateCards: the rendered order must not include it.
        let stateOnly = timeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [liveEpoch4], transcriptItems: [u1], settled: true,
            liveCardIDs: [liveEpoch4.id], stateCards: [hiddenPreEpoch3, liveEpoch4]
        ))
        #expect(stateOnly.order == ["u1", "live-e4"])
        #expect(!stateOnly.order.contains("hidden-receipt-e3"))
        #expect(stateOnly.held.isEmpty)
        #expect(stateOnly.deferred.isEmpty)
        #expect(timeline.liveOnlyCardIDs == [liveEpoch4.id])

        // The clear boundary advances past the loaded epoch-3 hidden row to (4, 50), not the (2, 0) a rebuilt timeline
        // without the hidden loaded state would infer.
        timeline.recordClearBoundary(clearFloorSeq: 100, clearFloorAtNs: 4_000_000_000)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 4, clearBeforeSeq: 50))
        #expect(timeline.cardSurvivesFeedClearFence(liveEpoch4))
        #expect(!timeline.cardSurvivesFeedClearFence(hiddenPreEpoch3))

        let u2 = item("u2", .user, turn: 102, causalSeq: 102, turnID: "turn-2", ns: 5_000_000_000)
        let delayedEpoch3 = card("delayed-e3", causalSeq: 50, epoch: 3, turnID: nil, after: nil, ns: 9_000_000_000)
        let afterClear = timeline.project(U7.LiveProjectInput(
            entries: entries([u2]), cards: [liveEpoch4, delayedEpoch3], transcriptItems: [u2], settled: true,
            stateCards: [hiddenPreEpoch3, liveEpoch4, delayedEpoch3]
        ))
        #expect(afterClear.order == ["live-e4", "u2"])
        #expect(!afterClear.order.contains("delayed-e3"))
        #expect(!afterClear.order.contains("hidden-receipt-e3"))
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 4, clearBeforeSeq: 50))
    }

    @Test func liveBranchRewindPrunesRetiredLiveOnlyCardProvenance() {
        let timeline = U7.LiveTimeline(conversation: "conv-rewind-prune-live")
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let u2 = item("u2", .user, turn: 2, causalSeq: 2, turnID: "turn-2", ns: 2_000_000_000)
        let keepLoaded = card("keep-e3", causalSeq: 50, epoch: 3, turnID: "turn-1", after: "u1", ns: 1_100_000_000)
        let liveKeep = card("live-keep", causalSeq: 51, epoch: 3, turnID: "turn-1", after: "u1", ns: 1_200_000_000)
        let liveRetire = card("live-retire", causalSeq: 52, epoch: 4, turnID: "turn-2", after: "u2", ns: 2_100_000_000)
        #expect(timeline.syncFeed([keepLoaded, liveKeep, liveRetire], liveCardIDs: [liveKeep.id, liveRetire.id]))
        #expect(timeline.liveOnlyCardIDs == [liveKeep.id, liveRetire.id])
        #expect(!timeline.syncTranscript([u1, u2], earlierHistoryPending: false, allowsRemoteRewind: false))
        #expect(timeline.applyBranchRewind(toTurn: 1, earlierHistoryPending: false) != nil)
        #expect(timeline.retiredCardIDs.contains(liveRetire.id))
        #expect(!timeline.retiredCardIDs.contains(liveKeep.id))
        #expect(timeline.liveOnlyCardIDs == [liveKeep.id])
        #expect(!timeline.liveOnlyCardIDs.contains(liveRetire.id))
    }

    @Test func remoteRewindEvidenceMatchesCanonicalTailGateAndIgnoresNonTailChanges() {
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, ns: 1_000_000_000)
        let a1 = item("a1", .assistant, turn: 1, causalSeq: 1, ns: 1_100_000_000)
        let u2 = item("u2", .user, turn: 2, causalSeq: 2, ns: 2_000_000_000)
        let a2 = item("a2", .assistant, turn: 2, causalSeq: 2, ns: 2_100_000_000)
        let evidence = U7.remoteRewindEvidence(previous: [u1, a1, u2, a2], current: [u1, a1])
        #expect(evidence?.toTurn == 1)
        #expect(evidence?.removedItemIDs == ["u2", "a2"])
        #expect(evidence?.visibleItemIDs == ["u1", "a1"])
        #expect(U7.remoteRewindEvidence(previous: [u1, a1], current: [u1, a1, u2, a2]) == nil)
        #expect(U7.remoteRewindEvidence(previous: [u1, a1, u2], current: [u1, u2]) == nil)
        #expect(U7.remoteRewindEvidence(previous: [u1, a1], current: [u1, a1]) == nil)
        #expect(U7.remoteRewindEvidence(previous: [], current: [u1]) == nil)

        // The live timeline uses the canonical tail gate: a leading-slice trim never records a rewrite, a tail removal does.
        let timeline = U7.LiveTimeline(conversation: "conv-canonical-remote-gate")
        #expect(!timeline.syncTranscript([u1, a1, u2, a2], earlierHistoryPending: false))
        #expect(!timeline.syncTranscript([a1, u2, a2], earlierHistoryPending: false))
        #expect(timeline.rewindContext == nil)
        #expect(timeline.syncTranscript([u1, a1], earlierHistoryPending: false))
        #expect(timeline.rewindContext != nil)
    }
}
