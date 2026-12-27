package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AssistantTaskCard
import persona.core.contracts.DecisionReview
import persona.core.contracts.FeedItem
import persona.core.contracts.PlanTask
import persona.core.contracts.JsonCodec
import persona.core.contracts.Supervision
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskReview
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDecisionLater
import persona.core.contracts.generated.CollaborationRoleSlug
import persona.core.contracts.generated.RolePipelineAttentionState
import persona.core.contracts.generated.RolePipelineEffectiveState
import persona.core.contracts.generated.RolePipelineHandler
import persona.core.contracts.generated.RolePipelineHandlerKind
import persona.core.contracts.generated.RolePipelineRecoveryKind
import persona.core.contracts.generated.RolePipelineSeatState
import persona.core.contracts.generated.RolePipelineStageID
import persona.core.contracts.generated.RolePipelineStageKind
import persona.core.contracts.generated.RolePipelineState
import persona.core.contracts.generated.RolePipelineSummary
import persona.core.contracts.generated.RolePipelineSummarySeat
import persona.core.contracts.generated.RolePipelineSummaryStage
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoSummary
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoWait
import persona.core.contracts.generated.TodoWaitKind
import persona.core.domain.tasks.TriageStatus
import persona.core.domain.tasks.activeDecisionLater

class MainPipelineDockTest {
    private fun summary(
        state: RolePipelineState = RolePipelineState.Running,
        effectiveState: RolePipelineEffectiveState? = null,
        current: Int = 1,
        reworkRounds: Int = 0,
        updatedAt: String = "2026-12-21T10:00:00Z",
        revision: Int? = null,
        visibleInDock: Boolean? = null,
        attentionState: RolePipelineAttentionState? = null,
        ownerActionRequired: Boolean? = null,
        handler: RolePipelineHandler? = null,
        humanReason: String? = null,
        suggestedActions: List<RolePipelineRecoveryKind>? = null,
        technicalDetail: String? = null,
        lastFinding: String? = null,
        lastHead: String? = null,
        lastArtifact: String? = null,
        stages: List<RolePipelineSummaryStage>? = null,
    ) = RolePipelineSummary(
        state = state,
        effectiveState = effectiveState,
        revision = revision,
        current = current,
        total = (stages ?: defaultStages(state, current)).size,
        reworkRounds = reworkRounds,
        maxReworkRounds = 3,
        stages = stages ?: defaultStages(state, current),
        lastHead = lastHead,
        lastArtifact = lastArtifact,
        lastFinding = lastFinding,
        updatedAt = updatedAt,
        visibleInDock = visibleInDock,
        attentionState = attentionState,
        ownerActionRequired = ownerActionRequired,
        handler = handler,
        humanReason = humanReason,
        suggestedActions = suggestedActions,
        technicalDetail = technicalDetail,
    )

    private fun defaultStages(state: RolePipelineState, current: Int) = listOf(
        RolePipelineSummaryStage(RolePipelineStageID("s1"), RolePipelineStageKind.Investigate, CollaborationRoleSlug("scout"), done = current > 0, current = current == 0),
        RolePipelineSummaryStage(RolePipelineStageID("s2"), RolePipelineStageKind.Implement, CollaborationRoleSlug("coder"), done = current > 1, current = current == 1, sentBack = state == RolePipelineState.Rework),
        RolePipelineSummaryStage(
            RolePipelineStageID("s3"),
            RolePipelineStageKind.Verify,
            CollaborationRoleSlug("verifier"),
            done = current > 2,
            current = current == 2,
            verifySeats = listOf(
                RolePipelineSummarySeat(CollaborationRoleSlug("sec"), RolePipelineSeatState.Passed),
                RolePipelineSummarySeat(CollaborationRoleSlug("perf"), RolePipelineSeatState.Running),
            ),
        ),
    )

