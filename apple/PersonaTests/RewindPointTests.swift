import Foundation
import Testing
@testable import Persona
import PersonaKit
import PersonaWire

/// Rewinding a Persona conversation to any point (`RewindPoint`, `RewindTurn`, `RewindPointModel`): which points can be chosen,
/// the list of turns, what the confirmation is checked against and what the hub is sent.
@MainActor
struct RewindPointTests {
    private static let repo = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
    private static let key = SessionKey(machineID: "box", sessionID: "conv")
    private static let path = "/api/v1/sessions/box/conv/rewind"

    // MARK: The shared fixture

    private struct Fixture: Decodable {
        struct Case: Decodable {
            var name: String
            var description: String
            var input: Input
            var expected: RewindPoint
        }
        /// The rule's input, with the session's `can_fork` beside it.
        struct Input: Decodable {
            var rule: RewindEditEligibilityInput
            var canFork: Bool
            enum CodingKeys: String, CodingKey { case session }
            enum SessionKeys: String, CodingKey { case canFork = "can_fork" }
            init(from decoder: Decoder) throws {
                rule = try RewindEditEligibilityInput(from: decoder)
                let session = try decoder.container(keyedBy: CodingKeys.self).nestedContainer(keyedBy: SessionKeys.self, forKey: .session)
                canFork = try session.decodeIfPresent(Bool.self, forKey: .canFork) ?? false
            }
        }
        var version: Int
        var cases: [Case]
    }

    @Test func replaysTheRewindPointsFixture() throws {
        let data = try Data(contentsOf: Self.repo.appending(path: "spec/fixtures/rewind-edit/rewind_points.json"))
        let fixture = try JSON.decoder.decode(Fixture.self, from: data)
        #expect(fixture.version == 1)
        #expect(fixture.cases.count == 26)
        for c in fixture.cases {
            #expect(RewindPoint.evaluate(c.input.rule, canFork: c.input.canFork) == c.expected, "'\(c.name)': \(c.description)")
        }
    }

    // MARK: Data

    private func items(_ json: String) throws -> [Item] { try JSON.decoder.decode([Item].self, from: Data(json.utf8)) }

