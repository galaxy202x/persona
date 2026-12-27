package persona.spacepro.state

import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import persona.core.contracts.AgentState
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.sort.canRead
import persona.core.domain.tasks.OverviewActiveItem
import persona.core.domain.tasks.OverviewDecisionItem
import persona.core.domain.tasks.OverviewUnreadItem
import persona.core.domain.tasks.buildOverviewSnapshot

/** Availability of the last aggregate read, separate from the socket connection and the refresh spinner. */
enum class OverviewData { Awaiting, Current, Incomplete }

/** A one-level return path. No navigation state or server identity is persisted across launches. */
data class SpatialOverviewLink(
    val destination: HubWebDestination,
    val origin: PrimaryDestination,
    val hubGeneration: Long,
    val itemId: String? = null,
    val todayOnly: Boolean = false,
) {
    internal fun accepts(ui: SpatialUiState, target: HubWebDestination?, currentHub: Long): Boolean {
        if (!ui.showingOverview || ui.workspaceMode.requiresPairingForReview ||
            origin != ui.primaryDestination || hubGeneration != currentHub || destination != target
        ) return false
        if (todayOnly) return target == HubWebDestination.Todos && itemId == null
        return when (target) {
            HubWebDestination.Todos -> itemId == null || ui.hubParity.todos.any { it.id == itemId }
            HubWebDestination.Inbox -> itemId == null || ui.hubParity.inboxItems.any { it.id == itemId && !it.done }
            HubWebDestination.Knowledge, HubWebDestination.Machines, HubWebDestination.TokenUsage -> itemId == null
            else -> false
        }
    }

    override fun toString() = "SpatialOverviewLink(destination=$destination, hasItem=${itemId != null})"
}

internal val SpatialUiState.currentOverviewLink: SpatialOverviewLink?
    get() = overviewLink?.takeIf {
        it.destination == activeWebDestination && it.hubGeneration == machineTelemetry.hubGeneration
    }

internal val SpatialUiState.showingOverview: Boolean
    get() = activeWebDestination == HubWebDestination.Overview && !settingsOpen && workspaceMode != WorkspaceMode.Unpaired

internal fun SpatialUiState.canOpenOverviewAgent(key: SessionKey): Boolean {
    if (!showingOverview || workspaceMode.requiresPairingForReview || key in agentLifecycle.pendingRemovals) return false
    val session = sessionByKey[key] ?: return false
    return !session.assistant && !session.archived && !session.unlisted && session.canRead &&
        !session.quiet && !session.hiddenByDirectory &&
        !SpatialSwarmBoardModel.isReadOnlySwarmStub(session) && !agentLifecycle.isMuted(session)
}

internal fun SpatialUiState.canOpenOverviewRequest(request: Interaction): Boolean =
    showingOverview && !workspaceMode.requiresPairingForReview &&
        (workspaceMode !is WorkspaceMode.Live || workspaceMode.connectionState == ConnectionState.Online) &&
        request in actionableBySession[request.sessionKey].orEmpty()

/** The same redaction policy applies to the small glance and the main page. */
internal fun Interaction.overviewTitle(session: Session?): String? {
    if (secret == true || isSecretRun || isSecretHandoff || fields.orEmpty().any { it.secret }) return null
    return sequenceOf(taskTitle, sessionTitle, session?.title).mapNotNull { it?.substringBefore('\n')?.trim() }
        .firstOrNull { it.isNotBlank() && it != sessionId && it != machineId && it != cwd }
}

internal fun Todo.dueOnOverviewDay(today: LocalDate, zone: ZoneId): Boolean =
    !isCancelled && !isDone && !quiet && OverviewGlance.dueDay(this, zone) == today

/** Each section uses the shared Android rules or an existing headset projection. No local status inference. */
internal class SpatialOverview(
    val today: LocalDate,
    val requests: List<Interaction>,
    val decisions: List<OverviewDecisionItem>,
    val unread: List<OverviewUnreadItem>,
    val active: List<OverviewActiveItem>,
    val inbox: List<InboxItemSummary>,
    val followUps: List<GlanceFollow>,
    val overdueBacklog: Int,
    val needsAttention: List<Session>,
    val yesterday: List<GlanceDone>,
    val computers: List<Machine>,
    val dailyTokens: List<Long?>,
    val dueToday: List<Todo>,
) {
    companion object {
        fun from(ui: SpatialUiState, now: Instant, zone: ZoneId): SpatialOverview {
            val parity = ui.hubParity
            val today = now.atZone(zone).toLocalDate()
            val mute = ui.agentLifecycle.mutes
            val agents = ui.agentSessions.filter {
                it.canRead && !it.unlisted && !SpatialSwarmBoardModel.isReadOnlySwarmStub(it)
            }
            val sessions = agents + ui.assistantSessions
            val overview = buildOverviewSnapshot(
                todos = parity.todos,
                sessions = sessions,
                inboxItems = emptyList(),
                pendingCards = ui.actionableBySession,
                mutes = AgentPreferences(mute.spaces, mute.sessions, mute.allowed),
                machineNames = ui.machineById.mapValues { it.value.name },
                directionNames = parity.directions.associate { it.id to it.name },
                nowMs = now.toEpochMilli(),
                zone = zone,
            )
            // A request already has a home in the review queue. Never repeat the same agent as active or unread.
            val waiting = ui.actionableBySession.keys
            val decisionIds = overview.decisions.mapTo(HashSet()) { it.todo.id }
            val open = parity.todos.filterNot { it.isCancelled || it.isDone || it.quiet }
            val follow = OverviewGlance.followUps(
                open.filterNot { it.id in decisionIds }, today, zone, max = open.size,
                sessionLookup = ui.sessionByKey::get,
            )
            val active = overview.active.filterNot {
                when (it) {
                    is OverviewActiveItem.Agent -> it.session.key in waiting
                    is OverviewActiveItem.TodoActive -> it.todo.id in decisionIds
                }
            }
            val unread = overview.unread.filterNot { it is OverviewUnreadItem.Agent && it.session.key in waiting }
            val unreadTodoIds = unread.filterIsInstance<OverviewUnreadItem.TodoFinished>().mapTo(HashSet()) { it.todo.id }
            return SpatialOverview(
                today = today,
                requests = ui.actionableInteractions,
                decisions = overview.decisions,
                unread = unread,
                active = active,
                needsAttention = agents.filter {
                    it.agentState == AgentState.NeedsYou && it.key !in ui.rawPendingSessionKeys &&
                        !it.quiet && !it.hiddenByDirectory && !ui.agentLifecycle.isMuted(it)
                },
                yesterday = OverviewGlance.doneYesterday(parity.todos, today, zone)
                    .filterNot { it.id in unreadTodoIds },
                // The headset has compact inbox summaries without the phone's tier. Use its explicit unread flag.
                inbox = parity.inboxItems.filter { !it.done && it.unread }.distinctBy { it.id },
                followUps = follow.rows,
                overdueBacklog = follow.moreOverdue,
                computers = ui.deduplicatedMachines,
                // Keep real calendar gaps, including an unreported current day, distinct from a reported zero.
                dailyTokens = (6 downTo 0).map { parity.tokenUsage.sampleOn(today.minusDays(it.toLong()))?.total },
                dueToday = open.filter { it.dueOnOverviewDay(today, zone) },
            )
        }
    }
}
