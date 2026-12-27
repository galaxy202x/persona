package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.spacepro.state.PrimaryDestination
import persona.spacepro.state.SpatialAgentLifecycleState
import persona.spacepro.state.SpatialDeskPresetKind
import persona.spacepro.state.SpatialDeskPresetsModel
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.ui.DeskPreview

class SpaceProDeskPreviewTest {
    private val computer = Machine(id = "computer", online = true)
    private val agents = List(3) { Session(machineId = computer.id, sessionId = "session-$it", status = "idle") }
    private val desk = SpatialUiState(workspaceMode = WorkspaceMode.Demo, machines = listOf(computer), sessions = agents)

    @Test
    fun batchMatchesActivationAndUpdatesWhenARequestArrives() {
        val review = SpatialDeskPresetKind.DualReview
        val plans = SpatialDeskPresetsModel.previewPlans(desk)
        assertEquals(PrimaryDestination.Assistant, plans.getValue(review).primaryDestination)
        val waiting = desk.copy(
            pendingInteractions = listOf(
                Interaction(id = "ask", kind = "question", machineId = computer.id, sessionId = agents.last().sessionId),
            ),
        )
        val updated = SpatialDeskPresetsModel.previewPlans(waiting)
        assertEquals(SpatialDeskPresetKind.entries, updated.keys.toList())
        updated.forEach { (preset, plan) -> assertEquals(SpatialDeskPresetsModel.planFor(preset, waiting), plan) }
        assertEquals(listOf(agents.last().key), updated.getValue(review).detachedAgentKeys)
        assertEquals(
            DeskPreview(PrimaryDestination.Agents, sidebar = true, overview = true, agentWindows = 1, screen = false),
            DeskPreview.from(updated.getValue(review)),
        )
    }

    @Test
    fun focusClosesCompanionsAndCommandOnlyShowsAvailableWindows() {
        val plans = SpatialDeskPresetsModel.previewPlans(desk)
        assertEquals(
            DeskPreview(PrimaryDestination.Assistant, sidebar = false, overview = false, agentWindows = 0, screen = false),
            DeskPreview.from(plans.getValue(SpatialDeskPresetKind.Focus)),
        )
        val command = SpatialDeskPresetKind.MultiAgentCommand
        assertEquals(
            DeskPreview(PrimaryDestination.Agents, sidebar = true, overview = true, agentWindows = 2, screen = true),
            DeskPreview.from(plans.getValue(command)),
        )
        val reduced = desk.copy(
            sessions = listOf(agents.first(), agents[1].copy(archived = true), agents.last()),
            agentLifecycle = SpatialAgentLifecycleState(pendingRemovals = setOf(agents.first().key)),
        )
        assertEquals(1, DeskPreview.from(SpatialDeskPresetsModel.previewPlans(reduced).getValue(command)).agentWindows)
        for (machine in listOf(computer.copy(online = false), computer.copy(trust = "pending"))) {
            val unavailable = desk.copy(machines = listOf(machine), activeRemoteScreenMachineId = computer.id)
            val preview = DeskPreview.from(SpatialDeskPresetsModel.previewPlans(unavailable).getValue(command))
            assertTrue(preview.overview)
            assertFalse(preview.screen)
            assertEquals(0, preview.agentWindows)
        }
    }

    @Test
    fun currentFocusUsesActiveTargetsAndDropsExcludedOrDisconnectedWindows() {
        val active = desk.copy(
            primaryDestination = PrimaryDestination.Agents,
            overviewWindowOpen = true,
            activeRemoteScreenMachineId = computer.id,
            poppedAgentWindowKey = agents.last().key,
        )
        assertEquals(
            DeskPreview(PrimaryDestination.Agents, sidebar = true, overview = true, agentWindows = 1, screen = true),
            DeskPreview.currentFocus(active),
        )
        val stale = active.copy(
            machines = emptyList(),
            sidebarCollapsed = true,
            overviewExcludedByFocus = true,
        )
        assertEquals(
            DeskPreview(PrimaryDestination.Agents, sidebar = false, overview = false, agentWindows = 0, screen = false),
            DeskPreview.currentFocus(stale),
        )
    }
}
