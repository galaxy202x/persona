package persona.spacepro

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionField
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.PaneHost
import persona.core.contracts.api.PaneItem
import persona.core.contracts.api.PanesResponse
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.OverviewGlance
import persona.spacepro.state.PrimaryDestination
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialHubRuntime
import persona.spacepro.state.SpatialReviewReturn
import persona.spacepro.state.SpatialSessionFilesState
import persona.spacepro.state.SpatialSessionFilesTab
import persona.spacepro.state.SpatialSessionStreamCoordinator
import persona.spacepro.state.SpatialTerminalPanesState
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SubwindowMode
import persona.spacepro.state.SubwindowTab
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.glanceReview
import persona.spacepro.state.toOverviewWindowSlice

class SpaceProSpatialReviewTest {
    private val computer = Machine(id = "work", name = "Studio", online = true)
    private val original = Session(machineId = computer.id, sessionId = "a", title = "Editing")
    private val first = Interaction(
        id = "one", machineId = computer.id, sessionId = "b", kind = "plan",
        taskTitle = "Plan the trip", createdAt = "2026-12-01T09:00:00Z",
    )
    private val second = Interaction(
        id = "two", machineId = computer.id, sessionId = "c", kind = "question",
        sessionTitle = "Choose a date", createdAt = "2026-12-01T09:30:00Z",
    )
    private val live = WorkspaceMode.Live("https://hub.example", "hub", ConnectionState.Online)

    private fun cockpit(tab: SubwindowTab = SubwindowTab.Chat) = SpatialUiState(
        workspaceMode = live,
        primaryDestination = PrimaryDestination.Agents,
        machines = listOf(computer),
        sessions = listOf(original),
        selectedAgentSessionKey = original.key,
        subwindowMode = SubwindowMode.AgentInspector(original.key, tab, HubWebDestination.Machines),
        pendingInteractions = listOf(second, first),
    )

    @Test
    fun overviewUsesTheSameQueueAndWrapsWithTheCockpit() {
        val controller = SpatialAppController()
        controller.seedTestStateForTest(cockpit().copy(
            pendingInteractions = listOf(
                first.copy(id = "copy", mirrorOf = first.id),
                first.copy(id = "held", delegating = true),
                second,
                first,
            ),
        ))
        val glance = OverviewGlance.from(controller.state.value)
        assertEquals(2, glance.needsYouCount)
        val preview = requireNotNull(glance.review)
        assertEquals(first.taskTitle, preview.title)
        assertEquals(computer.name, preview.computerName)
        assertEquals(first.kind, preview.kind)
        assertFalse(preview.advances)

        controller.reviewFromOverview(preview)
        assertEquals(SubwindowMode.NeedsYouReviewer(first.id), controller.state.value.subwindowMode)
        val next = requireNotNull(controller.state.value.glanceReview())
        assertTrue(next.advances)
        assertEquals(second.sessionTitle, next.title)
        controller.reviewFromOverview(preview) // An old tap must not skip the second card.
        assertEquals(SubwindowMode.NeedsYouReviewer(first.id), controller.state.value.subwindowMode)
        controller.reviewFromOverview(next)
        assertEquals(SubwindowMode.NeedsYouReviewer(second.id), controller.state.value.subwindowMode)
        assertEquals(first.taskTitle, controller.state.value.glanceReview()?.title)
        controller.reviewNextNeedsYou()
        assertEquals(SubwindowMode.NeedsYouReviewer(first.id), controller.state.value.subwindowMode)
    }

