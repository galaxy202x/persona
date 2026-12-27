import SwiftUI
#if os(iOS)
import UIKit
#endif

/// Composite `.task(id:)` identity for thumbnail and preview loads so SwiftUI automatically
/// retries when the shared loader finishes binding or when an asset's missing status changes.
nonisolated struct PhotoCleanupPreviewLoadKey: Sendable, Equatable {
    let itemID: String
    let hasLoader: Bool
    let isMissing: Bool
}

/// Native grouped-grid visual review & cleanup page opened from `persona://open/photos-review/<id>`
/// or `persona://photos/review/<id>` via `HubLinkSheet.photoReview(String)`.
struct PhotoCleanupReviewView: View {
    let reviewID: String
    @State private var viewModel: PhotoCleanupReviewViewModel

    init(reviewID: String) {
        self.reviewID = reviewID
        _viewModel = State(initialValue: PhotoCleanupReviewViewModel(reviewID: reviewID))
    }

    var body: some View {
        #if os(iOS)
        PhotoCleanupReviewIOSBody(viewModel: viewModel)
        #else
        PhotoCleanupReviewUnsupportedBody(viewModel: viewModel)
        #endif
    }
}

#if os(iOS)
private struct PhotoCleanupReviewIOSBody: View {
    @Bindable var viewModel: PhotoCleanupReviewViewModel
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.displayScale) private var displayScale
    @State private var thumbnailLoader: PhotoCleanupThumbnailLoader?
    @State private var previewSelection: PhotoCleanupReviewPreviewSelection?
    @State private var confirmingCancel = false

    var body: some View {
        Group {
            switch viewModel.loadState {
            case .idle, .loading:
                ProgressView()
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .themedPage()
            case .notFound:
                EmptyStateView(
                    symbol: Theme.Icon.photos,
                    title: String(localized: "Review Not Found"),
                    message: String(localized: "This photo cleanup review is no longer on this device or may have expired.")
                )
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .themedPage()
            case .loaded:
                if let review = viewModel.review {
                    loadedContent(review)
                }
            }
        }
        .navigationTitle(viewModel.review?.title ?? String(localized: "Photo Review"))
        .navigationBarTitleDisplayMode(.inline)
        .task(id: viewModel.reviewID) {
            await viewModel.load()
            guard !Task.isCancelled else { return }
            let ids = viewModel.allAssetIDs
            guard !ids.isEmpty else { return }
            let loader = thumbnailLoader ?? PhotoCleanupThumbnailLoader()
            if thumbnailLoader == nil {
                thumbnailLoader = loader
            }
            let pixelEdge = max(180, Int((Theme.Size.box120 * displayScale).rounded()))
            let missing = await loader.prepare(
                ids: ids,
                thumbnailPixelSize: CGSize(width: pixelEdge, height: pixelEdge)
            )
            guard !Task.isCancelled else { return }
            viewModel.markMissingAssets(missing)
        }
        .onDisappear {
            let loader = thumbnailLoader
            thumbnailLoader = nil
            if let loader {
                Task { await loader.reset() }
            }
        }
        .sheet(item: $previewSelection) { selection in
            NavigationStack {
                PhotoCleanupPreviewSheet(
                    selection: selection,
                    isSelected: viewModel.isSelected(selection.item.id),
                    isMissing: viewModel.isMissing(selection.item.id),
                    canEdit: viewModel.canEdit,
                    loader: thumbnailLoader,
                    onToggleSelection: {
                        Haptics.selection()
                        withAnimation(reduceMotion ? nil : Theme.Motion.state) {
                            viewModel.toggleItem(selection.item.id)
                        }
                    }
                )
                .toolbar {
                    SheetClose(id: "photo-review-preview-close") {
                        previewSelection = nil
                    }
                }
            }
        }
        .confirmationDialog(
            String(localized: "Keep all photos and cancel this review?"),
            isPresented: $confirmingCancel,
            titleVisibility: .visible
        ) {
            Button(String(localized: "Keep All"), role: .destructive) {
                Task {
                    let cancelled = await viewModel.cancelReview()
                    if cancelled {
                        Haptics.success()
                    } else {
                        Haptics.error()
                    }
                }
            }
            Button(String(localized: "Continue Reviewing"), role: .cancel) {}
        } message: {
            Text("Nothing will be deleted or archived. All items will be recorded as kept.")
        }
        .accessibilityIdentifier("photo-cleanup-review-page")
    }

    private func loadedContent(_ review: PhotoCleanupReview) -> some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Theme.Space.block) {
                if let banner = viewModel.statusBanner {
                    NoticeBanner(
                        text: banner.message,
                        tone: bannerTone(banner.tone),
                        lineLimit: nil,
                        dismiss: { viewModel.dismissBanner() }
                    )
                }

                if review.status != .pending {
                    PhotoCleanupFinishedCard(review: review)
                } else {
                    headerOverview(review)
                }

                ForEach(review.groups) { group in
                    PhotoCleanupGroupSection(
                        group: group,
                        selectionState: viewModel.groupState(for: group.id),
                        isInteractive: viewModel.canEdit,
                        isSelected: { viewModel.isSelected($0) },
                        isMissing: { viewModel.isMissing($0) },
                        loader: thumbnailLoader,
                        onToggleGroup: {
                            Haptics.tap()
                            withAnimation(reduceMotion ? nil : Theme.Motion.state) {
                                viewModel.toggleGroup(group.id)
                            }
                        },
                        onToggleItem: { itemID in
                            Haptics.selection()
                            withAnimation(reduceMotion ? nil : Theme.Motion.state) {
                                viewModel.toggleItem(itemID)
                            }
                        },
                        onPreviewItem: { item in
                            Haptics.tap()
                            previewSelection = PhotoCleanupReviewPreviewSelection(
                                groupID: group.id,
                                groupTitle: group.title,
                                groupReason: group.reason,
                                action: group.action,
                                targetAlbumTitle: group.targetAlbumTitle,
                                item: item
                            )
                        }
                    )
                }
            }
            .padding(.horizontal, Theme.Space.page)
            .padding(.vertical, Theme.Space.m)
        }
        .themedGroupedPage()
        .safeAreaInset(edge: .bottom, spacing: Theme.Space.flush) {
            if review.status == .pending {
                PhotoCleanupActionBar(
                    summary: viewModel.summary,
                    canExecute: viewModel.canExecute,
                    isExecuting: viewModel.isExecuting,
                    onExecute: {
                        Task {
                            let completed = await viewModel.executeSelected()
                            if completed {
                                Haptics.success()
                            } else {
                                Haptics.attention()
                            }
                        }
                    },
                    onCancelAll: {
                        Haptics.tap()
                        confirmingCancel = true
                    }
                )
            }
        }
    }

    private func headerOverview(_ review: PhotoCleanupReview) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if let summaryText = review.summary, !summaryText.isEmpty {
                Text(summaryText)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }

            FlowLayoutRow(spacing: Theme.Space.s) {
                Chip(
                    text: String(localized: "\(viewModel.summary.selectedTotalCount) of \(viewModel.summary.totalItemCount) selected"),
                    symbol: Theme.Icon.photos,
                    look: .neutral
                )
                if let freed = PhotoCleanupReviewFormatting.byteSize(viewModel.summary.estimatedFreedBytes) {
                    Chip(
                        text: String(localized: "Est. \(freed)"),
                        symbol: Theme.Icon.storage,
                        look: .tint(Theme.positive)
                    )
                }
            }
        }
        .card()
    }

    private func bannerTone(_ tone: PhotoCleanupReviewViewModel.Banner.Tone) -> NoticeBanner<EmptyView>.Tone {
        switch tone {
        case .neutral: .neutral
        case .caution: .caution
        case .danger: .danger
        }
    }
}

