package persona.feature.assistant.settings

import java.net.SocketTimeoutException
import java.net.UnknownHostException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.async
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.ProtocolCompatibility
import persona.core.contracts.api.CapabilityLoadingState
import persona.core.contracts.api.CapabilityPin
import persona.core.contracts.api.CapabilityPinMode
import persona.core.contracts.api.CapabilityPinScene
import persona.core.contracts.api.CapabilityPinUpdate
import persona.core.contracts.api.CapabilityPinning
import persona.core.contracts.api.CapabilityScene
import persona.core.contracts.api.CapabilitySensitiveLockedException
import persona.core.contracts.api.CapabilitySource
import persona.core.contracts.api.CapabilityUnsupportedException
import persona.core.contracts.api.CapabilityUsage
import persona.core.contracts.api.CapabilityUsageEntry
import persona.core.contracts.api.CapabilityUsageKind
import persona.core.contracts.api.CapabilityVisibility
import persona.core.contracts.api.CapabilityWindow
import persona.core.contracts.api.CustomMcpEnvEntry
import persona.core.contracts.api.CustomMcpFormInput
import persona.core.contracts.api.ManagedMcpServer
import persona.core.contracts.api.ManagedMcpServers
import persona.core.contracts.api.McpServerEnablement
import persona.core.contracts.api.McpServerSource
import persona.core.contracts.api.McpServerUpdate
import persona.core.contracts.api.McpTransport
import persona.core.contracts.api.ToolSurfaceConflictException
import persona.core.contracts.api.ToolSurfaceMode
import persona.core.contracts.api.ToolSurfaceSource
import persona.core.contracts.api.ToolSurfaceStatus
import persona.core.contracts.api.ToolVisibilityPolicies
import persona.core.contracts.api.ToolVisibilityRole
import persona.core.contracts.api.ToolVisibilityRule
import persona.core.designsystem.R as DesignSystemR
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.feature.assistant.R

@OptIn(ExperimentalCoroutinesApi::class)
class SkillsCapabilitiesStateTest {
    private class FakeCapabilitiesApi : SkillsCapabilitiesApi {
        var usageHandler: suspend (CapabilityWindow, CapabilityScene) -> CapabilityUsage = { w, s ->
            CapabilityUsage(window = w, scene = s, loadingScene = s, eagerContextBytes = 4096, recommendedBudgetBytes = 16384)
        }
        var pinningHandler: suspend () -> CapabilityPinning = { CapabilityPinning() }
        var updatePinHandler: suspend (CapabilityPinUpdate) -> CapabilityPinning = { CapabilityPinning() }
        var visibilityHandler: suspend () -> ToolVisibilityPolicies = { ToolVisibilityPolicies() }
        var updateVisibilityHandler: suspend (ToolVisibilityPolicies) -> ToolVisibilityPolicies = { it }
        var surfaceHandler: suspend () -> ToolSurfaceStatus = {
            ToolSurfaceStatus(ToolSurfaceMode.LEGACY, ToolSurfaceMode.LEGACY, ToolSurfaceSource.DEFAULT, includesDirections = true)
        }
        var updateSurfaceHandler: suspend (ToolSurfaceMode, ToolSurfaceMode) -> ToolSurfaceStatus = { mode, _ ->
            ToolSurfaceStatus(mode, mode, ToolSurfaceSource.SETTINGS, includesDirections = true)
        }
        var mcpHandler: suspend () -> ManagedMcpServers = { ManagedMcpServers() }
        var updateMcpHandler: suspend (McpServerUpdate) -> ManagedMcpServers = { ManagedMcpServers() }

        val pinUpdates = mutableListOf<CapabilityPinUpdate>()
        val surfaceUpdates = mutableListOf<Pair<ToolSurfaceMode, ToolSurfaceMode>>()
        val visibilityUpdates = mutableListOf<ToolVisibilityPolicies>()
        val mcpUpdates = mutableListOf<McpServerUpdate>()

