package persona.core.data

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
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.DeltaEvent
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.DirectionClearResponse

class HubChatRepositoryDirectionClearRealtimeAndCancelTest {
    private val h1 = "logical:seg-1"
    private val h2 = "logical:seg-2"
    private val h1Items = listOf(
        Item("1#0", seq = 1, role = "user", kind = "text", text = "H1 question"),
        Item("2#0", seq = 2, role = "assistant", kind = "text", text = "H1 answer"),
    )
    private val postClearItem11 = Item("11#0", seq = 11, role = "user", kind = "text", text = "Post-clear prompt")

    @Test
    fun syncSameHistoryClearDropsDraftKeepsPostClearItemsAndGuardsLateDeltas() = runBlocking {
        val key = SessionKey("mac-1", "dir-rt-sync-same")
        withObservedRepo(
            key = key,
            initialResponse = ItemsResponse(items = h1Items + postClearItem11, history = h1, fromSeq = 1, toSeq = 11, hasMore = false),
        ) { env ->
            awaitUntil { env.snapshot.get().history == h1 && env.snapshot.get().items.size == 3 }
            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "Old sync stream"))
            awaitUntil { env.snapshot.get().streamingItemIds.isNotEmpty() }

            env.repository.applyDirectionClear(key, acceptedReceipt(2L, h1, 10))
            assertEquals(listOf(postClearItem11.id), env.snapshot.get().items.map { it.id })
            assertTrue("Same-history clear must drop pre-clear draft", env.snapshot.get().streamingItemIds.isEmpty())

