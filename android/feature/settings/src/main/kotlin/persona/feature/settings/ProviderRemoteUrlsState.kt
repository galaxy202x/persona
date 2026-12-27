package persona.feature.settings

import persona.core.contracts.GroupKeys
import persona.core.contracts.Machine
import persona.core.contracts.api.HubLauncher
import java.net.URI

// Pure logic for Settings › Models › Model providers › "Addresses for other computers"
// (`remote_base_url` and `machine_base_urls`).

/** One editable per-computer Base URL override row. */
internal data class MachineBaseUrlRow(
    val machineId: String = "",
    val url: String = "",
)

/** Validation results for a single per-computer Base URL row. */
internal data class MachineBaseUrlRowProblem(
    val machine: ResText? = null,
    val url: ResText? = null,
)

private fun parseValidHttpUri(raw: String): URI? {
    val s = raw.trim()
    if (s.isEmpty()) return null
    val uri = runCatching { URI(s) }.getOrNull() ?: return null
    val scheme = uri.scheme?.lowercase()
    if ((scheme != "http" && scheme != "https") || uri.host.isNullOrBlank() || uri.port > 65535) return null
    return uri
}

/** Validates a gateway Base URL: http(s), host present, and no embedded credentials, query, or fragment. */
internal fun gatewayUrlProblem(raw: String): ResText? {
    val s = raw.trim()
    if (s.isEmpty()) return ResText.of(R.string.settings_pedit_url_required)
    val uri = parseValidHttpUri(s) ?: return ResText.of(R.string.settings_pedit_url_scheme)
    if (uri.rawUserInfo != null || uri.rawQuery != null || uri.rawFragment != null) {
        return ResText.of(R.string.settings_pedit_url_extras)
    }
    return null
}

private fun parseIpv4Octets(host: String): IntArray? {
    val parts = host.split('.')
    if (parts.size != 4) return null
    val out = IntArray(4)
    for (i in 0..3) {
        val part = parts[i]
        if (part.isEmpty() || part.length > 3 || (part.length > 1 && part[0] == '0') || !part.all(Char::isDigit)) return null
        val value = part.toIntOrNull() ?: return null
        if (value !in 0..255) return null
        out[i] = value
    }
    return out
}

/** Pure IPv6 literal parser returning 16 bytes (supports `::` compression and IPv4-mapped tails) without DNS I/O. */
private fun parseIpv6Bytes(rawHost: String): ByteArray? {
    if ('%' in rawHost || rawHost.isEmpty()) return null
    var input = rawHost
    var ipv4Tail: IntArray? = null
    if ('.' in input) {
        val lastColon = input.lastIndexOf(':')
        if (lastColon < 0) return null
        ipv4Tail = parseIpv4Octets(input.substring(lastColon + 1)) ?: return null
        input = input.substring(0, lastColon)
        if (input.endsWith(":") && !input.endsWith("::")) return null
    }
    val targetGroups = if (ipv4Tail != null) 6 else 8
    val doubleIndex = input.indexOf("::")
    val groups = mutableListOf<Int>()
    fun parseSegment(seg: String): List<Int>? {
        if (seg.isEmpty()) return emptyList()
        val parts = seg.split(':')
        val parsed = ArrayList<Int>(parts.size)
        for (p in parts) {
            if (p.isEmpty() || p.length > 4) return null
            val v = p.toIntOrNull(16) ?: return null
            if (v !in 0..0xFFFF) return null
            parsed += v
        }
        return parsed
    }
    if (doubleIndex >= 0) {
        if (input.indexOf("::", doubleIndex + 2) >= 0) return null
        val left = parseSegment(input.substring(0, doubleIndex)) ?: return null
        val right = parseSegment(input.substring(doubleIndex + 2)) ?: return null
        val missing = targetGroups - left.size - right.size
        if (missing < 1) return null
        groups.addAll(left)
        repeat(missing) { groups += 0 }
        groups.addAll(right)
    } else {
        val all = parseSegment(input) ?: return null
        if (all.size != targetGroups) return null
        groups.addAll(all)
    }
    if (ipv4Tail != null) {
        groups += (ipv4Tail[0] shl 8) or ipv4Tail[1]
        groups += (ipv4Tail[2] shl 8) or ipv4Tail[3]
    }
    if (groups.size != 8) return null
    val bytes = ByteArray(16)
    for (i in 0..7) {
        bytes[i * 2] = ((groups[i] ushr 8) and 0xFF).toByte()
        bytes[i * 2 + 1] = (groups[i] and 0xFF).toByte()
    }
    return bytes
}