        override suspend fun capabilityUsage(window: CapabilityWindow, scene: CapabilityScene) = usageHandler(window, scene)
        override suspend fun capabilityPinning() = pinningHandler()
        override suspend fun updateCapabilityPinning(update: CapabilityPinUpdate): CapabilityPinning {
            pinUpdates += update
            return updatePinHandler(update)
        }
        override suspend fun toolVisibility() = visibilityHandler()
        override suspend fun updateToolVisibility(policies: ToolVisibilityPolicies): ToolVisibilityPolicies {
            visibilityUpdates += policies
            return updateVisibilityHandler(policies)
        }
        override suspend fun toolSurface() = surfaceHandler()
        override suspend fun updateToolSurface(mode: ToolSurfaceMode, expectedMode: ToolSurfaceMode): ToolSurfaceStatus {
            surfaceUpdates += mode to expectedMode
            return updateSurfaceHandler(mode, expectedMode)
        }
        override suspend fun managedMcpServers() = mcpHandler()
        override suspend fun updateManagedMcpServer(update: McpServerUpdate): ManagedMcpServers {
            mcpUpdates += update
            return updateMcpHandler(update)
        }
    }

    @Test fun concurrentSceneSwitchDropsStaleResponse() = runTest {
        val mainGate = CompletableDeferred<CapabilityUsage>()
        val leaderReport = CapabilityUsage(
            window = CapabilityWindow.DAYS_7,
            scene = CapabilityScene.LEADER,
            loadingScene = CapabilityScene.LEADER,
            eagerContextBytes = 2048,
            recommendedBudgetBytes = 16384,
        )
        val api = FakeCapabilitiesApi().apply {
            usageHandler = { _, scene ->
                if (scene == CapabilityScene.MAIN) mainGate.await() else leaderReport
            }
        }
        val controller = SkillsCapabilitiesController(api, "assistant")

        val mainJob = async { controller.loadUsage() }
        runCurrent()
        assertTrue(controller.state.value.usageLoading)

        controller.selectScene(CapabilityScene.LEADER)
        assertEquals(CapabilityScene.LEADER, controller.state.value.scene)
        assertEquals(2048, controller.state.value.usage?.eagerContextBytes)

        // Now complete the older MAIN response; generation guard must discard it.
        mainGate.complete(
            CapabilityUsage(
                window = CapabilityWindow.DAYS_7,
                scene = CapabilityScene.MAIN,
                loadingScene = CapabilityScene.MAIN,
                eagerContextBytes = 9999,
                recommendedBudgetBytes = 16384,
            ),
        )
        mainJob.await()
        assertEquals(CapabilityScene.LEADER, controller.state.value.scene)
        assertEquals(2048, controller.state.value.usage?.eagerContextBytes)
    }

    @Test fun toolSurface409ConflictRefreshesLatestStatusAndNotifiesUser() = runTest {
        var currentSurface = ToolSurfaceStatus(
            configuredMode = ToolSurfaceMode.LEGACY,
            effectiveMode = ToolSurfaceMode.LEGACY,
            source = ToolSurfaceSource.DEFAULT,
        )
        val api = FakeCapabilitiesApi().apply {
            surfaceHandler = { currentSurface }
            updateSurfaceHandler = { _, _ ->
                currentSurface = ToolSurfaceStatus(
                    configuredMode = ToolSurfaceMode.COMPACT,
                    effectiveMode = ToolSurfaceMode.COMPACT,
                    source = ToolSurfaceSource.SETTINGS,
                )
                throw ToolSurfaceConflictException(ToolSurfaceConflictException.CODE_CHANGED)
            }
        }
        val controller = SkillsCapabilitiesController(api, "work")
        controller.loadToolSurface()
        assertEquals(ToolSurfaceMode.LEGACY, controller.state.value.toolSurface?.configuredMode)

        controller.setToolSurfaceMode(ToolSurfaceMode.COMPACT)
        assertEquals(listOf(ToolSurfaceMode.COMPACT to ToolSurfaceMode.LEGACY), api.surfaceUpdates)
        assertEquals(ToolSurfaceMode.COMPACT, controller.state.value.toolSurface?.configuredMode)
        assertEquals(R.string.assistant_cap_surface_conflict, controller.state.value.notice?.text?.id)
        assertTrue(controller.state.value.notice?.error == true)
    }

