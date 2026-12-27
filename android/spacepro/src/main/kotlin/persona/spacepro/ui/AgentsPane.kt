package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.CancellationException
import persona.core.contracts.AgentState
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.ConnectionState
import persona.core.domain.answer.firstQuestionPrompt
import persona.core.domain.sort.shareTitle
import persona.spacepro.R
import persona.spacepro.state.AgentQuickFilter
import persona.spacepro.state.MachineAgentTree
import persona.spacepro.state.SpatialAgentLifecycleModel
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode

/** Use a localized placeholder when the client would otherwise show a folder or a session id. */
@Composable
internal fun Session.spatialDisplayTitle(): String = shareTitle().ifBlank {
    stringResource(if (assistant) R.string.spacepro_untitled_chat else R.string.spacepro_untitled_session)
}

data class AgentTreeSection(
    val groupKey: String,
    val machineId: String,
    val machineName: String,
    val repoLabel: String,
    val worktreeLabel: String,
    val sessions: List<Session>,
    val needsYouCount: Int,
    val workingCount: Int,
) {
    val displayTitle: String
        get() = when {
            worktreeLabel.isBlank() || worktreeLabel.equals(repoLabel, ignoreCase = true) -> repoLabel
            worktreeLabel.startsWith("$repoLabel (", ignoreCase = true) -> worktreeLabel
            else -> "$repoLabel · $worktreeLabel"
        }

    val foldable: Boolean get() = sessions.size > needsYouCount

    /** Collapsing a group hides only quiet rows. A fresh request appears without losing the user's fold. */
    fun visibleSessions(expanded: Boolean, state: SpatialUiState): List<Session> = when {
        expanded || !foldable -> sessions
        needsYouCount == 0 -> emptyList()
        else -> sessions.filter(state::isSessionNeedsYou)
    }
}

/**
 * Pure Kotlin grouping policy for `AgentsPane` over [SpatialUiState.agentTree].
 * Stays flat for single-repo workspaces; groups by Computer → Repo → Worktree when `>= 2` buckets exist.
 */
object SpatialAgentsGrouping {
    fun buildSections(
        tree: List<MachineAgentTree>,
        actionableCountBySession: Map<SessionKey, Int> = emptyMap(),
    ): List<AgentTreeSection> = buildList {
        tree.forEach { machine ->
            machine.repos.forEach { repo ->
                repo.worktrees.forEach worktree@{ wt ->
                    if (wt.sessions.isEmpty()) return@worktree
                    add(
                        AgentTreeSection(
                            groupKey = "${machine.machineId}::${repo.repoLabel}::${wt.cwd}::${wt.worktreeLabel}",
                            machineId = machine.machineId,
                            machineName = machine.machineName,
                            repoLabel = repo.repoLabel,
                            worktreeLabel = wt.worktreeLabel,
                            sessions = wt.sessions,
                            needsYouCount = wt.sessions.count {
                                it.foldedState == AgentState.NeedsYou || (actionableCountBySession[it.key] ?: 0) > 0
                            },
                            workingCount = wt.sessions.count { it.foldedState == AgentState.Working },
                        ),
                    )
                }
            }
        }
    }

    fun shouldGroupByTree(tree: List<MachineAgentTree>): Boolean =
        tree.sumOf { machine -> machine.repos.sumOf { repo -> repo.worktrees.count { it.sessions.isNotEmpty() } } } > 1
}

/** A selection is eligible only while both the server and the chosen computer are ready. */
internal fun SpatialUiState.agentLaunchTarget(): Machine? {
    if ((workspaceMode as? WorkspaceMode.Live)?.connectionState != ConnectionState.Online) return null
    val id = selectedMachineFilterId ?: return firstOnlineMachine
    return machineById[id]?.takeIf { it.online && !it.pending }
}

