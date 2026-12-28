#if os(iOS)
import BeautifulUI
import SwiftUI

/// Only the list and its immediate destinations in the Chats-first sheet. In particular, don't
/// restyle another use of a Settings row or a form pushed by one of these pages.
struct PhoneSettingsPage: ViewModifier {
    @Environment(\.shell) private var shell
    @Environment(\.colorScheme) private var scheme
    @ScaledMetric private var homeHeight = Theme.Size.box60
    @ScaledMetric private var detailHeight = Theme.Size.box58
    private let destination: SettingsPage?

    init(destination: SettingsPage? = nil) {
        self.destination = destination
    }

    private var applies: Bool {
        guard shell?.phoneChats == true else { return false }
        switch destination {
        case nil, .v2Category, .appearance, .agents, .assistant, .inboxTwin, .integrations, .models, .notifications, .about:
            return true
        default:
            return false
        }
    }

    func body(content: Content) -> some View {
        if applies {
            content
                .environment(\.phoneSettings, true)
                .navigationBarTitleDisplayMode(.inline)
                .listStyle(.insetGrouped)
                .listSectionSpacing(.custom(Theme.Space.section))
                .environment(\.defaultMinListRowHeight, max(Theme.Size.tapTarget, destination == nil ? homeHeight : detailHeight))
                .scrollContentBackground(.hidden)
                .background(Theme.PhoneChats.canvas(scheme))
        } else {
            content
        }
    }
}

/// Give the system group one thin outline. Only the outside rows draw the ends; List still owns
/// the row separators, disclosure indicators, highlights, hit testing and accessibility order.
struct PhoneSettingsGroupRow: ViewModifier {
    @Environment(\.phoneSettings) private var phoneSettings
    @Environment(\.colorScheme) private var scheme
    var first: Bool
    var last: Bool

    func body(content: Content) -> some View {
        if phoneSettings {
            content
                .listRowInsets(EdgeInsets(top: .zero, leading: Theme.Space.l, bottom: .zero, trailing: Theme.Space.l))
                .listRowSeparatorTint(Theme.PhoneChats.edge(scheme))
                .listRowBackground(outline)
        } else {
            content
        }
    }

    private var outline: some View {
        let radius = Theme.PhoneChats.cardRadius
        let shape = RoundedRectangle(cornerRadius: radius, style: .continuous)
        return shape.fill(Theme.PhoneChats.paper(scheme))
            .overlay { shape.strokeBorder(Theme.PhoneChats.edge(scheme), lineWidth: Theme.Size.hairline) }
            .padding(.top, first ? .zero : -radius)
            .padding(.bottom, last ? .zero : -radius)
            .clipped()
    }
}

@MainActor private func phoneLabsAndAbout(for model: AppModel) -> [SettingsEntry] {
    let entries = SettingsV2Registry.entries(in: .labs, for: model)
    return [SettingsPage.labs, .about].compactMap { page in
        guard page != .labs || model.isPaired else { return nil }
        return entries.first { $0.page == page }
    }
}

/// Settings v2's home inside the shared Settings navigation, with search across its native destinations.
struct SettingsV2Home: View {
    @Environment(\.phoneSettings) private var phoneSettings
    @Environment(AppModel.self) private var model
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Binding var search: String
    @Binding var showPair: Bool

    @StoredValue(LanguageStore.choiceKey) private var language: AppLanguage = .system
    @StoredValue(TranslationPrefs.enabledKey) private var translationEnabled = false

    @State private var modifiedOnly = false
    @State private var searchResults = SettingsV2Registry.SearchResults(categories: [], entries: [])
    @State private var quota: (request: LauncherQuotaSummary.Request, value: LauncherQuotaSummary)?

