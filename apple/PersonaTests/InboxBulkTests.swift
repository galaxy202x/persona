import XCTest
@testable import Persona
import PersonaWire

/// Bulk filing's arithmetic (InboxBulk: Clear All, a section's Mark All Seen / Clear All, Undo): what a request moves, how the list shows it before and after the hub's
/// answer, the toast, and the scope line in the menu.
final class InboxBulkTests: XCTestCase {
    private func item(_ id: String, done: Bool = false, version: String = "v1") throws -> InboxItem {
        let json = """
        {"id":"\(id)","source":"lark","kind":"dm","account":"feishu","account_name":"飞书","title":"\(id)","preview":"","count":1,
         "version":"\(version)"\(done ? ",\"done_at\":\"2026-11-04T08:00:00Z\",\"done_by\":\"read\"" : "")}
        """
        return try JSON.decoder.decode(InboxItem.self, from: Data(json.utf8))
    }

    func testTargetsAreTheOnesNotInThatStateOnce() throws {
        let a = try item("a"), b = try item("b", done: true), c = try item("c")
        XCTAssertEqual(InboxBulk.targets([a, b, c, a], done: true).map(\.id), ["a", "c"])
        XCTAssertEqual(InboxBulk.targets([a, b, c], done: false).map(\.id), ["b"])
        XCTAssertEqual(try JSON.decoder.decode(InboxItem.self, from: JSONEncoder().encode(a)).version, "v1", "the version is kept in the cache")
    }

    func testMarkingThenSettling() throws {
        let a = try item("a"), b = try item("b"), c = try item("c"), d = try item("d")
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        let shown = InboxBulk.marking([a, b, c, d], keys: ["a", "b", "c"], done: true, now: now)
        XCTAssertEqual(shown.filter(\.isDone).map(\.id), ["a", "b", "c"])
        XCTAssertEqual(shown.first?.doneBy, "user")
        XCTAssertFalse(shown[3].isDone, "an item outside the scope was filed")

        // The hub filed a, b took a new message meanwhile, c is gone.
        var filed = a
        filed.doneAt = now
        filed.doneBy = "user"
        filed.version = "v2"
        let result = InboxBulkResult(changed: [filed], unchanged: [], skipped: [.init(id: "b", reason: "changed"), .init(id: "c", reason: "missing")])
        let settled = InboxBulk.settle(shown, before: ["a": a, "b": b, "c": c], result: result)
        XCTAssertEqual(settled.map(\.id), ["a", "b", "c", "d"])
        XCTAssertEqual(settled[0].version, "v2", "the hub's copy replaces what was shown")
        XCTAssertFalse(settled[1].isDone, "an item with new messages stays open")
        XCTAssertFalse(settled[2].isDone, "an item the hub did not have goes back as it was")
        XCTAssertEqual(InboxBulk.changedSince(result), 1)
        XCTAssertEqual(InboxBulk.message(done: true, result: result), "已将 1 件标为已处理，1 件有新消息，留在收件箱")
    }

    func testMessages() {
        let one = InboxBulkResult(changed: [], unchanged: ["a"], skipped: [])
        XCTAssertEqual(InboxBulk.message(done: true, result: one), "没有要标的")
        XCTAssertEqual(InboxBulk.message(done: false, result: one), "没有要移回的")
    }

    func testScopeLine() {
        XCTAssertEqual(InboxBulk.scopeLine(filters: [], query: "", count: 12), "全部 · 12 件")
        XCTAssertEqual(InboxBulk.scopeLine(filters: ["飞书", "@我"], query: "", count: 3), "飞书 · @我 · 3 件")
        XCTAssertEqual(InboxBulk.scopeLine(filters: [], query: " 周报 ", count: 2), "搜索「周报」 · 2 件")
        XCTAssertEqual(InboxBulk.scopeLine(filters: [], query: "", count: 0), "没有未处理的", "the whole Inbox, nothing open")
        XCTAssertEqual(InboxBulk.scopeLine(filters: [], query: "  ", count: 0), "没有未处理的", "a blank search is no search")
    }

