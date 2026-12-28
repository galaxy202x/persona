import SwiftUI
#if canImport(PersonaNavigationSchedules)
import PersonaNavigationSchedules
#endif

/// The pages pinned to the Tab Bar layout's bar (#24480's third batch, docs/apple/ios.md "Tab Bar layout"): More's cards,
/// at most two of them on this phone, between Agents and More. The list itself is navigation's `tabs` (#24479), kept by
/// `SidebarNavigationController`: the hub's where it keeps them, the device's own where it does not. It is one list for
/// every device, so this phone shows from the front the pages it has and skips — never drops — the ones it does not.
@MainActor enum TabPins {
    /// How many pins the iPhone's bar shows.
    static let room = 2

    #if canImport(PersonaNavigationSchedules)
    private static var nav: SidebarNavigationController { .shared }

    /// The cards pinned and shown on this phone, in the list's order: the first `room` that `cards` has.
    static func shown(in cards: [MorePage.Card]) -> [MorePage.Card] {
        let byID = Dictionary(cards.map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })
        var seen = Set<String>()
        var result: [MorePage.Card] = []
        for page in nav.tabs.pages {
            guard result.count < room, let card = card(for: page, in: byID), seen.insert(card.id).inserted else { continue }
            result.append(card)
        }
        return result
    }

    /// Whether two saved pins name the same logical page: legacy `health` and extension `p:health/home` are one entry.
    private static func samePin(_ lhs: NavigationPageID, _ rhs: NavigationPageID) -> Bool {
        if lhs == rhs { return true }
        return (lhs == SidebarNavigationCatalog.health && rhs == SidebarNavigationCatalog.healthExtensionHome)
            || (lhs == SidebarNavigationCatalog.healthExtensionHome && rhs == SidebarNavigationCatalog.health)
    }

    /// Resolves saved Health pins in either legacy `health` or extension `p:health/home` form to the card on this phone.
    private static func card(for page: NavigationPageID, in byID: [String: MorePage.Card]) -> MorePage.Card? {
        if let card = byID[page.rawValue] { return card }
        let alternate: NavigationPageID?
        switch page {
        case SidebarNavigationCatalog.health: alternate = SidebarNavigationCatalog.healthExtensionHome
        case SidebarNavigationCatalog.healthExtensionHome: alternate = SidebarNavigationCatalog.health
        default: alternate = nil
        }
        return alternate.flatMap { byID[$0.rawValue] }
    }

    /// The keys of the pins this phone shows: what the strip makes slots for (`ShellState.setPins`).
    static func shownKeys(model: AppModel) -> [String] { shown(model: model).map(\.id) }

    /// The pinned cards this phone shows, from More's own list.
    static func shown(model: AppModel) -> [MorePage.Card] {
        let cards = MorePage.cards(model: model)
        return shown(in: cards.main + cards.away)
    }

    /// Pins `id` after the others. False when there is no room — both shown places taken, or the list at the hub's most —
    /// and the caller asks which pin it replaces instead.
    @discardableResult static func pin(_ id: String, model: AppModel) -> Bool {
        nav.loadOwnTabs()
        let page = NavigationPageID(rawValue: id)
        guard !nav.tabs.pages.contains(where: { samePin($0, page) }) else { return true }
        guard shown(model: model).count < room, let next = nav.tabs.pinning(page) else { return false }
        nav.setTabs(next, hubKeepsTabs: model.hubKeepsTabs)
        return true
    }

    static func unpin(_ id: String, model: AppModel) {
        let page = NavigationPageID(rawValue: id)
        let next = NavigationTabs(nav.tabs.pages.filter { !samePin($0, page) })
        nav.setTabs(next, hubKeepsTabs: model.hubKeepsTabs)
    }

    /// `new` where `old` was; every other page, the ones this phone cannot show included, stays where it was.
    static func replace(_ old: String, with new: String, model: AppModel) {
        let oldPage = NavigationPageID(rawValue: old)
        let newPage = NavigationPageID(rawValue: new)
        let pages = nav.tabs.pages
        if pages.contains(where: { samePin($0, oldPage) }) {
            var next: [NavigationPageID] = []
            var placed = false
            for page in pages {
                if !placed && samePin(page, oldPage) {
                    next.append(newPage)
                    placed = true
                } else if samePin(page, newPage) || samePin(page, oldPage) {
                    continue
                } else {
                    next.append(page)
                }
            }
            nav.setTabs(NavigationTabs(next), hubKeepsTabs: model.hubKeepsTabs)
        } else {
            guard !pages.contains(where: { samePin($0, newPage) }),
                  let next = nav.tabs.pinning(newPage) else { return }
            nav.setTabs(next, hubKeepsTabs: model.hubKeepsTabs)
        }
    }
    #else
    static func shown(in cards: [MorePage.Card]) -> [MorePage.Card] { [] }
    static func shown(model: AppModel) -> [MorePage.Card] { [] }
    static func shownKeys(model: AppModel) -> [String] { [] }
    @discardableResult static func pin(_ id: String, model: AppModel) -> Bool { false }
    static func unpin(_ id: String, model: AppModel) {}
    static func replace(_ old: String, with new: String, model: AppModel) {}
    #endif
}

/// A pinned page on the strip (#24480's third batch): the page a More card opens, drawn as a place's root — ☰ and no
/// Back, as the same page is when More opens it (`ShellPlaceRoot`) — with a stack of its own for what it opens. Drawn
/// over the strip like More (`ShellView.pinOverlay`), never inside it: a page of the stack drew under the UIKit Agents
/// list, whose rows took the taps (#24480).
struct PinnedPlace: View {
    let card: MorePage.Card
    @Environment(\.shell) private var shell
    @State private var path = NavigationPath()
    @StateObject private var accounts = InboxAccountState()

    var body: some View {
        NavigationStack(path: $path) {
            root
                .modifier(ShellPlaceRoot())
                .modifier(ShellDestinations(path: $path, enabled: true))
        }
        .onChange(of: path.count, initial: true) { _, depth in shell?.pinDepth = depth }
        // Choosing the pin again while a page it opened is in front goes back to its root, as More does.
        .onChange(of: shell?.pinBackToRoot ?? 0) { _, _ in path = NavigationPath() }
        .accessibilityIdentifier("pinned-place-" + card.id)
    }

    @ViewBuilder private var root: some View {
        switch card.target {
        case .shell, .space: EmptyView() // Home destinations and spaces use their real shell pages.
        case .messages: EmptyView() // Messages is placed through Conversation Layout.
        case .route(let route):
            ShellDestinations.place(route, path: $path, accounts: accounts)
        #if os(iOS) && canImport(PersonaNavigationSchedules)
        case .todos(let page):
            // A side of the split To-dos place (#24893): that side asked for, then the place, as a card opens it.
            ShellDestinations.place(.todos, path: $path, accounts: accounts)
                .onAppear { SidebarNavigationCatalog.openTodosSide(page) {} }
        #endif
        }
    }
}
