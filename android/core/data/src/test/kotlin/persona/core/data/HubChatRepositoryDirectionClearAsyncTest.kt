package persona.core.data

import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Item
import persona.core.contracts.ItemsEvent
import persona.core.contracts.ItemsResponse
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.DirectionClearResponse
import persona.core.hub.HubError
import persona.core.hub.HubFailure

class HubChatRepositoryDirectionClearAsyncTest {
    private val key = SessionKey("mac-1", "dir-async")
    private val h0Items = listOf(Item("1#0", seq = 1, role = "user", kind = "text", text = "H0 message"))
    private val h1Items = listOf(Item("1#0", seq = 1, role = "user", kind = "text", text = "H1 question"), Item("2#0", seq = 2, role = "assistant", kind = "text", text = "H1 answer"))
    private val h2Item = Item("11#0", seq = 11, role = "user", kind = "text", text = "H2 new message")
    private val h3Items = listOf(Item("12#0", seq = 12, role = "user", kind = "text", text = "H3 prompt"), Item("13#0", seq = 13, role = "assistant", kind = "text", text = "H3 reply"))

    @Test
    fun asyncContinuityDropsDelayedPreClearPushAndFallbackWithoutResurrectingOldItems() = runBlocking {
        val job = SupervisorJob(); val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val cache = MutableItemsCache(); val connection = FakeConnection()
        val response = AtomicReference(ItemsResponse(items = h1Items, history = "logical:seg-1", fromSeq = 1, toSeq = 2, hasMore = false))
        val transport = FakeChatTransport().apply { fetch = { response.get() } }
        val reloadEntered = AtomicReference<CompletableDeferred<Unit>?>(null)
        val reloadGate = AtomicReference<CompletableDeferred<Unit>?>(null)
        val acceptedPushHistories = CopyOnWriteArrayList<String?>()
        val acceptedOlderCount = AtomicInteger(0)
        val repository = newRepo(scope, transport, connection, cache) { chat, onApplied ->
            GatedAsyncContinuityAdapter(chat, onApplied, scope, reloadEntered, reloadGate,
                acceptedPushHistories = acceptedPushHistories, acceptedOlderCount = acceptedOlderCount)
        }
        val snapshot = AtomicReference(ChatSnapshot())
        val observer = scope.launch { repository.observe(key).collect { snapshot.set(it) } }
        try {
            awaitUntil { snapshot.get().history == "logical:seg-1" && snapshot.get().items.size == 2 }

            // Hold entry.inputs inside Reload(H1) so delayed H1 push pauses between entry.lock pre-check and entry.inputs.
            val entered1 = CompletableDeferred<Unit>().also { reloadEntered.set(it) }
            val gate1 = CompletableDeferred<Unit>().also { reloadGate.set(it) }
            val reloadH1 = scope.launch { repository.retryLatest(key) }
            withTimeout(5_000) { entered1.await() }

            val delayedH1Push = scope.launch { connection.events.emit(backlogEvent("logical:seg-1", h1Items, fromSeq = 1, toSeq = 2)) }
            val clearToH2 = scope.launch { repository.applyDirectionClear(key, acceptedReceipt(3L, "logical:seg-2", 10)) }
            gate1.complete(Unit)
            withTimeout(5_000) { reloadH1.join(); delayedH1Push.join(); clearToH2.join() }

            assertFalse("Retired H1 push must be rejected inside entry.inputs.withLock", "logical:seg-1" in acceptedPushHistories)
            assertEquals("logical:seg-2", snapshot.get().history)
            assertTrue("Retired H1 items must never resurrect", snapshot.get().items.isEmpty())
            assertEquals(10, snapshot.get().clearFloorSeq)
            assertEquals(CachedChat(emptyList(), "logical:seg-2", 10, false), cache.snapshot(key))

            // Verify history-less fallback Input.Older paused before entry.inputs is rejected by clearGeneration.
            response.set(ItemsResponse(items = emptyList(), history = "logical:seg-2", fromSeq = 0, toSeq = 10, hasMore = false))
            val entered2 = CompletableDeferred<Unit>().also { reloadEntered.set(it) }
            val gate2 = CompletableDeferred<Unit>().also { reloadGate.set(it) }
            val reloadH2 = scope.launch { repository.retryLatest(key) }
            withTimeout(5_000) { entered2.await() }

            val delayedFallback = scope.launch {
                connection.events.emit(ItemsEvent(key.machineId, key.sessionId, h1Items, history = null, backlog = true, hasMore = false, fallback = true))
            }
            val clearToH3 = scope.launch { repository.applyDirectionClear(key, acceptedReceipt(4L, "logical:seg-3", 20)) }
            gate2.complete(Unit)
            withTimeout(5_000) { reloadH2.join(); delayedFallback.join(); clearToH3.join() }

            assertEquals("Pre-clear fallback Older must not enqueue after clearGeneration advances", 0, acceptedOlderCount.get())
            assertEquals("logical:seg-3", snapshot.get().history)
            assertTrue(snapshot.get().items.isEmpty())
            assertEquals(20, snapshot.get().clearFloorSeq)
            assertEquals(CachedChat(emptyList(), "logical:seg-3", 20, false), cache.snapshot(key))
        } finally { observer.cancelAndJoin(); job.cancelAndJoin() }
    }

