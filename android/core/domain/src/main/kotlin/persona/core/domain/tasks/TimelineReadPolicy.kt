package persona.core.domain.tasks

import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.TimelineAnchor
import persona.core.contracts.generated.TimelineEligibility
import persona.core.contracts.generated.TimelineEntryClass
import persona.core.contracts.generated.TimelineEntryMeta
import persona.core.contracts.generated.TimelineSourceKind
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementTimelineBucket
import persona.core.contracts.generated.UIPlacementTimelineDisclosure
import persona.core.contracts.generated.UIPlacementTimelineGrouping
import persona.core.contracts.generated.UIPlacementTimelinePosition
import persona.core.contracts.generated.UIPlacementTimelineStyle

/** Fail-closed disposition for a timeline entry under an adopted read policy (#37328). */
enum class TimelineDisposition { Inside, Outside }

enum class TimelineSafetyReason {
    MissingMetadata,
    IncompleteMetadata,
    UnknownClass,
    ProtectedClass,
    UnknownEligibility,
    LockedOutside,
    InconsistentLock,
    NoPolicy,
    InvalidPolicy,
    PositionOutside,
    Movable,
}

data class TimelineAssessment(
    val disposition: TimelineDisposition,
    val reason: TimelineSafetyReason,
    val classId: TimelineEntryClass? = null,
)

/**
 * Resolved read-only timeline folding policy for one Android form factor (#37328).
 *
 * Constructed only when all contract prerequisites hold:
 * 1. Public placements advertised `ui_placements_timeline_v2`;
 * 2. `layout.timeline.adopted == true`;
 * 3. Target conversation's history manager supports `fold_classes` (`assistant_timeline_v1`);
 * 4. An exact effective timeline bucket exists for the host scope chain (no client-side inheritance merge).
 *
 * When [valid] is false (for example, a blank scope or an unknown future scene value in `initial_disclosure`,
 * `grouping`, or `style`), [insideClasses] is empty so every entry fails visible without reverting to legacy
 * `fold_background=1`. Android currently consumes only per-class inside/outside positions and therefore does not
 * store the unused scene fields after validating them.
 */
data class TimelineReadPolicy(
    val scope: UIPlacementScope,
    val insideClasses: Set<TimelineEntryClass>,
    val valid: Boolean = true,
) {
    fun includes(classId: TimelineEntryClass?): Boolean =
        valid && classId != null && classId in insideClasses
}

/** Exact already-resolved scope lookup: Android never repeats the core baseline/override merge. */
fun effectiveTimelineBucket(
    effectiveTimeline: List<UIPlacementTimelineBucket>?,
    scopeChain: List<UIPlacementScope>,
): UIPlacementTimelineBucket? {
    if (effectiveTimeline.isNullOrEmpty()) return null
    for (scope in scopeChain) {
        val bucket = effectiveTimeline.firstOrNull { it.scope == scope }
        if (bucket != null) return bucket
    }
    return null
}

/**
 * Resolve the read-only timeline policy from [snapshot] for [scopeChain] (narrowest first, e.g.
 * `android:compact`, `compact`, `global`). Returns null whenever any prerequisite is absent, signalling the caller
 * to stay on the existing legacy background-fold path.
 */
fun resolveTimelineReadPolicy(
    snapshot: UIPlacementSnapshot?,
    scopeChain: List<UIPlacementScope>,
    historySupportsTimeline: Boolean,
): TimelineReadPolicy? {
    if (snapshot == null || !snapshot.timelineV2 || snapshot.layout.timeline?.adopted != true) return null
    if (!historySupportsTimeline) return null
    val bucket = effectiveTimelineBucket(snapshot.effectiveTimeline, scopeChain) ?: return null
    return resolveTimelineBucket(bucket)
}

