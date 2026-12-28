#if os(iOS)
import SwiftUI
import UIKit

struct PhoneBarLift<Options: View>: View {
    let bar: PhoneBarEditor
    @Binding var menuPresented: Bool
    @ViewBuilder let menu: (PhoneBarEditor.Lift) -> Options
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.accessibilityReduceTransparency) private var solid
    @Environment(\.layoutDirection) private var direction
    @Environment(\.dynamicTypeSize) private var typeSize
    @State private var raised = false

    var body: some View {
        GeometryReader { proxy in
            if let lift = bar.lift {
                let shown = raised && menuPresented
                if menuPresented {
                    Button(role: .cancel) { menuPresented = false } label: {
                        Theme.PhoneChats.menuShade.opacity(shown ? 1 : 0).ignoresSafeArea()
                            .contentShape(.rect)
                    }
                    .buttonStyle(.plain).accessibilityLabel(String(localized: "Cancel"))
                    .accessibilityIdentifier("phone-bar-menu-dismiss")
                    .transition(.opacity)
                }
                liftedCard(lift, shown: shown)
                    .onAppear { withAnimation(reduceMotion ? nil : Theme.Motion.state) { raised = true } }
                    .onDisappear { raised = false }
                if menuPresented {
                    menu(lift)
                        .frame(width: menuWidth(in: proxy.size))
                        .environment(\.layoutDirection, direction)
                        .position(menuPosition(lift, in: proxy.size))
                        .opacity(shown ? 1 : 0)
                        .scaleEffect(shown || reduceMotion ? 1 : Theme.PhoneChats.dragOpacity,
                                     anchor: UnitPoint(x: lift.center.x / max(proxy.size.width, 1),
                                                       y: lift.center.y / max(proxy.size.height, 1)))
                        .transition(.opacity)
                }
            }
        }
        // UIKit supplies physical positions. Mirror the contents, never the coordinates a second time.
        .environment(\.layoutDirection, .leftToRight)
        .allowsHitTesting(menuPresented)
        .accessibilityHidden(!menuPresented)
        .accessibilityAction(.escape) { menuPresented = false }
    }

    private func liftedCard(_ item: PhoneBarEditor.Lift, shown: Bool) -> some View {
        let dock = bar.slot.map { bar.dockCenter($0, others: item.others) }
        let location = bar.landing ?? dock ?? bar.point
        let cell = PhoneBarOrder.cellWidth(in: bar.strip, count: item.others + 3)
        let tabMenu = item.fromBar && shown
        let width = min(tabMenu ? Theme.PhoneChats.raisedWidth : Theme.PhoneChats.pillWidth, cell - Theme.Space.xs)
        let dragged = !bar.showingMenu && bar.landing == nil && dock == nil
        return PhoneTileFace(card: item.card, shuffling: false, badge: MoreCard.badge(for: item.card), sourceSize: item.size,
                             dockWidth: dock == nil ? nil : width, raised: tabMenu)
            .environment(\.layoutDirection, direction)
            .scaleEffect(shown && !item.fromBar && !reduceMotion ? Theme.PhoneChats.liftScale : 1)
            .opacity(dragged && !solid ? Theme.PhoneChats.dragOpacity : 1)
            .position(location)
            .animation(reduceMotion ? nil : Theme.Motion.state, value: bar.slot)
            .animation(reduceMotion ? nil : Theme.Motion.state, value: bar.showingMenu)
            .allowsHitTesting(false)
            .accessibilityHidden(true)
    }

    private func menuWidth(in size: CGSize) -> CGFloat {
        min(max(0, size.width - Theme.PhoneChats.inset * 2), Theme.PhoneChats.menuWidth * max(1, Theme.sizeScale(typeSize)))
    }

    private func menuPosition(_ item: PhoneBarEditor.Lift, in size: CGSize) -> CGPoint {
        let inset = Theme.Space.s + menuWidth(in: size) / 2
        let x = min(size.width - inset, max(inset, item.center.x))
        let offset = item.frame.height * Theme.PhoneChats.liftScale / 2 + Theme.Space.s
        let rows: CGFloat = item.fromBar ? 1 : 2
        let half = rows * Theme.Size.tapTarget * max(1, Theme.sizeScale(typeSize)) / 2 + Theme.Space.s
        let below = item.center.y + offset + half
        let y = !item.fromBar && below + half < size.height ? below : item.center.y - offset - half
        return CGPoint(x: x, y: max(half, min(size.height - half, y)))
    }
}

/// Capture the actual unfiltered scroll view. Equal available heights alone do not mean the same
/// layout: the keyboard, bottom strip, header and content can each finish on a different frame.
@MainActor private struct PhoneGridFrame {
    let size: CGSize
    let content: CGSize
    let insets: UIEdgeInsets
    let offset: CGFloat

    init?(_ scroll: UIScrollView) {
        size = scroll.bounds.size
        content = scroll.contentSize
        insets = scroll.adjustedContentInset
        guard size.width > 0, size.height > insets.top + insets.bottom, content.height > 0 else { return nil }
        offset = max(0, scroll.contentOffset.y + insets.top)
    }

