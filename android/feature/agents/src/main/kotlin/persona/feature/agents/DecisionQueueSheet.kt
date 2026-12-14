package persona.feature.agents

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import kotlinx.coroutines.launch
import persona.core.contracts.SessionKey
import persona.core.contracts.TodoDecisionBatchResult
import persona.core.contracts.generated.TodoDecisionCauseKind
import persona.core.designsystem.BlockedRoundSection
import persona.core.designsystem.ContentTokens
import persona.core.designsystem.JButton
import persona.core.designsystem.TodoCardLinks
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.JCheckbox
import persona.core.designsystem.JChip
import persona.core.designsystem.JDivider
import persona.core.designsystem.JEmptyState
import persona.core.designsystem.JIcon
import persona.core.designsystem.JLinearProgress
import persona.core.designsystem.JNotice
import persona.core.designsystem.JSegment
import persona.core.designsystem.JSegmented
import persona.core.designsystem.JSheet
import persona.core.designsystem.JTag
import persona.core.designsystem.JTextButton
import persona.core.designsystem.JTextField
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.Tone
import persona.core.designsystem.cardLinkAnnotatedString
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.tasks.ClusteredDecisionGroup
import persona.core.domain.tasks.PendingDecisionItem
import persona.feature.chat.DecisionSecondOpinionSection

/**
 * Compact entry banner at the top of `TodosScreen` (mirrors Web `TodoDecisionQueueTrigger`).
 * Opens the Decision Queue sheet for rapid card-by-card or batch resolution.
 */
@Composable
internal fun TodoDecisionQueueTrigger(
    count: Int,
    onOpen: () -> Unit,
    modifier: Modifier = Modifier,
) {
    if (count <= 0) return
    val palette = PersonaTheme.palette
    val shape = PersonaTheme.shapes.controlShape
    Row(
        modifier = modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.surface)
            .border(ContentTokens.hairline, palette.needsYou.dot, shape)
            .clickable(role = Role.Button, onClick = onOpen)
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s)
            .testTag("todos-decision-queue-open"),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        JIcon(PersonaIcons.waitsForYou, contentDescription = null, size = Tokens.Space.l, tint = palette.needsYou.text)
        Text(
            stringResource(R.string.agents_decision_queue_open, count),
            style = PersonaTheme.type.label,
            color = palette.needsYou.text,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )
        JIcon(PersonaIcons.disclosure, contentDescription = null, size = Tokens.Space.l, tint = palette.needsYou.text)
    }
}

/**
 * Modal Decision Queue sheet supporting both mobile focused card flow (`1 / N`, Decide & next, Skip, empty done state)
 * and Web-aligned Batch mode (Mode A explicit options, Mode B multi-select shared reply, server same-cause groups,
 * two-step irreversible/external confirmation, partial failure preservation, and 409 stale-round refresh).
 */
