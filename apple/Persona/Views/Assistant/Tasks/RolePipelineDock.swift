import PersonaWire
import SwiftUI

// Dual-anchor role-orchestration pipeline UI for Assistant chats (main conversation and direction/assistant chats).
// Strictly gated on `collaboration_roles` enabled: renders nothing and issues zero requests when off.
// Design rules: plain language in collapsed capsule (no raw @handle), progressive disclosure on expand, token-only styling.

nonisolated enum RolePipelineStop: String, Equatable, Sendable {
    case interrupted
    case usageLimit = "usage_limit"
    case failed
    case receiptMissing = "receipt_missing"

    /// Interrupted and failed starts read red; a usage limit or a stopped-without-receipt stage reads orange.
    var isRed: Bool { self == .interrupted || self == .failed }
}

nonisolated struct RolePipelineDockItem: Identifiable, Equatable, Sendable {
    var todo: TodoItem
    var summary: RolePipelineSummary
    var stopped: RolePipelineStop?
    /// Whether a legacy supervisor `needs_user` round is put off or dismissed on this device; not the owner's action.
    var deferredDecision: Bool = false

    var id: String { todo.id }
}

nonisolated enum RolePipelineDockLogic {
    static let maxMicroSegments = 6

    /// The server's effective state for a summary, or the raw state for an older manager that omits it.
    static func effectiveState(_ summary: RolePipelineSummary) -> RolePipelineEffectiveState {
        if let effective = summary.effectiveState { return effective }
        switch summary.state {
        case .ready: return .ready
        case .running: return .running
        case .rework: return .rework
        case .pendingReview: return .pendingReview
        case .completed: return .completed
        case .needsUser: return .needsUser
        case .cancelled: return .cancelled
        case .unknown(let raw): return .unknown(raw)
        }
    }

    static let activeEffectiveStates: Set<RolePipelineEffectiveState> = [
        .ready, .running, .rework, .pendingReview, .needsUser, .blocked, .receiptMissing, .interrupted, .usageLimit, .failed,
    ]

    /// True while the pipeline is an open collaboration run for conversation/dock/tray filters: everything except the
    /// settled states (completed, cancelled, task_waiting, closed).
    static func isOpenEffectiveState(_ state: RolePipelineEffectiveState) -> Bool {
        state != .completed && state != .cancelled && state != .taskWaiting && state != .closed
    }

    /// The single authoritative attention category of a pipeline summary. Newer managers project attention_state and
    /// owner_action_required; an older manager falls back to the same rules from effective_state and the stopped stage.
    static func attention(_ summary: RolePipelineSummary?, stopped: RolePipelineStop? = nil) -> RolePipelineAttentionState {
        guard let summary else { return .terminal }
        if let state = summary.attentionState { return state }
        let state = effectiveState(summary)
        if state == .completed || state == .cancelled || state == .closed || state == .taskWaiting { return .terminal }
        if let required = summary.ownerActionRequired { return required ? .ownerActionRequired : .autoProcessing }
        // An older manager omits attention_state and effective_state: a stage the task reports as interrupted or failed
        // still asks for the owner, matching the row that shows it.
        if summary.effectiveState == nil, let stopped, stopped.isRed { return .ownerActionRequired }
        switch state {
        case .needsUser, .blocked, .failed, .interrupted: return .ownerActionRequired
        default: return .autoProcessing
        }
    }

    static func attentionWord(_ summary: RolePipelineSummary, stopped: RolePipelineStop? = nil) -> String {
        switch attention(summary, stopped: stopped) {
        case .ownerActionRequired: return String(localized: "Needs your action")
        case .autoProcessing: return String(localized: "Auto-processing")
        default: return ""
        }
    }

    /// Who is handling an automatic run and its retry progress, from the server handler, or the current stage's role
    /// for an older manager.
    static func handlerText(_ summary: RolePipelineSummary, includeRole: Bool = true) -> String {
        let handler = summary.handler
        var base = ""
        if let handler {
            switch handler.kind {
            case .stageAgent:
                if includeRole, let role = handler.role?.rawValue, !role.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    base = String(localized: "\(roleLabel(role)) is working on it")
                } else {
                    base = String(localized: "Stage Agent is working on it")
                }
            case .supervisor: base = String(localized: "Supervisor is handling it")
            case .externalWait: base = String(localized: "Waiting on an outside step")
            case .owner: base = String(localized: "Waiting for you")
            default: break
            }
        }
        if base.isEmpty {
            let stage = currentStage(summary)
            if attention(summary) == .ownerActionRequired {
                base = String(localized: "Waiting for you")
            } else if includeRole, let role = stage?.role.rawValue, !role.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                base = String(localized: "\(roleLabel(role)) is working on it")
            } else {
                base = String(localized: "Stage Agent is working on it")
            }
        }
        if let handler, let maxRetries = handler.maxRetries, maxRetries > 0 {
            base += " · " + String(localized: "Auto retry \(handler.retryCount ?? 0)/\(maxRetries)")
        }
        return base
    }

    /// A parked or externally waiting pipeline is handled outside the dock's "needs you" count.
    static func parked(_ todo: TodoItem) -> Bool {
        if todo.supervision?.state == "parked" || todo.supervision?.parked != nil { return true }
        if todo.ask?.forBriefing == true { return true }
        if todo.wait != nil && todo.supervision?.state != "needs_user" { return true }
        return false
    }

    /// Whether the dock shows this pipeline. The server's visible_in_dock is authoritative; closed, cancelled,
    /// superseded and completed tasks never show. An older manager falls back to its effective state and the task's
    /// own closure clocks, keeping only a real failed start that closed on launch.
    static func visibleInDock(_ todo: TodoItem) -> Bool {
        guard let summary = todo.rolePipeline else { return false }
        if todo.cancelledAt != nil || todo.failedStartSuperseded == true { return false }
        if todo.corePhase == "done" || todo.corePhase == "cancelled" { return false }
        let state = effectiveState(summary)
        if todo.doneAt != nil && state != .failed { return false }
        if !isOpenEffectiveState(state) { return false }
        if let visible = summary.visibleInDock { return visible }
        return true
    }

    /// Whether this pipeline belongs in the owner's "needs you" count: visible in the dock, the server (or an older
    /// manager's state) says owner action is required, and it is not parked outside the owner's action.
    static func needsOwner(_ todo: TodoItem, stopped: RolePipelineStop? = nil, deferredDecision: Bool = false) -> Bool {
        guard let summary = todo.rolePipeline else { return false }
        guard visibleInDock(todo) else { return false }
        guard attention(summary, stopped: stopped) == .ownerActionRequired else { return false }
        if parked(todo) { return false }
        // Older managers did not fold a supervisor's own needs_user round into the task's phase; a dismissed or
        // deferred supervisor round is not the owner's action. Newer managers project the authoritative attention_state.
        if summary.attentionState == nil && summary.ownerActionRequired == nil &&
            effectiveState(summary) == .needsUser && todo.supervision?.state == "needs_user" {
            let dismissed: Bool = {
                guard let review = todo.decisionReview, let dismissal = review.dismissalID, !dismissal.isEmpty else { return false }
                guard let latest = todo.supervision?.reviews.last?.at else { return true }
                return JSON.parseDate(review.reviewAt) == latest
            }()
            if dismissed || deferredDecision || todo.activeDecisionLater != nil { return false }
        }
        return true
    }

    static func needsOwner(_ item: RolePipelineDockItem) -> Bool {
        needsOwner(item.todo, stopped: item.stopped, deferredDecision: item.deferredDecision)
    }

    /// Whether the pipeline is handled automatically (Persona, a stage Agent or the supervisor), not by the owner.
    static func autoProcessing(_ todo: TodoItem, stopped: RolePipelineStop? = nil) -> Bool {
        guard let summary = todo.rolePipeline else { return false }
        return visibleInDock(todo) && attention(summary, stopped: stopped) == .autoProcessing
    }

    static func autoProcessing(_ item: RolePipelineDockItem) -> Bool {
        autoProcessing(item.todo, stopped: item.stopped)
    }

    /// True when the pipeline is still active (not completed and not cancelled).
    static func isActiveState(_ state: RolePipelineState) -> Bool {
        state != .completed && state != .cancelled
    }

    /// Hot swap is offered only while the server's effective state accepts it: a stored running document can still be
    /// externally waiting or closed, which the hot-swap route refuses. Parallel seats also refuse it.
    static func canHotSwap(_ summary: RolePipelineSummary, stopped: RolePipelineStop? = nil) -> Bool {
        let state = effectiveState(summary)
        if state == .taskWaiting || state == .closed { return false }
        let storedActive = summary.state == .ready || summary.state == .running || summary.state == .rework
        let eligible = state == .ready || state == .running || state == .rework || (stopped != nil && storedActive)
        guard eligible else { return false }
        return (currentStage(summary)?.verifySeats ?? []).isEmpty
    }

    /// Cancel is refused for a pipeline that already settled or waits outside the owner's control.
    static func canCancel(_ summary: RolePipelineSummary) -> Bool {
        let state = effectiveState(summary)
        return state != .pendingReview && state != .completed && state != .cancelled &&
            state != .taskWaiting && state != .closed
    }

    /// Detects when the current stage's Agent stopped without advancing the pipeline document.
    static func stoppedState(pipelineState: RolePipelineState, taskStatus: AssistantEntries.Status?) -> RolePipelineStop? {
        guard pipelineState == .ready || pipelineState == .running || pipelineState == .rework else { return nil }
        switch taskStatus {
        case .interrupted: return .interrupted
        case .usageLimit: return .usageLimit
        case .failed: return .failed
        default: return nil
        }
    }

    /// The stopped stage of a summary: with a server effective_state it is authoritative and no client-side task-status
    /// guessing runs; only an older summary without effective_state falls back to the task's own status.
    static func stoppedState(summary: RolePipelineSummary, taskStatus: AssistantEntries.Status?) -> RolePipelineStop? {
        if let effective = summary.effectiveState { return stoppedState(effective: effective) }
        return stoppedState(pipelineState: summary.state, taskStatus: taskStatus)
    }

    static func stoppedState(effective: RolePipelineEffectiveState) -> RolePipelineStop? {
        switch effective {
        case .receiptMissing: return .receiptMissing
        case .interrupted: return .interrupted
        case .usageLimit: return .usageLimit
        case .failed: return .failed
        default: return nil
        }
    }

    /// The task ids a conversation's own records name: its task cards, its feed's task items and its plans' tasks.
    /// Mirrors Web `conversationHandedOutIds` so a task handed to another supervisor stays with the conversation that
    /// still shows its card, receipt, review, report or plan step.
    static func conversationHandedOutIDs(
        conversation: String,
        cards: [FeedTaskCard],
        feed: [FeedItem],
        plans: [String: TaskPlan]
    ) -> Set<String> {
        var ids = Set<String>()
        for card in cards {
            if let id = card.todoID?.trimmingCharacters(in: .whitespacesAndNewlines), !id.isEmpty { ids.insert(id) }
        }
        for item in feed {
            guard item.kind == .task || item.kind == .receipt || item.kind == .review || item.kind == .report else { continue }
            if let ref = item.ref?.trimmingCharacters(in: .whitespacesAndNewlines), !ref.isEmpty { ids.insert(ref) }
        }
        for plan in plans.values where plan.conversation == conversation {
            for task in plan.tasks {
                if let id = task.todoID?.trimmingCharacters(in: .whitespacesAndNewlines), !id.isEmpty { ids.insert(id) }
            }
        }
        return ids
    }

    /// Unified conversation scoping shared by the Dock Live Capsule and the In Progress tray header pulse.
    static func belongsToConversation(
        _ todo: TodoItem,
        conversation: String,
        isMain: Bool,
        manager: String?,
        handedOut: Set<String> = []
    ) -> Bool {
        guard todo.rolePipeline != nil else { return false }
        if let manager, !manager.isEmpty, let owner = todo.manager, !owner.isEmpty, owner != manager {
            return false
        }
        if isMain { return true }
        let target = conversation.trimmingCharacters(in: .whitespacesAndNewlines)
        if target.isEmpty { return false }
        let named = handedOut.contains(todo.id)
        // A task handed to another supervisor belongs to that supervisor, not to its origin or direction (#34324);
        // a card, feed item or plan in this conversation keeps it here too (Web `rolePipelineInConversation`).
        let supervisor = todo.supervision?.supervisor.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !supervisor.isEmpty { return supervisor == target || named }
        return todo.origin == target || todo.effectiveDirectionID == target || todo.directionID == target || named
    }

    /// Urgency order: stopped/needs-owner > rework > running > pending_review > other active > parked > terminal.
    static func urgencyRank(todo: TodoItem, stopped: RolePipelineStop?) -> Int {
        let summary = todo.rolePipeline
        let attention = attention(summary, stopped: stopped)
        if attention == .terminal { return 7 }
        let state = summary.map(effectiveState)
        if state == .taskWaiting || state == .closed { return 7 }
        if parked(todo) { return 6 }
        if attention == .ownerActionRequired { return stopped?.isRed == true ? 0 : 1 }
        if state == .rework { return 2 }
        if state == .running { return 3 }
        if state == .pendingReview { return 4 }
        return 5
    }

    /// Scoped, urgency-sorted pipelines to display in the Dock (includes lingering completed items for 3s feedback).
    static func visiblePipelines(
        todos: [TodoItem],
        conversation: String,
        isMain: Bool,
        manager: String?,
        lingerIDs: Set<String> = [],
        deferredDecisions: Set<String> = [],
        handedOut: Set<String> = [],
        statusOf: (TodoItem) -> AssistantEntries.Status? = { _ in nil }
    ) -> [RolePipelineDockItem] {
        todos.compactMap { todo -> RolePipelineDockItem? in
            guard let summary = todo.rolePipeline else { return nil }
            guard belongsToConversation(todo, conversation: conversation, isMain: isMain, manager: manager,
                                       handedOut: handedOut) else {
                return nil
            }
            let state = effectiveState(summary)
            let lingering = state == .completed && lingerIDs.contains(todo.id)
            if lingering {
                guard todo.cancelledAt == nil, todo.failedStartSuperseded != true else { return nil }
            } else {
                guard visibleInDock(todo) else { return nil }
                guard activeEffectiveStates.contains(state) else { return nil }
            }
            let stopped = stoppedState(summary: summary, taskStatus: statusOf(todo))
            return RolePipelineDockItem(todo: todo, summary: summary, stopped: stopped,
                                        deferredDecision: deferredDecisions.contains(todo.id))
        }
        .sorted { lhs, rhs in
            let lr = urgencyRank(todo: lhs.todo, stopped: lhs.stopped)
            let rr = urgencyRank(todo: rhs.todo, stopped: rhs.stopped)
            if lr != rr { return lr < rr }
            if lhs.summary.updatedAt != rhs.summary.updatedAt {
                return lhs.summary.updatedAt > rhs.summary.updatedAt
            }
            return lhs.id < rhs.id
        }
    }

    /// Active (non-lingering) scoped pipeline count for the In Progress tray header pulse.
    static func activeCount(
        todos: [TodoItem],
        conversation: String,
        isMain: Bool,
        manager: String?,
        handedOut: Set<String> = []
    ) -> Int {
        todos.reduce(into: 0) { count, todo in
            guard todo.rolePipeline != nil, visibleInDock(todo) else { return }
            if belongsToConversation(todo, conversation: conversation, isMain: isMain, manager: manager,
                                     handedOut: handedOut) {
                count += 1
            }
        }
    }

    /// How many visible pipelines in this conversation need the owner's action, from the same predicate the dock rows use.
    static func needsOwnerCount(
        todos: [TodoItem],
        conversation: String,
        isMain: Bool,
        manager: String?,
        deferredDecisions: Set<String> = [],
        handedOut: Set<String> = [],
        statusOf: (TodoItem) -> AssistantEntries.Status? = { _ in nil }
    ) -> Int {
        visiblePipelines(todos: todos, conversation: conversation, isMain: isMain, manager: manager,
                         deferredDecisions: deferredDecisions, handedOut: handedOut, statusOf: statusOf)
            .filter { needsOwner($0) }.count
    }

    static func stoppedLabel(_ stopped: RolePipelineStop) -> String {
        switch stopped {
        case .interrupted: return String(localized: "Interrupted [Chat Layout]")
        case .usageLimit: return String(localized: "Usage Limit")
        case .failed: return String(localized: "Didn't start")
        case .receiptMissing: return String(localized: "Stopped without a receipt")
        }
    }

    static func stateLabel(_ state: RolePipelineEffectiveState, stopped: RolePipelineStop? = nil) -> String {
        if let stopped { return stoppedLabel(stopped) }
        switch state {
        case .ready: return String(localized: "Queued")
        case .running: return String(localized: "Running")
        case .rework: return String(localized: "Rework")
        case .pendingReview: return String(localized: "Pending Review")
        case .needsUser: return String(localized: "Needs you")
        case .blocked: return String(localized: "Blocked")
        case .completed: return String(localized: "Completed")
        case .cancelled: return String(localized: "Cancelled")
        case .receiptMissing: return String(localized: "Stopped without a receipt")
        case .interrupted: return String(localized: "Interrupted [Chat Layout]")
        case .usageLimit: return String(localized: "Usage Limit")
        case .failed: return String(localized: "Didn't start")
        case .taskWaiting: return String(localized: "Waiting on an outside step")
        case .closed: return String(localized: "Closed")
        case .unknown: return String(localized: "Stage")
        }
    }

    static func currentStage(_ summary: RolePipelineSummary) -> RolePipelineSummaryStage? {
        if let flagged = summary.stages.first(where: { $0.current == true }) { return flagged }
        let idx = max(0, min(summary.current, max(summary.stages.count - 1, 0)))
        return summary.stages.indices.contains(idx) ? summary.stages[idx] : nil
    }

    static func stepDisplay(_ summary: RolePipelineSummary) -> (step: Int, total: Int) {
        let total = max(summary.total, summary.stages.count, 1)
        let raw = summary.current + 1
        let step = min(max(raw, 1), total)
        return (step, total)
    }

    /// The plain-language reason shown on the main row and subtitle. Raw paths, commits, commands and findings never
    /// appear here: they live in the folded technical details.
    static func primaryReason(_ summary: RolePipelineSummary, stopped: RolePipelineStop? = nil) -> String {
        if let stopped { return stoppedLabel(stopped) }
        let human = summary.humanReason?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !human.isEmpty { return human }
        if attention(summary, stopped: stopped) == .ownerActionRequired { return stateLabel(effectiveState(summary)) }
        if let swap = summary.lastSwap {
            return String(localized: "Role switched \(swap.fromRole.rawValue) → \(swap.toRole.rawValue)")
        }
        switch effectiveState(summary) {
        case .ready: return String(localized: "Queued to start")
        case .pendingReview: return String(localized: "All stages done, ready for review")
        case .completed: return String(localized: "All stages completed")
        case .taskWaiting, .closed, .cancelled: return stateLabel(effectiveState(summary))
        default: return String(localized: "Waiting for stage receipt")
        }
    }

    /// Raw diagnostic detail for the folded technical-details area: the server's technical_detail plus any legacy raw
    /// evidence fields older managers still put on the summary.
    static func technicalDetailText(_ summary: RolePipelineSummary) -> String {
        func clean(_ value: String?) -> String {
            value?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        }
        var parts: [String] = []
        let detail = clean(summary.technicalDetail)
        if !detail.isEmpty { parts.append(detail) }
        let head = clean(summary.lastHead)
        if !head.isEmpty { parts.append("last_head=\(head)") }
        let artifact = clean(summary.lastArtifact)
        if !artifact.isEmpty { parts.append("last_artifact=\(artifact)") }
        let finding = clean(summary.lastFinding)
        if !finding.isEmpty { parts.append("last_finding=\(finding)") }
        return parts.joined(separator: "\n")
    }

    static func recoveryLabel(_ action: RolePipelineRecoveryKind) -> String {
        switch action {
        case .retryStage: return String(localized: "Retry stage")
        case .retryStart: return String(localized: "Retry start")
        case .nudgeReceipt: return String(localized: "Ask for progress")
        case .unblock: return String(localized: "Unblock pipeline")
        case .skipReview: return String(localized: "Skip review")
        case .handoffSupervisor: return String(localized: "Hand to supervisor")
        case .archive: return String(localized: "Archive pipeline")
        default: return ""
        }
    }

    static func suggestedActions(_ summary: RolePipelineSummary) -> [RolePipelineRecoveryKind] {
        (summary.suggestedActions ?? []).filter { action in
            if case .unknown = action { return false }
            return true
        }
    }

    /// Friendly recovery refusal copy: never the raw internal error. A conflict or stale revision also refreshes.
    static func recoveryFailure(status: Int) -> (message: String, refresh: Bool) {
        if status == 409 {
            return (String(localized: "The pipeline changed, so it was refreshed. Try again."), true)
        }
        if status == 400 || status == 403 || status == 404 || status == 405 {
            return (String(localized: "This action isn't available right now. The pipeline was refreshed."), true)
        }
        return (String(localized: "The action couldn't be completed. Please try again."), false)
    }

    /// Localized label for the resume button: the lookup happens here so `Text(_:)` receives display text, never a
    /// raw key that SwiftUI would render verbatim.
    static func resumeLabel(_ summary: RolePipelineSummary) -> String {
        let stage = summary.stages.indices.contains(summary.current) ? summary.stages[summary.current] : nil
        let isVerdict = stage?.kind == .review || stage?.kind == .verify
        if isVerdict && summary.reworkRounds >= summary.maxReworkRounds {
            return String(localized: "Continue rework")
        }
        return String(localized: "Retry stage")
    }

    /// Plain-language capsule label without raw @role handles.
    static func capsuleLabel(items: [RolePipelineDockItem]) -> String {
        guard let first = items.first else { return "" }
        if items.count == 1 {
            let rp = first.summary
            let pair = stepDisplay(rp)
            let kindWord = currentStage(rp)?.kind.displayName ?? String(localized: "Stage")
            let attentionState = attention(rp, stopped: first.stopped)
            let prefix: String
            if attentionState == .terminal {
                prefix = ""
            } else {
                let parts = [attentionWord(rp, stopped: first.stopped),
                             attentionState == .autoProcessing ? handlerText(rp, includeRole: false) : ""]
                    .filter { !$0.isEmpty }
                prefix = parts.joined(separator: " · ") + " · "
            }
            let core: String
            if first.stopped != nil {
                core = "\(stoppedLabel(first.stopped!)) · \(kindWord) \(pair.step)/\(pair.total)"
            } else if effectiveState(rp) == .completed {
                core = "\(stateLabel(.completed)) · \(pair.total)/\(pair.total)"
            } else if effectiveState(rp) == .pendingReview {
                core = "\(stateLabel(.pendingReview)) · \(pair.total)/\(pair.total)"
            } else if effectiveState(rp) == .needsUser {
                let word = parked(first.todo) ? String(localized: "Parked") : stateLabel(.needsUser)
                core = "\(word) · \(kindWord) \(pair.step)/\(pair.total)"
            } else if effectiveState(rp) == .blocked {
                core = "\(stateLabel(.blocked)) · \(kindWord) \(pair.step)/\(pair.total)"
            } else if effectiveState(rp) == .rework {
                core = "\(stateLabel(.rework)) · \(kindWord) \(pair.step)/\(pair.total)"
            } else if effectiveState(rp) == .ready {
                core = String(localized: "Queued · \(pair.step)/\(pair.total)")
            } else if effectiveState(rp) != .running {
                core = stateLabel(effectiveState(rp))
            } else {
                core = "\(kindWord) \(pair.step)/\(pair.total)"
            }
            return prefix + core
        }
        let needsCount = items.filter { needsOwner($0) }.count
        let reworkCount = items.filter { autoProcessing($0) && effectiveState($0.summary) == .rework }.count
        let autoCount = items.filter { autoProcessing($0) }.count
        if needsCount > 0 {
            return String(localized: "\(items.count) pipelines · \(needsCount) needs you")
        }
        if reworkCount > 0 {
            return String(localized: "\(items.count) pipelines · \(reworkCount) rework")
        }
        if autoCount > 0 {
            return String(localized: "\(items.count) pipelines · \(autoCount) auto-processing")
        }
        return String(localized: "\(items.count) pipelines")
    }

    static func stageSummaryLine(_ summary: RolePipelineSummary) -> String {
        let parts = summary.stages.map(\.kind.displayName)
        return parts.joined(separator: " › ")
    }

    static func seatStateLabel(_ state: RolePipelineSeatState) -> String {
        switch state {
        case .pending: String(localized: "Pending")
        case .running: String(localized: "Running")
        case .passed: String(localized: "Passed")
        case .changes: String(localized: "Changes")
        case .failed: String(localized: "Failed")
        case .unknown: String(localized: "Pending")
        }
    }

    static func roleLabel(_ slug: String) -> String {
        let trimmed = slug.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty { return "" }
        return trimmed.hasPrefix("@") ? trimmed : "@\(trimmed)"
    }
}

