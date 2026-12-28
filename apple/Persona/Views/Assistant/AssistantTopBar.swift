import SwiftUI
import PersonaWire
#if os(iOS)
import PersonaModuleAPI
#endif

/// The listed row for a saved pick: exact IDs before the hub's folded aliases, without adding an "Other Model" row.
nonisolated func assistantModelOption(_ id: String?, in models: [AgentModelOption]) -> AgentModelOption? {
    guard let id else { return nil }
    return models.first { $0.id == id } ?? models.first { ($0.aliases ?? []).contains(id) }
}

#if os(iOS)
nonisolated enum AssistantSessionAction: String, CaseIterable, Identifiable {
    case switchModel = "switch-model"
    case compact
    case viewContext = "view-context"
    case interrupt
    case info
    case copyID = "copy-id"

    var id: String { rawValue }
    var accessibilityID: String { "assistant-session-\(rawValue)" }

    static func available(hasCompactionEndpoint: Bool, takesContextCommands: Bool, canInterrupt: Bool,
                          unlisted: Bool = false) -> [Self] {
        if unlisted { return [.info, .copyID] }
        return allCases.filter { action in
            switch action {
            case .compact: hasCompactionEndpoint || takesContextCommands
            case .viewContext: takesContextCommands
            case .interrupt: canInterrupt
            case .switchModel, .info, .copyID: true
            }
        }
    }
}
#endif

/// The Persona tab's top bar (docs/apple/ios.md「Persona top bar and sidebar」), floating over the conversation with a fog under it
/// instead of a solid bar: Chat History (the sidebar) on the left, Persona's face and name in the middle, New Chat on the right.
/// The large face opens the profile on iOS. Touch and hold to open conversation actions, also available from the
/// title menu when the avatar is the sidebar button. While the hub is out of reach
/// the name pill shows the spinner and Waiting for Network / Connecting… / Updating….
struct AssistantTopBar: View {
    @Environment(AppModel.self) private var model
    #if os(iOS)
    @Environment(\.replySpeechContext) private var replySpeechContext
    @State private var renaming: Session?
    #endif
    /// In the shell (docs/apple/ios.md「New shell」) the middle is the Assistant | Agents switch; its Assistant opens this bar's menu.
    @Environment(\.shell) private var shell
    /// The system's bars down the side (iPhone Duo): the shell's bar is the side rail there.
    @Environment(\.shellRailEdge) private var railEdge
    /// True while `DuoLeadingIconRail` is shown on the leading edge (Duo expanded portrait / collapsed regular width).
    @Environment(\.leadingIconRailShown) private var leadingRail
    /// The room beside the status bar the bar stands in (the open iPhone Duo upright, #7682); none elsewhere.
    @Environment(\.statusBarRow) private var statusRow
    /// The conversation on screen; nil on the new-conversation page.
    var key: SessionKey?
    /// The sidebar is a column beside the conversation (a wide display): the button shows or hides it.
    var sidebarIsColumn = false
    /// The column is out. On a phone's tabs (iPhone Duo open) its own button folds it, at its top, so this one is only
    /// there to bring it back (#2623).
    var sidebarShown = false
    /// The Sidebar layout (#6332): with its column folded away, the button carries how many Agents need the user (the
    /// sidebar is where they are); off elsewhere.
    var sidebarCounts = false
    /// The Sidebar layout on a phone (#6332): the face opens the drawer, the conversation's name is the middle
    /// (the compact capsule); off elsewhere.
    var drawerTitle = false
    /// The sidebar beside the page has New Chat at its foot (the Sidebar layout's column on the iPad and the open iPhone
    /// Duo, the iPad's Persona column): its one entry (#4206, the owner), so the page has none, the column out or away.
    /// A phone keeps this one.
    var newChatInSidebar = false
    var openSidebar: () -> Void
    var newConversation: () -> Void
    var openKnowledge: () -> Void
    var openProfile: () -> Void
    @State private var showInfo = false
    @State private var showDefaultPermissions = false
    @State private var showBackgroundActivity = false
    @State private var showLink = false
    @State private var launchers: [Launcher] = []
    /// Each launcher's /model list, fetched when the bar appears (the menu's model submenus).
    @State private var modelOptions: [String: [AgentModelOption]] = [:]
    /// Confirmation for the bar's own conversation commands.
    @State private var hint: String?
    /// The launcher whose "Other Model…" is open (#1644): a model ID typed by hand for the next message.
    @State private var typingFor: String?
    @State private var showModelSheet = false
    @State private var assistantModelPanel: AssistantModelPanelModel?
    @State private var showShare = false
    @State private var deleting = ConversationDeleteController()

    /// The bar's height below the status bar: what the conversation leaves free at its top so nothing hides under it.
    /// Sized tightly around the 48 pt floating two-line capsule to maximize visible transcript height.
    static let height: CGFloat = 58
    /// How far below the bar the fog fades out.
    static let fade: CGFloat = 44
    /// How far below the safe area's top the fog stays solid: just past the round buttons and the switch, so a line of
    /// text is hidden under the controls and starts fading right below them.
    static let fogSolid: CGFloat = height - Theme.Space.l
    /// What the page leaves free at its top for the bar: little while it is the side rail (iPhone Duo, `ShellSideRail`),
    /// where the column beside the content holds it.
    static func room(_ railEdge: HorizontalEdge?) -> CGFloat {
        #if os(iOS) || os(visionOS)
        return railEdge == nil ? height : Theme.Space.s
        #else
        return height
        #endif
    }
    /// How far below the status bar the round buttons start. The sidebar's header beside the bar in the split starts
    /// there too, with the same `circle` (AssistantSidebar `besideBar`), so the two rows line up.
    static let topInset = Theme.Space.xxs

    private var session: Session? { key.flatMap { model.session($0) } }
    private var machineID: String { model.assistantMachineID(key) }
    private var canShare: Bool { key != nil && session?.unlisted != true && !model.isDemo }

    #if os(iOS)
    private var titleSheetOpen: Bool {
        showInfo || showDefaultPermissions || showBackgroundActivity || showLink ||
            typingFor != nil || showModelSheet || showShare || renaming != nil
    }

    private var shellPlacements: AppleShellPlacements {
        (key.map { model.link($0.group) } ?? model.hub)?.headerShellPlacements
            ?? AppleShellPlacements(scope: HubLink.placementScope)
    }

    private var usesPhoneChatHeader: Bool {
        shell?.phoneChats == true && !sidebarIsColumn && UIDevice.current.userInterfaceIdiom == .phone
    }

    private func headerVisibility(_ action: ConversationHeaderPlacement) -> UIPlacementVisibility? {
        // The trial has no separate New Chat shortcut. Move its existing action into More on this
        // compact header only. Do not write a new placement or bring back a hidden item.
        let placements = shellPlacements
        if action == .newChat, usesPhoneChatHeader, placements.effectiveHeaderVisibility(action) == .pinned {
            return .more
        }
        return placements.headerVisibility(action)
    }
    #endif

    private var showsNewChatShortcut: Bool {
        #if os(iOS)
        HubLink.placementScope != .iPhone || (headerVisibility(.newChat) ?? .pinned) == .pinned
        #else
        true
        #endif
    }

    private var showsKnowledgeShortcut: Bool {
        #if os(iOS)
        headerVisibility(.knowledge) == .pinned
        #else
        false
        #endif
    }

    @ViewBuilder private var knowledgeShortcut: some View {
        #if os(iOS)
        if showsKnowledgeShortcut {
            ShellCircleButton(symbol: Theme.Icon.knowledge, label: String(localized: "Knowledge"),
                              id: "assistant-top-knowledge", action: openKnowledge)
        }
        #endif
    }

    @ViewBuilder private var newChatShortcut: some View {
        if showsNewChatShortcut {
            ShellCircleButton(symbol: Theme.Icon.compose, label: String(localized: "New Chat [Quick Actions ea4b29]"),
                              id: "assistant-new", action: newConversation)
                .disabled(key == nil)
                .opacity(key == nil ? 0.4 : 1)
        }
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AssistantTopBar")
        #endif
        let stage0 = applyBarPrimarySheets(bar.stackSegment())
        let stage1 = applyBarSecondarySheets(stage0)
        return applyBarTasks(stage1)
    }

    @inline(never) private func applyBarPrimarySheets(_ base: AnyView) -> AnyView {
        base
            #if os(iOS)
            .onChange(of: titleSheetOpen, initial: true) { _, open in replySpeechContext?.titleSheetOpen = open }
            #endif
            // Session Info is a sheet, like the Agents chat's (SessionInfoSheet).
            .sheet(isPresented: Binding(get: { showInfo && key != nil }, set: { showInfo = $0 })) {
                if let key {
                    SessionInfoSheet(key: key, session: session, assistant: true)
                        .presentationDetents([.medium, .large])
                        .presentationDragIndicator(.visible)
                }
            }
            .onChange(of: key) {
                showInfo = false
                showDefaultPermissions = false
                showBackgroundActivity = false
                showModelSheet = false
                assistantModelPanel = nil
                showShare = false
                deleting.dismissConfirmation()
            }
            .confirmPermanentDelete(deleting)
            .onChange(of: showModelSheet) { _, on in
                if on, let key, assistantModelPanel == nil {
                    let rule = AssistantModelChoice.defaultRule(
                        isMain: key == model.assistantMain,
                        supervisor: model.isBackgroundSupervisor(key.sessionID),
                        leader: model.assistantLeaders.contains(key.sessionID),
                        origin: session?.origin
                    )
                    assistantModelPanel = model.assistantModelPanel(
                        key: key,
                        machine: session?.executionMachineRef ?? key.machineRef,
                        defaultRule: rule
                    )
                }
            }
            .stackSegment()
    }

