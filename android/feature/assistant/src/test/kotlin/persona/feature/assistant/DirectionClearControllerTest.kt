package persona.feature.assistant

import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantDirectionClearFeature
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantNotes
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.ConversationSwitchState
import persona.core.contracts.api.DirectionClearRequest
import persona.core.contracts.api.DirectionClearResponse
import persona.core.contracts.api.DirectionClearResult
import persona.core.contracts.api.DirectionClearTurn
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledTask
import persona.core.hub.HubError
import persona.core.hub.HubFailure

class DirectionClearControllerTest {
    private val key = SessionKey("mac-1", "dir-1")
    private val mainKey = SessionKey("mac-1", "main-1")
    private val sideKey = SessionKey("mac-1", "side-1")
    private val leaderSession = Session(machineId = "mac-1", sessionId = "dir-1", title = "Launch", assistant = true)
    private val mainSession = Session(machineId = "mac-1", sessionId = "main-1", title = "Main", assistant = true)
    private val sideSession = Session(machineId = "mac-1", sessionId = "side-1", title = "Side", assistant = true)
    private val snapshot = AssistantSnapshot(mainKey, listOf(mainSession, leaderSession, sideSession), leaders = listOf("dir-1"))

    @Test fun eligibilityTargetsOnlyActiveLeaderWithManagerSupport() {
        val roster = ManagerRoster(
            managers = listOf(
                HubManager(id = "assistant", name = "Default", online = true, isDefault = true),
                HubManager(id = "work", name = "Work", online = true, assistantDirectionClear = true),
                HubManager(id = "legacy", name = "Legacy", online = true, assistantDirectionClear = false),
            ),
            defaultId = "assistant",
        )
        fun eligible(onMain: Boolean, active: SessionKey, shown: Session, features: Set<String> = setOf(AssistantDirectionClearFeature), current: String = "assistant") =
            isDirectionClearTarget(false, false, onMain, active, shown, snapshot, features, roster, "assistant", current, hasManagement = true)

        assertTrue(eligible(false, key, leaderSession))
        assertFalse(eligible(true, mainKey, mainSession))
        assertFalse(eligible(false, sideKey, sideSession))
        assertFalse(eligible(false, key, leaderSession.copy(manager = "legacy"), current = "legacy"))
        assertTrue(eligible(false, key, leaderSession.copy(manager = "work"), features = emptySet(), current = "work"))
    }

    @Test fun pollsPendingResponsesUntilAcceptedAndRefreshesEpoch() = runTest {
        var epoch = 3L
        val api = FakeManagement(
            segmentsProvider = { ConversationSwitchState(enabled = true, epoch = epoch, directionClear = true) },
            clearAnswers = ArrayDeque(
                listOf(
                    Result.success(DirectionClearResult.Pending(DirectionClearResponse("op-1", 3, DirectionClearResponse.PHASE_PREPARING))),
                    Result.success(DirectionClearResult.Pending(DirectionClearResponse("op-1", 3, DirectionClearResponse.PHASE_ACTIVE))),
                    Result.success(acceptedResult("op-1", 4, "logical:seg-4", 10)),
                ),
            ),
        )
        val controller = newController(opIds = ArrayDeque(listOf("op-1")))
        controller.bind("hub|assistant", key)
        controller.probe(key, api, eligible = true)
        assertTrue(controller.state.offered)

        var acceptedResp: DirectionClearResponse? = null
        controller.start(key, api, eligible = true, onAccepted = { acceptedResp = it; epoch = it.epoch }, onRefresh = {})
        assertEquals("logical:seg-4", acceptedResp?.history)
        assertEquals(3, api.clearRequests.size)
        assertTrue(api.clearRequests.all { it.operationId == "op-1" && it.expectedEpoch == 3L })
        assertNull(controller.retainedAttempt(key))
        assertFalse(controller.state.working)
        assertNull(controller.state.notice)
    }

