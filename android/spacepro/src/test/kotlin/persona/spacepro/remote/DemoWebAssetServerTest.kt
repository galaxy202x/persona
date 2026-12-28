package persona.spacepro.remote

import java.io.ByteArrayInputStream
import java.io.FileNotFoundException
import java.io.InputStream
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class DemoWebAssetServerTest {
    @Test
    fun mapsDemoRootAndSpaRoutesToIndexHtml() {
        listOf("/", "/agents", "/todos", "/inbox", "/knowledge", "/machines", "/settings?tab=x").forEach { path ->
            val resolved = requireNotNull(DemoWebAssetServer.resolve("https://demo.persona.local$path"))
            assertTrue(resolved is DemoWebAssetServer.Resolution.Asset)
            val asset = resolved as DemoWebAssetServer.Resolution.Asset
            assertEquals("persona-web/index.html", asset.assetPath)
            assertEquals("text/html", asset.mimeType)
        }
    }

    @Test
    fun mapsSpatialCssFromSeparateDirectory() {
        val css = requireNotNull(DemoWebAssetServer.resolve("https://demo.persona.local/spacepro-spatial.css"))
        assertEquals(
            DemoWebAssetServer.Resolution.Asset("persona-web-shim/spacepro-spatial.css", "text/css"),
            css,
        )
    }

    @Test
    fun mapsStaticFilesFromWebDirectoryWithMimeTypes() {
        val cases = mapOf(
            "/assets/app.js" to ("persona-web/assets/app.js" to "application/javascript"),
            "/assets/app.mjs" to ("persona-web/assets/app.mjs" to "application/javascript"),
            "/assets/main.css" to ("persona-web/assets/main.css" to "text/css"),
            "/data/state.json" to ("persona-web/data/state.json" to "application/json"),
            "/icons/logo.svg" to ("persona-web/icons/logo.svg" to "image/svg+xml"),
            "/images/avatar.png" to ("persona-web/images/avatar.png" to "image/png"),
            "/images/hero.webp" to ("persona-web/images/hero.webp" to "image/webp"),
            "/fonts/app.woff2" to ("persona-web/fonts/app.woff2" to "font/woff2"),
            "/fonts/app.woff" to ("persona-web/fonts/app.woff" to "font/woff"),
            "/fonts/app.ttf" to ("persona-web/fonts/app.ttf" to "font/ttf"),
            "/wasm/app.wasm" to ("persona-web/wasm/app.wasm" to "application/wasm"),
        )
        cases.forEach { (path, expected) ->
            val resolved = DemoWebAssetServer.resolve("https://demo.persona.local$path")
            assertEquals(DemoWebAssetServer.Resolution.Asset(expected.first, expected.second), resolved)
        }
    }

    @Test
    fun rejectsPathTraversalBackslashNulAndEncodedVariants() {
        val hostile = listOf(
            "https://demo.persona.local/../secret.txt",
            "https://demo.persona.local/assets/../../secret.txt",
            "https://demo.persona.local/..%2fsecret.txt",
            "https://demo.persona.local/%2e%2e/secret.txt",
            "https://demo.persona.local/\\..\\secret.txt",
            "https://demo.persona.local/assets\\..\\secret.txt",
            "https://demo.persona.local/a\u0000/b.js",
            "https://demo.persona.local/a%00/b.js",
        )
        hostile.forEach { url ->
            val resolved = DemoWebAssetServer.resolve(url)
            assertTrue("$url should be rejected", resolved is DemoWebAssetServer.Resolution.Rejected)
        }
    }

    @Test
    fun rejectsWrongSchemeHostAndPort() {
        listOf(
            "http://demo.persona.local/",
            "https://evil.example/",
            "https://demo.persona.local.evil.example/",
            "https://demo.persona.local:8443/",
            "https://user@demo.persona.local/",
            "demo.persona.local/",
        ).forEach { url ->
            assertTrue(DemoWebAssetServer.resolve(url) is DemoWebAssetServer.Resolution.Rejected)
            assertFalse(DemoWebAssetServer.isDemoOrigin(url))
        }
    }

    @Test
    fun rejectsApiRoutesButKeepsAssetApiSuffixFiles() {
        assertTrue(DemoWebAssetServer.resolve("https://demo.persona.local/api/v1/health") is DemoWebAssetServer.Resolution.Missing)
        val asset = DemoWebAssetServer.resolve("https://demo.persona.local/assets/api.schema.json")
        assertTrue(asset is DemoWebAssetServer.Resolution.Asset)
    }

    @Test
    fun hubHelperOnlyAllowsExactShimFilesAtRoot() {
        assertEquals(
            DemoWebAssetServer.Resolution.Asset("persona-web-shim/spacepro-spatial.css", "text/css"),
            DemoWebAssetServer.resolveHubHelper("/spacepro-spatial.css"),
        )
        assertNull(DemoWebAssetServer.resolveHubHelper("/spacepro-demo-shim.js"))
        listOf(
            "/../spacepro-spatial.css",
            "/assets/spacepro-spatial.css",
            "/index.html",
            "/spacepro-spatial.css/../x.js",
            null,
            "",
        ).forEach { path ->
            assertNull(DemoWebAssetServer.resolveHubHelper(path))
        }
    }

    @Test
    fun normalizesSpaRoutesAndRejectsTraversal() {
        assertEquals("/agents", DemoWebAssetServer.normalizeSpaRoute("/agents"))
        assertEquals("/settings?tab=extensions", DemoWebAssetServer.normalizeSpaRoute("/settings?tab=extensions"))
        assertNull(DemoWebAssetServer.normalizeSpaRoute("/../secret"))
        assertNull(DemoWebAssetServer.normalizeSpaRoute("//evil.example"))
        assertNull(DemoWebAssetServer.normalizeSpaRoute("/a\\b"))
    }

    @Test
    fun bundledWebDemoRequiresSpaEntryAndSpatialCss() {
        val bundled = fakeAssetManager(
            "persona-web/index.html" to "<html></html>",
            "persona-web-shim/spacepro-spatial.css" to "body {}",
        )
        assertTrue(DemoWebAssetServer.hasBundledWebDemo(bundled))

        val missingCss = fakeAssetManager(
            "persona-web/index.html" to "<html></html>",
        )
        assertFalse(DemoWebAssetServer.hasBundledWebDemo(missingCss))

        val missingEntry = fakeAssetManager(
            "persona-web-shim/spacepro-spatial.css" to "body {}",
        )
        assertFalse(DemoWebAssetServer.hasBundledWebDemo(missingEntry))
    }

    private fun fakeAssetManager(vararg files: Pair<String, String>): (String) -> InputStream {
        val contents = files.toMap()
        return { fileName ->
            val content = contents[fileName] ?: throw FileNotFoundException(fileName)
            ByteArrayInputStream(content.toByteArray())
        }
    }
}
