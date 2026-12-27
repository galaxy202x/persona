import Foundation
import Observation

// MARK: - Store & execution protocols (pure testable seams)

nonisolated protocol PhotoCleanupReviewStoreProtocol: Sendable {
    func load(id: String) async -> PhotoCleanupReview?
    @discardableResult
    func updateStatus(
        id: String,
        status: PhotoCleanupReviewStatus,
        result: PhotoCleanupReviewResult?,
        now: Date
    ) async throws -> PhotoCleanupReview
}

extension PhotoCleanupReviewStore: PhotoCleanupReviewStoreProtocol {}

nonisolated struct PhotoCleanupExecutionArchiveGroup: Sendable, Equatable {
    var groupID: String
    var title: String
    var targetAlbumID: String?
    var targetAlbumTitle: String?
    var assetIDs: [String]
}

nonisolated struct PhotoCleanupExecutionRequest: Sendable, Equatable {
    var deleteAssetIDs: [String]
    var archiveGroups: [PhotoCleanupExecutionArchiveGroup]

    var isEmpty: Bool {
        deleteAssetIDs.isEmpty && archiveGroups.isEmpty
    }
}

nonisolated struct PhotoCleanupExecutionOutcome: Sendable, Equatable {
    var deletedIDs: [String]
    var archivedIDs: [String]
    var permanentlyMissingIDs: [String]
    var failedIDs: [String]
    var deleteCancelledByUser: Bool
    var errorMessage: String?

    init(
        deletedIDs: [String] = [],
        archivedIDs: [String] = [],
        permanentlyMissingIDs: [String] = [],
        failedIDs: [String] = [],
        deleteCancelledByUser: Bool = false,
        errorMessage: String? = nil
    ) {
        self.deletedIDs = deletedIDs
        self.archivedIDs = archivedIDs
        self.permanentlyMissingIDs = permanentlyMissingIDs
        self.failedIDs = failedIDs
        self.deleteCancelledByUser = deleteCancelledByUser
        self.errorMessage = errorMessage
    }
}

nonisolated protocol PhotoCleanupExecutorProtocol: Sendable {
    func execute(_ request: PhotoCleanupExecutionRequest) async -> PhotoCleanupExecutionOutcome
}

// MARK: - Selection summary & pure formatting helpers

nonisolated struct PhotoCleanupSelectionSummary: Sendable, Equatable {
    static let empty = PhotoCleanupSelectionSummary(
        selectedDeleteCount: 0,
        selectedArchiveCount: 0,
        keptCount: 0,
        totalItemCount: 0,
        estimatedFreedBytes: 0
    )

    var selectedDeleteCount: Int
    var selectedArchiveCount: Int
    var keptCount: Int
    var totalItemCount: Int
    var estimatedFreedBytes: Int64

    var selectedTotalCount: Int {
        selectedDeleteCount + selectedArchiveCount
    }

    var hasSelection: Bool {
        selectedTotalCount > 0
    }
}

nonisolated struct PhotoCleanupGroupSelectionState: Sendable, Equatable {
    enum Mode: Sendable, Equatable {
        case none
        case partial
        case all
    }

    static let empty = PhotoCleanupGroupSelectionState(selectedCount: 0, totalCount: 0, mode: .none)

    var selectedCount: Int
    var totalCount: Int
    var mode: Mode
}

nonisolated struct PhotoCleanupReviewPreviewSelection: Identifiable, Sendable, Equatable {
    var groupID: String
    var groupTitle: String
    var groupReason: String?
    var action: PhotoCleanupReviewAction
    var targetAlbumTitle: String?
    var item: PhotoCleanupReviewItem

    var id: String { item.id }
}

