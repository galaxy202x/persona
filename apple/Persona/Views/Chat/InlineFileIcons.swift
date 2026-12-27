import MarkdownUI
import PersonaKit
import SwiftUI

// MARK: - A file's icon before its name, in the words of a message

// A linked file reads as its name, with its icon (`FileGlyph`) before it. The words hold the icon's place themselves: a space
// that starts the link (`PathMarkdown.mark`). A text renderer draws the icon there as it draws the text, so nothing loads and
// no line moves. The space being characters like any other, a tap on the icon is the link's, and what maps a touch to a
// character (a link's long press, word lookup) still counts right.

/// An icon in the words: its symbol in the style's icon language, and its color (the link's for a kind without one).
nonisolated struct InlineFileIcon: Equatable, Sendable {
    var symbol: String
    var image: Image
    var color: Color

    @MainActor init(_ path: String, folder: Bool, link: Color) {
        let glyph = FileGlyph(path)
        symbol = folder ? Theme.Icon.folder : glyph.symbol
        image = Theme.Icon.image(symbol)
        color = folder ? link : glyph.tint ?? link
    }
}

@MainActor enum InlineFileIcons {
    /// The icons of a block, by where their places start in its words as drawn. `folders`: the paths that are folders, whose
    /// names do not say so.
    static func icons(in words: DrawnWords, folders: Set<String>, link: Color = Theme.accent) -> [Int: InlineFileIcon] {
        guard words.text.contains(PathMarkdown.mark) else { return [:] }
        let text = words.text as NSString, mark = PathMarkdown.mark.utf16.count
        var out: [Int: InlineFileIcon] = [:]
        for l in words.links where l.range.length > mark && text.substring(with: NSRange(location: l.range.location, length: mark)) == PathMarkdown.mark {
            guard let path = PathLinkURL.parse(l.url)?.path ?? PathLinkURL.local(l.url)?.path else { continue }
            out[l.range.location] = InlineFileIcon(path, folder: folders.contains(path), link: link)
        }
        return out
    }
}

/// Draws lines of text with the icons of the files they name, and their inline formulas on the baseline when they have any
/// (`InlineFormulaBaselines`). Only where words hold a linked file (`fileIconFolders`).
nonisolated struct InlineFileIconRenderer: TextRenderer {
    /// By where their places start in `words`.
    var icons: [Int: InlineFileIcon]
    var words: DrawnWords
    var formulas: Bool
    var formulaPoints: CGFloat = 0

    #if DEBUG
    /// Tests: told of each icon drawn, by where its place starts.
    nonisolated(unsafe) static var drew: ((Int) -> Void)?
    #endif

    var displayPadding: EdgeInsets { formulas ? InlineFormulaBaselines(points: formulaPoints).displayPadding : EdgeInsets() }

    func draw(layout: Text.Layout, in context: inout GraphicsContext) {
        if formulas { InlineFormulaBaselines(points: formulaPoints).draw(layout: layout, in: &context) } else { for line in layout { context.draw(line) } }
        guard !icons.isEmpty else { return }
        var places = DrawnPlaces(words)
        for line in layout {
            places.next(line)
            for run in line {
                // The place starts its link, and a link's words are runs of their own; after right-to-left words the place itself
                // runs that way.
                let mark = PathMarkdown.mark.count
                guard let at = run.prefix(mark).compactMap({ places.place(of: $0) }).min(), let icon = icons[at] else { continue }
                #if DEBUG
                Self.drew?(at)
                #endif
                let place = run.prefix(mark).map(\.typographicBounds.rect).reduce(CGRect.null) { $0.union($1) }
                var symbol = context.resolve(icon.image)
                symbol.shading = .color(icon.color)
                let side = place.width * Self.side
                let scale = min(side / symbol.size.width, side / symbol.size.height)
                let size = CGSize(width: symbol.size.width * scale, height: symbol.size.height * scale)
                context.draw(symbol, in: CGRect(x: place.minX + (side - size.width) / 2, y: place.midY - size.height / 2, width: size.width, height: size.height))
            }
        }
    }

    /// The square an icon is drawn in, of its place's width: about the text's size, the rest the gap before the name.
    private static let side: CGFloat = 0.8
}

extension EnvironmentValues {
    /// The paths of a whole answer drawn in pieces, for the names of the files in each (`LinkedMarkdown.names`).
    @Entry var answerFiles: [String] = []
    /// Set where a message's words link a file (`LinkedMarkdown`): the linked paths that are folders. Its blocks are drawn by
    /// `InlineFileIconRenderer`; nil everywhere else, as `drawsFormulas` is off and for the same cost.
    @Entry var fileIconFolders: Set<String>? = nil
}
