package persona.android.ui

import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.State
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalContext
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.repeatOnLifecycle
import androidx.navigation3.runtime.EntryProviderScope
import androidx.navigation3.runtime.NavKey
import java.time.ZonedDateTime
import kotlin.coroutines.ContinuationInterceptor
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.emptyFlow
import persona.android.navigation.needsYouRoute
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.Todo
import persona.core.contracts.api.AskAnswer
import persona.core.contracts.api.CurrentAssistant
import persona.core.contracts.api.ExtensionUiPlace
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.OverviewNavigationApi
import persona.core.contracts.api.TaskAnswerDelivery
import persona.core.contracts.api.hubCodedFailure
import persona.core.designsystem.LocalIsSidebarRoot
import persona.core.designsystem.LocalManagerGroup
import persona.core.designsystem.operationFeedback
import persona.core.domain.tasks.OverviewInboxSource
import persona.core.domain.tasks.blockedDecisionRound
import persona.core.domain.tasks.buildOverviewSnapshot
import persona.core.domain.tasks.isRecordedDeliveryRefusal
import persona.core.domain.tasks.recordedDeliveryRefusalReason
import persona.core.hub.HttpNavigationApi
import persona.core.hub.OkHttpHubConnection
import persona.core.moduleapi.LocalModulePlaces
import persona.core.moduleapi.serves
import persona.core.navigation.AgentsRoute
import persona.core.navigation.AppTab
import persona.core.navigation.ChatRoute
import persona.core.navigation.ConversationKind
import persona.core.navigation.InboxItemRoute
import persona.core.navigation.InboxRoute
import persona.core.navigation.KnowledgeRoute
import persona.core.navigation.MachinesRoute
import persona.core.navigation.ModelPurposeRoute
import persona.core.navigation.Navigator
import persona.core.navigation.OverviewRoute
import persona.core.navigation.PersonalCalendarRoute
import persona.core.navigation.PersonalTodoDetailRoute
import persona.core.navigation.ResolvedRoute
import persona.core.navigation.SidebarScheduleRoute
import persona.core.navigation.TerminalRoute
import persona.core.navigation.TodosRoute
import persona.core.navigation.UsageCalendarRoute
import persona.feature.agents.AgentsPreferencesSnapshot
import persona.feature.assistant.AssistantAppHost
import persona.feature.assistant.LocalAssistantHost
import persona.feature.assistant.NeedsYouLine
import persona.feature.assistant.overview.LocalOverviewNavigationStore
import persona.feature.assistant.overview.OverviewActions
import persona.feature.assistant.overview.OverviewDecisionAnswerResult
import persona.feature.assistant.overview.OverviewNavigationRepository
import persona.feature.assistant.overview.OverviewScreen
import persona.feature.assistant.overview.SharedPrefsOverviewNavigationCache
import persona.feature.assistant.overview.rememberOverviewMorning
import persona.feature.assistant.proactive.AssistantProactiveScreen
import persona.feature.inbox.agentWorking
import persona.feature.settings.ExtensionSlots
import persona.feature.settings.LocalExtensionPageVisible
import persona.feature.settings.SettingsServices

/**
 * Provides the hub-synced and locally cached [OverviewNavigationRepository] for the current hub scope,
 * mirroring [SavedPromptsHost] and [StarredMessagesHost].
 */
@Composable
internal fun OverviewPreferencesHost(
    connection: OkHttpHubConnection?,
    identity: String,
    content: @Composable () -> Unit,
) {
    val api = remember(connection) { connection?.let { HttpNavigationApi(it) } }
    OverviewPreferencesHost(
        connection = connection,
        identity = identity,
        api = api,
        content = content,
    )
}

@Composable
internal fun OverviewPreferencesHost(
    connection: HubConnection?,
    identity: String,
    api: OverviewNavigationApi?,
    content: @Composable () -> Unit,
) {
    val context = LocalContext.current
    val compositionScope = rememberCoroutineScope()
    val repoScope = remember(connection, identity, api) {
        val dispatcher = compositionScope.coroutineContext[ContinuationInterceptor] ?: Dispatchers.Main.immediate
        CoroutineScope(SupervisorJob(compositionScope.coroutineContext[Job]) + dispatcher)
    }
    DisposableEffect(repoScope) {
        onDispose { repoScope.cancel() }
    }
    val store = remember(repoScope) {
        val cache = SharedPrefsOverviewNavigationCache(context, identity)
        OverviewNavigationRepository(api = api, connection = connection, scope = repoScope, cache = cache)
    }
    CompositionLocalProvider(LocalOverviewNavigationStore provides store, content = content)
}