    @Test fun todoDecodesRolePipelineAndDirectionFieldsLeniently() {
        val legacy = JsonCodec.decodeFromString(Todo.serializer(), """{"id":"t-old","title":"Old"}""")
        assertNull(legacy.rolePipeline)
        assertNull(legacy.directionId)
        assertNull(legacy.effectiveDirectionId)

        val full = JsonCodec.decodeFromString(
            Todo.serializer(),
            """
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
                  {"id":"s1","kind":"investigate","role":"scout","done":true},
                  {"id":"s2","kind":"implement","role":"coder","current":true,"sent_back":true},
                  {"id":"s3","kind":"review","role":"reviewer"}
                ],
                "updated_at": "2026-12-21T10:05:00Z"
              }
            }
            """.trimIndent(),
        )
        assertEquals(RolePipelineState.Rework, full.rolePipeline?.state)
        assertEquals(1, full.rolePipeline?.current)
        assertEquals(3, full.rolePipeline?.stages?.size)
        assertEquals("dir-1", full.directionId)
        assertEquals("dir-eff", full.effectiveDirectionId)
    }

    @Test fun scopingMatchesMainDirectionAndOrdinaryAssistant() {
        val mainTodo = Todo(id = "t1", title = "Main", origin = "main-1", manager = "m1", rolePipeline = summary())
        val effTodo = Todo(id = "t2", title = "Eff", origin = "other", manager = "m1", effectiveDirectionId = "chat-dir", rolePipeline = summary())
        val dirTodo = Todo(id = "t3", title = "Dir", origin = "other", manager = "m1", directionId = "chat-dir", rolePipeline = summary())
        val supTodo = Todo(id = "t4", title = "Sup", origin = "other", manager = "m1", supervision = Supervision(supervisor = "chat-dir"), rolePipeline = summary())
        val ordTodo = Todo(id = "t5", title = "Ord", origin = "chat-ord", manager = "m1", rolePipeline = summary())
        val otherMgr = Todo(id = "t6", title = "OtherMgr", origin = "main-1", manager = "m2", rolePipeline = summary())
        val normal = Todo(id = "t7", title = "Normal", origin = "main-1", manager = "m1")
        val done = Todo(id = "t8", title = "Done", origin = "main-1", manager = "m1", rolePipeline = summary(state = RolePipelineState.Completed))
        val all = listOf(mainTodo, effTodo, dirTodo, supTodo, ordTodo, otherMgr, normal, done)

        val mainVisible = MainPipelineDockLogic.visiblePipelines(all, "main-1", isMain = true, manager = "m1")
        assertEquals(setOf("t1", "t2", "t3", "t4", "t5"), mainVisible.map { it.todo.id }.toSet())
        assertEquals(5, MainPipelineDockLogic.activeCount(all, "main-1", isMain = true, manager = "m1"))

        val dirVisible = MainPipelineDockLogic.visiblePipelines(all, "chat-dir", isMain = false, manager = "m1")
        assertEquals(setOf("t2", "t3", "t4"), dirVisible.map { it.todo.id }.toSet())

        val ordVisible = MainPipelineDockLogic.visiblePipelines(all, "chat-ord", isMain = false, manager = "m1")
        assertEquals(listOf("t5"), ordVisible.map { it.todo.id })

        val lingerVisible = MainPipelineDockLogic.visiblePipelines(all, "main-1", isMain = true, manager = "m1", lingerIds = setOf("t8"))
        assertTrue(lingerVisible.any { it.todo.id == "t8" })
    }

