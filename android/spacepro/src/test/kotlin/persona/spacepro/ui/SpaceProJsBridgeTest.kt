package persona.spacepro.ui

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.spacepro.hooks.PicoOsHooks

class SpaceProJsBridgeTest {
    private val demoPage = "https://demo.persona.local/agents"
    private val hubPage = "https://hub.example.test:8443/inbox"
    private val hubOrigin = "https://hub.example.test:8443"

    @Test
    fun allowsDemoAndPairedHubOriginsButRejectsThirdParty() {
        assertTrue(SpaceProJsBridge.isAllowedPageUrl(demoPage, hubOrigin))
        assertTrue(SpaceProJsBridge.isAllowedPageUrl(hubPage, hubOrigin))
        assertTrue(SpaceProJsBridge.isAllowedPageUrl("https://hub.example.test/todos", "https://hub.example.test"))

        assertFalse(SpaceProJsBridge.isAllowedPageUrl("https://evil.example.test/", hubOrigin))
        assertFalse(SpaceProJsBridge.isAllowedPageUrl("http://hub.example.test/", hubOrigin))
        assertFalse(SpaceProJsBridge.isAllowedPageUrl("https://hub.example.test:9443/", hubOrigin))
        assertFalse(SpaceProJsBridge.isAllowedPageUrl(null, hubOrigin))
        assertFalse(SpaceProJsBridge.isAllowedPageUrl(demoPage, null))
        assertFalse(SpaceProJsBridge.isAllowedPageUrl("https://demo.persona.local.evil/", null))
    }

    @Test
    fun dispatchesActionsOnlyAfterOriginCheckAndOnSuppliedMainQueue() {
        val calls = mutableListOf<String>()
        val posted = mutableListOf<() -> Unit>()
        val actions = object : SpaceProJsBridge.Actions {
            override fun openVoiceOrb() { calls += "voice" }
            override fun openQrPairing() { calls += "qr" }
            override fun openConnectionSetup() { calls += "setup" }
            override fun openAgentWindow(machineId: String, sessionId: String) {
                calls += "agent:$machineId:$sessionId"
            }
            override fun openRemoteScreen(machineId: String) { calls += "screen:$machineId" }
            override fun exitDemo() { calls += "exit" }
            override fun switchToNativeSpatialUi() { calls += "native" }
        }

        val bridge = SpaceProJsBridge(
            currentPageUrl = { demoPage },
            allowedHubUrl = { hubOrigin },
            mode = "demo",
            appearance = { "system" },
            language = { "zh-Hans" },
            actions = actions,
            postToMain = { posted += it },
        )

        bridge.openVoiceOrb()
        bridge.openQrPairing()
        bridge.openConnectionSetup()
        bridge.openAgentWindow("mac", "session-1")
        bridge.openRemoteScreen("mac")
        bridge.exitDemo()
        bridge.switchToNativeSpatialUi()
        assertEquals(7, posted.size)
        assertEquals(emptyList<String>(), calls)

        posted.forEach { it() }
        assertEquals(
            listOf(
                "voice",
                "qr",
                "setup",
                "agent:mac:session-1",
                "screen:mac",
                "exit",
                "native",
            ),
            calls,
        )

        val rejected = SpaceProJsBridge(
            currentPageUrl = { "https://evil.example.test/" },
            allowedHubUrl = { hubOrigin },
            mode = "hub",
            appearance = { "light" },
            language = { "en" },
            actions = actions,
            postToMain = { posted += it },
        )
        rejected.openVoiceOrb()
        rejected.openAgentWindow("mac", "session-2")
        assertEquals(7, posted.size)
    }

    @Test
    fun rejectsBlankAgentTargets() {
        var agentCalled = false
        var remoteCalled = false
        val bridge = SpaceProJsBridge(
            currentPageUrl = { hubPage },
            allowedHubUrl = { hubOrigin },
            mode = "hub",
            appearance = { "light" },
            language = { "en" },
            actions = object : SpaceProJsBridge.Actions {
                override fun openVoiceOrb() = Unit
                override fun openQrPairing() = Unit
                override fun openConnectionSetup() = Unit
                override fun openAgentWindow(machineId: String, sessionId: String) { agentCalled = true }
                override fun openRemoteScreen(machineId: String) { remoteCalled = true }
                override fun exitDemo() = Unit
                override fun switchToNativeSpatialUi() = Unit
            },
            postToMain = { it() },
        )
        bridge.openAgentWindow("", "session")
        bridge.openAgentWindow("machine", " ")
        bridge.openRemoteScreen(" ")
        assertFalse(agentCalled)
        assertFalse(remoteCalled)
    }

