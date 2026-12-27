import SwiftUI
import Testing
import UIKit
@testable import Persona

/// A lifted message's words selected in place (#603, `ReplyText`): a reply reads as the chat shows it, without the
/// Markdown marks, and is laid out with the chat's spacing, so a part copied from it is clean; your own message,
/// formulas and code stay exactly as written.
@MainActor
struct ReplyTextTests {
    private let look = ReplyText.Look(.reply(quiet: false), traits: UITraitCollection(preferredContentSizeCategory: .large))

    private func reply(_ markdown: String) -> NSAttributedString { ReplyText.attributed(markdown, look: look, width: 360) }
    private func shown(_ markdown: String) -> String { reply(markdown).string }

    private func style(_ s: NSAttributedString, at word: String) -> NSParagraphStyle? {
        s.attribute(.paragraphStyle, at: (s.string as NSString).range(of: word).location, effectiveRange: nil) as? NSParagraphStyle
    }

    /// The `.kern` value at the first character of `word` (selection geometry mirrors the visible `.tracking`).
    private func kern(_ s: NSAttributedString, at word: String) -> CGFloat {
        let range = (s.string as NSString).range(of: word)
        guard range.location != NSNotFound else { return .nan }
        return (s.attribute(.kern, at: range.location, effectiveRange: nil) as? NSNumber)?.doubleValue ?? 0
    }

    private func points(_ level: Theme.Level, _ look: ReplyText.Look) -> CGFloat {
        level.trackingPoints(textScale: look.textScale)
    }

    @Test func inlineMarksGoTheirLookStays() {
        let s = reply("今天有 **3 件事**，跑 `swift test`，看 [PR](https://example.com/pr/42)。")
        #expect(s.string == "今天有 3 件事，跑 swift test，看 PR。")
        // Semibold, as the chat's strong text.
        let bold = s.attribute(.font, at: 4, effectiveRange: nil) as? UIFont
        let traits = bold?.fontDescriptor.object(forKey: .traits) as? [UIFontDescriptor.TraitKey: Any]
        #expect((traits?[.weight] as? CGFloat ?? 0) >= UIFont.Weight.semibold.rawValue)
        // Inline code on no background, in its own ink (#9477).
        let code = (s.string as NSString).range(of: "swift test")
        #expect(s.attribute(.backgroundColor, at: code.location, effectiveRange: nil) == nil)
        #expect(s.attribute(.foregroundColor, at: code.location, effectiveRange: nil) as? UIColor == look.codeInk)
        // A link keeps its color and is not followed: a tap on the words is about the selection.
        let link = (s.string as NSString).range(of: "PR")
        #expect(s.attribute(.link, at: link.location, effectiveRange: nil) == nil)
        #expect(s.attribute(.foregroundColor, at: link.location, effectiveRange: nil) as? UIColor == look.link)
    }

    /// Inline code that meets a CJK letter has the chat's thin space on that side (`InlineCodeGap`, #9477), which
    /// copies as nothing; in a written link the code is the link's color, in an agent's quiet words theirs.
    @Test func inlineCodeRoomAndInk() {
        let s = reply("用`pnpm`装依赖，提交是 `3854bdc`。")
        #expect(s.string == "用\u{2009}pnpm\u{2009}装依赖，提交是 3854bdc。")
        #expect(ReplyText.copyText(s) == "用pnpm装依赖，提交是 3854bdc。")
        let linked = reply("见 [`docs/API.md`](https://example.com/docs)")
        let at = (linked.string as NSString).range(of: "docs/API.md").location
        #expect(linked.attribute(.foregroundColor, at: at, effectiveRange: nil) as? UIColor == look.link)
        let quiet = ReplyText.Look(.reply(quiet: true), traits: UITraitCollection(preferredContentSizeCategory: .large))
        let q = ReplyText.attributed("跑 `make`", look: quiet, width: 360)
        #expect(q.attribute(.foregroundColor, at: (q.string as NSString).range(of: "make").location, effectiveRange: nil) as? UIColor == quiet.color)
    }