    @Test fun urgencyOrderAndStoppedDetectionMatchContract() {
        val ready = Todo(id = "ready", title = "Ready", manager = "m", rolePipeline = summary(RolePipelineState.Ready, current = 0, updatedAt = "2026-12-21T10:04:00Z"))
        val running = Todo(id = "run", title = "Run", manager = "m", rolePipeline = summary(RolePipelineState.Running, current = 1, updatedAt = "2026-12-21T10:03:00Z"))
        val rework = Todo(id = "rework", title = "Rework", manager = "m", rolePipeline = summary(RolePipelineState.Rework, current = 1, reworkRounds = 1, updatedAt = "2026-12-21T10:02:00Z"))
        val review = Todo(id = "review", title = "Review", manager = "m", rolePipeline = summary(RolePipelineState.PendingReview, current = 2, updatedAt = "2026-12-21T10:05:00Z"))
        val stopped = Todo(id = "stopped", title = "Stopped", manager = "m", rolePipeline = summary(RolePipelineState.Running, current = 1, updatedAt = "2026-12-21T10:01:00Z"))

        val sorted = MainPipelineDockLogic.visiblePipelines(
            todos = listOf(ready, running, rework, review, stopped),
            conversation = "main",
            isMain = true,
            manager = "m",
            statusOf = { if (it.id == "stopped") TriageStatus.Interrupted else TriageStatus.Working },
        )
        assertEquals(listOf("stopped", "rework", "run", "review", "ready"), sorted.map { it.todo.id })
        assertEquals(RolePipelineStop.Interrupted, sorted.first().stopped)
        assertFalse(MainPipelineDockLogic.isActiveState(RolePipelineState.Completed))
        assertFalse(MainPipelineDockLogic.isActiveState(RolePipelineState.Cancelled))
        assertNull(MainPipelineDockLogic.stoppedState(RolePipelineState.PendingReview, TriageStatus.Failed))
        assertEquals(RolePipelineStop.UsageLimit, MainPipelineDockLogic.stoppedState(RolePipelineState.Running, TriageStatus.UsageLimit))
        assertEquals(RolePipelineStop.Failed, MainPipelineDockLogic.stoppedState(RolePipelineState.Ready, TriageStatus.Failed))
    }

    @Test fun hotSwapEligibilityAndRoleHandleNormalizationMatchServerRules() {
        val singleStage = listOf(
            RolePipelineSummaryStage(RolePipelineStageID("s1"), RolePipelineStageKind.Implement, CollaborationRoleSlug("@coder"), current = true),
        )
        val parallelStage = listOf(
            RolePipelineSummaryStage(
                RolePipelineStageID("s1"),
                RolePipelineStageKind.Verify,
                CollaborationRoleSlug("@verifier"),
                current = true,
                verifySeats = listOf(RolePipelineSummarySeat(CollaborationRoleSlug("@sec"), RolePipelineSeatState.Running)),
            ),
        )
        val base = summary(RolePipelineState.Running, current = 0)
        assertTrue(MainPipelineDockLogic.canHotSwap(base.copy(stages = singleStage, state = RolePipelineState.Running)))
        assertTrue(MainPipelineDockLogic.canHotSwap(base.copy(stages = singleStage, state = RolePipelineState.Rework)))
        assertTrue(MainPipelineDockLogic.canHotSwap(base.copy(stages = singleStage, state = RolePipelineState.Ready)))
        assertFalse(MainPipelineDockLogic.canHotSwap(base.copy(stages = singleStage, state = RolePipelineState.NeedsUser)))
        assertFalse(MainPipelineDockLogic.canHotSwap(base.copy(stages = singleStage, state = RolePipelineState.PendingReview)))
        assertFalse(MainPipelineDockLogic.canHotSwap(base.copy(stages = singleStage, state = RolePipelineState.Completed)))
        assertFalse(MainPipelineDockLogic.canHotSwap(base.copy(stages = parallelStage, state = RolePipelineState.Running)))

        assertEquals("@review", MainPipelineDockLogic.roleTag("review"))
        assertEquals("@review", MainPipelineDockLogic.roleTag("@review"))
        assertTrue(MainPipelineDockLogic.roleTag("coder").equals(MainPipelineDockLogic.roleTag("@Coder"), ignoreCase = true))
    }

