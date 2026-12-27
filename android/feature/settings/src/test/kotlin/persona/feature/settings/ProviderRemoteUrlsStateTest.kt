package persona.feature.settings

import android.content.Context
import android.content.res.Configuration
import android.content.res.Resources
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.runBlocking
import org.junit.Assert.*
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Machine
import persona.core.contracts.api.*
import java.util.Locale

/**
 * Unit tests for cross-computer provider Base URLs (`remote_base_url` and `machine_base_urls`):
 * loopback host detection, hydration preserving unknown/offline machines, minimal PATCH diffs,
 * explicit empty-string clears, URL and row validation, and plain-language en / zh / ja copy.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class ProviderRemoteUrlsStateTest {
    private val context: Context get() = ApplicationProvider.getApplicationContext()

    private class FakeHub : ProviderSetup {
        override val launcherScope = flowOf(true)
        val added = mutableListOf<NewProvider>()
        val updates = mutableListOf<Pair<String, ProviderUpdate>>()
        override suspend fun presets(): List<ProviderPreset> = emptyList()
        override suspend fun add(provider: NewProvider) { added += provider }
        override suspend fun update(name: String, changes: ProviderUpdate) { updates += name to changes }
    }

    private val machines = listOf(
        Machine("hub-box", "Studio Hub", online = true, kind = "local"),
        Machine("mac", "Work Mac", online = true, kind = "link"),
        Machine("work", "Work Linux", online = false, kind = "ssh"),
        Machine("pending", "New laptop", trust = "pending"),
        Machine("far~g0123abcd", "Other hub Mac", online = true),
    )

    private val stored = HubLauncher(
        name = "gate",
        source = "persona",
        kind = "launcher",
        agent = "claude",
        api = "messages",
        baseUrl = "http://localhost:8088",
        remoteBaseUrl = "https://gw.example.com",
        machineBaseUrls = mapOf(
            "work" to "https://gw-work.example.com",
            "ghost-offline" to "https://offline.example.com:8088",
        ),
        model = "m1",
        models = listOf(PresetModel("m1")),
        hasKey = true,
        auth = "bearer",
        share = Share.All,
    )

    private fun readyDraft(
        baseUrl: String = "http://localhost:8088",
        remoteBaseUrl: String = "",
        machineBaseUrls: List<MachineBaseUrlRow> = emptyList(),
    ) = NewProviderDraft(
        name = "gate",
        apiKey = "sk-test",
        kind = "launcher",
        api = "messages",
        baseUrl = baseUrl,
        model = "m1",
        models = listOf(PresetModel("m1")),
        remoteBaseUrl = remoteBaseUrl,
        machineBaseUrls = machineBaseUrls,
    )

    @Test fun loopbackDetectionMatchesServerRules() {
        val cases = listOf(
            "http://127.0.0.1:8088" to true,
            "http://127.1.2.3" to true,
            "http://localhost:8088/" to true,
            "http://gw.localhost" to true,
            "http://[::1]:8088" to true,
            "http://[0:0:0:0:0:0:0:1]:8088" to true,
            "http://[::ffff:127.0.0.1]:8088" to true,
            "http://[::ffff:7f00:1]:8088" to true,
            "https://LOCALHOST.:443/api" to true,
            "http://notlocalhost:8088" to false,
            "http://0177.0.0.1:8088" to false,
            "https://gw.example.com" to false,
            "http://198.51.100.10:8088" to false,
            "http://203.0.113.1" to false,
            "" to false,
            "not a url" to false,
            "https://127.0.0.1.example.com" to false,
            "ftp://127.0.0.1:8088" to false,
        )
        for ((url, expected) in cases) {
            assertEquals(url, expected, isLoopbackBaseUrl(url))
        }
    }

    @Test fun hydratesRemoteAndUnknownMachineBaseUrlsFromHubLauncher() {
        val draft = providerDraftOf(stored)
        assertEquals("https://gw.example.com", draft.remoteBaseUrl)
        assertEquals(
            listOf(
                MachineBaseUrlRow("ghost-offline", "https://offline.example.com:8088"),
                MachineBaseUrlRow("work", "https://gw-work.example.com"),
            ),
            draft.machineBaseUrls,
        )
    }

    @Test fun postOmitsEmptyRemoteUrlsAndTrimsProvidedValues() = runBlocking {
        val hub = FakeHub()
        val model = NewProviderModel(hub)
        model.prepare(null, scopeShown = true, machines = machines)
        model.load()

        model.edit(readyDraft())
        val plain = model.state.value.request!!
        assertNull(plain.remoteBaseUrl)
        assertNull(plain.machineBaseUrls)

        model.edit(readyDraft(
            remoteBaseUrl = "  https://gw.example.com  ",
            machineBaseUrls = listOf(MachineBaseUrlRow(" mac ", "  https://mac-lan.example.com:8088  ")),
        ))
        val withRemote = model.state.value.request!!
        assertEquals("https://gw.example.com", withRemote.remoteBaseUrl)
        assertEquals(mapOf("mac" to "https://mac-lan.example.com:8088"), withRemote.machineBaseUrls)
    }

    @Test fun putOmitsUnchangedRemoteUrlsToPreserveUnknownOfflineMachines() {
        val opened = providerDraftOf(stored)
        val update = providerUpdate(opened, stored)
        assertNull(update.remoteBaseUrl)
        assertNull(update.machineBaseUrls)
    }

    @Test fun putSendsMinimalPatchMapWhilePreservingUntouchedEntries() {
        val opened = providerDraftOf(stored)
        val edited = opened.copy(
            remoteBaseUrl = "  https://gw-new.example.com  ",
            machineBaseUrls = listOf(
                // untouched unknown machine stays in form and must be omitted from the patch map
                MachineBaseUrlRow("ghost-offline", "https://offline.example.com:8088"),
                // work removed, mac added
                MachineBaseUrlRow("mac", "  https://mac-tunnel.example.com  "),
            ),
        )
        val update = providerUpdate(edited, stored)
        assertEquals("https://gw-new.example.com", update.remoteBaseUrl)
        assertEquals(
            mapOf(
                "mac" to "https://mac-tunnel.example.com",
                "work" to "",
            ),
            update.machineBaseUrls,
        )
    }

    @Test fun putSendsExplicitEmptyStringsWhenClearingAllRemoteUrls() {
        val opened = providerDraftOf(stored)
        val cleared = opened.copy(remoteBaseUrl = "   ", machineBaseUrls = emptyList())
        val update = providerUpdate(cleared, stored)
        assertEquals("", update.remoteBaseUrl)
        assertEquals(
            mapOf(
                "ghost-offline" to "",
                "work" to "",
            ),
            update.machineBaseUrls,
        )
    }

    @Test fun emptyingUrlOfAlreadySavedMachineRowIsValidAndClearsOnPut() {
        val hub = FakeHub()
        val model = NewProviderModel(hub).also { it.prepare(stored, scopeShown = true, machines = machines) }
        val emptiedWork = model.state.value.draft.copy(
            machineBaseUrls = model.state.value.draft.machineBaseUrls.map { row ->
                if (row.machineId == "work") row.copy(url = "") else row
            },
        )
        model.edit(emptiedWork)
        assertNull(model.state.value.editProblem)
        assertTrue(model.state.value.canSaveEdit)
        assertEquals(mapOf("work" to ""), model.state.value.update!!.machineBaseUrls)
    }

    @Test fun validatesRemoteAndPerComputerUrlsWithoutBlockingHubProbe() {
        assertNull(remoteBaseUrlProblem(""))
        assertNull(remoteBaseUrlProblem("   "))
        assertNull(remoteBaseUrlProblem("https://gw.example.com"))
        assertNull(remoteBaseUrlProblem("  https://lan.example.com:8088  "))
        assertEquals(R.string.settings_pedit_url_scheme, remoteBaseUrlProblem("ftp://gw.example.com")?.id)
        assertEquals(R.string.settings_pedit_url_scheme, remoteBaseUrlProblem("not-a-url")?.id)
        assertEquals(R.string.settings_pedit_url_extras, remoteBaseUrlProblem("https://user:pw@gw.example.com")?.id)
        assertEquals(R.string.settings_pedit_url_extras, remoteBaseUrlProblem("https://gw.example.com?token=1")?.id)
        assertEquals(R.string.settings_pedit_url_extras, remoteBaseUrlProblem("https://gw.example.com#frag")?.id)

        val rows = listOf(
            MachineBaseUrlRow("", "https://a.example.com"),
            MachineBaseUrlRow("mac", "ftp://bad.example.com"),
            MachineBaseUrlRow("work", "https://work1.example.com"),
            MachineBaseUrlRow(" work ", "https://work2.example.com"),
            MachineBaseUrlRow("dev", ""),
        )
        val problems = machineBaseUrlProblems(rows)
        assertEquals(R.string.settings_pedit_machine_url_pick_machine, problems[0].machine?.id)
        assertNull(problems[0].url)
        assertNull(problems[1].machine)
        assertEquals(R.string.settings_pedit_url_scheme, problems[1].url?.id)
        assertEquals(R.string.settings_pedit_machine_url_duplicate, problems[2].machine?.id)
        assertEquals(R.string.settings_pedit_machine_url_duplicate, problems[3].machine?.id)
        assertNull(problems[4].machine)
        assertEquals(R.string.settings_pedit_url_required, problems[4].url?.id)

        // Invalid remote URL blocks Save on both new and edit forms, while hub reachability probe stays available.
        val model = NewProviderModel(FakeHub()).also { it.prepare(null, scopeShown = true, machines = machines) }
        model.edit(readyDraft(remoteBaseUrl = "ftp://bad.example.com"))
        assertFalse(model.state.value.canSave)
        assertNotNull(model.state.value.formProbe)

        val editing = NewProviderModel(FakeHub()).also { it.prepare(stored, scopeShown = true, machines = machines) }
        editing.edit(editing.state.value.draft.copy(remoteBaseUrl = "https://user:pass@bad.example.com"))
        assertFalse(editing.state.value.canSaveEdit)
        assertNotNull(editing.state.value.formProbe)
    }

    @Test fun confirmedMachinesExcludePendingAndOtherHubGroups() {
        val confirmed = confirmedRemoteUrlMachines(machines)
        assertEquals(listOf("hub-box", "mac", "work"), confirmed.map { it.id })
    }

    @Test fun providerSearchMatchesRemoteAndPerComputerAddresses() {
        val byRemote = ProviderGroups.of(listOf(stored), query = "gw.example.com", machineName = machineName(machines))
        assertEquals(listOf("gate"), byRemote.managed.map { it.name })
        val byMachineUrl = ProviderGroups.of(listOf(stored), query = "offline.example.com", machineName = machineName(machines))
        assertEquals(listOf("gate"), byMachineUrl.managed.map { it.name })
        val byMachineName = ProviderGroups.of(listOf(stored), query = "Work Linux", machineName = machineName(machines))
        assertEquals(listOf("gate"), byMachineName.managed.map { it.name })
    }

    @Test fun progressiveDisclosureHelpersMatchWebContract() {
        val publicBare = readyDraft(baseUrl = "https://gw.example.com")
        assertFalse(publicBare.needsLoopbackRemoteHint())
        assertFalse(publicBare.hasConfiguredRemoteBaseUrls())

        val loopbackBare = readyDraft(baseUrl = "http://localhost:8088")
        assertTrue(loopbackBare.needsLoopbackRemoteHint())

        val loopbackWithRemote = readyDraft(baseUrl = "http://localhost:8088", remoteBaseUrl = "https://gw.example.com")
        assertFalse(loopbackWithRemote.needsLoopbackRemoteHint())
        assertTrue(loopbackWithRemote.hasConfiguredRemoteBaseUrls())

        val loopbackWithMachine = readyDraft(
            baseUrl = "http://localhost:8088",
            machineBaseUrls = listOf(MachineBaseUrlRow("mac", "https://mac.example.com")),
        )
        assertFalse(loopbackWithMachine.needsLoopbackRemoteHint())

        val responsesApi = readyDraft(baseUrl = "http://localhost:8088").copy(kind = "api", api = "responses")
        assertFalse(responsesApi.supportsRemoteBaseUrls())
        assertFalse(responsesApi.needsLoopbackRemoteHint())
        assertTrue(responsesApi.copy(remoteBaseUrl = "https://gw.example.com").supportsRemoteBaseUrls())
    }

    @Test fun localizedStringsExistInEnZhJaWithoutInternalJargon() {
        val plainKeys = listOf(
            R.string.settings_pedit_url_required,
            R.string.settings_pedit_url_scheme,
            R.string.settings_pedit_url_extras,
            R.string.settings_pedit_machine_url_pick_machine,
            R.string.settings_pedit_machine_url_duplicate,
            R.string.settings_pedit_remote_urls_title,
            R.string.settings_pedit_remote_urls_optional,
            R.string.settings_pedit_remote_urls_configured,
            R.string.settings_pedit_remote_url_loopback_hint,
            R.string.settings_pedit_remote_base_url,
            R.string.settings_pedit_remote_base_url_hint,
            R.string.settings_pedit_machine_base_urls,
            R.string.settings_pedit_machine_base_urls_hint,
            R.string.settings_pedit_machine_url_add,
            R.string.settings_pedit_machine_url_computer,
            R.string.settings_pedit_machine_url_select,
            R.string.settings_pedit_machine_url_address,
            R.string.settings_pedit_machine_url_remove,
            R.string.settings_pedit_machine_url_cleared,
            R.string.settings_pedit_machine_url_no_computers,
            R.string.settings_providers_remote_base_url,
            R.string.settings_providers_machine_base_urls,
        )
        val formattedKeys = listOf(
            R.string.settings_pedit_machine_url_offline,
            R.string.settings_pedit_machine_url_unknown,
        )
        val jargon = Regex("loopback|err_scope_loopback|remote_base_url|machine_base_urls", RegexOption.IGNORE_CASE)

        fun resourcesFor(locale: Locale): Resources {
            val cfg = Configuration(context.resources.configuration)
            cfg.setLocale(locale)
            return context.createConfigurationContext(cfg).resources
        }

        val locales = listOf(Locale.ENGLISH, Locale.SIMPLIFIED_CHINESE, Locale.JAPANESE)
        val seenByKey = mutableMapOf<Int, MutableSet<String>>()
        for (locale in locales) {
            val res = resourcesFor(locale)
            for (key in plainKeys) {
                val text = res.getString(key)
                assertTrue("empty string for $locale", text.isNotBlank())
                assertFalse("jargon in $locale: $text", jargon.containsMatchIn(text))
                seenByKey.getOrPut(key) { mutableSetOf() } += text
            }
            for (key in formattedKeys) {
                val text = res.getString(key, "Work Mac")
                assertTrue("missing arg in $locale: $text", text.contains("Work Mac"))
                assertFalse("jargon in $locale: $text", jargon.containsMatchIn(text))
                seenByKey.getOrPut(key) { mutableSetOf() } += text
            }
        }
        // Confirm all three locales have distinct translations (not falling back to default English).
        for ((key, values) in seenByKey) {
            assertEquals("expected 3 distinct locale strings for $key: $values", 3, values.size)
        }
    }
}
