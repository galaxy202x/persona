import Foundation
import Testing
@testable import Persona

/// The sidebar shows the current assistant whenever the hub has a roster and an installed current assistant: a static
/// title for one, the switcher for several. Filtering, request naming and waiting counts also start with several.
@MainActor
struct AssistantIdentityTests {
    private func model(_ roster: ManagerRoster?) throws -> AppModel {
        let hub = FakeHub()
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "assistant-identity-" + UUID().uuidString))
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.connectOnly(.demo)
        model.managerRosters[""] = roster
        return model
    }

    private func assistant(online: Bool = true) -> HubManager {
        HubManager(id: "assistant", name: "助手", online: online, isDefault: true, builtin: true)
    }

    @Test(arguments: [true, false])
    func oneInstalledAssistantShowsAStaticHeaderWhetherOnlineOrOffline(online: Bool) throws {
        let model = try model(ManagerRoster(managers: [assistant(online: online)], defaultID: "assistant"))
        #expect(model.showsAssistantHeader)
        #expect(!model.showsAssistantSwitcher)
        let current = try #require(model.currentAssistant)
        #expect(current.id == "assistant" && current.name == "助手" && current.online == online)

        // The switcher's wider gate does not turn one assistant into a scoped or named one. Establish the hub-level
        // group explicitly so these nil/empty results exercise the isMulti gates rather than a missing hub.
        #expect(model.hub?.group == "")
        #expect(model.managerRoster?.isMulti == false)
        #expect(model.assistantManagerID == nil)
        #expect(model.assistantManager == nil)
        #expect(model.assistantScope == nil)
        #expect(model.assistantBadges.isEmpty)
        #expect(!model.othersWaiting)
    }

    @Test func severalInstalledAssistantsShowTheSwitcher() throws {
        let work = HubManager(id: "m-1", name: "工作", online: true)
        let model = try model(ManagerRoster(managers: [assistant(), work], defaultID: "assistant"))
        #expect(model.showsAssistantHeader)
        #expect(model.showsAssistantSwitcher)
        #expect(model.currentAssistant?.id == "assistant")
    }

    @Test func aLegacyHubWithoutARosterDoesNotShowTheSwitcher() throws {
        let model = try model(nil)
        #expect(!model.showsAssistantHeader)
        #expect(!model.showsAssistantSwitcher)
        #expect(model.currentAssistant == nil)
    }

    @Test func anEmptyRosterDoesNotShowTheSwitcher() throws {
        let model = try model(ManagerRoster(managers: [], defaultID: "assistant"))
        #expect(!model.showsAssistantHeader)
        #expect(!model.showsAssistantSwitcher)
        #expect(model.currentAssistant == nil)
    }

    @Test func aRosterWithOnlyAnInstallingAssistantDoesNotShowTheSwitcher() throws {
        let installing = HubManager(id: "m-installing", name: "安装中", online: false,
                                    installing: Date(timeIntervalSince1970: 1_800_000_000))
        let model = try model(ManagerRoster(managers: [installing], defaultID: installing.id))
        #expect(!model.showsAssistantHeader)
        #expect(!model.showsAssistantSwitcher)
        #expect(model.currentAssistant == nil)
    }

    @Test func oneInstalledAndOneInstallingAssistantKeepTheStaticHeader() throws {
        let installing = HubManager(id: "m-installing", name: "安装中", online: false,
                                    installing: Date(timeIntervalSince1970: 1_800_000_000))
        let model = try model(ManagerRoster(managers: [assistant(), installing], defaultID: "assistant"))
        #expect(model.showsAssistantHeader)
        #expect(!model.showsAssistantSwitcher)
        #expect(model.currentAssistant?.id == "assistant")
        #expect(model.managerRoster?.isMulti == false, "an installing assistant is not a second installed assistant")
    }

    @Test func multiHubWithSingleAssistantOpensSwitcherWithoutEnablingMultiManagerProtocol() throws {
        let hub = FakeHub()
        let suite = "assistant-identity-multihub-\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let model = AppModel(
            stateFolder: FileManager.default.temporaryDirectory.appending(path: "assistant-identity-" + UUID().uuidString),
            hubSelectionDefaults: defaults
        )
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.registry = HubRegistry(hubs: [
            PairedHub(id: "h1", config: ServerConfig(url: URL(string: "http://127.0.0.1:1")!, token: "t1"), group: "", hubID: "H1", hubName: "Persona Hub"),
            PairedHub(id: "h2", config: ServerConfig(url: URL(string: "http://127.0.0.1:2")!, token: "t2"), group: "g1", hubID: "H2", hubName: "devbox"),
        ])
        model.buildLinks()
        defer { for link in model.links { link.live.disconnect() } }
        model.managerRosters[""] = ManagerRoster(managers: [assistant()], defaultID: "assistant")
        model.managerRosters["g1"] = nil

        #expect(model.isMultiHub)
        #expect(model.hub?.group == "")
        #expect(model.showsAssistantHeader)
        #expect(model.showsAssistantSwitcher, "multi-hub opens the grouped switcher even on a single-assistant hub")
        #expect(model.managerRoster?.isMulti == false, "single-assistant hub protocol gates stay off")
        #expect(model.assistantManagerID == nil)
        #expect(model.assistantManager == nil)
        #expect(model.assistantScope == nil)
        #expect(model.api?.shownManager == nil)

        model.selectHub("g1")
        #expect(!model.showsAssistantHeader, "a hub without a roster still falls back to the plain header + HubSwitcher")
        #expect(!model.showsAssistantSwitcher)
        #expect(model.currentAssistant == nil)
    }

    @Test func staticHeaderHasAFlexibleLargeTextFallback() throws {
        let apple = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let source = try String(contentsOf: apple.appending(path: "Persona/Views/Assistant/AssistantSwitcher.swift"), encoding: .utf8)
        let start = try #require(source.range(of: "struct AssistantStaticHeader"))
        let end = try #require(source.range(of: "/// The sidebar's header by default",
                                            range: start.upperBound..<source.endIndex))
        let header = source[start.lowerBound..<end.lowerBound]
        #expect(header.contains("ViewThatFits(in: .horizontal)"))
        #expect(header.contains("HubSwitcher(compact: true, fitsWidth: true)"))
        #expect(header.contains(".lineLimit(2)"))
        #expect(header.contains(".minimumScaleFactor(0.8)"))

        let hub = try String(contentsOf: apple.appending(path: "Persona/DesignSystem/HubComponents.swift"), encoding: .utf8)
        #expect(hub.contains("var fitsWidth = false"))
        #expect(hub.contains(".minimumScaleFactor(0.75)"))
        #expect(hub.contains(".fixedSize(horizontal: !fitsWidth, vertical: true)"))
    }
}
