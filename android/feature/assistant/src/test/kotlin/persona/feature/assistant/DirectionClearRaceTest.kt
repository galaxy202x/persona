package persona.feature.assistant

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.SessionKey
import persona.core.contracts.api.*
import persona.core.hub.HubError
import persona.core.hub.HubFailure

@OptIn(ExperimentalCoroutinesApi::class)
class DirectionClearRaceTest {
    private val sessionA = SessionKey("mac-1", "dir-a")
    private val sessionB = SessionKey("mac-1", "dir-b")
    private val sharedKey = SessionKey("mac-1", "dir-shared")
    private val scopeOne = "hub-1|assistant"
    private val scopeTwo = "hub-2|work"

    @Test fun acceptedReceiptAppliesBoundaryBeforeRefreshAndSurvivesRefreshFailure() = runTest {
        val receipt = acceptedResponse("op-1", epoch = 4L, history = "logical:seg-4", seq = 12)
        val api = SuspendedManagement(
            onSegments = { ConversationSwitchState(enabled = true, epoch = 3L, directionClear = true) },
            onClear = { _, _ -> DirectionClearResult.Accepted(receipt) },
        )
        val controller = newController(ArrayDeque(listOf("op-1")))
        controller.bind(scopeOne, sessionA)
        controller.probe(sessionA, api, eligible = true)

        val events = mutableListOf<String>()
        var storedHistory = "logical:seg-3"
        var storedFloorSeq: Int? = null
        var storedMessages = listOf("stale-1", "stale-2")
        var toastShown = 0

        controller.start(
            session = sessionA, api = api, eligible = true,
            onAccepted = { accepted ->
                applyAcceptedDirectionClear(
                    capturedScope = scopeOne, session = sessionA, receipt = accepted,
                    isCurrent = controller::isCurrent,
                    applyReceipt = { _, resp ->
                        events += "apply"
                        storedMessages = emptyList()
                        storedHistory = resp.history.orEmpty()
                        storedFloorSeq = resp.clearFloorSeq
                    },
                    refresh = { _, _ ->
                        events += "refresh"
                        assistantAttempt<Unit> { throw IllegalStateException("refresh 503") }
                    },
                    showSuccess = { events += "toast"; toastShown++ },
                )
            },
            onRefresh = {},
        )

        assertEquals(listOf("apply", "refresh", "toast"), events)
        assertTrue(storedMessages.isEmpty())
        assertEquals("logical:seg-4", storedHistory)
        assertEquals(12, storedFloorSeq)
        assertEquals(1, toastShown)
    }

    @Test fun lateCompletionForSessionADoesNotStallSessionBProbeOrToastOnB() = runTest {
        val clearAGate = CompletableDeferred<DirectionClearResult>()
        val probeBGate = CompletableDeferred<ConversationSwitchState>()
        var probeCallsA = 0
        val api = SuspendedManagement(
            onSegments = { session ->
                if (session == sessionA) {
                    probeCallsA++
                    ConversationSwitchState(enabled = true, epoch = 2L, directionClear = true)
                } else probeBGate.await()
            },
            onClear = { _, _ -> clearAGate.await() },
        )
        val controller = newController(ArrayDeque(listOf("op-a")))
        controller.bind(scopeOne, sessionA)
        controller.probe(sessionA, api, eligible = true)
        assertEquals(1, probeCallsA)

        var acceptedUiCalls = 0
        var refreshCalls = 0
        val clearAJob = launch {
            controller.start(sessionA, api, eligible = true, onAccepted = { acceptedUiCalls++ }, onRefresh = { refreshCalls++ })
        }
        runCurrent()

        controller.bind(scopeOne, sessionB)
        val probeBJob = launch { controller.probe(sessionB, api, eligible = true) }
        runCurrent()
        assertTrue(controller.state.checking)

        // Direct probe for non-current session A must return before bumping probeGeneration.
        controller.probe(sessionA, api, eligible = true)
        assertEquals(1, probeCallsA)

        clearAGate.complete(DirectionClearResult.Accepted(acceptedResponse("op-a", epoch = 3L, history = "logical:seg-3", seq = 5)))
        clearAJob.join()
        assertEquals(0, acceptedUiCalls)
        assertEquals(0, refreshCalls)
        assertEquals(1, probeCallsA)
        assertTrue(controller.state.checking)

        probeBGate.complete(ConversationSwitchState(enabled = true, epoch = 9L, directionClear = true))
        probeBJob.join()
        assertFalse(controller.state.checking)
        assertTrue(controller.state.offered)
    }

