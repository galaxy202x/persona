import MarkdownUI
import SwiftUI
import UIKit
import PersonaWire

/// How wide each column of a Markdown table is drawn. MarkdownUI lays a table out as a Grid, every column as wide as
/// its widest cell; in a reply that ran a long Chinese column off the screen with nothing saying it scrolls. A table that
/// fits draws each column at a width between its narrowest and its widest cell on one line, shared out so they fill the
/// width the table was drawn at (`shared`): the long columns share what is left and wrap. Where there
/// is room, a column's narrowest keeps its figures (`6,120 / 14,800`) and short lines (`about 0.8 h`) whole and leaves a
/// column of sentences a few words' width, so the sentences wrap and the numbers do not; where there is not, only its
/// longest word stays whole, or a few characters of a column of words (`readableLine`). Only when even that does not fit
/// does the table scroll, each column then fixed at its one-line width, capped.
///
/// A table that scrolls has its columns from its words alone (#21184): when they waited for the width to come back from
/// a first layout, the table inside its sideways scroll view kept the size it measured then, and on a phone it ran off
/// the right edge and was cut under a row. A table that fits is planned at the width it was last drawn at
/// (`FittedTable`), each column exactly its share: given a range, the Grid did not share it (#39801). When that width
/// moves (a rotation, the iPad sidebar), one layout is drawn at the old widths and the next is planned at the new one.
nonisolated struct TablePlan: Equatable {
    /// The text width of each column, at least and at most (equal when the table scrolls).
    var minimum: [CGFloat]
    var maximum: [CGFloat]
    var scrolls: Bool

    /// A column's width when the table has to scroll anyway: long text wraps there.
    static let scrollCap: CGFloat = 220
    static let cellInset = Theme.Space.s
    static let border = Theme.Size.hairline
    /// The space between the Grid's columns and around them. MarkdownUI spaces and pads the Grid by the border width it
    /// reads above the table (`TableView`), where no reply sets one: its default `TableBorderStyle`, 1 pt. The rule set on
    /// the table's label (`FittedTable.drawn`, `border`) only draws. Counted as `border`, every table that fits was drawn
    /// one `border` per column and one more past the width it was planned in, its right edge out of line with the reply's
    /// text and into a box's padding (#39801).
    static let gridGap: CGFloat = 1

    /// Each cell's padding, and the Grid's spacing between the columns and around them.
    static func chrome(columns: Int) -> CGFloat {
        CGFloat(columns) * 2 * cellInset + CGFloat(columns + 1) * gridGap
    }

    /// The plan for a table measured at `width` (all of it, cells' padding and the Grid's spacing too; nil when not known
    /// yet). The chat's table (`FittedTable`) and the picture of it in a message being selected (`ReplyTable`) are planned
    /// alike.
    static func fit(_ measure: MarkdownTableText.Measure, width: CGFloat?) -> TablePlan {
        fit(natural: measure.natural, minimum: measure.minimum, whole: measure.whole, readable: measure.readable,
            available: width.map { $0 - chrome(columns: measure.natural.count) })
    }

    /// natural: each column's widest cell on one line; minimum: its longest piece that cannot wrap; whole: its widest
    /// piece kept on one line where there is room (`MarkdownTableText.Measure.whole`; empty: the minimum). available: the
    /// width for the columns' text (the cells' padding and borders already taken off), nil when not known yet (the table
    /// fits until it is, its figures whole).
    /// readable: each column's narrowest when the table is short of room (`MarkdownTableText.Measure.readable`; empty:
    /// its longest piece): a column of Chinese one or two characters a line reads worse than a table that scrolls.
    static func fit(natural: [CGFloat], minimum: [CGFloat], whole: [CGFloat] = [], readable: [CGFloat] = [],
                    available: CGFloat?) -> TablePlan {
        let n = natural.count
        let mins = (0..<n).map { min(max(readable.indices.contains($0) ? readable[$0] : 0, minimum[$0]), natural[$0]) }
        let kept = (0..<n).map { min(max(whole.indices.contains($0) ? whole[$0] : 0, mins[$0]), natural[$0]) }
        let widest = (0..<n).map { natural[$0] }
        guard let available else { return TablePlan(minimum: kept, maximum: widest, scrolls: false) }
        // Each column exactly its share: given a range, the Grid drew a column near its widest whatever the others needed.
        if kept.reduce(0, +) <= available {
            let w = shared(kept, upTo: widest, in: available)
            return TablePlan(minimum: w, maximum: w, scrolls: false)
        }
        if mins.reduce(0, +) <= available {
            let w = shared(mins, upTo: widest, in: available)
            return TablePlan(minimum: w, maximum: w, scrolls: false)
        }
        let fixed = (0..<n).map { max(mins[$0], min(natural[$0], scrollCap)) }
        return TablePlan(minimum: fixed, maximum: fixed, scrolls: true)
    }

    /// Each column's width for a table that fits: from `floor`, the width left shared out equally (a column stops at its
    /// widest, what it does not take going to the others), so they add up to `available` unless every column is at its
    /// widest. Left a range between its narrowest and its widest, the Grid drew a short column near its widest (a label
    /// column 111 pt wide where 28 pt was its share) and the table ran past the reply (#39801): a column is drawn at its
    /// share exactly.
    static func shared(_ floor: [CGFloat], upTo widest: [CGFloat], in available: CGFloat) -> [CGFloat] {
        var w = floor
        var left = available - floor.reduce(0, +)
        var open = w.indices.filter { w[$0] < widest[$0] }
        while left > 0.01, !open.isEmpty {
            let share = left / CGFloat(open.count)
            for i in open {
                let add = min(share, widest[i] - w[i])
                w[i] += add
                left -= add
            }
            open = open.filter { w[$0] < widest[$0] - 0.01 }
        }
        return w
    }
}

