package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AgentState
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionField
import persona.core.contracts.Machine
import persona.core.contracts.Question
import persona.core.contracts.Session
import persona.core.contracts.SessionChildren
import persona.core.contracts.api.ConnectionState
import persona.spacepro.state.AgentQuickFilter
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.ui.SpatialAgentsGrouping
import persona.spacepro.ui.agentLaunchTarget
import persona.spacepro.ui.agentRowPreview
import persona.spacepro.ui.agentRowState

class SpaceProAgentsPaneTest {
    private val working = Session(
        machineId = "first", sessionId = "a", title = "Review changes", cwd = "/work/project",
        state = "working", lastText = "Checking the build",
    )
    private val quiet = working.copy(sessionId = "b", state = "idle", title = "Previous work")
    private val request = Interaction(
        id = "request", machineId = working.machineId, sessionId = working.sessionId, kind = "permission",
        summary = "Run checks", createdAt = "2026-12-21T08:00:00Z",
    )

    private fun SpatialUiState.project() =
        SpatialAgentsGrouping.buildSections(agentTree, actionableCountBySession).single { it.repoLabel == "project" }

    @Test
    fun aFoldedProjectRevealsIncomingRequestsAndReturnsToItsFoldAfterTheAnswer() {
        val base = SpatialUiState(sessions = listOf(quiet, working, quiet.copy(sessionId = "c", cwd = "/work/other")))
        assertTrue(SpatialAgentsGrouping.shouldGroupByTree(base.agentTree))
        assertTrue(base.project().visibleSessions(expanded = false, state = base).isEmpty())

        val later = request.copy(id = "later", createdAt = "2026-12-21T08:01:00Z")
        val waiting = base.copy(pendingInteractions = listOf(later, request))
        val group = waiting.project()
        assertTrue(group.foldable)
        assertEquals(1, group.needsYouCount)
        assertEquals(2, waiting.actionableCountBySession[working.key])
        assertEquals(AgentState.NeedsYou, waiting.agentRowState(working))
        assertEquals(request, waiting.actionableBySession[working.key]?.first())
        assertEquals(listOf(working), group.visibleSessions(expanded = false, state = waiting))
        assertSame(group.sessions, group.visibleSessions(expanded = true, state = waiting))
        assertEquals(listOf(working), waiting.copy(agentFilter = AgentQuickFilter.NeedsYou).filteredAgentSessions)
        assertEquals(AgentState.Working, working.foldedState)

        val answered = waiting.copy(pendingInteractions = emptyList())
        assertEquals(AgentState.Working, answered.agentRowState(working))
        assertTrue(answered.project().visibleSessions(expanded = false, state = answered).isEmpty())
    }

    @Test
    fun waitingChildrenStayVisibleWithoutInventingRequestsOrOfferingAnEmptyFold() {
        val parent = working.copy(children = SessionChildren(total = 1, needsYou = 1), branch = "main")
        val state = SpatialUiState(sessions = listOf(parent))
        val project = state.project()
        assertEquals("project (main)", project.displayTitle)
        assertEquals(AgentState.NeedsYou, state.agentRowState(parent))
        assertFalse(project.foldable)
        assertEquals(listOf(parent), project.visibleSessions(expanded = false, state = state))
        assertNull(state.actionableCountBySession[parent.key])
    }

    @Test
    fun mirroredHeldAndReadOnlyRequestsDoNotChangeRowAttention() {
        val stub = working.copy(sessionId = "stub", sourceKind = "swarm_stub")
        val state = SpatialUiState(
            sessions = listOf(working, stub),
            pendingInteractions = listOf(
                request.copy(mirrorOf = "source"),
                request.copy(id = "held", delegating = true),
                request.copy(id = "readonly", sessionId = stub.sessionId),
            ),
        )
        assertEquals(0, state.project().needsYouCount)
        assertEquals(AgentState.Working, state.agentRowState(working))
        assertEquals(AgentState.Working, state.agentRowState(stub))
    }

    @Test
    fun previewPrefersTheQuestionAndNeverCopiesSecretFieldsOrTheRawPayload() {
        val question = request.copy(
            kind = "question",
            questions = listOf(Question(question = "Which\n  option?", body = "Additional details")),
        )
        assertEquals("Which option?", agentRowPreview(working, question))
        assertEquals(request.summary, agentRowPreview(working, request))
        assertEquals(working.lastText, agentRowPreview(working, null))
        assertNull(agentRowPreview(working, request.copy(secret = true)))
        assertNull(agentRowPreview(working, request.copy(toolName = "secret_handoff")))
        assertNull(agentRowPreview(working, request.copy(toolName = "secret_run")))
        assertNull(agentRowPreview(working, request.copy(fields = listOf(InteractionField(secret = true)))))
        assertNull(agentRowPreview(working, request.copy(summary = null)))
        assertNull(agentRowPreview(working.copy(lastText = working.title), null))
        assertEquals(160, agentRowPreview(working.copy(lastText = "x".repeat(200)), null)?.length)
    }

    @Test
    fun launchTargetNeverFallsBackToAnotherComputerWhenASelectedComputerIsUnavailable() {
        val ready = Machine(id = "ready", online = true)
        val pairing = Machine(id = "pairing", online = true, trust = "pending")
        val offline = Machine(id = "offline")
        val live = WorkspaceMode.Live("https://hub.example.com", "hub", ConnectionState.Online)
        val state = SpatialUiState(workspaceMode = live, machines = listOf(pairing, offline, ready))
        assertSame(ready, state.agentLaunchTarget())
        assertSame(ready, state.copy(selectedMachineFilterId = ready.id).agentLaunchTarget())
        listOf(pairing.id, offline.id, "unknown").forEach { id ->
            assertNull(state.copy(selectedMachineFilterId = id).agentLaunchTarget())
        }
        assertNull(state.copy(workspaceMode = live.copy(connectionState = ConnectionState.Connecting)).agentLaunchTarget())
        assertNull(state.copy(workspaceMode = WorkspaceMode.Demo).agentLaunchTarget())
    }
}
