package persona.feature.chat

import androidx.annotation.StringRes
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.AssistantTaskCard
import persona.core.contracts.FeedItem
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.SUPERVISE_ROLE
import persona.core.contracts.generated.CoreTaskWorkingReason
import persona.core.contracts.generated.RolePipelineAttentionState
import persona.core.contracts.generated.RolePipelineEffectiveState
import persona.core.contracts.generated.RolePipelineHandlerKind
import persona.core.contracts.generated.RolePipelineRecoveryKind
import persona.core.contracts.generated.RolePipelineSeatState
import persona.core.contracts.generated.RolePipelineStageKind
import persona.core.contracts.generated.RolePipelineState
import persona.core.contracts.generated.RolePipelineSummary
import persona.core.contracts.generated.RolePipelineSummarySeat
import persona.core.contracts.generated.RolePipelineSummaryStage
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.designsystem.JAction
import persona.core.designsystem.JCard
import persona.core.designsystem.JChip
import persona.core.designsystem.JDialog
import persona.core.designsystem.JIcon
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JMenu
import persona.core.designsystem.JRow
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.tasks.TriageStatus
import persona.core.domain.tasks.activeDecisionLater

internal enum class RolePipelineStop {
    Interrupted, UsageLimit, Failed, ReceiptMissing;

    val isRed: Boolean get() = this == Interrupted || this == Failed
}

internal data class RolePipelineDockItem(
    val todo: Todo,
    val summary: RolePipelineSummary,
    val stopped: RolePipelineStop? = null,
    /** A legacy supervisor needs_user round put off or dismissed on this device; not the owner's action. */
    val deferredDecision: Boolean = false,
)

/** Pure scoping, urgency ordering, stopped detection, and label mapping for role-orchestration pipelines. */
internal object MainPipelineDockLogic {
    const val MAX_MICRO_SEGMENTS = 6

    val ACTIVE_EFFECTIVE_STATES: Set<RolePipelineEffectiveState> = setOf(
        RolePipelineEffectiveState.Ready,
        RolePipelineEffectiveState.Running,
        RolePipelineEffectiveState.Rework,
        RolePipelineEffectiveState.PendingReview,
        RolePipelineEffectiveState.NeedsUser,
        RolePipelineEffectiveState.Blocked,
        RolePipelineEffectiveState.ReceiptMissing,
        RolePipelineEffectiveState.Interrupted,
        RolePipelineEffectiveState.UsageLimit,
        RolePipelineEffectiveState.Failed,
    )

    fun effectiveState(summary: RolePipelineSummary): RolePipelineEffectiveState =
        summary.effectiveState ?: rawToEffective(summary.state)

    fun rawToEffective(state: RolePipelineState): RolePipelineEffectiveState = when (state) {
        RolePipelineState.Ready -> RolePipelineEffectiveState.Ready
        RolePipelineState.Running -> RolePipelineEffectiveState.Running
        RolePipelineState.Rework -> RolePipelineEffectiveState.Rework
        RolePipelineState.PendingReview -> RolePipelineEffectiveState.PendingReview
        RolePipelineState.Completed -> RolePipelineEffectiveState.Completed
        RolePipelineState.NeedsUser -> RolePipelineEffectiveState.NeedsUser
        RolePipelineState.Cancelled -> RolePipelineEffectiveState.Cancelled
        is RolePipelineState.Unknown -> RolePipelineEffectiveState.Unknown(state.raw)
    }

    fun isOpenEffectiveState(state: RolePipelineEffectiveState): Boolean =
        state != RolePipelineEffectiveState.Completed &&
            state != RolePipelineEffectiveState.Cancelled &&
            state != RolePipelineEffectiveState.TaskWaiting &&
            state != RolePipelineEffectiveState.Closed

    /**
     * The single authoritative attention category. Newer managers project attention_state and owner_action_required;
     * an older manager falls back to the same rules from effective_state and the stopped stage.
     */
    fun attention(summary: RolePipelineSummary?, stopped: RolePipelineStop? = null): RolePipelineAttentionState {
        if (summary == null) return RolePipelineAttentionState.Terminal
        summary.attentionState?.let { return it }
        val state = effectiveState(summary)
        if (state == RolePipelineEffectiveState.Completed ||
            state == RolePipelineEffectiveState.Cancelled ||
            state == RolePipelineEffectiveState.Closed ||
            state == RolePipelineEffectiveState.TaskWaiting
        ) {
            return RolePipelineAttentionState.Terminal
        }
        summary.ownerActionRequired?.let {
            return if (it) RolePipelineAttentionState.OwnerActionRequired else RolePipelineAttentionState.AutoProcessing
        }
        if (summary.effectiveState == null && stopped?.isRed == true) {
            return RolePipelineAttentionState.OwnerActionRequired
        }
        return when (state) {
            RolePipelineEffectiveState.NeedsUser,
            RolePipelineEffectiveState.Blocked,
            RolePipelineEffectiveState.Failed,
            RolePipelineEffectiveState.Interrupted -> RolePipelineAttentionState.OwnerActionRequired
            else -> RolePipelineAttentionState.AutoProcessing
        }
    }

    @StringRes
    fun attentionWordRes(summary: RolePipelineSummary, stopped: RolePipelineStop? = null): Int =
        when (attention(summary, stopped)) {
            RolePipelineAttentionState.OwnerActionRequired -> R.string.chat_pipeline_attention_needs_owner
            RolePipelineAttentionState.AutoProcessing -> R.string.chat_pipeline_attention_auto
            else -> 0
        }

    fun handlerKind(summary: RolePipelineSummary): RolePipelineHandlerKind? = summary.handler?.kind

    fun retryProgress(summary: RolePipelineSummary): Pair<Int, Int>? {
        val handler = summary.handler ?: return null
        val max = handler.maxRetries ?: return null
        if (max <= 0) return null
        return (handler.retryCount ?: 0) to max
    }

    fun parked(todo: Todo): Boolean {
        if (todo.supervision?.state == "parked") return true
        if (todo.view?.section == TodoListSection.CanWait) return true
        if (todo.ask?.forBriefing == true) return true
        return todo.wait != null && todo.supervision?.state != "needs_user"
    }

    /**
     * Whether the dock shows this pipeline. The server's visible_in_dock is authoritative; closed, cancelled,
     * superseded and completed tasks never show. An older manager falls back to its effective state and the task's
     * own closure clocks, keeping only a real failed start that closed on launch.
     */
    fun visibleInDock(todo: Todo): Boolean {
        val summary = todo.rolePipeline ?: return false
        if (todo.cancelledAt != null || todo.failedStartSuperseded == true) return false
        if (todo.view?.phase == TodoPhase.Done) return false
        val state = effectiveState(summary)
        if (todo.doneAt != null && state != RolePipelineEffectiveState.Failed) return false
        if (!isOpenEffectiveState(state)) return false
        summary.visibleInDock?.let { return it }
        return true
    }

