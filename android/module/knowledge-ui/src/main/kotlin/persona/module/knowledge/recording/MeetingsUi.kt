package persona.module.knowledge.recording

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.generated.MeetingBooking
import persona.core.contracts.generated.MeetingBookingRepeat
import persona.core.contracts.generated.MeetingOccurrence
import persona.core.contracts.generated.MeetingProviderID
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.JDivider
import persona.core.designsystem.JIcon
import persona.core.designsystem.JNotice
import persona.core.designsystem.JSegment
import persona.core.designsystem.JSegmented
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.module.knowledge.R

internal data class MeetingsCallbacks(
    val onTab: (MeetingsTab) -> Unit = {},
    val onRefresh: () -> Unit = {},
    val onRetryUpcoming: () -> Unit = {},
    val onLoadMore: () -> Unit = {},
    val onAllowGrant: (MeetingProviderID) -> Unit = {},
    val onOpenGrantLink: (MeetingProviderID) -> Unit = {},
    val onOpenManualConsole: (String) -> Unit = {},
    val onContinueManualGrant: (MeetingProviderID) -> Unit = {},
    val onJoinEvent: (MeetingOccurrence) -> Unit = {},
    val onBookEvent: (MeetingOccurrence, MeetingBookingRepeat) -> Unit = { _, _ -> },
    val onPasteInput: (String) -> Unit = {},
    val onSetPasteStart: (Long?) -> Unit = {},
    val onSubmitPaste: () -> Unit = {},
    val onSkip: (MeetingBooking) -> Unit = {},
    val onCancelBooking: (MeetingBooking, MeetingBookingRepeat) -> Unit = { _, _ -> },
    val onRetryJoin: () -> Unit = {},
    val onJoinPasscode: (String) -> Unit = {},
    val onTogglePasscode: () -> Unit = {},
    val onCancelJoin: () -> Unit = {},
    val onOpenRecording: (String) -> Unit = {},
    val onOpenProviderSettings: (String) -> Unit = {},
    val onDismissJoin: () -> Unit = {},
    val onDismissActionError: () -> Unit = {},
)

/**
 * Meetings entry on the Knowledge › Meetings tab for hubs advertising `meetings_join`. Reuses the existing entry slot
 * and its This-device recorder segment; the second segment is the provider-neutral online-meetings flow (#33038).
 */
@Composable
internal fun MeetingsSourceCard(
    recordingOn: Boolean,
    state: MeetingsUiState,
    callbacks: MeetingsCallbacks,
    onStartLocalRecording: () -> Unit,
) {
    val palette = PersonaTheme.palette
    // U6: the existing This-device recording entry stays the default; online meetings are an explicit segment.
    var segment by remember { mutableStateOf(0) }
    val segments = listOf(
        JSegment(stringResource(R.string.knowledge_ui_meeting_source_this_device)),
        JSegment(stringResource(R.string.knowledge_ui_meetings_title)),
    )
    JCard(
        Modifier
            .fillMaxWidth()
            .padding(vertical = Tokens.Space.s)
            .testTag("meeting-recording-start"),
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
            JSegmented(
                options = segments,
                selected = segment,
                onSelect = { index -> segment = index },
                modifier = Modifier.testTag("meeting-source-selector"),
                compact = true,
            )
            if (segment == 0) {
                LocalRecordSegment(recordingOn, onStartLocalRecording)
            } else {
                MeetingsPanel(state, callbacks)
            }
        }
    }
}

@Composable
private fun LocalRecordSegment(recordingOn: Boolean, onStartLocalRecording: () -> Unit) {
    val palette = PersonaTheme.palette
    Row(
        Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.m),
    ) {
        JIcon(
            PersonaIcons.recording,
            contentDescription = null,
            size = Tokens.Size.icon,
            tint = if (recordingOn) palette.accent else palette.ink3,
        )
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
            Text(
                stringResource(R.string.knowledge_ui_record_action),
                style = PersonaTheme.type.title,
                color = palette.ink,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                stringResource(
                    if (recordingOn) R.string.knowledge_ui_record_meeting_subtitle
                    else R.string.knowledge_ui_record_module_off,
                ),
                style = PersonaTheme.type.caption,
                color = palette.ink2,
                maxLines = 3,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
    if (recordingOn) {
        JButton(
            text = stringResource(R.string.knowledge_ui_record_action),
            onClick = onStartLocalRecording,
            modifier = Modifier.fillMaxWidth().testTag("meeting-record-start-button"),
            kind = JButtonKind.Primary,
            size = JButtonSize.Medium,
            icon = PersonaIcons.dictate,
        )
        Text(
            stringResource(R.string.knowledge_ui_record_privacy_hub),
            style = PersonaTheme.type.micro,
            color = palette.ink3,
        )
    }
}

@Composable
private fun MeetingsPanel(
    state: MeetingsUiState,
    callbacks: MeetingsCallbacks,
) {
    val bookedCount = state.bookings.size
    val tabOptions = listOf(
        JSegment(stringResource(R.string.knowledge_ui_meetings_tab_upcoming)),
        JSegment(
            stringResource(R.string.knowledge_ui_meetings_tab_booked),
            count = bookedCount.takeIf { state.bookingsLoaded && it > 0 },
        ),
    )
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        Text(
            stringResource(R.string.knowledge_ui_meetings_subtitle),
            style = PersonaTheme.type.micro,
            color = PersonaTheme.palette.ink3,
        )
        JSegmented(
            options = tabOptions,
            selected = if (state.tab == MeetingsTab.Upcoming) 0 else 1,
            onSelect = { index ->
                callbacks.onTab(if (index == 0) MeetingsTab.Upcoming else MeetingsTab.Booked)
            },
            modifier = Modifier.testTag("meetings-tabs"),
            compact = true,
        )
        if (state.actionError != null) {
            JNotice(
                text = state.actionError ?: stringResource(R.string.knowledge_ui_meetings_action_failed),
                status = Status.NeedsYou,
                actionLabel = stringResource(R.string.knowledge_ui_meetings_dismiss),
                onAction = callbacks.onDismissActionError,
                inlineAction = true,
            )
        }
        if (state.tab == MeetingsTab.Upcoming) {
            MeetingsUpcomingSection(state, callbacks)
        } else {
            MeetingsBookingsSection(state, callbacks)
        }
        JDivider()
    }
}
