import Foundation
import PersonaWire
import PersonalTodos
import TasksKernel
import Testing

/// The copy of the personal list a host keeps (`PersonalTodoPage.kept`), and a store that starts from one.
@MainActor
struct PersonalTodosKeptTests {
    private func row(_ id: Int, done: Bool = false, notes: String? = nil) -> String {
        let end = done ? #","done_at":"\#(stamp)""# : ""
        let note = notes.map { #","notes":"\#($0)""# } ?? ""
        return #"{"id":"pt_\#(id)","title":"Item \#(id)","created_at":"\#(stamp)","updated_at":"\#(stamp)"\#(end)\#(note)}"#
    }

    private func list(_ rows: [String]) -> Data {
        Data(#"{"items":[\#(rows.joined(separator: ","))],"due":{"groups":[]},"something_new":1}"#.utf8)
    }

    private func ids(_ data: Data?) throws -> [String] { try PersonalTodoPage(answer: #require(data)).items.map(\.id.rawValue) }

    @Test func whatIsKeptIsBounded() throws {
        let rows = (0..<10).map { row($0, done: $0.isMultiple(of: 2), notes: String(repeating: "n", count: 200)) }
        #expect(try ids(PersonalTodoPage.kept(from: list(rows), items: 10, bytes: 1 << 20)).count == 10)
        #expect(try ids(PersonalTodoPage.kept(from: list(rows), items: 7, bytes: 1 << 20)) == ["pt_0", "pt_1", "pt_2", "pt_3", "pt_5", "pt_7", "pt_9"],
                "what is not done first, in the module's order")
        #expect(try ids(PersonalTodoPage.kept(from: list(rows), items: 3, bytes: 1 << 20)) == ["pt_1", "pt_3", "pt_5"])
        let small = try #require(PersonalTodoPage.kept(from: list(rows), items: 10, bytes: 2000))
        #expect(small.count <= 2000 && !String(decoding: small, as: UTF8.self).contains("nnn"), "without the notes")
        #expect(try ids(small).count == 10)
        let tiny = try #require(PersonalTodoPage.kept(from: list(rows), items: 10, bytes: 400))
        #expect(try tiny.count <= 400 && !ids(tiny).isEmpty)
        #expect(PersonalTodoPage.kept(from: Data("no list".utf8), items: 10, bytes: 100) == nil)
    }

    @Test func aStoreStartsFromACopyAndReadsOnceConnected() async throws {
        let day = Date(timeIntervalSince1970: 1_790_000_000)
        let store = PersonalTodosStore(manager: primary, kept: try PersonalTodoPage(answer: list([row(1)])), readAt: day)
        #expect(store.list.value?.map(\.title) == ["Item 1"] && store.readAt == day && !store.isRead)
        await store.send(.refresh)
        await store.send(.openDetail(TodoID("pt_1")))
        #expect(store.list.value?.count == 1 && !store.list.isLoading, "nobody to ask yet")
        #expect(store.detail.value?.title == "Item 1", "what the list knows of it")
        await store.send(.closeDetail)

        let hub = StubHub([StubResponse(json: String(decoding: list([row(1), row(2)]), as: UTF8.self))])
        var answers: [Data] = []
        store.onRead = { answers.append($0) }
        store.connect(PersonalTodosClient(transport: hub.transport, manager: secondary))
        await store.send(.refresh)
        #expect(await hub.requests.isEmpty, "another assistant's client is not this list's")
        store.connect(PersonalTodosClient(transport: hub.transport, manager: primary))
        await store.send(.refresh)
        #expect(store.list.value?.count == 2 && store.isRead && store.readAt != day)
        #expect(try answers.map { try PersonalTodoPage(answer: $0).items.count } == [2])

        store.disconnect(TaskRequestError.invalidResponse)
        var asks = 0
        store.onAsk = { asks += 1 }
        await store.send(.refresh)
        #expect(asks == 1, "nobody to read from: the host is asked to find out again")
        guard case .failed(_, let previous?) = store.list else { Issue.record("the list went"); return }
        #expect(previous.count == 2 && !store.isRead)
    }

    /// An item opened with nobody to ask is read once when there is somebody, and says why while there is not.
    @Test func anItemOpenedTooEarlyIsReadOnce() async throws {
        let store = PersonalTodosStore(manager: primary, kept: try PersonalTodoPage(answer: list([row(1)])), readAt: .now)
        await store.send(.openDetail(TodoID("pt_1")))
        store.disconnect(TaskRequestError.invalidResponse)
        guard case .failed(_, let own?) = store.detail else { Issue.record("no reason said"); return }
        #expect(own.title == "Item 1")
        let hub = StubHub([StubResponse(json: #"{"item":\#(row(1, notes: "more"))}"#)])
        store.connect(PersonalTodosClient(transport: hub.transport, manager: primary))
        for _ in 0..<400 where store.detail.value?.notes == nil { try await Task.sleep(for: .milliseconds(5)) }
        #expect(store.detail.value?.notes == "more")
        store.connect(PersonalTodosClient(transport: hub.transport, manager: primary))
        try await Task.sleep(for: .milliseconds(50))
        #expect(await hub.requests.count == 1)
    }
}
