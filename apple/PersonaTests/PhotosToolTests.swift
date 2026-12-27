import Foundation
import Testing
import UIKit
@testable import Persona
import PersonaWire

@MainActor
@Suite(.serialized)
struct PhotosToolTests {
    // MARK: - Query parsing & validation

    @Test func recentQueryPreservesBackwardCompatibleDefaults() throws {
        let query = try PhotosRecentQuery.parse(.object([:]))
        #expect(query.limit == 20)
        #expect(query.offset == 0)
        #expect(query.days == nil)
        #expect(!query.screenshotsOnly)
        #expect(query.albumID == nil)
        #expect(query.mediaType == nil)
        #expect(!query.favoritesOnly)
        #expect(query.fromDate == nil)
        #expect(query.toDate == nil)
        #expect(!query.includeSize)
    }

    @Test func recentQueryParsesAllExtendedFilters() throws {
        let query = try PhotosRecentQuery.parse(.object([
            "limit": .number(500),
            "offset": .number(40),
            "days": .number(30),
            "screenshots_only": .bool(true),
            "album_id": .string(" album-123 "),
            "media_type": .string("video"),
            "favorites_only": .bool(true),
            "from": .string("2026-10-01T00:00:00Z"),
            "to": .string("2026-10-24T23:59:59Z"),
            "include_size": .bool(true),
        ]))
        #expect(query.limit == 100)
        #expect(query.offset == 40)
        #expect(query.days == 30)
        #expect(query.screenshotsOnly)
        #expect(query.albumID == "album-123")
        #expect(query.mediaType == .video)
        #expect(query.favoritesOnly)
        #expect(query.fromDate != nil)
        #expect(query.toDate != nil)
        #expect(query.includeSize)
    }

