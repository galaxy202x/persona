package persona.spacepro.ui

import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import com.pico.spatial.ui.design.Text
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import persona.core.contracts.Interaction
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ConnectionState
import persona.core.domain.tasks.OverviewActiveItem
import persona.core.domain.tasks.OverviewGreetingBucket
import persona.core.domain.tasks.OverviewUnreadItem
import persona.core.domain.tasks.overviewGreetingBucket
import persona.spacepro.R
import persona.spacepro.state.GlanceDue
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.OverviewData
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialOverview
import persona.spacepro.state.SpatialOverviewLink
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SubwindowMode
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.overviewTitle
import persona.spacepro.state.requiresPairingForReview
import persona.spacepro.state.showingOverview

private const val REFRESH_INTERVAL_MS = 60_000L
private const val VISIBLE_ROWS = 3

@Composable
internal fun SpatialOverviewMark(selected: Boolean) {
    val palette = LocalSpatialPalette.current
    val ink = if (selected) palette.strongAccentInk else palette.secondaryInk
    Canvas(Modifier.size(SpatialTokens.SmallIcon)) {
        val unit = size.minDimension / 20f
        for (index in 0..3) {
            drawRoundRect(
                color = if (index == 3) palette.accent else ink,
                topLeft = Offset((index % 2) * 11f * unit, (index / 2) * 11f * unit),
                size = Size(8f * unit, 8f * unit),
                cornerRadius = CornerRadius(2f * unit),
            )
        }
    }
}

/** Native Overview is an existing destination inside the cockpit, independent of the small desk companion. */
@Composable
internal fun SpatialOverviewPage(state: SpatialUiState, controller: SpatialAppController) {
    if (!state.showingOverview) return
    val generation = state.machineTelemetry.hubGeneration
    if (state.workspaceMode.requiresPairingForReview) {
        Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
            Text(stringResource(R.string.spacepro_overview_unavailable), style = spatialBodyStyle())
        }
        return
    }
    val connected = (state.workspaceMode as? WorkspaceMode.Live)?.connectionState?.let { it == ConnectionState.Online } ?: true
    val companionRefreshes = state.overviewWindowOpen && !state.overviewExcludedByFocus
    var now by remember(generation) { mutableStateOf(Instant.now()) }
    val scope = rememberCoroutineScope()
    var refreshing by remember(generation, connected) { mutableStateOf(false) }
    var snapshotFailed by remember(generation, connected) { mutableStateOf(false) }
    LaunchedEffect(generation, connected, companionRefreshes) {
        while (true) {
            now = Instant.now()
            if (connected && !companionRefreshes && !refreshing && !controller.state.value.hubParity.loading) {
                controller.refreshHubParity(automatic = true, expectedHubGen = generation)
            }
            delay(REFRESH_INTERVAL_MS)
        }
    }
    LaunchedEffect(generation, connected, state.knowledge.selectedKind) {
        if (connected && state.knowledge.entries.isEmpty() && !state.knowledge.loading) {
            controller.refreshKnowledge(expectedHubGen = generation)
        }
    }
    val zone = ZoneId.systemDefault()
    // Sorting a large history should not block the first frame. Keep the last good snapshot during a refresh.
    var snapshot by remember(generation) { mutableStateOf<SpatialOverview?>(null) }
    LaunchedEffect(
        generation, state.sessions, state.machines, state.pendingInteractions,
        state.agentLifecycle, state.hubParity, now, zone,
    ) {
        snapshot = withContext(Dispatchers.Default) { SpatialOverview.from(state, now, zone) }
    }
    val page = snapshot
    if (page == null) {
        Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
            Text(stringResource(R.string.spacepro_overview_loading), style = spatialBodyStyle())
        }
        return
    }
    val actions = remember(controller, generation, state.primaryDestination, connected, scope) {
        val origin = state.primaryDestination
        OverviewActions(
            navigate = { destination, itemId ->
                controller.openHubWebDestination(
                    destination, expectedHubGen = generation,
                    overviewLink = SpatialOverviewLink(destination, origin, generation, itemId),
                )
            },
            openToday = {
                controller.openHubWebDestination(
                    HubWebDestination.Todos, expectedHubGen = generation,
                    overviewLink = SpatialOverviewLink(HubWebDestination.Todos, origin, generation, todayOnly = true),
                )
            },
            agent = { controller.openOverviewAgent(it, generation) },
            review = { controller.openOverviewRequest(it, generation) },
            refresh = {
                if (!refreshing) {
                    refreshing = true
                    now = Instant.now()
                    scope.launch {
                        try {
                            snapshotFailed = !controller.refreshOverview(generation)
                        } finally {
                            refreshing = false
                        }
                    }
                }
            },
        )
    }
    key(generation) {
        SpatialInterface {
            OverviewBody(page, state, connected, now, zone, actions, refreshing, snapshotFailed)
        }
    }
}

