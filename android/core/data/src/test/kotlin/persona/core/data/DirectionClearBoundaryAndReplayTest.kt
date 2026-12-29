package persona.core.data

import java.io.IOException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.DeltaEvent
import persona.core.contracts.Item
import persona.core.contracts.ItemsEvent
import persona.core.contracts.ItemsResponse
import persona.core.contracts.SessionKey
import persona.core.contracts.TailBranch

class DirectionClearBoundaryAndReplayTest {
    private val h1 = "logical:seg-1"
    private val h2 = "logical:seg-2"
    private val h3 = "logical:seg-3"

    private fun item(seq: Int, text: String = "msg-$seq") =
        Item("$seq#0", seq = seq, role = "assistant", kind = "text", text = text)

    private class ToggleFailCache(
        private val initial: CachedChat = CachedChat(),
        @Volatile var failSaves: Boolean = false,
    ) : ChatItemsCache {
        @Volatile var saved: CachedChat = initial
        override suspend fun load(session: SessionKey): CachedChat = initial
        override suspend fun save(session: SessionKey, snapshot: CachedChat) {
            if (failSaves) throw IOException("disk full")
            saved = snapshot
        }
    }

    @Test
    fun sanitizePreservesHasMoreAcrossGappedMixedPageAndClearsAtFloor() {
        val boundary = DirectionClearBoundary(epoch = 2L, history = h1, clearFloorSeq = 10, clearFloorAt = null)
        val pre1 = item(1)
        val pre10 = item(10)
        val post11 = item(11)
        val post100 = item(100)

        val gappedState = ContinuityAdapter.State(
            items = listOf(pre1, post100),
            history = h1,
            covered = 100,
            hasMore = true,
            loadedOnce = true,
        )
        val sanitizedGappedState = boundary.sanitize(gappedState)
        assertEquals(listOf(post100), sanitizedGappedState.items)
        assertEquals(true, sanitizedGappedState.hasMore)

        val gappedCached = CachedChat(items = listOf(pre1, post100), history = h1, covered = 100, hasMore = true)
        val sanitizedGappedCached = boundary.sanitize(gappedCached)
        assertEquals(listOf(post100), sanitizedGappedCached.items)
        assertEquals(true, sanitizedGappedCached.hasMore)

        val adjacentState = gappedState.copy(items = listOf(pre1, post11), covered = 11)
        assertEquals(listOf(post11), boundary.sanitize(adjacentState).items)
        assertEquals(false, boundary.sanitize(adjacentState).hasMore)

        val adjacentCached = gappedCached.copy(items = listOf(pre1, post11), covered = 11)
        assertEquals(listOf(post11), boundary.sanitize(adjacentCached).items)
        assertEquals(false, boundary.sanitize(adjacentCached).hasMore)

        val emptyAfterFilterState = gappedState.copy(items = listOf(pre1, pre10), covered = 10)
        assertTrue(boundary.sanitize(emptyAfterFilterState).items.isEmpty())
        assertEquals(false, boundary.sanitize(emptyAfterFilterState).hasMore)

        val emptyAfterFilterCached = gappedCached.copy(items = listOf(pre1, pre10), covered = 10)
        assertTrue(boundary.sanitize(emptyAfterFilterCached).items.isEmpty())
        assertEquals(false, boundary.sanitize(emptyAfterFilterCached).hasMore)

        val adjacentOlder = boundary.sanitizeOlder(h1, listOf(post11), hasMore = true)
        assertEquals(listOf(post11), adjacentOlder.items)
        assertFalse(adjacentOlder.hasMore)
    }

    @Test
    fun loadOlderSyncAndAsyncKeepHasOlderUntilFloorAndClearOnHit() = runBlocking {
        verifyLoadOlderAcrossClearFloor(asynchronous = false)
        verifyLoadOlderAcrossClearFloor(asynchronous = true)
    }

