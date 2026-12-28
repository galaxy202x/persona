import Foundation
import PersonaKit
import MarkdownUI
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// Column widths of a reply's table (`TablePlan`): a table that fits draws each column at a width between its narrowest
/// and its one-line width, shared out so they fill the width (`TablePlan.shared`, #39801; given a range, the Grid drew a
/// short column near its widest and the table ran past the reply); one whose narrowest pieces do not fit scrolls, each
/// column fixed at its one-line width, capped.
struct TablePlanTests {
    /// Every column on one line fits: each is its widest.
    @Test func fitsAsIs() {
        let p = TablePlan.fit(natural: [20, 80, 100], minimum: [20, 30, 30], available: 300)
        #expect(p == TablePlan(minimum: [20, 80, 100], maximum: [20, 80, 100], scrolls: false))
    }

    /// 「# / 事项 / 裁定」 with a long 「裁定」: it fits, the long column narrowing as far as its words allow.
    @Test func longColumnWraps() {
        let p = TablePlan.fit(natural: [16, 120, 900], minimum: [16, 30, 30], available: 300)
        // The second column takes its whole line, the long one what is left.
        #expect(p == TablePlan(minimum: [16, 120, 164], maximum: [16, 120, 164], scrolls: false))
    }

    /// The narrowest add up to the width, so the Grid cannot give one column less than its narrowest (#39801): a column
    /// of one long code word keeps it whole while the sentences share what is left.
    @Test func theNarrowestFillTheWidth() {
        let p = TablePlan.fit(natural: [110, 600, 900], minimum: [15, 160, 75], available: 280)
        #expect(!p.scrolls && p.maximum == p.minimum)
        #expect(abs(p.minimum.reduce(0, +) - 280) < 0.01)
        #expect(zip(p.minimum, [15, 160, 75]).allSatisfy { $0 >= $1 })
        #expect(TablePlan.shared([10, 10], upTo: [12, 100], in: 50) == [12, 38])
    }

    /// Short of room, a column of words keeps about four characters a line (`readable`) or the table scrolls (#39801):
    /// a label column squeezed to two characters a line read worse than a table that scrolls.
    @Test func aColumnOfWordsKeepsAFewCharactersOrTheTableScrolls() {
        let natural: [CGFloat] = [110, 600, 900], minimum: [CGFloat] = [15, 160, 75], readable: [CGFloat] = [60, 160, 75]
        #expect(TablePlan.fit(natural: natural, minimum: minimum, readable: readable, available: 280).scrolls)
        let fits = TablePlan.fit(natural: natural, minimum: minimum, readable: readable, available: 300)
        #expect(!fits.scrolls && fits.minimum == fits.maximum)
        #expect(zip(fits.minimum, readable).allSatisfy { $0 >= $1 })
        // Without the readable floor the same table fitted with a 15 pt label column.
        #expect(!TablePlan.fit(natural: natural, minimum: minimum, available: 280).scrolls)
        // A column whose words are shorter than the floor keeps its own width.
        #expect(TablePlan.fit(natural: [30, 100], minimum: [10, 50], readable: [30, 60], available: 200).minimum[0] == 30)
    }

    /// A column's narrowest is never more than its one-line width (a short header measured whole).
    @Test func minimumIsAtMostNatural() {
        let p = TablePlan.fit(natural: [16, 40], minimum: [20, 90], available: 300)
        #expect(p.minimum == [16, 40] && !p.scrolls)
    }

    /// Too many columns for the screen: it scrolls, each column fixed and capped so long text still wraps.
    @Test func scrollsWhenNothingFits() {
        let p = TablePlan.fit(natural: Array(repeating: 60, count: 6) + [500], minimum: Array(repeating: 50, count: 7), available: 300)
        #expect(p.scrolls && p.minimum == p.maximum && p.maximum.last == TablePlan.scrollCap && p.maximum.first == 60)
    }

