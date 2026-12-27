import Foundation
import Testing
@testable import Persona
import PersonaWire

/// #42750: a supervision review or a later decision round advances `phase`/`ask_pending`/`needs.since` while the
/// row's `updated_at` is frozen. The Core detail row must be fetched again for the new waiting state, and an unchanged
/// waiting state must keep the version dedup.
@MainActor
struct CoreDetailCacheTests {
    private let frozenUpdatedAt = "2026-12-01T00:06:00Z"

    /// The detail route echoes the row the list currently reports, so the merge guard sees a matching fingerprint.
    private final class DetailState: @unchecked Sendable {
        var phase = "working"
        var askPending = false
        var needsSince: String?
    }

    private func jsonData(_ object: [String: Any]) -> Data {
        try! JSONSerialization.data(withJSONObject: object)
    }

    private func row(phase: String, askPending: Bool, since: String?) -> TodoItem {
        var object: [String: Any] = [
            "id": "t1", "title": "Ship", "phase": phase,
            "ask_pending": askPending, "updated_at": frozenUpdatedAt
        ]
        if let since { object["needs"] = ["kind": "decision", "since": since] }
        return try! JSON.decoder.decode(TodoItem.self, from: jsonData(object))
    }

    private func taskDetailData(_ state: DetailState) -> Data {
        var task: [String: Any] = [
            "id": "t1", "title": "Ship", "phase": state.phase,
            "ask_pending": state.askPending, "updated_at": frozenUpdatedAt
        ]
        if let since = state.needsSince { task["needs"] = ["kind": "decision", "since": since] }
        return jsonData(["task": task])
    }

    private func makeStore(current: @escaping () -> TodoItem) -> TodoStore {
        let off = TodoStore.V1(isOn: { false }, features: { TodoFeatures() },
                               lookup: { _ in nil }, loadCache: { nil })
        return TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {},
                         read: { _, _ in TodosPage(list: [current()]) },
                         v1: off, pushes: .immediate)
    }

    @Test func refetchesDetailWhenWaitingStateAdvancesButUpdatedAtIsFrozen() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = [TaskRouteCapabilities.coreReadFeature]
        let detail = DetailState()
        hub.on("GET", "/api/v1/tasks/t1") { _ in taskDetailData(detail) }
        let api = hub.client

        var current = row(phase: "working", askPending: false, since: nil)
        let store = makeStore(current: { current })
        defer { store.forget() }

        await store.refresh(api: api, afterCurrent: true)
        #expect(hub.sent("GET", "/api/v1/tasks/t1").count == 1, "the working row loads its detail once")

        // The supervisor raises needs_user without bumping updated_at.
        detail.phase = "needs_you"
        detail.askPending = true
        detail.needsSince = "2026-12-01T00:35:22Z"
        current = row(phase: "needs_you", askPending: true, since: "2026-12-01T00:35:22Z")
        await store.refresh(api: api, afterCurrent: true)
        #expect(hub.sent("GET", "/api/v1/tasks/t1").count == 2,
                "the waiting fingerprint change invalidates the frozen-updated_at detail version")

        // An identical waiting summary repeats: the cached version dedups it.
        await store.refresh(api: api, afterCurrent: true)
        #expect(hub.sent("GET", "/api/v1/tasks/t1").count == 2, "an unchanged waiting state stays deduplicated")

        // The next decision round advances needs.since with the same updated_at: fetch again.
        detail.needsSince = "2026-12-01T01:02:00Z"
        current = row(phase: "needs_you", askPending: true, since: "2026-12-01T01:02:00Z")
        await store.refresh(api: api, afterCurrent: true)
        #expect(hub.sent("GET", "/api/v1/tasks/t1").count == 3,
                "a new decision round (new needs.since) fetches detail again")
    }
}
