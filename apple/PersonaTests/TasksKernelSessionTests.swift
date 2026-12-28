import Foundation
import PersonaWire
import PersonalTodos
import SwiftUI
import TasksKernel
import Testing
import UIKit
@testable import Persona

/// Unit tests for the iOS TasksKernel & Personal To-dos GA integration layer (#23382, #31885):
/// thin `TaskTransport` adapter, capability negotiation & upgrade/unknown guards, store lifecycle (scope switch + teardown),
/// Core write commands (with strict blind-write prevention), and Personal To-dos CRUD/calendar/delegation.
@MainActor
struct TasksKernelSessionTests {
    private actor MockHTTP {
        struct Captured: Sendable {
            let method: String
            let url: URL
            let managerHeader: String?
            let opID: String?
            let ifNoneMatch: String?
            let body: Data?
        }

        private(set) var requests: [Captured] = []
        private var handlers: [String: @Sendable (URLRequest) throws -> (Int, [String: String], Data)] = [:]

        func on(_ method: String, _ path: String, status: Int = 200, headers: [String: String] = [:], json: String) {
            let key = "\(method) \(path)"
            let data = Data(json.utf8)
            handlers[key] = { _ in (status, headers, data) }
        }

        func on(_ method: String, _ path: String, handler: @escaping @Sendable (URLRequest) throws -> (Int, [String: String], Data)) {
            handlers["\(method) \(path)"] = handler
        }

        func handle(_ request: URLRequest) throws -> (Data, HTTPURLResponse) {
            let method = request.httpMethod ?? "GET"
            let url = request.url ?? URL(string: "https://hub.example")!
            requests.append(Captured(
                method: method,
                url: url,
                managerHeader: request.value(forHTTPHeaderField: "X-Persona-Manager"),
                opID: request.value(forHTTPHeaderField: "X-Persona-Op-Id"),
                ifNoneMatch: request.value(forHTTPHeaderField: "If-None-Match"),
                body: request.httpBody
            ))
            let key = "\(method) \(url.path)"
            guard let handler = handlers[key] else {
                let response = HTTPURLResponse(url: url, statusCode: 404, httpVersion: nil, headerFields: nil)!
                return (Data(#"{"code":"not_found","error":"unhandled route"}"#.utf8), response)
            }
            let (status, headers, data) = try handler(request)
            let response = HTTPURLResponse(url: url, statusCode: status, httpVersion: nil, headerFields: headers)!
            return (data, response)
        }

        nonisolated func makeTransport() -> TaskTransport {
            TaskTransport(baseURL: URL(string: "https://hub.example")!) { request in
                try await self.handle(request)
            }
        }
    }

    private static let fullRosterJSON = #"""
    {
      "default": "assistant",
      "managers": [
        {
          "id": "assistant",
          "online": true,
          "tasks_contracts_v1": true,
          "tasks_write_routes_v1": true,
          "module_features": ["modules", "module.personal-todos"]
        },
        {
          "id": "work",
          "online": true,
          "tasks_contracts_v1": true,
          "tasks_write_routes_v1": true,
          "module_features": ["modules", "module.personal-todos"]
        }
      ]
    }
    """#

    private static let legacyRosterJSON = #"""
    {
      "default": "assistant",
      "managers": [
        {
          "id": "assistant",
          "online": true
        }
      ]
    }
    """#

    private static let coreListJSON = #"""
    {
      "tasks": [
        {
          "id": "task_1",
          "manager": "assistant",
          "title": "Review release checklist",
          "phase": "needs_you",
          "updated_at": "2026-12-05T10:00:00Z"
        }
      ],
      "counts": { "open": 1, "closed": 0, "needs_you": 1 }
    }
    """#

    private static let coreDetailJSON = #"""
    {
      "task": {
        "id": "task_1",
        "manager": "assistant",
        "title": "Review release checklist",
        "phase": "needs_you",
        "updated_at": "2026-12-05T10:00:00Z",
        "notes": "Check dark mode",
        "created_at": "2026-12-05T09:00:00Z",
        "quiet": false,
        "agents": []
      },
      "criteria": [],
      "rounds": [],
      "decisions": []
    }
    """#

    private static let personalListJSON = #"""
    {
      "items": [
        {
          "id": "pt_1",
          "title": "Buy coffee beans",
          "created_at": "2026-12-05T08:00:00Z",
          "updated_at": "2026-12-05T08:30:00Z",
          "due_date": "2026-12-06",
          "priority": "high"
        }
      ]
    }
    """#

    @Test func transportAdapterPreservesManagerHeaderAndAuthorizesRequests() async throws {
        let baseConfig = ServerConfig(url: URL(string: "https://hub.example/sub")!, token: "secret-token")
        let tunnelConfig = ServerConfig(url: URL(string: "https://tunnel.example/base")!, token: "routed-token")
        var api = APIClient(config: baseConfig)
        api.requestRoute = { tunnelConfig }

        actor Box {
            var seen: [URLRequest] = []
            func append(_ req: URLRequest) { seen.append(req) }
        }
        let box = Box()

        let transport = TasksKernelTransportAdapter.make(api: api) { req in
            await box.append(req)
            let response = HTTPURLResponse(
                url: req.url!,
                statusCode: 200,
                httpVersion: nil,
                headerFields: ["X-Persona-Tasks-Revision": "rev-1"]
            )!
            return (Data(#"{"revision":"rev-1"}"#.utf8), response)
        }

        let client = CoreTasksClient(transport: transport)
        // Fleet read omits X-Persona-Manager.
        _ = try await client.revision(scope: .all)
        // Manager-scoped read preserves X-Persona-Manager.
        _ = try await client.revision(scope: .manager(TaskManagerID("work")))

        let captured = await box.seen
        #expect(captured.count == 2)
        #expect(captured[0].url?.absoluteString == "https://tunnel.example/base/api/v1/tasks/revision")
        #expect(captured[0].value(forHTTPHeaderField: "Authorization") == "Bearer routed-token")
        #expect(captured[0].value(forHTTPHeaderField: "X-Persona-Manager") == nil)
        #expect(captured[1].value(forHTTPHeaderField: "X-Persona-Manager") == "work")
    }

    @Test func discoveryActivatesIsolatedStoresAndShowsUpgradeGuidanceOnLegacyHub() async {
        let mock = MockHTTP()
        await mock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON)
        await mock.on("GET", "/api/v1/tasks", headers: ["X-Persona-Tasks-Revision": "rev-a"], json: Self.coreListJSON)
        await mock.on("GET", "/api/v1/modules/personal-todos/items", json: Self.personalListJSON)

        let session = TasksKernelSession(kept: .forTests())
        session.configure(.init(makeTransport: { _ in TaskTransport(baseURL: URL(string: "https://hub.example")!) { req in
            try await mock.handle(req)
        }}, toast: { _ in }))

        let scopeA = TasksKernelScopeKey(
            group: "",
            hubURL: "https://hub.example",
            tokenFingerprint: "tok-a",
            scope: .manager(TaskManagerID("assistant"))
        )
        await session.activate(
            scopeKey: scopeA,
            helloFeatures: ["tasks_contracts_v1", "tasks_write_routes_v1", "modules", "module.personal-todos"]
        )

        #expect(session.discoveryLoaded)
        #expect(session.state == .active)
        #expect(session.coreAccess == .readWrite)
        #expect(session.canWriteCore)
        #expect(session.personalAccess == .available)
        #expect(session.coreStore?.list.value?.rows.map(\.id) == [TaskID("task_1")])
        #expect(session.personalStore?.list.value?.map(\.id) == [PersonalTodoID("pt_1")])

        // Scope switch resets old stores and shows read-only upgrade guidance on an older Hub without tasks_contracts_v1.
        let legacyMock = MockHTTP()
        await legacyMock.on("GET", "/api/v1/managers", json: Self.legacyRosterJSON)
        session.configure(.init(makeTransport: { _ in TaskTransport(baseURL: URL(string: "https://old.example")!) { req in
            try await legacyMock.handle(req)
        }}, toast: { _ in }))

        let legacyScope = TasksKernelScopeKey(
            group: "old",
            hubURL: "https://old.example",
            tokenFingerprint: "tok-old",
            scope: .manager(TaskManagerID("assistant"))
        )
        await session.activate(scopeKey: legacyScope, helloFeatures: [])

        #expect(session.discoveryLoaded)
        #expect(session.state == .upgradeRequired)
        #expect(!session.canWriteCore)
        #expect(session.coreStore == nil)
        #expect(session.personalStore == nil)
    }

    // MARK: - The page's first frame

    /// Holds the requests to one path until it is opened.
    @MainActor private final class Gate {
        var open = false
        func pass() async { while !open { try? await Task.sleep(for: .milliseconds(5)) } }
    }

    private static let features: Set<String> = ["tasks_contracts_v1", "tasks_write_routes_v1", "modules", "module.personal-todos"]

    private func scope(group: String = "", hub: String = "https://hub.example", token: String = "tok", manager: String = "assistant") -> TasksKernelScopeKey {
        TasksKernelScopeKey(group: group, hubURL: hub, tokenFingerprint: token, scope: .manager(TaskManagerID(manager)))
    }

    private func hub(held path: String? = nil, of manager: String? = nil, by gate: Gate = Gate(), kept: PersonalTodosKept, waitsForDisk: Duration = .milliseconds(500)) async -> (MockHTTP, TasksKernelSession) {
        let mock = MockHTTP()
        await mock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON)
        await mock.on("GET", "/api/v1/tasks", headers: ["X-Persona-Tasks-Revision": "rev-a"], json: Self.coreListJSON)
        await mock.on("GET", "/api/v1/modules/personal-todos/items", json: Self.personalListJSON)
        let session = TasksKernelSession(kept: kept, waitsForDisk: waitsForDisk)
        session.configure(.init(makeTransport: { _ in TaskTransport(baseURL: URL(string: "https://hub.example")!) { req in
            if req.url?.path == path, manager == nil || req.value(forHTTPHeaderField: "X-Persona-Manager") == manager { await gate.pass() }
            return try await mock.handle(req)
        }}, toast: { _ in }))
        return (mock, session)
    }

    private func folder() -> URL { FileManager.default.temporaryDirectory.appending(path: "personal-\(UUID().uuidString)") }

    private func until(_ done: () -> Bool) async throws {
        for _ in 0..<400 where !done() { try await Task.sleep(for: .milliseconds(10)) }
    }

    /// A phone that read the list of `scope` before, and was started again since.
    private func keptBefore(_ folder: URL, _ scope: TasksKernelScopeKey, title: String = "From last time") async -> PersonalTodosKept {
        let before = PersonalTodosKept(folder: folder), answer = Data(Self.personalListJSON.replacingOccurrences(of: "Buy coffee beans", with: title).utf8)
        if let ticket = before.confirm(TaskManagerID("assistant"), for: before.open(scope)) { before.keep(answer, with: ticket, readAt: .now - 3600) }
        let whose = self.scope(group: scope.group, hub: scope.hubURL, token: scope.tokenFingerprint)
        for _ in 0..<400 where before.page(for: whose) == nil { try? await Task.sleep(for: .milliseconds(5)) }
        await CacheWrites.drain()
        let now = PersonalTodosKept(folder: folder)
        now.warm()
        await now.warmed()
        return now
    }

    /// The hub's tasks list takes as long as it likes: the personal list does not wait for it, and the other way round.
    @Test(arguments: [TasksKernelSurface.personal, .core]) func theSideShownDoesNotWaitForTheOther(shown: TasksKernelSurface) async throws {
        let folder = folder(), gate = Gate()
        defer { try? FileManager.default.removeItem(at: folder) }
        let slow = shown == .personal ? "/api/v1/tasks" : "/api/v1/modules/personal-todos/items"
        let (mock, session) = await hub(held: slow, by: gate, kept: PersonalTodosKept(folder: folder))
        let opening = Task { await session.activate(scopeKey: scope(), helloFeatures: Self.features, first: shown) }
        func loaded() -> Bool { shown == .personal ? session.personalStore?.list.value != nil : session.coreStore?.list.value != nil }
        try await until(loaded)
        #expect(loaded(), "still waiting for the other list")
        gate.open = true
        await opening.value
        #expect(session.personalStore?.list.value?.count == 1 && session.coreStore?.list.value?.rows.count == 1)
        #expect(await mock.requests.count == 3, "the same three requests as before")
    }

    /// Going to the other side while the first one is still being read asks for it at once, and only once.
    @Test func theOtherSideIsReadWhenItIsShown() async throws {
        let folder = folder(), gate = Gate()
        defer { try? FileManager.default.removeItem(at: folder) }
        let (mock, session) = await hub(held: "/api/v1/modules/personal-todos/items", by: gate, kept: PersonalTodosKept(folder: folder))
        let opening = Task { await session.activate(scopeKey: scope(), helloFeatures: Self.features, first: .personal) }
        try await until { session.coreStore != nil }
        await session.shows(.core)
        #expect(session.coreStore?.list.value?.rows.count == 1)
        gate.open = true
        await opening.value
        #expect(await mock.requests.count == 3)
    }

    /// Opened again, or after a cold start: the list of last time is there before anything was asked, to look at only.
    @Test func theListOfLastTimeIsThereAtOnce() async throws {
        let folder = folder(), gate = Gate()
        defer { try? FileManager.default.removeItem(at: folder) }
        let kept = await keptBefore(folder, scope())
        let (mock, session) = await hub(held: "/api/v1/managers", by: gate, kept: kept)
        let first = try #require(session.personal(for: scope()), "the first frame has nothing to draw")
        #expect(first.list.value?.map(\.title) == ["From last time"] && !session.canWritePersonal(in: scope()))
        let opening = Task { await session.activate(scopeKey: scope(), helloFeatures: Self.features, first: .personal) }
        try await until { session.scopeKey != nil }
        #expect(session.personal(for: scope()) === first && !session.canWritePersonal(in: scope()), "nothing to change before the assistant said so")
        await #expect(throws: (any Error).self) { try await session.deletePersonalTodo(PersonalTodoID("pt_1")) }
        gate.open = true
        await opening.value
        #expect(session.personalStore === first && first.list.value?.map(\.title) == ["Buy coffee beans"], "the same list, now new")
        #expect(session.canWritePersonal(in: scope()))

        await session.teardown() // left: the stores go
        #expect(session.personalStore == nil && session.coreStore == nil && !session.canWritePersonal(in: scope()))
        try await until { kept.page(for: scope())?.page.items.first?.title == "Buy coffee beans" }
        #expect(session.personal(for: scope())?.list.value?.map(\.title) == ["Buy coffee beans"], "and the next visit opens with what was read")
        #expect(await mock.requests.count == 3)
    }

    /// Another hub, account or assistant: its first frame has nothing of the list before, whether that was kept or on screen.
    @Test func nothingOfAnotherHubAccountOrAssistant() async throws {
        let folder = folder()
        defer { try? FileManager.default.removeItem(at: folder) }
        let (_, session) = await hub(kept: await keptBefore(folder, scope()))
        await session.activate(scopeKey: scope(), helloFeatures: Self.features, first: .personal)
        for other in [scope(hub: "https://other.example", token: "theirs"), scope(token: "someone-else"), scope(manager: "work"), scope(group: "g2")] {
            #expect(session.personal(for: other) == nil && !session.canWritePersonal(in: other), "\(other)")
        }
        #expect(session.personal(for: scope()) != nil)
    }

    /// The same, drawn: the page moves to another account and its very next layout has no title of the one before.
    @Test func theFirstFrameAfterAnotherAccountHasNoOldTitle() async throws {
        let folder = folder(), request = TodosSurfaceRequest.shared, before = request.surface
        try automation(true)
        defer { request.surface = before; try? automation(false); try? FileManager.default.removeItem(at: folder) }
        request.surface = .personal
        let (_, session) = await hub(kept: await keptBefore(folder, scope()))
        await session.activate(scopeKey: scope(), helloFeatures: Self.features, first: .personal)
        func page(_ key: TasksKernelScopeKey) -> some View {
            NavigationStack {
                TasksKernelPlacePage(snapshot: HostScopeSnapshot(scopeKey: key, helloFeatures: Self.features, managerNames: [:], fallbackManagerID: nil,
                                                                 todosSplit: true, hasPersonalTodos: true, settingsRevision: 0, rosterSignature: ""),
                                     session: session)
            }
            .environment(AppModel.shared)
        }
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene), host = UIHostingController(rootView: page(scope()))
        window.rootViewController = host
        window.isHidden = false
        defer { window.isHidden = true }
        try await until { words(host.view).contains { $0.contains("Buy coffee beans") } }
        #expect(words(host.view).contains { $0.contains("Buy coffee beans") }, "the page shows its list")
        host.rootView = page(scope(token: "someone-else"))
        host.view.setNeedsLayout()
        host.view.layoutIfNeeded()
        #expect(!words(host.view).contains { $0.contains("Buy coffee beans") }, "the frame right after")
    }

    /// With no assistive technology running SwiftUI builds no accessibility elements: on as XCUITest turns it on, and off again
    /// for the tests that follow in this process (as `CallScreenTests`).
    private func automation(_ on: Bool) throws {
        let handle = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        let set = try #require(dlsym(handle, "_AXSSetAutomationEnabled"))
        typealias Enable = @convention(c) (Int32) -> Void
        unsafeBitCast(set, to: Enable.self)(on ? 1 : 0)
    }

    private func words(_ e: NSObject, depth: Int = 0) -> [String] {
        guard depth < 40 else { return [] }
        var out = [e.accessibilityLabel, (e as? UILabel)?.text].compactMap { $0 }
        for case let child as NSObject in e.accessibilityElements ?? [] { out += words(child, depth: depth + 1) }
        for view in (e as? UIView)?.subviews ?? [] { out += words(view, depth: depth + 1) }
        return out
    }

    /// The assistant is away or cannot be asked: the list stays, says that it was not updated, and cannot be changed. Off for
    /// good: it goes, from the disk too.
    @Test func whatStaysWhenTheAssistantCannotBeAsked() async throws {
        for answer in ["offline", "down", "off"] {
            let folder = folder()
            defer { try? FileManager.default.removeItem(at: folder) }
            let kept = await keptBefore(folder, scope())
            let (mock, session) = await hub(kept: kept)
            switch answer {
            case "offline": await mock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON.replacingOccurrences(of: "\"online\": true", with: "\"online\": false"))
            case "off": await mock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON.replacingOccurrences(of: ", \"module.personal-todos\"", with: ""))
            default: await mock.on("GET", "/api/v1/managers") { _ in throw URLError(.notConnectedToInternet) }
            }
            await session.activate(scopeKey: scope(), helloFeatures: Self.features, first: .personal)
            #expect(!session.canWritePersonal(in: scope()), "\(answer)")
            await CacheWrites.drain()
            let again = PersonalTodosKept(folder: folder)
            again.warm()
            await again.warmed()
            if answer == "off" {
                #expect(session.personal(for: scope()) == nil && again.page(for: scope()) == nil)
            } else {
                guard case .failed(let error, let rows?) = session.personal(for: scope())?.list else { Issue.record("\(answer): the list went"); continue }
                #expect(rows.map(\.title) == ["From last time"] && again.page(for: scope()) != nil)
                let said = TasksKernelFormat.notUpdated(since: session.personalStore?.readAt, error)
                #expect(said.contains("\n"), "since when, and why")
                await mock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON) // back, and Retry, or a pull
                await session.personal(for: scope())?.send(.refresh)
                #expect(session.personal(for: scope())?.list.value?.map(\.title) == ["Buy coffee beans"] && session.canWritePersonal(in: scope()))
            }
        }
    }

    /// A to-do opened from the kept list before the assistant answered: the page under it goes and its question with it, so
    /// the to-do's own page asks. It is read once, and can be changed then.
    @Test func aToDoOpenedBeforeTheAnswerIsReadOnce() async throws {
        let folder = folder(), gate = Gate(), item = "/api/v1/modules/personal-todos/items/pt_1"
        defer { try? FileManager.default.removeItem(at: folder) }
        let (mock, session) = await hub(held: "/api/v1/managers", by: gate, kept: await keptBefore(folder, scope()))
        await mock.on("GET", item, json: #"{"item":{"id":"pt_1","title":"Buy coffee beans","notes":"dark roast","created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T00:00:00Z"}}"#)
        let store = try #require(session.personal(for: scope()))
        let page = Task { await session.activate(scopeKey: scope(), helloFeatures: Self.features, first: .personal) }
        try await until { session.scopeKey != nil }
        let pushed = Task { await store.send(.openDetail(PersonalTodoID("pt_1"))) }
        page.cancel()
        try await until { store.detail.value != nil }
        #expect(store.detail.value?.title == "From last time" && !session.canWritePersonal(in: scope()), "the row's own copy meanwhile")
        gate.open = true
        await page.value
        await pushed.value
        try await until { store.detail.value?.notes == "dark roast" }
        #expect(store.detail.value?.notes == "dark roast" && session.canWritePersonal(in: scope()))
        #expect(await mock.requests.filter { $0.url.path == item }.count == 1)
        await store.send(.refresh)
        #expect(await mock.requests.filter { $0.url.path == item }.count == 1, "the list's reads do not ask for it again")
    }

    /// Opened while the assistant is away: it says why, and Retry there asks again.
    @Test func aToDoOpenedWhileTheAssistantIsAwaySaysSo() async throws {
        let folder = folder(), item = "/api/v1/modules/personal-todos/items/pt_1"
        defer { try? FileManager.default.removeItem(at: folder) }
        let (mock, session) = await hub(kept: await keptBefore(folder, scope()))
        await mock.on("GET", "/api/v1/managers") { _ in throw URLError(.notConnectedToInternet) }
        await session.activate(scopeKey: scope(), helloFeatures: Self.features, first: .personal)
        let store = try #require(session.personal(for: scope()))
        await store.send(.openDetail(PersonalTodoID("pt_1")))
        guard case .failed(_, let row?) = store.detail else { Issue.record("no reason"); return }
        #expect(row.title == "From last time")
        await mock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON)
        await mock.on("GET", item, json: #"{"item":{"id":"pt_1","title":"Buy coffee beans","created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T00:00:00Z"}}"#)
        await store.send(.openDetail(PersonalTodoID("pt_1")))
        try await until { store.detail.value?.title == "Buy coffee beans" }
        #expect(store.detail.value?.title == "Buy coffee beans" && session.canWritePersonal(in: scope()))
    }

    /// The disk was slower than the page: the copy is shown when it comes, and goes on as the page's list.
    @Test func aCopyReadLateIsStillShown() async throws {
        let folder = folder(), gate = Gate()
        defer { try? FileManager.default.removeItem(at: folder) }
        _ = await keptBefore(folder, scope())
        let kept = PersonalTodosKept(folder: folder)
        let (_, session) = await hub(held: "/api/v1/managers", by: gate, kept: kept)
        #expect(session.personal(for: scope()) == nil)
        let opening = Task { await session.activate(scopeKey: scope(), helloFeatures: Self.features, first: .core) }
        try await until { session.scopeKey != nil }
        kept.warm()
        await kept.warmed()
        let shown = try #require(session.personal(for: scope()), "it came too late")
        #expect(shown.list.value?.map(\.title) == ["From last time"])
        gate.open = true
        await opening.value
        #expect(session.personalStore === shown && shown.list.value?.map(\.title) == ["Buy coffee beans"])
    }

    /// The disk was slower than the news that the assistant cannot be asked: the list comes all the same, says why it is not newer, and
    /// goes on as the page's list once it can be asked.
    @Test func aCopyReadAfterTheAssistantCouldNotBeAsked() async throws {
        let folder = folder()
        defer { try? FileManager.default.removeItem(at: folder) }
        let kept = PersonalTodosKept(folder: folder), (mock, session) = await hub(kept: kept)
        await mock.on("GET", "/api/v1/managers") { _ in throw URLError(.notConnectedToInternet) }
        await session.activate(scopeKey: scope(), helloFeatures: Self.features, first: .personal)
        #expect(session.discoveryLoaded && session.personal(for: scope()) == nil)
        _ = await keptBefore(folder, scope()) // as if the disk had it only now
        kept.warm()
        await kept.warmed()
        let late = try #require(session.personal(for: scope()), "the list on the phone is not shown")
        guard case .failed(_, let rows?) = late.list else { Issue.record("it does not say that it is not updated"); return }
        #expect(rows.map(\.title) == ["From last time"] && !session.canWritePersonal(in: scope()))
        await mock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON)
        await late.send(.refresh) // Retry
        #expect(session.personalStore === late && late.list.value?.map(\.title) == ["Buy coffee beans"] && session.canWritePersonal(in: scope()))
    }

    /// A read under way is waited for, half a second at most, before the page says that the assistant cannot be asked.
    @Test func theCopyOnItsWayIsWaitedFor() async throws {
        let folder = folder()
        defer { try? FileManager.default.removeItem(at: folder) }
        _ = await keptBefore(folder, scope())
        let kept = PersonalTodosKept(folder: folder), (mock, session) = await hub(kept: kept, waitsForDisk: .seconds(20)) // however busy the machine
        await mock.on("GET", "/api/v1/managers") { _ in throw URLError(.notConnectedToInternet) }
        kept.warm() // as the page opens, and the answer that there is no connection comes at once
        await session.activate(scopeKey: scope(), helloFeatures: Self.features, first: .personal)
        guard case .failed(_, let rows?) = session.personal(for: scope())?.list else { Issue.record("decided before the copy was read"); return }
        #expect(session.discoveryLoaded && rows.map(\.title) == ["From last time"])
        let none = PersonalTodosKept(folder: folder.appending(path: "nothing")), began = ContinuousClock.now
        await none.warmed(within: .seconds(5))
        #expect(ContinuousClock.now - began < .seconds(1), "nothing under way, nothing to wait for")
    }

    /// The module was switched off while an answer was being cut, and one more comes after: neither is kept. On again, it is.
    @Test func nothingIsKeptOfAModuleThatIsOff() async throws {
        let folder = folder(), kept = PersonalTodosKept(folder: folder), work = TaskManagerID("work"), answer = Data(Self.personalListJSON.utf8), theirs = scope(manager: "work")
        defer { try? FileManager.default.removeItem(at: folder) }
        let visit = kept.open(theirs), ticket = try #require(kept.confirm(work, for: visit))
        kept.keep(answer, with: ticket)
        kept.isOff(for: visit)
        kept.keep(answer, with: ticket)
        try await Task.sleep(for: .milliseconds(100))
        #expect(kept.page(for: theirs) == nil)
        #expect(await onDisk(folder, theirs) == nil)
        let again = try #require(kept.confirm(work, for: visit))
        kept.keep(answer, with: ticket) // from before it was off
        try await Task.sleep(for: .milliseconds(100))
        #expect(kept.page(for: theirs) == nil)
        kept.keep(answer, with: again)
        try await until { kept.page(for: theirs) != nil }
        #expect(kept.page(for: theirs) != nil)
    }

    /// The titles of the copy that an app started now finds for `scope`; nil when there is none.
    private func onDisk(_ folder: URL, _ scope: TasksKernelScopeKey) async -> [String]? {
        await CacheWrites.drain()
        let later = PersonalTodosKept(folder: folder)
        later.warm()
        await later.warmed()
        return later.page(for: scope)?.page.items.map(\.title)
    }

    /// Whose list the page wants, changed from the one whose copy is on the phone.
    enum Change: CaseIterable { case server, account, assistant, defaultOfAll, moduleOff }
    /// How far the phone was when it changed.
    enum Moment: CaseIterable {
        /// The copy was in memory.
        case copyRead
        /// It was still being read from the disk, and was there before the hub said anything.
        case copyBeingRead
        /// The new one's list could not be read.
        case newListFails
        /// The app ended before the hub had said anything.
        case appEnds
    }

    /// The old list is neither shown nor left for the next start, whatever changed and however far the phone was. Only what the app could not
    /// know yet when it ended stays: that the module is off, and who the default assistant is.
    @Test(arguments: Change.allCases, Moment.allCases) func theCopyIsItsOwnersOnly(change: Change, moment: Moment) async throws {
        let folder = folder(), all = TasksKernelScopeKey(group: "", hubURL: "https://hub.example", tokenFingerprint: "tok", scope: .all)
        defer { try? FileManager.default.removeItem(at: folder) }
        let old = scope(), title = "From last time"
        let new = switch change {
        case .server: scope(group: "g2", hub: "https://other.example", token: "theirs")
        case .account: scope(token: "someone-else")
        case .assistant: scope(manager: "work")
        case .defaultOfAll: all
        case .moduleOff: old
        }
        _ = await keptBefore(folder, change == .defaultOfAll ? all : old, title: title)
        #expect(await onDisk(folder, old) == [title])
        let kept = PersonalTodosKept(folder: folder), gate = Gate()
        let (mock, session) = await hub(held: moment == .appEnds || moment == .copyBeingRead ? "/api/v1/managers" : nil, by: gate, kept: kept)
        if change == .defaultOfAll {
            await mock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON.replacingOccurrences(of: #""default": "assistant""#, with: #""default": "work""#))
        } else if change == .moduleOff {
            await mock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON.replacingOccurrences(of: #"["modules", "module.personal-todos"]"#, with: #"["modules"]"#))
        }
        if moment == .newListFails { await mock.on("GET", "/api/v1/modules/personal-todos/items") { _ in throw URLError(.timedOut) } }
        kept.warm()
        if moment != .copyBeingRead { await kept.warmed() }
        let opening = Task { await session.activate(scopeKey: new, helloFeatures: Self.features, first: .personal) }
        if moment == .appEnds || moment == .copyBeingRead { try await until { session.scopeKey == new } } else { await opening.value }
        await kept.warmed()
        if moment == .copyBeingRead { // read by now, before the hub's answer
            #expect((await onDisk(folder, old) == [title]) == (change == .moduleOff || change == .defaultOfAll))
            gate.open = true
            await opening.value
        }
        try await Task.sleep(for: .milliseconds(60)) // what is being cut
        let isUnknown = moment == .appEnds && (change == .moduleOff || change == .defaultOfAll)
        let shown = session.personal(for: new)?.list.value?.map(\.title) ?? []
        #expect(shown.contains(title) == (isUnknown && change == .moduleOff), "\(shown)")
        let atNextStart = await onDisk(folder, new) ?? []
        #expect(atNextStart.contains(title) == (isUnknown && change == .moduleOff), "\(atNextStart)")
        #expect((await onDisk(folder, old) == [title]) == isUnknown, "it may only stay where nobody knew better")
        gate.open = true
        await opening.value
    }

    /// An answer is being cut as another page opens: it is not kept under the new one, nor for the next start.
    @Test func aCutThatEndsUnderAnotherPage() async throws {
        let folder = folder(), kept = PersonalTodosKept(folder: folder), assistant = TaskManagerID("assistant")
        defer { try? FileManager.default.removeItem(at: folder) }
        let ticket = try #require(kept.confirm(assistant, for: kept.open(scope())))
        kept.keep(Data(Self.personalListJSON.utf8), with: ticket)
        _ = kept.open(scope(manager: "work"))
        try await Task.sleep(for: .milliseconds(100))
        #expect(kept.page(for: scope()) == nil)
        #expect(await onDisk(folder, scope()) == nil)
    }

    /// The page opens for another account with nothing in memory, as after a memory warning: the file of the one before is read, and goes.
    @Test func anothersFileIsFoundOnOpening() async throws {
        let folder = folder()
        defer { try? FileManager.default.removeItem(at: folder) }
        _ = await keptBefore(folder, scope())
        let kept = PersonalTodosKept(folder: folder)
        _ = kept.open(scope(token: "someone-else"))
        await kept.warmed()
        #expect(await onDisk(folder, scope()) == nil)
    }

    /// The same server at another address, as at home and outside: the copy is there, and stays.
    @Test func theSameServerAtAnotherAddress() async throws {
        let folder = folder(), outside = scope(hub: "https://outside.example")
        defer { try? FileManager.default.removeItem(at: folder) }
        let kept = await keptBefore(folder, scope()), (mock, session) = await hub(kept: kept)
        await mock.on("GET", "/api/v1/managers") { _ in throw URLError(.notConnectedToInternet) }
        #expect(session.personal(for: outside)?.list.value?.map(\.title) == ["From last time"], "in the first frame")
        await session.activate(scopeKey: scope(), helloFeatures: Self.features, first: .personal)
        await session.activate(scopeKey: outside, helloFeatures: Self.features, first: .personal)
        #expect(session.personal(for: outside)?.list.value?.map(\.title) == ["From last time"])
        #expect(await onDisk(folder, scope()) == ["From last time"])
    }

    /// All assistants are shown, and the new default one is away: the old one's list goes from the page all the same.
    @Test func theNewDefaultAssistantIsAway() async throws {
        let folder = folder(), all = TasksKernelScopeKey(group: "", hubURL: "https://hub.example", tokenFingerprint: "tok", scope: .all)
        defer { try? FileManager.default.removeItem(at: folder) }
        let (mock, session) = await hub(kept: PersonalTodosKept(folder: folder))
        await session.activate(scopeKey: all, helloFeatures: Self.features, first: .personal)
        #expect(session.personalStore?.manager == TaskManagerID("assistant") && session.personalStore?.list.value?.count == 1)
        let away = Self.fullRosterJSON.replacingOccurrences(of: #""default": "assistant""#, with: #""default": "work""#).replacingOccurrences(of: #""online": true"#, with: #""online": false"#)
        await mock.on("GET", "/api/v1/managers", json: away)
        await session.activate(scopeKey: all, helloFeatures: Self.features, first: .personal)
        #expect(session.personalStore == nil && session.personalAccess != .available)
        #expect(await onDisk(folder, scope()) == nil)
    }

    /// A file from before a copy said whose it is, whatever it holds, is no copy, and goes.
    @Test func aCopyThatDoesNotSayWhose() async throws {
        let folder = folder(), file = folder.appending(path: "personal-todos-page.json")
        defer { try? FileManager.default.removeItem(at: folder) }
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let answer = Data(Self.personalListJSON.utf8).base64EncodedString()
        try Data(#"{"group":"","hubURL":"https://hub.example","token":"tok","scope":"manager:assistant","manager":"assistant","readAt":"2026-12-26T08:00:00Z","answer":"\#(answer)"}"#.utf8).write(to: file)
        #expect(await onDisk(folder, scope()) == nil)
        await CacheWrites.drain()
        #expect(!FileManager.default.fileExists(atPath: file.path))
    }

    /// The default assistant changed while the old one's list was on its way: what comes late is not kept as the new one's.
    @Test func aLateAnswerOfTheLastDefaultAssistantIsNotKept() async throws {
        let folder = folder(), gate = Gate(), kept = PersonalTodosKept(folder: folder)
        defer { try? FileManager.default.removeItem(at: folder) }
        let all = TasksKernelScopeKey(group: "", hubURL: "https://hub.example", tokenFingerprint: "tok", scope: .all), old = TaskManagerID("assistant"), new = TaskManagerID("work")
        let (mock, session) = await hub(held: "/api/v1/modules/personal-todos/items", of: old.rawValue, by: gate, kept: kept)
        let opening = Task { await session.activate(scopeKey: all, helloFeatures: Self.features, first: .personal) }
        try await until { session.personalStore?.manager == old && session.personalStore?.list.isLoading == true }
        let late = try #require(session.personalStore)
        await mock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON.replacingOccurrences(of: #""default": "assistant""#, with: #""default": "work""#))
        await session.activate(scopeKey: all, helloFeatures: Self.features, first: .personal)
        try await until { kept.page(for: scope(manager: "work")) != nil }
        gate.open = true
        await opening.value
        try await until { late.list.value != nil }
        try await Task.sleep(for: .milliseconds(100))
        #expect(late.list.value != nil, "the old one's answer did come")
        #expect(kept.page(for: scope(manager: "work")) != nil && kept.page(for: scope()) == nil && session.personalStore?.manager == new)
    }

    /// Signed out while an answer was on its way: it is not kept, nor one more that comes after. Another group's copy is.
    @Test func anAnswerAfterSigningOutIsNotKept() async throws {
        for groups in [nil, ["g2"], ["g1"]] as [Set<String>?] {
            let folder = folder(), kept = PersonalTodosKept(folder: folder), theirs = scope(group: "g2"), answer = Data(Self.personalListJSON.utf8), assistant = TaskManagerID("assistant")
            defer { try? FileManager.default.removeItem(at: folder) }
            let visit = kept.open(theirs), ticket = try #require(kept.confirm(assistant, for: visit))
            kept.keep(answer, with: ticket) // being cut as they go
            kept.forget(groups: groups)
            kept.keep(answer, with: ticket) // and one more
            try await Task.sleep(for: .milliseconds(100))
            let stays = groups == ["g1"]
            #expect((kept.page(for: theirs) != nil) == stays && (kept.confirm(assistant, for: visit) != nil) == stays, "\(groups ?? [])")
            #expect((await onDisk(folder, theirs) != nil) == stays)
            kept.keep(answer, with: try #require(kept.confirm(assistant, for: kept.open(theirs)))) // paired again
            try await until { kept.page(for: theirs) != nil }
            #expect(kept.page(for: theirs) != nil)
        }
    }

    /// The side changed while the assistant was still being asked: the one shown now is read first.
    @Test func theSideShownWhenTheAnswerComesIsReadFirst() async throws {
        let folder = folder(), gate = Gate()
        defer { try? FileManager.default.removeItem(at: folder) }
        let (mock, session) = await hub(held: "/api/v1/managers", by: gate, kept: PersonalTodosKept(folder: folder))
        let opening = Task { await session.activate(scopeKey: scope(), helloFeatures: Self.features, first: .personal) }
        try await until { session.scopeKey != nil }
        await session.shows(.core)
        gate.open = true
        await opening.value
        #expect(await mock.requests.map { $0.url.path }.dropFirst().first == "/api/v1/tasks")
    }

    /// Signed out: gone at once, and from the disk.
    @Test func signedOutNothingIsKept() async throws {
        let folder = folder()
        defer { try? FileManager.default.removeItem(at: folder) }
        for all in [true, false] {
            let kept = await keptBefore(folder, scope())
            #expect(kept.page(for: scope()) != nil)
            kept.forget(groups: ["another"])
            #expect(kept.page(for: scope()) != nil)
            if all { kept.forget() } else { kept.forget(groups: [""]) }
            #expect(kept.page(for: scope()) == nil)
            await CacheWrites.drain()
            #expect((try? FileManager.default.contentsOfDirectory(atPath: folder.path))?.isEmpty != false)
        }
        // The next account on the same pairing opens the page: the copy of the one before goes too.
        let kept = await keptBefore(folder, scope())
        _ = kept.open(scope(token: "someone-else"))
        await CacheWrites.drain()
        #expect(kept.page(for: scope()) == nil && (try? FileManager.default.contentsOfDirectory(atPath: folder.path))?.isEmpty != false)
    }

    @Test func coreWritesAndPersonalDelegationTargetExplicitManagerAddress() async throws {
        let mock = MockHTTP()
        await mock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON)
        await mock.on("GET", "/api/v1/tasks", headers: ["X-Persona-Tasks-Revision": "rev-1"], json: Self.coreListJSON)
        await mock.on("GET", "/api/v1/tasks/revision", headers: ["X-Persona-Tasks-Revision": "rev-1"], json: #"{"revision":"rev-1"}"#)
        await mock.on("GET", "/api/v1/tasks/task_1", json: Self.coreDetailJSON)
        await mock.on("POST", "/api/v1/tasks", json: #"""
        {"task":{"id":"task_2","manager":"assistant","title":"Ship PR 2","notes":"","quiet":false,"created_at":"2026-12-05T10:00:00Z","updated_at":"2026-12-05T10:00:00Z"}}
        """#)
        await mock.on("PUT", "/api/v1/tasks/task_1/seen", json: #"""
        {"task":{"id":"task_1","manager":"assistant","title":"Review release checklist","notes":"Check dark mode","quiet":false,"created_at":"2026-12-05T09:00:00Z","updated_at":"2026-12-05T10:05:00Z","seen_at":"2026-12-05T10:05:00Z"}}
        """#)
        await mock.on("PUT", "/api/v1/tasks/task_1/quiet", json: #"""
        {"task":{"id":"task_1","manager":"assistant","title":"Review release checklist","notes":"Check dark mode","quiet":true,"created_at":"2026-12-05T09:00:00Z","updated_at":"2026-12-05T10:06:00Z"}}
        """#)
        await mock.on("GET", "/api/v1/modules/personal-todos/items", json: Self.personalListJSON)
        await mock.on("POST", "/api/v1/modules/personal-todos/items/pt_1/delegate", json: #"{"task_id":"task_delegated"}"#)
        await mock.on("GET", "/api/v1/modules/personal-todos/calendar", json: #"""
        {"time_zone":"Asia/Shanghai","entries":[{"id":"pt_1","title":"Buy coffee beans","day":"2026-12-06","all_day":true,"done":false,"reminding":false}]}
        """#)

        let session = TasksKernelSession(kept: .forTests())
        session.configure(.init(makeTransport: { _ in TaskTransport(baseURL: URL(string: "https://hub.example")!) { req in
            try await mock.handle(req)
        }}, toast: { _ in }))

        let scopeKey = TasksKernelScopeKey(
            group: "",
            hubURL: "https://hub.example",
            tokenFingerprint: "tok-1",
            scope: .manager(TaskManagerID("assistant"))
        )
        await session.activate(scopeKey: scopeKey, helloFeatures: ["tasks_contracts_v1", "tasks_write_routes_v1", "modules", "module.personal-todos"])

        // Create Core Task with idempotent operationID.
        let created = try await session.createCoreTask(title: "Ship PR 2", notes: nil, operationID: "op-123")
        #expect(created.id == TaskID("task_2"))
        let postReq = await mock.requests.first { $0.method == "POST" && $0.url.path == "/api/v1/tasks" }
        #expect(postReq?.opID == "op-123")
        #expect(postReq?.managerHeader == "assistant")

        // Seen & Quiet writes.
        let address = TaskAddress(manager: TaskManagerID("assistant"), id: TaskID("task_1"))
        _ = try await session.markCoreTaskSeen(true, at: address)
        _ = try await session.setCoreTaskQuiet(true, at: address)

        // Personal Calendar load.
        await session.loadPersonalCalendar(from: "2026-12-05", to: "2026-12-12", showDone: false)
        #expect(session.personalCalendar.value?.entries.count == 1)

        // Personal To-do delegation returns explicit Core TaskAddress in same manager.
        let delegatedAddress = try await session.delegatePersonalTodo(PersonalTodoID("pt_1"))
        #expect(delegatedAddress == TaskAddress(manager: TaskManagerID("assistant"), id: TaskID("task_delegated")))

        // Teardown releases retained stores and resets discovery.
        await session.teardown()
        #expect(session.coreStore == nil)
        #expect(session.personalStore == nil)
        #expect(!session.discoveryLoaded)
    }

    /// Blockers (#26743): adding one posts its kind and target to the task's gates on its own manager, marking one done
    /// and removing one go to that gate, each reads the task again; Add Blocker's picker reads the open tasks, and asks
    /// the hub to search only where the manager searches.
    @Test func blockerWritesAndPickerReadsTargetTheTasksManager() async throws {
        let mock = MockHTTP()
        let searching = Self.fullRosterJSON.replacingOccurrences(of: #""id": "assistant","#, with: #""id": "assistant", "tasks_search_v1": true,"#)
        await mock.on("GET", "/api/v1/managers", json: searching)
        await mock.on("GET", "/api/v1/tasks", headers: ["X-Persona-Tasks-Revision": "rev-1"], json: Self.coreListJSON)
        await mock.on("GET", "/api/v1/tasks/task_1", json: Self.coreDetailJSON)
        await mock.on("GET", "/api/v1/modules/personal-todos/items", json: Self.personalListJSON)
        await mock.on("POST", "/api/v1/tasks/task_1/gates", json: #"""
        {"gate":{"id":"blk_1","kind":"todo_done","target":"task_0","state":"active","edge_epoch":1,
                 "created_at":"2026-12-05T10:00:00Z","updated_at":"2026-12-05T10:00:00Z","target_title":"Organize the test data","target_status":"open"}}
        """#)
        await mock.on("POST", "/api/v1/tasks/task_1/gates/blk_2/satisfy", json: #"{"ok":true}"#)
        await mock.on("DELETE", "/api/v1/tasks/task_1/gates/blk_1", json: #"{"ok":true}"#)

        let session = TasksKernelSession(kept: .forTests())
        session.configure(.init(makeTransport: { _ in TaskTransport(baseURL: URL(string: "https://hub.example")!) { req in
            try await mock.handle(req)
        }}, toast: { _ in }))
        let manager = TaskManagerID("assistant")
        await session.activate(scopeKey: TasksKernelScopeKey(group: "", hubURL: "https://hub.example", tokenFingerprint: "tok-1",
                                                             scope: .manager(manager)),
                               helloFeatures: ["tasks_contracts_v1", "tasks_write_routes_v1", "modules", "module.personal-todos"])
        let address = TaskAddress(manager: manager, id: TaskID("task_1"))

        try await session.addCoreTaskBlocker(.task(TaskID("task_0")), to: address)
        try await session.finishCoreTaskBlocker("blk_2", done: true, at: address)
        try await session.finishCoreTaskBlocker("blk_1", done: false, at: address)
        let requests = await mock.requests
        let add = try #require(requests.first { $0.method == "POST" && $0.url.path == "/api/v1/tasks/task_1/gates" })
        #expect(add.managerHeader == "assistant")
        let body = try JSONSerialization.jsonObject(with: try #require(add.body)) as? [String: String]
        #expect(body == ["kind": "todo_done", "target": "task_0"])
        #expect(requests.contains { $0.method == "POST" && $0.url.path == "/api/v1/tasks/task_1/gates/blk_2/satisfy" && $0.managerHeader == "assistant" })
        #expect(requests.contains { $0.method == "DELETE" && $0.url.path == "/api/v1/tasks/task_1/gates/blk_1" && $0.managerHeader == "assistant" })
        // each write reads the task's page again
        #expect(requests.filter { $0.method == "GET" && $0.url.path == "/api/v1/tasks/task_1" }.count == 3)
        #expect(CoreTaskGateInput.pullRequest(" https://example.com/o/r/pull/7 ") == .pullRequest("https://example.com/o/r/pull/7"))

        let picked = try #require(try await session.blockerCandidates(on: manager))
        #expect(picked.tasks.map(\.id) == [TaskID("task_1")])
        let found = try await session.blockerCandidates(on: manager, search: "release")
        #expect(found != nil)
        let reads = await mock.requests.filter { $0.method == "GET" && $0.url.path == "/api/v1/tasks" }.suffix(2)
        let queries = reads.map { URLComponents(url: $0.url, resolvingAgainstBaseURL: false)?.queryItems ?? [] }
        #expect(queries.first?.contains(URLQueryItem(name: "filter", value: "active")) == true)
        #expect(queries.first?.contains(URLQueryItem(name: "limit", value: "200")) == true)
        #expect(queries.last?.contains(URLQueryItem(name: "q", value: "release")) == true)
        await session.teardown()
    }

    /// Unknown capabilities (failed roster or missing target manager) and read-only managers strictly forbid blind writes (#31885).
    @Test func unknownCapabilitiesAndReadOnlyManagersForbidBlindWrites() async {
        // 1. Roster fails -> capabilityUnknown, zero stores, zero write requests sent.
        let failingMock = MockHTTP()
        await failingMock.on("GET", "/api/v1/managers", status: 503, json: #"{"code":"offline","error":"roster unavailable"}"#)
        let session = TasksKernelSession(kept: .forTests())
        session.configure(.init(makeTransport: { _ in failingMock.makeTransport() }, toast: { _ in }))
        let unknownScope = TasksKernelScopeKey(
            group: "",
            hubURL: "https://hub.example",
            tokenFingerprint: "tok-u",
            scope: .manager(TaskManagerID("assistant"))
        )
        await session.activate(scopeKey: unknownScope, helloFeatures: ["tasks_contracts_v1", "tasks_write_routes_v1"])

        let address = TaskAddress(manager: TaskManagerID("assistant"), id: TaskID("task_1"))
        #expect(session.discoveryLoaded)
        #expect(session.state == .capabilityUnknown)
        #expect(!session.canWriteCore)
        #expect(!session.canWriteCoreTask(at: address))
        #expect(session.coreStore == nil)
        #expect(session.personalStore == nil)

        await #expect(throws: TaskRequestError.self) {
            _ = try await session.createCoreTask(title: "Blind write", notes: nil, operationID: "op-blind")
        }
        await #expect(throws: TaskRequestError.self) {
            _ = try await session.markCoreTaskSeen(true, at: address)
        }
        let blindWrites = await failingMock.requests.filter { $0.method != "GET" }
        #expect(blindWrites.isEmpty)

        // 2. Target manager missing from roster -> capabilityUnknown, zero writes.
        let missingMock = MockHTTP()
        await missingMock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON)
        session.configure(.init(makeTransport: { _ in missingMock.makeTransport() }, toast: { _ in }))
        let missingScope = TasksKernelScopeKey(
            group: "",
            hubURL: "https://hub.example",
            tokenFingerprint: "tok-m",
            scope: .manager(TaskManagerID("missing"))
        )
        await session.activate(scopeKey: missingScope, helloFeatures: ["tasks_contracts_v1", "tasks_write_routes_v1"])
        #expect(session.state == .capabilityUnknown)
        #expect(!session.canWriteCore)
        #expect(session.coreStore == nil)

        // 3. Read-only manager (tasks_contracts_v1 without tasks_write_routes_v1) reads cleanly and forbids writes.
        let readOnlyRoster = #"""
        {
          "default": "assistant",
          "managers": [
            {
              "id": "assistant",
              "online": true,
              "tasks_contracts_v1": true,
              "module_features": ["modules"]
            }
          ]
        }
        """#
        let readOnlyMock = MockHTTP()
        await readOnlyMock.on("GET", "/api/v1/managers", json: readOnlyRoster)
        await readOnlyMock.on("GET", "/api/v1/tasks", headers: ["X-Persona-Tasks-Revision": "rev-ro"], json: Self.coreListJSON)
        session.configure(.init(makeTransport: { _ in readOnlyMock.makeTransport() }, toast: { _ in }))
        let readOnlyScope = TasksKernelScopeKey(
            group: "",
            hubURL: "https://hub.example",
            tokenFingerprint: "tok-ro",
            scope: .manager(TaskManagerID("assistant"))
        )
        await session.activate(scopeKey: readOnlyScope, helloFeatures: ["tasks_contracts_v1", "modules"])
        #expect(session.state == .active)
        #expect(session.coreAccess == .readOnly)
        #expect(session.personalAccess == .unavailable)
        #expect(!session.canWriteCore)
        #expect(!session.canWriteCoreTask(at: address))
        #expect(session.coreStore?.list.value?.rows.map(\.id) == [TaskID("task_1")])
        #expect(session.personalStore == nil)
        await #expect(throws: TaskRequestError.self) {
            _ = try await session.createCoreTask(title: "Read-only write", notes: nil, operationID: "op-ro")
        }
        await #expect(throws: TaskRequestError.self) {
            _ = try await session.setCoreTaskQuiet(true, at: address)
        }
        let readOnlyWrites = await readOnlyMock.requests.filter { $0.method != "GET" }
        #expect(readOnlyWrites.isEmpty)
    }

    @Test func personalDetailWaitsForPersonalStoreWhileCoreIsMounted() {
        let request = TodosSurfaceRequest()
        request.surface = .personal
        request.detail = "item-1"
        func route(hasPersonalStore: Bool) -> TasksKernelRouting.DetailRoute? {
            TasksKernelRouting.detailRoute(for: request, manager: TaskManagerID("work"),
                                          hasCoreStore: true, hasPersonalStore: hasPersonalStore)
        }

        #expect(route(hasPersonalStore: false) == nil)
        #expect(request.detail == "item-1")
        #expect(route(hasPersonalStore: true) == .personal(PersonalTodoDetailRoute(itemID: PersonalTodoID(rawValue: "item-1"))))
    }

    @Test func coreDetailWaitsForCoreStoreAndManagerWhilePersonalIsMounted() {
        let request = TodosSurfaceRequest()
        request.surface = .core
        request.detail = "item-1"
        let manager = TaskManagerID("work")
        func route(hasCoreStore: Bool, manager: TaskManagerID?) -> TasksKernelRouting.DetailRoute? {
            TasksKernelRouting.detailRoute(for: request, manager: manager,
                                          hasCoreStore: hasCoreStore, hasPersonalStore: true)
        }

        #expect(route(hasCoreStore: false, manager: manager) == nil)
        #expect(route(hasCoreStore: true, manager: nil) == nil)
        #expect(request.detail == "item-1")
        let address = TaskAddress(manager: manager, id: TaskID("item-1"))
        #expect(route(hasCoreStore: true, manager: manager) == .core(CoreTaskDetailRoute(address: address)))
    }

    @Test func routingAndFormattingHelpersStayDeterministic() {
        #expect(TasksKernelRouting.resolveState(hasTransport: false, core: .readWrite, personal: .available) == .upgradeRequired)
        #expect(TasksKernelRouting.resolveState(hasTransport: true, core: .readWrite, personal: .unavailable) == .active)
        #expect(TasksKernelRouting.resolveState(hasTransport: true, core: .readOnly, personal: .unavailable) == .active)
        #expect(TasksKernelRouting.resolveState(hasTransport: true, core: .offline, personal: .unavailable) == .assistantOffline)
        #expect(TasksKernelRouting.resolveState(hasTransport: true, core: .unavailable, personal: .unavailable) == .upgradeRequired)
        #expect(TasksKernelRouting.resolveState(hasTransport: true, core: .unannounced, personal: .unavailable) == .capabilityUnknown)
        #expect(TasksKernelRouting.resolveState(hasTransport: true, core: .unavailable, personal: .available) == .active)

        #expect(TasksKernelRouting.resolveSurface(requested: .personal, allowsPersonalSetup: false, coreAccess: .readWrite, hasPersonalStore: true) == .personal)
        #expect(TasksKernelRouting.resolveSurface(requested: .personal, allowsPersonalSetup: false, coreAccess: .readWrite, hasPersonalStore: false) == .core)
        #expect(TasksKernelRouting.resolveSurface(requested: .personal, allowsPersonalSetup: true, coreAccess: .readWrite, hasPersonalStore: false) == .personal)
        #expect(TasksKernelRouting.resolveSurface(requested: .core, allowsPersonalSetup: false, coreAccess: .readOnly, hasPersonalStore: false) == .core)

        let calendar = Calendar(identifier: .gregorian)
        let date = TasksKernelFormat.parseCivilDate("2026-12-05", calendar: calendar)!
        #expect(TasksKernelFormat.civilDateString(from: date, calendar: calendar) == "2026-12-05")
    }

    /// An idle task's chip says why it is idle when the hub says (#24266); a task nobody has started, an older hub and a
    /// reason this build does not know keep the phase's word, and another phase never reads the reason.
    @Test func idleTaskStatusSaysWhy() {
        func title(_ phase: CoreTaskPhase, _ reason: CoreTaskIdleReason?) -> String {
            TasksKernelFormat.statusTitle(TaskSummary(phase: phase, idle: reason.map { CoreTaskIdle(reason: $0) }))
        }
        let idle = TasksKernelFormat.phaseTitle(.idle)
        #expect(title(.idle, .stopped) == String(localized: "Nobody is working on this"))
        #expect(title(.idle, .startFailed) == String(localized: "Didn't Start"))
        #expect(title(.idle, .queued) == String(localized: "Queued [Tasks Kernel]"))
        #expect(title(.idle, .finished) == StateName.followUp.text)
        #expect(title(.idle, .computerOffline) == String(localized: "Computer Offline [Tasks Kernel]"))
        #expect(title(.idle, .notStarted) == idle)
        #expect(title(.idle, nil) == idle)
        #expect(title(.idle, .unknown("later_reason")) == idle)
        #expect(title(.working, .stopped) == TasksKernelFormat.phaseTitle(.working))
        #expect(title(.idle, .stopped) != idle)
    }

    @Test func needsYouTaskStatusRefinesByNeedsKind() {
        func title(_ phase: CoreTaskPhase, _ kind: CoreTaskNeedsKind?) -> String {
            TasksKernelFormat.statusTitle(TaskSummary(phase: phase, needs: kind.map { CoreTaskNeeds(kind: $0) }))
        }
        let fallback = TasksKernelFormat.phaseTitle(.needsYou)
        #expect(title(.needsYou, .decision) == String(localized: "Make a decision [Tasks Kernel]"))
        #expect(title(.needsYou, .verify) == String(localized: "Ready to check [Tasks Kernel]"))
        #expect(title(.needsYou, .retry) == String(localized: "Didn't Start"))
        #expect(title(.needsYou, .signin) == String(localized: "Sign in again [Tasks Kernel]"))
        #expect(title(.needsYou, .stepsProposed) == String(localized: "Confirm steps [Tasks Kernel]"))
        #expect(title(.needsYou, .duplicate) == String(localized: "Check duplicate [Tasks Kernel]"))
        #expect(title(.needsYou, .question) == String(localized: "Answer question [Tasks Kernel]"))
        #expect(title(.needsYou, .plan) == String(localized: "Approve plan [Tasks Kernel]"))
        #expect(title(.needsYou, .tool) == String(localized: "Approve action [Tasks Kernel]"))
        #expect(title(.needsYou, .secret) == String(localized: "Password or key [Tasks Kernel]"))
        #expect(title(.needsYou, .form) == String(localized: "Fill in form [Tasks Kernel]"))
        #expect(title(.needsYou, .terminal) == String(localized: "Answer in its terminal [Tasks Kernel]"))
        #expect(title(.needsYou, nil) == fallback)
        #expect(title(.needsYou, .unknown("future_kind")) == fallback)
        #expect(title(.working, .plan) == TasksKernelFormat.phaseTitle(.working))
    }

    @Test func scopeLabelPrefersDirectionAndFallsBackToProject() {
        #expect(TasksKernelFormat.scopeLabel(TaskSummary(project: "api", effectiveDirectionName: "  Core Platform  ")) == "Core Platform")
        #expect(TasksKernelFormat.scopeLabel(TaskSummary(project: "  ios-app  ", effectiveDirectionName: "   ")) == "ios-app")
        #expect(TasksKernelFormat.scopeLabel(TaskSummary(project: "   ", effectiveDirectionName: "")) == nil)
        #expect(TasksKernelFormat.scopeLabel(TaskSummary()) == nil)
    }

    @Test func activityTimestampSelectsPhaseTimestampAndFallsBackToUpdatedAt() {
        let updated = "2026-12-09T10:00:00Z"
        #expect(TasksKernelFormat.activityTimestamp(TaskSummary(phase: .cancelled, updatedAt: updated, doneAt: "2026-12-09T09:00:00Z", cancelledAt: "2026-12-09T09:30:00Z")) == "2026-12-09T09:30:00Z")
        #expect(TasksKernelFormat.activityTimestamp(TaskSummary(phase: .cancelled, updatedAt: updated, doneAt: "2026-12-09T09:00:00Z")) == "2026-12-09T09:00:00Z")
        #expect(TasksKernelFormat.activityTimestamp(TaskSummary(phase: .cancelled, updatedAt: updated)) == updated)
        #expect(TasksKernelFormat.activityTimestamp(TaskSummary(phase: .done, updatedAt: updated, doneAt: "2026-12-09T08:45:00Z")) == "2026-12-09T08:45:00Z")
        #expect(TasksKernelFormat.activityTimestamp(TaskSummary(phase: .done, updatedAt: updated)) == updated)
        #expect(TasksKernelFormat.activityTimestamp(TaskSummary(phase: .needsYou, updatedAt: updated, needs: CoreTaskNeeds(kind: .plan, since: "2026-12-09T08:30:00Z"))) == "2026-12-09T08:30:00Z")
        #expect(TasksKernelFormat.activityTimestamp(TaskSummary(phase: .needsYou, updatedAt: updated)) == updated)
        #expect(TasksKernelFormat.activityTimestamp(TaskSummary(phase: .working, updatedAt: updated, working: CoreTaskWorking(reason: .starting, since: "2026-12-09T08:15:00Z"))) == "2026-12-09T08:15:00Z")
        #expect(TasksKernelFormat.activityTimestamp(TaskSummary(phase: .working, updatedAt: updated)) == updated)
        #expect(TasksKernelFormat.activityTimestamp(TaskSummary(phase: .idle, updatedAt: updated, idle: CoreTaskIdle(reason: .stopped, since: "2026-12-09T08:00:00Z"))) == "2026-12-09T08:00:00Z")
        #expect(TasksKernelFormat.activityTimestamp(TaskSummary(phase: .idle, updatedAt: updated)) == updated)
        #expect(TasksKernelFormat.activityTimestamp(TaskSummary(phase: .waiting, updatedAt: updated)) == updated)
        #expect(TasksKernelFormat.activityTimestamp(TaskSummary(phase: .pendingReview, updatedAt: updated)) == updated)
    }

    /// 「交给 Agent」 on the task page (#24893): an open task with no Agent working on it, the web's and the to-dos page's rule.
    @Test func taskPageOffersHandOffOnlyOnAnOpenTaskWithNoAgentAtWork() {
        let offers = CoreTaskDetailView.offersHandOff
        #expect(offers(.idle, false, false))
        #expect(offers(.needsYou, false, false))
        #expect(!offers(.idle, false, true))
        #expect(!offers(.working, false, true))
        #expect(!offers(.done, false, false))
        #expect(!offers(.cancelled, false, false))
        #expect(!offers(.idle, true, false))
    }

    /// Personal To-dos' search (#24893), the web's rule: the title, notes, section or a step, case ignored; "" is all.
    @Test func personalSearchMatchesTitleNotesSectionAndSteps() throws {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        let item = try decoder.decode(PersonalTodoItem.self, from: Data(#"""
        {"id":"todo_p1","title":"Renew the passport","notes":"Bring two photos","section":"Paperwork",
         "created_at":"2026-12-01T09:00:00Z","updated_at":"2026-12-01T09:00:00Z",
         "checklist":[{"id":"s1","title":"Book the appointment","done":false}]}
        """#.utf8))
        let matches = { (query: String) in TasksKernelFormat.personalItem(item, matches: TodoSearch.words(query)) }
        #expect(matches(""))
        #expect(matches("   "))
        #expect(matches("PASSPORT"))
        #expect(matches(" photos "))
        #expect(matches("paperwork"))
        #expect(matches("appointment"))
        #expect(!matches("groceries"))
    }

    /// Personal To-dos' due sections (#24893): the module's buckets joined to the rows shown, in its order, an unknown
    /// bucket, an item not shown and an empty bucket left out; the module's counts, or the rows shown under a search.
    @Test func personalDueSectionsFollowTheModulesBuckets() throws {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        func item(_ id: String) throws -> PersonalTodoItem {
            try decoder.decode(PersonalTodoItem.self, from: Data(#"""
            {"id":"\#(id)","title":"\#(id)","created_at":"2026-12-01T09:00:00Z","updated_at":"2026-12-01T09:00:00Z"}
            """#.utf8))
        }
        let shown = try ["a", "b", "c", "d"].map(item)
        let due = try JSONDecoder().decode(TodoBoardDue.self, from: Data("""
        {"groups":[{"key":"overdue","total_count":2,"visible_count":2,"todo_ids":["b","gone"]},
                   {"key":"someday_new","total_count":1,"visible_count":1,"todo_ids":["a"]},
                   {"key":"due_today","total_count":0,"visible_count":0,"todo_ids":[]},
                   {"key":"later","total_count":3,"visible_count":3,"todo_ids":["d","a","b"]}]}
        """.utf8))
        let whole = TasksKernelFormat.personalDueSections(due, shown: shown, narrowed: false)
        #expect(whole.map(\.key) == [.overdue, .later])
        #expect(whole.map { $0.items.map(\.id.rawValue) } == [["b"], ["d", "a"]])
        #expect(whole.map(\.count) == [2, 3])
        let searched = TasksKernelFormat.personalDueSections(due, shown: [shown[1], shown[3]], narrowed: true)
        #expect(searched.map(\.count) == [1, 1])
    }

    /// An all-Someday Active list renders no due sections while items are snoozed, yet still forwards
    /// `due.next_boundary` so the boundary timer reloads the list when the next snoozed item wakes up.
    @Test func personalDueBoundaryForwardsWhenAllBucketsAreEmpty() throws {
        let wakeAt = "2026-12-08T15:00:00Z"
        let due = try JSONDecoder().decode(TodoBoardDue.self, from: Data("""
        {"groups":[{"key":"overdue","total_count":0,"visible_count":0,"todo_ids":[]},
                   {"key":"due_today","total_count":0,"visible_count":0,"todo_ids":[]},
                   {"key":"later","total_count":0,"visible_count":0,"todo_ids":[]}],
         "next_boundary":"\(wakeAt)","zone":"UTC"}
        """.utf8))
        #expect(TasksKernelFormat.personalDueSections(due, shown: [], narrowed: false).isEmpty)
        #expect(TasksKernelFormat.personalDueBoundary(due) == wakeAt)
        #expect(TasksKernelFormat.personalDueBoundary(nil) == nil)
    }

    /// The page reopens where this device left it (#24893): the calendar's day kept as a civil date, the Tasks filter
    /// read back, and what cannot be read falling back to the default.
    @Test func pagePositionsReadBackAndFallBack() {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "America/New_York")!
        let march = calendar.date(from: DateComponents(year: 2027, month: 3, day: 14, hour: 23, minute: 30))!
        let kept = TasksKernelFormat.storedDay(march, calendar: calendar)
        #expect(kept == "2027-03-14")
        let back = TasksKernelFormat.storedDay(kept, calendar: calendar)
        #expect(back.map { calendar.dateComponents([.year, .month, .day], from: $0) } == DateComponents(year: 2027, month: 3, day: 14))
        #expect(TasksKernelFormat.storedDay("", calendar: calendar) == nil)
        #expect(TasksKernelFormat.storedDay("2027-02-30", calendar: calendar) == nil)
        #expect(TasksKernelFormat.storedDay("soon", calendar: calendar) == nil)

        let key = TasksKernelFormat.taskFilterKey
        let before = UserDefaults.standard.object(forKey: key)
        defer { UserDefaults.standard.set(before, forKey: key) }
        UserDefaults.standard.removeObject(forKey: key)
        #expect(TasksKernelFormat.rememberedTaskFilter == .active)
        TasksKernelFormat.rememberTaskFilter(.closed)
        #expect(TasksKernelFormat.rememberedTaskFilter == .closed)
        TasksKernelFormat.rememberTaskFilter(.all)
        #expect(TasksKernelFormat.rememberedTaskFilter == .all)
        UserDefaults.standard.set("later_choice", forKey: key)
        #expect(TasksKernelFormat.rememberedTaskFilter == .active)
    }
}

extension PersonalTodosKept {
    /// A copy of a test's own, never the app's on the simulator.
    static func forTests() -> PersonalTodosKept {
        PersonalTodosKept(folder: FileManager.default.temporaryDirectory.appending(path: "personal-\(UUID().uuidString)"))
    }
}
