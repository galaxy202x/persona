import Foundation
import PersonaWire
import XCTest
@testable import PersonaMacKit

@MainActor
final class PublicLayoutTests: XCTestCase {
    private let region = UIPlacementRegionID("core/conversation.header")
    private let entry = UIPlacementID("core/conversation.terminal")
    private let owner = #"{"kind":"hub_public","hub_scope":"example","manager_id":"layout"}"#

    private func frame(_ type: String, _ features: String...) -> String {
        let list = features.map { "\"\($0)\"" }.joined(separator: ",")
        return #"{"type":"\#(type)","protocol":1,"features":[\#(list)],"ui_placements_owner":\#(owner)}"#
    }

    /// The assistant connects after the app, leaves and comes back, all on one connection.
    func testTheLayoutFollowsItsOwnerWithoutAReconnect() async throws {
        let baseline = #"[{"region_id":"core/conversation.header","scope":"global","entries":[{"id":"core/conversation.terminal","binding":{"hosts":["macos"]},"visibility":"more"}]}]"#
        let answer = #"{"layout":{"owner":\#(owner),"revision":"first","baseline":\#(baseline),"overrides":[]},"recommendation":{"digest":"example","baseline":\#(baseline)}}"#
        let transport = MockTransport([(200, answer), (200, answer)])
        let client = HubClient(base: URL(string: "https://hub.example.com")!, token: "t", transport: transport)
        let reader = UIPlacementReader(scope: .mac, region: UIPlacementRegion(id: region, entries: [entry]))
        let socket = HubSocket(client: client, pin: nil)
        var sent: [String] = []
        socket.sendFrame = { sent.append($0) }
        socket.onEvent = { reader.follow($0, client: client) }
        func settle(_ status: UIPlacementReader.Status) async throws {
            for _ in 0..<200 where reader.editor(for: entry).status != status { try await Task.sleep(for: .milliseconds(10)) }
            XCTAssertEqual(reader.editor(for: entry).status, status)
        }

        socket.handleIncomingText(frame("hello"))
        XCTAssertTrue(MacClientFeatures.socket.contains("features_changed"))
        XCTAssertTrue(try XCTUnwrap(sent.first).contains("features_changed"))
        try await settle(.unavailable)
        XCTAssertTrue(transport.requests.isEmpty)

        socket.handleIncomingText(frame("features_changed", "ui_placements_v1", "modules", "tasks_contracts_v1", "module.personal-todos"))
        XCTAssertEqual(client.taskRouteFeatures.personalTodosRoute, .module)
        try await settle(.ready)
        let shown = try XCTUnwrap(reader.currentProjection(in: region))

        socket.handleIncomingText(frame("features_changed", "ui_placements_v1"))
        XCTAssertEqual(reader.editor(for: entry).status, .ready)
        XCTAssertEqual(transport.requests.count, 1)

        socket.handleIncomingText(frame("features_changed"))
        try await settle(.unavailable)
        XCTAssertEqual(reader.currentProjection(in: region), shown)

        socket.handleIncomingText(frame("features_changed", "ui_placements_v1"))
        XCTAssertEqual(reader.currentProjection(in: region), shown)
        try await settle(.ready)
        XCTAssertEqual(transport.requests.count, 2)
    }
}
