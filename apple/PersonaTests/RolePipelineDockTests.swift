import Foundation
import PersonaWire
import SwiftUI
import Testing
import UIKit
@testable import Persona

@MainActor
struct RolePipelineDockTests {
    private static func makeSummary(
        state: RolePipelineState = .running,
        effectiveState: RolePipelineEffectiveState? = nil,
        current: Int = 1,
        reworkRounds: Int = 0,
        maxReworkRounds: Int = 3,
        stages: [RolePipelineSummaryStage]? = nil,
        lastFinding: String? = nil,
        lastHead: String? = nil,
        lastArtifact: String? = nil,
        updatedAt: String = "2026-12-21T10:00:00Z",
        revision: Int? = nil,
        visibleInDock: Bool? = nil,
        attentionState: RolePipelineAttentionState? = nil,
        ownerActionRequired: Bool? = nil,
        handler: RolePipelineHandler? = nil,
        humanReason: String? = nil,
        suggestedActions: [RolePipelineRecoveryKind]? = nil,
        technicalDetail: String? = nil
    ) -> RolePipelineSummary {
        let defaultStages: [RolePipelineSummaryStage] = [
            .init(id: .init("s1"), kind: .investigate, role: .init("scout"), done: current > 0, current: current == 0),
            .init(id: .init("s2"), kind: .implement, role: .init("coder"), done: current > 1, current: current == 1, sentBack: state == .rework),
            .init(
                id: .init("s3"),
                kind: .verify,
                role: .init("verifier"),
                done: current > 2,
                current: current == 2,
                verifySeats: [
                    .init(role: .init("sec"), state: .passed),
                    .init(role: .init("perf"), state: .running),
                ]
            ),
        ]
        return RolePipelineSummary(
            state: state,
            effectiveState: effectiveState,
            revision: revision,
            current: current,
            total: (stages ?? defaultStages).count,
            reworkRounds: reworkRounds,
            maxReworkRounds: maxReworkRounds,
            stages: stages ?? defaultStages,
            lastHead: lastHead,
            lastArtifact: lastArtifact,
            lastFinding: lastFinding,
            updatedAt: updatedAt,
            visibleInDock: visibleInDock,
            attentionState: attentionState,
            ownerActionRequired: ownerActionRequired,
            handler: handler,
            humanReason: humanReason,
            suggestedActions: suggestedActions,
            technicalDetail: technicalDetail
        )
    }

