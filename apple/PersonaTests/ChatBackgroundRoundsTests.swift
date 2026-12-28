import Foundation
import PersonaKit
import Testing
@testable import Persona
import PersonaWire

/// Background rounds in the main conversation (docs/apple/ios.md "Background rounds"): rounds another conversation, a
/// follow-up or a scheduled task started fold into one line, keep the supervision rule for what stays shown, never show
/// a scheduled prompt, and group Needs You by supervising conversation. Off, everything is as before.
@MainActor struct ChatBackgroundRoundsTests {
    private func item(_ seq: Int, role: String = "assistant", kind: ItemKind = .text, text: String = "Synthetic answer") -> Item {
        Item(id: "synthetic-\(seq)#0", seq: seq, role: role, kind: kind, text: text)
    }

    private func narration(_ seq: Int) -> Item {
        var value = item(seq, text: "Checking synthetic evidence")
        value.narration = true
        return value
    }

    /// A supervising conversation's message, marked with its source.
    private func relayed(_ seq: Int = 1) -> Item {
        var value = item(seq, role: "user", text: "Synthetic supervisor message")
        value.source = .object(["kind": .string("conversation"), "conversation_id": .string("leader-a"), "title": .string("Release review")])
        return value
    }

    /// A scheduled run (`daily`, so `patrol`) or a follow-up (`once`), marked by the hub.
    private func scheduled(_ seq: Int = 1, state: String) -> Item {
        var value = item(seq, role: "user", text: "Synthetic scheduled prompt for the model")
        value.injected = Injected(kind: "followup", state: state, title: "Morning brief", line: "Synthetic one-line notice",
                                  detail: "Synthetic prompt the user wrote")
        return value
    }

    private func build(_ items: [Item], background: Bool = true, main: Bool = true, relayPreference: Bool? = nil, latestNeedsAttention: Bool = false, open: Set<String> = [], active: Bool = false, pending: BackgroundFoldPending? = nil,
                       presentation: ChatLines.Presentation = .timeline) -> [ChatLine] {
        let blocks = ChatStore.rebuild(items, settled: nil).blocks
        let live = active ? blocks.last.flatMap { if case .turn(let t) = $0 { t.id } else { nil } } : nil
        return ChatLines(openWork: [], foldSupervision: true, foldBackground: background, main: main, foldRoutineRelayReplies: main && relayPreference == true, latestReplyNeedsAttention: latestNeedsAttention, openSupervision: open, active: active, activePending: pending)
            .build(blocks, live: live, presentation: presentation)
    }

    private func toolUse(_ seq: Int, _ name: String, id: String, input: JSONValue? = nil) -> Item {
        var value = item(seq, kind: .toolUse, text: "")
        value.toolName = name
        value.toolUseID = id
        value.toolInput = input
        return value
    }

    private func toolResult(_ seq: Int, of use: Item, text: String, error: Bool = false) -> Item {
        var value = item(seq, role: "user", kind: .toolResult, text: text)
        value.toolUseID = use.toolUseID
        value.isError = error
        return value
    }

    private func supervised(_ seq: Int, text: String = "Synthetic supervision round") -> Item {
        var value = item(seq, role: "user", text: text)
        value.source = .object(["kind": .string("supervision")])
        return value
    }

    private func folded(_ lines: [ChatLine]) -> (line: ChatLine, source: MessageSource?)? {
        for line in lines {
            switch line.content {
            case .supervision(_, _, _, let source):
                return (line, source)
            case .backgroundGroup(_, let members, _, _):
                for member in members {
                    if case .round(let round) = member, case .supervision(_, _, _, let source) = round.content {
                        return (line, source)
                    }
                }
            default:
                continue
            }
        }
        return nil
    }

    private func roundMember(_ line: ChatLine) -> ChatLine? {
        switch line.content {
        case .supervision:
            return line
        case .backgroundGroup(_, let members, _, _):
            for member in members {
                if case .round(let round) = member { return round }
            }
            return nil
        default:
            return nil
        }
    }

    private func askUser(_ seq: Int) -> [Item] {
        var call = item(seq, kind: .toolUse)
        call.toolName = "mcp__persona__ask_user"
        call.toolUseID = "synthetic-ask"
        var result = item(seq + 1, role: "user", kind: .toolResult, text: "Synthetic choice")
        result.toolUseID = call.toolUseID
        return [call, result]
    }

    // MARK: Folding

    @Test func supervisorRoundFoldsAndOpensToItsMessage() throws {
        let items = [relayed(), narration(2)]
        let lines = build(items)
        #expect(lines.count == 1)
        let fold = try #require(folded(lines))
        #expect(fold.source?.kind == "conversation")
        #expect(fold.source?.displayLabel == "Release review")
        let opened = build(items, open: [fold.line.id])
        // The message shows as its source block with its text, not as raw supervision input.
        #expect(!opened.contains { if case .supervisionInput = $0.content { true } else { false } })
        let input = try #require(opened.first { if case .row(.user(let i)) = $0.content { i.id == items[0].id } else { false } })
        #expect(!input.hidesPrompt)
        #expect(opened.contains { if case .row(.assistant(let i)) = $0.content { i.id == items[1].id } else { false } })
    }

