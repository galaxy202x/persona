package persona.feature.assistant.overview

import java.time.ZonedDateTime
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.runBlocking
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.*
import persona.core.contracts.api.PersonalTodoCalendar
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledRunPhase
import persona.core.contracts.api.ScheduledTask
import persona.core.contracts.generated.TodoID

class MorningDataTest {
    private val now = ZonedDateTime.parse("2026-12-22T09:30:00+08:00")

    @Test fun offlineAndStaleMetricsAreNotCurrentAndComputersAreWeightedByCoresAndBytes() {
        val machines = listOf(Machine("a", online = true), Machine("b", online = true), Machine("c"), Machine("d", online = true))
        fun reading(id: String, cores: Int, cpu: Double, used: Long, total: Long, age: Long = 0) =
            MachineMetrics(id, online = true, system = MachineSystem(cores = cores),
                latest = MetricSample(now.toEpochSecond() - age, cpu, memUsed = used, memTotal = total))
        val dashboard = MetricsDashboard(listOf(
            reading("a", 4, 80.0, 20, 40), reading("b", 12, 40.0, 40, 160),
            reading("c", 8, 100.0, 10, 10), reading("d", 8, 100.0, 10, 10, 31),
        ))
        assertEquals(ComputerSummary(3, 4, 50.0, 30.0, machines[2]), computerSummary(machines, dashboard, now.toInstant()))
        assertNull(computerSummary(machines, null, now.toInstant()).cpu)
    }

    @Test fun agendaUsesTheDayBoundaryAndThePersonalCalendarOwnsAnOverlappingItem() {
        val meetings = todayMeetings(listOf(
            FeedItem("m", kind = "today", body = JsonCodec.parseToJsonElement("""
                {"date":"2026-12-22","meetings":[{"title":"Review","start":"2026-12-22T01:00:00Z","end":"2026-12-22T02:00:00Z"}]}
            """.trimIndent())),
        ), now.toLocalDate())
        val entries = todayAgenda(now, meetings, listOf(
            Todo(id = "a", title = "Mirror", dueDate = "2026-12-22"),
            Todo(id = "b", title = "Tomorrow", dueAt = "2026-12-22T16:00:00Z"),
            Todo(id = "c", title = "Report", dueAt = "2026-12-22T15:59:00Z"),
            Todo(id = "d", title = "Finished", dueDate = "2026-12-22", doneAt = "2026-12-22T01:00:00Z"),
        ), PersonalTodoCalendar("UTC", listOf(
            PersonalTodoCalendar.Entry(TodoID("a"), "Call", "2026-12-22", allDay = true, done = false, reminding = false),
        )), listOf(
            ScheduledTask("one", "Weather", enabled = true, nextRuns = listOf(
                "2026-12-22T08:00:00Z", "2026-12-22T09:00:00Z", "2026-12-22T09:00:00Z",
            ), skipNextAt = "2026-12-22T08:00:00Z"),
            ScheduledTask("off", "Disabled", nextRun = "2026-12-22T14:00:00Z"),
        ), listOf(Run(refId = "one", at = "2026-12-21T23:00:00Z", phase = "failed", machineId = "desk", sessionId = "chat")))
        assertEquals(listOf("Call", "Weather", "Review", "Weather", "Report"), entries.map { it.title })
        assertEquals(AgendaKind.Personal, entries.first().kind)
        assertEquals(ScheduledRunPhase.Failed, entries[1].phase)
        assertEquals(SessionKey("desk", "chat"), entries[1].chat)
        assertTrue(entries[2].ongoing(now.toInstant()))
    }

    @Test fun failedRefreshKeepsGoodDataAndCancellationIsNotAFailure() = runBlocking {
        val read = MorningRead<Int>()
        read.load { 2 }
        read.load { error("offline") }
        assertTrue(read.failed)
        assertEquals(2, read.value)
        read.load { 0 }
        assertFalse(read.failed)
        try {
            read.load { throw CancellationException() }
            fail("Cancellation must propagate")
        } catch (_: CancellationException) {
            assertFalse(read.failed)
            assertEquals(0, read.value)
        }
    }
}
