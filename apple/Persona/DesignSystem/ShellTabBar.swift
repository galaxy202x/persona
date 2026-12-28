import SwiftUI
#if os(iOS)
import PersonaModuleAPI
import PersonaNavigationSchedules
#endif
import PersonaWire

/// The phone's places in the Tab Bar layout (#24480, `NavigationLayout.tabs`): Assistant, Agents, Messages when it is
/// on, the pinned pages, then More. The system draws them (`ShellSystemTabs`, #26754): one list here, because the
/// drawer shows the same places over its chats and the two must not drift.
enum ShellTabBar {
    static func messagesPlacement(on model: AppModel) -> UIPlacementVisibility? {
        #if os(iOS)
        guard HubLink.placementScope == .iPhone else { return nil }
        return model.hub?.phoneTabShellPlacements.phoneTabs?.deviceVisibility(of: PhoneTabPlacement.messages)
        #else
        return nil
        #endif
    }

    static func showsMessages(on model: AppModel) -> Bool {
        messagesPlacement(on: model).map { $0 == .pinned } ?? MessagesPreference.shared.shows
    }

    enum Item: Hashable, CaseIterable {
        case agents, assistant, messages, more

        var choice: ShellTabChoice {
            switch self {
            case .assistant: .page(0)
            case .agents: .page(1)
            case .messages: .page(2)
            case .more: .more
            }
        }

        /// The places, in the owner's order (2026-12-08, #25980): Assistant, Agents, Messages while it is on, then
        /// More — the Persona conversation on the left and Agents beside it. Pinned pages go between Agents and More.
        static func places(messages: Bool) -> [Item] {
            messages ? [.assistant, .agents, .messages, .more] : [.assistant, .agents, .more]
        }
    }

    static func symbol(_ item: Item) -> String {
        switch item {
        case .agents: Theme.Icon.agents
        case .assistant: Theme.Icon.ai
        case .messages: Theme.Icon.messages
        case .more: Theme.Icon.more
        }
    }

    static func title(_ item: Item) -> String {
        switch item {
        case .agents: String(localized: "Agents")
        case .assistant: String(localized: "shell.assistant", defaultValue: "Assistant", comment: "The chat side of the top switch (72 pt wide)")
        case .messages: String(localized: "Messages [Quote Views 4da199]")
        case .more: String(localized: "shell.tabs.more", defaultValue: "More", comment: "The tab bar's last tab: every page, as the web's More")
        }
    }

    /// A place's stable name for accessibility identifiers (the drawer writes `shell-tab-<id>`, #24480).
    static func id(_ item: Item) -> String {
        switch item {
        case .agents: "agents"
        case .assistant: "assistant"
        case .messages: "messages"
        case .more: "more"
        }
    }
}

/// What the system tab bar has chosen (`ShellSystemTabs`): a page of the shell, a pin by key, or More.
enum ShellTabChoice: Hashable {
    case page(Int)
    case pin(String)
    case more

    /// What `shell` has in front.
    @MainActor init(_ shell: ShellState) {
        if shell.moreShown { self = .more } else if let pin = shell.pinShown { self = .pin(pin) } else { self = .page(shell.page) }
    }

    /// Puts it in front: the shell stays the one answer to what is in front (`ShellState.page`, docs/apple/shell.md).
    @MainActor func apply(to shell: ShellState) {
        switch self {
        case .page(let p): shell.select(p, animated: false)
        case .pin(let key): shell.showPin(key)
        case .more: shell.showMore()
        }
    }
}

/// The Tab Bar layout on an iPhone (#26754, the owner's decision of 2026-12-09): the system `TabView` and its tab bar —
/// Liquid Glass floating over the content on iOS 26 and later, minimised as a list scrolls down, the overflow the
/// system's — as the open iPhone Duo keeps it (#10362). The Assistant page is the app's front door, not just a chat, so
/// it keeps the bar with its floating composer standing over it (#27743, the owner, 2026-12-10): the places stay in
/// sight where the app opens, the bar shrinks while older messages are read, and the keyboard covers it while typing.
/// An Agent's chat pushed over Agents takes the bar away with the push (`hidesTabBarWhenShown`), so its composer stands
/// alone at the foot.
struct ShellSystemTabs: View {
    let shell: ShellState
    let showsMessages: Bool
    @Environment(AppModel.self) private var model

