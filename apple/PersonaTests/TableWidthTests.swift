import MarkdownUI
import Observation
import PersonaKit
import SwiftUI
import Testing
@testable import Persona

/// A reply's table is measured as it is drawn (#39801). A phone showed a table whose middle column was mostly inline code
/// cut at the reply's right edge, with no fade and nothing to scroll: the columns were measured in the body font while
/// the cells draw inline code monospaced, so the table was planned as one that fits and drawn wider than the reply.
/// Whatever the container (a plain reply, a quote, a list, Persona's boxed reply), a table that does not scroll stays
/// inside the width it is offered; one that cannot fit scrolls sideways inside it.
@MainActor
@Suite(.serialized)
struct TableWidthTests {
    /// Inline code, Chinese, mixed words and strong text in its cells: the shape of the reported table, in made-up words.
    nonisolated static let rows = """
    | 问题 | 看到的现象 | 可能的原因 |
    | --- | --- | --- |
    | ① 上传队列积压 | `upload_queue.pending` 与相册里的新照片数对不上：开着省电模式时多出 +120 ~ +340 张 | 后台刷新被系统推迟，队列按旧的快照计数，等前台再打开时才一次性补上。 |
    | ② 重试间隔恒为 0 | 每次失败后 `retry_after_ms` 都是 `0`，且 `backoff.level` 一直停在 `1` | 服务端没有返回建议的等待时间，客户端就按最短间隔立刻重试。 |
    | ③ **缩略图**先于原图 | 原图要等 `full_res.ready` 变成 `true` 之后才下载 | **Thumbnail** 走单独的通道，优先级更高；原图排在大文件队列里。 |
    """

    enum Container: String, CaseIterable, CustomTestStringConvertible {
        case plain, quote, list, boxed, boxedList

        var testDescription: String { rawValue }

        var text: String {
            switch self {
            case .plain, .boxed: "表格前的一段。\n\n" + TableWidthTests.rows
            case .quote: "表格前的一段。\n\n> 引用里的同一张表：\n>\n" + TableWidthTests.rows.split(separator: "\n").map { "> " + $0 }.joined(separator: "\n")
            case .list, .boxedList: "表格前的一段。\n\n- 列表里的同一张表：\n\n" + TableWidthTests.rows.split(separator: "\n").map { "  " + $0 }.joined(separator: "\n")
            }
        }

        var boxed: Bool { self == .boxed || self == .boxedList }
    }

    /// The tables as drawn (`LiftTables`: a lifted copy's tables report the bounds of their columns), in the host's space.
    @Observable final class Drawn {
        var tables: [CGRect] = []
    }

    private struct Host: View {
        let container: Container
        let width: CGFloat
        let typeSize: DynamicTypeSize
        let drawn: Drawn

        var body: some View {
            Markdown(MarkdownMemo.content(container.text))
                .markdownTheme(.persona)
                .markdownSoftBreakMode(.lineBreak)
                .environment(\.liftCopy, true)
                .chatBoxed(Theme.ChatBox.persona, on: container.boxed)
                .environment(\.dynamicTypeSize, typeSize)
                .frame(width: width, alignment: .topLeading)
                .fixedSize(horizontal: false, vertical: true)
                .backgroundPreferenceValue(LiftTables.self) { anchors in
                    GeometryReader { proxy in
                        let rects = anchors.map { proxy[$0] }
                        Color.clear.onChange(of: rects, initial: true) { _, now in drawn.tables = now }
                    }
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        }
    }

