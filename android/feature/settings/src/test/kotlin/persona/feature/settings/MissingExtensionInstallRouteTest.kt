package persona.feature.settings

import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.api.CatalogExtension
import persona.core.contracts.api.ExtensionCatalog
import persona.core.contracts.api.ExtensionDetail
import persona.core.contracts.api.ExtensionMarket
import persona.core.contracts.api.ExtensionMarkets
import persona.core.contracts.api.ExtensionOperation
import persona.core.contracts.api.ExtensionPreview
import persona.core.contracts.api.ExtensionRemoval
import persona.core.contracts.api.MarketSignature
import persona.core.contracts.api.RequestManager
import persona.core.navigation.ExtensionCatalogRoute
import persona.core.navigation.ExtensionMarketRoute

class MissingExtensionInstallRouteTest {
    private val officialSigned = ExtensionMarket(
        id = "official",
        spec = "github:nwverse/persona-extensions",
        name = "Official extensions",
        official = true,
        signature = MarketSignature(state = "signed"),
    )
    private val officialUnsigned = ExtensionMarket(
        id = "official-legacy",
        spec = "github:nwverse/persona-extensions",
        name = "Official extensions",
        official = true,
    )
    private val officialBroken = ExtensionMarket(
        id = "official-broken",
        spec = "github:example/broken-market",
        name = "Broken",
        official = true,
        error = "rate limited",
    )
    private val thirdParty = ExtensionMarket(
        id = "community",
        spec = "https://plugins.example.com/",
        name = "Community",
        official = false,
    )

    private val catalog = ExtensionCatalog(
        markets = listOf(officialUnsigned, officialSigned, officialBroken, thirdParty),
        extensions = listOf(
            CatalogExtension(market = "official-legacy", id = "mail", name = "Mail", version = "1.0.0"),
            CatalogExtension(market = "official", id = "mail", name = "Mail", version = "1.0.0"),
            CatalogExtension(market = "official", id = "github", name = "GitHub", version = "0.8.0"),
            CatalogExtension(market = "official", id = "knowledge-history", name = "Chat history import", version = "1.0.0"),
            CatalogExtension(market = "official", id = "recording", name = "Recording", version = "1.2.0", installed = "1.2.0"),
            CatalogExtension(market = "official", id = "briefing", name = "Briefing", version = "1.0.0", problem = "needs newer hub"),
            CatalogExtension(market = "official-broken", id = "second-opinion", name = "Second opinion", version = "1.0.0"),
            CatalogExtension(market = "community", id = "web-publishing", name = "Web publishing", version = "1.0.0"),
        ),
    )

    @Test
    fun findsOfficialSignedInstallItemForMissingExtensions() {
        val mail = findOfficialMarketInstallItem(catalog, "mail")
        assertEquals("official", mail?.market)
        assertEquals("mail", mail?.id)

        assertEquals(
            ExtensionCatalogRoute("official", "github", manager = "assistant"),
            resolveMissingExtensionRoute("github", hasExtensionManager = true, catalog = catalog, manager = "assistant"),
        )
        assertEquals(
            ExtensionCatalogRoute("official", "knowledge-history", manager = null),
            resolveMissingExtensionRoute("knowledge-history", hasExtensionManager = true, catalog = catalog),
        )
    }

    @Test
    fun fallsBackToUnsignedOfficialMarketWhenNoSignedMarketExists() {
        val legacyCatalog = ExtensionCatalog(
            markets = listOf(officialUnsigned),
            extensions = listOf(CatalogExtension(market = "official-legacy", id = "mail", name = "Mail", version = "1.0.0")),
        )
        assertEquals(
            ExtensionCatalogRoute("official-legacy", "mail"),
            resolveMissingExtensionRoute("mail", hasExtensionManager = true, catalog = legacyCatalog),
        )
    }

