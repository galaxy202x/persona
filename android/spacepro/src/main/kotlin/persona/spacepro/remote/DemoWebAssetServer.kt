package persona.spacepro.remote

import android.content.res.AssetManager
import android.webkit.WebResourceRequest
import android.webkit.WebResourceResponse
import java.io.ByteArrayInputStream
import java.io.IOException
import java.io.InputStream
import java.net.URI
import java.net.URLDecoder

/**
 * Offline Demo source mapping for the Mac-desktop web shell.
 *
 * The virtual origin is fixed to `https://demo.persona.local/`. The PICO-specific stylesheet is served from
 * `persona-web-shim/`; all other files come from `persona-web/`. Extensionless non-`/api/` routes fall back to the
 * SPA entry point. Path resolution is pure JVM logic so the security matrix can be unit tested without Android.
 */
object DemoWebAssetServer {
    const val DEMO_ORIGIN = "https://demo.persona.local"
    const val DEMO_HOST = "demo.persona.local"
    const val SHIM_DIRECTORY = "persona-web-shim"
    const val WEB_DIRECTORY = "persona-web"
    const val SPA_ENTRY = "$WEB_DIRECTORY/index.html"

    const val SPATIAL_CSS = "spacepro-spatial.css"
    private val SHIM_FILES = setOf(SPATIAL_CSS)

    private val MIME_TYPES = mapOf(
        "html" to "text/html",
        "htm" to "text/html",
        "js" to "application/javascript",
        "mjs" to "application/javascript",
        "css" to "text/css",
        "json" to "application/json",
        "svg" to "image/svg+xml",
        "png" to "image/png",
        "jpg" to "image/jpeg",
        "jpeg" to "image/jpeg",
        "webp" to "image/webp",
        "gif" to "image/gif",
        "ico" to "image/x-icon",
        "woff2" to "font/woff2",
        "woff" to "font/woff",
        "ttf" to "font/ttf",
        "otf" to "font/otf",
        "wasm" to "application/wasm",
        "map" to "application/json",
        "txt" to "text/plain",
        "xml" to "application/xml",
    )

    sealed interface Resolution {
        data class Asset(val assetPath: String, val mimeType: String) : Resolution
        data class Rejected(val reason: String) : Resolution
        data class Missing(val reason: String) : Resolution
    }

    /** Validates the virtual Demo origin and resolves its asset or SPA fallback without touching Android assets. */
    fun resolve(url: String?): Resolution {
        if (url.isNullOrBlank()) return Resolution.Rejected("empty_url")
        val uri = runCatching { URI(url) }.getOrNull() ?: return Resolution.Rejected("invalid_url")
        if (!isDemoOrigin(url)) return Resolution.Rejected("wrong_origin")
        val rawPath = uri.rawPath?.takeIf { it.isNotBlank() } ?: "/"
        val decodedPath = decodePath(rawPath)
        if (decodedPath == null) return Resolution.Rejected("invalid_path")
        val segments = normalizeSegments(decodedPath) ?: return Resolution.Rejected("path_escape")

        if (segments.isEmpty() || segments.all { it.isEmpty() }) {
            return spaEntry()
        }

        val last = segments.last()
        if (last == "api" || segments.firstOrNull() == "api") {
            return Resolution.Missing("api_route_not_available")
        }

        if (last in SHIM_FILES && segments.size == 1) {
            return asset("$SHIM_DIRECTORY/$last")
        }

        return if (hasFileExtension(last)) {
            asset("$WEB_DIRECTORY/${segments.joinToString("/")}")
        } else {
            spaEntry()
        }
    }

    /** Resolves only the same-origin PICO helper files used by an already-paired Hub page. */
    fun resolveHubHelper(path: String?): Resolution.Asset? {
        val rawPath = path?.takeIf { it.isNotBlank() } ?: return null
        val decoded = decodePath(rawPath) ?: return null
        val segments = normalizeSegments(decoded) ?: return null
        if (segments.size != 1) return null
        val file = segments.single()
        if (file !in SHIM_FILES) return null
        return Resolution.Asset("$SHIM_DIRECTORY/$file", mimeType(file))
    }

    fun normalizeSpaRoute(route: String?): String? {
        val raw = route?.trim().orEmpty()
        if (raw.isEmpty()) return "/"
        if (!raw.startsWith("/") || raw.startsWith("//")) return null
        if (raw.contains('\\') || raw.contains('\u0000') || raw.any { it.code < 0x20 }) return null
        val pathPart = raw.substringBefore('?').substringBefore('#')
        if (pathPart.length > 512) return null
        if (pathPart.split('/').any { it == ".." || it == "." }) return null
        return raw
    }

