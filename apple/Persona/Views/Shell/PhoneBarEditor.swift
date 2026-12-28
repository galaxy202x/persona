#if os(iOS)
import SwiftUI

/// A projection of the existing navigation list, not a write to it. In particular, temporarily unavailable
/// extension pages and a fifth pin from a wider device never disappear when editing the four visible places.
nonisolated struct PhoneBarOrder: Equatable {
    static let capacity = 4
    private(set) var all: [String]
    let available: Set<String>
    let messages: Bool

    init(_ ordered: [String], available: Set<String>, messages: Bool) {
        self.available = available
        self.messages = messages
        var seen = Set<String>()
        all = ordered.filter { $0 != "assistant" && $0 != "more" && seen.insert($0).inserted }
        if messages, !visible.contains("messages") {
            all.removeAll { $0 == "messages" }
            all.insert("messages", at: 0)
        }
    }

    var visible: [String] {
        Array(all.lazy.filter { available.contains($0) }.prefix(Self.capacity))
    }

    func canMove(_ id: String) -> Bool {
        id != "assistant" && id != "more" && id != "messages" && available.contains(id)
    }

    /// Replace just the visible subsequence. Leave absent ids and the unshown tail in their original order.
    @discardableResult mutating func place(_ id: String, at index: Int?) -> Bool {
        guard canMove(id) else { return false }
        let before = visible
        var next = before.filter { $0 != id }
        if let index {
            guard next.count < Self.capacity else { return false }
            next.insert(id, at: min(next.count, max(0, index)))
        }
        guard before != next else { return false }
        var result: [String] = []
        var queue = next.makeIterator()
        for key in all {
            if before.contains(key) {
                if let replacement = queue.next() { result.append(replacement) }
            } else if key != id { result.append(key) }
        }
        result.append(contentsOf: queue)
        all = result
        return true
    }

    /// The HStack's padding and cap also define the drop coordinates, including on six-place strips.
    static func cellWidth(in strip: CGRect, count: Int) -> CGFloat {
        let share = (strip.width - 2 * Theme.Space.s) / CGFloat(count)
        return min(Theme.PhoneChats.tabWidth(for: count), max(Theme.Size.tapTarget, share))
    }

    static func slot(at point: CGPoint, strip: CGRect, others: Int, rtl: Bool) -> Int? {
        guard strip.width > 0, point.y >= strip.minY - Theme.PhoneChats.snapDistance,
              point.y <= strip.maxY + Theme.PhoneChats.snapDistance else { return nil }
        let width = cellWidth(in: strip, count: others + 3) // two fixed ends and the carried item
        let distance = (point.x - strip.midX) * (rtl ? -1 : 1)
        let center = CGFloat(others) / 2
        return min(others, max(0, Int((distance / width + center).rounded())))
    }
}

extension EnvironmentValues {
    @Entry var phoneBar: PhoneBarEditor?
}

@MainActor @Observable final class PhoneBarEditor {
    typealias Card = MorePage.Card
    struct Lift {
        let card: Card
        let fromBar: Bool
        let size: CGSize
        let frame: CGRect
        let contact: CGPoint
        let others: Int

        var center: CGPoint { CGPoint(x: frame.midX, y: frame.midY) }
    }
    nonisolated static let space = "phone-chat-places"
    @ObservationIgnored private(set) var catalog: PhoneBarCatalog?
    @ObservationIgnored private var byID: [String: Card] = [:]
    @ObservationIgnored private(set) var draft: PhoneBarOrder?
    @ObservationIgnored private lazy var anchors = NSMapTable<NSString, UIView>.strongToWeakObjects()
    @ObservationIgnored private weak var grid: UIView?
    @ObservationIgnored private weak var header: UIView?
    @ObservationIgnored private weak var footer: UIView?
    @ObservationIgnored var searchFocused = false
    @ObservationIgnored weak var host: UIView?
    /// Horizontal preview in logical slots. Only the lens reads it; the destination does not change until release.
    var preview: CGFloat?
    @ObservationIgnored var strip = CGRect.zero
    @ObservationIgnored var rtl = false
    @ObservationIgnored private var carried = false
    @ObservationIgnored private var liftedWhileEditing = false
    @ObservationIgnored private var sequence = 0
    var generation: Int { sequence }
    @ObservationIgnored private var motionDisabled = false
    private(set) var main: [Card] = []
    private(set) var away: [Card] = []
    private(set) var tabs: [Card] = []
    private(set) var pins: [Card] = []
    private(set) var editing = false
    private(set) var full = false
    private(set) var waiting = false
    private(set) var hasAgents = false
    private(set) var lift: Lift?
    private(set) var slot: Int?
    private(set) var point = CGPoint.zero
    private(set) var landing: CGPoint?
    var showingMenu: Bool { lift != nil && !editing && landing == nil }
    var query = "" { didSet { if query != oldValue { project() } } }
    var adjusting: Card?

