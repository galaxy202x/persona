package persona.core.domain.tasks

import java.time.Instant
import java.time.ZoneOffset
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AgentState
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Supervision
import persona.core.contracts.PlanTask
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.TodoPRStatus

class FollowUpStartFailureTest {
    private val now = Instant.parse("2026-12-24T12:00:00Z").toEpochMilli()
    private val zone = ZoneOffset.UTC

    private fun ago(hours: Long): String = Instant.ofEpochMilli(now - hours * 3_600_000L).toString()

    private fun agent(id: String, dismissed: Boolean = false, startError: String? = null) = TodoAgent(
        machineId = "machine",
        sessionId = id,
        linkedAt = ago(5),
        dismissedAt = if (dismissed) ago(4) else null,
        startError = startError,
    )

    private fun session(id: String, startError: String? = null, starting: Boolean = false) = Session(
        machineId = "machine",
        sessionId = id,
        state = "idle",
        status = "idle",
        updatedAt = ago(1),
        startError = startError,
        starting = starting,
    )

    private fun lookupOf(vararg sessions: Session): (SessionKey) -> Session? {
        val byKey = sessions.associateBy { it.key }
        return { byKey[it] }
    }

    private fun followUp() = Todo(
        id = "task",
        title = "Shared review task",
        origin = "main",
        createdAt = ago(6),
        updatedAt = ago(2),
        doneAt = ago(1),
        startError = "follow-up launcher refused",
        agents = listOf(agent("round-1")),
    )

    @Test
    fun followUpFailureKeepsPriorStateAndCountsAsOpen() {
        val todo = followUp()
        assertEquals(
            TaskState.Unread,
            TaskState.of(todo, listOf(AgentState.Unread), sessions = listOf(session("round-1"))),
        )

        val placed = todo.triage(lookupOf(session("round-1")), now, zone = zone)
        assertEquals(TriageSection.Other, placed.section)
        assertEquals(TriageRule.Rest, placed.rule)
        assertTrue(todo.countsAsOpen(placed))
        assertTrue(todo.checksAsOpen(placed))
    }

    @Test
    fun followUpFailureKeepsOwnerAndMergeGatesOpen() {
        val lookup = lookupOf(session("round-1"))
        val needsUser = followUp().copy(supervision = Supervision(supervisor = "main", state = "needs_user"))
        assertTrue(needsUser.waitsForOwner())
        assertEquals(TriageRule.OwnerDecides, needsUser.triage(lookup, now, zone = zone).rule)

        val userCheck = followUp().copy(supervision = Supervision(supervisor = "main", state = "user_check"))
        assertEquals("user_check", userCheck.reviewState)
        assertTrue(userCheck.waitsForOwner())
        assertNotNull(acceptVerificationItem(userCheck))
        assertEquals(TriageRule.OwnerDecides, userCheck.triage(lookup, now, zone = zone).rule)

        val url = "https://example.com/repository/pull/7"
        val withPr = followUp().copy(
            prUrl = url,
            prStatus = TodoPRStatus(url = url, state = "open", checkedAt = Instant.ofEpochMilli(now).toString()),
        )
        val placed = withPr.triage(lookup, now, zone = zone)
        assertEquals(TriageSection.Pr, placed.section)
        assertEquals(TriageRule.PrOpen, placed.rule)
        assertTrue(withPr.countsAsOpen(placed))
    }

    @Test
    fun terminalClosureCancellationAndSupersessionStayTerminal() {
        val lookup = lookupOf(session("round-1"))
        val owner = Supervision(supervisor = "main", state = "needs_user")
        val closed = followUp().copy(startError = null, supervision = owner)
        val cancelled = followUp().copy(doneBy = "cancelled", supervision = owner)
        val superseded = followUp().copy(failedStartSuperseded = true, supervision = owner)

        assertEquals(TriageSection.Done, closed.triage(lookup, now, zone = zone).section)
        assertEquals(TriageSection.Cancelled, cancelled.triage(lookup, now, zone = zone).section)
        val covered = superseded.triage(lookup, now, zone = zone)
        assertEquals(TriageSection.Done, covered.section)
        assertEquals(TriageRule.Superseded, covered.rule)
        assertEquals(TaskState.Done, TaskState.of(superseded, emptyList(), sessions = listOf(session("round-1"))))
        for (todo in listOf(closed, cancelled, superseded)) {
            assertFalse(todo.waitsForOwner())
            assertFalse(todo.countsAsOpen(todo.triage(lookup, now, zone = zone)))
        }
    }