    private suspend fun verifyLoadOlderAcrossClearFloor(asynchronous: Boolean) {
        val key = SessionKey("mac-1", "dc-older-${if (asynchronous) "async" else "sync"}")
        val cache = FakeItemsCache(CachedChat())
        val pre1 = item(1)
        val pre9 = item(9)
        val pre10 = item(10)
        val post15 = item(15)
        val post50 = item(50)
        val post100 = item(100)
        withObservedDirectionClearRepo(
            key = key,
            initialResponse = ItemsResponse(items = listOf(pre1, post100), history = h1, fromSeq = 1, toSeq = 100, hasMore = true),
            cache = cache,
            continuityFactory = { scope, chat, onApplied ->
                GatedContinuityAdapter(chat, asynchronous = asynchronous, onApplied = onApplied, frameScope = scope)
            },
        ) { env ->
            awaitCondition { env.snapshot.get().history == h1 && env.snapshot.get().items.size == 2 }
            env.repository.applyDirectionClear(key, acceptedDirectionClearReceipt(epoch = 2L, history = h1, clearFloorSeq = 10))
            awaitCondition { env.snapshot.get().items == listOf(post100) && env.snapshot.get().hasOlder }
            assertEquals(true, cache.saved.hasMore)

            env.transport.fetch = { query ->
                when (query.beforeSeq) {
                    100 -> ItemsResponse(items = listOf(post50), history = h1, fromSeq = 50, toSeq = 50, hasMore = true)
                    50 -> ItemsResponse(items = listOf(pre9, pre10, post15), history = h1, fromSeq = 9, toSeq = 15, hasMore = true)
                    else -> ItemsResponse(items = listOf(post100), history = h1, fromSeq = 100, toSeq = 100, hasMore = true)
                }
            }

            env.repository.loadOlder(key)
            awaitCondition { env.snapshot.get().items == listOf(post50, post100) }
            assertTrue("Older page above floor must keep hasOlder", env.snapshot.get().hasOlder)

            env.repository.loadOlder(key)
            awaitCondition { env.snapshot.get().items == listOf(post15, post50, post100) && !env.snapshot.get().hasOlder }
            assertFalse("Older page hitting floor must clear hasOlder", env.snapshot.get().hasOlder)
            assertEquals(listOf(post15, post50, post100), cache.saved.items)
            assertEquals(false, cache.saved.hasMore)
        }
    }

    @Test
    fun replayOfOldReceiptAfterAdvanceToSuccessorHistoryIsRejected() = runBlocking {
        val h2Receipt = acceptedDirectionClearReceipt(epoch = 3L, history = h2, clearFloorSeq = 10)
        val b2 = DirectionClearBoundary.fromReceipt(h2Receipt, previous = null, previousHistory = h1)!!
        val b3 = b2.advanceTo(h3)
        assertNull(DirectionClearBoundary.fromReceipt(h2Receipt, previous = b3, previousHistory = h3))

        verifyReplayAfterAdvanceRejected(asynchronous = false)
        verifyReplayAfterAdvanceRejected(asynchronous = true)
    }

    private suspend fun verifyReplayAfterAdvanceRejected(asynchronous: Boolean) {
        val key = SessionKey("mac-1", "dc-advance-replay-${if (asynchronous) "async" else "sync"}")
        val h3Item = item(1, "H3 successor message")
        val h2Receipt = acceptedDirectionClearReceipt(epoch = 3L, history = h2, clearFloorSeq = 10)
        withObservedDirectionClearRepo(
            key = key,
            initialResponse = ItemsResponse(items = listOf(item(1, "H1 old")), history = h1, fromSeq = 1, toSeq = 1, hasMore = false),
            continuityFactory = { scope, chat, onApplied ->
                GatedContinuityAdapter(chat, asynchronous = asynchronous, onApplied = onApplied, frameScope = scope)
            },
        ) { env ->
            awaitCondition { env.snapshot.get().history == h1 && env.snapshot.get().items.size == 1 }
            env.repository.applyDirectionClear(key, h2Receipt)
            awaitCondition { env.snapshot.get().history == h2 && env.snapshot.get().items.isEmpty() }

            env.transport.fetch = { ItemsResponse(items = listOf(h3Item), history = h3, fromSeq = 1, toSeq = 1, hasMore = false) }
            env.connection.events.emit(
                ItemsEvent(
                    machineId = key.machineId,
                    sessionId = key.sessionId,
                    items = listOf(h3Item),
                    history = h3,
                    fromSeq = 1,
                    toSeq = 1,
                    backlog = true,
                    hasMore = false,
                ),
            )
            awaitCondition { env.snapshot.get().history == h3 && env.snapshot.get().items == listOf(h3Item) }

            env.repository.applyDirectionClear(key, h2Receipt)
            assertEquals(h3, env.snapshot.get().history)
            assertEquals(listOf(h3Item), env.snapshot.get().items)
        }
    }

    @Test
    fun idempotentReplayAfterCacheSaveFailurePersistsWithoutResettingLiveDraft() = runBlocking {
        verifyIdempotentReplayPreservesLiveDraft(asynchronous = false)
        verifyIdempotentReplayPreservesLiveDraft(asynchronous = true)
    }

