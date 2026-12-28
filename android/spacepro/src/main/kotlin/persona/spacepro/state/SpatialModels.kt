package persona.spacepro.state

import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import persona.core.contracts.AgentState
import persona.core.contracts.ImagePayload
import persona.core.contracts.InboxFolder
import persona.core.contracts.InboxSuggestion
import persona.core.contracts.Injected
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.MetricSample
import persona.core.contracts.ProtocolCompatibility
import persona.core.contracts.SecondOpinionResponse
import persona.core.contracts.SecondOpinionStatus
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionReviewStateResponse
import persona.core.contracts.Todo
import persona.core.contracts.TodoDecision
import persona.core.contracts.TodoDecisionBatchResult
import persona.core.contracts.TodoState
import persona.core.contracts.api.AgentWorkspace
import persona.core.contracts.api.TodoHistoryCursor
import persona.core.contracts.api.ComputerOs
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.ExtensionCatalog
import persona.core.contracts.api.ExtensionDependent
import persona.core.contracts.api.ExtensionDetail
import persona.core.contracts.api.ExtensionFailedMember
import persona.core.contracts.api.ExtensionOperation
import persona.core.contracts.api.ExtensionPreview
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.InboxBulkAction
import persona.core.contracts.api.InboxDoneTarget
import persona.core.contracts.api.ItemsErrorKind
import persona.core.contracts.api.KnowledgeDetailResponse
import persona.core.contracts.api.KnowledgeEntry
import persona.core.contracts.api.KnowledgeHit
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.KnowledgeProjectTreeUndo
import persona.core.contracts.api.ProjectLesson
import persona.core.contracts.api.SessionDirectory
import persona.core.contracts.api.SessionFileContent
import persona.core.contracts.api.SessionGitBranch
import persona.core.contracts.api.SessionGitCommit
import persona.core.contracts.api.SessionGitDiff
import persona.core.contracts.api.SessionGitPullRequest
import persona.core.contracts.api.SessionGitStashEntry
import persona.core.contracts.api.SessionGitStatus
import persona.core.contracts.api.SessionGitWriteErrorCode
import persona.core.contracts.api.SubscriptionSummaryLine
import persona.core.contracts.api.UsageDay
import persona.core.contracts.api.UsageHours
import persona.core.contracts.api.UsageProjects
import persona.core.contracts.api.WorktreeCreateRequest
import persona.core.contracts.api.WorktreeCreated
import persona.core.contracts.api.WorktreeDeletionPreview
import persona.core.contracts.api.WorktreeDeletionResult
import persona.core.contracts.api.WorktreePrepare
import persona.core.contracts.api.WorktreeSource
import persona.core.contracts.parseTime
import persona.core.contracts.state
import persona.core.domain.WithdrawnMessages
import persona.spacepro.photo.PendingPhoto
import persona.spacepro.photo.PhotoFailure
import persona.spacepro.photo.PhotoMessage
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.voice.VoiceOrbState as RecognitionState

/** Super Rule 3: Assistant and Agents are the only primary home destinations. */
enum class PrimaryDestination { Assistant, Agents }

enum class SettingsSection { Connection, Language, SpatialHooks, About }

enum class AgentQuickFilter(val shownByDefault: Boolean = false) {
    All(true), NeedsYou(true), Working(true)
}

enum class SubwindowTab { Terminal, Chat, Approvals, Changes }

/** Curated Hub web UI destinations for 1:1 full-parity embedded views. */
enum class HubWebDestination(val routePath: String) {
    Inbox("/inbox"),
    Todos("/todos"),
    Knowledge("/kb"),
    Machines("/machines"),
    Extensions("/settings?tab=extensions"),
    TokenUsage("/overview"),
    // The web fallback already shares this path with Usage. The headset keeps two distinct native pages.
    Overview("/overview"),
    Settings("/settings"),
}

sealed interface SubwindowMode {
    data object None : SubwindowMode
    data class AgentInspector(
        val sessionKey: SessionKey,
        val tab: SubwindowTab = SubwindowTab.Terminal,
        val returnWebDestination: HubWebDestination? = null,
        val returnPrimaryDestination: PrimaryDestination = PrimaryDestination.Assistant,
    ) : SubwindowMode
    data class TerminalPane(
        val paneKey: SessionKey,
        val title: String,
        val hostKind: String? = null,
        val workspaceId: String? = null,
        val tabId: String? = null,
        val paneId: String = paneKey.sessionId.removePrefix(persona.core.contracts.api.TerminalAddress.PREFIX),
        val isHomeSpace: Boolean = false,
    ) : SubwindowMode
    data class NeedsYouReviewer(val interactionId: String? = null) : SubwindowMode
    data object PicoHooks : SubwindowMode
}

sealed interface WorkspaceMode {
    data object Unpaired : WorkspaceMode
    data object Demo : WorkspaceMode
    data class Live(
        val hubAddress: String,
        val hubId: String,
        val connectionState: ConnectionState,
    ) : WorkspaceMode
}

enum class OptimisticStatus {
    Sending, Processing, Held, Kept, Delivered, Failed;

    val inFlight: Boolean get() = this == Sending || this == Processing
    val queued: Boolean get() = this == Held || this == Kept
    // A kept message is now owned by the server. It cannot be resubmitted as a failed draft.
    val acceptedByServer: Boolean get() = this == Kept || this == Delivered
}

data class OptimisticMessage(
    val clientMessageId: String,
    val text: String,
    val status: OptimisticStatus,
    val error: String? = null,
    val photoPaths: List<String> = emptyList(),
    val refusedByServer: Boolean = false,
) {
    override fun toString(): String =
        "OptimisticMessage(status=$status, hasError=${error != null}, photoCount=${photoPaths.size}, clientMessageId=<redacted>, text=<redacted>)"
}

data class RemoteScreenTarget(
    val machineId: String,
    val machineName: String,
    val hubUrl: String? = null,
    val bearerToken: String? = null,
    val hubFingerprint: String? = null,
    val systemTrusted: Boolean = false,
    val demoMode: Boolean = false,
    val viewOnly: Boolean = true,
    val phase: ScreenPhase = ScreenPhase.Unknown,
    val os: ComputerOs? = null,
) {
    override fun toString(): String =
        "RemoteScreenTarget(machineId=$machineId, machineName=$machineName, hubUrl=$hubUrl, demoMode=$demoMode, " +
            "viewOnly=$viewOnly, phase=$phase, os=$os, bearerToken=<redacted>)"
}

/** Authenticated Hub web access for full-parity embedded views; token stays redacted in logs. */
data class HubWebAccess(
    val hubUrl: String,
    val bearerToken: String,
    val hubFingerprint: String? = null,
    val systemTrusted: Boolean = false,
    val loopbackPreferred: Boolean = false,
) {
    override fun toString(): String =
        "HubWebAccess(hubUrl=$hubUrl, systemTrusted=$systemTrusted, loopbackPreferred=$loopbackPreferred, token=<redacted>)"
}

/** Result of cold-start loopback probe against `http://127.0.0.1:18660/api/v1/health`. */
data class LocalHubProbeState(
    val probing: Boolean = false,
    val detected: Boolean = false,
    val endpoint: String = "http://127.0.0.1:18660",
    val hubId: String? = null,
    val hubName: String? = null,
    val version: String? = null,
    val tlsPort: Int? = null,
    val fingerprint: String? = null,
    val lastError: String? = null,
)

enum class VoiceCaptureStatus { Idle, PermissionRequired, Listening, Processing, Error }

/** Which speech-to-text backend is currently transcribing microphone audio (provider-agnostic). */
enum class VoiceEngineSource { None, HubDictation, DeviceRecognizer, MicOnly }

/** Hub dictation capability advertised by `GET /api/v1/assistant` (`docs/protocol/protocol.md` #18439). */
data class HubDictationSettings(
    val mode: String = "auto",
    val ready: Boolean = false,
) {
    val shouldUseHub: Boolean get() = mode == "hub" || (mode == "auto" && ready)
    val allowDeviceFallback: Boolean get() = mode != "hub"
}

/**
 * High-frequency (~30 Hz) microphone amplitude & waveform frame published on a dedicated `StateFlow`
 * so live audio meters never force root recomposition across all 5 spatial windows.
 */
data class VoiceMeterFrame(
    val rms: Float = 0f,
    val bands: List<Float> = EMPTY_BANDS,
    val speechDetected: Boolean = false,
    val aecAttached: Boolean = false,
) {
    companion object {
        val EMPTY_BANDS: List<Float> = List(16) { 0f }
        val Silent = VoiceMeterFrame()
    }
}

/** Canonical Persona appearance preference (`DESIGN_SYSTEM.md` §2.1: System / Light / Dark). */
enum class SpatialAppearance(val prefKey: String) {
    System("system"),
    Light("light"),
    Dark("dark");

    companion object {
        fun fromPrefKey(raw: String?): SpatialAppearance = when (raw?.trim()?.lowercase()) {
            "light", "frost", "solid" -> Light
            "dark", "midnight" -> Dark
            else -> System
        }
    }
}

/**
 * Spatial Micro-OLED reading comfort scale persisted per headset user:
 * - [Compact] (0.92x, floored >= 13 sp metadata / >= 15.5 sp body) for high-density multi-window review.
 * - [Standard] (1.00x) canonical PICO Space Pro baseline (17 sp body / 14 sp meta).
 * - [Comfortable] (1.14x) relaxed arm's-length reading scale.
 */
enum class SpatialTypographyScale(
    val prefKey: String,
    val factor: Float,
) {
    Compact("compact", 0.92f),
    Standard("standard", 1.00f),
    Comfortable("comfortable", 1.14f);

    fun scaleSp(baseSp: Float, minSp: Float = MIN_READABLE_SP): Float =
        (baseSp * factor).coerceAtLeast(minSp)

    companion object {
        const val MIN_READABLE_SP: Float = 13f

        fun fromPrefKey(raw: String?): SpatialTypographyScale = when (raw?.trim()?.lowercase()) {
            "compact", "dense", "small" -> Compact
            "comfortable", "relaxed", "large" -> Comfortable
            else -> Standard
        }
    }
}

/** Discrete voice capture & dictation state (high-frequency RMS updates live in [VoiceMeterFrame]). */
data class VoiceOrbState(
    val status: VoiceCaptureStatus = VoiceCaptureStatus.Idle,
    val isListening: Boolean = false,
    val rmsAmplitude: Float = 0f,
    val waveformBands: List<Float> = VoiceMeterFrame.EMPTY_BANDS,
    val aecAttached: Boolean = false,
    val isSpeechDetected: Boolean = false,
    val speechRecognizerAvailable: Boolean = true,
    val engineSource: VoiceEngineSource = VoiceEngineSource.None,
    val permissionRequired: Boolean = false,
    val partialTranscript: String = "",
    val finalTranscript: String = "",
    val errorMessage: String? = null,
    val inputRouteLabel: String = "",
    val captureToken: Long = 0L,
    val stateSeq: Long = 0L,
    /** The standalone orb keeps the conversation selected when its microphone opened, even across window recreation. */
    val orbRecipient: SessionKey? = null,
) {
    override fun toString(): String = "VoiceOrbState(status=$status, isListening=$isListening, engineSource=$engineSource)"

    val activeTranscript: String
        get() = listOf(finalTranscript.trim(), partialTranscript.trim())
            .filter(String::isNotEmpty)
            .joinToString(" ")
}

private fun VoiceOrbState.recognitionState(): RecognitionState = when {
    status == VoiceCaptureStatus.PermissionRequired -> RecognitionState.Unavailable(RecognitionState.Reason.Permission)
    !speechRecognizerAvailable && engineSource != VoiceEngineSource.HubDictation -> RecognitionState.Unavailable(RecognitionState.Reason.Recognizer)
    status == VoiceCaptureStatus.Error -> RecognitionState.Error(android.speech.SpeechRecognizer.ERROR_CLIENT)
    isListening -> RecognitionState.Listening(activeTranscript)
    status == VoiceCaptureStatus.Processing -> RecognitionState.Dispatching(activeTranscript)
    else -> RecognitionState.Idle
}

internal fun SpatialUiState.withVoiceCapture(capture: VoiceOrbState): SpatialUiState = copy(
    voiceState = capture,
    voiceOrb = capture.recognitionState(),
    voiceListening = capture.isListening,
    bannerNotice = bannerNotice?.takeUnless {
        it == ORB_REVIEW_PENDING_NOTICE && (capture.captureToken != voiceState.captureToken ||
            (capture.status != VoiceCaptureStatus.Processing && capture.activeTranscript.isBlank()))
    },
)

/** One mute option advertised by an Inbox item (`mutes[]`: `repo`, `chat`, or `sender`). */
data class SpatialInboxMuteOption(
    val tag: String,
    val value: String,
    val name: String,
) {
    val shortName: String get() = if (tag == "repo") name.substringAfterLast('/') else name
}

/** One active Inbox mute entry returned by `GET /api/v1/inbox/mutes`. */
data class SpatialInboxMuteEntry(
    val id: String,
    val source: String,
    val sourceName: String? = null,
    val tag: String,
    val value: String,
    val name: String,
    val createdAt: String? = null,
    val manager: String? = null,
)

data class InboxItemSummary(
    val id: String,
    val title: String,
    val preview: String,
    val source: String,
    val sender: String? = null,
    val updatedAt: String? = null,
    val unread: Boolean = false,
    val done: Boolean = false,
    val manager: String? = null,
    val now: String? = null,
    val doneBy: String? = null,
    val threadState: String? = null,
    val linkedStatusLine: String? = null,
    val linkedLeaderName: String? = null,
    val linkedProgressState: String? = null,
    val feedId: String? = null,
    val hubId: String = id,
    val mailReplyTarget: persona.core.contracts.api.MailReplyTarget? = null,
    val version: String? = null,
    val folder: String? = null,
    val folderBy: String? = null,
    val suggestion: InboxSuggestion? = null,
    val muteOptions: List<SpatialInboxMuteOption> = emptyList(),
)

data class InboxThreadMessage(
    val id: String,
    val sender: String,
    val text: String,
    val ts: String? = null,
)

data class SpatialInboxThreadState(
    val messages: List<InboxThreadMessage> = emptyList(),
    val loading: Boolean = false,
    val replying: Boolean = false,
    val loadError: String? = null,
    val replyError: String? = null,
    val failedReplyText: String? = null,
    val mailReplyTarget: persona.core.contracts.api.MailReplyTarget? = null,
) {
    val error: String? get() = replyError ?: loadError
}

data class SpatialSecondOpinionState(
    val status: SecondOpinionStatus? = null,
    val loading: Boolean = false,
    val requesting: Boolean = false,
    val response: SecondOpinionResponse? = null,
    val error: String? = null,
)