nonisolated enum PhotoCleanupReviewFormatting {
    private static let isoWithFractional = Date.ISO8601FormatStyle(includingFractionalSeconds: true)
    private static let isoPlain = Date.ISO8601FormatStyle(includingFractionalSeconds: false)

    static func byteSize(_ bytes: Int64?) -> String? {
        guard let bytes, bytes > 0 else { return nil }
        return bytes.formatted(.byteCount(style: .file))
    }

    static func videoDuration(_ seconds: Double?) -> String? {
        guard let seconds, seconds.isFinite, seconds > 0 else { return nil }
        let rounded = max(1, Int(seconds.rounded()))
        let hours = rounded / 3600
        let minutes = (rounded % 3600) / 60
        let secs = rounded % 60
        if hours > 0 {
            return String(format: "%d:%02d:%02d", hours, minutes, secs)
        }
        return String(format: "%d:%02d", minutes, secs)
    }

    static func createdDisplay(_ isoString: String?) -> String? {
        guard let isoString, !isoString.isEmpty else { return nil }
        let parsed = (try? isoWithFractional.parse(isoString)) ?? (try? isoPlain.parse(isoString))
        guard let parsed else { return isoString }
        return parsed.formatted(date: .abbreviated, time: .shortened)
    }

    static func deduplicatedOrdered(_ ids: [String]) -> [String] {
        var seen = Set<String>()
        var ordered: [String] = []
        ordered.reserveCapacity(ids.count)
        for id in ids where seen.insert(id).inserted {
            ordered.append(id)
        }
        return ordered
    }
}

// MARK: - Default executor bridge

nonisolated enum PhotoCleanupDefaultExecutorFactory {
    static func make() -> any PhotoCleanupExecutorProtocol {
        #if os(iOS)
        PhotoCleanupLibraryExecutor()
        #else
        PhotoCleanupUnsupportedExecutor()
        #endif
    }
}

#if !os(iOS)
nonisolated struct PhotoCleanupUnsupportedExecutor: PhotoCleanupExecutorProtocol {
    func execute(_ request: PhotoCleanupExecutionRequest) async -> PhotoCleanupExecutionOutcome {
        PhotoCleanupExecutionOutcome(
            errorMessage: String(localized: "Photo cleanup execution is only available on iPhone and iPad.")
        )
    }
}
#endif

// MARK: - Observable review view model

@MainActor @Observable
final class PhotoCleanupReviewViewModel {
    enum LoadState: Equatable {
        case idle
        case loading
        case loaded
        case notFound
    }

    struct Banner: Equatable {
        enum Tone: Equatable {
            case neutral
            case caution
            case danger
        }

        var message: String
        var tone: Tone
    }

    let reviewID: String
    private(set) var loadState: LoadState = .idle
    private(set) var review: PhotoCleanupReview?
    private(set) var selectedIDs: Set<String> = []
    private(set) var missingAssetIDs: Set<String> = []
    private(set) var isExecuting = false
    private(set) var statusBanner: Banner?
    private(set) var summary: PhotoCleanupSelectionSummary = .empty
    private(set) var groupStates: [String: PhotoCleanupGroupSelectionState] = [:]

    @ObservationIgnored private let store: any PhotoCleanupReviewStoreProtocol
    @ObservationIgnored private let executor: any PhotoCleanupExecutorProtocol
    @ObservationIgnored private let clock: @Sendable () -> Date

    /// Keep `init` strictly trivial (assignments only) so SwiftUI `@State` construction obeys P3.
    init(
        reviewID: String,
        store: any PhotoCleanupReviewStoreProtocol = PhotoCleanupReviewStore.shared,
        executor: any PhotoCleanupExecutorProtocol = PhotoCleanupDefaultExecutorFactory.make(),
        clock: @escaping @Sendable () -> Date = { Date() }
    ) {
        self.reviewID = reviewID
        self.store = store
        self.executor = executor
        self.clock = clock
    }

    var canEdit: Bool {
        review?.status == .pending && !isExecuting
    }

    var canExecute: Bool {
        canEdit && summary.hasSelection
    }

    var allAssetIDs: [String] {
        guard let review else { return [] }
        return PhotoCleanupReviewFormatting.deduplicatedOrdered(
            review.groups.flatMap { $0.items.map(\.id) }
        )
    }

    func load() async {
        guard loadState != .loading else { return }
        loadState = .loading
        statusBanner = nil

        guard let loaded = await store.load(id: reviewID) else {
            review = nil
            selectedIDs = []
            missingAssetIDs = []
            recomputeDerivedState()
            loadState = .notFound
            return
        }

        review = loaded
        if loaded.status == .pending {
            let resolved = Self.resolvedIDs(from: loaded.result)
            selectedIDs = Set(
                loaded.groups
                    .flatMap { $0.items.map(\.id) }
                    .filter { !resolved.contains($0) }
            )
        } else {
            selectedIDs = []
        }
        recomputeDerivedState()
        loadState = .loaded
    }