    @inline(never) private func applyBarSecondarySheets(_ base: AnyView) -> AnyView {
        base
            .sheet(isPresented: $showModelSheet, onDismiss: {
                assistantModelPanel?.cancelSwitch()
                assistantModelPanel = nil
            }) {
                if let assistantModelPanel, assistantModelPanel.key == key, session?.unlisted != true {
                    AssistantModelSheet(session: session, panel: assistantModelPanel)
                }
            }
            // A direction's permission sheet lives on the bar, not on a menu row that disappears as the menu closes.
            .sheet(isPresented: $showDefaultPermissions) {
                NavigationStack {
                    DefaultPermissionsView()
                        .pageToolbar { SheetClose { showDefaultPermissions = false } }
                }
            }
            .sheet(isPresented: Binding(get: { showBackgroundActivity && key == model.assistantMain },
                                        set: { showBackgroundActivity = $0 })) {
                if let key { BackgroundActivitySheet(key: key) }
            }
            // "Other Model…" (#1644): an ID typed by hand for the next message; the IDs typed before can be forgotten
            // there, so the submenus are read again when it closes.
            .sheet(isPresented: Binding(get: { typingFor != nil && key != nil && session?.unlisted != true }, set: { if !$0 { typingFor = nil } }),
                   onDismiss: { Task { await loadModelOptions() } }) {
                if let l = typingFor {
                    TypedModelSheet(machine: model.hubRef(machineID), launcher: l, purpose: "assistant", initial: typedPick(l),
                                    note: String(localized: "This chat uses it from the next message.")) { id in pick(l, model: id) }
                }
            }
            .sheet(isPresented: Binding(get: { showShare && canShare }, set: { showShare = $0 })) {
                if let key {
                    AgentSharingSheet(
                        assistantKey: key,
                        session: session,
                        itemManager: model.assistantItemManagers[key]
                    )
                    .presentationDetents([.large])
                    .stackSegment()
                }
            }
            .stackSegment()
    }

    @inline(never) private func applyBarTasks(_ base: AnyView) -> AnyView {
        base
            #if DEBUG
            .task { // `-showInfo YES`: Session Info open, for screenshots (the Agents chat reads the same flag)
                if UserDefaults.standard.bool(forKey: "showInfo") { try? await Task.sleep(for: .seconds(2)); showInfo = true }
            }
            .task(id: key) { // `-openAssistantSharing YES`: open the assistant share sheet for screenshots
                guard UserDefaults.standard.bool(forKey: "openAssistantSharing"), key != nil, !model.isDemo else { return }
                try? await Task.sleep(for: .seconds(1))
                if key != nil, !Task.isCancelled { showShare = true }
            }
            #endif
            .task(id: "\(model.hubRef(machineID).path)|\(model.assistantLauncherRequestRevision)") {
                if let answer = try? await model.assistantLaunchers(model.hubRef(machineID)), !Task.isCancelled {
                    launchers = answer.launchers.filter(\.runsAssistant)
                }
                await loadModelOptions()
            }
            .stackSegment()
    }

    @ViewBuilder private var bar: some View {
        #if os(iOS)
        // Each branch is isolated in an `@inline(never)` `AnyView` segment so unoptimized Debug builds never
        // reserve stack slots for all branches simultaneously (`MainPagesStackTests`).
        if usesPhoneChatHeader {
            phoneChatRow()
        } else if shell?.tabBar == true {
            moshiBar(compact: true, drawerEntry: true, shellScaled: true)
        } else if shell != nil {
            shellBar.stackSegment()
        } else if drawerTitle {
            moshiBar(compact: true, drawerEntry: true, shellScaled: true)
        } else {
            classicBar.stackSegment()
        }
        #else
        if shell != nil { shellBar } else { classicBar }
        #endif
    }

    #if os(iOS)
    static func showsWorkingSubtitle(state: AgentState?, connection: ConnectionStatus.Phase) -> Bool {
        connection == .online && state == .working
    }