internal class OverviewActions(
    val navigate: (HubWebDestination, String?) -> Unit,
    val openToday: () -> Unit,
    val agent: (SessionKey) -> Unit,
    val review: (Interaction) -> Unit,
    val refresh: () -> Unit,
)

@Composable
internal fun OverviewBody(
    page: SpatialOverview,
    state: SpatialUiState,
    connected: Boolean,
    now: Instant,
    zone: ZoneId,
    actions: OverviewActions,
    refreshing: Boolean = false,
    snapshotFailed: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    val locale = LocalConfiguration.current.locales[0]
    val date = remember(page.today, locale) {
        DateTimeFormatter.ofLocalizedDate(FormatStyle.FULL).withLocale(locale).format(page.today)
    }
    val greeting = when (overviewGreetingBucket(now.atZone(zone).hour)) {
        OverviewGreetingBucket.LateNight -> R.string.spacepro_overview_late
        OverviewGreetingBucket.Morning -> R.string.spacepro_overview_morning
        OverviewGreetingBucket.Noon -> R.string.spacepro_overview_noon
        OverviewGreetingBucket.Afternoon -> R.string.spacepro_overview_afternoon
        OverviewGreetingBucket.Evening -> R.string.spacepro_overview_evening
    }
    val loading = refreshing || state.hubParity.loading
    BoxWithConstraints(
        Modifier.fillMaxSize().padding(horizontal = SpatialTokens.WindowContentInset),
    ) {
        val fontScale = LocalDensity.current.fontScale.coerceAtLeast(1f)
        val wide = maxWidth >= SpatialTokens.OverviewColumnsWidth * fontScale
        val fourTiles = maxWidth >= SpatialTokens.OverviewTilesWidth * fontScale
        Column(
            modifier = Modifier.fillMaxSize().verticalScroll(rememberScrollState())
                .padding(bottom = SpatialTokens.WindowContentInset),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                SpatialBrandMark()
                Column(modifier = Modifier.weight(1f)) {
                    Text(
                        stringResource(greeting), style = spatialHeroTitleStyle(), color = palette.primaryInk,
                        modifier = Modifier.semantics { heading() },
                    )
                    Text(date, style = spatialMetaStyle(), color = palette.secondaryInk)
                }
                val status = when {
                    !connected -> R.string.spacepro_overview_offline_saved
                    loading -> R.string.spacepro_overview_loading
                    snapshotFailed -> R.string.spacepro_overview_partial
                    state.workspaceMode == WorkspaceMode.Demo -> R.string.spacepro_demo_badge
                    state.hubParity.overviewData == OverviewData.Awaiting -> R.string.spacepro_overview_loading
                    state.hubParity.overviewData == OverviewData.Incomplete -> R.string.spacepro_overview_partial
                    else -> R.string.spacepro_hub_live_connected
                }
                StatusDot(if (connected && status != R.string.spacepro_overview_partial) palette.unreadDot else palette.workingDot)
                Text(
                    stringResource(status), style = spatialMetaStyle(), color = palette.secondaryInk,
                    modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                )
                SpatialSecondaryIconButton(
                    onClick = actions.refresh, enabled = connected && !loading,
                    modifier = Modifier.spatialIconTarget(),
                ) {
                    SpatialLeadingIcon(
                        R.drawable.ic_spacepro_refresh,
                        contentDescription = stringResource(R.string.spacepro_overview_refresh),
                    )
                }
            }
            OverviewTiles(page, state, fourTiles, actions)
            if (wide) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                        DecisionsAndSchedule(page, state, connected, actions)
                    }
                    Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                        ActivitySections(page, actions)
                    }
                }
            } else {
                DecisionsAndSchedule(page, state, connected, actions)
                ActivitySections(page, actions)
            }
        }
    }
}