    @ObservationIgnored private var watch = 0

    /// Observe only the supplied snapshot; a late callback cannot revive a stopped editor.
    func observeCatalog(_ read: @escaping @MainActor () -> PhoneBarCatalog?) {
        watch &+= 1
        let current = watch
        let next = withObservationTracking { read() } onChange: { [weak self] in
            Task { @MainActor in
                guard let self, self.watch == current else { return }
                self.observeCatalog(read)
            }
        }
        if let next, next != catalog { update(next) }
    }

    func stop() {
        watch &+= 1
        cancel()
    }

    func update(_ next: PhoneBarCatalog) {
        let switched = catalog?.scope != next.scope
        if switched || catalog?.initial != next.initial { reset() }
        catalog = next
        byID = Dictionary((next.main + next.away).map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })
        if switched { query = "" }
        project()
    }

    private func project() {
        guard let catalog else { return }
        let display = catalog.project(draft: draft, lift: lift, slot: slot, byID: byID, query: query)
        if full != display.full { full = display.full }
        if tabs != display.tabs { tabs = display.tabs }
        if hasAgents != display.hasAgents { hasAgents = display.hasAgents }
        if pins != display.pins { pins = display.pins }
        if waiting != display.waiting { waiting = display.waiting }
        if main != display.main { main = display.main }
        if away != display.away { away = display.away }
    }

    func edit() {
        guard !editing, let catalog else { return }
        Keyboard.dismiss()
        draft = catalog.initial
        editing = true
        query = ""
    }

    private func reset() {
        editing = false
        draft = nil
        adjusting = nil
        source = nil
        clearLift()
    }

    private func clearLift() {
        sequence &+= 1
        carried = false
        lift = nil
        slot = nil
        landing = nil
    }

    func cancel() { reset(); project() }

    func finishCommit(_ next: PhoneBarCatalog) {
        reset()
        update(next)
    }

    func canMove(_ card: Card) -> Bool { catalog?.initial.canMove(card.id) == true }

    /// A tab can still be under the finger on release after a reorder. Ignore that press's trailing
    /// Button action, but never consume a subsequent touch or an accessibility activation.
    @ObservationIgnored private var suppressActivation: String?
    func blocksActivation(of card: Card) -> Bool {
        lift != nil || suppressActivation == card.id
    }

    func choose(_ card: Card) {
        guard let draft, canMove(card), !blocksActivation(of: card) else { return }
        if draft.visible.contains(card.id) { adjusting = card }
        else { place(card, at: draft.visible.count) }
    }

    func canStep(_ card: Card, _ delta: Int) -> Bool {
        guard let order = draft?.visible, let index = order.firstIndex(of: card.id) else { return false }
        return order.indices.contains(index + delta)
    }

    func step(_ card: Card, _ delta: Int) {
        guard canStep(card, delta), let index = draft?.visible.firstIndex(of: card.id) else { return }
        place(card, at: index + delta)
    }

    func place(_ card: Card, at index: Int?) {
        guard draft?.place(card.id, at: index) == true else { return }
        Haptics.selection()
        project()
    }

    @ObservationIgnored private var source: Lift?

    func register(_ view: UIView, as role: PhoneBarAnchor.Role) {
        switch role {
        case .grid: grid = view
        case .header: header = view
        case .footer: footer = view
        case .card(let id, let inBar): anchors.setObject(view, forKey: ((inBar ? "bar:" : "grid:") + id) as NSString)
        }
    }

    private func frame(of card: Card, inBar: Bool) -> CGRect? {
        let name = (inBar ? "bar:" : "grid:") + card.id
        guard let host, let view = anchors.object(forKey: name as NSString), view.window === host.window else { return nil }
        return view.convert(view.bounds, to: host)
    }

    func prepare(at point: CGPoint, in host: UIView, tab: String? = nil) -> Bool {
        guard lift == nil else { return false }
        self.host = host
        suppressActivation = nil
        source = nil
        let fromBar = strip.contains(point)
        guard !searchFocused, query.isEmpty, adjusting == nil,
              fromBar ? (editing || tab != nil) : (tab == nil && (!editing || !full)) else { return false }
        if !fromBar {
            guard let grid, let header, let footer, grid.window === host.window,
                  header.window === host.window, footer.window === host.window,
                  grid.convert(grid.bounds, to: host).contains(point),
                  point.y > header.convert(header.bounds, to: host).maxY,
                  point.y < footer.convert(footer.bounds, to: host).minY else { return false }
        }
        for card in fromBar ? tabs : main + away where canMove(card) {
            if let tab, card.id != tab { continue }
            guard let rect = frame(of: card, inBar: fromBar), rect.contains(point) else { continue }
            let sample = (main.first ?? away.first).flatMap { frame(of: $0, inBar: false) }
            let width = (strip.width - Theme.PhoneChats.cardGap) / 2 - Theme.PhoneChats.inset
            let fallback = CGSize(width: max(Theme.Size.tapTarget, width), height: Theme.PhoneChats.cardHeight)
            source = Lift(card: card, fromBar: fromBar, size: fromBar ? sample?.size ?? fallback : rect.size,
                          frame: rect, contact: point, others: max(0, tabs.count - (fromBar ? 3 : 2)))
            return true
        }
        return false
    }

    func begin(at point: CGPoint, reduceMotion: Bool = false) {
        guard let source, canMove(source.card) else { return }
        self.source = nil
        motionDisabled = reduceMotion
        liftedWhileEditing = editing
        carried = false
        preview = nil
        lift = source
        self.point = source.center
        slot = (draft ?? catalog?.initial)?.visible.firstIndex(of: source.card.id)
        Haptics.tap()
    }

    func move(to finger: CGPoint) {
        guard let lift, landing == nil else { return }
        let dx = finger.x - lift.contact.x, dy = finger.y - lift.contact.y
        if !carried {
            guard hypot(dx, dy) > Theme.Space.s else { return }
            carried = true
            edit()
        }
        // Updating this coordinate invalidates only the floating face. Keep the grab point stable even
        // when a finger starts on the name rather than in the centre of a card.
        if lift.fromBar {
            point = CGPoint(x: finger.x, y: finger.y - Theme.PhoneChats.liftHeight)
        } else {
            point = CGPoint(x: lift.frame.midX + dx, y: lift.frame.midY + dy)
        }
        guard lift.fromBar || !full else { return }
        let next = PhoneBarOrder.slot(at: finger, strip: strip, others: lift.others, rtl: rtl)
        guard slot != next else { return }
        if let slot {
            let center = dockCenter(slot, others: lift.others)
            let half = PhoneBarOrder.cellWidth(in: strip, count: lift.others + 3) / 2
            if next == nil {
                guard finger.y < strip.minY - Theme.PhoneChats.snapDistance - Theme.PhoneChats.snapSlop || finger.y > strip.maxY else { return }
            } else if abs(finger.x - center.x) < half + Theme.PhoneChats.snapSlop { return }
        }
        slot = next
        Haptics.selection()
        project()
    }

    func dockCenter(_ slot: Int, others: Int) -> CGPoint {
        let width = PhoneBarOrder.cellWidth(in: strip, count: others + 3)
        let dx = (CGFloat(slot) - CGFloat(others) / 2) * width
        return CGPoint(x: strip.midX + (rtl ? -dx : dx), y: strip.midY - Theme.Space.xxs)
    }

    func end(cancelled: Bool) {
        guard let lift, landing == nil else { return }
        suppressActivation = lift.card.id
        DispatchQueue.main.async { [weak self] in self?.suppressActivation = nil }
        // A stationary long press leaves the menu in place. The same touch can instead go straight into a drag.
        if !cancelled && showingMenu { return }
        if !cancelled, carried {
            if let slot { draft?.place(lift.card.id, at: slot) }
            else if lift.fromBar && point.y + Theme.PhoneChats.liftHeight < strip.minY - Theme.PhoneChats.snapDistance {
                draft?.place(lift.card.id, at: nil)
            }
        }
        if !liftedWhileEditing && (cancelled || draft == catalog?.initial) {
            // A pickup that returned to its own slot (or its original grid) is not a new edit.
            editing = false
            draft = nil
        }
        let index = (draft ?? catalog?.initial)?.visible.firstIndex(of: lift.card.id)
        settle(lift, index: index)
    }

    func dismissMenu() {
        guard showingMenu, let lift else { return }
        settle(lift, index: slot)
    }

    func editFromMenu(pin: Bool) {
        guard showingMenu, let lift, !pin || !full else { return }
        edit()
        if pin {
            place(lift.card, at: lift.others)
            settle(lift, index: draft?.visible.firstIndex(of: lift.card.id))
        } else { settle(lift, index: nil) }
    }

    /// Keep exactly one face visible through the handoff. The draft is already final; the completion
    /// only uncovers the matching button, and cannot affect a later edit or a different owner.
    private func settle(_ item: Lift, index: Int?) {
        let current = sequence
        let target: CGPoint
        if let index { target = dockCenter(index, others: item.others) }
        else if let rect = frame(of: item.card, inBar: false) { target = CGPoint(x: rect.midX, y: rect.midY) }
        else { target = item.fromBar ? point : item.center }
        if motionDisabled {
            clearLift()
            project()
            return
        }
        withAnimation(Theme.Motion.state, completionCriteria: .removed) {
            slot = index
            landing = target
            project()
        } completion: { [weak self] in
            guard let self, sequence == current else { return }
            clearLift()
            project()
        }
    }
}

#endif