    @Test func todoItemDecodesRolePipelineAndDirectionFieldsLeniently() throws {
        let legacy = Data(#"{"id":"t-legacy","title":"Legacy task"}"#.utf8)
        let decodedLegacy = try JSON.decoder.decode(TodoItem.self, from: legacy)
        #expect(decodedLegacy.rolePipeline == nil)
        #expect(decodedLegacy.directionID == nil)
        #expect(decodedLegacy.effectiveDirectionID == nil)

        let payload = Data(#"""
        {
          "id": "t-pipe",
          "title": "Fix login crash",
          "direction_id": "dir-1",
          "effective_direction_id": "dir-eff",
          "role_pipeline": {
            "state": "rework",
            "current": 1,
            "total": 3,
            "rework_rounds": 1,
            "max_rework_rounds": 3,
            "stages": [
              {"id": "s1", "kind": "investigate", "role": "scout", "done": true},
              {"id": "s2", "kind": "implement", "role": "coder", "current": true, "sent_back": true},
              {"id": "s3", "kind": "review", "role": "reviewer"}
            ],
            "updated_at": "2026-12-21T10:05:00Z"
          }
        }
        """#.utf8)
        let decoded = try JSON.decoder.decode(TodoItem.self, from: payload)
        #expect(decoded.rolePipeline?.state == .rework)
        #expect(decoded.rolePipeline?.current == 1)
        #expect(decoded.rolePipeline?.stages.count == 3)
        #expect(decoded.directionID == "dir-1")
        #expect(decoded.effectiveDirectionID == "dir-eff")

        let malformed = Data(#"{"id":"t-bad","title":"Bad pipe","role_pipeline":{"unexpected":true}}"#.utf8)
        let decodedBad = try JSON.decoder.decode(TodoItem.self, from: malformed)
        #expect(decodedBad.id == "t-bad")
        #expect(decodedBad.rolePipeline == nil)
    }

    @Test func scopingMatchesMainDirectionAndOrdinaryAssistant() {
        let mainTodo = TodoItem(id: "t1", title: "Main", origin: "main-1", manager: "mgr-a", rolePipeline: Self.makeSummary())
        let effTodo = TodoItem(id: "t2", title: "Eff", origin: "other", manager: "mgr-a", rolePipeline: Self.makeSummary(), effectiveDirectionID: "chat-dir")
        let dirTodo = TodoItem(id: "t3", title: "Dir", origin: "other", manager: "mgr-a", rolePipeline: Self.makeSummary(), directionID: "chat-dir")
        let supTodo = TodoItem(id: "t4", title: "Sup", origin: "other", supervision: TaskSupervision(supervisor: "chat-dir"), manager: "mgr-a", rolePipeline: Self.makeSummary())
        let originTodo = TodoItem(id: "t5", title: "Orig", origin: "chat-ord", manager: "mgr-a", rolePipeline: Self.makeSummary())
        let otherMgr = TodoItem(id: "t6", title: "OtherMgr", origin: "main-1", manager: "mgr-b", rolePipeline: Self.makeSummary())
        let normalTodo = TodoItem(id: "t7", title: "Normal", origin: "main-1", manager: "mgr-a")
        let completedTodo = TodoItem(id: "t8", title: "Done", origin: "main-1", manager: "mgr-a", rolePipeline: Self.makeSummary(state: .completed))

        let all = [mainTodo, effTodo, dirTodo, supTodo, originTodo, otherMgr, normalTodo, completedTodo]

        let mainVisible = RolePipelineDockLogic.visiblePipelines(todos: all, conversation: "main-1", isMain: true, manager: "mgr-a")
        #expect(Set(mainVisible.map(\.id)) == Set(["t1", "t2", "t3", "t4", "t5"]))
        #expect(RolePipelineDockLogic.activeCount(todos: all, conversation: "main-1", isMain: true, manager: "mgr-a") == 5)

        let dirVisible = RolePipelineDockLogic.visiblePipelines(todos: all, conversation: "chat-dir", isMain: false, manager: "mgr-a")
        #expect(Set(dirVisible.map(\.id)) == Set(["t2", "t3", "t4"]))

        let ordVisible = RolePipelineDockLogic.visiblePipelines(todos: all, conversation: "chat-ord", isMain: false, manager: "mgr-a")
        #expect(ordVisible.map(\.id) == ["t5"])

        let lingerVisible = RolePipelineDockLogic.visiblePipelines(todos: all, conversation: "main-1", isMain: true, manager: "mgr-a", lingerIDs: ["t8"])
        #expect(lingerVisible.contains { $0.id == "t8" })
    }

    @Test func urgencySortingAndStoppedOverrideMatchContract() {
        let ready = TodoItem(id: "ready", title: "Queued", manager: "m", rolePipeline: Self.makeSummary(state: .ready, current: 0, updatedAt: "2026-12-21T10:04:00Z"))
        let running = TodoItem(id: "run", title: "Running", manager: "m", rolePipeline: Self.makeSummary(state: .running, current: 1, updatedAt: "2026-12-21T10:03:00Z"))
        let rework = TodoItem(id: "rework", title: "Rework", manager: "m", rolePipeline: Self.makeSummary(state: .rework, current: 1, reworkRounds: 1, updatedAt: "2026-12-21T10:02:00Z"))
        let pendingReview = TodoItem(id: "review", title: "Review", manager: "m", rolePipeline: Self.makeSummary(state: .pendingReview, current: 2, updatedAt: "2026-12-21T10:05:00Z"))
        let stopped = TodoItem(id: "stopped", title: "Stopped", manager: "m", rolePipeline: Self.makeSummary(state: .running, current: 1, updatedAt: "2026-12-21T10:01:00Z"))

        let sorted = RolePipelineDockLogic.visiblePipelines(
            todos: [ready, running, rework, pendingReview, stopped],
            conversation: "main",
            isMain: true,
            manager: "m",
            statusOf: { $0.id == "stopped" ? .interrupted : .working }
        )
        #expect(sorted.map(\.id) == ["stopped", "rework", "run", "review", "ready"])
        #expect(sorted[0].stopped == .interrupted)
        #expect(RolePipelineDockLogic.capsuleLabel(items: [sorted[2]]).contains("@") == false)
    }

    @Test func hotSwapEligibilityAndRoleLabelMatchServerRules() {
        let singleStage: [RolePipelineSummaryStage] = [
            .init(id: .init("s1"), kind: .implement, role: .init("@coder"), current: true),
        ]
        let parallelStage: [RolePipelineSummaryStage] = [
            .init(
                id: .init("s1"),
                kind: .verify,
                role: .init("@verifier"),
                current: true,
                verifySeats: [.init(role: .init("@sec"), state: .running)]
            ),
        ]
        #expect(RolePipelineDockLogic.canHotSwap(Self.makeSummary(state: .running, current: 0, stages: singleStage)))
        #expect(RolePipelineDockLogic.canHotSwap(Self.makeSummary(state: .rework, current: 0, stages: singleStage)))
        #expect(RolePipelineDockLogic.canHotSwap(Self.makeSummary(state: .ready, current: 0, stages: singleStage)))
        #expect(!RolePipelineDockLogic.canHotSwap(Self.makeSummary(state: .needsUser, current: 0, stages: singleStage)))
        #expect(!RolePipelineDockLogic.canHotSwap(Self.makeSummary(state: .pendingReview, current: 0, stages: singleStage)))
        #expect(!RolePipelineDockLogic.canHotSwap(Self.makeSummary(state: .completed, current: 0, stages: singleStage)))
        #expect(!RolePipelineDockLogic.canHotSwap(Self.makeSummary(state: .running, current: 0, stages: parallelStage)))

        #expect(RolePipelineDockLogic.roleLabel("review") == "@review")
        #expect(RolePipelineDockLogic.roleLabel("@review") == "@review")
        #expect(RolePipelineDockLogic.stoppedState(pipelineState: .running, taskStatus: .usageLimit) == .usageLimit)
        #expect(RolePipelineDockLogic.stoppedState(pipelineState: .ready, taskStatus: .failed) == .failed)
        #expect(RolePipelineDockLogic.stoppedState(pipelineState: .pendingReview, taskStatus: .interrupted) == nil)
    }

    @Test func effectiveStateAttentionVisibilityAndOldHubFallback() {
        let auto = TodoItem(id: "auto", title: "Auto", origin: "main", manager: "m", rolePipeline: Self.makeSummary(
            state: .running, effectiveState: .receiptMissing, visibleInDock: true,
            attentionState: .autoProcessing, ownerActionRequired: false,
            handler: RolePipelineHandler(kind: .stageAgent, role: .init("@dev"), retryCount: 1, maxRetries: 2)
        ))
        let owner = TodoItem(id: "owner", title: "Owner", origin: "main", manager: "m", rolePipeline: Self.makeSummary(
            state: .needsUser, effectiveState: .blocked, visibleInDock: true,
            attentionState: .ownerActionRequired, ownerActionRequired: true, handler: RolePipelineHandler(kind: .owner)
        ))
        let done = TodoItem(id: "done", title: "Done", doneAt: Date(), origin: "main", manager: "m",
                            rolePipeline: Self.makeSummary(state: .running, effectiveState: .completed, visibleInDock: true))
        let failedClosed = TodoItem(id: "failed", title: "Failed", doneAt: Date(), origin: "main", manager: "m",
                                    rolePipeline: Self.makeSummary(state: .ready, effectiveState: .failed, visibleInDock: true))
        let cancelled = TodoItem(id: "cancelled", title: "Cancelled", origin: "main", cancelledAt: Date(), manager: "m",
                                 rolePipeline: Self.makeSummary(state: .running, effectiveState: .failed, visibleInDock: true))
        let superseded = TodoItem(id: "superseded", title: "Superseded", origin: "main", manager: "m",
                                  rolePipeline: Self.makeSummary(state: .running, effectiveState: .failed, visibleInDock: true))
        var supersededItem = superseded
        supersededItem.failedStartSuperseded = true
        let waiting = TodoItem(id: "waiting", title: "Waiting", origin: "main", manager: "m",
                               rolePipeline: Self.makeSummary(state: .running, effectiveState: .taskWaiting, visibleInDock: true))

        #expect(RolePipelineDockLogic.attention(auto.rolePipeline) == .autoProcessing)
        #expect(!RolePipelineDockLogic.needsOwner(auto))
        #expect(RolePipelineDockLogic.autoProcessing(auto))
        #expect(RolePipelineDockLogic.needsOwner(owner))
        #expect(RolePipelineDockLogic.attention(owner.rolePipeline) == .ownerActionRequired)
        #expect(!RolePipelineDockLogic.visibleInDock(done))
        #expect(RolePipelineDockLogic.visibleInDock(failedClosed))
        #expect(!RolePipelineDockLogic.visibleInDock(cancelled))
        #expect(!RolePipelineDockLogic.visibleInDock(supersededItem))
        #expect(!RolePipelineDockLogic.visibleInDock(waiting))

        // Older manager fallback: raw state settles the visibility, and a stopped stage asks for the owner.
        let oldCompleted = TodoItem(id: "old-done", title: "Old done", origin: "main", manager: "m",
                                    rolePipeline: Self.makeSummary(state: .completed))
        let oldInterrupted = TodoItem(id: "old-stop", title: "Old stop", origin: "main", manager: "m",
                                      rolePipeline: Self.makeSummary(state: .running))
        let stopped = RolePipelineDockLogic.stoppedState(summary: oldInterrupted.rolePipeline!, taskStatus: .interrupted)
        #expect(stopped == .interrupted)
        #expect(RolePipelineDockLogic.attention(oldInterrupted.rolePipeline, stopped: stopped) == .ownerActionRequired)
        #expect(!RolePipelineDockLogic.visibleInDock(oldCompleted))
        #expect(RolePipelineDockLogic.stoppedState(effective: .receiptMissing) == .receiptMissing)
    }

    @Test func parkedAndLegacySupervisorRoundsStayOutOfNeedsOwnerAndSortLast() {
        let owner = TodoItem(id: "owner", title: "Owner", origin: "main", manager: "m", rolePipeline: Self.makeSummary(
            state: .needsUser, effectiveState: .blocked, attentionState: .ownerActionRequired, ownerActionRequired: true))
        let parkedTodo = TodoItem(id: "parked", title: "Parked", origin: "main",
                                  supervision: TaskSupervision(supervisor: "main", state: "parked"), manager: "m",
                                  rolePipeline: Self.makeSummary(state: .needsUser, effectiveState: .needsUser))
        let waitTodo = TodoItem(id: "wait", title: "Wait", origin: "main", manager: "m",
                                wait: TodoWait(kind: .externalEvent),
                                rolePipeline: Self.makeSummary(state: .needsUser, effectiveState: .needsUser))
        let parkedWithOwner = TodoItem(id: "parked-owner", title: "Parked owner", origin: "main",
                                       supervision: TaskSupervision(supervisor: "main", state: "parked"), manager: "m",
                                       rolePipeline: Self.makeSummary(state: .needsUser, effectiveState: .blocked,
                                                                      attentionState: .ownerActionRequired, ownerActionRequired: true))
        #expect(!RolePipelineDockLogic.needsOwner(parkedTodo))
        #expect(!RolePipelineDockLogic.needsOwner(waitTodo))
        #expect(!RolePipelineDockLogic.needsOwner(parkedWithOwner))
        #expect(RolePipelineDockLogic.needsOwner(owner))
        #expect(RolePipelineDockLogic.urgencyRank(todo: owner, stopped: nil) < RolePipelineDockLogic.urgencyRank(todo: parkedWithOwner, stopped: nil))
        #expect(RolePipelineDockLogic.urgencyRank(todo: parkedWithOwner, stopped: nil) < RolePipelineDockLogic.urgencyRank(
            todo: TodoItem(id: "tw", title: "TW", origin: "main", manager: "m",
                           rolePipeline: Self.makeSummary(state: .running, effectiveState: .taskWaiting)), stopped: nil))

        let review = TaskSupervision.Review(at: JSON.parseDate("2026-12-21T10:00:00Z"), verdict: "needs_user")
        let legacy = Self.makeSummary(state: .needsUser, effectiveState: .needsUser)
        let dismissed = TodoItem(id: "dismissed", title: "Dismissed", origin: "main",
                                 supervision: TaskSupervision(supervisor: "main", state: "needs_user", reviews: [review]),
                                 manager: "m",
                                 decisionReview: DecisionReview(reviewAt: "2026-12-21T10:00:00Z", dismissalID: "d1"),
                                 rolePipeline: legacy)
        let dismissedNoLatest = TodoItem(id: "dismissed2", title: "Dismissed", origin: "main",
                                         supervision: TaskSupervision(supervisor: "main", state: "needs_user"),
                                         manager: "m",
                                         decisionReview: DecisionReview(reviewAt: "2026-12-21T10:00:00Z", dismissalID: "d1"),
                                         rolePipeline: legacy)
        let activeRound = TodoItem(id: "round", title: "Round", origin: "main",
                                   supervision: TaskSupervision(supervisor: "main", state: "needs_user", reviews: [review]),
                                   manager: "m",
                                   decisionReview: DecisionReview(reviewAt: "2026-12-21T10:00:00Z"),
                                   rolePipeline: legacy)
        #expect(!RolePipelineDockLogic.needsOwner(dismissed))
        #expect(!RolePipelineDockLogic.needsOwner(dismissedNoLatest))
        #expect(RolePipelineDockLogic.needsOwner(activeRound))
        #expect(!RolePipelineDockLogic.needsOwner(activeRound, deferredDecision: true))
        let visible = RolePipelineDockLogic.visiblePipelines(todos: [owner, parkedWithOwner], conversation: "main",
                                                             isMain: true, manager: "m")
        #expect(visible.map(\.id) == ["owner", "parked-owner"])
    }

    @Test func hotSwapAndCancelUseEffectiveStateAndExcludeTaskWaitingAndClosed() {
        let running = Self.makeSummary(state: .running, effectiveState: .running)
        let waiting = Self.makeSummary(state: .running, effectiveState: .taskWaiting)
        let closed = Self.makeSummary(state: .running, effectiveState: .closed)
        let review = Self.makeSummary(state: .pendingReview, effectiveState: .pendingReview)
        let completed = Self.makeSummary(state: .completed, effectiveState: .completed)
        let blocked = Self.makeSummary(state: .needsUser, effectiveState: .blocked)
        let failed = Self.makeSummary(state: .running, effectiveState: .failed)
        #expect(RolePipelineDockLogic.canHotSwap(running))
        #expect(!RolePipelineDockLogic.canHotSwap(waiting))
        #expect(!RolePipelineDockLogic.canHotSwap(closed))
        #expect(!RolePipelineDockLogic.canHotSwap(review))
        #expect(RolePipelineDockLogic.canHotSwap(failed, stopped: .failed))
        #expect(RolePipelineDockLogic.canCancel(running))
        #expect(RolePipelineDockLogic.canCancel(blocked))
        #expect(!RolePipelineDockLogic.canCancel(waiting))
        #expect(!RolePipelineDockLogic.canCancel(closed))
        #expect(!RolePipelineDockLogic.canCancel(review))
        #expect(!RolePipelineDockLogic.canCancel(completed))
    }

    @Test func recoveryCopyHumanReasonAndFoldedTechnicalDetails() {
        let summary = Self.makeSummary(
            state: .needsUser, effectiveState: .blocked,
            lastFinding: "raw finding /secret/path",
            lastHead: "abc1234567890",
            lastArtifact: "/tmp/artifact",
            visibleInDock: true,
            attentionState: .ownerActionRequired, ownerActionRequired: true,
            handler: RolePipelineHandler(kind: .stageAgent, role: .init("@dev"), retryCount: 1, maxRetries: 2),
            humanReason: "Stage 2 (@dev) is blocked and needs your decision.",
            suggestedActions: [.retryStage, .unblock, .skipReview, .handoffSupervisor, .archive, .unknown("future")],
            technicalDetail: "state=needs_user; task=/usr/local/bin/check"
        )
        #expect(RolePipelineDockLogic.suggestedActions(summary).map(\.rawValue) ==
                ["retry_stage", "unblock", "skip_review", "handoff_supervisor", "archive"])
        #expect(RolePipelineDockLogic.recoveryLabel(.retryStage) == String(localized: "Retry stage"))
        #expect(RolePipelineDockLogic.attentionWord(summary) == String(localized: "Needs your action"))
        #expect(RolePipelineDockLogic.handlerText(summary).contains("@dev"))
        #expect(RolePipelineDockLogic.handlerText(summary).contains("1/2"))
        #expect(RolePipelineDockLogic.primaryReason(summary) == "Stage 2 (@dev) is blocked and needs your decision.")
        #expect(!RolePipelineDockLogic.primaryReason(summary).contains("/secret/path"))
        let detail = RolePipelineDockLogic.technicalDetailText(summary)
        #expect(detail.contains("/usr/local/bin/check"))
        #expect(detail.contains("abc1234567890"))
        #expect(detail.contains("raw finding /secret/path"))
        #expect(detail.contains("/tmp/artifact"))
        let failure409 = RolePipelineDockLogic.recoveryFailure(status: 409)
        #expect(failure409.refresh)
        #expect(failure409.message == String(localized: "The pipeline changed, so it was refreshed. Try again."))
        #expect(RolePipelineDockLogic.recoveryFailure(status: 400).refresh)
        #expect(RolePipelineDockLogic.recoveryFailure(status: 405).refresh)
        #expect(!RolePipelineDockLogic.recoveryFailure(status: 500).refresh)
        #expect(RolePipelineDockLogic.stateLabel(.blocked) == String(localized: "Blocked"))
        #expect(RolePipelineDockLogic.stateLabel(.receiptMissing) == String(localized: "Stopped without a receipt"))
        #expect(RolePipelineDockLogic.stateLabel(.taskWaiting) == String(localized: "Waiting on an outside step"))
        #expect(RolePipelineDockLogic.stateLabel(.closed) == String(localized: "Closed"))
    }

    @Test func narrowTaskSummaryMapsOriginSupervisorAndPipelineAttribution() throws {
        let payload = Data(#"""
        {
          "id": "t_narrow",
          "manager": "assistant",
          "title": "Fix the export button",
          "phase": "working",
          "updated_at": "2026-12-23T08:00:00Z",
          "effective_direction_id": "dir-eff",
          "origin": "conv-explore",
          "supervisor": "conv-sup",
          "working": {"reason": "running"},
          "role_pipeline": {
            "state": "running",
            "effective_state": "running",
            "revision": 5,
            "current": 0,
            "total": 2,
            "rework_rounds": 0,
            "max_rework_rounds": 2,
            "stages": [
              {"id": "s1", "kind": "implement", "role": "dev", "current": true},
              {"id": "s2", "kind": "review", "role": "reviewer"}
            ],
            "updated_at": "2026-12-23T08:00:00Z",
            "visible_in_dock": true,
            "attention_state": "auto_processing",
            "owner_action_required": false,
            "handler": {"kind": "stage_agent", "role": "dev", "retry_count": 1, "max_retries": 2},
            "human_reason": "Stage 1 (dev) is working on the task.",
            "suggested_actions": ["nudge_receipt", "retry_stage"],
            "technical_detail": "state=running stage=1/2"
          }
        }
        """#.utf8)
        let wire = try JSON.decoder.decode(CoreTaskSummaryWire.self, from: payload)
        let item = wire.todo()
        #expect(item.origin == "conv-explore")
        #expect(item.effectiveDirectionID == "dir-eff")
        #expect(item.supervision?.supervisor == "conv-sup")
        #expect(item.rolePipeline?.effectiveState == .running)
        #expect(item.rolePipeline?.visibleInDock == true)
        #expect(item.rolePipeline?.attentionState == .autoProcessing)
        #expect(item.rolePipeline?.ownerActionRequired == false)
        #expect(item.rolePipeline?.handler?.retryCount == 1)
        #expect(item.rolePipeline?.humanReason == "Stage 1 (dev) is working on the task.")
        #expect(item.rolePipeline?.suggestedActions?.map(\.rawValue) == ["nudge_receipt", "retry_stage"])
        #expect(item.rolePipeline?.technicalDetail == "state=running stage=1/2")
        // A handed-to-supervisor task belongs to that supervisor, not its origin (#34324).
        #expect(RolePipelineDockLogic.belongsToConversation(item, conversation: "conv-sup", isMain: false, manager: "assistant"))
        #expect(!RolePipelineDockLogic.belongsToConversation(item, conversation: "conv-explore", isMain: false, manager: "assistant"))

        // An ordinary exploration conversation with no direction still attributes through the narrow origin.
        let ordinary = Data(#"""
        {"id":"t_ord","manager":"assistant","title":"Explore","phase":"working","updated_at":"2026-12-23T08:00:00Z",
         "origin":"conv-explore","working":{"reason":"running"},
         "role_pipeline":{"state":"running","current":0,"total":1,"rework_rounds":0,"max_rework_rounds":1,
          "stages":[{"id":"s1","kind":"implement","role":"dev","current":true}],"updated_at":"2026-12-23T08:00:00Z"}}
        """#.utf8)
        let ordinaryItem = try JSON.decoder.decode(CoreTaskSummaryWire.self, from: ordinary).todo()
        #expect(ordinaryItem.effectiveDirectionID == nil)
        #expect(ordinaryItem.origin == "conv-explore")
        #expect(RolePipelineDockLogic.belongsToConversation(ordinaryItem, conversation: "conv-explore", isMain: false, manager: "assistant"))

        // Older Hub without origin/supervisor keeps the resolved direction as the legacy home.
        let old = Data(#"""
        {"id":"t_old","manager":"assistant","title":"Old","phase":"working","updated_at":"2026-12-23T08:00:00Z",
         "effective_direction_id":"dir-legacy"}
        """#.utf8)
        let oldItem = try JSON.decoder.decode(CoreTaskSummaryWire.self, from: old).todo()
        #expect(oldItem.origin == "dir-legacy")
        #expect(oldItem.effectiveDirectionID == "dir-legacy")
        #expect(oldItem.supervision == nil)

        let review = Data(#"""
        {"id":"t_review","manager":"assistant","title":"Review","phase":"pending_review","updated_at":"2026-12-23T08:00:00Z",
         "supervisor":"conv-sup"}
        """#.utf8)
        let reviewItem = try JSON.decoder.decode(CoreTaskSummaryWire.self, from: review).todo()
        #expect(reviewItem.supervision?.supervisor == "conv-sup")
        #expect(reviewItem.supervision?.state == "user_check")

        let reviewing = Data(#"""
        {"id":"t_reviewing","manager":"assistant","title":"Reviewing","phase":"working","updated_at":"2026-12-23T08:00:00Z",
         "supervisor":"conv-sup","working":{"reason":"reviewing"}}
        """#.utf8)
        let reviewingItem = try JSON.decoder.decode(CoreTaskSummaryWire.self, from: reviewing).todo()
        #expect(reviewingItem.supervision?.supervisor == "conv-sup")
        #expect(reviewingItem.supervision?.state == "pending_review")
    }

    @Test func handedOutKeepsCardsFeedAndPlansAndRespectsManager() throws {
        let planData = Data(#"{"id":"p1","conversation":"conv-explore","state":"open","tasks":[{"title":"P","prompt":"p","machine":"m","cwd":"/","todo_id":"t_plan"}]}"#.utf8)
        let plans = ["p1": try JSON.decoder.decode(TaskPlan.self, from: planData)]
        let cards = [FeedTaskCard(id: "card_1", todoID: "t_card", planID: nil, index: nil, at: Date(), updatedAt: Date(),
                                  state: "running", reason: nil, receiptID: nil, reportID: nil)]
        let feed = [
            FeedItem(id: "f1", conversation: "conv-explore", at: Date(), kind: .task, ref: "t_feed", todoWriteSeq: nil, body: nil),
            FeedItem(id: "f2", conversation: "conv-explore", at: Date(), kind: .message, ref: "t_ignored", todoWriteSeq: nil, body: nil),
        ]
        let decodedFeed = try JSON.decoder.decode(APIClient.FeedResponse.self, from: Data(#"""
        {"items":[],"task_cards":[{"id":"card_1","todo_id":"t_card","at":"2026-12-23T08:00:00Z","updated_at":"2026-12-23T08:00:00Z","state":"running"}]}
        """#.utf8))
        #expect(decodedFeed.taskCards?.first?.todoID == "t_card")
        let handedOut = RolePipelineDockLogic.conversationHandedOutIDs(conversation: "conv-explore", cards: decodedFeed.taskCards ?? cards, feed: feed, plans: plans)
        #expect(handedOut == ["t_card", "t_feed", "t_plan"])

        let summary = Self.makeSummary()
        let dropped = TodoItem(id: "t_dropped", title: "Dropped", origin: "conv-other",
                               supervision: TaskSupervision(supervisor: "dir_other", state: "working"),
                               manager: "assistant", rolePipeline: summary)
        let cardTodo = TodoItem(id: "t_card", title: "Card", origin: "conv-other",
                                supervision: TaskSupervision(supervisor: "dir_other", state: "working"),
                                manager: "assistant", rolePipeline: summary)
        let feedTodo = TodoItem(id: "t_feed", title: "Feed", origin: "conv-other",
                                supervision: TaskSupervision(supervisor: "dir_other", state: "working"),
                                manager: "assistant", rolePipeline: summary)
        let planTodo = TodoItem(id: "t_plan", title: "Plan", origin: "conv-other",
                                supervision: TaskSupervision(supervisor: "dir_other", state: "working"),
                                manager: "assistant", rolePipeline: summary)
        let originOnly = TodoItem(id: "t_origin", title: "Origin only", origin: "conv-other",
                                  manager: "assistant", rolePipeline: summary)
        let otherManager = TodoItem(id: "t_card", title: "Other manager", origin: "conv-other",
                                    supervision: TaskSupervision(supervisor: "dir_other", state: "working"),
                                    manager: "mgr-other", rolePipeline: summary)
        let all = [dropped, cardTodo, feedTodo, planTodo, originOnly, otherManager]

        // (a) Another supervisor's task with no card, feed item or plan here stays out.
        #expect(!RolePipelineDockLogic.belongsToConversation(dropped, conversation: "conv-explore", isMain: false,
                                                              manager: "assistant", handedOut: handedOut))
        // (b) A card, feed item or plan naming the task keeps it in this conversation.
        #expect(RolePipelineDockLogic.belongsToConversation(cardTodo, conversation: "conv-explore", isMain: false,
                                                            manager: "assistant", handedOut: handedOut))
        #expect(RolePipelineDockLogic.belongsToConversation(feedTodo, conversation: "conv-explore", isMain: false,
                                                            manager: "assistant", handedOut: handedOut))
        #expect(RolePipelineDockLogic.belongsToConversation(planTodo, conversation: "conv-explore", isMain: false,
                                                            manager: "assistant", handedOut: handedOut))
        // The no-supervisor branch respects handedOut too.
        #expect(RolePipelineDockLogic.belongsToConversation(originOnly, conversation: "conv-explore", isMain: false,
                                                            manager: "assistant", handedOut: ["t_origin"]))
        // (c) Cross-manager tasks never show even when handedOut names them.
        #expect(!RolePipelineDockLogic.belongsToConversation(otherManager, conversation: "conv-explore", isMain: false,
                                                              manager: "assistant", handedOut: handedOut))

        let visible = RolePipelineDockLogic.visiblePipelines(todos: all, conversation: "conv-explore", isMain: false,
                                                              manager: "assistant", handedOut: handedOut)
        #expect(Set(visible.map(\.id)) == Set(["t_card", "t_feed", "t_plan"]))
        #expect(RolePipelineDockLogic.activeCount(todos: all, conversation: "conv-explore", isMain: false,
                                                  manager: "assistant", handedOut: handedOut) == 3)
    }

    @Test func serverDecisionLaterHidesLegacySupervisorRoundOnlyForItsRound() throws {
        let payload = Data(#"""
        {
          "id": "t_later",
          "title": "Deferred round",
          "manager": "assistant",
          "ask": {"outcome": "decide", "asked_at": "2026-12-21T10:00:00Z", "verdict": "Choose"},
          "decision_later": {"round_at": "2026-12-21T10:00:00Z", "later_until": "2026-12-21T12:00:00Z", "receipt": "r1"}
        }
        """#.utf8)
        let decoded = try JSON.decoder.decode(TodoItem.self, from: payload)
        #expect(decoded.decisionLater?.roundAt == "2026-12-21T10:00:00Z")
        #expect(decoded.activeDecisionLater?.receipt == "r1")

        let legacy = Self.makeSummary(state: .needsUser)
        let deferred = TodoItem(id: "t_later", title: "Deferred",
                                supervision: TaskSupervision(supervisor: "main", state: "needs_user"),
                                ask: decoded.ask, manager: "assistant", decisionReview: decoded.decisionReview,
                                decisionLater: decoded.decisionLater, rolePipeline: legacy)
        #expect(!RolePipelineDockLogic.needsOwner(deferred, stopped: nil, deferredDecision: false))
        let stale = TodoItem(id: "t_later", title: "Stale",
                             supervision: TaskSupervision(supervisor: "main", state: "needs_user"),
                             ask: decoded.ask, manager: "assistant", decisionReview: decoded.decisionReview,
                             decisionLater: TodoDecisionLater(roundAt: "2026-12-20T10:00:00Z", laterUntil: "2026-12-20T12:00:00Z", receipt: "old"),
                             rolePipeline: legacy)
        #expect(RolePipelineDockLogic.needsOwner(stale, stopped: nil, deferredDecision: false))
    }

    @Test func resumeLabelUsesLocalizationTableForZhHansAndJa() throws {
        let rework = Self.makeSummary(current: 2, reworkRounds: 3, maxReworkRounds: 3)
        let retry = Self.makeSummary(current: 1, reworkRounds: 0, maxReworkRounds: 3)
        #expect(RolePipelineDockLogic.resumeLabel(rework) == String(localized: "Continue rework"))
        #expect(RolePipelineDockLogic.resumeLabel(retry) == String(localized: "Retry stage"))

        let zh = try #require(Self.localizedBundle("zh-Hans"), "zh-Hans Localizable strings missing")
        let ja = try #require(Self.localizedBundle("ja"), "ja Localizable strings missing")
        #expect(zh.localizedString(forKey: "Continue rework", value: nil, table: nil) == "继续返工")
        #expect(zh.localizedString(forKey: "Retry stage", value: nil, table: nil) == "重试当前阶段")
        #expect(ja.localizedString(forKey: "Continue rework", value: nil, table: nil) == "やり直しを再開")
        #expect(ja.localizedString(forKey: "Retry stage", value: nil, table: nil) == "現在のステージを再試行")
        // Apple tests run in zh-Hans: the button label must come from the table, not the raw English key.
        if Locale.current.language.languageCode?.identifier == "zh" {
            #expect(RolePipelineDockLogic.resumeLabel(rework) == "继续返工")
            #expect(RolePipelineDockLogic.resumeLabel(rework) != "Continue rework")
            #expect(RolePipelineDockLogic.resumeLabel(retry) == "重试当前阶段")
            #expect(RolePipelineDockLogic.resumeLabel(retry) != "Retry stage")
        }
    }

    @Test func skipReviewRequiresAlertConfirmationBeforeRecover() async throws {
        try Self.enableAccessibility(true)
        defer { try? Self.enableAccessibility(false) }
        let summary = Self.makeSummary(
            effectiveState: .blocked,
            revision: 7,
            attentionState: .ownerActionRequired,
            ownerActionRequired: true,
            suggestedActions: [.skipReview]
        )
        let todo = TodoItem(id: "t-skip", title: "Skip review task", manager: "assistant", rolePipeline: summary)
        let item = RolePipelineDockItem(todo: todo, summary: summary)
        var recovered: [(String, RolePipelineRecoveryKind)] = []
        let card = MainPipelineDockCard(
            items: [item],
            selectedID: nil,
            onSelect: { _ in },
            onOpenTask: { _ in },
            onSwapRole: { _, _ in },
            onRecover: { todo, action in recovered.append((todo.id, action)) },
            onCancel: { _ in },
            onResume: { _ in },
            onCollapse: {}
        )
        let window = Self.testWindow(card)
        defer { window.isHidden = true; window.rootViewController = nil }

        try await Self.waitUntil { Self.element("pipeline-recover-skip_review", in: window) != nil }
        let button = try #require(Self.element("pipeline-recover-skip_review", in: window))
        #expect(button.object.accessibilityActivate())
        try await Self.waitUntil { Self.topPresented(in: window) is UIAlertController }
        #expect(recovered.isEmpty, "skip_review called recover before confirmation")
        let alert = try #require(Self.topPresented(in: window) as? UIAlertController)
        #expect(alert.title == String(localized: "Skip the review?"))

        // Cancel sends nothing and closes the alert.
        await Self.pressAlertButton(String(localized: "Cancel"), in: alert)
        try await Self.waitUntil { Self.topPresented(in: window) == nil }
        #expect(recovered.isEmpty, "Cancel still called recover")

        // Trigger again and confirm: only now does recover run, with skip_review.
        let retrigger = try #require(Self.element("pipeline-recover-skip_review", in: window))
        #expect(retrigger.object.accessibilityActivate())
        try await Self.waitUntil { Self.topPresented(in: window) is UIAlertController }
        let confirmAlert = try #require(Self.topPresented(in: window) as? UIAlertController)
        await Self.pressAlertButton(String(localized: "Confirm skip review"), in: confirmAlert)
        try await Self.waitUntil { !recovered.isEmpty }
        #expect(recovered.count == 1)
        #expect(recovered.first?.0 == "t-skip")
        #expect(recovered.first?.1 == .skipReview)
    }

    @Test func renderDemoScreenshotsWhenRequested() throws {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_DEMO_SHOTS_DIR"], !dir.isEmpty else { return }
        let outDir = URL(fileURLWithPath: dir, isDirectory: true)
        try FileManager.default.createDirectory(at: outDir, withIntermediateDirectories: true)

        let singleTodo = TodoItem(
            id: "p1",
            title: "修复弱网登录闪退",
            origin: "main",
            rolePipeline: Self.makeSummary(
                state: .running,
                current: 2,
                stages: [
                    .init(id: .init("s1"), kind: .investigate, role: .init("scout"), done: true),
                    .init(id: .init("s2"), kind: .implement, role: .init("coder"), done: true),
                    .init(
                        id: .init("s3"),
                        kind: .verify,
                        role: .init("verifier"),
                        current: true,
                        verifySeats: [
                            .init(role: .init("sec"), state: .passed),
                            .init(role: .init("perf"), state: .running),
                        ]
                    ),
                ]
            )
        )
        let reworkTodo = TodoItem(
            id: "p2",
            title: "优化同步队列背压",
            origin: "main",
            rolePipeline: Self.makeSummary(
                state: .rework,
                current: 1,
                reworkRounds: 1,
                maxReworkRounds: 3,
                lastFinding: "重试超时退避在断网恢复时缺少随机抖动。"
            )
        )
        let ownerTodo = TodoItem(
            id: "p3",
            title: "需要你决定才能继续",
            origin: "main",
            rolePipeline: Self.makeSummary(
                state: .needsUser,
                effectiveState: .blocked,
                current: 1,
                reworkRounds: 1,
                revision: 7,
                visibleInDock: true,
                attentionState: .ownerActionRequired,
                ownerActionRequired: true,
                handler: RolePipelineHandler(kind: .owner),
                humanReason: "Stage 2 (@coder) is blocked and needs your decision.",
                suggestedActions: [.retryStage, .unblock, .skipReview, .handoffSupervisor, .archive],
                technicalDetail: "state=needs_user stage=2/3 effective=blocked; last_receipt=blocked: /usr/local/bin/check"
            )
        )
        let autoTodo = TodoItem(
            id: "p4",
            title: "修复弱网登录闪退",
            origin: "main",
            rolePipeline: Self.makeSummary(
                state: .running,
                effectiveState: .running,
                current: 2,
                revision: 5,
                visibleInDock: true,
                attentionState: .autoProcessing,
                ownerActionRequired: false,
                handler: RolePipelineHandler(kind: .stageAgent, role: .init("@verifier")),
                humanReason: "Stage 3 (@verifier) is checking the commit.",
                suggestedActions: [],
                technicalDetail: "state=running stage=3/3 effective=running"
            )
        )
        let singleItem = RolePipelineDockItem(todo: singleTodo, summary: singleTodo.rolePipeline!, stopped: nil)
        let reworkItem = RolePipelineDockItem(todo: reworkTodo, summary: reworkTodo.rolePipeline!, stopped: nil)
        let ownerItem = RolePipelineDockItem(todo: ownerTodo, summary: ownerTodo.rolePipeline!, stopped: nil)
        let autoItem = RolePipelineDockItem(todo: autoTodo, summary: autoTodo.rolePipeline!, stopped: nil)

        try savePNG(
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                RolePipelineLaunchReceipt(summary: singleItem.summary)
                HStack(spacing: Theme.Space.s) {
                    MainPipelineDockEntry(items: [singleItem], expanded: false, handoffFlash: nil, onToggle: {})
                    Spacer()
                }
            }
            .padding(Theme.Space.l)
            .frame(width: 390)
            .background(Theme.pageBackground)
            .environment(\.colorScheme, .light)
            .environment(\.locale, Locale(identifier: "zh-Hans")),
            style: .light,
            to: outDir.appendingPathComponent("ios-single-collapsed-light.png")
        )

        try savePNG(
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                MainPipelineDockCard(
                    items: [singleItem],
                    selectedID: singleItem.id,
                    onSelect: { _ in },
                    onOpenTask: { _ in },
                    onSwapRole: { _, _ in },
                    onCollapse: {}
                )
                HStack(spacing: Theme.Space.s) {
                    MainPipelineDockEntry(items: [singleItem], expanded: true, handoffFlash: nil, onToggle: {})
                    Spacer()
                }
            }
            .padding(Theme.Space.l)
            .frame(width: 390)
            .background(Theme.pageBackground)
            .environment(\.colorScheme, .dark)
            .environment(\.locale, Locale(identifier: "zh-Hans")),
            style: .dark,
            to: outDir.appendingPathComponent("ios-single-expanded-dark.png")
        )

        try savePNG(
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                MainPipelineDockCard(
                    items: [reworkItem, singleItem],
                    selectedID: nil,
                    onSelect: { _ in },
                    onOpenTask: { _ in },
                    onSwapRole: { _, _ in },
                    onCollapse: {}
                )
                HStack(spacing: Theme.Space.s) {
                    MainPipelineDockEntry(items: [reworkItem, singleItem], expanded: true, handoffFlash: nil, onToggle: {})
                    Spacer()
                }
            }
            .padding(Theme.Space.l)
            .frame(width: 390)
            .background(Theme.pageBackground)
            .environment(\.colorScheme, .light)
            .environment(\.locale, Locale(identifier: "zh-Hans")),
            style: .light,
            to: outDir.appendingPathComponent("ios-multi-rework-light.png")
        )

        try savePNG(
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                MainPipelineDockCard(
                    items: [ownerItem],
                    selectedID: ownerItem.id,
                    onSelect: { _ in },
                    onOpenTask: { _ in },
                    onSwapRole: { _, _ in },
                    onCollapse: {}
                )
                HStack(spacing: Theme.Space.s) {
                    MainPipelineDockEntry(items: [ownerItem, autoItem], expanded: true, handoffFlash: nil, onToggle: {})
                    Spacer()
                }
            }
            .padding(Theme.Space.l)
            .frame(width: 390)
            .background(Theme.pageBackground)
            .environment(\.colorScheme, .light)
            .environment(\.locale, Locale(identifier: "zh-Hans")),
            style: .light,
            to: outDir.appendingPathComponent("ios-owner-recovery-light.png")
        )

        try savePNG(
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                MainPipelineDockCard(
                    items: [ownerItem, autoItem],
                    selectedID: nil,
                    onSelect: { _ in },
                    onOpenTask: { _ in },
                    onSwapRole: { _, _ in },
                    onCollapse: {}
                )
                HStack(spacing: Theme.Space.s) {
                    MainPipelineDockEntry(items: [autoItem], expanded: false, handoffFlash: nil, onToggle: {})
                    Spacer()
                }
            }
            .padding(Theme.Space.l)
            .frame(width: 390)
            .background(Theme.pageBackground)
            .environment(\.colorScheme, .dark)
            .environment(\.locale, Locale(identifier: "zh-Hans")),
            style: .dark,
            to: outDir.appendingPathComponent("ios-owner-recovery-dark.png")
        )
    }

    private struct RenderError: Error {}

    private static func localizedBundle(_ code: String) -> Bundle? {
        Bundle.main.path(forResource: code, ofType: "lproj").flatMap(Bundle.init(path:))
    }

    private static func enableAccessibility(_ on: Bool) throws {
        let handle = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        let set = try #require(dlsym(handle, "_AXSSetAutomationEnabled"))
        typealias Enable = @convention(c) (Int32) -> Void
        unsafeBitCast(set, to: Enable.self)(on ? 1 : 0)
    }

    private static func element(_ id: String, in window: UIWindow) -> RuntimeCLI.Element? {
        RuntimeCLI.elements(matching: ["id": id]).first { RuntimeCLI.view(of: $0.object)?.window === window }
    }

    private static func topPresented(in window: UIWindow) -> UIViewController? {
        var top = window.rootViewController?.presentedViewController
        while let next = top?.presentedViewController { top = next }
        return top
    }

    private static func testWindow<V: View>(_ root: V) -> UIWindow {
        let size = CGSize(width: 390, height: 700)
        let window: UIWindow
        if let scene = UIApplication.shared.connectedScenes.compactMap({ $0 as? UIWindowScene }).first {
            window = UIWindow(windowScene: scene)
            window.frame = CGRect(origin: .zero, size: size)
        } else {
            window = UIWindow(frame: CGRect(origin: .zero, size: size))
        }
        window.windowLevel = .alert + 1
        window.rootViewController = UIHostingController(rootView: root)
        window.makeKeyAndVisible()
        return window
    }

    private static func waitUntil(timeout: TimeInterval = 3, _ condition: @escaping @MainActor () -> Bool) async throws {
        let deadline = Date().addingTimeInterval(timeout)
        while !condition() && Date() < deadline {
            try await Task.sleep(for: .milliseconds(20))
        }
        #expect(condition())
    }

    private static func pressAlertButton(_ title: String, in alert: UIAlertController) async {
        guard let action = alert.actions.first(where: { $0.title == title }), let block = action.value(forKey: "handler") else {
            Issue.record("no \(title) in the alert: \(alert.actions.map { $0.title ?? "" })")
            return
        }
        typealias Handler = @convention(block) (UIAlertAction) -> Void
        let handler = unsafeBitCast(block as AnyObject, to: Handler.self)
        await withCheckedContinuation { (c: CheckedContinuation<Void, Never>) in
            alert.dismiss(animated: true) {
                handler(action)
                c.resume()
            }
        }
    }

    private func savePNG<V: View>(_ view: V, style: UIUserInterfaceStyle, to url: URL) throws {
        // Render through a real UIHostingController inside a UIWindow so UIKit-backed
        // ScrollView and Menu (UIButton) controls rasterize identically to device.
        let host = UIHostingController(rootView: view)
        host.overrideUserInterfaceStyle = style
        host.safeAreaRegions = []
        let targetWidth: CGFloat = 390
        let fitting = host.sizeThatFits(in: CGSize(width: targetWidth, height: UIView.layoutFittingExpandedSize.height))
        let size = CGSize(width: targetWidth, height: max(ceil(fitting.height), 120))
        let window: UIWindow
        if let scene = UIApplication.shared.connectedScenes.compactMap({ $0 as? UIWindowScene }).first {
            window = UIWindow(windowScene: scene)
            window.frame = CGRect(origin: .zero, size: size)
        } else {
            window = UIWindow(frame: CGRect(origin: .zero, size: size))
        }
        window.overrideUserInterfaceStyle = style
        window.backgroundColor = style == .dark ? .black : .white
        window.rootViewController = host
        host.view.frame = window.bounds
        window.makeKeyAndVisible()
        host.view.setNeedsLayout()
        host.view.layoutIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.05))
        let format = UIGraphicsImageRendererFormat()
        format.scale = 2.0
        format.opaque = true
        let renderer = UIGraphicsImageRenderer(size: size, format: format)
        let image = renderer.image { _ in
            window.drawHierarchy(in: window.bounds, afterScreenUpdates: true)
        }
        window.isHidden = true
        window.rootViewController = nil
        guard let data = image.pngData() else {
            throw RenderError()
        }
        try data.write(to: url)
    }
}
