package persona.core.data

import java.io.IOException
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.DeltaEvent
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.ScreenEvent
import persona.core.contracts.SessionKey
import persona.core.contracts.TailBranch

class HubChatRepositoryDirectionClearRealtimeAndCancelTest {
    private val h1 = "logical:seg-1"
    private val h2 = "logical:seg-2"
    private val h1Items = listOf(
        Item("1#0", seq = 1, role = "user", kind = "text", text = "H1 question"),
        Item("2#0", seq = 2, role = "assistant", kind = "text", text = "H1 answer"),
    )
    private val postClearItem11 = Item("11#0", seq = 11, role = "user", kind = "text", text = "Post-clear prompt")

    @Test
    fun sameHistoryClearDropsDraftAllowsSamePrefixReplyAndTriggersSyncOnEnd() = runBlocking {
        val key = SessionKey("mac-1", "dir-rt-same-prefix")
        withObservedDirectionClearRepo(
            key = key,
            initialResponse = ItemsResponse(items = h1Items + postClearItem11, history = h1, fromSeq = 1, toSeq = 11, hasMore = false),
        ) { env ->
            awaitCondition { env.snapshot.get().history == h1 && env.snapshot.get().items.size == 3 }
            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "OK"))
            awaitCondition { env.snapshot.get().streamingItemIds.isNotEmpty() }

            env.repository.applyDirectionClear(key, acceptedDirectionClearReceipt(2L, h1, 10))
            assertEquals(listOf(postClearItem11.id), env.snapshot.get().items.map { it.id })
            assertTrue("Same-history clear must drop pre-clear draft", env.snapshot.get().streamingItemIds.isEmpty())

            val syncRequests = AtomicInteger(0)
            env.transport.fetch = {
                syncRequests.incrementAndGet()
                ItemsResponse(items = emptyList(), history = h1, fromSeq = 11, toSeq = 11, hasMore = false)
            }