/// Compact segmented progress bar representing pipeline stages (up to 6 segments).
struct RolePipelineMicroBar: View, Equatable {
    var summary: RolePipelineSummary
    var stopped: RolePipelineStop? = nil

    var body: some View {
        let count = min(max(summary.stages.count, summary.total, 1), RolePipelineDockLogic.maxMicroSegments)
        let state = RolePipelineDockLogic.effectiveState(summary)
        HStack(spacing: Theme.Space.xxs) {
            ForEach(0..<count, id: \.self) { index in
                Capsule()
                    .fill(segmentColor(state: state, at: index))
                    .frame(width: Theme.Size.dotL, height: Theme.Size.bar)
            }
        }
        .accessibilityHidden(true)
    }

    private func segmentColor(state: RolePipelineEffectiveState, at index: Int) -> Color {
        if state == .completed { return Theme.positive }
        let stage = summary.stages.indices.contains(index) ? summary.stages[index] : nil
        let isDone = stage?.done == true || index < summary.current
        let isCurrent = stage?.current == true || index == summary.current
        if isDone { return Theme.positive }
        if isCurrent {
            if let stopped { return stopped.isRed ? Theme.danger : Theme.caution }
            if state == .needsUser || state == .blocked || state == .failed || state == .interrupted { return Theme.danger }
            if state == .rework || stage?.sentBack == true || state == .usageLimit || state == .receiptMissing { return Theme.caution }
            if state == .pendingReview { return Theme.positive }
            if state == .ready { return Theme.Fill.chip }
            return Theme.accent
        }
        return Theme.Fill.chip
    }
}