/// A table's cells as text, measured: what `TablePlan` needs, from the table's Markdown.
nonisolated enum MarkdownTableText {
    struct Measure: Sendable {
        var natural: [CGFloat]
        var minimum: [CGFloat]
        /// Each column's narrowest where there is room: its lines of figures (`6,120 / 14,800`, `0.5–1.5`, `40%`) and
        /// lines no wider than `shortLine` ems (`about 0.8 h`) whole, and a column of sentences at least `sentenceLine`
        /// ems (or its widest cell), so it wraps into lines and not into single characters.
        var whole: [CGFloat] = []
        /// Each column's narrowest where the table is short of room: `readableLine` ems (or its widest cell, or its longest
        /// piece if that is wider), so a column of words keeps a few characters a line or the table scrolls (#39801).
        var readable: [CGFloat] = []
        /// Each column's alignment (`alignments`).
        var alignments: [TextAlignment] = []
    }

    /// The widest line, in ems of the cell font, that is kept whole where there is room.
    static let shortLine: CGFloat = 6
    /// The narrowest a column of sentences is drawn where there is room, in ems: a label wraps between its words, not after
    /// its first character.
    static let sentenceLine: CGFloat = 5
    /// The narrowest a column of words is drawn when the table is short of room, in ems: about four Chinese characters.
    static let readableLine: CGFloat = 4

    private static let memo = TextMemo<Measure>(limit: 200)

    /// The rows of a GFM table, header first and without the delimiter row.
    static func rows(_ markdown: String, preservingInline: Bool = false) -> [[String]] {
        var rows: [[String]] = []
        let lines = markdown.split(separator: "\n").map({ $0.trimmingCharacters(in: .whitespaces) }).filter { $0.contains("|") }
        for (index, line) in lines.enumerated() {
            let body = line.hasPrefix("|") ? line.dropFirst() : line[...]
            var cells: [String] = []
            var cur = ""
            var escaped = false
            for ch in body {
                if escaped {
                    // The pipe escape belongs to the table, not the inline text (inside code it would be literal).
                    if preservingInline, ch != "|" { cur.append("\\") }
                    cur.append(ch); escaped = false; continue
                }
                if ch == "\\" { escaped = true; continue }
                if ch == "|" { cells.append(cur); cur = ""; continue }
                cur.append(ch)
            }
            if escaped { cur.append("\\") }
            if !cur.trimmingCharacters(in: .whitespaces).isEmpty { cells.append(cur) }
            let trimmed = cells.map { $0.trimmingCharacters(in: .whitespaces) }
            if index == 1, !trimmed.isEmpty, trimmed.allSatisfy({ $0.contains("-") && $0.allSatisfy { ":-".contains($0) } }) { continue } // | --- | :-: |
            rows.append(preservingInline ? trimmed : trimmed.map(plain))
        }
        return rows
    }

    /// Each column's alignment, from the table's delimiter row as GFM reads it: `--:` trailing, `:-:` centered, `:--` and
    /// `---` leading. The Grid MarkdownUI draws a table in aligns its columns so, but `FittedTableCell` gives every cell
    /// its column's whole width, so the cell aligns its words itself. Empty when there is no delimiter row.
    static func alignments(_ markdown: String) -> [TextAlignment] {
        for line in markdown.split(separator: "\n") {
            var t = line.trimmingCharacters(in: .whitespaces)
            guard t.contains("-"), t.allSatisfy({ "|-: \t".contains($0) }) else { continue }
            if t.hasPrefix("|") { t.removeFirst() }
            if t.hasSuffix("|") { t.removeLast() }
            let cells = t.split(separator: "|", omittingEmptySubsequences: false).map { $0.trimmingCharacters(in: .whitespaces) }
            guard cells.allSatisfy({ $0.contains("-") }) else { continue }
            return cells.map { c in
                switch (c.hasPrefix(":"), c.hasSuffix(":")) {
                case (true, true): .center
                case (false, true): .trailing
                default: .leading
                }
            }
        }
        return []
    }

    /// `**a**`, `` `b` ``, `[c](u)`, `<u>` → the words shown; `<br>` a line break, as MarkdownUI draws it.
    static func plain(_ s: String) -> String {
        var t = unwrapLinks(s, onlyWithCode: false)
        t = replacingLineBreaks(in: t)
        t = t.replacingOccurrences(of: #"<(https?://[^>]*)>"#, with: "$1", options: .regularExpression)
        for m in ["**", "__", "`", "~~"] { t = t.replacingOccurrences(of: m, with: "") }
        return t
    }

    /// Replaces inline Markdown links `[label](destination)` with `label` in a single budget-bounded O(n) pass.
    /// When `onlyWithCode` is true, only links whose label contains a code span are unwrapped (preserving `![...]`
    /// images) so `AttributedString(markdown:)` keeps `.code` presentation intent inside links (`CodeCopyMarkdown`,
    /// `PathMarkdown`, bold/mixed code links, titles, and balanced parentheses in destinations). When `onlyWithCode`
    /// is false (`plain`), inline images such as `![x^2](persona-math:…)` also unwrap to their alt text so destination
    /// URLs are never counted toward column width. Bracket text inside code spans stays intact.
    static func unwrapLinks(_ text: String, onlyWithCode: Bool) -> String {
        guard text.contains("]("), !onlyWithCode || text.contains("`") else { return text }
        let u = Array(text.utf16)
        let n = u.count
        let backslash: UInt16 = 0x5C, backtick: UInt16 = 0x60, bang: UInt16 = 0x21
        let openBracket: UInt16 = 0x5B, closeBracket: UInt16 = 0x5D
        let openParen: UInt16 = 0x28, closeParen: UInt16 = 0x29
        let lessThan: UInt16 = 0x3C, greaterThan: UInt16 = 0x3E
        let space: UInt16 = 0x20, tab: UInt16 = 0x09, quote: UInt16 = 0x22, apostrophe: UInt16 = 0x27

        var scanBudget = max(n * 4, 64)

        func codeSpanEnd(from start: Int) -> (end: Int?, ticksEnd: Int) {
            var ticks = 0
            while start + ticks < n, u[start + ticks] == backtick { ticks += 1 }
            let ticksEnd = start + ticks
            var j = ticksEnd
            while j < n, scanBudget > 0 {
                scanBudget -= 1
                if u[j] == backtick {
                    var run = 0
                    while j + run < n, u[j + run] == backtick { run += 1 }
                    if run == ticks { return (j + run, ticksEnd) }
                    scanBudget = max(0, scanBudget - max(0, run - 1))
                    j += run
                } else {
                    j += 1
                }
            }
            return (nil, ticksEnd)
        }

        func titleEnd(from start: Int) -> Int? {
            guard start < n, scanBudget > 0 else { return nil }
            let open = u[start]
            guard open == quote || open == apostrophe || open == openParen else { return nil }
            let close: UInt16 = open == openParen ? closeParen : open
            var k = start + 1
            while k < n, scanBudget > 0, u[k] != close {
                scanBudget -= 1
                if open == openParen, u[k] == openParen { return nil }
                k += (u[k] == backslash && k + 1 < n) ? 2 : 1
            }
            guard k < n, u[k] == close else { return nil }
            k += 1
            while k < n, scanBudget > 0, u[k] == space || u[k] == tab { scanBudget -= 1; k += 1 }
            return k < n && u[k] == closeParen ? k + 1 : nil
        }

        func destinationEnd(from start: Int) -> Int? {
            var k = start
            while k < n, scanBudget > 0, u[k] == space || u[k] == tab { scanBudget -= 1; k += 1 }
            guard k < n, scanBudget > 0 else { return nil }
            if u[k] == closeParen { return k + 1 }
            if let afterTitleOnly = titleEnd(from: k) { return afterTitleOnly }
            guard scanBudget > 0 else { return nil }
            if u[k] == lessThan {
                k += 1
                while k < n, scanBudget > 0, u[k] != greaterThan {
                    scanBudget -= 1
                    if u[k] == lessThan { return nil }
                    k += (u[k] == backslash && k + 1 < n) ? 2 : 1
                }
                guard k < n, u[k] == greaterThan else { return nil }
                k += 1
            } else {
                var depth = 0
                while k < n, scanBudget > 0, u[k] != space, u[k] != tab {
                    scanBudget -= 1
                    if u[k] == backslash, k + 1 < n { k += 2; continue }
                    if u[k] == closeParen, depth == 0 { break }
                    if u[k] == openParen { depth += 1 }
                    else if u[k] == closeParen { depth -= 1 }
                    k += 1
                }
                guard depth == 0 else { return nil }
            }
            let destEnd = k
            while k < n, scanBudget > 0, u[k] == space || u[k] == tab { scanBudget -= 1; k += 1 }
            if k < n, k > destEnd, scanBudget > 0, u[k] == quote || u[k] == apostrophe || u[k] == openParen {
                return titleEnd(from: k)
            }
            return k < n && u[k] == closeParen ? k + 1 : nil
        }

        func matchBracketed(from bracketIndex: Int) -> (labelEnd: Int, afterDest: Int, hasCode: Bool)? {
            var j = bracketIndex + 1
            var depth = 0
            var hasCode = false
            var matched = false
            while j < n, scanBudget > 0 {
                scanBudget -= 1
                if u[j] == backslash, j + 1 < n { j += 2; continue }
                if u[j] == backtick {
                    let span = codeSpanEnd(from: j)
                    if let end = span.end {
                        hasCode = true
                        j = end
                    } else {
                        j = span.ticksEnd
                    }
                    continue
                }
                if u[j] == openBracket { depth += 1; j += 1; continue }
                if u[j] == closeBracket {
                    if depth == 0 { matched = true; break }
                    depth -= 1; j += 1; continue
                }
                j += 1
            }
            guard matched, j + 1 < n, u[j + 1] == openParen,
                  let after = destinationEnd(from: j + 2) else { return nil }
            return (j, after, hasCode)
        }

        var out: [UInt16] = []
        out.reserveCapacity(n)
        var changed = false
        var i = 0
        while i < n {
            if scanBudget <= 0 {
                out.append(contentsOf: u[i..<n])
                break
            }
            if u[i] == backslash, i + 1 < n {
                out.append(u[i]); out.append(u[i + 1]); i += 2; continue
            }
            if u[i] == backtick {
                let span = codeSpanEnd(from: i)
                let next = span.end ?? span.ticksEnd
                out.append(contentsOf: u[i..<next])
                i = next
                continue
            }
            if u[i] == bang, i + 1 < n, u[i + 1] == openBracket {
                if onlyWithCode {
                    out.append(u[i]); out.append(u[i + 1]); i += 2; continue
                }
                if let match = matchBracketed(from: i + 1) {
                    out.append(contentsOf: u[(i + 2)..<match.labelEnd])
                    changed = true
                    i = match.afterDest
                    continue
                }
                out.append(u[i])
                i += 1
                continue
            }
            if u[i] == openBracket, let match = matchBracketed(from: i), !onlyWithCode || match.hasCode {
                out.append(contentsOf: u[(i + 1)..<match.labelEnd])
                changed = true
                i = match.afterDest
                continue
            }
            out.append(u[i])
            i += 1
        }
        return changed ? String(decoding: out, as: UTF16.self) : text
    }

    private static func replacingLineBreaks(in text: String) -> String {
        text.replacingOccurrences(of: #"<br\s*/?> *"#, with: "\n", options: [.regularExpression, .caseInsensitive])
    }

    /// The faces a cell's runs are drawn in, as the reply theme draws them: its words (semibold in the header), strong
    /// words semibold, inline code monospaced (the theme's `.code`), semibold where its words are.
    struct CellFonts {
        var body: UIFont
        var strong: UIFont
        var code: UIFont
        var strongCode: UIFont

        init(size: CGFloat, codeSize: CGFloat, header: Bool) {
            body = UIFont.monospacedDigitSystemFont(ofSize: size, weight: header ? .semibold : .regular)
            strong = UIFont.monospacedDigitSystemFont(ofSize: size, weight: .semibold)
            code = UIFont.monospacedSystemFont(ofSize: codeSize, weight: header ? .semibold : .regular)
            strongCode = UIFont.monospacedSystemFont(ofSize: codeSize, weight: .semibold)
        }
    }

    /// A cell's words styled as the cell draws them (`CellFonts`), so they are measured as wide as they are drawn: inline
    /// code measured in the body font made a column of code narrower than drawn, and a table planned to fit ran past
    /// the reply's right edge (#39801).
    /// Any link containing a code span is measured without its address: in a link the parser does not preserve `.code`
    /// presentation intent, and in a chat every span is wrapped in a copy or file-path link (`CodeCopyMarkdown`, `PathMarkdown`).
    private static func styledCell(_ written: String, fonts: CellFonts) -> NSAttributedString {
        let source = unwrapLinks(written, onlyWithCode: true)
        // Most cells need only the plain-text conversion. Parse possible strong and code runs with Markdown's escape and
        // nesting rules, including strong text inside links and literal asterisks inside code spans.
        if source.contains("**") || source.contains("__") || source.contains("`") || source.contains("\\"),
           let inline = try? AttributedString(
               markdown: replacingLineBreaks(in: source),
               options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace)
           ) {
            let text = NSMutableAttributedString(string: "")
            for run in inline.runs {
                let intent = run.inlinePresentationIntent ?? []
                let strong = intent.contains(.stronglyEmphasized)
                let font = intent.contains(.code) ? (strong ? fonts.strongCode : fonts.code) : (strong ? fonts.strong : fonts.body)
                text.append(NSAttributedString(string: String(inline[run.range].characters), attributes: [.font: font]))
            }
            return text
        }
        return NSAttributedString(string: plain(source), attributes: [.font: fonts.body])
    }

    /// Natural and minimum widths per column at the cell font (`fontSize`, the header semibold, digits tabular as the
    /// cells draw them), and the columns' alignments. A cell broken by `<br>` is as wide as its widest line.
    static func measure(_ markdown: String, fontSize scaledSize: CGFloat) -> Measure {
        // MarkdownUI multiplies a run's ems through and rounds the product once: the cells' words at the scaled size,
        // rounded, their inline code at `ReplyMetrics.inlineCode` of the scaled size, rounded (of the rounded size it was
        // 1 pt small at some text sizes).
        let fontSize = scaledSize.rounded()
        let codeSize = (scaledSize * ReplyMetrics.inlineCode).rounded()
        let sizes = "\(fontSize) \(codeSize)"
        return memo(sizes + "\n" + markdown) { _ in
            let rows = rows(markdown, preservingInline: true)
            // The header's cells are the table's columns: cmark drops a row's cells past them (GFM), so the chat's table
            // has no more, and neither does the picture of it measured from the reply's own text (`ReplyTable`).
            let n = rows.first?.count ?? 0
            let cells = CellFonts(size: fontSize, codeSize: codeSize, header: false)
            let headers = CellFonts(size: fontSize, codeSize: codeSize, header: true)
            var natural = Array(repeating: CGFloat(0), count: n), minimum = natural, whole = natural
            for (r, row) in rows.enumerated() {
                for (c, source) in row.prefix(n).enumerated() {
                    let w = cellMemo((r == 0 ? "h " : "b ") + sizes + "\n" + source) { _ in
                        cellWidths(source, fonts: r == 0 ? headers : cells, header: r == 0, fontSize: fontSize)
                    }
                    natural[c] = max(natural[c], w.natural)
                    minimum[c] = max(minimum[c], w.piece)
                    whole[c] = max(whole[c], w.whole)
                }
            }
            for c in 0..<n { whole[c] = max(whole[c], min(natural[c], sentenceLine * fontSize)) }
            let readable = (0..<n).map { max(minimum[$0], min(natural[$0], readableLine * fontSize)) }
            return Measure(natural: natural, minimum: minimum, whole: whole, readable: readable, alignments: alignments(markdown))
        }
    }

    /// One cell's widths in its faces: on one line; its widest piece that cannot wrap (a short header whole), capped; and
    /// what stays on one line where there is room (its lines of figures or short ones, else that piece).
    private struct CellWidths: Sendable {
        var natural: CGFloat
        var piece: CGFloat
        var whole: CGFloat
    }

    /// Per cell, by its row's kind, the sizes and its words: a streamed table changes every few characters, mostly in its
    /// last cell, and the others are not parsed and measured again.
    private static let cellMemo = TextMemo<CellWidths>(limit: 4000)

    private static func cellWidths(_ source: String, fonts: CellFonts, header isHeader: Bool, fontSize: CGFloat) -> CellWidths {
        func width(_ text: NSAttributedString) -> CGFloat { ceil(text.size().width) + 2 }
        let styled = styledCell(source, fonts: fonts)
        let cell = styled.string
        func rangeWidth(_ range: Range<String.Index>) -> CGFloat {
            width(styled.attributedSubstring(from: NSRange(range, in: cell)))
        }
        let cellWidth = width(styled)
        // A short header stays whole. Else use the widest word or single CJK character.
        let header = isHeader && cell.count <= 8
        let piece = min(header ? cellWidth : widestWord(in: cell, width: rangeWidth), 160)
        var kept = piece
        // What stays on one line where there is room: each of its lines that is figures or short.
        for line in cell.split(separator: "\n") {
            let fullLine = line.startIndex == cell.startIndex && line.endIndex == cell.endIndex
            let w = fullLine ? cellWidth : rangeWidth(line.startIndex..<line.endIndex)
            kept = max(kept, header || figures(String(line)) || w <= shortLine * fontSize + 2 ? min(w, 160) : piece)
        }
        return CellWidths(natural: cellWidth, piece: piece, whole: kept)
    }

    /// A line of figures: digits with the signs and units that go with them (`6,120 / 14,800`, `0.5–1.5`, `-3.2%`,
    /// `18℃`, `$1,200`), no words.
    static func figures(_ line: String) -> Bool {
        line.contains(where: \.isNumber) && line.allSatisfy { ch in
            ch.isNumber || ch.isWhitespace || (ch.isASCII && (ch.isPunctuation || ch.isSymbol)) || "–—×÷±℃℉°%¥€£‰".contains(ch)
        }
    }

    private static func widestWord(in text: String, width: (Range<String.Index>) -> CGFloat) -> CGFloat {
        var widest: CGFloat = 0
        var wordStart = text.startIndex
        for index in text.indices {
            let character = text[index]
            // A figure space breaks no line: a file's icon stays with its name (`PathMarkdown.mark`).
            if character.isASCII && !character.isWhitespace || character == "\u{2007}" { continue }
            if wordStart < index { widest = max(widest, width(wordStart..<index)) }
            let next = text.index(after: index)
            if !character.isWhitespace { widest = max(widest, width(index..<next)) }
            wordStart = next
        }
        return max(widest, width(wordStart..<text.endIndex))
    }
}

/// One table's preparation, retained across geometry and scroll updates. Check the parsed content before rendering
/// it back to Markdown; the shared width memo otherwise saves measurement but still serializes the table every time.
/// Keep only the current content and font's measurement. Font changes reuse the source, content changes replace it.
@MainActor
final class MarkdownTablePreparation {
    private var content: MarkdownContent?
    private var markdown = ""
    private var fontSize: CGFloat?
    private var measured: MarkdownTableText.Measure?
    private let render: (MarkdownContent) -> String
    private let measureText: (String, CGFloat) -> MarkdownTableText.Measure

    init(render: @escaping (MarkdownContent) -> String = { $0.renderMarkdown() },
         measure: @escaping (String, CGFloat) -> MarkdownTableText.Measure = { MarkdownTableText.measure($0, fontSize: $1) }) {
        self.render = render
        self.measureText = measure
    }

    func measure(_ content: MarkdownContent, fontSize: CGFloat) -> MarkdownTableText.Measure {
        _ = source(content)
        if self.fontSize == fontSize, let measured { return measured }
        let result = measureText(markdown, fontSize)
        self.fontSize = fontSize
        measured = result
        return result
    }

    private func source(_ content: MarkdownContent) -> String {
        if self.content != content {
            markdown = render(content)
            self.content = content
            measured = nil
        }
        return markdown
    }
}

extension EnvironmentValues {
    /// How wide each column of the table being drawn may be (`TablePlan`); nil outside a fitted table.
    @Entry var tableColumns: TablePlan? = nil
    /// How each column of the table being drawn aligns its words (`MarkdownTableText.alignments`).
    @Entry var tableColumnAlignments: [TextAlignment] = []
}

/// The reply theme's table, fitted to the width it gets (`TablePlan`). One that fits has each column at its share of the
/// width it was last drawn at, as tall as its rows; one that cannot fit scrolls sideways, its columns fixed, and its
/// right edge fades while there is more to see (accessibility id `table-more`).
struct FittedTable: View {
    let config: BlockConfiguration
    @ScaledMetric(relativeTo: .body) private var fontSize: CGFloat = Theme.Level.body.size * ReplyMetrics.table * Theme.Font.scale
    /// The width it was last drawn at, which its columns share (`TablePlan`); nil before it has been drawn. Wrong for one
    /// layout when the width moves: the columns are their shares of the old width until it is measured again.
    @State private var width: CGFloat?
    @State private var atEnd = false
    @State private var preparation = MarkdownTablePreparation()

    /// The width the last table was drawn at, for a new one's first layout: MarkdownUI makes a table anew whenever its
    /// words change (a streamed reply's, every few characters), and one would otherwise be drawn once with its figures
    /// whole, or as one that fits, before the width it is drawn at said otherwise. Set by tests to draw where they measure.
    static var recentWidth: CGFloat?

    /// Its rules and rows' backgrounds (also the picture of it in a message being selected, `ReplyTable`).
    static func drawn(_ label: some View) -> some View {
        label
            .markdownTableBorderStyle(.init(.insideHorizontalBorders, color: Theme.cardStroke, width: TablePlan.border))
            .markdownTableBackgroundStyle(.alternatingRows(Color.clear, Color.clear, header: Theme.Fill.well))
    }

    static func framed(_ content: some View) -> some View {
        let shape = RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
        return content.clipShape(shape)
            .overlay { shape.strokeBorder(Theme.cardStroke, lineWidth: TablePlan.border).allowsHitTesting(false) }
    }

    /// The target width for a non-scrolling table (`nil` when it scrolls or has no measured columns, so an empty plan
    /// never clamps the framed viewport to `chrome` = 1 pt).
    nonisolated static func fittedWidth(for plan: TablePlan, chrome: CGFloat) -> CGFloat? {
        guard !plan.scrolls, !plan.maximum.isEmpty else { return nil }
        return plan.maximum.reduce(0, +) + chrome
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("FittedTable")
        #endif
        let measure = preparation.measure(config.content, fontSize: fontSize)
        let chrome = TablePlan.chrome(columns: measure.natural.count)
        let plan = TablePlan.fit(measure, width: width ?? Self.recentWidth)
        let targetWidth = Self.fittedWidth(for: plan, chrome: chrome)
        let table = Self.drawn(config.label)
            .environment(\.tableColumns, plan.maximum.isEmpty ? nil : plan)
            .environment(\.tableColumnAlignments, measure.alignments)
            .liftTableSize() // its room in the text view over a lifted copy's words
        OfferedWidth {
            Self.framed(
                FittedTableWidth(targetWidth: targetWidth) {
                    viewport(table, scrolls: plan.scrolls)
                }
            )
        }
        // Measure the full offer even when a compact table uses less. A change in the offer can reclassify the table.
        .onGeometryChange(for: CGFloat.self) { $0.size.width } action: { drawn in
            guard drawn.isFinite, drawn > 0 else { return }
            Self.recentWidth = drawn
            width = drawn
        }
        .markdownMargin(top: Theme.Space.xs, bottom: Theme.Space.m)
    }

    @ViewBuilder private func viewport(_ table: some View, scrolls: Bool) -> some View {
        if scrolls {
            // Keep all rows visible when the enclosing layout offers less height than they need (#10012).
            ScrollView(.horizontal, showsIndicators: false) { table }
                .fixedSize(horizontal: false, vertical: true)
                // Use the visible rect so the fade also goes away beside the iPad sidebar (#5737).
                .onScrollGeometryChange(for: Bool.self) { geometry in
                    geometry.visibleRect.maxX >= geometry.contentSize.width - Theme.Space.xs
                } action: { _, end in
                    atEnd = end
                }
                .mask {
                    HStack(spacing: Theme.Space.flush) {
                        Color.black
                        if !atEnd {
                            LinearGradient(colors: [.black, .clear], startPoint: .leading, endPoint: .trailing)
                                .scaledFrame(width: Theme.Size.wellL)
                        }
                    }
                }
                .overlay(alignment: .trailing) {
                    if !atEnd {
                        Color.clear
                            .scaledFrame(width: Theme.Size.wellL)
                            .allowsHitTesting(false)
                            .accessibilityElement()
                            .accessibilityLabel("Table scrolls horizontally")
                            .accessibilityIdentifier("table-more")
                    }
                }
        } else {
            table
        }
    }
}

/// Sizes the framed table viewport explicitly: to `min(targetWidth, offered)` for a fitting table (never proposing a
/// zero minimum width that can collapse the table), or to `offered` when scrolling or when no columns were measured.
struct FittedTableWidth: Layout {
    var targetWidth: CGFloat?

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        guard let content = subviews.first else { return .zero }
        let offered = proposal.width.flatMap { $0.isFinite && $0 > 0 ? $0 : nil }
        let width: CGFloat? = switch (targetWidth, offered) {
        case let (target?, offer?): min(target, offer)
        case let (target?, nil): target
        case let (nil, offer?): offer
        case (nil, nil): nil
        }
        let size = content.sizeThatFits(ProposedViewSize(width: width, height: nil))
        return CGSize(width: width ?? size.width, height: size.height)
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        subviews.first?.place(at: bounds.origin, proposal: ProposedViewSize(width: bounds.width, height: bounds.height))
    }
}

