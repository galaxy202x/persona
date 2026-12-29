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
        val api = SuspendedManagement({ switchState(3L) }, { _, _ -> DirectionClearResult.Accepted(receipt) })
        val controller = newController(ArrayDeque(listOf("op-1")))
        controller.bind(scopeOne, sessionA); controller.probe(sessionA, api, eligible = true)

        val events = mutableListOf<String>()
        var storedHistory = "logical:seg-3"; var storedFloorSeq: Int? = null
        var storedMessages = listOf("stale-1", "stale-2"); var toastShown = 0
        controller.start(
            session = sessionA, api = api, eligible = true,
            onAccepted = { accepted ->
                applyAcceptedDirectionClear(
                    scopeOne, sessionA, accepted, controller::isCurrent,
                    applyReceipt = { _, resp ->
                        events += "apply"; storedMessages = emptyList()
                        storedHistory = resp.history.orEmpty(); storedFloorSeq = resp.clearFloorSeq
                    },
                    refresh = { _, _ -> events += "refresh"; assistantAttempt<Unit> { throw IllegalStateException("refresh 503") } },
                    showSuccess = { events += "toast"; toastShown++ },
                )
            },
            onRefresh = {},
        )
        assertEquals(listOf("apply", "refresh", "toast"), events)
        assertTrue(storedMessages.isEmpty()); assertEquals("logical:seg-4", storedHistory)
        assertEquals(12, storedFloorSeq); assertEquals(1, toastShown)
    }

    @Test fun lateCompletionForSessionADoesNotStallSessionBProbeOrToastOnB() = runTest {
        val clearAGate = CompletableDeferred<DirectionClearResult>()
        val probeBGate = CompletableDeferred<ConversationSwitchState>()
        var probeCallsA = 0
        val api = SuspendedManagement(
            onSegments = { if (it == sessionA) { probeCallsA++; switchState(2L) } else probeBGate.await() },
            onClear = { _, _ -> clearAGate.await() },
        )
        val controller = newController(ArrayDeque(listOf("op-a")))
        controller.bind(scopeOne, sessionA); controller.probe(sessionA, api, eligible = true)
        assertEquals(1, probeCallsA)

        val appliedReceipts = mutableListOf<Pair<SessionKey, DirectionClearResponse>>()
        var refreshCalls = 0; var toastCalls = 0
        val clearAJob = launch {
            controller.start(sessionA, api, eligible = true, onAccepted = { resp ->
                applyAcceptedDirectionClear(
                    scopeOne, sessionA, resp, controller::isCurrent,
                    applyReceipt = { target, accepted -> appliedReceipts += target to accepted },
                    refresh = { _, _ -> refreshCalls++ }, showSuccess = { toastCalls++ },
                )
            }, onRefresh = { refreshCalls++ })
        }
        runCurrent()

        controller.bind(scopeOne, sessionB)
        val probeBJob = launch { controller.probe(sessionB, api, eligible = true) }
        runCurrent(); assertTrue(controller.state.checking)

        // Direct probe for non-current session A must return before bumping probeGeneration or hitting the API.
        val callsBeforeStaleProbe = probeCallsA
        assertEquals(2, callsBeforeStaleProbe)
        controller.probe(sessionA, api, eligible = true)
        assertEquals(callsBeforeStaleProbe, probeCallsA)

        val receiptA = acceptedResponse("op-a", epoch = 3L, history = "logical:seg-3", seq = 5)
        clearAGate.complete(DirectionClearResult.Accepted(receiptA))
        clearAJob.join()
        assertEquals(listOf(sessionA to receiptA), appliedReceipts)
        assertEquals(0, refreshCalls); assertEquals(0, toastCalls)
        assertEquals(callsBeforeStaleProbe, probeCallsA)
        assertNull(controller.retainedAttempt(sessionA, scopeOne))
        assertTrue(controller.state.checking)

        probeBGate.complete(switchState(9L)); probeBJob.join()
        assertFalse(controller.state.checking); assertTrue(controller.state.offered)
    }

    @Test fun localApplyFailureDoesNotShowSuccessAndRetriesWithSameOperationId() = runTest {
        val sentRequests = mutableListOf<DirectionClearRequest>()
        val receipt = acceptedResponse("op-local-fail", epoch = 4L, history = "logical:seg-4", seq = 11)
        val api = SuspendedManagement({ switchState(3L) }, { _, req -> sentRequests += req; DirectionClearResult.Accepted(receipt) })
        val controller = newController(ArrayDeque(listOf("op-local-fail")))
        controller.bind(scopeOne, sessionA); controller.probe(sessionA, api, eligible = true)

        var applyAttempts = 0; var applied = 0; var refreshCalls = 0; var toastCalls = 0
        val onAccepted: suspend (DirectionClearResponse) -> Unit = { resp ->
            applyAcceptedDirectionClear(
                scopeOne, sessionA, resp, controller::isCurrent,
                applyReceipt = { _, _ -> if (++applyAttempts == 1) throw IllegalStateException("disk full"); applied++ },
                refresh = { _, _ -> refreshCalls++ }, showSuccess = { toastCalls++ },
            )
        }
        controller.start(sessionA, api, eligible = true, onAccepted = onAccepted, onRefresh = {})
        assertEquals(1, applyAttempts); assertEquals(0, applied); assertEquals(0, refreshCalls); assertEquals(0, toastCalls)
        assertTrue(controller.state.canRetry); assertTrue(controller.state.notice is DirectionClearNotice.Failed)
        assertEquals("op-local-fail", controller.retainedAttempt(sessionA)?.operationId)

        controller.retry(sessionA, api, eligible = true, onAccepted = onAccepted, onRefresh = {})
        assertEquals(2, sentRequests.size); assertTrue(sentRequests.all { it.operationId == "op-local-fail" })
        assertEquals(1, applied); assertEquals(1, refreshCalls); assertEquals(1, toastCalls)
        assertNull(controller.retainedAttempt(sessionA)); assertFalse(controller.state.canRetry); assertNull(controller.state.notice)
    }

    @Test fun lateRefusalForSessionADoesNotStallSessionBProbeOrPolluteNotice() = runTest {
        val clearAGate = CompletableDeferred<DirectionClearResult>()
        val probeBGate = CompletableDeferred<ConversationSwitchState>()
        val api = SuspendedManagement(
            onSegments = { if (it == sessionA) switchState(2L) else probeBGate.await() },
            onClear = { _, _ -> clearAGate.await() },
        )
        val controller = newController(ArrayDeque(listOf("op-ref")))
        controller.bind(scopeOne, sessionA); controller.probe(sessionA, api, eligible = true)

        var refreshCalls = 0
        val clearAJob = launch { controller.start(sessionA, api, eligible = true, onAccepted = {}, onRefresh = { refreshCalls++ }) }
        runCurrent()

        controller.bind(scopeOne, sessionB)
        val probeBJob = launch { controller.probe(sessionB, api, eligible = true) }
        runCurrent(); assertTrue(controller.state.checking)

        clearAGate.complete(DirectionClearResult.Refused(
            DirectionClearResponse("op-ref", code = DirectionClearResponse.CODE_TURN_CHANGED, message = "Turn changed", state = DirectionClearTurn("working", "turn-next")),
        ))
        clearAJob.join()
        assertEquals(0, refreshCalls); assertNull(controller.state.notice); assertTrue(controller.state.checking)

        probeBGate.complete(switchState(4L)); probeBJob.join()
        assertFalse(controller.state.checking); assertTrue(controller.state.offered)
    }

    @Test fun switchingAwayDuringAcceptedRefreshSuppressesToastOnNewSession() = runTest {
        val refreshGate = CompletableDeferred<Unit>()
        val probeBGate = CompletableDeferred<ConversationSwitchState>()
        val api = SuspendedManagement(
            onSegments = { if (it == sessionA) switchState(2L) else probeBGate.await() },
            onClear = { _, _ -> DirectionClearResult.Accepted(acceptedResponse("op-switch", epoch = 3L, history = "logical:seg-3", seq = 7)) },
        )
        val controller = newController(ArrayDeque(listOf("op-switch")))
        controller.bind(scopeOne, sessionA); controller.probe(sessionA, api, eligible = true)

        var applied = 0; var toasts = 0
        val clearAJob = launch {
            controller.start(sessionA, api, eligible = true, onAccepted = { resp ->
                applyAcceptedDirectionClear(
                    scopeOne, sessionA, resp, controller::isCurrent,
                    applyReceipt = { _, _ -> applied++ }, refresh = { _, _ -> refreshGate.await() }, showSuccess = { toasts++ },
                )
            }, onRefresh = {})
        }
        runCurrent(); assertEquals(1, applied)

        controller.bind(scopeOne, sessionB)
        val probeBJob = launch { controller.probe(sessionB, api, eligible = true) }
        runCurrent()

        refreshGate.complete(Unit); clearAJob.join()
        assertEquals(0, toasts); assertTrue(controller.state.checking)

        probeBGate.complete(switchState(5L)); probeBJob.join()
        assertFalse(controller.state.checking); assertTrue(controller.state.offered)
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
            val apiS1 = SuspendedManagement({ switchState(2L) }, { _, _ -> s1Gate.await(); lateOutcome() })
            val apiS2 = SuspendedManagement(
                onSegments = { switchState(10L) },
                onClear = { _, req ->
                    sentToS2 += req
                    if (req.confirmationToken == null) DirectionClearResult.Refused(
                        DirectionClearResponse(
                            req.operationId, epoch = 10L, code = DirectionClearResponse.CODE_CONFIRMATION_REQUIRED,
                            message = "Turn working", confirmationToken = "tok-s2",
                            state = DirectionClearTurn("working", "turn-s2", "2026-12-29T12:00:00Z"),
                        ),
                    ) else DirectionClearResult.Accepted(acceptedResponse(req.operationId, epoch = 11L, history = "logical:seg-11", seq = 15))
                },
            )
            val controller = newController(ArrayDeque(listOf("op-s1", "op-s2")))
            controller.bind(scopeOne, sharedKey); controller.probe(sharedKey, apiS1, eligible = true)

            val s1Job = launch { controller.start(sharedKey, apiS1, eligible = true, onAccepted = {}, onRefresh = {}) }
            runCurrent()

            controller.bind(scopeTwo, sharedKey); controller.probe(sharedKey, apiS2, eligible = true)
            controller.start(sharedKey, apiS2, eligible = true, onAccepted = {}, onRefresh = {})
            val confirm = controller.state.confirmation
            assertNotNull(confirm); assertEquals("op-s2", controller.retainedAttempt(sharedKey)?.operationId)

            s1Gate.complete(Unit); s1Job.join()
            assertEquals("op-s2", controller.retainedAttempt(sharedKey)?.operationId)
            assertEquals(confirm, controller.state.confirmation)

            var acceptedS2 = false
            controller.confirm(confirm!!, sharedKey, apiS2, eligible = true, onAccepted = { acceptedS2 = true }, onRefresh = {})
            assertTrue(acceptedS2); assertEquals(2, sentToS2.size)
            assertEquals("op-s2", sentToS2[1].operationId); assertEquals("tok-s2", sentToS2[1].confirmationToken)
        }
    }

    @Test fun scopeSwitchDuringAcceptedLocalApplyFailurePreservesAttemptForRetry() = runTest {
        val applyGate = CompletableDeferred<Unit>()
        val sentRequests = mutableListOf<DirectionClearRequest>()
        val receipt = acceptedResponse("op-scope-retry", epoch = 4L, history = "logical:seg-4", seq = 12)
        val api = SuspendedManagement({ switchState(3L) }, { _, req -> sentRequests += req; DirectionClearResult.Accepted(receipt) })
        val controller = newController(ArrayDeque(listOf("op-scope-retry", "op-unexpected")))
        controller.bind(scopeOne, sessionA); controller.probe(sessionA, api, eligible = true)

        var applyAttempts = 0; var applied = 0; var refreshes = 0; var toasts = 0
        val onAccepted: suspend (DirectionClearResponse) -> Unit = { resp ->
            applyAcceptedDirectionClear(
                scopeOne, sessionA, resp, controller::isCurrent,
                applyReceipt = { _, _ -> if (++applyAttempts == 1) { applyGate.await(); throw IllegalStateException("disk full") }; applied++ },
                refresh = { _, _ -> refreshes++ }, showSuccess = { toasts++ },
            )
        }
        val clearJob = launch { controller.start(sessionA, api, eligible = true, onAccepted = onAccepted, onRefresh = {}) }
        runCurrent(); assertEquals(1, applyAttempts); assertEquals(0, applied)

        controller.bind(scopeTwo, sessionB)
        applyGate.complete(Unit); clearJob.join()
        assertEquals(0, applied); assertEquals(0, refreshes); assertEquals(0, toasts)
        assertEquals("op-scope-retry", controller.retainedAttempt(sessionA, scopeOne)?.operationId)

        controller.bind(scopeOne, sessionA); controller.probe(sessionA, api, eligible = true)
        controller.start(sessionA, api, eligible = true, onAccepted = onAccepted, onRefresh = {})
        assertEquals(listOf("op-scope-retry", "op-scope-retry"), sentRequests.map { it.operationId })
        assertEquals(1, applied); assertEquals(1, refreshes); assertEquals(1, toasts)
        assertNull(controller.retainedAttempt(sessionA, scopeOne))
    }

    private fun switchState(epoch: Long) = ConversationSwitchState(enabled = true, epoch = epoch, directionClear = true)
    private fun acceptedResponse(opId: String, epoch: Long, history: String, seq: Int) = DirectionClearResponse(
        opId, epoch, DirectionClearResponse.PHASE_ACCEPTED, history = history, clearFloorAt = "2026-12-29T06:00:00Z", clearFloorSeq = seq,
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
