package persona.feature.agents.taskskernel

import java.time.LocalDate
import java.util.Locale
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.CoreTaskGate
import persona.core.contracts.api.PersonalTodoItem
import persona.core.contracts.api.PersonalTodoPage
import persona.core.contracts.generated.CoreTaskIdle
import persona.core.contracts.generated.CoreTaskIdleReason
import persona.core.contracts.generated.CoreTaskNeeds
import persona.core.contracts.generated.CoreTaskNeedsKind
import persona.core.contracts.generated.CoreTaskPhase
import persona.core.contracts.generated.CoreTaskPrerequisite
import persona.core.contracts.generated.CoreTaskWait
import persona.core.contracts.generated.CoreTaskWorking
import persona.core.contracts.generated.CoreTaskWorkingReason
import persona.core.contracts.generated.TaskID
import persona.core.contracts.generated.TaskManagerID
import persona.core.contracts.generated.TaskSummary
import persona.core.contracts.generated.TaskTitle
import persona.core.contracts.generated.TaskWaitKind
import persona.core.contracts.generated.TodoBlockerID
import persona.core.contracts.generated.TodoBoardDue
import persona.core.contracts.generated.TodoBoardDueGroup
import persona.core.contracts.generated.TodoBoardDueKey
import persona.core.contracts.generated.TodoID
import persona.core.designsystem.UiText
import persona.core.domain.tasks.CalendarMode
import persona.feature.agents.R

class TasksKernelFormattingTest {
    private fun summary(id: String, title: String, phase: CoreTaskPhase = CoreTaskPhase.Working) = TaskSummary(
        id = TaskID(id),
        manager = TaskManagerID("assistant"),
        title = TaskTitle(title),
        phase = phase,
        updatedAt = "2026-12-09T10:00:00Z",
    )

    @Test
    fun waitSummaryUsesBlockingTaskTitleNeverRawId() {
        val singleWait = CoreTaskWait(
            kind = TaskWaitKind.Dependency,
            blockedBy = listOf(CoreTaskPrerequisite(id = TaskID("task-secret-id-1"), title = "Deploy auth service")),
        )
        val single = TasksKernelFormat.waitSummary(singleWait) as UiText.Res
        assertEquals(R.string.agents_tasks_kernel_blocked_by_single, single.id)
        assertEquals(listOf("Deploy auth service"), single.args)

        val multiWait = CoreTaskWait(
            kind = TaskWaitKind.Dependency,
            blockedBy = listOf(
                CoreTaskPrerequisite(id = TaskID("task-secret-id-1"), title = "Deploy auth service"),
                CoreTaskPrerequisite(id = TaskID("task-secret-id-2"), title = "Run smoke tests"),
            ),
        )
        val multi = TasksKernelFormat.waitSummary(multiWait) as UiText.Res
        assertEquals(R.string.agents_tasks_kernel_blocked_by_more, multi.id)
        assertEquals(listOf("Deploy auth service", 1), multi.args)

        val crossKindWait = CoreTaskWait(
            kind = TaskWaitKind.Parked,
            blockedBy = listOf(CoreTaskPrerequisite(id = TaskID("task-secret-id-3"), title = "Approve budget")),
        )
        val cross = TasksKernelFormat.waitSummary(crossKindWait) as UiText.Res
        assertEquals(R.string.agents_tasks_kernel_blocked_by_single, cross.id)
        assertEquals(listOf("Approve budget"), cross.args)
    }

    @Test
    fun deletedTaskBlockerReturnsNullTitleInsteadOfRawTargetId() {
        val gate = CoreTaskGate(
            id = TodoBlockerID("g-1"),
            kind = CoreTaskGate.Kind.TaskDone,
            target = "raw-deleted-task-id",
            targetTitle = null,
            state = CoreTaskGate.State.Active,
        )
        assertNull(TasksKernelFormat.blockerTaskTitle(gate))
    }

    @Test
    fun pullRequestLabelAndUrlValidation() {
        assertEquals(
            "nwverse/persona#27128",
            TasksKernelFormat.pullRequestLabel("https://github.com/nwverse/persona/pull/27128"),
        )
        assertEquals(
            "group/project#42",
            TasksKernelFormat.pullRequestLabel("https://gitlab.example.com/group/project/-/merge_requests/42"),
        )
        assertEquals(
            "https://github.com/nwverse/persona/pull/27128",
            TasksKernelFormat.validPullRequestUrl("  https://github.com/nwverse/persona/pull/27128  "),
        )
        assertNull(TasksKernelFormat.validPullRequestUrl("javascript:alert(1)"))
        assertNull(TasksKernelFormat.validPullRequestUrl("not a url"))
    }

