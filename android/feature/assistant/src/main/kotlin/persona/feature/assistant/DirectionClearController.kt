package persona.feature.assistant

import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.DirectionClearRequest
import persona.core.contracts.api.DirectionClearResponse
import persona.core.contracts.api.DirectionClearResult
import persona.core.hub.HubFailure
import java.util.UUID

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
    private data class AttemptKey(val scope: String, val session: SessionKey)

    var state by mutableStateOf(DirectionClearState())
        private set

    private var scopeKey: String = ""
    private var activeSession: SessionKey? = null
    private var probeGeneration: Long = 0L
    private var nextRunId: Long = 0L
    private val attempts = mutableMapOf<AttemptKey, DirectionClearRequest>()
    private val inFlight = mutableMapOf<AttemptKey, Long>()

    internal fun retainedAttempt(session: SessionKey, scope: String = scopeKey): DirectionClearRequest? =
        attempts[AttemptKey(scope, session)]

    internal fun isCurrent(capturedScope: String, session: SessionKey?): Boolean =
        scopeKey == capturedScope && activeSession == session

    fun bind(newScopeKey: String, newActive: SessionKey?) {
        if (scopeKey != newScopeKey) {
            val previousScope = scopeKey
            attempts.keys.removeAll { it.scope == previousScope }
            scopeKey = newScopeKey
            activeSession = newActive
            probeGeneration++
            state = DirectionClearState()
        } else if (activeSession != newActive) {
            val pendingConfirm = state.confirmation
            val previousSession = activeSession
            if (pendingConfirm != null && previousSession != null) {
                removeAttemptIfMatches(AttemptKey(scopeKey, previousSession), pendingConfirm.operationId)
            }
            activeSession = newActive
            probeGeneration++
            state = DirectionClearState()
        }
    }

    suspend fun probe(session: SessionKey?, api: AssistantManagement?, eligible: Boolean) {
        probeForScope(scopeKey, session, api, eligible)
    }

    private suspend fun probeForScope(
        capturedScope: String,
        session: SessionKey?,
        api: AssistantManagement?,
        eligible: Boolean,
    ) {
        if (!isCurrent(capturedScope, session)) return
        val generation = ++probeGeneration
        if (session == null || api == null || !eligible) {
            state = state.copy(offered = false, checking = false)
            return
        }
        state = state.copy(checking = true)
        val segments = try {
            api.conversationSwitchState(session)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            null
        }
        if (generation != probeGeneration || !isCurrent(capturedScope, session)) return
        state = state.copy(offered = segments != null && segments.directionClear && segments.epoch > 0L, checking = false)
    }

    suspend fun start(
        session: SessionKey, api: AssistantManagement, eligible: Boolean,
        onAccepted: suspend (DirectionClearResponse) -> Unit, onRefresh: suspend () -> Unit,
    ) {
        val capturedScope = scopeKey
        if (!isCurrent(capturedScope, session) || !state.canStart || !eligible) return
        val attemptKey = AttemptKey(capturedScope, session)
        runAttempt(capturedScope, session, api, eligible, onAccepted, onRefresh) {
            attempts[attemptKey] ?: run {
                val segments = api.conversationSwitchState(session)
                if (!isCurrent(capturedScope, session)) return@runAttempt null
                if (!segments.directionClear || segments.epoch <= 0L) {
                    state = state.copy(offered = false, notice = DirectionClearNotice.Failed(null))
                    return@runAttempt null
                }
                DirectionClearRequest(session.machineId, newOperationId(), segments.epoch).also { attempts[attemptKey] = it }
            }
        }
    }

    suspend fun retry(
        session: SessionKey, api: AssistantManagement, eligible: Boolean,
        onAccepted: suspend (DirectionClearResponse) -> Unit, onRefresh: suspend () -> Unit,
    ) {
        val capturedScope = scopeKey
        val attemptKey = AttemptKey(capturedScope, session)
        val request = attempts[attemptKey] ?: return
        if (!isCurrent(capturedScope, session) || !state.canRetry || state.working) return
        runAttempt(capturedScope, session, api, eligible, onAccepted, onRefresh) { request }
    }

    suspend fun confirm(
        shown: DirectionClearConfirmation, session: SessionKey, api: AssistantManagement, eligible: Boolean,
        onAccepted: suspend (DirectionClearResponse) -> Unit, onRefresh: suspend () -> Unit,
    ) {
        val capturedScope = scopeKey
        val attemptKey = AttemptKey(capturedScope, session)
        if (!isCurrent(capturedScope, session) || state.confirmation != shown || state.working) return
        state = state.copy(confirmation = null, notice = null, canRetry = false)
        if (shown.expiresAtMillis <= nowMillis()) {
            removeAttemptIfMatches(attemptKey, shown.operationId)
            state = state.copy(notice = DirectionClearNotice.ExpiredLocally)
            onRefresh()
            if (isCurrent(capturedScope, session)) probeForScope(capturedScope, session, api, eligible)
            return
        }
        val retained = attempts[attemptKey]?.takeIf { it.operationId == shown.operationId }
        if (retained == null) {
            state = state.copy(canRetry = false, notice = DirectionClearNotice.Failed(null))
            onRefresh()
            if (isCurrent(capturedScope, session)) probeForScope(capturedScope, session, api, eligible)
            return
        }
        val confirmed = retained.copy(confirmationToken = shown.token)
        attempts[attemptKey] = confirmed
        runAttempt(capturedScope, session, api, eligible, onAccepted, onRefresh) { confirmed }
    }

    suspend fun expireConfirmation(
        shown: DirectionClearConfirmation, session: SessionKey, api: AssistantManagement, eligible: Boolean,
        onAccepted: suspend (DirectionClearResponse) -> Unit, onRefresh: suspend () -> Unit,
    ) {
        if (!isCurrent(scopeKey, session) || state.confirmation != shown || shown.expiresAtMillis > nowMillis()) return
        confirm(shown, session, api, eligible, onAccepted, onRefresh)
    }

    fun cancelConfirmation(session: SessionKey) {
        val capturedScope = scopeKey
        val shown = state.confirmation ?: return
        if (!isCurrent(capturedScope, session)) return
        removeAttemptIfMatches(AttemptKey(capturedScope, session), shown.operationId)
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
        val attemptKey = AttemptKey(capturedScope, session)
        if (attemptKey in inFlight) return
        val runId = ++nextRunId
        inFlight[attemptKey] = runId
        state = state.copy(working = true, canRetry = false, notice = null)
        var activeRequest: DirectionClearRequest? = null
        try {
            val request = resolveRequest() ?: return
            activeRequest = request
            executePolls(capturedScope, attemptKey, session, api, eligible, request, onAccepted, onRefresh)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            val status = (error as? HubFailure)?.status
            val terminalClientError = status != null && status in 400..499 && status != 408 && status != 429
            if (terminalClientError) activeRequest?.let { removeAttemptIfMatches(attemptKey, it.operationId) }
            if (isCurrent(capturedScope, session)) {
                val retained = activeRequest?.let { req -> attempts[attemptKey]?.takeIf { it.operationId == req.operationId } }
                state = state.copy(
                    canRetry = !terminalClientError && retained != null,
                    notice = DirectionClearNotice.Failed(formatError(error)),
                )
            }
        } finally {
            if (inFlight[attemptKey] == runId) inFlight.remove(attemptKey)
            if (isCurrent(capturedScope, session)) state = state.copy(working = false)
        }
    }

    private suspend fun executePolls(
        capturedScope: String, attemptKey: AttemptKey, session: SessionKey, api: AssistantManagement, eligible: Boolean,
        request: DirectionClearRequest, onAccepted: suspend (DirectionClearResponse) -> Unit, onRefresh: suspend () -> Unit,
    ) {
        for (poll in 0 until maxPolls) {
            if (poll > 0) sleepMillis(pollDelayMillis)
            when (val result = api.clearDirection(session, request)) {
                is DirectionClearResult.Accepted -> {
                    if (!isValidDirectionClearAccepted(request, result.response, parseInstantMillis)) {
                        markCheckAgain(capturedScope, session)
                        return
                    }
                    removeAttemptIfMatches(attemptKey, request.operationId)
                    if (isCurrent(capturedScope, session)) {
                        state = state.copy(notice = null, canRetry = false, confirmation = null)
                        onAccepted(result.response)
                        if (isCurrent(capturedScope, session)) probeForScope(capturedScope, session, api, eligible)
                    }
                    return
                }
                is DirectionClearResult.Pending -> {
                    val resp = result.response
                    if (resp.operationId != request.operationId) { markCheckAgain(capturedScope, session); return }
                    when (resp.phase) {
                        in DirectionClearResponse.IN_PROGRESS_PHASES -> continue
                        DirectionClearResponse.PHASE_REJECTED -> {
                            removeAttemptIfMatches(attemptKey, request.operationId)
                            if (isCurrent(capturedScope, session)) {
                                state = state.copy(canRetry = false, notice = DirectionClearNotice.Failed(resp.message.takeIf(String::isNotBlank)))
                            }
                            return
                        }
                        else -> { markCheckAgain(capturedScope, session); return }
                    }
                }
                is DirectionClearResult.Refused -> {
                    handleRefusal(capturedScope, attemptKey, session, api, eligible, request, result.response, onRefresh)
                    return
                }
            }
        }
        markCheckAgain(capturedScope, session)
    }

    private suspend fun handleRefusal(
        capturedScope: String, attemptKey: AttemptKey, session: SessionKey, api: AssistantManagement, eligible: Boolean,
        request: DirectionClearRequest, resp: DirectionClearResponse, onRefresh: suspend () -> Unit,
    ) {
        val turn = resp.state
        val turnId = turn?.turnId?.takeIf(String::isNotBlank)
        val expiresAtMillis = turn?.expiresAt?.let(parseInstantMillis)
        val token = resp.confirmationToken?.takeIf(String::isNotBlank)
        val existingToken = request.confirmationToken
        if (resp.code == DirectionClearResponse.CODE_CONFIRMATION_REQUIRED && existingToken == null &&
            turnId != null && expiresAtMillis != null && expiresAtMillis > nowMillis() && token != null
        ) {
            if (isCurrent(capturedScope, session) && attempts[attemptKey]?.operationId == request.operationId) {
                state = state.copy(confirmation = DirectionClearConfirmation(turnId, expiresAtMillis, token, request.operationId))
            }
            return
        }
        removeAttemptIfMatches(attemptKey, request.operationId)
        val activeTurnId = turn?.takeIf { it.status == "working" }?.turnId?.takeIf(String::isNotBlank)
        val dropOffer = resp.code == DirectionClearResponse.CODE_INELIGIBLE || resp.code == DirectionClearResponse.CODE_UNSUPPORTED
        if (isCurrent(capturedScope, session)) {
            state = state.copy(
                offered = if (dropOffer) false else state.offered,
                canRetry = false,
                notice = DirectionClearNotice.Refused(resp.code, resp.message, activeTurnId),
            )
            if (!dropOffer) {
                onRefresh()
                if (isCurrent(capturedScope, session)) probeForScope(capturedScope, session, api, eligible)
            }
        }
    }

    private fun removeAttemptIfMatches(key: AttemptKey, operationId: String) {
        if (attempts[key]?.operationId == operationId) attempts.remove(key)
    }

    private fun markCheckAgain(capturedScope: String, session: SessionKey) {
        if (isCurrent(capturedScope, session)) state = state.copy(canRetry = true, notice = DirectionClearNotice.CheckAgain)
    }

    companion object {
        internal const val DefaultMaxPolls = 15
        internal const val DefaultPollDelayMillis = 1_000L
    }
}
