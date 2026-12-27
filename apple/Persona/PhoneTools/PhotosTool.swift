import AVFoundation
import CoreGraphics
import Foundation
import ImageIO
import os
import Photos
import UIKit
import PersonaWire

// MARK: - Query, pagination & write request models

nonisolated enum PhotosMediaFilter: String, Sendable, Equatable {
    case image
    case video
}

nonisolated struct PhotosRecentQuery: Sendable, Equatable {
    static let defaultLimit = 20
    static let maxLimit = 100
    static let maxDays = 3650

    var limit: Int
    var offset: Int
    var days: Int?
    var screenshotsOnly: Bool
    var albumID: String?
    var mediaType: PhotosMediaFilter?
    var favoritesOnly: Bool
    var fromDate: Date?
    var toDate: Date?
    var includeSize: Bool

    static func parse(_ args: JSONValue) throws -> PhotosRecentQuery {
        let limit = ToolArgs.int(args, "limit", fallback: defaultLimit, min: 1, max: maxLimit)

        let offset: Int
        if let rawOffset = args["offset"], rawOffset != .null {
            guard let parsed = rawOffset.int, parsed >= 0 else {
                throw ToolFailure(.invalidArgument, "offset must be an integer >= 0")
            }
            offset = parsed
        } else {
            offset = 0
        }

        let days: Int?
        if let rawDays = args["days"], rawDays != .null {
            guard let parsed = rawDays.int, parsed >= 1 else {
                throw ToolFailure(.invalidArgument, "days must be an integer >= 1")
            }
            days = min(parsed, maxDays)
        } else {
            days = nil
        }

        let screenshotsOnly = ToolArgs.bool(args, "screenshots_only") ?? false
        let albumID = ToolArgs.string(args, "album_id")
        let favoritesOnly = ToolArgs.bool(args, "favorites_only") ?? false
        let includeSize = ToolArgs.bool(args, "include_size") ?? false

        let mediaType: PhotosMediaFilter?
        if let rawType = args["media_type"], rawType != .null {
            guard let str = rawType.string?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(),
                  let parsed = PhotosMediaFilter(rawValue: str) else {
                throw ToolFailure(.invalidArgument, "media_type must be \"image\" or \"video\"")
            }
            mediaType = parsed
        } else {
            mediaType = nil
        }

        let fromDate = try ToolDate.parse(ToolArgs.string(args, "from"))
        let toDate = try ToolDate.parse(ToolArgs.string(args, "to"))
        if let fromDate, let toDate, fromDate > toDate {
            throw ToolFailure(.invalidArgument, "from must be before or equal to to")
        }

        return PhotosRecentQuery(
            limit: limit,
            offset: offset,
            days: days,
            screenshotsOnly: screenshotsOnly,
            albumID: albumID,
            mediaType: mediaType,
            favoritesOnly: favoritesOnly,
            fromDate: fromDate,
            toDate: toDate,
            includeSize: includeSize
        )
    }
}

nonisolated struct PhotosPaginationWindow: Sendable, Equatable {
    var totalCount: Int
    var offset: Int
    var returnedCount: Int

    var hasMore: Bool {
        let safeTotal = max(0, totalCount)
        let safeOffset = max(0, offset)
        let safeReturned = max(0, returnedCount)
        guard safeOffset < safeTotal else { return false }
        return safeReturned < safeTotal - safeOffset
    }

    var nextOffset: Int? {
        guard hasMore else { return nil }
        return max(0, offset) + max(0, returnedCount)
    }

    static func pageRange(totalCount: Int, offset: Int, limit: Int) -> Range<Int> {
        let safeTotal = max(0, totalCount)
        let safeOffset = max(0, offset)
        let safeLimit = max(1, limit)
        let start = min(safeOffset, safeTotal)
        let available = safeTotal - start
        let pageCount = min(safeLimit, available)
        return start..<(start + pageCount)
    }

    static func slice<T>(_ items: [T], offset: Int, limit: Int) -> (page: [T], window: PhotosPaginationWindow) {
        let safeOffset = max(0, offset)
        let range = pageRange(totalCount: items.count, offset: safeOffset, limit: limit)
        let page = range.isEmpty ? [] : Array(items[range])
        return (page, PhotosPaginationWindow(totalCount: items.count, offset: safeOffset, returnedCount: page.count))
    }
}

nonisolated enum PhotosIDBatchParser {
    static func parseIDs(_ args: JSONValue, key: String = "ids", maxCount: Int) throws -> [String] {
        guard let raw = args[key]?.array else {
            throw ToolFailure(.invalidArgument, "\(key) is required and must be an array of asset IDs")
        }
        guard !raw.isEmpty else {
            throw ToolFailure(.invalidArgument, "\(key) must contain between 1 and \(maxCount) asset IDs")
        }
        guard raw.count <= maxCount else {
            throw ToolFailure(.invalidArgument, "\(key) exceeds maximum batch size of \(maxCount) (got \(raw.count))")
        }
        var seen = Set<String>()
        var result: [String] = []
        result.reserveCapacity(raw.count)
        for (index, entry) in raw.enumerated() {
            guard case .string(let rawID) = entry else {
                throw ToolFailure(.invalidArgument, "\(key)[\(index)] must be a string")
            }
            let trimmed = rawID.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !trimmed.isEmpty else {
                throw ToolFailure(.invalidArgument, "\(key)[\(index)] must not be empty")
            }
            if seen.insert(trimmed).inserted {
                result.append(trimmed)
            }
        }
        return result
    }
}

nonisolated struct PhotosContactSheetRequest: Sendable, Equatable {
    var ids: [String]
    var tileSize: Int
    var columns: Int?

    static func parse(_ args: JSONValue) throws -> PhotosContactSheetRequest {
        let ids = try PhotosIDBatchParser.parseIDs(args, maxCount: PhotosContactSheetLayout.maxItems)
        let tileSize = ToolArgs.int(
            args,
            "tile_size",
            fallback: PhotosContactSheetLayout.defaultTileSize,
            min: PhotosContactSheetLayout.minTileSize,
            max: PhotosContactSheetLayout.maxTileSize
        )
        let columns: Int?
        if let rawColumns = args["columns"], rawColumns != .null {
            guard let parsed = rawColumns.int else {
                throw ToolFailure(.invalidArgument, "columns must be an integer between 2 and 5")
            }
            columns = max(PhotosContactSheetLayout.minColumns, min(parsed, PhotosContactSheetLayout.maxColumns))
        } else {
            columns = nil
        }
        return PhotosContactSheetRequest(ids: ids, tileSize: tileSize, columns: columns)
    }
}

nonisolated struct PhotosFavoriteRequest: Sendable, Equatable {
    static let maxBatch = 50
    var ids: [String]
    var favorite: Bool

    static func parse(_ args: JSONValue) throws -> PhotosFavoriteRequest {
        let ids = try PhotosIDBatchParser.parseIDs(args, maxCount: maxBatch)
        let favorite: Bool
        if let rawFavorite = args["favorite"], rawFavorite != .null {
            guard let parsed = rawFavorite.bool else {
                throw ToolFailure(.invalidArgument, "favorite must be a boolean")
            }
            favorite = parsed
        } else {
            favorite = true
        }
        return PhotosFavoriteRequest(ids: ids, favorite: favorite)
    }
}

nonisolated struct PhotosAlbumCreateRequest: Sendable, Equatable {
    static let maxTitleLength = 200
    var title: String

    static func parse(_ args: JSONValue) throws -> PhotosAlbumCreateRequest {
        guard let title = ToolArgs.string(args, "title") else {
            throw ToolFailure(.invalidArgument, "title is required and must be a non-empty string")
        }
        guard title.count <= maxTitleLength else {
            throw ToolFailure(.invalidArgument, "title must be at most \(maxTitleLength) characters")
        }
        return PhotosAlbumCreateRequest(title: title)
    }
}

