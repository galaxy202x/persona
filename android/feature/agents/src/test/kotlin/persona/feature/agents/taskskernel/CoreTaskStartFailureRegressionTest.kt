package persona.feature.agents.taskskernel

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.CoreTaskContent
import persona.core.contracts.api.CoreTaskDetailRow
import persona.core.contracts.generated.CoreTaskIdle
import persona.core.contracts.generated.CoreTaskIdleReason
import persona.core.contracts.generated.CoreTaskPhase
import persona.core.contracts.generated.TaskID
import persona.core.contracts.generated.TaskManagerID
import persona.core.contracts.generated.TaskSummary
import persona.core.contracts.generated.TaskTitle

class CoreTaskStartFailureRegressionTest {
    private val failureTime = "2026-12-24T08:00:00Z"

    private fun row(
        phase: CoreTaskPhase,
        idleReason: CoreTaskIdleReason? = null,
        failedStartSuperseded: Boolean? = null,
    ) = CoreTaskDetailRow(
        summary = TaskSummary(
            id = TaskID("task"),
            manager = TaskManagerID("assistant"),
            title = TaskTitle("Review"),
            phase = phase,
            updatedAt = "2026-12-24T09:00:00Z",
            idle = idleReason?.let { CoreTaskIdle(reason = it) },
            failedStartSuperseded = failedStartSuperseded,
        ),
        content = CoreTaskContent(
            notes = "",
            createdAt = "2026-12-24T07:00:00Z",
            doneAt = failureTime,
            quiet = false,
            startError = "cached follow-up failure",
        ),
    )

    @Test
    fun followUpAndInitialFailureTimestampsAreNotCompletion() {
        val followUp = row(CoreTaskPhase.Idle, CoreTaskIdleReason.Finished)
        val initial = row(CoreTaskPhase.Idle, CoreTaskIdleReason.StartFailed, failedStartSuperseded = false)

        assertNull(CoreTaskDetailFormat.effectiveDoneAt(followUp))
        assertNull(CoreTaskDetailFormat.effectiveDoneAt(initial))
        assertTrue(CoreTaskDetailFormat.hasStartFailure(followUp.content, terminal = false))
        assertTrue(
            CoreTaskDetailFormat.hasStartFailure(
                initial.content,
                terminal = false,
                failedStartSuperseded = initial.summary.failedStartSuperseded,
            ),
        )
        assertFalse(TasksKernelFormat.isTerminal(followUp.summary))
        assertFalse(TasksKernelFormat.isTerminal(initial.summary))
    }

    @Test
    fun supersededCachedDetailIsQuietHistoryWithoutRetryCard() {
        val covered = row(CoreTaskPhase.Idle, CoreTaskIdleReason.StartFailed, failedStartSuperseded = true)

        assertTrue(TasksKernelFormat.isTerminal(covered.summary))
        assertEquals(CoreTaskPhase.Done, TasksKernelFormat.effectivePhase(covered.summary))
        assertFalse(
            CoreTaskDetailFormat.hasStartFailure(
                covered.content,
                terminal = false,
                failedStartSuperseded = covered.summary.failedStartSuperseded,
            ),
        )
        assertEquals(failureTime, CoreTaskDetailFormat.effectiveDoneAt(covered))
    }

    @Test
    fun realCompletionKeepsItsTimestampAndStaysTerminal() {
        val closed = row(CoreTaskPhase.Done)

        assertTrue(TasksKernelFormat.isTerminal(closed.summary))
        assertEquals(failureTime, CoreTaskDetailFormat.effectiveDoneAt(closed))
        assertFalse(CoreTaskDetailFormat.hasStartFailure(closed.content, terminal = true))
    }
}
