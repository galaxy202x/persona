import CoreGraphics
import Foundation
import UIKit

/// Pure layout calculator for numbered contact sheets (`phone_photos_contact_sheet`).
nonisolated struct PhotosContactSheetLayout: Sendable, Equatable {
    static let maxItems = 25
    static let defaultTileSize = 240
    static let minTileSize = 128
    static let maxTileSize = 384
    static let minColumns = 2
    static let maxColumns = 5
    static let jpegQuality: CGFloat = 0.72

    let itemCount: Int
    let columns: Int
    let rows: Int
    let tileSize: Int
    let gap: Int
    let padding: Int

    init(itemCount: Int, tileSize: Int = defaultTileSize, columns requestedColumns: Int? = nil, gap: Int = 6, padding: Int = 8) {
        let clampedCount = max(1, min(itemCount, Self.maxItems))
        let clampedTile = max(Self.minTileSize, min(tileSize, Self.maxTileSize))
        let resolvedColumns: Int
        if let requestedColumns {
            resolvedColumns = max(Self.minColumns, min(requestedColumns, Self.maxColumns))
        } else {
            resolvedColumns = Self.autoColumns(for: clampedCount)
        }
        self.itemCount = clampedCount
        self.columns = resolvedColumns
        self.rows = max(1, Int(ceil(Double(clampedCount) / Double(resolvedColumns))))
        self.tileSize = clampedTile
        self.gap = max(0, gap)
        self.padding = max(0, padding)
    }

    /// Auto-chooses a balanced column count:
    /// 1 -> 1, 2..4 -> 2, 5..9 -> 3, 10..16 -> 4, 17..25 -> 5.
    static func autoColumns(for count: Int) -> Int {
        guard count > 1 else { return 1 }
        let root = Int(ceil(sqrt(Double(count))))
        return max(minColumns, min(root, maxColumns))
    }

    var canvasSize: CGSize {
        let width = padding * 2 + columns * tileSize + max(0, columns - 1) * gap
        let height = padding * 2 + rows * tileSize + max(0, rows - 1) * gap
        return CGSize(width: width, height: height)
    }

    func tileRect(at index: Int) -> CGRect {
        let row = index / columns
        let column = index % columns
        let x = padding + column * (tileSize + gap)
        let y = padding + row * (tileSize + gap)
        return CGRect(x: x, y: y, width: tileSize, height: tileSize)
    }
}

/// Input tile rendered into one cell of the contact sheet.
nonisolated struct PhotosContactSheetTile: @unchecked Sendable {
    let index: Int // 1-based badge number
    let image: UIImage?
    let videoDurationSeconds: Double?
    let missingLabel: String?

    init(index: Int, image: UIImage?, videoDurationSeconds: Double? = nil, missingLabel: String? = nil) {
        self.index = index
        self.image = image
        self.videoDurationSeconds = videoDurationSeconds
        self.missingLabel = missingLabel
    }
}

