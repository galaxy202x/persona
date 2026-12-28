package persona.spacepro.state

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonObject
import persona.core.contracts.CoreText
import persona.core.contracts.CoreTextFailure
import persona.core.contracts.Injected
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.ProtocolCompatibility
import persona.core.contracts.Resolution
import persona.core.contracts.api.ItemsErrorKind
import persona.core.contracts.api.ResolveOutcome
import persona.core.contracts.api.TunnelException
import persona.core.contracts.api.UsageDay
import persona.core.contracts.api.hubCodedFailure
import persona.core.domain.ServerWordedRefusalCodes
import persona.core.domain.answer.OutboundSenderRules
import persona.core.domain.parseInjected
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.PairedHub
import persona.core.hub.endpointKey
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.pairing.PairingInputParser
import persona.spacepro.remote.DemoWebAssetServer
import persona.spacepro.remote.HubScreenPage
import java.util.Locale

/** Pure stateless Hub URL, endpoint prioritization, health-probe, and authenticated web-route helpers. */
internal object SpatialHubEndpoints {
    const val DEFAULT_LOCAL_HUB_URL = "http://127.0.0.1:18660"

    fun filterAllowedHubUrls(address: String, candidates: List<String> = emptyList()): List<String> =
        (listOf(address) + candidates)
            .mapNotNull(PairingInputParser::normalizeConnectionUrl)
            .distinctBy(::endpointKey)

    fun pairedHubUrls(paired: PairedHub, previous: SecureHubStore.StoredHub?, loopback: Boolean): List<String> {
        val saved = previous?.takeIf { it.hubId == paired.hubId }
        val urls = filterAllowedHubUrls(paired.address, paired.candidates + listOfNotNull(saved?.address) + saved?.candidates.orEmpty())
        return if (loopback) prioritizeLoopbackUrls(urls) else urls
    }

    /** Keeps loopback endpoints ahead of LAN/remote fallbacks when paired over wireless adb reverse. */
    fun prioritizeLoopbackUrls(urls: List<String>): List<String> {
        val allowed = urls
            .mapNotNull(PairingInputParser::normalizeConnectionUrl)
            .distinctBy(::endpointKey)
        val loopback = allowed.filter(PairingInputParser::isLoopbackUrl)
        val others = allowed.filterNot(PairingInputParser::isLoopbackUrl)
        return (loopback + others).distinct()
    }

    /**
     * Selects the safest functional WebView endpoint for the active Hub.
     * Prefers loopback HTTP (`http://127.0.0.1:18660`) over self-signed loopback HTTPS (`https://127.0.0.1:18662`)
     * when paired with loopback so Android WebView WebSockets (`ws://`) connect without self-signed cert blocks.
     */
    fun resolveHubWebAccess(
        liveUrl: String,
        allAllowedUrls: List<String>,
        token: String,
        fingerprint: String?,
        systemOrigins: Set<String>,
    ): HubWebAccess? {
        if (token.isBlank()) return null
        val safeAllowedUrls = allAllowedUrls
            .mapNotNull { url -> PairingInputParser.normalizeUrl(url)?.takeIf(HubScreenPage::isAllowedHubUrl) }
            .distinctBy(::endpointKey)
        val loopbackHttp = safeAllowedUrls.firstOrNull { url ->
            url.startsWith("http://", ignoreCase = true) && PairingInputParser.isLoopbackUrl(url)
        }
        val trimmedLiveUrl = liveUrl.trim()
        val normalizedLive = PairingInputParser.normalizeUrl(trimmedLiveUrl)
            ?.takeIf(HubScreenPage::isAllowedHubUrl)
        if (normalizedLive == null) {
            val liveUri = runCatching { java.net.URI(trimmedLiveUrl) }.getOrNull()
            val liveHost = liveUri?.host
            val liveIsLoopback = liveHost != null && PairingInputParser.isLoopbackUrl(trimmedLiveUrl)
            val liveIsEmpty = trimmedLiveUrl.isEmpty()

            if ((liveIsLoopback || liveIsEmpty) && loopbackHttp != null) {
                return HubWebAccess(
                    hubUrl = loopbackHttp,
                    bearerToken = token,
                    hubFingerprint = null,
                    systemTrusted = true,
                    loopbackPreferred = true,
                )
            }

            val selectedHttps = safeAllowedUrls.firstOrNull { url ->
                url.startsWith("https://", ignoreCase = true) &&
                    liveHost != null &&
                    runCatching { java.net.URI(url).host }.getOrNull()
                        ?.equals(liveHost, ignoreCase = true) == true
            } ?: safeAllowedUrls.firstOrNull { url ->
                url.startsWith("https://", ignoreCase = true) &&
                    !PairingInputParser.isLoopbackUrl(url)
            } ?: if (liveIsEmpty) loopbackHttp else null

            if (selectedHttps == null) return null
            if (selectedHttps == loopbackHttp) {
                return HubWebAccess(
                    hubUrl = selectedHttps,
                    bearerToken = token,
                    hubFingerprint = null,
                    systemTrusted = true,
                    loopbackPreferred = true,
                )
            }
            val selectedSystemTrusted = fingerprint == null ||
                (HubScreenPage.originKey(selectedHttps)?.let { it in systemOrigins } == true)
            return HubWebAccess(
                hubUrl = selectedHttps,
                bearerToken = token,
                hubFingerprint = fingerprint,
                systemTrusted = selectedSystemTrusted,
                loopbackPreferred = PairingInputParser.isLoopbackUrl(selectedHttps),
            )
        }
        if (normalizedLive.startsWith("http://", ignoreCase = true) && PairingInputParser.isLoopbackUrl(normalizedLive)) {
            return HubWebAccess(
                hubUrl = normalizedLive,
                bearerToken = token,
                hubFingerprint = null,
                systemTrusted = true,
                loopbackPreferred = true,
            )
        }
        val liveSystemTrusted = fingerprint == null ||
            (HubScreenPage.originKey(normalizedLive)?.let { it in systemOrigins } == true)
        val liveIsLoopback = PairingInputParser.isLoopbackUrl(normalizedLive)
        if (
            loopbackHttp != null &&
            liveIsLoopback &&
            normalizedLive.startsWith("https://", ignoreCase = true) &&
            !liveSystemTrusted
        ) {
            return HubWebAccess(
                hubUrl = loopbackHttp,
                bearerToken = token,
                hubFingerprint = null,
                systemTrusted = true,
                loopbackPreferred = true,
            )
        }
        return HubWebAccess(
            hubUrl = normalizedLive,
            bearerToken = token,
            hubFingerprint = fingerprint,
            systemTrusted = liveSystemTrusted,
            loopbackPreferred = PairingInputParser.isLoopbackUrl(normalizedLive),
        )
    }

    /**
     * Builds a tokenless, same-origin Hub web URL for curated embedded full-parity views.
     * Authentication is handed off separately through [persona.core.hub.HubWebViewAuth] (short-lived
     * pair-code exchange + one-shot same-origin in-memory bootstrap) so long-lived device tokens never
     * appear in WebView URLs, fragments, or navigation history.
     */
    fun buildAuthenticatedWebUrl(access: HubWebAccess, path: String): String? {
        if (access.bearerToken.isBlank()) return null
        val base = PairingInputParser.normalizeUrl(access.hubUrl)
            ?.takeIf(HubScreenPage::isAllowedHubUrl)
            ?.trimEnd('/')
            ?: return null
        // Only the app's own curated workspace entries are allowed.
        val destination = HubWebDestination.entries.firstOrNull { it.routePath == path } ?: return null
        val baseUri = runCatching { java.net.URI(base) }.getOrNull() ?: return null
        if (baseUri.rawQuery != null || baseUri.rawFragment != null) return null
        val target = base + destination.routePath
        if (!HubScreenPage.isSameHubOrigin(target, base)) return null
        return target
    }

