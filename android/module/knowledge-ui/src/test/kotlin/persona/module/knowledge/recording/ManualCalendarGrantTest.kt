package persona.module.knowledge.recording

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.generated.LarkMeetingJoinError
import persona.core.contracts.generated.LarkMeetingJoinErrorCode
import persona.core.contracts.generated.MeetingsError
import persona.core.contracts.generated.MeetingsErrorCode

class ManualCalendarGrantTest {

    private val now = 1_000_000L

    @Test fun validHttpUrlsAreKeptVerbatim() {
        val url = "https://console.example.com/app/cli_123/redirect?a=1"
        assertEquals(url, safeManualHttpUrl("  $url  "))
        assertEquals("https://example.com:8443/cb", safeManualHttpUrl("https://example.com:8443/cb"))
        assertEquals("https://example.com", safeManualHttpUrl("https://example.com"))
    }

    @Test fun unsafeOrMalformedUrlsAreRejected() {
        assertNull(safeManualHttpUrl(null))
        assertNull(safeManualHttpUrl(""))
        assertNull(safeManualHttpUrl("   "))
        assertNull(safeManualHttpUrl("javascript:alert(1)"))
        assertNull(safeManualHttpUrl("ftp://example.com/cb"))
        assertNull(safeManualHttpUrl("https://"))
        assertNull(safeManualHttpUrl("https://user:pass@example.com/cb"))
        assertNull(safeManualHttpUrl("https://user@example.com/cb"))
        assertNull(safeManualHttpUrl("https://example.com\n/cb"))
        assertNull(safeManualHttpUrl("https://example.com\t/cb"))
        assertNull(safeManualHttpUrl("https://exa mple.com/cb"))
        assertNull(safeManualHttpUrl("https://example.com\\@evil.com/cb"))
        assertNull(safeManualHttpUrl("not a url"))
        assertNull(safeManualHttpUrl("https://exa_mple.com"))
    }

    @Test fun manualGrantParsesAllFieldsAndExpiry() {
        val error = LarkMeetingJoinError(
            error = "Add the callback URL",
            code = LarkMeetingJoinErrorCode.LarkCalendarGrantUnavailable,
            manual = true,
            redirectUri = "https://persona.example/lark-oauth",
            consoleUrl = "https://console.example.com/app/cli",
            authorizeUrl = "https://auth.example.com/authorize?state=one-time-secret",
        )
        val grant = manualCalendarGrant(error, now)
        assertNotNull(grant)
        assertEquals("https://persona.example/lark-oauth", grant!!.redirectUri)
        assertEquals("https://console.example.com/app/cli", grant.consoleUrl)
        assertEquals("https://auth.example.com/authorize?state=one-time-secret", grant.authorizeUrl)
        assertEquals(now + MANUAL_GRANT_TTL_MILLIS, grant.expiresAtMillis)
        assertTrue(grant.hasCallbackAddress)
        assertTrue(grant.hasConsole)
        assertTrue(grant.hasAuthorize)
    }

    @Test fun meetingsErrorManualFieldsParseToo() {
        val error = MeetingsError(
            error = "manual",
            code = MeetingsErrorCode.CalendarGrantUnavailable,
            manual = true,
            redirectUri = "https://hub.example/cb",
            consoleUrl = "https://console.example",
            authorizeUrl = "https://auth.example?state=x",
        )
        val grant = manualCalendarGrant(error, now)
        assertNotNull(grant)
        assertEquals("https://hub.example/cb", grant!!.redirectUri)
    }

    @Test fun notManualOrEmptyGuidanceReturnsNullForOldHubFallback() {
        assertNull(
            manualCalendarGrant(
                manual = null, errorMessage = "x", redirectUri = "https://e.com",
                consoleUrl = null, authorizeUrl = null, nowMillis = now,
            ),
        )
        assertNull(
            manualCalendarGrant(
                manual = false, errorMessage = "x", redirectUri = "https://e.com",
                consoleUrl = null, authorizeUrl = null, nowMillis = now,
            ),
        )
        // manual=true but nothing usable: keep the standard fallback rather than an empty card.
        assertNull(
            manualCalendarGrant(
                manual = true, errorMessage = "  ", redirectUri = "javascript:bad",
                consoleUrl = "ftp://bad", authorizeUrl = "https://", nowMillis = now,
            ),
        )
    }

    @Test fun missingOrInvalidRedirectStillBuildsGenericGuidance() {
        // P3: no callback address -> the card must use generic copy and hide the address block.
        val missing = manualCalendarGrant(
            manual = true, errorMessage = null, redirectUri = null,
            consoleUrl = "https://console.example", authorizeUrl = "https://auth.example", nowMillis = now,
        )
        assertNotNull(missing)
        assertFalse(missing!!.hasCallbackAddress)
        assertTrue(missing.hasConsole)
        assertTrue(missing.hasAuthorize)

        val invalid = manualCalendarGrant(
            manual = true, errorMessage = null, redirectUri = "javascript:alert(1)",
            consoleUrl = "https://console.example", authorizeUrl = "https://auth.example", nowMillis = now,
        )
        assertNotNull(invalid)
        assertNull(invalid!!.redirectUri)
        assertFalse(invalid.hasCallbackAddress)
        assertTrue(invalid.hasConsole)
        assertTrue(invalid.hasAuthorize)
    }

    @Test fun expiryAndToStringRedactAuthorizeUrl() {
        val grant = manualCalendarGrant(
            manual = true, errorMessage = null, redirectUri = "https://e.com/cb",
            consoleUrl = null, authorizeUrl = "https://auth.example?state=top-secret-state", nowMillis = now,
        )!!
        assertFalse(grant.isExpired(now))
        assertTrue(grant.isExpired(now + MANUAL_GRANT_TTL_MILLIS))
        val rendered = grant.toString()
        assertFalse(rendered.contains("top-secret-state"))
        assertTrue(rendered.contains("<redacted>"))
        // Callback address is not sensitive and stays visible in the debug description.
        assertTrue(rendered.contains("https://e.com/cb"))
    }
}
