package persona.core.data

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
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Item
import persona.core.contracts.ItemsEvent
import persona.core.contracts.ItemsResponse
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatSnapshot

class DirectionClearSuccessorOrderTest {
    private val h1 = "logical:seg-1"
    private val h2 = "logical:seg-2"
    private val h3 = "logical:seg-3"

    private fun item(seq: Int, text: String = "msg-$seq") =
        Item("$seq#0", seq = seq, role = "assistant", kind = "text", text = text)

    private fun backlogEvent(key: SessionKey, history: String, item: Item) =
        ItemsEvent(key.machineId, key.sessionId, items = listOf(item), history = history, toSeq = item.seq, backlog = true, hasMore = false)

    private class PushGatedAsyncAdapter(
        chat: String,
        private val onApplied: (ContinuityAdapter.Applied) -> Unit,
        private val frameScope: CoroutineScope,
        private val gatedHistory: String,
        private val pushEntered: AtomicReference<CompletableDeferred<Unit>?>,
        private val pushGate: AtomicReference<CompletableDeferred<Unit>?>,
    ) : ContinuityAdapter {
        private val delegate = KotlinContinuityAdapter(chat)
        override val asynchronous: Boolean = true
        override val state get() = delegate.state
        override val behind get() = delegate.behind

        override suspend fun accept(input: ContinuityAdapter.Input, operation: Long?): ContinuityAdapter.Applied? {
            val applied = delegate.accept(input, operation)
            val op = operation?.let { ContinuityAdapter.Operation(it, applied.requests, input.isContent, input.isFillResponse) }
            val frame = applied.copy(
                operations = listOfNotNull(op),
                reloadApplied = input is ContinuityAdapter.Input.Reload || input is ContinuityAdapter.Input.Latest,
                afterApplied = input is ContinuityAdapter.Input.After,
                contentApplied = input.isContent,
                stateChanged = true,
            )
            val gate = if (input is ContinuityAdapter.Input.Push && input.batch.history == gatedHistory) pushGate.getAndSet(null) else null
            if (gate != null) {
                pushEntered.getAndSet(null)?.complete(Unit)
                frameScope.launch { gate.await(); onApplied(frame) }
            } else {
                onApplied(frame)
            }
            return null
        }
    }

    @Test
    fun resolveReceiptAdvancesSupersededFirstReceiptInObservationOrder() {
        val h2Receipt = acceptedDirectionClearReceipt(epoch = 2L, history = h2, clearFloorSeq = 10, clearFloorAt = "2026-12-29T06:00:00Z")
        val seen = linkedSetOf(h1, h2, h3)

        val resolution = DirectionClearBoundary.resolveReceipt(h2Receipt, previous = null, previousHistory = h3, seenHistories = seen)!!
        assertTrue(resolution.superseded)
        assertEquals(2L, resolution.boundary.epoch)
        assertEquals(h3, resolution.boundary.history)
        assertEquals(0, resolution.boundary.clearFloorSeq)
        assertEquals("2026-12-29T06:00:00Z", resolution.boundary.clearFloorAt)
        assertEquals(setOf(h1, h2), resolution.boundary.retiredHistories)
        assertFalse(resolution.boundary.rejectsHistory(h3))
        assertTrue(resolution.boundary.rejectsHistory(h1))
        assertTrue(resolution.boundary.rejectsHistory(h2))
        assertEquals(resolution.boundary, DirectionClearBoundary.fromReceipt(h2Receipt, null, h3, seen))
        assertNull(DirectionClearBoundary.resolveReceipt(h2Receipt, resolution.boundary, h3, seen))

        val h3Receipt = acceptedDirectionClearReceipt(epoch = 3L, history = h3, clearFloorSeq = 4, clearFloorAt = "2026-12-29T06:05:00Z")
        val upgraded = DirectionClearBoundary.resolveReceipt(h3Receipt, resolution.boundary, h3, seen)!!
        assertFalse(upgraded.superseded)
        assertEquals(3L, upgraded.boundary.epoch)
        assertEquals(h3, upgraded.boundary.history)
        assertEquals(4, upgraded.boundary.clearFloorSeq)
        assertEquals("2026-12-29T06:05:00Z", upgraded.boundary.clearFloorAt)
        assertEquals(setOf(h1, h2), upgraded.boundary.retiredHistories)

        val normal = DirectionClearBoundary.resolveReceipt(h2Receipt, null, h1, linkedSetOf(h1, h2))!!
        assertFalse(normal.superseded)
        assertEquals(h2, normal.boundary.history)
        assertEquals(10, normal.boundary.clearFloorSeq)
        assertEquals(setOf(h1), normal.boundary.retiredHistories)
    }