@Composable
private fun OverviewTiles(page: SpatialOverview, state: SpatialUiState, four: Boolean, actions: OverviewActions) {
    val palette = LocalSpatialPalette.current
    val online = page.computers.count { it.online }
    val knowledge = state.knowledge
    val count = knowledge.entries.size
    val knowledgeLabel = when {
        knowledge.loading -> stringResource(R.string.spacepro_overview_no_data)
        knowledge.error != null || count == 0 -> stringResource(R.string.spacepro_overview_knowledge_open)
        knowledge.selectedTag != null -> stringResource(R.string.spacepro_overview_knowledge_scope,
            stringResource(R.string.spacepro_overview_knowledge_filtered), count)
        else -> stringResource(R.string.spacepro_overview_knowledge_scope, knowledgeKindLabel(knowledge.selectedKind), count)
    }
    val hasAgenda = page.dueToday.isNotEmpty() ||
        state.workspaceMode == WorkspaceMode.Demo || state.hubParity.overviewData == OverviewData.Current
    val tiles = listOf(
        SummaryTile(R.drawable.ic_spacepro_screen, stringResource(R.string.spacepro_overview_computers),
            if (page.computers.isEmpty()) stringResource(R.string.spacepro_overview_computers_none)
            else stringResource(R.string.spacepro_overview_computers_count, online, page.computers.size),
            palette.strongAccentInk, HubWebDestination.Machines),
        SummaryTile(R.drawable.ic_spacepro_usage, stringResource(R.string.spacepro_overview_today_usage),
            page.dailyTokens.last()?.let(::formatCompactTokens) ?: stringResource(R.string.spacepro_overview_open_usage),
            palette.positiveText, HubWebDestination.TokenUsage),
        SummaryTile(R.drawable.ic_spacepro_knowledge, stringResource(R.string.spacepro_nav_knowledge),
            knowledgeLabel, palette.workingText, HubWebDestination.Knowledge),
        SummaryTile(R.drawable.ic_spacepro_todos, stringResource(R.string.spacepro_overview_day),
            when {
                page.dueToday.isNotEmpty() -> stringResource(R.string.spacepro_overview_due_count, page.dueToday.size)
                hasAgenda -> stringResource(R.string.spacepro_overview_due_none)
                else -> stringResource(R.string.spacepro_overview_all_tasks)
            }, palette.strongAccentInk, HubWebDestination.Todos),
    )
    tiles.chunked(if (four) 4 else 2).forEach { group ->
        Row(
            modifier = Modifier.fillMaxWidth().height(IntrinsicSize.Min),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            group.forEach { tile ->
                val shape = RoundedCornerShape(SpatialTokens.CardRadius)
                Column(
                    modifier = Modifier.weight(1f).fillMaxHeight().heightIn(min = SpatialTokens.OverviewTileHeight)
                        .clip(shape).background(palette.selectedSurface)
                        .border(SpatialTokens.Hairline, palette.subtleBorder, shape)
                        .spatialAdaptiveHover(SpatialTokens.CardRadius)
                        .clickable(role = Role.Button) {
                            if (tile.destination == HubWebDestination.Todos && hasAgenda) actions.openToday()
                            else actions.navigate(tile.destination, null)
                        }
                        .padding(SpatialTokens.GapMin),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy, Alignment.CenterVertically),
                ) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    ) {
                        Box(
                            Modifier.size(SpatialTokens.MarkSize)
                                .background(tile.ink.copy(alpha = 0.10f), RoundedCornerShape(SpatialTokens.CardInset)),
                            contentAlignment = Alignment.Center,
                        ) { SpatialLeadingIcon(tile.icon, tint = tile.ink) }
                        Text(
                            text = tile.title, style = spatialMetaStyle(), color = palette.secondaryInk,
                            modifier = Modifier.weight(1f), maxLines = 2, overflow = TextOverflow.Ellipsis,
                        )
                        SpatialLeadingIcon(R.drawable.ic_spacepro_arrow_right, tint = palette.secondaryInk)
                    }
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    ) {
                        Text(tile.value, style = spatialTitleStyle(), color = palette.primaryInk,
                            modifier = Modifier.weight(1f), maxLines = 2, overflow = TextOverflow.Ellipsis)
                        if (tile.destination == HubWebDestination.TokenUsage && page.dailyTokens.any { it != null }) {
                            UsageWeek(page.dailyTokens)
                        } else if (tile.destination == HubWebDestination.Machines && page.computers.isNotEmpty()) {
                            OnlineGauge(online.toFloat() / page.computers.size)
                        }
                    }
                }
            }
        }
    }
}