    @inline(never) private func phoneChatRow() -> AnyView {
        let link = model.connection.shown
        let side = Theme.PhoneChats.doneHeight
        return HStack(alignment: .top, spacing: Theme.Space.s) {
            moshiLeading(drawerEntry: true)
            HStack(alignment: .top, spacing: Theme.Space.s) {
                if key == nil || key == model.assistantMain {
                    PersonaAvatar(size: Theme.Size.iconL)
                        .frame(minHeight: side)
                        .allowsHitTesting(false)
                        .accessibilityHidden(true)
                }
                VStack(alignment: .leading, spacing: Theme.Space.flush) {
                    Text(name)
                        .font(Theme.Font.bodyStrong)
                        .lineLimit(1)
                        .truncationMode(.tail)
                        .accessibilityLabel(name)
                        .accessibilityAddTraits(.isHeader)
                        .accessibilityIdentifier("persona-avatar")
                    if link != .online {
                        let status = ConnectionLabel(phase: link, compact: true)
                            .padding(.top, Theme.Space.xxs)
                        if shell?.phoneEditorOpen == true || shell?.drawer.isOut == true {
                            status
                        } else {
                            status.titleSaysLink()
                        }
                    } else if Self.showsWorkingSubtitle(state: session?.state, connection: link) {
                        AssistantWorkingSubtitle(key: key, connection: link)
                    }
                }
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, minHeight: side, alignment: .leading)
            }
            .foregroundStyle(.primary)
            .textSelection(.disabled)
            .shellTopBarScaled()
            moshiTrailing(compact: true)
        }
        .padding(.horizontal, Theme.Space.l)
        .frame(height: Self.height, alignment: .top)
        .barScreenshotBanner(name: ownName)
        .background(alignment: .top) { BarFog(solid: Self.fogSolid, fade: Self.fade) }
        .renameSessionAlert($renaming)
        .onChange(of: key) { renaming = nil }
        .modifier(PhoneHeaderVisibility())
        .stackSegment()
    }

    /// Unified full-width floating two-line Liquid Glass capsule top bar across both expanded regular screens
    /// (iPhone Duo unfolded & iPad) and compact outer single-screen displays.
    nonisolated static func usesMoshiBar(sidebarIsColumn: Bool) -> Bool {
        _ = sidebarIsColumn
        return true
    }

    /// Builds the compact second-line metadata string inside the Persona top bar capsule
    /// (e.g. `Working… · Mac mini · 89%`), using a pure context percentage and omitting the composer's model name.
    nonisolated static func regularSubtitle(
        state: AgentState?,
        machineName: String?,
        contextPercent: String?
    ) -> String {
        ConversationTopBarSubtitle.assistant(
            state: state,
            machineName: machineName,
            contextPercent: contextPercent
        )
    }
    #endif

    private var sidebarFace: some View {
        ShellPersonaButton(id: "assistant-sidebar-button", action: openSidebar, history: shell?.phoneChats == true)
            #if os(iOS)
            .contextMenu {
                if let key { sessionActions(key) }
            }
            .accessibilityHint(key == nil ? "" : String(localized: "Touch and hold for conversation actions."))
            #endif
    }

    /// ChatGPT's top bar: the persona's face (the drawer; a mark while the inbox has something for the user), the
    /// switch, New Chat.
    @ViewBuilder private var shellBar: some View {
        #if os(iOS) || os(visionOS)
        if let railEdge { shellRail(railEdge) } else { shellRow }
        #else
        shellRow
        #endif
    }

    #if os(iOS) || os(visionOS)
    /// The shell's bar as the side rail (iPhone Duo): the face and New Chat, then the switch at the foot of the column.
    private func shellRail(_ edge: HorizontalEdge) -> some View {
        @Bindable var model = model
        let link = model.connection.shown
        return ShellSideRail(edge: edge) {
            sidebarFace
            knowledgeShortcut
            newChatShortcut
        } switcher: {
            ShellSwitch(tab: $model.selectedTab, axis: .vertical) {
                AssistantTopBarMenuView(bar: self, link: link)
            }
        }
        .shellTopBarScaled()
        .connectionDetails($showLink)
        .modifier(ShellBarAtRest(page: 0)) // ShellMovingBar stands in while the strip slides
    }
    #endif

    private var shellRow: some View {
        @Bindable var model = model
        let link = model.connection.shown
        return HStack(alignment: .top) {
            sidebarFace
            Spacer(minLength: Theme.Space.s)
            ShellSwitch(tab: $model.selectedTab) {
                AssistantTopBarMenuView(bar: self, link: link)
            }
                #if os(iOS)
                .overlay(alignment: .bottom) { AssistantWorkingSubtitle(key: key, connection: link) }
                #endif
            Spacer(minLength: Theme.Space.s)
            HStack(spacing: Theme.Space.s) {
                knowledgeShortcut
                newChatShortcut
            }
        }
        .shellTopBarScaled()
        .padding(.horizontal, Theme.Space.l)
        .padding(.top, Theme.Space.xxs)
        .frame(height: Self.height, alignment: .top)
        .barScreenshotBanner(name: ownName)
        .background(alignment: .top) { BarFog(solid: Self.fogSolid, fade: Self.fade) }
        .connectionDetails($showLink)
        .modifier(ShellBarAtRest(page: 0)) // ShellMovingBar stands in while the strip slides
    }

    @ViewBuilder private var classicBar: some View {
        #if os(iOS)
        if Self.usesMoshiBar(sidebarIsColumn: sidebarIsColumn) {
            moshiBar(compact: !sidebarIsColumn, drawerEntry: false, shellScaled: false)
        } else {
            compactClassicBar
        }
        #else
        compactClassicBar
        #endif
    }

    #if os(iOS)
    /// Unified full-width floating two-line Liquid Glass capsule top bar for Persona conversations on both expanded
    /// regular screens (Duo unfolded / iPad) and compact outer single-screen displays:
    /// - Uses shared `ConversationCapsuleTopBar` so Persona and Agent conversations have identical capsule chrome;
    /// - Keeps the center purely two lines (title / copy confirmation + subtitle) with no dropdown chevron, matching
    ///   `ChatView.agentCapsuleCenter()`;
    /// - Moves the conversation menu (`AssistantTopBarMenuView`: Share, Knowledge, Details, Copy, Connection Details…)
    ///   to the trailing circular `•••` button aligned with `ChatView.agentCapsuleTrailing(...)`;
    /// - Second line shows status, machine name, and pure context percentage (`89%`) without duplicating composer model.
    @inline(never) private func moshiBar(compact: Bool, drawerEntry: Bool, shellScaled: Bool) -> AnyView {
        let content = ConversationCapsuleTopBar(compact: compact) {
            moshiLeading(drawerEntry: drawerEntry)
        } center: {
            moshiCenter()
        } trailing: {
            moshiTrailing(compact: compact)
        }
        .animation(Theme.Motion.standard, value: hint)
        .task(id: hint) { await clearHint() }
        // Clear of the clock and battery where the bar shares their row (the open iPhone Duo upright, #7682).
        .padding(.leading, max(Theme.Space.m, statusRow.leading))
        .padding(.trailing, max(Theme.Space.m, statusRow.trailing))
        .padding(.top, Self.topInset)
        .frame(maxWidth: .infinity, minHeight: Self.height, alignment: .top)
        .barScreenshotBanner(name: ownName, beside: statusRow, opaqueBackdrop: true)
        .background(alignment: .top) {
            BarFog(solid: nil, fade: Theme.Space.l, opaqueSolid: true)
        }
        if shellScaled {
            return content.shellTopBarScaled().stackSegment()
        }
        return content.stackSegment()
    }

    @inline(never) private func moshiLeading(drawerEntry: Bool) -> AnyView {
        let sidebarButtonShown = !(sidebarCounts && sidebarIsColumn && sidebarShown) && !leadingRail
        if drawerEntry {
            return MoshiTopBarDrawerFace(key: key, machineID: machineID, openSidebar: openSidebar,
                                         history: usesPhoneChatHeader) {
                if let key { sessionActions(key) }
            }
            .stackSegment()
        }
        if sidebarButtonShown {
            return ConversationTopBarCircleButton(
                symbol: sidebarIsColumn ? Theme.Icon.sidebar : Theme.Icon.sidebarMenu,
                label: String(localized: "Chat History [Shell Components 60636b]"),
                id: "assistant-sidebar-button",
                size: Theme.Size.wellL,
                font: Theme.Font.bodyStrong
            ) {
                Haptics.tap()
                openSidebar()
            }
            .overlay(alignment: .topTrailing) { if sidebarCounts && !sidebarShown { SidebarWaitingBadge() } }
            .stackSegment()
        }
        return MoshiTopBarLeadingMark(key: key, machineID: machineID, showFace: !faceInColumn, openProfile: openProfile)
            .stackSegment()
    }

    @inline(never) private func moshiCenter() -> AnyView {
        let link = model.connection.shown
        let machineName = model.machine(model.hubRef(machineID))?.name
        return VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            HStack(spacing: Theme.Space.xs) {
                if let hint {
                    ThemedIcon(Theme.Icon.successFilled)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(Theme.positive)
                    Text(hint)
                        .font(Theme.Font.bodyStrong)
                        .foregroundStyle(Color.primary)
                        .lineLimit(1)
                } else {
                    Text(name)
                        .font(Theme.Font.bodyStrong)
                        .foregroundStyle(Color.primary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }
            }
            .accessibilityElement(children: .combine)
            .accessibilityLabel(link != .online ? String(localized: "\(name), \(ConnectionLabel.text(link, hubRestarting: model.hubUpdate?.restarting == true))") : name)
            .accessibilityIdentifier("persona-avatar")
            MoshiTopBarSubtitle(
                key: key,
                connection: link,
                machineName: machineName
            )
        }
        .fixedSize(horizontal: false, vertical: true)
        .frame(maxWidth: .infinity, alignment: .leading)
        .contentShape(.rect)
        .stackSegment()
    }

    @inline(never) private func moshiTrailing(compact: Bool) -> AnyView {
        let link = model.connection.shown
        let phone = usesPhoneChatHeader
        let trigger = Menu {
            if phone { AssistantTopBarMenuView(bar: self, link: link, presentation: .phone) }
            else { AssistantTopBarMenuView(bar: self, link: link) }
        } label: {
            if phone {
                ThemedIcon(Theme.Icon.more, fitted: true)
                    .foregroundStyle(Theme.primaryText)
                    .frame(width: Theme.Size.icon, height: Theme.Size.icon)
                    .frame(width: Theme.PhoneChats.doneHeight, height: Theme.PhoneChats.doneHeight)
                    .contentShape(.circle)
            } else {
                ConversationTopBarCircleLabel(symbol: Theme.Icon.more)
            }
        }
        if phone {
            return trigger
                .menuStyle(.button)
                .buttonStyle(.plain)
                .chromeSurface(in: Circle())
                .menuOrder(.fixed)
                .symbolRenderingMode(.monochrome)
                .accessibilityLabel("More Actions")
                .accessibilityIdentifier("assistant-chat-more")
                .connectionDetails($showLink)
                .id(key)
                .stackSegment()
        }
        return HStack(spacing: compact ? Theme.Space.xs : Theme.Space.s) {
            if showsKnowledgeShortcut {
                ConversationTopBarCircleButton(
                    symbol: Theme.Icon.knowledge,
                    label: String(localized: "Knowledge"),
                    id: "assistant-top-knowledge",
                    action: openKnowledge
                )
            }
            if !compact && key != nil {
                ConversationTopBarCircleButton(
                    symbol: Theme.Icon.info,
                    label: String(localized: "Session Info"),
                    id: "assistant-top-info"
                ) {
                    Haptics.tap()
                    showInfo = true
                }
            }
            if !newChatInSidebar && showsNewChatShortcut {
                ConversationTopBarCircleButton(
                    symbol: Theme.Icon.compose,
                    label: String(localized: "New Chat [Quick Actions ea4b29]"),
                    id: "assistant-new",
                    disabled: key == nil
                ) {
                    Haptics.tap()
                    newConversation()
                }
            }
            trigger.labelOnlyMenu()
                .accessibilityLabel("More")
                .accessibilityHint("Knowledge, details, copy directory and chat info")
                .accessibilityIdentifier("assistant-top-more")
                .connectionDetails($showLink)
        }
        .stackSegment()
    }
    #endif

    private var compactClassicBar: some View {
        // Beside the one sidebar's column (#4206) the column's own button folds it, at its top: this one only brings it
        // back, and is not there while the column is out. Left out, not faded: a glass button made see-through (or slid
        // away) while the split moved its columns left the page taking no touches at all on iPhone Duo open
        // (2026-11-10).
        let sidebarButtonShown = !(sidebarCounts && sidebarIsColumn && sidebarShown) && !leadingRail
        return HStack(alignment: .top) {
            if !sidebarButtonShown && newChatInSidebar {
                // Its room kept, empty, as New Chat's on the other side: the face stays in the middle.
                Color.clear.scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget).accessibilityHidden(true)
            }
            if sidebarButtonShown {
                GlassGroup {
                    Self.circle(sidebarIsColumn ? Theme.Icon.sidebar : Theme.Icon.sidebarMenu, label: String(localized: "Chat History [Shell Components 60636b]"), id: "assistant-sidebar-button") {
                        Haptics.tap()
                        openSidebar()
                    }
                }
                .overlay(alignment: .topTrailing) { if sidebarCounts && !sidebarShown { SidebarWaitingBadge() } }
                .transition(.identity)
            }
            Spacer(minLength: 8)
            if faceInColumn { namePill } else { face }
            Spacer(minLength: 8)
            if newChatInSidebar {
                if showsKnowledgeShortcut {
                    GlassGroup(spacing: Theme.Space.s) {
                        knowledgeShortcut
                    }
                } else {
                    // Its room kept, empty, so the face stays in the middle.
                    Color.clear.scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget).accessibilityHidden(true)
                }
            } else {
                GlassGroup(spacing: Theme.Space.s) {
                    HStack(spacing: Theme.Space.s) {
                        knowledgeShortcut
                        if showsNewChatShortcut {
                            Self.circle(Theme.Icon.compose, label: String(localized: "New Chat [Quick Actions ea4b29]"), id: "assistant-new") {
                                Haptics.tap()
                                newConversation()
                            }
                            .disabled(key == nil)
                        }
                    }
                }
            }
        }
        .padding(.leading, max(Theme.Space.l, statusRow.leading))
        .padding(.trailing, max(Theme.Space.l, statusRow.trailing))
        .padding(.top, Self.topInset)
        .frame(height: Self.height, alignment: .top)
        .barScreenshotBanner(name: ownName, beside: statusRow)
        .background(alignment: .top) {
            // Solid down to the bar's bottom edge, fading out below it (fading under the pill let the messages show
            // through the name).
            BarFog(solid: Self.fogSolid, fade: Self.fade)
        }
    }

    /// The bar's round icon button; also the sidebar header's search button when the sidebar is the split's column.
    static func circle(_ symbol: String, label: String, id: String, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            ThemedIcon(symbol)
                .font(Theme.Font.heading)
                .dynamicTypeSize(...DynamicTypeSize.xxLarge)
                .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                .contentShape(.circle)
        }
        .buttonStyle(.plain)
        .surface(interactive: true, in: .circle)
        .accessibilityLabel(label)
        .accessibilityIdentifier(id)
    }

    /// The sidebar column is out beside the page and its head draws the persona's face (the assistant switcher): the
    /// bar's middle is then the name pill alone, so the screen shows the face once (#9973). With the column folded the
    /// face comes back. Only where the column stands beside the page (the iPad, the open iPhone Duo).
    private var faceInColumn: Bool {
        #if os(iOS)
        sidebarIsColumn && sidebarShown && model.showsAssistantHeader
        #else
        false
        #endif
    }

    /// The name pill without the face (`faceInColumn`), as the phone's Sidebar layout bar draws it, with
    /// the face's menu: the hub picker with several hubs, Knowledge, Details, the copies, the launcher, Interrupt. A
    /// copy's confirmation shows in it for a moment, as on the Mac's bar.
    private var namePill: some View {
        let link = model.connection.shown
        return HStack(spacing: Theme.Space.flush) {
            Menu { menuItems(link) } label: {
                Self.pill {
                    if let hint {
                        ThemedIcon(Theme.Icon.successFilled).foregroundStyle(Theme.positive)
                        Text(hint).font(Theme.Font.bodyStrong).lineLimit(1)
                    } else if link != .online {
                        ConnectionLabel(phase: link, compact: true)
                    } else {
                        Text(name).font(Theme.Font.bodyStrong).lineLimit(1)
                        ThemedIcon(Theme.Icon.expand).font(Theme.Font.label).foregroundStyle(.secondary)
                    }
                }
            }
            .menuStyle(.button)
            .buttonStyle(.plain)
            .accessibilityLabel(link != .online ? String(localized: "\(name), \(ConnectionLabel.text(link, hubRestarting: model.hubUpdate?.restarting == true))") : name)
            .accessibilityHint("Knowledge, details, copy directory and chat info")
            .accessibilityIdentifier("persona-avatar")
            .connectionDetails($showLink)
            #if os(iOS)
            .overlay(alignment: .bottom) {
                if hint == nil { AssistantWorkingSubtitle(key: key, connection: link) }
            }
            #endif
        }
        .animation(Theme.Motion.standard, value: hint)
        .task(id: hint) { await clearHint() }
    }

    /// The capsule of a name pill: one line, a finger's height, at most 240 pt. `fillsRoom` (the phone's drawer bar):
    /// no cap, as wide as its name up to what the row offers it, the name truncated past that.
    static func pill<Content: View>(fillsRoom: Bool = false, @ViewBuilder _ content: () -> Content) -> some View {
        let capsule = HStack(spacing: Theme.Space.xs) { content() }
            .padding(.horizontal, Theme.Space.l)
            .scaledFrame(height: Theme.Size.tapTarget)
        return Group {
            if fillsRoom { capsule } else { capsule.scaledFrame(maxWidth: Theme.Size.box240).fixedSize() }
        }
        // Not the glass `surface`: inside a Menu's label it spreads over the whole label (the face's menu).
        .background(.regularMaterial, in: .capsule)
        .contentShape(.capsule)
    }

    /// The face over the name pill. A copy's confirmation covers the pill for a moment.
    private var face: some View {
        ZStack(alignment: .bottom) {
            menu
            if let hint { hintPill(hint) }
        }
        #if os(iOS)
        .overlay(alignment: .bottom) {
            if hint == nil { AssistantWorkingSubtitle(key: key, connection: model.connection.shown) }
        }
        #endif
        .animation(Theme.Motion.standard, value: hint)
        .task(id: hint) { await clearHint() }
    }

    /// A copy's confirmation, in a pill of its own.
    private func hintPill(_ hint: String) -> some View {
        HStack(spacing: Theme.Space.xs) {
            ThemedIcon(Theme.Icon.successFilled).foregroundStyle(Theme.positive)
            Text(hint).lineLimit(1)
        }
        .font(Theme.Font.labelStrong)
        .padding(.horizontal, Theme.Space.m)
        .scaledFrame(height: Theme.Size.icon)
        .fixedSize()
        .background(.regularMaterial, in: .capsule)
        .overlay(Capsule().strokeBorder(Color.primary.opacity(0.08), lineWidth: 0.5))
        .allowsHitTesting(false)
        .transition(.opacity)
    }

    /// A multi-line closure in the modifier chain slows the release build's type-check (docs/lessons/ios.md): a method instead.
    private func clearHint() async {
        guard hint != nil else { return }
        try? await Task.sleep(for: .seconds(3))
        hint = nil
    }

    /// The face owns the full menu in the classic layout. In the phone trial its secondary
    /// sections move to More, while the face and title remain plain, non-interactive content.
    @ViewBuilder private var menu: some View {
        let link = model.connection.shown
        #if os(iOS)
        let extras = usesPhoneChatHeader
        #else
        let extras = false
        #endif
        let options = Menu {
            AssistantTopBarMenuView(bar: self, link: link, presentation: extras ? .phoneExtras : .title)
        } label: {
            if extras { Label("More", systemImage: Theme.Icon.more) }
            else { faceLabel(link) }
        }
        if extras {
            options.accessibilityIdentifier("assistant-chat-extras")
        } else {
            Group {
                #if os(iOS)
                Button(action: openProfile) { faceLabel(link) }
                    .contextMenu { AssistantTopBarMenuView(bar: self, link: link, presentation: .avatar) }
                    .accessibilityHint("Opens the profile. Touch and hold for conversation actions.")
                #else
                options.menuStyle(.button)
                    .accessibilityHint("Knowledge, details, copy directory and chat info")
                #endif
            }
            .buttonStyle(.plain)
            .accessibilityLabel(link != .online ? String(localized: "\(name), \(ConnectionLabel.text(link, hubRestarting: model.hubUpdate?.restarting == true))") : name)
            .accessibilityIdentifier("persona-avatar")
            .connectionDetails($showLink)
        }
    }

    private func faceLabel(_ link: ConnectionStatus.Phase) -> some View {
        VStack(spacing: -7) {
            TopBarDot(key: key, machineID: machineID)
                .shadow(color: Theme.persona.opacity(0.3), radius: 8, y: 3)
            ZStack {
                if link != .online {
                    ConnectionLabel(phase: link, compact: true).transition(.opacity)
                } else {
                    Text(name).font(Theme.Font.labelStrong).lineLimit(1).transition(.opacity)
                }
            }
            .padding(.horizontal, Theme.Space.m)
            .scaledFrame(height: Theme.Size.icon)
            .scaledFrame(maxWidth: Theme.Size.box200)
            .fixedSize() // as wide as the name, at most 200
            // Not the glass `surface`: inside a Menu's label the glass spreads over the whole label (face included).
            .background(.regularMaterial, in: .capsule)
            .overlay(Capsule().strokeBorder(Color.primary.opacity(0.08), lineWidth: 0.5))
            .animation(Theme.Motion.standard, value: link)
            .opacity(hint == nil ? 1 : 0)
        }
        .contentShape(.rect)
    }

    /// The pill's name: the assistant's on the main conversation and the new-conversation page, a side conversation's
    /// title.
    private var name: String {
        let own = ownName
        guard let key, key != model.assistantMain else { return own }
        let t = session?.title ?? ""
        return t.isEmpty || t == "Claude Code" ? own : t
    }

    /// Whose page it is: the current assistant's name, as the sidebar's head says it (with one assistant too, #9973;
    /// the face stays the persona's, picked in Appearance); another assistant's conversation opened from elsewhere
    /// names its own.
    private var ownName: String { model.assistantTitleName(in: key) }

    /// The conversation's launcher (the next message uses it) or, on the new-conversation page, the default one.
    /// The model picked for the next message here, nil: the launcher's default.
    private var pickedModel: String? { key.flatMap { model.assistantModels[$0] } }

    private func modelID(_ m: AgentModelOption) -> String? { m.isDefault == true ? nil : m.id }

    /// One model of a launcher's submenu, checked when it is the next message's.
    private func modelButton(_ launcherName: String, _ m: AgentModelOption) -> some View {
        let listed = assistantModelOption(pickedModel, in: modelOptions[launcherName] ?? [])
        let chosen = launcherName == launcher && (pickedModel == nil ? modelID(m) == nil : listed?.id == m.id)
        return Button { pick(launcherName, model: m.isDefault == true ? nil : m.id) } label: {
            if chosen { Label(m.title, systemImage: Theme.Icon.done) } else { Text(m.title) }
        }
    }

    /// What the launcher menu is built from (see `.id(launcherMenuID)`): the pick, whether the hub keeps a typed ID, and
    /// every launcher's models.
    private var launcherMenuID: [String] {
        // Built in steps with explicit types: Xcode 26.0's Swift spent about 4 s inferring the one-expression version (#34374).
        let typedID: String = model.hubFeatures.contains(ModelID.feature) ? ModelID.feature : ""
        var id: [String] = [launcher, pickedModel ?? "", typedID]
        for l in launchers {
            id.append(l.name)
            for option: AgentModelOption in modelOptions[l.name] ?? [] {
                id.append(option.id)
                id.append(contentsOf: option.aliases ?? [])
            }
        }
        return id
    }

    /// The next message's model when it is one typed for `launcherName` that its list doesn't have: the field starts with it.
    private func typedPick(_ launcherName: String) -> String {
        guard launcherName == launcher, let p = pickedModel, assistantModelOption(p, in: modelOptions[launcherName] ?? []) == nil else { return "" }
        return p
    }

    /// The launcher's agent takes a model ID typed by hand (#1644): Claude Code or Codex.
    static func takesTypedModel(_ l: Launcher) -> Bool {
        guard l.baseURL != "(traex)" else { return false }
        return LauncherModels.takesTypedModel(agent: l.agent.flatMap { $0.isEmpty ? nil : $0 } ?? "claude")
    }

    /// The launcher's submenu ends with "Other Model…": its agent takes a typed ID and the hub keeps one for the next
    /// message (`typed_models`); an older hub dropped an unlisted pick without a word.
    static func offersTypedModel(_ l: Launcher, features: Set<String>) -> Bool {
        features.contains(ModelID.feature) && takesTypedModel(l)
    }

    /// Whether `launcher` can be sent directly as a per-message override on `session` without an explicit segment switch.
    nonisolated static func canPickDirectly(_ launcher: Launcher, for session: Session?) -> Bool {
        guard let session else { return true }
        if session.unlisted || AssistantModelChoice.switchNeeded(session: session, target: launcher) { return false }
        // This menu is for hubs that keep no pick, and those do not check another local Antigravity command either.
        if session.sourceInstanceID == "agy", AssistantModelChoice.sessionActualLauncher(session) != launcher.name { return false }
        return !AssistantModelChoice.isOtherEngine(
            sessionAgent: AssistantModelChoice.sessionEngine(session),
            launcherAgent: AssistantModelChoice.launcherEngine(launcher)
        )
    }

    private func pick(_ launcher: String, model picked: String?) {
        guard let key, model.latest(key)?.unlisted != true else { return }
        model.assistantLaunchers[key] = launcher
        model.assistantModels[key] = picked
        Haptics.tap()
        let what = picked == nil ? launcher : "\(launcher) · \(picked ?? "")"
        model.toast = Toast(String(localized: "Using \(what) from the next message"), style: .success)
    }

    /// What the conversation runs with no pick of its own: Main Chat the launcher in Settings › Assistant, another its own.
    private var defaultLauncher: String {
        if let key, key != model.assistantMain, let l = session?.launcher, !l.isEmpty { return l }
        return model.assistantConfig?.launcher ?? "claude"
    }

    private func pickDefault() {
        guard let key, model.latest(key)?.unlisted != true else { return }
        model.assistantLaunchers[key] = nil
        model.assistantModels[key] = nil
        Haptics.tap()
        model.toast = Toast(String(localized: "Using the default, \(defaultLauncher), from the next message"), style: .success)
    }

    /// Each launcher's /model list; a failure just leaves the submenu without entries.
    private func loadModelOptions() async {
        let machine = model.hubRef(machineID)
        guard let api = model.api(machine.group), !launchers.isEmpty, !Task.isCancelled else { return }
        await withTaskGroup(of: (String, [AgentModelOption]?).self) { group in
            for l in launchers {
                group.addTask { (l.name, try? await api.launcherModels(machine: machine.id, launcher: l.name, purpose: "assistant")) }
            }
            // An empty answer counts too (the last typed ID forgotten); a failed one keeps what was there.
            for await (name, options) in group {
                if let options, !Task.isCancelled { modelOptions[name] = options }
            }
        }
    }

    private var launcher: String { AssistantCopyText.launcher(key, in: model) }

    private var cwd: String { AssistantCopyText.cwd(key, in: model) }

    @ViewBuilder private func modelPickerMenu(_ key: SessionKey, title: String) -> some View {
        if model.keepsConversationModelPick(key.group) {
            Button { showModelSheet = true } label: {
                Label(title, systemImage: Theme.Icon.model)
            }
            .accessibilityIdentifier("assistantModel.openFromTopBar")
        } else {
            Menu {
                Section("From the Next Message, Use") {
                    // The conversation's own launcher (for Main Chat the one in Settings › Assistant): no pick of this chat's.
                    Button { pickDefault() } label: {
                        if model.assistantLaunchers[key] == nil, pickedModel == nil { Label("Default: \(defaultLauncher)", systemImage: Theme.Icon.done) }
                        else { Text("Default: \(defaultLauncher)") }
                    }
                    ForEach(launchers.filter { Self.canPickDirectly($0, for: session) }) { l in
                        Menu {
                            Button { pick(l.name, model: nil) } label: {
                                if l.name == launcher, pickedModel == nil { Label("Default Model", systemImage: Theme.Icon.done) } else { Text("Default Model") }
                            }
                            ForEach((modelOptions[l.name] ?? []).filter { $0.custom != true }) { m in
                                modelButton(l.name, m)
                            }
                            let typed = (modelOptions[l.name] ?? []).filter { $0.custom == true }
                            if !typed.isEmpty {
                                Section("Typed Before") { ForEach(typed) { m in modelButton(l.name, m) } }
                            }
                            if Self.offersTypedModel(l, features: model.hubFeatures) {
                                let picked = l.name == launcher ? pickedModel : nil
                                let other = picked.flatMap { p in assistantModelOption(p, in: modelOptions[l.name] ?? []) == nil ? p : nil }
                                Section {
                                    Button { typingFor = l.name } label: {
                                        // A typed pick that isn't listed (yet) is checked here, by its ID.
                                        if let other { Label { Text("Other Model…"); Text(other) } icon: { ThemedIcon(Theme.Icon.done) } }
                                        else { Label("Other Model…", systemImage: Theme.Icon.keyboard) }
                                    }
                                    .accessibilityIdentifier("assistant-model-other-\(l.name)")
                                }
                            }
                        } label: {
                            let title = [l.name, Fmt.model(l.model)].compactMap { $0 }.joined(separator: " · ")
                            // No "Just Once": the pick stays with this chat, from the next message on (#7513).
                            if l.name == launcher { Label(title, systemImage: Theme.Icon.done) } else { Text(title) }
                        }
                        // A nested menu keeps the items it was first built with: the list read after the bar
                        // came up, an ID typed or forgotten since, or another pick builds it again.
                        .id([launcher, pickedModel ?? ""] + (modelOptions[l.name] ?? []).map(\.id))
                    }
                }
            } label: { Label(title, systemImage: Theme.Icon.model) }
            // This one too keeps the items it was first built with (its launchers' submenus among them): built
            // again when a list comes in or changes, or a pick does.
            .id(launcherMenuID)
        }
    }

    #if os(iOS)
    private func availableSessionActions(_ key: SessionKey, includeCopyID: Bool) -> [AssistantSessionAction] {
        let current = session
        return AssistantSessionAction.available(
            hasCompactionEndpoint: model.canCompact(key),
            takesContextCommands: current?.isClaude == true && current?.canSend == true,
            canInterrupt: current?.status.isActive == true && current?.canInterrupt == true,
            unlisted: current?.unlisted == true
        ).filter { action in
            switch action {
            case .copyID: includeCopyID
            case .info: headerVisibility(.overview) != .hidden
            default: true
            }
        }
    }

    private func sessionActions(_ key: SessionKey, items: [AssistantSessionAction]? = nil) -> some View {
        ForEach(items ?? availableSessionActions(key, includeCopyID: true)) { action in
            sessionAction(action, key: key)
                .accessibilityIdentifier(action.accessibilityID)
        }
    }

    @ViewBuilder private func sessionAction(_ action: AssistantSessionAction, key: SessionKey) -> some View {
        switch action {
        case .switchModel:
            modelPickerMenu(key, title: String(localized: "Switch model"))
        case .compact:
            if model.canCompact(key) {
                CompactContextMenuItem(key: key)
            } else {
                contextCommand("/compact", title: "Compact context", icon: Theme.Icon.compactContext, key: key)
            }
        case .viewContext:
            contextCommand("/context", title: "View context", icon: Theme.Icon.context, key: key)
        case .interrupt:
            interruptMenuItem(key)
        case .info:
            sessionInfoMenuItem
        case .copyID:
            copySessionIDMenuItem(key)
        }
    }

    /// Claude's own context commands also work on hubs without the compaction endpoint.
    private func contextCommand(_ text: String, title: LocalizedStringKey, icon: String, key: SessionKey) -> some View {
        Button { Task { await model.send(key, text: text) } } label: {
            Label(title, systemImage: icon)
        }
        .disabled(!model.allowSend(key))
    }
    #endif

    private func interruptMenuItem(_ key: SessionKey) -> some View {
        Button { Task { await model.interrupt(key) } } label: {
            Label("Interrupt [Composer Buttons f9d193]", systemImage: Theme.Icon.interrupt)
        }
    }

    private var sessionInfoMenuItem: some View {
        Button { showInfo = true } label: {
            Label("Session Info", systemImage: Theme.Icon.info)
        }
    }

    private func copySessionIDMenuItem(_ key: SessionKey, icon: String = Theme.Icon.id) -> some View {
        Button { copy(key.sessionID, String(localized: "Session ID Copied")) } label: {
            Label(String(localized: "Copy Session ID [Assistant Sidebar f24fb3]"), systemImage: icon)
        }
    }

    private var showsShareInMenu: Bool {
        #if os(iOS)
        canShare && headerVisibility(.share) != .hidden
        #else
        canShare
        #endif
    }

    private var showsKnowledgeInMenu: Bool {
        #if os(iOS)
        headerVisibility(.knowledge) != .hidden
        #else
        true
        #endif
    }

    #if os(iOS)
    private var phoneChatHeading: some View {
        let title = name
        let short = title.prefix(16).prefix { !$0.isNewline }
        return Text(verbatim: short.endIndex == title.endIndex ? title : String(short) + "…")
            .lineLimit(1)
            .foregroundStyle(.secondary)
    }

    private func editablePhoneChat(_ row: Session?) -> Session? {
        guard let row, row.key == key, row.assistant == true, row.canSend == true, !row.unlisted,
              row.archived != true, row.deleted != true, !row.sessionID.isEmpty,
              row.key.group == model.hub?.group, let config = model.assistantConfig,
              row.key != model.assistantMain, row.sessionID != config.main,
              !model.isBackgroundSupervisor(row.sessionID),
              !row.isHealth || model.link(row.key.group)?.loadsHealth == true else { return nil }
        guard model.connection.shown == .online, model.hub?.hello.readOnly != true,
              !model.rostersKept.contains(row.key.group) else { return nil }
        let openedFor = model.assistantItemManagers[row.key]
        if let roster = model.managerRoster {
            guard let current = model.currentAssistant, current.online, !current.id.isEmpty,
                  current.id == (model.assistantManagerID ?? roster.defaultID),
                  current.id == (row.manager ?? roster.defaultID),
                  openedFor == nil || openedFor == current.id else { return nil }
        } else {
            guard model.managerRosterUnsupported.contains(row.key.group), model.assistantManagerID == nil,
                  row.manager == nil, openedFor == nil else { return nil }
        }
        return row
    }

    private func supportsPhonePin(_ id: String) -> Bool {
        model.conversationPinsSupported && (model.conversationPinsOrthogonal || !model.assistantLeaders.contains(id))
    }

    private func phoneCommandTarget(_ row: Session) -> (@MainActor () -> Session?)? {
        guard let hub = model.hub, let scope = model.phoneChats.scope, let shell,
              model.usesPhoneChats, shell.phoneChats, scope == model.phoneChatScope else { return nil }
        let generation = hub.live.generation
        let pinned = model.isConversationPinned(row.sessionID)
        let current: @MainActor () -> Session? = {
            guard model.hub === hub, hub.live.generation == generation, model.phoneChats.scope == scope,
                  model.phoneChatScope == scope, model.usesPhoneChats, shell.phoneChats, !shell.phoneEditorOpen,
                  !shell.isCoveringTab, !shell.drawer.isOut, shell.page == ShellState.index(for: .assistant),
                  model.assistantCurrent == row.key, !model.isDeletedConversation(row.key),
                  !model.isConversationPinPending(row.sessionID), model.isConversationPinned(row.sessionID) == pinned,
                  let latest = editablePhoneChat(model.latest(row.key)), latest.key == row.key,
                  latest.sourceInstanceID == row.sourceInstanceID, latest.sourceThreadID == row.sourceThreadID,
                  latest.startedAt == row.startedAt else { return nil }
            return latest
        }
        return current() == nil ? nil : current
    }

    @ViewBuilder private func phoneChatActions(_ key: SessionKey) -> some View {
        let editable = editablePhoneChat(session)
        let target = editable.flatMap { phoneCommandTarget($0) }
        if let row = editable, let target {
            if supportsPhonePin(row.sessionID) {
                let request = ConversationRoleMenuItems.PinRequest(wasPinned: model.isConversationPinned(row.sessionID)) {
                    guard let current = target(), supportsPhonePin(current.sessionID) else { return nil }
                    return current
                }
                ConversationRoleMenuItems(session: row, request: request).tint(Color.primary)
            }
            if row.canRename == true, headerVisibility(.rename) != .hidden {
                AssistantSidebar.row(for: .rename($renaming, current: {
                    guard headerVisibility(.rename) != .hidden, let latest = target(), latest.canRename else { return nil }
                    return latest
                }))
                .tint(Color.primary)
                .accessibilityIdentifier("assistant-chat-rename")
            }
        }
        copySessionIDMenuItem(key, icon: Theme.Icon.copy)
            .tint(Color.primary)
            .accessibilityIdentifier(AssistantSessionAction.copyID.accessibilityID)
        if let target {
            AssistantSidebar.row(for: .archive(model, role: .destructive, current: target))
                .foregroundStyle(Theme.danger)
                .tint(Theme.danger)
                .accessibilityIdentifier("assistant-chat-archive")
        }
    }
    #endif

    fileprivate enum MenuPresentation { case title, avatar, phone, phoneExtras }

    @ViewBuilder fileprivate func menuItems(_ link: ConnectionStatus.Phase, presentation: MenuPresentation = .title) -> some View {
        let shareAndDirectionItems = Group {
            if showsShareInMenu {
                Button { showShare = true } label: {
                    Label("Share conversation [Assistant Sharing]", systemImage: Theme.Icon.share)
                }
                .accessibilityIdentifier("assistant-share")
            }
            if session?.unlisted != true { DirectionPageMenuItem(key: key, showsPermissions: $showDefaultPermissions) }
        }
        #if os(iOS)
        let phone = presentation == .phone
        let newChat = Group {
            if HubLink.placementScope == .iPhone, headerVisibility(.newChat) == .more, phone || key != nil {
                Button(action: newConversation) {
                    Label("New Chat [Quick Actions ea4b29]", systemImage: Theme.Icon.compose)
                }
                .disabled(key == nil)
                .accessibilityIdentifier(phone ? "assistant-new" : "assistant-new-more")
            }
        }
        let commands = Group {
            if let key, phone || presentation == .title {
                let items = availableSessionActions(key, includeCopyID: !phone)
                if !items.isEmpty {
                    Menu { sessionActions(key, items: items) } label: {
                        Label("Conversation Actions", systemImage: Theme.Icon.quickCommands)
                    }
                    .accessibilityIdentifier("assistant-session-actions")
                }
            }
        }
        if phone {
            if headerVisibility(.newChat) == .more { Section { newChat }.tint(Color.primary) }
            if let key { Section { phoneChatActions(key) } header: { phoneChatHeading } }
            Section {
                shareAndDirectionItems
                commands
                menu
            } header: {
                if key == nil { phoneChatHeading }
            }
            .tint(Color.primary)
        }
        if presentation == .avatar, let key { Section { sessionActions(key) } }
        #endif
        if presentation != .phone {
            // Only this conversation's things: the hub is picked in the sidebar's assistant switcher, with its assistants (#12594).
            Section(menuTitle) {
                if presentation != .phoneExtras { shareAndDirectionItems }
                #if os(iOS)
                if let key, session?.unlisted != true, let store = model.existingChat(key), model.assistantLeaders.contains(key.sessionID),
                   model.features(key.group).contains(DirectionClearAction.feature) {
                    DirectionClearMenu(action: store.directionClear)
                }
                #endif
                // The Agent SDK could not run here (#2455): it says so, and why.
                if session?.runtimeFallback?.isEmpty == false,
                   let r = AssistantRuntime.status(runtime: session?.runtime, fallback: session?.runtimeFallback) {
                    Button { showInfo = true } label: { Label(r, systemImage: Theme.Icon.error) }
                        .accessibilityIdentifier("assistant-runtime-fallback")
                }
                if link != .online {
                    Button { showLink = true } label: { Label("Connection Details", systemImage: Theme.Icon.offline) }
                }
                #if os(iOS)
                if presentation != .phoneExtras { newChat }
                #endif
                if showsKnowledgeInMenu {
                    let knowledge = Button(action: openKnowledge) { Label("Knowledge", systemImage: Theme.Icon.knowledge) }
                    if presentation == .phoneExtras { knowledge.accessibilityIdentifier("assistant-top-knowledge") }
                    else { knowledge }
                }
                Button(action: openProfile) { Label("Details [Assistant Top Bar 1932da]", systemImage: Theme.Icon.person) }
                if key != nil, key == model.assistantMain {
                    #if os(iOS)
                    if UIDevice.current.userInterfaceIdiom == .phone { ReplySpeechMenuToggle() }
                    #endif
                    Button { showBackgroundActivity = true } label: {
                        Label("Background activity", systemImage: Theme.Icon.recent)
                    }
                    .accessibilityIdentifier("background-activity-menu")
                }
                ModuleViews(place: .chatMenu) // a Mac's live screen, whether or not the model is operating it (#1343)
                if let main = model.assistantMain, key != main {
                    Button {
                        withAnimation(Theme.Motion.standard) { model.assistantCurrent = main }
                        Haptics.tap()
                    } label: { Label("Back to Main Chat", systemImage: Theme.Icon.home) }
                }
            }
            if model.canClearMain(key) || model.canStartNewMain(key) {
                Section { MainConversationMenu(key: key, includeCompact: false) } // Clear context, New Main Chat… (#1762, #5100)
            }
            #if os(iOS)
            if key != nil, presentation == .title { Section { commands } }
            #else
            if let key {
                Section {
                    if session?.unlisted != true { modelPickerMenu(key, title: String(localized: "Launcher: \(launcher)")) }
                    if session?.status.isActive == true { interruptMenuItem(key) }
                }
            }
            #endif
            Section {
                Menu {
                    #if !os(iOS)
                    if key != nil { sessionInfoMenuItem }
                    CompactContextMenuItem(key: key)
                    #endif
                    Button { copy(cwd, String(localized: "Working Directory Copied")) } label: { Label("Copy Directory", systemImage: Theme.Icon.folder) }
                    Button { copy(infoText, String(localized: "Chat Info Copied")) } label: { Label("Copy Info", systemImage: Theme.Icon.copy) }
                    if let key {
                        #if !os(iOS)
                        copySessionIDMenuItem(key)
                        #endif
                        // What the chat last went through, structure only (ChatTrace): to paste into a report.
                        Button { copy(ChatTrace.shared.text(key), String(localized: "Diagnostics copied")) } label: { Label(String(localized: "Copy Diagnostics"), systemImage: Theme.Icon.diagnostics) }
                    }
                } label: {
                    Label("Developer [Assistant Top Bar]", systemImage: Theme.Icon.code)
                }
                .accessibilityIdentifier("assistant-developer-menu")
            }
            if let session, model.canDeleteAssistantConversation(session) {
                Section {
                    Button(role: .destructive) {
                        deleting.requestConfirmation(for: session, canDelete: true)
                    } label: {
                        Label(ConversationDeleteText.menuTitle, systemImage: Theme.Icon.delete)
                    }
                    .accessibilityIdentifier("assistant-delete-conversation")
                }
            }
        }
    }

    /// The menu's heading: which conversation, and what it runs on.
    private var menuTitle: String {
        let title = baseMenuTitle
        guard model.isMultiHub, let g = model.hub?.group else { return title }
        return title + " · " + model.groupName(g)
    }

    private var baseMenuTitle: String {
        guard let key else { return String(localized: "New chat · \(launcher)") }

        let title = name == ownName && key == model.assistantMain ? String(localized: "Main Chat") : name
        return [title, launcher, Fmt.model(pickedModel ?? session?.model)].compactMap { $0 }.joined(separator: " · ")
    }

    private var infoText: String { AssistantCopyText.info(key, in: model) }

    private func copy(_ text: String, _ done: String) {
        UIPasteboard.general.string = text
        Haptics.success()
        #if os(iOS)
        if shell != nil || drawerTitle {
            model.toast = Toast(done, style: .success)
            return
        }
        #endif
        hint = done
        AccessibilityNotification.Announcement(done).post()
    }
}