    /// Outside a fence `a*b*c` would be emphasis (`abc`); inside it is code, kept as written, monospaced, on the code
    /// background (`ReplyBlock`).
    @Test func fencedCodeLosesItsFenceKeepsItsLines() {
        #expect(shown("a*b*c") == "abc")
        let s = reply("新的写法：\n\n```swift\nlet x = a*b*c\n  __init__()\n```\n\n完了")
        #expect(s.string == "新的写法：\n\nlet x = a*b*c\n  __init__()\n\n完了")
        let at = (s.string as NSString).range(of: "a*b*c").location
        let font = s.attribute(.font, at: at, effectiveRange: nil) as? UIFont
        #expect(font?.fontDescriptor.symbolicTraits.contains(.traitMonoSpace) == true)
        let block = s.attribute(.replyBlock, at: at, effectiveRange: nil) as? ReplyBlock
        #expect(block?.kind == .code)
        // Both lines are one block: one background behind them.
        let next = (s.string as NSString).range(of: "__init__").location
        #expect(s.attribute(.replyBlock, at: next, effectiveRange: nil) as? ReplyBlock === block)
    }

    /// A shorter or other fence inside a fence is a line of it: ````md holding ```swift … ``` closes on ```` only.
    @Test func aFenceClosesOnlyOnItsOwnKind() {
        #expect(shown("看：\n````md\n```swift\nlet a = 1\n```\n还在里面\n````\n外面") == "看：\n```swift\nlet a = 1\n```\n还在里面\n外面")
        #expect(shown("~~~\n```\n~~~~\n后面") == "```\n后面")
        // An info string after a closing-looking fence: still inside.
        #expect(shown("```\na\n```js\nb\n```") == "a\n```js\nb")
    }

    @Test func formulasStayAsWritten() {
        #expect(shown("面积 $x*y*z$，还有 \\(a*b*c\\) 和 *重点*") == "面积 $x*y*z$，还有 \\(a*b*c\\) 和 重点")
        #expect(shown("$$\nE = m*c*c\n$$\n**完**") == "$$\nE = m*c*c\n$$\n完")
        #expect(shown("一行的 $$a*b*c$$ 公式") == "一行的 $$a*b*c$$ 公式")
        #expect(shown("跑 `echo $HOME*` 看看") == "跑 echo $HOME* 看看") // `$` in a code span is code
    }

    @Test func indentedCodeIsCode() {
        let s = reply("例子：\n\n    let x = a*b*c\n    __init__()\n\n完")
        #expect(s.string == "例子：\n\nlet x = a*b*c\n__init__()\n\n完")
        #expect((s.attribute(.replyBlock, at: (s.string as NSString).range(of: "let x").location, effectiveRange: nil) as? ReplyBlock)?.kind == .code)
        // In a list, four spaces in is the item's next level, not code.
        #expect(shown("- 一\n\n    - 二") == "•\t一\n\n◦\t二")
    }

    @Test func headingsListsQuotesAndRules() {
        #expect(shown("## 结论\n- 一\n  * 二\n1. **四**") == "结论\n•\t一\n◦\t二\n1.\t四")
        // A rule keeps its marks, drawn as a line (`ReplyBlock`), not as text.
        let rule = reply("上面\n\n---\n\n下面")
        #expect(rule.string == "上面\n\n---\n\n下面")
        let at = (rule.string as NSString).range(of: "---").location
        #expect((rule.attribute(.replyBlock, at: at, effectiveRange: nil) as? ReplyBlock)?.kind == .rule)
        #expect(rule.attribute(.foregroundColor, at: at, effectiveRange: nil) as? UIColor == .clear)
        let quote = reply("> 旧缓存要等一天\n> 才过期")
        #expect(quote.string == "旧缓存要等一天\n才过期")
        #expect((quote.attribute(.replyBlock, at: 0, effectiveRange: nil) as? ReplyBlock)?.kind == .quote)
        // The first heading level is larger.
        let h1 = reply("# 大\n## 小")
        let big = (h1.attribute(.font, at: 0, effectiveRange: nil) as? UIFont)?.pointSize ?? 0
        #expect(big > look.size * 1.2)
    }