data class SpatialSavedPromptsState(
    val prompts: List<persona.core.contracts.api.SavedPrompt> = emptyList(),
    val activeManager: String? = null,
    val supported: Boolean = true,
    val loading: Boolean = false,
    val saving: Boolean = false,
    val mutatingId: String? = null,
    val error: String? = null,
    val saveError: String? = null,
    val saveSuccessSeq: Long = 0L,
) {
    val isMutating: Boolean get() = saving || mutatingId != null
}

/** Wave 14 state for native Agent session lifecycle ops (Pin/Mute, Rename, Fork, Archive/Restore, Close, Delete). */
data class SpatialAgentLifecycleState(
    val pins: persona.core.contracts.api.AgentOperationPreferences = persona.core.contracts.api.AgentOperationPreferences(),
    val mutes: persona.core.contracts.api.AgentOperationPreferences = persona.core.contracts.api.AgentOperationPreferences(),
    val prefsLoaded: Boolean = false,
    val prefsLoading: Boolean = false,
    val archivesSupported: Boolean = false,
    val archivedSessions: List<Session> = emptyList(),
    val archivesLoaded: Boolean = false,
    val archivesLoading: Boolean = false,
    val archivesError: String? = null,
    val busySessionKeys: Set<SessionKey> = emptySet(),
    val uncertainOperations: Set<String> = emptySet(),
    val pendingRenames: Map<SessionKey, String> = emptyMap(),
    val pendingRemovals: Set<SessionKey> = emptySet(),
    val errorsBySession: Map<SessionKey, String> = emptyMap(),
    val successSeqBySession: Map<SessionKey, Long> = emptyMap(),
) {
    fun isPinned(session: Session): Boolean = SpatialAgentLifecycleModel.isPinned(session, pins)
    fun isMuted(session: Session): Boolean = SpatialAgentLifecycleModel.isMuted(session, mutes)
    fun isBusy(key: SessionKey): Boolean = key in busySessionKeys
    fun isUncertain(kind: String, key: SessionKey): Boolean =
        SpatialAgentLifecycleModel.operationKey(kind, key) in uncertainOperations
    fun errorFor(key: SessionKey?): String? = if (key == null) null else errorsBySession[key]
    fun successSeqFor(key: SessionKey?): Long = if (key == null) 0L else successSeqBySession[key] ?: 0L
    fun effectiveSession(session: Session): Session =
        pendingRenames[session.key]?.let { renamed -> session.copy(title = renamed) } ?: session
}

data class DirectionSummary(
    val id: String,
    val name: String,
    val secretary: Boolean = false,
    val running: Boolean = false,
    val needsYouCount: Int = 0,
    val workingCount: Int = 0,
    val totalTasks: Int = 0,
)

data class TokenUsageSummary(
    val todayTokens: Long = 0L,
    val last7DaysTokens: Long = 0L,
    val last30DaysTokens: Long = 0L,
    val todayRequests: Int = 0,
    val recentDays: List<UsageDay> = emptyList(),
    val activeWindowsCount: Int = 0,
    val hourlyUsage: UsageHours? = null,
    val projectUsage: UsageProjects? = null,
) {
    /** A missing local day is different from a measured zero, even if an older sample is available. */
    internal fun sampleOn(day: java.time.LocalDate = java.time.LocalDate.now()): UsageDay? {
        val date = day.toString()
        return recentDays.lastOrNull { it.date == date }
    }
}

data class HubParitySnapshot(
    val inboxItems: List<InboxItemSummary> = emptyList(),
    val todos: List<Todo> = emptyList(),
    val todoClosedCursors: List<TodoHistoryCursor> = emptyList(),
    val directions: List<DirectionSummary> = emptyList(),
    val tokenUsage: TokenUsageSummary = TokenUsageSummary(),
    val extensions: List<HubExtension> = emptyList(),
    // R30-P1-1: Default false until a live listing (or Demo seed) explicitly establishes installed-extension authority.
    val extensionsAuthoritative: Boolean = false,
    val extensionsCanInstall: Boolean = false,
    val extensionsMarketsEnabled: Boolean = false,
    val subscriptions: List<SubscriptionSummaryLine> = emptyList(),
    val subscriptionsOwner: String? = null,
    val subscriptionsByManager: Map<String, List<SubscriptionSummaryLine>> = emptyMap(),
    val machineLoads: Map<String, MetricSample> = emptyMap(),
    val machineMetrics: Map<String, persona.core.contracts.MachineMetrics> = emptyMap(),
    val loading: Boolean = false,
    val overviewData: OverviewData = OverviewData.Awaiting,
) {
    val openInboxCount: Int by lazy(LazyThreadSafetyMode.PUBLICATION) { inboxItems.count { !it.done } }
    val openTodosCount: Int by lazy(LazyThreadSafetyMode.PUBLICATION) { todos.count { it.doneAt.isNullOrBlank() } }
    val enabledExtensionsCount: Int by lazy(LazyThreadSafetyMode.PUBLICATION) {
        extensions.count { it.enabled == true || (it.enabled == null && it.status == "running") }
    }
}

data class AgentWorktreeGroup(
    val worktreeLabel: String,
    val cwd: String,
    val sessions: List<Session>,
)

data class AgentRepoGroup(
    val repoLabel: String,
    val worktrees: List<AgentWorktreeGroup>,
)

data class MachineAgentTree(
    val machineId: String,
    val machineName: String,
    val online: Boolean,
    val repos: List<AgentRepoGroup>,
    val totalSessions: Int,
    val needsYouCount: Int,
    val workingCount: Int,
)

/** Server-reported terminal input control state (`TerminalControlEvent.state`). */
enum class SpatialTerminalControlState {
    Unknown,
    Starting,
    Active,
    Fitted,
    Busy,
    TakenOver,
    Unsupported,
}

data class TerminalSnapshot(
    val cols: Int = TerminalGeometry.DEFAULT_COLS,
    val rows: Int = TerminalGeometry.DEFAULT_ROWS,
    val lines: List<String> = emptyList(),
    val isLive: Boolean = false,
    val styledLines: List<TerminalStyledLine> = emptyList(),
    val scrollbackCount: Int = 0,
    val droppedScrollbackCount: Int = 0,
    val cursorRow: Int? = null,
    val cursorCol: Int? = null,
    val controlState: SpatialTerminalControlState = SpatialTerminalControlState.Unknown,
    val controlError: String? = null,
    // P2-03(R25): Unwrapped logical lines for clipboard export so visual wrapping never splits URL credentials.
    val copyLines: List<String>? = null,
)

sealed interface PairingStatus {
    data object Idle : PairingStatus
    data class Connecting(val stageLabel: String) : PairingStatus
    data class Failed(val message: String) : PairingStatus
}

data class HighlightedMessageTarget(
    val sessionKey: SessionKey,
    val itemId: String,
    val sourceFingerprint: String? = null,
) {
    fun matches(row: TranscriptRow.MessageRow): Boolean =
        row.itemId == itemId && (sourceFingerprint == null || row.sourceFingerprint == sourceFingerprint)
}

data class SpatialStarredMessagesState(
    val activeManager: String? = null,
    val supported: Boolean = false,
    val canWrite: Boolean = false,
    val count: Int = 0,
    val refs: Map<persona.core.contracts.api.StarredSource, String> = emptyMap(),
    val snapshots: List<persona.core.contracts.api.StarredSnapshot> = emptyList(),
    val pendingSources: Set<persona.core.contracts.api.StarredSource> = emptySet(),
    val loadingIndex: Boolean = false,
    val loadingList: Boolean = false,
    val error: String? = null,
    val mutationError: String? = null,
) {
    fun isStarred(source: persona.core.contracts.api.StarredSource): Boolean = source in refs
    fun isPending(source: persona.core.contracts.api.StarredSource): Boolean = source in pendingSources
    val displayError: String? get() = mutationError ?: error
}

/** Transcript projection enforcing Super Rule 2 (collapsed tool steps). */
sealed interface TranscriptRow {
    val stableId: String

    data class MessageRow(
        override val stableId: String,
        val isUser: Boolean,
        val text: String,
        val timestamp: String? = null,
        val optimisticStatus: OptimisticStatus? = null,
        val imageCount: Int = 0,
        val imageItemIds: List<String> = emptyList(),
        val inlineImagePayloads: Map<String, ImagePayload> = emptyMap(),
        val itemId: String? = null,
        val itemRole: String? = null,
        val senderName: String? = null,
        val sourceFingerprint: String? = null,
        val fullSize: Int? = null,
        val starEligible: Boolean = false,
        val deliveryUnconfirmed: Boolean = false,
    ) : TranscriptRow

    /** Only the display line can reach the timeline, search and inspector, never the model input. */
    data class SupervisionRow(override val stableId: String, val line: String) : TranscriptRow

    data class ToolGroupRow(
        override val stableId: String,
        val steps: List<ToolStepSummary>,
    ) : TranscriptRow {
        // The hub's item count already includes calls, results and thoughts. Never allocate a row per count.
        val stepCount: Int = steps.sumOf { (it.record?.fold?.items ?: 1).coerceAtLeast(1).toLong() }
            .coerceAtMost(Int.MAX_VALUE.toLong()).toInt()
    }
}

data class ToolStepSummary(
    val id: String,
    val name: String,
    val detail: String,
    val isError: Boolean = false,
    val record: Item? = null,
) {
    override fun toString(): String = "ToolStepSummary(isError=$isError, record=<redacted>)"
}

/** Per-session `/items` tail-load, older-history paging, and full-item expansion state (#22336, Wave 37). */
data class SessionItemsLoadState(
    val anchored: Boolean = false,
    val partial: Boolean = false,
    val errorKind: ItemsErrorKind? = null,
    val errorMessage: String? = null,
    val retrying: Boolean = false,
    val autoRetryPending: Boolean = false,
    val hasOlder: Boolean = false,
    val oldestSeq: Int? = null,
    val historyToken: String? = null,
    val loadingOlder: Boolean = false,
    val olderError: String? = null,
    val expandingItemIds: Set<String> = emptySet(),
    val itemExpandErrorsById: Map<String, String> = emptyMap(),
)

/** Per-session state for explicit independent session reviews in SpacePro. */
data class SpatialSessionReviewState(
    val status: SessionReviewStateResponse? = null,
    val loading: Boolean = false,
    val starting: Boolean = false,
    val error: String? = null,
    val pickerOpen: Boolean = false,
)

/** Structured outcome notices for Wave 32 Writable Knowledge Workbench & Project Lessons. */
enum class SpatialKnowledgeNoticeKind {
    EntrySaved,
    MilestoneSaved,
    MilestoneRemoved,
    TreeUndone,
    LinkRemoved,
    LinkRestored,
    LessonUpdated,
    LessonDeleted,
    LessonConflict,
    TopicsCurationUpdated,
    InvalidTargetDate,
    LessonTooLong,
}

data class SpatialKnowledgeFeedback(
    val noticeKind: SpatialKnowledgeNoticeKind? = null,
    val detail: String? = null,
    val isError: Boolean = false,
)

data class SpatialKnowledgeTreeUndo(
    val entryKey: String,
    val undo: KnowledgeProjectTreeUndo,
)

/** Preserved unsaved lesson draft when a 409 `lesson_changed` conflict supersedes the edited lesson ID. */
data class SpatialKnowledgeLessonConflictDraft(
    val entryKey: String,
    val lessonId: String,
    val text: String,
)

data class SpatialKnowledgeState(
    val selectedKind: KnowledgeKind = KnowledgeKind.Projects,
    val selectedTag: String? = null,
    val availableTags: List<String> = emptyList(),
    val entries: List<KnowledgeEntry> = emptyList(),
    val searchQuery: String = "",
    val searchHits: List<KnowledgeHit> = emptyList(),
    val searching: Boolean = false,
    val searchError: String? = null,
    val selectedEntryKey: String? = null,
    val selectedEntryQuery: String? = null,
    val selectedDetail: KnowledgeDetailResponse? = null,
    val detailLoading: Boolean = false,
    val savingEntry: Boolean = false,
    val entrySaveEpoch: Long = 0L,
    val milestoneSaveEpoch: Long = 0L,
    val pendingTreeUndo: SpatialKnowledgeTreeUndo? = null,
    val mutatingLinkKeys: Set<String> = emptySet(),
    val lessonsSupported: Boolean = true,
    val lessonsLoaded: Boolean = false,
    val lessonsLoading: Boolean = false,
    val lessonsEnabled: Boolean = false,
    val lessons: List<ProjectLesson> = emptyList(),
    val lessonsError: String? = null,
    val mutatingLessonIds: Set<String> = emptySet(),
    val lessonSaveEpoch: Long = 0L,
    val lessonConflictDraft: SpatialKnowledgeLessonConflictDraft? = null,
    val topicsCurationSupported: Boolean = true,
    val topicsCurationLoaded: Boolean = false,
    val topicsCurationEnabled: Boolean? = null,
    val togglingTopicsCuration: Boolean = false,
    val feedback: SpatialKnowledgeFeedback? = null,
    val loading: Boolean = false,
    val error: String? = null,
)

/** Structured outcome notices for Wave 33 Native Extensions Manager. */
enum class SpatialExtensionNoticeKind {
    Enabled,
    Disabled,
    CascadeDisabled,
    AutoUpgradeSaved,
    GlobalAutoUpgradeSaved,
    ContributionSaved,
    ConfigSaved,
    ConfigConflict,
    ReadOnly,
    SecretSaved,
    SecretCleared,
    HandoffRuleRemoved,
    Unsupported,
}

data class SpatialExtensionFeedback(
    val noticeKind: SpatialExtensionNoticeKind? = null,
    val detail: String? = null,
    val isError: Boolean = false,
)

/** Inline 2-step confirmation prompt for disabling an extension with enabled dependents or pack members. */
data class SpatialExtensionCascadePrompt(
    val extensionId: String,
    val extensionName: String,
    val dependents: List<ExtensionDependent>,
    val isPack: Boolean = false,
    val promptToken: Long = 0L,
    val packMembersFollow: Boolean = false,
    val packMemberIds: Set<String> = emptySet(),
    val baselineOwnerExtensionIds: Set<String> = emptySet(),
)

/** Preserved extension configuration conflict state after `409 settings_moved` or dirty refresh divergence. */
data class SpatialExtensionConfigConflict(
    val extensionId: String,
    val latestRevision: String? = null,
    val latestConfig: JsonObject? = null,
    val latestLoaded: Boolean = false,
    val immediatePath: List<String>? = null,
    val immediateValue: JsonElement? = null,
)