    @Test
    fun queuedHistorylessOlderAfterClearNeverResurrectsOldItemsInH2() = runBlocking {
        val job = SupervisorJob(); val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val cache = MutableItemsCache(); val connection = FakeConnection()
        val response = AtomicReference(ItemsResponse(items = h1Items, history = "logical:seg-1", fromSeq = 1, toSeq = 2, hasMore = false))
        val transport = FakeChatTransport().apply { fetch = { response.get() } }
        val olderFrameQueued = AtomicReference<CompletableDeferred<Unit>?>(null)
        val olderFrameGate = AtomicReference<CompletableDeferred<Unit>?>(null)
        val rawEmittedFrames = CopyOnWriteArrayList<ContinuityAdapter.State>()
        val repository = newRepo(scope, transport, connection, cache) { chat, onApplied ->
            GatedAsyncContinuityAdapter(chat, onApplied, scope, olderFrameQueued = olderFrameQueued,
                olderFrameGate = olderFrameGate, rawEmittedFrames = rawEmittedFrames)
        }
        val snapshot = AtomicReference(ChatSnapshot()); val h2SawPreClearItem = AtomicBoolean(false)
        val observer = scope.launch {
            repository.observe(key).collect { snap ->
                snapshot.set(snap)
                if (snap.history == "logical:seg-2" && snap.items.any { it.seq <= 10 }) h2SawPreClearItem.set(true)
            }
        }
        try {
            awaitUntil { snapshot.get().history == "logical:seg-1" && snapshot.get().items.size == 2 }
            response.set(ItemsResponse(items = listOf(h2Item), history = "logical:seg-2", fromSeq = 11, toSeq = 11, hasMore = false))
            connection.events.emit(backlogEvent("logical:seg-2", listOf(h2Item), fromSeq = null, toSeq = 11))
            awaitUntil { snapshot.get().history == "logical:seg-2" && snapshot.get().items == listOf(h2Item) }

            // Enqueue a pre-clear history-less Older carrying H1 items and suspend its applied frame before consumeAsync.
            val queued = CompletableDeferred<Unit>().also { olderFrameQueued.set(it) }
            val releaseOlder = CompletableDeferred<Unit>().also { olderFrameGate.set(it) }
            connection.events.emit(ItemsEvent(key.machineId, key.sessionId, h1Items, history = null, backlog = true, hasMore = true, fallback = true))
            withTimeout(5_000) { queued.await() }

            val clearJob = scope.launch { repository.applyDirectionClear(key, acceptedReceipt(3L, "logical:seg-2", 10)) }
            releaseOlder.complete(Unit)
            withTimeout(5_000) { clearJob.join() }

            assertFalse("Pre-clear items must never resurrect in H2 snapshot", h2SawPreClearItem.get())
            assertEquals("logical:seg-2", snapshot.get().history)
            assertEquals(listOf("11#0"), snapshot.get().items.map { it.id })
            assertEquals(10, snapshot.get().clearFloorSeq)
            assertEquals(CachedChat(listOf(h2Item), "logical:seg-2", 11, false), cache.snapshot(key))

            // Follow-up operation on the underlying async adapter must no longer carry pre-clear seq<=10 items.
            rawEmittedFrames.clear()
            val h2Followup = Item("12#0", seq = 12, role = "assistant", kind = "text", text = "H2 reply")
            connection.events.emit(ItemsEvent(key.machineId, key.sessionId, listOf(h2Followup), history = "logical:seg-2", fromSeq = 11, toSeq = 12, backlog = false, hasMore = false))
            awaitUntil { snapshot.get().items.map { it.id } == listOf("11#0", "12#0") }
            assertTrue("Underlying async adapter must emit follow-up frame", rawEmittedFrames.isNotEmpty())
            assertTrue("Underlying async adapter must be purged of pre-clear items", rawEmittedFrames.all { st -> st.items.none { it.seq <= 10 } })
            assertEquals(listOf("11#0", "12#0"), rawEmittedFrames.last().items.map { it.id })
            assertFalse(h2SawPreClearItem.get())
        } finally { observer.cancelAndJoin(); job.cancelAndJoin() }
    }