// MARK: - Group section & responsive 3-column grid

private struct PhotoCleanupGroupSection: View {
    let group: PhotoCleanupReviewGroup
    let selectionState: PhotoCleanupGroupSelectionState
    let isInteractive: Bool
    let isSelected: (String) -> Bool
    let isMissing: (String) -> Bool
    let loader: PhotoCleanupThumbnailLoader?
    let onToggleGroup: () -> Void
    let onToggleItem: (String) -> Void
    let onPreviewItem: (PhotoCleanupReviewItem) -> Void

    private static let columns = Array(
        repeating: GridItem(.flexible(), spacing: Theme.Space.xs),
        count: Theme.Attach.columns
    )

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            header

            LazyVGrid(columns: Self.columns, spacing: Theme.Space.xs) {
                ForEach(group.items) { item in
                    PhotoCleanupGridTile(
                        item: item,
                        action: group.action,
                        selected: isSelected(item.id),
                        missing: isMissing(item.id),
                        interactive: isInteractive,
                        loader: loader,
                        onToggle: { onToggleItem(item.id) },
                        onPreview: { onPreviewItem(item) }
                    )
                }
            }
        }
        .card()
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("photo-review-group-\(group.id)")
    }

    private var header: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            HStack(alignment: .center, spacing: Theme.Space.s) {
                actionChip
                Spacer(minLength: Theme.Space.xs)
                if isInteractive {
                    Button(action: onToggleGroup) {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(groupToggleSymbol)
                                .font(Theme.Font.captionStrong)
                            Text(groupToggleLabel)
                                .font(Theme.Font.captionStrong)
                                .lineLimit(1)
                        }
                        .foregroundStyle(Theme.accent)
                        .scaledFrame(minHeight: Theme.Size.wellS)
                        .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("photo-review-group-toggle-\(group.id)")
                } else {
                    Text(String(localized: "\(group.items.count) items"))
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
            }

            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                Text(group.title)
                    .font(Theme.Font.heading)
                    .foregroundStyle(.primary)
                if isInteractive {
                    Text("\(selectionState.selectedCount)/\(selectionState.totalCount)")
                        .font(Theme.Font.captionMedium.monospacedDigit())
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
            }

            if let reason = group.reason, !reason.isEmpty {
                Text(reason)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    private var actionChip: some View {
        switch group.action {
        case .delete:
            Chip(
                text: String(localized: "Delete"),
                symbol: Theme.Icon.delete,
                look: .tint(Theme.danger)
            )
        case .archive:
            Chip(
                text: archiveChipTitle,
                symbol: Theme.Icon.archive,
                look: .tint(Theme.accent),
                shrinks: true
            )
        }
    }

    private var archiveChipTitle: String {
        if let album = group.targetAlbumTitle, !album.isEmpty {
            return String(localized: "Archive to \(album)")
        }
        return String(localized: "Archive")
    }

    private var groupToggleSymbol: String {
        switch selectionState.mode {
        case .all: Theme.Icon.successFilled
        case .partial: Theme.Icon.partlyChecked
        case .none: Theme.Icon.unchecked
        }
    }

    private var groupToggleLabel: String {
        selectionState.mode == .all
            ? String(localized: "Deselect All")
            : String(localized: "Select All")
    }
}

// MARK: - Single photo / video grid tile

private struct PhotoCleanupGridTile: View {
    let item: PhotoCleanupReviewItem
    let action: PhotoCleanupReviewAction
    let selected: Bool
    let missing: Bool
    let interactive: Bool
    let loader: PhotoCleanupThumbnailLoader?
    let onToggle: () -> Void
    let onPreview: () -> Void

    @Environment(\.displayScale) private var displayScale
    @State private var thumbnail: UIImage?

    private var accentColor: Color {
        action == .delete ? Theme.danger : Theme.accent
    }

    private var videoDurationLabel: String? {
        guard item.mediaType == "video" else { return nil }
        return PhotoCleanupReviewFormatting.videoDuration(item.durationSeconds)
    }

    private var thumbnailLoadKey: PhotoCleanupPreviewLoadKey {
        PhotoCleanupPreviewLoadKey(
            itemID: item.id,
            hasLoader: loader != nil,
            isMissing: missing
        )
    }

    var body: some View {
        ZStack {
            tileSurface
                .contentShape(.rect)
                .onTapGesture {
                    if interactive {
                        onToggle()
                    } else {
                        onPreview()
                    }
                }

            VStack(spacing: Theme.Space.flush) {
                HStack(alignment: .top, spacing: Theme.Space.flush) {
                    if interactive {
                        selectionMark
                            .padding(Theme.Space.xs)
                    }
                    Spacer(minLength: Theme.Space.flush)
                    Button(action: onPreview) {
                        ThemedIcon(Theme.Icon.enlarge)
                            .font(Theme.Font.labelHeavy)
                            .foregroundStyle(Theme.onSolid)
                            .padding(Theme.Space.xs)
                            .background(Color.black.opacity(0.55), in: .circle)
                            .padding(Theme.Space.xs)
                            .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel(String(localized: "Preview Photo"))
                    .accessibilityIdentifier("photo-review-preview-btn-\(item.id)")
                }

                Spacer(minLength: Theme.Space.flush)

                bottomBadges
            }
        }
        .aspectRatio(1, contentMode: .fit)
        .clipShape(RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous))
        .overlay {
            if interactive && selected {
                RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
                    .strokeBorder(accentColor, lineWidth: Theme.Size.rule)
            }
        }
        .contextMenu {
            Button(action: onPreview) {
                Label { Text("Preview & Details") } icon: { ThemedIcon(Theme.Icon.info) }
            }
            if interactive {
                Button(action: onToggle) {
                    Label {
                        Text(selected ? String(localized: "Keep Item") : selectVerb)
                    } icon: {
                        ThemedIcon(selected ? Theme.Icon.unchecked : Theme.Icon.successFilled)
                    }
                }
            }
        }
        .task(id: thumbnailLoadKey) {
            if missing {
                thumbnail = nil
                return
            }
            guard let loader else { return }
            let pixelSide = max(180, Int((Theme.Size.box120 * displayScale).rounded()))
            let loaded = await loader.thumbnail(
                for: item.id,
                targetPixelSize: CGSize(width: pixelSide, height: pixelSide)
            )
            guard !Task.isCancelled else { return }
            thumbnail = loaded
        }
        .accessibilityElement(children: .combine)
        .accessibilityLabel(tileAccessibilityLabel)
        .accessibilityAddTraits(selected ? [.isSelected] : [])
        .accessibilityIdentifier("photo-review-tile-\(item.id)")
    }

    @ViewBuilder
    private var tileSurface: some View {
        GeometryReader { proxy in
            if missing {
                missingPlaceholder
                    .frame(width: proxy.size.width, height: proxy.size.height)
            } else if let thumbnail {
                Image(uiImage: thumbnail)
                    .resizable()
                    .scaledToFill()
                    .frame(width: proxy.size.width, height: proxy.size.height)
                    .clipped()
                    .overlay {
                        if interactive && selected {
                            accentColor.opacity(0.14)
                        }
                    }
            } else {
                ZStack {
                    Theme.Fill.well
                    ThemedIcon(item.mediaType == "video" ? Theme.Icon.video : Theme.Icon.photo)
                        .font(Theme.Font.heading)
                        .foregroundStyle(.tertiary)
                }
                .frame(width: proxy.size.width, height: proxy.size.height)
            }
        }
    }

    private var missingPlaceholder: some View {
        VStack(spacing: Theme.Space.xs) {
            ThemedIcon(Theme.Icon.brokenImage)
                .font(Theme.Font.heading)
                .foregroundStyle(.secondary)
            Text("Unavailable")
                .font(Theme.Font.label)
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .minimumScaleFactor(0.8)
        }
        .padding(Theme.Space.xs)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(Theme.Fill.well)
    }

    private var selectionMark: some View {
        ThemedIcon(selected ? Theme.Icon.successFilled : Theme.Icon.unchecked)
            .font(Theme.Font.bodyStrong)
            .foregroundStyle(selected ? accentColor : Theme.onSolid)
            .background {
                if selected {
                    Circle()
                        .fill(Theme.onSolid)
                        .padding(Theme.Space.xxs)
                } else {
                    Circle()
                        .fill(Color.black.opacity(0.35))
                }
            }
            .accessibilityHidden(true)
    }

    @ViewBuilder
    private var bottomBadges: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            if let duration = videoDurationLabel {
                HStack(spacing: Theme.Space.xxs) {
                    ThemedIcon(Theme.Icon.video)
                        .font(Theme.Font.label)
                    Text(duration)
                        .font(Theme.Font.labelStrong.monospacedDigit())
                        .lineLimit(1)
                }
                .foregroundStyle(Theme.onSolid)
                .padding(.horizontal, Theme.Space.sm)
                .padding(.vertical, Theme.Space.xxs)
                .background(Color.black.opacity(0.65), in: .capsule)
            }

            if let reason = item.reason, !reason.isEmpty {
                Text(reason)
                    .font(Theme.Font.label)
                    .foregroundStyle(Theme.onSolid)
                    .lineLimit(1)
                    .padding(.horizontal, Theme.Space.sm)
                    .padding(.vertical, Theme.Space.xxs)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(Color.black.opacity(0.58), in: RoundedRectangle(cornerRadius: Theme.Radius.badge, style: .continuous))
            }
        }
        .padding(Theme.Space.xs)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var selectVerb: String {
        action == .delete
            ? String(localized: "Select for Delete")
            : String(localized: "Select for Archive")
    }

    private var tileAccessibilityLabel: String {
        var parts: [String] = [
            item.mediaType == "video" ? String(localized: "Video") : String(localized: "Photo")
        ]
        if missing {
            parts.append(String(localized: "Unavailable"))
        }
        if let duration = videoDurationLabel {
            parts.append(duration)
        }
        if let reason = item.reason, !reason.isEmpty {
            parts.append(reason)
        }
        if interactive {
            parts.append(selected ? String(localized: "Selected") : String(localized: "Kept"))
        }
        return parts.joined(separator: ", ")
    }
}

