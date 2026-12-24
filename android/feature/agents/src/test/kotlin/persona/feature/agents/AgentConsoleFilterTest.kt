package persona.feature.agents

import org.junit.Assert.assertEquals
import org.junit.Test
import persona.core.contracts.Machine
import persona.core.contracts.Session

class AgentConsoleFilterTest {
    @Test
    fun runningModeKeepsOnlyLiveTerminalAgentsOnOnlineComputers() {
        val onlineMachine = Machine(id = "m-online", name = "Devbox", online = true)
        val offlineMachine = Machine(id = "m-offline", name = "Laptop", online = false)

        val runningTerminal = Session(
            machineId = "m-online",
            sessionId = "s-running",
            title = "Worker",
            status = "working",
            paneId = "w1:p1",
        )
        val stoppedTerminal = Session(
            machineId = "m-online",
            sessionId = "s-stopped",
            title = "Stopped",
            status = "offline",
            paneId = "w1:p2",
        )
        val offlineComputerTerminal = Session(
            machineId = "m-offline",
            sessionId = "s-off-machine",
            title = "Offline host",
            status = "working",
            paneId = "w1:p3",
        )
        val feishuSession = Session(
            machineId = "m-online",
            sessionId = "s-feishu",
            title = "Lark thread",
            status = "working",
            paneId = "botmux:chat-1",
        )
        val desktopSession = Session(
            machineId = "m-online",
            sessionId = "s-desktop",
            title = "Codex Desktop",
            status = "working",
            sourceKind = "codex_app_server",
        )
        val archivedExternal = Session(
            machineId = "m-online",
            sessionId = "s-archived",
            title = "Archived",
            status = "idle",
            sourceKind = "codex_app_server",
            archived = true,
        )

        val all = listOf(
            runningTerminal,
            stoppedTerminal,
            offlineComputerTerminal,
            feishuSession,
            desktopSession,
            archivedExternal,
        )
        val running = filterAgentConsoleSessions(all, listOf(onlineMachine, offlineMachine), AgentConsoleAgentsMode.Running)
        assertEquals(listOf("s-running"), running.map { it.sessionId })

        val external = filterAgentConsoleSessions(all, listOf(onlineMachine, offlineMachine), AgentConsoleAgentsMode.External)
        assertEquals(listOf("s-feishu", "s-desktop"), external.map { it.sessionId })
    }
}
