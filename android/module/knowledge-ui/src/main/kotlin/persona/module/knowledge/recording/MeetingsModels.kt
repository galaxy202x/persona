package persona.module.knowledge.recording

import persona.core.contracts.JsonCodec
import persona.core.contracts.api.hubCodedFailure
import persona.core.contracts.generated.MeetingBookingID
import persona.core.contracts.generated.MeetingBookingRepeat
import persona.core.contracts.generated.MeetingEventID
import persona.core.contracts.generated.MeetingsError
import persona.core.contracts.generated.MeetingsErrorCode
import java.time.Instant
import java.time.LocalDate
import java.time.LocalDateTime
import java.time.ZoneId
import java.time.ZoneOffset
import java.time.format.DateTimeFormatter
import java.time.format.DateTimeParseException

/** How often a waiting join is read again while on screen (docs/protocol/protocol.md "Polling"). */
internal const val MEETINGS_WAITING_POLL_MILLIS = 15_000L

/** Days read per upcoming page; the first page and every Show more. */
internal const val MEETINGS_PAGE_DAYS = 14

/** The most pages Show more reads (about four months), matching the web client. */
internal const val MEETINGS_MAX_PAGES = 8

/** The longest meeting passcode the hub takes. */
internal const val MEETINGS_PASSCODE_MAX = 64

/** A meeting starting within this window is joined now instead of booked. */
internal const val MEETINGS_JOIN_SOON_MILLIS = 5L * 60L * 1000L

/** How long a pending calendar grant is polled before the page stops asking. */
internal const val MEETINGS_GRANT_POLL_MILLIS = 5_000L
internal const val MEETINGS_GRANT_WAIT_MILLIS = 10L * 60L * 1000L

internal enum class MeetingsTab { Upcoming, Booked }

internal enum class MeetingsJoinPhase { Joining, Waiting, Joined, Failed }

/** Why a join card is failed without a hub answer; the hub's own words stay in [MeetingsJoinCard.message]. */
internal enum class MeetingsJoinNote { Off, Forbidden, Request, Late, InvalidInput }

/** The first upcoming read, or a later page as it is read. */
internal sealed interface MeetingsUpcomingState {
    data object Loading : MeetingsUpcomingState
    data object Failed : MeetingsUpcomingState
    data class Ready(
        val providers: List<persona.core.contracts.generated.MeetingProviderStatus>,
        val events: List<persona.core.contracts.generated.MeetingOccurrence>,
        val until: String,
        val pages: Int,
        val more: Boolean,
    ) : MeetingsUpcomingState
}

/** The join asked for on this screen. The passcode field is in-memory only and never inside [request]. */
internal data class MeetingsJoinCard(
    val phase: MeetingsJoinPhase,
    val request: persona.core.contracts.generated.MeetingJoinRequest,
    val title: String = "",
    val provider: String = "",
    val joinId: persona.core.contracts.generated.MeetingJoinID? = null,
    val recordingId: persona.core.contracts.generated.MeetingRecordingID? = null,
    val message: String = "",
    val retryable: Boolean = false,
    val action: persona.core.contracts.generated.MeetingJoinAction =
        persona.core.contracts.generated.MeetingJoinAction.None,
    val giveUpAt: String? = null,
    val cancelling: Boolean = false,
    val cancelError: Boolean = false,
    val note: MeetingsJoinNote? = null,
    val passcode: String = "",
    val passcodeOpen: Boolean = false,
)

/** The paste-a-link-or-number form. [startEpochMillis] is the optional meeting start, parsed once picked/typed. */
internal data class MeetingsPasteForm(
    val input: String = "",
    val startEpochMillis: Long? = null,
    val startText: String = "",
    val error: String? = null,
)