/** The row and its section use the same attention rule, even before the next session snapshot. */
internal fun SpatialUiState.agentRowState(session: Session): AgentState =
    if (isSessionNeedsYou(session)) AgentState.NeedsYou else session.foldedState

private const val AGENT_PREVIEW_LIMIT = 160
private val previewWhitespace = Regex("\\s+")

/** Use only the headline of the oldest actionable card. Keep secret and tool payloads in their own inspector. */
internal fun agentRowPreview(session: Session, request: Interaction?): String? {
    val words = when {
        request == null -> session.reasonPreview ?: session.lastText
        request.secret == true || request.isSecretRun || request.isSecretHandoff || request.fields.orEmpty().any { it.secret } -> null
        else -> request.firstQuestionPrompt() ?: request.summary
    }
    val preview = words?.take(AGENT_PREVIEW_LIMIT)?.dropLastWhile(Char::isHighSurrogate)
        ?.replace(previewWhitespace, " ")?.trim().orEmpty()
    return preview.takeIf { it.isNotEmpty() && it != session.shareTitle() }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
fun AgentsPane(
    state: SpatialUiState,
    onSelectFilter: (AgentQuickFilter) -> Unit,
    onInspectSession: (SessionKey) -> Unit,
    onPopOutSession: (SessionKey) -> Unit = {},
    onOpenRemoteScreen: (Machine) -> Unit = {},
    loadLaunchers: suspend (String) -> List<AgentLauncher>,
    onStartQuickAgent: (String, AgentLauncher) -> Unit,
    onOpenConnectionSettings: () -> Unit,
    onRefreshArchivedSessions: () -> Unit = {},
    onRestoreArchivedSession: (SessionKey) -> Unit = {},
) {
    val palette = LocalSpatialPalette.current
    val sessions = state.filteredAgentSessions
    val machines = state.machineById
    val target = state.agentLaunchTarget()
    val live = state.workspaceMode as? WorkspaceMode.Live
    val livePresentation = live?.connectionState?.spatialPresentation()
    val hubGeneration = state.machineTelemetry.hubGeneration
    var choosingLauncher by remember(hubGeneration, live?.hubId, target?.id) { mutableStateOf(false) }
    var archivedExpanded by remember(hubGeneration, live?.hubId) { mutableStateOf(false) }
    val lifecycle = state.agentLifecycle
    val archivedForFilter = remember(lifecycle.archivedSessions, state.selectedMachineFilterId) {
        lifecycle.archivedSessions.filter { session ->
            state.selectedMachineFilterId == null || session.machineId == state.selectedMachineFilterId
        }
    }
    LaunchedEffect(archivedExpanded, lifecycle.archivesSupported) {
        if (archivedExpanded && lifecycle.archivesSupported && !lifecycle.archivesLoading) {
            onRefreshArchivedSessions()
        }
    }
    var collapsedGroups by remember(hubGeneration, live?.hubId, state.selectedMachineFilterId, state.agentFilter) {
        mutableStateOf(emptySet<String>())
    }
    // Opening and cancelling the launcher picker must not lose the list's scroll position.
    val listState = key(hubGeneration, live?.hubId, state.selectedMachineFilterId, state.agentFilter) {
        rememberLazyListState()
    }

    Column(
        modifier = Modifier.fillMaxSize().padding(
            horizontal = SpatialTokens.WindowContentInset,
            vertical = SpatialTokens.CardInset,
        ),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            itemVerticalAlignment = Alignment.CenterVertically,
        ) {
            Row(
                modifier = Modifier
                    .adaptiveGlassSurface(fill = palette.controlFill, rim = palette.rimLight, radius = SpatialTokens.PillRadius)
                    .horizontalScroll(rememberScrollState())
                    .selectableGroup()
                    .padding(SpatialTokens.TightGap),
            ) {
                SpatialEntries.agentFilters.forEach { filter ->
                    val title = when (filter) {
                        AgentQuickFilter.All -> R.string.spacepro_filter_all
                        AgentQuickFilter.NeedsYou -> R.string.spacepro_filter_needs_you
                        AgentQuickFilter.Working -> R.string.spacepro_filter_working
                    }
                    SpatialSegment(stringResource(title), selected = state.agentFilter == filter) {
                        choosingLauncher = false
                        onSelectFilter(filter)
                    }
                }
            }
            if (target != null) {
                val buttonTitle = when {
                    state.startingQuickAgent -> R.string.spacepro_starting_agent_session
                    choosingLauncher -> R.string.spacepro_cancel
                    else -> R.string.spacepro_new_agent_session
                }
                Button(
                    onClick = { choosingLauncher = !choosingLauncher },
                    enabled = !state.startingQuickAgent,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.padding(start = SpatialTokens.GapMin).spatialHitTarget(),
                    leadingIcon = {
                        SpatialLeadingIcon(if (choosingLauncher) R.drawable.ic_spacepro_close else R.drawable.ic_spacepro_add)
                    },
                ) {
                    Text(stringResource(buttonTitle), style = spatialBodyStyle(), maxLines = 1)
                }
            }
        }

        if (choosingLauncher && target != null) {
            key(hubGeneration, live?.hubId, target.id) {
                val name = target.name.ifBlank { stringResource(R.string.spacepro_agents_this_computer) }
                LauncherPicker(target.id, name, loadLaunchers) { launcher ->
                    choosingLauncher = false
                    onStartQuickAgent(target.id, launcher)
                }
            }
        } else {
            if (sessions.isNotEmpty() && livePresentation?.showsRecoveryBanner == true) {
                SpatialConnectionWarningBanner(presentation = livePresentation)
            }
            val tree = state.agentTree
            val grouped = remember(tree) { SpatialAgentsGrouping.shouldGroupByTree(tree) }
            val sections = remember(tree, state.actionableCountBySession) {
                if (grouped) SpatialAgentsGrouping.buildSections(tree, state.actionableCountBySession) else emptyList()
            }
            val showMachineName = state.selectedMachineFilterId == null && tree.size > 1
            val waiting = remember(sessions, state.actionableCountBySession, grouped, state.agentFilter) {
                if (!grouped && state.agentFilter == AgentQuickFilter.All) sessions.count(state::isSessionNeedsYou) else 0
            }
            val split = waiting in 1 until sessions.size
            BoxWithConstraints(modifier = Modifier.weight(1f).fillMaxWidth()) {
                // Reserve room for a readable title and status before putting two gaze targets beside them.
                val titleSize = spatialSubtitleStyle().fontSize
                val compact = maxWidth < SpatialTokens.HitMin * 2 + SpatialTokens.GapMin * 3 +
                    with(LocalDensity.current) { titleSize.toDp() * 21 }
                val sessionRow: @Composable (Session) -> Unit = { session ->
                    val machine = machines[session.machineId]
                    AgentSessionRow(
                        session = session,
                        machine = machine,
                        compact = compact,
                        grouped = grouped,
                        selected = state.selectedAgentSessionKey == session.key,
                        isPinned = state.isSessionPinned(session),
                        isMuted = state.isSessionMuted(session),
                        rowState = state.agentRowState(session),
                        request = state.actionableBySession[session.key]?.firstOrNull(),
                        requestCount = state.actionableCountBySession[session.key] ?: 0,
                        onOpen = { onInspectSession(session.key) },
                        onPopOut = { onPopOutSession(session.key) },
                        onOpenRemoteScreen = machine?.takeIf { !it.pending && it.online && AgentToolbar.Row.remoteScreen }
                            ?.let { m -> { onOpenRemoteScreen(m) } },
                    )
                }
                LazyColumn(
                    state = listState,
                    modifier = Modifier.fillMaxSize(),
                    contentPadding = PaddingValues(bottom = SpatialTokens.HitMin + SpatialTokens.CardInset),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    if (sessions.isEmpty()) {
                        item(key = "agents_empty_hero") {
                            val disconnected = live != null && live.connectionState != ConnectionState.Online
                            AgentsEmptyState(
                                disconnected = disconnected,
                                presentation = livePresentation,
                                filtered = state.agentFilter != AgentQuickFilter.All,
                            ) {
                                if (disconnected) {
                                    Button(onClick = onOpenConnectionSettings, modifier = Modifier.spatialHitTarget()) {
                                        Text(stringResource(R.string.spacepro_settings_connection), maxLines = 1)
                                    }
                                } else if (state.agentFilter != AgentQuickFilter.All) {
                                    Button(onClick = { onSelectFilter(AgentQuickFilter.All) }, modifier = Modifier.spatialHitTarget()) {
                                        Text(stringResource(R.string.spacepro_all_sessions), maxLines = 1)
                                    }
                                }
                            }
                        }
                    } else if (grouped) {
                        sections.forEach { section ->
                            val expanded = section.groupKey !in collapsedGroups
                            item(key = "group:${section.groupKey}") {
                                AgentRepoGroupHeader(
                                    section = section,
                                    showMachineName = showMachineName,
                                    expanded = expanded,
                                    toggleExpanded = {
                                        collapsedGroups = if (expanded) collapsedGroups + section.groupKey
                                            else collapsedGroups - section.groupKey
                                    },
                                )
                            }
                            val visible = section.visibleSessions(expanded, state)
                            items(visible, key = { it.key.path }) { sessionRow(it) }
                        }
                    } else {
                        itemsIndexed(sessions, key = { _, session -> session.key.path }) { index, session ->
                            if (split && (index == 0 || index == waiting)) {
                                val label = if (index == 0) R.string.spacepro_filter_needs_you
                                    else R.string.spacepro_more_sessions
                                Text(
                                    stringResource(label),
                                    style = spatialMetaStyle(),
                                    color = palette.secondaryInk,
                                    modifier = Modifier.semantics { heading() }.padding(
                                        horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.TightGap,
                                    ),
                                )
                            }
                            sessionRow(session)
                        }
                    }
                    if (lifecycle.archivesSupported) {
                        item(key = "archived_agents_header") {
                            SpatialArchivedAgentsHeader(
                                lifecycle = lifecycle,
                                expanded = archivedExpanded,
                                onToggleExpanded = { archivedExpanded = !archivedExpanded },
                            )
                        }
                        if (archivedExpanded) {
                            val error = lifecycle.archivesError
                            if (!error.isNullOrBlank()) {
                                item(key = "archived_agents_error") {
                                    SpatialArchivedAgentsErrorRow(error = error, onRetry = onRefreshArchivedSessions)
                                }
                            }
                            if (archivedForFilter.isEmpty() && (lifecycle.archivesLoading || error.isNullOrBlank())) {
                                item(key = "archived_agents_status") {
                                    Text(
                                        text = stringResource(
                                            if (lifecycle.archivesLoading) R.string.spacepro_agent_archived_loading
                                            else R.string.spacepro_agent_archived_empty,
                                        ),
                                        style = spatialMetaStyle(),
                                        color = palette.secondaryInk,
                                        modifier = Modifier.padding(
                                            horizontal = SpatialTokens.ComposerInset, vertical = SpatialTokens.TightGap,
                                        ),
                                    )
                                }
                            }
                            items(archivedForFilter, key = { "archived:${it.key.path}" }) { session ->
                                SpatialArchivedAgentRow(
                                    session = session,
                                    machine = machines[session.machineId],
                                    busy = lifecycle.isBusy(session.key) ||
                                        lifecycle.isUncertain(SpatialAgentLifecycleModel.OP_RESTORE, session.key),
                                    onRestore = { onRestoreArchivedSession(session.key) },
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun AgentsEmptyState(
    disconnected: Boolean,
    presentation: SpatialConnectionPresentation?,
    filtered: Boolean,
    recovery: @Composable () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Box(
        modifier = Modifier.fillMaxWidth().padding(vertical = SpatialTokens.WindowContentInset * 2),
        contentAlignment = Alignment.Center,
    ) {
        Column(
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            SessionMark(R.drawable.ic_lucide_messages_square)
            if (disconnected && presentation?.showsRecoveryBanner == true) {
                SpatialConnectionWarningBanner(presentation, modifier = Modifier.widthIn(max = SpatialTokens.ReadingWidth))
            } else {
                val title = when {
                    disconnected && presentation != null -> presentation.statusRes
                    filtered -> R.string.spacepro_no_agents
                    else -> R.string.spacepro_no_sessions_yet
                }
                Text(text = stringResource(title), style = spatialSubtitleStyle(), color = palette.primaryInk)
            }
            recovery()
        }
    }
}

@Composable
private fun AgentRepoGroupHeader(
    section: AgentTreeSection,
    showMachineName: Boolean,
    expanded: Boolean,
    toggleExpanded: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val stateLabel = stringResource(
        when {
            expanded -> R.string.spacepro_state_expanded
            section.needsYouCount > 0 -> R.string.spacepro_agents_waiting_visible
            else -> R.string.spacepro_state_collapsed
        },
    )
    val disclosure = if (section.foldable) {
        Modifier.spatialAdaptiveHover().clickable(role = Role.Button, onClick = toggleExpanded)
    } else Modifier
    val count = section.sessions.size
    val countLabel = pluralStringResource(R.plurals.spacepro_agents_sessions, count, count)
    val machine = section.machineName.takeIf { showMachineName && it.isNotBlank() && it != section.machineId }
    val waiting = section.needsYouCount
    val waitingLabel = if (waiting > 0) {
        pluralStringResource(R.plurals.spacepro_agents_waiting_sessions, waiting, waiting)
    } else null
    val subtitle = listOfNotNull(machine, if (section.foldable) countLabel else waitingLabel).joinToString(" · ")
    val workingLabel = if (section.workingCount > 0) stringResource(R.string.spacepro_state_working) else null
    val first = section.sessions.firstOrNull()
    val title = if (first != null && first.cwd.isBlank() && first.worktree.isNullOrBlank() && first.repoRoot.isNullOrBlank()) {
        stringResource(R.string.spacepro_section_workspace)
    } else section.displayTitle
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .spatialHitTarget()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .then(disclosure)
            .clearAndSetSemantics {
                heading()
                contentDescription = listOfNotNull(
                    title, subtitle, waitingLabel?.takeIf { section.foldable }, workingLabel,
                ).joinToString(" · ")
                if (section.foldable) stateDescription = stateLabel
            }
            .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.ComposerInset),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        SpatialLeadingIcon(R.drawable.ic_spacepro_folder, tint = palette.secondaryInk)
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap)) {
            Text(
                text = title,
                style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.primaryInk,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = subtitle,
                style = spatialMetaStyle(),
                color = if (section.foldable) palette.secondaryInk else palette.needsYouText,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        if (section.foldable && waiting > 0) {
            CountPill(count = waiting, accent = palette.needsYouText)
        }
        if (workingLabel != null) {
            StatusDot(color = palette.workingDot, size = SpatialTokens.StatusDotSize)
        }
        if (section.foldable) {
            Text(
                text = if (expanded) "▾" else "▸",
                style = spatialBodyStyle(),
                color = palette.secondaryInk,
                maxLines = 1,
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun AgentSessionRow(
    session: Session,
    machine: Machine?,
    compact: Boolean,
    grouped: Boolean,
    selected: Boolean,
    isPinned: Boolean,
    isMuted: Boolean,
    rowState: AgentState,
    request: Interaction?,
    requestCount: Int,
    onOpen: () -> Unit,
    onPopOut: () -> Unit,
    onOpenRemoteScreen: (() -> Unit)?,
) {
    val palette = LocalSpatialPalette.current
    val title = session.spatialDisplayTitle()
    val shape = RoundedCornerShape(SpatialTokens.CardRadius)
    val preview = remember(session, request) { agentRowPreview(session, request) }
    val previewLine = if (request == null) preview
        else listOfNotNull(interactionKindLabel(request.kind), preview).joinToString(" · ")
    val stateLabel = stringResource(agentStateLabelRes(rowState))
    val spokenState = if (requestCount > 0) {
        val requests = pluralStringResource(R.plurals.spacepro_agents_pending_requests, requestCount, requestCount)
        "$stateLabel · $requests"
    } else stateLabel
    val context = listOfNotNull(
        if (isPinned) stringResource(R.string.spacepro_agent_pinned_badge) else null,
        if (isMuted) stringResource(R.string.spacepro_agent_muted_badge) else null,
        session.agentLabel.takeIf(String::isNotBlank),
        machine?.name?.takeIf { !grouped && it.isNotBlank() },
        session.folderName.takeIf { !grouped && it.isNotBlank() },
        session.branch?.takeIf { !grouped && it.isNotBlank() },
    ).distinct().joinToString(" · ")
    val actions: @Composable () -> Unit = {
        if (AgentToolbar.Row.popOut) {
            SpatialSecondaryIconButton(onClick = onPopOut, modifier = Modifier.spatialIconTarget()) {
                SpatialLeadingIcon(
                    R.drawable.ic_spacepro_popout,
                    contentDescription = stringResource(R.string.spacepro_agents_pop_out, title),
                )
            }
        }
        if (onOpenRemoteScreen != null) {
            SpatialSecondaryIconButton(onClick = onOpenRemoteScreen, modifier = Modifier.spatialIconTarget()) {
                SpatialLeadingIcon(
                    R.drawable.ic_spacepro_screen,
                    contentDescription = machine?.name?.takeIf(String::isNotBlank)?.let {
                        stringResource(R.string.spacepro_agents_remote_screen, it)
                    } ?: stringResource(R.string.spacepro_open_remote_screen),
                )
            }
        }
    }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(if (selected) palette.selectedSurface else palette.cardSurface)
            .then(if (selected) Modifier.border(SpatialTokens.Hairline, palette.accent, shape) else Modifier),
    ) {
        // Keep each secondary target outside the open-session hit area for gaze, keyboard and accessibility.
        Row(
            modifier = Modifier.fillMaxWidth().then(if (compact) Modifier else Modifier.padding(end = SpatialTokens.GapMin)),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Row(
                modifier = Modifier
                    .weight(1f)
                    .spatialHitTarget()
                    .clip(shape)
                    .spatialAdaptiveHover(SpatialTokens.CardRadius)
                    .clickable(role = Role.Button, onClick = onOpen)
                    .clearAndSetSemantics {
                        this.selected = selected
                        contentDescription = listOfNotNull(title, previewLine, context.takeIf(String::isNotBlank))
                            .joinToString(" · ")
                        stateDescription = spokenState
                    }
                    .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.PanelPaddingVertical),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                SessionMark(R.drawable.ic_lucide_terminal)
                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.TightGap)) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.CompactGap),
                    ) {
                        Text(
                            text = title,
                            style = spatialSubtitleStyle(),
                            color = palette.primaryInk,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.weight(1f, fill = false),
                        )
                        if (selected) SpatialLeadingIcon(R.drawable.ic_spacepro_check, tint = palette.strongAccentInk)
                    }
                    if (previewLine != null) {
                        Text(
                            text = previewLine,
                            style = spatialBodyStyle(),
                            color = when {
                                rowState == AgentState.NeedsYou -> palette.needsYouText
                                session.reasonPreview != null && session.reasonPreview == session.failureText -> palette.dangerAccent
                                else -> palette.secondaryInk
                            },
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    if (context.isNotBlank()) {
                        Text(
                            text = context,
                            style = spatialMetaStyle(),
                            color = palette.secondaryInk,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }
                if (!compact) AgentRowStatus(rowState, stateLabel, requestCount)
            }
            if (!compact) actions()
        }
        if (compact) {
            FlowRow(
                modifier = Modifier.fillMaxWidth()
                    .padding(start = SpatialTokens.GapMin, end = SpatialTokens.GapMin, bottom = SpatialTokens.GapCozy),
                itemVerticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                AgentRowStatus(rowState, stateLabel, requestCount)
                Row(
                    modifier = Modifier.padding(start = SpatialTokens.GapMin),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) { actions() }
            }
        }
    }
}

@Composable
private fun AgentRowStatus(state: AgentState, stateLabel: String, requestCount: Int) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier.clearAndSetSemantics {},
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.CompactGap),
    ) {
        StatusDot(color = agentStateDotColor(state), size = SpatialTokens.StatusDotSize)
        Text(
            text = stateLabel,
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = agentStateColor(state),
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f, fill = false),
        )
        if (requestCount > 0) CountPill(count = requestCount, accent = palette.needsYouText)
    }
}

@Composable
private fun LauncherPicker(
    machineId: String,
    machineName: String,
    loadLaunchers: suspend (String) -> List<AgentLauncher>,
    onSelect: (AgentLauncher) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var launchers by remember(machineId) { mutableStateOf<List<AgentLauncher>?>(null) }
    var failed by remember(machineId) { mutableStateOf(false) }
    var attempt by remember(machineId) { mutableStateOf(0) }

    LaunchedEffect(machineId, attempt) {
        try {
            failed = false
            launchers = null
            launchers = loadLaunchers(machineId).distinctBy { it.name }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            failed = true
        }
    }

    LazyColumn(
        modifier = Modifier.fillMaxSize(),
        contentPadding = PaddingValues(bottom = SpatialTokens.HitMin + SpatialTokens.CardInset),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        item(key = "launcher-target") {
            Row(
                modifier = Modifier.fillMaxWidth().semantics(mergeDescendants = true) { heading() },
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                SpatialLeadingIcon(R.drawable.ic_spacepro_screen, tint = palette.secondaryInk)
                Text(
                    text = stringResource(R.string.spacepro_choose_launcher, machineName),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        val available = launchers
        when {
            failed -> item(key = "launcher-error") {
                Button(onClick = { attempt++ }, modifier = Modifier.spatialHitTarget()) {
                    Text(stringResource(R.string.spacepro_retry_launchers), maxLines = 1)
                }
            }
            available.isNullOrEmpty() -> item(key = "launcher-status") {
                Text(
                    text = stringResource(
                        if (available == null) R.string.spacepro_loading_launchers else R.string.spacepro_no_launchers,
                    ),
                    style = spatialBodyStyle(),
                    color = palette.secondaryInk,
                    modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                )
            }
            else -> items(available, key = { "launcher:${it.name}" }) { launcher ->
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .spatialHitTarget()
                        .readingSurface(palette.cardSurface)
                        .spatialAdaptiveHover(SpatialTokens.CardRadius)
                        .clickable(
                            role = Role.Button,
                            onClickLabel = stringResource(R.string.spacepro_agents_start_with, launcher.title),
                        ) { onSelect(launcher) }
                        .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.PanelPaddingVertical),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    SessionMark(R.drawable.ic_lucide_terminal)
                    Text(
                        text = launcher.title,
                        style = spatialSubtitleStyle(),
                        color = palette.primaryInk,
                        modifier = Modifier.weight(1f),
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    SpatialLeadingIcon(R.drawable.ic_spacepro_arrow_right, tint = palette.strongAccentInk)
                }
            }
        }
    }
}
