package persona.spacepro.state

import android.content.Context
import android.net.Network
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.OkHttpClient
import okhttp3.Request
import persona.core.contracts.Endpoint
import persona.core.contracts.HubScope
import persona.core.contracts.InboxFolderBy
import persona.core.contracts.InboxSuggestion
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.MetricSample
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.ItemsErrorKind
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.contracts.api.PairingStage
import persona.core.contracts.api.SshHostKey
import persona.core.demo.DemoHub
import persona.core.demo.fromAssets
import persona.core.hub.HttpChatComposerService
import persona.core.hub.HttpExtensionManagement
import persona.core.hub.HttpInboxActionsTransport
import persona.core.hub.HttpInboxAssistantTransport
import persona.core.hub.HttpMessageTransport
import persona.core.hub.HttpReviewApi
import persona.core.hub.HttpTasksApi
import persona.core.hub.HubChatTransport
import persona.core.hub.HubConnectionConfig
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HubNetwork
import persona.core.hub.HubPairingClient
import persona.core.hub.HubRoute
import persona.core.hub.HubTerminalTransport
import persona.core.hub.HubUrlSigner
import persona.core.hub.HubWebViewAuth
import persona.core.hub.OkHttpHubConnection
import persona.core.hub.PairedHub
import persona.spacepro.BuildConfig
import persona.spacepro.R
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.pairing.PairingInputParser
import persona.spacepro.pairing.ParsedPairingInput
import persona.spacepro.pairing.SpaceProPasswordLogin
import persona.spacepro.platform.SpatialNetworkClassifier
import persona.spacepro.platform.SpatialNetworkSnapshotProvider
import persona.spacepro.platform.SpatialSystemConnectivityMonitor
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.tunnel.SpaceProSshTunnel
import persona.spacepro.ui.SpatialImageCache
import java.time.Instant
import java.time.ZoneId
import java.util.UUID
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong

/**
 * Coordinates local hub discovery, QR/link/password pairing, SSH tunnel routing, Demo & Live Hub
 * activation/teardown, snapshot reconciliation, and secure hub credential persistence.
 *
 * Lock ordering invariant: ALWAYS acquires `runtime.hubStorageLock` before `runtime.terminalGridsLock`.
 */
