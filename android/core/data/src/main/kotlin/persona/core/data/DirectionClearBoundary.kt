package persona.core.data

import persona.core.contracts.api.DirectionClearResponse

/**
 * Monotonic local boundary applied from an accepted `assistant_direction_clear` receipt.
 * Tracks [retiredHistory] so delayed pre-clear pages or pushes from the replaced history cannot
 * resurrect old messages while the subsequent refresh catches up.
 */
internal data class DirectionClearBoundary(
    val epoch: Long,
    val history: String,
    val clearFloorSeq: Int,
    val clearFloorAt: String?,
    val retiredHistory: String? = null,
) {
    fun rejectsHistory(incomingHistory: String?): Boolean =
        incomingHistory != null && retiredHistory != null && incomingHistory == retiredHistory

    companion object {
        fun fromReceipt(
            receipt: DirectionClearResponse,
            previous: DirectionClearBoundary?,
            previousHistory: String?,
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
            val retired = previousHistory?.takeIf { it != history }
                ?: previous?.retiredHistory?.takeIf { it != history }
            return DirectionClearBoundary(
                epoch = epoch,
                history = history,
                clearFloorSeq = floorSeq,
                clearFloorAt = floorAt,
                retiredHistory = retired,
            )
        }
    }
}
