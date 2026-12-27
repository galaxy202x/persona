package persona.module.knowledge.recording

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.ServerEvent
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.KnowledgeConnection
import persona.core.contracts.api.KnowledgeKind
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
import persona.core.contracts.generated.MeetingJoinAction
import persona.core.contracts.generated.MeetingJoinID
import persona.core.contracts.generated.MeetingJoinRequest
import persona.core.contracts.generated.MeetingJoinState
import persona.core.contracts.generated.MeetingOccurrence
import persona.core.contracts.generated.MeetingProviderID
import persona.core.contracts.generated.MeetingProviderStatus
import persona.core.contracts.generated.MeetingsUpcoming
import java.io.IOException
import java.time.Instant

@OptIn(ExperimentalCoroutinesApi::class)
class MeetingsViewModelTest {

    private val dispatcher = StandardTestDispatcher()

    @Before fun setUp() = Dispatchers.setMain(dispatcher)
    @After fun tearDown() = Dispatchers.resetMain()

    private fun instant(minutesFromNow: Long): String =
        Instant.now().plusSeconds(minutesFromNow * 60).toString()

    private fun event(
        id: String = "ev-1",
        startInMinutes: Long = 120,
        endInMinutes: Long = startInMinutes + 30,
        inProgress: Boolean = false,
        repeating: Boolean = false,
        bookingId: String? = null,
    ) = MeetingOccurrence(
        provider = MeetingProviderID("feishu"),
        eventId = MeetingEventID(id),
        title = "Weekly sync",
        start = instant(startInMinutes),
        end = instant(endInMinutes),
        inProgress = inProgress,
        repeating = repeating,
        bookingId = bookingId?.let { MeetingBookingID(it) },
    )

    @Test fun helpersDecideJoinWindowAndGroupByDay() {
        val now = Instant.now().toEpochMilli()
        assertTrue(isMeetingJoinNow(event(startInMinutes = -2, endInMinutes = 40, inProgress = true), now))
        assertTrue(isMeetingJoinNow(event(startInMinutes = 3), now))
        assertFalse(isMeetingJoinNow(event(startInMinutes = 30), now))
        assertFalse(isMeetingJoinNow(event(startInMinutes = -120, endInMinutes = -60), now))

        val groups = groupMeetingsByDay(listOf(event(startInMinutes = 120)), now)
        assertEquals(1, groups.size)
    }