private fun isIpv6Loopback(host: String): Boolean {
    val b = parseIpv6Bytes(host) ?: return false
    val isV6Loopback = (0..14).all { b[it].toInt() == 0 } && (b[15].toInt() and 0xFF) == 1
    if (isV6Loopback) return true
    val isV4MappedLoopback = (0..9).all { b[it].toInt() == 0 } &&
        (b[10].toInt() and 0xFF) == 0xFF &&
        (b[11].toInt() and 0xFF) == 0xFF &&
        (b[12].toInt() and 0xFF) == 127
    return isV4MappedLoopback
}

/**
 * True when [raw] is an http(s) address pointing at this computer's own loopback interface
 * (localhost, IPv4 loopback range, or IPv6 loopback), matching server and web loopback detection.
 */
internal fun isLoopbackBaseUrl(raw: String): Boolean {
    val uri = parseValidHttpUri(raw) ?: return false
    val host = uri.host.orEmpty()
        .removePrefix("[")
        .removeSuffix("]")
        .trimEnd('.')
        .lowercase()
    if (host.isEmpty()) return false
    if (host == "localhost" || host.endsWith(".localhost")) return true
    if (':' in host) return isIpv6Loopback(host)
    val octets = parseIpv4Octets(host)
    return octets != null && octets[0] == 127
}

/** Whether the draft has any configured remote URL or per-computer override row (including half-edited rows). */
internal fun NewProviderDraft.hasConfiguredRemoteBaseUrls(): Boolean =
    remoteBaseUrl.isNotBlank() || machineBaseUrls.any { it.machineId.isNotBlank() || it.url.isNotBlank() }

/** Whether the draft provides at least one usable cross-computer address (remote_base_url or a complete machine row). */
internal fun NewProviderDraft.hasEffectiveRemoteBaseUrls(): Boolean =
    remoteBaseUrl.isNotBlank() || machineBaseUrls.any { it.machineId.isNotBlank() && it.url.isNotBlank() }

/** Launchers and Messages direct APIs can be delivered to remote computers; Responses/Chat run on the server unless already configured. */
internal fun NewProviderDraft.supportsRemoteBaseUrls(): Boolean =
    kind != "api" || api == "messages" || hasConfiguredRemoteBaseUrls()

/** True when a loopback main URL still lacks any cross-computer address and warrants plain-language guidance. */
internal fun NewProviderDraft.needsLoopbackRemoteHint(): Boolean =
    supportsRemoteBaseUrls() && isLoopbackBaseUrl(baseUrl) && !hasEffectiveRemoteBaseUrls()

/** Initial disclosure state when opening a provider form: open for loopback URLs or existing overrides, collapsed otherwise. */
internal fun initialRemoteUrlsOpen(existing: HubLauncher?): Boolean {
    if (existing == null) return false
    val draft = providerDraftOf(existing)
    return (draft.supportsRemoteBaseUrls() && isLoopbackBaseUrl(draft.baseUrl)) || draft.hasConfiguredRemoteBaseUrls()
}

/** Validates optional `remote_base_url`: empty is valid; non-empty must be a valid gateway http(s) URL. */
internal fun remoteBaseUrlProblem(raw: String): ResText? =
    if (raw.isBlank()) null else gatewayUrlProblem(raw)

/**
 * Validates per-computer Base URL rows: non-empty computer ID, unique computer IDs, and valid http(s) URLs.
 * Emptying the URL of an already-saved machine ID ([savedIds]) is allowed and clears that override on save.
 */
