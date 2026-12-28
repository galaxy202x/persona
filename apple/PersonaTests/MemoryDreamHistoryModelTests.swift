import Foundation
import PersonaWire
import Testing
@testable import Persona

private actor MemoryDreamGate {
    private var entered = false
    private var enteredContinuation: CheckedContinuation<Void, Never>?
    private var releaseContinuation: CheckedContinuation<Void, Never>?

    func pause() async {
        entered = true
        enteredContinuation?.resume()
        enteredContinuation = nil
        await withCheckedContinuation { releaseContinuation = $0 }
    }

    func waitUntilEntered() async {
        if entered { return }
        await withCheckedContinuation { enteredContinuation = $0 }
    }

    func release() {
        releaseContinuation?.resume()
        releaseContinuation = nil
    }
}

@MainActor
struct MemoryDreamHistoryModelTests {
    private static let path = "/api/v1/assistant/memory/dreams"

    private static func statusJSON(undo: String, includeSecond: Bool = false) -> String {
        let second = includeSecond
            ? #",{"id":"8-feedface","kind":"communication_style","state":"no_change","started_at":"2026-01-02T00:00:00Z"}"#
            : ""
        return """
        {
          "current": {"state": "off", "reason": "disabled"},
          "last": {
            "id": "7-deadbeef",
            "kind": "preferences",
            "state": "changed",
            "started_at": "2026-01-01T00:00:00Z",
            "finished_at": "2026-01-01T00:01:00Z",
            "change": {"summary": "Saved a preference", "undo": "\(undo)"}
          },
          "history": [
            {
              "id": "7-deadbeef",
              "kind": "preferences",
              "state": "changed",
              "started_at": "2026-01-01T00:00:00Z",
              "finished_at": "2026-01-01T00:01:00Z",
              "change": {"summary": "Saved a preference", "undo": "\(undo)"}
            }
            \(second)
          ]
        }
        """
    }

    private static func model(_ hub: FakeHub) -> MemoryDreamHistoryModel {
        MemoryDreamHistoryModel(deps: AssistantDeps(
            api: { hub.client }, report: { _ in }, toast: { _ in }, open: { _ in }))
    }