    func markMissingAssets(_ ids: Set<String>) {
        if missingAssetIDs != ids {
            missingAssetIDs = ids
        }
    }

    func isSelected(_ itemID: String) -> Bool {
        selectedIDs.contains(itemID)
    }

    func isMissing(_ itemID: String) -> Bool {
        missingAssetIDs.contains(itemID)
    }

    func groupState(for groupID: String) -> PhotoCleanupGroupSelectionState {
        groupStates[groupID] ?? .empty
    }

    func toggleItem(_ itemID: String) {
        guard canEdit else { return }
        if selectedIDs.contains(itemID) {
            selectedIDs.remove(itemID)
        } else {
            selectedIDs.insert(itemID)
        }
        statusBanner = nil
        recomputeDerivedState()
    }

    func setItemSelected(_ itemID: String, selected: Bool) {
        guard canEdit else { return }
        if selected {
            selectedIDs.insert(itemID)
        } else {
            selectedIDs.remove(itemID)
        }
        statusBanner = nil
        recomputeDerivedState()
    }

    func toggleGroup(_ groupID: String) {
        guard canEdit, let group = review?.groups.first(where: { $0.id == groupID }) else { return }
        let ids = group.items.map(\.id)
        let allSelected = !ids.isEmpty && ids.allSatisfy { selectedIDs.contains($0) }
        if allSelected {
            for id in ids { selectedIDs.remove(id) }
        } else {
            for id in ids { selectedIDs.insert(id) }
        }
        statusBanner = nil
        recomputeDerivedState()
    }

    func selectAll() {
        guard canEdit, let review else { return }
        let resolved = Self.resolvedIDs(from: review.result)
        selectedIDs = Set(
            review.groups
                .flatMap { $0.items.map(\.id) }
                .filter { !resolved.contains($0) }
        )
        statusBanner = nil
        recomputeDerivedState()
    }

    func deselectAll() {
        guard canEdit else { return }
        selectedIDs = []
        statusBanner = nil
        recomputeDerivedState()
    }

    func dismissBanner() {
        statusBanner = nil
    }

    func buildExecutionRequest() -> PhotoCleanupExecutionRequest? {
        guard let review else { return nil }
        var deleteIDs: [String] = []
        var archiveGroups: [PhotoCleanupExecutionArchiveGroup] = []

        for group in review.groups {
            let picked = PhotoCleanupReviewFormatting.deduplicatedOrdered(
                group.items.map(\.id).filter { selectedIDs.contains($0) }
            )
            guard !picked.isEmpty else { continue }
            switch group.action {
            case .delete:
                deleteIDs.append(contentsOf: picked)
            case .archive:
                archiveGroups.append(PhotoCleanupExecutionArchiveGroup(
                    groupID: group.id,
                    title: group.title,
                    targetAlbumID: group.targetAlbumID,
                    targetAlbumTitle: group.targetAlbumTitle,
                    assetIDs: picked
                ))
            }
        }

        let request = PhotoCleanupExecutionRequest(
            deleteAssetIDs: PhotoCleanupReviewFormatting.deduplicatedOrdered(deleteIDs),
            archiveGroups: archiveGroups
        )
        return request.isEmpty ? nil : request
    }