    @Test fun effectiveAttentionVisibilityAndOldHubFallback() {
        val autoTodo = Todo(id = "auto", title = "Auto", origin = "main", manager = "m", rolePipeline = summary(
            state = RolePipelineState.Running,
            effectiveState = RolePipelineEffectiveState.ReceiptMissing,
            visibleInDock = true,
            attentionState = RolePipelineAttentionState.AutoProcessing,
            ownerActionRequired = false,
            handler = RolePipelineHandler(RolePipelineHandlerKind.StageAgent, CollaborationRoleSlug("@dev"), retryCount = 1, maxRetries = 2),
        ))
        val ownerTodo = Todo(id = "owner", title = "Owner", origin = "main", manager = "m", rolePipeline = summary(
            state = RolePipelineState.NeedsUser,
            effectiveState = RolePipelineEffectiveState.Blocked,
            visibleInDock = true,
            attentionState = RolePipelineAttentionState.OwnerActionRequired,
            ownerActionRequired = true,
            handler = RolePipelineHandler(RolePipelineHandlerKind.Owner),
        ))
        val done = Todo(id = "done", title = "Done", origin = "main", manager = "m", doneAt = "2026-12-21T10:00:00Z",
            rolePipeline = summary(RolePipelineState.Running, effectiveState = RolePipelineEffectiveState.Completed, visibleInDock = true))
        val failedClosed = Todo(id = "failed", title = "Failed", origin = "main", manager = "m", doneAt = "2026-12-21T10:00:00Z",
            rolePipeline = summary(RolePipelineState.Ready, effectiveState = RolePipelineEffectiveState.Failed, visibleInDock = true))
        val cancelled = Todo(id = "cancelled", title = "Cancelled", origin = "main", manager = "m", cancelledAt = "2026-12-21T10:00:00Z",
            rolePipeline = summary(RolePipelineState.Running, effectiveState = RolePipelineEffectiveState.Failed, visibleInDock = true))
        val superseded = Todo(id = "superseded", title = "Superseded", origin = "main", manager = "m", failedStartSuperseded = true,
            rolePipeline = summary(RolePipelineState.Running, effectiveState = RolePipelineEffectiveState.Failed, visibleInDock = true))
        val waiting = Todo(id = "waiting", title = "Waiting", origin = "main", manager = "m",
            rolePipeline = summary(RolePipelineState.Running, effectiveState = RolePipelineEffectiveState.TaskWaiting, visibleInDock = true))

        assertEquals(RolePipelineAttentionState.AutoProcessing, MainPipelineDockLogic.attention(autoTodo.rolePipeline))
        assertFalse(MainPipelineDockLogic.needsOwner(autoTodo))
        assertTrue(MainPipelineDockLogic.autoProcessing(autoTodo))
        assertTrue(MainPipelineDockLogic.needsOwner(ownerTodo))
        assertFalse(MainPipelineDockLogic.visibleInDock(done))
        assertTrue(MainPipelineDockLogic.visibleInDock(failedClosed))
        assertFalse(MainPipelineDockLogic.visibleInDock(cancelled))
        assertFalse(MainPipelineDockLogic.visibleInDock(superseded))
        assertFalse(MainPipelineDockLogic.visibleInDock(waiting))

        val oldCompleted = Todo(id = "old-done", title = "Old", origin = "main", manager = "m",
            rolePipeline = summary(RolePipelineState.Completed))
        val oldInterrupted = Todo(id = "old-stop", title = "Old stop", origin = "main", manager = "m",
            rolePipeline = summary(RolePipelineState.Running))
        val stopped = MainPipelineDockLogic.stoppedState(oldInterrupted.rolePipeline!!, TriageStatus.Interrupted)
        assertEquals(RolePipelineStop.Interrupted, stopped)
        assertEquals(RolePipelineAttentionState.OwnerActionRequired, MainPipelineDockLogic.attention(oldInterrupted.rolePipeline, stopped))
        assertFalse(MainPipelineDockLogic.visibleInDock(oldCompleted))
        assertEquals(RolePipelineStop.ReceiptMissing, MainPipelineDockLogic.stoppedState(RolePipelineEffectiveState.ReceiptMissing))
    }