    @Test
    fun lateFirstH2ReceiptAfterH2AndH3FramesPreservesH3AndBlocksOldPushes() = runBlocking {
        for (asynchronous in listOf(false, true)) {
            val key = SessionKey("mac-1", "dc-first-late-h2-${if (asynchronous) "async" else "sync"}")
            val h1Item = item(1, "H1 old")
            val h2Item = item(1, "H2 intermediate")
            val h3Item1 = item(1, "H3 live one")
            val h3Item2 = item(2, "H3 live two")
            val cache = FakeItemsCache(CachedChat())
            withObservedDirectionClearRepo(
                key = key,
                initialResponse = ItemsResponse(items = listOf(h1Item), history = h1, fromSeq = 1, toSeq = 1, hasMore = false),
                cache = cache,
                continuityFactory = { scope, chat, onApplied ->
                    GatedContinuityAdapter(chat, asynchronous = asynchronous, onApplied = onApplied, frameScope = scope)
                },
            ) { env ->
                awaitCondition { env.snapshot.get().history == h1 && env.snapshot.get().items == listOf(h1Item) }
                env.connection.events.emit(backlogEvent(key, h2, h2Item))
                awaitCondition { env.snapshot.get().history == h2 && env.snapshot.get().items == listOf(h2Item) }
                env.connection.events.emit(backlogEvent(key, h3, h3Item1))
                awaitCondition { env.snapshot.get().history == h3 && env.snapshot.get().items == listOf(h3Item1) }

                env.repository.applyDirectionClear(key, acceptedDirectionClearReceipt(2L, h2, 10, "2026-12-29T06:00:00Z"))
                assertEquals(h3, env.snapshot.get().history)
                assertEquals(listOf(h3Item1), env.snapshot.get().items)
                assertEquals(0, env.snapshot.get().clearFloorSeq)
                assertEquals("2026-12-29T06:00:00Z", env.snapshot.get().clearFloorAt)
                assertEquals(h3, cache.saved.history)
                assertEquals(listOf(h3Item1), cache.saved.items)

                env.transport.fetch = { error("Unexpected fetch during H3 append or rejected H1/H2 push") }
                env.connection.events.emit(
                    ItemsEvent(key.machineId, key.sessionId, items = listOf(h3Item2), history = h3, fromSeq = 1, toSeq = 2, backlog = false),
                )
                awaitCondition { env.snapshot.get().items == listOf(h3Item1, h3Item2) }
                assertEquals(h3, env.snapshot.get().history)

                env.connection.events.emit(backlogEvent(key, h1, h1Item))
                env.connection.events.emit(backlogEvent(key, h2, h2Item))
                delay(20)
                assertEquals(h3, env.snapshot.get().history)
                assertEquals(listOf(h3Item1, h3Item2), env.snapshot.get().items)

                env.repository.applyDirectionClear(key, acceptedDirectionClearReceipt(3L, h3, 2, "2026-12-29T06:05:00Z"))
                assertEquals(h3, env.snapshot.get().history)
                assertTrue(env.snapshot.get().items.isEmpty())
                assertEquals(2, env.snapshot.get().clearFloorSeq)
                assertEquals("2026-12-29T06:05:00Z", env.snapshot.get().clearFloorAt)
            }
        }
    }

    @Test
    fun lateFirstH2ReceiptWhileSwitchingToH3TriggersRefreshWithoutRollback() = runBlocking {
        verifyLaggingH3TransitionRefresh(asynchronous = false)
        verifyLaggingH3TransitionRefresh(asynchronous = true)
    }