            // A post-clear reply sharing the pre-clear draft prefix must render normally and sync on turn end.
            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "OK"))
            awaitCondition { env.snapshot.get().items.any { it.text == "OK" } }
            val firstRow = env.snapshot.get().items.first { it.text == "OK" }
            assertTrue(firstRow.seq > 10 && firstRow.id in env.snapshot.get().streamingItemIds)

            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "OK, done"))
            awaitCondition { env.snapshot.get().items.any { it.text == "OK, done" } }
            val grownRow = env.snapshot.get().items.first { it.text == "OK, done" }
            assertTrue(grownRow.seq > 10 && grownRow.id in env.snapshot.get().streamingItemIds)

            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, ""))
            awaitCondition { env.snapshot.get().streamingItemIds.isEmpty() && syncRequests.get() > 0 }
            assertTrue(env.snapshot.get().streamingItemIds.isEmpty())
            assertTrue("Turn-end delta must trigger requestSync", syncRequests.get() > 0)
        }
    }

    @Test
    fun inFlightDeltaAcrossClearAndRetiredHistoryDeltaAreRejected() = runBlocking {
        // Part 1: in-flight DeltaEvent queued on entry.lock before clearGeneration advances is dropped.
        val syncKey = SessionKey("mac-1", "dir-rt-inflight-gen")
        val syncEntered = AtomicReference<CompletableDeferred<Unit>?>(null)
        val syncGate = AtomicReference<CompletableDeferred<Unit>?>(null)
        withObservedDirectionClearRepo(
            key = syncKey,
            initialResponse = ItemsResponse(items = h1Items, history = h1, fromSeq = 1, toSeq = 2, hasMore = false),
            continuityFactory = { scope, chat, onApplied ->
                GatedContinuityAdapter(chat, asynchronous = false, onApplied, scope, syncEntered, syncGate)
            },
        ) { env ->
            awaitCondition { env.snapshot.get().history == h1 && env.snapshot.get().items.size == 2 }
            val entered = CompletableDeferred<Unit>().also { syncEntered.set(it) }
            val gate = CompletableDeferred<Unit>().also { syncGate.set(it) }
            val reloadJob = env.scope.launch { env.repository.retryLatest(syncKey) }
            withTimeout(5_000) { entered.await() }

            val clearJob = env.scope.launch { env.repository.applyDirectionClear(syncKey, acceptedDirectionClearReceipt(2L, h1, 10)) }
            val deltaJob = env.scope.launch { env.connection.events.emit(DeltaEvent(syncKey.machineId, syncKey.sessionId, "In-flight stale delta")) }
            gate.complete(Unit)
            withTimeout(5_000) { reloadJob.join(); clearJob.join(); deltaJob.join() }

            env.connection.events.emit(DeltaEvent(syncKey.machineId, syncKey.sessionId, "Fresh post-clear delta"))
            awaitCondition { env.snapshot.get().items.any { it.text == "Fresh post-clear delta" } }
            assertEquals(listOf("Fresh post-clear delta"), env.snapshot.get().items.map { it.text })
        }

        // Part 2: cross-history clear rejects retired-history DeltaEvent while switching and accepts target delta.
        val asyncKey = SessionKey("mac-1", "dir-rt-retired-history")
        val asyncEntered = AtomicReference<CompletableDeferred<Unit>?>(null)
        val asyncGate = AtomicReference<CompletableDeferred<Unit>?>(null)
        withObservedDirectionClearRepo(
            key = asyncKey,
            initialResponse = ItemsResponse(items = h1Items, history = h1, fromSeq = 1, toSeq = 2, hasMore = false),
            continuityFactory = { scope, chat, onApplied ->
                GatedContinuityAdapter(chat, asynchronous = true, onApplied, scope, asyncEntered, asyncGate)
            },
        ) { env ->
            awaitCondition { env.snapshot.get().history == h1 && env.snapshot.get().items.size == 2 }
            val entered = CompletableDeferred<Unit>().also { asyncEntered.set(it) }
            val gate = CompletableDeferred<Unit>().also { asyncGate.set(it) }
            val reloadJob = env.scope.launch { env.repository.retryLatest(asyncKey) }
            withTimeout(5_000) { entered.await() }

            val clearToH2 = env.scope.launch { env.repository.applyDirectionClear(asyncKey, acceptedDirectionClearReceipt(3L, h2, 20)) }
            env.connection.events.emit(DeltaEvent(asyncKey.machineId, asyncKey.sessionId, "Retired H1 delta"))
            gate.complete(Unit)
            withTimeout(5_000) { reloadJob.join(); clearToH2.join() }

            assertEquals(h2, env.snapshot.get().history)
            assertTrue(env.snapshot.get().items.isEmpty())
            env.connection.events.emit(DeltaEvent(asyncKey.machineId, asyncKey.sessionId, "Fresh H2 reply"))
            awaitCondition { env.snapshot.get().items.any { it.text == "Fresh H2 reply" } }
            assertTrue(env.snapshot.get().items.first { it.text == "Fresh H2 reply" }.seq > 20)
        }
    }

    @Test
    fun lateScreenEventsBeforeClearFloorAtAreRejectedAcrossSyncAsyncAndHistories() = runBlocking {
        for (asynchronous in listOf(false, true)) {
            val key = SessionKey("mac-1", "dir-rt-screen-$asynchronous")
            withObservedDirectionClearRepo(
                key = key,
                initialResponse = ItemsResponse(items = h1Items, history = h1, fromSeq = 1, toSeq = 2, hasMore = false),
                continuityFactory = { scope, chat, onApplied -> GatedContinuityAdapter(chat, asynchronous, onApplied, scope) },
            ) { env ->
                awaitCondition { env.snapshot.get().history == h1 && env.snapshot.get().items.size == 2 }
                env.connection.events.emit(ScreenEvent(key.machineId, key.sessionId, "Old screen", "working", "2026-12-29T05:59:50Z"))
                awaitCondition { env.snapshot.get().items.any { it.text == "Old screen" } }

                env.repository.applyDirectionClear(key, acceptedDirectionClearReceipt(2L, h1, 10, "2026-12-29T06:00:00Z"))
                assertTrue(env.snapshot.get().items.isEmpty())
                env.connection.events.emit(ScreenEvent(key.machineId, key.sessionId, "Late same-h", "working", "2026-12-29T05:59:59Z"))
                env.connection.events.emit(ScreenEvent(key.machineId, key.sessionId, "Late offset", "working", "2026-12-29T13:59:59+08:00"))
                delay(20)
                assertTrue(env.snapshot.get().items.isEmpty())
                env.connection.events.emit(ScreenEvent(key.machineId, key.sessionId, "Fresh same-h", "working", "2026-12-29T06:00:00Z"))
                awaitCondition { env.snapshot.get().items.any { it.text == "Fresh same-h" && it.seq > 10 } }

                env.repository.applyDirectionClear(key, acceptedDirectionClearReceipt(3L, h2, 20, "2026-12-29T06:05:00Z"))
                assertEquals(h2, env.snapshot.get().history)
                assertTrue(env.snapshot.get().items.isEmpty())
                env.connection.events.emit(ScreenEvent(key.machineId, key.sessionId, "Late cross-h", "working", "2026-12-29T06:04:59Z"))
                delay(20)
                assertTrue(env.snapshot.get().items.isEmpty())
                env.connection.events.emit(ScreenEvent(key.machineId, key.sessionId, "Fresh cross-h", "working", "2026-12-29T06:05:01Z"))
                awaitCondition { env.snapshot.get().items.any { it.text == "Fresh cross-h" && it.seq > 20 } }
            }
        }

        val base = DirectionClearBoundary.fromReceipt(acceptedDirectionClearReceipt(3L, h2, 20, "2026-12-29T06:05:00Z"), null)!!
        val advanced = base.advanceTo("logical:seg-3")
        assertEquals("2026-12-29T06:05:00Z", advanced.clearFloorAt)
        assertEquals(0, advanced.clearFloorSeq)
        assertTrue(advanced.rejectsScreenAt("2026-12-29T06:04:59Z"))
        assertFalse(advanced.rejectsScreenAt("2026-12-29T06:05:00Z"))
        assertFalse(advanced.rejectsScreenAt(null))
        assertFalse(advanced.rejectsScreenAt("not-a-timestamp"))
        assertEquals("2026-12-29T06:05:00Z", DirectionClearBoundary.fromReceipt(acceptedDirectionClearReceipt(4L, h2, 25, null), base)!!.clearFloorAt)
        assertEquals("2026-12-29T06:05:00Z", DirectionClearBoundary.fromReceipt(acceptedDirectionClearReceipt(5L, h2, 30, "2026-12-29T06:01:00Z"), base)!!.clearFloorAt)
    }

    @Test
    fun directionClearCancelledWhileAwaitingReadyStillCommitsAndPropagatesCancellation() = runBlocking {
        for (asynchronous in listOf(false, true)) {
            val key = SessionKey("mac-1", "dir-cancel-ready-$asynchronous")
            val loadStarted = CompletableDeferred<Unit>()
            val loadGate = CompletableDeferred<Unit>()
            val cache = GatedDirectionClearCache(CachedChat(h1Items, h1, 2, false), loadStarted, loadGate)
            withObservedDirectionClearRepo(
                key = key,
                initialResponse = ItemsResponse(items = h1Items, history = h1, fromSeq = 1, toSeq = 2, hasMore = false),
                cache = cache,
                continuityFactory = { scope, chat, onApplied -> GatedContinuityAdapter(chat, asynchronous, onApplied, scope) },
            ) { env ->
                withTimeout(5_000) { loadStarted.await() }
                var caught: Throwable? = null
                val clearJob = env.scope.launch {
                    try {
                        env.repository.applyDirectionClear(key, acceptedDirectionClearReceipt(3L, h2, 20))
                    } catch (cancelled: CancellationException) {
                        caught = cancelled
                        throw cancelled
                    }
                }
                clearJob.cancel()
                delay(15)
                loadGate.complete(Unit)
                withTimeout(5_000) { clearJob.join() }

                assertTrue(clearJob.isCancelled && caught is CancellationException)
                assertEquals(h2, env.snapshot.get().history)
                assertTrue(env.snapshot.get().items.isEmpty())
                assertEquals(20, env.snapshot.get().clearFloorSeq)
                assertEquals("2026-12-29T06:00:00Z", env.snapshot.get().clearFloorAt)
                assertEquals(CachedChat(emptyList(), h2, 20, false), cache.saved)
            }
        }
    }

    @Test
    fun asyncDirectionClearCompletesBarrierAndCacheSaveWhenCallerCancelledWhileWaiting() = runBlocking {
        val key = SessionKey("mac-1", "dir-cancel-async")
        val reloadEntered = AtomicReference<CompletableDeferred<Unit>?>(null)
        val reloadGate = AtomicReference<CompletableDeferred<Unit>?>(null)
        val restoreEntered = AtomicReference<CompletableDeferred<Unit>?>(null)
        val restoreGate = AtomicReference<CompletableDeferred<Unit>?>(null)
        val cache = FakeItemsCache(CachedChat(h1Items, h1, 2, false))
        withObservedDirectionClearRepo(
            key = key,
            initialResponse = ItemsResponse(items = h1Items, history = h1, fromSeq = 1, toSeq = 2, hasMore = false),
            cache = cache,
            continuityFactory = { scope, chat, onApplied ->
                GatedContinuityAdapter(chat, asynchronous = true, onApplied, scope, reloadEntered, reloadGate, restoreEntered, restoreGate)
            },
        ) { env ->
            awaitCondition { env.snapshot.get().history == h1 && env.snapshot.get().items.size == 2 }
            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "Pre-cancel draft"))
            awaitCondition { env.snapshot.get().streamingItemIds.isNotEmpty() }

            val enteredReload = CompletableDeferred<Unit>().also { reloadEntered.set(it) }
            val gateReload = CompletableDeferred<Unit>().also { reloadGate.set(it) }
            val reloadJob = env.scope.launch { env.repository.retryLatest(key) }
            withTimeout(5_000) { enteredReload.await() }
            val sameClearJob = env.scope.launch { env.repository.applyDirectionClear(key, acceptedDirectionClearReceipt(2L, h1, 10)) }
            awaitCondition { env.snapshot.get().streamingItemIds.isEmpty() }
            sameClearJob.cancel(); delay(15); gateReload.complete(Unit)
            withTimeout(5_000) { reloadJob.join(); sameClearJob.join() }

            assertTrue(sameClearJob.isCancelled && env.snapshot.get().items.isEmpty())
            assertEquals(h1 to 10, env.snapshot.get().history to env.snapshot.get().clearFloorSeq)
            assertEquals(CachedChat(emptyList(), h1, 10, false), cache.saved)

            val enteredRestore = CompletableDeferred<Unit>().also { restoreEntered.set(it) }
            val gateRestore = CompletableDeferred<Unit>().also { restoreGate.set(it) }
            val crossClearJob = env.scope.launch { env.repository.applyDirectionClear(key, acceptedDirectionClearReceipt(3L, h2, 20)) }
            withTimeout(5_000) { enteredRestore.await() }
            crossClearJob.cancel(); delay(15); gateRestore.complete(Unit)
            withTimeout(5_000) { crossClearJob.join() }

            assertTrue(crossClearJob.isCancelled && env.snapshot.get().items.isEmpty())
            assertEquals(h2 to 20, env.snapshot.get().history to env.snapshot.get().clearFloorSeq)
            assertEquals(CachedChat(emptyList(), h2, 20, false), cache.saved)
        }
    }

    @Test
    fun asyncStaleTailBranchesPageQueuedBeforeClearDoesNotLeakAfterFailedRefresh() = runBlocking {
        val key = SessionKey("mac-1", "dir-tail-branches-race")
        val reloadEntered = AtomicReference<CompletableDeferred<Unit>?>(null)
        val reloadGate = AtomicReference<CompletableDeferred<Unit>?>(null)
        val staleBranch = TailBranch(branchId = "br-stale", groupId = "bg-stale", anchorItemId = "2#0", kind = "rewind", itemCount = 1)
        withObservedDirectionClearRepo(
            key = key,
            initialResponse = ItemsResponse(items = h1Items + postClearItem11, history = h1, fromSeq = 1, toSeq = 11, hasMore = false),
            continuityFactory = { scope, chat, onApplied ->
                GatedContinuityAdapter(chat, asynchronous = true, onApplied, scope, reloadEntered, reloadGate)
            },
        ) { env ->
            awaitCondition { env.snapshot.get().history == h1 && env.snapshot.get().items.size == 3 }
            env.transport.fetch = {
                ItemsResponse(items = h1Items + postClearItem11, history = h1, fromSeq = 1, toSeq = 11, hasMore = false, tailBranches = listOf(staleBranch))
            }
            val entered = CompletableDeferred<Unit>().also { reloadEntered.set(it) }
            val gate = CompletableDeferred<Unit>().also { reloadGate.set(it) }
            val reloadJob = env.scope.launch { env.repository.retryLatest(key) }
            withTimeout(5_000) { entered.await() }

            val clearJob = env.scope.launch { env.repository.applyDirectionClear(key, acceptedDirectionClearReceipt(2L, h1, 10)) }
            gate.complete(Unit)
            withTimeout(5_000) { reloadJob.join(); clearJob.join() }

            env.transport.fetch = { throw IOException("simulated refresh failure") }
            env.repository.retryLatest(key)
            assertEquals(emptyList<TailBranch>(), env.snapshot.get().tailBranches)
            assertEquals(listOf(postClearItem11.id), env.snapshot.get().items.map { it.id })
        }
    }
}
