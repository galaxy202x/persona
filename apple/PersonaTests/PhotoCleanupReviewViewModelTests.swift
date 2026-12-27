import Foundation
#if os(iOS)
import Photos
#endif
import Testing
@testable import Persona

private actor InMemoryPhotoReviewStore: PhotoCleanupReviewStoreProtocol {
    private var reviews: [String: PhotoCleanupReview]
    private(set) var updateCalls: [(id: String, status: PhotoCleanupReviewStatus, result: PhotoCleanupReviewResult?)] = []

    init(reviews: [PhotoCleanupReview] = []) {
        var map: [String: PhotoCleanupReview] = [:]
        for review in reviews {
            map[review.id] = review
        }
        self.reviews = map
    }

    func load(id: String) async -> PhotoCleanupReview? {
        reviews[id]
    }

    @discardableResult
    func updateStatus(
        id: String,
        status: PhotoCleanupReviewStatus,
        result: PhotoCleanupReviewResult?,
        now: Date
    ) async throws -> PhotoCleanupReview {
        guard var review = reviews[id] else {
            throw ToolFailure(.invalidArgument, "no photo cleanup review with id \"\(id)\"")
        }
        review.status = status
        review.result = result
        review.updatedAt = now
        reviews[id] = review
        updateCalls.append((id: id, status: status, result: result))
        return review
    }
}

private actor StubPhotoCleanupExecutor: PhotoCleanupExecutorProtocol {
    private var handler: @Sendable (PhotoCleanupExecutionRequest) async -> PhotoCleanupExecutionOutcome
    private(set) var requests: [PhotoCleanupExecutionRequest] = []

    init(_ handler: @escaping @Sendable (PhotoCleanupExecutionRequest) async -> PhotoCleanupExecutionOutcome) {
        self.handler = handler
    }

    func execute(_ request: PhotoCleanupExecutionRequest) async -> PhotoCleanupExecutionOutcome {
        requests.append(request)
        return await handler(request)
    }

    func setHandler(_ next: @escaping @Sendable (PhotoCleanupExecutionRequest) async -> PhotoCleanupExecutionOutcome) {
        handler = next
    }
}

@MainActor
struct PhotoCleanupReviewViewModelTests {
    nonisolated private static let fixedNow = Date(timeIntervalSince1970: 1_792_500_000)

    private static func makeSampleReview(
        id: String = "rev_sample_1",
        status: PhotoCleanupReviewStatus = .pending,
        result: PhotoCleanupReviewResult? = nil
    ) -> PhotoCleanupReview {
        PhotoCleanupReview(
            id: id,
            createdAt: fixedNow.addingTimeInterval(-300),
            updatedAt: fixedNow.addingTimeInterval(-300),
            title: "Weekly Photo Cleanup",
            summary: "Blurry shots and receipts grouped for review.",
            status: status,
            groups: [
                PhotoCleanupReviewGroup(
                    id: "grp_blurry",
                    title: "Blurry Photos",
                    reason: "Out of focus shots",
                    action: .delete,
                    targetAlbumTitle: nil,
                    targetAlbumID: nil,
                    items: [
                        PhotoCleanupReviewItem(
                            id: "del_1",
                            reason: "Motion blur",
                            mediaType: "image",
                            created: "2026-10-20T08:30:00Z",
                            fileBytes: 3_000_000,
                            durationSeconds: nil
                        ),
                        PhotoCleanupReviewItem(
                            id: "del_2",
                            reason: "Duplicate burst",
                            mediaType: "video",
                            created: "2026-10-20T09:15:00Z",
                            fileBytes: 12_000_000,
                            durationSeconds: 18.4
                        ),
                    ]
                ),
                PhotoCleanupReviewGroup(
                    id: "grp_screenshots",
                    title: "Old Screenshots",
                    reason: "Temporary screenshots",
                    action: .delete,
                    targetAlbumTitle: nil,
                    targetAlbumID: nil,
                    items: [
                        PhotoCleanupReviewItem(
                            id: "del_3",
                            reason: "Expired QR code",
                            mediaType: "image",
                            created: "2026-10-18T12:00:00Z",
                            fileBytes: 1_500_000,
                            durationSeconds: nil
                        ),
                    ]
                ),
                PhotoCleanupReviewGroup(
                    id: "grp_receipts",
                    title: "Travel Receipts",
                    reason: "Keep organized in album",
                    action: .archive,
                    targetAlbumTitle: "Receipts 2026",
                    targetAlbumID: "album_receipts",
                    items: [
                        PhotoCleanupReviewItem(
                            id: "arch_1",
                            reason: "Flight boarding pass",
                            mediaType: "image",
                            created: "2026-10-19T14:20:00Z",
                            fileBytes: 2_000_000,
                            durationSeconds: nil
                        ),
                        PhotoCleanupReviewItem(
                            id: "arch_2",
                            reason: "Hotel invoice",
                            mediaType: "image",
                            created: "2026-10-19T18:00:00Z",
                            fileBytes: 2_500_000,
                            durationSeconds: nil
                        ),
                    ]
                ),
            ],
            result: result
        )
    }