    /// Nothing open under filters or a search names them without a count (#7551): "Nothing left to handle" there read as
    /// the whole Inbox done, when the Inbox outside them may still hold plenty.
    func testScopeLineUnderFiltersWithNothingOpen() {
        XCTAssertEqual(InboxBulk.scopeLine(filters: ["飞书"], query: "", count: 0), "飞书")
        XCTAssertEqual(InboxBulk.scopeLine(filters: ["me", "群聊"], query: "", count: 0), "me · 群聊")
        XCTAssertEqual(InboxBulk.scopeLine(filters: [], query: " 周报 ", count: 0), "搜索「周报」")
        XCTAssertEqual(InboxBulk.scopeLine(filters: ["", "@我"], query: "周报", count: 0), "@我 · 搜索「周报」")
    }

    /// While the list is still read, or after a read that failed, with nothing shown, there is nothing to count: no line
    /// rather than one that says nothing is left (#7551, the web's audit item 84).
    func testNoScopeLineBeforeTheListIsRead() {
        XCTAssertNil(InboxBulk.scopeLine(filters: [], query: "", count: 0, loading: true))
        XCTAssertNil(InboxBulk.scopeLine(filters: ["飞书"], query: "", count: 0, loading: true))
        XCTAssertNil(InboxBulk.scopeLine(filters: [], query: "", count: 0, failed: true))
        XCTAssertNil(InboxBulk.scopeLine(filters: [], query: "周报", count: 0, failed: true))
        XCTAssertEqual(InboxBulk.scopeLine(filters: [], query: "", count: 0, loading: false, failed: false), "没有未处理的")
    }

    // MARK: Clear All (POST /api/v1/inbox/bulk)

    func testDismissShowsAsDismissed() throws {
        let a = try item("a"), b = try item("b")
        let shown = InboxBulk.marking([a, b], keys: ["a"], done: true, now: .now, by: .dismiss)
        XCTAssertTrue(shown[0].isDone)
        XCTAssertEqual(shown[0].doneBy, "dismissed")
        XCTAssertFalse(shown[1].isDone)
        XCTAssertNil(InboxBulk.marking(shown, keys: ["a"], done: false, now: .now)[0].doneBy, "brought back has no done_by")
    }

