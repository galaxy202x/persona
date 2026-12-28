import Foundation
import PersonaModuleAPI
import PersonaWire
import Testing
#if os(iOS)
import SwiftUI
import UIKit
#endif
@testable import Persona

/// Health as a place of its own (#24916, docs/apple/ios.md「Tab Bar layout」): its card opens it inside More, which
/// means the route is handed to More's stack and taken once, the place is left as its first message goes, and the
/// picks the two composers write are one set.
@MainActor
struct HealthPlaceRoutingTests {
    @Test func aRouteForMoreBringsMoreUpAndIsTakenOnce() {
        let shell = ShellState()
        shell.tabBar = true
        shell.openInMore(.health)
        #expect(shell.moreShown, "More did not come up for the page routed into it")
        #expect(shell.takeMoreRoute() == .health)
        #expect(shell.takeMoreRoute() == nil, "the next More built would have opened the page again")
    }

    @Test func aRouteAskedForTwiceOpensTwice() {
        let shell = ShellState()
        shell.tabBar = true
        shell.openInMore(.health)
        _ = shell.takeMoreRoute()
        shell.openInMore(.health)
        #expect(shell.takeMoreRoute() == .health, "asking again left the stack where it was")
    }

    @Test func handingTheFirstMessageOverLeavesMoreAtItsCards() {
        let shell = ShellState()
        shell.tabBar = true
        shell.openInMore(.health)
        _ = shell.takeMoreRoute()
        shell.moreDepth = 1 // Health is on More's stack
        let backs = shell.moreBackToRoot
        shell.leaveMoreToRoot()
        #expect(!shell.moreShown, "the conversation comes up on the Assistant page, not under More")
        #expect(shell.moreBackToRoot == backs + 1, "More, chosen again, would have been back on the page that was left")
    }

    @Test func leavingMoreFromItsCardsPopsNothing() {
        let shell = ShellState()
        shell.moreShown = true
        shell.moreDepth = 0
        let backs = shell.moreBackToRoot
        shell.leaveMoreToRoot()
        #expect(!shell.moreShown)
        #expect(shell.moreBackToRoot == backs, "nothing was pushed, so nothing had to be popped")
    }

    @Test func theAskCarriesTheMessageAndCountsTwice() {
        let shell = ShellState()
        shell.startInSpace(SpaceStartAsk(text: "how did I sleep", images: [], space: Session.healthSpace))
        #expect(shell.spaceStart?.ask.text == "how did I sleep")
        #expect(shell.spaceStart?.ask.space == Session.healthSpace)
        #expect(shell.spaceStart?.serial == 1)
        shell.startInSpace(SpaceStartAsk(text: "how did I sleep", images: [], space: Session.healthSpace))
        #expect(shell.spaceStart?.serial == 2, "the same message sent again has to count as a second ask")
    }

    /// One manager: Health starts on Persona's own pick, so a launcher picked on either page is the one it starts on.
    @Test func oneManagerGivesHealthPersonasOwnPick() {
        let picks = AssistantStarterPicks()
        picks.healthLauncherBinding(multi: false).wrappedValue = "codex"
        #expect(picks.launcher == "codex")
        #expect(picks.healthLauncher == nil)
        #expect(picks.healthLauncherBinding(multi: false).wrappedValue == "codex")
    }

    /// Several managers: Health keeps a pick of its own, and Persona's page is left as it was.
    @Test func severalManagersGiveHealthItsOwnPick() {
        let picks = AssistantStarterPicks()
        picks.launcher = "claude"
        picks.healthLauncherBinding(multi: true).wrappedValue = "codex"
        #expect(picks.healthLauncher == "codex")
        #expect(picks.launcher == "claude")
        picks.healthModelBinding(multi: true).wrappedValue = "opus"
        #expect(picks.healthModel == "opus")
        #expect(picks.model == nil)
    }