    @Test
    fun skipsInstalledProblematicBrokenOrUnofficialEntriesAndRespectsHubCapability() {
        assertNull(findOfficialMarketInstallItem(catalog, "recording"))
        assertNull(findOfficialMarketInstallItem(catalog, "briefing"))
        assertNull(findOfficialMarketInstallItem(catalog, "second-opinion"))
        assertNull(findOfficialMarketInstallItem(catalog, "web-publishing"))

        // Falls back to the marketplace list when the catalog is unavailable or has no installable official entry.
        assertEquals(
            ExtensionMarketRoute(),
            resolveMissingExtensionRoute("recording", hasExtensionManager = true, catalog = catalog),
        )
        assertEquals(
            ExtensionMarketRoute(),
            resolveMissingExtensionRoute("mail", hasExtensionManager = true, catalog = null),
        )
        // Explicit manager is preserved on fallback ExtensionMarketRoute as well.
        assertEquals(
            ExtensionMarketRoute(manager = "work"),
            resolveMissingExtensionRoute("recording", hasExtensionManager = true, catalog = catalog, manager = "work"),
        )
        assertEquals(
            ExtensionMarketRoute(manager = "work"),
            resolveMissingExtensionRoute("mail", hasExtensionManager = true, catalog = null, manager = "work"),
        )
        assertEquals(
            ExtensionMarketRoute(manager = null),
            resolveMissingExtensionRoute("mail", hasExtensionManager = true, catalog = null, manager = "  "),
        )
        // Older hubs without extension management show no install route.
        assertNull(
            resolveMissingExtensionRoute("mail", hasExtensionManager = false, catalog = catalog),
        )
    }

    @Test
    fun loadMissingExtensionCatalogScopesRequestManagerToPageOwner() = runBlocking {
        val seenManagers = mutableListOf<String?>()
        val seenQueries = mutableListOf<String>()
        val fakeMarkets = object : ExtensionMarkets {
            override suspend fun markets(): List<ExtensionMarket> = emptyList()
            override suspend fun addMarket(spec: String, token: String?): ExtensionMarket = error("unused")
            override suspend fun removeMarket(id: String) = Unit
            override suspend fun refreshMarket(id: String): ExtensionMarket = error("unused")
            override suspend fun setMarketToken(id: String, token: String): ExtensionMarket = error("unused")
            override suspend fun catalog(query: String, market: String?, refresh: Boolean): ExtensionCatalog {
                seenManagers += currentCoroutineContext()[RequestManager]?.id
                seenQueries += query
                return catalog
            }
            override suspend fun previewFromMarket(market: String, extension: String): ExtensionPreview = error("unused")
            override suspend fun install(preview: ExtensionPreview): ExtensionDetail = error("unused")
            override suspend fun upgrade(id: String, preview: ExtensionPreview): ExtensionDetail = error("unused")
            override suspend fun uninstall(id: String, keepData: Boolean, cascade: Boolean, members: Boolean): ExtensionRemoval = error("unused")
            override suspend fun autoUpgrades(): Boolean? = null
            override suspend fun setAutoUpgrades(auto: Boolean): Boolean = auto
            override suspend fun startFromMarket(market: String, extension: String): ExtensionOperation = error("unused")
            override suspend fun agree(preview: ExtensionPreview, upgradeOf: String?): ExtensionOperation = error("unused")
            override suspend fun startUninstall(id: String, keepData: Boolean, cascade: Boolean, members: Boolean): ExtensionOperation = error("unused")
            override suspend fun operations(): List<ExtensionOperation> = emptyList()
            override suspend fun operation(id: String): ExtensionOperation = error("unused")
            override suspend fun retryOperation(id: String): ExtensionOperation = error("unused")
            override suspend fun cancelOperation(id: String) = Unit
        }

        // Explicit page manager overrides any ambient RequestManager context.
        withContext(RequestManager("current-assistant")) {
            val loaded = loadMissingExtensionCatalog(fakeMarkets, "github", "work")
            assertEquals(catalog, loaded)
        }
        // Without explicit manager, inherits the ambient context unchanged.
        val inherited = loadMissingExtensionCatalog(fakeMarkets, "mail", null)
        assertEquals(catalog, inherited)
        val blank = loadMissingExtensionCatalog(fakeMarkets, "briefing", "   ")
        assertEquals(catalog, blank)

        assertEquals(listOf("work", null, null), seenManagers)
        assertEquals(listOf("github", "mail", "briefing"), seenQueries)
    }
}