/** Registers both [OverviewRoute] and [SidebarScheduleRoute] cleanly outside `PersonaShell`'s body. */
internal fun EntryProviderScope<NavKey>.shellOverviewAndScheduleEntries(
    navigator: Navigator,
    session: ShellSession,
    services: SettingsServices,
    currentAssistant: CurrentAssistant,
    sessionRows: State<List<Session>>,
    todos: List<Todo>,
    pending: List<Interaction>,
    needsYouLines: List<NeedsYouLine>,
    agentSettings: State<AgentsPreferencesSnapshot>,
    extensionSlots: ExtensionSlots?,
    onShowAssistantHome: () -> Unit,
    onSidebarDestination: (NavKey) -> Unit,
    onOpenWithCard: (ResolvedRoute) -> Unit,
) {
    entry<OverviewRoute> {
        ShellOverviewPage(
            navigator = navigator,
            session = session,
            services = services,
            currentAssistant = currentAssistant,
            sessions = sessionRows.value,
            todos = todos,
            pending = pending,
            needsYouLines = needsYouLines,
            preferences = agentSettings.value,
            extensionSlots = extensionSlots,
            onShowAssistantHome = onShowAssistantHome,
            onSidebarDestination = onSidebarDestination,
            onOpenWithCard = onOpenWithCard,
        )
    }
    entry<SidebarScheduleRoute> {
        AssistantAppHost(navigator) {
            val management = LocalAssistantHost.current?.management
            val scoped = remember(management, currentAssistant.id) { management?.forManager(currentAssistant.id) }
            AssistantProactiveScreen(
                onBack = navigator::back,
                onOpenConversation = { key -> navigator.navigate(ChatRoute(key.machineId, key.sessionId, ConversationKind.Assistant)) },
                onModelConfiguration = { purpose -> navigator.navigate(ModelPurposeRoute(purpose, currentAssistant.id)) },
                management = scoped,
                owner = currentAssistant.id,
            )
        }
    }
}