/** State for Wave 33 Native Extensions Manager (detail inspection, lifecycle, schema config, write-only secrets, contributions, schedules, handoff rules). */
data class SpatialExtensionsState(
    val selectedExtensionId: String? = null,
    val selectedExtensionManager: String? = null,
    val selectedDetail: ExtensionDetail? = null,
    val detailLoading: Boolean = false,
    val detailError: String? = null,
    val draftConfig: JsonObject = JsonObject(emptyMap()),
    /** R59-P2-5: Effective acknowledged saved config when a pre-reconnect save succeeded before detail reload finished. */
    val acknowledgedSavedConfig: JsonObject? = null,
    val numberInputs: Map<String, String> = emptyMap(),
    val numberErrors: Map<String, String> = emptyMap(),
    val fieldErrors: Map<String, String> = emptyMap(),
    val configConflict: SpatialExtensionConfigConflict? = null,
    val pendingCascade: SpatialExtensionCascadePrompt? = null,
    val globalAutoUpgradesSupported: Boolean = true,
    val globalAutoUpgradesLoaded: Boolean = false,
    val globalAutoUpgrades: Boolean? = null,
    val globalAutoUpgradesOwner: String? = null,
    val globalAutoUpgradesOwnerEpoch: Long = 0L,
    val globalAutoUpgradesLegacyAllowed: Boolean = false,
    val togglingGlobalAutoUpgrades: Boolean = false,
    val mutatingExtension: Boolean = false,
    val savingConfig: Boolean = false,
    val mutatingContributionKeys: Set<String> = emptySet(),
    val mutatingSecretNames: Set<String> = emptySet(),
    val removingHandoffIds: Set<String> = emptySet(),
    val secretSaveEpoch: Long = 0L,
    val configSaveEpoch: Long = 0L,
    val renamedAliases: Map<Pair<String?, String>, String> = emptyMap(),
    val feedback: SpatialExtensionFeedback? = null,
)

/** Top-level tab inside the Extensions workbench (Wave 34). */
enum class SpatialExtensionsTab { Installed, Market }

/** Structured outcome notices for Wave 34 Native Extension Markets, Catalog Discovery & Uninstall. */
enum class SpatialMarketNoticeKind {
    MarketAdded,
    MarketRemoved,
    MarketRefreshed,
    MarketTokenSaved,
    MarketTokenCleared,
    Installed,
    Upgraded,
    Uninstalled,
    PreviewExpired,
    OperationCanceled,
    OperationRetried,
    Unsupported,
    OwnerUnresolved,
    CatalogOwnerChanged,
    TargetExtensionNotInstalled,
    UninstallHasDependents,
}

data class SpatialMarketFeedback(
    val noticeKind: SpatialMarketNoticeKind? = null,
    val detail: String? = null,
    val isError: Boolean = false,
)

/** 2-step confirmation state for uninstalling a market-installed extension or pack. */
data class SpatialUninstallPrompt(
    val extensionId: String,
    val extensionName: String,
    val targetOwner: String? = null,
    val legacyOwnerAllowed: Boolean = false,
    val fromMarketCatalog: Boolean = false,
    val openedFromDetail: Boolean = false,
    val isPack: Boolean = false,
    val resolvingPack: Boolean = false,
    val keepData: Boolean = true,
    val includeMembers: Boolean = false,
    val cascadeDependents: List<ExtensionDependent> = emptyList(),
    val awaitingCascade: Boolean = false,
    val catalogDestinationId: String? = null,
    val knownDestinationIds: Set<String> = emptySet(),
    val declaredPackMemberIds: Set<String> = emptySet(),
    val installedPackMemberIds: Set<String> = emptySet(),
    val baselineOwnerInstalledIds: Set<String> = emptySet(),
    val initialCanonicalId: String = extensionId,
    val probedCanonicalId: String? = null,
    val probedCanonicalObsSeq: Long = 0L,
    val promptToken: Long = 0L,
)

/** Consent binding captured at render time for confirming a Market install/upgrade preview (R59-P1-3). */
data class SpatialPreviewConsent(
    val consentToken: Long,
    val previewId: String,
    val operationId: String? = null,
    val extensionId: String,
    val targetOwner: String? = null,
    val upgradeOf: String? = null,
)

/** Structured report for `409 partial_uninstall` when some pack members could not be removed. */
data class SpatialPartialUninstallReport(
    val extensionName: String,
    val removed: List<String>,
    val failed: List<ExtensionFailedMember>,
    val remaining: List<String>,
)

/** Post-uninstall cleanup warnings left for the user (operation succeeded). */
data class SpatialRemovalWarningsNotice(
    val extensionName: String,
    val warnings: List<String>,
)

/** State for Wave 34 Native Extension Markets, Catalog Discovery, Consent Preview, Stepped Operations & Uninstall. */
data class SpatialExtensionMarketsState(
    val activeTab: SpatialExtensionsTab = SpatialExtensionsTab.Installed,
    val catalog: ExtensionCatalog? = null,
    val catalogOwner: String? = null,
    val catalogLegacyAllowed: Boolean = false,
    val catalogLoading: Boolean = false,
    val catalogError: String? = null,
    val searchQuery: String = "",
    val selectedMarketId: String? = null,
    val marketsRegistryOpen: Boolean = false,
    val marketActionBusy: Boolean = false,
    val marketAddEpoch: Long = 0L,
    val marketTokenEpoch: Long = 0L,
    val marketOwnerEpoch: Long = 0L,
    val previewTargetMarket: String? = null,
    val previewTargetId: String? = null,
    val previewUpgradeOf: String? = null,
    val previewTargetOwner: String? = null,
    val previewLegacyAllowed: Boolean = false,
    val previewing: Boolean = false,
    val activePreview: ExtensionPreview? = null,
    val previewConsentToken: Long = 0L,
    val committingPreview: Boolean = false,
    val cancelingOperation: Boolean = false,
    val activeOperation: ExtensionOperation? = null,
    val activeOperationOwner: String? = null,
    val uninstallPrompt: SpatialUninstallPrompt? = null,
    val uninstalling: Boolean = false,
    val partialUninstall: SpatialPartialUninstallReport? = null,
    val removalWarnings: SpatialRemovalWarningsNotice? = null,
    val feedback: SpatialMarketFeedback? = null,
) {
    /** Canonical render-time consent binding for [activePreview] (R59-P1-3 / R60-P1-3). */
    val activePreviewConsent: SpatialPreviewConsent?
        get() {
            val preview = activePreview ?: return null
            if (previewConsentToken <= 0L) return null
            val activeOp = activeOperation
            if (activeOp != null) {
                if (activeOp.state != ExtensionOperation.NeedsConsent) return null
                val opPreviewId = activeOp.previewId?.trim()?.takeIf(String::isNotEmpty)
                val nestedPreviewId = activeOp.preview?.previewId?.trim()?.takeIf(String::isNotEmpty)
                val renderedPreviewId = preview.previewId.trim()
                if (opPreviewId != null && renderedPreviewId != opPreviewId) {
                    return null
                }
                if (opPreviewId != null && activeOp.preview != null && nestedPreviewId != opPreviewId) {
                    return null
                }
                if (activeOp.preview != null && nestedPreviewId != renderedPreviewId) {
                    return null
                }
            }
            val owner = SpatialAssistantGovernanceModel.normalizeManager(
                activeOperationOwner ?: activeOp?.manager ?: previewTargetOwner,
            )
            val extId = preview.manifest?.id?.trim()?.takeIf(String::isNotEmpty)
                ?: previewTargetId?.trim().orEmpty()
            val upgOf = previewUpgradeOf?.trim()?.takeIf(String::isNotEmpty)
                ?: if (preview.upgrade) preview.manifest?.id?.trim()?.takeIf(String::isNotEmpty) else null
            return SpatialPreviewConsent(
                consentToken = previewConsentToken,
                previewId = preview.previewId,
                operationId = activeOp?.id?.trim()?.takeIf(String::isNotEmpty),
                extensionId = extId,
                targetOwner = owner,
                upgradeOf = upgOf,
            )
        }
}

/** Structured outcome notices for Wave 35 Deep Todos Workbench. */
enum class SpatialTodoNoticeKind {
    Saved,
    PriorityUpdated,
    DueUpdated,
    DueCleared,
    SeenUpdated,
    Deleted,
    HistoryLoaded,
    HistoryUpToDate,
    DecisionRecorded,
    BatchSubmitted,
    BatchPartial,
    WatchChecked,
    WatchStopped,
    Unsupported,
}

data class SpatialTodoFeedback(
    val noticeKind: SpatialTodoNoticeKind? = null,
    val detail: String? = null,
    val count: Int = 0,
    val failedCount: Int = 0,
    val isError: Boolean = false,
)

/** Per-to-do decision log state (`GET /api/v1/todos/{id}/decisions?all=1`). */
data class SpatialTodoDecisionsEntry(
    val loading: Boolean = false,
    val loaded: Boolean = false,
    val supported: Boolean = true,
    val items: List<TodoDecision> = emptyList(),
    val error: String? = null,
    val adding: Boolean = false,
    val saveEpoch: Long = 0L,
)

/** Staged explicit option or custom reply for one round in the Batch Pending Decisions queue. */
data class SpatialBatchDecisionDraft(
    val option: String? = null,
    val reply: String? = null,
) {
    val isReady: Boolean get() = !option.isNullOrBlank() || !reply.isNullOrBlank()
}

/** Client-side paging progress anchored to the server's start cursor so window shifts reset cleanly. */
data class SpatialHistoryCursorProgress(
    val serverAnchorCursor: String,
    val nextCursor: TodoHistoryCursor?,
)

/** Per-to-do on-demand detail read state so narrow Core task summaries never overwrite unknown notes. */
data class SpatialTodoDetailEntry(
    val loading: Boolean = false,
    val loadedRevision: String? = null,
    val error: String? = null,
)

/** State for Wave 35 Deep Todos Workbench (edit, priority, due, seen, delete, Done history, decisions, batch queue & watch controls). */
data class SpatialTodosWorkbenchState(
    val mutatingTodoIds: Set<String> = emptySet(),
    val editSaveEpoch: Long = 0L,
    val editSaveEpochsByTodoId: Map<String, Long> = emptyMap(),
    val detailNeededTodoIds: Set<String> = emptySet(),
    val detailByTodoId: Map<String, SpatialTodoDetailEntry> = emptyMap(),
    val historyTodos: List<Todo> = emptyList(),
    /** Client-side paging progress per manager key (`""` for default manager), bound to the server start cursor. */
    val historyCursorProgress: Map<String, SpatialHistoryCursorProgress> = emptyMap(),
    val historyLoading: Boolean = false,
    val historyError: String? = null,
    val decisionsByTodoId: Map<String, SpatialTodoDecisionsEntry> = emptyMap(),
    val batchQueueOpen: Boolean = false,
    val batchDraftsByRoundKey: Map<String, SpatialBatchDecisionDraft> = emptyMap(),
    val submittingBatch: Boolean = false,
    val batchResultsByRoundKey: Map<String, TodoDecisionBatchResult> = emptyMap(),
    val feedback: SpatialTodoFeedback? = null,
)

/** Structured outcome notices for Wave 36 Deep Inbox Workbench. */
enum class SpatialInboxNoticeKind {
    Collected,
    DraftReady,
    SuggestionConfirmed,
    SuggestionRejected,
    SuggestionInstructed,
    SuggestionStale,
    BulkDone,
    BulkDismissed,
    BulkUndone,
    FolderMoved,
    Muted,
    Unmuted,
    TaskCreated,
    PersonalTodoCreated,
    PersonalTodoSkipped,
    HandedOff,
    Unsupported,
}

/** Undo payload retained after a bulk Done or Dismiss operation (`InboxBulkAction.Reopen`). */
data class SpatialInboxUndoToken(
    val action: InboxBulkAction,
    val targets: List<InboxDoneTarget>,
    val appIds: Set<String>,
    val appIdByTargetKey: Map<String, String> = emptyMap(),
)

data class SpatialInboxFeedback(
    val noticeKind: SpatialInboxNoticeKind? = null,
    val detail: String? = null,
    val count: Int = 0,
    val skippedCount: Int = 0,
    val isError: Boolean = false,
)

/** Per-item AI draft generation state (`POST /api/v1/inbox/{id}/draft`). */
data class SpatialInboxItemDraftState(
    val drafting: Boolean = false,
    val generatedDraft: String? = null,
    val draftEpoch: Long = 0L,
    val error: String? = null,
)

/** State for Wave 36 Deep Inbox Workbench (collect, drafts, suggestions, folders, mutes, bulk undo, task/todo creation & handoff). */
data class SpatialInboxWorkbenchState(
    val collecting: Boolean = false,
    val folderFilter: String = "",
    val foldersEnabled: Boolean = false,
    val folders: List<InboxFolder> = emptyList(),
    val foldersLoading: Boolean = false,
    val foldersSupported: Boolean = true,
    val mutesPanelOpen: Boolean = false,
    val mutes: List<SpatialInboxMuteEntry> = emptyList(),
    val mutesLoading: Boolean = false,
    val mutesError: String? = null,
    val mutesSupported: Boolean = true,
    val bulkRunning: Boolean = false,
    /** Durable bulk-undo payload surviving failed/partial Undo retries and unrelated draft completions. */
    val pendingBulkUndo: SpatialInboxUndoToken? = null,
    val actingItemIds: Set<String> = emptySet(),
    val draftsByItemId: Map<String, SpatialInboxItemDraftState> = emptyMap(),
    val personalTodoSections: List<String> = emptyList(),
    val personalTodoSectionsLoaded: Boolean = false,
    val personalTodoSectionsByManager: Map<String, List<String>> = emptyMap(),
    val personalTodoSectionsLoadedManagers: Set<String> = emptySet(),
    val personalTodoSectionsErrorsByManager: Map<String, String> = emptyMap(),
    val actionEpoch: Long = 0L,
    val feedback: SpatialInboxFeedback? = null,
) {
    /** Returns cached personal-to-do sections strictly scoped to [manager] (blank/null/`assistant` for default manager). */
    fun personalTodoSectionsFor(manager: String?): List<String> {
        val key = normalizedManagerKey(manager)
        personalTodoSectionsByManager[key]?.let { return it }
        return if (key.isEmpty()) personalTodoSections else emptyList()
    }

    /** Returns the redacted personal-to-do sections fetch error strictly scoped to [manager], if any. */
    fun personalTodoSectionsErrorFor(manager: String?): String? =
        personalTodoSectionsErrorsByManager[normalizedManagerKey(manager)]

    private fun normalizedManagerKey(manager: String?): String =
        manager?.trim()
            ?.takeIf { it.isNotEmpty() && it != persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER }
            .orEmpty()
}