// MARK: - Full-size preview & reason details sheet

private struct PhotoCleanupPreviewSheet: View {
    let selection: PhotoCleanupReviewPreviewSelection
    let isSelected: Bool
    let isMissing: Bool
    let canEdit: Bool
    let loader: PhotoCleanupThumbnailLoader?
    let onToggleSelection: () -> Void

    @Environment(\.displayScale) private var displayScale
    @State private var image: UIImage?
    @State private var loading = true

    private var accentColor: Color {
        selection.action == .delete ? Theme.danger : Theme.accent
    }

    private var previewLoadKey: PhotoCleanupPreviewLoadKey {
        PhotoCleanupPreviewLoadKey(
            itemID: selection.item.id,
            hasLoader: loader != nil,
            isMissing: isMissing
        )
    }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Theme.Space.block) {
                mediaCanvas

                detailsCard
            }
            .padding(.horizontal, Theme.Space.page)
            .padding(.vertical, Theme.Space.m)
        }
        .themedGroupedPage()
        .navigationTitle(selection.groupTitle)
        .navigationBarTitleDisplayMode(.inline)
        .safeAreaInset(edge: .bottom, spacing: Theme.Space.flush) {
            if canEdit {
                previewDecisionBar
            }
        }
        .task(id: previewLoadKey) {
            if isMissing {
                image = nil
                loading = false
                return
            }
            guard let loader else {
                loading = true
                return
            }
            image = nil
            loading = true
            let edge = max(960, Int((Theme.Size.readable * displayScale).rounded()))
            let loaded = await loader.previewImage(for: selection.item.id, maxPixelEdge: edge)
            guard !Task.isCancelled else { return }
            image = loaded
            loading = false
        }
    }

    private var mediaCanvas: some View {
        ZStack {
            RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous)
                .fill(Theme.Fill.well)

            if isMissing {
                VStack(spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.brokenImage)
                        .font(Theme.Font.display)
                        .foregroundStyle(.secondary)
                    Text("Photo Unavailable")
                        .font(Theme.Font.heading)
                    Text("This item may have already been deleted or is outside the selected Photos access.")
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                        .multilineTextAlignment(.center)
                }
                .padding(Theme.Space.xl)
            } else if let image {
                Image(uiImage: image)
                    .resizable()
                    .scaledToFit()
                    .clipShape(RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
            } else if loading {
                ProgressView()
                    .padding(Theme.Space.xxl)
            } else {
                VStack(spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.brokenImage)
                        .font(Theme.Font.title)
                        .foregroundStyle(.secondary)
                    Text("Could not load preview")
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                }
                .padding(Theme.Space.xl)
            }
        }
        .frame(maxWidth: .infinity)
        .scaledFrame(minHeight: Theme.Size.box240)
        .overlay(alignment: .bottomTrailing) {
            if selection.item.mediaType == "video",
               let duration = PhotoCleanupReviewFormatting.videoDuration(selection.item.durationSeconds) {
                HStack(spacing: Theme.Space.xs) {
                    ThemedIcon(Theme.Icon.video)
                        .font(Theme.Font.label)
                    Text(String(localized: "Video poster · \(duration)"))
                        .font(Theme.Font.labelStrong.monospacedDigit())
                        .lineLimit(1)
                }
                .foregroundStyle(Theme.onSolid)
                .padding(.horizontal, Theme.Space.s)
                .padding(.vertical, Theme.Space.xs)
                .background(Color.black.opacity(0.68), in: .capsule)
                .padding(Theme.Space.s)
            }
        }
    }

    private var detailsCard: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            FlowLayoutRow(spacing: Theme.Space.s) {
                Chip(
                    text: actionLabel,
                    symbol: selection.action == .delete ? Theme.Icon.delete : Theme.Icon.archive,
                    look: .tint(accentColor),
                    shrinks: true
                )
                if canEdit {
                    Chip(
                        text: isSelected ? String(localized: "Selected") : String(localized: "Will Keep"),
                        symbol: isSelected ? Theme.Icon.successFilled : Theme.Icon.unchecked,
                        look: isSelected ? .tint(accentColor) : .neutral
                    )
                }
            }

            if let reason = effectiveReason {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Label {
                        Text("AI Suggestion Reason")
                            .font(Theme.Font.sectionHeader)
                            .foregroundStyle(.secondary)
                    } icon: {
                        ThemedIcon(Theme.Icon.ai)
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(Theme.ai)
                    }
                    Text(reason)
                        .font(Theme.Font.body)
                        .foregroundStyle(.primary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }

            VStack(alignment: .leading, spacing: Theme.Space.s) {
                if let created = PhotoCleanupReviewFormatting.createdDisplay(selection.item.created) {
                    metadataRow(icon: Theme.Icon.time, title: String(localized: "Captured"), value: created)
                }
                if let size = PhotoCleanupReviewFormatting.byteSize(selection.item.fileBytes) {
                    metadataRow(icon: Theme.Icon.storage, title: String(localized: "File Size"), value: size)
                }
                if selection.item.mediaType == "video",
                   let duration = PhotoCleanupReviewFormatting.videoDuration(selection.item.durationSeconds) {
                    metadataRow(icon: Theme.Icon.video, title: String(localized: "Duration"), value: duration)
                }
                if selection.action == .archive, let album = selection.targetAlbumTitle, !album.isEmpty {
                    metadataRow(icon: Theme.Icon.folder, title: String(localized: "Target Album"), value: album)
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    private func metadataRow(icon: String, title: String, value: String) -> some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(icon)
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .scaledFrame(width: Theme.Size.iconXS)
            Text(title)
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
            Spacer(minLength: Theme.Space.s)
            Text(value)
                .font(Theme.Font.secondaryMedium)
                .foregroundStyle(.primary)
                .multilineTextAlignment(.trailing)
        }
    }

    private var previewDecisionBar: some View {
        VStack(spacing: Theme.Space.flush) {
            Button(action: onToggleSelection) {
                HStack(spacing: Theme.Space.s) {
                    ThemedIcon(isSelected ? Theme.Icon.done : (selection.action == .delete ? Theme.Icon.delete : Theme.Icon.archive))
                    Text(toggleButtonTitle)
                        .buttonLabelLine()
                }
                .frame(maxWidth: .infinity)
            }
            .draftDecisionButton(prominent: !isSelected)
            .tint(isSelected ? Theme.positive : accentColor)
            .accessibilityIdentifier("photo-review-preview-toggle")
        }
        .padding(.horizontal, Theme.Space.page)
        .padding(.vertical, Theme.Space.m)
        .surface(in: Rectangle())
    }

    private var actionLabel: String {
        switch selection.action {
        case .delete:
            return String(localized: "Delete")
        case .archive:
            if let album = selection.targetAlbumTitle, !album.isEmpty {
                return String(localized: "Archive to \(album)")
            }
            return String(localized: "Archive")
        }
    }

    private var effectiveReason: String? {
        if let itemReason = selection.item.reason, !itemReason.isEmpty {
            return itemReason
        }
        if let groupReason = selection.groupReason, !groupReason.isEmpty {
            return groupReason
        }
        return nil
    }

    private var toggleButtonTitle: String {
        if isSelected {
            return String(localized: "Keep This Item")
        }
        return selection.action == .delete
            ? String(localized: "Select for Delete")
            : String(localized: "Select for Archive")
    }
}