    /** Tokenless same-origin URL for the full Mac desktop web shell's SPA routes. */
    fun buildDesktopShellWebUrl(access: HubWebAccess, route: String): String? {
        if (access.bearerToken.isBlank()) return null
        val base = PairingInputParser.normalizeUrl(access.hubUrl)
            ?.takeIf(HubScreenPage::isAllowedHubUrl)
            ?.trimEnd('/')
            ?: return null
        val normalizedRoute = DemoWebAssetServer.normalizeSpaRoute(route) ?: return null
        val baseUri = runCatching { java.net.URI(base) }.getOrNull() ?: return null
        if (baseUri.rawQuery != null || baseUri.rawFragment != null) return null
        val target = base + normalizedRoute
        if (!HubScreenPage.isSameHubOrigin(target, base)) return null
        return target
    }

    fun parseLocalHealthPayload(endpoint: String, bodyText: String): LocalHubProbeState {
        val root = runCatching { JsonCodec.parseToJsonElement(bodyText).jsonObject }.getOrNull()
            ?: return LocalHubProbeState(probing = false, detected = false, endpoint = endpoint, lastError = "invalid_json")
        val ok = (root["ok"] as? JsonPrimitive)?.booleanOrNull ?: true
        val hubId = (root["hub_id"] as? JsonPrimitive)?.contentOrNull
            ?: (root["id"] as? JsonPrimitive)?.contentOrNull
        val hubName = (root["hub_name"] as? JsonPrimitive)?.contentOrNull
        val version = (root["version"] as? JsonPrimitive)?.contentOrNull
        val tlsPort = (root["tls_port"] as? JsonPrimitive)?.intOrNull
        val fp = (root["fp"] as? JsonPrimitive)?.contentOrNull
        val detected = ok && (!hubId.isNullOrBlank() || !version.isNullOrBlank())
        return LocalHubProbeState(
            probing = false,
            detected = detected,
            endpoint = endpoint,
            hubId = hubId,
            hubName = hubName,
            version = version,
            tlsPort = tlsPort,
            fingerprint = fp,
            lastError = if (detected) null else "unhealthy",
        )
    }
}

private val MESSAGE_SOURCE_KIND_ATTR_REGEX = Regex("\\bkind=\"message-source\"")
private const val SEGMENT_ONCE_ID_PREFIX = "segment-once:"
private const val SEGMENT_ONCE_RELAY_PREFIX = "segment-once:relay-"
private const val LEGACY_SUPERVISE_HEAD_PREFIX = "📋 督办：" // i18n-ignore: canonical legacy hub template prefix
private val STRICT_JSON = Json
private val RFC8259_NUMBER_REGEX = Regex("^-?(?:0|[1-9][0-9]*)(?:\\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$")

private enum class LeadingSourceMetaState {
    Absent,
    FencedOther,
    Supervision,
}

private data class LeadingSupervisionMeta(
    val state: LeadingSourceMetaState,
    val relayId: String? = null,
)

private fun isGoUnicodeSpace(c: Char): Boolean =
    c == '\t' || c == '\n' || c == '\u000B' || c == '\u000C' || c == '\r' || c == ' ' ||
        c == '\u0085' || c == '\u00A0' || Character.isSpaceChar(c)

private fun goTrimSpace(s: String): String = s.trim(::isGoUnicodeSpace)

private fun goEqualFoldAscii(candidate: String, asciiLowerTarget: String): Boolean {
    if (candidate.length != asciiLowerTarget.length) return false
    for (i in candidate.indices) {
        val t = asciiLowerTarget[i]
        val c = candidate[i]
        if (c == t) continue
        if (t in 'a'..'z' && (c == (t - 32) || (t == 'k' && c == '\u212A') || (t == 's' && c == '\u017F'))) continue
        return false
    }
    return true
}

private fun scanJsonStringEnd(json: String, startQuote: Int): Int {
    var i = startQuote + 1
    while (i < json.length) {
        when (json[i]) {
            '\\' -> i += 2
            '"' -> return i + 1
            else -> i++
        }
    }
    return -1
}

private fun scanJsonValueEnd(json: String, start: Int): Int {
    if (start >= json.length) return -1
    return when (json[start]) {
        '"' -> scanJsonStringEnd(json, start)
        '{', '[' -> {
            var depth = 0
            var i = start
            while (i < json.length) {
                when (json[i]) {
                    '"' -> {
                        val next = scanJsonStringEnd(json, i)
                        if (next < 0) return -1
                        i = next
                    }
                    '{', '[' -> {
                        depth++
                        i++
                    }
                    '}', ']' -> {
                        depth--
                        i++
                        if (depth == 0) return i
                    }
                    else -> i++
                }
            }
            -1
        }
        else -> {
            var i = start
            while (i < json.length) {
                val c = json[i]
                if (c == ',' || c == '}' || c == ' ' || c == '\t' || c == '\n' || c == '\r') break
                i++
            }
            if (i > start) i else -1
        }
    }
}

private fun hasOnlyValidRfc8259UnquotedTokens(json: String): Boolean {
    var i = 0
    val n = json.length
    while (i < n) {
        when (json[i]) {
            '"' -> {
                val next = scanJsonStringEnd(json, i)
                if (next < 0) return false
                i = next
            }
            '{', '}', '[', ']', ':', ',', ' ', '\t', '\n', '\r' -> i++
            else -> {
                val start = i
                while (i < n) {
                    val ch = json[i]
                    if (ch == ',' || ch == '}' || ch == ']' || ch == ':' ||
                        ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r'
                    ) break
                    i++
                }
                val token = json.substring(start, i)
                if (token != "true" && token != "false" && token != "null" &&
                    !RFC8259_NUMBER_REGEX.matches(token)
                ) {
                    return false
                }
            }
        }
    }
    return true
}

private fun forEachTopLevelJsonObjectMember(
    trimmedObjectJson: String,
    visitor: (key: String, value: JsonElement) -> Boolean,
): Boolean {
    if (trimmedObjectJson.length < 2 || trimmedObjectJson.first() != '{' || trimmedObjectJson.last() != '}') return false
    if (!hasOnlyValidRfc8259UnquotedTokens(trimmedObjectJson)) return false
    val validated = runCatching { STRICT_JSON.parseToJsonElement(trimmedObjectJson) as? JsonObject }.getOrNull()
        ?: return false
    var i = 1
    val limit = trimmedObjectJson.length - 1
    fun skipWs() {
        while (i < limit) {
            val c = trimmedObjectJson[i]
            if (c == ' ' || c == '\t' || c == '\n' || c == '\r') i++ else break
        }
    }
    skipWs()
    if (i == limit) return validated.isEmpty()
    while (i < limit) {
        if (trimmedObjectJson[i] != '"') return false
        val keyEnd = scanJsonStringEnd(trimmedObjectJson, i)
        if (keyEnd < 0 || keyEnd > limit) return false
        val key = runCatching {
            STRICT_JSON.decodeFromString<String>(trimmedObjectJson.substring(i, keyEnd))
        }.getOrNull() ?: return false
        i = keyEnd
        skipWs()
        if (i >= limit || trimmedObjectJson[i] != ':') return false
        i++
        skipWs()
        val valEnd = scanJsonValueEnd(trimmedObjectJson, i)
        if (valEnd < 0 || valEnd > limit) return false
        val value = runCatching {
            STRICT_JSON.parseToJsonElement(trimmedObjectJson.substring(i, valEnd))
        }.getOrNull() ?: return false
        if (!visitor(key, value)) return false
        i = valEnd
        skipWs()
        if (i == limit) return true
        if (trimmedObjectJson[i] != ',') return false
        i++
        skipWs()
    }
    return false
}

private fun firstNonWhitespaceIndex(raw: String): Int {
    var i = 0
    while (i < raw.length && raw[i].isWhitespace()) i++
    return i
}

private fun startsWithContextTagAt(raw: String, idx: Int): Boolean =
    idx < raw.length && (
        raw.startsWith("<persona-context", startIndex = idx) ||
            raw.startsWith("<jarvis-context", startIndex = idx)
        )

