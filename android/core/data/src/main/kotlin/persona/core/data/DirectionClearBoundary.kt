package persona.core.data

import java.time.Instant
import java.time.OffsetDateTime
import persona.core.contracts.Item
import persona.core.contracts.api.DirectionClearResponse

/**
 * Monotonic local boundary applied from an accepted `assistant_direction_clear` receipt.
 * Tracks all [retiredHistories] so delayed pre-clear pages or pushes from any replaced history
 * cannot resurrect old messages across consecutive clears or when a new-segment push precedes the receipt.
 */
internal data class DirectionClearBoundary(
    val epoch: Long,
    val history: String,
    val clearFloorSeq: Int,
    val clearFloorAt: String?,
    val retiredHistories: Set<String> = emptySet(),
) {
    private val clearFloorAtInstant: Instant? = parseInstant(clearFloorAt)

    fun rejectsHistory(incomingHistory: String?): Boolean =
        incomingHistory != null && incomingHistory != history && incomingHistory in retiredHistories

    fun rejectsScreenAt(ts: String?): Boolean {
        val floor = clearFloorAtInstant ?: return false
        val eventInstant = parseInstant(ts) ?: return false
        return eventInstant.isBefore(floor)
    }

    /**
     * Returns true when a same-history payload carries no items or watermark beyond [clearFloorSeq],
     * meaning a pre-clear request returning this payload has nothing post-clear to contribute.
     */
    fun isPreClearForSameHistory(
        incomingHistory: String?,
        items: List<Item>,
        toSeq: Int?,
    ): Boolean {
        if (incomingHistory != history || clearFloorSeq <= 0) return false
        if (items.any { it.seq > clearFloorSeq }) return false
        val highSeq: Int = toSeq ?: items.maxOfOrNull { it.seq } ?: 0
        return highSeq <= clearFloorSeq
    }

    fun isSameAcceptedBoundary(other: DirectionClearBoundary): Boolean =
        epoch == other.epoch && history == other.history && clearFloorSeq == other.clearFloorSeq

    /**
     * Enforces the same-history clear-floor invariant: once [history] is bounded by [clearFloorSeq] > 0,
     * no item with `seq <= clearFloorSeq` may survive in memory or disk snapshots, `covered` cannot lag
     * behind `clearFloorSeq`, and `hasMore` cannot claim older items across the clear floor.
     */
    fun sanitize(state: ContinuityAdapter.State): ContinuityAdapter.State {
        if (state.history != history || clearFloorSeq <= 0) return state
        val hadPreClearItems = state.items.any { it.seq <= clearFloorSeq }
        val filtered = if (hadPreClearItems) state.items.filter { it.seq > clearFloorSeq } else state.items
        val covered = maxOf(state.covered, clearFloorSeq)
        val cannotHaveMore = filtered.isEmpty() || filtered.minOf { it.seq } <= clearFloorSeq + 1
        val hasMore = if (cannotHaveMore) false else state.hasMore
        val committedToSeq = state.committedToSeq?.let { maxOf(it, clearFloorSeq).takeIf { c -> c < covered } }
        if (!hadPreClearItems && covered == state.covered && hasMore == state.hasMore && committedToSeq == state.committedToSeq) {
            return state
        }
        return state.copy(items = filtered, covered = covered, hasMore = hasMore, committedToSeq = committedToSeq)
    }

    fun sanitize(cached: CachedChat): CachedChat {
        if (cached.history != history || clearFloorSeq <= 0) return cached
        val hadPreClearItems = cached.items.any { it.seq <= clearFloorSeq }
        val filtered = if (hadPreClearItems) cached.items.filter { it.seq > clearFloorSeq } else cached.items
        val covered = maxOf(cached.covered, clearFloorSeq)
        val cannotHaveMore = filtered.isEmpty() || filtered.minOf { it.seq } <= clearFloorSeq + 1
        val hasMore = if (cannotHaveMore) false else cached.hasMore
        if (!hadPreClearItems && covered == cached.covered && hasMore == cached.hasMore) return cached
        return cached.copy(items = filtered, covered = covered, hasMore = hasMore)
    }

    fun sanitizeOlder(
        incomingHistory: String?,
        items: List<Item>,
        hasMore: Boolean,
    ): ContinuityAdapter.Input.Older {
        if (incomingHistory != history || clearFloorSeq <= 0) return ContinuityAdapter.Input.Older(items, hasMore)
        val hitFloor = items.any { it.seq <= clearFloorSeq }
        val filtered = if (hitFloor) items.filter { it.seq > clearFloorSeq } else items
        val reachedFloor = hitFloor || (filtered.isNotEmpty() && filtered.minOf { it.seq } <= clearFloorSeq + 1)
        return ContinuityAdapter.Input.Older(filtered, if (reachedFloor) false else hasMore)
    }

    /**
     * Advances the active boundary segment when the session moves to a non-retired successor history
     * (such as a normal model/runtime switch after clear), retiring the previous active history
     * while preserving [clearFloorAt] and all previously retired histories.
     */
    fun advanceTo(nextHistory: String): DirectionClearBoundary {
        if (nextHistory.isBlank() || nextHistory == history || rejectsHistory(nextHistory)) return this
        return copy(
            history = nextHistory,
            clearFloorSeq = 0,
            retiredHistories = retiredHistories + history,
        )
    }

    data class ReceiptResolution(
        val boundary: DirectionClearBoundary,
        val superseded: Boolean = false,
    )

    companion object {
        private fun parseInstant(raw: String?): Instant? {
            val trimmed = raw?.trim()?.takeIf(String::isNotEmpty) ?: return null
            return runCatching { OffsetDateTime.parse(trimmed).toInstant() }.getOrNull()
        }

        private fun mergeFloorAt(incoming: String?, previous: DirectionClearBoundary?): String? {
            val candidate = incoming?.takeIf(String::isNotBlank)
            val prior = previous?.clearFloorAt?.takeIf(String::isNotBlank)
            if (candidate == null) return prior
            if (prior == null) return candidate
            val candidateInstant = parseInstant(candidate)
            val priorInstant = previous?.clearFloorAtInstant
            return when {
                candidateInstant != null && priorInstant != null ->
                    if (candidateInstant.isBefore(priorInstant)) prior else candidate
                candidateInstant != null -> candidate
                priorInstant != null -> prior
                else -> candidate
            }
        }

        fun resolveReceipt(
            receipt: DirectionClearResponse,
            previous: DirectionClearBoundary?,
            previousHistory: String? = null,
            seenHistories: Set<String> = emptySet(),
        ): ReceiptResolution? {
            val history = receipt.history?.takeIf(String::isNotBlank) ?: return null
            val floorSeq = receipt.clearFloorSeq?.takeIf { it >= 0 } ?: return null
            val floorAt = mergeFloorAt(receipt.clearFloorAt, previous)
            val epoch = receipt.epoch
            if (epoch <= 0L) return null
            if (previous != null) {
                if (epoch < previous.epoch) return null
                if (epoch == previous.epoch && (history != previous.history || floorSeq < previous.clearFloorSeq)) {
                    return null
                }
                if (previous.rejectsHistory(history)) return null
            }
            val observed = seenHistories.filter(String::isNotBlank)
            val targetIdx = observed.indexOf(history)
            if (targetIdx >= 0 && targetIdx < observed.lastIndex) {
                val latestObserved = observed.last()
                val retired = buildSet {
                    previous?.let { prev ->
                        addAll(prev.retiredHistories)
                        if (prev.history.isNotBlank() && prev.history != latestObserved) add(prev.history)
                    }
                    observed.subList(0, observed.lastIndex).forEach { seen ->
                        if (seen != latestObserved) add(seen)
                    }
                    remove(latestObserved)
                }
                return ReceiptResolution(
                    boundary = DirectionClearBoundary(
                        epoch = epoch,
                        history = latestObserved,
                        clearFloorSeq = 0,
                        clearFloorAt = floorAt,
                        retiredHistories = retired,
                    ),
                    superseded = true,
                )
            }
            val retired = buildSet {
                previous?.let { prev ->
                    addAll(prev.retiredHistories)
                    if (prev.history.isNotBlank() && prev.history != history) add(prev.history)
                }
                previousHistory?.takeIf { it.isNotBlank() && it != history }?.let(::add)
                observed.forEach { seen ->
                    if (seen != history) add(seen)
                }
                remove(history)
            }
            return ReceiptResolution(
                boundary = DirectionClearBoundary(
                    epoch = epoch,
                    history = history,
                    clearFloorSeq = floorSeq,
                    clearFloorAt = floorAt,
                    retiredHistories = retired,
                ),
                superseded = false,
            )
        }

        fun fromReceipt(
            receipt: DirectionClearResponse,
            previous: DirectionClearBoundary?,
            previousHistory: String? = null,
            seenHistories: Set<String> = emptySet(),
        ): DirectionClearBoundary? =
            resolveReceipt(receipt, previous, previousHistory, seenHistories)?.boundary
    }
}