    private var trimmedSearch: String {
        search.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private var devicePreferences: SettingsV2Registry.DevicePreferences {
        SettingsV2Registry.DevicePreferences(
            language: language,
            style: model.style,
            color: model.themeColor,
            colorScheme: model.colorScheme,
            textSize: model.textSize,
            translationEnabled: translationEnabled
        )
    }

    private struct HomeSection: Identifiable {
        let group: SettingsV2Registry.Group
        let categories: [SettingsV2Registry.Category]
        let entries: [SettingsEntry]
        var id: SettingsV2Registry.Group { group }
    }

    private func homeSections(modified: Set<SettingsV2Registry.Category>) -> [HomeSection] {
        let sections = SettingsV2Registry.sections(modifiedOnly: modifiedOnly, modified: modified)
        return sections.compactMap { section in
            let split = phoneSettings && section.categories.contains(.labs)
            let categories = split ? section.categories.filter { $0 != .labs } : section.categories
            let entries = split ? phoneLabsAndAbout(for: model).filter { !modifiedOnly || $0.page == .labs } : []
            guard !categories.isEmpty || !entries.isEmpty else { return nil }
            return HomeSection(group: section.group, categories: categories, entries: entries)
        }
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("SettingsV2Home")
        #endif
        let modified = SettingsV2Registry.modifiedCategories(state: model.assistantConfig, device: devicePreferences)
        let sections = trimmedSearch.isEmpty ? homeSections(modified: modified) : []
        let currentAssistant = model.managerRoster?.isMulti == true ? model.currentAssistant : nil
        let quotaRequest = trimmedSearch.isEmpty && !modifiedOnly ? LauncherQuotaSummary.Request(model) : nil

        List {
            if trimmedSearch.isEmpty {
                if let currentAssistant {
                    assistantScopeSection(manager: currentAssistant)
                }
                if let quota, quota.request == quotaRequest {
                    Section {
                        LauncherQuotaSettingsCard(summary: quota.value, launcher: quota.request.launcher)
                    }
                }

                // The web sign-in QR scanner one tap from the Settings root (#26595); shared with the legacy home.
                ScanWebSignInSection()

                if modifiedOnly {
                    modifiedFilterSection(isEmpty: sections.isEmpty)
                }

                if model.isDemo {
                    demoSection
                }

                ForEach(sections) { section in
                    Section {
                        Group {
                            ForEach(section.categories) { category in
                                categoryRow(category, modified: modified.contains(category))
                                    .modifier(PhoneSettingsGroupRow(first: category == section.categories.first,
                                                                    last: section.entries.isEmpty && category == section.categories.last))
                            }
                            ForEach(section.entries) { entry in
                                entryRow(entry, modified: modified)
                                    .accessibilityIdentifier(entry.rowID)
                                    .modifier(PhoneSettingsGroupRow(first: section.categories.isEmpty && entry.id == section.entries.first?.id,
                                                                    last: entry.id == section.entries.last?.id))
                            }
                        }
                        .bareListRow()
                    } header: {
                        SettingsHeading(section.group.title)
                            .accessibilityIdentifier("settings-v2-group-" + section.group.id)
                    }
                }
            } else {
                searchResultsSections(visibleSearchResults, modified: modified)
            }
        }
        .accessibilityIdentifier("settings-v2-list")
        .themedPage()
        .modifier(SettingsSearchable(text: $search, prompt: String(localized: "Search Settings")))
        .task(id: quotaRequest) {
            guard let quotaRequest else { return }
            let value = await quotaRequest.load(in: model)
            guard !Task.isCancelled, quotaRequest == LauncherQuotaSummary.Request(model) else { return }
            quota = value.map { (quotaRequest, $0) }
        }
        .onChange(of: search, initial: true) {
            searchResults = SettingsV2Registry.search(search, for: model)
        }
        .onChange(of: [model.hubFeatures, model.hub?.currentFeatures ?? []]) {
            refreshActiveSearch()
        }
        .onChange(of: phoneSettings ? [model.isPaired, model.isDemo] : []) {
            refreshActiveSearch()
        }
        .pageToolbar { filter }
    }

    private var filter: some ToolbarContent {
        ToolbarItem(placement: .topBarTrailing) {
            SettingsHomeToolbar {
                Button {
                    withAnimation(reduceMotion ? nil : Theme.Motion.state) {
                        modifiedOnly.toggle()
                    }
                    Haptics.tap()
                } label: {
                    ThemedIcon(modifiedOnly ? Theme.Icon.filterActive : Theme.Icon.filter)
                        .foregroundStyle(modifiedOnly ? AnyShapeStyle(Theme.accent) : AnyShapeStyle(Color.primary))
                }
                .accessibilityLabel(String(localized: "Modified only [Settings V2]"))
                .accessibilityAddTraits(modifiedOnly ? .isSelected : [])
                .accessibilityIdentifier("settings-v2-modified-filter")
            } info: {
                info
            }
        }
    }

    private var info: some View {
        LayoutMore {
            Section {
                SettingsListLink(value: SettingsPage.about) {
                    Label("About", systemImage: Theme.Icon.info)
                }
                .accessibilityIdentifier("settings-v2-info-about")
            } header: {
                Text(verbatim: "Persona \(AppVersion.current.version)")
            }
        }
        .accessibilityLabel(Text("About"))
        .accessibilityIdentifier("settings-v2-info")
    }

    @ViewBuilder private func modifiedFilterSection(isEmpty: Bool) -> some View {
        Section {
            if isEmpty {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    Label {
                        Text("No modified settings [Settings V2]")
                            .font(Theme.Font.body)
                    } icon: {
                        ThemedIcon(Theme.Icon.filter)
                            .foregroundStyle(.secondary)
                    }
                    Button {
                        withAnimation(reduceMotion ? nil : Theme.Motion.state) {
                            modifiedOnly = false
                        }
                        Haptics.tap()
                    } label: {
                        Text("Show All [Settings V2]")
                            .lineLimit(1)
                    }
                    .themedButton()
                    .accessibilityIdentifier("settings-v2-modified-show-all")
                }
                .padding(.vertical, Theme.Space.xs)
            } else {
                HStack(spacing: Theme.Space.s) {
                    Chip(
                        text: String(localized: "Modified only [Settings V2]"),
                        symbol: Theme.Icon.filterActive,
                        look: .tint(Theme.accent),
                        compact: true
                    )
                    Spacer(minLength: Theme.Space.s)
                    Button {
                        withAnimation(reduceMotion ? nil : Theme.Motion.state) {
                            modifiedOnly = false
                        }
                        Haptics.tap()
                    } label: {
                        Text("Show All [Settings V2]")
                            .font(Theme.Font.captionStrong)
                            .lineLimit(1)
                    }
                    .accessibilityIdentifier("settings-v2-modified-show-all")
                }
            }
        }
    }