    /// Where there is room, a column of figures keeps them on one line and a short line stays whole: the sentences
    /// (the first and last columns here) share what is left and wrap (#21184).
    @Test func figuresStayWholeWhereThereIsRoom() {
        let p = TablePlan.fit(natural: [170, 32, 105, 109], minimum: [50, 32, 50, 55], whole: [50, 32, 105, 75], available: 300)
        // The figures (105) whole; the two columns of sentences share the 38 pt left.
        #expect(p == TablePlan(minimum: [69, 32, 105, 94], maximum: [69, 32, 105, 94], scrolls: false))
    }

    /// Without that room the figures wrap at their spaces before the table scrolls.
    @Test func figuresWrapBeforeTheTableScrolls() {
        let p = TablePlan.fit(natural: [170, 32, 105, 109], minimum: [50, 32, 50, 55], whole: [50, 32, 105, 75], available: 240)
        #expect(!p.scrolls && p.maximum == p.minimum)
        #expect(abs(p.minimum.reduce(0, +) - 240) < 0.01)
        #expect(p.minimum[2] < 105, "the figures wrap")
        #expect(TablePlan.fit(natural: [170, 32, 105, 109], minimum: [50, 32, 50, 55], whole: [50, 32, 105, 75], available: 180).scrolls)
    }

    /// What a line of figures is: digits with their signs and units, no words.
    @Test func linesOfFigures() {
        for line in ["6,120 / 14,800", "0.5–1.5", "18℃", "-3.2%", "$1,200", "12:30", "40% / 65%"] {
            #expect(MarkdownTableText.figures(line), "\(line)")
        }
        for line in ["约 0.8 小时", "A-1042", "about 4 h", "-", "第 3 部分"] {
            #expect(!MarkdownTableText.figures(line), "\(line)")
        }
    }

    /// A cell of figures or a short line is kept whole; a sentence only by its longest word.
    @Test func wholePiecesOfACell() {
        func measure(_ cell: String) -> MarkdownTableText.Measure {
            MarkdownTableText.measure("| t |\n| --- |\n| \(cell) |", fontSize: 15)
        }
        let figures = measure("6,120 / 14,800")
        #expect(figures.whole == figures.natural && figures.minimum[0] < figures.natural[0])
        let short = measure("约 0.8 小时")
        #expect(short.whole == short.natural)
        let sentence = measure("第 1 部分 C、第 3 部分 C，其余外包")
        #expect(sentence.whole[0] < sentence.natural[0] && sentence.whole[0] > sentence.minimum[0])
        #expect(sentence.whole[0] == MarkdownTableText.sentenceLine * 15, "a column of sentences keeps a few words' width")
        let broken = measure("约 0.5–1.5 小时<br>（后半部分较慢）")
        #expect(broken.whole[0] < broken.natural[0], "a line of words longer than a short line wraps")
        let narrow = measure("第 3 部")
        #expect(narrow.whole == narrow.natural, "never more than its widest cell")
    }

    /// A column of words measures about four characters as its readable narrowest, a short cell its own width.
    @Test func readableNarrowestOfAColumn() {
        let words = MarkdownTableText.measure("| t |\n| --- |\n| 一二三四五六七八九十 |", fontSize: 15)
        #expect(words.readable[0] == MarkdownTableText.readableLine * 15)
        let short = MarkdownTableText.measure("| t |\n| --- |\n| 是 |", fontSize: 15)
        #expect(short.readable[0] == short.natural[0])
    }

    /// A row's cells past the header's are not the table's (cmark drops them): measured from a reply's own text, as the
    /// picture of a table in a message being selected is, the table has the header's columns.
    @Test func cellsPastTheHeadersAreNoColumns() {
        let m = MarkdownTableText.measure("| a | b |\n| --- | --- |\n| 1 | 2 | 3 |", fontSize: 15)
        #expect(m.natural.count == 2 && m.minimum.count == 2 && m.whole.count == 2 && m.readable.count == 2)
    }

