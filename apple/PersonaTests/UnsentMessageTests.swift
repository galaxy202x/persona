import Foundation
import PersonaWire
import Testing
@testable import Persona

/// A message written while the hub is out of reach goes out once it is back, whatever the chat says by then: the same words
/// typed on the computer meanwhile are another message (an older node, or a terminal, gives them no `client_msg_id`). One
/// that did go out and whose answer was lost is the other way round: its copy in the chat settles it, and it is never typed
/// a second time.
@MainActor
@Suite(.serialized, .timeLimit(.minutes(1)))
struct UnsentMessageTests {
    private let key = SessionKey(machineID: "m", sessionID: "unsent")
    private let messages = "/api/v1/sessions/m/unsent/messages"
    /// The app's disk: a folder of the test's own.
    private let folder = FileManager.default.temporaryDirectory.appending(path: "unsent-\(UUID().uuidString)")

    /// The chat as the hub has it. `say` adds a user's line, tied to a message only when `id` is given.
    private final class Transcript {
        private(set) var lines: [[String: Any]] = [["id": "l1#0", "seq": 1, "ts": "2026-01-02T03:04:05Z", "role": "user", "kind": "text",
                                                    "text": "Plan a weekend trip."]]

        func say(_ text: String, id: UUID? = nil) {
            var line: [String: Any] = ["id": "l\(lines.count + 1)#0", "seq": lines.count + 1, "role": "user", "kind": "text", "text": text,
                                       "ts": ISO8601DateFormatter().string(from: .now)]
            if let id { line["client_msg_id"] = id.uuidString }
            lines.append(line)
        }

        func page(_ request: LocalRequest) throws -> Data {
            let after = request.query["after_seq"].flatMap(Int.init)
            var page: [String: Any] = ["items": lines.filter { ($0["seq"] as? Int ?? 0) > after ?? 0 }, "to_seq": lines.count, "history": "h1"]
            if let after { page["from_seq"] = after; page["more_after"] = false } else { page["has_more"] = false }
            return try JSONSerialization.data(withJSONObject: page)
        }
    }

