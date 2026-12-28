import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The chat's lines (`ChatLines`) from items, without the chat: one exchange per message, open work lines unfolded,
/// several messages of a finished turn merged, BeautifulUI's runs of tool calls.
@MainActor
struct ChatLinesTests {
    private func item(_ seq: Int, _ kind: ItemKind, role: String = "assistant", text: String? = nil, tool: String? = nil, id: String? = nil) -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: nil, role: role, kind: kind, text: text, toolUseID: id, toolName: tool, toolInput: nil, isError: nil, image: nil)
    }

    private func blocks(_ items: [Item]) -> [ChatBlock] { ChatStore.rebuild(items, settled: nil).blocks }

    /// Each line's kind, short: user / answer / work / step / end / run / error.
    private func kinds(_ lines: [ChatLine]) -> [String] {
        lines.map { line in
            switch line.content {
            case .row(.user): "user"
            case .row(.assistant): "answer"
            case .row: "row"
            case .work: "work"
            case .workStep: "step"
            case .workEnd: "end"
            case .agentOut: "agent"
            case .agents(_, let calls, _, _): "agents\(calls.count)"
            case .toolRun: "run"
            case .apiError: "error"
            default: "other"
            }
        }
    }

    private let oneTurn = [
        { (s: ChatLinesTests) in s.item(1, .text, role: "user", text: "做一下") },
        { (s: ChatLinesTests) in s.item(2, .toolUse, tool: "Bash", id: "a") },
        { (s: ChatLinesTests) in s.item(3, .toolResult, role: "user", text: "ok", id: "a") },
        { (s: ChatLinesTests) in s.item(4, .toolUse, tool: "Read", id: "b") },
        { (s: ChatLinesTests) in s.item(5, .toolResult, role: "user", text: "ok", id: "b") },
        { (s: ChatLinesTests) in s.item(6, .text, text: "做完了") },
    ]

    @Test(arguments: [false, true]) func placeholdersOnlyAppearWithoutAnyContent(loaded: Bool) {
        let empty = ChatLines.placeholder(lines: [], hasTranscript: false, hasPending: false,
                                          hasLiveText: false, loadedOnce: loaded)
        #expect(empty == (loaded ? .empty : .loading))
        for (transcript, pending, live) in [(true, false, false), (false, true, false), (false, false, true)] {
            #expect(ChatLines.placeholder(lines: [], hasTranscript: transcript, hasPending: pending,
                                          hasLiveText: live, loadedOnce: loaded) == .none)
        }
        let feed = FeedItem(id: "card-only", conversation: "example", at: .distantPast, kind: .view, ref: "view_example", body: nil)
        let liveCard = ChatLines.daySections(ChatLines.mergeFeed([], [feed]))
        #expect(!liveCard.isEmpty)
        #expect(ChatLines.placeholder(lines: liveCard, hasTranscript: false, hasPending: false,
                                      hasLiveText: false, loadedOnce: loaded) == .none)
        let message = ChatLines(openWork: []).build(blocks([item(1, .text, role: "user", text: "示例消息")]), live: nil)
        #expect(ChatLines.placeholder(lines: message, hasTranscript: true, hasPending: false,
                                      hasLiveText: false, loadedOnce: loaded) == .none)
    }

    @Test func aMessageItsWorkAndItsAnswer() {
        let lines = ChatLines(openWork: []).build(blocks(oneTurn.map { $0(self) }), live: nil)
        #expect(kinds(lines) == ["user", "work", "answer"])
        #expect(lines[1].id.hasPrefix("w-"))
    }

    @Test func anOpenWorkLineListsItsStepsThenEnds() {
        let closed = ChatLines(openWork: []).build(blocks(oneTurn.map { $0(self) }), live: nil)
        let open = ChatLines(openWork: [closed[1].id]).build(blocks(oneTurn.map { $0(self) }), live: nil)
        #expect(kinds(open) == ["user", "work", "step", "step", "end", "answer"])
        // DEBUG -openAllWork flips every line: the opened one closes.
        #expect(kinds(ChatLines(openWork: [closed[1].id], openAll: true).build(blocks(oneTurn.map { $0(self) }), live: nil))
                == ["user", "work", "answer"])
    }

    @Test func assistantMinimalRepliesAreOffByDefault() {
        #expect(!AssistantReplyPresentation.enabledByDefault)
    }

    @Test func minimalRunningSummaryUpdatesWhenAnotherToolStepArrives() throws {
        let input = Array(oneTurn.dropLast()).map { $0(self) }
        let renderer = ChatLines(openWork: [], minimalReplies: true)
        func header(_ items: [Item]) throws -> WorkLine {
            let lines = renderer.build(blocks(items), live: "1#0")
            let head = try #require(lines.last)
            guard case .work(_, let work, let live, let start, let end) = head.content else {
                throw CocoaError(.coderInvalidValue)
            }
            return WorkLine(items: work, live: live, start: start, end: end, open: false,
                            minimal: true, openTerminal: nil) {}
        }
        let oneStep = try header(Array(input.prefix(3)))
        let twoSteps = try header(input)
        // The equatable header must redraw for a new count even when both states have inspectable work.
        #expect(oneStep != twoSteps)
    }

    @Test func minimalRepliesShowProgressThenTheAnswerWithOneExpandableSummary() throws {
        let narration = item(5, .text, text: "Checking the records")
        let input = [item(1, .text, role: "user", text: "Summarize the sample records"),
                     item(2, .thinking, text: "Compare the two records"),
                     item(3, .toolUse, tool: "Read", id: "a"), item(4, .toolResult, role: "user", text: "Found the record", id: "a"),
                     narration, item(6, .toolUse, tool: "Read", id: "b"), item(7, .toolResult, role: "user", text: "Matches", id: "b")]
        let answer = item(8, .text, text: "The records match.")
        var renderer = ChatLines(openWork: [], minimalReplies: true)
        let live = renderer.build(blocks(input), live: "1#0")
        #expect(kinds(live) == ["user", "work"])
        let head = try #require(live.last)
        let finished = renderer.build(blocks(input + [answer]), live: nil)
        #expect(kinds(finished) == ["user", "answer", "work"])
        #expect(finished.last?.id == head.id)
        #expect(finished[1].holds(answer.id))

        renderer.openWork.insert(head.id)
        let inspected = renderer.build(blocks(input + [answer]), live: nil)
        #expect(kinds(inspected) == ["user", "answer", "work", "step", "step", "step", "step", "end"])
        #expect(inspected.contains { if case .workStep(_, .text(let item), _) = $0.content { item.id == narration.id } else { false } })
    }

    @Test func minimalRepliesKeepAnAttentionReplyVisibleDuringBlockedWork() {
        let turn = oneTurn.map { $0(self) }
        let question = Array(turn.dropLast()) + [item(6, .text, text: "Which date works for you?")]
        let renderer = ChatLines(openWork: [], latestReplyNeedsAttention: true, minimalReplies: true)
        let lines = renderer.build(blocks(question), live: "1#0")
        #expect(kinds(lines) == ["user", "work", "answer"])
        #expect(lines.last?.holds("6#0") == true)
    }

    /// Running subagents stay inside the summary too, and remain inspectable after completion.
    @Test func aRunningSubagentFoldsWithItsWorkLine() {
        let items = [item(1, .text, role: "user", text: "拆给子 Agent"), item(2, .toolUse, tool: "Agent", id: "a"),
                     item(3, .toolUse, tool: "Bash", id: "b"), item(4, .toolResult, role: "user", text: "ok", id: "b")]
        var lines = ChatLines(openWork: [])
        let closed = lines.build(blocks(items), live: "1#0")
        #expect(kinds(closed) == ["user", "work"])
        lines.openWork = [closed[1].id]
        #expect(kinds(lines.build(blocks(items), live: "1#0")) == ["user", "work", "step", "step", "end"])
        let done = blocks(items + [item(5, .toolResult, role: "user", text: "42 passed", id: "a")])
        #expect(kinds(lines.build(done, live: nil)) == ["user", "work", "step", "step", "end"])
        lines.openWork = []
        #expect(kinds(lines.build(done, live: nil)) == ["user", "work"])
    }

    /// Subagents launched one after another share one line, their cards in a grid (#5602); one alone stays a step.
    /// Folded, the running ones of a grid stay out together.
    @Test(arguments: [false, true]) func subagentsLaunchedTogetherShareAGrid(chips: Bool) {
        let items = [item(1, .text, role: "user", text: "并行拆给子 Agent"), item(2, .toolUse, tool: "Agent", id: "a"),
                     item(3, .toolUse, tool: "Agent", id: "b"), item(4, .toolUse, tool: "Task", id: "c"),
                     item(5, .toolUse, tool: "Bash", id: "d"), item(6, .toolUse, tool: "Agent", id: "e")]
        var lines = ChatLines(openWork: [], chipRuns: chips)
        let closed = lines.build(blocks(items), live: nil)
        #expect(kinds(closed) == ["user", "work"])
        lines.openWork = [closed[1].id]
        let open = lines.build(blocks(items), live: nil)
        #expect(kinds(open) == ["user", "work", "agents3", "step", "step", "end"])
        #expect(open[2].id == closed[1].id + "/agents-2#0")
    }

    @Test func beautifulUIFoldsToolCallsInARowIntoOneRun() {
        let b = blocks(oneTurn.map { $0(self) })
        let work = ChatLines(openWork: []).build(b, live: nil)[1].id
        let lines = ChatLines(openWork: [work], chipRuns: true).build(b, live: nil)
        #expect(kinds(lines) == ["user", "work", "run", "end", "answer"])
        // A call that went to the background stays on its own line.
        let apart = ChatLines(openWork: [work], chipRuns: true, foldsIntoRun: { $0.use.toolUseID != "b" }).build(b, live: nil)
        #expect(kinds(apart) == ["user", "work", "step", "step", "end", "answer"])
    }

    /// The first call of an opened run goes to the background (its result says so) and leaves the run for a line of
    /// its own: the rest keep the run's id, so it stays open (#5602: it went on under a new id, closed).
    @Test func aRunKeepsItsIdWhenItsFirstCallGoesToTheBackground() {
        let items = [item(1, .text, role: "user", text: "做一下"), item(2, .toolUse, tool: "Agent", id: "a"),
                     item(3, .toolResult, role: "user", text: "ok", id: "a"), item(4, .toolUse, tool: "Bash", id: "b"),
                     item(5, .toolResult, role: "user", text: "ok", id: "b"), item(6, .toolUse, tool: "Read", id: "c"),
                     item(7, .toolResult, role: "user", text: "ok", id: "c"), item(8, .text, text: "做完了")]
        let b = blocks(items)
        let work = ChatLines(openWork: []).build(b, live: nil)[1].id
        let before = ChatLines(openWork: [work], chipRuns: true).build(b, live: nil)
        guard let run = before.first(where: { if case .toolRun = $0.content { true } else { false } })?.id else {
            Issue.record("no run \(kinds(before))"); return
        }
        let after = ChatLines(openWork: [work], openRuns: [run], chipRuns: true, foldsIntoRun: { $0.use.toolUseID != "a" })
            .build(b, live: nil)
        #expect(kinds(after) == ["user", "work", "step", "run", "step", "step", "end", "answer"]) // a, then the open run
        #expect(after.contains { $0.id == run })
    }

    @Test func aFinishedTurnOfSeveralMessagesReadsMessageByMessage() {
        // The second message was sent while the agent worked (queued), so it joined the same turn: each message still
        // opens its own exchange, the work after it and the answer under it (#2512).
        var queued = item(4, .text, role: "user", text: "再那样")
        queued.queued = true
        let items = [item(1, .text, role: "user", text: "先这样"), item(2, .toolUse, tool: "Bash", id: "a"),
                     item(3, .toolResult, role: "user", text: "ok", id: "a"), queued,
                     item(5, .toolUse, tool: "Read", id: "b"), item(6, .toolResult, role: "user", text: "ok", id: "b"),
                     item(7, .text, text: "都好了")]
        let lines = ChatLines(openWork: []).build(blocks(items), live: nil)
        #expect(kinds(lines) == ["user", "work", "user", "work", "answer"])
        #expect(lines.map(\.id) == ["1#0", "w-1#0", "4#0", "w-4#0", "7#0"])
    }

    @Test(arguments: [false, true])
    func theLatestNarrationFollowsWorkDisclosureWhileTheTurnRuns(chipRuns: Bool) {
        let items = [item(1, .text, role: "user", text: "查一下"), item(2, .toolUse, tool: "Bash", id: "a"),
                     item(3, .toolResult, role: "user", text: "ok", id: "a"), item(4, .text, text: "先看了第一处"),
                     item(5, .toolUse, tool: "Read", id: "b")]
        let b = blocks(items)
        guard case .turn(let t) = b.last else { Issue.record("expected a turn"); return }
        let folded = ChatLines(openWork: [], chipRuns: chipRuns)
        let closed = folded.build(b, live: t.id)
        let workID = "w-1#0"
        #expect(closed.map(\.id) == ["1#0", workID, "4#0"])
        let closedStream = folded.build(b, live: t.id, streaming: true)
        #expect(kinds(closedStream) == ["user", "work"])
        guard case .work(_, let steps, _, _, _) = closedStream[1].content else { Issue.record("expected a work line"); return }
        #expect(steps.map(\.id) == ["2#0", "t-4#0", "5#0"])

        let expanded = ChatLines(openWork: [workID], chipRuns: chipRuns)
        let open = expanded.build(b, live: t.id)
        #expect(kinds(open) == ["user", "work", "step", "step", "step", "end"])
        #expect(open.compactMap { line in
            if case .workStep(_, let step, _) = line.content { return step.id }
            return nil
        } == ["2#0", "t-4#0", "5#0"])
        let streaming = expanded.build(b, live: t.id, streaming: true)
        #expect(streaming.map(\.id) == open.map(\.id), "the previous narration stays in place as new words stream")

        let done = blocks(items + [item(6, .toolResult, role: "user", text: "ok", id: "b"), item(7, .text, text: "Final result")])
        let finished = expanded.build(done, live: nil)
        #expect(finished.map(\.id) == open.map(\.id) + ["7#0"])
        #expect(kinds(finished).last == "answer")
        #expect(folded.build(done, live: nil).map(\.id) == ["1#0", workID, "7#0"])
    }

    @Test(arguments: ["已中断", "Interrupted", "中断しました"]) // i18n-ignore: hub transcript interruption notices
    func interruptedHistoryUsesTheSameNarrationPlacement(interruption: String) {
        let items = [item(1, .text, role: "user", text: "Check the synthetic change"),
                     item(2, .toolUse, tool: "Read", id: "a"), item(3, .toolResult, role: "user", text: "ok", id: "a"),
                     item(4, .text, text: "First check finished"), item(5, .toolUse, tool: "Bash", id: "b")]
        var renderer = ChatLines(openWork: [])
        let history = blocks(items + [notice(6, interruption)])
        let closed = renderer.build(history, live: nil)
        #expect(closed.prefix(3).map(\.id) == ["1#0", "w-1#0", "4#0"])
        renderer.openWork = ["w-1#0"]
        let open = renderer.build(history, live: nil)
        #expect(open.compactMap { line in
            guard case .workStep(_, let step, _) = line.content, step.id != "6#0" else { return nil }
            return step.id
        } == ["2#0", "t-4#0", "5#0"])
        #expect(!open.contains { $0.id == "4#0" })

        // A completed reply remains below its work, including history with a late tool call.
        #expect(kinds(renderer.build(blocks(items), live: nil)) == ["user", "work", "step", "step", "end", "answer"])
        let resumed = blocks(Array(items.dropLast()) + [notice(5, interruption), item(6, .toolUse, tool: "Bash", id: "b")])
        #expect(renderer.build(resumed, live: nil).contains { $0.id == "4#0" })
    }

    @Test(arguments: [false, true])
    func lateToolResultInAnotherExchangeDoesNotUndoInterruption(foldSupervision: Bool) {
        let interrupted = [item(1, .text, role: "user", text: "Check the synthetic change"),
                           item(2, .toolUse, tool: "Agent", id: "a"), item(3, .toolResult, role: "user", text: "ok", id: "a"),
                           item(4, .text, text: "First check finished"), item(5, .toolUse, tool: "Bash", id: "b"),
                           notice(6, "已中断")] // i18n-ignore: hub transcript interruption notice
        let reply = item(9, .toolResult, role: "user", text: "ok", id: "a")
        let newMessage = item(8, .text, role: "user", text: "What is next?")
        let renderer = ChatLines(openWork: ["w-1#0"], foldSupervision: foldSupervision)
        let sameExchange = renderer.build(blocks(interrupted + [reply]), live: nil)
        #expect(sameExchange.contains { $0.id == "4#0" })
        let nextExchange = renderer.build(blocks(interrupted + [newMessage, reply]), live: nil)
        #expect(nextExchange.contains { $0.id == "w-1#0/t-4#0" })
        #expect(!nextExchange.contains { $0.id == "4#0" })
        let firstDelivery = item(7, .toolResult, role: "user", text: "first delivery", id: "a")
        let bothExchanges = renderer.build(blocks(interrupted + [firstDelivery, newMessage, reply]), live: nil)
        #expect(bothExchanges.contains { $0.id == "4#0" })
    }

    /// Every style defaults to folded execution; manual choices survive live updates and completion.
    @Test func aRunningTurnStaysFoldedAndManualExpansionSurvivesCompletion() {
        let running = [item(1, .text, role: "user", text: "查一下"), item(2, .toolUse, tool: "Bash", id: "a"),
                       item(3, .toolResult, role: "user", text: "ok", id: "a"), item(4, .toolUse, tool: "Read", id: "b")]
        let b = blocks(running)
        guard case .turn(let t) = b.last else { Issue.record("expected a turn"); return }
        var lines = ChatLines(openWork: [])
        let live = lines.build(b, live: t.id)
        #expect(kinds(live) == ["user", "work"])
        lines.openWork = [live[1].id]
        #expect(kinds(lines.build(b, live: t.id)) == ["user", "work", "step", "step", "end"])
        let more = blocks(running + [item(5, .toolResult, role: "user", text: "ok", id: "b"), item(6, .toolUse, tool: "Grep", id: "c")])
        #expect(kinds(lines.build(more, live: t.id)) == ["user", "work", "step", "step", "step", "end"])
        let done = blocks(running + [item(5, .toolResult, role: "user", text: "ok", id: "b"), item(6, .toolUse, tool: "Grep", id: "c"),
                                     item(7, .toolResult, role: "user", text: "ok", id: "c"), item(8, .text, text: "查好了")])
        #expect(kinds(lines.build(done, live: nil)) == ["user", "work", "step", "step", "step", "end", "answer"])
        lines.openWork = []
        #expect(kinds(lines.build(done, live: nil)) == ["user", "work", "answer"])
        #expect(kinds(ChatLines(openWork: []).build(done, live: nil)) == ["user", "work", "answer"], "reloaded history defaults to folded")
    }

    /// #9140: the work a background task woke the agent for is an exchange of its own. It opens with the notice and
    /// has its own work line; the answer of the turn before it stays in place while that work runs, streams and ends.
    @Test func aWakeOpensItsOwnWorkLineAndLeavesTheAnswerBeforeIt() {
        var wake = item(4, .notice, role: "system", text: "Forecast check")
        wake.wake = true
        let before = [item(1, .text, role: "user", text: "Will it rain?"),
                      item(2, .toolUse, tool: "Bash", id: "a"),
                      item(3, .text, text: "The forecast check is running.")]
        // Woken, nothing of the new work here yet: a live work line under the notice, under the id it keeps.
        let woken = blocks(before + [wake])
        guard case .turn(let first) = woken.last else { Issue.record("expected a turn"); return }
        #expect(first.id == wake.id && first.users.isEmpty)
        let started = ChatLines(openWork: []).build(woken, live: first.id)
        #expect(kinds(started) == ["user", "work", "answer", "row", "work"])
        #expect(started[2].holds("3#0"))
        guard case .work(let wokenID, let none, let liveNow, _, _) = started[4].content else { Issue.record("expected the woken work line"); return }
        #expect(none.isEmpty && liveNow)

        let items = before + [wake, item(5, .toolUse, tool: "Bash", id: "b")]
        let b = blocks(items)
        guard case .turn(let t) = b.last else { Issue.record("expected a turn"); return }
        let running = ChatLines(openWork: []).build(b, live: t.id)
        #expect(kinds(running) == ["user", "work", "answer", "row", "work"], "the previous answer stays in place")
        #expect(running[2].holds("3#0"))
        let streaming = ChatLines(openWork: []).build(b, live: t.id, streaming: true)
        #expect(kinds(streaming) == ["user", "work", "answer", "row", "work"], "live words belong to the woken exchange, not to the answer before it")
        #expect(streaming[2].holds("3#0"))
        guard case .work(_, let earlier, let earlierLive, _, _) = running[1].content,
              case .work(let id, let work, let live, _, _) = running[4].content else {
            Issue.record("expected two work lines")
            return
        }
        #expect(id == wokenID, "the woken work line keeps its id from before its first step")
        #expect(!earlierLive && live)
        #expect(earlier.map(\.id) == ["2#0"] && work.map(\.id) == ["5#0"])
        // Nothing opens by itself; opened, the woken work shows its own steps only.
        let open = ChatLines(openWork: [id]).build(b, live: t.id, streaming: true)
        #expect(kinds(open) == ["user", "work", "answer", "row", "work", "step", "end"])

        let complete = blocks(items + [item(6, .text, text: "No rain; keep the plan.")])
        let done = ChatLines(openWork: []).build(complete, live: nil)
        #expect(kinds(done) == ["user", "work", "answer", "row", "work", "answer"])
        #expect(done[2].holds("3#0") && done.last?.holds("6#0") == true)
        guard case .work(let doneID, _, _, _, _) = done[4].content else { Issue.record("expected the woken work line"); return }
        #expect(doneID == id)
    }

    @Test func liveNarrationReplacesThePreviousSegmentAndOnlyTheFinalAnswerRemains() {
        let running = [item(1, .text, role: "user", text: "Check the synthetic change"),
                       item(2, .text, text: "First narration"), item(3, .toolUse, tool: "Read", id: "a"),
                       item(4, .toolResult, role: "user", text: "ok", id: "a")]
        var renderer = ChatLines(openWork: [])
        let first = renderer.build(blocks(running), live: "1#0")
        let latest = renderer.build(blocks(running + [item(5, .text, text: "Latest narration")]), live: "1#0")
        #expect(kinds(first) == ["user", "work", "answer"])
        #expect(kinds(latest) == ["user", "work", "answer"])
        #expect(latest.last?.holds("5#0") == true)
        #expect(!latest.contains { $0.holds("2#0") })
        let done = blocks(running + [item(5, .text, text: "Latest narration"),
                                    item(6, .toolUse, tool: "Bash", id: "b"),
                                    item(7, .toolResult, role: "user", text: "ok", id: "b"),
                                    item(8, .text, text: "Final result")])
        let folded = renderer.build(done, live: nil)
        #expect(kinds(folded) == ["user", "work", "answer"])
        #expect(folded.last?.holds("8#0") == true)
        renderer.openWork = [folded[1].id]
        let open = renderer.build(done, live: nil)
        #expect(kinds(open) == ["user", "work", "step", "step", "step", "step", "end", "answer"])
        #expect(open.contains { if case .workStep(_, .text(let i), _) = $0.content { i.text == "First narration" } else { false } })
        #expect(open.contains { if case .workStep(_, .text(let i), _) = $0.content { i.text == "Latest narration" } else { false } })
    }

    @Test func theRunningTurnShowsEachMessage() {
        var queued = item(3, .text, role: "user", text: "b")
        queued.queued = true
        let items = [item(1, .text, role: "user", text: "a"), item(2, .toolUse, tool: "Bash", id: "x"),
                     queued, item(4, .toolUse, tool: "Bash", id: "y")]
        let b = blocks(items)
        guard case .turn(let t) = b.last else { Issue.record("expected a turn"); return }
        #expect(kinds(ChatLines(openWork: []).build(b, live: t.id)).filter { $0 == "user" }.count == 2)
    }

    /// Recaps in a row are one line (newest last in it, the first one's id); a recap with something after it stays.
    @Test func recapsInARowFold() {
        let items = [item(1, .text, role: "user", text: "看一下"), item(2, .text, text: "好了"),
                     item(3, .recap, text: "第一次"), item(4, .recap, text: "第二次"), item(5, .recap, text: "第三次")]
        let lines = ChatLines(openWork: []).build(blocks(items), live: nil)
        guard case .recaps(let id, let recaps)? = lines.last?.content else {
            Issue.record("no merged recaps: \(lines.map(\.id))")
            return
        }
        #expect(recaps.map(\.text) == ["第一次", "第二次", "第三次"])
        #expect(id == "rc-3#0")
        #expect(lines.last?.holds("5#0") == true)

        let apart = [item(1, .recap, text: "一"), item(2, .text, role: "user", text: "在吗"), item(3, .text, text: "在"), item(4, .recap, text: "二")]
        let kept = ChatLines(openWork: []).build(blocks(apart), live: nil)
        #expect(kept.filter { if case .row(.recap) = $0.content { true } else { false } }.count == 2)
        #expect(!kept.contains { if case .recaps = $0.content { true } else { false } })
    }

    /// The newest recap is drawn open as the chat's last line (#1360), in the flow: only while it is the last line and
    /// still pending; the earlier recaps of a folded line stay a chip above it.
    @Test func theOpenRecapIsTheLastLine() {
        let one = ChatLines(openWork: []).build(blocks([item(1, .text, role: "user", text: "看一下"), item(2, .text, text: "好了"),
                                                       item(3, .recap, text: "回顾")]), live: nil)
        let recap = one.last.flatMap { if case .row(.recap(let i)) = $0.content { i } else { nil } }
        let open = ChatLines.openRecap(one, pending: recap)
        #expect(open?.line == one.last?.id)
        #expect(open?.earlier.isEmpty == true)
        #expect(open?.newest.text == "回顾")
        #expect(ChatLines.openRecap(one, pending: nil) == nil, "closed: the one-line marker")

        let three = ChatLines(openWork: []).build(blocks([item(1, .text, role: "user", text: "看一下"), item(2, .text, text: "好了"),
                                                         item(3, .recap, text: "一"), item(4, .recap, text: "二"), item(5, .recap, text: "三")]), live: nil)
        guard case .recaps(_, let items)? = three.last?.content else {
            Issue.record("no merged recaps: \(three.map(\.id))")
            return
        }
        let folded = ChatLines.openRecap(three, pending: items.last)
        #expect(folded?.line == three.last?.id)
        #expect(folded?.earlier.map(\.text) == ["一", "二"])
        #expect(folded?.newest.text == "三")
        #expect(ChatLines.openRecap(three, pending: items.first) == nil, "only the newest one opens")

        // Something after it: no longer the newest thing, it is not open.
        let after = ChatLines(openWork: []).build(blocks([item(1, .recap, text: "回顾"), item(2, .text, role: "user", text: "在吗"),
                                                         item(3, .text, text: "在")]), live: nil)
        let earlier = after.first.flatMap { if case .row(.recap(let i)) = $0.content { i } else { nil } }
        #expect(earlier != nil)
        #expect(ChatLines.openRecap(after, pending: earlier) == nil)
    }

    /// A picture sent with a message to Persona: claude -p writes the message's line with the picture first and the
    /// text after it (an image block, then the text), where a pasted one in an Agents chat comes after the text. The
    /// picture belongs to that message, above its bubble, as it showed while it was being sent: it went to the
    /// exchange before (folded into its work, out of sight).
    @Test func aPictureSentBeforeItsTextStaysWithItsMessage() {
        var photo = item(3, .image, role: "user", id: nil)
        photo.image = ImagePayload(mime: "image/png", data: "iVBORw0KGgo=")
        var text = item(3, .text, role: "user", text: "看看这张")
        text.id = "3#1"
        let items = [item(1, .text, role: "user", text: "早"), item(2, .text, text: "早上好"), photo, text, item(4, .text, text: "是一张截图")]
        let lines = ChatLines(openWork: []).build(blocks(items), live: nil)
        #expect(kinds(lines) == ["user", "answer", "other", "user", "answer"], "\(lines.map(\.id))")
        guard case .userImages(_, let shown)? = lines.first(where: { if case .userImages = $0.content { true } else { false } })?.content else {
            Issue.record("no picture line: \(lines.map(\.id))")
            return
        }
        #expect(shown.map(\.id) == ["3#0"])
    }

    /// The same picture after its text (a pasted image in an Agents chat) shows as it did.
    @Test func aPictureAfterItsTextStaysWithItsMessage() {
        var photo = item(3, .image, role: "user", id: nil)
        photo.image = ImagePayload(mime: "image/png", data: "iVBORw0KGgo=")
        photo.id = "3#1"
        let items = [item(1, .text, role: "user", text: "早"), item(2, .text, text: "早上好"),
                     item(3, .text, role: "user", text: "看看这张"), photo, item(4, .text, text: "是一张截图")]
        #expect(kinds(ChatLines(openWork: []).build(blocks(items), live: nil)) == ["user", "answer", "other", "user", "answer"])
    }

    /// A picture sent to Persona with no text: its line holds the picture alone. It is a message of its own, shown as
    /// a sent picture, not the end of the exchange before it.
    @Test func aPictureSentAloneIsAMessageOfItsOwn() {
        var photo = item(3, .image, role: "user", id: nil)
        photo.image = ImagePayload(mime: "image/png", data: "iVBORw0KGgo=")
        let items = [item(1, .text, role: "user", text: "早"), item(2, .text, text: "早上好"), photo, item(4, .text, text: "是一张截图")]
        let lines = ChatLines(openWork: []).build(blocks(items), live: nil)
        #expect(kinds(lines) == ["user", "answer", "other", "answer"], "\(lines.map(\.id))")
    }

    // MARK: Compactions (a divider, `Item.compact`)

    private func notice(_ seq: Int, _ text: String) -> Item { item(seq, .notice, role: "system", text: text) }

    private func compactRows(_ lines: [ChatLine]) -> [Item] {
        lines.compactMap { if case .row(.notice(let i)) = $0.content, i.compact != nil { i } else { nil } }
    }

    /// Compacted while idle, after a finished turn: one divider, no work line of notices to open (the user's screenshot:
    /// 「上下文已压缩」「已从压缩的上下文继续」 and the idle note in a 「收起 3 步」 work line).
    @Test func anIdleCompactionIsOneDivider() {
        let items = [item(1, .text, role: "user", text: "看一下"), item(2, .text, text: "看完了"),
                     notice(3, ChatStore.compactedText), notice(4, ChatStore.continuedText),
                     notice(5, "Compacted while idle, before the prompt cache expired · turn off with \"idleCompaction\": false in settings.json")]
        let lines = ChatLines(openWork: []).build(blocks(items), live: nil)
        #expect(kinds(lines) == ["user", "answer", "row"], "\(lines.map(\.id))")
        let c = compactRows(lines)
        #expect(c.count == 1)
        #expect(c.first?.compact?.trigger == "idle")
        #expect(c.first?.compact?.source == "空闲时")
        #expect(c.first?.compact?.notes?.count == 3)
    }

    /// /compact: the hub's trigger kept, the summary folded in, a divider after the command.
    @Test func aManualCompactionIsADividerAfterTheCommand() {
        var boundary = notice(2, ChatStore.compactedText)
        boundary.compact = Compaction(trigger: "manual", preTokens: 151_467)
        let items = [item(1, .text, role: "user", text: "/compact"), boundary, notice(3, ChatStore.continuedText)]
        let lines = ChatLines(openWork: []).build(blocks(items), live: nil)
        #expect(kinds(lines) == ["user", "row"], "\(lines.map(\.id))")
        #expect(compactRows(lines).first?.compact?.source == "手动")
        #expect(compactRows(lines).first?.compact?.notes == [ChatStore.compactedText, ChatStore.continuedText])
    }

    /// Compacted in the middle of work: it stays in the work line, as one step (not two notices).
    @Test func aCompactionMidTurnIsOneStepOfItsWork() {
        let items = [item(1, .text, role: "user", text: "做"), item(2, .toolUse, tool: "Bash", id: "a"), item(3, .toolResult, role: "user", text: "ok", id: "a"),
                     notice(4, ChatStore.compactedText), notice(5, ChatStore.continuedText),
                     item(6, .toolUse, tool: "Read", id: "b"), item(7, .toolResult, role: "user", text: "ok", id: "b"), item(8, .text, text: "好了")]
        let lines = ChatLines(openWork: []).build(blocks(items), live: nil)
        #expect(kinds(lines) == ["user", "work", "answer"])
        guard case .work(_, let work, _, _, _)? = lines.first(where: { if case .work = $0.content { true } else { false } })?.content else {
            Issue.record("no work line")
            return
        }
        #expect(work.filter(ChatLines.isCompaction).count == 1)
    }

    /// The summary without its boundary (on an older page) is a divider by itself; Codex's lone notice too.
    @Test func aSummaryAloneOrACodexNoticeIsADivider() {
        let alone = ChatLines(openWork: []).build(blocks([notice(1, ChatStore.continuedText), item(2, .text, role: "user", text: "继续")]), live: nil)
        #expect(compactRows(alone).count == 1)
        let codex = ChatLines(openWork: []).build(blocks([item(1, .text, role: "user", text: "a"), item(2, .text, text: "b"), notice(3, ChatStore.compactedText)]), live: nil)
        #expect(compactRows(codex).count == 1)
    }

    /// The same after a turn that did work: the divider comes after the answer, not hidden in its folded work line
    /// (the Persona chat showed nothing of the compaction).
    @Test func anIdleCompactionAfterWorkIsAfterTheAnswer() {
        let items = [item(1, .text, role: "user", text: "看一下"), item(2, .toolUse, tool: "Bash", id: "a"), item(3, .toolResult, role: "user", text: "ok", id: "a"),
                     item(4, .text, text: "看完了"), notice(5, ChatStore.compactedText), notice(6, ChatStore.continuedText)]
        let lines = ChatLines(openWork: []).build(blocks(items), live: nil)
        #expect(kinds(lines) == ["user", "work", "answer", "row"], "\(lines.map(\.id))")
        guard case .work(_, let work, _, _, _)? = lines.first(where: { if case .work = $0.content { true } else { false } })?.content else { return }
        #expect(!work.contains(where: ChatLines.isCompaction))
    }

    @Test(arguments: [false, true])
    func compactionAfterLatestNarrationStillFoldsWhenToolsFollowIt(active: Bool) {
        var boundary = notice(5, ChatStore.compactedText)
        boundary.compact = Compaction(trigger: "auto", preTokens: 167_000)
        var failed = item(7, .toolResult, role: "user", text: "Synthetic failure", id: "b")
        failed.isError = true
        let items = [item(1, .text, role: "user", text: "Check the synthetic change"),
                     item(2, .toolUse, tool: "Read", id: "a"), item(3, .toolResult, role: "user", text: "ok", id: "a"),
                     item(4, .text, text: "Latest narration"), boundary,
                     item(6, .toolUse, tool: "Bash", id: "b"), failed]
        let b = blocks(items)
        var renderer = ChatLines(openWork: [])
        let live = active ? "1#0" : nil
        let closed = renderer.build(b, live: live)
        #expect(kinds(closed) == ["user", "work", "answer"])
        #expect(compactRows(closed).isEmpty)
        #expect(closed.last?.holds("4#0") == true)
        guard case .work(let id, let work, _, _, _) = closed[1].content else { Issue.record("Missing work summary"); return }
        #expect(work.filter(ChatLines.isCompaction).count == 1)
        renderer.openWork = [id]
        let open = kinds(renderer.build(b, live: live))
        #expect(open == (active ? ["user", "work", "step", "step", "step", "step", "end"]
                                : ["user", "work", "step", "step", "step", "end", "answer"]))
    }

    /// A message that failed to send sits before the first message sent after it, not under everything (#6023); one with
    /// nothing after it, one without a time and one still on its way stay at the end, in the order they were written.
    @Test func aFailedMessageSitsWhereItWasWritten() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        func at(_ seq: Int, _ kind: ItemKind, role: String, text: String, _ s: TimeInterval, client: String? = nil) -> Item {
            var i = item(seq, kind, role: role, text: text)
            i.ts = t0.addingTimeInterval(s)
            i.clientMsgID = client
            return i
        }
        let lines = ChatLines(openWork: []).build(blocks([
            at(1, .text, role: "user", text: "first", 0), at(2, .text, role: "assistant", text: "done", 1),
            at(3, .text, role: "user", text: "second", 300), at(4, .text, role: "assistant", text: "done again", 301),
        ]), live: nil)
        let failed = PendingMessage(text: "lost", images: [], state: .failed, createdAt: t0.addingTimeInterval(50))
        let newest = PendingMessage(text: "last", images: [], state: .failed, createdAt: t0.addingTimeInterval(900))
        let untimed = PendingMessage(text: "old outbox", images: [], state: .failed, createdAt: nil)
        let waiting = PendingMessage(text: "offline", images: [], state: .waiting, createdAt: t0.addingTimeInterval(60))
        let placed = ChatLines.placeFailed(lines, [newest, failed, waiting, untimed])
        #expect(placed.before == ["3#0": [failed]])
        #expect(placed.rest == [untimed, waiting, newest]) // the order they were written, an untimed one first
        // Nothing failed: everything stays at the end.
        #expect(ChatLines.placeFailed(lines, [waiting]).rest == [waiting])
        // Two failed before the same message, oldest first.
        let earlier = PendingMessage(text: "lost too", images: [], state: .failed, createdAt: t0.addingTimeInterval(40))
        #expect(ChatLines.placeFailed(lines, [failed, earlier]).before == ["3#0": [earlier, failed]])
        // A message typed on the computer within two minutes after it (the clocks may differ): it stays below.
        let close = PendingMessage(text: "close", images: [], state: .failed, createdAt: t0.addingTimeInterval(250))
        #expect(ChatLines.placeFailed(lines, [close]).rest == [close])
    }

    /// While the list is frozen (the user reads history) the unsent messages stay where they were drawn when the freeze
    /// began (#1243): a failed one before its line, not at the newest end where every one used to go (it showed up under
    /// the newest messages while the list was pulled, and went back on release). One resent from there (a new id) stays
    /// there; one that failed during the freeze, or whose line is not drawn now, waits at the end.
    @Test func aFrozenListKeepsFailedMessagesInPlace() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        func at(_ seq: Int, role: String, text: String, _ s: TimeInterval) -> Item {
            var i = item(seq, .text, role: role, text: text)
            i.ts = t0.addingTimeInterval(s)
            return i
        }
        let lines = ChatLines(openWork: []).build(blocks([
            at(1, role: "user", text: "first", 0), at(2, role: "assistant", text: "done", 1),
            at(3, role: "user", text: "second", 300), at(4, role: "assistant", text: "done again", 301),
        ]), live: nil)
        let failed = PendingMessage(text: "lost", images: [], state: .failed, createdAt: t0.addingTimeInterval(50))
        let sending = PendingMessage(text: "on its way", images: [], state: .sending, createdAt: t0.addingTimeInterval(900))
        // As the freeze began: the failed one before the next message, the other at the end.
        let at = ChatLines.failedLines(ChatLines.placeFailed(lines, [failed, sending]).before)
        #expect(at == [ChatLines.frozenKey(failed): "3#0"])
        let frozen = ChatLines.placeFrozen(lines, [sending, failed], at: at)
        #expect(frozen.before == ["3#0": [failed]])
        #expect(frozen.rest == [sending])
        // Resent from where it sat: a new id, the same place.
        var resent = failed
        resent.id = UUID()
        resent.state = .sending
        #expect(ChatLines.placeFrozen(lines, [resent], at: at).before == ["3#0": [resent]])
        // The other one failed while the list was frozen: it waits where it was drawn, at the end.
        var nowFailed = sending
        nowFailed.state = .failed
        #expect(ChatLines.placeFrozen(lines, [failed, nowFailed], at: at).rest == [nowFailed])
        // Its line is not drawn now (a page that went away): at the end rather than nowhere.
        #expect(ChatLines.placeFrozen(Array(lines.prefix(2)), [failed], at: at).rest == [failed])
        // Nothing failed when it froze: all at the end, in the order they were written.
        #expect(ChatLines.placeFrozen(lines, [sending, failed], at: [:]).rest == [failed, sending])
    }

    /// A message this phone sent before the failed one but the agent took in later (queued): its copy is written then,
    /// yet it was written first, and the phone's own time says so.
    @Test func aQueuedMessageSentEarlierStaysAbove() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let queued = UUID()
        var b = item(3, .text, role: "user", text: "sent first")
        b.ts = t0.addingTimeInterval(400) // the agent took it in minutes later
        b.clientMsgID = queued.uuidString.lowercased()
        var a = item(1, .text, role: "user", text: "before")
        a.ts = t0
        let lines = ChatLines(openWork: []).build(blocks([a, b]), live: nil)
        let failed = PendingMessage(text: "lost", images: [], state: .failed, createdAt: t0.addingTimeInterval(50))
        #expect(ChatLines.placeFailed(lines, [failed]).before == ["3#0": [failed]]) // without the phone's time
        let placed = ChatLines.placeFailed(lines, [failed], writtenAt: [queued.uuidString: t0.addingTimeInterval(45)])
        #expect(placed.before.isEmpty && placed.rest == [failed])
    }

    /// The next day's header and a later feed card stop it too; photos the user sent count as a message.
    @Test func aFailedMessageStopsAtTheNextDayAndPhotos() {
        let day1 = Date(timeIntervalSince1970: 1_800_000_000)
        var u1 = item(1, .text, role: "user", text: "evening")
        u1.ts = day1
        var photo = item(5, .image, role: "user")
        photo.ts = day1.addingTimeInterval(86400 * 2)
        let day2 = Calendar.current.startOfDay(for: day1.addingTimeInterval(86400))
        let lines = [ChatLine.row(.user(u1)), ChatLine.day(day2), ChatLine.userImages(id: "imgs", items: [photo])]
        let late = PendingMessage(text: "late", images: [], state: .failed, createdAt: day1.addingTimeInterval(60))
        #expect(ChatLines.placeFailed(lines, [late]).before == [lines[1].id: [late]])
        let next = PendingMessage(text: "next day", images: [], state: .failed, createdAt: day2.addingTimeInterval(3600))
        #expect(ChatLines.placeFailed(lines, [next]).before == ["imgs": [next]])
    }

    // MARK: Permission mode change lines (#10297)

    private func sent(_ seq: Int, at: Date, role: String = "user") -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: at, role: role, kind: .text, text: role == "user" ? "问题\(seq)" : "回答\(seq)",
             toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
    }

    private func modeChange(_ at: Date, _ kind: String = "set", to: String = "acceptEdits", applied: String? = "now",
                            reason: String? = nil, from: String? = "default", who: String? = "Phone") -> APIClient.ModeChange {
        APIClient.ModeChange(kind: kind, from: from, to: to, applied: applied, actorKind: who == nil ? "hub" : "device",
                             deviceName: who, reason: reason, at: at)
    }

    private func modeIDs(_ lines: [ChatLine]) -> [String] {
        lines.map { line in if case .modeChange = line.content { "mode" } else { line.id } }
    }

    @Test func modeChangesGoAtTheEndOfTheExchangeTheyHappenedIn() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let lines = ChatLines(openWork: []).build(blocks([sent(1, at: t0), sent(2, at: t0.addingTimeInterval(60), role: "assistant"),
                                                          sent(3, at: t0.addingTimeInterval(600)), sent(4, at: t0.addingTimeInterval(660), role: "assistant")]), live: nil)
        let merged = ChatLines.mergeModeChanges(lines, [modeChange(t0.addingTimeInterval(120)), modeChange(t0.addingTimeInterval(900), to: "plan"),
                                                        modeChange(t0.addingTimeInterval(-60), to: "auto")])
        // before the first message, after the first exchange (never between its message and answer), after the last.
        // Built a part at a time: one chained sum of five arrays is more than Xcode 26.3's type checker takes (#10519).
        var expected: [String] = ["mode"]
        expected += modeIDs(Array(lines.prefix(2)))
        expected.append("mode")
        expected += modeIDs(Array(lines.dropFirst(2)))
        expected.append("mode")
        #expect(modeIDs(merged) == expected)
        #expect(Set(merged.map(\.id)).count == merged.count)
        // the last line Retry and the error cards ask about is not a mode change
        #expect(ChatLines.lastOfChat(merged)?.id == lines.last?.id)
        // older history still to load: a change from before the first loaded item waits for it
        let held = ChatLines.mergeModeChanges(lines, [modeChange(t0.addingTimeInterval(-60))], earliest: t0)
        #expect(held.map(\.id) == lines.map(\.id))
        // nothing to place them by: an empty chat keeps its placeholder
        #expect(ChatLines.mergeModeChanges([], [modeChange(t0)]).isEmpty)
    }

    @Test func modeChangeIDsSurviveTheListGrowingOrLosingItsOldest() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let lines = ChatLines(openWork: []).build(blocks([sent(1, at: t0)]), live: nil)
        let twice = [modeChange(t0.addingTimeInterval(5)), modeChange(t0.addingTimeInterval(5)), modeChange(t0.addingTimeInterval(9))]
        let before = ChatLines.mergeModeChanges(lines, twice).map(\.id)
        let after = ChatLines.mergeModeChanges(lines, Array(twice.dropFirst())).map(\.id)
        #expect(Set(before).count == before.count)
        #expect(after.last == before.last)
    }

    /// Tests run in zh-Hans: the modes in 「」, a restart's outcome with why, no colon without one.
    @Test func modeChangeWords() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let auto = SessionModes.modeLabel("acceptEdits") ?? "", all = SessionModes.modeLabel("bypassPermissions") ?? ""
        let start = SessionModes.modeLabel("default") ?? ""
        #expect(ModeChangeWords.label(modeChange(t0), session: nil) == "Phone 把权限模式从「\(start)」改成了「\(auto)」")
        #expect(ModeChangeWords.label(modeChange(t0, from: nil), session: nil) == "Phone 把权限模式改成了「\(auto)」")
        #expect(ModeChangeWords.label(modeChange(t0, to: "bypassPermissions", applied: "restart"), session: nil)
                == "Phone 选了「\(all)」，这一轮结束后会重启会话再切过去")
        // A name ending in a Latin letter or a digit keeps a space before the Chinese; a Chinese one runs straight on.
        #expect(ModeChangeWords.label(modeChange(t0, who: nil), session: nil).hasPrefix("Persona 服务器把权限模式"))
        #expect(ModeChangeWords.label(modeChange(t0, who: ""), session: nil).hasPrefix("某台设备把权限模式"))
        #expect(ModeChangeWords.label(modeChange(t0, who: "MacBook"), session: nil).hasPrefix("MacBook 把权限模式"))
        #expect(ModeChangeWords.label(modeChange(t0, who: "iPhone 15"), session: nil).hasPrefix("iPhone 15 把权限模式"))
        #expect(ModeChangeWords.spacedBeforeChinese("MacBook", language: "en") == "MacBook", "English words its own spacing")
        #expect(ModeChangeWords.spacedBeforeChinese("MacBook", language: "ja") == "MacBook", "so does Japanese")
        func outcome(_ kind: String, _ reason: String?) -> String {
            ModeChangeWords.label(modeChange(t0, kind, to: "bypassPermissions", applied: nil, reason: reason, from: nil), session: nil)
        }
        #expect(outcome("restart_done", nil) == "已重启，切到了「\(all)」")
        #expect(outcome("restart_done", "already_in") == "已经是「\(all)」了，不用重启")
        #expect(outcome("restart_dropped", "process_replaced") == "已取消，不会重启到「\(all)」：会话换了进程")
        #expect(outcome("restart_dropped", "process_exited") == "已取消，不会重启到「\(all)」：原进程已经退出")
        #expect(outcome("restart_dropped", "replaced") == "已取消，不会重启到「\(all)」：被另一次切换取代")
        // the mode it runs in picked again (#11089): called off, not replaced
        #expect(outcome("restart_dropped", "cancelled") == "已取消，不会重启到「\(all)」：会话保持当前模式")
        // a code this app does not know yet (a newer node): the plain line
        #expect(outcome("restart_dropped", "some_later_code") == "已取消，不会重启到「\(all)」")
        #expect(outcome("restart_failed", "start_failed") == "没能重启到「\(all)」：新进程没起来，会话按原来的模式继续")
        #expect(outcome("restart_failed", nil) == "没能重启到「\(all)」")
        #expect(outcome("restart_dropped", "claude 4101, the process it was picked for, has exited") == "已取消，不会重启到「\(all)」")
    }

    @Test func loadedFromSkipsZeroDatesAndReturnsOldestMeaningfulTimestamp() {
        let zero = JSON.parseDate("0001-01-01T00:00:00Z")
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let t1 = t0.addingTimeInterval(300)
        let items = [
            Item(id: "1#0", seq: 1, ts: nil, role: "user", kind: .text, text: "No date", toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil),
            Item(id: "2#0", seq: 2, ts: zero, role: "assistant", kind: .text, text: "Zero date", toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil),
            sent(3, at: t0),
            sent(4, at: t1, role: "assistant"),
        ]
        #expect(ChatLines.loadedFrom([]) == nil)
        #expect(ChatLines.loadedFrom(items.prefix(2)) == nil)
        #expect(ChatLines.loadedFrom(items) == t0)
    }

    @Test func mergeFeedClipsHistoricalCardsBeforeEarliestWhenHasMore() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let lines = ChatLines(openWork: []).build(blocks([
            sent(10, at: t0),
            sent(11, at: t0.addingTimeInterval(60), role: "assistant"),
            sent(12, at: t0.addingTimeInterval(600)),
            sent(13, at: t0.addingTimeInterval(660), role: "assistant"),
        ]), live: nil)
        let olderCard = FeedItem(id: "yesterday-task", conversation: "c1", at: t0.addingTimeInterval(-3600), kind: .task, ref: "t-old", body: nil)
        let boundaryCard = FeedItem(id: "boundary-task", conversation: "c1", at: t0, kind: .task, ref: "t-boundary", body: nil)
        let midCard = FeedItem(id: "today-task", conversation: "c1", at: t0.addingTimeInterval(120), kind: .task, ref: "t-mid", body: nil)
        let latestCard = FeedItem(id: "latest-task", conversation: "c1", at: t0.addingTimeInterval(720), kind: .task, ref: "t-new", body: nil)
        let feed = [olderCard, boundaryCard, midCard, latestCard]

        // Partial window (hasMore == true): historical cards before earliest loaded item stay out of the timeline.
        let clipped = ChatLines.mergeFeed(lines, feed, earliest: t0)
        #expect(!clipped.contains { $0.id == "feed-yesterday-task" })
        #expect(clipped.map(\.id) == ["10#0", "11#0", "feed-boundary-task", "feed-today-task", "12#0", "13#0", "feed-latest-task"])

        // Full history loaded (earliest == nil) or empty transcript retains all cards.
        let full = ChatLines.mergeFeed(lines, feed, earliest: nil)
        #expect(full.contains { $0.id == "feed-yesterday-task" })
        let emptyTranscript = ChatLines.mergeFeed([], feed, earliest: nil)
        #expect(emptyTranscript.map(\.id) == ["feed-yesterday-task", "feed-boundary-task", "feed-today-task", "feed-latest-task"])
    }

    @Test func feedWindowHoldsUnanchoredFeedDuringColdLoadAndReloadUntilAnchoredOrEmptyLoaded() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let anchoredItems = [
            sent(100, at: t0),
            sent(101, at: t0.addingTimeInterval(60), role: "assistant"),
        ]
        let undatedItems = [
            Item(id: "100#0", seq: 100, ts: nil, role: "user", kind: .text, text: "Undated", toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil),
        ]
        let historicalCards = [
            FeedItem(id: "old-task", conversation: "main", at: t0.addingTimeInterval(-3600), kind: .task, ref: "t-old", body: nil),
            FeedItem(id: "old-routed", conversation: "main", at: t0.addingTimeInterval(-1800), kind: .routed, ref: "a-old", body: nil),
            FeedItem(id: "current-task", conversation: "main", at: t0.addingTimeInterval(30), kind: .task, ref: "t-now", body: nil),
        ]

        // Cold load (!loadedOnce && items.isEmpty): withhold unanchored historical feed so the loading skeleton stays visible.
        let cold = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: false,
            hasMore: false,
            reloadingHistory: false,
            items: []
        )
        #expect(cold == ChatLines.FeedWindow(holdUnanchored: true, earliest: nil))
        let coldLines = ChatLines.mergeFeed([], cold.holdUnanchored ? [] : historicalCards, earliest: cold.earliest)
        #expect(coldLines.isEmpty)
        #expect(ChatLines.placeholder(lines: coldLines, hasTranscript: false, hasPending: false, hasLiveText: false, loadedOnce: false) == .loading)

        // Non-destructive reload without an anchor (empty or undated items) also holds unanchored feed.
        let reloadingEmpty = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: true,
            hasMore: false,
            reloadingHistory: true,
            items: []
        )
        #expect(reloadingEmpty == ChatLines.FeedWindow(holdUnanchored: true, earliest: nil))
        let reloadingUndated = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: true,
            hasMore: true,
            reloadingHistory: true,
            items: undatedItems
        )
        #expect(reloadingUndated == ChatLines.FeedWindow(holdUnanchored: true, earliest: nil))

        // Partial window (hasMore == true) without meaningful timestamps holds feed instead of degenerating earliest to nil.
        let partialUndated = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: true,
            hasMore: true,
            reloadingHistory: false,
            items: undatedItems
        )
        #expect(partialUndated == ChatLines.FeedWindow(holdUnanchored: true, earliest: nil))

        // Non-destructive reload with anchored partial items keeps the current window anchored at t0 (no flash, no flood).
        let reloadingAnchored = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: true,
            hasMore: true,
            reloadingHistory: true,
            items: anchoredItems
        )
        #expect(reloadingAnchored == ChatLines.FeedWindow(holdUnanchored: false, earliest: t0))

        // Once the first partial page lands, only cards >= t0 interleave into timeline and background activity.
        let loadedPartial = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: true,
            hasMore: true,
            reloadingHistory: false,
            items: anchoredItems
        )
        #expect(loadedPartial == ChatLines.FeedWindow(holdUnanchored: false, earliest: t0))
        let transcriptLines = ChatLines(openWork: []).build(blocks(anchoredItems), live: nil)
        let merged = ChatLines.mergeFeed(transcriptLines, loadedPartial.holdUnanchored ? [] : historicalCards, earliest: loadedPartial.earliest)
        #expect(!merged.contains { $0.id == "feed-old-task" })
        #expect(!merged.contains { $0.id == "feed-old-routed" })
        #expect(merged.contains { $0.id == "feed-current-task" })
        let activity = ChatLines.mergeActivityFeed([], loadedPartial.holdUnanchored ? [] : historicalCards, earliest: loadedPartial.earliest)
        #expect(activity.map(\.id) == ["feed-current-task"])

        // Genuinely empty loaded conversation (loadedOnce == true, !hasMore, !reloadingHistory) does not swallow normal feed.
        let loadedEmpty = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: true,
            hasMore: false,
            reloadingHistory: false,
            items: []
        )
        #expect(loadedEmpty == ChatLines.FeedWindow(holdUnanchored: false, earliest: nil))
        let emptyMerged = ChatLines.mergeFeed([], loadedEmpty.holdUnanchored ? [] : historicalCards, earliest: loadedEmpty.earliest)
        #expect(emptyMerged.map(\.id) == ["feed-old-task", "feed-old-routed", "feed-current-task"])

        // Historical branch inspection and non-assistant dev chats never hold branch/dev feed.
        #expect(ChatLines.feedWindow(assistant: true, viewingBranchHistory: true, loadedOnce: false, hasMore: true, reloadingHistory: true, items: [])
            == ChatLines.FeedWindow(holdUnanchored: false, earliest: nil))
        #expect(ChatLines.feedWindow(assistant: false, viewingBranchHistory: false, loadedOnce: false, hasMore: true, reloadingHistory: true, items: [])
            == ChatLines.FeedWindow(holdUnanchored: false, earliest: nil))
    }

    @Test func feedWindowWithholdsUnanchoredInitialLoadAndSettlesOfflineOrFallback() {
        let dayStart = Date(timeIntervalSince1970: 1_800_000_000)
        let yesterday = dayStart.addingTimeInterval(-7200)
        let morning = dayStart.addingTimeInterval(8 * 3600)
        let yesterdayItems = [
            sent(10, at: yesterday),
            sent(11, at: yesterday.addingTimeInterval(60), role: "assistant"),
        ]
        let morningTailItems = [
            sent(90, at: morning),
            sent(91, at: morning.addingTimeInterval(60), role: "assistant"),
        ]
        let fullDayItems = [
            sent(20, at: dayStart.addingTimeInterval(60)),
            sent(21, at: dayStart.addingTimeInterval(120), role: "assistant"),
        ]
        let todayCard = FeedItem(id: "today-card", conversation: "main", at: dayStart, kind: .today, ref: "2027-01-15", body: nil)
        let morningTask = FeedItem(id: "morning-task", conversation: "main", at: morning.addingTimeInterval(30), kind: .task, ref: "t1", body: nil)
        let feed = [todayCard, morningTask]

        // While the initial authoritative read is in flight, stale disk cache (both hasMore false/true) and
        // unanchored incremental pushes withhold TodayCard so it cannot flash before the anchored tail commits.
        for cachedHasMore in [false, true] {
            let cachedWindow = ChatLines.feedWindow(
                assistant: true,
                viewingBranchHistory: false,
                loadedOnce: false,
                hasMore: cachedHasMore,
                reloadingHistory: false,
                items: yesterdayItems,
                anchored: false,
                settledUnanchored: false
            )
            #expect(cachedWindow == ChatLines.FeedWindow(holdUnanchored: true, earliest: nil))
        }

        let unanchoredPush = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: false,
            hasMore: false,
            reloadingHistory: false,
            items: [sent(99, at: morning.addingTimeInterval(3600))],
            anchored: false,
            settledUnanchored: false
        )
        #expect(unanchoredPush == ChatLines.FeedWindow(holdUnanchored: true, earliest: nil))

        // When offline or /items retries are exhausted, cached windows release feed cards clipped to the cached tail.
        let offlineCachedPartial = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: false,
            hasMore: true,
            reloadingHistory: false,
            earliestTimestamp: yesterday,
            anchored: false,
            settledUnanchored: true
        )
        #expect(offlineCachedPartial == ChatLines.FeedWindow(holdUnanchored: false, earliest: yesterday))

        let offlineCachedFull = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: false,
            hasMore: false,
            reloadingHistory: false,
            earliestTimestamp: yesterday,
            anchored: false,
            settledUnanchored: true
        )
        #expect(offlineCachedFull == ChatLines.FeedWindow(holdUnanchored: false, earliest: nil))

        // Offline/failed without cache still releases available feed cards so the screen is not stuck on skeleton.
        let offlineEmpty = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: false,
            hasMore: false,
            reloadingHistory: false,
            earliestTimestamp: nil,
            anchored: false,
            settledUnanchored: true
        )
        #expect(offlineEmpty == ChatLines.FeedWindow(holdUnanchored: false, earliest: nil))
        let offlineLines = ChatLines.mergeFeed([], feed, earliest: offlineEmpty.earliest)
        #expect(offlineLines.map(\.id) == ["feed-today-card", "feed-morning-task"])
        #expect(ChatLines.placeholder(lines: offlineLines, hasTranscript: false, hasPending: false, hasLiveText: false, loadedOnce: false) == .none)

        // Settled degraded fallback with a morning tail clips TodayCard cleanly while showing current-window cards.
        let settledFallback = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: false,
            hasMore: true,
            reloadingHistory: false,
            earliestTimestamp: morning,
            anchored: false,
            settledUnanchored: true
        )
        #expect(settledFallback == ChatLines.FeedWindow(holdUnanchored: false, earliest: morning))
        let tailLines = ChatLines(openWork: []).build(blocks(morningTailItems), live: nil)
        let mergedFallback = ChatLines.mergeFeed(tailLines, feed, earliest: settledFallback.earliest)
        #expect(!mergedFallback.contains { $0.id == "feed-today-card" })
        #expect(mergedFallback.contains { $0.id == "feed-morning-task" })

        // Settled empty or undated degraded/offline windows with hasMore == true still release available feed cards
        // instead of permanently hiding all feed.
        let settledEmptyFallback = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: false,
            hasMore: true,
            reloadingHistory: false,
            earliestTimestamp: nil,
            anchored: false,
            settledUnanchored: true
        )
        #expect(settledEmptyFallback == ChatLines.FeedWindow(holdUnanchored: false, earliest: nil))

        let undatedItems = [
            Item(id: "50#0", seq: 50, ts: nil, role: "user", kind: .text, text: "Undated", toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil),
        ]
        let settledUndatedPartial = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: false,
            hasMore: true,
            reloadingHistory: false,
            items: undatedItems,
            anchored: false,
            settledUnanchored: true
        )
        #expect(settledUndatedPartial == ChatLines.FeedWindow(holdUnanchored: false, earliest: nil))

        // Anchored partial tail clips TodayCard cleanly; full anchored history and empty anchored chats show it.
        let anchoredPartial = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: true,
            hasMore: true,
            reloadingHistory: false,
            items: morningTailItems,
            anchored: true
        )
        #expect(anchoredPartial == ChatLines.FeedWindow(holdUnanchored: false, earliest: morning))

        let anchoredFull = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: true,
            hasMore: false,
            reloadingHistory: false,
            items: fullDayItems,
            anchored: true
        )
        #expect(anchoredFull == ChatLines.FeedWindow(holdUnanchored: false, earliest: nil))
        let fullLines = ChatLines(openWork: []).build(blocks(fullDayItems), live: nil)
        #expect(ChatLines.mergeFeed(fullLines, feed, earliest: anchoredFull.earliest).first?.id == "feed-today-card")

        let anchoredEmpty = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: true,
            hasMore: false,
            reloadingHistory: false,
            items: [],
            anchored: true
        )
        #expect(anchoredEmpty == ChatLines.FeedWindow(holdUnanchored: false, earliest: nil))
        #expect(ChatLines.mergeFeed([], feed, earliest: anchoredEmpty.earliest).first?.id == "feed-today-card")

        // Non-destructive reload on an already-anchored chat preserves visible TodayCard without flicker.
        let reloadingFull = ChatLines.feedWindow(
            assistant: true,
            viewingBranchHistory: false,
            loadedOnce: true,
            hasMore: false,
            reloadingHistory: true,
            items: fullDayItems,
            anchored: true
        )
        #expect(reloadingFull == ChatLines.FeedWindow(holdUnanchored: false, earliest: nil))
    }

    @Test func stackRowsFlattensPendingUndeliveredAndLinesInNewestFirstOrder() {
        let t0 = Date(timeIntervalSince1970: 1_700_000_000)
        let lines = ChatLines(openWork: []).build(blocks([
            Item(id: "1#0", seq: 1, ts: t0, role: "user", kind: .text, text: "First prompt", toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil),
            Item(id: "2#0", seq: 2, ts: t0.addingTimeInterval(5), role: "assistant", kind: .text, text: "Long reply", toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil),
            Item(id: "3#0", seq: 3, ts: t0.addingTimeInterval(300), role: "user", kind: .text, text: "Second prompt", toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil),
            Item(id: "4#0", seq: 4, ts: t0.addingTimeInterval(305), role: "assistant", kind: .text, text: "Second reply", toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil),
        ]), live: nil)
        let olderFailed = PendingMessage(id: UUID(), text: "Failed mid-chat", images: [], state: .failed, createdAt: t0.addingTimeInterval(10))
        let waitingTail = PendingMessage(id: UUID(), text: "Offline photo msg", images: [], state: .waiting, createdAt: t0.addingTimeInterval(400))
        let kept = [UndeliveredMessage(id: "u1", text: "Kept message", at: t0.addingTimeInterval(350), state: "waiting")]
        let placed = ChatLines.placeFailed(lines, [olderFailed, waitingTail])
        let rows = ChatLines.stackRows(lines: lines, placed: placed, kept: kept)
        #expect(rows.map(\.id) == [
            waitingTail.id.uuidString,
            "undelivered-u1",
            "4#0",
            "3#0",
            olderFailed.id.uuidString,
            "2#0",
            "1#0",
        ])
        #expect(ChatLines.rowBeforeNewestID(in: rows, newestLineID: "4#0") == "undelivered-u1")
        let onlyPending = ChatLines.stackRows(lines: lines, placed: ([:], [waitingTail]), kept: [])
        #expect(ChatLines.rowBeforeNewestID(in: onlyPending, newestLineID: "4#0") == waitingTail.id.uuidString)
        let noPending = ChatLines.stackRows(lines: lines, placed: ([:], []), kept: [])
        #expect(ChatLines.rowBeforeNewestID(in: noPending, newestLineID: "4#0") == nil)
    }

    @Test func stackRowsPlacesFailedUndeliveredInTimelineAndKeepsWaitingAtBottom() {
        let t0 = Date(timeIntervalSince1970: 1_700_000_000)
        func makeItem(_ seq: Int, role: String, text: String, _ offset: TimeInterval) -> Item {
            Item(id: "\(seq)#0", seq: seq, ts: t0.addingTimeInterval(offset), role: role, kind: .text, text: text,
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        }
        let lines = ChatLines(openWork: []).build(blocks([
            makeItem(1, role: "user", text: "Turn 1", 0),
            makeItem(2, role: "assistant", text: "Reply 1", 5),
            makeItem(3, role: "user", text: "Turn 2", 300),
            makeItem(4, role: "assistant", text: "Reply 2", 305),
            makeItem(5, role: "user", text: "Turn 3", 600),
            makeItem(6, role: "assistant", text: "Reply 3", 605),
        ]), live: nil)
        let failedOld = UndeliveredMessage(id: "f_old", text: "Failed early", at: t0.addingTimeInterval(10), state: "failed")
        let receiptExpired = UndeliveredMessage(
            id: "f_exp", text: "Expired receipt", at: t0.addingTimeInterval(310),
            state: "failed", reason: "receipt_expired"
        )
        let waitingSend = UndeliveredMessage(id: "w_send", text: "Still retrying", at: t0.addingTimeInterval(20), state: "waiting")
        let waitingReceipt = UndeliveredMessage(
            id: "w_rcpt", text: "Awaiting receipt", at: t0.addingTimeInterval(320),
            state: "waiting", reason: "awaiting_receipt"
        )
        let waitingQueued = UndeliveredMessage(
            id: "w_queue", text: "Queued", at: t0.addingTimeInterval(610),
            state: "waiting", queued: true
        )
        let kept = [failedOld, waitingSend, receiptExpired, waitingReceipt, waitingQueued]
        let rows = ChatLines.stackRows(lines: lines, placed: ([:], []), kept: kept)
        #expect(rows.map(\.id) == [
            "undelivered-w_queue",
            "undelivered-w_rcpt",
            "undelivered-w_send",
            "6#0",
            "5#0",
            "undelivered-f_exp",
            "4#0",
            "3#0",
            "undelivered-f_old",
            "2#0",
            "1#0",
        ])
        #expect(ChatLines.rowBeforeNewestID(in: rows, newestLineID: "6#0") == "undelivered-w_send")
    }

    @Test func stackRowsInterleavesLocalPendingAndServerUndeliveredFailuresAtSameAnchor() {
        let t0 = Date(timeIntervalSince1970: 1_700_000_000)
        func makeItem(_ seq: Int, role: String, text: String, _ offset: TimeInterval) -> Item {
            Item(id: "\(seq)#0", seq: seq, ts: t0.addingTimeInterval(offset), role: role, kind: .text, text: text,
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        }
        let lines = ChatLines(openWork: []).build(blocks([
            makeItem(1, role: "user", text: "First", 0),
            makeItem(2, role: "assistant", text: "First reply", 5),
            makeItem(3, role: "user", text: "Second", 300),
            makeItem(4, role: "assistant", text: "Second reply", 305),
        ]), live: nil)
        let p1 = PendingMessage(id: UUID(), text: "Pending 40", images: [], state: .failed, createdAt: t0.addingTimeInterval(40))
        let pTie = PendingMessage(id: UUID(), text: "Pending 50", images: [], state: .failed, createdAt: t0.addingTimeInterval(50))
        let p2 = PendingMessage(id: UUID(), text: "Pending 70", images: [], state: .failed, createdAt: t0.addingTimeInterval(70))
        let u1 = UndeliveredMessage(id: "u1", text: "Undelivered 30", at: t0.addingTimeInterval(30), state: "failed")
        let uTieA = UndeliveredMessage(id: "u_tie_a", text: "Undelivered 50a", at: t0.addingTimeInterval(50), state: "failed")
        let uTieB = UndeliveredMessage(id: "u_tie_b", text: "Undelivered 50b", at: t0.addingTimeInterval(50), state: "failed")
        let u2 = UndeliveredMessage(id: "u2", text: "Undelivered 60", at: t0.addingTimeInterval(60), state: "failed")

        let placed = ChatLines.placeFailed(lines, [p2, p1, pTie])
        let rows = ChatLines.stackRows(lines: lines, placed: placed, kept: [u2, uTieA, u1, uTieB])
        let ids = rows.map(\.id)
        #expect(Set(ids).count == ids.count)
        // Chronological order before 3#0: u1(30), p1(40), uTieA(50), uTieB(50), pTie(50), u2(60), p2(70).
        // Newest-first stack order emits 3#0 followed by those failures in reverse chronological order.
        #expect(ids == [
            "4#0",
            "3#0",
            p2.id.uuidString,
            "undelivered-u2",
            pTie.id.uuidString,
            "undelivered-u_tie_b",
            "undelivered-u_tie_a",
            p1.id.uuidString,
            "undelivered-u1",
            "2#0",
            "1#0",
        ])
        // No bottom-anchored pending or undelivered row sits before the newest line 4#0.
        #expect(ChatLines.rowBeforeNewestID(in: rows, newestLineID: "4#0") == nil)
    }

    @Test func stackRowsFallsBackToBottomForLatestOrInvalidTimestampUndeliveredFailures() {
        let t0 = Date(timeIntervalSince1970: 1_700_000_000)
        func makeItem(_ seq: Int, role: String, text: String, _ offset: TimeInterval) -> Item {
            Item(id: "\(seq)#0", seq: seq, ts: t0.addingTimeInterval(offset), role: role, kind: .text, text: text,
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        }
        let lines = ChatLines(openWork: []).build(blocks([
            makeItem(1, role: "user", text: "First", 0),
            makeItem(2, role: "assistant", text: "First reply", 5),
            makeItem(3, role: "user", text: "Second", 300),
            makeItem(4, role: "assistant", text: "Second reply", 305),
        ]), live: nil)
        let afterHistory = UndeliveredMessage(id: "f_late", text: "After latest", at: t0.addingTimeInterval(900), state: "failed")
        let withinSlack = UndeliveredMessage(id: "f_slack", text: "Near tie", at: t0.addingTimeInterval(250), state: "failed")
        let epochZero = UndeliveredMessage(id: "f_epoch", text: "Epoch zero", at: Date(timeIntervalSince1970: 0), state: "failed")
        let distantPast = UndeliveredMessage(id: "f_past", text: "Distant past", at: .distantPast, state: "failed")
        let rows = ChatLines.stackRows(lines: lines, placed: ([:], []), kept: [afterHistory, withinSlack, epochZero, distantPast])
        #expect(rows.map(\.id) == [
            "undelivered-f_past",
            "undelivered-f_epoch",
            "undelivered-f_slack",
            "undelivered-f_late",
            "4#0",
            "3#0",
            "2#0",
            "1#0",
        ])
        #expect(ChatLines.rowBeforeNewestID(in: rows, newestLineID: "4#0") == "undelivered-f_late")

        // Empty history keeps every row at the bottom.
        let emptyRows = ChatLines.stackRows(lines: [], placed: ([:], []), kept: [afterHistory, epochZero])
        #expect(emptyRows.map(\.id) == ["undelivered-f_epoch", "undelivered-f_late"])
    }

    @Test func stackRowsKeepsFoldedRoundIntactWhenPlacingFailedUndelivered() {
        let t0 = Date(timeIntervalSince1970: 1_700_000_000)
        func makeItem(_ seq: Int, role: String, text: String, _ offset: TimeInterval) -> Item {
            Item(id: "\(seq)#0", seq: seq, ts: t0.addingTimeInterval(offset), role: role, kind: .text, text: text,
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        }
        var foldedChild = ChatLine.row(.user(makeItem(2, role: "user", text: "Background relay", 200)))
        foldedChild.inFoldedRound = true
        let foldHeader = ChatLine.backgroundFold(makeItem(20, role: "system", text: "", 200))
        let lines: [ChatLine] = [
            .row(.user(makeItem(1, role: "user", text: "First", 0))),
            foldHeader,
            foldedChild,
            .row(.user(makeItem(3, role: "user", text: "Second", 500))),
            .row(.assistant(makeItem(4, role: "assistant", text: "Reply", 505))),
        ]
        let failed = UndeliveredMessage(id: "f_mid", text: "Failed mid", at: t0.addingTimeInterval(10), state: "failed")
        let rows = ChatLines.stackRows(lines: lines, placed: ([:], []), kept: [failed])
        // Must anchor before the top-level user line 3#0, never splitting inside the expanded folded round (foldedChild).
        #expect(rows.map(\.id) == [
            "4#0",
            "3#0",
            "undelivered-f_mid",
            "2#0",
            "20#0",
            "1#0",
        ])

        // If an anchor line is folded away or missing from drawn lines, stackRows never swallows the failed bubble:
        // orphaned placements fall back to the visible bottom area instead of disappearing.
        let orphaned = ChatLines.stackRows(
            lines: [lines[0], lines[1], lines[4]],
            placed: ([:], []),
            undelivered: (before: ["3#0": [failed]], rest: [])
        )
        #expect(orphaned.map(\.id) == ["undelivered-f_mid", "4#0", "20#0", "1#0"])
    }

    @Test func placeUndeliveredTreatsSentinelTimestampsAsUnknownOnBothMessageAndAnchors() throws {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let goZero = try #require(JSON.parseDate("0001-01-01T00:00:00Z"))
        let pre2000 = Date(timeIntervalSince1970: 946_684_799) // 1999-12-31T23:59:59Z
        let epoch = Date(timeIntervalSince1970: 0)

        // Sentinel timestamps on UndeliveredMessage.at must fall back to rest, never anchor early in history.
        var validAnchor = item(3, .text, role: "user", text: "real turn")
        validAnchor.ts = t0.addingTimeInterval(300)
        let validLines = [ChatLine.row(.user(validAnchor))]
        let sentinelRows = [
            UndeliveredMessage(id: "u_zero", text: "zero", at: goZero, state: "failed"),
            UndeliveredMessage(id: "u_epoch", text: "epoch", at: epoch, state: "failed"),
            UndeliveredMessage(id: "u_pre2k", text: "pre2k", at: pre2000, state: "failed"),
        ]
        let placedSentinels = ChatLines.placeUndelivered(validLines, sentinelRows)
        #expect(placedSentinels.before.isEmpty)
        #expect(placedSentinels.rest.map(\.id) == ["u_zero", "u_epoch", "u_pre2k"])

        // Sentinel timestamps on anchor lines (user ts, writtenAt, day, feed, modeChange) are ignored as anchors.
        let writtenID = UUID()
        var sentinelUser = item(4, .text, role: "user", text: "sentinel user")
        sentinelUser.ts = goZero
        sentinelUser.clientMsgID = writtenID.uuidString
        let sentinelFeed = FeedItem(id: "f_sentinel", conversation: "c1", at: epoch, kind: .notice, ref: nil, body: nil)
        let sentinelMode = APIClient.ModeChange(kind: "set", from: nil, to: "default", applied: "now",
                                                actorKind: "device", deviceName: "Phone", reason: nil, at: pre2000)
        let sentinelAnchorLines: [ChatLine] = [
            .row(.user(sentinelUser)),
            .day(goZero),
            .feed(sentinelFeed),
            .modeChange(id: "m_sentinel", sentinelMode),
        ]
        let realFailed = UndeliveredMessage(id: "u_real", text: "failed", at: t0, state: "failed")
        let placedAgainstSentinels = ChatLines.placeUndelivered(
            sentinelAnchorLines,
            [realFailed],
            writtenAt: [writtenID.uuidString: pre2000]
        )
        #expect(placedAgainstSentinels.before.isEmpty)
        #expect(placedAgainstSentinels.rest.map(\.id) == ["u_real"])
    }

    @Test func placeUndeliveredMatchesPlaceFailedClockAndAnchorSemantics() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let queuedID = UUID()
        var first = item(1, .text, role: "user", text: "first")
        first.ts = t0
        var queued = item(3, .text, role: "user", text: "queued")
        queued.ts = t0.addingTimeInterval(400)
        queued.clientMsgID = queuedID.uuidString.lowercased()
        let day2 = Calendar.current.startOfDay(for: t0.addingTimeInterval(86400))
        var photo = item(5, .image, role: "user")
        photo.ts = t0.addingTimeInterval(86400 * 2)

        let lines = ChatLines(openWork: []).build(blocks([first, queued]), live: nil)
        let failed = UndeliveredMessage(id: "u_fail", text: "lost", at: t0.addingTimeInterval(50), state: "failed")
        // Without phone writtenAt, queued (ts = t0+400, slack-adjusted t0+280 > t0+50) anchors u_fail before 3#0.
        #expect(ChatLines.placeUndelivered(lines, [failed]).before["3#0"]?.map(\.id) == ["u_fail"])
        // With phone writtenAt earlier than u_fail (t0+45), queued was written earlier so u_fail falls back to rest.
        let withPhoneTime = ChatLines.placeUndelivered(lines, [failed], writtenAt: [queuedID.uuidString: t0.addingTimeInterval(45)])
        #expect(withPhoneTime.before.isEmpty && withPhoneTime.rest.map(\.id) == ["u_fail"])

        // Day headers and user photo lines anchor failed undelivered rows too.
        let mixedLines: [ChatLine] = [.row(.user(first)), .day(day2), .userImages(id: "imgs", items: [photo])]
        let beforeDay = UndeliveredMessage(id: "u_day", text: "evening", at: t0.addingTimeInterval(60), state: "failed", reason: "receipt_expired")
        let beforePhoto = UndeliveredMessage(id: "u_photo", text: "next day", at: day2.addingTimeInterval(3600), state: "failed", deleteOnly: true)
        let mixed = ChatLines.placeUndelivered(mixedLines, [beforeDay, beforePhoto])
        #expect(mixed.before[mixedLines[1].id]?.map(\.id) == ["u_day"])
        #expect(mixed.before["imgs"]?.map(\.id) == ["u_photo"])
        #expect(mixed.rest.isEmpty)
    }

    @Test func placeFrozenUndeliveredPreservesAnchorsAcrossRetriesAndStateChanges() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        func at(_ seq: Int, role: String, text: String, _ s: TimeInterval) -> Item {
            var i = item(seq, .text, role: role, text: text)
            i.ts = t0.addingTimeInterval(s)
            return i
        }
        let lines = ChatLines(openWork: []).build(blocks([
            at(1, role: "user", text: "first", 0), at(2, role: "assistant", text: "done", 1),
            at(3, role: "user", text: "second", 300), at(4, role: "assistant", text: "done again", 301),
        ]), live: nil)
        let failed = UndeliveredMessage(id: "u_fail", text: "lost", at: t0.addingTimeInterval(50), state: "failed")
        let waiting = UndeliveredMessage(id: "u_wait", text: "on its way", at: t0.addingTimeInterval(60), state: "waiting")

        let initial = ChatLines.placeUndelivered(lines, [failed, waiting])
        let frozenAt = ChatLines.failedUndeliveredLines(initial.before)
        #expect(frozenAt == [ChatLines.frozenKey(failed): "3#0"])

        let frozen = ChatLines.placeFrozenUndelivered(lines, [waiting, failed], at: frozenAt)
        #expect(frozen.before["3#0"]?.map(\.id) == ["u_fail"])
        #expect(frozen.rest.map(\.id) == ["u_wait"])

        // Retried while frozen (state flips failed -> waiting, same hub id): stays at its frozen anchor until unfreeze.
        var retried = failed
        retried.state = "waiting"
        let frozenRetry = ChatLines.placeFrozenUndelivered(lines, [retried], at: frozenAt)
        #expect(frozenRetry.before["3#0"]?.map(\.id) == ["u_fail"])
        #expect(frozenRetry.rest.isEmpty)

        // Waiting entry transitions to failed during the freeze: stays in rest until freeze lifts.
        var nowFailed = waiting
        nowFailed.state = "failed"
        let frozenNewFail = ChatLines.placeFrozenUndelivered(lines, [failed, nowFailed], at: frozenAt)
        #expect(frozenNewFail.before["3#0"]?.map(\.id) == ["u_fail"])
        #expect(frozenNewFail.rest.map(\.id) == ["u_wait"])

        // Anchor line disappears from drawn lines: falls back to rest rather than vanishing.
        let missingAnchor = ChatLines.placeFrozenUndelivered(Array(lines.prefix(2)), [failed], at: frozenAt)
        #expect(missingAnchor.before.isEmpty && missingAnchor.rest.map(\.id) == ["u_fail"])

        // Empty frozen map keeps original order in rest.
        let emptyFrozen = ChatLines.placeFrozenUndelivered(lines, [waiting, failed], at: [:])
        #expect(emptyFrozen.before.isEmpty && emptyFrozen.rest.map(\.id) == ["u_wait", "u_fail"])
    }

    @Test func isNewestAloneAndStartMisplacedProtectNewestLineWithTimelineFailedUndelivered() {
        let t0 = Date(timeIntervalSince1970: 1_700_000_000)
        func makeItem(_ seq: Int, role: String, text: String, _ offset: TimeInterval) -> Item {
            Item(id: "\(seq)#0", seq: seq, ts: t0.addingTimeInterval(offset), role: role, kind: .text, text: text,
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        }
        let lines = ChatLines(openWork: []).build(blocks([
            makeItem(1, role: "user", text: "First", 0),
            makeItem(2, role: "assistant", text: "Reply 1", 5),
            makeItem(3, role: "user", text: "Second", 300),
            makeItem(4, role: "assistant", text: "Reply 2", 305),
        ]), live: nil)
        let failedOld = UndeliveredMessage(id: "u_old", text: "Historical fail", at: t0.addingTimeInterval(10), state: "failed")
        let waitingNow = UndeliveredMessage(id: "u_wait", text: "Active waiting", at: t0.addingTimeInterval(350), state: "waiting")

        // When only a historical failed undelivered exists (placed in timeline), newestLine 4#0 is first in stackRows.
        let timelineOnlyRows = ChatLines.stackRows(lines: lines, placed: ([:], []), kept: [failedOld])
        #expect(ChatLines.rowBeforeNewestID(in: timelineOnlyRows, newestLineID: "4#0") == nil)
        let alone = ChatLines.isNewestAlone(in: timelineOnlyRows, newestLineID: "4#0", nothingBeforeStackRows: true)
        #expect(alone)
        // A phantom blank gap below 4#0 is still caught when historical failed undelivered rows are in the timeline.
        #expect(ChatLines.isStartMisplaced(
            startY: 0,
            newestLine: ChatRowSpan(id: "4#0", minY: 220, maxY: 600),
            newestLineID: "4#0",
            beforeNewest: nil,
            beforeNewestID: nil,
            beforeNewestIsFirst: false,
            newestAlone: alone,
            newestDrawn: true,
            newestExpectedVisible: true,
            spacing: 16,
            slack: 1
        ))

        // When an active waiting undelivered also exists, it anchors before 4#0 and guards the boundary overlap/gap.
        let mixedRows = ChatLines.stackRows(lines: lines, placed: ([:], []), kept: [failedOld, waitingNow])
        let beforeID = ChatLines.rowBeforeNewestID(in: mixedRows, newestLineID: "4#0")
        #expect(beforeID == "undelivered-u_wait")
        #expect(!ChatLines.isNewestAlone(in: mixedRows, newestLineID: "4#0", nothingBeforeStackRows: true))
        let waitingSpan = ChatRowSpan(id: "undelivered-u_wait", minY: 16, maxY: 120)
        #expect(ChatLines.isStartMisplaced(
            startY: 0,
            newestLine: ChatRowSpan(id: "4#0", minY: 80, maxY: 420),
            newestLineID: "4#0",
            beforeNewest: waitingSpan,
            beforeNewestID: beforeID,
            beforeNewestIsFirst: true,
            newestAlone: false,
            newestDrawn: true,
            newestExpectedVisible: true,
            spacing: 16,
            slack: 1
        ))
    }

    @Test func missingVisibleRowIDDetectsInteriorHoleBetweenPendingAndThinkingRow() {
        let lines = ChatLines(openWork: []).build(blocks([
            item(1, .text, role: "user", text: "List the steps"),
            item(2, .thinking, text: "Planning the list"),
            item(3, .text, text: "1. First\n2. Second\n3. Third"),
        ]), live: nil)
        let workID = lines[1].id
        let replyID = lines[2].id
        let pending = PendingMessage(id: UUID(), text: "Queued offline", images: [], state: .waiting)
        let rows = ChatLines.stackRows(lines: lines, placed: ([:], [pending]), kept: [])

        // Normal contiguous spans have no hole.
        #expect(ChatLines.missingVisibleRowID(in: rows, drawn: [pending.id.uuidString], assistantStyle: true) == nil)
        #expect(ChatLines.missingVisibleRowID(in: rows, drawn: [pending.id.uuidString, replyID], assistantStyle: true) == nil)
        #expect(ChatLines.missingVisibleRowID(in: rows, drawn: [pending.id.uuidString, replyID, workID], assistantStyle: true) == nil)

        // Exact reported failure: pending bubble (below) and thinking work row (above) are drawn while the reply between them vanished.
        let hole = ChatLines.missingVisibleRowID(
            in: rows,
            drawn: [pending.id.uuidString, workID, "1#0"],
            assistantStyle: true
        )
        #expect(hole == replyID)
    }

    @Test func missingVisibleRowIDIgnoresLegitimatelyEmptyRows() {
        let hiddenThinking = ChatLine.row(.thinking(item(2, .thinking, text: "internal")))
        var unlabelledModel = ChatLine.modelChange(id: "mc-empty", from: "", to: "")
        unlabelledModel.modelNames = nil
        let optionalFeed = ChatLine.feed(FeedItem(id: "f1", conversation: "c1", at: .now, kind: .receipt, ref: nil, body: nil))
        let rows: [ChatStackRow] = [
            .line(.row(.assistant(item(4, .text, text: "Reply")))),
            .line(hiddenThinking),
            .line(unlabelledModel),
            .line(optionalFeed),
            .line(.row(.user(item(1, .text, role: "user", text: "Prompt")))),
        ]
        #expect(ChatLines.missingVisibleRowID(in: rows, drawn: ["4#0", "1#0"], assistantStyle: true) == nil)
    }

    @Test func blankRowAboveAnchorIDDetectsBlankSpaceAbovePendingBubbleWhenViewportHasRoom() {
        let lines = ChatLines(openWork: []).build(blocks([
            item(1, .text, role: "user", text: "Prompt"),
            item(2, .text, text: "Long assistant reply"),
        ]), live: nil)
        let pending = PendingMessage(id: UUID(), text: "Queued offline", images: [], state: .waiting)
        let rows = ChatLines.stackRows(lines: lines, placed: ([:], [pending]), kept: [])

        // Keyboard up: viewport ends at 180 pt, pending bubble ends at 207 pt -> no blank region above pending.
        #expect(ChatLines.blankRowAboveAnchorID(
            in: rows,
            drawn: [pending.id.uuidString],
            anchorID: pending.id.uuidString,
            anchorMaxY: 207,
            visibleMaxY: 180,
            spacing: 16,
            assistantStyle: true
        ) == nil)

        // Keyboard down: viewport extends to 620 pt above pending bubble, yet zero transcript rows are drawn.
        #expect(ChatLines.blankRowAboveAnchorID(
            in: rows,
            drawn: [pending.id.uuidString],
            anchorID: pending.id.uuidString,
            anchorMaxY: 207,
            visibleMaxY: 620,
            spacing: 16,
            assistantStyle: true
        ) == "2#0")

        // Multi-screen reply peeking by only 40 pt (< 1% of a 3000 pt reply) must not false-trigger.
        #expect(ChatLines.blankRowAboveAnchorID(
            in: rows,
            drawn: [pending.id.uuidString],
            anchorID: pending.id.uuidString,
            anchorMaxY: 207,
            visibleMaxY: 263,
            spacing: 16,
            knownNextHeight: 3000,
            assistantStyle: true
        ) == nil)

        // Once the reply is drawn above the pending bubble, no blank anomaly exists.
        #expect(ChatLines.blankRowAboveAnchorID(
            in: rows,
            drawn: [pending.id.uuidString, "2#0"],
            anchorID: pending.id.uuidString,
            anchorMaxY: 207,
            visibleMaxY: 620,
            spacing: 16,
            assistantStyle: true
        ) == nil)
    }

    @Test func isStartMisplacedCatchesPendingBoundaryOverlapGapAndCollapsedReply() {
        let pendingSpan = ChatRowSpan(id: "pending-1", minY: 16, maxY: 207)
        let validReplySpan = ChatRowSpan(id: "reply-1", minY: 223, maxY: 960)

        // Healthy placement with a pending bubble directly before the newest reply.
        #expect(!ChatLines.isStartMisplaced(
            startY: 0,
            newestLine: validReplySpan,
            newestLineID: "reply-1",
            beforeNewest: pendingSpan,
            beforeNewestID: "pending-1",
            beforeNewestIsFirst: true,
            newestAlone: false,
            newestDrawn: true,
            newestExpectedVisible: true,
            spacing: 16,
            slack: 1
        ))

        // Reply overlaps the pending bubble.
        #expect(ChatLines.isStartMisplaced(
            startY: 0,
            newestLine: ChatRowSpan(id: "reply-1", minY: 80, maxY: 820),
            newestLineID: "reply-1",
            beforeNewest: pendingSpan,
            beforeNewestID: "pending-1",
            beforeNewestIsFirst: true,
            newestAlone: false,
            newestDrawn: true,
            newestExpectedVisible: true,
            spacing: 16,
            slack: 1
        ))

        // Phantom blank gap between pending bubble and newest reply (previously missed because newestAlone was false).
        #expect(ChatLines.isStartMisplaced(
            startY: 0,
            newestLine: ChatRowSpan(id: "reply-1", minY: 650, maxY: 1390),
            newestLineID: "reply-1",
            beforeNewest: pendingSpan,
            beforeNewestID: "pending-1",
            beforeNewestIsFirst: true,
            newestAlone: false,
            newestDrawn: true,
            newestExpectedVisible: true,
            spacing: 16,
            slack: 1
        ))

        // Pending bubble itself misplaced relative to sentinel when first in stack.
        #expect(ChatLines.isStartMisplaced(
            startY: 0,
            newestLine: validReplySpan,
            newestLineID: "reply-1",
            beforeNewest: ChatRowSpan(id: "pending-1", minY: 300, maxY: 491),
            beforeNewestID: "pending-1",
            beforeNewestIsFirst: true,
            newestAlone: false,
            newestDrawn: true,
            newestExpectedVisible: true,
            spacing: 16,
            slack: 1
        ))

        // Drawn reply collapsed to zero height.
        #expect(ChatLines.isStartMisplaced(
            startY: 0,
            newestLine: ChatRowSpan(id: "reply-1", minY: 223, maxY: 223),
            newestLineID: "reply-1",
            beforeNewest: pendingSpan,
            beforeNewestID: "pending-1",
            beforeNewestIsFirst: true,
            newestAlone: false,
            newestDrawn: true,
            newestExpectedVisible: true,
            spacing: 16,
            slack: 1
        ))
    }

    @Test func misplacedStartAnchorIDPrefersVisibleViewportRowWhenFarFromNewest() {
        let stack = ["newest", "row-1", "row-2", "row-3", "row-4"]

        // Near the newest end (within max(viewportHeight, 400)), keep newestID so #7382/#1942 recovery is unchanged.
        #expect(ChatLines.misplacedStartAnchorID(
            savedGap: 180,
            viewportHeight: 800,
            stackRowIDs: stack,
            visibleLines: ["row-1", "row-2"],
            drawnLines: ["newest", "row-1", "row-2"],
            newestID: "newest"
        ) == "newest")
        #expect(ChatLines.misplacedStartAnchorID(
            savedGap: 400,
            viewportHeight: 300,
            stackRowIDs: stack,
            visibleLines: ["row-2"],
            drawnLines: ["row-2"],
            newestID: "newest"
        ) == "newest")

        // Far from the newest end: prefer the middle non-newest visible row in stack order (ignoring callback order).
        #expect(ChatLines.misplacedStartAnchorID(
            savedGap: 1200,
            viewportHeight: 800,
            stackRowIDs: stack,
            visibleLines: ["row-3", "newest", "row-1", "row-2"],
            drawnLines: ["newest", "row-1", "row-2", "row-3", "row-4"],
            newestID: "newest"
        ) == "row-2")

        // When no other row reaches the 50% visible threshold (e.g. tall rows), fall back to drawnLines.
        #expect(ChatLines.misplacedStartAnchorID(
            savedGap: 1200,
            viewportHeight: 800,
            stackRowIDs: stack,
            visibleLines: ["newest"],
            drawnLines: ["row-4", "newest", "row-3"],
            newestID: "newest"
        ) == "row-4")

        // When only newestID is visible/drawn (e.g. a single very tall newest message), fall back to newestID.
        #expect(ChatLines.misplacedStartAnchorID(
            savedGap: 1200,
            viewportHeight: 800,
            stackRowIDs: stack,
            visibleLines: [],
            drawnLines: ["newest"],
            newestID: "newest"
        ) == "newest")
    }

    @Test func startMisplacedMatchesChatViewRowSpacingAndEmptyToolViewsDoNotFalseTriggerHole() {
        // Healthy layout using ChatView.rowSpacing (12 pt after #45018): must never trigger misplaced-start rebuilds.
        #expect(ChatView.rowSpacing == Theme.Space.m)
        #expect(!ChatLines.isStartMisplaced(
            startY: 0,
            newestLine: ChatRowSpan(id: "newest", minY: ChatView.rowSpacing, maxY: 220),
            newestLineID: "newest",
            beforeNewest: nil,
            beforeNewestID: nil,
            beforeNewestIsFirst: false,
            newestAlone: true,
            newestDrawn: true,
            newestExpectedVisible: true,
            spacing: ChatView.rowSpacing,
            slack: ChatView.startSlack
        ))

        // Empty/non-drawable toolViews row must not false-trigger missingVisibleRowID when surrounded by drawn rows.
        let emptyView = ExtensionView(title: "Empty", sections: [ExtensionSection(items: [])])
        let rows: [ChatStackRow] = [
            .line(.row(.assistant(item(3, .text, text: "Reply")))),
            .line(.toolViews(id: "tv-empty", views: [emptyView])),
            .line(.row(.user(item(1, .text, role: "user", text: "Prompt")))),
        ]
        #expect(!rows[1].expectsVisibleBox(assistantStyle: true))
        #expect(ChatLines.missingVisibleRowID(in: rows, drawn: ["3#0", "1#0"], assistantStyle: true) == nil)
    }

    @Test(arguments: [false, true])
    func onlyTheLatestPlanCallHasACardInOpenWork(chipRuns: Bool) {
        let items = [item(1, .text, role: "user", text: "Check the layout"),
                     item(2, .toolUse, tool: "TaskCreate", id: "a"),
                     item(4, .toolUse, tool: "TaskUpdate", id: "b")]
        let steps = [PlanSnapshotItem(id: .init("task:1"), subject: "Read the log", status: .completed),
                     PlanSnapshotItem(id: .init("task:2"), subject: "Write a test", status: .inProgress)]
        var first = item(3, .toolResult, role: "user", id: "a")
        first.planSnapshot = PlanSnapshot(items: steps, done: 1, total: 2)
        var latest = item(5, .toolResult, role: "user", id: "b")
        latest.planSnapshot = PlanSnapshot(items: steps, done: 1, total: 2, current: "Writing a test")
        let tail = item(7, .text, text: "The layout is ready")
        let timeline = [items[0], items[1], first, items[2], latest, tail]
        let closed = ChatLines(openWork: [], chipRuns: chipRuns).build(blocks(timeline), live: nil)
        #expect(closed.allSatisfy { $0.plan == nil })
        let opened = ChatLines(openWork: ["w-1#0"], chipRuns: chipRuns)
        let cards = opened.build(blocks(timeline), live: nil).filter { $0.plan != nil }
        #expect(cards.map(\.id) == ["w-1#0/4#0"])
        #expect(cards.first?.plan?.current == "Writing a test")
        let clear = PlanSnapshot(items: [], done: 0, total: 0)
        var orphan = item(6, .toolResult, role: "user", id: "call-before-page")
        orphan.planSnapshot = clear
        let partial = opened.build(blocks(Array(timeline.dropLast()) + [orphan, tail]), live: nil)
        #expect(partial.allSatisfy { $0.plan == nil && !$0.id.hasSuffix("/6#0") })
        latest.planSnapshot = clear
        #expect(opened.build(blocks(Array(timeline.dropLast(2)) + [latest, tail]), live: nil).allSatisfy { $0.plan == nil })
        let historical = cards.first?.prefixed(by: "history/")
        #expect(historical?.plan?.callID == "history/4#0")
        #expect(historical?.plan?.todos == cards.first?.plan?.todos)
    }
}
