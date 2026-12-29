package persona.feature.assistant

import android.content.res.Resources
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantRepository
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.DirectionClearResponse
import persona.core.contracts.api.ManagerRoster
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.FeedbackNotice
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.InlineTone
import persona.core.designsystem.JDialog
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JInlineStatus
import persona.core.designsystem.JTextButton
import persona.core.designsystem.JToastState
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.operationFeedback
import persona.core.designsystem.pagePadding
import persona.feature.chat.DirectionChatClear

@Stable
internal class AssistantDirectionClearBinding(
    val controller: DirectionClearController,
    val composerClear: DirectionChatClear,
    val onStart: () -> Unit,
    val onRetry: () -> Unit,
    val onConfirm: (DirectionClearConfirmation) -> Unit,
    val onCancelConfirmation: () -> Unit,
    val onDismissNotice: () -> Unit,
) {
    val state: DirectionClearState get() = controller.state
}

@Composable
internal fun rememberDirectionClearBinding(
    management: AssistantManagement?,
    demo: Boolean,
    offline: Boolean,
    onMain: Boolean,
    active: SessionKey?,
    shown: Session?,
    snapshot: AssistantSnapshot,
    hubFeatures: Set<String>,
    managerRoster: ManagerRoster?,
    defaultManagerId: String,
    currentManagerId: String,
    scopeKey: String,
    repository: AssistantRepository,
    resources: Resources,
    feedback: AppFeedback?,
    toast: JToastState,
): AssistantDirectionClearBinding {
    val scope = rememberCoroutineScope()
    val host = LocalAssistantHost.current
    val hello = host?.hello?.collectAsStateWithLifecycle()?.value
    val api = management?.takeUnless { demo }
    val eligible = isDirectionClearTarget(
        demo = demo, offline = offline, onMain = onMain, active = active, shown = shown,
        snapshot = snapshot, hubFeatures = hubFeatures, managerRoster = managerRoster,
        defaultManagerId = defaultManagerId, currentManagerId = currentManagerId, hasManagement = api != null,
    )
    val controller = remember(resources) {
        DirectionClearController(formatError = { error -> operationFeedback(error).text.resolve(resources) })
    }
    val latestScopeKey by rememberUpdatedState(scopeKey)
    val latestActive by rememberUpdatedState(active)
    val latestApi by rememberUpdatedState(api)
    val latestEligible by rememberUpdatedState(eligible)
    val latestRefresh by rememberUpdatedState<suspend (String, SessionKey) -> Unit> { capturedScope, key ->
        if (!controller.isCurrent(capturedScope, key)) return@rememberUpdatedState
        assistantAttempt { host?.onRefreshConversation?.invoke(key) }
        if (!controller.isCurrent(capturedScope, key)) return@rememberUpdatedState
        assistantAttempt { repository.refresh() }
    }
    val latestAccept by rememberUpdatedState<suspend (String, SessionKey, DirectionClearResponse) -> Unit> { capturedScope, key, receipt ->
        applyAcceptedDirectionClear(
            capturedScope = capturedScope,
            session = key,
            receipt = receipt,
            isCurrent = controller::isCurrent,
            applyReceipt = { target, accepted ->
                val apply = host?.onApplyDirectionClear
                    ?: throw IllegalStateException("Direction clear handler is unavailable")
                apply(target, accepted)
            },
            refresh = { scopeId, target -> latestRefresh(scopeId, target) },
            showSuccess = {
                val done = resources.getString(R.string.assistant_direction_clear_done)
                if (feedback?.notice(done, FeedbackStyle.Success) != true) {
                    toast.show(FeedbackNotice(done, style = FeedbackStyle.Success))
                }
            },
        )
    }
    LaunchedEffect(scopeKey, active) { controller.bind(scopeKey, active) }
    LaunchedEffect(scopeKey, active, api, eligible, hello) {
        controller.bind(scopeKey, active)
        controller.probe(active, api, eligible)
    }
    val pendingConfirm = controller.state.confirmation
    LaunchedEffect(pendingConfirm, scopeKey, active, api, eligible) {
        val shownConfirm = pendingConfirm ?: return@LaunchedEffect
        val key = active ?: return@LaunchedEffect
        val currentApi = api ?: return@LaunchedEffect
        val capturedScope = scopeKey
        val wait = (shownConfirm.expiresAtMillis - System.currentTimeMillis()).coerceAtLeast(0L)
        if (wait > 0L) delay(wait)
        controller.expireConfirmation(
            shown = shownConfirm,
            session = key,
            api = currentApi,
            eligible = eligible,
            onAccepted = { receipt -> latestAccept(capturedScope, key, receipt) },
            onRefresh = { latestRefresh(capturedScope, key) },
        )
    }
    val startAction = remember(controller, scope) {
        {
            val capturedScope = latestScopeKey
            val key = latestActive
            val currentApi = latestApi
            if (key != null && currentApi != null) {
                scope.launch {
                    controller.start(
                        key, currentApi, latestEligible,
                        onAccepted = { receipt -> latestAccept(capturedScope, key, receipt) },
                        onRefresh = { latestRefresh(capturedScope, key) },
                    )
                }
            }
            Unit
        }
    }
    val retryAction = remember(controller, scope) {
        {
            val capturedScope = latestScopeKey
            val key = latestActive
            val currentApi = latestApi
            if (key != null && currentApi != null) {
                scope.launch {
                    controller.retry(
                        key, currentApi, latestEligible,
                        onAccepted = { receipt -> latestAccept(capturedScope, key, receipt) },
                        onRefresh = { latestRefresh(capturedScope, key) },
                    )
                }
            }
            Unit
        }
    }
    val confirmAction = remember(controller, scope) {
        { shownConfirm: DirectionClearConfirmation ->
            val capturedScope = latestScopeKey
            val key = latestActive
            val currentApi = latestApi
            if (key != null && currentApi != null) {
                scope.launch {
                    controller.confirm(
                        shownConfirm, key, currentApi, latestEligible,
                        onAccepted = { receipt -> latestAccept(capturedScope, key, receipt) },
                        onRefresh = { latestRefresh(capturedScope, key) },
                    )
                }
            }
            Unit
        }
    }
    val cancelAction = remember(controller) { { latestActive?.let(controller::cancelConfirmation); Unit } }
    val composerClear = remember(controller, startAction) {
        DirectionChatClear(
            isOffered = { controller.state.offered },
            isBusy = { controller.state.isBusy },
            isChecking = { controller.state.checking },
            clear = { _ -> startAction() },
        )
    }
    return remember(controller, composerClear, startAction, retryAction, confirmAction, cancelAction) {
        AssistantDirectionClearBinding(
            controller = controller,
            composerClear = composerClear,
            onStart = startAction,
            onRetry = retryAction,
            onConfirm = confirmAction,
            onCancelConfirmation = cancelAction,
            onDismissNotice = controller::dismissNotice,
        )
    }
}

