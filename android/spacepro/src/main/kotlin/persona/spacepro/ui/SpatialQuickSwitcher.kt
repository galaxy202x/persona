package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.focusGroup
import androidx.compose.foundation.focusable
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusProperties
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.input.key.KeyEventType
import androidx.compose.ui.input.key.onPreviewKeyEvent
import androidx.compose.ui.input.key.type
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.SemanticsPropertyReceiver
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.isTraversalGroup
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.paneTitle
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import persona.core.contracts.AgentState
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantSearchResult
import persona.core.domain.sort.shareTitle
import persona.spacepro.R
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialWorkspacePrefs
import persona.spacepro.state.SpatialWorkspaceSnapshot

sealed interface QuickSwitchTarget {
    data class RestoreWorkspace(val snapshot: SpatialWorkspaceSnapshot) : QuickSwitchTarget
    data class AssistantChat(val session: Session, val isMain: Boolean) : QuickSwitchTarget
    data class RemoteChatHit(
        val sessionKey: SessionKey,
        val title: String,
        val isMain: Boolean,
        val updatedAt: String? = null,
    ) : QuickSwitchTarget
    data class AgentSession(val session: Session, val machineName: String) : QuickSwitchTarget
    data class Workbench(val destination: HubWebDestination) : QuickSwitchTarget
    data class RemoteScreen(val machine: Machine) : QuickSwitchTarget
    data class StarredMessage(val snapshot: persona.core.contracts.api.StarredSnapshot) : QuickSwitchTarget
}

data class QuickSwitchEntry(
    val id: String,
    val title: String,
    val subtitle: String,
    val target: QuickSwitchTarget,
    val badgeCount: Int = 0,
    val priority: Int = 10,
)

/**
 * Pure Kotlin Quick Switcher projection & fuzzy matcher (`Cmd/Ctrl+K` or 1-pinch title-bar jump).
 */
object SpatialQuickSwitcherModel {
    fun buildEntries(
        state: SpatialUiState,
        savedWorkspace: SpatialWorkspaceSnapshot? = null,
        mainChatTitle: String = "Main chat",
        restoreTitle: String = "Restore spatial workspace",
        restoreSubtitle: String = "Reopen your previous companion windows",
        untitledChat: String = "",
        untitledSession: String = "",
        unnamedComputer: String = "",
        workbenchDetail: (HubWebDestination) -> String = { "" },
        workbenchTitle: (HubWebDestination) -> String = { it.name },
    ): List<QuickSwitchEntry> {
        val entries = mutableListOf<QuickSwitchEntry>()
        val machinesById = state.machineById
        val actionable = state.actionableCountBySession

        val restorable = SpatialWorkspacePrefs.resolveAvailable(savedWorkspace, state)
        if (restorable != null) {
            entries += QuickSwitchEntry(
                id = "restore-workspace",
                title = restoreTitle,
                subtitle = restoreSubtitle,
                target = QuickSwitchTarget.RestoreWorkspace(restorable),
                priority = 0,
            )
        }

        fun computerName(machine: Machine?): String =
            machine?.let { computer -> computer.name.trim().takeUnless { it == computer.id } }.orEmpty().ifBlank { unnamedComputer }

        fun Session.safeTitle(fallback: String): String =
            shareTitle().takeUnless { it == sessionId }.orEmpty().ifBlank { fallback }

        state.agentSessions.forEach { session ->
            val machineName = computerName(machinesById[session.machineId])
            entries += QuickSwitchEntry(
                id = "agent:${session.key.path}",
                title = session.safeTitle(untitledSession),
                subtitle = machineName,
                target = QuickSwitchTarget.AgentSession(session, machineName),
                badgeCount = actionable[session.key] ?: 0,
                priority = when {
                    state.isSessionNeedsYou(session) -> 1
                    session.foldedState == AgentState.Working -> 2
                    else -> 4
                },
            )
        }

        state.assistantSessions.forEach { session ->
            val isMain = session.sessionId == state.mainAssistantSessionId
            entries += QuickSwitchEntry(
                id = "assistant:${session.key.path}",
                title = if (isMain) mainChatTitle else session.safeTitle(untitledChat),
                subtitle = session.lastText?.trim()?.take(80).orEmpty(),
                target = QuickSwitchTarget.AssistantChat(session, isMain),
                badgeCount = actionable[session.key] ?: 0,
                priority = if (isMain) 3 else 5,
            )
        }

        SpatialEntries.workbenches.forEach { dest ->
            val count = when (dest) {
                HubWebDestination.Inbox -> state.hubParity.openInboxCount
                HubWebDestination.Todos -> state.hubParity.openTodosCount
                HubWebDestination.Machines -> state.onlineMachineCount
                else -> 0
            }
            entries += QuickSwitchEntry(
                id = "wb:${dest.name}",
                title = workbenchTitle(dest),
                subtitle = workbenchDetail(dest),
                target = QuickSwitchTarget.Workbench(dest),
                badgeCount = count,
                priority = 6,
            )
        }

        state.onlineMachines.forEach { machine ->
            entries += QuickSwitchEntry(
                id = "screen:${machine.id}",
                title = computerName(machine),
                subtitle = machine.os.orEmpty(),
                target = QuickSwitchTarget.RemoteScreen(machine),
                priority = 7,
            )
        }

        state.starredMessages.snapshots.forEach { star ->
            val snippet = star.text.trim().replace('\n', ' ').take(96)
            val title = listOfNotNull(
                star.title.takeIf(String::isNotBlank),
                star.speaker.takeIf(String::isNotBlank),
            ).joinToString(" · ").ifBlank { snippet.take(40) }
            entries += QuickSwitchEntry(
                id = "star:${star.id ?: "${star.machineId}:${star.sessionId}:${star.itemId}"}",
                title = title,
                subtitle = snippet,
                target = QuickSwitchTarget.StarredMessage(star),
                priority = 5,
            )
        }

        return entries.sortedWith(compareBy<QuickSwitchEntry>({ it.priority }, { -it.badgeCount }, { it.title.lowercase() }))
    }

