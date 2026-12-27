package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Text
import persona.core.contracts.AnswerDelivery
import persona.core.contracts.Interaction
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerBuilder
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.ScreenOptionKind
import persona.core.domain.answer.normalizedPreview
import persona.core.domain.answer.parseReadOnlyQuestions
import persona.core.domain.answer.requestCommand
import persona.core.domain.tasks.SessionReviewPresentation
import persona.spacepro.R
import persona.spacepro.state.SpatialAnswerForm
import persona.spacepro.state.SpatialUiState

/** Keep unsent choices through inspector tab changes and review interruptions, isolated by window and server. */
@Composable
internal fun rememberSpatialAnswerDrafts(state: SpatialUiState): SpatialAnswerDrafts {
    val drafts = remember(state.machineTelemetry.hubGeneration) { SpatialAnswerDrafts() }
    val pending = state.actionableInteractions
    LaunchedEffect(drafts, pending) { drafts.retain(pending) }
    return drafts
}


internal class SpatialAnswerDrafts {
    private val drafts = mutableStateMapOf<String, Pair<SpatialAnswerForm, AnswerDraft>>()

    fun read(form: SpatialAnswerForm): AnswerDraft =
        drafts[form.occurrence]?.takeIf { it.first.matches(form.request) }?.second ?: form.initial

    fun save(form: SpatialAnswerForm, draft: AnswerDraft) {
        if (form.request.secret != true && form.request.fields.orEmpty().none { it.secret }) drafts[form.occurrence] = form to draft
    }

    fun retain(interactions: List<Interaction>) {
        if (drafts.isEmpty()) return
        val live = interactions.associateBy(SessionReviewPresentation::occurrenceKey)
        for ((key, entry) in drafts.toMap()) {
            if (live[key]?.let(entry.first::matches) != true) { val _ = drafts.remove(key) }
        }
    }
}

@Composable
internal fun SpatialAnswerFields(
    request: Interaction,
    drafts: SpatialAnswerDrafts,
    editable: Boolean,
    busy: Boolean,
    primary: Boolean,
    onResolve: (AnswerAction, AnswerDraft) -> Unit,
) {
    val form = remember(request) { SpatialAnswerForm(request) }
    val draft = drafts.read(form)
    val palette = LocalSpatialPalette.current
    val enabled = editable && !busy
    val status = when {
        request.answerDeliveryState == AnswerDelivery.Queued -> R.string.spacepro_answer_queued
        request.answerDeliveryState == AnswerDelivery.Unconfirmed -> R.string.spacepro_answer_unconfirmed
        busy -> null
        !editable -> R.string.spacepro_answer_on_computer
        request.kind == "question" && request.questions.isNullOrEmpty() -> R.string.spacepro_answer_on_computer
        request.kind == "screen" && form.screen?.options.isNullOrEmpty() -> R.string.spacepro_answer_on_computer
        else -> null
    }
    if (status != null) {
        Text(
            stringResource(status),
            modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
            color = palette.cautionText,
            style = spatialBodyStyle(),
        )
    }
    if (request.secret == true) return
    if (request.kind == "question") {
        val questions = remember(request) { parseReadOnlyQuestions(request) }
        questions.forEachIndexed { page, question ->
            val heading = if (questions.size > 1) {
                stringResource(R.string.spacepro_answer_position, page + 1, questions.size)
            } else null
            val label = listOfNotNull(heading, question.header?.takeIf(String::isNotBlank)).joinToString(" · ")
            if (label.isNotEmpty()) Text(label, style = spatialMetaStyle(), color = palette.secondaryInk)
            AnswerHeading(question.question, question.multiSelect)
            question.body?.takeIf(String::isNotBlank)?.let { body ->
                if (question.bodyFormat?.trim() == "markdown") SpatialMarkdownText(body, textColor = palette.secondaryInk)
                else Text(body, style = spatialBodyStyle(), color = palette.secondaryInk)
            }
            Column(
                modifier = if (question.multiSelect) Modifier else Modifier.selectableGroup(),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                question.options.forEachIndexed { index, option ->
                    AnswerChoice(
                        label = option.label,
                        detail = option.description,
                        preview = option.normalizedPreview,
                        selected = option.label in draft.picks[question.question].orEmpty(),
                        enabled = enabled && option.label.isNotBlank(),
                        multiple = question.multiSelect,
                    ) { drafts.save(form, form.pick(drafts.read(form), page, index)) }
                }
            }
            if (editable || busy || !draft.other[question.question].isNullOrEmpty()) {
                val prompt = if (question.options.isEmpty()) R.string.spacepro_answer_type else R.string.spacepro_answer_other
                AnswerText(
                    label = stringResource(prompt),
                    question = question.question,
                    value = draft.other[question.question].orEmpty(),
                    enabled = enabled,
                ) { drafts.save(form, form.type(drafts.read(form), page, it)) }
            }
        }
    } else {
        form.screen?.let { screen ->
            screen.header?.takeIf(String::isNotBlank)?.let { Text(it, style = spatialMetaStyle(), color = palette.secondaryInk) }
            AnswerHeading(screen.question, form.multi)
            val dialog = request.dialog
            listOfNotNull(dialog?.description, dialog?.command, request.requestCommand()?.command, screen.detail, dialog?.warning)
                .filter(String::isNotBlank).distinct().forEach {
                    Text(it, style = spatialBodyStyle(), color = if (it == dialog?.warning) palette.cautionText else palette.secondaryInk)
                }
            val inChat = screen.options.any { it.kind == ScreenOptionKind.Chat && draft.option == it.key }
            Column(
                modifier = if (form.multi) Modifier else Modifier.selectableGroup(),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                screen.options.forEach { option ->
                    if (option.kind == ScreenOptionKind.TypeSomething && form.multi) return@forEach
                    val checkbox = form.multi && option.kind == ScreenOptionKind.Plain
                    AnswerChoice(
                        label = option.label,
                        detail = option.detail,
                        selected = if (checkbox) !inChat && option.key in draft.selected else draft.option == option.key,
                        enabled = enabled && option.key.isNotBlank() && option.kind != ScreenOptionKind.Unknown,
                        multiple = checkbox,
                    ) { drafts.save(form, form.choose(drafts.read(form), option)) }
                }
            }
            val input = screen.options.firstOrNull {
                it.kind == ScreenOptionKind.TypeSomething && (form.multi || draft.option == it.key)
            }
            if (input != null && !inChat && (editable || busy || draft.text.isNotEmpty())) {
                AnswerText(
                    label = stringResource(R.string.spacepro_answer_type),
                    question = screen.question,
                    value = draft.text,
                    enabled = enabled,
                ) { drafts.save(form, drafts.read(form).copy(text = it)) }
            }
        }
    }
    if (status != null) return
    val action = form.submitAction(draft)
    Button(
        onClick = {
            // A final keystroke or pinch can precede the next frame. Never submit the previous snapshot.
            val current = drafts.read(form)
            if (enabled) form.submitAction(current)?.let { onResolve(it, current) }
        },
        modifier = Modifier.fillMaxWidth().spatialHitTarget(),
        enabled = enabled && action != null,
        colors = ButtonDefaults.buttonColors(
            containerColor = if (primary) palette.accentFill else palette.controlFill,
            contentColor = if (primary) palette.onAccent else palette.strongAccentInk,
        ),
    ) {
        Text(
            stringResource(if (busy) R.string.spacepro_answer_sending else R.string.spacepro_answer_submit),
            modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
            style = spatialBodyStyle(),
            maxLines = 1,
        )
    }
}

