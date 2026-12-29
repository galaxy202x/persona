package persona.core.data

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

class HubChatRepositoryDirectionClearSyncTest {
    private val key = SessionKey("mac-1", "dir-sync-1")
    private val history = "logical:seg-1"
    private val oldItems = listOf(
        Item("1#0", seq = 1, role = "user", kind = "text", text = "Old question"),
        Item("2#0", seq = 2, role = "assistant", kind = "text", text = "Old answer"),
    )
    private val postClearItem11 = Item("11#0", seq = 11, role = "user", kind = "text", text = "New question")
    private val postClearItem15 = Item("15#0", seq = 15, role = "assistant", kind = "text", text = "Later reply")

    private fun acceptedReceipt(epoch: Long = 2L, clearFloorSeq: Int = 10) = DirectionClearResponse(
        operationId = "op-sync-$epoch",
        epoch = epoch,
        phase = DirectionClearResponse.PHASE_ACCEPTED,
        history = history,
        clearFloorSeq = clearFloorSeq,
        clearFloorAt = "2026-12-29T06:00:00Z",
    )

    @Test
    fun syncLateRetryLatestPreClearPageNeverResurrectsOldItemsOrRegressesFloor() = runBlocking {
        val latePreClear = ItemsResponse(items = oldItems, history = history, fromSeq = 1, toSeq = 2, hasMore = true)
        verifySuspendedRetryLatestAcrossSameHistoryClear(
            lateResponse = latePreClear,
            expectedItems = emptyList(),
            minCovered = 10,
        )
    }

    @Test
    fun syncLateRetryLatestMixedPageKeepsOnlyPostClearItems() = runBlocking {
        val lateMixed = ItemsResponse(
            items = oldItems + postClearItem11,
            history = history,
            fromSeq = 1,
            toSeq = 11,
            hasMore = true,
        )
        verifySuspendedRetryLatestAcrossSameHistoryClear(
            lateResponse = lateMixed,
            expectedItems = listOf(postClearItem11),
            minCovered = 11,
        )
    }

