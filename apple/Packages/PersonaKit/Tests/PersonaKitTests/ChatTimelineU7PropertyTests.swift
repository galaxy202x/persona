import Foundation
import Testing
@testable import PersonaKit

/// Deterministic randomized/property tests for the U7 chat timeline convergence state: out-of-order WS/HTTP arrival,
/// pagination prepend, reconnect catch-up, clear floor mapping, scope switches and chained branch rewinds with
/// fail-closed branch coverage assertions. Every seed is fixed, so failures reproduce exactly.
struct ChatTimelineU7PropertyTests {
    private struct SplitMix64 {
        var state: UInt64

        mutating func next() -> UInt64 {
            state &+= 0x9E37_79B9_7F4A_7C15
            var z = state
            z = (z ^ (z >> 30)) &* 0xBF58_476D_1CE4_E5B9
            z = (z ^ (z >> 27)) &* 0x94D0_49BB_1331_11EB
            return z ^ (z >> 31)
        }

        mutating func int(_ upper: Int) -> Int {
            upper <= 0 ? 0 : Int(next() % UInt64(upper))
        }

        mutating func int64(_ upper: Int64) -> Int64 {
            upper <= 0 ? 0 : Int64(next() % UInt64(upper))
        }

        mutating func chance(_ denominator: Int) -> Bool {
            int(denominator) == 0
        }

        mutating func shuffle<T>(_ values: [T]) -> [T] {
            var out = values
            guard out.count > 1 else { return out }
            for index in stride(from: out.count - 1, to: 0, by: -1) {
                let other = int(index + 1)
                if index != other { out.swapAt(index, other) }
            }
            return out
        }
    }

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

    private func nodeEvent(_ item: U7.Item) -> U7.Event {
        U7.Event(kind: item.role == .user ? .nodeEmitsUserItem(item: item) : .nodeEmitsAssistantItem(item: item))
    }

    private func wallClockOrder(of state: U7.State) -> [String] {
        let entries = state.transcript.values.map { item in
            U7.ProjectedEntry(
                id: item.id, role: item.role, turn: item.turn, causalSeq: item.causalSeq,
                atNs: item.atNs, atMs: item.atMs,
                anchors: [U7.Anchor(id: item.id, causalSeq: U7.itemCausalSeq(item))]
            )
        }
        return U7.projectEntries(U7.ProjectInput(
            hubCausal: false, transcript: entries, cards: state.received.values,
            clearFloor: state.clearFloor, resolved: state.resolved, settled: state.settled
        )).order
    }

    // MARK: - Out-of-order WS/HTTP delivery and duplicate frames

    @Test func seededLiveWeaveRespectsWindowsFencesAndAnchorState() throws {
        var provisional = 0, confirmed = 0, clipped = 0, records = 0, holds = 0, fallbacks = 0
        for seed in 1...20 {
            var rng = SplitMix64(state: UInt64(seed))
            let timeline = U7.LiveTimeline(conversation: "weave-\(seed)")
            timeline.recordClearBoundary(clearFloorSeq: 10, clearFloorAtNs: 50)
            var items: [U7.Item] = []
            for turn in 1...Int64(3 + rng.int(3)) {
                items.append(item("u\(turn)", .user, turn: turn, causalSeq: 10 + turn, ns: turn * 100))
                items.append(item("a\(turn)", .assistant, turn: turn, causalSeq: 10 + turn, ns: turn * 100 + 60))
            }
            let entries = items.map { row in
                U7.ProjectedEntry(id: row.id, role: row.role, turn: row.turn, causalSeq: row.causalSeq,
                                  atNs: row.atNs, atMs: row.atMs,
                                  anchors: [U7.Anchor(id: row.id, causalSeq: U7.itemCausalSeq(row))])
            }
            let anchors = [card("bound", causalSeq: 30, epoch: 3, after: "u1", ns: 900),
                           card("missing", causalSeq: 31, epoch: 3, after: "unknown", ns: 110)]
            var chronological = [card("receipt", causalSeq: 32, epoch: 3, ns: 130),
                                 card("legacy", epoch: nil, ns: 130)]
            for index in 0..<12 {
                let stamped = rng.chance(2)
                chronological.append(card("c\(index)", causalSeq: stamped ? Int64(33 + index) : nil,
                                          epoch: stamped ? 3 : nil, ns: 60 + rng.int64(50) * 10))
            }
            let ordered = chronological.sorted { ($0.atNs!, $0.id) < ($1.atNs!, $1.id) }
            var persisted = false
            for step in 0..<8 {
                let loaded = step >= 2
                if step == 2 { _ = timeline.syncFeed(anchors, confirmedLoadedIDs: Set(anchors.map(\.id))) }
                let stale = [card("old", causalSeq: 11, epoch: loaded ? 2 : 1, ns: 600),
                             card("old-legacy", epoch: nil, ns: 50)]
                let cards = rng.shuffle(chronological + anchors + stale)
                var input = U7.LiveProjectInput(entries: entries, cards: cards, transcriptItems: items,
                                                settled: step % 2 == 1, hasMore: step == 1,
                                                liveCardIDs: loaded ? [] : Set(cards.map(\.id)))
                if rng.chance(2) { input.earliest = items[rng.int(items.count)].timestamp }
                if rng.chance(2) {
                    input.processEnds = ["a1": items[1].timestamp]
                    input.processRecords = ["receipt"]
                }
                let output = timeline.project(input)
                #expect(timeline.hasConfirmedFeedClearFence == loaded)
                if timeline.hasConfirmedFeedClearFence { confirmed += 1 } else { provisional += 1 }
                let cutoff = input.earliest?.key.valueNs ?? 0
                let expected = ordered.filter { Int128($0.atNs!) >= cutoff }
                clipped += ordered.count - expected.count
                let ids = Set((chronological + stale).map(\.id))
                #expect(output.order.filter(ids.contains) == expected.map(\.id), "seed \(seed), step \(step)")
                let positions = Dictionary(uniqueKeysWithValues: output.order.enumerated().map { ($1, $0) })
                for row in items where row.role == .user {
                    let position = try #require(positions[row.id])
                    for visible in expected where visible.atNs! < row.atNs! {
                        #expect(try #require(positions[visible.id]) < position)
                    }
                }
                if !input.processRecords.isEmpty && cutoff <= 130 {
                    #expect(try #require(positions["receipt"]) < #require(positions["a1"]))
                    records += 1
                }
                persisted = persisted || (input.settled && !input.hasMore)
                #expect(output.resolved == ["bound"] && positions["bound"] != nil)
                #expect(output.held == (persisted ? [] : ["missing"]))
                #expect(timeline.settledFallbackIDs == (persisted ? ["missing"] : []))
                #expect((positions["missing"] != nil) == persisted)
                holds += output.held.count
                fallbacks += timeline.settledFallbackIDs.count
            }
        }
        #expect(provisional > 0 && confirmed > 0 && clipped > 0 && records > 0 && holds > 0 && fallbacks > 0)
    }

