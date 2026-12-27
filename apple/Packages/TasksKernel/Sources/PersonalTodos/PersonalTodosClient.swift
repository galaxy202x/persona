import Foundation
import PersonaWire
import TasksKernel

/// One read of the checklist: its items and, when the module sends them, the active ones by when they are due.
public struct PersonalTodoPage: Sendable {
    public let items: [PersonalTodoItem]
    public let due: TodoBoardDue?

    public init(items: [PersonalTodoItem], due: TodoBoardDue? = nil) {
        self.items = items
        self.due = due
    }

    /// Reads the module's answer, or a copy of it kept from an earlier read.
    public init(answer: Data) throws {
        let reply = try TaskTransport.decode(ListReply.self, from: answer)
        self.init(items: reply.items ?? [], due: reply.due)
    }

    private struct ListReply: Decodable {
        let items: [PersonalTodoItem]?
        let due: TodoBoardDue?
    }

    /// The module's answer cut to what is worth keeping: at most `items` of its rows, those not done before the done ones, in
    /// the module's order, and at most `bytes`, without the notes and then with fewer rows until it fits. Nil when it is no
    /// list.
    public static func kept(from answer: Data, items limit: Int, bytes: Int) -> Data? {
        guard var reply = try? JSONSerialization.jsonObject(with: answer) as? [String: Any],
              var rows = reply["items"] as? [[String: Any]] else { return nil }
        func open(_ row: [String: Any]) -> Bool { row["done_at"] == nil || row["done_at"] is NSNull }
        func cut(to count: Int) {
            guard rows.count > count else { return }
            var room = max(0, count - rows.count(where: open)), left = count
            rows = rows.filter { row in
                guard left > 0 else { return false }
                if !open(row) {
                    guard room > 0 else { return false }
                    room -= 1
                }
                left -= 1
                return true
            }
        }
        func data() -> Data? {
            reply["items"] = rows
            return try? JSONSerialization.data(withJSONObject: reply)
        }
        cut(to: limit)
        guard var out = data() else { return nil }
        if out.count > bytes {
            for i in rows.indices { rows[i]["notes"] = nil }
            out = data() ?? out
        }
        while out.count > bytes, !rows.isEmpty {
            cut(to: rows.count / 2)
            out = data() ?? out
        }
        return out.count > bytes ? nil : out
    }
}