/// Single-line in-transcript launch receipt rendered inside `DispatchHandoffCard` for role pipelines.
struct RolePipelineLaunchReceipt: View, Equatable {
    var summary: RolePipelineSummary
    var stopped: RolePipelineStop? = nil

    var body: some View {
        let pair = RolePipelineDockLogic.stepDisplay(summary)
        let state = RolePipelineDockLogic.effectiveState(summary)
        let currentKind = RolePipelineDockLogic.currentStage(summary)?.kind.displayName ?? String(localized: "Stage")
        let label = state == .completed
            ? RolePipelineDockLogic.stateLabel(.completed)
            : String(localized: "\(currentKind) \(pair.step)/\(pair.total) · \(RolePipelineDockLogic.stageSummaryLine(summary))")
        HStack(spacing: Theme.Space.xs) {
            RolePipelineMicroBar(summary: summary, stopped: stopped).equatable()
            Text(label)
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .lineLimit(1)
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("dispatch.pipeline.receipt")
    }
}

/// Compact mini stage rail used inside `In Progress` tray rows and multi-pipeline dock list rows.
struct RolePipelineMiniRail: View, Equatable {
    var summary: RolePipelineSummary
    var stopped: RolePipelineStop? = nil

    var body: some View {
        let pair = RolePipelineDockLogic.stepDisplay(summary)
        let state = RolePipelineDockLogic.effectiveState(summary)
        let currentKind = RolePipelineDockLogic.currentStage(summary)?.kind.displayName ?? String(localized: "Stage")
        let statusWord = RolePipelineDockLogic.stateLabel(state, stopped: stopped)
        HStack(spacing: Theme.Space.xs) {
            RolePipelineMicroBar(summary: summary, stopped: stopped).equatable()
            Text("\(currentKind) \(pair.step)/\(pair.total)")
                .font(Theme.Font.captionMedium)
                .foregroundStyle(.primary)
                .monospacedDigit()
                .lineLimit(1)
            Text(verbatim: "·").foregroundStyle(.tertiary)
            Text(statusWord)
                .font(Theme.Font.caption)
                .foregroundStyle(statusColor(state: state))
                .lineLimit(1)
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("pipeline.mini-rail")
    }

    private func statusColor(state: RolePipelineEffectiveState) -> Color {
        if let stopped { return stopped.isRed ? Theme.danger : Theme.cautionText }
        if RolePipelineDockLogic.attention(summary, stopped: stopped) == .ownerActionRequired { return Theme.cautionText }
        switch state {
        case .completed, .pendingReview: return Theme.positive
        case .ready, .cancelled, .closed, .taskWaiting: return .secondary
        default: return Theme.accent
        }
    }
}

/// Renders `RolePipelineMiniRail` inside an `In Progress` tray row only while `collaboration_roles` is enabled.
struct RolePipelineMiniRailIfPresent: View {
    var todo: TodoItem
    var status: AssistantEntries.Status