internal data class MeetingsUiState(
    val hiddenByHub: Boolean = false,
    val tab: MeetingsTab = MeetingsTab.Upcoming,
    val upcoming: MeetingsUpcomingState = MeetingsUpcomingState.Loading,
    val bookings: List<persona.core.contracts.generated.MeetingBooking> = emptyList(),
    val bookingsLoaded: Boolean = false,
    val bookingsFailed: Boolean = false,
    val join: MeetingsJoinCard? = null,
    val paste: MeetingsPasteForm = MeetingsPasteForm(),
    /** Keys of writes currently in flight (book:<provider>:<event>, grant:<provider>, join, cancel:<id> …). */
    val busy: Set<String> = emptySet(),
    /** Failure words for a booking/skip/cancel write; the UI shows and dismisses a notice. */
    val actionError: String? = null,
    /** Providers whose calendar-grant start failed; the row shows a retry. */
    val grantErrors: Set<String> = emptySet(),
    /** Provider -> manual callback guidance for a 503 grant refusal (#39762), kept until ready/pending/expiry. */
    val manualGrants: Map<String, ManualCalendarGrant> = emptyMap(),
) {
    val hasActiveJoin: Boolean
        get() = join != null && join.phase != MeetingsJoinPhase.Failed

    fun isBusy(key: String): Boolean = key in busy
}

/** One day of meetings in the owner's time zone, ordered by start. */
internal data class MeetingsDay(
    val date: LocalDate,
    val events: List<persona.core.contracts.generated.MeetingOccurrence>,
)

/** Parses a hub refusal into the typed error body, falling back to the coded failure's code/status. */
internal fun parseMeetingsError(error: Throwable): MeetingsError? {
    val coded = hubCodedFailure(error) ?: return null
    val codedMessage = (coded as? Throwable)?.message.orEmpty()
    val rawBody = coded.rawBody?.trim().orEmpty()
    if (rawBody.isNotEmpty()) {
        val decoded = runCatching {
            JsonCodec.decodeFromString(MeetingsError.serializer(), rawBody)
        }.getOrNull()
        if (decoded != null) {
            val code = if (decoded.code is MeetingsErrorCode.Unknown && decoded.code.raw.isEmpty() && !coded.code.isNullOrBlank()) {
                MeetingsErrorCode.of(coded.code!!)
            } else decoded.code
            val message = decoded.error.ifBlank { codedMessage.takeUnless { it.startsWith("HTTP ") }.orEmpty() }
            return decoded.copy(error = message, code = code)
        }
    }
    val code = when {
        !coded.code.isNullOrBlank() -> MeetingsErrorCode.of(coded.code!!)
        coded.status == 403 -> MeetingsErrorCode.Forbidden
        else -> return null
    }
    val message = codedMessage.takeUnless { it.startsWith("HTTP ") }.orEmpty()
    return MeetingsError(error = message, code = code)
}

/** True after the hub says the option is gone for this device or server. */
internal fun MeetingsErrorCode.hidesMeetingsEntry(): Boolean =
    this == MeetingsErrorCode.Forbidden || this == MeetingsErrorCode.MeetingsOff

/**
 * An old hub that knows no meetings routes answers the collection with a bare 404 (no code): hide the entry, while a
 * coded `not_found` for one join/booking only clears that item and must not hide the whole page.
 */
internal fun meetingsCollectionMissing(error: Throwable, parsed: MeetingsError?): Boolean {
    if (parsed?.code?.let { it is MeetingsErrorCode.Unknown && it.raw.isEmpty() } == false) return false
    val coded = hubCodedFailure(error) ?: return false
    return coded.status == 404 && (coded.code.isNullOrBlank() || parsed?.code is MeetingsErrorCode.Unknown)
}

/** The hub's words for a refusal, "" when it gave none (never maps a provider reason code). */
internal fun meetingsRefusalWords(error: Throwable): String =
    parseMeetingsError(error)?.error?.trim().orEmpty()
        .ifBlank { (hubCodedFailure(error) as? Throwable)?.message?.takeUnless { it.startsWith("HTTP ") }.orEmpty() }

/** Canonical provider ids the app has its own words for; anything else is shown as the id itself. */
internal fun knownMeetingProviderId(provider: String): String? =
    provider.trim().lowercase(java.util.Locale.ROOT).takeIf { it == "feishu" }