    private var demoSection: some View {
        Section {
            Group {
                Button { showPair = true } label: {
                    SettingsRow(title: String(localized: "Connect My Hub"), symbol: Theme.Icon.scanCode, tint: Theme.accent)
                }
                .modifier(SettingsButtonLook())
                Button(role: .destructive) { model.unpair() } label: {
                    SettingsRow(title: String(localized: "Exit Demo Mode"), symbol: Theme.Icon.end, tint: Theme.danger)
                }
                .modifier(SettingsButtonLook())
                .accessibilityIdentifier("settings.leaveDemo")
            }
            .bareListRow()
        }
    }

    private func assistantScopeSection(manager: HubManager) -> some View {
        Section {
            AssistantSwitcherHeader(
                manager: manager,
                nameFont: phoneSettings ? Theme.Font.bodyStrong : Theme.Font.labelStrong,
                showsSwitchLabel: true,
                identityStyle: .settings(
                    title: String(localized: "\(manager.name)'s Settings"),
                    defaultID: model.managerRoster?.defaultID ?? manager.id
                ),
                openSettings: {}
            )
            .accessibilityIdentifier("settings-v2-assistant-scope")
        }
    }

    @ViewBuilder private func categoryRow(_ category: SettingsV2Registry.Category, modified: Bool) -> some View {
        let target = SettingsV2Registry.destination(for: category, model: model)
        SettingsListLink(value: target) {
            if category == .devices, !model.isDemo {
                SettingsV2HubRow(category: category, modified: modified)
            } else {
                homeLabel(category.title(in: model), symbol: category.symbol, modified: modified)
            }
        }
        .settingsListRow(target)
        .accessibilityIdentifier("settings-v2-category-" + category.id)
    }

    private func homeLabel(_ title: String, symbol: String, modified: Bool) -> some View {
        SettingsV2CategoryRowLabel(title: title, symbol: symbol, tint: Theme.accent, modified: modified) {
            EmptyView()
        }
        .accessibilityValue(modified ? String(localized: "Modified [Settings V2]") : "")
    }

    private func entryRow(_ entry: SettingsEntry, modified: Set<SettingsV2Registry.Category>,
                          searchCategory: SettingsV2Registry.Category? = nil) -> some View {
        SettingsListLink(value: entry.page) {
            if let searchCategory, !phoneSettings || searchCategory != .labs {
                SettingsRow(title: entry.title, symbol: entry.symbol, tint: Theme.accent,
                            value: searchCategory.title(in: model), look: .oneLine)
            } else {
                homeLabel(entry.title, symbol: entry.symbol, modified: entry.page == .labs && modified.contains(.labs))
            }
        }
        .settingsListRow(entry.page)
    }