    fun isDemoOrigin(url: String?): Boolean {
        if (url.isNullOrBlank()) return false
        val uri = runCatching { URI(url) }.getOrNull() ?: return false
        if (!uri.scheme.equals("https", ignoreCase = true)) return false
        if (!uri.host.equals(DEMO_HOST, ignoreCase = true)) return false
        if (uri.rawUserInfo != null) return false
        val port = uri.port
        return port == -1 || port == 443
    }

    fun mimeType(path: String): String {
        val extension = path.substringAfterLast('.', missingDelimiterValue = "").lowercase()
        return MIME_TYPES[extension] ?: "application/octet-stream"
    }

    /** Whether the optional Mac web bundle and its PICO helper assets were packaged into this APK. */
    fun hasBundledWebDemo(assetOpener: (String) -> InputStream): Boolean =
        assetExists(assetOpener, SPA_ENTRY) &&
            assetExists(assetOpener, "$SHIM_DIRECTORY/$SPATIAL_CSS")

    fun hasBundledWebDemo(assetManager: AssetManager): Boolean =
        hasBundledWebDemo { path -> assetManager.open(path) }

    private fun assetExists(assetOpener: (String) -> InputStream, path: String): Boolean = try {
        assetOpener(path).use { true }
    } catch (_: IOException) {
        false
    }

    fun interceptDemoRequest(assetManager: AssetManager, request: WebResourceRequest): WebResourceResponse =
        buildResponse(assetManager, resolve(request.url?.toString()))

    fun interceptHubLocalRequest(
        assetManager: AssetManager,
        request: WebResourceRequest,
        allowedHubUrl: String,
    ): WebResourceResponse? {
        val url = request.url?.toString() ?: return null
        if (!HubScreenPage.isSameHubOrigin(url, allowedHubUrl)) return null
        val path = runCatching { URI(url).rawPath }.getOrNull() ?: return null
        val helper = resolveHubHelper(path) ?: return null
        return buildResponse(assetManager, helper)
    }

    fun response(assetManager: AssetManager, url: String?): WebResourceResponse =
        buildResponse(assetManager, resolve(url))

    private fun buildResponse(assetManager: AssetManager, resolution: Resolution): WebResourceResponse =
        when (resolution) {
            is Resolution.Asset -> openAsset(assetManager, resolution)
            is Resolution.Rejected -> errorResponse(403, "Forbidden", resolution.reason)
            is Resolution.Missing -> errorResponse(404, "Not Found", resolution.reason)
        }

    private fun openAsset(assetManager: AssetManager, asset: Resolution.Asset): WebResourceResponse {
        return try {
            val stream = assetManager.open(asset.assetPath)
            val charset = charsetFor(asset.mimeType)
            WebResourceResponse(
                asset.mimeType,
                charset,
                200,
                "OK",
                securityHeaders(),
                stream,
            )
        } catch (_: IOException) {
            errorResponse(404, "Not Found", "asset_missing")
        }
    }

    private fun errorResponse(status: Int, reason: String, code: String): WebResourceResponse {
        val body = "Persona Demo Asset Server: $code".toByteArray(Charsets.UTF_8)
        return WebResourceResponse(
            "text/plain",
            "utf-8",
            status,
            reason,
            securityHeaders(),
            ByteArrayInputStream(body),
        )
    }

    private fun securityHeaders(): Map<String, String> = mapOf(
        "Cache-Control" to "no-store",
        "X-Content-Type-Options" to "nosniff",
    )

    private fun charsetFor(mimeType: String): String? = when {
        mimeType.startsWith("text/") ||
            mimeType == "application/javascript" ||
            mimeType == "application/json" ||
            mimeType == "application/xml" ||
            mimeType == "image/svg+xml" -> "utf-8"
        else -> null
    }

    private fun spaEntry(): Resolution = Resolution.Asset(SPA_ENTRY, mimeType(SPA_ENTRY))

    private fun asset(path: String): Resolution.Asset = Resolution.Asset(path, mimeType(path))

    private fun hasFileExtension(segment: String): Boolean =
        segment.substringAfterLast('.', missingDelimiterValue = "").isNotEmpty() &&
            !segment.endsWith('.')

    private fun decodePath(rawPath: String): String? {
        if (rawPath.contains('\\') || rawPath.contains('\u0000')) return null
        val decoded = runCatching {
            URLDecoder.decode(rawPath.replace("+", "%2B"), Charsets.UTF_8.name())
        }.getOrNull() ?: return null
        if (decoded.contains('\\') || decoded.contains('\u0000')) return null
        if (decoded.any { it.code < 0x20 }) return null
        return decoded
    }

    private fun normalizeSegments(decodedPath: String): List<String>? {
        val segments = decodedPath.split('/').filter { it.isNotEmpty() }
        if (segments.any { it == ".." }) return null
        return segments
    }
}
