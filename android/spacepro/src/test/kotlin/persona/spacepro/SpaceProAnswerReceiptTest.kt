package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AnswerDelivery
import persona.core.contracts.DialogOption
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.ScreenDialog
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.CodexAnswerGoneException
import persona.core.contracts.api.CodexAnswerUnconfirmedException
import persona.core.contracts.api.InteractionPromptChangedException
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.ResolveOutcome
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerDraft
import persona.spacepro.state.SpatialApprovalAndReviewCoordinator
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.withPendingInteractions

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProAnswerReceiptTest {
    private val prompt = Interaction(
        id = "choice", machineId = "computer", sessionId = "chat", kind = "screen",
        createdAt = "2026-12-20T00:00:00Z",
        dialog = ScreenDialog(question = "Select a color", rev = "one", options = listOf(DialogOption("a", "Blue"))),
    )
    private val second = prompt.copy(dialog = requireNotNull(prompt.dialog).copy(rev = "two"))

    private inner class Fixture(scope: CoroutineScope) : ChatTransport {
        val answer = CompletableDeferred<ResolveOutcome>()
        val refresh = CompletableDeferred<List<Interaction>>()
        var calls = 0
        var reads = 0
        var hub = HubScope("test", "one")
        val recorded = mutableListOf<Interaction>()
        val state = MutableStateFlow(SpatialUiState(pendingInteractions = listOf(prompt)))
        private val coordinator = SpatialApprovalAndReviewCoordinator(
            hubStorageLock = Any(), state = state, defaultScope = scope,
            currentGenLocked = { 1L }, activeScopeLocked = { scope }, activeHubScopeLocked = { hub },
            activeChatTransportLocked = { this }, activeReviewApiLocked = { null },
            onInteractionResolved = { id, _, _, _, _, _ ->
                val ui = state.value
                state.value = ui.withPendingInteractions(ui.pendingInteractions.filterNot { it.id == id })
            },
            onFormUpdatedLocked = { recorded += it },
        )

        fun send() = coordinator.resolveInteraction(prompt, AnswerAction.ScreenOption, AnswerDraft(option = "a"), 1L)
        override suspend fun machines(): List<Machine> = emptyList()
        override suspend fun sessions(): List<Session> = emptyList()
        override suspend fun interactions(): List<Interaction> {
            reads++
            return refresh.await()
        }
        override suspend fun items(session: SessionKey, query: ItemsQuery) = ItemsResponse()
        override suspend fun fullItem(session: SessionKey, itemId: String): Item = error("unused")
        override suspend fun image(session: SessionKey, itemId: String): ByteArray = error("unused")
        override suspend fun resolve(id: String, resolution: Resolution) = error("use the displayed occurrence")
        override suspend fun resolveOccurrence(
            interaction: Interaction, resolution: Resolution, handoffCard: Boolean,
        ): ResolveOutcome {
            calls++
            return answer.await()
        }
    }

    @Test
    fun unconfirmedExceptionLocksEveryCopyBeforeReleasingTheRequest() = runTest {
        val f = Fixture(this)
        f.send()
        runCurrent()
        val renamed = prompt.copy(sessionTitle = "Updated")
        f.state.value = f.state.value.withPendingInteractions(listOf(renamed))
        assertTrue(f.answer.completeExceptionally(CodexAnswerUnconfirmedException()))
        runCurrent()
        val expected = renamed.copy(answerDelivery = AnswerDelivery.Unconfirmed.wire)
        assertEquals(expected, f.state.value.pendingInteractions.single())
        assertEquals(expected, f.recorded.single())
        assertTrue(f.state.value.resolvingInteractionIds.isEmpty())
        assertNotNull(f.state.value.bannerNotice)
        f.send()
        runCurrent()
        assertEquals(1, f.calls)
        assertEquals(0, f.reads)
    }

    @Test
    fun aLaterLiveDeliveryOrNewRevisionWinsOverTheError() = runTest {
        for (next in listOf(second, prompt.copy(answerDelivery = AnswerDelivery.Queued.wire))) {
            val f = Fixture(this)
            f.send()
            runCurrent()
            f.state.value = f.state.value.withPendingInteractions(listOf(next))
            assertTrue(f.answer.completeExceptionally(CodexAnswerUnconfirmedException()))
            runCurrent()
            assertEquals(next, f.state.value.pendingInteractions.single())
            assertTrue(f.recorded.isEmpty())
            assertNull(f.state.value.bannerNotice)
        }
    }

    @Test
    fun aChangedPromptRefreshesOnlyTheRefusedCard() = runTest {
        val f = Fixture(this)
        f.send()
        assertTrue(f.answer.completeExceptionally(InteractionPromptChangedException()))
        runCurrent()
        assertEquals(1, f.reads)
        val other = prompt.copy(id = "other")
        f.state.value = f.state.value.withPendingInteractions(listOf(prompt, other))
        assertTrue(f.refresh.complete(listOf(second)))
        runCurrent()
        assertEquals(listOf(second, other), f.state.value.pendingInteractions)
        assertEquals(second, f.recorded.single())
        f.send()
        runCurrent()
        assertEquals(1, f.calls)
    }

    @Test
    fun goneCannotBeResurrectedByAnOldSnapshotOrFailureToRefresh() = runTest {
        for (offline in listOf(true, false)) {
            val f = Fixture(this)
            f.send()
            assertTrue(f.answer.completeExceptionally(CodexAnswerGoneException()))
            if (offline) assertTrue(f.refresh.completeExceptionally(IllegalStateException("offline")))
            else assertTrue(f.refresh.complete(listOf(prompt)))
            runCurrent()
            assertEquals(1, f.reads)
            assertTrue(f.state.value.pendingInteractions.isEmpty())
            assertTrue(f.recorded.isEmpty())
            assertNotNull(f.state.value.bannerNotice)
        }
    }

    @Test
    fun aRefreshCannotReplaceANewerOccurrenceOrAReplacementServer() = runTest {
        for (swapped in listOf(true, false)) {
            val f = Fixture(this)
            f.send()
            assertTrue(f.answer.completeExceptionally(InteractionPromptChangedException()))
            runCurrent()
            assertEquals(1, f.reads)
            if (swapped) f.hub = HubScope("other", "two")
            val live = if (swapped) prompt else prompt.copy(createdAt = "2026-12-20T00:01:00Z")
            f.state.value = SpatialUiState(pendingInteractions = listOf(live))
            assertTrue(f.refresh.complete(listOf(second)))
            runCurrent()
            assertEquals(listOf(live), f.state.value.pendingInteractions)
            assertTrue(f.recorded.isEmpty())
        }
    }
}
