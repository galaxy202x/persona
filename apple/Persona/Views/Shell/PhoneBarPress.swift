#if os(iOS)
import SwiftUI
import UIKit

/// The grid is inside a navigation controller and the drop target is outside it. SwiftUI owns the
/// gesture on their common ancestor, so removing a card during the drag never removes its recognizer.
struct PhoneBarPress: ViewModifier {
    let bar: PhoneBarEditor
    let active: Bool
    @Environment(\.accessibilityReduceMotion) private var reduced
    @Environment(\.accessibilityVoiceOverEnabled) private var voiceOver

    func body(content: Content) -> some View {
        let enabled = active && !voiceOver
        content
            .background { PhoneBarCoordinates(bar: bar) }
            .gesture(PhoneBarHold(bar: bar, active: enabled, reduced: reduced,
                                  duration: bar.editing ? Theme.PhoneChats.editHold : Theme.PhoneChats.hold))
            .onChange(of: enabled) { _, on in
                if !on { bar.end(cancelled: true) }
            }
            .onDisappear { bar.end(cancelled: true) }
    }
}

/// A passive coordinate reference shared with the tab strip's touch surface. The recognizer's
/// backing view can have different bounds from the area that includes the bottom allowance.
private struct PhoneBarCoordinates: UIViewRepresentable {
    let bar: PhoneBarEditor

    func makeUIView(context: Context) -> Host {
        let view = Host()
        view.isUserInteractionEnabled = false
        view.isAccessibilityElement = false
        return view
    }

    func updateUIView(_ view: Host, context: Context) {
        view.editor = bar
        bar.host = view
    }

    static func dismantleUIView(_ view: Host, coordinator: ()) { view.detach() }

    final class Host: UIView {
        weak var editor: PhoneBarEditor?

        override func didMoveToWindow() {
            super.didMoveToWindow()
            if window == nil { detach() }
            else { editor?.host = self }
        }

        func detach() {
            guard let editor, editor.host === self else { return }
            editor.host = nil
            editor.end(cancelled: true)
        }
    }
}

private struct PhoneBarHold: UIGestureRecognizerRepresentable {
    let bar: PhoneBarEditor
    let active: Bool
    let reduced: Bool
    let duration: TimeInterval

    final class Coordinator: NSObject, UIGestureRecognizerDelegate {
        weak var editor: PhoneBarEditor?
        weak var sourceHost: UIView?

        func gestureRecognizer(_ gesture: UIGestureRecognizer, shouldReceive touch: UITouch) -> Bool {
            guard gesture.isEnabled, let editor, let host = editor.host, let window = host.window,
                  window.rootViewController?.presentedViewController == nil,
                  let hit = touch.view, hit.window === window, gesture.state == .possible else { return false }
            // The scroll view extends under the controls. Text selection can start outside the text field itself.
            var ancestor: UIView? = hit
            while let view = ancestor {
                if view is UITextInput { return false }
                ancestor = view.superview
            }
            let point = touch.location(in: host)
            guard host.bounds.contains(point), editor.prepare(at: point, in: host) else { return false }
            sourceHost = host
            return true
        }

        func gestureRecognizer(_ gesture: UIGestureRecognizer, shouldRecognizeSimultaneouslyWith other: UIGestureRecognizer) -> Bool {
            // The lifted source will leave the grid. Do not wait for SwiftUI's Button press to end.
            !(other is UIPanGestureRecognizer)
        }
    }

    func makeCoordinator(converter: CoordinateSpaceConverter) -> Coordinator { Coordinator() }

    func makeUIGestureRecognizer(context: Context) -> UILongPressGestureRecognizer {
        let gesture = UILongPressGestureRecognizer()
        gesture.delegate = context.coordinator
        gesture.allowableMovement = Theme.Space.s
        gesture.cancelsTouchesInView = true
        updateUIGestureRecognizer(gesture, context: context)
        return gesture
    }

    func updateUIGestureRecognizer(_ gesture: UILongPressGestureRecognizer, context: Context) {
        context.coordinator.editor = bar
        if gesture.isEnabled != active { gesture.isEnabled = active }
        if gesture.state == .possible { gesture.minimumPressDuration = duration }
    }

    func handleUIGestureRecognizerAction(_ gesture: UILongPressGestureRecognizer, context: Context) {
        guard let host = context.coordinator.sourceHost, bar.host === host else { return }
        guard active, gesture.isEnabled, let window = host.window, gesture.view?.window === window else {
            context.coordinator.sourceHost = nil
            bar.end(cancelled: true)
            return
        }
        let point = gesture.location(in: host)
        switch gesture.state {
        case .began: bar.begin(at: point, reduceMotion: reduced)
        case .changed: bar.move(to: point)
        case .ended:
            context.coordinator.sourceHost = nil
            bar.move(to: point)
            bar.end(cancelled: false)
        case .cancelled, .failed:
            context.coordinator.sourceHost = nil
            bar.end(cancelled: true)
        default: break
        }
    }
}

/// This transparent touch surface lives only over the buttons, never on the window or over a page.
/// One contact owns the entire sweep or hold. In particular, passing another tab does not open it.
struct PhoneBarTouch: UIViewRepresentable {
    let bar: PhoneBarEditor
    let enabled: Bool
    let acceptsInput: () -> Bool
    let beginDrag: () -> Void
    let open: (MorePage.Card) -> Void
    @Environment(\.accessibilityReduceMotion) private var reduced
    @Environment(\.accessibilityVoiceOverEnabled) private var voiceOver

    func makeUIView(context: Context) -> Surface { Surface() }

