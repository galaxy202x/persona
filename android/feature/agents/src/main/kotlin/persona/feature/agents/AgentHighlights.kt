package persona.feature.agents

import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.repeatOnLifecycle
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import persona.core.contracts.CoreText
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.CurrentAssistant
import persona.core.contracts.api.HighlightReason
import persona.core.contracts.api.HighlightRow
import persona.core.contracts.api.HighlightSection
import persona.core.contracts.api.HighlightTier
import persona.core.designsystem.JEmptyState
import persona.core.designsystem.JNotice
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.sort.AgentGrouping
import persona.core.domain.sort.AgentListGroup
import persona.core.domain.sort.admits
import persona.core.domain.sort.isCoveredBotHome

/** Supplied only for the selected assistant with the existing Highlights preference enabled. */
class AgentHighlightsSource(
    val scope: String,
    val manager: String,
    val read: suspend () -> List<HighlightSection>,
)

val LocalAgentHighlights = compositionLocalOf<AgentHighlightsSource?> { null }

internal class HighlightsView(
    val selected: Boolean,
    val select: (Boolean) -> Unit,
) {
    var sections by mutableStateOf<List<HighlightSection>?>(null)
    var failed by mutableStateOf(false)
    var refreshing by mutableStateOf(false)
    var request by mutableIntStateOf(0)
    val folds = mutableStateMapOf<HighlightTier, Boolean>()
    var expanded by mutableStateOf(false)

    fun refresh() {
        refreshing = true
        request++
    }
}

@Composable
internal fun rememberHighlights(
    model: AgentsViewModel,
    assistant: CurrentAssistant,
    available: Boolean,
    page: AgentsPageState,
    connection: ConnectionState,
    list: LazyListState,
): HighlightsView? {
    val source = LocalAgentHighlights.current?.takeIf { available && it.manager == assistant.id } ?: return null
    var unsupported by remember(source) { mutableStateOf(false) }
    if (unsupported) return null
    return key(model, source, assistant.choice.generation) {
        val stored by remember { model.highlightsSelected(source.scope) }.collectAsStateWithLifecycle(false)
        val selected = stored && page.preferences.range != AgentRange.History
        val view = remember(selected, page.preferences.range) {
            HighlightsView(selected) { enable ->
                if (enable && page.preferences.range == AgentRange.History) model.range(AgentRange.Running)
                model.selectHighlights(source.scope, enable)
            }
        }
        val lifecycle = LocalLifecycleOwner.current.lifecycle
        if (selected) LaunchedEffect(view, lifecycle, connection, view.request, page.preferences.pins, page.preferences.mutes) {
            lifecycle.repeatOnLifecycle(Lifecycle.State.RESUMED) {
                while (true) {
                    try {
                        val incoming = withContext(Dispatchers.IO) { source.read() }
                        // Let the current gesture finish before moving rows underneath the finger.
                        if (view.sections != null) withTimeoutOrNull(AgentsFeedTiming.CAP_MILLIS) {
                            snapshotFlow { list.isScrollInProgress }.first { !it }
                        }
                        currentCoroutineContext().ensureActive()
                        view.sections = incoming
                        view.failed = false
                    } catch (cancelled: CancellationException) {
                        throw cancelled
                    } catch (_: UnsupportedOperationException) {
                        currentCoroutineContext().ensureActive()
                        unsupported = true
                        view.select(false)
                        return@repeatOnLifecycle
                    } catch (_: Exception) {
                        currentCoroutineContext().ensureActive()
                        view.failed = true
                    } finally {
                        view.refreshing = false
                    }
                    delay(30_000)
                }
            }
        }
        view
    }
}

/** One choice in the existing DirectoryGrouping control. Only ordinary choices have a display-settings value. */
internal sealed interface GroupingChoice {
    val label: String
    val checked: Boolean

    data class Ordinary(val value: AgentGrouping, override val label: String, override val checked: Boolean,
                        val active: HighlightsView?) : GroupingChoice
    data class Highlights(val view: HighlightsView, override val label: String) : GroupingChoice {
        override val checked get() = view.selected
    }
}

@Composable
internal fun groupingChoices(
    choices: List<AgentGrouping>, current: AgentGrouping, highlights: HighlightsView?,
): List<GroupingChoice> = buildList {
    if (highlights != null) add(GroupingChoice.Highlights(highlights, stringResource(R.string.agents_highlights)))
    val active = highlights?.takeIf { it.selected }
    choices.forEach { add(GroupingChoice.Ordinary(it, it.label, active == null && current == it, active)) }
}

internal fun AgentsViewModel.grouping(choice: GroupingChoice) {
    when (choice) {
        is GroupingChoice.Highlights -> choice.view.select(true)
        is GroupingChoice.Ordinary -> {
            choice.active?.select(false)
            grouping(choice.value)
        }
    }
}

internal data class HighlightList(val tree: List<AgentTreeEntry>, val reasons: Map<SessionKey, HighlightRow>)

@Composable
internal fun HighlightsView.rememberList(
    page: AgentsPageState, sessions: Map<SessionKey, Session>, everySession: List<Session>, needsYou: List<persona.core.domain.sort.NeedsYouRow>,
    assistant: CurrentAssistant, group: GroupFilter?, operations: AgentOperationsSnapshot,
): HighlightList {
    val known = remember(everySession) { everySession.mapTo(HashSet(), Session::key) }
    val visible = remember(sections, page, known, needsYou, assistant, group, operations) {
        highlightRows(sections.orEmpty(), page, sessions, known, needsYou.mapTo(HashSet()) { it.key }, assistant, group, operations)
    }
    val reasons = remember(visible) { visible.flatMap { it.rows }.associateBy { it.key } }
    return remember(visible, page, expanded, folds.toMap()) { HighlightList(tree(visible, page), reasons) }
}

