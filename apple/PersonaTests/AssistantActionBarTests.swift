import SwiftUI
import Testing
@testable import Persona
import PersonaWire

/// The action bar above the assistant's composer (#3393): what its trays, Needs You and In Progress, list and count (each
/// thing in one of them at most, finished things in neither), what Finished lists (#10922), and its entries drawn exactly
/// as low as the dock's capsules they replace.
@MainActor
struct AssistantActionBarTests {
    private let now = Date(timeIntervalSince1970: 1_800_000_000)
    private func iso(_ minutesAgo: Double) -> String { (now - minutesAgo * 60).formatted(.iso8601) }

    private func decode<T: Decodable>(_ json: [String: Any]) -> T {
        try! JSON.decoder.decode(T.self, from: JSONSerialization.data(withJSONObject: json))
    }

    private func decodeJSON<T: Decodable>(_ text: String) throws -> T {
        try JSON.decoder.decode(T.self, from: Data(text.utf8))
    }

    /// A task of the main conversation with one agent (`agent`), as the hub sends it.
    private func todo(_ id: String, agent: String? = nil, origin: String = "main", done: Bool = false, supervision: String? = nil,
                      ask: [String: Any]? = nil, at: Double = 30) -> TodoItem {
        var t: [String: Any] = ["id": id, "title": "task \(id)", "origin": origin, "created_at": iso(at), "updated_at": iso(at)]
        if let agent { t["agents"] = [["machine_id": "mac", "session_id": agent, "linked_at": iso(at)]] }
        if done { t["done_at"] = iso(1) }
        if let supervision { t["supervision"] = ["supervisor": "main", "state": supervision] }
        if let ask { t["ask"] = ask }
        return decode(t)
    }

    private func session(_ id: String, _ state: String, todo: String? = nil, turnError: String? = nil,
                         turnErrorKind: String? = nil, workOn: String? = nil) -> Session {
        var s: [String: Any] = ["machine_id": "mac", "session_id": id, "title": id, "cwd": "/home/user/project", "state": state,
                                "status": state, "updated_at": iso(5), "state_since": iso(5)]
        if let todo { s["todo"] = ["id": todo, "title": "task \(todo)"] }
        if let turnError { s["turn_error"] = turnError }
        if let turnErrorKind { s["turn_error_kind"] = turnErrorKind }
        if let workOn { s["work"] = ["phase": "blocked", "on": workOn] }
        return decode(s)
    }

    private func errorSession(_ id: String, kind: String? = nil) -> Session {
        var s = session(id, "idle")
        s.turnError = "model failed"
        s.turnErrorKind = kind
        return s
    }

    private func ask(_ id: String, session: String, at: Double = 3) -> Interaction {
        decode(["id": id, "machine_id": "mac", "session_id": session, "kind": "question", "created_at": iso(at),
                "questions": [["question": "Which one?", "options": [["label": "A"], ["label": "B"]]]]])
    }

    private func card(_ id: String, _ kind: String, session: String = "w", owner: Bool = false,
                      delegating: Bool = false) -> Interaction {
        decode(["id": id, "machine_id": "mac", "session_id": session, "kind": kind, "created_at": iso(2),
                "owner_proposal": owner, "delegating": delegating])
    }

    private func split(_ todos: [TodoItem], _ sessions: [Session] = [], asks: [Interaction] = [], plans: [TaskPlan] = [],
                       feed: [FeedItem] = [], conversation: String = "main", waits: ((FeedItem) -> Bool)? = nil,
                       direct: Bool = false, hidden: ((TodoItem) -> Bool)? = nil,
                       views: [String: TodoSummary] = [:]) -> AssistantEntries.Result {
        AssistantEntries.split(conversation: conversation, main: "main", todos: todos, sessions: sessions, interactions: asks,
                               plans: Dictionary(uniqueKeysWithValues: plans.map { ($0.id, $0) }), feed: feed, now: now,
                               views: views,
                               messageWaits: waits ?? AssistantEntries.messageWaits,
                               decisionHidden: hidden ?? { _ in false }, directUserOnly: direct)
    }

    private func ids(_ rows: [AssistantEntries.Row]) -> [String] { rows.map(\.id) }

    /// Needs You and In Progress are always visible on the bar; To Verify appears while `user_check` rows exist (or its
    /// tray is open); Finished appears on the bar only while its tray is open, reachable from any open tray's header.
    @Test func finishedIsNotPersistentOnCollapsedBar() {
        #expect(ActionTray.allCases == [.needsYou, .running, .verify, .finished, .summary])
        let empty = ActionTrayContent(split([]))
        #expect(empty.entries(open: nil) == [.needsYou, .running])
        #expect(empty.entries(open: .running) == [.needsYou, .running])
        #expect(empty.entries(open: .verify) == [.needsYou, .running, .verify])
        #expect(empty.entries(open: .finished) == [.needsYou, .running, .finished])
        #expect(!empty.offersFinishedLink(for: .needsYou))
        #expect(!empty.offersFinishedLink(for: .running))
        #expect(!empty.offersFinishedLink(for: .verify))
        let finished = ActionTrayContent(split([todo("done", done: true)]))
        #expect(finished.entries(open: nil) == [.needsYou, .running])
        #expect(finished.entries(open: .needsYou) == [.needsYou, .running])
        #expect(finished.entries(open: .running) == [.needsYou, .running])
        #expect(finished.entries(open: .finished) == [.needsYou, .running, .finished])
        #expect(finished.offersFinishedLink(for: .needsYou))
        #expect(finished.offersFinishedLink(for: .running))
        #expect(finished.offersFinishedLink(for: .verify))
        #expect(!finished.offersFinishedLink(for: .finished))
        let verifying = ActionTrayContent(split([todo("check", supervision: "user_check")]))
        #expect(verifying.entries(open: nil) == [.needsYou, .running, .verify])
        #expect(verifying.count(.verify) == 1)
        #expect(verifying.count(.needsYou) == 0)
    }