    const val MAX_VISIBLE_ENTRIES: Int = 18

    /** Ranks matching entries: exact prefix (0) > word boundary (1) > substring (2) > fuzzy subsequence (3). */
    fun filterEntries(entries: List<QuickSwitchEntry>, query: String): List<QuickSwitchEntry> {
        val needle = query.trim().lowercase()
        if (needle.isEmpty()) return entries
        return entries.mapNotNull { entry ->
            // People can still find a familiar branch, engine or route without those values appearing in speech.
            val score = matchScore(entry.title, entry.subtitle, needle)
                ?: when (val target = entry.target) {
                    is QuickSwitchTarget.AgentSession -> with(target.session) {
                        matchScore(displayTitle, listOfNotNull(machineId, agentLabel, branch).joinToString(" "), needle)
                    }
                    is QuickSwitchTarget.AssistantChat -> matchScore(target.session.displayTitle, "", needle)
                    is QuickSwitchTarget.RemoteScreen -> matchScore(target.machine.displayName, "", needle)
                    is QuickSwitchTarget.Workbench -> matchScore("", target.destination.routePath, needle)
                    else -> null
                } ?: return@mapNotNull null
            entry to score
        }.sortedWith(
            compareBy<Pair<QuickSwitchEntry, Int>>({ it.second }, { it.first.priority }, { it.first.title.lowercase() }),
        ).map { it.first }
    }

    /** Caps filtered entries to the exact visible slice rendered and navigated by keyboard shortcuts. */
    fun visibleEntries(
        entries: List<QuickSwitchEntry>,
        query: String,
        limit: Int = MAX_VISIBLE_ENTRIES,
    ): List<QuickSwitchEntry> = filterEntries(entries, query)
        .take(limit.coerceAtLeast(0).coerceAtMost(MAX_VISIBLE_ENTRIES))