            // Delayed chunks from retired stream and retired recorded reply must not resurrect a draft.
            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "Old sync stream continues"))
            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "H1 answer tail"))
            delay(20)
            assertEquals(listOf(postClearItem11.id), env.snapshot.get().items.map { it.id })
            assertTrue(env.snapshot.get().streamingItemIds.isEmpty())

            // Fresh post-clear delta renders normally above clearFloorSeq.
            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "Fresh sync reply"))
            awaitUntil { env.snapshot.get().items.any { it.text == "Fresh sync reply" } }
            val liveRow = env.snapshot.get().items.first { it.text == "Fresh sync reply" }
            assertTrue(liveRow.seq > 10)
            assertTrue(liveRow.id in env.snapshot.get().streamingItemIds)
        }
    }

    @Test
    fun syncCrossHistoryClearRejectsLateOldStreamAndAllowsPostClearDelta() = runBlocking {
        val key = SessionKey("mac-1", "dir-rt-sync-cross")
        withObservedRepo(
            key = key,
            initialResponse = ItemsResponse(items = h1Items, history = h1, fromSeq = 1, toSeq = 2, hasMore = false),
        ) { env ->
            awaitUntil { env.snapshot.get().history == h1 && env.snapshot.get().items.size == 2 }
            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "Old H1 draft"))
            awaitUntil { env.snapshot.get().streamingItemIds.isNotEmpty() }

            env.repository.applyDirectionClear(key, acceptedReceipt(3L, h2, 10))
            assertEquals(h2, env.snapshot.get().history)
            assertTrue(env.snapshot.get().items.isEmpty())
            assertTrue(env.snapshot.get().streamingItemIds.isEmpty())

            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "Old H1 draft tail"))
            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "H1 answer"))
            delay(20)
            assertTrue("Cross-history late deltas must not resurrect old drafts", env.snapshot.get().items.isEmpty())
            assertTrue(env.snapshot.get().streamingItemIds.isEmpty())

            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "Fresh H2 reply"))
            awaitUntil { env.snapshot.get().items.any { it.text == "Fresh H2 reply" } }
            val liveRow = env.snapshot.get().items.first { it.text == "Fresh H2 reply" }
            assertEquals(h2, env.snapshot.get().history)
            assertTrue(liveRow.seq > 10)
            assertTrue(liveRow.id in env.snapshot.get().streamingItemIds)
        }
    }

    @Test
    fun asyncClearDropsDraftRejectsSameAndCrossHistoryLateDeltasAndAllowsPostClearDelta() = runBlocking {
        val key = SessionKey("mac-1", "dir-rt-async")
        val reloadEntered = AtomicReference<CompletableDeferred<Unit>?>(null)
        val reloadGate = AtomicReference<CompletableDeferred<Unit>?>(null)
        withObservedRepo(
            key = key,
            initialResponse = ItemsResponse(items = h1Items, history = h1, fromSeq = 1, toSeq = 2, hasMore = false),
            continuityFactory = { scope, chat, onApplied ->
                GatedAsyncAdapter(chat, onApplied, scope, reloadEntered = reloadEntered, reloadGate = reloadGate)
            },
        ) { env ->
            awaitUntil { env.snapshot.get().history == h1 && env.snapshot.get().items.size == 2 }
            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "Old async draft"))
            awaitUntil { env.snapshot.get().streamingItemIds.isNotEmpty() }

            // Same-history async clear drops draft immediately and rejects late same-stream delta.
            env.repository.applyDirectionClear(key, acceptedReceipt(2L, h1, 10))
            assertTrue(env.snapshot.get().items.isEmpty())
            assertTrue(env.snapshot.get().streamingItemIds.isEmpty())
            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "Old async draft tail"))
            delay(20)
            assertTrue(env.snapshot.get().items.isEmpty())

            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "Post-clear H1 draft"))
            awaitUntil { env.snapshot.get().items.any { it.text == "Post-clear H1 draft" } }
            assertTrue(env.snapshot.get().items.first { it.text == "Post-clear H1 draft" }.seq > 10)

            // Cross-history clear paused on entry.inputs rejects any retired-history delta before switch completes.
            val entered = CompletableDeferred<Unit>().also { reloadEntered.set(it) }
            val gate = CompletableDeferred<Unit>().also { reloadGate.set(it) }
            val reloadJob = env.scope.launch { env.repository.retryLatest(key) }
            withTimeout(5_000) { entered.await() }

            val clearToH2 = env.scope.launch { env.repository.applyDirectionClear(key, acceptedReceipt(3L, h2, 20)) }
            delay(15)
            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "Retired H1 delta while waiting"))
            gate.complete(Unit)
            withTimeout(5_000) { reloadJob.join(); clearToH2.join() }

            assertEquals(h2, env.snapshot.get().history)
            assertTrue(env.snapshot.get().items.isEmpty())
            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "Post-clear H1 draft tail"))
            delay(20)
            assertTrue(env.snapshot.get().items.isEmpty())

            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "Fresh H2 async reply"))
            awaitUntil { env.snapshot.get().items.any { it.text == "Fresh H2 async reply" } }
            assertTrue(env.snapshot.get().items.first { it.text == "Fresh H2 async reply" }.seq > 20)
        }
    }

    @Test
    fun asyncDirectionClearCompletesBarrierAndCacheSaveWhenCallerCancelledWhileWaiting() = runBlocking {
        val key = SessionKey("mac-1", "dir-cancel-async")
        val reloadEntered = AtomicReference<CompletableDeferred<Unit>?>(null)
        val reloadGate = AtomicReference<CompletableDeferred<Unit>?>(null)
        val restoreEntered = AtomicReference<CompletableDeferred<Unit>?>(null)
        val restoreGate = AtomicReference<CompletableDeferred<Unit>?>(null)
        withObservedRepo(
            key = key,
            initialResponse = ItemsResponse(items = h1Items, history = h1, fromSeq = 1, toSeq = 2, hasMore = false),
            initialCache = CachedChat(h1Items, h1, 2, false),
            continuityFactory = { scope, chat, onApplied ->
                GatedAsyncAdapter(chat, onApplied, scope, reloadEntered, reloadGate, restoreEntered, restoreGate)
            },
        ) { env ->
            awaitUntil { env.snapshot.get().history == h1 && env.snapshot.get().items.size == 2 }
            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "Pre-cancel draft"))
            awaitUntil { env.snapshot.get().streamingItemIds.isNotEmpty() }

            // Phase 1: cancel caller while same-history clear waits on entry.inputs held by Reload(H1).
            val enteredReload = CompletableDeferred<Unit>().also { reloadEntered.set(it) }
            val gateReload = CompletableDeferred<Unit>().also { reloadGate.set(it) }
            val reloadJob = env.scope.launch { env.repository.retryLatest(key) }
            withTimeout(5_000) { enteredReload.await() }

            val sameClearJob = env.scope.launch { env.repository.applyDirectionClear(key, acceptedReceipt(2L, h1, 10)) }
            awaitUntil { env.snapshot.get().streamingItemIds.isEmpty() }
            sameClearJob.cancel()
            delay(15)
            gateReload.complete(Unit)
            withTimeout(5_000) { reloadJob.join(); sameClearJob.join() }

            assertTrue(sameClearJob.isCancelled)
            assertEquals(h1, env.snapshot.get().history)
            assertTrue(env.snapshot.get().items.isEmpty())
            assertEquals(10, env.snapshot.get().clearFloorSeq)
            assertEquals(CachedChat(emptyList(), h1, 10, false), env.cache.saved)

            // Phase 2: cancel caller while cross-history clear waits on Input.Restore acknowledgement.
            val enteredRestore = CompletableDeferred<Unit>().also { restoreEntered.set(it) }
            val gateRestore = CompletableDeferred<Unit>().also { restoreGate.set(it) }
            val crossClearJob = env.scope.launch { env.repository.applyDirectionClear(key, acceptedReceipt(3L, h2, 20)) }
            withTimeout(5_000) { enteredRestore.await() }
            crossClearJob.cancel()
            delay(15)
            gateRestore.complete(Unit)
            withTimeout(5_000) { crossClearJob.join() }

            assertTrue(crossClearJob.isCancelled)
            assertEquals(h2, env.snapshot.get().history)
            assertTrue("Cancelled caller must still finish clearing memory snapshot", env.snapshot.get().items.isEmpty())
            assertEquals(20, env.snapshot.get().clearFloorSeq)
            assertEquals(CachedChat(emptyList(), h2, 20, false), env.cache.saved)
        }
    }

    private class TestEnv(
        val scope: CoroutineScope,
        val cache: FakeItemsCache,
        val connection: FakeConnection,
        val repository: HubChatRepository,
        val snapshot: AtomicReference<ChatSnapshot>,
    )

    private suspend fun withObservedRepo(
        key: SessionKey,
        initialResponse: ItemsResponse,
        initialCache: CachedChat = CachedChat(),
        continuityFactory: (CoroutineScope, String, (ContinuityAdapter.Applied) -> Unit) -> ContinuityAdapter =
            { _, chat, _ -> KotlinContinuityAdapter(chat) },
        block: suspend (TestEnv) -> Unit,
    ) {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val cache = FakeItemsCache(initialCache)
        val connection = FakeConnection()
        val transport = FakeChatTransport().apply { fetch = { initialResponse } }
        val repository = HubChatRepository(
            transport = transport,
            connection = connection,
            cache = cache,
            sessions = FakeSessions(),
            scope = scope,
            continuityFactory = { chat, onApplied -> continuityFactory(scope, chat, onApplied) },
        )
        val snapshot = AtomicReference(ChatSnapshot())
        val observer = scope.launch { repository.observe(key).collect { snapshot.set(it) } }
        try {
            block(TestEnv(scope, cache, connection, repository, snapshot))
        } finally {
            observer.cancelAndJoin()
            job.cancelAndJoin()
        }
    }

    private suspend fun awaitUntil(predicate: () -> Boolean) = withTimeout(5_000) { while (!predicate()) delay(1) }

    private fun acceptedReceipt(epoch: Long, history: String, clearFloorSeq: Int) = DirectionClearResponse(
        operationId = "op-rt-$epoch",
        epoch = epoch,
        phase = DirectionClearResponse.PHASE_ACCEPTED,
        history = history,
        clearFloorSeq = clearFloorSeq,
        clearFloorAt = "2026-12-29T06:00:00Z",
    )

    private class GatedAsyncAdapter(
        chat: String,
        private val onApplied: (ContinuityAdapter.Applied) -> Unit,
        private val frameScope: CoroutineScope,
        private val reloadEntered: AtomicReference<CompletableDeferred<Unit>?> = AtomicReference(null),
        private val reloadGate: AtomicReference<CompletableDeferred<Unit>?> = AtomicReference(null),
        private val restoreEntered: AtomicReference<CompletableDeferred<Unit>?> = AtomicReference(null),
        private val restoreGate: AtomicReference<CompletableDeferred<Unit>?> = AtomicReference(null),
    ) : ContinuityAdapter {
        private val delegate = KotlinContinuityAdapter(chat)
        override val state get() = delegate.state
        override val behind get() = delegate.behind
        override val asynchronous get() = true

        override suspend fun accept(input: ContinuityAdapter.Input, operation: Long?): ContinuityAdapter.Applied? {
            if (input is ContinuityAdapter.Input.Reload) {
                reloadEntered.getAndSet(null)?.complete(Unit)
                reloadGate.getAndSet(null)?.await()
            }
            val applied = delegate.accept(input, operation)
            val op = operation?.let { ContinuityAdapter.Operation(it, applied.requests, input.isContent, input.isFillResponse) }
            val frame = applied.copy(
                operations = listOfNotNull(op),
                reloadApplied = input is ContinuityAdapter.Input.Reload || input is ContinuityAdapter.Input.Latest,
                afterApplied = input is ContinuityAdapter.Input.After,
                contentApplied = input.isContent,
                stateChanged = true,
            )
            val gate = if (input is ContinuityAdapter.Input.Restore) restoreGate.getAndSet(null) else null
            if (gate != null) {
                restoreEntered.getAndSet(null)?.complete(Unit)
                frameScope.launch { gate.await(); onApplied(frame) }
            } else {
                onApplied(frame)
            }
            return null
        }
    }
}