    var body: some View {
        if AppModel.shared.collaborationRolesEnabled, let summary = todo.rolePipeline {
            RolePipelineMiniRail(
                summary: summary,
                stopped: RolePipelineDockLogic.stoppedState(summary: summary, taskStatus: status)
            )
            .equatable()
            .padding(.leading, Theme.Space.m + Theme.Size.markM + Theme.Space.s)
            .padding(.trailing, Theme.Space.m)
            .padding(.bottom, Theme.Space.xs)
        }
    }
}

/// The server-recommended attention category and current handler/progress line shared by every pipeline surface.
struct RolePipelineAttentionLine: View {
    var summary: RolePipelineSummary
    var stopped: RolePipelineStop? = nil
    var showHandler = true
    var showProgress = true

    var body: some View {
        let attention = RolePipelineDockLogic.attention(summary, stopped: stopped)
        if attention != .terminal {
            let word = RolePipelineDockLogic.attentionWord(summary, stopped: stopped)
            let handler = showHandler ? RolePipelineDockLogic.handlerText(summary) : ""
            let pair = RolePipelineDockLogic.stepDisplay(summary)
            HStack(spacing: Theme.Space.xs) {
                Text(word)
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(attention == .ownerActionRequired ? Theme.cautionText : Theme.accent)
                    .lineLimit(1)
                if !handler.isEmpty {
                    Text(handler)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
                if showProgress, pair.total > 0 {
                    Text("\(pair.step)/\(pair.total)")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.tertiary)
                        .monospacedDigit()
                        .lineLimit(1)
                }
            }
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("pipeline.attention")
        }
    }
}

/// The folded diagnostic area. Closed by default; raw paths, commits, commands and low-level errors live here only.
struct RolePipelineTechnicalDetails: View {
    var summary: RolePipelineSummary
    @State private var open = false

