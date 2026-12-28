package persona.spacepro.state

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ConnectionState

class DemoWindowTargetsTest {
    private val macbook = Machine(id = "macbook", name = "MacBook", online = true, os = "darwin")
    private val studio = Machine(id = "studio", name = "Mac Studio", online = true, os = "darwin")
    private val server = Machine(id = "server", name = "Server", online = true, os = "linux")
    private val mini = Machine(id = "mini", name = "Mac mini", online = true, os = "darwin")
    private val nas = Machine(id = "nas", name = "NAS", online = false, os = "linux")

    private val claudeNeedsYou = Session(
        machineId = "macbook",
        sessionId = "a1f3c2d4-0000-4000-8000-000000000002",
        title = "Network tests",
        agent = "claude",
        status = "blocked",
        assistant = false,
        updatedAt = "2026-12-26T01:00:00Z",
    )
    private val claudeWorking = Session(
        machineId = "macbook",
        sessionId = "a1f3c2d4-0000-4000-8000-000000000001",
        title = "Weather widget",
        agent = "claude",
        status = "working",
        assistant = false,
        updatedAt = "2026-12-26T02:00:00Z",
    )
    private val codexWorking = Session(
        machineId = "server",
        sessionId = "a1f3c2d4-0000-4000-8000-000000000004",
        title = "Orders slowdown",
        agent = "codex",
        status = "working",
        assistant = false,
        updatedAt = "2026-12-26T03:00:00Z",
    )

    private fun demoState(): SpatialUiState = SpatialUiState(
        workspaceMode = WorkspaceMode.Demo,
        remoteScreenCredentials = RemoteScreenCredentials(demoMode = true),
        machines = listOf(server, macbook, studio, mini, nas),
        sessions = listOf(claudeNeedsYou, claudeWorking, codexWorking),
    )

    @Test
    fun agentTargetMatchesExactNativeDemoSession() {
        val state = demoState()
        val expected = claudeNeedsYou.key

        assertEquals(
            expected,
            DemoWindowTargets.resolveAgentSession(
                state,
                "macbook",
                "a1f3c2d4-0000-4000-8000-000000000002",
            ),
        )
    }

    @Test
    fun agentTargetFallsBackForWebSeedIdsAndBlankParameters() {
        val state = demoState()

        assertEquals(
            claudeNeedsYou.key,
            DemoWindowTargets.resolveAgentSession(state, "unknown-machine", "sess-unknown"),
        )
        assertEquals(
            claudeNeedsYou.key,
            DemoWindowTargets.resolveAgentSession(state, "macbook-16", "sess-claude-ui"),
        )
        assertEquals(
            claudeNeedsYou.key,
            DemoWindowTargets.resolveAgentSession(state, null, null),
        )
        assertEquals(
            claudeNeedsYou.key,
            DemoWindowTargets.resolveAgentSession(state, "macbook-16", null),
        )
        assertEquals(
            claudeNeedsYou.key,
            DemoWindowTargets.resolveAgentSession(state, "macbook", "sess-unknown"),
        )
    }

    @Test
    fun agentTargetPrefersSameRuntimeWhenWebSeedNamesCodex() {
        val state = demoState()

        assertEquals(
            codexWorking.key,
            DemoWindowTargets.resolveAgentSession(state, "macbook-16", "sess-codex-ui"),
        )
    }

    @Test
    fun liveAgentTargetDoesNotFallbackForUnknownIds() {
        val state = demoState().copy(
            workspaceMode = WorkspaceMode.Live(
                hubAddress = "https://hub.example.test",
                hubId = "hub-live",
                connectionState = ConnectionState.Online,
            ),
        )

        assertEquals(
            SessionKey("macbook-16", "sess-claude-ui"),
            DemoWindowTargets.resolveAgentSession(state, "macbook-16", "sess-claude-ui"),
        )
        assertEquals(
            claudeNeedsYou.key,
            DemoWindowTargets.resolveAgentSession(
                state,
                "macbook",
                "a1f3c2d4-0000-4000-8000-000000000002",
            ),
        )
        assertNull(DemoWindowTargets.resolveAgentSession(state, null, null))
    }

    @Test
    fun webDemoSeedSessionIsExactAndCarriesConversationApprovalAndTerminal() {
        val state = SpaceProWebDemoSeed.let { seed ->
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                remoteScreenCredentials = RemoteScreenCredentials(demoMode = true),
                machines = seed.mergedMachines(listOf(server, macbook, studio, mini, nas)),
                sessions = seed.mergedSessions(listOf(claudeNeedsYou, claudeWorking, codexWorking)),
                pendingInteractions = seed.mergedInteractions(emptyList()),
                itemsBySession = seed.mergedItems(emptyMap()),
                terminalSnapshots = seed.terminalOutputBySession.mapValues { (_, text) ->
                    TerminalSnapshot(
                        lines = text.lines(),
                        styledLines = text.lines().map { TerminalStyledLine(it) },
                        isLive = false,
                        controlState = SpatialTerminalControlState.Active,
                    )
                },
            )
        }

