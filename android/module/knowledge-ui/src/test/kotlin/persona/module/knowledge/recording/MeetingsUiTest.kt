package persona.module.knowledge.recording

import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import androidx.test.ext.junit.runners.AndroidJUnit4
import persona.core.contracts.generated.MeetingBookingRepeat
import persona.core.contracts.generated.MeetingCalendarAccess
import persona.core.contracts.generated.MeetingEventID
import persona.core.contracts.generated.MeetingJoinAction
import persona.core.contracts.generated.MeetingJoinRequest
import persona.core.contracts.generated.MeetingJoinState
import persona.core.contracts.generated.MeetingOccurrence
import persona.core.contracts.generated.MeetingProviderID
import persona.core.contracts.generated.MeetingProviderStatus
import persona.core.contracts.generated.MeetingsUpcoming
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import java.time.Instant

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class MeetingsUiTest {

    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private fun event(
        id: String = "ev-1",
        startMinutes: Long = 120,
        repeating: Boolean = false,
    ) = MeetingOccurrence(
        provider = MeetingProviderID("feishu"),
        eventId = MeetingEventID(id),
        title = "Weekly sync",
        start = Instant.now().plusSeconds(startMinutes * 60).toString(),
        end = Instant.now().plusSeconds((startMinutes + 30) * 60).toString(),
        repeating = repeating,
    )

    private fun upcomingState(
        providers: List<MeetingProviderStatus> = listOf(
            MeetingProviderStatus(MeetingProviderID("feishu"), MeetingCalendarAccess.Ready),
        ),
        events: List<MeetingOccurrence> = listOf(event()),
    ) = MeetingsUiState(
        upcoming = MeetingsUpcomingState.Ready(
            providers = providers,
            events = events,
            until = Instant.now().plusSeconds(14L * 86400).toString(),
            pages = 1,
            more = false,
        ),
    )

    private fun openOnlineMeetingsSegment() {
        rule.onNodeWithText("Online meetings").performClick()
        rule.waitForIdle()
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun meetingsCardDefaultsToThisDeviceRecordingAndRevealsMeetingsOnDemand() {
        var state by mutableStateOf(upcomingState(events = listOf(event())))
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.fillMaxSize()) {
                    MeetingsSourceCard(
                        recordingOn = true,
                        state = state,
                        callbacks = MeetingsCallbacks(),
                        onStartLocalRecording = {},
                    )
                }
            }
        }
        // U6: the existing one-tap recording card stays the default; online meetings are opt-in disclosure.
        rule.onNodeWithTag("meeting-record-start-button").assertIsDisplayed()
        rule.onNodeWithTag("meetings-tabs").assertDoesNotExist()

        openOnlineMeetingsSegment()
        rule.onNodeWithTag("meetings-tabs").assertIsDisplayed()
        rule.onNodeWithTag("meeting-record-start-button").assertDoesNotExist()
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun futureMeetingShowsBookAndRepeatingOffersSeries() {
        val booked = mutableListOf<Pair<String, MeetingBookingRepeat>>()
        val callbacks = MeetingsCallbacks(
            onBookEvent = { e, repeat -> booked += e.eventId.raw to repeat },
        )
        var state by mutableStateOf(upcomingState(events = listOf(event(id = "ev-once"))))
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.fillMaxSize()) {
                    MeetingsSourceCard(recordingOn = true, state = state, callbacks = callbacks, onStartLocalRecording = {})
                }
            }
        }
        openOnlineMeetingsSegment()
        rule.onNodeWithTag("meetings-book-ev-once").assertIsDisplayed().performClick()

        state = upcomingState(events = listOf(event(id = "ev-series", repeating = true)))
        rule.waitForIdle()
        rule.onNodeWithTag("meetings-book-once-ev-series").assertIsDisplayed().performClick()
        rule.onNodeWithTag("meetings-book-series-ev-series").assertIsDisplayed().performClick()

        assertEquals(
            listOf(
                "ev-once" to MeetingBookingRepeat.Once,
                "ev-series" to MeetingBookingRepeat.Once,
                "ev-series" to MeetingBookingRepeat.Series,
            ),
            booked,
        )
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun pasteFieldAndSubmitReachCallbacks() {
        val inputs = mutableListOf<String>()
        var submitted = 0
        var state by mutableStateOf(upcomingState(events = emptyList()))
        val callbacks = MeetingsCallbacks(
            onPasteInput = { value ->
                inputs += value
                state = state.copy(paste = state.paste.copy(input = value))
            },
            onSubmitPaste = { submitted++ },
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                MeetingsSourceCard(
                    recordingOn = true,
                    state = state,
                    callbacks = callbacks,
                    onStartLocalRecording = {},
                )
            }
        }
        openOnlineMeetingsSegment()
        rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag("meetings-paste-input"))).performTextInput("123 456 789")
        rule.onNodeWithTag("meetings-paste-submit").performClick()
        assertEquals(listOf("123 456 789"), inputs)
        assertEquals(1, submitted)
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun needsGrantProviderShowsAllowAndCallsGrant() {
        var granted: String? = null
        val provider = MeetingProviderStatus(
            MeetingProviderID("feishu"),
            MeetingCalendarAccess.NeedsGrant,
        )
        val callbacks = MeetingsCallbacks(onAllowGrant = { granted = it.raw })
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                MeetingsSourceCard(
                    recordingOn = true,
                    state = upcomingState(providers = listOf(provider), events = emptyList()),
                    callbacks = callbacks,
                    onStartLocalRecording = {},
                )
            }
        }
        openOnlineMeetingsSegment()
        rule.onNodeWithTag("meetings-grant-allow-feishu").assertIsDisplayed().performClick()
        assertEquals("feishu", granted)
    }

    private fun manualGrantState(grant: ManualCalendarGrant): MeetingsUiState {
        val provider = MeetingProviderStatus(MeetingProviderID("feishu"), MeetingCalendarAccess.NeedsGrant)
        return upcomingState(providers = listOf(provider), events = emptyList())
            .copy(manualGrants = mapOf("feishu" to grant))
    }

    private fun manualGrant(
        redirect: String? = "https://hub.example/lark-oauth",
        console: String? = "https://console.example",
        authorize: String? = "https://auth.example?state=one-time",
    ) = ManualCalendarGrant(
        redirectUri = redirect,
        consoleUrl = console,
        authorizeUrl = authorize,
        expiresAtMillis = 1_000_000_000_000L,
    )

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun manualGrantCardShowsVerbatimCallbackCopyConsoleAndContinue() {
        val openedConsole = mutableListOf<String>()
        var continued: String? = null
        val callbacks = MeetingsCallbacks(
            onOpenManualConsole = { openedConsole += it },
            onContinueManualGrant = { continued = it.raw },
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                MeetingsProviderRow(
                    status = MeetingProviderStatus(
                        MeetingProviderID("feishu"),
                        MeetingCalendarAccess.NeedsGrant,
                    ),
                    state = manualGrantState(manualGrant()),
                    callbacks = callbacks,
                )
            }
        }
        rule.onNodeWithTag("meetings-grant-manual-feishu-redirect")
            .assertIsDisplayed()
        rule.onNodeWithText("https://hub.example/lark-oauth").assertIsDisplayed()
        rule.onNodeWithTag("meetings-grant-manual-feishu-copy").assertIsDisplayed()
        rule.onNodeWithTag("meetings-grant-manual-feishu-console")
            .assertIsDisplayed()
            .performClick()
        assertEquals(listOf("https://console.example"), openedConsole)
        rule.onNodeWithTag("meetings-grant-manual-feishu-continue")
            .assertIsDisplayed()
            .performClick()
        assertEquals("feishu", continued)
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun manualGrantWithoutRedirectHidesAddressAndUsesGenericWording() {
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                MeetingsProviderRow(
                    status = MeetingProviderStatus(
                        MeetingProviderID("feishu"),
                        MeetingCalendarAccess.NeedsGrant,
                    ),
                    state = manualGrantState(manualGrant(redirect = null)),
                    callbacks = MeetingsCallbacks(),
                )
            }
        }
        rule.onNodeWithTag("meetings-grant-manual-feishu-redirect").assertDoesNotExist()
        rule.onNodeWithTag("meetings-grant-manual-feishu-copy").assertDoesNotExist()
        rule.onNodeWithText("developer console to finish", substring = true).assertIsDisplayed()
        rule.onNodeWithTag("meetings-grant-manual-feishu-continue").assertIsDisplayed()
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun failedPasscodeCardOffersFieldAndRetryOnlyWhenHubSaysPasscode() {
        var retries = 0
        var passcode: String? = null
        val card = MeetingsJoinCard(
            phase = MeetingsJoinPhase.Failed,
            request = MeetingJoinRequest(input = "123"),
            message = "This meeting needs a password.",
            retryable = true,
            action = MeetingJoinAction.Passcode,
        )
        val callbacks = MeetingsCallbacks(
            onJoinPasscode = { passcode = it },
            onRetryJoin = { retries++ },
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                MeetingsJoinStatusCard(join = card, callbacks = callbacks)
            }
        }
        rule.onNodeWithTag("meetings-join-passcode").assertIsDisplayed()
        rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag("meetings-join-passcode"))).performTextInput("2468")
        rule.onNodeWithTag("meetings-retry-join").performClick()
        assertEquals("2468", passcode)
        assertEquals(1, retries)
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun bookingsTabCancelConfirmCallsCancelWithSeries() {
        var state by mutableStateOf(upcomingState(events = emptyList()).copy(tab = MeetingsTab.Booked))
        val cancelled = mutableListOf<MeetingBookingRepeat>()
        val booking = persona.core.contracts.generated.MeetingBooking(
            id = persona.core.contracts.generated.MeetingBookingID("b-1"),
            provider = MeetingProviderID("feishu"),
            repeat = MeetingBookingRepeat.Series,
            source = persona.core.contracts.generated.MeetingBookingSource.Owner,
            createdAt = Instant.now().toString(),
            next = persona.core.contracts.generated.MeetingBookingOccurrence(
                start = Instant.now().plusSeconds(3600).toString(),
            ),
        )
        state = state.copy(
            bookings = listOf(booking),
            bookingsLoaded = true,
        )
        val callbacks = MeetingsCallbacks(
            onCancelBooking = { _, repeat -> cancelled += repeat },
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                MeetingsSourceCard(
                    recordingOn = true,
                    state = state,
                    callbacks = callbacks,
                    onStartLocalRecording = {},
                )
            }
        }
        openOnlineMeetingsSegment()
        rule.onNodeWithTag("meetings-cancel-booking-b-1").assertIsDisplayed().performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Cancel booking").performClick()
        assertEquals(listOf(MeetingBookingRepeat.Series), cancelled)
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun unknownRepeatBookingCannotBeCancelled() {
        var state by mutableStateOf(upcomingState(events = emptyList()).copy(tab = MeetingsTab.Booked))
        val booking = persona.core.contracts.generated.MeetingBooking(
            id = persona.core.contracts.generated.MeetingBookingID("b-unknown"),
            provider = MeetingProviderID("feishu"),
            repeat = MeetingBookingRepeat.Unknown("future"),
            source = persona.core.contracts.generated.MeetingBookingSource.Owner,
            createdAt = Instant.now().toString(),
        )
        state = state.copy(bookings = listOf(booking), bookingsLoaded = true)
        val cancelled = mutableListOf<MeetingBookingRepeat>()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                MeetingsSourceCard(
                    recordingOn = true,
                    state = state,
                    callbacks = MeetingsCallbacks(onCancelBooking = { _, repeat -> cancelled += repeat }),
                    onStartLocalRecording = {},
                )
            }
        }
        openOnlineMeetingsSegment()
        rule.onNodeWithTag("meetings-cancel-booking-b-unknown").assertExists().assertIsNotEnabled()
        rule.onNodeWithText("Stop joining this meeting?").assertDoesNotExist()
        assertEquals(emptyList<MeetingBookingRepeat>(), cancelled)
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun failedRefreshWithNonEmptyListShowsNoticeAndLocksActions() {
        var state by mutableStateOf(upcomingState(events = emptyList()).copy(tab = MeetingsTab.Booked))
        val booking = persona.core.contracts.generated.MeetingBooking(
            id = persona.core.contracts.generated.MeetingBookingID("b-1"),
            provider = MeetingProviderID("feishu"),
            repeat = MeetingBookingRepeat.Series,
            source = persona.core.contracts.generated.MeetingBookingSource.Owner,
            createdAt = Instant.now().toString(),
            next = persona.core.contracts.generated.MeetingBookingOccurrence(
                start = Instant.now().plusSeconds(3600).toString(),
            ),
        )
        state = state.copy(bookings = listOf(booking), bookingsLoaded = true, bookingsFailed = true)
        var refreshes = 0
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                MeetingsSourceCard(
                    recordingOn = true,
                    state = state,
                    callbacks = MeetingsCallbacks(onRefresh = { refreshes++ }),
                    onStartLocalRecording = {},
                )
            }
        }
        openOnlineMeetingsSegment()

        // The stale list stays visible, but the failure notice and Retry sit above it.
        rule.onNodeWithTag("meetings-booking-b-1").assertIsDisplayed()
        rule.onNodeWithText("Couldn’t load your bookings. Nothing can be cancelled until they’re loaded.")
            .assertIsDisplayed()
        rule.onNodeWithTag("meetings-cancel-booking-b-1").assertIsNotEnabled()
        rule.onNodeWithTag("meetings-skip-b-1").assertIsNotEnabled()

        rule.onNodeWithText("Retry").performClick()
        rule.waitForIdle()
        assertEquals(1, refreshes)
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun openCancelConfirmationDismissesAndGuardsWhenRefreshFails() {
        var state by mutableStateOf(upcomingState(events = emptyList()).copy(tab = MeetingsTab.Booked))
        val booking = persona.core.contracts.generated.MeetingBooking(
            id = persona.core.contracts.generated.MeetingBookingID("b-1"),
            provider = MeetingProviderID("feishu"),
            repeat = MeetingBookingRepeat.Series,
            source = persona.core.contracts.generated.MeetingBookingSource.Owner,
            createdAt = Instant.now().toString(),
            next = persona.core.contracts.generated.MeetingBookingOccurrence(
                start = Instant.now().plusSeconds(3600).toString(),
            ),
        )
        state = state.copy(bookings = listOf(booking), bookingsLoaded = true)
        val cancelled = mutableListOf<MeetingBookingRepeat>()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                MeetingsSourceCard(
                    recordingOn = true,
                    state = state,
                    callbacks = MeetingsCallbacks(onCancelBooking = { _, repeat -> cancelled += repeat }),
                    onStartLocalRecording = {},
                )
            }
        }
        openOnlineMeetingsSegment()

        // The series-cancel confirmation is open with the row captured.
        rule.onNodeWithTag("meetings-cancel-booking-b-1").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Cancel every meeting").assertIsDisplayed()

        // A background refresh fails while the dialog is still open.
        state = state.copy(bookingsFailed = true)
        rule.waitForIdle()

        // Reproduce the stale-list bypass: if the confirmation button is still reachable it must be neutralised.
        val confirmStillReachable = rule.onAllNodesWithText("Cancel booking")
            .fetchSemanticsNodes()
            .isNotEmpty()
        if (confirmStillReachable) {
            rule.onNodeWithText("Cancel booking").performClick()
            rule.waitForIdle()
        }
        assertEquals(emptyList<MeetingBookingRepeat>(), cancelled)

        // The stale confirmation is dismissed rather than left open over the locked list.
        rule.onNodeWithText("Cancel every meeting").assertDoesNotExist()
    }
}