    @Test func loadPendingSelectsAllAndSummarizesFreedSpace() async {
        let store = InMemoryPhotoReviewStore(reviews: [Self.makeSampleReview()])
        let executor = StubPhotoCleanupExecutor { _ in PhotoCleanupExecutionOutcome() }
        let model = PhotoCleanupReviewViewModel(
            reviewID: "rev_sample_1",
            store: store,
            executor: executor,
            clock: { Self.fixedNow }
        )

        await model.load()

        #expect(model.loadState == .loaded)
        #expect(model.canEdit)
        #expect(model.canExecute)
        #expect(model.selectedIDs == Set(["del_1", "del_2", "del_3", "arch_1", "arch_2"]))
        #expect(model.summary.selectedDeleteCount == 3)
        #expect(model.summary.selectedArchiveCount == 2)
        #expect(model.summary.keptCount == 0)
        #expect(model.summary.totalItemCount == 5)
        // Only delete items count toward freed storage (3M + 12M + 1.5M = 16.5M; archive items stay in Photos).
        #expect(model.summary.estimatedFreedBytes == 16_500_000)
        #expect(model.groupState(for: "grp_blurry").mode == .all)
        #expect(model.groupState(for: "grp_receipts").mode == .all)
    }

    @Test func singleToggleAndGroupToggleUpdateSelectionAndBytes() async {
        let store = InMemoryPhotoReviewStore(reviews: [Self.makeSampleReview()])
        let executor = StubPhotoCleanupExecutor { _ in PhotoCleanupExecutionOutcome() }
        let model = PhotoCleanupReviewViewModel(
            reviewID: "rev_sample_1",
            store: store,
            executor: executor,
            clock: { Self.fixedNow }
        )
        await model.load()

        // Single-item deselect transitions group to .partial and subtracts its bytes.
        model.toggleItem("del_2")
        #expect(!model.isSelected("del_2"))
        #expect(model.groupState(for: "grp_blurry") == PhotoCleanupGroupSelectionState(selectedCount: 1, totalCount: 2, mode: .partial))
        #expect(model.summary.selectedDeleteCount == 2)
        #expect(model.summary.keptCount == 1)
        #expect(model.summary.estimatedFreedBytes == 4_500_000)

        // Toggling a partial group selects the whole group again.
        model.toggleGroup("grp_blurry")
        #expect(model.isSelected("del_2"))
        #expect(model.groupState(for: "grp_blurry").mode == .all)
        #expect(model.summary.estimatedFreedBytes == 16_500_000)

        // Toggling a fully selected group clears every item in that group.
        model.toggleGroup("grp_blurry")
        #expect(!model.isSelected("del_1"))
        #expect(!model.isSelected("del_2"))
        #expect(model.groupState(for: "grp_blurry").mode == .none)
        #expect(model.summary.selectedDeleteCount == 1)
        #expect(model.summary.estimatedFreedBytes == 1_500_000)

        // Explicit preview toggle works in both directions.
        model.setItemSelected("del_1", selected: true)
        #expect(model.isSelected("del_1"))
        model.setItemSelected("del_1", selected: false)
        #expect(!model.isSelected("del_1"))

        // Deselecting all disables execution.
        model.deselectAll()
        #expect(!model.canExecute)
        #expect(model.summary.selectedTotalCount == 0)
        #expect(model.summary.keptCount == 5)
        #expect(model.buildExecutionRequest() == nil)
    }