    /// H4–H6 as the chat draws them (`MarkdownUI.Theme.minorHeading`, #3863): a step smaller than the text, semibold, in
    /// the quieter ink, with more space above than below; the third level stays at the text's size in its color.
    @Test func lowerHeadingsAreSmallerAndQuieter() {
        let s = reply("正文\n\n#### 补充说明\n\n更多\n\n###### 末级\n\n### 三级")
        for heading in ["补充说明", "末级"] {
            let at = (s.string as NSString).range(of: heading).location
            let font = s.attribute(.font, at: at, effectiveRange: nil) as? UIFont
            #expect(abs((font?.pointSize ?? 0) - look.size * ReplyMetrics.heading4.size) < 0.01, "\(heading)")
            let traits = font?.fontDescriptor.object(forKey: .traits) as? [UIFontDescriptor.TraitKey: Any]
            #expect((traits?[.weight] as? CGFloat ?? 0) >= UIFont.Weight.semibold.rawValue, "\(heading)")
            #expect(s.attribute(.foregroundColor, at: at, effectiveRange: nil) as? UIColor === look.secondaryInk, "\(heading)")
        }
        #expect(ReplyMetrics.heading4.size < 1 && ReplyMetrics.heading4.top > ReplyMetrics.heading4.bottom)
        let lines = look.size * ReplyMetrics.lineSpacing
        #expect(style(s, at: "正文")?.paragraphSpacing == ReplyMetrics.heading4.top - lines)
        #expect(style(s, at: "补充说明")?.paragraphSpacing == ReplyMetrics.heading4.bottom)
        let three = (s.string as NSString).range(of: "三级").location
        #expect((s.attribute(.font, at: three, effectiveRange: nil) as? UIFont)?.pointSize == look.size)
        #expect(s.attribute(.foregroundColor, at: three, effectiveRange: nil) as? UIColor === look.color)
    }

    /// A bold label the Chinese way (a full-width colon, no space after it) is bold here as in the chat (`CJKEmphasis`):
    /// no asterisks left.
    @Test func cjkBoldLabelsAreBold() {
        let s = reply("**注意：**后文，这是**「强调」**的文字")
        #expect(s.string == "注意：后文，这是「强调」的文字")
        let bold = s.attribute(.font, at: 0, effectiveRange: nil) as? UIFont
        let traits = bold?.fontDescriptor.object(forKey: .traits) as? [UIFontDescriptor.TraitKey: Any]
        #expect((traits?[.weight] as? CGFloat ?? 0) >= UIFont.Weight.semibold.rawValue)
    }

    /// Spacing as in the chat: the lines of a paragraph are only line-spaced; between blocks the larger margin; a list's
    /// items 0.2 em apart.
    @Test func spacingFollowsTheChat() {
        let s = reply("一行\n两行\n\n下一段\n- 甲\n- 乙")
        let lines = look.size * ReplyMetrics.lineSpacing
        #expect(style(s, at: "一行")?.paragraphSpacing == 0)
        #expect(style(s, at: "两行")?.paragraphSpacing == ReplyMetrics.paragraphBottom - lines)
        #expect(style(s, at: "甲")?.paragraphSpacing == look.size * ReplyMetrics.itemTop)
        #expect(style(s, at: "两行")?.lineSpacing == lines)
        // The blank line takes no room but stays a line break, so copied paragraphs stay apart.
        let blank = (s.string as NSString).range(of: "两行").location + 3
        #expect((s.attribute(.paragraphStyle, at: blank, effectiveRange: nil) as? NSParagraphStyle)?.maximumLineHeight ?? 1 < 0.1)
    }

    /// A table is drawn as the chat draws it, and copies as its Markdown.
    @Test func aTableCopiesAsItsMarkdown() {
        let table = "| 页面 | 风险 |\n| --- | --- |\n| 首页 | 低 |"
        let s = reply("看表：\n\n" + table + "\n\n完")
        let at = (s.string as NSString).range(of: "\u{FFFC}").location
        #expect(at != NSNotFound)
        #expect(s.attribute(.attachment, at: at, effectiveRange: nil) is NSTextAttachment)
        #expect(ReplyText.copyText(s) == "看表：\n\n" + table + "\n\n完")
    }