    /// Before the width is known the table fits: it is drawn as the Grid shares whatever width it is offered.
    @Test func fitsBeforeTheWidthIsKnown() {
        let p = TablePlan.fit(natural: Array(repeating: 60, count: 6) + [500], minimum: Array(repeating: 50, count: 7), available: nil)
        #expect(!p.scrolls && p.maximum.last == 500)
    }

    /// Four cells, three gaps and the Grid's two pads, spaced by MarkdownUI's default border width (1 pt), not the rule
    /// drawn (`TablePlan.border`).
    @Test func chromeOfFourColumns() {
        #expect(TablePlan.chrome(columns: 4) == 4 * 2 * Theme.Space.s + 5 * 1)
    }

    /// MarkdownUI draws `<br>` in a cell as a line break: the cell is as wide as its widest line, and the break is no word.
    @Test func aBrokenCellIsAsWideAsItsWidestLine() {
        let broken = MarkdownTableText.measure("| t |\n| --- |\n| 约 0.5–1.5 小时<br>（后半部分较慢） |", fontSize: 15)
        let first = MarkdownTableText.measure("| t |\n| --- |\n| 约 0.5–1.5 小时 |", fontSize: 15)
        let second = MarkdownTableText.measure("| t |\n| --- |\n| （后半部分较慢） |", fontSize: 15)
        let whole = MarkdownTableText.measure("| t |\n| --- |\n| 约 0.5–1.5 小时（后半部分较慢） |", fontSize: 15)
        #expect(broken.natural[0] == max(first.natural[0], second.natural[0]))
        #expect(broken.natural[0] < whole.natural[0])
        #expect(MarkdownTableText.rows("| a<br/>b | c<BR> |")[0] == ["a\nb", "c\n"])
    }

    /// A file's icon stays with its name (#40074): the narrowest column has room for both.
    /// In a chat every code span is in a link that copies it, and one that is a path in a link to it: as wide as the code alone.
    @Test func codeInALinkIsMeasuredAsCode() {
        for cell in ["`make test-all`", "见 `arr[0]` 和 `x`", "**`make`** 之后", "``a`b`` 好"] {
            func table(_ cell: String) -> String { "| 命令 | 说明 |\n| --- | --- |\n| \(cell) | 说明 |" }
            let plain = MarkdownTableText.measure(table(cell), fontSize: 17)
            let chat = MarkdownTableText.measure(MarkdownContent(CodeCopyMarkdown.linked(table(cell))).renderMarkdown(), fontSize: 17)
            #expect(chat.natural == plain.natural && chat.minimum == plain.minimum, "\(cell)")
        }
        // A link the reply wrote around code, brackets in its address too.
        func written(_ cell: String) -> CGFloat { MarkdownTableText.measure(MarkdownContent("| t |\n| --- |\n| \(cell) |").renderMarkdown(), fontSize: 17).natural[0] }
        #expect(written("[`src/illi.md`](https://e.com/a_(b)_c)") == written("`src/illi.md`"))
        let path = PathMarkdown("| 文件 |\n| --- |\n| `/work/iiii.md` |")
        #expect(MarkdownTableText.measure(path.linked { _ in true }.markdown, fontSize: 17).natural == MarkdownTableText.measure(path.source, fontSize: 17).natural)
    }