    /// A task waiting for a decision or review is only in Needs You; once answered it is back in In Progress.
    @Test func taskWaitingForADecisionIsOnlyInNeedsYou() {
        let waiting = split([todo("review", agent: "w", supervision: "pending_review"),
                             todo("decide", agent: "d", ask: ["verdict": "Pick a cache", "asked_at": iso(2), "outcome": "decide"])],
                            [session("w", "idle"), session("d", "idle")])
        #expect(Set(ids(waiting.needsYou)) == ["task:review", "task:decide"])
        #expect(waiting.running.isEmpty)
        let answered = split([todo("review", agent: "w", supervision: "")], [session("w", "working")])
        #expect(answered.needsYou.isEmpty)
        #expect(ids(answered.running) == ["task:review"])
    }

    /// A running task is only in In Progress, and its agent is not a row of its own.
    @Test func runningTaskWithoutItsAgent() {
        let r = split([todo("run", agent: "w")], [session("w", "working", todo: "run")])
        #expect(ids(r.running) == ["task:run"])
        #expect(r.needsYou.isEmpty)
        #expect(r.running.first == .task(id: "run", status: .working, agents: 1))
    }

    /// A to-do nobody dispatched stays open and counted, with the not-started rank; a real pending start keeps that rank too.
    @Test func plainTodosKeepTheirOpenRowsAndNotStartedRank() {
        let own = todo("own", origin: "")
        let leader = todo("leader")
        var pending = todo("pending")
        pending.planID = "plan-not-loaded"
        let working = todo("working", agent: "w")
        let r = split([own, leader, pending, working], [session("w", "working", todo: "working")])
        #expect(r.needsYou.isEmpty)
        #expect(Set(ids(r.running)) == ["task:own", "task:leader", "task:pending", "task:working"])
        #expect(r.running.contains(.task(id: "own", status: .notStarted, agents: 0)))
        #expect(r.running.contains(.task(id: "leader", status: .notStarted, agents: 0)))
        #expect(r.running.contains(.task(id: "pending", status: .notStarted, agents: 0)))
        #expect(r.running.contains(.task(id: "working", status: .working, agents: 1)))
        #expect(ActionTrayContent(r).count(.running) == 4)
        for task in [own, leader, pending] {
            #expect(AssistantEntries.rank(task, .notStarted) == AssistantEntries.Status.notStarted.rank)
            #expect(AssistantEntries.rank(task, .notStarted) != AssistantEntries.Status.working.rank)
        }
        #expect(AssistantEntries.rank(working, .working) == AssistantEntries.Status.working.rank)
    }

    /// The web's startInFlight (#7552): plan_id is enough before its plan loads; a takeover may have none.
    @Test func startInFlightMatchesTheWebContract() {
        let own = todo("own", origin: "")
        #expect(!AssistantEntries.startInFlight(own, plans: [:])) // todo_create: no plan, dispatch or error

        var direct = todo("direct")
        direct.planID = "plan-not-loaded"
        #expect(AssistantEntries.startInFlight(direct, plans: [:]))
        #expect(AssistantEntries.startInFlight(direct, plans: ["loaded": takeoverPlan("loaded", .started, todoID: direct.id)]))

        for state in [TaskPlan.State.open, .started] {
            let taking = takeoverPlan("taking-\(state)", state, todoID: own.id)
            #expect(AssistantEntries.startInFlight(own, plans: [taking.id: taking]), "a \(state) takeover starts without plan_id")
        }
        let dismissed = takeoverPlan("dismissed", .dismissed, todoID: own.id)
        #expect(!AssistantEntries.startInFlight(own, plans: [dismissed.id: dismissed]))
        let unrelated = takeoverPlan("unrelated", .started, todoID: "another-todo")
        #expect(!AssistantEntries.startInFlight(own, plans: [unrelated.id: unrelated]))

        var failed = own
        failed.startError = "launcher not found"
        #expect(!AssistantEntries.startInFlight(failed, plans: [:]))
        var legacy = direct
        legacy.planID = "failed"
        let failedPlan = takeoverPlan("failed", .started, todoID: legacy.id, error: "rpc: connection closed")
        #expect(!AssistantEntries.startInFlight(legacy, plans: [failedPlan.id: failedPlan]))
        let failedTakeover = takeoverPlan("failed-takeover", .started, todoID: own.id, error: "launcher not found")
        #expect(!AssistantEntries.startInFlight(own, plans: [failedTakeover.id: failedTakeover]))
        var done = direct
        done.doneAt = now
        #expect(!AssistantEntries.startInFlight(done, plans: [:]))
    }

    @Test func transientReplacementWithTurnErrorOutranksOldInterruption() {
        let staleInvalid = session("old", "idle", turnError: "Context unavailable", turnErrorKind: "unrecoverable", workOn: "transient")
        let invalidOnly = todo("invalid", agent: "old")
        #expect(AssistantEntries.todoStatus(invalidOnly, lookup: TodosLogic.makeSessionLookup([staleInvalid])) == .interrupted)

        let old = session("old", "idle", turnError: "Context unavailable", turnErrorKind: "unrecoverable")
        let replacement = session("replacement", "idle", turnError: "API Error: 503 Service Unavailable",
                                  turnErrorKind: "transient", workOn: "transient")
        let item: TodoItem = decode([
            "id": "t", "title": "task t", "origin": "main", "created_at": iso(30), "updated_at": iso(30),
            "agents": [
                ["machine_id": "mac", "session_id": "old", "linked_at": iso(30)],
                ["machine_id": "mac", "session_id": "replacement", "linked_at": iso(30)],
            ],
        ])
        #expect(AssistantEntries.todoStatus(item, lookup: TodosLogic.makeSessionLookup([old, replacement])) == .waiting)
    }

