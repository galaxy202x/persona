import Foundation
import Testing
@testable import Persona
import PersonaWire

/// No-agent state routing in `TaskDetailSheet` and `TasksStore.isStarting(_:)` (#40222):
/// only actively starting tasks show "Starting the agent", while superseded starts, start failures
/// (including #40210 follow-up diagnostics), pending asks, waits, completed, cancelled, and
/// not-started tasks route to their accurate presentation.
@MainActor
struct TaskSheetNoAgentTests {
    private func decode<T: Decodable>(_ json: String, as: T.Type) throws -> T {
        try JSON.decoder.decode(T.self, from: Data(json.utf8))
    }

    private func makeStore(
        todos: [TodoItem],
        views: [String: TodoSummary] = [:],
        plans: [TaskPlan] = [],
        sessions: [SessionKey: Session] = [:]
    ) -> (tasks: TasksStore, todoStore: TodoStore) {
        let todoStore = TodoStore(
            cachedTodos: todos,
            cacheWriter: nil,
            hubListChanged: {},
            v1: .on(cache: TodoViewCache(views: views))
        )
        let tasks = TasksStore(todoStore: todoStore, sessionLookup: { sessions[$0] })
        for plan in plans { tasks.received(plan) }
        return (tasks, todoStore)
    }

    private func makePlan(id: String, todoID: String, state: String, error: String? = nil) throws -> TaskPlan {
        let errorField = error.map { #","error":"\#($0)""# } ?? ""
        return try decode(#"""
        {"id":"\#(id)","conversation":"c1","state":"\#(state)",
         "tasks":[{"title":"Task","prompt":"Run","machine":"box","cwd":"/code/app","todo_id":"\#(todoID)"\#(errorField)}]}
        """#, as: TaskPlan.self)
    }

    private func makeSession(machineID: String = "box", sessionID: String = "s1") throws -> Session {
        try decode(#"""
        {"machine_id":"\#(machineID)","session_id":"\#(sessionID)","title":"Agent","cwd":"/code/app","status":"working","state":"working"}
        """#, as: Session.self)
    }

    // MARK: - TasksStore.isStarting(_:)

    @Test func isStartingRejectsPlainAndUnstartedTasksWithoutPlanOrStartingView() throws {
        let personal = try decode(#"{"id":"plain","title":"Buy milk","agents":[]}"#, as: TodoItem.self)
        let unstarted = try decode(#"{"id":"conv","title":"Draft note","origin":"c1","agents":[]}"#, as: TodoItem.self)
        let (store, todoStore) = makeStore(todos: [personal, unstarted])
        defer { todoStore.forget() }

        #expect(!store.isStarting(personal))
        #expect(!store.isStarting(unstarted))
    }

    @Test func isStartingFollowsPlanAndTakeoverLifecycle() throws {
        let withPlanID = try decode(#"{"id":"planned","title":"Planned","plan_id":"plan_unloaded","agents":[]}"#, as: TodoItem.self)
        let takeover = try decode(#"{"id":"takeover","title":"Takeover","agents":[]}"#, as: TodoItem.self)
        let failedPlanTodo = try decode(#"{"id":"failed_plan","title":"Failed plan","plan_id":"plan_err","agents":[]}"#, as: TodoItem.self)

        let openPlan = try makePlan(id: "plan_open", todoID: "takeover", state: "open")
        let errorPlan = try makePlan(id: "plan_err", todoID: "failed_plan", state: "started", error: "launcher missing")
        let (store, todoStore) = makeStore(todos: [withPlanID, takeover, failedPlanTodo], plans: [openPlan, errorPlan])
        defer { todoStore.forget() }

        #expect(store.isStarting(withPlanID))
        #expect(store.isStarting(takeover))
        #expect(!store.isStarting(failedPlanTodo))

        let dismissedPlan = try makePlan(id: "plan_open", todoID: "takeover", state: "dismissed")
        store.received(dismissedPlan)
        #expect(!store.isStarting(takeover))
    }

    @Test func isStartingPrefersAuthoritativeHubViewAndGuardsNonStartingStates() throws {
        let startingByView = try decode(#"{"id":"v_start","title":"Starting","agents":[]}"#, as: TodoItem.self)
        let notStartingByView = try decode(#"{"id":"v_rest","title":"Not starting","plan_id":"p1","agents":[]}"#, as: TodoItem.self)
        let coreIdle = try decode(#"{"id":"c_idle","title":"Someday","plan_id":"p1","phase":"idle","agents":[]}"#, as: TodoItem.self)
        let waiting = try decode(#"""
        {"id":"waiting","title":"Waiting","plan_id":"p1","agents":[],
         "wait":{"kind":"external_event","waiting_on":"Release window","reason":"Wait for deploy"}}
        """#, as: TodoItem.self)
        let withAsk = try decode(#"""
        {"id":"asking","title":"Decision","plan_id":"p1","agents":[],
         "ask":{"asked_at":"2026-12-24T08:00:00Z","outcome":"decide","verdict":"Choose one","question":"Which track?"}}
        """#, as: TodoItem.self)
        let completed = try decode(#"{"id":"done","title":"Done","plan_id":"p1","done_at":"2026-12-24T08:00:00Z","agents":[]}"#, as: TodoItem.self)
        let cancelled = try decode(#"{"id":"canceled","title":"Canceled","plan_id":"p1","cancelled_at":"2026-12-24T08:00:00Z","agents":[]}"#, as: TodoItem.self)
        let pendingReview = try decode(#"""
        {"id":"review","title":"Review","plan_id":"p1","agents":[],
         "supervision":{"supervisor":"c1","state":"pending_review"}}
        """#, as: TodoItem.self)
        let rework = try decode(#"""
        {"id":"rework","title":"Rework","plan_id":"p1","agents":[],
         "supervision":{"supervisor":"c1","state":"rework"}}
        """#, as: TodoItem.self)
        let followUpDiag = try decode(#"""
        {"id":"followup_diag","title":"Follow-up","plan_id":"p1","phase":"idle","idle":{"reason":"finished"},
         "start_error":"readonly_unsupported",
         "agents":[{"machine_id":"box","session_id":"round-1","released_at":"2026-12-24T07:00:00Z"},
                   {"machine_id":"box","session_id":"round-2","start_error":"readonly_unsupported"}]}
        """#, as: TodoItem.self)
        let liveLinked = try decode(#"""
        {"id":"live","title":"Live","plan_id":"p1",
         "agents":[{"machine_id":"box","session_id":"s1"}]}
        """#, as: TodoItem.self)

        let session = try makeSession(machineID: "box", sessionID: "s1")
        let key = SessionKey(group: "", machineID: "box", sessionID: "s1")
        let (store, todoStore) = makeStore(
            todos: [startingByView, notStartingByView, coreIdle, waiting, withAsk, completed, cancelled, pendingReview, rework, followUpDiag, liveLinked],
            views: [
                "v_start": TodoSummary(phase: .working, section: .working, reason: .starting),
                "v_rest": TodoSummary(phase: .todo, section: .todo, reason: .rest),
            ],
            sessions: [key: session]
        )
        defer { todoStore.forget() }

        #expect(store.isStarting(startingByView))
        #expect(!store.isStarting(notStartingByView))
        #expect(!store.isStarting(coreIdle))
        #expect(!store.isStarting(waiting))
        #expect(!store.isStarting(withAsk))
        #expect(!store.isStarting(completed))
        #expect(!store.isStarting(cancelled))
        #expect(!store.isStarting(pendingReview))
        #expect(store.isStarting(rework))
        #expect(!store.isStarting(followUpDiag))
        #expect(!store.isStarting(liveLinked))
    }

    // MARK: - TaskDetailSheet.resolveNoAgentContent

    @Test func resolveNoAgentContentPrioritizesSupersededStartFailureAndOpenAsk() throws {
        let decisionTodo = try decode(#"""
        {"id":"d1","title":"Pick release","agents":[],
         "ask":{"asked_at":"2026-12-24T08:00:00Z","outcome":"decide","verdict":"Choose release",
                "question":"Which track?","options":[{"label":"Canary","leads_to":"10%"},{"label":"Full","leads_to":"100%"}]}}
        """#, as: TodoItem.self)
        let ask = try #require(decisionTodo.openAsk)
        let superseded = TodoSupersededInfo(todoID: "cover", todoTitle: "Cover task", text: "Covered by Cover task")

        #expect(TaskDetailSheet.resolveNoAgentContent(
            todo: decisionTodo, state: .done, view: nil,
            superseded: superseded, startFailure: "machine offline", isStarting: true
        ) == .superseded(superseded))

        #expect(TaskDetailSheet.resolveNoAgentContent(
            todo: decisionTodo, state: .failed, view: nil,
            superseded: nil, startFailure: "launcher_missing", isStarting: true
        ) == .startFailure("launcher_missing"))

        // Pending decision without an active agent renders its interactive ask instead of "Starting the agent",
        // regardless of view section (including can_wait or nil view).
        let canWaitView = TodoSummary(phase: .waiting, section: .canWait, reason: .canWait)
        #expect(TaskDetailSheet.resolveNoAgentContent(
            todo: decisionTodo, state: .needsYou, view: canWaitView,
            superseded: nil, startFailure: nil, isStarting: false
        ) == .openAsk(ask))
        #expect(TaskDetailSheet.resolveNoAgentContent(
            todo: decisionTodo, state: .needsYou, view: nil,
            superseded: nil, startFailure: nil, isStarting: false
        ) == .openAsk(ask))
    }

    @Test func resolveNoAgentContentIgnoresEmptyAgentStartErrorAndPreservesFollowUpDiagnostic() throws {
        let emptyErr = try decode(#"""
        {"id":"empty_err","title":"Plain task",
         "agents":[{"machine_id":"box","session_id":"s1","released_at":"2026-12-24T07:00:00Z","start_error":""}]}
        """#, as: TodoItem.self)
        #expect(TaskDetailSheet.resolveNoAgentContent(
            todo: emptyErr, state: .notStarted, view: nil,
            superseded: nil, startFailure: nil, isStarting: false
        ) == .notStarted)

        let followUpDiag = try decode(#"""
        {"id":"followup","title":"Follow-up","phase":"idle","idle":{"reason":"finished"},
         "start_error":"readonly_unsupported",
         "agents":[{"machine_id":"box","session_id":"round-1","released_at":"2026-12-24T07:00:00Z"},
                   {"machine_id":"box","session_id":"round-2","start_error":"readonly_unsupported"}]}
        """#, as: TodoItem.self)
        #expect(TaskDetailSheet.resolveNoAgentContent(
            todo: followUpDiag, state: .followup, view: nil,
            superseded: nil, startFailure: "readonly_unsupported", isStarting: false
        ) == .startFailure("readonly_unsupported"))
    }

    @Test func resolveNoAgentContentSeparatesStartingFromNonStartingStates() throws {
        let plain = try decode(#"{"id":"plain","title":"Plain","agents":[]}"#, as: TodoItem.self)
        #expect(TaskDetailSheet.resolveNoAgentContent(
            todo: plain, state: .notStarted, view: nil,
            superseded: nil, startFailure: nil, isStarting: true
        ) == .starting)
        #expect(TaskDetailSheet.resolveNoAgentContent(
            todo: plain, state: .notStarted, view: nil,
            superseded: nil, startFailure: nil, isStarting: false
        ) == .notStarted)

        let waiting = try decode(#"""
        {"id":"wait","title":"Wait","agents":[],
         "wait":{"kind":"external_event","waiting_on":"Release window","reason":"Wait for deploy notice"}}
        """#, as: TodoItem.self)
        #expect(TaskDetailSheet.resolveNoAgentContent(
            todo: waiting, state: .waiting, view: nil,
            superseded: nil, startFailure: nil, isStarting: false
        ) == .waiting(detail: "Wait for deploy notice"))

        let done = try decode(#"{"id":"done","title":"Done","done_at":"2026-12-24T08:00:00Z","done_reason":"Verified","agents":[]}"#, as: TodoItem.self)
        #expect(TaskDetailSheet.resolveNoAgentContent(
            todo: done, state: .done, view: nil,
            superseded: nil, startFailure: nil, isStarting: false
        ) == .done(reason: "Verified"))

        let cancelled = try decode(#"{"id":"cancel","title":"Cancel","cancelled_at":"2026-12-24T08:00:00Z","cancelled_reason":"No longer needed","agents":[]}"#, as: TodoItem.self)
        #expect(TaskDetailSheet.resolveNoAgentContent(
            todo: cancelled, state: .done, view: nil,
            superseded: nil, startFailure: nil, isStarting: false
        ) == .cancelled(reason: "No longer needed"))

        #expect(TaskDetailSheet.resolveNoAgentContent(
            todo: plain, state: .working, view: nil,
            superseded: nil, startFailure: nil, isStarting: false
        ) == .working)

        #expect(TaskDetailSheet.resolveNoAgentContent(
            todo: plain, state: .followup, view: nil,
            superseded: nil, startFailure: nil, isStarting: false
        ) == .noActiveAgent)
    }
}
