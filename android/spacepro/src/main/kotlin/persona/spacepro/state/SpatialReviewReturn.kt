package persona.spacepro.state

import persona.core.domain.sort.canRead
import persona.core.domain.sort.canTerminal

/** A review can interrupt an inspector or shell, but it must never reopen a removed or reassigned target. */
internal class SpatialReviewReturn(
    val mode: SubwindowMode,
    private val hubGeneration: Long,
    private val navigationToken: Long,
) {
    fun resolve(ui: SpatialUiState, currentHub: Long, currentNavigation: Long): SubwindowMode? {
        if (hubGeneration != currentHub || navigationToken != currentNavigation ||
            ui.subwindowMode !is SubwindowMode.NeedsYouReviewer || ui.settingsOpen ||
            ui.workspaceMode.requiresPairingForReview
        ) return null
        return when (mode) {
            is SubwindowMode.AgentInspector -> {
                if (ui.primaryDestination != PrimaryDestination.Agents || mode.sessionKey in ui.agentLifecycle.pendingRemovals) return null
                val session = ui.sessionByKey[mode.sessionKey] ?: return null
                if (session.assistant || session.archived || session.unlisted || !session.canRead) return null
                if (mode.tab == SubwindowTab.Terminal && !session.canTerminal) return null
                mode
            }
            is SubwindowMode.TerminalPane -> mode.takeIf { it.stillPresent(ui) }
            else -> null
        }
    }

    private fun SubwindowMode.TerminalPane.stillPresent(ui: SpatialUiState): Boolean {
        val machineId = paneKey.machineId
        if (!SpatialTerminalPanesModel.canBrowseMachine(ui.machineById[machineId], ui.terminalPanes)) return false
        if (paneId in ui.terminalPanes.pendingLaunchPanesByMachine[machineId].orEmpty()) return false
        val inventory = ui.terminalPanes.responseFor(machineId) ?: return false
        return inventory.hosts.any { host ->
            (hostKind == null || host.kind.equals(hostKind, ignoreCase = true)) && host.panes.any { pane ->
                pane.pane == paneId && (workspaceId == null || pane.workspaceId == workspaceId) &&
                    (tabId == null || pane.tabId == tabId) && pane.sessionId.isNullOrBlank() &&
                    SpatialTerminalPanesModel.targetKeyForPane(machineId, pane) == paneKey
            }
        }
    }
}
