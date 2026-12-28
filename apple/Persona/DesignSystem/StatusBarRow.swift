import SwiftUI
#if os(iOS)
import UIKit
#endif

/// Where a top bar the app draws itself stands when the status bar leaves room beside it (#7682, docs/apple/ios.md
/// "iPhone Duo"): on the open iPhone Duo upright the clock and the battery take only the trailing end of their row, and
/// the system's own bars share that row. Zero everywhere else: the bar is under the status bar, as it always was.
nonisolated struct StatusBarRow: Equatable, Sendable {
    /// How far the bar moves up from the safe area's top, and how much less the page leaves free for it.
    var lift: CGFloat = 0
    /// What the bar's content keeps clear at each end, from the page's edges.
    var leading: CGFloat = 0
    var trailing: CGFloat = 0

    static let none = StatusBarRow()

    /// From the system's own bar region: a row of `rowHeight`, starting `topInset` under the bar's top, centred where the
    /// system centres its bar. `none` unless that region is above the safe area's top, so a system that puts its bars
    /// under the status bar (every other iPhone, the iPad) moves nothing.
    static func fit(bar: CGRect, pageWidth: CGFloat, safeTop: CGFloat, rowHeight: CGFloat, topInset: CGFloat,
                    rightToLeft: Bool = false) -> StatusBarRow {
        guard !bar.isEmpty, bar.minX >= 0, bar.maxX <= pageWidth, bar.midY < safeTop else { return .none }
        let top = (bar.midY - rowHeight / 2 - topInset).rounded()
        guard top >= 0, top < safeTop else { return .none }
        let left = bar.minX, right = pageWidth - bar.maxX
        return StatusBarRow(lift: safeTop - top, leading: rightToLeft ? right : left, trailing: rightToLeft ? left : right)
    }
}

extension EnvironmentValues {
    /// Set by the page that draws the bar, for the bar and for what leaves it room.
    @Entry var statusBarRow = StatusBarRow.none
}

extension View {
    /// Measures the page's `StatusBarRow` while `enabled` and hands it down as `\.statusBarRow`. Always `none` before
    /// iOS 27.1 and when built with Xcode 26.
    func readsStatusBarRow(enabled: Bool) -> some View { modifier(StatusBarRowScope(enabled: enabled)) }
}

/// Moves a page's floating bar, and what hangs under it, up into the status bar's row. An offset, so the fog behind the
/// bar still measures the whole safe area and reaches the screen's top.
struct BesideStatusBar: ViewModifier {
    @Environment(\.statusBarRow) private var row
    func body(content: Content) -> some View { content.offset(y: -row.lift) }
}

/// The margins of a bar's row: clear of the status bar where they share a row, `least` elsewhere.
struct StatusBarRowMargins: ViewModifier {
    let least: CGFloat
    @Environment(\.statusBarRow) private var row
    func body(content: Content) -> some View {
        content.padding(.leading, max(least, row.leading)).padding(.trailing, max(least, row.trailing))
    }
}

/// The first of a bar's rows, at least as tall as the status bar's row is deep: the next one starts under the clock, never
/// beside it at the page's full width.
struct StatusBarRowHeight: ViewModifier {
    @Environment(\.statusBarRow) private var row
    func body(content: Content) -> some View { content.frame(minHeight: row.lift, alignment: .top) }
}

/// The room a conversation leaves under the bar besides the bar's own (`assistantTopExtra`), less what the bar moved up.
struct TopExtraBesideStatusBar: ViewModifier {
    let extra: CGFloat
    @Environment(\.statusBarRow) private var row
    func body(content: Content) -> some View { content.environment(\.assistantTopExtra, extra - row.lift) }
}

private struct StatusBarRowScope: ViewModifier {
    let enabled: Bool
    @State private var row = StatusBarRow.none

    func body(content: Content) -> some View {
        content
            .environment(\.statusBarRow, enabled ? row : .none)
            #if compiler(>=6.4) && os(iOS) // `UIView.LayoutRegion.bar` is in the iOS 27.1 SDK
            .background {
                if enabled, #available(iOS 27.1, *) {
                    StatusBarRowReader { if row != $0 { row = $0 } }
                        .ignoresSafeArea(.container, edges: .top)
                        .allowsHitTesting(false)
                        .accessibilityHidden(true)
                }
            }
            #endif
    }
}

#if compiler(>=6.4) && os(iOS)
/// A clear view behind the page, up to the screen's top, that asks UIKit where a bar goes on the page's top edge. Its own
/// frame does not depend on what it reports, so the measure cannot feed back into itself (docs/apple/performance.md, P7).
@available(iOS 27.1, *)
private struct StatusBarRowReader: UIViewRepresentable {
    let read: (StatusBarRow) -> Void

    func makeUIView(context: Context) -> Probe { Probe(read: read) }
    func updateUIView(_ view: Probe, context: Context) { view.read = read }

    final class Probe: UIView {
        var read: (StatusBarRow) -> Void
        private weak var page: UIView?
        private var guide: UILayoutGuide?

        init(read: @escaping (StatusBarRow) -> Void) {
            self.read = read
            super.init(frame: .zero)
            isUserInteractionEnabled = false
        }

        @available(*, unavailable) required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

        override func didMoveToWindow() {
            super.didMoveToWindow()
            setNeedsLayout()
        }

        override func layoutSubviews() {
            super.layoutSubviews()
            guard window != nil, let (page, guide) = pageGuide() else { return }
            read(.fit(bar: guide.layoutFrame, pageWidth: page.bounds.width, safeTop: page.safeAreaInsets.top,
                      rowHeight: Theme.Size.tapTarget, topInset: AssistantTopBar.topInset,
                      rightToLeft: page.effectiveUserInterfaceLayoutDirection == .rightToLeft))
        }

        /// The bar's region on the page's own view, its view controller's: SwiftUI gives a view it hosts no safe area, and
        /// the region read there ran on under the clock (measured on the open Duo, iOS 27.3). Apple's way to place a custom
        /// bar ("Adjusting bar behavior on iPhone Duo"): it stays clear of the status bar, in line with the system's bars.
        private func pageGuide() -> (UIView, UILayoutGuide)? {
            var next: UIResponder? = self
            while let responder = next, !(responder is UIViewController) { next = responder.next }
            guard let view = (next as? UIViewController)?.viewIfLoaded else { return nil }
            if let guide, page === view { return (view, guide) }
            // The edge's type is spelled out: `bar` is overloaded on it.
            let made = view.layoutGuide(for: .bar(onEdge: NSDirectionalRectEdge.top, extent: Theme.Size.tapTarget))
            page = view
            guide = made
            return (view, made)
        }
    }
}
#endif