    /// The table's drawn bounds once they hold, and the sideways scroll views drawn, in the window (the host at its origin).
    private func draw(_ container: Container, width: CGFloat, typeSize: DynamicTypeSize)
        async throws -> (tables: [CGRect], scrolls: [CGRect], offered: CGFloat?) {
        let previous = FittedTable.recentWidth
        defer { FittedTable.recentWidth = previous }
        let drawn = Drawn()
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow()
        window.frame = CGRect(x: 0, y: 0, width: width + 200, height: 4000)
        window.windowLevel = .alert + 1
        window.rootViewController = UIHostingController(rootView: Host(container: container, width: width, typeSize: typeSize, drawn: drawn))
        window.makeKeyAndVisible()
        defer { window.isHidden = true }
        var last: [CGRect] = [], steady = 0
        for _ in 0..<80 where steady < 5 {
            try await Task.sleep(for: .milliseconds(50))
            window.layoutIfNeeded()
            steady = drawn.tables == last && !drawn.tables.isEmpty ? steady + 1 : 0
            last = drawn.tables
        }
        var scrolls: [CGRect] = []
        func visit(_ view: UIView) {
            if let s = view as? UIScrollView, s.contentSize.width > s.bounds.width + 1 { scrolls.append(s.convert(s.bounds, to: window)) }
            view.subviews.forEach(visit)
        }
        visit(window)
        return (drawn.tables, scrolls, FittedTable.recentWidth) // the width the table was offered, before it is put back
    }

    /// A table that does not scroll is drawn inside the reply's text width (its box's, in Persona's boxed reply; clear of
    /// the mark, in a quote) and fills it, its sentences being wider than any reply; one too wide for it scrolls sideways,
    /// its viewport inside that width.
    @Test(arguments: Container.allCases, [CGFloat(330), 358])
    func aTableStaysInsideItsReply(container: Container, width: CGFloat) async throws {
        for typeSize in [DynamicTypeSize.large, .accessibility3] {
            let (tables, scrolls, offered) = try await draw(container, width: width, typeSize: typeSize)
            // `ReplyQuote.markRoom`: a quote's words keep clear of its mark on the right, scaled as a caption.
            let markRoom = UIFontMetrics(forTextStyle: .caption1).scaledValue(
                for: Theme.Space.xl, compatibleWith: UITraitCollection(preferredContentSizeCategory: UIContentSizeCategory(typeSize)))
            let edge = width - (container.boxed ? Theme.Space.l : 0) - (container == .quote ? markRoom : 0)
            let table = try #require(tables.first, "no table drawn (\(container), \(width) pt, \(typeSize))")
            if table.maxX <= edge + 0.5 {
                #expect(table.maxX >= edge - 0.5, "drawn to \(table.maxX) pt (from \(table.minX), offered \(offered ?? -1)), short of the reply's \(edge) pt (\(container), \(width) pt, \(typeSize))")
                continue
            }
            #expect(!scrolls.isEmpty, "drawn to \(table.maxX) pt (from \(table.minX), \(table.width) wide, offered \(offered ?? -1)) past the reply's \(edge) pt, and it does not scroll (\(container), \(width) pt, \(typeSize))")
            for s in scrolls {
                #expect(s.maxX <= edge + 0.5, "its scroll view runs to \(s.maxX) pt, past \(edge) pt (\(container), \(width) pt, \(typeSize))")
            }
        }
    }

    /// Inline code in a cell is measured in the face and size it is drawn in (the theme's `.code`: monospaced, 0.88 of
    /// the cell's size), strong text semibold: an unbreakable code word is at least as wide measured as drawn. MarkdownUI
    /// multiplies the ems through and rounds once: at the smallest text size (cells at 12.32 pt) the code rounds to 11 pt.
    @Test(arguments: [CGFloat(12.32), CGFloat(15), CGFloat(26)])
    func inlineCodeIsMeasuredAsItIsDrawn(fontSize: CGFloat) {
        let codeSize = (fontSize * ReplyMetrics.inlineCode).rounded()
        let word = "retry_after_ms"
        let m = MarkdownTableText.measure("| 列 |\n| --- |\n| `\(word)` |", fontSize: fontSize)
        let code = UIFont.monospacedSystemFont(ofSize: codeSize, weight: .regular)
        let drawn = ceil((word as NSString).size(withAttributes: [.font: code]).width)
        #expect(m.natural[0] >= drawn, "measured \(m.natural[0]) pt, drawn \(drawn) pt")
        // A column's narrowest piece is capped (a longer word wraps): up to the cap, it is the word as drawn.
        #expect(m.minimum[0] >= min(drawn, 160) /* `MarkdownTableText.measure` caps a piece at 160 pt */, "its narrowest \(m.minimum[0]) pt is narrower than the word drawn, \(drawn) pt")

        // In the header row the code is semibold too.
        let header = MarkdownTableText.measure("| `\(word)` |\n| --- |\n| x |", fontSize: fontSize)
        let strongCode = UIFont.monospacedSystemFont(ofSize: codeSize, weight: .semibold)
        #expect(header.natural[0] >= ceil((word as NSString).size(withAttributes: [.font: strongCode]).width))
    }