    private func toggleExpanded() {
        Haptics.tap()
        withAnimation(Theme.Motion.state) { open.toggle() }
    }

    var body: some View {
        let detail = RolePipelineDockLogic.technicalDetailText(summary)
        if !detail.isEmpty {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Button {
                    toggleExpanded()
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        Text(String(localized: "Technical details"))
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                        ThemedIcon(Theme.Icon.disclosure)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .rotationEffect(.degrees(open ? 90 : 0))
                            .accessibilityHidden(true)
                    }
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("pipeline.technical-details")
                .accessibilityValue(open ? String(localized: "Expanded") : String(localized: "Collapsed"))
                if open {
                    Text(detail)
                        .font(Theme.Font.caption.monospaced())
                        .foregroundStyle(.secondary)
                        .textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(Theme.Space.s)
                        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
                        .accessibilityIdentifier("pipeline.technical-detail")
                }
            }
        }
    }
}

/// Wraps recovery and action buttons onto as many rows as the card needs, so no action is clipped off the card edge.
struct RolePipelineFlowLayout: Layout {
    var spacing: CGFloat = Theme.Space.xs

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        let maxWidth = proposal.width ?? .infinity
        var x: CGFloat = 0
        var y: CGFloat = 0
        var rowHeight: CGFloat = 0
        var usedWidth: CGFloat = 0
        for view in subviews {
            let size = view.sizeThatFits(.unspecified)
            if x > 0 && x + size.width > maxWidth {
                x = 0
                y += rowHeight + spacing
                rowHeight = 0
            }
            x += size.width + spacing
            usedWidth = max(usedWidth, x - spacing)
            rowHeight = max(rowHeight, size.height)
        }
        return CGSize(width: min(usedWidth, maxWidth), height: y + rowHeight)
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        var x = bounds.minX
        var y = bounds.minY
        var rowHeight: CGFloat = 0
        for view in subviews {
            let size = view.sizeThatFits(.unspecified)
            if x > bounds.minX && x + size.width > bounds.maxX {
                x = bounds.minX
                y += rowHeight + spacing
                rowHeight = 0
            }
            view.place(at: CGPoint(x: x, y: y), anchor: .topLeading, proposal: ProposedViewSize(width: size.width, height: size.height))
            x += size.width + spacing
            rowHeight = max(rowHeight, size.height)
        }
    }
}