    /** Whether this pipeline belongs in the owner's "needs you" count. */
    fun needsOwner(todo: Todo, stopped: RolePipelineStop? = null, deferredDecision: Boolean = false): Boolean {
        val summary = todo.rolePipeline ?: return false
        if (!visibleInDock(todo)) return false
        if (attention(summary, stopped) != RolePipelineAttentionState.OwnerActionRequired) return false
        if (parked(todo)) return false
        if (summary.attentionState == null && summary.ownerActionRequired == null &&
            effectiveState(summary) == RolePipelineEffectiveState.NeedsUser &&
            todo.supervision?.state == "needs_user"
        ) {
            val review = todo.decisionReview
            val dismissal = review?.dismissalId?.takeIf { it.isNotBlank() }
            if (dismissal != null) {
                val latest = todo.supervision?.reviews?.lastOrNull()?.at
                val round = latest?.takeIf { it.isNotBlank() } ?: review.reviewAt
                if (review.reviewAt == round) return false
            }
            if (deferredDecision || todo.activeDecisionLater() != null) return false
        }
        return true
    }

    fun needsOwner(item: RolePipelineDockItem): Boolean =
        needsOwner(item.todo, item.stopped, item.deferredDecision)

    /** Whether the pipeline is handled automatically (Persona, a stage Agent or the supervisor), not by the owner. */
    fun autoProcessing(todo: Todo, stopped: RolePipelineStop? = null): Boolean {
        todo.rolePipeline ?: return false
        return visibleInDock(todo) && attention(todo.rolePipeline, stopped) == RolePipelineAttentionState.AutoProcessing
    }

    fun autoProcessing(item: RolePipelineDockItem): Boolean =
        autoProcessing(item.todo, item.stopped)

    fun isActiveState(state: RolePipelineState): Boolean =
        state != RolePipelineState.Completed && state != RolePipelineState.Cancelled

    /**
     * Hot swap is offered only while the server's effective state accepts it: a stored running document can still be
     * externally waiting or closed, which the hot-swap route refuses. Parallel seats also refuse it.
     */
    fun canHotSwap(summary: RolePipelineSummary, stopped: RolePipelineStop? = null): Boolean {
        val state = effectiveState(summary)
        if (state == RolePipelineEffectiveState.TaskWaiting || state == RolePipelineEffectiveState.Closed) return false
        val storedActive = summary.state == RolePipelineState.Ready ||
            summary.state == RolePipelineState.Running ||
            summary.state == RolePipelineState.Rework
        val eligible = state == RolePipelineEffectiveState.Ready ||
            state == RolePipelineEffectiveState.Running ||
            state == RolePipelineEffectiveState.Rework ||
            (stopped != null && storedActive)
        if (!eligible) return false
        return currentStage(summary)?.verifySeats.orEmpty().isEmpty()
    }

    /** Cancel is refused for a pipeline that already settled or waits outside the owner's control. */
    fun canCancel(summary: RolePipelineSummary): Boolean {
        val state = effectiveState(summary)
        return state != RolePipelineEffectiveState.PendingReview &&
            state != RolePipelineEffectiveState.Completed &&
            state != RolePipelineEffectiveState.Cancelled &&
            state != RolePipelineEffectiveState.TaskWaiting &&
            state != RolePipelineEffectiveState.Closed
    }

    fun stoppedState(state: RolePipelineState, taskStatus: TriageStatus?): RolePipelineStop? {
        if (state != RolePipelineState.Ready && state != RolePipelineState.Running && state != RolePipelineState.Rework) {
            return null
        }
        return when (taskStatus) {
            TriageStatus.Interrupted -> RolePipelineStop.Interrupted
            TriageStatus.UsageLimit -> RolePipelineStop.UsageLimit
            TriageStatus.Failed -> RolePipelineStop.Failed
            else -> null
        }
    }

    /** With a server effective_state it is authoritative; only an older summary without it falls back to task status. */
    fun stoppedState(summary: RolePipelineSummary, taskStatus: TriageStatus?): RolePipelineStop? {
        summary.effectiveState?.let { return stoppedState(it) }
        return stoppedState(summary.state, taskStatus)
    }

    fun stoppedState(effective: RolePipelineEffectiveState): RolePipelineStop? = when (effective) {
        RolePipelineEffectiveState.ReceiptMissing -> RolePipelineStop.ReceiptMissing
        RolePipelineEffectiveState.Interrupted -> RolePipelineStop.Interrupted
        RolePipelineEffectiveState.UsageLimit -> RolePipelineStop.UsageLimit
        RolePipelineEffectiveState.Failed -> RolePipelineStop.Failed
        else -> null
    }

    /** The task ids a conversation's own records name: its task cards, its feed's task items and its plans' tasks.
     *  Mirrors Web `conversationHandedOutIds` so a task handed to another supervisor stays with the conversation that
     *  still shows its card, receipt, review, report or plan step. */
    fun conversationHandedOutIds(
        conversation: String,
        cards: List<AssistantTaskCard>,
        feed: List<FeedItem>,
        plans: Map<String, TaskPlan>,
    ): Set<String> = buildSet {
        cards.forEach { card -> card.todoId?.trim()?.takeIf(String::isNotEmpty)?.let(::add) }
        feed.forEach { item ->
            if (item.kind in setOf("task", "receipt", "review", "report")) {
                item.ref?.trim()?.takeIf(String::isNotEmpty)?.let(::add)
            }
        }
        plans.values.forEach { plan ->
            if (plan.conversation == conversation) {
                plan.tasks.forEach { task -> task.todoId?.trim()?.takeIf(String::isNotEmpty)?.let(::add) }
            }
        }
    }

    /** Task ids whose current decision round the hub has deferred (`decision_later`, Web `activeDecisionLater`). */
    fun deferredDecisionIds(todos: List<Todo>): Set<String> =
        todos.filter { it.activeDecisionLater() != null }.mapTo(HashSet()) { it.id }

    /** Unified conversation scoping shared by the Dock Live Capsule and the In Progress tray header pulse. */
    fun belongsToConversation(
        todo: Todo,
        conversation: String,
        isMain: Boolean,
        manager: String?,
        handedOut: Set<String> = emptySet(),
    ): Boolean {
        if (todo.rolePipeline == null) return false
        if (!manager.isNullOrBlank() && !todo.manager.isNullOrBlank() && todo.manager != manager) return false
        if (isMain) return true
        if (conversation.isBlank()) return false
        val named = todo.id in handedOut
        // A task handed to another supervisor belongs to that supervisor, not to its origin or direction (#34324);
        // a card, feed item or plan in this conversation keeps it here too (Web `rolePipelineInConversation`).
        val supervisor = todo.supervision?.supervisor?.trim()
        if (!supervisor.isNullOrBlank()) return supervisor == conversation || named
        return todo.origin == conversation ||
            todo.effectiveDirectionId == conversation ||
            todo.directionId == conversation ||
            named
    }

