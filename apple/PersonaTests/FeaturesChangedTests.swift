import Foundation
import PersonaModuleAPI
import PersonaWire
import Testing
@testable import Persona

/// `features_changed` replaces what the hello said of the hub's features and the public layout's owner while the socket
/// stays up, so an assistant that connects after the app is not reported away until the next reconnect (#28869).
@Suite(.serialized)
@MainActor
struct FeaturesChangedTests {
    private static let owner = #"{"kind":"hub_public","hub_scope":"example-hub","manager_id":"layout-manager"}"#
    private let copy = UIPlacementID("core/message.copy")
    private let footer = MessageFooterPlacement.region.id

    private func frame(_ type: String, _ features: String...) -> Data {
        let list = features.map { "\"\($0)\"" }.joined(separator: ",")
        return Data(#"{"type":"\#(type)","hub_id":"example-hub","features":[\#(list)],"ui_placements_owner":\#(Self.owner)}"#.utf8)
    }

    private func until(_ what: () -> Bool) async throws {
        for _ in 0..<500 where !what() { try await Task.sleep(for: .milliseconds(10)) }
        try #require(what())
    }

    private func connected(_ hub: FakeHub) async throws -> (model: AppModel, link: HubLink, socket: SyncSocket) {
        let baseline = #"[{"region_id":"core/message.footer","scope":"global","entries":[{"id":"core/message.copy","binding":{"hosts":["ios"]},"visibility":"more"}]}]"#
        hub.on("GET", UIPlacementHello.path, json: #"""
        {"layout":{"owner":\#(Self.owner),"revision":"first","baseline":\#(baseline),"overrides":[]},
         "recommendation":{"digest":"example","baseline":\#(baseline)}}
        """#)
        let folder = FileManager.default.temporaryDirectory.appending(path: "features-changed-" + UUID().uuidString)
        let model = AppModel(stateFolder: folder)
        let socket = SyncSocket()
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { socket })
        LiveConnection.makeLocal = nil
        model.connectOnly(.demo)
        try await until { socket.deliver != nil }
        return (model, try #require(model.hub), socket)
    }

    @Test func theSocketAndTheClientHelloAskForIt() async throws {
        let live = LiveConnection()
        let socket = SyncSocket()
        var said: [String] = []
        socket.onReceive = { if $0["type"] as? String == "client_hello" { said = $0["features"] as? [String] ?? [] } }
        live.makeLocalForTests = { socket }
        live.usesUIPlacements = true
        live.connect(.demo)
        try await until { socket.deliver != nil }
        socket.deliver?(frame("hello"))
        #expect(said.contains("features_changed"))
        let query = LiveConnection.queryItems(EventCursor(), uiPlacements: true).first?.value
        #expect(query?.split(separator: ",").contains("features_changed") == true)
        live.disconnect()
    }

    @Test func aLateAssistantUnlocksTheLayoutAndALeavingOneKeepsItOnScreen() async throws {
        let hub = FakeHub()
        let (model, link, socket) = try await connected(hub)
        defer { withExtendedLifetime(model) {} } // the link's event handler holds the model weakly
        func reads() -> Int { hub.sent("GET", UIPlacementHello.path).count }
        func status() -> UIPlacementReader.Status { link.uiPlacements.editor(in: footer).status }

        socket.deliver?(frame("hello", "example"))
        #expect(status() == .unavailable)
        #expect(reads() == 0)

        socket.deliver?(frame("features_changed", UIPlacementHello.feature, "agent_autoname"))
        #expect(link.features == [UIPlacementHello.feature, "agent_autoname"])
        try await until { status() == .ready }
        #expect(reads() == 1)
        let shown = try #require(link.uiPlacementProjection(in: footer))
        #expect(shown.visibility(of: copy) == .more)

        // Another feature comes: the layout is neither read again nor locked.
        socket.deliver?(frame("features_changed", UIPlacementHello.feature, "example"))
        #expect(link.features.contains("example"))
        #expect(status() == .ready)

        socket.deliver?(frame("features_changed"))
        #expect(link.features.isEmpty)
        #expect(status() == .unavailable)
        #expect(link.uiPlacementProjection(in: footer) == shown)
        #expect(reads() == 1)

        socket.deliver?(frame("features_changed", UIPlacementHello.feature))
        #expect(link.uiPlacementProjection(in: footer) == shown)
        try await until { status() == .ready }
        #expect(reads() == 2)
        link.live.disconnect()
    }

    @Test func itSaysNothingBeforeThisConnectionsHello() {
        let link = HubLink(group: "", config: ServerConfig(url: URL(string: "https://fake.invalid")!, token: "t"),
                           pins: PinsStore(deps: .init(api: { nil }, report: { _ in }, suffix: "")))
        #expect(!link.featuresChanged([UIPlacementHello.feature], uiPlacementsOwner: nil))
        #expect(link.features.isEmpty)
    }
}