/// Concrete non-generic wrapper for `AssistantTopBar.menuItems(_:)` so `ShellSwitch<ChatMenu, WorkMenu>`
/// and `Menu` do not embed a 60-level nested `TupleView` generic type on the Debug stack (`MainPagesStackTests`).
private struct AssistantTopBarMenuView: View {
    let bar: AssistantTopBar
    let link: ConnectionStatus.Phase
    var presentation: AssistantTopBar.MenuPresentation = .title

    var body: some View {
        bar.menuItems(link, presentation: presentation)
    }
}

/// What Copy Info puts on the clipboard: enough for another agent (or the user at a terminal) to find this conversation.
/// The face's menu copies it, and on iPhone Duo open the main conversation's row (#2623).
nonisolated enum AssistantCopyText {
    /// The conversation's launcher (the next message uses it) or, with none (the new-conversation page), the default one.
    @MainActor static func launcher(_ key: SessionKey?, in model: AppModel) -> String {
        // The main conversation follows Settings › Assistant (the hub sends it there), side ones keep their own.
        if let key, key == model.assistantMain, let l = model.assistantLaunchers[key] ?? model.assistantConfig?.launcher { return l }
        if let key { return model.assistantLaunchers[key] ?? model.session(key)?.launcher ?? model.assistantConfig?.launcher ?? "claude" }
        return model.assistantConfig?.launcher ?? "claude"
    }

    /// Where the conversation runs.
    @MainActor static func cwd(_ key: SessionKey?, in model: AppModel) -> String {
        if let c = key.flatMap({ model.session($0) })?.cwd, !c.isEmpty { return c }
        if let c = model.assistantConfig?.cwd, !c.isEmpty { return c }
        return "~/.persona/assistant"
    }

    /// Copy Info's text for the conversation.
    @MainActor static func info(_ key: SessionKey?, in model: AppModel) -> String {
        let session = key.flatMap { model.session($0) }
        let machineID = model.assistantMachineID(key)
        return info(title: session.map { $0.title.isEmpty || $0.title == "Claude Code" ? nil : $0.title } ?? nil,
                    isMain: key != nil && key == model.assistantMain, sessionID: key?.sessionID,
                    machine: model.machine(model.hubRef(machineID))?.name, machineID: machineID, cwd: cwd(key, in: model),
                    launcher: launcher(key, in: model), model: Fmt.model(session?.model))
    }

    static func info(title: String?, isMain: Bool, sessionID: String?, machine: String?, machineID: String, cwd: String,
                     launcher: String, model: String?) -> String {
        var lines: [String] = []
        let name = [isMain ? String(localized: "Main Chat") : nil, title.map { String(localized: "「\($0)」", comment: "A chat title in quotes") }]
            .compactMap { $0 }.joined(separator: " ")
        lines.append(sessionID == nil ? String(localized: "Persona assistant (Claude on the hub)")
                     : name.isEmpty ? String(localized: "Persona assistant chat") : String(localized: "Persona assistant chat \(name)"))
        if let sessionID { lines.append(String(localized: "Session ID: \(sessionID)")) }
        let place = machine.map { $0 == machineID ? $0 : String(localized: "\($0) (\(machineID))") } ?? machineID
        lines.append(String(localized: "Machine: \(place)"))
        lines.append(String(localized: "Working directory: \(cwd)"))
        lines.append(model.map { String(localized: "Launcher: \(launcher) · Model: \($0)") } ?? String(localized: "Launcher: \(launcher)"))
        if let sessionID { lines.append(String(localized: "To continue on that machine: cd \(cwd) && claude --resume \(sessionID)")) }
        return lines.joined(separator: "\n")
    }
}

