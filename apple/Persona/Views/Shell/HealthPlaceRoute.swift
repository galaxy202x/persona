import Foundation
import Observation
import PersonaWire

/// Official Health extension home slot coordinates (`extensions/health/persona-extension.json`).
nonisolated enum HealthExtensionRoute {
    static let extensionID = "health"
    static let homeUIID = "home"
    static let navPlacement = "nav_page"
    /// Minimum declarative extension page UI version required for `health/home` takeover.
    /// iOS advertises v18 and visionOS advertises v8 (`ExtensionUIContext.pageVersion`);
    /// lower surfaces (watch/widgets at v3) fall back to legacy views.
    static let minPageVersion = 8
}

/// Resolved presentation mode for `HealthPlacePage` (#41753, part of #38391).
nonisolated enum HealthPlaceRouteMode: String, Equatable, Sendable {
    /// Default Manager advertises the official `health/home` `nav_page` extension slot.
    case extensionHome
    /// Demo mode, offline, older/unmigrated Manager, or runtime unsupported fallback -> legacy `HealthView`.
    case legacy
    /// Modular Hub with Health disabled or uninstalled with data retained -> permanent read-only history & export.
    case readOnlyHistory
}

/// Companion switcher tabs offered on iOS while `extensionHome` is active.
nonisolated enum HealthPlaceRouteTab: String, CaseIterable, Identifiable, Equatable, Sendable {
    case extensionHome
    case workspace
    case history

    var id: String { rawValue }
}

nonisolated struct HealthPlaceRouteInput: Equatable, Sendable {
    var isDemo: Bool
    var connected: Bool
    var features: Set<String>
    var hasLegacyModulePage: Bool
    var hasExtensionHomeSlot: Bool
    var extensionSlotsReady: Bool
    var extensionHomeUnsupported: Bool = false
    var pageVersion: Int = ExtensionUIContext.pageVersion
}

/// Pure route resolution for Health entry takeover, legacy Manager auto-fallback, and read-only history mode.
nonisolated enum HealthPlaceRouteResolver {
    static func supportsExtensionUISlots(_ features: Set<String>) -> Bool {
        features.hasExtensionFeature("ui_slots")
    }

    static func isHealthExtensionHomeSlot(_ place: ExtensionUIPlace) -> Bool {
        place.owner == HealthExtensionRoute.extensionID
            && place.id == HealthExtensionRoute.homeUIID
            && (place.placement.isEmpty || place.placement == HealthExtensionRoute.navPlacement)
    }

    static func hasHealthExtensionHomeSlot(in places: [ExtensionUIPlace]) -> Bool {
        places.contains(where: isHealthExtensionHomeSlot)
    }

    static func supportsExtensionHomePageVersion(_ version: Int) -> Bool {
        version >= HealthExtensionRoute.minPageVersion
    }

    static func resolve(_ input: HealthPlaceRouteInput) -> HealthPlaceRouteMode {
        if input.isDemo {
            return input.hasLegacyModulePage ? .legacy : .readOnlyHistory
        }
        if !input.connected {
            return input.hasLegacyModulePage ? .legacy : .readOnlyHistory
        }
        if supportsExtensionUISlots(input.features),
           supportsExtensionHomePageVersion(input.pageVersion),
           input.extensionSlotsReady,
           input.hasExtensionHomeSlot,
           !input.extensionHomeUnsupported {
            return .extensionHome
        }
        if input.hasLegacyModulePage {
            return .legacy
        }
        return .readOnlyHistory
    }

    static func defaultTab(for mode: HealthPlaceRouteMode) -> HealthPlaceRouteTab {
        switch mode {
        case .extensionHome: .extensionHome
        case .legacy: .workspace
        case .readOnlyHistory: .history
        }
    }

    static func availableTabs(for mode: HealthPlaceRouteMode, hasLegacyModulePage: Bool) -> [HealthPlaceRouteTab] {
        switch mode {
        case .extensionHome:
            hasLegacyModulePage ? [.extensionHome, .workspace, .history] : [.extensionHome, .history]
        case .legacy:
            [.workspace]
        case .readOnlyHistory:
            [.history]
        }
    }

    static func isTabAvailable(_ tab: HealthPlaceRouteTab, in mode: HealthPlaceRouteMode, hasLegacyModulePage: Bool) -> Bool {
        availableTabs(for: mode, hasLegacyModulePage: hasLegacyModulePage).contains(tab)
    }
}