private data class SummaryTile(
    val icon: Int,
    val title: String,
    val value: String,
    val ink: Color,
    val destination: HubWebDestination,
)

@Composable
private fun OnlineGauge(fraction: Float) {
    val palette = LocalSpatialPalette.current
    Canvas(Modifier.size(SpatialTokens.OverviewChartHeight)) {
        val stroke = size.minDimension * 0.15f
        val radius = (size.minDimension - stroke) / 2f
        drawCircle(palette.controlFill, radius, style = Stroke(stroke))
        drawArc(
            palette.strongAccentInk, -90f, 360f * fraction.coerceIn(0f, 1f), false,
            topLeft = Offset(stroke / 2f, stroke / 2f),
            size = Size(radius * 2f, radius * 2f),
            style = Stroke(stroke, cap = StrokeCap.Round),
        )
    }
}

@Composable
private fun UsageWeek(days: List<Long?>) {
    val palette = LocalSpatialPalette.current
    val max = days.filterNotNull().maxOrNull()?.coerceAtLeast(1) ?: return
    val chartLabel = stringResource(R.string.spacepro_overview_week)
    Canvas(Modifier.size(SpatialTokens.OverviewChartWidth, SpatialTokens.OverviewChartHeight)
        .semantics { contentDescription = chartLabel }) {
        val step = size.width / days.size
        days.forEachIndexed { i, amount ->
            if (amount == null) return@forEachIndexed
            val height = size.height * (amount.toFloat() / max).coerceIn(0f, 1f)
            drawRoundRect(
                color = palette.positiveText.copy(alpha = if (i == days.lastIndex) 1f else 0.55f),
                topLeft = Offset(i * step, size.height - height),
                size = Size(step * 0.66f, height),
                cornerRadius = CornerRadius(step * 0.22f),
            )
        }
    }
}