    @Test func executeSelectedMergesDeletesRunsArchivesAndPersistsResult() async throws {
        let tempDir = FileManager.default.temporaryDirectory
            .appending(path: "PhotoCleanupReviewVMTests-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let realStore = PhotoCleanupReviewStore(directory: tempDir)
        try await realStore.save(Self.makeSampleReview(id: "rev_exec_1"))

        let executor = StubPhotoCleanupExecutor { request in
            // Pretend del_3 was already removed locally under full Photos access while others succeed.
            PhotoCleanupExecutionOutcome(
                deletedIDs: request.deleteAssetIDs.filter { $0 != "del_3" },
                archivedIDs: request.archiveGroups.flatMap(\.assetIDs),
                permanentlyMissingIDs: request.deleteAssetIDs.contains("del_3") ? ["del_3"] : [],
                failedIDs: [],
                deleteCancelledByUser: false,
                errorMessage: nil
            )
        }

        let model = PhotoCleanupReviewViewModel(
            reviewID: "rev_exec_1",
            store: realStore,
            executor: executor,
            clock: { Self.fixedNow }
        )
        await model.load()

        // Keep del_2 and arch_2 so keptIDs are verified alongside deleted/archived/failed.
        model.toggleItem("del_2")
        model.toggleItem("arch_2")

        let succeeded = await model.executeSelected()
        #expect(succeeded)

        // Verify executor received a single merged delete batch across delete groups + archive group.
        let sentRequests = await executor.requests
        #expect(sentRequests.count == 1)
        #expect(sentRequests[0].deleteAssetIDs == ["del_1", "del_3"])
        #expect(sentRequests[0].archiveGroups == [
            PhotoCleanupExecutionArchiveGroup(
                groupID: "grp_receipts",
                title: "Travel Receipts",
                targetAlbumID: "album_receipts",
                targetAlbumTitle: "Receipts 2026",
                assetIDs: ["arch_1"]
            ),
        ])

        // Verify persisted review status & result mapping.
        let persisted = try #require(await realStore.load(id: "rev_exec_1"))
        #expect(persisted.status == .completed)
        #expect(persisted.result?.deletedIDs == ["del_1"])
        #expect(persisted.result?.archivedIDs == ["arch_1"])
        #expect(persisted.result?.keptIDs == ["del_2", "arch_2"])
        #expect(persisted.result?.failedIDs == ["del_3"])
        #expect(persisted.result?.updatedAt == Self.fixedNow)

