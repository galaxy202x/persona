package persona.core.data

import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CopyOnWriteArrayList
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
    private val h1Items = listOf(
        Item("1#0", seq = 1, role = "user", kind = "text", text = "H1 question"),
        Item("2#0", seq = 2, role = "assistant", kind = "text", text = "H1 answer"),
    )
    private val h3Items = listOf(
        Item("1#0", seq = 1, role = "user", kind = "text", text = "H3 prompt"),
        Item("2#0", seq = 2, role = "assistant", kind = "text", text = "H3 reply"),
    )

    @Test
    fun asyncContinuityDropsDelayedPreClearPushAndFallbackWithoutResurrectingOldItems() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val cache = MutableItemsCache()
        val connection = FakeConnection()
        val response = AtomicReference(ItemsResponse(items = h1Items, history = "logical:seg-1", fromSeq = 1, toSeq = 2, hasMore = false))
        val transport = FakeChatTransport().apply { fetch = { response.get() } }
        val reloadEntered = AtomicReference<CompletableDeferred<Unit>?>(null)
        val reloadGate = AtomicReference<CompletableDeferred<Unit>?>(null)
        val acceptedPushHistories = CopyOnWriteArrayList<String?>()
        val acceptedOlderCount = AtomicInteger(0)
        val repository = HubChatRepository(
            transport = transport, connection = connection, cache = cache, sessions = FakeSessions(), scope = scope,
            continuityFactory = { chat, onApplied ->
                GatedAsyncContinuityAdapter(chat, onApplied, reloadEntered, reloadGate, acceptedPushHistories, acceptedOlderCount)
            },
        )
        val snapshot = AtomicReference(ChatSnapshot())
        val observer = scope.launch { repository.observe(key).collect { snapshot.set(it) } }
        try {
            withTimeout(5_000) { while (snapshot.get().history != "logical:seg-1" || snapshot.get().items.size != 2) delay(1) }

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
    fun cacheRestorePreservesLegitimateSuccessorHistoryAfterClearAndEviction() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val cache = MutableItemsCache()
        val connection = FakeConnection()
        var failFetches = false
        val transport = FakeChatTransport().apply {
            fetch = {
                if (failFetches) throw HubFailure(HubError.Server, "offline 503", status = 503, retryable = true)
                ItemsResponse(items = h0Items, history = "logical:seg-0", fromSeq = 1, toSeq = 1, hasMore = false)
            }
        }
        val repository = HubChatRepository(
            transport = transport, connection = connection, cache = cache, sessions = FakeSessions(), scope = scope,
            continuityFactory = { chat, _ -> KotlinContinuityAdapter(chat) },
        )
        val snapshot = AtomicReference(ChatSnapshot())
        val firstObserver = scope.launch { repository.observe(key).collect { snapshot.set(it) } }
        try {
            withTimeout(5_000) { while (snapshot.get().history != "logical:seg-0") delay(1) }
            connection.events.emit(backlogEvent("logical:seg-1", h1Items, fromSeq = 1, toSeq = 2))
            withTimeout(5_000) { while (snapshot.get().history != "logical:seg-1") delay(1) }

            repository.applyDirectionClear(key, acceptedReceipt(3L, "logical:seg-2", 10))
            assertEquals("logical:seg-2", snapshot.get().history)
            assertTrue(snapshot.get().items.isEmpty())

            // Legitimate successor segment H3 arrives and persists to disk cache.
            connection.events.emit(backlogEvent("logical:seg-3", h3Items, fromSeq = 1, toSeq = 2))
            withTimeout(5_000) { while (snapshot.get().history != "logical:seg-3" || cache.snapshot(key).history != "logical:seg-3") delay(1) }
            assertEquals(h3Items, cache.snapshot(key).items)

            // Unsubscribe and evict [key] via trimIdleEntries() (keeps 4 idle entries).
            firstObserver.cancelAndJoin()
            evictViaDummyOpens(scope, repository, "evict")

            // Reopen while network refresh fails: H3 cache must be kept and earlier retired H1/H0 pushes still blocked.
            failFetches = true
            val reopened = AtomicReference(ChatSnapshot())
            val secondObserver = scope.launch { repository.observe(key).collect { reopened.set(it) } }
            try {
                withTimeout(5_000) { while (reopened.get().history != "logical:seg-3" || reopened.get().items.size != 2) delay(1) }
                connection.events.emit(backlogEvent("logical:seg-1", h1Items, fromSeq = 1, toSeq = 2))
                connection.events.emit(backlogEvent("logical:seg-0", h0Items, fromSeq = 1, toSeq = 1))
                delay(20)
                assertEquals("logical:seg-3", reopened.get().history)
                assertEquals(h3Items.map { it.id }, reopened.get().items.map { it.id })
            } finally { secondObserver.cancelAndJoin() }
        } finally { firstObserver.cancelAndJoin(); job.cancelAndJoin() }
    }

    @Test
    fun cacheRestoreAdvancesStaleH2BoundaryWhenDiskHoldsLegitimateH3() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val cache = MutableItemsCache().apply { set(key, CachedChat(h1Items, "logical:seg-1", 2, false)) }
        val connection = FakeConnection()
        val transport = FakeChatTransport().apply {
            fetch = { throw HubFailure(HubError.Server, "offline 503", status = 503, retryable = true) }
        }
        val repository = HubChatRepository(
            transport = transport, connection = connection, cache = cache, sessions = FakeSessions(), scope = scope,
            continuityFactory = { chat, _ -> KotlinContinuityAdapter(chat) },
        )
        try {
            repository.applyDirectionClear(key, acceptedReceipt(3L, "logical:seg-2", 10))
            cache.set(key, CachedChat(h3Items, "logical:seg-3", 2, false))
            evictViaDummyOpens(scope, repository, "stale-evict")

            val reopened = AtomicReference(ChatSnapshot())
            val observer = scope.launch { repository.observe(key).collect { reopened.set(it) } }
            try {
                withTimeout(5_000) { while (reopened.get().history != "logical:seg-3" || reopened.get().items.size != 2) delay(1) }
                connection.events.emit(backlogEvent("logical:seg-2", h1Items, fromSeq = 1, toSeq = 2))
                connection.events.emit(backlogEvent("logical:seg-1", h1Items, fromSeq = 1, toSeq = 2))
                delay(20)
                assertEquals("logical:seg-3", reopened.get().history)
                assertEquals(h3Items.map { it.id }, reopened.get().items.map { it.id })
            } finally { observer.cancelAndJoin() }
        } finally { job.cancelAndJoin() }
    }

    private suspend fun evictViaDummyOpens(scope: CoroutineScope, repository: HubChatRepository, prefix: String) {
        repeat(5) { idx ->
            val obs = scope.launch { repository.observe(SessionKey("mac-1", "$prefix-$idx")).collect {} }
            delay(5)
            obs.cancelAndJoin()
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
        private val reloadEntered: AtomicReference<CompletableDeferred<Unit>?>,
        private val reloadGate: AtomicReference<CompletableDeferred<Unit>?>,
        private val acceptedPushHistories: CopyOnWriteArrayList<String?>,
        private val acceptedOlderCount: AtomicInteger,
    ) : ContinuityAdapter {
        private val delegate = KotlinContinuityAdapter(chat)
        override val state get() = delegate.state
        override val behind get() = delegate.behind
        override val asynchronous get() = true

        override suspend fun accept(input: ContinuityAdapter.Input, operation: Long?): ContinuityAdapter.Applied? {
            if (input is ContinuityAdapter.Input.Reload) {
                val entered = reloadEntered.getAndSet(null)
                val gate = reloadGate.getAndSet(null)
                entered?.complete(Unit); gate?.await()
            }
            if (input is ContinuityAdapter.Input.Push) acceptedPushHistories += input.batch.history
            if (input is ContinuityAdapter.Input.Older) acceptedOlderCount.incrementAndGet()
            val applied = delegate.accept(input, operation)
            val op = operation?.let { ContinuityAdapter.Operation(it, applied.requests, input.isContent, input.isFillResponse) }
            onApplied(applied.copy(
                operations = listOfNotNull(op),
                reloadApplied = input is ContinuityAdapter.Input.Reload || input is ContinuityAdapter.Input.Latest,
                afterApplied = input is ContinuityAdapter.Input.After,
                contentApplied = input.isContent,
                stateChanged = true,
            ))
            return null
        }
    }
}