    @Test func ownerMarkedInputsStayOpenEvenWithSilentReceipts() {
        var finish = item(2, kind: .toolUse)
        finish.toolName = "mcp__persona__supervision_finish"
        finish.toolUseID = "finish"
        var receipt = item(3, role: "user", kind: .toolResult, text: #"{"visibility":"silent"}"#)
        receipt.toolUseID = "finish"
        for flag in ["owner_subscribed", "owner_quoted"] {
            for kind in ["notice", "conversation", "patrol", "supervision"] {
                var input = item(1, role: "user")
                input.source = .object(["kind": .string(kind), "title": .string("Persona"), flag: .bool(true)])
                let answer = item(4, text: "This answer stays in the main conversation.")
                #expect(MessageSource.of(input)?.ownerVisible == true)
                let lines = build([input, finish, receipt, answer], relayPreference: true)
                #expect(folded(lines) == nil)
                #expect(lines.contains { $0.id == answer.id })
            }
        }
    }

    @Test func collapsedSummaryReadsStructuredOutcomeBeforeReplyAndDropsContext() {
        var finish = item(2, kind: .toolUse)
        finish.toolName = "supervision_finish"
        finish.toolUseID = "finish"
        finish.toolInput = .object(["summary": .string("Previous summary")])
        var result = item(3, role: "user", kind: .toolResult, text: #"{"summary":"**Merged** [review](https://example.com)."}"#)
        result.toolUseID = "finish"
        let answer = item(4, text: "<persona-context kind=\"context\">Private notes</persona-context> **Merged** [review](https://example.com).")
        #expect(ChatLines.backgroundSummary([relayed(), finish, result, answer], results: ["finish": result], source: nil) == "Merged review.")
        #expect(ChatLines.backgroundSummary([relayed(), answer], results: [:], source: nil) == "Merged review.")
    }

    @Test func collapsedSummaryUsesFoldedFinishArguments() {
        var finish = item(2, kind: .toolUse)
        finish.toolName = "persona_call"
        finish.toolUseID = "finish"
        finish.toolInput = .object([
            "name": .string("supervision_finish"),
            "arguments": .object(["summary": .string("The checks passed.")]),
        ])
        #expect(ChatLines.backgroundSummary([relayed(), finish], results: [:], source: nil) == "The checks passed.")
    }

    @Test func inboxFallbackKeepsItsSourceAndCoalescesOnlyTheMatchingReceipt() {
        var notice = item(1, role: "user", text: """
            Inbox auto-forward fallback for task "Release review" (release-task)
            Canonical URL: https://example.com/review/1
            Fallback reason: Agent unavailable

            <persona-untrusted-inbox-event>
            source: example
            inbox_item_id: release-event
            ---
            The release checks have finished.
            </persona-untrusted-inbox-event>
            """)
        notice.source = .object(["kind": .string("notice"), "title": .string("Task Release review")])
        func receipt(_ id: String, task: String, event: String) -> FeedItem {
            FeedItem(id: id, conversation: "main", at: Date(timeIntervalSince1970: 1), kind: .routed, ref: task, body: .object([
                "from": .string("assistant"), "todo_forward_status": .string("fallback"), "inbox_item": .string(event),
                "canonical_url": .string("https://example.com/review/1"),
            ]))
        }
        let matching = receipt("matching", task: "release-task", event: "release-event")
        let otherTask = receipt("other-task", task: "another-task", event: "release-event")
        let otherEvent = receipt("other-event", task: "release-task", event: "another-event")
        let feed = [matching, otherTask, otherEvent]
        let chat = build([notice])
        let lines = ChatLines.mergeFeed(chat, feed, compactBackgroundSources: true)

        #expect(lines.contains { $0.holds(notice.id) })
        #expect(!lines.contains { $0.id == "feed-matching" })
        #expect(lines.contains { $0.id == "feed-other-task" })
        #expect(lines.contains { $0.id == "feed-other-event" })
        #expect(ChatLines.mergeFeed([], [matching], compactBackgroundSources: true).map(\.id) == ["feed-matching"])
        #expect(ChatLines.mergeFeed(chat, feed).contains { $0.id == "feed-matching" })

        var compacted = notice
        compacted.text = compacted.text?.replacingOccurrences(of: "inbox_item_id: release-event\n", with: "")
        #expect(ChatLines.mergeFeed(build([compacted]), [matching], compactBackgroundSources: true)
            .contains { $0.id == "feed-matching" })

        notice.source = nil
        let ownerLines = ChatLines.mergeFeed(build([notice]), feed, compactBackgroundSources: true)
        #expect(ownerLines.contains { $0.id == "feed-matching" })
    }

    @Test(arguments: [nil, false, true] as [Bool?])
    func routineRelayRepliesFoldWithUnifiedBackgroundBoundary(relayPreference: Bool?) throws {
        let answer = item(2, text: "The delegated check finished"), items = [relayed(), narration(2)]
        // The formal reply stays on the timeline whatever the preference; only the unfinished round folds (#38608).
        #expect(folded(build([relayed(), answer], relayPreference: relayPreference)) == nil)
        let lines = build(items, relayPreference: relayPreference)
        let fold = try #require(folded(lines))
        #expect(roundMember(fold.line)?.holds(answer.id) == true)
        #expect(folded(build(items, background: false, relayPreference: relayPreference)) == nil)
        #expect(folded(build(items, main: false, relayPreference: relayPreference)) != nil)
        var direct = item(3, role: "user", text: "What was the result?")
        direct.clientMsgID = "synthetic-user-result"
        let directAnswer = item(4, text: "Here is your requested result.")
        let pending = build(items + [direct, directAnswer, relayed(5)], relayPreference: relayPreference)
        #expect(pending.contains { if case .row(.assistant(let shown)) = $0.content { shown.id == directAnswer.id } else { false } })
    }

    @Test(arguments: [
        #"{"status":"done","awaits_reply":true}"#,
        #"{"status":"done","turn_error_kind":"model_refusal"}"#,
        #"{"status":"blocked"}"#,
        #"{"status":"interrupted"}"#
    ])
    func ownerQuestionsAndAbnormalSessionMarkersStayVisible(_ fields: String) throws {
        let wire = #"{"machine_id":"fixture","session_id":"main","state":"idle","# + fields.dropFirst()
        let session = try JSON.decoder.decode(Session.self, from: Data(wire.utf8))
        let lines = build([relayed(), item(2, text: "Please choose the next step.")],
                          relayPreference: true, latestNeedsAttention: ChatLines.needsReplyAttention(session))
        #expect(folded(lines) == nil)
    }

    @Test func hostFailureCanOverrideASilentRelayReceipt() {
        var finish = item(2, kind: .toolUse)
        finish.toolName = "mcp__persona__supervision_finish"
        finish.toolUseID = "synthetic-silent-finish"
        var receipt = item(3, role: "user", kind: .toolResult, text: #"{"visibility":"silent"}"#)
        receipt.toolUseID = finish.toolUseID
        let reply = item(4, text: "The host reported a failure after this reply.")
        let blocks = ChatStore.rebuild([relayed(), finish, receipt, reply], settled: nil).blocks
        func projection(attention: Bool) -> ChatLines.Projection {
            ChatLines(openWork: [], foldSupervision: true, foldBackground: true, main: true,
                      foldRoutineRelayReplies: true, latestReplyNeedsAttention: attention)
                .projection(blocks, live: nil)
        }
        let failed = projection(attention: true)
        #expect(failed.activity.isEmpty)
        #expect(failed.timeline.contains { $0.holds(reply.id) })

        // Without an attention signal, the same canonical silent round still belongs in Background activity.
        let ordinary = projection(attention: false)
        #expect(ordinary.timeline.isEmpty)
        #expect(ordinary.activity.count == 1)
    }

    @Test func mainRelayReplyStaysFoldedAndInspectable() throws {
        let items = [relayed(), narration(2)]
        let lines = build(items, relayPreference: true)
        let fold = try #require(folded(lines))
        let round = try #require(roundMember(fold.line))
        guard case .supervision(_, let trace, _, _) = round.content else { return }
        #expect(trace.contains { $0.holds(items[1].id) })
        // Plan A: a leader conversation folds the same routine relay reply.
        #expect(folded(build(items, main: false, relayPreference: true)) != nil)
    }

    @Test(arguments: ["daily", "once"])
    func scheduledAndFollowUpRoundsFoldAndHideTheirPrompt(state: String) throws {
        let items = [scheduled(state: state), narration(2)]
        #expect(MessageSource.of(items[0])?.kind == (state == "daily" ? "patrol" : "followup"))
        let lines = build(items)
        let fold = try #require(folded(lines))
        #expect(lines.count == 1)
        let opened = build(items, open: [fold.line.id])
        #expect(!opened.contains { if case .supervisionInput = $0.content { true } else { false } })
        let input = try #require(opened.first { if case .row(.user) = $0.content { true } else { false } })
        #expect(input.hidesPrompt)
        // The final result stays on the timeline (#38608) and the scheduled prompt stays hidden beside it.
        let reply = item(2, text: "The examples are ready.")
        let completed = build([scheduled(state: state), reply])
        #expect(folded(completed) == nil)
        #expect(completed.contains { $0.holds(reply.id) })
        #expect(completed.first { if case .row(.user) = $0.content { true } else { false } }?.hidesPrompt == true)
        // Explicit notification keeps the prompt hidden too.
        var notify = item(3, kind: .toolUse)
        notify.toolName = "mcp__persona__notify_user"
        notify.toolUseID = "synthetic-notify"
        var sent = item(4, role: "user", kind: .toolResult, text: "sent")
        sent.toolUseID = notify.toolUseID
        let shown = build([scheduled(state: state), notify, sent, item(5)])
        #expect(folded(shown) == nil)
        #expect(shown.first { if case .row(.user) = $0.content { true } else { false } }?.hidesPrompt == true)
    }

    @Test func runningLiveTailRoundStaysExpanded() throws {
        let lines = build([relayed(), item(2)], active: true)
        #expect(folded(lines) == nil)
        #expect(lines.contains { if case .row(.assistant(let shown)) = $0.content { shown.id == "synthetic-2#0" } else { false } })
        #expect(!ChatLines.hidesLiveSupervision(lines, open: []))
    }

    @Test func settledAskUserRoundAutoCollapsesWhileActiveCardStaysShown() throws {
        let items = [relayed()] + askUser(2)
        // A settled card (receipt present, no longer pending) collapses into the unified background summary.
        let settled = build(items)
        let fold = try #require(folded(settled))
        let round = try #require(roundMember(fold.line))
        #expect(round.backgroundCategory == .settledApproval)
        #expect(!settled.contains { if case .row(.user) = $0.content { true } else { false } })
        // An active pending interaction or tool call keeps the card fail-visible and expanded.
        let root = ChatStore.rebuild(items, settled: nil).blocks
        for pending in [BackgroundFoldPending(interactionIDs: ["ix-active"]), BackgroundFoldPending(toolUseIDs: ["synthetic-ask"])] {
            var cards = askUser(2)
            cards[1].text = #"{"interaction_id":"ix-active"}"#
            let activeItems = [relayed()] + cards
            let active = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, main: true,
                                   activePending: pending).build(ChatStore.rebuild(activeItems, settled: nil).blocks, live: nil)
            #expect(folded(active) == nil)
            #expect(active.contains { if case .row(.user) = $0.content { true } else { false } })
        }
        _ = root
        // Only a successful call counts: a failed one leaves the round folded without a settled approval.
        var failed = askUser(2)
        failed[1].isError = true
        let failedFold = try #require(folded(build([relayed()] + failed)))
        #expect(try #require(roundMember(failedFold.line)).backgroundCategory == .conversation)
    }

    /// Persona continuing the user's own work keeps the answer shown: a usage-limit continuation, a wake-up, an
    /// untitled follow-up.
    @Test(arguments: ["limit_continue", "wake", "untitled"])
    func continuationOfTheUsersWorkStaysShown(state: String) {
        var question = item(1, role: "user", text: "Synthetic question")
        question.clientMsgID = "synthetic-client"
        var continued = item(3, role: "user", text: "Synthetic continuation")
        if state == "untitled" {
            continued.source = .object(["kind": .string("followup")])
        } else {
            continued.injected = Injected(kind: "followup", state: state, title: state == "wake" ? "Synthetic build" : nil,
                                          line: "Synthetic one-line notice")
        }
        #expect(folded(build([question, item(2), continued, item(4, text: "Synthetic final answer")])) == nil)
    }

    @Test func queuedUserMessageNeverJoinsTheRound() throws {
        var next = item(3, role: "user", text: "A genuine queued message")
        next.queued = true
        next.clientMsgID = "synthetic-sent-by-app"
        let items = [relayed(), narration(2), next, item(4)]
        // The store keeps the queued message in the same turn; the lines cut it out of the round.
        #expect(ChatStore.rebuild(items, settled: nil).blocks.count == 1)
        let lines = build(items)
        #expect(lines.count == 3)
        let fold = try #require(folded(lines))
        #expect(fold.line.id == lines[0].id)
        #expect(lines[1].holds(next.id))
        #expect(lines[2].holds("synthetic-4#0"))
    }

    @Test func recapsInsideStayInside() throws {
        let lines = build([scheduled(state: "daily"), narration(2), item(3, kind: .recap), narration(4)])
        #expect(lines.count == 1)
        let fold = try #require(folded(lines))
        let round = try #require(fold.line.backgroundMemberRound)
        guard case .supervision(_, let trace, _, _) = round.content else { return }
        #expect(trace.contains { if case .row(.recap) = $0.content { true } else { false } })
        #expect(trace.last?.holds("synthetic-4#0") == true)
    }

    // MARK: The switch and other conversations

    @Test func switchOffLooksExactlyAsBefore() {
        for items in [[relayed(), item(2)], [scheduled(state: "daily"), item(2)], [scheduled(state: "once"), item(2)]] {
            let off = build(items, background: false)
            let before = ChatLines(openWork: []).build(ChatStore.rebuild(items, settled: nil).blocks, live: nil)
            #expect(folded(off) == nil)
            #expect(off.map(\.id) == before.map(\.id))
            let hides = off.contains(where: \.hidesPrompt)
            #expect(!hides)
        }
    }

    @Test func onlyTheMainAndLeaderAssistantConversationsFold() {
        #expect(ChatLines.foldsBackground(assistant: true, conversation: "main", main: "main", on: true))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "side", main: "main", on: true))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "main", main: "main", on: false))
        #expect(!ChatLines.foldsBackground(assistant: false, conversation: "main", main: "main", on: true))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "", main: nil, on: true))
        // A leader conversation folds exactly like the main one; another side conversation never does (#6595).
        #expect(ChatLines.foldsBackground(assistant: true, conversation: "lead-1", main: "main", on: true, leaders: ["lead-1", "lead-2"]))
        #expect(ChatLines.foldsBackground(assistant: true, conversation: "lead-2", main: "main", on: true, leaders: ["lead-1", "lead-2"]))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "side", main: "main", on: true, leaders: ["lead-1"]))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "lead-1", main: "main", on: false, leaders: ["lead-1"]))
        // A missing main still lets a leader fold, and an empty conversation id never does.
        #expect(ChatLines.foldsBackground(assistant: true, conversation: "lead-1", main: nil, on: true, leaders: ["lead-1"]))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "", main: nil, on: true, leaders: [""]))
    }

    @Test func aLeaderConversationFoldsTheSameRoundsTheMainChatDoes() throws {
        // The gate on for a leader id drives the same builder option; a relayed round and a patrol round fold while the
        // owner's own exchange stays a normal line.
        var owner = item(5, role: "user", text: "A real request"); owner.clientMsgID = "owner-1"
        let items = [relayed(1), narration(2), scheduled(3, state: "daily"), narration(4), owner, item(6)]
        let lines = build(items, background: true, main: false)
        let sources = lines.flatMap { line -> [MessageSource?] in
            if case .backgroundGroup(_, let members, _, _) = line.content {
                return members.compactMap { member in
                    if case .round(let round) = member, case .supervision(_, _, _, let source) = round.content { return source }
                    return nil
                }
            }
            if case .supervision(_, _, _, let source) = line.content { return [source] }
            return []
        }
        #expect(sources.map { $0?.kind } == ["conversation", "patrol"])
        // the owner's exchange stays outside the folded rounds
        #expect(lines.contains { line in if case .row = line.content { true } else { false } })
        // The same transcript with folding off keeps every exchange open.
        let open = build(items, background: false)
        #expect(open.allSatisfy { line in if case .supervision = line.content { false } else { true } })
    }

    @Test func quietSupervisionRoundsStillOpenToTheirInput() throws {
        var input = item(1, role: "user", text: "Synthetic supervision input")
        input.injected = Injected(kind: "system", state: "supervise", line: "Synthetic supervision", level: "triage")
        let lines = build([input, narration(2)])
        let fold = try #require(folded(lines))
        #expect(fold.source == nil)
        #expect(build([input, narration(2)], open: [fold.line.id]).contains { if case .supervisionInput = $0.content { true } else { false } })
    }

    // MARK: A finished reply (#10440) and the main conversation's supervision (#22931, #24154)

    private func supervisionDigest(_ seq: Int = 1) -> Item {
        var input = item(seq, role: "user", text: "Synthetic supervision digest")
        input.injected = Injected(kind: "system", state: "supervise", line: "Synthetic supervision", level: "triage")
        return input
    }

    /// A supervision round that ends with a formal reply stays shown without a finish receipt, in the main and in a
    /// leader conversation alike, matching the hub and the web (#38608); progress text alone stays folded.
    @Test(arguments: [true, false])
    func aSupervisionRoundsFormalReplyStays(main: Bool) throws {
        let reply = build([supervisionDigest(), item(2)], main: main)
        #expect(folded(reply) == nil)
        #expect(reply.contains { $0.holds("synthetic-2#0") })
        let progress = build([supervisionDigest(), narration(2)], main: main)
        let fold = try #require(folded(progress))
        #expect(fold.source == nil)
        #expect(!progress.contains { if case .supervisionInput = $0.content { true } else { false } })
    }

    @Test func aSourcedBackgroundRoundsFormalReplyStays() {
        let lines = build([relayed(1), item(2)])
        #expect(folded(lines) == nil)
        #expect(lines.contains { $0.holds("synthetic-2#0") })
    }

    /// A folded round sits at its own time among the hub's cards: a card from before the round above it, one from after
    /// it below. Without the round's time the older cards went below the folded line, and the newest round showed above
    /// the cards before it (#24154).
    @Test func aFoldedRoundSitsAtItsTimeAmongFeedCards() throws {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        var first = item(1, role: "user", text: "Synthetic user message")
        first.ts = t0
        var answer = item(2)
        answer.ts = t0.addingTimeInterval(10)
        var digest = supervisionDigest(3)
        digest.ts = t0.addingTimeInterval(600)
        var reply = narration(4)
        reply.ts = t0.addingTimeInterval(610)
        let earlier = FeedItem(id: "earlier-task", conversation: "c1", at: t0.addingTimeInterval(300), kind: .task, ref: "t1", body: nil)
        let later = FeedItem(id: "later-task", conversation: "c1", at: t0.addingTimeInterval(900), kind: .task, ref: "t2", body: nil)
        let merged = ChatLines.mergeFeed(build([first, answer, digest, reply]), [earlier, later])
        let ids = merged.map(\.id)
        let fold = try #require(folded(merged)).line.id
        let card = try #require(ids.firstIndex(of: "feed-earlier-task"))
        let round = try #require(ids.firstIndex(of: fold))
        let next = try #require(ids.firstIndex(of: "feed-later-task"))
        #expect(card < round && round < next, "\(ids)")
    }

    // MARK: Needs You

    private func task(_ id: String) -> ActionTrayContent.Row { .entry(.task(id: id, status: .needsYou, agents: 1)) }

    @Test func needsYouGroupsBySupervisingConversation() {
        let rows: [ActionTrayContent.Row] = [.ask(.init(id: "own", title: "Synthetic ask")), task("t1"), task("t2"), .entry(.plan(id: "p1")),
                                             task("t3"), task("t4"), task("t5")]
        let origins = ["t1": "main", "t2": "leader-a", "t3": "leader-b", "t4": "leader-a"]
        let groups = ActionTrayContent.grouped(rows, conversation: "main", origin: { origins[$0] },
                                               title: { $0 == "leader-a" ? "Release review" : nil })
        #expect(groups.map(\.id) == ["", "leader-a", "leader-b"])
        #expect(groups.map(\.title) == [nil, "Release review", String(localized: "Another conversation")])
        #expect(groups[0].rows.map(\.id) == ["ask:own", "task:t1", "plan:p1", "task:t5"])
        #expect(groups[1].rows.map(\.id) == ["task:t2", "task:t4"])
        #expect(groups.flatMap(\.rows).count == rows.count)
    }

    @Test func needsYouStaysOneListWithOneSupervisorOrTheSwitchOff() {
        let rows = [task("t1"), task("t2")]
        // One other supervisor only, or only the conversation's own: one group, no headers.
        #expect(ActionTrayContent.grouped(rows, conversation: "main", origin: { _ in "leader-a" }, title: { _ in "A" }).isEmpty)
        #expect(ActionTrayContent.grouped(rows, conversation: "main", origin: { _ in "main" }, title: { _ in "A" }).isEmpty)
        var content = ActionTrayContent()
        content.needsYou = rows
        let origins = ["t1": "main", "t2": "leader-a"]
        content.groupNeedsYou(false, conversation: "main", origin: { origins[$0] }, title: { _ in nil })
        #expect(content.needsYouGroups.isEmpty)
        content.groupNeedsYou(true, conversation: "main", origin: { origins[$0] }, title: { _ in nil })
        #expect(content.needsYouGroups.count == 2)
        #expect(content.count(.needsYou) == 2)
    }

    @Test func aFailedOrBlockedReplyShowsOnlyTheAffectedExchange() {
        func silentRound(_ seq: Int) -> [Item] {
            let finish = toolUse(seq + 2, "mcp__persona__supervision_finish", id: "finish-\(seq)")
            return [relayed(seq), item(seq + 1, text: "Synthetic result"), finish,
                    toolResult(seq + 3, of: finish, text: #"{"visibility":"silent"}"#)]
        }
        let items = silentRound(1) + silentRound(5) + [relayed(9)]
        let lines = build(items, relayPreference: true, latestNeedsAttention: true)
        let visible = lines.compactMap { line -> String? in
            if case .row(.assistant(let item)) = line.content { return item.id }
            return nil
        }
        #expect(visible == ["synthetic-6#0"])
        // The other round ended silently: it is on the Background activity page, not folded in the timeline (#13167).
        #expect(!lines.contains { $0.holds("synthetic-2#0") })
        let activity = build(items, relayPreference: true, latestNeedsAttention: true, presentation: .backgroundActivity)
        #expect(folded(activity)?.line.holds("synthetic-2#0") == true)
        #expect(!activity.contains { $0.holds("synthetic-6#0") })
    }

    @Test func aCutOffRelayShowsItsUsualErrorCard() {
        let failure = item(2, text: "API Error: 529 overloaded")
        let lines = build([relayed(), failure], relayPreference: true)
        #expect(lines.contains { if case .apiError(let item, _, _) = $0.content { item.id == failure.id } else { false } })
    }

    // MARK: The setting

    @Test func routineReplyPreferenceWritesWhileBackgroundFoldingIsOff() async throws {
        let hub = FakeHub()
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: UUID().uuidString))
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.connectOnly(.demo)
        let path = "/api/v1/assistant"
        let expandedOn = #"{"machine_id":"m","launcher":"","cwd":"/tmp","conversations":[],"main_background_folded":false,"fold_routine_relay_replies":true}"#
        let expandedOff = #"{"machine_id":"m","launcher":"","cwd":"/tmp","conversations":[],"main_background_folded":false,"fold_routine_relay_replies":false}"#
        let foldedOff = #"{"machine_id":"m","launcher":"","cwd":"/tmp","conversations":[],"main_background_folded":true,"fold_routine_relay_replies":false}"#
        model.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(expandedOn.utf8)))