    /**
     * Merges Hub chat-history search results into [localEntries] without duplicating already-listed
     * assistant sessions, enriching matching local rows with remote message snippets when present.
     */
    fun mergeRemoteChatHits(
        localEntries: List<QuickSwitchEntry>,
        remoteHits: List<AssistantSearchResult>,
        mainChatTitle: String = "Main chat",
        limit: Int = MAX_VISIBLE_ENTRIES,
        untitledChat: String = "",
        highlightedId: String? = null,
    ): List<QuickSwitchEntry> {
        val cap = limit.coerceIn(0, MAX_VISIBLE_ENTRIES)
        if (cap == 0) return emptyList()
        if (remoteHits.isEmpty()) return localEntries.take(cap)

        val snippetByKey = LinkedHashMap<SessionKey, String>()
        val unseenRemote = mutableListOf<QuickSwitchEntry>()
        val existingAssistantKeys = localEntries.mapNotNullTo(HashSet()) { entry ->
            when (val target = entry.target) {
                is QuickSwitchTarget.AssistantChat -> target.session.key
                is QuickSwitchTarget.RemoteChatHit -> target.sessionKey
                else -> null
            }
        }
        val seenRemoteKeys = HashSet<SessionKey>()
        remoteHits.forEach { hit ->
            val m = hit.machineId.trim()
            val s = hit.sessionId.trim()
            if (m.isEmpty() || s.isEmpty()) return@forEach
            val key = SessionKey(m, s)
            if (!seenRemoteKeys.add(key)) return@forEach
            val snippet = hit.hits.firstOrNull()?.snippet?.trim().orEmpty()
            if (key in existingAssistantKeys) {
                if (snippet.isNotEmpty()) snippetByKey[key] = snippet
                return@forEach
            }
            val title = if (hit.main) mainChatTitle else hit.title.trim().takeUnless { it == s }.orEmpty()
            unseenRemote += QuickSwitchEntry(
                id = "remote-chat:${key.path}",
                title = title.ifBlank { untitledChat },
                subtitle = snippet,
                target = QuickSwitchTarget.RemoteChatHit(
                    sessionKey = key,
                    title = title,
                    isMain = hit.main,
                    updatedAt = hit.updatedAt,
                ),
                priority = if (hit.main) 3 else 5,
            )
        }

        val enrichedLocal = localEntries.map { entry ->
            val target = entry.target as? QuickSwitchTarget.AssistantChat ?: return@map entry
            val snippet = snippetByKey[target.session.key] ?: return@map entry
            entry.copy(subtitle = snippet)
        }
        if (unseenRemote.isEmpty()) return enrichedLocal.take(cap)
        // Preserve local rank and server order. Keep a history hit in the first viewport even on busy desks.
        // Up to one third of a full list goes to history. Either source can fill any remaining places.
        val reserved = minOf(unseenRemote.size, (cap / 3).coerceAtLeast(1), (cap - 1).coerceAtLeast(0))
        val localCount = minOf(enrichedLocal.size, cap - reserved)
        val local = enrichedLocal.take(localCount).toMutableList()
        if (highlightedId != null && local.isNotEmpty() && local.none { it.id == highlightedId }) {
            enrichedLocal.firstOrNull { it.id == highlightedId }?.let { local[local.lastIndex] = it }
        }
        val history = unseenRemote.take(cap - local.size)
        if (history.isEmpty()) return local
        val prefix = minOf(2, local.size)
        return local.take(prefix) + history.first() + local.drop(prefix) + history.drop(1)
    }

    /** An asynchronous result or a changing badge must not redirect Enter to the row at the old index. */
    internal fun highlightIndex(entries: List<QuickSwitchEntry>, highlightedId: String?): Int =
        if (highlightedId == null) 0 else entries.indexOfFirst { it.id == highlightedId }.coerceAtLeast(0)

    /** Advances [current] by [delta] strictly within `0 until visibleCount` (or returns 0 when empty). */
    fun stepHighlight(current: Int, delta: Int, visibleCount: Int): Int {
        if (visibleCount <= 0) return 0
        val clamped = current.coerceIn(0, visibleCount - 1)
        return Math.floorMod(clamped + delta, visibleCount)
    }

    internal fun matchScore(title: String, subtitle: String, needleLower: String): Int? {
        val t = title.lowercase()
        val s = subtitle.lowercase()
        return when {
            t.startsWith(needleLower) -> 0
            t.contains(" $needleLower") || t.contains("-$needleLower") || t.contains("/$needleLower") -> 1
            t.contains(needleLower) -> 2
            s.contains(needleLower) -> 3
            isSubsequence(needleLower, "$t $s") -> 4
            else -> null
        }
    }

    private fun isSubsequence(needle: String, haystack: String): Boolean {
        var ni = 0
        for (ch in haystack) {
            if (ni < needle.length && ch == needle[ni]) ni++
            if (ni == needle.length) return true
        }
        return ni == needle.length
    }
}