    private func refreshActiveSearch() {
        guard !trimmedSearch.isEmpty else { return }
        searchResults = SettingsV2Registry.search(search, for: model)
    }

    private var visibleSearchResults: SettingsV2Registry.SearchResults {
        guard phoneSettings else { return searchResults }
        let visible = phoneLabsAndAbout(for: model)
        return .init(
            categories: searchResults.categories.filter { $0 != .labs },
            entries: searchResults.entries.filter { result in
                result.category != .labs || visible.contains { $0.id == result.id }
            }
        )
    }

    @ViewBuilder private func searchResultsSections(_ searchResults: SettingsV2Registry.SearchResults,
                                                   modified: Set<SettingsV2Registry.Category>) -> some View {
        if !searchResults.categories.isEmpty {
            Section {
                Group {
                    ForEach(searchResults.categories) { category in
                        let target = SettingsV2Registry.destination(for: category, model: model)
                        SettingsListLink(value: target) {
                            if category == .devices, !model.isDemo {
                                SettingsV2HubRow(category: category, modified: modified.contains(category))
                            } else {
                                SettingsV2CategoryRowLabel(
                                    title: category.title(in: model),
                                    symbol: category.symbol,
                                    tint: Theme.accent,
                                    modified: modified.contains(category)
                                ) {
                                    Text(category.group.title)
                                        .font(Theme.Font.caption)
                                        .foregroundStyle(.secondary)
                                        .lineLimit(1)
                                }
                            }
                        }
                        .settingsListRow(target)
                        .accessibilityIdentifier("settings-v2-search-category-" + category.id)
                        .modifier(PhoneSettingsGroupRow(first: category == searchResults.categories.first,
                                                        last: category == searchResults.categories.last))
                    }
                }
                .bareListRow()
            } header: {
                SettingsHeading(String(localized: "Categories [Settings V2]"))
            }
        }

        if !searchResults.entries.isEmpty {
            Section {
                Group {
                    ForEach(searchResults.entries) { result in
                        entryRow(result.entry, modified: modified, searchCategory: result.category)
                            .accessibilityIdentifier("settings-v2-search-" + result.id)
                            .modifier(PhoneSettingsGroupRow(first: result.id == searchResults.entries.first?.id,
                                                            last: result.id == searchResults.entries.last?.id))
                    }
                }
                .bareListRow()
            } header: {
                SettingsHeading(String(localized: "Settings"))
            }
        }

        if searchResults.categories.isEmpty && searchResults.entries.isEmpty {
            Section {
                Text("No settings found")
                    .foregroundStyle(.secondary)
            } header: {
                SettingsHeading(String(localized: "Search Results"))
            }
        }
    }
}

/// Keep the original filter on its own outside the phone trial.
private struct SettingsHomeToolbar<Filter: View, Info: View>: View {
    @Environment(\.phoneSettings) private var phoneSettings
    @ViewBuilder let filter: () -> Filter
    @ViewBuilder let info: () -> Info

    var body: some View {
        if phoneSettings {
            HStack(spacing: Theme.Space.xs) {
                filter().tapTargetFrame().contentShape(.rect)
                info().tapTargetFrame().contentShape(.rect)
            }
            .accessibilityElement(children: .contain)
        } else {
            filter()
        }
    }
}

/// Focused native destination for a multi-entry Settings v2 category, reusing existing `SettingsEntryRow` widgets.
struct SettingsV2CategoryView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.phoneSettings) private var phoneSettings
    let category: SettingsV2Registry.Category

    var body: some View {
        let entries = phoneSettings && category == .labs
            ? phoneLabsAndAbout(for: model)
            : SettingsV2Registry.entries(in: category, for: model)
        let currentAssistant = category.assistantScoped && model.managerRoster?.isMulti == true ? model.currentAssistant : nil

        List {
            if let manager = currentAssistant {
                Section {
                    AssistantSwitcherHeader(
                        manager: manager,
                        nameFont: phoneSettings ? Theme.Font.bodyStrong : Theme.Font.labelStrong,
                        showsSwitchLabel: true,
                        identityStyle: .settings(
                            title: String(localized: "\(manager.name)'s Settings"),
                            defaultID: model.managerRoster?.defaultID ?? manager.id
                        ),
                        openSettings: {}
                    )
                    .accessibilityIdentifier("settings-v2-category-assistant-scope")
                }
            }

            if category.assistantScoped, let offline = model.assistantManagerOffline {
                Section {
                    ManagerOfflineNote(manager: offline)
                }
            }

            Section {
                Group {
                    ForEach(entries) { entry in
                        SettingsEntryRow(entry: entry)
                            .modifier(PhoneSettingsGroupRow(first: entry.id == entries.first?.id,
                                                            last: entry.id == entries.last?.id))
                    }
                }
                .bareListRow()
            }
        }
        .accessibilityIdentifier("settings-v2-category-list-" + category.id)
        .themedPage()
        .detailTitle(category.title(in: model))
        // Devices & Persona Server, the longest category name, was cut short as a large title in English and Japanese on
        // an iPhone; the standard title fits it whole.
        .navigationBarTitleDisplayMode(phoneSettings || category == .devices ? .inline : .automatic)
    }
}