    private suspend fun verifyLaggingH3TransitionRefresh(asynchronous: Boolean) {
        val key = SessionKey("mac-1", "dc-lagging-h3-${if (asynchronous) "async" else "sync"}")
        val h1Item = item(1, "H1 old")
        val h2Item = item(1, "H2 intermediate")
        val h3Item = item(1, "H3 authoritative")
        val cache = FakeItemsCache(CachedChat())
        val h3FetchCount = AtomicInteger(0)
        val pushEntered = AtomicReference<CompletableDeferred<Unit>?>(null)
        val pushGate = AtomicReference<CompletableDeferred<Unit>?>(null)
        withObservedDirectionClearRepo(
            key = key,
            initialResponse = ItemsResponse(items = listOf(h1Item), history = h1, fromSeq = 1, toSeq = 1, hasMore = false),
            cache = cache,
            continuityFactory = { scope, chat, onApplied ->
                if (asynchronous) PushGatedAsyncAdapter(chat, onApplied, scope, h3, pushEntered, pushGate)
                else KotlinContinuityAdapter(chat)
            },
        ) { env ->
            awaitCondition { env.snapshot.get().history == h1 && env.snapshot.get().items == listOf(h1Item) }
            env.connection.events.emit(backlogEvent(key, h2, h2Item))
            awaitCondition { env.snapshot.get().history == h2 && env.snapshot.get().items == listOf(h2Item) }

            env.transport.fetch = {
                h3FetchCount.incrementAndGet()
                ItemsResponse(items = listOf(h3Item), history = h3, fromSeq = 1, toSeq = 1, hasMore = false)
            }
            val gate = CompletableDeferred<Unit>()
            if (asynchronous) {
                val entered = CompletableDeferred<Unit>()
                pushEntered.set(entered)
                pushGate.set(gate)
                env.connection.events.emit(backlogEvent(key, h3, h3Item))
                withTimeout(5_000) { entered.await() }
            } else {
                env.connection.events.emit(
                    ItemsEvent(key.machineId, key.sessionId, items = emptyList(), history = h3, backlog = true, fallback = true, hasMore = true),
                )
                awaitCondition { env.snapshot.get().partial }
            }
            assertEquals(h2, env.snapshot.get().history)
            assertEquals(0, h3FetchCount.get())

            env.repository.applyDirectionClear(key, acceptedDirectionClearReceipt(epoch = 2L, history = h2, clearFloorSeq = 10))
            awaitCondition { env.snapshot.get().history == h3 && env.snapshot.get().items == listOf(h3Item) }
            assertTrue("Superseded receipt must trigger authoritative refresh for H3", h3FetchCount.get() >= 1)
            assertEquals(0, env.snapshot.get().clearFloorSeq)
            awaitCondition { cache.saved.history == h3 && cache.saved.items == listOf(h3Item) }
            gate.complete(Unit)
        }
    }

    @Test
    fun normalOrderH2FrameFollowedByH2ReceiptStillAcceptsH2() = runBlocking {
        for (asynchronous in listOf(false, true)) {
            val key = SessionKey("mac-1", "dc-normal-h2-${if (asynchronous) "async" else "sync"}")
            val h1Item = item(1, "H1 old")
            val h2PreItem = item(1, "H2 pre-clear")
            val cache = FakeItemsCache(CachedChat())
            withObservedDirectionClearRepo(
                key = key,
                initialResponse = ItemsResponse(items = listOf(h1Item), history = h1, fromSeq = 1, toSeq = 1, hasMore = false),
                cache = cache,
                continuityFactory = { scope, chat, onApplied ->
                    GatedContinuityAdapter(chat, asynchronous = asynchronous, onApplied = onApplied, frameScope = scope)
                },
            ) { env ->
                awaitCondition { env.snapshot.get().history == h1 && env.snapshot.get().items == listOf(h1Item) }
                env.connection.events.emit(backlogEvent(key, h2, h2PreItem))
                awaitCondition { env.snapshot.get().history == h2 && env.snapshot.get().items == listOf(h2PreItem) }

                env.repository.applyDirectionClear(key, acceptedDirectionClearReceipt(2L, h2, 1, "2026-12-29T06:00:00Z"))
                assertEquals(h2, env.snapshot.get().history)
                assertTrue(env.snapshot.get().items.isEmpty())
                assertEquals(1, env.snapshot.get().clearFloorSeq)
                assertEquals("2026-12-29T06:00:00Z", env.snapshot.get().clearFloorAt)
                assertEquals(CachedChat(emptyList(), h2, 1, false), cache.saved)
            }
        }
    }