/** Parses an RFC 3339 timestamp safely; null when absent or malformed. */
internal fun parseMeetingInstant(raw: String?): Instant? {
    val trimmed = raw?.trim().orEmpty()
    if (trimmed.isEmpty()) return null
    return runCatching { java.time.OffsetDateTime.parse(trimmed).toInstant() }
        .recoverCatching { Instant.parse(trimmed) }
        .getOrNull()
}

/** A meeting is joined now when it is ongoing or starts within [MEETINGS_JOIN_SOON_MILLIS]; otherwise booked. */
internal fun isMeetingJoinNow(
    event: persona.core.contracts.generated.MeetingOccurrence,
    nowMillis: Long,
): Boolean {
    if (event.inProgress == true) return true
    val start = parseMeetingInstant(event.start) ?: return false
    val end = parseMeetingInstant(event.end)
    if (end != null && !end.isAfter(Instant.ofEpochMilli(nowMillis))) return false
    val delta = start.toEpochMilli() - nowMillis
    return delta <= MEETINGS_JOIN_SOON_MILLIS
}

/**
 * Groups meetings by the local day of their start; one ongoing meeting stays on today's group even when it began on an
 * earlier day, matching the web `byDay`.
 */
internal fun groupMeetingsByDay(
    events: List<persona.core.contracts.generated.MeetingOccurrence>,
    nowMillis: Long,
    zone: ZoneId = ZoneId.systemDefault(),
): List<MeetingsDay> {
    val groups = LinkedHashMap<LocalDate, MutableList<persona.core.contracts.generated.MeetingOccurrence>>()
    for (event in events) {
        val start = parseMeetingInstant(event.start) ?: continue
        val at = if (start.toEpochMilli() < nowMillis) Instant.ofEpochMilli(nowMillis) else start
        val day = at.atZone(zone).toLocalDate()
        groups.getOrPut(day) { mutableListOf() }.add(event)
    }
    return groups.entries.sortedBy { it.key }.map { MeetingsDay(it.key, it.value) }
}

/** Parses an optional typed start: RFC 3339, or a local `yyyy-MM-dd HH:mm` / `yyyy-MM-ddTHH:mm` in the phone zone. */
internal fun parseMeetingStartInput(text: String, zone: ZoneId = ZoneId.systemDefault()): String? {
    val trimmed = text.trim()
    if (trimmed.isEmpty()) return null
    parseMeetingInstant(trimmed)?.let { return it.toString() }
    val normalized = trimmed.replace('T', ' ')
    val patterns = listOf(
        "yyyy-MM-dd HH:mm",
        "yyyy-MM-dd HH:mm:ss",
        "yyyy/MM/dd HH:mm",
        "yyyy/M/d H:mm",
    )
    for (pattern in patterns) {
        try {
            val local = LocalDateTime.parse(normalized, DateTimeFormatter.ofPattern(pattern))
            return local.atZone(zone).toInstant().toString()
        } catch (_: DateTimeParseException) {
            // try the next accepted shape
        }
    }
    return null
}

/** RFC 3339 start for an epoch millis value, in the phone zone. */
internal fun meetingStartRfc3339(epochMillis: Long, zone: ZoneId = ZoneId.systemDefault()): String =
    Instant.ofEpochMilli(epochMillis).atZone(zone).toOffsetDateTime().toString()

internal fun meetingRepeatOrNull(raw: MeetingBookingRepeat?): MeetingBookingRepeat? =
    raw?.takeIf { it !is MeetingBookingRepeat.Unknown }

internal fun bookingCancelRepeat(
    booking: persona.core.contracts.generated.MeetingBooking,
): MeetingBookingRepeat = booking.repeat

/** The event id a skip should name: the booking's next occurrence, when present. */
internal fun bookingSkipEventId(
    booking: persona.core.contracts.generated.MeetingBooking,
): MeetingEventID? = booking.next?.eventId