    @Test fun parkedAndLegacySupervisorRoundsStayOutOfNeedsOwnerAndSortLast() {
        val owner = Todo(id = "owner", title = "Owner", origin = "main", manager = "m", rolePipeline = summary(
            state = RolePipelineState.NeedsUser, effectiveState = RolePipelineEffectiveState.Blocked,
            attentionState = RolePipelineAttentionState.OwnerActionRequired, ownerActionRequired = true))
        val parkedTodo = Todo(id = "parked", title = "Parked", origin = "main", manager = "m",
            supervision = Supervision(supervisor = "main", state = "parked"),
            rolePipeline = summary(RolePipelineState.NeedsUser, effectiveState = RolePipelineEffectiveState.NeedsUser))
        val waitTodo = Todo(id = "wait", title = "Wait", origin = "main", manager = "m",
            wait = TodoWait(kind = TodoWaitKind.ExternalEvent),
            rolePipeline = summary(RolePipelineState.NeedsUser, effectiveState = RolePipelineEffectiveState.NeedsUser))
        val canWaitTodo = Todo(id = "canwait", title = "CanWait", origin = "main", manager = "m",
            view = TodoSummary(phase = TodoPhase.Waiting, section = TodoListSection.CanWait),
            rolePipeline = summary(RolePipelineState.NeedsUser, effectiveState = RolePipelineEffectiveState.NeedsUser))
        val parkedWithOwner = Todo(id = "parked-owner", title = "Parked owner", origin = "main", manager = "m",
            supervision = Supervision(supervisor = "main", state = "parked"),
            rolePipeline = summary(state = RolePipelineState.NeedsUser, effectiveState = RolePipelineEffectiveState.Blocked,
                attentionState = RolePipelineAttentionState.OwnerActionRequired, ownerActionRequired = true))
        val taskWaiting = Todo(id = "tw", title = "TW", origin = "main", manager = "m",
            rolePipeline = summary(RolePipelineState.Running, effectiveState = RolePipelineEffectiveState.TaskWaiting))
        assertFalse(MainPipelineDockLogic.needsOwner(parkedTodo))
        assertFalse(MainPipelineDockLogic.needsOwner(waitTodo))
        assertFalse(MainPipelineDockLogic.needsOwner(canWaitTodo))
        assertFalse(MainPipelineDockLogic.needsOwner(parkedWithOwner))
        assertTrue(MainPipelineDockLogic.needsOwner(owner))
        assertTrue(MainPipelineDockLogic.urgencyRank(owner, null) < MainPipelineDockLogic.urgencyRank(parkedWithOwner, null))
        assertTrue(MainPipelineDockLogic.urgencyRank(parkedWithOwner, null) < MainPipelineDockLogic.urgencyRank(taskWaiting, null))

        val review = TaskReview(at = "2026-12-21T10:00:00Z", verdict = "needs_user")
        val legacy = summary(RolePipelineState.NeedsUser, effectiveState = RolePipelineEffectiveState.NeedsUser)
        val dismissed = Todo(id = "dismissed", title = "Dismissed", origin = "main", manager = "m",
            supervision = Supervision(supervisor = "main", state = "needs_user", reviews = listOf(review)),
            decisionReview = DecisionReview(reviewAt = "2026-12-21T10:00:00Z", dismissalId = "d1"),
            rolePipeline = legacy)
        val dismissedNoLatest = Todo(id = "dismissed2", title = "Dismissed", origin = "main", manager = "m",
            supervision = Supervision(supervisor = "main", state = "needs_user"),
            decisionReview = DecisionReview(reviewAt = "2026-12-21T10:00:00Z", dismissalId = "d1"),
            rolePipeline = legacy)
        val activeRound = Todo(id = "round", title = "Round", origin = "main", manager = "m",
            supervision = Supervision(supervisor = "main", state = "needs_user", reviews = listOf(review)),
            decisionReview = DecisionReview(reviewAt = "2026-12-21T10:00:00Z"),
            rolePipeline = legacy)
        assertFalse(MainPipelineDockLogic.needsOwner(dismissed))
        assertFalse(MainPipelineDockLogic.needsOwner(dismissedNoLatest))
        assertTrue(MainPipelineDockLogic.needsOwner(activeRound))
        assertFalse(MainPipelineDockLogic.needsOwner(activeRound, deferredDecision = true))
        val visible = MainPipelineDockLogic.visiblePipelines(listOf(owner, parkedWithOwner), "main", isMain = true, manager = "m")
        assertEquals(listOf("owner", "parked-owner"), visible.map { it.todo.id })
    }