@Composable
private fun AnswerHeading(title: String, multiple: Boolean) {
    val palette = LocalSpatialPalette.current
    if (title.isNotBlank()) Text(
        title,
        style = spatialSubtitleStyle(),
        color = palette.primaryInk,
        modifier = Modifier.semantics { heading() },
    )
    if (multiple) Text(stringResource(R.string.spacepro_answer_multiple), style = spatialMetaStyle(), color = palette.secondaryInk)
}

@Composable
private fun AnswerChoice(
    label: String,
    detail: String?,
    selected: Boolean,
    enabled: Boolean,
    multiple: Boolean,
    preview: String? = null,
    onPick: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val display = remember(label) { AnswerBuilder.display(label) }
    val click = if (multiple) {
        Modifier.toggleable(selected, enabled = enabled, role = Role.Checkbox) { onPick() }
    } else Modifier.selectable(selected, enabled = enabled, role = Role.RadioButton, onClick = onPick)
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    Row(
        modifier = Modifier.fillMaxWidth().defaultMinSize(minHeight = SpatialTokens.HitMin)
            .clip(shape)
            .background(if (selected) palette.selectedSurface else palette.cardSurface)
            .border(SpatialTokens.Hairline, if (selected) palette.strongAccentInk else palette.subtleBorder, shape)
            .spatialAdaptiveHover()
            .then(click)
            .padding(SpatialTokens.FieldPaddingHorizontal),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        val marker = if (multiple) RoundedCornerShape(SpatialTokens.TightGap) else CircleShape
        Box(
            modifier = Modifier.size(SpatialTokens.WindowContentInset)
                .background(if (selected) palette.accentFill else Color.Transparent, marker)
                .border(SpatialTokens.Hairline, if (selected) palette.accentFill else palette.secondaryInk, marker),
            contentAlignment = Alignment.Center,
        ) {
            if (selected) SpatialLeadingIcon(R.drawable.ic_spacepro_check, tint = palette.onAccent)
        }
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.TightGap)) {
            Text(display.text, style = spatialBodyStyle(), color = if (enabled) palette.primaryInk else palette.secondaryInk)
            if (display.recommended) {
                Text(stringResource(R.string.spacepro_answer_recommended), style = spatialMetaStyle(), color = palette.strongAccentInk)
            }
            if (!detail.isNullOrBlank()) Text(detail, style = spatialMetaStyle(), color = palette.secondaryInk)
            if (preview != null) Text(
                preview,
                modifier = Modifier.fillMaxWidth().readingSurface(palette.codeCardBg).padding(SpatialTokens.GapCozy),
                style = spatialMetaStyle().copy(fontFamily = androidx.compose.ui.text.font.FontFamily.Monospace),
                color = palette.codeInk,
            )
        }
    }
}

@Composable
private fun AnswerText(label: String, question: String, value: String, enabled: Boolean, onChange: (String) -> Unit) {
    val palette = LocalSpatialPalette.current
    BasicTextField(
        value = value,
        onValueChange = onChange,
        enabled = enabled,
        cursorBrush = SolidColor(palette.strongAccentInk),
        textStyle = spatialBodyStyle().copy(color = palette.primaryInk),
        maxLines = 4,
        modifier = Modifier.fillMaxWidth().defaultMinSize(minHeight = SpatialTokens.HitMin)
            .readingSurface(palette.floatingGlass, SpatialTokens.ControlRadius)
            .spatialControlFocus()
            .semantics { contentDescription = "$question · $label" },
        decorationBox = { field ->
            Box(Modifier.padding(SpatialTokens.FieldPaddingHorizontal), contentAlignment = Alignment.CenterStart) {
                if (value.isEmpty()) Text(label, style = spatialBodyStyle(), color = palette.secondaryInk)
                field()
            }
        },
    )
}