    /// Long unspaced inline code paths, multi-path cells, bold/mixed code inside links, and destinations with balanced
    /// parentheses or titles are unwrapped cleanly so measurement keeps the monospaced code face.
    @Test func longCodePathLinksAndComplexLinkDestinationsMeasureAsCode() {
        let longPath = "drafts/pr-example-44948-followup-format-check.md"
        let twoPaths = "`drafts/pr-alpha.md` / `drafts/pr-beta-validation-and-exempt.md`"
        let cases: [(cell: String, unwrapped: String)] = [
            ("`\(longPath)`", "`\(longPath)`"),
            (twoPaths, twoPaths),
            ("[**`\(longPath)`**](https://example.com/a_(b)_c)", "**`\(longPath)`**"),
            ("[see `\(longPath)`](https://example.com/a_(b)_c \"draft\")", "see `\(longPath)`"),
            ("[```a``b```](https://example.com/triple)", "```a``b```"),
        ]
        for item in cases {
            #expect(MarkdownTableText.unwrapLinks(item.cell, onlyWithCode: true) == item.unwrapped, "\(item.cell)")
            let table = "| 草稿路径 | 备注 |\n| --- | --- |\n| \(item.cell) | 已核对 |"
            let expected = "| 草稿路径 | 备注 |\n| --- | --- |\n| \(item.unwrapped) | 已核对 |"
            let chat = CodeCopyMarkdown.linked(table)
            let measuredChat = MarkdownTableText.measure(MarkdownContent(chat).renderMarkdown(), fontSize: 15)
            let measuredRaw = MarkdownTableText.measure(table, fontSize: 15)
            let measuredPlain = MarkdownTableText.measure(expected, fontSize: 15)
            #expect(measuredChat.natural == measuredPlain.natural && measuredChat.minimum == measuredPlain.minimum, "\(item.cell)")
            #expect(measuredRaw.natural == measuredPlain.natural && measuredRaw.minimum == measuredPlain.minimum, "\(item.cell)")
        }
        // Verify bold and mixed code links measure strictly wider in monospaced code face than in proportional body text.
        let boldLink = MarkdownTableText.measure("| t |\n| --- |\n| [**`\(longPath)`**](https://example.com/a_(b)_c) |", fontSize: 15)
        let boldProse = MarkdownTableText.measure("| t |\n| --- |\n| **\(longPath)** |", fontSize: 15)
        #expect(boldLink.natural[0] > boldProse.natural[0])
        let mixedLink = MarkdownTableText.measure("| t |\n| --- |\n| [see `\(longPath)`](https://example.com/a_(b)_c \"draft\") |", fontSize: 15)
        let mixedProse = MarkdownTableText.measure("| t |\n| --- |\n| see \(longPath) |", fontSize: 15)
        #expect(mixedLink.natural[0] > mixedProse.natural[0])

        // Literal link syntax inside a code span and inline images are never unwrapped in code-link mode.
        #expect(MarkdownTableText.unwrapLinks("`[a](b)`", onlyWithCode: true) == "`[a](b)`")
        #expect(MarkdownTableText.unwrapLinks("![`x`](persona-math:x)", onlyWithCode: true) == "![`x`](persona-math:x)")
        // CommonMark title-only links (double-quoted, single-quoted, and parenthesized titles) unwrap cleanly
        // without regressing bare destinations that begin with balanced parentheses.
        #expect(MarkdownTableText.unwrapLinks("[see `x`]( \"a b\")", onlyWithCode: true) == "see `x`")
        #expect(MarkdownTableText.unwrapLinks("[see `x`]( 'a b')", onlyWithCode: true) == "see `x`")
        #expect(MarkdownTableText.unwrapLinks("[see `x`]( (a b))", onlyWithCode: true) == "see `x`")
        #expect(MarkdownTableText.plain("[notes.md]((drafts)/notes.md)") == "notes.md")
        // Plain-text extraction handles balanced parentheses in link destinations and unwraps inline math images
        // to their alt text without counting `persona-math:…` URLs toward column width.
        #expect(MarkdownTableText.plain("[notes.md](persona-path:/work/(drafts)/notes.md)") == "notes.md")
        let inlineFormula = MathMarkdown.rewrite("Area $x^2$")
        #expect(MarkdownTableText.plain(inlineFormula) == "Area x^2")
        let formulaTable = MathMarkdown.rewrite("| Area | Formula | Note |\n| --- | --- | --- |\n| A | $x^2$ | ok |")
        #expect(MarkdownTableText.rows(formulaTable) == [["Area", "Formula", "Note"], ["A", "x^2", "ok"]])
        let formulaMeasure = MarkdownTableText.measure(formulaTable, fontSize: 15)
        let formulaPlainMeasure = MarkdownTableText.measure("| Area | Formula | Note |\n| --- | --- | --- |\n| A | x^2 | ok |", fontSize: 15)
        #expect(formulaMeasure.natural == formulaPlainMeasure.natural)
        #expect(!TablePlan.fit(formulaMeasure, width: 320).scrolls)

        // Malformed inputs with thousands of unclosed backticks or empty link openers stay strictly linear and intact.
        for malformed in [
            String(repeating: "`", count: 4000) + "](",
            "`` " + String(repeating: "` ", count: 2000) + "](",
            "`x`" + String(repeating: "[](", count: 2000),
        ] {
            #expect(MarkdownTableText.unwrapLinks(malformed, onlyWithCode: true) == malformed)
            #expect(MarkdownTableText.unwrapLinks(malformed, onlyWithCode: false) == malformed)
        }

        // A 6-column table with a long unspaced code path scrolls with the path column capped at `scrollCap`;
        // a 2-column table with the same path fits with exact fixed column widths (`minimum == maximum`).
        let wideTable = """
        | # | 任务 | 状态 | PR | 草稿路径 | 备注 |
        | --- | --- | --- | --- | --- | --- |
        | 1 | A | 完成 | #44948 | `\(longPath)` | 已核对 |
        | 2 | B | 待审 | #44950 | \(twoPaths) | 待合并 |
        """
        let wideMeasure = MarkdownTableText.measure(CodeCopyMarkdown.linked(wideTable), fontSize: 15)
        let widePlan = TablePlan.fit(wideMeasure, width: 358)
        #expect(widePlan.scrolls)
        #expect(widePlan.minimum == widePlan.maximum)
        #expect(widePlan.minimum[4] == TablePlan.scrollCap)

        let narrowTable = "| 草稿路径 | 备注 |\n| --- | --- |\n| `\(longPath)` | 已核对 |"
        let narrowMeasure = MarkdownTableText.measure(CodeCopyMarkdown.linked(narrowTable), fontSize: 15)
        let narrowPlan = TablePlan.fit(narrowMeasure, width: 320)
        #expect(!narrowPlan.scrolls)
        #expect(narrowPlan.minimum == narrowPlan.maximum)
        #expect(abs(narrowPlan.minimum.reduce(0, +) + TablePlan.chrome(columns: 2) - 320) < 0.5)
    }

