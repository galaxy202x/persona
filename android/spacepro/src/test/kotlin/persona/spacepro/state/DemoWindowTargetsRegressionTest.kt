package persona.spacepro.state

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Item as PersonaItem
import persona.core.contracts.HubScope
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.TerminalSize
import persona.core.demo.DemoHub
import persona.core.terminal.ScrollbackGrid
import persona.core.terminal.TerminalText
import java.io.File

@OptIn(ExperimentalCoroutinesApi::class)
class DemoWindowTargetsRegressionTest {
    private val sessionKey = SessionKey("macbook-16", "sess-claude-ui")

    private fun demoJson(): String = listOf(
        File("../core/demo/src/main/assets/demo/Demo.json"),
        File("android/core/demo/src/main/assets/demo/Demo.json"),
    ).first { it.isFile }.readText()

    @Test
    fun detachedAgentItemsRemainVisibleAfterAttachAndDemoItemsLoad() = runTest {
        val hub = DemoHub(demoJson(), backgroundScope)
        val connection = SpaceProDemoHubConnection(hub, backgroundScope)
        val state = MutableStateFlow(SpatialUiState(workspaceMode = WorkspaceMode.Demo))
        val syntheticItems = HashMap<SessionKey, MutableList<PersonaItem>>().apply {
            SpaceProWebDemoSeed.itemsBySession.forEach { (key, items) -> put(key, items.toMutableList()) }
        }
        val demoTransport = SpaceProDemoTransport(
            delegate = hub,
            hubStorageLock = Any(),
            syntheticItems = syntheticItems,
            state = state,
            replyText = "demo reply",
        )
        val runtime = SpatialHubRuntime().apply {
            synchronized(hubStorageLock) {
                lifecycleGen = 1L
                activeHubScope = HubScope("demo", "gen-1")
                hubCoroutineScope = backgroundScope
                activeChatTransport = demoTransport
            }
        }
        val terminalCoordinator = SpatialTerminalCoordinator(
            hubStorageLock = Any(),
            terminalGridsLock = Any(),
            state = state,
            defaultScope = backgroundScope,
            currentGenLocked = { 1L },
            activeScopeLocked = { backgroundScope },
            activeHubScopeLocked = { runtime.activeHubScope },
            activeTerminalTransportLocked = { null },
            isTerminalInUseLocked = { _, key -> key == sessionKey },
            isTerminalTrackedLocked = { false },
            markTerminalTrackedLocked = {},
            subscribeTerminalIfStillTracked = { _, _, _ -> false },
        )
        val coordinator = SpatialSessionStreamCoordinator(
            runtime = runtime,
            state = state,
            defaultScope = backgroundScope,
            onSubscribeTerminalAtCurrentSize = { _, _, _ -> false },
            onApplyTerminalEvent = { _, _ -> },
            onEnsureTerminalPreview = terminalCoordinator::ensureTerminalPreview,
            onRefreshSessionFiles = {},
            onRefreshSessionReview = {},
            onRefreshLiveSnapshot = { _, _, _, _, _, _, _, _ -> },
            onRefreshHubParity = { _, _, _ -> },
        )

        val response = demoTransport.items(sessionKey, ItemsQuery())
        assertTrue(response.items.isNotEmpty())

        coordinator.attachDetachedAgentWindow(
            sessionKey = sessionKey,
            expectedHubGen = 1L,
            launchFocusEpoch = 0L,
        )
        runCurrent()

        val items = state.value.itemsBySession[sessionKey].orEmpty()
        val rows = projectTranscriptRows(items, emptyList())
        val messages = rows.filterIsInstance<TranscriptRow.MessageRow>()

        assertTrue(
            messages.any {
                it.itemRole == "user" &&
                    it.text.contains("请排查 PICO 头显 WebView 滚动回弹与按钮触控热区偏小") &&
                    it.text.contains("跑一遍前端构建验证")
            },
        )
        assertTrue(
            messages.any {
                it.itemRole == "assistant" &&
                    it.text.contains("overscroll-behavior: contain") &&
                    it.text.contains("44×44dp") &&
                    it.text.contains("npm run build")
            },
        )
        val visibleRoles = messages.map { it.itemRole }
        assertEquals(listOf("user", "assistant", "assistant"), visibleRoles)

        val terminalText = state.value.terminalSnapshots[sessionKey]?.lines.orEmpty().joinToString("\n")
        listOf("npm run build", "vite build", "128 modules transformed", "built in 3.42s").forEach { expected ->
            assertTrue("Missing $expected after detached attach:\n$terminalText", terminalText.contains(expected))
        }
    }

    @Test
    fun demoTerminalGridRendersCompleteBuildOutput() = runTest {
        val rawOutput = requireNotNull(SpaceProWebDemoSeed.terminalOutputBySession[sessionKey])
        val normalized = SpaceProWebDemoSeed.normalizeTerminalOutput(rawOutput)

        assertTrue(normalized.contains("\r\n"))
        assertTrue(!normalized.contains(Regex("(?<!\r)\n")))

        val grid = ScrollbackGrid()
        grid.apply(
            full = true,
            cols = TerminalGeometry.DEFAULT_COLS,
            rows = TerminalGeometry.DEFAULT_ROWS,
            bytes = normalized.toByteArray(),
            keep = false,
        )
        val screenText = TerminalText.plain(grid.screen)
        listOf(
            "$ npm run build",
            "> tsc --noEmit && vite build",
            "✓ 128 modules transformed.",
            "✓ built in 3.42s",
        ).forEach { expected ->
            assertTrue("Missing $expected in grid:\n$screenText", screenText.contains(expected))
        }

        val state = MutableStateFlow(SpatialUiState(workspaceMode = WorkspaceMode.Demo))
        val coordinator = SpatialTerminalCoordinator(
            hubStorageLock = Any(),
            terminalGridsLock = Any(),
            state = state,
            defaultScope = backgroundScope,
            currentGenLocked = { 1L },
            activeScopeLocked = { backgroundScope },
            activeHubScopeLocked = { null },
            activeTerminalTransportLocked = { null },
            isTerminalInUseLocked = { _, _ -> true },
            isTerminalTrackedLocked = { false },
            markTerminalTrackedLocked = {},
            subscribeTerminalIfStillTracked = { _, _, _ -> false },
        )

        coordinator.ensureTerminalPreview(sessionKey, expectedHubGen = 1L, requireMountedConsumer = true)
        val snapshotText = state.value.terminalSnapshots[sessionKey]?.lines.orEmpty().joinToString("\n")
        listOf(
            "npm run build",
            "vite build",
            "128 modules transformed",
            "built in 3.42s",
        ).forEach { expected ->
            assertTrue("Missing $expected in coordinator snapshot:\n$snapshotText", snapshotText.contains(expected))
        }

        coordinator.setTerminalViewport(
            sessionKey,
            TerminalPanelRole.Detached,
            TerminalSize(40, 8),
            expectedHubGen = 1L,
        )
        coordinator.ensureTerminalPreview(sessionKey, expectedHubGen = 1L, requireMountedConsumer = true)
        val narrowSnapshot = state.value.terminalSnapshots[sessionKey]
        val narrowText = narrowSnapshot?.lines.orEmpty().joinToString("\n")
        listOf("npm run build", "vite build", "128 modules transformed", "built in 3.42s").forEach { expected ->
            assertTrue("Missing $expected after small viewport:\n$narrowText", narrowText.contains(expected))
        }
        assertTrue((narrowSnapshot?.cols ?: 0) >= TerminalGeometry.MIN_COLS)
        assertTrue((narrowSnapshot?.rows ?: 0) >= 8)
    }
}
