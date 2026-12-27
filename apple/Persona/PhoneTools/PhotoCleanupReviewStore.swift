import Foundation
import PersonaWire

// MARK: - Domain models

nonisolated enum PhotoCleanupReviewStatus: String, Codable, Sendable, Equatable {
    case pending
    case completed
    case cancelled
}

nonisolated enum PhotoCleanupReviewAction: String, Codable, Sendable, Equatable {
    case delete
    case archive
}

nonisolated struct PhotoCleanupReviewItem: Codable, Sendable, Equatable, Identifiable {
    var id: String
    var reason: String?
    var mediaType: String
    var created: String?
    var fileBytes: Int64?
    var durationSeconds: Double?

    enum CodingKeys: String, CodingKey {
        case id
        case reason
        case mediaType = "media_type"
        case created
        case fileBytes = "file_bytes"
        case durationSeconds = "duration_seconds"
    }
}

nonisolated struct PhotoCleanupReviewGroup: Codable, Sendable, Equatable, Identifiable {
    var id: String
    var title: String
    var reason: String?
    var action: PhotoCleanupReviewAction
    var targetAlbumTitle: String?
    var targetAlbumID: String?
    var items: [PhotoCleanupReviewItem]

    enum CodingKeys: String, CodingKey {
        case id
        case title
        case reason
        case action
        case targetAlbumTitle = "target_album_title"
        case targetAlbumID = "target_album_id"
        case items
    }
}

nonisolated struct PhotoCleanupReviewResult: Codable, Sendable, Equatable {
    var deletedIDs: [String]
    var archivedIDs: [String]
    var keptIDs: [String]
    var failedIDs: [String]
    var updatedAt: Date

    enum CodingKeys: String, CodingKey {
        case deletedIDs = "deleted_ids"
        case archivedIDs = "archived_ids"
        case keptIDs = "kept_ids"
        case failedIDs = "failed_ids"
        case updatedAt = "updated_at"
    }
}

nonisolated struct PhotoCleanupReview: Codable, Sendable, Equatable, Identifiable {
    var id: String
    var createdAt: Date
    var updatedAt: Date
    var title: String
    var summary: String?
    var status: PhotoCleanupReviewStatus
    var groups: [PhotoCleanupReviewGroup]
    var result: PhotoCleanupReviewResult?

    enum CodingKeys: String, CodingKey {
        case id
        case createdAt = "created_at"
        case updatedAt = "updated_at"
        case title
        case summary
        case status
        case groups
        case result
    }

    var totalItemCount: Int {
        groups.reduce(0) { $0 + $1.items.count }
    }

    var deepLink: String {
        "persona://open/photos-review/\(id)"
    }
}

// MARK: - Review draft request parsing

nonisolated struct PhotoCleanupReviewDraftItemInput: Sendable, Equatable {
    var id: String
    var reason: String?
}

nonisolated struct PhotoCleanupReviewDraftGroupInput: Sendable, Equatable {
    var title: String
    var reason: String?
    var action: PhotoCleanupReviewAction
    var targetAlbumTitle: String?
    var targetAlbumID: String?
    var items: [PhotoCleanupReviewDraftItemInput]
}