    @Test fun hotSwapAndCancelUseEffectiveStateAndExcludeTaskWaitingAndClosed() {
        val running = summary(RolePipelineState.Running, effectiveState = RolePipelineEffectiveState.Running)
        val waiting = summary(RolePipelineState.Running, effectiveState = RolePipelineEffectiveState.TaskWaiting)
        val closed = summary(RolePipelineState.Running, effectiveState = RolePipelineEffectiveState.Closed)
        val review = summary(RolePipelineState.PendingReview, effectiveState = RolePipelineEffectiveState.PendingReview)
        val completed = summary(RolePipelineState.Completed, effectiveState = RolePipelineEffectiveState.Completed)
        val blocked = summary(RolePipelineState.NeedsUser, effectiveState = RolePipelineEffectiveState.Blocked)
        val failed = summary(RolePipelineState.Running, effectiveState = RolePipelineEffectiveState.Failed)
        assertTrue(MainPipelineDockLogic.canHotSwap(running))
        assertFalse(MainPipelineDockLogic.canHotSwap(waiting))
        assertFalse(MainPipelineDockLogic.canHotSwap(closed))
        assertFalse(MainPipelineDockLogic.canHotSwap(review))
        assertTrue(MainPipelineDockLogic.canHotSwap(failed, stopped = RolePipelineStop.Failed))
        assertTrue(MainPipelineDockLogic.canCancel(running))
        assertTrue(MainPipelineDockLogic.canCancel(blocked))
        assertFalse(MainPipelineDockLogic.canCancel(waiting))
        assertFalse(MainPipelineDockLogic.canCancel(closed))
        assertFalse(MainPipelineDockLogic.canCancel(review))
        assertFalse(MainPipelineDockLogic.canCancel(completed))
    }