    func testReplyDecodes() throws {
        let reply = try JSON.decoder.decode(InboxBulkReply.self, from: Data("""
        {"action":"dismiss","changed":[{"id":"a","source":"lark","kind":"dm","account":"feishu","account_name":"飞书","title":"a",
          "preview":"","count":1,"done_at":"2026-11-05T08:00:00Z","done_by":"dismissed"}],"ids":["a"],"unchanged":["c"],
         "skipped":[{"id":"b","reason":"changed"}],"undo":{"action":"reopen","ids":["a"]}}
        """.utf8))
        XCTAssertEqual(reply.ids, ["a"])
        XCTAssertEqual(reply.changed.first?.doneBy, "dismissed", "done_by=dismissed reads")
        XCTAssertTrue(reply.changed.first?.isDone == true)
        XCTAssertEqual(reply.undo, .init(action: "reopen", ids: ["a"]))
        let result = InboxBulk.result(reply)
        XCTAssertEqual(result.unchanged, ["c"])
        XCTAssertEqual(InboxBulk.message(done: true, result: result, action: .dismiss), "已清理 1 件，1 件有新消息，留在收件箱")
        XCTAssertEqual(InboxBulk.message(done: true, result: InboxBulkResult(changed: [], unchanged: [], skipped: []), action: .dismiss), "没有要清理的")

        let reopen = try JSON.decoder.decode(InboxBulkReply.self, from: Data(#"{"action":"reopen","changed":[],"ids":[],"unchanged":[],"skipped":[]}"#.utf8))
        XCTAssertNil(reopen.undo, "a reopen has no undo")
        // The body the undo is sent back as: the reply's own, unchanged.
        let sent = try JSONSerialization.jsonObject(with: JSONEncoder().encode(reply.undo!)) as? [String: Any]
        XCTAssertEqual(sent?["action"] as? String, "reopen")
        XCTAssertEqual(sent?["ids"] as? [String], ["a"])
    }

    func testPerformSendsTheBulkRequestAndKeepsItsUndo() async throws {
        let a = try item("a"), b = try item("b")
        var sent: [(InboxBulk.Action, [String])] = []
        var legacyCalls = 0
        var filed = a
        filed.doneAt = .now
        filed.doneBy = "dismissed"
        let (result, undo) = try await InboxBulk.perform(.dismiss, [a, b],
            bulk: { sent.append(($0, $1.map(\.id))); return InboxBulkReply(action: "dismiss", changed: [filed], unchanged: ["b"], undo: .init(action: "reopen", ids: ["a"])) },
            legacy: { _ in legacyCalls += 1; return InboxBulkResult(changed: [], unchanged: [], skipped: []) })
        XCTAssertEqual(sent.count, 1)
        XCTAssertEqual(sent.first?.0, .dismiss)
        XCTAssertEqual(sent.first?.1, ["a", "b"])
        XCTAssertEqual(legacyCalls, 0)
        XCTAssertEqual(result.changed.map(\.id), ["a"])
        XCTAssertEqual(undo, .bulk(.init(action: "reopen", ids: ["a"]), manager: nil), "撤销 sends the hub's undo")
    }

    func testOlderHub() async throws {
        let a = try item("a")
        for status in [404, 405] {
            var legacy: [String] = []
            let (result, undo) = try await InboxBulk.perform(.done, [a],
                bulk: { _, _ in throw APIError(status: status, message: "not found") },
                legacy: { legacy = $0.map(\.id); return InboxBulkResult(changed: $0, unchanged: [], skipped: []) })
            XCTAssertEqual(legacy, ["a"], "\(status): 已处理 goes to the old request")
            XCTAssertEqual(result.changed.map(\.id), ["a"])
            XCTAssertEqual(undo, .legacy([a]), "and 撤销 the old way")

            // Clear All on an old hub falls back to the Done request too (recorded there as done_by=user), not refused.
            legacy = []
            let (cleaned, cleanUndo) = try await InboxBulk.perform(.dismiss, [a],
                bulk: { _, _ in throw APIError(status: status, message: "not found") },
                legacy: { legacy = $0.map(\.id); return InboxBulkResult(changed: $0, unchanged: [], skipped: []) })
            XCTAssertEqual(legacy, ["a"], "\(status): 全部清理 goes to the old request")
            XCTAssertEqual(cleaned.changed.map(\.id), ["a"])
            XCTAssertEqual(cleanUndo, .legacy([a]), "and 撤销 the old way")
        }
    }

    func testPerformFailureRollsBack() async throws {
        let a = try item("a"), b = try item("b")
        let before = ["a": a]
        let shown = InboxBulk.marking([a, b], keys: ["a"], done: true, now: .now, by: .dismiss)
        do {
            _ = try await InboxBulk.perform(.dismiss, [a],
                bulk: { _, _ in throw APIError(status: 500, message: "boom") },
                legacy: { _ in XCTFail("a server error is no older hub"); return InboxBulkResult(changed: [], unchanged: [], skipped: []) })
            XCTFail("the error went missing")
        } catch let e as APIError {
            XCTAssertEqual(e.status, 500)
        }
        XCTAssertEqual(InboxBulk.rollback(shown, before: before), [a, b], "the failure puts the list back as it was")
    }

    /// Thousands at once (#31188): a hub from before it refuses more than 1000 in one request, so each manager's share goes
    /// in batches of `batchSize`, one after another; a failed batch keeps only its own items, and Undo goes in batches too.
    func testThousandsGoInBatches() async throws {
        let many = try (0..<2500).map { try item("i\($0)") }
        var other = try item("o")
        other.manager = "m-2"
        let groups = InboxBulk.batches(InboxStore.managers(many + [other]))
        XCTAssertEqual(InboxBulk.batchSize, 1000)
        XCTAssertEqual(groups.map { $0.items.count }, [1000, 1000, 500, 1])
        XCTAssertEqual(groups.map { $0.key }, [nil, nil, nil, "m-2"], "each batch keeps its manager")
        XCTAssertEqual(groups.flatMap { $0.items }.map(\.key), (many + [other]).map(\.key), "every item once, in order")

        var sizes: [Int] = []
        let sent = try await InboxBulk.byManager(groups) { _, mine in
            sizes.append(mine.count)
            if mine.count > 1000 { throw APIError(status: 413, message: "too many items in one request") }
            if mine.first?.id == "i1000" { throw APIError(status: 503, message: "offline") }
            return InboxBulkResult(changed: mine, unchanged: [], skipped: [])
        }
        XCTAssertEqual(sizes, [1000, 1000, 500, 1], "one request after another, none over 1000")
        XCTAssertEqual(sent.result.changed.count, 1501)
        XCTAssertEqual(sent.lost.map(\.id), many[1000..<2000].map(\.id), "the failed batch keeps its own items")
        XCTAssertEqual(sent.failure, "offline")
        XCTAssertEqual(InboxBulk.batches(InboxStore.managers(sent.result.changed)).map { $0.items.count }, [1000, 500, 1],
                       "Undo brings back what moved, in batches too")
    }

    func testRetryUsesOnlyEligiblePickedOrVisibleItems() throws {
        var failed = try item("a")
        failed.handling = .init(state: "failed")
        var other = failed
        other.manager = "other"
        var legacy = try item("b")
        legacy.agent = .init(state: "failed")
        var fallback = try item("c")
        fallback.now = "failed"
        var waiting = legacy
        waiting.handling = .init(state: "waiting")
        var closed = failed
        closed.doneAt = Date()
        var suggested = failed
        suggested.suggestion = .init(version: 1, kind: "reply", text: "Draft")
        var busy = failed
        busy.agent = .init(state: "running")
        var queued = failed
        queued.agent = .init(state: "queued")
        let excluded = [waiting, closed, suggested, busy, queued, try item("d")]
        XCTAssertTrue([failed, legacy, fallback].allSatisfy(InboxBulk.isRetryable))
        XCTAssertFalse(excluded.contains(where: InboxBulk.isRetryable))
        let visible = excluded + [failed, failed, legacy, fallback]
        XCTAssertEqual(InboxBulk.retryTargets(visible: visible, selected: [], hasSelection: false), [failed, legacy, fallback])
        XCTAssertEqual(InboxBulk.retryTargets(visible: visible, selected: [other, failed, busy], hasSelection: true), [other, failed])
        XCTAssertTrue(InboxBulk.retryTargets(visible: visible, selected: excluded, hasSelection: true).isEmpty)
        XCTAssertTrue(InboxBulk.retryTargets(visible: visible, selected: [], hasSelection: true).isEmpty)
        XCTAssertEqual(InboxBulk.confirmFrom, 10)
    }

    @MainActor
    func testSelectionCountsMatchRetryTargetsAcrossFoldsAndRefreshes() throws {
        var first = try item("first")
        first.handling = .init(state: "failed")
        var mail = try item("mail")
        mail.source = "mail"
        mail.now = "failed"
        var collapsed = try item("collapsed")
        collapsed.tier = "noise"
        collapsed.agent = .init(state: "failed")
        var closed = try item("closed", done: true)
        closed.handling = .init(state: "failed")
        var suggested = try item("suggested")
        suggested.handling = .init(state: "failed")
        suggested.suggestion = .init(version: 1, kind: "reply", text: "Draft")
        var busy = try item("busy")
        busy.handling = .init(state: "failed")
        busy.agent = .init(state: "running")
        let items = [first, mail, collapsed, closed, suggested, busy]
        let memo = InboxProjectionMemo()
        let filter = InboxProjection.Filter(selectionGrouping: "")
        let projection = memo(items, filter: filter, revision: 1)
        var state = InboxProjection.Visibility(choice: .all, folds: InboxFolds(), groupFoldsJSON: "", hasAgents: false)
        XCTAssertEqual(projection.retryableOpenKeys, [first.key, mail.key, collapsed.key])
        func check(_ visible: [InboxItem], picked: Set<String> = []) {
            let selected = projection.openItems.filter { picked.contains($0.key) }
            let targets = InboxBulk.retryTargets(visible: visible, selected: selected, hasSelection: !picked.isEmpty)
            let summary = projection.selection(picked, state: state)
            XCTAssertEqual(summary.retryCount, targets.count)
            XCTAssertEqual(summary.count, selected.count)
            XCTAssertEqual(summary.canMerge, InboxStore.canMerge(selected))
            XCTAssertEqual(summary.all, !visible.isEmpty && visible.allSatisfy { picked.contains($0.key) })
            XCTAssertEqual(summary.hasVisible, !visible.isEmpty)
        }
        check([first, mail, suggested, busy])
        state.groupFoldsJSON = #"{"|action|lark":false}"#
        check([mail])
        check([mail], picked: [first.key, collapsed.key, mail.key])
        check([mail], picked: [closed.key, suggested.key, busy.key])
        let channel = memo(items, filter: .init(selectionGrouping: "channel"), revision: 1)
        XCTAssertEqual(channel.selection([], state: state).retryCount, 2)
        var byChannel = state
        byChannel.groupFoldsJSON = #"{"|action|ch:lark:first":false}"#
        XCTAssertEqual(channel.selection([], state: byChannel).retryCount, 1)
        let day = Calendar.current.startOfDay(for: Date(timeIntervalSince1970: 1_800_000_000))
        var today = first
        today.updatedAt = day
        let timed = memo([today, mail], filter: .init(selectionGrouping: "time", groupingDay: day), revision: 2)
        var byTime = state
        byTime.groupFoldsJSON = #"{"|action|today":false}"#
        XCTAssertEqual(timed.selection([], state: byTime).retryCount, 1)
        state.folds.toggle("action")
        check([])
        state.choice = .action
        check([mail])
        state.choice = .noise
        check([collapsed])
        state.choice = .done
        check([])
        state.choice = .action
        let single = memo(items, filter: .init(query: "first", selectionGrouping: ""), revision: 1)
        XCTAssertEqual(single.selection([], state: state).retryCount, 1)
        state.hasAgents = true
        XCTAssertEqual(single.selection([], state: state).retryCount, 0)
        state.groupFoldsJSON = ""
        XCTAssertEqual(single.selection([], state: state).retryCount, 1)
        first.handling = .init(state: "waiting")
        let refreshed = memo([first], filter: .init(query: "first", selectionGrouping: ""), revision: 2)
        XCTAssertEqual(refreshed.selection([], state: state).retryCount, 0)
    }

    func testRetryPayloadAndResult() async throws {
        let hub = FakeHub()
        let path = "/api/v1/inbox/bulk"
        hub.on("POST", path, json: #"{"action":"retry","changed":null,"unchanged":["a"],"skipped":[{"id":"b","reason":"stale"}],"failed":["c"]}"#)
        let items = try [item("a"), item("b"), item("c")]
        let reply = try await hub.client.manager("other").retryFailedInbox(items)
        let request = try XCTUnwrap(hub.sent("POST", path).first)
        XCTAssertEqual(request.headers["X-Persona-Manager"], "other")
        let body = try XCTUnwrap(JSONSerialization.jsonObject(with: XCTUnwrap(request.body)) as? [String: Any])
        XCTAssertEqual(body.count, 2)
        XCTAssertEqual(body["action"] as? String, "retry")
        XCTAssertEqual(body["ids"] as? [String], items.map(\.id))
        XCTAssertTrue(reply.changed.isEmpty)
        XCTAssertEqual(reply.unchanged, ["a"])
        XCTAssertEqual(reply.skipped.map(\.id), ["b"])
        XCTAssertEqual(reply.failed, ["c"])
        XCTAssertNil(reply.undo)
    }

    func testRetryBatchesAndPartialFailure() async throws {
        let many = try (0..<1003).map { try item("row\($0)") }
        var other = many[0]
        other.manager = "other"
        var sizes: [Int] = []
        let summary = try await InboxBulk.retry(many + [other]) { manager, items in
            sizes.append(items.count)
            if manager == "other" { throw APIError(status: 503, message: "offline") }
            if items.count == 1000 { return InboxBulkReply(changed: items) }
            var reply = InboxBulkReply(unchanged: [items[0].id], skipped: [.init(id: items[1].id, reason: "stale")])
            reply.failed = [items[2].id]
            return reply
        }
        XCTAssertEqual(sizes, [1000, 3, 1])
        XCTAssertEqual([summary.queued, summary.unchanged, summary.skipped, summary.failed], [1000, 1, 1, 2])
        XCTAssertEqual(summary.failure, "offline")
        XCTAssertEqual(summary.message, "已排队重试：1000 · 未变更：1 · 已跳过：1 · 失败：2。部分请求失败：offline")
    }

    func testRetryDoesNotFallBackToFilingOnOlderHubs() async throws {
        do {
            _ = try await InboxBulk.retry([item("failed")]) { _, _ in
                throw APIError(status: 404, message: "Unavailable")
            }
            XCTFail("Expected the failed request to be reported")
        } catch let failure as APIError {
            XCTAssertEqual(failure.status, 404)
        }
    }

    func testConfirmsFromTen() {
        XCTAssertFalse(InboxBulk.needsConfirm(9))
        XCTAssertTrue(InboxBulk.needsConfirm(10))
        XCTAssertEqual(InboxBulk.confirmTitle, "全部清理？")
        XCTAssertEqual(InboxBulk.confirmButton(count: 12), "清理 12 件")
        XCTAssertEqual(InboxBulk.confirmMessage(count: 12, filters: ["飞书"], query: ""), "将清理 12 件（飞书）。之后进来的新消息不受影响，完成后可以撤销。")
    }
}