    @Test fun confirmationRequiredKeepsOperationIdAndSendsTokenOnConfirm() = runTest {
        val now = 1_767_000_000_000L
        val api = FakeManagement(
            segmentsProvider = { ConversationSwitchState(enabled = true, epoch = 2, directionClear = true) },
            clearAnswers = ArrayDeque(
                listOf(
                    Result.success(
                        DirectionClearResult.Refused(
                            DirectionClearResponse(
                                operationId = "op-confirm", epoch = 2,
                                code = DirectionClearResponse.CODE_CONFIRMATION_REQUIRED, message = "Turn working",
                                confirmationToken = "tok-99",
                                state = DirectionClearTurn("working", "turn-42", "2026-12-29T12:00:00Z"),
                            ),
                        ),
                    ),
                    Result.success(acceptedResult("op-confirm", 3, "logical:seg-3", 5)),
                ),
            ),
        )
        val controller = newController(now = { now }, opIds = ArrayDeque(listOf("op-confirm")))
        controller.bind("hub|assistant", key)
        controller.probe(key, api, eligible = true)

        controller.start(key, api, eligible = true, onAccepted = {}, onRefresh = {})
        val confirm = controller.state.confirmation
        assertNotNull(confirm)
        assertEquals("turn-42", confirm?.turnId)
        assertEquals("op-confirm", controller.retainedAttempt(key)?.operationId)

        var accepted = false
        controller.confirm(confirm!!, key, api, eligible = true, onAccepted = { accepted = true }, onRefresh = {})
        assertTrue(accepted)
        assertEquals(2, api.clearRequests.size)
        assertNull(api.clearRequests[0].confirmationToken)
        assertEquals("tok-99", api.clearRequests[1].confirmationToken)
        assertEquals("op-confirm", api.clearRequests[1].operationId)
        assertEquals(2L, api.clearRequests[1].expectedEpoch)
        assertNull(controller.state.confirmation)
    }

    @Test fun localConfirmationExpiryRefreshesWithoutSubmittingExpiredToken() = runTest {
        var now = 1_767_000_000_000L
        val api = FakeManagement(
            segmentsProvider = { ConversationSwitchState(enabled = true, epoch = 2, directionClear = true) },
            clearAnswers = ArrayDeque(
                listOf(
                    Result.success(
                        DirectionClearResult.Refused(
                            DirectionClearResponse(
                                operationId = "op-exp", epoch = 2,
                                code = DirectionClearResponse.CODE_CONFIRMATION_REQUIRED,
                                confirmationToken = "tok-exp",
                                state = DirectionClearTurn("working", "turn-1", "2026-12-29T10:00:05Z"),
                            ),
                        ),
                    ),
                ),
            ),
        )
        val controller = newController(
            now = { now },
            parseInstant = { if (it == "2026-12-29T10:00:05Z") now + 5_000L else parseDirectionClearInstantMillis(it) },
            opIds = ArrayDeque(listOf("op-exp")),
        )
        controller.bind("hub|assistant", key)
        controller.probe(key, api, eligible = true)
        controller.start(key, api, eligible = true, onAccepted = {}, onRefresh = {})
        val confirm = controller.state.confirmation!!

        now += 6_000L
        var refreshed = 0
        controller.expireConfirmation(confirm, key, api, eligible = true, onAccepted = {}, onRefresh = { refreshed++ })
        assertEquals(1, api.clearRequests.size)
        assertEquals(1, refreshed)
        assertEquals(DirectionClearNotice.ExpiredLocally, controller.state.notice)
        assertNull(controller.retainedAttempt(key))
    }

    @Test fun refusalCodesSurfaceDetailsDropIneligibleAndRefreshConversation() = runTest {
        val api = FakeManagement(
            segmentsProvider = { ConversationSwitchState(enabled = true, epoch = 2, directionClear = true) },
            clearAnswers = ArrayDeque(
                listOf(
                    Result.success(
                        DirectionClearResult.Refused(
                            DirectionClearResponse(
                                operationId = "op-1", code = DirectionClearResponse.CODE_TURN_CHANGED,
                                message = "Turn changed", state = DirectionClearTurn("working", "turn-next"),
                            ),
                        ),
                    ),
                    Result.success(
                        DirectionClearResult.Refused(
                            DirectionClearResponse("op-2", code = DirectionClearResponse.CODE_INELIGIBLE, message = "No longer eligible"),
                        ),
                    ),
                ),
            ),
        )
        val controller = newController(opIds = ArrayDeque(listOf("op-1", "op-2")))
        controller.bind("hub|assistant", key)
        controller.probe(key, api, eligible = true)

        var refreshed = 0
        controller.start(key, api, eligible = true, onAccepted = {}, onRefresh = { refreshed++ })
        val turnChanged = controller.state.notice as DirectionClearNotice.Refused
        assertEquals(DirectionClearResponse.CODE_TURN_CHANGED, turnChanged.code)
        assertEquals("turn-next", turnChanged.activeTurnId)
        assertEquals(1, refreshed)
        assertTrue(controller.state.offered)

        controller.start(key, api, eligible = true, onAccepted = {}, onRefresh = { refreshed++ })
        assertFalse(controller.state.offered)
        assertEquals(DirectionClearResponse.CODE_INELIGIBLE, (controller.state.notice as DirectionClearNotice.Refused).code)
    }