    /// A task's agent asking puts the task (not the agent) in Needs You, and only there.
    @Test func taskAgentQuestionIsTheTasksRow() {
        let r = split([todo("t", agent: "w")], [session("w", "needs_you", todo: "t")], asks: [ask("ix", session: "w")])
        #expect(ids(r.needsYou) == ["task:t"])
        #expect(r.running.isEmpty)
    }

    /// One home per request (docs/design/DESIGN_SYSTEM.md 4.8, #7532, the web's #7490): an Agent several to-dos list asks
    /// under the to-do the hub ties its session to; the others are In Progress, so one approval is one row, counted once.
    @Test func agentSeveralTodosListAsksUnderItsTiedTodo() {
        let r = split([todo("cache", agent: "w"), todo("release", agent: "w"), todo("tests", agent: "w")],
                      [session("w", "needs_you", todo: "release")], asks: [ask("ix", session: "w")])
        #expect(ids(r.needsYou) == ["task:release"])
        #expect(Set(ids(r.running)) == ["task:cache", "task:tests"])
        #expect(r.running.allSatisfy { if case .task(_, let status, _) = $0 { status == .working } else { false } })
        #expect(ActionTrayContent(r).count(.needsYou) == 1)
    }

    /// With no to-do tied, the first that lists the Agent in the web's slot order (oldest card first) is its home, though
    /// the bar passes the to-dos newest first.
    @Test func agentSeveralTodosListAsksUnderTheFirstWhenNoneIsTied() {
        let r = split([todo("tests", agent: "w", at: 10), todo("cache", agent: "w", at: 40)], [session("w", "needs_you")],
                      asks: [ask("ix", session: "w")])
        #expect(ids(r.needsYou) == ["task:cache"])
        #expect(ids(r.running) == ["task:tests"])
    }

    /// Another to-do that lists the Agent stays in Needs You for a decision of its own, without the Agent's card.
    @Test func otherListerKeepsItsOwnDecision() {
        let decide = todo("tests", agent: "w", ask: ["verdict": "Which framework?", "asked_at": iso(2), "outcome": "decide"])
        let r = split([todo("release", agent: "w"), decide], [session("w", "needs_you", todo: "release")],
                      asks: [ask("ix", session: "w")])
        // the Agent asks under its home; the other row is the to-do's decision, not waiting on the Agent
        #expect(r.needsYou == [.task(id: "release", status: .needsYou, agents: 1), .task(id: "tests", status: .working, agents: 1)])
        #expect(r.running.isEmpty)
        #expect(ActionTrayContent(r).count(.needsYou) == 2)
    }

    /// A manual Agent (no task) asking is only in Needs You; one at work only in In Progress; elsewhere than the main
    /// conversation neither is a row.
    @Test func manualAgentsAreRowsOfTheMainConversation() {
        let sessions = [session("m-ask", "needs_you"), session("m-work", "working"), session("m-idle", "idle")]
        let r = split([], sessions, asks: [ask("ix", session: "m-ask")])
        #expect(ids(r.needsYou) == ["agent:mac/m-ask"])
        #expect(ids(r.running) == ["agent:mac/m-work"])
        let side = split([], sessions, asks: [ask("ix", session: "m-ask")], conversation: "side")
        #expect(side.needsYou.isEmpty && side.running.isEmpty)
    }

    /// An Agent linked to a to-do made by hand (no origin) is that to-do's row in the main conversation, never a second
    /// row of its own; once the to-do is done the Agent is a row again.
    @Test func agentOfAHandMadeTodoIsFoldedIntoItsRow() {
        let manual = todo("photos", agent: "p", origin: "")
        let r = split([manual], [session("p", "needs_you", todo: "photos")], asks: [ask("ix", session: "p")])
        #expect(ids(r.needsYou) == ["task:photos"])
        #expect(r.running.isEmpty)
        let working = split([manual], [session("p", "working", todo: "photos")])
        #expect(ids(working.running) == ["task:photos"])
        let done = split([todo("photos", agent: "p", origin: "", done: true)], [session("p", "working", todo: "photos")])
        #expect(ids(done.running) == ["agent:mac/p"])
    }

    /// Finished things are in neither entry; the ones handed out in the last day are under Finished (#10922).
    @Test func finishedThingsAreInNeither() {
        let r = split([todo("done", agent: "a", done: true), todo("accepted", agent: "b", done: true, supervision: "accepted")],
                      [session("a", "idle"), session("b", "idle")],
                      plans: [plan("started", .started, tasks: 2, at: 5), plan("dropped", .dismissed, tasks: 1, at: 4)])
        #expect(r.needsYou.isEmpty)
        #expect(r.running.isEmpty)
        #expect(r.shelved.isEmpty)
        // the same moment: by id, as on the web and Android
        #expect(r.finished.map(\.id) == ["task:accepted", "task:done"])
    }

    /// Finished (#10922) lists the handed-out tasks that finished in the last day, seen or not, newest finished first, and
    /// counts them; the ones nobody opened since they finished are new. One closed 24 hours ago or more, a to-do made by
    /// hand and another conversation's work are not in it, and none of it is in Needs You or In Progress.
    @Test func finishedListsTheLastDaySeenOrNot() {
        var older = todo("older", agent: "a", done: true)
        older.doneAt = now - 3 * 60
        let newer = todo("newer", agent: "b", done: true)
        var seen = todo("seen", agent: "c", done: true)
        seen.seenAt = now
        var stale = todo("stale", agent: "d", done: true)
        stale.doneAt = now - 48 * 3600
        var day = todo("day", agent: "f", done: true)
        day.doneAt = now - 24 * 3600
        var almost = todo("almost", agent: "g", done: true)
        almost.doneAt = now - 24 * 3600 + 1
        let byHand = todo("byHand", agent: "e", origin: "", done: true)
        let r = split([older, newer, seen, stale, day, almost, byHand], ["a", "b", "c", "d", "e", "f", "g"].map { session($0, "idle") })
        #expect(r.finished.map(\.id) == ["task:newer", "task:seen", "task:older", "task:almost"])
        #expect(r.finished.map(\.fresh) == [true, false, true, true])
        #expect(r.finished.first?.at == newer.doneAt)
        #expect(r.needsYou.isEmpty && r.running.isEmpty && r.shelved.isEmpty)
        let content = ActionTrayContent(r)
        #expect(content.finished.map(\.id) == ["task:newer", "task:seen", "task:older", "task:almost"])
        #expect(content.count(.finished) == 3, "Finished counts the rows nobody opened yet (#25668), the seen one is listed, not counted")
        #expect(content.count(.running) == 0)
        // opening the new one keeps it, as seen
        var opened = newer
        opened.seenAt = now
        #expect(split([opened], [session("b", "idle")]).finished.map { [$0.id, "\($0.fresh)"] } == [["task:newer", "false"]])
        // another conversation lists only the finished work it handed out
        #expect(split([newer], [session("b", "idle")], conversation: "side").finished.isEmpty)
    }