    @Test
    fun genuineInitialFailuresKeepFailedStateAndRetryClassification() {
        val validAgent = agent("round-1")
        val failedSession = session("round-1", startError = "session failed to start")
        val initial = listOf(
            followUp().copy(agents = emptyList()),
            followUp().copy(agents = listOf(agent("round-1", dismissed = true))),
            followUp().copy(agents = listOf(agent("round-1", startError = "agent failed to start"))),
            followUp().copy(failedStartSuperseded = false),
        )
        for (todo in initial) {
            assertEquals(TaskState.Failed, TaskState.of(todo, emptyList(), sessions = listOf(session("round-1"))))
            assertEquals(TriageStatus.Failed, todo.triageStatus(lookupOf(session("round-1")), now))
        }

        val sessionLevel = followUp().copy(agents = listOf(validAgent))
        assertEquals(
            TaskState.Failed,
            TaskState.of(sessionLevel, listOf(AgentState.Idle), sessions = listOf(failedSession)),
        )
        assertEquals(TriageStatus.Failed, sessionLevel.triageStatus(lookupOf(failedSession), now))
        assertEquals(
            TaskState.Failed,
            TaskState.of(
                sessionLevel,
                listOf(AgentState.Idle),
                sessions = listOf(session("round-1", starting = true)),
            ),
        )
    }

    @Test
    fun authoritativeSupersessionWorksWithoutRelatedRowsInTheWindow() {
        val covered = followUp().copy(failedStartSuperseded = true)
        assertEquals(setOf(covered.id), supersededFailedStarts(listOf(covered)))
        assertEquals(
            TriageSection.Done,
            covered.triage(lookupOf(session("round-1")), now, zone = zone).section,
        )
    }

    @Test
    fun followUpFailureIsNotAFinishedReplacementForAnotherFailedStart() {
        val completed = followUp().copy(id = "completed", startError = null)
        val followUp = followUp()
        val initial = followUp().copy(id = "initial", agents = emptyList())

        val covered = supersededFailedStarts(listOf(followUp, initial, completed))
        assertTrue(initial.id in covered)
        assertFalse(followUp.id in covered)
    }

    @Test
    fun handoffsUseSessionEvidenceForInitialFailureAndKeepPriorRoundCards() {
        val initial = followUp()
        val failedSession = session("round-1", startError = "session failed to start")
        val initialCard = taskHandoffs(
            initial,
            null,
            HandoffWake.Created,
            emptyMap(),
            sessionLookup = lookupOf(failedSession),
        ).single()
        assertEquals("follow-up launcher refused", initialCard.failure)
        assertNull(initialCard.sessionId)

        val followUp = initial.copy(
            agents = listOf(agent("round-1"), agent("round-2", startError = "retry failed")),
        )
        val priorCard = taskHandoffs(
            followUp,
            null,
            HandoffWake.Resumed,
            emptyMap(),
            sessionLookup = lookupOf(session("round-1"), session("round-2", startError = "retry failed")),
        ).single()
        assertEquals("round-1", priorCard.sessionId)
        assertNull(priorCard.failure)
        assertFalse(priorCard.ended)
    }

    @Test
    fun followUpFailureKeepsChildRollupPlansAndPrerequisitesOpen() {
        val parent = followUp().copy(id = "parent")
        val child = Todo(
            id = "child",
            title = "Child work",
            origin = "main",
            partOf = parent.id,
            createdAt = ago(3),
            updatedAt = ago(1),
            agents = listOf(agent("child")),
        )
        val working = session("child").copy(state = "working", status = "working")
        val lookup = lookupOf(session("round-1"), working)

        assertEquals(
            TriageStatus.Working,
            activeSubtaskStatus(parent.id, listOf(parent, child.copy(doneAt = ago(1), startError = "later failure")), lookup, now),
        )
        val placed = triageTodos(listOf(parent, child), lookup, now)
        assertTrue(placed.rows(TriageSection.Working).any { group -> group.members.any { it.id == parent.id } })

        val withPlan = parent.copy(planId = "plan")
        val plan = TaskPlan(
            id = "plan",
            conversation = "main",
            state = "open",
            tasks = listOf(PlanTask(title = "Continue", todoId = parent.id)),
        )
        assertTrue(withPlan.hasOpenPendingPlan(listOf(plan), null))

        val blocker = followUp().copy(id = "blocker", title = "Write report", partOf = null, planId = null)
        for (blocked in listOf(
            withPlan.copy(after = listOf(blocker.id)),
            withPlan.copy(after = emptyList(), prerequisiteBlockers = listOf(blocker.id)),
        )) {
            assertEquals(listOf("Write report"), blocked.prerequisiteWait(mapOf(blocker.id to blocker))?.titles)
        }
    }
}