#if os(iOS)
/// Keep the title's space while another page or the expanded editor owns input and VoiceOver.
private struct PhoneHeaderVisibility: ViewModifier {
    @Environment(\.tabIsActive) private var inFront
    @Environment(\.shell) private var shell

    func body(content: Content) -> some View {
        let visible = inFront && shell?.phoneEditorOpen != true
        content.opacity(visible ? 1 : 0)
            .allowsHitTesting(visible)
            .accessibilityHidden(!visible)
    }
}

/// Isolated leading status/persona emblem inside the expanded Moshi-style top bar capsule (scoped observation, P5).
private struct MoshiTopBarLeadingMark: View {
    @Environment(AppModel.self) private var model
    @Environment(\.tabIsActive) private var inFront
    let key: SessionKey?
    let machineID: String
    let showFace: Bool
    let openProfile: () -> Void

    var body: some View {
        let state = model.personaState(key, machineID: machineID, inFront: inFront)
        if showFace {
            Button(action: openProfile) {
                PersonaDot(size: Theme.Size.wellL, state: state)
                    .contentShape(.circle)
            }
            .buttonStyle(.plain)
            .accessibilityLabel(String(localized: "Assistant Profile"))
        } else {
            ZStack {
                Circle()
                    .fill(dotColor(for: state).opacity(0.16))
                    .scaledFrame(width: Theme.Size.well, height: Theme.Size.well)
                if state == .working || state == .thinking {
                    WorkingArc(size: Theme.Size.well)
                    Circle()
                        .fill(StatusPalette.working.dot)
                        .frame(width: Theme.Size.dot, height: Theme.Size.dot)
                } else {
                    Circle()
                        .fill(dotColor(for: state))
                        .frame(width: Theme.Size.dot, height: Theme.Size.dot)
                }
            }
            .accessibilityHidden(true)
        }
    }