nonisolated struct PhotosAlbumMembershipRequest: Sendable, Equatable {
    static let maxBatch = 100
    var albumID: String
    var ids: [String]

    static func parse(_ args: JSONValue) throws -> PhotosAlbumMembershipRequest {
        guard let albumID = ToolArgs.string(args, "album_id") else {
            throw ToolFailure(.invalidArgument, "album_id is required")
        }
        let ids = try PhotosIDBatchParser.parseIDs(args, maxCount: maxBatch)
        return PhotosAlbumMembershipRequest(albumID: albumID, ids: ids)
    }
}

nonisolated struct PhotosDeleteRequest: Sendable, Equatable {
    static let maxBatch = 50
    var ids: [String]

    static func parse(_ args: JSONValue) throws -> PhotosDeleteRequest {
        let ids = try PhotosIDBatchParser.parseIDs(args, maxCount: maxBatch)
        return PhotosDeleteRequest(ids: ids)
    }
}

// MARK: - Bounded metadata cache for non-blocking confirmation summaries (P1 / P11)

nonisolated struct PhotoBriefMetadata: Sendable, Equatable {
    var id: String
    var mediaType: String
    var createdAt: Date?
    var isScreenshot: Bool
}

nonisolated final class PhotosMetadataCache: Sendable {
    static let shared = PhotosMetadataCache()
    static let maxPhotoEntries = 2000
    static let maxAlbumEntries = 200

    private struct State: Sendable {
        var photos: [String: PhotoBriefMetadata] = [:]
        var photoOrder: [String] = []
        var albums: [String: String] = [:]
        var albumOrder: [String] = []
    }

    private let storage = OSAllocatedUnfairLock(initialState: State())

    func record(photos entries: [PhotoBriefMetadata]) {
        guard !entries.isEmpty else { return }
        storage.withLock { state in
            for entry in entries {
                if state.photos[entry.id] == nil {
                    state.photoOrder.append(entry.id)
                }
                state.photos[entry.id] = entry
            }
            if state.photoOrder.count > Self.maxPhotoEntries {
                let overflow = state.photoOrder.count - Self.maxPhotoEntries
                for staleID in state.photoOrder.prefix(overflow) {
                    state.photos.removeValue(forKey: staleID)
                }
                state.photoOrder.removeFirst(overflow)
            }
        }
    }

    func record(albums entries: [(id: String, title: String)]) {
        guard !entries.isEmpty else { return }
        storage.withLock { state in
            for entry in entries {
                if state.albums[entry.id] == nil {
                    state.albumOrder.append(entry.id)
                }
                state.albums[entry.id] = entry.title
            }
            if state.albumOrder.count > Self.maxAlbumEntries {
                let overflow = state.albumOrder.count - Self.maxAlbumEntries
                for staleID in state.albumOrder.prefix(overflow) {
                    state.albums.removeValue(forKey: staleID)
                }
                state.albumOrder.removeFirst(overflow)
            }
        }
    }

    func photos(for ids: [String]) -> [String: PhotoBriefMetadata] {
        storage.withLock { state in
            var out: [String: PhotoBriefMetadata] = [:]
            for id in ids {
                if let entry = state.photos[id] {
                    out[id] = entry
                }
            }
            return out
        }
    }

    func albumTitle(for id: String) -> String? {
        storage.withLock { $0.albums[id] }
    }

    func clear() {
        storage.withLock { state in
            state.photos.removeAll()
            state.photoOrder.removeAll()
            state.albums.removeAll()
            state.albumOrder.removeAll()
        }
    }
}

/// Box for transferring immutable PhotoKit / UIKit / AVFoundation reference types across Task boundaries.
nonisolated private struct SendableBox<T>: @unchecked Sendable {
    let value: T
}

// MARK: - PhotosTool