/// Off-main-actor contact sheet renderer producing one numbered JPEG grid image.
nonisolated enum PhotosContactSheetRenderer {
    struct RenderedSheet: Sendable {
        let jpegData: Data
        let width: Int
        let height: Int
    }

    /// Renders `tiles` into a single JPEG contact sheet with crisp `#1`..`#N` badges.
    static func render(
        tiles: [PhotosContactSheetTile],
        layout: PhotosContactSheetLayout,
        jpegQuality: CGFloat = PhotosContactSheetLayout.jpegQuality
    ) -> RenderedSheet? {
        let canvas = layout.canvasSize
        guard canvas.width > 0, canvas.height > 0 else { return nil }

        let format = UIGraphicsImageRendererFormat.default()
        format.scale = 1
        format.opaque = true

        let image = UIGraphicsImageRenderer(size: canvas, format: format).image { ctx in
            let cg = ctx.cgContext

            // Dark neutral canvas background so bright screenshots and dark photos both separate cleanly.
            cg.setFillColor(UIColor(red: 0.08, green: 0.08, blue: 0.10, alpha: 1.0).cgColor)
            cg.fill(CGRect(origin: .zero, size: canvas))

            for (offset, tile) in tiles.prefix(layout.itemCount).enumerated() {
                let rect = layout.tileRect(at: offset)
                drawTile(tile, in: rect, context: cg)
            }
        }

        guard let jpeg = image.jpegData(compressionQuality: jpegQuality) else { return nil }
        return RenderedSheet(jpegData: jpeg, width: Int(canvas.width), height: Int(canvas.height))
    }

    private static func drawTile(_ tile: PhotosContactSheetTile, in rect: CGRect, context: CGContext) {
        context.saveGState()
        defer { context.restoreGState() }

        let cornerRadius: CGFloat = max(4, min(10, rect.width * 0.03))
        let clipPath = UIBezierPath(roundedRect: rect, cornerRadius: cornerRadius)
        clipPath.addClip()

        // Cell backdrop
        context.setFillColor(UIColor(red: 0.14, green: 0.14, blue: 0.17, alpha: 1.0).cgColor)
        context.fill(rect)

        if let photo = tile.image {
            // Aspect-fit preserves full screenshot/document edges while filling the tile cleanly.
            let target = aspectFitRect(imageSize: photo.size, boundingRect: rect)
            photo.draw(in: target)
        } else {
            drawMissingPlaceholder(label: tile.missingLabel ?? "N/A", in: rect)
        }

        // Subtle cell border for clear grid separation.
        context.setStrokeColor(UIColor(white: 1.0, alpha: 0.16).cgColor)
        context.setLineWidth(1)
        context.addPath(clipPath.cgPath)
        context.strokePath()

        // High-contrast top-left #N badge.
        drawIndexBadge(number: tile.index, in: rect, context: context)

        // Optional bottom-right duration pill for videos.
        if let duration = tile.videoDurationSeconds, duration >= 0 {
            drawDurationBadge(seconds: duration, in: rect, context: context)
        }
    }

    private static func aspectFitRect(imageSize: CGSize, boundingRect: CGRect) -> CGRect {
        guard imageSize.width > 0, imageSize.height > 0 else { return boundingRect }
        let widthRatio = boundingRect.width / imageSize.width
        let heightRatio = boundingRect.height / imageSize.height
        let scale = min(widthRatio, heightRatio)
        let width = imageSize.width * scale
        let height = imageSize.height * scale
        return CGRect(
            x: boundingRect.midX - width / 2,
            y: boundingRect.midY - height / 2,
            width: width,
            height: height
        )
    }

    private static func drawMissingPlaceholder(label: String, in rect: CGRect) {
        let fontSize = max(12, (rect.width * 0.085).rounded())
        let attrs: [NSAttributedString.Key: Any] = [
            .font: UIFont.systemFont(ofSize: fontSize, weight: .semibold),
            .foregroundColor: UIColor(white: 0.72, alpha: 1.0),
        ]
        let text = NSString(string: label)
        let size = text.size(withAttributes: attrs)
        let origin = CGPoint(
            x: rect.midX - size.width / 2,
            y: rect.midY - size.height / 2
        )
        text.draw(at: origin, withAttributes: attrs)
    }

    private static func drawIndexBadge(number: Int, in rect: CGRect, context: CGContext) {
        let text = NSString(string: "#\(number)")
        let fontSize = max(13, (rect.width * 0.11).rounded())
        let attrs: [NSAttributedString.Key: Any] = [
            .font: UIFont.monospacedDigitSystemFont(ofSize: fontSize, weight: .bold),
            .foregroundColor: UIColor.white,
        ]
        let textSize = text.size(withAttributes: attrs)
        let padX: CGFloat = max(6, (rect.width * 0.032).rounded())
        let padY: CGFloat = max(3, (rect.width * 0.018).rounded())
        let inset: CGFloat = max(5, (rect.width * 0.03).rounded())
        let badgeRect = CGRect(
            x: rect.minX + inset,
            y: rect.minY + inset,
            width: textSize.width + padX * 2,
            height: textSize.height + padY * 2
        )
        let badgePath = UIBezierPath(roundedRect: badgeRect, cornerRadius: badgeRect.height / 2)

        context.saveGState()
        context.setFillColor(UIColor(white: 0.0, alpha: 0.84).cgColor)
        context.addPath(badgePath.cgPath)
        context.fillPath()

        context.setStrokeColor(UIColor(white: 1.0, alpha: 0.82).cgColor)
        context.setLineWidth(1.2)
        context.addPath(badgePath.cgPath)
        context.strokePath()
        context.restoreGState()

        text.draw(
            at: CGPoint(x: badgeRect.minX + padX, y: badgeRect.minY + padY),
            withAttributes: attrs
        )
    }

    private static func drawDurationBadge(seconds: Double, in rect: CGRect, context: CGContext) {
        let totalSeconds = max(0, Int(seconds.rounded()))
        let minutes = totalSeconds / 60
        let remainder = totalSeconds % 60
        let formatted = String(format: "%d:%02d", minutes, remainder)
        let text = NSString(string: "▶ \(formatted)")
        let fontSize = max(11, (rect.width * 0.075).rounded())
        let attrs: [NSAttributedString.Key: Any] = [
            .font: UIFont.monospacedDigitSystemFont(ofSize: fontSize, weight: .semibold),
            .foregroundColor: UIColor.white,
        ]
        let textSize = text.size(withAttributes: attrs)
        let padX: CGFloat = max(5, (rect.width * 0.025).rounded())
        let padY: CGFloat = max(2, (rect.width * 0.014).rounded())
        let inset: CGFloat = max(5, (rect.width * 0.03).rounded())
        let width = textSize.width + padX * 2
        let height = textSize.height + padY * 2
        let badgeRect = CGRect(
            x: rect.maxX - inset - width,
            y: rect.maxY - inset - height,
            width: width,
            height: height
        )
        let badgePath = UIBezierPath(roundedRect: badgeRect, cornerRadius: height / 2)

        context.saveGState()
        context.setFillColor(UIColor(white: 0.0, alpha: 0.78).cgColor)
        context.addPath(badgePath.cgPath)
        context.fillPath()
        context.restoreGState()

        text.draw(
            at: CGPoint(x: badgeRect.minX + padX, y: badgeRect.minY + padY),
            withAttributes: attrs
        )
    }
}