    @Test func recentQueryRejectsInvalidArguments() {
        #expect(throws: ToolFailure.self) {
            _ = try PhotosRecentQuery.parse(.object(["offset": .number(-1)]))
        }
        #expect(throws: ToolFailure.self) {
            _ = try PhotosRecentQuery.parse(.object(["days": .number(0)]))
        }
        #expect(throws: ToolFailure.self) {
            _ = try PhotosRecentQuery.parse(.object(["media_type": .string("audio")]))
        }
        #expect(throws: ToolFailure.self) {
            _ = try PhotosRecentQuery.parse(.object(["from": .string("not-a-date")]))
        }
        #expect(throws: ToolFailure.self) {
            _ = try PhotosRecentQuery.parse(.object([
                "from": .string("2026-10-25T00:00:00Z"),
                "to": .string("2026-10-20T00:00:00Z"),
            ]))
        }
    }

    // MARK: - Pagination math

    @Test func paginationWindowComputesTotalHasMoreAndNextOffset() {
        let items = Array(1...50)

        let page1 = PhotosPaginationWindow.slice(items, offset: 0, limit: 20)
        #expect(page1.page == Array(1...20))
        #expect(page1.window.totalCount == 50)
        #expect(page1.window.offset == 0)
        #expect(page1.window.returnedCount == 20)
        #expect(page1.window.hasMore)
        #expect(page1.window.nextOffset == 20)

        let page2 = PhotosPaginationWindow.slice(items, offset: 20, limit: 20)
        #expect(page2.page == Array(21...40))
        #expect(page2.window.hasMore)
        #expect(page2.window.nextOffset == 40)

        let exactLast = PhotosPaginationWindow.slice(items, offset: 40, limit: 10)
        #expect(exactLast.page == Array(41...50))
        #expect(!exactLast.window.hasMore)
        #expect(exactLast.window.nextOffset == nil)

        let partialLast = PhotosPaginationWindow.slice(items, offset: 45, limit: 20)
        #expect(partialLast.page == Array(46...50))
        #expect(partialLast.window.returnedCount == 5)
        #expect(!partialLast.window.hasMore)
        #expect(partialLast.window.nextOffset == nil)

        let pastEnd = PhotosPaginationWindow.slice(items, offset: 60, limit: 20)
        #expect(pastEnd.page.isEmpty)
        #expect(pastEnd.window.totalCount == 50)
        #expect(!pastEnd.window.hasMore)
        #expect(pastEnd.window.nextOffset == nil)

        let empty = PhotosPaginationWindow.slice([Int](), offset: 0, limit: 20)
        #expect(empty.page.isEmpty)
        #expect(empty.window.totalCount == 0)
        #expect(!empty.window.hasMore)
        #expect(empty.window.nextOffset == nil)
    }

    @Test func paginationWindowAvoidsOverflowNearIntMax() {
        let items = Array(1...50)

        let atMax = PhotosPaginationWindow.slice(items, offset: Int.max, limit: 20)
        #expect(atMax.page.isEmpty)
        #expect(atMax.window.totalCount == 50)
        #expect(atMax.window.offset == Int.max)
        #expect(atMax.window.returnedCount == 0)
        #expect(!atMax.window.hasMore)
        #expect(atMax.window.nextOffset == nil)

        let nearMax = PhotosPaginationWindow.slice(items, offset: Int.max - 5, limit: 20)
        #expect(nearMax.page.isEmpty)
        #expect(nearMax.window.totalCount == 50)
        #expect(nearMax.window.offset == Int.max - 5)
        #expect(nearMax.window.returnedCount == 0)
        #expect(!nearMax.window.hasMore)
        #expect(nearMax.window.nextOffset == nil)

        #expect(PhotosPaginationWindow.pageRange(totalCount: 50, offset: Int.max, limit: 20).isEmpty)
        #expect(PhotosPaginationWindow.pageRange(totalCount: 50, offset: Int.max - 5, limit: 20).isEmpty)
        #expect(PhotosPaginationWindow.pageRange(totalCount: 50, offset: 10, limit: Int.max) == 10..<50)

        let overflowingWindow = PhotosPaginationWindow(totalCount: 50, offset: Int.max - 5, returnedCount: 10)
        #expect(!overflowingWindow.hasMore)
        #expect(overflowingWindow.nextOffset == nil)

        let maxTotalHasMore = PhotosPaginationWindow(totalCount: Int.max, offset: Int.max - 5, returnedCount: 3)
        #expect(maxTotalHasMore.hasMore)
        #expect(maxTotalHasMore.nextOffset == Int.max - 2)

        let maxTotalDone = PhotosPaginationWindow(totalCount: Int.max, offset: Int.max - 5, returnedCount: 5)
        #expect(!maxTotalDone.hasMore)
        #expect(maxTotalDone.nextOffset == nil)
    }

    // MARK: - Batch limits & write argument parsing

    @Test func batchParsersEnforceCapsAndDeduplicateInOrder() throws {
        let favorite = try PhotosFavoriteRequest.parse(.object([
            "ids": .array([.string(" a "), .string("b"), .string("a")]),
        ]))
        #expect(favorite.ids == ["a", "b"])
        #expect(favorite.favorite)

        let unfavorite = try PhotosFavoriteRequest.parse(.object([
            "ids": .array([.string("a")]),
            "favorite": .bool(false),
        ]))
        #expect(!unfavorite.favorite)

        let tooManyForFavorite = (1...51).map { JSONValue.string("id_\($0)") }
        #expect(throws: ToolFailure.self) {
            _ = try PhotosFavoriteRequest.parse(.object(["ids": .array(tooManyForFavorite)]))
        }
        #expect(throws: ToolFailure.self) {
            _ = try PhotosDeleteRequest.parse(.object(["ids": .array(tooManyForFavorite)]))
        }
        #expect(throws: ToolFailure.self) {
            _ = try PhotosDeleteRequest.parse(.object(["ids": .array([])]))
        }
        #expect(throws: ToolFailure.self) {
            _ = try PhotosDeleteRequest.parse(.object(["ids": .array([.string("   ")])]))
        }
        #expect(throws: ToolFailure.self) {
            _ = try PhotosDeleteRequest.parse(.object(["ids": .array([.number(123)])]))
        }

        let created = try PhotosAlbumCreateRequest.parse(.object(["title": .string("  Summer Trip  ")]))
        #expect(created.title == "Summer Trip")
        #expect(throws: ToolFailure.self) {
            _ = try PhotosAlbumCreateRequest.parse(.object(["title": .string("   ")]))
        }

        let maxMembership = (1...100).map { JSONValue.string("id_\($0)") }
        let membership = try PhotosAlbumMembershipRequest.parse(.object([
            "album_id": .string("alb_1"),
            "ids": .array(maxMembership),
        ]))
        #expect(membership.albumID == "alb_1")
        #expect(membership.ids.count == 100)

        let tooManyForAlbum = (1...101).map { JSONValue.string("id_\($0)") }
        #expect(throws: ToolFailure.self) {
            _ = try PhotosAlbumMembershipRequest.parse(.object([
                "album_id": .string("alb_1"),
                "ids": .array(tooManyForAlbum),
            ]))
        }
        #expect(throws: ToolFailure.self) {
            _ = try PhotosAlbumMembershipRequest.parse(.object([
                "ids": .array([.string("id_1")]),
            ]))
        }
    }

    @Test func contactSheetRequestEnforcesMax25AndClampsTileSizeAndColumns() throws {
        let req = try PhotosContactSheetRequest.parse(.object([
            "ids": .array([.string("a"), .string("b"), .string("c")]),
            "tile_size": .number(999),
            "columns": .number(1),
        ]))
        #expect(req.ids == ["a", "b", "c"])
        #expect(req.tileSize == 384)
        #expect(req.columns == 2)

        let small = try PhotosContactSheetRequest.parse(.object([
            "ids": .array([.string("a")]),
            "tile_size": .number(32),
        ]))
        #expect(small.tileSize == 128)
        #expect(small.columns == nil)

        let tooMany = (1...26).map { JSONValue.string("id_\($0)") }
        #expect(throws: ToolFailure.self) {
            _ = try PhotosContactSheetRequest.parse(.object(["ids": .array(tooMany)]))
        }
        #expect(throws: ToolFailure.self) {
            _ = try PhotosContactSheetRequest.parse(.object(["ids": .array([])]))
        }
    }

    // MARK: - Contact sheet layout & rendering

    @Test func contactSheetLayoutAutoColumnsAndGeometry() {
        #expect(PhotosContactSheetLayout.autoColumns(for: 1) == 1)
        #expect(PhotosContactSheetLayout.autoColumns(for: 2) == 2)
        #expect(PhotosContactSheetLayout.autoColumns(for: 4) == 2)
        #expect(PhotosContactSheetLayout.autoColumns(for: 5) == 3)
        #expect(PhotosContactSheetLayout.autoColumns(for: 9) == 3)
        #expect(PhotosContactSheetLayout.autoColumns(for: 10) == 4)
        #expect(PhotosContactSheetLayout.autoColumns(for: 16) == 4)
        #expect(PhotosContactSheetLayout.autoColumns(for: 17) == 5)
        #expect(PhotosContactSheetLayout.autoColumns(for: 25) == 5)

        let layout = PhotosContactSheetLayout(itemCount: 6, tileSize: 200, columns: nil, gap: 6, padding: 8)
        #expect(layout.columns == 3)
        #expect(layout.rows == 2)
        // Width: 8*2 + 3*200 + 2*6 = 628, Height: 8*2 + 2*200 + 1*6 = 422
        #expect(layout.canvasSize == CGSize(width: 628, height: 422))
        #expect(layout.tileRect(at: 0) == CGRect(x: 8, y: 8, width: 200, height: 200))
        #expect(layout.tileRect(at: 1) == CGRect(x: 214, y: 8, width: 200, height: 200))
        #expect(layout.tileRect(at: 3) == CGRect(x: 8, y: 214, width: 200, height: 200))
    }

    @Test func contactSheetRendererProducesValidJPEGMatchingCanvasDimensions() throws {
        let format = UIGraphicsImageRendererFormat.default()
        format.scale = 1
        let redTile = UIGraphicsImageRenderer(size: CGSize(width: 160, height: 120), format: format).image { ctx in
            UIColor.systemRed.setFill()
            ctx.fill(CGRect(x: 0, y: 0, width: 160, height: 120))
        }
        let blueTile = UIGraphicsImageRenderer(size: CGSize(width: 120, height: 180), format: format).image { ctx in
            UIColor.systemBlue.setFill()
            ctx.fill(CGRect(x: 0, y: 0, width: 120, height: 180))
        }

        let layout = PhotosContactSheetLayout(itemCount: 3, tileSize: 160, columns: 2)
        let tiles = [
            PhotosContactSheetTile(index: 1, image: redTile),
            PhotosContactSheetTile(index: 2, image: blueTile, videoDurationSeconds: 14.2),
            PhotosContactSheetTile(index: 3, image: nil, missingLabel: "Missing"),
        ]

        let rendered = try #require(PhotosContactSheetRenderer.render(tiles: tiles, layout: layout))
        #expect(rendered.width == Int(layout.canvasSize.width))
        #expect(rendered.height == Int(layout.canvasSize.height))
        #expect(rendered.jpegData.count > 500)
        // Standard JPEG SOI header (0xFF 0xD8 0xFF).
        #expect(rendered.jpegData.prefix(3) == Data([0xFF, 0xD8, 0xFF]))

        let decoded = try #require(UIImage(data: rendered.jpegData))
        #expect(Int((decoded.size.width * decoded.scale).rounded()) == rendered.width)
        #expect(Int((decoded.size.height * decoded.scale).rounded()) == rendered.height)
    }

    // MARK: - Confirmation summaries & autonomous protection

    @Test func deleteConfirmationSummarizesCountTypesDateRangeAndRecoveryNotice() throws {
        let tz = try #require(TimeZone(secondsFromGMT: 0))
        let day1 = Date(timeIntervalSince1970: 1_790_812_800) // 2026-10-01T00:00:00Z
        let day2 = Date(timeIntervalSince1970: 1_792_800_000) // 2026-10-24T00:00:00Z
        let meta: [String: PhotoBriefMetadata] = [
            "p1": PhotoBriefMetadata(id: "p1", mediaType: "image", createdAt: day1, isScreenshot: true),
            "p2": PhotoBriefMetadata(id: "p2", mediaType: "image", createdAt: day2, isScreenshot: false),
            "v1": PhotoBriefMetadata(id: "v1", mediaType: "video", createdAt: day2, isScreenshot: false),
        ]

        let summary = PhotosTool.deleteSummary(ids: ["p1", "p2", "v1"], metadata: meta, timeZone: tz)
        #expect(summary.contains("3"))
        #expect(summary.contains("2"))
        #expect(summary.contains("1"))
        #expect(summary.contains("2026-10-01"))
        #expect(summary.contains("2026-10-24"))
        #expect(summary.contains("30"))

        let withoutCache = PhotosTool.deleteSummary(ids: ["unknown_1", "unknown_2"], metadata: [:], timeZone: tz)
        #expect(withoutCache.contains("2"))
        #expect(withoutCache.contains("30"))
        #expect(!withoutCache.contains("2026-10-01"))
    }

    @Test func albumAndFavoriteConfirmationSummariesUseCachedAlbumTitles() {
        PhotosMetadataCache.shared.clear()
        defer { PhotosMetadataCache.shared.clear() }
        PhotosMetadataCache.shared.record(albums: [(id: "alb_42", title: "Receipts 2026")])

        let addCard = PhotosTool.albumAddConfirmation(.object([
            "album_id": .string("alb_42"),
            "ids": .array([.string("a"), .string("b")]),
        ]))
        #expect(addCard.contains("Receipts 2026"))
        #expect(addCard.contains("2"))

        let removeCard = PhotosTool.albumRemoveConfirmation(.object([
            "album_id": .string("alb_42"),
            "ids": .array([.string("a")]),
        ]))
        #expect(removeCard.contains("Receipts 2026"))
        #expect(removeCard.contains("1"))

        let createCard = PhotosTool.albumCreateConfirmation(.object(["title": .string("Travel")]))
        #expect(createCard.contains("Travel"))

        let favCard = PhotosTool.favoriteConfirmation(.object([
            "ids": .array([.string("a"), .string("b"), .string("c")]),
            "favorite": .bool(true),
        ]))
        #expect(favCard.contains("3"))

        let invalidDelete = PhotosTool.deleteConfirmation(.object(["ids": .array([])]))
        #expect(!invalidDelete.isEmpty)
    }

    @Test func allPhotoWritesAreDeniedAutonomousExecutionAndStillPrompt() async {
        let writeNames = [
            "phone_photos_favorite",
            "phone_photos_album_create",
            "phone_photos_album_add",
            "phone_photos_album_remove",
            "phone_photos_delete",
        ]
        for name in writeNames {
            #expect(!PhoneToolRegistry.hubConfirmedTools.contains(name), "\(name) must never enter hubConfirmedTools")
            #expect(!PhoneToolRegistry.autonomousEligible(name: name, args: .object([:])), "\(name) must never bypass confirmation")
        }

        let photosSource = PhoneDataSource.photos
        let previousEnabled = photosSource.isEnabled
        photosSource.isEnabled = true
        defer { photosSource.isEnabled = previousEnabled }

        let calls: [(String, JSONValue)] = [
            ("phone_photos_favorite", .object(["ids": .array([.string("a")])])),
            ("phone_photos_album_create", .object(["title": .string("Archive")])),
            ("phone_photos_album_add", .object(["album_id": .string("alb_1"), "ids": .array([.string("a")])])),
            ("phone_photos_album_remove", .object(["album_id": .string("alb_1"), "ids": .array([.string("a")])])),
            ("phone_photos_delete", .object(["ids": .array([.string("a")])])),
        ]
        for (name, args) in calls {
            var prompted = false
            let result = await PhoneToolRegistry.call(name: name, args: args, autonomous: true) { _ in
                prompted = true
                return false
            }
            #expect(prompted, "\(name) must show confirmation even when autonomous=true")
            #expect(result.isError)
            #expect(result.content.compactMap(\.text).joined() == "The user declined on the phone.")
        }
    }

    // MARK: - Review draft request, builder & store persistence

    @Test func reviewCreateRequestValidatesGroupsActionsCapsAndDeduplication() throws {
        let req = try PhotoCleanupReviewCreateRequest.parse(.object([
            "summary": .string("Clean up blurry shots and archive receipts"),
            "groups": .array([
                .object([
                    "title": .string("Blurry duplicates"),
                    "reason": .string("Out of focus bursts"),
                    "items": .array([
                        .object(["id": .string("p1"), "reason": .string("Blurry")]),
                        .object(["id": .string("p2")]),
                    ]),
                ]),
                .object([
                    "title": .string("Receipts"),
                    "action": .string("archive"),
                    "target_album_title": .string("Receipts 2026"),
                    "items": .array([
                        .object(["id": .string("p2"), "reason": .string("Duplicate across groups")]),
                        .object(["id": .string("p3"), "reason": .string("Receipt scan")]),
                    ]),
                ]),
            ]),
        ]))
        #expect(req.title == PhotoCleanupReviewCreateRequest.defaultTitle)
        #expect(req.groups.count == 2)
        #expect(req.groups[0].action == .delete)
        #expect(req.groups[1].action == .archive)
        #expect(req.groups[1].targetAlbumTitle == "Receipts 2026")
        // Duplicate p2 across groups stays only in the first group.
        #expect(req.groups[0].items.map(\.id) == ["p1", "p2"])
        #expect(req.groups[1].items.map(\.id) == ["p3"])

        // Archive without album target fails.
        #expect(throws: ToolFailure.self) {
            _ = try PhotoCleanupReviewCreateRequest.parse(.object([
                "groups": .array([
                    .object([
                        "title": .string("Archive missing target"),
                        "action": .string("archive"),
                        "items": .array([.object(["id": .string("p1")])]),
                    ]),
                ]),
            ]))
        }

        // >30 groups fails.
        let thirtyOneGroups = (1...31).map { idx in
            JSONValue.object([
                "title": .string("G\(idx)"),
                "items": .array([.object(["id": .string("id_\(idx)")])]),
            ])
        }
        #expect(throws: ToolFailure.self) {
            _ = try PhotoCleanupReviewCreateRequest.parse(.object(["groups": .array(thirtyOneGroups)]))
        }

        // >300 total items fails.
        let tooManyItems = (1...301).map { idx in
            JSONValue.object(["id": .string("id_\(idx)")])
        }
        #expect(throws: ToolFailure.self) {
            _ = try PhotoCleanupReviewCreateRequest.parse(.object([
                "groups": .array([
                    .object(["title": .string("Huge"), "items": .array(tooManyItems)]),
                ]),
            ]))
        }
    }

    @Test func reviewBuilderFiltersMissingAssetsAndBuildsDeepLink() throws {
        let req = try PhotoCleanupReviewCreateRequest.parse(.object([
            "title": .string("Weekly Cleanup"),
            "summary": .string("2 groups"),
            "groups": .array([
                .object([
                    "title": .string("Screenshots"),
                    "items": .array([
                        .object(["id": .string("p1"), "reason": .string("Old code")]),
                        .object(["id": .string("missing_1")]),
                    ]),
                ]),
                .object([
                    "title": .string("All Missing"),
                    "items": .array([.object(["id": .string("missing_2")])]),
                ]),
            ]),
        ]))

        let resolved: [String: PhotoReviewAssetSnapshot] = [
            "p1": PhotoReviewAssetSnapshot(
                id: "p1",
                mediaType: "image",
                created: "2026-10-20T12:00:00Z",
                fileBytes: 2_400_000,
                durationSeconds: nil
            ),
        ]
        let built = PhotoCleanupReviewBuilder.build(id: "rev_test1", request: req, resolvedAssets: resolved)
        let review = try #require(built.review)
        #expect(review.deepLink == "persona://open/photos-review/rev_test1")
        #expect(review.groups.count == 1)
        #expect(review.totalItemCount == 1)
        #expect(built.missingIDs == ["missing_1", "missing_2"])

        let response = PhotoCleanupReviewBuilder.createResponseJSON(review, missingIDs: built.missingIDs)
        #expect(response["review_id"]?.string == "rev_test1")
        #expect(response["deep_link"]?.string == "persona://open/photos-review/rev_test1")
        #expect(response["valid_count"]?.int == 1)
        #expect(response["group_count"]?.int == 1)
        #expect(response["missing_ids"]?.array?.compactMap(\.string) == ["missing_1", "missing_2"])

        // When zero assets resolve, builder returns nil review.
        let emptyBuild = PhotoCleanupReviewBuilder.build(id: "rev_empty", request: req, resolvedAssets: [:])
        #expect(emptyBuild.review == nil)
        #expect(emptyBuild.missingIDs == ["p1", "missing_1", "missing_2"])
    }

    @Test func reviewStorePersistsUpdatesPrunesAndServesStatusTool() async throws {
        let tempDir = FileManager.default.temporaryDirectory
            .appending(path: "PhotoCleanupReviewStoreTests-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let store = PhotoCleanupReviewStore(directory: tempDir, maxReviews: 3)
        let baseDate = Date(timeIntervalSince1970: 1_792_000_000)

        for idx in 1...5 {
            let timestamp = baseDate.addingTimeInterval(Double(idx * 60))
            let review = PhotoCleanupReview(
                id: "rev_\(idx)",
                createdAt: timestamp,
                updatedAt: timestamp,
                title: "Review \(idx)",
                summary: "Summary \(idx)",
                status: .pending,
                groups: [
                    PhotoCleanupReviewGroup(
                        id: "grp_1",
                        title: "Group \(idx)",
                        reason: "Reason",
                        action: idx % 2 == 0 ? .archive : .delete,
                        targetAlbumTitle: idx % 2 == 0 ? "Archive" : nil,
                        targetAlbumID: nil,
                        items: [
                            PhotoCleanupReviewItem(
                                id: "asset_\(idx)",
                                reason: "Test",
                                mediaType: "image",
                                created: "2026-10-20T00:00:00Z",
                                fileBytes: 1024,
                                durationSeconds: nil
                            ),
                        ]
                    ),
                ],
                result: nil
            )
            try await store.save(review)
        }

        // Pruning retains only the latest 3 reviews (rev_5, rev_4, rev_3).
        let remaining = await store.list(limit: 10)
        #expect(remaining.map(\.id) == ["rev_5", "rev_4", "rev_3"])
        #expect(await store.load(id: "rev_1") == nil)
        #expect(await store.load(id: "rev_2") == nil)

        // Updating status & execution counts persists cleanly.
        let completedAt = baseDate.addingTimeInterval(600)
        let updated = try await store.updateStatus(
            id: "rev_4",
            status: .completed,
            result: PhotoCleanupReviewResult(
                deletedIDs: ["asset_a"],
                archivedIDs: ["asset_4"],
                keptIDs: ["asset_keep"],
                failedIDs: [],
                updatedAt: completedAt
            ),
            now: completedAt
        )
        #expect(updated.status == .completed)

        let reloaded = try #require(await store.load(id: "rev_4"))
        #expect(reloaded.status == .completed)
        #expect(reloaded.result?.deletedIDs == ["asset_a"])
        #expect(reloaded.result?.archivedIDs == ["asset_4"])
        #expect(reloaded.result?.keptIDs == ["asset_keep"])
        #expect(reloaded.result?.failedIDs == [])

        // Status tool returns single review summary and list summary.
        let singleOutput = try await PhotosTool.reviewStatus(.object(["review_id": .string("rev_4")]), store: store)
        let singleText = try #require(singleOutput.first?.text)
        let singleJSON = try JSONDecoder().decode(JSONValue.self, from: Data(singleText.utf8))
        #expect(singleJSON["review_id"]?.string == "rev_4")
        #expect(singleJSON["status"]?.string == "completed")
        #expect(singleJSON["deep_link"]?.string == "persona://open/photos-review/rev_4")
        #expect(singleJSON["deleted_count"]?.int == 1)
        #expect(singleJSON["archived_count"]?.int == 1)
        #expect(singleJSON["kept_count"]?.int == 1)
        #expect(singleJSON["failed_count"]?.int == 0)

        let listOutput = try await PhotosTool.reviewStatus(.object([:]), store: store)
        let listText = try #require(listOutput.first?.text)
        let listJSON = try JSONDecoder().decode(JSONValue.self, from: Data(listText.utf8))
        #expect(listJSON["count"]?.int == 3)
        // rev_4 was updated most recently so it sorts first.
        #expect(listJSON["reviews"]?.array?.first?["review_id"]?.string == "rev_4")

        // Path traversal / invalid IDs are rejected.
        #expect(!PhotoCleanupReviewStore.isValidReviewID("../escape"))
        #expect(!PhotoCleanupReviewStore.isValidReviewID("a/b"))
        #expect(!PhotoCleanupReviewStore.isValidReviewID(""))
        await #expect(throws: ToolFailure.self) {
            _ = try await PhotosTool.reviewStatus(.object(["review_id": .string("../escape")]), store: store)
        }
        await #expect(throws: ToolFailure.self) {
            _ = try await PhotosTool.reviewStatus(.object(["review_id": .string("rev_missing")]), store: store)
        }
    }

    // MARK: - Registry coverage parity

    @Test func photosToolsRegistryParityAndConfirmationContract() {
        let photoTools = PhoneToolRegistry.all.filter { $0.source == .photos }
        let byName = Dictionary(uniqueKeysWithValues: photoTools.map { ($0.spec.name, $0) })

        let readOnlyAndDraftNames = [
            "phone_photos_recent",
            "phone_photos_albums",
            "phone_photo_get",
            "phone_photos_contact_sheet",
            "phone_photos_review_create",
            "phone_photos_review_status",
        ]
        let confirmedWriteNames = [
            "phone_photos_favorite",
            "phone_photos_album_create",
            "phone_photos_album_add",
            "phone_photos_album_remove",
            "phone_photos_delete",
        ]

        #expect(photoTools.count == readOnlyAndDraftNames.count + confirmedWriteNames.count)
        for name in readOnlyAndDraftNames {
            let tool = byName[name]
            #expect(tool != nil, "missing \(name)")
            #expect(tool?.confirmation == nil, "\(name) should not require a text alert confirmation")
        }
        for name in confirmedWriteNames {
            let tool = byName[name]
            #expect(tool != nil, "missing \(name)")
            #expect(tool?.confirmation != nil, "\(name) mutates Photos and must require confirmation")
        }
    }
}