    /// A summary with a turn before it, then one turn of every kind of starter.
    private func conversation() throws -> [Item] {
        try items(#"""
        [{"id":"trip#0","seq":1,"role":"user","kind":"text","text":"Plan a trip","before_compact":true},
         {"id":"tripA#0","seq":2,"role":"assistant","kind":"text","text":"Two towns fit","before_compact":true},
         {"id":"old#0","seq":3,"role":"user","kind":"text","text":"Under 300","before_compact":true},
         {"id":"news#0","seq":10,"role":"user","kind":"text","text":"Any strikes?","source":{"kind":"patrol","title":"Morning news"}},
         {"id":"newsA#0","seq":11,"role":"assistant","kind":"text","text":"None"},
         {"id":"relay#0","seq":20,"role":"user","kind":"text","text":"Check-in moved","source":{"kind":"conversation","conversation_id":"c2","title":"Hotel"}},
         {"id":"sup#0","seq":30,"role":"user","kind":"text","text":"Two tasks need a look","source":{"kind":"supervision","title":"Retry loop"}},
         {"id":"supA#0","seq":31,"role":"assistant","kind":"text","text":"Sent it back"},
         {"id":"ask#0","seq":40,"role":"user","kind":"text","text":"Book the\n second hotel"},
         {"id":"askA#0","seq":41,"role":"assistant","kind":"text","text":"Which dates?"}]
        """#)
    }

    private func session(state: String = "idle", anyPoint: Bool = true, extra: String = "") throws -> Session {
        try JSON.decoder.decode(Session.self, from: Data(#"""
        {"machine_id":"box","session_id":"conv","assistant":true,"agent":"claude","status":"\#(state)","state":"\#(state)","can_fork":true\#(extra),
         "capabilities":{"read":true,"send":true,"rewind":true,"rewind_code":false,"edit_in_place":true\#(anyPoint ? #","rewind_any_point":true"# : "")}}
        """#.utf8))
    }

    /// The chat behind the sheet and the hub it asks, both changed by a test at will.
    @MainActor private final class World {
        var chat: RewindPointModel.Chat
        var answer: RewindPreview
        /// Asked in turn before `answer`.
        var answers: [Result<RewindPreview, Error>] = []
        var asked: [String] = []
        var sent: [APIClient.RewindPointBody] = []
        var composed: [String] = []
        var prompt: String?
        var refusal: APIError?
        var pages: [APIClient.ItemsResponse] = []
        var before: [Int?] = []
        var onPreview: () -> Void = {}

        init(_ chat: RewindPointModel.Chat, _ answer: RewindPreview) { (self.chat, self.answer) = (chat, answer) }

        var hub: RewindPointModel.Hub {
            RewindPointModel.Hub(
                chat: { self.chat },
                page: { self.before.append($0); return self.pages.removeFirst() },
                item: { _ in throw URLError(.fileDoesNotExist) },
                preview: { self.asked.append($0); self.onPreview(); return try self.answers.isEmpty ? self.answer : self.answers.removeFirst().get() },
                rewind: { body in
                    self.sent.append(body)
                    if let refusal = self.refusal { throw refusal }
                    var result = Rewind.Result()
                    result.prompt = self.prompt
                    return result
                },
                compose: { self.composed.append($0) })
        }
    }

    private func world(_ target: String, state: String = "idle", _ change: (inout RewindPreview) -> Void = { _ in }) throws -> World {
        var preview = RewindPreview(targetItemID: target, turns: 1, boundary: "askA")
        change(&preview)
        return World(.init(session: try session(state: state), history: "h1", items: try conversation()), preview)
    }

    private func page(_ items: [Item], history: String = "h1", more: Bool) throws -> APIClient.ItemsResponse {
        var page = try JSON.decoder.decode(APIClient.ItemsResponse.self, from: Data(#"{"items":[],"has_more":\#(more),"history":"\#(history)"}"#.utf8))
        page.items = items
        return page
    }

    // MARK: Turns

    @Test func everyTurnIsListedWithWhoStartedIt() throws {
        let turns = RewindTurn.list(try conversation()) { $0 }
        #expect(turns.map(\.id) == ["trip#0", "old#0", "news#0", "relay#0", "sup#0", "ask#0"])
        #expect(turns.map(\.source) == [.you, .you, .scheduled, .conversation, .supervision, .you])
        #expect(turns.last?.preview == "Book the second hotel")
        #expect(turns[3].preview == "Check-in moved")
        #expect(turns.map(\.replyBefore) == [nil, "tripA#0", "tripA#0", "newsA#0", "newsA#0", "supA#0"])
    }

    @Test func onePictureAndItsWordsAreOneTurnAndAQueuedMessageIsNone() throws {
        let turns = RewindTurn.list([
            Item(id: "m#0", seq: 1, role: "user", kind: .image, text: nil),
            Item(id: "m#1", seq: 2, role: "user", kind: .text, text: "This one"),
            Item(id: "q#0", seq: 3, role: "user", kind: .text, text: "And this", queued: true),
        ]) { $0 }
        #expect(turns.map(\.id) == ["m#0"])
        #expect(turns.first?.preview == "This one")
        #expect(turns.first?.entry.map(\.id) == ["m#0", "m#1"])
    }

    @Test func aRefusedFailedOrInterruptedLastTurnOffersTheWayBack() throws {
        let asked = try conversation()
        let isError: (String) -> Bool = { APIErrorInfo.parse($0) != nil }
        func stuck(_ last: [Item], failed: Bool = false) -> String? {
            RewindTurn.stuck(asked + last, failed: failed, isError: isError)?.id
        }
        #expect(stuck([]) == nil)
        #expect(stuck([], failed: true) == "ask#0")
        #expect(stuck([Item(id: "e#0", seq: 42, role: "assistant", kind: .text, text: "API Error: 500 Internal error")]) == "ask#0")
        #expect(stuck([Item(id: "n#0", seq: 42, role: "system", kind: .notice, text: "Interrupted")]) == "ask#0")
        // It went on after the error, and a new turn is not the refused one.
        #expect(stuck([Item(id: "e#0", seq: 42, role: "assistant", kind: .text, text: "API Error: 500 Internal error"),
                       Item(id: "x#0", seq: 43, role: "assistant", kind: .text, text: "Done")]) == nil)
        #expect(stuck([Item(id: "e#0", seq: 42, role: "assistant", kind: .text, text: "API Error: 500 Internal error"),
                       Item(id: "y#0", seq: 43, role: "user", kind: .text, text: "Again")]) == nil)
    }

    // MARK: The requests

    @Test func thePreviewAndTheRewindSendWhatTheWebSends() async throws {
        let hub = FakeHub()
        hub.on("POST", Self.path, json: #"{"target_item_id":"sup#0","moved":true,"turns":2,"supervision":1,"waiting":3,"working":true,"told_again":true,"boundary":"askA"}"#)
        let preview = try await hub.client.previewRewind(Self.key, at: "supA#0")
        #expect(preview == RewindPreview(targetItemID: "sup#0", moved: true, turns: 2, supervision: 1, working: true, waiting: 3, toldAgain: true, boundary: "askA"))
        _ = try await hub.client.rewind(Self.key, to: .init(targetItemID: "sup#0", stop: true, expectedHistory: "h1", expectedBoundary: "askA"))
        let bodies = try hub.sent("POST", Self.path).map { request -> NSDictionary in
            let raw = try #require(request.body)
            return try #require(try JSONSerialization.jsonObject(with: raw) as? NSDictionary)
        }
        #expect(bodies == [
            ["target_item_id": "supA#0", "restore": "preview"],
            ["target_item_id": "sup#0", "restore": "conversation", "reason": "rewind", "stop": true, "expected_history": "h1", "expected_boundary": "askA"],
        ])
    }

    // MARK: The confirmation

    @Test func theRewindNamesThePointShownWithItsTokenAndBoundary() async throws {
        let world = try world("ask#0")
        world.prompt = "Book the second hotel"
        let model = RewindPointModel(start: "ask#0", hub: world.hub)
        #expect(!model.ready)
        let early = await model.confirm()
        #expect(!early && world.sent.isEmpty) // nothing goes before its preview
        await model.runCheck()
        #expect(model.ready && !model.changed && !model.stops)
        #expect(model.cut?.source == .you)
        let done = await model.confirm()
        #expect(done)
        #expect(world.sent == [.init(targetItemID: "ask#0", expectedHistory: "h1", expectedBoundary: "askA")])
        #expect(world.composed == ["Book the second hotel"])
        // The chat it moved is not asked about again while the sheet leaves.
        world.chat.history = "h2"
        await model.runCheck()
        let again = await model.confirm()
        #expect(!again && world.asked == ["ask#0"] && world.sent.count == 1)
    }

    @Test func onlyTheOwnersWordsGoBackIntoTheComposer() async throws {
        // Supervision, a reply, and a cut that starts at another message than the one asked for.
        for (start, target, moved) in [("sup#0", "sup#0", false), ("supA#0", "supA#0", false), ("ask#0", "sup#0", true)] {
            let world = try world(target) { $0.moved = moved }
            world.prompt = "Two tasks need a look"
            let model = RewindPointModel(start: start, hub: world.hub)
            await model.runCheck()
            let done = await model.confirm()
            #expect(done && world.composed.isEmpty, "\(start)")
        }
    }

    @Test func aReplyOffersTheWholeTurnItIsIn() async throws {
        let world = try world("supA#0") { $0.midTurn = true }
        let model = RewindPointModel(start: "supA#0", hub: world.hub)
        await model.runCheck()
        #expect(model.cut?.reply == true)
        #expect(model.cut?.words == "Sent it back")
        #expect(model.cut?.turn?.id == "sup#0")
        model.choose("sup#0")
        #expect(!model.ready) // another point, another preview
    }

    @Test func aRunningTurnIsStoppedByTheSameRequest() async throws {
        let world = try world("ask#0", state: "working") { $0.working = true }
        let model = RewindPointModel(start: "ask#0", hub: world.hub)
        await model.runCheck()
        #expect(model.stops)
        // Its own steps keep coming, and go with it: no new check for them.
        world.chat.items.append(Item(id: "step#0", seq: 42, role: "assistant", kind: .text, text: "Looking"))
        #expect(model.ready && !model.changed)
        let done = await model.confirm()
        #expect(done)
        #expect(world.sent.first?.stop == true)
    }

    @Test func aChatThatMovedOnIsCheckedAgainBeforeItCanBeConfirmed() async throws {
        let changes: [(String, (inout RewindPointModel.Chat) throws -> Void)] = [
            ("a turn was added", { $0.items.append(Item(id: "late#0", seq: 50, role: "user", kind: .text, text: "Late")) }),
            ("the transcript was rewritten", { $0.history = "h2" }),
            ("a turn started", { $0.session = try self.session(state: "working") }),
            ("a message waits", { $0.session = try self.session(extra: #","queued":["next"]"#) }),
        ]
        for (name, change) in changes {
            let world = try world("sup#0")
            let model = RewindPointModel(start: "sup#0", hub: world.hub)
            await model.runCheck()
            try change(&world.chat)
            #expect(!model.ready && model.changed, "\(name)")
            let stale = await model.confirm()
            #expect(!stale && world.sent.isEmpty, "\(name)")
            await model.runCheck()
            #expect(model.ready && world.asked == ["sup#0", "sup#0"], "\(name)")
        }
    }

    @Test func aPreviewOvertakenByTheChatIsNotShown() async throws {
        let world = try world("sup#0")
        let model = RewindPointModel(start: "sup#0", hub: world.hub)
        world.onPreview = { world.chat.history = "h2" }
        await model.runCheck()
        #expect(!model.ready && model.preview == nil)
    }

    @Test func aRefusalStaysOnTheConfirmationUntilItIsCheckedAgain() async throws {
        let world = try world("sup#0")
        let model = RewindPointModel(start: "sup#0", hub: world.hub)
        await model.runCheck()
        world.refusal = APIError(status: 409, message: "x", fields: ["code": "rewind_mismatch"])
        let done = await model.confirm()
        #expect(!done && world.composed.isEmpty)
        #expect(model.error == String(localized: "The chat changed in the meantime. Check again."))
        model.checkAgain()
        #expect(model.error == nil && !model.ready)
        await model.runCheck()
        #expect(model.ready && world.asked.count == 2)
    }

    /// The hub refused it before this phone heard of the change: the same turn, picked again from the list, is asked about again.
    @Test func reselectingSameTurnAfterRefusalOrPreviewErrorRechecksServer() async throws {
        let world = try world("sup#0")
        let answer = { (turns: Int, boundary: String) in Result<RewindPreview, Error>.success(RewindPreview(targetItemID: "sup#0", turns: turns, boundary: boundary)) }
        world.answers = [answer(1, "b1"), answer(2, "b2")]
        world.refusal = APIError(status: 409, message: "changed", fields: ["code": "rewind_mismatch"])
        let model = RewindPointModel(start: "sup#0", hub: world.hub)
        await model.runCheck()
        #expect(model.ready && model.preview?.boundary == "b1")
        let done = await model.confirm()
        #expect(!done && model.error != nil)
        model.choose(nil)
        model.choose("sup#0")
        #expect(model.error == nil && !model.ready)
        await model.runCheck()
        #expect(world.asked.count == 2)
        #expect(model.preview?.boundary == "b2" && model.preview?.turns == 2)
    }

    @Test func reselectingSameTurnAfterTransientPreviewFailureRetries() async throws {
        let world = try world("sup#0")
        world.answers = [.failure(URLError(.timedOut))]
        let model = RewindPointModel(start: "sup#0", hub: world.hub)
        await model.runCheck()
        #expect(!model.ready && model.error != nil)
        model.choose(nil)
        model.choose("sup#0")
        await model.runCheck()
        #expect(world.asked.count == 2)
        #expect(model.ready && model.error == nil)
    }

    // MARK: The list

    @Test func theListIsNewestFirstAndSaysWhyARowIsOutOfReach() async throws {
        let world = try world("ask#0"), all = try conversation()
        world.pages = [try page(Array(all[3...]), more: true), try page(Array(all[..<3]), more: false)]
        let model = RewindPointModel(start: "ask#0", hub: world.hub)
        model.choose(nil)
        await model.refresh()
        #expect(model.rows.map(\.id) == ["ask#0", "sup#0", "relay#0", "news#0"])
        #expect(model.more && model.rows.allSatisfy(\.point.canRewind))
        await model.loadOlder()
        #expect(world.before == [nil, 10])
        #expect(!model.more)
        #expect(model.rows.map(\.id).suffix(2) == ["old#0", "trip#0"])
        let old = model.rows[4], first = model.rows[5]
        #expect(!old.point.canRewind && old.branch == "tripA#0" && old.blocked == RewindPointBlock.beforeCompact.text)
        // Nothing was answered before the first turn: there is nowhere to branch.
        #expect(first.branch == nil && first.blocked != nil && first.blocked != old.blocked)
    }

    @Test func aPageThatGoesNowhereEndsTheList() async throws {
        let world = try world("ask#0"), newest = Array(try conversation()[3...])
        world.pages = [try page(newest, more: true), try page(newest, more: true)]
        let model = RewindPointModel(start: "ask#0", hub: world.hub)
        await model.refresh()
        await model.loadOlder()
        #expect(!model.more && model.rows.count == 4)
    }

    // MARK: The entry

    @Test func aReplyAndAnybodysMessageOfferRewindOnlyWithTheCapability() {
        let menu = MessageMenu()
        #expect(!MessageActionBar.rewinds(id: "supA#0", isUser: false, menu: menu))
        menu.rewindsToPoint = { id, _ in id != "trip#0" }
        #expect(MessageActionBar.rewinds(id: "supA#0", isUser: false, menu: menu))
        #expect(MessageActionBar.rewinds(id: "sup#0", isUser: true, menu: menu))
        #expect(!MessageActionBar.rewinds(id: "trip#0", isUser: true, menu: menu))
        menu.viewingHistory = { true }
        #expect(!MessageActionBar.rewinds(id: "supA#0", isUser: false, menu: menu))
    }

    /// A sub-Agent's messages are not in the conversation behind them, and Background activity only shows it.
    @Test func nothingRewindsWhileASubAgentOrBackgroundActivityIsShown() throws {
        let agent = Subagent(id: "a1", sessionID: "conv@a1", running: true)
        for legacy in [false, true] {
            let menu = MessageMenu()
            menu.rewind = { _, _, _ in }
            menu.rewindBlock = { "" }
            if !legacy { menu.rewindsToPoint = { _, _ in true } }
            let id = legacy ? UUID().uuidString + "#0" : "sub#0"
            let bar = MessageBarInfo(id: id, text: "Compare", isUser: true, pending: false)
            func offers() -> Bool {
                let actions = MessageActionBar.actions(for: bar, menu: menu, placement: nil).map(\.placement)
                #expect(actions.contains(.rewindConversation) == MessageActionBar.rewinds(id: id, isUser: true, menu: menu))
                return actions.contains(.rewindConversation)
            }
            menu.shows(Self.key, viewing: nil, readOnly: false)
            #expect(offers())
            menu.shows(Self.key, viewing: agent, readOnly: false)
            #expect(!offers())
            menu.askRewind(to: id)
            #expect(menu.rewindPoint == nil)
            menu.shows(Self.key, viewing: nil, readOnly: true)
            #expect(!offers())
        }
    }

    @Test func aRewindAskedForClosesWhenTheChatShowsSomethingElse() {
        let other = SessionKey(machineID: "box", sessionID: "other")
        let agent = Subagent(id: "a1", sessionID: "conv@a1", running: true)
        for (key, viewing) in [(other, nil), (Self.key, agent)] as [(SessionKey, Subagent?)] {
            let menu = MessageMenu()
            menu.shows(Self.key, viewing: nil, readOnly: false)
            menu.askRewind(to: "sup#0")
            menu.rewinding = RewindAsk(id: "sup#0", text: "")
            menu.shows(Self.key, viewing: nil, readOnly: false) // the page appeared again
            #expect(menu.rewindPoint == RewindStart(key: Self.key, id: "sup#0"))
            menu.shows(key, viewing: viewing, readOnly: false)
            #expect(menu.rewindPoint == nil && menu.rewinding == nil)
        }
    }

    /// The chat shows another conversation before a rewind is answered, or while the list leaves for a branch: both stay with
    /// the conversation they were asked for.
    @Test func whatWasAskedStaysInItsConversationWhenTheChatMovesOn() throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "rewind-target-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }
        let app = AppModel(stateFolder: folder), menu = MessageMenu()
        let other = SessionKey(machineID: "box", sessionID: "other")
        var forked: [SessionKey] = []
        func show(_ key: SessionKey) { // as the chat binds its menu
            menu.shows(key, viewing: nil, readOnly: false)
            menu.edit = { app.putIntoComposer(key, $0) }
            menu.fork = { _ in forked.append(key) }
        }
        app.drafts[other] = "Half a thought"
        show(Self.key)
        let hub = RewindPointSheet.hub(app, Self.key), fork = menu.branching(from: Self.key)
        show(other)
        hub.compose("Book the second hotel")
        #expect(app.drafts[Self.key] == "Book the second hotel")
        #expect(app.drafts[other] == "Half a thought")
        fork?("supA#0")
        #expect(forked == [Self.key])
        #expect(menu.branching(from: Self.key) == nil) // tapped in a sheet already leaving
    }

    /// The bar is as wide as its actions, for a message the chat's own list does not hold too.
    @Test func theBarCountsTheActionsItShows() throws {
        let menu = MessageMenu()
        menu.rewindsToPoint = { _, item in item != nil }
        for item in [try conversation()[7], nil] {
            let bar = MessageBarInfo(id: "supA#0", text: "Sent it back", isUser: false, pending: false, starItem: item)
            #expect(MessageActionBar.count(id: bar.id, isUser: false, menu: menu, item: bar.starItem)
                == MessageActionBar.actions(for: bar, menu: menu, placement: nil).count)
        }
    }
}
