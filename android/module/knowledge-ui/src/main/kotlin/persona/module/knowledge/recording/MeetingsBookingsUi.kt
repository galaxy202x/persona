package persona.module.knowledge.recording

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.generated.MeetingBooking
import persona.core.contracts.generated.MeetingBookingRepeat
import persona.core.contracts.generated.MeetingBookingSource
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.JDialog
import persona.core.designsystem.JNotice
import persona.core.designsystem.JTag
import persona.core.designsystem.LocalizedFormats
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.currentLocale
import persona.module.knowledge.R

@Composable
internal fun MeetingsBookingsSection(
    state: MeetingsUiState,
    callbacks: MeetingsCallbacks,
) {
    val palette = PersonaTheme.palette
    if (state.bookingsFailed && state.bookings.isEmpty()) {
        JNotice(
            text = stringResource(R.string.knowledge_ui_meetings_bookings_failed),
            status = Status.NeedsYou,
            actionLabel = stringResource(R.string.knowledge_ui_meetings_retry),
            onAction = callbacks.onRefresh,
        )
        return
    }
    if (state.bookings.isEmpty()) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            Text(
                stringResource(R.string.knowledge_ui_meetings_booked_empty_title),
                style = PersonaTheme.type.bodyStrong,
                color = palette.ink,
            )
            Text(
                stringResource(R.string.knowledge_ui_meetings_booked_empty),
                style = PersonaTheme.type.caption,
                color = palette.ink2,
            )
        }
        return
    }

    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        // A failed refresh keeps the stale list but says so above it and locks every row action until Retry succeeds.
        if (state.bookingsFailed) {
            JNotice(
                text = stringResource(R.string.knowledge_ui_meetings_bookings_failed),
                status = Status.NeedsYou,
                actionLabel = stringResource(R.string.knowledge_ui_meetings_retry),
                onAction = callbacks.onRefresh,
            )
        }
        state.bookings.forEach { booking ->
            MeetingsBookingCard(booking, state, callbacks)
        }
    }
}