/// Photo tools: list/filter/paginate assets, inspect albums, fetch still or video poster frames,
/// render numbered contact sheets, run confirmed PhotoKit mutations off the main actor, and create
/// or query local visual cleanup review drafts.
enum PhotosTool {
    static var tools: [PhoneTool] {
        [
            PhoneTool(
                spec: ToolSpec(
                    name: "phone_photos_recent",
                    description: """
                    List recent photos and videos, newest first, with optional pagination and filters. \
                    Supports limit (default 20, max 100), offset (>= 0), days, screenshots_only, album_id, \
                    media_type (image/video), favorites_only, from/to (ISO 8601), and include_size (adds file_bytes). \
                    Returns count, total_count, offset, has_more, optional next_offset, access, and assets. \
                    Pass ids to phone_photos_contact_sheet or phone_photo_get to inspect images.
                    """,
                    inputSchema: Schema.object([
                        "limit": Schema.integer("Maximum number of assets per page, default 20, max 100.", min: 1, max: 100),
                        "offset": Schema.integer("Pagination offset (>= 0), default 0.", min: 0),
                        "days": Schema.integer("Only assets from the last N days. Default: no limit.", min: 1, max: 3650),
                        "screenshots_only": Schema.boolean("Only screenshots. Default false."),
                        "album_id": Schema.string("Filter to a specific PHAssetCollection localIdentifier from phone_photos_albums."),
                        "media_type": Schema.string("Filter by media type: image or video.", values: ["image", "video"]),
                        "favorites_only": Schema.boolean("Only favorited assets. Default false."),
                        "from": Schema.string("Earliest creation date inclusive, ISO 8601."),
                        "to": Schema.string("Latest creation date inclusive, ISO 8601."),
                        "include_size": Schema.boolean("Include estimated file_bytes from PHAssetResource. Default false."),
                    ])
                ),
                source: .photos,
                run: { args in try await recent(args) }
            ),
            PhoneTool(
                spec: ToolSpec(
                    name: "phone_photos_albums",
                    description: """
                    List user photo albums and key smart albums (Favorites, Screenshots, Videos, Recently Added) \
                    with each album's local identifier, title, kind (user or smart), and exact item count. \
                    Use album ids with phone_photos_recent, phone_photos_album_add, or phone_photos_album_remove.
                    """,
                    inputSchema: Schema.object()
                ),
                source: .photos,
                run: { _ in try await albums() }
            ),
            PhoneTool(
                spec: ToolSpec(
                    name: "phone_photo_get",
                    description: """
                    Get one photo or a video's poster (first/representative) frame as a JPEG image so you can \
                    inspect it closely. Pass the id from phone_photos_recent. The image is JPEG, at most max_size \
                    pixels on the long edge (default 1280, max 2048), quality 0.7. Returns metadata JSON plus the image.
                    """,
                    inputSchema: Schema.object([
                        "id": Schema.string("Photos local identifier from phone_photos_recent."),
                        "max_size": Schema.integer("Longest edge in pixels, default 1280, max 2048.", min: 256, max: 2048),
                    ], required: ["id"])
                ),
                source: .photos,
                run: { args in try await image(args) }
            ),
            PhoneTool(
                spec: ToolSpec(
                    name: "phone_photos_contact_sheet",
                    description: """
                    Render 1 to 25 photo or video asset ids into a single numbered JPEG contact sheet grid \
                    with crisp #1..#N badges on each tile for fast batch visual triage. Returns JSON mapping \
                    each 1-based index to id, type, created, dimensions, favorite, duration_seconds, file_bytes, \
                    and missing/error status alongside the contact sheet JPEG.
                    """,
                    inputSchema: Schema.object([
                        "ids": Schema.array("1 to 25 Photos local identifiers in display order.", of: Schema.string("Photos asset localIdentifier.")),
                        "tile_size": Schema.integer("Tile edge in pixels, default 240, range 128..384.", min: 128, max: 384),
                        "columns": Schema.integer("Optional column count (2..5); auto-chosen when omitted.", min: 2, max: 5),
                    ], required: ["ids"])
                ),
                source: .photos,
                run: { args in try await contactSheet(args) }
            ),
            PhoneTool(
                spec: ToolSpec(
                    name: "phone_photos_favorite",
                    description: """
                    Mark or unmark 1 to 50 photos/videos as favorites in the user's Photos library. \
                    Always requires explicit user confirmation on the phone before applying changes.
                    """,
                    inputSchema: Schema.object([
                        "ids": Schema.array("1 to 50 Photos local identifiers.", of: Schema.string("Photos asset localIdentifier.")),
                        "favorite": Schema.boolean("Set favorite state: true to favorite (default), false to unfavorite."),
                    ], required: ["ids"])
                ),
                source: .photos,
                confirmation: { args in favoriteConfirmation(args) },
                run: { args in try await favorite(args) }
            ),
            PhoneTool(
                spec: ToolSpec(
                    name: "phone_photos_album_create",
                    description: """
                    Create a new user album in the Photos library and return its id and title. \
                    Always requires explicit user confirmation on the phone before creating the album.
                    """,
                    inputSchema: Schema.object([
                        "title": Schema.string("Non-empty album title."),
                    ], required: ["title"])
                ),
                source: .photos,
                confirmation: { args in albumCreateConfirmation(args) },
                run: { args in try await albumCreate(args) }
            ),
            PhoneTool(
                spec: ToolSpec(
                    name: "phone_photos_album_add",
                    description: """
                    Add 1 to 100 photos/videos to an existing user album in the Photos library. \
                    Always requires explicit user confirmation on the phone before modifying the album.
                    """,
                    inputSchema: Schema.object([
                        "album_id": Schema.string("Target user album localIdentifier from phone_photos_albums or phone_photos_album_create."),
                        "ids": Schema.array("1 to 100 Photos local identifiers to add.", of: Schema.string("Photos asset localIdentifier.")),
                    ], required: ["album_id", "ids"])
                ),
                source: .photos,
                confirmation: { args in albumAddConfirmation(args) },
                run: { args in try await albumAdd(args) }
            ),
            PhoneTool(
                spec: ToolSpec(
                    name: "phone_photos_album_remove",
                    description: """
                    Remove 1 to 100 photos/videos from an existing user album without deleting them from the library. \
                    Always requires explicit user confirmation on the phone before modifying the album.
                    """,
                    inputSchema: Schema.object([
                        "album_id": Schema.string("User album localIdentifier from phone_photos_albums."),
                        "ids": Schema.array("1 to 100 Photos local identifiers to remove from the album.", of: Schema.string("Photos asset localIdentifier.")),
                    ], required: ["album_id", "ids"])
                ),
                source: .photos,
                confirmation: { args in albumRemoveConfirmation(args) },
                run: { args in try await albumRemove(args) }
            ),
            PhoneTool(
                spec: ToolSpec(
                    name: "phone_photos_delete",
                    description: """
                    Delete 1 to 50 photos/videos from the user's Photos library (iOS moves them to Recently Deleted, \
                    recoverable for 30 days, and presents the system PhotoKit delete confirmation). Rejects unknown \
                    or inaccessible ids. Always requires explicit user confirmation on the phone.
                    """,
                    inputSchema: Schema.object([
                        "ids": Schema.array("1 to 50 Photos local identifiers to delete.", of: Schema.string("Photos asset localIdentifier.")),
                    ], required: ["ids"])
                ),
                source: .photos,
                confirmation: { args in deleteConfirmation(args) },
                run: { args in try await delete(args) }
            ),
            PhoneTool(
                spec: ToolSpec(
                    name: "phone_photos_review_create",
                    description: """
                    Save a local photo cleanup review draft with 1 to 30 grouped delete or archive suggestions \
                    (1 to 300 total items). Validates that referenced assets exist locally, persists the draft \
                    without mutating the Photos library, and returns review_id and persona://open/photos-review/<id>.
                    """,
                    inputSchema: Schema.object([
                        "title": Schema.string("Optional review title shown to the user."),
                        "summary": Schema.string("Optional short summary of the cleanup proposal."),
                        "groups": Schema.array(
                            "1 to 30 review groups (total 1..300 items across groups).",
                            of: Schema.object([
                                "title": Schema.string("Group heading."),
                                "reason": Schema.string("Optional explanation for this group."),
                                "action": Schema.string("Proposed action: delete (default) or archive.", values: ["delete", "archive"]),
                                "target_album_title": Schema.string("Target album title when action is archive."),
                                "target_album_id": Schema.string("Optional existing album id when action is archive."),
                                "items": Schema.array(
                                    "Items in this group.",
                                    of: Schema.object([
                                        "id": Schema.string("Photos asset localIdentifier."),
                                        "reason": Schema.string("Optional per-item reason."),
                                    ], required: ["id"])
                                ),
                            ], required: ["title", "items"])
                        ),
                    ], required: ["groups"])
                ),
                source: .photos,
                run: { args in try await reviewCreate(args) }
            ),
            PhoneTool(
                spec: ToolSpec(
                    name: "phone_photos_review_status",
                    description: """
                    Check the status and execution outcome (deleted_ids, archived_ids, kept_ids, failed_ids) \
                    of a saved local photo cleanup review by review_id, or list recent saved reviews when omitted.
                    """,
                    inputSchema: Schema.object([
                        "review_id": Schema.string("Optional review_id from phone_photos_review_create. Omit to list recent reviews."),
                        "limit": Schema.integer("When review_id is omitted, maximum number of recent reviews (1..50, default 20).", min: 1, max: 50),
                    ])
                ),
                source: .photos,
                run: { args in try await reviewStatus(args) }
            ),
        ]
    }

    // MARK: - Confirmation summaries (pure & non-blocking)

    static func favoriteConfirmation(_ args: JSONValue) -> String {
        guard let req = try? PhotosFavoriteRequest.parse(args) else {
            return String(localized: "Invalid photo arguments; nothing will be changed.")
        }
        return favoriteSummary(count: req.ids.count, favorite: req.favorite)
    }

    static func favoriteSummary(count: Int, favorite: Bool) -> String {
        if favorite {
            return String(localized: "Mark \(count) photo library item(s) as favorite?")
        }
        return String(localized: "Remove \(count) photo library item(s) from Favorites?")
    }

    static func albumCreateConfirmation(_ args: JSONValue) -> String {
        guard let req = try? PhotosAlbumCreateRequest.parse(args) else {
            return String(localized: "Invalid album arguments; no album will be created.")
        }
        return String(localized: "Create Photos album “\(req.title)”?")
    }

    static func albumAddConfirmation(_ args: JSONValue) -> String {
        guard let req = try? PhotosAlbumMembershipRequest.parse(args) else {
            return String(localized: "Invalid photo arguments; nothing will be changed.")
        }
        let albumLabel = PhotosMetadataCache.shared.albumTitle(for: req.albumID) ?? req.albumID
        return albumAddSummary(albumLabel: albumLabel, count: req.ids.count)
    }

    static func albumAddSummary(albumLabel: String, count: Int) -> String {
        String(localized: "Add \(count) item(s) to Photos album “\(albumLabel)”?")
    }

    static func albumRemoveConfirmation(_ args: JSONValue) -> String {
        guard let req = try? PhotosAlbumMembershipRequest.parse(args) else {
            return String(localized: "Invalid photo arguments; nothing will be changed.")
        }
        let albumLabel = PhotosMetadataCache.shared.albumTitle(for: req.albumID) ?? req.albumID
        return albumRemoveSummary(albumLabel: albumLabel, count: req.ids.count)
    }

