package persona.feature.assistant

import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.DirectionClearRequest
import persona.core.contracts.api.DirectionClearResponse
import persona.core.contracts.api.DirectionClearResult
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.targetSupportsDirectionClear
import persona.core.hub.HubFailure
import java.time.OffsetDateTime
import java.util.UUID

internal data class DirectionClearConfirmation(val turnId: String, val expiresAtMillis: Long, internal val token: String)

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

/** Whether [active] is an eligible direction leader conversation on a manager advertising `assistant_direction_clear`. */
internal fun isDirectionClearTarget(
    demo: Boolean, offline: Boolean, onMain: Boolean, active: SessionKey?, shown: Session?,
    snapshot: AssistantSnapshot, hubFeatures: Set<String>, managerRoster: ManagerRoster?,
    defaultManagerId: String, currentManagerId: String, hasManagement: Boolean,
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

/**
 * State machine for turn-scoped direction clear (`POST /api/v1/assistant/conversations/{id}/clear`).
 * Preserves [DirectionClearRequest.operationId] across confirmation, 202 polling, and retryable failures.
 */
@Stable
internal class DirectionClearController(
    private val maxPolls: Int = DefaultMaxPolls,
    private val pollDelayMillis: Long = DefaultPollDelayMillis,
    private val nowMillis: () -> Long = System::currentTimeMillis,
    private val sleepMillis: suspend (Long) -> Unit = { delay(it) },
    private val newOperationId: () -> String = { UUID.randomUUID().toString() },
    private val parseInstantMillis: (String) -> Long? = ::parseDirectionClearInstantMillis,
    private val formatError: (Exception) -> String? = { it.message?.takeIf(String::isNotBlank) },
) {
    var state by mutableStateOf(DirectionClearState())
        private set

    private var scopeKey: String = ""
    private var activeSession: SessionKey? = null
    private var probeGeneration: Long = 0L
    private val attempts = mutableMapOf<SessionKey, DirectionClearRequest>()

    internal fun retainedAttempt(session: SessionKey): DirectionClearRequest? = attempts[session]

    fun bind(newScopeKey: String, newActive: SessionKey?) {
        if (scopeKey != newScopeKey) {
            scopeKey = newScopeKey
            activeSession = newActive
            probeGeneration++
            attempts.clear()
            state = DirectionClearState()
        } else if (activeSession != newActive) {
            activeSession?.takeIf { state.confirmation != null }?.let(attempts::remove)
            activeSession = newActive
            probeGeneration++
            state = DirectionClearState()
        }
    }

    suspend fun probe(session: SessionKey?, api: AssistantManagement?, eligible: Boolean) {
        val generation = ++probeGeneration
        val capturedScope = scopeKey
        if (session == null || api == null || !eligible) {
            if (isCurrent(capturedScope, session)) state = state.copy(offered = false, checking = false)
            return
        }
        if (isCurrent(capturedScope, session)) state = state.copy(checking = true)
        val segments = try {
            api.conversationSwitchState(session)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            null
        }
        if (generation != probeGeneration || !isCurrent(capturedScope, session)) return
        state = state.copy(offered = segments?.directionClear == true && segments.epoch > 0L, checking = false)
    }

    suspend fun start(
        session: SessionKey, api: AssistantManagement, eligible: Boolean,
        onAccepted: suspend (DirectionClearResponse) -> Unit, onRefresh: suspend () -> Unit,
    ) {
        val capturedScope = scopeKey
        if (!isCurrent(capturedScope, session) || !state.canStart || !eligible) return
        runAttempt(capturedScope, session, api, eligible, onAccepted, onRefresh) {
            attempts[session] ?: run {
                val segments = api.conversationSwitchState(session)
                if (!isCurrent(capturedScope, session)) return@runAttempt null
                if (!segments.directionClear || segments.epoch <= 0L) {
                    state = state.copy(offered = false, notice = DirectionClearNotice.Failed(null))
                    return@runAttempt null
                }
                DirectionClearRequest(session.machineId, newOperationId(), segments.epoch).also { attempts[session] = it }
            }
        }
    }

    suspend fun retry(
        session: SessionKey, api: AssistantManagement, eligible: Boolean,
        onAccepted: suspend (DirectionClearResponse) -> Unit, onRefresh: suspend () -> Unit,
    ) {
        val capturedScope = scopeKey
        val request = attempts[session] ?: return
        if (!isCurrent(capturedScope, session) || !state.canRetry || state.working) return
        runAttempt(capturedScope, session, api, eligible, onAccepted, onRefresh) { request }
    }

    suspend fun confirm(
        shown: DirectionClearConfirmation, session: SessionKey, api: AssistantManagement, eligible: Boolean,
        onAccepted: suspend (DirectionClearResponse) -> Unit, onRefresh: suspend () -> Unit,
    ) {
        val capturedScope = scopeKey
        if (!isCurrent(capturedScope, session) || state.confirmation != shown || state.working) return
        state = state.copy(confirmation = null, notice = null, canRetry = false)
        if (shown.expiresAtMillis <= nowMillis()) {
            attempts.remove(session)
            state = state.copy(notice = DirectionClearNotice.ExpiredLocally)
            onRefresh()
            probe(session, api, eligible)
            return
        }
        val confirmed = attempts[session]?.copy(confirmationToken = shown.token) ?: return
        attempts[session] = confirmed
        runAttempt(capturedScope, session, api, eligible, onAccepted, onRefresh) { confirmed }
    }

    suspend fun expireConfirmation(
        shown: DirectionClearConfirmation, session: SessionKey, api: AssistantManagement, eligible: Boolean,
        onAccepted: suspend (DirectionClearResponse) -> Unit, onRefresh: suspend () -> Unit,
    ) {
        if (state.confirmation != shown || shown.expiresAtMillis > nowMillis()) return
        confirm(shown, session, api, eligible, onAccepted, onRefresh)
    }

    fun cancelConfirmation(session: SessionKey) {
        if (state.confirmation == null) return
        attempts.remove(session)
        state = state.copy(confirmation = null)
    }

    fun dismissNotice() {
        if (!state.working) state = state.copy(notice = null, canRetry = false)
    }

    private suspend fun runAttempt(
        capturedScope: String, session: SessionKey, api: AssistantManagement, eligible: Boolean,
        onAccepted: suspend (DirectionClearResponse) -> Unit, onRefresh: suspend () -> Unit,
        resolveRequest: suspend () -> DirectionClearRequest?,
    ) {
        state = state.copy(working = true, canRetry = false, notice = null)
        try {
            val request = resolveRequest() ?: return
            executePolls(capturedScope, session, api, eligible, request, onAccepted, onRefresh)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            val status = (error as? HubFailure)?.status
            val terminalClientError = status != null && status in 400..499 && status != 408 && status != 429
            if (terminalClientError) attempts.remove(session)
            if (isCurrent(capturedScope, session)) {
                state = state.copy(
                    canRetry = !terminalClientError && attempts[session] != null,
                    notice = DirectionClearNotice.Failed(formatError(error)),
                )
            }
        } finally {
            if (isCurrent(capturedScope, session)) state = state.copy(working = false)
        }
    }

    private suspend fun executePolls(
        capturedScope: String, session: SessionKey, api: AssistantManagement, eligible: Boolean,
        request: DirectionClearRequest, onAccepted: suspend (DirectionClearResponse) -> Unit, onRefresh: suspend () -> Unit,
    ) {
        for (poll in 0 until maxPolls) {
            if (poll > 0) sleepMillis(pollDelayMillis)
            when (val result = api.clearDirection(session, request)) {
                is DirectionClearResult.Accepted -> {
                    if (!isValidAccepted(request, result.response)) { markCheckAgain(capturedScope, session); return }
                    attempts.remove(session)
                    if (isCurrent(capturedScope, session)) state = state.copy(notice = null, canRetry = false, confirmation = null)
                    if (scopeKey == capturedScope) { onAccepted(result.response); probe(session, api, eligible) }
                    return
                }
                is DirectionClearResult.Pending -> {
                    val resp = result.response
                    if (resp.operationId != request.operationId) { markCheckAgain(capturedScope, session); return }
                    when (resp.phase) {
                        in DirectionClearResponse.IN_PROGRESS_PHASES -> continue
                        DirectionClearResponse.PHASE_REJECTED -> {
                            attempts.remove(session)
                            if (isCurrent(capturedScope, session)) {
                                state = state.copy(canRetry = false, notice = DirectionClearNotice.Failed(resp.message.takeIf(String::isNotBlank)))
                            }
                            return
                        }
                        else -> { markCheckAgain(capturedScope, session); return }
                    }
                }
                is DirectionClearResult.Refused -> {
                    handleRefusal(capturedScope, session, api, eligible, request, result.response, onRefresh)
                    return
                }
            }
        }
        markCheckAgain(capturedScope, session)
    }

    private suspend fun handleRefusal(
        capturedScope: String, session: SessionKey, api: AssistantManagement, eligible: Boolean,
        request: DirectionClearRequest, resp: DirectionClearResponse, onRefresh: suspend () -> Unit,
    ) {
        val turn = resp.state
        val turnId = turn?.turnId?.takeIf(String::isNotBlank)
        val expiresAtMillis = turn?.expiresAt?.let(parseInstantMillis)
        val token = resp.confirmationToken?.takeIf(String::isNotBlank)
        if (resp.code == DirectionClearResponse.CODE_CONFIRMATION_REQUIRED && request.confirmationToken == null &&
            turnId != null && expiresAtMillis != null && expiresAtMillis > nowMillis() && token != null
        ) {
            if (isCurrent(capturedScope, session)) state = state.copy(confirmation = DirectionClearConfirmation(turnId, expiresAtMillis, token))
            return
        }
        attempts.remove(session)
        val activeTurnId = turn?.takeIf { it.status == "working" }?.turnId?.takeIf(String::isNotBlank)
        val dropOffer = resp.code == DirectionClearResponse.CODE_INELIGIBLE || resp.code == DirectionClearResponse.CODE_UNSUPPORTED
        if (isCurrent(capturedScope, session)) {
            state = state.copy(
                offered = if (dropOffer) false else state.offered,
                canRetry = false,
                notice = DirectionClearNotice.Refused(resp.code, resp.message, activeTurnId),
            )
        }
        if (scopeKey == capturedScope && !dropOffer) { onRefresh(); probe(session, api, eligible) }
    }

    private fun markCheckAgain(capturedScope: String, session: SessionKey) {
        if (isCurrent(capturedScope, session)) state = state.copy(canRetry = true, notice = DirectionClearNotice.CheckAgain)
    }

    private fun isValidAccepted(request: DirectionClearRequest, resp: DirectionClearResponse): Boolean =
        resp.operationId == request.operationId && resp.phase == DirectionClearResponse.PHASE_ACCEPTED &&
            resp.epoch > 0L && !resp.history.isNullOrBlank() && resp.clearFloorSeq != null &&
            resp.clearFloorSeq >= 0 && resp.clearFloorAt?.let(parseInstantMillis) != null

    private fun isCurrent(capturedScope: String, session: SessionKey?): Boolean =
        scopeKey == capturedScope && activeSession == session

    companion object {
        internal const val DefaultMaxPolls = 15
        internal const val DefaultPollDelayMillis = 1_000L
    }
}
