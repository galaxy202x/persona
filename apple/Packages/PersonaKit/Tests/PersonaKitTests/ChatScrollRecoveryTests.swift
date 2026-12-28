import CoreGraphics
import Testing
@testable import PersonaKit

struct ChatScrollRecoveryTests {
    // MARK: - Bug 1: Idle jump back to bottom on list rebuild / spacing mismatch

    @Test func rebuildDoesNotSnapScrolledReaderToBottomJustBecauseWasFollowingIsTrue() {
        // User scrolled 60 pt up (still within ChatFollow.tolerance = 100 pt so follow.follows == true).
        // A list rebuild must preserve their 60 pt offset rather than snapping back to edge: .top.
        let plan = ChatListRebuildRestore.plan(
            savedGap: 60,
            wasFollowing: true,
            viewportHeight: 780,
            anchorID: "row-mid"
        )
        #expect(plan == .directOffset(gap: 60, fallbackAnchorID: "row-mid"))
    }

    @Test func rebuildOnlySnapsToNewestWhenAlreadyAtBottom() {
        let atBottom = ChatListRebuildRestore.plan(
            savedGap: 0,
            wasFollowing: true,
            viewportHeight: 780,
            anchorID: "newest"
        )
        let tinyJitter = ChatListRebuildRestore.plan(
            savedGap: 4,
            wasFollowing: false,
            viewportHeight: 780,
            anchorID: "newest"
        )
        #expect(atBottom == .snapToNewest)
        #expect(tinyJitter == .snapToNewest)
    }

    @Test func rebuildDirectTargetWaitsInsteadOfClampingToBottomBeforeNewListLaysOut() {
        // Freshly recreated flipped UIScrollView before LazyVStack finishes measuring rows:
        // newest = -80, oldest = -80 (reachable = 0) or partial height (oldest = 40, reachable = 120 < 350).
        #expect(ChatListRebuildRestore.directTarget(newest: -80, oldest: -80, savedGap: 350) == nil)
        #expect(ChatListRebuildRestore.directTarget(newest: -80, oldest: 40, savedGap: 350) == nil)

        // Once the rebuilt scroll view can hold savedGap, directTarget returns the exact offset.
        #expect(ChatListRebuildRestore.directTarget(newest: -80, oldest: 600, savedGap: 350) == 270)
    }

    @Test func rebuildFallbackDirectTargetRefusesToSnapToZeroWhenUnmeasured() {
        #expect(ChatListRebuildRestore.fallbackDirectTarget(newest: -80, oldest: -80, savedGap: 350) == nil)
        #expect(ChatListRebuildRestore.fallbackDirectTarget(newest: -80, oldest: -76, savedGap: 350) == nil)
        // If partial older content did lay out (> snapTolerance), keep the farthest reachable point instead of 0.
        #expect(ChatListRebuildRestore.fallbackDirectTarget(newest: -80, oldest: 120, savedGap: 350) == 120)
    }

    @Test func rebuildFarFromNewestAnchorsOnVisibleRow() {
        let plan = ChatListRebuildRestore.plan(
            savedGap: 1400,
            wasFollowing: false,
            viewportHeight: 780,
            anchorID: "row-42"
        )
        #expect(plan == .anchorRow("row-42"))
    }

    // MARK: - Bug 2: Upward paging stuck on folded Background reports

    @Test func olderPagingResetsAfterUserDragsAgainPastBackgroundReportsBurst() {
        var budget = ChatOlderPagingBudget()

        // First scroll gesture exhausts the 4-page automatic burst on consecutive folded Background reports.
        for _ in 0..<ChatOlderPagingBudget.defaultLimit {
            let started = budget.begin(hasMore: true, loading: false)
            #expect(started)
            budget.finish()
        }
        let blocked = budget.begin(hasMore: true, loading: false)
        #expect(!blocked)

        // User drags up again while still stuck at the Background reports row: budget resets and triggers prefetch.
        budget.userDragged()
        #expect(budget.used == 0)
        #expect(budget.shouldPrefetchOnDrag(
            hasMore: true,
            loading: false,
            oldestLines: ["bg-group-1", "msg-2"],
            drawnLines: ["bg-group-1", "msg-2"]
        ))
        let resumed = budget.begin(hasMore: true, loading: false)
        #expect(resumed)
        budget.finish()
    }

    @Test func olderPagingPreventsConcurrentDoubleCountingBeforeStoreLoadingFlips() {
        var budget = ChatOlderPagingBudget()
        // prefetchOlder() starts a Task before store.isLoadingOlder becomes true; a simultaneous ProgressView.task
        // must not burn a second slot of the burst budget.
        let first = budget.begin(hasMore: true, loading: false)
        #expect(first)
        let duplicate = budget.begin(hasMore: true, loading: false)
        #expect(!duplicate)
        #expect(budget.used == 1)
        budget.finish()
        let second = budget.begin(hasMore: true, loading: false)
        #expect(second)
        #expect(budget.used == 2)
        budget.finish()
    }

    @Test func olderPagingResetsWhenLoadedHistoryPushesOldestEdgeOffScreen() {
        var budget = ChatOlderPagingBudget()
        for _ in 0..<ChatOlderPagingBudget.defaultLimit {
            let started = budget.begin(hasMore: true, loading: false)
            #expect(started)
            budget.finish()
        }
        let capped = budget.begin(hasMore: true, loading: false)
        #expect(!capped)

        // Real history loaded and moved the oldest lines out of the viewport prefetch band.
        budget.oldestEdgeCleared()
        #expect(budget.used == 0)
        let afterClear = budget.begin(hasMore: true, loading: false)
        #expect(afterClear)
        budget.finish()
    }

    @Test func olderPagingPrefetchesOnDragWhenAllLoadedLinesCollapsedOrEmpty() {
        let budget = ChatOlderPagingBudget()
        #expect(budget.shouldPrefetchOnDrag(hasMore: true, loading: false, oldestLines: [], drawnLines: []))
        #expect(!budget.shouldPrefetchOnDrag(hasMore: true, loading: false, oldestLines: ["old-1"], drawnLines: ["new-99"]))
        #expect(!budget.shouldPrefetchOnDrag(hasMore: false, loading: false, oldestLines: ["old-1"], drawnLines: ["old-1"]))
    }

    @Test func olderPagingRequestsWiderTurnWindowWhenOldestRowIsFoldedBackground() {
        // Against Hub v0.24.0, turns=2 slices raw rounds before server background folding, yielding only 2 background
        // rounds per request. Requesting 10 turns clears long consecutive background runs without stalling.
        #expect(ChatOlderPagingBudget.pageTurns(oldestIsFoldedBackground: true) == 10)
        #expect(ChatOlderPagingBudget.pageTurns(oldestIsFoldedBackground: false) == 2)
    }
}