    static func albumRemoveSummary(albumLabel: String, count: Int) -> String {
        String(localized: "Remove \(count) item(s) from Photos album “\(albumLabel)”? They will stay in your Photos library.")
    }

    static func deleteConfirmation(_ args: JSONValue) -> String {
        guard let req = try? PhotosDeleteRequest.parse(args) else {
            return String(localized: "Invalid delete arguments; nothing will be deleted.")
        }
        let cached = PhotosMetadataCache.shared.photos(for: req.ids)
        return deleteSummary(ids: req.ids, metadata: cached)
    }

    static func deleteSummary(
        ids: [String],
        metadata: [String: PhotoBriefMetadata],
        timeZone: TimeZone = .current
    ) -> String {
        var lines: [String] = [
            String(localized: "Delete \(ids.count) item(s) from Photos?"),
        ]

        var photoCount = 0
        var videoCount = 0
        var otherCount = 0
        var dates: [Date] = []

        for id in ids {
            guard let info = metadata[id] else {
                otherCount += 1
                continue
            }
            switch info.mediaType {
            case "image": photoCount += 1
            case "video": videoCount += 1
            default: otherCount += 1
            }
            if let created = info.createdAt {
                dates.append(created)
            }
        }

        if photoCount > 0 || videoCount > 0 {
            if otherCount > 0 {
                lines.append(String(localized: "Types: \(photoCount) photo(s), \(videoCount) video(s), \(otherCount) other"))
            } else if photoCount > 0 && videoCount > 0 {
                lines.append(String(localized: "Types: \(photoCount) photo(s), \(videoCount) video(s)"))
            } else if photoCount > 0 {
                lines.append(String(localized: "Types: \(photoCount) photo(s)"))
            } else {
                lines.append(String(localized: "Types: \(videoCount) video(s)"))
            }
        }

        if let earliest = dates.min(), let latest = dates.max() {
            let firstDay = ToolDate.day(earliest, timeZone: timeZone)
            let lastDay = ToolDate.day(latest, timeZone: timeZone)
            if firstDay == lastDay {
                lines.append(String(localized: "Date: \(firstDay)"))
            } else {
                lines.append(String(localized: "Date range: \(firstDay) – \(lastDay)"))
            }
        }

        lines.append(String(localized: "iOS will move deleted items to Recently Deleted (recoverable for 30 days) and show the system Photos confirmation prompt."))
        return lines.joined(separator: "\n")
    }

    // MARK: - Read-only tools (all PhotoKit & image work off main actor)

    static func recent(_ args: JSONValue) async throws -> [ToolContent] {
        try PhotosAccess.requireAccess()
        let query = try PhotosRecentQuery.parse(args)
        let access = PhotosAccess.status() == .limited ? "limited" : "full"

        let result = try await Task.detached(priority: .userInitiated) {
            try PhotosLibraryWorker.fetchRecent(query: query)
        }.value

        PhotosMetadataCache.shared.record(photos: result.briefs)

        var pairs: [(String, JSONValue?)] = [
            ("count", .number(Double(result.rows.count))),
            ("total_count", .number(Double(result.window.totalCount))),
            ("offset", .number(Double(result.window.offset))),
            ("has_more", .bool(result.window.hasMore)),
            ("next_offset", result.window.nextOffset.map { .number(Double($0)) }),
            ("access", .string(access)),
            ("assets", .array(result.rows)),
        ]
        if result.rows.isEmpty {
            let note: String
            if result.window.totalCount > 0 && query.offset >= result.window.totalCount {
                note = "Offset \(query.offset) is past the end of \(result.window.totalCount) matching assets."
            } else if query.screenshotsOnly {
                note = "No screenshots matched. Try without screenshots_only."
            } else {
                note = "No photos matched. The user may have granted access to only some photos."
            }
            pairs.append(("note", .string(note)))
        }
        return Output.json(Output.object(pairs))
    }

    static func albums() async throws -> [ToolContent] {
        try PhotosAccess.requireAccess()
        let access = PhotosAccess.status() == .limited ? "limited" : "full"

        let fetched = await Task.detached(priority: .userInitiated) {
            PhotosLibraryWorker.fetchAlbums()
        }.value

        PhotosMetadataCache.shared.record(albums: fetched.map { ($0.id, $0.title) })

        let rows: [JSONValue] = fetched.map { album in
            Output.object([
                ("id", .string(album.id)),
                ("title", .string(album.title)),
                ("kind", .string(album.kind)),
                ("count", .number(Double(album.count))),
            ])
        }
        return Output.json(Output.object([
            ("count", .number(Double(rows.count))),
            ("access", .string(access)),
            ("albums", .array(rows)),
        ]))
    }

    static func image(_ args: JSONValue) async throws -> [ToolContent] {
        try PhotosAccess.requireAccess()
        guard let id = ToolArgs.string(args, "id") else {
            throw ToolFailure(.invalidArgument, "id is required")
        }
        let maxSize = ToolArgs.int(args, "max_size", fallback: 1280, min: 256, max: 2048)

        let payload = try await Task.detached(priority: .userInitiated) {
            try await PhotosLibraryWorker.fetchRenderedAsset(id: id, maxSize: maxSize)
        }.value

        PhotosMetadataCache.shared.record(photos: [payload.brief])
        return [.text(payload.metadata.pretty), .image(payload.jpegData, mime: "image/jpeg")]
    }

    static func contactSheet(_ args: JSONValue) async throws -> [ToolContent] {
        try PhotosAccess.requireAccess()
        let request = try PhotosContactSheetRequest.parse(args)
        let access = PhotosAccess.status()

        let result = try await Task.detached(priority: .userInitiated) {
            try await PhotosLibraryWorker.renderContactSheet(request: request, access: access)
        }.value

        PhotosMetadataCache.shared.record(photos: result.briefs)
        return [.text(result.metadata.pretty), .image(result.jpegData, mime: "image/jpeg")]
    }

    // MARK: - Write tools (all PhotoKit mutations off main actor)

    static func favorite(_ args: JSONValue) async throws -> [ToolContent] {
        let request = try PhotosFavoriteRequest.parse(args)
        try PhotosAccess.requireAccess()
        let access = PhotosAccess.status()

        let updatedIDs = try await Task.detached(priority: .userInitiated) {
            try await PhotosLibraryWorker.setFavorite(ids: request.ids, favorite: request.favorite, access: access)
        }.value

        return Output.json(Output.object([
            ("ok", .bool(true)),
            ("favorite", .bool(request.favorite)),
            ("updated_count", .number(Double(updatedIDs.count))),
            ("ids", .array(updatedIDs.map { .string($0) })),
        ]))
    }

    static func albumCreate(_ args: JSONValue) async throws -> [ToolContent] {
        let request = try PhotosAlbumCreateRequest.parse(args)
        try PhotosAccess.requireAccess()

        let created = try await Task.detached(priority: .userInitiated) {
            try await PhotosLibraryWorker.createAlbum(title: request.title)
        }.value

        PhotosMetadataCache.shared.record(albums: [(created.id, created.title)])

        return Output.json(Output.object([
            ("ok", .bool(true)),
            ("id", .string(created.id)),
            ("title", .string(created.title)),
        ]))
    }

    static func albumAdd(_ args: JSONValue) async throws -> [ToolContent] {
        let request = try PhotosAlbumMembershipRequest.parse(args)
        try PhotosAccess.requireAccess()
        let access = PhotosAccess.status()

        let result = try await Task.detached(priority: .userInitiated) {
            try await PhotosLibraryWorker.modifyAlbumMembership(
                albumID: request.albumID,
                ids: request.ids,
                add: true,
                access: access
            )
        }.value

        PhotosMetadataCache.shared.record(albums: [(result.albumID, result.albumTitle)])

        return Output.json(Output.object([
            ("ok", .bool(true)),
            ("album_id", .string(result.albumID)),
            ("album_title", .string(result.albumTitle)),
            ("added_count", .number(Double(result.ids.count))),
            ("ids", .array(result.ids.map { .string($0) })),
        ]))
    }