    @Test
    fun syncSameHistoryClearSanitizesLatePushBacklogAndFallback() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val cache = FakeItemsCache(CachedChat())
        val connection = FakeConnection()
        val transport = FakeChatTransport().apply {
            fetch = { ItemsResponse(items = oldItems, history = history, fromSeq = 1, toSeq = 2, hasMore = true) }
        }
        val repository = newSyncRepo(scope, cache, transport, connection)
        val snapshot = AtomicReference(ChatSnapshot())
        val trackingPostClear = AtomicBoolean(false)
        val sawPreClear = AtomicBoolean(false)
        val sawHasOlder = AtomicBoolean(false)
        val observer = scope.launch {
            repository.observe(key).collect { snap ->
                snapshot.set(snap)
                if (trackingPostClear.get()) {
                    if (snap.items.any { it.seq <= 10 }) sawPreClear.set(true)
                    if (snap.hasOlder) sawHasOlder.set(true)
                }
            }
        }
        try {
            awaitUntil { snapshot.get().history == history && snapshot.get().items.size == 2 }
            repository.applyDirectionClear(key, acceptedReceipt(epoch = 2L, clearFloorSeq = 10))
            trackingPostClear.set(true)

            // Delayed live push, backlog push, and fallback backlog all carrying seq <= 10 on the same history.
            connection.events.emit(ItemsEvent(key.machineId, key.sessionId, oldItems, history = history, fromSeq = 1, toSeq = 2, backlog = false, hasMore = null))
            connection.events.emit(ItemsEvent(key.machineId, key.sessionId, oldItems, history = history, fromSeq = null, toSeq = 2, backlog = true, hasMore = true))
            connection.events.emit(ItemsEvent(key.machineId, key.sessionId, oldItems, history = history, backlog = true, hasMore = true, fallback = true))
            delay(20)

            val after = snapshot.get()
            assertFalse("Late sync pushes must never resurrect seq <= clearFloorSeq items", sawPreClear.get())
            assertFalse("Late sync pushes must never flip hasOlder to true", sawHasOlder.get())
            assertTrue(after.items.isEmpty())
            assertFalse(after.hasOlder)
            assertEquals(10, after.clearFloorSeq)
            assertTrue(cache.saved.items.isEmpty())
            assertTrue(cache.saved.covered >= 10)
            assertEquals(false, cache.saved.hasMore)
        } finally { observer.cancelAndJoin(); job.cancelAndJoin() }
    }

    @Test
    fun syncSameHistoryClearBlocksInFlightAndPostClearOlderResurrection() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val cache = FakeItemsCache(CachedChat())
        val olderStarted = CompletableDeferred<Unit>()
        val olderGate = CompletableDeferred<Unit>()
        val midItems = listOf(
            Item("5#0", seq = 5, role = "user", kind = "text", text = "Mid question"),
            Item("6#0", seq = 6, role = "assistant", kind = "text", text = "Mid answer"),
        )
        val preClearFloorItems = listOf(
            Item("9#0", seq = 9, role = "user", kind = "text", text = "Pre-floor 9"),
            Item("10#0", seq = 10, role = "assistant", kind = "text", text = "Pre-floor 10"),
        )
        val latestResponse = AtomicReference(
            ItemsResponse(items = midItems, history = history, fromSeq = 5, toSeq = 6, hasMore = true),
        )
        val olderCalls = AtomicInteger(0)
        val transport = FakeChatTransport().apply {
            fetch = { query ->
                when {
                    query.beforeSeq == null -> latestResponse.get()
                    olderCalls.incrementAndGet() == 1 -> {
                        olderStarted.complete(Unit)
                        olderGate.await()
                        ItemsResponse(items = oldItems, history = history, fromSeq = 1, toSeq = 2, hasMore = true)
                    }
                    else -> ItemsResponse(items = preClearFloorItems, history = history, fromSeq = 9, toSeq = 10, hasMore = true)
                }
            }
        }
        val repository = newSyncRepo(scope, cache, transport)
        val snapshot = AtomicReference(ChatSnapshot())
        val trackingPostClear = AtomicBoolean(false)
        val sawPreClear = AtomicBoolean(false)
        val observer = scope.launch {
            repository.observe(key).collect { snap ->
                snapshot.set(snap)
                if (trackingPostClear.get() && snap.items.any { it.seq <= 10 }) sawPreClear.set(true)
            }
        }
        try {
            awaitUntil { snapshot.get().history == history && snapshot.get().items.size == 2 && snapshot.get().hasOlder }

            // Part 1: in-flight loadOlder() started before same-history clear must not resurrect items or flip hasOlder.
            val olderJob = scope.launch { repository.loadOlder(key) }
            withTimeout(5_000) { olderStarted.await() }
            repository.applyDirectionClear(key, acceptedReceipt(epoch = 2L, clearFloorSeq = 10))
            trackingPostClear.set(true)

            olderGate.complete(Unit)
            withTimeout(5_000) { olderJob.join() }

            assertFalse(sawPreClear.get())
            assertTrue(snapshot.get().items.isEmpty())
            assertFalse(snapshot.get().hasOlder)
            assertTrue(cache.saved.covered >= 10)
            assertEquals(false, cache.saved.hasMore)

            // Part 2: post-clear loadOlder() returning seq <= 10 must be sanitized in memory and clear hasOlder.
            latestResponse.set(ItemsResponse(items = listOf(postClearItem15), history = history, fromSeq = 15, toSeq = 15, hasMore = true))
            repository.retryLatest(key)
            assertEquals(listOf(postClearItem15), snapshot.get().items)
            assertTrue(snapshot.get().hasOlder)

            repository.loadOlder(key)
            assertFalse("Post-clear sync Older must never surface seq <= 10 items", sawPreClear.get())
            assertEquals(listOf(postClearItem15), snapshot.get().items)
            assertFalse("hasOlder must become false once Older hits clearFloorSeq", snapshot.get().hasOlder)
            assertEquals(listOf(postClearItem15), cache.saved.items)
            assertTrue(cache.saved.covered >= 15)
            assertEquals(false, cache.saved.hasMore)
        } finally { observer.cancelAndJoin(); job.cancelAndJoin() }
    }

    private suspend fun verifySuspendedRetryLatestAcrossSameHistoryClear(
        lateResponse: ItemsResponse,
        expectedItems: List<Item>,
        minCovered: Int,
    ) {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val cache = FakeItemsCache(CachedChat())
        val fetchCount = AtomicInteger(0)
        val retryStarted = CompletableDeferred<Unit>()
        val retryGate = CompletableDeferred<Unit>()
        val transport = FakeChatTransport().apply {
            fetch = {
                if (fetchCount.incrementAndGet() == 1) {
                    ItemsResponse(items = oldItems, history = history, fromSeq = 1, toSeq = 2, hasMore = true)
                } else {
                    retryStarted.complete(Unit)
                    retryGate.await()
                    lateResponse
                }
            }
        }
        val repository = newSyncRepo(scope, cache, transport)
        val snapshot = AtomicReference(ChatSnapshot())
        val trackingPostClear = AtomicBoolean(false)
        val sawPreClear = AtomicBoolean(false)
        val sawHasOlder = AtomicBoolean(false)
        val observer = scope.launch {
            repository.observe(key).collect { snap ->
                snapshot.set(snap)
                if (trackingPostClear.get()) {
                    if (snap.items.any { it.seq <= 10 }) sawPreClear.set(true)
                    if (snap.hasOlder) sawHasOlder.set(true)
                }
            }
        }
        try {
            awaitUntil { snapshot.get().history == history && snapshot.get().items.size == 2 }
            val retryJob = scope.launch { repository.retryLatest(key) }
            withTimeout(5_000) { retryStarted.await() }

            repository.applyDirectionClear(key, acceptedReceipt(epoch = 2L, clearFloorSeq = 10))
            trackingPostClear.set(true)

            retryGate.complete(Unit)
            withTimeout(5_000) { retryJob.join() }

            val after = snapshot.get()
            assertFalse("Pre-clear items must never resurrect in sync snapshot", sawPreClear.get())
            assertFalse("hasOlder must not regress to true after same-history clear", sawHasOlder.get())
            assertEquals(expectedItems, after.items)
            assertEquals(history, after.history)
            assertEquals(10, after.clearFloorSeq)
            assertFalse(after.hasOlder)
            assertEquals(expectedItems, cache.saved.items)
            assertTrue("covered must remain >= $minCovered", cache.saved.covered >= minCovered)
            assertEquals(false, cache.saved.hasMore)
        } finally { observer.cancelAndJoin(); job.cancelAndJoin() }
    }

    private fun newSyncRepo(
        scope: CoroutineScope,
        cache: ChatItemsCache,
        transport: FakeChatTransport,
        connection: FakeConnection = FakeConnection(),
    ) = HubChatRepository(
        transport = transport,
        connection = connection,
        cache = cache,
        sessions = FakeSessions(),
        scope = scope,
        continuityFactory = { chat, _ -> KotlinContinuityAdapter(chat) },
    )

    private suspend fun awaitUntil(predicate: () -> Boolean) = withTimeout(5_000) { while (!predicate()) delay(1) }
}