    @Test fun sensitiveLockedToolRejectsPinLocallyAndOn422() = runTest {
        val api = FakeCapabilitiesApi()
        val controller = SkillsCapabilitiesController(api, "assistant")
        val lockedEntry = CapabilityUsageEntry(
            name = "shell_exec",
            kind = CapabilityUsageKind.TOOL,
            source = CapabilitySource.PERSONA,
            effectiveState = CapabilityLoadingState.FOLDED,
            defaultState = CapabilityLoadingState.FOLDED,
            sensitiveLocked = true,
        )
        controller.setToolPin(lockedEntry, CapabilityPinMode.PINNED)
        assertTrue("locally locked tool must never call server to pin", api.pinUpdates.isEmpty())
        assertEquals(R.string.assistant_cap_sensitive_locked_hint, controller.state.value.notice?.text?.id)

        // Server 422 fallback when client didn't know tool was locked
        api.updatePinHandler = { throw CapabilitySensitiveLockedException() }
        controller.setToolPin(lockedEntry.copy(sensitiveLocked = false), CapabilityPinMode.PINNED)
        assertEquals(1, api.pinUpdates.size)
        assertEquals(R.string.assistant_cap_sensitive_locked_hint, controller.state.value.notice?.text?.id)
    }

    @Test fun readOnlyAllSceneBlocksPinAndVisibilityMutations() = runTest {
        val api = FakeCapabilitiesApi()
        val controller = SkillsCapabilitiesController(api, "assistant")
        controller.selectScene(CapabilityScene.ALL)
        assertTrue(controller.state.value.isReadOnly)

        val tool = CapabilityUsageEntry(
            name = "todo_list",
            kind = CapabilityUsageKind.TOOL,
            source = CapabilitySource.PERSONA,
            visibility = CapabilityVisibility.ALLOWED,
        )
        controller.setToolPin(tool, CapabilityPinMode.PINNED)
        controller.toggleToolVisibility("todo_list", enabled = false)
        controller.resetAllPins()
        assertTrue(api.pinUpdates.isEmpty())
        assertTrue(api.visibilityUpdates.isEmpty())
    }

    @Test fun toggleToolVisibilityReadsModifiesAndSavesRoleRule() = runTest {
        val api = FakeCapabilitiesApi().apply {
            visibilityHandler = {
                ToolVisibilityPolicies(roles = mapOf(ToolVisibilityRole.LEADER to ToolVisibilityRule(denylist = listOf("other"))))
            }
        }
        val controller = SkillsCapabilitiesController(api, "assistant")
        controller.toggleToolVisibility("search_web", enabled = false)
        assertEquals(1, api.visibilityUpdates.size)
        val saved = api.visibilityUpdates.single()
        assertEquals(listOf("search_web"), saved.roles[ToolVisibilityRole.MAIN]?.denylist)
        assertEquals(listOf("other"), saved.roles[ToolVisibilityRole.LEADER]?.denylist)
    }

    @Test fun legacyHub404DegradesGracefullyWithoutErrors() = runTest {
        val api = FakeCapabilitiesApi().apply {
            usageHandler = { _, _ -> throw CapabilityUnsupportedException() }
            surfaceHandler = { throw CapabilityUnsupportedException() }
            mcpHandler = { throw CapabilityUnsupportedException() }
        }
        val controller = SkillsCapabilitiesController(api, "assistant")
        controller.loadAll()

        val st = controller.state.value
        assertTrue(st.isLegacyHub)
        assertNull(st.usageError)
        assertNull(st.surfaceError)
        assertNull(st.mcpError)
        assertNull(st.notice)
    }