    static func albumRemove(_ args: JSONValue) async throws -> [ToolContent] {
        let request = try PhotosAlbumMembershipRequest.parse(args)
        try PhotosAccess.requireAccess()
        let access = PhotosAccess.status()

        let result = try await Task.detached(priority: .userInitiated) {
            try await PhotosLibraryWorker.modifyAlbumMembership(
                albumID: request.albumID,
                ids: request.ids,
                add: false,
                access: access
            )
        }.value

        PhotosMetadataCache.shared.record(albums: [(result.albumID, result.albumTitle)])

        return Output.json(Output.object([
            ("ok", .bool(true)),
            ("album_id", .string(result.albumID)),
            ("album_title", .string(result.albumTitle)),
            ("removed_count", .number(Double(result.ids.count))),
            ("ids", .array(result.ids.map { .string($0) })),
        ]))
    }

    static func delete(_ args: JSONValue) async throws -> [ToolContent] {
        let request = try PhotosDeleteRequest.parse(args)
        try PhotosAccess.requireAccess()
        let access = PhotosAccess.status()

        let deletedIDs = try await Task.detached(priority: .userInitiated) {
            try await PhotosLibraryWorker.deleteAssets(ids: request.ids, access: access)
        }.value

        return Output.json(Output.object([
            ("ok", .bool(true)),
            ("deleted_count", .number(Double(deletedIDs.count))),
            ("ids", .array(deletedIDs.map { .string($0) })),
            ("recoverable_days", .number(30)),
            ("note", .string("Moved to Recently Deleted in Photos (recoverable for 30 days).")),
        ]))
    }

    // MARK: - Visual review draft tools

    static func reviewCreate(
        _ args: JSONValue,
        store: PhotoCleanupReviewStore = .shared
    ) async throws -> [ToolContent] {
        let request = try PhotoCleanupReviewCreateRequest.parse(args)
        try PhotosAccess.requireAccess()
        let access = PhotosAccess.status()

        let assetIDs = request.uniqueAssetIDs
        let lookup = await Task.detached(priority: .userInitiated) {
            PhotosLibraryWorker.resolveReviewAssets(ids: assetIDs)
        }.value

        PhotosMetadataCache.shared.record(photos: lookup.briefs)

        let reviewID = PhotoCleanupReviewStore.makeID()
        let built = PhotoCleanupReviewBuilder.build(
            id: reviewID,
            request: request,
            resolvedAssets: lookup.snapshots
        )
        guard let review = built.review else {
            if access == .limited {
                throw ToolFailure(
                    .unavailable,
                    "None of the \(assetIDs.count) requested photo IDs are accessible under Limited Photos access; no review draft was created."
                )
            }
            throw ToolFailure(
                .invalidArgument,
                "None of the \(assetIDs.count) requested photo IDs exist in the Photos library; no review draft was created."
            )
        }

        try await store.save(review)
        return Output.json(PhotoCleanupReviewBuilder.createResponseJSON(review, missingIDs: built.missingIDs))
    }

    static func reviewStatus(
        _ args: JSONValue,
        store: PhotoCleanupReviewStore = .shared
    ) async throws -> [ToolContent] {
        if let reviewID = ToolArgs.string(args, "review_id") {
            guard PhotoCleanupReviewStore.isValidReviewID(reviewID) else {
                throw ToolFailure(.invalidArgument, "invalid review_id \"\(reviewID)\"")
            }
            guard let review = await store.load(id: reviewID) else {
                throw ToolFailure(.invalidArgument, "no photo cleanup review with id \"\(reviewID)\"")
            }
            return Output.json(PhotoCleanupReviewBuilder.statusJSON(review))
        }

        let limit = ToolArgs.int(args, "limit", fallback: 20, min: 1, max: PhotoCleanupReviewStore.defaultMaxReviews)
        let reviews = await store.list(limit: limit)
        return Output.json(Output.object([
            ("count", .number(Double(reviews.count))),
            ("reviews", .array(reviews.map(PhotoCleanupReviewBuilder.statusJSON))),
        ]))
    }

    // MARK: - Encoding

    nonisolated static func encode(_ asset: PHAsset, includeSize: Bool = false) -> JSONValue {
        let subtypes: [String] = [
            (asset.mediaSubtypes.contains(.photoScreenshot), "screenshot"),
            (asset.mediaSubtypes.contains(.photoLive), "live_photo"),
            (asset.mediaSubtypes.contains(.photoPanorama), "panorama"),
            (asset.mediaSubtypes.contains(.videoHighFrameRate), "slo_mo"),
        ].compactMap { $0.0 ? $0.1 : nil }

        var place: JSONValue?
        if let location = asset.location {
            place = Output.object([
                ("latitude", .number(location.coordinate.latitude)),
                ("longitude", .number(location.coordinate.longitude)),
            ])
        }
        let fileBytes = includeSize ? PhotosLibraryWorker.assetFileBytes(asset) : nil
        return Output.object([
            ("id", .string(asset.localIdentifier)),
            ("created", .string(ToolDate.string(asset.creationDate ?? asset.modificationDate ?? Date()))),
            ("type", .string(mediaTypeName(asset.mediaType))),
            ("width", .number(Double(asset.pixelWidth))),
            ("height", .number(Double(asset.pixelHeight))),
            ("favorite", .bool(asset.isFavorite)),
            ("subtypes", subtypes.isEmpty ? nil : .array(subtypes.map { .string($0) })),
            ("duration_seconds", asset.mediaType == .video ? .number(round1(asset.duration)) : nil),
            ("file_bytes", fileBytes.map { .number(Double($0)) }),
            ("location", place),
        ])
    }

    nonisolated static func mediaTypeName(_ type: PHAssetMediaType) -> String {
        switch type {
        case .video: "video"
        case .image: "image"
        default: "other"
        }
    }

    nonisolated static func round1(_ value: Double) -> Double {
        (value * 10).rounded() / 10
    }
}

// MARK: - Off-main-actor PhotoKit worker (P1 / P8)