    var extent: CGFloat { max(0, content.height + insets.top + insets.bottom - size.height) }
    var atEnd: Bool { extent > Theme.Size.line && extent - offset < Theme.Size.line }

    func fits(_ other: Self) -> Bool {
        let tolerance = Theme.Size.line
        return abs(size.width - other.size.width) < tolerance && abs(size.height - other.size.height) < tolerance
            && abs(content.width - other.content.width) < tolerance && abs(content.height - other.content.height) < tolerance
            && abs(insets.top - other.insets.top) < tolerance && abs(insets.bottom - other.insets.bottom) < tolerance
    }
}

@MainActor final class PhoneGridBookmark {
    private var reading: PhoneGridFrame?
    private var held = false
    private var userScrolling = false
    private var browsing = false
    private var order: [String]?
    weak var scroll: UIScrollView?

    var initial: ScrollPosition {
        // The bottom of a keyboard-sized grid is not the bottom the reader left. Seed the
        // original content coordinate; resolve an end anchor only in the restored viewport.
        ScrollPosition(y: reading.map { min($0.offset, $0.extent) } ?? 0)
    }

    func show(_ tabs: [String]?) {
        browsing = tabs != nil
        guard let tabs else {
            userScrolling = false
            held = reading != nil
            return
        }
        // A committed change can legitimately shorten the grid. Compare with the last browsing
        // order, never with a drag placeholder or the draft that was just cancelled.
        if order != tabs { held = false; reading = nil }
        order = tabs
        geometryChanged()
    }

    func geometryChanged(phase: ScrollPhase? = nil) {
        guard browsing else { return }
        if phase == .interacting { userScrolling = true; held = false }
        defer { if phase == .idle { userScrolling = false } }
        guard let scroll, scroll.window != nil, let frame = PhoneGridFrame(scroll) else { return }
        // A final geometry sample can follow the drag's idle callback. Take it only in the same
        // layout. Do not hold an old offset against a subsequent accessibility scroll.
        if userScrolling || reading == nil || (!held && reading?.fits(frame) == true) {
            reading = frame
            return
        }
        guard held, let reading, reading.fits(frame), !scroll.isTracking, !scroll.isDragging, !scroll.isDecelerating else { return }
        held = false
        let target = reading.atEnd ? frame.extent : min(reading.offset, frame.extent)
        guard abs(target - frame.offset) >= Theme.Size.line else { return }
        // ScrollPosition can still contain the original target even after UIKit clamped the view.
        // Align the live offset, preserving x. An already aligned view never gets a write.
        scroll.setContentOffset(CGPoint(x: scroll.contentOffset.x, y: target - frame.insets.top), animated: false)
    }
}

/// A passive marker inside the browsing content only. Never borrow a scroll view from a different
/// page or replace SwiftUI's delegate; filtered results have no reference to the browsing viewport.
private struct PhoneGridMarker: UIViewRepresentable {
    let bookmark: PhoneGridBookmark

    func makeUIView(context: Context) -> Marker {
        let marker = Marker()
        marker.isUserInteractionEnabled = false
        marker.isAccessibilityElement = false
        marker.bookmark = bookmark
        return marker
    }

    func updateUIView(_ marker: Marker, context: Context) {}

    final class Marker: UIView {
        weak var bookmark: PhoneGridBookmark?

        override func didMoveToWindow() {
            super.didMoveToWindow()
            guard window != nil else { return }
            var ancestor = superview
            while let view = ancestor {
                if let scroll = view as? UIScrollView {
                    bookmark?.scroll = scroll
                    return
                }
                ancestor = view.superview
            }
        }
    }
}

/// Keep one grid, one set of transition sources and one set of press anchors. Only entering or
/// leaving nonempty results changes this child's identity, never the search field's focus host.
struct PhoneMoreScroll<Content: View>: View {
    @State private var position: ScrollPosition
    private let bookmark: PhoneGridBookmark
    private let filtered: Bool
    private let browsing: Bool
    private let content: Content

    init(bookmark: PhoneGridBookmark, filtered: Bool, browsing: Bool, @ViewBuilder content: () -> Content) {
        self.bookmark = bookmark
        self.filtered = filtered
        self.browsing = browsing
        _position = State(initialValue: filtered ? ScrollPosition(edge: .top) : bookmark.initial)
        self.content = content()
    }

    var body: some View {
        ScrollView {
            content.background {
                if !filtered { PhoneGridMarker(bookmark: bookmark) }
            }
        }
        .scrollPosition($position)
        .onScrollGeometryChange(for: ScrollGeometry.self) { $0 } action: { _, _ in
            if browsing { bookmark.geometryChanged() }
        }
        .onScrollPhaseChange { _, phase in
            if browsing { bookmark.geometryChanged(phase: phase) }
        }
    }
}

#endif
