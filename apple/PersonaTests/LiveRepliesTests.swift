import Foundation
import Testing
@testable import Persona

/// Settings › Claude Code Settings › Live Replies (`LiveRepliesModel`, #1309) against a FakeHub: read when shown, the new
/// value at once on a change, the old one back with why on a failure, the other online computers too, no switch on an
/// older hub. The general `live-replies` route is used first; a hub without it is read/written once on the old
/// `claude-live-replies` route, and a business 404 or a network failure never falls back.
@MainActor struct LiveRepliesTests {
    private let box = MachineRef(group: "", id: "box")
    private let studio = MachineRef(group: "", id: "studio")
    private static let path = "/api/v1/machines/box/live-replies"
    private static let legacyPath = "/api/v1/machines/box/claude-live-replies"
    private static let studioPath = "/api/v1/machines/studio/live-replies"
    private static let studioLegacyPath = "/api/v1/machines/studio/claude-live-replies"

    private func make(_ hub: FakeHub, api: ((MachineRef) -> APIClient?)? = nil, toasts: @escaping (Toast) -> Void = { _ in }) -> LiveRepliesModel {
        LiveRepliesModel(ref: box, deps: .init(api: api ?? { _ in hub.client }, name: { $0.id == "studio" ? "Studio" : $0.id }, toast: toasts))
    }

    private func body(_ req: LocalRequest) throws -> [String: Bool] {
        let data = try #require(req.body)
        return try #require(try JSONSerialization.jsonObject(with: data) as? [String: Bool])
    }

    /// The hub router's pre-handler 404 shape: standard status text, no domain code.
    private func missingRoute() -> APIError {
        let text = "The requested resource was not found."
        return APIError(status: 404, message: text, rawBody: Data(text.utf8), requestPath: Self.path)
    }

    @Test func readsTheSwitchWhenShown() async {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: #"{"on":false,"engines":{"claude":false}}"#)
        let m = make(hub)
        #expect(m.on == nil)
        await m.load()
        #expect(m.on == false && m.loadError == nil && !m.unsupported)
        #expect(hub.sent("GET", Self.legacyPath).isEmpty, "the old route is not called on a new hub")
    }

    @Test func aChangeShowsAtOnceAndKeepsWhatTheHubSays() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: #"{"on":true}"#)
        var seen: Bool?
        var m: LiveRepliesModel!
        hub.on("PUT", Self.path) { _ in
            seen = m.on
            return Data(#"{"on":false}"#.utf8)
        }
        var toasts: [Toast] = []
        m = make(hub, toasts: { toasts.append($0) })
        await m.load()
        await m.set(false)
        #expect(seen == false, "the switch moved before the hub answered")
        #expect(m.on == false && m.error == nil && !m.saving)
        let put = try #require(hub.sent("PUT", Self.path).first)
        #expect(try body(put) == ["on": false])
        #expect(hub.sent("PUT", Self.legacyPath).isEmpty)
        #expect(toasts.map(\.message) == ["已保存"])
    }

    @Test func aFailedChangePutsTheOldValueBackAndSaysWhy() async {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: #"{"on":true}"#)
        hub.on("PUT", Self.path) { _ in throw APIError(status: 500, message: "写不进设置") }
        var toasts = 0
        let m = make(hub, toasts: { _ in toasts += 1 })
        await m.load()
        await m.set(false)
        #expect(m.on == true)
        #expect(m.error == "没改成：写不进设置")
        #expect(toasts == 0)
    }

    /// Apply to All Online Machines: the other computers change too; one of them failing is said by its name, and the
    /// shown one keeps its new value.
    @Test func theOtherOnlineComputersChangeToo() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: #"{"on":true}"#)
        hub.on("PUT", Self.path, json: #"{"on":false}"#)
        hub.on("PUT", Self.studioPath) { _ in throw APIError(status: 503, message: "离线") }
        var toasts = 0
        let m = make(hub, toasts: { _ in toasts += 1 })
        await m.load()
        await m.set(false, others: [studio, box])
        #expect(m.on == false)
        #expect(hub.sent("PUT", Self.path).count == 1, "the shown computer once, though it was listed again")
        let other = try #require(hub.sent("PUT", Self.studioPath).first)
        #expect(try body(other) == ["on": false])
        #expect(m.error == "Studio：离线" && toasts == 0)
    }