    /// The effort is one slot: it belongs to the page it was picked on, and every other page's composer reads "".
    @Test func theEffortBelongsToThePageItWasPickedOn() {
        let picks = AssistantStarterPicks()
        picks.effortBinding(in: Session.healthSpace).wrappedValue = "high"
        #expect(picks.effortBinding(in: Session.healthSpace).wrappedValue == "high")
        #expect(picks.effortBinding(in: nil).wrappedValue == "", "Persona's own composer took Health's pick")
        picks.effortBinding(in: nil).wrappedValue = "low"
        #expect(picks.effortBinding(in: Session.healthSpace).wrappedValue == "", "the pick moved to the page that made it")
        picks.effortBinding(in: nil).wrappedValue = ""
        #expect(picks.effort == nil, "cleared on its own page, the slot is free")
    }

    @Test func clearingAnotherPagesEffortLeavesItAlone() {
        let picks = AssistantStarterPicks()
        picks.effortBinding(in: Session.healthSpace).wrappedValue = "high"
        picks.effortBinding(in: nil).wrappedValue = ""
        #expect(picks.effort?.value == "high", "another page's empty composer cleared Health's pick")
    }

    /// Tapping a past Health conversation from More while `selectedTab` is already `.assistant` must still leave More
    /// and switch the Tab Bar selection back to Assistant (#39284).
    @Test func openingAPastHealthConversationFromMoreLeavesMoreAndShowsAssistant() {
        let model = AppModel()
        model.selectedTab = .assistant
        let shell = ShellState()
        shell.tabBar = true
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        shell.openInMore(.health)
        _ = shell.takeMoreRoute()
        shell.moreDepth = 1
        #expect(shell.moreShown && ShellTabChoice(shell) == .more)
        #expect(model.selectedTab == .assistant)

        let key = SessionKey(machineID: "box", sessionID: "health-history-1")
        model.openAssistantConversation(key)
        #expect(!shell.moreShown, "tapping a past Health conversation stayed stuck on More")
        #expect(shell.pinShown == nil)
        #expect(shell.page == 0 && ShellTabChoice(shell) == .page(0))
        #expect(model.selectedTab == .assistant)
        #expect(model.assistantCurrent == key)
    }

    /// Tapping a past Health conversation from a pinned Health tab while `selectedTab` is already `.assistant` must
    /// leave the pin and show Assistant (#39284).
    @Test func openingAPastHealthConversationFromPinnedHealthLeavesThePin() {
        let model = AppModel()
        model.selectedTab = .assistant
        let shell = ShellState()
        shell.tabBar = true
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        shell.setPins(["health"])
        shell.showPin("health")
        #expect(shell.pinShown == "health" && ShellTabChoice(shell) == .pin("health"))
        #expect(model.selectedTab == .assistant)

        let key = SessionKey(machineID: "box", sessionID: "health-history-2")
        model.openAssistantConversation(key)
        #expect(shell.pinShown == nil, "tapping a past Health conversation stayed stuck on the pinned Health tab")
        #expect(!shell.moreShown)
        #expect(shell.page == 0 && ShellTabChoice(shell) == .page(0))
        #expect(model.assistantCurrent == key)
    }

    /// In the Separate layout, More can still cover Assistant as an overlay; opening a past Health conversation leaves it (#39284).
    @Test func openingAPastHealthConversationFromSeparateMoreOverlayLeavesMore() {
        let model = AppModel()
        model.selectedTab = .assistant
        let shell = ShellState()
        shell.tabBar = false
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        shell.showMore()
        #expect(shell.moreShown)

        let key = SessionKey(machineID: "box", sessionID: "health-history-3")
        model.openAssistantConversation(key)
        #expect(!shell.moreShown, "opening a past Health conversation left More covering Assistant")
        #expect(shell.page == 0)
        #expect(model.assistantCurrent == key)
    }

    // MARK: Health entry extension-home takeover, legacy Manager fallback & slot relocation (#41753)