    @Test func anIconsRoomCountsWithItsName() {
        func least(_ cell: String) -> CGFloat { MarkdownTableText.measure("| t |\n| --- |\n| 看 \(cell) |", fontSize: 15).minimum[0] }
        let name = least("[notes.md](persona-path:/w/notes.md)"), withIcon = least("[\(PathMarkdown.mark)notes.md](persona-path:/w/notes.md)")
        #expect(withIcon > name + 12)
        // The first of a cell's line too: only the space behind a break is not drawn, not the icon's room.
        func whole(_ cell: String) -> CGFloat { MarkdownTableText.measure("| t |\n| --- |\n| \(cell) |", fontSize: 15).natural[0] }
        let file = "[\(PathMarkdown.mark)notes.md](persona-path:/w/notes.md)"
        #expect(whole("a<br> \(file)") == whole(file) && whole("a<br>\(file)") == whole(file))
    }

    @Test func rowsOfMarkdown() {
        let rows = MarkdownTableText.rows("| # | 事项 | 裁定 |\n| --- | :-: | ---: |\n| 1 | **小组件** | 见 [文档](https://x) 和 `a\\|b` |")
        #expect(rows == [["#", "事项", "裁定"], ["1", "小组件", "见 文档 和 a|b"]])
    }

    /// Valid GFM tables without outer pipes parse all columns and measure non-empty column widths instead of
    /// collapsing to zero columns.
    @Test func rowsAndMeasureSupportPipeLessGFMTables() {
        let pipeLess = "Component | Owner | Status\n--- | :-: | ---:\nParser | Core | Ready\nPlanner | Layout | `a\\|b`"
        #expect(MarkdownTableText.rows(pipeLess) == [
            ["Component", "Owner", "Status"],
            ["Parser", "Core", "Ready"],
            ["Planner", "Layout", "a|b"],
        ])
        let measured = MarkdownTableText.measure(pipeLess, fontSize: 15)
        #expect(measured.natural.count == 3)
        #expect(measured.minimum.count == 3)
        #expect(measured.alignments == [.leading, .center, .trailing])
        #expect(measured.natural.allSatisfy { $0 > 0 })

        // Mixed outer pipes (leading-only, trailing-only, and trailing empty cell).
        #expect(MarkdownTableText.rows("| a | b\n| --- | ---\n| 1 | 2") == [["a", "b"], ["1", "2"]])
        #expect(MarkdownTableText.rows("a | b |\n--- | --- |\n1 | 2 |") == [["a", "b"], ["1", "2"]])
        #expect(MarkdownTableText.rows("| a | b |\n| --- | --- |\n| 1 | |") == [["a", "b"], ["1", ""]])
    }

    /// An empty column plan (0 columns) never produces a 1 pt clamped width equal to `chrome(columns: 0)`.
    @Test func emptyPlanNeverClampsToOnePoint() {
        let empty = TablePlan(minimum: [], maximum: [], scrolls: false)
        #expect(FittedTable.fittedWidth(for: empty, chrome: TablePlan.chrome(columns: 0)) == nil)
        let scrolling = TablePlan(minimum: [120, 120], maximum: [120, 120], scrolls: true)
        #expect(FittedTable.fittedWidth(for: scrolling, chrome: TablePlan.chrome(columns: 2)) == nil)
        let fitting = TablePlan(minimum: [80, 120], maximum: [80, 120], scrolls: false)
        #expect(FittedTable.fittedWidth(for: fitting, chrome: TablePlan.chrome(columns: 2)) == 200 + TablePlan.chrome(columns: 2))
    }

    /// Each column's alignment from the delimiter row, as GFM reads it (#3863): `--:` trailing, `:-:` centered, `:--`
    /// and `---` leading.
    @Test func alignmentsOfTheDelimiterRow() {
        #expect(MarkdownTableText.alignments("| # | 事项 | 金额 | 备注 |\n| --- | :-: | ---: | :-- |\n| 1 | 甲 | 12.50 | 乙 |")
            == [.leading, .center, .trailing, .leading])
        // Without the outer pipes, with longer runs and spaces.
        #expect(MarkdownTableText.alignments("a | b | c\n:----: |----:| ---\n1 | 2 | 3") == [.center, .trailing, .leading])
        // As MarkdownUI writes a table back out, which is what `FittedTable` measures.
        let rendered = MarkdownContent("| a | b | c | d |\n|:-|:-:|-:|-|\n| 1 | 2 | 3 | 4 |").renderMarkdown()
        #expect(MarkdownTableText.alignments(rendered) == [.leading, .center, .trailing, .leading])
        #expect(MarkdownTableText.measure(rendered, fontSize: 15).alignments == [.leading, .center, .trailing, .leading])
        // No delimiter row: none, and every cell is leading.
        #expect(MarkdownTableText.alignments("| a | b |\n| 1 | 2 |").isEmpty)
    }

    /// Digits are measured as the cells draw them, tabular, so a right-aligned column of numbers lines up and a number
    /// never wraps for a digit wider than measured: six 1s are as wide as six 8s.
    @Test func digitsAreMeasuredTabular() {
        let ones = MarkdownTableText.measure("| n |\n| --: |\n| 111111 |", fontSize: 15).natural
        let eights = MarkdownTableText.measure("| n |\n| --: |\n| 888888 |", fontSize: 15).natural
        #expect(ones == eights)
    }
}