    @discardableResult
    func executeSelected() async -> Bool {
        guard canExecute, let current = review, let request = buildExecutionRequest() else {
            return false
        }

        isExecuting = true
        statusBanner = nil
        defer { isExecuting = false }

        let outcome = await executor.execute(request)

        if outcome.deleteCancelledByUser
            && outcome.deletedIDs.isEmpty
            && outcome.archivedIDs.isEmpty
            && outcome.permanentlyMissingIDs.isEmpty
            && outcome.failedIDs.isEmpty {
            statusBanner = Banner(
                message: String(localized: "Delete was cancelled. No photos were removed; adjust your selection or try again."),
                tone: .caution
            )
            return false
        }

        let roundDeleted = PhotoCleanupReviewFormatting.deduplicatedOrdered(outcome.deletedIDs)
        let roundArchived = PhotoCleanupReviewFormatting.deduplicatedOrdered(outcome.archivedIDs)
        let roundSucceededSet = Set(roundDeleted).union(roundArchived)
        let roundPermanentlyMissing = PhotoCleanupReviewFormatting.deduplicatedOrdered(
            outcome.permanentlyMissingIDs.filter { !roundSucceededSet.contains($0) }
        )
        let roundResolvedSet = roundSucceededSet.union(roundPermanentlyMissing)
        let retryableFailed = PhotoCleanupReviewFormatting.deduplicatedOrdered(
            outcome.failedIDs.filter { !roundResolvedSet.contains($0) }
        )

        let priorDeleted = current.result?.deletedIDs ?? []
        let priorArchived = current.result?.archivedIDs ?? []
        let priorPermanentlyMissing = current.result?.failedIDs ?? []

        let mergedDeleted = PhotoCleanupReviewFormatting.deduplicatedOrdered(priorDeleted + roundDeleted)
        let mergedArchived = PhotoCleanupReviewFormatting.deduplicatedOrdered(priorArchived + roundArchived)
        let mergedSucceededSet = Set(mergedDeleted).union(mergedArchived)
        let mergedPermanentlyMissing = PhotoCleanupReviewFormatting.deduplicatedOrdered(
            (priorPermanentlyMissing + roundPermanentlyMissing).filter { !mergedSucceededSet.contains($0) }
        )
        let mergedResolvedSet = mergedSucceededSet.union(mergedPermanentlyMissing)

        let allIDs = PhotoCleanupReviewFormatting.deduplicatedOrdered(
            current.groups.flatMap { $0.items.map(\.id) }
        )
        let allIDSet = Set(allIDs)
        let hasRoundProgress = !roundDeleted.isEmpty || !roundArchived.isEmpty || !roundPermanentlyMissing.isEmpty

        if !retryableFailed.isEmpty {
            let failureMessage: String
            if let errorMessage = outcome.errorMessage, !errorMessage.isEmpty {
                failureMessage = errorMessage
            } else if hasRoundProgress {
                failureMessage = String(
                    localized: "Some selected items could not be updated. Completed changes were saved; adjust your selection or try again."
                )
            } else {
                failureMessage = String(
                    localized: "Could not complete the cleanup. Check Photos access or try again."
                )
            }

            if hasRoundProgress {
                let completedAt = clock()
                let partialResult = PhotoCleanupReviewResult(
                    deletedIDs: mergedDeleted,
                    archivedIDs: mergedArchived,
                    keptIDs: [],
                    failedIDs: mergedPermanentlyMissing,
                    updatedAt: completedAt
                )
                let nextSelectedIDs = selectedIDs
                    .subtracting(mergedResolvedSet)
                    .union(retryableFailed.filter { allIDSet.contains($0) })
                do {
                    let updated = try await store.updateStatus(
                        id: current.id,
                        status: .pending,
                        result: partialResult,
                        now: completedAt
                    )
                    review = updated
                    selectedIDs = nextSelectedIDs
                    recomputeDerivedState()
                    statusBanner = Banner(message: failureMessage, tone: .caution)
                } catch {
                    selectedIDs = nextSelectedIDs
                    recomputeDerivedState()
                    statusBanner = Banner(
                        message: outcome.errorMessage ?? error.localizedDescription,
                        tone: .danger
                    )
                }
            } else {
                statusBanner = Banner(message: failureMessage, tone: .danger)
            }
            return false
        }

        if !hasRoundProgress,
           let errorMessage = outcome.errorMessage, !errorMessage.isEmpty {
            statusBanner = Banner(message: errorMessage, tone: .danger)
            return false
        }

        let kept = allIDs.filter { !mergedResolvedSet.contains($0) }
        let completedAt = clock()
        let result = PhotoCleanupReviewResult(
            deletedIDs: mergedDeleted,
            archivedIDs: mergedArchived,
            keptIDs: kept,
            failedIDs: mergedPermanentlyMissing,
            updatedAt: completedAt
        )

        do {
            let updated = try await store.updateStatus(
                id: current.id,
                status: .completed,
                result: result,
                now: completedAt
            )
            review = updated
            selectedIDs = []
            recomputeDerivedState()
            if !mergedPermanentlyMissing.isEmpty {
                let message = outcome.errorMessage
                    ?? String(localized: "Some items could not be updated because they are no longer available in Photos.")
                statusBanner = Banner(message: message, tone: .caution)
            }
            return true
        } catch {
            statusBanner = Banner(message: error.localizedDescription, tone: .danger)
            return false
        }
    }