internal fun machineBaseUrlProblems(
    rows: List<MachineBaseUrlRow>,
    savedIds: Set<String> = emptySet(),
): List<MachineBaseUrlRowProblem> {
    val counts = HashMap<String, Int>(rows.size)
    for (row in rows) {
        val id = row.machineId.trim()
        if (id.isNotEmpty()) counts[id] = (counts[id] ?: 0) + 1
    }
    return rows.map { row ->
        val id = row.machineId.trim()
        val url = row.url.trim()
        val machineProblem = when {
            id.isEmpty() -> ResText.of(R.string.settings_pedit_machine_url_pick_machine)
            (counts[id] ?: 0) > 1 -> ResText.of(R.string.settings_pedit_machine_url_duplicate)
            else -> null
        }
        val urlProblem = when {
            url.isEmpty() -> if (id.isNotEmpty() && id in savedIds) null else ResText.of(R.string.settings_pedit_url_required)
            else -> gatewayUrlProblem(url)
        }
        MachineBaseUrlRowProblem(machine = machineProblem, url = urlProblem)
    }
}

/** First validation problem across all per-computer Base URL rows, or null when valid. */
internal fun machineBaseUrlsProblem(
    rows: List<MachineBaseUrlRow>,
    savedIds: Set<String> = emptySet(),
): ResText? {
    for (problem in machineBaseUrlProblems(rows, savedIds)) {
        if (problem.machine != null) return problem.machine
        if (problem.url != null) return problem.url
    }
    return null
}

/** Confirmed computers owned by this hub (excludes pending computers and other hub groups). */
internal fun confirmedRemoteUrlMachines(machines: List<Machine>): List<Machine> =
    machines.filter { GroupKeys.namespaceOf(it.id) == null && !it.pending }
        .distinctBy { GroupKeys.raw(it.id) }

/** Picks the first unused confirmed computer ID when adding a new per-computer override row, or "" if all are used. */
internal fun nextRemoteUrlMachineId(rows: List<MachineBaseUrlRow>, confirmedMachines: List<Machine>): String {
    val used = rows.mapNotNull { it.machineId.trim().takeIf(String::isNotEmpty) }.toSet()
    return confirmedMachines.firstOrNull { GroupKeys.raw(it.id) !in used }?.let { GroupKeys.raw(it.id) }.orEmpty()
}

/** `machine_base_urls` map for POST /api/v1/launchers (null when empty). */
internal fun machineBaseUrlCreateMap(rows: List<MachineBaseUrlRow>): Map<String, String>? {
    val out = linkedMapOf<String, String>()
    for (row in rows) {
        val id = row.machineId.trim()
        val url = row.url.trim()
        if (id.isNotEmpty() && url.isNotEmpty()) out[id] = url
    }
    return out.takeIf { it.isNotEmpty() }
}

/**
 * Minimal diff patch for `machine_base_urls` on PUT /api/v1/launchers/{name}:
 * - Untouched entries (including unknown/offline machine IDs) are omitted so the server preserves them.
 * - Added or modified entries carry their trimmed URL.
 * - Removed or emptied entries carry explicit `""` so the server deletes them.
 */
internal fun machineBaseUrlPatch(rows: List<MachineBaseUrlRow>, old: HubLauncher): Map<String, String>? {
    val next = linkedMapOf<String, String>()
    for (row in rows) {
        val id = row.machineId.trim()
        val url = row.url.trim()
        if (id.isNotEmpty() && url.isNotEmpty()) next[id] = url
    }
    val prev = old.machineBaseUrls
    val patch = linkedMapOf<String, String>()
    for ((id, url) in next) {
        if (url != prev[id].orEmpty().trim()) patch[id] = url
    }
    for ((id, prevUrl) in prev) {
        if (prevUrl.isNotBlank() && id !in next) patch[id] = ""
    }
    return patch.takeIf { it.isNotEmpty() }
}
