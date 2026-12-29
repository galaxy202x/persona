package persona.core.data

import persona.core.contracts.CoreText.Key
import persona.core.contracts.*
import persona.core.contracts.api.*
import persona.core.data.ContinuityAdapter.Input
import persona.core.data.ContinuityAdapter.Batch
import persona.core.domain.ContinuityReducer.Gap
import persona.core.domain.ContinuitySync.Action
import kotlinx.coroutines.*
import kotlinx.coroutines.flow.*
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.sync.withPermit
import kotlinx.serialization.json.*
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong
import java.util.logging.Level
import java.util.logging.Logger

/**
 * Owns continuity for one pairing. Message bodies synchronize only for observed chats, chats closed within
 * [releaseAfterMillis] (still subscribed, so switching back is warm) and chats whose sent messages
 * [awaitingTranscript] still waits to see. Four other idle entries stay for warm navigation, the most recently closed
 * kept; at most 64 entries exist and a 65th simultaneous observer is rejected. These are policy limits, not measurements.
 * An entry nobody observes keeps only its newest [unobservedItems] (#21189): a running agent's turn pushed thousands of
 * items into chats closed minutes before, and paging back reads what was dropped again.
 */
class HubChatRepository(
    private val transport: ChatTransport,
    private val connection: HubConnection,
    private val cache: ChatItemsCache,
    private val sessions: SessionsRepository,
    private val scope: CoroutineScope,
    private val foreground: StateFlow<Boolean> = MutableStateFlow(true),
    private val seen: (suspend (SessionKey) -> Unit)? = null,
    /** Told the session's transcript whenever it gains items (the outbox finds the messages sent from here in it). */
    private val transcript: (suspend (SessionKey, List<Item>) -> Unit)? = null,
    /** Sessions with a sent message not yet seen in their transcript: they keep syncing while closed. */
    private val awaitingTranscript: Flow<Set<SessionKey>> = emptyFlow(),
    /** How long a closed chat stays subscribed; 0 unsubscribes at once. */
    private val releaseAfterMillis: Long = 0,
    /** Streamed text publishes its first chunk at once, then at most once per this window; the turn's end publishes at once. */
    private val deltaPublishWindowMillis: Long = 50,
    /** How many of its newest items a chat nobody observes keeps; the hub's catch-up page holds as many. */
    private val unobservedItems: Int = UNOBSERVED_ITEMS,
    private val continuityFactory: (String, (ContinuityAdapter.Applied) -> Unit) -> ContinuityAdapter = ContinuityAdapters::create,
    /** Bounded backoff delays (ms) for retryable `/items` tail-load failures (#22336); injectable for deterministic tests. */
    private val itemsAutoRetryDelaysMillis: LongArray = ITEMS_AUTO_RETRY_DELAYS_MS,
) : ChatRepository, StructuralChatRepository {
    private class Entry(val key: SessionKey, val scope: CoroutineScope) {
        lateinit var continuity: ContinuityAdapter
        var appliedContinuity = ContinuityAdapter.State()
        val reducer get() = if (continuity.asynchronous) appliedContinuity else continuity.state
        val patches by lazy { kotlinx.coroutines.channels.Channel<ContinuityAdapter.Applied>(kotlinx.coroutines.channels.Channel.UNLIMITED) }
        val realtime = ChatRealtimeState(key)
        val operations = mutableMapOf<Long, CompletableDeferred<List<Action>>>()
        var nextOperation = 0L
        var lastSubmittedOperation = 0L
        var lastConsumedOperation = 0L
        val operationDrainWaiters = mutableListOf<Pair<Long, CompletableDeferred<Unit>>>()
        val activeFolds = mutableSetOf<String>()
        val inputs = Mutex()
        /** Transport epoch follows submitted history, not the possibly older applied frame. Guarded by [inputs]. */
        var submittedHistory: String? = null
        var historyGeneration = 0L
        val older = Mutex()
        val lock = Mutex()
        val requests = Mutex()
        val saving = Mutex()
        /** An items event's save is waiting for [saving]; later events ride on it (it reads the state once it starts). */
        val persistPending = AtomicBoolean(false)
        val reconciliations = mutableMapOf<CompletableDeferred<Unit>, Long>()
        var followupCoverage: Int? = null
        var followupPages = 0
        val ready = CompletableDeferred<Unit>()
        val state = MutableStateFlow(ChatSnapshot(verified = false))
        var subscribed = false
        var subscriptionReady = CompletableDeferred<Unit>()
        var seenHistory: String? = null
        var references = 0
        /** Active `applyDirectionClear` calls pinning this entry against idle eviction; guarded by [entries]. */
        var clearPinCount = 0
        /** Monotonically incremented whenever a direction clear boundary is applied for this entry. */
        val clearGeneration = AtomicLong(0L)
        /** Closed, but still subscribed until [release] runs. */
        var lingering = false
        var release: Job? = null
        /** Order of the last close; the most recently closed idle entries are kept. */
        var closedAt = 0L
        var awaited = false
        var opening: Job? = null
        var timer: Job? = null
        var lastSeen: Item? = null
        var previousSession: Session? = null
        var currentSessions: List<Session>? = null
        var machineOnline: Boolean? = null
        var closeConfirmed = false
        var listedGone = false
        var stopRequested = false
        var turnDurationSeconds: Long? = null
        var durationAfterSeq: Int = 0
        var lastUserId: String? = null
        var eventError: String? = null
        var errorAfterOperation = 0L
        var observedTranscript: List<Item>? = null
        var durationItems: List<Item>? = null
        var durations: Map<String, RecordedDuration> = emptyMap()
        var durationSeconds: Map<String, Long> = emptyMap()
        /** Back online or reopened and no live delta since: the empty delta that ends a turn may have been missed. */
        var reconnected = false
        /** The open streaming window (see [scheduleDeltaPublish]); null when none is open. Guarded by [lock]. */
        var deltaWindow: Job? = null
        /** A delta arrived since the window's last publish. Guarded by [lock]. */
        var deltaDirty = false
        /**
         * Committed snapshot held on screen while a history rewrite awaits its replacement page
         * (matching web `useTranscript.ts` `replacing`), so intermediate empty or partial states
         * never wipe loaded messages, drop `hasOlder`, reset live drafts, or overwrite the disk cache.
         * Guarded by [lock].
         */
        var replacing: ChatSnapshot? = null
        /** Live streaming delta buffered while [replacing] holds the previous history on screen. Guarded by [lock]. */
        var pendingReplacementDelta: DeltaEvent? = null
        var pendingReplacementDeltaEnded = false
        var pendingReplacementDeltaClearGeneration = 0L
        /**
         * Nothing has come from the hub for this chat yet: its first page is on its way, or was refused as not_loaded
         * and waits for the watch ([notLoadedWait]). With nothing cached the chat shows its loading state meanwhile, not
         * an empty chat (#8321).
         */
        var firstPagePending = true
        /** The open's first read was refused as not_loaded ([awaitWatch]): ends the wait if no items come first. */
        var notLoadedWait: Job? = null
        /** Detached pure-rewind branches from the latest page or items push (#18238). Guarded by [lock]. */
        var tailBranches: List<TailBranch> = emptyList()
        var tailBranchesHistory: String? = null
        /** True only after an authoritative (non-fallback) latest page or catch-up committed. Written under [lock]. */
        @Volatile var anchored = false
        /** True when disk cache restore populated non-empty items for this entry. Guarded by [lock]. */
        var restoredFromCache = false
        /** True when displayed items came from a degraded `fallback: true` page. Guarded by [lock]. */
        var partial = false
        /** Tail `/items` load failure shown when empty or unanchored (#22336). Guarded by [lock]. */
        var pageError: String? = null
        var pageErrorKind: ItemsErrorKind? = null
        var retrying = false
        var autoRetryPending = false
        var autoRetryDeferred = false
        var autoRetryAttempts = 0
        var autoRetryJob: Job? = null
        /** Incremented on each authoritative latest/reload page commit; guarded by [lock]. */
        var pageEpoch = 0L
        /** True when non-fallback live push or catch-up items landed after the last latest page; guarded by [lock]. */
        var liveUpdatedAfterPage = false
        /** Coalesces concurrent silent confirmation rereads ([confirmLatest]); guarded by [lock]. */
        var confirmingLatest: CompletableDeferred<Unit>? = null
        /** Tracks async page/backlog metadata until `consumeAsync` applies the operation. */
        val pendingPageMeta = mutableMapOf<Long, PendingPageMeta>()
        val pendingBacklogFallbacks = mutableMapOf<Long, Boolean>()
        val pendingLivePushItems = mutableSetOf<Long>()
        val pendingUnanchoredIncremental = mutableSetOf<Long>()
        /** Source-authoritative timeline metadata keyed by entry ID, replaced on latest/reload and merged on older pages. */
        val timelineEntries = LinkedHashMap<String, persona.core.contracts.generated.TimelineEntryMeta>()
    }

    private data class PendingPageMeta(
        val fallback: Boolean = false,
        val moreAfter: Boolean = false,
        val reloadOrLatest: Boolean = false,
        val after: Boolean = false,
        val hasItems: Boolean = false,
        val timelineEntries: List<persona.core.contracts.generated.TimelineEntryMeta>? = null,
        val replaceTimelineEntries: Boolean = false,
    )

    private val entries = LinkedHashMap<SessionKey, Entry>(64, 0.75f, true)
    private val images = ImageBytesCache()
    private val backgroundSlots = Semaphore(3)
    private var closes = 0L

    /**
     * Session-level background-fold request policy (#35466, #37328), set by the chat UI for main and direction
     * conversations. Kept outside [entries] so a released/evicted entry keeps the policy for the next cold open.
     */
    private val backgroundFoldPolicy =
        java.util.concurrent.ConcurrentHashMap<SessionKey, persona.core.contracts.api.BackgroundFoldRequest>()
    /** Accepted turn-scoped clear boundaries keyed by session so delayed pre-clear reads cannot resurrect old items. */
    private val clearBoundaries = java.util.concurrent.ConcurrentHashMap<SessionKey, DirectionClearBoundary>()
    /** First-observation history order per session; shares [clearBoundaries] lifetime across entry eviction. */
    private val observedHistories = java.util.concurrent.ConcurrentHashMap<SessionKey, LinkedHashSet<String>>()

    override suspend fun setBackgroundFoldRequest(session: SessionKey, enabled: Boolean) =
        setBackgroundFoldPolicy(session, persona.core.contracts.api.BackgroundFoldRequest.Legacy(enabled))

    override suspend fun setBackgroundFoldPolicy(
        session: SessionKey,
        policy: persona.core.contracts.api.BackgroundFoldRequest,
    ) {
        val previous = backgroundFoldPolicy.put(session, policy)
            ?: persona.core.contracts.api.BackgroundFoldRequest.Legacy(false)
        // Any real policy change re-reads with the new hint so the snapshot and server fold placeholders rebuild
        // cleanly in every direction (Legacy <-> Timeline, fold_classes changes, on <-> off). Repeated same values
        // are no-ops.
        if (previous != policy) {
            val entry = existing(session) ?: return
            dispatch(entry, listOf(Action.FetchLatest()))
        }
    }

    /** Latest / `before_seq` list query carrying the session's background-fold policy; never used for after_seq/range. */
    private fun listQuery(session: SessionKey, beforeSeq: Int? = null): ItemsQuery =
        when (val policy = backgroundFoldPolicy[session]) {
            is persona.core.contracts.api.BackgroundFoldRequest.Timeline ->
                ItemsQuery(beforeSeq = beforeSeq, timelineMeta = true, foldClasses = policy.foldClasses)
            is persona.core.contracts.api.BackgroundFoldRequest.Legacy ->
                ItemsQuery(beforeSeq = beforeSeq, foldBackground = policy.enabled)
            null -> ItemsQuery(beforeSeq = beforeSeq, foldBackground = false)
        }

    override suspend fun loadBackgroundFoldPage(session: SessionKey, fromSeq: Int, throughSeq: Int): ItemsResponse =
        transport.items(session, ItemsQuery(fromSeq = fromSeq, throughSeq = throughSeq, foldWork = true))

    init {
        scope.launch(start = CoroutineStart.UNDISPATCHED) {
            connection.events.collect { event ->
                when (event) {
                    is ItemsEvent -> existing(SessionKey(event.machineId, event.sessionId))?.let { entry ->
                        entry.ready.await()
                        synchronized(entries) { if (entry.subscribed) entry.subscriptionReady.complete(Unit) }
                        val pushPlan = entry.lock.withLock {
                            if (clearBoundaries[entry.key]?.rejectsHistory(event.history) == true) return@withLock PushPlan.Ignore
                            val clearGen = entry.clearGeneration.get()
                            recordSeenHistoryLocked(entry, entry.reducer.history)
                            recordSeenHistoryLocked(entry, event.history)
                            val preClearPush = event.items.isNotEmpty() &&
                                clearBoundaries[entry.key]?.isPreClearForSameHistory(event.history, event.items, event.toSeq) == true
                            if (!preClearPush) {
                                event.tailBranches?.let { branches ->
                                    val changed = applyTailBranchesLocked(
                                        entry,
                                        branches,
                                        event.history ?: entry.reducer.history,
                                        clearGen,
                                    )
                                    if (changed && entry.continuity.asynchronous) publish(entry)
                                }
                            }
                            val unanchoredIncremental = !event.backlog && event.hasMore == null && !entry.anchored
                            when {
                                event.backlog && event.fallback -> {
                                    val effectiveHasMore = entry.reducer.hasMore != false || event.hasMore == true
                                    PushPlan.Fallback(Input.Older(event.items, hasMore = effectiveHasMore), clearGen)
                                }
                                unanchoredIncremental -> {
                                    // Non-authoritative incremental WS push while unanchored (regardless of pageError
                                    // or fromSeq) must NEVER advance covered, clear pageError, or abort auto-retry.
                                    if (event.items.isEmpty()) {
                                        PushPlan.Ignore
                                    } else if (entry.reducer.covered == 0 && !entry.reducer.loadedOnce) {
                                        val maxSeq = event.items.maxOf { it.seq }.coerceAtLeast(1)
                                        PushPlan.UnanchoredIncremental(
                                            Input.Push(Batch(event.items, history = null, fromSeq = 1, toSeq = maxSeq,
                                                backlog = false, hasMore = null, moreAfter = false)),
                                            clearGen,
                                        )
                                    } else {
                                        val preservedHasMore = entry.reducer.hasMore != false
                                        PushPlan.UnanchoredIncremental(Input.Older(event.items, hasMore = preservedHasMore), clearGen)
                                    }
                                }
                                else -> PushPlan.Normal(
                                    Input.Push(Batch(event.items, event.history, event.fromSeq, event.toSeq,
                                        event.backlog, event.hasMore, event.moreAfter, committedToSeq = event.committedToSeq)),
                                    backlogFallback = if (event.backlog) event.fallback else null,
                                    clearGeneration = clearGen,
                                )
                            }
                        }
                        when (pushPlan) {
                            PushPlan.Ignore -> Unit
                            is PushPlan.Fallback -> {
                                if (entry.continuity.asynchronous) {
                                    acceptAsync(
                                        entry,
                                        pushPlan.input,
                                        backlogFallback = true,
                                        expectedClearGeneration = pushPlan.clearGeneration,
                                    )
                                    entry.lock.withLock {
                                        if (entry.clearGeneration.get() != pushPlan.clearGeneration) return@withLock
                                        entry.partial = true
                                        firstPageIn(entry)
                                        if (entry.pageErrorKind != ItemsErrorKind.Unavailable) scheduleAutoRetryLocked(entry)
                                        publish(entry, verified = false)
                                    }
                                } else {
                                    entry.lock.withLock {
                                        if (entry.clearGeneration.get() != pushPlan.clearGeneration) return@withLock
                                        val result = acceptSyncLocked(entry, pushPlan.input)
                                        if (result.rejected) return@withLock
                                        entry.partial = true
                                        if (entry.reducer.items.isNotEmpty()) entry.replacing = null
                                        firstPageIn(entry)
                                        if (entry.pageErrorKind != ItemsErrorKind.Unavailable) scheduleAutoRetryLocked(entry)
                                        publish(entry, verified = false)
                                    }
                                }
                            }
                            is PushPlan.UnanchoredIncremental -> {
                                // Unanchored incremental WS pushes carry only live tail updates, not the first page;
                                // never call firstPageIn(entry), which would clear firstPagePending and cancel notLoadedWait (#32010).
                                if (entry.continuity.asynchronous) {
                                    acceptAsync(
                                        entry,
                                        pushPlan.input,
                                        unanchoredIncremental = true,
                                        expectedClearGeneration = pushPlan.clearGeneration,
                                    )
                                } else {
                                    entry.lock.withLock {
                                        if (entry.clearGeneration.get() != pushPlan.clearGeneration) return@withLock
                                        val result = acceptSyncLocked(entry, pushPlan.input)
                                        if (result.rejected) return@withLock
                                        publish(entry, verified = false)
                                    }
                                }
                            }
                            is PushPlan.Normal -> {
                                val actions = if (entry.continuity.asynchronous) {
                                    acceptAsync(
                                        entry,
                                        pushPlan.input,
                                        backlogFallback = pushPlan.backlogFallback,
                                        livePushItems = !event.backlog && !event.fallback && event.items.isNotEmpty(),
                                        expectedClearGeneration = pushPlan.clearGeneration,
                                    )?.requests.orEmpty()
                                } else pushSynchronous(
                                    entry,
                                    pushPlan.input,
                                    fallback = event.fallback,
                                    expectedClearGeneration = pushPlan.clearGeneration,
                                )
                                dispatch(entry, actions)
                                if (!entry.continuity.asynchronous && !event.fallback && entry.lock.withLock { entry.anchored } &&
                                    entry.persistPending.compareAndSet(false, true)
                                ) entry.scope.launch { persist(entry) }
                            }
                        }
                    }
                    is DeltaEvent -> existing(SessionKey(event.machineId, event.sessionId))?.let { entry ->
                        val clearGen = entry.clearGeneration.get()
                        entry.ready.await()
                        entry.lock.withLock {
                            if (entry.clearGeneration.get() != clearGen) return@withLock
                            val boundary = clearBoundaries[entry.key]
                            if (boundary != null && boundary.rejectsHistory(entry.reducer.history)) return@withLock
                            if (entry.replacing != null) {
                                if (boundary != null && boundary.rejectsHistory(entry.replacing?.history)) return@withLock
                                entry.reconnected = false
                                if (!event.turnFinished) {
                                    entry.pendingReplacementDelta = event
                                    entry.pendingReplacementDeltaClearGeneration = clearGen
                                    entry.pendingReplacementDeltaEnded = false
                                } else {
                                    entry.stopRequested = false
                                    entry.deltaWindow?.cancel()
                                    entry.deltaWindow = null
                                    entry.pendingReplacementDeltaClearGeneration = clearGen
                                    entry.pendingReplacementDeltaEnded = true
                                    requestSync(entry.key)
                                }
                                return@withLock
                            }
                            val minSeq = boundary?.takeIf { it.history == entry.reducer.history }?.clearFloorSeq ?: 0
                            entry.realtime.delta(event, entry.reducer.items, minSeq)
                            entry.reconnected = false
                            if (!event.turnFinished) {
                                entry.turnDurationSeconds = null
                                entry.durationAfterSeq = entry.reducer.items.lastOrNull()?.seq ?: 0
                                scheduleDeltaPublish(entry)
                            }
                            else {
                                entry.stopRequested = false
                                // The turn's end publishes now; a window left open would hold the next turn's first chunk.
                                entry.deltaWindow?.cancel()
                                entry.deltaWindow = null
                                requestSync(entry.key)
                                publish(entry)
                            }
                        }
                    }
                    is ScreenEvent -> existing(SessionKey(event.machineId, event.sessionId))?.let { entry ->
                        val clearGen = entry.clearGeneration.get()
                        entry.ready.await()
                        entry.lock.withLock {
                            if (entry.clearGeneration.get() != clearGen) return@withLock
                            val boundary = clearBoundaries[entry.key]
                            if (boundary != null && boundary.rejectsHistory(entry.reducer.history)) return@withLock
                            if (boundary != null && boundary.rejectsScreenAt(event.ts)) return@withLock
                            val minSeq = boundary?.takeIf { it.history == entry.reducer.history }?.clearFloorSeq ?: 0
                            entry.realtime.screen(event, entry.reducer.items, minSeq)
                            if (event.status in listOf("idle", "done", "offline", "blocked")) entry.stopRequested = false
                            publish(entry)
                        }
                    }
                    // Every open session records the call, but only the one showing its row is rebuilt (#5341).
                    is ToolCallEvent -> retainedEntries().forEach { entry -> entry.lock.withLock {
                        if (entry.realtime.tool(event, entry.reducer.items)) publish(entry)
                    } }
                    is HookEvent -> update(SessionKey(event.machineId, event.sessionId)) { entry ->
                        if (event.event == "Stop") {
                            entry.stopRequested = false
                            entry.realtime.finish()
                        }
                        requestSync(entry.key)
                    }
                    // The hub's own failure for the chat (a backlog it could not read): said, and a first page no longer awaited.
                    is ErrorEvent -> when (event.code) {
                        SocketSnapshot.ItemsPageRequired, SocketSnapshot.RefreshVisible -> {
                            val keys = synchronized(entries) {
                                entries.values.filter {
                                    (it.references > 0 || it.lingering || it.awaited) &&
                                        (event.machineId == null || event.machineId == it.key.machineId) &&
                                        (event.sessionKey == null || event.sessionKey == it.key)
                                }.map { it.key }
                            }
                            keys.forEach(::requestSync)
                        }
                        else -> event.sessionKey?.let { key -> update(key) {
                            if (it.continuity.asynchronous) recordAsyncError(it, event.error.ifBlank { DataText.of(Key.UnknownError) })
                            else it.eventError = event.error.ifBlank { DataText.of(Key.UnknownError) }
                            firstPageIn(it)
                        } }
                    }
                    is SessionsEvent -> retainedEntries().filter { it.key.machineId == event.machineId }.forEach { entry ->
                        entry.lock.withLock {
                            if (sessions !is HubSessionsRepository && connection.state.value == ConnectionState.Online)
                                entry.currentSessions = event.sessions.map { it.copy(machineId = event.machineId) }
                            publish(entry)
                        }
                    }
                    is MachinesEvent -> retainedEntries().forEach { entry -> entry.lock.withLock {
                        if (sessions !is HubSessionsRepository && connection.state.value == ConnectionState.Online)
                            entry.machineOnline = event.machines.firstOrNull { it.id == entry.key.machineId }?.online
                        publish(entry)
                    } }
                    is RevsEvent -> event.revs.keys.forEach { sid -> requestSync(SessionKey(event.machineId, sid)) }
                    else -> Unit
                }
            }
        }
        scope.launch {
            connection.state.collect { state ->
                val active = synchronized(entries) { entries.values.filter { it.references > 0 || it.lingering } }
                if (state == ConnectionState.Online) {
                    active.forEach { entry -> entry.scope.launch {
                        entry.ready.await()
                        if (entry.continuity.asynchronous) {
                            entry.lock.withLock { entry.reconnected = true }
                            dispatch(entry, acceptAsync(entry, Input.Reconnect)?.requests.orEmpty())
                        } else dispatch(entry, entry.lock.withLock {
                            entry.reconnected = true
                            entry.continuity.accept(Input.Reconnect)!!.requests
                        })
                        catchUp(entry)
                        entry.lock.withLock { if (foreground.value) resumeAutoRetryLocked(entry) }
                    } }
                } else retainedEntries().forEach { entry ->
                    synchronized(entries) { entry.subscribed = false; entry.subscriptionReady = CompletableDeferred() }
                    entry.lock.withLock {
                        entry.currentSessions = null
                        entry.machineOnline = null
                        pauseAutoRetryLocked(entry)
                        publish(entry, verified = false)
                    }
                }
            }
        }
        scope.launch {
            var previous = emptyMap<SessionKey, Long?>()
            val verified = (sessions as? HubSessionsRepository)?.verifiedLists ?: MutableStateFlow(VerifiedSessionLists())
            combine(sessions.sessions, verified) { list, _ -> list }.collect { list ->
                list.forEach { session ->
                    if (session.rev != previous[session.key]) requestSync(session.key)
                }
                retainedEntries().forEach { entry -> entry.lock.withLock {
                    publish(entry)
                } }
                previous = list.associate { it.key to it.rev }
            }
        }
        scope.launch {
            foreground.collect { isForeground ->
                if (isForeground) {
                    if (connection.state.value == ConnectionState.Online) {
                        retainedEntries().forEach { entry ->
                            requestSync(entry.key)
                            entry.scope.launch {
                                entry.ready.await()
                                entry.lock.withLock { resumeAutoRetryLocked(entry) }
                            }
                        }
                    }
                } else {
                    retainedEntries().forEach { entry ->
                        entry.scope.launch {
                            entry.ready.await()
                            entry.lock.withLock {
                                pauseAutoRetryLocked(entry)
                                publish(entry)
                            }
                        }
                    }
                }
            }
        }
        scope.launch {
            awaitingTranscript.distinctUntilChanged().collect { keys ->
                synchronized(entries) {
                    entries.values.forEach { it.awaited = it.key in keys }
                    keys.filter { it !in entries && (entries.size < 64 || entries.values.any { e -> e.references == 0 && e.clearPinCount == 0 }) }
                        .forEach { entry(it).awaited = true }
                    trimIdleEntries()
                }
                keys.forEach(::requestSync)
            }
        }
    }

    /** Reconcile only observed sessions; HTTP catch-up drains every forward page. */
    suspend fun reconcileOpened() = coroutineScope {
        val active = synchronized(entries) { entries.values.filter { it.references > 0 } }
        active.map { entry -> async {
            entry.ready.await()
            entry.opening?.join()
            entry.timer?.cancelAndJoin()
            synchronized(entries) { entry.subscribed = false }
            if (entry.continuity.asynchronous) reconcileAsync(entry)
            else {
                entry.lock.withLock {
                    entry.continuity.accept(Input.FillFailed)
                    publish(entry, verified = false)
                    dispatch(entry, entry.continuity.accept(Input.Reconnect)!!.requests)
                }
                catchUp(entry)
                entry.state.first { it.verified }
            }
        } }.awaitAll()
        Unit
    }

    /** Wrap the paired hub's action service so confirmed operations update the same snapshot. */
    fun trackActions(delegate: ChatActions): ChatActions = object : ChatActions {
        override suspend fun isMuted(session: Session) = delegate.isMuted(session)
        override suspend fun execute(session: Session, action: ChatAction): ChatActionResult {
            val result = delegate.execute(session, action)
            recordAction(session, action, result)
            return result
        }
        override suspend fun verify(session: Session, action: ChatAction): ChatActionResult {
            val result = delegate.verify(session, action)
            recordAction(session, action, result, verified = true)
            return result
        }
        override suspend fun continueStart(session: Session, choice: String): Session = delegate.continueStart(session, choice)
        override suspend fun editQueue(session: Session, keep: List<Int>) = delegate.editQueue(session, keep)
        override suspend fun sendQueuedNow(session: Session) = delegate.sendQueuedNow(session)
        override suspend fun retryUndelivered(session: Session, messageId: String) = delegate.retryUndelivered(session, messageId)
        override suspend fun deleteUndelivered(session: Session, messageId: String) = delegate.deleteUndelivered(session, messageId)
        override suspend fun stopBackgroundAndSendUndelivered(session: Session, messageId: String) =
            delegate.stopBackgroundAndSendUndelivered(session, messageId)
        override suspend fun info(session: Session) = delegate.info(session)
        override suspend fun lookupLink(session: Session) = delegate.lookupLink(session)
        override suspend fun completeRow(session: Session) = delegate.completeRow(session)
        override suspend fun completeRow(session: Session, includeArchived: Boolean) =
            delegate.completeRow(session, includeArchived)
        override suspend fun childRows(session: Session) = delegate.childRows(session)
        override suspend fun childPage(session: Session, since: String?) = delegate.childPage(session, since)
        override suspend fun interactionHistory(session: Session) = delegate.interactionHistory(session)
        override suspend fun standingAuthorizations(session: Session) = delegate.standingAuthorizations(session)
        override suspend fun revokeStandingAuthorization(session: Session, id: String) = delegate.revokeStandingAuthorization(session, id)
        override suspend fun restoreModel(session: Session) = delegate.restoreModel(session)
        override suspend fun catalogPrices(ids: List<String>) = delegate.catalogPrices(ids)
        override suspend fun fork(session: Session, atItemId: String): String {
            // A finished streamed reply keeps showing its draft id; the node only knows the transcript one (#5305).
            val entry = existing(session.key)
            return delegate.fork(session, entry?.lock?.withLock { entry.realtime.canonicalId(atItemId) } ?: atItemId)
        }
        override suspend fun privateOutbox(session: Session, command: OutboxCommand) =
            delegate.privateOutbox(session, command)
        override suspend fun rewind(session: Session, target: RewindTarget, restore: RewindRestore) = delegate.rewind(session, target, restore)
        override suspend fun sendEditedMessage(
            session: Session,
            text: String,
            clientMessageId: String,
            editGroupId: String?,
            reuseImagesFromItemId: String?,
            clearDraft: String?,
        ) = delegate.sendEditedMessage(session, text, clientMessageId, editGroupId, reuseImagesFromItemId, clearDraft)
        override suspend fun codexTakeoverInfo(session: Session) = delegate.codexTakeoverInfo(session)
        override suspend fun codexTakeover(session: Session, token: String, confirmStop: Boolean) = delegate.codexTakeover(session, token, confirmStop)
        override suspend fun startCodexContinuation(session: Session, info: CodexTakeoverInfo, operationId: String) =
            delegate.startCodexContinuation(session, info, operationId)
        override suspend fun codexContinuationOperation(session: Session, operationId: String) =
            delegate.codexContinuationOperation(session, operationId)
        override suspend fun questionReads(session: SessionKey) = delegate.questionReads(session)
        override suspend fun markQuestionsRead(session: SessionKey, ids: List<String>) =
            delegate.markQuestionsRead(session, ids)
    }

    /** The composer shares interruption state with menu actions. Failed requests leave it unchanged. */
    fun trackComposer(delegate: ChatComposerService): ChatComposerService = object : ChatComposerService by delegate {
        override suspend fun upload(session: SessionKey, name: String, file: java.io.File, destination: String): String =
            delegate.upload(session, name, file, destination)

        override suspend fun interrupt(session: SessionKey) {
            delegate.interrupt(session)
            update(session) { it.stopRequested = true }
        }
    }

    /** Only recorded durations may be supplied; never derive them from message timestamps. */
    suspend fun recordTurnDuration(session: SessionKey, seconds: Long?) {
        require(seconds == null || seconds >= 0)
        update(session) { it.turnDurationSeconds = seconds }
    }

    private suspend fun recordAction(session: Session, action: ChatAction, result: ChatActionResult, verified: Boolean = false) {
        update(session.key) { entry ->
            if (entry.previousSession == null) entry.previousSession = session
            if (result.isDone) when (action) {
                ChatAction.Interrupt -> entry.stopRequested = !verified
                ChatAction.Close -> entry.closeConfirmed = true
                else -> Unit
            }
        }
    }

    /** Existing consumers keep seeing each delta as a complete, immutable snapshot. */
    @OptIn(ExperimentalCoroutinesApi::class)
    override fun observe(session: SessionKey): Flow<ChatSnapshot> = observeStructure(session).flatMapLatest { snapshot ->
        val live = snapshot.liveText
        if (live.isEmpty()) flowOf(snapshot)
        else combine(live.map { (id, text) -> text.map { value -> id to value } }) { values ->
            val updates = values.toMap()
            snapshot.copy(items = snapshot.items.map { item ->
                updates[item.id]?.takeIf { it != item.text.orEmpty() }?.let { item.copy(text = it) } ?: item
            })
        }
    }

    override fun observeStructure(session: SessionKey): Flow<ChatSnapshot> = flow {
        var retained = false
        try {
            cache.retain(session)
            retained = true
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: Throwable) {
            logger.log(Level.WARNING, "Chat cache retain failed; continuing without cache", failure)
            clearCacheQuietly(session)
        }
        try {
            val entry = synchronized(entries) {
                val entry = entry(session)
                entry.references++
                if (entry.references == 1) {
                    // Reopened while still subscribed and anchored: live events kept it current, no cold open needed.
                    val warm = entry.lingering && entry.subscribed && entry.anchored
                    entry.release?.cancel()
                    entry.release = null
                    entry.lingering = false
                    if (!warm && entry.opening?.isActive != true) entry.opening = entry.scope.launch {
                        entry.ready.await()
                        // Cold opens always verify against a folded latest page, including when cache exists.
                        entry.lock.withLock {
                            entry.reconnected = true
                            if (!entry.anchored && !entry.restoredFromCache && entry.pageError == null && !entry.partial) {
                                entry.firstPagePending = true
                                publish(entry, verified = false)
                            }
                        }
                        latest(entry, initial = true)
                        dispatch(entry, if (entry.continuity.asynchronous) acceptAsync(entry, Input.Reconnect)?.requests.orEmpty()
                            else entry.lock.withLock { entry.continuity.accept(Input.Reconnect)!!.requests })
                    }
                }
                entry
            }
            try { emitAll(entry.state) }
            finally {
                synchronized(entries) {
                    entry.references--
                    if (entry.references == 0) {
                        entry.closedAt = ++closes
                        if (releaseAfterMillis > 0) {
                            entry.lingering = true
                            entry.release = entry.scope.launch {
                                delay(releaseAfterMillis)
                                synchronized(entries) { if (entry.references == 0) release(entry) }
                            }
                        } else release(entry)
                    }
                }
            }
        } finally {
            if (retained) withContext(NonCancellable) {
                try {
                    cache.release(session)
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (failure: Throwable) {
                    logger.log(Level.WARNING, "Chat cache release failed; clearing session cache", failure)
                    clearCacheQuietly(session)
                }
            }
        }
    }

    /** Latest arrival, independent of the merged UI publish window. */
    internal fun liveText(session: SessionKey): String? =
        existing(session)?.let { entry -> entry.realtime.currentText(entry.reducer.items) }

    /** Keep this send subscribed before POST, including while the main queue is binding its first conversation. */
    suspend fun withSendSubscription(session: SessionKey, send: suspend () -> persona.core.contracts.api.MessageTransportResult): persona.core.contracts.api.MessageTransportResult = coroutineScope {
        val mounted = CompletableDeferred<Unit>()
        val observer = launch(start = CoroutineStart.UNDISPATCHED) { observe(session).collect { mounted.complete(Unit) } }
        try {
            // Older hubs may send no initial items event. Bound this barrier and retain the legacy HTTP/outbox fallback.
            withTimeoutOrNull(3_000) {
                mounted.await()
                val ready = synchronized(entries) {
                    val entry = entries[session] ?: return@synchronized null
                    if (!entry.subscribed) entry.subscribed = connection.send(buildJsonObject {
                        envelope("subscribe", session).forEach { (key, value) -> put(key, value) }
                        put("lazy_images", true); put("fold_work", true)
                    })
                    entry.subscriptionReady
                }
                ready?.await()
            }
            send()
        } finally { observer.cancelAndJoin() }
    }

    override suspend fun modeChanges(session: SessionKey): List<ModeChange> = transport.modeChanges(session)

    override suspend fun earlierEnginePage(session: SessionKey, beforeSeq: Int?): ItemsResponse? =
        try {
            transport.items(session, ItemsQuery(beforeSeq = beforeSeq))
        } catch (error: CancellationException) {
            throw error
        } catch (error: Exception) {
            if (missingHistory(error) != null) null else throw error
        }


    override suspend fun retryLatest(session: SessionKey) {
        val entry = existing(session) ?: return
        entry.ready.await()
        val started = entry.lock.withLock {
            if (entry.retrying) return@withLock false
            entry.autoRetryJob?.cancel()
            entry.autoRetryJob = null
            entry.autoRetryPending = false
            entry.autoRetryDeferred = false
            entry.autoRetryAttempts = 0
            entry.retrying = true
            publish(entry)
            true
        }
        if (!started) return
        try {
            latest(entry, initial = !entry.anchored, allowWatchOnNotLoaded = false)
        } finally {
            withContext(NonCancellable) {
                entry.lock.withLock {
                    entry.retrying = false
                    publish(entry)
                }
            }
        }
    }

    override suspend fun applyDirectionClear(session: SessionKey, receipt: DirectionClearResponse) {
        if (receipt.epoch <= 0L || receipt.history.isNullOrBlank() || (receipt.clearFloorSeq ?: -1) < 0) return
        val entry = synchronized(entries) { entry(session).also { it.clearPinCount++ } }
        try {
            withContext(NonCancellable) {
                entry.ready.await()
                val plan: DirectionClearPlan = entry.lock.withLock<DirectionClearPlan?> {
                    val currentHistory = entry.reducer.history
                    recordSeenHistoryLocked(entry, currentHistory)
                    val previous = clearBoundaries[session]
                    val resolution = DirectionClearBoundary.resolveReceipt(
                        receipt = receipt,
                        previous = previous,
                        previousHistory = currentHistory,
                        seenHistories = observedHistoriesSnapshot(session),
                    ) ?: return@withLock null
                    val next = resolution.boundary
                    val cleared = ContinuityAdapter.State(
                        items = emptyList(),
                        history = next.history,
                        covered = next.clearFloorSeq,
                        hasMore = false,
                        loadedOnce = true,
                    )
                    val alreadyOnTarget = currentHistory == next.history &&
                        (!entry.continuity.asynchronous || entry.appliedContinuity.history == next.history)
                    if (resolution.superseded) {
                        clearBoundaries[session] = next
                        if (alreadyOnTarget) publish(entry, verified = entry.state.value.verified)
                        return@withLock DirectionClearPlan(
                            boundary = next,
                            startedOnTarget = alreadyOnTarget,
                            clearedState = cleared,
                            replayOnly = true,
                            needsRefresh = !alreadyOnTarget,
                            skipPersist = !alreadyOnTarget,
                        )
                    }
                    if (previous != null && previous.isSameAcceptedBoundary(next) && alreadyOnTarget) {
                        if (next != previous) clearBoundaries[session] = next
                        return@withLock DirectionClearPlan(next, startedOnTarget = true, clearedState = cleared, replayOnly = true)
                    }
                    clearBoundaries[session] = next
                    entry.clearGeneration.incrementAndGet()
                    recordSeenHistoryLocked(entry, next.history)
                    val onTarget = currentHistory == next.history
                    resetRealtimeForDirectionClearLocked(entry)
                    if (!entry.continuity.asynchronous) {
                        if (onTarget) {
                            val sanitized = next.sanitize(entry.reducer)
                            if (sanitized != entry.reducer) entry.continuity.accept(Input.Restore(sanitized))
                            publish(entry, verified = entry.state.value.verified)
                        } else {
                            entry.continuity.accept(Input.Restore(cleared))
                            resetEntryForDirectionClearLocked(entry, next.history, resetRealtime = false)
                            publish(entry, verified = true)
                        }
                    } else if (onTarget) {
                        val sanitized = next.sanitize(entry.appliedContinuity)
                        if (sanitized != entry.appliedContinuity) entry.appliedContinuity = sanitized
                        publish(entry, verified = entry.state.value.verified)
                    }
                    DirectionClearPlan(next, onTarget, cleared)
                } ?: return@withContext
                if (plan.needsRefresh) {
                    dispatch(entry, listOf(Action.FetchLatest()))
                }
                if (!plan.replayOnly && entry.continuity.asynchronous) {
                    applyDirectionClearAsyncBarrier(entry, session, plan.boundary, plan.startedOnTarget, plan.clearedState)
                }
                if (!plan.skipPersist) {
                    persistDirectionClear(entry, plan.boundary)
                }
            }
            currentCoroutineContext().ensureActive()
        } finally {
            synchronized(entries) {
                entry.clearPinCount--
                if (entry.references == 0 && !entry.lingering && !entry.awaited && entry.clearPinCount == 0) {
                    entry.closedAt = ++closes
                    trimIdleEntries()
                }
            }
        }
    }

    private suspend fun applyDirectionClearAsyncBarrier(
        entry: Entry,
        session: SessionKey,
        boundary: DirectionClearBoundary,
        startedOnTarget: Boolean,
        clearedState: ContinuityAdapter.State,
    ) {
        var drainTarget: Long? = null
        val submittedEmptyRestore = submitRestoreBarrierAsync(entry, session, boundary) {
            if (startedOnTarget || entry.submittedHistory == boundary.history) {
                drainTarget = synchronized(entry.operations) { entry.lastSubmittedOperation }
                null
            } else {
                clearedState
            }
        }
        val initialDrain = drainTarget
        if (!submittedEmptyRestore && initialDrain != null) {
            var targetOp: Long = initialDrain
            for (attempt in 0 until 8) {
                awaitConsumedThrough(entry, targetOp)
                val restoreState = entry.lock.withLock {
                    if (clearBoundaries[session] != boundary) return@withLock null
                    val current = entry.appliedContinuity
                    if (current.history == boundary.history) boundary.sanitize(current).copy(loadedOnce = true)
                    else clearedState
                } ?: return
                var advancedOp: Long? = null
                val submitted = submitRestoreBarrierAsync(entry, session, boundary) {
                    val latestOp = synchronized(entry.operations) { entry.lastSubmittedOperation }
                    if (latestOp != targetOp) {
                        advancedOp = latestOp
                        null
                    } else {
                        restoreState
                    }
                }
                if (submitted) break
                targetOp = advancedOp ?: return
            }
        }
        entry.lock.withLock {
            if (clearBoundaries[session] != boundary) return@withLock
            if (entry.appliedContinuity.history == boundary.history) {
                val sanitized = boundary.sanitize(entry.appliedContinuity)
                if (sanitized != entry.appliedContinuity) entry.appliedContinuity = sanitized
                if (sanitized.items.isNotEmpty()) {
                    entry.replacing = null
                    publish(entry, verified = entry.state.value.verified)
                } else {
                    resetEntryForDirectionClearLocked(entry, boundary.history, resetRealtime = false)
                    publish(entry, verified = true)
                }
            } else {
                entry.appliedContinuity = clearedState
                resetEntryForDirectionClearLocked(entry, boundary.history, resetRealtime = true)
                publish(entry, verified = true)
            }
        }
    }

    private suspend fun submitRestoreBarrierAsync(
        entry: Entry,
        session: SessionKey,
        boundary: DirectionClearBoundary,
        stateToRestore: () -> ContinuityAdapter.State?,
    ): Boolean {
        val ready = CompletableDeferred<List<Action>>()
        val id = synchronized(entry.operations) { (++entry.nextOperation).also { entry.operations[it] = ready } }
        var submitted = false
        try {
            val immediate = entry.inputs.withLock {
                if (clearBoundaries[session] != boundary) return@withLock null
                val state = stateToRestore() ?: return@withLock null
                submitted = true
                acceptAsyncLocked(entry, Input.Restore(state), id)
            }
            if (submitted && immediate == null) {
                withTimeoutOrNull(3_000) { ready.await() }
            }
        } finally {
            synchronized(entry.operations) { entry.operations.remove(id) }
        }
        return submitted
    }

    private suspend fun awaitConsumedThrough(entry: Entry, targetOp: Long) {
        if (targetOp <= 0L) return
        val waiter = synchronized(entry.operations) {
            if (entry.lastConsumedOperation >= targetOp) null
            else CompletableDeferred<Unit>().also { entry.operationDrainWaiters += targetOp to it }
        } ?: return
        try {
            withTimeoutOrNull(3_000) { waiter.await() }
        } finally {
            synchronized(entry.operations) { entry.operationDrainWaiters.removeAll { it.second === waiter } }
        }
    }

    private fun markOperationsConsumed(entry: Entry, operations: List<ContinuityAdapter.Operation>) {
        val maxOp = operations.maxOfOrNull { it.id } ?: return
        val ready = synchronized(entry.operations) {
            if (maxOp > entry.lastConsumedOperation) entry.lastConsumedOperation = maxOp
            if (entry.operationDrainWaiters.isEmpty()) return
            val reached = entry.operationDrainWaiters.filter { it.first <= entry.lastConsumedOperation }
            if (reached.isEmpty()) return
            entry.operationDrainWaiters.removeAll { it.first <= entry.lastConsumedOperation }
            reached
        }
        ready.forEach { it.second.complete(Unit) }
    }

    private suspend fun persistDirectionClear(entry: Entry, boundary: DirectionClearBoundary) = entry.saving.withLock {
        entry.persistPending.set(false)
        val snapshot = entry.lock.withLock {
            if (trimUnobserved(entry)) publish(entry)
            val activeBoundary = clearBoundaries[entry.key] ?: boundary
            val raw = entry.reducer.cacheSnapshot()
            if (activeBoundary.rejectsHistory(raw.history)) return@withLock null
            activeBoundary.sanitize(raw)
        } ?: return@withLock
        cache.save(entry.key, snapshot)
    }

    private fun recordSeenHistoryLocked(entry: Entry, history: String?) {
        val value = history?.takeIf(String::isNotBlank) ?: return
        val seen = observedHistories.computeIfAbsent(entry.key) { LinkedHashSet() }
        synchronized(seen) { seen.add(value) }
    }

    private fun observedHistoriesSnapshot(key: SessionKey): LinkedHashSet<String> {
        val seen = observedHistories[key] ?: return LinkedHashSet()
        return synchronized(seen) { LinkedHashSet(seen) }
    }

    private fun advanceClearBoundary(key: SessionKey, nextHistory: String?) {
        val candidate = nextHistory?.takeIf(String::isNotBlank) ?: return
        clearBoundaries.computeIfPresent(key) { _, existing -> existing.advanceTo(candidate) }
    }

    private fun resetRealtimeForDirectionClearLocked(entry: Entry) {
        entry.replacing = null
        entry.pendingReplacementDelta = null
        entry.pendingReplacementDeltaEnded = false
        entry.pendingReplacementDeltaClearGeneration = entry.clearGeneration.get()
        entry.deltaWindow?.cancel()
        entry.deltaWindow = null
        entry.deltaDirty = false
        entry.realtime.reset()
    }

    private fun resetEntryForDirectionClearLocked(
        entry: Entry,
        history: String,
        resetRealtime: Boolean = true,
    ) {
        if (resetRealtime) resetRealtimeForDirectionClearLocked(entry) else entry.replacing = null
        entry.tailBranches = emptyList()
        entry.tailBranchesHistory = history
        entry.timelineEntries.clear()
        entry.turnDurationSeconds = null
        entry.durationAfterSeq = 0
        entry.lastUserId = null
        entry.durationItems = null
        entry.durations = emptyMap()
        entry.durationSeconds = emptyMap()
        entry.lastSeen = null
        entry.observedTranscript = null
        entry.eventError = null
        entry.restoredFromCache = false
        firstPageIn(entry)
        markAnchoredLocked(entry)
        entry.pageEpoch++
        entry.liveUpdatedAfterPage = false
        entry.seenHistory = history
        recordSeenHistoryLocked(entry, history)
    }

    override suspend fun confirmLatest(session: SessionKey) {
        val entry = existing(session) ?: return
        entry.ready.await()
        val (inflight, owns) = entry.lock.withLock {
            val current = entry.confirmingLatest
            if (current != null) current to false
            else CompletableDeferred<Unit>().also { entry.confirmingLatest = it } to true
        }
        if (!owns) {
            inflight.await()
            return
        }
        try {
            val anchored = entry.lock.withLock { entry.anchored }
            if (entry.continuity.asynchronous) {
                val applied = CompletableDeferred<Unit>()
                val startOp = synchronized(entry.operations) { entry.nextOperation }
                entry.lock.withLock { entry.reconciliations[applied] = startOp }
                try {
                    val queued = latestAsync(
                        entry,
                        initial = !anchored,
                        allowWatchOnNotLoaded = false,
                        silentOnError = anchored,
                    )
                    if (queued) withTimeoutOrNull(3_000) { applied.await() }
                } finally {
                    withContext(NonCancellable) {
                        entry.lock.withLock { entry.reconciliations.remove(applied) }
                    }
                }
            } else {
                latestPage(
                    entry,
                    initial = !anchored,
                    allowWatchOnNotLoaded = false,
                    silentOnError = anchored,
                )
            }
        } finally {
            withContext(NonCancellable) {
                entry.lock.withLock {
                    if (entry.confirmingLatest === inflight) entry.confirmingLatest = null
                }
                inflight.complete(Unit)
            }
        }
    }

    override suspend fun loadOlder(session: SessionKey) {
        val entry = existing(session) ?: return
        entry.ready.await()
        if (entry.continuity.asynchronous) { loadOlderAsync(entry); return }
        entry.requests.withLock {
            val (action, history, clearGen) = entry.lock.withLock {
                val action = entry.continuity.accept(Input.LoadOlder)!!.requests.firstOrNull()?.also {
                    entry.state.update { it.copy(loadingOlder = true, error = null) }
                }
                Triple(action, entry.reducer.history, entry.clearGeneration.get())
            }
            val fetch = action as? Action.FetchOlder ?: return
            try {
                val page = transport.items(session, listQuery(session, fetch.beforeSeq))
                var applied = false
                entry.lock.withLock {
                    val boundary = clearBoundaries[entry.key]
                    if (entry.clearGeneration.get() != clearGen ||
                        boundary?.rejectsHistory(page.history) == true ||
                        history != entry.reducer.history || page.history != null && history != null && page.history != history) {
                        entry.continuity.accept(Input.OlderFailed)
                    } else {
                        page.timelineEntries.forEach { entry.timelineEntries[it.id.raw] = it }
                        val older = boundary?.sanitizeOlder(page.history ?: history, page.items, page.hasMore)
                            ?: Input.Older(page.items, page.hasMore)
                        val result = acceptSyncLocked(entry, older)
                        applied = !result.rejected
                    }
                    publish(entry)
                }
                if (applied) persist(entry)
            } catch (cancelled: CancellationException) { throw cancelled }
            catch (error: Exception) {
                val missing = missingHistory(error) != null
                var appliedMissing = false
                entry.lock.withLock {
                    if (missing && entry.clearGeneration.get() == clearGen && history == entry.reducer.history) {
                        val result = acceptSyncLocked(entry, Input.Older(emptyList(), hasMore = false))
                        appliedMissing = !result.rejected
                        publish(entry)
                    }
                    entry.state.update { it.copy(error = DataText.of(Key.ChatHistoryFailed)) }
                }
                if (appliedMissing) persist(entry)
            }
            finally { withContext(NonCancellable) { entry.lock.withLock {
                entry.continuity.accept(Input.OlderFailed)
                entry.state.update { it.copy(loadingOlder = false) }
            } } }
        }
    }

    private suspend fun loadOlderAsync(entry: Entry) {
        entry.older.withLock {
            var generation: Long? = null
            var clearGen: Long? = null
            try {
                val stamp = fillStampAsync(entry)
                generation = stamp.generation
                clearGen = stamp.clearGeneration
                val history = stamp.history
                val action = awaitActionsAsync(
                    entry,
                    Input.LoadOlder,
                    generation,
                    expectedClearGeneration = clearGen,
                )?.singleOrNull() as? Action.FetchOlder ?: return@withLock
                entry.lock.withLock { entry.state.update { it.copy(loadingOlder = true, error = null) } }
                val page = transport.items(entry.key, listQuery(entry.key, action.beforeSeq))
                currentCoroutineContext().ensureActive()
                val boundary = clearBoundaries[entry.key]
                val stale = boundary?.rejectsHistory(page.history) == true ||
                    (page.history != null && history != null && page.history != history)
                if (!stale) {
                    val older = boundary?.sanitizeOlder(page.history ?: history, page.items, page.hasMore)
                        ?: Input.Older(page.items, page.hasMore)
                    awaitActionsAsync(
                        entry,
                        older,
                        generation,
                        pageMeta = PendingPageMeta(timelineEntries = page.timelineEntries),
                        expectedClearGeneration = clearGen,
                    )
                }
                entry.lock.withLock { publish(entry) }
                persist(entry)
            } catch (cancelled: CancellationException) { throw cancelled }
            catch (error: Exception) {
                if (missingHistory(error) != null && generation != null) {
                    awaitActionsAsync(
                        entry,
                        Input.Older(emptyList(), hasMore = false),
                        generation,
                        expectedClearGeneration = clearGen,
                    )
                    entry.lock.withLock { publish(entry) }
                    persist(entry)
                }
                entry.lock.withLock {
                    recordAsyncError(entry, DataText.of(Key.ChatHistoryFailed))
                    entry.state.update { it.copy(error = entry.eventError) }
                }
            }
            finally { withContext(NonCancellable) {
                acceptAsync(entry, Input.OlderFailed)
                entry.lock.withLock { entry.state.update { it.copy(loadingOlder = false) } }
            } }
        }
    }

    override suspend fun loadRange(session: SessionKey, fromSeq: Int, throughSeq: Int): List<Item> {
        require(fromSeq >= 0 && throughSeq >= fromSeq)
        val out = mutableListOf<Item>()
        var from = fromSeq
        repeat(20) {
            val page = transport.items(session, ItemsQuery(fromSeq = from, throughSeq = throughSeq))
            out += page.items
            val last = page.items.lastOrNull()?.seq
            if (!page.more || last == null || last >= throughSeq) return out.distinctBy { it.id }
            val next = last + 1
            if (next <= from) return out.distinctBy { it.id }
            from = next
        }
        return out.distinctBy { it.id }
    }

    override suspend fun handoffRangePage(session: SessionKey, fromSeq: Int, throughSeq: Int, history: String?): ItemsResponse =
        transport.items(session, ItemsQuery(fromSeq = fromSeq, throughSeq = throughSeq, history = history))

    override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int): List<Item> {
        require(fromSeq >= 0 && toSeq >= fromSeq)
        val entry = existing(session) ?: return emptyList()
        entry.ready.await()
        if (entry.continuity.asynchronous) return expandFoldAsync(entry, fromSeq, toSeq)
        return entry.requests.withLock {
            val fold = entry.lock.withLock { entry.reducer.items.firstOrNull {
                it.kind == "fold" && it.seq == fromSeq && it.fold?.throughSeq == toSeq
            } } ?: return@withLock emptyList()
            val (history, clearGen) = entry.lock.withLock { entry.reducer.history to entry.clearGeneration.get() }
            var actions = entry.lock.withLock { entry.continuity.accept(Input.OpenFold(fold.id))!!.requests }
            val work = mutableListOf<Item>()
            try {
                while (actions.isNotEmpty()) {
                    val action = actions.single() as Action.FetchRange
                    val page = transport.items(session, ItemsQuery(fromSeq = action.fromSeq, throughSeq = action.throughSeq))
                    check(page.items.none { it.kind == "fold" } &&
                        if (page.more) page.items.lastOrNull()?.seq?.let { it >= action.fromSeq && it < action.throughSeq } == true
                        else work.isNotEmpty() || page.items.isNotEmpty())
                    actions = entry.lock.withLock {
                        check(entry.clearGeneration.get() == clearGen)
                        check(history == entry.reducer.history)
                        check(page.history == null || history == null || page.history == history)
                        work += page.items
                        acceptSyncLocked(entry, Input.Range(page.items, page.more)).requests
                    }
                }
                entry.lock.withLock { publish(entry) }
                persist(entry)
                work.distinctBy { it.id }
            } finally { withContext(NonCancellable) { entry.lock.withLock { entry.continuity.accept(Input.RangeFailed()) } } }
        }
    }

    private suspend fun expandFoldAsync(entry: Entry, fromSeq: Int, toSeq: Int): List<Item> {
        val fold = entry.lock.withLock { entry.reducer.items.firstOrNull {
            it.kind == "fold" && it.seq == fromSeq && it.fold?.throughSeq == toSeq
        } } ?: return emptyList()
        if (!synchronized(entry.activeFolds) { entry.activeFolds.add(fold.id) }) return emptyList()
        // Downloaded items by id, latest page wins: a changed fold's refetch replaces its discarded first page.
        val work = LinkedHashMap<String, Item>()
        try {
            val stamp = fillStampAsync(entry)
            val generation = stamp.generation
            val history = stamp.history
            val clearGen = stamp.clearGeneration
            var actions = awaitActionsAsync(entry, Input.OpenFold(fold.id), generation, expectedClearGeneration = clearGen)
                ?: return emptyList()
            while (actions.isNotEmpty()) {
                val action = actions.single() as Action.FetchRange
                val page = transport.items(entry.key, ItemsQuery(fromSeq = action.fromSeq, throughSeq = action.throughSeq))
                currentCoroutineContext().ensureActive()
                check(page.items.none { it.kind == "fold" } &&
                    if (page.more) page.items.lastOrNull()?.seq?.let { it >= action.fromSeq && it < action.throughSeq } == true
                    else work.isNotEmpty() || page.items.isNotEmpty())
                entry.lock.withLock {
                    check(history == entry.reducer.history)
                    check(page.history == null || history == null || page.history == history)
                }
                page.items.forEach { work[it.id] = it }
                // A changed fold can request another page even when HTTP more=false. Only the applied Ack ends it.
                val next = awaitActionsAsync(
                    entry,
                    Input.Range(page.items, page.more, fold.id),
                    generation,
                    expectedClearGeneration = clearGen,
                ) ?: return emptyList()
                val nextRange = next.singleOrNull() as? Action.FetchRange
                val restarted = nextRange != null && (!page.more || page.items.lastOrNull()?.seq?.let { nextRange.fromSeq != it + 1 } != false)
                if (restarted) work.clear()
                actions = next
            }
            // Like the synchronous path, return what was downloaded even if a push removed the fold meanwhile.
            entry.lock.withLock { publish(entry) }
            persist(entry)
            return work.values.toList()
        } finally { withContext(NonCancellable) {
            try { acceptAsync(entry, Input.RangeFailed(fold.id)) }
            finally { synchronized(entry.activeFolds) { entry.activeFolds.remove(fold.id) } }
        } }
    }

    override suspend fun loadImage(session: SessionKey, itemId: String): ByteArray {
        val entry = existing(session)
        val canonical = entry?.lock?.withLock { entry.realtime.canonicalId(itemId) } ?: itemId
        return images.get("${session.path}:$canonical") { transport.image(session, canonical) }
    }
    override suspend fun loadVisualization(session: SessionKey, itemId: String): String {
        val entry = existing(session)
        val canonical = entry?.lock?.withLock { entry.realtime.canonicalId(itemId) } ?: itemId
        return images.get("${session.path}:$canonical/visualization") { transport.visualization(session, canonical).encodeToByteArray() }
            .decodeToString()
    }
    override suspend fun fullText(session: SessionKey, itemId: String): String {
        val entry = existing(session)
        val canonical = entry?.lock?.withLock { entry.realtime.canonicalId(itemId) } ?: itemId
        return transport.fullItem(session, canonical).text.orEmpty()
    }

    override suspend fun branch(session: SessionKey, branchId: String): ConversationBranch =
        transport.branch(session, branchId)

    override suspend fun markSeen(session: SessionKey, itemId: String) {
        val entry = existing(session) ?: return
        entry.lock.withLock {
            if (!entry.state.value.verified || !foreground.value || connection.state.value != ConnectionState.Online) return
            val canonical = entry.realtime.canonicalId(itemId)
            val item = entry.reducer.items.firstOrNull { it.id == canonical } ?: return
            val last = entry.lastSeen
            if (last != null && compareValuesBy(item, last, { it.seq }, { part(it) }) <= 0) return
            val prior = entry.state.value
            entry.lastSeen = item
            entry.state.update { it.copy(lastSeenMessageId = entry.realtime.displayId(item.id)) }
            try {
                if (seen != null) seen.invoke(session)
                else check(connection.send(envelope("seen", session))) { "Read receipt was not sent" }
            } catch (failure: Exception) {
                entry.lastSeen = last
                entry.state.value = prior
                throw failure
            }
        }
    }

    private fun applyClearBoundaryToCache(
        key: SessionKey,
        loaded: CachedChat,
        boundary: DirectionClearBoundary?,
    ): CachedChat {
        if (boundary == null) return loaded
        val loadedHistory = loaded.history
        if (loadedHistory.isNullOrBlank() || boundary.rejectsHistory(loadedHistory)) {
            return CachedChat(items = emptyList(), history = boundary.history, covered = boundary.clearFloorSeq, hasMore = false)
        }
        if (loadedHistory != boundary.history) {
            // Non-retired successor segment (e.g. normal model/runtime switch after clear): keep it and advance the boundary.
            advanceClearBoundary(key, loadedHistory)
            return loaded
        }
        return boundary.sanitize(loaded)
    }

    private fun entry(key: SessionKey): Entry = synchronized(entries) {
        entries.getOrPut(key) {
            if (entries.size >= 64) {
                val victim = entries.values.firstOrNull { it.references == 0 && it.clearPinCount == 0 }
                    ?: error("Too many active chat sessions")
                entries.remove(victim.key)
                victim.ready.complete(Unit)
                victim.scope.cancel()
            }
            Entry(key, CoroutineScope(scope.coroutineContext + SupervisorJob(scope.coroutineContext[Job]))).also { entry ->
                entry.continuity = continuityFactory(key.path) { result -> entry.patches.trySend(result) }
                if (entry.continuity.asynchronous) entry.scope.launch { consumeAsync(entry) }
                entry.scope.coroutineContext[Job]?.invokeOnCompletion { entry.continuity.close() }
                entry.scope.launch {
                try {
                    val loaded = cache.load(key)
                    if (entry.continuity.asynchronous) {
                        val cached = applyClearBoundaryToCache(key, loaded, clearBoundaries[key])
                        acceptAsync(entry, Input.Restore(ContinuityAdapter.State(cached.items, cached.history, cached.covered, cached.hasMore)))
                        entry.lock.withLock {
                            recordSeenHistoryLocked(entry, loaded.history)
                            recordSeenHistoryLocked(entry, cached.history)
                            entry.restoredFromCache = cached.items.isNotEmpty()
                            publish(entry, verified = false)
                        }
                    } else entry.lock.withLock {
                        val cached = applyClearBoundaryToCache(key, loaded, clearBoundaries[key])
                        acceptSyncLocked(entry, Input.Restore(ContinuityAdapter.State(cached.items, cached.history, cached.covered, cached.hasMore)))
                        recordSeenHistoryLocked(entry, loaded.history)
                        recordSeenHistoryLocked(entry, cached.history)
                        entry.restoredFromCache = entry.reducer.items.isNotEmpty()
                        publish(entry, verified = false)
                    }
                } catch (cancelled: CancellationException) { throw cancelled }
                catch (failure: Throwable) {
                    // The latest page can recover an unavailable or corrupt disk cache.
                    logger.log(Level.WARNING, "Chat cache restore failed; clearing session cache", failure)
                    clearCacheQuietly(key)
                }
                finally { entry.ready.complete(Unit) }
            } }
        }
    }

    private fun existing(key: SessionKey): Entry? = synchronized(entries) { entries[key] }

    private fun retainedEntries(): List<Entry> = synchronized(entries) { entries.values.toList() }

    /** Called holding [entries]: stops a closed chat's live updates. */
    private fun release(entry: Entry) {
        entry.lingering = false
        entry.release = null
        entry.opening?.cancel()
        entry.timer?.cancel()
        entry.notLoadedWait?.cancel() // the next open reads again, and waits again if it has to
        entry.autoRetryJob?.cancel()
        entry.autoRetryJob = null
        entry.autoRetryPending = false
        entry.autoRetryDeferred = false
        entry.subscribed = false
        connection.send(envelope("unsubscribe", entry.key))
        entry.scope.launch { entry.lock.withLock { if (trimUnobserved(entry)) publish(entry) } }
        trimIdleEntries()
    }

    /**
     * Called holding [Entry.lock]: drops all but the newest [unobservedItems] of a chat no page observes, whether it
     * lingers, waits for a sent message's transcript or stays idle for warm navigation. True when it dropped some; the
     * caller publishes, so the snapshot no longer holds them either.
     */
    private fun trimUnobserved(entry: Entry): Boolean =
        synchronized(entries) { entry.references == 0 } && entry.continuity.trimOlder(unobservedItems)

    /** Metadata and unread counts come from the session list; closed chats need no message-body prefetch. */
    private fun trimIdleEntries() = synchronized(entries) {
        val idle = entries.values.filter { it.references == 0 && !it.lingering && !it.awaited && it.clearPinCount == 0 }.sortedBy { it.closedAt }
        idle.dropLast(4).forEach { victim ->
            entries.remove(victim.key)
            victim.ready.complete(Unit)
            victim.scope.cancel()
        }
    }

    private suspend fun update(key: SessionKey, change: (Entry) -> Unit) {
        val entry = existing(key) ?: return
        entry.ready.await()
        entry.lock.withLock { change(entry); publish(entry) }
    }

    /**
     * Called holding [Entry.lock] after a streamed chunk was applied. The first chunk of a burst publishes at once; chunks
     * that arrive while the window is open only mark it dirty, and its end publishes the latest state once. The window
     * repeats while chunks keep arriving and closes after a quiet window, so a later chunk publishes at once again.
     */
    private fun scheduleDeltaPublish(entry: Entry) {
        val clearGen = entry.clearGeneration.get()
        entry.deltaDirty = true
        if (entry.deltaWindow?.isActive == true) return
        entry.deltaDirty = false
        publish(entry)
        entry.deltaWindow = entry.scope.launch {
            while (true) {
                delay(deltaPublishWindowMillis)
                val quiet = entry.lock.withLock {
                    if (entry.clearGeneration.get() != clearGen) return@withLock true
                    if (!entry.deltaDirty) { entry.deltaWindow = null; true }
                    else { entry.deltaDirty = false; publish(entry); false }
                }
                if (quiet) return@launch
            }
        }
    }

    private fun requestSync(key: SessionKey) {
        if (connection.state.value != ConnectionState.Online) return
        val entry = synchronized(entries) {
            entries[key]?.takeIf { it.references > 0 || it.lingering || it.awaited } ?: return
        }
        entry.scope.launch {
            entry.ready.await()
            val actions = if (entry.continuity.asynchronous) {
                entry.lock.withLock { entry.followupCoverage = null; entry.followupPages = 0 }
                acceptAsync(entry, Input.HubChanged)?.requests.orEmpty()
            } else entry.lock.withLock { entry.continuity.accept(Input.HubChanged)!!.requests }
            dispatch(entry, actions)
        }
    }

    private fun needsReplacementFetch(requests: List<Action>): Boolean =
        requests.any { it is Action.FetchLatest || it is Action.FetchAfter }

    /**
     * Called holding [Entry.lock] after a continuity transition.
     *
     * When a history change resets or truncates an already populated transcript while a replacement
     * fetch (`FetchLatest` or `FetchAfter`) is still pending, keep the last committed snapshot on
     * screen until the replacement completes (matching web `useTranscript.ts` `replacing`). The held
     * snapshot keeps its own `canonicalItemIds` (#23181), so display IDs and canonical lookups stay
     * paired with the rows actually on screen.
     *
     * [released] ends the hold outright: an authoritative reload, or a degraded fallback page that
     * carries the new history's rows, replaces what is shown.
     */
    private fun updateReplacing(
        entry: Entry,
        previousHistory: String?,
        state: ContinuityAdapter.State,
        requests: List<Action>,
        released: Boolean,
        contentApplied: Boolean,
        gap: Gap,
        follow: Boolean = false,
        zeroOriginComplete: Boolean = false,
    ) {
        if (released) {
            entry.replacing = null
            return
        }
        val historyChanged = previousHistory != null && state.history != null && state.history != previousHistory
        val pending = needsReplacementFetch(requests)
        if (historyChanged && pending) {
            if (entry.replacing == null && entry.state.value.items.isNotEmpty()) {
                entry.replacing = entry.state.value
                entry.deltaWindow?.cancel()
                entry.deltaWindow = null
                entry.deltaDirty = false
            }
            return
        }
        if (entry.replacing != null) {
            val overtaken = state.items.any { it.seq > state.covered }
            val complete = contentApplied && !pending && !follow && !overtaken && gap == Gap.None &&
                (state.covered > 0 || zeroOriginComplete)
            if (complete) entry.replacing = null
        }
    }

    private fun recoverStateForClearBoundary(
        before: ContinuityAdapter.State,
        boundary: DirectionClearBoundary,
    ): ContinuityAdapter.State =
        if (!before.history.isNullOrBlank() && !boundary.rejectsHistory(before.history)) {
            boundary.sanitize(before)
        } else {
            ContinuityAdapter.State(
                items = emptyList(),
                history = boundary.history,
                covered = boundary.clearFloorSeq,
                hasMore = false,
                loadedOnce = true,
            )
        }

    /** Holding [Entry.lock]: applies one synchronous continuity input and enforces the active clear boundary in memory. */
    private suspend fun acceptSyncLocked(entry: Entry, input: Input): ContinuityAdapter.Applied {
        val before = entry.reducer
        val initialBoundary = clearBoundaries[entry.key]
        val incomingHistory = inputHistory(input)?.takeIf(String::isNotBlank)
        if (initialBoundary != null && initialBoundary.rejectsHistory(incomingHistory)) {
            val recovered = recoverStateForClearBoundary(before, initialBoundary)
            if (recovered != before) entry.continuity.accept(Input.Restore(recovered))
            return ContinuityAdapter.Applied(entry.key.path, entry.reducer, rejected = true)
        }
        val result = entry.continuity.accept(input)!!
        val currentBoundary = clearBoundaries[entry.key] ?: return result
        if (currentBoundary.rejectsHistory(entry.reducer.history)) {
            val recovered = recoverStateForClearBoundary(before, currentBoundary)
            entry.continuity.accept(Input.Restore(recovered))
            return ContinuityAdapter.Applied(entry.key.path, entry.reducer, rejected = true)
        }
        val sanitized = currentBoundary.sanitize(entry.reducer)
        if (sanitized != entry.reducer) {
            entry.continuity.accept(Input.Restore(sanitized))
            return result.copy(state = entry.reducer)
        }
        return result
    }

    private suspend fun pushSynchronous(
        entry: Entry,
        input: Input.Push,
        fallback: Boolean = false,
    ): List<Action> = pushSynchronous(entry, input, fallback, expectedClearGeneration = null)

    private suspend fun pushSynchronous(
        entry: Entry,
        input: Input.Push,
        fallback: Boolean,
        expectedClearGeneration: Long?,
    ): List<Action> = entry.lock.withLock {
        if (isStaleForClearBoundary(entry, input, expectedClearGeneration)) return@withLock emptyList()
        val previousHistory = entry.reducer.history
        recordSeenHistoryLocked(entry, previousHistory)
        val result = acceptSyncLocked(entry, input)
        if (result.rejected) return@withLock emptyList()
        recordSeenHistoryLocked(entry, result.state.history)
        advanceClearBoundary(entry.key, result.state.history)
        val isAuthoritativeBacklog = input.batch.backlog && !fallback
        if (isAuthoritativeBacklog) {
            markAnchoredLocked(entry)
            entry.eventError = null
            entry.pageEpoch++
            entry.liveUpdatedAfterPage = false
        } else if (input.batch.backlog && fallback) {
            entry.partial = true
        } else {
            if (!fallback && input.batch.items.isNotEmpty()) entry.liveUpdatedAfterPage = true
            if (entry.anchored && entry.pageError == null) entry.eventError = null
        }
        firstPageIn(entry)
        updateReplacing(entry, previousHistory, result.state, result.requests, released = fallback && input.batch.items.isNotEmpty(),
            contentApplied = !fallback, gap = result.gap,
            zeroOriginComplete = input.batch.fromSeq == 0 && !input.batch.moreAfter)
        publish(entry, verified = !fallback && result.verified && (isAuthoritativeBacklog || entry.state.value.verified))
        result.requests
    }

    private suspend fun consumeAsync(entry: Entry) {
        for (result in entry.patches) {
            if (result.diagnosticOnly) continue
            var persistable = true
            var rejectedByClear = false
            val continueFill = entry.lock.withLock {
                val boundary = clearBoundaries[entry.key]
                if (boundary?.rejectsHistory(result.state.history) == true) {
                    rejectedByClear = true
                    synchronized(entry.operations) {
                        result.operations.forEach { op ->
                            entry.pendingPageMeta.remove(op.id)
                            entry.pendingBacklogFallbacks.remove(op.id)
                            entry.pendingLivePushItems.remove(op.id)
                            entry.pendingUnanchoredIncremental.remove(op.id)
                        }
                    }
                    persistable = false
                    return@withLock false
                }
                val sanitizedState = boundary?.sanitize(result.state) ?: result.state
                val previousHistory = entry.appliedContinuity.history
                recordSeenHistoryLocked(entry, previousHistory)
                entry.appliedContinuity = sanitizedState
                recordSeenHistoryLocked(entry, sanitizedState.history)
                advanceClearBoundary(entry.key, sanitizedState.history)
                var hasAuthoritativeBacklog = false
                var hasAuthoritativeReload = false
                var hasNonFallbackAfter = false
                var hasNonFallbackAfterItems = false
                var hasLivePushItems = false
                var hasMoreAfterPage = false
                var hasFallbackPage = false
                var timelineEntriesChanged = false
                var timelineUpdates: MutableList<PendingPageMeta>? = null
                val unanchoredOpIds = mutableSetOf<Long>()
                synchronized(entry.operations) {
                    result.operations.forEach { op ->
                        entry.pendingPageMeta.remove(op.id)?.let { meta ->
                            if (meta.fallback) {
                                hasFallbackPage = true
                            } else {
                                if (meta.moreAfter) hasMoreAfterPage = true
                                if (meta.reloadOrLatest) hasAuthoritativeReload = true
                                else if (meta.after) {
                                    hasNonFallbackAfter = true
                                    if (meta.hasItems) hasNonFallbackAfterItems = true
                                }
                            }
                            if (meta.timelineEntries != null) {
                                (timelineUpdates ?: mutableListOf<PendingPageMeta>().also { timelineUpdates = it }).add(meta)
                            }
                        }
                        entry.pendingBacklogFallbacks.remove(op.id)?.let { fb ->
                            if (fb) hasFallbackPage = true else hasAuthoritativeBacklog = true
                        }
                        if (entry.pendingLivePushItems.remove(op.id)) {
                            hasLivePushItems = true
                        }
                        if (entry.pendingUnanchoredIncremental.remove(op.id)) {
                            unanchoredOpIds.add(op.id)
                        }
                    }
                }
                timelineUpdates?.forEach { meta ->
                    val entries = meta.timelineEntries ?: return@forEach
                    if (meta.replaceTimelineEntries) {
                        if (entry.timelineEntries.values.toList() != entries) timelineEntriesChanged = true
                        entry.timelineEntries.clear()
                        entries.forEach { entry.timelineEntries[it.id.raw] = it }
                    } else {
                        entries.forEach {
                            if (entry.timelineEntries.put(it.id.raw, it) != it) timelineEntriesChanged = true
                        }
                    }
                }
                // Lazy: an ordinary Ack settles nothing and must not walk the whole transcript (ContinuityWorkBudgetTest).
                val overtaken by lazy(LazyThreadSafetyMode.NONE) { sanitizedState.items.any { it.seq > sanitizedState.covered } }
                val hasFill = result.requests.any { it is Action.FetchAfter || it is Action.FetchLatest }
                val authoritativeAfter = (result.afterApplied || hasNonFallbackAfter) &&
                    !hasFallbackPage && !hasMoreAfterPage && !hasFill && !overtaken &&
                    result.gap == Gap.None && result.verified
                val authoritativeReload = hasAuthoritativeReload && !hasFallbackPage && !hasFill && !overtaken
                val hasAuthoritativePage = hasAuthoritativeBacklog || authoritativeAfter || authoritativeReload
                if (hasAuthoritativeReload || hasAuthoritativeBacklog) {
                    entry.pageEpoch++
                    entry.liveUpdatedAfterPage = false
                } else if (!hasFallbackPage && (hasLivePushItems || hasNonFallbackAfterItems)) {
                    entry.liveUpdatedAfterPage = true
                }
                if (hasAuthoritativePage) {
                    markAnchoredLocked(entry)
                    if (result.operations.any { it.content && it.id > entry.errorAfterOperation }) entry.eventError = null
                } else if (hasFallbackPage) {
                    entry.partial = true
                    persistable = false
                } else if (!entry.anchored) {
                    // Unanchored incremental pushes or intermediate multi-page catchUp pages never clear errors or persist.
                    persistable = false
                } else if (result.contentApplied && entry.pageError == null) {
                    if (result.operations.any { it.content && it.id > entry.errorAfterOperation }) entry.eventError = null
                }
                val hasNonUnanchoredContent = if (result.operations.isEmpty()) result.contentApplied && unanchoredOpIds.isEmpty()
                    else result.operations.any { it.content && it.id !in unanchoredOpIds }
                if (hasAuthoritativePage || hasFallbackPage || hasNonUnanchoredContent) firstPageIn(entry)
                val settled = result.afterApplied || result.reloadApplied
                val follow = settled && !hasFill && (overtaken || entry.continuity.behind) &&
                    entry.followupPages < 8 && (entry.followupCoverage == null || sanitizedState.covered > entry.followupCoverage!!)
                updateReplacing(entry, previousHistory, sanitizedState, result.requests,
                    released = result.reloadApplied || (hasFallbackPage && result.contentApplied && sanitizedState.items.isNotEmpty()),
                    contentApplied = result.contentApplied && !hasFallbackPage,
                    gap = result.gap, follow = follow,
                    zeroOriginComplete = result.afterApplied && result.verified)
                if (result.stateChanged || result.contentApplied || hasAuthoritativePage || hasFallbackPage || timelineEntriesChanged)
                    publish(entry, verified = entry.anchored && !entry.partial && result.verified && entry.eventError == null && entry.pageError == null)
                if (!settled) return@withLock false
                if (follow) { entry.followupPages++; entry.followupCoverage = sanitizedState.covered }
                if (result.verified && entry.eventError == null && !overtaken && !hasFill && entry.replacing == null) {
                    entry.followupPages = 0; entry.followupCoverage = null
                    val receipt = result.operations.filter { it.fillResponse }.maxOfOrNull { it.id }
                    if (receipt != null) entry.reconciliations.entries.removeAll { (ready, startedAfter) ->
                        (receipt > startedAfter).also { if (it) ready.complete(Unit) }
                    }
                }
                follow
            }
            if (rejectedByClear) {
                result.operations.forEach { operation ->
                    synchronized(entry.operations) { entry.operations[operation.id] }?.complete(emptyList())
                }
                markOperationsConsumed(entry, result.operations)
                continue
            }
            result.operations.forEach { operation ->
                synchronized(entry.operations) { entry.operations[operation.id] }?.complete(operation.requests)
            }
            markOperationsConsumed(entry, result.operations)
            // FetchRange (initial OpenFold, continuation and changed-fold Range) and FetchOlder are owned by
            // their awaitActionsAsync operations, never by generic catch-up dispatch.
            dispatch(entry, result.requests.filterNot { it is Action.FetchRange || it is Action.FetchOlder })
            if (continueFill) dispatch(entry, acceptAsync(entry, Input.ContinueFill)?.requests.orEmpty())
            if (persistable && result.stateChanged && entry.persistPending.compareAndSet(false, true)) entry.scope.launch { persist(entry) }
        }
    }

    private fun recordAsyncError(entry: Entry, error: String) {
        entry.eventError = error
        entry.errorAfterOperation = synchronized(entry.operations) { entry.nextOperation }
    }

    private suspend fun reconcileAsync(entry: Entry) {
        val completion = CompletableDeferred<Unit>()
        entry.lock.withLock {
            entry.reconciliations[completion] = synchronized(entry.operations) { entry.nextOperation }
            entry.followupCoverage = null; entry.followupPages = 0
            publish(entry, verified = false)
        }
        try {
            dispatch(entry, acceptAsync(entry, Input.Reconnect)?.requests.orEmpty())
            catchUpAsync(entry)
            completion.await()
        } finally { withContext(NonCancellable) {
            entry.lock.withLock { entry.reconciliations.remove(completion) }
        } }
    }

    private fun inputHistory(input: Input): String? = when (input) {
        is Input.Restore -> input.state.history
        is Input.Push -> input.batch.history
        is Input.Latest -> input.batch.history
        is Input.After -> input.batch.history
        is Input.Reload -> input.history
        else -> null
    }

    private fun isPreClearInputForBoundary(boundary: DirectionClearBoundary, input: Input): Boolean = when (input) {
        is Input.Push -> boundary.isPreClearForSameHistory(input.batch.history, input.batch.items, input.batch.toSeq)
        is Input.Latest -> boundary.isPreClearForSameHistory(input.batch.history, input.batch.items, input.batch.toSeq)
        is Input.After -> boundary.isPreClearForSameHistory(input.batch.history, input.batch.items, input.batch.toSeq)
        is Input.Reload -> boundary.isPreClearForSameHistory(input.history, input.items, input.toSeq)
        else -> false
    }

    private fun isStaleForClearBoundary(
        entry: Entry,
        input: Input,
        expectedClearGeneration: Long? = null,
    ): Boolean {
        val boundary = clearBoundaries[entry.key]
        val clearChanged = expectedClearGeneration != null && entry.clearGeneration.get() != expectedClearGeneration
        val history = inputHistory(input)?.takeIf(String::isNotBlank)
        if (history != null) {
            if (boundary?.rejectsHistory(history) == true) return true
            if (clearChanged && boundary != null && isPreClearInputForBoundary(boundary, input)) return true
            return false
        }
        return clearChanged
    }

    private fun applyTailBranchesLocked(
        entry: Entry,
        branches: List<TailBranch>,
        history: String?,
        expectedClearGeneration: Long,
    ): Boolean {
        if (entry.clearGeneration.get() != expectedClearGeneration ||
            clearBoundaries[entry.key]?.rejectsHistory(history) == true
        ) return false
        val changed = entry.tailBranches != branches
        entry.tailBranches = branches
        entry.tailBranchesHistory = history
        return changed
    }

    private suspend fun acceptAsync(
        entry: Entry,
        input: Input,
        operation: Long? = null,
        pageMeta: PendingPageMeta? = null,
        backlogFallback: Boolean? = null,
        livePushItems: Boolean = false,
        unanchoredIncremental: Boolean = false,
        expectedClearGeneration: Long? = null,
    ) = entry.inputs.withLock {
        if (isStaleForClearBoundary(entry, input, expectedClearGeneration)) return@withLock null
        acceptAsyncLocked(
            entry,
            input,
            operation,
            pageMeta = pageMeta,
            backlogFallback = backlogFallback,
            livePushItems = livePushItems,
            unanchoredIncremental = unanchoredIncremental,
        )
    }

    /** Holding inputs. Commit metadata only after queue success. */
    private suspend fun acceptAsyncLocked(
        entry: Entry,
        input: Input,
        operation: Long?,
        onAccepted: () -> Unit = {},
        pageMeta: PendingPageMeta? = null,
        backlogFallback: Boolean? = null,
        livePushItems: Boolean = false,
        unanchoredIncremental: Boolean = false,
    ): ContinuityAdapter.Applied? {
        val id = operation ?: synchronized(entry.operations) { ++entry.nextOperation }
        synchronized(entry.operations) {
            if (pageMeta != null) entry.pendingPageMeta[id] = pageMeta
            if (backlogFallback != null) entry.pendingBacklogFallbacks[id] = backlogFallback
            if (livePushItems) entry.pendingLivePushItems.add(id)
            if (unanchoredIncremental) entry.pendingUnanchoredIncremental.add(id)
        }
        val result = entry.continuity.accept(input, id)
        if (result != null) {
            synchronized(entry.operations) {
                entry.pendingPageMeta.remove(id)
                entry.pendingBacklogFallbacks.remove(id)
                entry.pendingLivePushItems.remove(id)
                entry.pendingUnanchoredIncremental.remove(id)
            }
        } else {
            synchronized(entry.operations) {
                if (id > entry.lastSubmittedOperation) entry.lastSubmittedOperation = id
            }
        }
        onAccepted()
        val history = inputHistory(input)
        if (input is Input.Restore || history != null && history != entry.submittedHistory) {
            entry.historyGeneration++
            entry.submittedHistory = history
        }
        return result
    }

    private suspend fun awaitActionsAsync(
        entry: Entry,
        input: Input,
        generation: Long? = null,
        pageMeta: PendingPageMeta? = null,
        expectedClearGeneration: Long? = null,
    ): List<Action>? {
        val ready = CompletableDeferred<List<Action>>()
        val id = synchronized(entry.operations) { (++entry.nextOperation).also { entry.operations[it] = ready } }
        return try {
            withTimeoutOrNull(3_000) {
                var stale = false
                val result = entry.inputs.withLock {
                    if ((generation != null && generation != entry.historyGeneration) ||
                        isStaleForClearBoundary(entry, input, expectedClearGeneration)
                    ) {
                        stale = true
                        null
                    } else acceptAsyncLocked(entry, input, id, pageMeta = pageMeta)
                }
                if (stale) null else result?.requests ?: ready.await()
            }
        } finally {
            synchronized(entry.operations) { entry.operations.remove(id) }
        }
    }

    private fun dispatch(entry: Entry, actions: List<Action>) {
        actions.forEach { action -> when (action) {
            is Action.Subscribe -> synchronized(entries) {
                if (entry.references > 0 && !entry.subscribed) entry.subscribed = connection.send(buildJsonObject {
                    envelope("subscribe", entry.key).forEach { (key, value) -> put(key, value) }
                    put("lazy_images", true); put("fold_work", action.foldWork)
                    action.sinceSeq?.let { put("since_seq", it) }
                })
            }
            is Action.FetchAfter -> entry.scope.launch {
                // Match iOS: no settling delay on a real gap. `requests` and the in-flight gate collapse duplicates.
                // The continuity already opened this read (its gate is closed): run it rather than ask again.
                var first: List<Action>? = listOf(action)
                do {
                    catchUp(entry, first)
                    first = null
                } while (!entry.continuity.asynchronous && entry.lock.withLock { entry.continuity.behind })
            }
            is Action.FetchLatest -> entry.scope.launch { latest(entry) }
            is Action.FetchRange, is Action.FetchOlder -> if (!entry.continuity.asynchronous)
                error("Unexpected standalone continuity action: $action")
        } }
    }

    private data class FillStamp(val history: String?, val generation: Long, val clearGeneration: Long)
    private data class PageApplication(
        val accepted: Boolean,
        val actions: List<Action>?,
        val rejectedByClear: Boolean = false,
    )

    private suspend fun fillStampAsync(entry: Entry) = entry.inputs.withLock {
        FillStamp(entry.submittedHistory, entry.historyGeneration, entry.clearGeneration.get())
    }

    private suspend fun queuePageAsync(
        entry: Entry,
        stamp: FillStamp,
        page: ItemsResponse,
        input: Input,
        reloadOrLatest: Boolean,
        handedOff: () -> Unit,
    ): PageApplication = entry.inputs.withLock {
        if (isStaleForClearBoundary(entry, input, stamp.clearGeneration)) {
            return@withLock PageApplication(false, null, rejectedByClear = true)
        }
        val history = entry.submittedHistory
        if ((stamp.generation != entry.historyGeneration || stamp.history != history) && page.history != history)
            return@withLock PageApplication(false, null)
        val meta = PendingPageMeta(
            fallback = page.fallback,
            moreAfter = page.moreAfter,
            reloadOrLatest = reloadOrLatest,
            after = !reloadOrLatest,
            hasItems = page.items.isNotEmpty(),
            timelineEntries = if (reloadOrLatest) page.timelineEntries else null,
            replaceTimelineEntries = reloadOrLatest,
        )
        val result = acceptAsyncLocked(entry, input, null, handedOff, pageMeta = meta)
        PageApplication(true, result?.requests)
    }

    private suspend fun latest(
        entry: Entry,
        initial: Boolean = false,
        allowWatchOnNotLoaded: Boolean = initial,
    ) = latestPage(entry, initial = initial, allowWatchOnNotLoaded = allowWatchOnNotLoaded, silentOnError = false)

    /**
     * When cold-opening a session restored from disk cache, background fold grouping may differ between the cached
     * snapshot and the first network page (for example, legacy fold vs adopted timeline `fold_classes`, or a policy
     * updated while offline). In that case replace the whole window cleanly via [Input.Reload] once the first network
     * page arrives so two groupings are never merged, while keeping the cached snapshot visible until then.
     */
    private fun shouldReplaceRestoredCache(entry: Entry, page: ItemsResponse): Boolean {
        if (!entry.restoredFromCache) return false
        val policyFolds = when (val policy = backgroundFoldPolicy[entry.key]) {
            is persona.core.contracts.api.BackgroundFoldRequest.Timeline -> true
            is persona.core.contracts.api.BackgroundFoldRequest.Legacy -> policy.enabled
            null -> false
        }
        val cachedHasBackgroundFold = entry.reducer.items.any {
            it.kind == "fold" && it.fold?.scope == "background"
        }
        val pageHasTimelineOrBackgroundFold = page.timelineEntries.isNotEmpty() ||
            page.items.any { it.kind == "fold" && it.fold?.scope == "background" }
        return policyFolds || cachedHasBackgroundFold || pageHasTimelineOrBackgroundFold
    }

    private suspend fun latestPage(
        entry: Entry,
        initial: Boolean = false,
        allowWatchOnNotLoaded: Boolean = initial,
        silentOnError: Boolean = false,
    ) {
        if (entry.continuity.asynchronous) {
            latestAsync(entry, initial, allowWatchOnNotLoaded, silentOnError)
            return
        }
        entry.requests.withLock {
            try {
                val (history, clearGen) = entry.lock.withLock {
                    entry.reducer.history to entry.clearGeneration.get()
                }
                val page = transport.items(entry.key, listQuery(entry.key))
                var shouldPersist = false
                entry.lock.withLock {
                    if (clearBoundaries[entry.key]?.rejectsHistory(page.history) == true) return@withLock
                    if (page.fallback) {
                        if (entry.clearGeneration.get() != clearGen) return@withLock
                        if (history != entry.reducer.history && page.history != entry.reducer.history) {
                            dispatch(entry, listOf(Action.FetchLatest()))
                            return@withLock
                        }
                        applyTailBranchesLocked(entry, page.tailBranches, page.history, clearGen)
                        firstPageIn(entry)
                        // Degraded fallback page merges display items via Input.Older so covered & loadedOnce never
                        // advance, hasMore stays true whenever history start is unproven, pageError stays intact,
                        // cache is never persisted, and bounded auto-retry continues within its 3-attempt budget.
                        val effectiveHasMore = entry.reducer.hasMore != false || page.hasMore
                        val result = acceptSyncLocked(entry, Input.Older(page.items, hasMore = effectiveHasMore))
                        if (result.rejected) return@withLock
                        entry.partial = true
                        if (entry.reducer.items.isNotEmpty()) entry.replacing = null
                        if (entry.pageErrorKind != ItemsErrorKind.Unavailable) {
                            scheduleAutoRetryLocked(entry)
                        }
                        publish(entry, verified = false)
                    } else {
                        val replaceCache = initial && shouldReplaceRestoredCache(entry, page)
                        val input: Input = if (initial && !replaceCache) Input.Latest(Batch(page.items, page.history,
                            toSeq = page.toSeq, hasMore = page.hasMore, committedToSeq = page.committedToSeq))
                        else Input.Reload(page.items, page.history, page.toSeq, page.hasMore,
                            committedToSeq = page.committedToSeq)
                        if (isStaleForClearBoundary(entry, input, clearGen)) return@withLock
                        if (history != entry.reducer.history && page.history != entry.reducer.history) {
                            dispatch(entry, listOf(Action.FetchLatest()))
                            return@withLock
                        }
                        applyTailBranchesLocked(entry, page.tailBranches, page.history, clearGen)
                        firstPageIn(entry)
                        val previousHistory = entry.reducer.history
                        recordSeenHistoryLocked(entry, previousHistory)
                        val result = acceptSyncLocked(entry, input)
                        if (result.rejected) return@withLock
                        recordSeenHistoryLocked(entry, result.state.history)
                        advanceClearBoundary(entry.key, result.state.history)
                        val overtaken = result.state.items.any { it.seq > result.state.covered }
                        if (!overtaken && !entry.continuity.behind) {
                            markAnchoredLocked(entry)
                        }
                        entry.pageEpoch++
                        entry.liveUpdatedAfterPage = false
                        entry.timelineEntries.clear()
                        page.timelineEntries.forEach { entry.timelineEntries[it.id.raw] = it }
                        entry.eventError = null
                        shouldPersist = true
                        updateReplacing(entry, previousHistory, result.state, emptyList(), released = true,
                            contentApplied = true, gap = result.gap)
                        publish(entry, verified = !overtaken)
                        if (overtaken || entry.continuity.behind) dispatch(entry, entry.continuity.accept(Input.HubChanged)!!.requests)
                    }
                }
                if (shouldPersist) persist(entry)
            } catch (cancelled: CancellationException) { throw cancelled }
            catch (error: Exception) {
                if (!silentOnError) entry.lock.withLock {
                    if (allowWatchOnNotLoaded && notLoaded(error)) awaitWatch(entry)
                    else {
                        firstPageIn(entry)
                        recordTailFailureLocked(entry, error)
                    }
                }
            }
            finally { withContext(NonCancellable) { entry.lock.withLock { entry.continuity.accept(Input.FillFailed) } } }
        }
    }

    private suspend fun latestAsync(
        entry: Entry,
        initial: Boolean = false,
        allowWatchOnNotLoaded: Boolean = initial,
        silentOnError: Boolean = false,
    ): Boolean = entry.requests.withLock {
        var ownsTransfer = true
        var queued = false
        try {
            val stamp = fillStampAsync(entry)
            val page = transport.items(entry.key, listQuery(entry.key))
            currentCoroutineContext().ensureActive()
            if (clearBoundaries[entry.key]?.rejectsHistory(page.history) == true) return@withLock false
            if (page.fallback) {
                val effectiveHasMore = entry.lock.withLock { entry.reducer.hasMore != false || page.hasMore }
                acceptAsync(
                    entry,
                    Input.Older(page.items, hasMore = effectiveHasMore),
                    pageMeta = PendingPageMeta(fallback = true),
                    expectedClearGeneration = stamp.clearGeneration,
                )
                entry.lock.withLock {
                    if (entry.clearGeneration.get() != stamp.clearGeneration) return@withLock false
                    applyTailBranchesLocked(entry, page.tailBranches, page.history, stamp.clearGeneration)
                    entry.partial = true
                    firstPageIn(entry)
                    if (entry.pageErrorKind != ItemsErrorKind.Unavailable) {
                        scheduleAutoRetryLocked(entry)
                    }
                    publish(entry, verified = false)
                }
                return@withLock false
            }
            val replaceCache = initial && entry.lock.withLock { shouldReplaceRestoredCache(entry, page) }
            val input = if (initial && !replaceCache) Input.Latest(Batch(page.items, page.history, toSeq = page.toSeq,
                hasMore = page.hasMore, committedToSeq = page.committedToSeq))
                else Input.Reload(page.items, page.history, page.toSeq, page.hasMore, committedToSeq = page.committedToSeq)
            val result = queuePageAsync(entry, stamp, page, input, reloadOrLatest = true) { ownsTransfer = false }
            if (result.rejectedByClear) {
                return@withLock false
            } else if (!result.accepted) {
                dispatch(entry, listOf(Action.FetchLatest()))
                ownsTransfer = false // Ownership moved to the replacement transfer.
            } else {
                queued = true
                entry.lock.withLock {
                    if (applyTailBranchesLocked(entry, page.tailBranches, page.history, stamp.clearGeneration)) {
                        publish(entry)
                    }
                }
                if (result.actions != null) {
                    dispatch(entry, result.actions)
                    persist(entry)
                }
            }
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (error: Exception) {
            if (!silentOnError) entry.lock.withLock {
                if (allowWatchOnNotLoaded && notLoaded(error)) awaitWatch(entry)
                else {
                    firstPageIn(entry)
                    recordTailFailureLocked(entry, error, async = true)
                }
            }
        } finally { withContext(NonCancellable) {
            if (ownsTransfer) acceptAsync(entry, Input.FillFailed)
        } }
        queued
    }

    /**
     * The open's first read was refused as not_loaded: the agent's engine let it go, and its runtime reads it only while
     * its chat is watched (Paseo, docs/integrations/paseo.md "Content", #8132). The subscribe that follows this read loads
     * it, and the hub's backlog brings the page a second or three later. Until then the chat keeps its loading state, not
     * the refusal (#8321): any items event ends the wait, the hub's error for the chat says why it can't, and after
     * [NOT_LOADED_WAIT_MILLIS] with neither the chat says it could not sync. Called holding [Entry.lock].
     */
    private fun awaitWatch(entry: Entry) {
        entry.firstPagePending = true
        entry.eventError = null // a wait of an earlier open that ran out
        entry.notLoadedWait?.cancel()
        entry.notLoadedWait = entry.scope.launch {
            delay(NOT_LOADED_WAIT_MILLIS)
            entry.lock.withLock {
                if (!entry.firstPagePending) return@withLock
                entry.firstPagePending = false
                if (entry.continuity.asynchronous) recordAsyncError(entry, DataText.of(Key.ChatSyncFailed))
                else entry.eventError = DataText.of(Key.ChatSyncFailed)
                publish(entry, verified = false)
            }
        }
        publish(entry, verified = false)
    }

    /** Something came from the hub for the chat (a page, items, its error): no first page pends. Holding [Entry.lock]. */
    private fun firstPageIn(entry: Entry) {
        entry.firstPagePending = false
        entry.notLoadedWait?.cancel()
        entry.notLoadedWait = null
    }

    private fun notLoaded(error: Throwable) = hubCodedFailure(error)?.code == NOT_LOADED

    /** A history read the node answered as gone: terminal for paging, with the hub's own sentence for the chat. */
    private fun missingHistory(error: Throwable): String? {
        val coded = hubCodedFailure(error) ?: return null
        if (coded.status != 404 || coded.code != NOT_FOUND) return null
        return (coded as? Throwable)?.message?.takeIf { it.isNotBlank() } ?: DataText.of(Key.ChatSyncFailed)
    }

    /** Holding [Entry.lock]: clears tail failure state and cancels any armed auto-retry once an authoritative page commits. */
    private fun markAnchoredLocked(entry: Entry) {
        entry.anchored = true
        entry.partial = false
        entry.pageError = null
        entry.pageErrorKind = null
        entry.autoRetryJob?.cancel()
        entry.autoRetryJob = null
        entry.autoRetryPending = false
        entry.autoRetryDeferred = false
        entry.autoRetryAttempts = 0
    }

    /** Holding [Entry.lock]: records a `/items` tail-load failure and arms bounded short-backoff auto-retry if retryable. */
    private fun recordTailFailureLocked(entry: Entry, error: Throwable, async: Boolean = false) {
        val classification = classifyItemsError(error)
        val missing = missingHistory(error)
        val legacyError = missing ?: DataText.of(Key.ChatSyncFailed)
        if (async) recordAsyncError(entry, legacyError) else entry.eventError = missing
        if (entry.reducer.items.isEmpty() || !entry.anchored) {
            entry.pageError = classification.message
            entry.pageErrorKind = classification.kind
            if (classification.retryable) {
                scheduleAutoRetryLocked(entry)
            } else {
                entry.autoRetryJob?.cancel()
                entry.autoRetryJob = null
                entry.autoRetryPending = false
                entry.autoRetryDeferred = false
            }
        }
        publish(entry, verified = false)
        // Preserve legacy `error` string for existing callers when `eventError` is null on non-404 errors.
        if (entry.state.value.error == null) {
            entry.state.update { it.copy(loading = false, error = legacyError, verified = false) }
        }
    }

    /** Holding [Entry.lock]: true when the session still needs bounded recovery retries. */
    private fun needsAutoRetryLocked(entry: Entry): Boolean =
        !entry.anchored && (entry.pageError != null || entry.partial) && entry.pageErrorKind != ItemsErrorKind.Unavailable

    /** Holding [Entry.lock]: arms the next bounded backoff timer (`2s -> 5s -> 10s`, max 3 attempts) when visible & online. */
    private fun scheduleAutoRetryLocked(entry: Entry) {
        if (entry.autoRetryAttempts >= itemsAutoRetryDelaysMillis.size) {
            entry.autoRetryJob?.cancel()
            entry.autoRetryJob = null
            entry.autoRetryPending = false
            entry.autoRetryDeferred = false
            return
        }
        val active = synchronized(entries) { entry.references > 0 }
        if (!active || !needsAutoRetryLocked(entry)) {
            entry.autoRetryJob?.cancel()
            entry.autoRetryJob = null
            entry.autoRetryPending = false
            entry.autoRetryDeferred = false
            return
        }
        if (!foreground.value || connection.state.value != ConnectionState.Online) {
            entry.autoRetryJob?.cancel()
            entry.autoRetryJob = null
            entry.autoRetryPending = false
            entry.autoRetryDeferred = true
            return
        }
        if (entry.autoRetryJob?.isActive == true) return
        val delayMs = itemsAutoRetryDelaysMillis[entry.autoRetryAttempts]
        entry.autoRetryDeferred = false
        entry.autoRetryPending = true
        entry.autoRetryJob = entry.scope.launch {
            delay(delayMs)
            runAutoRetry(entry)
        }
    }

    /** Holding [Entry.lock]: pauses an armed retry timer while offline or backgrounded. */
    private fun pauseAutoRetryLocked(entry: Entry) {
        if (entry.autoRetryJob?.isActive == true || entry.autoRetryPending) {
            entry.autoRetryJob?.cancel()
            entry.autoRetryJob = null
            entry.autoRetryPending = false
            if (needsAutoRetryLocked(entry)) {
                entry.autoRetryDeferred = true
            }
        }
    }

    /** Holding [Entry.lock]: resumes a deferred auto-retry once back online and in the foreground. */
    private fun resumeAutoRetryLocked(entry: Entry) {
        if (!entry.autoRetryDeferred) return
        if (needsAutoRetryLocked(entry)) {
            scheduleAutoRetryLocked(entry)
            publish(entry)
        } else {
            entry.autoRetryDeferred = false
        }
    }

    private suspend fun runAutoRetry(entry: Entry) {
        val shouldRun = entry.lock.withLock {
            entry.autoRetryJob = null
            val active = synchronized(entries) { entry.references > 0 }
            if (!active || !needsAutoRetryLocked(entry) || entry.retrying ||
                entry.autoRetryAttempts >= itemsAutoRetryDelaysMillis.size
            ) {
                entry.autoRetryPending = false
                entry.autoRetryDeferred = false
                publish(entry)
                return@withLock false
            }
            if (!foreground.value || connection.state.value != ConnectionState.Online) {
                entry.autoRetryPending = false
                entry.autoRetryDeferred = true
                publish(entry)
                return@withLock false
            }
            entry.autoRetryAttempts++
            entry.autoRetryPending = false
            entry.retrying = true
            publish(entry)
            true
        }
        if (!shouldRun) return
        try {
            latest(entry, initial = !entry.anchored, allowWatchOnNotLoaded = false)
        } finally {
            withContext(NonCancellable) {
                entry.lock.withLock {
                    entry.retrying = false
                    publish(entry)
                }
            }
        }
    }

    /** [first]: a read the continuity already issued; without it, [ContinuityAdapter.Input.ContinueFill] opens one. */
    private suspend fun catchUp(entry: Entry, first: List<Action>? = null) {
        if (entry.continuity.asynchronous) { catchUpAsync(entry, first); return }
        entry.requests.withLock {
            var actions = first ?: entry.lock.withLock { entry.continuity.accept(Input.ContinueFill)!!.requests }
            try {
                while (actions.isNotEmpty()) {
                    actions = when (val action = actions.single()) {
                        is Action.FetchAfter -> {
                            val (history, clearGen) = entry.lock.withLock {
                                entry.reducer.history to entry.clearGeneration.get()
                            }
                            val page = transport.items(entry.key, ItemsQuery(afterSeq = action.afterSeq))
                            entry.lock.withLock {
                                if (clearBoundaries[entry.key]?.rejectsHistory(page.history) == true) return@withLock emptyList()
                                if (page.fallback) {
                                    if (entry.clearGeneration.get() != clearGen) return@withLock emptyList()
                                    if (history != entry.reducer.history && page.history != entry.reducer.history) {
                                        return@withLock listOf(Action.FetchLatest())
                                    }
                                    if (page.tailBranches.isNotEmpty() || (page.history != null && page.history != entry.tailBranchesHistory)) {
                                        applyTailBranchesLocked(entry, page.tailBranches, page.history, clearGen)
                                    }
                                    firstPageIn(entry)
                                    val effectiveHasMore = entry.reducer.hasMore != false || page.hasMore
                                    val result = acceptSyncLocked(entry, Input.Older(page.items, hasMore = effectiveHasMore))
                                    if (result.rejected) return@withLock emptyList()
                                    entry.partial = true
                                    if (entry.reducer.items.isNotEmpty()) entry.replacing = null
                                    if (entry.pageErrorKind != ItemsErrorKind.Unavailable) scheduleAutoRetryLocked(entry)
                                    publish(entry, verified = false)
                                    emptyList()
                                } else {
                                    val input = Input.After(Batch(page.items, page.history,
                                        page.fromSeq, page.toSeq, moreAfter = page.moreAfter, committedToSeq = page.committedToSeq))
                                    if (isStaleForClearBoundary(entry, input, clearGen)) return@withLock emptyList()
                                    if (history != entry.reducer.history && page.history != entry.reducer.history) {
                                        return@withLock listOf(Action.FetchLatest())
                                    }
                                    if (page.tailBranches.isNotEmpty() || (page.history != null && page.history != entry.tailBranchesHistory)) {
                                        applyTailBranchesLocked(entry, page.tailBranches, page.history, clearGen)
                                    }
                                    firstPageIn(entry)
                                    val previousHistory = entry.reducer.history
                                    recordSeenHistoryLocked(entry, previousHistory)
                                    val result = acceptSyncLocked(entry, input)
                                    if (result.rejected) return@withLock emptyList()
                                    recordSeenHistoryLocked(entry, result.state.history)
                                    advanceClearBoundary(entry.key, result.state.history)
                                    if (page.items.isNotEmpty()) entry.liveUpdatedAfterPage = true
                                    val overtaken = result.state.items.any { it.seq > result.state.covered }
                                    val caughtUp = !page.moreAfter && result.gap == Gap.None && !overtaken && result.requests.isEmpty()
                                    if (caughtUp) {
                                        markAnchoredLocked(entry)
                                        entry.eventError = null
                                    }
                                    val nextRequests = if (result.requests.isEmpty() && overtaken)
                                        entry.continuity.accept(Input.ContinueFill)!!.requests else result.requests
                                    updateReplacing(entry, previousHistory, result.state, nextRequests, released = false,
                                        contentApplied = true, gap = result.gap,
                                        zeroOriginComplete = page.fromSeq == 0 && !page.moreAfter)
                                    publish(entry, verified = caughtUp && result.verified)
                                    nextRequests
                                }
                            }
                        }
                        is Action.FetchLatest -> {
                            val (history, clearGen) = entry.lock.withLock {
                                entry.reducer.history to entry.clearGeneration.get()
                            }
                            val page = transport.items(entry.key, listQuery(entry.key))
                            entry.lock.withLock {
                                if (clearBoundaries[entry.key]?.rejectsHistory(page.history) == true) return@withLock emptyList()
                                if (page.fallback) {
                                    if (entry.clearGeneration.get() != clearGen) return@withLock emptyList()
                                    if (history != entry.reducer.history && page.history != entry.reducer.history) {
                                        return@withLock listOf(Action.FetchLatest())
                                    }
                                    applyTailBranchesLocked(entry, page.tailBranches, page.history, clearGen)
                                    firstPageIn(entry)
                                    val effectiveHasMore = entry.reducer.hasMore != false || page.hasMore
                                    val result = acceptSyncLocked(entry, Input.Older(page.items, hasMore = effectiveHasMore))
                                    if (result.rejected) return@withLock emptyList()
                                    entry.partial = true
                                    if (entry.reducer.items.isNotEmpty()) entry.replacing = null
                                    if (entry.pageErrorKind != ItemsErrorKind.Unavailable) scheduleAutoRetryLocked(entry)
                                    publish(entry, verified = false)
                                    emptyList()
                                } else {
                                    val input = Input.Reload(page.items, page.history, page.toSeq,
                                        page.hasMore, committedToSeq = page.committedToSeq)
                                    if (isStaleForClearBoundary(entry, input, clearGen)) return@withLock emptyList()
                                    if (history != entry.reducer.history && page.history != entry.reducer.history) {
                                        return@withLock listOf(Action.FetchLatest())
                                    }
                                    applyTailBranchesLocked(entry, page.tailBranches, page.history, clearGen)
                                    firstPageIn(entry)
                                    val previousHistory = entry.reducer.history
                                    recordSeenHistoryLocked(entry, previousHistory)
                                    val result = acceptSyncLocked(entry, input)
                                    if (result.rejected) return@withLock emptyList()
                                    recordSeenHistoryLocked(entry, result.state.history)
                                    advanceClearBoundary(entry.key, result.state.history)
                                    val overtaken = result.state.items.any { it.seq > result.state.covered }
                                    val settledTail = !overtaken && !entry.continuity.behind
                                    if (settledTail) {
                                        markAnchoredLocked(entry)
                                        entry.eventError = null
                                    }
                                    entry.pageEpoch++
                                    entry.liveUpdatedAfterPage = false
                                    entry.timelineEntries.clear()
                                    page.timelineEntries.forEach { entry.timelineEntries[it.id.raw] = it }
                                    updateReplacing(entry, previousHistory, result.state, emptyList(), released = true,
                                        contentApplied = true, gap = result.gap)
                                    publish(entry, verified = settledTail)
                                    if (overtaken || entry.continuity.behind) entry.continuity.accept(Input.ContinueFill)!!.requests else emptyList()
                                }
                            }
                        }
                        else -> error("Unexpected catch-up action: $action")
                    }
                }
                if (entry.lock.withLock { entry.anchored && !entry.partial }) persist(entry)
            } catch (cancelled: CancellationException) { throw cancelled }
            catch (error: Exception) { entry.lock.withLock {
                // While the open waits for the watch (awaitWatch), a catch-up its runtime refuses alike says nothing new.
                if (entry.notLoadedWait?.isActive != true || !notLoaded(error)) {
                    recordTailFailureLocked(entry, error)
                }
            } }
            finally { withContext(NonCancellable) { entry.lock.withLock { entry.continuity.accept(Input.FillFailed) } } }
        }
    }

    private suspend fun catchUpAsync(entry: Entry, first: List<Action>? = null) = entry.requests.withLock {
        var ownsTransfer = first?.isNotEmpty() == true
        try {
            var actions = first ?: acceptAsync(entry, Input.ContinueFill)?.requests.orEmpty()
            while (actions.isNotEmpty()) {
                ownsTransfer = true
                val action = actions.single()
                val stamp = fillStampAsync(entry)
                val page = when (action) {
                    is Action.FetchAfter -> transport.items(entry.key, ItemsQuery(afterSeq = action.afterSeq))
                    is Action.FetchLatest -> transport.items(entry.key, listQuery(entry.key))
                    else -> error("Unexpected catch-up action: $action")
                }
                currentCoroutineContext().ensureActive()
                if (clearBoundaries[entry.key]?.rejectsHistory(page.history) == true) break
                if (page.fallback) {
                    val effectiveHasMore = entry.lock.withLock { entry.reducer.hasMore != false || page.hasMore }
                    acceptAsync(
                        entry,
                        Input.Older(page.items, hasMore = effectiveHasMore),
                        pageMeta = PendingPageMeta(fallback = true),
                        expectedClearGeneration = stamp.clearGeneration,
                    )
                    entry.lock.withLock {
                        if (entry.clearGeneration.get() != stamp.clearGeneration) return@withLock
                        if (action is Action.FetchLatest || page.tailBranches.isNotEmpty() || (page.history != null && page.history != entry.tailBranchesHistory)) {
                            applyTailBranchesLocked(entry, page.tailBranches, page.history, stamp.clearGeneration)
                        }
                        entry.partial = true
                        firstPageIn(entry)
                        if (entry.pageErrorKind != ItemsErrorKind.Unavailable) scheduleAutoRetryLocked(entry)
                        publish(entry, verified = false)
                    }
                    break
                }
                val input = when (action) {
                    is Action.FetchAfter -> Input.After(Batch(page.items, page.history, page.fromSeq, page.toSeq,
                        moreAfter = page.moreAfter, committedToSeq = page.committedToSeq))
                    else -> Input.Reload(page.items, page.history, page.toSeq, page.hasMore, committedToSeq = page.committedToSeq)
                }
                val result = queuePageAsync(entry, stamp, page, input, reloadOrLatest = action is Action.FetchLatest) { ownsTransfer = false }
                if (result.rejectedByClear) break
                if (!result.accepted) { actions = listOf(Action.FetchLatest()); continue }
                entry.lock.withLock {
                    if ((action is Action.FetchLatest || page.tailBranches.isNotEmpty() || (page.history != null && page.history != entry.tailBranchesHistory)) &&
                        applyTailBranchesLocked(entry, page.tailBranches, page.history, stamp.clearGeneration)
                    ) {
                        publish(entry)
                    }
                }
                // A queued response belongs to the applied callback, including any subsequent transport.
                actions = result.actions ?: break
            }
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (error: Exception) { entry.lock.withLock {
            if (entry.notLoadedWait?.isActive != true || !notLoaded(error)) {
                recordTailFailureLocked(entry, error, async = true)
            }
        } } finally { withContext(NonCancellable) {
            if (ownsTransfer) acceptAsync(entry, Input.FillFailed)
        } }
    }

    private suspend fun persist(entry: Entry) = entry.saving.withLock {
        // From here an event's change may be missing from the snapshot below, so the next event starts another save.
        entry.persistPending.set(false)
        val snapshot = entry.lock.withLock {
            // A held replacement keeps the previous history on screen; its intermediate empty state is never saved.
            if (entry.replacing != null) return@withLock null
            // Every page, catch-up and push of a chat saves through here: one nobody observes stops growing.
            if (trimUnobserved(entry)) publish(entry)
            val raw = entry.reducer.cacheSnapshot()
            val activeBoundary = clearBoundaries[entry.key]
            if (activeBoundary?.rejectsHistory(raw.history) == true) return@withLock null
            activeBoundary?.sanitize(raw) ?: raw
        } ?: return@withLock
        try {
            cache.save(entry.key, snapshot)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: Throwable) {
            logger.log(Level.WARNING, "Chat cache save failed", failure)
        }
    }

    private suspend fun clearCacheQuietly(session: SessionKey) = withContext(NonCancellable) {
        try {
            cache.clear(session)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Throwable) {
            // Best-effort cleanup; the hub remains authoritative.
        }
    }

    private fun publish(entry: Entry, verified: Boolean = entry.state.value.verified) {
        (sessions as? HubSessionsRepository)?.verifiedLists?.value?.let { authority ->
            entry.currentSessions = authority.sessions[entry.key.machineId]
            entry.machineOnline = authority.machines?.firstOrNull { it.id == entry.key.machineId }?.online
        }
        val held = entry.replacing
        val metadata = entry.currentSessions?.firstOrNull { it.key == entry.key }
            ?: sessions.sessions.value.firstOrNull { it.key == entry.key }
        val previous = metadata ?: entry.previousSession
        if (metadata != null) entry.previousSession = metadata
        val machineOnline = entry.machineOnline.takeIf { connection.state.value == ConnectionState.Online }
        // Ended and replaced stay latched while lists are unknown; a verified list that drops the session and later
        // lists it again (resume reuses the id, #4986) undoes them, a confirmed close included.
        var relisted = false
        entry.currentSessions?.takeIf { machineOnline == true }?.let { current ->
            val listed = current.firstOrNull { it.key == entry.key }
            if (listed == null || listed.status == "offline") entry.listedGone = true
            else if (entry.listedGone) {
                entry.listedGone = false
                entry.closeConfirmed = false
                relisted = true
            }
        }
        if (held != null) {
            val runtime = previous?.let {
                SessionRuntimeState.map(it, entry.currentSessions, machineOnline,
                    closeConfirmed = entry.closeConfirmed, stopRequested = entry.stopRequested,
                    recordedTurnDurationSeconds = held.turnDurationSeconds)
            } ?: SessionRuntimeState(turnDurationSeconds = held.turnDurationSeconds)
            if (runtime.ended || metadata?.status in listOf("idle", "done", "offline", "blocked")) entry.stopRequested = false
            entry.state.update {
                held.copy(
                    loading = false,
                    loadingOlder = it.loadingOlder,
                    error = entry.eventError,
                    verified = false,
                    ended = runtime.ended || (it.ended && !relisted),
                    replaced = runtime.replaced || (it.replaced && !relisted),
                    stopping = runtime.stopping,
                    pageError = entry.pageError,
                    pageErrorKind = entry.pageErrorKind,
                    retrying = entry.retrying,
                    autoRetryPending = entry.autoRetryPending,
                )
            }
            return
        }
        if (entry.seenHistory != entry.reducer.history) {
            recordSeenHistoryLocked(entry, entry.seenHistory)
            recordSeenHistoryLocked(entry, entry.reducer.history)
            advanceClearBoundary(entry.key, entry.reducer.history)
            if (entry.seenHistory != null) {
                entry.realtime.reset()
                entry.turnDurationSeconds = null
                entry.durationAfterSeq = 0
            }
            if (entry.tailBranchesHistory != entry.reducer.history) {
                entry.tailBranches = emptyList()
                entry.tailBranchesHistory = entry.reducer.history
            }
            entry.lastSeen = null
            entry.seenHistory = entry.reducer.history
        }
        val recorded = entry.reducer.items
        if (entry.pendingReplacementDelta != null || entry.pendingReplacementDeltaEnded) {
            val bufferedDelta = entry.pendingReplacementDelta
            val bufferedEnd = entry.pendingReplacementDeltaEnded
            val bufferedGen = entry.pendingReplacementDeltaClearGeneration
            entry.pendingReplacementDelta = null
            entry.pendingReplacementDeltaEnded = false
            val activeBoundary = clearBoundaries[entry.key]
            val allowed = bufferedGen == entry.clearGeneration.get() &&
                activeBoundary?.rejectsHistory(entry.reducer.history) != true
            if (allowed) {
                val minSeq = activeBoundary?.takeIf { it.history == entry.reducer.history }?.clearFloorSeq ?: 0
                if (bufferedDelta != null) entry.realtime.delta(bufferedDelta, recorded, minSeq)
                if (bufferedEnd) entry.realtime.finish()
            }
        }
        val userId = recorded.lastOrNull { it.startsRecordedTurn }?.id
        if (entry.lastUserId != userId) {
            if (entry.lastUserId != null) entry.turnDurationSeconds = null
            entry.lastUserId = userId
        }
        if (entry.durationItems !== recorded) {
            entry.durationItems = recorded
            entry.durations = recordedTurnDurations(recorded)
            entry.durationSeconds = entry.durations.mapValues { it.value.seconds }
        }
        val durations = entry.durations
        durations[userId]?.takeIf { it.seq > entry.durationAfterSeq }?.let { entry.turnDurationSeconds = it.seconds }
        val runtime = previous?.let {
            SessionRuntimeState.map(it, entry.currentSessions, machineOnline,
                closeConfirmed = entry.closeConfirmed, stopRequested = entry.stopRequested,
                recordedTurnDurationSeconds = entry.turnDurationSeconds)
        } ?: SessionRuntimeState(turnDurationSeconds = entry.turnDurationSeconds)
        if (runtime.ended || metadata?.status in listOf("idle", "done", "offline", "blocked")) entry.stopRequested = false
        val seenAt = parseTime(metadata?.seenAt)
        val lastSeen = entry.lastSeen?.id ?: recorded.lastOrNull {
            seenAt != null && parseTime(it.ts)?.let { time -> time <= seenAt } == true
        }?.id
        // Only the hub's fresh list counts (cleared while offline); a session missing from it is left alone. While it
        // still works the hub resends its live text, so the draft stays and is overwritten in place.
        if (entry.reconnected && entry.currentSessions?.firstOrNull { it.key == entry.key }?.status
                ?.let { it != "working" && it != "blocked" } == true) {
            entry.realtime.finish()
            entry.reconnected = false
        }
        val clearBoundary = clearBoundaries[entry.key]?.takeIf { it.history == entry.reducer.history }
        val minSeq = clearBoundary?.clearFloorSeq ?: 0
        val items = entry.realtime.structuralItems(recorded, minSeq)
        entry.realtime.publishLiveText(recorded)
        // Loading while the hub has not answered for the chat yet and nothing was restored from disk cache:
        // an unanchored incremental push or live draft arriving before the first page must not hide initial loading (#32010).
        val initialLoading = entry.firstPagePending && (items.isEmpty() || (!entry.anchored && !entry.restoredFromCache))
        entry.state.update { it.copy(items = items, loading = initialLoading,
            history = entry.reducer.history,
            clearFloorSeq = clearBoundary?.clearFloorSeq,
            clearFloorAt = clearBoundary?.clearFloorAt,
            streamingItemIds = entry.realtime.streamingItemIds(),
            liveText = entry.realtime.liveText(),
            canonicalItemIds = entry.realtime.canonicalItemIds(),
            hasOlder = entry.reducer.hasMore == true, olderBoundaryKnown = entry.reducer.hasMore != null,
            error = entry.eventError, verified = verified,
            lastSeenMessageId = lastSeen?.let(entry.realtime::displayId),
            ended = runtime.ended || (it.ended && !relisted), replaced = runtime.replaced || (it.replaced && !relisted),
            stopping = runtime.stopping, turnDurationSeconds = runtime.turnDurationSeconds,
            recordedTurnDurations = entry.durationSeconds,
            tailBranches = entry.tailBranches,
            pageError = entry.pageError,
            pageErrorKind = entry.pageErrorKind,
            anchored = entry.anchored,
            partial = entry.partial,
            retrying = entry.retrying,
            autoRetryPending = entry.autoRetryPending,
            pageEpoch = entry.pageEpoch,
            liveUpdatedAfterPage = entry.liveUpdatedAfterPage,
            timelineEntries = entry.timelineEntries.values.toList()) }
        // However the items came (an event, a page, a catch-up), a message sent from here that is in them is shown.
        val observed = recorded
        if (transcript != null && observed.isNotEmpty() && observed != entry.observedTranscript) {
            entry.observedTranscript = observed
            entry.scope.launch {
                try { transcript.invoke(entry.key, observed) }
                catch (cancelled: CancellationException) { throw cancelled }
                catch (_: Exception) { entry.observedTranscript = null }
            }
        }
    }

    private fun envelope(type: String, session: SessionKey) = buildJsonObject {
        put("type", type); put("machine_id", session.machineId); put("session_id", session.sessionId)
    }
    private fun part(item: Item) = item.id.substringAfterLast('#').toIntOrNull() ?: 0

    private data class DirectionClearPlan(
        val boundary: DirectionClearBoundary,
        val startedOnTarget: Boolean,
        val clearedState: ContinuityAdapter.State,
        val replayOnly: Boolean = false,
        val needsRefresh: Boolean = false,
        val skipPersist: Boolean = false,
    )

    private sealed interface PushPlan {
        data object Ignore : PushPlan
        data class Fallback(val input: Input.Older, val clearGeneration: Long) : PushPlan
        data class UnanchoredIncremental(val input: Input, val clearGeneration: Long) : PushPlan
        data class Normal(val input: Input.Push, val backlogFallback: Boolean?, val clearGeneration: Long) : PushPlan
    }

    companion object {
        /** The code of a read that would start the agent: one its engine let go, read only while watched (#8132). */
        private const val NOT_LOADED = "not_loaded"
        private const val NOT_FOUND = "not_found"
        /**
         * How long an open whose first read was refused as not_loaded waits for the watch ([awaitWatch]): the web's read
         * time (`READ_TIMEOUT_MS`), past the hub's own limits for a backlog (10 s for the watch, then 30 s for the read),
         * so the hub's error for the chat comes first.
         */
        internal const val NOT_LOADED_WAIT_MILLIS = 45_000L
        /** The items an unobserved chat keeps: as many as the hub's catch-up page (`server/internal/node/node.go`, `f.After`). */
        internal const val UNOBSERVED_ITEMS = 500
        /** Bounded short-backoff retry delays (`2s -> 5s -> 10s`, max 3 attempts) matching web `useTranscript.ts` (#22336). */
        internal val ITEMS_AUTO_RETRY_DELAYS_MS = longArrayOf(2_000L, 5_000L, 10_000L)
        private val logger: Logger = Logger.getLogger(HubChatRepository::class.java.name)

        private val NON_RETRYABLE_ITEM_CODES = setOf(
            "assistant_offline",
            "agent_stopped",
            "conversation_deleted",
            "not_found",
            "not_loaded",
            "session_not_found",
            "forbidden",
            "unauthorized",
            "pairing_expired",
            "incompatible",
            "tls_required",
        )

        private val NON_RETRYABLE_HUB_MESSAGES = setOf(
            "PairingExpired",
            "CertificateMismatch",
            "Incompatible",
            "HubMismatch",
            "TlsRequired",
        )

        internal data class ItemsErrorClassification(
            val kind: ItemsErrorKind,
            val retryable: Boolean,
            val message: String,
        )

        /** Classifies `/items` tail-load failures into Timeout / Failed (retryable) vs Unavailable (non-retryable). */
        internal fun classifyItemsError(error: Throwable): ItemsErrorClassification {
            val coded = hubCodedFailure(error)
            val status = coded?.status
            val code = coded?.code
            val causes = generateSequence(error) { it.cause }.take(16).toList()
            val codedMessage = (coded as? Throwable)?.message
            val isTimeout = status == 408 || status == 504 ||
                code in setOf("timeout", "request_timeout", "gateway_timeout") ||
                causes.any { it is java.net.SocketTimeoutException || it is TimeoutCancellationException } ||
                causes.any { it is java.io.InterruptedIOException && it.message?.contains("timeout", ignoreCase = true) == true } ||
                (coded != null && status == null && (error.message == "Timeout" || codedMessage == "Timeout"))
            if (isTimeout) {
                return ItemsErrorClassification(ItemsErrorKind.Timeout, retryable = true, message = DataText.of(Key.ApiTimeout))
            }
            val isNonRetryable = (code != null && code in NON_RETRYABLE_ITEM_CODES) ||
                (status != null && status in 400..499 && status != 408 && status != 429) ||
                causes.any { it is java.security.cert.CertificateException || it is javax.net.ssl.SSLPeerUnverifiedException } ||
                (coded != null && status == null && codedMessage in NON_RETRYABLE_HUB_MESSAGES)
            if (isNonRetryable) {
                val msg = codedMessage?.takeIf { it.isNotBlank() && !it.startsWith("HTTP ") && it !in NON_RETRYABLE_HUB_MESSAGES }
                    ?: DataText.of(Key.ChatSyncFailed)
                return ItemsErrorClassification(ItemsErrorKind.Unavailable, retryable = false, message = msg)
            }
            return ItemsErrorClassification(ItemsErrorKind.Failed, retryable = true, message = DataText.of(Key.ChatSyncFailed))
        }
    }
}