/// Buttons for the server's suggested_actions only. `skip_review` asks for a second confirmation at the card level.
struct RolePipelineRecoveryButtons: View {
    var summary: RolePipelineSummary
    var busy: Bool
    var compact = false
    var onRecover: (RolePipelineRecoveryKind) -> Void

    var body: some View {
        let actions = RolePipelineDockLogic.suggestedActions(summary)
        if !actions.isEmpty {
            RolePipelineFlowLayout(spacing: Theme.Space.xs) {
                if !compact {
                    Text(String(localized: "Recovery actions"))
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
                ForEach(actions, id: \.rawValue) { action in
                    Button {
                        onRecover(action)
                    } label: {
                        Text(RolePipelineDockLogic.recoveryLabel(action))
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(.primary)
                            .lineLimit(1)
                            .dockCapsule(.plain)
                    }
                    .buttonStyle(.plain)
                    .disabled(busy)
                    .accessibilityIdentifier("pipeline-recover-\(action.rawValue)")
                }
            }
        }
    }
}

/// Collapsible Dock Live Pipeline Capsule placed at the leading edge of `AssistantActionBar`.
struct MainPipelineDockEntry: View {
    var items: [RolePipelineDockItem]
    var expanded: Bool
    var handoffFlash: String?
    var onToggle: () -> Void

    var body: some View {
        let needsCount = items.filter { RolePipelineDockLogic.needsOwner($0) }.count
        let hasFatal = items.contains { $0.stopped?.isRed == true }
        let reworkCount = items.filter { RolePipelineDockLogic.autoProcessing($0) && RolePipelineDockLogic.effectiveState($0.summary) == .rework }.count
        let isAlert = needsCount > 0 || reworkCount > 0
        let allGreen = !items.isEmpty && items.allSatisfy {
            let state = RolePipelineDockLogic.effectiveState($0.summary)
            return state == .completed || state == .pendingReview
        }
        let text = handoffFlash ?? RolePipelineDockLogic.capsuleLabel(items: items)
        let look: DockCapsule.Look = expanded ? .selected : (isAlert || hasFatal || allGreen || !items.isEmpty ? .active : .plain)
        return Button {
            Haptics.tap()
            onToggle()
        } label: {
            HStack(spacing: Theme.Space.xs) {
                if let single = items.count == 1 ? items.first : nil {
                    RolePipelineMicroBar(summary: single.summary, stopped: single.stopped).equatable()
                } else {
                    Circle()
                        .fill(hasFatal ? Theme.danger : (isAlert ? Theme.caution : (allGreen ? Theme.positive : Theme.accent)))
                        .scaledFrame(width: Theme.Size.dot, height: Theme.Size.dot)
                        .accessibilityHidden(true)
                }
                Text(text)
                    .font(Theme.Font.captionStrong)
                    .monospacedDigit()
                    .lineLimit(1)
                ThemedIcon(expanded ? Theme.Icon.expand : Theme.Icon.collapse)
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(.secondary)
                    .accessibilityHidden(true)
            }
            .dockCapsule(look)
            .background(Theme.pageBackground, in: .capsule)
            .fixedSize()
        }
        .buttonStyle(.plain)
        .accessibilityAddTraits(expanded ? .isSelected : [])
        .accessibilityLabel(text)
        .accessibilityValue(expanded ? String(localized: "Expanded") : String(localized: "Collapsed"))
        .accessibilityIdentifier("pipeline-dock.entry")
    }
}

/// Upward-expanding pipeline card rendered in `AssistantActionBar`'s shared tray slot.
struct MainPipelineDockCard: View {
    var items: [RolePipelineDockItem]
    var selectedID: String?
    var onSelect: (String?) -> Void
    var onOpenTask: (String) -> Void
    var onSwapRole: (TodoItem, String) async -> Void
    var onRecover: (TodoItem, RolePipelineRecoveryKind) async -> Void = { _, _ in }
    var onCancel: (TodoItem) async -> Void = { _ in }
    var onResume: (TodoItem) async -> Void = { _ in }
    var onCollapse: () -> Void
    @State private var swapping = false
    @State private var swapError: String?
    @State private var recovering: RolePipelineRecoveryKind?
    @State private var cancelling = false
    @State private var pendingSkip: TodoItem?

    private var busy: Bool { swapping || recovering != nil || cancelling }