    @Test
    fun hubModeRejectsDemoOriginActionsAndPlatformInfo() {
        var voiceCalled = false
        var exitCalled = false
        val bridge = SpaceProJsBridge(
            currentPageUrl = { "https://demo.persona.local/" },
            allowedHubUrl = { hubOrigin },
            mode = "hub",
            appearance = { "light" },
            language = { "en" },
            actions = object : SpaceProJsBridge.Actions {
                override fun openVoiceOrb() { voiceCalled = true }
                override fun openQrPairing() = Unit
                override fun openConnectionSetup() = Unit
                override fun openAgentWindow(machineId: String, sessionId: String) = Unit
                override fun openRemoteScreen(machineId: String) = Unit
                override fun exitDemo() { exitCalled = true }
                override fun switchToNativeSpatialUi() = Unit
            },
            postToMain = { it() },
        )

        bridge.openVoiceOrb()
        assertEquals("", bridge.getPlatformInfo())
        assertFalse(voiceCalled)

        val hubBridge = SpaceProJsBridge(
            currentPageUrl = { hubPage },
            allowedHubUrl = { hubOrigin },
            mode = "hub",
            appearance = { "light" },
            language = { "en" },
            actions = object : SpaceProJsBridge.Actions {
                override fun openVoiceOrb() = Unit
                override fun openQrPairing() = Unit
                override fun openConnectionSetup() = Unit
                override fun openAgentWindow(machineId: String, sessionId: String) = Unit
                override fun openRemoteScreen(machineId: String) = Unit
                override fun exitDemo() { exitCalled = true }
                override fun switchToNativeSpatialUi() = Unit
            },
            postToMain = { it() },
        )

        hubBridge.exitDemo()
        assertFalse(exitCalled)
    }

    @Test
    fun platformInfoReportsFixedContractForAllowedOrigin() {
        val bridge = SpaceProJsBridge(
            currentPageUrl = { demoPage },
            allowedHubUrl = { hubOrigin },
            mode = "demo",
            appearance = { "dark" },
            language = { "zh-Hans" },
            actions = object : SpaceProJsBridge.Actions {
                override fun openVoiceOrb() = Unit
                override fun openQrPairing() = Unit
                override fun openConnectionSetup() = Unit
                override fun openAgentWindow(machineId: String, sessionId: String) = Unit
                override fun openRemoteScreen(machineId: String) = Unit
                override fun exitDemo() = Unit
                override fun switchToNativeSpatialUi() = Unit
            },
        )
        assertEquals(
            """{"platform":"pico-space-pro","mode":"demo","appearance":"dark","language":"zh-Hans"}""",
            bridge.getPlatformInfo(),
        )
    }

    @Test
    fun demoStateStoreRoundTripsOnlyOnAuthorizedDemoOrigin() {
        val store = InMemoryDemoStateStore()
        val bridge = SpaceProJsBridge(
            currentPageUrl = { demoPage },
            allowedHubUrl = { hubOrigin },
            mode = "demo",
            appearance = { "system" },
            language = { "zh-Hans" },
            actions = noopActions(),
            demoStateStore = store,
        )

        assertEquals("", bridge.readDemoState())
        assertTrue(bridge.writeDemoState("""{"messages":[]}"""))
        assertEquals("""{"messages":[]}""", bridge.readDemoState())
        assertTrue(bridge.clearDemoState())
        assertEquals("", bridge.readDemoState())
        assertEquals(1, store.writes)
        assertEquals(1, store.clears)

        assertTrue(bridge.writeDemoState(""))
        assertEquals(2, store.clears)
        assertEquals("", bridge.readDemoState())
    }

    @Test
    fun demoStateStoreRejectsOversizedNullAndNonDemoAccess() {
        val store = InMemoryDemoStateStore()
        val demoBridge = SpaceProJsBridge(
            currentPageUrl = { demoPage },
            allowedHubUrl = { hubOrigin },
            mode = "demo",
            appearance = { "system" },
            language = { "zh-Hans" },
            actions = noopActions(),
            demoStateStore = store,
        )
        val maxJson = "x".repeat(2 * 1024 * 1024)
        val oversized = "x".repeat(2 * 1024 * 1024 + 1)

        assertTrue(demoBridge.writeDemoState(maxJson))
        assertFalse(demoBridge.writeDemoState(oversized))
        assertFalse(demoBridge.writeDemoState(null))
        assertEquals(maxJson, store.value)

        val hubBridge = SpaceProJsBridge(
            currentPageUrl = { demoPage },
            allowedHubUrl = { hubOrigin },
            mode = "hub",
            appearance = { "system" },
            language = { "zh-Hans" },
            actions = noopActions(),
            demoStateStore = store,
        )
        assertFalse(hubBridge.writeDemoState("{}"))
        assertEquals("", hubBridge.readDemoState())
        assertFalse(hubBridge.clearDemoState())

        val evilOriginBridge = SpaceProJsBridge(
            currentPageUrl = { "https://demo.persona.local.evil/" },
            allowedHubUrl = { hubOrigin },
            mode = "demo",
            appearance = { "system" },
            language = { "zh-Hans" },
            actions = noopActions(),
            demoStateStore = store,
        )
        assertFalse(evilOriginBridge.writeDemoState("{}"))
        assertEquals("", evilOriginBridge.readDemoState())
        assertFalse(evilOriginBridge.clearDemoState())

        assertEquals(0, store.clears)
    }