// MARK: - Sticky bottom execution action bar

private struct PhotoCleanupActionBar: View {
    let summary: PhotoCleanupSelectionSummary
    let canExecute: Bool
    let isExecuting: Bool
    let onExecute: () -> Void
    let onCancelAll: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            summaryLine

            if summary.selectedDeleteCount > 0 {
                Text("Deleted items move to Recently Deleted (recoverable for 30 days) after iOS confirmation.")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }

            StackingButtonRow {
                Button(action: onCancelAll) {
                    Text("Keep All")
                        .buttonLabelLine()
                        .frame(maxWidth: .infinity)
                }
                .draftDecisionButton(prominent: false)
                .disabled(isExecuting)
                .accessibilityIdentifier("photo-review-keep-all")

                Button(action: onExecute) {
                    HStack(spacing: Theme.Space.s) {
                        if isExecuting {
                            ProgressView()
                                .controlSize(.small)
                        }
                        Text(primaryActionTitle)
                            .buttonLabelLine()
                    }
                    .frame(maxWidth: .infinity)
                }
                .draftDecisionButton(prominent: true)
                .tint(summary.selectedDeleteCount > 0 ? Theme.danger : Theme.accent)
                .disabled(!canExecute)
                .accessibilityIdentifier("photo-review-confirm")
            }
        }
        .padding(.horizontal, Theme.Space.page)
        .padding(.vertical, Theme.Space.m)
        .surface(in: Rectangle())
    }

    private var summaryLine: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
            Text(selectionSummaryText)
                .font(Theme.Font.secondaryStrong)
                .foregroundStyle(summary.hasSelection ? .primary : .secondary)
            Spacer(minLength: Theme.Space.xs)
            if let freed = PhotoCleanupReviewFormatting.byteSize(summary.estimatedFreedBytes) {
                Text(String(localized: "Est. \(freed) freed"))
                    .font(Theme.Font.captionMedium.monospacedDigit())
                    .foregroundStyle(Theme.positive)
                    .lineLimit(1)
            }
        }
    }

    private var selectionSummaryText: String {
        let del = summary.selectedDeleteCount
        let arch = summary.selectedArchiveCount
        if del > 0 && arch > 0 {
            return String(localized: "Delete \(del) · Archive \(arch)")
        }
        if del > 0 {
            return String(localized: "Delete \(del) items")
        }
        if arch > 0 {
            return String(localized: "Archive \(arch) items")
        }
        return String(localized: "No items selected")
    }

    private var primaryActionTitle: String {
        let del = summary.selectedDeleteCount
        let arch = summary.selectedArchiveCount
        if del > 0 && arch > 0 {
            return String(localized: "Delete \(del) & Archive \(arch)")
        }
        if del > 0 {
            return String(localized: "Delete \(del) items")
        }
        if arch > 0 {
            return String(localized: "Archive \(arch) items")
        }
        return String(localized: "Select Items")
    }
}