    @Test func randomizedOutOfOrderDeliveryAndDuplicatesConverge() {
        var heldObservations = 0
        var resolvedAnchorObservations = 0
        var duplicateFrameObservations = 0
        var catchUpRounds = 0
        var causalDiffersFromWallClock = 0
        for seed in 0..<30 {
            var rng = SplitMix64(state: UInt64(seed) &* 0xD1B5_4A32_D192_ED03 &+ 0x51ED_270B)
            let turns: Int64 = 5
            var items: [U7.Item] = []
            for turn in 1...turns {
                let causal = turn * (2 + Int64(rng.int(2)))
                items.append(item(
                    "u\(turn)", .user, turn: turn, causalSeq: causal, ns: turn * 1_000_000_000 + rng.int64(400) - 100
                ))
                items.append(item(
                    "a\(turn)", .assistant, turn: turn, causalSeq: causal,
                    ns: turn * 1_000_000_000 + 10_000 + rng.int64(400) - 100
                ))
            }
            var cards: [U7.FeedCard] = []
            for index in 1...6 {
                let anchor: U7.Item? = rng.chance(5) ? nil : items[rng.int(items.count)]
                let timestamp = rng.chance(6) ? 0 : Int64(5_000 + rng.int64(50) * 1_000_000)
                cards.append(card(
                    "f\(index)", causalSeq: Int64(100 + rng.int(80)), epoch: 1,
                    turnID: anchor.map { "turn-\($0.id)" }, after: anchor?.id, ns: timestamp
                ))
            }
            let state = U7.State(hub: U7.HubInfo(causalFields: true, clockSkew: "none"))
            var placedAfter = Set<U7.Placement>()
            // Emit everything connected, or split across a disconnect so the second batch lands in the missed logs.
            if rng.chance(3) {
                let split = rng.int(items.count + 1)
                let splitCard = rng.int(cards.count + 1)
                for item in items.prefix(split) { state.apply(nodeEvent(item)) }
                for card in cards.prefix(splitCard) { state.apply(.init(kind: .hubEmitsFeed(card: card))) }
                state.apply(.init(kind: .disconnect))
                for item in items.dropFirst(split) { state.apply(nodeEvent(item)) }
                for card in cards.dropFirst(splitCard) { state.apply(.init(kind: .hubEmitsFeed(card: card))) }
                state.apply(.init(kind: .reconnect))
                // Non-resume catch-up resends every entry known to the hub or node.
                state.apply(.init(kind: .catchUpFeed(ids: rng.shuffle(cards.map(\.id)))))
                state.apply(.init(kind: .catchUpItems(ids: rng.shuffle(items.map(\.id)))))
                catchUpRounds += 1
                #expect(state.defects.isEmpty, "seed \(seed): \(state.defects)")
            } else {
                for item in items { state.apply(nodeEvent(item)) }
                for card in cards { state.apply(.init(kind: .hubEmitsFeed(card: card))) }
            }
            var actions: [(String, String)] = []
            for item in items { actions.append(("item", item.id)) }
            for card in cards { actions.append(("card", card.id)) }
            var delivered = Set<String>()
            var pending = rng.shuffle(actions)
            var guardCount = 0
            while !pending.isEmpty || delivered.count < actions.count {
                guardCount += 1
                #expect(guardCount < 500)
                if pending.isEmpty {
                    pending = rng.shuffle(actions.filter { !delivered.contains("\($0.0):\($0.1)") })
                }
                let next = pending.removeLast()
                let key = "\(next.0):\(next.1)"
                if next.0 == "item" {
                    state.apply(.init(kind: .deliverWsItem(id: next.1)))
                } else {
                    state.apply(.init(kind: .deliverWsFeed(id: next.1)))
                }
                if delivered.contains(key) { duplicateFrameObservations += 1 } else { delivered.insert(key) }
                // A duplicate frame for an already visible entry must be a no-op.
                if rng.chance(4) {
                    if next.0 == "item" {
                        state.apply(.init(kind: .deliverWsItem(id: next.1)))
                    } else {
                        state.apply(.init(kind: .deliverWsFeed(id: next.1)))
                    }
                    duplicateFrameObservations += 1
                }
                let rendered = state.renderTimeline()
                #expect(state.defects.isEmpty, "seed \(seed): \(state.defects)")
                #expect(Set(state.heldCardIDs()).isDisjoint(with: rendered), "seed \(seed): held card rendered")
                #expect(Set(state.deferredIDs()).isDisjoint(with: rendered))
                let errors = U7.checkInvariants(state, renderedIDs: rendered, placedAfter: &placedAfter)
                #expect(errors.isEmpty, "seed \(seed): \(errors)")
                if !state.heldCardIDs().isEmpty { heldObservations += 1 }
            }
            // Resolve anchored cards whose anchors are visible and settle unanchored cards as a deterministic fallback.
            for cardID in state.received.keys.sorted() {
                guard let card = state.received[cardID] else { continue }
                if let anchor = card.afterItemID, state.transcript.contains(anchor) {
                    state.apply(.init(kind: .resolveAnchor(id: cardID)))
                    resolvedAnchorObservations += 1
                } else if card.afterItemID == nil {
                    state.apply(.init(kind: .settleFallback(id: cardID)))
                }
            }
            #expect(state.defects.isEmpty, "seed \(seed): \(state.defects)")
            let actual = state.renderTimeline()
            let errors = U7.checkInvariants(state, renderedIDs: actual, placedAfter: &placedAfter)
            #expect(errors.isEmpty, "seed \(seed): \(errors)")

            // Canonical reference: every entry delivered once in causal order, then resolved.
            let canonical = U7.State(hub: U7.HubInfo(causalFields: true, clockSkew: "none"))
            for item in items { canonical.apply(nodeEvent(item)) }
            for card in cards { canonical.apply(.init(kind: .hubEmitsFeed(card: card))) }
            for item in items { canonical.apply(.init(kind: .deliverWsItem(id: item.id))) }
            for card in cards { canonical.apply(.init(kind: .deliverWsFeed(id: card.id))) }
            for card in cards {
                if let anchor = card.afterItemID, canonical.transcript.contains(anchor) {
                    canonical.apply(.init(kind: .resolveAnchor(id: card.id)))
                } else if card.afterItemID == nil {
                    canonical.apply(.init(kind: .settleFallback(id: card.id)))
                }
            }
            #expect(canonical.defects.isEmpty, "seed \(seed): \(canonical.defects)")
            #expect(actual == canonical.renderTimeline(), "seed \(seed): order diverged from canonical")
            #expect(state.heldCardIDs() == canonical.heldCardIDs(), "seed \(seed): held diverged")
            if wallClockOrder(of: state) != actual { causalDiffersFromWallClock += 1 }
        }
        #expect(heldObservations > 10)
        #expect(resolvedAnchorObservations > 30)
        #expect(duplicateFrameObservations > 20)
        #expect(catchUpRounds > 0)
        #expect(causalDiffersFromWallClock > 0)
    }

    // MARK: - Pagination prepend and reconnect catch-up