    private func dotColor(for state: PersonaState) -> Color {
        switch state {
        case .working, .thinking: StatusPalette.working.dot
        case .needsYou: StatusPalette.needsYou.dot
        case .offline: Theme.Hue.gray
        case .idle: Theme.positive
        }
    }
}

/// Compact persona face drawer trigger inside the compact capsule top bar (scoped observation, P5).
private struct MoshiTopBarDrawerFace<MenuContent: View>: View {
    @Environment(AppModel.self) private var model
    @Environment(\.tabIsActive) private var inFront
    let key: SessionKey?
    let machineID: String
    let openSidebar: () -> Void
    let history: Bool
    @ViewBuilder let menuContent: () -> MenuContent

    var body: some View {
        let trigger = Button {
            Haptics.tap()
            openSidebar()
        } label: {
            if history {
                HistoryMark(roomy: true)
                    .frame(width: Theme.PhoneChats.doneHeight, height: Theme.PhoneChats.doneHeight)
                    .contentShape(.circle)
            } else {
                PersonaDot(size: Theme.Size.wellL, state: model.personaState(key, machineID: machineID, inFront: inFront))
                    .contentShape(.circle)
            }
        }
        .buttonStyle(.plain)
        .accessibilityLabel(String(localized: "Chat History [Shell Components 60636b]"))
        .accessibilityIdentifier("assistant-sidebar-button")
        if history {
            let current = model.assistantCurrent
            let state = model.personaState(current, machineID: model.assistantMachineID(current))
            let inbox = ShellPersonaButton.showsInboxDot(InboxStore.shared)
            trigger
                .chromeSurface(in: Circle())
                .accessibilityValue([String(localized: "\(model.assistantShownName), \(state.title)"),
                                     inbox ? String(localized: "Something in the Inbox needs you") : nil]
                    .compactMap { $0 }.joined(separator: String(localized: ", ", comment: "List separator")))
                .accessibilityHint("Opens the sidebar")
        } else {
            trigger
                .contextMenu { menuContent() }
                .overlay(alignment: .topTrailing) { SidebarWaitingBadge() }
                .accessibilityHint(key == nil ? "" : String(localized: "Touch and hold for conversation actions."))
        }
    }
}