    @Test func allChangedSaysHowMany() async {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: #"{"on":false}"#)
        hub.on("PUT", Self.path, json: #"{"on":true}"#)
        hub.on("PUT", Self.studioPath, json: #"{"on":true}"#)
        var toasts: [Toast] = []
        let m = make(hub, toasts: { toasts.append($0) })
        await m.load()
        await m.set(true, others: [studio])
        #expect(m.on == true && m.error == nil)
        #expect(toasts.map(\.message) == ["已应用到 2 台机器"])
    }

    @Test func fallsBackToTheOldGetRouteOnceWhenTheNewOneIsAbsent() async {
        let hub = FakeHub() // new route undeclared: the router's pre-handler 404
        hub.on("GET", Self.legacyPath, json: #"{"on":false}"#)
        let m = make(hub)
        await m.load()
        #expect(m.on == false && !m.unsupported && m.loadError == nil)
        #expect(hub.sent("GET", Self.path).count == 1)
        #expect(hub.sent("GET", Self.legacyPath).count == 1)
    }

    @Test func fallsBackToTheOldPutRouteOnceWhenTheNewOneIsAbsent() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: #"{"on":true}"#)
        hub.on("GET", Self.legacyPath, json: #"{"on":true}"#)
        hub.on("PUT", Self.legacyPath, json: #"{"on":false}"#)
        let m = make(hub)
        await m.load()
        await m.set(false)
        #expect(m.on == false && m.error == nil)
        let legacyPut = try #require(hub.sent("PUT", Self.legacyPath).first)
        #expect(try body(legacyPut) == ["on": false])
        #expect(hub.sent("PUT", Self.path).count == 1, "the new route was tried first and once")
    }

    @Test func aRouter405OnTheNewRouteAlsoFallsBack() async {
        let hub = FakeHub()
        let text = "Method Not Allowed"
        hub.on("GET", Self.path) { _ in
            throw APIError(status: 405, message: text, rawBody: Data(text.utf8), requestPath: Self.path)
        }
        hub.on("GET", Self.legacyPath, json: #"{"on":true}"#)
        let m = make(hub)
        await m.load()
        #expect(m.on == true && m.loadError == nil)
    }

    @Test func aBusiness404SuchAsAnUnknownComputerDoesNotFallBack() async {
        let hub = FakeHub()
        hub.on("GET", Self.path) { _ in
            throw APIError(status: 404, message: "This computer does not exist.",
                           fields: ["code": "not_found"], requestPath: Self.path)
        }
        let m = make(hub)
        await m.load()
        #expect(m.on == nil && !m.unsupported)
        #expect(m.loadError?.contains("This computer does not exist.") == true)
        #expect(hub.sent("GET", Self.legacyPath).isEmpty, "a handler 404 is a real refusal, not a missing route")
    }

    @Test func aNetworkFailureDoesNotFallBack() async {
        let hub = FakeHub()
        hub.on("GET", Self.path) { _ in throw URLError(.timedOut) }
        let m = make(hub)
        await m.load()
        #expect(m.on == nil && !m.unsupported && m.loadError != nil)
        #expect(hub.sent("GET", Self.legacyPath).isEmpty)
    }

    @Test func anOlderHubHasNoSwitch() async {
        let hub = FakeHub() // neither route: the router's pre-handler 404 twice
        let m = make(hub)
        await m.load()
        #expect(m.unsupported && m.on == nil && m.loadError == nil)
        await m.set(false)
        #expect(hub.sent("PUT", Self.path).isEmpty && hub.sent("PUT", Self.legacyPath).isEmpty)
    }

    @Test func aReadThatFailsSaysSoAndRetryClearsIt() async {
        let hub = FakeHub()
        var fail = true
        hub.on("GET", Self.path) { _ in
            if fail { throw URLError(.timedOut) }
            return Data(#"{"on":true}"#.utf8)
        }
        let m = make(hub)
        await m.load()
        #expect(m.on == nil && m.loadError == "读不到这台电脑的设置：连不上 Persona 服务器")
        fail = false
        await m.load()
        #expect(m.on == true && m.loadError == nil)
    }

    @Test func notConnectedToItsHubSaysSo() async {
        let m = make(FakeHub(), api: { _ in nil })
        await m.load()
        #expect(m.loadError == "还没连上这台电脑所在的 Persona 服务器" && m.on == nil)
    }

    @Test func aCancelledReadSaysNothing() async {
        let hub = FakeHub()
        hub.on("GET", Self.path) { _ in throw CancellationError() }
        let m = make(hub)
        await m.load()
        #expect(m.on == nil && m.loadError == nil && !m.unsupported)
    }
}