        hub.on("PUT", path, json: expandedOff)
        await model.setRoutineRelayReplies(false)
        #expect(hub.sent("PUT", path).count == 1)
        #expect(model.assistantConfig?.foldRoutineRelayReplies == false)
        #expect(!model.mainBackgroundFolded)

        hub.on("PUT", path, json: expandedOn)
        await model.setRoutineRelayReplies(true)
        #expect(hub.sent("PUT", path).count == 2)
        #expect(model.assistantConfig?.foldRoutineRelayReplies == true)
        #expect(!model.mainBackgroundFolded)

        hub.on("PUT", path, json: foldedOff)
        await model.setMainBackgroundFolded(true)
        #expect(hub.sent("PUT", path).count == 3)
        #expect(model.mainBackgroundFolded)
    }

    @Test func settingDecodesOnWhenMissing() throws {
        func decode(_ json: String) throws -> APIClient.AssistantState {
            try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(json.utf8))
        }
        let old = try decode(#"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[]}"#)
        #expect(old.mainBackgroundFolded == nil)
        #expect(old.foldRoutineRelayReplies == nil)
        for value in [true, false] {
            let data = Data("{\"machine_id\":\"box\",\"launcher\":\"claude\",\"cwd\":\"/a\",\"conversations\":[],\"fold_routine_relay_replies\":\(value)}".utf8)
            #expect(try JSON.decoder.decode(APIClient.AssistantState.self, from: data).foldRoutineRelayReplies == value)
            let write = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(foldRoutineRelayReplies: value))) as? [String: Bool]
            #expect(write == ["fold_routine_relay_replies": value])
        }
        #expect(old.backgroundFolded)
        let off = try decode(#"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[],"main_background_folded":false}"#)
        #expect(off.mainBackgroundFolded == false && !off.backgroundFolded)
        let body = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(mainBackgroundFolded: false))) as? [String: Any]
        #expect(body?["main_background_folded"] as? Bool == false)
        let other = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(timezone: "UTC"))) as? [String: Any]
        #expect(other?["main_background_folded"] == nil)
    }

    @Test func interjectBackgroundDecodesAbsentOnOffAndEncodesSparsely() throws {
        func decode(_ json: String) throws -> APIClient.AssistantState {
            try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(json.utf8))
        }
        let olderHub = try decode(#"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[]}"#)
        #expect(olderHub.interjectBackground == nil)
        for value in [false, true] {
            let state = try decode("{\"machine_id\":\"box\",\"launcher\":\"claude\",\"cwd\":\"/a\",\"conversations\":[],\"interject_background\":\(value)}")
            #expect(state.interjectBackground == value)
            let write = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(interjectBackground: value))) as? [String: Any]
            #expect(write?["interject_background"] as? Bool == value && write?.count == 1)
        }
        let unrelated = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(timezone: "UTC"))) as? [String: Any]
        #expect(unrelated?["interject_background"] == nil)
    }
    // MARK: Unified Plan A boundary (#36137)

    @Test func settledNonUserRoundsMergeIntoOneContiguousBackgroundGroup() throws {
        let patrolAnswer = narration(11)
        let reviewUse = toolUse(21, "mcp__persona__task_review", id: "review-close-10",
                                input: .object(["verdict": .string("accepted"), "summary": .string("all checks pass")]))
        let reviewResult = toolResult(22, of: reviewUse, text: "验收通过，任务已自主关单。")
        let reviewAnswer = narration(23)
        let planUse = toolUse(31, "mcp__persona__task_plan", id: "plan-dispatch",
                              input: .object(["plan_id": .string("plan-done-1")]))
        let planResult = toolResult(32, of: planUse, text: #"{"plan_id":"plan-done-1","state":"completed","dispatched":3}"#)
        let planAnswer = narration(33)
        let followUp = scheduled(40, state: "once")
        let followUpAnswer = narration(41)
        let relay = relayed(50)
        let relayAnswer = narration(51)
        var owner = item(60, role: "user", text: "A real owner follow-up")
        owner.clientMsgID = "synthetic-owner-60"
        let items: [Item] = [
            item(1, role: "user", text: "Synthetic real question"), item(2, text: "Synthetic real answer"),
            scheduled(10, state: "daily"), patrolAnswer,
            supervised(20, text: "Supervise synthetic acceptance"), reviewUse, reviewResult, reviewAnswer,
            supervised(30, text: "Dispatch synthetic plan"), planUse, planResult, planAnswer,
            followUp, followUpAnswer,
            relay, relayAnswer,
            owner, item(61, text: "Synthetic owner answer"),
        ]
        let lines = build(items)
        #expect(lines.count == 5)
        let group = try #require(lines.first { if case .backgroundGroup = $0.content { true } else { false } })
        guard case .backgroundGroup(_, let members, _, let summary) = group.content else { return }
        #expect(members.count == 5)
        #expect(summary.total == 5)
        let counts = Dictionary(uniqueKeysWithValues: summary.parts.map { ($0.category, $0.count) })
        #expect(counts[.patrol] == 2 && counts[.settledApproval] == 2 && counts[.conversation] == 1)
        // No round's progress text opens the group; each stays inside the single expandable background round.
        let rows = lines.compactMap { line -> Item? in
            if case .row(.assistant(let item)) = line.content { return item }
            return nil
        }
        #expect(rows.allSatisfy { $0.id == "synthetic-2#0" || $0.id == "synthetic-61#0" })
        for hidden in [patrolAnswer, reviewAnswer, planAnswer, followUpAnswer, relayAnswer] {
            #expect(!lines.contains { $0.id == hidden.id })
        }
    }

    @Test func openStartCardSplitsTheBackgroundGroupAndStaysVisible() throws {
        let reviewUse = toolUse(21, "mcp__persona__task_review", id: "review-1",
                                input: .object(["verdict": .string("accepted")]))
        let planOpening = supervised(30, text: "Dispatch synthetic plan")
        let planUse = toolUse(31, "mcp__persona__task_plan", id: "plan-dispatch",
                              input: .object(["plan_id": .string("plan-done-1")]))
        let planResult = toolResult(32, of: planUse, text: #"{"plan_id":"plan-done-1","state":"completed","dispatched":3}"#)
        let items: [Item] = [
            scheduled(10, state: "daily"), narration(11),
            supervised(20, text: "Supervise acceptance"), reviewUse,
            toolResult(22, of: reviewUse, text: "验收通过"),
            planOpening, planUse, planResult, item(33, text: "Dispatched 3 tasks — 3 completed."),
            scheduled(40, state: "once"), narration(41),
            relayed(50), narration(51),
        ]
        let lines = build(items, pending: BackgroundFoldPending(planIDs: ["plan-done-1"]))
        let groups = lines.filter { if case .backgroundGroup = $0.content { true } else { false } }
        #expect(groups.count == 2)
        #expect(lines.contains { if case .row(.user(let item)) = $0.content { item.id == planOpening.id } else { false } })
        #expect(!groups.contains { group in
            if case .backgroundGroup(_, let members, _, _) = group.content {
                return members.contains { member in
                    if case .round(let round) = member { return round.holds(planOpening.id) }
                    return false
                }
            }
            return false
        })
    }

    @Test func plainTextStartReceiptWithActivePlanStaysVisibleAndSettledPlanFolds() throws {
        let opening = supervised(10)
        let use = toolUse(11, "mcp__persona__task_plan", id: "plan-plain",
                          input: .object(["plan_id": .string("plan-start-7")]))
        let result = toolResult(12, of: use,
                                text: "Plan plan-start-7 needs the user's Start on its card; nothing has started through this call.")
        let items = [opening, use, result]
        for pending in [BackgroundFoldPending(planIDs: ["plan-start-7"]), BackgroundFoldPending(toolUseIDs: ["plan-plain"])] {
            let active = build(items, pending: pending)
            #expect(folded(active) == nil)
            #expect(active.contains { if case .row(.user(let item)) = $0.content { item.id == opening.id } else { false } })
        }
        let settled = try #require(folded(build(items)))
        #expect(try #require(roundMember(settled.line)).backgroundCategory == .settledApproval)
    }

    @Test func taskReviewBoundariesStayVisibleAndAutonomousAcceptanceFolds() throws {
        func review(_ verdict: String, userCheck: Bool = false) -> (use: Item, result: Item) {
            var input: [String: JSONValue] = ["verdict": .string(verdict)]
            if userCheck { input["user_check"] = .bool(true) }
            let use = toolUse(11, "mcp__persona__task_review", id: "review-1", input: .object(input))
            return (use, toolResult(12, of: use, text: #"{"background":true}"#))
        }
        for (verdict, userCheck) in [("needs_user", false), ("accepted", true)] {
            let call = review(verdict, userCheck: userCheck)
            let lines = build([supervised(10), call.use, call.result, item(13, text: "Please confirm.")])
            #expect(folded(lines) == nil)
            #expect(lines.contains { if case .row(.user(let item)) = $0.content { item.id == "synthetic-10#0" } else { false } })
        }
        // Autonomous acceptance folds even without a background marker, prose conclusion or user_check.
        let accepted = review("accepted")
        let acceptedLines = build([supervised(20), accepted.use, accepted.result, narration(23)])
        let acceptedFold = try #require(folded(acceptedLines))
        #expect(try #require(roundMember(acceptedFold.line)).backgroundCategory == .settledApproval)
        // Clipped or non-object arguments fail closed.
        var clipped = accepted.use
        clipped.fullSize = 128
        #expect(folded(build([supervised(30), clipped, accepted.result])) == nil)
        var malformed = accepted.use
        malformed.toolInput = .array([])
        #expect(folded(build([supervised(40), malformed, accepted.result])) == nil)
        // A parked review the server escalated to the owner stays visible; an internal parked review folds.
        let escalated = review("parked")
        #expect(folded(build([supervised(50), escalated.use,
                              toolResult(51, of: escalated.use, text: "The owner was asked whether to postpone it until tomorrow.")])) == nil)
        let internalParked = review("parked")
        let internalFold = try #require(folded(build([supervised(60), internalParked.use,
                                                       toolResult(61, of: internalParked.use, text: #"{"background":true,"verdict":"parked"}"#)])))
        #expect(try #require(roundMember(internalFold.line)).backgroundCategory == .settledApproval)
    }

    @Test func escalationOwnerBoundaryMatchesServer() throws {
        func escalation(_ text: String) -> [Item] {
            let use = toolUse(11, "mcp__persona__ask_escalate", id: "escalate-1", input: .object([:]))
            return [supervised(10), use, toolResult(12, of: use, text: text)]
        }
        #expect(folded(build(escalation("Escalated to the owner for a decision."))) == nil)
        #expect(folded(build(escalation(#"{"background":true,"message":"climbed"}"#))) != nil)
        #expect(folded(build(escalation("The card went one level up its custody chain, to conv-9."))) != nil)
    }

    @Test func ownerRequestQuoteRelayStaysVisibleWhilePlainRelayFolds() throws {
        let relayBody = """
            <persona-context kind="context" title="来自对话「Research」">
            这条消息不是用户本人发的，是 Persona 的另一段对话（conv-a）用 conversation_send 发来的，第 1 跳（最多 3 跳）。
            按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 conv-a；只是确认收到就不要回，免得两段对话来回发。
            </persona-context>
            """
        let quoted = relayBody + "\n" + """
            <persona-context kind="owner-request" message_id="m-1">
            ship it
            </persona-context>
            """
        #expect(MessageSource.hasOwnerRequestContext(quoted))
        #expect(MessageSource.of(item(1, role: "user", text: quoted))?.kind == "conversation")
        #expect(folded(build([item(1, role: "user", text: quoted), item(2, text: "Relayed answer")])) == nil)
        #expect(!MessageSource.hasOwnerRequestContext(relayBody))
        #expect(folded(build([item(1, role: "user", text: relayBody), narration(2)])) != nil)
    }

    @Test func backgroundFoldConsumesPlacementLeafAndFallsBackToLegacySetting() {
        #expect(AppModel.backgroundFolded(placement: true, assistant: false))
        #expect(!AppModel.backgroundFolded(placement: false, assistant: true))
        #expect(!AppModel.backgroundFolded(placement: nil, assistant: false))
        #expect(AppModel.backgroundFolded(placement: nil, assistant: true))
        #expect(AppModel.backgroundFolded(placement: nil, assistant: nil))
    }

    @Test func pageOnlyScheduledAndSupervisedRoundsStayVisibleAndSummarizeByTitle() {
        func pageItem(_ seq: Int, part: Int = 1, path: String = "latency.html", title: String? = "Latency by region") -> Item {
            var value = Item(id: "synthetic-\(seq)#\(part)", seq: seq, role: "assistant", kind: .visualization, text: nil)
            value.visualization = ReplyPage(path: path, title: title)
            return value
        }

        let soloPage = pageItem(2)
        #expect(Supervision.isAnswerText(soloPage))
        #expect(Supervision.isFormalReply(soloPage))

        // Page-only scheduled (daily patrol & one-shot followup) and supervised rounds stay visible under U3.
        for opening in [scheduled(1, state: "daily"), scheduled(1, state: "once"), supervised(1)] {
            let items = [opening, soloPage]
            #expect(Supervision.lastFormalReply(items)?.id == soloPage.id)
            #expect(Supervision.backgroundReply(items)?.id == soloPage.id)
            #expect(folded(build(items, background: true)) == nil)
            #expect(folded(build(items, background: false)) == nil)
            #expect(build(items, background: true).contains { $0.id == soloPage.id })
        }

        // Words + page round also stays visible.
        let words = item(2, text: "Regional latency rose.")
        let companion = pageItem(2, part: 1)
        #expect(folded(build([scheduled(1, state: "daily"), words, companion], background: true)) == nil)

        // A page displaced by later tool work is no longer the closing formal/background reply and folds away.
        let call = toolUse(3, "Bash", id: "bash-1")
        let result = toolResult(4, of: call, text: "ok")
        let displaced = [supervised(1), soloPage, call, result]
        #expect(Supervision.lastFormalReply(displaced) == nil)
        #expect(Supervision.backgroundReply(displaced) == nil)
        #expect(folded(build(displaced, background: true)) != nil)

        // Summaries: page-only round summarizes to its display title (or localized "Page" when untitled), while words+page keeps words.
        #expect(ChatLines.backgroundSummary([relayed(1), soloPage], results: [:], source: nil) == "Latency by region")
        #expect(ChatLines.backgroundSummary([relayed(1), pageItem(2, path: "", title: nil)], results: [:], source: nil) == "页面")
        #expect(ChatLines.backgroundSummary([relayed(1), words, companion], results: [:], source: nil) == "Regional latency rose.")
    }

}