@Composable
internal fun DecisionQueueSheet(
    state: DecisionQueueState,
    items: List<PendingDecisionItem>,
    onOpenTodo: (String) -> Unit,
    onOpenTerminal: ((SessionKey) -> Unit)? = null,
) {
    if (!state.open) return
    val scope = rememberCoroutineScope()
    val fallbackError = stringResource(R.string.agents_decision_queue_item_failed)

    LaunchedEffect(state.open) {
        if (state.open) state.loadGroups()
    }

    JSheet(
        onDismiss = { state.closeQueue() },
        title = stringResource(R.string.agents_decision_queue_title),
        dismissible = !state.submitting,
        scrollable = true,
    ) {
        Column(
            modifier = Modifier.fillMaxWidth().testTag("decision-queue-panel"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
        ) {
            val active = state.activeItems(items)
            if (active.isEmpty()) {
                DecisionQueueEmptyState(
                    submittedCount = state.sessionSubmittedCount,
                    onClose = { state.closeQueue() },
                )
            } else {
                JSegmented(
                    options = listOf(
                        JSegment(stringResource(R.string.agents_decision_queue_mode_focus)),
                        JSegment(stringResource(R.string.agents_decision_queue_mode_batch), count = active.size),
                    ),
                    selected = if (state.mode == DecisionQueueMode.Focus) 0 else 1,
                    onSelect = { index ->
                        state.disarmConfirmation()
                        state.mode = if (index == 0) DecisionQueueMode.Focus else DecisionQueueMode.Batch
                    },
                    modifier = Modifier.fillMaxWidth().testTag("decision-queue-mode-switch"),
                    compact = true,
                )

                state.requestError?.let { errorText ->
                    JNotice(
                        text = errorText,
                        modifier = Modifier.fillMaxWidth().testTag("decision-queue-error"),
                        status = Status.NeedsYou,
                        icon = PersonaIcons.error,
                    )
                }

                when (state.mode) {
                    DecisionQueueMode.Focus -> FocusDecisionContent(
                        state = state,
                        items = items,
                        fallbackError = fallbackError,
                        onOpenTodo = onOpenTodo,
                        onOpenTerminal = onOpenTerminal,
                        onDecide = { scope.launch { state.decideCurrent(items, fallbackError) } },
                        onSendAgainBlocked = { item -> scope.launch { state.resendBlocked(item, items, fallbackError) } },
                        onDeclineBlocked = { item -> scope.launch { state.declineBlocked(item, items, fallbackError) } },
                        onRefresh = { scope.launch { state.refresh(fallbackError) } },
                    )
                    DecisionQueueMode.Batch -> BatchDecisionContent(
                        state = state,
                        items = items,
                        fallbackError = fallbackError,
                        onOpenTodo = onOpenTodo,
                        onOpenTerminal = onOpenTerminal,
                        onSubmit = { scope.launch { state.submitBatch(items, fallbackError) } },
                        onSendAgainBlocked = { item -> scope.launch { state.resendBlocked(item, items, fallbackError) } },
                        onDeclineBlocked = { item -> scope.launch { state.declineBlocked(item, items, fallbackError) } },
                        onRefresh = { scope.launch { state.refresh(fallbackError) } },
                    )
                }
            }
            Spacer(Modifier.height(Tokens.Space.xs))
        }
    }
}

@Composable
private fun DecisionQueueEmptyState(
    submittedCount: Int,
    onClose: () -> Unit,
) {
    JEmptyState(
        title = stringResource(R.string.agents_decision_queue_empty_title),
        description = if (submittedCount > 0) {
            stringResource(R.string.agents_decision_queue_empty_done_desc, submittedCount)
        } else {
            stringResource(R.string.agents_decision_queue_empty_desc)
        },
        icon = PersonaIcons.success,
        modifier = Modifier.fillMaxWidth().testTag("decision-queue-empty"),
        action = {
            JButton(
                text = stringResource(R.string.agents_decision_queue_done),
                onClick = onClose,
                modifier = Modifier.testTag("decision-queue-empty-done"),
            )
        },
    )
}

@Composable
private fun FocusDecisionContent(
    state: DecisionQueueState,
    items: List<PendingDecisionItem>,
    fallbackError: String,
    onOpenTodo: (String) -> Unit,
    onOpenTerminal: ((SessionKey) -> Unit)?,
    onDecide: () -> Unit,
    onSendAgainBlocked: (PendingDecisionItem) -> Unit,
    onDeclineBlocked: (PendingDecisionItem) -> Unit,
    onRefresh: () -> Unit,
) {
    val current = state.currentFocusItem(items) ?: return
    val (pos, total) = state.focusPosition(items) ?: return
    val palette = PersonaTheme.palette
    val choice = state.choices[current.roundKey]
    val result = state.resultsByRound[current.roundKey]
    val ready = state.buildFocusPayload(current) != null
    val confirmArmed = state.isFocusConfirmArmed(current)
    val blockedChoice = current.effectiveBlockedChoice

    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Text(
            stringResource(R.string.agents_decision_queue_progress, pos, total),
            style = PersonaTheme.type.label,
            color = palette.ink,
            modifier = Modifier.testTag("decision-queue-focus-progress"),
        )
        JLinearProgress(
            progress = pos.toFloat() / total.coerceAtLeast(1).toFloat(),
            modifier = Modifier.weight(1f),
        )
        if (total > 1) {
            JTextButton(
                text = stringResource(R.string.agents_decision_queue_previous),
                onClick = { state.focusPrevious(items) },
                enabled = !state.submitting,
                modifier = Modifier.testTag("decision-queue-prev"),
            )
            JTextButton(
                text = stringResource(R.string.agents_decision_queue_next),
                onClick = { state.focusNext(items) },
                enabled = !state.submitting,
                modifier = Modifier.testTag("decision-queue-next"),
            )
        }
    }

    Text(
        stringResource(R.string.agents_decision_queue_focus_hint),
        style = PersonaTheme.type.caption,
        color = palette.ink3,
    )

    if (confirmArmed) {
        JNotice(
            text = stringResource(R.string.agents_decision_queue_confirm_single),
            modifier = Modifier.fillMaxWidth().testTag("decision-queue-confirm-banner"),
            status = Status.NeedsYou,
            icon = PersonaIcons.allowEverything,
        )
    }

    JCard(
        modifier = Modifier.fillMaxWidth().testTag("decision-queue-focus-card-${current.todoId}"),
        status = if (confirmArmed || current.requiresConfirmation || blockedChoice != null) Status.NeedsYou else null,
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            DecisionCardHeader(
                item = current,
                settled = false,
                onOpenTodo = {
                    state.closeQueue()
                    onOpenTodo(current.todoId)
                },
            )
            DecisionCardContextBody(item = current)
            if (blockedChoice != null) {
                val blockedTerminal = current.terminal
                BlockedRoundSection(
                    chosen = blockedChoice,
                    enabled = !state.submitting,
                    sendingAgain = state.submitting,
                    onSendAgain = { onSendAgainBlocked(current) },
                    onOpenTerminal = if (blockedTerminal != null && onOpenTerminal != null) {
                        {
                            state.closeQueue()
                            onOpenTerminal(blockedTerminal)
                        }
                    } else null,
                    onDontHandle = { onDeclineBlocked(current) },
                    testTagPrefix = "decision-queue-blocked-${current.todoId}",
                )
            } else {
                DecisionOptionsSection(
                    item = current,
                    choice = choice,
                    enabled = !state.submitting,
                    onToggleOption = { option -> state.toggleOption(current.roundKey, option) },
                )
                DecisionSecondOpinionSection(
                    todoId = current.todoId,
                    title = current.title,
                    ask = current.ask,
                    manager = current.manager,
                    enabled = !state.submitting,
                )
                val replyText = (choice as? DecisionDraftChoice.Reply)?.text.orEmpty()
                JTextField(
                    value = replyText,
                    onValueChange = { state.setCustomReply(current.roundKey, it) },
                    modifier = Modifier.fillMaxWidth().testTag("decision-queue-focus-reply"),
                    label = stringResource(R.string.agents_decision_queue_note_label),
                    placeholder = stringResource(R.string.agents_decision_queue_note_placeholder),
                    enabled = !state.submitting,
                    minLines = 1,
                    maxLines = 3,
                )
            }
            DecisionItemResultFeedback(
                result = result,
                fallbackError = fallbackError,
                submitting = state.submitting,
                refreshing = state.refreshing,
                onRefresh = onRefresh,
            )
        }
    }

    if (blockedChoice == null) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            if (confirmArmed) {
                JButton(
                    text = stringResource(R.string.agents_todo_cancel),
                    onClick = { state.disarmConfirmation() },
                    kind = JButtonKind.Secondary,
                    size = JButtonSize.Medium,
                    enabled = !state.submitting,
                    modifier = Modifier.testTag("decision-queue-disarm"),
                )
            } else {
                JButton(
                    text = stringResource(R.string.agents_decision_queue_skip),
                    onClick = { state.skipCurrent(items) },
                    kind = JButtonKind.Secondary,
                    size = JButtonSize.Medium,
                    enabled = !state.submitting,
                    modifier = Modifier.testTag("decision-queue-skip"),
                )
            }
            val primaryLabel = when {
                confirmArmed -> stringResource(R.string.agents_decision_queue_confirm_decide)
                total > 1 -> stringResource(R.string.agents_decision_queue_decide_next)
                else -> stringResource(R.string.agents_decision_queue_decide_last)
            }
            JButton(
                text = primaryLabel,
                onClick = onDecide,
                kind = JButtonKind.Primary,
                size = JButtonSize.Medium,
                enabled = ready && !state.submitting,
                loading = state.submitting,
                modifier = Modifier.weight(1f).testTag("decision-queue-decide"),
            )
        }
    } else if (total > 1) {
        JButton(
            text = stringResource(R.string.agents_decision_queue_skip),
            onClick = { state.skipCurrent(items) },
            kind = JButtonKind.Secondary,
            size = JButtonSize.Medium,
            enabled = !state.submitting,
            modifier = Modifier.fillMaxWidth().testTag("decision-queue-skip"),
        )
    }
}