    @Test
    fun lateFirstH2ReceiptAfterIdleEntryEvictionPreservesH3() = runBlocking {
        listOf(false, true).forEach { asynchronous ->
            val key = SessionKey("mac-1", "dc-evict-late-h2-${if (asynchronous) "async" else "sync"}")
            val (h1Item, h2Item, h3Item1, h3Item2) = listOf(item(1, "H1 old"), item(1, "H2 mid"), item(1, "H3 one"), item(2, "H3 two"))
            val disk = java.util.concurrent.ConcurrentHashMap<SessionKey, CachedChat>()
            val cache = object : ChatItemsCache {
                override suspend fun load(session: SessionKey) = disk[session] ?: CachedChat()
                override suspend fun save(session: SessionKey, snapshot: CachedChat) { disk[session] = snapshot }
            }
            val job = SupervisorJob(); val scope = CoroutineScope(job + Dispatchers.Unconfined)
            val keyEntries = AtomicInteger(0); val connection = FakeConnection()
            val transport = FakeChatTransport().apply { fetch = { ItemsResponse(items = listOf(h1Item), history = h1, fromSeq = 1, toSeq = 1, hasMore = false) } }
            val repo = HubChatRepository(transport, connection, cache, FakeSessions(), scope, continuityFactory = { chat, onApplied ->
                if (chat == key.path) keyEntries.incrementAndGet()
                GatedContinuityAdapter(chat, asynchronous = asynchronous, onApplied = onApplied, frameScope = scope)
            })
            val snapshot = AtomicReference(ChatSnapshot())
            var observer = scope.launch { repo.observe(key).collect { snapshot.set(it) } }
            try {
                awaitCondition { snapshot.get().history == h1 && snapshot.get().items == listOf(h1Item) }
                connection.events.emit(backlogEvent(key, h2, h2Item))
                awaitCondition { snapshot.get().history == h2 && snapshot.get().items == listOf(h2Item) }
                connection.events.emit(backlogEvent(key, h3, h3Item1))
                awaitCondition { snapshot.get().history == h3 && disk[key]?.history == h3 && disk[key]?.items == listOf(h3Item1) }
                assertEquals(1, keyEntries.get())
                observer.cancelAndJoin()
                repeat(4) { i ->
                    val filler = SessionKey("mac-1", "dc-filler-$asynchronous-$i"); val fillerHistory = "logical:filler-$i"
                    transport.fetch = { ItemsResponse(items = listOf(item(1, "f")), history = fillerHistory, fromSeq = 1, toSeq = 1, hasMore = false) }
                    val ready = AtomicReference(false)
                    val obs = scope.launch { repo.observe(filler).collect { if (it.verified && it.history == fillerHistory) ready.set(true) } }
                    awaitCondition { ready.get() }; obs.cancelAndJoin()
                }
                val h3Fetches = AtomicInteger(0)
                transport.fetch = { h3Fetches.incrementAndGet(); ItemsResponse(items = listOf(h3Item1), history = h3, fromSeq = 1, toSeq = 1, hasMore = false) }
                repo.applyDirectionClear(key, acceptedDirectionClearReceipt(2L, h2, 10, "2026-12-29T06:00:00Z"))
                assertEquals(2, keyEntries.get())
                assertEquals(h3, disk[key]?.history); assertEquals(listOf(h3Item1), disk[key]?.items)
                snapshot.set(ChatSnapshot()); observer = scope.launch { repo.observe(key).collect { snapshot.set(it) } }
                awaitCondition { h3Fetches.get() >= 1 && snapshot.get().verified && snapshot.get().history == h3 && snapshot.get().items == listOf(h3Item1) }
                assertEquals(0, snapshot.get().clearFloorSeq); assertEquals("2026-12-29T06:00:00Z", snapshot.get().clearFloorAt)
                connection.events.emit(ItemsEvent(key.machineId, key.sessionId, items = listOf(h3Item2), history = h3, fromSeq = 1, toSeq = 2, backlog = false))
                awaitCondition { snapshot.get().items == listOf(h3Item1, h3Item2) && snapshot.get().history == h3 }
                connection.events.emit(backlogEvent(key, h1, h1Item)); connection.events.emit(backlogEvent(key, h2, h2Item))
                delay(20)
                assertEquals(h3, snapshot.get().history); assertEquals(listOf(h3Item1, h3Item2), snapshot.get().items)
            } finally { observer.cancelAndJoin(); job.cancelAndJoin() }
        }
    }
}