// MARK: Conversation-first iPhone timeline

extension ChatBackgroundRoundsTests {
    private var phoneDay: Date {
        Calendar.current.startOfDay(for: Date(timeIntervalSince1970: 1_800_000_000)).addingTimeInterval(3600)
    }

    private func timed(_ item: Item, _ second: Int) -> Item {
        var value = item
        value.ts = phoneDay.addingTimeInterval(TimeInterval(second))
        return value
    }

    private func event(_ id: String, _ second: Int, _ kind: FeedItem.Kind, _ fields: [String: JSONValue]) -> FeedItem {
        FeedItem(id: id, conversation: "sample", at: phoneDay.addingTimeInterval(TimeInterval(second)), kind: kind,
                 ref: "sample-task", body: .object(fields))
    }

    private func receipts(_ start: Int) -> [FeedItem] {
        [event("declined-\(start)", start, .answered, ["question": .string("Proceed?"), "answer": .string("Declined")]),
         event("delegated-\(start)", start + 4, .answered, ["by": .string("assistant"), "question": .string("Which?"),
                                                         "answer": .string("Use the first option")]),
         event("sent-\(start)", start + 5, .routed, ["from": .string("assistant"), "text": .string("Check the sample")]),
         event("relay-\(start)", start + 6, .routed, ["relay": .string("answer"), "answer": .string("Option A"),
                                                    "text": .string("Selected option:\nOption A")]),
         event("auto-\(start)", start + 7, .routed, ["from": .string("assistant"), "text": .string("Sample update")])]
    }