@Composable
private fun BatchDecisionContent(
    state: DecisionQueueState,
    items: List<PendingDecisionItem>,
    fallbackError: String,
    onOpenTodo: (String) -> Unit,
    onOpenTerminal: ((SessionKey) -> Unit)?,
    onSubmit: () -> Unit,
    onSendAgainBlocked: (PendingDecisionItem) -> Unit,
    onDeclineBlocked: (PendingDecisionItem) -> Unit,
    onRefresh: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val active = state.activeItems(items)
    val payload = state.buildBatchPayload(items)
    val twoStepIds = state.twoStepReadyTodoIds(items, payload)
    val confirmArmed = state.isBatchConfirmArmed(items)
    val checkedActiveCount = state.checkedActiveCount(items)
    val allActiveChecked = state.allActiveChecked(items)
    val otherGroupLabel = stringResource(R.string.agents_decision_queue_group_other)
    val clustered = state.clusteredGroups(items, otherGroupLabel)

    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Text(
            stringResource(R.string.agents_decision_queue_hint),
            style = PersonaTheme.type.caption,
            color = palette.ink3,
            modifier = Modifier.weight(1f),
        )
    }

    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        JTextButton(
            text = stringResource(R.string.agents_todo_bulk_select_all),
            onClick = { state.selectAllActive(items) },
            enabled = !state.submitting && !allActiveChecked,
            modifier = Modifier.testTag("decision-queue-select-all"),
        )
        JTextButton(
            text = stringResource(R.string.agents_decision_queue_clear_selection),
            onClick = { state.clearChecked() },
            enabled = !state.submitting && checkedActiveCount > 0,
            modifier = Modifier.testTag("decision-queue-clear-selection"),
        )
    }

    if (confirmArmed) {
        JNotice(
            text = stringResource(R.string.agents_decision_queue_confirm_banner, twoStepIds.size),
            modifier = Modifier.fillMaxWidth().testTag("decision-queue-confirm-banner"),
            status = Status.NeedsYou,
            icon = PersonaIcons.allowEverything,
        )
    }

    state.lastSummary?.let { summary ->
        if (state.requestError == null) {
            JNotice(
                text = if (summary.failed > 0) {
                    stringResource(R.string.agents_decision_queue_partial, summary.succeeded, summary.failed)
                } else {
                    stringResource(R.string.agents_decision_queue_all_ok, summary.succeeded)
                },
                modifier = Modifier.fillMaxWidth().testTag("decision-queue-summary"),
                status = if (summary.failed > 0) Status.NeedsYou else Status.Working,
                icon = if (summary.failed > 0) PersonaIcons.error else PersonaIcons.success,
            )
        }
    }

    if (clustered == null) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            items.forEach { item ->
                BatchDecisionItemCard(
                    item = item,
                    state = state,
                    armed = confirmArmed && item.todoId in twoStepIds,
                    fallbackError = fallbackError,
                    onOpenTodo = onOpenTodo,
                    onOpenTerminal = onOpenTerminal,
                    onSendAgainBlocked = onSendAgainBlocked,
                    onDeclineBlocked = onDeclineBlocked,
                    onRefresh = onRefresh,
                )
            }
        }
    } else {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
            clustered.forEach { group ->
                BatchDecisionGroupSection(
                    group = group,
                    state = state,
                    confirmArmed = confirmArmed,
                    twoStepIds = twoStepIds,
                    fallbackError = fallbackError,
                    onOpenTodo = onOpenTodo,
                    onOpenTerminal = onOpenTerminal,
                    onSendAgainBlocked = onSendAgainBlocked,
                    onDeclineBlocked = onDeclineBlocked,
                    onRefresh = onRefresh,
                )
            }
        }
    }

    // Mode B: shared custom reply composer for checked items (mirrors Web DecisionQueuePanel).
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(PersonaTheme.shapes.controlShape)
            .background(palette.sunken)
            .padding(Tokens.Space.m),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        Text(
            stringResource(R.string.agents_decision_queue_shared_label, checkedActiveCount),
            style = PersonaTheme.type.labelSmall,
            color = palette.ink2,
        )
        JTextField(
            value = state.sharedReply,
            onValueChange = { state.updateSharedReply(it) },
            modifier = Modifier.fillMaxWidth().testTag("decision-queue-shared-reply"),
            placeholder = stringResource(R.string.agents_decision_queue_shared_placeholder),
            enabled = !state.submitting,
            singleLine = true,
        )
    }

    JDivider()

    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Text(
            stringResource(R.string.agents_decision_queue_ready_count, payload.size, active.size),
            style = PersonaTheme.type.labelSmall,
            color = palette.ink2,
            modifier = Modifier.weight(1f).testTag("decision-queue-ready-count"),
        )
        if (confirmArmed) {
            JTextButton(
                text = stringResource(R.string.agents_todo_cancel),
                onClick = { state.disarmConfirmation() },
                enabled = !state.submitting,
                modifier = Modifier.testTag("decision-queue-disarm"),
            )
        }
        JButton(
            text = if (confirmArmed) {
                stringResource(R.string.agents_decision_queue_confirm_submit, payload.size)
            } else {
                stringResource(R.string.agents_decision_queue_submit, payload.size)
            },
            onClick = onSubmit,
            kind = JButtonKind.Primary,
            size = JButtonSize.Medium,
            enabled = !state.submitting && payload.isNotEmpty(),
            loading = state.submitting,
            modifier = Modifier.testTag("decision-queue-submit"),
        )
    }
}