/// Settings and the assistant's avatar use the same profile and its existing navigation stack.
struct SettingsV2AssistantPage: View {
    var body: some View { AssistantProfileView(inSettingsV2: true) }
}

/// Hub category row reading hub update & connection status narrowly (P5) so hub state updates redraw only this row.
private struct SettingsV2HubRow: View {
    @Environment(AppModel.self) private var model
    @Environment(\.phoneSettings) private var phoneSettings
    let category: SettingsV2Registry.Category
    let modified: Bool

    var body: some View {
        let badge = SettingsV2Registry.HubBadge.status(for: model)
        SettingsV2CategoryRowLabel(
            title: category.title(in: model),
            symbol: category.symbol,
            tint: Theme.accent,
            modified: modified
        ) {
            if phoneSettings {
                Text(badge.text)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .accessibilityIdentifier("settings-v2-hub-badge")
            } else {
                badgeView(badge)
            }
        }
        .accessibilityValue(accessibilityValue(for: badge))
    }

    @ViewBuilder private func badgeView(_ badge: SettingsV2Registry.HubBadge) -> some View {
        switch badge {
        case .update(let text):
            Chip(text: text, look: .tint(Theme.accent), compact: true)
                .accessibilityIdentifier("settings-v2-hub-badge")
        case .disconnected(let text):
            Chip(text: text, look: .tint(Theme.softTint(Theme.caution), text: Theme.cautionText), compact: true)
                .accessibilityIdentifier("settings-v2-hub-badge")
        case .connected(let text):
            HStack(spacing: Theme.Space.xs) {
                Circle()
                    .fill(Theme.positive)
                    .scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                    .accessibilityHidden(true)
                Text(text)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
            .accessibilityIdentifier("settings-v2-hub-badge")
        }
    }

    private func accessibilityValue(for badge: SettingsV2Registry.HubBadge) -> String {
        if modified {
            return badge.text + ", " + String(localized: "Modified [Settings V2]")
        }
        return badge.text
    }
}

/// Native Settings v2 category row label adapting cleanly between standard styles and BeautifulUI via `StyleSpec.current`.
private struct SettingsV2CategoryRowLabel<Trailing: View>: View {
    @Environment(\.phoneSettings) private var phoneSettings
    let title: String
    let symbol: String
    let tint: Color
    var modified: Bool = false
    @ViewBuilder var trailing: Trailing

    var body: some View {
        if phoneSettings {
            PhoneSettingsLabel(symbol: symbol) {
                BesideOrUnder(gap: Theme.Space.s) {
                    PhoneSettingsTitle(title: title)
                        .frame(maxWidth: .infinity, alignment: .leading)
                    trailingContent
                }
            }
            .foregroundStyle(Theme.primaryText)
        } else if StyleSpec.current.components == .beautiful {
            BUIListRow(title) {
                IconTile(symbol, tint: tint)
            } trailing: {
                trailingContent
            }
        } else {
            HStack(spacing: Theme.Space.s) {
                Label {
                    Text(title)
                } icon: {
                    ThemedIcon(symbol)
                }
                Spacer(minLength: Theme.Space.s)
                trailingContent
            }
        }
    }

    private var trailingContent: some View {
        HStack(spacing: Theme.Space.sm) {
            trailing
            if modified {
                Circle()
                    .fill(Theme.accent)
                    .scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                    .accessibilityHidden(true)
            }
        }
    }
}
#endif
