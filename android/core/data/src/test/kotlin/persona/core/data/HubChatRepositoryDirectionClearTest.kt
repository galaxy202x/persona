package persona.core.data

import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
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
                if (fetchCount.incrementAndGet() == 1) {
                    ItemsResponse(items = oldItems, history = "logical:seg-2", fromSeq = 1, toSeq = 2, hasMore = false)
                } else {
                    throw HubFailure(HubError.Server, "temporary 503", status = 503, retryable = true)
                }
            }
        }
        val connection = FakeConnection()
        val repository = HubChatRepository(
            transport = transport,
            connection = connection,
            cache = cache,
            sessions = FakeSessions(),
            scope = scope,
            continuityFactory = { chat, _ -> KotlinContinuityAdapter(chat) },
        )
        val snapshot = AtomicReference(ChatSnapshot())
        val observer = scope.launch { repository.observe(key).collect { snapshot.set(it) } }
        try {
            withTimeout(5_000) {
                while (snapshot.get().items.size != 2 || snapshot.get().history != "logical:seg-2") delay(1)
            }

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
        } finally {
            observer.cancelAndJoin()
            job.cancelAndJoin()
        }
    }

    @Test
    fun applyDirectionClearDropsRetiredHistoryPushesAndStaleReceipts() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val cache = FakeItemsCache(CachedChat())
        val transport = FakeChatTransport().apply {
            fetch = {
                ItemsResponse(items = oldItems, history = "logical:seg-2", fromSeq = 1, toSeq = 2, hasMore = false)
            }
        }
        val connection = FakeConnection()
        val repository = HubChatRepository(
            transport = transport,
            connection = connection,
            cache = cache,
            sessions = FakeSessions(),
            scope = scope,
            continuityFactory = { chat, _ -> KotlinContinuityAdapter(chat) },
        )
        val snapshot = AtomicReference(ChatSnapshot())
        val observer = scope.launch { repository.observe(key).collect { snapshot.set(it) } }
        try {
            withTimeout(5_000) {
                while (snapshot.get().items.size != 2) delay(1)
            }

            repository.applyDirectionClear(key, acceptedReceipt(epoch = 3L, history = "logical:seg-3", clearFloorSeq = 10))
            // Delayed push from retired pre-clear history must not resurrect old items.
            connection.events.emit(
                ItemsEvent(
                    machineId = key.machineId,
                    sessionId = key.sessionId,
                    items = oldItems,
                    history = "logical:seg-2",
                    fromSeq = 1,
                    toSeq = 2,
                    backlog = true,
                    hasMore = false,
                ),
            )
            // Older epoch receipt must be ignored monotonically.
            repository.applyDirectionClear(key, acceptedReceipt(epoch = 2L, history = "logical:seg-2", clearFloorSeq = 4))
            delay(20)

            val after = snapshot.get()
            assertTrue(after.items.isEmpty())
            assertEquals("logical:seg-3", after.history)
            assertEquals(10, after.clearFloorSeq)
        } finally {
            observer.cancelAndJoin()
            job.cancelAndJoin()
        }
    }

    @Test
    fun applyDirectionClearUpdatesDiskCacheWhenSessionNotObserved() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val cache = FakeItemsCache(CachedChat(items = oldItems, history = "logical:seg-2", covered = 2, hasMore = false))
        val repository = HubChatRepository(
            transport = FakeChatTransport(),
            connection = FakeConnection(),
            cache = cache,
            sessions = FakeSessions(),
            scope = scope,
            continuityFactory = { chat, _ -> KotlinContinuityAdapter(chat) },
        )
        try {
            repository.applyDirectionClear(key, acceptedReceipt(epoch = 4L, history = "logical:seg-4", clearFloorSeq = 12))
            assertEquals(CachedChat(emptyList(), "logical:seg-4", 12, false), cache.saved)
        } finally {
            job.cancelAndJoin()
        }
    }
}