    private func hub(_ chat: Transcript) -> FakeHub {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions/m/unsent/items") { try chat.page($0) }
        hub.on("POST", messages, json: #"{"ok":true}"#)
        return hub
    }

    /// The app with the chat in its list and no connection.
    private func app(_ hub: FakeHub) throws -> AppModel {
        let model = AppModel(stateFolder: folder)
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.linksUpForTests = false
        let row = #"{"machine_id":"m","session_id":"unsent","title":"t","cwd":"/tmp/p","status":"idle","state":"idle"}"#
        model.applySessions([key.machineRef: [try JSON.decoder.decode(Session.self, from: Data(row.utf8))]])
        return model
    }

    private func until(_ done: () -> Bool) async throws {
        for _ in 0..<300 where !done() { try await Task.sleep(for: .milliseconds(10)) }
    }

    /// The connection is back and the app caught up: what waits goes out, after the chat was read. Ends once the message was
    /// sent or its bubble went, and a moment later: whatever else goes out goes by then.
    private func reconnect(_ model: AppModel, _ hub: FakeHub) async throws {
        let read = model.chat(key).items.count, sent = hub.sent("POST", messages).count
        model.linksUpForTests = true
        model.flushOutbox()
        try await until { model.chat(key).items.count > read && (hub.sent("POST", messages).count > sent || model.chat(key).pending.isEmpty) }
        try await until { model.chat(key).pending.allSatisfy { $0.state != .sending } }
        try await Task.sleep(for: .milliseconds(200))
    }

    /// What the next launch finds is on disk now.
    private func save(_ model: AppModel) async {
        model.writeOutbox()
        await CacheWrites.drain()
    }

    private func finish(_ models: AppModel...) {
        for model in models { model.outboxRetry.values.forEach { $0.cancel() } }
        try? FileManager.default.removeItem(at: folder)
    }

    // MARK: Never sent

    @Test func theSameWordsTypedOnTheComputerDoNotTakeAMessageNeverSent() async throws {
        let chat = Transcript(), hub = hub(chat), model = try app(hub)
        defer { finish(model) }
        #expect(model.sendNow(key, text: "继续"))
        try await until { model.chat(key).pending.first?.state == .waiting }
        let written = try #require(model.chat(key).pending.first)
        try #require(written.state == .waiting && hub.sent("POST", messages).isEmpty, "written offline, nothing was sent")

        chat.say("继续")
        try await reconnect(model, hub)
        let sent = hub.sent("POST", messages)
        #expect(sent.count == 1, "the message written offline was never sent; bubbles: \(model.chat(key).pending.count), notice: \(model.toast?.message ?? "none")")
        #expect(sent.first?.headers[OpRetry.header]?.caseInsensitiveCompare(written.id.uuidString) == .orderedSame)
        #expect(model.chat(key).pending.map(\.state) == [.sent])

        // Its own copy settles it, once.
        chat.say("继续", id: written.id)
        await model.fill(key)
        #expect(model.chat(key).pending.isEmpty)
        #expect(hub.sent("POST", messages).count == 1)
    }

    /// The app is killed before the connection comes back: the next one still knows it never went out.
    @Test func itIsStillKnownAfterTheAppWasKilled() async throws {
        let chat = Transcript(), hub = hub(chat), first = try app(hub)
        #expect(first.sendNow(key, text: "继续"))
        try await until { first.chat(key).pending.first?.state == .waiting }
        let written = try #require(first.chat(key).pending.first)
        await save(first)

        let next = try app(hub)
        defer { finish(first, next) }
        next.restoreOutbox()
        try #require(next.chat(key).pending.map(\.id) == [written.id])
        chat.say("继续")
        try await reconnect(next, hub)
        #expect(hub.sent("POST", messages).count == 1, "the message written offline was never sent after a relaunch")
        #expect(next.chat(key).pending.map(\.state) == [.sent])
    }

    /// How a message comes to wait: written offline, handed over from the Inbox (written before its request, as before), handed
    /// over while an effort change is under way (it never gets as far as a request), deleted and brought back.
    enum Waits: CaseIterable { case written, handedOver, heldForEffort, broughtBack }

    /// Killed the moment after, before a save that waits for more changes would run: the next launch has the message and sends
    /// it, once.
    @Test(arguments: Waits.allCases) func aMessageIsKeptFromTheMomentItWaits(_ how: Waits) async throws {
        let chat = Transcript(), hub = hub(chat), first = try app(hub)
        if how == .heldForEffort { first.effortRequests[key] = "high" }
        switch how {
        case .written: #expect(first.sendNow(key, text: "继续"))
        case .handedOver, .heldForEffort:
            let sending = Task { await first.sendForHandOff(key, text: "继续") }
            defer { sending.cancel() }
            while first.chat(key).pending.isEmpty { await Task.yield() }
            if how == .heldForEffort { try await until { first.chat(key).pending.first?.state == .waiting } }
        case .broughtBack:
            #expect(first.sendNow(key, text: "继续"))
            try await until { first.chat(key).pending.first?.state == .waiting }
            let message = try #require(first.chat(key).pending.first)
            first.discard(key, message)
            first.outboxWriter.flush() // the deletion is on disk when Undo is tapped
            first.undoDiscard(key, message, at: 0)
        }
        let written = try #require(first.chat(key).pending.first)
        await CacheWrites.drain() // what was handed to the disk by now, and nothing a timer would still add

        let next = try app(hub)
        defer { finish(first, next) }
        next.restoreOutbox()
        try #require(next.chat(key).pending.map(\.id) == [written.id], "killed right after, the app lost the message")
        guard how != .heldForEffort else { return } // it goes once the effort is confirmed (`OutboxFlushTests`)
        first.outboxRetry.values.forEach { $0.cancel() }
        try await reconnect(next, hub)
        #expect(hub.sent("POST", messages).count == 1 && next.chat(key).pending.map(\.state) == [.sent])
    }

    /// Connected, or in the moments after the connection dropped, a message leaves at once, but its request starts in a later
    /// turn of the main thread, after the screen was drawn anew. It is on its way to the disk before this one ends.
    @Test func oneThatLeavesAtOnceIsOnItsWayToTheDiskInTheSameTurn() async throws {
        let hub = hub(Transcript()), model = AppModel(stateFolder: folder), socket = SyncSocket()
        model.forgetRestoredForTests()
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { socket })
        model.connectOnly(.demo)
        let row = #"{"machine_id":"m","session_id":"unsent","title":"t","cwd":"/tmp/p","status":"idle","state":"idle"}"#
        model.applySessions([key.machineRef: [try JSON.decoder.decode(Session.self, from: Data(row.utf8))]])
        socket.deliver?(Data(#"{"type":"hello","features":[]}"#.utf8))
        try #require(model.socket(key.group)?.takesWrites == true)

        let folder = folder, then = folder.appendingPathExtension("then")
        #expect(model.sendNow(key, text: "继续"))
        CacheWrites.enqueue { try? FileManager.default.copyItem(at: folder, to: then) } // the disk with what Send itself handed over, and no more
        await CacheWrites.drain()

        let next = AppModel(stateFolder: then)
        next.forgetRestoredForTests()
        defer { finish(model, next); try? FileManager.default.removeItem(at: then) }
        next.restoreOutbox()
        #expect(next.chat(key).pending.map(\.text) == ["继续"], "killed while the screen was being drawn, the app lost the message")
        #expect(next.chat(key).pending.first?.dispatched == false, "no request had left: it goes by itself")
    }

    /// The chat is open: its backlog comes before the outbox goes (`ConnectionStatus.onCaughtUp`).
    @Test(arguments: [false, true]) func anOpenChatsBacklogDoesNotTakeIt(killed: Bool) async throws {
        let shown = #"{"from":"user","text":"Plan a weekend trip.","state":"shown"},{"from":"agent","text":"Saturday hike, Sunday museum."}"#
        // The computer's words differ in spacing only: the same message to the app, two to the case's own checks.
        let typed = #"{"id":"l4#0","seq":4,"role":"user","kind":"text","text":"Check the  train times."},{"id":"l5#0","seq":5,"role":"assistant","kind":"text","text":"Trains leave at 8:10."}"#
        let copy = #"{"id":"l6#0","seq":6,"role":"user","kind":"text","text":"Check the train times.","client_msg_id":"m1"}"#
        let after = shown + #",{"from":"user","text":"Check the  train times.","state":"shown"},{"from":"agent","text":"Trains leave at 8:10."}"#
        let relaunch = #"{"user":{"device":"a","relaunch":true}},"#
        let story = """
        {"name":"unsent_same_words_typed_on_computer","chat":{"machine_id":"m1","session_id":"s1","assistant":false},"devices":["a"],
         "start":{"hub":{"history":"h1","to_seq":3,"interactions":[],"session":{"state":"idle"},"event_stream":"ev1","event_seq":10,"lines":[
          {"id":"l1#0","seq":1,"ts":"2026-01-02T03:04:05Z","role":"user","kind":"text","text":"Plan a weekend trip."},
          {"id":"l2#0","seq":2,"ts":"2026-01-02T03:04:05Z","role":"assistant","kind":"text","text":"Saturday hike, Sunday museum."}]}},
         "steps":[{"socket":{"device":"a","drop":true}},
          \(relaunch)
          {"user":{"device":"a","send":{"id":"m1","text":"Check the train times."}},"expect":{"a":{"messages":[\(shown),{"from":"user","text":"Check the train times.","state":"pending"}]}}},
          \(killed ? relaunch : "")
          {"hub":{"append":[\(typed)],"to_seq":6}},
          {"socket":{"device":"a","open":{"resumed":false}}},
          {"frames":{"a":[{"type":"items","machine_id":"m1","session_id":"s1","history":"h1","items":[\(typed)],"to_seq":6,"from_seq":3,"backlog":true}]}},
          {"wait":1000,"expect":{"a":{"messages":[\(after),{"from":"user","text":"Check the train times.","state":"pending"}],"requests":[{"post":"messages","id":"m1"}]}}},
          {"reply":{"device":"a","write":"m1","status":200,"body":{"ok":true}}},
          {"hub":{"append":[\(copy)],"to_seq":7}},
          {"frames":{"a":[{"type":"items","machine_id":"m1","session_id":"s1","history":"h1","items":[\(copy)],"to_seq":7,"from_seq":6}]}}],
         "end":{"a":{"messages":[\(after),{"from":"user","text":"Check the train times.","state":"shown"}],"cards":{}}}}
        """
        try await SyncRun(JSONDecoder().decode(JSONValue.self, from: Data(story.utf8))).play()
    }

    /// Refused with nothing typed, then sent again with no connection: it goes with a new id, which was never out.
    @Test func aRefusedMessageSentAgainOfflineIsNotTakenEither() async throws {
        let chat = Transcript(), hub = hub(chat), model = try app(hub)
        defer { finish(model) }
        #expect(model.sendNow(key, text: "继续"))
        try await until { model.chat(key).pending.first?.state == .waiting }
        hub.on("POST", messages) { _ in
            throw APIError(status: 409, message: "Finish the draft on the computer first", fields: ["code": "input_draft", "delivered": "none"])
        }
        model.linksUpForTests = true
        model.flushOutbox()
        try await until { model.chat(key).pending.first?.state == .failed }
        let refused = try #require(model.chat(key).pending.first)
        try #require(refused.state == .failed)

        model.linksUpForTests = false
        hub.on("POST", messages, json: #"{"ok":true}"#)
        model.retry(key, refused)
        try await until { model.chat(key).pending.first?.state == .waiting }
        chat.say("继续")
        try await reconnect(model, hub)
        let ids = hub.sent("POST", messages).compactMap { $0.headers[OpRetry.header]?.lowercased() }
        #expect(ids.count == 2 && Set(ids).count == 2 && ids.first == refused.id.uuidString.lowercased(), "\(ids)")
        #expect(model.chat(key).pending.map(\.state) == [.sent])
    }

    // MARK: Sent, the answer lost

    /// It went out, the answer was lost, and it did arrive: the chat has it, with no id on it. Never sent again, nor after
    /// the app was killed.
    @Test(arguments: [false, true]) func aMessageThatArrivedIsNotSentAgain(killed: Bool) async throws {
        let chat = Transcript(), hub = hub(chat), first = try app(hub)
        #expect(first.sendNow(key, text: "继续"))
        try await until { first.chat(key).pending.first?.state == .waiting }
        hub.on("POST", messages) { _ in throw URLError(.timedOut) }
        first.linksUpForTests = true
        first.flushOutbox()
        try await until { hub.sent("POST", messages).count == 1 && first.chat(key).pending.first?.state == .waiting }
        try #require(hub.sent("POST", messages).count == 1)
        first.linksUpForTests = false
        first.outboxRetry.values.forEach { $0.cancel() }
        var model = first
        if killed {
            await save(first)
            model = try app(hub)
            model.restoreOutbox()
            try #require(model.chat(key).pending.count == 1)
        }
        defer { finish(first, model) }

        chat.say("继续") // it had arrived
        hub.on("POST", messages, json: #"{"ok":true}"#)
        try await reconnect(model, hub)
        #expect(hub.sent("POST", messages).count == 1, "typed a second time")
        #expect(model.chat(key).pending.isEmpty)
    }

    /// The app is killed while the request is out: what is on disk by then already says that it may have gone.
    @Test func aRequestOutWhenTheAppWasKilledCountsAsSent() async throws {
        let chat = Transcript(), hub = hub(chat), first = try app(hub), folder = folder
        let copyOfDisk = FileManager.default.temporaryDirectory.appending(path: "unsent-killed-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: copyOfDisk) }
        #expect(first.sendNow(key, text: "继续"))
        try await until { first.chat(key).pending.first?.state == .waiting }
        await save(first)
        hub.on("POST", messages) { _ in
            try FileManager.default.copyItem(at: folder, to: copyOfDisk)
            throw URLError(.timedOut)
        }
        first.linksUpForTests = true
        first.flushOutbox()
        try await until { FileManager.default.fileExists(atPath: copyOfDisk.path) }
        first.linksUpForTests = false

        let next = AppModel(stateFolder: copyOfDisk)
        defer { finish(first, next) }
        next.forgetRestoredForTests()
        next.apiForTests = hub.client
        next.applySessions(first.sessionsByMachine)
        next.restoreOutbox()
        try #require(next.chat(key).pending.count == 1)
        chat.say("继续")
        hub.on("POST", messages, json: #"{"ok":true}"#)
        try await reconnect(next, hub)
        #expect(hub.sent("POST", messages).count == 1, "typed a second time")
        #expect(next.chat(key).pending.isEmpty)
    }

    /// The hand-off sheet follows the message it sent: one the chat's copy settled while its answer was lost did go, and must
    /// not come back as a failure that the person sends again.
    @Test func aHandOffThatArrivedIsReportedSent() async throws {
        let chat = Transcript(), hub = hub(chat), model = try app(hub)
        defer { finish(model) }
        model.linksUpForTests = true
        hub.onAsync("POST", messages) { request in
            // The hub took it, and says so when asked.
            hub.on("GET", "/api/v1/ops/\((request.headers[OpRetry.header] ?? "").lowercased())", json: #"{"state":"done"}"#)
            chat.say("Summarize this mail")
            await model.fill(SessionKey(machineID: "m", sessionID: "unsent"), startingAfter: 0)
            throw URLError(.timedOut)
        }
        let result = await model.sendForHandOff(key, text: "Summarize this mail")
        #expect(result.delivered, "\(result.error ?? "no reason")")
        #expect(hub.sent("POST", messages).count == 1)
    }

    /// An outbox saved before the app kept whether a message had gone out: the words still settle it, as they did.
    @Test func anOlderOutboxKeepsTheOldRule() async throws {
        let chat = Transcript(), hub = hub(chat), model = try app(hub)
        defer { finish(model) }
        let saved = #"{"id":"6F9619FF-8B86-D011-B42D-00C04FC964FF","text":"继续","images":[],"state":{"waiting":{}}}"#
        model.chat(key).pending = [try JSONDecoder().decode(PendingMessage.self, from: Data(saved.utf8))]
        chat.say("继续")
        try await reconnect(model, hub)
        #expect(hub.sent("POST", messages).isEmpty)
        #expect(model.chat(key).pending.isEmpty)
    }
}
