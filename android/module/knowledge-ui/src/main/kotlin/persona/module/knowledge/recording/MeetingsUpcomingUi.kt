package persona.module.knowledge.recording

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.generated.MeetingBookingRepeat
import persona.core.contracts.generated.MeetingCalendarAccess
import persona.core.contracts.generated.MeetingJoinState
import persona.core.contracts.generated.MeetingOccurrence
import persona.core.contracts.generated.MeetingProviderStatus
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JSpinner
import persona.core.designsystem.JTag
import persona.core.designsystem.LocalizedFormats
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.currentLocale
import persona.core.designsystem.icons.PersonaIcons
import persona.module.knowledge.R
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import java.time.temporal.ChronoUnit

@Composable
internal fun MeetingsUpcomingSection(
    state: MeetingsUiState,
    callbacks: MeetingsCallbacks,
) {
    when (val upcoming = state.upcoming) {
        MeetingsUpcomingState.Loading -> Column(
            Modifier.fillMaxWidth().padding(vertical = Tokens.Space.m),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            JSpinner()
            Text(
                stringResource(R.string.knowledge_ui_meetings_loading),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2,
            )
        }

        MeetingsUpcomingState.Failed -> Column(
            Modifier.fillMaxWidth().padding(vertical = Tokens.Space.m),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            Text(
                stringResource(R.string.knowledge_ui_meetings_load_failed),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2,
            )
            JButton(
                text = stringResource(R.string.knowledge_ui_meetings_retry),
                onClick = callbacks.onRetryUpcoming,
                kind = JButtonKind.Secondary,
                size = JButtonSize.Small,
                modifier = Modifier.testTag("meetings-retry-upcoming"),
            )
        }

        is MeetingsUpcomingState.Ready -> {
            val now = System.currentTimeMillis()
            val locale = currentLocale
            val providers = upcoming.providers
            val groups = groupMeetingsByDay(upcoming.events, now)

            Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                providers.forEach { provider ->
                    MeetingsProviderRow(provider, state, callbacks)
                }

                if (upcoming.events.isEmpty()) {
                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                        Text(
                            stringResource(R.string.knowledge_ui_meetings_empty, MEETINGS_PAGE_DAYS),
                            style = PersonaTheme.type.body,
                            color = PersonaTheme.palette.ink,
                        )
                        Text(
                            stringResource(R.string.knowledge_ui_meetings_empty_hint),
                            style = PersonaTheme.type.caption,
                            color = PersonaTheme.palette.ink2,
                        )
                    }
                } else {
                    groups.forEach { day ->
                        MeetingsDayHeader(day.date, now, locale)
                        day.events.forEach { event ->
                            MeetingsEventRow(event, state, callbacks, now)
                        }
                    }
                    if (upcoming.pages < MEETINGS_MAX_PAGES && upcoming.until.isNotBlank()) {
                        JButton(
                            text = stringResource(R.string.knowledge_ui_meetings_show_next, MEETINGS_PAGE_DAYS),
                            onClick = callbacks.onLoadMore,
                            enabled = !upcoming.more,
                            modifier = Modifier.fillMaxWidth().testTag("meetings-show-more"),
                            kind = JButtonKind.Quiet,
                            size = JButtonSize.Small,
                        )
                    }
                }

                MeetingsPasteForm(state, callbacks)
            }
        }
    }
}