    /// Regression coverage for tables rendered inside the assistant's vertically flipped ScrollView + LazyVStack +
    /// ChatBoxed container (including standard, wide scrolling, inline code, pipe-less GFM, and heading-adjacent tables).
    @Test func tablesInFlippedAssistantBoxStayVisibleAndBounded() async throws {
        let previous = FittedTable.recentWidth
        defer { FittedTable.recentWidth = previous }

        let cases: [(name: String, markdown: String)] = [
            ("standard", """
            Summary:

            | Batch | Workers | Generated | Remaining |
            | --- | ---: | ---: | --- |
            | Part A-101 | 64 | 6,120 / 14,800 | ~0.8 h |
            | Part B-202 | 128 | 3,410 / 14,800 | ~1.2 h |
            """),
            ("wide", """
            Full table:

            | Batch | Workers | Done | Total | ETA | Review | Review ETA | Retries | Notes |
            | --- | ---: | ---: | --- | --- | --- | --- | ---: | --- |
            | A-101 | 128 | 6,120 | 14,800 | ~0.8 h | Pending | ~2.0 h | 3 | First partition |
            | B-202 | 128 | 3,410 | 14,800 | ~1.2 h | Pending | ~2.0 h | 0 | Second partition |
            """),
            ("inlineCode", TableWidthTests.rows),
            ("pipeLessGFM", """
            Pipe-less GFM:

            Component | Owner | Status | Latency
            --- | :-: | :-: | ---:
            Parser | Core | Ready | 1.4 ms
            Planner | Layout | Active | 2.1 ms
            """),
            ("underHeading", """
            ### Execution Summary
            | Stage | Duration | Outcome |
            | --- | ---: | --- |
            | Build | 2m 10s | Passed |
            | Tests | 0m 42s | Passed |
            """),
        ]

        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let hostWidth: CGFloat = 393
        let maxContentWidth = hostWidth - 32 - 2 * Theme.Space.l // 16pt scroll margins + 16pt ChatBoxed insets

        for (name, markdown) in cases {
            FittedTable.recentWidth = nil
            let drawn = Drawn()
            let row = Markdown(MarkdownMemo.content(markdown))
                .markdownTheme(.persona)
                .markdownSoftBreakMode(.lineBreak)
                .environment(\.liftCopy, true)
                .frame(maxWidth: .infinity, alignment: .leading)
                .chatBoxed(Theme.ChatBox.persona, on: true)
                .backgroundPreferenceValue(LiftTables.self) { anchors in
                    GeometryReader { proxy in
                        let rects = anchors.map { proxy[$0] }
                        Color.clear.onChange(of: rects, initial: true) { _, now in drawn.tables = now }
                    }
                }
            let view = ScrollView {
                LazyVStack(alignment: .leading, spacing: 12) {
                    row.flippedBack()
                }
            }
            .contentMargins(.horizontal, 16, for: .scrollContent)
            .flippedBack()
            .environment(\.dynamicTypeSize, .large)
            .frame(width: hostWidth, height: 852)

            let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow()
            window.frame = CGRect(x: 0, y: 0, width: hostWidth, height: 852)
            window.windowLevel = .alert + 1
            window.rootViewController = UIHostingController(rootView: view)
            window.makeKeyAndVisible()

            var last: [CGRect] = [], steady = 0
            for _ in 0..<40 where steady < 4 {
                try await Task.sleep(for: .milliseconds(50))
                window.layoutIfNeeded()
                steady = drawn.tables == last && !drawn.tables.isEmpty ? steady + 1 : 0
                last = drawn.tables
            }

            let table = try #require(drawn.tables.first, "no table laid out for \(name)")
            #expect(table.width > 100, "\(name) collapsed to width \(table.width)")
            #expect(table.height > 40, "\(name) collapsed to height \(table.height)")

            var allScrolls: [UIScrollView] = []
            func visit(_ v: UIView) {
                if let s = v as? UIScrollView { allScrolls.append(s) }
                v.subviews.forEach(visit)
            }
            visit(window)
            // Exclude the outer vertical chat ScrollView (full hostWidth) to inspect only horizontal table scrollers.
            let innerScrolls = allScrolls.filter { $0.bounds.width < hostWidth - 1 }

            if let scroll = innerScrolls.first {
                #expect(scroll.bounds.width <= maxContentWidth + 1, "\(name) scroll viewport wider than box: \(scroll.bounds.width)")
                #expect(scroll.bounds.width > 100, "\(name) scroll viewport collapsed: \(scroll.bounds.width)")
                #expect(scroll.contentSize.width > scroll.bounds.width + 1, "\(name) scrolling table has no overflow content")
                #expect(abs(scroll.contentSize.height - scroll.bounds.height) <= 1, "\(name) scrolling table height clipped")
            } else {
                #expect(table.width <= maxContentWidth + 1, "\(name) fitting table exceeded box width \(maxContentWidth): \(table.width)")
            }
            window.isHidden = true
        }
    }