/// Isolated second-line metadata row inside the unified Persona top bar capsule (scoped observation, P5).
private struct MoshiTopBarSubtitle: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey?
    let connection: ConnectionStatus.Phase
    let machineName: String?

    var body: some View {
        let session = key.flatMap { model.session($0) }
        let state = session?.state
        let context = ContextUsage(session)
        let isWorking = AssistantTopBar.showsWorkingSubtitle(state: state, connection: connection)
        Group {
            if connection != .online {
                ConnectionLabel(phase: connection, compact: true)
            } else {
                let text = AssistantTopBar.regularSubtitle(
                    state: state,
                    machineName: machineName,
                    contextPercent: context?.percentLabel
                )
                if !text.isEmpty {
                    Text(text)
                        .font(Theme.Font.caption)
                        .monospacedDigit()
                        .foregroundStyle(
                            isWorking ? StatusPalette.working.text
                            : (context?.warns == true ? Theme.cautionText : Color.secondary)
                        )
                        .lineLimit(1)
                        .truncationMode(.tail)
                        .accessibilityIdentifier(isWorking ? "assistant-working-subtitle" : "assistant-top-subtitle")
                }
            }
        }
    }
}

/// The subtitle observes just this conversation. Its overlay keeps the title and bar in place as it fades.
private struct AssistantWorkingSubtitle: View {
    @Environment(AppModel.self) private var model
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    let key: SessionKey?
    let connection: ConnectionStatus.Phase