/// Exactly as wide as it is offered and as tall as its content. A table drawn before
/// it is known not to fit is wider than that: reported as it is, it made the reply around it as wide, paragraphs and
/// all, and then it fitted the reply it had widened, so it never scrolled. Offered no width, it is its content's size.
private struct OfferedWidth: Layout {
    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        guard let content = subviews.first else { return .zero }
        let size = content.sizeThatFits(ProposedViewSize(width: proposal.width, height: nil))
        guard let width = proposal.width, width.isFinite else { return size }
        return CGSize(width: width, height: size.height)
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        subviews.first?.place(at: bounds.origin, proposal: ProposedViewSize(width: bounds.width, height: bounds.height))
    }
}

/// A cell of `FittedTable`: within its column's bounds (`TablePlan`), wrapping inside them, its words aligned as the
/// delimiter row says (`| --: |` trailing, `| :-: |` centered), digits tabular so the numbers in a column line up.
struct FittedTableCell: View {
    @Environment(\.tableColumns) private var columns
    @Environment(\.tableColumnAlignments) private var alignments
    @Environment(\.replyTranslationEntry) private var translation
    let config: TableCellConfiguration
    /// Original and Translation (`personaBilingual`): the cell's translation under its words.
    var translated = false

    var body: some View {
        let alignment = config.column < alignments.count ? alignments[config.column] : .leading
        let place: Alignment = switch alignment {
        case .leading: .leading
        case .center: .center
        case .trailing: .trailing
        }
        let words = config.label
            .inlineFormulaSizing(config.content)
            .markdownTextStyle {
                FontSize(.em(ReplyMetrics.table))
                FontDigitVariant(.monospaced)
                if config.row == 0 { FontWeight(.semibold) }
            }
            .relativeLineSpacing(.em(0.15))
            .lineLimit(nil)
            .multilineTextAlignment(alignment)
            // The cell's own words, not the translation under them.
            .pressableLinks(config.content).formulaBaselines(config.content)
        let horizontal: HorizontalAlignment = switch alignment {
        case .leading: .leading
        case .center: .center
        case .trailing: .trailing
        }
        let label = TranslatedCell(words: words, translation: translated ? translation : nil, content: config.content, alignment: horizontal)
            .fixedSize(horizontal: false, vertical: true)
        Group {
            if let columns, config.column < columns.minimum.count {
                let minWidth = columns.minimum[config.column]
                let maxWidth = config.column < columns.maximum.count ? columns.maximum[config.column] : minWidth
                if columns.scrolls || abs(maxWidth - minWidth) < 0.01 {
                    // Fixed column width (every scrolling column and every settled fitting column): always propose
                    // the exact column width even when a horizontal ScrollView or Grid probes ideal size (`width: nil`),
                    // so wrapped lines measure accurately and stay inside the column.
                    label.frame(width: minWidth, alignment: place)
                } else {
                    label.frame(minWidth: minWidth, maxWidth: maxWidth, alignment: place)
                }
            } else {
                MaxWidthLayout(max: 280) { label } // a table cell outside a fitted table
            }
        }
        .clipShape(CellHorizontalClip())
        .contentShape(.rect)
        .padding(.horizontal, TablePlan.cellInset)
        .padding(.vertical, Theme.Space.sm)
    }
}

/// Clips horizontal overflow at a cell's column width while leaving vertical drawing unclipped (preserving multi-line
/// wraps and `InlineFormulaBaselines` descenders shifted below the baseline).
private nonisolated struct CellHorizontalClip: Shape {
    func path(in rect: CGRect) -> Path {
        Path(CGRect(x: rect.minX, y: rect.minY - 1000, width: rect.width, height: rect.height + 2000))
    }
}

/// A table cell's words, and in Original and Translation its translation under them (`ReplyTranslationSlotView`), in
/// the cell's own size and alignment.
private struct TranslatedCell<Words: View>: View {
    let words: Words
    let translation: ReplyTranslationEntry?
    let content: MarkdownContent
    let alignment: HorizontalAlignment

    var body: some View {
        if let translation, let id = ReplyTranslationText.slotID(in: content.renderMarkdown()) {
            VStack(alignment: alignment, spacing: Theme.Space.xxs) {
                words
                ReplyTranslationSlotView(entry: translation, id: id, cell: true)
            }
        } else {
            words
        }
    }
}