@Composable
private fun BatchDecisionGroupSection(
    group: ClusteredDecisionGroup,
    state: DecisionQueueState,
    confirmArmed: Boolean,
    twoStepIds: Set<String>,
    fallbackError: String,
    onOpenTodo: (String) -> Unit,
    onOpenTerminal: ((SessionKey) -> Unit)?,
    onSendAgainBlocked: (PendingDecisionItem) -> Unit,
    onDeclineBlocked: (PendingDecisionItem) -> Unit,
    onRefresh: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val uriHandler = LocalUriHandler.current
    val activeInGroup = group.items.filter { !it.isBlocked && it.roundKey !in state.settledRounds }
    val allChecked = activeInGroup.isNotEmpty() && activeInGroup.all { it.roundKey in state.checkedRounds }
    val kindLabel = when (group.causeKind) {
        TodoDecisionCauseKind.SharedBlocker -> stringResource(R.string.agents_decision_queue_cause_shared_blocker)
        TodoDecisionCauseKind.SharedPr -> stringResource(R.string.agents_decision_queue_cause_same_pr)
        else -> null
    }
    val selectGroupDesc = stringResource(R.string.agents_decision_queue_select_group, group.label)

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(PersonaTheme.shapes.controlShape)
            .background(palette.sunken)
            .padding(Tokens.Space.s)
            .testTag("decision-queue-group-${group.key}"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            JCheckbox(
                checked = allChecked,
                onCheckedChange = { state.toggleGroupChecked(group.items) },
                enabled = !state.submitting && activeInGroup.isNotEmpty(),
                modifier = Modifier
                    .semantics { contentDescription = selectGroupDesc }
                    .testTag("decision-queue-group-select-${group.key}"),
            )
            if (kindLabel != null) {
                JTag(kindLabel)
            }
            val groupUrl = group.url
            Text(
                group.label,
                style = PersonaTheme.type.label,
                color = if (groupUrl != null) palette.accent else palette.ink,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier
                    .weight(1f)
                    .then(
                        if (groupUrl != null) Modifier.clickable { val _ = runCatching { uriHandler.openUri(groupUrl) } }
                        else Modifier,
                    ),
            )
            JTag(group.items.size.toString())
        }
        group.items.forEach { item ->
            BatchDecisionItemCard(
                item = item,
                state = state,
                armed = confirmArmed && item.todoId in twoStepIds,
                fallbackError = fallbackError,
                onOpenTodo = onOpenTodo,
                onOpenTerminal = onOpenTerminal,
                onSendAgainBlocked = onSendAgainBlocked,
                onDeclineBlocked = onDeclineBlocked,
                onRefresh = onRefresh,
            )
        }
    }
}