nonisolated private enum PhotosLibraryWorker {
    struct RecentResult: Sendable {
        var rows: [JSONValue]
        var window: PhotosPaginationWindow
        var briefs: [PhotoBriefMetadata]
    }

    struct AlbumRow: Sendable {
        var id: String
        var title: String
        var kind: String
        var count: Int
    }

    struct RenderedAssetPayload: Sendable {
        var metadata: JSONValue
        var jpegData: Data
        var brief: PhotoBriefMetadata
    }

    struct ContactSheetPayload: Sendable {
        var metadata: JSONValue
        var jpegData: Data
        var briefs: [PhotoBriefMetadata]
    }

    struct AlbumMutationResult: Sendable {
        var albumID: String
        var albumTitle: String
        var ids: [String]
    }

    struct ReviewAssetLookup: Sendable {
        var snapshots: [String: PhotoReviewAssetSnapshot]
        var briefs: [PhotoBriefMetadata]
    }

    static func fetchRecent(query: PhotosRecentQuery) throws -> RecentResult {
        let options = PHFetchOptions()
        options.sortDescriptors = [NSSortDescriptor(key: "creationDate", ascending: false)]

        var predicates: [NSPredicate] = []
        if let days = query.days {
            let daysStart = Calendar.current.date(byAdding: .day, value: -days, to: Date()) ?? Date.distantPast
            predicates.append(NSPredicate(format: "creationDate >= %@", daysStart as NSDate))
        }
        if let fromDate = query.fromDate {
            predicates.append(NSPredicate(format: "creationDate >= %@", fromDate as NSDate))
        }
        if let toDate = query.toDate {
            predicates.append(NSPredicate(format: "creationDate <= %@", toDate as NSDate))
        }
        if query.favoritesOnly {
            predicates.append(NSPredicate(format: "isFavorite == YES"))
        }
        if let mediaType = query.mediaType {
            let rawType: Int = mediaType == .video ? PHAssetMediaType.video.rawValue : PHAssetMediaType.image.rawValue
            predicates.append(NSPredicate(format: "mediaType == %d", rawType))
        }
        if !predicates.isEmpty {
            options.predicate = predicates.count == 1
                ? predicates[0]
                : NSCompoundPredicate(andPredicateWithSubpredicates: predicates)
        }

        let fetched: PHFetchResult<PHAsset>
        if let albumID = query.albumID {
            let collections = PHAssetCollection.fetchAssetCollections(withLocalIdentifiers: [albumID], options: nil)
            guard let collection = collections.firstObject else {
                throw ToolFailure(
                    .invalidArgument,
                    "no album with id \"\(albumID)\"; call phone_photos_albums for current album ids"
                )
            }
            fetched = PHAsset.fetchAssets(in: collection, options: options)
        } else {
            fetched = PHAsset.fetchAssets(with: options)
        }

        var matchedCount = 0
        var rows: [JSONValue] = []
        var briefs: [PhotoBriefMetadata] = []
        let pageRange = PhotosPaginationWindow.pageRange(
            totalCount: fetched.count,
            offset: query.offset,
            limit: query.limit
        )

        fetched.enumerateObjects { asset, _, _ in
            if query.screenshotsOnly && !asset.mediaSubtypes.contains(.photoScreenshot) {
                return
            }
            if pageRange.contains(matchedCount) {
                rows.append(PhotosTool.encode(asset, includeSize: query.includeSize))
                briefs.append(briefMetadata(for: asset))
            }
            matchedCount += 1
        }

        let window = PhotosPaginationWindow(
            totalCount: matchedCount,
            offset: query.offset,
            returnedCount: rows.count
        )
        return RecentResult(rows: rows, window: window, briefs: briefs)
    }

    static func fetchAlbums() -> [AlbumRow] {
        var result: [AlbumRow] = []

        let smartSubtypes: [(PHAssetCollectionSubtype, String)] = [
            (.smartAlbumFavorites, "Favorites"),
            (.smartAlbumScreenshots, "Screenshots"),
            (.smartAlbumVideos, "Videos"),
            (.smartAlbumRecentlyAdded, "Recently Added"),
        ]
        for (subtype, fallbackTitle) in smartSubtypes {
            let fetched = PHAssetCollection.fetchAssetCollections(with: .smartAlbum, subtype: subtype, options: nil)
            fetched.enumerateObjects { collection, _, _ in
                let count = PHAsset.fetchAssets(in: collection, options: nil).count
                let title = trimmedTitle(collection.localizedTitle) ?? fallbackTitle
                result.append(AlbumRow(id: collection.localIdentifier, title: title, kind: "smart", count: count))
            }
        }

        var userAlbums: [AlbumRow] = []
        let userFetched = PHAssetCollection.fetchAssetCollections(with: .album, subtype: .albumRegular, options: nil)
        userFetched.enumerateObjects { collection, _, _ in
            let count = PHAsset.fetchAssets(in: collection, options: nil).count
            let title = trimmedTitle(collection.localizedTitle) ?? "Untitled Album"
            userAlbums.append(AlbumRow(id: collection.localIdentifier, title: title, kind: "user", count: count))
        }
        userAlbums.sort { $0.title.localizedCaseInsensitiveCompare($1.title) == .orderedAscending }
        result.append(contentsOf: userAlbums)
        return result
    }

    static func fetchRenderedAsset(id: String, maxSize: Int) async throws -> RenderedAssetPayload {
        let fetched = PHAsset.fetchAssets(withLocalIdentifiers: [id], options: nil)
        guard let asset = fetched.firstObject else {
            throw ToolFailure(.invalidArgument, "no photo with id \"\(id)\"; call phone_photos_recent for current ids")
        }

        let brief = briefMetadata(for: asset)
        let isVideo = asset.mediaType == .video
        guard asset.mediaType == .image || isVideo else {
            throw ToolFailure(.unavailable, "Unsupported asset media type for id \"\(id)\"")
        }

        let rendered: UIImage
        if isVideo {
            rendered = try await loadVideoPosterFrame(asset: asset, maxSize: maxSize)
        } else {
            let data = try await loadImageData(asset)
            rendered = try decodeAndDownsample(data: data, maxEdge: CGFloat(maxSize))
        }

        guard let jpeg = rendered.jpegData(compressionQuality: 0.7) else {
            throw ToolFailure(.unavailable, "Could not encode the asset as JPEG")
        }

        let metadata = Output.object([
            ("id", .string(asset.localIdentifier)),
            ("media_type", .string(isVideo ? "video" : "image")),
            ("created", .string(ToolDate.string(asset.creationDate ?? asset.modificationDate ?? Date()))),
            ("width", .number(Double(asset.pixelWidth))),
            ("height", .number(Double(asset.pixelHeight))),
            ("returned_width", .number(Double(Int((rendered.size.width * rendered.scale).rounded())))),
            ("returned_height", .number(Double(Int((rendered.size.height * rendered.scale).rounded())))),
            ("bytes", .number(Double(jpeg.count))),
            ("duration_seconds", isVideo ? .number(PhotosTool.round1(asset.duration)) : nil),
            ("frame", isVideo ? .string("poster") : nil),
        ])
        return RenderedAssetPayload(metadata: metadata, jpegData: jpeg, brief: brief)
    }

    static func renderContactSheet(
        request: PhotosContactSheetRequest,
        access: PhoneAuthStatus
    ) async throws -> ContactSheetPayload {
        let fetched = PHAsset.fetchAssets(withLocalIdentifiers: request.ids, options: nil)
        var byID: [String: PHAsset] = [:]
        fetched.enumerateObjects { asset, _, _ in
            byID[asset.localIdentifier] = asset
        }

        let layout = PhotosContactSheetLayout(
            itemCount: request.ids.count,
            tileSize: request.tileSize,
            columns: request.columns
        )

        var tiles: [PhotosContactSheetTile] = []
        var itemRows: [JSONValue] = []
        var briefs: [PhotoBriefMetadata] = []
        var renderedCount = 0
        var missingCount = 0

        for (offset, assetID) in request.ids.enumerated() {
            let index = offset + 1
            guard let asset = byID[assetID] else {
                missingCount += 1
                let reason = access == .limited
                    ? "Asset not found or inaccessible under Limited Photos access"
                    : "Asset not found in Photos library"
                tiles.append(PhotosContactSheetTile(index: index, image: nil, missingLabel: "Missing"))
                itemRows.append(Output.object([
                    ("index", .number(Double(index))),
                    ("id", .string(assetID)),
                    ("missing", .bool(true)),
                    ("error", .string(reason)),
                ]))
                continue
            }

            briefs.append(briefMetadata(for: asset))
            let isVideo = asset.mediaType == .video
            let fileBytes = assetFileBytes(asset)
            var thumbImage: UIImage?
            var loadError: String?

            do {
                thumbImage = try await loadThumbnail(asset: asset, maxEdge: layout.tileSize)
                if thumbImage == nil && isVideo {
                    thumbImage = try await loadVideoFrameWithAVAsset(asset: asset, maxSize: layout.tileSize)
                }
            } catch {
                loadError = ToolErrors.describe(error)
            }

            if let thumbImage {
                renderedCount += 1
                tiles.append(PhotosContactSheetTile(
                    index: index,
                    image: thumbImage,
                    videoDurationSeconds: isVideo ? asset.duration : nil
                ))
            } else {
                missingCount += 1
                tiles.append(PhotosContactSheetTile(index: index, image: nil, missingLabel: "Error"))
            }

            itemRows.append(Output.object([
                ("index", .number(Double(index))),
                ("id", .string(asset.localIdentifier)),
                ("type", .string(PhotosTool.mediaTypeName(asset.mediaType))),
                ("created", .string(ToolDate.string(asset.creationDate ?? asset.modificationDate ?? Date()))),
                ("width", .number(Double(asset.pixelWidth))),
                ("height", .number(Double(asset.pixelHeight))),
                ("favorite", .bool(asset.isFavorite)),
                ("duration_seconds", isVideo ? .number(PhotosTool.round1(asset.duration)) : nil),
                ("file_bytes", fileBytes.map { .number(Double($0)) }),
                ("missing", thumbImage == nil ? .bool(true) : nil),
                ("error", loadError.map { .string($0) } ?? (thumbImage == nil ? .string("Could not render thumbnail") : nil)),
            ]))
        }

        guard let rendered = PhotosContactSheetRenderer.render(tiles: tiles, layout: layout) else {
            throw ToolFailure(.unavailable, "Could not render contact sheet JPEG")
        }

        let metadata = Output.object([
            ("count", .number(Double(request.ids.count))),
            ("rendered_count", .number(Double(renderedCount))),
            ("missing_count", .number(Double(missingCount))),
            ("columns", .number(Double(layout.columns))),
            ("rows", .number(Double(layout.rows))),
            ("tile_size", .number(Double(layout.tileSize))),
            ("image_width", .number(Double(rendered.width))),
            ("image_height", .number(Double(rendered.height))),
            ("bytes", .number(Double(rendered.jpegData.count))),
            ("items", .array(itemRows)),
        ])
        return ContactSheetPayload(metadata: metadata, jpegData: rendered.jpegData, briefs: briefs)
    }

    static func setFavorite(ids: [String], favorite: Bool, access: PhoneAuthStatus) async throws -> [String] {
        let assets = try fetchValidatedAssets(ids: ids, access: access)
        let box = SendableBox(value: assets)
        try await performLibraryChanges(cancelMessage: "The user cancelled the iOS Photos confirmation prompt; favorites were not changed.") {
            for asset in box.value {
                PHAssetChangeRequest(for: asset).isFavorite = favorite
            }
        }
        return ids
    }

    static func createAlbum(title: String) async throws -> (id: String, title: String) {
        let placeholderID = OSAllocatedUnfairLock<String?>(initialState: nil)
        try await performLibraryChanges(cancelMessage: "The user cancelled the iOS Photos confirmation prompt; no album was created.") {
            let request = PHAssetCollectionChangeRequest.creationRequestForAssetCollection(withTitle: title)
            let createdID = request.placeholderForCreatedAssetCollection.localIdentifier
            placeholderID.withLock { $0 = createdID }
        }
        guard let albumID = placeholderID.withLock({ $0 }), !albumID.isEmpty else {
            throw ToolFailure(.unavailable, "Photos did not return an identifier for the created album")
        }
        return (albumID, title)
    }

    static func modifyAlbumMembership(
        albumID: String,
        ids: [String],
        add: Bool,
        access: PhoneAuthStatus
    ) async throws -> AlbumMutationResult {
        let collections = PHAssetCollection.fetchAssetCollections(withLocalIdentifiers: [albumID], options: nil)
        guard let collection = collections.firstObject else {
            throw ToolFailure(
                .invalidArgument,
                "no album with id \"\(albumID)\"; call phone_photos_albums for current album ids"
            )
        }
        let requiredOp: PHCollectionEditOperation = add ? .addContent : .removeContent
        guard collection.canPerform(requiredOp) else {
            let title = trimmedTitle(collection.localizedTitle) ?? albumID
            let verb = add ? "add items to" : "remove items from"
            throw ToolFailure(.invalidArgument, "cannot \(verb) smart or read-only album \"\(title)\"")
        }

        let assets = try fetchValidatedAssets(ids: ids, access: access)
        let collectionBox = SendableBox(value: collection)
        let assetsBox = SendableBox(value: assets)
        let albumTitle = trimmedTitle(collection.localizedTitle) ?? albumID
        try await performLibraryChanges(
            cancelMessage: "The user cancelled the iOS Photos confirmation prompt; album \"\(albumTitle)\" was not modified."
        ) {
            guard let changeRequest = PHAssetCollectionChangeRequest(for: collectionBox.value) else { return }
            let array = assetsBox.value as NSArray
            if add {
                changeRequest.addAssets(array)
            } else {
                changeRequest.removeAssets(array)
            }
        }
        return AlbumMutationResult(albumID: collection.localIdentifier, albumTitle: albumTitle, ids: ids)
    }

    static func deleteAssets(ids: [String], access: PhoneAuthStatus) async throws -> [String] {
        let assets = try fetchValidatedAssets(ids: ids, access: access)
        let box = SendableBox(value: assets)
        try await performLibraryChanges(
            cancelMessage: "The user cancelled the iOS Photos delete prompt; nothing was deleted."
        ) {
            PHAssetChangeRequest.deleteAssets(box.value as NSArray)
        }
        return ids
    }

    static func resolveReviewAssets(ids: [String]) -> ReviewAssetLookup {
        guard !ids.isEmpty else { return ReviewAssetLookup(snapshots: [:], briefs: []) }
        let fetched = PHAsset.fetchAssets(withLocalIdentifiers: ids, options: nil)
        var snapshots: [String: PhotoReviewAssetSnapshot] = [:]
        var briefs: [PhotoBriefMetadata] = []
        fetched.enumerateObjects { asset, _, _ in
            let created = ToolDate.string(asset.creationDate ?? asset.modificationDate ?? Date())
            snapshots[asset.localIdentifier] = PhotoReviewAssetSnapshot(
                id: asset.localIdentifier,
                mediaType: PhotosTool.mediaTypeName(asset.mediaType),
                created: created,
                fileBytes: assetFileBytes(asset),
                durationSeconds: asset.mediaType == .video ? PhotosTool.round1(asset.duration) : nil
            )
            briefs.append(briefMetadata(for: asset))
        }
        return ReviewAssetLookup(snapshots: snapshots, briefs: briefs)
    }

    // MARK: - Asset validation & change execution

    private static func fetchValidatedAssets(ids: [String], access: PhoneAuthStatus) throws -> [PHAsset] {
        let fetched = PHAsset.fetchAssets(withLocalIdentifiers: ids, options: nil)
        var byID: [String: PHAsset] = [:]
        fetched.enumerateObjects { asset, _, _ in
            byID[asset.localIdentifier] = asset
        }

        let missing = ids.filter { byID[$0] == nil }
        if !missing.isEmpty {
            let preview = missing.prefix(5).joined(separator: ", ")
            let suffix = missing.count > 5 ? " (and \(missing.count - 5) more)" : ""
            if access == .limited {
                throw ToolFailure(
                    .unavailable,
                    "Cannot access \(missing.count) requested photo ID(s) under Limited Photos access: \(preview)\(suffix). "
                        + "Ask the user to include them or grant Full Photos access in iOS Settings › Persona › Photos."
                )
            }
            throw ToolFailure(
                .invalidArgument,
                "Unknown photo ID(s) not found in the Photos library (\(missing.count) missing): \(preview)\(suffix); "
                    + "call phone_photos_recent for current ids."
            )
        }

        return ids.compactMap { byID[$0] }
    }

    private static func performLibraryChanges(
        cancelMessage: String,
        changes: @escaping @Sendable () -> Void
    ) async throws {
        do {
            try await PHPhotoLibrary.shared().performChanges(changes)
        } catch let error as PHPhotosError where error.code == .userCancelled {
            throw ToolFailure(.unavailable, cancelMessage)
        } catch let error as NSError where error.domain == PHPhotosErrorDomain && error.code == PHPhotosError.userCancelled.rawValue {
            throw ToolFailure(.unavailable, cancelMessage)
        } catch let error as CocoaError where error.code == .userCancelled {
            throw ToolFailure(.unavailable, cancelMessage)
        }
    }

    // MARK: - Image & video loading helpers

    private static func loadImageData(_ asset: PHAsset) async throws -> Data {
        try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Data, any Error>) in
            let options = PHImageRequestOptions()
            options.isNetworkAccessAllowed = true
            options.deliveryMode = .highQualityFormat
            options.isSynchronous = false
            options.version = .current
            let gate = SingleResume(continuation)
            PHImageManager.default().requestImageDataAndOrientation(for: asset, options: options) { @Sendable data, _, _, info in
                if let cancelled = info?[PHImageCancelledKey] as? Bool, cancelled {
                    gate.fail(ToolFailure(.unavailable, "The photo request was cancelled"))
                    return
                }
                if let error = info?[PHImageErrorKey] as? any Error {
                    gate.fail(error)
                    return
                }
                if let data, !data.isEmpty {
                    gate.succeed(data)
                } else if let inCloud = info?[PHImageResultIsInCloudKey] as? Bool, inCloud {
                    gate.fail(ToolFailure(.unavailable, "The photo is in iCloud and could not be downloaded"))
                }
            }
        }
    }

    private static func loadThumbnail(asset: PHAsset, maxEdge: Int) async throws -> UIImage? {
        let box = try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<SendableBox<UIImage?>, any Error>) in
            let options = PHImageRequestOptions()
            options.isNetworkAccessAllowed = true
            options.deliveryMode = .highQualityFormat
            options.resizeMode = .exact
            options.isSynchronous = false
            let gate = SingleResume(continuation)
            let targetSize = CGSize(width: maxEdge, height: maxEdge)
            PHImageManager.default().requestImage(
                for: asset,
                targetSize: targetSize,
                contentMode: .aspectFit,
                options: options
            ) { @Sendable image, info in
                if let cancelled = info?[PHImageCancelledKey] as? Bool, cancelled {
                    gate.fail(ToolFailure(.unavailable, "The thumbnail request was cancelled"))
                    return
                }
                if let error = info?[PHImageErrorKey] as? any Error {
                    gate.fail(error)
                    return
                }
                let isDegraded = (info?[PHImageResultIsDegradedKey] as? Bool) ?? false
                if isDegraded { return }
                gate.succeed(SendableBox(value: image))
            }
        }
        return box.value
    }

    private static func loadVideoPosterFrame(asset: PHAsset, maxSize: Int) async throws -> UIImage {
        if let image = try? await loadThumbnail(asset: asset, maxEdge: maxSize) {
            return resized(image, maxEdge: CGFloat(maxSize))
        }
        if let fallback = try await loadVideoFrameWithAVAsset(asset: asset, maxSize: maxSize) {
            return resized(fallback, maxEdge: CGFloat(maxSize))
        }
        throw ToolFailure(.unavailable, "Could not extract a poster frame for video \"\(asset.localIdentifier)\"")
    }

    private static func loadVideoFrameWithAVAsset(asset: PHAsset, maxSize: Int) async throws -> UIImage? {
        let avBox = try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<SendableBox<AVAsset?>, any Error>) in
            let options = PHVideoRequestOptions()
            options.isNetworkAccessAllowed = true
            options.deliveryMode = .automatic
            options.version = .current
            let gate = SingleResume(continuation)
            PHImageManager.default().requestAVAsset(forVideo: asset, options: options) { @Sendable avAsset, _, info in
                if let cancelled = info?[PHImageCancelledKey] as? Bool, cancelled {
                    gate.fail(ToolFailure(.unavailable, "The video request was cancelled"))
                    return
                }
                if let error = info?[PHImageErrorKey] as? any Error {
                    gate.fail(error)
                    return
                }
                gate.succeed(SendableBox(value: avAsset))
            }
        }
        guard let avAsset = avBox.value else { return nil }
        let generator = AVAssetImageGenerator(asset: avAsset)
        generator.appliesPreferredTrackTransform = true
        generator.maximumSize = CGSize(width: maxSize, height: maxSize)
        let cgImage = try await generator.image(at: .zero).image
        return UIImage(cgImage: cgImage)
    }

    /// Downsamples image bytes with ImageIO so high-resolution photos never expand to full-size bitmaps (P8).
    private static func decodeAndDownsample(data: Data, maxEdge: CGFloat) throws -> UIImage {
        guard let source = CGImageSourceCreateWithData(data as CFData, nil) else {
            throw ToolFailure(.unavailable, "Could not decode the photo data")
        }
        let options: [CFString: Any] = [
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceCreateThumbnailWithTransform: true,
            kCGImageSourceShouldCacheImmediately: true,
            kCGImageSourceThumbnailMaxPixelSize: Int(maxEdge.rounded()),
        ]
        if let cgImage = CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary) {
            return UIImage(cgImage: cgImage)
        }
        if let cgImage = CGImageSourceCreateImageAtIndex(source, 0, nil) {
            return resized(UIImage(cgImage: cgImage), maxEdge: maxEdge)
        }
        throw ToolFailure(.unavailable, "Could not decode the photo data")
    }

    private static func resized(_ image: UIImage, maxEdge: CGFloat) -> UIImage {
        let longEdge = max(image.size.width, image.size.height) * image.scale
        guard longEdge > maxEdge, longEdge > 0 else { return image }
        let factor = maxEdge / longEdge
        let target = CGSize(
            width: max(1, (image.size.width * image.scale * factor).rounded()),
            height: max(1, (image.size.height * image.scale * factor).rounded())
        )
        let format = UIGraphicsImageRendererFormat.default()
        format.scale = 1
        return UIGraphicsImageRenderer(size: target, format: format).image { _ in
            image.draw(in: CGRect(origin: .zero, size: target))
        }
    }

    // MARK: - Metadata helpers

    static func assetFileBytes(_ asset: PHAsset) -> Int64? {
        let resources = PHAssetResource.assetResources(for: asset)
        guard !resources.isEmpty else { return nil }
        let preferredTypes: [PHAssetResourceType] = asset.mediaType == .video
            ? [.fullSizeVideo, .video]
            : [.fullSizePhoto, .photo]
        for preferred in preferredTypes {
            if let match = resources.first(where: { $0.type == preferred }),
               let size = resourceByteSize(match) {
                return size
            }
        }
        var total: Int64 = 0
        var found = false
        for resource in resources {
            if let size = resourceByteSize(resource) {
                total += size
                found = true
            }
        }
        return found ? total : nil
    }

    private static func resourceByteSize(_ resource: PHAssetResource) -> Int64? {
        let selector = NSSelectorFromString("fileSize")
        guard resource.responds(to: selector),
              let number = resource.value(forKey: "fileSize") as? NSNumber else { return nil }
        let bytes = number.int64Value
        return bytes > 0 ? bytes : nil
    }

    private static func briefMetadata(for asset: PHAsset) -> PhotoBriefMetadata {
        PhotoBriefMetadata(
            id: asset.localIdentifier,
            mediaType: PhotosTool.mediaTypeName(asset.mediaType),
            createdAt: asset.creationDate ?? asset.modificationDate,
            isScreenshot: asset.mediaSubtypes.contains(.photoScreenshot)
        )
    }

    private static func trimmedTitle(_ raw: String?) -> String? {
        guard let trimmed = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
            return nil
        }
        return trimmed
    }
}