enum class SpatialSessionFilesTab { Changes, Browse, Transcript }

enum class SpatialGitWriteNoticeKind {
    Committed,
    Pulled,
    PullUpToDate,
    Pushed,
    SwitchedBranch,
    CreatedBranch,
    Stashed,
    AppliedStash,
    PoppedStash,
    DroppedStash,
    CreatedPullRequest,
    MergedPullRequest,
    AutoMergeEnabled,
    AutoMergeDisabled,
}

data class SpatialGitWriteFeedback(
    val noticeKind: SpatialGitWriteNoticeKind? = null,
    val detail: String? = null,
    val errorCode: SessionGitWriteErrorCode? = null,
    val errorRaw: String? = null,
    val conflictFiles: List<String> = emptyList(),
    val readOnly403: Boolean = false,
    val hubUnsupported: Boolean = false,
)

data class SpatialSessionFilesState(
    val activeTab: SpatialSessionFilesTab = SpatialSessionFilesTab.Changes,
    val status: SessionGitStatus? = null,
    val commits: List<SessionGitCommit> = emptyList(),
    val selectedDiffPath: String? = null,
    val selectedDiffStaged: Boolean = false,
    val selectedDiff: SessionGitDiff? = null,
    val loading: Boolean = false,
    val diffLoading: Boolean = false,
    val error: String? = null,
    val browseRootPath: String? = null,
    val browsePath: String? = null,
    val directory: SessionDirectory? = null,
    val dirLoading: Boolean = false,
    val dirError: String? = null,
    val browseUnavailable: Boolean = false,
    val findQuery: String = "",
    val findRootPath: String? = null,
    val findResults: List<String> = emptyList(),
    val findLoading: Boolean = false,
    val findTruncated: Boolean = false,
    val findFallbackLocalOnly: Boolean = false,
    val findError: String? = null,
    val previewPath: String? = null,
    val previewContent: SessionFileContent? = null,
    val previewLoading: Boolean = false,
    val previewError: String? = null,
    val previewTooLarge: Boolean = false,
    val previewBinary: Boolean = false,
    val gitWriteSupported: Boolean = false,
    val gitWriteBusy: Boolean = false,
    val gitWriteFeedback: SpatialGitWriteFeedback? = null,
    val gitBranches: List<SessionGitBranch> = emptyList(),
    val gitDefaultBranch: String? = null,
    val gitBranchesLoading: Boolean = false,
    val gitBranchesLoaded: Boolean = false,
    val gitStashes: List<SessionGitStashEntry> = emptyList(),
    val gitStashesLoading: Boolean = false,
    val gitStashesLoaded: Boolean = false,
    val gitPullRequest: SessionGitPullRequest? = null,
    val gitPullRequestLoading: Boolean = false,
    val gitPullRequestLoaded: Boolean = false,
    val gitPullRequestError: SpatialGitWriteFeedback? = null,
)

/** Whether this headset holds full-device worktree mutation access on a given computer. */
enum class SpatialWorktreeAccess {
    Checking,
    Full,
    ReadOnly,
}

/** Structured outcome notices for Wave 31 native Worktree Manager actions. */
enum class SpatialWorktreeNoticeKind {
    Created,
    Renamed,
    Removed,
    PresetSaved,
}

data class SpatialWorktreeFeedback(
    val noticeKind: SpatialWorktreeNoticeKind? = null,
    val detail: String? = null,
    val isError: Boolean = false,
)

/** Stable identity of a single engine worktree on a computer (folders and labels are never identities). */
data class SpatialWorktreeTarget(
    val machineId: String,
    val workspaceId: String,
    val kind: String,
    val cwd: String,
    val label: String,
) {
    val key: String get() = "$machineId\u0000$kind\u0000$workspaceId\u0000$cwd"
}

enum class SpatialWorktreeCreatePhase {
    Preparing,
    Ready,
    PrepareFailed,
    Sending,
    Pending,
    Unknown,
    Refused,
    Created,
}

data class SpatialWorktreeDraft(
    val name: String = "",
    val branch: String = "",
    val path: String = "",
    val pathEdited: Boolean = false,
    val automaticName: Boolean = false,
    val note: String = "",
    val baseRef: String = "",
    val presetId: String = "",
    val source: WorktreeSource? = null,
    val basicMode: Boolean = false,
) {
    val hasAdvancedComposerFields: Boolean
        get() = name.isNotBlank() || note.isNotBlank() || baseRef.isNotEmpty() || presetId.isNotEmpty() || source != null
}

/** Localized client-side or protocol-guard error kinds for Worktree Manager surfaces. */
enum class SpatialWorktreeErrorKind {
    BranchRequired,
    BranchLeadingDash,
    BranchInvalidChars,
    BranchInvalidPattern,
    BranchInvalidEdges,
    BranchInvalidPart,
    PathRequired,
    BaseRefMissing,
    Unsupported,
    PreviewMismatch,
    RenameUncertain,
    DeleteUncertain,
    Unavailable,
}

data class SpatialWorktreeCreateSession(
    val target: SpatialWorktreeTarget,
    val phase: SpatialWorktreeCreatePhase = SpatialWorktreeCreatePhase.Preparing,
    val prepare: WorktreePrepare? = null,
    val prepareError: String? = null,
    val prepareOutdated: Boolean = false,
    val basicFallbackAvailable: Boolean = false,
    val draft: SpatialWorktreeDraft = SpatialWorktreeDraft(),
    val operationId: String? = null,
    val lockedRequest: WorktreeCreateRequest? = null,
    val created: WorktreeCreated? = null,
    val errorKind: SpatialWorktreeErrorKind? = null,
    val error: String? = null,
    val searchQuery: String = "",
    val searchingSources: Boolean = false,
    val sources: List<WorktreeSource> = emptyList(),
    val sourcesMessage: String? = null,
    val savingPreset: Boolean = false,
    val presetSaveEpoch: Long = 0L,
) {
    val locked: Boolean
        get() = operationId != null && phase in setOf(
            SpatialWorktreeCreatePhase.Sending,
            SpatialWorktreeCreatePhase.Pending,
            SpatialWorktreeCreatePhase.Unknown,
            SpatialWorktreeCreatePhase.Created,
        )
    val sending: Boolean get() = phase == SpatialWorktreeCreatePhase.Sending
}

enum class SpatialWorktreeMutationPhase {
    Idle,
    Renaming,
    Previewing,
    Ready,
    Deleting,
    Checking,
    Uncertain,
    Removed,
}

data class SpatialWorktreeMutationSession(
    val target: SpatialWorktreeTarget,
    val phase: SpatialWorktreeMutationPhase = SpatialWorktreeMutationPhase.Idle,
    val preview: WorktreeDeletionPreview? = null,
    val result: WorktreeDeletionResult? = null,
    val errorKind: SpatialWorktreeErrorKind? = null,
    val error: String? = null,
    val dispatched: Boolean = false,
) {
    val busy: Boolean
        get() = phase in setOf(
            SpatialWorktreeMutationPhase.Renaming,
            SpatialWorktreeMutationPhase.Previewing,
            SpatialWorktreeMutationPhase.Deleting,
            SpatialWorktreeMutationPhase.Checking,
        )
}

data class SpatialWorktreeMachineState(
    val loading: Boolean = false,
    val loaded: Boolean = false,
    val complete: Boolean = true,
    val failedSources: Set<String> = emptySet(),
    val workspaces: List<AgentWorkspace> = emptyList(),
    val access: SpatialWorktreeAccess = SpatialWorktreeAccess.Checking,
    val accessProbeFailed: Boolean = false,
    val error: String? = null,
    val feedback: SpatialWorktreeFeedback? = null,
)

data class SpatialWorktreesState(
    val byMachine: Map<String, SpatialWorktreeMachineState> = emptyMap(),
    val createBySourceKey: Map<String, SpatialWorktreeCreateSession> = emptyMap(),
    val mutationByTargetKey: Map<String, SpatialWorktreeMutationSession> = emptyMap(),
    val activeCreateSourceKey: String? = null,
    val activeRenameTargetKey: String? = null,
    val activeDeleteTargetKey: String? = null,
) {
    fun machine(machineId: String): SpatialWorktreeMachineState =
        byMachine[machineId] ?: SpatialWorktreeMachineState()
}

/** Surface that owns the active inline dictation capture, preventing cross-window shortcut interruption. */
enum class SpatialDictationOwner {
    Cockpit,
    DetachedAgent,
}