    @Test fun customMcpFormValidationCatchesInvalidInputsAndAllowsEditsKeepingCurrent() {
        for (reserved in ProtocolCompatibility.personaServers + "persona-desktop") {
            assertEquals(
                CustomMcpFormError.InvalidName,
                validateCustomMcpForm(CustomMcpFormInput(name = reserved, transport = McpTransport.STDIO, command = "npx")),
            )
        }
        assertEquals(
            CustomMcpFormError.MissingCommand,
            validateCustomMcpForm(CustomMcpFormInput(name = "docs", transport = McpTransport.STDIO, command = "  ")),
        )
        assertEquals(
            CustomMcpFormError.InvalidEnvKey("1BAD"),
            validateCustomMcpForm(
                CustomMcpFormInput(
                    name = "docs",
                    transport = McpTransport.STDIO,
                    command = "npx",
                    envEntries = listOf(CustomMcpEnvEntry("1BAD", "secret")),
                ),
            ),
        )
        assertEquals(
            CustomMcpFormError.InvalidUrl,
            validateCustomMcpForm(
                CustomMcpFormInput(name = "remote", transport = McpTransport.HTTP, url = "https://u:p@example.com/mcp"),
            ),
        )
        assertNull(
            validateCustomMcpForm(
                CustomMcpFormInput(name = "remote", transport = McpTransport.HTTP, url = "https://mcp.example.com/sse"),
            ),
        )

        val existing = ManagedMcpServer(
            name = "docs",
            source = McpServerSource.CUSTOM,
            transport = McpTransport.STDIO,
            command = "npx",
            enabled = true,
            pinMode = CapabilityPinMode.DEFAULT,
            envKeys = listOf("API_TOKEN"),
            hasSecrets = true,
        )
        // Edit keeping command blank preserves existing command on server
        assertNull(
            validateCustomMcpForm(
                CustomMcpFormInput(name = "docs", transport = McpTransport.STDIO, command = ""),
                existing = existing,
            ),
        )
        // Switching transport from stdio -> http requires a URL
        assertEquals(
            CustomMcpFormError.InvalidUrl,
            validateCustomMcpForm(
                CustomMcpFormInput(name = "docs", transport = McpTransport.HTTP, url = ""),
                existing = existing,
            ),
        )
    }

    @Test fun saveMcpServerClearsStalePinOverrideWhenRequested() = runTest {
        val api = FakeCapabilitiesApi()
        val controller = SkillsCapabilitiesController(api, "assistant")
        val err = controller.saveMcpServer(
            update = McpServerUpdate(
                name = "docs",
                source = McpServerSource.CUSTOM,
                enabled = McpServerEnablement.ENABLED,
                pinMode = CapabilityPinMode.PINNED,
            ),
            clearPinOverride = true,
        )
        assertNull(err)
        assertEquals(1, api.mcpUpdates.size)
        assertEquals(1, api.pinUpdates.size)
        val clearPin = api.pinUpdates.single() as CapabilityPinUpdate.Single
        assertEquals(CapabilityUsageKind.MCP_SERVER, clearPin.pin.kind)
        assertEquals(CapabilityPinScene.WILDCARD, clearPin.pin.scene)
        assertEquals(CapabilityPinMode.DEFAULT, clearPin.pin.mode)
        assertNotNull(controller.state.value.mcpServers)
        assertFalse(controller.state.value.busyKey != null)
    }

    // ------------------------------------------------------------------ generation fences

    private fun usageReport(scene: CapabilityScene, eagerBytes: Int): CapabilityUsage =
        CapabilityUsage(
            window = CapabilityWindow.DAYS_7,
            scene = scene,
            loadingScene = scene,
            eagerContextBytes = eagerBytes,
            recommendedBudgetBytes = 16384,
        )

    private fun toolEntry(name: String = "todo_list"): CapabilityUsageEntry = CapabilityUsageEntry(
        name = name,
        kind = CapabilityUsageKind.TOOL,
        source = CapabilitySource.PERSONA,
        effectiveState = CapabilityLoadingState.FOLDED,
        defaultState = CapabilityLoadingState.FOLDED,
    )

    private val pinnedTool = CapabilityPin(
        kind = CapabilityUsageKind.TOOL,
        name = "todo_list",
        scene = CapabilityPinScene.MAIN,
        mode = CapabilityPinMode.PINNED,
    )

    /** Starts one gated usage load (call #2); the first load and the write's refresh return [freshBytes]. */
    private fun gatedUsageApi(
        pins: List<CapabilityPin>,
        freshBytes: Int = 1111,
    ): Pair<SkillsCapabilitiesController, CompletableDeferred<CapabilityUsage>> {
        val gate = CompletableDeferred<CapabilityUsage>()
        var calls = 0
        val api = FakeCapabilitiesApi().apply {
            usageHandler = { _, _ ->
                if (++calls == 2) gate.await() else usageReport(CapabilityScene.MAIN, freshBytes)
            }
            pinningHandler = { CapabilityPinning(pins) }
            updatePinHandler = { CapabilityPinning(pins) }
        }
        return SkillsCapabilitiesController(api, "assistant") to gate
    }

