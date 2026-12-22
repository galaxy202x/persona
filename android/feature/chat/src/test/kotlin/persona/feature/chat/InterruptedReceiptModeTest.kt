package persona.feature.chat

import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AgentState
import persona.core.contracts.CoreText
import persona.core.contracts.FeedItem
import persona.core.contracts.Session
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.TodoAsk
import persona.core.domain.tasks.TaskState

class InterruptedReceiptModeTest {
    private fun receipt(
        resolution: String? = null,
        cause: String? = null,
        at: String? = null,
        machineId: String? = null,
        sessionId: String? = null,
    ) = FeedItem(
        id = "r1",
        at = at,
        kind = "receipt",
        ref = "t1",
        body = buildJsonObject {
            put("state", "interrupted")
            resolution?.let { put("resolution", it) }
            cause?.let { put("cause", it) }
            machineId?.let { put("machine_id", it) }
            sessionId?.let { put("session_id", it) }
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
            interruptedReceiptMode(receipt(), todo, state, stillInterrupted),
        )
    }

    @Test fun receiptMatchesNamedSessionBeforeFallingBackToLead() {
        val sessionA = Session(
            machineId = "m1",
            sessionId = "sA",
            state = "unread",
            turnError = "API Error: Connection lost mid-response.",
        )
        val sessionB = Session(
            machineId = "m1",
            sessionId = "sB",
            state = "idle",
            turnError = "opaque account transition",
            turnErrorKind = "unrecoverable",
            turnErrorCode = "compaction_sealed",
        )
        val loaded = mapOf(sessionA.key to sessionA, sessionB.key to sessionB)
        val agents = listOf(sessionA, sessionB)

        // Even when lead is unrecoverable sessionB, receipt naming sessionA uses sessionA's recoverable cut.
        val receiptForA = receipt(resolution = "pending", cause = "model_error", machineId = "m1", sessionId = "sA")
        val cutA = interruptedReceiptCut(receiptForA, agents, loaded, lead = sessionB)
        assertNotNull(cutA)
        assertEquals(CoreText.of(CoreText.Key.ApiConnection), cutA!!.reason)
        assertTrue(cutA.canContinue)

        // When sessionA is not loaded yet, do not borrow sessionB's unrecoverable status (which would hide Continue).
        val cutUnloadedA = interruptedReceiptCut(receiptForA, agents, loadedByKey = mapOf(sessionB.key to sessionB), lead = sessionB)
        assertNull(cutUnloadedA)

        // Legacy receipt without machine_id/session_id still falls back to lead.
        val legacyCut = interruptedReceiptCut(receipt(), agents, loaded, lead = sessionB)
        assertNotNull(legacyCut)
        assertFalse(legacyCut!!.canContinue)
    }