    var body: some View {
        let single = items.count == 1 ? items.first : items.first(where: { $0.id == selectedID })
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            header(single: single)
            if let single {
                singleBody(single)
            } else {
                multiBody
            }
        }
        .padding(Theme.Space.m)
        .surface(in: .rect(cornerRadius: Theme.Radius.panel, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("pipeline-dock.card")
        .alert(String(localized: "Skip the review?"), isPresented: Binding(
            get: { pendingSkip != nil },
            set: { if !$0 { pendingSkip = nil } }
        )) {
            Button(String(localized: "Confirm skip review"), role: .destructive) {
                if let todo = pendingSkip { onConfirm(todo) }
            }
            Button(String(localized: "Cancel"), role: .cancel) { pendingSkip = nil }
        } message: {
            Text(String(localized: "Persona marks this pipeline complete without waiting for a review. The work and its reports stay."))
        }
    }

    private func header(single: RolePipelineDockItem?) -> some View {
        HStack(spacing: Theme.Space.s) {
            if single != nil, items.count > 1 {
                Button {
                    Haptics.tap()
                    onSelect(nil)
                } label: {
                    ThemedIcon(Theme.Icon.back)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.secondary)
                        .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(String(localized: "All Pipelines"))
                .accessibilityIdentifier("pipeline-dock.back")
            }
            Text(single?.todo.title ?? String(localized: "Pipelines · \(items.count)"))
                .font(Theme.Font.sectionHeader)
                .foregroundStyle(.primary)
                .lineLimit(1)
                .accessibilityAddTraits(.isHeader)
            Spacer(minLength: Theme.Space.s)
            Button {
                Haptics.tap()
                onCollapse()
            } label: {
                ThemedIcon(Theme.Icon.expand)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(.secondary)
                    .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                    .contentShape(.rect)
                    .tapTargetOutset(.all)
            }
            .buttonStyle(.plain)
            .accessibilityLabel(String(localized: "Collapse"))
            .accessibilityIdentifier("pipeline-dock.collapse")
        }
    }

    private func singleBody(_ item: RolePipelineDockItem) -> some View {
        let summary = item.summary
        let state = RolePipelineDockLogic.effectiveState(summary)
        let attentionState = RolePipelineDockLogic.attention(summary, stopped: item.stopped)
        let currentStage = RolePipelineDockLogic.currentStage(summary)
        let roleText = currentStage.map { RolePipelineDockLogic.roleLabel($0.role.rawValue) } ?? ""
        let pair = RolePipelineDockLogic.stepDisplay(summary)
        let canResume = state == .blocked && item.stopped == nil && RolePipelineDockLogic.suggestedActions(summary).isEmpty
        let canSwap = RolePipelineDockLogic.canHotSwap(summary, stopped: item.stopped)
        let canCancel = RolePipelineDockLogic.canCancel(summary)
        let reason = RolePipelineDockLogic.primaryReason(summary, stopped: item.stopped)
        return VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(spacing: Theme.Space.s) {
                RolePipelineMiniRail(summary: summary, stopped: item.stopped).equatable()
                if summary.reworkRounds > 0 {
                    Text(String(localized: "Round \(summary.reworkRounds)/\(max(summary.maxReworkRounds, summary.reworkRounds))"))
                        .font(Theme.Font.caption)
                        .foregroundStyle(Theme.cautionText)
                        .monospacedDigit()
                        .lineLimit(1)
                }
            }
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: Theme.Space.xs) {
                    ForEach(Array(summary.stages.enumerated()), id: \.offset) { index, stage in
                        stagePill(stage: stage, index: index, summary: summary, stopped: item.stopped)
                    }
                }
            }
            .scrollBounceBehavior(.basedOnSize, axes: .horizontal)
            if let seats = currentStage?.verifySeats, !seats.isEmpty {
                ScrollView(.horizontal, showsIndicators: false) {
                    HStack(spacing: Theme.Space.xs) {
                        ForEach(Array(seats.enumerated()), id: \.offset) { _, seat in
                            verifySeatPill(seat)
                        }
                    }
                }
                .scrollBounceBehavior(.basedOnSize, axes: .horizontal)
            }
            RolePipelineAttentionLine(summary: summary, stopped: item.stopped)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                HStack(spacing: Theme.Space.xs) {
                    Text(String(localized: "Stage \(pair.step) of \(pair.total)"))
                        .font(Theme.Font.caption)
                        .foregroundStyle(.tertiary)
                        .monospacedDigit()
                        .lineLimit(1)
                    if !roleText.isEmpty {
                        Text(String(localized: "Active role: \(roleText)"))
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
                Text(reason)
                    .font(Theme.Font.caption)
                    .foregroundStyle(attentionState == .ownerActionRequired || item.stopped?.isRed == true ? Theme.cautionText : .secondary)
                    .lineLimit(3)
                    .accessibilityIdentifier("pipeline-dock.reason")
            }
            RolePipelineTechnicalDetails(summary: summary)
            if let swapError, !swapError.isEmpty {
                Text(swapError)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.danger)
                    .lineLimit(2)
            }
            if !RolePipelineDockLogic.suggestedActions(summary).isEmpty {
                RolePipelineRecoveryButtons(summary: summary, busy: busy) { action in
                    requestRecover(item.todo, action)
                }
            }
            RolePipelineFlowLayout(spacing: Theme.Space.s) {
                Button {
                    Haptics.tap()
                    onOpenTask(item.id)
                } label: {
                    Text(String(localized: "View Details"))
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.primary)
                        .lineLimit(1)
                        .dockCapsule(.plain)
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("pipeline-dock.details")
                if canCancel && !canResume {
                    Button {
                        cancel(item.todo)
                    } label: {
                        Text(String(localized: "Cancel"))
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(.primary)
                            .lineLimit(1)
                            .dockCapsule(.plain)
                    }
                    .buttonStyle(.plain)
                    .disabled(busy)
                    .accessibilityIdentifier("pipeline-dock-cancel")
                }
                if canResume {
                    Button {
                        retry(item.todo)
                    } label: {
                        Text(RolePipelineDockLogic.resumeLabel(summary))
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(.primary)
                            .lineLimit(1)
                            .dockCapsule(.plain)
                    }
                    .buttonStyle(.plain)
                    .disabled(busy)
                    .accessibilityIdentifier("pipeline-dock-resume")
                }
                if canSwap {
                    swapMenu(for: item, currentRole: currentStage?.role.rawValue ?? "")
                }
            }
        }
    }

    private func onConfirm(_ todo: TodoItem) {
        pendingSkip = nil
        recover(todo, .skipReview)
    }

    private func requestRecover(_ todo: TodoItem, _ action: RolePipelineRecoveryKind) {
        Haptics.tap()
        if action == .skipReview {
            pendingSkip = todo
            return
        }
        recover(todo, action)
    }

    private func recover(_ todo: TodoItem, _ action: RolePipelineRecoveryKind) {
        guard recovering == nil else { return }
        recovering = action
        Task {
            await onRecover(todo, action)
            recovering = nil
        }
    }

    private func cancel(_ todo: TodoItem) {
        guard !cancelling else { return }
        Haptics.tap()
        cancelling = true
        Task {
            await onCancel(todo)
            cancelling = false
        }
    }

    private func retry(_ todo: TodoItem) {
        guard !cancelling else { return }
        Haptics.tap()
        cancelling = true
        Task {
            await onResume(todo)
            cancelling = false
        }
    }

    private func stagePill(stage: RolePipelineSummaryStage, index: Int, summary: RolePipelineSummary, stopped: RolePipelineStop?) -> some View {
        let state = RolePipelineDockLogic.effectiveState(summary)
        let isDone = stage.done == true || index < summary.current || state == .completed
        let isCurrent = !isDone && (stage.current == true || index == summary.current)
        let role = RolePipelineDockLogic.roleLabel(stage.role.rawValue)
        let tint: Color = {
            if isDone { return Theme.positive }
            if isCurrent {
                if let stopped { return stopped.isRed ? Theme.danger : Theme.cautionText }
                if state == .needsUser || state == .blocked || state == .failed || state == .interrupted { return Theme.danger }
                if state == .rework || stage.sentBack == true { return Theme.cautionText }
                return Theme.accent
            }
            return .secondary
        }()
        return HStack(spacing: Theme.Space.xxs) {
            Circle()
                .fill(isDone ? Theme.positive : (isCurrent ? tint : Theme.Fill.chip))
                .scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                .accessibilityHidden(true)
            Text(stage.kind.displayName)
                .font(isCurrent ? Theme.Font.captionStrong : Theme.Font.caption)
                .foregroundStyle(isCurrent ? .primary : .secondary)
                .lineLimit(1)
            if isCurrent, !role.isEmpty {
                Text(role)
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
        }
        .padding(.horizontal, Theme.Space.s)
        .padding(.vertical, Theme.Space.xs)
        .background(isCurrent ? Theme.Fill.pressed : Theme.Fill.well, in: .capsule)
    }

    private func verifySeatPill(_ seat: RolePipelineSummarySeat) -> some View {
        let tint: Color = switch seat.state {
        case .passed: Theme.positive
        case .changes: Theme.caution
        case .failed: Theme.danger
        case .running: Theme.accent
        case .pending, .unknown: Theme.Fill.chip
        }
        return HStack(spacing: Theme.Space.xxs) {
            Circle()
                .fill(tint)
                .scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                .accessibilityHidden(true)
            Text(RolePipelineDockLogic.roleLabel(seat.role.rawValue))
                .font(Theme.Font.label)
                .foregroundStyle(.primary)
                .lineLimit(1)
            Text(RolePipelineDockLogic.seatStateLabel(seat.state))
                .font(Theme.Font.label)
                .foregroundStyle(.secondary)
                .lineLimit(1)
        }
        .padding(.horizontal, Theme.Space.s)
        .padding(.vertical, Theme.Space.xxs)
        .background(Theme.Fill.well, in: .capsule)
    }

    private func swapMenu(for item: RolePipelineDockItem, currentRole: String) -> some View {
        let currentHandle = RolePipelineDockLogic.roleLabel(currentRole)
        let roles = (AppModel.shared.modelRoles.catalog?.roles ?? [:])
            .filter { $0.key != ModelRole.supervise }
            .sorted { $0.key < $1.key }
        return Menu {
            if roles.isEmpty {
                Button(String(localized: "Load roles")) {
                    Task { await AppModel.shared.modelRoles.load() }
                }
            } else {
                ForEach(roles, id: \.key) { id, role in
                    let handle = RolePipelineDockLogic.roleLabel(id)
                    let display = role.displayName.trimmingCharacters(in: .whitespacesAndNewlines)
                    let label = display.isEmpty ? handle : RolePipelineDockLogic.roleLabel(display)
                    Button {
                        Task {
                            swapping = true
                            swapError = nil
                            await onSwapRole(item.todo, handle)
                            swapping = false
                        }
                    } label: {
                        Text(label)
                    }
                    .disabled(handle.caseInsensitiveCompare(currentHandle) == .orderedSame || busy)
                }
            }
        } label: {
            Text(swapping ? String(localized: "Swapping…") : String(localized: "Swap Role"))
                .font(Theme.Font.captionStrong)
                .foregroundStyle(.primary)
                .lineLimit(1)
                .dockCapsule(.plain)
        }
        .buttonStyle(.plain)
        .tint(.primary)
        .task {
            if AppModel.shared.modelRoles.catalog == nil {
                await AppModel.shared.modelRoles.load()
            }
        }
        .accessibilityIdentifier("pipeline-dock.swap")
    }

    @ViewBuilder
    private var multiBody: some View {
        // Keep short lists content-hugging; SwiftUI ScrollView expands to maxHeight even with 2 rows.
        if items.count > 3 {
            ScrollView {
                multiRows
            }
            .scrollBounceBehavior(.basedOnSize)
            .frame(maxHeight: Theme.Size.box280)
        } else {
            multiRows
        }
    }

    private var multiRows: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            ForEach(items) { item in
                let reason = RolePipelineDockLogic.primaryReason(item.summary, stopped: item.stopped)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Button {
                        Haptics.tap()
                        onSelect(item.id)
                    } label: {
                        HStack(spacing: Theme.Space.s) {
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                Text(item.todo.title)
                                    .font(Theme.Font.bodyStrong)
                                    .foregroundStyle(.primary)
                                    .lineLimit(1)
                                RolePipelineMiniRail(summary: item.summary, stopped: item.stopped).equatable()
                            }
                            Spacer(minLength: Theme.Space.s)
                            ThemedIcon(Theme.Icon.disclosure)
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .accessibilityHidden(true)
                        }
                        .padding(.horizontal, Theme.Space.s)
                        .padding(.vertical, Theme.Space.xs)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("pipeline-dock.row.\(item.id)")
                    RolePipelineAttentionLine(summary: item.summary, stopped: item.stopped)
                    Text(reason)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                    if !RolePipelineDockLogic.suggestedActions(item.summary).isEmpty {
                        RolePipelineRecoveryButtons(summary: item.summary, busy: busy, compact: true) { action in
                            requestRecover(item.todo, action)
                        }
                    }
                }
                .padding(.horizontal, Theme.Space.xxs)
                .accessibilityIdentifier("pipeline-dock.item.\(item.id)")
            }
        }
    }
}