    @discardableResult
    func cancelReview() async -> Bool {
        guard canEdit, let current = review else { return false }

        isExecuting = true
        statusBanner = nil
        defer { isExecuting = false }

        let allIDs = PhotoCleanupReviewFormatting.deduplicatedOrdered(
            current.groups.flatMap { $0.items.map(\.id) }
        )
        let priorDeleted = PhotoCleanupReviewFormatting.deduplicatedOrdered(current.result?.deletedIDs ?? [])
        let priorArchived = PhotoCleanupReviewFormatting.deduplicatedOrdered(current.result?.archivedIDs ?? [])
        let priorSucceeded = Set(priorDeleted).union(priorArchived)
        let priorPermanentlyMissing = PhotoCleanupReviewFormatting.deduplicatedOrdered(
            (current.result?.failedIDs ?? []).filter { !priorSucceeded.contains($0) }
        )
        let resolved = priorSucceeded.union(priorPermanentlyMissing)
        let kept = allIDs.filter { !resolved.contains($0) }

        let cancelledAt = clock()
        let result = PhotoCleanupReviewResult(
            deletedIDs: priorDeleted,
            archivedIDs: priorArchived,
            keptIDs: kept,
            failedIDs: priorPermanentlyMissing,
            updatedAt: cancelledAt
        )

        do {
            let updated = try await store.updateStatus(
                id: current.id,
                status: .cancelled,
                result: result,
                now: cancelledAt
            )
            review = updated
            selectedIDs = []
            recomputeDerivedState()
            return true
        } catch {
            statusBanner = Banner(message: error.localizedDescription, tone: .danger)
            return false
        }
    }

    // MARK: - Derived state (P4: computed on mutation, never inside View.body)

    private static func resolvedIDs(from result: PhotoCleanupReviewResult?) -> Set<String> {
        guard let result else { return [] }
        return Set(result.deletedIDs)
            .union(result.archivedIDs)
            .union(result.failedIDs)
    }

    private func recomputeDerivedState() {
        guard let review else {
            summary = .empty
            groupStates = [:]
            return
        }

        var selectedDeleteCount = 0
        var selectedArchiveCount = 0
        var totalItemCount = 0
        var estimatedFreedBytes: Int64 = 0
        var nextGroupStates: [String: PhotoCleanupGroupSelectionState] = [:]
        var countedIDs = Set<String>()

        for group in review.groups {
            var groupSelected = 0
            for item in group.items {
                let isPicked = selectedIDs.contains(item.id)
                if isPicked {
                    groupSelected += 1
                }
                guard countedIDs.insert(item.id).inserted else { continue }
                totalItemCount += 1
                if isPicked {
                    switch group.action {
                    case .delete:
                        selectedDeleteCount += 1
                        if let bytes = item.fileBytes, bytes > 0 {
                            estimatedFreedBytes += bytes
                        }
                    case .archive:
                        selectedArchiveCount += 1
                    }
                }
            }

            let mode: PhotoCleanupGroupSelectionState.Mode
            if groupSelected == 0 {
                mode = .none
            } else if groupSelected >= group.items.count {
                mode = .all
            } else {
                mode = .partial
            }
            nextGroupStates[group.id] = PhotoCleanupGroupSelectionState(
                selectedCount: groupSelected,
                totalCount: group.items.count,
                mode: mode
            )
        }

        let keptCount = max(0, totalItemCount - selectedDeleteCount - selectedArchiveCount)
        summary = PhotoCleanupSelectionSummary(
            selectedDeleteCount: selectedDeleteCount,
            selectedArchiveCount: selectedArchiveCount,
            keptCount: keptCount,
            totalItemCount: totalItemCount,
            estimatedFreedBytes: estimatedFreedBytes
        )
        groupStates = nextGroupStates
    }
}