/** Single-layer Cloud Crystal Quick Switcher overlay supporting both hardware keyboard (`↑/↓/Enter/Esc`) and gaze-pinch. */
@Composable
fun SpatialQuickSwitcherOverlay(
    state: SpatialUiState,
    savedWorkspace: SpatialWorkspaceSnapshot?,
    onSelect: (QuickSwitchTarget) -> Unit,
    onDismiss: () -> Unit,
    modifier: Modifier = Modifier,
    onSearchChats: (suspend (String) -> List<AssistantSearchResult>)? = null,
    focusSearch: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    val switcherHubGen = state.machineTelemetry.hubGeneration
    var query by remember(switcherHubGen) { mutableStateOf("") }
    var highlightedId by remember(switcherHubGen, query) { mutableStateOf<String?>(null) }
    var remoteHits by remember(switcherHubGen) { mutableStateOf<List<AssistantSearchResult>>(emptyList()) }
    var remoteHitsQuery by remember(switcherHubGen) { mutableStateOf("") }
    val queryFocusRequester = remember { FocusRequester() }

    LaunchedEffect(switcherHubGen, query, onSearchChats) {
        val searchFn = onSearchChats
        val trimmed = query.trim()
        remoteHits = emptyList()
        remoteHitsQuery = ""
        if (searchFn == null || trimmed.length < 2) {
            return@LaunchedEffect
        }
        delay(250)
        val fetched = try {
            searchFn(trimmed)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            emptyList()
        }
        if (query.trim() == trimmed) {
            remoteHits = fetched
            remoteHitsQuery = trimmed
        }
    }

    val switcherTitle = stringResource(R.string.spacepro_quick_switcher_open)
    val searchLabel = stringResource(R.string.spacepro_quick_switcher_placeholder)
    val mainChatTitle = stringResource(R.string.spacepro_main_chat)
    val restoreTitle = stringResource(R.string.spacepro_quick_switcher_restore_workspace)
    val restoreSubtitle = stringResource(R.string.spacepro_quick_switcher_restore_desc)
    val untitledChat = stringResource(R.string.spacepro_untitled_chat)
    val untitledSession = stringResource(R.string.spacepro_untitled_session)
    val unnamedComputer = stringResource(R.string.spacepro_switch_unnamed_computer)
    val destinations = SpatialEntries.workbenches.associateWith { dest ->
        stringResource(hubWebDestinationTitleRes(dest)) to stringResource(
            when (dest) {
                HubWebDestination.Inbox -> R.string.spacepro_switch_inbox
                HubWebDestination.Todos -> R.string.spacepro_switch_todos
                HubWebDestination.Machines -> R.string.spacepro_switch_computers
                HubWebDestination.Overview -> R.string.spacepro_overview_title
                HubWebDestination.TokenUsage -> R.string.spacepro_switch_usage
                HubWebDestination.Knowledge -> R.string.spacepro_switch_knowledge
                HubWebDestination.Extensions -> R.string.spacepro_switch_extensions
                HubWebDestination.Settings -> R.string.spacepro_nav_settings
            },
        )
    }

    // Transcript deltas, dictation and unrelated panels do not change the switcher's search index.
    val allEntries = remember(
        switcherHubGen, state.workspaceMode, state.sessions, state.agentSessions, state.assistantSessions,
        state.machineById, state.onlineMachines, state.actionableCountBySession, state.mainAssistantSessionId,
        state.agentLifecycle.pendingRemovals, state.starredMessages.snapshots, state.hubParity.openInboxCount,
        state.hubParity.openTodosCount, state.onlineMachineCount, savedWorkspace, mainChatTitle, restoreTitle,
        restoreSubtitle, untitledChat, untitledSession, unnamedComputer, destinations,
    ) {
        SpatialQuickSwitcherModel.buildEntries(
            state = state,
            savedWorkspace = savedWorkspace,
            mainChatTitle = mainChatTitle,
            restoreTitle = restoreTitle,
            restoreSubtitle = restoreSubtitle,
            untitledChat = untitledChat,
            untitledSession = untitledSession,
            unnamedComputer = unnamedComputer,
            workbenchTitle = { destinations.getValue(it).first },
            workbenchDetail = { destinations.getValue(it).second },
        )
    }
    val local = remember(allEntries, query) { SpatialQuickSwitcherModel.visibleEntries(allEntries, query) }
    val searchingHistory = onSearchChats != null && query.trim().length >= 2 && remoteHitsQuery != query.trim()
    val visibleMatches = remember(local, query, remoteHits, remoteHitsQuery, mainChatTitle, untitledChat, highlightedId) {
        val trimmed = query.trim()
        if (trimmed.length < 2 || remoteHits.isEmpty() || remoteHitsQuery != trimmed) {
            local
        } else {
            SpatialQuickSwitcherModel.mergeRemoteChatHits(
                localEntries = local,
                remoteHits = remoteHits,
                mainChatTitle = mainChatTitle,
                untitledChat = untitledChat,
                highlightedId = highlightedId,
            )
        }
    }
    val listState = rememberLazyListState()
    val overlayFocus = remember { FocusRequester() }
    LaunchedEffect(focusSearch) {
        // Opening by pinch should not summon the system IME over the first match.
        if (focusSearch) queryFocusRequester.requestFocus() else overlayFocus.requestFocus()
    }
    val highlightedIndex = SpatialQuickSwitcherModel.highlightIndex(visibleMatches, highlightedId)
    val selectedId = visibleMatches.getOrNull(highlightedIndex)?.id
    LaunchedEffect(query, highlightedIndex, selectedId) {
        highlightedId = selectedId
        if (selectedId != null) listState.scrollToItem(highlightedIndex)
    }
    fun step(delta: Int) {
        val current = SpatialQuickSwitcherModel.highlightIndex(visibleMatches, highlightedId)
        val next = SpatialQuickSwitcherModel.stepHighlight(current, delta, visibleMatches.size)
        highlightedId = visibleMatches.getOrNull(next)?.id
    }

    val activateHighlighted: () -> Unit = {
        val current = SpatialQuickSwitcherModel.highlightIndex(visibleMatches, highlightedId)
        visibleMatches.getOrNull(current)?.let { entry ->
            confirmHaptic()
            playSound(SpatialSoundCue.Success)
            onSelect(entry.target)
        }
    }

    Box(
        modifier = modifier
            .fillMaxSize()
            .background(Color.Black.copy(alpha = if (palette.isDark) 0.50f else 0.24f))
            .semantics {
                paneTitle = switcherTitle
                isTraversalGroup = true
            }
            .focusProperties { onExit = { cancelFocusChange() } }
            .focusGroup()
            // Only the visible Close button should advertise a dismissal action.
            .pointerInput(onDismiss) { detectTapGestures { onDismiss() } }
            .onPreviewKeyEvent { event ->
                if (event.type != KeyEventType.KeyDown) return@onPreviewKeyEvent false
                when (event.nativeKeyEvent.keyCode) {
                    android.view.KeyEvent.KEYCODE_ESCAPE -> {
                        onDismiss()
                        true
                    }
                    android.view.KeyEvent.KEYCODE_DPAD_DOWN -> {
                        step(+1)
                        true
                    }
                    android.view.KeyEvent.KEYCODE_DPAD_UP -> {
                        step(-1)
                        true
                    }
                    android.view.KeyEvent.KEYCODE_ENTER -> {
                        activateHighlighted()
                        true
                    }
                    else -> false
                }
            }
            .focusRequester(overlayFocus)
            .focusable()
            .padding(top = 72.dp, start = 28.dp, end = 28.dp, bottom = 28.dp),
        contentAlignment = Alignment.TopCenter,
    ) {
        Column(
            modifier = Modifier
                .widthIn(max = 640.dp)
                .fillMaxWidth()
                .heightIn(max = 520.dp)
                .adaptiveGlassSurface(
                    fill = palette.floatingGlass.copy(alpha = 0.98f),
                    rim = palette.subtleBorder,
                    radius = SpatialTokens.CardRadius,
                )
                // Consume taps on padding before they reach the backdrop.
                .pointerInput(Unit) { detectTapGestures { } }
                .padding(20.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                val inputShape = RoundedCornerShape(SpatialTokens.ControlRadius)
                Box(
                    modifier = Modifier
                        .weight(1f)
                        .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                        .clip(inputShape)
                        .background(palette.readingInset)
                        .border(1.dp, palette.subtleBorder, inputShape)
                        .padding(horizontal = 14.dp, vertical = 12.dp),
                    contentAlignment = Alignment.CenterStart,
                ) {
                    if (query.isEmpty()) {
                        Text(
                            text = searchLabel,
                            modifier = Modifier.clearAndSetSemantics { },
                            style = spatialBodyStyle(),
                            color = palette.secondaryInk,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    BasicTextField(
                        value = query,
                        onValueChange = { query = it },
                        singleLine = true,
                        textStyle = spatialBodyStyle().copy(color = PicoTheme.colorScheme.labelPrimary),
                        cursorBrush = SolidColor(palette.accent),
                        keyboardOptions = KeyboardOptions(imeAction = ImeAction.Go, showKeyboardOnFocus = false),
                        keyboardActions = KeyboardActions(onGo = { activateHighlighted() }),
                        modifier = Modifier
                            .fillMaxWidth()
                            .semantics { contentDescription = searchLabel }
                            .focusRequester(queryFocusRequester),
                    )
                }
                Button(
                    onClick = onDismiss,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(stringResource(R.string.spacepro_close), style = spatialMetaStyle(), maxLines = 1)
                }
            }

            if (visibleMatches.isEmpty()) {
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(vertical = 32.dp),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = stringResource(
                            if (searchingHistory) R.string.spacepro_switch_searching else R.string.spacepro_quick_switcher_empty,
                        ),
                        modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                }
            } else {
                LazyColumn(
                    state = listState,
                    modifier = Modifier.weight(1f, fill = false).fillMaxWidth(),
                    contentPadding = PaddingValues(vertical = 2.dp),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    itemsIndexed(visibleMatches, key = { _, e -> e.id }) { index, entry ->
                        val selected = index == highlightedIndex
                        QuickSwitchRow(
                            entry = entry,
                            selected = selected,
                            onClick = {
                                confirmHaptic()
                                playSound(SpatialSoundCue.Success)
                                onSelect(entry.target)
                            },
                        )
                    }
                }
            }
        }
    }
}

// PICO can expose a clipped row before its text children. Supply the whole label once,
// keeping the button's click action available even on the highlighted result.
internal fun SemanticsPropertyReceiver.quickSwitchResult(entry: QuickSwitchEntry, kind: String, highlighted: Boolean) {
    selected = highlighted
    contentDescription = listOfNotNull(
        entry.title,
        entry.subtitle.takeIf(String::isNotBlank),
        entry.badgeCount.takeIf { it > 0 }?.toString(),
        kind,
    ).joinToString(" ")
}

@Composable
private fun QuickSwitchRow(
    entry: QuickSwitchEntry,
    selected: Boolean,
    onClick: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val iconRes = when (val target = entry.target) {
        is QuickSwitchTarget.RestoreWorkspace -> R.drawable.ic_spacepro_popout
        is QuickSwitchTarget.AssistantChat,
        is QuickSwitchTarget.RemoteChatHit,
        -> R.drawable.ic_lucide_message_circle
        is QuickSwitchTarget.AgentSession -> R.drawable.ic_lucide_terminal
        is QuickSwitchTarget.Workbench -> hubWebDestinationIconRes(target.destination)
        is QuickSwitchTarget.RemoteScreen -> R.drawable.ic_spacepro_screen
        is QuickSwitchTarget.StarredMessage -> R.drawable.ic_lucide_star_filled
    }
    val kindRes = when (entry.target) {
        is QuickSwitchTarget.RestoreWorkspace -> R.string.spacepro_quick_switcher_kind_workbench
        is QuickSwitchTarget.AssistantChat,
        is QuickSwitchTarget.RemoteChatHit,
        -> R.string.spacepro_quick_switcher_kind_assistant
        is QuickSwitchTarget.AgentSession -> R.string.spacepro_quick_switcher_kind_agent
        is QuickSwitchTarget.Workbench -> R.string.spacepro_quick_switcher_kind_workbench
        is QuickSwitchTarget.RemoteScreen -> R.string.spacepro_quick_switcher_kind_screen
        is QuickSwitchTarget.StarredMessage -> R.string.spacepro_quick_switcher_kind_starred
    }
    val kind = stringResource(kindRes)
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.HitMin)
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(if (selected) palette.selectedSurface else palette.readingInset)
            .spatialAdaptiveHover()
            .clickable(role = Role.Button, onClick = onClick)
            .clearAndSetSemantics { quickSwitchResult(entry, kind, selected) }
            .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.GapCozy),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Icon(
            painter = painterResource(iconRes),
            contentDescription = null,
            tint = if (selected) palette.strongAccentInk else palette.secondaryInk,
            modifier = Modifier.size(SpatialTokens.SmallIcon),
        )
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap)) {
            Text(
                text = entry.title,
                style = spatialBodyStyle().copy(fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Medium),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            if (entry.subtitle.isNotBlank()) {
                Text(
                    text = entry.subtitle,
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        if (entry.badgeCount > 0) {
            CountPill(count = entry.badgeCount, accent = palette.strongAccentInk)
        }
        Text(
            text = kind,
            style = spatialMetaStyle(),
            color = palette.secondaryInk,
            maxLines = 1,
        )
    }
}
