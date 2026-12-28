import CoreGraphics
import Foundation

/// Pure recovery policy for `ChatView.rebuildListPreservingPosition`: decides whether rebuilding the inverted
/// `ScrollView` should snap to the newest end, restore a direct pixel offset, or anchor on a visible row, and
/// guards direct-offset restoration from clamping back to the newest end before the rebuilt `LazyVStack` lays out.
public nonisolated enum ChatListRebuildRestore {
    public static let snapTolerance: CGFloat = 5
    public static let directOffsetRestoreFloor: CGFloat = 400

    public enum Plan: Equatable, Sendable {
        case snapToNewest
        case directOffset(gap: CGFloat, fallbackAnchorID: String?)
        case anchorRow(String)
    }

    public static func plan(
        savedGap: CGFloat,
        wasFollowing: Bool,
        viewportHeight: CGFloat,
        anchorID: String?
    ) -> Plan {
        // Only snap to the newest end when the user was genuinely sitting at the bottom (`savedGap <= snapTolerance`).
        // Never snap a scrolled-up reader back to bottom just because `wasFollowing` was still true (e.g. within
        // `ChatFollow.tolerance`).
        if savedGap <= snapTolerance {
            return .snapToNewest
        }
        if savedGap <= max(viewportHeight, directOffsetRestoreFloor) {
            return .directOffset(gap: savedGap, fallbackAnchorID: anchorID)
        }
        if let anchorID {
            return .anchorRow(anchorID)
        }
        return .directOffset(gap: savedGap, fallbackAnchorID: nil)
    }

    /// Returns the target contentOffset.y once the freshly rebuilt `UIScrollView` has laid out enough content height
    /// to reach `savedGap`; returns `nil` while `LazyVStack` is still unmeasured so callers wait instead of clamping
    /// back to `newest` (the bottom).
    public static func directTarget(newest: CGFloat, oldest: CGFloat, savedGap: CGFloat) -> CGFloat? {
        let reachable = oldest - newest
        guard reachable >= savedGap - 1 else { return nil }
        return min(newest + savedGap, oldest)
    }

    /// Last-resort direct offset if retries exhaust with no anchor row: only moves if older content actually measured
    /// past `snapTolerance`, avoiding a clamp to `newest`.
    public static func fallbackDirectTarget(newest: CGFloat, oldest: CGFloat, savedGap: CGFloat) -> CGFloat? {
        let reachable = oldest - newest
        guard reachable > snapTolerance else { return nil }
        return min(newest + savedGap, oldest)
    }
}

/// Bounded automatic older-history paging budget for `ChatView`: caps unattended blank/folded auto-fills per burst
/// without permanently locking upward pagination for the rest of a chat visit or stalling on folded `Background reports`.
public nonisolated struct ChatOlderPagingBudget: Equatable, Sendable {
    public static let defaultLimit = 4
    public static let defaultTurns = 2
    public static let foldedBackgroundTurns = 10

    public private(set) var used: Int = 0
    public private(set) var inFlight: Bool = false
    public let limit: Int

    public init(limit: Int = ChatOlderPagingBudget.defaultLimit) {
        self.limit = limit
    }

    public static func autoFillAllowed(
        used: Int,
        hasMore: Bool,
        loading: Bool,
        limit: Int = ChatOlderPagingBudget.defaultLimit
    ) -> Bool {
        hasMore && !loading && used < limit
    }

    /// Claims one automatic page slot when eligible and no older-page request from this budget is already in flight.
    public mutating func begin(hasMore: Bool, loading: Bool) -> Bool {
        guard !inFlight, Self.autoFillAllowed(used: used, hasMore: hasMore, loading: loading, limit: limit) else {
            return false
        }
        inFlight = true
        used += 1
        return true
    }

    /// Releases the in-flight guard when a claimed older-page request completes or cancels.
    public mutating func finish() {
        inFlight = false
    }

    /// Resets the consecutive auto-fill burst counter when the user initiates a new scroll gesture.
    public mutating func userDragged() {
        used = 0
    }

    /// Resets the consecutive auto-fill burst counter once loaded older rows move the oldest-edge band off screen.
    public mutating func oldestEdgeCleared() {
        used = 0
    }

    /// Resets all budget state on conversation switch or clear.
    public mutating func reset() {
        used = 0
        inFlight = false
    }

    /// Whether a fresh user drag should immediately kick off `prefetchOlder` because the viewport is already sitting
    /// at the oldest loaded rows (where neither `drawnLines` nor `rows.first?.id` changes on another upward pull).
    public func shouldPrefetchOnDrag(
        hasMore: Bool,
        loading: Bool,
        oldestLines: [String],
        drawnLines: [String]
    ) -> Bool {
        guard hasMore, !loading, !inFlight else { return false }
        if oldestLines.isEmpty { return true }
        let drawn = Set(drawnLines)
        return oldestLines.contains { drawn.contains($0) }
    }

    /// Requests a wider turn window (matching the server's 10-turn cap) when paging past folded background activity
    /// so older hubs that slice `turns` before background folding clear consecutive background runs without stalling.
    public static func pageTurns(oldestIsFoldedBackground: Bool) -> Int {
        oldestIsFoldedBackground ? foldedBackgroundTurns : defaultTurns
    }
}