    @Test
    fun cacheRestorePreservesLegitimateSuccessorHistoryAfterClearAndEviction() = runBlocking {
        val job = SupervisorJob(); val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val cache = MutableItemsCache(); val connection = FakeConnection(); var failFetches = false
        val response = AtomicReference(ItemsResponse(items = h0Items, history = "logical:seg-0", fromSeq = 1, toSeq = 1, hasMore = false))
        val transport = FakeChatTransport().apply {
            fetch = { if (failFetches) throw HubFailure(HubError.Server, "offline 503", status = 503, retryable = true); response.get() }
        }
        val repository = newRepo(scope, transport, connection, cache)
        val snapshot = AtomicReference(ChatSnapshot())
        val firstObserver = scope.launch { repository.observe(key).collect { snapshot.set(it) } }
        try {
            awaitUntil { snapshot.get().history == "logical:seg-0" }
            response.set(ItemsResponse(items = h1Items, history = "logical:seg-1", fromSeq = 1, toSeq = 2, hasMore = false))
            connection.events.emit(backlogEvent("logical:seg-1", h1Items, fromSeq = null, toSeq = 2))
            awaitUntil { snapshot.get().history == "logical:seg-1" }

            repository.applyDirectionClear(key, acceptedReceipt(3L, "logical:seg-2", 10))
            assertEquals("logical:seg-2", snapshot.get().history)
            assertTrue(snapshot.get().items.isEmpty())

            // Legitimate successor segment H3 arrives and persists to disk cache.
            response.set(ItemsResponse(items = h3Items, history = "logical:seg-3", fromSeq = 12, toSeq = 13, hasMore = false))
            connection.events.emit(backlogEvent("logical:seg-3", h3Items, fromSeq = null, toSeq = 13))
            awaitUntil { snapshot.get().history == "logical:seg-3" && cache.snapshot(key).history == "logical:seg-3" }
            assertEquals(h3Items, cache.snapshot(key).items)

            // Unsubscribe and evict [key] via trimIdleEntries() (keeps 4 idle entries).
            firstObserver.cancelAndJoin()
            evictViaDummyOpens(scope, repository, "evict")

            // Reopen while network refresh fails: H3 cache must be kept and earlier retired H1/H0 pushes still blocked.
            failFetches = true
            val reopened = AtomicReference(ChatSnapshot())
            val secondObserver = scope.launch { repository.observe(key).collect { reopened.set(it) } }
            try {
                awaitUntil { reopened.get().history == "logical:seg-3" && reopened.get().items.size == 2 }
                connection.events.emit(backlogEvent("logical:seg-1", h1Items, fromSeq = null, toSeq = 2))
                connection.events.emit(backlogEvent("logical:seg-0", h0Items, fromSeq = null, toSeq = 1))
                delay(20)
                assertEquals("logical:seg-3", reopened.get().history)
                assertEquals(h3Items.map { it.id }, reopened.get().items.map { it.id })
            } finally { secondObserver.cancelAndJoin() }
        } finally { firstObserver.cancelAndJoin(); job.cancelAndJoin() }
    }

    @Test
    fun cacheRestoreAdvancesStaleH2BoundaryWhenDiskHoldsLegitimateH3() = runBlocking {
        val job = SupervisorJob(); val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val cache = MutableItemsCache().apply { set(key, CachedChat(h1Items, "logical:seg-1", 2, false)) }
        val connection = FakeConnection()
        val transport = FakeChatTransport().apply {
            fetch = { throw HubFailure(HubError.Server, "offline 503", status = 503, retryable = true) }
        }
        val repository = newRepo(scope, transport, connection, cache)
        try {
            repository.applyDirectionClear(key, acceptedReceipt(3L, "logical:seg-2", 10))
            cache.set(key, CachedChat(h3Items, "logical:seg-3", 13, false))
            evictViaDummyOpens(scope, repository, "stale-evict")

            val reopened = AtomicReference(ChatSnapshot())
            val observer = scope.launch { repository.observe(key).collect { reopened.set(it) } }
            try {
                awaitUntil { reopened.get().history == "logical:seg-3" && reopened.get().items.size == 2 }
                connection.events.emit(backlogEvent("logical:seg-2", h1Items, fromSeq = null, toSeq = 2))
                connection.events.emit(backlogEvent("logical:seg-1", h1Items, fromSeq = null, toSeq = 2))
                delay(20)
                assertEquals("logical:seg-3", reopened.get().history)
                assertEquals(h3Items.map { it.id }, reopened.get().items.map { it.id })
            } finally { observer.cancelAndJoin() }
        } finally { job.cancelAndJoin() }
    }