@Composable
private fun MeetingsBookingCard(
    booking: MeetingBooking,
    state: MeetingsUiState,
    callbacks: MeetingsCallbacks,
) {
    val palette = PersonaTheme.palette
    val locale = currentLocale
    var confirmCancel by remember(booking.id.raw) { mutableStateOf(false) }
    val series = booking.repeat == MeetingBookingRepeat.Series
    // The hub only cancels the scope the owner was shown; an unknown repeat can name none, so cancel is unavailable.
    val cancelScoped = series || booking.repeat == MeetingBookingRepeat.Once
    val stale = state.bookingsFailed
    // A refresh failure locks the stale list: close a confirmation that captured the row before the failure, so its
    // confirm action can never cancel against the old list (#33038).
    LaunchedEffect(state.bookingsFailed) {
        if (state.bookingsFailed) confirmCancel = false
    }
    val sourceLabel = bookingSourceLabel(booking.source)
    val next = booking.next

    JCard(
        Modifier.fillMaxWidth().padding(vertical = Tokens.Space.xs)
            .testTag("meetings-booking-${booking.id.raw}"),
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            Row(
                Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                verticalAlignment = androidx.compose.ui.Alignment.CenterVertically,
            ) {
                Text(
                    booking.title?.takeIf { it.isNotBlank() }
                        ?: booking.meetingDisplay?.takeIf { it.isNotBlank() }
                        ?: stringResource(R.string.knowledge_ui_meetings_typed_title, booking.meetingDisplay.orEmpty()),
                    style = PersonaTheme.type.bodyStrong,
                    color = palette.ink,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                JTag(sourceLabel)
            }

            val whenLabel = next?.let { bookingWhen(it.start, it.end, locale) }
            if (whenLabel != null) {
                Text(
                    stringResource(R.string.knowledge_ui_meetings_next, whenLabel),
                    style = PersonaTheme.type.caption,
                    color = palette.ink2,
                )
            } else if (series) {
                Text(
                    stringResource(R.string.knowledge_ui_meetings_next_unknown),
                    style = PersonaTheme.type.caption,
                    color = palette.ink2,
                )
            }

            Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                if (cancelScoped) {
                    JTag(
                        stringResource(
                            if (series) R.string.knowledge_ui_meetings_every else R.string.knowledge_ui_meetings_once,
                        ),
                    )
                }
                if (!booking.overlaps.isNullOrEmpty()) {
                    JTag(stringResource(R.string.knowledge_ui_meetings_overlaps_booked))
                }
                if (booking.passcodeUnreadable == true) {
                    JTag(stringResource(R.string.knowledge_ui_meetings_passcode_unreadable))
                }
            }

            val skipKey = "skip:${booking.id.raw}"
            val cancelKey = "cancel:${booking.id.raw}"
            Row(
                Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                if (series || booking.source == MeetingBookingSource.Rule) {
                    JButton(
                        text = stringResource(
                            if (series) R.string.knowledge_ui_meetings_skip_next
                            else R.string.knowledge_ui_meetings_skip_this,
                        ),
                        onClick = { callbacks.onSkip(booking) },
                        modifier = Modifier.weight(1f).testTag("meetings-skip-${booking.id.raw}"),
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Small,
                        enabled = !stale && !state.isBusy(skipKey) && !state.isBusy(cancelKey),
                    )
                }
                JButton(
                    text = stringResource(
                        if (series) R.string.knowledge_ui_meetings_cancel_series
                        else R.string.knowledge_ui_meetings_cancel_booking,
                    ),
                    onClick = { confirmCancel = true },
                    modifier = Modifier.weight(1f).testTag("meetings-cancel-booking-${booking.id.raw}"),
                    kind = JButtonKind.Destructive,
                    size = JButtonSize.Small,
                    enabled = !stale && cancelScoped && !state.isBusy(cancelKey),
                )
            }
        }
    }

    if (confirmCancel) {
        JDialog(
            onDismiss = { confirmCancel = false },
            title = stringResource(
                if (series) R.string.knowledge_ui_meetings_cancel_series_confirm
                else R.string.knowledge_ui_meetings_cancel_booking,
            ),
            text = stringResource(
                if (series) R.string.knowledge_ui_meetings_cancel_series_ask
                else R.string.knowledge_ui_meetings_cancel_once_ask,
            ),
            confirm = stringResource(R.string.knowledge_ui_meetings_cancel_booking) to {
                confirmCancel = false
                // Second guard for the stale-lock window: the dialog must not send the captured row once locked.
                if (!state.bookingsFailed) {
                    callbacks.onCancelBooking(booking, booking.repeat)
                }
            },
            dismiss = stringResource(R.string.knowledge_ui_meetings_keep) to { confirmCancel = false },
            destructive = true,
            confirmEnabled = !stale,
        )
    }
}

@Composable
internal fun bookingSourceLabel(source: MeetingBookingSource): String = when (source) {
    MeetingBookingSource.Chat -> stringResource(R.string.knowledge_ui_meetings_source_chat)
    MeetingBookingSource.Rule -> stringResource(R.string.knowledge_ui_meetings_source_rule)
    MeetingBookingSource.Owner,
    is MeetingBookingSource.Unknown,
    -> stringResource(R.string.knowledge_ui_meetings_source_owner)
}

internal fun bookingWhen(start: String, end: String?, locale: java.util.Locale): String {
    val instant = parseMeetingInstant(start) ?: return ""
    val zone = java.time.ZoneId.systemDefault()
    val startText = LocalizedFormats.format(instant, LocalizedFormats.MONTH_DAY_TIME_24, locale, zone)
    val endInstant = parseMeetingInstant(end)
    return if (endInstant != null) {
        val endText = LocalizedFormats.format24(endInstant, LocalizedFormats.TIME_24, locale, zone)
        "$startText–$endText"
    } else startText
}