    @Test
    fun closingAfterTheLastResolutionRestoresTerminalThenReturnsToMachines() = runTest {
        val initial = cockpit(SubwindowTab.Terminal)
        val state = MutableStateFlow(initial)
        val runtime = SpatialHubRuntime()
        val resumed = mutableListOf<SessionKey>()
        val stream = SpatialSessionStreamCoordinator(
            runtime = runtime,
            state = state,
            defaultScope = this,
            onSubscribeTerminalAtCurrentSize = { _, _, _ -> false },
            onApplyTerminalEvent = { _, _ -> },
            onEnsureTerminalPreview = { key, gen, mountedOnly ->
                assertTrue(mountedOnly)
                assertEquals(runtime.lifecycleGen, gen)
                resumed += key
            },
            onRefreshSessionFiles = {},
            onRefreshSessionReview = {},
            onRefreshLiveSnapshot = { _, _, _, _, _, _, _, _ -> },
            onRefreshHubParity = { _, _, _ -> },
        )
        synchronized(runtime.terminalGridsLock) {
            stream.seedTrackingForTestLocked(setOf(original.key), setOf(original.key))
        }
        stream.reviewNextNeedsYou()
        assertTrue(stream.activeTerminalSessionsSnapshot().isEmpty())
        assertEquals(setOf(first.sessionKey), stream.subscribedSessionsSnapshot())
        stream.updatePendingInteraction(first.id)
        assertEquals(SubwindowMode.NeedsYouReviewer(second.id), state.value.subwindowMode)
        assertEquals(setOf(second.sessionKey), stream.subscribedSessionsSnapshot())
        stream.updatePendingInteraction(second.id)
        assertNull(state.value.glanceReview())
        assertEquals(SubwindowMode.NeedsYouReviewer(null), state.value.subwindowMode)
        assertTrue(stream.subscribedSessionsSnapshot().isEmpty())
        assertTrue(resumed.isEmpty())

        stream.closeSubwindow()
        assertEquals(initial.subwindowMode, state.value.subwindowMode)
        assertEquals(original.key, state.value.selectedAgentSessionKey)
        assertEquals(setOf(original.key), stream.subscribedSessionsSnapshot())
        assertEquals(listOf(original.key), resumed)
        stream.closeSubwindow()
        assertEquals(PrimaryDestination.Assistant, state.value.primaryDestination)
        assertEquals(HubWebDestination.Machines, state.value.activeWebDestination)
        assertTrue(stream.subscribedSessionsSnapshot().isEmpty())
    }

    @Test
    fun backAndClosePreserveComposerAndFileSelectionAcrossManualPaging() {
        for (tab in listOf(SubwindowTab.Chat, SubwindowTab.Changes, SubwindowTab.Approvals)) {
            val controller = SpatialAppController()
            val files = SpatialSessionFilesState(activeTab = SpatialSessionFilesTab.Browse, previewPath = "view.kt")
            val initial = cockpit(tab).copy(
                drafts = mapOf(original.key to "Unsent"),
                sessionFilesBySession = mapOf(original.key to files),
            )
            controller.seedTestStateForTest(initial, subscribed = setOf(original.key))
            controller.reviewNextNeedsYou()
            controller.reviewNextNeedsYou()
            assertEquals(setOf(second.sessionKey), controller.subscribedSessionsSnapshot())
            if (tab == SubwindowTab.Chat) assertTrue(controller.handleBackNavigation())
            else controller.closeNeedsYouReviewer(controller.currentLifecycleGenForTest())
            assertEquals(initial.subwindowMode, controller.state.value.subwindowMode)
            assertEquals(initial.drafts, controller.state.value.drafts)
            assertSame(files, controller.state.value.sessionFilesBySession[original.key])
            assertEquals(setOf(original.key), controller.subscribedSessionsSnapshot())
            controller.closeNeedsYouReviewer(controller.currentLifecycleGenForTest())
            assertEquals("Late Close cannot dismiss the resumed inspector", initial.subwindowMode, controller.state.value.subwindowMode)
        }
    }

    @Test
    fun explicitNavigationAndLayoutChangesSupersedeTheSuspendedInspector() {
        val controller = SpatialAppController()
        controller.seedTestStateForTest(cockpit())
        controller.reviewNextNeedsYou()
        controller.selectPrimaryDestination(PrimaryDestination.Assistant)
        controller.reviewNextNeedsYou()
        controller.closeSubwindow()
        assertEquals(PrimaryDestination.Assistant, controller.state.value.primaryDestination)
        assertEquals(SubwindowMode.None, controller.state.value.subwindowMode)
        controller.seedTestStateForTest(cockpit())
        controller.reviewNextNeedsYou()
        controller.closeSubwindow(restoreReturnDestination = false)
        assertEquals(SubwindowMode.None, controller.state.value.subwindowMode)
        assertTrue(controller.subscribedSessionsSnapshot().isEmpty())
    }

    @Test
    fun staleReviewCannotReopenAWithdrawnSessionOrControlAnotherHub() {
        val initial = cockpit(SubwindowTab.Terminal)
        val anchor = SpatialReviewReturn(initial.subwindowMode, 1L, 2L)
        val reviewing = initial.copy(subwindowMode = SubwindowMode.NeedsYouReviewer(first.id))
        assertNull(anchor.resolve(reviewing, 2L, 2L))
        assertNull(anchor.resolve(reviewing, 1L, 3L))
        assertNull(anchor.resolve(reviewing.copy(sessions = emptyList()), 1L, 2L))
        assertNull(anchor.resolve(reviewing.copy(sessions = listOf(original.copy(archived = true))), 1L, 2L))
        val readOnly = original.copy(sourceKind = "history", capabilities = SessionCapabilities(read = true))
        assertNull(anchor.resolve(reviewing.copy(sessions = listOf(readOnly)), 1L, 2L))
        val removing = reviewing.agentLifecycle.copy(pendingRemovals = setOf(original.key))
        assertNull(anchor.resolve(reviewing.copy(agentLifecycle = removing), 1L, 2L))
        val controller = SpatialAppController()
        controller.seedTestStateForTest(initial)
        controller.reviewNextNeedsYou()
        val oldGen = controller.currentLifecycleGenForTest()
        val newGen = controller.advanceLifecycleGenForTest()
        controller.closeNeedsYouReviewer(oldGen)
        assertEquals(SubwindowMode.NeedsYouReviewer(first.id), controller.state.value.subwindowMode)
        controller.closeNeedsYouReviewer(newGen)
        assertEquals(SubwindowMode.None, controller.state.value.subwindowMode)
    }