    /// Use the real block, silent-round, feed and timeline pipeline, not an array of pre-positioned lines.
    private func phoneRows(_ builder: ChatLines, _ items: [Item], _ feed: [FeedItem],
                           entries: [TimelineEntryMeta] = [], u7: ChatLines.U7Context? = nil,
                           earliest: Date? = nil) -> [ChatLine] {
        let blocks = ChatStore.rebuild(items, settled: nil).blocks
        let live = builder.active ? blocks.last.flatMap { if case .turn(let turn) = $0 { turn.id } else { nil } } : nil
        let evidence = builder.feedEvidence(entries)
        let page = builder.projection(blocks, live: live, presentation: .timeline)
        let visible = page.feed(ChatLines.drawnFeed(feed), for: .timeline, evidence: evidence)
        let marked = ModelChanges.markReplyModels(ModelChanges.mark(page.timeline))
        let rows = builder.assistantTimeline(marked, feed: visible, earliest: earliest,
                                             compactBackgroundSources: builder.main, evidence: evidence, u7: u7)
        return ChatLines.sourceRuns(rows, compactBackgroundSources: builder.main)
    }

    private func withoutDays(_ lines: [ChatLine]) -> [String] {
        lines.compactMap { if case .day = $0.content { nil } else { $0.id } }
    }

