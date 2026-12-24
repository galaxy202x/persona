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

    /// Inline code in a cell is measured in the face and size it is drawn in (the theme's `.code`: monospaced, 0.94 of
    /// the cell's size), strong text semibold: an unbreakable code word is at least as wide measured as drawn. MarkdownUI
    /// multiplies the ems through and rounds once: at the smallest text size (cells at 12.32 pt) the code is 12 pt, where
    /// 0.94 of the rounded 12 pt was 11.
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
}