    /** Urgency order: stopped/needs-owner > rework > running > pending_review > other active > parked > terminal. */
    fun urgencyRank(todo: Todo, stopped: RolePipelineStop?): Int {
        val summary = todo.rolePipeline
        val attention = attention(summary, stopped)
        if (attention == RolePipelineAttentionState.Terminal) return 7
        val state = summary?.let { effectiveState(it) }
        if (state == RolePipelineEffectiveState.TaskWaiting || state == RolePipelineEffectiveState.Closed) return 7
        if (parked(todo)) return 6
        if (attention == RolePipelineAttentionState.OwnerActionRequired) return if (stopped?.isRed == true) 0 else 1
        return when (state) {
            RolePipelineEffectiveState.Rework -> 2
            RolePipelineEffectiveState.Running -> 3
            RolePipelineEffectiveState.PendingReview -> 4
            else -> 5
        }
    }

    fun visiblePipelines(
        todos: List<Todo>,
        conversation: String,
        isMain: Boolean,
        manager: String?,
        lingerIds: Set<String> = emptySet(),
        deferredDecisions: Set<String> = emptySet(),
        handedOut: Set<String> = emptySet(),
        statusOf: (Todo) -> TriageStatus? = { null },
    ): List<RolePipelineDockItem> = todos.mapNotNull { todo ->
        val summary = todo.rolePipeline ?: return@mapNotNull null
        if (!belongsToConversation(todo, conversation, isMain, manager, handedOut)) return@mapNotNull null
        val state = effectiveState(summary)
        val lingering = state == RolePipelineEffectiveState.Completed && todo.id in lingerIds
        if (lingering) {
            if (todo.cancelledAt != null || todo.failedStartSuperseded == true) return@mapNotNull null
        } else {
            if (!visibleInDock(todo)) return@mapNotNull null
            if (state !in ACTIVE_EFFECTIVE_STATES) return@mapNotNull null
        }
        RolePipelineDockItem(
            todo = todo,
            summary = summary,
            stopped = stoppedState(summary, statusOf(todo)),
            deferredDecision = todo.id in deferredDecisions,
        )
    }.sortedWith(
        compareBy<RolePipelineDockItem> { urgencyRank(it.todo, it.stopped) }
            .thenByDescending { it.summary.updatedAt }
            .thenBy { it.todo.id },
    )

    fun activeCount(
        todos: List<Todo>,
        conversation: String,
        isMain: Boolean,
        manager: String?,
        handedOut: Set<String> = emptySet(),
    ): Int = todos.count { todo ->
        todo.rolePipeline != null && visibleInDock(todo) &&
            belongsToConversation(todo, conversation, isMain, manager, handedOut)
    }

    /** How many visible pipelines in this conversation need the owner's action, from the dock row predicate. */
    fun needsOwnerCount(
        todos: List<Todo>,
        conversation: String,
        isMain: Boolean,
        manager: String?,
        deferredDecisions: Set<String> = emptySet(),
        handedOut: Set<String> = emptySet(),
        statusOf: (Todo) -> TriageStatus? = { null },
    ): Int = visiblePipelines(
        todos = todos,
        conversation = conversation,
        isMain = isMain,
        manager = manager,
        deferredDecisions = deferredDecisions,
        handedOut = handedOut,
        statusOf = statusOf,
    ).count { needsOwner(it) }

    fun currentStage(summary: RolePipelineSummary): RolePipelineSummaryStage? =
        summary.stages.firstOrNull { it.current == true }
            ?: summary.stages.getOrNull(summary.current.coerceIn(0, (summary.stages.size - 1).coerceAtLeast(0)))

    fun stepDisplay(summary: RolePipelineSummary): Pair<Int, Int> {
        val total = maxOf(summary.total, summary.stages.size, 1)
        val step = (summary.current + 1).coerceIn(1, total)
        return step to total
    }

    @StringRes
    fun stageKindRes(kind: RolePipelineStageKind?): Int = when (kind) {
        RolePipelineStageKind.Investigate -> R.string.chat_plan_pipeline_kind_investigate
        RolePipelineStageKind.Design -> R.string.chat_plan_pipeline_kind_design
        RolePipelineStageKind.Implement -> R.string.chat_plan_pipeline_kind_implement
        RolePipelineStageKind.Verify -> R.string.chat_plan_pipeline_kind_verify
        RolePipelineStageKind.Review -> R.string.chat_plan_pipeline_kind_review
        RolePipelineStageKind.Custom -> R.string.chat_plan_pipeline_kind_custom
        is RolePipelineStageKind.Unknown, null -> R.string.chat_pipeline_stage
    }

    @StringRes
    fun stoppedLabelRes(stopped: RolePipelineStop): Int = when (stopped) {
        RolePipelineStop.Interrupted -> R.string.chat_pipeline_state_interrupted
        RolePipelineStop.UsageLimit -> R.string.chat_pipeline_state_usage_limit
        RolePipelineStop.Failed -> R.string.chat_pipeline_state_failed
        RolePipelineStop.ReceiptMissing -> R.string.chat_pipeline_state_receipt_missing
    }

    @StringRes
    fun stateLabelRes(state: RolePipelineState, stopped: RolePipelineStop? = null): Int =
        stopped?.let { stoppedLabelRes(it) } ?: when (state) {
            RolePipelineState.Ready -> R.string.chat_pipeline_state_queued
            RolePipelineState.Running -> R.string.chat_pipeline_state_running
            RolePipelineState.Rework -> R.string.chat_pipeline_state_rework
            RolePipelineState.PendingReview -> R.string.chat_pipeline_state_pending_review
            RolePipelineState.NeedsUser -> R.string.chat_pipeline_state_needs_user
            RolePipelineState.Completed -> R.string.chat_pipeline_state_completed
            RolePipelineState.Cancelled -> R.string.chat_pipeline_state_cancelled
            is RolePipelineState.Unknown -> R.string.chat_pipeline_stage
        }

    @StringRes
    fun stateLabelRes(state: RolePipelineEffectiveState, stopped: RolePipelineStop? = null): Int =
        stopped?.let { stoppedLabelRes(it) } ?: when (state) {
            RolePipelineEffectiveState.Ready -> R.string.chat_pipeline_state_queued
            RolePipelineEffectiveState.Running -> R.string.chat_pipeline_state_running
            RolePipelineEffectiveState.Rework -> R.string.chat_pipeline_state_rework
            RolePipelineEffectiveState.PendingReview -> R.string.chat_pipeline_state_pending_review
            RolePipelineEffectiveState.NeedsUser -> R.string.chat_pipeline_state_needs_user
            RolePipelineEffectiveState.Blocked -> R.string.chat_pipeline_state_blocked
            RolePipelineEffectiveState.Completed -> R.string.chat_pipeline_state_completed
            RolePipelineEffectiveState.Cancelled -> R.string.chat_pipeline_state_cancelled
            RolePipelineEffectiveState.ReceiptMissing -> R.string.chat_pipeline_state_receipt_missing
            RolePipelineEffectiveState.Interrupted -> R.string.chat_pipeline_state_interrupted
            RolePipelineEffectiveState.UsageLimit -> R.string.chat_pipeline_state_usage_limit
            RolePipelineEffectiveState.Failed -> R.string.chat_pipeline_state_failed
            RolePipelineEffectiveState.TaskWaiting -> R.string.chat_pipeline_state_task_waiting
            RolePipelineEffectiveState.Closed -> R.string.chat_pipeline_state_closed
            is RolePipelineEffectiveState.Unknown -> R.string.chat_pipeline_stage
        }