    /** In-flight usage and MCP reads that stay suspended until the test releases their gates. */
    private data class FencedReads(
        val controller: SkillsCapabilitiesController,
        val api: FakeCapabilitiesApi,
        val usageGate: CompletableDeferred<CapabilityUsage>,
        val mcpGate: CompletableDeferred<ManagedMcpServers>,
    )

    private fun fencedReads(): FencedReads {
        val usageGate = CompletableDeferred<CapabilityUsage>()
        val mcpGate = CompletableDeferred<ManagedMcpServers>()
        val api = FakeCapabilitiesApi().apply {
            usageHandler = { _, _ -> usageGate.await() }
            mcpHandler = { mcpGate.await() }
        }
        return FencedReads(SkillsCapabilitiesController(api, "assistant"), api, usageGate, mcpGate)
    }

    private val failedMcpUpdate = McpServerUpdate(
        name = "docs",
        source = McpServerSource.CUSTOM,
        enabled = McpServerEnablement.ENABLED,
    )

    @Test fun staleToolSurfaceReadReturningAfterModeWriteDoesNotOverwrite() = runTest {
        val initial = ToolSurfaceStatus(ToolSurfaceMode.LEGACY, ToolSurfaceMode.LEGACY, ToolSurfaceSource.DEFAULT)
        val stale = initial.copy(configuredMode = ToolSurfaceMode.LEGACY, effectiveMode = ToolSurfaceMode.LEGACY)
        val gate = CompletableDeferred<ToolSurfaceStatus>()
        var calls = 0
        val api = FakeCapabilitiesApi().apply {
            surfaceHandler = { if (++calls == 1) initial else gate.await() }
        }
        val controller = SkillsCapabilitiesController(api, "assistant")
        controller.loadToolSurface()
        assertEquals(ToolSurfaceMode.LEGACY, controller.state.value.toolSurface?.configuredMode)

        val staleRead = async { controller.loadToolSurface() }
        runCurrent()
        assertTrue(controller.state.value.surfaceLoading)

        controller.setToolSurfaceMode(ToolSurfaceMode.COMPACT)
        assertEquals(ToolSurfaceMode.COMPACT, controller.state.value.toolSurface?.configuredMode)

        gate.complete(stale)
        staleRead.await()
        assertEquals(ToolSurfaceMode.COMPACT, controller.state.value.toolSurface?.configuredMode)
        assertFalse(controller.state.value.surfaceLoading)
    }

    @Test fun staleMcpReadReturningAfterServerSaveDoesNotOverwrite() = runTest {
        val old = ManagedMcpServers()
        val gate = CompletableDeferred<ManagedMcpServers>()
        var calls = 0
        val saved = ManagedMcpServer(
            name = "docs",
            source = McpServerSource.CUSTOM,
            transport = McpTransport.STDIO,
            command = "npx",
        )
        val api = FakeCapabilitiesApi().apply {
            mcpHandler = { if (++calls == 1) old else gate.await() }
            updateMcpHandler = { ManagedMcpServers(servers = listOf(saved)) }
        }
        val controller = SkillsCapabilitiesController(api, "assistant")
        controller.loadMcpServers()
        assertTrue(controller.state.value.mcpServers?.servers.isNullOrEmpty())

        val staleRead = async { controller.loadMcpServers() }
        runCurrent()
        controller.saveMcpServer(
            McpServerUpdate(
                name = "docs",
                source = McpServerSource.CUSTOM,
                enabled = McpServerEnablement.ENABLED,
            ),
        )
        assertEquals(listOf("docs"), controller.state.value.mcpServers?.servers?.map { it.name })

        gate.complete(old)
        staleRead.await()
        assertEquals(listOf("docs"), controller.state.value.mcpServers?.servers?.map { it.name })
        assertFalse(controller.state.value.mcpLoading)
    }

    @Test fun staleUsageReadAfterPinWriteDoesNotOverwriteNewPins() = runTest {
        val (controller, gate) = gatedUsageApi(listOf(pinnedTool))
        controller.loadUsage()
        val staleRead = async { controller.loadUsage() }
        runCurrent()

        controller.setToolPin(toolEntry(), CapabilityPinMode.PINNED)
        assertEquals(listOf(pinnedTool), controller.state.value.overrides)

        gate.complete(usageReport(CapabilityScene.MAIN, 9999))
        staleRead.await()
        assertEquals(1111, controller.state.value.usage?.eagerContextBytes)
        assertEquals(listOf(pinnedTool), controller.state.value.overrides)
    }