        // Post-completion view model is read-only and blocks re-execution.
        #expect(!model.canEdit)
        #expect(!model.canExecute)
        #expect(model.selectedIDs.isEmpty)
        #expect(model.statusBanner?.tone == .caution)
        let secondRun = await model.executeSelected()
        #expect(!secondRun)
        #expect(await executor.requests.count == 1)
    }

    @Test func systemDeleteCancellationKeepsReviewPendingAndEditable() async {
        let store = InMemoryPhotoReviewStore(reviews: [Self.makeSampleReview(id: "rev_cancel_prompt")])
        let executor = StubPhotoCleanupExecutor { _ in
            PhotoCleanupExecutionOutcome(deleteCancelledByUser: true)
        }
        let model = PhotoCleanupReviewViewModel(
            reviewID: "rev_cancel_prompt",
            store: store,
            executor: executor,
            clock: { Self.fixedNow }
        )
        await model.load()

        let executed = await model.executeSelected()
        #expect(!executed)
        #expect(model.review?.status == .pending)
        #expect(model.canEdit)
        #expect(model.canExecute)
        #expect(model.statusBanner?.tone == .caution)
        #expect(await store.updateCalls.isEmpty)

        // User can adjust selection and retry successfully after cancelling the system prompt.
        await executor.setHandler { req in
            PhotoCleanupExecutionOutcome(
                deletedIDs: req.deleteAssetIDs,
                archivedIDs: req.archiveGroups.flatMap(\.assetIDs)
            )
        }
        model.toggleItem("del_1")
        let retried = await model.executeSelected()
        #expect(retried)
        #expect(model.review?.status == .completed)
        #expect(model.review?.result?.keptIDs == ["del_1"])
    }

    @Test func cancelReviewMarksAllItemsKeptAndPreventsReExecution() async {
        let store = InMemoryPhotoReviewStore(reviews: [Self.makeSampleReview(id: "rev_keep_all")])
        let executor = StubPhotoCleanupExecutor { _ in PhotoCleanupExecutionOutcome() }
        let model = PhotoCleanupReviewViewModel(
            reviewID: "rev_keep_all",
            store: store,
            executor: executor,
            clock: { Self.fixedNow }
        )
        await model.load()

        let cancelled = await model.cancelReview()
        #expect(cancelled)
        #expect(model.review?.status == .cancelled)
        #expect(model.review?.result?.deletedIDs == [])
        #expect(model.review?.result?.archivedIDs == [])
        #expect(model.review?.result?.failedIDs == [])
        #expect(model.review?.result?.keptIDs == ["del_1", "del_2", "del_3", "arch_1", "arch_2"])
        #expect(!model.canEdit)
        #expect(!model.canExecute)
        #expect(await executor.requests.isEmpty)

        // Further cancel/execute/toggle calls are no-ops.
        model.toggleItem("del_1")
        #expect(model.selectedIDs.isEmpty)
        #expect(!(await model.cancelReview()))
        #expect(!(await model.executeSelected()))
        #expect(await store.updateCalls.count == 1)
    }

    @Test func loadingAlreadyCompletedOrMissingReviewBlocksMutation() async {
        let completedResult = PhotoCleanupReviewResult(
            deletedIDs: ["del_1"],
            archivedIDs: ["arch_1"],
            keptIDs: ["del_2", "del_3", "arch_2"],
            failedIDs: [],
            updatedAt: Self.fixedNow
        )
        let completedReview = Self.makeSampleReview(id: "rev_done", status: .completed, result: completedResult)
        let store = InMemoryPhotoReviewStore(reviews: [completedReview])
        let executor = StubPhotoCleanupExecutor { _ in PhotoCleanupExecutionOutcome() }

        let completedModel = PhotoCleanupReviewViewModel(reviewID: "rev_done", store: store, executor: executor)
        await completedModel.load()
        #expect(completedModel.loadState == .loaded)
        #expect(completedModel.selectedIDs.isEmpty)
        #expect(!completedModel.canEdit)
        #expect(!completedModel.canExecute)
        completedModel.toggleGroup("grp_blurry")
        #expect(completedModel.selectedIDs.isEmpty)

        let missingModel = PhotoCleanupReviewViewModel(reviewID: "rev_missing", store: store, executor: executor)
        await missingModel.load()
        #expect(missingModel.loadState == .notFound)
        #expect(missingModel.review == nil)
        #expect(!missingModel.canEdit)
        #expect(!missingModel.canExecute)
    }

    @Test func concurrentExecuteCallIsBlockedByReEntrancyGuard() async {
        let store = InMemoryPhotoReviewStore(reviews: [Self.makeSampleReview(id: "rev_reentrant")])
        let gate = AsyncStream<Void>.makeStream()
        let started = AsyncStream<Void>.makeStream()

        let executor = StubPhotoCleanupExecutor { request in
            started.continuation.yield(())
            for await _ in gate.stream {
                break
            }
            return PhotoCleanupExecutionOutcome(
                deletedIDs: request.deleteAssetIDs,
                archivedIDs: request.archiveGroups.flatMap(\.assetIDs)
            )
        }

        let model = PhotoCleanupReviewViewModel(
            reviewID: "rev_reentrant",
            store: store,
            executor: executor,
            clock: { Self.fixedNow }
        )
        await model.load()

        let firstTask = Task { await model.executeSelected() }
        for await _ in started.stream {
            break
        }

        #expect(model.isExecuting)
        #expect(!model.canEdit)
        #expect(!model.canExecute)
        let secondResult = await model.executeSelected()
        #expect(!secondResult)

        gate.continuation.yield(())
        gate.continuation.finish()
        let firstResult = await firstTask.value
        #expect(firstResult)
        #expect(await executor.requests.count == 1)
    }

    @Test func hubPageRoutingOpensPhotoReviewSheet() {
        let folder = FileManager.default.temporaryDirectory.appending(path: "PhotoReviewRouting-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }

        let app = AppModel(stateFolder: folder)
        let result = app.openHubPage(.photoReview("rev_route_42"), group: "")
        #expect(result == .sheet(.photoReview("rev_route_42")))
        #expect(HubLinkSheet.photoReview("rev_route_42").id == "photo-review/rev_route_42")
    }

    @Test func totalRetryableFailureKeepsReviewPendingAndPreservesSelection() async {
        let store = InMemoryPhotoReviewStore(reviews: [Self.makeSampleReview(id: "rev_all_fail")])
        let limitedError = "Some selected items aren't available with Limited Photos access. Expand access in iOS Settings and try again."
        let executor = StubPhotoCleanupExecutor { request in
            PhotoCleanupExecutionOutcome(
                failedIDs: request.deleteAssetIDs + request.archiveGroups.flatMap(\.assetIDs),
                errorMessage: limitedError
            )
        }
        let model = PhotoCleanupReviewViewModel(
            reviewID: "rev_all_fail",
            store: store,
            executor: executor,
            clock: { Self.fixedNow }
        )
        await model.load()
        model.toggleItem("del_2")
        let expectedSelection = Set(["del_1", "del_3", "arch_1", "arch_2"])
        #expect(model.selectedIDs == expectedSelection)

        let executed = await model.executeSelected()
        #expect(!executed)
        #expect(model.review?.status == .pending)
        #expect(model.canEdit)
        #expect(model.canExecute)
        #expect(model.selectedIDs == expectedSelection)
        #expect(model.statusBanner == PhotoCleanupReviewViewModel.Banner(message: limitedError, tone: .danger))
        #expect(await store.updateCalls.isEmpty)

        // When album creation fails without a custom error message, a clear fallback retry banner is shown.
        await executor.setHandler { request in
            PhotoCleanupExecutionOutcome(
                failedIDs: request.deleteAssetIDs + request.archiveGroups.flatMap(\.assetIDs),
                errorMessage: nil
            )
        }
        let retriedWithNilError = await model.executeSelected()
        #expect(!retriedWithNilError)
        #expect(model.review?.status == .pending)
        #expect(model.selectedIDs == expectedSelection)
        #expect(model.statusBanner?.tone == .danger)
        #expect(!(model.statusBanner?.message.isEmpty ?? true))
        #expect(await store.updateCalls.isEmpty)
    }

    @Test func partialSuccessAndRetryableFailurePersistsProgressThenCompletesOnRetry() async throws {
        let store = InMemoryPhotoReviewStore(reviews: [Self.makeSampleReview(id: "rev_partial_retry")])
        let albumError = "Could not find or create the target album."
        let executor = StubPhotoCleanupExecutor { request in
            // Round 1: del_1 succeeds, del_3 is permanently missing, archive group fails retryably.
            PhotoCleanupExecutionOutcome(
                deletedIDs: request.deleteAssetIDs.filter { $0 == "del_1" },
                archivedIDs: [],
                permanentlyMissingIDs: request.deleteAssetIDs.contains("del_3") ? ["del_3"] : [],
                failedIDs: request.archiveGroups.flatMap(\.assetIDs),
                errorMessage: albumError
            )
        }
        let model = PhotoCleanupReviewViewModel(
            reviewID: "rev_partial_retry",
            store: store,
            executor: executor,
            clock: { Self.fixedNow }
        )
        await model.load()

        // Keep del_2 untouched so we verify unselected items stay unselected across partial retries.
        model.toggleItem("del_2")

        let round1 = await model.executeSelected()
        #expect(!round1)
        #expect(model.review?.status == .pending)
        #expect(model.canEdit)
        #expect(model.canExecute)
        #expect(model.selectedIDs == Set(["arch_1", "arch_2"]))
        #expect(model.statusBanner == PhotoCleanupReviewViewModel.Banner(message: albumError, tone: .caution))

        let persistedPartial = try #require(await store.load(id: "rev_partial_retry"))
        #expect(persistedPartial.status == .pending)
        #expect(persistedPartial.result?.deletedIDs == ["del_1"])
        #expect(persistedPartial.result?.archivedIDs == [])
        #expect(persistedPartial.result?.failedIDs == ["del_3"])
        #expect(persistedPartial.result?.keptIDs == [])

        // Round 2: retry the remaining archive items and verify prior progress merges into .completed.
        await executor.setHandler { request in
            PhotoCleanupExecutionOutcome(
                deletedIDs: request.deleteAssetIDs,
                archivedIDs: request.archiveGroups.flatMap(\.assetIDs)
            )
        }
        let round2 = await model.executeSelected()
        #expect(round2)

        let requests = await executor.requests
        #expect(requests.count == 2)
        #expect(requests[1].deleteAssetIDs.isEmpty)
        #expect(requests[1].archiveGroups.flatMap(\.assetIDs) == ["arch_1", "arch_2"])

        let persistedFinal = try #require(await store.load(id: "rev_partial_retry"))
        #expect(persistedFinal.status == .completed)
        #expect(persistedFinal.result?.deletedIDs == ["del_1"])
        #expect(persistedFinal.result?.archivedIDs == ["arch_1", "arch_2"])
        #expect(persistedFinal.result?.failedIDs == ["del_3"])
        #expect(persistedFinal.result?.keptIDs == ["del_2"])
        #expect(model.selectedIDs.isEmpty)
        #expect(!model.canEdit)
        #expect(model.statusBanner?.tone == .caution)
    }

    @Test func permanentlyMissingOnlyCompletesReviewWithoutBlocking() async throws {
        let store = InMemoryPhotoReviewStore(reviews: [Self.makeSampleReview(id: "rev_perm_missing")])
        let executor = StubPhotoCleanupExecutor { request in
            PhotoCleanupExecutionOutcome(
                permanentlyMissingIDs: request.deleteAssetIDs + request.archiveGroups.flatMap(\.assetIDs)
            )
        }
        let model = PhotoCleanupReviewViewModel(
            reviewID: "rev_perm_missing",
            store: store,
            executor: executor,
            clock: { Self.fixedNow }
        )
        await model.load()
        model.toggleItem("arch_2")

        let completed = await model.executeSelected()
        #expect(completed)

        let persisted = try #require(await store.load(id: "rev_perm_missing"))
        #expect(persisted.status == .completed)
        #expect(persisted.result?.deletedIDs == [])
        #expect(persisted.result?.archivedIDs == [])
        #expect(persisted.result?.failedIDs == ["del_1", "del_2", "del_3", "arch_1"])
        #expect(persisted.result?.keptIDs == ["arch_2"])
        #expect(model.selectedIDs.isEmpty)
        #expect(model.statusBanner?.tone == .caution)
    }

    @Test func loadPendingReviewWithPartialProgressExcludesAlreadyResolvedItems() async {
        let partial = PhotoCleanupReviewResult(
            deletedIDs: ["del_1"],
            archivedIDs: ["arch_1"],
            keptIDs: [],
            failedIDs: ["del_3"],
            updatedAt: Self.fixedNow.addingTimeInterval(-60)
        )
        let review = Self.makeSampleReview(id: "rev_resume_partial", status: .pending, result: partial)
        let store = InMemoryPhotoReviewStore(reviews: [review])
        let executor = StubPhotoCleanupExecutor { _ in PhotoCleanupExecutionOutcome() }
        let model = PhotoCleanupReviewViewModel(
            reviewID: "rev_resume_partial",
            store: store,
            executor: executor,
            clock: { Self.fixedNow }
        )

        await model.load()

        #expect(model.loadState == .loaded)
        #expect(model.canEdit)
        #expect(model.selectedIDs == Set(["del_2", "arch_2"]))
        #expect(!model.isSelected("del_1"))
        #expect(!model.isSelected("arch_1"))
        #expect(!model.isSelected("del_3"))

        // selectAll() also skips already deleted/archived/permanently missing items.
        model.deselectAll()
        model.selectAll()
        #expect(model.selectedIDs == Set(["del_2", "arch_2"]))

        // Cancelling the rest preserves already-executed deletes/archives instead of marking them kept.
        let cancelled = await model.cancelReview()
        #expect(cancelled)
        #expect(model.review?.status == .cancelled)
        #expect(model.review?.result?.deletedIDs == ["del_1"])
        #expect(model.review?.result?.archivedIDs == ["arch_1"])
        #expect(model.review?.result?.failedIDs == ["del_3"])
        #expect(model.review?.result?.keptIDs == ["del_2", "arch_2"])
    }

    @Test func previewLoadKeyChangesWhenLoaderOrMissingStateChanges() {
        let initial = PhotoCleanupPreviewLoadKey(itemID: "asset_1", hasLoader: false, isMissing: false)
        let loaderReady = PhotoCleanupPreviewLoadKey(itemID: "asset_1", hasLoader: true, isMissing: false)
        let markedMissing = PhotoCleanupPreviewLoadKey(itemID: "asset_1", hasLoader: true, isMissing: true)
        let otherItem = PhotoCleanupPreviewLoadKey(itemID: "asset_2", hasLoader: true, isMissing: false)

        #expect(initial != loaderReady)
        #expect(loaderReady != markedMissing)
        #expect(loaderReady != otherItem)
        #expect(loaderReady == PhotoCleanupPreviewLoadKey(itemID: "asset_1", hasLoader: true, isMissing: false))
    }

    #if os(iOS)
    @Test func partitionMissingAssetsDistinguishesAuthorizedFromLimitedAccess() {
        let authorized = PhotoCleanupLibraryExecutor.partitionMissingAssets(
            ["a1", "a2"],
            authorizationStatus: .authorized
        )
        #expect(authorized.permanentlyMissing == ["a1", "a2"])
        #expect(authorized.retryableFailed.isEmpty)
        #expect(authorized.errorMessage == nil)

        let limited = PhotoCleanupLibraryExecutor.partitionMissingAssets(
            ["a1", "a2"],
            authorizationStatus: .limited
        )
        #expect(limited.permanentlyMissing.isEmpty)
        #expect(limited.retryableFailed == ["a1", "a2"])
        #expect(!(limited.errorMessage?.isEmpty ?? true))

        let empty = PhotoCleanupLibraryExecutor.partitionMissingAssets(
            [],
            authorizationStatus: .limited
        )
        #expect(empty.permanentlyMissing.isEmpty)
        #expect(empty.retryableFailed.isEmpty)
        #expect(empty.errorMessage == nil)
    }
    #endif

    @Test func formattingHelpersHandleDurationAndByteCounts() {
        #expect(PhotoCleanupReviewFormatting.videoDuration(nil) == nil)
        #expect(PhotoCleanupReviewFormatting.videoDuration(0) == nil)
        #expect(PhotoCleanupReviewFormatting.videoDuration(0.3) == "0:01")
        #expect(PhotoCleanupReviewFormatting.videoDuration(65.2) == "1:05")
        #expect(PhotoCleanupReviewFormatting.videoDuration(3661) == "1:01:01")
        #expect(PhotoCleanupReviewFormatting.byteSize(nil) == nil)
        #expect(PhotoCleanupReviewFormatting.byteSize(0) == nil)
        #expect(PhotoCleanupReviewFormatting.byteSize(1_500_000) != nil)
        #expect(PhotoCleanupReviewFormatting.createdDisplay(nil) == nil)
        #expect(PhotoCleanupReviewFormatting.createdDisplay("2026-10-20T08:30:00Z") != nil)
    }
}