internal fun resolveTimelineBucket(bucket: UIPlacementTimelineBucket): TimelineReadPolicy {
    val hasUnknownScene =
        bucket.initialDisclosure is UIPlacementTimelineDisclosure.Unknown ||
            bucket.grouping is UIPlacementTimelineGrouping.Unknown ||
            bucket.style is UIPlacementTimelineStyle.Unknown
    if (bucket.scope.raw.isBlank() || hasUnknownScene) {
        return TimelineReadPolicy(bucket.scope, emptySet(), valid = false)
    }
    val inside = LinkedHashSet<TimelineEntryClass>()
    for (entry in bucket.entries.orEmpty()) {
        if (entry.position != UIPlacementTimelinePosition.Inside) continue
        val classId = TimelineEntryClass.of(entry.classId.raw)
        if (isMovableTimelineClass(classId)) inside += classId
    }
    return TimelineReadPolicy(
        scope = bucket.scope,
        insideClasses = inside,
        valid = true,
    )
}

internal fun isMovableTimelineClass(classId: TimelineEntryClass): Boolean = when (classId) {
    TimelineEntryClass.Protected,
    TimelineEntryClass.UnknownValue,
    is TimelineEntryClass.Unknown,
    -> false
    else -> true
}

internal fun hasValidTimelineAnchor(anchor: TimelineAnchor): Boolean {
    if (anchor.sourceKind is TimelineSourceKind.Unknown) return false
    val hasSeq = anchor.seq?.let { it > 0L } == true
    val hasThroughSeq = anchor.throughSeq?.let { it > 0L } == true
    val hasBoundary = anchor.boundaryOrdinal?.let { it >= 0L } == true
    val hasItemId = !anchor.itemId?.raw.isNullOrBlank()
    val hasEventId = !anchor.eventId?.raw.isNullOrBlank()
    return hasSeq || hasThroughSeq || hasBoundary || hasItemId || hasEventId
}

/**
 * Fail-closed assessment of one entry's server metadata against [policy]. Missing, incomplete, unknown, protected,
 * locked, pending, failed, or unconfirmed entries always remain [TimelineDisposition.Outside].
 */
fun assessTimelineEntry(
    meta: TimelineEntryMeta?,
    policy: TimelineReadPolicy?,
): TimelineAssessment {
    if (meta == null) return TimelineAssessment(TimelineDisposition.Outside, TimelineSafetyReason.MissingMetadata)
    if (meta.id.raw.isBlank()) {
        return TimelineAssessment(TimelineDisposition.Outside, TimelineSafetyReason.IncompleteMetadata)
    }
    val classId = meta.classId
    when (classId) {
        TimelineEntryClass.Protected ->
            return TimelineAssessment(TimelineDisposition.Outside, TimelineSafetyReason.ProtectedClass, classId)
        TimelineEntryClass.UnknownValue, is TimelineEntryClass.Unknown ->
            return TimelineAssessment(TimelineDisposition.Outside, TimelineSafetyReason.UnknownClass, classId)
        else -> Unit
    }
    when (meta.eligibility) {
        TimelineEligibility.LockedOutside ->
            return TimelineAssessment(TimelineDisposition.Outside, TimelineSafetyReason.LockedOutside, classId)
        is TimelineEligibility.Unknown ->
            return TimelineAssessment(TimelineDisposition.Outside, TimelineSafetyReason.UnknownEligibility, classId)
        TimelineEligibility.Movable -> Unit
    }
    if (meta.lockReason != null) {
        return TimelineAssessment(TimelineDisposition.Outside, TimelineSafetyReason.InconsistentLock, classId)
    }
    if (!hasValidTimelineAnchor(meta.anchor)) {
        return TimelineAssessment(TimelineDisposition.Outside, TimelineSafetyReason.IncompleteMetadata, classId)
    }
    if (policy == null) return TimelineAssessment(TimelineDisposition.Outside, TimelineSafetyReason.NoPolicy, classId)
    if (!policy.valid) return TimelineAssessment(TimelineDisposition.Outside, TimelineSafetyReason.InvalidPolicy, classId)
    if (classId !in policy.insideClasses) {
        return TimelineAssessment(TimelineDisposition.Outside, TimelineSafetyReason.PositionOutside, classId)
    }
    return TimelineAssessment(TimelineDisposition.Inside, TimelineSafetyReason.Movable, classId)
}