    /// Even when a table plan has zero columns, `FittedTableWidth` uses the offered width instead of collapsing to 1 pt.
    @Test func emptyColumnPlanPreservesOfferedWidth() throws {
        let empty = TablePlan(minimum: [], maximum: [], scrolls: false)
        let target = FittedTable.fittedWidth(for: empty, chrome: TablePlan.chrome(columns: 0))
        #expect(target == nil)

        var measuredBox: CGRect = .zero
        let pipeLess = "Component | Owner\n--- | ---\nParser | Core"
        let view = FittedTable.framed(
            FittedTableWidth(targetWidth: target) {
                Markdown(MarkdownContent(pipeLess))
                    .markdownTheme(.persona)
                    .environment(\.tableColumns, nil)
            }
        )
        .background(GeometryReader { proxy in
            Color.clear.onAppear { measuredBox = proxy.frame(in: .local) }
        })
        .frame(width: 320, alignment: .leading)

        let renderer = ImageRenderer(content: view)
        renderer.scale = 2
        let image = try #require(renderer.cgImage)
        #expect(CGFloat(image.width) / 2 >= 319, "framed fallback width collapsed to \(CGFloat(image.width) / 2) pt")
        #expect(CGFloat(image.height) / 2 > 40, "framed fallback height collapsed to \(CGFloat(image.height) / 2) pt")
        _ = measuredBox
    }

    /// Lifted selection (`ReplyTable.picture`) measures and renders pipe-less GFM tables with full column plans.
    @Test func replyTablePictureRendersPipeLessGFM() throws {
        let pipeLess = "Component | Owner | Status\n--- | :-: | ---:\nParser | Core | Ready\nPlanner | Layout | Active"
        let traits = UITraitCollection(traitsFrom: [
            UITraitCollection(displayScale: 2),
            UITraitCollection(userInterfaceStyle: .light),
        ])
        let image = try #require(ReplyTable.picture(pipeLess, width: 320, traits: traits))
        #expect(image.size.width > 120)
        #expect(image.size.width <= 321)
        #expect(image.size.height > 40)
    }