// MARK: - Completed / cancelled read-only summary card

private struct PhotoCleanupFinishedCard: View {
    let review: PhotoCleanupReview

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(review.status == .completed ? Theme.Icon.successFilled : Theme.Icon.info)
                    .font(Theme.Font.heading)
                    .foregroundStyle(review.status == .completed ? Theme.positive : .secondary)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(review.status == .completed
                        ? String(localized: "Cleanup Completed")
                        : String(localized: "Review Cancelled"))
                        .font(Theme.Font.heading)
                    Text((review.result?.updatedAt ?? review.updatedAt).formatted(date: .abbreviated, time: .shortened))
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
            }

            if let result = review.result {
                FlowLayoutRow(spacing: Theme.Space.s) {
                    if !result.deletedIDs.isEmpty {
                        Chip(
                            text: String(localized: "Deleted \(result.deletedIDs.count)"),
                            symbol: Theme.Icon.delete,
                            look: .tint(Theme.danger)
                        )
                    }
                    if !result.archivedIDs.isEmpty {
                        Chip(
                            text: String(localized: "Archived \(result.archivedIDs.count)"),
                            symbol: Theme.Icon.archive,
                            look: .tint(Theme.accent)
                        )
                    }
                    if !result.keptIDs.isEmpty {
                        Chip(
                            text: String(localized: "Kept \(result.keptIDs.count)"),
                            symbol: Theme.Icon.done,
                            look: .neutral
                        )
                    }
                    if !result.failedIDs.isEmpty {
                        Chip(
                            text: String(localized: "Unavailable \(result.failedIDs.count)"),
                            symbol: Theme.Icon.error,
                            look: .tint(Theme.caution, text: Theme.cautionText)
                        )
                    }
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
        .accessibilityIdentifier("photo-review-finished-card")
    }
}
#else
// MARK: - visionOS read-only compatibility placeholder

private struct PhotoCleanupReviewUnsupportedBody: View {
    @Bindable var viewModel: PhotoCleanupReviewViewModel

    var body: some View {
        EmptyStateView(
            symbol: Theme.Icon.photos,
            title: viewModel.review?.title ?? String(localized: "Photo Review"),
            message: String(localized: "Visual photo cleanup review is available on iPhone and iPad.")
        )
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .themedPage()
        .navigationTitle(viewModel.review?.title ?? String(localized: "Photo Review"))
        .task(id: viewModel.reviewID) {
            await viewModel.load()
        }
    }
}
#endif
