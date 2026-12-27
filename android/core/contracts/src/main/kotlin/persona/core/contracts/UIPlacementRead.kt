package persona.core.contracts

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.Transient
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementInvalidation
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementPresetID
import persona.core.contracts.generated.UIPlacementProtectedUndo
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementResolvedBucket
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementTimelineBucket

const val UIPlacementsFeature = "ui_placements_v1"
const val UIPlacementEntryPresentationFeature = "ui_placements_entry_presentation_v1"
const val UIPlacementPlanFeature = "ui_placements_plan_v1"
const val UIPlacementResolvedFeature = "ui_placements_resolved_v1"
const val UIPlacementTimelineFeature = "ui_placements_timeline_v1"
const val UIPlacementTimelineV2Feature = "ui_placements_timeline_v2"
const val AssistantTimelineFeature = "assistant_timeline_v1"

/** The built-in curated layout preset the hub-public recommendation catalog may advertise. */
val CompactFocusPresetId: UIPlacementPresetID = UIPlacementPresetID("compact_focus")

internal val GlobalPlacementScope = UIPlacementScope("global")

private val ClientScopePattern = Regex("^[a-z][a-z0-9_-]*:(compact|regular)$")

/** Scope precedence chain for a client scope: global -> shared form -> client. Unknown scopes have no layers. */
internal fun uiPlacementScopeLayers(scope: UIPlacementScope): List<UIPlacementScope> {
    val raw = scope.raw
    if (raw == GlobalPlacementScope.raw) return listOf(scope)
    if (raw == "compact" || raw == "regular") return listOf(GlobalPlacementScope, scope)
    val match = ClientScopePattern.matchEntire(raw) ?: return emptyList()
    return listOf(GlobalPlacementScope, UIPlacementScope(match.groupValues[1]), scope)
}

data class UIPlacementsChangedEvent(val invalidation: UIPlacementInvalidation) : ServerEvent

/**
 * The accepted layout defines preferences. The recommendation describes current availability and adoption choices.
 *
 * [protectedUndo] is the server's revision-bound undo marker for the latest explicit grouped adoption. It is present
 * only while its committed revision equals the current layout revision, so it doubles as the availability flag. Hubs
 * that predate protected undo omit the member and it decodes as null; the large previous image never reaches clients.
 * [resolved] carries server-computed host regions (including unadopted released entries, final order, and counting
 * rules) when negotiated with `view=ui_placements_entry_presentation_v1&resolved=android`; when absent (older Hub,
 * offline cache, or immediate post-write preview before reread), clients merge shipped released defaults with
 * [effective] / [layout] via one small fallback helper.
 */
@Serializable
data class UIPlacementSnapshot(
    val layout: UIPlacementLayout,
    val recommendation: UIPlacementRecommendation,
    @SerialName("protected_undo") val protectedUndo: UIPlacementProtectedUndo? = null,
    val effective: List<UIPlacementBucket>? = null,
    val resolved: List<UIPlacementResolvedBucket>? = null,
    @SerialName("effective_timeline") val effectiveTimeline: List<UIPlacementTimelineBucket>? = null,
    @Transient val entryPresentation: Boolean = false,
    @Transient val planSupported: Boolean = false,
    @Transient val resolvedSupported: Boolean = false,
    @Transient val timelineV2: Boolean = false,
)
