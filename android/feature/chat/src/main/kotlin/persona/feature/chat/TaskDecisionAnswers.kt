package persona.feature.chat

import androidx.compose.animation.animateContentSize
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.style.TextOverflow
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.api.AskAnswer
import persona.core.contracts.api.TaskAnswerDelivery
import persona.core.contracts.api.hubCodedFailure
import persona.core.designsystem.*
import persona.core.domain.tasks.AskDefault
import persona.core.domain.tasks.AskResponse
import persona.core.domain.tasks.asked
import persona.core.domain.tasks.blockedChoice
import persona.core.domain.tasks.blockedDecisionChoice
import persona.core.domain.tasks.blockedDecisionTerminal
import persona.core.domain.tasks.confirmsOptions
import persona.core.domain.tasks.decisionOptions
import persona.core.domain.tasks.fallback
import persona.core.domain.tasks.fixedResponses
import persona.core.domain.tasks.isRecordedDeliveryRefusal

/** What the row says once its round was answered from here. */
private sealed interface DecisionAnswered {
    data class Chosen(val option: String) : DecisionAnswered
    data object Pending : DecisionAnswered
    data object RecordedForSupervisor : DecisionAnswered
    data object Responded : DecisionAnswered

    /** Answered somewhere else meanwhile: the hub took nothing from here. */
    data object Handled : DecisionAnswered
}

private data class BlockedRefusalState(
    val choice: String,
    val dialog: String? = null,
    val terminal: SessionKey? = null,
)

/**
 * A decision answered on its row (#3804, docs/assistant/todos.md "Decisions the owner can answer"; the web's DecisionRow):
 * what is to be decided, where the task came from and stands in one line, each option with what it leads to (the
 * recommended one first and marked, and each option row directly clickable to choose or confirm it), what happens when
 * nobody answers, then the options as buttons, "Other…" (opens the task to answer in words) and a menu with the options
 * that do not fit and the fixed answers. An option of a step that cannot be undone or that others will see takes two
 * presses: the first arms it ("Confirm: <option>" on the action bar and "Tap again to confirm" on the option row). Every
 * answer goes through the accept route with the round the owner read.
 */