    @Test fun lateRefusalForSessionADoesNotStallSessionBProbeOrPolluteNotice() = runTest {
        val clearAGate = CompletableDeferred<DirectionClearResult>()
        val probeBGate = CompletableDeferred<ConversationSwitchState>()
        val api = SuspendedManagement(
            onSegments = { session ->
                if (session == sessionA) ConversationSwitchState(enabled = true, epoch = 2L, directionClear = true)
                else probeBGate.await()
            },
            onClear = { _, _ -> clearAGate.await() },
        )
        val controller = newController(ArrayDeque(listOf("op-ref")))
        controller.bind(scopeOne, sessionA)
        controller.probe(sessionA, api, eligible = true)

        var refreshCalls = 0
        val clearAJob = launch {
            controller.start(sessionA, api, eligible = true, onAccepted = {}, onRefresh = { refreshCalls++ })
        }
        runCurrent()

        controller.bind(scopeOne, sessionB)
        val probeBJob = launch { controller.probe(sessionB, api, eligible = true) }
        runCurrent()
        assertTrue(controller.state.checking)

        clearAGate.complete(
            DirectionClearResult.Refused(
                DirectionClearResponse(
                    operationId = "op-ref", code = DirectionClearResponse.CODE_TURN_CHANGED,
                    message = "Turn changed", state = DirectionClearTurn("working", "turn-next"),
                ),
            ),
        )
        clearAJob.join()
        assertEquals(0, refreshCalls)
        assertNull(controller.state.notice)
        assertTrue(controller.state.checking)

        probeBGate.complete(ConversationSwitchState(enabled = true, epoch = 4L, directionClear = true))
        probeBJob.join()
        assertFalse(controller.state.checking)
        assertTrue(controller.state.offered)
    }

    @Test fun switchingAwayDuringAcceptedRefreshSuppressesToastOnNewSession() = runTest {
        val refreshGate = CompletableDeferred<Unit>()
        val probeBGate = CompletableDeferred<ConversationSwitchState>()
        val api = SuspendedManagement(
            onSegments = { session ->
                if (session == sessionA) ConversationSwitchState(enabled = true, epoch = 2L, directionClear = true)
                else probeBGate.await()
            },
            onClear = { _, _ -> DirectionClearResult.Accepted(acceptedResponse("op-switch", epoch = 3L, history = "logical:seg-3", seq = 7)) },
        )
        val controller = newController(ArrayDeque(listOf("op-switch")))
        controller.bind(scopeOne, sessionA)
        controller.probe(sessionA, api, eligible = true)

        var applied = 0
        var toasts = 0
        val clearAJob = launch {
            controller.start(
                sessionA, api, eligible = true,
                onAccepted = { resp ->
                    applyAcceptedDirectionClear(
                        capturedScope = scopeOne, session = sessionA, receipt = resp, isCurrent = controller::isCurrent,
                        applyReceipt = { _, _ -> applied++ }, refresh = { _, _ -> refreshGate.await() }, showSuccess = { toasts++ },
                    )
                },
                onRefresh = {},
            )
        }
        runCurrent()
        assertEquals(1, applied)

        controller.bind(scopeOne, sessionB)
        val probeBJob = launch { controller.probe(sessionB, api, eligible = true) }
        runCurrent()

        refreshGate.complete(Unit)
        clearAJob.join()
        assertEquals(0, toasts)
        assertTrue(controller.state.checking)

        probeBGate.complete(ConversationSwitchState(enabled = true, epoch = 5L, directionClear = true))
        probeBJob.join()
        assertFalse(controller.state.checking)
        assertTrue(controller.state.offered)
    }