    @Test fun preExistingWorkOnAnotherSessionDoesNotCollapsePendingSilentReceipt() {
        val receiptAt = "2026-12-22T08:05:00Z"
        val sessionA = Session(
            machineId = "m1",
            sessionId = "sA",
            state = "idle",
            updatedAt = receiptAt,
        )
        // Session B started working BEFORE session A's interruption; even a later updatedAt tick does not mean B
        // resumed A's interrupted turn (interruptions.go:298).
        val sessionBStartedEarlier = Session(
            machineId = "m1",
            sessionId = "sB",
            state = "working",
            stateSince = "2026-12-22T08:00:00Z",
            updatedAt = "2026-12-22T08:06:00Z",
        )
        val todo = Todo(
            id = "t1",
            title = "Deploy service",
            agents = listOf(
                TodoAgent("m1", "sA", linkedAt = "2026-12-22T07:55:00Z"),
                TodoAgent("m1", "sB", linkedAt = "2026-12-22T07:59:00Z"),
            ),
        )
        val pendingSilent = receipt(
            resolution = "pending",
            cause = "no_output",
            at = receiptAt,
            machineId = "m1",
            sessionId = "sA",
        )
        val agents = listOf(sessionA, sessionBStartedEarlier)
        val loaded = mapOf(sessionA.key to sessionA, sessionBStartedEarlier.key to sessionBStartedEarlier)

        assertEquals(
            InterruptedReceiptMode.Open,
            interruptedReceiptMode(pendingSilent, todo, TaskState.Working, stillInterrupted = false, agents = agents, loadedByKey = loaded),
        )

        // Once session B enters Working AFTER the receipt, or session A itself resumes Working, or a new agent is
        // linked after the receipt, the receipt collapses to Resumed.
        val sessionBStartedAfter = sessionBStartedEarlier.copy(stateSince = "2026-12-22T08:06:00Z")
        assertEquals(
            InterruptedReceiptMode.Resumed,
            interruptedReceiptMode(
                pendingSilent,
                todo,
                TaskState.Working,
                stillInterrupted = false,
                agents = listOf(sessionA, sessionBStartedAfter),
                loadedByKey = mapOf(sessionA.key to sessionA, sessionBStartedAfter.key to sessionBStartedAfter),
            ),
        )

        val sessionAResumed = sessionA.copy(state = "working", stateSince = "2026-12-22T08:06:00Z", updatedAt = "2026-12-22T08:06:00Z")
        assertEquals(
            InterruptedReceiptMode.Resumed,
            interruptedReceiptMode(
                pendingSilent,
                todo,
                TaskState.Working,
                stillInterrupted = false,
                agents = listOf(sessionAResumed, sessionBStartedEarlier),
                loadedByKey = mapOf(sessionAResumed.key to sessionAResumed, sessionBStartedEarlier.key to sessionBStartedEarlier),
            ),
        )

        val todoWithNewReplacement = todo.copy(
            agents = todo.agents + TodoAgent("m1", "sC", linkedAt = "2026-12-22T08:06:00Z"),
        )
        assertEquals(
            InterruptedReceiptMode.Resumed,
            interruptedReceiptMode(
                pendingSilent,
                todoWithNewReplacement,
                TaskState.Working,
                stillInterrupted = false,
                agents = agents,
                loadedByKey = loaded,
            ),
        )
    }