@Composable
private fun DecisionsAndSchedule(
    page: SpatialOverview,
    state: SpatialUiState,
    connected: Boolean,
    actions: OverviewActions,
) {
    val palette = LocalSpatialPalette.current
    val locale = LocalConfiguration.current.locales[0]
    val shortDate = remember(locale) { DateTimeFormatter.ofLocalizedDate(FormatStyle.SHORT).withLocale(locale) }
    val waitingForData = state.workspaceMode is WorkspaceMode.Live && state.hubParity.overviewData != OverviewData.Current
    Section(
        stringResource(R.string.spacepro_overview_needs_you),
        page.requests, palette.strongAccentInk,
        empty = when {
            !connected -> stringResource(R.string.spacepro_overview_offline_saved)
            state.hubParity.loading && waitingForData -> stringResource(R.string.spacepro_overview_loading)
            else -> stringResource(R.string.spacepro_no_pending_requests)
        },
    ) { request ->
        val kind = interactionKindLabel(request.kind)
        val name = request.overviewTitle(state.sessionByKey[request.sessionKey])
        val selected = (state.subwindowMode as? SubwindowMode.NeedsYouReviewer)?.interactionId == request.id
        OverviewRow(
            icon = R.drawable.ic_spacepro_bell,
            title = name ?: kind,
            detail = if (name == null) stringResource(R.string.spacepro_overview_hidden_request) else kind,
            ink = palette.strongAccentInk,
            enabled = connected,
            selected = selected,
            onClick = { actions.review(request) },
        )
    }
    if (page.decisions.isNotEmpty()) {
        Section(stringResource(R.string.spacepro_overview_decisions), page.decisions, palette.cautionText) { decision ->
            OverviewRow(
                R.drawable.ic_spacepro_todos, decision.todo.title,
                decision.directionName ?: stringResource(R.string.spacepro_overview_go_to_todo),
                palette.cautionText,
            ) { actions.navigate(HubWebDestination.Todos, decision.todo.id) }
        }
    }
    if (page.needsAttention.isNotEmpty()) {
        Section(stringResource(R.string.spacepro_overview_attention), page.needsAttention, palette.cautionText) { session ->
            OverviewRow(
                R.drawable.ic_lucide_terminal, session.spatialDisplayTitle(),
                stringResource(R.string.spacepro_overview_agent), palette.cautionText,
            ) { actions.agent(session.key) }
        }
    }
    Section(
        stringResource(R.string.spacepro_overview_agenda), page.followUps, palette.workingText,
        empty = when {
            page.overdueBacklog > 0 -> null
            waitingForData -> stringResource(R.string.spacepro_overview_no_data)
            else -> stringResource(R.string.spacepro_overview_no_schedule)
        },
    ) { follow ->
        val date = when (follow.due) {
            GlanceDue.Overdue -> stringResource(R.string.spacepro_overview_overdue)
            GlanceDue.Today -> stringResource(R.string.spacepro_overview_due_today)
            GlanceDue.Soon, GlanceDue.Later -> follow.dueDay?.format(shortDate)
            null -> if (follow.waiting) stringResource(R.string.spacepro_overview_waiting) else null
        }
        OverviewRow(
            R.drawable.ic_spacepro_todos, follow.title,
            date ?: stringResource(R.string.spacepro_overview_follow_up),
            if (follow.due == GlanceDue.Overdue) palette.dangerAccent else palette.workingText,
        ) { actions.navigate(HubWebDestination.Todos, follow.id) }
    }
    if (page.overdueBacklog > 0) {
        OverviewRow(
            R.drawable.ic_spacepro_todos, stringResource(R.string.spacepro_overview_late_tasks),
            stringResource(R.string.spacepro_overview_more_overdue, page.overdueBacklog), palette.dangerAccent,
        ) { actions.navigate(HubWebDestination.Todos, null) }
    }
    if (page.inbox.isNotEmpty()) {
        Section(stringResource(R.string.spacepro_overview_mail_unread), page.inbox, palette.positiveText) { item ->
            OverviewRow(
                R.drawable.ic_spacepro_inbox, item.title.ifBlank { stringResource(R.string.spacepro_nav_inbox) },
                stringResource(R.string.spacepro_inbox_unread), palette.positiveText,
            ) { actions.navigate(HubWebDestination.Inbox, item.id) }
        }
    }
}

@Composable
private fun ActivitySections(page: SpatialOverview, actions: OverviewActions) {
    val palette = LocalSpatialPalette.current
    Section(
        stringResource(R.string.spacepro_overview_active), page.active, palette.workingText,
        empty = stringResource(R.string.spacepro_overview_no_active),
    ) { entry ->
        when (entry) {
            is OverviewActiveItem.Agent -> OverviewRow(
                R.drawable.ic_lucide_terminal, entry.session.spatialDisplayTitle(),
                entry.machineName?.takeIf { it.isNotBlank() && it != entry.session.machineId }
                    ?: stringResource(R.string.spacepro_overview_agent),
                palette.workingText,
            ) { actions.agent(entry.session.key) }
            is OverviewActiveItem.TodoActive -> OverviewRow(
                R.drawable.ic_spacepro_todos, entry.todo.title,
                if (entry.stepsTotal > 0) stringResource(R.string.spacepro_overview_step_progress, entry.stepsDone, entry.stepsTotal)
                else stringResource(R.string.spacepro_overview_tasks),
                palette.workingText,
            ) { actions.navigate(HubWebDestination.Todos, entry.todo.id) }
        }
    }
    Section(
        stringResource(R.string.spacepro_overview_unread), page.unread, palette.positiveText,
        empty = stringResource(R.string.spacepro_overview_no_unread),
    ) { entry ->
        when (entry) {
            is OverviewUnreadItem.Agent -> OverviewRow(
                R.drawable.ic_lucide_terminal, entry.session.spatialDisplayTitle(),
                entry.machineName?.takeIf { it.isNotBlank() && it != entry.session.machineId }
                    ?: stringResource(R.string.spacepro_overview_agent),
                palette.positiveText,
            ) { actions.agent(entry.session.key) }
            is OverviewUnreadItem.TodoFinished -> OverviewRow(
                R.drawable.ic_spacepro_check, entry.todo.title,
                stringResource(R.string.spacepro_overview_done), palette.positiveText,
            ) { actions.navigate(HubWebDestination.Todos, entry.todo.id) }
            is OverviewUnreadItem.Inbox -> OverviewRow(
                R.drawable.ic_spacepro_inbox, entry.item.title, stringResource(R.string.spacepro_nav_inbox),
                palette.positiveText,
            ) { actions.navigate(HubWebDestination.Inbox, entry.item.id) }
        }
    }
    if (page.yesterday.isNotEmpty()) {
        Section(stringResource(R.string.spacepro_overview_done_yesterday), page.yesterday, palette.positiveText) { done ->
            OverviewRow(
                R.drawable.ic_spacepro_check, done.title, stringResource(R.string.spacepro_overview_done), palette.positiveText,
            ) { actions.navigate(HubWebDestination.Todos, done.id) }
        }
    }
}