public actor PersonalTodosClient {
    public nonisolated let manager: TaskManagerID
    private let transport: TaskTransport
    private let prefix = ["modules", "personal-todos"]

    public init(transport: TaskTransport, manager: TaskManagerID) {
        self.transport = transport
        self.manager = manager
    }

    public func list() async throws -> [PersonalTodoItem] {
        try await page().items
    }

    /// The list and, from a module that sends it (#24893), its active items by when they are due: the To-dos board's
    /// buckets in the same shape (`TodoBoardDue`), worked out by the module in the owner's time zone.
    public func page() async throws -> PersonalTodoPage {
        try await read().page
    }

    /// `page`, with the answer it was read from (`PersonalTodoPage.init(answer:)`).
    public func read() async throws -> (page: PersonalTodoPage, answer: Data) {
        let answer = try await transport.request(prefix + ["items"], manager: manager).body()
        return (try PersonalTodoPage(answer: answer), answer)
    }

    public func detail(_ id: PersonalTodoID) async throws -> PersonalTodoItem {
        try await itemReply(itemPath(id), id: id)
    }

    public func create(_ input: PersonalTodoCreate) async throws -> PersonalTodoItem {
        try await itemReply(prefix + ["items"], method: "POST", input: input)
    }

    public func edit(_ id: PersonalTodoID, _ input: PersonalTodoEdit) async throws -> PersonalTodoItem {
        try await itemReply(itemPath(id), id: id, method: "PATCH", input: input)
    }

    public func delete(_ id: PersonalTodoID) async throws {
        _ = try await transport.request(itemPath(id), method: "DELETE", manager: manager).checked()
    }

    public func markSomeday(_ id: PersonalTodoID, until: String? = nil) async throws -> PersonalTodoItem {
        try await itemReply(itemPath(id) + ["someday"], id: id, method: "PUT", input: until.map { ["until": $0] })
    }

    public func clearSomeday(_ id: PersonalTodoID) async throws -> PersonalTodoItem {
        try await itemReply(itemPath(id) + ["someday"], id: id, method: "DELETE")
    }

    public func restore(_ id: PersonalTodoID) async throws -> PersonalTodoItem {
        try await itemReply(itemPath(id) + ["restored"], id: id, method: "PUT")
    }

    public func delegate(_ id: PersonalTodoID) async throws -> TaskAddress {
        let response = try await transport.request(itemPath(id) + ["delegate"], method: "POST", manager: manager)
            .decode(DelegationReply.self)
        return TaskAddress(manager: manager, id: response.taskID)
    }

    public func handoffOffers(_ id: PersonalTodoID, allConversations: Bool = false) async throws
        -> PersonalTodoHandoffOffers {
        let query = allConversations ? [URLQueryItem(name: "handoff_conversations", value: "all")] : []
        return try await transport.request(itemPath(id) + ["handoff"], manager: manager, query: query)
            .decode(PersonalTodoHandoffOffers.self)
    }

    public func sendToMain(_ id: PersonalTodoID, text: String, clientID: String) async throws
        -> PersonalTodoHandoffResult {
        try await handoff(id, HandoffInput(text: text, clientID: clientID))
    }

    public enum RecordedDestination: String, Sendable {
        case conversation, agent
    }

    public func recordHandoff(
        _ id: PersonalTodoID, to session: PersonalTodoSession, kind: RecordedDestination, title: String?, clientID: String
    ) async throws -> PersonalTodoHandoffResult {
        try await handoff(id, HandoffInput(clientID: clientID, session: session, kind: kind.rawValue, title: title))
    }

    /// Both parameters are civil dates. The upper day bound is exclusive.
    public func calendar(from: String, to: String, showDone: Bool = false) async throws -> PersonalTodoCalendar {
        var query = [URLQueryItem(name: "from", value: from), URLQueryItem(name: "to", value: to)]
        if showDone { query.append(URLQueryItem(name: "show_done", value: "true")) }
        return try await transport.request(prefix + ["calendar"], manager: manager, query: query)
            .decode(PersonalTodoCalendar.self)
    }

    public func importReminders(_ items: [PersonalReminderImport]) async throws -> PersonalReminderImportResult {
        let body = try JSONEncoder().encode(["items": items])
        return try await transport.request(prefix + ["import", "reminders"], method: "POST", manager: manager, body: body)
            .decode(PersonalReminderImportResult.self)
    }

    private func itemPath(_ id: PersonalTodoID) -> [String] { prefix + ["items", id.rawValue] }

    private func itemReply(
        _ path: [String], id: PersonalTodoID? = nil, method: String = "GET", input: (any Encodable)? = nil
    ) async throws -> PersonalTodoItem {
        let body = try input.map { try JSONEncoder().encode($0) }
        let response = try await transport.request(path, method: method, manager: manager, body: body).decode(ItemReply.self)
        if let id, response.item.id != id { throw TaskRequestError.invalidResponse }
        return response.item
    }

    private func handoff(_ id: PersonalTodoID, _ input: HandoffInput) async throws -> PersonalTodoHandoffResult {
        let body = try JSONEncoder().encode(input)
        let response = try await transport.request(itemPath(id) + ["handoff"], method: "POST", manager: manager, body: body)
            .decode(PersonalTodoHandoffResult.self)
        guard response.item.id == id else { throw TaskRequestError.invalidResponse }
        return response
    }

    private struct ItemReply: Decodable { let item: PersonalTodoItem }
    private struct DelegationReply: Decodable {
        let taskID: TaskID
        enum CodingKeys: String, CodingKey { case taskID = "task_id" }
    }
    private struct HandoffInput: Encodable {
        var text: String?
        let clientID: String
        var session: PersonalTodoSession?
        var kind: String?
        var title: String?

        enum CodingKeys: String, CodingKey {
            case text, session, kind, title
            case clientID = "client_id"
        }
    }
}