    /// Seeing an unaccepted delivery clears only Finished's new marker; it stays open and awaiting review (#5732).
    @Test func seenAwaitingReviewStaysOpenButIsNotNewInFinished() {
        var delivered = todo("delivered")
        delivered.delivery = .init(state: "live", at: now - 2 * 3600)
        let unseen = TodoTriageLogic.triage(delivered, lookup: nil, now: now)
        #expect(unseen.section == .justDone && unseen.rule == .finishedUnseen)
        #expect(AssistantEntries.showsJustFinished(delivered, unseen, now: now))

        delivered.seenAt = now
        let seen = TodoTriageLogic.triage(delivered, lookup: nil, now: now)
        #expect(seen.section == .justDone && seen.rule == .finishedUnseen)
        #expect(!AssistantEntries.showsJustFinished(delivered, seen, now: now))
    }

    /// Interruptions keep their own urgency even on an accepted or review-pending task; usage limits remain at rest for
    /// acceptance, but do not masquerade as an ordinary awaiting-review follow-up (#5732).
    @Test func activeErrorsKeepTheirRankAcrossReviewStates() {
        var accepted = todo("accepted", agent: "a", supervision: "accepted")
        accepted.supervision?.reviews = [.init(verdict: "accepted")]
        let pending = todo("pending", agent: "p", supervision: "pending_review")
        let interruptedA = errorSession("a"), interruptedP = errorSession("p")
        let limitedA = errorSession("a", kind: "usage_limit"), limitedP = errorSession("p", kind: "usage_limit")
        let interruptedAccepted = AssistantEntries.todoStatus(accepted, lookup: { _, _ in interruptedA })
        #expect(interruptedAccepted == .interrupted)
        #expect(AssistantEntries.rank(accepted, interruptedAccepted) == 1)
        let interruptedPending = AssistantEntries.todoStatus(pending, lookup: { _, _ in interruptedP })
        #expect(interruptedPending == .interrupted)
        #expect(AssistantEntries.rank(pending, interruptedPending) == 1)
        let limitedAccepted = AssistantEntries.todoStatus(accepted, lookup: { _, _ in limitedA })
        #expect(limitedAccepted == .usageLimit)
        #expect(AssistantEntries.rank(accepted, limitedAccepted) == 8)
        let limitedPending = AssistantEntries.todoStatus(pending, lookup: { _, _ in limitedP })
        #expect(limitedPending == .usageLimit)
        #expect(AssistantEntries.rank(pending, limitedPending) == 1.5)
    }

    @Test(arguments: ["decide", "cannot"])
    func acceptedOwnerDecisionKeepsNeedsYouRank(outcome: String) {
        var accepted = todo("accepted", agent: "a", supervision: "accepted",
                            ask: ["verdict": "Choose the rollout", "asked_at": iso(2), "outcome": outcome])
        accepted.supervision?.reviews = [.init(verdict: "accepted")]
        #expect(accepted.waitsForOwner)
        #expect(AssistantEntries.rank(accepted, .followUp) == 0)
        let result = split([accepted], [session("a", "idle")])
        #expect(ids(result.needsYou) == ["task:accepted"])
        #expect(result.running.isEmpty)
    }

    @Test(arguments: ["decide", "cannot"])
    func acceptedDismissedOwnerDecisionRestoresAcceptedRank(outcome: String) {
        var accepted = todo("accepted", agent: "a", supervision: "accepted",
                            ask: ["verdict": "Choose the rollout", "asked_at": iso(2), "outcome": outcome])
        accepted.supervision?.reviews = [.init(verdict: "accepted")]
        accepted.decisionReview = DecisionReview(reviewAt: iso(2), dismissalID: "dismiss-current-round")
        #expect(accepted.decisionDismissed)
        #expect(!accepted.waitsForOwner)
        #expect(AssistantEntries.rank(accepted, .followUp) == 8)
    }

    private func plan(_ id: String, _ state: TaskPlan.State, tasks: Int, at: Double) -> TaskPlan {
        TaskPlan(id: id, conversation: "main", tasks: (0..<tasks).map { PlanTask(title: "task \($0)", prompt: "p", machine: "mac", cwd: "/demo") },
                 state: state, createdAt: now - at * 60)
    }

    private func takeoverPlan(_ id: String, _ state: TaskPlan.State, todoID: String, error: String? = nil) -> TaskPlan {
        TaskPlan(id: id, conversation: "main", tasks: [PlanTask(title: "task \(todoID)", prompt: "p", machine: "mac", cwd: "/demo",
                                                               todoID: todoID, error: error)], state: state, createdAt: now)
    }

