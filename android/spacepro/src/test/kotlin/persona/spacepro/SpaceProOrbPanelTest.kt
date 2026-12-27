package persona.spacepro

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.Session
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.spacepro.state.ORB_REVIEW_PENDING_NOTICE
import persona.spacepro.state.OrbPhase
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.VoiceCaptureStatus
import persona.spacepro.state.VoiceOrbState
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.toSpatialOrbPanel

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProOrbPanelTest {
    private val first = Session("desk", "first", title = "Trip planning", assistant = true)
    private val other = Session("desk", "second", title = "Shopping", assistant = true)
    private val ready = SpatialUiState(
        workspaceMode = WorkspaceMode.Demo, sessions = listOf(first, other), selectedAssistantSessionKey = first.key,
    )
    private val recording = VoiceOrbState(
        status = VoiceCaptureStatus.Listening, isListening = true, partialTranscript = "Start planning",
    )
    private val finished = VoiceOrbState(finalTranscript = "Start planning a trip")

    private class Transport : MessageTransport {
        override val readyToSend = MutableStateFlow(true)
        override val supportsClientOps = true
        val sent = mutableListOf<MessageRequest>()
        override suspend fun send(request: MessageRequest): MessageTransportResult {
            sent += request
            return MessageTransportResult.Accepted
        }
    }

    @Test fun quickPromptCannotFollowASelectionChangeOrReplaceADraft() = runTest {
        val transport = Transport()
        val controller = SpatialAppController(backgroundScope)
        controller.installLiveTransportsForTest(HubScope("hub", "gen"), transport, null, sessions = listOf(first, other))
        controller.mutateStateForTest { it.copy(selectedAssistantSessionKey = first.key) }
        val shown = controller.state.value.toSpatialOrbPanel()
        assertTrue(shown.canUsePrompts)
        controller.mutateStateForTest { it.copy(selectedAssistantSessionKey = other.key) }
        controller.dispatchQuickVoicePrompt("First request", shown)
        runCurrent()
        assertTrue(transport.sent.isEmpty())
        controller.updateDraft(other.key, "Keep these words")
        val current = controller.state.value.toSpatialOrbPanel()
        controller.dispatchQuickVoicePrompt("Second request", current)
        runCurrent()
        assertEquals(other.key, transport.sent.single().session)
        assertEquals("Keep these words", controller.state.value.drafts[other.key])
        val _ = controller.advanceLifecycleGenForTest()
        controller.dispatchQuickVoicePrompt("Old request", current)
        runCurrent()
        assertEquals(1, transport.sent.size)
    }

    @Test fun partialAndLateFinalWordsNeverTurnTheStopTargetIntoSend() {
        for (words in listOf("", "Start planning", "Start planning a much longer trip")) {
            val listening = ready.copy(
                voiceState = recording.copy(captureToken = 7L, partialTranscript = words, finalTranscript = "First"),
            ).toSpatialOrbPanel()
            assertEquals(OrbPhase.Listening, listening.phase)
            assertTrue(listening.canStop)
            assertFalse(listening.canSend)
            assertFalse(listening.canUsePrompts)
        }
        val settling = ready.copy(
            voiceState = finished.copy(status = VoiceCaptureStatus.Processing, captureToken = 7L),
        ).toSpatialOrbPanel()
        assertEquals(OrbPhase.Transcribing, settling.phase)
        assertFalse(settling.canStop || settling.canRecord || settling.canSend)
        val review = ready.copy(voiceState = finished.copy(captureToken = 7L)).toSpatialOrbPanel()
        assertEquals(OrbPhase.Review, review.phase)
        assertTrue(review.canSend)
        assertFalse(review.canRecord || review.canStop)
        assertFalse(ready.copy(voiceState = finished).toSpatialOrbPanel().canSend)
        assertFalse(ready.copy(voiceState = finished.copy(captureToken = 7L, partialTranscript = "more")).toSpatialOrbPanel().canSend)
    }

    @Test fun stopRetainsTheWholeMessageUntilExplicitReviewAndSendsOnceWithoutChangingTypedDraft() = runTest {
        val transport = Transport()
        val controller = SpatialAppController(backgroundScope)
        controller.installLiveTransportsForTest(HubScope("hub", "gen"), transport, null, sessions = listOf(first))
        controller.updateDraft(first.key, "Keep this draft")
        controller.simulateOrbDictationForTest(recording)
        val live = controller.state.value.toSpatialOrbPanel()
        controller.sendReviewedOrbTranscript(live)
        assertTrue(controller.state.value.voiceListening)
        assertTrue(controller.state.value.optimisticMessages.isEmpty())
        controller.stopOrbCapture(live.voice.captureToken)
        val review = controller.state.value.toSpatialOrbPanel()
        assertTrue(review.canSend)
        assertEquals(recording.partialTranscript, review.voice.finalTranscript)
        assertEquals(first.key, review.recipient)
        assertEquals(first.title, review.title)
        controller.dismissVoiceOrb()
        assertEquals(review, controller.state.value.toSpatialOrbPanel())
        controller.sendReviewedOrbTranscript(review)
        controller.sendReviewedOrbTranscript(review)
        runCurrent()
        assertEquals(first.key, transport.sent.single().session)
        assertEquals(recording.partialTranscript, transport.sent.single().text)
        assertEquals("Keep this draft", controller.state.value.drafts[first.key])
        assertEquals("", controller.state.value.voiceState.activeTranscript)
    }

    @Test fun selectingAnotherChatDuringCaptureNeverRetargetsAReview() = runTest {
        val transport = Transport()
        val controller = SpatialAppController(backgroundScope)
        controller.installLiveTransportsForTest(HubScope("hub", "gen"), transport, null, sessions = listOf(first, other))
        controller.mutateStateForTest { it.copy(selectedAssistantSessionKey = first.key) }
        controller.simulateOrbDictationForTest(recording)
        val token = controller.state.value.voiceState.captureToken
        controller.mutateStateForTest { it.copy(selectedAssistantSessionKey = other.key) }
        controller.emitVoiceStateForTest(finished.copy(captureToken = token))
        val changed = controller.state.value.toSpatialOrbPanel()
        assertTrue(changed.changedChat)
        assertFalse(changed.canSend)
        controller.sendReviewedOrbTranscript(changed)
        controller.mutateStateForTest { it.copy(selectedAssistantSessionKey = first.key) }
        val original = controller.state.value.toSpatialOrbPanel()
        assertTrue(original.canSend)
        val _ = controller.advanceLifecycleGenForTest()
        controller.sendReviewedOrbTranscript(original)
        runCurrent()
        assertEquals(finished.finalTranscript, controller.state.value.voiceState.finalTranscript)
        assertTrue(transport.sent.isEmpty())
    }

    @Test fun staleStopCancelAndSendDoNotTouchANewerRecordingOrInlineMicrophone() = runTest {
        val controller = SpatialAppController(backgroundScope)
        controller.installLiveTransportsForTest(HubScope("hub", "gen"), Transport(), null, sessions = listOf(first, other))
        controller.simulateOrbDictationForTest(finished)
        val old = controller.state.value.toSpatialOrbPanel()
        controller.simulateOrbDictationForTest(recording)
        controller.stopOrbCapture(old.voice.captureToken)
        controller.cancelOrbCapture(old.voice.captureToken)
        controller.sendReviewedOrbTranscript(old)
        assertTrue(controller.state.value.voiceListening)
        controller.cancelOrbCapture(controller.state.value.voiceState.captureToken)
        controller.simulateInlineDictationForTest(other.key, "Preview", recording)
        val inline = controller.state.value
        val panel = inline.toSpatialOrbPanel()
        assertEquals(OrbPhase.InUse, panel.phase)
        assertTrue(panel.voice.activeTranscript.isEmpty())
        assertFalse(panel.voice.isListening || panel.canSend || panel.canRecord || panel.canUsePrompts || panel.canInterrupt)
        controller.dismissVoiceOrb()
        controller.cancelOrbCapture(inline.voiceState.captureToken)
        controller.sendReviewedOrbTranscript(old)
        assertEquals(inline.activeDictationSessionKey, controller.state.value.activeDictationSessionKey)
        assertEquals(inline.voiceState, controller.state.value.voiceState)
        assertEquals(inline.drafts, controller.state.value.drafts)
        assertTrue(controller.state.value.optimisticMessages.isEmpty())
    }

    @Test fun newMicrophoneStartsCannotOverwriteASettlingOrClosedOrbReview() = runTest {
        val controller = SpatialAppController(backgroundScope)
        controller.installLiveTransportsForTest(HubScope("hub", "gen"), Transport(), null, sessions = listOf(first, other))
        val context = android.content.ContextWrapper(null)
        for (capture in listOf(finished.copy(status = VoiceCaptureStatus.Processing), finished)) {
            controller.simulateOrbDictationForTest(capture)
            controller.dismissVoiceOrb()
            val before = controller.state.value.toSpatialOrbPanel()
            assertEquals(0L, controller.startInlineDictation(context, other.key))
            controller.startVoiceListening(context)
            controller.dispatchQuickVoicePrompt(context, "What needs attention?")
            val preserved = controller.state.value
            assertEquals(before, preserved.toSpatialOrbPanel())
            assertEquals(ORB_REVIEW_PENDING_NOTICE, preserved.bannerNotice)
            assertNull(preserved.activeDictationSessionKey)
            assertTrue(preserved.optimisticMessages.isEmpty())
            controller.cancelOrbCapture(before.voice.captureToken)
            assertNull(controller.state.value.bannerNotice)
            assertEquals(OrbPhase.Ready, controller.state.value.toSpatialOrbPanel().phase)
        }
    }

    @Test fun missingTransportKeepsTheOriginalReview() = runTest {
        val controller = SpatialAppController(backgroundScope)
        controller.seedTestStateForTest(ready)
        controller.simulateOrbDictationForTest(finished)
        val review = controller.state.value.toSpatialOrbPanel()
        assertTrue(review.canSend)
        controller.sendReviewedOrbTranscript(review)
        assertEquals(review, controller.state.value.toSpatialOrbPanel())
        assertTrue(controller.state.value.optimisticMessages.isEmpty())
    }

    @Test fun unavailableAndReadOnlyDestinationsRetainWordsWithoutOfferingSendOrDisclosingTextInLogs() {
        val captured = ready.copy(voiceState = finished.copy(captureToken = 7L))
        val unrelated = captured.copy(drafts = mapOf(other.key to "Unrelated draft"))
        assertEquals(captured.toSpatialOrbPanel(), unrelated.toSpatialOrbPanel())
        val offline = WorkspaceMode.Live("https://hub.example.com", "hub", ConnectionState.WaitingForNetwork)
        for (ui in listOf(
            captured.copy(workspaceMode = WorkspaceMode.Unpaired),
            captured.copy(workspaceMode = offline),
            captured.copy(sessions = emptyList()),
            captured.copy(sessions = listOf(first.copy(unlisted = true))),
        )) {
            val panel = ui.toSpatialOrbPanel()
            assertFalse(panel.canSend || panel.canUsePrompts)
            assertTrue(panel.canCancel)
            assertEquals(finished.finalTranscript, panel.voice.activeTranscript)
            assertFalse(panel.voice.toString().contains(finished.finalTranscript))
            assertFalse(panel.toString().contains(finished.finalTranscript))
            assertFalse(panel.toString().contains(first.title))
        }
    }
}
