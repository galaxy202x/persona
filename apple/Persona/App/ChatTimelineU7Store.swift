import Foundation
import PersonaKit

/// Live U7 chat timeline bridge for the Apple app: converts the wire feed/transcript records into the shared
/// convergence model and owns one `U7.LiveTimeline` per conversation. Feed loads, history pages, live WebSocket
/// frames, reconnect catch-up, clear floors and authoritative branch rewinds all flow through this store so the
/// rendered chat timeline converges under one causal ordering key.
@MainActor
final class ChatTimelineU7Store {
    static let shared = ChatTimelineU7Store()
    /// Explicit retention bound synced with the chat store's idle cap (`AppModel.keptChats`): at most this many
    /// unprotected conversations keep timeline state, and active/visible conversations are never evicted.
    static let retainedUnprotectedLimit = AppModel.keptChats

    private final class ProtectionSource {
        weak var owner: AnyObject?
        let provider: () -> Set<String>

        init(owner: AnyObject, provider: @escaping () -> Set<String>) {
            self.owner = owner
            self.provider = provider
        }
    }

    private var timelines: [String: U7.LiveTimeline] = [:]
    private var lastUse: [String: UInt64] = [:]
    private var useTick: UInt64 = 0
    private var protectionSources: [ProtectionSource] = []
    /// Deleted conversations fail closed against late feed, transcript, clear-floor and rewind updates until `resetAll()`.
    private var forgottenConversations: Set<String> = []
    private var forgottenOrder: [String] = []
    private static let forgottenConversationLimit = 4096

    /// Conversations with retained live timeline state.
    var retainedConversations: Set<String> { Set(timelines.keys) }

    private func isForgotten(_ conversation: String) -> Bool {
        forgottenConversations.contains(conversation)
    }

    /// Registers an owner's currently active/visible conversations; sources from deallocated owners are pruned.
    func registerProtectionSource(_ owner: AnyObject, provider: @escaping () -> Set<String>) {
        protectionSources.removeAll { $0.owner == nil || $0.owner === owner }
        protectionSources.append(ProtectionSource(owner: owner, provider: provider))
    }

    private func protectedConversations() -> Set<String> {
        protectionSources.removeAll { $0.owner == nil }
        var conversations = Set<String>()
        for source in protectionSources where source.owner != nil {
            conversations.formUnion(source.provider())
        }
        return conversations
    }

    /// The conversation's live timeline, created on first use.
    func timeline(for conversation: String) -> U7.LiveTimeline {
        guard !isForgotten(conversation) else {
            // A late view of a deleted conversation renders from an ephemeral timeline that is never retained.
            return U7.LiveTimeline(conversation: conversation)
        }
        useTick &+= 1
        lastUse[conversation] = useTick
        let timeline: U7.LiveTimeline
        if let existing = timelines[conversation] {
            timeline = existing
        } else {
            timeline = U7.LiveTimeline(conversation: conversation)
            timelines[conversation] = timeline
        }
        installRemoteRewindHook(timeline, conversation: conversation)
        evictUnprotected(kept: Self.retainedUnprotectedLimit, protected: protectedConversations())
        return timeline
    }