    private suspend fun verifyIdempotentReplayPreservesLiveDraft(asynchronous: Boolean) {
        val key = SessionKey("mac-1", "dc-replay-draft-${if (asynchronous) "async" else "sync"}")
        val cache = ToggleFailCache(failSaves = false)
        val receipt = acceptedDirectionClearReceipt(epoch = 3L, history = h2, clearFloorSeq = 10)
        withObservedDirectionClearRepo(
            key = key,
            initialResponse = ItemsResponse(items = listOf(item(1, "H1 old")), history = h1, fromSeq = 1, toSeq = 1, hasMore = false),
            cache = cache,
            continuityFactory = { scope, chat, onApplied ->
                GatedContinuityAdapter(chat, asynchronous = asynchronous, onApplied = onApplied, frameScope = scope)
            },
        ) { env ->
            awaitCondition { env.snapshot.get().history == h1 && env.snapshot.get().items.size == 1 }
            cache.failSaves = true
            val err = runCatching { env.repository.applyDirectionClear(key, receipt) }.exceptionOrNull()
            assertTrue("First apply must propagate cache save failure", err is IOException)
            assertFalse("Failed clear save must not update disk cache", cache.saved.history == h2)
            awaitCondition { env.snapshot.get().history == h2 && env.snapshot.get().items.isEmpty() }

            env.connection.events.emit(DeltaEvent(key.machineId, key.sessionId, "Live post-clear reply"))
            awaitCondition {
                env.snapshot.get().items.any { it.text == "Live post-clear reply" } &&
                    env.snapshot.get().streamingItemIds.isNotEmpty()
            }

            cache.failSaves = false
            env.repository.applyDirectionClear(key, receipt)

            assertEquals(CachedChat(emptyList(), h2, 10, false), cache.saved)
            assertTrue("Replay must keep live draft streaming", env.snapshot.get().streamingItemIds.isNotEmpty())
            assertTrue(
                "Replay must preserve live draft content",
                env.snapshot.get().items.any { it.text == "Live post-clear reply" },
            )
        }
    }

    @Test
    fun syncStaleTailBranchesMixedPageStartedBeforeClearDoesNotLeakAfterFailedRefresh() = runBlocking {
        val key = SessionKey("mac-1", "dc-sync-tail-branches-race")
        val pre1 = item(1, "H1 question")
        val pre2 = item(2, "H1 answer")
        val post11 = item(11, "Post-clear prompt")
        val staleBranch = TailBranch(branchId = "br-stale", groupId = "bg-stale", anchorItemId = "2#0", kind = "rewind", itemCount = 1)
        withObservedDirectionClearRepo(
            key = key,
            initialResponse = ItemsResponse(items = listOf(pre1, pre2), history = h1, fromSeq = 1, toSeq = 2, hasMore = false),
            continuityFactory = { scope, chat, onApplied ->
                GatedContinuityAdapter(chat, asynchronous = false, onApplied = onApplied, frameScope = scope)
            },
        ) { env ->
            awaitCondition { env.snapshot.get().history == h1 && env.snapshot.get().items.size == 2 }
            val fetchEntered = CompletableDeferred<Unit>()
            val fetchGate = CompletableDeferred<Unit>()
            env.transport.fetch = {
                fetchEntered.complete(Unit)
                fetchGate.await()
                ItemsResponse(
                    items = listOf(pre1, pre2, post11),
                    history = h1,
                    fromSeq = 1,
                    toSeq = 11,
                    hasMore = false,
                    tailBranches = listOf(staleBranch),
                )
            }
            val reloadJob = env.scope.launch { env.repository.retryLatest(key) }
            withTimeout(5_000) { fetchEntered.await() }

            env.repository.applyDirectionClear(key, acceptedDirectionClearReceipt(epoch = 2L, history = h1, clearFloorSeq = 10))
            assertTrue(env.snapshot.get().items.isEmpty())
            fetchGate.complete(Unit)
            withTimeout(5_000) { reloadJob.join() }

            assertEquals(listOf(post11.id), env.snapshot.get().items.map { it.id })
            assertEquals(emptyList<TailBranch>(), env.snapshot.get().tailBranches)

            env.transport.fetch = { throw IOException("simulated refresh failure") }
            env.repository.retryLatest(key)
            assertEquals(emptyList<TailBranch>(), env.snapshot.get().tailBranches)
            assertEquals(listOf(post11.id), env.snapshot.get().items.map { it.id })
        }
    }
}