    @Test fun staleUsageReadAfterVisibilityWriteDoesNotOverwrite() = runTest {
        val (controller, gate) = gatedUsageApi(listOf(pinnedTool))
        controller.loadUsage()
        val staleRead = async { controller.loadUsage() }
        runCurrent()

        controller.toggleToolVisibility("search_web", enabled = false)

        gate.complete(usageReport(CapabilityScene.MAIN, 9999))
        staleRead.await()
        assertEquals(1111, controller.state.value.usage?.eagerContextBytes)
        assertEquals(listOf(pinnedTool), controller.state.value.overrides)
    }

    @Test fun staleUsageReadAfterResetDoesNotOverwrite() = runTest {
        val (controller, gate) = gatedUsageApi(emptyList())
        controller.loadUsage()
        val staleRead = async { controller.loadUsage() }
        runCurrent()

        controller.resetAllPins()

        gate.complete(usageReport(CapabilityScene.MAIN, 9999))
        staleRead.await()
        assertEquals(1111, controller.state.value.usage?.eagerContextBytes)
        assertTrue(controller.state.value.overrides.isEmpty())
    }

    @Test fun failedPinWriteWhileUsageReadInFlightClearsLoadingAfterStaleRead() = runTest {
        val fenced = fencedReads()
        fenced.api.updatePinHandler = { throw syntheticHttp500() }
        val staleUsage = async { fenced.controller.loadUsage() }
        runCurrent()
        assertTrue(fenced.controller.state.value.usageLoading)

        fenced.controller.setToolPin(toolEntry(), CapabilityPinMode.PINNED)

        // The write fails without a refresh, so it must clear the spinner itself before the stale read returns.
        assertFalse(fenced.controller.state.value.usageLoading)
        assertTrue(fenced.controller.state.value.notice?.error == true)

        fenced.usageGate.complete(usageReport(CapabilityScene.MAIN, 9999))
        staleUsage.await()
        assertFalse(fenced.controller.state.value.usageLoading)
        assertTrue(fenced.controller.state.value.notice?.error == true)
    }

    @Test fun failedVisibilityWriteWhileUsageReadInFlightClearsLoadingAfterStaleRead() = runTest {
        val fenced = fencedReads()
        fenced.api.updateVisibilityHandler = { throw syntheticHttp500() }
        val staleUsage = async { fenced.controller.loadUsage() }
        runCurrent()
        assertTrue(fenced.controller.state.value.usageLoading)

        fenced.controller.toggleToolVisibility("search_web", enabled = false)

        assertFalse(fenced.controller.state.value.usageLoading)
        assertTrue(fenced.controller.state.value.notice?.error == true)

        fenced.usageGate.complete(usageReport(CapabilityScene.MAIN, 9999))
        staleUsage.await()
        assertFalse(fenced.controller.state.value.usageLoading)
        assertTrue(fenced.controller.state.value.notice?.error == true)
    }

    @Test fun failedResetWhileUsageAndMcpReadsInFlightClearsBothLoadingsAfterStaleReads() = runTest {
        val fenced = fencedReads()
        fenced.api.updatePinHandler = { throw syntheticHttp500() }
        val staleUsage = async { fenced.controller.loadUsage() }
        val staleMcp = async { fenced.controller.loadMcpServers() }
        runCurrent()
        assertTrue(fenced.controller.state.value.usageLoading)
        assertTrue(fenced.controller.state.value.mcpLoading)

        fenced.controller.resetAllPins()

        assertFalse(fenced.controller.state.value.usageLoading)
        assertFalse(fenced.controller.state.value.mcpLoading)
        assertFalse(fenced.controller.state.value.resetting)
        assertTrue(fenced.controller.state.value.notice?.error == true)

        fenced.usageGate.complete(usageReport(CapabilityScene.MAIN, 9999))
        fenced.mcpGate.complete(ManagedMcpServers())
        staleUsage.await()
        staleMcp.await()
        assertFalse(fenced.controller.state.value.usageLoading)
        assertFalse(fenced.controller.state.value.mcpLoading)
        assertTrue(fenced.controller.state.value.notice?.error == true)
    }

