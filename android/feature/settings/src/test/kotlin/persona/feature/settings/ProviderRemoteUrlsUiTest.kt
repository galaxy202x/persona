package persona.feature.settings

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.flowOf
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Machine
import persona.core.contracts.api.*
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme

/**
 * Compose UI tests for Android Settings › Models › Model providers cross-computer Base URLs:
 * progressive disclosure, plain-language loopback guidance, hydration & unknown-ID preservation,
 * minimal PATCH save payloads, explicit clears, inline validation, and ProviderDetailPage display.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1600dp-xhdpi")
class ProviderRemoteUrlsUiTest {
    @get:Rule val rule = createComposeRule()

    private val machines = listOf(
        Machine("hub-box", "Studio Hub", online = true, kind = "local"),
        Machine("mac", "MacBook Pro", online = true, kind = "link"),
        Machine("work", "Work Linux", online = false, kind = "ssh"),
    )

    private class RecordingHub(
        private val detail: HubLauncher,
    ) : ProviderSetup {
        override val launcherScope = flowOf(true)
        val updates = mutableListOf<Pair<String, ProviderUpdate>>()
        override suspend fun presets(): List<ProviderPreset> = emptyList()
        override suspend fun add(provider: NewProvider) {}
        override suspend fun update(name: String, changes: ProviderUpdate) { updates += name to changes }
        override suspend fun launchers(): List<HubLauncher> = listOf(detail)
        override suspend fun launcher(name: String): HubLauncher = detail
    }

    private fun textField(tag: String): SemanticsNodeInteraction =
        rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag(tag)))

    @Test fun loopbackBaseUrlAutoExpandsWithPlainLanguageGuidanceAndClearsWhenConfigured() {
        val loopbackProvider = HubLauncher(
            name = "local-gw",
            source = "persona",
            kind = "launcher",
            agent = "claude",
            api = "messages",
            baseUrl = "http://localhost:8088",
            model = "m1",
            models = listOf(PresetModel("m1")),
            hasKey = true,
            auth = "bearer",
            share = Share.All,
        )
        val hub = RecordingHub(loopbackProvider)
        rule.setContent {
            PersonaTheme {
                Box(Modifier.width(400.dp).height(1600.dp).background(PersonaTheme.palette.background)) {
                    NewProviderPage(hub, onBack = {}, onSaved = {}, existing = loopbackProvider, machines = machines)
                }
            }
        }

        rule.onNodeWithTag("loopback-base-url-hint").assertExists()
        rule.onNodeWithText("This address only works on the computer running the Persona server", substring = true).assertExists()
        rule.onNodeWithTag("remote-base-url-input").assertExists()

        // Entering a cross-computer address clears the loopback warning guidance.
        textField("remote-base-url-input").performTextInput("https://gw.example.com")
        rule.waitForIdle()
        rule.onNodeWithTag("loopback-base-url-hint").assertDoesNotExist()
    }

    @Test fun publicBaseUrlStartsCollapsedAndExpandsOnDemand() {
        val publicProvider = HubLauncher(
            name = "public-gw",
            source = "persona",
            kind = "launcher",
            agent = "claude",
            api = "messages",
            baseUrl = "https://gw.example.com",
            model = "m1",
            models = listOf(PresetModel("m1")),
            hasKey = true,
            auth = "bearer",
            share = Share.All,
        )
        val hub = RecordingHub(publicProvider)
        rule.setContent {
            PersonaTheme {
                Box(Modifier.width(400.dp).height(1600.dp).background(PersonaTheme.palette.background)) {
                    NewProviderPage(hub, onBack = {}, onSaved = {}, existing = publicProvider, machines = machines)
                }
            }
        }

        rule.onNodeWithTag("loopback-base-url-hint").assertDoesNotExist()
        rule.onNodeWithTag("remote-urls-toggle").assertExists()
        rule.onNodeWithText("Optional").assertExists()
        rule.onNodeWithTag("remote-base-url-input").assertDoesNotExist()

        rule.onNodeWithTag("remote-urls-toggle").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("remote-base-url-input").assertExists()
    }

    @Test fun switchingPublicBaseUrlToLoopbackAutoExpandsAndShowsGuidance() {
        val publicProvider = HubLauncher(
            name = "public-gw",
            source = "persona",
            kind = "launcher",
            agent = "claude",
            api = "messages",
            baseUrl = "https://gw.example.com",
            model = "m1",
            models = listOf(PresetModel("m1")),
            hasKey = true,
            auth = "bearer",
            share = Share.All,
        )
        val hub = RecordingHub(publicProvider)
        rule.setContent {
            PersonaTheme {
                Box(Modifier.width(400.dp).height(1600.dp).background(PersonaTheme.palette.background)) {
                    NewProviderPage(hub, onBack = {}, onSaved = {}, existing = publicProvider, machines = machines)
                }
            }
        }

        rule.onNodeWithTag("remote-base-url-input").assertDoesNotExist()
        rule.onNodeWithText("https://gw.example.com").performTextReplacement("http://localhost:8088")
        rule.waitForIdle()

        rule.onNodeWithTag("loopback-base-url-hint").assertExists()
        rule.onNodeWithTag("remote-base-url-input").assertExists()
    }

    @Test fun hydratesUnknownMachineAndSavesMinimalDiffForEditAddRemoveAndClear() {
        val existing = HubLauncher(
            name = "gate",
            source = "persona",
            kind = "launcher",
            agent = "claude",
            api = "messages",
            baseUrl = "http://localhost:8088",
            remoteBaseUrl = "https://gw.example.com",
            machineBaseUrls = mapOf(
                "work" to "https://work-old.example.com",
                "unknown-dev" to "https://unknown-dev.example.com:8088",
            ),
            model = "m1",
            models = listOf(PresetModel("m1")),
            hasKey = true,
            auth = "bearer",
            share = Share.All,
        )
        val hub = RecordingHub(existing)
        rule.setContent {
            PersonaTheme {
                Box(Modifier.width(400.dp).height(1600.dp).background(PersonaTheme.palette.background)) {
                    NewProviderPage(hub, onBack = {}, onSaved = {}, existing = existing, machines = machines)
                }
            }
        }

        // Unknown computer ID and offline computer both appear hydrated.
        rule.onNodeWithText("unknown-dev (not connected)").assertExists()
        rule.onNodeWithText("Work Linux (offline)").assertExists()

        // Edit work's URL (row index 1 since sorted: unknown-dev, work), add a row (auto-picks Studio Hub or MacBook Pro).
        textField("machine-base-url-input-1").performTextReplacement("  https://work-new.example.com  ")
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("machine-base-url-add"))
        rule.onNodeWithTag("machine-base-url-add").performClick()
        rule.waitForIdle()
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("machine-base-url-input-2"))
        textField("machine-base-url-input-2").performTextInput(" https://hub-box.example.com:9000 ")
        rule.waitForIdle()

        rule.onNodeWithText("Save").assertIsEnabled().performClick()
        rule.waitForIdle()

        val (name, sent) = hub.updates.single()
        assertEquals("gate", name)
        assertNull("untouched remote_base_url omitted", sent.remoteBaseUrl)
        assertEquals(
            mapOf(
                "work" to "https://work-new.example.com",
                "hub-box" to "https://hub-box.example.com:9000",
            ),
            sent.machineBaseUrls,
        )
    }

    @Test fun clearingRemoteUrlAndRemovingMachineRowSendsExplicitEmptyStrings() {
        val existing = HubLauncher(
            name = "gate",
            source = "persona",
            kind = "launcher",
            agent = "claude",
            api = "messages",
            baseUrl = "http://localhost:8088",
            remoteBaseUrl = "https://gw.example.com",
            machineBaseUrls = mapOf(
                "mac" to "https://mac.example.com",
                "work" to "https://work.example.com",
            ),
            model = "m1",
            models = listOf(PresetModel("m1")),
            hasKey = true,
            auth = "bearer",
            share = Share.All,
        )
        val hub = RecordingHub(existing)
        rule.setContent {
            PersonaTheme {
                Box(Modifier.width(400.dp).height(1600.dp).background(PersonaTheme.palette.background)) {
                    NewProviderPage(hub, onBack = {}, onSaved = {}, existing = existing, machines = machines)
                }
            }
        }

        textField("remote-base-url-input").performTextClearance()
        // Row 0 is "mac" (sorted before "work"); remove it.
        rule.onNodeWithTag("machine-base-url-remove-0").performClick()
        rule.waitForIdle()

        rule.onNodeWithText("Save").assertIsEnabled().performClick()
        rule.waitForIdle()

        val (_, sent) = hub.updates.single()
        assertEquals("", sent.remoteBaseUrl)
        assertEquals(mapOf("mac" to ""), sent.machineBaseUrls)
    }

    @Test fun invalidUrlsAndDuplicateComputersDisableSaveUntilFixed() {
        val existing = HubLauncher(
            name = "gate",
            source = "persona",
            kind = "launcher",
            agent = "claude",
            api = "messages",
            baseUrl = "http://localhost:8088",
            model = "m1",
            models = listOf(PresetModel("m1")),
            hasKey = true,
            auth = "bearer",
            share = Share.All,
        )
        val hub = RecordingHub(existing)
        rule.setContent {
            PersonaTheme {
                Box(Modifier.width(400.dp).height(1600.dp).background(PersonaTheme.palette.background)) {
                    NewProviderPage(hub, onBack = {}, onSaved = {}, existing = existing, machines = machines)
                }
            }
        }

        textField("remote-base-url-input").performTextInput("ftp://invalid.example.com")
        rule.waitForIdle()
        rule.onNodeWithText("Save").assertIsNotEnabled()
        rule.onAllNodesWithText("The URL must start with http(s)://").onFirst().assertExists()

        textField("remote-base-url-input").performTextReplacement("https://gw.example.com")
        rule.waitForIdle()
        rule.onNodeWithText("Save").assertIsEnabled()

        // Add two rows and point both at MacBook Pro to trigger duplicate validation.
        rule.onNodeWithTag("machine-base-url-add").performClick()
        rule.onNodeWithTag("machine-base-url-add").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("machine-base-url-picker-0").performClick()
        rule.onAllNodesWithText("MacBook Pro").onLast().performClick()
        textField("machine-base-url-input-0").performTextInput("https://mac1.example.com")
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("machine-base-url-picker-1"))
        rule.onNodeWithTag("machine-base-url-picker-1").performClick()
        rule.onAllNodesWithText("MacBook Pro").onLast().performClick()
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("machine-base-url-input-1"))
        textField("machine-base-url-input-1").performTextInput("https://mac2.example.com")
        rule.waitForIdle()

        rule.onNodeWithText("Save").assertIsNotEnabled()
        rule.onAllNodesWithText("Each computer can only have one address").onFirst().assertExists()

        // Clearing row 1's computer selection also blocks Save.
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("machine-base-url-picker-1"))
        rule.onNodeWithTag("machine-base-url-picker-1").performClick()
        rule.onAllNodesWithText("Choose a computer…").onLast().performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Save").assertIsNotEnabled()
        rule.onAllNodesWithText("Choose a computer").onFirst().assertExists()

        // Switch row 1 to Work Linux (offline) and enter invalid URL with credentials.
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("machine-base-url-picker-1"))
        rule.onNodeWithTag("machine-base-url-picker-1").performClick()
        rule.onAllNodesWithText("Work Linux (offline)").onLast().performClick()
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("machine-base-url-input-1"))
        textField("machine-base-url-input-1").performTextReplacement("https://user:pass@work.example.com")
        rule.waitForIdle()
        rule.onNodeWithText("Save").assertIsNotEnabled()

        // Fix URL to re-enable Save.
        textField("machine-base-url-input-1").performTextReplacement("https://work.example.com")
        rule.waitForIdle()
        rule.onNodeWithText("Save").assertIsEnabled()
    }

    @Test fun providerDetailPageShowsConfiguredRemoteAndPerComputerAddressesInLightAndDark() {
        val provider = HubLauncher(
            name = "local-gw",
            source = "persona",
            kind = "launcher",
            agent = "claude",
            api = "messages",
            baseUrl = "http://localhost:8088",
            remoteBaseUrl = "https://gw.example.com",
            machineBaseUrls = mapOf(
                "mac" to "https://mac.example.com",
                "unknown-dev" to "https://unknown-dev.example.com:8088",
            ),
            model = "m1",
            models = listOf(PresetModel("m1")),
            hasKey = true,
            auth = "bearer",
            share = Share.All,
        )
        val hub = RecordingHub(provider)
        var dark by mutableStateOf(false)
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.testTag("surface").width(400.dp).height(1200.dp).background(PersonaTheme.palette.background)) {
                    ProviderDetailPage(hub, "local-gw", machines, onBack = {})
                }
            }
        }

        for (isDark in listOf(false, true)) {
            dark = isDark
            rule.waitForIdle()
            rule.onNodeWithText("Other computers").assertExists()
            rule.onNodeWithText("https://gw.example.com").assertExists()
            rule.onNodeWithText("Per-computer addresses").assertExists()
            rule.onNodeWithText("MacBook Pro").assertExists()
            rule.onNodeWithText("https://mac.example.com").assertExists()
            rule.onNodeWithText("unknown-dev").assertExists()
            rule.onNodeWithText("https://unknown-dev.example.com:8088").assertExists()

            val bitmap = rule.onNodeWithTag("surface").captureToImage().asAndroidBitmap()
            val bg = bitmap.getPixel(1, 1)
            var drawn = 0
            for (y in 0 until bitmap.height step 7) for (x in 0 until bitmap.width step 7) {
                if (bitmap.getPixel(x, y) != bg) drawn++
            }
            assertTrue("expected non-blank render (dark=$isDark)", drawn > 100)
        }
    }
}