@Composable
private fun <T> Section(
    title: String,
    entries: List<T>,
    tone: Color,
    empty: String? = null,
    row: @Composable (T) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var limit by rememberSaveable { mutableIntStateOf(VISIBLE_ROWS) }
    Column(
        modifier = Modifier.fillMaxWidth().readingSurface(palette.cardSurface)
            .padding(SpatialTokens.CardInset),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth().padding(horizontal = SpatialTokens.ComposerInset),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Text(
                text = title, style = spatialSubtitleStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.primaryInk, modifier = Modifier.semantics { heading() }.weight(1f),
            )
            if (entries.isNotEmpty()) CountPill(entries.size, tone, fillAlpha = 0.10f)
        }
        if (entries.isEmpty() && empty != null) {
            Text(
                text = empty, color = palette.secondaryInk, style = spatialBodyStyle(),
                modifier = Modifier.padding(SpatialTokens.ComposerInset),
            )
        }
        entries.take(limit).forEach { row(it) }
        if (entries.size > VISIBLE_ROWS) {
            val more = entries.size - limit
            Text(
                text = if (more > 0) stringResource(R.string.spacepro_overview_board_more, more)
                    else stringResource(R.string.spacepro_collapse),
                color = palette.strongAccentInk, style = spatialBodyStyle(),
                modifier = Modifier.fillMaxWidth().clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .spatialHitTarget().spatialAdaptiveHover()
                    .clickable(role = Role.Button) {
                        limit = if (more > 0) limit + VISIBLE_ROWS else VISIBLE_ROWS
                    }
                    .padding(SpatialTokens.GapMin),
            )
        }
    }
}

@Composable
private fun OverviewRow(
    icon: Int,
    title: String,
    detail: String,
    ink: Color,
    enabled: Boolean = true,
    selected: Boolean = false,
    onClick: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    Row(
        modifier = Modifier.fillMaxWidth().defaultMinSize(minHeight = SpatialTokens.HitMin)
            .clip(shape).background(palette.selectedSurface)
            .then(if (selected) Modifier.border(SpatialTokens.Hairline, palette.strongAccentInk, shape) else Modifier)
            .spatialAdaptiveHover().semantics { if (selected) this.selected = true }
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.GapCozy),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        SpatialLeadingIcon(icon, tint = ink)
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap)) {
            Text(
                text = title.ifBlank { stringResource(R.string.spacepro_overview_tasks) },
                color = if (enabled) palette.primaryInk else palette.secondaryInk, style = spatialBodyStyle(),
                maxLines = 2, overflow = TextOverflow.Ellipsis,
            )
            Text(detail, color = ink, style = spatialMetaStyle(), maxLines = 1, overflow = TextOverflow.Ellipsis)
        }
        if (enabled) SpatialLeadingIcon(
            if (selected) R.drawable.ic_spacepro_check else R.drawable.ic_spacepro_arrow_right,
            tint = if (selected) palette.strongAccentInk else palette.secondaryInk,
        )
    }
}