    @Test func loadDecodesStatusAndClearsFlags() async {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: Self.statusJSON(undo: "available", includeSecond: true))
        let model = Self.model(hub)
        await model.load()
        #expect(model.status?.current.state == .off)
        #expect(model.status?.history.count == 2)
        #expect(model.status?.last?.id.rawValue == "7-deadbeef")
        #expect(model.status?.history.first?.change?.undo == .available)
        #expect(model.unavailable == false)
        #expect(model.failed == false)
        #expect(model.saving == false)
    }

    @Test func loadMarksMissingRoutesUnavailableWithoutFailing() async {
        for status in [404, 405] {
            let hub = FakeHub()
            hub.on("GET", Self.path) { _ in throw APIError(status: status, message: "missing") }
            let model = Self.model(hub)
            await model.load()
            #expect(model.unavailable == true)
            #expect(model.failed == false)
            #expect(model.status == nil)

            hub.on("GET", Self.path, json: Self.statusJSON(undo: "available"))
            await model.load()
            #expect(model.unavailable == false)
            #expect(model.failed == false)
            #expect(model.status != nil)
        }
    }

    @Test func loadFailureMarksFailedAndRetryRecovers() async {
        let hub = FakeHub()
        hub.on("GET", Self.path) { _ in throw APIError(status: 500, message: "boom") }
        let model = Self.model(hub)
        await model.load()
        #expect(model.failed == true)
        #expect(model.unavailable == false)
        #expect(model.status == nil)

        hub.on("GET", Self.path) { _ in throw URLError(.badServerResponse) }
        await model.load()
        #expect(model.failed == true)
        #expect(model.unavailable == false)

        hub.on("GET", Self.path, json: Self.statusJSON(undo: "available"))
        await model.load()
        #expect(model.failed == false)
        #expect(model.unavailable == false)
        #expect(model.status?.last?.id.rawValue == "7-deadbeef")
    }

    @Test func cancelledLoadLeavesStatusAndFlagsAlone() async {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: Self.statusJSON(undo: "available"))
        let model = Self.model(hub)
        await model.load()
        let before = model.status
        #expect(before != nil)

        hub.on("GET", Self.path) { _ in throw CancellationError() }
        await model.load()
        #expect(model.status == before)
        #expect(model.failed == false)
        #expect(model.unavailable == false)

        let empty = FakeHub()
        empty.on("GET", Self.path) { _ in throw URLError(.cancelled) }
        let fresh = Self.model(empty)
        await fresh.load()
        #expect(fresh.status == nil)
        #expect(fresh.failed == false)
        #expect(fresh.unavailable == false)
    }

    @Test func undoRejectsInvalidAndUnknownIDsWithoutPosting() async {
        let hub = FakeHub()
        let body = """
        {
          "current": {"state": "off"},
          "history": [
            {"id": "7-DEADBEEF", "kind": "preferences", "state": "changed", "started_at": "2026-01-01T00:00:00Z", "change": {"undo": "available"}}
          ]
        }
        """
        hub.on("GET", Self.path, json: body)
        let model = Self.model(hub)
        await model.load()
        #expect(model.status?.history.count == 1)

        await model.undo(MemoryDreamOperationID("7-DEADBEEF"))
        await model.undo(MemoryDreamOperationID("9-abcdef"))
        await model.undo(MemoryDreamOperationID("bad id"))
        #expect(hub.sent("POST", "\(Self.path)/7-DEADBEEF/undo").isEmpty)
        #expect(hub.sent("POST", "\(Self.path)/9-abcdef/undo").isEmpty)
        #expect(model.saving == false)
        #expect(model.failed == false)
    }

    @Test func undoSuccessReplacesStatusAndClearsSaving() async {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: Self.statusJSON(undo: "available"))
        hub.on("POST", "\(Self.path)/7-deadbeef/undo", json: Self.statusJSON(undo: "undone"))
        let model = Self.model(hub)
        await model.load()
        await model.undo(MemoryDreamOperationID("7-deadbeef"))
        #expect(hub.sent("POST", "\(Self.path)/7-deadbeef/undo").count == 1)
        #expect(model.status?.history.first?.change?.undo == .undone)
        #expect(model.saving == false)
        #expect(model.failed == false)
    }

    @Test func undoFailureReloadsAndMarksFailedWhenStillAvailable() async {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: Self.statusJSON(undo: "available"))
        hub.on("POST", "\(Self.path)/7-deadbeef/undo") { _ in throw APIError(status: 500, message: "boom") }
        let model = Self.model(hub)
        await model.load()
        await model.undo(MemoryDreamOperationID("7-deadbeef"))
        #expect(hub.sent("GET", Self.path).count == 2)
        #expect(model.failed == true)
        #expect(model.saving == false)
        #expect(model.status?.history.first?.change?.undo == .available)

        hub.on("POST", "\(Self.path)/7-deadbeef/undo", json: Self.statusJSON(undo: "undone"))
        await model.undo(MemoryDreamOperationID("7-deadbeef"))
        #expect(model.failed == false)
        #expect(model.saving == false)
        #expect(model.status?.history.first?.change?.undo == .undone)
    }

    @Test func undoFailureDoesNotMarkFailedWhenTheChangeIsPending() async {
        let hub = FakeHub()
        var postAttempted = false
        hub.on("GET", Self.path) { _ in
            Data(Self.statusJSON(undo: postAttempted ? "pending" : "available").utf8)
        }
        hub.on("POST", "\(Self.path)/7-deadbeef/undo") { _ in
            postAttempted = true
            throw APIError(status: 500, message: "boom")
        }
        let model = Self.model(hub)
        await model.load()
        #expect(model.status?.history.first?.change?.undo == .available)
        await model.undo(MemoryDreamOperationID("7-deadbeef"))
        #expect(hub.sent("GET", Self.path).count == 2)
        #expect(model.failed == false)
        #expect(model.saving == false)
        #expect(model.status?.history.first?.change?.undo == .pending)
    }

    @Test func pollDuringUndoFailureRecoveryCannotSwallowTheFailure() async {
        let hub = FakeHub()
        let gate = MemoryDreamGate()
        var reads = 0
        hub.onAsync("GET", Self.path) { _ in
            reads += 1
            if reads == 1 { return Data(Self.statusJSON(undo: "available").utf8) }
            await gate.pause()
            return Data(Self.statusJSON(undo: "available").utf8)
        }
        hub.on("POST", "\(Self.path)/7-deadbeef/undo") { _ in throw APIError(status: 500, message: "boom") }
        let model = Self.model(hub)
        await model.load()
        let pending = Task { await model.undo(MemoryDreamOperationID("7-deadbeef")) }
        await gate.waitUntilEntered()
        #expect(model.saving == true)
        await model.load()
        #expect(hub.sent("GET", Self.path).count == 2)
        await gate.release()
        await pending.value
        #expect(model.failed == true)
        #expect(model.saving == false)
        #expect(model.status?.history.first?.change?.undo == .available)
        #expect(hub.sent("GET", Self.path).count == 2)
    }

    @Test func undoFailureMarksFailedWhenTheRunDisappears() async {
        let hub = FakeHub()
        var reloaded = false
        hub.on("GET", Self.path) { _ in
            if reloaded {
                return Data(#"{"current":{"state":"off"},"history":[]}"#.utf8)
            }
            return Data(Self.statusJSON(undo: "available").utf8)
        }
        hub.on("POST", "\(Self.path)/7-deadbeef/undo") { _ in
            reloaded = true
            throw APIError(status: 500, message: "boom")
        }
        let model = Self.model(hub)
        await model.load()
        await model.undo(MemoryDreamOperationID("7-deadbeef"))
        #expect(hub.sent("GET", Self.path).count == 2)
        #expect(model.failed == true)
        #expect(model.saving == false)
        #expect(model.status?.history.isEmpty == true)
    }

    @Test func cancelledUndoKeepsStatusSilentAndDoesNotReload() async {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: Self.statusJSON(undo: "available"))
        hub.on("POST", "\(Self.path)/7-deadbeef/undo") { _ in throw CancellationError() }
        let model = Self.model(hub)
        await model.load()
        let before = model.status

        await model.undo(MemoryDreamOperationID("7-deadbeef"))
        #expect(model.status == before)
        #expect(model.saving == false)
        #expect(model.failed == false)
        #expect(hub.sent("GET", Self.path).count == 1)

        hub.on("POST", "\(Self.path)/7-deadbeef/undo") { _ in throw URLError(.cancelled) }
        await model.undo(MemoryDreamOperationID("7-deadbeef"))
        #expect(model.status == before)
        #expect(model.saving == false)
        #expect(model.failed == false)
        #expect(hub.sent("GET", Self.path).count == 1)
    }

    @Test func undoFailureDoesNotMarkAResetStateFailed() async {
        let hub = FakeHub()
        let gate = MemoryDreamGate()
        var reads = 0
        hub.onAsync("GET", Self.path) { _ in
            reads += 1
            if reads == 1 { return Data(Self.statusJSON(undo: "available").utf8) }
            await gate.pause()
            return Data(Self.statusJSON(undo: "available").utf8)
        }
        hub.on("POST", "\(Self.path)/7-deadbeef/undo") { _ in throw APIError(status: 500, message: "boom") }
        let model = Self.model(hub)
        await model.load()
        let pending = Task { await model.undo(MemoryDreamOperationID("7-deadbeef")) }
        await gate.waitUntilEntered()
        model.reset()
        await gate.release()
        await pending.value
        #expect(model.status == nil)
        #expect(model.failed == false)
        #expect(model.saving == false)
    }

    @Test func resetDiscardsALateLoadAnswer() async {
        let hub = FakeHub()
        let gate = MemoryDreamGate()
        hub.onAsync("GET", Self.path) { _ in
            await gate.pause()
            return Data(Self.statusJSON(undo: "available").utf8)
        }
        let model = Self.model(hub)
        let pending = Task { await model.load() }
        await gate.waitUntilEntered()
        model.reset()
        await gate.release()
        await pending.value
        #expect(model.status == nil)
        #expect(model.failed == false)
        #expect(model.unavailable == false)
        #expect(model.saving == false)
    }

    @Test func concurrentLoadsKeepTheLatestAnswer() async {
        let hub = FakeHub()
        let gate = MemoryDreamGate()
        var reads = 0
        hub.onAsync("GET", Self.path) { _ in
            reads += 1
            if reads == 1 {
                await gate.pause()
                return Data(Self.statusJSON(undo: "available").utf8)
            }
            return Data(Self.statusJSON(undo: "pending", includeSecond: true).utf8)
        }
        let model = Self.model(hub)
        let first = Task { await model.load() }
        await gate.waitUntilEntered()
        await model.load()
        #expect(model.status?.history.count == 2)
        #expect(model.status?.history.first?.change?.undo == .pending)
        await gate.release()
        await first.value
        #expect(model.status?.history.count == 2)
        #expect(model.status?.history.first?.change?.undo == .pending)
        #expect(model.failed == false)
    }
}