    @Test
    fun blockerCandidatesExcludeSelfExistingAndTerminalTasks() {
        val loaded = listOf(
            summary("self", "Current task"),
            summary("existing", "Already blocking"),
            summary("done", "Finished task", CoreTaskPhase.Done),
            summary("open-1", "Prepare release checklist"),
            summary("open-2", "Verify billing webhook"),
        )
        val found = listOf(
            summary("open-1", "Prepare release checklist"),
            summary("open-3", "Prepare release announcement"),
        )
        val candidates = TasksKernelFormat.blockerCandidates(
            loaded = loaded,
            found = found,
            query = "release",
            excluding = setOf(TaskID("self"), TaskID("existing")),
        )
        assertEquals(listOf("open-1", "open-3"), candidates.map { it.id.raw })
    }

    @Test
    fun personalTodosCountsFilteringAndDueBuckets() {
        val overdue = PersonalTodoItem(
            id = TodoID("p-1"),
            title = "Renew passport",
            createdAt = "2026-12-01T08:00:00Z",
            updatedAt = "2026-12-01T08:00:00Z",
            dueDate = "2026-12-08",
        )
        val someday = PersonalTodoItem(
            id = TodoID("p-2"),
            title = "Learn Japanese calligraphy",
            createdAt = "2026-12-01T08:00:00Z",
            updatedAt = "2026-12-01T08:00:00Z",
            somedayUntil = "2027-01-01T00:00:00Z",
        )
        val done = PersonalTodoItem(
            id = TodoID("p-3"),
            title = "Pay electricity bill",
            createdAt = "2026-12-01T08:00:00Z",
            updatedAt = "2026-12-01T08:00:00Z",
            doneAt = "2026-12-05T12:00:00Z",
        )
        val all = listOf(overdue, someday, done)
        val counts = TasksKernelFormat.personalCounts(all)
        assertEquals(PersonalTodoCounts(active = 1, someday = 1, done = 1), counts)
        assertEquals(listOf(overdue), TasksKernelFormat.filteredPersonalItems(all, PersonalTodoFilter.Active))
        assertEquals(listOf(someday), TasksKernelFormat.filteredPersonalItems(all, PersonalTodoFilter.Someday))
        assertEquals(listOf(done), TasksKernelFormat.filteredPersonalItems(all, PersonalTodoFilter.Done))

        val page = PersonalTodoPage(
            items = all,
            due = TodoBoardDue(
                groups = listOf(
                    TodoBoardDueGroup(key = TodoBoardDueKey.Overdue, todoIds = listOf(TodoID("p-1")), totalCount = 1),
                ),
            ),
        )
        val sections = TasksKernelFormat.personalDueSections(page, listOf(overdue), narrowed = false)
        assertEquals(1, sections.size)
        assertEquals(TodoBoardDueKey.Overdue, sections.first().key)
        assertEquals(listOf(overdue), sections.first().items)
    }

    @Test
    fun calendarQueryComputesExpectedExclusiveBounds() {
        val anchor = LocalDate.of(2026, 12, 9)
        val day = TasksKernelFormat.calendarQuery(CalendarMode.Day, anchor, showDone = false, locale = Locale.US)
        assertEquals(LocalDate.of(2026, 12, 9), day.from)
        assertEquals(LocalDate.of(2026, 12, 10), day.to)

        val month = TasksKernelFormat.calendarQuery(CalendarMode.Month, anchor, showDone = true, locale = Locale.US)
        assertEquals(LocalDate.of(2026, 12, 1), month.from)
        assertEquals(LocalDate.of(2027, 1, 1), month.to)
        assertTrue(month.showDone)

        assertEquals(LocalDate.of(2026, 12, 16), shiftCalendarAnchor(anchor, CalendarMode.Week, 1))
    }

    @Test
    fun statusTextRefinesNeedsYouByNeedsKindAndFallsBackForUnknownOrOlderManagers() {
        val expectedByKind = listOf(
            CoreTaskNeedsKind.Decision to R.string.agents_tasks_kernel_needs_decision,
            CoreTaskNeedsKind.Verify to R.string.agents_tasks_kernel_needs_verify,
            CoreTaskNeedsKind.Retry to R.string.agents_tasks_kernel_idle_start_failed,
            CoreTaskNeedsKind.Signin to R.string.agents_tasks_kernel_needs_signin,
            CoreTaskNeedsKind.StepsProposed to R.string.agents_tasks_kernel_needs_steps_proposed,
            CoreTaskNeedsKind.Duplicate to R.string.agents_tasks_kernel_needs_duplicate,
            CoreTaskNeedsKind.Question to R.string.agents_tasks_kernel_needs_question,
            CoreTaskNeedsKind.Plan to R.string.agents_tasks_kernel_needs_plan,
            CoreTaskNeedsKind.Tool to R.string.agents_tasks_kernel_needs_tool,
            CoreTaskNeedsKind.Secret to R.string.agents_tasks_kernel_needs_secret,
            CoreTaskNeedsKind.Form to R.string.agents_tasks_kernel_needs_form,
            CoreTaskNeedsKind.Terminal to R.string.agents_tasks_kernel_needs_terminal,
        )
        for ((kind, expectedRes) in expectedByKind) {
            val row = summary("t-${kind.raw}", "Task", CoreTaskPhase.NeedsYou).copy(needs = CoreTaskNeeds(kind = kind))
            assertEquals(UiText.Res(expectedRes), TasksKernelFormat.statusText(row))
        }

        val missingNeeds = summary("t-missing", "Task", CoreTaskPhase.NeedsYou)
        assertEquals(UiText.Res(R.string.agents_tasks_kernel_phase_needs_you), TasksKernelFormat.statusText(missingNeeds))

        val unknownKind = summary("t-unknown", "Task", CoreTaskPhase.NeedsYou)
            .copy(needs = CoreTaskNeeds(kind = CoreTaskNeedsKind.Unknown("future_kind")))
        assertEquals(UiText.Res(R.string.agents_tasks_kernel_phase_needs_you), TasksKernelFormat.statusText(unknownKind))

        val otherPhase = summary("t-working", "Task", CoreTaskPhase.Working)
            .copy(needs = CoreTaskNeeds(kind = CoreTaskNeedsKind.Plan))
        assertEquals(UiText.Res(R.string.agents_tasks_kernel_phase_working), TasksKernelFormat.statusText(otherPhase))
    }