    private func installRemoteRewindHook(_ timeline: U7.LiveTimeline, conversation: String) {
        guard timeline.onRemoteRewind == nil else { return }
        timeline.onRemoteRewind = { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.handleRemoteRewind(conversation)
            }
        }
    }

    private func handleRemoteRewind(_ conversation: String) {
        guard !isForgotten(conversation) else { return }
        TasksStore.shared.reconcileFeedAfterRemoteRewind(conversation)
    }

    /// The timeline's last authoritative transcript snapshot (newest live items in transcript order).
    func lastTranscriptItems(_ conversation: String) -> [U7.Item] {
        guard !isForgotten(conversation) else { return [] }
        return timelines[conversation]?.transcriptItems ?? []
    }

    /// Whether one card passes the conversation's active feed clear fence. When no clear boundary is known the
    /// predicate accepts the card.
    func cardSurvivesClearFence(_ conversation: String, _ item: FeedItem) -> Bool {
        guard !isForgotten(conversation), let timeline = timelines[conversation] else { return true }
        return timeline.cardSurvivesFeedClearFence(item.u7Card)
    }

    /// Whether one card is retired by the conversation's active branch-rewind context.
    func cardIsRetiredByActiveRewind(_ conversation: String, card item: FeedItem) -> Bool {
        guard !isForgotten(conversation), let timeline = timelines[conversation] else { return false }
        return timeline.cardIsRetiredByActiveRewind(item.u7Card)
    }

    /// Deterministic least-recently-used eviction of unprotected conversations beyond the explicit retention bound.
    func trimRetained(
        keeping limit: Int = ChatTimelineU7Store.retainedUnprotectedLimit,
        protecting protected: Set<String>
    ) {
        evictUnprotected(kept: limit, protected: protected)
    }

    private func evictUnprotected(kept limit: Int, protected: Set<String>) {
        let unprotected = timelines.keys.filter { !protected.contains($0) }
        let overflow = unprotected.count - limit
        guard overflow > 0 else { return }
        let victims = unprotected.sorted { left, right in
            let lhs = lastUse[left] ?? 0
            let rhs = lastUse[right] ?? 0
            return lhs != rhs ? lhs < rhs : left < right
        }.prefix(overflow)
        for victim in victims {
            timelines.removeValue(forKey: victim)
            lastUse.removeValue(forKey: victim)
        }
    }

    /// Record the wire feed response's exclusive `clear_floor_seq` (nil: no active clear floor). Advancing the floor
    /// clears the superseded rewind context, deferred buffer and settled fallback state.
    func recordClearFloorSeq(_ conversation: String, _ wireSeq: Int?) {
        guard !isForgotten(conversation), let wireSeq else { return }
        timeline(for: conversation).recordClearFloorSeq(Int64(wireSeq))
    }

    /// Record one clear boundary from the feed response or a clear receipt (wire exclusive `clear_floor_seq` and
    /// `clear_floor_at`). Paired signals for the same clear advance the feed clear fence once.
    func recordClearBoundary(_ conversation: String, clearFloorSeq: Int?, clearFloorAt: Date?) {
        guard !isForgotten(conversation), clearFloorSeq != nil || clearFloorAt != nil else { return }
        let atNs = clearFloorAt.flatMap { U7.Timestamp(date: $0).atNs }
        timeline(for: conversation).recordClearBoundary(
            clearFloorSeq: clearFloorSeq.map(Int64.init), clearFloorAtNs: atNs
        )
    }

    /// Clear the transcript and feed window for a new clear generation while keeping the fence and generation state.
    func resetFeedForClear(_ conversation: String) {
        guard !isForgotten(conversation) else { return }
        timelines[conversation]?.resetForClearBoundary()
    }

    /// Sync a conversation's complete in-memory feed (initial load, continuation pages, live pushes and catch-up).
    /// `liveCardIDs` marks individual cards delivered through a live WebSocket push rather than a loaded feed
    /// snapshot; `confirmedLoadedIDs` names cards an authoritative HTTP feed load returned.
    func recordFeed(
        _ conversation: String, cards: [FeedItem], liveCardIDs: Set<String> = [],
        confirmedLoadedIDs: Set<String> = []
    ) {
        guard !isForgotten(conversation), !cards.isEmpty || timelines[conversation] != nil else { return }
        timeline(for: conversation).syncFeed(
            cards.map(\.u7Card), liveCardIDs: liveCardIDs, confirmedLoadedIDs: confirmedLoadedIDs
        )
    }

    /// Sync the currently loaded transcript snapshot for a conversation (used before every causal projection).
    func syncTranscript(_ conversation: String, items: [Item], beforeClear: Bool, hasMore: Bool) {
        guard !isForgotten(conversation), !items.isEmpty || timelines[conversation] != nil else { return }
        timeline(for: conversation).syncTranscript(
            items.u7Items(), beforeClear: beforeClear, earlierHistoryPending: hasMore
        )
    }

    /// Apply an authoritative branch rewind: classify every known card with the three-state keep/defer/retire verdict
    /// and rebuild the bounded rewind window from the post-rewrite transcript snapshot. `liveCardIDs` carries the
    /// per-card live WebSocket provenance of the cached feed so a rebuilt timeline keeps live-only post-clear cards
    /// distinct from loaded pre-clear rows.
    func applyBranchRewind(
        conversation: String, items: [Item], cards: [FeedItem], toTurn: Int64, hasMore: Bool,
        liveCardIDs: Set<String> = [], evidence: U7.RewindEvidence? = nil
    ) {
        guard !isForgotten(conversation) else { return }
        let timeline = timeline(for: conversation)
        timeline.syncTranscript(
            items.u7Items(), beforeClear: false, earlierHistoryPending: hasMore, allowsRemoteRewind: false
        )
        timeline.syncFeed(cards.map(\.u7Card), liveCardIDs: liveCardIDs)
        _ = timeline.applyBranchRewind(
            toTurn: evidence?.toTurn ?? toTurn, earlierHistoryPending: hasMore, evidence: evidence
        )
    }

    func reset(_ conversation: String) {
        timelines.removeValue(forKey: conversation)
        lastUse.removeValue(forKey: conversation)
    }

    /// Group-removal invalidation: drop the retained timeline without recording a deletion tombstone, so the same
    /// conversation can be rebuilt after that group reconnects or is re-paired.
    func resetTimeline(_ conversation: String) {
        reset(conversation)
    }

    /// Permanent deletion: drops live state and fails closed against late updates until `resetAll()` (forget, re-pair,
    /// hub switch).
    func forget(_ conversation: String) {
        reset(conversation)
        guard forgottenConversations.insert(conversation).inserted else { return }
        forgottenOrder.append(conversation)
        if forgottenOrder.count > Self.forgottenConversationLimit {
            forgottenConversations.remove(forgottenOrder.removeFirst())
        }
    }

    func resetAll() {
        timelines.removeAll()
        lastUse.removeAll()
        forgottenConversations.removeAll()
        forgottenOrder.removeAll()
    }
}