    @Test fun recoveryCopyHumanReasonAndFoldedTechnicalDetails() {
        val summary = summary(
            state = RolePipelineState.NeedsUser,
            effectiveState = RolePipelineEffectiveState.Blocked,
            visibleInDock = true,
            attentionState = RolePipelineAttentionState.OwnerActionRequired,
            ownerActionRequired = true,
            handler = RolePipelineHandler(RolePipelineHandlerKind.StageAgent, CollaborationRoleSlug("@dev"), retryCount = 1, maxRetries = 2),
            humanReason = "Stage 2 (@dev) is blocked and needs your decision.",
            suggestedActions = listOf(
                RolePipelineRecoveryKind.RetryStage,
                RolePipelineRecoveryKind.Unblock,
                RolePipelineRecoveryKind.SkipReview,
                RolePipelineRecoveryKind.HandoffSupervisor,
                RolePipelineRecoveryKind.Archive,
                RolePipelineRecoveryKind.Unknown("future"),
            ),
            technicalDetail = "state=needs_user; task=/usr/local/bin/check",
            lastFinding = "raw finding /secret/path",
            lastHead = "abc1234567890",
            lastArtifact = "/tmp/artifact",
        )
        assertEquals(
            listOf("retry_stage", "unblock", "skip_review", "handoff_supervisor", "archive"),
            MainPipelineDockLogic.suggestedActions(summary).map { it.raw },
        )
        assertEquals(R.string.chat_pipeline_recovery_retry_stage, MainPipelineDockLogic.recoveryLabelRes(RolePipelineRecoveryKind.RetryStage))
        assertEquals(R.string.chat_pipeline_attention_needs_owner, MainPipelineDockLogic.attentionWordRes(summary))
        assertEquals(1 to 2, MainPipelineDockLogic.retryProgress(summary))
        val detail = MainPipelineDockLogic.technicalDetailText(summary)
        assertTrue(detail.contains("/usr/local/bin/check"))
        assertTrue(detail.contains("abc1234567890"))
        assertTrue(detail.contains("raw finding /secret/path"))
        assertTrue(detail.contains("/tmp/artifact"))
        assertEquals(R.string.chat_pipeline_recovery_err_refresh to true, MainPipelineDockLogic.recoveryFailure(409))
        assertEquals(R.string.chat_pipeline_recovery_err_not_allowed to true, MainPipelineDockLogic.recoveryFailure(400))
        assertEquals(R.string.chat_pipeline_recovery_err_not_allowed to true, MainPipelineDockLogic.recoveryFailure(405))
        assertEquals(R.string.chat_pipeline_recovery_err_failed to false, MainPipelineDockLogic.recoveryFailure(500))
        assertEquals(R.string.chat_pipeline_state_blocked, MainPipelineDockLogic.stateLabelRes(RolePipelineEffectiveState.Blocked))
        assertEquals(R.string.chat_pipeline_state_receipt_missing, MainPipelineDockLogic.stateLabelRes(RolePipelineEffectiveState.ReceiptMissing))
        assertEquals(R.string.chat_pipeline_state_task_waiting, MainPipelineDockLogic.stateLabelRes(RolePipelineEffectiveState.TaskWaiting))
        assertEquals(R.string.chat_pipeline_state_closed, MainPipelineDockLogic.stateLabelRes(RolePipelineEffectiveState.Closed))
    }

    @Test fun managerScopingIsolatesMultipleAssistants() {
        val m1Pipe = Todo(id = "m1-p", title = "Assistant A", origin = "main-a", manager = "mgr-a", rolePipeline = summary())
        val m2Pipe = Todo(id = "m2-p", title = "Assistant B", origin = "main-b", manager = "mgr-b", rolePipeline = summary())
        val list = listOf(m1Pipe, m2Pipe)
        assertEquals(listOf("m2-p"), MainPipelineDockLogic.visiblePipelines(list, "main-b", isMain = true, manager = "mgr-b").map { it.todo.id })
        assertEquals(listOf("m1-p"), MainPipelineDockLogic.visiblePipelines(list, "main-a", isMain = true, manager = "mgr-a").map { it.todo.id })
    }