data class SpatialUiState(
    val workspaceMode: WorkspaceMode = WorkspaceMode.Unpaired,
    val demoSessionGens: Set<Long> = emptySet(),
    val primaryDestination: PrimaryDestination = PrimaryDestination.Assistant,
    val settingsOpen: Boolean = false,
    val settingsSection: SettingsSection = SettingsSection.Connection,
    /** Monotonic counter placed BEFORE large rosters so `StateFlow` `equals()` short-circuits in O(1) (`P2-07(R24)`). */
    val machinesMutationSeq: Long = 0L,
    /** Monotonic counter placed BEFORE [sessions] so `StateFlow` `equals()` short-circuits in O(1) (`P2-07(R24)`). */
    val sessionsMutationSeq: Long = 0L,
    val machines: List<Machine> = emptyList(),
    val sessions: List<Session> = emptyList(),
    val mainAssistantSessionId: String? = null,
    val selectedAssistantSessionKey: SessionKey? = null,
    val selectedAgentSessionKey: SessionKey? = null,
    val selectedMachineFilterId: String? = null,
    val agentFilter: AgentQuickFilter = AgentQuickFilter.All,
    val itemsBySession: Map<SessionKey, List<Item>> = emptyMap(),
    val itemsLoadBySession: Map<SessionKey, SessionItemsLoadState> = emptyMap(),
    val pendingInteractions: List<Interaction> = emptyList(),
    val resolvingInteractionIds: Set<String> = emptySet(),
    val interactionAckResetGenerations: Map<String, Int> = emptyMap(),
    val reviewedPlanIds: Set<String> = emptySet(),
    val subwindowMode: SubwindowMode = SubwindowMode.None,
    val poppedAgentWindowKey: SessionKey? = null,
    val detachedFocusEpoch: Long = 0L,
    val remoteScreenTargets: Map<String, RemoteScreenTarget> = emptyMap(),
    val remoteScreenCredentials: RemoteScreenCredentials? = null,
    val activeRemoteScreenMachineId: String? = null,
    val remoteScreenFocusEpoch: Long = 0L,
    val remoteScreenRouteEpoch: Long = 0L,
    val hubWebAccess: HubWebAccess? = null,
    val activeWebDestination: HubWebDestination? = null,
    val overviewLink: SpatialOverviewLink? = null,
    val forceWebParity: Boolean = false,
    val localHubProbe: LocalHubProbeState = LocalHubProbeState(),
    val autoPairingInProgress: Boolean = false,
    val startingQuickAgent: Boolean = false,
    val creatingAssistantChat: Boolean = false,
    val mutatingInboxIds: Set<String> = emptySet(),
    val mutatingTodoIds: Set<String> = emptySet(),
    val creatingTodo: Boolean = false,
    val hubParity: HubParitySnapshot = HubParitySnapshot(),
    val inboxThreads: Map<String, SpatialInboxThreadState> = emptyMap(),
    val inboxDoneHistory: List<InboxItemSummary> = emptyList(),
    val inboxDoneHistoryLoading: Boolean = false,
    val inboxWorkbench: SpatialInboxWorkbenchState = SpatialInboxWorkbenchState(),
    val knowledge: SpatialKnowledgeState = SpatialKnowledgeState(),
    val extensions: SpatialExtensionsState = SpatialExtensionsState(),
    val extensionMarkets: SpatialExtensionMarketsState = SpatialExtensionMarketsState(),
    val todosWorkbench: SpatialTodosWorkbenchState = SpatialTodosWorkbenchState(),
    val sessionFilesBySession: Map<SessionKey, SpatialSessionFilesState> = emptyMap(),
    val transcriptMutationsBySession: Map<SessionKey, SpatialTranscriptMutationState> = emptyMap(),
    val secondOpinions: Map<String, SpatialSecondOpinionState> = emptyMap(),
    val savedPrompts: SpatialSavedPromptsState = SpatialSavedPromptsState(),
    val starredMessages: SpatialStarredMessagesState = SpatialStarredMessagesState(),
    val highlightedMessageTarget: HighlightedMessageTarget? = null,
    val agentLifecycle: SpatialAgentLifecycleState = SpatialAgentLifecycleState(),
    val terminalPanes: SpatialTerminalPanesState = SpatialTerminalPanesState(),
    val worktrees: SpatialWorktreesState = SpatialWorktreesState(),
    val drafts: Map<SessionKey, String> = emptyMap(),
    /** Monotonic per-session composer generation bumped on programmatic send, restore, receipt-clear, and photo attach/remove. */
    val composerGenerations: Map<SessionKey, Long> = emptyMap(),
    val optimisticMessages: Map<SessionKey, List<OptimisticMessage>> = emptyMap(),
    val pendingPhotos: Map<SessionKey, List<PendingPhoto>> = emptyMap(),
    val sendingPhotos: Map<SessionKey, List<PendingPhoto>> = emptyMap(),
    val photoNotice: PhotoFailure? = null,
    val expandedToolGroups: Set<String> = emptySet(),
    val terminalSnapshots: Map<SessionKey, TerminalSnapshot> = emptyMap(),
    val voiceState: VoiceOrbState = VoiceOrbState(),
    val voiceOrb: RecognitionState = voiceState.recognitionState(),
    val voiceListening: Boolean = voiceState.isListening || voiceOrb.isListening,
    /** Session currently dictating inline inside its composer (null when Voice Orb or idle). */
    val activeDictationSessionKey: SessionKey? = null,
    /** Window surface that owns [activeDictationSessionKey] (null when Voice Orb or idle). */
    val activeDictationOwner: SpatialDictationOwner? = null,
    val dictationSettings: HubDictationSettings = HubDictationSettings(),
    val sidebarCollapsed: Boolean = false,
    val spatialAppearance: SpatialAppearance = SpatialAppearance.System,
    val spatialTypographyScale: SpatialTypographyScale = SpatialTypographyScale.Standard,
    val selectedLanguageTag: String = "",
    val pairingLinkInput: String = "",
    val pairingTokenInput: String = "",
    val pairingStatus: PairingStatus = PairingStatus.Idle,
    val pendingPairLinkConfirmation: String? = null,
    val pendingPairLinkResetsRoster: Boolean = false,
    val pendingPairLinkRetriesSave: Boolean = false,
    val pendingPairLinkPromptEpoch: Long = 0L,
    val bannerNotice: String? = null,
    val approvalReceipt: SpatialApprovalReceipt? = null,
    val overviewWindowOpen: Boolean = false,
    val overviewExcludedByFocus: Boolean = false,
    val overviewFocusEpoch: Long = 0L,
    val quickSwitcherOpen: Boolean = false,
    val savedWorkspace: SpatialWorkspaceSnapshot? = null,
    val activeDeskPreset: SpatialDeskPresetKind? = null,
    val customDeskPresets: List<SpatialCustomDeskPreset> = emptyList(),
    val activeCustomDeskPresetId: String? = null,
    val hubFeatures: Set<String> = emptySet(),
    /** The module flags last known for this hub ([HubModuleFlags]), from its hello or its managers roster. */
    val hubModuleFlags: Set<String> = emptySet(),
    val sessionReviews: Map<SessionKey, SpatialSessionReviewState> = emptyMap(),
    val agentModes: SpatialAgentModesState = SpatialAgentModesState(),
    val swarmBoard: SpatialSwarmBoardState = SpatialSwarmBoardState(),
    val machineTelemetry: SpatialMachineTelemetryState = SpatialMachineTelemetryState(),
    val machineManagement: SpatialMachineManagementState = SpatialMachineManagementState(),
    val computerPairing: SpatialComputerPairingState = SpatialComputerPairingState(),
    val portPreview: SpatialPortPreviewState = SpatialPortPreviewState(),
    val serverSettings: SpatialServerSettingsState = SpatialServerSettingsState(),
    val assistantThreads: SpatialAssistantThreadsState = SpatialAssistantThreadsState(),
    val assistantMemory: SpatialAssistantMemoryState = SpatialAssistantMemoryState(),
    val assistantRoutines: SpatialAssistantRoutinesState = SpatialAssistantRoutinesState(),
    val assistantModels: SpatialAssistantModelsState = SpatialAssistantModelsState(),
    val assistantGovernance: SpatialAssistantGovernanceState = SpatialAssistantGovernanceState(),
    val observedDefaultManagerGen: Long = -1L,
    val observedDefaultManagerId: String? = null,
    val observedDefaultManagerEpoch: Long = 0L,
    /**
     * Immutable machine-roster index owned by this specific [machines] snapshot (`P1-03(R17)`, `R4`):
     * built off-main-thread before publishing new rosters so overlapping A/B snapshots never evict each other.
     */
    val machineIndexHolder: SpatialMachineIndexHolder = SpatialMachineIndexHolder.Empty,
    /**
     * Immutable discovered-ports index owned by this specific [sessions] snapshot (`P1-03(R17)`, `R4`):
     * built off-main-thread before publishing new session lists so overlapping snapshots never evict each other.
     */
    val discoveredPortsHolder: SpatialDiscoveredPortsHolder = SpatialDiscoveredPortsHolder.Empty,
    /**
     * Value-transparent cross-copy memo preserving derived session/machine/interaction projections
     * across high-frequency `copy(...)` mutations (`terminalSnapshots`, `drafts`, `voiceState`, notices).
     */
    val projectionMemo: SpatialUiProjectionMemo = SpatialUiProjectionMemo(),
    val preferMacDesktopWebShell: Boolean = true,
    val webShellRoute: String = "/",
    val webShellRouteEpoch: Long = 0L,
) {
    /** Clears strictly the top-most visible notice (`bannerNotice`, then `photoNotice`, then `approvalReceipt`). */
    fun withShownNoticeDismissed(): SpatialUiState = when {
        bannerNotice != null -> copy(bannerNotice = null)
        photoNotice != null -> copy(photoNotice = null)
        else -> copy(approvalReceipt = null)
    }

    /** Whether this hub's computers offer their live screens. Every entry and an open window ask this. */
    val screenShareAllowed: Boolean get() = HubModuleFlags.offersLiveScreens(hubModuleFlags)

    val quickSwitcherAvailable: Boolean get() = workspaceMode != WorkspaceMode.Unpaired

    val remoteScreenTarget: RemoteScreenTarget?
        get() = RemoteScreenTargets.resolveUnbound(this)

    fun remoteScreenTargetFor(machineId: String): RemoteScreenTarget? = RemoteScreenTargets.resolve(this, machineId)

    /** O(1) first-occurrence session lookup index (reused across high-frequency copies). */
    val sessionByKey: Map<SessionKey, Session>
        get() = projectionMemo.sessionIndex(sessions).byKey

    // P1-10(R18): Per-instance snapshot-owned lazy slots (excluded from data-class copy/equals/hashCode)
    // so even locally generated copies (e.g. Demo session/removal mutations) that do not attach a fresh
    // holder NEVER evict another overlapping snapshot's warmed or resolved index!
    @Volatile
    private var localMachineIndex: SpatialUiProjectionMemo.MachineIndex? = null

    @Volatile
    private var localDiscoveredPortsIndex: SpatialUiProjectionMemo.DiscoveredPortsIndex? = null

    private fun resolvedMachineIndex(): SpatialUiProjectionMemo.MachineIndex {
        machineIndexHolder.matchOrNull(machines)?.let { return it }
        localMachineIndex?.let { return it }
        val built = projectionMemo.machineIndex(machines)
        localMachineIndex = built
        return built
    }

    /** O(1) first-occurrence machine lookup index (owned by immutable snapshot; zero A/B cache thrashing). */
    val machineById: Map<String, Machine>
        get() = resolvedMachineIndex().byId

    /** First-occurrence deduplicated machine roster (owned by immutable snapshot). */
    val deduplicatedMachines: List<Machine>
        get() = resolvedMachineIndex().deduplicated

    /** First-occurrence deduplicated online machine roster (owned by immutable snapshot). */
    val onlineMachines: List<Machine>
        get() = resolvedMachineIndex().onlineMachines

    /** First-occurrence deduplicated pending computer roster (O(1) cached lookup, `P1-05(R15)`). */
    val pendingMachines: List<Machine>
        get() = resolvedMachineIndex().pendingMachines

    /** IDs of pending computers in the first-occurrence deduplicated roster (O(1) cached lookup, `P1-03(R16)`). */
    val pendingMachineIds: Set<String>
        get() = resolvedMachineIndex().pendingMachineIds

    /** O(1) lookup of pending computer IDs whose name or displayName matches [name] case-insensitively (`P1-04(R17)`). */
    internal fun pendingIdsForEquivalentName(name: String): Set<String> {
        val key = SpatialComputerPairingModel.canonicalNameKey(name)
        if (key.isEmpty()) return emptySet()
        return resolvedMachineIndex().pendingIdsByCanonicalName[key].orEmpty()
    }

    /** First online pending computer, else first pending computer, matching `pendingToConfirm` (O(1) cached lookup, `P1-03(R16)`). */
    val firstPendingConfirmMachine: Machine?
        get() = resolvedMachineIndex().firstPendingConfirm

    /** Pre-warms the immutable machine index off the main thread before publishing a roster snapshot (`P1-03(R16/R17)`, `P1-10(R18)`). */
    fun warmMachineIndex() {
        if (machineIndexHolder.matchOrNull(machines) != null || localMachineIndex != null) return
        val built = SpatialUiProjectionMemo.buildMachineIndex(machines)
        localMachineIndex = built
        projectionMemo.putMachineIndex(built)
    }

    /** Returns a copy of this state owning a prebuilt immutable [SpatialMachineIndexHolder] for [nextMachines] (`P1-03(R17)`). */
    fun withMachinesIndexed(
        nextMachines: List<Machine>,
        prebuiltIndex: SpatialMachineIndexHolder = SpatialMachineIndexHolder.of(nextMachines),
    ): SpatialUiState = copy(
        machines = nextMachines,
        machineIndexHolder = prebuiltIndex,
    )

    /** IDs of online machines in the first-occurrence deduplicated roster (O(1) cached lookup). */
    val onlineMachineIds: Set<String>
        get() = resolvedMachineIndex().onlineIds

    /** First online machine in first-occurrence deduplicated order (O(1) cached lookup). */
    val firstOnlineMachine: Machine?
        get() = resolvedMachineIndex().firstOnline

    /** First online machine with Screen Sharing enabled in first-occurrence deduplicated order (O(1) cached lookup). */
    val firstOnlineScreenSharingMachine: Machine?
        get() = resolvedMachineIndex().firstOnlineScreenSharing

    /** First confirmed (!pending) machine in first-occurrence deduplicated order (O(1) cached lookup, `P2-06(R21)`). */
    val firstConfirmedMachine: Machine?
        get() = resolvedMachineIndex().firstConfirmed

    /** Summary-only diagnostic representation redacting sessions, port titles, drafts, photos, management, and pairing secrets (`P2-07(R21)`, `P2-12(R24)`). */
    override fun toString(): String =
        "SpatialUiState(mode=${workspaceMode::class.simpleName}, primaryDestination=$primaryDestination, " +
            "machines=${machines.size}, sessions=${sessions.size}, drafts=${drafts.size}, " +
            "pendingPhotos=${pendingPhotos.size}, sendingPhotos=${sendingPhotos.size}, " +
            "machineManagement=$machineManagement, computerPairing=$computerPairing, portPreview=$portPreview)"

    /** Count of online machines in the first-occurrence deduplicated roster (O(1) cached lookup). */
    val onlineMachineCount: Int
        get() = resolvedMachineIndex().onlineCount

    /** Authoritative pending interactions sorted oldest-first (reused across high-frequency copies). */
    val actionableInteractions: List<Interaction>
        get() = projectionMemo.actionable(sessions, pendingInteractions).sorted

    /** Both the floating preview and the cockpit advance through the same oldest-first list. */
    internal val nextReviewRequest: Interaction?
        get() {
            val queue = projectionMemo.actionable(sessions, pendingInteractions)
            val current = (subwindowMode as? SubwindowMode.NeedsYouReviewer)?.interactionId
            val index = current?.let(queue.positionById::get) ?: -1
            return queue.sorted.getOrNull(index + 1) ?: queue.sorted.firstOrNull()
        }

    /** Authoritative pending interactions grouped per session key in oldest-first order (O(1) lookup). */
    val actionableBySession: Map<SessionKey, List<Interaction>>
        get() = projectionMemo.actionable(sessions, pendingInteractions).bySession

    /** All session keys that have ANY raw pending interaction (including display mirrors & supervisor-held). */
    internal val rawPendingSessionKeys: Set<SessionKey>
        get() = projectionMemo.actionable(sessions, pendingInteractions).rawPendingSessionKeys

    /** 0-based indices of open to-dos currently in [TodoState.FollowUp], memoized across high-frequency copies for Overview. */
    internal val openTodoFollowUpIndices: Set<Int>
        get() = projectionMemo.openTodoFollowUpIndices(sessions, hubParity.todos)

    /** Actionable count indexed per session key (O(1) lookup for sidebar rows). */
    val actionableCountBySession: Map<SessionKey, Int>
        get() = projectionMemo.actionable(sessions, pendingInteractions).countBySession

    /** Actionable count indexed per machine id (O(1) lookup for machine sidebar rows). */
    val actionableCountByMachine: Map<String, Int>
        get() = projectionMemo.actionable(sessions, pendingInteractions).countByMachine

    val assistantNeedsYouCount: Int
        get() = projectionMemo.actionable(sessions, pendingInteractions).assistantCount

    val agentNeedsYouCount: Int
        get() = projectionMemo.actionable(sessions, pendingInteractions).agentCount

    val needsYouCount: Int
        get() = actionableInteractions.size

    val assistantSessions: List<Session>
        get() = projectionMemo.assistantSessions(sessions)

    /** True when [session] requires user attention via either folded state or a pending actionable interaction. */
    fun isSessionNeedsYou(session: Session): Boolean =
        session.foldedState == AgentState.NeedsYou || (actionableCountBySession[session.key] ?: 0) > 0

    /** O(1) cached pin membership check matching [SpatialAgentLifecycleModel.isPinned]. */
    fun isSessionPinned(session: Session): Boolean =
        projectionMemo.lifecyclePreferences(agentLifecycle).isPinned(session)

    /** O(1) cached mute membership check matching [SpatialAgentLifecycleModel.isMuted]. */
    fun isSessionMuted(session: Session): Boolean =
        projectionMemo.lifecyclePreferences(agentLifecycle).isMuted(session)

    private fun resolvedDiscoveredPortsIndex(): SpatialUiProjectionMemo.DiscoveredPortsIndex {
        discoveredPortsHolder.matchOrNull(sessions, agentLifecycle.pendingRemovals)?.let { return it }
        localDiscoveredPortsIndex?.let { return it }
        val built = projectionMemo.discoveredPorts(sessions, agentLifecycle.pendingRemovals)
        localDiscoveredPortsIndex = built
        return built
    }

    /** O(1) cached listening dev-server ports indexed per machine (`P1-03`, `P1-05`, `R4`). */
    val discoveredPortsByMachine: Map<String, List<persona.core.contracts.ListeningPort>>
        get() = resolvedDiscoveredPortsIndex().byMachine

    /** O(1) cached `port -> title` lookup map indexed per machine (`P1-03`, `P1-05`, `R4`). */
    val listedPortMapByMachine: Map<String, Map<Int, String?>>
        get() = resolvedDiscoveredPortsIndex().listedPortMapByMachine

    /** Non-blocking O(1) exact-hit peek into this snapshot's owned or worker-built discovered-ports index (`P1-10(R18)`). */
    internal fun peekDiscoveredPortsIndex(): SpatialUiProjectionMemo.DiscoveredPortsIndex? =
        discoveredPortsHolder.matchOrNull(sessions, agentLifecycle.pendingRemovals)
            ?: localDiscoveredPortsIndex
            ?: projectionMemo.peekDiscoveredPorts(sessions, agentLifecycle.pendingRemovals)

    /** Non-blocking O(1) exact-hit peek for a single machine's listed port map (returns null on miss). */
    internal fun peekListedPortMapForMachine(machineId: String): Map<Int, String?>? =
        peekDiscoveredPortsIndex()?.let { idx ->
            idx.listedPortMapByMachine[machineId].orEmpty()
        }

    /** Most recent worker-built discovered-ports snapshot (used as O(1) placeholder while an unseeded large list warms asynchronously). */
    internal fun lastKnownDiscoveredPortsIndex(): SpatialPortPreviewModel.DiscoveredPortsProjection =
        (discoveredPortsHolder.index ?: localDiscoveredPortsIndex)?.let { idx ->
            SpatialPortPreviewModel.DiscoveredPortsProjection(
                byMachine = idx.byMachine,
                listedPortMapByMachine = idx.listedPortMapByMachine,
            )
        } ?: projectionMemo.lastKnownDiscoveredPorts()

    /** Pre-warms the discovered-ports index off the main thread and pins it directly to this snapshot (`P1-03`, `P1-05`, `P1-10(R18)`). */
    fun warmDiscoveredPortsIndex() {
        if (discoveredPortsHolder.matchOrNull(sessions, agentLifecycle.pendingRemovals) != null ||
            localDiscoveredPortsIndex != null
        ) {
            return
        }
        val built = SpatialUiProjectionMemo.buildDiscoveredPortsIndex(sessions, agentLifecycle.pendingRemovals)
        localDiscoveredPortsIndex = built
        projectionMemo.putDiscoveredPorts(built)
    }

    /**
     * Attaches an off-lock prebuilt [SpatialDiscoveredPortsHolder] directly onto this immutable snapshot
     * when `(sessions, pendingRemovals)` identity still matches (`P2-08(R22)`), bypassing `StateFlow`
     * value-transparent equality elision on [SpatialDiscoveredPortsHolder].
     */
    internal fun attachDiscoveredPortsIndex(holder: SpatialDiscoveredPortsHolder): Boolean {
        val matched = holder.matchOrNull(sessions, agentLifecycle.pendingRemovals) ?: return false
        localDiscoveredPortsIndex = matched
        projectionMemo.putDiscoveredPorts(matched)
        return true
    }

    val agentSessions: List<Session>
        get() = projectionMemo.agentSessions(
            sessions = sessions,
            actionableCountBySession = actionableCountBySession,
            agentLifecycle = agentLifecycle,
        )

    val filteredAgentSessions: List<Session>
        get() = projectionMemo.filteredAgentSessions(
            agentSessions = agentSessions,
            actionableCountBySession = actionableCountBySession,
            selectedMachineFilterId = selectedMachineFilterId,
            agentFilter = agentFilter,
        )

    val agentTree: List<MachineAgentTree>
        get() = projectionMemo.agentTree(
            machines = machines,
            filteredAgentSessions = filteredAgentSessions,
            pinnedSessions = agentLifecycle.pins.sessions,
            actionableCountBySession = actionableCountBySession,
        )

    val activeAssistantSession: Session?
        get() = projectionMemo.activeAssistantSession(
            assistantSessions = assistantSessions,
            selectedAssistantSessionKey = selectedAssistantSessionKey,
            mainAssistantSessionId = mainAssistantSessionId,
        )

    val activeConversationSession: Session?
        get() {
            val inspected = (subwindowMode as? SubwindowMode.AgentInspector)?.sessionKey
                ?.let { key -> sessionByKey[key] }
            return inspected
                ?: activeDictationSessionKey?.let { key -> sessionByKey[key] }
                ?: activeAssistantSession
        }
}

