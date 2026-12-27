package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.MessageSendStateEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.spacepro.state.AgentQuickFilter
import persona.spacepro.state.OptimisticMessage
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.SpatialServerEventProjection
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SubwindowTab
import persona.spacepro.state.TranscriptRow
import persona.spacepro.state.projectTranscriptRows
import persona.spacepro.ui.initialAgentTab
import persona.spacepro.ui.recentSidebarRows

class SpaceProCockpitNavigationTest {
    private val sessions = List(10) { Session("computer", "chat-$it", title = "Conversation $it", assistant = true) }
    private val request = Interaction(id = "ask", machineId = "computer", sessionId = "chat-8", kind = "question")

    @Test
    fun recentSliceKeepsActiveAndWaitingRowsInOrderWithoutMirrorsOrDuplication() {
        val ui = SpatialUiState(
            sessions = sessions,
            pendingInteractions = listOf(
                request,
                request.copy(id = "second"),
                request.copy(id = "copy", sessionId = "chat-6", mirrorOf = request.id),
                request.copy(id = "held", sessionId = "chat-7", kind = "permission", delegating = true),
            ),
        )
        assertEquals(
            sessions.take(6) + sessions.takeLast(2),
            ui.recentSidebarRows(sessions, limit = 6, selected = sessions.last().key),
        )
        assertEquals(
            sessions.take(6) + sessions[8],
            ui.recentSidebarRows(sessions, limit = 6, selected = sessions[8].key),
        )
        assertEquals(sessions.take(6), ui.copy(pendingInteractions = emptyList()).recentSidebarRows(sessions, 6, null))
    }

    @Test
    fun onlyAnExplicitAttentionFilterWithALiveRequestOpensApprovals() {
        val agent = sessions[8].copy(assistant = false)
        val ui = SpatialUiState(sessions = listOf(agent), pendingInteractions = listOf(request))
        assertEquals(SubwindowTab.Chat, ui.initialAgentTab(agent.key))
        val attention = ui.copy(agentFilter = AgentQuickFilter.NeedsYou)
        assertEquals(SubwindowTab.Approvals, attention.initialAgentTab(agent.key))
        assertEquals(SubwindowTab.Chat, attention.initialAgentTab(SessionKey("other", agent.sessionId)))
        assertEquals(SubwindowTab.Chat, attention.copy(pendingInteractions = emptyList()).initialAgentTab(agent.key))
        assertEquals(SubwindowTab.Chat, attention.copy(pendingInteractions = listOf(request.copy(kind = "permission", delegating = true))).initialAgentTab(agent.key))
    }

    @Test
    fun uncertainDeliveryDoesNotLeakErrorDetailsOrClaimDefiniteFailure() {
        val key = sessions.first().key
        val pending = OptimisticMessage("unconfirmed", "Check the time", OptimisticStatus.Failed, error = "no_receipt")
        val first = projectTranscriptRows(emptyList(), listOf(pending)).single() as TranscriptRow.MessageRow
        assertTrue(first.deliveryUnconfirmed)
        val receipt = MessageSendStateEvent(key.machineId, key.sessionId, pending.clientMessageId, "processing", "2026-12-17T00:00:00Z")
        val updated = SpatialServerEventProjection.applyMessageSendState(mapOf(key to listOf(pending)), receipt)
        val second = projectTranscriptRows(emptyList(), updated.getValue(key)).single() as TranscriptRow.MessageRow
        assertEquals(first.stableId, second.stableId)
        assertFalse(second.deliveryUnconfirmed)
        assertEquals(OptimisticStatus.Processing, second.optimisticStatus)
    }
}
