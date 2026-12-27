import Foundation

/// Formulas in Markdown (docs/apple/ios.md「Math and diagrams」), rewritten into what MarkdownUI can carry before it parses:
/// - display math — `$$…$$` and `\[…\]` on lines of their own, or a line that is one formula — becomes a ```math
///   fence (`RenderedBlock` draws it);
/// - inline math — `$…$` and `\(…\)` — becomes an inline image `![…](persona-math:…)` (`MathInlineImages`).
/// Code spans, fences and indented code are left alone. A `$` opens only before a non-space and closes only after one
/// and not before a digit (pandoc's rule), so "$5 and $10" stays text; `\$` is a dollar. A span with CJK words in it
/// is prose, not a formula. A table's cells are read one by one, so a formula stays in its cell.
public nonisolated enum MathMarkdown {
    public static let scheme = "persona-math"
    public static let fence = "math"

    public static func rewrite(_ md: String) -> String {
        guard md.contains("$") || md.contains("\\(") || md.contains("\\[") else { return md }
        var out: [String] = []
        var fence: MarkdownFence?
        var block: (end: String, lines: [String])?
        var table: Table?
        let lines = md.split(separator: "\n", omittingEmptySubsequences: false).map(String.init)
        for (n, line) in lines.enumerated() {
            let t = line.trimmingCharacters(in: .whitespaces)
            if var b = block {
                if t == b.end {
                    out += ["```" + Self.fence] + b.lines + ["```"]
                    block = nil
                } else {
                    b.lines.append(line)
                    block = b
                }
                continue
            }
            if let f = fence {
                if f.isClosed(by: t) { fence = nil }
                out.append(line)
                continue
            }
            if let f = MarkdownFence.opening(t) {
                fence = f
                table = nil
                out.append(line)
                continue
            }
            if isIndentedCode(line) {
                table = nil
                out.append(line)
                continue
            }
            table = table.flatMap { goesOn($0, line, t) ? $0 : nil } ?? (n + 1 < lines.count ? opens(t, lines[n + 1]) : nil)
            if t == "$$" || t == "\\[" {
                block = (t == "$$" ? "$$" : "\\]", [])
                table = nil
                continue
            }
            let displayed = display(t)
            if table != nil, t.contains("|"), displayed == nil || !t.hasPrefix("$$") && !t.hasPrefix("\\[") {
                out.append(row(line))
                continue
            }
            if let tex = displayed {
                out += ["```" + Self.fence, tex, "```"]
                table = nil
                continue
            }
            out.append(inline(line))
        }
        if let b = block { // never closed: as it was
            out += [b.end == "$$" ? "$$" : "\\["] + b.lines
        }
        return out.joined(separator: "\n")
    }

    /// A line that is one formula: `$$x$$`, `\[x\]`, or `$x$` alone.
    public static func display(_ t: String) -> String? {
        for (open, close) in [("$$", "$$"), ("\\[", "\\]")] where t.count > open.count + close.count && t.hasPrefix(open) && t.hasSuffix(close) {
            let tex = String(t.dropFirst(open.count).dropLast(close.count))
            if !tex.contains(close), !tex.trimmingCharacters(in: .whitespaces).isEmpty { return tex.trimmingCharacters(in: .whitespaces) }
        }
        let spans = inlineSpans(Array(t))
        if spans.count == 1, spans[0].range == 0..<t.count { return spans[0].tex }
        return nil
    }

    public struct Span: Equatable {
        public var range: Range<Int>
        public var tex: String
    }

    /// The inline formulas of a line, outside code spans.
    public static func inlineSpans(_ c: [Character]) -> [Span] {
        var spans: [Span] = []
        var i = 0
        var tick = 0 // inside a code span of this many backticks
        while i < c.count {
            if c[i] == "`" {
                var n = 0
                while i + n < c.count, c[i + n] == "`" { n += 1 }
                tick = tick == 0 ? n : (tick == n ? 0 : tick)
                i += n
                continue
            }
            if tick > 0 { i += 1; continue }
            if c[i] == "\\", i + 1 < c.count {
                if c[i + 1] == "(", let end = find(c, ["\\", ")"], from: i + 2) {
                    spans.append(Span(range: i..<(end + 2), tex: String(c[(i + 2)..<end])))
                    i = end + 2
                } else {
                    i += 2 // an escape (\$ is a dollar)
                }
                continue
            }
            if c[i] == "$", i + 1 < c.count, c[i + 1] != "$", !c[i + 1].isWhitespace {
                var j = i + 1
                var close: Int?
                while j < c.count {
                    if c[j] == "\\" { j += 2; continue }
                    if c[j] == "$" {
                        let afterDigit = j + 1 < c.count && c[j + 1].isNumber
                        if !c[j - 1].isWhitespace, !afterDigit, j + 1 >= c.count || c[j + 1] != "$" { close = j }
                        break
                    }
                    j += 1
                }
                if let close, plausible(c[(i + 1)..<close]) {
                    spans.append(Span(range: i..<(close + 1), tex: String(c[(i + 1)..<close])))
                    i = close + 1
                    continue
                }
            }
            i += 1
        }
        return spans
    }

    /// A formula has no Chinese or Japanese words in it (outside `\text{…}`): between 「$10 一个月：」 and the next `$`
    /// is prose with two dollars in it.
    private static func plausible(_ tex: ArraySlice<Character>) -> Bool {
        guard tex.count <= 400 else { return false }
        let wide = tex.contains { ch in ch.unicodeScalars.contains { (0x3000...0x9FFF).contains($0.value) || (0xFF00...0xFFEF).contains($0.value) } }
        return !wide || String(tex).contains("\\text")
    }

    private static func find(_ c: [Character], _ pair: [Character], from: Int) -> Int? {
        var j = from
        while j + 1 < c.count {
            if c[j] == pair[0], c[j + 1] == pair[1] { return j }
            j += 1
        }
        return nil
    }

    // MARK: - Tables

    /// A table: how many quote markers deep, and whether its header is on a list item's own line.
    private struct Table {
        var depth: Int
        var inItem: Bool
    }

    private static func isIndentedCode(_ line: String) -> Bool { line.hasPrefix("    ") || line.hasPrefix("\t") }

    /// The table whose header row is `t`: over a delimiter row of as many cells, in the same quote, after a list item's marker
    /// or not; nil when it is not one.
    private static func opens(_ t: String, _ next: String) -> Table? {
        guard next.contains("|"), t.contains("|") else { return nil }
        let (depth, head) = CJKEmphasis.unquoted(t), (under, divider) = CJKEmphasis.unquoted(next.trimmingCharacters(in: .whitespaces))
        let item = CJKEmphasis.listContent(head)
        // Under a list item's text the delimiter row is indented with it; under anything else that much is code, or none is a
        // new paragraph's line.
        guard depth == under, depth > 0 || (item == nil ? !isIndentedCode(next) : next.first?.isWhitespace == true),
              AnswerParts.isDelimiterRow(divider), AnswerParts.atxLevel(head) == nil,
              AnswerParts.cells(item ?? head) == AnswerParts.cells(divider) else { return nil }
        return Table(depth: depth, inItem: item != nil)
    }

    /// Whether `table` goes on with `line` (trimmed: `t`): until a blank line, one that starts another block, or one that is out
    /// of its list item.
    private static func goesOn(_ table: Table, _ line: String, _ t: String) -> Bool {
        let (quotes, rest) = CJKEmphasis.unquoted(t)
        return quotes == table.depth && !rest.isEmpty && (!table.inItem || table.depth > 0 || line.first?.isWhitespace == true) && AnswerParts.atxLevel(rest) == nil && !AnswerParts.isThematicBreak(rest)
            && CJKEmphasis.listContent(rest) == nil
    }

    /// A table's row, each cell rewritten on its own. A cell ends at every `|` without a backslash right before it, in code
    /// too, as the app's parser (cmark-gfm) reads it: of `\\|` it takes the second backslash with the `|`.
    private static func row(_ line: String) -> String {
        var out = "", cell = "", escaped = false
        for ch in line {
            if ch == "|", !escaped {
                out += inline(cell) + "|"
                cell = ""
            } else {
                cell.append(ch)
            }
            escaped = ch == "\\"
        }
        return out + inline(cell)
    }

    private static func inline(_ line: String) -> String {
        guard !inlineSpans(Array(line)).isEmpty else { return line }
        let c = Array(lift(line))
        let spans = inlineSpans(c)
        var out = ""
        var at = 0
        for s in spans {
            out += String(c[at..<s.range.lowerBound])
            out += "![\(label(s.tex))](\(url(s.tex)))"
            at = s.range.upperBound
        }
        return out + String(c[at...])
    }

    // MARK: - Formulas out of bold, italics, strikethrough and links

    /// A line with every formula taken out of the bold, italics, strikethrough or link text around it (#36113). MarkdownUI
    /// draws an inline image only at a paragraph's top level and drops one inside those spans (their text goes through an
    /// `AttributedString`, which has no images), so the formula vanished. The text around it stays in its span, closed
    /// before the formula and opened again after it, with the spaces next to the formula outside (a delimiter after a
    /// space does not close): `**a $x$ b**` → `**a** $x$ **b**`, `[a $x$](u)` → `[a](u) $x$`; a span that held only the
    /// formula is gone. Innermost span first, until no formula is in one. Spans are read on one line as CommonMark reads
    /// them (`spans`); one that goes on to the next line is left as it was.
    static func lift(_ line: String) -> String {
        var line = line
        for _ in 0..<32 {
            guard let next = liftOnce(line) else { break }
            line = next
        }
        return line
    }

    /// A span of a line: all of it, its text, and what opens and closes it (`**` and `**`, `[` and `](u)`).
    struct TextSpan: Equatable {
        var outer: Range<Int>
        var inner: Range<Int>
        var open: String
        var close: String
    }

    /// The line with the innermost span that holds a formula split around its formulas; nil when no span holds one.
    private static func liftOnce(_ line: String) -> String? {
        let c = Array(line)
        let formulas = inlineSpans(c)
        guard !formulas.isEmpty else { return nil }
        func holds(_ s: TextSpan) -> Bool { formulas.contains { s.inner.contains($0.range.lowerBound) && $0.range.upperBound <= s.inner.upperBound } }
        guard let s = spans(c, formulas: formulas).filter(holds).min(by: { $0.inner.count < $1.inner.count }) else { return nil }
        var out = String(c[..<s.outer.lowerBound])
        /// A piece of the span's text between formulas, in the span again; only its spaces when that is all it is.
        func wrap(_ r: Range<Int>) {
            let piece = c[r]
            let lead = piece.prefix(while: \.isWhitespace).count
            let trail = piece.dropFirst(lead).reversed().prefix(while: \.isWhitespace).count
            let core = piece.dropFirst(lead).dropLast(trail)
            out += core.isEmpty ? String(piece)
                : String(piece.prefix(lead)) + s.open + String(core) + s.close + String(piece.suffix(trail))
        }
        var at = s.inner.lowerBound
        for f in formulas where s.inner.contains(f.range.lowerBound) {
            wrap(at..<f.range.lowerBound)
            out += String(c[f.range])
            at = f.range.upperBound
        }
        wrap(at..<s.inner.upperBound)
        return out + String(c[s.outer.upperBound...])
    }

    /// The bold, italics, strikethrough and link spans of a line. Formulas, code spans, escaped characters, autolinks and
    /// images are not looked into. A link is `[text](destination)` with its brackets and parentheses balanced; runs of
    /// `*`, `_` and `~~` open where they are left-flanking and close where they are right-flanking (`_` not inside a
    /// word), paired as CommonMark pairs them, so `**a *b*** c` is read as written (a lift writes such runs).
    static func spans(_ c: [Character], formulas: [Span]) -> [TextSpan] {
        var skip = [Bool](repeating: false, count: c.count)
        func mark(_ r: Range<Int>) { for k in r where k < c.count { skip[k] = true } }
        for f in formulas { mark(f.range) }
        var found: [TextSpan] = []
        // Code spans, escapes and autolinks first: nothing in them is a delimiter or a bracket.
        var i = 0
        while i < c.count {
            if skip[i] { i += 1; continue }
            switch c[i] {
            case "\\":
                mark(i..<(i + 2))
                i += 2
            case "`":
                var n = 0
                while i + n < c.count, c[i + n] == "`" { n += 1 }
                var j = i + n
                var close: Int?
                while j < c.count {
                    if c[j] == "`" {
                        var m = 0
                        while j + m < c.count, c[j + m] == "`" { m += 1 }
                        if m == n { close = j; break }
                        j += m
                    } else {
                        j += 1
                    }
                }
                if let close { mark(i..<(close + n)); i = close + n } else { i += n }
            case "<":
                if let j = c[(i + 1)...].firstIndex(of: ">"), j > i + 1, !c[(i + 1)..<j].contains(where: \.isWhitespace) {
                    mark(i..<(j + 1))
                    i = j + 1
                } else {
                    i += 1
                }
            default:
                i += 1
            }
        }
        // Links (and images, which are passed over): `[`, its `]` with brackets balanced, then `(`…`)` balanced.
        i = 0
        while i < c.count {
            guard !skip[i], c[i] == "[", let shut = balanced(c, from: i, open: "[", close: "]", skip: skip),
                  shut + 1 < c.count, c[shut + 1] == "(", !skip[shut + 1],
                  let end = balanced(c, from: shut + 1, open: "(", close: ")", skip: skip) else { i += 1; continue }
            let image = i > 0 && c[i - 1] == "!" && !skip[i - 1]
            if !image, shut > i + 1 {
                found.append(TextSpan(outer: i..<(end + 1), inner: (i + 1)..<shut, open: "[", close: String(c[shut...end])))
            }
            mark(image ? (i - 1)..<(end + 1) : shut..<(end + 1)) // the destination; an image whole
            i = image ? end + 1 : i + 1
        }
        // Emphasis and strikethrough runs, paired as CommonMark pairs them ("process emphasis"): a closer takes the nearest
        // opener of its character, two delimiters from each when both have two, one otherwise, from their inner sides;
        // the rule of 3 holds; `~~` pairs only with `~~`.
        func space(_ k: Int) -> Bool { k < 0 || k >= c.count || c[k].isWhitespace }
        func punctuation(_ k: Int) -> Bool { k >= 0 && k < c.count && (c[k].isPunctuation || c[k].isSymbol) }
        struct Run {
            let ch: Character
            let length: Int
            let opens: Bool
            let closes: Bool
            var start: Int // what is left of it: start..<end
            var end: Int
            var left: Int { end - start }
        }
        var runs: [Run] = []
        i = 0
        while i < c.count {
            guard !skip[i], c[i] == "*" || c[i] == "_" || c[i] == "~" else { i += 1; continue }
            let ch = c[i]
            var n = 0
            while i + n < c.count, c[i + n] == ch, !skip[i + n] { n += 1 }
            let end = i + n
            defer { i = end }
            if ch == "~", n != 2 { continue }
            let left = !space(end) && (!punctuation(end) || space(i - 1) || punctuation(i - 1))
            let right = !space(i - 1) && (!punctuation(i - 1) || space(end) || punctuation(end))
            runs.append(Run(ch: ch, length: n, opens: ch == "_" ? left && (!right || punctuation(i - 1)) : left,
                            closes: ch == "_" ? right && (!left || punctuation(end)) : right, start: i, end: end))
        }
        var k = 0
        while k < runs.count {
            guard runs[k].closes, runs[k].left > 0,
                  let o = runs[..<k].lastIndex(where: { o in
                      guard o.opens, o.left > 0, o.ch == runs[k].ch else { return false }
                      if o.ch == "~" { return o.length == runs[k].length }
                      let sum = o.length + runs[k].length
                      return !((o.closes || runs[k].opens) && sum % 3 == 0 && !(o.length % 3 == 0 && runs[k].length % 3 == 0))
                  })
            else { k += 1; continue }
            let use = runs[k].ch == "~" ? runs[k].length : (runs[o].left >= 2 && runs[k].left >= 2 ? 2 : 1)
            let inner = runs[o].end..<runs[k].start
            let delimiter = String(repeating: runs[k].ch, count: use)
            if !inner.isEmpty {
                found.append(TextSpan(outer: (runs[o].end - use)..<(runs[k].start + use), inner: inner, open: delimiter, close: delimiter))
            }
            runs[o].end -= use
            runs[k].start += use
            for between in (o + 1)..<k { runs[between].end = runs[between].start } // no longer delimiters
            if runs[k].left == 0 { k += 1 }
        }
        return found
    }

    /// Where the bracket opened at `from` closes, brackets in between balanced; nil when it does not on this line.
    private static func balanced(_ c: [Character], from: Int, open: Character, close: Character, skip: [Bool]) -> Int? {
        var depth = 0
        var j = from
        while j < c.count {
            if !skip[j] {
                if c[j] == open { depth += 1 } else if c[j] == close {
                    depth -= 1
                    if depth == 0 { return j }
                }
            }
            j += 1
        }
        return nil
    }

    /// The image's alt text (what VoiceOver reads): the TeX, without what would end the brackets.
    private static func label(_ tex: String) -> String {
        tex.replacingOccurrences(of: "[", with: "(").replacingOccurrences(of: "]", with: ")").replacingOccurrences(of: "\n", with: " ")
    }

    public static func url(_ tex: String) -> String {
        scheme + ":" + (tex.addingPercentEncoding(withAllowedCharacters: .alphanumerics) ?? "")
    }

    /// The TeX of a `persona-math:` URL.
    public static func tex(_ url: URL) -> String? {
        guard url.scheme == scheme else { return nil }
        let raw = url.absoluteString.dropFirst(scheme.count + 1)
        return String(raw).removingPercentEncoding
    }
}