struct MarkdownTableTests {
    static let mixed = """
    | 批次 | 范围 | 状态 | 去向 |
    | --- | --- | --- | --- |
    | 甲 **ReleaseWW** | 乙 **ReviewWW** | 丙 **PreviewWW** | 丁 **DeliveryWW** |
    """

    @Test(arguments: [CGFloat(15), CGFloat(26)])
    func strongWordsInCJKCellsCanMakeTheTableScroll(fontSize: CGFloat) {
        let table = Self.mixed
        let regular = MarkdownTableText.measure(table.replacingOccurrences(of: "**", with: ""), fontSize: fontSize)
        let strong = MarkdownTableText.measure(MarkdownContent(table).renderMarkdown(), fontSize: fontSize)
        let regularMinimum = regular.minimum.reduce(0, +)
        let strongMinimum = strong.minimum.reduce(0, +)
        func plan(_ measure: MarkdownTableText.Measure, available: CGFloat) -> TablePlan {
            TablePlan.fit(natural: measure.natural, minimum: measure.minimum, whole: measure.whole, available: available)
        }

        #expect(strongMinimum > regularMinimum)
        #expect(!plan(regular, available: regularMinimum).scrolls)
        #expect(plan(strong, available: regularMinimum).scrolls)
        #expect(plan(strong, available: strongMinimum.nextDown).scrolls)
        #expect(!plan(strong, available: strongMinimum).scrolls)
    }