@Composable
internal fun TaskDecisionAnswers(
    todo: Todo,
    ask: TodoAsk,
    host: AssistantTaskHost,
    enabled: Boolean = true,
    onOpen: (() -> Unit)? = null,
    onExpandedChange: ((Boolean) -> Unit)? = null,
) {
    val options = ask.decisionOptions
    val busy by host.tasks.busy.collectAsStateWithLifecycle()
    val sending = "accept:${todo.id}" in busy
    val resources = LocalResources.current
    val locale = LocalizedFormats.locale(LocalContext.current)
    val haptics = rememberHaptics()
    var armed by remember(todo.id, ask) { mutableStateOf<Int?>(null) }
    var answered by remember(todo.id, ask.askedAt) { mutableStateOf<DecisionAnswered?>(null) }
    var refusal by remember(todo.id, ask.askedAt) { mutableStateOf<BlockedRefusalState?>(null) }
    var declining by remember(todo.id, ask.askedAt) { mutableStateOf(false) }
    var failure by remember(todo.id, ask) { mutableStateOf<String?>(null) }
    var changed by remember(todo.id, ask) { mutableStateOf(false) }
    var expanded by remember(todo.id, ask.askedAt) { mutableStateOf(false) }
    var questionOverflow by remember(todo.id, ask.askedAt, ask.asked) { mutableStateOf(false) }
    var backgroundOverflow by remember(todo.id, ask.askedAt, ask.background) { mutableStateOf(false) }
    var waitsOverflow by remember(todo.id, ask.askedAt, ask.costOfWaiting, ask.fallback) { mutableStateOf(false) }
    val optionOverflow = remember(todo.id, ask.askedAt, options) { mutableStateMapOf<Int, Boolean>() }
    val hasOverflow = questionOverflow || backgroundOverflow || waitsOverflow || optionOverflow.values.any { it }
    val kept = ask.blockedChoice ?: todo.blockedDecisionChoice() ?: refusal?.choice
    val terminalTarget = refusal?.terminal
        ?: todo.blockedDecisionTerminal()
        ?: host.tasks.lead(todo, host.sessions)?.key
    val latestOnExpandedChange by rememberUpdatedState(onExpandedChange)
    LaunchedEffect(expanded) { latestOnExpandedChange?.invoke(expanded) }
    DisposableEffect(todo.id, ask.askedAt) { onDispose { latestOnExpandedChange?.invoke(false) } }
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val rowInteractive = enabled && !sending && answered == null
    val rowAlpha = when {
        !enabled || sending -> 0.45f
        answered != null -> 0.65f
        else -> 1f
    }
    val rowShape = PersonaTheme.shapes.controlShape
    val wellFill = if (palette.sunken == palette.surface) palette.surfaceStrong else palette.sunken
    val tapToConfirm = stringResource(R.string.chat_decision_tap_to_confirm)

    fun answer(answer: AskAnswer, done: DecisionAnswered) {
        failure = null; changed = false; declining = false
        host.tasks.answerTaskWithDelivery(
            todo = todo,
            answer = answer,
            onError = { err ->
                if (isRecordedDeliveryRefusal(err) && answer is AskAnswer.Option) {
                    val coded = hubCodedFailure(err)
                    val term = if (!coded?.machineId.isNullOrBlank() && !coded?.sessionId.isNullOrBlank()) {
                        SessionKey(coded!!.machineId!!, coded.sessionId!!)
                    } else null
                    refusal = BlockedRefusalState(choice = answer.label, dialog = coded?.dialog, terminal = term)
                    armed = null
                } else {
                    failure = operationFeedback(err).text.resolve(resources)
                }
            },
            onChanged = { changed = true },
            onDone = { taken, delivery ->
                armed = null
                answered = when {
                    !taken -> DecisionAnswered.Handled
                    delivery == TaskAnswerDelivery.Pending -> DecisionAnswered.Pending
                    delivery == TaskAnswerDelivery.RecordedForSupervisor -> DecisionAnswered.RecordedForSupervisor
                    else -> done
                }
            },
        )
    }
    fun declineBlocked() {
        if (!rowInteractive) return
        failure = null; changed = false; declining = true
        host.tasks.declineBlockedAsk(
            todo = todo,
            onError = { err ->
                declining = false
                failure = operationFeedback(err).text.resolve(resources)
            },
            onChanged = {
                declining = false
                changed = true
            },
            onDone = { taken, _ ->
                declining = false
                answered = if (taken) DecisionAnswered.RecordedForSupervisor else DecisionAnswered.Handled
            },
        )
    }
    fun choose(index: Int) {
        if (!rowInteractive) return
        if (ask.confirmsOptions && armed != index) { armed = index; return }
        answer(AskAnswer.Option(options[index].label), DecisionAnswered.Chosen(options[index].label))
    }
    // Another way to answer: the task's own page from a list; on that page, the composer routed to the task.
    val other = onOpen ?: { host.tasks.setRoute(host.conversation, todo.id); host.sheet.value = null }

    // The compact padding keeps the answers in reach in the tray, whose height is bounded.
    JCard(Modifier.fillMaxWidth().testTag("assistant-task-decision-${todo.id}"), padding = Tokens.Space.m) {
        Column(
            modifier = Modifier.animateContentSize(PersonaTheme.motion.size()),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            if (onOpen != null) Text(todo.title, style = type.caption, color = palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text(
                cardLinkAnnotatedString(ask.asked, inlineCodeStyle = true),
                Modifier.testTag("decision-question"),
                style = type.bodyStrong,
                color = palette.ink,
                maxLines = if (expanded) Int.MAX_VALUE else 5,
                overflow = TextOverflow.Ellipsis,
                onTextLayout = { if (!expanded) questionOverflow = it.hasVisualOverflow },
            )
            ask.background?.takeIf(String::isNotBlank)?.let {
                Text(
                    cardLinkAnnotatedString(it),
                    Modifier.testTag("decision-background"),
                    style = type.caption,
                    color = palette.ink2,
                    maxLines = if (expanded) Int.MAX_VALUE else 2,
                    overflow = TextOverflow.Ellipsis,
                    onTextLayout = { result -> if (!expanded) backgroundOverflow = result.hasVisualOverflow },
                )
            }
            if (ask.forBriefing) ForBriefingMark()
            TodoCardLinks(ask.links, ask.link)
            if (kept == null) {
                Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.sm)) {
                    options.forEachIndexed { index, option ->
                        val isArmed = ask.confirmsOptions && armed == index && answered == null
                        val rowFill = if (isArmed) palette.accentSoft else wellFill
                        val rowBorder = if (isArmed) palette.accent else palette.line
                        val rowBorderWidth = if (isArmed) Tokens.Size.lineMedium else Tokens.Size.line
                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .heightIn(min = Tokens.MinTouch.android)
                                .testTag("decision-leads-$index")
                                .stableAlpha(rowAlpha)
                                .clip(rowShape)
                                .background(rowFill)
                                .border(rowBorderWidth, rowBorder, rowShape)
                                .clickable(enabled = rowInteractive, role = Role.Button, onClick = haptics.tapped { choose(index) })
                                .semantics { if (isArmed) stateDescription = tapToConfirm }
                                .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s),
                            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs, Alignment.CenterVertically),
                        ) {
                            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                                ExactLinkTouchBounds {
                                    Text(
                                        cardLinkAnnotatedString(option.label),
                                        Modifier.weight(1f, fill = false),
                                        style = type.callout,
                                        color = palette.ink,
                                        maxLines = if (expanded) Int.MAX_VALUE else 2,
                                        overflow = TextOverflow.Ellipsis,
                                        onTextLayout = { result -> if (!expanded) optionOverflow[index * 2] = result.hasVisualOverflow },
                                    )
                                }
                                if (index == 0) JTag(stringResource(R.string.chat_decision_recommended))
                            }
                            option.leadsTo?.takeIf(String::isNotBlank)?.let {
                                ExactLinkTouchBounds {
                                    Text(
                                        cardLinkAnnotatedString(it),
                                        style = type.caption,
                                        color = palette.ink2,
                                        maxLines = if (expanded) Int.MAX_VALUE else 2,
                                        overflow = TextOverflow.Ellipsis,
                                        onTextLayout = { result -> if (!expanded) optionOverflow[index * 2 + 1] = result.hasVisualOverflow },
                                    )
                                }
                            }
                            if (isArmed) {
                                Text(tapToConfirm, Modifier.testTag("decision-leads-confirm-$index"), style = type.labelSmall,
                                    color = palette.accent, maxLines = 1, overflow = TextOverflow.Ellipsis)
                            }
                        }
                    }
                }
            }
            val fallback = when (val default = ask.fallback) {
                is AskDefault.TakenAt -> stringResource(R.string.chat_decision_default_at,
                    LocalizedFormats.format(default.at, LocalizedFormats.MONTH_DAY_TIME, locale))
                AskDefault.Never -> stringResource(R.string.chat_decision_default_never)
                null -> null
            }
            // what happens when nobody answers, then what waiting costs: one quiet line
            val cost = ask.costOfWaiting?.takeIf(String::isNotBlank)?.let { stringResource(R.string.chat_decision_cost, it) }
            val waits = if (fallback != null && cost != null) stringResource(persona.core.designsystem.R.string.designsystem_core_dot_joined, fallback, cost)
                else fallback ?: cost
            waits?.let {
                Text(
                    it,
                    Modifier.testTag("decision-default"),
                    style = type.caption,
                    color = palette.ink2,
                    maxLines = if (expanded) Int.MAX_VALUE else 3,
                    overflow = TextOverflow.Ellipsis,
                    onTextLayout = { result -> if (!expanded) waitsOverflow = result.hasVisualOverflow },
                )
            }
            if (hasOverflow || expanded) {
                JTextButton(
                    text = stringResource(
                        if (expanded) persona.core.designsystem.R.string.designsystem_show_less
                        else persona.core.designsystem.R.string.designsystem_show_full_text,
                    ),
                    onClick = { expanded = !expanded },
                    modifier = Modifier.testTag("decision-expand-toggle"),
                )
            }
            failure?.let {
                Text(
                    stringResource(R.string.chat_decision_failed, it),
                    Modifier.testTag("decision-failure"),
                    style = type.caption,
                    color = palette.danger.text,
                )
            }
            if (changed) Text(stringResource(R.string.chat_tray_accept_changed), style = type.caption, color = palette.cautionText)
            when (val done = answered) {
                null -> {
                    if (kept != null) {
                        BlockedRoundSection(
                            chosen = kept,
                            dialog = refusal?.dialog,
                            enabled = enabled,
                            sendingAgain = sending && !declining,
                            declining = sending && declining,
                            onSendAgain = { answer(AskAnswer.Option(kept), DecisionAnswered.Chosen(kept)) },
                            onOpenTerminal = if (terminalTarget != null && host.onOpenTerminal != null) {
                                { host.onOpenTerminal.invoke(terminalTarget) }
                            } else null,
                            onDontHandle = ::declineBlocked,
                            testTagPrefix = "decision-blocked",
                        )
                    } else {
                        // a fixed answer given before (it still waits: Persona is to ask again with the background)
                        if (!ask.response.isNullOrBlank()) Text(stringResource(R.string.chat_decision_responded), style = type.caption, color = palette.ink2,
                            maxLines = 1, overflow = TextOverflow.Ellipsis)
                        DecisionAnswers(
                            options = options.mapIndexed { index, option ->
                                JAction(if (armed == index) stringResource(R.string.chat_decision_confirm, option.label) else option.label,
                                    subtitle = option.leadsTo?.takeIf(String::isNotBlank), enabled = enabled) { choose(index) }
                            },
                            other = JAction(stringResource(R.string.chat_decision_other), enabled = enabled, onClick = other),
                            more = ask.fixedResponses.map { response ->
                                val (label, detail) = when (response) {
                                    AskResponse.DecideYourself -> R.string.chat_decision_decide_yourself to R.string.chat_decision_decide_yourself_detail
                                    AskResponse.NotWhatIAsked -> R.string.chat_decision_not_what_i_asked to R.string.chat_decision_not_what_i_asked_detail
                                    AskResponse.ExplainFirst -> R.string.chat_decision_explain_first to R.string.chat_decision_explain_first_detail
                                }
                                JAction(stringResource(label), subtitle = stringResource(detail), enabled = enabled) {
                                    answer(AskAnswer.Response(response.code), DecisionAnswered.Responded)
                                }
                                // ending the task without an answer stays possible, as before the options (#3038)
                            } + JAction(stringResource(R.string.chat_tray_finish_now), enabled = enabled, separatorBefore = true) {
                                failure = null; changed = false
                                host.tasks.finishTaskNow(todo, { failure = operationFeedback(it).text.resolve(resources) }, { changed = true })
                            },
                            overflowLabel = stringResource(R.string.chat_decision_more), modifier = Modifier.testTag("decision-answers"), busy = sending,
                        )
                        DecisionSecondOpinionSection(
                            todoId = todo.id,
                            title = todo.title,
                            ask = ask,
                            manager = todo.manager ?: host.manager,
                            reviewApi = host.review,
                            enabled = enabled && !sending,
                        )
                        if (sending) JSpinner()
                    }
                }
                else -> Text(when (done) {
                    is DecisionAnswered.Chosen -> stringResource(R.string.chat_decision_chosen, done.option)
                    DecisionAnswered.Pending -> stringResource(persona.core.designsystem.R.string.designsystem_blocked_round_pending_delivery)
                    DecisionAnswered.RecordedForSupervisor -> stringResource(persona.core.designsystem.R.string.designsystem_blocked_round_handed_to_supervisor)
                    DecisionAnswered.Responded -> stringResource(R.string.chat_decision_responded)
                    DecisionAnswered.Handled -> stringResource(R.string.chat_decision_handled)
                }, Modifier.testTag("decision-done"), style = type.callout, color = palette.ink2, maxLines = 2, overflow = TextOverflow.Ellipsis)
            }
        }
    }
}