    @Test
    fun standaloneShellReturnsOnlyWhileItsOriginalAddressStillBelongsToIt() {
        val pane = PaneItem(pane = "p", terminal = "pane:p", tabId = "tab", workspaceId = "space")
        val shell = SubwindowMode.TerminalPane(
            paneKey = SessionKey(computer.id, pane.terminal), title = "Shell",
            hostKind = "host", workspaceId = pane.workspaceId, tabId = pane.tabId,
        )
        fun inventory(row: PaneItem) = SpatialTerminalPanesState(
            available = true,
            panesByMachine = mapOf(computer.id to PanesResponse(listOf(PaneHost(kind = "host", panes = listOf(row))))),
        )
        for (row in listOf(pane, pane.copy(sessionId = "new"), pane.copy(tabId = "new"), pane.copy(terminal = "pane:q"))) {
            val controller = SpatialAppController()
            controller.seedTestStateForTest(cockpit().copy(
                subwindowMode = shell,
                primaryDestination = PrimaryDestination.Assistant,
                activeWebDestination = HubWebDestination.Machines,
                terminalPanes = inventory(pane),
            ))
            controller.reviewNextNeedsYou()
            controller.mutateStateForTest { it.copy(terminalPanes = inventory(row)) }
            controller.closeSubwindow()
            assertEquals(if (row == pane) shell else SubwindowMode.None, controller.state.value.subwindowMode)
            assertTrue(controller.subscribedSessionsSnapshot().isEmpty())
        }
    }

    @Test
    fun previewsNeverRevealPrivateRequestsOrFallbackToRawIds() {
        val initial = cockpit()
        for (request in listOf(
            first.copy(secret = true),
            first.copy(kind = "permission", toolName = "secret_run"),
            first.copy(fields = listOf(InteractionField(secret = true))),
        )) {
            val review = requireNotNull(initial.copy(pendingInteractions = listOf(request)).glanceReview())
            assertNull(review.title)
            assertNull(review.computerName)
            assertFalse(review.toString().contains(request.id))
        }
        val plain = first.copy(taskTitle = null, sessionTitle = first.sessionId, summary = "Private body")
        val anonymous = initial.copy(machines = listOf(computer.copy(name = "")), pendingInteractions = listOf(plain))
        val preview = requireNotNull(anonymous.glanceReview())
        assertNull(preview.title)
        assertNull(preview.computerName)
        assertEquals(preview, anonymous.copy(pendingInteractions = listOf(plain.copy(summary = "Different body"))).glanceReview())
        assertNull(initial.copy(overviewExcludedByFocus = true).toOverviewWindowSlice().review)
        assertNull(initial.copy(overviewFocusEpoch = 2L).toOverviewWindowSlice(1L).review)
        assertNull(initial.copy(workspaceMode = live.copy(connectionState = ConnectionState.Revoked)).glanceReview())
        assertNull(initial.copy(workspaceMode = WorkspaceMode.Unpaired).glanceReview())
    }

    @Test
    fun delayedPinchCannotOpenTheReplacementOccurrenceOrAHiddenOverview() {
        val controller = SpatialAppController()
        val initial = cockpit()
        controller.seedTestStateForTest(initial)
        val preview = requireNotNull(initial.glanceReview())
        controller.mutateStateForTest { it.copy(pendingInteractions = listOf(first.copy(createdAt = second.createdAt))) }
        controller.reviewFromOverview(preview)
        assertEquals(initial.subwindowMode, controller.state.value.subwindowMode)
        controller.mutateStateForTest { initial.copy(overviewExcludedByFocus = true) }
        controller.reviewFromOverview(preview)
        assertEquals(initial.subwindowMode, controller.state.value.subwindowMode)
        controller.mutateStateForTest { initial }
        val _ = controller.advanceLifecycleGenForTest()
        controller.reviewFromOverview(preview)
        assertEquals(initial.subwindowMode, controller.state.value.subwindowMode)
    }
}