    @Test func onlyTheStrongRunGetsTheStrongerWeight() {
        func measure(_ cell: String) -> MarkdownTableText.Measure {
            MarkdownTableText.measure("| t |\n| --- |\n| \(cell) |", fontSize: 26)
        }
        let regular = measure("WWW 稳定交付 ReleaseWW")
        let mixed = measure("__WWW__ 稳定交付 ReleaseWW")
        let strong = measure("**WWW 稳定交付 ReleaseWW**")

        #expect(mixed.natural[0] > regular.natural[0])
        #expect(mixed.natural[0] < strong.natural[0])
        #expect(mixed.minimum == regular.minimum)
    }

    @Test func aStrongRunAfterALineBreakKeepsItsWidth() {
        func measure(_ cell: String) -> MarkdownTableText.Measure {
            MarkdownTableText.measure("| t |\n| --- |\n| \(cell) |", fontSize: 26)
        }
        let lastLine = measure("交付 **ReleaseWW**")
        let broken = measure("状态<br>交付 **ReleaseWW**")
        #expect(broken.natural == lastLine.natural && broken.minimum == lastLine.minimum)
    }

    @MainActor
    @Test(arguments: [ColorScheme.light, .dark])
    func firstLayoutClipsTheTableBeforeItKnowsTheWidth(scheme: ColorScheme) throws {
        let previous = FittedTable.recentWidth
        defer { FittedTable.recentWidth = previous }
        FittedTable.recentWidth = 640
        let width = 220
        let view = Markdown(MarkdownContent(Self.mixed))
            .markdownTheme(.persona)
            .frame(width: CGFloat(width), alignment: .leading)
            .padding(.trailing, 48)
            .environment(\.colorScheme, scheme)
            .environment(\.dynamicTypeSize, .large)
        let renderer = ImageRenderer(content: view)
        renderer.scale = 2
        let image = try #require(renderer.cgImage)
        var pixels = [UInt8](repeating: 0, count: image.width * image.height * 4)
        let context = try #require(CGContext(
            data: &pixels, width: image.width, height: image.height, bitsPerComponent: 8,
            bytesPerRow: image.width * 4, space: CGColorSpaceCreateDeviceRGB(),
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        ))
        context.draw(image, in: CGRect(x: 0, y: 0, width: image.width, height: image.height))

        let edge = width * 2
        var inside = 0
        var outside = 0
        for offset in stride(from: 3, to: pixels.count, by: 4) where pixels[offset] != 0 {
            if (offset / 4) % image.width < edge { inside += 1 } else { outside += 1 }
        }
        #expect(inside > 0)
        #expect(outside == 0, "the table drew \(outside) pixels past the offered width")

        func alpha(x: Int, row: Int) -> UInt8 { pixels[(row * image.width + x) * 4 + 3] }
        let edgeRow = try #require((0..<image.height).first { row in
            (0..<edge).contains { alpha(x: $0, row: row) != 0 }
        })
        #expect(alpha(x: 0, row: edgeRow) == 0)
        #expect(alpha(x: edge - 1, row: edgeRow) == 0)
    }

    @MainActor
    @Test(arguments: [ColorScheme.light, .dark])
    func longUnspacedCodeCellWrapsAndNeverPaintsIntoAdjacentColumn(scheme: ColorScheme) throws {
        let previous = FittedTable.recentWidth
        defer { FittedTable.recentWidth = previous }
        let width: CGFloat = 320
        FittedTable.recentWidth = width

        let longPath = "drafts/pr-example-44948-followup-format-check.md"
        let longMarkdown = CodeCopyMarkdown.linked("""
        | 草稿路径 | 备注说明列 |
        | --- | --- |
        | `\(longPath)` |  |
        """)
        let shortMarkdown = CodeCopyMarkdown.linked("""
        | 草稿路径 | 备注说明列 |
        | --- | --- |
        | `a.md` |  |
        """)

        func render(_ markdown: String) throws -> CGImage {
            let view = Markdown(MarkdownContent(markdown))
                .markdownTheme(.persona)
                // Verify an outer single-line limit cannot collapse table cells into overflowing single-line truncation.
                .lineLimit(1)
                .frame(width: width, alignment: .leading)
                .environment(\.colorScheme, scheme)
                .environment(\.dynamicTypeSize, .large)
            let renderer = ImageRenderer(content: view)
            renderer.scale = 2
            return try #require(renderer.cgImage)
        }

        let shortImage = try render(shortMarkdown)
        let longImage = try render(longMarkdown)
        #expect(longImage.height > shortImage.height, "long code path should wrap onto multiple lines instead of staying on one line")

        var pixels = [UInt8](repeating: 0, count: longImage.width * longImage.height * 4)
        let context = try #require(CGContext(
            data: &pixels, width: longImage.width, height: longImage.height, bitsPerComponent: 8,
            bytesPerRow: longImage.width * 4, space: CGColorSpaceCreateDeviceRGB(),
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        ))
        context.draw(longImage, in: CGRect(x: 0, y: 0, width: longImage.width, height: longImage.height))
        func alpha(x: Int, row: Int) -> UInt8 { pixels[(row * longImage.width + x) * 4 + 3] }

        let bodyFontSize = Theme.Level.body.size * ReplyMetrics.table * Theme.Font.scale
        let plan = TablePlan.fit(MarkdownTableText.measure(MarkdownContent(longMarkdown).renderMarkdown(), fontSize: bodyFontSize), width: width)
        #expect(!plan.scrolls && plan.minimum.count == 2)

        // Locate the table's bottom border (`lastInkRow`) and inspect the wrapped body band well below the header
        // and above the bottom border.
        let lastInkRow = try #require((0..<longImage.height).reversed().first { row in
            (0..<longImage.width).contains { alpha(x: $0, row: row) != 0 }
        })
        let bandBottom = max(0, lastInkRow - 6)
        let bandTop = max(0, bandBottom - max(longImage.height - shortImage.height, 16))

        let col1Left = Int((TablePlan.gridGap + TablePlan.cellInset) * 2)
        let col1Right = min(longImage.width, Int((TablePlan.gridGap + TablePlan.cellInset + plan.minimum[0]) * 2))
        let col2Left = min(longImage.width, Int((TablePlan.gridGap + 2 * TablePlan.cellInset + plan.minimum[0] + TablePlan.gridGap + 2) * 2))
        let col2Right = max(col2Left, longImage.width - 12)
        #expect(col2Right > col2Left + 20)

        var col1Ink = 0
        var col2Spill = 0
        for row in bandTop..<bandBottom {
            for x in col1Left..<col1Right where alpha(x: x, row: row) != 0 { col1Ink += 1 }
            for x in col2Left..<col2Right where alpha(x: x, row: row) != 0 { col2Spill += 1 }
        }
        #expect(col1Ink > 0, "expected wrapped code text ink in column 1")
        #expect(col2Spill == 0, "column 1 code overflowed \(col2Spill) pixels into adjacent column 2")
    }
}
