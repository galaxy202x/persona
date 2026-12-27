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
import persona.core.contracts.generated.MeetingJoinAction
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.JNotice
import persona.core.designsystem.JSpinner
import persona.core.designsystem.JTextField
import persona.core.designsystem.LocalizedFormats
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.currentLocale
import persona.core.designsystem.icons.PersonaIcons
import persona.module.knowledge.R

@Composable
internal fun MeetingsJoinStatusCard(
    join: MeetingsJoinCard,
    callbacks: MeetingsCallbacks,
) {
    val palette = PersonaTheme.palette
    val locale = currentLocale
    JCard(
        Modifier
            .fillMaxWidth()
            .padding(vertical = Tokens.Space.s)
            .testTag("meetings-join-status"),
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                if (join.phase == MeetingsJoinPhase.Joining || join.phase == MeetingsJoinPhase.Waiting) {
                    JSpinner()
                }
                Text(
                    text = joinHeadline(join),
                    style = PersonaTheme.type.bodyStrong,
                    color = palette.ink,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
            }

            if (join.message.isNotBlank()) {
                Text(
                    text = join.message,
                    style = PersonaTheme.type.caption,
                    color = palette.ink2,
                    maxLines = 4,
                    overflow = TextOverflow.Ellipsis,
                )
            }

            if (join.phase == MeetingsJoinPhase.Waiting && join.giveUpAt != null) {
                val time = formatMeetingClock(join.giveUpAt, locale)
                if (time.isNotEmpty()) {
                    Text(
                        text = stringResource(R.string.knowledge_ui_meetings_gives_up, time),
                        style = PersonaTheme.type.micro,
                        color = palette.ink3,
                    )
                }
            }

            if (join.phase == MeetingsJoinPhase.Failed &&
                join.action == MeetingJoinAction.Passcode
            ) {
                JTextField(
                    value = join.passcode,
                    onValueChange = callbacks.onJoinPasscode,
                    modifier = Modifier.fillMaxWidth().testTag("meetings-join-passcode"),
                    placeholder = stringResource(R.string.knowledge_ui_meetings_passcode),
                    singleLine = true,
                    enabled = true,
                )
            }

            when (join.phase) {
                MeetingsJoinPhase.Waiting -> {
                    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                        JButton(
                            text = stringResource(R.string.knowledge_ui_meetings_cancel),
                            onClick = callbacks.onCancelJoin,
                            modifier = Modifier.weight(1f).testTag("meetings-cancel-join"),
                            kind = JButtonKind.Destructive,
                            size = JButtonSize.Small,
                            enabled = !join.cancelling,
                            icon = PersonaIcons.close,
                        )
                    }
                    if (join.cancelError) {
                        JNotice(
                            text = stringResource(R.string.knowledge_ui_meetings_cancel_failed),
                            status = Status.NeedsYou,
                        )
                    }
                }

                MeetingsJoinPhase.Joined -> {
                    val recordingId = join.recordingId?.raw
                    if (!recordingId.isNullOrBlank()) {
                        JButton(
                            text = stringResource(R.string.knowledge_ui_meetings_open_notes),
                            onClick = { callbacks.onOpenRecording(recordingId) },
                            modifier = Modifier.fillMaxWidth().testTag("meetings-open-notes"),
                            kind = JButtonKind.Primary,
                            size = JButtonSize.Small,
                            icon = PersonaIcons.open,
                        )
                    }
                }

                MeetingsJoinPhase.Failed -> {
                    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                        if (join.retryable) {
                            JButton(
                                text = stringResource(R.string.knowledge_ui_meetings_try_again),
                                onClick = callbacks.onRetryJoin,
                                modifier = Modifier.weight(1f).testTag("meetings-retry-join"),
                                kind = JButtonKind.Primary,
                                size = JButtonSize.Small,
                            )
                        }
                        if (join.action == MeetingJoinAction.ProviderSettings) {
                            JButton(
                                text = stringResource(R.string.knowledge_ui_meetings_open_settings),
                                onClick = { callbacks.onOpenProviderSettings(join.provider) },
                                modifier = Modifier.weight(1f).testTag("meetings-provider-settings"),
                                kind = JButtonKind.Secondary,
                                size = JButtonSize.Small,
                                icon = PersonaIcons.settings,
                            )
                        }
                        JButton(
                            text = stringResource(R.string.knowledge_ui_meetings_dismiss),
                            onClick = callbacks.onDismissJoin,
                            modifier = Modifier.weight(1f).testTag("meetings-dismiss-join"),
                            kind = JButtonKind.Quiet,
                            size = JButtonSize.Small,
                        )
                    }
                    if (join.note == MeetingsJoinNote.Late) {
                        Text(
                            text = stringResource(R.string.knowledge_ui_meetings_cancel_late),
                            style = PersonaTheme.type.micro,
                            color = palette.ink3,
                        )
                    }
                }

                MeetingsJoinPhase.Joining -> Unit
            }
        }
    }
}

@Composable
private fun joinHeadline(join: MeetingsJoinCard): String = when (join.phase) {
    MeetingsJoinPhase.Joining -> stringResource(R.string.knowledge_ui_meetings_joining)
    MeetingsJoinPhase.Waiting -> stringResource(R.string.knowledge_ui_meetings_waiting)
    MeetingsJoinPhase.Joined -> stringResource(R.string.knowledge_ui_meetings_joined)
    MeetingsJoinPhase.Failed -> stringResource(R.string.knowledge_ui_meetings_failed_title)
}

/** Formats an RFC 3339 instant as HH:mm for the join card's deadline. */
internal fun formatMeetingClock(iso: String?, locale: java.util.Locale): String {
    val instant = parseMeetingInstant(iso) ?: return ""
    return LocalizedFormats.format24(instant, LocalizedFormats.TIME_24, locale)
}