    @Test fun failedMcpSaveWhileUsageAndMcpReadsInFlightClearsBothLoadingsAfterStaleReads() = runTest {
        val fenced = fencedReads()
        fenced.api.updateMcpHandler = { throw syntheticHttp500() }
        val staleUsage = async { fenced.controller.loadUsage() }
        val staleMcp = async { fenced.controller.loadMcpServers() }
        runCurrent()
        assertTrue(fenced.controller.state.value.usageLoading)
        assertTrue(fenced.controller.state.value.mcpLoading)

        assertEquals("", fenced.controller.saveMcpServer(failedMcpUpdate))

        assertFalse(fenced.controller.state.value.usageLoading)
        assertFalse(fenced.controller.state.value.mcpLoading)
        assertTrue(fenced.controller.state.value.notice?.error == true)

        fenced.usageGate.complete(usageReport(CapabilityScene.MAIN, 9999))
        fenced.mcpGate.complete(ManagedMcpServers())
        staleUsage.await()
        staleMcp.await()
        assertFalse(fenced.controller.state.value.usageLoading)
        assertFalse(fenced.controller.state.value.mcpLoading)
        assertTrue(fenced.controller.state.value.notice?.error == true)
    }

    // ------------------------------------------------------------------ plain-language failures

    private fun syntheticHttp500(): HubFailure =
        HubFailure(HubError.Server, message = "HTTP 500", status = 500)

    /** Asserts a write notice never shows a raw HTTP code or English transport wording. */
    private fun assertHumanWriteNotice(
        notice: SettingsNotice?,
        hubWords: String?,
        expectUnreachable: Boolean,
    ) {
        requireNotNull(notice)
        assertTrue(notice.error)
        when {
            hubWords != null -> {
                assertEquals(R.string.assistant_settings_plain, notice.text.id)
                assertEquals(hubWords, notice.text.args.single())
            }
            expectUnreachable -> assertEquals(
                DesignSystemR.string.designsystem_reason_unreachable,
                notice.text.id,
            )
            else -> {
                assertFalse(
                    "synthetic HTTP text leaked: ${notice.text.args.joinToString()}",
                    notice.text.id == R.string.assistant_settings_plain,
                )
                assertFalse(notice.text.args.any { it is String && it.startsWith("HTTP ") })
            }
        }
    }

    @Test fun readFailuresHideSyntheticHttpAndTransportButKeepHubWords() = runTest {
        val hubWords = "Another device changed this setting"
        data class Channel(
            val name: String,
            val load: suspend SkillsCapabilitiesController.() -> Unit,
            val errorOf: (SkillsCapabilitiesUiState) -> String?,
        )
        val channels = listOf(
            Channel("usage", { loadUsage() }, { it.usageError }),
            Channel("surface", { loadToolSurface() }, { it.surfaceError }),
            Channel("mcp", { loadMcpServers() }, { it.mcpError }),
        )
        val technicalFailures = listOf(
            "http500" to syntheticHttp500(),
            "timeout" to HubFailure(HubError.Timeout, message = "Timeout"),
            "dns" to UnknownHostException("Unable to resolve host \"hub.invalid\""),
            "socket" to SocketTimeoutException("timeout"),
        )
        for (channel in channels) {
            for ((label, failure) in technicalFailures) {
                val api = FakeCapabilitiesApi()
                when (channel.name) {
                    "usage" -> api.usageHandler = { _, _ -> throw failure }
                    "surface" -> api.surfaceHandler = { throw failure }
                    "mcp" -> api.mcpHandler = { throw failure }
                }
                val controller = SkillsCapabilitiesController(api, "assistant")
                channel.load(controller)
                assertEquals(
                    "${channel.name}/$label must render the localized blank fallback",
                    "",
                    channel.errorOf(controller.state.value),
                )
            }

            val api = FakeCapabilitiesApi()
            val hubConflict = HubFailure(HubError.Server, message = hubWords, status = 409)
            when (channel.name) {
                "usage" -> api.usageHandler = { _, _ -> throw hubConflict }
                "surface" -> api.surfaceHandler = { throw hubConflict }
                "mcp" -> api.mcpHandler = { throw hubConflict }
            }
            val controller = SkillsCapabilitiesController(api, "assistant")
            channel.load(controller)
            assertEquals(hubWords, channel.errorOf(controller.state.value))
        }
    }

