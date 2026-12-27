package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HeldAgentMessage
import persona.core.contracts.HubScope
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionRowEvent
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.spacepro.state.OptimisticMessage
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialTranscriptMutationNoticeKind
import persona.spacepro.state.projectTranscriptRows

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWithdrawalTest {
    private val session = Session("computer", "chat", assistant = true)
    private val request = HeldAgentMessage(id = "ABC", text = "Same text")
    private val other = session.copy(machineId = "other")
    private val held = OptimisticMessage("abc", request.text, OptimisticStatus.Held)

    private inner class Fixture(scope: CoroutineScope) : ChatActions, MessageTransport {
        val deletion = CompletableDeferred<Unit>()
        val post = CompletableDeferred<MessageTransportResult>()
        override val readyToSend = MutableStateFlow(true)
        override val supportsClientOps = true
        val controller = SpatialAppController(scope).also {
            it.installLiveTransportsForTest(HubScope("test", "one"), this, null, sessions = listOf(session, other))
            it.chatActionsOverrideForTest = this
        }
        val ui get() = controller.state.value
        val gen = controller.currentLifecycleGenForTest()

        fun showQueue(vararg rows: OptimisticMessage) {
            controller.setLiveStateForTest(gen) {
                it.copy(
                    sessions = listOf(session.copy(undelivered = listOf(request)), other),
                    optimisticMessages = mapOf(session.key to rows.toList(), other.key to listOf(held)),
                )
            }
        }

        override suspend fun send(request: MessageRequest): MessageTransportResult = post.await()
        override suspend fun isMuted(session: Session) = false
        override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
        override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
        override suspend fun deleteUndelivered(session: Session, messageId: String) = deletion.await()
    }

    @Test
    fun onlyConfirmedDeletionClearsTheScopedClientIdEvenWhenTextMatches() = runTest {
        for (status in listOf(OptimisticStatus.Held, OptimisticStatus.Kept)) {
            val f = Fixture(backgroundScope)
            val target = held.copy(status = status)
            val sibling = target.copy(clientMessageId = "other")
            f.showQueue(target, sibling)
            f.controller.deleteUndeliveredMessage(session.key, request.id, f.gen)
            runCurrent()
            assertEquals(listOf(target, sibling), f.ui.optimisticMessages[session.key])
            f.deletion.complete(Unit)
            runCurrent()
            assertEquals(listOf(sibling), f.ui.optimisticMessages[session.key])
            assertEquals(listOf(held), f.ui.optimisticMessages[other.key])
            assertEquals(SpatialTranscriptMutationNoticeKind.UndeliveredDeleted, f.ui.transcriptMutationsBySession[session.key]?.feedbackKind)
        }
    }

    @Test
    fun failedDeletionAndStaleCompletionLeaveTheBubbleAlone() = runTest {
        val refused = Fixture(backgroundScope)
        refused.showQueue(held)
        refused.controller.deleteUndeliveredMessage(session.key, request.id)
        refused.deletion.completeExceptionally(IllegalStateException("Busy"))
        runCurrent()
        assertNotNull(refused.ui.transcriptMutationsBySession[session.key]?.feedbackErrorKind)
        assertEquals(listOf(held), refused.ui.optimisticMessages[session.key])

        val switched = Fixture(backgroundScope)
        switched.showQueue(held)
        switched.controller.deleteUndeliveredMessage(session.key, request.id)
        runCurrent()
        switched.controller.setLiveStateForTest(switched.gen + 1L) { it }
        switched.deletion.complete(Unit)
        runCurrent()
        assertEquals(listOf(held), switched.ui.optimisticMessages[session.key])
    }

    @Test
    fun ordinaryDequeueKeepsThePendingBubbleUntilItsEcho() = runTest {
        val f = Fixture(backgroundScope)
        f.showQueue(held)
        f.controller.applyServerEventForTest(SessionRowEvent(session), expectedHubGen = f.gen)
        runCurrent()
        assertTrue(f.ui.sessionByKey.getValue(session.key).undelivered.isNullOrEmpty())
        assertEquals(listOf(held), f.ui.optimisticMessages[session.key])
        val echo = Item("transcript", 1, role = "user", kind = "text", text = held.text, clientMsgId = held.clientMessageId)
        val rows = projectTranscriptRows(listOf(echo), f.ui.optimisticMessages.getValue(session.key))
        assertEquals(echo.id, rows.single().stableId)
    }

    @Test
    fun deletingBeforePostReturnsCannotRecreateARecoverableDraft() = runTest {
        val f = Fixture(backgroundScope)
        f.controller.updateDraft(session.key, request.text)
        f.controller.sendMessage(session.key, request.text)
        runCurrent()
        val sending = f.ui.optimisticMessages.getValue(session.key).single()
        val row = request.copy(id = sending.clientMessageId)
        f.controller.applyServerEventForTest(
            SessionRowEvent(session.copy(undelivered = listOf(row))),
            expectedHubGen = f.gen,
        )
        f.controller.deleteUndeliveredMessage(session.key, row.id, f.gen)
        f.deletion.complete(Unit)
        runCurrent()
        assertTrue(f.ui.optimisticMessages[session.key].isNullOrEmpty())
        f.post.complete(MessageTransportResult.NoReceipt)
        runCurrent()
        assertTrue(f.ui.optimisticMessages[session.key].isNullOrEmpty())
        assertTrue(f.ui.drafts[session.key].isNullOrEmpty())
        assertEquals(0, f.controller.retryOpIdCountForTest())
    }
}