    @Test(arguments: [false, true], [false, true])
    func phoneInterleavesReceiptsWithRealSteps(minimal: Bool, chips: Bool) throws {
        let question = timed(item(1, role: "user"), 1)
        let a = timed(toolUse(2, "Read", id: "a"), 2)
        let b = timed(toolUse(4, "Read", id: "b"), 6)
        let answer = timed(item(6, text: "Both samples match."), 15)
        let next = timed(item(7, role: "user"), 20)
        let items = [question, a, timed(toolResult(3, of: a, text: "A"), 3), b,
                     timed(toolResult(5, of: b, text: "B"), 7), answer, next]
        let feed = receipts(4)
        let workID = "w-" + question.id
        var builder = ChatLines(openWork: [], chipRuns: chips, foldSupervision: true, foldBackground: true,
                                main: true, minimalReplies: minimal, phoneProcess: true)
        let closed = phoneRows(builder, items, feed)
        let expected = minimal ? [question.id, answer.id, workID, next.id] : [question.id, workID, answer.id, next.id]
        #expect(withoutDays(closed) == expected)
        let head = try #require(closed.first { $0.id == workID })
        guard case .work(_, let steps, let live, let start, let end) = head.content else {
            Issue.record("Missing the original work header"); return
        }
        #expect(steps.map(\.id) == [a.id, b.id])
        #expect(WorkSummary(steps).steps == 2)
        let label = WorkLine(items: steps, live: live, start: start, end: end, open: false,
                             minimal: minimal, hasRecords: true, openTerminal: nil) {}
        #expect(label.minimal == minimal)
        if !minimal { #expect(label.start == question.ts && label.end == answer.ts) }
        #expect(ChatLines.hasCallTarget("b", in: closed))
        #expect(head.processRecords.map(\.id) == feed.map { "feed-" + $0.id })
        builder.openWork.insert(workID)
        let open = phoneRows(builder, items, feed)
        let detail = open.filter { $0.processParentID == workID }
        let first = [workID + "/" + a.id, "feed-" + feed[0].id, workID + "/" + b.id]
        let expectedDetail = first + feed.dropFirst().map { "feed-" + $0.id } + [workID + "-end"]
        #expect(detail.map(\.id) == expectedDetail)
        let shown: [FeedItem] = detail.compactMap { if case .feed(let value) = $0.content { value } else { nil } }
        #expect(shown == feed)
        #expect(Set(open.map(\.id)).count == open.count)
        #expect(ChatLines.processOwner(of: "feed-" + feed[3].id, in: closed) == workID)
        builder.openWork.removeAll()
        #expect(withoutDays(phoneRows(builder, items, feed)) == expected)
    }

    @Test func phoneMixedFeedUsesCausalOrderAndOnlyWeavesLegacyReceiptsByTime() throws {
        let user = timed(item(1, role: "user"), 1)
        let reply = timed(item(2), 20)
        let next = timed(item(3, role: "user"), 40)
        let items = [user, reply, next]
        let legacy = event("early", 5, .answered, ["answer": .string("Yes")])
        var anchored = event("anchored", 3, .answered, ["answer": .string("No")])
        anchored.afterItemID = user.id
        anchored.causalSeq = 30
        var held = anchored
        held.id = "held"
        held.afterItemID = "not-loaded"
        let feed = [anchored, legacy, held]
        let context = ChatLines.U7Context(items: items, timeline: U7.LiveTimeline(conversation: "sample"), hasMore: true)
        var builder = ChatLines(openWork: [], foldSupervision: true, phoneProcess: true)
        let rows = phoneRows(builder, items, feed, u7: context)
        let groups = rows.filter { !$0.processRecords.isEmpty }
        #expect(groups.flatMap(\.processRecords).map(\.id) == ["feed-early", "feed-anchored"])
        #expect(withoutDays(rows) == [user.id, "process-feed-early", reply.id, "process-feed-anchored", next.id])
        builder.openWork = Set(groups.map(\.id))
        let opened = phoneRows(builder, items, feed, u7: context)
        #expect(opened.filter { $0.id.hasPrefix("feed-") }.map(\.id) == ["feed-early", "feed-anchored"])
        #expect(Set(opened.map(\.id)).count == opened.count)
        let clipped = phoneRows(builder, items, feed, u7: context, earliest: reply.ts)
        #expect(clipped.flatMap(\.processRecords).map(\.id) == ["feed-anchored"])
        builder.phoneProcess = false
        let standard = phoneRows(builder, items, feed, u7: context)
        #expect(withoutDays(standard) == [user.id, reply.id, "feed-anchored", "feed-early", next.id])
        #expect(standard.allSatisfy { $0.processRecords.isEmpty })
        #expect(ChatLines.causalFeedKey([anchored]) != ChatLines.causalFeedKey([legacy]))
    }

    @Test func phoneCausalWorkChildrenStayWithTheirHeaderAcrossTheClearFloor() throws {
        let user = timed(item(10, role: "user"), 1)
        let call = timed(toolUse(11, "Read", id: "sample-read"), 3)
        let result = timed(toolResult(12, of: call, text: "Done"), 5)
        let reply = timed(item(13), 20)
        let items = [user, call, result, reply]
        let legacy = event("old-format", 7, .answered, ["answer": .string("Yes")])
        var causal = event("confirmed", 9, .routed, ["from": .string("assistant"), "text": .string("Update")])
        causal.afterItemID = result.id
        causal.causalSeq = 21
        causal.causalEpoch = 2 // The first clear starts the second feed generation.
        let timeline = U7.LiveTimeline(conversation: "sample")
        let context = ChatLines.U7Context(items: items, timeline: timeline, clearFloor: 10)
        let work = "w-" + user.id
        let builder = ChatLines(openWork: [work], foldSupervision: true, phoneProcess: true)
        let rows = phoneRows(builder, items, [legacy, causal], u7: context)
        #expect(withoutDays(rows) == [user.id, work, work + "/" + call.id, "feed-old-format", work + "-end",
                                      reply.id, "process-feed-confirmed"])
        #expect(rows.filter { $0.processParentID == work }.map(\.id) == [work + "/" + call.id, "feed-old-format", work + "-end"])
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 0))

        // A valid result anchor and a recent timestamp cannot rescue a missing or stale generation.
        var missingEpoch = causal
        missingEpoch.id = "missing-epoch"
        missingEpoch.causalEpoch = nil
        var staleEpoch = causal
        staleEpoch.id = "stale-epoch"
        staleEpoch.causalEpoch = 1
        let replay = phoneRows(builder, items, [legacy, missingEpoch, staleEpoch, causal], u7: context)
        #expect(withoutDays(replay) == withoutDays(rows))
        #expect(replay.flatMap(\.processRecords).map(\.id) == ["feed-old-format", "feed-confirmed"])
        #expect(!timeline.cardSurvivesFeedClearFence(missingEpoch.u7Card))
        #expect(!timeline.cardSurvivesFeedClearFence(staleEpoch.u7Card))

        let removed = ChatLines.U7Context(items: items, timeline: timeline, clearFloor: 11)
        #expect(phoneRows(builder, items, [causal], u7: removed).isEmpty)
    }

    @Test func phoneBeforeClearHoldsMissingReportAnchorUntilTheEarlierPageArrives() {
        let input = timed(relayed(), 1)
        let progress = timed(narration(2), 2)
        let next = timed(item(42, role: "user"), 40)
        let timeline = U7.LiveTimeline(conversation: "sample")
        timeline.recordClearFloorSeq(41)
        var card = event("older", 4, .answered, ["answer": .string("Ok")])
        card.afterItemID = input.id
        card.causalSeq = 2
        let more = ChatView.u7PendingHistory(storeHasMore: false, beforeClear: true, earlierBefore: 11)
        let pending = ChatLines.U7Context(items: [next], timeline: timeline, settled: true, hasMore: more,
                                          clearFloor: 0, beforeClear: true, transcriptAuthoritative: false)
        let builder = ChatLines(openWork: [], foldSupervision: true, phoneProcess: true)
        #expect(withoutDays(phoneRows(builder, [next], [card], u7: pending)) == [next.id])
        let items = [input, progress, next]
        let loaded = ChatLines.U7Context(items: items, timeline: timeline, clearFloor: 0, beforeClear: true)
        let rows = phoneRows(builder, items, [card], u7: loaded)
        #expect(rows.flatMap(\.processRecords).map(\.id) == ["sv-" + input.id, "feed-older"])
        #expect(withoutDays(rows) == ["process-sv-" + input.id, next.id])
        #expect(timeline.inclusiveClearFloor == 42)
    }

    @Test func phoneReceiptsStayOnTheirSideOfTheReplyAndDay() throws {
        let question = timed(item(1, role: "user"), 1)
        let answer = timed(item(2), 20)
        let next = timed(item(3, role: "user"), 50)
        let items = [question, answer, next]
        let before = receipts(5), after = receipts(30)
        var builder = ChatLines(openWork: [], foldSupervision: true, phoneProcess: true)
        let rows = phoneRows(builder, items, before + after)
        let groups = rows.filter { !$0.processRecords.isEmpty }
        #expect(groups.count == 2)
        let early = try #require(groups.first), late = try #require(groups.last)
        #expect(withoutDays(rows) == [question.id, early.id, answer.id, late.id, next.id])
        #expect(early.processRecords.map(\.id) == before.map { "feed-" + $0.id })
        #expect(late.processRecords.map(\.id) == after.map { "feed-" + $0.id })
        for row in groups {
            guard case .work(_, let steps, let live, let start, let end) = row.content else {
                Issue.record("Missing a record-only disclosure"); return
            }
            #expect(steps.isEmpty && !live && start == nil && end == nil)
            #expect(WorkSummary(steps).steps == 0)
            let label = WorkLine(items: steps, live: live, start: start, end: end, open: false,
                                 hasRecords: true, openTerminal: nil) {}
            #expect(label.minimal && label.compactSummary == String(localized: "Work Steps"))
            builder.openWork.insert(row.id)
        }
        let expanded = phoneRows(builder, items, before + after)
        let shown: [FeedItem] = expanded.compactMap { if case .feed(let value) = $0.content { value } else { nil } }
        #expect(shown == before + after)
        #expect(shown.first?.ref == "sample-task")
        #expect(shown.first(where: \.relayedAnswer)?.relayedAnswerDetail == "Selected option:\nOption A")
        #expect(Set(expanded.map(\.id)).count == expanded.count)
        builder.openWork.removeAll()
        let acrossDays = phoneRows(builder, [], before + receipts(90_000))
        #expect(acrossDays.filter { !$0.processRecords.isEmpty }.count == 2)
        #expect(acrossDays.filter { if case .day = $0.content { true } else { false } }.count == 2)
    }

    @Test func phoneKeepsActionsErrorsAndHumanFollowUpsVisible() {
        let manual = event("human", 10, .routed, ["text": .string("Please use the second option instead.")])
        let cards = [manual, event("plan", 11, .plan, [:]), event("task", 12, .task, [:]),
                     event("draft", 13, .message, [:]), event("reply", 14, .view, [:]),
                     event("alert", 15, .notice, ["text": .string("Check the connection")]),
                     event("failed", 16, .routed, ["from": .string("assistant"), "todo_forward_status": .string("failed")]),
                     event("waiting", 17, .routed, ["from": .string("assistant"), "still_running": .bool(true)]),
                     event("paused", 18, .routed, ["from": .string("assistant"), "interrupted": .bool(true)]),
                     event("urgent", 19, .answered, ["state": .string("failed")])]
        let feed = receipts(1) + cards + receipts(20)
        var error = timed(item(2, text: "The request failed."), 40)
        error.isError = true
        let transcript = [timed(item(1, role: "user"), 0), error]
        let builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, phoneProcess: true)
        let closed = phoneRows(builder, transcript, feed)
        let direct: [FeedItem] = closed.compactMap { if case .feed(let value) = $0.content { value } else { nil } }
        #expect(direct == cards)
        #expect(closed.filter { !$0.processRecords.isEmpty }.count == 2)
        #expect(closed.contains { $0.id == error.id })
        #expect(closed.contains { $0.id == transcript[0].id })
    }

    @Test func phonePendingToAnsweredUpdatesTheSameProjection() throws {
        let input = timed(relayed(), 1)
        let ask = timed(toolUse(2, "mcp__persona__ask_user", id: "time"), 2)
        let result = timed(toolResult(3, of: ask, text: #"{"interaction_id":"trip-time"}"#), 3)
        let pending = event("choice", 4, .message, ["text": .string("When should we leave?")])
        let settled = event("choice", 4, .answered, ["interaction_id": .string("trip-time"),
                                                   "question": .string("When?"), "answer": .string("At noon")])
        var builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, active: true,
                                activePending: BackgroundFoldPending(toolUseIDs: ["time"], interactionIDs: ["trip-time"]),
                                phoneProcess: true)
        let live = phoneRows(builder, [input, ask], [pending])
        #expect(live.contains { $0.id == input.id })
        #expect(live.contains { $0.id == "feed-choice" })
        #expect(live.contains { if case .work(_, _, true, _, _) = $0.content { true } else { false } })
        builder.active = false
        let items = [input, ask, result]
        let waiting = phoneRows(builder, items, [settled])
        #expect(waiting.contains { $0.id == "feed-choice" })
        #expect(waiting.contains { $0.id == input.id })
        builder.activePending = BackgroundFoldPending.none
        let closed = phoneRows(builder, items, [settled])
        let head = try #require(closed.first { !$0.processRecords.isEmpty })
        #expect(withoutDays(closed) == [head.id])
        #expect(ChatLines.hasCallTarget("time", in: closed))
        let record = try #require(ChatLines.processRecord(holding: input.id, in: closed))
        #expect(ChatLines.readingAnchor(record.id, in: closed) == head.id)
        #expect(ChatLines.processOwner(of: record.id, in: closed) == head.id)
        builder.openWork = [head.id, "w-" + input.id]
        builder.openSupervision = [record.id]
        let details = phoneRows(builder, items, [settled])
        #expect(details.contains { $0.id == "w-" + input.id + "/" + ask.id && $0.processParentID == head.id })
        #expect(details.contains { $0.id == "feed-choice" && $0.processParentID == head.id })
        #expect(ChatLines.feedKey([pending], phoneProcess: true) != ChatLines.feedKey([settled], phoneProcess: true))
        #expect(ChatLines.feedKey([settled], phoneProcess: true) != ChatLines.feedKey([settled]))
    }

    @Test func phoneNestedChildRemainsAddressableWithoutOpeningEveryReport() throws {
        let key = SessionKey(machineID: "box", sessionID: "child-1")
        let opening = timed(relayed(), 1)
        var child = timed(toolUse(2, "Child", id: "launch"), 2)
        child.id = ChildSessions.callID(for: key)
        child.toolInput = .object(["machine_id": .string(key.machineID), "session_id": .string(key.sessionID)])
        let items = [opening, child, timed(toolResult(3, of: child, text: "ok"), 3)]
        let builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, phoneProcess: true)
        let rows = phoneRows(builder, items, receipts(5))
        let owner = try #require(rows.first { !$0.processRecords.isEmpty })
        let target = try #require(ChildSessionLines.target(of: key, in: ChatLines.navigationLines(rows)))
        let report = try #require(target.supervisionID)
        #expect(ChatLines.processOwner(of: report, in: rows) == owner.id)
        #expect(target.groupID == "w-" + opening.id)
        #expect(target.stepID == child.id)
    }

    @Test func phoneServerHistoryKeepsItsParentPromptAndPagination() throws {
        let fold = Fold(items: 4, tools: 1, thoughts: 0, throughSeq: 5, throughID: "synthetic-5#0", scope: "background", rounds: 2)
        let history = timed(Item(id: "bg:2#0", seq: 2, role: "assistant", kind: .fold, fold: fold), 10)
        var builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, phoneProcess: true)
        let before = event("earlier", 2, .answered, ["answer": .string("Earlier")])
        let after = event("later", 20, .routed, ["from": .string("assistant"), "text": .string("Later")])
        let feed = [before, after]
        let closed = phoneRows(builder, [history], feed)
        let head = try #require(closed.first { !$0.processRecords.isEmpty })
        #expect(withoutDays(closed) == [head.id])
        #expect(head.processRecords.map(\.id) == ["feed-earlier", history.id, "feed-later"])
        builder.openWork = [head.id]
        let open = phoneRows(builder, [history], feed)
        #expect(withoutDays(open) == [head.id, "feed-earlier", history.id, "feed-later", head.id + "-end"])
        builder.openSupervision = [history.id]
        #expect(phoneRows(builder, [history], feed).contains { $0.id == history.id + "-loading" })
        builder.backgroundFoldStates[history.id] = .failed("Sample failure")
        #expect(phoneRows(builder, [history], feed).contains { $0.id == history.id + "-failed" })
        let hidden = timed(scheduled(2, state: "once"), 10)
        let words = timed(narration(3), 11)
        builder.backgroundFoldStates[history.id] = .loaded(ExpandedBackgroundFold(items: [hidden, words], more: true, nextFrom: 4))
        let page = phoneRows(builder, [history], feed)
        let input = try #require(page.first { $0.id == hidden.id })
        #expect(input.inFoldedRound && input.hidesPrompt && input.compactSourceLabel == nil)
        #expect(input.backgroundFoldParentID == history.id && input.processParentID == head.id)
        #expect(page.contains { $0.id == history.id + "-more" && $0.backgroundFoldParentID == history.id })
        #expect(Set(page.map(\.id)).count == page.count)
        builder.openWork.removeAll()
        #expect(withoutDays(phoneRows(builder, [history], feed)) == [head.id])
    }

    @Test func phoneProcessIsLimitedToOptedInAssistantTimelines() {
        func enabled(_ style: ChatStyle = .assistant, reading: Bool = true, shell: Bool = true,
                     activity: Bool = false, child: Bool = false, space: Bool = false, history: Bool = false) -> Bool {
            ChatLines.usesPhoneProcess(style: style, reading: reading, shellChat: shell, backgroundActivity: activity,
                                       viewingChild: child, inSpace: space, history: history)
        }
        #expect(enabled())
        #expect(!enabled(.dev))
        #expect(!enabled(reading: false))
        #expect(!enabled(shell: false))
        #expect(!enabled(activity: true))
        #expect(!enabled(child: true))
        #expect(!enabled(space: true))
        #expect(!enabled(history: true))
        let feed = receipts(2)
        var builder = ChatLines(openWork: [], foldSupervision: true, phoneProcess: enabled())
        #expect(phoneRows(builder, [], feed).filter { !$0.processRecords.isEmpty }.count == 1)
        builder.phoneProcess = enabled(reading: false)
        let original = phoneRows(builder, [], feed)
        #expect(withoutDays(original) == feed.map { "feed-" + $0.id })
        #expect(original.allSatisfy { $0.processRecords.isEmpty })
    }

    @Test func phoneSilentRoundPartitionsTheSameCardsOnBothPages() throws {
        let finish = timed(toolUse(2, "mcp__persona__supervision_finish", id: "finish"), 2)
        var next = timed(item(4, role: "user", text: "Next request"), 10)
        next.clientMsgID = "next-request"
        let items = [timed(relayed(), 1), finish,
                     timed(toolResult(3, of: finish, text: #"{"visibility":"silent"}"#), 3), next]
        let blocks = ChatStore.rebuild(items, settled: nil).blocks
        let sent = event("sent", 1, .routed, ["from": .string("assistant"), "text": .string("Check the sample")])
        let answer = event("answer", 5, .answered, ["question": .string("Ready?"), "answer": .string("Yes")])
        let task = event("task", 9, .task, [:])
        let boundary = event("boundary", 10, .task, [:])
        let feed = [sent, answer, task, boundary]
        let movable = feed.map { card in
            TimelineEntryMeta(id: TimelineEntryID("feed:" + card.id),
                              classId: card.kind == .answered ? .answeredReceipt : .settledDispatch,
                              eligibility: .movable, anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID(card.id)))
        }
        var main = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, main: true,
                             phoneProcess: true, phoneActivity: true)
        var background = main
        background.phoneProcess = false // A sheet does not use the reading layout or its work groups.
        func check(_ entries: [TimelineEntryMeta], activity: [FeedItem], cards: [FeedItem]) throws {
            let front = main.projection(blocks, live: nil, presentation: .timeline)
            let back = background.projection(blocks, live: nil, presentation: .backgroundActivity)
            #expect(front.intervals == back.intervals)
            let onMain = front.feed(cards, for: .timeline, evidence: main.feedEvidence(entries))
            let onPage = back.feed(cards, for: .backgroundActivity, evidence: background.feedEvidence(entries))
            #expect(onPage == activity)
            #expect(onMain == cards.filter { !activity.contains($0) })
            #expect(onPage.count + onMain.count == cards.count)
            #expect(Set(onPage.map(\.id)).isDisjoint(with: onMain.map(\.id)))
            let rows = phoneRows(main, items, cards, entries: entries)
            for card in onMain {
                let row = try #require(rows.first { $0.id == "feed-" + card.id })
                #expect(row.processParentID == nil)
            }
            #expect(rows.flatMap(\.processRecords).isEmpty)
            let page = ChatLines.mergeActivityFeed(back.activity, onPage)
            #expect(page.compactMap { if case .feed(let card) = $0.content { card } else { nil } } == activity)
        }
        for reason: TimelineLockReason in [.pending, .failureOrAlert] {
            var held = movable
            held[0].classId = .activeTaskCard
            held[0].eligibility = .lockedOutside
            held[0].lockReason = reason
            try check(held, activity: [answer, task], cards: feed)
            try check(held + [movable[0]], activity: [answer, task], cards: feed)
            try check([movable[0]] + held, activity: [answer, task], cards: feed)
            for i in 1...2 {
                held[i].eligibility = .lockedOutside
                held[i].lockReason = reason
            }
            try check(held, activity: [], cards: feed)
        }
        try check(Array(movable.dropFirst()), activity: [answer, task], cards: feed)
        try check(movable, activity: [sent, answer, task], cards: feed)
        try check([], activity: [sent, answer, task], cards: feed)
        var failed = sent
        failed.body = .object(["from": .string("assistant"), "text": .string("Check the sample"), "state": .string("failed")])
        try check([], activity: [], cards: [failed, boundary])
        #expect(ChatLines.feedKey([failed], phoneActivity: true) != ChatLines.feedKey([sent], phoneActivity: true))
        #expect(ChatLines.feedKey(feed, phoneActivity: true) != ChatLines.feedKey(feed))
        let locked = TimelineEntryMeta(id: TimelineEntryID("tx:1"), classId: .conversationRelay,
                                       eligibility: .lockedOutside, lockReason: .pending,
                                       anchor: TimelineAnchor(sourceKind: .transcript, seq: 1, throughSeq: 3))
        main.timelineEntries = [locked]
        background.timelineEntries = [locked]
        #expect(main.projection(blocks, live: nil, presentation: .timeline).intervals.isEmpty)
        #expect(background.projection(blocks, live: nil, presentation: .backgroundActivity).activity.isEmpty)
        main.phoneProcess = false
        main.phoneActivity = false
        background.phoneActivity = false
        try check([locked], activity: [sent, answer, task], cards: feed)
    }

    @Test func phoneKeepsServerLockedFeedOutsideWithoutALayout() {
        // The routed body carries no task state. Only the server knows the linked task failed or is pending.
        let sent = event("sent", 5, .routed, ["from": .string("assistant"), "text": .string("Check the sample")])
        let answer = event("answer", 8, .answered, ["question": .string("Ready?"), "answer": .string("Yes")])
        let dispatch = TimelineEntryMeta(id: TimelineEntryID("feed:sent"), classId: .settledDispatch, eligibility: .movable,
                                         anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID(sent.id)))
        let receipt = TimelineEntryMeta(id: TimelineEntryID("feed:answer"), classId: .answeredReceipt, eligibility: .movable,
                                        anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID(answer.id)))
        let builder = ChatLines(openWork: [], foldSupervision: true, phoneProcess: true)
        let input = timed(item(1, role: "user"), 1)
        let reply = timed(item(2, text: "The answer is ready."), 10)
        let items = [input, reply]
        for reason: TimelineLockReason in [.pending, .failureOrAlert, .unconfirmed, .ownerContent, .unknownValue, .unknown("future")] {
            var blocked = dispatch
            blocked.classId = .activeTaskCard
            blocked.eligibility = .lockedOutside
            blocked.lockReason = reason
            var held = receipt
            held.eligibility = .lockedOutside
            held.lockReason = reason
            let rows = phoneRows(builder, items, [sent, answer], entries: [blocked, held])
            #expect(withoutDays(rows) == [input.id, reply.id, "feed-sent", "feed-answer"])
            #expect(rows.allSatisfy { $0.processRecords.isEmpty && $0.processParentID == nil })
            let refreshed = phoneRows(builder, items, [sent, answer], entries: [dispatch, held])
            #expect(refreshed.flatMap(\.processRecords).map(\.id) == ["feed-sent"])
            #expect(refreshed.contains { $0.id == "feed-answer" && $0.processParentID == nil })
        }
        // The same IDs become eligible on a later read; a legacy hub sends no metadata at all.
        for entries in [[dispatch, receipt], []] {
            let rows = phoneRows(builder, items, [sent, answer], entries: entries)
            #expect(withoutDays(rows) == [input.id, "process-feed-sent", reply.id])
            #expect(rows.flatMap(\.processRecords).map(\.id) == ["feed-sent", "feed-answer"])
        }
    }

    @Test func phoneRejectsIncompleteAndConflictingFeedMetadataInEitherOrder() {
        let sent = event("plain", 3, .routed, ["from": .string("assistant"), "text": .string("Ready")])
        let entry = TimelineEntryMeta(id: TimelineEntryID("feed:plain"), classId: .settledDispatch, eligibility: .movable,
                                      anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID(sent.id)))
        let builder = ChatLines(openWork: [], foldSupervision: true, phoneProcess: true)
        var invalid: [TimelineEntryMeta] = []
        var change = entry
        change.id = TimelineEntryID("")
        invalid.append(change)
        change = entry
        change.eligibility = .unknown("later")
        invalid.append(change)
        change = entry
        change.lockReason = .failureOrAlert
        invalid.append(change)
        change = entry
        change.anchor.sourceKind = .unknown("future")
        invalid.append(change)
        for kind: TimelineEntryClass in [.protected, .unknownValue, .unknown("future")] {
            change = entry
            change.classId = kind
            invalid.append(change)
        }
        for bad in invalid {
            for entries in [[bad], [bad, entry], [entry, bad]] {
                let rows = phoneRows(builder, [], [sent], entries: entries)
                #expect(withoutDays(rows) == ["feed-plain"])
                #expect(rows.flatMap(\.processRecords).isEmpty)
            }
        }
        var other = entry
        other.id = TimelineEntryID("feed:second")
        other.classId = .answeredReceipt
        #expect(withoutDays(phoneRows(builder, [], [sent], entries: [entry, other])) == ["feed-plain"])
        var incomplete = entry
        incomplete.anchor.itemId = nil
        #expect(withoutDays(phoneRows(builder, [], [sent], entries: [incomplete])) == ["feed-plain"])
        #expect(withoutDays(phoneRows(builder, [], [sent], entries: [entry, entry])) == ["process-feed-plain"])
    }

    @Test func phoneTranscriptLocksProtectMainLeaderAndStoredHistoryWithoutALayout() {
        let input = relayed(), progress = narration(2)
        let relay = TimelineEntryMeta(id: TimelineEntryID("round:1"), classId: .conversationRelay, eligibility: .movable,
                                      anchor: TimelineAnchor(sourceKind: .transcript, seq: 1, throughSeq: 2))
        var locked = relay
        locked.eligibility = .lockedOutside
        locked.lockReason = .failureOrAlert
        for main in [false, true] {
            var builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, main: main,
                                    timelineEntries: [relay, locked], phoneProcess: true)
            let outside = phoneRows(builder, [input, progress], [])
            #expect(outside.contains { $0.id == input.id })
            #expect(outside.allSatisfy { $0.processRecords.isEmpty })
            builder.timelineEntries = [relay]
            #expect(phoneRows(builder, [input, progress], []).flatMap(\.processRecords).count == 1)
            var failure = item(3, text: "The remote endpoint timed out.")
            failure.isError = true
            #expect(phoneRows(builder, [input, progress, failure], []).contains { $0.holds(failure.id) })
        }
        // A recovered tool error is not a failed reply (the shared recovered_tool_error fixture).
        let read = toolUse(2, "Read", id: "first")
        let retry = toolUse(4, "Read", id: "second")
        let recovered = [scheduled(state: "daily"), read, toolResult(3, of: read, text: "Failed", error: true),
                         retry, toolResult(5, of: retry, text: "Ready")]
        let patrol = TimelineEntryMeta(id: TimelineEntryID("round:patrol"), classId: .patrolFollowup, eligibility: .movable,
                                       anchor: TimelineAnchor(sourceKind: .transcript, seq: 1, throughSeq: 5))
        var leader = ChatLines(openWork: [], foldSupervision: true, foldBackground: true,
                               timelineEntries: [patrol], phoneProcess: true)
        #expect(phoneRows(leader, recovered, []).flatMap(\.processRecords).count == 1)
        leader.timelineEntries = [patrol, locked]
        #expect(phoneRows(leader, recovered, []).contains { $0.id == recovered[0].id && $0.hidesPrompt })

        // A lock wholly inside a server fold still applies; adjacent ranges do not.
        let fold = Fold(items: 4, tools: 1, thoughts: 0, throughSeq: 5, throughID: "synthetic-5#0", scope: "background", rounds: 2)
        let history = Item(id: "bg:2#0", seq: 2, role: "assistant", kind: .fold, fold: fold)
        locked.anchor = TimelineAnchor(sourceKind: .transcript, seq: 4, throughSeq: 4)
        var builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, timelineEntries: [locked], phoneProcess: true)
        #expect(withoutDays(phoneRows(builder, [history], [])) == [history.id])
        builder.openSupervision.insert(history.id)
        #expect(phoneRows(builder, [history], []).contains { $0.id == history.id + "-loading" })
        locked.anchor = TimelineAnchor(sourceKind: .transcript, seq: 6, throughSeq: 8)
        builder.timelineEntries = [locked]
        #expect(phoneRows(builder, [history], []).flatMap(\.processRecords).map(\.id) == [history.id])
    }

    @Test func phoneHonorsAdoptedTimelineLocksAndMissingEvidence() throws {
        let bucket = UIPlacementTimelineBucket(
            scope: UIPlacementScope("ios:compact"),
            entries: [UIPlacementTimelineEntry(classId: .answeredReceipt, position: .inside),
                      UIPlacementTimelineEntry(classId: .settledDispatch, position: .outside)],
            initialDisclosure: .collapsed, grouping: .adjacent, style: .compact)
        let policy = try #require(UIPlacementTimelinePolicy.resolve(bucket: bucket))
        let entries = [
            TimelineEntryMeta(id: TimelineEntryID("fd:1"), classId: .answeredReceipt, eligibility: .movable,
                              anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID("declined-2"))),
            TimelineEntryMeta(id: TimelineEntryID("fd:2"), classId: .answeredReceipt, eligibility: .lockedOutside,
                              lockReason: .pending, anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID("delegated-2"))),
            TimelineEntryMeta(id: TimelineEntryID("fd:3"), classId: .settledDispatch, eligibility: .movable,
                              anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID("sent-2"))),
            TimelineEntryMeta(id: TimelineEntryID("fd:4"), classId: .protected, eligibility: .lockedOutside,
                              lockReason: .ownerContent, anchor: TimelineAnchor(sourceKind: .feed, itemId: TimelineItemID("relay-2")))
        ]
        let builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, main: true,
                                timelinePolicy: policy, phoneProcess: true)
        let rows = phoneRows(builder, [], receipts(2), entries: entries)
        #expect(rows.flatMap(\.processRecords).map(\.id) == ["feed-declined-2"])
        let direct: [String] = rows.compactMap { if case .feed(let value) = $0.content { value.id } else { nil } }
        #expect(direct == ["delegated-2", "sent-2", "relay-2", "auto-2"])
    }
}