nonisolated struct PhotoCleanupReviewCreateRequest: Sendable, Equatable {
    static let maxGroups = 30
    static let maxTotalItems = 300
    static let defaultTitle = "Photo Cleanup Review"

    var title: String
    var summary: String?
    var groups: [PhotoCleanupReviewDraftGroupInput]

    var uniqueAssetIDs: [String] {
        var seen = Set<String>()
        var out: [String] = []
        for group in groups {
            for item in group.items where seen.insert(item.id).inserted {
                out.append(item.id)
            }
        }
        return out
    }

    static func parse(_ args: JSONValue) throws -> PhotoCleanupReviewCreateRequest {
        let title = ToolArgs.string(args, "title") ?? defaultTitle
        let summary = ToolArgs.string(args, "summary")

        guard let rawGroups = args["groups"]?.array else {
            throw ToolFailure(.invalidArgument, "groups is required and must be an array")
        }
        guard !rawGroups.isEmpty else {
            throw ToolFailure(.invalidArgument, "groups must contain between 1 and \(maxGroups) groups")
        }
        guard rawGroups.count <= maxGroups else {
            throw ToolFailure(.invalidArgument, "groups exceeds maximum of \(maxGroups) groups (got \(rawGroups.count))")
        }

        var parsedGroups: [PhotoCleanupReviewDraftGroupInput] = []
        var totalItems = 0
        var globalSeen = Set<String>()

        for (groupIndex, rawGroup) in rawGroups.enumerated() {
            guard case .object = rawGroup else {
                throw ToolFailure(.invalidArgument, "groups[\(groupIndex)] must be an object")
            }
            guard let groupTitle = ToolArgs.string(rawGroup, "title") else {
                throw ToolFailure(.invalidArgument, "groups[\(groupIndex)].title is required")
            }
            let groupReason = ToolArgs.string(rawGroup, "reason")

            let action: PhotoCleanupReviewAction
            if let rawAction = rawGroup["action"], rawAction != .null {
                guard let actionStr = rawAction.string?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(),
                      let parsed = PhotoCleanupReviewAction(rawValue: actionStr) else {
                    throw ToolFailure(.invalidArgument, "groups[\(groupIndex)].action must be \"delete\" or \"archive\"")
                }
                action = parsed
            } else {
                action = .delete
            }

            let targetAlbumTitle = ToolArgs.string(rawGroup, "target_album_title")
            let targetAlbumID = ToolArgs.string(rawGroup, "target_album_id")
            if action == .archive && targetAlbumTitle == nil && targetAlbumID == nil {
                throw ToolFailure(
                    .invalidArgument,
                    "groups[\(groupIndex)] with action \"archive\" requires target_album_title or target_album_id"
                )
            }

            guard let rawItems = rawGroup["items"]?.array, !rawItems.isEmpty else {
                throw ToolFailure(.invalidArgument, "groups[\(groupIndex)].items must be a non-empty array")
            }

            var parsedItems: [PhotoCleanupReviewDraftItemInput] = []
            for (itemIndex, rawItem) in rawItems.enumerated() {
                guard case .object = rawItem else {
                    throw ToolFailure(.invalidArgument, "groups[\(groupIndex)].items[\(itemIndex)] must be an object with an id")
                }
                guard let assetID = ToolArgs.string(rawItem, "id") else {
                    throw ToolFailure(.invalidArgument, "groups[\(groupIndex)].items[\(itemIndex)].id is required")
                }
                totalItems += 1
                if totalItems > maxTotalItems {
                    throw ToolFailure(.invalidArgument, "total items across groups exceeds maximum of \(maxTotalItems)")
                }
                // Keep the first occurrence across groups so one asset never receives conflicting actions.
                guard globalSeen.insert(assetID).inserted else { continue }
                parsedItems.append(PhotoCleanupReviewDraftItemInput(
                    id: assetID,
                    reason: ToolArgs.string(rawItem, "reason")
                ))
            }

            if !parsedItems.isEmpty {
                parsedGroups.append(PhotoCleanupReviewDraftGroupInput(
                    title: groupTitle,
                    reason: groupReason,
                    action: action,
                    targetAlbumTitle: targetAlbumTitle,
                    targetAlbumID: targetAlbumID,
                    items: parsedItems
                ))
            }
        }

        guard !parsedGroups.isEmpty else {
            throw ToolFailure(.invalidArgument, "groups must contain at least 1 valid item")
        }

        return PhotoCleanupReviewCreateRequest(title: title, summary: summary, groups: parsedGroups)
    }
}

/// Asset metadata resolved from PhotoKit (or a test fixture) when materializing a review draft.
nonisolated struct PhotoReviewAssetSnapshot: Sendable, Equatable {
    var id: String
    var mediaType: String
    var created: String?
    var fileBytes: Int64?
    var durationSeconds: Double?
}