@Composable
internal fun MeetingsProviderRow(
    status: MeetingProviderStatus,
    state: MeetingsUiState,
    callbacks: MeetingsCallbacks,
) {
    val providerName = meetingProviderDisplayName(status.provider.raw)
    when (status.calendar) {
        MeetingCalendarAccess.Ready -> Unit
        MeetingCalendarAccess.Unavailable -> Text(
            stringResource(R.string.knowledge_ui_meetings_calendar_unavailable, providerName),
            style = PersonaTheme.type.micro,
            color = PersonaTheme.palette.ink3,
            modifier = Modifier.testTag("meetings-calendar-unavailable-${status.provider.raw}"),
        )
        MeetingCalendarAccess.NeedsGrant -> {
            val manual = state.manualGrants[status.provider.raw]
            if (manual != null && status.grantPending != true) {
                ManualCalendarGrantCard(
                    grant = manual,
                    providerName = providerName,
                    busy = state.isBusy("grant:${status.provider.raw}"),
                    failed = status.provider.raw in state.grantErrors,
                    onOpenConsole = callbacks.onOpenManualConsole,
                    onContinue = {
                        if (manual.hasAuthorize) {
                            callbacks.onContinueManualGrant(status.provider)
                        } else {
                            callbacks.onAllowGrant(status.provider)
                        }
                    },
                    testTagPrefix = "meetings-grant-manual-${status.provider.raw}",
                )
            } else {
                val grantKey = "grant:${status.provider.raw}"
                Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                Text(
                    if (status.grantPending == true) {
                        stringResource(R.string.knowledge_ui_meetings_grant_pending_title, providerName)
                    } else {
                        stringResource(R.string.knowledge_ui_meetings_grant_title, providerName)
                    },
                    style = PersonaTheme.type.caption,
                    color = PersonaTheme.palette.ink,
                )
                Text(
                    stringResource(R.string.knowledge_ui_meetings_grant_detail),
                    style = PersonaTheme.type.micro,
                    color = PersonaTheme.palette.ink3,
                )
                val link = status.grantLink
                if (status.grantPending == true && link != null) {
                    JButton(
                        text = stringResource(R.string.knowledge_ui_meetings_grant_open_again),
                        onClick = { callbacks.onOpenGrantLink(status.provider) },
                        modifier = Modifier.testTag("meetings-grant-open-${status.provider.raw}"),
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Small,
                        icon = PersonaIcons.openExternal,
                    )
                } else {
                    JButton(
                        text = stringResource(R.string.knowledge_ui_meetings_grant_allow),
                        onClick = { callbacks.onAllowGrant(status.provider) },
                        modifier = Modifier.testTag("meetings-grant-allow-${status.provider.raw}"),
                        kind = JButtonKind.Primary,
                        size = JButtonSize.Small,
                        enabled = !state.isBusy(grantKey),
                    )
                }
                if (status.provider.raw in state.grantErrors) {
                    Text(
                        stringResource(R.string.knowledge_ui_meetings_grant_failed),
                        style = PersonaTheme.type.micro,
                        color = PersonaTheme.palette.ink3,
                    )
                }
                }
            }
        }
        is MeetingCalendarAccess.Unknown -> Unit
    }
}

@Composable
internal fun MeetingsDayHeader(date: LocalDate, nowMillis: Long, locale: java.util.Locale) {
    val zone = ZoneId.systemDefault()
    val today = Instant.ofEpochMilli(nowMillis).atZone(zone).toLocalDate()
    val diff = ChronoUnit.DAYS.between(today, date)
    val title = when (diff) {
        0L -> stringResource(R.string.knowledge_ui_meetings_today)
        1L -> stringResource(R.string.knowledge_ui_meetings_tomorrow)
        else -> LocalizedFormats.format(
            date.atStartOfDay(zone).toInstant(),
            LocalizedFormats.MONTH_DAY_WEEKDAY,
            locale,
            zone,
        )
    }
    Text(
        title,
        style = PersonaTheme.type.bodyStrong,
        color = PersonaTheme.palette.ink2,
        modifier = Modifier.padding(top = Tokens.Space.xs),
    )
}