/**
 * Reads the first leading `kind="message-source"` JSON block using Go `encoding/json` semantics:
 * `strings.TrimSpace`, strict RFC 8259 token/object grammar, sequential left-to-right duplicate-key
 * processing, `bytes.EqualFold` field matching, strict value types, and JSON `null` no-op semantics.
 */
private fun readLeadingSupervisionMeta(raw: String): Pair<LeadingSupervisionMeta, Int> {
    val firstNonWs = firstNonWhitespaceIndex(raw)
    if (!startsWithContextTagAt(raw, firstNonWs)) return LeadingSupervisionMeta(LeadingSourceMetaState.Absent) to 0
    val (blocks, leadingEnd) = ProtocolCompatibility.findLeadingContextBlocks(raw)
    for (block in blocks) {
        if (!MESSAGE_SOURCE_KIND_ATTR_REGEX.containsMatchIn(block.attributes)) continue
        var author = ""
        var kind = ""
        var relayId = ""
        val parsed = forEachTopLevelJsonObjectMember(goTrimSpace(block.body)) { key, value ->
            if (value is JsonNull) return@forEachTopLevelJsonObjectMember true
            when {
                goEqualFoldAscii(key, "author") -> {
                    val str = (value as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull
                        ?: return@forEachTopLevelJsonObjectMember false
                    author = str
                }
                goEqualFoldAscii(key, "kind") -> {
                    val str = (value as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull
                        ?: return@forEachTopLevelJsonObjectMember false
                    kind = str
                }
                goEqualFoldAscii(key, "relay_id") -> {
                    val str = (value as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull
                        ?: return@forEachTopLevelJsonObjectMember false
                    relayId = str
                }
                goEqualFoldAscii(key, "turn_model") ||
                    goEqualFoldAscii(key, "conversation_id") ||
                    goEqualFoldAscii(key, "title") ||
                    goEqualFoldAscii(key, "push") ||
                    goEqualFoldAscii(key, "schedule_run_id") ||
                    goEqualFoldAscii(key, "reaction_id") ||
                    goEqualFoldAscii(key, "task_result_turn_id") -> {
                    if ((value as? JsonPrimitive)?.isString != true) {
                        return@forEachTopLevelJsonObjectMember false
                    }
                }
                goEqualFoldAscii(key, "owner_subscribed") ||
                    goEqualFoldAscii(key, "owner_quoted") -> {
                    val prim = value as? JsonPrimitive
                    if (prim == null || prim.isString || prim.booleanOrNull == null) {
                        return@forEachTopLevelJsonObjectMember false
                    }
                }
            }
            true
        }
        if (!parsed || author == "user" || kind != "supervision") {
            return LeadingSupervisionMeta(LeadingSourceMetaState.FencedOther) to leadingEnd
        }
        return LeadingSupervisionMeta(
            state = LeadingSourceMetaState.Supervision,
            relayId = relayId.takeIf(String::isNotEmpty),
        ) to leadingEnd
    }
    return LeadingSupervisionMeta(LeadingSourceMetaState.Absent) to leadingEnd
}

internal fun Injected.isSupervisionNotice(): Boolean =
    kind == "supervision" || (kind == "system" && state == "supervise")

private fun Injected.matchesSourceKind(sourceKind: String): Boolean = when (kind) {
    "supervision" -> sourceKind == "supervision"
    "system" -> state == "supervise" && sourceKind == "supervision"
    "followup" -> if (state == "daily" || state == "interval") sourceKind == "patrol" else sourceKind == "followup"
    "routine", "patrol" -> sourceKind == "patrol"
    "schedule_followup", "limit_continue" -> sourceKind == "followup"
    "extension_event" -> sourceKind == "extension"
    else -> false
}

internal fun Item.isSpatialSupervisionNotice(): Boolean {
    if (role != "user" || kind != "text") return false
    if (supervisionProvenanceConflictsWithEnvelope(text.orEmpty(), clientMsgId)) return false
    val explicitSourceKind = source?.kind?.takeIf(String::isNotEmpty)
    if (explicitSourceKind != null) return explicitSourceKind == "supervision"
    return injected?.isSupervisionNotice() == true
}

internal fun Item.effectiveSpatialInjected(): Injected? {
    val inj = injected ?: return null
    if (inj.isSupervisionNotice() && supervisionProvenanceConflictsWithEnvelope(text.orEmpty(), clientMsgId)) return null
    val explicitSourceKind = source?.kind?.takeIf(String::isNotEmpty) ?: return inj
    return inj.takeIf { it.matchesSourceKind(explicitSourceKind) }
}

private fun supervisionProvenanceConflictsWithEnvelope(text: String, clientMsgId: String?): Boolean {
    if (clientMsgId.isNullOrBlank() || !clientMsgId.startsWith(SEGMENT_ONCE_RELAY_PREFIX)) return false
    val firstNonWs = firstNonWhitespaceIndex(text)
    if (!startsWithContextTagAt(text, firstNonWs)) return false
    val (meta, _) = readLeadingSupervisionMeta(text)
    return meta.state == LeadingSourceMetaState.FencedOther ||
        (meta.relayId != null && clientMsgId != "$SEGMENT_ONCE_ID_PREFIX${meta.relayId}")
}

internal fun Item.spatialSupervisionDisplayLine(): String =
    injected?.takeIf { it.isSupervisionNotice() }
        ?.line
        ?.let(ProtocolCompatibility::stripSupervisionTags)
        ?.trim()
        .orEmpty()

private fun parseLegacySupervisionBody(body: String): Injected? {
    val trimmed = body.trimStart()
    if (!trimmed.startsWith(LEGACY_SUPERVISE_HEAD_PREFIX)) return null
    return parseInjected(trimmed)?.takeIf { it.isSupervisionNotice() }
}

internal fun legacySupervisionNoticeOf(item: Item): Injected? {
    if (item.role != "user" || item.kind != "text") return null
    if (item.injected != null || !item.source?.kind.isNullOrEmpty()) return null
    if (!item.from.isNullOrEmpty()) return null
    val raw = item.text.orEmpty()
    if (raw.isEmpty()) return null
    val clientId = item.clientMsgId.orEmpty()
    val firstNonWs = firstNonWhitespaceIndex(raw)
    if (firstNonWs >= raw.length) return null
    val hasContextTag = startsWithContextTagAt(raw, firstNonWs)
    if (clientId.isNotEmpty()) {
        if (!clientId.startsWith(SEGMENT_ONCE_RELAY_PREFIX) || !hasContextTag) return null
        val (meta, leadingEnd) = readLeadingSupervisionMeta(raw)
        if (meta.state != LeadingSourceMetaState.Supervision) return null
        val relayId = meta.relayId
        if (relayId != null && clientId != "$SEGMENT_ONCE_ID_PREFIX$relayId") return null
        val body = if (leadingEnd > 0) raw.substring(leadingEnd) else raw
        return parseLegacySupervisionBody(body)
            ?: Injected(kind = "system", state = "supervise", line = "")
    }
    if (!hasContextTag) {
        if (!raw.startsWith(LEGACY_SUPERVISE_HEAD_PREFIX, startIndex = firstNonWs)) return null
        val body = if (firstNonWs > 0) raw.substring(firstNonWs) else raw
        return parseLegacySupervisionBody(body)
    }
    val (meta, leadingEnd) = readLeadingSupervisionMeta(raw)
    val body = if (leadingEnd > 0) raw.substring(leadingEnd) else raw
    return when (meta.state) {
        LeadingSourceMetaState.Supervision ->
            parseLegacySupervisionBody(body)
                ?: Injected(kind = "system", state = "supervise", line = "")
        LeadingSourceMetaState.FencedOther -> null
        LeadingSourceMetaState.Absent -> parseLegacySupervisionBody(body)
    }
}

/** Pure stateless session-item merger, parity JSON decoders, and approval-receipt builders. */
internal object SpatialParityCodecs {
    /**
     * O(k) fast-path incremental merge when [incoming] items strictly append after [existing] with unique IDs
     * (the 99% streaming WS case); falls back to full dedupe+sort for out-of-order or updated items.
     * Wire provenance (`source`, `injected`) is kept strictly authoritative and never synthesized here.
     */
    fun mergeSessionItems(existing: List<Item>, incoming: List<Item>): List<Item> {
        if (incoming.isEmpty()) return existing
        if (existing.isEmpty() && incoming.size == 1) {
            return incoming
        }
        if (existing.isNotEmpty()) {
            val lastExistingSeq = existing.last().seq
            var existingSorted = true
            for (i in 1 until existing.size) {
                if (existing[i].seq < existing[i - 1].seq) {
                    existingSorted = false
                    break
                }
            }
            if (existingSorted) {
                var strictlyAfter = true
                var prevSeq = lastExistingSeq
                for (item in incoming) {
                    if (item.seq <= prevSeq) {
                        strictlyAfter = false
                        break
                    }
                    prevSeq = item.seq
                }
                if (strictlyAfter) {
                    // Verify incoming has distinct IDs internally AND no ID collision against existing (O(k)).
                    val incomingDistinct = when (incoming.size) {
                        1 -> true
                        2 -> incoming[0].id != incoming[1].id
                        else -> {
                            val seen = HashSet<String>(incoming.size)
                            incoming.all { seen.add(it.id) }
                        }
                    }
                    if (incomingDistinct) {
                        val existingIds = if (existing.size <= 32) null else HashSet<String>(existing.size).apply { existing.forEach { add(it.id) } }
                        val noCollision = incoming.all { inc ->
                            if (existingIds != null) inc.id !in existingIds else existing.none { it.id == inc.id }
                        }
                        if (noCollision) {
                            return ArrayList<Item>(existing.size + incoming.size).apply {
                                addAll(existing)
                                addAll(incoming)
                            }
                        }
                    }
                }
            }
        }
        val merged = LinkedHashMap<String, Item>(existing.size + incoming.size)
        for (item in existing) {
            merged[item.id] = item
        }
        for (item in incoming) {
            val prev = merged[item.id]
            val prevFp = prev?.sourceFingerprint?.takeIf(String::isNotEmpty)
            val incomingFp = item.sourceFingerprint?.takeIf(String::isNotEmpty)
            val fingerprintMismatch = prev != null && prevFp != incomingFp
            val sameRecord = prev != null && prev.seq == item.seq && !fingerprintMismatch
            // Never allow a later truncated summary page (even one lengthened by a cut suffix) to
            // re-truncate an item whose full text was already expanded, unless withdrawn or rewritten.
            val prevText = prev?.text.orEmpty()
            val keepExpandedPrev = sameRecord &&
                prev.fullSize == null &&
                item.fullSize != null &&
                !item.withdrawn &&
                (prevText.length >= item.text.orEmpty().length ||
                    prevText.toByteArray(Charsets.UTF_8).size >= (item.fullSize ?: Int.MAX_VALUE))
            val chosen = if (keepExpandedPrev) prev else item

            val prevClientMsgId = if (sameRecord) prev.clientMsgId?.takeIf(String::isNotBlank) else null
            val incomingClientMsgId = item.clientMsgId?.takeIf(String::isNotBlank)
            val preservedClientMsgId = incomingClientMsgId ?: prevClientMsgId
            val finalClientMsgId = preservedClientMsgId ?: chosen.clientMsgId

            val prevFrom = if (sameRecord) prev.from?.takeIf(String::isNotBlank) else null
            val incomingFrom = item.from?.takeIf(String::isNotBlank)
            val preservedFrom = incomingFrom ?: prevFrom
            val finalFrom = preservedFrom ?: chosen.from

            val prevSource = if (sameRecord) prev.source?.takeIf { it.kind.isNotEmpty() } else null
            val incomingSource = item.source?.takeIf { it.kind.isNotEmpty() }

            val chosenText = chosen.text.orEmpty()
            val envelopeConflictsWithFinalRelay = supervisionProvenanceConflictsWithEnvelope(chosenText, finalClientMsgId)

            val compatibleLateRelayId = sameRecord &&
                prevClientMsgId == null &&
                incomingClientMsgId != null &&
                incomingClientMsgId.startsWith(SEGMENT_ONCE_RELAY_PREFIX) &&
                when {
                    (prevSource != null && prevSource.kind != "supervision") ||
                        (prevSource == null && prev.injected?.isSupervisionNotice() == false) -> true
                    prevSource?.kind == "supervision" || prev.injected?.isSupervisionNotice() == true ->
                        !supervisionProvenanceConflictsWithEnvelope(chosenText, incomingClientMsgId)
                    else -> false
                }
            val compatibleLateFrom = sameRecord &&
                prevFrom == null &&
                incomingFrom != null &&
                prevSource != null &&
                prevSource.kind != "supervision"

            val senderChangedFromPrev = sameRecord && (
                (incomingClientMsgId != null && incomingClientMsgId != prevClientMsgId && !compatibleLateRelayId) ||
                    (incomingFrom != null && incomingFrom != prevFrom && !compatibleLateFrom)
                )
            val isSameTurnUpdate = sameRecord && !senderChangedFromPrev && (
                prev.fullSize != null || item.fullSize != null || item.text == prev.text
                )

            val rawPreservedSource = when {
                incomingSource != null -> incomingSource
                isSameTurnUpdate -> prevSource
                else -> item.source
            }
            val dropConflictedSupervisionSource = envelopeConflictsWithFinalRelay &&
                rawPreservedSource?.kind == "supervision"
            val preservedSource = if (dropConflictedSupervisionSource) null else rawPreservedSource
            val effectiveSourceKind = preservedSource?.kind?.takeIf(String::isNotEmpty)

            val compatibleIncomingInjected = item.injected?.takeUnless {
                (isSameTurnUpdate && effectiveSourceKind != null && !it.matchesSourceKind(effectiveSourceKind)) ||
                    (envelopeConflictsWithFinalRelay && it.isSupervisionNotice())
            }
            val compatiblePrevInjected = if (isSameTurnUpdate) {
                prev.injected?.takeUnless {
                    (effectiveSourceKind != null && !it.matchesSourceKind(effectiveSourceKind)) ||
                        (envelopeConflictsWithFinalRelay && it.isSupervisionNotice())
                }
            } else {
                null
            }
            // When an explicit source is known, filter both candidates for compatibility first;
            // when source is absent on both sides, incoming non-null `injected` wins (last-writer-wins).
            val preservedInjected = compatibleIncomingInjected ?: compatiblePrevInjected
            val preservedWithdrawn = if (sameRecord) (prev.withdrawn || item.withdrawn) else item.withdrawn

            val reconciled = if (
                finalClientMsgId != chosen.clientMsgId ||
                finalFrom != chosen.from ||
                preservedSource != chosen.source ||
                preservedInjected != chosen.injected ||
                preservedWithdrawn != chosen.withdrawn
            ) {
                chosen.copy(
                    clientMsgId = finalClientMsgId,
                    from = finalFrom,
                    source = preservedSource,
                    injected = preservedInjected,
                    withdrawn = preservedWithdrawn,
                )
            } else {
                chosen
            }
            merged[item.id] = reconciled
        }
        return merged.values.sortedBy { it.seq }
    }

    fun parseHubDictationSettings(assistantJson: JsonObject): HubDictationSettings {
        val rawMode = (assistantJson["dictation_transcription_mode"] as? JsonPrimitive)?.contentOrNull?.trim()?.lowercase().orEmpty()
        val mode = if (rawMode in setOf("auto", "hub", "device")) rawMode else "auto"
        val ready = (assistantJson["dictation_transcription_ready"] as? JsonPrimitive)?.booleanOrNull == true
        return HubDictationSettings(mode = mode, ready = ready)
    }

    private const val MANAGER_KEY_SEP = '\u001F'

    fun inboxAppId(hubId: String, manager: String?): String {
        val cleanManager = manager?.trim()?.takeIf { it.isNotEmpty() && it != persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER }
        return if (cleanManager == null) hubId else "$hubId$MANAGER_KEY_SEP$cleanManager"
    }

    fun parseMailReplyTarget(root: JsonObject): persona.core.contracts.api.MailReplyTarget? {
        val itemObj = (root["item"] as? JsonObject) ?: root
        val mailObj = (itemObj["mail"] as? JsonObject) ?: (root["mail"] as? JsonObject)
        val rt = (mailObj?.get("reply_target") as? JsonObject)
            ?: (itemObj["reply_target"] as? JsonObject)
            ?: (root["reply_target"] as? JsonObject)
            ?: return null
        val uid = (rt["uid"] as? JsonPrimitive)?.contentOrNull?.toLongOrNull() ?: return null
        val version = (rt["version"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty()
        if (uid <= 0L || version.isEmpty()) return null
        return persona.core.contracts.api.MailReplyTarget(uid = uid, version = version)
    }

    fun parseSingleInboxItem(root: JsonObject, fallbackManager: String? = null): InboxItemSummary? {
        val obj = (root["item"] as? JsonObject) ?: root
        return parseInboxItemObject(obj, fallbackManager)
    }

    fun parseInboxItems(root: JsonObject, fallbackManager: String? = null): List<InboxItemSummary> {
        val array = (root["items"] as? JsonArray) ?: return emptyList()
        return array.mapNotNull { elem ->
            val obj = elem as? JsonObject ?: return@mapNotNull null
            parseInboxItemObject(obj, fallbackManager)
        }
    }

    private fun parseInboxItemObject(obj: JsonObject, fallbackManager: String?): InboxItemSummary? {
        val rawId = (obj["id"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank)
            ?: return null
        val title = (obj["title"] as? JsonPrimitive)?.contentOrNull
            ?: (obj["subject"] as? JsonPrimitive)?.contentOrNull
            ?: (obj["chat_name"] as? JsonPrimitive)?.contentOrNull
            ?: rawId
        val preview = (obj["summary"] as? JsonPrimitive)?.contentOrNull
            ?: (obj["preview"] as? JsonPrimitive)?.contentOrNull
            ?: (obj["snippet"] as? JsonPrimitive)?.contentOrNull
            ?: (obj["text"] as? JsonPrimitive)?.contentOrNull
            ?: ""
        val source = (obj["source"] as? JsonPrimitive)?.contentOrNull
            ?: (obj["channel"] as? JsonPrimitive)?.contentOrNull
            ?: "inbox"
        val sender = (obj["sender"] as? JsonPrimitive)?.contentOrNull
            ?: (obj["from"] as? JsonPrimitive)?.contentOrNull
        val updatedAt = (obj["updated_at"] as? JsonPrimitive)?.contentOrNull
            ?: (obj["ts"] as? JsonPrimitive)?.contentOrNull
        val event = persona.core.contracts.inboxEventFields(obj)
        val doneAt = (obj["done_at"] as? JsonPrimitive)?.contentOrNull
        val done = (obj["done"] as? JsonPrimitive)?.booleanOrNull == true ||
            persona.core.domain.inbox.isInboxItemDone(doneAt, event.now)
        // An item read elsewhere can still be open for a decision.
        val unread = (obj["unread"] as? JsonPrimitive)?.booleanOrNull
            ?: (obj["read"] as? JsonPrimitive)?.booleanOrNull?.not()
            ?: !done
        val rawManager = (obj["manager"] as? JsonPrimitive)?.contentOrNull?.trim()
            ?.takeIf { it.isNotEmpty() && it != persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER }
            ?: fallbackManager?.trim()
                ?.takeIf { it.isNotEmpty() && it != persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER }
        val appId = inboxAppId(rawId, rawManager)
        val rawThreadState = ((obj["connector"] as? JsonObject)?.get("thread_state") as? JsonPrimitive)?.contentOrNull
        val threadState = persona.core.domain.inbox.terminalThreadState(rawThreadState)?.wire
        val primaryTask = persona.core.domain.inbox.primaryConfirmedTaskProgress(event.linkedTasks)
        val larkFeedId = ((obj["lark"] as? JsonObject)?.get("feed_id") as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank)
        val convFeedId = ((obj["conversation"] as? JsonObject)?.get("conversation_id") as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank)
        val feedId = larkFeedId
            ?: convFeedId
            ?: (obj["feed_id"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank)
            ?: (obj["feed"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank)
        val mailReplyTarget = parseMailReplyTarget(obj)
        val version = (obj["version"] as? JsonPrimitive)?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)
        val folder = (obj["folder"] as? JsonPrimitive)?.contentOrNull
            ?.let(persona.core.contracts.InboxFolders::normalizeFolder)
            ?.takeIf(String::isNotEmpty)
        val folderBy = (obj["folder_by"] as? JsonPrimitive)?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)
        val muteOptions = (obj["mutes"] as? JsonArray).orEmpty().mapNotNull { entry ->
            val mObj = entry as? JsonObject ?: return@mapNotNull null
            val tag = (mObj["tag"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty()
            val value = (mObj["value"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty()
            if (tag.isEmpty() || value.isEmpty()) return@mapNotNull null
            val name = (mObj["name"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty().ifEmpty { value }
            SpatialInboxMuteOption(tag = tag, value = value, name = name)
        }
        return InboxItemSummary(
            id = appId,
            hubId = rawId,
            title = title.trim(),
            preview = preview.trim().take(200),
            source = source,
            sender = sender,
            updatedAt = updatedAt,
            unread = unread,
            done = done,
            manager = rawManager,
            now = event.now,
            doneBy = event.doneBy,
            threadState = threadState,
            linkedStatusLine = primaryTask?.statusLine?.trim()?.takeIf(String::isNotEmpty),
            linkedLeaderName = primaryTask?.leaderName?.trim()?.takeIf(String::isNotEmpty),
            linkedProgressState = primaryTask?.progressState?.trim()?.takeIf(String::isNotEmpty),
            feedId = feedId,
            mailReplyTarget = mailReplyTarget,
            version = version,
            folder = folder,
            folderBy = folderBy,
            suggestion = event.suggestion,
            muteOptions = muteOptions,
        )
    }

    /** Parses recent thread messages from `HttpInboxAssistantTransport.messages(feedId)` or `.item(itemId)` (including `context`). */
    fun parseInboxThreadMessages(root: JsonObject): List<InboxThreadMessage> {
        val itemObj = (root["item"] as? JsonObject) ?: root
        val rawList = (root["messages"] as? JsonArray)
            ?: (root["items"] as? JsonArray)
            ?: (itemObj["messages"] as? JsonArray)
            ?: (itemObj["context"] as? JsonArray)
            ?: (root["context"] as? JsonArray)
        if (rawList != null) {
            val parsed = rawList.mapIndexedNotNull { idx, elem ->
                val obj = elem as? JsonObject ?: return@mapIndexedNotNull null
                val text = (obj["text"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["body"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["content"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["summary"] as? JsonPrimitive)?.contentOrNull
                    ?: ""
                val clean = text.trim()
                if (clean.isEmpty()) return@mapIndexedNotNull null
                val id = (obj["id"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank) ?: "msg-$idx"
                val sender = (obj["sender"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["from"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["author"] as? JsonPrimitive)?.contentOrNull
                    ?: ""
                val ts = (obj["ts"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["created_at"] as? JsonPrimitive)?.contentOrNull
                    ?: (obj["updated_at"] as? JsonPrimitive)?.contentOrNull
                InboxThreadMessage(id = id, sender = sender.trim(), text = clean, ts = ts)
            }
            if (parsed.isNotEmpty()) return parsed
        }
        val fallbackBody = (itemObj["context"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank)
            ?: (root["context"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank)
            ?: (itemObj["body"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank)
            ?: (itemObj["text"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank)
            ?: (itemObj["summary"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank)
            ?: return emptyList()
        val clean = fallbackBody.trim()
        if (clean.isEmpty()) return emptyList()
        val id = (itemObj["id"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank) ?: "item-body"
        val sender = (itemObj["sender"] as? JsonPrimitive)?.contentOrNull
            ?: (itemObj["from"] as? JsonPrimitive)?.contentOrNull
            ?: ""
        val ts = (itemObj["updated_at"] as? JsonPrimitive)?.contentOrNull
            ?: (itemObj["ts"] as? JsonPrimitive)?.contentOrNull
        return listOf(InboxThreadMessage(id = id, sender = sender.trim(), text = clean, ts = ts))
    }

    fun parseDirectionSummaries(root: JsonObject): List<DirectionSummary> {
        val array = (root["directions"] as? JsonArray) ?: return emptyList()
        return array.mapNotNull { elem ->
            val obj = elem as? JsonObject ?: return@mapNotNull null
            val id = (obj["id"] as? JsonPrimitive)?.contentOrNull ?: ""
            val name = (obj["name"] as? JsonPrimitive)?.contentOrNull.orEmpty()
            val secretary = (obj["secretary"] as? JsonPrimitive)?.booleanOrNull == true
            val running = (obj["running"] as? JsonPrimitive)?.booleanOrNull == true
            val counts = obj["counts"] as? JsonObject
            val needsYou = (counts?.get("needs_you") as? JsonPrimitive)?.intOrNull ?: 0
            val working = (counts?.get("working") as? JsonPrimitive)?.intOrNull ?: 0
            val tasksCount = (obj["tasks"] as? JsonArray)?.size ?: 0
            DirectionSummary(
                id = id,
                name = name,
                secretary = secretary,
                running = running,
                needsYouCount = needsYou,
                workingCount = working,
                totalTasks = tasksCount,
            )
        }
    }

    fun summarizeTokenUsage(
        days: List<UsageDay>,
        activeWindowsCount: Int = 0,
        hourlyUsage: persona.core.contracts.api.UsageHours? = null,
        projectUsage: persona.core.contracts.api.UsageProjects? = null,
    ): TokenUsageSummary {
        val today = days.lastOrNull()
        val last7 = days.takeLast(7)
        val last30 = days.takeLast(30)
        return TokenUsageSummary(
            todayTokens = today?.total ?: 0L,
            last7DaysTokens = last7.sumOf { it.total },
            last30DaysTokens = last30.sumOf { it.total },
            todayRequests = today?.requests ?: 0,
            recentDays = last30,
            activeWindowsCount = activeWindowsCount,
            hourlyUsage = hourlyUsage,
            projectUsage = projectUsage,
        )
    }

    /** Representative Demo-mode Token Usage fixture matching Persona's usage contract. */
    fun demoTokenUsage(today: java.time.LocalDate): TokenUsageSummary {
        val days = (13 downTo 0).map { offset ->
            val d = today.minusDays(offset.toLong())
            val wave = ((14 - offset) * 37_500L) + if (offset % 3 == 0) 95_000L else 0L
            val input = 82_000L + wave
            val cacheRead = input * 2L
            val cacheWrite = input / 4L
            val output = 28_000L + (14 - offset) * 9_000L
            UsageDay(
                date = d.toString(),
                input = input,
                cacheWrite = cacheWrite,
                cacheRead = cacheRead,
                output = output,
                requests = 18 + (14 - offset) * 3,
            )
        }
        val last7 = days.takeLast(7)
        val total7 = persona.core.contracts.api.UsageTokens(
            input = last7.sumOf { it.input },
            cacheWrite = last7.sumOf { it.cacheWrite },
            cacheRead = last7.sumOf { it.cacheRead },
            output = last7.sumOf { it.output },
            requests = last7.sumOf { it.requests },
        )
        val hourly = persona.core.contracts.api.UsageHours(
            zone = "UTC",
            machines = listOf(
                persona.core.contracts.api.UsageMachineShare(
                    id = "studio-1",
                    name = "Mac Studio",
                    input = (total7.input * 68L) / 100L,
                    cacheWrite = (total7.cacheWrite * 68L) / 100L,
                    cacheRead = (total7.cacheRead * 68L) / 100L,
                    output = (total7.output * 68L) / 100L,
                    requests = (total7.requests * 68) / 100,
                ),
                persona.core.contracts.api.UsageMachineShare(
                    id = "laptop-1",
                    name = "MacBook Pro",
                    input = (total7.input * 32L) / 100L,
                    cacheWrite = (total7.cacheWrite * 32L) / 100L,
                    cacheRead = (total7.cacheRead * 32L) / 100L,
                    output = (total7.output * 32L) / 100L,
                    requests = (total7.requests * 32) / 100,
                ),
            ),
            agents = listOf(
                persona.core.contracts.api.UsageAgentShare(
                    agent = "codex",
                    input = (total7.input * 58L) / 100L,
                    cacheWrite = (total7.cacheWrite * 58L) / 100L,
                    cacheRead = (total7.cacheRead * 58L) / 100L,
                    output = (total7.output * 58L) / 100L,
                    requests = (total7.requests * 58) / 100,
                ),
                persona.core.contracts.api.UsageAgentShare(
                    agent = "claude",
                    input = (total7.input * 42L) / 100L,
                    cacheWrite = (total7.cacheWrite * 42L) / 100L,
                    cacheRead = (total7.cacheRead * 42L) / 100L,
                    output = (total7.output * 42L) / 100L,
                    requests = (total7.requests * 42) / 100,
                ),
            ),
            total = total7,
            stored = true,
        )
        val projects = persona.core.contracts.api.UsageProjects(
            zone = "UTC",
            ranges = listOf(
                persona.core.contracts.api.UsageProjectRange(
                    days = 7,
                    total = total7,
                    projects = listOf(
                        persona.core.contracts.api.UsageProject(
                            key = "persona-spacepro",
                            kind = "repo",
                            group = "nwverse",
                            name = "nwverse/persona",
                            machines = 2,
                            share = 0.64,
                            tokens = persona.core.contracts.api.UsageTokens(
                                input = (total7.input * 64L) / 100L,
                                cacheWrite = (total7.cacheWrite * 64L) / 100L,
                                cacheRead = (total7.cacheRead * 64L) / 100L,
                                output = (total7.output * 64L) / 100L,
                                requests = (total7.requests * 64) / 100,
                            ),
                        ),
                        persona.core.contracts.api.UsageProject(
                            key = "spatial-design",
                            kind = "repo",
                            group = "nwverse",
                            name = "spatial-design-kit",
                            machines = 1,
                            share = 0.36,
                            tokens = persona.core.contracts.api.UsageTokens(
                                input = (total7.input * 36L) / 100L,
                                cacheWrite = (total7.cacheWrite * 36L) / 100L,
                                cacheRead = (total7.cacheRead * 36L) / 100L,
                                output = (total7.output * 36L) / 100L,
                                requests = (total7.requests * 36) / 100,
                            ),
                        ),
                    ),
                ),
            ),
            stored = true,
        )
        return summarizeTokenUsage(
            days = days,
            activeWindowsCount = 2,
            hourlyUsage = hourly,
            projectUsage = projects,
        )
    }

    /** Representative Demo-mode Extensions fixture covering running, setup-needed, and disabled states. */
    fun demoExtensions(context: android.content.Context? = null): List<persona.core.contracts.api.HubExtension> {
        fun str(resId: Int, fallback: String): String = context?.getString(resId) ?: fallback
        return listOf(
            persona.core.contracts.api.HubExtension(
                id = "voice-realtime",
                name = str(persona.spacepro.R.string.spacepro_demo_ext_voice_name, "Voice Transcription"),
                kind = "voice",
                status = "running",
                version = "1.4.2",
                source = "builtin",
                enabled = true,
                description = str(
                    persona.spacepro.R.string.spacepro_demo_ext_voice_desc,
                    "Streams headset microphone audio to the Persona server for low-latency dictation.",
                ),
                contributes = mapOf("voice" to listOf("stt", "dictation")),
                nodeStatus = persona.core.contracts.api.NodeStatusSummary(total = 2, running = 2),
            ),
            persona.core.contracts.api.HubExtension(
                id = "feishu-connector",
                name = str(persona.spacepro.R.string.spacepro_demo_ext_feishu_name, "Feishu Connector"),
                kind = "connectors",
                status = "running",
                version = "2.1.0",
                source = "installed",
                enabled = true,
                description = str(
                    persona.spacepro.R.string.spacepro_demo_ext_feishu_desc,
                    "Bridges team inbox messages, calendar summaries, and review threads.",
                ),
                contributes = mapOf("connectors" to listOf("inbox", "calendar")),
                market = "official",
                upgrade = persona.core.contracts.api.ExtensionUpgrade(
                    id = "feishu-connector",
                    name = str(persona.spacepro.R.string.spacepro_demo_ext_feishu_name, "Feishu Connector"),
                    market = "official",
                    from = "2.1.0",
                    to = "2.2.0",
                    state = "needs_permission",
                ),
            ),
            persona.core.contracts.api.HubExtension(
                id = "github-connector",
                name = str(persona.spacepro.R.string.spacepro_demo_ext_github_name, "GitHub Review Sync"),
                kind = "connectors",
                status = "needs_setup",
                version = "1.2.0",
                source = "installed",
                enabled = null,
                description = str(
                    persona.spacepro.R.string.spacepro_demo_ext_github_desc,
                    "Monitors pull requests, CI checks, and review threads across your repositories.",
                ),
                needsSetup = listOf(
                    str(
                        persona.spacepro.R.string.spacepro_demo_ext_github_setup,
                        "Sign in with GitHub account in web settings",
                    ),
                ),
            ),
            persona.core.contracts.api.HubExtension(
                id = "local-notes",
                name = str(persona.spacepro.R.string.spacepro_demo_ext_notes_name, "Markdown Notes Bridge"),
                kind = "knowledge",
                status = "disabled",
                version = "0.9.4",
                source = "installed",
                enabled = false,
                description = str(
                    persona.spacepro.R.string.spacepro_demo_ext_notes_desc,
                    "Indexes local markdown vaults into the Persona knowledge base.",
                ),
            ),
        )
    }

    fun demoSubscriptions(): List<persona.core.contracts.api.SubscriptionSummaryLine> = listOf(
        persona.core.contracts.api.SubscriptionSummaryLine(
            connector = "feishu-inbox",
            extension = "feishu-connector",
            subscribable = true,
            on = 3,
            failing = 0,
        ),
        persona.core.contracts.api.SubscriptionSummaryLine(
            connector = "github-pr",
            extension = "github-connector",
            subscribable = true,
            on = 1,
            failing = 0,
        ),
    )

    fun normalizeQuickAgentId(rawAgent: String): String = when (rawAgent.trim().lowercase()) {
        "antigravity", "agy", "antigravity-cli" -> "agy"
        "codex", "codex-cli" -> "codex"
        "claude", "claude-code", "" -> "claude"
        else -> rawAgent.trim().lowercase()
    }

    fun buildApprovalReceipt(
        interaction: Interaction,
        submitted: Resolution,
        outcome: ResolveOutcome,
    ): SpatialApprovalReceipt? {
        if (interaction.kind != "permission") return null
        val effective = if (outcome.already) outcome.resolution ?: submitted else submitted
        val allow = effective.allow ?: return null
        val kind = when {
            !allow -> SpatialApprovalReceipt.Kind.Denied
            effective.always == true -> SpatialApprovalReceipt.Kind.AlwaysAllowed
            else -> SpatialApprovalReceipt.Kind.Allowed
        }
        val edited = allow && !effective.editedText.isNullOrBlank()
        val senderKey = if (allow) effective.selectedSender?.trim()?.takeIf(String::isNotEmpty) else null
        val senderLabel = senderKey?.let { key ->
            interaction.senderOptions?.firstOrNull { it.key == key }?.label?.trim()?.takeIf(String::isNotEmpty) ?: key
        }
        val denyReason = if (!allow) effective.message?.trim()?.takeIf(String::isNotEmpty) else null
        return SpatialApprovalReceipt(
            sessionKey = interaction.sessionKey,
            interactionId = interaction.id,
            kind = kind,
            edited = edited,
            senderLabel = senderLabel,
            denyReason = denyReason,
        )
    }
}

/** Pure stateless error classification and user-facing message sanitization helpers. */
internal object SpatialErrorFormatting {
    const val SSH_TUNNEL_STAGE = "ssh_tunnel"
    const val SSH_TUNNEL_FAILED = "ssh_tunnel_failed"
    val ITEMS_AUTO_RETRY_DELAYS_MS = longArrayOf(2_000L, 5_000L, 10_000L)

    private val CANONICAL_PAIRING_ERROR_CODES = setOf(
        "invalid_input",
        "invalid_https_address",
        "invalid_hub_endpoint",
        "secure_storage_unavailable",
        "password_login_in_progress",
        "password_login_unavailable",
        "password_login_disabled",
        "password_login_invalid_code",
        "password_login_expired",
        "password_login_certificate",
        "password_login_protocol",
    )

    private val HTTP_STATUS_CODE_REGEX = Regex("(?i)^http[_\\s]+(\\d{3})$")

    // Match exception class names, not the ordinary English noun in human-written refusals.
    private val TECHNICAL_EXCEPTION_NAME = Regex("""\b(?:[A-Za-z_$][\w$]*\.)*[A-Z][A-Za-z\d_$]*(?:Exception|Error)\b|\bException\s*:""")
    private val MACHINE_ERROR_TOKEN = Regex("^[a-z][a-z0-9]*(?:[_-][a-z0-9]+)+$")
    private val RAW_TECHNICAL_ERROR_MARKERS = listOf(
        "java.",
        "javax.",
        "okhttp3.",
        "kotlin.",
        "econnrefused",
        "ehostunreach",
        "etimedout",
        "failed to connect",
        "unable to resolve host",
        "socket closed",
        "broken pipe",
        "connection reset",
        "unexpected end of stream",
        "cleartext",
        "trust anchor",
        "sslhandshake",
        "certpath",
        "chain validation",
        "pkix",
    )

    private val NON_RETRYABLE_ITEM_CODES = setOf(
        "assistant_offline",
        "agent_stopped",
        "conversation_deleted",
        "not_found",
        "not_loaded",
        "session_not_found",
        "forbidden",
        "unauthorized",
        "pairing_expired",
        "incompatible",
        "tls_required",
    )

    fun formatCoreText(text: CoreText, languageTag: String = ""): String {
        return when (text.key) {
            CoreText.Key.Verbatim -> {
                text.args.firstOrNull()?.toString()?.trim()
                    ?.takeIf(::isCleanHumanErrorMessage)
                    ?: "core_err_start_rejected"
            }
            CoreText.Key.Joined -> {
                val separator = text.args.firstOrNull()?.let {
                    if (it is CoreText) formatCoreText(it, languageTag) else it.toString()
                }.orEmpty()
                val joined = text.args.drop(1)
                    .mapNotNull { part ->
                        when (part) {
                            is CoreText -> formatCoreText(part, languageTag)
                            else -> part.toString()
                        }.takeIf(String::isNotEmpty)
                    }
                    .joinToString(separator)
                joined.takeIf(::isCleanHumanErrorMessage) ?: "core_err_start_rejected"
            }
            CoreText.Key.StartRejected -> "core_err_start_rejected"
            CoreText.Key.ApiNoGpu -> "core_err_api_no_gpu"
            CoreText.Key.ApiOverloaded -> "core_err_api_overloaded"
            CoreText.Key.ApiLogin -> "core_err_api_login"
            CoreText.Key.ApiRateLimited -> "core_err_api_rate_limited"
            CoreText.Key.ApiTimeout -> "core_err_api_timeout"
            CoreText.Key.ApiConnection -> "core_err_api_connection"
            CoreText.Key.ApiBadRequest -> "core_err_api_bad_request"
            CoreText.Key.ApiUnavailable -> "core_err_api_unavailable"
            CoreText.Key.ApiFailed -> "core_err_api_failed"
            CoreText.Key.RequestExpired -> "core_err_request_expired"
            else -> text.english()
        }
    }

    fun formatPairingFailure(error: Throwable, languageTag: String = ""): String {
        // The tunnel's own words are under Settings › Connection › SSH tunnel.
        if (generateSequence(error) { it.cause }.take(16).any { it is TunnelException }) return SSH_TUNNEL_FAILED
        val raw = error.message?.trim().orEmpty()
        val lower = raw.lowercase(Locale.ROOT)
        if (lower in CANONICAL_PAIRING_ERROR_CODES || lower.startsWith("password_login_")) {
            return lower
        }
        return formatUserFacingError(error, languageTag)
    }

    fun formatUserFacingError(
        error: Throwable,
        languageTag: String = "",
        includeDeliveryDoubt: Boolean = true,
    ): String {
        val effective = SpatialLocale.resolveEffectiveTag(languageTag, Locale.getDefault().toLanguageTag())
        val causes = generateSequence(error) { it.cause }.take(16).toList()
        causes.filterIsInstance<CoreTextFailure>().firstOrNull()?.let { coreFailure ->
            return formatCoreText(coreFailure.text, effective)
        }
        val failure = HubFailure.from(error)
        failure.userMessage?.trim()?.takeIf(::isSafeExplicitUserMessage)?.let { return it }
        if (OutboundSenderRules.isVoiceLintAckRequiredError(failure.status, failure.code, failure.message)) {
            return "hub_err_voice_lint_ack_required"
        }
        if (OutboundSenderRules.isApprovedTextMismatchError(failure.status, failure.code, failure.message)) {
            return "hub_err_approved_text_mismatch"
        }
        if (OutboundSenderRules.isInvalidEditReasonError(failure.status, failure.code, failure.message)) {
            return "hub_err_invalid_edit_reason"
        }
        if (OutboundSenderRules.isPermissionSenderError(failure.status, failure.code, failure.message)) {
            return "hub_err_sender_invalid"
        }
        if (OutboundSenderRules.isPermissionEditedTextError(failure.status, failure.code, failure.message)) {
            return "hub_err_edited_text_invalid"
        }
        if (failure.kind == HubError.Incompatible) {
            return when (failure.code) {
                persona.core.contracts.api.HubCompat.CodeAppTooOld -> "hub_err_app_too_old"
                persona.core.contracts.api.HubCompat.CodeHubTooOld -> "hub_err_hub_too_old"
                else -> "hub_err_incompatible"
            }
        }
        val authOrTransportBoundary = failure.kind in setOf(
            HubError.PairingExpired, HubError.HubMismatch, HubError.CertificateMismatch,
            HubError.Incompatible, HubError.TlsRequired, HubError.LocalNetworkPermission,
            HubError.AccessRequired, HubError.AccessRejected,
        )
        if (!authOrTransportBoundary) {
            if (includeDeliveryDoubt && (failure.delivered == "unknown" || failure.code == "assistant_in_doubt")) {
                return "hub_err_unknown"
            }
            if (failure.code == "node_unreachable") {
                return "hub_err_computer_offline"
            }
            if (failure.code == "node_reconnecting") {
                return "hub_err_computer_reconnecting"
            }
            val status = failure.status
            if (status != null && status !in 500..599 && failure.code in ServerWordedRefusalCodes && failure.delivered != "yes") {
                failure.message.trim().takeIf { it.isNotEmpty() && !it.startsWith("HTTP ") }?.let { return it }
            }
        }

        val rawMessage = error.message?.trim().orEmpty()
        val httpStatus = HTTP_STATUS_CODE_REGEX.matchEntire(rawMessage)?.groupValues?.getOrNull(1)?.toIntOrNull()
        val effectiveKind = when {
            httpStatus == 401 || httpStatus == 403 -> HubError.PairingExpired
            httpStatus == 429 -> HubError.RateLimited
            httpStatus != null -> HubError.Server
            else -> failure.kind
        }
        val is5xx = (failure.status ?: httpStatus ?: 0) in 500..599
        if (effective == SpatialLocale.EN && effectiveKind == HubError.Server &&
            !is5xx && failure.code != "internal" && failure.delivered != "yes"
        ) {
            val candidate = failure.detail?.trim()?.takeIf(String::isNotEmpty)
                ?: failure.message.trim().takeIf(String::isNotEmpty)
            if (candidate != null && isCleanHumanErrorMessage(candidate)) {
                return candidate
            }
        }
        return canonicalHubErrorCode(effectiveKind)
    }

    private fun isSafeExplicitUserMessage(text: String): Boolean {
        if (text.isBlank() || text.length > 500) return false
        if (HTTP_STATUS_CODE_REGEX.matches(text)) return false
        if (HubError.entries.any { it.name.equals(text, ignoreCase = true) }) return false
        if (MACHINE_ERROR_TOKEN.matches(text)) return false
        return !containsTechnicalDetails(text)
    }

    private fun isCleanHumanErrorMessage(text: String): Boolean {
        if (text.length !in 2..200) return false
        if (HTTP_STATUS_CODE_REGEX.matches(text)) return false
        if (HubError.entries.any { it.name.equals(text, ignoreCase = true) }) return false
        if (text.all { it.isLowerCase() || it.isDigit() || it == '_' || it == '-' }) return false
        return !containsTechnicalDetails(text)
    }

    private fun containsTechnicalDetails(text: String): Boolean {
        val lower = text.lowercase(Locale.ROOT)
        return TECHNICAL_EXCEPTION_NAME.containsMatchIn(text) ||
            RAW_TECHNICAL_ERROR_MARKERS.any { it in lower }
    }

    private fun canonicalHubErrorCode(kind: HubError): String = when (kind) {
        HubError.ConnectionRefused -> "hub_err_connection_refused"
        HubError.AddressNotFound -> "hub_err_address_not_found"
        HubError.Unreachable -> "hub_err_unreachable"
        HubError.Timeout -> "hub_err_timeout"
        HubError.CertificateMismatch -> "hub_err_certificate_mismatch"
        HubError.PairingExpired -> "hub_err_pairing_expired"
        HubError.HubMismatch -> "hub_err_hub_mismatch"
        HubError.TlsRequired -> "hub_err_tls_required"
        HubError.Incompatible -> "hub_err_incompatible"
        HubError.LocalNetworkPermission -> "hub_err_local_network_permission"
        HubError.NoNetwork -> "hub_err_no_network"
        HubError.RateLimited -> "hub_err_rate_limited"
        HubError.AccessRequired, HubError.AccessRejected -> "hub_err_access_rejected"
        HubError.Server -> "hub_err_server"
        HubError.Protocol -> "hub_err_protocol"
        HubError.Transport -> "hub_err_transport"
    }

    /** Classifies `/items` failures into `(ItemsErrorKind, retryable)` aligned with `HubChatRepository` (#22336). */
    fun classifySpatialItemsError(error: Throwable): Pair<ItemsErrorKind, Boolean> {
        val coded = hubCodedFailure(error)
        val failure = HubFailure.from(error)
        val status = coded?.status ?: failure.status
        val code = coded?.code ?: failure.code
        val isTimeout = failure.kind == HubError.Timeout || status == 408 || status == 504 ||
            code in setOf("timeout", "request_timeout", "gateway_timeout")
        if (isTimeout) return ItemsErrorKind.Timeout to true
        val nonRetryable = (code != null && code in NON_RETRYABLE_ITEM_CODES) ||
            (status != null && status in 400..499 && status != 408 && status != 429) ||
            failure.kind in setOf(
                HubError.PairingExpired,
                HubError.CertificateMismatch,
                HubError.Incompatible,
                HubError.HubMismatch,
                HubError.TlsRequired,
            )
        if (nonRetryable) return ItemsErrorKind.Unavailable to false
        return ItemsErrorKind.Failed to true
    }
}