    @Test fun staleScopeCompletionDoesNotRemoveNewScopeAttemptBeforeConfirm() = runTest {
        val outcomes = listOf<() -> DirectionClearResult>(
            { DirectionClearResult.Accepted(acceptedResponse("op-s1", epoch = 3L, history = "logical:seg-3", seq = 6)) },
            { DirectionClearResult.Refused(DirectionClearResponse("op-s1", code = DirectionClearResponse.CODE_INELIGIBLE)) },
            { DirectionClearResult.Pending(DirectionClearResponse("op-s1", phase = DirectionClearResponse.PHASE_REJECTED)) },
            { throw HubFailure(HubError.Server, "bad request", status = 400, retryable = false) },
        )
        for (lateOutcome in outcomes) {
            val s1Gate = CompletableDeferred<Unit>()
            val sentToS2 = mutableListOf<DirectionClearRequest>()
            val apiS1 = SuspendedManagement(
                onSegments = { ConversationSwitchState(enabled = true, epoch = 2L, directionClear = true) },
                onClear = { _, _ -> s1Gate.await(); lateOutcome() },
            )
            val apiS2 = SuspendedManagement(
                onSegments = { ConversationSwitchState(enabled = true, epoch = 10L, directionClear = true) },
                onClear = { _, req ->
                    sentToS2 += req
                    if (req.confirmationToken == null) {
                        DirectionClearResult.Refused(
                            DirectionClearResponse(
                                operationId = req.operationId, epoch = 10L,
                                code = DirectionClearResponse.CODE_CONFIRMATION_REQUIRED, message = "Turn working",
                                confirmationToken = "tok-s2",
                                state = DirectionClearTurn("working", "turn-s2", "2026-12-29T12:00:00Z"),
                            ),
                        )
                    } else {
                        DirectionClearResult.Accepted(acceptedResponse(req.operationId, epoch = 11L, history = "logical:seg-11", seq = 15))
                    }
                },
            )
            val controller = newController(ArrayDeque(listOf("op-s1", "op-s2")))
            controller.bind(scopeOne, sharedKey)
            controller.probe(sharedKey, apiS1, eligible = true)

            val s1Job = launch { controller.start(sharedKey, apiS1, eligible = true, onAccepted = {}, onRefresh = {}) }
            runCurrent()

            controller.bind(scopeTwo, sharedKey)
            controller.probe(sharedKey, apiS2, eligible = true)
            controller.start(sharedKey, apiS2, eligible = true, onAccepted = {}, onRefresh = {})
            val confirm = controller.state.confirmation
            assertNotNull(confirm)
            assertEquals("op-s2", controller.retainedAttempt(sharedKey)?.operationId)

            s1Gate.complete(Unit)
            s1Job.join()
            assertEquals("op-s2", controller.retainedAttempt(sharedKey)?.operationId)
            assertEquals(confirm, controller.state.confirmation)

            var acceptedS2 = false
            controller.confirm(confirm!!, sharedKey, apiS2, eligible = true, onAccepted = { acceptedS2 = true }, onRefresh = {})
            assertTrue(acceptedS2)
            assertEquals(2, sentToS2.size)
            assertEquals("op-s2", sentToS2[1].operationId)
            assertEquals("tok-s2", sentToS2[1].confirmationToken)
        }
    }

    private fun acceptedResponse(opId: String, epoch: Long, history: String, seq: Int) =
        DirectionClearResponse(
            operationId = opId, epoch = epoch, phase = DirectionClearResponse.PHASE_ACCEPTED,
            history = history, clearFloorAt = "2026-12-29T06:00:00Z", clearFloorSeq = seq,
        )

    private fun newController(opIds: ArrayDeque<String>) = DirectionClearController(
        maxPolls = 3, pollDelayMillis = 0L, nowMillis = { 1_767_000_000_000L }, sleepMillis = {},
        newOperationId = { opIds.removeFirst() }, parseInstantMillis = ::parseDirectionClearInstantMillis,
    )

    private class SuspendedManagement(
        private val onSegments: suspend (SessionKey) -> ConversationSwitchState,
        private val onClear: suspend (SessionKey, DirectionClearRequest) -> DirectionClearResult,
    ) : AssistantManagement {
        override suspend fun conversationSwitchState(session: SessionKey) = onSegments(session)
        override suspend fun clearDirection(session: SessionKey, request: DirectionClearRequest) = onClear(session, request)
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