/// Pure builder converting a validated create request and resolved asset snapshots into a `PhotoCleanupReview`.
nonisolated enum PhotoCleanupReviewBuilder {
    static func build(
        id: String,
        request: PhotoCleanupReviewCreateRequest,
        resolvedAssets: [String: PhotoReviewAssetSnapshot],
        now: Date = Date()
    ) -> (review: PhotoCleanupReview?, missingIDs: [String]) {
        var missingIDs: [String] = []
        var missingSeen = Set<String>()
        var keptGroups: [PhotoCleanupReviewGroup] = []

        for (index, groupInput) in request.groups.enumerated() {
            var keptItems: [PhotoCleanupReviewItem] = []
            for itemInput in groupInput.items {
                if let asset = resolvedAssets[itemInput.id] {
                    keptItems.append(PhotoCleanupReviewItem(
                        id: asset.id,
                        reason: itemInput.reason,
                        mediaType: asset.mediaType,
                        created: asset.created,
                        fileBytes: asset.fileBytes,
                        durationSeconds: asset.durationSeconds
                    ))
                } else if missingSeen.insert(itemInput.id).inserted {
                    missingIDs.append(itemInput.id)
                }
            }
            if !keptItems.isEmpty {
                keptGroups.append(PhotoCleanupReviewGroup(
                    id: "grp_\(index + 1)",
                    title: groupInput.title,
                    reason: groupInput.reason,
                    action: groupInput.action,
                    targetAlbumTitle: groupInput.targetAlbumTitle,
                    targetAlbumID: groupInput.targetAlbumID,
                    items: keptItems
                ))
            }
        }

        guard !keptGroups.isEmpty else {
            return (nil, missingIDs)
        }

        let review = PhotoCleanupReview(
            id: id,
            createdAt: now,
            updatedAt: now,
            title: request.title,
            summary: request.summary,
            status: .pending,
            groups: keptGroups,
            result: nil
        )
        return (review, missingIDs)
    }

    /// JSON summary returned by `phone_photos_review_status` for one review.
    static func statusJSON(_ review: PhotoCleanupReview) -> JSONValue {
        let deleted = review.result?.deletedIDs ?? []
        let archived = review.result?.archivedIDs ?? []
        let kept = review.result?.keptIDs ?? []
        let failed = review.result?.failedIDs ?? []
        return Output.object([
            ("review_id", .string(review.id)),
            ("deep_link", .string(review.deepLink)),
            ("title", .string(review.title)),
            ("summary", Output.opt(review.summary)),
            ("status", .string(review.status.rawValue)),
            ("created_at", .string(ToolDate.string(review.createdAt))),
            ("updated_at", .string(ToolDate.string(review.updatedAt))),
            ("group_count", .number(Double(review.groups.count))),
            ("item_count", .number(Double(review.totalItemCount))),
            ("deleted_ids", .array(deleted.map { .string($0) })),
            ("archived_ids", .array(archived.map { .string($0) })),
            ("kept_ids", .array(kept.map { .string($0) })),
            ("failed_ids", .array(failed.map { .string($0) })),
            ("deleted_count", .number(Double(deleted.count))),
            ("archived_count", .number(Double(archived.count))),
            ("kept_count", .number(Double(kept.count))),
            ("failed_count", .number(Double(failed.count))),
            ("result_updated_at", review.result.map { .string(ToolDate.string($0.updatedAt)) }),
        ])
    }

    /// JSON response returned by `phone_photos_review_create`.
    static func createResponseJSON(_ review: PhotoCleanupReview, missingIDs: [String]) -> JSONValue {
        let groupSummaries: [JSONValue] = review.groups.map { group in
            Output.object([
                ("id", .string(group.id)),
                ("title", .string(group.title)),
                ("action", .string(group.action.rawValue)),
                ("item_count", .number(Double(group.items.count))),
                ("target_album_title", Output.opt(group.targetAlbumTitle)),
                ("target_album_id", Output.opt(group.targetAlbumID)),
            ])
        }
        return Output.object([
            ("review_id", .string(review.id)),
            ("deep_link", .string(review.deepLink)),
            ("title", .string(review.title)),
            ("summary", Output.opt(review.summary)),
            ("status", .string(review.status.rawValue)),
            ("valid_count", .number(Double(review.totalItemCount))),
            ("missing_ids", .array(missingIDs.map { .string($0) })),
            ("group_count", .number(Double(review.groups.count))),
            ("groups", .array(groupSummaries)),
        ])
    }
}

// MARK: - Persistent local JSON store