/// Probes the Health space's default Manager for the `health/home` `nav_page` extension contribution.
///
/// Tracks the Hub's default Manager independently of whichever secondary Manager is selected in the sidebar,
/// reusing `ExtensionSlots.shared` only when its loaded scope already targets the matching default Manager
/// and otherwise querying `api.manager(nil).extensionCatalog(placement: "nav_page")`.
@MainActor @Observable final class HealthExtensionHomeProbe {
    static let shared = HealthExtensionHomeProbe()

    struct Deps {
        var api: () -> APIClient?
        var slotsScope: () -> ExtensionSlots.Scope?
        var slotsPages: () -> [ExtensionUIPlace]
        var slotsRevision: () -> Int = { 0 }
        var fetchDefaultNavPages: (APIClient) async throws -> [ExtensionUIPlace]

        static func live(app: AppModel = .shared, slots: ExtensionSlots = .shared) -> Deps {
            Deps(
                api: { app.api },
                slotsScope: { slots.scope },
                slotsPages: { slots.pages },
                slotsRevision: { slots.appliedRevision },
                fetchDefaultNavPages: { api in
                    let catalog = try await api.manager(nil).extensionCatalog(placement: HealthExtensionRoute.navPlacement)
                    return catalog.map(\.place)
                }
            )
        }
    }

    nonisolated struct ScopeKey: Hashable, Sendable {
        var hubURL: String = ""
        var hubGroup: String
        var hubHellos: Int
        var isDemo: Bool
        var connected: Bool
        var slotsSupported: Bool
        var defaultManagerID: String? = nil

        var normalizedDefaultManagerID: String? {
            let trimmed = defaultManagerID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            return trimmed.isEmpty ? nil : trimmed
        }
    }

    static func scope(for model: AppModel) -> ScopeKey {
        ScopeKey(
            hubURL: model.hub?.config.url.absoluteString ?? "",
            hubGroup: model.hubGroup,
            hubHellos: model.hubHellos,
            isDemo: model.isDemo,
            connected: model.hub != nil && !model.hubFeatures.isEmpty,
            slotsSupported: HealthPlaceRouteResolver.supportsExtensionUISlots(model.hubFeatures),
            defaultManagerID: model.managerRoster?.defaultID
        )
    }

    private(set) var ready = false
    private(set) var hasExtensionHome = false
    private(set) var extensionHomeUnsupported = false
    private(set) var probedScope: ScopeKey?
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private(set) var bypassSharedSlots = false
    /// Shared-catalog revision at the moment a default-Manager switch armed `bypassSharedSlots`. The bypass is only
    /// lifted once `ExtensionSlots` has applied a catalog newer than this revision (a reload for the new default).
    @ObservationIgnored private var bypassSetRevision = 0
    /// One in-flight catalog fetch shared by the RootView and Health page callers: cancelling one caller's SwiftUI task
    /// must not cancel the fetch the other caller is awaiting, otherwise `ready` stays false for the current scope.
    @ObservationIgnored private var inFlightScope: ScopeKey?
    @ObservationIgnored private var inFlightToken: UUID?
    @ObservationIgnored private var inFlightTask: Task<Void, Never>?
    @ObservationIgnored private let deps: Deps

    init(deps: Deps = .live()) {
        self.deps = deps
    }

    func matches(_ scope: ScopeKey) -> Bool {
        probedScope == scope && ready
    }

    func hasPendingDefaultManagerSwitch(for scope: ScopeKey) -> Bool {
        guard let previous = probedScope else { return false }
        return previous.hubURL == scope.hubURL
            && previous.hubGroup == scope.hubGroup
            && previous.normalizedDefaultManagerID != scope.normalizedDefaultManagerID
    }

    func markExtensionHomeUnsupported() {
        extensionHomeUnsupported = true
    }

    private func sharedSlotsScopeMatches(_ scope: ScopeKey) -> Bool {
        guard !scope.isDemo,
              scope.connected,
              scope.slotsSupported,
              let loaded = deps.slotsScope(),
              loaded.group == scope.hubGroup,
              loaded.manager == nil else {
            return false
        }
        return scope.hubURL.isEmpty || loaded.hub == scope.hubURL
    }

