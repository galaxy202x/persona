package persona.module.knowledge.recording

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JDatePickerDialog
import persona.core.designsystem.JTimePickerDialog
import persona.core.designsystem.JTextField
import persona.core.designsystem.LocalizedFormats
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.currentLocale
import persona.core.designsystem.icons.PersonaIcons
import persona.module.knowledge.R
import java.time.LocalDate
import java.time.LocalTime
import java.time.ZoneId

@Composable
internal fun MeetingsPasteForm(
    state: MeetingsUiState,
    callbacks: MeetingsCallbacks,
) {
    val form = state.paste
    val palette = PersonaTheme.palette
    val hasStart = form.startEpochMillis != null

    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        Text(
            stringResource(R.string.knowledge_ui_meetings_paste_label),
            style = PersonaTheme.type.label,
            color = palette.ink,
        )
        JTextField(
            value = form.input,
            onValueChange = callbacks.onPasteInput,
            modifier = Modifier.fillMaxWidth().testTag("meetings-paste-input"),
            placeholder = stringResource(R.string.knowledge_ui_meetings_paste_placeholder),
            singleLine = true,
            isError = form.error != null,
        )
        if (form.error != null) {
            Text(form.error, style = PersonaTheme.type.micro, color = palette.ink3)
        }

        MeetingsStartField(
            epochMillis = form.startEpochMillis,
            onSet = callbacks.onSetPasteStart,
        )
        Text(
            stringResource(R.string.knowledge_ui_meetings_paste_when_hint),
            style = PersonaTheme.type.micro,
            color = palette.ink3,
        )

        JButton(
            text = stringResource(
                if (hasStart) R.string.knowledge_ui_meetings_book else R.string.knowledge_ui_meetings_join_now,
            ),
            onClick = callbacks.onSubmitPaste,
            enabled = form.input.isNotBlank(),
            modifier = Modifier.fillMaxWidth().testTag("meetings-paste-submit"),
            kind = JButtonKind.Primary,
            size = JButtonSize.Medium,
            icon = PersonaIcons.video,
        )
    }
}

@Composable
private fun MeetingsStartField(
    epochMillis: Long?,
    onSet: (Long?) -> Unit,
) {
    val palette = PersonaTheme.palette
    val locale = currentLocale
    var pickingDate by remember { mutableStateOf(false) }
    var datePicked by remember { mutableStateOf<LocalDate?>(null) }
    var pickingTime by remember { mutableStateOf(false) }

    val label = epochMillis?.let {
        LocalizedFormats.format(java.time.Instant.ofEpochMilli(it), LocalizedFormats.DATE_TIME, locale)
    } ?: stringResource(R.string.knowledge_ui_meetings_paste_when)

    Row(
        Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        verticalAlignment = androidx.compose.ui.Alignment.CenterVertically,
    ) {
        Text(
            label,
            style = PersonaTheme.type.caption,
            color = palette.ink2,
            modifier = Modifier.weight(1f),
            maxLines = 1,
        )
        JButton(
            text = stringResource(R.string.knowledge_ui_meetings_paste_set_time),
            onClick = { pickingDate = true },
            modifier = Modifier.testTag("meetings-pick-start"),
            kind = JButtonKind.Quiet,
            size = JButtonSize.Small,
        )
        if (epochMillis != null) {
            JButton(
                text = stringResource(R.string.knowledge_ui_meetings_paste_clear_time),
                onClick = { onSet(null) },
                modifier = Modifier.testTag("meetings-clear-start"),
                kind = JButtonKind.Quiet,
                size = JButtonSize.Small,
                icon = PersonaIcons.close,
            )
        }
    }

    if (pickingDate) {
        JDatePickerDialog(
            initial = null,
            onPick = { date ->
                datePicked = date
                pickingTime = true
            },
            onDismiss = { pickingDate = false },
        )
    }
    if (pickingTime && datePicked != null) {
        JTimePickerDialog(
            initial = LocalTime.now(),
            onPick = { time ->
                val date = datePicked ?: return@JTimePickerDialog
                val zone = ZoneId.systemDefault()
                val millis = date.atTime(time).atZone(zone).toInstant().toEpochMilli()
                onSet(millis)
                datePicked = null
            },
            onDismiss = {
                pickingTime = false
                datePicked = null
            },
            title = stringResource(R.string.knowledge_ui_meetings_paste_when),
        )
    }
}