/// Actor-isolated local store for photo cleanup reviews under Application Support
/// (`PhotoCleanupReviews/<id>.json`). Writes are atomic and bounded to the latest `maxReviews` files.
actor PhotoCleanupReviewStore {
    static let shared = PhotoCleanupReviewStore()
    nonisolated static let defaultMaxReviews = 50

    let directory: URL
    let maxReviews: Int
    private let files = FileManager.default

    init(
        directory: URL = URL.applicationSupportDirectory.appending(path: "PhotoCleanupReviews", directoryHint: .isDirectory),
        maxReviews: Int = PhotoCleanupReviewStore.defaultMaxReviews
    ) {
        self.directory = directory
        self.maxReviews = max(1, maxReviews)
    }

    nonisolated static func isValidReviewID(_ id: String) -> Bool {
        guard !id.isEmpty, id.count <= 128 else { return false }
        return id.unicodeScalars.allSatisfy { scalar in
            (scalar >= "a" && scalar <= "z")
                || (scalar >= "A" && scalar <= "Z")
                || (scalar >= "0" && scalar <= "9")
                || scalar == "-" || scalar == "_"
        }
    }

    nonisolated static func makeID() -> String {
        let hex = UUID().uuidString.lowercased().replacingOccurrences(of: "-", with: "")
        return "rev_\(hex.prefix(16))"
    }

    private func fileURL(for id: String) throws -> URL {
        guard Self.isValidReviewID(id) else {
            throw ToolFailure(.invalidArgument, "invalid review_id \"\(id)\"")
        }
        return directory.appending(path: "\(id).json")
    }

    func save(_ review: PhotoCleanupReview) throws {
        let targetURL = try fileURL(for: review.id)
        try ensureDirectory()
        let data = try Self.makeEncoder().encode(review)
        try data.write(to: targetURL, options: [.atomic, .completeFileProtectionUntilFirstUserAuthentication])
        try? excludeFromBackup(at: targetURL)
        pruneIfNeeded()
    }

    func load(id: String) -> PhotoCleanupReview? {
        guard let targetURL = try? fileURL(for: id),
              let data = files.contents(atPath: targetURL.path) else { return nil }
        return try? Self.makeDecoder().decode(PhotoCleanupReview.self, from: data)
    }

    func list(limit: Int = 50) -> [PhotoCleanupReview] {
        let clamped = max(1, min(limit, maxReviews))
        return Array(allReviewsSorted().prefix(clamped))
    }

    @discardableResult
    func updateStatus(
        id: String,
        status: PhotoCleanupReviewStatus,
        result: PhotoCleanupReviewResult?,
        now: Date = Date()
    ) throws -> PhotoCleanupReview {
        guard var review = load(id: id) else {
            throw ToolFailure(.invalidArgument, "no photo cleanup review with id \"\(id)\"")
        }
        review.status = status
        review.result = result
        review.updatedAt = now
        try save(review)
        return review
    }

    func delete(id: String) throws {
        let targetURL = try fileURL(for: id)
        if files.fileExists(atPath: targetURL.path) {
            try files.removeItem(at: targetURL)
        }
    }

    // MARK: - Internals

    private func ensureDirectory() throws {
        if !files.fileExists(atPath: directory.path) {
            try files.createDirectory(at: directory, withIntermediateDirectories: true)
            try? files.setAttributes(
                [.protectionKey: FileProtectionType.completeUntilFirstUserAuthentication],
                ofItemAtPath: directory.path
            )
        }
        try? excludeFromBackup(at: directory)
    }

    private func excludeFromBackup(at url: URL) throws {
        var mutableURL = url
        var values = URLResourceValues()
        values.isExcludedFromBackup = true
        try mutableURL.setResourceValues(values)
    }

    private func allReviewsSorted() -> [PhotoCleanupReview] {
        guard let entries = try? files.contentsOfDirectory(
            at: directory,
            includingPropertiesForKeys: nil,
            options: [.skipsHiddenFiles]
        ) else { return [] }

        let decoder = Self.makeDecoder()
        var loaded: [PhotoCleanupReview] = []
        for url in entries where url.pathExtension.lowercased() == "json" {
            guard let data = files.contents(atPath: url.path),
                  let review = try? decoder.decode(PhotoCleanupReview.self, from: data) else { continue }
            loaded.append(review)
        }
        loaded.sort { lhs, rhs in
            if lhs.updatedAt != rhs.updatedAt { return lhs.updatedAt > rhs.updatedAt }
            if lhs.createdAt != rhs.createdAt { return lhs.createdAt > rhs.createdAt }
            return lhs.id > rhs.id
        }
        return loaded
    }

    private func pruneIfNeeded() {
        let sorted = allReviewsSorted()
        guard sorted.count > maxReviews else { return }
        for stale in sorted.dropFirst(maxReviews) {
            if let url = try? fileURL(for: stale.id) {
                try? files.removeItem(at: url)
            }
        }
    }

    private static func makeEncoder() -> JSONEncoder {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.prettyPrinted, .sortedKeys, .withoutEscapingSlashes]
        encoder.dateEncodingStrategy = .iso8601
        return encoder
    }

    private static func makeDecoder() -> JSONDecoder {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        return decoder
    }
}