@Composable
private fun BatchDecisionItemCard(
    item: PendingDecisionItem,
    state: DecisionQueueState,
    armed: Boolean,
    fallbackError: String,
    onOpenTodo: (String) -> Unit,
    onOpenTerminal: ((SessionKey) -> Unit)?,
    onSendAgainBlocked: (PendingDecisionItem) -> Unit,
    onDeclineBlocked: (PendingDecisionItem) -> Unit,
    onRefresh: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val key = item.roundKey
    val result = state.resultsByRound[key]
    val settled = result?.ok == true
    val blockedChoice = item.effectiveBlockedChoice
    val choice = state.choices[key]
    val checked = key in state.checkedRounds
    val willUseShared = !settled && blockedChoice == null && choice == null && checked && state.sharedReply.trim().isNotEmpty()
    val selectItemLabel = stringResource(R.string.agents_decision_queue_select_item, item.title)

    JCard(
        modifier = Modifier.fillMaxWidth().testTag("decision-queue-item-${item.todoId}"),
        status = when {
            settled -> Status.Working
            armed || blockedChoice != null -> Status.NeedsYou
            result != null && !result.ok -> Status.NeedsYou
            else -> null
        },
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.Top,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            if (blockedChoice == null) {
                JCheckbox(
                    checked = checked,
                    onCheckedChange = { state.toggleChecked(key) },
                    enabled = !state.submitting && !settled,
                    modifier = Modifier
                        .semantics { contentDescription = selectItemLabel }
                        .testTag("decision-queue-check-${item.todoId}"),
                )
            }
            Column(
                modifier = Modifier.weight(1f),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                DecisionCardHeader(
                    item = item,
                    settled = settled,
                    onOpenTodo = {
                        state.closeQueue()
                        onOpenTodo(item.todoId)
                    },
                )
                DecisionCardContextBody(item = item)
                if (!settled) {
                    if (blockedChoice != null) {
                        val blockedTerminal = item.terminal
                        BlockedRoundSection(
                            chosen = blockedChoice,
                            enabled = !state.submitting,
                            sendingAgain = state.submitting,
                            onSendAgain = { onSendAgainBlocked(item) },
                            onOpenTerminal = if (blockedTerminal != null && onOpenTerminal != null) {
                                {
                                    state.closeQueue()
                                    onOpenTerminal(blockedTerminal)
                                }
                            } else null,
                            onDontHandle = { onDeclineBlocked(item) },
                            testTagPrefix = "decision-queue-blocked-${item.todoId}",
                        )
                    } else {
                        DecisionOptionsSection(
                            item = item,
                            choice = choice,
                            enabled = !state.submitting,
                            onToggleOption = { option -> state.toggleOption(key, option) },
                        )
                        DecisionSecondOpinionSection(
                            todoId = item.todoId,
                            title = item.title,
                            ask = item.ask,
                            manager = item.manager,
                            enabled = !state.submitting,
                        )
                    }
                }
                if (willUseShared) {
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(PersonaTheme.shapes.controlShape)
                            .background(palette.accentSoft)
                            .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xs)
                            .testTag("decision-queue-shared-preview-${item.todoId}"),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                    ) {
                        Text(
                            stringResource(R.string.agents_decision_queue_shared_preview, state.sharedReply.trim()),
                            style = PersonaTheme.type.caption,
                            color = palette.accent,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.weight(1f),
                        )
                        JTextButton(
                            text = stringResource(R.string.agents_decision_queue_clear_choice),
                            onClick = { state.toggleChecked(key) },
                            enabled = !state.submitting,
                        )
                    }
                }
                DecisionItemResultFeedback(
                    result = result,
                    fallbackError = fallbackError,
                    submitting = state.submitting,
                    refreshing = state.refreshing,
                    onRefresh = onRefresh,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun DecisionCardHeader(
    item: PendingDecisionItem,
    settled: Boolean,
    onOpenTodo: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val openLabel = stringResource(R.string.agents_decision_queue_open_todo, item.title)
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Row(
                modifier = Modifier
                    .weight(1f)
                    .clip(PersonaTheme.shapes.controlShape)
                    .clickable(role = Role.Button, onClickLabel = openLabel, onClick = onOpenTodo)
                    .testTag("decision-queue-open-todo-${item.todoId}"),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
            ) {
                Text(
                    item.title,
                    style = PersonaTheme.type.headline,
                    color = if (settled) palette.ink2 else palette.ink,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f, fill = false),
                )
                JIcon(PersonaIcons.disclosure, null, size = Tokens.Space.m, tint = palette.ink3)
            }
            if (settled) {
                JTag(
                    stringResource(R.string.agents_decision_queue_item_submitted),
                    tone = Tone.Positive,
                    modifier = Modifier.testTag("decision-queue-item-ok-${item.todoId}"),
                )
            }
        }
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        ) {
            item.directionLabel?.let { direction ->
                JTag(direction, modifier = Modifier.testTag("decision-queue-direction-${item.todoId}"))
            }
            if (item.requiresConfirmation && !settled) {
                val badgeText = stringResource(
                    if (item.ask.whyOwner == "irreversible") R.string.agents_decision_queue_irreversible
                    else R.string.agents_decision_queue_visible_to_others,
                )
                JTag(
                    badgeText,
                    tone = Tone.Caution,
                    modifier = Modifier.testTag("decision-queue-caution-${item.todoId}"),
                )
            }
        }
    }
}