    @Test func randomizedPaginationPrependAndCatchUpResolveAnchors() {
        var olderAnchorHeldObservations = 0
        var prependPromotedObservations = 0
        var catchUpPromotedObservations = 0
        for seed in 0..<20 {
            var rng = SplitMix64(state: UInt64(seed) &* 0xA24B_AED4_963E_E407 &+ 0x9FB2_1C65)
            let items: [U7.Item] = [
                item("u1", .user, turn: 1, causalSeq: 1, ns: 1_000_000_000),
                item("a1", .assistant, turn: 1, causalSeq: 1, ns: 1_100_000_000),
                item("u2", .user, turn: 2, causalSeq: 2, ns: 2_000_000_000),
                item("a2", .assistant, turn: 2, causalSeq: 2, ns: 2_100_000_000),
                item("u3", .user, turn: 3, causalSeq: 3, ns: 3_000_000_000),
                item("a3", .assistant, turn: 3, causalSeq: 3, ns: 3_100_000_000),
                item("u4", .user, turn: 4, causalSeq: 4, ns: 4_000_000_000),
                item("a4", .assistant, turn: 4, causalSeq: 4, ns: 4_100_000_000),
                item("u5", .user, turn: 5, causalSeq: 5, ns: 5_000_000_000),
                item("a5", .assistant, turn: 5, causalSeq: 5, ns: 5_100_000_000),
                item("u6", .user, turn: 6, causalSeq: 6, ns: 6_000_000_000),
                item("a6", .assistant, turn: 6, causalSeq: 6, ns: 6_100_000_000),
            ]
            let cards: [U7.FeedCard] = [
                card("c1", causalSeq: 44, epoch: 1, turnID: "u1", after: "u1", ns: 1_200_000_000),
                card("c2", causalSeq: 45, epoch: 1, turnID: "a3", after: "a3", ns: 3_200_000_000),
                card("c3", causalSeq: 46, epoch: 1, turnID: "u6", after: "u6", ns: 6_200_000_000),
                card("c4", causalSeq: 47, epoch: 1, turnID: nil, after: nil, ns: 7_000_000_000),
            ]
            let state = U7.State(hub: U7.HubInfo(causalFields: true, clockSkew: "none"))
            var placedAfter = Set<U7.Placement>()
            // Tail window first: turns 4..6 in a randomized order with duplicate frames.
            let tail = items.filter { $0.turn >= 4 }
            for item in tail { state.apply(nodeEvent(item)) }
            for card in cards { state.apply(.init(kind: .hubEmitsFeed(card: card))) }
            var tailQueue = rng.shuffle(tail.map(\.id))
            while !tailQueue.isEmpty {
                let id = tailQueue.removeLast()
                state.apply(.init(kind: .deliverWsItem(id: id)))
                if rng.chance(4) { state.apply(.init(kind: .deliverWsItem(id: id))) }
                let rendered = state.renderTimeline()
                #expect(state.defects.isEmpty, "seed \(seed): \(state.defects)")
                let errors = U7.checkInvariants(state, renderedIDs: rendered, placedAfter: &placedAfter)
                #expect(errors.isEmpty, "seed \(seed): \(errors)")
            }
            for card in cards { state.apply(.init(kind: .deliverWsFeed(id: card.id))) }
            // c3 anchors u6 (visible); c1/c2 anchor unloaded pages and stay held; c4 is unanchored and held.
            state.apply(.init(kind: .resolveAnchor(id: "c3")))
            #expect(state.heldCardIDs() == ["c1", "c2", "c4"])
            #expect(!state.renderTimeline().contains("c1"))
            #expect(!state.renderTimeline().contains("c2"))
            #expect(!state.renderTimeline().contains("c4"))
            olderAnchorHeldObservations += 1

            // Disconnect, load turns 2..3 through catch-up, then prepend the oldest page (turn 1).
            state.apply(.init(kind: .disconnect))
            for item in items where item.turn == 2 || item.turn == 3 { state.apply(nodeEvent(item)) }
            state.apply(.init(kind: .reconnect))
            state.apply(.init(kind: .catchUpItems(ids: rng.shuffle(state.nodeLog.keys))))
            state.apply(.init(kind: .resolveAnchor(id: "c2")))
            catchUpPromotedObservations += 1
            #expect(state.renderTimeline().contains("c2"))
            #expect(state.heldCardIDs() == ["c1", "c4"])

            // Pagination prepend of the oldest page in a shuffled order with duplicate frames.
            var page = rng.shuffle(items.filter { $0.turn == 1 })
            while !page.isEmpty {
                let item = page.removeLast()
                state.apply(.init(kind: .prependTranscriptPage(items: [item], earlierHistoryPending: false)))
                if rng.chance(4) {
                    state.apply(.init(kind: .prependTranscriptPage(items: [item], earlierHistoryPending: false)))
                }
                let rendered = state.renderTimeline()
                let errors = U7.checkInvariants(state, renderedIDs: rendered, placedAfter: &placedAfter)
                #expect(errors.isEmpty, "seed \(seed): \(errors)")
            }
            state.apply(.init(kind: .resolveAnchor(id: "c1")))
            prependPromotedObservations += 1
            let prependedOrder = state.renderTimeline()
            #expect(prependedOrder == [
                "u1", "a1", "c1", "u2", "a2", "u3", "a3", "c2", "u4", "a4", "u5", "a5", "u6", "a6", "c3",
            ], "seed \(seed): exact causal order after prepend")
            #expect(Set(prependedOrder).count == prependedOrder.count, "seed \(seed): duplicate inline ids")
            #expect(!prependedOrder.contains("c4"), "unanchored card stays held until settled")
            // Strict pairwise causal precedence: each anchored card sits after its anchor and assistant reply and
            // before the next user turn; every card is placed once and no held or retired card leaks inline.
            #expect(prependedOrder.firstIndex(of: "u1")! < prependedOrder.firstIndex(of: "a1")!)
            #expect(prependedOrder.firstIndex(of: "a1")! < prependedOrder.firstIndex(of: "c1")!)
            #expect(prependedOrder.firstIndex(of: "c1")! < prependedOrder.firstIndex(of: "u2")!)
            #expect(prependedOrder.firstIndex(of: "u3")! < prependedOrder.firstIndex(of: "a3")!)
            #expect(prependedOrder.firstIndex(of: "a3")! < prependedOrder.firstIndex(of: "c2")!)
            #expect(prependedOrder.firstIndex(of: "c2")! < prependedOrder.firstIndex(of: "u4")!)
            #expect(prependedOrder.firstIndex(of: "a6")! < prependedOrder.firstIndex(of: "c3")!)
            for cardID in ["c1", "c2", "c3"] {
                #expect(prependedOrder.filter { $0 == cardID }.count == 1)
            }
            #expect(Set(state.heldCardIDs()).isDisjoint(with: Set(prependedOrder)))