        val requested = SessionKey("macbook-16", "sess-claude-ui")
        val target = DemoWindowTargets.resolveAgentSession(
            state,
            requested.machineId,
            requested.sessionId,
        )
        assertEquals(requested, target)

        val slice = state.toDetachedAgentWindowSlice(requested)
        assertEquals(requested, slice.targetKey)
        assertEquals("修复 WebView 滚动与触控热区", slice.session?.displayTitle)
        assertEquals("MacBook Pro 16", slice.computer?.displayName)
        assertTrue(slice.items.any { it.text?.contains("触控热区") == true })
        assertTrue(slice.items.any { it.toolName == "Bash" && it.toolUseId == "tool-webview-build" })
        assertEquals("ix-approve-webview-build", slice.pendingForSession.single().id)
        assertTrue(slice.pendingForSession.single().summary?.contains("npm run build") == true)

        val terminal = state.terminalSnapshots[requested]
        assertNotNull(terminal)
        assertTrue(terminal?.lines?.any { it.contains("npm run build") } == true)
        assertTrue(terminal?.lines?.any { it.contains("built in 3.42s") } == true)
        assertEquals(
            SpatialTerminalControlState.Active,
            terminal?.controlState,
        )

        val codexKey = SessionKey("macbook-16", "sess-codex-build")
        assertEquals(
            codexKey,
            DemoWindowTargets.resolveAgentSession(state, codexKey.machineId, codexKey.sessionId),
        )
        val codexSlice = state.toDetachedAgentWindowSlice(codexKey)
        assertEquals("核对 PICO Space Pro 构建与安装脚本", codexSlice.session?.displayTitle)
        assertTrue(codexSlice.items.any { it.text?.contains("Gradle") == true })

        val perfKey = SessionKey("studio-m2", "sess-claude-perf")
        assertEquals(
            perfKey,
            DemoWindowTargets.resolveAgentSession(state, "studio-dev", "sess-claude-perf"),
        )
        val perfSlice = state.toDetachedAgentWindowSlice(perfKey)
        assertEquals("检查头显端长列表滚动性能", perfSlice.session?.displayTitle)
        assertTrue(perfSlice.items.any { it.text?.contains("滚动帧耗时") == true })
    }

    @Test
    fun remoteMachineMatchesExactNativeDemoMachine() {
        assertEquals(
            studio,
            DemoWindowTargets.resolveRemoteMachine(demoState(), "studio"),
        )
    }

    @Test
    fun remoteMachineFallsBackForWebSeedAndBlankParameters() {
        val state = demoState()

        assertEquals(macbook, DemoWindowTargets.resolveRemoteMachine(state, "macbook-16"))
        assertEquals(studio, DemoWindowTargets.resolveRemoteMachine(state, "studio-dev"))
        assertEquals(mini, DemoWindowTargets.resolveRemoteMachine(state, "office-mini"))
        assertEquals(server, DemoWindowTargets.resolveRemoteMachine(state, null))
        assertEquals(server, DemoWindowTargets.resolveRemoteMachine(state, ""))
    }

    @Test
    fun liveRemoteMachineDoesNotFallbackForUnknownIds() {
        val state = demoState().copy(
            workspaceMode = WorkspaceMode.Live(
                hubAddress = "https://hub.example.test",
                hubId = "hub-live",
                connectionState = ConnectionState.Online,
            ),
            remoteScreenCredentials = RemoteScreenCredentials(
                hubUrl = "https://hub.example.test",
                bearerToken = "redacted",
                demoMode = false,
            ),
        )

        assertNull(DemoWindowTargets.resolveRemoteMachine(state, "macbook-16"))
        assertEquals(macbook, DemoWindowTargets.resolveRemoteMachine(state, "macbook"))
        assertNull(DemoWindowTargets.resolveRemoteMachine(state, null))
    }

    @Test
    fun demoWindowSlicesResolveWebSeedToValidTarget() {
        val state = demoState()

        val agentSlice = state.toDetachedAgentWindowSlice(SessionKey("macbook-16", "sess-claude-ui"))
        assertEquals(claudeNeedsYou.key, agentSlice.targetKey)
        assertEquals(claudeNeedsYou.title, agentSlice.session?.title)

        val remoteSlice = state.toRemoteScreenWindowSlice("macbook-16")
        assertEquals("macbook", remoteSlice.target?.machineId)
        assertEquals("MacBook", remoteSlice.target?.machineName)
    }

    @Test
    fun webDemoSeedRemoteMachineKeepsWebIdentity() {
        val state = SpatialUiState(
            workspaceMode = WorkspaceMode.Demo,
            machines = SpaceProWebDemoSeed.machines,
        )

        val machine = DemoWindowTargets.resolveRemoteMachine(state, "macbook-16")
        assertEquals("macbook-16", machine?.id)
        assertEquals("MacBook Pro 16", machine?.displayName)
    }
}