    /// Six-column scrolling table with long unspaced inline code paths keeps its scroll viewport within the reply box
    /// and retains full multi-line wrapped height without clipping vertically or overflowing cell columns.
    @Test func scrollingTableWithLongCodePathsStaysBoundedAndUnclippedVertically() async throws {
        let previous = FittedTable.recentWidth
        defer { FittedTable.recentWidth = previous }
        FittedTable.recentWidth = nil

        let markdown = CodeCopyMarkdown.linked("""
        | # | 任务 | 状态 | PR | 草稿路径 | 备注 |
        | --- | --- | --- | --- | --- | --- |
        | 1 | 修复表格 | 完成 | #44948 | `drafts/pr-example-44948-followup-format-check.md` | 已核对 |
        | 2 | 补回归 | 待审 | #44950 | `drafts/pr-alpha.md` / `drafts/pr-beta-validation-and-exempt.md` | 待合并 |
        """)

        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let hostWidth: CGFloat = 393
        let maxContentWidth = hostWidth - 32 - 2 * Theme.Space.l
        let drawn = Drawn()
        let row = Markdown(MarkdownContent(markdown))
            .markdownTheme(.persona)
            .markdownSoftBreakMode(.lineBreak)
            .environment(\.liftCopy, true)
            .frame(maxWidth: .infinity, alignment: .leading)
            .chatBoxed(Theme.ChatBox.persona, on: true)
            .backgroundPreferenceValue(LiftTables.self) { anchors in
                GeometryReader { proxy in
                    let rects = anchors.map { proxy[$0] }
                    Color.clear.onChange(of: rects, initial: true) { _, now in drawn.tables = now }
                }
            }
        let view = ScrollView {
            LazyVStack(alignment: .leading, spacing: 12) {
                row.flippedBack()
            }
        }
        .contentMargins(.horizontal, 16, for: .scrollContent)
        .flippedBack()
        .environment(\.dynamicTypeSize, .large)
        .frame(width: hostWidth, height: 852)

        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow()
        window.frame = CGRect(x: 0, y: 0, width: hostWidth, height: 852)
        window.windowLevel = .alert + 1
        window.rootViewController = UIHostingController(rootView: view)
        window.makeKeyAndVisible()
        defer { window.isHidden = true }

        var last: [CGRect] = [], steady = 0
        for _ in 0..<40 where steady < 4 {
            try await Task.sleep(for: .milliseconds(50))
            window.layoutIfNeeded()
            steady = drawn.tables == last && !drawn.tables.isEmpty ? steady + 1 : 0
            last = drawn.tables
        }

        let table = try #require(drawn.tables.first, "no scrolling code-path table laid out")
        #expect(table.height > 80, "wrapped code-path rows collapsed to height \(table.height)")

        var scrolls: [UIScrollView] = []
        func visit(_ v: UIView) {
            if let s = v as? UIScrollView, s.bounds.width < hostWidth - 1 { scrolls.append(s) }
            v.subviews.forEach(visit)
        }
        visit(window)
        let scroll = try #require(scrolls.first, "expected horizontal scroll view for 6-column code-path table")
        #expect(scroll.bounds.width <= maxContentWidth + 1)
        #expect(scroll.contentSize.width > scroll.bounds.width + 1)
        #expect(abs(scroll.contentSize.height - scroll.bounds.height) <= 1)

        // Render the full 6-column scrolling table grid at its exact scrolling `TablePlan` widths and verify that
        // neither a single long unspaced path nor a two-path cell in column 5 paints into adjacent column 6.
        let bodyFontSize = Theme.Level.body.size * ReplyMetrics.table * Theme.Font.scale
        let pathCases = [
            "`drafts/pr-example-44948-followup-format-check.md`",
            "`drafts/pr-alpha.md` / `drafts/pr-beta-validation-and-exempt.md`",
        ]
        for cell in pathCases {
            let longRow = CodeCopyMarkdown.linked("""
            | # | 任务 | 状态 | PR | 草稿路径 | 备注说明列 |
            | --- | --- | --- | --- | --- | --- |
            | 1 | 修复表格 | 完成 | #44948 | \(cell) |  |
            """)
            let shortRow = CodeCopyMarkdown.linked("""
            | # | 任务 | 状态 | PR | 草稿路径 | 备注说明列 |
            | --- | --- | --- | --- | --- | --- |
            | 1 | 修复表格 | 完成 | #44948 | `a.md` |  |
            """)
            let measured = MarkdownTableText.measure(MarkdownContent(longRow).renderMarkdown(), fontSize: bodyFontSize)
            let scrollPlan = TablePlan.fit(measured, width: maxContentWidth)
            #expect(scrollPlan.scrolls && scrollPlan.minimum.count == 6 && scrollPlan.minimum[4] == TablePlan.scrollCap)
            let totalWidth = scrollPlan.minimum.reduce(0, +) + TablePlan.chrome(columns: 6)

            func renderGrid(_ source: String) throws -> CGImage {
                let grid = Markdown(MarkdownContent(source))
                    .markdownBlockStyle(\.table) { config in
                        FittedTable.framed(FittedTable.drawn(config.label))
                            .environment(\.tableColumns, scrollPlan)
                            .environment(\.tableColumnAlignments, measured.alignments)
                    }
                    .markdownTheme(.persona)
                    .fixedSize(horizontal: false, vertical: true)
                    .environment(\.colorScheme, .light)
                    .environment(\.dynamicTypeSize, .large)
                let renderer = ImageRenderer(content: grid)
                renderer.proposedSize = ProposedViewSize(width: totalWidth, height: nil)
                renderer.scale = 2
                return try #require(renderer.cgImage)
            }

            let shortImage = try renderGrid(shortRow)
            let longImage = try renderGrid(longRow)
            #expect(longImage.height > shortImage.height, "scrolling column 5 should wrap onto multiple lines for \(cell)")

            var pixels = [UInt8](repeating: 0, count: longImage.width * longImage.height * 4)
            let context = try #require(CGContext(
                data: &pixels, width: longImage.width, height: longImage.height, bitsPerComponent: 8,
                bytesPerRow: longImage.width * 4, space: CGColorSpaceCreateDeviceRGB(),
                bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
            ))
            context.draw(longImage, in: CGRect(x: 0, y: 0, width: longImage.width, height: longImage.height))
            func alpha(x: Int, row: Int) -> UInt8 { pixels[(row * longImage.width + x) * 4 + 3] }