internal class SpatialConnectionCoordinator(
    private val runtime: SpatialHubRuntime,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val sshTunnel: SpaceProSshTunnel,
    private val photoCoordinator: SpatialPhotoCoordinator,
    private val approvalCoordinator: SpatialApprovalAndReviewCoordinator,
    private val terminalCoordinator: SpatialTerminalCoordinator,
    private val parityCoordinator: SpatialParityCoordinator,
    private val knowledgeAndFilesCoordinator: SpatialKnowledgeAndFilesCoordinator,
    private val knowledgeCoordinator: SpatialKnowledgeCoordinator? = null,
    private val extensionsCoordinator: SpatialExtensionsCoordinator? = null,
    private val extensionMarketsCoordinator: SpatialExtensionMarketsCoordinator? = null,
    private val todosCoordinator: SpatialTodosCoordinator? = null,
    private val inboxCoordinator: SpatialInboxCoordinator? = null,
    private val sessionGitWriteCoordinator: SpatialSessionGitWriteCoordinator? = null,
    private val transcriptMutationsCoordinator: SpatialTranscriptMutationsCoordinator? = null,
    private val assistantThreadsCoordinator: SpatialAssistantThreadsCoordinator? = null,
    private val assistantMemoryCoordinator: SpatialAssistantMemoryCoordinator? = null,
    private val assistantRoutinesCoordinator: SpatialAssistantRoutinesCoordinator? = null,
    private val assistantModelsCoordinator: SpatialAssistantModelsCoordinator? = null,
    private val assistantGovernanceCoordinator: SpatialAssistantGovernanceCoordinator? = null,
    private val defaultManagerDiscovery: SpatialDefaultManagerDiscovery? = null,
    private val savedPromptsCoordinator: SpatialSavedPromptsCoordinator,
    private val starredMessagesCoordinator: SpatialStarredMessagesCoordinator,
    private val agentLifecycleCoordinator: SpatialAgentLifecycleCoordinator,
    private val agentModesCoordinator: SpatialAgentModesCoordinator,
    private val terminalPanesCoordinator: SpatialTerminalPanesCoordinator,
    private val worktreesCoordinator: SpatialWorktreesCoordinator? = null,
    private val swarmBoardCoordinator: SpatialSwarmBoardCoordinator,
    private val machineMetricsCoordinator: SpatialMachineMetricsCoordinator,
    private val machineManagementCoordinator: SpatialMachineManagementCoordinator? = null,
    private val computerPairingCoordinator: SpatialComputerPairingCoordinator? = null,
    private val portPreviewCoordinator: SpatialPortPreviewCoordinator? = null,
    private val serverSettingsCoordinator: SpatialServerSettingsCoordinator,
    private val messageSendCoordinator: SpatialMessageSendCoordinator,
    private val sessionStreamCoordinator: SpatialSessionStreamCoordinator,
    private val onPrepareCancelVoiceLocked: () -> Long,
    private val onFinalizeCancelVoice: (Long) -> Unit,
    private val onEnsureTerminalPreview: (SessionKey, Long?, Boolean) -> Unit,
    private val onRefreshSessionReview: (SessionKey) -> Unit,
) {
    private val pairing = PairingJobs(runtime.hubStorageLock)
    private val disconnectCoalescer = DisconnectPersistenceCoalescer()
    private val recoveryGate = PairingRecoveryGate()
    private var pendingExternalPairing: ParsedPairingInput? = null
    private var pendingDegradedRosterReset: Boolean = false
    private var activeStartupRestoreSeq: Long = -1L
    private var activeQrLookupSeq: Long? = null
    private var deferredStartupRestoreContext: Context? = null
    private var deferredRestorePendingAfterPairing: Boolean = false
    private var deferredRestorePendingAfterDismiss: Boolean = false
    private var deferredColdStartVoiceContext: Context? = null
    private var deferredColdStartVoiceHandler: ((Context, () -> Boolean) -> Unit)? = null
    private var deferredColdStartVoiceEpoch: Long = 0L
    private var recoveryAttemptSeq: Long = 0L
    private var activeRecoverySeq: Long? = null
    private var localProbeJob: Job? = null
    private var noticeCollectorJob: Job? = null
    private var connectionStateJob: Job? = null
    private var connectionStateCollectorSeq: Long = 0L
    private var socketHelloJob: Job? = null
    private var routeStateJob: Job? = null
    private var featureStateJob: Job? = null
    private var tunnelStatusJob: Job? = null
    private var snapshotRefreshJob: Job? = null
    private var beforeImageRecheckJob: Job? = null
    private var deferredClearGuardRecheckJob: Job? = null
    private var deferredClearGuardInFlight: Boolean = false
    private var deferredClearGuardRetryCount: Int = 0
    private var deferredClearGuardTrackedEpoch: Long = -1L
    private var snapshotSeq: Long = 0L
    @Volatile
    internal var beforeImageRecheckDelayMsForTest: Long = SpatialHubRuntime.BEFORE_IMAGE_GUARD_TTL_MS + 50L
    @Volatile
    internal var deferredClearGuardRetryDelaysMsForTest: List<Long> = listOf(0L, 2_000L, 8_000L)
    @Volatile
    internal var onDeferredClearGuardRecheckForTest: ((Long) -> Unit)? = null
    @Volatile
    internal var liveSnapshotRefreshOverrideForTest: (suspend (Long) -> Boolean)? = null

    init {
        // R50-P2-10 / R51-P2-8 / R52-P1-4: When default-manager ownership re-establishes for a manager with a
        // deferred ownerless clear guard, schedule a bounded, deduplicated snapshot refresh with backoff WITHOUT
        // consuming the deferred marker until a matching non-invalidated snapshot commits (preventing infinite loops
        // if /sessions fails repeatedly with HTTP 500 while parity discovery succeeds!).
        defaultManagerDiscovery?.addOwnershipObservedObserver { observedGen, observedMgr ->
            if (runtime.lifecycleGen != observedGen) return@addOwnershipObservedObserver
            if (runtime.activeLiveConnection == null &&
                onDeferredClearGuardRecheckForTest == null &&
                liveSnapshotRefreshOverrideForTest == null
            ) return@addOwnershipObservedObserver
            if (!runtime.hasDeferredInvalidatedClearGuardForManagerLocked(observedMgr)) return@addOwnershipObservedObserver
            val epoch = runtime.deferredInvalidatedClearGuardEpochLocked()
            if (deferredClearGuardTrackedEpoch != epoch) {
                deferredClearGuardTrackedEpoch = epoch
                deferredClearGuardRetryCount = 0
            }
            if (deferredClearGuardInFlight || deferredClearGuardRecheckJob?.isActive == true) {
                return@addOwnershipObservedObserver
            }
            val delays = deferredClearGuardRetryDelaysMsForTest
            if (deferredClearGuardRetryCount >= delays.size) {
                return@addOwnershipObservedObserver
            }
            val delayMs = delays[deferredClearGuardRetryCount]
            deferredClearGuardRetryCount += 1
            val hook = onDeferredClearGuardRecheckForTest
            if (hook != null) {
                hook(observedGen)
            } else {
                deferredClearGuardInFlight = true
                deferredClearGuardRecheckJob?.cancel()
                val recheckJob = (runtime.hubCoroutineScope ?: defaultScope).launch(start = kotlinx.coroutines.CoroutineStart.LAZY) {
                    if (delayMs > 0L) delay(delayMs)
                    val shouldRun = synchronized(runtime.hubStorageLock) {
                        runtime.lifecycleGen == observedGen &&
                            (runtime.activeLiveConnection != null || liveSnapshotRefreshOverrideForTest != null) &&
                            runtime.hasDeferredInvalidatedClearGuardForManagerLocked(observedMgr)
                    }
                    if (shouldRun) {
                        val done = CompletableDeferred<Boolean>()
                        requestLiveSnapshotRefresh(expectedHubGen = observedGen) { ok ->
                            done.complete(ok)
                        }
                        done.await()
                    }
                }
                deferredClearGuardRecheckJob = recheckJob
                recheckJob.invokeOnCompletion {
                    synchronized(runtime.hubStorageLock) {
                        if (deferredClearGuardRecheckJob === recheckJob) {
                            deferredClearGuardRecheckJob = null
                            deferredClearGuardInFlight = false
                        }
                    }
                }
                recheckJob.start()
            }
        }
    }
    // Dedicated leaf locks/mutex keep main-thread lifecycle & connectivity callbacks completely off hubStorageLock.
    // Strict acyclic lock order: networkApplyMutex -> hubStorageLock -> networkRefreshLock; foregroundApplyLock is leaf.
    private val foregroundApplyLock = Any()
    private val networkRefreshLock = Any()
    private val networkApplyMutex = Mutex()
    private var networkRefreshJob: Job? = null
    private val networkRefreshSeq = AtomicLong(0L)
    @Volatile
    private var lastKnownNetwork: HubNetwork = HubNetwork(
        id = SpatialNetworkClassifier.FALLBACK_NETWORK_ID,
        available = true,
    )
    @Volatile
    private var lastKnownForeground: Boolean = true
    private val systemNetworkCallbackRegistered = AtomicBoolean(false)
    private val defaultSnapshotProvider = SpatialNetworkSnapshotProvider(SpatialSystemConnectivityMonitor::snapshotNetworkFor)
    @Volatile internal var networkSnapshotProvider: SpatialNetworkSnapshotProvider = defaultSnapshotProvider
    @Volatile internal var networkRefreshDispatcher: CoroutineDispatcher = Dispatchers.IO
    @Volatile internal var networkUpdateSinkForTest: ((HubNetwork) -> Unit)? = null
    @Volatile internal var foregroundUpdateSinkForTest: ((Boolean, Boolean) -> Unit)? = null
    @Volatile internal var activeConnectionIdentityOverrideForTest: (() -> Any?)? = null
    @Volatile internal var machinesSnapshotFetcherForTest: (suspend (OkHttpHubConnection, persona.core.hub.HubRoute?) -> List<Machine>)? = null
    @Volatile internal var liveSocketGenerationOverrideForTest: (() -> Long?)? = null
    @Volatile internal var liveRouteOverrideForTest: (() -> HubRoute?)? = null

    private val localProbeHttp: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(2_500, TimeUnit.MILLISECONDS)
            .readTimeout(2_500, TimeUnit.MILLISECONDS)
            .followRedirects(false)
            .followSslRedirects(false)
            .build()
    }

    private data class Quadruple<A, B, C, D>(val a: A, val b: B, val c: C, val d: D)

    private data class SessionsFetchBaselines(
        val fullSnapshotOrderSeq: Long,
        val startEventSeq: Long,
        val startLocalPickSeqs: Map<SessionKey, Long>,
        val startMs: Long,
        val startObservedDefaultManager: String?,
        val startObservedDefaultEpoch: Long,
        val startDefaultOwnershipInvalidated: Boolean,
    )

    internal data class TeardownResources(
        val demoHub: DemoHub?,
        val liveConnection: OkHttpHubConnection?,
        val voiceCutoffToken: Long,
        val portOpener: java.io.Closeable? = null,
    )

    private data class LiveHubActivation(
        val generation: Long,
        val connection: OkHttpHubConnection,
        val previousResources: TeardownResources,
    )

    internal data class SnapshotReconcileResult(
        val newlySelectedAssistant: SessionKey?,
        val departedSubscriptions: SubscriptionWireDelta?,
        val reviewerChanged: Boolean,
        val nextReviewerKey: SessionKey?,
        val sessionsToSubscribe: List<SessionKey>,
        val terminalsToResubscribe: List<SessionKey>,
        val confirmedRemovalKeys: List<SessionKey> = emptyList(),
        val promotedTerminalKeys: List<SessionKey> = emptyList(),
        val applied: Boolean = true,
        val deferredPortsSessions: List<Session>? = null,
        val deferredPortsRemovals: Set<SessionKey>? = null,
    ) {
        /** Summary-only diagnostic representation redacting deferred session rows and titles (`P2-11(R23)`). */
        override fun toString(): String =
            "SnapshotReconcileResult(applied=$applied, reviewerChanged=$reviewerChanged, " +
                "toSubscribe=${sessionsToSubscribe.size}, terminals=${terminalsToResubscribe.size}, " +
                "removed=${confirmedRemovalKeys.size}, promoted=${promotedTerminalKeys.size}, " +
                "deferredPorts=${deferredPortsSessions?.size ?: 0})"
    }

    fun reconnectHub() {
        val recreated: LiveHubActivation? = synchronized(runtime.hubStorageLock) {
            if (!runtime.terminalHttpIncompatible) {
                null
            } else {
                val currentLiveHubId = (state.value.workspaceMode as? WorkspaceMode.Live)?.hubId ?: runtime.activeHubId
                val hubId = runtime.activeHubId
                val address = runtime.activeHubUrl
                val token = runtime.activeToken
                if (hubId != null && address != null && token != null) {
                    val recovery = if (currentLiveHubId == hubId) {
                        messageSendCoordinator.captureComposerRecoveryLocked(
                            currentState = state.value,
                            fromHubGen = runtime.lifecycleGen,
                        )
                    } else {
                        null
                    }
                    connectLiveHubLocked(
                        hubId = hubId,
                        address = address,
                        token = token,
                        fingerprint = runtime.activeFingerprint,
                        deviceId = runtime.activeDeviceId,
                        candidates = runtime.activeCandidates,
                        systemOrigins = runtime.activeSystemOrigins,
                        landOnAssistant = false,
                        composerRecovery = recovery,
                    )
                } else {
                    val stored = runtime.appContext?.let { SecureHubStore.load(it) }
                    if (stored != null) {
                        val samePairingIdentity = currentLiveHubId == stored.hubId &&
                            (runtime.activeToken == null || stored.token == runtime.activeToken)
                        val recovery = if (samePairingIdentity) {
                            messageSendCoordinator.captureComposerRecoveryLocked(
                                currentState = state.value,
                                fromHubGen = runtime.lifecycleGen,
                            )
                        } else {
                            null
                        }
                        connectLiveHubLocked(
                            hubId = stored.hubId,
                            address = stored.address,
                            token = stored.token,
                            fingerprint = stored.fingerprint,
                            deviceId = stored.deviceId,
                            candidates = stored.candidates,
                            systemOrigins = stored.systemOrigins,
                            landOnAssistant = false,
                            composerRecovery = recovery,
                        )
                    } else {
                        null
                    }
                }
            }
        }
        if (recreated != null) {
            onFinalizeCancelVoice(recreated.previousResources.voiceCutoffToken)
            recreated.previousResources.demoHub?.close()
            recreated.previousResources.liveConnection?.close()
            portPreviewCoordinator?.closeAsync(recreated.previousResources.portOpener)
            activateLiveConnectionIfCurrent(recreated)
            return
        }
        refreshSystemNetwork()
        runtime.activeLiveConnection?.reconnect()
    }

    fun setSystemNetworkCallbackRegistered(registered: Boolean) {
        systemNetworkCallbackRegistered.set(registered)
    }

    val isSystemNetworkCallbackRegistered: Boolean
        get() = systemNetworkCallbackRegistered.get()

    fun onAppForegroundChanged(foreground: Boolean, wake: Boolean) {
        val connection = synchronized(foregroundApplyLock) {
            lastKnownForeground = foreground
            val conn = runtime.activeLiveConnection
            conn?.setForeground(foreground)
            conn
        }
        foregroundUpdateSinkForTest?.invoke(foreground, wake)
        synchronized(runtime.hubStorageLock) {
            computerPairingCoordinator?.reconcilePollingVisibilityLocked(foreground = foreground)
        }
        if (wake) {
            connection?.onWake()
        }
    }

    fun refreshSystemNetwork(lostNetwork: Network? = null) {
        val app = runtime.appContext
        val provider = networkSnapshotProvider
        if (app == null && provider === defaultSnapshotProvider) return
        val dispatcher = networkRefreshDispatcher
        val seq = synchronized(networkRefreshLock) {
            networkRefreshJob?.cancel()
            networkRefreshJob = null
            networkRefreshSeq.incrementAndGet()
        }
        val launched = defaultScope.launch(dispatcher) {
            val (expectedGen, expectedConn, expectedIdentity) = synchronized(runtime.hubStorageLock) {
                if (networkRefreshSeq.get() != seq) return@launch
                Triple(
                    runtime.lifecycleGen,
                    runtime.activeLiveConnection,
                    activeConnectionIdentityOverrideForTest?.invoke() ?: runtime.activeLiveConnection,
                )
            }
            val candidates = expectedConn?.allCandidates()?.map { it.url }.orEmpty()
            val snapshot = runCatching { provider.capture(app, candidates, lostNetwork) }
                .onFailure { if (it is CancellationException) throw it }
                .getOrNull()
                ?: return@launch
            currentCoroutineContext().ensureActive()
            // Serialize commit + OkHttpHubConnection.updateNetwork outside hubStorageLock so a preempted
            // stale refresh can never overwrite a fresher snapshot on the socket.
            networkApplyMutex.withLock {
                val targetConn = synchronized(runtime.hubStorageLock) {
                    if (!isActive || networkRefreshSeq.get() != seq || runtime.lifecycleGen != expectedGen) {
                        return@withLock
                    }
                    val currentIdentity = activeConnectionIdentityOverrideForTest?.invoke() ?: runtime.activeLiveConnection
                    if (expectedIdentity != null && currentIdentity !== expectedIdentity) {
                        return@withLock
                    }
                    lastKnownNetwork = snapshot
                    runtime.activeLiveConnection?.takeIf { it === expectedConn }
                }
                networkUpdateSinkForTest?.invoke(snapshot)
                targetConn?.updateNetwork(snapshot)
            }
        }
        synchronized(networkRefreshLock) {
            if (networkRefreshSeq.get() == seq) {
                networkRefreshJob = launched
            } else {
                launched.cancel()
            }
        }
    }

    internal fun lastKnownNetworkForTest(): HubNetwork = lastKnownNetwork
    internal fun lastKnownForegroundForTest(): Boolean = lastKnownForeground
    internal fun networkRefreshJobForTest(): Job? = synchronized(networkRefreshLock) { networkRefreshJob }
    internal fun advanceNetworkRefreshSeqForTest(): Long = networkRefreshSeq.incrementAndGet()
    internal fun advanceLifecycleGenForTest(): Long = synchronized(runtime.hubStorageLock) {
        runtime.lifecycleGen += 1L
        runtime.lifecycleGen
    }

    /**
     * R53-P2-14: Resets bounded deferred clear-guard retry state on WebSocket reconnect so a previously exhausted
     * retry window never suppresses post-reconnect ownership recovery. Caller MUST hold [runtime.hubStorageLock].
     */
    internal fun resetDeferredClearGuardRetryOnReconnectLocked(hubGen: Long) {
        if (runtime.lifecycleGen != hubGen) return
        deferredClearGuardRecheckJob?.cancel()
        deferredClearGuardRecheckJob = null
        deferredClearGuardInFlight = false
        deferredClearGuardRetryCount = 0
        deferredClearGuardTrackedEpoch = -1L
    }

    /**
     * R53-P2-15: Ensures a bounded post-TTL snapshot refresh is armed when a temporarily absent session returns via
     * WebSocket before [SpatialHubRuntime.BEFORE_IMAGE_GUARD_TTL_MS] with a stale pre-clear pick. Caller MUST hold
     * [runtime.hubStorageLock].
     */
    internal fun scheduleBeforeImageRecheckIfNeededLocked(hubGen: Long) {
        if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection == null) return
        if (beforeImageRecheckJob?.isActive == true) return
        val childScope = runtime.hubCoroutineScope ?: defaultScope
        val delayMs = beforeImageRecheckDelayMsForTest
        beforeImageRecheckJob = childScope.launch {
            delay(delayMs)
            requestLiveSnapshotRefresh(expectedHubGen = hubGen)
        }
    }

    fun requestLiveSnapshotRefresh(
        expectedHubGen: Long? = null,
        onComplete: ((Boolean) -> Unit)? = null,
    ) {
        val completedOnce = AtomicBoolean(false)
        val notifyOnce: (Boolean) -> Unit = { ok ->
            if (completedOnce.compareAndSet(false, true)) {
                onComplete?.invoke(ok)
            }
        }
        val launched = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return@synchronized false
            val hubGen = runtime.lifecycleGen
            val liveConnState = (state.value.workspaceMode as? WorkspaceMode.Live)?.connectionState
            val isTerminalLive = runtime.terminalHttpIncompatible ||
                liveConnState == ConnectionState.Revoked ||
                liveConnState == ConnectionState.AppTooOld ||
                liveConnState == ConnectionState.HubTooOld ||
                runtime.activeLiveConnection?.state?.value == ConnectionState.Revoked
            if (isTerminalLive) return@synchronized false
            val childScope = runtime.hubCoroutineScope ?: defaultScope
            val overrideRefresh = liveSnapshotRefreshOverrideForTest
            val connection = runtime.activeLiveConnection
            val hubScope = runtime.activeHubScope
            val chatTransport = runtime.activeChatTransport
            val messageTransport = runtime.activeMessageTransport as? HttpMessageTransport
            val terminalTransport = runtime.activeTerminalTransport as? HubTerminalTransport
            val inboxTransport = runtime.activeInboxTransport as? HttpInboxAssistantTransport
            if (overrideRefresh == null && (
                    connection == null ||
                        hubScope == null ||
                        chatTransport == null ||
                        messageTransport == null ||
                        terminalTransport == null ||
                        inboxTransport == null
                    )
            ) {
                return@synchronized false
            }
            snapshotRefreshJob?.cancel()
            // R54-P2-10: Share the single production coroutine launcher and `invokeOnCompletion` guard across both
            // live transport fetches and test-injected fetch overrides!
            val job = childScope.launch {
                var succeeded = false
                try {
                    succeeded = if (overrideRefresh != null) {
                        overrideRefresh(hubGen)
                    } else {
                        refreshLiveSnapshot(
                            hubGen = hubGen,
                            connection = connection!!,
                            hubScope = hubScope!!,
                            childScope = childScope,
                            chatTransport = chatTransport!!,
                            messageTransport = messageTransport!!,
                            terminalTransport = terminalTransport!!,
                            inboxTransport = inboxTransport!!,
                        )
                    }
                } finally {
                    notifyOnce(succeeded)
                }
            }
            // R53-P2-13: Guarantee `onComplete` fires even if `job` is canceled BEFORE entering its coroutine body,
            // so `deferredClearGuardRecheckJob`'s `done.await()` can never hang and wedge `deferredClearGuardInFlight`!
            job.invokeOnCompletion {
                notifyOnce(false)
            }
            snapshotRefreshJob = job
            true
        }
        if (!launched) {
            notifyOnce(false)
        }
    }

    suspend fun prepareWebViewSession(
        hubUrl: String,
        fallbackToken: String,
        forceRefresh: Boolean = false,
    ): HubWebViewAuth.WebViewAuthSession? {
        val trimmedToken = fallbackToken.trim().takeIf(String::isNotEmpty) ?: return null
        val webAuth = synchronized(runtime.hubStorageLock) { runtime.activeWebViewAuth }
        return if (webAuth != null) {
            webAuth.prepareSession(hubUrl, trimmedToken, forceRefresh = forceRefresh)
        } else {
            HubWebViewAuth.WebViewAuthSession(token = trimmedToken, tokenId = null, isDedicatedWebToken = false)
        }
    }

    suspend fun signHubResourceUrl(target: String, fresh: Boolean = false): String? =
        synchronized(runtime.hubStorageLock) { runtime.activeUrlSigner }?.signOrNull(target, fresh = fresh)

    fun probeLocalMacHub(
        endpoint: String = SpatialAppController.DEFAULT_LOCAL_HUB_URL,
        expectedGeneration: Long? = null,
        requireUnpaired: Boolean = false,
    ) {
        val normalized = PairingInputParser.normalizeUrl(endpoint)
            ?.takeIf(PairingInputParser::isLoopbackUrl)
            ?: return
        var jobToStart: Job? = null
        synchronized(runtime.hubStorageLock) {
            if (state.value.workspaceMode is WorkspaceMode.Live) return
            if (requireUnpaired && state.value.workspaceMode !is WorkspaceMode.Unpaired) return
            if (expectedGeneration != null && runtime.lifecycleGen != expectedGeneration) return
            localProbeJob?.cancel()
            val expectedGen = runtime.lifecycleGen
            state.update { current ->
                current.copy(
                    localHubProbe = current.localHubProbe.copy(
                        probing = true,
                        endpoint = normalized,
                        lastError = null,
                    ),
                )
            }
            val lazyJob = defaultScope.launch(Dispatchers.IO, start = kotlinx.coroutines.CoroutineStart.LAZY) {
                val result = runCatching {
                    val req = Request.Builder().url("$normalized/api/v1/health").get().build()
                    localProbeHttp.newCall(req).execute().use { resp ->
                        if (!resp.isSuccessful) {
                            throw IllegalStateException("http_${resp.code}")
                        }
                        val bodyText = resp.body?.string().orEmpty()
                        SpatialHubEndpoints.parseLocalHealthPayload(normalized, bodyText)
                    }
                }
                synchronized(runtime.hubStorageLock) {
                    if (!isActive || runtime.lifecycleGen != expectedGen) return@launch
                    if (state.value.workspaceMode is WorkspaceMode.Live) return@launch
                    if (requireUnpaired && state.value.workspaceMode !is WorkspaceMode.Unpaired) return@launch
                    val nextProbe = result.getOrElse { err ->
                        LocalHubProbeState(
                            probing = false,
                            detected = false,
                            endpoint = normalized,
                            lastError = SpatialErrorFormatting.formatUserFacingError(err, state.value.selectedLanguageTag),
                        )
                    }
                    state.update { it.copy(localHubProbe = nextProbe) }
                }
            }
            localProbeJob = lazyJob
            jobToStart = lazyJob
        }
        jobToStart?.start()
    }

    fun connectDetectedLocalHub(context: Context) {
        val app = context.applicationContext
        runtime.appContext = app
        val current = state.value
        val capturedRawLink = current.pairingLinkInput
        val capturedRawToken = current.pairingTokenInput
        val link = capturedRawLink.trim()
        val token = capturedRawToken.trim()
        val probeEndpoint = current.localHubProbe.endpoint.ifBlank { SpatialAppController.DEFAULT_LOCAL_HUB_URL }
        val probedHubId = current.localHubProbe.hubId?.trim()?.takeIf(String::isNotEmpty)
        val (gen, reqSeq) = synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen to recoveryGate.nextRequestSeq()
        }
        val probeKey = SpatialHubRosterPolicy.normalizeAllowedRoute(probeEndpoint)
            ?.let(SpatialHubRosterPolicy::routeDedupeKey)
        val parsedMatchingLink = link.takeIf(String::isNotEmpty)
            ?.let { PairingInputParser.parse(it, token) }
            ?.takeIf { parsed ->
                val linkKey = SpatialHubRosterPolicy.normalizeAllowedRoute(parsed.url)
                    ?.let(SpatialHubRosterPolicy::routeDedupeKey)
                val endpointMatches = probeKey != null && linkKey == probeKey
                val hubMatches = probedHubId == null || parsed.hubId == null || parsed.hubId == probedHubId
                endpointMatches && hubMatches
            }
        defaultScope.launch(Dispatchers.IO) {
            // Only restore a saved hub if it actually matches the probed local hub identity/endpoint.
            val matchedStored = SecureHubStore.load(app)?.takeIf { stored ->
                if (probedHubId != null) {
                    stored.hubId == probedHubId
                } else {
                    probeKey != null && (listOf(stored.address) + stored.candidates).any {
                        SpatialHubRosterPolicy.normalizeAllowedRoute(it)
                            ?.let(SpatialHubRosterPolicy::routeDedupeKey) == probeKey
                    }
                }
            }
            var activation: LiveHubActivation? = null
            var shouldProbe = false
            synchronized(runtime.hubStorageLock) {
                val liveState = state.value
                if (runtime.lifecycleGen != gen ||
                    !recoveryGate.isCurrentRequest(reqSeq) ||
                    runtime.activeLiveConnection != null ||
                    pairing.hasAttempt
                ) {
                    return@synchronized
                }
                if (liveState.pairingLinkInput != capturedRawLink || liveState.pairingTokenInput != capturedRawToken) {
                    return@synchronized
                }
                // Check matching retained credentials BEFORE restoring an older stored hub so a
                // newly exchanged post-handshake credential is never discarded.
                // Only match token-only retained credentials when the manual link field is blank,
                // so a token entered for server A can never be redirected to server B.
                val retainedFromInput = parsedMatchingLink?.let { recoveryGate.matchingRetained(pairingRequestKey(it)) }
                    ?: if (link.isEmpty() && token.isNotEmpty()) {
                        PairingInputParser.parse(probeEndpoint, token)
                            ?.let { recoveryGate.matchingRetained(pairingRequestKey(it)) }
                    } else {
                        null
                    }
                val targetHubIdForRetained = probedHubId ?: matchedStored?.hubId
                val retainedForProbedHub = targetHubIdForRetained?.let { targetId ->
                    recoveryGate.currentRetained()?.takeIf { it.hub.hubId == targetId }
                }
                val prioritizedRetained = retainedFromInput ?: retainedForProbedHub
                if (prioritizedRetained != null) {
                    presentRetainedRecoveryPrompt(prioritizedRetained)
                    return@synchronized
                }
                if (matchedStored != null) {
                    activation = connectLiveHubLocked(
                        hubId = matchedStored.hubId,
                        address = matchedStored.address,
                        token = matchedStored.token,
                        fingerprint = matchedStored.fingerprint,
                        deviceId = matchedStored.deviceId,
                        candidates = matchedStored.candidates,
                        systemOrigins = matchedStored.systemOrigins,
                    )?.also {
                        state.update { s -> s.copy(settingsOpen = false, activeWebDestination = null) }
                    }
                    return@synchronized
                }
                if (parsedMatchingLink != null) {
                    startParsedOrRetainedPairingLocked(app, parsedMatchingLink)
                    return@synchronized
                }
                if (link.isEmpty() && token.isNotEmpty()) {
                    PairingInputParser.parse(probeEndpoint, token)?.let { parsedProbe ->
                        startParsedOrRetainedPairingLocked(app, parsedProbe)
                        return@synchronized
                    }
                }
                state.update {
                    it.copy(
                        pairingLinkInput = if (link.isEmpty()) probeEndpoint else it.pairingLinkInput,
                        settingsOpen = true,
                        settingsSection = SettingsSection.Connection,
                        activeWebDestination = null,
                    )
                }
                shouldProbe = link.isEmpty()
            }
            activation?.let { active ->
                onFinalizeCancelVoice(active.previousResources.voiceCutoffToken)
                active.previousResources.demoHub?.close()
                active.previousResources.liveConnection?.close()
                portPreviewCoordinator?.closeAsync(active.previousResources.portOpener)
                activateLiveConnectionIfCurrent(active)
                return@launch
            }
            if (shouldProbe) {
                probeLocalMacHub(probeEndpoint, expectedGeneration = gen, requireUnpaired = false)
            }
        }
    }

    fun pairFromPrivateHandoff(context: Context, link: String) {
        val parsed = PairingInputParser.parse(link)
        if (parsed == null || !PairingInputParser.isSilentAutoPairAllowed(parsed, explicitAutoPair = true)) {
            state.update { it.copy(autoPairingInProgress = false, pairingStatus = PairingStatus.Failed("invalid_input")) }
            return
        }
        val app = context.applicationContext
        runtime.appContext = app
        pairWithParsed(context = app, parsed = parsed, isAutoPair = true)
    }

    fun startPasswordLogin(context: Context, hubAddress: String) {
        val app = context.applicationContext
        runtime.appContext = app
        if (SpaceProPasswordLogin.normalizeHttpsHubAddress(hubAddress) == null) {
            state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_https_address")) }
            return
        }
        startPairing(app, isAutoPair = false, passwordLogin = true) {
            SpaceProPasswordLogin.login(app, hubAddress)
        }
    }

    fun enterDemo(context: Context, relocalizingDemo: Boolean = false) {
        val app = context.applicationContext
        runtime.appContext = app
        val demoGen: Long
        val demoSessionGens: Set<Long>
        val childScope: CoroutineScope
        val previousResources: TeardownResources
        synchronized(runtime.hubStorageLock) {
            val preservedDemoGens = if (relocalizingDemo &&
                (state.value.workspaceMode == WorkspaceMode.Demo || runtime.activeDemoSessionGens.isNotEmpty())
            ) {
                runtime.activeDemoSessionGens.ifEmpty { setOf(runtime.lifecycleGen) }
            } else {
                emptySet()
            }
            val preservedDemoDrafts = if (preservedDemoGens.isNotEmpty()) {
                (runtime.pendingRelocalizedDemoDrafts + state.value.drafts.filterValues { it.isNotEmpty() })
            } else {
                emptyMap()
            }
            val preservedDemoPreset = if (preservedDemoGens.isNotEmpty()) {
                state.value.activeDeskPreset ?: runtime.pendingRelocalizedDemoPreset
            } else {
                null
            }
            previousResources = teardownActiveHubLocked(
                cancelPairing = true,
                preserveFocusEpochs = preservedDemoGens.isNotEmpty(),
            )
            demoGen = runtime.lifecycleGen
            demoSessionGens = preservedDemoGens + demoGen
            runtime.activeDemoSessionGens = demoSessionGens
            runtime.pendingRelocalizedDemoDrafts = preservedDemoDrafts
            runtime.pendingRelocalizedDemoPreset = preservedDemoPreset
            childScope = runtime.createHubCoroutineScopeLocked(defaultScope)
        }
        onFinalizeCancelVoice(previousResources.voiceCutoffToken)
        previousResources.demoHub?.close()
        previousResources.liveConnection?.close()
        portPreviewCoordinator?.closeAsync(previousResources.portOpener)
        val localizedContext = SpatialLocale.wrapContext(context)
        childScope.launch {
            val demo = DemoHub.fromAssets(localizedContext, childScope)
            val demoReplyText = localizedContext.getString(R.string.spacepro_demo_synthetic_reply)
            val demoTransport = SpaceProDemoTransport(
                delegate = demo,
                hubStorageLock = runtime.hubStorageLock,
                syntheticItems = runtime.demoSyntheticItems,
                demoSessionOverrides = runtime.demoSessionOverrides,
                state = state,
                replyText = demoReplyText,
            )
            val attached = synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != demoGen) {
                    false
                } else {
                    runtime.activeDemoHub = demo
                    runtime.activeChatTransport = demoTransport
                    runtime.activeMessageTransport = demoTransport
                    runtime.activeHubScope = demo.hubScope
                    runtime.activeHubId = null
                    runtime.activeHubUrl = null
                    runtime.activeCandidates = emptyList()
                    runtime.activeToken = null
                    runtime.activeFingerprint = null
                    runtime.activeSystemOrigins = emptySet()
                    true
                }
            }
            if (!attached) {
                demo.close()
                return@launch
            }
            val demoConnection = SpaceProDemoHubConnection(demo, childScope)

            val assistantInfo = runCatching { demo.assistant() }.getOrNull()
            val mainId = (assistantInfo?.get("main") as? JsonPrimitive)?.contentOrNull
            val machines = SpaceProWebDemoSeed.mergedMachines(
                runCatching { demo.machines() }.getOrDefault(emptyList()),
            )
            val rawSessions = SpaceProWebDemoSeed.mergedSessions(
                runCatching { demo.sessions() }.getOrDefault(emptyList()),
            )
            val demoNow = Instant.now()
            val demoWorkGroupName = localizedContext.getString(R.string.spacepro_assistant_threads_demo_group_work)
            val demoReadingGroupName = localizedContext.getString(R.string.spacepro_assistant_threads_demo_group_reading)
            val demoEnrichedOverrides = LinkedHashMap<SessionKey, Session>()
            var nonMainAssistantIdx = 0
            val demoPinnedIds = mutableListOf<String>()
            val baseSessions = rawSessions.map { s ->
                val baseCaps = s.capabilities ?: persona.core.contracts.SessionCapabilities(
                    read = true,
                    send = true,
                    interrupt = true,
                    approve = true,
                    terminal = true,
                    attach = true,
                )
                when {
                    s.assistant && s.sessionId != mainId -> {
                        val idx = nonMainAssistantIdx++
                        val groupTag = if (idx == 0) demoWorkGroupName else demoReadingGroupName
                        val existingTags = s.tags.orEmpty()
                        val tagged = if (groupTag in existingTags) existingTags else existingTags + groupTag
                        if (idx == 0) demoPinnedIds += s.sessionId
                        val enriched = s.copy(tags = tagged)
                        demoEnrichedOverrides[enriched.key] = enriched
                        enriched
                    }
                    !s.assistant && s.sessionId == "a1f3c2d4-0000-4000-8000-000000000002" -> {
                        val enriched = s.copy(
                            capabilities = baseCaps.copy(queueEdit = true, queueSendNow = true),
                            ports = s.ports.orEmpty().ifEmpty {
                                listOf(
                                    persona.core.contracts.ListeningPort(
                                        port = 5173,
                                        process = "vite",
                                        title = localizedContext.getString(R.string.spacepro_ports_demo_title_dashboard),
                                    ),
                                    persona.core.contracts.ListeningPort(
                                        port = 8000,
                                        process = "uvicorn",
                                        title = localizedContext.getString(R.string.spacepro_ports_demo_title_api),
                                    ),
                                )
                            },
                            queued = listOf(localizedContext.getString(R.string.spacepro_demo_queued_prompt)),
                            undelivered = listOf(
                                persona.core.contracts.HeldAgentMessage(
                                    id = "demo-kept-1",
                                    text = localizedContext.getString(R.string.spacepro_demo_undelivered_prompt),
                                    state = "failed",
                                    error = localizedContext.getString(R.string.spacepro_demo_undelivered_error),
                                    at = demoNow.minusSeconds(240L).toString(),
                                ),
                            ),
                        )
                        demoEnrichedOverrides[enriched.key] = enriched
                        enriched
                    }
                    !s.assistant && (
                        s.sessionId == "a1f3c2d4-0000-4000-8000-000000000006" ||
                            s.sessionId == "a1f3c2d4-0000-4000-8000-00000000000a"
                        ) -> {
                        val enriched = s.copy(
                            capabilities = baseCaps.copy(
                                rewind = true,
                                rewindCode = true,
                                editInPlace = true,
                            ),
                        )
                        demoEnrichedOverrides[enriched.key] = enriched
                        enriched
                    }
                    else -> s
                }
            }
            val demoAssistantMachineId = baseSessions.firstOrNull { it.assistant }?.machineId
                ?: machines.firstOrNull()?.id
                ?: "demo-mac"
            val demoSyntheticSeedItems = LinkedHashMap<SessionKey, MutableList<Item>>()
            SpaceProWebDemoSeed.itemsBySession.forEach { (key, seeded) ->
                demoSyntheticSeedItems.putIfAbsent(key, seeded.toMutableList())
            }
            val sessions = if (nonMainAssistantIdx == 0) {
                val syntheticSecondary = Session(
                    machineId = demoAssistantMachineId,
                    sessionId = "demo-assistant-spatial-notes",
                    title = localizedContext.getString(R.string.spacepro_assistant_threads_demo_secondary_title),
                    status = "idle",
                    state = "idle",
                    assistant = true,
                    agent = "claude",
                    launcher = "claude",
                    tags = listOf(demoWorkGroupName),
                    updatedAt = demoNow.minusSeconds(1_800L).toString(),
                    startedByPersona = true,
                    rev = 1,
                )
                demoPinnedIds += syntheticSecondary.sessionId
                demoEnrichedOverrides[syntheticSecondary.key] = syntheticSecondary
                demoSyntheticSeedItems[syntheticSecondary.key] = mutableListOf(
                    Item(
                        id = "${syntheticSecondary.sessionId}-1#0",
                        seq = 1,
                        ts = demoNow.minusSeconds(1_800L).toString(),
                        role = "assistant",
                        kind = "text",
                        text = localizedContext.getString(R.string.spacepro_assistant_threads_demo_secondary_body),
                    ),
                )
                baseSessions + syntheticSecondary
            } else {
                baseSessions
            }
            val demoArchivedAssistant = Session(
                machineId = demoAssistantMachineId,
                sessionId = "demo-assistant-archived-1",
                title = localizedContext.getString(R.string.spacepro_assistant_threads_demo_archived_title),
                status = "idle",
                state = "idle",
                assistant = true,
                archived = true,
                archiveChangedAt = demoNow.minusSeconds(86_400L).toString(),
                agent = "claude",
                launcher = "claude",
                tags = listOf(demoReadingGroupName),
                updatedAt = demoNow.minusSeconds(86_400L).toString(),
                startedByPersona = true,
                rev = 1,
            )
            demoSyntheticSeedItems[demoArchivedAssistant.key] = mutableListOf(
                Item(
                    id = "${demoArchivedAssistant.sessionId}-1#0",
                    seq = 1,
                    ts = demoNow.minusSeconds(86_400L).toString(),
                    role = "assistant",
                    kind = "text",
                    text = localizedContext.getString(R.string.spacepro_assistant_threads_demo_archived_body),
                ),
            )
            val demoAssistantThreads = SpatialAssistantThreadsModel.seedDemoState(
                hubGen = demoGen,
                mainSessionId = mainId,
                pinnedIds = demoPinnedIds,
                workGroupName = demoWorkGroupName,
                readingGroupName = demoReadingGroupName,
                archivedSession = demoArchivedAssistant,
            )
            val demoAssistantMemorySeed = SpatialAssistantMemoryModel.buildDemoSeed(
                hubGeneration = demoGen,
                copy = SpatialAssistantMemoryDemoCopy(
                    notesText = localizedContext.getString(R.string.spacepro_memory_demo_notes),
                    memoryFile1Title = localizedContext.getString(R.string.spacepro_memory_demo_mem1_title),
                    memoryFile1Body = localizedContext.getString(R.string.spacepro_memory_demo_mem1_body),
                    memoryFile2Title = localizedContext.getString(R.string.spacepro_memory_demo_mem2_title),
                    memoryFile2Body = localizedContext.getString(R.string.spacepro_memory_demo_mem2_body),
                    dreamSummary = localizedContext.getString(R.string.spacepro_memory_demo_dream_summary),
                    place1Name = localizedContext.getString(R.string.spacepro_memory_demo_place1_name),
                    place1Address = localizedContext.getString(R.string.spacepro_memory_demo_place1_addr),
                    place2Name = localizedContext.getString(R.string.spacepro_memory_demo_place2_name),
                    place2Address = localizedContext.getString(R.string.spacepro_memory_demo_place2_addr),
                    space1Title = localizedContext.getString(R.string.spacepro_memory_demo_space1_title),
                    space1Description = localizedContext.getString(R.string.spacepro_memory_demo_space1_desc),
                    space1HumanNote = localizedContext.getString(R.string.spacepro_memory_demo_space1_note),
                    space1ManagedSummary = localizedContext.getString(R.string.spacepro_memory_demo_space1_managed),
                    space2Title = localizedContext.getString(R.string.spacepro_memory_demo_space2_title),
                    space2Description = localizedContext.getString(R.string.spacepro_memory_demo_space2_desc),
                    space2HumanNote = localizedContext.getString(R.string.spacepro_memory_demo_space2_note),
                    spaceKindTitle = localizedContext.getString(R.string.spacepro_memory_spaces_title),
                    readingKindTitle = demoReadingGroupName,
                ),
            )
            val demoAssistantRoutines = SpatialAssistantRoutinesModel.buildDemoState(
                hubGeneration = demoGen,
                demoMachineId = machines.firstOrNull()?.id ?: "demo-mac-studio",
                demoAssistantSessionId = mainId.orEmpty().ifBlank { "demo-main" },
                copy = SpatialAssistantRoutinesDemoCopy(
                    task1Title = localizedContext.getString(R.string.spacepro_routines_demo_task1_title),
                    task1Prompt = localizedContext.getString(R.string.spacepro_routines_demo_task1_prompt),
                    task1StateNote = localizedContext.getString(R.string.spacepro_routines_demo_task1_note),
                    task1TagDaily = localizedContext.getString(R.string.spacepro_routines_demo_tag_daily),
                    task1TagBrief = localizedContext.getString(R.string.spacepro_routines_demo_tag_brief),
                    task2Title = localizedContext.getString(R.string.spacepro_routines_demo_task2_title),
                    task2Prompt = localizedContext.getString(R.string.spacepro_routines_demo_task2_prompt),
                    task2TagDev = localizedContext.getString(R.string.spacepro_routines_demo_tag_dev),
                    task3Title = localizedContext.getString(R.string.spacepro_routines_demo_task3_title),
                    task3Prompt = localizedContext.getString(R.string.spacepro_routines_demo_task3_prompt),
                    task3CronText = localizedContext.getString(R.string.spacepro_routines_demo_task3_cron),
                    run1Summary = localizedContext.getString(R.string.spacepro_routines_demo_run1_summary),
                    run3Error = localizedContext.getString(R.string.spacepro_routines_demo_run3_error),
                    watch1Title = localizedContext.getString(R.string.spacepro_routines_demo_watch1_title),
                    watch1Source = localizedContext.getString(R.string.spacepro_routines_demo_watch1_source),
                    watch1Detail = localizedContext.getString(R.string.spacepro_routines_demo_watch1_detail),
                    watch1Match = localizedContext.getString(R.string.spacepro_routines_demo_watch1_match),
                    watch1ActionLabel = localizedContext.getString(R.string.spacepro_routines_watch_action_wake),
                    watch1Lifecycle = localizedContext.getString(R.string.spacepro_routines_demo_lifecycle_repeat),
                    watch1Status = localizedContext.getString(R.string.spacepro_routines_watch_status_active),
                    watch2Title = localizedContext.getString(R.string.spacepro_routines_demo_watch2_title),
                    watch2Source = localizedContext.getString(R.string.spacepro_routines_demo_watch2_source),
                    watch2Detail = localizedContext.getString(R.string.spacepro_routines_demo_watch2_detail),
                    watch2Match = localizedContext.getString(R.string.spacepro_routines_demo_watch2_match),
                    watch2ActionLabel = localizedContext.getString(R.string.spacepro_routines_watch_action_notify),
                    watch2Lifecycle = localizedContext.getString(R.string.spacepro_routines_demo_lifecycle_repeat),
                    watch2Status = localizedContext.getString(R.string.spacepro_routines_watch_status_paused),
                    watch3Title = localizedContext.getString(R.string.spacepro_routines_demo_watch3_title),
                    watch3Source = localizedContext.getString(R.string.spacepro_routines_demo_watch3_source),
                    watch3Detail = localizedContext.getString(R.string.spacepro_routines_demo_watch3_detail),
                    watch3Match = localizedContext.getString(R.string.spacepro_routines_demo_watch3_match),
                    watch3ActionLabel = localizedContext.getString(R.string.spacepro_routines_watch_action_notify),
                    watch3Lifecycle = localizedContext.getString(R.string.spacepro_routines_demo_lifecycle_once),
                    watch3Status = localizedContext.getString(R.string.spacepro_routines_watch_status_completed),
                ),
            )
            val interactions = SpaceProWebDemoSeed.mergedInteractions(
                runCatching { demo.interactions() }.getOrDefault(emptyList()),
            )
            val rawDemoInbox = runCatching { SpatialParityCodecs.parseInboxItems(demo.inbox()) }.getOrDefault(emptyList())
            val demoInbox = enrichDemoInboxItems(rawDemoInbox, localizedContext, demoNow)
            val demoZone = ZoneId.systemDefault()
            val demoToday = demoNow.atZone(demoZone).toLocalDate()
            val demoTodos = listOf(
                Todo(
                    id = "demo-todo-1",
                    title = localizedContext.getString(R.string.spacepro_demo_todo_review_pr),
                    notes = localizedContext.getString(R.string.spacepro_demo_todo_review_pr_notes),
                    dueDate = demoToday.toString(),
                    priority = "high",
                    stage = "review",
                    ask = persona.core.contracts.TodoAsk(
                        outcome = "decide",
                        askedAt = demoNow.minusSeconds(1_800L).toString(),
                        question = localizedContext.getString(R.string.spacepro_demo_todo_review_pr_ask),
                        options = listOf(
                            persona.core.contracts.generated.TodoDecisionOption(
                                label = localizedContext.getString(R.string.spacepro_demo_todo_opt_approve_merge),
                            ),
                            persona.core.contracts.generated.TodoDecisionOption(
                                label = localizedContext.getString(R.string.spacepro_demo_todo_opt_request_bench),
                            ),
                        ),
                    ),
                    createdAt = demoNow.minusSeconds(3_600L).toString(),
                    updatedAt = demoNow.minusSeconds(1_200L).toString(),
                ),
                Todo(
                    id = "demo-todo-2",
                    title = localizedContext.getString(R.string.spacepro_demo_todo_verify_build),
                    notes = localizedContext.getString(R.string.spacepro_demo_todo_verify_build_notes),
                    dueDate = demoToday.plusDays(1).toString(),
                    stage = "verify",
                    ask = persona.core.contracts.TodoAsk(
                        outcome = "decide",
                        askedAt = demoNow.minusSeconds(2_400L).toString(),
                        question = localizedContext.getString(R.string.spacepro_demo_todo_verify_build_ask),
                        options = listOf(
                            persona.core.contracts.generated.TodoDecisionOption(
                                label = localizedContext.getString(R.string.spacepro_demo_todo_opt_ship_beta),
                            ),
                            persona.core.contracts.generated.TodoDecisionOption(
                                label = localizedContext.getString(R.string.spacepro_demo_todo_opt_hold_ci),
                            ),
                        ),
                    ),
                    createdAt = demoNow.minusSeconds(7_200L).toString(),
                    updatedAt = demoNow.minusSeconds(3_600L).toString(),
                ),
                Todo(
                    id = "demo-todo-4",
                    title = localizedContext.getString(R.string.spacepro_demo_todo_watch_release),
                    notes = localizedContext.getString(R.string.spacepro_demo_todo_watch_release_notes),
                    dueDate = demoToday.plusDays(2).toString(),
                    priority = "low",
                    wait = persona.core.contracts.generated.TodoWait(
                        kind = persona.core.contracts.generated.TodoWaitKind.ExternalEvent,
                        waitingOn = "release-ci",
                        reason = localizedContext.getString(R.string.spacepro_demo_todo_watch_release_reason),
                        watch = persona.core.contracts.generated.TodoWaitWatch(
                            parkAt = demoNow.minusSeconds(900L).toString(),
                            machine = "mac-studio",
                            command = "gh run watch --exit-status",
                            intervalS = 300,
                            timeoutS = 60,
                            trigger = persona.core.contracts.generated.TodoWaitWatchTrigger.ExitCode,
                            exitCode = 0,
                            risk = persona.core.contracts.generated.TodoWaitWatchRisk.Low,
                            observation = persona.core.contracts.generated.TodoWaitWatchObservation(
                                checkedAt = demoNow.minusSeconds(300L).toString(),
                                result = persona.core.contracts.generated.TodoWaitWatchResult(
                                    exitCode = 1,
                                    summary = "2/3 workflows green",
                                ),
                                hit = false,
                            ),
                        ),
                    ),
                    createdAt = demoNow.minusSeconds(5_400L).toString(),
                    updatedAt = demoNow.minusSeconds(600L).toString(),
                ),
                Todo(
                    id = "demo-todo-3",
                    title = localizedContext.getString(R.string.spacepro_demo_todo_ship_notes),
                    doneAt = demoNow.minusSeconds(86_400L).toString(),
                    createdAt = demoNow.minusSeconds(172_800L).toString(),
                    updatedAt = demoNow.minusSeconds(86_400L).toString(),
                ),
            )
            val demoMachineMetrics = SpatialMachineTelemetryModel.demoMetrics(machines, demoNow)
            val demoLoads = demoMachineMetrics.mapNotNull { (id, metrics) -> metrics.latest?.let { id to it } }.toMap()
            val initialAssistant = sessions.firstOrNull { it.assistant && it.sessionId == mainId }
                ?: sessions.firstOrNull { it.assistant }
            val demoAssistantModels = SpatialAssistantModelsModel.demoInitialState(
                hubGeneration = demoGen,
                activeSession = initialAssistant,
                isMainSession = initialAssistant == null || initialAssistant.sessionId == mainId,
                copy = SpatialAssistantModelsModel.DemoCopy(
                    unavailableReason = localizedContext.getString(R.string.spacepro_models_demo_unavailable_reason),
                    superviseName = localizedContext.getString(R.string.spacepro_models_demo_supervise_name),
                    superviseDesc = localizedContext.getString(R.string.spacepro_models_demo_supervise_desc),
                    writeName = localizedContext.getString(R.string.spacepro_models_demo_write_name),
                    writeDesc = localizedContext.getString(R.string.spacepro_models_demo_write_desc),
                    reviewName = localizedContext.getString(R.string.spacepro_models_demo_review_name),
                    reviewDesc = localizedContext.getString(R.string.spacepro_models_demo_review_desc),
                    stepComputerTitle = localizedContext.getString(R.string.spacepro_models_demo_step_computer_title),
                    stepComputerDetail = localizedContext.getString(R.string.spacepro_models_demo_step_computer_detail),
                    stepLauncherTitle = localizedContext.getString(R.string.spacepro_models_demo_step_launcher_title),
                    stepModelTitle = localizedContext.getString(R.string.spacepro_models_demo_step_model_title),
                    stepFirstChatTitle = localizedContext.getString(R.string.spacepro_models_demo_step_first_chat_title),
                ),
            )
            val demoAssistantGovernance = SpatialAssistantGovernanceModel.demoInitialState(
                hubGeneration = demoGen,
                activeSession = initialAssistant,
                copy = SpatialAssistantGovernanceModel.DemoCopy(
                    standing1Quote = localizedContext.getString(R.string.spacepro_gov_demo_standing1_quote),
                    standing2Quote = localizedContext.getString(R.string.spacepro_gov_demo_standing2_quote),
                    standing2Topic = localizedContext.getString(R.string.spacepro_gov_demo_standing2_topic),
                    skill1Desc = localizedContext.getString(R.string.spacepro_gov_demo_skill1_desc),
                    skill2Desc = localizedContext.getString(R.string.spacepro_gov_demo_skill2_desc),
                    skill3Desc = localizedContext.getString(R.string.spacepro_gov_demo_skill3_desc),
                    demoSkillBodyFmt = localizedContext.getString(R.string.spacepro_gov_demo_skill_body_fmt),
                    demoSkillRefFmt = localizedContext.getString(R.string.spacepro_gov_demo_skill_ref_fmt),
                ),
            )
            val demoAssistantItems = initialAssistant?.key?.let { key ->
                runCatching { demo.items(key, persona.core.contracts.api.ItemsQuery()).items }.getOrNull()
            }.orEmpty()
            initialAssistant?.key?.let { key ->
                val minSeq = demoAssistantItems.minOfOrNull { it.seq } ?: 0
                if (minSeq >= 3) {
                    val olderTs = demoNow.minusSeconds(21_600L).toString()
                    val fullReportText = localizedContext.getString(R.string.spacepro_demo_older_report_full)
                    val previewReportText = localizedContext.getString(R.string.spacepro_demo_older_report_preview)
                    val reportId = "demo-older-report-1"
                    val fullBytes = fullReportText.toByteArray(Charsets.UTF_8).size.coerceAtLeast(previewReportText.length + 512)
                    val olderUser = Item(
                        id = "demo-older-user-1",
                        seq = minSeq - 2,
                        ts = olderTs,
                        role = "user",
                        kind = "text",
                        text = localizedContext.getString(R.string.spacepro_demo_older_user_prompt),
                    )
                    val truncatedReport = Item(
                        id = reportId,
                        seq = minSeq - 1,
                        ts = demoNow.minusSeconds(21_540L).toString(),
                        role = "assistant",
                        kind = "text",
                        text = previewReportText,
                        fullSize = fullBytes,
                    )
                    val fullReport = truncatedReport.copy(text = fullReportText, fullSize = null)
                    demoTransport.registerOlderOverlay(
                        sessionKey = key,
                        olderItems = listOf(olderUser, truncatedReport),
                        fullItemsById = mapOf(reportId to fullReport),
                    )
                }
            }
            val demoStarred = SpatialStarredMessagesModel.seedDemoState(
                session = initialAssistant,
                items = demoAssistantItems,
                speakerFallback = localizedContext.getString(R.string.spacepro_app_name),
            )
            val initialAgent = sessions.firstOrNull { !it.assistant }
            val initialScreen = machines.firstOrNull()?.let { m ->
                RemoteScreenTarget(
                    machineId = m.id,
                    machineName = m.displayName,
                    demoMode = true,
                    viewOnly = true,
                    os = RemoteScreenTargets.osOf(m),
                )
            }

            val savedDemoWorkspace = runtime.appContext?.let {
                SpatialWorkspacePrefs.load(it, SpatialAppController.DEMO_WORKSPACE_HUB_ID)
            }
            // Custom presets persist on disk per Persona server (and Demo workspace bucket) just like
            // savedWorkspace, and are unloaded from active UI state on disconnect/teardown so they never leak.
            val savedDemoCustomPresets = runtime.appContext?.let {
                SpatialWorkspacePrefs.loadCustomPresets(it, SpatialAppController.DEMO_WORKSPACE_HUB_ID)
            }.orEmpty()
            synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != demoGen || runtime.activeDemoHub !== demo) return@launch
                runtime.demoSessionOverrides.clear()
                runtime.demoSessionOverrides.putAll(demoEnrichedOverrides)
                runtime.demoSyntheticItems.clear()
                runtime.demoSyntheticItems.putAll(demoSyntheticSeedItems)
                assistantMemoryCoordinator?.seedDemoSpaceMdLocked(demoAssistantMemorySeed.spaceMdBySlug)
                val survivingKeys = sessions.mapTo(HashSet()) { it.key }
                val pendingDemoDrafts = runtime.pendingRelocalizedDemoDrafts
                val restoredDemoPreset = runtime.pendingRelocalizedDemoPreset
                val preserveRelocalizedState = demoSessionGens.size > 1
                runtime.pendingRelocalizedDemoDrafts = emptyMap()
                runtime.pendingRelocalizedDemoPreset = null
                state.update { current ->
                    val restoredDrafts = if (preserveRelocalizedState) {
                        (pendingDemoDrafts + current.drafts.filterValues { it.isNotEmpty() })
                            .filterKeys { it in survivingKeys }
                    } else {
                        emptyMap()
                    }
                    SpatialUiState(
                        workspaceMode = WorkspaceMode.Demo,
                        demoSessionGens = demoSessionGens,
                        primaryDestination = current.primaryDestination,
                        selectedLanguageTag = current.selectedLanguageTag,
                        spatialAppearance = current.spatialAppearance,
                        spatialTypographyScale = current.spatialTypographyScale,
                        preferMacDesktopWebShell = current.preferMacDesktopWebShell,
                        webShellRoute = current.webShellRoute,
                        webShellRouteEpoch = current.webShellRouteEpoch,
                        sidebarCollapsed = savedDemoWorkspace?.sidebarCollapsed ?: current.sidebarCollapsed,
                        overviewWindowOpen = current.overviewWindowOpen,
                        overviewExcludedByFocus = runtime.overviewExcludedByFocus,
                        overviewFocusEpoch = runtime.overviewFocusEpoch,
                        detachedFocusEpoch = sessionStreamCoordinator.detachedFocusEpochLocked(),
                        remoteScreenFocusEpoch = runtime.remoteScreenFocusEpoch,
                        savedWorkspace = savedDemoWorkspace,
                        activeDeskPreset = restoredDemoPreset,
                        customDeskPresets = savedDemoCustomPresets,
                        activeCustomDeskPresetId = null,
                        machines = machines,
                        sessions = sessions,
                        mainAssistantSessionId = mainId,
                        selectedAssistantSessionKey = initialAssistant?.key,
                        selectedAgentSessionKey = initialAgent?.key,
                        drafts = restoredDrafts,
                        pendingInteractions = interactions,
                        remoteScreenTargets = initialScreen?.let { mapOf(it.machineId to it) }.orEmpty(),
                        remoteScreenCredentials = RemoteScreenTargets.demoCredentials,
                        activeRemoteScreenMachineId = runtime.restoreActiveRemoteScreenAfterRelocalizationLocked(
                            onlineIds = machines.asSequence().filter { it.online }.map { it.id }.toHashSet(),
                        ),
                        remoteScreenRouteEpoch = runtime.remoteScreenRouteEpoch,
                        swarmBoard = SpatialSwarmBoardState(hubGeneration = demoGen),
                        serverSettings = SpatialServerSettingsState(hubGeneration = demoGen),
                        assistantThreads = demoAssistantThreads,
                        assistantMemory = demoAssistantMemorySeed.state,
                        assistantRoutines = demoAssistantRoutines,
                        assistantModels = demoAssistantModels,
                        assistantGovernance = demoAssistantGovernance,
                        hubParity = HubParitySnapshot(
                            inboxItems = demoInbox,
                            todos = demoTodos,
                            todoClosedCursors = listOf(
                                persona.core.contracts.api.TodoHistoryCursor(manager = null, cursor = "demo-page-1"),
                            ),
                            tokenUsage = SpatialParityCodecs.demoTokenUsage(demoToday),
                            extensions = SpatialParityCodecs.demoExtensions(localizedContext),
                            extensionsAuthoritative = true,
                            extensionsCanInstall = true,
                            extensionsMarketsEnabled = true,
                            subscriptions = SpatialParityCodecs.demoSubscriptions(),
                            machineLoads = demoLoads,
                            machineMetrics = demoMachineMetrics,
                        ),
                        inboxWorkbench = SpatialInboxWorkbenchState(
                            foldersEnabled = true,
                            folders = SpatialInboxModel.mergedFolders(emptyList(), demoInbox),
                            mutes = SpatialInboxModel.demoInitialMutes(demoNow),
                            personalTodoSections = SpatialInboxModel.demoPersonalTodoSections,
                            personalTodoSectionsLoaded = true,
                            personalTodoSectionsByManager = mapOf("" to SpatialInboxModel.demoPersonalTodoSections),
                            personalTodoSectionsLoadedManagers = setOf(""),
                        ),
                        machineTelemetry = SpatialMachineTelemetryState(hubGeneration = demoGen),
                        machineManagement = SpatialMachineManagementState(hubGeneration = demoGen),
                        computerPairing = SpatialComputerPairingState(hubGeneration = demoGen),
                        portPreview = SpatialPortPreviewState(
                            hubGeneration = demoGen,
                            customConfigEpochFloor = portPreviewCoordinator?.currentCustomConfigEpochFloorLocked() ?: 0L,
                        ),
                        knowledge = SpatialKnowledgeWriteModel.demoEntries(KnowledgeKind.Projects).let { demoProjects ->
                            SpatialKnowledgeState(
                                selectedKind = KnowledgeKind.Projects,
                                entries = demoProjects,
                                availableTags = SpatialKnowledgeWriteModel.demoTags(demoProjects),
                            )
                        },
                        savedPrompts = SpatialSavedPromptsState(
                            prompts = SpatialSavedPromptsModel.demoPrompts(localizedContext),
                            supported = true,
                        ),
                        starredMessages = demoStarred,
                        agentLifecycle = SpatialAgentLifecycleState(
                            prefsLoaded = true,
                            archivesSupported = true,
                            archivedSessions = SpatialAgentLifecycleModel.demoArchivedSessions(machines, localizedContext),
                            archivesLoaded = true,
                        ),
                        terminalPanes = SpatialTerminalPanesState(
                            available = true,
                            homeSpaceAvailable = true,
                            openInFolderAvailable = true,
                            newSpaceAvailable = true,
                            canWrite = true,
                        ),
                    )
                }
                swarmBoardCoordinator.seedDemoSummariesLocked()
                sessionStreamCoordinator.attachHubCollectorsLocked(
                    connection = demoConnection,
                    hubGen = demoGen,
                    activeScope = childScope,
                    chatTransport = demoTransport,
                    hubScope = demo.hubScope,
                )
                noticeCollectorJob?.cancel()
                noticeCollectorJob = childScope.launch {
                    demo.notices.collect { note ->
                        synchronized(runtime.hubStorageLock) {
                            if (runtime.lifecycleGen != demoGen || runtime.activeDemoHub !== demo) return@collect
                            state.update { it.copy(bannerNotice = note) }
                        }
                    }
                }
            }

            initialAssistant?.key?.let { key ->
                sessionStreamCoordinator.loadSessionItemsFor(key, demoGen, demoTransport, demo.hubScope, childScope)
            }
            initialAgent?.key?.let { key ->
                sessionStreamCoordinator.loadSessionItemsFor(key, demoGen, demoTransport, demo.hubScope, childScope)
                onEnsureTerminalPreview(key, demoGen, false)
            }

            if (runtime.isCurrentHubGen(demoGen)) {
                demo.reconnect()
            }
        }
    }

    fun exitDemo() {
        val previousResources = synchronized(runtime.hubStorageLock) {
            val resources = teardownActiveHubLocked(cancelPairing = true)
            state.update {
                SpatialUiState(
                    selectedLanguageTag = it.selectedLanguageTag,
                    spatialAppearance = it.spatialAppearance,
                    spatialTypographyScale = it.spatialTypographyScale,
                    preferMacDesktopWebShell = it.preferMacDesktopWebShell,
                    sidebarCollapsed = it.sidebarCollapsed,
                    overviewWindowOpen = it.overviewWindowOpen,
                    overviewExcludedByFocus = runtime.overviewExcludedByFocus,
                    overviewFocusEpoch = runtime.overviewFocusEpoch,
                    detachedFocusEpoch = sessionStreamCoordinator.detachedFocusEpochLocked(),
                    remoteScreenFocusEpoch = runtime.remoteScreenFocusEpoch,
                    savedWorkspace = null,
                    customDeskPresets = emptyList(),
                    activeCustomDeskPresetId = null,
                    workspaceMode = WorkspaceMode.Unpaired,
                    swarmBoard = SpatialSwarmBoardState(hubGeneration = runtime.lifecycleGen),
                    machineTelemetry = SpatialMachineTelemetryState(hubGeneration = runtime.lifecycleGen),
                    machineManagement = SpatialMachineManagementState(hubGeneration = runtime.lifecycleGen),
                    computerPairing = it.computerPairing,
                    portPreview = it.portPreview,
                    serverSettings = SpatialServerSettingsState(hubGeneration = runtime.lifecycleGen),
                    assistantThreads = SpatialAssistantThreadsState(hubGeneration = runtime.lifecycleGen),
                    assistantMemory = SpatialAssistantMemoryState(hubGeneration = runtime.lifecycleGen),
                    assistantRoutines = SpatialAssistantRoutinesState(hubGeneration = runtime.lifecycleGen),
                    assistantModels = SpatialAssistantModelsState(hubGeneration = runtime.lifecycleGen),
                    assistantGovernance = SpatialAssistantGovernanceState(hubGeneration = runtime.lifecycleGen),
                )
            }
            resources
        }
        onFinalizeCancelVoice(previousResources.voiceCutoffToken)
        previousResources.demoHub?.close()
        previousResources.liveConnection?.close()
        portPreviewCoordinator?.closeAsync(previousResources.portOpener)
        probeLocalMacHub()
    }

    private fun pairingRequestKey(parsed: ParsedPairingInput): String =
        PairingRecoveryGate.computeRequestKey(
            url = parsed.url,
            token = parsed.token,
            hubId = parsed.hubId,
            fingerprint = parsed.fingerprint,
            alternates = parsed.alternates,
            systemOrigins = parsed.systemOrigins,
        )

    private var pendingPromptEpoch: Long = 0L

    private fun presentRetainedRecoveryPrompt(credential: PairingRecoveryGate.PendingCredential) {
        pendingExternalPairing = null
        pendingDegradedRosterReset = credential.resetsRoster
        val epoch = ++pendingPromptEpoch
        state.update {
            it.copy(
                autoPairingInProgress = false,
                pendingPairLinkConfirmation = credential.url,
                pendingPairLinkResetsRoster = credential.resetsRoster,
                pendingPairLinkRetriesSave = !credential.resetsRoster,
                pendingPairLinkPromptEpoch = epoch,
                settingsOpen = true,
                settingsSection = SettingsSection.Connection,
                pairingStatus = PairingStatus.Failed("secure_storage_unavailable"),
            )
        }
    }

    fun onQrPairingScanned(context: Context, scannedText: String) {
        val parsed = PairingInputParser.parse(scannedText)
        if (parsed == null) {
            state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_input")) }
            return
        }
        val app = context.applicationContext
        runtime.appContext = app
        val reqKey = pairingRequestKey(parsed)
        val (scanGen, scanSeq, blockedByRetained) = synchronized(runtime.hubStorageLock) {
            // If cold-start restoration is still running, remember it so explicit dismissal ("Keep current") resumes it.
            if (activeStartupRestoreSeq >= 0L && deferredStartupRestoreContext == null) {
                deferredStartupRestoreContext = app
            }
            // Preserve any existing retained credential (even on first-pair recovery when storage is empty)
            // so an unrelated QR scan can never discard an already-redeemed one-time code.
            val existingRetained = recoveryGate.currentRetained()
            if (existingRetained != null) {
                val (seq, _) = recoveryGate.beginScan(reqKey)
                presentRetainedRecoveryPrompt(existingRetained)
                Triple(runtime.lifecycleGen, seq, existingRetained)
            } else {
                val (seq, retained) = recoveryGate.beginScan(reqKey)
                if (retained != null) {
                    presentRetainedRecoveryPrompt(retained)
                } else {
                    activeQrLookupSeq = seq
                }
                Triple(runtime.lifecycleGen, seq, retained)
            }
        }
        if (blockedByRetained != null) return
        defaultScope.launch(Dispatchers.IO) {
            try {
                // Perform all storage I/O and non-migrating roster checks off the caller thread without holding hubStorageLock.
                val hasStored = SecureHubStore.hasStoredHub(app)
                val isDegraded = hasStored &&
                    SecureHubStore.loadRosterResult(app, migrateLegacyPlaintext = false) is SecureHubStore.RosterLoadResult.Degraded
                synchronized(runtime.hubStorageLock) {
                    if (activeQrLookupSeq == scanSeq) {
                        activeQrLookupSeq = null
                    }
                    if (!recoveryGate.isCurrentRequest(scanSeq)) return@synchronized
                    val existingRetained = recoveryGate.currentRetained()
                    if (existingRetained != null) {
                        presentRetainedRecoveryPrompt(existingRetained)
                        return@synchronized
                    }
                    // If startup restoration completed while this scan was in flight, still queue confirmation
                    // against the now-live hub instead of silently dropping the incoming intent.
                    if (runtime.lifecycleGen != scanGen) {
                        if (state.value.workspaceMode is WorkspaceMode.Live) {
                            val _ = queueReplacementIfPaired(parsed, hasStoredHub = true, isDegraded = isDegraded)
                        }
                        return@synchronized
                    }
                    if (queueReplacementIfPaired(parsed, hasStoredHub = hasStored, isDegraded = isDegraded)) return@synchronized
                    pairWithParsed(context = app, parsed = parsed, isAutoPair = false)
                }
            } finally {
                val shouldCheckDeferred = synchronized(runtime.hubStorageLock) {
                    if (activeQrLookupSeq == scanSeq) {
                        activeQrLookupSeq = null
                    }
                    activeQrLookupSeq == null &&
                        state.value.pendingPairLinkConfirmation == null &&
                        recoveryGate.currentRetained() == null
                }
                if (shouldCheckDeferred) {
                    resumeDeferredStartupRestoreIfIdle()
                }
            }
        }
    }

    fun queueReplacementIfPaired(
        parsed: ParsedPairingInput,
        hasStoredHub: Boolean,
        isDegraded: Boolean = false,
    ): Boolean =
        synchronized(runtime.hubStorageLock) {
            if (!hasStoredHub && state.value.workspaceMode !is WorkspaceMode.Live) return@synchronized false
            if (pendingExternalPairing == null && recoveryGate.currentRetained() == null) {
                pendingExternalPairing = parsed
                pendingDegradedRosterReset = isDegraded
                val epoch = ++pendingPromptEpoch
                state.update {
                    it.copy(
                        pendingPairLinkConfirmation = parsed.url,
                        pendingPairLinkResetsRoster = isDegraded,
                        pendingPairLinkRetriesSave = false,
                        pendingPairLinkPromptEpoch = epoch,
                        settingsOpen = true,
                        settingsSection = SettingsSection.Connection,
                        pairingStatus = if (isDegraded) PairingStatus.Failed("secure_storage_unavailable") else PairingStatus.Idle,
                    )
                }
            }
            true
        }

    fun confirmPendingPairLink(
        context: Context,
        expectedPromptEpoch: Long? = null,
        expectedDestructiveReset: Boolean = false,
    ) {
        val app = context.applicationContext
        val recoveryToCommit: PairingRecoveryGate.PendingCredential?
        val parsedToPair: ParsedPairingInput?
        val allowDegradedRecovery: Boolean
        val destructiveResetAuthorized: Boolean
        synchronized(runtime.hubStorageLock) {
            recoveryToCommit = recoveryGate.currentRetained()
            parsedToPair = pendingExternalPairing
            if (recoveryToCommit == null && parsedToPair == null) return
            val needsReset = (recoveryToCommit?.resetsRoster == true) || pendingDegradedRosterReset
            if (expectedPromptEpoch != null && expectedPromptEpoch != pendingPromptEpoch) {
                return
            }
            destructiveResetAuthorized = PairingRecoveryGate.isResetAuthorized(
                expectedPromptEpoch = expectedPromptEpoch,
                currentPromptEpoch = pendingPromptEpoch,
                expectedDestructiveReset = expectedDestructiveReset,
            )
            if (needsReset && !destructiveResetAuthorized) {
                return
            }
            allowDegradedRecovery = pendingDegradedRosterReset && destructiveResetAuthorized
        }
        if (recoveryToCommit != null) {
            retryPendingPersistenceRecovery(
                app = app,
                recovery = recoveryToCommit,
                destructiveResetConfirmed = recoveryToCommit.resetsRoster && destructiveResetAuthorized,
            )
            return
        }
        val parsed = parsedToPair ?: return
        pairWithParsed(app, parsed, isAutoPair = false, allowDegradedRecovery = allowDegradedRecovery)
    }

    private fun retryPendingPersistenceRecovery(
        app: Context,
        recovery: PairingRecoveryGate.PendingCredential,
        destructiveResetConfirmed: Boolean,
    ) {
        // Resume persistence directly with the already-exchanged credential (never re-redeem a one-time code).
        // Destructive full-roster reset ONLY executes when explicitly authorized by confirmPendingPairLink().
        synchronized(runtime.hubStorageLock) {
            if (!recoveryGate.canCommit(recovery)) return
            val expectedGen = runtime.lifecycleGen
            recoveryGate.nextRequestSeq()
            val myRecoverySeq = ++recoveryAttemptSeq
            activeRecoverySeq = myRecoverySeq
            pairing.start(defaultScope) { attempt ->
                try {
                    val activation = withContext(Dispatchers.IO) {
                        pairing.whileCurrent(attempt) {
                            val decision = recoveryGate.commitRetained(
                                expected = recovery,
                                destructiveResetConfirmed = destructiveResetConfirmed,
                                isStillCurrent = { runtime.lifecycleGen == expectedGen },
                                checkDegraded = {
                                    SecureHubStore.loadRosterResult(app, migrateLegacyPlaintext = false) is SecureHubStore.RosterLoadResult.Degraded
                                },
                                saveOrdinary = { hub -> SecureHubStore.saveWithOutcome(app, hub) },
                                replaceDegraded = { hub -> SecureHubStore.replaceDegradedRosterWithSingleHubWithOutcome(app, hub) },
                            )
                            when (decision) {
                                PairingRecoveryGate.CommitDecision.Ignored -> null
                                is PairingRecoveryGate.CommitDecision.RequireResetConfirmation -> {
                                    presentRetainedRecoveryPrompt(decision.credential)
                                    null
                                }
                                PairingRecoveryGate.CommitDecision.TooManyRoutes -> {
                                    dismissPendingPairLink(cancelRecoveryAttempt = false)
                                    state.update {
                                        it.copy(
                                            autoPairingInProgress = false,
                                            pairingStatus = PairingStatus.Failed("too_many_routes"),
                                        )
                                    }
                                    null
                                }
                                is PairingRecoveryGate.CommitDecision.Failed -> {
                                    presentRetainedRecoveryPrompt(decision.credential)
                                    null
                                }
                                is PairingRecoveryGate.CommitDecision.Persisted -> {
                                    dismissPendingPairLink(cancelRecoveryAttempt = false)
                                    connectLiveHubLocked(
                                        hubId = decision.credential.hub.hubId,
                                        address = decision.credential.hub.address,
                                        token = decision.credential.hub.token,
                                        fingerprint = decision.credential.hub.fingerprint,
                                        deviceId = decision.credential.hub.deviceId,
                                        candidates = decision.credential.hub.candidates,
                                        systemOrigins = decision.credential.hub.systemOrigins,
                                        landOnAssistant = decision.credential.isAutoPair,
                                    )
                                }
                            }
                        }
                    } ?: return@start
                    onFinalizeCancelVoice(activation.previousResources.voiceCutoffToken)
                    activation.previousResources.demoHub?.close()
                    activation.previousResources.liveConnection?.close()
                    portPreviewCoordinator?.closeAsync(activation.previousResources.portOpener)
                    activateLiveConnectionIfCurrent(activation)
                } finally {
                    synchronized(runtime.hubStorageLock) {
                        if (activeRecoverySeq == myRecoverySeq) {
                            activeRecoverySeq = null
                        }
                    }
                }
            }
        }
    }

    fun dismissPendingPairLink(
        cancelRecoveryAttempt: Boolean = true,
        resumeDeferredStartupRestore: Boolean = true,
        clearDeferredStartupRestore: Boolean = false,
        expectedPromptEpoch: Long? = null,
    ) {
        val shouldResumeIdle: Boolean
        synchronized(runtime.hubStorageLock) {
            if (expectedPromptEpoch != null && expectedPromptEpoch != pendingPromptEpoch) {
                return
            }
            pendingExternalPairing = null
            pendingDegradedRosterReset = false
            recoveryGate.clearRetained()
            if (cancelRecoveryAttempt && activeRecoverySeq != null) {
                activeRecoverySeq = null
                pairing.cancel()
            }
            val epoch = ++pendingPromptEpoch
            val shouldClearFailure = cancelRecoveryAttempt && resumeDeferredStartupRestore
            state.update {
                it.copy(
                    pendingPairLinkConfirmation = null,
                    pendingPairLinkResetsRoster = false,
                    pendingPairLinkRetriesSave = false,
                    pendingPairLinkPromptEpoch = epoch,
                    pairingStatus = if (shouldClearFailure && it.pairingStatus is PairingStatus.Failed) {
                        PairingStatus.Idle
                    } else {
                        it.pairingStatus
                    },
                )
            }
            if (!resumeDeferredStartupRestore && clearDeferredStartupRestore) {
                deferredStartupRestoreContext = null
                deferredRestorePendingAfterPairing = false
            }
            shouldResumeIdle = resumeDeferredStartupRestore && cancelRecoveryAttempt
        }
        if (shouldResumeIdle) {
            resumeDeferredStartupRestoreIfIdle(allowWhileSettingsOpen = true)
        }
    }

    private fun startParsedOrRetainedPairingLocked(app: Context, parsed: ParsedPairingInput) {
        val reqKey = pairingRequestKey(parsed)
        val retainedMatch = recoveryGate.matchingRetained(reqKey)
        if (retainedMatch != null) {
            if (retainedMatch.resetsRoster) {
                // Never bypass explicit "Reset all & connect" confirmation via the ordinary Connect button.
                presentRetainedRecoveryPrompt(retainedMatch)
            } else {
                retryPendingPersistenceRecovery(app, retainedMatch, destructiveResetConfirmed = false)
            }
            return
        }
        pairWithParsed(context = app, parsed = parsed, isAutoPair = false)
    }

    fun pairFromInputs(
        context: Context,
        rawLink: String = state.value.pairingLinkInput,
        manualToken: String = state.value.pairingTokenInput,
    ) {
        val app = context.applicationContext
        runtime.appContext = app
        val parsed = PairingInputParser.parse(rawLink, manualToken)
        if (parsed == null) {
            state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_input")) }
            return
        }
        synchronized(runtime.hubStorageLock) {
            startParsedOrRetainedPairingLocked(app, parsed)
        }
    }

    private fun pairWithParsed(
        context: Context,
        parsed: ParsedPairingInput,
        isAutoPair: Boolean,
        allowDegradedRecovery: Boolean = false,
    ) {
        startPairing(context, isAutoPair, passwordLogin = false, allowDegradedRecovery = allowDegradedRecovery) { parsed }
    }

    private fun startPairing(
        context: Context,
        isAutoPair: Boolean,
        passwordLogin: Boolean,
        allowDegradedRecovery: Boolean = false,
        resolveInput: suspend () -> ParsedPairingInput,
    ) {
        val stage = when {
            passwordLogin -> "password_login"
            isAutoPair -> "auto_pair"
            else -> "probe"
        }
        synchronized(runtime.hubStorageLock) {
            recoveryGate.nextRequestSeq()
            dismissPendingPairLink(resumeDeferredStartupRestore = false, clearDeferredStartupRestore = false)
            pairing.start(defaultScope) { attempt ->
                pairing.whileCurrent(attempt) {
                    state.update {
                        it.copy(
                            autoPairingInProgress = isAutoPair,
                            settingsOpen = if (isAutoPair) false else it.settingsOpen,
                            activeWebDestination = if (isAutoPair) null else it.activeWebDestination,
                            pairingStatus = PairingStatus.Connecting(stage),
                        )
                    }
                } ?: return@start
                try {
                    val parsed = resolveInput()
                    currentCoroutineContext().ensureActive()
                    completePairingWithParsed(context, parsed, attempt, isAutoPair, allowDegradedRecovery)
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (error: Exception) {
                    pairing.whileCurrent(attempt) {
                        state.update {
                            it.copy(
                                pairingStatus = PairingStatus.Failed(
                                    SpatialErrorFormatting.formatPairingFailure(error, it.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                } finally {
                    pairing.whileCurrent(attempt) {
                        state.update { it.copy(autoPairingInProgress = false) }
                    }
                    // Always re-evaluate deferred startup restoration after PairingJobs clears current,
                    // eliminating the lost-wakeup window when Settings closes during finalization.
                    defaultScope.launch(Dispatchers.IO) {
                        attempt.join()
                        val allowOpenSettings = synchronized(runtime.hubStorageLock) {
                            val userEditingPairing = state.value.settingsOpen &&
                                state.value.settingsSection == SettingsSection.Connection &&
                                (state.value.pairingLinkInput.isNotBlank() || state.value.pairingTokenInput.isNotBlank())
                            val shouldEvaluate = deferredRestorePendingAfterPairing &&
                                (!state.value.settingsOpen || deferredRestorePendingAfterDismiss) &&
                                !userEditingPairing &&
                                state.value.workspaceMode is WorkspaceMode.Unpaired &&
                                runtime.activeLiveConnection == null &&
                                runtime.activeDemoHub == null &&
                                state.value.pendingPairLinkConfirmation == null &&
                                recoveryGate.currentRetained() == null &&
                                activeQrLookupSeq == null
                            if (shouldEvaluate) deferredRestorePendingAfterDismiss else null
                        }
                        if (allowOpenSettings != null) {
                            resumeDeferredStartupRestoreIfIdle(allowWhileSettingsOpen = allowOpenSettings)
                        }
                    }
                }
            }
        }
    }

    private suspend fun completePairingWithParsed(
        context: Context,
        parsed: ParsedPairingInput,
        attempt: Job,
        isAutoPair: Boolean,
        allowDegradedRecovery: Boolean = false,
    ) {
        val isLoopbackInitiated = PairingInputParser.isLoopbackPairing(parsed)
        val paired = pairThroughWay(parsed, attempt)
        val activation = pairing.whileCurrent(attempt) {
            val allowedUrls = SpatialHubEndpoints.pairedHubUrls(paired, SecureHubStore.loadNonMigrating(context), isLoopbackInitiated)
            if (allowedUrls.isEmpty()) {
                state.update {
                    it.copy(
                        autoPairingInProgress = false,
                        pairingStatus = PairingStatus.Failed("invalid_hub_endpoint"),
                    )
                }
                return@whileCurrent null
            }
            val primaryAddress = allowedUrls.first()
            val filteredCandidates = allowedUrls.drop(1)
            val candidateHub = SecureHubStore.StoredHub(
                hubId = paired.hubId,
                address = primaryAddress,
                token = paired.token,
                fingerprint = paired.fingerprint,
                deviceId = paired.deviceId,
                candidates = filteredCandidates,
                systemOrigins = paired.systemOrigins,
            )
            var saveOutcome = persistPairedHubWithOutcome(
                context = context,
                hubId = paired.hubId,
                address = primaryAddress,
                token = paired.token,
                fingerprint = paired.fingerprint,
                deviceId = paired.deviceId,
                candidates = filteredCandidates,
                systemOrigins = paired.systemOrigins,
            )
            if (saveOutcome is SecureHubStore.SaveOutcome.TooManyRoutes) {
                state.update {
                    it.copy(
                        autoPairingInProgress = false,
                        pairingStatus = PairingStatus.Failed("too_many_routes"),
                    )
                }
                return@whileCurrent null
            }
            if (saveOutcome !is SecureHubStore.SaveOutcome.Saved) {
                val isDegraded = SecureHubStore.loadRosterResult(context, migrateLegacyPlaintext = false) is SecureHubStore.RosterLoadResult.Degraded
                if (isDegraded && allowDegradedRecovery) {
                    if (SecureHubStore.replaceDegradedRosterWithSingleHub(context, candidateHub)) {
                        saveOutcome = SecureHubStore.SaveOutcome.Saved
                    }
                }
                if (saveOutcome !is SecureHubStore.SaveOutcome.Saved) {
                    val resetsRoster = SecureHubStore.loadRosterResult(context, migrateLegacyPlaintext = false) is SecureHubStore.RosterLoadResult.Degraded
                    val credential = PairingRecoveryGate.PendingCredential(
                        hub = candidateHub,
                        url = parsed.url,
                        requestKey = pairingRequestKey(parsed),
                        isAutoPair = isAutoPair,
                        resetsRoster = resetsRoster,
                    )
                    recoveryGate.retain(credential)
                    presentRetainedRecoveryPrompt(credential)
                    return@whileCurrent null
                }
            }
            connectLiveHubLocked(
                hubId = paired.hubId,
                address = primaryAddress,
                token = paired.token,
                fingerprint = paired.fingerprint,
                deviceId = paired.deviceId,
                candidates = filteredCandidates,
                systemOrigins = paired.systemOrigins,
                landOnAssistant = isAutoPair,
            )
        } ?: return
        onFinalizeCancelVoice(activation.previousResources.voiceCutoffToken)
        activation.previousResources.demoHub?.close()
        activation.previousResources.liveConnection?.close()
        portPreviewCoordinator?.closeAsync(activation.previousResources.portOpener)
        activateLiveConnectionIfCurrent(activation)
    }

    private suspend fun pairThroughWay(parsed: ParsedPairingInput, attempt: Job): PairedHub = sshTunnel.pair(
        addresses = listOf(parsed.url) + parsed.alternates,
        loopbackLink = PairingInputParser.isLoopbackPairing(parsed),
        onTunnel = {
            pairing.whileCurrent(attempt) {
                state.update { it.copy(pairingStatus = PairingStatus.Connecting(SpatialAppController.SSH_TUNNEL_STAGE)) }
            }
        },
    ) { addresses, onStage -> redeemPairing(parsed, addresses, attempt, onStage) }

    private suspend fun redeemPairing(
        parsed: ParsedPairingInput,
        addresses: List<String>,
        attempt: Job,
        onStage: (PairingStage) -> Unit,
    ): PairedHub = HubPairingClient(
        expectedHubId = parsed.hubId,
        fingerprint = parsed.fingerprint,
        addresses = addresses,
        version = BuildConfig.VERSION_NAME,
        systemOrigins = parsed.systemOrigins,
    ).use { client ->
        client.pair(
            token = parsed.token,
            deviceName = SpaceProSshTunnel.DEVICE_NAME,
            deviceId = parsed.deviceId,
        ) { progress ->
            onStage(progress.stage)
            pairing.whileCurrent(attempt) {
                state.update { it.copy(pairingStatus = PairingStatus.Connecting(progress.stage.name)) }
            }
        }
    }

    fun applySshRoute() {
        val (connection, tunnels) = synchronized(runtime.hubStorageLock) {
            val connection = runtime.activeLiveConnection ?: return
            val hubId = runtime.activeHubId ?: return
            val address = runtime.activeHubUrl ?: return
            connection to sshTunnel.tunnelsFor(hubId, address)
        }
        connection.updateTunnels(tunnels)
    }

    fun disconnectHub(context: Context) {
        val app = context.applicationContext
        runtime.appContext = app
        var previousResources: TeardownResources? = null
        var ticket: DisconnectPersistenceCoalescer.Ticket? = null
        var previousHubId: String? = null
        synchronized(runtime.hubStorageLock) {
            val activeId = runtime.activeHubId
            val isUnpaired = state.value.workspaceMode is WorkspaceMode.Unpaired
            val nextTicket = disconnectCoalescer.beginOrCoalesce(
                activeHubId = activeId,
                isUnpaired = isUnpaired,
                nextGeneration = {
                    previousResources = teardownActiveHubLocked(cancelPairing = true)
                    runtime.lifecycleGen
                },
            ) ?: return
            previousHubId = activeId
            ticket = nextTicket
            state.update {
                SpatialUiState(
                    selectedLanguageTag = it.selectedLanguageTag,
                    spatialAppearance = it.spatialAppearance,
                    spatialTypographyScale = it.spatialTypographyScale,
                    preferMacDesktopWebShell = it.preferMacDesktopWebShell,
                    sidebarCollapsed = it.sidebarCollapsed,
                    overviewWindowOpen = it.overviewWindowOpen,
                    overviewExcludedByFocus = runtime.overviewExcludedByFocus,
                    overviewFocusEpoch = runtime.overviewFocusEpoch,
                    detachedFocusEpoch = sessionStreamCoordinator.detachedFocusEpochLocked(),
                    remoteScreenFocusEpoch = runtime.remoteScreenFocusEpoch,
                    savedWorkspace = null,
                    customDeskPresets = emptyList(),
                    activeCustomDeskPresetId = null,
                    workspaceMode = WorkspaceMode.Unpaired,
                    pairingStatus = PairingStatus.Idle,
                    swarmBoard = SpatialSwarmBoardState(hubGeneration = runtime.lifecycleGen),
                    machineTelemetry = SpatialMachineTelemetryState(hubGeneration = runtime.lifecycleGen),
                    machineManagement = SpatialMachineManagementState(hubGeneration = runtime.lifecycleGen),
                    computerPairing = it.computerPairing,
                    portPreview = it.portPreview,
                    serverSettings = SpatialServerSettingsState(hubGeneration = runtime.lifecycleGen),
                    assistantThreads = SpatialAssistantThreadsState(hubGeneration = runtime.lifecycleGen),
                    assistantMemory = SpatialAssistantMemoryState(hubGeneration = runtime.lifecycleGen),
                    assistantRoutines = SpatialAssistantRoutinesState(hubGeneration = runtime.lifecycleGen),
                    assistantModels = SpatialAssistantModelsState(hubGeneration = runtime.lifecycleGen),
                    assistantGovernance = SpatialAssistantGovernanceState(hubGeneration = runtime.lifecycleGen),
                )
            }
        }
        val activeTicket = ticket ?: return
        defaultScope.launch(Dispatchers.IO) {
            val shouldProbe = synchronized(runtime.hubStorageLock) {
                if (!disconnectCoalescer.shouldExecute(activeTicket)) {
                    return@synchronized false
                }
                val cleared = clearPersistedHub(app, activeTicket.hubId)
                disconnectCoalescer.finish(activeTicket)
                val sameGen = runtime.lifecycleGen == activeTicket.probeGeneration
                if (!cleared && sameGen) {
                    state.update { it.copy(pairingStatus = PairingStatus.Failed("secure_storage_unavailable")) }
                }
                sameGen
            }
            if (shouldProbe) {
                probeLocalMacHub(expectedGeneration = activeTicket.probeGeneration, requireUnpaired = true)
            }
        }
        previousResources?.let { resources ->
            onFinalizeCancelVoice(resources.voiceCutoffToken)
            resources.demoHub?.close()
            resources.liveConnection?.close()
            portPreviewCoordinator?.closeAsync(resources.portOpener)
        }
        previousHubId?.let { sshTunnel.ways.close(it) }
    }

    /**
     * Takes the module flags among [features], which the default assistant runs with now: from each hello, and from the
     * managers roster, because a module switched while the connection stays up brings no new hello.
     * Caller MUST hold [SpatialHubRuntime.hubStorageLock].
     */
    fun onHubModulesLocked(features: Collection<String>) {
        val flags = HubModuleFlags.of(features)
        if (flags == state.value.hubModuleFlags) return
        state.update { it.copy(hubModuleFlags = flags) }
        val hubId = runtime.activeHubId ?: return
        runtime.appContext?.let { HubModuleFlags.save(it, hubId, flags) }
    }

    internal fun connectLiveHubForTest(hubId: String, address: String): Boolean = synchronized(runtime.hubStorageLock) {
        connectLiveHubLocked(hubId = hubId, address = address, token = "tok", fingerprint = null, deviceId = null) != null
    }

    private fun connectLiveHubLocked(
        hubId: String,
        address: String,
        token: String,
        fingerprint: String?,
        deviceId: String?,
        candidates: List<String> = emptyList(),
        systemOrigins: Set<String> = emptySet(),
        landOnAssistant: Boolean = false,
        composerRecovery: SpatialMessageSendCoordinator.ComposerRecoverySnapshot? = null,
    ): LiveHubActivation? {
        val allowedUrls = SpatialHubEndpoints.filterAllowedHubUrls(address, candidates)
        if (allowedUrls.isEmpty()) {
            state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_hub_endpoint")) }
            return null
        }
        val activeAddress = allowedUrls.first()
        val previousResources = teardownActiveHubLocked(
            cancelPairing = false,
            preservedPhotoIds = composerRecovery?.preservedPhotoIds ?: emptySet(),
            suppressComposerReset = composerRecovery != null,
        )
        disconnectCoalescer.invalidateForLiveReconnect(hubId)
        deferredStartupRestoreContext = null
        deferredRestorePendingAfterPairing = false
        deferredRestorePendingAfterDismiss = false
        val hubGen = runtime.lifecycleGen
        val childScope = runtime.createHubCoroutineScopeLocked(defaultScope)
        val hubScope = HubScope(hubId, UUID.randomUUID().toString())
        val endpoints = allowedUrls.map { Endpoint(it, if (PairingInputParser.isLoopbackUrl(it)) "lan" else "manual") }
        val config = HubConnectionConfig(
            hubId = hubId,
            fingerprint = fingerprint,
            token = token,
            endpoints = endpoints,
            version = BuildConfig.VERSION_NAME,
            systemOrigins = systemOrigins,
            deviceId = deviceId,
            // R21-P1-7 / R34-P1-2: Subscribe to hub `managers` roster pushes and `extension_operations` lifecycle
            // events so remote default-manager changes or remote uninstalls immediately invalidate local trust authority!
            clientFeatures = setOf("managers", "extension_operations"),
            tunnels = sshTunnel.tunnelsFor(hubId, activeAddress),
        )
        lateinit var chatTransport: HubChatTransport
        lateinit var messageTransport: HttpMessageTransport
        lateinit var terminalTransport: HubTerminalTransport
        lateinit var inboxTransport: HttpInboxAssistantTransport
        val connection = OkHttpHubConnection(
            config = config,
            initialNetwork = lastKnownNetwork,
            onReady = { conn ->
                // Reset any stale prior-socket grants ONCE while preserving terminals already subscribed on this
                // exact socket generation, and immediately resubscribe remaining tracked terminals BEFORE HTTP
                // hydration starts so slow HTTP calls or the 8s onReady timeout never strand terminal streams.
                val readySockGen = conn.currentHello.value?.generation
                terminalCoordinator.onSocketReconnectReset(hubGen, preserveSocketGen = readySockGen)
                for (key in sessionStreamCoordinator.trackedTerminalsSnapshot()) {
                    if (!runtime.isCurrentLiveConnection(hubGen, conn)) break
                    if (terminalCoordinator.isSubscribedOnCurrentSocket(key)) continue
                    sessionStreamCoordinator.subscribeTerminalIfStillTracked(
                        hubGen = hubGen,
                        connection = conn,
                        terminalTransport = terminalTransport,
                        sessionKey = key,
                        isReconnect = true,
                    )
                }
                swarmBoardCoordinator.onHubReconnected(hubGen)
                // R21-P1-7 / R30-P1-1 / R31-P1-1: Advance extension listing authority generation on reconnect so any
                // pre-disconnect listing completing later cannot restore extensionsAuthoritative=true!
                synchronized(runtime.hubStorageLock) {
                    if (runtime.isCurrentLiveConnection(hubGen, conn)) {
                        parityCoordinator.invalidateExtensionsAuthorityLocked()
                        // R50-P1-2: Extension operation events are not replayed across reconnects; clear historical
                        // alias mappings on reconnect so missed uninstall+reinstall cannot misclassify a new package!
                        extensionsCoordinator?.clearRenamedAliasesOnReconnectLocked(hubGen)
                        // R56-P1-5: Invalidate undispatched uninstall consent (including concrete detail prompts!)
                        // on actual socket reconnect so missed operation events cannot let stale consent delete a
                        // replaced installation, while keeping ordinary ManagersEvent roster notifications distinct!
                        extensionMarketsCoordinator?.onSocketReconnectedLocked(hubGen)
                        // Wave 45 P1-1: Invalidate live destructive computer removal consent on socket reconnect
                        // until fresh roster authority is observed on the replacement socket generation.
                        machineManagementCoordinator?.onSocketReconnectedLocked(hubGen, conn, readySockGen)
                        // Wave 46 P1-R3-01 & P1-R5-02: Invalidate pairing roster & machine authority on socket reconnect.
                        computerPairingCoordinator?.onSocketReconnectedLocked(hubGen, readySockGen)
                        // R53-P2-14: Reset bounded deferred clear-guard retry budget across WebSocket reconnect!
                        resetDeferredClearGuardRetryOnReconnectLocked(hubGen)
                    }
                }
                assistantGovernanceCoordinator?.onManagersRosterInvalidated(hubGen)
                assistantModelsCoordinator?.onManagersRosterInvalidated(hubGen)
                extensionMarketsCoordinator?.onManagersRosterInvalidated(hubGen)
                extensionsCoordinator?.onManagersRosterInvalidated(hubGen)
                // R55-P1-1 / R56-P1-2: Publish socket readiness to extension coordinators ONLY AFTER reconnect and
                // roster invalidation have completed so detail writes and uninstalls cannot start in the startup window!
                synchronized(runtime.hubStorageLock) {
                    if (runtime.isCurrentLiveConnection(hubGen, conn) && conn.currentHello.value?.generation == readySockGen) {
                        extensionsCoordinator?.markSocketReadyLocked(hubGen, conn, readySockGen)
                        extensionMarketsCoordinator?.markSocketReadyLocked(hubGen, conn, readySockGen)
                        machineManagementCoordinator?.markSocketReadyLocked(hubGen, conn, readySockGen)
                    }
                }
                refreshLiveSnapshot(
                    hubGen = hubGen,
                    connection = conn,
                    hubScope = hubScope,
                    childScope = childScope,
                    chatTransport = chatTransport,
                    messageTransport = messageTransport,
                    terminalTransport = terminalTransport,
                    inboxTransport = inboxTransport,
                )
            },
            connectOnCreation = false,
            ways = sshTunnel.ways,
        )
        chatTransport = HubChatTransport(connection)
        messageTransport = HttpMessageTransport(hubScope, connection, childScope)
        terminalTransport = HubTerminalTransport(connection)
        inboxTransport = HttpInboxAssistantTransport(hubId, connection) { runtime.isCurrentLiveConnection(hubGen, connection) }
        val inboxActionsTransport = HttpInboxActionsTransport(
            client = connection.http.client,
            endpoint = { (connection.route.value?.endpoint?.url ?: throw HubFailure(HubError.NoNetwork)).toHttpUrl() },
            token = token,
            isCurrent = { runtime.isCurrentLiveConnection(hubGen, connection) },
        )
        val tasksApi = HttpTasksApi(connection)
        val extensionMgmt = HttpExtensionManagement(connection, flowOf(true))
        val composerService = HttpChatComposerService(
            hubScope,
            messageTransport,
            connection,
            token,
            onRetryDelivery = { _, _, _, _ -> },
            onPairingExpired = {},
            isCurrent = { runtime.activeHubScope === hubScope },
        )

        runtime.activeLiveConnection = connection
        runtime.verifiedSingleOwnerConnection = if (config.members.isEmpty()) connection else null
        runtime.terminalHttpIncompatible = false
        runtime.activeWebViewAuth = HubWebViewAuth(connection)
        runtime.activeUrlSigner = HubUrlSigner(connection)
        runtime.activeChatTransport = chatTransport
        runtime.activeMessageTransport = messageTransport
        runtime.activeComposerService = composerService
        runtime.activeImageLimits = { connection.imageLimits.value }
        runtime.activeTerminalTransport = terminalTransport
        runtime.activeInboxTransport = inboxTransport
        runtime.activeInboxActionsTransport = inboxActionsTransport
        runtime.activeTasksApi = tasksApi
        runtime.activeReviewApi = HttpReviewApi(connection) { runtime.isCurrentLiveConnection(hubGen, connection) }
        runtime.activeExtensionManagement = extensionMgmt
        runtime.activeHubScope = hubScope
        runtime.activeHubId = hubId
        runtime.activeHubUrl = activeAddress
        runtime.activeCandidates = allowedUrls.drop(1)
        runtime.activeToken = token
        runtime.activeDeviceId = deviceId
        runtime.activeFingerprint = fingerprint
        runtime.activeSystemOrigins = systemOrigins

        val initialWebAccess = runtime.resolveHubWebAccessLocked()
        val savedHubWorkspace = runtime.appContext?.let { SpatialWorkspacePrefs.load(it, hubId) }
        val savedHubCustomPresets = runtime.appContext?.let {
            SpatialWorkspacePrefs.loadCustomPresets(it, hubId)
        }.orEmpty()
        val savedHubModuleFlags = runtime.appContext?.let { HubModuleFlags.load(it, hubId) }.orEmpty()

        val preparedRecovery = composerRecovery?.let {
            messageSendCoordinator.prepareAndRestoreComposerRecoveryLocked(it)
        }

        state.update { current ->
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live(activeAddress, hubId, ConnectionState.Connecting),
                primaryDestination = if (landOnAssistant) PrimaryDestination.Assistant else current.primaryDestination,
                selectedLanguageTag = current.selectedLanguageTag,
                spatialAppearance = current.spatialAppearance,
                spatialTypographyScale = current.spatialTypographyScale,
                preferMacDesktopWebShell = current.preferMacDesktopWebShell,
                webShellRoute = current.webShellRoute,
                webShellRouteEpoch = current.webShellRouteEpoch,
                drafts = preparedRecovery?.drafts ?: emptyMap(),
                composerGenerations = preparedRecovery?.composerGenerations ?: emptyMap(),
                pendingPhotos = preparedRecovery?.pendingPhotos ?: emptyMap(),
                sidebarCollapsed = savedHubWorkspace?.sidebarCollapsed ?: current.sidebarCollapsed,
                overviewWindowOpen = current.overviewWindowOpen,
                overviewExcludedByFocus = runtime.overviewExcludedByFocus,
                overviewFocusEpoch = runtime.overviewFocusEpoch,
                detachedFocusEpoch = sessionStreamCoordinator.detachedFocusEpochLocked(),
                savedWorkspace = savedHubWorkspace,
                hubModuleFlags = savedHubModuleFlags,
                activeDeskPreset = null,
                customDeskPresets = savedHubCustomPresets,
                activeCustomDeskPresetId = null,
                hubWebAccess = initialWebAccess,
                localHubProbe = current.localHubProbe.copy(probing = false),
                remoteScreenCredentials = RemoteScreenTargets.credentialsFor(initialWebAccess, activeAddress, token, fingerprint, systemOrigins),
                remoteScreenFocusEpoch = runtime.remoteScreenFocusEpoch,
                swarmBoard = SpatialSwarmBoardState(hubGeneration = hubGen),
                machineTelemetry = SpatialMachineTelemetryState(hubGeneration = hubGen),
                machineManagement = SpatialMachineManagementState(hubGeneration = hubGen),
                computerPairing = SpatialComputerPairingState(hubGeneration = hubGen),
                portPreview = SpatialPortPreviewState(
                    hubGeneration = hubGen,
                    customConfigEpochFloor = portPreviewCoordinator?.currentCustomConfigEpochFloorLocked() ?: 0L,
                ),
                serverSettings = SpatialServerSettingsState(hubGeneration = hubGen),
            )
        }
        preparedRecovery?.let {
            photoCoordinator.resumeRecoveredPhotosLocked(
                recovery = it.photoRecovery,
                hubScope = hubScope,
                activeScope = childScope,
            )
        }

        sessionStreamCoordinator.attachHubCollectorsLocked(
            connection = connection,
            hubGen = hubGen,
            activeScope = childScope,
            chatTransport = chatTransport,
            hubScope = hubScope,
        )
        connectionStateCollectorSeq += 1L
        val collectorSeq = connectionStateCollectorSeq
        connectionStateJob?.cancel()
        connectionStateJob = childScope.launch {
            connection.state.collect { connState ->
                var reviewsToRefresh = emptyList<SessionKey>()
                var revokedPortOpener: java.io.Closeable? = null
                synchronized(runtime.hubStorageLock) {
                    // P1-03(R21): Reject emissions from a canceled/superseded collector or after terminal HTTP
                    // incompatibility has been recorded so an in-flight emission waiting on `hubStorageLock`
                    // can NEVER overwrite `AppTooOld` / `HubTooOld`!
                    if (runtime.lifecycleGen != hubGen ||
                        runtime.activeLiveConnection !== connection ||
                        runtime.terminalHttpIncompatible ||
                        connectionStateCollectorSeq != collectorSeq
                    ) return@collect
                    val revoked = connState == ConnectionState.Revoked
                    val incompatible = connState == ConnectionState.AppTooOld || connState == ConnectionState.HubTooOld
                    val wave46Terminal = revoked || incompatible
                    if (revoked) {
                        revokedPortOpener = invalidateOnLiveRevocationLocked()
                    } else if (incompatible) {
                        // P2-01(R20) & P2-04(R25): Reset Wave 46, snapshot refreshes, and published
                        // `machineManagement` UI slice identically to HTTP incompatibility while keeping
                        // `terminalHttpIncompatible = false` so the reusable Core connection can recover!
                        revokedPortOpener = invalidateOnLiveRevocationLocked(resetPublishedManagement = true)
                    }
                    // R31-P1-1: Advance listing-specific authority generation on connection loss so any in-flight
                    // pre-disconnect listing cannot restore extensionsAuthoritative=true when it later finishes!
                    if (connState != ConnectionState.Online) {
                        parityCoordinator.invalidateExtensionsAuthorityLocked()
                    }
                    val machineMgmtConnTransition = if (!wave46Terminal) {
                        machineManagementCoordinator?.prepareConnectionStateTransitionLocked(hubGen, connection, connState)
                    } else {
                        null
                    }
                    val refreshedWeb = runtime.resolveHubWebAccessLocked()
                    state.update { current ->
                        val mode = current.workspaceMode as? WorkspaceMode.Live ?: return@update current
                        val liveUrl = connection.route.value?.endpoint?.url ?: mode.hubAddress
                        if (connState == ConnectionState.Online) {
                            reviewsToRefresh = current.sessionReviews.entries
                                .filter { (_, st) -> st.status?.running == true || st.error != null || st.pickerOpen }
                                .map { it.key }
                        }
                        val updatedCreds = RemoteScreenTargets.credentialsFor(refreshedWeb, liveUrl, token, fingerprint, systemOrigins)
                        val updatedTargets = RemoteScreenTargets.rehydrateForRoute(
                            targets = current.remoteScreenTargets,
                            credentials = updatedCreds,
                        )
                        runtime.invalidateRemoteScreenPhasesForRouteChangeLocked(
                            previousTargets = current.remoteScreenTargets,
                            updatedTargets = updatedTargets,
                            previousCredentials = current.remoteScreenCredentials,
                            updatedCredentials = updatedCreds,
                        )
                        current.copy(
                            workspaceMode = mode.copy(hubAddress = liveUrl, connectionState = connState),
                            hubWebAccess = refreshedWeb,
                            remoteScreenCredentials = updatedCreds,
                            remoteScreenTargets = updatedTargets,
                            remoteScreenRouteEpoch = runtime.remoteScreenRouteEpoch,
                            // R30-P1-1: Invalidate installed-extension authority whenever the hub connection drops or reconnects.
                            hubParity = if (connState != ConnectionState.Online && current.hubParity.extensionsAuthoritative) {
                                current.hubParity.copy(extensionsAuthoritative = false)
                            } else {
                                current.hubParity
                            },
                            serverSettings = if (revoked) SpatialServerSettingsState(hubGeneration = hubGen) else current.serverSettings,
                            machineManagement = if (wave46Terminal) {
                                SpatialMachineManagementState(hubGeneration = hubGen)
                            } else {
                                machineManagementCoordinator?.applyConnectionStateTransition(
                                    current.machineManagement,
                                    machineMgmtConnTransition,
                                ) ?: current.machineManagement
                            },
                            computerPairing = if (wave46Terminal) {
                                SpatialComputerPairingState(
                                    hubGeneration = hubGen,
                                    sessionToken = current.computerPairing.sessionToken,
                                )
                            } else {
                                current.computerPairing
                            },
                            portPreview = if (wave46Terminal) {
                                SpatialPortPreviewState(
                                    hubGeneration = hubGen,
                                    customConfigEpochFloor = portPreviewCoordinator?.currentCustomConfigEpochFloorLocked() ?: 0L,
                                )
                            } else {
                                current.portPreview
                            },
                        )
                    }
                    // Wave 46 P1-R3-01 & P2-01(R20): Invalidate pairing roster authority on disconnect (so Loading
                    // never stalls and stale online assistants cannot survive an outage) and refresh open Add form
                    // once Online again (after state.workspaceMode already reflects connState).
                    if (!wave46Terminal) {
                        computerPairingCoordinator?.onConnectionStateChangedLocked(hubGen, connState)
                    }
                }
                portPreviewCoordinator?.closeAsync(revokedPortOpener)
                reviewsToRefresh.forEach(onRefreshSessionReview)
            }
        }
        featureStateJob?.cancel()
        featureStateJob = childScope.launch {
            connection.serverFeatures.collect { features ->
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return@collect
                    state.update { it.copy(hubFeatures = features) }
                    machineManagementCoordinator?.onHubFeaturesUpdatedLocked(hubGen, features)
                }
                starredMessagesCoordinator.onHubFeaturesChanged()
                agentLifecycleCoordinator.onHubFeaturesChanged(features, hubGen)
                terminalPanesCoordinator.onHubFeaturesChanged(features, hubGen)
            }
        }
        tunnelStatusJob?.cancel()
        tunnelStatusJob = childScope.launch {
            combine(connection.state, connection.tunnel) { connState, tunnel -> (connState == ConnectionState.Online) to (tunnel != null) }
                .collect { (online, routed) ->
                    synchronized(runtime.hubStorageLock) {
                        if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return@collect
                        sshTunnel.show(hubId, online, routed)
                    }
                }
        }
        sshTunnel.show(hubId)
        socketHelloJob?.cancel()
        socketHelloJob = childScope.launch {
            connection.currentHello.collect { hello ->
                synchronized(runtime.hubStorageLock) {
                    if (runtime.isCurrentLiveConnection(hubGen, connection)) {
                        hello?.let { onHubModulesLocked(it.hello.features) }
                        extensionsCoordinator?.onSocketHelloChangedLocked(hubGen, connection, hello?.generation)
                        extensionMarketsCoordinator?.onSocketHelloChangedLocked(hubGen, connection, hello?.generation)
                        machineManagementCoordinator?.onSocketHelloChangedLocked(hubGen, connection, hello?.generation)
                        computerPairingCoordinator?.onSocketHelloChangedLocked(hubGen, connection, hello?.generation)
                    }
                }
                // Reset terminal grants ONLY when the underlying socket actually drops (`hello == null`),
                // never on temporary slow-ping `Connecting` degradation of the same live socket.
                if (hello == null) {
                    terminalCoordinator.onSocketReconnectReset(hubGen, onlyIfDisconnected = true)
                }
            }
        }
        routeStateJob?.cancel()
        routeStateJob = childScope.launch {
            connection.route.collect { route ->
                val url = route?.endpoint?.url
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return@collect
                    serverSettingsCoordinator.onHubRouteChangedLocked(hubGen)
                    if (url != null) {
                        agentModesCoordinator.onHubRouteChangedLocked(hubGen, url)
                        val refreshedWeb = runtime.resolveHubWebAccessLocked()
                        val updatedCredentials = RemoteScreenTargets.credentialsFor(refreshedWeb, url, token, fingerprint, systemOrigins)
                        state.update { current ->
                            val mode = current.workspaceMode as? WorkspaceMode.Live ?: return@update current
                            val updatedTargets = RemoteScreenTargets.rehydrateForRoute(
                                targets = current.remoteScreenTargets,
                                credentials = updatedCredentials,
                            )
                            runtime.invalidateRemoteScreenPhasesForRouteChangeLocked(
                                previousTargets = current.remoteScreenTargets,
                                updatedTargets = updatedTargets,
                                previousCredentials = current.remoteScreenCredentials,
                                updatedCredentials = updatedCredentials,
                            )
                            current.copy(
                                workspaceMode = mode.copy(hubAddress = url),
                                hubWebAccess = refreshedWeb,
                                remoteScreenCredentials = updatedCredentials,
                                remoteScreenTargets = updatedTargets,
                                remoteScreenRouteEpoch = runtime.remoteScreenRouteEpoch,
                            )
                        }
                    }
                }
            }
        }
        return LiveHubActivation(
            generation = hubGen,
            connection = connection,
            previousResources = previousResources,
        )
    }

    internal fun currentSnapshotSeqForTest(): Long = synchronized(runtime.hubStorageLock) { snapshotSeq }

    /**
     * Records a terminal HTTP incompatibility (`app_too_old` / `hub_too_old`) from an authenticated
     * single-owner `/api/v1/machines` request (`P1-02(R18)`): halts the connection cleanly via
     * `connection.close()` (NEVER calling `reconnect()`, which resets compatibility to `HubCompat.Ok`),
     * publishes `ConnectionState.AppTooOld` / `ConnectionState.HubTooOld`, and retires live resources.
     */
    internal fun recordTerminalIncompatibleFromHttp(
        hubGen: Long,
        connection: OkHttpHubConnection,
        expectedRoute: HubRoute,
        startSocketGen: Long,
        compat: persona.core.contracts.api.HubCompat,
    ) {
        val targetState = when (compat) {
            persona.core.contracts.api.HubCompat.AppTooOld -> ConnectionState.AppTooOld
            persona.core.contracts.api.HubCompat.HubTooOld -> ConnectionState.HubTooOld
            else -> return
        }
        var openerToClose: java.io.Closeable? = null
        var shouldCloseConnection = false
        synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return
            if (connection.state.value == ConnectionState.Revoked) return
            val currentRoute = liveRouteOverrideForTest?.invoke() ?: connection.route.value
            if (currentRoute !== expectedRoute) return
            val currentSocketGen = liveSocketGenerationOverrideForTest?.invoke() ?: connection.currentHello.value?.generation
            if (currentSocketGen != startSocketGen) return
            connectionStateCollectorSeq += 1L
            connectionStateJob?.cancel()
            connectionStateJob = null
            runtime.terminalHttpIncompatible = true
            openerToClose = invalidateOnLiveRevocationLocked(resetPublishedManagement = true)
            parityCoordinator.invalidateExtensionsAuthorityLocked()
            shouldCloseConnection = true
            state.update { current ->
                val mode = current.workspaceMode as? WorkspaceMode.Live ?: return@update current
                current.copy(
                    workspaceMode = mode.copy(connectionState = targetState),
                    hubParity = if (current.hubParity.extensionsAuthoritative) {
                        current.hubParity.copy(extensionsAuthoritative = false)
                    } else {
                        current.hubParity
                    },
                )
            }
        }
        if (shouldCloseConnection) {
            connection.close()
        }
        openerToClose?.let { closeable ->
            defaultScope.launch(Dispatchers.IO) { val _ = runCatching { closeable.close() } }
        }
    }

    /**
     * Centralized Wave 46 terminal resource invalidation for both `Revoked` and `AppTooOld`/`HubTooOld`
     * (`P2-01(R20)`): cancels pairing jobs/polling and detaches the active port-preview opener for
     * off-lock teardown. Caller MUST hold [runtime.hubStorageLock].
     */
    private fun invalidateWave46OnTerminalUnavailableLocked(): java.io.Closeable? {
        computerPairingCoordinator?.invalidateOnLiveRevocationLocked()
        return portPreviewCoordinator?.invalidateOnLiveRevocationLocked()
    }

    /**
     * Invalidates in-flight snapshot authority, cancels pending snapshot refreshes, and clears
     * server-settings & machine-management caches/jobs when a live connection transitions to
     * `ConnectionState.Revoked`. Caller MUST hold [runtime.hubStorageLock].
     */
    internal fun invalidateOnLiveRevocationLocked(resetPublishedManagement: Boolean = false): java.io.Closeable? {
        snapshotSeq += 1L
        snapshotRefreshJob?.cancel()
        snapshotRefreshJob = null
        parityCoordinator.invalidateOnLiveRevocationLocked()
        machineMetricsCoordinator.invalidateOnLiveRevocationLocked()
        serverSettingsCoordinator.clearLocked()
        if (resetPublishedManagement) {
            machineManagementCoordinator?.resetPublishedStateOnTerminalUnavailableLocked()
        } else {
            machineManagementCoordinator?.clearLocked()
        }
        return invalidateWave46OnTerminalUnavailableLocked()
    }

    /**
     * Canonical production acceptance gate for an HTTP snapshot's machines list under [runtime.hubStorageLock]:
     * rejects older snapshot machines whenever a newer live `MachinesEvent`, accepted snapshot, or local mutation
     * has already advanced `machinesEventSeq` or `machinesRosterAuthoritySeq`.
     */
    internal fun acceptSnapshotMachinesLocked(
        machines: List<Machine>?,
        startMachinesEventSeq: Long?,
        startRosterAuthoritySeq: Long?,
    ): List<Machine>? {
        val eventsMatch = startMachinesEventSeq == null || runtime.machinesEventSeq == startMachinesEventSeq
        val rosterMatch = startRosterAuthoritySeq == null || runtime.machinesRosterAuthoritySeq == startRosterAuthoritySeq
        return if (eventsMatch && rosterMatch) machines else null
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun reconcileLiveSnapshotLocked(
        machines: List<Machine>?,
        sessions: List<Session>?,
        interactions: List<Interaction>?,
        mainAssistantId: String? = null,
        expectedSnapshotSeq: Long? = null,
        sourceSocketGen: Long? = null,
        snapshotStartRosterSeq: Long? = null,
        prebuiltMachineIndex: SpatialMachineIndexHolder? = null,
    ): SnapshotReconcileResult {
        val liveConnState = (state.value.workspaceMode as? WorkspaceMode.Live)?.connectionState
        val isTerminalLive = runtime.terminalHttpIncompatible ||
            liveConnState == ConnectionState.Revoked ||
            liveConnState == ConnectionState.AppTooOld ||
            liveConnState == ConnectionState.HubTooOld ||
            runtime.activeLiveConnection?.state?.value == ConnectionState.Revoked
        if (isTerminalLive || (expectedSnapshotSeq != null && snapshotSeq != expectedSnapshotSeq)) {
            return SnapshotReconcileResult(
                newlySelectedAssistant = null,
                departedSubscriptions = null,
                reviewerChanged = false,
                nextReviewerKey = null,
                sessionsToSubscribe = emptyList(),
                terminalsToResubscribe = emptyList(),
                confirmedRemovalKeys = emptyList(),
                promotedTerminalKeys = emptyList(),
                applied = false,
            )
        }
        var newlySelectedAssistant: SessionKey? = null
        var departedReviewerKey: SessionKey? = null
        var nextReviewerKey: SessionKey? = null
        var reviewerChanged = false
        val previousSessions = state.value.sessions
        // Reconcile against RAW authoritative Hub sessions first so preserved Starred stubs cannot mask removals (P1-#5).
        val confirmedRemovals = if (sessions != null) {
            agentModesCoordinator.reconcileSessionsLocked(sessions, complete = true)
            agentLifecycleCoordinator.reconcileSessionsLocked(sessions, complete = true)
        } else {
            emptyList()
        }
        if (confirmedRemovals.isNotEmpty()) {
            confirmedRemovals.forEach { runtime.searchOpenedSessions.remove(it) }
        }
        val mergedSessions = sessions?.let { runtime.mergePreservedSearchSessionsLocked(it) }
        val effectiveMainId = mainAssistantId?.takeIf(String::isNotBlank) ?: state.value.mainAssistantSessionId
        val initialAssistant = mergedSessions?.firstOrNull { it.assistant && it.sessionId == effectiveMainId }
            ?: mergedSessions?.firstOrNull { it.assistant }
        val resolvedMachineIndex = machines?.let { list ->
            prebuiltMachineIndex?.takeIf { it.matchOrNull(list) != null } ?: SpatialMachineIndexHolder.of(list)
        }
        val pairingReconcileApply: ((SpatialUiState) -> SpatialUiState)?
        val portReconcileApply: ((SpatialUiState) -> SpatialUiState)?
        val managementReconcileDelta = if (machines != null) {
            runtime.machinesRosterAuthoritySeq += 1L
            // P2-R5-01, P2-08(R22), P2-01(R34) & P2-01(R36): Sync incoming pending incarnation tokens
            // BEFORE management checks removal/rename consent, while preparing management BEFORE pairing!
            computerPairingCoordinator?.syncPendingIncarnationsForMachinesLocked(machines, resolvedMachineIndex)
            val mgmtDelta = machineManagementCoordinator?.prepareMachinesReconcileLocked(
                expectedHubGen = runtime.lifecycleGen,
                curState = state.value,
                machines = machines,
                sourceSocketGen = sourceSocketGen,
                isFromEventStream = false,
                snapshotStartRosterSeq = snapshotStartRosterSeq,
                prebuiltIndex = resolvedMachineIndex,
            )
            pairingReconcileApply = computerPairingCoordinator?.prepareMachinesReconcileLocked(
                machines = machines,
                sourceSocketGen = sourceSocketGen,
                prebuiltIndex = resolvedMachineIndex,
            )
            portReconcileApply = portPreviewCoordinator?.prepareMachinesReconcileLocked(
                machines = machines,
                prebuiltIndex = resolvedMachineIndex,
            )
            mgmtDelta
        } else {
            pairingReconcileApply = null
            portReconcileApply = null
            null
        }
        val telemetryReconcileDelta = if (machines != null) {
            machineMetricsCoordinator.prepareMachinesReconcileLocked(
                expectedHubGen = runtime.lifecycleGen,
                current = state.value,
                machines = machines,
                prebuiltIndex = resolvedMachineIndex,
            )
        } else {
            null
        }
        var deferredPortsSessions: List<Session>? = null
        var deferredPortsRemovals: Set<SessionKey>? = null
        state.update { current ->
            val selected = current.selectedAssistantSessionKey ?: initialAssistant?.key
            newlySelectedAssistant = selected.takeIf { current.selectedAssistantSessionKey == null }
            val withMachines = if (machines != null) {
                // P1-03(R17) & P2-08(R22): Attach shared off-lock prebuilt machine index atomically!
                val remoteReconciled = runtime.reconcileMachinesForRemoteScreenLocked(
                    current = current,
                    machines = machines,
                    prebuiltIndex = resolvedMachineIndex,
                )
                val mgmtReconciled = if (managementReconcileDelta != null && machineManagementCoordinator != null) {
                    machineManagementCoordinator.applyMachinesReconcileDelta(remoteReconciled, managementReconcileDelta)
                } else {
                    remoteReconciled
                }
                val telemetryReconciled = if (telemetryReconcileDelta != null) {
                    machineMetricsCoordinator.applyMachinesReconcileDelta(mgmtReconciled, telemetryReconcileDelta)
                } else {
                    mgmtReconciled
                }
                val pairingReconciled = if (pairingReconcileApply != null) {
                    pairingReconcileApply(telemetryReconciled)
                } else {
                    telemetryReconciled
                }
                if (portReconcileApply != null) {
                    portReconcileApply(pairingReconciled)
                } else {
                    pairingReconciled
                }
            } else {
                current
            }
            val nextSessions = mergedSessions ?: withMachines.sessions
            // P1-05, P1-03(R17) & P2-08(R22): Build discovered-ports index synchronously under lock ONLY
            // within the bounded <= 64 budget; defer oversized lists to off-lock construction after releasing lock!
            val nextPortsHolder = if (mergedSessions != null) {
                if (SpatialPortPreviewModel.isWithinSyncIndexBudget(nextSessions)) {
                    deferredPortsSessions = null
                    deferredPortsRemovals = null
                    SpatialDiscoveredPortsHolder.of(nextSessions, withMachines.agentLifecycle.pendingRemovals)
                } else {
                    deferredPortsSessions = nextSessions
                    deferredPortsRemovals = withMachines.agentLifecycle.pendingRemovals
                    withMachines.discoveredPortsHolder
                }
            } else {
                withMachines.discoveredPortsHolder
            }
            val refreshed = withMachines.copy(
                sessionsMutationSeq = if (sessions != null && withMachines.sessions !== nextSessions) {
                    withMachines.sessionsMutationSeq + 1L
                } else {
                    withMachines.sessionsMutationSeq
                },
                sessions = nextSessions,
                discoveredPortsHolder = nextPortsHolder,
                mainAssistantSessionId = mainAssistantId?.takeIf(String::isNotBlank) ?: withMachines.mainAssistantSessionId,
                selectedAssistantSessionKey = selected,
            )
            val updated = if (interactions == null) refreshed else refreshed.withPendingInteractions(interactions)
            val previousKey = sessionStreamCoordinator.subwindowSessionKey(current)
            nextReviewerKey = sessionStreamCoordinator.subwindowSessionKey(updated)
            reviewerChanged = interactions != null && current.subwindowMode is SubwindowMode.NeedsYouReviewer &&
                (updated.subwindowMode != current.subwindowMode || previousKey != nextReviewerKey)
            departedReviewerKey = previousKey?.takeIf { reviewerChanged && it != nextReviewerKey }
            updated
        }
        val departed = departedReviewerKey?.let { sessionStreamCoordinator.buildCleanupDeltaLocked(listOf(it)) }
        val promotedTerminals = if (sessions != null) {
            sessionStreamCoordinator.findPromotedStubTerminalsLocked(previousSessions)
        } else {
            emptyList()
        }
        val subPair = synchronized(runtime.terminalGridsLock) {
            sessionStreamCoordinator.snapshotAndTrackReconnectLocked(
                newlySelectedAssistant = newlySelectedAssistant,
                reviewerChanged = reviewerChanged,
                nextReviewerKey = nextReviewerKey,
            )
        }
        return SnapshotReconcileResult(
            newlySelectedAssistant = newlySelectedAssistant,
            departedSubscriptions = departed,
            reviewerChanged = reviewerChanged,
            nextReviewerKey = nextReviewerKey,
            sessionsToSubscribe = subPair.first,
            terminalsToResubscribe = subPair.second,
            confirmedRemovalKeys = confirmedRemovals,
            promotedTerminalKeys = promotedTerminals,
            deferredPortsSessions = deferredPortsSessions,
            deferredPortsRemovals = deferredPortsRemovals,
        )
    }

    suspend fun refreshLiveSnapshot(
        hubGen: Long,
        connection: OkHttpHubConnection,
        hubScope: HubScope,
        childScope: CoroutineScope,
        chatTransport: ChatTransport,
        messageTransport: HttpMessageTransport,
        terminalTransport: persona.core.contracts.api.TerminalTransport,
        inboxTransport: HttpInboxAssistantTransport,
        driftRetryAttempt: Int = 0,
    ): Boolean {
        val fetchSnapshotSeq: Long
        val startMachinesSeq: Long
        val startRosterAuthoritySeq: Long
        val startInteractionsSeq: Long
        synchronized(runtime.hubStorageLock) {
            val isRevokedLive = connection.state.value == ConnectionState.Revoked ||
                (state.value.workspaceMode as? WorkspaceMode.Live)?.connectionState == ConnectionState.Revoked
            if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection || isRevokedLive) return false
            snapshotSeq += 1L
            fetchSnapshotSeq = snapshotSeq
            startMachinesSeq = runtime.machinesEventSeq
            startRosterAuthoritySeq = runtime.machinesRosterAuthoritySeq
            startInteractionsSeq = runtime.interactionsEventSeq
        }
        val startMachinesSocketGen = liveSocketGenerationOverrideForTest?.invoke()
            ?: connection.currentHello.value?.generation
        val startMachinesRoute = connection.route.value
        // Parallel snapshot hydration cuts reconnect latency up to 4x vs sequential fetches.
        // P1-05 & P2-01: Route production `/api/v1/machines` GET through Space Pro's bounded streaming
        // decoder (`buffered = false`, 16 MiB cap, strict `machines` JSON array required) so oversized or
        // malformed `{}` snapshots fail closed and preserve the last valid roster!
        // R30-P2-8: Capture full-session fetch order & baselines INSIDE the sessions child immediately before dispatch!
        val (machines, sessionsFetch, interactions, assistantInfo) = coroutineScope {
            val m = async {
                runCatching {
                    val overrideFetcher = machinesSnapshotFetcherForTest
                    when {
                        overrideFetcher != null -> overrideFetcher(connection, startMachinesRoute)
                        chatTransport is HubChatTransport -> {
                            // P1-01(R17) & P1-02(R18): Require authenticated socket generation and route
                            // terminal incompatibility directly to `recordTerminalIncompatibleFromHttp`!
                            val authSocketGen = startMachinesSocketGen
                            if (authSocketGen == null) {
                                null
                            } else {
                                LiveSpatialComputerPairingWire(
                                    connection = connection,
                                    expectedRoute = startMachinesRoute,
                                    expectedSocketGen = authSocketGen,
                                    verifiedSingleOwner = runtime.verifiedSingleOwnerConnection === connection,
                                    onTerminalIncompatible = { route, sockGen, compat ->
                                        recordTerminalIncompatibleFromHttp(
                                            hubGen = hubGen,
                                            connection = connection,
                                            expectedRoute = route,
                                            startSocketGen = sockGen,
                                            compat = compat,
                                        )
                                    },
                                ).machines()
                            }
                        }
                        else -> chatTransport.machines()
                    }
                }.onFailure { if (it is CancellationException) throw it }.getOrNull()
            }
            val s = async {
                val baselines = synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection || snapshotSeq != fetchSnapshotSeq) {
                        null
                    } else {
                        val discovery = defaultManagerDiscovery
                        val startHasObserved = discovery == null || discovery.hasObservedLocked(hubGen)
                        val startInvalidated = discovery != null && (!startHasObserved || discovery.isOwnershipInvalidatedLocked(hubGen))
                        val startObservedMgr = if (!startInvalidated) discovery?.observedManagerLocked(hubGen) else null
                        val startObservedEpoch = discovery?.ownerEstablishedSeqLocked(hubGen) ?: 0L
                        SessionsFetchBaselines(
                            fullSnapshotOrderSeq = runtime.nextFullSessionsSnapshotStartSeqLocked(),
                            startEventSeq = runtime.sessionsEventSeq,
                            startLocalPickSeqs = runtime.snapshotLocalCommittedPickSeqsLocked(),
                            startMs = runtime.nowMs(),
                            startObservedDefaultManager = startObservedMgr,
                            startObservedDefaultEpoch = startObservedEpoch,
                            startDefaultOwnershipInvalidated = startInvalidated,
                        )
                    }
                } ?: return@async null
                val raw = runCatching { chatTransport.sessions() }.onFailure { if (it is CancellationException) throw it }.getOrNull()
                Pair(baselines, raw)
            }
            val i = async { runCatching { chatTransport.interactions() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            val a = async { runCatching { inboxTransport.assistant() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            Quadruple(m.await(), s.await(), i.await(), a.await())
        }
        val sessions = sessionsFetch?.second
        val sessionBaselines = sessionsFetch?.first
        val startFullSessionsOrderSeq = sessionBaselines?.fullSnapshotOrderSeq ?: 0L
        val startEventSeq = sessionBaselines?.startEventSeq ?: 0L
        val startLocalPickSeqs = sessionBaselines?.startLocalPickSeqs ?: emptyMap()
        val startFullSessionsMs = sessionBaselines?.startMs ?: runtime.nowMs()
        val startObservedDefaultMgr = sessionBaselines?.startObservedDefaultManager
        val startObservedDefaultEpoch = sessionBaselines?.startObservedDefaultEpoch ?: 0L
        val startDefaultInvalidated = sessionBaselines?.startDefaultOwnershipInvalidated ?: false
        val mainAssistantId: String? = (assistantInfo?.get("main") as? JsonPrimitive)?.contentOrNull
        val dictationSettings: HubDictationSettings? = assistantInfo?.let(SpatialParityCodecs::parseHubDictationSettings)
        // P2-08(R22): Build immutable MachineIndex OFF-LOCK before entering `hubStorageLock`!
        val prebuiltMachineIndex = machines?.let(SpatialMachineIndexHolder::of)
        var needDriftRetry = false
        var sessionsReconciled = false
        var scheduleBeforeImageRecheck = false
        val reconciled = synchronized(runtime.hubStorageLock) {
            val isRevokedLive = connection.state.value == ConnectionState.Revoked ||
                (state.value.workspaceMode as? WorkspaceMode.Live)?.connectionState == ConnectionState.Revoked
            if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection || isRevokedLive) return false
            // Drop stale overlapping or revoked snapshot fetch when authority has advanced.
            if (snapshotSeq != fetchSnapshotSeq) return false
            if (dictationSettings != null) {
                state.update { it.copy(dictationSettings = dictationSettings) }
            }
            // Replay any concurrent WebSocket session/interaction deltas onto the HTTP snapshot AND preserve
            // any newer locally committed HTTP model-pick/restore writes not superseded by WS (R21-P2-7).
            val protectedBeforeImageKeys = HashSet<SessionKey>()
            val expiredClearGuardKeys = HashSet<SessionKey>()
            val retainedClearGuardKeys = HashSet<SessionKey>()
            val wsOnlyConvergedClearKeys = HashSet<SessionKey>()
            val authoritativeSessions = sessions?.let { raw ->
                val replayed = runtime.replaySessionsSinceLocked(raw, startEventSeq)
                if (replayed == null) {
                    needDriftRetry = true
                    null
                } else {
                    val discovery = defaultManagerDiscovery
                    val hasObservedDefault = discovery == null || discovery.hasObservedLocked(hubGen)
                    val observedDefaultMgr = if (hasObservedDefault) discovery?.observedManagerLocked(hubGen) else null
                    val observedDefaultEpoch = discovery?.ownerEstablishedSeqLocked(hubGen) ?: 0L
                    val defaultInvalidated = discovery != null && (!hasObservedDefault || discovery.isOwnershipInvalidatedLocked(hubGen))
                    runtime.overlayUnreplayedLocalModelPicksLocked(
                        replayed = replayed,
                        startLocalPickSeqs = startLocalPickSeqs,
                        observedDefaultManager = observedDefaultMgr,
                        observedDefaultEpoch = observedDefaultEpoch,
                        defaultOwnershipInvalidated = defaultInvalidated,
                        fullSnapshotStartSeq = startFullSessionsOrderSeq,
                        protectedBeforeImageKeysOut = protectedBeforeImageKeys,
                        fullSnapshotStartMs = startFullSessionsMs,
                        expiredClearGuardKeysOut = expiredClearGuardKeys,
                        retainedClearGuardKeysOut = retainedClearGuardKeys,
                        rawSnapshot = raw,
                        wsOnlyConvergedClearKeysOut = wsOnlyConvergedClearKeys,
                        rawFetchStartObservedDefaultManager = startObservedDefaultMgr,
                        rawFetchStartObservedDefaultEpoch = startObservedDefaultEpoch,
                        rawFetchStartDefaultOwnershipInvalidated = startDefaultInvalidated,
                        fullSnapshotStartEventSeq = startEventSeq,
                    )
                }
            }
            if (authoritativeSessions != null) {
                if (protectedBeforeImageKeys.isNotEmpty() || retainedClearGuardKeys.isNotEmpty()) {
                    scheduleBeforeImageRecheck = true
                } else {
                    beforeImageRecheckJob?.cancel()
                    beforeImageRecheckJob = null
                }
            }
            val authoritativeInteractions = interactions?.let { raw ->
                val replayed = runtime.replayInteractionsSinceLocked(raw, startInteractionsSeq)
                if (replayed == null) needDriftRetry = true
                replayed
            }
            sessionsReconciled = authoritativeSessions != null
            // P2-03: Apply the same originating-socket & route validation to ordinary HTTP machine snapshots
            // as pairing polling so a delayed response from a disconnected or replaced socket can never
            // overwrite the live roster or trigger pairing/Remote Screen/preview teardown.
            val nowMachinesSocketGen = liveSocketGenerationOverrideForTest?.invoke()
                ?: connection.currentHello.value?.generation
            val nowMachinesRoute = connection.route.value
            val requireLiveSocketMatch = chatTransport is HubChatTransport || liveSocketGenerationOverrideForTest != null
            val socketStillCurrentForMachines = if (requireLiveSocketMatch) {
                startMachinesSocketGen != null &&
                    nowMachinesSocketGen == startMachinesSocketGen &&
                    (startMachinesRoute == null || nowMachinesRoute === startMachinesRoute)
            } else {
                true
            }
            // Skip older HTTP machines list if a newer live MachinesEvent, snapshot, or local mutation already committed while the fetch was in flight.
            val authoritativeMachines = if (socketStillCurrentForMachines) {
                acceptSnapshotMachinesLocked(
                    machines = machines,
                    startMachinesEventSeq = startMachinesSeq,
                    startRosterAuthoritySeq = startRosterAuthoritySeq,
                )
            } else {
                null
            }
            val previousSessionKeys = state.value.sessions.mapTo(HashSet(state.value.sessions.size)) { it.key }
            val result = reconcileLiveSnapshotLocked(
                machines = authoritativeMachines,
                sessions = authoritativeSessions,
                interactions = authoritativeInteractions,
                mainAssistantId = mainAssistantId,
                expectedSnapshotSeq = fetchSnapshotSeq,
                sourceSocketGen = startMachinesSocketGen,
                snapshotStartRosterSeq = startRosterAuthoritySeq,
                prebuiltMachineIndex = prebuiltMachineIndex,
            )
            if (!result.applied) return false
            // R31-P2-13 / R37-P2-15: Record per-session full-snapshot coverage ONLY for sessions actually converged in
            // authoritativeSessions OR confirmed removed (excluding stale before-image rows protected locally)!
            if (authoritativeSessions != null) {
                val postReconcileKeys = state.value.sessions.mapTo(HashSet(state.value.sessions.size)) { it.key }
                val coveredKeys = HashSet<SessionKey>(authoritativeSessions.size + result.confirmedRemovalKeys.size + previousSessionKeys.size)
                authoritativeSessions.forEach {
                    if (it.key !in protectedBeforeImageKeys) coveredKeys += it.key
                }
                coveredKeys.addAll(result.confirmedRemovalKeys)
                previousSessionKeys.forEach { prevKey ->
                    if (prevKey !in postReconcileKeys) coveredKeys += prevKey
                }
                runtime.recordFullSessionsSnapshotCommittedLocked(startFullSessionsOrderSeq, coveredKeys)
                runtime.observeAuthoritativeSessionsSnapshotLocked(authoritativeSessions, coveredKeys)
                assistantModelsCoordinator?.onAuthoritativeSessionsSnapshotCommittedLocked(
                    hubGen = hubGen,
                    sessions = authoritativeSessions,
                    coveredKeys = coveredKeys,
                    isStaleRetiredPreClearPick = runtime::isPickStaleAgainstClearLocked,
                    onClearConvergedLocked = { key ->
                        // R56-P2-7: When a full snapshot only converged via WS replay over a still-stale raw HTTP
                        // row within TTL, retain the clear guard + retired picks until raw HTTP itself converges!
                        if (key in wsOnlyConvergedClearKeys) {
                            runtime.clearRetiredBeforeImagePicksForWsConvergenceLocked(key)
                        } else {
                            runtime.clearRetiredBeforeImagePicksLocked(key)
                        }
                    },
                    expiredClearGuardKeys = expiredClearGuardKeys,
                )
            }
            result
        }
        // P2-08(R22): Construct oversized (> 64) discovered-ports index OFF-LOCK, then revalidate and attach!
        val targetPortsSessions = reconciled.deferredPortsSessions
        val targetPortsRemovals = reconciled.deferredPortsRemovals
        if (targetPortsSessions != null && targetPortsRemovals != null && runtime.isCurrentLiveConnection(hubGen, connection)) {
            val builtPortsHolder = SpatialDiscoveredPortsHolder.of(targetPortsSessions, targetPortsRemovals)
            synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen == hubGen && runtime.activeLiveConnection === connection) {
                    val current = state.value
                    if (current.sessions === targetPortsSessions &&
                        current.agentLifecycle.pendingRemovals === targetPortsRemovals
                    ) {
                        current.attachDiscoveredPortsIndex(builtPortsHolder)
                    }
                }
            }
        }
        if (!runtime.isCurrentLiveConnection(hubGen, connection)) return false
        reconciled.confirmedRemovalKeys.forEach { key ->
            sessionStreamCoordinator.closeSubwindowIfInspecting(hubGen, key)
        }
        messageTransport.onReady()
        reconciled.departedSubscriptions?.let(sessionStreamCoordinator::dispatchWireDelta)
        reconciled.newlySelectedAssistant?.let { key ->
            sessionStreamCoordinator.loadSessionItemsFor(
                sessionKey = key,
                hubGen = hubGen,
                transport = chatTransport,
                hubScope = hubScope,
                activeScope = childScope,
            )
        }
        if (reconciled.reviewerChanged) {
            reconciled.nextReviewerKey?.let { key ->
                sessionStreamCoordinator.loadSessionItemsFor(
                    sessionKey = key,
                    hubGen = hubGen,
                    transport = chatTransport,
                    hubScope = hubScope,
                    activeScope = childScope,
                )
            }
        }
        val alreadyLoading = buildSet {
            reconciled.newlySelectedAssistant?.let(::add)
            if (reconciled.reviewerChanged) reconciled.nextReviewerKey?.let(::add)
        }
        reconciled.sessionsToSubscribe.forEach { key ->
            if (!runtime.isCurrentLiveConnection(hubGen, connection)) return false
            sessionStreamCoordinator.sendSessionSubscribeIfStillTracked(connection, key, hubGen)
            val needsReconnectRecovery = synchronized(runtime.hubStorageLock) {
                runtime.lifecycleGen == hubGen && runtime.activeHubScope === hubScope &&
                    key !in alreadyLoading &&
                    state.value.itemsLoadBySession[key]?.anchored != true &&
                    state.value.itemsLoadBySession[key]?.errorKind != ItemsErrorKind.Unavailable
            }
            if (needsReconnectRecovery) {
                sessionStreamCoordinator.loadSessionItemsFor(
                    sessionKey = key,
                    hubGen = hubGen,
                    transport = chatTransport,
                    hubScope = hubScope,
                    activeScope = childScope,
                )
            }
        }
        reconciled.terminalsToResubscribe.forEach { key ->
            if (!runtime.isCurrentLiveConnection(hubGen, connection)) return false
            if (terminalCoordinator.isSubscribedOnCurrentSocket(key)) return@forEach
            sessionStreamCoordinator.subscribeTerminalIfStillTracked(
                hubGen = hubGen,
                connection = connection,
                terminalTransport = terminalTransport,
                sessionKey = key,
                isReconnect = false,
            )
        }
        reconciled.promotedTerminalKeys.forEach { key ->
            if (!runtime.isCurrentLiveConnection(hubGen, connection)) return false
            onEnsureTerminalPreview(key, hubGen, true)
        }
        parityCoordinator.refreshHubParityFor(hubGen, connection, childScope)
        savedPromptsCoordinator.refreshSavedPrompts()
        starredMessagesCoordinator.refreshStarredOnReconnect()
        agentLifecycleCoordinator.refreshPreferences()
        swarmBoardCoordinator.reconcileVisibility()
        swarmBoardCoordinator.reprobeVisibleSessions(hubGen, force = false)
        if (needDriftRetry && driftRetryAttempt < 1) {
            return refreshLiveSnapshot(
                hubGen = hubGen,
                connection = connection,
                hubScope = hubScope,
                childScope = childScope,
                chatTransport = chatTransport,
                messageTransport = messageTransport,
                terminalTransport = terminalTransport,
                inboxTransport = inboxTransport,
                driftRetryAttempt = driftRetryAttempt + 1,
            )
        }
        if (scheduleBeforeImageRecheck) {
            // R40-P2-14: Schedule one coalesced post-TTL snapshot re-check whenever a before-image guard suppressed
            // an HTTP row so genuine coalesced remote reversals (`unpinned A -> pin A -> remote unpin A`) converge!
            synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen == hubGen &&
                    runtime.activeLiveConnection === connection &&
                    beforeImageRecheckJob?.isActive != true
                ) {
                    val delayMs = beforeImageRecheckDelayMsForTest.coerceAtLeast(1L)
                    beforeImageRecheckJob = childScope.launch {
                        delay(delayMs)
                        requestLiveSnapshotRefresh(expectedHubGen = hubGen)
                    }
                }
            }
        }
        return sessionsReconciled
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun teardownActiveHubLocked(
        cancelPairing: Boolean = true,
        preserveFocusEpochs: Boolean = false,
        preservedPhotoIds: Set<String> = emptySet(),
        suppressComposerReset: Boolean = false,
    ): TeardownResources {
        pendingExternalPairing = null
        pendingDegradedRosterReset = false
        deferredStartupRestoreContext = null
        deferredRestorePendingAfterPairing = false
        deferredRestorePendingAfterDismiss = false
        if (cancelPairing) {
            cancelDeferredColdStartVoice()
        }
        recoveryGate.clearRetained()
        activeRecoverySeq = null
        runtime.lifecycleGen += 1
        connectionStateCollectorSeq += 1L
        runtime.activeDemoSessionGens = emptySet()
        runtime.pendingRelocalizedDemoDrafts = emptyMap()
        runtime.pendingRelocalizedDemoPreset = null
        val voiceCutoffToken = onPrepareCancelVoiceLocked()
        if (cancelPairing) pairing.cancel()
        localProbeJob?.cancel()
        localProbeJob = null
        sessionStreamCoordinator.clearForTeardownLocked(preserveFocusEpoch = preserveFocusEpochs)
        parityCoordinator.clearLocked()
        noticeCollectorJob?.cancel()
        connectionStateJob?.cancel()
        socketHelloJob?.cancel()
        routeStateJob?.cancel()
        featureStateJob?.cancel()
        tunnelStatusJob?.cancel()
        snapshotRefreshJob?.cancel()
        snapshotRefreshJob = null
        beforeImageRecheckJob?.cancel()
        beforeImageRecheckJob = null
        deferredClearGuardRecheckJob?.cancel()
        deferredClearGuardRecheckJob = null
        deferredClearGuardInFlight = false
        deferredClearGuardRetryCount = 0
        deferredClearGuardTrackedEpoch = -1L
        snapshotSeq += 1L
        synchronized(networkRefreshLock) {
            networkRefreshJob?.cancel()
            networkRefreshJob = null
            networkRefreshSeq.incrementAndGet()
        }
        runtime.cancelHubScopeLocked()
        tunnelStatusJob = null
        sshTunnel.show(null)
        noticeCollectorJob = null
        connectionStateJob = null
        socketHelloJob = null
        routeStateJob = null
        featureStateJob = null
        // Clear decoded chat images so prior hub media never persists in RAM across disconnect/switch/demo exit.
        SpatialImageCache.clear()
        // Drop photos held, in-flight, or deferred from the replaced workspace (preserving only atomic same-pairing
        // incompatibility recovery attachments when explicitly transferred via `preservedPhotoIds`, `P1-02(R21)`).
        (state.value.pendingPhotos.values.flatten() + state.value.sendingPhotos.values.flatten())
            .forEach { photo ->
                if (photo.id !in preservedPhotoIds) {
                    photoCoordinator.deleteLocalPhoto(photo)
                }
            }
        messageSendCoordinator.clearDeferredRestoresLocked(preservedPhotoIds = preservedPhotoIds)
        if (preservedPhotoIds.isEmpty()) {
            photoCoordinator.clearTransferredPhotosLocked()
        }
        val previousResources = runtime.clearHandlesForTeardownLocked(preserveFocusEpochs = preserveFocusEpochs)
        approvalCoordinator.clearForTeardownLocked()
        knowledgeAndFilesCoordinator.clearLocked()
        knowledgeCoordinator?.clearLocked()
        extensionsCoordinator?.clearLocked()
        extensionMarketsCoordinator?.clearLocked()
        todosCoordinator?.clearLocked()
        inboxCoordinator?.clearLocked()
        sessionGitWriteCoordinator?.clearLocked()
        transcriptMutationsCoordinator?.clearLocked()
        assistantThreadsCoordinator?.clearLocked()
        assistantMemoryCoordinator?.clearLocked()
        assistantRoutinesCoordinator?.clearLocked()
        assistantModelsCoordinator?.clearLocked()
        assistantGovernanceCoordinator?.clearLocked()
        savedPromptsCoordinator.clearLocked()
        starredMessagesCoordinator.clearLocked()
        agentLifecycleCoordinator.clearLocked()
        agentModesCoordinator.clearLocked()
        terminalPanesCoordinator.clearLocked()
        worktreesCoordinator?.clearLocked()
        swarmBoardCoordinator.clearLocked()
        machineMetricsCoordinator.clearLocked()
        machineManagementCoordinator?.clearLocked()
        computerPairingCoordinator?.clearLocked()
        val detachedPortOpener = portPreviewCoordinator?.takeCloseableForTeardownLocked()
        serverSettingsCoordinator.clearLocked()
        state.update {
            it.copy(
                demoSessionGens = emptySet(),
                machinesMutationSeq = it.machinesMutationSeq + 1L,
                sessionsMutationSeq = it.sessionsMutationSeq + 1L,
                machines = emptyList(),
                sessions = emptyList(),
                mainAssistantSessionId = null,
                selectedAssistantSessionKey = null,
                selectedAgentSessionKey = null,
                selectedMachineFilterId = null,
                drafts = if (suppressComposerReset) it.drafts else emptyMap(),
                pendingPhotos = if (suppressComposerReset) it.pendingPhotos else emptyMap(),
                sendingPhotos = if (suppressComposerReset) it.sendingPhotos else emptyMap(),
                activeDictationOwner = null,
                itemsBySession = emptyMap(),
                itemsLoadBySession = emptyMap(),
                pendingInteractions = emptyList(),
                terminalSnapshots = emptyMap(),
                subwindowMode = SubwindowMode.None,
                poppedAgentWindowKey = null,
                savedWorkspace = null,
                hubParity = HubParitySnapshot(extensionsAuthoritative = false),
                remoteScreenTargets = emptyMap(),
                remoteScreenCredentials = null,
                activeRemoteScreenMachineId = null,
                approvalReceipt = null,
                hubFeatures = emptySet(),
                hubModuleFlags = emptySet(),
                sessionReviews = emptyMap(),
                secondOpinions = emptyMap(),
                savedPrompts = SpatialSavedPromptsState(),
                starredMessages = SpatialStarredMessagesState(),
                highlightedMessageTarget = null,
                agentLifecycle = SpatialAgentLifecycleState(),
                agentModes = SpatialAgentModesState(),
                terminalPanes = SpatialTerminalPanesState(),
                worktrees = SpatialWorktreesState(),
                swarmBoard = SpatialSwarmBoardState(hubGeneration = runtime.lifecycleGen),
                machineTelemetry = SpatialMachineTelemetryState(hubGeneration = runtime.lifecycleGen),
                machineManagement = SpatialMachineManagementState(hubGeneration = runtime.lifecycleGen),
                computerPairing = it.computerPairing.copy(hubGeneration = runtime.lifecycleGen),
                portPreview = SpatialPortPreviewState(
                    hubGeneration = runtime.lifecycleGen,
                    customConfigEpochFloor = portPreviewCoordinator?.currentCustomConfigEpochFloorLocked() ?: 0L,
                ),
                activeDeskPreset = null,
                customDeskPresets = emptyList(),
                activeCustomDeskPresetId = null,
                serverSettings = SpatialServerSettingsState(hubGeneration = runtime.lifecycleGen),
                assistantThreads = SpatialAssistantThreadsState(hubGeneration = runtime.lifecycleGen),
                assistantMemory = SpatialAssistantMemoryState(hubGeneration = runtime.lifecycleGen),
                assistantRoutines = SpatialAssistantRoutinesState(hubGeneration = runtime.lifecycleGen),
                assistantModels = SpatialAssistantModelsState(hubGeneration = runtime.lifecycleGen),
                assistantGovernance = SpatialAssistantGovernanceState(hubGeneration = runtime.lifecycleGen),
                inboxThreads = emptyMap(),
                inboxDoneHistory = emptyList(),
                inboxDoneHistoryLoading = false,
                inboxWorkbench = SpatialInboxWorkbenchState(),
                knowledge = SpatialKnowledgeState(),
                extensions = SpatialExtensionsState(),
                extensionMarkets = SpatialExtensionMarketsState(),
                todosWorkbench = SpatialTodosWorkbenchState(),
                sessionFilesBySession = emptyMap(),
                transcriptMutationsBySession = emptyMap(),
                resolvingInteractionIds = emptySet(),
                interactionAckResetGenerations = emptyMap(),
            )
        }
        synchronized(runtime.terminalGridsLock) {
            terminalCoordinator.clearGridsLocked()
            sessionStreamCoordinator.clearTrackedSessionsLocked()
            messageSendCoordinator.clearRetryOpIdsLocked()
        }
        return TeardownResources(
            demoHub = previousResources.first,
            liveConnection = previousResources.second,
            voiceCutoffToken = voiceCutoffToken,
            portOpener = detachedPortOpener,
        )
    }

    private fun enrichDemoInboxItems(
        items: List<InboxItemSummary>,
        localizedContext: Context,
        now: Instant,
    ): List<InboxItemSummary> {
        var openIdx = 0
        return items.map { item ->
            if (item.done) return@map item
            val idx = openIdx++
            val senderLabel = item.sender?.takeIf(String::isNotBlank) ?: item.source
            when (idx) {
                0 -> item.copy(
                    version = item.version ?: "demo-v1",
                    folder = item.folder ?: "engineering/reviews",
                    folderBy = item.folderBy ?: InboxFolderBy.MODEL,
                    suggestion = item.suggestion ?: InboxSuggestion(
                        version = 1L,
                        kind = "reply",
                        text = localizedContext.getString(R.string.spacepro_demo_inbox_suggestion_text),
                        note = localizedContext.getString(R.string.spacepro_demo_inbox_suggestion_note),
                        at = now.minusSeconds(300L).toString(),
                    ),
                    muteOptions = item.muteOptions.ifEmpty {
                        listOf(
                            SpatialInboxMuteOption(tag = "repo", value = "nwverse/persona", name = "nwverse/persona"),
                            SpatialInboxMuteOption(tag = "sender", value = senderLabel, name = senderLabel),
                        )
                    },
                )
                1 -> item.copy(
                    version = item.version ?: "demo-v1",
                    folder = item.folder ?: "ops/releases",
                    folderBy = item.folderBy ?: InboxFolderBy.USER,
                    muteOptions = item.muteOptions.ifEmpty {
                        listOf(
                            SpatialInboxMuteOption(tag = "chat", value = item.title, name = item.title),
                            SpatialInboxMuteOption(tag = "sender", value = senderLabel, name = senderLabel),
                        )
                    },
                )
                else -> item.copy(
                    version = item.version ?: "demo-v1",
                    muteOptions = item.muteOptions.ifEmpty {
                        listOf(SpatialInboxMuteOption(tag = "sender", value = senderLabel, name = senderLabel))
                    },
                )
            }
        }
    }

    private fun persistPairedHubWithOutcome(
        context: Context,
        hubId: String,
        address: String,
        token: String,
        fingerprint: String?,
        deviceId: String?,
        candidates: List<String> = emptyList(),
        systemOrigins: Set<String> = emptySet(),
    ): SecureHubStore.SaveOutcome = SecureHubStore.saveWithOutcome(
        context,
        SecureHubStore.StoredHub(
            hubId = hubId,
            address = address,
            token = token,
            fingerprint = fingerprint,
            deviceId = deviceId,
            candidates = candidates,
            systemOrigins = systemOrigins,
        ),
    )

    private fun clearPersistedHub(context: Context, hubId: String?): Boolean {
        return SecureHubStore.clearHub(context, hubId)
    }

    fun cancelDeferredColdStartVoice() {
        synchronized(runtime.hubStorageLock) {
            deferredColdStartVoiceEpoch++
            deferredColdStartVoiceContext = null
            deferredColdStartVoiceHandler = null
        }
    }

    fun resumeDeferredStartupRestoreIfIdle(allowWhileSettingsOpen: Boolean = false) {
        val reserved: Triple<Context, Long, Long>? = synchronized(runtime.hubStorageLock) {
            if (runtime.activeLiveConnection != null ||
                runtime.activeDemoHub != null ||
                state.value.workspaceMode !is WorkspaceMode.Unpaired ||
                state.value.pendingPairLinkConfirmation != null ||
                recoveryGate.currentRetained() != null ||
                activeQrLookupSeq != null
            ) {
                return@synchronized null
            }
            if (pairing.hasAttempt || activeStartupRestoreSeq >= 0L) {
                deferredRestorePendingAfterPairing = true
                if (allowWhileSettingsOpen) {
                    deferredRestorePendingAfterDismiss = true
                }
                return@synchronized null
            }
            val ctx = deferredStartupRestoreContext ?: return@synchronized null
            deferredStartupRestoreContext = null
            deferredRestorePendingAfterPairing = false
            deferredRestorePendingAfterDismiss = false
            val seq = recoveryGate.nextRequestSeq()
            activeStartupRestoreSeq = seq
            Triple(ctx, runtime.lifecycleGen, seq)
        }
        if (reserved != null) {
            restoreSavedHubIfPresentAsync(
                context = reserved.first,
                preReserved = reserved.second to reserved.third,
                allowWhileSettingsOpen = allowWhileSettingsOpen,
            )
        }
    }

    fun deferColdStartVoiceIfRestoring(
        context: Context,
        onResume: (Context, () -> Boolean) -> Unit,
    ): Boolean =
        synchronized(runtime.hubStorageLock) {
            if (activeStartupRestoreSeq < 0L) return@synchronized false
            deferredColdStartVoiceEpoch++
            deferredColdStartVoiceContext = context.applicationContext
            deferredColdStartVoiceHandler = onResume
            true
        }

    fun restoreSavedHubIfPresentAsync(
        context: Context,
        preReserved: Pair<Long, Long>? = null,
        allowWhileSettingsOpen: Boolean = true,
        onNotRestored: (() -> Unit)? = null,
    ) {
        val app = context.applicationContext
        val (expectedGen, restoreSeq) = preReserved ?: synchronized(runtime.hubStorageLock) {
            val seq = recoveryGate.nextRequestSeq()
            activeStartupRestoreSeq = seq
            runtime.lifecycleGen to seq
        }
        defaultScope.launch(Dispatchers.IO) {
            try {
                val stored = SecureHubStore.load(app)
                var shouldInvokeNotRestored = false
                var resumePendingCloseAllowSettings: Boolean? = null
                val activation = synchronized(runtime.hubStorageLock) {
                    if (activeStartupRestoreSeq == restoreSeq) {
                        activeStartupRestoreSeq = -1L
                    }
                    val supersededByRequest = !recoveryGate.isCurrentRequest(restoreSeq)
                    val preemptedByPrompt = pendingExternalPairing != null || recoveryGate.currentRetained() != null
                    val blockedBySettings = state.value.settingsOpen && !allowWhileSettingsOpen
                    val userEditingPairing = state.value.settingsOpen &&
                        state.value.settingsSection == SettingsSection.Connection &&
                        (state.value.pairingLinkInput.isNotBlank() || state.value.pairingTokenInput.isNotBlank())
                    if (runtime.lifecycleGen != expectedGen ||
                        supersededByRequest ||
                        preemptedByPrompt ||
                        blockedBySettings ||
                        userEditingPairing ||
                        runtime.activeLiveConnection != null ||
                        runtime.activeDemoHub != null ||
                        pairing.hasAttempt
                    ) {
                        if ((supersededByRequest || preemptedByPrompt || blockedBySettings || userEditingPairing) &&
                            stored != null &&
                            runtime.activeLiveConnection == null &&
                            runtime.activeDemoHub == null &&
                            state.value.workspaceMode is WorkspaceMode.Unpaired
                        ) {
                            deferredStartupRestoreContext = app
                            val shouldResumePendingClose = deferredRestorePendingAfterPairing &&
                                (!state.value.settingsOpen || deferredRestorePendingAfterDismiss) &&
                                !userEditingPairing &&
                                !preemptedByPrompt &&
                                activeQrLookupSeq == null &&
                                !pairing.hasAttempt
                            if (shouldResumePendingClose) {
                                resumePendingCloseAllowSettings = deferredRestorePendingAfterDismiss
                            }
                        }
                        null
                    } else if (stored == null) {
                        deferredStartupRestoreContext = null
                        deferredRestorePendingAfterPairing = false
                        shouldInvokeNotRestored = true
                        null
                    } else {
                        deferredStartupRestoreContext = null
                        deferredRestorePendingAfterPairing = false
                        connectLiveHubLocked(
                            hubId = stored.hubId,
                            address = stored.address,
                            token = stored.token,
                            fingerprint = stored.fingerprint,
                            deviceId = stored.deviceId,
                            candidates = stored.candidates,
                            systemOrigins = stored.systemOrigins,
                        )
                    }
                }
                if (activation != null) {
                    onFinalizeCancelVoice(activation.previousResources.voiceCutoffToken)
                    activation.previousResources.demoHub?.close()
                    activation.previousResources.liveConnection?.close()
                    portPreviewCoordinator?.closeAsync(activation.previousResources.portOpener)
                    activateLiveConnectionIfCurrent(activation)
                } else if (resumePendingCloseAllowSettings != null) {
                    resumeDeferredStartupRestoreIfIdle(allowWhileSettingsOpen = resumePendingCloseAllowSettings == true)
                } else if (shouldInvokeNotRestored) {
                    onNotRestored?.invoke()
                }
            } finally {
                val voiceResume: Triple<Context, (Context, () -> Boolean) -> Unit, Long>? = synchronized(runtime.hubStorageLock) {
                    if (activeStartupRestoreSeq == restoreSeq) {
                        activeStartupRestoreSeq = -1L
                    }
                    if (activeStartupRestoreSeq < 0L) {
                        val ctx = deferredColdStartVoiceContext
                        val handler = deferredColdStartVoiceHandler
                        val epoch = deferredColdStartVoiceEpoch
                        deferredColdStartVoiceContext = null
                        deferredColdStartVoiceHandler = null
                        if (ctx != null && handler != null) Triple(ctx, handler, epoch) else null
                    } else {
                        null
                    }
                }
                voiceResume?.let { (ctx, handler, capturedEpoch) ->
                    // Validate epoch strictly inside the dictation-ownership critical section.
                    handler(ctx) { capturedEpoch == deferredColdStartVoiceEpoch }
                }
            }
        }
    }

    fun restoreSavedHubIfPresent(context: Context): Boolean {
        val activation = synchronized(runtime.hubStorageLock) {
            if (runtime.activeLiveConnection != null || runtime.activeDemoHub != null || pairing.hasAttempt) {
                return runtime.activeLiveConnection != null
            }
            val stored = SecureHubStore.load(context) ?: return false
            connectLiveHubLocked(
                hubId = stored.hubId,
                address = stored.address,
                token = stored.token,
                fingerprint = stored.fingerprint,
                deviceId = stored.deviceId,
                candidates = stored.candidates,
                systemOrigins = stored.systemOrigins,
            ) ?: return false
        }
        onFinalizeCancelVoice(activation.previousResources.voiceCutoffToken)
        activation.previousResources.demoHub?.close()
        activation.previousResources.liveConnection?.close()
        portPreviewCoordinator?.closeAsync(activation.previousResources.portOpener)
        activateLiveConnectionIfCurrent(activation)
        return true
    }

    private fun activateLiveConnectionIfCurrent(activation: LiveHubActivation) {
        if (!runtime.isCurrentLiveConnection(activation.generation, activation.connection)) return
        // Apply current foreground atomically under foregroundApplyLock so concurrent main-thread
        // onAppForegroundChanged updates can never be overwritten by a stale read.
        val stillCurrent = synchronized(foregroundApplyLock) {
            if (runtime.activeLiveConnection !== activation.connection) {
                false
            } else {
                activation.connection.setForeground(lastKnownForeground)
                true
            }
        }
        if (!stillCurrent || !runtime.isCurrentLiveConnection(activation.generation, activation.connection)) return
        activation.connection.reconnect()
        refreshSystemNetwork()
    }
}