/**
 * Value-transparent immutable holder attaching a prebuilt [SpatialUiProjectionMemo.MachineIndex]
 * directly to the owning [SpatialUiState] snapshot (`P1-03(R17)`, `R4`) so overlapping roster
 * snapshots A and B never evict each other from a shared single-slot cache.
 */
class SpatialMachineIndexHolder internal constructor(
    internal val index: SpatialUiProjectionMemo.MachineIndex?,
) {
    internal fun matchOrNull(machines: List<Machine>): SpatialUiProjectionMemo.MachineIndex? {
        val idx = index ?: return null
        return if (idx.machinesRef === machines && idx.machinesSize == machines.size) idx else null
    }

    override fun equals(other: Any?): Boolean = other is SpatialMachineIndexHolder
    override fun hashCode(): Int = 0
    override fun toString(): String = "SpatialMachineIndexHolder"

    companion object {
        val Empty = SpatialMachineIndexHolder(null)

        fun of(machines: List<Machine>): SpatialMachineIndexHolder =
            SpatialMachineIndexHolder(SpatialUiProjectionMemo.buildMachineIndex(machines))
    }
}

/**
 * Value-transparent immutable holder attaching a prebuilt [SpatialUiProjectionMemo.DiscoveredPortsIndex]
 * directly to the owning [SpatialUiState] snapshot (`P1-03(R17)`, `R4`).
 */
class SpatialDiscoveredPortsHolder internal constructor(
    internal val index: SpatialUiProjectionMemo.DiscoveredPortsIndex?,
) {
    internal fun matchOrNull(
        sessions: List<Session>,
        removals: Set<SessionKey>,
    ): SpatialUiProjectionMemo.DiscoveredPortsIndex? {
        val idx = index ?: return null
        return if (idx.sessionsRef === sessions &&
            idx.sessionsSize == sessions.size &&
            idx.removalsRef === removals &&
            idx.removalsSize == removals.size
        ) {
            idx
        } else {
            null
        }
    }

    override fun equals(other: Any?): Boolean = other is SpatialDiscoveredPortsHolder
    override fun hashCode(): Int = 0
    override fun toString(): String = "SpatialDiscoveredPortsHolder"

    companion object {
        val Empty = SpatialDiscoveredPortsHolder(null)

        fun of(
            sessions: List<Session>,
            removals: Set<SessionKey>,
        ): SpatialDiscoveredPortsHolder =
            SpatialDiscoveredPortsHolder(SpatialUiProjectionMemo.buildDiscoveredPortsIndex(sessions, removals))
    }
}

/**
 * Lock-free, value-transparent projection cache carried across immutable [SpatialUiState.copy] chains.
 * High-frequency updates (`terminalSnapshots` at 15–30 Hz, composer `drafts`, voice meter) keep identical
 * `sessions`, `machines`, and `pendingInteractions` references, hitting `@Volatile` entries in O(1)
 * with zero re-sorting or tree reconstruction while preserving standard data-class `equals`/`hashCode`.
 */
class SpatialUiProjectionMemo {
    internal class SessionIndex(
        val sessionsRef: List<Session>,
        val sessionsSize: Int,
        val byKey: Map<SessionKey, Session>,
        val lastByKey: Map<SessionKey, Session>,
        val assistantKeys: Set<SessionKey>,
        val readOnlySwarmStubKeys: Set<SessionKey>,
    )

    internal class MachineIndex(
        val machinesRef: List<Machine>,
        val machinesSize: Int,
        val byId: Map<String, Machine>,
        val deduplicated: List<Machine>,
        val pendingMachines: List<Machine>,
        val pendingMachineIds: Set<String>,
        val pendingIdsByCanonicalName: Map<String, Set<String>>,
        val firstPendingConfirm: Machine?,
        val onlineMachines: List<Machine>,
        val onlineIds: Set<String>,
        val firstOnline: Machine?,
        val firstOnlineScreenSharing: Machine?,
        val firstConfirmed: Machine?,
        val onlineCount: Int,
    )

    internal class LifecyclePreferenceIndex(
        val pinnedSessionsRef: List<String>,
        val pinnedSessionsSize: Int,
        val mutedSpacesRef: List<String>,
        val mutedSpacesSize: Int,
        val mutedSessionsRef: List<String>,
        val mutedSessionsSize: Int,
        val mutedAllowedRef: Set<String>,
        val mutedAllowedSize: Int,
        val pinnedSessionPaths: Set<String>,
        val mutedSpaces: Set<String>,
        val mutedSessions: Set<String>,
        val mutedAllowed: Set<String>,
    ) {
        fun isPinned(session: Session): Boolean = session.key.path in pinnedSessionPaths

        fun isMuted(session: Session): Boolean {
            val path = session.key.path
            if (path in mutedSessions) return true
            if (path in mutedAllowed) return false
            val spaceKey = SpatialAgentLifecycleModel.spacePreferenceKey(session)
            return spaceKey != null && spaceKey in mutedSpaces
        }
    }

    internal class ActionableProjection(
        val sessionIndexRef: SessionIndex,
        val pendingRef: List<Interaction>,
        val pendingSize: Int,
        val rawPendingSessionKeys: Set<SessionKey>,
        val sorted: List<Interaction>,
        val positionById: Map<String, Int>,
        val bySession: Map<SessionKey, List<Interaction>>,
        val countBySession: Map<SessionKey, Int>,
        val countByMachine: Map<String, Int>,
        val assistantCount: Int,
        val agentCount: Int,
    )

    private class TodoFollowUpEntry(
        val sessionIndexRef: SessionIndex,
        val todosRef: List<Todo>,
        val todosSize: Int,
        val followUpIndices: Set<Int>,
    )

    internal class DiscoveredPortsIndex(
        val sessionsRef: List<Session>,
        val sessionsSize: Int,
        val removalsRef: Set<SessionKey>,
        val removalsSize: Int,
        val byMachine: Map<String, List<persona.core.contracts.ListeningPort>>,
        val listedPortMapByMachine: Map<String, Map<Int, String?>>,
    )

    private class AssistantListEntry(
        val sessionsRef: List<Session>,
        val sessionsSize: Int,
        val list: List<Session>,
    )

    private class AgentListEntry(
        val sessionsRef: List<Session>,
        val sessionsSize: Int,
        val actionableCountRef: Map<SessionKey, Int>,
        val pinsRef: List<String>,
        val pinsSize: Int,
        val removalsRef: Set<SessionKey>,
        val removalsSize: Int,
        val renamesRef: Map<SessionKey, String>,
        val renamesSize: Int,
        val list: List<Session>,
    )

    private class FilteredAgentsEntry(
        val agentSessionsRef: List<Session>,
        val actionableCountRef: Map<SessionKey, Int>,
        val machineFilterId: String?,
        val agentFilter: AgentQuickFilter,
        val list: List<Session>,
    )

    private class AgentTreeEntry(
        val machinesRef: List<Machine>,
        val machinesSize: Int,
        val filteredAgentsRef: List<Session>,
        val pinsRef: List<String>,
        val pinsSize: Int,
        val actionableCountRef: Map<SessionKey, Int>,
        val tree: List<MachineAgentTree>,
    )

    private class ActiveAssistantEntry(
        val assistantSessionsRef: List<Session>,
        val selectedKey: SessionKey?,
        val mainAssistantId: String?,
        val session: Session?,
    )

    @Volatile private var sessionIndexCache: SessionIndex? = null
    @Volatile private var machineIndexCache: MachineIndex? = null
    @Volatile private var lifecyclePreferenceCache: LifecyclePreferenceIndex? = null
    @Volatile private var actionableCache: ActionableProjection? = null
    @Volatile private var assistantListCache: AssistantListEntry? = null
    @Volatile private var agentListCache: AgentListEntry? = null
    @Volatile private var filteredAgentsCache: FilteredAgentsEntry? = null
    @Volatile private var agentTreeCache: AgentTreeEntry? = null
    @Volatile private var activeAssistantCache: ActiveAssistantEntry? = null
    @Volatile private var todoFollowUpCache: TodoFollowUpEntry? = null
    @Volatile private var discoveredPortsCache: DiscoveredPortsIndex? = null

    internal fun peekDiscoveredPorts(
        sessions: List<Session>,
        removals: Set<SessionKey>,
    ): DiscoveredPortsIndex? {
        val cached = discoveredPortsCache ?: return null
        return if (cached.sessionsRef === sessions &&
            cached.sessionsSize == sessions.size &&
            cached.removalsRef === removals &&
            cached.removalsSize == removals.size
        ) {
            cached
        } else {
            null
        }
    }

    internal fun lastKnownDiscoveredPorts(): SpatialPortPreviewModel.DiscoveredPortsProjection {
        val cached = discoveredPortsCache ?: return SpatialPortPreviewModel.DiscoveredPortsProjection.EMPTY
        return SpatialPortPreviewModel.DiscoveredPortsProjection(
            byMachine = cached.byMachine,
            listedPortMapByMachine = cached.listedPortMapByMachine,
        )
    }

    internal fun warmDiscoveredPorts(
        sessions: List<Session>,
        removals: Set<SessionKey>,
    ): DiscoveredPortsIndex = discoveredPorts(sessions, removals)

    internal fun putDiscoveredPorts(index: DiscoveredPortsIndex) {
        discoveredPortsCache = index
    }

    internal fun putMachineIndex(index: MachineIndex) {
        machineIndexCache = index
    }

    internal fun discoveredPorts(
        sessions: List<Session>,
        removals: Set<SessionKey>,
    ): DiscoveredPortsIndex {
        peekDiscoveredPorts(sessions, removals)?.let { return it }
        return buildDiscoveredPortsIndex(sessions, removals).also { discoveredPortsCache = it }
    }

    internal fun sessionIndex(sessions: List<Session>): SessionIndex {
        val cached = sessionIndexCache
        val size = sessions.size
        if (cached != null && cached.sessionsRef === sessions && cached.sessionsSize == size) {
            return cached
        }
        val byKey = LinkedHashMap<SessionKey, Session>(size)
        val lastByKey = LinkedHashMap<SessionKey, Session>(size)
        val assistantKeys = HashSet<SessionKey>()
        val stubKeys = HashSet<SessionKey>()
        for (session in sessions) {
            byKey.putIfAbsent(session.key, session)
            lastByKey[session.key] = session
            if (session.assistant) assistantKeys.add(session.key)
            if (SpatialSwarmBoardModel.isReadOnlySwarmStub(session)) stubKeys.add(session.key)
        }
        return SessionIndex(sessions, size, byKey, lastByKey, assistantKeys, stubKeys).also { sessionIndexCache = it }
    }

    internal fun warmMachineIndex(machines: List<Machine>): MachineIndex = machineIndex(machines)

    internal fun machineIndex(machines: List<Machine>): MachineIndex {
        val cached = machineIndexCache
        val size = machines.size
        if (cached != null && cached.machinesRef === machines && cached.machinesSize == size) {
            return cached
        }
        return buildMachineIndex(machines).also { machineIndexCache = it }
    }