/** Inline progress, refusal, or retry status banner for a direction conversation clear. */
@Composable
internal fun DirectionClearStatusLine(
    state: DirectionClearState,
    onRetry: () -> Unit,
    onDismiss: () -> Unit,
    modifier: Modifier = Modifier,
) {
    if (state.working) {
        JInlineStatus(
            text = stringResource(R.string.assistant_direction_clear_working),
            modifier = modifier
                .padding(horizontal = pagePadding, vertical = Tokens.Space.s)
                .testTag("direction-clear-progress"),
            tone = InlineTone.Busy,
        )
        return
    }
    val notice = state.notice ?: return
    val resources = LocalResources.current
    val text = directionClearNoticeText(resources, notice)
    val tone = if (notice is DirectionClearNotice.CheckAgain) InlineTone.Caution else InlineTone.Failed
    JInlineStatus(
        text = text,
        modifier = modifier
            .padding(horizontal = pagePadding, vertical = Tokens.Space.s)
            .testTag("direction-clear-notice"),
        tone = tone,
        action = {
            Row(verticalAlignment = Alignment.CenterVertically) {
                if (state.canRetry) {
                    JTextButton(
                        text = stringResource(R.string.assistant_direction_clear_retry),
                        onClick = onRetry,
                        modifier = Modifier.testTag("direction-clear-retry"),
                    )
                }
                JIconButton(PersonaIcons.close, stringResource(R.string.assistant_close), onDismiss)
            }
        },
    )
}

/** Confirmation dialog shown when the hub returns `409 segment_confirmation_required` for a running turn. */
@Composable
internal fun DirectionClearConfirmDialog(
    confirmation: DirectionClearConfirmation?,
    working: Boolean,
    onConfirm: (DirectionClearConfirmation) -> Unit,
    onCancel: () -> Unit,
) {
    val active = confirmation ?: return
    JDialog(
        onDismiss = onCancel,
        title = stringResource(R.string.assistant_direction_clear_confirm_title),
        text = stringResource(R.string.assistant_direction_clear_confirm_body, active.turnId),
        confirm = stringResource(R.string.assistant_direction_clear_confirm) to { onConfirm(active) },
        dismiss = stringResource(R.string.assistant_cancel) to onCancel,
        destructive = true,
        confirmEnabled = !working,
    )
}