    private fun newRepo(
        scope: CoroutineScope, transport: FakeChatTransport, connection: FakeConnection, cache: ChatItemsCache,
        continuityFactory: (String, (ContinuityAdapter.Applied) -> Unit) -> ContinuityAdapter = { chat, _ -> KotlinContinuityAdapter(chat) },
    ) = HubChatRepository(transport = transport, connection = connection, cache = cache, sessions = FakeSessions(),
        scope = scope, continuityFactory = continuityFactory)

    private suspend fun awaitUntil(predicate: () -> Boolean) = withTimeout(5_000) { while (!predicate()) delay(1) }

    private suspend fun evictViaDummyOpens(scope: CoroutineScope, repository: HubChatRepository, prefix: String) {
        repeat(5) { idx ->
            val obs = scope.launch { repository.observe(SessionKey("mac-1", "$prefix-$idx")).collect {} }
            delay(5); obs.cancelAndJoin()
        }
    }

    private fun acceptedReceipt(epoch: Long, history: String, clearFloorSeq: Int) = DirectionClearResponse(
        operationId = "op-$epoch", epoch = epoch, phase = DirectionClearResponse.PHASE_ACCEPTED,
        history = history, clearFloorSeq = clearFloorSeq, clearFloorAt = "2026-12-29T06:00:00Z",
    )

    private fun backlogEvent(history: String, items: List<Item>, fromSeq: Int?, toSeq: Int) = ItemsEvent(
        machineId = key.machineId, sessionId = key.sessionId, items = items,
        history = history, fromSeq = fromSeq, toSeq = toSeq, backlog = true, hasMore = false,
    )

    private class MutableItemsCache : ChatItemsCache {
        private val store = ConcurrentHashMap<SessionKey, CachedChat>()
        fun set(session: SessionKey, snapshot: CachedChat) { store[session] = snapshot }
        fun snapshot(session: SessionKey): CachedChat = store[session] ?: CachedChat()
        override suspend fun load(session: SessionKey): CachedChat = store[session] ?: CachedChat()
        override suspend fun save(session: SessionKey, snapshot: CachedChat) { store[session] = snapshot }
    }

    private class GatedAsyncContinuityAdapter(
        chat: String,
        private val onApplied: (ContinuityAdapter.Applied) -> Unit,
        private val frameScope: CoroutineScope,
        private val reloadEntered: AtomicReference<CompletableDeferred<Unit>?> = AtomicReference(null),
        private val reloadGate: AtomicReference<CompletableDeferred<Unit>?> = AtomicReference(null),
        private val olderFrameQueued: AtomicReference<CompletableDeferred<Unit>?> = AtomicReference(null),
        private val olderFrameGate: AtomicReference<CompletableDeferred<Unit>?> = AtomicReference(null),
        private val acceptedPushHistories: CopyOnWriteArrayList<String?> = CopyOnWriteArrayList(),
        private val acceptedOlderCount: AtomicInteger = AtomicInteger(0),
        private val rawEmittedFrames: CopyOnWriteArrayList<ContinuityAdapter.State> = CopyOnWriteArrayList(),
    ) : ContinuityAdapter {
        private val delegate = KotlinContinuityAdapter(chat)
        override val state get() = delegate.state
        override val behind get() = delegate.behind
        override val asynchronous get() = true

        override suspend fun accept(input: ContinuityAdapter.Input, operation: Long?): ContinuityAdapter.Applied? {
            if (input is ContinuityAdapter.Input.Reload) {
                reloadEntered.getAndSet(null)?.complete(Unit); reloadGate.getAndSet(null)?.await()
            }
            if (input is ContinuityAdapter.Input.Push) acceptedPushHistories += input.batch.history
            if (input is ContinuityAdapter.Input.Older) acceptedOlderCount.incrementAndGet()
            val applied = delegate.accept(input, operation)
            val op = operation?.let { ContinuityAdapter.Operation(it, applied.requests, input.isContent, input.isFillResponse) }
            val frame = applied.copy(
                operations = listOfNotNull(op),
                reloadApplied = input is ContinuityAdapter.Input.Reload || input is ContinuityAdapter.Input.Latest,
                afterApplied = input is ContinuityAdapter.Input.After,
                contentApplied = input.isContent, stateChanged = true,
            )
            rawEmittedFrames += frame.state
            val gate = if (input is ContinuityAdapter.Input.Older) olderFrameGate.getAndSet(null) else null
            if (gate != null) {
                olderFrameQueued.getAndSet(null)?.complete(Unit)
                frameScope.launch { gate.await(); onApplied(frame) }
            } else onApplied(frame)
            return null
        }
    }
}