/**
 * Wraps [DemoHub] so locally forked or restored Demo Agent sessions support transcript hydration and
 * interactive message sending without failing with `demo_missing` (strictly local to SpacePro Demo mode).
 */
internal class SpaceProDemoTransport(
    private val delegate: DemoHub,
    private val hubStorageLock: Any,
    private val syntheticItems: MutableMap<SessionKey, MutableList<Item>>,
    private val demoSessionOverrides: MutableMap<SessionKey, Session> = HashMap(),
    private val state: MutableStateFlow<SpatialUiState>,
    private val replyText: String,
) : ChatTransport by delegate, MessageTransport by delegate {
    private data class DemoOlderOverlay(
        val olderItems: List<Item>,
        val fullItemsById: Map<String, Item>,
    )

    private val seenClientMessageIds = HashMap<String, Unit>()
    private val olderOverlays = HashMap<SessionKey, DemoOlderOverlay>()

    override suspend fun sessions(): List<Session> {
        val base = SpaceProWebDemoSeed.mergedSessions(delegate.sessions())
        return synchronized(hubStorageLock) {
            if (demoSessionOverrides.isEmpty()) return@synchronized base
            val byKey = LinkedHashMap<SessionKey, Session>(base.size + demoSessionOverrides.size)
            for (row in base) byKey[row.key] = row
            for ((key, row) in demoSessionOverrides) {
                if (row.archived || row.deleted) byKey.remove(key) else byKey[key] = row
            }
            byKey.values.toList()
        }
    }

    override suspend fun resolve(id: String, resolution: Resolution) {
        if (SpaceProWebDemoSeed.interactions.none { it.id == id }) {
            delegate.resolve(id, resolution)
            return
        }
        state.update { current ->
            current.copy(
                pendingInteractions = current.pendingInteractions.filterNot { interaction ->
                    interaction.id == id
                },
            )
        }
    }

    fun registerOlderOverlay(
        sessionKey: SessionKey,
        olderItems: List<Item>,
        fullItemsById: Map<String, Item>,
    ) {
        synchronized(hubStorageLock) {
            olderOverlays[sessionKey] = DemoOlderOverlay(
                olderItems = olderItems.sortedBy { it.seq },
                fullItemsById = fullItemsById,
            )
        }
    }

    override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse {
        val (local, overlay) = synchronized(hubStorageLock) {
            syntheticItems[session]?.toList() to olderOverlays[session]
        }
        if (local == null) {
            if (overlay == null) return delegate.items(session, query)
            val before = query.beforeSeq
            if (before != null) {
                val matchedOlder = overlay.olderItems.filter { it.seq < before }
                val delegateResp = delegate.items(session, query)
                val combined = SpatialParityCodecs.mergeSessionItems(matchedOlder, delegateResp.items)
                return ItemsResponse(
                    items = combined,
                    history = delegateResp.history,
                    fromSeq = combined.firstOrNull()?.seq ?: delegateResp.fromSeq,
                    toSeq = combined.lastOrNull()?.seq ?: delegateResp.toSeq,
                    hasMore = delegateResp.hasMore,
                    moreAfter = delegateResp.moreAfter,
                )
            }
            val resp = delegate.items(session, query)
            val tailQuery = query.afterSeq == null && query.fromSeq == null
            if (tailQuery && overlay.olderItems.isNotEmpty()) {
                val minTailSeq = resp.fromSeq ?: resp.items.minOfOrNull { it.seq }
                if (minTailSeq != null && overlay.olderItems.any { it.seq < minTailSeq }) {
                    return resp.copy(
                        hasMore = true,
                        fromSeq = minTailSeq,
                    )
                }
            }
            return resp
        }
        val before = query.beforeSeq
        val after = query.afterSeq
        val from = query.fromSeq
        val through = query.throughSeq
        val matches = local.filter {
            (before == null || it.seq < before) &&
                (after == null || it.seq > after) &&
                (from == null || (through != null && it.seq in from..through))
        }
        val forward = query.afterSeq != null || query.fromSeq != null
        val selected = if (forward) matches.take(50) else matches.takeLast(50)
        return ItemsResponse(
            items = selected,
            history = "demo-local",
            fromSeq = query.afterSeq ?: selected.firstOrNull()?.seq,
            toSeq = selected.lastOrNull()?.seq ?: query.afterSeq,
            hasMore = !forward && matches.size > selected.size,
            moreAfter = forward && matches.size > selected.size,
        )
    }

    override suspend fun fullItem(session: SessionKey, itemId: String): Item {
        val (local, overlayFull) = synchronized(hubStorageLock) {
            syntheticItems[session]?.firstOrNull { it.id == itemId } to olderOverlays[session]?.fullItemsById?.get(itemId)
        }
        return local ?: overlayFull ?: delegate.fullItem(session, itemId)
    }

    override suspend fun send(request: MessageRequest): MessageTransportResult {
        val localResult = synchronized(hubStorageLock) {
            val list = syntheticItems[request.session] ?: return@synchronized null
            if (request.text.isBlank() || request.clientMessageId.isBlank()) {
                return@synchronized MessageTransportResult.HubError(
                    code = "invalid_request",
                    delivered = "no",
                    error = "Empty message",
                )
            }
            if (seenClientMessageIds.put(request.clientMessageId, Unit) != null) {
                return@synchronized MessageTransportResult.Accepted
            }
            val prevSeq = list.lastOrNull()?.seq ?: 0
            val now = Instant.now().toString()
            val userItem = Item(
                id = request.clientMessageId,
                seq = prevSeq + 1,
                ts = now,
                role = "user",
                kind = "text",
                text = request.text,
            )
            val replyItem = Item(
                id = UUID.randomUUID().toString(),
                seq = prevSeq + 2,
                ts = now,
                role = "assistant",
                kind = "text",
                text = replyText,
            )
            list.add(userItem)
            list.add(replyItem)
            val updatedList = list.toList()
            state.update { current ->
                current.copy(
                    sessionsMutationSeq = current.sessionsMutationSeq + 1L,
                    itemsBySession = current.itemsBySession + (request.session to updatedList),
                    sessions = current.sessions.map { row ->
                        if (row.key == request.session) {
                            row.copy(updatedAt = now, lastText = replyText, status = "done")
                        } else {
                            row
                        }
                    },
                )
            }
            MessageTransportResult.Accepted
        }
        return localResult ?: delegate.send(request)
    }
}