    companion object {
        internal fun buildAssistantSessions(sessions: List<Session>): List<Session> =
            sessions
                .filter { it.assistant }
                .map { it to (parseTime(it.updatedAt)?.toEpochMilli() ?: 0L) }
                .sortedByDescending { it.second }
                .map { it.first }

        internal fun buildDiscoveredPortsIndex(
            sessions: List<Session>,
            removals: Set<SessionKey>,
        ): DiscoveredPortsIndex {
            val built = SpatialPortPreviewModel.buildDiscoveredPortsIndex(
                sessions = sessions,
                excludedSessionKeys = removals,
            )
            return DiscoveredPortsIndex(
                sessionsRef = sessions,
                sessionsSize = sessions.size,
                removalsRef = removals,
                removalsSize = removals.size,
                byMachine = built.byMachine,
                listedPortMapByMachine = built.listedPortMapByMachine,
            )
        }

        internal fun buildMachineIndex(machines: List<Machine>): MachineIndex {
            val size = machines.size
            val byId = LinkedHashMap<String, Machine>(size)
            val deduplicated = ArrayList<Machine>(size)
            val pending = ArrayList<Machine>()
            val pendingIds = HashSet<String>()
            val pendingByName = HashMap<String, MutableSet<String>>()
            var firstOnlinePending: Machine? = null
            var firstAnyPending: Machine? = null
            val online = ArrayList<Machine>(size)
            val onlineIds = HashSet<String>(size)
            var firstOnline: Machine? = null
            var firstOnlineScreenSharing: Machine? = null
            var firstConfirmed: Machine? = null
            for (machine in machines) {
                if (byId.putIfAbsent(machine.id, machine) == null) {
                    deduplicated.add(machine)
                    if (machine.pending) {
                        pending.add(machine)
                        pendingIds.add(machine.id)
                        val nameKey = SpatialComputerPairingModel.canonicalNameKey(machine.name)
                        if (nameKey.isNotEmpty()) {
                            pendingByName.getOrPut(nameKey) { HashSet() }.add(machine.id)
                        }
                        val displayKey = SpatialComputerPairingModel.canonicalNameKey(machine.displayName)
                        if (displayKey.isNotEmpty() && displayKey != nameKey) {
                            pendingByName.getOrPut(displayKey) { HashSet() }.add(machine.id)
                        }
                        if (firstAnyPending == null) firstAnyPending = machine
                        if (firstOnlinePending == null && machine.online) firstOnlinePending = machine
                    } else if (firstConfirmed == null) {
                        firstConfirmed = machine
                    }
                    // P2-12: Exclude unconfirmed pending computers from ready-online indices
                    // (Remote Screen, Quick Switcher, Agents picker, Desk Presets).
                    if (machine.online && !machine.pending) {
                        online.add(machine)
                        onlineIds.add(machine.id)
                        if (firstOnline == null) firstOnline = machine
                        if (firstOnlineScreenSharing == null && machine.computer?.screenSharing == true) {
                            firstOnlineScreenSharing = machine
                        }
                    }
                }
            }
            val frozenByName = if (pendingByName.isEmpty()) {
                emptyMap()
            } else {
                val out = HashMap<String, Set<String>>(pendingByName.size)
                for ((k, v) in pendingByName) {
                    out[k] = java.util.Collections.unmodifiableSet(v)
                }
                java.util.Collections.unmodifiableMap(out)
            }
            return MachineIndex(
                machinesRef = machines,
                machinesSize = size,
                byId = if (byId.isEmpty()) emptyMap() else java.util.Collections.unmodifiableMap(byId),
                deduplicated = java.util.Collections.unmodifiableList(deduplicated),
                pendingMachines = if (pending.isEmpty()) emptyList() else java.util.Collections.unmodifiableList(pending),
                pendingMachineIds = if (pendingIds.isEmpty()) emptySet() else java.util.Collections.unmodifiableSet(pendingIds),
                pendingIdsByCanonicalName = frozenByName,
                firstPendingConfirm = firstOnlinePending ?: firstAnyPending,
                onlineMachines = java.util.Collections.unmodifiableList(online),
                onlineIds = if (onlineIds.isEmpty()) emptySet() else java.util.Collections.unmodifiableSet(onlineIds),
                firstOnline = firstOnline,
                firstOnlineScreenSharing = firstOnlineScreenSharing,
                firstConfirmed = firstConfirmed,
                onlineCount = online.size,
            )
        }
    }

    internal fun lifecyclePreferences(agentLifecycle: SpatialAgentLifecycleState): LifecyclePreferenceIndex {
        val pinnedSessions = agentLifecycle.pins.sessions
        val mutedSpaces = agentLifecycle.mutes.spaces
        val mutedSessions = agentLifecycle.mutes.sessions
        val mutedAllowed = agentLifecycle.mutes.allowed
        val cached = lifecyclePreferenceCache
        if (cached != null &&
            cached.pinnedSessionsRef === pinnedSessions &&
            cached.pinnedSessionsSize == pinnedSessions.size &&
            cached.mutedSpacesRef === mutedSpaces &&
            cached.mutedSpacesSize == mutedSpaces.size &&
            cached.mutedSessionsRef === mutedSessions &&
            cached.mutedSessionsSize == mutedSessions.size &&
            cached.mutedAllowedRef === mutedAllowed &&
            cached.mutedAllowedSize == mutedAllowed.size
        ) {
            return cached
        }
        return LifecyclePreferenceIndex(
            pinnedSessionsRef = pinnedSessions,
            pinnedSessionsSize = pinnedSessions.size,
            mutedSpacesRef = mutedSpaces,
            mutedSpacesSize = mutedSpaces.size,
            mutedSessionsRef = mutedSessions,
            mutedSessionsSize = mutedSessions.size,
            mutedAllowedRef = mutedAllowed,
            mutedAllowedSize = mutedAllowed.size,
            pinnedSessionPaths = if (pinnedSessions.isEmpty()) emptySet() else pinnedSessions.toHashSet(),
            mutedSpaces = if (mutedSpaces.isEmpty()) emptySet() else mutedSpaces.toHashSet(),
            mutedSessions = if (mutedSessions.isEmpty()) emptySet() else mutedSessions.toHashSet(),
            mutedAllowed = if (mutedAllowed.isEmpty()) emptySet() else HashSet(mutedAllowed),
        ).also { lifecyclePreferenceCache = it }
    }

    internal fun actionable(sessions: List<Session>, pendingInteractions: List<Interaction>): ActionableProjection {
        val sIdx = sessionIndex(sessions)
        val pendingSize = pendingInteractions.size
        val cached = actionableCache
        if (cached != null &&
            cached.sessionIndexRef === sIdx &&
            cached.pendingRef === pendingInteractions &&
            cached.pendingSize == pendingSize
        ) {
            return cached
        }
        val stubKeys = sIdx.readOnlySwarmStubKeys
        val rawPendingKeys = HashSet<SessionKey>(pendingSize)
        for (interaction in pendingInteractions) {
            rawPendingKeys.add(interaction.sessionKey)
        }
        val sorted = pendingInteractions
            .filterNot { it.isDisplayMirror || it.isSupervisorHeld || it.sessionKey in stubKeys }
            .map { it to (parseTime(it.createdAt)?.toEpochMilli() ?: Long.MAX_VALUE) }
            .sortedBy { it.second }
            .map { it.first }
        val bySession = LinkedHashMap<SessionKey, MutableList<Interaction>>()
        val countByMachine = LinkedHashMap<String, Int>()
        var assistantCount = 0
        var agentCount = 0
        val assistantKeys = sIdx.assistantKeys
        val positionById = HashMap<String, Int>(sorted.size)
        for ((index, interaction) in sorted.withIndex()) {
            val _ = positionById.putIfAbsent(interaction.id, index)
            bySession.getOrPut(interaction.sessionKey) { ArrayList(2) }.add(interaction)
            val machineId = interaction.sessionKey.machineId
            countByMachine[machineId] = (countByMachine[machineId] ?: 0) + 1
            if (interaction.sessionKey in assistantKeys) assistantCount++ else agentCount++
        }
        val immutableBySession = LinkedHashMap<SessionKey, List<Interaction>>(bySession.size)
        val countBySession = LinkedHashMap<SessionKey, Int>(bySession.size)
        for ((k, v) in bySession) {
            immutableBySession[k] = java.util.Collections.unmodifiableList(v)
            countBySession[k] = v.size
        }
        return ActionableProjection(
            sessionIndexRef = sIdx,
            pendingRef = pendingInteractions,
            pendingSize = pendingSize,
            rawPendingSessionKeys = java.util.Collections.unmodifiableSet(rawPendingKeys),
            sorted = sorted,
            positionById = positionById,
            bySession = immutableBySession,
            countBySession = countBySession,
            countByMachine = countByMachine,
            assistantCount = assistantCount,
            agentCount = agentCount,
        ).also { actionableCache = it }
    }

    internal fun openTodoFollowUpIndices(sessions: List<Session>, todos: List<Todo>): Set<Int> {
        if (todos.isEmpty()) return emptySet()
        val sIdx = sessionIndex(sessions)
        val todosSize = todos.size
        val cached = todoFollowUpCache
        if (cached != null &&
            cached.sessionIndexRef === sIdx &&
            cached.todosRef === todos &&
            cached.todosSize == todosSize
        ) {
            return cached.followUpIndices
        }
        // Match historical `sessions.associateBy(Session::key)` last-occurrence semantics and preserve per-row eligibility.
        val lastByKey = sIdx.lastByKey
        val result = LinkedHashSet<Int>()
        for (index in todos.indices) {
            val todo = todos[index]
            if (!todo.isDone && todo.state { key -> lastByKey[key] } == TodoState.FollowUp) {
                result.add(index)
            }
        }
        val reused = when {
            cached != null && result == cached.followUpIndices -> cached.followUpIndices
            result.isEmpty() -> emptySet()
            else -> java.util.Collections.unmodifiableSet(result)
        }
        todoFollowUpCache = TodoFollowUpEntry(sIdx, todos, todosSize, reused)
        return reused
    }

    internal fun assistantSessions(sessions: List<Session>): List<Session> {
        val size = sessions.size
        val cached = assistantListCache
        if (cached != null && cached.sessionsRef === sessions && cached.sessionsSize == size) {
            return cached.list
        }
        val computed = buildAssistantSessions(sessions)
        assistantListCache = AssistantListEntry(sessions, size, computed)
        return computed
    }

    internal fun putAssistantSessions(sessions: List<Session>, list: List<Session>) {
        assistantListCache = AssistantListEntry(sessions, sessions.size, list)
    }

    internal fun agentSessions(
        sessions: List<Session>,
        actionableCountBySession: Map<SessionKey, Int>,
        agentLifecycle: SpatialAgentLifecycleState,
    ): List<Session> {
        val pins = agentLifecycle.pins.sessions
        val removals = agentLifecycle.pendingRemovals
        val renames = agentLifecycle.pendingRenames
        val cached = agentListCache
        if (cached != null &&
            cached.sessionsRef === sessions &&
            cached.sessionsSize == sessions.size &&
            cached.actionableCountRef === actionableCountBySession &&
            cached.pinsRef === pins &&
            cached.pinsSize == pins.size &&
            cached.removalsRef === removals &&
            cached.removalsSize == removals.size &&
            cached.renamesRef === renames &&
            cached.renamesSize == renames.size
        ) {
            return cached.list
        }
        val pinnedPaths = lifecyclePreferences(agentLifecycle).pinnedSessionPaths
        val computed = sessions
            .asSequence()
            .filter {
                !it.assistant &&
                    !it.archived &&
                    it.sourceKind != SpatialSessionStreamCoordinator.READ_ONLY_ARCHIVED_STUB_SOURCE_KIND &&
                    it.key !in removals
            }
            .map { agentLifecycle.effectiveSession(it) }
            .map { it to (parseTime(it.updatedAt)?.toEpochMilli() ?: 0L) }
            .sortedWith(
                compareBy<Pair<Session, Long>>(
                    { !(it.first.foldedState == AgentState.NeedsYou || (actionableCountBySession[it.first.key] ?: 0) > 0) },
                    { it.first.key.path !in pinnedPaths },
                    { it.first.foldedState.priority },
                    { -it.second },
                ),
            )
            .map { it.first }
            .toList()
        agentListCache = AgentListEntry(
            sessionsRef = sessions,
            sessionsSize = sessions.size,
            actionableCountRef = actionableCountBySession,
            pinsRef = pins,
            pinsSize = pins.size,
            removalsRef = removals,
            removalsSize = removals.size,
            renamesRef = renames,
            renamesSize = renames.size,
            list = computed,
        )
        return computed
    }

    internal fun filteredAgentSessions(
        agentSessions: List<Session>,
        actionableCountBySession: Map<SessionKey, Int>,
        selectedMachineFilterId: String?,
        agentFilter: AgentQuickFilter,
    ): List<Session> {
        val cached = filteredAgentsCache
        if (cached != null &&
            cached.agentSessionsRef === agentSessions &&
            cached.actionableCountRef === actionableCountBySession &&
            cached.machineFilterId == selectedMachineFilterId &&
            cached.agentFilter == agentFilter
        ) {
            return cached.list
        }
        val computed = agentSessions.filter { session ->
            val machineOk = selectedMachineFilterId == null || session.machineId == selectedMachineFilterId
            val stateOk = when (agentFilter) {
                AgentQuickFilter.All -> true
                AgentQuickFilter.NeedsYou ->
                    session.foldedState == AgentState.NeedsYou || (actionableCountBySession[session.key] ?: 0) > 0
                AgentQuickFilter.Working -> session.foldedState == AgentState.Working
            }
            machineOk && stateOk
        }
        filteredAgentsCache = FilteredAgentsEntry(
            agentSessionsRef = agentSessions,
            actionableCountRef = actionableCountBySession,
            machineFilterId = selectedMachineFilterId,
            agentFilter = agentFilter,
            list = computed,
        )
        return computed
    }

    internal fun agentTree(
        machines: List<Machine>,
        filteredAgentSessions: List<Session>,
        pinnedSessions: List<String>,
        actionableCountBySession: Map<SessionKey, Int>,
    ): List<MachineAgentTree> {
        val cached = agentTreeCache
        if (cached != null &&
            cached.machinesRef === machines &&
            cached.machinesSize == machines.size &&
            cached.filteredAgentsRef === filteredAgentSessions &&
            cached.pinsRef === pinnedSessions &&
            cached.pinsSize == pinnedSessions.size &&
            cached.actionableCountRef === actionableCountBySession
        ) {
            return cached.tree
        }
        val prefIndex = lifecyclePreferenceCache
        val pinnedPaths = if (prefIndex != null &&
            prefIndex.pinnedSessionsRef === pinnedSessions &&
            prefIndex.pinnedSessionsSize == pinnedSessions.size
        ) {
            prefIndex.pinnedSessionPaths
        } else if (pinnedSessions.isEmpty()) {
            emptySet()
        } else {
            pinnedSessions.toHashSet()
        }
        val computed = buildAgentTree(
            machines = machines,
            sessions = filteredAgentSessions,
            pinnedSessionPaths = pinnedPaths,
            actionableCountBySession = actionableCountBySession,
        )
        agentTreeCache = AgentTreeEntry(
            machinesRef = machines,
            machinesSize = machines.size,
            filteredAgentsRef = filteredAgentSessions,
            pinsRef = pinnedSessions,
            pinsSize = pinnedSessions.size,
            actionableCountRef = actionableCountBySession,
            tree = computed,
        )
        return computed
    }

