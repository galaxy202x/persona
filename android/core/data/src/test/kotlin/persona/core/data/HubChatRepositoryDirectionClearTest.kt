package persona.core.data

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

class HubChatRepositoryDirectionClearTest {
    private val key = SessionKey("mac-1", "dir-1")
    private val oldItems = listOf(
        Item("1#0", seq = 1, role = "user", kind = "text", text = "Old question"),
        Item("2#0", seq = 2, role = "assistant", kind = "text", text = "Old answer"),
    )

    private fun acceptedReceipt(
        epoch: Long = 3L,
        history: String = "logical:seg-3",
        clearFloorSeq: Int = 10,
        clearFloorAt: String = "2026-12-29T06:00:00Z",
    ) = DirectionClearResponse(
        operationId = "op-$epoch",
        epoch = epoch,
        phase = DirectionClearResponse.PHASE_ACCEPTED,
        history = history,
        clearFloorSeq = clearFloorSeq,
        clearFloorAt = clearFloorAt,
    )

    @Test
    fun applyDirectionClearUpdatesSnapshotAndCacheEvenWhenRefreshFails() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val cache = FakeItemsCache(CachedChat(items = oldItems, history = "logical:seg-2", covered = 2, hasMore = false))
        val fetchCount = AtomicInteger(0)
        val transport = FakeChatTransport().apply {
            fetch = {
                if (fetchCount.incrementAndGet() == 1) ItemsResponse(items = oldItems, history = "logical:seg-2", fromSeq = 1, toSeq = 2, hasMore = false)
                else throw HubFailure(HubError.Server, "temporary 503", status = 503, retryable = true)
            }
        }
        val repository = newRepo(scope, cache, transport)
        val snapshot = AtomicReference(ChatSnapshot())
        val observer = scope.launch { repository.observe(key).collect { snapshot.set(it) } }
        try {
            withTimeout(5_000) { while (snapshot.get().items.size != 2 || snapshot.get().history != "logical:seg-2") delay(1) }
            repository.applyDirectionClear(key, acceptedReceipt())
            repository.retryLatest(key)

            val after = snapshot.get()
            assertTrue("Old transcript must be cleared even when refresh fails", after.items.isEmpty())
            assertEquals("logical:seg-3", after.history)
            assertEquals(10, after.clearFloorSeq)
            assertEquals("2026-12-29T06:00:00Z", after.clearFloorAt)
            assertFalse(after.hasOlder)
            assertEquals(CachedChat(emptyList(), "logical:seg-3", 10, false), cache.saved)
            assertTrue(fetchCount.get() >= 2)
        } finally { observer.cancelAndJoin(); job.cancelAndJoin() }
    }

    @Test
    fun applyDirectionClearDropsRetiredHistoryPushesAndStaleReceipts() = runBlocking {
        withObservedRepository(initialHistory = "logical:seg-2", initialItems = oldItems) { repository, connection, _, snapshot ->
            repository.applyDirectionClear(key, acceptedReceipt(epoch = 3L, history = "logical:seg-3", clearFloorSeq = 10))
            // Delayed push from retired pre-clear history must not resurrect old items.
            connection.events.emit(backlogEvent("logical:seg-2", oldItems, fromSeq = 1, toSeq = 2))
            // Older epoch receipt must be ignored monotonically.
            repository.applyDirectionClear(key, acceptedReceipt(epoch = 2L, history = "logical:seg-2", clearFloorSeq = 4))
            delay(20)

            val after = snapshot.get()
            assertTrue(after.items.isEmpty())
            assertEquals("logical:seg-3", after.history)
            assertEquals(10, after.clearFloorSeq)
        }
    }

    @Test
    fun applyDirectionClearUpdatesDiskCacheWhenSessionNotObserved() = runBlocking {
        val job = SupervisorJob()
        val cache = FakeItemsCache(CachedChat(items = oldItems, history = "logical:seg-2", covered = 2, hasMore = false))
        val repository = newRepo(CoroutineScope(job + Dispatchers.Unconfined), cache)
        try {
            repository.applyDirectionClear(key, acceptedReceipt(epoch = 4L, history = "logical:seg-4", clearFloorSeq = 12))
            assertEquals(CachedChat(emptyList(), "logical:seg-4", 12, false), cache.saved)
        } finally { job.cancelAndJoin() }
    }

    @Test
    fun applyDirectionClearPreservesNewSegmentWhenWsArrivesFirst() = runBlocking {
        val newItem = Item("11#0", seq = 11, role = "user", kind = "text", text = "New segment question")
        withObservedRepository(initialHistory = "logical:seg-1", initialItems = oldItems) { repository, connection, cache, snapshot ->
            connection.events.emit(backlogEvent("logical:seg-2", listOf(newItem), fromSeq = null, toSeq = 11))
            withTimeout(5_000) {
                while (snapshot.get().history != "logical:seg-2" || snapshot.get().items != listOf(newItem)) delay(1)
            }

            repository.applyDirectionClear(key, acceptedReceipt(epoch = 2L, history = "logical:seg-2", clearFloorSeq = 10))
            val after = snapshot.get()
            assertEquals("logical:seg-2", after.history)
            assertEquals(listOf(newItem), after.items)
            assertEquals(10, after.clearFloorSeq)
            assertEquals("2026-12-29T06:00:00Z", after.clearFloorAt)
            assertEquals("logical:seg-2", cache.saved.history)
            assertEquals(listOf(newItem), cache.saved.items)
            assertTrue(cache.saved.covered >= 11)
        }
    }

    @Test
    fun applyDirectionClearRejectsLateH1PushAfterWsH2ArrivedFirst() = runBlocking {
        val newItem = Item("11#0", seq = 11, role = "user", kind = "text", text = "H2 message")
        withObservedRepository(initialHistory = "logical:seg-1", initialItems = oldItems) { repository, connection, _, snapshot ->
            connection.events.emit(backlogEvent("logical:seg-2", listOf(newItem), fromSeq = null, toSeq = 11))
            withTimeout(5_000) {
                while (snapshot.get().history != "logical:seg-2" || snapshot.get().items != listOf(newItem)) delay(1)
            }

            repository.applyDirectionClear(key, acceptedReceipt(epoch = 2L, history = "logical:seg-2", clearFloorSeq = 10))
            connection.events.emit(backlogEvent("logical:seg-1", oldItems, fromSeq = null, toSeq = 2))
            connection.events.emit(backlogEvent("logical:seg-1", oldItems, fromSeq = 1, toSeq = 2))
            delay(20)

            val after = snapshot.get()
            assertEquals("logical:seg-2", after.history)
            assertEquals(listOf(newItem), after.items)
            assertEquals(10, after.clearFloorSeq)
        }
    }

    @Test
    fun consecutiveClearsRejectAllRetiredHistoriesIncludingOmittedFromSeqBacklog() = runBlocking {
        val h1Item = Item("6#0", seq = 6, role = "user", kind = "text", text = "Segment 1 message")
        withObservedRepository(initialHistory = "logical:seg-0", initialItems = oldItems) { repository, connection, _, snapshot ->
            repository.applyDirectionClear(key, acceptedReceipt(epoch = 1L, history = "logical:seg-1", clearFloorSeq = 5))
            connection.events.emit(backlogEvent("logical:seg-1", listOf(h1Item), fromSeq = null, toSeq = 6))
            withTimeout(5_000) {
                while (snapshot.get().history != "logical:seg-1" || snapshot.get().items != listOf(h1Item)) delay(1)
            }

            repository.applyDirectionClear(key, acceptedReceipt(epoch = 2L, history = "logical:seg-2", clearFloorSeq = 10))
            assertTrue(snapshot.get().items.isEmpty())
            assertEquals("logical:seg-2", snapshot.get().history)

            // Delayed H0 and H1 backlogs with omitted fromSeq (ContinuityReducer default merge path) must both be rejected.
            connection.events.emit(backlogEvent("logical:seg-0", oldItems, fromSeq = null, toSeq = 2))
            connection.events.emit(backlogEvent("logical:seg-1", listOf(h1Item), fromSeq = null, toSeq = 6))
            delay(20)

            val after = snapshot.get()
            assertEquals("logical:seg-2", after.history)
            assertTrue("Retired H0/H1 items must not resurrect", after.items.isEmpty())
            assertEquals(10, after.clearFloorSeq)
        }
    }

    @Test
    fun applyDirectionClearPropagatesCacheSaveFailure() = runBlocking {
        val failingUnobserved = ControllableItemsCache(CachedChat(oldItems, "logical:seg-2", 2, false), failSaves = true)
        val unobservedJob = SupervisorJob()
        val unobservedRepo = newRepo(CoroutineScope(unobservedJob + Dispatchers.Unconfined), failingUnobserved)
        try {
            val unobservedErr = runCatching {
                unobservedRepo.applyDirectionClear(key, acceptedReceipt(epoch = 4L, history = "logical:seg-4", clearFloorSeq = 12))
            }.exceptionOrNull()
            assertTrue(unobservedErr is IllegalStateException)
        } finally { unobservedJob.cancelAndJoin() }

        val failingObserved = ControllableItemsCache(CachedChat(), failSaves = true)
        withObservedRepository(initialHistory = "logical:seg-2", initialItems = oldItems, customCache = failingObserved) { repository, _, _, _ ->
            val receipt = acceptedReceipt(epoch = 3L, history = "logical:seg-3", clearFloorSeq = 10)
            val observedErr = runCatching { repository.applyDirectionClear(key, receipt) }.exceptionOrNull()
            assertTrue(observedErr is IllegalStateException)

            failingObserved.failSaves = false
            repository.applyDirectionClear(key, receipt)
            assertEquals(CachedChat(emptyList(), "logical:seg-3", 10, false), failingObserved.saved)
        }
    }

    @Test
    fun applyDirectionClearUnobservedConcurrentObserveDuringSaveNeverShowsOldItems() = runBlocking {
        val saveStarted = CompletableDeferred<Unit>()
        val saveGate = CompletableDeferred<Unit>()
        val fetchAttempted = CompletableDeferred<Unit>()
        val cache = ControllableItemsCache(CachedChat(oldItems, "logical:seg-2", 2, false), onSaveStarted = saveStarted, saveGate = saveGate)
        val transport = FakeChatTransport().apply {
            fetch = { fetchAttempted.complete(Unit); throw HubFailure(HubError.Server, "temporary 503", status = 503, retryable = true) }
        }
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val repository = newRepo(scope, cache, transport)
        val snapshot = AtomicReference(ChatSnapshot())
        val observed = CopyOnWriteArrayList<ChatSnapshot>()
        val clearJob = scope.launch { repository.applyDirectionClear(key, acceptedReceipt(epoch = 3L, history = "logical:seg-3", clearFloorSeq = 10)) }
        withTimeout(5_000) { saveStarted.await() }
        val observer = scope.launch { repository.observe(key).collect { snapshot.set(it); observed += it } }
        try {
            withTimeout(5_000) { fetchAttempted.await() }
            saveGate.complete(Unit)
            withTimeout(5_000) { clearJob.join() }

            assertTrue("Old items must never appear on concurrent observe", observed.none { it.items.isNotEmpty() })
            val after = snapshot.get()
            assertTrue(after.items.isEmpty())
            assertEquals("logical:seg-3", after.history)
            assertEquals(10, after.clearFloorSeq)
            assertEquals(CachedChat(emptyList(), "logical:seg-3", 10, false), cache.saved)
        } finally { observer.cancelAndJoin(); job.cancelAndJoin() }
    }

    private fun newRepo(
        scope: CoroutineScope, cache: ChatItemsCache,
        transport: FakeChatTransport = FakeChatTransport(), connection: FakeConnection = FakeConnection(),
    ) = HubChatRepository(
        transport = transport, connection = connection, cache = cache, sessions = FakeSessions(),
        scope = scope, continuityFactory = { chat, _ -> KotlinContinuityAdapter(chat) },
    )

    private fun backlogEvent(history: String, items: List<Item>, fromSeq: Int?, toSeq: Int) = ItemsEvent(
        machineId = key.machineId, sessionId = key.sessionId, items = items,
        history = history, fromSeq = fromSeq, toSeq = toSeq, backlog = true, hasMore = false,
    )

    private suspend fun withObservedRepository(
        initialHistory: String, initialItems: List<Item>, customCache: ChatItemsCache? = null,
        block: suspend (HubChatRepository, FakeConnection, FakeItemsCache, AtomicReference<ChatSnapshot>) -> Unit,
    ) {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val fakeCache = FakeItemsCache(CachedChat())
        val transport = FakeChatTransport().apply {
            fetch = { ItemsResponse(items = initialItems, history = initialHistory, fromSeq = 1, toSeq = initialItems.size, hasMore = false) }
        }
        val connection = FakeConnection()
        val repository = newRepo(scope, customCache ?: fakeCache, transport, connection)
        val snapshot = AtomicReference(ChatSnapshot())
        val observer = scope.launch { repository.observe(key).collect { snapshot.set(it) } }
        try {
            withTimeout(5_000) { while (snapshot.get().items.size != initialItems.size || snapshot.get().history != initialHistory) delay(1) }
            block(repository, connection, fakeCache, snapshot)
        } finally { observer.cancelAndJoin(); job.cancelAndJoin() }
    }

    private class ControllableItemsCache(
        private val cached: CachedChat,
        @Volatile var failSaves: Boolean = false,
        private val onLoadStarted: CompletableDeferred<Unit>? = null,
        private val loadGate: CompletableDeferred<Unit>? = null,
        private val onSaveStarted: CompletableDeferred<Unit>? = null,
        private val saveGate: CompletableDeferred<Unit>? = null,
    ) : ChatItemsCache {
        @Volatile var saved = cached
        override suspend fun load(session: SessionKey): CachedChat {
            onLoadStarted?.complete(Unit)
            loadGate?.await()
            return cached
        }
        override suspend fun save(session: SessionKey, snapshot: CachedChat) {
            onSaveStarted?.complete(Unit)
            saveGate?.await()
            if (failSaves) throw IllegalStateException("simulated disk write failure")
            saved = snapshot
        }
    }
}
