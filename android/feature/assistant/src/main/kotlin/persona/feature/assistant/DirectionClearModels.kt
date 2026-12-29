package persona.feature.assistant

import android.content.res.Resources
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.DirectionClearRequest
import persona.core.contracts.api.DirectionClearResponse
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.targetSupportsDirectionClear
import java.time.OffsetDateTime

internal data class DirectionClearConfirmation(
    val turnId: String,
    val expiresAtMillis: Long,
    internal val token: String,
    internal val operationId: String,
)

internal sealed interface DirectionClearNotice {
    data object ExpiredLocally : DirectionClearNotice
    data class Refused(val code: String, val message: String, val activeTurnId: String? = null) : DirectionClearNotice
    data object CheckAgain : DirectionClearNotice
    data class Failed(val detail: String?) : DirectionClearNotice
}

internal data class DirectionClearState(
    val offered: Boolean = false,
    val checking: Boolean = false,
    val working: Boolean = false,
    val canRetry: Boolean = false,
    val confirmation: DirectionClearConfirmation? = null,
    val notice: DirectionClearNotice? = null,
) {
    val isBusy: Boolean get() = working
    val canStart: Boolean get() = offered && !working && confirmation == null
}

internal fun parseDirectionClearInstantMillis(raw: String): Long? =
    runCatching { OffsetDateTime.parse(raw.trim()).toInstant().toEpochMilli() }.getOrNull()

internal fun isValidDirectionClearAccepted(
    request: DirectionClearRequest,
    resp: DirectionClearResponse,
    parseInstantMillis: (String) -> Long?,
): Boolean {
    val history = resp.history
    val clearFloorSeq = resp.clearFloorSeq
    val clearFloorAt = resp.clearFloorAt
    return resp.operationId == request.operationId &&
        resp.phase == DirectionClearResponse.PHASE_ACCEPTED &&
        resp.epoch > 0L &&
        !history.isNullOrBlank() &&
        clearFloorSeq != null &&
        clearFloorSeq >= 0 &&
        clearFloorAt?.let(parseInstantMillis) != null
}

internal suspend fun applyAcceptedDirectionClear(
    capturedScope: String,
    session: SessionKey,
    receipt: DirectionClearResponse,
    isCurrent: (String, SessionKey) -> Boolean,
    applyReceipt: suspend (SessionKey, DirectionClearResponse) -> Unit,
    refresh: suspend (String, SessionKey) -> Unit,
    showSuccess: () -> Unit,
) {
    assistantAttempt { applyReceipt(session, receipt) }
    if (!isCurrent(capturedScope, session)) return
    refresh(capturedScope, session)
    if (!isCurrent(capturedScope, session)) return
    showSuccess()
}

/** Whether [active] is an eligible direction leader conversation on a manager advertising `assistant_direction_clear`. */
internal fun isDirectionClearTarget(
    demo: Boolean,
    offline: Boolean,
    onMain: Boolean,
    active: SessionKey?,
    shown: Session?,
    snapshot: AssistantSnapshot,
    hubFeatures: Set<String>,
    managerRoster: ManagerRoster?,
    defaultManagerId: String,
    currentManagerId: String,
    hasManagement: Boolean,
): Boolean {
    if (demo || offline || onMain || !hasManagement || active == null || shown == null) return false
    if (!shown.assistant || shown.archived || shown.deleted || shown.unlisted) return false
    val background = snapshot.backgroundSupervisor?.takeIf(String::isNotBlank)
    if (active.sessionId == background || active.sessionId !in snapshot.leaders) return false
    val owner = shown.manager?.takeIf(String::isNotBlank)
        ?: snapshot.managerId.takeIf(String::isNotBlank)
        ?: currentManagerId
    return targetSupportsDirectionClear(hubFeatures, owner, defaultManagerId, managerRoster)
}

internal fun directionClearNoticeText(resources: Resources, notice: DirectionClearNotice): String = when (notice) {
    DirectionClearNotice.ExpiredLocally -> resources.getString(R.string.assistant_direction_clear_expired)
    DirectionClearNotice.CheckAgain -> resources.getString(R.string.assistant_direction_clear_check)
    is DirectionClearNotice.Failed -> notice.detail?.takeIf(String::isNotBlank)?.let { detail ->
        resources.getString(R.string.assistant_clear_context_failed, detail)
    } ?: resources.getString(R.string.assistant_direction_clear_failed_generic)
    is DirectionClearNotice.Refused -> {
        val turnSuffix = notice.activeTurnId?.takeIf(String::isNotBlank)?.let { turn ->
            " " + resources.getString(R.string.assistant_direction_clear_current_turn, turn)
        }.orEmpty()
        when (notice.code) {
            DirectionClearResponse.CODE_CONFIRMATION_EXPIRED ->
                resources.getString(R.string.assistant_direction_clear_expired) + turnSuffix
            DirectionClearResponse.CODE_TURN_CHANGED ->
                resources.getString(R.string.assistant_direction_clear_turn_changed) + turnSuffix
            DirectionClearResponse.CODE_INTERACTION_PENDING ->
                resources.getString(R.string.assistant_direction_clear_pending)
            else -> notice.message.takeIf(String::isNotBlank)?.let { msg ->
                resources.getString(R.string.assistant_clear_context_failed, msg)
            } ?: resources.getString(R.string.assistant_direction_clear_failed_generic)
        }
    }
}