    internal fun activeAssistantSession(
        assistantSessions: List<Session>,
        selectedAssistantSessionKey: SessionKey?,
        mainAssistantSessionId: String?,
    ): Session? {
        val cached = activeAssistantCache
        if (cached != null &&
            cached.assistantSessionsRef === assistantSessions &&
            cached.selectedKey == selectedAssistantSessionKey &&
            cached.mainAssistantId == mainAssistantSessionId
        ) {
            return cached.session
        }
        val selected = selectedAssistantSessionKey?.let { key ->
            assistantSessions.firstOrNull { it.machineId == key.machineId && it.sessionId == key.sessionId }
        }
            ?: mainAssistantSessionId?.let { id -> assistantSessions.firstOrNull { it.sessionId == id } }
            ?: assistantSessions.firstOrNull()
        activeAssistantCache = ActiveAssistantEntry(
            assistantSessionsRef = assistantSessions,
            selectedKey = selectedAssistantSessionKey,
            mainAssistantId = mainAssistantSessionId,
            session = selected,
        )
        return selected
    }

    override fun equals(other: Any?): Boolean = other is SpatialUiProjectionMemo
    override fun hashCode(): Int = 0
    override fun toString(): String = "SpatialUiProjectionMemo"
}

private fun pathBasename(path: String?): String {
    val trimmed = path?.trim()?.trimEnd('/', '\\').orEmpty()
    if (trimmed.isEmpty()) return ""
    val slash = maxOf(trimmed.lastIndexOf('/'), trimmed.lastIndexOf('\\'))
    return if (slash >= 0) trimmed.substring(slash + 1) else trimmed
}

internal fun buildAgentTree(
    machines: List<Machine>,
    sessions: List<Session>,
    pinnedSessionPaths: Set<String> = emptySet(),
    actionableCountBySession: Map<SessionKey, Int> = emptyMap(),
): List<MachineAgentTree> {
    if (sessions.isEmpty()) return emptyList()
    fun isNeedsYou(session: Session): Boolean =
        session.foldedState == AgentState.NeedsYou || (actionableCountBySession[session.key] ?: 0) > 0
    val machineLookup = LinkedHashMap<String, Machine>(machines.size).apply {
        for (machine in machines) {
            putIfAbsent(machine.id, machine)
        }
    }
    val updatedMs = sessions.associate { it.key to (parseTime(it.updatedAt)?.toEpochMilli() ?: 0L) }
    return sessions
        .groupBy { it.machineId }
        .entries
        .map { (machineId, machineSessions) ->
            val machine = machineLookup[machineId]
            val repoGroups = machineSessions
                .groupBy { session ->
                    val rootName = pathBasename(session.repoRoot)
                    val worktreeName = pathBasename(session.worktree)
                    val folder = session.folderName.takeIf(String::isNotBlank) ?: pathBasename(session.cwd)
                    rootName.ifEmpty { worktreeName.ifEmpty { folder.ifEmpty { "Workspace" } } }
                }
                .entries
                .map { (repoLabel, repoSessions) ->
                    val worktrees = repoSessions
                        .groupBy { session ->
                            val wt = session.worktree?.takeIf(String::isNotBlank) ?: session.cwd
                            val branch = session.branch?.takeIf(String::isNotBlank)
                            val wtBase = pathBasename(wt).ifEmpty { repoLabel }
                            val label = if (branch != null) "$wtBase ($branch)" else wtBase
                            label to wt
                        }
                        .entries
                        .map { (wtKey, wtSessions) ->
                            AgentWorktreeGroup(
                                worktreeLabel = wtKey.first,
                                cwd = wtKey.second,
                                sessions = wtSessions.sortedWith(
                                    compareBy<Session>(
                                        { !isNeedsYou(it) },
                                        { it.key.path !in pinnedSessionPaths },
                                        { it.foldedState.priority },
                                        { -(updatedMs[it.key] ?: 0L) },
                                    ),
                                ),
                            )
                        }
                        .sortedWith(
                            compareBy<AgentWorktreeGroup>(
                                { wt -> wt.sessions.none(::isNeedsYou) },
                                { wt -> wt.sessions.none { it.key.path in pinnedSessionPaths } },
                                { wt -> wt.sessions.minOfOrNull { it.foldedState.priority } ?: Int.MAX_VALUE },
                            ),
                        )
                    AgentRepoGroup(repoLabel = repoLabel, worktrees = worktrees)
                }
                .sortedWith(
                    compareBy<AgentRepoGroup>(
                        { repo -> repo.worktrees.none { wt -> wt.sessions.any(::isNeedsYou) } },
                        { repo -> repo.worktrees.none { wt -> wt.sessions.any { it.key.path in pinnedSessionPaths } } },
                        { repo -> repo.worktrees.minOfOrNull { wt -> wt.sessions.minOfOrNull { it.foldedState.priority } ?: Int.MAX_VALUE } ?: Int.MAX_VALUE },
                        { it.repoLabel.lowercase() },
                    ),
                )
            MachineAgentTree(
                machineId = machineId,
                machineName = machine?.displayName ?: machineId,
                online = machine?.online ?: machineSessions.any { it.isLive },
                repos = repoGroups,
                totalSessions = machineSessions.size,
                needsYouCount = machineSessions.count(::isNeedsYou),
                workingCount = machineSessions.count { it.foldedState == AgentState.Working },
            )
        }
        .sortedWith(
            compareByDescending<MachineAgentTree> { it.needsYouCount }
                .thenByDescending { tree -> tree.repos.any { r -> r.worktrees.any { w -> w.sessions.any { it.key.path in pinnedSessionPaths } } } }
                .thenByDescending { it.workingCount }
                .thenByDescending { it.online }
                .thenBy { it.machineName.lowercase() },
        )
}

private fun Item.isRenderableImage(): Boolean {
    val payload = image ?: return false
    return kind == "image" && (payload.data.isNotBlank() || payload.lazy == true)
}

private data class AttachedUserPhotos(
    val count: Int,
    val imageItemIds: List<String>,
    val payloads: Map<String, ImagePayload>,
    val absorbedIndices: List<Int>,
)

private fun collectAttachedUserPhotos(sorted: List<Item>, index: Int, raw: String): AttachedUserPhotos {
    val paths = PhotoMessage.echoedPaths(raw)
    if (paths.isEmpty() && !PhotoMessage.hasImageBlock(raw)) {
        return AttachedUserPhotos(0, emptyList(), emptyMap(), emptyList())
    }
    fun isUserImage(i: Int) = sorted.getOrNull(i)?.let {
        it.role == "user" && it.kind == "image" && it.toolUseId == null
    } == true
    val indices = mutableListOf<Int>()
    var before = index - 1
    while (isUserImage(before)) { indices += before; before-- }
    indices.reverse()
    var after = index + 1
    while (isUserImage(after)) { indices += after; after++ }

    val renderableItems = indices.mapNotNull { idx -> sorted[idx].takeIf { it.isRenderableImage() } }
    val count = if (paths.isNotEmpty()) paths.size else indices.size
    return AttachedUserPhotos(
        count = count,
        imageItemIds = renderableItems.map { it.id },
        payloads = renderableItems.mapNotNull { item -> item.image?.let { item.id to it } }.toMap(),
        absorbedIndices = indices,
    )
}

/**
 * Projects raw wire items + optimistic local bubbles into UI rows while enforcing Super Rule 2:
 * tool calls, thinking, and folded runs collapse into a single summary row by default.
 */
fun projectTranscriptRows(
    items: List<Item>,
    optimistic: List<OptimisticMessage>,
): List<TranscriptRow> {
    if (items.isEmpty() && optimistic.isEmpty()) return emptyList()
    val rows = ArrayList<TranscriptRow>(items.size + optimistic.size)
    val pendingSteps = mutableListOf<ToolStepSummary>()

    fun flushTools() {
        if (pendingSteps.isEmpty()) return
        // A folded replay uses fold:<first item id>. Keep the same disclosure while the live turn settles.
        val first = pendingSteps.first()
        val anchor = if (first.record?.kind == "fold") first.id.removePrefix("fold:") else first.id
        rows += TranscriptRow.ToolGroupRow(stableId = "tools-$anchor", steps = pendingSteps.toList())
        pendingSteps.clear()
    }

    // Keep withdrawn entries for echo reconciliation below, never for rendering, starring or photo grouping.
    val hidden = WithdrawnMessages.hiddenItemIds(items)
    val visible = if (hidden.isEmpty()) items else items.filterNot { it.id in hidden }
    val sorted = withoutFoldedCopies(inTranscriptOrder(visible))
    val attachedPhotosByTextIndex = HashMap<Int, AttachedUserPhotos>()
    val absorbedImageIndices = HashSet<Int>()
    var legacySupervisionByIndex: HashMap<Int, Injected>? = null
    for (index in sorted.indices) {
        val item = sorted[index]
        if (item.role == "user" && item.kind == "text") {
            if (item.isSpatialSupervisionNotice()) continue
            val legacy = legacySupervisionNoticeOf(item)
            if (legacy != null) {
                (legacySupervisionByIndex ?: HashMap<Int, Injected>().also { legacySupervisionByIndex = it })[index] = legacy
                continue
            }
            val attached = collectAttachedUserPhotos(sorted, index, item.text.orEmpty())
            if (attached.count > 0 || attached.absorbedIndices.isNotEmpty()) {
                attachedPhotosByTextIndex[index] = attached
                absorbedImageIndices.addAll(attached.absorbedIndices)
            }
        }
    }

    for (index in sorted.indices) {
        val item = sorted[index]
        // A public update without any adjacent work is a reply in its own right. A later action will
        // fold it into the disclosure, and the star eligibility rule below still excludes narration.
        val publicUpdate = item.kind == "text" && item.role == "assistant" && item.narration == true &&
            item.codexHeartbeatQuiet != true && pendingSteps.isEmpty() &&
            sorted.getOrNull(index + 1).let { it == null || it.kind == "notice" || it.role == "user" && it.kind == "text" }
        if (!publicUpdate && item.isSpatialWork()) {
            item.spatialWorkStep()?.let(pendingSteps::add)
            continue
        }
        when (item.kind) {
            "text", "notice", "recap" -> {
                val isUser = item.role == "user"
                val legacyNotice = legacySupervisionByIndex?.get(index)
                if (item.isSpatialSupervisionNotice() || legacyNotice != null) {
                    flushTools()
                    val displayLine = if (legacyNotice != null) {
                        ProtocolCompatibility.stripSupervisionTags(legacyNotice.line).trim()
                    } else {
                        item.spatialSupervisionDisplayLine()
                    }
                    rows += TranscriptRow.SupervisionRow(item.id, displayLine)
                    continue
                }
                val raw = item.text.orEmpty()
                val shown = if (isUser && item.kind == "text") PhotoMessage.shown(raw) else null
                val body = (shown?.text ?: raw).trim()
                val attached = attachedPhotosByTextIndex[index]
                val imageCount = attached?.count ?: 0
                if (body.isEmpty() && imageCount == 0) continue
                flushTools()
                val starEligible = item.kind == "text" &&
                    item.role in setOf("user", "assistant") &&
                    item.effectiveSpatialInjected() == null &&
                    item.wake != true &&
                    item.narration != true &&
                    !item.id.startsWith("realtime-")
                rows += TranscriptRow.MessageRow(
                    stableId = item.id,
                    isUser = isUser,
                    text = body,
                    timestamp = item.ts,
                    imageCount = imageCount,
                    imageItemIds = attached?.imageItemIds.orEmpty(),
                    inlineImagePayloads = attached?.payloads.orEmpty(),
                    itemId = item.id,
                    itemRole = item.role,
                    senderName = item.from?.trim()?.takeIf(String::isNotEmpty),
                    sourceFingerprint = item.sourceFingerprint,
                    fullSize = item.fullSize,
                    starEligible = starEligible,
                )
            }
            "image" -> {
                if (index in absorbedImageIndices || !item.isRenderableImage()) continue
                val payload = item.image ?: continue
                flushTools()
                rows += TranscriptRow.MessageRow(
                    stableId = item.id,
                    isUser = item.role == "user",
                    text = "",
                    timestamp = item.ts,
                    imageCount = 1,
                    imageItemIds = listOf(item.id),
                    inlineImagePayloads = mapOf(item.id to payload),
                )
            }
            else -> Unit
        }
    }
    flushTools()

    if (optimistic.isNotEmpty()) {
        val echoedIds = HashSet<String>(items.size * 2)
        for (item in items) {
            collectEchoedClientIds(item, echoedIds)
        }
        for (msg in optimistic) {
            if (msg.clientMessageId in echoedIds) continue
            rows += TranscriptRow.MessageRow(
                stableId = "opt-${msg.clientMessageId}",
                isUser = true,
                text = msg.text,
                optimisticStatus = msg.status,
                deliveryUnconfirmed = msg.error == "no_receipt",
                imageCount = msg.photoPaths.size,
            )
        }
    }
    return rows
}

/**
 * Canonical echoed client-message IDs extracted from an authoritative transcript [item], shared by
 * transcript deduplication, live/backlog echo reconciliation, and delivery guards.
 */
internal fun collectEchoedClientIds(item: Item, target: MutableSet<String>) {
    item.clientMsgId?.trim()?.takeIf(String::isNotEmpty)?.let(target::add)
    if (item.role == "user" && item.id.isNotBlank()) {
        target.add(item.id.trim())
    }
}

data class SpatialApprovalReceipt(
    val sessionKey: SessionKey,
    val interactionId: String,
    val kind: Kind,
    val edited: Boolean = false,
    val senderLabel: String? = null,
    val denyReason: String? = null,
) {
    enum class Kind { Allowed, AlwaysAllowed, Denied }
}

/** Keep a visible review on its current request, or advance after the hub removes it. */
internal fun SpatialUiState.withPendingInteractions(pending: List<Interaction>): SpatialUiState {
    val prunedResets = if (interactionAckResetGenerations.isEmpty()) {
        interactionAckResetGenerations
    } else {
        val activeKeys = pending.mapTo(HashSet(pending.size)) {
            persona.core.domain.tasks.SessionReviewPresentation.occurrenceKey(it)
        }
        interactionAckResetGenerations.filterKeys { it in activeKeys }
    }
    val next = copy(
        pendingInteractions = pending,
        interactionAckResetGenerations = prunedResets,
    )
    val reviewer = subwindowMode as? SubwindowMode.NeedsYouReviewer ?: return next
    val actionable = next.actionableInteractions
    val current = actionable.firstOrNull { it.id == reviewer.interactionId } ?: actionable.firstOrNull()
    return next.copy(
        subwindowMode = SubwindowMode.NeedsYouReviewer(current?.id),
        selectedAgentSessionKey = current?.sessionKey ?: selectedAgentSessionKey,
    )
}