    /// Slots with no to-do yet keep their existing rows: an open plan waits in Needs You, never as invented open to-dos.
    @Test func planSlotsWithoutTodosKeepTheirExistingRows() {
        let waiting = plan("waiting", .open, tasks: 2, at: 3)
        let started = plan("started", .started, tasks: 1, at: 2)
        let dismissed = plan("dismissed", .dismissed, tasks: 1, at: 1)
        let r = split([], plans: [waiting, started, dismissed])
        #expect(r.needsYou == [.plan(id: "waiting")])
        #expect(r.running.isEmpty && r.shelved.isEmpty)
        let content = ActionTrayContent(r)
        #expect(content.count(.needsYou) == 1)
        #expect(content.count(.running) == 0)
    }

    /// A plan waiting for Start is one row whatever its task count; a message card waits until sent, filed or put off.
    @Test func plansAndMessagesNeedYou() {
        let card: FeedItem = decode(["id": "f1", "conversation": "main", "at": iso(2), "kind": "message", "ref": "lark:1",
                                     "body": ["text": "Can we ship today?", "draft": "Yes, after lunch."]])
        let r = split([], plans: [plan("p", .open, tasks: 3, at: 3)], feed: [card])
        #expect(ids(r.needsYou) == ["plan:p", "message:f1"])
        #expect(r.needsYou.last == .message(feedID: "f1", itemID: "lark:1"))
        let later = split([], plans: [plan("p", .open, tasks: 3, at: 3)], feed: [card], waits: { _ in false })
        #expect(ids(later.needsYou) == ["plan:p"])
    }

    /// The conversation's own cards come first in Needs You and are counted; the trays' counts are their rows.
    @Test func ownCardsComeFirstAndCount() {
        let r = split([todo("t", agent: "w")], [session("w", "needs_you", todo: "t")], asks: [ask("ix", session: "w")])
        let content = ActionTrayContent(r, asks: [.init(id: "own", title: "Send the mail?")])
        #expect(content.needsYou.map(\.id) == ["ask:own", "task:t"])
        #expect(content.count(.needsYou) == 2)
        #expect(content.count(.running) == 0)
    }

    @Test func directWaitingKeepsOnlyCurrentDirectQuestionsAndOwnerAuthorizations() {
        let direct = [ask("question", session: "w"), card("form", "elicitation"), card("owner", "permission", owner: true)]
        for included in direct {
            #expect(Supervision.directUserRequest(included))
            let result = split([], [session("w", "needs_you")], asks: [included], direct: true)
            #expect(ids(result.needsYou) == ["agent:mac/w"])
            #expect(ActionTrayContent(result).count(.needsYou) == result.needsYou.count)
        }
        let excluded = [card("permission", "permission"), card("plan", "plan"), card("screen", "screen"),
                        card("delegating", "question", delegating: true)]
        for card in excluded {
            #expect(!Supervision.directUserRequest(card))
            let result = split([], [session("w", "needs_you")], asks: [card], direct: true)
            #expect(result.needsYou.isEmpty)
            // Filtering Needs You must not reclassify the same Agent as ordinary running work.
            #expect(result.running.isEmpty)
        }
        let task = split([todo("t", agent: "w")], [session("w", "needs_you", todo: "t")],
                         asks: direct + excluded, direct: true)
        #expect(ids(task.needsYou) == ["task:t"])
        #expect(task.running.isEmpty)
    }

    @Test func directWaitingExcludesUnstartedFailedGenericAndSupervisorRowsWithoutMovingThem() {
        let card: FeedItem = decode(["id": "draft", "conversation": "main", "at": iso(2), "kind": "message", "ref": "lark:1",
                                     "body": ["text": "Synthetic draft"]])
        // a plan waiting for Start is the owner's own decision: Main lists it, a Health plan stays in Health
        var health = plan("health", .open, tasks: 1, at: 1)
        health.conversation = "health-chat"
        health.space = "health"
        var spacePlan = plan("space", .open, tasks: 1, at: 3)
        spacePlan.conversation = "notes-chat"
        spacePlan.space = "zz-notes"
        let draftOnly = split([], plans: [plan("unstarted", .open, tasks: 1, at: 2), health, spacePlan], feed: [card], direct: true)
        #expect(Set(ids(draftOnly.needsYou)) == ["plan:unstarted", "plan:space", "message:draft"])

        var failed = todo("failed")
        failed.startError = "Synthetic failed start"
        failed.doneAt = now - 60
        let interruptedTask = todo("interrupted", agent: "i")
        let interruptedSession = session("i", "idle", turnError: "Synthetic interruption", turnErrorKind: "unrecoverable")
        let acknowledgement = todo("ack", ask: ["verdict": "Finished", "asked_at": iso(2), "outcome": "done"])
        let doneAcceptance = todo("done-acceptance", done: true,
                                  ask: ["verdict": "Historical acceptance", "asked_at": iso(2)])
        let supervisor = todo("supervisor", agent: "s", supervision: "pending_review")
        let result = split([failed, interruptedTask, acknowledgement, doneAcceptance, supervisor],
                           [interruptedSession, session("s", "idle")], direct: true)
        #expect(result.needsYou.isEmpty)
        #expect(result.running.isEmpty)
    }

    @Test func directWaitingKeepsQuestionsDecisionsAcceptanceAndHeldDeliveryWithOneRowEach() {
        let acceptance = todo("acceptance", ask: ["verdict": "Please accept this delivery", "asked_at": iso(2)])
        let decision = todo("decision", ask: ["verdict": "Choose a rollout", "asked_at": iso(2), "outcome": "decide"])
        let needsUser = todo("needs-user", supervision: "needs_user")
        let userCheck = todo("user-check", supervision: "user_check")
        let userCheckDecision = todo("user-check-decide", supervision: "user_check",
                                     ask: ["verdict": "Choose target env", "asked_at": iso(2), "outcome": "decide"])
        var delivery = todo("delivery")
        delivery.delivery = TodoDelivery(state: "off", unblock: "user")
        let result = split([acceptance, decision, needsUser, userCheck, userCheckDecision, delivery], direct: true)
        #expect(Set(ids(result.needsYou)) == ["task:acceptance", "task:decision", "task:needs-user", "task:user-check-decide", "task:delivery"])
        #expect(ids(result.verify) == ["task:user-check"])
        let tray = ActionTrayContent(result)
        #expect(tray.count(.needsYou) == tray.rows(.needsYou).count)
        #expect(tray.count(.needsYou) == 5)
        #expect(tray.count(.verify) == 1)
        let dismissed = split([decision, userCheck, delivery], direct: true, hidden: { _ in true })
        #expect(ids(dismissed.needsYou) == ["task:delivery"])
        #expect(dismissed.verify.isEmpty)
        #expect(dismissed.running.isEmpty)
    }

