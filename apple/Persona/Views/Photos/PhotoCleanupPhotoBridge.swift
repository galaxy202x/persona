#if os(iOS)
import AVFoundation
import Foundation
import os
import Photos
import UIKit

// MARK: - Sendable helpers for PhotoKit background execution (P1 / P8 / P11)

private nonisolated struct PhotoCleanupSendableBox<Value>: @unchecked Sendable {
    let value: Value
}

private nonisolated final class PhotoCleanupSingleResume<Value: Sendable>: Sendable {
    private let state: OSAllocatedUnfairLock<CheckedContinuation<Value, Never>?>

    init(_ continuation: CheckedContinuation<Value, Never>) {
        self.state = OSAllocatedUnfairLock(initialState: continuation)
    }

    func resume(returning value: Value) {
        let continuation = state.withLock { stored -> CheckedContinuation<Value, Never>? in
            let current = stored
            stored = nil
            return current
        }
        continuation?.resume(returning: value)
    }
}

// MARK: - Off-main-actor local thumbnail & high-res preview loader (P1 / P8 / P11)

actor PhotoCleanupThumbnailLoader {
    private let imageManager = PHCachingImageManager()
    private let thumbnailCache: NSCache<NSString, UIImage> = {
        let cache = NSCache<NSString, UIImage>()
        cache.countLimit = 180
        cache.totalCostLimit = 48 * 1024 * 1024
        return cache
    }()

    private var assetsByID: [String: PHAsset] = [:]
    private var lastPreheatedIDs: [String] = []
    private var lastPreheatedSize: CGSize = .zero
    private var authorizationTask: Task<PHAuthorizationStatus, Never>?

    private func ensureReadWriteAuthorization() async -> PHAuthorizationStatus {
        let current = PHPhotoLibrary.authorizationStatus(for: .readWrite)
        if current != .notDetermined {
            return current
        }
        if let existingTask = authorizationTask {
            return await existingTask.value
        }
        let task = Task.detached(priority: .userInitiated) {
            await PHPhotoLibrary.requestAuthorization(for: .readWrite)
        }
        authorizationTask = task
        let status = await task.value
        authorizationTask = nil
        return status
    }

    /// Resolves local `PHAsset`s off the main actor and preheats initial grid thumbnails via `PHCachingImageManager`.
    /// Returns asset IDs that are missing or inaccessible locally (e.g. already deleted or outside Limited access).
    func prepare(ids: [String], thumbnailPixelSize: CGSize) async -> Set<String> {
        guard !ids.isEmpty else { return [] }

        let auth = await ensureReadWriteAuthorization()
        guard auth == .authorized || auth == .limited else {
            assetsByID.removeAll()
            return Set(ids)
        }

        let fetched = PHAsset.fetchAssets(withLocalIdentifiers: ids, options: nil)
        var resolved: [String: PHAsset] = [:]
        fetched.enumerateObjects { asset, _, _ in
            resolved[asset.localIdentifier] = asset
        }
        assetsByID = resolved

        let preheatAssets = ids.prefix(60).compactMap { resolved[$0] }
        if !preheatAssets.isEmpty, thumbnailPixelSize.width > 0, thumbnailPixelSize.height > 0 {
            let options = Self.gridThumbnailOptions()
            imageManager.stopCachingImagesForAllAssets()
            imageManager.startCachingImages(
                for: preheatAssets,
                targetSize: thumbnailPixelSize,
                contentMode: .aspectFill,
                options: options
            )
            lastPreheatedIDs = preheatAssets.map(\.localIdentifier)
            lastPreheatedSize = thumbnailPixelSize
        }

        return Set(ids).subtracting(resolved.keys)
    }

    func thumbnail(for assetID: String, targetPixelSize: CGSize) async -> UIImage? {
        let clampedSide = max(1, Int(max(targetPixelSize.width, targetPixelSize.height).rounded()))
        let cacheKey = "\(assetID)|\(clampedSide)" as NSString
        if let cached = thumbnailCache.object(forKey: cacheKey) {
            return cached
        }

        let auth = await ensureReadWriteAuthorization()
        guard auth == .authorized || auth == .limited else { return nil }

        let asset: PHAsset?
        if let existing = assetsByID[assetID] {
            asset = existing
        } else {
            let fetched = PHAsset.fetchAssets(withLocalIdentifiers: [assetID], options: nil)
            if let found = fetched.firstObject {
                assetsByID[assetID] = found
                asset = found
            } else {
                asset = nil
            }
        }
        guard let asset else { return nil }

        let size = CGSize(width: clampedSide, height: clampedSide)
        let options = Self.gridThumbnailOptions()
        let manager = imageManager

        let box: PhotoCleanupSendableBox<UIImage?> = await withCheckedContinuation { continuation in
            let gate = PhotoCleanupSingleResume(continuation)
            manager.requestImage(
                for: asset,
                targetSize: size,
                contentMode: .aspectFill,
                options: options
            ) { @Sendable image, info in
                if let cancelled = info?[PHImageCancelledKey] as? Bool, cancelled {
                    gate.resume(returning: PhotoCleanupSendableBox(value: nil))
                    return
                }
                let degraded = (info?[PHImageResultIsDegradedKey] as? Bool) ?? false
                if degraded && image != nil {
                    return
                }
                gate.resume(returning: PhotoCleanupSendableBox(value: image))
            }
        }

        if let image = box.value {
            let cost = Int(image.size.width * image.scale * image.size.height * image.scale * 4)
            thumbnailCache.setObject(image, forKey: cacheKey, cost: max(1, cost))
        }
        return box.value
    }

    /// Loads a local high-resolution image or video poster frame off the main actor (P1 / P8).
    func previewImage(for assetID: String, maxPixelEdge: Int) async -> UIImage? {
        let auth = await ensureReadWriteAuthorization()
        guard auth == .authorized || auth == .limited else { return nil }

        let asset: PHAsset?
        if let existing = assetsByID[assetID] {
            asset = existing
        } else {
            let fetched = PHAsset.fetchAssets(withLocalIdentifiers: [assetID], options: nil)
            if let found = fetched.firstObject {
                assetsByID[assetID] = found
                asset = found
            } else {
                asset = nil
            }
        }
        guard let asset else { return nil }

        let edge = max(256, maxPixelEdge)
        let targetSize = CGSize(width: edge, height: edge)
        let options = PHImageRequestOptions()
        options.deliveryMode = .highQualityFormat
        options.resizeMode = .exact
        options.isNetworkAccessAllowed = true
        options.isSynchronous = false

        let box: PhotoCleanupSendableBox<UIImage?> = await withCheckedContinuation { continuation in
            let gate = PhotoCleanupSingleResume(continuation)
            PHImageManager.default().requestImage(
                for: asset,
                targetSize: targetSize,
                contentMode: .aspectFit,
                options: options
            ) { @Sendable image, info in
                if let cancelled = info?[PHImageCancelledKey] as? Bool, cancelled {
                    gate.resume(returning: PhotoCleanupSendableBox(value: nil))
                    return
                }
                let degraded = (info?[PHImageResultIsDegradedKey] as? Bool) ?? false
                if degraded && image != nil {
                    return
                }
                gate.resume(returning: PhotoCleanupSendableBox(value: image))
            }
        }

        if let image = box.value {
            return image
        }
        if asset.mediaType == .video {
            return await loadVideoPosterFrame(asset: asset, maxPixelEdge: edge)
        }
        return nil
    }

    func reset() {
        imageManager.stopCachingImagesForAllAssets()
        thumbnailCache.removeAllObjects()
        assetsByID.removeAll()
        lastPreheatedIDs.removeAll()
        lastPreheatedSize = .zero
    }

    private func loadVideoPosterFrame(asset: PHAsset, maxPixelEdge: Int) async -> UIImage? {
        let avBox: PhotoCleanupSendableBox<AVAsset?> = await withCheckedContinuation { continuation in
            let options = PHVideoRequestOptions()
            options.isNetworkAccessAllowed = true
            options.deliveryMode = .automatic
            options.version = .current
            let gate = PhotoCleanupSingleResume(continuation)
            PHImageManager.default().requestAVAsset(forVideo: asset, options: options) { @Sendable avAsset, _, info in
                if let cancelled = info?[PHImageCancelledKey] as? Bool, cancelled {
                    gate.resume(returning: PhotoCleanupSendableBox(value: nil))
                    return
                }
                gate.resume(returning: PhotoCleanupSendableBox(value: avAsset))
            }
        }
        guard let avAsset = avBox.value else { return nil }
        let generator = AVAssetImageGenerator(asset: avAsset)
        generator.appliesPreferredTrackTransform = true
        generator.maximumSize = CGSize(width: maxPixelEdge, height: maxPixelEdge)
        guard let cgImage = try? await generator.image(at: .zero).image else { return nil }
        return UIImage(cgImage: cgImage)
    }

    private nonisolated static func gridThumbnailOptions() -> PHImageRequestOptions {
        let options = PHImageRequestOptions()
        options.deliveryMode = .highQualityFormat
        options.resizeMode = .fast
        // Keep grid scrolling strictly local and zero-traffic; high-res preview can fetch from iCloud on demand.
        options.isNetworkAccessAllowed = false
        options.isSynchronous = false
        return options
    }
}