    @Test fun writeFailuresReplaceHttpAndTransportButKeepHubWords() = runTest {
        val hubWords = "Another device changed this setting"
        data class WriteChannel(
            val name: String,
            val api: (Throwable) -> FakeCapabilitiesApi,
            val loadFirst: suspend SkillsCapabilitiesController.() -> Unit,
            val write: suspend SkillsCapabilitiesController.() -> Unit,
        )
        val initialSurface = ToolSurfaceStatus(
            ToolSurfaceMode.LEGACY,
            ToolSurfaceMode.LEGACY,
            ToolSurfaceSource.DEFAULT,
        )
        val mcpUpdate = McpServerUpdate(
            name = "docs",
            source = McpServerSource.CUSTOM,
            enabled = McpServerEnablement.ENABLED,
        )
        val channels = listOf(
            WriteChannel(
                "surface",
                { failure ->
                    FakeCapabilitiesApi().apply {
                        surfaceHandler = { initialSurface }
                        updateSurfaceHandler = { _, _ -> throw failure }
                    }
                },
                { loadToolSurface() },
                { setToolSurfaceMode(ToolSurfaceMode.COMPACT) },
            ),
            WriteChannel(
                "pin",
                { failure -> FakeCapabilitiesApi().apply { updatePinHandler = { throw failure } } },
                {},
                { setToolPin(toolEntry(), CapabilityPinMode.PINNED) },
            ),
            WriteChannel(
                "visibility",
                { failure -> FakeCapabilitiesApi().apply { updateVisibilityHandler = { throw failure } } },
                {},
                { toggleToolVisibility("search_web", enabled = false) },
            ),
            WriteChannel(
                "reset",
                { failure -> FakeCapabilitiesApi().apply { updatePinHandler = { throw failure } } },
                {},
                { resetAllPins() },
            ),
            WriteChannel(
                "mcp",
                { failure -> FakeCapabilitiesApi().apply { updateMcpHandler = { throw failure } } },
                {},
                { saveMcpServer(mcpUpdate) },
            ),
        )
        val cases = listOf(
            Triple(syntheticHttp500(), null, false),
            Triple(HubFailure(HubError.Timeout, message = "Timeout"), null, true),
            Triple(UnknownHostException("Unable to resolve host \"hub.invalid\""), null, true),
            Triple(SocketTimeoutException("timeout"), null, true),
            Triple(HubFailure(HubError.Server, message = hubWords, status = 409), hubWords, false),
        )
        for (channel in channels) {
            for ((failure, words, unreachable) in cases) {
                val controller = SkillsCapabilitiesController(channel.api(failure), "assistant")
                channel.loadFirst(controller)
                channel.write(controller)
                assertHumanWriteNotice(controller.state.value.notice, words, unreachable)
            }
        }
    }

    @Test fun mcpSaveFailureReturnedStringUsesBlankFallbackOrHubWords() = runTest {
        val hubWords = "Another device changed this setting"
        val update = McpServerUpdate(
            name = "docs",
            source = McpServerSource.CUSTOM,
            enabled = McpServerEnablement.ENABLED,
        )

        val http500 = SkillsCapabilitiesController(
            FakeCapabilitiesApi().apply { updateMcpHandler = { throw syntheticHttp500() } },
            "assistant",
        )
        assertEquals("", http500.saveMcpServer(update))

        val dns = SkillsCapabilitiesController(
            FakeCapabilitiesApi().apply {
                updateMcpHandler = { throw UnknownHostException("Unable to resolve host \"hub.invalid\"") }
            },
            "assistant",
        )
        assertEquals("", dns.saveMcpServer(update))

        val refused = SkillsCapabilitiesController(
            FakeCapabilitiesApi().apply {
                updateMcpHandler = { throw HubFailure(HubError.Server, message = hubWords, status = 409) }
            },
            "assistant",
        )
        assertEquals(hubWords, refused.saveMcpServer(update))
    }
}