    @Test func directRuleAppliesOnlyToTheMainConversation() {
        let side = split([todo("review", agent: "w", origin: "side", supervision: "pending_review")], [session("w", "idle")],
                         conversation: "side", direct: true)
        #expect(ids(side.needsYou) == ["task:review"])
    }

    /// #42750: the Core list summary already says `needs_you` / `ask_pending` even when the rich detail (`ask`,
    /// `supervision`) has not been fetched yet, or its `updated_at` is frozen. The task must stay in Needs You in the
    /// main conversation and in the task's owning/supervising conversation.
    @Test func coreWaitingSummaryKeepsTaskInNeedsYouBeforeDetailLoads() throws {
        let main = try coreWaitingTodo("core-main", origin: "main")
        let mainResult = split([main], direct: true)
        #expect(ids(mainResult.needsYou) == ["task:core-main"])

        let owning = try coreWaitingTodo("core-origin", origin: "side")
        let sideResult = split([owning], conversation: "side")
        #expect(ids(sideResult.needsYou) == ["task:core-origin"])

        // The supervisor identity (not origin) routes the task into the supervising conversation; its stale review
        // state must not be required for the tray to hold it.
        let supervised: TodoItem = try decodeJSON(#"""
        {"id":"core-sup","title":"Supervised","origin":"main",
         "phase":"needs_you","ask_pending":true,
         "needs":{"kind":"decision","since":"\#(iso(2))"},
         "updated_at":"\#(iso(30))",
         "supervision":{"supervisor":"side","state":"ongoing","round":1}}
        """#)
        let supervisorResult = split([supervised], conversation: "side")
        #expect(ids(supervisorResult.needsYou) == ["task:core-sup"])
    }

    /// A later decision round with a new `needs.since` but unchanged `updated_at` and no loaded ask still stays.
    @Test func nextDecisionRoundStaysInNeedsYouWithFrozenUpdatedAt() throws {
        let secondRound = try coreWaitingTodo("core-round", sinceMinutesAgo: 2)
        let result = split([secondRound], direct: true)
        #expect(ids(result.needsYou) == ["task:core-round"])
    }

    /// The derived Needs-You view backs the legacy tray rule when the narrow row omits the Core scalars; the direct
    /// main-conversation rule relies on the authoritative scalars rather than a runtime-card view.
    @Test func awaitsDecisionHonorsCoreScalarsAndDerivedView() throws {
        let scalars = try coreWaitingTodo("core-scalars")
        #expect(AssistantEntries.awaitsDecision(scalars, now: now))
        #expect(AssistantEntries.directUserDecision(scalars))

        var viewOnly = todo("view-only")
        viewOnly.corePhase = nil
        viewOnly.askPending = nil
        let needsYou = TodoSummary(phase: .needsYou, section: .needsYou, reason: .agentAsks)
        let viewResult = split([viewOnly], views: ["view-only": needsYou])
        #expect(ids(viewResult.needsYou) == ["task:view-only"])

        // A calm user_check that the hub did not mark urgent stays in To Verify, out of Needs You.
        var calm = todo("calm", supervision: "user_check")
        calm.corePhase = "pending_review"
        calm.askPending = false
        #expect(!AssistantEntries.awaitsDecision(calm, now: now))
        #expect(!AssistantEntries.directUserDecision(calm))
        let result = split([calm], direct: true)
        #expect(ids(result.needsYou).isEmpty)
        #expect(ids(result.verify) == ["task:calm"])
    }

    /// #43128 follow-up P2: a cold Core summary, or a failed detail read, can carry `phase: pending_review` and
    /// `ask_pending: true` before its supervision/ask detail loads. With no loaded review state or ask the row is the
    /// calm To Verify bucket, never Needs You: the narrow pending scalar must not outrank the verify placement.
    @Test func coldPendingReviewUserCheckStaysInVerifyBeforeDetail() throws {
        let cold: TodoItem = try decodeJSON(#"""
        {"id":"cold-check","title":"Cold check","origin":"main",
         "created_at":"\#(iso(30))","updated_at":"\#(iso(30))",
         "phase":"pending_review","ask_pending":true,
         "needs":{"kind":"decision","since":"\#(iso(2))"}}
        """#)
        #expect(cold.supervision == nil)
        #expect(cold.ask == nil)
        #expect(cold.reviewState == nil)

        #expect(!AssistantEntries.coreAwaitsDecision(cold))
        #expect(!AssistantEntries.awaitsDecision(cold, now: now))
        #expect(AssistantEntries.isCalmUserCheck(cold))

        for direct in [false, true] {
            let result = split([cold], direct: direct)
            #expect(ids(result.needsYou).isEmpty, "direct=\(direct) must not promote a cold verify row")
            #expect(ids(result.verify) == ["task:cold-check"], "direct=\(direct)")
        }

        // The Core-derived view files this phase in To Verify as well; feeding it back keeps the same placement.
        let derived = CoreTaskViewBuilder.view(for: cold)
        #expect(derived.reason == .verify)
        let viewed = split([cold], views: ["cold-check": derived])
        #expect(ids(viewed.needsYou).isEmpty)
        #expect(ids(viewed.verify) == ["task:cold-check"])
    }

    private func coreWaitingTodo(_ id: String, origin: String = "main",
                                 sinceMinutesAgo: Double = 2) throws -> TodoItem {
        var item: TodoItem = try decodeJSON(#"""
        {"id":"\#(id)","title":"\#(id)","origin":"\#(origin)","updated_at":"\#(iso(30))",
         "phase":"needs_you","ask_pending":true,
         "needs":{"kind":"decision","since":"\#(iso(sinceMinutesAgo))"}}
        """#)
        item.ask = nil
        item.supervision = nil
        return item
    }

    @Test func emptyConversationCountsNothing() {
        let content = ActionTrayContent(split([]))
        #expect(content.finished.isEmpty)
        for tray in ActionTray.allCases {
            #expect(content.rows(tray).isEmpty)
            #expect(content.count(tray) == 0)
        }
    }

    private func height(_ view: some View, _ size: DynamicTypeSize) -> CGFloat {
        let r = ImageRenderer(content: view.fixedSize().environment(\.dynamicTypeSize, size))
        r.scale = 1
        return r.cgImage.map { CGFloat($0.height) } ?? 0
    }

    /// Every look of the bar's entries is exactly as tall as the dock's All and its pills, at every text size.
    @Test(arguments: [DynamicTypeSize.large, .xxxLarge, .accessibility2])
    func entriesAreAsLowAsTheDock(size: DynamicTypeSize) {
        let all = height(Text("All 7").dockCapsule(), size)
        let pill = height(DockPillLabel(title: "Fix the widget", state: .working, waiting: false) {
            StatusDot(state: .working, size: Theme.Size.dot)
        }, size)
        #expect(all > 0)
        #expect(abs(all - pill) <= 1, "All \(all) pt, a pill \(pill) pt")
        for look in [DockCapsule.Look.plain, .active, .selected] {
            let entry = height(HStack(spacing: Theme.Space.xs) {
                ActionBarEntryMark(kind: .working)
                Text("In Progress")
                Text("3").monospacedDigit()
            }.dockCapsule(look), size)
            #expect(abs(entry - all) <= 1, "\(look) is \(entry) pt, All \(all) pt at \(size)")
        }
    }

    /// At the default text size the capsule is the caption's line (footnote, 13 pt) plus 6 pt above and below: 28 pt
    /// for Latin text, nowhere near the 44 pt tap-target buttons the bar must not become.
    @Test func defaultCapsuleIsTheCaptionLineAndItsPadding() {
        let h = height(Text("Needs You").dockCapsule(), .large)
        let line = UIFont.preferredFont(forTextStyle: .footnote, compatibleWith: UITraitCollection(preferredContentSizeCategory: .large)).lineHeight
        #expect(abs(h - (line + 2 * Theme.Space.sm)) <= 1, "\(h) pt for a \(line) pt line")
        #expect(h < Theme.Size.tapTarget)
    }

    /// Superseded failed starts (by active replacement or server `.superseded` view outside the window) never appear in
    /// Needs You, In Progress, Starting, Shelved, or Finished; an unrelated failed sibling in the same plan still waits
    /// in Needs You (#21809).
    @Test func supersededFailedStartsLeaveNeedsYouInProgressStartingAndFinished() {
        var failedSameWork = todo("f-same", at: 20)
        failedSameWork.title = "Migrate auth tokens"
        failedSameWork.planID = "plan-mix"
        failedSameWork.startError = "computer offline"

        var activeReplacement = todo("a-same", agent: "w1", at: 10)
        activeReplacement.title = "Migrate auth tokens"

        var failedSibling = todo("f-sibling", at: 20)
        failedSibling.title = "Update billing alerts"
        failedSibling.planID = "plan-mix"
        failedSibling.startError = "computer offline"

        var serverSuperseded = todo("f-server", at: 15)
        serverSuperseded.title = "Rebuild search index"
        serverSuperseded.startError = "computer offline"

        var scalarSuperseded = todo("f-scalar", at: 15)
        scalarSuperseded.title = "Refresh project index"
        scalarSuperseded.startError = "computer offline"
        scalarSuperseded.failedStartSuperseded = true

        let views: [String: TodoSummary] = [
            "f-server": TodoSummary(
                phase: .done,
                section: .done,
                reason: .superseded,
                line: TodoLine(key: "superseded", args: ["todo_id": "outside_cover", "todo_title": "Rebuild search index v2"]),
                rank: 0
            ),
        ]

        let result = AssistantEntries.split(
            conversation: "main",
            main: "main",
            todos: [failedSameWork, activeReplacement, failedSibling, serverSuperseded, scalarSuperseded],
            sessions: [session("w1", "working", todo: "a-same")],
            interactions: [],
            plans: [:],
            feed: [],
            now: now,
            views: views
        )

        #expect(ids(result.needsYou) == ["task:f-sibling"])
        #expect(ids(result.running) == ["task:a-same"])
        #expect(result.shelved.isEmpty)
        #expect(result.finished.isEmpty)
        #expect(!result.starting.contains("f-same"))
        #expect(!result.starting.contains("f-server"))
        #expect(!result.starting.contains("f-scalar"))

        // Covered/skipped plan tasks are never reported as startInFlight or failed.
        let coveredTask = PlanTask(
            title: "Already running",
            prompt: "Work",
            machine: "mac",
            cwd: "/code",
            todoID: "t-skipped",
            error: "pre-admission overlap",
            skipped: true,
            coveredBy: PlanTaskCoveredBy(todoId: TodoID("a-same"), todoTitle: "Migrate auth tokens")
        )
        let skippedPlan = TaskPlan(id: "plan-skip", conversation: "main", tasks: [coveredTask], state: .started)
        var skippedTodo = todo("t-skipped", at: 5)
        skippedTodo.planID = "plan-skip"
        #expect(!AssistantEntries.startInFlight(skippedTodo, plans: [skippedPlan.id: skippedPlan]))
        #expect(AssistantEntries.status(skippedTodo, lookup: nil, plans: [skippedPlan.id: skippedPlan]) == .notStarted)
    }

    @Test func directionTrayAttributionMatchesEffectiveAndExplicitDirection() {
        let needsUser: TodoItem = decode([
            "id": "t-needs",
            "title": "Approve rollout",
            "origin": "main",
            "effective_direction_id": "dir-1",
            "created_at": iso(20),
            "updated_at": iso(5),
            "supervision": ["supervisor": "main", "state": "needs_user"],
            "ask": ["outcome": "decide", "verdict": "Choose rollout option", "asked_at": iso(5)],
        ])
        let userCheck: TodoItem = decode([
            "id": "t-verify",
            "title": "Verify release",
            "origin": "other-chat",
            "effective_direction_id": "dir-1",
            "created_at": iso(25),
            "updated_at": iso(3),
            "supervision": ["supervisor": "main", "state": "user_check"],
            "ask": ["verdict": "Please verify", "asked_at": iso(3)],
        ])
        let explicitDir: TodoItem = decode([
            "id": "t-explicit",
            "title": "Explicit direction work",
            "origin": "main",
            "direction_id": "dir-2",
            "created_at": iso(15),
            "updated_at": iso(2),
            "agents": [["machine_id": "mac", "session_id": "w1", "linked_at": iso(15)]],
        ])

        #expect(AssistantEntries.belongsToConversation(needsUser, conversation: "dir-1"))
        #expect(AssistantEntries.belongsToConversation(userCheck, conversation: "dir-1"))
        #expect(!AssistantEntries.belongsToConversation(needsUser, conversation: "dir-2"))
        #expect(AssistantEntries.belongsToConversation(explicitDir, conversation: "dir-2"))
        #expect(!AssistantEntries.belongsToConversation(explicitDir, conversation: ""))

        let dir1 = split([needsUser, userCheck, explicitDir], [session("w1", "working", todo: "t-explicit")], conversation: "dir-1")
        #expect(ids(dir1.needsYou) == ["task:t-needs"])
        #expect(ids(dir1.verify) == ["task:t-verify"])
        #expect(dir1.running.isEmpty)

        let dir2 = split([needsUser, userCheck, explicitDir], [session("w1", "working", todo: "t-explicit")], conversation: "dir-2")
        #expect(dir2.needsYou.isEmpty)
        #expect(dir2.verify.isEmpty)
        #expect(ids(dir2.running) == ["task:t-explicit"])
    }

    @Test func tasksOfConversationMatchesDirectionAndSupervisorWithoutWideningMain() {
        let byOrigin: TodoItem = decode([
            "id": "t-origin",
            "title": "Origin task",
            "origin": "dir-1",
            "created_at": iso(40),
            "updated_at": iso(40),
        ])
        let bySupervisor: TodoItem = decode([
            "id": "t-sup",
            "title": "Supervised task",
            "origin": "other",
            "supervision": ["supervisor": "dir-1", "state": "accepted"],
            "created_at": iso(30),
            "updated_at": iso(30),
        ])
        let byEffectiveDir: TodoItem = decode([
            "id": "t-eff",
            "title": "Effective direction task",
            "origin": "main",
            "effective_direction_id": "dir-1",
            "created_at": iso(20),
            "updated_at": iso(20),
        ])
        let byExplicitDir: TodoItem = decode([
            "id": "t-exp",
            "title": "Explicit direction task",
            "origin": "other",
            "direction_id": "dir-1",
            "created_at": iso(10),
            "updated_at": iso(10),
        ])
        let otherDir: TodoItem = decode([
            "id": "t-other",
            "title": "Other direction task",
            "origin": "dir-2",
            "effective_direction_id": "dir-2",
            "created_at": iso(5),
            "updated_at": iso(5),
        ])
        let todoStore = TodoStore(
            cachedTodos: [byOrigin, bySupervisor, byEffectiveDir, byExplicitDir, otherDir],
            cacheWriter: nil,
            hubListChanged: {}
        )
        let store = TasksStore(todoStore: todoStore, toast: { _ in })

        // Newest first, covering origin, supervisor, effective_direction_id, and direction_id.
        #expect(store.tasks(of: "dir-1").map(\.id) == ["t-exp", "t-eff", "t-sup", "t-origin"])
        // Main keeps everyTodo = false: unrelated tasks in dir-2 do not leak into main.
        #expect(store.tasks(of: "main").map(\.id) == ["t-eff"])
        #expect(store.tasks(of: "").isEmpty)

        // QuestionDock.cards includes direction/supervisor tasks' answerable cards, filters supervisor-held cards,
        // and keeps ID deduplication intact.
        let ownCard = DockCard(interaction: ask("ix-shared", session: "dir-1", at: 4))
        let ownHeld = DockCard(interaction: card("ix-own-held", "permission", session: "dir-1", delegating: true))
        let effAsk = ask("ix-eff", session: "w-eff", at: 3)
        let supHeld = card("ix-sup-held", "permission", session: "w-sup", delegating: true)
        let dupAsk = ask("ix-shared", session: "w-exp", at: 2)
        let otherAsk = ask("ix-other", session: "w-other", at: 1)
        let byTodo: [String: [Interaction]] = [
            "t-eff": [effAsk],
            "t-sup": [supHeld],
            "t-exp": [dupAsk],
            "t-other": [otherAsk],
        ]

        let dirCards = QuestionDock.cards(
            own: [ownCard, ownHeld],
            conversation: "dir-1",
            store: store,
            interactionsOf: { byTodo[$0.id] ?? [] }
        )
        #expect(dirCards.map(\.id) == ["ix-shared", "ix-eff"])
        #expect(dirCards.first?.task == false)
        #expect(dirCards.last?.from == "Effective direction task")
        #expect(dirCards.last?.task == true)

        let mainCards = QuestionDock.cards(
            own: [],
            conversation: "main",
            store: store,
            interactionsOf: { byTodo[$0.id] ?? [] }
        )
        #expect(mainCards.map(\.id) == ["ix-eff"])
    }
}
