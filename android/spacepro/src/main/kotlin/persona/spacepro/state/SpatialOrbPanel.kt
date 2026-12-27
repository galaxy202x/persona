package persona.spacepro.state

import persona.core.contracts.AgentState
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ConnectionState
import persona.core.domain.sort.canSend
import persona.core.domain.sort.shareTitle

internal const val ORB_REVIEW_PENDING_NOTICE = "voice_orb_review_pending"

/** Only the standalone microphone may drive the detached orb, including its level meter. */
internal enum class OrbPhase { Ready, Access, Listening, Transcribing, Review, Error, InUse }

internal data class SpatialOrbPanel(
    val capture: VoiceOrbWindowSlice,
    val phase: OrbPhase,
    val hubGeneration: Long,
    val recipient: SessionKey?,
    val title: String?,
    val mainChat: Boolean,
    val connected: Boolean,
    val writable: Boolean,
    val canInterrupt: Boolean,
) {
    val voice: VoiceOrbState get() = capture.voiceState
    val changedChat: Boolean get() = voice.orbRecipient != null && voice.orbRecipient != recipient
    val canSend: Boolean get() = phase == OrbPhase.Review && connected && writable && !changedChat &&
        voice.status == VoiceCaptureStatus.Idle && voice.captureToken > 0 &&
        voice.partialTranscript.isBlank() && voice.finalTranscript.isNotBlank()
    val canUsePrompts: Boolean get() = connected && writable && (phase == OrbPhase.Ready || phase == OrbPhase.Error)
    val canRecord: Boolean get() = phase == OrbPhase.Ready || phase == OrbPhase.Error
    val canStop: Boolean get() = phase == OrbPhase.Listening
    val canCancel: Boolean get() = phase == OrbPhase.Listening || phase == OrbPhase.Transcribing || phase == OrbPhase.Review

    override fun toString(): String = "SpatialOrbPanel(phase=$phase, connected=$connected, writable=$writable)"
}

internal fun SpatialUiState.toSpatialOrbPanel(): SpatialOrbPanel {
    val capture = toVoiceOrbWindowSlice()
    val voice = capture.voiceState
    val phase = when {
        activeDictationSessionKey != null -> OrbPhase.InUse
        voice.permissionRequired || voice.status == VoiceCaptureStatus.PermissionRequired -> OrbPhase.Access
        voice.status == VoiceCaptureStatus.Processing -> OrbPhase.Transcribing
        voice.isListening || voice.status == VoiceCaptureStatus.Listening -> OrbPhase.Listening
        voice.activeTranscript.isNotBlank() -> OrbPhase.Review
        voice.status == VoiceCaptureStatus.Error -> OrbPhase.Error
        else -> OrbPhase.Ready
    }
    val recipient = activeAssistantSession?.takeUnless { phase == OrbPhase.InUse }
    val connected = when (val mode = workspaceMode) {
        WorkspaceMode.Demo -> true
        is WorkspaceMode.Live -> mode.connectionState == ConnectionState.Online
        WorkspaceMode.Unpaired -> false
    }
    return SpatialOrbPanel(
        capture = capture,
        phase = phase,
        hubGeneration = machineTelemetry.hubGeneration,
        recipient = recipient?.key,
        title = recipient?.shareTitle()?.takeIf(String::isNotBlank),
        mainChat = recipient != null && recipient.sessionId == mainAssistantSessionId,
        connected = connected,
        writable = recipient != null && recipient.canSend && !recipient.archived &&
            !SpatialSwarmBoardModel.isReadOnlySwarmStub(recipient),
        canInterrupt = connected && recipient?.foldedState == AgentState.Working &&
            (phase == OrbPhase.Ready || phase == OrbPhase.Error),
    )
}