    private func canReuseSharedSlots(for scope: ScopeKey) -> Bool {
        !bypassSharedSlots && sharedSlotsScopeMatches(scope)
    }

    func syncFromSharedSlots(scope: ScopeKey) {
        // A default-Manager replacement whose probe has not run yet must never adopt the previous Manager's shared
        // catalog. This applies whether or not the shared-slot bypass is armed, so it is checked before both paths.
        guard !hasPendingDefaultManagerSwitch(for: scope) else { return }
        if bypassSharedSlots {
            // `ExtensionSlots`' Source key omits the raw default Manager ID, so the catalog already loaded for the
            // previous default stays visible until a reload applies one. Lift the bypass only after such a reload
            // lands for this scope, never merely because the pages changed or a connection reopened.
            guard deps.slotsRevision() > bypassSetRevision,
                  sharedSlotsScopeMatches(scope) else { return }
            bypassSharedSlots = false
        }
        guard canReuseSharedSlots(for: scope) else { return }
        let hasHome = HealthPlaceRouteResolver.hasHealthExtensionHomeSlot(in: deps.slotsPages())
        if !ready || hasExtensionHome != hasHome || probedScope != scope {
            probedScope = scope
            ready = true
            hasExtensionHome = hasHome
            if !hasHome { extensionHomeUnsupported = false }
        }
    }

    func probe(scope: ScopeKey, force: Bool = false) async {
        if !force, probedScope == scope, ready { return }
        // RootView and HealthPlacePage can probe the same scope at once. Share one fetch so cancelling either
        // SwiftUI task (the Health page disappearing) cannot leave the shared probe stuck at `ready == false`.
        if !force, let task = inFlightTask, inFlightScope == scope {
            await task.value
            return
        }
        let token = UUID()
        inFlightTask?.cancel()
        let task = Task { @MainActor in
            await performProbe(scope: scope, force: force, token: token)
        }
        inFlightToken = token
        inFlightTask = task
        inFlightScope = scope
        await task.value
    }

    private func performProbe(scope: ScopeKey, force: Bool, token: UUID) async {
        defer {
            if inFlightToken == token {
                inFlightTask = nil
                inFlightScope = nil
                inFlightToken = nil
            }
        }
        if !force, probedScope == scope, ready { return }
        let previous = probedScope
        let connectionChanged = previous?.hubURL != scope.hubURL
            || previous?.hubGroup != scope.hubGroup
            || previous?.hubHellos != scope.hubHellos
        let defaultManagerChanged = previous != nil
            && previous?.normalizedDefaultManagerID != scope.normalizedDefaultManagerID

        generation += 1
        let current = generation
        if connectionChanged || defaultManagerChanged {
            extensionHomeUnsupported = false
        }
        if connectionChanged {
            bypassSharedSlots = false
            hasExtensionHome = false
        } else if defaultManagerChanged {
            // `ExtensionSlots.shared` does not include raw default-manager ID in its Source key, so after a
            // `managers` push replaces the default manager its cached pages may still belong to the previous default.
            // Keep bypassing until a shared reload for the new default is applied (`syncFromSharedSlots`).
            bypassSharedSlots = true
            bypassSetRevision = deps.slotsRevision()
            hasExtensionHome = false
        }
        probedScope = scope

        guard !scope.isDemo, scope.connected, scope.slotsSupported else {
            ready = true
            hasExtensionHome = false
            return
        }

        if !force, !defaultManagerChanged, canReuseSharedSlots(for: scope) {
            ready = true
            hasExtensionHome = HealthPlaceRouteResolver.hasHealthExtensionHomeSlot(in: deps.slotsPages())
            return
        }

        guard let api = deps.api() else {
            ready = true
            hasExtensionHome = false
            return
        }

        ready = false
        do {
            let places = try await deps.fetchDefaultNavPages(api)
            guard !Task.isCancelled, generation == current, probedScope == scope else { return }
            hasExtensionHome = HealthPlaceRouteResolver.hasHealthExtensionHomeSlot(in: places)
            ready = true
        } catch {
            guard !Task.isCancelled, generation == current, probedScope == scope else { return }
            hasExtensionHome = false
            ready = true
        }
    }
}