@Composable
internal fun MeetingsEventRow(
    event: MeetingOccurrence,
    state: MeetingsUiState,
    callbacks: MeetingsCallbacks,
    nowMillis: Long,
) {
    val locale = currentLocale
    val palette = PersonaTheme.palette
    val joinNow = isMeetingJoinNow(event, nowMillis)
    val held = state.hasActiveJoin || event.joinState != null
    val booked = event.bookingId != null
    val timeRange = meetingTimeRange(event, locale)

    Column(
        Modifier.fillMaxWidth().padding(vertical = Tokens.Space.xs)
            .testTag("meetings-event-${event.eventId.raw}"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            Text(
                timeRange,
                style = PersonaTheme.type.bodyStrong,
                color = palette.ink,
                maxLines = 1,
                modifier = Modifier.weight(1f, fill = false),
            )
            JTag(meetingProviderDisplayName(event.provider.raw))
        }
        Text(
            event.title.ifBlank { stringResource(R.string.knowledge_ui_meetings_untitled) },
            style = PersonaTheme.type.bodyStrong,
            color = palette.ink,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
        event.organizerName?.takeIf { it.isNotBlank() }?.let { organizer ->
            Text(
                stringResource(R.string.knowledge_ui_meetings_organizer, organizer),
                style = PersonaTheme.type.micro,
                color = palette.ink3,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }

        val badges = buildList {
            if (event.repeating == true) add(R.string.knowledge_ui_meetings_repeats)
            if (event.private == true) add(R.string.knowledge_ui_meetings_private)
            if (event.bookingId != null) {
                add(
                    if (event.bookingRepeat == MeetingBookingRepeat.Series) {
                        R.string.knowledge_ui_meetings_booked_series
                    } else {
                        R.string.knowledge_ui_meetings_booked_once
                    },
                )
            }
            when (event.joinState) {
                MeetingJoinState.Waiting -> add(R.string.knowledge_ui_meetings_live_waiting)
                MeetingJoinState.Joined -> add(R.string.knowledge_ui_meetings_live_in)
                else -> Unit
            }
        }
        if (badges.isNotEmpty()) {
            Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                badges.forEach { badgeRes ->
                    JTag(stringResource(badgeRes))
                }
            }
        }

        if (!event.overlaps.isNullOrEmpty()) {
            Text(
                stringResource(
                    if (event.bookingId != null) {
                        R.string.knowledge_ui_meetings_overlaps_booked
                    } else {
                        R.string.knowledge_ui_meetings_overlaps_unbooked
                    },
                ),
                style = PersonaTheme.type.micro,
                color = palette.ink3,
            )
        }

        if (!booked) {
            val bookKey = "book:${event.provider.raw}:${event.eventId.raw}"
            when {
                joinNow -> JButton(
                    text = stringResource(R.string.knowledge_ui_meetings_join_now),
                    onClick = { callbacks.onJoinEvent(event) },
                    modifier = Modifier.fillMaxWidth().testTag("meetings-join-event-${event.eventId.raw}"),
                    kind = JButtonKind.Primary,
                    size = JButtonSize.Small,
                    enabled = !held && !state.isBusy("join"),
                    icon = PersonaIcons.video,
                )
                event.repeating == true -> Row(
                    Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                ) {
                    JButton(
                        text = stringResource(R.string.knowledge_ui_meetings_book_only_this),
                        onClick = { callbacks.onBookEvent(event, MeetingBookingRepeat.Once) },
                        modifier = Modifier.weight(1f)
                            .testTag("meetings-book-once-${event.eventId.raw}"),
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Small,
                        enabled = !state.isBusy(bookKey),
                    )
                    JButton(
                        text = stringResource(R.string.knowledge_ui_meetings_book_series),
                        onClick = { callbacks.onBookEvent(event, MeetingBookingRepeat.Series) },
                        modifier = Modifier.weight(1f)
                            .testTag("meetings-book-series-${event.eventId.raw}"),
                        kind = JButtonKind.Primary,
                        size = JButtonSize.Small,
                        enabled = !state.isBusy(bookKey),
                    )
                }
                else -> JButton(
                    text = stringResource(R.string.knowledge_ui_meetings_book),
                    onClick = { callbacks.onBookEvent(event, MeetingBookingRepeat.Once) },
                    modifier = Modifier.fillMaxWidth().testTag("meetings-book-${event.eventId.raw}"),
                    kind = JButtonKind.Secondary,
                    size = JButtonSize.Small,
                    enabled = !state.isBusy(bookKey),
                )
            }
        }
    }
}

@Composable
internal fun meetingProviderDisplayName(provider: String): String {
    val id = knownMeetingProviderId(provider)
    return if (id == "feishu") {
        stringResource(R.string.knowledge_ui_meetings_provider_feishu)
    } else {
        provider.ifBlank { stringResource(R.string.knowledge_ui_meetings_untitled) }
    }
}

internal fun meetingTimeRange(event: MeetingOccurrence, locale: java.util.Locale): String {
    val start = parseMeetingInstant(event.start) ?: return ""
    val end = parseMeetingInstant(event.end)
    val zone = ZoneId.systemDefault()
    val startText = LocalizedFormats.format24(start, LocalizedFormats.TIME_24, locale, zone)
    val endText = end?.let { LocalizedFormats.format24(it, LocalizedFormats.TIME_24, locale, zone) }.orEmpty()
    return if (endText.isNotEmpty()) "$startText–$endText" else startText
}