    @StringRes
    fun stateLabelRes(summary: RolePipelineSummary, stopped: RolePipelineStop? = null): Int =
        stateLabelRes(effectiveState(summary), stopped)

    @StringRes
    fun seatStateRes(state: RolePipelineSeatState): Int = when (state) {
        RolePipelineSeatState.Pending -> R.string.chat_pipeline_seat_pending
        RolePipelineSeatState.Running -> R.string.chat_pipeline_seat_running
        RolePipelineSeatState.Passed -> R.string.chat_pipeline_seat_passed
        RolePipelineSeatState.Changes -> R.string.chat_pipeline_seat_changes
        RolePipelineSeatState.Failed -> R.string.chat_pipeline_seat_failed
        is RolePipelineSeatState.Unknown -> R.string.chat_pipeline_seat_pending
    }

    fun roleTag(raw: String): String {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return ""
        return if (trimmed.startsWith("@")) trimmed else "@$trimmed"
    }

    /** Raw diagnostics for the folded technical-details view: server technical_detail plus legacy evidence fields. */
    fun technicalDetailText(summary: RolePipelineSummary): String {
        val parts = ArrayList<String>()
        summary.technicalDetail?.trim()?.takeIf { it.isNotEmpty() }?.let { parts += it }
        summary.lastHead?.trim()?.takeIf { it.isNotEmpty() }?.let { parts += "last_head=$it" }
        summary.lastArtifact?.trim()?.takeIf { it.isNotEmpty() }?.let { parts += "last_artifact=$it" }
        summary.lastFinding?.trim()?.takeIf { it.isNotEmpty() }?.let { parts += "last_finding=$it" }
        return parts.joinToString("\n")
    }

    fun suggestedActions(summary: RolePipelineSummary): List<RolePipelineRecoveryKind> =
        summary.suggestedActions.orEmpty().filter { it !is RolePipelineRecoveryKind.Unknown }

    @StringRes
    fun recoveryLabelRes(action: RolePipelineRecoveryKind): Int = when (action) {
        RolePipelineRecoveryKind.RetryStage -> R.string.chat_pipeline_recovery_retry_stage
        RolePipelineRecoveryKind.RetryStart -> R.string.chat_pipeline_recovery_retry_start
        RolePipelineRecoveryKind.NudgeReceipt -> R.string.chat_pipeline_recovery_nudge_receipt
        RolePipelineRecoveryKind.Unblock -> R.string.chat_pipeline_recovery_unblock
        RolePipelineRecoveryKind.SkipReview -> R.string.chat_pipeline_recovery_skip_review
        RolePipelineRecoveryKind.HandoffSupervisor -> R.string.chat_pipeline_recovery_handoff_supervisor
        RolePipelineRecoveryKind.Archive -> R.string.chat_pipeline_recovery_archive
        is RolePipelineRecoveryKind.Unknown -> 0
    }

    /** Friendly recovery refusal copy: never the raw internal error. A conflict or stale revision also refreshes. */
    fun recoveryFailure(status: Int?): Pair<Int, Boolean> = when (status) {
        409 -> R.string.chat_pipeline_recovery_err_refresh to true
        400, 403, 404, 405 -> R.string.chat_pipeline_recovery_err_not_allowed to true
        else -> R.string.chat_pipeline_recovery_err_failed to false
    }

    @StringRes
    fun resumeLabelRes(summary: RolePipelineSummary): Int {
        val stage = summary.stages.getOrNull(summary.current)
        val verdict = stage?.kind == RolePipelineStageKind.Review || stage?.kind == RolePipelineStageKind.Verify
        return if (verdict && summary.reworkRounds >= summary.maxReworkRounds) {
            R.string.chat_pipeline_resume_rework
        } else {
            R.string.chat_pipeline_resume_stage
        }
    }

}

@Composable
internal fun MicroStageBar(
    summary: RolePipelineSummary,
    stopped: RolePipelineStop? = null,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val state = MainPipelineDockLogic.effectiveState(summary)
    val count = maxOf(summary.stages.size, summary.total, 1).coerceAtMost(MainPipelineDockLogic.MAX_MICRO_SEGMENTS)
    Row(modifier, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs), verticalAlignment = Alignment.CenterVertically) {
        for (index in 0 until count) {
            val stage = summary.stages.getOrNull(index)
            val isDone = state == RolePipelineEffectiveState.Completed || stage?.done == true || index < summary.current
            val isCurrent = !isDone && (stage?.current == true || index == summary.current)
            val color = when {
                isDone -> palette.positive
                isCurrent && stopped != null -> if (stopped.isRed) palette.danger.dot else palette.caution
                isCurrent && state in setOf(
                    RolePipelineEffectiveState.NeedsUser,
                    RolePipelineEffectiveState.Blocked,
                    RolePipelineEffectiveState.Failed,
                    RolePipelineEffectiveState.Interrupted,
                ) -> palette.danger.dot
                isCurrent && (state == RolePipelineEffectiveState.Rework || stage?.sentBack == true ||
                    state == RolePipelineEffectiveState.UsageLimit || state == RolePipelineEffectiveState.ReceiptMissing) -> palette.caution
                isCurrent && state == RolePipelineEffectiveState.PendingReview -> palette.positive
                isCurrent && state == RolePipelineEffectiveState.Ready -> palette.line
                isCurrent -> palette.accent
                else -> palette.line
            }
            Box(
                Modifier
                    .width(Tokens.Size.dotL)
                    .height(Tokens.Size.bar)
                    .clip(CircleShape)
                    .background(color),
            )
        }
    }
}