extension FeedItem {
    /// The wire card as the shared U7 convergence record (causal fields preserved; timestamps become the unified time key).
    nonisolated var u7Card: U7.FeedCard {
        U7.FeedCard(
            id: id, kind: kind.rawValue,
            causalSeq: causalSeq.map(Int64.init), causalEpoch: causalEpoch.map(Int64.init),
            turnID: turnID, afterItemID: afterItemID, date: at
        )
    }

    /// Whether this card carries any optional U7 causal field.
    nonisolated var u7HasCausalFields: Bool {
        U7.hasCausalFields(
            turnID: turnID, afterItemID: afterItemID,
            causalSeq: causalSeq.map(Int64.init), causalEpoch: causalEpoch.map(Int64.init)
        )
    }
}

extension Array where Element == Item {
    /// Live U7 transcript coordinate mapping: each user input opens a new turn whose effective causal sequence is the
    /// user item's positive `causal_seq` when present, otherwise its transcript `seq`. Following assistant/tool items
    /// of that turn inherit the turn's sequence (unless they carry their own explicit `causal_seq`), so a card anchored
    /// to the turn's user item renders after the assistant reply and before the next user item, matching the shared
    /// fixture turn coordinate. Items before the first loaded user input fall back to their own `seq`.
    nonisolated func u7CausalSequences() -> [String: Int] {
        var map: [String: Int] = [:]
        map.reserveCapacity(count)
        var turnSeq = 0
        for item in sorted(by: { ($0.seq, $0.part) < ($1.seq, $1.part) }) {
            if let explicit = item.causalSeq, explicit > 0 {
                map[item.id] = explicit
                if item.isUserInput { turnSeq = explicit }
                continue
            }
            if item.isUserInput {
                let own = item.seq > 0 ? item.seq : (turnSeq > 0 ? turnSeq : 1)
                turnSeq = own
                map[item.id] = own
            } else if turnSeq > 0 {
                map[item.id] = turnSeq
            } else {
                map[item.id] = item.seq > 0 ? item.seq : 0
            }
        }
        return map
    }

    /// The loaded transcript snapshot as the shared U7 convergence records (positive effective causal sequence only).
    nonisolated func u7Items() -> [U7.Item] {
        let coordinates = u7CausalSequences()
        return compactMap { item in
            let role: U7.Role = item.role == "user" ? .user : .assistant
            let effective = coordinates[item.id] ?? item.effectiveCausalSeq
            if let explicit = item.causalSeq, explicit > 0 {
                return U7.Item(
                    id: item.id, role: role, turn: Int64(Swift.max(item.seq, 0)),
                    causalSeq: Int64(explicit), turnID: item.turnID, date: item.ts
                )
            }
            guard effective > 0 else { return nil }
            return U7.Item(
                id: item.id, role: role, turn: Int64(effective),
                causalSeq: nil, turnID: item.turnID, date: item.ts
            )
        }
    }
}
