import Foundation
import Observation
import SwiftUI
import Synchronization
import Testing
import UIKit
@testable import Persona
import PersonaWire

/// The HTML pages a reply shows (`visualization` items, #41217): what the item says, where its card stands, how the page is
/// read, and what the card says without one. The scheme runs in zh-Hans.
@MainActor struct ReplyPageTests {
    private func decode(_ json: String) throws -> Item { try JSON.decoder.decode(Item.self, from: Data(json.utf8)) }

    /// A page of the reply at `seq`, `page` its `visualization` object as the hub sends it.
    private func page(_ seq: Int, _ part: Int = 1, _ page: String = #"{"path":"latency-by-region.html","title":"Latency by region"}"#) throws -> Item {
        try decode("{\"id\":\"\(seq)#\(part)\",\"seq\":\(seq),\"role\":\"assistant\",\"kind\":\"visualization\",\"visualization\":\(page)}")
    }

    private func item(_ seq: Int, _ kind: ItemKind, role: String = "assistant", text: String? = nil, tool: String? = nil,
                      input: JSONValue? = nil, id: String? = nil) -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: nil, role: role, kind: kind, text: text, toolUseID: id, toolName: tool, toolInput: input,
             isError: nil, image: nil)
    }

    // MARK: The item

    @Test func aPageKeepsItsKindAndItsName() throws {
        let orca = try page(2, 1, #"{"path":"latency-by-region.html","title":" Latency\n by region "}"#)
        #expect(orca.kind == .visualization)
        #expect(orca.visualization?.name == "Latency by region" && orca.visualization?.wide == false)
        let codex = try page(2, 1, #"{"path":"/home/example/.codex/visualizations/2026/12/24/s1/chart.html","mode":"wide"}"#)
        #expect(codex.visualization?.name == "chart.html" && codex.visualization?.wide == true)
        #expect(try page(2, 1, #"{"path":"C:\\pages\\errors.html","title":""}"#).visualization?.name == "errors.html")
        #expect(try JSON.decoder.decode(Item.self, from: JSON.encoder.encode(orca)) == orca, "the chat's cache keeps it")
    }

    @Test func anOddPageNeverCostsTheItem() throws {
        for odd in [#""n/a""#, "[]", "3", #"{"path":7,"title":false,"mode":[]}"#] {
            let item = try page(2, 1, odd)
            #expect(item.kind == .visualization && item.visualization?.name == "", "\(odd)")
        }
        #expect(try decode(#"{"id":"m","seq":1,"role":"assistant","kind":"text","text":"Hi"}"#).visualization == nil)
    }

    @Test func itsPageIsReadFromItsOwnChat() throws {
        let stamped = ChatStore.withImageRefs([try page(2)], SessionKey(group: "work", machineID: "studio", sessionID: "s1"))
        #expect(stamped.first?.visualization?.ref == "work|studio/s1/2#1")
    }

    // MARK: Where its card stands

    private func kinds(_ lines: [ChatLine]) -> [String] {
        lines.map { line in
            switch line.content {
            case .row(.user): "user"
            case .row(.assistant): "answer"
            case .row(.page(let item)): "page " + item.id
            case .work(_, let items, _, _, _): "work \(items.count)"
            case .turnChanges: "changes"
            default: "other"
            }
        }
    }

    private func lines(_ items: [Item], live: String? = nil) -> [ChatLine] {
        ChatLines(openWork: [], includeTurnChanges: true, turnChangesCwd: "/home/example/app")
            .build(ChatStore.rebuild(items, settled: nil).blocks, live: live)
    }

    private var asked: Item { item(1, .text, role: "user", text: "Which region is slow?") }
    private func call(_ seq: Int) -> [Item] {
        [item(seq, .toolUse, tool: "Bash", id: "t\(seq)"), item(seq + 1, .toolResult, role: "user", text: "ok", id: "t\(seq)")]
    }

    @Test func aReplysPagesFollowItsWords() throws {
        let reply = [asked] + call(2) + [item(4, .text, text: "Europe is."), try page(4), try page(4, 2)]
        #expect(kinds(lines(reply)) == ["user", "work 1", "answer", "page 4#1", "page 4#2"])
        #expect(kinds(lines(reply, live: "1#0")) == ["user", "work 1", "answer", "page 4#1", "page 4#2"], "while the turn runs too")
    }

    @Test func aPageShownOnTheWayStaysOutOfTheWork() throws {
        let reply = [asked, item(2, .text, text: "The first numbers:"), try page(2)] + call(3) + [item(5, .text, text: "Europe is.")]
        #expect(kinds(lines(reply)) == ["user", "work 2", "page 2#1", "answer"])
    }

    @Test func aPageAloneIsAnAnswer() throws {
        let reply = [asked, try page(2)]
        #expect(kinds(lines(reply)) == ["user", "page 2#1"])
    }

    @Test func whatFollowsAnAnswerStillFollowsItsPages() throws {
        let edit = [item(2, .toolUse, tool: "Edit", input: .object(["file_path": .string("/home/example/app/main.swift"), "old_string": .string("a"),
                                                                     "new_string": .string("b")]), id: "e"),
                    item(3, .toolResult, role: "user", text: "ok", id: "e")]
        let done = [asked] + edit + [item(4, .text, text: "Done.")]
        #expect(kinds(lines(done)) == ["user", "work 1", "answer", "changes"])
        let shown = done + [try page(4)]
        #expect(kinds(lines(shown)) == ["user", "work 1", "answer", "page 4#1", "changes"])
    }

    @Test func aPageAloneEndsTheWaitForAReply() throws {
        var feedback = ChatSendFeedback(id: UUID(), startedAt: .now, afterSequence: 1)
        feedback.echo(sequence: 2)
        let reply = try page(3)
        #expect(feedback.answered(by: reply))
    }

    // MARK: Reading it

    private final class Reads: Sendable { let count = Mutex(0) }

    @Test func aPageIsReadOnceAndKeepsItsHeight() async throws {
        let pages = ReplyPages(), ref = "studio/s1/2#1"
        let reads = Reads()
        for _ in 0 ..< 2 {
            let html = try await pages.read(ref) { reads.count.withLock { $0 += 1 }; return "<h1>Latency</h1>" }
            #expect(html == "<h1>Latency</h1>")
        }
        #expect(reads.count.withLock { $0 } == 1 && pages.page(ref) == "<h1>Latency</h1>")
        #expect(pages.height(ref) == nil)
        pages.keep(220, for: ref)
        #expect(pages.height(ref) == 220)
        await #expect(throws: URLError.self) { _ = try await pages.read("studio/s1/3#1") { throw URLError(.timedOut) } }
        let again = try await pages.read("studio/s1/3#1") { "now" }
        #expect(again == "now", "a read that failed is tried again")
    }

    @Test func thePageComesFromItsItemsRoute() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions/studio/s1/items/2%231/visualization") { _ in Data("<h1>Latency</h1>".utf8) }
        let html = try await hub.client.replyPage(ref: "studio/s1/2#1")
        #expect(html == "<h1>Latency</h1>")
        await #expect(throws: APIError.self) { _ = try await hub.client.replyPage(ref: "studio") }
    }

    /// Its doctype comes first, or its body would be as tall as its window; the policy still comes before anything of the page.
    @Test func aPageIsLoadedAsADocumentOfItsOwn() {
        let page = sandboxDocument("<h1>Latency</h1>", standards: true), card = sandboxDocument("<h1>Latency</h1>", standards: false)
        #expect(page == "<!doctype html>\n" + card)
        #expect(card.hasPrefix(#"<meta http-equiv="Content-Security-Policy" content="default-src 'none';"#) && card.hasSuffix("<h1>Latency</h1>"))
    }

    @Test func theIPhoneAppSaysItDrawsThem() {
        #expect(LiveConnection.helloFeatures(RequestClientMetadata(platform: .iOS, surface: .app, version: "1")).contains("visualizations"))
        for other in [RequestClientMetadata(platform: .macOS, surface: .app, version: "1"), RequestClientMetadata(platform: .visionOS, surface: .app, version: "1"),
                      RequestClientMetadata(platform: .watchOS, surface: .app, version: "1"), RequestClientMetadata(platform: .iOS, surface: .systemExtension, version: "1")] {
            #expect(!LiveConnection.helloFeatures(other).contains("visualizations"), "\(other.value)")
        }
    }

    /// Every read of items says so too: one may reach the hub before the socket's hello, and what it brings is kept.
    @Test func everyReadOfItemsSaysIt() async throws {
        let hub = FakeHub(), key = SessionKey(machineID: "studio", sessionID: "s1")
        let items = "/api/v1/sessions/studio/s1/items", whole = items + "/2%231/full"
        hub.on("GET", items, json: #"{"items":[],"has_more":false}"#)
        hub.on("GET", whole, json: #"{"id":"2#1","seq":2,"role":"assistant","kind":"visualization","visualization":{"path":"chart.html"}}"#)
        _ = try await hub.client.items(key, beforeSeq: nil)
        _ = try await hub.client.items(key, afterSeq: 1)
        _ = try await hub.client.itemRange(key, from: 1, through: 2)
        let linked = try await hub.client.fullItem(key, id: "2#1")
        #expect(linked.kind == .visualization)
        let reads = hub.sent("GET", items) + hub.sent("GET", whole)
        #expect(reads.count == 4)
        for read in reads { #expect(read.headers["X-Persona-Features"] == "tool_views, visualizations", "\(read.path) \(read.query)") }
    }

    // MARK: Without a page

    @Test func theReaderIsToldOnlyWhatTheyCanActOn() {
        let away = "Orca isn’t running on that computer. Open Orca there to see this page."
        #expect(ReplyPageCard.remedy(APIError(status: 409, message: away, fields: ["code": "runtime_away", "reason": "orca_away_page"])) == away)
        #expect(ReplyPageCard.remedy(APIError(status: 502, message: "offline", fields: ["code": "node_unreachable", "user_message": "Studio is offline."])) == "Studio is offline.")
        #expect(ReplyPageCard.remedy(APIError(status: 404, message: "Not found", fields: ["code": "not_found"])) == nil)
        #expect(ReplyPageCard.remedy(URLError(.timedOut)) == nil)
    }

    @Test func theWatchNamesThePage() throws {
        let shown = WatchMessage.latest([asked, item(2, .text, text: "Europe is."), try page(2)])
        #expect(shown.map(\.text) == ["Which region is slow?", "Europe is.", "[页面：Latency by region]"])
    }

    // MARK: Shared answer model (#41874)

    @Test func sharedAnswerKindsCoverTextAndPages() throws {
        let viz = try page(4)
        let words = item(4, .text, text: "Europe is.")
        let blank = item(4, .text, text: "  \n ")
        let tool = item(2, .toolUse, tool: "Bash", id: "t2")

        #expect(ItemKind.answerKinds == [.text, .visualization])
        #expect(words.isAnswer && words.hasAnswerContent)
        #expect(viz.isAnswer && viz.hasAnswerContent)
        #expect(blank.isAnswer && !blank.hasAnswerContent)
        #expect(!asked.isAnswer && !asked.hasAnswerContent)
        #expect(!tool.isAnswer && !tool.hasAnswerContent)

        #expect(ChatRow.assistant(words).isAnswer && ChatRow.assistant(words).answerItem?.id == words.id)
        #expect(ChatRow.page(viz).isAnswer && ChatRow.page(viz).answerItem?.id == viz.id)
        #expect(!ChatRow.user(asked).isAnswer && ChatRow.user(asked).answerItem == nil)

        // Turn.answer prefers words when both exist, and uses the page when the reply is page-only.
        let pageOnlyBlocks = ChatStore.rebuild([asked, viz], settled: nil).blocks
        if case .turn(let turn)? = pageOnlyBlocks.first {
            #expect(turn.answer?.answerItem?.id == viz.id)
        } else {
            Issue.record("expected a turn for page-only reply")
        }
        let wordsAndPageBlocks = ChatStore.rebuild([asked, words, viz], settled: nil).blocks
        if case .turn(let turn)? = wordsAndPageBlocks.first {
            #expect(turn.answer?.answerItem?.id == words.id)
        } else {
            Issue.record("expected a turn for words+page reply")
        }

        // TurnUsage attaches answerID to a page-only answer, updates past narration, and stays on words for words+page.
        var pageWithUsage = try page(4)
        pageWithUsage.usage = [TokenUsage(model: "claude-opus-5-5", input: 10, output: 20, cacheRead: 0, cacheWrite: 0, cacheWrite1h: 0)]
        var laterPageWithUsage = try page(5)
        laterPageWithUsage.usage = pageWithUsage.usage
        #expect(chatUsage([asked, pageWithUsage]).first?.answerID == pageWithUsage.id)
        #expect(chatUsage([asked, item(2, .text, text: "Checking...")] + call(3) + [laterPageWithUsage]).first?.answerID == laterPageWithUsage.id)
        #expect(chatUsage([asked, words, pageWithUsage]).first?.answerID == words.id)

        // ReplyUsageText.timings recognizes page answer rows.
        let pageTimings = ReplyUsageText.timings(lines([asked, viz]))
        #expect(pageTimings.contains { $0.replyID == viz.id })

        // CardSource anchors a pending question to a preceding page when there are no words.
        var ix = Interaction(id: "ix-page", machineID: "m", sessionID: "s", kind: .question)
        ix.toolUseID = "ask-1"
        ix.questions = [Question(question: "Approve?", header: nil, multiSelect: false, options: [])]
        let askCall = item(5, .toolUse, tool: "AskUserQuestion", input: .object(["questions": .array([.object(["question": .string("Approve?")])])]), id: "ask-1")
        #expect(CardSource.item(for: ix, in: [asked, viz, askCall]) == viz.id)

        // AskPersonaText returns page placeholders for page-only and words+page replies.
        #expect(AskPersonaText.answer(in: [asked, viz]) == "[页面：Latency by region]")
        #expect(AskPersonaText.answer(in: [asked, words, viz]) == "Europe is.\n\n[页面：Latency by region]")
    }

    @Test func pageOnlyEditTurnEmitsTurnChangesAndMinimalWorkBelow() throws {
        let edit = [
            item(2, .toolUse, tool: "Edit",
                 input: .object(["file_path": .string("/home/example/app/main.swift"), "old_string": .string("a"), "new_string": .string("b")]),
                 id: "e1"),
            item(3, .toolResult, role: "user", text: "ok", id: "e1"),
        ]
        let pageOnlyEdit = [asked] + edit + [try page(4)]
        #expect(kinds(lines(pageOnlyEdit)) == ["user", "work 1", "page 4#1", "changes"])

        // Narration + tool + page-only final answer folds narration into work and puts work below the page in minimalReplies.
        let narrated = [asked, item(2, .text, text: "Inspecting data...")] + call(3) + [try page(5)]
        let blocks = ChatStore.rebuild(narrated, settled: nil).blocks
        let built = ChatLines(openWork: [], minimalReplies: true).build(blocks, live: nil)
        #expect(kinds(built) == ["user", "page 5#1", "work 2"])

        // Removing a closeout-only text line promotes its companion page to standalone and keeps its read mark.
        let closeout = item(4, .text, text: "<closeout status=\"done\">\ndid: Done\n</closeout>")
        let companion = try page(4)
        let rawLines = lines([asked, closeout, companion])
        let pageBefore = try #require(rawLines.first { $0.id == companion.id })
        #expect(pageBefore.pageOwnerID == closeout.id)
        let stripped = ChatLines.hidingCloseout(rawLines)
        let pageAfter = try #require(stripped.first { $0.id == companion.id })
        #expect(!stripped.contains { $0.id == closeout.id })
        #expect(pageAfter.pageOwnerID == nil)
        #expect(pageAfter.questionReadPart?.firstID == companion.id)
        #expect(pageAfter.questionReadPart?.lastID == companion.id)
    }

    // MARK: Copy, Share, Forward, Quote & Select (#41874)

    @Test func pageNamesAndWithPageNamesMatchAndroidWording() throws {
        let reply = item(2, .text, text: "Europe is slow.")
        let firstPage = try page(2, 1)
        let secondPage = try page(2, 2, #"{"path":"errors.html"}"#)
        let untitled = try page(2, 3, #"{"path":""}"#)
        let otherTurn = try page(9, 1, #"{"path":"other.html","title":"Other"}"#)

        #expect(ReplyPage.pageNames(for: reply, in: [reply, firstPage, secondPage, otherTurn]) == "[页面：Latency by region]\n[页面：errors.html]")
        #expect(ReplyPage.pageNames(for: reply, in: [otherTurn]) == "")
        #expect(ReplyPage.withPageNames("Europe is slow.", reply: reply, in: [reply, firstPage]) == "Europe is slow.\n\n[页面：Latency by region]")
        #expect(ReplyPage.withPageNames("**Slow.**\n", reply: reply, in: [reply, firstPage]) == "**Slow.**\n\n[页面：Latency by region]")
        // Leading indentation stays; only trailing whitespace is trimmed when appending pages.
        #expect(ReplyPage.withPageNames("    val x = 1\n", reply: reply, in: [reply, firstPage]) == "    val x = 1\n\n[页面：Latency by region]")
        #expect(ReplyPage.withPageNames("  - outer\n    - inner  \n", reply: reply, in: [reply, firstPage, secondPage])
            == "  - outer\n    - inner\n\n[页面：Latency by region]\n[页面：errors.html]")
        #expect(ReplyPage.withPageNames("", reply: reply, in: [reply, firstPage, secondPage]) == "[页面：Latency by region]\n[页面：errors.html]")
        #expect(ReplyPage.withPageNames("   \n  ", reply: reply, in: [reply, firstPage]) == "[页面：Latency by region]")
        // Page-only item never duplicates its own label and falls back to localized "Page" when untitled.
        #expect(ReplyPage.withPageNames(firstPage.pageLabel, reply: firstPage, in: [firstPage, secondPage]) == "[页面：Latency by region]")
        #expect(ReplyPage.withPageNames("", reply: firstPage, in: [firstPage]) == "[页面：Latency by region]")
        #expect(ReplyPage.withPageNames("", reply: untitled, in: [untitled]) == "[页面：页面]")
        // Replies without pages remain completely untouched, including trailing spaces.
        #expect(ReplyPage.withPageNames("  Plain. ", reply: reply, in: [reply]) == "  Plain. ")
        #expect(ReplyPage.withPageNames("", reply: reply, in: [reply]) == "")
    }

    @Test func messageActionsIncludeCompanionPagesAndWorkOnPageOnlyReplies() throws {
        let board = UIPasteboard.withUniqueName()
        defer { UIPasteboard.remove(withName: board.name) }

        let words = item(2, .text, text: "Europe is.")
        let firstPage = try page(2, 1)
        let secondPage = try page(2, 2, #"{"path":"errors.html"}"#)
        let plain = item(4, .text, text: "  Plain. ")
        let soloPage = try page(6, 1)
        let transcript = [asked, words, firstPage, secondPage, plain, soloPage]

        let menu = MessageMenu()
        defer { menu.clearCopyToast() }
        menu.items = { transcript }
        var quoted: [(text: String, id: String, isUser: Bool)] = []
        menu.quote = { text, id, isUser, _ in quoted.append((text, id, isUser)) }

        // Words + two companion pages: Copy, Quote, and Share Text append page names; Share card stays clean.
        let wordsBar = MessageBarInfo(id: words.id, text: words.text ?? "", isUser: false, date: words.ts, pending: false, starItem: words)
        let wordsActions = MessageActionBar.actions(for: wordsBar, menu: menu, placement: nil, pasteboard: board)
        wordsActions.first { $0.placement == .copy }?.perform()
        #expect(board.string == "Europe is.\n\n[页面：Latency by region]\n[页面：errors.html]")
        wordsActions.first { $0.placement == .quote }?.perform()
        #expect(quoted.last?.text == "Europe is.\n\n[页面：Latency by region]\n[页面：errors.html]")
        wordsActions.first { $0.placement == .shareImage }?.perform()
        #expect(menu.sharing?.text == "Europe is.")
        #expect(menu.sharing?.plainText == "Europe is.\n\n[页面：Latency by region]\n[页面：errors.html]")

        // Reply without pages: Copy, Quote, and Share leave text untouched.
        let plainBar = MessageBarInfo(id: plain.id, text: plain.text ?? "", isUser: false, date: plain.ts, pending: false, starItem: plain)
        let plainActions = MessageActionBar.actions(for: plainBar, menu: menu, placement: nil, pasteboard: board)
        plainActions.first { $0.placement == .copy }?.perform()
        #expect(board.string == "  Plain. ")
        plainActions.first { $0.placement == .shareImage }?.perform()
        #expect(menu.sharing?.text == "  Plain. ")
        #expect(menu.sharing?.sharedText == nil)

        // Page-only reply: Copy, Quote, Share, Forward, and Select Messages all work.
        let pageBar = MessageBarInfo(id: soloPage.id, text: soloPage.pageLabel, isUser: false, date: soloPage.ts, pending: false, starItem: soloPage)
        let soloLines = lines([asked, soloPage])
        menu.select = { _ in }
        menu.selectable = { id in ChatView.pickTargetID(for: id, in: soloLines) != nil }
        #expect(MessageActionBar.selects(id: soloPage.id, menu: menu, pending: false))

        let shareOnlyActions = MessageActionBar.actions(for: pageBar, menu: menu, placement: nil, pasteboard: board)
        shareOnlyActions.first { $0.placement == .copy }?.perform()
        #expect(board.string == "[页面：Latency by region]")
        shareOnlyActions.first { $0.placement == .quote }?.perform()
        #expect(quoted.last?.text == "[页面：Latency by region]" && quoted.last?.id == soloPage.id)
        shareOnlyActions.first { $0.placement == .shareImage }?.perform()
        #expect(menu.sharing?.text == "[页面：Latency by region]")
        #expect(menu.sharing?.plainText == "[页面：Latency by region]")

        var forwarded: [MessageBarInfo] = []
        menu.forward = { forwarded.append($0) }
        let forwardActions = MessageActionBar.actions(for: pageBar, menu: menu, placement: nil, pasteboard: board)
        forwardActions.first { $0.placement == .forward }?.perform()
        #expect(forwarded.map(\.id) == [soloPage.id])
    }

    @Test func forwardDraftIncludesCompanionPagesAndWorksForPageOnlyReplies() async throws {
        let folder = URL.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        let key = SessionKey(machineID: "studio", sessionID: "s1")
        let menu = MessageMenu()

        let words = item(2, .text, text: "Europe is.")
        let companion = try page(2, 1)
        let soloPage = try page(4, 1, #"{"path":"errors.html","title":"Error rate"}"#)
        let plain = item(6, .text, text: "Plain. ")
        let transcript = [asked, words, companion, soloPage, plain]
        _ = model.chat(key).apply(transcript, span: ItemSpan(history: "sample", from: 0, to: 6))

        // Words + companion page
        let wordsBar = try #require(ChatRow.assistant(words).pickBar)
        let wordsDraft = ChatView.forwardDraft(wordsBar, key: key, model: model, menu: menu)
        let expectedWords = "Europe is.\n\n[页面：Latency by region]"
        #expect(wordsDraft.previews.map(\.text) == [expectedWords])
        let wordsSent = try await wordsDraft.complete()
        #expect(wordsSent.refs.map(\.text) == [expectedWords])
        #expect(wordsDraft.share?.text == "Europe is.")
        #expect(wordsDraft.share?.plainText == expectedWords)

        // Page-only reply
        let pageBar = try #require(ChatRow.page(soloPage).pickBar)
        let pageDraft = ChatView.forwardDraft(pageBar, key: key, model: model, menu: menu)
        let expectedPage = "[页面：Error rate]"
        #expect(pageDraft.previews.map(\.text) == [expectedPage])
        let pageSent = try await pageDraft.complete()
        #expect(pageSent.refs.map(\.text) == [expectedPage])
        #expect(pageDraft.share?.text == expectedPage)
        #expect(pageDraft.share?.plainText == expectedPage)

        // Reply without pages stays untouched
        let plainBar = try #require(ChatRow.assistant(plain).pickBar)
        let plainDraft = ChatView.forwardDraft(plainBar, key: key, model: model, menu: menu)
        #expect(plainDraft.pieces.first?.raw == "Plain. ")
        #expect(plainDraft.share?.sharedText == nil)
    }

    @Test func selectMessagesAndPickQuestionsCoverPageOnlyAndCompanionPages() throws {
        // Page-only reply is pickable on its own and brings its turn's question.
        let soloPage = try page(2)
        let soloBlocks = ChatStore.rebuild([asked, soloPage], settled: nil).blocks
        let soloLines = ChatLines(openWork: []).build(soloBlocks, live: nil)
        let soloLine = try #require(soloLines.first { $0.id == soloPage.id })
        #expect(soloLine.pageOwnerID == nil)
        #expect(ChatView.pickBar(soloLine)?.id == soloPage.id)
        #expect(ChatView.pickBar(soloLine)?.text == "[页面：Latency by region]")
        #expect(ChatView.pickMark(soloLine))
        #expect(ChatView.pickTargetID(for: soloPage.id, in: soloLines) == soloPage.id)
        #expect(PickQuestions.map(soloBlocks)[soloPage.id] == [asked.id])

        // Words + companion page: companion shares owner pick id with no duplicate mark, and resolves back to owner.
        let words = item(5, .text, text: "Europe is.")
        let companion = try page(5, 1)
        let earlyPage = try page(2, 1, #"{"path":"early.html","title":"Draft chart"}"#)
        let mixedItems = [asked, earlyPage] + call(3) + [words, companion]
        let mixedBlocks = ChatStore.rebuild(mixedItems, settled: nil).blocks
        let mixedLines = ChatLines(openWork: []).build(mixedBlocks, live: nil)

        let wordsLine = try #require(mixedLines.first { $0.id == words.id })
        let companionLine = try #require(mixedLines.first { $0.id == companion.id })
        let earlyLine = try #require(mixedLines.first { $0.id == earlyPage.id })

        #expect(companionLine.pageOwnerID == words.id)
        #expect(ChatView.pickBar(companionLine)?.id == words.id)
        #expect(!ChatView.pickMark(companionLine))
        #expect(ChatView.pickMark(wordsLine))
        #expect(ChatView.pickTargetID(for: companion.id, in: mixedLines) == words.id)
        // A page shown on the way before tools stays standalone.
        #expect(earlyLine.pageOwnerID == nil)
        #expect(ChatView.pickBar(earlyLine)?.id == earlyPage.id)
        #expect(ChatView.pickMark(earlyLine))
        #expect(PickQuestions.map(mixedBlocks)[words.id] == [asked.id])
    }

    // MARK: Hoisted fullscreen presentation

    @Test func hoistedReplyPageFullscreenSurvivesRowRebuildAndReleasesInlineBudget() {
        let presenter = HTMLFullscreenPresenter()
        let pageID = ReplyPageCard.fullscreenID(itemID: "2#1", ref: "work|studio/s1/2#1")
        let otherID = ReplyPageCard.fullscreenID(itemID: "3#1", ref: "work|studio/s1/3#1")
        #expect(ReplyPageCard.fullscreenID(itemID: "4#1", ref: "") == "reply-page:4#1")
        #expect(presenter.shown == nil && presenter.activeID == nil && !presenter.isShowing(pageID))

        // Inline execution is allowed before opening fullscreen.
        #expect(ReplyPageCard.shouldRunInline(
            hasPage: true, hasFailure: false, near: true, gone: false,
            expanded: presenter.isShowing(pageID), tabActive: true, inBackground: false,
            executionVerified: true, exporting: false
        ))

        presenter.open(.replyPage(id: pageID, title: "Latency by region", html: "<h1>Latency</h1>"))
        #expect(presenter.activeID == pageID)
        #expect(presenter.isShowing(pageID))
        #expect(!presenter.isShowing(otherID))

        // A rebuilt row after `listBuild += 1` computes the same deterministic ID and yields its inline budget slot.
        let rebuiltID = ReplyPageCard.fullscreenID(itemID: "2#1", ref: "work|studio/s1/2#1")
        #expect(rebuiltID == pageID)
        #expect(!ReplyPageCard.shouldRunInline(
            hasPage: true, hasFailure: false, near: true, gone: false,
            expanded: presenter.isShowing(rebuiltID), tabActive: true, inBackground: false,
            executionVerified: true, exporting: false
        ))

        // Closing another card ID must not dismiss the active fullscreen page.
        presenter.close(id: otherID)
        #expect(presenter.isShowing(pageID))

        // SwiftUI interactive dismissal sets `shown = nil`, clearing `activeID` so inline execution can resume.
        presenter.shown = nil
        #expect(presenter.activeID == nil && !presenter.isShowing(pageID))
        #expect(ReplyPageCard.shouldRunInline(
            hasPage: true, hasFailure: false, near: true, gone: false,
            expanded: presenter.isShowing(rebuiltID), tabActive: true, inBackground: false,
            executionVerified: true, exporting: false
        ))
    }

    @Test func hoistedAssistantHTMLCardFullscreenTracksStableIDAndUpdatesInPlace() throws {
        let loc = ExtensionV14ItemLocation(page: "", sectionIndex: 0, itemIndex: 1)
        let keyedID = try #require(AssistantHTMLCard.fullscreenID(cardID: "card-1", componentKey: "chart", location: loc))
        let positionalID = try #require(AssistantHTMLCard.fullscreenID(cardID: "card-1", componentKey: nil, location: loc))
        #expect(keyedID == "html-card:card-1:chart")
        #expect(positionalID == "html-card:card-1::0:1")
        #expect(AssistantHTMLCard.fullscreenID(cardID: "", componentKey: "chart", location: loc) == nil)

        let presenter = HTMLFullscreenPresenter()
        let initial = HTMLFullscreenItem.assistantCard(
            id: keyedID,
            payload: .init(
                title: "Metrics", html: "<p>v1</p>", version: 1, answered: false,
                bridgeEnabled: true, isStreaming: true,
                onReply: { _ in false }, onOpen: { _ in }, onConfirmedRequest: nil
            )
        )
        presenter.open(initial)
        #expect(presenter.isShowing(keyedID))

        // Inline card must pause and release its HTMLExecutionBudget slot while fullscreen is open.
        #expect(!AssistantHTMLCard.isInlineEligible(
            density: .auto, compactExpanded: false, enabled: true, exporting: false,
            fullscreen: presenter.isShowing(keyedID), onScreen: true, tabActive: true,
            sceneActive: true, running: false, autoRun: true, stopped: false
        ))

        // Streaming HTML update keeps the same cover identity while updating the presented payload.
        let updated = HTMLFullscreenItem.assistantCard(
            id: keyedID,
            payload: .init(
                title: "Metrics", html: "<p>v2</p>", version: 2, answered: true,
                bridgeEnabled: true, isStreaming: false,
                onReply: { _ in false }, onOpen: { _ in }, onConfirmedRequest: nil
            )
        )
        presenter.updateIfShowing(updated)
        if case .assistantCard(let shownCard)? = presenter.shown?.kind {
            #expect(shownCard.html == "<p>v2</p>" && shownCard.version == 2 && shownCard.answered && !shownCard.isStreaming)
        } else {
            Issue.record("expected updated assistantCard fullscreen payload")
        }
        #expect(presenter.activeID == keyedID)

        // Updating a non-active card ID is ignored.
        presenter.updateIfShowing(.replyPage(id: positionalID, title: "Other", html: "<p>other</p>"))
        #expect(presenter.activeID == keyedID)

        // Closing restores inline eligibility.
        presenter.close(id: keyedID)
        #expect(presenter.shown == nil && presenter.activeID == nil)
        #expect(AssistantHTMLCard.isInlineEligible(
            density: .auto, compactExpanded: false, enabled: true, exporting: false,
            fullscreen: presenter.isShowing(keyedID), onScreen: true, tabActive: true,
            sceneActive: true, running: false, autoRun: true, stopped: false
        ))
    }

    @Test func fullscreenOnUnavailableRecoversInPlaceWithoutDismissing() {
        let presenter = HTMLFullscreenPresenter()
        let cardID = "html-card:c1:chart"
        presenter.open(.assistantCard(
            id: cardID,
            payload: .init(
                title: "Metrics", html: "<p>v1</p>", version: 1, answered: false,
                bridgeEnabled: true, isStreaming: false,
                onReply: { _ in true }, onOpen: { _ in }, onConfirmedRequest: nil
            )
        ))

        let reply = HTMLCardRequest.reply("Choose B")
        presenter.receiveRequest(reply)
        #expect(presenter.session.actions.pending == reply && presenter.session.pendingVersion == 1)

        // Production `handleUnavailable()` keeps the cover open, enters unavailable state,
        // clears pending confirmation, and blocks bridge requests until retry.
        presenter.handleUnavailable()
        #expect(presenter.isShowing(cardID))
        #expect(presenter.session.unavailable)
        #expect(presenter.session.actions.pending == nil && presenter.session.pendingVersion == nil)
        presenter.receiveRequest(reply)
        #expect(presenter.session.actions.pending == nil)

        // Production `retryUnavailable()` clears unavailable state, increments reloadAttempt,
        // keeps the cover open, and restores bridge handling.
        presenter.retryUnavailable()
        #expect(presenter.isShowing(cardID))
        #expect(!presenter.session.unavailable && presenter.session.reloadAttempt == 1)
        presenter.receiveRequest(reply)
        #expect(presenter.session.actions.pending == reply && presenter.session.pendingVersion == 1)

        // Repeated termination + retry increments reloadAttempt again without dismissing.
        presenter.handleUnavailable()
        presenter.retryUnavailable()
        #expect(presenter.isShowing(cardID) && !presenter.session.unavailable && presenter.session.reloadAttempt == 2)
    }

    @Test func fullscreenConfirmationExecutesAndPersistsConsumedAcrossCloseReopenAndInline() async throws {
        let presenter = HTMLFullscreenPresenter()
        let cardID = "html-card:c2:decision"
        var replied: [String] = []
        var opened: [URL] = []
        var confirmed: [(HTMLCardRequest, Int64)] = []
        var inlineActions = HTMLCardActions()

        func makeCard(version: Int64, answered: Bool, onConfirmed: ((HTMLCardRequest, Int64) async -> Bool)? = nil) -> HTMLFullscreenItem {
            .assistantCard(
                id: cardID,
                payload: .init(
                    title: "Decision", html: "<p>pick</p>", version: version, answered: answered,
                    bridgeEnabled: true, isStreaming: false,
                    onReply: { text in replied.append(text); return true },
                    onOpen: { url in opened.append(url) },
                    onConfirmedRequest: onConfirmed,
                    onCompleted: { req, ok in inlineActions.complete(req, success: ok) }
                )
            )
        }

        presenter.open(makeCard(version: 3, answered: false))
        let reply = HTMLCardRequest.reply("Choose B")
        presenter.receiveRequest(reply)
        #expect(presenter.session.actions.pending == reply && presenter.session.pendingVersion == 3)

        // Production `confirmPendingRequest` runs the callback, records consumed on presenter, and syncs inline actions.
        let replyOK = await presenter.confirmPendingRequest(reply)
        #expect(replyOK && replied == ["Choose B"])
        #expect(presenter.hasConsumedReply(cardID))
        #expect(inlineActions.consumed)
        #expect(presenter.session.actions.consumed && presenter.session.actions.pending == nil)

        // Returning to inline cannot accept a second reply even if `answered` prop is still false.
        inlineActions.receive(reply, answered: false)
        #expect(inlineActions.pending == nil)

        // Closing and reopening fullscreen on the same card ID (even with `answered: false`) still blocks repeat replies.
        presenter.close(id: cardID)
        #expect(!presenter.isShowing(cardID) && presenter.hasConsumedReply(cardID))
        presenter.open(makeCard(version: 3, answered: false))
        presenter.receiveRequest(reply)
        #expect(presenter.session.actions.pending == nil)

        // Open links still confirm and execute after a reply has been consumed.
        let targetURL = try #require(URL(string: "https://example.com/report"))
        let openReq = HTMLCardRequest.open(targetURL)
        presenter.receiveRequest(openReq)
        #expect(await presenter.confirmPendingRequest(openReq))
        #expect(opened == [targetURL])

        // Explicit cancel declines and mutes until retry; version bump revokes pending confirmation.
        presenter.receiveRequest(openReq)
        presenter.declinePendingRequest()
        #expect(presenter.session.actions.pending == nil && presenter.session.actions.muted)
        presenter.receiveRequest(openReq)
        #expect(presenter.session.actions.pending == nil)
        presenter.retryUnavailable()
        presenter.receiveRequest(openReq)
        #expect(presenter.session.actions.pending == openReq)
        presenter.updateIfShowing(makeCard(version: 5, answered: false) { req, ver in
            confirmed.append((req, ver))
            return true
        })
        #expect(presenter.session.actions.pending == nil)
        presenter.receiveRequest(openReq)
        #expect(await presenter.confirmPendingRequest(openReq))
        #expect(confirmed.count == 1 && confirmed[0].0 == openReq && confirmed[0].1 == 5)

        // Switching conversations clears consumed-reply tracking via `reset()`.
        presenter.reset()
        #expect(!presenter.hasConsumedReply(cardID) && presenter.shown == nil)
    }

    @Test func fullscreenDelayedFailureAllowsRetryWhileConfirmedReplyStaysConsumed() async throws {
        let store = AssistantViewsStore()
        let scope = AssistantViewScope(group: "g", conversation: "c")
        let view = ExtensionView(
            title: "Decision",
            sections: [ExtensionSection(items: [
                .html(ExtensionHtmlComponent(key: "decision", html: "<p>v1</p>", title: "Decision"))
            ])],
            fallback: "Pick"
        )

        var attempts = 0
        var firstSendEntered = false
        var waitForFirstSendStart: CheckedContinuation<Void, Never>?
        var releaseFirstSend: CheckedContinuation<Void, Never>?

        let model = AssistantViewModel(
            key: "card-retry",
            scope: scope,
            view: view,
            version: 1,
            complete: true,
            registered: true,
            store: store,
            deps: .init(send: { sub in
                attempts += 1
                if attempts == 1 {
                    firstSendEntered = true
                    waitForFirstSendStart?.resume()
                    waitForFirstSendStart = nil
                    await withCheckedContinuation { releaseFirstSend = $0 }
                    throw APIError(status: 400, message: "invalid reply")
                }
                return ExtensionViewAction(
                    key: sub.key, action: sub.action, clientMsgId: sub.clientMsgID,
                    status: "sent", kind: "html", version: sub.version, text: sub.htmlText
                )
            })
        )

        let presenter = HTMLFullscreenPresenter()
        let cardID = "html-card:card-retry:decision"
        var inlineActions = HTMLCardActions()

        func makeCard(answered: Bool, replyConsumed: Bool) -> HTMLFullscreenItem {
            .assistantCard(
                id: cardID,
                payload: .init(
                    title: "Decision", html: "<p>v1</p>", version: 1, answered: answered,
                    bridgeEnabled: true, isStreaming: false,
                    onReply: { _ in false }, onOpen: { _ in },
                    onConfirmedRequest: { req, ver in
                        _ = await model.html(req, component: "decision", expectedVersion: ver)
                        if case .reply = req { return model.record != nil }
                        return false
                    },
                    onCompleted: { req, ok in inlineActions.complete(req, success: ok) },
                    replyConsumed: replyConsumed,
                    liveState: {
                        InteractiveAssistantViewCard.liveFullscreenState(
                            model: model, bridgeFeatureEnabled: true, componentKey: "decision", location: nil
                        )
                    }
                )
            )
        }

        presenter.open(makeCard(answered: false, replyConsumed: false))
        let reply = HTMLCardRequest.reply("Choose B")
        presenter.receiveRequest(reply)
        #expect(presenter.session.actions.pending == reply && presenter.session.pendingVersion == 1)

        // Start first submission and suspend while in-flight (`attempt != nil`, `record == nil`).
        let confirmTask = Task { await presenter.confirmPendingRequest(reply) }
        if !firstSendEntered {
            await withCheckedContinuation { waitForFirstSendStart = $0 }
        }
        #expect(model.attempt != nil && model.record == nil)
        let inFlight = try #require(InteractiveAssistantViewCard.liveFullscreenState(
            model: model, bridgeFeatureEnabled: true, componentKey: "decision", location: nil
        ))
        #expect(inFlight.answered && !inFlight.replyConsumed)

        // Syncing transient in-flight `answered == true` must NOT permanently poison `consumedIDs`.
        presenter.updateIfShowing(makeCard(answered: true, replyConsumed: false))
        #expect(!presenter.hasConsumedReply(cardID))
        presenter.receiveRequest(.reply("Duplicate while in-flight"))
        #expect(presenter.session.actions.pending == nil)

        // Deterministic failure (HTTP 400) clears `attempt`, leaves `record == nil`, and restores retry.
        releaseFirstSend?.resume()
        releaseFirstSend = nil
        let firstOK = await confirmTask.value
        #expect(!firstOK && model.attempt == nil && model.record == nil)
        #expect(!presenter.hasConsumedReply(cardID) && !inlineActions.consumed)
        presenter.updateIfShowing(makeCard(answered: false, replyConsumed: false))

        // Retry succeeds and permanently locks out repeat replies across close/reopen.
        presenter.receiveRequest(reply)
        #expect(presenter.session.actions.pending == reply && presenter.session.pendingVersion == 1)
        let retryOK = await presenter.confirmPendingRequest(reply)
        #expect(retryOK && attempts == 2 && model.record != nil)
        #expect(presenter.hasConsumedReply(cardID) && inlineActions.consumed)

        presenter.close(id: cardID)
        presenter.open(makeCard(answered: false, replyConsumed: false))
        presenter.receiveRequest(reply)
        #expect(presenter.session.actions.pending == nil)

        // Control: a confirmed record (`replyConsumed == true`) synced externally stays permanently consumed.
        let externalID = "html-card:card-external:decision"
        func externalCard(answered: Bool, replyConsumed: Bool) -> HTMLFullscreenItem {
            .assistantCard(
                id: externalID,
                payload: .init(
                    title: "External", html: "<p>ext</p>", version: 1, answered: answered,
                    bridgeEnabled: true, isStreaming: false,
                    onReply: { _ in true }, onOpen: { _ in }, onConfirmedRequest: nil,
                    replyConsumed: replyConsumed
                )
            )
        }
        presenter.open(externalCard(answered: false, replyConsumed: false))
        presenter.updateIfShowing(externalCard(answered: true, replyConsumed: true))
        #expect(presenter.hasConsumedReply(externalID))
        presenter.close(id: externalID)
        presenter.open(externalCard(answered: false, replyConsumed: false))
        presenter.receiveRequest(reply)
        #expect(presenter.session.actions.pending == nil)
    }

    @MainActor @Observable final class FullscreenRebuildHarness {
        var listBuild = 0
        var html = "<p>v1</p>"
        var version: Int64 = 1
        var generation = "initial"
    }

    struct FullscreenRebuildHostView: View {
        let harness: FullscreenRebuildHarness
        let presenter: HTMLFullscreenPresenter
        let cardID: String
        var onConfirm: (String, HTMLCardRequest, Int64) -> Bool

        var body: some View {
            let generation = harness.generation
            AssistantHTMLCard(
                title: "Decision",
                html: harness.html,
                answered: false,
                enabled: true,
                autoRun: false,
                onReply: { _ in false },
                onOpen: { _ in },
                version: harness.version,
                bridgeEnabled: true,
                isStreaming: false,
                onConfirmedRequest: { req, ver in onConfirm(generation, req, ver) },
                presentationID: cardID
            )
            .id(harness.listBuild)
            .environment(\.htmlFullscreenPresenter, presenter)
        }
    }

    @Test func fullscreenResyncsLatestVersionAfterListBuildRebuildAndEvictedStreaming() async throws {
        // Part A: `listBuild` forced rebuild coinciding with `html`/`version` change resyncs on initial mount.
        let presenter = HTMLFullscreenPresenter()
        let cardID = "html-card:rebuild-1:decision"
        let harness = FullscreenRebuildHarness()
        var recorded: [(String, HTMLCardRequest, Int64)] = []

        presenter.open(.assistantCard(
            id: cardID,
            payload: .init(
                title: "Decision", html: "<p>v1</p>", version: 1, answered: false,
                bridgeEnabled: true, isStreaming: false,
                onReply: { _ in false }, onOpen: { _ in },
                onConfirmedRequest: { req, ver in recorded.append(("stale", req, ver)); return true }
            )
        ))
        let oldReply = HTMLCardRequest.reply("Old v1")
        presenter.receiveRequest(oldReply)
        #expect(presenter.session.actions.pending == oldReply && presenter.session.pendingVersion == 1)

        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow()
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 600)
        window.rootViewController = UIHostingController(rootView: FullscreenRebuildHostView(
            harness: harness, presenter: presenter, cardID: cardID
        ) { gen, req, ver in
            recorded.append((gen, req, ver))
            return true
        })
        window.isHidden = false
        defer { window.isHidden = true }
        window.layoutIfNeeded()
        try await Task.sleep(for: .milliseconds(50))
        window.layoutIfNeeded()
        // Same-content initial mount keeps the live pending confirmation intact.
        #expect(presenter.session.actions.pending == oldReply && presenter.session.pendingVersion == 1)

        // Same-turn `.id(listBuild)` rebuild + version/html advance: new row has no prior state for `.onChange`.
        harness.listBuild += 1
        harness.html = "<p>v2</p>"
        harness.version = 2
        harness.generation = "rebuilt"

        for _ in 0..<40 {
            window.layoutIfNeeded()
            if case .assistantCard(let shownCard)? = presenter.shown?.kind, shownCard.version == 2 { break }
            try await Task.sleep(for: .milliseconds(25))
        }

        if case .assistantCard(let shownCard)? = presenter.shown?.kind {
            #expect(shownCard.html == "<p>v2</p>" && shownCard.version == 2)
        } else {
            Issue.record("expected rebuilt assistantCard payload in fullscreen presenter")
        }
        #expect(presenter.session.actions.pending == nil)

        let rebuiltReply = HTMLCardRequest.reply("Confirm v2")
        presenter.receiveRequest(rebuiltReply)
        #expect(presenter.session.actions.pending == rebuiltReply && presenter.session.pendingVersion == 2)
        #expect(await presenter.confirmPendingRequest(rebuiltReply))
        #expect(recorded.count == 1 && recorded[0].0 == "rebuilt" && recorded[0].1 == rebuiltReply && recorded[0].2 == 2)

        // Part B: Evicted lazy row + continued streaming in `AssistantViewModel` still syncs latest version.
        let store = AssistantViewsStore()
        let scope = AssistantViewScope(group: "g", conversation: "c-stream")
        let v1 = ExtensionView(
            title: "Live Chart",
            sections: [ExtensionSection(items: [
                .html(ExtensionHtmlComponent(key: "chart", html: "<p>stream-v1</p>", title: "Live Chart"))
            ])],
            fallback: "Chart"
        )
        let v2 = ExtensionView(
            title: "Live Chart",
            sections: [ExtensionSection(items: [
                .html(ExtensionHtmlComponent(key: "chart", html: "<p>stream-v2</p>", title: "Live Chart"))
            ])],
            fallback: "Chart"
        )
        var submitted: [AssistantViewSubmission] = []
        let model = AssistantViewModel(
            key: "card-stream",
            scope: scope,
            view: v1,
            version: 1,
            complete: true,
            registered: true,
            store: store,
            deps: .init(send: { sub in
                submitted.append(sub)
                return ExtensionViewAction(
                    key: sub.key, action: sub.action, clientMsgId: sub.clientMsgID,
                    status: "sent", kind: "html", version: sub.version, text: sub.htmlText
                )
            })
        )

        let streamPresenter = HTMLFullscreenPresenter()
        let streamCardID = "html-card:card-stream:chart"
        streamPresenter.open(.assistantCard(
            id: streamCardID,
            payload: .init(
                title: "Live Chart", html: "<p>stream-v1</p>", version: 1, answered: false,
                bridgeEnabled: true, isStreaming: false,
                onReply: { _ in false }, onOpen: { _ in },
                onConfirmedRequest: { req, ver in
                    _ = await model.html(req, component: "chart", expectedVersion: ver)
                    if case .reply = req { return model.record != nil }
                    return false
                },
                liveState: {
                    InteractiveAssistantViewCard.liveFullscreenState(
                        model: model, bridgeFeatureEnabled: true, componentKey: "chart", location: nil
                    )
                }
            )
        ))

        let staleReq = HTMLCardRequest.reply("Stale v1")
        streamPresenter.receiveRequest(staleReq)
        #expect(streamPresenter.session.pendingVersion == 1)

        // Stream advances `model` to v2 while the inline row is evicted (no `updateIfShowing` from inline view).
        model.update(v2, version: 2, complete: true)
        model.registered = true

        #expect(!(await streamPresenter.confirmPendingRequest(staleReq)))
        #expect(submitted.isEmpty)
        if case .assistantCard(let shownStream)? = streamPresenter.shown?.kind {
            #expect(shownStream.html == "<p>stream-v2</p>" && shownStream.version == 2)
        } else {
            Issue.record("expected live-synced stream v2 payload")
        }

        let freshReq = HTMLCardRequest.reply("Confirm stream v2")
        streamPresenter.receiveRequest(freshReq)
        #expect(streamPresenter.session.pendingVersion == 2)
        #expect(await streamPresenter.confirmPendingRequest(freshReq))
        #expect(submitted.count == 1 && submitted[0].version == 2)
        #expect(model.record != nil && streamPresenter.hasConsumedReply(streamCardID))
    }

    @Test func resetFencesInFlightFullscreenAndInlineRepliesAcrossSessionSwitch() async {
        let presenter = HTMLFullscreenPresenter()
        let sharedCardID = "html-card:msg-1/0:decision"
        let oldGeneration = presenter.resetGeneration

        var oldSendEntered = false
        var waitForOldSendStart: CheckedContinuation<Void, Never>?
        var releaseOldSend: CheckedContinuation<Void, Never>?
        var oldCompletedCount = 0
        var newCompleted: [(HTMLCardRequest, Bool)] = []
        var newReplies: [String] = []

        // Session A opens fullscreen and confirms a reply that stays suspended in flight.
        presenter.open(.assistantCard(
            id: sharedCardID,
            payload: .init(
                title: "Session A", html: "<p>session-a</p>", version: 1, answered: false,
                bridgeEnabled: true, isStreaming: false,
                onReply: { _ in
                    oldSendEntered = true
                    waitForOldSendStart?.resume()
                    waitForOldSendStart = nil
                    await withCheckedContinuation { releaseOldSend = $0 }
                    return true
                },
                onOpen: { _ in },
                onConfirmedRequest: nil,
                onCompleted: { _, _ in oldCompletedCount += 1 }
            )
        ))
        let oldReply = HTMLCardRequest.reply("Reply from Session A")
        presenter.receiveRequest(oldReply)
        #expect(presenter.session.actions.pending == oldReply)

        let oldConfirmTask = Task { await presenter.confirmPendingRequest(oldReply) }
        if !oldSendEntered {
            await withCheckedContinuation { waitForOldSendStart = $0 }
        }

        // Switch to Session B: `reset()` bumps generation and clears active state.
        presenter.reset()
        #expect(presenter.resetGeneration == oldGeneration &+ 1)
        #expect(presenter.shown == nil && !presenter.hasConsumedReply(sharedCardID))

        // Session B opens a card reusing the same stable block ID and stages its own pending reply.
        presenter.open(.assistantCard(
            id: sharedCardID,
            payload: .init(
                title: "Session B", html: "<p>session-b</p>", version: 1, answered: false,
                bridgeEnabled: true, isStreaming: false,
                onReply: { text in newReplies.append(text); return true },
                onOpen: { _ in },
                onConfirmedRequest: nil,
                onCompleted: { req, ok in newCompleted.append((req, ok)) }
            )
        ))
        let newReply = HTMLCardRequest.reply("Reply from Session B")
        presenter.receiveRequest(newReply)
        #expect(presenter.isShowing(sharedCardID) && presenter.session.actions.pending == newReply)

        // Release Session A's in-flight reply as succeeded: must not poison or disturb Session B.
        releaseOldSend?.resume()
        releaseOldSend = nil
        let oldOK = await oldConfirmTask.value
        #expect(oldOK)
        #expect(!presenter.hasConsumedReply(sharedCardID))
        #expect(presenter.isShowing(sharedCardID))
        if case .assistantCard(let activeCard)? = presenter.shown?.kind {
            #expect(activeCard.title == "Session B")
        } else {
            Issue.record("expected Session B fullscreen card to remain shown")
        }
        #expect(presenter.session.actions.pending == newReply && !presenter.session.actions.consumed)
        #expect(oldCompletedCount == 0 && newCompleted.isEmpty)

        // Stale-generation inline `markReplyConsumed` is rejected; current generation and default signature still apply.
        let inlineID = "html-card:msg-2/0:decision"
        presenter.markReplyConsumed(sharedCardID, generation: oldGeneration)
        presenter.markReplyConsumed(inlineID, generation: oldGeneration)
        #expect(!presenter.hasConsumedReply(sharedCardID) && !presenter.hasConsumedReply(inlineID))

        presenter.markReplyConsumed(inlineID, generation: presenter.resetGeneration)
        #expect(presenter.hasConsumedReply(inlineID))

        let legacyID = "html-card:msg-3/0:decision"
        presenter.markReplyConsumed(legacyID)
        #expect(presenter.hasConsumedReply(legacyID))

        // Session B can still submit its own reply normally.
        let newOK = await presenter.confirmPendingRequest(newReply)
        #expect(newOK && newReplies == ["Reply from Session B"])
        #expect(presenter.hasConsumedReply(sharedCardID))
        #expect(newCompleted.count == 1 && newCompleted[0].0 == newReply && newCompleted[0].1)
        #expect(presenter.session.actions.consumed && presenter.session.actions.pending == nil)
    }

    @Test func fullscreenHostAndAlertBindingContractsStayIntact() throws {
        let apple = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let chat = try String(contentsOf: apple.appending(path: "Persona/Views/Chat/ChatView.swift"), encoding: .utf8)
        let replyPage = try String(contentsOf: apple.appending(path: "Persona/Views/Chat/ReplyPageCard.swift"), encoding: .utf8)
        let htmlCard = try String(contentsOf: apple.appending(path: "Persona/Views/Chat/AssistantHTMLCard.swift"), encoding: .utf8)
        let host = try String(contentsOf: apple.appending(path: "Persona/Views/Chat/HTMLFullscreenPresenter.swift"), encoding: .utf8)

        #expect(chat.contains(".htmlFullscreenHost(htmlFullscreen)"))
        #expect(chat.contains("if htmlFullscreen.shown != nil { htmlFullscreen.close() }"))
        #expect(chat.contains("htmlFullscreen.reset()"))
        #expect(replyPage.contains("activePresenter.open("))
        #expect(!replyPage.contains("expanded = false"))
        #expect(htmlCard.contains("activePresenter.open(fullscreenItem)"))
        #expect(host.contains("presenter.handleUnavailable()") && host.contains("presenter.retryUnavailable()"))
        #expect(host.contains("presenter.confirmPendingRequest(request)") && host.contains("presenter.declinePendingRequest()"))
        #expect(host.contains("set: { _ in }") && !host.contains("if !$0"))
        #expect(htmlCard.contains("set: { _ in }") && !htmlCard.contains("if !$0 { actions.decline() }"))
        #expect(host.contains("\"reply-page-close\"") && host.contains("\"reply-page-retry\""))
        #expect(host.contains("\"html-card-fullscreen\"") && host.contains("\"html-card-fullscreen-close\""))
    }
}