    func updateUIView(_ view: Surface, context: Context) {
        view.owner = self
        let available = enabled && !voiceOver && (!bar.editing || view.holding)
        if view.isUserInteractionEnabled != available { view.isUserInteractionEnabled = available }
    }

    static func dismantleUIView(_ view: Surface, coordinator: ()) {
        view.finish(cancelled: true)
        view.owner = nil
    }

    final class Surface: UIView {
        var owner: PhoneBarTouch?
        private var origin: CGPoint?
        private var firstID: String?
        private var order: [String] = []
        private var hold: Task<Void, Never>?
        private(set) var holding = false
        private var sliding = false

        override func touchesBegan(_ touches: Set<UITouch>, with event: UIEvent?) {
            guard let owner, let touch = touches.first, !owner.bar.editing, owner.bar.lift == nil,
                  owner.enabled, owner.acceptsInput(), owner.bar.tabs.count > 1 else { return }
            let point = touch.location(in: self)
            order = owner.bar.tabs.map(\.id)
            let index = Int(place(at: point, rtl: owner.bar.rtl).rounded())
            let card = owner.bar.tabs[index]
            firstID = card.id
            origin = point
            owner.bar.preview = CGFloat(index)
            guard owner.bar.canMove(card) else { return }
            hold = Task { @MainActor [weak self] in
                do { try await Task.sleep(for: .seconds(Theme.PhoneChats.hold)) } catch { return }
                self?.pickUp()
            }
        }

        private func pickUp() {
            guard let owner, let origin, let firstID, owner.enabled, !owner.voiceOver, !sliding, owner.acceptsInput(),
                  let host = owner.bar.host, host.window === window, window != nil,
                  order == owner.bar.tabs.map(\.id) else { return }
            let point = convert(origin, to: host)
            guard owner.bar.prepare(at: point, in: host, tab: firstID) else { return }
            owner.bar.begin(at: point, reduceMotion: owner.reduced)
            holding = owner.bar.lift != nil
        }

        private func place(at point: CGPoint, rtl: Bool) -> CGFloat {
            let count = CGFloat(order.count)
            let x = rtl ? bounds.width - point.x : point.x
            return max(0, min(count - 1, x * count / max(bounds.width, 1) - 0.5))
        }

        override func touchesMoved(_ touches: Set<UITouch>, with event: UIEvent?) {
            guard let origin, let owner, let touch = touches.first else { return }
            guard owner.enabled, !owner.voiceOver, owner.acceptsInput() else { finish(cancelled: true); return }
            let point = touch.location(in: self)
            let dx = point.x - origin.x, dy = point.y - origin.y
            if holding {
                guard let host = owner.bar.host, owner.bar.lift?.card.id == firstID else { return }
                if !owner.bar.editing {
                    guard hypot(dx, dy) > Theme.Space.s else { return }
                    owner.beginDrag()
                }
                owner.bar.move(to: touch.location(in: host))
                return
            }
            guard order == owner.bar.tabs.map(\.id), !owner.bar.editing else { finish(cancelled: true); return }
            if !sliding {
                guard hypot(dx, dy) > Theme.Space.s else { return }
                hold?.cancel()
                guard abs(dx) > abs(dy) else { finish(cancelled: true); return }
                sliding = true
            }
            let slot = place(at: point, rtl: owner.bar.rtl)
            owner.bar.preview = owner.reduced ? slot.rounded() : slot
        }

        override func touchesEnded(_ touches: Set<UITouch>, with event: UIEvent?) {
            guard let point = touches.first?.location(in: self) else { finish(cancelled: true); return }
            finish(cancelled: !holding && !bounds.contains(point), at: point)
        }

        override func touchesCancelled(_ touches: Set<UITouch>, with event: UIEvent?) { finish(cancelled: true) }

        func finish(cancelled: Bool, at point: CGPoint = .zero) {
            hold?.cancel()
            hold = nil
            guard let owner, origin != nil else { return }
            origin = nil
            defer { firstID = nil; holding = false; sliding = false; order = [] }
            owner.bar.preview = nil
            if holding {
                if owner.bar.lift?.card.id == firstID {
                    owner.bar.end(cancelled: cancelled || !owner.enabled || owner.voiceOver || !owner.acceptsInput())
                }
                return
            }
            guard !cancelled, owner.enabled, !owner.voiceOver, !owner.bar.editing, owner.bar.lift == nil,
                  owner.acceptsInput(), order == owner.bar.tabs.map(\.id) else { return }
            let index = Int(place(at: point, rtl: owner.bar.rtl).rounded())
            let card = owner.bar.tabs[index]
            guard sliding || card.id == firstID else { return }
            Haptics.tap()
            owner.open(card)
        }
    }
}

/// A non-interactive anchor. Scrolling, safe areas and navigation presentations can all move it after layout.
struct PhoneBarAnchor: UIViewRepresentable {
    enum Role {
        case grid, header, footer
        case card(String, inBar: Bool)
    }

    let bar: PhoneBarEditor
    let role: Role

    init(bar: PhoneBarEditor, role: Role) {
        self.bar = bar
        self.role = role
    }

    init(bar: PhoneBarEditor, id: String, inBar: Bool) {
        self.init(bar: bar, role: id.isEmpty ? .grid : .card(id, inBar: inBar))
    }

    func makeUIView(context: Context) -> UIView {
        let view = UIView()
        view.isUserInteractionEnabled = false
        view.isAccessibilityElement = false
        return view
    }

    func updateUIView(_ view: UIView, context: Context) { bar.register(view, as: role) }
}
#endif