            // Settled fallback places the unanchored card after the newest known user item and never before one.
            state.apply(.init(kind: .settleFallback(id: "c4")))
            let settledOrder = state.renderTimeline()
            #expect(settledOrder == [
                "u1", "a1", "c1", "u2", "a2", "u3", "a3", "c2", "u4", "a4", "u5", "a5",
                "u6", "a6", "c3", "c4",
            ], "seed \(seed): exact causal order after settled fallback")
            #expect(Set(settledOrder).count == settledOrder.count, "seed \(seed): duplicate inline ids")
            #expect(settledOrder.firstIndex(of: "a6")! < settledOrder.firstIndex(of: "c3")!)
            #expect(settledOrder.firstIndex(of: "a6")! < settledOrder.firstIndex(of: "c4")!)
            #expect(settledOrder.last == "c4")
            #expect(settledOrder.filter { $0 == "c4" }.count == 1)
            #expect(Set(state.heldCardIDs()).isDisjoint(with: Set(settledOrder)))
            let finalErrors = U7.checkInvariants(state, renderedIDs: settledOrder, placedAfter: &placedAfter)
            #expect(finalErrors.isEmpty, "seed \(seed): \(finalErrors)")
            #expect(state.defects.isEmpty, "seed \(seed): \(state.defects)")
            // Card c4 is ordered by causal sequence (6) then role rank (2); a6's role rank (1) comes first.
        }
        #expect(olderAnchorHeldObservations == 20)
        #expect(catchUpPromotedObservations == 20)
        #expect(prependPromotedObservations == 20)
    }

    // MARK: - Clear floor mapping and clipping

    @Test func clearFloorSeqMappingClipsByEffectiveCausalSequence() {
        #expect(U7.clearFloorInclusive(nil) == 0)
        #expect(U7.clearFloorInclusive(-3) == 0)
        #expect(U7.clearFloorInclusive(0) == 1)
        #expect(U7.clearFloorInclusive(1) == 2)
        #expect(U7.clearFloorInclusive(41) == 42)
        var itemClips = 0
        var cardClips = 0
        var keptAfterClip = 0
        for seed in 0..<20 {
            var rng = SplitMix64(state: UInt64(seed) &* 0x9E37_79B9_7F4A_7C15 &+ 0xC0FF_EE00)
            let state = U7.State(hub: U7.HubInfo(causalFields: true, clockSkew: "none"))
            var placedAfter = Set<U7.Placement>()
            for turn in 1...6 {
                let user = item("u\(turn)", .user, turn: Int64(turn), causalSeq: Int64(turn), ns: Int64(turn) * 1_000_000_000)
                let assistant = item(
                    "a\(turn)", .assistant, turn: Int64(turn), causalSeq: Int64(turn),
                    ns: Int64(turn) * 1_000_000_000 + 10_000
                )
                state.apply(nodeEvent(user))
                state.apply(nodeEvent(assistant))
            }
            let cards: [U7.FeedCard] = [
                card("c1", causalSeq: 1, turnID: "u1", after: "u1", ns: 1_100),
                card("c2", causalSeq: 2, turnID: "a2", after: "a2", ns: 2_100),
                card("c3", causalSeq: 3, turnID: "u3", after: "u3", ns: 3_100),
                card("c-settle", causalSeq: 90, turnID: nil, after: nil, ns: 9_000),
                card("c-hold", causalSeq: 4, turnID: "u4", after: "u4", ns: 4_100),
                // Own causal_seq above the floor, effective causal sequence inherited from the clipped anchor below it.
                card("c-anchor-clip", causalSeq: 99, turnID: "u1", after: "u1", ns: 1_200),
            ]
            for c in cards { state.apply(.init(kind: .hubEmitsFeed(card: c))) }
            for item in state.nodeLog.values { state.apply(.init(kind: .deliverWsItem(id: item.id))) }
            for c in cards { state.apply(.init(kind: .deliverWsFeed(id: c.id))) }
            for id in ["c1", "c2", "c3", "c-anchor-clip"] { state.apply(.init(kind: .resolveAnchor(id: id))) }
            state.apply(.init(kind: .settleFallback(id: "c-settle")))
            // Random strictly advancing wire clear_floor_seq values.
            let wires = Array(Set((0...5).map { _ in rng.int(5) })).sorted()
            for wire in wires {
                let inclusive = U7.clearFloorInclusive(Int64(wire))
                #expect(inclusive == Int64(wire) + 1)
                guard inclusive > state.clearFloor else { continue }
                let before = state.received.keys.count
                state.apply(.init(kind: .clearFloor(seq: inclusive)))
                #expect(state.defects.isEmpty, "seed \(seed): \(state.defects)")
                let rendered = state.renderTimeline()
                let errors = U7.checkInvariants(state, renderedIDs: rendered, placedAfter: &placedAfter)
                #expect(errors.isEmpty, "seed \(seed): \(errors)")
                #expect(state.rewind == nil)
                #expect(state.deferredIDs().isEmpty)
                for item in state.transcript.values { #expect(U7.itemCausalSeq(item) >= inclusive) }
                for card in state.received.values {
                    let effective = state.cardCausalSeq(
                        card, transcript: state.transcript, resolved: state.resolved,
                        settled: state.settled, clearFloor: inclusive
                    )
                    #expect(effective >= inclusive)
                }
                for id in rendered {
                    if let card = state.received[id] {
                        let effective = state.cardCausalSeq(
                            card, transcript: state.transcript, resolved: state.resolved,
                            settled: state.settled, clearFloor: inclusive
                        )
                        #expect(effective >= inclusive)
                    }
                }
                if state.received.keys.count < before { cardClips += 1 }
                if !state.transcript.contains("u1") { itemClips += 1 }
                if !rendered.isEmpty { keptAfterClip += 1 }
                if inclusive >= 2 {
                    #expect(!state.received.contains("c-anchor-clip"), "anchored card inherits clipped anchor sequence")
                    #expect(!state.renderTimeline().contains("c-anchor-clip"))
                }
                if inclusive >= 3 { #expect(!state.received.contains("c1")) }
            }
        }
        #expect(cardClips > 0)
        #expect(itemClips > 0)
        #expect(keptAfterClip > 0)
    }

    // MARK: - Chained branch rewinds with bounded retraction

    @Test func randomizedChainedBranchRewindsFailClosed() {
        var keepObserved = 0
        var deferObserved = 0
        var retireObserved = 0
        var truncationObserved = 0
        var stalePendingDefer = 0
        var staleRetiredAfterPending = 0
        var olderPagePromotions = 0
        var beforeClearSkips = 0
        var leaveBeforeClearReconciles = 0
        var scopeSwitchPromotions = 0
        var survivingProofChecks = 0

        for seed in 0..<80 {
            var rng = SplitMix64(state: UInt64(seed) &* 0x2545_F491_4F6C_DD1D &+ 0xABCD_EF01)
            let limit = 1 + rng.int(3)
            let state = U7.State(
                hub: U7.HubInfo(causalFields: true, clockSkew: "none"), anchorWindowLimit: limit
            )
            var placedAfter = Set<U7.Placement>()
            var errors: [String] = []

            var items: [U7.Item] = []
            for turn in 1...5 {
                let userCausal: Int64? = rng.chance(3) ? nil : Int64(turn)
                let assistantCausal: Int64? = rng.chance(3) ? nil : Int64(turn)
                items.append(item(
                    "u\(turn)", .user, turn: Int64(turn), causalSeq: userCausal,
                    turnID: "turn-u\(turn)", ns: Int64(turn) * 1_000_000_000
                ))
                items.append(item(
                    "a\(turn)", .assistant, turn: Int64(turn), causalSeq: assistantCausal,
                    turnID: "turn-a\(turn)", ns: Int64(turn) * 1_000_000_000 + 10_000
                ))
            }
            var cards: [U7.FeedCard] = []
            for turn in 1...5 {
                cards.append(card(
                    "ca\(turn)", causalSeq: 500 + Int64(turn), epoch: 1,
                    turnID: rng.chance(2) ? "turn-u\(turn)" : nil, after: "u\(turn)", ns: 1_000 + Int64(turn)
                ))
                cards.append(card(
                    "ct\(turn)", causalSeq: Int64(rng.int(3)), epoch: 1,
                    turnID: rng.chance(2) ? "turn-u\(turn)" : "turn-a\(turn)", after: nil, ns: 2_000 + Int64(turn)
                ))
            }
            cards.append(card("c-unanchored", causalSeq: 1, epoch: 1, turnID: nil, after: nil, ns: 3_000))
            cards.append(card("c-older-1", causalSeq: 44, epoch: 1, turnID: "turn-old-1", after: "u-old-1", ns: 4_000))
            cards.append(card("c-older-2", causalSeq: 45, epoch: 1, turnID: "turn-old-2", after: "u-old-2", ns: 4_100))

            for item in items { state.apply(nodeEvent(item)) }
            for c in cards { state.apply(.init(kind: .hubEmitsFeed(card: c))) }
            for item in rng.shuffle(items) { state.apply(.init(kind: .deliverWsItem(id: item.id))) }
            for c in rng.shuffle(cards) { state.apply(.init(kind: .deliverWsFeed(id: c.id))) }
            for c in cards where c.afterItemID != nil {
                if c.afterItemID == "u-old-1" || c.afterItemID == "u-old-2" { continue }
                state.apply(.init(kind: .resolveAnchor(id: c.id)))
            }
            if rng.chance(2) { state.apply(.init(kind: .settleFallback(id: "c-unanchored"))) }
            if rng.chance(2) { state.apply(.init(kind: .settleFallback(id: "ct\(1 + rng.int(5))"))) }

            var everRetractedItems = Set<String>()
            var everRetractedTurns = Set<String>()
            var everReplacementCardIDs = Set<String>()
            var staleTracked = Set<String>()

            func snapshotProof() -> (ids: Set<String>, turns: Set<String>) {
                var ids = Set<String>()
                var turns = Set<String>()
                for item in state.transcript.values {
                    ids.insert(item.id)
                    if let turnID = item.turnID { turns.insert(turnID) }
                }
                return (ids, turns)
            }

            func checkInvariants(_ label: String) {
                errors.append(contentsOf: state.defects)
                let rendered = state.renderTimeline()
                errors.append(contentsOf: U7.checkInvariants(state, renderedIDs: rendered, placedAfter: &placedAfter))
                // Non-resurrection: no rendered non-replacement card may anchor to an ever-retracted item, and no
                // turn-only card may rely on a turn retired by a rewrite without an authoritative surviving proof.
                let proof = snapshotProof()
                for id in rendered {
                    guard let c = state.received[id], !everReplacementCardIDs.contains(id) else { continue }
                    if let anchor = c.afterItemID, everRetractedItems.contains(anchor) {
                        errors.append("\(label): retracted anchor \(anchor) rendered via \(id)")
                    }
                    if let turn = c.turnID, everRetractedTurns.contains(turn) {
                        let proven = proof.ids.contains(turn) || proof.turns.contains(turn)
                            || (state.rewind?.survivingTurnIDs.contains(turn) ?? false)
                        if !proven { errors.append("\(label): retracted turn \(turn) rendered via \(id)") }
                    }
                }
                for turn in state.rewind?.survivingTurnIDs ?? [] {
                    survivingProofChecks += 1
                    guard everRetractedTurns.contains(turn) else { continue }
                    let provenNow = proof.ids.contains(turn) || proof.turns.contains(turn)
                    if !provenNow { errors.append("\(label): stale surviving proof for retracted turn \(turn)") }
                }
            }

            func noteRewindDecision() {
                if !state.deferred.isEmpty { deferObserved += 1 }
                if !(state.rewind?.retiredCardIDs.isEmpty ?? true) { retireObserved += 1 }
                if !state.received.isEmpty { keepObserved += 1 }
                if let rewind = state.rewind {
                    if rewind.removedItemIDsTruncated || rewind.removedTurnIDsTruncated || rewind.retiredCardIDsTruncated
                        || rewind.removedItemIDs.count > limit || rewind.removedTurnIDs.count > limit
                        || rewind.retiredCardIDs.count > limit {
                        truncationObserved += 1
                    }
                }
            }

            func applyRewind(toTurn: Int64, replacement: U7.Replacement, pending: Bool) {
                // Oracle unbounded retraction evidence, computed before the event mutates the state.
                let retracted: [U7.Item] = state.transcript.values.filter { U7.itemCausalSeq($0) > toTurn }
                    + state.nodeLog.values.filter { U7.itemCausalSeq($0) > toTurn }
                for item in retracted {
                    everRetractedItems.insert(item.id)
                    everRetractedTurns.insert(item.id)
                    if let turnID = item.turnID { everRetractedTurns.insert(turnID) }
                }
                everReplacementCardIDs.formUnion(replacement.cards.map(\.id))
                for item in replacement.items {
                    everRetractedItems.remove(item.id)
                    everRetractedTurns.remove(item.id)
                    if let turnID = item.turnID { everRetractedTurns.remove(turnID) }
                }
                let deferredBefore = Set(state.deferred.keys)
                state.apply(.init(kind: .branchRewind(
                    toTurn: toTurn, replacement: replacement, earlierHistoryPending: pending
                )))
                noteRewindDecision()
                if !deferredBefore.isDisjoint(with: Set(state.received.keys)) { scopeSwitchPromotions += 1 }
                checkInvariants("seed \(seed) rewind toTurn \(toTurn)")
                // Stale pre-rewrite cards replayed after the rewrite must never resurrect.
                if rng.chance(2) {
                    let staleCards = rng.shuffle(cards) + rng.shuffle(replacement.cards)
                    state.apply(.init(kind: .prependFeedPage(cards: staleCards)))
                    for c in staleCards {
                        if let anchor = c.afterItemID, everRetractedItems.contains(anchor) {
                            staleTracked.insert(c.id)
                        } else if let turn = c.turnID, everRetractedTurns.contains(turn) {
                            staleTracked.insert(c.id)
                        }
                    }
                    if !state.deferred.isEmpty { stalePendingDefer += 1 }
                    checkInvariants("seed \(seed) stale page")
                }
            }

            // Rewrite 1: retract the tail above a randomly chosen boundary, with a possible replacement.
            let firstCut: Int64 = Int64(1 + rng.int(4))
            var replacementCards1: [U7.FeedCard] = []
            var replacementItems1: [U7.Item] = []
            if rng.chance(2) {
                let replTurn = firstCut + 1
                replacementItems1.append(item(
                    "u\(replTurn)b", .user, turn: replTurn, causalSeq: replTurn,
                    turnID: "turn-u\(replTurn)b", ns: replTurn * 1_000_000_000 + 500
                ))
                replacementCards1.append(card(
                    "crepl\(replTurn)b", causalSeq: 900 + replTurn, epoch: 2,
                    turnID: "turn-u\(replTurn)b", after: "u\(replTurn)b", ns: replTurn * 1_000_000_000 + 900
                ))
            }
            applyRewind(
                toTurn: firstCut,
                replacement: U7.Replacement(items: replacementItems1, cards: replacementCards1),
                pending: rng.chance(2)
            )
            // Queue node-log-only items while disconnected so the chained rewrite accumulates removals.
            state.apply(.init(kind: .disconnect))
            for extra in 1...3 {
                let turn = firstCut + 5 + Int64(extra)
                state.apply(nodeEvent(item(
                    "u-queued-\(extra)", .user, turn: turn, causalSeq: turn,
                    turnID: "turn-queued-\(extra)", ns: turn * 1_000_000_000
                )))
            }
            state.apply(.init(kind: .reconnect))
            if rng.chance(2) { state.apply(.init(kind: .catchUpItems(ids: rng.shuffle(state.nodeLog.keys)))) }
            checkInvariants("seed \(seed) queued items")
            // Chained rewrite 2: retract at a boundary at or below the first one.
            let secondCut = max(0, min(firstCut, Int64(rng.int(Int(firstCut) + 1))))
            var replacementCards2: [U7.FeedCard] = []
            var replacementItems2: [U7.Item] = []
            if rng.chance(3), secondCut >= 1 {
                let replTurn = secondCut
                replacementItems2.append(item(
                    "u\(replTurn)c", .user, turn: replTurn, causalSeq: replTurn,
                    turnID: "turn-u\(replTurn)c", ns: replTurn * 1_000_000_000 + 700
                ))
                replacementCards2.append(card(
                    "crepl\(replTurn)c", causalSeq: 950 + replTurn, epoch: 3,
                    turnID: "turn-u\(replTurn)c", after: "u\(replTurn)c", ns: replTurn * 1_000_000_000 + 1_100
                ))
            }
            applyRewind(
                toTurn: secondCut,
                replacement: U7.Replacement(items: replacementItems2, cards: replacementCards2),
                pending: seed % 2 == 0 || rng.chance(2)
            )

            let olderItems = [
                item("u-old-1", .user, turn: 0, causalSeq: nil, turnID: "turn-old-1", ns: 100),
                item("u-old-2", .user, turn: 0, causalSeq: nil, turnID: "turn-old-2", ns: 200),
            ]
            let reconciliationChoice = seed % 8 == 0 ? 0 : rng.int(6)
            switch reconciliationChoice {
            case 0:
                state.apply(.init(kind: .enterBeforeClear))
                state.apply(.init(kind: .prependTranscriptPage(items: olderItems, earlierHistoryPending: rng.chance(2))))
                beforeClearSkips += 1
                checkInvariants("seed \(seed) before-clear prepend")
                state.apply(.init(kind: .leaveBeforeClear(earlierHistoryPending: rng.chance(2))))
                leaveBeforeClearReconciles += 1
            case 1:
                let deferredBefore = Set(state.deferred.keys)
                let snapshot = rng.chance(2)
                    ? state.transcript.values
                    : state.transcript.values + [olderItems[0]]
                state.apply(.init(kind: .scopeSwitch(.init(
                    reason: rng.chance(2) ? "remount" : "conversation_switch",
                    items: snapshot, beforeClear: false, earlierHistoryPending: rng.chance(2)
                ))))
                if !deferredBefore.isDisjoint(with: Set(state.received.keys)) { scopeSwitchPromotions += 1 }
            case 2:
                let deferredBefore = Set(state.deferred.keys)
                state.apply(.init(kind: .prependTranscriptPage(
                    items: rng.shuffle(olderItems), earlierHistoryPending: rng.chance(2)
                )))
                if !deferredBefore.isDisjoint(with: Set(state.received.keys)) { olderPagePromotions += 1 }
            case 3:
                let referenced = Set(state.hubLog.values.compactMap(\.afterItemID))
                let removable = state.transcript.values.map(\.id).filter { !referenced.contains($0) }
                if let removeID = removable.first {
                    state.apply(.init(kind: .trimTranscriptPrefix(
                        removeIDs: [removeID], addItems: [olderItems[0]], earlierHistoryPending: rng.chance(2)
                    )))
                }
            case 4:
                let staleCards = rng.shuffle(cards)
                state.apply(.init(kind: .prependFeedPage(cards: staleCards)))
                for c in staleCards {
                    if let anchor = c.afterItemID, everRetractedItems.contains(anchor) {
                        staleTracked.insert(c.id)
                    } else if let turn = c.turnID, everRetractedTurns.contains(turn) {
                        staleTracked.insert(c.id)
                    }
                }
            default:
                break
            }
            // A delayed pre-rewrite frame for a retracted turn arrives after the rewrite (fresh emission, stale turn).
            if let staleTurn = everRetractedTurns.sorted().first(where: { $0.hasPrefix("turn-") }) {
                let delayedID = "c-stale-ws-\(seed)"
                let delayed = card(delayedID, causalSeq: 1, epoch: 1, turnID: staleTurn, after: nil, ns: 800)
                state.apply(.init(kind: .hubEmitsFeed(card: delayed)))
                state.apply(.init(kind: .deliverWsFeed(id: delayedID)))
                staleTracked.insert(delayedID)
                if state.deferred.contains(delayedID) { stalePendingDefer += 1 }
                checkInvariants("seed \(seed) delayed stale frame")
            }
            checkInvariants("seed \(seed) stale delivery")

            // Settle fallback every still-active card so no card deadlocks; fail-closed cards stay hidden.
            for cardID in state.received.keys.sorted()
            where !state.resolved.contains(cardID) && !state.settled.contains(cardID) {
                state.apply(.init(kind: .settleFallback(id: cardID)))
            }
            checkInvariants("seed \(seed) after settle")
            let staleDeferredBefore = staleTracked.intersection(Set(state.deferred.keys))
            if state.beforeClear {
                state.apply(.init(kind: .leaveBeforeClear(earlierHistoryPending: false)))
            } else {
                state.apply(.init(kind: .scopeSwitch(.init(
                    reason: "remount", items: state.transcript.values, beforeClear: false, earlierHistoryPending: false
                ))))
            }
            staleRetiredAfterPending += staleDeferredBefore.filter { !state.deferred.contains($0) }.count
            checkInvariants("seed \(seed) final")

            #expect(errors.isEmpty, "seed \(seed) (limit \(limit)): \(errors.joined(separator: "; "))")
            #expect(state.defects.isEmpty, "seed \(seed): \(state.defects)")
            for cardID in staleTracked {
                #expect(!state.renderTimeline().contains(cardID), "seed \(seed): stale card \(cardID) resurrected")
            }
        }
        #expect(keepObserved > 0)
        #expect(deferObserved > 0)
        #expect(retireObserved > 0)
        #expect(truncationObserved > 0, "bounded retraction sets must overflow under small anchor_window_limit")
        #expect(stalePendingDefer > 0)
        #expect(staleRetiredAfterPending > 0)
        #expect(olderPagePromotions > 0 || scopeSwitchPromotions > 0)
        #expect(beforeClearSkips > 0)
        #expect(leaveBeforeClearReconciles > 0)
        #expect(survivingProofChecks > 0)
    }

    // MARK: - Deferred buffer bound

    @Test func deferredBufferOverflowEvictsOldestDeterministicallyAndNeverResurrectsRetiredCards() {
        #expect(U7.defaultDeferredLimit == 2000)
        // 1. deliverFeedCard overflow: the deferred buffer keeps the newest deferredLimit entries by feed time/id.
        let state = U7.State(
            hub: U7.HubInfo(causalFields: true, clockSkew: "none"), anchorWindowLimit: 4, deferredLimit: 3
        )
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000)
        state.apply(nodeEvent(u1))
        state.apply(.init(kind: .deliverWsItem(id: "u1")))
        state.apply(.init(kind: .branchRewind(
            toTurn: 1, replacement: U7.Replacement(), earlierHistoryPending: true
        )))
        #expect(state.deferredLimit == 3)
        let deferredCards = (1...5).map { index in
            card(
                "d\(index)", causalSeq: 10 + Int64(index), epoch: 1, turnID: "turn-missing-\(index)",
                after: "u-missing-\(index)", ns: Int64(index) * 10_000
            )
        }
        // Deliver out of timestamp order so eviction is proven deterministic by feed time (and id tie-break), not insertion.
        let deliveryOrder = [4, 2, 0, 3, 1].map { deferredCards[$0] }
        for c in deliveryOrder {
            state.apply(.init(kind: .hubEmitsFeed(card: c)))
            state.apply(.init(kind: .deliverWsFeed(id: c.id)))
            #expect(state.deferred.count <= state.deferredLimit)
            let rendered = state.renderTimeline()
            #expect(Set(state.deferredIDs()).isDisjoint(with: Set(rendered)))
            var placed = Set<U7.Placement>()
            let errors = U7.checkInvariants(state, renderedIDs: rendered, placedAfter: &placed)
            #expect(errors.isEmpty, "\(errors)")
        }
        #expect(state.deferredIDs() == ["d3", "d4", "d5"])
        #expect(!state.received.contains("d1") && !state.received.contains("d2"))
        #expect(state.renderTimeline() == ["u1"], "no deferred card renders inline")
        // Replaying an evicted oldest card defers it again and evicts it again: the buffer stays bounded and deterministic.
        state.apply(.init(kind: .prependFeedPage(cards: [deferredCards[0]])))
        #expect(state.deferred.count == 3)
        #expect(state.deferredIDs() == ["d3", "d4", "d5"])
        #expect(!state.received.contains("d1"))

        // 2. reconcileDeferred + applyBranchRewind overflow: old deferred entries and newly deferred cards merge under the cap.
        let reconcileState = U7.State(
            hub: U7.HubInfo(causalFields: true, clockSkew: "none"), anchorWindowLimit: 4, deferredLimit: 2
        )
        reconcileState.apply(nodeEvent(u1))
        reconcileState.apply(.init(kind: .deliverWsItem(id: "u1")))
        let oldDeferred = [
            card("old-1", causalSeq: 1, epoch: 1, turnID: "turn-o1", after: "u-old-1", ns: 1_000),
            card("old-2", causalSeq: 2, epoch: 1, turnID: "turn-o2", after: "u-old-2", ns: 2_000),
        ]
        let replacementCards = [
            card("new-1", causalSeq: 3, epoch: 2, turnID: "turn-n1", after: "u-old-3", ns: 3_000),
            card("new-2", causalSeq: 4, epoch: 2, turnID: "turn-n2", after: "u-old-4", ns: 4_000),
        ]
        // Rewrite 1 defers the two old cards into the bounded buffer and installs two replacement cards as received.
        reconcileState.apply(.init(kind: .hubEmitsFeed(card: oldDeferred[0])))
        reconcileState.apply(.init(kind: .deliverWsFeed(id: "old-1")))
        reconcileState.apply(.init(kind: .hubEmitsFeed(card: oldDeferred[1])))
        reconcileState.apply(.init(kind: .deliverWsFeed(id: "old-2")))
        #expect(reconcileState.received.contains("old-1") && reconcileState.received.contains("old-2"))
        reconcileState.apply(.init(kind: .branchRewind(
            toTurn: 1,
            replacement: U7.Replacement(items: [], cards: replacementCards),
            earlierHistoryPending: true
        )))
        #expect(reconcileState.deferredIDs() == ["old-1", "old-2"])
        #expect(reconcileState.received.contains("new-1") && reconcileState.received.contains("new-2"))
        #expect(!reconcileState.deferred.contains("new-1"), "replacement card installs as received under the cap")
        // Rewrite 2 reclassifies the two replacement cards from received into defer; the merged buffer overflows and
        // keeps the two newest entries (new-1, new-2) deterministically.
        reconcileState.apply(.init(kind: .branchRewind(
            toTurn: 1, replacement: U7.Replacement(items: [], cards: []), earlierHistoryPending: true
        )))
        #expect(reconcileState.deferred.count <= reconcileState.deferredLimit)
        #expect(reconcileState.deferredIDs() == ["new-1", "new-2"])
        #expect(!reconcileState.deferred.contains("old-1") && !reconcileState.deferred.contains("old-2"))
        var placed = Set<U7.Placement>()
        let errors = U7.checkInvariants(
            reconcileState, renderedIDs: reconcileState.renderTimeline(), placedAfter: &placed
        )
        #expect(errors.isEmpty, "\(errors)")

        // 3. Retired cards never resurrect, including under deferred-buffer overflow and stale page replays.
        let retiredState = U7.State(
            hub: U7.HubInfo(causalFields: true, clockSkew: "none"), anchorWindowLimit: 4, deferredLimit: 2
        )
        let u1r = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000)
        let u2r = item("u2", .user, turn: 2, causalSeq: 2, turnID: "turn-2", ns: 2_000)
        retiredState.apply(nodeEvent(u1r))
        retiredState.apply(nodeEvent(u2r))
        retiredState.apply(.init(kind: .deliverWsItem(id: "u1")))
        retiredState.apply(.init(kind: .deliverWsItem(id: "u2")))
        let retiredCard = card("c-retired", causalSeq: 1, epoch: 1, turnID: "turn-2", after: "u2", ns: 10)
        retiredState.apply(.init(kind: .hubEmitsFeed(card: retiredCard)))
        retiredState.apply(.init(kind: .deliverWsFeed(id: "c-retired")))
        retiredState.apply(.init(kind: .resolveAnchor(id: "c-retired")))
        retiredState.apply(.init(kind: .branchRewind(
            toTurn: 1, replacement: U7.Replacement(), earlierHistoryPending: true
        )))
        #expect(retiredState.rewind?.retiredCardIDs.contains("c-retired") == true)
        #expect(!retiredState.received.contains("c-retired") && !retiredState.deferred.contains("c-retired"))
        let deferredOverflow = (1...4).map { index in
            card(
                "flood-\(index)", causalSeq: Int64(100 + index), epoch: 1, turnID: "turn-flood-\(index)",
                after: "u-missing-\(index)", ns: Int64(index) * 1_000
            )
        }
        for c in deferredOverflow {
            retiredState.apply(.init(kind: .hubEmitsFeed(card: c)))
            retiredState.apply(.init(kind: .deliverWsFeed(id: c.id)))
            #expect(retiredState.deferred.count <= retiredState.deferredLimit)
        }
        #expect(retiredState.deferredIDs() == ["flood-3", "flood-4"])
        // A stale feed page with the retired card and a leak attempt cannot resurrect it.
        retiredState.apply(.init(kind: .prependFeedPage(cards: [retiredCard] + deferredOverflow)))
        #expect(!retiredState.received.contains("c-retired"))
        #expect(!retiredState.deferred.contains("c-retired"))
        #expect(!retiredState.renderTimeline().contains("c-retired"))
        #expect(retiredState.deferred.count <= retiredState.deferredLimit)
        let finalErrors = U7.checkInvariants(
            retiredState, renderedIDs: retiredState.renderTimeline(), placedAfter: &placed
        )
        #expect(finalErrors.isEmpty, "\(finalErrors)")
        #expect(retiredState.defects.isEmpty, "\(retiredState.defects)")
    }

    // MARK: - Deterministic chained rewind surviving-proof invalidation

    @Test func chainedRewindRebuildsSurvivingTurnProofStrictlyFromPostRewriteSnapshot() {
        let limit = 3
        let state = U7.State(hub: U7.HubInfo(causalFields: true, clockSkew: "none"), anchorWindowLimit: limit)
        var placedAfter = Set<U7.Placement>()
        // Rewrite 1 retracts only u-tail and leaves turn-t surviving; rewrite 2 retracts turn-t plus three queued
        // node-log items so accumulated removals overflow and evict turn-t from both bounded removed collections.
        let initialItems: [U7.Item] = [
            item("u-s", .user, turn: 2, causalSeq: 2, turnID: "turn-s", ns: 2_000_000_000),
            item("turn-t", .user, turn: 3, causalSeq: 3, turnID: "turn-t", ns: 3_000_000_000),
            item("u-tail", .user, turn: 4, causalSeq: 4, turnID: "turn-tail", ns: 4_000_000_000),
        ]
        for item in initialItems { state.apply(nodeEvent(item)) }
        for item in initialItems { state.apply(.init(kind: .deliverWsItem(id: item.id))) }
        state.apply(.init(kind: .branchRewind(
            toTurn: 3, replacement: U7.Replacement(), earlierHistoryPending: true
        )))
        #expect(state.rewind?.survivingTurnIDs.contains("turn-t") == true)
        #expect(state.rewind?.removedTurnIDs.contains("turn-tail") == true)
        #expect(!state.rewind!.removedTurnIDs.contains("turn-t"))

        // Queue three node-log items while disconnected; rewrite 2 retracts them and turn-t, overflowing limit 3.
        state.apply(.init(kind: .disconnect))
        for index in 1...3 {
            let turn = Int64(4 + index)
            state.apply(nodeEvent(item(
                "u-z\(index)", .user, turn: turn, causalSeq: turn, turnID: "turn-z\(index)",
                ns: turn * 1_000_000_000
            )))
        }
        state.apply(.init(kind: .reconnect))
        state.apply(.init(kind: .branchRewind(
            toTurn: 2, replacement: U7.Replacement(), earlierHistoryPending: true
        )))
        let rewind2 = state.rewind
        #expect(rewind2 != nil)
        #expect(rewind2?.survivingTurnIDs.contains("turn-t") != true, "stale turn-t proof must be rebuilt fresh")
        #expect(rewind2?.removedTurnIDsTruncated == true || rewind2?.removedItemIDsTruncated == true)
        #expect((rewind2?.removedTurnIDs.count ?? 0) <= limit)
        #expect((rewind2?.removedItemIDs.count ?? 0) <= limit)
        #expect((rewind2?.retiredCardIDs.count ?? 0) <= limit)
        #expect((rewind2?.visibleItemIDs.count ?? 0) <= limit)
        #expect((rewind2?.survivingTurnIDs.count ?? 0) <= limit)
        #expect(rewind2?.survivingTurnIDs.contains("turn-t") == false)

        // Delayed pre-rewrite turn-only cards arrive after rewrite 2 and fail closed: defer while history is pending.
        let staleTurnCard = card("c-stale-turn", causalSeq: 1, epoch: 1, turnID: "turn-t", after: nil, ns: 900)
        let unknownCard = card("c-unknown", causalSeq: 2, epoch: 1, turnID: "turn-unknown", after: nil, ns: 950)
        let olderCard = card("c-older", causalSeq: 3, epoch: 1, turnID: "turn-older-alive", after: nil, ns: 1_500)
        let survivorCard = card("c-survivor", causalSeq: 4, epoch: 1, turnID: "turn-s", after: nil, ns: 2_100)
        for c in [staleTurnCard, unknownCard, olderCard, survivorCard] {
            state.apply(.init(kind: .hubEmitsFeed(card: c)))
        }
        state.apply(.init(kind: .deliverWsFeed(id: staleTurnCard.id)))
        #expect(state.deferred.contains("c-stale-turn"))
        #expect(!state.received.contains("c-stale-turn"))
        #expect(!state.renderTimeline().contains("c-stale-turn"))
        state.apply(.init(kind: .deliverWsFeed(id: unknownCard.id)))
        state.apply(.init(kind: .deliverWsFeed(id: olderCard.id)))
        state.apply(.init(kind: .deliverWsFeed(id: survivorCard.id)))
        #expect(state.deferred.contains("c-unknown"))
        #expect(state.deferred.contains("c-older"))
        #expect(state.received.contains("c-survivor"), "a genuinely surviving turn-only card keeps immediately")

        // Loading the older page with earlier history complete proves turn-older-alive through reconciliation and
        // promotes c-older only; the stale turn-t/unknown cards retire once history is no longer pending.
        state.apply(.init(kind: .prependTranscriptPage(items: [
            item("u-old", .user, turn: 1, causalSeq: 1, turnID: "turn-older-alive", ns: 1_000_000_000),
        ], earlierHistoryPending: false)))
        #expect(state.received.contains("c-older"))
        #expect(!state.deferred.contains("c-stale-turn"))
        #expect(!state.received.contains("c-stale-turn"))
        #expect(!state.received.contains("c-unknown"))
        state.apply(.init(kind: .settleFallback(id: "c-older")))
        state.apply(.init(kind: .settleFallback(id: "c-survivor")))
        var errors = U7.checkInvariants(state, renderedIDs: state.renderTimeline(), placedAfter: &placedAfter)
        #expect(errors.isEmpty, "\(errors)")
        #expect(state.renderTimeline().contains("c-survivor"))
        #expect(state.renderTimeline().contains("c-older"))

        // A later stale feed page replay cannot resurrect the retracted cards.
        state.apply(.init(kind: .prependFeedPage(cards: [staleTurnCard])))
        #expect(!state.received.contains("c-stale-turn"))
        #expect(!state.deferred.contains("c-stale-turn"))
        #expect(!state.renderTimeline().contains("c-stale-turn"))
        #expect(!state.renderTimeline().contains("c-unknown"))
        errors = U7.checkInvariants(state, renderedIDs: state.renderTimeline(), placedAfter: &placedAfter)
        #expect(errors.isEmpty, "\(errors)")
        #expect(state.defects.isEmpty, "\(state.defects)")
    }
}