    var body: some View {
        let pins = TabPins.shown(model: model)
        TabView(selection: Binding(get: { ShellTabChoice(shell) }, set: { $0.apply(to: shell) })) {
            Tab(ShellTabBar.title(.assistant), systemImage: ShellTabBar.symbol(.assistant), value: ShellTabChoice.page(0)) {
                // The front door: the bar stays under its composer (#27743).
                AssistantView()
            }
            .badge(model.badges.assistant ?? 0)
            Tab(ShellTabBar.title(.agents), systemImage: ShellTabBar.symbol(.agents), value: ShellTabChoice.page(1)) {
                ChatsView()
            }
            .badge(model.agentsWaiting ?? 0)
            if showsMessages {
                Tab(ShellTabBar.title(.messages), systemImage: ShellTabBar.symbol(.messages), value: ShellTabChoice.page(2)) {
                    MessagesView()
                }
            }
            ForEach(pins) { card in
                Tab(card.title, systemImage: card.symbol, value: ShellTabChoice.pin(card.id)) {
                    PinnedPlace(card: card)
                }
                .badge(card.needs ? card.count : 0)
            }
            Tab(ShellTabBar.title(.more), systemImage: ShellTabBar.symbol(.more), value: ShellTabChoice.more) {
                MoreTab()
            }
            .badge(moreWaits ? Text("•") : nil)
        }
        .modifier(MinimizesOnScroll())
        // Which pins this phone shows, from the list and More's cards.
        .onChange(of: pins.map(\.id), initial: true) { _, keys in shell.setPins(keys) }
    }

    /// The dot on More: a page under it waits on the owner. Every card that draws a needs-you count is counted here,
    /// or the dot told the owner about the Inbox and said nothing about the to-dos waiting one tap away (#24865's
    /// review); `MorePage.card` is where a card's count is marked needs-you.
    private var moreWaits: Bool { InboxStore.shared.unreadCount > 0 || (model.todoNavigationCount ?? 0) > 0 }
}

/// The bar minimises as a list scrolls down (iOS 26 and later, the system's behaviour); earlier it stays as it is.
private struct MinimizesOnScroll: ViewModifier {
    func body(content: Content) -> some View {
        #if os(iOS)
        if #available(iOS 26.0, *) {
            content.tabBarMinimizeBehavior(.onScrollDown)
        } else {
            content
        }
        #else
        content
        #endif
    }
}

#if os(iOS)
// MARK: - Chats first: iPhone tab destinations, selection and drop targets

/// The same cards supply More and the bar. A change to a badge is not a change of edit scope.
struct PhoneBarCatalog: Equatable {
    typealias Card = MorePage.Card
    let scope: PhoneChatResume.Scope?
    let main: [Card]
    let away: [Card]
    let initial: PhoneBarOrder
    let assistant: Card
    let more: Card

    init(model: AppModel, showsMessages: Bool) {
        let nav = SidebarNavigationController.shared
        let source = MorePage.cards(model: model)
        let enabled = nav.effectiveSidebarEnabled(features: model.hubFeatures)
        let omitted = nav.snapshot.sidebarOmitted
        let cards = MorePage.visibleCards(
            main: source.main, away: source.away, omitting: omitted, enabling: enabled,
            healthExtensionBacked: SidebarNavigationCatalog.hasHealthExtensionHomeSlot(in: ExtensionSlots.shared.pages),
            arrangement: nav.confirmedArrangement
        )
        var pages: [Card] = []
        if SidebarNavigationCatalog.showsEntry("agents", omitting: omitted, enabling: enabled) {
            pages.append(Card(id: "agents", title: String(localized: "Agent"), symbol: Theme.Icon.terminal,
                              color: Theme.Hue.indigo, count: model.agentsWaiting ?? 0, needs: true, target: .shell(.agents)))
        }
        pages += cards.main
        if SpaceStore.shared.showsSidebar {
            for track in SpaceStore.shared.sidebar {
                pages.append(Card(id: "space:" + track.slug, title: track.name, symbol: SpaceIcon.symbol(of: track),
                                  color: Theme.Hue.purple, target: .space(track.slug)))
            }
            pages.append(Card(id: "new-space", title: String(localized: "New space"), symbol: Theme.Icon.add,
                              color: Theme.Hue.purple, target: .space(nil)))
        }
        if showsMessages || (ShellTabBar.messagesPlacement(on: model) == .more
            && SidebarNavigationCatalog.showsEntry("messages", omitting: omitted, enabling: enabled)) {
            pages.append(MorePage.messagesCard)
        }
        main = pages
        away = cards.away
        scope = model.phoneChats.scope
        var available = Set((pages + cards.away).map(\.id))
        available.remove("new-space")
        if !showsMessages { available.remove("messages") }
        // Saved Health pins may use either legacy `health` or extension `p:health/home`; show whichever card exists.
        let rawSaved = model.phoneChats.bar ?? nav.tabs.pages.map(\.rawValue)
        let saved = rawSaved.map { id -> String in
            if id == SidebarNavigationCatalog.healthExtensionHome.rawValue,
               available.contains(SidebarNavigationCatalog.health.rawValue) {
                return SidebarNavigationCatalog.health.rawValue
            }
            if id == SidebarNavigationCatalog.health.rawValue,
               available.contains(SidebarNavigationCatalog.healthExtensionHome.rawValue) {
                return SidebarNavigationCatalog.healthExtensionHome.rawValue
            }
            return id
        }
        initial = PhoneBarOrder(saved, available: available, messages: showsMessages)
        assistant = Card(id: "assistant", title: String(localized: "Chats"), symbol: Theme.Icon.conversation,
                         color: .primary, count: model.badges.assistant ?? 0, needs: true, target: .shell(.assistant))
        more = Card(id: "more", title: ShellTabBar.title(.more), symbol: Theme.Icon.topicGeneral,
                    color: .primary, target: .shell(.more))
    }
}