    var body: some View {
        let state = key.flatMap { model.session($0)?.state }
        let shown = AssistantTopBar.showsWorkingSubtitle(state: state, connection: connection)
        ZStack {
            if shown {
                Text("Working… [Assistant Top Bar]")
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .dynamicTypeSize(...DynamicTypeSize.large)
                    .fixedSize(horizontal: true, vertical: false)
                    .accessibilityIdentifier("assistant-working-subtitle")
                    .transition(.opacity)
            }
        }
        .padding(.top, Theme.Space.xxs)
        .alignmentGuide(.bottom) { $0[.top] }
        .allowsHitTesting(false)
        .animation(reduceMotion || connection != .online ? nil : Theme.Motion.standard, value: shown)
    }
}
#endif

/// The face in the bar, in its own view: what it shows reads the machines, the session and its last item, all of which
/// every hub push replaces; read in the bar itself, each push rebuilt the bar and its menu (an open menu with it).
private struct TopBarDot: View {
    @Environment(AppModel.self) private var model
    @Environment(\.tabIsActive) private var inFront
    let key: SessionKey?
    let machineID: String

    var body: some View {
        PersonaDot(size: Theme.Size.avatarL, state: model.personaState(key, machineID: machineID, inFront: inFront))
    }
}

extension AppModel {
    /// The machine Persona's conversation `key` runs on; on the new-conversation page (nil) the assistant's.
    func assistantMachineID(_ key: SessionKey?) -> String {
        key?.machineID ?? assistantConfig?.machineID ?? hubMachineID
    }

    /// What the persona's face shows for Persona's conversation `key` (docs/apple/persona.md「States」): Offline when the hub or
    /// Persona's machine is out of reach, Waiting for you when the conversation waits on the user, Thinking / Working while a turn
    /// runs (thinking until it writes or calls a tool), else Idle. Read only by the face's own view (`TopBarDot`,
    /// `ShellPersonaButton`): every hub push changes what it reads. `inFront`: the page's `tabIsActive`; behind another
    /// section (the Mac keeps the page, `MacPageStack`) the machine is read as it is now, not followed push by push.
    func personaState(_ key: SessionKey?, machineID: String, inFront: Bool = true) -> PersonaState {
        #if DEBUG
        // `-showPersonaState idle|thinking|working|needs_you|offline`: hold the face in one state (screenshots).
        if let s = UserDefaults.standard.string(forKey: "showPersonaState").flatMap(PersonaState.init(rawValue:)) { return s }
        #endif
        // Updating… is the hub answering again: not Offline.
        let isLinkOffline: Bool = switch connection.shown {
        case .waitingForNetwork, .connecting, .rejected, .appTooOld, .hubTooOld: true
        case .online, .updating: false
        }
        if isLinkOffline || machine(hubRef(machineID), inFront: inFront)?.online == false { return .offline }
        guard let key, let session = session(key) else { return .idle }
        if session.state == .needsYou || !interactions(for: key).isEmpty { return .needsYou }
        guard session.state == .working else { return .idle }
        if session.isBackgroundWorking { return .working }
        let last = chats[key]?.items.last
        return last == nil || last?.role == "user" || last?.kind == .thinking ? .thinking : .working
    }
}

/// `TopFog` behind a floating bar, as its background: from the top of the screen (under the status bar) down to `solid`
/// below the safe area's top, then fading out over `fade`, and across the whole width. On iPhone Duo's outer screen
/// the status bar stands at the side: a fog only as wide as the page stopped beside it, a hard edge (#283).
private extension View {
    /// What a screenshot shows of the bar (#9508):
    /// - On iPhone: keeps the real top bar untouched on screen and in captures, and overlays the compact
    ///   GitHub mark + `nwverse/persona` centered in the status-bar gap between time and battery in captures only.
    /// - On iPad (and other non-phone iOS): replaces the bar with the full-width assistant banner in captures.
    /// `beside`: what the bar keeps clear of the status bar in its row, the banner too (#7682).
    @ViewBuilder
    func barScreenshotBanner(name: String, beside: StatusBarRow = .none, opaqueBackdrop: Bool = false) -> some View {
        #if os(iOS)
        if ScreenshotBanner.usesPhoneStatusBarMark {
            phoneScreenshotStatusBarMark {
                if opaqueBackdrop {
                    Theme.pageBackground
                } else {
                    ZStack {
                        Theme.pageBackground
                        Rectangle().fill(.regularMaterial)
                        Theme.pageBackground.opacity(0.82)
                    }
                }
            }
        } else {
            screenshotBanner(solid: AssistantTopBar.fogSolid, fade: Theme.Space.m) {
                ZStack {
                    Theme.pageBackground
                    Rectangle().fill(.regularMaterial)
                    Theme.pageBackground.opacity(0.82)
                }
            } bannerBackdrop: {
                Theme.pageBackground
            } banner: {
                ScreenshotBannerContent(row: (AssistantTopBar.topInset, Theme.Size.tapTarget), name: name, beside: beside)
            }
        }
        #else
        self
        #endif
    }
}

struct BarFog: View {
    /// Solid height below the top safe area; `nil` covers the full height of the header it backs.
    var solid: CGFloat?
    var fade: CGFloat
    var opaqueSolid: Bool = false

    var body: some View {
        GeometryReader { g in
            let inset = g.safeAreaInsets
            let solidHeight = inset.top + max(solid ?? g.size.height, 0)
            TopFog(solidHeight: solidHeight, fadeHeight: fade, opaqueSolid: opaqueSolid)
                .frame(width: g.size.width + inset.leading + inset.trailing, height: solidHeight + fade)
                .offset(x: -inset.leading, y: -inset.top)
        }
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }
}

/// The fog under a floating bar: the page's own color, blurred, solid for `solidHeight` and then fading out over
/// `fadeHeight` (the content scrolls under it and shows through only below the bar). Both layers fade along an eased
/// curve, so the end of the solid part leaves no line across the text; the blur fades out over the first half only, so
/// a line half under the fog dims rather than shows a smeared copy of itself (#2909).
struct TopFog: View {
    var solidHeight: CGFloat
    var fadeHeight: CGFloat
    var opaqueSolid: Bool = false

    var body: some View {
        let total = max(solidHeight + fadeHeight, 1)
        let solid = solidHeight / total
        let fade = fadeHeight / total
        ZStack {
            if !opaqueSolid {
                Rectangle().fill(.regularMaterial)
                    .mask(Self.easedMask(from: solid, over: fade / 2))
            }
            Theme.pageBackground.opacity(opaqueSolid ? 1 : 0.82)
                .mask(Self.easedMask(from: solid, over: fade))
        }
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }

    /// Opaque down to `start`, then out to clear over `length` (unit points) along the eased curve the chat's footer fog
    /// shares (`EasedFade`).
    private static func easedMask(from start: CGFloat, over length: CGFloat) -> LinearGradient {
        LinearGradient(stops: EasedFade.stops(.black, from: start, over: length), startPoint: .top, endPoint: .bottom)
    }
}