@Composable
internal fun PipelineLaunchReceipt(
    summary: RolePipelineSummary,
    stopped: RolePipelineStop? = null,
    modifier: Modifier = Modifier,
) {
    val (step, total) = MainPipelineDockLogic.stepDisplay(summary)
    val state = MainPipelineDockLogic.effectiveState(summary)
    val currentLabel = stringResource(MainPipelineDockLogic.stageKindRes(MainPipelineDockLogic.currentStage(summary)?.kind))
    val stageLine = summary.stages.map { stringResource(MainPipelineDockLogic.stageKindRes(it.kind)) }.joinToString(" › ")
    val text = if (state == RolePipelineEffectiveState.Completed) {
        stringResource(R.string.chat_pipeline_state_completed)
    } else {
        stringResource(R.string.chat_pipeline_receipt, currentLabel, step, total, stageLine)
    }
    Row(
        modifier.testTag("handoff-pipeline-receipt").semantics(mergeDescendants = true) {},
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        MicroStageBar(summary, stopped)
        Text(
            text = text,
            style = PersonaTheme.type.caption,
            color = PersonaTheme.palette.ink2,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
internal fun RolePipelineMiniRail(
    summary: RolePipelineSummary,
    stopped: RolePipelineStop? = null,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val (step, total) = MainPipelineDockLogic.stepDisplay(summary)
    val state = MainPipelineDockLogic.effectiveState(summary)
    val currentLabel = stringResource(MainPipelineDockLogic.stageKindRes(MainPipelineDockLogic.currentStage(summary)?.kind))
    val statusText = stringResource(MainPipelineDockLogic.stateLabelRes(summary, stopped))
    val attention = MainPipelineDockLogic.attention(summary, stopped)
    val statusColor: Color = when {
        stopped != null -> if (stopped.isRed) palette.danger.text else palette.cautionText
        attention == RolePipelineAttentionState.OwnerActionRequired -> palette.cautionText
        state == RolePipelineEffectiveState.Completed || state == RolePipelineEffectiveState.PendingReview -> palette.positive
        state == RolePipelineEffectiveState.Ready || state == RolePipelineEffectiveState.Cancelled ||
            state == RolePipelineEffectiveState.Closed || state == RolePipelineEffectiveState.TaskWaiting -> palette.ink3
        else -> palette.accent
    }
    Row(
        modifier.testTag("pipeline-mini-rail").semantics(mergeDescendants = true) {},
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        MicroStageBar(summary, stopped)
        Text(
            text = stringResource(R.string.chat_pipeline_dock_single_stage, currentLabel, step, total),
            style = PersonaTheme.type.micro,
            color = palette.ink,
            maxLines = 1,
        )
        Text(text = "·", style = PersonaTheme.type.micro, color = palette.ink3, maxLines = 1)
        Text(
            text = statusText,
            style = PersonaTheme.type.micro,
            color = statusColor,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
internal fun RolePipelineAttentionLine(
    summary: RolePipelineSummary,
    stopped: RolePipelineStop? = null,
    showHandler: Boolean = true,
    showProgress: Boolean = true,
    modifier: Modifier = Modifier,
) {
    val attention = MainPipelineDockLogic.attention(summary, stopped)
    if (attention == RolePipelineAttentionState.Terminal) return
    val palette = PersonaTheme.palette
    val wordRes = MainPipelineDockLogic.attentionWordRes(summary, stopped)
    val handler = if (showHandler) handlerText(summary) else ""
    val (step, total) = MainPipelineDockLogic.stepDisplay(summary)
    Row(
        modifier.testTag("pipeline-attention").semantics(mergeDescendants = true) {},
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        if (wordRes != 0) {
            Text(
                text = stringResource(wordRes),
                style = PersonaTheme.type.caption,
                color = if (attention == RolePipelineAttentionState.OwnerActionRequired) palette.cautionText else palette.accent,
                maxLines = 1,
            )
        }
        if (handler.isNotEmpty()) {
            Text(
                text = handler,
                style = PersonaTheme.type.micro,
                color = palette.ink2,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.testTag("pipeline-handler"),
            )
        }
        if (showProgress && total > 0) {
            Text(
                text = "$step/$total",
                style = PersonaTheme.type.micro,
                color = palette.ink3,
                maxLines = 1,
                modifier = Modifier.testTag("pipeline-progress"),
            )
        }
    }
}

@Composable
private fun handlerText(summary: RolePipelineSummary): String {
    val handler = summary.handler
    val attention = MainPipelineDockLogic.attention(summary)
    val base = when (handler?.kind) {
        RolePipelineHandlerKind.StageAgent -> {
            val role = handler.role?.raw?.trim().orEmpty()
            if (role.isNotEmpty()) {
                stringResource(R.string.chat_pipeline_handler_stage_agent, MainPipelineDockLogic.roleTag(role))
            } else {
                stringResource(R.string.chat_pipeline_handler_stage_agent_plain)
            }
        }
        RolePipelineHandlerKind.Supervisor -> stringResource(R.string.chat_pipeline_handler_supervisor)
        RolePipelineHandlerKind.ExternalWait -> stringResource(R.string.chat_pipeline_handler_external_wait)
        RolePipelineHandlerKind.Owner -> stringResource(R.string.chat_pipeline_handler_owner)
        else -> if (attention == RolePipelineAttentionState.OwnerActionRequired) {
            stringResource(R.string.chat_pipeline_handler_owner)
        } else {
            val role = MainPipelineDockLogic.currentStage(summary)?.role?.raw?.trim().orEmpty()
            if (role.isNotEmpty()) {
                stringResource(R.string.chat_pipeline_handler_stage_agent, MainPipelineDockLogic.roleTag(role))
            } else {
                stringResource(R.string.chat_pipeline_handler_stage_agent_plain)
            }
        }
    }
    val retry = MainPipelineDockLogic.retryProgress(summary)
    return if (retry != null) {
        base + " · " + stringResource(R.string.chat_pipeline_handler_retry, retry.first, retry.second)
    } else {
        base
    }
}

@Composable
internal fun RolePipelineTechnicalDetails(
    summary: RolePipelineSummary,
    modifier: Modifier = Modifier,
) {
    val detail = MainPipelineDockLogic.technicalDetailText(summary)
    if (detail.isEmpty()) return
    val palette = PersonaTheme.palette
    var expanded by remember(summary.updatedAt, detail) { mutableStateOf(false) }
    fun toggleExpanded() { expanded = !expanded }
    Column(modifier, verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        Row(
            Modifier
                .testTag("pipeline-technical-details")
                .clickable(role = Role.Button, onClick = { toggleExpanded() })
                .padding(vertical = Tokens.Space.xxs),
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                text = stringResource(R.string.chat_pipeline_technical_details),
                style = PersonaTheme.type.caption,
                color = palette.ink2,
                maxLines = 1,
            )
            JIcon(
                icon = if (expanded) PersonaIcons.collapse else PersonaIcons.expand,
                contentDescription = null,
                size = Tokens.Size.markXS,
                tint = palette.ink3,
                decorative = true,
            )
        }
        if (expanded) {
            Text(
                text = detail,
                style = PersonaTheme.type.micro,
                color = palette.ink2,
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(Tokens.Space.s))
                    .background(palette.sunken)
                    .padding(Tokens.Space.s)
                    .testTag("pipeline-technical-detail"),
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun RolePipelineRecoveryButtons(
    summary: RolePipelineSummary,
    busy: Boolean,
    compact: Boolean = false,
    onSelect: (RolePipelineRecoveryKind) -> Unit,
    modifier: Modifier = Modifier,
) {
    val actions = MainPipelineDockLogic.suggestedActions(summary)
    if (actions.isEmpty()) return
    FlowRow(
        modifier = modifier.fillMaxWidth().testTag("pipeline-recovery"),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        if (!compact) {
            Text(
                text = stringResource(R.string.chat_pipeline_recovery_title),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2,
                maxLines = 1,
                modifier = Modifier.align(Alignment.CenterVertically),
            )
        }
        actions.forEach { action ->
            JChip(
                text = stringResource(MainPipelineDockLogic.recoveryLabelRes(action)),
                onClick = if (busy) null else ({ onSelect(action) }),
                muted = busy,
                modifier = Modifier.testTag("pipeline-recover-${action.raw}"),
            )
        }
    }
}

@Composable
internal fun MainPipelineDockCapsule(
    items: List<RolePipelineDockItem>,
    expanded: Boolean,
    handoffFlash: String? = null,
    onToggle: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val needsCount = items.count { MainPipelineDockLogic.needsOwner(it) }
    val reworkCount = items.count {
        MainPipelineDockLogic.autoProcessing(it) && MainPipelineDockLogic.effectiveState(it.summary) == RolePipelineEffectiveState.Rework
    }
    val autoCount = items.count { MainPipelineDockLogic.autoProcessing(it) }
    val hasFatal = items.any { it.stopped?.isRed == true }
    val isAlert = needsCount > 0 || reworkCount > 0
    val allGreen = items.isNotEmpty() && items.all {
        val state = MainPipelineDockLogic.effectiveState(it.summary)
        state == RolePipelineEffectiveState.Completed || state == RolePipelineEffectiveState.PendingReview
    }
    val labelText = handoffFlash ?: if (items.size == 1) {
        val single = items.first()
        val rp = single.summary
        val state = MainPipelineDockLogic.effectiveState(rp)
        val attention = MainPipelineDockLogic.attention(rp, single.stopped)
        val (step, total) = MainPipelineDockLogic.stepDisplay(rp)
        val kindWord = stringResource(MainPipelineDockLogic.stageKindRes(MainPipelineDockLogic.currentStage(rp)?.kind))
        val prefix = if (attention == RolePipelineAttentionState.Terminal) {
            ""
        } else {
            val wordRes = MainPipelineDockLogic.attentionWordRes(rp, single.stopped)
            val word = if (wordRes != 0) stringResource(wordRes) else ""
            val handler = if (attention == RolePipelineAttentionState.AutoProcessing) handlerTextPlain(rp) else ""
            listOf(word, handler).filter { it.isNotEmpty() }.joinToString(" · ") + " · "
        }
        val core = when {
            single.stopped != null -> stringResource(
                R.string.chat_pipeline_dock_single_alert,
                stringResource(MainPipelineDockLogic.stoppedLabelRes(single.stopped)),
                kindWord,
                step,
                total,
            )
            state == RolePipelineEffectiveState.Completed -> stringResource(
                R.string.chat_pipeline_dock_single_state,
                stringResource(R.string.chat_pipeline_state_completed),
                total,
                total,
            )
            state == RolePipelineEffectiveState.PendingReview -> stringResource(
                R.string.chat_pipeline_dock_single_state,
                stringResource(R.string.chat_pipeline_state_pending_review),
                total,
                total,
            )
            state == RolePipelineEffectiveState.NeedsUser -> stringResource(
                R.string.chat_pipeline_dock_single_alert,
                if (MainPipelineDockLogic.parked(single.todo)) stringResource(R.string.chat_pipeline_state_parked)
                else stringResource(R.string.chat_pipeline_state_needs_user),
                kindWord,
                step,
                total,
            )
            state == RolePipelineEffectiveState.Blocked -> stringResource(
                R.string.chat_pipeline_dock_single_alert,
                stringResource(R.string.chat_pipeline_state_blocked),
                kindWord,
                step,
                total,
            )
            state == RolePipelineEffectiveState.Rework -> stringResource(
                R.string.chat_pipeline_dock_single_alert,
                stringResource(R.string.chat_pipeline_state_rework),
                kindWord,
                step,
                total,
            )
            state == RolePipelineEffectiveState.Ready -> stringResource(
                R.string.chat_pipeline_dock_single_state,
                stringResource(R.string.chat_pipeline_state_queued),
                step,
                total,
            )
            state != RolePipelineEffectiveState.Running -> stringResource(MainPipelineDockLogic.stateLabelRes(state))
            else -> stringResource(R.string.chat_pipeline_dock_single_stage, kindWord, step, total)
        }
        prefix + core
    } else {
        val pulse = androidx.compose.ui.res.pluralStringResource(R.plurals.chat_pipeline_pulse, items.size, items.size)
        when {
            needsCount > 0 -> pulse + stringResource(R.string.chat_pipeline_dock_multi_needs_suffix, needsCount)
            reworkCount > 0 -> pulse + stringResource(R.string.chat_pipeline_dock_multi_rework_suffix, reworkCount)
            autoCount > 0 -> pulse + stringResource(R.string.chat_pipeline_dock_multi_auto_suffix, autoCount)
            else -> pulse
        }
    }
    val expandDesc = stringResource(if (expanded) R.string.chat_pipeline_dock_collapse else R.string.chat_pipeline_dock_expand)
    val bg = if (expanded) palette.sunken else palette.surfaceOpaque
    val dotColor = when {
        hasFatal -> palette.danger.dot
        isAlert -> palette.caution
        allGreen -> palette.positive
        else -> palette.accent
    }
    Row(
        modifier = modifier
            .testTag("pipeline-dock-capsule")
            .heightIn(min = Tokens.Size.wellXS)
            .clip(CircleShape)
            .background(bg)
            .clickable(role = Role.Button, onClick = onToggle)
            .semantics {
                contentDescription = labelText
                stateDescription = expandDesc
            }
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        if (items.size == 1) {
            MicroStageBar(items.first().summary, items.first().stopped)
        } else {
            Box(Modifier.size(Tokens.Size.dotS).clip(CircleShape).background(dotColor))
        }
        Text(
            text = labelText,
            style = PersonaTheme.type.caption,
            color = palette.ink,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        JIcon(
            icon = if (expanded) PersonaIcons.expand else PersonaIcons.collapse,
            contentDescription = null,
            size = Tokens.Size.markXS,
            tint = palette.ink3,
            decorative = true,
        )
    }
}

@Composable
private fun handlerTextPlain(summary: RolePipelineSummary): String {
    val handler = summary.handler
    return when (handler?.kind) {
        RolePipelineHandlerKind.StageAgent -> stringResource(R.string.chat_pipeline_handler_stage_agent_plain)
        RolePipelineHandlerKind.Supervisor -> stringResource(R.string.chat_pipeline_handler_supervisor)
        RolePipelineHandlerKind.ExternalWait -> stringResource(R.string.chat_pipeline_handler_external_wait)
        RolePipelineHandlerKind.Owner -> stringResource(R.string.chat_pipeline_handler_owner)
        else -> stringResource(R.string.chat_pipeline_handler_stage_agent_plain)
    }
}

@Composable
internal fun MainPipelineDockCard(
    items: List<RolePipelineDockItem>,
    selectedId: String?,
    onSelect: (String?) -> Unit,
    onOpenTask: (Todo) -> Unit,
    onSwapRole: (Todo, String) -> Unit,
    onCollapse: () -> Unit,
    modifier: Modifier = Modifier,
    onRecover: (Todo, RolePipelineRecoveryKind) -> Unit = { _, _ -> },
    onCancel: (Todo) -> Unit = {},
    onResume: (Todo) -> Unit = {},
) {
    val palette = PersonaTheme.palette
    val single = if (items.size == 1) items.first() else items.firstOrNull { it.todo.id == selectedId }
    var pendingSkipReview by remember { mutableStateOf<Todo?>(null) }
    pendingSkipReview?.let { todo ->
        JDialog(
            onDismiss = { pendingSkipReview = null },
            title = stringResource(R.string.chat_pipeline_recovery_skip_title),
            text = stringResource(R.string.chat_pipeline_recovery_skip_message),
            confirm = stringResource(R.string.chat_pipeline_recovery_skip_confirm) to {
                pendingSkipReview = null
                onRecover(todo, RolePipelineRecoveryKind.SkipReview)
            },
            destructive = true,
        )
    }
    JCard(
        modifier = modifier.fillMaxWidth().testTag("pipeline-dock-card"),
        padding = Tokens.Space.m,
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            Row(
                Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                if (single != null && items.size > 1) {
                    JIconButton(
                        icon = PersonaIcons.back,
                        contentDescription = stringResource(R.string.chat_pipeline_dock_all),
                        onClick = { onSelect(null) },
                        modifier = Modifier.testTag("pipeline-dock-back"),
                        raised = false,
                        tint = palette.ink2,
                    )
                }
                Text(
                    text = single?.todo?.title ?: stringResource(R.string.chat_pipeline_dock_title_multi, items.size),
                    style = PersonaTheme.type.bodyStrong,
                    color = PersonaTheme.palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                JIconButton(
                    icon = PersonaIcons.expand,
                    contentDescription = stringResource(R.string.chat_pipeline_dock_collapse),
                    onClick = onCollapse,
                    modifier = Modifier.testTag("pipeline-dock-collapse"),
                    raised = false,
                    tint = PersonaTheme.palette.ink3,
                )
            }
            if (single != null) {
                SinglePipelineBody(
                    item = single,
                    onOpenTask = onOpenTask,
                    onSwapRole = onSwapRole,
                    onRecover = { todo, action ->
                        if (action == RolePipelineRecoveryKind.SkipReview) pendingSkipReview = todo
                        else onRecover(todo, action)
                    },
                    onCancel = onCancel,
                    onResume = onResume,
                )
            } else {
                Column(
                    Modifier.heightIn(max = Tokens.Size.box280).verticalScroll(rememberScrollState()),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                ) {
                    items.forEach { item ->
                        MultiPipelineRow(
                            item = item,
                            onSelect = { onSelect(item.todo.id) },
                            onRecover = { todo, action ->
                                if (action == RolePipelineRecoveryKind.SkipReview) pendingSkipReview = todo
                                else onRecover(todo, action)
                            },
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun MultiPipelineRow(
    item: RolePipelineDockItem,
    onSelect: () -> Unit,
    onRecover: (Todo, RolePipelineRecoveryKind) -> Unit,
) {
    val palette = PersonaTheme.palette
    val state = MainPipelineDockLogic.effectiveState(item.summary)
    val reason = reasonText(item)
    Column(
        Modifier.fillMaxWidth().testTag("pipeline-dock-item-${item.todo.id}"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        JRow(
            modifier = Modifier.testTag("pipeline-dock-row-${item.todo.id}"),
            onClick = onSelect,
            chevron = true,
        ) {
            Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                Text(
                    text = item.todo.title,
                    style = PersonaTheme.type.bodyStrong,
                    color = palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                RolePipelineMiniRail(item.summary, item.stopped)
            }
        }
        RolePipelineAttentionLine(item.summary, item.stopped)
        if (reason.isNotEmpty()) {
            Text(
                text = reason,
                style = PersonaTheme.type.caption,
                color = palette.ink2,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.testTag("pipeline-dock-reason-${item.todo.id}"),
            )
        }
        RolePipelineRecoveryButtons(
            summary = item.summary,
            busy = false,
            compact = true,
            onSelect = { action -> onRecover(item.todo, action) },
        )
    }
}

@Composable
private fun reasonText(item: RolePipelineDockItem): String {
    if (item.stopped != null) return stringResource(MainPipelineDockLogic.stoppedLabelRes(item.stopped))
    item.summary.humanReason?.trim()?.takeIf { it.isNotEmpty() }?.let { return it }
    val attention = MainPipelineDockLogic.attention(item.summary, item.stopped)
    if (attention == RolePipelineAttentionState.OwnerActionRequired) {
        return stringResource(MainPipelineDockLogic.stateLabelRes(item.summary))
    }
    item.summary.lastSwap?.let { swap ->
        return stringResource(R.string.chat_pipeline_dock_role_switched, swap.fromRole.raw, swap.toRole.raw)
    }
    return when (MainPipelineDockLogic.effectiveState(item.summary)) {
        RolePipelineEffectiveState.Ready -> stringResource(R.string.chat_pipeline_dock_pulse_queued)
        RolePipelineEffectiveState.PendingReview -> stringResource(R.string.chat_pipeline_dock_pulse_review)
        RolePipelineEffectiveState.Completed -> stringResource(R.string.chat_pipeline_dock_pulse_completed)
        RolePipelineEffectiveState.TaskWaiting,
        RolePipelineEffectiveState.Closed,
        RolePipelineEffectiveState.Cancelled -> stringResource(MainPipelineDockLogic.stateLabelRes(item.summary))
        else -> stringResource(R.string.chat_pipeline_dock_pulse_waiting)
    }
}

@Composable
private fun SinglePipelineBody(
    item: RolePipelineDockItem,
    onOpenTask: (Todo) -> Unit,
    onSwapRole: (Todo, String) -> Unit,
    onRecover: (Todo, RolePipelineRecoveryKind) -> Unit,
    onCancel: (Todo) -> Unit,
    onResume: (Todo) -> Unit,
) {
    val palette = PersonaTheme.palette
    val summary = item.summary
    val state = MainPipelineDockLogic.effectiveState(summary)
    val attention = MainPipelineDockLogic.attention(summary, item.stopped)
    val currentStage = MainPipelineDockLogic.currentStage(summary)
    val roleTag = currentStage?.role?.raw?.let(MainPipelineDockLogic::roleTag).orEmpty()
    val catalog = LocalCollaborationRoles.current?.catalog.orEmpty()
    var swapMenuOpen by remember { mutableStateOf(false) }
    val (step, total) = MainPipelineDockLogic.stepDisplay(summary)
    val canResume = state == RolePipelineEffectiveState.Blocked && item.stopped == null &&
        MainPipelineDockLogic.suggestedActions(summary).isEmpty()
    val canSwap = MainPipelineDockLogic.canHotSwap(summary, item.stopped)
    val canCancel = MainPipelineDockLogic.canCancel(summary)
    val reason = reasonText(item)

    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        Row(
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            RolePipelineMiniRail(summary, item.stopped)
            if (summary.reworkRounds > 0) {
                Text(
                    text = stringResource(
                        R.string.chat_pipeline_dock_round,
                        summary.reworkRounds,
                        maxOf(summary.maxReworkRounds, summary.reworkRounds),
                    ),
                    style = PersonaTheme.type.micro,
                    color = palette.cautionText,
                    maxLines = 1,
                )
            }
        }
        Row(
            Modifier.horizontalScroll(rememberScrollState()),
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            summary.stages.forEachIndexed { index, stage ->
                PipelineStagePill(stage, index, summary, item.stopped)
            }
        }
        val seats = currentStage?.verifySeats.orEmpty()
        if (seats.isNotEmpty()) {
            Row(
                Modifier.horizontalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                seats.forEach { seat -> VerifySeatPill(seat) }
            }
        }
        RolePipelineAttentionLine(summary, item.stopped)
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
            Row(
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    text = stringResource(R.string.chat_pipeline_dock_stage_of, step, total),
                    style = PersonaTheme.type.micro,
                    color = palette.ink3,
                    maxLines = 1,
                )
                if (roleTag.isNotEmpty()) {
                    Text(
                        text = stringResource(R.string.chat_pipeline_dock_active_role, roleTag),
                        style = PersonaTheme.type.micro,
                        color = palette.ink2,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
            if (reason.isNotEmpty()) {
                Text(
                    text = reason,
                    style = PersonaTheme.type.caption,
                    color = if (attention == RolePipelineAttentionState.OwnerActionRequired || item.stopped?.isRed == true) {
                        palette.cautionText
                    } else {
                        palette.ink2
                    },
                    maxLines = 3,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.testTag("pipeline-dock-reason"),
                )
            }
        }
        RolePipelineTechnicalDetails(summary)
        RolePipelineRecoveryButtons(
            summary = summary,
            busy = false,
            onSelect = { action -> onRecover(item.todo, action) },
        )
        Row(
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            JChip(
                text = stringResource(R.string.chat_pipeline_dock_details),
                onClick = { onOpenTask(item.todo) },
                modifier = Modifier.testTag("pipeline-dock-details"),
            )
            if (canCancel && !canResume) {
                JChip(
                    text = stringResource(R.string.chat_pipeline_cancel),
                    onClick = { onCancel(item.todo) },
                    modifier = Modifier.testTag("pipeline-dock-cancel"),
                )
            }
            if (canResume) {
                JChip(
                    text = stringResource(R.string.chat_pipeline_cancel),
                    onClick = { onCancel(item.todo) },
                    modifier = Modifier.testTag("pipeline-dock-cancel"),
                )
                JChip(
                    text = stringResource(MainPipelineDockLogic.resumeLabelRes(summary)),
                    onClick = { onResume(item.todo) },
                    modifier = Modifier.testTag("pipeline-dock-resume"),
                )
            }
            if (MainPipelineDockLogic.isActiveState(summary.state) && catalog.isNotEmpty()) {
                val currentHandle = currentStage?.role?.raw?.let(MainPipelineDockLogic::roleTag).orEmpty()
                val options = remember(catalog, currentHandle) {
                    catalog.entries
                        .filter { it.key != SUPERVISE_ROLE }
                        .sortedBy { it.key }
                }
                if (options.isNotEmpty()) {
                    Box {
                        JChip(
                            text = stringResource(R.string.chat_pipeline_dock_swap),
                            onClick = if (canSwap) ({ swapMenuOpen = true }) else null,
                            muted = !canSwap,
                            modifier = Modifier.testTag("pipeline-dock-swap"),
                        )
                        JMenu(
                            expanded = canSwap && swapMenuOpen,
                            onDismiss = { swapMenuOpen = false },
                            actions = options.map { (id, role) ->
                                val handle = MainPipelineDockLogic.roleTag(id)
                                val name = role.tier.displayName?.trim()?.takeIf(String::isNotEmpty) ?: id
                                JAction(
                                    label = MainPipelineDockLogic.roleTag(name),
                                    enabled = canSwap && !handle.equals(currentHandle, ignoreCase = true),
                                    onClick = {
                                        swapMenuOpen = false
                                        onSwapRole(item.todo, handle)
                                    },
                                )
                            },
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun PipelineStagePill(
    stage: RolePipelineSummaryStage,
    index: Int,
    summary: RolePipelineSummary,
    stopped: RolePipelineStop?,
) {
    val palette = PersonaTheme.palette
    val state = MainPipelineDockLogic.effectiveState(summary)
    val isDone = state == RolePipelineEffectiveState.Completed || stage.done == true || index < summary.current
    val isCurrent = !isDone && (stage.current == true || index == summary.current)
    val dotColor = when {
        isDone -> palette.positive
        isCurrent && stopped != null -> if (stopped.isRed) palette.danger.dot else palette.caution
        isCurrent && state in setOf(
            RolePipelineEffectiveState.NeedsUser,
            RolePipelineEffectiveState.Blocked,
            RolePipelineEffectiveState.Failed,
            RolePipelineEffectiveState.Interrupted,
        ) -> palette.danger.dot
        isCurrent && (state == RolePipelineEffectiveState.Rework || stage.sentBack == true) -> palette.caution
        isCurrent -> palette.accent
        else -> palette.line
    }
    val role = stage.role.raw
    val label = stringResource(MainPipelineDockLogic.stageKindRes(stage.kind))
    Row(
        modifier = Modifier
            .clip(CircleShape)
            .background(if (isCurrent) palette.accentSoft else palette.sunken)
            .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xs),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(Modifier.size(Tokens.Size.dotS).clip(CircleShape).background(dotColor))
        Text(
            text = label,
            style = if (isCurrent) PersonaTheme.type.caption else PersonaTheme.type.micro,
            color = if (isCurrent) palette.ink else palette.ink2,
            maxLines = 1,
        )
        if (isCurrent && role.isNotBlank()) {
            Text(
                text = MainPipelineDockLogic.roleTag(role),
                style = PersonaTheme.type.micro,
                color = palette.ink3,
                maxLines = 1,
            )
        }
    }
}

@Composable
private fun VerifySeatPill(seat: RolePipelineSummarySeat) {
    val palette = PersonaTheme.palette
    val dotColor = when (seat.state) {
        RolePipelineSeatState.Passed -> palette.positive
        RolePipelineSeatState.Changes -> palette.caution
        RolePipelineSeatState.Failed -> palette.danger.dot
        RolePipelineSeatState.Running -> palette.accent
        RolePipelineSeatState.Pending, is RolePipelineSeatState.Unknown -> palette.line
    }
    Row(
        modifier = Modifier
            .clip(RoundedCornerShape(Tokens.Space.s))
            .background(palette.sunken)
            .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xxs),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(Modifier.size(Tokens.Size.dotS).clip(CircleShape).background(dotColor))
        Text(
            text = MainPipelineDockLogic.roleTag(seat.role.raw),
            style = PersonaTheme.type.micro,
            color = palette.ink,
            maxLines = 1,
        )
        Text(
            text = stringResource(MainPipelineDockLogic.seatStateRes(seat.state)),
            style = PersonaTheme.type.micro,
            color = palette.ink2,
            maxLines = 1,
        )
    }
}