extension PhoneBarCatalog {
    struct Display {
        let main: [Card]
        let away: [Card]
        let tabs: [Card]
        let pins: [Card]
        let full: Bool
        let waiting: Bool
        let hasAgents: Bool
    }

    /// A drag shows the proposed order. The committed order still owns the real navigation stacks.
    func project(draft: PhoneBarOrder?, lift: PhoneBarEditor.Lift?, slot: Int?,
                 byID: [String: Card], query: String) -> Display {
        let order = draft ?? initial
        var visible = order.visible
        let full = visible.count == PhoneBarOrder.capacity
        if let lift {
            visible.removeAll { $0 == lift.card.id }
            if let slot { visible.insert(lift.card.id, at: min(slot, visible.count)) }
        }
        let middle = visible.compactMap { byID[$0] }
        var places = middle
        places.insert(assistant, at: 0)
        places.append(more)
        let pins = initial.visible.compactMap { byID[$0] }.filter { $0.pinStack }
        func remainder(_ cards: [Card]) -> [Card] { cards.filter { !visible.contains($0.id) } }
        let first = remainder(main), last = remainder(away)
        return Display(main: MorePage.matching(first, query), away: MorePage.matching(last, query),
                       tabs: places, pins: pins, full: full, waiting: (first + last).contains { $0.needs && $0.count > 0 },
                       hasAgents: visible.contains("agents"))
    }
}

extension MorePage.Card {
    var pinStack: Bool {
        switch target {
        case .shell, .messages, .space: false
        case .todos, .route: true
        }
    }

    var choice: ShellTabChoice {
        switch target {
        case .shell(let place): place.choice
        case .messages: .page(2)
        default: .pin(id)
        }
    }
}

extension PhoneBarEditor {
    func follow(_ model: AppModel) {
        observeCatalog { [weak model] in
            guard let model else { return nil }
            return PhoneBarCatalog(model: model, showsMessages: ShellTabBar.showsMessages(on: model))
        }
    }

    func confirm(in model: AppModel) {
        guard let draft, lift == nil else { cancel(); return }
        commit(draft, in: model)
    }

    /// The one-action menu outside edit mode shares Done's owner and freshness checks. It never
    /// saves an in-progress draft or sends an unrelated tab back to the root of its stack.
    func unpin(_ card: Card, in model: AppModel, shell: ShellState) {
        guard !editing, canMove(card), tabs.contains(where: { $0.id == card.id && $0.target == card.target }),
              var order = catalog?.initial, order.visible.contains(card.id),
              order.place(card.id, at: nil) else { return }
        let current = ShellTabChoice(shell) == card.choice
        guard commit(order, in: model) else { return }
        if current { shell.showMore() }
        Haptics.selection()
    }

    @discardableResult private func commit(_ order: PhoneBarOrder, in model: AppModel) -> Bool {
        let live = PhoneBarCatalog(model: model, showsMessages: ShellTabBar.showsMessages(on: model))
        guard let catalog, let scope = catalog.scope, scope == model.phoneChatScope,
              scope == live.scope, catalog.initial == live.initial else { cancel(); return false }
        if order != catalog.initial { model.phoneChats.saveBar(order.all, for: scope) }
        finishCommit(PhoneBarCatalog(model: model, showsMessages: ShellTabBar.showsMessages(on: model)))
        return true
    }
}