@Composable
private fun ShellOverviewPage(
    navigator: Navigator,
    session: ShellSession,
    services: SettingsServices,
    currentAssistant: CurrentAssistant,
    sessions: List<Session>,
    todos: List<Todo>,
    pending: List<Interaction>,
    needsYouLines: List<NeedsYouLine>,
    preferences: AgentsPreferencesSnapshot,
    extensionSlots: ExtensionSlots?,
    onShowAssistantHome: () -> Unit,
    onSidebarDestination: (NavKey) -> Unit,
    onOpenWithCard: (ResolvedRoute) -> Unit,
) {
    val context = LocalContext.current
    val machines by session.sessions.machines.collectAsStateWithLifecycle()
    val inboxSnapshot by session.inbox.snapshot.collectAsStateWithLifecycle()
    val assistantSnapshot by session.assistant.assistant.collectAsStateWithLifecycle()
    val slotsState by (extensionSlots?.state ?: remember { MutableStateFlow(persona.feature.settings.ExtensionSlotsState()) })
        .collectAsStateWithLifecycle()

    val machineNames = remember(machines) { machines.associate { it.id to it.displayName } }
    val scopedSessions = remember(sessions, currentAssistant) {
        sessions.filter { currentAssistant.ownsOn(it.machineId, it.manager) }
    }
    val scopedTodos = remember(todos, currentAssistant) {
        todos.filter { currentAssistant.owns(it.manager) }
    }
    val pendingBySession = remember(pending, currentAssistant) {
        pending.filter { currentAssistant.ownsOn(it.machineId, it.manager) }.groupBy { it.homeKey }
    }
    val scopedInbox = remember(inboxSnapshot.records, currentAssistant) {
        inboxSnapshot.records
            .filter { currentAssistant.owns(it.manager) }
            .map { record ->
                OverviewInboxSource(
                    item = record.item,
                    lark = record.feedId != null,
                    working = record.agentWorking,
                )
            }
    }
    val conversationTitles = remember(assistantSnapshot.conversations) {
        assistantSnapshot.conversations.associate { it.sessionId to (it.title.orEmpty()) }
    }
    var expiredAt by remember { mutableLongStateOf(0L) }
    val snapshot = remember(
        expiredAt,
        scopedTodos,
        scopedSessions,
        scopedInbox,
        pendingBySession,
        preferences.mutes,
        preferences.seen,
        machineNames,
        assistantSnapshot.directionNames,
        conversationTitles,
    ) {
        buildOverviewSnapshot(
            todos = scopedTodos,
            sessions = scopedSessions,
            inboxItems = scopedInbox,
            pendingCards = pendingBySession,
            mutes = preferences.mutes,
            seenAgentVersions = preferences.seen,
            machineNames = machineNames,
            directionNames = assistantSnapshot.directionNames,
            conversationTitles = conversationTitles,
        )
    }

    val lifecycle = LocalLifecycleOwner.current.lifecycle
    val visible = LocalExtensionPageVisible.current
    LaunchedEffect(lifecycle, visible, session.sessions) {
        if (visible) lifecycle.repeatOnLifecycle(Lifecycle.State.RESUMED) {
            session.sessions.requestSessionChanges()
        }
    }
    LaunchedEffect(lifecycle, snapshot.nextFinishExpiryMs) {
        val expiry = snapshot.nextFinishExpiryMs ?: return@LaunchedEffect
        lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) {
            // Recalculate against wall time when the phone wakes up.
            delay((expiry - System.currentTimeMillis()).coerceAtLeast(0L))
            expiredAt = expiry
        }
    }

    val extensionCards: List<ExtensionUiPlace> = slotsState.cards
    val extensionUi = services.extensions?.takeUnless { services.demo }
    val invalidations = extensionSlots?.invalidations ?: emptyFlow()
    val managerGroup = LocalManagerGroup.current

    val features by session.features.collectAsStateWithLifecycle()
    val routing = remember(currentAssistant, features, session) { shellTasksRouting(currentAssistant, features, session) }
    val management = remember(session, currentAssistant.choice) { session.assistantManagement?.forManager(currentAssistant.id) }
    val showKnowledge = session.knowledge != null && LocalModulePlaces.current.serves(KnowledgeRoute::class)
    val feeds by (session.tasks?.feeds ?: remember { MutableStateFlow(emptyMap()) }).collectAsStateWithLifecycle()
    val main = assistantSnapshot.mainSession?.takeIf { assistantSnapshot.managerId == currentAssistant.id }
    var now by remember { mutableStateOf(ZonedDateTime.now()) }
    LaunchedEffect(lifecycle, visible) {
        if (visible) lifecycle.repeatOnLifecycle(Lifecycle.State.RESUMED) {
            while (true) {
                now = ZonedDateTime.now()
                delay(30_000)
            }
        }
    }
    val morning = management?.let { scoped ->
        rememberOverviewMorning(
            scope = session.identity,
            manager = routing.managerId,
            visible = visible,
            machines = remember(machines, currentAssistant) {
                machines.filter { currentAssistant.ownsOn(it.id, it.manager) }
            },
            metrics = session.metrics,
            management = scoped,
            showKnowledge = showKnowledge,
            personalApi = session.personalTodosApi.takeIf { routing.personalTodosAvailable },
            todos = scopedTodos,
            feed = main?.let { feeds[it.sessionId] }.orEmpty(),
            now = now,
            onRefresh = {
                session.sessions.requestSessionChanges()
                session.tasks?.refreshTodos()
            },
        )
    }

    val actions = remember(
        routing,
        scopedTodos,
        context,
        navigator,
        session,
        currentAssistant,
        managerGroup,
        onShowAssistantHome,
        onSidebarDestination,
        onOpenWithCard,
    ) {
        OverviewActions(
            onOpenMainChat = onShowAssistantHome,
            onOpenComputers = { onSidebarDestination(MachinesRoute) },
            onOpenTokens = { navigator.navigate(UsageCalendarRoute) },
            onOpenKnowledge = { onSidebarDestination(KnowledgeRoute) },
            onOpenCalendar = {
                when {
                    routing.personalTodosAvailable -> navigator.navigate(PersonalCalendarRoute)
                    routing.coreTasksActive -> onSidebarDestination(routing.primaryListRoute)
                    else -> onSidebarDestination(SidebarScheduleRoute)
                }
            },
            onOpenSchedule = { onSidebarDestination(SidebarScheduleRoute) },
            onOpenPersonalTodo = { id -> navigator.navigate(PersonalTodoDetailRoute(routing.managerId.raw, id)) },
            onOpenAssistantChat = { key -> navigator.navigate(ChatRoute(key.machineId, key.sessionId, ConversationKind.Assistant)) },
            onOpenTodo = { todoId ->
                navigator.navigate(routing.detailRouteForTodo(todoId, scopedTodos.find { it.id == todoId }))
            },
            onViewFinished = { item ->
                val routing = shellTasksRouting(currentAssistant, session.features.value, session)
                if (routing.canWriteCore && currentAssistant.roster?.ownerOf(item.todo.manager) == routing.managerId.raw) {
                    session.tasks?.openedFinishedTodo(item)
                }
            },
            onOpenTodos = { onSidebarDestination(TodosRoute) },
            onOpenAgent = { key -> navigator.navigate(ChatRoute(key.machineId, key.sessionId, ConversationKind.Agent)) },
            onOpenAgents = { navigator.selectTab(AppTab.Agents); navigator.navigate(AgentsRoute) },
            onOpenInboxItem = { itemId -> navigator.navigate(InboxItemRoute(itemId)) },
            onOpenInbox = { onSidebarDestination(InboxRoute) },
            onOpenNeedsYouLine = { line -> onOpenWithCard(needsYouRoute(line)) },
            onOpenExtensionRoute = { route -> navigator.navigate(route) },
            onAnswerDecision = session.tasks?.let { tasksStore ->
                { todo, optionLabel, onDone, onError ->
                    tasksStore.answerTaskWithDelivery(
                        todo = todo,
                        answer = AskAnswer.Option(optionLabel),
                        onError = { err ->
                            if (isRecordedDeliveryRefusal(err)) {
                                onDone(recordedRefusalResult(err))
                            } else {
                                onError(operationFeedback(err).text.resolve(context.resources))
                            }
                        },
                        onChanged = { onDone(OverviewDecisionAnswerResult.AlreadyHandled) },
                        onDone = { taken, delivery ->
                            onDone(
                                when {
                                    !taken -> OverviewDecisionAnswerResult.AlreadyHandled
                                    delivery == TaskAnswerDelivery.Pending -> OverviewDecisionAnswerResult.Pending
                                    delivery == TaskAnswerDelivery.RecordedForSupervisor -> OverviewDecisionAnswerResult.RecordedForSupervisor
                                    delivery == TaskAnswerDelivery.RecordedRefused -> {
                                        val round = todo.blockedDecisionRound() ?: todo.ask?.askedAt.orEmpty()
                                        val rec = tasksStore.answerDeliveryFor(todo.id, round)
                                        OverviewDecisionAnswerResult.RecordedRefused(
                                            dialog = rec?.dialog,
                                            reason = rec?.reason,
                                            terminal = rec?.terminal,
                                        )
                                    }
                                    else -> OverviewDecisionAnswerResult.Taken
                                },
                            )
                        },
                    )
                }
            },
            onDeclineBlockedDecision = session.tasks?.let { tasksStore ->
                { todo, onDone, onError ->
                    tasksStore.declineBlockedAsk(
                        todo = todo,
                        onError = { err ->
                            if (isRecordedDeliveryRefusal(err)) {
                                onDone(recordedRefusalResult(err))
                            } else {
                                onError(operationFeedback(err).text.resolve(context.resources))
                            }
                        },
                        onChanged = { onDone(OverviewDecisionAnswerResult.AlreadyHandled) },
                        onDone = { taken, _ ->
                            onDone(
                                if (taken) OverviewDecisionAnswerResult.RecordedForSupervisor
                                else OverviewDecisionAnswerResult.AlreadyHandled,
                            )
                        },
                    )
                }
            },
            onOpenTerminal = { key ->
                val scoped = if (managerGroup.isNullOrBlank() || GroupKeys.namespaceOf(key.machineId) != null) key
                    else GroupKeys.key(key, managerGroup)
                navigator.navigate(TerminalRoute(scoped.machineId, scoped.sessionId))
            },
            sendReceipts = session.tasks,
            todoImages = session.tasks,
        )
    }

    val onBack = if (LocalIsSidebarRoot.current) null else navigator::back
    OverviewScreen(
        snapshot = snapshot,
        needsYouLines = needsYouLines,
        extensionCards = extensionCards,
        extensionUi = extensionUi,
        actions = actions,
        extensionInvalidations = invalidations,
        scopeKey = session.identity,
        morning = morning,
        now = now,
        onBack = onBack,
    )
}

private fun recordedRefusalResult(err: Throwable): OverviewDecisionAnswerResult.RecordedRefused {
    val coded = hubCodedFailure(err)
    val terminal = if (!coded?.machineId.isNullOrBlank() && !coded?.sessionId.isNullOrBlank()) {
        persona.core.contracts.SessionKey(coded!!.machineId!!, coded.sessionId!!)
    } else null
    return OverviewDecisionAnswerResult.RecordedRefused(
        dialog = coded?.dialog?.takeIf(String::isNotBlank),
        reason = recordedDeliveryRefusalReason(err),
        terminal = terminal,
    )
}