/** Keep the hub's ranking. A regular paged list may not have loaded the recommended session yet. */
internal fun highlightRows(
    sections: List<HighlightSection>,
    page: AgentsPageState,
    live: Map<SessionKey, Session>,
    known: Set<SessionKey>,
    alreadyShown: Set<SessionKey>,
    assistant: CurrentAssistant,
    group: GroupFilter?,
    operations: AgentOperationsSnapshot,
): List<HighlightSection> {
    val names = page.machines.associate { it.id to it.displayName }
    val settings = page.settings
    val prefs = page.preferences
    return sections.mapNotNull { section ->
        val rows = section.rows.mapNotNull row@{ item ->
            val key = item.key
            if (key in alreadyShown || !group.admits(key.machineId) || operations.sessions[key]?.removes == true) return@row null
            // A live exclusion (hidden, archived, moved or closed) must win over an old summary.
            val session = live[key] ?: item.summary?.takeUnless { key in known } ?: return@row null
            if (!assistant.ownsOn(key.machineId, session.manager) || session.hiddenInAgents || session.isArchivedAgent ||
                session.isSubagent || session.foldedUnderKey != null || (!page.includeHidden && session.hiddenByDirectory) ||
                prefs.hides(session) || session.isCoveredBotHome(settings.coveredBotHomes) ||
                !settings.admits(session, prefs.pins, names, settings.now) ||
                !settings.quick.matches(session.listSession(prefs), settings.hidesAgentIntroducedUnread(session)) && key.path !in settings.kept
            ) return@row null
            item.copy(summary = session)
        }
        section.copy(rows = rows).takeIf { rows.isNotEmpty() }
    }
}

private const val FocusedPreview = 10

/** Reuse the ordinary row, selection, context menu and scroll anchors. Only headings and ordering are different. */
internal fun HighlightsView.tree(sections: List<HighlightSection>, page: AgentsPageState): List<AgentTreeEntry> = buildList {
    val searching = page.settings.query.isNotBlank()
    sections.forEach { section ->
        val tier = section.tier
        val folded = tier != HighlightTier.NeedsYou && !searching && (folds[tier] ?: section.folded)
        val rows = section.rows.map { requireNotNull(it.summary).listSession(page.preferences) }
        val cap = tier == HighlightTier.Focused && !searching && rows.size > FocusedPreview
        val shown = if (cap && !expanded) rows.take(FocusedPreview) else rows
        val group = AgentListGroup(tier.wire, CoreText.plain(""), rows, shown, folded)
        add(TreeGroupEntry(group, space = false, depth = 0, first = isEmpty()))
        if (!folded) {
            shown.forEachIndexed { index, row ->
                add(TreeRowEntry(row, 0, index == 0, index == shown.lastIndex, located = true))
            }
            if (cap) add(TreeShowAllEntry(group, rows.size, 0, expanded))
        }
    }
}

internal val HighlightTier.label: String
    @Composable get() = stringResource(when (this) {
        HighlightTier.NeedsYou -> persona.core.designsystem.R.string.designsystem_core_state_needs_you
        HighlightTier.Focused -> R.string.agents_highlights_focused
        HighlightTier.Recent -> R.string.agents_highlights_recent
        HighlightTier.Unknown -> R.string.agents_highlights
    })

@Composable
internal fun HighlightRow.reasonText(now: java.time.Instant): String? = when (reason) {
    HighlightReason.Pinned -> stringResource(R.string.agents_highlights_pinned)
    HighlightReason.Progress -> stringResource(R.string.agents_highlights_progress)
    HighlightReason.Message -> stringResource(R.string.agents_highlights_message)
    HighlightReason.Opened -> opened?.let { stringResource(R.string.agents_highlights_viewed, relativeTime(agentResources(), it, now)) }
        ?: stringResource(R.string.agents_highlights_recent)
    HighlightReason.Direction, HighlightReason.Todo -> detail.takeIf { it.isNotEmpty() }
    // Status reasons already have the same spoken label on the session row.
    HighlightReason.NeedsYou, HighlightReason.Unread, HighlightReason.Working,
    HighlightReason.Finished, HighlightReason.Unknown -> null
}

internal fun LazyListScope.highlightStatus(ranked: HighlightsView, empty: Boolean) {
    if (ranked.failed || ranked.sections == null || empty) {
        item("highlight-status") {
            when {
                ranked.failed -> JNotice(
                    text = stringResource(if (ranked.sections == null) R.string.agents_highlights_failed else R.string.agents_highlights_stale),
                    actionLabel = stringResource(persona.core.designsystem.R.string.designsystem_retry),
                    onAction = ranked::refresh,
                )
                ranked.sections == null -> AgentsListPlaceholder()
                else -> JEmptyState(
                    stringResource(R.string.agents_highlights_empty),
                    stringResource(R.string.agents_highlights_hint), icon = PersonaIcons.agentChat,
                )
            }
        }
    }
}

@Composable
internal fun HighlightHeading(ranked: HighlightsView, group: AgentListGroup, canFold: Boolean) {
    val tier = HighlightTier.entries.first { it.wire == group.id }
    val interactive = canFold && tier != HighlightTier.NeedsYou
    JSectionHeader(
        tier.label, count = group.rows.size, sub = interactive,
        modifier = Modifier.padding(top = Tokens.Space.s).heightIn(min = Tokens.MinTouch.android),
        open = if (interactive) !group.folded else null,
        onClick = if (interactive) ({ ranked.folds[tier] = !group.folded }) else null,
    )
}