    /// A table is the chat's table as a picture: its words are drawn, not an empty box, and it fits the width.
    @Test func aTableIsDrawn() throws {
        let image = try #require(ReplyTable.picture("| 页面 | 风险 |\n| --- | --- |\n| 首页 | 低 |", width: 360, traits: look.traits))
        #expect(image.size.width > 60 && image.size.width < 200 && image.size.height > 40, "\(image.size)") // its own width
        if let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"], let png = image.pngData() {
            try? png.write(to: URL(fileURLWithPath: dir).appending(path: "reply-table.png"))
        }
        #expect(try ink(image) > 200)
        // And in the words: the attachment carries it.
        let s = reply("看表：\n\n| 页面 | 风险 |\n| --- | --- |\n| 首页 | 低 |")
        let at = (s.string as NSString).range(of: "\u{FFFC}").location
        let attached = try #require((s.attribute(.attachment, at: at, effectiveRange: nil) as? NSTextAttachment)?.image)
        #expect(try ink(attached) > 200)
    }

    /// Given the sizes the lifted copy draws its tables at (by part), a table is not drawn again: it takes that much
    /// room (#5291), no wider than the words (a wider one scrolls sideways there, as tall as it is). One whose part is
    /// not laid out takes about the room of its rows, not drawn either.
    @Test func aTableTakesTheRoomTheCopyDrawsItIn() throws {
        let md = "看表：\n\n| 页面 | 风险 |\n| --- | --- |\n| 首页 | 低 |\n\n完"
        func attachment(_ tables: [Int: [CGSize]]) throws -> NSTextAttachment {
            let s = ReplyText.attributed(md, look: look, width: 360, tables: tables)
            #expect(ReplyText.copyText(s) == md)
            let at = (s.string as NSString).range(of: "\u{FFFC}").location
            return try #require(s.attribute(.attachment, at: at, effectiveRange: nil) as? NSTextAttachment)
        }
        let room = try attachment([0: [CGSize(width: 150, height: 90)]])
        #expect(room.bounds.size == CGSize(width: 150, height: 90))
        #expect(room.image === ReplyText.blank)
        #expect(try attachment([0: [CGSize(width: 720, height: 90)]]).bounds.size == CGSize(width: 360, height: 90))
        let guessed = try attachment([:])
        #expect(guessed.image === ReplyText.blank)
        #expect(guessed.bounds.size == ReplyText.tableRoom(rows: 2, look: look, width: 360))
    }

    /// An answer drawn in parts (#5291): each line of its words says its part, found by the lines the parts start on,
    /// and its tables' sizes are found by part.
    @Test func eachLineOfAnAnswerInPartsSaysItsPart() throws {
        // Lines: 0 「第一段」, 2-4 a table, 6 「第二段」, 8 the heading, 10 「第三段」; the parts start on 0, 6 and 8.
        let md = "第一段。\n\n| 页面 | 风险 |\n| --- | --- |\n| 首页 | 低 |\n\n第二段。\n\n## 标题\n\n第三段。"
        let s = ReplyText.attributed(md, look: look, width: 360, tables: [0: [CGSize(width: 200, height: 70)]], parts: [0, 6, 8])
        func part(of words: String) -> Int? {
            s.attribute(.replyPart, at: (s.string as NSString).range(of: words).location, effectiveRange: nil) as? Int
        }
        #expect(part(of: "第一段") == 0)
        #expect(part(of: "\u{FFFC}") == 0)
        #expect(part(of: "第二段") == 1)
        #expect(part(of: "标题") == 2 && part(of: "第三段") == 2)
        let at = (s.string as NSString).range(of: "\u{FFFC}").location
        #expect((s.attribute(.attachment, at: at, effectiveRange: nil) as? NSTextAttachment)?.bounds.size == CGSize(width: 200, height: 70))
        var untagged = 0
        s.enumerateAttribute(.replyPart, in: NSRange(location: 0, length: s.length)) { value, range, _ in
            if value == nil { untagged += range.length }
        }
        #expect(untagged == 0, "every character says its part")
    }

    /// However short its frame, the text view lays out all of its words: one that does not scroll fits its container to
    /// its own height as its frame is set, and the words' last line (the line spacing under it past their frame) went.
    @Test func theTextViewLaysOutAllOfItsWordsInAShortFrame() {
        let v = LiftUITextView()
        let place = LiftPlace()
        place.offer = ProposedViewSize(width: 320, height: nil)
        v.place = place
        v.show("第一段。\n\n第二段。\n\n最后一段。", .reply(quiet: false))
        v.frame = CGRect(x: 0, y: 0, width: 320, height: 30)
        v.layoutIfNeeded()
        let laid = v.layoutManager.glyphRange(for: v.textContainer)
        #expect(laid.length > 0 && NSMaxRange(laid) == v.layoutManager.numberOfGlyphs)
    }

    /// Selected to their ends, lines are highlighted across the whole width, a table's and the last line's too (the
    /// system's stopped at the table and at the last word); the end handle stays after the last word; a word inside a
    /// line is highlighted just where it is.
    @Test func theHighlightIsEvenAcrossLines() throws {
        let v = LiftUITextView()
        v.frame = CGRect(x: 0, y: 0, width: 320, height: 1000)
        v.show("看表：\n\n| 页面 | 风险 |\n| --- | --- |\n| 首页 | 低 |\n\n做完再说。", .reply(quiet: false))
        v.layoutIfNeeded()
        let all = try #require(v.textRange(from: v.beginningOfDocument, to: v.endOfDocument))
        let rects = v.selectionRects(for: all)
        for y in Set(rects.map(\.rect.minY)) {
            let reach = rects.filter { $0.rect.minY == y }.map(\.rect.maxX).max() ?? 0
            #expect(abs(reach - 320) < 0.5, "the line at \(y) stops at \(reach)")
        }
        let starts = rects.filter(\.containsStart).count, ends = rects.filter(\.containsEnd)
        #expect(starts == 1)
        let end = try #require(ends.first)
        #expect(end.rect.maxX > 20 && end.rect.maxX < 160, "the end handle after 做完再说。: \(end.rect)")
        let r = (v.text as NSString).range(of: "看表")
        let from = try #require(v.position(from: v.beginningOfDocument, offset: r.location))
        let to = try #require(v.position(from: from, offset: r.length))
        let word = try #require(v.textRange(from: from, to: to))
        let one = v.selectionRects(for: word)
        #expect(one.count == 1 && (one.first?.rect.minX ?? 1) < 0.5 && (one.first?.rect.maxX ?? 320) < 160, "\(one.map(\.rect))")
    }

    /// A point on a line moved onto the chat's (`snap`) finds that line's words (#6099). Moved up under a table, a line
    /// starts inside the table picture's line, where the system's own lookup found the table: a handle dragged onto the
    /// line under a table ended before the table. Moved down, it passes the blank line after it, which stays.
    @Test(arguments: [-40, 40] as [CGFloat]) func aPointOnALineMovedOntoTheChatsFindsItsWords(by shift: CGFloat) throws {
        let v = LiftUITextView()
        v.frame = CGRect(x: 0, y: 0, width: 370, height: 1000)
        v.show("开头一段。\n\n| 页面 | 风险 |\n| --- | --- |\n| 首页 | 低 |\n| 价格页 | 中 |\n\n步骤：\n\n结尾一段。", .reply(quiet: false))
        v.layoutIfNeeded()
        let text = v.text as NSString
        func rect(_ words: String) throws -> CGRect {
            let r = text.range(of: words)
            let from = try #require(v.position(from: v.beginningOfDocument, offset: r.location))
            let to = try #require(v.position(from: from, offset: r.length))
            let range = try #require(v.textRange(from: from, to: to))
            return try #require(v.selectionRects(for: range).first).rect
        }
        let first = try rect("开头一段"), steps = try rect("步骤："), last = try rect("结尾一段")
        // The chat's rows: its first line where TextKit put it, the two under the table `shift` lower.
        v.snap(to: chat([first.midY, steps.midY + shift, last.midY + shift]))
        v.layoutIfNeeded()
        let moved = [("步骤：", try rect("步骤：")), ("结尾一段", try rect("结尾一段"))]
        #expect(abs(moved[0].1.minY - steps.minY - shift) < 10, "步骤： did not move \(shift): \(steps) → \(moved[0].1)")
        for (words, box) in moved {
            let r = text.range(of: words)
            let at = try #require(v.closestPosition(to: CGPoint(x: box.minX + 4, y: box.midY)))
            let i = v.offset(from: v.beginningOfDocument, to: at)
            #expect(i >= r.location && i <= NSMaxRange(r), "a point on \(words) found \(i), not \(r.location)…\(NSMaxRange(r))")
        }
        // Past a line's end: that line's end, not the next line's start.
        let end = try #require(v.closestPosition(to: CGPoint(x: 360, y: first.midY)))
        #expect(v.offset(from: v.beginningOfDocument, to: end) == NSMaxRange(text.range(of: "开头一段。")))
    }

    /// A folded quote's lines past its fold lie at its card's bottom, hidden: a point there finds the last line that
    /// shows, not a hidden one (#6099).
    @Test func aPointAtAFoldedQuotesBottomFindsItsLastLineThatShows() throws {
        let v = LiftUITextView()
        v.frame = CGRect(x: 0, y: 0, width: 370, height: 1000)
        v.show("> 第一行\n> 第二行\n> 第三行\n> 第四行\n\n后面一段。", .reply(quiet: false))
        v.layoutIfNeeded()
        let text = v.text as NSString
        func rect(_ words: String) throws -> CGRect {
            let r = text.range(of: words)
            let from = try #require(v.position(from: v.beginningOfDocument, offset: r.location))
            let to = try #require(v.position(from: from, offset: r.length))
            let range = try #require(v.textRange(from: from, to: to))
            return try #require(v.selectionRects(for: range).first).rect
        }
        let one = try rect("第一行"), two = try rect("第二行")
        // The chat folds the quote after two lines; the paragraph after it starts under the card.
        let card = one.minY...(two.maxY + 6)
        v.snap(to: chat([one.midY, two.midY, card.upperBound + 20], folds: [card]))
        v.layoutIfNeeded()
        let at = try #require(v.closestPosition(to: CGPoint(x: two.minX + 4, y: card.upperBound - 2)))
        let i = v.offset(from: v.beginningOfDocument, to: at), r = text.range(of: "第二行")
        #expect(i >= r.location && i <= NSMaxRange(r), "a point at the card's bottom found \(i), not \(r.location)…\(NSMaxRange(r))")
    }

    /// The chat's lines for all of the words (`LiftSegment`): its rows and folded quotes, no line breaks to follow.
    private func chat(_ rows: [CGFloat], folds: [ClosedRange<CGFloat>] = []) -> [LiftSegment] {
        [LiftSegment(part: nil, box: nil, rows: rows, folds: folds, texts: [], tables: [])]
    }

    /// Pixels with (nearly) full alpha: the words, not the faint rules and rows.
    private func ink(_ image: UIImage) throws -> Int {
        let cg = try #require(image.cgImage)
        let w = cg.width, h = cg.height
        var px = [UInt8](repeating: 0, count: w * h * 4)
        let ctx = try #require(CGContext(data: &px, width: w, height: h, bitsPerComponent: 8, bytesPerRow: w * 4,
                                         space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue))
        ctx.draw(cg, in: CGRect(x: 0, y: 0, width: w, height: h))
        return stride(from: 3, to: px.count, by: 4).filter { px[$0] > 200 }.count
    }

    @Test func plainTextIsUnchanged() {
        let text = "PR #42 看完了：逻辑没问题。\n#不是标题\n2 * 3 = 6"
        #expect(shown(text) == text)
    }

    /// Your own message is shown as its bubble shows it: no Markdown at all.
    @Test func yourOwnMessageIsPlain() {
        let text = "Python 里 __init__.py 的 2*3*4 是不是写错了？\n# 不是标题\n- 也不是列表\n```\n照原样\n```"
        let mine = ReplyText.Look(.plain(.primary), traits: UITraitCollection(preferredContentSizeCategory: .large))
        #expect(ReplyText.plain(text, look: mine).string == text)
        #expect(shown(text) != text) // as a reply it would lose marks
    }

    /// Sizes in em are whole points, as MarkdownUI draws them (`round(size × scale)`, #3188): inline code at 17 is 15
    /// (0.88 em, Issue #41211), the first heading 22, an agent's quiet words 15.
    @Test func emSizesAreWholePointsAsTheChatDraws() {
        #expect(ReplyMetrics.points(ReplyMetrics.inlineCode, of: 17) == 15)
        #expect(ReplyMetrics.points(ReplyMetrics.heading1.size, of: 17) == 22)
        let s = reply("以 `cb3b` 开头\n\n# 标题")
        let code = (s.string as NSString).range(of: "cb3b").location, title = (s.string as NSString).range(of: "标题").location
        #expect((s.attribute(.font, at: code, effectiveRange: nil) as? UIFont)?.pointSize == ReplyMetrics.points(ReplyMetrics.inlineCode, of: look.size))
        #expect((s.attribute(.font, at: title, effectiveRange: nil) as? UIFont)?.pointSize == ReplyMetrics.points(ReplyMetrics.heading1.size, of: look.size))
        let quiet = ReplyText.Look(.reply(quiet: true), traits: UITraitCollection(preferredContentSizeCategory: .large))
        #expect(quiet.size == ReplyMetrics.points(ReplyMetrics.quiet, of: look.size))
    }

    /// A reply's words are the size the chat draws them, MarkdownUI's (`ScaledMetric` relative to body, a whole point),
    /// not the body text style's; your own message keeps the body style, its bubble's. A list's words start where the
    /// chat's do: past a marker room of 1.5 em and the label's gap, 34 pt at the default size. At xxxLarge and AX5 the
    /// text view had wrapped the words onto more lines than the chat, and a press on the last line picked words above it (#6552).
    @Test func aReplyIsTheChatsSizeAndItsListsStartWhereTheChatsDo() {
        #expect(ReplyMetrics.markerRoom(of: 17) + ReplyMetrics.markerGap == 34)
        for c: UIContentSizeCategory in [.large, .extraExtraExtraLarge, .accessibilityExtraExtraExtraLarge] {
            let traits = UITraitCollection(preferredContentSizeCategory: c)
            let look = ReplyText.Look(.reply(quiet: false), traits: traits)
            #expect(look.size == UIFontMetrics(forTextStyle: .body).scaledValue(for: Theme.Level.body.size, compatibleWith: traits).rounded(), "\(c.rawValue)")
            let mine = ReplyText.Look(.plain(.primary), traits: traits)
            #expect(mine.size == UIFont.preferredFont(forTextStyle: .body, compatibleWith: traits).pointSize, "\(c.rawValue)")
            let s = ReplyText.attributed("- 甲乙\n  - 丙丁", look: look, width: 360)
            let room = ReplyMetrics.markerRoom(of: look.size) + ReplyMetrics.markerGap
            #expect(style(s, at: "甲")?.headIndent == room, "\(c.rawValue)")
            #expect(style(s, at: "丙")?.headIndent == 2 * room, "\(c.rawValue): a nested item's words a marker further in")
        }
    }

    /// The fonts follow the text size.
    @Test func fontsFollowTheTextSize() {
        func size(_ s: NSAttributedString, _ at: Int) -> CGFloat { (s.attribute(.font, at: at, effectiveRange: nil) as? UIFont)?.pointSize ?? 0 }
        let small = ReplyText.Look(.reply(quiet: false), traits: UITraitCollection(preferredContentSizeCategory: .small))
        let large = ReplyText.Look(.reply(quiet: false), traits: UITraitCollection(preferredContentSizeCategory: .accessibilityExtraLarge))
        let md = "正文\n```\ncode\n```"
        let a = ReplyText.attributed(md, look: small, width: 360), b = ReplyText.attributed(md, look: large, width: 360)
        #expect(size(b, 0) > size(a, 0))
        #expect(size(b, b.length - 1) > size(a, a.length - 1))
        // An agent's words between its steps are smaller.
        let quiet = ReplyText.Look(.reply(quiet: true), traits: UITraitCollection(preferredContentSizeCategory: .large))
        #expect(quiet.size < look.size)
    }

    /// Your own bubble's plain text carries the body tracking in `.kern`, matching `.lineHeight(.body)` on screen, so
    /// the selection overlay's highlight and caret do not drift on long lines (Issue #43472 follow-up).
    @Test func plainMessageMirrorsBodyKern() {
        let mine = ReplyText.Look(.plain(.primary), traits: UITraitCollection(preferredContentSizeCategory: .large))
        let s = ReplyText.plain("今天的进度", look: mine)
        #expect(kern(s, at: "今") == points(.body, mine))
        #expect(abs(kern(s, at: "今") - (-0.17)) < 0.0001) // body -0.01 em × 17 pt at the default size
    }

    /// Every Markdown prose run gets its heading/body level's `.kern`, while inline and fenced code reset to zero,
    /// exactly like the visible Markdown tracking styles.
    @Test func markdownRunsMirrorLevelKernAndCodeResets() {
        let body = points(.body, look)
        #expect(kern(reply("正文 prose"), at: "正") == body)

        #expect(kern(reply("# 标题一"), at: "标") == points(.title, look))
        #expect(kern(reply("## 标题二"), at: "标") == points(.heading, look))
        #expect(kern(reply("### 标题三"), at: "标") == points(.heading, look))
        #expect(kern(reply("#### 标题四"), at: "标") == points(.secondary, look))

        let inline = reply("前文 `code` 后文")
        #expect(kern(inline, at: "前") == body)
        #expect(kern(inline, at: "code") == 0)

        let block = reply("```swift\nlet x = 1\n```")
        #expect(kern(block, at: "x") == 0)
    }

    /// The kern scales with the reading trait's Dynamic Type size, the same factor the visible tracking uses.
    @Test func kernScalesWithContentSize() {
        let ax = ReplyText.Look(.reply(quiet: false), traits: UITraitCollection(preferredContentSizeCategory: .accessibilityExtraExtraExtraLarge))
        let s = ReplyText.attributed("正文", look: ax, width: 360)
        let expected = Theme.Level.body.trackingPoints(textScale: Theme.textScale(.accessibility5))
        #expect(kern(s, at: "正") == expected)
        #expect(expected < -0.17) // the negative tracking grows in magnitude with the font
    }

    /// A reply shown Original and Translation draws each translation line with no letter spacing: the visible
    /// `personaTranslation` and `personaTranslationHeading` themes replace the paragraph theme without applying
    /// `markdownTracking(.body)`, so the selection highlight, handles and wrapping must match the visible glyphs
    /// (PR #43613 review). The original heading and body keep their own level's `.kern`.
    @Test func bilingualTranslationRunsAreUntracked() {
        let source = [
            "# Original heading",
            String(ReplyTranslationText.headingTranslationLine) + "译文标题",
            "",
            "Original body paragraph",
            String(ReplyTranslationText.translationLine) + "译文段落",
        ].joined(separator: "\n")
        let s = reply(source)
        #expect(kern(s, at: "译文标题") == 0)
        #expect(kern(s, at: "译文段落") == 0)
        #expect(kern(s, at: "Original heading") == points(.title, look))
        #expect(kern(s, at: "Original body") == points(.body, look))
    }

    /// A plain lift mirrors the tracking of the visible view. The user bubble applies `.lineHeight(.body)`; the
    /// reply-page card title is a `captionStrong` line in secondary ink with no tracking (PR #43613 review), so its
    /// `.plain(.secondary)` selection keeps `.kern` at zero.
    @Test func plainKernFollowsTheVisibleView() {
        let body = ReplyText.Look(.plain(.primary), traits: UITraitCollection(preferredContentSizeCategory: .large))
        let caption = ReplyText.Look(.plain(.secondary), traits: UITraitCollection(preferredContentSizeCategory: .large))
        #expect(kern(ReplyText.plain("Your message", look: body), at: "Your message") == points(.body, body))
        #expect(kern(ReplyText.plain("Page title", look: caption), at: "Page title") == 0)
    }
}