    @Test fun disabledFeatureMakesNoCalls() = runTest(dispatcher) {
        val repo = FakeMeetingsRepository()
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo))
        try {
            vm.setFeatureEnabled(false)
            vm.setMeetingsVisible(true)
            runCurrent()
            assertEquals(0, repo.upcomingCalls)
            assertEquals(0, repo.bookingsCalls)
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun enabledLoadsUpcomingAndBookings() = runTest(dispatcher) {
        val repo = FakeMeetingsRepository()
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo))
        try {
            vm.setFeatureEnabled(true)
            vm.setMeetingsVisible(true)
            runCurrent()
            assertEquals(1, repo.upcomingCalls)
            assertEquals(1, repo.bookingsCalls)
            assertTrue(vm.state.value.upcoming is MeetingsUpcomingState.Ready)
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun joinNowWaitingPollsEvery15sThenJoinedOpensRecording() = runTest(dispatcher) {
        val repo = FakeMeetingsRepository().apply {
            joinAnswer = {
                MeetingJoin(
                    provider = MeetingProviderID("feishu"),
                    joinId = MeetingJoinID("j-1"),
                    state = MeetingJoinState.Waiting,
                    message = "not started",
                    giveUpAt = instant(300),
                )
            }
            pollAnswers += MeetingJoin(
                provider = MeetingProviderID("feishu"),
                joinId = MeetingJoinID("j-1"),
                state = MeetingJoinState.Waiting,
            )
            pollAnswers += MeetingJoin(
                provider = MeetingProviderID("feishu"),
                joinId = MeetingJoinID("j-1"),
                state = MeetingJoinState.Joined,
                recordingId = persona.core.contracts.generated.MeetingRecordingID("r-1"),
            )
        }
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo), waitingPollMillis = 15_000L)
        val opened = mutableListOf<String>()
        val collectJob = launch { vm.openRecordingEvents.collect { opened += it } }
        try {
            vm.setFeatureEnabled(true)
            vm.setMeetingsVisible(true)
            runCurrent()

            vm.joinEvent(event(inProgress = true, startInMinutes = -1, endInMinutes = 30))
            runCurrent()
            assertEquals(MeetingsJoinPhase.Waiting, vm.state.value.join?.phase)
            assertEquals(1, repo.joinCalls.size)
            assertNull(vm.state.value.join?.request?.passcode)

            advanceTimeBy(15_000L); runCurrent()
            assertEquals(1, repo.pollCalls.size)
            assertEquals(MeetingsJoinPhase.Waiting, vm.state.value.join?.phase)

            advanceTimeBy(15_000L); runCurrent()
            assertEquals(2, repo.pollCalls.size)
            assertEquals(MeetingsJoinPhase.Joined, vm.state.value.join?.phase)
            assertEquals(listOf("r-1"), opened)

            // Leaving clears the card and stops polling.
            vm.leaveJoin(); runCurrent()
            assertNull(vm.state.value.join)
            val pollsAfterLeave = repo.pollCalls.size
            advanceTimeBy(60_000L); runCurrent()
            assertEquals(pollsAfterLeave, repo.pollCalls.size)
        } finally {
            collectJob.cancel()
            vm.closeForTest()
        }
    }

    @Test fun hiddenTabStopsWaitingPolling() = runTest(dispatcher) {
        val repo = FakeMeetingsRepository().apply {
            joinAnswer = {
                MeetingJoin(
                    provider = MeetingProviderID("feishu"),
                    joinId = MeetingJoinID("j-2"),
                    state = MeetingJoinState.Waiting,
                )
            }
            pollAnswer = {
                MeetingJoin(provider = MeetingProviderID("feishu"), joinId = MeetingJoinID("j-2"), state = MeetingJoinState.Waiting)
            }
        }
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo), waitingPollMillis = 15_000L)
        try {
            vm.setFeatureEnabled(true)
            vm.setMeetingsVisible(true)
            runCurrent()
            vm.joinEvent(event())
            runCurrent()
            vm.setMeetingsVisible(false)
            advanceTimeBy(60_000L); runCurrent()
            assertEquals(0, repo.pollCalls.size)
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun failedPasscodeShowsFieldAndRetrySendsPasscodeWithoutRetainingIt() = runTest(dispatcher) {
        val repo = FakeMeetingsRepository().apply {
            joinAnswer = {
                MeetingJoin(
                    provider = MeetingProviderID("feishu"),
                    state = MeetingJoinState.Failed,
                    message = "needs password",
                    retryable = true,
                    action = MeetingJoinAction.Passcode,
                )
            }
        }
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo))
        try {
            vm.setFeatureEnabled(true); vm.setMeetingsVisible(true); runCurrent()
            vm.updatePasteInput("123 456 789")
            vm.joinPasted()
            runCurrent()
            val card = vm.state.value.join
            assertEquals(MeetingsJoinPhase.Failed, card?.phase)
            assertEquals(MeetingJoinAction.Passcode, card?.action)
            assertTrue(card?.retryable == true)

            vm.updateJoinPasscode("2468")
            vm.retryJoin()
            runCurrent()
            assertEquals("2468", repo.joinCalls.last().passcode)
            assertNull(vm.state.value.join?.request?.passcode)
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun forbiddenOffAndBare404HideEntry() = runTest(dispatcher) {
        fun hidden(status: Int, code: String?, body: String?): Boolean {
            val repo = FakeMeetingsRepository().apply {
                upcomingFailure = MeetingsFakeHubException(status, code, body)
            }
            val vm = MeetingsViewModel(MeetingsFakeConnection(repo))
            return try {
                vm.setFeatureEnabled(true); vm.setMeetingsVisible(true); runCurrent()
                vm.state.value.hiddenByHub
            } finally {
                vm.closeForTest()
            }
        }
        assertTrue(hidden(403, "forbidden", """{"error":"no device","code":"forbidden"}"""))
        assertTrue(hidden(409, "meetings_off", """{"error":"off","code":"meetings_off"}"""))
        assertTrue(hidden(404, null, "not found"))
    }

    @Test fun calendarGrantStartsOnceAndOpensLinkThenPolls() = runTest(dispatcher) {
        var now = 1_000L
        val repo = FakeMeetingsRepository().apply {
            upcomingAnswers += MeetingsUpcoming(
                providers = listOf(
                    MeetingProviderStatus(MeetingProviderID("feishu"), MeetingCalendarAccess.NeedsGrant),
                ),
                events = emptyList(),
                until = Instant.now().plusSeconds(14L * 86400).toString(),
            )
            grantAnswer = { MeetingCalendarGrant("https://accounts.example.com/device") }
        }
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo), nowMillis = { now }, grantPollMillis = 5_000L)
        val opened = mutableListOf<String>()
        try {
            vm.setFeatureEnabled(true); vm.setMeetingsVisible(true); runCurrent()
            vm.requestGrant(MeetingProviderID("feishu")) { opened += it }
            runCurrent()
            assertEquals(1, repo.grantCalls)
            assertEquals(listOf("https://accounts.example.com/device"), opened)
            val status = (vm.state.value.upcoming as MeetingsUpcomingState.Ready).providers.single()
            assertTrue(status.grantPending == true)

            // Pending: opening again reuses the link, no second POST.
            vm.openGrantLink(MeetingProviderID("feishu")) { opened += it }
            runCurrent()
            assertEquals(1, repo.grantCalls)
            assertEquals(2, opened.size)
        } finally {
            vm.closeForTest()
        }
    }

    private fun manualBody(
        redirect: String? = "https://hub.example/lark-oauth",
        console: String? = "https://console.example",
        authorize: String? = "https://auth.example?state=one-time",
    ): String {
        val parts = mutableListOf(
            "\"error\":\"Add the callback URL\"",
            "\"code\":\"calendar_grant_unavailable\"",
            "\"manual\":true",
        )
        redirect?.let { parts += "\"redirect_uri\":\"$it\"" }
        console?.let { parts += "\"console_url\":\"$it\"" }
        authorize?.let { parts += "\"authorize_url\":\"$it\"" }
        return "{" + parts.joinToString(",") + "}"
    }

    private fun needsGrantUpcoming(): MeetingsUpcoming = MeetingsUpcoming(
        providers = listOf(MeetingProviderStatus(MeetingProviderID("feishu"), MeetingCalendarAccess.NeedsGrant)),
        events = emptyList(),
        until = Instant.now().plusSeconds(14L * 86400).toString(),
    )

    @Test fun calendarGrantManualRefusalStoresStructuredGuidance() = runTest(dispatcher) {
        val repo = FakeMeetingsRepository().apply {
            upcomingAnswers += needsGrantUpcoming()
            grantAnswer = {
                throw MeetingsFakeHubException(
                    503,
                    "calendar_grant_unavailable",
                    manualBody(),
                )
            }
        }
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo))
        try {
            vm.setFeatureEnabled(true); vm.setMeetingsVisible(true); runCurrent()
            vm.requestGrant(MeetingProviderID("feishu")) { }
            runCurrent()
            val grant = vm.state.value.manualGrants["feishu"]
            assertNotNull(grant)
            assertEquals("https://hub.example/lark-oauth", grant!!.redirectUri)
            assertEquals("https://console.example", grant.consoleUrl)
            assertEquals("https://auth.example?state=one-time", grant.authorizeUrl)
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun manualGuidanceWithoutRedirectHidesCallbackAddress() = runTest(dispatcher) {
        val repo = FakeMeetingsRepository().apply {
            upcomingAnswers += needsGrantUpcoming()
            grantAnswer = {
                throw MeetingsFakeHubException(503, "calendar_grant_unavailable", manualBody(redirect = null))
            }
        }
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo))
        try {
            vm.setFeatureEnabled(true); vm.setMeetingsVisible(true); runCurrent()
            vm.requestGrant(MeetingProviderID("feishu")) { }
            runCurrent()
            val grant = vm.state.value.manualGrants["feishu"]
            assertNotNull(grant)
            assertNull(grant!!.redirectUri)
            assertFalse(grant.hasCallbackAddress)
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun oldHubUnavailableWithoutManualStillMarksProviderUnavailable() = runTest(dispatcher) {
        val repo = FakeMeetingsRepository().apply {
            upcomingAnswers += needsGrantUpcoming()
            grantAnswer = {
                throw MeetingsFakeHubException(
                    503,
                    "calendar_grant_unavailable",
                    """{"error":"not offered","code":"calendar_grant_unavailable"}""",
                )
            }
        }
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo))
        try {
            vm.setFeatureEnabled(true); vm.setMeetingsVisible(true); runCurrent()
            vm.requestGrant(MeetingProviderID("feishu")) { }
            runCurrent()
            assertTrue(vm.state.value.manualGrants.isEmpty())
            val status = (vm.state.value.upcoming as MeetingsUpcomingState.Ready).providers.single()
            assertEquals(MeetingCalendarAccess.Unavailable, status.calendar)
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun quietUpcomingKeepsManualUntilReadyOrGrantPending() = runTest(dispatcher) {
        val repo = FakeMeetingsRepository().apply {
            upcomingAnswers += needsGrantUpcoming()
            grantAnswer = { throw MeetingsFakeHubException(503, "calendar_grant_unavailable", manualBody()) }
        }
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo))
        try {
            vm.setFeatureEnabled(true); vm.setMeetingsVisible(true); runCurrent()
            vm.requestGrant(MeetingProviderID("feishu")) { }
            runCurrent()
            val original = vm.state.value.manualGrants.getValue("feishu")

            repo.upcomingAnswers += needsGrantUpcoming()
            vm.loadUpcoming(quiet = true); runCurrent()
            assertEquals(original.authorizeUrl, vm.state.value.manualGrants["feishu"]?.authorizeUrl)

            // Grant actually opened (grant_pending) -> manual card goes away.
            repo.upcomingAnswers += MeetingsUpcoming(
                providers = listOf(
                    MeetingProviderStatus(
                        MeetingProviderID("feishu"),
                        MeetingCalendarAccess.NeedsGrant,
                        grantPending = true,
                        grantLink = "https://accounts.example.com/device",
                    ),
                ),
                events = emptyList(),
                until = Instant.now().plusSeconds(14L * 86400).toString(),
            )
            vm.loadUpcoming(quiet = true); runCurrent()
            assertTrue(vm.state.value.manualGrants.isEmpty())

            // Re-open manual guidance, then Ready completes and clears it.
            repo.upcomingAnswers += needsGrantUpcoming()
            vm.loadUpcoming(quiet = true); runCurrent()
            vm.requestGrant(MeetingProviderID("feishu")) { }
            runCurrent()
            assertTrue(vm.state.value.manualGrants.containsKey("feishu"))
            repo.upcomingAnswers += MeetingsUpcoming(
                providers = listOf(MeetingProviderStatus(MeetingProviderID("feishu"), MeetingCalendarAccess.Ready)),
                events = emptyList(),
                until = Instant.now().plusSeconds(14L * 86400).toString(),
            )
            vm.loadUpcoming(quiet = true); runCurrent()
            assertTrue(vm.state.value.manualGrants.isEmpty())
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun failedManualRequestClearsAuthorizeUrlAndKeepsCardForNewLink() = runTest(dispatcher) {
        val repo = FakeMeetingsRepository().apply {
            upcomingAnswers += needsGrantUpcoming()
            grantAnswer = {
                if (grantCalls == 1) {
                    throw MeetingsFakeHubException(503, "calendar_grant_unavailable", manualBody())
                }
                throw IOException("exchange failed")
            }
        }
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo))
        try {
            vm.setFeatureEnabled(true); vm.setMeetingsVisible(true); runCurrent()
            vm.requestGrant(MeetingProviderID("feishu")) { }
            runCurrent()
            assertNotNull(vm.state.value.manualGrants["feishu"]?.authorizeUrl)

            vm.requestGrant(MeetingProviderID("feishu")) { }
            runCurrent()
            val grant = vm.state.value.manualGrants["feishu"]
            assertNotNull(grant)
            assertNull(grant!!.authorizeUrl)
            assertTrue("feishu" in vm.state.value.grantErrors)
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun expiredManualGuidanceIsPrunedOnUpcomingRefresh() = runTest(dispatcher) {
        var now = 1_000L
        val repo = FakeMeetingsRepository().apply {
            upcomingAnswers += needsGrantUpcoming()
            grantAnswer = { throw MeetingsFakeHubException(503, "calendar_grant_unavailable", manualBody()) }
        }
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo), nowMillis = { now })
        try {
            vm.setFeatureEnabled(true); vm.setMeetingsVisible(true); runCurrent()
            vm.requestGrant(MeetingProviderID("feishu")) { }
            runCurrent()
            assertTrue(vm.state.value.manualGrants.containsKey("feishu"))

            now += MANUAL_GRANT_TTL_MILLIS + 1
            repo.upcomingAnswers += needsGrantUpcoming()
            vm.loadUpcoming(quiet = true); runCurrent()
            assertTrue(vm.state.value.manualGrants.isEmpty())
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun continueManualGrantOpensAuthorizeAndPolls() = runTest(dispatcher) {
        val repo = FakeMeetingsRepository().apply {
            upcomingAnswers += needsGrantUpcoming()
            grantAnswer = { throw MeetingsFakeHubException(503, "calendar_grant_unavailable", manualBody()) }
        }
        val opened = mutableListOf<String>()
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo))
        try {
            vm.setFeatureEnabled(true); vm.setMeetingsVisible(true); runCurrent()
            vm.requestGrant(MeetingProviderID("feishu")) { }
            runCurrent()
            vm.continueManualGrant(MeetingProviderID("feishu")) { opened += it }
            runCurrent()
            assertEquals(listOf("https://auth.example?state=one-time"), opened)
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun bookSkipAndCancelSendRepeatAndRefresh() = runTest(dispatcher) {
        val repo = FakeMeetingsRepository().apply {
            bookingsAnswer = MeetingBookings(
                listOf(
                    MeetingBooking(
                        id = MeetingBookingID("b-1"),
                        provider = MeetingProviderID("feishu"),
                        repeat = MeetingBookingRepeat.Series,
                        source = persona.core.contracts.generated.MeetingBookingSource.Owner,
                        createdAt = Instant.now().toString(),
                    ),
                ),
            )
        }
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo))
        try {
            vm.setFeatureEnabled(true); vm.setMeetingsVisible(true); runCurrent()

            vm.bookEvent(event(repeating = true), MeetingBookingRepeat.Series)
            runCurrent()
            assertEquals(MeetingBookingRepeat.Series, repo.bookRequests.single().repeat)
            assertTrue(repo.bookingsCalls >= 2)

            val booking = repo.bookingsAnswer.bookings.single()
            vm.skipBooking(booking)
            runCurrent()
            assertEquals(listOf("b-1"), repo.skipCalls)

            vm.cancelBooking(booking, MeetingBookingRepeat.Series)
            runCurrent()
            assertEquals(MeetingBookingRepeat.Series, repo.cancelRepeats.single())
            assertEquals("b-1", repo.cancelIds.single().raw)
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun cancelBookingRejectsUnknownRepeatWithoutCallingHub() = runTest(dispatcher) {
        val repo = FakeMeetingsRepository()
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo))
        try {
            vm.setFeatureEnabled(true); vm.setMeetingsVisible(true); runCurrent()
            val booking = MeetingBooking(
                id = MeetingBookingID("b-unknown"),
                provider = MeetingProviderID("feishu"),
                repeat = MeetingBookingRepeat.Unknown("future"),
                source = persona.core.contracts.generated.MeetingBookingSource.Owner,
                createdAt = instant(0),
            )
            vm.cancelBooking(booking, MeetingBookingRepeat.Unknown("future"))
            runCurrent()
            assertEquals(0, repo.cancelIds.size)
            assertEquals(0, repo.cancelRepeats.size)
            assertTrue(vm.state.value.busy.isEmpty())
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun bookingsReadStartedBeforeCancelIsDroppedWhenCancelTakesTheList() = runTest(dispatcher) {
        val booking = MeetingBooking(
            id = MeetingBookingID("b-1"),
            provider = MeetingProviderID("feishu"),
            repeat = MeetingBookingRepeat.Once,
            source = persona.core.contracts.generated.MeetingBookingSource.Owner,
            createdAt = instant(0),
        )
        val repo = FakeMeetingsRepository().apply {
            bookingsAnswer = MeetingBookings(listOf(booking))
        }
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo))
        try {
            vm.setFeatureEnabled(true); vm.setMeetingsVisible(true); runCurrent()
            assertEquals(listOf("b-1"), vm.state.value.bookings.map { it.id.raw })

            // A refresh read is still in flight when the owner cancels the booking.
            val gate = CompletableDeferred<Unit>()
            repo.bookingsGate = gate
            vm.loadBookings()
            runCurrent()

            vm.cancelBooking(booking, MeetingBookingRepeat.Once)
            runCurrent()
            assertEquals(emptyList<String>(), vm.state.value.bookings.map { it.id.raw })
            assertFalse(vm.state.value.bookingsFailed)

            // The stale read answers with the pre-cancel list; it must not resurrect the booking.
            gate.complete(Unit)
            runCurrent()
            assertEquals(emptyList<String>(), vm.state.value.bookings.map { it.id.raw })
            assertFalse(vm.state.value.bookingsFailed)
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun failedBookingsRefreshKeepsTheListAndMarksItFailed() = runTest(dispatcher) {
        val repo = FakeMeetingsRepository().apply {
            bookingsAnswer = MeetingBookings(listOf(
                MeetingBooking(
                    id = MeetingBookingID("b-1"),
                    provider = MeetingProviderID("feishu"),
                    repeat = MeetingBookingRepeat.Series,
                    source = persona.core.contracts.generated.MeetingBookingSource.Owner,
                    createdAt = instant(0),
                ),
            ))
        }
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo))
        try {
            vm.setFeatureEnabled(true); vm.setMeetingsVisible(true); runCurrent()
            assertEquals(listOf("b-1"), vm.state.value.bookings.map { it.id.raw })

            repo.bookingsFailure = IOException("HTTP 503")
            vm.loadBookings()
            runCurrent()
            assertTrue(vm.state.value.bookingsFailed)
            assertEquals(listOf("b-1"), vm.state.value.bookings.map { it.id.raw })
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun pasteJoinsWithoutStartAndBooksWithStart() = runTest(dispatcher) {
        val repo = FakeMeetingsRepository()
        val vm = MeetingsViewModel(MeetingsFakeConnection(repo))
        try {
            vm.setFeatureEnabled(true); vm.setMeetingsVisible(true); runCurrent()

            vm.updatePasteInput("https://meet.example.com/j/123456789")
            vm.submitPaste()
            runCurrent()
            assertEquals("https://meet.example.com/j/123456789", repo.joinRequests.single().input)

            vm.setPasteStart(Instant.now().plusSeconds(3600).toEpochMilli())
            vm.submitPaste()
            runCurrent()
            val request = repo.bookRequests.last()
            assertEquals("https://meet.example.com/j/123456789", request.input)
            assertNotNull(request.start)
        } finally {
            vm.closeForTest()
        }
    }
}