extension ChatBackgroundRoundsTests {
    @Test func phoneOrdinaryChatFoldsOnlySettledConversationReports() throws {
        let relay = relayed()
        let progress = narration(2)
        let items = [relay, progress]
        var builder = ChatLines(openWork: [], foldSupervision: true, foldBackground: false, main: false,
                                timelinePolicy: nil, phoneProcess: true)
        let closed = phoneRows(builder, items, [])
        let head = try #require(closed.first)
        #expect(closed.count == 1)
        guard case .work(_, let steps, false, _, _) = head.content else {
            Issue.record("Expected a work disclosure for the settled report"); return
        }
        #expect(steps.isEmpty && head.processRecords.count == 1)
        let record = try #require(head.processRecords.first)
        #expect(record.backgroundCategory == .conversation)
        builder.openWork.insert(head.id)
        #expect(phoneRows(builder, items, []).contains { $0.id == record.id && $0.processParentID == head.id })
        builder.openSupervision.insert(record.id)
        let details = phoneRows(builder, items, []).filter { $0.inFoldedRound && $0.id != record.id }
        #expect(details.map(\.id) == [relay.id, progress.id])
        builder.openWork.removeAll()
        builder.openSupervision.removeAll()

        let answer = item(3, text: "The final report is ready.")
        #expect(phoneRows(builder, items + [answer], []).contains { $0.id == answer.id })
        builder.active = true
        #expect(phoneRows(builder, items, []).contains { $0.id == relay.id })
        builder.active = false
        builder.activePending = BackgroundFoldPending(toolUseIDs: ["synthetic-ask"])
        #expect(phoneRows(builder, [relay] + askUser(2), []).contains { $0.id == relay.id })
        builder.activePending = nil
        var quoted = relay
        quoted.source = .object(["kind": .string("conversation"), "owner_quoted": .bool(true)])
        #expect(phoneRows(builder, [quoted, progress], []).contains { $0.id == quoted.id })
        builder.timelineEntries = [TimelineEntryMeta(id: TimelineEntryID("tx:1"), classId: .protected,
            eligibility: .lockedOutside, lockReason: .ownerContent,
            anchor: TimelineAnchor(sourceKind: .transcript, seq: 1, throughSeq: 2))]
        #expect(phoneRows(builder, items, []).contains { $0.id == relay.id })
        builder.timelineEntries = []
        builder.phoneProcess = false
        #expect(phoneRows(builder, items, []).map(\.id) == [relay.id, progress.id])
    }
}