    @Test fun pendingNonSilentReceiptStaysOpenWhileSessionDetailIsUnloadedOrStale() {
        val receiptAt = "2026-12-22T08:05:00Z"
        val placeholder = Session(machineId = "m1", sessionId = "sA", state = "offline", status = "offline")
        val todo = Todo(
            id = "t1",
            title = "Deploy service",
            agents = listOf(TodoAgent("m1", "sA", linkedAt = "2026-12-22T07:55:00Z")),
        )
        val pendingNamed = receipt(
            resolution = "pending",
            cause = "model_error",
            at = receiptAt,
            machineId = "m1",
            sessionId = "sA",
        )
        val pendingUnnamed = receipt(
            resolution = "pending",
            cause = "model_error",
            at = receiptAt,
        )

        // Session details not loaded yet (only offline placeholder in agents, empty loadedByKey): must NOT show Resumed.
        assertEquals(
            InterruptedReceiptMode.Open,
            interruptedReceiptMode(pendingNamed, todo, TaskState.Followup, stillInterrupted = false, agents = listOf(placeholder), loadedByKey = emptyMap()),
        )
        assertEquals(
            InterruptedReceiptMode.Open,
            interruptedReceiptMode(pendingUnnamed, todo, TaskState.Followup, stillInterrupted = false, agents = listOf(placeholder), loadedByKey = emptyMap()),
        )

        // Loaded snapshot predating the receipt, or only advancing updatedAt while stateSince <= receiptAt
        // (both for Working and Unread), must stay Open so the Continue button is never hidden prematurely.
        val staleSession = Session(
            machineId = "m1",
            sessionId = "sA",
            state = "idle",
            stateSince = "2026-12-22T08:04:00Z",
            updatedAt = "2026-12-22T08:04:00Z",
        )
        assertEquals(
            InterruptedReceiptMode.Open,
            interruptedReceiptMode(
                pendingNamed,
                todo,
                TaskState.Followup,
                stillInterrupted = false,
                agents = listOf(staleSession),
                loadedByKey = mapOf(staleSession.key to staleSession),
            ),
        )
        val unreadUpdatedOnly = Session(
            machineId = "m1",
            sessionId = "sA",
            state = "unread",
            stateSince = "2026-12-22T08:04:00Z",
            updatedAt = "2026-12-22T08:06:00Z",
        )
        assertEquals(
            InterruptedReceiptMode.Open,
            interruptedReceiptMode(
                pendingNamed,
                todo,
                TaskState.Unread,
                stillInterrupted = false,
                agents = listOf(unreadUpdatedOnly),
                loadedByKey = mapOf(unreadUpdatedOnly.key to unreadUpdatedOnly),
            ),
        )
        val workingStartedBeforeReceipt = Session(
            machineId = "m1",
            sessionId = "sA",
            state = "working",
            stateSince = "2026-12-22T08:04:00Z",
            updatedAt = "2026-12-22T08:06:00Z",
        )
        assertEquals(
            InterruptedReceiptMode.Open,
            interruptedReceiptMode(
                pendingNamed,
                todo,
                TaskState.Working,
                stillInterrupted = false,
                agents = listOf(workingStartedBeforeReceipt),
                loadedByKey = mapOf(workingStartedBeforeReceipt.key to workingStartedBeforeReceipt),
            ),
        )

        // Once the loaded session enters a new non-interrupted state strictly after the receipt (stateSince > receiptAt),
        // it collapses to Resumed.
        val recoveredSession = Session(
            machineId = "m1",
            sessionId = "sA",
            state = "unread",
            stateSince = "2026-12-22T08:06:00Z",
            updatedAt = "2026-12-22T08:06:00Z",
        )
        assertEquals(
            InterruptedReceiptMode.Resumed,
            interruptedReceiptMode(
                pendingNamed,
                todo,
                TaskState.Unread,
                stillInterrupted = false,
                agents = listOf(recoveredSession),
                loadedByKey = mapOf(recoveredSession.key to recoveredSession),
            ),
        )
    }

    @Test fun resumedOrFinishedTaskCollapsesReceiptEvenWithPendingDecision() {
        val todo = Todo(
            id = "t1",
            title = "Deploy service",
            ask = TodoAsk(outcome = "decide", verdict = "Choose region", askedAt = "2026-12-22T08:00:00Z"),
            agents = listOf(TodoAgent("m1", "sA")),
        )
        val workingSession = Session(machineId = "m1", sessionId = "sA", state = "working", stateSince = "2026-12-22T08:06:00Z")
        val workingState = TaskState.of(todo, listOf(AgentState.Working), interrupted = false)
        assertEquals(TaskState.NeedsYou, workingState)
        assertEquals(
            InterruptedReceiptMode.Resumed,
            interruptedReceiptMode(
                receipt(resolution = "pending", cause = "no_output", at = "2026-12-22T08:05:00Z", machineId = "m1", sessionId = "sA"),
                todo,
                workingState,
                stillInterrupted = false,
                agents = listOf(workingSession),
                loadedByKey = mapOf(workingSession.key to workingSession),
            ),
        )

        val doneTodo = todo.copy(doneAt = "2026-12-22T09:00:00Z")
        val doneState = TaskState.of(doneTodo, listOf(AgentState.Unread), interrupted = true)
        assertEquals(TaskState.Done, doneState)
        assertEquals(
            InterruptedReceiptMode.Finished,
            interruptedReceiptMode(receipt(), doneTodo, doneState, stillInterrupted = false),
        )
        assertEquals(
            InterruptedReceiptMode.Open,
            interruptedReceiptMode(receipt(), todo = null, state = null, stillInterrupted = false),
        )
    }
}