private class MeetingsFakeConnection(repo: KnowledgeRepository?) : KnowledgeConnection {
    override val current = MutableStateFlow(repo)
    override val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
}

private class MeetingsFakeHubException(
    override val status: Int?,
    override val code: String?,
    override val rawBody: String?,
) : IOException("HTTP $status"), HubCodedFailure

private class FakeMeetingsRepository(
    override val scope: HubScope = HubScope("hub-1", "gen-1"),
) : KnowledgeRepository {
    var upcomingCalls = 0
    var bookingsCalls = 0
    var grantCalls = 0
    val joinCalls = mutableListOf<MeetingJoinRequest>()
    val pollCalls = mutableListOf<MeetingJoinID>()
    val bookRequests = mutableListOf<MeetingBookingRequest>()
    val skipCalls = mutableListOf<String>()
    val cancelIds = mutableListOf<MeetingBookingID>()
    val cancelRepeats = mutableListOf<MeetingBookingRepeat>()
    val joinRequests get() = joinCalls

    var upcomingAnswers = ArrayDeque<MeetingsUpcoming>()
    var upcomingFailure: Throwable? = null
    var bookingsAnswer: MeetingBookings = MeetingBookings(emptyList())
    var bookingsFailure: Throwable? = null
    var bookingsGate: CompletableDeferred<Unit>? = null
    var grantAnswer: () -> MeetingCalendarGrant = { MeetingCalendarGrant("https://example.com/grant") }
    var joinAnswer: () -> MeetingJoin = {
        MeetingJoin(provider = MeetingProviderID("feishu"), state = MeetingJoinState.Joined)
    }
    val pollAnswers = ArrayDeque<MeetingJoin>()
    var pollAnswer: (() -> MeetingJoin)? = null

    override suspend fun list(kind: KnowledgeKind, tag: String?) =
        persona.core.contracts.api.KnowledgeList()
    override suspend fun detail(kind: KnowledgeKind, id: String) =
        throw IOException("unexpected detail")
    override suspend fun search(query: String) = emptyList<PersonaKnowledgeHit>()

    override suspend fun meetingsUpcoming(days: Int, from: String?): MeetingsUpcoming {
        upcomingCalls++
        upcomingFailure?.let { throw it }
        return upcomingAnswers.removeFirstOrNull()
            ?: MeetingsUpcoming(
                providers = listOf(MeetingProviderStatus(MeetingProviderID("feishu"), MeetingCalendarAccess.Ready)),
                events = emptyList(),
                until = Instant.now().plusSeconds(14L * 86400).toString(),
            )
    }

    override suspend fun meetingsCalendarGrant(provider: MeetingProviderID): MeetingCalendarGrant {
        grantCalls++
        return grantAnswer()
    }

    override suspend fun meetingsJoin(request: MeetingJoinRequest): MeetingJoin {
        joinCalls += request
        return joinAnswer()
    }

    override suspend fun meetingsJoinStatus(id: MeetingJoinID): MeetingJoin {
        pollCalls += id
        return pollAnswers.removeFirstOrNull() ?: pollAnswer?.invoke()
        ?: MeetingJoin(provider = MeetingProviderID("feishu"), joinId = id, state = MeetingJoinState.Waiting)
    }

    override suspend fun meetingsBookings(): MeetingBookings {
        bookingsCalls++
        bookingsGate?.await()
        bookingsFailure?.let { throw it }
        return bookingsAnswer
    }

    override suspend fun meetingsBook(request: MeetingBookingRequest): MeetingBooking {
        bookRequests += request
        return MeetingBooking(
            id = MeetingBookingID("b-new"),
            provider = request.provider ?: MeetingProviderID("feishu"),
            repeat = request.repeat ?: MeetingBookingRepeat.Once,
            source = persona.core.contracts.generated.MeetingBookingSource.Owner,
            createdAt = Instant.now().toString(),
        )
    }

    override suspend fun meetingsSkipBooking(id: MeetingBookingID, eventId: MeetingEventID?): MeetingBooking {
        skipCalls += id.raw
        return MeetingBooking(
            id = id,
            provider = MeetingProviderID("feishu"),
            repeat = MeetingBookingRepeat.Series,
            source = persona.core.contracts.generated.MeetingBookingSource.Owner,
            createdAt = Instant.now().toString(),
        )
    }

    override suspend fun meetingsCancelBooking(id: MeetingBookingID, repeat: MeetingBookingRepeat): MeetingBookings {
        cancelIds += id
        cancelRepeats += repeat
        return MeetingBookings(emptyList())
    }
}

private typealias PersonaKnowledgeHit = persona.core.contracts.api.KnowledgeHit