// MARK: - Off-main-actor PhotoKit mutation executor (P1)

nonisolated struct PhotoCleanupLibraryExecutor: PhotoCleanupExecutorProtocol {
    func execute(_ request: PhotoCleanupExecutionRequest) async -> PhotoCleanupExecutionOutcome {
        await Task.detached(priority: .userInitiated) {
            await Self.run(request)
        }.value
    }

    /// Distinguishes assets that are genuinely gone under full `.authorized` access from assets
    /// that may merely be hidden under `.limited` Photos access and remain retryable.
    static func partitionMissingAssets(
        _ missing: [String],
        authorizationStatus: PHAuthorizationStatus
    ) -> (permanentlyMissing: [String], retryableFailed: [String], errorMessage: String?) {
        guard !missing.isEmpty else {
            return ([], [], nil)
        }
        if authorizationStatus == .authorized {
            return (missing, [], nil)
        }
        return (
            [],
            missing,
            String(
                localized: "Some selected items aren't available with Limited Photos access. Expand access in iOS Settings and try again."
            )
        )
    }

    private static func run(_ request: PhotoCleanupExecutionRequest) async -> PhotoCleanupExecutionOutcome {
        var auth = PHPhotoLibrary.authorizationStatus(for: .readWrite)
        if auth == .notDetermined {
            auth = await PHPhotoLibrary.requestAuthorization(for: .readWrite)
        }
        guard auth == .authorized || auth == .limited else {
            let requestedIDs = PhotoCleanupReviewFormatting.deduplicatedOrdered(
                request.deleteAssetIDs + request.archiveGroups.flatMap(\.assetIDs)
            )
            return PhotoCleanupExecutionOutcome(
                failedIDs: requestedIDs,
                errorMessage: String(localized: "Photos access is required to clean up or archive items. Enable access in iOS Settings.")
            )
        }

        var deletedIDs: [String] = []
        var archivedIDs: [String] = []
        var permanentlyMissingIDs: [String] = []
        var failedIDs: [String] = []
        var errorMessage: String?

        // Run the single system delete prompt first so cancelling leaves the library untouched.
        if !request.deleteAssetIDs.isEmpty {
            let (existing, missing) = fetchAssets(ids: request.deleteAssetIDs)
            let partitioned = partitionMissingAssets(missing, authorizationStatus: auth)
            permanentlyMissingIDs.append(contentsOf: partitioned.permanentlyMissing)
            failedIDs.append(contentsOf: partitioned.retryableFailed)
            if errorMessage == nil, let missingError = partitioned.errorMessage {
                errorMessage = missingError
            }

            if !existing.isEmpty {
                let assetsBox = PhotoCleanupSendableBox(value: existing)
                let existingIDs = existing.map(\.localIdentifier)
                do {
                    try await performLibraryChanges { @Sendable in
                        PHAssetChangeRequest.deleteAssets(assetsBox.value as NSArray)
                    }
                    deletedIDs.append(contentsOf: existingIDs)
                } catch where isUserCancellation(error) {
                    return PhotoCleanupExecutionOutcome(deleteCancelledByUser: true)
                } catch {
                    failedIDs.append(contentsOf: existingIDs)
                    if errorMessage == nil {
                        errorMessage = error.localizedDescription
                    }
                }
            }
        }

        let deletedSet = Set(deletedIDs)

        // Non-destructive archive groups: find or create target user album and batch addAssets.
        for group in request.archiveGroups {
            let candidateIDs = group.assetIDs.filter { !deletedSet.contains($0) }
            guard !candidateIDs.isEmpty else { continue }
            let (existing, missing) = fetchAssets(ids: candidateIDs)
            let partitioned = partitionMissingAssets(missing, authorizationStatus: auth)
            permanentlyMissingIDs.append(contentsOf: partitioned.permanentlyMissing)
            failedIDs.append(contentsOf: partitioned.retryableFailed)
            if errorMessage == nil, let missingError = partitioned.errorMessage {
                errorMessage = missingError
            }
            guard !existing.isEmpty else { continue }

            let existingIDs = existing.map(\.localIdentifier)
            do {
                guard let album = try await resolveWritableAlbum(
                    targetAlbumID: group.targetAlbumID,
                    targetAlbumTitle: group.targetAlbumTitle
                ) else {
                    failedIDs.append(contentsOf: existingIDs)
                    if errorMessage == nil {
                        errorMessage = String(localized: "Could not find or create the target album.")
                    }
                    continue
                }

                let albumBox = PhotoCleanupSendableBox(value: album)
                let assetsBox = PhotoCleanupSendableBox(value: existing)
                try await performLibraryChanges { @Sendable in
                    PHAssetCollectionChangeRequest(for: albumBox.value)?.addAssets(assetsBox.value as NSArray)
                }
                archivedIDs.append(contentsOf: existingIDs)
            } catch {
                failedIDs.append(contentsOf: existingIDs)
                if errorMessage == nil {
                    errorMessage = error.localizedDescription
                }
            }
        }

        return PhotoCleanupExecutionOutcome(
            deletedIDs: PhotoCleanupReviewFormatting.deduplicatedOrdered(deletedIDs),
            archivedIDs: PhotoCleanupReviewFormatting.deduplicatedOrdered(archivedIDs),
            permanentlyMissingIDs: PhotoCleanupReviewFormatting.deduplicatedOrdered(permanentlyMissingIDs),
            failedIDs: PhotoCleanupReviewFormatting.deduplicatedOrdered(failedIDs),
            deleteCancelledByUser: false,
            errorMessage: errorMessage
        )
    }

    private static func fetchAssets(ids: [String]) -> (existing: [PHAsset], missing: [String]) {
        guard !ids.isEmpty else { return ([], []) }
        let fetched = PHAsset.fetchAssets(withLocalIdentifiers: ids, options: nil)
        var byID: [String: PHAsset] = [:]
        fetched.enumerateObjects { asset, _, _ in
            byID[asset.localIdentifier] = asset
        }

        var existing: [PHAsset] = []
        var missing: [String] = []
        for id in ids {
            if let asset = byID[id] {
                existing.append(asset)
            } else {
                missing.append(id)
            }
        }
        return (existing, missing)
    }

    private static func resolveWritableAlbum(
        targetAlbumID: String?,
        targetAlbumTitle: String?
    ) async throws -> PHAssetCollection? {
        if let albumID = trimmed(targetAlbumID) {
            let found = PHAssetCollection.fetchAssetCollections(withLocalIdentifiers: [albumID], options: nil)
            if let collection = found.firstObject, collection.canPerform(.addContent) {
                return collection
            }
        }

        guard let title = trimmed(targetAlbumTitle) else { return nil }

        let userAlbums = PHAssetCollection.fetchAssetCollections(with: .album, subtype: .albumRegular, options: nil)
        var matched: PHAssetCollection?
        userAlbums.enumerateObjects { collection, _, stop in
            guard collection.canPerform(.addContent),
                  let existingTitle = trimmed(collection.localizedTitle),
                  existingTitle.localizedCaseInsensitiveCompare(title) == .orderedSame else { return }
            matched = collection
            stop.pointee = true
        }
        if let matched {
            return matched
        }

        let createdID = OSAllocatedUnfairLock<String?>(initialState: nil)
        try await performLibraryChanges { @Sendable in
            let request = PHAssetCollectionChangeRequest.creationRequestForAssetCollection(withTitle: title)
            let identifier = request.placeholderForCreatedAssetCollection.localIdentifier
            createdID.withLock { $0 = identifier }
        }
        guard let albumID = createdID.withLock({ $0 }), !albumID.isEmpty else {
            return nil
        }
        return PHAssetCollection.fetchAssetCollections(withLocalIdentifiers: [albumID], options: nil).firstObject
    }

    private static func performLibraryChanges(_ changes: @escaping @Sendable () -> Void) async throws {
        try await PHPhotoLibrary.shared().performChanges(changes)
    }

    private static func isUserCancellation(_ error: any Error) -> Bool {
        if let phError = error as? PHPhotosError, phError.code == .userCancelled {
            return true
        }
        let nsError = error as NSError
        if nsError.domain == PHPhotosErrorDomain && nsError.code == PHPhotosError.userCancelled.rawValue {
            return true
        }
        if let cocoaError = error as? CocoaError, cocoaError.code == .userCancelled {
            return true
        }
        return false
    }

    private static func trimmed(_ raw: String?) -> String? {
        guard let value = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !value.isEmpty else {
            return nil
        }
        return value
    }
}
#endif
