package persona.core.data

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
    fun rejectsHistory(incomingHistory: String?): Boolean =
        incomingHistory != null && incomingHistory != history && incomingHistory in retiredHistories

    companion object {
        fun fromReceipt(
            receipt: DirectionClearResponse,
            previous: DirectionClearBoundary?,
            previousHistory: String? = null,
            seenHistories: Set<String> = emptySet(),
        ): DirectionClearBoundary? {
            val history = receipt.history?.takeIf(String::isNotBlank) ?: return null
            val floorSeq = receipt.clearFloorSeq?.takeIf { it >= 0 } ?: return null
            val floorAt = receipt.clearFloorAt?.takeIf(String::isNotBlank)
            val epoch = receipt.epoch
            if (epoch <= 0L) return null
            if (previous != null) {
                if (epoch < previous.epoch) return null
                if (epoch == previous.epoch && history == previous.history && floorSeq < previous.clearFloorSeq) {
                    return null
                }
            }
            val retired = buildSet {
                previous?.let { prev ->
                    addAll(prev.retiredHistories)
                    if (prev.history.isNotBlank() && prev.history != history) add(prev.history)
                }
                previousHistory?.takeIf { it.isNotBlank() && it != history }?.let(::add)
                seenHistories.forEach { seen ->
                    if (seen.isNotBlank() && seen != history) add(seen)
                }
                remove(history)
            }
            return DirectionClearBoundary(
                epoch = epoch,
                history = history,
                clearFloorSeq = floorSeq,
                clearFloorAt = floorAt,
                retiredHistories = retired,
            )
        }
    }
}