/// ShellState still owns the selected page and targeted routes. This bar is also the drop target: the system
/// tab bar cannot animate a placeholder under a lifted item, or display six places without a second More page.
struct PhoneChatTabs<Pages: View>: View {
    let shell: ShellState
    @ViewBuilder var pages: Pages
    @Environment(AppModel.self) private var model
    @Environment(\.scenePhase) private var phase
    @Environment(\.layoutDirection) private var direction
    @State private var bar = PhoneBarEditor()

    private var showsBar: Bool {
        // KeyboardState also sees the Settings sheet's keyboard. Removing the strip behind it
        // enlarges the grid's viewport and clamps the scroll offset at the bottom.
        let coveredGrid = shell.moreShown && shell.moreDepth == 0 && model.shellSettings
        guard coveredGrid || !KeyboardState.shared.isUp else { return false }
        if shell.moreShown { return true }
        if shell.pinShown != nil { return shell.pinDepth == 0 }
        return shell.atRoot
    }

    var body: some View {
        let visible = showsBar && !shell.phoneEditorOpen
        VStack(spacing: Theme.Space.flush) {
            pages
                .overlay {
                    if let id = shell.pinShown, let card = bar.pins.first(where: { $0.id == id }) {
                        PinnedPlace(card: card).id(card.id)
                    }
                }
                .frame(maxHeight: .infinity, alignment: .top)
            if visible {
                PhoneBarStrip(bar: bar, shell: shell)
            }
        }
        .accessibilityHidden(bar.showingMenu)
        .overlay {
            let presented = Binding(get: { bar.showingMenu }, set: { if !$0 { bar.dismissMenu() } })
            PhoneBarLift(bar: bar, menuPresented: presented) { item in
                PhoneBarMenu(bar: bar, shell: shell, item: item, menuPresented: presented)
            }
        }
        .coordinateSpace(name: PhoneBarEditor.space)
        .modifier(PhoneBarPress(bar: bar, active: shell.moreShown && shell.moreDepth == 0 && !shell.drawer.isOut
                                && !model.shellSettings && phase == .active))
        // Grow the entire coordinate space, including the UIKit host and the drop preview, not just the marks.
        .padding(.bottom, visible ? -Theme.PhoneChats.bottomAllowance(shell.drawer.screenBottom) : Theme.Space.flush)
        .environment(\.phoneBar, bar)
        .onChange(of: direction, initial: true) { bar.rtl = direction == .rightToLeft }
        .onAppear { bar.follow(model) }
        .onChange(of: bar.pins.map(\.id), initial: true) { _, keys in shell.setPins(keys) }
        .onChange(of: bar.editing || bar.showingMenu, initial: true) { _, busy in shell.editingBar = busy }
        .onChange(of: shell.moreShown && shell.moreDepth == 0 && !model.shellSettings) { _, atCards in
            if !atCards { bar.cancel() }
        }
        .onChange(of: shell.moreShown) { _, shown in if !shown { bar.query = "" } }
        .onChange(of: phase) { _, next in if next != .active { bar.cancel() } }
        .onDisappear { bar.stop(); shell.editingBar = false }
    }
}