    @Test
    fun scopeLabelPrefersDirectionAndFallsBackToProject() {
        val both = summary("t-1", "Task").copy(effectiveDirectionName = "  Core Platform  ", project = "api")
        assertEquals("Core Platform", TasksKernelFormat.scopeLabel(both))

        val projectOnly = summary("t-2", "Task").copy(effectiveDirectionName = "   ", project = "  android-app  ")
        assertEquals("android-app", TasksKernelFormat.scopeLabel(projectOnly))

        val legacy = summary("t-3", "Task")
        assertNull(TasksKernelFormat.scopeLabel(legacy))

        val blanks = summary("t-4", "Task").copy(effectiveDirectionName = "", project = "   ")
        assertNull(TasksKernelFormat.scopeLabel(blanks))
    }

    @Test
    fun activityTimestampPrefersPhaseTimestampAndFallsBackToUpdatedAt() {
        val updated = "2026-12-09T10:00:00Z"

        assertEquals(
            "2026-12-09T09:30:00Z",
            TasksKernelFormat.activityTimestamp(
                summary("c-1", "Cancelled", CoreTaskPhase.Cancelled).copy(
                    cancelledAt = "2026-12-09T09:30:00Z",
                    doneAt = "2026-12-09T09:00:00Z",
                ),
            ),
        )
        assertEquals(
            "2026-12-09T09:00:00Z",
            TasksKernelFormat.activityTimestamp(
                summary("c-2", "Cancelled", CoreTaskPhase.Cancelled).copy(doneAt = "2026-12-09T09:00:00Z"),
            ),
        )
        assertEquals(
            updated,
            TasksKernelFormat.activityTimestamp(summary("c-3", "Cancelled", CoreTaskPhase.Cancelled)),
        )
        assertEquals(
            "2026-12-09T08:45:00Z",
            TasksKernelFormat.activityTimestamp(
                summary("d-1", "Done", CoreTaskPhase.Done).copy(doneAt = "2026-12-09T08:45:00Z"),
            ),
        )
        assertEquals(
            updated,
            TasksKernelFormat.activityTimestamp(summary("d-2", "Done", CoreTaskPhase.Done)),
        )
        assertEquals(
            "2026-12-09T08:30:00Z",
            TasksKernelFormat.activityTimestamp(
                summary("n-1", "Needs you", CoreTaskPhase.NeedsYou).copy(
                    needs = CoreTaskNeeds(kind = CoreTaskNeedsKind.Plan, since = "2026-12-09T08:30:00Z"),
                ),
            ),
        )
        assertEquals(
            updated,
            TasksKernelFormat.activityTimestamp(summary("n-2", "Needs you", CoreTaskPhase.NeedsYou)),
        )
        assertEquals(
            "2026-12-09T08:15:00Z",
            TasksKernelFormat.activityTimestamp(
                summary("w-1", "Working", CoreTaskPhase.Working).copy(
                    working = CoreTaskWorking(reason = CoreTaskWorkingReason.Starting, since = "2026-12-09T08:15:00Z"),
                ),
            ),
        )
        assertEquals(
            updated,
            TasksKernelFormat.activityTimestamp(summary("w-2", "Working", CoreTaskPhase.Working)),
        )
        assertEquals(
            "2026-12-09T08:00:00Z",
            TasksKernelFormat.activityTimestamp(
                summary("i-1", "Idle", CoreTaskPhase.Idle).copy(
                    idle = CoreTaskIdle(reason = CoreTaskIdleReason.Stopped, since = "2026-12-09T08:00:00Z"),
                ),
            ),
        )
        assertEquals(
            updated,
            TasksKernelFormat.activityTimestamp(summary("i-2", "Idle", CoreTaskPhase.Idle)),
        )
        assertEquals(
            updated,
            TasksKernelFormat.activityTimestamp(summary("wait-1", "Waiting", CoreTaskPhase.Waiting)),
        )
        assertEquals(
            updated,
            TasksKernelFormat.activityTimestamp(summary("rev-1", "Review", CoreTaskPhase.PendingReview)),
        )
    }
}
