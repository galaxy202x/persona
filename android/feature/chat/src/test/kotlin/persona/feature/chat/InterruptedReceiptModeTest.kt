package persona.feature.chat

import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Test
import persona.core.contracts.AgentState
import persona.core.contracts.FeedItem
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.domain.tasks.TaskState

class InterruptedReceiptModeTest {
    private fun receipt(resolution: String? = null, cause: String? = null) = FeedItem(
        id = "r1",
        kind = "receipt",
        ref = "t1",
        body = buildJsonObject {
            put("state", "interrupted")
            resolution?.let { put("resolution", it) }
            cause?.let { put("cause", it) }
        },
    )

    @Test fun interruptedAgentWithPendingOwnerDecisionKeepsReceiptOpenForContinue() {
        val todo = Todo(
            id = "t1",
            title = "Deploy service",
            ask = TodoAsk(outcome = "decide", verdict = "Choose region", askedAt = "2026-12-22T08:00:00Z"),
        )
        val agents = listOf(AgentState.Unread)
        val state = TaskState.of(todo, agents, interrupted = true)
        val stillInterrupted = TaskState.isInterrupted(todo, agents, interrupted = true)

        assertEquals(TaskState.NeedsYou, state)
        assertEquals(
            InterruptedReceiptMode.Open,
            interruptedReceiptMode(receipt(), todo, state, stillInterrupted, hasWorkingAgent = false),
        )
    }

    @Test fun resumedOrFinishedTaskCollapsesReceiptEvenWithPendingDecision() {
        val todo = Todo(
            id = "t1",
            title = "Deploy service",
            ask = TodoAsk(outcome = "decide", verdict = "Choose region", askedAt = "2026-12-22T08:00:00Z"),
        )
        val workingState = TaskState.of(todo, listOf(AgentState.Working), interrupted = false)
        assertEquals(TaskState.NeedsYou, workingState)
        assertEquals(
            InterruptedReceiptMode.Resumed,
            interruptedReceiptMode(receipt(), todo, workingState, stillInterrupted = false, hasWorkingAgent = true),
        )
        assertEquals(
            InterruptedReceiptMode.Resumed,
            interruptedReceiptMode(
                receipt(resolution = "pending", cause = "no_output"),
                todo,
                workingState,
                stillInterrupted = false,
                hasWorkingAgent = true,
            ),
        )

        val doneTodo = todo.copy(doneAt = "2026-12-22T09:00:00Z")
        val doneState = TaskState.of(doneTodo, listOf(AgentState.Unread), interrupted = true)
        assertEquals(TaskState.Done, doneState)
        assertEquals(
            InterruptedReceiptMode.Finished,
            interruptedReceiptMode(receipt(), doneTodo, doneState, stillInterrupted = false, hasWorkingAgent = false),
        )
    }

    @Test fun pendingSilentInterruptionStaysOpenUntilWorkingOrDone() {
        val todo = Todo(id = "t1", title = "Deploy service")
        val silentReceipt = receipt(resolution = "pending", cause = "stopped")

        assertEquals(
            InterruptedReceiptMode.Open,
            interruptedReceiptMode(silentReceipt, todo, TaskState.Followup, stillInterrupted = false, hasWorkingAgent = false),
        )
        assertEquals(
            InterruptedReceiptMode.Resumed,
            interruptedReceiptMode(silentReceipt, todo, TaskState.Working, stillInterrupted = false, hasWorkingAgent = true),
        )
        assertEquals(
            InterruptedReceiptMode.Open,
            interruptedReceiptMode(receipt(), todo = null, state = null, stillInterrupted = false),
        )
    }
}