    @Test fun handedOutKeepsCardsFeedAndPlansAndRespectsManager() {
        val cards = listOf(AssistantTaskCard(id = "card_1", todoId = "t_card", state = "running"))
        val feed = listOf(
            FeedItem(id = "f1", conversation = "conv-explore", kind = "task", ref = "t_feed"),
            FeedItem(id = "f2", conversation = "conv-explore", kind = "message", ref = "t_ignored"),
        )
        val plans = mapOf(
            "p1" to TaskPlan(
                id = "p1",
                conversation = "conv-explore",
                tasks = listOf(PlanTask(title = "P", prompt = "p", machine = "m", cwd = "/", todoId = "t_plan")),
                state = "open",
            )
        )
        val handedOut = MainPipelineDockLogic.conversationHandedOutIds("conv-explore", cards, feed, plans)
        assertEquals(setOf("t_card", "t_feed", "t_plan"), handedOut)

        val pipe = summary()
        val handedSupervision = Supervision(supervisor = "dir_other", state = "working")
        val dropped = Todo(id = "t_dropped", title = "Dropped", origin = "conv-other", manager = "assistant",
            supervision = handedSupervision, rolePipeline = pipe)
        val cardTodo = Todo(id = "t_card", title = "Card", origin = "conv-other", manager = "assistant",
            supervision = handedSupervision, rolePipeline = pipe)
        val feedTodo = Todo(id = "t_feed", title = "Feed", origin = "conv-other", manager = "assistant",
            supervision = handedSupervision, rolePipeline = pipe)
        val planTodo = Todo(id = "t_plan", title = "Plan", origin = "conv-other", manager = "assistant",
            supervision = handedSupervision, rolePipeline = pipe)
        val originOnly = Todo(id = "t_origin", title = "Origin only", origin = "conv-other", manager = "assistant",
            rolePipeline = pipe)
        val otherManager = Todo(id = "t_card", title = "Other manager", origin = "conv-other", manager = "mgr-other",
            supervision = handedSupervision, rolePipeline = pipe)
        val all = listOf(dropped, cardTodo, feedTodo, planTodo, originOnly, otherManager)

        // (a) Another supervisor's task with no card, feed item or plan here stays out.
        assertFalse(MainPipelineDockLogic.belongsToConversation(dropped, "conv-explore", false, "assistant", handedOut))
        // (b) A card, feed item or plan naming the task keeps it in this conversation.
        assertTrue(MainPipelineDockLogic.belongsToConversation(cardTodo, "conv-explore", false, "assistant", handedOut))
        assertTrue(MainPipelineDockLogic.belongsToConversation(feedTodo, "conv-explore", false, "assistant", handedOut))
        assertTrue(MainPipelineDockLogic.belongsToConversation(planTodo, "conv-explore", false, "assistant", handedOut))
        // The no-supervisor branch respects handedOut too.
        assertTrue(MainPipelineDockLogic.belongsToConversation(originOnly, "conv-explore", false, "assistant", setOf("t_origin")))
        // (c) Cross-manager tasks never show even when handedOut names them.
        assertFalse(MainPipelineDockLogic.belongsToConversation(otherManager, "conv-explore", false, "assistant", handedOut))

        val visible = MainPipelineDockLogic.visiblePipelines(all, "conv-explore", isMain = false, manager = "assistant",
            handedOut = handedOut)
        assertEquals(setOf("t_card", "t_feed", "t_plan"), visible.map { it.todo.id }.toSet())
        assertEquals(3, MainPipelineDockLogic.activeCount(all, "conv-explore", isMain = false, manager = "assistant", handedOut = handedOut))
    }

    @Test fun serverDecisionLaterHidesLegacySupervisorRoundOnlyForItsRound() {
        val decoded = JsonCodec.decodeFromString(
            Todo.serializer(),
            """
            {
              "id": "t_later",
              "title": "Deferred round",
              "manager": "assistant",
              "ask": {"outcome": "decide", "asked_at": "2026-12-21T10:00:00Z", "verdict": "Choose"},
              "decision_later": {"round_at": "2026-12-21T10:00:00Z", "later_until": "2026-12-21T12:00:00Z", "receipt": "r1"}
            }
            """.trimIndent(),
        )
        assertEquals("2026-12-21T10:00:00Z", decoded.decisionLater?.roundAt)
        assertEquals("r1", decoded.activeDecisionLater()?.receipt)

        val legacy = summary(state = RolePipelineState.NeedsUser)
        val deferred = Todo(
            id = "t_later",
            title = "Deferred",
            ask = decoded.ask,
            supervision = Supervision(supervisor = "main", state = "needs_user"),
            manager = "assistant",
            decisionReview = decoded.decisionReview,
            decisionLater = decoded.decisionLater,
            rolePipeline = legacy,
        )
        assertEquals(setOf("t_later"), MainPipelineDockLogic.deferredDecisionIds(listOf(deferred, Todo(id = "t_plain", title = "Plain"))))
        assertFalse(MainPipelineDockLogic.needsOwner(deferred, stopped = null, deferredDecision = false))
        val stale = deferred.copy(
            decisionLater = TodoDecisionLater(
                roundAt = "2026-12-20T10:00:00Z",
                laterUntil = "2026-12-20T12:00:00Z",
                receipt = "old",
            )
        )
        assertTrue(MainPipelineDockLogic.needsOwner(stale, stopped = null, deferredDecision = false))
    }
}
