package persona.feature.inbox

import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.setValue
import androidx.compose.runtime.MutableState
import androidx.compose.foundation.lazy.rememberLazyListState
import kotlinx.coroutines.flow.collect
import persona.core.contracts.api.InboxHistoryApi

internal class InboxHistoryState(
    val controller: InboxHistoryController,
    val doneHistory: InboxDoneHistory,
    val scroll: androidx.compose.foundation.lazy.LazyListState,
    val urlOpener: (String) -> Unit,
    focusState: MutableState<String?>,
    focusTokenState: MutableState<Long>,
    landedFocusTokenState: MutableState<Long>,
    focusedEntryState: MutableState<String?>,
) {
    var focus: String? by focusState
    var focusToken: Long by focusTokenState
    var landedFocusToken: Long by landedFocusTokenState
    var focusedEntryId: String? by focusedEntryState
}

@Composable
internal fun rememberInboxHistoryState(
    repository: InboxRepository,
    historyApi: InboxHistoryApi?,
    historyManager: String,
    defaultManager: String?,
    activeTab: InboxTab,
    interactionIds: Set<String>,
    focusState: MutableState<String?>,
    focusTokenState: MutableState<Long>,
    landedFocusTokenState: MutableState<Long>,
    focusedEntryState: MutableState<String?>,
): InboxHistoryState {
    val scope = rememberCoroutineScope()
    val inboxClock = LocalInboxClock.current
    val inboxZone = LocalInboxZone.current
    val clock = remember(inboxClock, inboxZone) {
        object : java.time.Clock() {
            override fun getZone() = inboxZone
            override fun withZone(zone: java.time.ZoneId) = this
            override fun instant() = inboxClock()
        }
    }
    val resolvedApi = historyApi ?: LocalInboxHistoryApi.current ?: injectedInboxHistoryApiOrNull()
    val controller = remember(resolvedApi, historyManager, defaultManager, clock) {
        InboxHistoryController(
            api = resolvedApi,
            scope = scope,
            manager = historyManager.ifEmpty { null },
            defaultManager = defaultManager,
            clock = clock,
        )
    }
    val doneHistory = remember(repository, historyManager) { InboxDoneHistory(repository, scope) }
    val scroll = rememberLazyListState()
    val urlOpener = rememberHistoryUrlOpener()
    val state = remember(controller, doneHistory) {
        InboxHistoryState(
            controller, doneHistory, scroll, urlOpener, focusState, focusTokenState,
            landedFocusTokenState, focusedEntryState,
        )
    }
    LaunchedEffect(controller, interactionIds) { controller.updateWaitingIds(interactionIds) }
    LaunchedEffect(activeTab, controller) {
        if (activeTab == InboxTab.History) controller.loadIfNeeded()
    }
    LaunchedEffect(activeTab, resolvedApi, controller) {
        if (activeTab == InboxTab.History && resolvedApi != null) {
            resolvedApi.invalidations.collect { controller.refresh(pull = false) }
        }
    }
    LaunchedEffect(activeTab, state.focus, state.focusToken, controller.entries) {
        if (activeTab != InboxTab.History) return@LaunchedEffect
        val focusTarget = state.focus ?: return@LaunchedEffect
        if (state.landedFocusToken == state.focusToken) return@LaunchedEffect
        val targetId = InboxHistoryLogic.resolveFocusedEntryId(controller.entries, focusTarget)
            ?: return@LaunchedEffect
        if (controller.visibleEntries.none { it.id == targetId }) {
            controller.selectFilter(InboxHistoryFilter.All)
        }
        state.focusedEntryId = targetId
        state.landedFocusToken = state.focusToken
        androidx.compose.runtime.withFrameNanos { }
        val idx = controller.visibleEntries.indexOfFirst { it.id == targetId }
        if (idx >= 0) {
            val headerOffset = (state.scroll.layoutInfo.totalItemsCount - controller.visibleEntries.size).coerceAtLeast(0)
            state.scroll.animateScrollToItem((headerOffset + idx).coerceAtLeast(0))
        }
    }
    return state
}