@Composable
private fun DecisionCardContextBody(item: PendingDecisionItem) {
    val palette = PersonaTheme.palette
    val uriHandler = LocalUriHandler.current
    if (item.questionText.isNotBlank()) {
        Text(
            cardLinkAnnotatedString(item.questionText, inlineCodeStyle = true),
            style = PersonaTheme.type.callout,
            color = palette.ink,
        )
    }
    item.ask.background?.trim()?.takeIf(String::isNotEmpty)?.let { bg ->
        Text(cardLinkAnnotatedString(bg), style = PersonaTheme.type.caption, color = palette.ink2)
    }
    item.ask.costOfWaiting?.trim()?.takeIf(String::isNotEmpty)?.let { cost ->
        Text(cardLinkAnnotatedString(cost), style = PersonaTheme.type.caption, color = palette.cautionText)
    }
    if (!item.ask.links.isNullOrEmpty()) TodoCardLinks(item.ask.links)
    else item.safeLink?.let { url ->
        Row(
            modifier = Modifier
                .clip(PersonaTheme.shapes.controlShape)
                .clickable(role = Role.Button) { val _ = runCatching { uriHandler.openUri(url) } }
                .padding(vertical = Tokens.Space.xxs)
                .testTag("decision-queue-link-${item.todoId}"),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        ) {
            JIcon(PersonaIcons.openExternal, null, size = Tokens.Space.m, tint = palette.accent)
            Text(
                stringResource(R.string.agents_decision_queue_open_link),
                style = PersonaTheme.type.caption,
                color = palette.accent,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun DecisionOptionsSection(
    item: PendingDecisionItem,
    choice: DecisionDraftChoice?,
    enabled: Boolean,
    onToggleOption: (String) -> Unit,
) {
    val palette = PersonaTheme.palette
    val recommend = item.ask.recommend?.trim().orEmpty()
    val recommendedSuffix = stringResource(R.string.agents_decision_queue_recommended)

    FlowRow(
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        item.options.forEach { option ->
            val selected = choice is DecisionDraftChoice.Option && choice.label == option.label
            val isRecommended = recommend.isNotEmpty() && option.label == recommend
            val chipLabel = if (isRecommended) "${option.label} · $recommendedSuffix" else option.label
            JChip(
                text = chipLabel,
                selected = selected,
                onClick = if (enabled) ({ onToggleOption(option.label) }) else null,
                accent = isRecommended && !selected,
                modifier = Modifier.testTag("decision-queue-option-${item.todoId}-${option.label}"),
            )
        }
    }

    val consequences = item.options.filter { it.leadsTo.isNotBlank() }
    if (consequences.isNotEmpty()) {
        Column(
            modifier = Modifier.fillMaxWidth().testTag("decision-queue-leads-${item.todoId}"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        ) {
            consequences.forEach { option ->
                val suffix = stringResource(R.string.agents_decision_queue_leads_to, option.leadsTo)
                Text(
                    cardLinkAnnotatedString("${option.label}$suffix"),
                    style = PersonaTheme.type.caption,
                    color = palette.ink2,
                )
            }
        }
    }
}

@Composable
private fun DecisionItemResultFeedback(
    result: TodoDecisionBatchResult?,
    fallbackError: String,
    submitting: Boolean,
    refreshing: Boolean,
    onRefresh: () -> Unit,
) {
    if (result == null || result.ok) return
    val isStale = result.status == 409
    val message = if (isStale) {
        val base = stringResource(R.string.agents_decision_queue_stale_conflict)
        val extra = result.error?.trim().orEmpty()
        if (extra.isNotEmpty()) "$base · $extra" else base
    } else {
        result.error?.takeIf(String::isNotBlank) ?: fallbackError
    }
    if (isStale) {
        JNotice(
            text = message,
            modifier = Modifier.fillMaxWidth().testTag("decision-queue-item-stale-${result.todoId}"),
            status = Status.NeedsYou,
            icon = PersonaIcons.error,
            actionLabel = stringResource(R.string.agents_decision_queue_refresh),
            onAction = if (!submitting && !refreshing) onRefresh else null,
            inlineAction = true,
        )
    } else {
        Text(
            message,
            style = PersonaTheme.type.caption,
            color = PersonaTheme.palette.danger.text,
            modifier = Modifier.testTag("decision-queue-item-error-${result.todoId}"),
        )
    }
}