    @Test fun retryableFailuresAndPollLimitPreserveOperationIdWhileClientErrorsDropIt() = runTest {
        val api = FakeManagement(
            segmentsProvider = { ConversationSwitchState(enabled = true, epoch = 6, directionClear = true) },
            clearAnswers = ArrayDeque(
                listOf(
                    Result.failure(HubFailure(HubError.Server, "temporary 503", status = 503, retryable = true)),
                    Result.success(DirectionClearResult.Pending(DirectionClearResponse("op-retry", 6, DirectionClearResponse.PHASE_PREPARING))),
                    Result.success(DirectionClearResult.Pending(DirectionClearResponse("op-retry", 6, DirectionClearResponse.PHASE_ACTIVE))),
                    Result.success(acceptedResult("op-retry", 7, "logical:seg-7", 0)),
                    Result.failure(HubFailure(HubError.Server, "bad request", status = 400, retryable = false)),
                ),
            ),
        )
        val controller = newController(maxPolls = 2, opIds = ArrayDeque(listOf("op-retry", "op-bad")))
        controller.bind("hub|assistant", key)
        controller.probe(key, api, eligible = true)

        controller.start(key, api, eligible = true, onAccepted = {}, onRefresh = {})
        assertTrue(controller.state.canRetry)
        assertEquals("op-retry", controller.retainedAttempt(key)?.operationId)

        controller.retry(key, api, eligible = true, onAccepted = {}, onRefresh = {})
        assertTrue(controller.state.canRetry)
        assertEquals(DirectionClearNotice.CheckAgain, controller.state.notice)
        assertEquals("op-retry", controller.retainedAttempt(key)?.operationId)

        var accepted = false
        controller.retry(key, api, eligible = true, onAccepted = { accepted = true }, onRefresh = {})
        assertTrue(accepted)
        assertEquals(listOf("op-retry", "op-retry", "op-retry", "op-retry"), api.clearRequests.map { it.operationId })
        assertNull(controller.retainedAttempt(key))

        controller.start(key, api, eligible = true, onAccepted = {}, onRefresh = {})
        assertFalse(controller.state.canRetry)
        assertNull(controller.retainedAttempt(key))
    }

    private fun acceptedResult(opId: String, epoch: Long, history: String, seq: Int) =
        DirectionClearResult.Accepted(
            DirectionClearResponse(
                operationId = opId, epoch = epoch, phase = DirectionClearResponse.PHASE_ACCEPTED,
                history = history, clearFloorAt = "2026-12-29T06:00:00Z", clearFloorSeq = seq,
            ),
        )

    private fun newController(
        maxPolls: Int = 5,
        now: () -> Long = { 1_767_000_000_000L },
        parseInstant: (String) -> Long? = ::parseDirectionClearInstantMillis,
        opIds: ArrayDeque<String> = ArrayDeque(listOf("op-1")),
    ) = DirectionClearController(
        maxPolls = maxPolls, pollDelayMillis = 0L, nowMillis = now, sleepMillis = {},
        newOperationId = { opIds.removeFirst() }, parseInstantMillis = parseInstant,
    )

    private class FakeManagement(
        private val segmentsProvider: () -> ConversationSwitchState,
        private val clearAnswers: ArrayDeque<Result<DirectionClearResult>>,
    ) : AssistantManagement {
        val clearRequests = mutableListOf<DirectionClearRequest>()
        override suspend fun conversationSwitchState(session: SessionKey) = segmentsProvider()
        override suspend fun clearDirection(session: SessionKey, request: DirectionClearRequest): DirectionClearResult {
            clearRequests += request
            return clearAnswers.removeFirst().getOrThrow()
        }
        override suspend fun warm() = Unit
        override suspend fun endConversation(session: SessionKey) = error("unused")
        override suspend fun tasks(): List<ScheduledTask> = emptyList()
        override suspend fun saveTask(task: ScheduledTask) = error("unused")
        override suspend fun deleteTask(id: String) = error("unused")
        override suspend fun runTask(id: String): SessionKey = error("unused")
        override suspend fun freshTask(id: String): ScheduledTask = error("unused")
        override suspend fun runs(): List<Run> = emptyList()
        override suspend fun notes() = AssistantNotes()
        override suspend fun setNotes(text: String) = error("unused")
        override suspend fun memory(): List<MemoryFile> = emptyList()
        override suspend fun saveMemory(name: String, content: String) = error("unused")
        override suspend fun deleteMemory(name: String) = error("unused")
    }
}
