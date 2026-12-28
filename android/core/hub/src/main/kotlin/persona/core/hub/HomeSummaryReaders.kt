package persona.core.hub

import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.longOrNull
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.HighlightReason
import persona.core.contracts.api.HighlightRow
import persona.core.contracts.api.HighlightSection
import persona.core.contracts.api.HighlightTier
import persona.core.contracts.api.KnowledgeOverview
import persona.core.contracts.parseTime

private fun JsonObject.text(field: String) = get(field)?.jsonPrimitive?.contentOrNull.orEmpty()

/** Project only the fields used on the phone. Session data uses the normal session decoder. */
internal fun JsonObject.highlightSections(): List<HighlightSection> {
    val seen = mutableSetOf<SessionKey>()
    return getValue("groups").jsonArray.mapNotNull { group ->
        val data = group.jsonObject
        val tier = HighlightTier.entries.find { it.wire == data.text("kind") } ?: HighlightTier.Unknown
        if (tier == HighlightTier.Unknown) return@mapNotNull null
        val rows = data.getValue("items").jsonArray.mapNotNull item@{ value ->
            val row = value.jsonObject
            val key = SessionKey(row.text("machine_id"), row.text("session_id"))
            if (key.machineId.isBlank() || key.sessionId.isBlank() || !seen.add(key)) return@item null
            val summary = row["summary"]?.takeUnless { it == JsonNull }?.let { JsonCodec.decodeFromJsonElement<Session>(it) }
            HighlightRow(
                key, summary?.takeIf { it.key == key },
                HighlightReason.entries.find { it.wire == row.text("reason_code") } ?: HighlightReason.Unknown,
                row.text("reason_arg").trim(), parseTime(row.text("last_opened_at")),
            )
        }
        HighlightSection(tier, data["default_folded"]?.jsonPrimitive?.booleanOrNull == true, rows)
    }
}

internal fun JsonObject.knowledgeOverview(): KnowledgeOverview {
    val counting = this["counts_ready"]?.jsonPrimitive?.booleanOrNull == false ||
        this["counts_pending"]?.jsonPrimitive?.booleanOrNull == true
    val entries = getValue("entries").jsonObject
    val disk = (this["disk"] as? JsonObject)?.get("bytes")?.jsonPrimitive?.longOrNull
    if (counting) return KnowledgeOverview(null, null, null, disk)
    return KnowledgeOverview(
        requireNotNull(entries["total"]?.jsonPrimitive?.intOrNull),
        entries["docs"]?.jsonPrimitive?.intOrNull, entries["projects"]?.jsonPrimitive?.intOrNull, disk,
    )
}