    @Test func routeResolverTakesOverForExtensionHomeAndFallsBackForLegacyManagers() {
        // 1. Modern Manager with health/home nav_page slot active -> extensionHome takeover (both iOS v18 and visionOS v8).
        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: false,
            connected: true,
            features: ["modules", "module.health", "extension_ui_slots"],
            hasLegacyModulePage: true,
            hasExtensionHomeSlot: true,
            extensionSlotsReady: true,
            pageVersion: 18
        )) == .extensionHome)

        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: false,
            connected: true,
            features: ["modules", "extension_ui_slots"],
            hasLegacyModulePage: false,
            hasExtensionHomeSlot: true,
            extensionSlotsReady: true,
            pageVersion: 8
        )) == .extensionHome)

        // 2. Older / unmigrated Manager without extension_ui_slots or without health/home -> legacy fallback.
        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: false,
            connected: true,
            features: ["modules", "module.health"],
            hasLegacyModulePage: true,
            hasExtensionHomeSlot: false,
            extensionSlotsReady: true,
            pageVersion: 18
        )) == .legacy)

        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: false,
            connected: true,
            features: ["modules", "module.health", "extension_ui_slots"],
            hasLegacyModulePage: true,
            hasExtensionHomeSlot: false,
            extensionSlotsReady: true,
            pageVersion: 18
        )) == .legacy)

        // 3. Demo mode or low protocol version (< 8) or runtime unsupported -> legacy fallback.
        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: true,
            connected: true,
            features: ["modules", "module.health", "extension_ui_slots"],
            hasLegacyModulePage: true,
            hasExtensionHomeSlot: true,
            extensionSlotsReady: true,
            pageVersion: 18
        )) == .legacy)

        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: false,
            connected: true,
            features: ["modules", "module.health", "extension_ui_slots"],
            hasLegacyModulePage: true,
            hasExtensionHomeSlot: true,
            extensionSlotsReady: true,
            extensionHomeUnsupported: true,
            pageVersion: 18
        )) == .legacy)

        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: false,
            connected: true,
            features: ["modules", "module.health", "extension_ui_slots"],
            hasLegacyModulePage: true,
            hasExtensionHomeSlot: true,
            extensionSlotsReady: true,
            pageVersion: 3
        )) == .legacy)

        // 4. Modular Hub with Health disabled / uninstalled with data retained -> permanent readOnlyHistory.
        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: false,
            connected: true,
            features: ["modules", "extension_ui_slots"],
            hasLegacyModulePage: false,
            hasExtensionHomeSlot: false,
            extensionSlotsReady: true,
            pageVersion: 18
        )) == .readOnlyHistory)
    }

    @Test func extensionHomeProbeUsesDefaultManagerWhenSecondaryManagerIsSelected() async {
        let hub = FakeHub()
        var fetchedWithManagerHeader: String? = "unset"
        let probe = HealthExtensionHomeProbe(deps: .init(
            api: { hub.client.showing("mgr-secondary") },
            slotsScope: { ExtensionSlots.Scope(hub: hub.url.absoluteString, group: "home", manager: "mgr-secondary") },
            slotsPages: { [] },
            fetchDefaultNavPages: { api in
                let defaultAPI = api.manager(nil)
                fetchedWithManagerHeader = defaultAPI.routing("/api/v1/extensions/-/ui", [:])[APIClient.managerHeader]
                let json = #"{"id":"home","title":"Health","placement":"nav_page","extension":"health"}"#
                let place = try JSON.decoder.decode(ExtensionUIPlace.self, from: Data(json.utf8))
                return [place]
            }
        ))

        let scope = HealthExtensionHomeProbe.ScopeKey(
            hubURL: hub.url.absoluteString,
            hubGroup: "home",
            hubHellos: 1,
            isDemo: false,
            connected: true,
            slotsSupported: true,
            defaultManagerID: "mgr-default"
        )
        await probe.probe(scope: scope)
        #expect(probe.ready == true)
        #expect(probe.hasExtensionHome == true)
        #expect(fetchedWithManagerHeader == nil)
    }

    @Test func extensionHomeProbeRevalidatesAndResetsUnsupportedWhenDefaultManagerChanges() async throws {
        let hub = FakeHub()
        let homePlace = try JSON.decoder.decode(
            ExtensionUIPlace.self,
            from: Data(#"{"id":"home","title":"Health","placement":"nav_page","extension":"health"}"#.utf8)
        )
        var currentDefaultPages: [ExtensionUIPlace] = [homePlace]
        var fetchCount = 0
        let probe = HealthExtensionHomeProbe(deps: .init(
            api: { hub.client },
            slotsScope: { ExtensionSlots.Scope(hub: hub.url.absoluteString, group: "home", manager: nil) },
            // Stale shared slots still report the old default's `health/home` page.
            slotsPages: { [homePlace] },
            fetchDefaultNavPages: { _ in
                fetchCount += 1
                return currentDefaultPages
            }
        ))

        let scopeA = HealthExtensionHomeProbe.ScopeKey(
            hubURL: hub.url.absoluteString,
            hubGroup: "home",
            hubHellos: 1,
            isDemo: false,
            connected: true,
            slotsSupported: true,
            defaultManagerID: "mgr-a"
        )
        await probe.probe(scope: scopeA)
        #expect(probe.ready == true)
        #expect(probe.hasExtensionHome == true)

        probe.markExtensionHomeUnsupported()
        #expect(probe.extensionHomeUnsupported == true)

        // A `managers` push replaces the default manager with mgr-b (which does not offer health/home).
        currentDefaultPages = []
        let scopeB = HealthExtensionHomeProbe.ScopeKey(
            hubURL: hub.url.absoluteString,
            hubGroup: "home",
            hubHellos: 1,
            isDemo: false,
            connected: true,
            slotsSupported: true,
            defaultManagerID: "mgr-b"
        )
        await probe.probe(scope: scopeB)
        #expect(fetchCount == 1, "default manager switch must fetch fresh catalog instead of reusing stale shared slots")
        #expect(probe.extensionHomeUnsupported == false)
        #expect(probe.hasExtensionHome == false)
        #expect(probe.matches(scopeB) == true)
    }

    @Test func sharedSlotsBypassLiftsOnlyAfterCatalogReloadForNewDefaultManager() async throws {
        let hub = FakeHub()
        let homePlace = try JSON.decoder.decode(
            ExtensionUIPlace.self,
            from: Data(#"{"id":"home","title":"Health","placement":"nav_page","extension":"health"}"#.utf8)
        )
        var sharedPages: [ExtensionUIPlace] = [homePlace]
        var sharedRevision = 0
        var fetchCount = 0
        let probe = HealthExtensionHomeProbe(deps: .init(
            api: { hub.client },
            slotsScope: { ExtensionSlots.Scope(hub: hub.url.absoluteString, group: "home", manager: nil) },
            slotsPages: { sharedPages },
            slotsRevision: { sharedRevision },
            // The new default Manager advertises no health/home; the shared catalog is still the old default's.
            fetchDefaultNavPages: { _ in
                fetchCount += 1
                return []
            }
        ))

        let scopeA = HealthExtensionHomeProbe.ScopeKey(
            hubURL: hub.url.absoluteString, hubGroup: "home", hubHellos: 1,
            isDemo: false, connected: true, slotsSupported: true, defaultManagerID: "mgr-a"
        )
        await probe.probe(scope: scopeA)
        #expect(probe.ready == true && probe.hasExtensionHome == true)
        #expect(fetchCount == 0, "the loaded shared catalog is reused for the same default Manager")

        let scopeB = HealthExtensionHomeProbe.ScopeKey(
            hubURL: hub.url.absoluteString, hubGroup: "home", hubHellos: 1,
            isDemo: false, connected: true, slotsSupported: true, defaultManagerID: "mgr-b"
        )
        await probe.probe(scope: scopeB)
        #expect(fetchCount == 1, "a default Manager switch bypasses the stale shared catalog")
        #expect(probe.hasExtensionHome == false)

        // A pages change before the shared catalog reloads for mgr-b must not lift the bypass.
        sharedPages = [homePlace]
        probe.syncFromSharedSlots(scope: scopeB)
        #expect(probe.bypassSharedSlots == true,
                "the old default's shared catalog stays bypassed until a reload applies for the new default")
        #expect(probe.hasExtensionHome == false)

        // The shared catalog reloads and applies (revision advances even if the page list is unchanged).
        sharedRevision = 1
        sharedPages = []
        probe.syncFromSharedSlots(scope: scopeB)
        #expect(probe.bypassSharedSlots == false, "the bypass lifts once the new default's catalog is applied")
        #expect(probe.hasExtensionHome == false, "the reloaded catalog matches the direct fetch")
    }

    @Test func sharedSlotsSyncBeforeNewDefaultProbeDoesNotClaimTheNewScope() async throws {
        let hub = FakeHub()
        let homePlace = try JSON.decoder.decode(
            ExtensionUIPlace.self,
            from: Data(#"{"id":"home","title":"Health","placement":"nav_page","extension":"health"}"#.utf8)
        )
        // Shared slots are scoped to the default Manager (manager == nil), which is why their Scope key cannot tell
        // mgr-a from mgr-b: they still show the previous default's catalog right after a roster switch.
        var sharedPages: [ExtensionUIPlace] = [homePlace]
        var fetchCount = 0
        let probe = HealthExtensionHomeProbe(deps: .init(
            api: { hub.client },
            slotsScope: { ExtensionSlots.Scope(hub: hub.url.absoluteString, group: "home", manager: nil) },
            slotsPages: { sharedPages },
            fetchDefaultNavPages: { _ in
                fetchCount += 1
                // The new default Manager (mgr-b) does not advertise health/home.
                return []
            }
        ))

        let scopeA = HealthExtensionHomeProbe.ScopeKey(
            hubURL: hub.url.absoluteString, hubGroup: "home", hubHellos: 1,
            isDemo: false, connected: true, slotsSupported: true, defaultManagerID: "mgr-a"
        )
        await probe.probe(scope: scopeA)
        #expect(probe.matches(scopeA) == true)
        #expect(probe.hasExtensionHome == true)
        #expect(fetchCount == 0, "A reused the loaded shared catalog")

        // The roster push switches the default to mgr-b, but RootView's probe for B has not started yet.
        let scopeB = HealthExtensionHomeProbe.ScopeKey(
            hubURL: hub.url.absoluteString, hubGroup: "home", hubHellos: 1,
            isDemo: false, connected: true, slotsSupported: true, defaultManagerID: "mgr-b"
        )
        // A badge/catalog update arriving in this window must not write the old Manager's pages onto scope B.
        probe.syncFromSharedSlots(scope: scopeB)
        #expect(probe.probedScope?.normalizedDefaultManagerID == "mgr-a",
                "the probe scope must not move to B before B is probed")
        #expect(probe.matches(scopeB) == false, "the probe must not report ready for B from stale shared pages")
        #expect(probe.hasExtensionHome == true, "A's result is not overwritten by the stale catalog")

        // The real B probe runs and adopts B's own catalog.
        await probe.probe(scope: scopeB)
        #expect(fetchCount == 1, "B fetches its own default-Manager catalog instead of reusing stale shared pages")
        #expect(probe.hasExtensionHome == false)
        #expect(probe.matches(scopeB) == true)
    }

    @Test func concurrentRootAndHealthProbesShareFetchWhenOneTaskIsCancelled() async throws {
        let hub = FakeHub()
        let homePlace = try JSON.decoder.decode(
            ExtensionUIPlace.self,
            from: Data(#"{"id":"home","title":"Health","placement":"nav_page","extension":"health"}"#.utf8)
        )
        var fetchCount = 0
        let probe = HealthExtensionHomeProbe(deps: .init(
            api: { hub.client },
            slotsScope: { nil },
            slotsPages: { [] },
            fetchDefaultNavPages: { _ in
                fetchCount += 1
                try? await Task.sleep(for: .milliseconds(80))
                return [homePlace]
            }
        ))
        let scope = HealthExtensionHomeProbe.ScopeKey(
            hubURL: hub.url.absoluteString, hubGroup: "home", hubHellos: 1,
            isDemo: false, connected: true, slotsSupported: true, defaultManagerID: "mgr-default"
        )

        // RootView's long-lived task and the Health page's task probe the same scope concurrently.
        let rootTask = Task { await probe.probe(scope: scope) }
        try await Task.sleep(for: .milliseconds(20))
        let healthTask = Task { await probe.probe(scope: scope) }
        try await Task.sleep(for: .milliseconds(20))

        // The Health page disappears and cancels its probe; the root probe must still finish and become ready.
        healthTask.cancel()
        await healthTask.value
        await rootTask.value

        #expect(fetchCount == 1, "concurrent callers share one catalog fetch")
        #expect(probe.ready == true, "cancelling one caller must not leave the shared probe stuck not-ready")
        #expect(probe.hasExtensionHome == true)
        #expect(probe.matches(scope) == true)
    }

    @Test func showsHealthDestinationRemainsVisibleUnderSecondaryManagerViaDefaultProbe() async throws {
        let hub = FakeHub()
        let homePlace = try JSON.decoder.decode(
            ExtensionUIPlace.self,
            from: Data(#"{"id":"home","title":"Health","placement":"nav_page","extension":"health"}"#.utf8)
        )
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: UUID().uuidString))
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.connectOnly(ServerConfig(url: hub.url, token: "synthetic"))
        model.handle(.hello(HubHello(features: ["modules", "extension_ui_slots"])), group: "")
        let rosterJSON = #"{"default":"mgr-default","managers":[{"id":"mgr-default","name":"Main"},{"id":"mgr-secondary","name":"Work"}]}"#
        let roster = ManagerRoster(try JSON.decoder.decode(APIClient.ManagerList.self, from: Data(rosterJSON.utf8)))
        model.managerRosters[""] = roster
        model.assistantPicks[""] = "mgr-secondary"
        #expect(model.assistantManagerID == "mgr-secondary")

        // Secondary manager's ExtensionSlots has no health/home contribution.
        let secondarySlots = ExtensionSlots(
            deps: ExtensionViewModel.Deps(api: { hub.client.showing("mgr-secondary").manager("mgr-secondary") }),
            features: { ["modules", "extension_ui_slots"] }
        )
        let probe = HealthExtensionHomeProbe(deps: .init(
            api: { hub.client.showing("mgr-secondary") },
            slotsScope: { secondarySlots.scope },
            slotsPages: { secondarySlots.pages },
            fetchDefaultNavPages: { _ in [homePlace] }
        ))
        let scope = HealthExtensionHomeProbe.scope(for: model)
        await probe.probe(scope: scope)

        #expect(model.hasDefaultHealthExtensionHome(probe: probe, slots: secondarySlots) == true)
        #expect(model.showsHealthDestination(probe: probe, slots: secondarySlots) == true)
    }

    #if os(iOS) && canImport(PersonaNavigationSchedules)
    @Test func sidebarCatalogSuppressesDuplicateHealthExtensionHomeWhenFixedHealthIsShown() throws {
        let healthHome = try JSON.decoder.decode(
            ExtensionUIPlace.self,
            from: Data(#"{"id":"home","title":"Health","placement":"nav_page","extension":"health"}"#.utf8)
        )
        let other = try JSON.decoder.decode(
            ExtensionUIPlace.self,
            from: Data(#"{"id":"board","title":"Board","placement":"nav_page","extension":"custom"}"#.utf8)
        )

        let withFixedHealth = SidebarNavigationCatalog.availablePages(
            hasMessages: false,
            hasStarred: false,
            hasTodos: false,
            todosSplit: false,
            hasPersonalTodos: false,
            hasHealth: true,
            extensionPages: [healthHome, other]
        )
        #expect(withFixedHealth.contains { $0.id == SidebarNavigationCatalog.health })
        #expect(!withFixedHealth.contains { $0.id == SidebarNavigationCatalog.healthExtensionHome })
        #expect(withFixedHealth.contains { $0.id == SidebarNavigationCatalog.extensionID(for: other) })
        #expect(SidebarNavigationCatalog.resolve(SidebarNavigationCatalog.healthExtensionHome, in: withFixedHealth)?.id == SidebarNavigationCatalog.health)

        let withoutFixedHealth = SidebarNavigationCatalog.availablePages(
            hasMessages: false,
            hasStarred: false,
            hasTodos: false,
            todosSplit: false,
            hasPersonalTodos: false,
            hasHealth: false,
            extensionPages: [healthHome, other]
        )
        #expect(!withoutFixedHealth.contains { $0.id == SidebarNavigationCatalog.health })
        #expect(withoutFixedHealth.contains { $0.id == SidebarNavigationCatalog.healthExtensionHome })
    }
    #endif

    @Test func healthModuleNoLongerRegistersHealthSettingsSlot() {
        #if PERSONA_MODULE_HEALTH
        let module = HealthModule()
        #expect(module.descriptor.slots == [.shellPlaces])
        let registry = ModuleRegistry<PersonaHostApp>(
            modules: [module],
            isEnabled: { _ in true },
            hub: HubModules(hello: ["modules", "module.health"])
        )
        #expect(registry.shellPage(id: SidebarRoute.healthPage) != nil)
        #expect(registry.views(at: .healthSettings).isEmpty)
        #endif
    }

    #if os(iOS)
    /// The extension-page list is observed only by `ExtensionSlotsSyncDriver`, so a badge push reaches the Health
    /// probe through that child and the driver's catalog reload still runs. The driver is mounted through the same
    /// `.background { }` modifier RootView uses (not as the hosting root) and conditions are polled rather than
    /// relying on fixed sleeps (#41753).
    @Test @MainActor func extensionSlotsSyncDriverReloadsAndSyncsProbe() async throws {
        let hub = FakeHub()
        let catalog = #"""
        {"ui":[{"extension":"health","id":"home","title":"Health","placement":"nav_page","icon":"heart"}]}
        """#
        hub.on("GET", "/api/v1/plugins/-/ui") { _ in Data(catalog.utf8) }
        hub.on("GET", "/api/v1/extensions/-/ui") { _ in Data(catalog.utf8) }

        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "slot-driver-" + UUID().uuidString))
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.connectOnly(ServerConfig(url: hub.url, token: "synthetic"))
        model.handle(.hello(HubHello(features: ["modules", "extension_ui_slots"])), group: "")
        let rosterJSON = #"{"default":"mgr-default","managers":[{"id":"mgr-default","name":"Main"}]}"#
        model.managerRosters[""] = ManagerRoster(try JSON.decoder.decode(APIClient.ManagerList.self, from: Data(rosterJSON.utf8)))

        let slots = ExtensionSlots(app: model)
        // Every sync reads the shared pages; record the badge the probe actually saw so a badge push that never
        // reaches the driver (removed onChange) fails the assertion instead of silently passing on scope match.
        var observedBadgeTexts: [String?] = []
        let probe = HealthExtensionHomeProbe(deps: .init(
            api: { hub.client },
            slotsScope: { slots.scope },
            slotsPages: {
                let badge = slots.pages.first?.badge?.text
                observedBadgeTexts.append(badge)
                return slots.pages
            },
            slotsRevision: { slots.appliedRevision },
            fetchDefaultNavPages: { _ in [] }
        ))

        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 390, height: 844))
        let host = Text("Host")
            .frame(width: 390, height: 844)
            .background { ExtensionSlotsSyncDriver(slots: slots, probe: probe) }
            .environment(model)
        let controller = UIHostingController(rootView: host)
        window.rootViewController = controller
        window.makeKeyAndVisible()
        defer { window.isHidden = true }
        controller.view.layoutIfNeeded()

        try await waitUntil { probe.ready && probe.hasExtensionHome }

        // The badge mutation itself is on the observed list.
        slots.received(plugin: "health", id: "home",
                       badge: ExtensionBadge(text: "2", tone: "danger"), group: "", manager: nil)
        #expect(slots.pages.first?.badge?.text == "2")

        // The driver's onChange must deliver the new badge into the probe sync: poll until a sync reads it.
        try await waitUntil { observedBadgeTexts.contains("2") }
        #expect(probe.matches(HealthExtensionHomeProbe.scope(for: model)) == true)
    }

    @MainActor
    private func waitUntil(timeout: Duration = .seconds(10),
                           _ condition: @MainActor () -> Bool) async throws {
        let deadline = ContinuousClock.now.advanced(by: timeout)
        while !condition() {
            guard ContinuousClock.now < deadline else { throw DriverWaitTimeout() }
            try await Task.sleep(for: .milliseconds(50))
        }
    }
    #endif
}

private struct DriverWaitTimeout: Error {}
