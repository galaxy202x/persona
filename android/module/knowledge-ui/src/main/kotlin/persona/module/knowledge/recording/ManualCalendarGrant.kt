package persona.module.knowledge.recording

import persona.core.contracts.generated.LarkMeetingJoinError
import persona.core.contracts.generated.MeetingsError
import java.net.URI
import java.util.Locale

/** How long a hub-issued manual OAuth `authorize_url` stays usable (matches the hub/web TTL). */
internal const val MANUAL_GRANT_TTL_MILLIS = 10L * 60L * 1000L

/**
 * Structured manual callback guidance on a `503 …_grant_unavailable` refusal (Issue #39762). The owner must register
 * [redirectUri] in the provider console ([consoleUrl]) before opening [authorizeUrl], which carries a one-time OAuth
 * state. Every field is already validated; [redirectUri] is null when the hub omitted it or sent an unsafe value, in
 * which case the UI must not point the owner at a callback address that is not shown.
 *
 * [authorizeUrl] is intentionally redacted from [toString] so it can never reach logs or crash reports.
 */
internal data class ManualCalendarGrant(
    val message: String? = null,
    val redirectUri: String? = null,
    val consoleUrl: String? = null,
    val authorizeUrl: String? = null,
    val expiresAtMillis: Long,
) {
    val hasCallbackAddress: Boolean get() = redirectUri != null
    val hasConsole: Boolean get() = consoleUrl != null
    val hasAuthorize: Boolean get() = authorizeUrl != null

    fun isExpired(nowMillis: Long): Boolean = nowMillis >= expiresAtMillis

    override fun toString(): String =
        "ManualCalendarGrant(message=$message, redirectUri=$redirectUri, " +
            "consoleUrl=$consoleUrl, authorizeUrl=<redacted>, expiresAtMillis=$expiresAtMillis)"
}

/**
 * Strictly validates an http/https URL with a legal non-empty host and no control characters, whitespace, backslash
 * or user info. Returns the trimmed input verbatim so a copied callback address is unchanged, or null when unsafe.
 */
internal fun safeManualHttpUrl(raw: String?): String? {
    val trimmed = raw?.trim()?.takeIf { it.isNotEmpty() } ?: return null
    if (trimmed.any { it.isISOControl() } || trimmed.any { it.isWhitespace() } || trimmed.contains('\\')) return null
    val uri = try {
        URI(trimmed)
    } catch (_: Exception) {
        return null
    }
    val scheme = uri.scheme?.lowercase(Locale.ROOT) ?: return null
    if (scheme != "http" && scheme != "https") return null
    val host = uri.host ?: return null
    if (!isLegalHttpHost(host) || uri.userInfo != null) return null
    return trimmed
}

/** Accepts a domain/IPv4 host or a bracketed IPv6 literal; rejects empty, bare-IPv6 and malformed hosts. */
internal fun isLegalHttpHost(host: String): Boolean {
    if (host.isEmpty()) return false
    if (host.startsWith("[") && host.endsWith("]")) {
        val literal = host.substring(1, host.length - 1)
        return literal.isNotEmpty() && literal.count { it == ':' } >= 2
    }
    if (host.contains(':')) return false
    return host.matches(HOST_REGEX)
}

private val HOST_REGEX =
    Regex("^[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?$")

/**
 * Builds manual guidance from a hub refusal. Returns null unless `manual == true` and at least one usable piece of
 * guidance is present, so an old hub or an empty body keeps the previous unavailable fallback.
 */
internal fun manualCalendarGrant(
    manual: Boolean?,
    errorMessage: String?,
    redirectUri: String?,
    consoleUrl: String?,
    authorizeUrl: String?,
    nowMillis: Long,
): ManualCalendarGrant? {
    if (manual != true) return null
    val message = errorMessage?.trim()?.takeIf { it.isNotEmpty() }
    val redirect = safeManualHttpUrl(redirectUri)
    val console = safeManualHttpUrl(consoleUrl)
    val authorize = safeManualHttpUrl(authorizeUrl)
    if (message == null && redirect == null && console == null && authorize == null) return null
    return ManualCalendarGrant(
        message = message,
        redirectUri = redirect,
        consoleUrl = console,
        authorizeUrl = authorize,
        expiresAtMillis = nowMillis + MANUAL_GRANT_TTL_MILLIS,
    )
}

internal fun manualCalendarGrant(error: LarkMeetingJoinError, nowMillis: Long): ManualCalendarGrant? =
    manualCalendarGrant(
        manual = error.manual,
        errorMessage = error.error,
        redirectUri = error.redirectUri,
        consoleUrl = error.consoleUrl,
        authorizeUrl = error.authorizeUrl,
        nowMillis = nowMillis,
    )

internal fun manualCalendarGrant(error: MeetingsError, nowMillis: Long): ManualCalendarGrant? =
    manualCalendarGrant(
        manual = error.manual,
        errorMessage = error.error,
        redirectUri = error.redirectUri,
        consoleUrl = error.consoleUrl,
        authorizeUrl = error.authorizeUrl,
        nowMillis = nowMillis,
    )