    @Test
    fun missingDemoStateStoreFailsClosedWithoutChangingExistingConstructionSignature() {
        val bridge = SpaceProJsBridge(
            currentPageUrl = { demoPage },
            allowedHubUrl = { hubOrigin },
            mode = "demo",
            appearance = { "system" },
            language = { "zh-Hans" },
            actions = noopActions(),
        )

        assertEquals("", bridge.readDemoState())
        assertFalse(bridge.writeDemoState("{}"))
        assertFalse(bridge.clearDemoState())
    }

    private fun noopActions() = object : SpaceProJsBridge.Actions {
        override fun openVoiceOrb() = Unit
        override fun openQrPairing() = Unit
        override fun openConnectionSetup() = Unit
        override fun openAgentWindow(machineId: String, sessionId: String) = Unit
        override fun openRemoteScreen(machineId: String) = Unit
        override fun exitDemo() = Unit
        override fun switchToNativeSpatialUi() = Unit
    }

    private class InMemoryDemoStateStore : SpaceProJsBridge.DemoStateStore {
        var value: String = ""
        var reads: Int = 0
        var writes: Int = 0
        var clears: Int = 0

        override fun read(): String {
            reads++
            return value
        }

        override fun write(json: String) {
            writes++
            value = json
        }

        override fun clear() {
            clears++
            value = ""
        }
    }

    @Test
    fun intentCommandsMapToDesktopRoutes() {
        assertEquals("/", SpaceProJsBridge.routeForIntent(PicoOsHooks.ResolvedIntentCommand.OpenAssistant))
        assertEquals("/agents", SpaceProJsBridge.routeForIntent(PicoOsHooks.ResolvedIntentCommand.OpenAgents))
        assertEquals("/todos", SpaceProJsBridge.routeForIntent(PicoOsHooks.ResolvedIntentCommand.ReviewNeedsYou))
        assertEquals("/", SpaceProJsBridge.routeForIntent(PicoOsHooks.ResolvedIntentCommand.EnterDemo))
        assertNull(SpaceProJsBridge.routeForIntent(PicoOsHooks.ResolvedIntentCommand.StartVoiceInput))
        assertNull(SpaceProJsBridge.routeForIntent(PicoOsHooks.ResolvedIntentCommand.StartQrPairing))
        assertNull(
            SpaceProJsBridge.routeForIntent(
                PicoOsHooks.ResolvedIntentCommand.OpenAgentWindow("m", "s"),
            ),
        )
        assertNull(
            SpaceProJsBridge.routeForIntent(PicoOsHooks.ResolvedIntentCommand.OpenRemoteScreen("m")),
        )
    }

    @Test
    fun normalizesRoutesAndEncodesJavaScriptStringLiterals() {
        assertEquals("/agents", SpaceProJsBridge.normalizeRoute("/agents"))
        assertEquals("/settings?tab=extensions", SpaceProJsBridge.normalizeRoute("/settings?tab=extensions"))
        assertNull(SpaceProJsBridge.normalizeRoute("/../escape"))
        assertNull(SpaceProJsBridge.normalizeRoute("//evil.example"))
        assertEquals("'/agents'", SpaceProJsBridge.javaScriptString("/agents"))
        assertEquals("'/a\\'b'", SpaceProJsBridge.javaScriptString("/a'b"))
        val encoded = SpaceProJsBridge.javaScriptString("a'b\\c\nd\re\u2028f\u2029<g>")
        assertEquals(
            "'a\\'b\\\\c\\nd\\re\\u2028f\\u2029\\u003cg\\u003e'",
            encoded,
        )
        assertTrue(encoded.contains("\\n"))
        assertTrue(encoded.contains("\\r"))
        assertTrue(encoded.contains("\\u2028"))
        assertTrue(encoded.contains("\\u2029"))
        assertFalse(encoded.contains('\n'))
        assertFalse(encoded.contains('\r'))
        assertFalse(encoded.contains('\u2028'))
        assertFalse(encoded.contains('\u2029'))
        assertFalse(encoded.contains('<'))
        assertFalse(encoded.contains('>'))
    }
}
