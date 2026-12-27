package persona.module.knowledge.recording

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.ServerEvent
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.KnowledgeConnection
import persona.core.contracts.api.KnowledgeHit
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.KnowledgeList
import persona.core.contracts.api.KnowledgeRepository
import persona.core.contracts.generated.MeetingBooking
import persona.core.contracts.generated.MeetingBookingID
import persona.core.contracts.generated.MeetingBookingRepeat
import persona.core.contracts.generated.MeetingBookingRequest
import persona.core.contracts.generated.MeetingBookings
import persona.core.contracts.generated.MeetingCalendarAccess
import persona.core.contracts.generated.MeetingCalendarGrant
import persona.core.contracts.generated.MeetingEventID
import persona.core.contracts.generated.MeetingJoin
import persona.core.contracts.generated.MeetingJoinID
import persona.core.contracts.generated.MeetingJoinRequest
import persona.core.contracts.generated.MeetingJoinState
import persona.core.contracts.generated.MeetingOccurrence
import persona.core.contracts.generated.MeetingProviderID
import persona.core.contracts.generated.MeetingProviderStatus
import persona.core.contracts.generated.MeetingsUpcoming
import java.io.IOException
import java.time.Instant
import kotlin.random.Random

/**
 * Deterministic bounded model/property verification for the bookings generation fence (#33038, REVIEW "New-FSM
 * anti-rot"). Each seed drives the real [MeetingsViewModel] through a random interleaving of delayed/out-of-order
 * `meetingsBookings()` reads, successful and failed cancels, and concurrent skip/book/refresh writes, then checks the
 * same invariants the web `bookingsGen` fence guarantees:
 *
 *  1. the generation never decreases;
 *  2. an older read can never resurrect a booking a newer cancel removed;
 *  3. a failed read never replaces the shown list; a stale read changes nothing (error lock included);
 *  4. a cancel failure keeps the list/lock consistent and releases its busy key.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class MeetingsBookingFencingTest {

    private val dispatcher = StandardTestDispatcher()

    @Before fun setUp() = Dispatchers.setMain(dispatcher)
    @After fun tearDown() = Dispatchers.resetMain()

    private val genField = MeetingsViewModel::class.java.getDeclaredField("bookingsGen").apply { isAccessible = true }

    private fun gen(vm: MeetingsViewModel): Long = genField.get(vm) as Long

    private fun booking(id: String, repeat: MeetingBookingRepeat = MeetingBookingRepeat.Series) = MeetingBooking(
        id = MeetingBookingID(id),
        provider = MeetingProviderID("feishu"),
        repeat = repeat,
        source = persona.core.contracts.generated.MeetingBookingSource.Owner,
        createdAt = Instant.now().toString(),
    )

    private fun occurrence(id: String) = MeetingOccurrence(
        provider = MeetingProviderID("feishu"),
        eventId = MeetingEventID(id),
        title = "Weekly sync",
        start = Instant.now().plusSeconds(3600).toString(),
        end = Instant.now().plusSeconds(5400).toString(),
        inProgress = false,
        repeating = false,
    )

    private fun settle(vm: MeetingsViewModel) {
        // Two passes let a successful write launch its follow-up refresh and register the in-flight read.
        dispatcher.scheduler.runCurrent()
        dispatcher.scheduler.runCurrent()
    }

    private class ReadCall(
        val snapshot: List<MeetingBooking>,
        val startGen: Long,
        val deferred: CompletableDeferred<MeetingBookings>,
    )

    private class CancelCall(
        val id: MeetingBookingID,
        val repeat: MeetingBookingRepeat,
        val deferred: CompletableDeferred<MeetingBookings>,
    )

    private class WriteCall(val deferred: CompletableDeferred<MeetingBooking>)

    private class FencingHub(initial: List<MeetingBooking>) : KnowledgeRepository {
        var books: MutableList<MeetingBooking> = initial.toMutableList()
        val reads = mutableListOf<ReadCall>()
        val cancels = mutableListOf<CancelCall>()
        val skips = mutableListOf<WriteCall>()
        val bookCalls = mutableListOf<WriteCall>()
        var genProvider: () -> Long = { 0L }

        override val scope = HubScope("hub-1", "gen-1")

        override suspend fun list(kind: KnowledgeKind, tag: String?) = KnowledgeList()
        override suspend fun detail(kind: KnowledgeKind, id: String): Nothing =
            throw IOException("unexpected detail")
        override suspend fun search(query: String): List<KnowledgeHit> = emptyList()

        override suspend fun meetingsUpcoming(days: Int, from: String?): MeetingsUpcoming = MeetingsUpcoming(
            providers = listOf(MeetingProviderStatus(MeetingProviderID("feishu"), MeetingCalendarAccess.Ready)),
            events = emptyList(),
            until = Instant.now().plusSeconds(14L * 86400).toString(),
        )

        override suspend fun meetingsCalendarGrant(provider: MeetingProviderID): MeetingCalendarGrant =
            MeetingCalendarGrant("https://example.com/grant")

        override suspend fun meetingsJoin(request: MeetingJoinRequest): MeetingJoin =
            MeetingJoin(provider = MeetingProviderID("feishu"), state = MeetingJoinState.Joined)

        override suspend fun meetingsJoinStatus(id: MeetingJoinID): MeetingJoin =
            MeetingJoin(provider = MeetingProviderID("feishu"), joinId = id, state = MeetingJoinState.Waiting)

        override suspend fun meetingsBookings(): MeetingBookings {
            val call = ReadCall(books.toList(), genProvider(), CompletableDeferred())
            reads += call
            return call.deferred.await()
        }

        override suspend fun meetingsBook(request: MeetingBookingRequest): MeetingBooking {
            val call = WriteCall(CompletableDeferred())
            bookCalls += call
            return call.deferred.await()
        }

        override suspend fun meetingsSkipBooking(id: MeetingBookingID, eventId: MeetingEventID?): MeetingBooking {
            val call = WriteCall(CompletableDeferred())
            skips += call
            return call.deferred.await()
        }

        override suspend fun meetingsCancelBooking(
            id: MeetingBookingID,
            repeat: MeetingBookingRepeat,
        ): MeetingBookings {
            val call = CancelCall(id, repeat, CompletableDeferred())
            cancels += call
            return call.deferred.await()
        }

        fun succeedCancel(call: CancelCall) {
            books.removeAll { it.id == call.id }
            call.deferred.complete(MeetingBookings(books.toList()))
        }

        fun failCancel(call: CancelCall, code: String? = "unavailable", status: Int = 500) {
            // A coded body gives the refusal words the ViewModel surfaces; not_found/booking_changed match by code.
            val body = if (code == "not_found" || code == "booking_changed") {
                null
            } else {
                """{"error":"Service is busy","code":"$code"}"""
            }
            if (code == "not_found") books.removeAll { it.id == call.id }
            call.deferred.completeExceptionally(FencingHubException(status, code, body))
        }

        fun succeedWrite(call: WriteCall, id: MeetingBookingID = MeetingBookingID("b-new")) {
            call.deferred.complete(
                MeetingBooking(
                    id = id,
                    provider = MeetingProviderID("feishu"),
                    repeat = MeetingBookingRepeat.Series,
                    source = persona.core.contracts.generated.MeetingBookingSource.Owner,
                    createdAt = Instant.now().toString(),
                ),
            )
        }

        fun completeRead(call: ReadCall, fail: Boolean = false) {
            if (fail) call.deferred.completeExceptionally(IOException("HTTP 503"))
            else call.deferred.complete(MeetingBookings(call.snapshot))
        }

        fun pendingReads() = reads.filter { !it.deferred.isCompleted }
        fun pendingCancels() = cancels.filter { !it.deferred.isCompleted }
        fun pendingWrites() = (skips + bookCalls).filter { !it.deferred.isCompleted }
    }

    private class FencingHubException(
        override val status: Int?,
        override val code: String?,
        override val rawBody: String?,
    ) : IOException("HTTP $status $code"), HubCodedFailure

    private fun connection(repo: KnowledgeRepository) = object : KnowledgeConnection {
        override val current = MutableStateFlow(repo)
        override val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
    }

    private fun startVm(hub: FencingHub): MeetingsViewModel {
        val vm = MeetingsViewModel(connection(hub))
        hub.genProvider = { gen(vm) }
        vm.setFeatureEnabled(true)
        vm.setMeetingsVisible(true)
        settle(vm)
        // Settle the initial load with the canonical list.
        hub.pendingReads().single().also { hub.completeRead(it) }
        settle(vm)
        return vm
    }

    private fun ids(vm: MeetingsViewModel): List<String> = vm.state.value.bookings.map { it.id.raw }

    @Test fun seededRandomInterleavingsPreserveGenerationAndFenceInvariants() = runTest(dispatcher) {
        val initial = listOf(booking("b-1"), booking("b-2"), booking("b-3"))
        val seeds = 80
        val steps = 36
        for (seed in 0 until seeds) {
            val rng = Random(seed.toLong())
            val hub = FencingHub(initial)
            val vm = startVm(hub)
            val cancelled = mutableSetOf<String>()
            var lastGen = gen(vm)

            fun assertInvariants() {
                val g = gen(vm)
                assertTrue("seed=$seed generation decreased $lastGen -> $g", g >= lastGen)
                lastGen = g
                for (id in cancelled) {
                    assertTrue(
                        "seed=$seed cancelled $id resurrected: ${ids(vm)}",
                        id !in ids(vm),
                    )
                }
            }

            try {
                // Force the decisive race in every seed: a delayed read is started, then the first booking is
                // cancelled and answered, then the old read answers out of order.
                val read = hub.pendingReads().singleOrNull() ?: run {
                    vm.loadBookings(); settle(vm); hub.reads.last()
                }
                val target = vm.state.value.bookings.first()
                vm.cancelBooking(target, target.repeat)
                settle(vm)
                val cancel = hub.cancels.last()
                hub.succeedCancel(cancel)
                cancelled += target.id.raw
                settle(vm)
                hub.completeRead(read)
                settle(vm)
                assertInvariants()

                repeat(steps) {
                    val reads = hub.pendingReads()
                    val cancels = hub.pendingCancels()
                    val writes = hub.pendingWrites()
                    val pending = reads.size + cancels.size + writes.size

                    if (pending == 0 || rng.nextInt(100) < 45) {
                        // Drive one new operation that the current lock/busy state allows.
                        val state = vm.state.value
                        val cancelable = state.bookings.filter {
                            !state.isBusy("cancel:${it.id.raw}") && !state.bookingsFailed
                        }
                        val skippable = state.bookings.filter {
                            !state.isBusy("skip:${it.id.raw}")
                        }
                        val choices = mutableListOf("refresh")
                        if (cancelable.isNotEmpty()) choices += "cancel"
                        if (skippable.isNotEmpty()) choices += "skip"
                        val bookKey = "book:feishu:ev-prop-$seed-$it"
                        if (!state.isBusy(bookKey)) choices += "book"
                        when (choices[rng.nextInt(choices.size)]) {
                            "refresh" -> {
                                vm.loadBookings(); settle(vm)
                            }
                            "cancel" -> {
                                val b = cancelable[rng.nextInt(cancelable.size)]
                                vm.cancelBooking(b, b.repeat); settle(vm)
                            }
                            "skip" -> {
                                val b = skippable[rng.nextInt(skippable.size)]
                                vm.skipBooking(b); settle(vm)
                            }
                            "book" -> {
                                vm.bookEvent(occurrence("ev-prop-$seed-$it"), MeetingBookingRepeat.Series)
                                settle(vm)
                            }
                        }
                    } else {
                        // Complete one in-flight call, choosing its outcome from a non-empty category.
                        val categories = buildList {
                            if (reads.isNotEmpty()) add(0)
                            if (cancels.isNotEmpty()) add(1)
                            if (writes.isNotEmpty()) add(2)
                        }
                        when (categories[rng.nextInt(categories.size)]) {
                            0 -> {
                                val call = reads[rng.nextInt(reads.size)]
                                val before = ids(vm)
                                val failedBefore = vm.state.value.bookingsFailed
                                val stale = call.startGen != gen(vm)
                                val fail = rng.nextInt(100) < 30
                                hub.completeRead(call, fail = fail)
                                settle(vm)
                                if (stale) {
                                    assertEquals("seed=$seed stale read changed list", before, ids(vm))
                                    assertEquals(
                                        "seed=$seed stale read changed lock",
                                        failedBefore,
                                        vm.state.value.bookingsFailed,
                                    )
                                } else if (fail) {
                                    assertEquals("seed=$seed failed read replaced list", before, ids(vm))
                                    assertTrue(vm.state.value.bookingsFailed)
                                } else {
                                    assertEquals(call.snapshot.map { it.id.raw }, ids(vm))
                                    assertFalse(vm.state.value.bookingsFailed)
                                }
                            }
                            1 -> {
                                val call = cancels[rng.nextInt(cancels.size)]
                                val before = ids(vm)
                                val outcome = rng.nextInt(100)
                                when {
                                    outcome < 60 -> {
                                        hub.succeedCancel(call)
                                        cancelled += call.id.raw
                                    }
                                    outcome < 78 -> {
                                        hub.failCancel(call, code = "not_found", status = 404)
                                        cancelled += call.id.raw
                                    }
                                    outcome < 90 -> hub.failCancel(call, code = "booking_changed", status = 409)
                                    else -> hub.failCancel(call)
                                }
                                settle(vm)
                                // Every cancel outcome releases its own busy key.
                                assertFalse(vm.state.value.isBusy("cancel:${call.id.raw}"))
                                if (outcome >= 90) {
                                    // Generic failure: list and lock are untouched, an error is surfaced.
                                    assertEquals(before, ids(vm))
                                    assertTrue(vm.state.value.actionError != null)
                                }
                            }
                            2 -> {
                                val call = writes[rng.nextInt(writes.size)]
                                hub.succeedWrite(call)
                                settle(vm)
                            }
                        }
                    }
                    assertInvariants()
                }

                // Drain in-flight writes/reads iteratively (a completed write spawns a refresh), then reconcile
                // with one fresh current read whose snapshot is the hub's authoritative list.
                repeat(12) {
                    hub.pendingWrites().forEach { hub.succeedWrite(it) }
                    hub.pendingCancels().forEach { hub.succeedCancel(it) }
                    hub.pendingReads().forEach { hub.completeRead(it) }
                    settle(vm)
                    if (hub.pendingWrites().isEmpty() && hub.pendingCancels().isEmpty()) return@repeat
                }
                vm.loadBookings()
                settle(vm)
                hub.reads.last().let { hub.completeRead(it) }
                settle(vm)
                assertEquals(hub.books.map { it.id.raw }, ids(vm))
                assertFalse(vm.state.value.bookingsFailed)
                assertTrue(vm.state.value.busy.isEmpty())
                assertInvariants()
            } finally {
                vm.closeForTest()
            }
        }
    }

    @Test fun staleFailedReadAfterCancelDoesNotAcquireFailureLock() = runTest(dispatcher) {
        val hub = FencingHub(listOf(booking("b-1"), booking("b-2")))
        val vm = startVm(hub)
        try {
            vm.loadBookings(); settle(vm)
            val staleRead = hub.reads.last()

            vm.cancelBooking(vm.state.value.bookings.first(), MeetingBookingRepeat.Series); settle(vm)
            val cancel = hub.cancels.last()
            hub.succeedCancel(cancel); settle(vm)
            assertEquals(listOf("b-2"), ids(vm))

            // The old read fails after the cancel generation moved on; it must not set the failure lock.
            hub.completeRead(staleRead, fail = true); settle(vm)
            assertEquals(listOf("b-2"), ids(vm))
            assertFalse(vm.state.value.bookingsFailed)
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun cancelWhileRefreshFailedIsRejectedWithoutHubCallAndClearedByRetry() = runTest(dispatcher) {
        val hub = FencingHub(listOf(booking("b-1")))
        val vm = startVm(hub)
        try {
            vm.loadBookings(); settle(vm)
            hub.completeRead(hub.reads.last(), fail = true); settle(vm)
            assertTrue(vm.state.value.bookingsFailed)
            val cancelsBefore = hub.cancels.size

            // The stale list lock is authoritative in the ViewModel as well as the UI.
            vm.cancelBooking(vm.state.value.bookings.single(), MeetingBookingRepeat.Series)
            settle(vm)
            assertEquals(cancelsBefore, hub.cancels.size)
            assertTrue(vm.state.value.busy.isEmpty())
            assertTrue(vm.state.value.bookingsFailed)
            assertEquals(listOf("b-1"), ids(vm))

            // A successful retry clears the lock and unlocks cancel.
            vm.loadBookings(); settle(vm)
            hub.completeRead(hub.reads.last()); settle(vm)
            assertFalse(vm.state.value.bookingsFailed)

            vm.cancelBooking(vm.state.value.bookings.single(), MeetingBookingRepeat.Series); settle(vm)
            assertEquals(1, hub.cancels.size)
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun genericCancelFailureKeepsListAndDoesNotToggleLock() = runTest(dispatcher) {
        val hub = FencingHub(listOf(booking("b-1"), booking("b-2")))
        val vm = startVm(hub)
        try {
            vm.cancelBooking(vm.state.value.bookings.first(), MeetingBookingRepeat.Series); settle(vm)
            val cancel = hub.cancels.last()
            hub.failCancel(cancel); settle(vm)

            assertEquals(listOf("b-1", "b-2"), ids(vm))
            assertFalse(vm.state.value.bookingsFailed)
            assertTrue(vm.state.value.actionError != null)
            assertTrue(vm.state.value.busy.isEmpty())
            assertFalse(vm.state.value.isBusy("cancel:b-1"))
        } finally {
            vm.closeForTest()
        }
    }
}