            let lastInkRow = try #require((0..<longImage.height).reversed().first { row in
                (0..<longImage.width).contains { alpha(x: $0, row: row) != 0 }
            })
            let bandBottom = max(0, lastInkRow - 6)
            let bandTop = max(0, bandBottom - max(longImage.height - shortImage.height, 16))

            let col5Origin = TablePlan.gridGap
                + (0..<4).reduce(CGFloat(0)) { $0 + scrollPlan.minimum[$1] + 2 * TablePlan.cellInset + TablePlan.gridGap }
                + TablePlan.cellInset
            let col5Left = Int(col5Origin * 2)
            let col5Right = min(longImage.width, Int((col5Origin + scrollPlan.minimum[4]) * 2))
            let col6Left = min(longImage.width, Int((col5Origin + scrollPlan.minimum[4] + TablePlan.cellInset + TablePlan.gridGap + 2) * 2))
            let col6Right = max(col6Left, longImage.width - 12)
            #expect(col6Right > col6Left + 20)

            var col5Ink = 0
            var col6Spill = 0
            for row in bandTop..<bandBottom {
                for x in col5Left..<col5Right where alpha(x: x, row: row) != 0 { col5Ink += 1 }
                for x in col6Left..<col6Right where alpha(x: x, row: row) != 0 { col6Spill += 1 }
            }
            #expect(col5Ink > 0, "expected wrapped code ink in scrolling column 5 for \(cell)")
            #expect(col6Spill == 0, "scrolling column 5 spilled \(col6Spill) pixels into adjacent column 6 for \(cell)")
        }
    }
}