private struct PhoneBarStrip: View {
    let bar: PhoneBarEditor
    let shell: ShellState
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.colorScheme) private var scheme
    @Environment(AppModel.self) private var model
    @Environment(\.scenePhase) private var phase

    private var active: ShellTabChoice {
        if !shell.isCoveringTab && shell.page == 1 && !bar.hasAgents { return .more }
        return ShellTabChoice(shell)
    }

    private func revealDropTarget() {
        if !shell.moreShown || shell.moreDepth != 0 { shell.showMore() }
    }

    private func open(_ card: MorePage.Card) {
        if bar.editing { bar.choose(card) }
        else if case .space(let slug) = card.target {
            shell.select(0, animated: false)
            shell.show(slug.map(ShellPage.space) ?? .newSpace)
        } else { shell.pick(card.choice) }
    }

    var body: some View {
        HStack(spacing: Theme.Space.flush) {
            ForEach(bar.tabs) { card in
                let chosen = card.choice == active && !bar.editing
                MoreCard(card: card, action: { open(card) }, style: .tab(selected: chosen))
                .frame(minWidth: Theme.Size.tapTarget, maxWidth: Theme.PhoneChats.tabWidth(for: bar.tabs.count))
                .accessibilityActions {
                    if !bar.editing, bar.canMove(card), bar.lift == nil {
                        let generation = bar.generation
                        MoreCard.unpinAction(returnToMore: true) {
                            guard bar.generation == generation, bar.lift == nil else { return }
                            bar.unpin(card, in: model, shell: shell)
                        }
                    }
                }
                .disabled(bar.editing && (!bar.canMove(card) || bar.lift?.card.id == card.id))
                .opacity(bar.lift?.card.id == card.id ? 0 : 1)
                .accessibilityHidden(bar.lift?.card.id == card.id)
                .transition(.identity)
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityAddTraits(.isTabBar)
        .accessibilityIdentifier("phone-bar")
        .background { PhoneBarTrack(bar: bar, selection: active) }
        .overlay {
            // A touch starts only in this strip. Buttons remain the keyboard and assistive-technology route.
            if !bar.editing || bar.lift?.fromBar == true {
                PhoneBarTouch(bar: bar, enabled: phase == .active && !model.shellSettings && !shell.drawer.isOut,
                              acceptsInput: { !shell.drawer.isOut && !shell.phoneEditorOpen && !model.shellSettings },
                              beginDrag: revealDropTarget, open: open)
                    .accessibilityHidden(true)
            }
        }
        .animation(reduceMotion ? nil : Theme.Motion.state, value: active)
        .animation(reduceMotion ? nil : Theme.Motion.state, value: bar.tabs.map(\.id))
        .frame(maxWidth: .infinity)
        .padding(.horizontal, Theme.Space.s)
        .padding(.bottom, Theme.Space.xs)
        .background((scheme == .light && StyleSpec.current.usesGlass ? Theme.PhoneChats.tabSurface : Theme.pageBackground)
            .ignoresSafeArea(.container, edges: .bottom))
        .onGeometryChange(for: CGRect.self, of: { $0.frame(in: .named(PhoneBarEditor.space)).integral }) { rect in
            if bar.strip != rect { bar.strip = rect }
        }
    }
}

private struct PhoneBarMenu: View {
    let bar: PhoneBarEditor
    let shell: ShellState
    let item: PhoneBarEditor.Lift
    @Binding var menuPresented: Bool
    @Environment(AppModel.self) private var model
    @Environment(\.accessibilityReduceTransparency) private var solid
    @Environment(\.colorScheme) private var scheme

    private func edit(pin: Bool, generation: Int) {
        guard generation == bar.generation, bar.showingMenu, bar.lift?.card.id == item.card.id,
              bar.canMove(item.card), !item.fromBar else { return }
        bar.editFromMenu(pin: pin)
    }

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: Theme.Radius.panel, style: .continuous)
        VStack(spacing: Theme.Space.flush) {
            if item.fromBar {
                if bar.canMove(item.card) {
                    let generation = bar.generation
                    MoreCard.unpinAction(returnToMore: true) {
                        guard generation == bar.generation, bar.showingMenu, bar.lift?.card.id == item.card.id else { return }
                        bar.unpin(item.card, in: model, shell: shell)
                    }
                    .accessibilityIdentifier("phone-bar-menu-unpin")
                }
            } else {
                let generation = bar.generation
                MoreCard.MoreReorder.menu { edit(pin: false, generation: generation) }
                    .accessibilityIdentifier("phone-bar-menu-reorder")
                Divider().padding(.horizontal, Theme.Space.l)
                MoreCard.pinAction { edit(pin: true, generation: generation) }
                    .disabled(bar.full)
                    .accessibilityIdentifier("phone-bar-menu-pin")
            }
        }
        .labelStyle(PhoneBarMenuRow())
        .buttonStyle(.plain)
        .padding(.vertical, Theme.Space.xs)
        .frame(maxWidth: .infinity)
        .background {
            if solid { shape.fill(Theme.PhoneChats.paper(scheme)) }
            else { shape.fill(.regularMaterial) }
        }
        .overlay { shape.strokeBorder(Theme.PhoneChats.edge(scheme), lineWidth: Theme.Size.hairline) }
        .accessibilityElement(children: .contain)
        .accessibilityLabel(bar.lift?.card.title ?? "")
        .accessibilityAddTraits(.isModal)
        .accessibilityAction(.escape) { menuPresented = false }
        .accessibilityAction(named: Text("Cancel")) { menuPresented = false }
    }
}
#endif
