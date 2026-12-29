package persona.core.data

import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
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
}
